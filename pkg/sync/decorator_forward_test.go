// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

// decorator_forward_test.go 钉住「装饰器转发可选能力」的统一语义（2026-12-05 收敛）：
//
//	底层实现 ⇒ 委托（返回值原样）；底层未实现 ⇒ **按能力各自的约定返回**：
//	  VerifyMany/LookupByChecksum ⇒ nil（= 无法判定 / 不支持反查）
//	  InvalidateCachedObject     ⇒ nil（no-op：没有缓存就没有可失效条目）
//	  其余                        ⇒ 零值 + ErrUnsupported（调用方按「不支持」处置）
//
// 这些「不支持时返回什么」是最容易被不同装饰器写成不同样子的部分，故逐条钉住。

import (
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files/meta"
)

// bareCapsFS 只满足 FS 接口、**不实现**任何可选能力（嵌入接口零值 ⇒ 未实现方法调用即 panic，
// 正好暴露「helper 误把未实现当已实现」）。
type bareCapsFS struct{ FS }

// allCapsFSX 实现本文件涉及的**全部**可选能力，值都带可识别标记。
type allCapsFSX struct{ bareCapsFS }

func (allCapsFSX) VerifyMany(context.Context, []VerifyItem) []VerifyResult {
	return []VerifyResult{{Item: VerifyItem{Key: "verified"}, State: VerifyOK}}
}
func (allCapsFSX) RapidRefresh(context.Context, VerifyItem) (bool, error) { return true, nil }
func (allCapsFSX) Trace(context.Context, string, InspectMode) (*PathTrace, error) {
	return &PathTrace{Rel: "traced"}, nil
}
func (allCapsFSX) Explain(context.Context, string, InspectMode) (*RealExplanation, error) {
	return &RealExplanation{RealPath: "explained"}, nil
}
func (allCapsFSX) TraceTree(context.Context, string, int, InspectMode) (*PathTrace, error) {
	return &PathTrace{Rel: "tree"}, nil
}
func (allCapsFSX) CleanupStaleDirMeta(context.Context, string) (int, error) { return 3, nil }
func (allCapsFSX) InvalidateCachedObject(context.Context, string) error {
	return errors.New("invalidated")
}
func (allCapsFSX) LookupByChecksum(string) []string { return []string{"a/b"} }
func (allCapsFSX) OrphanChunks(context.Context) (OrphanReport, error) {
	return OrphanReport{Containers: 7}, nil
}
func (allCapsFSX) AuditMeta(context.Context) (MetaAuditReport, error) {
	return MetaAuditReport{Containers: 5}, nil
}

func TestForwarders_DelegatesWhenSupported(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	inner := allCapsFSX{}

	if got := VerifyManyVia(ctx, inner, []VerifyItem{{Key: "x"}}); len(got) != 1 || got[0].Item.Key != "verified" {
		t.Fatalf("VerifyManyVia 未委托: %+v", got)
	}
	if ok, err := RapidRefreshVia(ctx, inner, VerifyItem{Key: "x"}); !ok || err != nil {
		t.Fatalf("RapidRefreshVia 未委托: (%v,%v)", ok, err)
	}
	if tr, err := TraceVia(ctx, inner, "r", InspectIndex); err != nil || tr.Rel != "traced" {
		t.Fatalf("TraceVia 未委托: %+v %v", tr, err)
	}
	if ex, err := ExplainVia(ctx, inner, "r", InspectIndex); err != nil || ex.RealPath != "explained" {
		t.Fatalf("ExplainVia 未委托: %+v %v", ex, err)
	}
	if tr, err := TraceTreeVia(ctx, inner, "r", 2, InspectIndex); err != nil || tr.Rel != "tree" {
		t.Fatalf("TraceTreeVia 未委托: %+v %v", tr, err)
	}
	if n, err := CleanupStaleDirMetaVia(ctx, inner, "c"); n != 3 || err != nil {
		t.Fatalf("CleanupStaleDirMetaVia 未委托: (%d,%v)", n, err)
	}
	// 底层返回错误时必须原样上抛（不得被 helper 吞成 nil）。
	if err := InvalidateCachedObjectVia(ctx, inner, "r"); err == nil || err.Error() != "invalidated" {
		t.Fatalf("InvalidateCachedObjectVia 未透传错误: %v", err)
	}
	if got := LookupByChecksumVia(inner, "sum"); len(got) != 1 || got[0] != "a/b" {
		t.Fatalf("LookupByChecksumVia 未委托: %v", got)
	}
	if rep, err := OrphanChunksVia(ctx, inner); err != nil || rep.Containers != 7 {
		t.Fatalf("OrphanChunksVia 未委托: %+v %v", rep, err)
	}
	if rep, err := AuditMetaVia(ctx, inner); err != nil || rep.Containers != 5 {
		t.Fatalf("AuditMetaVia 未委托: %+v %v", rep, err)
	}
}

