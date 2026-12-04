// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

// errclass.go —— 同步失败的**分类**（可重试 vs 确定性）。
//
// 为什么需要（2026-12-03）：`FileResult.Error` 是字符串，engine 用 `%v` 拼文案时错误链已丢，
// 于是「整批失败是否可重试」只能靠文本特征（`strings.Contains("connection refused")`）。
// 文案一改（本地化/润色）判定就静默失灵 —— 与全仓 R72 门禁要拦的是同一类问题。
//
// 设计：在**还有 error 的时候**（engine 内）算好分类，存进 `FileResult.ErrClass`；
// 消费方（`pkg/sync/httptransport.IsRetryableFileFailure` 等）读字段而不是读文案。

import (
	"context"
	"errors"
	"net"
	"syscall"
)

// ClassifyError 把错误分类为 `ErrClassNetwork` / `ErrClassFatal`。
//
// 「network」= 换一次可能会成功（连接/超时/DNS/对端 5xx 类）；其余一律 fatal。
// nil 返回空串（没有失败，不该有分类）。
func ClassifyError(err error) string {
	if err == nil {
		return ""
	}
	// 超时算可重试；**用户取消**不特殊处理 —— 它会落到下面的默认分支（fatal），
	// 重试只会立刻再被取消。实测过：单独为 Canceled 写分支是**冗余**（变异不命中）。
	if errors.Is(err, context.DeadlineExceeded) {
		return ErrClassNetwork
	}
	// 连接类：net.OpError 覆盖 dial/read/write 的绝大多数瞬时故障；DNS 也算。
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return ErrClassNetwork
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return ErrClassNetwork
	}
	// 网络栈的常见 errno（部分实现只包 syscall.Errno，不包 net.OpError）。
	for _, target := range []error{
		syscall.ECONNREFUSED, syscall.ECONNRESET, syscall.ECONNABORTED,
		syscall.EPIPE, syscall.ETIMEDOUT, syscall.EHOSTUNREACH, syscall.ENETUNREACH,
	} {
		if errors.Is(err, target) {
			return ErrClassNetwork
		}
	}
	// 其余（含 os.ErrNotExist / os.ErrPermission / context.Canceled / 校验失败）⇒ 确定性失败：
	// 换一次不会成功，重试只会浪费一轮。
	return ErrClassFatal
}
