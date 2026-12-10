// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// external_tags_meta_test.go 钉住「外部卷的 tags 读-改-写走该卷自己的 meta」
// （2026-12 用户裁定：meta/tags 必须跟随数据——本地清理/重建后不得丢失）。

import (
	"context"
	"errors"
	"maps"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/metastore"
)

// TestExternalMetaTags_RoundTrip 读-改-写：只改 Tags，其它字段（校验基线）原样保留。
func TestExternalMetaTags_RoundTrip(t *testing.T) {
	t.Parallel()
	store := metastore.NewFSStoreRaw(syncpkg.NewLocalFS(t.TempDir(), nil))
	ctx := context.Background()

	sum := sha256Hex([]byte("payload"))
	fm := meta.NewSingleChunk(7, sum, "", "", nil)
	data, merr := meta.Marshal(fm)
	if merr != nil {
		t.Fatalf("marshal: %v", merr)
	}
	if werr := store.Write(ctx, meta.MetaPath("user/a.txt"), data); werr != nil {
		t.Fatalf("预置 meta: %v", werr)
	}

	// 走统一后端 fsMetaTags（裸外部卷的通用逻辑）。
	b := fsMetaTags{st: store, rel: "a.txt"}
	if err := b.store(ctx, []string{"remote", "hot"}); err != nil {
		t.Fatalf("fsMetaTags.store: %v", err)
	}
	got := b.load(ctx)
	// 标签顺序无契约：统一存储后按字典序规范化（与打标接口「自动去重排序」一致）。
	if len(got) != 2 || got[0] != "hot" || got[1] != "remote" {
		t.Fatalf("Tags = %v, want [hot remote]", got)
	}
	// 校验基线必须原样保留（打标不得破坏校验信息）。
	raw, err := store.Read(ctx, meta.MetaPath("user/a.txt"))
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	fm2, uerr := meta.Unmarshal(raw)
	if uerr != nil {
		t.Fatalf("meta 应合法: %v", uerr)
	}
	if fm2.TotalSHA256 != sum || fm2.Size != 7 {
		t.Fatalf("打标不得改动校验字段: sha=%q size=%d", fm2.TotalSHA256, fm2.Size)
	}
}

// TestExternalMetaTags_MissingMetaIsError meta 缺失 ⇒ 明确错误（调用方据此回落 `.tags`）。
func TestExternalMetaTags_MissingMetaIsError(t *testing.T) {
	t.Parallel()
	store := metastore.NewFSStoreRaw(syncpkg.NewLocalFS(t.TempDir(), nil))
	ctx := context.Background()

	nb := fsMetaTags{st: store, rel: "nope.txt"}
	if got := nb.load(ctx); len(got) != 0 {
		t.Fatalf("缺 meta 读应为空, got %v", got)
	}
	if err := nb.store(ctx, []string{"x"}); !errors.Is(err, metastore.ErrNotExist) {
		t.Fatalf("缺 meta 写入应返回 ErrNotExist（拒绝凭空造）, got %v", err)
	}
}

// TestAssertExternalFS 可选能力查询（卷集不支持时调用方按"非外部卷"处理）。
func TestAssertExternalFS(t *testing.T) {
	t.Parallel()
	if _, ok := AssertExternalFS(nil); ok {
		t.Fatal("nil 卷集不应报告支持")
	}
	// 未实现 ExternalFS 的卷集 ⇒ false（用 nil-ish 最小替身）。
	if _, ok := AssertExternalFS(noExternalFSVolumeSet{}); ok {
		t.Fatal("未实现 ExternalFS 的卷集不应报告支持")
	}
}

// noExternalFSVolumeSet 是**不实现** ExternalFS 的最小卷集替身。
type noExternalFSVolumeSet struct{}

func (noExternalFSVolumeSet) Default() volume.Volume              { return volume.Volume{} }
func (noExternalFSVolumeSet) All() []volume.Volume                { return nil }
func (noExternalFSVolumeSet) ByName(string) (volume.Volume, bool) { return volume.Volume{}, false }
func (noExternalFSVolumeSet) Root(string) *storage.Root           { return nil }
func (noExternalFSVolumeSet) HasLocalRoot(string) bool            { return false }
func (noExternalFSVolumeSet) Pool(string) *quota.Pool             { return nil }

// fakeNative 模拟「卷自带原生 meta」（secretdata/trusted 形态）。
type fakeNative struct{ extra map[string]any }

func (f *fakeNative) FileMeta(context.Context, string) (*meta.FileMeta, error) {
	return &meta.FileMeta{Extra: f.extra}, nil
}

func (f *fakeNative) UpdateMetaExtra(ctx context.Context, _ string, kv map[string]any) error {
	if f.extra == nil {
		f.extra = map[string]any{}
	}
	if syncpkg.MetaUpdateModeFrom(ctx) == syncpkg.MetaUpdateDelete {
		for k := range kv {
			delete(f.extra, k)
		}
		return nil
	}
	maps.Copy(f.extra, kv)
	return nil
}

// TestNativeMetaTags_TagsLiveInVolumeMeta 卷自带原生 meta ⇒ 标签进 `Extra["tags"]`，
// **不产生额外 `.meta` 文件**（用户裁定 2026-12）。
func TestNativeMetaTags_TagsLiveInVolumeMeta(t *testing.T) {
	t.Parallel()
	nv := &fakeNative{}
	b := nativeMetaTags{prov: nv, upd: nv, rel: "testdata/x.bin"}
	ctx := context.Background()

	if got := b.load(ctx); len(got) != 0 {
		t.Fatalf("初始应为空, got %v", got)
	}
	if err := b.store(ctx, []string{"t1", "t2"}); err != nil {
		t.Fatalf("store: %v", err)
	}
	// 落点必须是卷原生 meta 的 Extra["tags"]。
	raw, ok := nv.extra["tags"]
	if !ok {
		t.Fatalf("应写入原生 meta 的 Extra[tags], got %v", nv.extra)
	}
	if tags, isSlice := raw.([]string); !isSlice || len(tags) != 2 {
		t.Fatalf("Extra[tags] = %v", raw)
	}
	if got := b.load(ctx); len(got) != 2 || got[0] != "t1" {
		t.Fatalf("读回 = %v, want [t1 t2]", got)
	}
	// 清空 ⇒ 删除该键（Extra 不留空数组）。
	if err := b.store(ctx, nil); err != nil {
		t.Fatalf("清空: %v", err)
	}
	if _, still := nv.extra["tags"]; still {
		t.Fatalf("清空后应删键, got %v", nv.extra)
	}
}
