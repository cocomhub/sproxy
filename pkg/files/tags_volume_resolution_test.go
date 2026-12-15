// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// tags_volume_resolution_test.go 钉住「打标卷解析单一协商点」（2026-12-03）。
//
// 真机缺陷：tags 打标只在内存生效，网盘侧 meta blob 的 md5/mtime 完全不变
// （`BaiduPCS-Go ls -l` 实测）⇒ 重启丢失、违反「meta 跟随数据」。
//
// 根因：`tagBackendFor` 用 `locateForRead` 判卷，而它**依赖卷索引**；外部卷新上传文件
// 不在索引里 ⇒ 协商失败 ⇒ 落到本地 `.tags` 兜底，**永远到不了卷原生 meta**。
//
// 本文件锁住：协商必须基于**卷能力**，而不是"索引命中"。

import (
	"context"
	"errors"
	"maps"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files/meta"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// fakeNativeFS 同时满足 `sync.FS` + `meta.Provider` + `MetaExtraUpdater`
// （= secretdata / trusted 形态）。
type fakeNativeFS struct {
	syncpkg.FS // 其余方法走 nil 嵌入（测试不调用）
	nat        *fakeNative
}

func (f fakeNativeFS) FileMeta(ctx context.Context, rel string) (*meta.FileMeta, error) {
	return f.nat.FileMeta(ctx, rel)
}

func (f fakeNativeFS) UpdateMetaExtra(ctx context.Context, rel string, kv map[string]any) error {
	return f.nat.UpdateMetaExtra(ctx, rel, kv)
}

// plainFS 只有 FS、**没有**原生 meta（= 裸外部卷 s3/baidupcs 形态）。
type plainFS struct{ syncpkg.FS }

// TestTagBackendForVolume_NativeMeta **本缺陷的核心回归锁**：
// 外部卷自带原生 meta ⇒ 必须选 `nativeMetaTags`，**不得**回落到本地 `.tags`。
func TestTagBackendForVolume_NativeMeta(t *testing.T) {
	t.Parallel()
	nat := &fakeNative{}
	got := tagBackendForVolume(tagVolume{Name: "ext", FS: fakeNativeFS{nat: nat}}, nil, "alice", "testdata/x.bin")
	if _, ok := got.(nativeMetaTags); !ok {
		t.Fatalf("外部卷有原生 meta 应选 nativeMetaTags, got %T", got)
	}
	if err := got.store(context.Background(), []string{"t1", "t2"}); err != nil {
		t.Fatalf("store: %v", err)
	}
	if raw, ok := nat.extra[extraTagsKey]; !ok || raw == nil {
		t.Fatalf("应写入卷原生 meta Extra[%s], got %v", extraTagsKey, nat.extra)
	}
	if tags := got.load(context.Background()); len(tags) != 2 {
		t.Fatalf("应读回 2 个标签, got %v", tags)
	}
}

// TestTagBackendForVolume_PlainExternalFS 外部卷**无**原生 meta ⇒ `fsMetaTags`
// （写该卷 `.meta`），**不得**回落本地 `.tags`。
func TestTagBackendForVolume_PlainExternalFS(t *testing.T) {
	t.Parallel()
	got := tagBackendForVolume(tagVolume{Name: "ext", FS: plainFS{}}, nil, "alice", "testdata/x.bin")
	if _, ok := got.(fsMetaTags); !ok {
		t.Fatalf("裸外部卷应选 fsMetaTags, got %T", got)
	}
}

// TestTagBackendForVolume_Unresolved 无法解析 ⇒ 兜底 `.tags`（保持既有语义）。
func TestTagBackendForVolume_Unresolved(t *testing.T) {
	t.Parallel()
	got := tagBackendForVolume(tagVolume{}, nil, "alice", "a.txt")
	if _, ok := got.(fileTags); !ok {
		t.Fatalf("无法解析应兜底 fileTags, got %T", got)
	}
}

// recordingExternalOps 记录 ExternalStat 调用并恒定报告存在。
type recordingExternalOps struct {
	ExternalVolumeOps
	existsFor string
	calls     []string
}

func (r *recordingExternalOps) ExternalStat(_ context.Context, _, volName, remotePath string) (int64, string, error) {
	r.calls = append(r.calls, volName+"|"+remotePath)
	if r.existsFor == volName {
		return 1, "", nil
	}
	return -1, "", nil
}

// TestResolveTagVolume_ExternalStatFallback 索引未命中（外部卷新上传文件）⇒
// 必须经 `ExternalStat` 探测命中，且传入**用户可见路径**（剥 `user/`，见 #1597）。
func TestResolveTagVolume_ExternalStatFallback(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableVolumes(t, "main", "ext")
	ops := &recordingExternalOps{existsFor: "ext"}
	env.externalOps = ops
	env.rebuild()

	got, ok := env.svc.resolveTagVolume(context.Background(), "alice", "user/testdata/x.bin")
	if !ok {
		t.Fatal("索引未命中时 ExternalStat 命中应解析成功")
	}
	if got.Name != "ext" {
		t.Fatalf("应解析到外部卷 ext, got %q", got.Name)
	}
	found := false
	for _, c := range ops.calls {
		if c == "ext|testdata/x.bin" {
			found = true
		}
		if c != "main|testdata/x.bin" && c != "ext|testdata/x.bin" {
			t.Fatalf("ExternalStat 路径必须剥掉 user/ 前缀, got %q", c)
		}
	}
	if !found {
		t.Fatalf("应探测到 ext|testdata/x.bin, got %v", ops.calls)
	}
}

// TestResolveTagVolume_NotFound 全不命中 ⇒ false（调用方回落）。
func TestResolveTagVolume_NotFound(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableVolumes(t, "main", "ext")
	env.externalOps = &recordingExternalOps{}
	env.rebuild()

	if _, ok := env.svc.resolveTagVolume(context.Background(), "alice", "user/nope.bin"); ok {
		t.Fatal("全不命中应返回 false")
	}
}

// 编译期确认 fakeNativeFS 满足所需能力。
var (
	_ syncpkg.MetaExtraUpdater = fakeNativeFS{}
	_ volume.Volume            = volume.Volume{}
)

// volRelRecordingNative 记录 UpdateMetaExtra/FileMeta 收到的 rel（用于锁"卷内完整路径"契约）。
type volRelRecordingNative struct {
	extra map[string]any
	last  string
}

func (v *volRelRecordingNative) FileMeta(_ context.Context, rel string) (*meta.FileMeta, error) {
	v.last = rel
	if v.extra == nil {
		return nil, errors.New("no meta")
	}
	return &meta.FileMeta{Extra: v.extra}, nil
}

func (v *volRelRecordingNative) UpdateMetaExtra(_ context.Context, rel string, kv map[string]any) error {
	v.last = rel
	if v.extra == nil {
		v.extra = map[string]any{}
	}
	maps.Copy(v.extra, kv)
	return nil
}

// volRelNativeFS 暴露该记录器（满足 sync.FS + meta.Provider + MetaExtraUpdater）。
type volRelNativeFS struct {
	syncpkg.FS
	nat *volRelRecordingNative
}

func (f volRelNativeFS) FileMeta(ctx context.Context, rel string) (*meta.FileMeta, error) {
	return f.nat.FileMeta(ctx, rel)
}

func (f volRelNativeFS) UpdateMetaExtra(ctx context.Context, rel string, kv map[string]any) error {
	return f.nat.UpdateMetaExtra(ctx, rel, kv)
}

// TestNativeMetaTags_UsesVolumeRelWithOwnerPrefix **根因回归锁**（2026-12-03 真机）：
// secretdata 的索引键是「容器逻辑路径 + basename」，而容器逻辑路径**含 owner 前缀**
// （`ak-xxx/user/testdata`）⇒ 打标必须用 `<owner>/user/<rel>`，否则索引不命中 ⇒ 500
// 「标签保存失败」（真实原因被 `applyTagsToStoreAndIndex` 丢弃，见同一 PR 的可观测性修复）。
func TestNativeMetaTags_UsesVolumeRelWithOwnerPrefix(t *testing.T) {
	t.Parallel()
	nat := &volRelRecordingNative{}
	b := tagBackendForVolume(tagVolume{Name: "ext", FS: volRelNativeFS{nat: nat}}, nil, "alice", "testdata/x.bin")
	if _, ok := b.(nativeMetaTags); !ok {
		t.Fatalf("应选 nativeMetaTags, got %T", b)
	}
	if err := b.store(context.Background(), []string{"t1"}); err != nil {
		t.Fatalf("store: %v", err)
	}
	want := "alice/user/testdata/x.bin"
	if nat.last != want {
		t.Fatalf("卷内路径必须含 owner 前缀: want %q, got %q", want, nat.last)
	}
}

// ownerFSVolumeSet 是仅实现 owner-scoped 外部 FS 能力的卷集替身。
type ownerFSVolumeSet struct {
	VolumeSet
	wantOwner, wantVol string
	gotOwner, gotVol   string
}

func (f *ownerFSVolumeSet) ExternalFS(owner, name string) syncpkg.FS {
	f.gotOwner, f.gotVol = owner, name
	if owner == f.wantOwner && name == f.wantVol {
		return plainFS{}
	}
	return nil
}

// TestExternalTagVolume_PrefersOwnerScopedProvider 打标外部卷 FS 应优先走 owner-scoped 能力。
func TestExternalTagVolume_PrefersOwnerScopedProvider(t *testing.T) {
	t.Parallel()
	vs := &ownerFSVolumeSet{wantOwner: "alice", wantVol: "shared"}
	got := (&Service{}).externalTagVolume("alice", vs, "shared")
	if vs.gotOwner != "alice" || vs.gotVol != "shared" {
		t.Fatalf("应以 owner-scoped 调用, got (%q,%q)", vs.gotOwner, vs.gotVol)
	}
	if got.FS == nil {
		t.Fatal("owner-scoped 能力命中时 FS 不得为空")
	}
	got = (&Service{}).externalTagVolume("bob", vs, "shared")
	if got.FS != nil {
		t.Fatal("其它 owner 不应命中 alice 的卷")
	}
}
