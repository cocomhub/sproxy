// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package share

// meta_ledger_test.go —— 分享台账经 storage.Root 的加密/封印语义。
//
// 迁移自装配根 `pkg/server/meta_ledger_root_test.go`（2026-12-11，判据 27：断言的是本包
// 台账经 `storage.Root` 的**加密/封印**语义，与装配层无关）。

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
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

// TestSharePersist_EncryptedVolumeCiphertextAndRestore 加密卷上分享台账必须**密文**落盘，
// 且重启（新实例）后能经卷句柄解密读回。
func TestSharePersist_EncryptedVolumeCiphertextAndRestore(t *testing.T) {
	t.Parallel()
	root, dir := openLedgerRoot(t)
	if err := root.SetEncryption(bytes.Repeat([]byte{11}, 32)); err != nil {
		t.Fatalf("SetEncryption: %v", err)
	}
	ss := NewStore(slog.Default())
	ss.EnablePersist(root, "meta/share")
	const marker = "confidential-name.txt"
	link, err := ss.Create(Spec{
		Filename: marker, TenantID: "alice", Rel: "user/" + marker, Owner: "ak-1",
		TTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	// 加密卷上不得明文落盘分享内容（token 出现在文件名属文件系统元数据，不在断言范围）。
	if hits := testutil.FindFilesContaining(t, dir, marker); len(hits) > 0 {
		t.Fatalf("加密卷上分享台账不得明文落盘（命中 %v）", hits)
	}
	raw, rerr := os.ReadFile(filepath.Join(dir, "meta", "share", link.Token+".json"))
	if rerr != nil {
		t.Fatalf("读取台账文件（裸读应仍可打开）: %v", rerr)
	}
	if bytes.Contains(raw, []byte(marker)) || bytes.Contains(raw, []byte("\"tenant_id\"")) {
		t.Fatal("加密卷上分享台账内容必须是密文")
	}
	// 重启（新实例）→ 经卷句柄解密读回。
	ss2 := NewStore(slog.Default())
	ss2.EnablePersist(root, "meta/share")
	got := ss2.Peek(link.Token)
	if got == nil || got.Rel != "user/"+marker {
		t.Fatalf("重启后应恢复分享链接, got %+v", got)
	}
}

// TestSharePersist_SealedPathsRejected 封印区间（封装卷占用）上台账写入必须 fail-closed，
// 且**不得因持久化失败而让 Create 报错**（分享是易失资源）。
func TestSharePersist_SealedPathsRejected(t *testing.T) {
	t.Parallel()
	root, dir := openLedgerRoot(t)
	if err := root.SetSeals([]storage.SealRule{{Path: "meta", Wrapper: "vault"}}); err != nil {
		t.Fatalf("SetSeals: %v", err)
	}
	ss := NewStore(slog.Default())
	ss.EnablePersist(root, "meta/share")
	if _, err := ss.Create(Spec{Filename: "a.txt", TenantID: "alice", Rel: "user/a.txt", Owner: "ak-1", TTL: time.Hour}); err != nil {
		t.Fatalf("Create 不应因持久化失败而报错（分享是易失资源）: %v", err)
	}
	if hits := testutil.FindFilesContaining(t, dir, "a.txt"); len(hits) > 0 {
		t.Fatalf("封印区间不得被绕过写入（命中 %v）", hits)
	}
}
