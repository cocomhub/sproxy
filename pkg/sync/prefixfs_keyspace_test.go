// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

// prefixfs_keyspace_test.go 钉住「携带 key 的可选能力必须做键空间映射」不变式（2026-12-02）。
//
// 缺陷（现网实测，254 条 `blob_pending_verify` 永不收敛）：
//
//	secretdata 的 inner = enclosure.FS（内嵌 *PrefixFS，prefix = "s/"）
//	  OpenRead   → p.FS.OpenRead(p.Key(path))      ✅ 加前缀 ⇒ 能读到
//	  VerifyMany → bv.VerifyMany(ctx, items)        ❌ 裸透传 ⇒ 底层按缺前缀的 key 查 ⇒ not found
//	⇒ 每条都 19/19「不可见」⇒ ReverifyEntry 返回 ErrStillInvisible ⇒ issues 只退避不计失败
//	⇒ attempts 停在 2，永不收敛。
//
// 同一文件里另有 5 个方法同病（RapidRefresh / Trace / Explain / TraceTree /
// CleanupStaleDirMeta）——`sclient volume trace` 显示的容器链只有 2 层而真实是 8 层，
// 正是因为 Trace 没做映射（诊断工具自身被这个缺陷污染）。
//
// 修法：进 key 用 Key()，出 key 用 strip()，**成对**出现。

import (
	"context"
	"testing"
)

// keyRecorderFS 记录底层收到的 key，用于断言「映射后」与「裸透传」的差异。
type keyRecorderFS struct {
	FS
	gotKeys        []string
	gotRefresh     []string
	gotTrace       []string
	gotCleanups    []string
	gotInvalidated []string
	verifyState    VerifyState
}

func (f *keyRecorderFS) VerifyMany(_ context.Context, items []VerifyItem) []VerifyResult {
	out := make([]VerifyResult, len(items))
	for i, it := range items {
		f.gotKeys = append(f.gotKeys, it.Key)
		out[i] = VerifyResult{Item: it, State: f.verifyState}
	}
	return out
}

func (f *keyRecorderFS) RapidRefresh(_ context.Context, item VerifyItem) (bool, error) {
	f.gotRefresh = append(f.gotRefresh, item.Key)
	return true, nil
}

func (f *keyRecorderFS) Trace(_ context.Context, rel string, _ InspectMode) (*PathTrace, error) {
	f.gotTrace = append(f.gotTrace, rel)
	return &PathTrace{Rel: rel}, nil
}

func (f *keyRecorderFS) Explain(_ context.Context, realRel string, _ InspectMode) (*RealExplanation, error) {
	f.gotTrace = append(f.gotTrace, realRel)
	return &RealExplanation{RealPath: realRel}, nil
}

func (f *keyRecorderFS) TraceTree(_ context.Context, rel string, _ int, _ InspectMode) (*PathTrace, error) {
	f.gotTrace = append(f.gotTrace, rel)
	return &PathTrace{Rel: rel}, nil
}

func (f *keyRecorderFS) InvalidateCachedObject(_ context.Context, rel string) error {
	f.gotInvalidated = append(f.gotInvalidated, rel)
	return nil
}

func (f *keyRecorderFS) CleanupStaleDirMeta(_ context.Context, container string) (int, error) {
	f.gotCleanups = append(f.gotCleanups, container)
	return 1, nil
}

var (
	_ BatchVerifier    = (*keyRecorderFS)(nil)
	_ RapidRefresher   = (*keyRecorderFS)(nil)
	_ StorageInspector = (*keyRecorderFS)(nil)
	_ DirMetaCleaner   = (*keyRecorderFS)(nil)
	_ CacheInvalidator = (*keyRecorderFS)(nil)
)

// TestPrefixFS_VerifyManyMapsKeyspace 是本次缺陷的**红灯用例**：
// 视图键必须映射成桶键（加 prefix）后再交给底层；返回结果里的 Item.Key 必须还原成视图键。
func TestPrefixFS_VerifyManyMapsKeyspace(t *testing.T) {
	t.Parallel()
	inner := &keyRecorderFS{verifyState: VerifyOK}
	pf := NewPrefixFS(inner, "s/")
	items := []VerifyItem{{Key: "ctr0/blobA", Size: 10}, {Key: "ctr0/blobB", Size: 20}}
	got := pf.VerifyMany(context.Background(), items)

	if len(inner.gotKeys) != 2 {
		t.Fatalf("底层应收到 2 项，实际 %d", len(inner.gotKeys))
	}
	if inner.gotKeys[0] != "s/ctr0/blobA" || inner.gotKeys[1] != "s/ctr0/blobB" {
		t.Fatalf("底层 key 必须加 prefix：got %v（未修必红：裸透传 ⇒ 底层查 s/ctr0/blobA 失败）", inner.gotKeys)
	}
	if len(got) != 2 || got[0].Item.Key != "ctr0/blobA" || got[1].Item.Key != "ctr0/blobB" {
		t.Fatalf("返回的 Item.Key 必须还原为视图键：got %+v", got)
	}
}

