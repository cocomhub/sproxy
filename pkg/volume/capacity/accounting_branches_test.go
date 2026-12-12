// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package capacity

// accounting_branches_test.go 补 `CapacityFS` 的**记账复核分支**与**转发面**（此前 0 覆盖）。
//
// 为什么这些分支必须钉：它们是「宁可偏高，绝不静默少计」的落点 ——
//   - `settleAfterWriteError`：写失败**不代表未落盘**（远端后端无原子 rename），故要 Stat 复核；
//     **Stat 复核不可用时必须保留预留不清账**（少计 = 用户可超额写满）；
//   - `settle` 的补记失败分支（未知长度路径）：必须删对象恢复「Σ占用 ≤ 卷限额」；
//   - `innerSizeChecked` 必须把「不存在」与「Stat 失败」区分开（前者 (0,true)，后者 (0,false)）。
//
// 这些分支全部**不报错**地影响账本，任何其它门禁都发现不了。

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// fakeCounter 是最小 Counter 替身（可注入 TryAdd 失败）。
type fakeCounter struct {
	used     int64
	capacity int64
	failAdd  bool
	released int64
	flushes  int
}

func (c *fakeCounter) TryAdd(size int64) error {
	if c.failAdd {
		return errors.New("quota exceeded")
	}
	c.used += size
	return nil
}

func (c *fakeCounter) Release(size int64) { c.released += size }

func (c *fakeCounter) Used() int64     { return c.used }
func (c *fakeCounter) Capacity() int64 { return c.capacity }

func (c *fakeCounter) Flush() error {
	c.flushes++
	return nil
}

// fakeInner 是最小 FS 替身（Stat 可注入错误；Delete 记账）。
type fakeInner struct {
	sizes    map[string]int64
	statErr  error
	deletes  []string
	listErr  error
	entries  []syncpkg.Entry
	statHits int
}

func (f *fakeInner) ListDir(context.Context, string) ([]syncpkg.Entry, error) {
	return f.entries, f.listErr
}

func (f *fakeInner) Stat(_ context.Context, p string) (*syncpkg.Entry, error) {
	f.statHits++
	if f.statErr != nil {
		return nil, f.statErr
	}
	n, ok := f.sizes[p]
	if !ok {
		return nil, nil // sync.FS 契约：不存在 ⇒ (nil, nil)
	}
	return &syncpkg.Entry{Path: p, Size: n}, nil
}

func (f *fakeInner) OpenRead(context.Context, string) (io.ReadCloser, error) {
	var rc io.ReadCloser
	return rc, nil
}

func (f *fakeInner) WriteFile(context.Context, syncpkg.LogicalKey, string, io.Reader, int64, int64) error {
	return nil
}

func (f *fakeInner) Rename(context.Context, string, string) error { return nil }

func (f *fakeInner) Delete(_ context.Context, p string) error {
	f.deletes = append(f.deletes, p)
	delete(f.sizes, p)
	return nil
}

func (f *fakeInner) MakeDir(context.Context, string) error { return nil }

// ── innerSizeChecked / innerSize ─────────────────────────────────────────

// TestInnerSizeChecked_DistinguishesErrorFromMissing 锁定三态：
// 不存在/dir ⇒ (0, true)；Stat 失败 ⇒ (0, false)；普通文件 ⇒ (size, true)。
//
// 变异：把 Stat 失败也返回 true ⇒ settleAfterWriteError 会把预留结算成 0（**静默少计**）。
func TestInnerSizeChecked_DistinguishesErrorFromMissing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	f := Wrap(&fakeInner{sizes: map[string]int64{"a": 7}}, &fakeCounter{})
	if n, ok := f.innerSizeChecked(ctx, "a"); n != 7 || !ok {
		t.Fatalf("文件: got (%d,%v) want (7,true)", n, ok)
	}
	if n, ok := f.innerSizeChecked(ctx, "missing"); n != 0 || !ok {
		t.Fatalf("不存在: got (%d,%v) want (0,true)", n, ok)
	}
	bad := Wrap(&fakeInner{statErr: errors.New("boom")}, &fakeCounter{})
	if n, ok := bad.innerSizeChecked(ctx, "a"); n != 0 || ok {
		t.Fatalf("Stat 失败: got (%d,%v) want (0,false)", n, ok)
	}
}