// TestForwarders_UnsupportedSemantics 是**核心判据**：不支持时各自返回什么。
func TestForwarders_UnsupportedSemantics(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	inner := bareCapsFS{}

	// 1) nil 语义（不得返回「全部 mismatch」——那会被读成需要重传）。
	if got := VerifyManyVia(ctx, inner, []VerifyItem{{Key: "x"}}); got != nil {
		t.Fatalf("VerifyMany 不支持时必须 nil（不得伪造 mismatch）: %+v", got)
	}
	if got := LookupByChecksumVia(inner, "sum"); got != nil {
		t.Fatalf("LookupByChecksum 不支持时必须 nil: %v", got)
	}
	// 2) no-op 语义：没有缓存层就没有可失效条目，不得让读取路径失败。
	if err := InvalidateCachedObjectVia(ctx, inner, "r"); err != nil {
		t.Fatalf("InvalidateCachedObject 不支持时必须 no-op: %v", err)
	}

	// 3) 零值 + ErrUnsupported（调用方按「不支持」处置）。
	if ok, err := RapidRefreshVia(ctx, inner, VerifyItem{Key: "x"}); ok || !IsUnsupported(err) {
		t.Fatalf("RapidRefresh 不支持 ⇒ (false, ErrUnsupported)，got (%v,%v)", ok, err)
	}
	if tr, err := TraceVia(ctx, inner, "r", InspectIndex); tr != nil || !IsUnsupported(err) {
		t.Fatalf("Trace 不支持 ⇒ (nil, ErrUnsupported)，got (%v,%v)", tr, err)
	}
	if ex, err := ExplainVia(ctx, inner, "r", InspectIndex); ex != nil || !IsUnsupported(err) {
		t.Fatalf("Explain 不支持 ⇒ (nil, ErrUnsupported)，got (%v,%v)", ex, err)
	}
	if tr, err := TraceTreeVia(ctx, inner, "r", 2, InspectIndex); tr != nil || !IsUnsupported(err) {
		t.Fatalf("TraceTree 不支持 ⇒ (nil, ErrUnsupported)，got (%v,%v)", tr, err)
	}
	if n, err := CleanupStaleDirMetaVia(ctx, inner, "c"); n != 0 || !IsUnsupported(err) {
		t.Fatalf("CleanupStaleDirMeta 不支持 ⇒ (0, ErrUnsupported)，got (%d,%v)", n, err)
	}
	if rep, err := OrphanChunksVia(ctx, inner); !IsUnsupported(err) || rep.Containers != 0 {
		t.Fatalf("OrphanChunks 不支持 ⇒ (零报告, ErrUnsupported)，got (%+v,%v)", rep, err)
	}
	if rep, err := AuditMetaVia(ctx, inner); !IsUnsupported(err) || rep.Containers != 0 {
		t.Fatalf("AuditMeta 不支持 ⇒ (零报告, ErrUnsupported)，got (%+v,%v)", rep, err)
	}
}

// capsFS2 实现「第二批」可选能力（本地卷判定 / 区间读 / 直链 / 名字列举 / 摘要列举 / 源 stat），
// 以及 FS 的 ListDir 回落目标。
type capsFS2 struct{ bareCapsFS }

func (capsFS2) IsLocalVolume() bool { return true }
func (capsFS2) OpenRangeRead(context.Context, string, int64, int64) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("range")), nil
}
func (capsFS2) DirectURL(context.Context, string) (string, bool, error) {
	return "https://example.test/x", true, nil
}
func (capsFS2) ListDirNames(context.Context, string) ([]Entry, error) {
	return []Entry{{Name: "names"}}, nil
}
func (capsFS2) ListDirWithMD5(context.Context, string) ([]Entry, error) {
	return []Entry{{Name: "md5"}}, nil
}
func (capsFS2) SourceStat(context.Context, string) (*Entry, error) {
	return &Entry{Name: "source"}, nil
}
func (capsFS2) ListDir(context.Context, string) ([]Entry, error) {
	return []Entry{{Name: "fallback"}}, nil
}

