// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumeexport

// safe_manifest_name_test.go 钉住「卷名进入 Content-Disposition 前必须被消毒」。
//
// 纵深防御（2026-12-04）：`ValidSegmentName` 已拒绝 `"` 与控制字符，但卷名也会来自
// **配置文件**（未经该函数校验）；手写 `filename="volume-<name>.tar"` 时一个 `"` 就会提前
// 截断参数值。此用例锁住 `safeManifestName` 的输出**恒可安全进入头值**。

import (
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/internal/httpx"
)

// countDispositionParam 统计头里指定参数名出现的次数（大小写不敏感）。
func countDispositionParam(header, param string) int {
	n := 0
	for part := range strings.SplitSeq(header, ";") {
		kv := strings.TrimSpace(part)
		if kv == "" {
			continue
		}
		key, _, ok := strings.Cut(kv, "=")
		if ok && strings.EqualFold(strings.TrimSpace(key), param) {
			n++
		}
	}
	return n
}

// TestSafeManifestName_CannotBreakHeader 卷名进入 Content-Disposition 前必须被消毒。
//
// 纵深防御（2026-12-04）：`ValidSegmentName` 已拒绝 `"` 与控制字符，但卷名也会来自
// **配置文件**（未经该函数校验）；手写 `filename="volume-<name>.tar"` 时一个 `"` 就会提前
// 截断参数值。此用例锁住 `safeManifestName` 的输出**恒可安全进入头值**。
func TestSafeManifestName_CannotBreakHeader(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"":           "default",
		"main":       "main",
		"a b":        "a_b",
		`a"b`:        "a_b",
		"a\bb":       "a_b",
		"a\x00b":     "a_b",
		"a\nb":       "a_b",
		"dir/sub":    "dir_sub",
		`win\path`:   "win_path",
		"colon:name": "colon_name",
		"日本語":        "日本語", // 非 ASCII 由 filename* 承载，无需消毒
	}
	for in, want := range cases {
		if got := SafeManifestName(in); got != want {
			t.Fatalf("SafeManifestName(%q) = %q, want %q", in, got, want)
		}
		if strings.ContainsAny(SafeManifestName(in), "\"\r\n\x00") {
			t.Fatalf("SafeManifestName(%q) 输出仍含可破坏头的字符: %q", in, SafeManifestName(in))
		}
	}
	// 端到端：消毒后的名字进 formatContentDisposition 后仍只含一个 filename*。
	h := httpx.ContentDisposition("volume-" + SafeManifestName(`evil"name`) + ".tar")
	if n := countDispositionParam(h, "filename*"); n != 1 {
		t.Fatalf("filename* 出现 %d 次: %q", n, h)
	}
}
