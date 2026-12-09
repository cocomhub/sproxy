// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/volumecache"

	"github.com/cocomhub/sproxy/pkg/server/uservolume"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
	"github.com/cocomhub/sproxy/pkg/volume/capacity"
)

// TestUserVolumeCreate_CrossOwnerFailureRestoresExistingFacts 失败尝试确实进入装饰后
// 才失败（并发窗口的等价构造）：既有 B 卷缓存登记必须按快照原样恢复，不得被 A 的失败
// 尝试清掉（全局 name 维度 vs store (owner,name) 维度的键空间修复）。
func TestUserVolumeCreate_CrossOwnerFailureRestoresExistingFacts(t *testing.T) {
	// sproxy:serial: 走真实装配（install 进程级 FS 装饰器）+ 建卷 handler，无法并行。
	registerUserVolTestBackend()
	cfg := Default()
	cfg.StorageRoot = t.TempDir()
	cfg.Volumes = []VolumeConfig{{Name: "main", Root: cfg.StorageRoot}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("cfg.Validate: %v", err)
	}
	h := buildVolSetHandlers(t, cfg)
	h.wireBackup()
	h.wireVersioning()
	h.wireVolumeExport()
	h.wireUserVolumeView()
	store := uservolume.New(cfg.StorageRoot)
	w := newCacheWiringFixture(t, func(c *Config) { c.StorageRoot = cfg.StorageRoot })
	h.cacheWiring = w
	h.wireUserVolumeView()
	h.SetUserVolumeStore(store)
	t.Cleanup(func() {
		capacity.SetFSDecorator(nil)
		_ = w.Close()
	})
	w.Install()
	w.StartVerify(&stubVerifyViews{view: &extFS{files: map[string]string{}}})

	// B 的缓存登记（不落 store/卷集，等价于并发窗口里「登记已完成、注册尚未完成」）。
	w.NoteVolume("bob", volume.Volume{Name: "shared", Type: "webdav", DirectLink: true, Extra: cacheWiringExtra(true)})
	before := w.Decorate("shared", &extFS{files: map[string]string{}}).(*cache.CachedFS)
	pool := w.PoolByName(cacheWiringTestPool)
	if before == nil || pool == nil || !pool.VerifyRunning() {
		t.Fatal("前置：B 的装饰器与核对应就绪")
	}

	// A 的同名建卷进入装饰后才失败（存储注入失败）。
	store.SetCreateFailHook(func(_, name string) error {
		if name == "shared" {
			return errors.New("注入的存储写入失败")
		}
		return nil
	})
	mux := userVolWrap(h, "alice")
	body := `{"name":"shared","type":"` + userVolumeTestType + `","extra":{"cache":{"pool":"` +
		cacheWiringTestPool + `","persist_private":true}}}`
	req := httptest.NewRequest(http.MethodPost, "/api/volumes/user", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("A 同名建卷 = %d body=%s", rec.Code, rec.Body.String())
	}
	if got := w.CachedFSForTest("shared"); got != before {
		t.Fatal("失败尝试后必须恢复 B 的装饰器实例")
	}
	info, ok := w.VolumeInfo("shared")
	if !ok {
		t.Fatal("失败尝试后必须恢复 B 的卷事实")
	}
	ex, configured, err := volumecache.VolumeCacheExtra("shared", info.VolumeCacheInfoExtra())
	if err != nil || !configured || !ex.PersistPrivate {
		t.Fatalf("恢复的应为 B 的 extra（persist_private=true），got %+v", ex)
	}
	if !pool.VerifyRunning() {
		t.Fatal("失败尝试后 B 的核对 worker 必须仍在运行")
	}
	if bound, running, _ := w.VerifyBindingForTest(cacheWiringTestPool); !running || bound != "shared" {
		t.Fatalf("恢复后 worker 绑定应保持（bound=%q running=%v）", bound, running)
	}
}

// TestUserVolumeCreate_CrossOwnerSameNameKeepsExisting 跨 owner 同名卷：B 已登记且核对
// 在跑，A 的同名建卷请求必须 409 且不得动 B 的事实/装饰器/worker（安全审查 HIGH：
// 缓存登记是全局 name 维度，store 是 (owner,name) 维度）。
func TestUserVolumeCreate_CrossOwnerSameNameKeepsExisting(t *testing.T) {
	// sproxy:serial: 走真实装配（install 进程级 FS 装饰器）+ 建卷 handler，无法并行。
	registerUserVolTestBackend()
	cfg := Default()
	cfg.StorageRoot = t.TempDir()
	cfg.Volumes = []VolumeConfig{{Name: "main", Root: cfg.StorageRoot}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("cfg.Validate: %v", err)
	}
	h := buildVolSetHandlers(t, cfg)
	h.wireBackup()
	h.wireVersioning()
	h.wireVolumeExport()
	h.wireUserVolumeView()
	w := newCacheWiringFixture(t, func(c *Config) { c.StorageRoot = cfg.StorageRoot })
	h.cacheWiring = w
	h.wireUserVolumeView()
	h.SetUserVolumeStore(uservolume.New(cfg.StorageRoot))
	t.Cleanup(func() {
		capacity.SetFSDecorator(nil)
		_ = w.Close()
	})
	w.Install()
	w.StartVerify(&stubVerifyViews{view: &extFS{files: map[string]string{}}})

	create := func(actor, name string) *httptest.ResponseRecorder {
		mux := userVolWrap(h, actor)
		body := `{"name":"` + name + `","type":"` + userVolumeTestType + `","extra":{"cache":{"pool":"` +
			cacheWiringTestPool + `","persist_private":true}}}`
		req := httptest.NewRequest(http.MethodPost, "/api/volumes/user", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	if rec := create("bob", "shared-vol"); rec.Code != http.StatusOK {
		t.Fatalf("bob 建卷 = %d body=%s", rec.Code, rec.Body.String())
	}
	before := w.CachedFSForTest("shared-vol")
	pool := w.PoolByName(cacheWiringTestPool)
	if before == nil || pool == nil || !pool.VerifyRunning() {
		t.Fatal("前置：B 的装饰器与核对 worker 应就绪")
	}

	if rec := create("alice", "shared-vol"); rec.Code != http.StatusConflict {
		t.Fatalf("alice 同名建卷 = %d, want 409 body=%s", rec.Code, rec.Body.String())
	}
	if got := w.CachedFSForTest("shared-vol"); got != before {
		t.Fatal("跨 owner 同名失败不得替换 B 的缓存装饰器")
	}
	if _, ok := w.VolumeInfo("shared-vol"); !ok {
		t.Fatal("跨 owner 同名失败不得清除 B 的缓存事实")
	}
	if !pool.VerifyRunning() {
		t.Fatal("跨 owner 同名失败不得停掉 B 的核对 worker")
	}
	if bound, running, _ := w.VerifyBindingForTest(cacheWiringTestPool); !running || bound != "shared-vol" {
		t.Fatalf("B 的 worker 绑定应保持（bound=%q running=%v）", bound, running)
	}
}
