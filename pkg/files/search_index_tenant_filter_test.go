// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// search_index_tenant_filter_test.go 钉住「卷根枚举快照只对真租户目录动作」（2026-12-05 真机）。
//
// 症状：`POST /api/volumes/refresh` 时对卷根下的保留功能桶（`meta`/`user`/…）也调
// `TenantFor` ⇒ `创建租户失败（fail-closed） owner=meta` 的误导 WARN（并且会先
// MkdirAll 一次）。修法：与 `storage.ListOwners` 共用 `storage.IsTenantDirName`。

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// tenantFilterVolSet 只提供「默认卷根目录」，其余方法不参与本用例。
type tenantFilterVolSet struct{ root string }

func (v tenantFilterVolSet) Default() volume.Volume {
	return volume.Volume{Name: "default", Type: "local", RootDir: v.root}
}
func (tenantFilterVolSet) All() []volume.Volume                { return nil }
func (tenantFilterVolSet) ByName(string) (volume.Volume, bool) { return volume.Volume{}, false }
func (tenantFilterVolSet) Root(string) *storage.Root           { return nil }
func (tenantFilterVolSet) HasLocalRoot(string) bool            { return true }
func (tenantFilterVolSet) Pool(string) *quota.Pool             { return nil }

// TestDeleteAllSnapshots_SkipsReservedBuckets 只清理真实租户；保留功能桶不被触碰。
func TestDeleteAllSnapshots_SkipsReservedBuckets(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	mk := func(p string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(root, p), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", p, err)
		}
	}
	mk("ak-owner1/meta/index")
	mk("meta")
	mk("user")
	mk(".__gc")
	// 真实租户的快照：必须被删。
	snap := filepath.Join(root, "ak-owner1/meta/index", "ak-owner1.json")
	if err := os.WriteFile(snap, []byte("{}"), 0o600); err != nil {
		t.Fatalf("写快照: %v", err)
	}

	baseRoot, rerr := storage.OpenRoot(root)
	if rerr != nil {
		t.Fatalf("OpenRoot: %v", rerr)
	}
	t.Cleanup(func() { _ = baseRoot.Close() })

	var mu sync.Mutex
	var asked []string
	ix := &searchIndex{
		tenant0: func(owner string) *storage.Tenant {
			mu.Lock()
			asked = append(asked, owner)
			mu.Unlock()
			tnt, terr := storage.OpenTenant(baseRoot, owner)
			if terr != nil {
				return nil
			}
			// Windows：租户句柄持有 os.Root ⇒ 必须在 TempDir 清理前关掉
			// （本 cleanup 后注册即先执行）。
			t.Cleanup(func() { _ = tnt.Root().Close() })
			return tnt
		},
		volSet: func() VolumeSet { return tenantFilterVolSet{root: root} },
	}

	ix.deleteAllSnapshots()

	mu.Lock()
	defer mu.Unlock()
	for _, name := range asked {
		if name == "meta" || name == "user" || name == ".__gc" {
			t.Fatalf("不得把保留桶/内部目录当租户（实际询问了 %q，全部=%v）", name, asked)
		}
	}
	if _, err := os.Stat(snap); err == nil {
		t.Fatal("真实租户的索引快照应被删除")
	}
}
