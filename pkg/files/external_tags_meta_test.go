// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// external_tags_meta_test.go 钉住「外部卷的 tags 读-改-写走该卷自己的 meta」
// （2026-12 用户裁定：meta/tags 必须跟随数据——本地清理/重建后不得丢失）。

import (
	"context"
	"errors"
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
	s := &Service{}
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

	// 写标签。
	if err := s.writeExternalMetaTags(ctx, store, "a.txt", []string{"remote", "hot"}); err != nil {
		t.Fatalf("writeExternalMetaTags: %v", err)
	}
	// 读回。
	got, rerr := s.readExternalMetaTags(ctx, store, "a.txt")
	if rerr != nil {
		t.Fatalf("readExternalMetaTags: %v", rerr)
	}
	if len(got) != 2 || got[0] != "remote" || got[1] != "hot" {
		t.Fatalf("Tags = %v, want [remote hot]", got)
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
	s := &Service{}
	ctx := context.Background()

	if _, err := s.readExternalMetaTags(ctx, store, "nope.txt"); !errors.Is(err, metastore.ErrNotExist) {
		t.Fatalf("缺 meta 应返回 ErrNotExist, got %v", err)
	}
	if err := s.writeExternalMetaTags(ctx, store, "nope.txt", []string{"x"}); !errors.Is(err, metastore.ErrNotExist) {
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
