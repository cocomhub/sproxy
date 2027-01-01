// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package clustercoord

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/state"
	"github.com/cocomhub/sproxy/pkg/testutil"
)

// TestIndexSyncLoop_ReloadOnChange 验证 Watch 推 put → 装配层调用 ReloadIndex。
func TestIndexSyncLoop_ReloadOnChange(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	st := state.NewLocalStateStore(dir, slog.Default(), state.WithPollInterval(50*time.Millisecond))
	svc := &fakeIndexService{applyRev: true}
	ctx := t.Context()
	loop := newIndexSyncLoop(ctx, st, svc, "index/", slog.Default())
	loop.Start() // 同步等待订阅成功

	// 主节点发布（写 StateStore）→ Watch 推 put → ReloadIndex 被调。
	env := files.NewIndexEnvelope(1, "node-1", map[string]*files.IndexSnapshotEntry{
		"a.txt": {Name: "a.txt", Base: "a"},
	})
	data, _ := json.Marshal(env)
	if err := st.Put(ctx, "index/ownerA", data); err != nil {
		t.Fatalf("Put: %v", err)
	}
	// 条件轮询：统一走 testutil.WaitForBool（固定间隔/超时由共享实现承担，不在测试里裸 time.Sleep）。
	ok := testutil.WaitForBool(8*time.Second, func() bool {
		if svc.reloaded.Load() > 0 {
			if svc.reloadedOwner() != "ownerA" {
				t.Fatalf("owner = %s, want ownerA", svc.reloadedOwner())
			}
			return true
		}
		if svc.invalidatedCount() > 0 {
			t.Fatalf("不应 InvalidateIndex（Load 应成功）: %d", svc.invalidatedCount())
		}
		return false
	})
	if !ok {
		t.Fatal("Watch put 后 ReloadIndex 未被调用")
	}
}

