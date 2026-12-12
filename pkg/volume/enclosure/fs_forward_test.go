// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package enclosure

// fs_forward_test.go 钉住 `FS`（wrapper 面）对**可选能力**的转发（R21/R23）：
// 11 个能力此前 0 覆盖 —— 它们都是「一行委托给内嵌 PrefixFS」，但**漏转发**的后果是
// **静默降级**而不是报错：
//   - 漏 `VerifyMany` ⇒ 复合卷批量校验失效 ⇒ 每条 blob 走单片重试（慢但不报错）；
//   - 漏 `Trace`/`TraceTree`/`Explain` ⇒ `sclient volume trace` 只显示 2 层（诊断被污染）；
//   - 漏 `ListDirNames`/`ListDirWithMD5` ⇒ 外部卷逐文件补 meta（实测 41.8s vs 0.44s）；
//   - 漏 `OrphanChunks`/`AuditMeta` ⇒ 审计面报「不支持」而不是真实结果。
//
// 断言方式：用一个**记录 key** 的内层 FS 实现全部能力，检查封装视图调用后内层收到的是
// **区域键**（`<decl.Path>/<rel>`），且返回值原样回传。

import (
	"context"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// forwardRecorder 记录内层收到的 key（实现全部可选能力）。
type forwardRecorder struct {
	syncpkg.FS
	keys []string
}

func (f *forwardRecorder) record(k string) { f.keys = append(f.keys, k) }

func (f *forwardRecorder) ListDirNames(_ context.Context, p string) ([]syncpkg.Entry, error) {
	f.record(p)
	return []syncpkg.Entry{{Path: p}}, nil
}

func (f *forwardRecorder) ListDirWithMD5(_ context.Context, p string) ([]syncpkg.Entry, error) {
	f.record(p)
	return []syncpkg.Entry{{Path: p}}, nil
}

func (f *forwardRecorder) VerifyMany(_ context.Context, items []syncpkg.VerifyItem) []syncpkg.VerifyResult {
	out := make([]syncpkg.VerifyResult, len(items))
	for i, it := range items {
		f.record(it.Key)
		out[i] = syncpkg.VerifyResult{State: syncpkg.VerifyOK}
	}
	return out
}

func (f *forwardRecorder) RapidRefresh(_ context.Context, item syncpkg.VerifyItem) (bool, error) {
	f.record(item.Key)
	return true, nil
}

func (f *forwardRecorder) Trace(_ context.Context, rel string, _ syncpkg.InspectMode) (*syncpkg.PathTrace, error) {
	f.record(rel)
	return &syncpkg.PathTrace{}, nil
}

func (f *forwardRecorder) Explain(_ context.Context, rel string, _ syncpkg.InspectMode) (*syncpkg.RealExplanation, error) {
	f.record(rel)
	return &syncpkg.RealExplanation{}, nil
}

func (f *forwardRecorder) TraceTree(_ context.Context, rel string, _ int, _ syncpkg.InspectMode) (*syncpkg.PathTrace, error) {
	f.record(rel)
	return &syncpkg.PathTrace{}, nil
}

func (f *forwardRecorder) CleanupStaleDirMeta(_ context.Context, container string) (int, error) {
	f.record(container)
	return 1, nil
}

func (f *forwardRecorder) LookupByChecksum(sum string) []string {
	f.record(sum)
	return []string{sum}
}

func (f *forwardRecorder) OrphanChunks(context.Context) (syncpkg.OrphanReport, error) {
	return syncpkg.OrphanReport{Containers: 3}, nil
}

func (f *forwardRecorder) AuditMeta(context.Context) (syncpkg.MetaAuditReport, error) {
	return syncpkg.MetaAuditReport{Containers: 4}, nil
}

// newForwardView 构造「wrapper 面」封装视图（内层为记录器 + 空 LocalFS 基座）。
func newForwardView(t *testing.T) (*FS, *forwardRecorder) {
	t.Helper()
	inner := &forwardRecorder{FS: syncpkg.NewLocalFS(t.TempDir(), nil)}
	d := Decl{Vol: "vault", Source: "ext", Path: "area/sub", Owner: "alice", Sub: "sub", Wrapper: ownerFSTestWrapperName}
	return NewFS(inner, d), inner
}

// TestFS_ForwardsOptionalCapabilitiesWithRegionKeys 逐个能力断言：调用后内层收到**区域键**，
// 且返回值原样回传（不吞结果、不改语义）。
func TestFS_ForwardsOptionalCapabilitiesWithRegionKeys(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const prefix = "area/sub/"

	t.Run("ListDirNames", func(t *testing.T) {
		t.Parallel()
		f, inner := newForwardView(t)
		entries, err := f.ListDirNames(ctx, "user/a.txt")
		if err != nil || len(entries) != 1 {
			t.Fatalf("ListDirNames: %v err=%v", entries, err)
		}
		assertLastKey(t, inner, prefix+"user/a.txt")
	})

	t.Run("ListDirWithMD5", func(t *testing.T) {
		t.Parallel()
		f, inner := newForwardView(t)
		if _, err := f.ListDirWithMD5(ctx, "user/a.txt"); err != nil {
			t.Fatalf("ListDirWithMD5: %v", err)
		}
		assertLastKey(t, inner, prefix+"user/a.txt")
	})

	t.Run("VerifyMany", func(t *testing.T) {
		t.Parallel()
		f, inner := newForwardView(t)
		got := f.VerifyMany(ctx, []syncpkg.VerifyItem{{Key: "cloud/t/a.bin"}})
		if len(got) != 1 || got[0].State != syncpkg.VerifyOK {
			t.Fatalf("VerifyMany 结果必须原样回传: %+v", got)
		}
		assertLastKey(t, inner, prefix+"cloud/t/a.bin")
	})

	t.Run("RapidRefresh", func(t *testing.T) {
		t.Parallel()
		f, inner := newForwardView(t)
		ok, err := f.RapidRefresh(ctx, syncpkg.VerifyItem{Key: "user/b.bin"})
		if err != nil || !ok {
			t.Fatalf("RapidRefresh: ok=%v err=%v", ok, err)
		}
		assertLastKey(t, inner, prefix+"user/b.bin")
	})

	t.Run("Trace", func(t *testing.T) {
		t.Parallel()
		f, inner := newForwardView(t)
		if _, err := f.Trace(ctx, "user/a.txt", syncpkg.InspectMode(0)); err != nil {
			t.Fatalf("Trace: %v", err)
		}
		assertLastKey(t, inner, prefix+"user/a.txt")
	})

	t.Run("Explain", func(t *testing.T) {
		t.Parallel()
		f, inner := newForwardView(t)
		if _, err := f.Explain(ctx, "user/a.txt", syncpkg.InspectMode(0)); err != nil {
			t.Fatalf("Explain: %v", err)
		}
		assertLastKey(t, inner, prefix+"user/a.txt")
	})

	t.Run("TraceTree", func(t *testing.T) {
		t.Parallel()
		f, inner := newForwardView(t)
		if _, err := f.TraceTree(ctx, "user", 3, syncpkg.InspectMode(0)); err != nil {
			t.Fatalf("TraceTree: %v", err)
		}
		assertLastKey(t, inner, prefix+"user")
	})

	t.Run("CleanupStaleDirMeta", func(t *testing.T) {
		t.Parallel()
		f, inner := newForwardView(t)
		n, err := f.CleanupStaleDirMeta(ctx, "ctr")
		if err != nil || n != 1 {
			t.Fatalf("CleanupStaleDirMeta: n=%d err=%v", n, err)
		}
		// **故意不映射**：container 是「物理容器路径」（取自 meta 的 dirSeg，已是物理坐标系），
		// 再套区域前缀会变成双前缀（见 pkg/sync 的同名约定）。
		assertLastKey(t, inner, "ctr")
	})

	t.Run("LookupByChecksum", func(t *testing.T) {
		t.Parallel()
		f, inner := newForwardView(t)
		got := f.LookupByChecksum("sha256:abcd")
		if len(got) != 1 {
			t.Fatalf("LookupByChecksum: %v", got)
		}
		assertLastKey(t, inner, "sha256:abcd")
	})

	t.Run("OrphanChunks", func(t *testing.T) {
		t.Parallel()
		f, _ := newForwardView(t)
		rep, err := f.OrphanChunks(ctx)
		if err != nil || rep.Containers != 3 {
			t.Fatalf("OrphanChunks 结果必须原样回传: %+v err=%v", rep, err)
		}
	})

	t.Run("AuditMeta", func(t *testing.T) {
		t.Parallel()
		f, _ := newForwardView(t)
		rep, err := f.AuditMeta(ctx)
		if err != nil || rep.Containers != 4 {
			t.Fatalf("AuditMeta 结果必须原样回传: %+v err=%v", rep, err)
		}
	})
}

// TestFS_SourceViewAndIdentity 锁定诊断面：`SourceView` 返回 PrefixFS 层本身，
// `Identity` 含声明三元组（运维据此归因）。
func TestFS_SourceViewAndIdentity(t *testing.T) {
	t.Parallel()
	f, _ := newForwardView(t)
	if f.SourceView() == nil {
		t.Fatal("SourceView 必须非 nil")
	}
	id := f.Identity()
	for _, want := range []string{"vault", "ext", "area/sub"} {
		if !containsStr(id, want) {
			t.Fatalf("Identity 应含 %q: %s", want, id)
		}
	}
}

// assertLastKey 断言内层最后一次收到的 key。
func assertLastKey(t *testing.T, inner *forwardRecorder, want string) {
	t.Helper()
	if len(inner.keys) == 0 {
		t.Fatalf("内层未收到任何 key（能力未转发）")
	}
	if got := inner.keys[len(inner.keys)-1]; got != want {
		t.Fatalf("内层收到 key = %q，want %q（区域键空间）", got, want)
	}
}

// containsStr 是 strings.Contains 的本地薄封装（避免为本文件引入额外 import）。
func containsStr(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
