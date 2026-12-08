// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package sleepctx 提供**可取消的等待**（唯一实现）。
//
// 为什么需要（2026-12-09 收敛）：同一段「NewTimer + select ctx.Done/timer.C」在仓里有
// **5 份**（`pkg/pipe.Sleep`、`pkg/server/remotefs`、`pkg/volume/ext/pikpak`、
// `pkg/volume/secretdata`、`pkg/volume/ext/baidupcs/uploadcore`），且边界语义各不相同：
//   - `d <= 0` 时有的返回 `ctx.Err()`（nil 或 Canceled，`pipe`）、有的返回 `true`、
//     有的直接 `time.NewTimer(0)`（仍然 select 一次）；
//   - 取消时有的返回 `nil`（视为完成）、有的返回 `ctx.Err()`、有的返回 `false`。
//
// 这类「重试退避」原语被抄错一次的后果是**静默的**：要么取消后仍睡满退避（退出变慢/挂住），
// 要么把「被取消」当成「睡够了」继续重试（本该退出的循环多跑一轮）。
//
// 统一语义（本包）：
//   - `d <= 0` ⇒ 立即返回，结果为 `ctx.Err() == nil`（未取消即「睡够了」）；
//   - 等待期间 ctx 取消 ⇒ 立即返回 false（**不再睡满**）；
//   - 计时到点 ⇒ 返回 true。
package sleepctx

import (
	"context"
	"time"
)

// Wait 等待 d 或直到 ctx 取消；返回 false 表示**因取消而未睡满**。
//
// 调用方用法：`if !sleepctx.Wait(ctx, backoff) { return ctx.Err() }`。
func Wait(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// WaitErr 是 Wait 的错误形态：取消时返回 ctx.Err()，否则 nil。
//
// 供「退避等待失败即视为本次操作失败」的调用方使用（如 `pkg/pipe` 的重试循环）。
func WaitErr(ctx context.Context, d time.Duration) error {
	if Wait(ctx, d) {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return context.Canceled
}
