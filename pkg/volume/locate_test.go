// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volume

// locate_test.go 钉住「按显式卷名定位文件」的判据（2026-12-05 收敛为唯一实现）。
//
// 该分支此前在 `pkg/files` 与 `pkg/server` 各写一份（+ 两份 `*FileExists` 探针），
// 靠 parity 门禁同步。现在只有这一处实现 ⇒ 这里的用例是**唯一判据来源**。

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cocomhub/sproxy/pkg/storage"
)

// locateSet 是 VolumeSetRootLookup 的替身（真 storage.Root，文件由测试铺设）。
type locateSet struct {
	byName  map[string]Volume
	roots   map[string]*storage.Root
	hasRoot map[string]bool
}

func (l locateSet) ByName(n string) (Volume, bool) { v, ok := l.byName[n]; return v, ok }
func (l locateSet) Root(n string) *storage.Root {
	if !l.hasRoot[n] {
		return nil
	}
	return l.roots[n]
}

// TestLocateExplicitVolume 逐条钉住 fail-closed 语义。
func TestLocateExplicitVolume(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	root, err := storage.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	// owner 目录 + 一个文件：storage.Root 需先建 owner 段。
	if merr := root.MkdirAll("alice", 0o755); merr != nil {
		t.Fatalf("MkdirAll: %v", merr)
	}
	f, ferr := root.OpenFile("alice/doc.bin", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if ferr != nil {
		t.Fatalf("OpenFile: %v", ferr)
	}
	_ = f.Close()
	// **ACL 用例的夹具必须让文件真的存在**（否则「ACL 拒绝」会被「文件不存在」掩盖，
	// 去掉 ACL 判据测试仍绿 —— 变异验证抓到的假绿）。
	if merr := root.MkdirAll("bob", 0o755); merr != nil {
		t.Fatalf("MkdirAll(bob): %v", merr)
	}
	bf, berr := root.OpenFile("bob/doc.bin", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if berr != nil {
		t.Fatalf("OpenFile(bob): %v", berr)
	}
	_ = bf.Close()
	if _, serr := os.Stat(filepath.Join(dir, "alice", "doc.bin")); serr != nil {
		t.Fatalf("夹具文件未落盘: %v", serr)
	}

	allow := Volume{Name: "main", ACL: ACL{Mode: ModeAllow, Owners: map[string]struct{}{"alice": {}}}}
	deny := Volume{Name: "vault", ACL: ACL{Mode: ModeDeny, Owners: map[string]struct{}{"alice": {}}}}
	ext := Volume{Name: "s3vol"} // 无本地根（外部卷）
	set := locateSet{
		byName:  map[string]Volume{"main": allow, "vault": deny, "s3vol": ext},
		roots:   map[string]*storage.Root{"main": root, "vault": root},
		hasRoot: map[string]bool{"main": true, "vault": true, "s3vol": false},
	}
	tenants := map[string]*storage.Tenant{}
	tenantOf := func(volName, owner string) *storage.Tenant {
		key := volName + "|" + owner
		if tn, ok := tenants[key]; ok {
			return tn
		}
		tn, oerr := storage.OpenTenant(set.roots[volName], owner)
		if oerr != nil {
			return nil
		}
		tenants[key] = tn
		// Windows：租户根持有目录句柄，不关会让 t.TempDir() 的 RemoveAll 失败
		// （`The process cannot access the file`）。
		t.Cleanup(func() { _ = tn.Root().Close() })
		return tn
	}

	t.Run("命中（卷存在 + ACL 放行 + 文件存在）", func(t *testing.T) {
		tn, vol, ok := LocateExplicitVolume(set, "alice", "doc.bin", "main", tenantOf)
		if !ok || vol != "main" || tn == nil {
			t.Fatalf("应命中, got ok=%v vol=%q tn=%v", ok, vol, tn != nil)
		}
	})
	t.Run("卷名不存在 ⇒ fail-closed", func(t *testing.T) {
		if _, _, ok := LocateExplicitVolume(set, "alice", "doc.bin", "nope", tenantOf); ok {
			t.Fatal("未知卷不得命中（不泄卷存在性）")
		}
	})
	t.Run("ACL 拒绝 ⇒ fail-closed（文件确实存在，只由 ACL 判据否决）", func(t *testing.T) {
		// bob 的 doc.bin **存在**于同一本地根：若实现漏掉 Authorize，就会误命中。
		if _, _, ok := LocateExplicitVolume(set, "bob", "doc.bin", "main", tenantOf); ok {
			t.Fatal("ACL 未放行的 owner 不得命中")
		}
	})
	t.Run("文件不存在 ⇒ 不命中", func(t *testing.T) {
		if _, _, ok := LocateExplicitVolume(set, "alice", "missing.bin", "main", tenantOf); ok {
			t.Fatal("不存在的文件不得命中")
		}
	})
	t.Run("外部卷（无本地根）⇒ 不命中", func(t *testing.T) {
		if _, _, ok := LocateExplicitVolume(set, "alice", "doc.bin", "s3vol", tenantOf); ok {
			t.Fatal("外部卷走各自 stat 接缝，本函数不得命中")
		}
	})
	t.Run("explicitVol 空 / 卷集合 nil ⇒ 不命中（调用方走全视图）", func(t *testing.T) {
		if _, _, ok := LocateExplicitVolume(set, "alice", "doc.bin", "", tenantOf); ok {
			t.Fatal("空 explicitVol 应由调用方走全视图定位")
		}
		if _, _, ok := LocateExplicitVolume(nil, "alice", "doc.bin", "main", tenantOf); ok {
			t.Fatal("nil 卷集合不得命中")
		}
	})
}

// TestExistsOnLocalRoot 三态：存在 / 不存在 / 不适用（无本地根），以及错误上抛。
func TestExistsOnLocalRoot(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	root, err := storage.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	if merr := root.MkdirAll("alice", 0o755); merr != nil {
		t.Fatalf("MkdirAll: %v", merr)
	}
	f, _ := root.OpenFile("alice/x.bin", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	_ = f.Close()

	set := locateSet{
		roots:   map[string]*storage.Root{"main": root},
		hasRoot: map[string]bool{"main": true},
	}
	if ok, err := ExistsOnLocalRoot(set, "main", "alice", "x.bin"); !ok || err != nil {
		t.Fatalf("应存在: ok=%v err=%v", ok, err)
	}
	if ok, err := ExistsOnLocalRoot(set, "main", "alice", "nope.bin"); ok || err != nil {
		t.Fatalf("不存在应 (false,nil): ok=%v err=%v", ok, err)
	}
	if ok, err := ExistsOnLocalRoot(set, "ext", "alice", "x.bin"); ok || err != nil {
		t.Fatalf("无本地根应 (false,nil)（本探针不适用）: ok=%v err=%v", ok, err)
	}
	if ok, err := ExistsOnLocalRoot(nil, "main", "alice", "x.bin"); ok || err != nil {
		t.Fatalf("nil 卷集合应 (false,nil): ok=%v err=%v", ok, err)
	}
}
