// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cloudtasks

import "testing"

// TestNormalizeArchiveName_StripsWindowsSeparatorsAlways 锁定归档名归一对 Windows 分隔符
// 的跨平台一致：Linux 上 filepath.Base 不认 `\`，`..\..\etc\passwd` 会原样保留并在
// FeatureRel 拒反斜杠时变成 500「invalid archive path」（Windows 上却能正常归一）。
func TestNormalizeArchiveName_StripsWindowsSeparatorsAlways(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		`..\..\etc\passwd`: "passwd.tar.gz",
		`C:\dir\backup`:    "backup.tar.gz",
	}
	for in, want := range cases {
		got, msg := NormalizeArchiveName(in)
		if msg != "" || got != want {
			t.Fatalf("NormalizeArchiveName(%q) = (%q,%q), want (%q,\"\")", in, got, msg, want)
		}
	}
}
