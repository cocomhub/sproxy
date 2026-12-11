// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// TestWriteTargetError_ZeroByteUnsupportedIs400 锁定「卷能力限制 ≠ 服务器故障」：
// secretdata/加密卷要求 size>0，0 字节上传被拒时此前映射为 **500「保存文件失败」**
// （真机 2026-12-11：用户与运维都无从判断）⇒ 必须 400 + 明确原因。
//
// 注：**本地卷仍支持 0 字节上传 200**（既有 E2E 契约 `TestE2E_Upload_EmptyFile`），不要拒绝。
func TestWriteTargetError_ZeroByteUnsupportedIs400(t *testing.T) {
	t.Parallel()
	err := writeTargetError(testLogger(), t.Context(), "zero.txt", false,
		fmt.Errorf("写面: %w", syncpkg.ErrUnsupported))
	he, ok := err.(*HTTPError)
	if !ok {
		t.Fatalf("应返回 *HTTPError，实际 %T", err)
	}
	if he.Status != http.StatusBadRequest {
		t.Fatalf("零字节不支持应 400，实际 %d（%s）", he.Status, he.Message)
	}
	if !strings.Contains(he.Message, "0 字节") {
		t.Fatalf("错误文案应点明原因：%s", he.Message)
	}
	// 其它未知错误仍是 500（不误伤）。
	if other, _ := writeTargetError(testLogger(), t.Context(), "x.txt", false, fmt.Errorf("disk io")).(*HTTPError); other != nil && other.Status == http.StatusBadRequest {
		t.Fatalf("普通写失败不应变 400：%d", other.Status)
	}
}

// TestExternalWrite_UnsupportedIs400 锁定**外部卷写路径**的错误映射：
// `a.route.Sink.WriteFile` 返回 `syncpkg.ErrUnsupported`（如 secretdata 不支持 0 字节）
// 时必须 400 + 明确原因，而不是 500「保存文件失败」。
//
// 真机 2026-12-11：`vaultlocal`（secretdata）上传 0 字节 ⇒ 500，日志里才看得到
// 「该卷不支持零字节文件」——说明映射漏在这条路径（writeTargetError 只覆盖另一条）。
func TestExternalWrite_UnsupportedIs400(t *testing.T) {
	t.Parallel()
	he := unsupportedOnVolumeHTTPError(fmt.Errorf("secretdata: 该卷不支持零字节文件: %w", syncpkg.ErrUnsupported))
	if he == nil || he.Status != http.StatusBadRequest {
		t.Fatalf("能力边界应映射 400：%+v", he)
	}
	if he != nil && !strings.Contains(he.Message, "不支持") {
		t.Fatalf("文案应说明不支持：%s", he.Message)
	}
	// 普通错误不映射（返回 nil ⇒ 调用方回落 500）。
	if got := unsupportedOnVolumeHTTPError(fmt.Errorf("disk io")); got != nil {
		t.Fatalf("普通错误不应映射：%+v", got)
	}
}