// TestInnerSize_ZeroOnAnyFailure 锁定 `innerSize` 的容错口径（失败/不存在/目录 ⇒ 0）。
func TestInnerSize_ZeroOnAnyFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := Wrap(&fakeInner{sizes: map[string]int64{"a": 5}}, &fakeCounter{})
	if got := f.innerSize(ctx, "a"); got != 5 {
		t.Fatalf("文件: got %d want 5", got)
	}
	if got := f.innerSize(ctx, "missing"); got != 0 {
		t.Fatalf("不存在: got %d want 0", got)
	}
	bad := Wrap(&fakeInner{statErr: errors.New("boom")}, &fakeCounter{})
	if got := bad.innerSize(ctx, "a"); got != 0 {
		t.Fatalf("Stat 失败: got %d want 0", got)
	}
}

// ── settleAfterWriteError ────────────────────────────────────────────────

// TestSettleAfterWriteError_KeepsReservationWhenStatFails 锁定「复核不可用 ⇒ 保留预留不清账」
// （宁可偏高；少计会让用户超额写满）。
func TestSettleAfterWriteError_KeepsReservationWhenStatFails(t *testing.T) {
	t.Parallel()
	c := &fakeCounter{}
	f := Wrap(&fakeInner{statErr: errors.New("network")}, c)
	f.settleAfterWriteError(context.Background(), "a", 0, 100, 100)
	if c.used != 0 || c.released != 0 {
		t.Fatalf("复核不可用时不得动账本: used=%d released=%d", c.used, c.released)
	}
}

// TestSettleAfterWriteError_SettlesToActual 锁定：复核可用 ⇒ 结算到**实测值**
// （远端「写报错但已落盘」的场景）。
func TestSettleAfterWriteError_SettlesToActual(t *testing.T) {
	t.Parallel()
	c := &fakeCounter{}
	f := Wrap(&fakeInner{sizes: map[string]int64{"a": 130}}, c)
	// prev=0, reserved=100, size=100 ⇒ 实测 130 ⇒ 补记 30。
	f.settleAfterWriteError(context.Background(), "a", 0, 100, 100)
	if c.used != 30 {
		t.Fatalf("应按实测补记 30，got used=%d", c.used)
	}
}

// TestSettleAfterWriteError_DeletesObjectWhenOverLimit 锁定：实测**超出**限额（未知长度路径，
// size<=0）⇒ 删除刚写对象并退回预留，恢复「Σ占用 ≤ 卷限额」不变量。
func TestSettleAfterWriteError_DeletesObjectWhenOverLimit(t *testing.T) {
	t.Parallel()
	c := &fakeCounter{failAdd: true}
	inner := &fakeInner{sizes: map[string]int64{"a": 500}}
	f := Wrap(inner, c)
	f.settleAfterWriteError(context.Background(), "a", 0, 0, 0) // size<=0 = 未知长度
	if len(inner.deletes) != 1 || inner.deletes[0] != "a" {
		t.Fatalf("超限必须删除刚写对象，deletes=%v", inner.deletes)
	}
	if c.released != 0 {
		t.Fatalf("reserved=0 时不应有退回，released=%d", c.released)
	}
}

// TestSettleAfterWriteError_KeepsObjectWhenSizeDeclared 锁定：**声明长度路径**补记失败时
// **不删对象**（写前已预留，失败只可能是并发漂移；删了才是数据丢失）。
func TestSettleAfterWriteError_KeepsObjectWhenSizeDeclared(t *testing.T) {
	t.Parallel()
	c := &fakeCounter{failAdd: true}
	inner := &fakeInner{sizes: map[string]int64{"a": 500}}
	f := Wrap(inner, c)
	f.settleAfterWriteError(context.Background(), "a", 0, 0, 100) // size>0 = 已声明
	if len(inner.deletes) != 0 {
		t.Fatalf("声明长度的路径不得因补记失败而删对象，deletes=%v", inner.deletes)
	}
}

// ── 纯函数 ───────────────────────────────────────────────────────────────