// bareDirFS 只有 ListDir（用于验证回落路径），不实现任何可选能力。
type bareDirFS struct{ FS }

func (bareDirFS) ListDir(context.Context, string) ([]Entry, error) {
	return []Entry{{Name: "fallback"}}, nil
}

func TestForwarders_Batch2(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("实现时委托", func(t *testing.T) {
		t.Parallel()
		inner := capsFS2{}
		if !IsLocalVolumeVia(inner) {
			t.Fatal("IsLocalVolumeVia 未委托")
		}
		if rc, err := OpenRangeReadVia(ctx, inner, "p", 0, 8); err != nil || rc == nil {
			t.Fatalf("OpenRangeReadVia 未委托: %v", err)
		} else {
			_ = rc.Close()
		}
		if u, ok, err := DirectURLVia(ctx, inner, "p"); err != nil || !ok || u == "" {
			t.Fatalf("DirectURLVia 未委托: (%q,%v,%v)", u, ok, err)
		}
		if es, err := ListDirNamesVia(ctx, inner, "d", nil); err != nil || es[0].Name != "names" {
			t.Fatalf("ListDirNamesVia 未委托: %+v %v", es, err)
		}
		if es, err := ListDirWithMD5Via(ctx, inner, "d", nil); err != nil || es[0].Name != "md5" {
			t.Fatalf("ListDirWithMD5Via 未委托: %+v %v", es, err)
		}
		if e, err := SourceStatVia(ctx, inner, "p", nil); err != nil || e.Name != "source" {
			t.Fatalf("SourceStatVia 未委托: %+v %v", e, err)
		}
	})

	t.Run("不支持时的约定", func(t *testing.T) {
		t.Parallel()
		bare := bareCapsFS{}
		if IsLocalVolumeVia(bare) {
			t.Fatal("IsLocalVolume 不支持时必须 false（按外部卷对待）")
		}
		if rc, err := OpenRangeReadVia(ctx, bare, "p", 0, 8); rc != nil || !IsUnsupported(err) {
			t.Fatalf("OpenRangeRead 不支持 ⇒ (nil, ErrUnsupported)，got (%v,%v)", rc, err)
		}
		if u, ok, err := DirectURLVia(ctx, bare, "p"); ok || u != "" || !IsUnsupported(err) {
			t.Fatalf("DirectURL 不支持 ⇒ (\"\",false,ErrUnsupported)，got (%q,%v,%v)", u, ok, err)
		}
		dirFS := bareDirFS{}
		// **回落而非失败/空**：拿到完整条目总比「空目录」安全。
		if es, err := ListDirNamesVia(ctx, dirFS, "d", nil); err != nil || len(es) != 1 || es[0].Name != "fallback" {
			t.Fatalf("ListDirNames 不支持必须回落 ListDir，got %+v %v", es, err)
		}
		if es, err := ListDirWithMD5Via(ctx, dirFS, "d", nil); err != nil || es[0].Name != "fallback" {
			t.Fatalf("ListDirWithMD5 不支持必须回落 ListDir，got %+v %v", es, err)
		}
		// 显式 fallback 必须优先于 inner.ListDir（保留装饰器自己的过滤语义）。
		if es, err := ListDirNamesVia(ctx, dirFS, "d", func(context.Context, string) ([]Entry, error) {
			return []Entry{{Name: "own"}}, nil
		}); err != nil || es[0].Name != "own" {
			t.Fatalf("显式 fallback 未被采用: %+v %v", es, err)
		}
	})
}

// metaFS 实现「meta 读/登记/旁路更新」四个能力，值带可识别标记。
type metaFS struct{ bareCapsFS }

func (metaFS) FileMeta(context.Context, string) (*meta.FileMeta, error) {
	return &meta.FileMeta{Name: "from-inner", Size: 11}, nil
}
func (metaFS) ChecksumAndSize(context.Context, string) (string, int64, error) {
	return "sum-inner", 22, nil
}
func (metaFS) RegisterMeta(_ context.Context, rel string, _ int64, _ string, _ int64, _ map[string]any) error {
	if rel != "registered" {
		return errors.New("rel not passed through")
	}
	return nil
}
func (metaFS) UpdateMetaExtra(context.Context, string, map[string]any) error { return nil }

