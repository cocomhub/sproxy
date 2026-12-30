// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// ai_sample.go 是 AI 洞察的**抽样能力**（装配层提供，Phase 6 起 HTTP 面已归域 pkg/server/ai）。
//
// 为什么留在这里：抽样要解析「文件在哪个卷」（`resolveOwnerSource`：本地卷 / 外部卷 /
// 加密卷 / 信任包装），那是装配态（volSet / tenantFor / trustedWrapOpts），域包不持有。
// 域侧经 `ai.HTTPDeps.Sample` 注入窄回调。

import (
	"context"
	"io"
	"os"
	"strings"

	"github.com/cocomhub/sproxy/pkg/server/ai"
)

// sampleLimit 是抽样字节上限（首 4KiB，成本有界）。
const sampleLimit = 4 << 10

// aiSample 读取文件首 4KiB（**卷感知**：本地卷走 OpenDecrypted，外部卷/加密卷走卷 FS
// 的透明解密读）。缺陷修复（2026-10-21）：此前只用 `tenantFor(owner)` 的默认租户根 ⇒
// 位于外部卷（含 secretdata 加密卷）的文件一律「文件不存在」。
// 返回抽样文本 + mtime；空文本 → ai.ErrNotTextFile。
func (h *Handlers) aiSample(ctx context.Context, owner, rel, volumeHint string) (string, int64, error) {
	src, ok := h.resolveOwnerSource(ctx, owner, rel, volumeHint)
	if !ok || src == nil {
		return "", 0, os.ErrNotExist
	}
	rc, err := src.OpenRead(ctx)
	if err != nil {
		return "", 0, err
	}
	defer rc.Close()
	// 缓存键用 mtime：外部卷无本地 mtime ⇒ 用 Stat 的 MTime（FS 提供，可能为 0 = 不缓存命中退化）。
	mtime := int64(0)
	if src.Local != nil {
		if fi, serr := src.Local.Stat(src.Rel); serr == nil {
			mtime = fi.ModTime().UnixNano()
		}
	}
	data, err := io.ReadAll(io.LimitReader(rc, sampleLimit))
	if err != nil {
		return "", 0, err
	}
	text := strings.TrimSpace(string(data))
	if text == "" {
		return "", 0, ai.ErrNotTextFile
	}
	return text, mtime, nil
}