// TestVolumeLimitPath_Shape 锁定上限文件落点（节点本地存储根，与卷 FS 能力无关）。
func TestVolumeLimitPath_Shape(t *testing.T) {
	t.Parallel()
	got := VolumeLimitPath("/srv/store", "alice", "vault")
	want := filepath.Join("/srv/store", "alice", "meta", "volume", "vault.limit")
	if filepath.ToSlash(got) != filepath.ToSlash(want) {
		t.Fatalf("VolumeLimitPath = %q want %q", got, want)
	}
}

// TestStagedLogicalSize_DeclaredSizeWins 锁定：声明 size>0 直接采信；否则 stat 暂存文件；都没有 ⇒ 0。
func TestStagedLogicalSize_DeclaredSizeWins(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	p := filepath.Join(dir, "staged.bin")
	if err := os.WriteFile(p, []byte("0123456789"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if got := stagedLogicalSize(p, 42); got != 42 {
		t.Fatalf("声明 size 优先，got %d want 42", got)
	}
	if got := stagedLogicalSize(p, 0); got != 10 {
		t.Fatalf("未声明时 stat 暂存文件，got %d want 10", got)
	}
	if got := stagedLogicalSize(filepath.Join(dir, "nope.bin"), 0); got != 0 {
		t.Fatalf("都不可得 ⇒ 0，got %d", got)
	}
}

// ── 转发面（漏转发 = 能力静默失效） ──────────────────────────────────────

// forwardInner 记录被调用的能力（用于断言 CapacityFS 逐项转发）。
type forwardInner struct {
	fakeInner
	called []string
}

func (f *forwardInner) Flush() error { f.called = append(f.called, "Flush"); return nil }

func (f *forwardInner) OpenRangeRead(context.Context, string, int64, int64) (io.ReadCloser, error) {
	f.called = append(f.called, "OpenRangeRead")
	return nil, nil
}

func (f *forwardInner) DirectURL(context.Context, string) (string, bool, error) {
	f.called = append(f.called, "DirectURL")
	return "https://x", true, nil
}

func (f *forwardInner) SourceStat(context.Context, string) (*syncpkg.Entry, error) {
	f.called = append(f.called, "SourceStat")
	return &syncpkg.Entry{Path: "src"}, nil
}

func (f *forwardInner) IsLocalVolume() bool {
	f.called = append(f.called, "IsLocalVolume")
	return true
}

// TestCapacityFS_ForwardsCapabilities 锁定可选能力转发（漏转发 ⇒ 消费方静默退回昂贵路径）。
func TestCapacityFS_ForwardsCapabilities(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	inner := &forwardInner{sizes: map[string]int64{}}

	// Flush 的语义是「把**账本**待落盘变更写入快照」（不是转发内层 FS 的 Flush）。
	c := &fakeCounter{}
	f := Wrap(inner, c)
	if err := f.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if c.flushes != 1 {
		t.Fatalf("Flush 必须落账本（counter），got %d 次", c.flushes)
	}
	if _, err := f.ListDir(ctx, "user"); err != nil {
		t.Fatalf("ListDir: %v", err)
	}
	if _, err := f.SourceStat(ctx, "user/a"); err != nil {
		t.Fatalf("SourceStat: %v", err)
	}
	if _, err := f.OpenRangeRead(ctx, "user/a", 0, 1); err != nil {
		t.Fatalf("OpenRangeRead: %v", err)
	}
	if _, ok, err := f.DirectURL(ctx, "user/a"); err != nil || !ok {
		t.Fatalf("DirectURL: ok=%v err=%v", ok, err)
	}
	if !f.IsLocalVolume() {
		t.Fatal("IsLocalVolume 应转发内层")
	}
	for _, want := range []string{"SourceStat", "OpenRangeRead", "DirectURL", "IsLocalVolume"} {
		if !containsCalled(inner.called, want) {
			t.Fatalf("未转发 %s（called=%v）", want, inner.called)
		}
	}
	if f.Inner() == nil {
		t.Fatal("Inner 必须返回内层 FS（trusted 据此区分转发层）")
	}
}

// containsCalled 判断能力名是否出现在调用记录里。
func containsCalled(calls []string, want string) bool {
	return slices.Contains(calls, want)
}