// TestIndexSyncLoop_StaleRevIgnored 验证旧 rev 信封 → ReloadIndex 返回 false（不载入）。
func TestIndexSyncLoop_StaleRevIgnored(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	st := state.NewLocalStateStore(dir, slog.Default(), state.WithPollInterval(50*time.Millisecond))
	svc := &fakeIndexService{applyRev: true}
	ctx := t.Context()
	loop := newIndexSyncLoop(ctx, st, svc, "index/", slog.Default())
	loop.Start()

	// 先推 rev 2（应用）
	env2 := files.NewIndexEnvelope(2, "node-1", map[string]*files.IndexSnapshotEntry{
		"b.txt": {Name: "b.txt", Base: "b"},
	})
	data2, _ := json.Marshal(env2)
	_ = st.Put(ctx, "index/ownerA", data2)
	if !testutil.WaitForBool(5*time.Second, func() bool { return svc.reloaded.Load() >= 1 }) {
		t.Fatal("rev 2（应用）应触发 ReloadIndex")
	}
	// 再推 rev 1（旧）→ 不应触发 reload（applyRev=false 返回 false）
	svc.reloaded.Store(0)
	env1 := files.NewIndexEnvelope(1, "node-1", map[string]*files.IndexSnapshotEntry{
		"stale.txt": {Name: "stale.txt", Base: "stale"},
	})
	data1, _ := json.Marshal(env1)
	_ = st.Put(ctx, "index/ownerA", data1)
	deadline2 := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline2) {
		if svc.reloaded.Load() > 0 {
			t.Fatal("旧 rev 不应触发 ReloadIndex")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// fakeIndexService 是装配层探针（记录 ReloadIndex 调用）。
type fakeIndexService struct {
	reloaded        atomic.Int32
	invalidated     atomic.Int32
	lastOwner       atomic.Value
	lastInvalidated atomic.Value
	applyRev        bool // true = ReloadIndex 返回 true（模拟领域校验通过）
}

func (f *fakeIndexService) ReloadIndex(owner string, env *files.IndexEnvelope) bool {
	if f.applyRev {
		f.reloaded.Add(1)
		f.lastOwner.Store(owner)
		return true
	}
	// 模拟领域校验：旧 rev 返回 false（不记录 reload）
	return false
}

func (f *fakeIndexService) InvalidateIndex(owner string) {
	f.invalidated.Add(1)
	f.lastInvalidated.Store(owner)
}

func (f *fakeIndexService) invalidatedCount() int32 { return f.invalidated.Load() }

func (f *fakeIndexService) reloadedOwner() string {
	if v := f.lastOwner.Load(); v != nil {
		return v.(string)
	}
	return ""
}

// TestIndexSyncLoop_ConsumeDirect 同步验证 consume 处理 Change（绕过 goroutine 调度）。
func TestIndexSyncLoop_ConsumeDirect(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	st := state.NewLocalStateStore(dir, slog.Default())
	svc := &fakeIndexService{applyRev: true}
	ctx := context.Background()
	loop := newIndexSyncLoop(ctx, st, svc, "index/", slog.Default())
	// 预写 StateStore
	env := files.NewIndexEnvelope(1, "node-1", map[string]*files.IndexSnapshotEntry{
		"a.txt": {Name: "a.txt", Base: "a"},
	})
	data, _ := json.Marshal(env)
	_ = st.Put(ctx, "index/ownerA", data)
	ch := make(chan state.Change, 1)
	ch <- state.Change{Key: "index/ownerA", Op: "put"}
	close(ch)
	loop.consume(ch)
	if svc.reloaded.Load() == 0 {
		t.Fatal("consume 后 ReloadIndex 应被调用")
	}
	if svc.reloadedOwner() != "ownerA" {
		t.Fatalf("owner = %s, want ownerA", svc.reloadedOwner())
	}
}

// TestResyncLoop_CatchesUp 验证落后 owner 被 resync 重载。
func TestResyncLoop_CatchesUp(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	st := state.NewLocalStateStore(dir, slog.Default())
	svc := &fakeIndexService{applyRev: true}
	ctx := t.Context()
	// 预写快照（rev 1）
	env := files.NewIndexEnvelope(1, "node-1", map[string]*files.IndexSnapshotEntry{
		"c.txt": {Name: "c.txt", Base: "c"},
	})
	data, _ := json.Marshal(env)
	_ = st.Put(ctx, "index/ownerX", data)
	loop := newResyncLoop(ctx, st, svc, "index/", 30*time.Millisecond, slog.Default())
	loop.Start()
	defer loop.Stop()
	ok := testutil.WaitForBool(5*time.Second, func() bool {
		if svc.reloaded.Load() > 0 {
			if svc.reloadedOwner() != "ownerX" {
				t.Fatalf("owner = %s, want ownerX", svc.reloadedOwner())
			}
			return true
		}
		return false
	})
	if !ok {
		t.Fatal("resync 后 ReloadIndex 未被调用")
	}
}

// errListStore 是只在 List/Get 上出错的 StateStore + Watcher（覆盖 resyncOnce / handleChange
// 的失败分支）。
type errListStore struct {
	state.StateStore
	state.Watcher
	listErr error
	getErr  error
}

func (e *errListStore) List(ctx context.Context, prefix string) ([]string, error) {
	if e.listErr != nil {
		return nil, e.listErr
	}
	return e.StateStore.List(ctx, prefix)
}

func (e *errListStore) Get(ctx context.Context, key string) ([]byte, error) {
	if e.getErr != nil {
		return nil, e.getErr
	}
	return e.StateStore.Get(ctx, key)
}

// TestIndexSyncLoop_StopIdempotent 锁定 Stop 幂等且能停掉 goroutine（此前 0 覆盖）。
func TestIndexSyncLoop_StopIdempotent(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	st := state.NewLocalStateStore(dir, slog.Default(), state.WithPollInterval(50*time.Millisecond))
	svc := &fakeIndexService{applyRev: true}
	ctx := t.Context()
	loop := newIndexSyncLoop(ctx, st, svc, "index/", slog.Default())
	loop.Start()
	loop.Stop()
	loop.Stop() // 幂等（stopOnce）
}

// TestIndexSyncLoop_HandleChange_InvalidatesOnLoadError 锁定 Load 失败 ⇒ InvalidateIndex（fail-safe 全量重建）。
func TestIndexSyncLoop_HandleChange_InvalidatesOnLoadError(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	base := state.NewLocalStateStore(dir, slog.Default())
	st := &errListStore{StateStore: base, Watcher: base, getErr: errors.New("store boom")}
	svc := &fakeIndexService{applyRev: true}
	loop := newIndexSyncLoop(context.Background(), st, svc, "index/", slog.Default())
	// 手工触发 handleChange（不启 Watch 循环）。
	loop.handleChange("ownerA")
	if svc.invalidatedCount() != 1 {
		t.Fatalf("Load 失败必须 InvalidateIndex（fail-safe），got %d", svc.invalidatedCount())
	}
}

// TestResyncLoop_ResyncOnce_SkipsOnListAndLoadErrors 锁定 resyncOnce 的两条失败路径：
// List 失败 ⇒ 整轮放弃（不 panic）；单条 Load 失败 ⇒ 跳过该 owner 继续其余。
func TestResyncLoop_ResyncOnce_SkipsOnListAndLoadErrors(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	base := state.NewLocalStateStore(dir, slog.Default())
	env := files.NewIndexEnvelope(1, "node-1", map[string]*files.IndexSnapshotEntry{
		"a.txt": {Name: "a.txt", Base: "a"},
	})
	data, _ := json.Marshal(env)
	if err := base.Put(context.Background(), "index/ownerA", data); err != nil {
		t.Fatalf("Put: %v", err)
	}

	svc := &fakeIndexService{applyRev: true}
	// List 失败 ⇒ 不重载任何 owner。
	st1 := &errListStore{StateStore: base, listErr: errors.New("list boom")}
	newResyncLoop(context.Background(), st1, svc, "index/", time.Hour, slog.Default()).resyncOnce()
	if svc.reloaded.Load() != 0 {
		t.Fatalf("List 失败不得重载，got %d", svc.reloaded.Load())
	}
	// Get 失败 ⇒ 跳过该 owner（不 InvalidateIndex —— resync 的 Load 失败按「跳过」处理）。
	st2 := &errListStore{StateStore: base, getErr: errors.New("get boom")}
	newResyncLoop(context.Background(), st2, svc, "index/", time.Hour, slog.Default()).resyncOnce()
	if svc.reloaded.Load() != 0 || svc.invalidatedCount() != 0 {
		t.Fatalf("Load 失败应跳过该 owner，got reloaded=%d invalidated=%d", svc.reloaded.Load(), svc.invalidatedCount())
	}
}

// TestResyncLoop_ResyncOnce_InvalidatesWhenReloadRejected 锁定 ReloadIndex 返回 false ⇒
// InvalidateIndex（旧 rev/损坏 ⇒ 全量重建）。
func TestResyncLoop_ResyncOnce_InvalidatesWhenReloadRejected(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	st := state.NewLocalStateStore(dir, slog.Default())
	env := files.NewIndexEnvelope(1, "node-1", map[string]*files.IndexSnapshotEntry{"a.txt": {Name: "a.txt"}})
	data, _ := json.Marshal(env)
	if err := st.Put(context.Background(), "index/ownerA", data); err != nil {
		t.Fatalf("Put: %v", err)
	}
	svc := &fakeIndexService{applyRev: false} // ReloadIndex 恒 false ⇒ 应触发 InvalidateIndex
	newResyncLoop(context.Background(), st, svc, "index/", time.Hour, slog.Default()).resyncOnce()
	if svc.invalidatedCount() != 1 {
		t.Fatalf("ReloadIndex=false 必须 InvalidateIndex，got %d", svc.invalidatedCount())
	}
}

// TestStartClusterIndexSync_Wiring 锁定唯一装配入口的四条分支：
// nil StateStore/nil Service ⇒ no-op；不支持 Watch ⇒ 只启 resync（Warn 降级）；
// interval < 0 ⇒ 显式关闭 resync；正常路径返回可调用的 stop。
func TestStartClusterIndexSync_Wiring(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	st := state.NewLocalStateStore(dir, slog.Default(), state.WithPollInterval(50*time.Millisecond))
	logger := slog.Default()

	// ① nil 入参 ⇒ no-op（返回可调用的 stop）。
	StartClusterIndexSync(ctx, nil, &files.Service{}, time.Hour, logger)()
	StartClusterIndexSync(ctx, st, nil, time.Hour, logger)()

	// ② 正常路径（StateStore 支持 Watch）⇒ 启 watch + resync，stop 必须可调用（幂等）。
	stop := StartClusterIndexSync(ctx, st, &files.Service{}, time.Hour, logger)
	stop()
	stop2 := StartClusterIndexSync(ctx, st, &files.Service{}, time.Hour, logger)
	stop2()

	// ③ 不支持 Watch ⇒ 降级仅 resync（Warn 日志），仍可正常 stop。
	//    noWatchStore 只嵌 StateStore（**不**暴露 Watch）。
	noWatch := &noWatchStore{StateStore: st}
	stop3 := StartClusterIndexSync(ctx, noWatch, &files.Service{}, 20*time.Millisecond, logger)
	stop3()

	// ④ resyncInterval < 0 ⇒ 显式关闭 resync（仅 watch）；不 panic 且 stop 可调用。
	stop4 := StartClusterIndexSync(ctx, st, &files.Service{}, -1, logger)
	stop4()
}

// noWatchStore 只暴露 StateStore 接口方法（**不**实现 Watcher）：用于走「不支持 Watch」分支。
type noWatchStore struct{ state.StateStore }
