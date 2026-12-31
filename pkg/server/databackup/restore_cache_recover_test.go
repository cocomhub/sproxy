// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

func TestApplyRestore_CacheAwaitingUploadConsumedByRecover(t *testing.T) {
	t.Parallel()
	base := canonicalRootPath(t.TempDir())
	storage := filepath.Join(base, "storage")
	cacheDir := filepath.Join(base, "cache-disk")
	mustMkdir(t, filepath.Join(storage, "meta", "cache"))
	mustMkdir(t, cacheDir)
	storeOld, storeErr := cache.OpenStore(filepath.Join(storage, "meta", "cache", "pool.json"))
	if storeErr != nil {
		t.Fatal(storeErr)
	}
	poolOld, poolErr := cache.Open(cache.Config{
		Storages:      []cache.Storage{{Index: 0, Root: cacheDir, MaxBytes: 1 << 30}},
		Store:         storeOld,
		Watermark:     0.9,
		MaxEntryBytes: 1 << 20,
	})
	if poolErr != nil {
		t.Fatal(poolErr)
	}
	ref := cache.EntryRef{Owner: "alice", Volume: "mydisk", Path: "alice/user/pending.txt"}
	payload := "restored-cache-payload"
	h, beginErr := poolOld.BeginWrite(ref, int64(len(payload)))
	if beginErr != nil {
		t.Fatal(beginErr)
	}
	if _, werr := h.Write([]byte(payload)); werr != nil {
		h.Abort()
		t.Fatal(werr)
	}
	if cerr := h.Commit(int64(len(payload)), cache.StateAwaitingUpload); cerr != nil {
		t.Fatal(cerr)
	}
	if ferr := storeOld.Flush(); ferr != nil {
		t.Fatal(ferr)
	}
	if closeErr := poolOld.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	cfg := &config.Config{
		StorageRoot: storage, ConfigVersion: 1,
		CachePools: []config.CachePoolConfig{{
			Name: "pool", Storages: []config.CacheStorageConfig{{Path: cacheDir}},
		}},
	}
	plan, planErr := BuildPlan(cfg, ProfileFull)
	if planErr != nil {
		t.Fatal(planErr)
	}
	cfgData := []byte("storage_root: " + storage + "\nconfig_version: 1\ncache_pools:\n  - name: pool\n    storages:\n      - path: " + cacheDir + "\n")
	archive := filepath.Join(base, "cache-recover.tar.gz")
	f, createFileErr := os.Create(archive)
	if createFileErr != nil {
		t.Fatal(createFileErr)
	}
	if _, createErr := Create(context.Background(), plan, CreateOptions{
		ToolVersion: "test", ConfigVersion: 1, ConfigPath: "sproxy.yaml", ConfigData: cfgData,
		CreatedAt: time.Unix(1700000000, 0),
	}, f); createErr != nil {
		_ = f.Close()
		t.Fatalf("Create: %v", createErr)
	}
	if closeErr := f.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	newStorage := filepath.Join(base, "new-storage")
	newCache := filepath.Join(base, "new-cache-disk")
	if _, restoreErr := ApplyRestore(context.Background(), archive, RestoreOptions{
		TargetMap:   map[string]string{"storage": newStorage, "cache:pool:0": newCache},
		ConfigOut:   filepath.Join(base, "new.yaml"),
		JournalPath: filepath.Join(base, "journal.json"),
	}); restoreErr != nil {
		t.Fatalf("ApplyRestore: %v", restoreErr)
	}
	storeNew, newStoreErr := cache.OpenStore(filepath.Join(newStorage, "meta", "cache", "pool.json"))
	if newStoreErr != nil {
		t.Fatal(newStoreErr)
	}
	poolNew, newPoolErr := cache.Open(cache.Config{
		Storages:      []cache.Storage{{Index: 0, Root: newCache, MaxBytes: 1 << 30}},
		Store:         storeNew,
		Watermark:     0.9,
		MaxEntryBytes: 1 << 20,
	})
	if newPoolErr != nil {
		t.Fatal(newPoolErr)
	}
	t.Cleanup(func() { _ = poolNew.Close() })
	var uploadedRef cache.EntryRef
	var uploadedContent string
	mgr := cache.NewRecoverManager(poolNew, func(_ context.Context, got cache.EntryRef, localPath string) error {
		uploadedRef = got
		data, rerr := os.ReadFile(localPath)
		if rerr != nil {
			return rerr
		}
		uploadedContent = string(data)
		return nil
	})
	n, recErr := mgr.Recover(context.Background())
	if recErr != nil || n != 1 {
		t.Fatalf("Recover n=%d err=%v", n, recErr)
	}
	if uploadedRef != ref || uploadedContent != payload {
		t.Fatalf("恢复后补传未读到正确条目/内容: ref=%+v content=%q", uploadedRef, uploadedContent)
	}
	entry, ok := poolNew.Lookup(ref)
	if !ok || entry.State != cache.StateClean {
		t.Fatalf("补传成功后条目应转 clean: ok=%v entry=%+v", ok, entry)
	}
}