// TestPrefixFS_RapidRefreshMapsKeyspace 秒传刷新同样带 key（未映射 ⇒ 打到错路径恒失败 ⇒ 无谓重传）。
func TestPrefixFS_RapidRefreshMapsKeyspace(t *testing.T) {
	t.Parallel()
	inner := &keyRecorderFS{}
	pf := NewPrefixFS(inner, "s/")
	hit, err := pf.RapidRefresh(context.Background(), VerifyItem{Key: "ctr0/blobA"})
	if err != nil || !hit {
		t.Fatalf("应透传结果，got %v/%v", hit, err)
	}
	if len(inner.gotRefresh) != 1 || inner.gotRefresh[0] != "s/ctr0/blobA" {
		t.Fatalf("底层 key 必须加 prefix：got %v", inner.gotRefresh)
	}
}

// TestPrefixFS_TraceMapsKeyspace 诊断工具自身也必须映射（否则 trace 显示的容器链是错的，
// 会把人误导成「索引与云端不一致」）。
func TestPrefixFS_TraceMapsKeyspace(t *testing.T) {
	t.Parallel()
	inner := &keyRecorderFS{}
	pf := NewPrefixFS(inner, "s/")
	tr, err := pf.Trace(context.Background(), "jav/x.mp4", InspectIndex)
	if err != nil || tr == nil {
		t.Fatalf("应透传 trace，got %v/%v", tr, err)
	}
	if len(inner.gotTrace) != 1 || inner.gotTrace[0] != "s/jav/x.mp4" {
		t.Fatalf("底层 rel 必须加 prefix：got %v", inner.gotTrace)
	}
	if tr.Rel != "jav/x.mp4" {
		t.Fatalf("返回的 Rel 必须还原为视图键：got %q", tr.Rel)
	}
}

// TestPrefixFS_CleanupStaleDirMetaKeepsContainerRaw 锁定**故意的例外**（与 VerifyMany/Trace
// 不同类）：`container` 是存储根坐标系下的物理容器路径（领域层直接取自 `metaEntry.dirSeg`，
// 并已用该坐标系调底层 Delete）⇒ 装饰层必须**原样透传**，再套 prefix 会造成双前缀。
func TestPrefixFS_CleanupStaleDirMetaKeepsContainerRaw(t *testing.T) {
	t.Parallel()
	inner := &keyRecorderFS{}
	pf := NewPrefixFS(inner, "s/")
	if _, err := pf.CleanupStaleDirMeta(context.Background(), "ctr0/sub"); err != nil {
		t.Fatalf("应透传清理：%v", err)
	}
	if len(inner.gotCleanups) != 1 || inner.gotCleanups[0] != "ctr0/sub" {
		t.Fatalf("container 是物理容器路径，必须原样下探：got %v", inner.gotCleanups)
	}
}

// TestPrefixFS_VerifyManyKeepsResultsAlignedByIndex 锁定结果按 index 对齐（底层可能乱序或
// 返回零值项）：调用方按 index 关联 items，映射必须逐项对位而不是按底层返回的 Item.Key 反查。
func TestPrefixFS_VerifyManyKeepsResultsAlignedByIndex(t *testing.T) {
	t.Parallel()
	inner := &keyRecorderFS{verifyState: VerifyInvisible}
	pf := NewPrefixFS(inner, "s/")
	got := pf.VerifyMany(context.Background(), []VerifyItem{{Key: "a"}, {Key: "b"}, {Key: "c"}})
	if len(got) != 3 {
		t.Fatalf("长度应保持 3，实际 %d", len(got))
	}
	for i, want := range []string{"a", "b", "c"} {
		if got[i].Item.Key != want {
			t.Fatalf("第 %d 项 key 应还原为 %q，实际 %q", i, want, got[i].Item.Key)
		}
		if got[i].State != VerifyInvisible {
			t.Fatalf("第 %d 项状态应透传，实际 %v", i, got[i].State)
		}
	}
}