func TestForwarders_Meta(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("实现时委托", func(t *testing.T) {
		t.Parallel()
		inner := metaFS{}
		if fm, err := FileMetaVia(ctx, inner, "a"); err != nil || fm.Name != "from-inner" {
			t.Fatalf("FileMetaVia 未委托: %+v %v", fm, err)
		}
		if sum, n, err := ChecksumAndSizeVia(ctx, inner, "a"); err != nil || sum != "sum-inner" || n != 22 {
			t.Fatalf("ChecksumAndSizeVia 未委托: (%q,%d,%v)", sum, n, err)
		}
		if err := RegisterMetaVia(ctx, inner, "registered", 1, "", 0, nil); err != nil {
			t.Fatalf("RegisterMetaVia 未原样透传 rel: %v", err)
		}
		if err := UpdateMetaExtraVia(ctx, inner, "a", map[string]any{"k": "v"}); err != nil {
			t.Fatalf("UpdateMetaExtraVia 未委托: %v", err)
		}
	})

	// 不支持时一律 ErrUnsupported；**不得**回落读内容或整份 meta（会掩盖「无 meta 证据」
	// 或让热路径重新加载冷结构）。
	t.Run("不支持时 ErrUnsupported", func(t *testing.T) {
		t.Parallel()
		bare := bareCapsFS{}
		if fm, err := FileMetaVia(ctx, bare, "a"); fm != nil || !IsUnsupported(err) {
			t.Fatalf("FileMeta 不支持 ⇒ (nil, ErrUnsupported)，got (%v,%v)", fm, err)
		}
		if _, _, err := ChecksumAndSizeVia(ctx, bare, "a"); !IsUnsupported(err) {
			t.Fatalf("ChecksumAndSize 不支持 ⇒ ErrUnsupported，got %v", err)
		}
		if err := RegisterMetaVia(ctx, bare, "a", 1, "", 0, nil); !IsUnsupported(err) {
			t.Fatalf("RegisterMeta 不支持 ⇒ ErrUnsupported，got %v", err)
		}
		if err := UpdateMetaExtraVia(ctx, bare, "a", nil); !IsUnsupported(err) {
			t.Fatalf("UpdateMetaExtra 不支持 ⇒ ErrUnsupported，got %v", err)
		}
	})
}

// TestReserveSpaceVia 钉住 ReserveSpace 的转发语义（2026-12-09 收敛 10 份手写副本）：
// 底层实现 ⇒ 原样委托（含参数与错误）；底层未实现 ⇒ `ErrUnsupported`（调用方据此跳过
// 卷配额预检，**不得**静默当成功——那会绕过 fail-closed 的容量保护）。
func TestReserveSpaceVia(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("委托底层", func(t *testing.T) {
		t.Parallel()
		inner := &reserveSpaceRecorder{}
		if err := ReserveSpaceVia(ctx, inner, "dir/f.bin", 4096); err != nil {
			t.Fatalf("ReserveSpaceVia 未委托: %v", err)
		}
		if inner.rel != "dir/f.bin" || inner.size != 4096 {
			t.Fatalf("ReserveSpaceVia 未原样透传参数: rel=%q size=%d", inner.rel, inner.size)
		}
		inner.err = errReserveBoom
		if err := ReserveSpaceVia(ctx, inner, "a", 1); !errors.Is(err, errReserveBoom) {
			t.Fatalf("底层错误必须原样向上传播，got %v", err)
		}
	})

	t.Run("不支持时 ErrUnsupported", func(t *testing.T) {
		t.Parallel()
		if err := ReserveSpaceVia(ctx, bareCapsFS{}, "a", 1); !IsUnsupported(err) {
			t.Fatalf("ReserveSpace 不支持 ⇒ ErrUnsupported，got %v", err)
		}
	})
}

var errReserveBoom = errors.New("reserve boom")

// reserveSpaceRecorder 记录 ReserveSpace 入参并可注入错误。
type reserveSpaceRecorder struct {
	bareCapsFS
	rel  string
	size int64
	err  error
}

func (r *reserveSpaceRecorder) ReserveSpace(_ context.Context, relPath string, size int64) error {
	r.rel, r.size = relPath, size
	return r.err
}

