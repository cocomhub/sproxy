// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

type cacheScopeFixture struct {
	base, storage, cacheDir string
}

func prepareCacheScopeFixture(t *testing.T, withAwaiting bool) cacheScopeFixture {
	t.Helper()
	base := canonicalRootPath(t.TempDir())
	storage := filepath.Join(base, "storage")
	cacheDir := filepath.Join(base, "cache-disk")
	mustMkdir(t, filepath.Join(storage, "meta", "cache"))
	mustMkdir(t, cacheDir)
	store, err := cache.OpenStore(filepath.Join(storage, "meta", "cache", "pool.json"))
	if err != nil {
		t.Fatal(err)
	}
	pool, err := cache.Open(cache.Config{
		Storages:      []cache.Storage{{Index: 0, Root: cacheDir, MaxBytes: 1 << 30}},
		Store:         store,
		Watermark:     0.9,
		MaxEntryBytes: 1 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	commitCacheEntry := func(path, payload string, state cache.State) {
		ref := cache.EntryRef{Owner: "alice", Volume: "mydisk", Path: path}
		h, berr := pool.BeginWrite(ref, int64(len(payload)))
		if berr != nil {
			t.Fatal(berr)
		}
		if _, werr := h.Write([]byte(payload)); werr != nil {
			h.Abort()
			t.Fatal(werr)
		}
		if cerr := h.Commit(int64(len(payload)), state); cerr != nil {
			t.Fatal(cerr)
		}
	}
	if withAwaiting {
		commitCacheEntry("alice/user/pending.txt", "pending-cache", cache.StateAwaitingUpload)
	}
	commitCacheEntry("alice/user/clean.txt", "clean-cache", cache.StateClean)
	if ferr := store.Flush(); ferr != nil {
		t.Fatal(ferr)
	}
	if cerr := pool.Close(); cerr != nil {
		t.Fatal(cerr)
	}
	return cacheScopeFixture{base: base, storage: storage, cacheDir: cacheDir}
}

func (f cacheScopeFixture) cfg() *config.Config {
	return &config.Config{
		StorageRoot: f.storage, ConfigVersion: 1,
		CachePools: []config.CachePoolConfig{{Name: "pool", Storages: []config.CacheStorageConfig{{Path: f.cacheDir}}}},
	}
}

func cacheScopeArchive(t *testing.T, f cacheScopeFixture, scope CacheScope, archive string) (Manifest, error) {
	t.Helper()
	plan, err := BuildPlanWithOptions(f.cfg(), ProfileFull, PlanOptions{CacheScope: scope})
	if err != nil {
		return Manifest{}, err
	}
	out, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	manifest, createErr := Create(context.Background(), plan, CreateOptions{
		ToolVersion: "test", ConfigVersion: 1, ConfigPath: "sproxy.yaml",
		ConfigData: []byte("storage_root: " + f.storage + "\n"), CreatedAt: time.Unix(1700000000, 0),
	}, out)
	if createErr != nil {
		_ = out.Close()
		return Manifest{}, createErr
	}
	if cerr := out.Close(); cerr != nil {
		t.Fatal(cerr)
	}
	return manifest, nil
}

func TestCreate_CacheScopePendingOnlyArchivesAwaitingUpload(t *testing.T) {
	t.Parallel()
	f := prepareCacheScopeFixture(t, true)
	manifest, err := cacheScopeArchive(t, f, CacheScopePending, filepath.Join(f.base, "pending.tar.gz"))
	if err != nil {
		t.Fatalf("Create pending: %v", err)
	}
	var pendingIncluded, cleanIncluded bool
	for _, e := range manifest.Entries {
		if e.Root != "cache:pool:0" {
			continue
		}
		if strings.HasSuffix(e.Path, "pending.txt") {
			pendingIncluded = true
		}
		if strings.HasSuffix(e.Path, "clean.txt") {
			cleanIncluded = true
		}
	}
	if !pendingIncluded {
		t.Fatalf("pending scope 应归档 awaiting_upload 文件: %+v", manifest.Entries)
	}
	if cleanIncluded {
		t.Fatalf("pending scope 不应归档 clean 派生缓存")
	}
	newStorage := filepath.Join(f.base, "new-storage")
	newCache := filepath.Join(f.base, "new-cache")
	if _, err := ApplyRestore(context.Background(), filepath.Join(f.base, "pending.tar.gz"), RestoreOptions{
		TargetMap:   map[string]string{"storage": newStorage, "cache:pool:0": newCache},
		ConfigOut:   filepath.Join(f.base, "new.yaml"),
		JournalPath: filepath.Join(f.base, "pending-journal.json"),
	}); err != nil {
		t.Fatalf("restore pending: %v", err)
	}
	if data, rerr := os.ReadFile(filepath.Join(newCache, "mydisk", "alice", "user", "pending.txt")); rerr != nil || string(data) != "pending-cache" {
		t.Fatalf("awaiting_upload 文件未恢复: %v %q", rerr, data)
	}
	if _, rerr := os.Stat(filepath.Join(newCache, "mydisk", "alice", "user", "clean.txt")); !os.IsNotExist(rerr) {
		t.Fatalf("clean 缓存不应被恢复: %v", rerr)
	}
	store, oerr := cache.OpenStore(filepath.Join(newStorage, "meta", "cache", "pool.json"))
	if oerr != nil {
		t.Fatalf("打开恢复后状态库: %v", oerr)
	}
	foundAwait := false
	store.Range(func(e cache.Entry) bool {
		if e.Path == "alice/user/pending.txt" && e.State == cache.StateAwaitingUpload {
			foundAwait = true
		}
		return true
	})
	if !foundAwait {
		t.Fatal("恢复后 awaiting_upload 状态丢失")
	}
}

func TestCreate_CacheScopeConfigExcludesContentAndRejectsPending(t *testing.T) {
	t.Parallel()
	withPending := prepareCacheScopeFixture(t, true)
	if _, err := cacheScopeArchive(t, withPending, CacheScopeConfig, filepath.Join(withPending.base, "config-reject.tar.gz")); err == nil || !strings.Contains(err.Error(), "cache-scope=config") {
		t.Fatalf("config scope 存在 awaiting_upload 应拒绝, got %v", err)
	}
	cleanOnly := prepareCacheScopeFixture(t, false)
	manifest, err := cacheScopeArchive(t, cleanOnly, CacheScopeConfig, filepath.Join(cleanOnly.base, "config-only.tar.gz"))
	if err != nil {
		t.Fatalf("Create config scope: %v", err)
	}
	for _, e := range manifest.Entries {
		if e.Root == "cache:pool:0" {
			t.Fatalf("config scope 不应归档缓存物理条目: %+v", e)
		}
	}
	newStorage := filepath.Join(cleanOnly.base, "new-storage")
	newCache := filepath.Join(cleanOnly.base, "new-cache")
	if _, err := ApplyRestore(context.Background(), filepath.Join(cleanOnly.base, "config-only.tar.gz"), RestoreOptions{
		TargetMap:   map[string]string{"storage": newStorage, "cache:pool:0": newCache},
		ConfigOut:   filepath.Join(cleanOnly.base, "config-new.yaml"),
		JournalPath: filepath.Join(cleanOnly.base, "config-journal.json"),
	}); err != nil {
		t.Fatalf("restore config scope: %v", err)
	}
	if _, serr := os.Stat(filepath.Join(newCache, "mydisk", "alice", "user", "clean.txt")); !os.IsNotExist(serr) {
		t.Fatalf("config scope 不应恢复缓存物理文件: %v", serr)
	}
}

func TestBuildPlan_RejectsInvalidCacheScope(t *testing.T) {
	t.Parallel()
	f := prepareCacheScopeFixture(t, false)
	if _, err := BuildPlanWithOptions(f.cfg(), ProfileFull, PlanOptions{CacheScope: CacheScope("bogus")}); err == nil || !strings.Contains(err.Error(), "不支持的 cache-scope") {
		t.Fatalf("非法 cache-scope 应拒绝, got %v", err)
	}
}
