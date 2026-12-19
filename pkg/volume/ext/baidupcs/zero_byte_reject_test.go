// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package baidupcs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestStageUploadFromPath_ZeroAndUnknownSize 锁定 0 字节文件可进入上传主链（不再是能力缺口），
// 且 size<=0 的「未知大小」契约不再与零字节混淆（实际大小从暂存文件读取）。
func TestStageUploadFromPath_ZeroAndUnknownSize(t *testing.T) {
	t.Parallel()
	s := newReconcileTestStorage(t)

	empty := filepath.Join(t.TempDir(), "empty.bin")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	st, serr := s.stageUploadFromPath(t.Context(), empty, "empty.bin", 0, nil)
	if serr != nil {
		t.Fatalf("0 字节不应被拒绝: %v", serr)
	}
	if st.size != 0 || !strings.EqualFold(st.md5, emptyContentMD5) ||
		!strings.EqualFold(st.sliceMD5, emptyContentMD5) ||
		len(st.blockMD5s) != 1 || !strings.EqualFold(st.blockMD5s[0], emptyContentMD5) {
		t.Fatalf("空文件摘要/分块不符: size=%d md5=%s slice=%s blocks=%v",
			st.size, st.md5, st.sliceMD5, st.blockMD5s)
	}

	// size=0 作为「未知」占位时，非空文件按实际字节数走（不误判成 0 字节）。
	nonEmpty := filepath.Join(t.TempDir(), "abc.bin")
	if err := os.WriteFile(nonEmpty, []byte("abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	st2, err := s.stageUploadFromPath(t.Context(), nonEmpty, "abc.bin", 0, nil)
	if err != nil {
		t.Fatalf("未知大小非空文件: %v", err)
	}
	if st2.size != 3 || st2.md5 != md5Hex("abc") || len(st2.blockMD5s) != 1 {
		t.Fatalf("非空文件解析错: size=%d md5=%s blocks=%v", st2.size, st2.md5, st2.blockMD5s)
	}
}
