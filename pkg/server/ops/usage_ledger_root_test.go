// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package ops

// usage_ledger_root_test.go —— 计量台账经 storage.Root 的加密/封印语义。
//
// 迁移自装配根 `pkg/server/meta_ledger_root_test.go`（2026-12-11，判据 27：断言的是本包
// 台账经 `storage.Root` 的**加密/封印**语义，与装配层无关）。

import (
	"bytes"
	"log/slog"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/testutil"
)

// openLedgerRoot 打开临时卷根（R60：登记关闭）。
func openLedgerRoot(t *testing.T) (*storage.Root, string) {
	t.Helper()
	dir := t.TempDir()
	root, err := storage.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return root, dir
}

// usageRel 是计量台账在卷内的相对路径（与装配层同值；台账路径属本包契约）。
const usageRel = "meta/usage"

// TestUsageStore_EncryptedVolumeCiphertextAndReload 加密卷上计量台账必须**密文**落盘，
// 且重启（新实例）后能经卷句柄解密读回。
func TestUsageStore_EncryptedVolumeCiphertextAndReload(t *testing.T) {
	t.Parallel()
	root, dir := openLedgerRoot(t)
	if err := root.SetEncryption(bytes.Repeat([]byte{12}, 32)); err != nil {
		t.Fatalf("SetEncryption: %v", err)
	}
	const kind = "confidential_kind"
	at := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	s1 := NewUsageStore(root, usageRel, slog.Default())
	s1.RecordUsageAt("owner-a", kind, 7, at)
	if err := s1.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if hits := testutil.FindFilesContaining(t, dir, kind); len(hits) > 0 {
		t.Fatalf("加密卷上计量台账不得明文落盘（命中 %v）", hits)
	}
	// 重启（新实例，同一卷句柄）→ 经卷句柄解密读回。
	s2 := NewUsageStore(root, usageRel, slog.Default())
	if got := s2.Daily("owner-a", "2026-09-01"); got[kind] != 7 {
		t.Fatalf("重启后应恢复计量数据（经 Root 解密）, got %+v", got)
	}
}

// TestUsageStore_SealedPathsRejected 封印区间上计量台账写入必须报错（fail-closed）。
func TestUsageStore_SealedPathsRejected(t *testing.T) {
	t.Parallel()
	root, _ := openLedgerRoot(t)
	if err := root.SetSeals([]storage.SealRule{{Path: "meta", Wrapper: "vault"}}); err != nil {
		t.Fatalf("SetSeals: %v", err)
	}
	s := NewUsageStore(root, usageRel, slog.Default())
	s.RecordUsageAt("owner-a", "requests", 1, time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC))
	if err := s.Flush(); err == nil {
		t.Fatal("封印区间上计量台账写入应报错（Flush 返回错误）")
	}
}
