// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumecache

// error_mapping_and_verify_view_gaps_test.go 补齐：
//   - cachePoolErrorStatus / cachePoolErrorText / cachePoolErrorCategory /
//     cacheEntryDeleteErrorText / cachePurgeErrorCategory 的全部哨兵映射与默认分支；
//   - logCachePurgeError 日志器 nil 兜底；
//   - boundVerifyView（0%）/ resolveVerifyView（40%）/ compositeVolumeInfo（41.7%）：
//     bound Set 的 owner-aware 视图解析、段→实例键→视图回落、用户卷 store 与 Set 卷事实解析。

import (
	"errors"
	"net/http"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/uservolume"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

func TestCacheErrorMappings_AllSentinels(t *testing.T) {
	t.Parallel()
	statusCases := []struct {
		err  error
		want int
	}{
		{cache.ErrEntryNotFound, http.StatusNotFound},
		{ErrCachePoolNotFound, http.StatusNotFound},
		{cache.ErrAwaitingUploadPending, http.StatusConflict},
		{cache.ErrRebuilding, http.StatusConflict},
		{ErrCachePoolExists, http.StatusConflict},
		{ErrCachePoolInUse, http.StatusConflict},
		{ErrCachePoolNotOwned, http.StatusForbidden},
		{cache.ErrPoolClosed, http.StatusServiceUnavailable},
		{errors.New("other"), http.StatusInternalServerError},
	}
	for _, c := range statusCases {
		if got := cachePoolErrorStatus(c.err); got != c.want {
			t.Fatalf("cachePoolErrorStatus(%v)=%d want %d", c.err, got, c.want)
		}
	}

	textCases := []struct {
		err  error
		want string
	}{
		{cache.ErrAwaitingUploadPending, "池内存在尚未补传远端的 awaiting_upload 条目；确认远端内容正确后使用 force=true 删除"},
		{ErrCachePoolInUse, "缓存池仍被卷引用，需先修改卷的 extra.cache.pool 或删除卷"},
		{ErrCachePoolNotOwned, ErrCachePoolNotOwned.Error()},
		{ErrCachePoolNotFound, "缓存池不存在"},
		{cache.ErrRebuilding, "缓存池正在重建或已关闭，请稍后重试"},
		{cache.ErrPoolClosed, "缓存池正在重建或已关闭，请稍后重试"},
		{errors.New("other"), "操作失败"},
	}
	for _, c := range textCases {
		if got := cachePoolErrorText(c.err); got != c.want {
			t.Fatalf("cachePoolErrorText(%v)=%q want %q", c.err, got, c.want)
		}
	}

	catCases := []struct {
		err  error
		want string
	}{
		{ErrCachePoolExists, "exists"},
		{ErrCachePoolInUse, "in_use"},
		{ErrCachePoolNotOwned, "not_ui_owned"},
		{cache.ErrAwaitingUploadPending, "awaiting_upload_pending"},
		{cache.ErrEntryNotFound, "entry_not_found"},
		{cache.ErrRebuilding, "pool_unavailable"},
		{cache.ErrPoolClosed, "pool_unavailable"},
		{errors.New("other"), "failed"},
	}
	for _, c := range catCases {
		if got := cachePoolErrorCategory(c.err); got != c.want {
			t.Fatalf("cachePoolErrorCategory(%v)=%q want %q", c.err, got, c.want)
		}
	}

	delCases := []struct {
		err  error
		want string
	}{
		{cache.ErrAwaitingUploadPending, "该条目是尚未补传远端的唯一副本；确认远端内容正确后使用 force=true 丢弃"},
		{cache.ErrEntryNotFound, "缓存条目不存在"},
		{errors.New("other"), "删除缓存条目失败"},
	}
	for _, c := range delCases {
		if got := cacheEntryDeleteErrorText(c.err); got != c.want {
			t.Fatalf("cacheEntryDeleteErrorText(%v)=%q want %q", c.err, got, c.want)
		}
	}

	purgeCases := []struct {
		err  error
		want string
	}{
		{cache.ErrAwaitingUploadPending, "awaiting_upload_pending"},
		{cache.ErrRebuilding, "rebuilding"},
		{cache.ErrPoolClosed, "pool_closed"},
		{errors.New("other"), "purge_failed"},
	}
	for _, c := range purgeCases {
		if got := cachePurgeErrorCategory(c.err); got != c.want {
			t.Fatalf("cachePurgeErrorCategory(%v)=%q want %q", c.err, got, c.want)
		}
	}

	// 日志器 nil 兜底：不 panic。
	(&Service{}).logCachePurgeError("vol", errors.New("boom"))
}

type fakeCacheStorageVolume struct {
	name string
	fs   syncpkg.FS
}

func (f fakeCacheStorageVolume) Name() string      { return f.name }
func (f fakeCacheStorageVolume) Kind() volume.Kind { return volume.KindStorage }
func (f fakeCacheStorageVolume) FS() syncpkg.FS    { return f.fs }
func (f fakeCacheStorageVolume) Close() error      { return nil }

func TestBoundVerifyViewAndResolveVerifyView(t *testing.T) {
	t.Parallel()
	// nil Set ⇒ boundVerifyView false。
	wNil := &Service{}
	if _, ok := wNil.boundVerifyView(volumeCacheInfo{owner: "alice", display: "ext"}); ok {
		t.Fatal("未绑定 Set 时 boundVerifyView 应 false")
	}

	fs := syncpkg.NewLocalFS(t.TempDir(), testLogger())
	set := registry.NewSet(nil, nil, nil, nil, "main")
	t.Cleanup(func() { _ = set.Close() })
	if err := set.RegisterStorageVolumeFor("alice", fakeCacheStorageVolume{name: "ext", fs: fs}); err != nil {
		t.Fatalf("RegisterStorageVolumeFor: %v", err)
	}
	w := &Service{}
	w.d.VolSet = func() *registry.Set { return set }
	w.infos.Store("alice/ext", volumeCacheInfo{owner: "alice", display: "ext"})

	got, ok := w.resolveVerifyView(nil, "alice/ext")
	if !ok || got == nil {
		t.Fatalf("bound Set owner-aware 视图应命中: ok=%v fs=%v", ok, got)
	}
	// boundVerifyView 对未登记卷 fail-closed。
	if _, found := w.boundVerifyView(volumeCacheInfo{owner: "alice", display: "ghost"}); found {
		t.Fatal("未登记卷 boundVerifyView 应 false")
	}

	// 段映射（segmentKeys）+ bound 未命中 ⇒ 回落 views.VolumeView(key)。
	w2 := &Service{segmentKeys: map[string]string{}}
	w2.infos.Store("alice/ext2", volumeCacheInfo{owner: "alice", display: "ext2"})
	w2.mu.Lock()
	w2.segmentKeys["seg2"] = "alice/ext2"
	w2.mu.Unlock()
	views := &stubVerifyViews{entry: fs}
	got, ok = w2.resolveVerifyView(views, "seg2")
	if !ok || got == nil {
		t.Fatalf("段映射回落 views 应命中: ok=%v", ok)
	}
	// 未知段：VolumeInfo 未命中 ⇒ 直接回落 views.VolumeView(segment)。
	got, ok = w2.resolveVerifyView(views, "unknown-seg")
	if !ok || got == nil {
		t.Fatalf("未知段回落 views 应命中: ok=%v", ok)
	}
	// 未知段且 views=nil ⇒ false。
	if _, ok := w2.resolveVerifyView(nil, "unknown-seg"); ok {
		t.Fatal("未知段且 views=nil 应 false")
	}
}

func TestCompositeVolumeInfo_FromSetAndStore(t *testing.T) {
	t.Parallel()
	// 用户卷 store 解析（owner 维度）。
	store := uservolume.New(t.TempDir())
	if err := store.Create("alice", uservolume.Volume{
		Name: "uvol", Owner: "alice", Type: "webdav",
		Extra: map[string]any{"cache": map[string]any{"enabled": true, "pool": cacheWiringTestPool}},
	}); err != nil {
		t.Fatalf("Create uvol: %v", err)
	}
	w := &Service{}
	w.BindUserVolumeStore(store)
	key := volume.VolumeInstanceKey("alice", "uvol")
	info, ok := w.VolumeInfo(key)
	if !ok || info.display != "uvol" || info.owner != "alice" || info.typ != "webdav" {
		t.Fatalf("用户卷 store 事实不符: %+v ok=%v", info, ok)
	}
	if _, found := w.VolumeInfo(volume.VolumeInstanceKey("alice", "ghost")); found {
		t.Fatal("未知用户卷应 false")
	}

	// 运行时卷集合解析（ByNameFor）。
	set := registry.NewSet([]volume.Volume{{Name: "ext", Type: "webdav", Owner: "alice"}}, nil, nil, nil, "main")
	t.Cleanup(func() { _ = set.Close() })
	w2 := &Service{}
	w2.d.VolSet = func() *registry.Set { return set }
	info, ok = w2.VolumeInfo(volume.VolumeInstanceKey("alice", "ext"))
	if !ok || info.display != "ext" || info.owner != "alice" {
		t.Fatalf("Set 卷事实不符: %+v ok=%v", info, ok)
	}
	if _, found := w2.VolumeInfo(volume.VolumeInstanceKey("alice", "none")); found {
		t.Fatal("Set 中不存在的卷应 false")
	}
}