// TestLinkVia 钉住 Link 转发（2026-12-09 收敛 10 份手写副本）。
func TestLinkVia(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	inner := &linkRecorder{}
	if err := LinkVia(ctx, inner, "a", "b"); err != nil {
		t.Fatalf("LinkVia 未委托: %v", err)
	}
	if inner.from != "a" || inner.to != "b" {
		t.Fatalf("LinkVia 未原样透传参数: %q→%q", inner.from, inner.to)
	}
	if err := LinkVia(ctx, bareCapsFS{}, "a", "b"); !IsUnsupported(err) {
		t.Fatalf("Link 不支持 ⇒ ErrUnsupported，got %v", err)
	}
}

type linkRecorder struct {
	bareCapsFS
	from, to string
}

func (r *linkRecorder) Link(_ context.Context, from, to string) error {
	r.from, r.to = from, to
	return nil
}

// TestWriteFromStagedPathVia 钉住 staging 路径复用转发（2026-12-09 收敛 11 份手写副本）。
func TestWriteFromStagedPathVia(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	inner := &stagedWriteRecorder{}
	if err := WriteFromStagedPathVia(ctx, inner, "a", "/tmp/staged", 7, 11); err != nil {
		t.Fatalf("WriteFromStagedPathVia 未委托: %v", err)
	}
	if inner.rel != "a" || inner.staged != "/tmp/staged" || inner.size != 7 || inner.mtime != 11 {
		t.Fatalf("参数未原样透传: %+v", inner)
	}
	if err := WriteFromStagedPathVia(ctx, bareCapsFS{}, "a", "/tmp/staged", 1, 2); !IsUnsupported(err) {
		t.Fatalf("WriteFromStagedPath 不支持 ⇒ ErrUnsupported，got %v", err)
	}
}

type stagedWriteRecorder struct {
	bareCapsFS
	rel, staged string
	size, mtime int64
}

func (r *stagedWriteRecorder) WriteFromStagedPath(_ context.Context, relPath, stagedPath string, size, mtime int64) error {
	r.rel, r.staged, r.size, r.mtime = relPath, stagedPath, size, mtime
	return nil
}

// TestMoveCopyWriteIfAbsentVia 钉住三件写能力的转发（2026-12-09 收敛 31 份手写副本）。
func TestMoveCopyWriteIfAbsentVia(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	inner := &renameCopyRecorder{}
	if err := MoveVia(ctx, inner, "a", "b"); err != nil || inner.moved != "a>b" {
		t.Fatalf("MoveVia 未委托: %v %q", err, inner.moved)
	}
	if err := CopyVia(ctx, inner, "a", "b"); err != nil || inner.copied != "a>b" {
		t.Fatalf("CopyVia 未委托: %v %q", err, inner.copied)
	}
	wrote, err := WriteIfAbsentVia(ctx, inner, "a", strings.NewReader("xy"), 2, 3)
	if err != nil || !wrote || inner.absent != "a/2/3" {
		t.Fatalf("WriteIfAbsentVia 未委托: wrote=%v err=%v rec=%q", wrote, err, inner.absent)
	}
	if err := MoveVia(ctx, bareCapsFS{}, "a", "b"); !IsUnsupported(err) {
		t.Fatalf("Move 不支持 ⇒ ErrUnsupported，got %v", err)
	}
	if err := CopyVia(ctx, bareCapsFS{}, "a", "b"); !IsUnsupported(err) {
		t.Fatalf("Copy 不支持 ⇒ ErrUnsupported，got %v", err)
	}
	if _, err := WriteIfAbsentVia(ctx, bareCapsFS{}, "a", strings.NewReader(""), 0, 0); !IsUnsupported(err) {
		t.Fatalf("WriteIfAbsent 不支持 ⇒ ErrUnsupported，got %v", err)
	}
}

type renameCopyRecorder struct {
	bareCapsFS
	moved, copied, absent string
}

func (r *renameCopyRecorder) Move(_ context.Context, from, to string) error {
	r.moved = from + ">" + to
	return nil
}

func (r *renameCopyRecorder) Copy(_ context.Context, from, to string) error {
	r.copied = from + ">" + to
	return nil
}

func (r *renameCopyRecorder) WriteIfAbsent(_ context.Context, p string, _ io.Reader, size, mtime int64) (bool, error) {
	r.absent = p + "/" + strconv.FormatInt(size, 10) + "/" + strconv.FormatInt(mtime, 10)
	return true, nil
}
