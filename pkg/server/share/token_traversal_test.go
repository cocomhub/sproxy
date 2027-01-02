// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package share

import (
	"io"
	"os"
	"testing"

	"github.com/cocomhub/sproxy/pkg/rootfs"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/testutil"
)

// TestStateBackedStore_RejectsTraversalToken 锁定 token 必须拒绝路径穿越：
// LegacyRelPath/StateStore 键把 token 直接拼入路径；`../checksums` 会被拼成
// meta/share/../checksums.json（解析为任意 JSON 成零值 Link），Revoke(owner="") 会
// 误删 checksum 台账。恶意 token 必须视为不存在且不得动任何文件。
func TestStateBackedStore_RejectsTraversalToken(t *testing.T) {
	t.Parallel()
	root, err := storage.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	if err := root.MkdirAll("meta/share", 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	ledger := []byte(`{"user/a.txt":"deadbeef"}`)
	w, werr := rootfs.WriteUserVisible(root, "meta/checksums.json", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if werr != nil {
		t.Fatalf("WriteFile open: %v", werr)
	}
	if _, err := w.Write(ledger); err != nil {
		_ = w.Close()
		t.Fatalf("WriteFile: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("WriteFile close: %v", err)
	}
	s := NewStateBackedStore(newFakeState(), root, "meta/share", testutil.DiscardLogger())
	if got := s.LegacyRelPath("../checksums"); got != "" {
		t.Fatalf("恶意 token 不得派生 legacy 路径，got %q", got)
	}
	if err := s.Revoke("../checksums", ""); err == nil {
		t.Fatal("恶意 token Revoke 应返回不存在（不得误删其它 meta JSON）")
	}
	rc, rerr := rootfs.OpenUserVisibleRead(root, "meta/checksums.json")
	if rerr != nil {
		t.Fatalf("checksums.json 被穿越 token 误删/打开失败: %v", rerr)
	}
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(got) != string(ledger) {
		t.Fatalf("checksums.json 被穿越 token 改写: data=%q", got)
	}
}
