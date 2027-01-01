// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package clustercoord

// index_sync_gaps_test.go 补集群索引同步的剩余分支（此前 `StartClusterIndexSync`/`Stop` 0%、
// `handleChange` 53.8%、`resyncOnce` 64.3%、`run` 64.7%、`newResyncLoop` 66.7%、`Load` 71.4%、
// `consume` 75%）：
//
//   - `Stop` 幂等（`sync.Once`）且唤醒阻塞中的 consume；`run` 在 Watch 报错时**按 ctx 退出**
//     （不无限重试），订阅成功则关闭 `ready`、消费后回到循环重新订阅；
//   - `consume` 忽略非 `put` 操作与非 `index/` 前缀键（`owner == c.Key`）；
//   - `handleChange`：Watcher 不实现 StateStore ⇒ 只告警不 panic；信封损坏/缺失 ⇒
//     **fail-safe 调 InvalidateIndex**；`ReloadIndex` false ⇒ 不改状态也不误清；
//   - `resyncOnce`：List 失败 ⇒ 记日志返回；跨前缀/空前缀键跳过；损坏信封跳过；
//     `ReloadIndex` false ⇒ **InvalidateIndex（兜底重建）**；
//   - `Publish`/`Load` 的存储错误原样上抛；`newResyncLoop(interval<=0)` ⇒ 默认 5m；
//   - `StartClusterIndexSync`：nil 入参 ⇒ no-op；无 Watcher 存储退化仅 resync；
//     `resyncInterval < 0` 关闭周期兜底；返回的 stop 可重复调用。

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/state"
	"github.com/cocomhub/sproxy/pkg/testutil"
)

// memStore 是内存 StateStore（非 Watcher），可注入各自失败点。
type memStore struct {
	mu      sync.Mutex
	data    map[string][]byte
	putErr  error
	getErr  error
	listErr error
}

func newMemStore() *memStore { return &memStore{data: map[string][]byte{}} }

func (m *memStore) Get(_ context.Context, k string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.getErr != nil {
		return nil, m.getErr
	}
	v, ok := m.data[k]
	if !ok {
		return nil, state.ErrKeyNotFound
	}
	return v, nil
}

func (m *memStore) Put(_ context.Context, k string, d []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.putErr != nil {
		return m.putErr
	}
	m.data[k] = append([]byte(nil), d...)
	return nil
}

func (m *memStore) Delete(_ context.Context, k string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.data, k)
	return nil
}

func (m *memStore) List(_ context.Context, prefix string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.listErr != nil {
		return nil, m.listErr
	}
	var out []string
	for k := range m.data {
		if strings.HasPrefix(k, prefix) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out, nil
}

func (m *memStore) CAS(_ context.Context, k string, old, newData []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur, ok := m.data[k]
	if old == nil && ok {
		return state.ErrCASMismatch
	}
	if old != nil && (!ok || string(cur) != string(old)) {
		return state.ErrCASMismatch
	}
	m.data[k] = append([]byte(nil), newData...)
	return nil
}

// watcherOnlyStore 只实现 state.Watcher（不实现 StateStore）——触发 handleChange 的装配错分支。
type watcherOnlyStore struct{ ch chan state.Change }

func (w *watcherOnlyStore) Watch(context.Context, string) (<-chan state.Change, error) {
	return w.ch, nil
}

// scriptWatcher 按脚本返回 Watch 结果（前 errs 次报错，其后返回 chans 里的通道）。
type scriptWatcher struct {
	mu    sync.Mutex
	calls int
	errs  int
	chans []chan state.Change
}

func (w *scriptWatcher) Watch(context.Context, string) (<-chan state.Change, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls++
	if w.calls <= w.errs {
		return nil, errors.New("watch 建立失败")
	}
	idx := w.calls - w.errs - 1
	if idx < len(w.chans) {
		return w.chans[idx], nil
	}
	// 用完脚本后返回一个永不发送的通道（由 stop/ctx 退出）。
	return make(chan state.Change), nil
}

func (w *scriptWatcher) callCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.calls
}

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(discardWriter{}, nil))
}

type discardWriter struct{}

func (discardWriter) Write(p []byte) (int, error) { return len(p), nil }

// TestIndexSyncLoop_StopIsIdempotentAndWakesConsume：Stop 幂等且能唤醒阻塞中的 consume。
func TestIndexSyncLoop_StopIsIdempotentAndWakesConsume(t *testing.T) {
	t.Parallel()
	st := state.NewLocalStateStore(t.TempDir(), quietLogger(), state.WithPollInterval(20*time.Millisecond))
	svc := &fakeIndexService{applyRev: true}
	loop := newIndexSyncLoop(t.Context(), st, svc, "index/", quietLogger())
	loop.Start()
	loop.Stop()
	loop.Stop() // 幂等（sync.Once）——第二次不得 panic/阻塞
}

// TestIndexSyncLoop_RunExitsOnWatchErrorWhenCtxCanceled：Watch 持续报错时 ctx 取消必须退出
// （不得无限重试）。
func TestIndexSyncLoop_RunExitsOnWatchErrorWhenCtxCanceled(t *testing.T) {
	t.Parallel()
	w := &scriptWatcher{errs: 1 << 30}
	svc := &fakeIndexService{applyRev: true}
	ctx, cancel := context.WithCancel(t.Context())
	loop := newIndexSyncLoop(ctx, w, svc, "index/", quietLogger())
	done := make(chan struct{})
	loop.wg.Add(1) // 直接调 run 需自计 wg（Start 才做 Add）
	go func() { loop.run(); close(done) }()
	if !testutil.WaitForBool(testutil.ScaleTimeout(3*time.Second), func() bool { return w.callCount() >= 1 }) {
		t.Fatal("run 应至少调用一次 Watch")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(testutil.ScaleTimeout(5 * time.Second)):
		t.Fatal("ctx 取消后 run 应退出（Watch 报错分支的退避等待必须响应 ctx）")
	}
}

// TestIndexSyncLoop_RunResubscribesAfterChannelClose：消费通道关闭后重新订阅（Watch 再次调用）。
func TestIndexSyncLoop_RunResubscribesAfterChannelClose(t *testing.T) {
	t.Parallel()
	first := make(chan state.Change)
	close(first) // 立即关闭 ⇒ consume 返回 ⇒ run 重新订阅
	second := make(chan state.Change)
	w := &scriptWatcher{errs: 0, chans: []chan state.Change{first, second}}
	svc := &fakeIndexService{applyRev: true}
	loop := newIndexSyncLoop(t.Context(), w, svc, "index/", quietLogger())
	loop.Start() // 等 ready（首次订阅成功）
	if !testutil.WaitForBool(testutil.ScaleTimeout(3*time.Second), func() bool { return w.callCount() >= 2 }) {
		t.Fatalf("通道关闭后应重新订阅，Watch 调用次数=%d", w.callCount())
	}
	loop.Stop()
}

// TestIndexSyncLoop_ConsumeIgnoresNonPutAndForeignKeys：非 put 与外键一律跳过，只处理本前缀 put。
func TestIndexSyncLoop_ConsumeIgnoresNonPutAndForeignKeys(t *testing.T) {
	t.Parallel()
	m := newMemStore()
	env := files.NewIndexEnvelope(1, "node-1", map[string]*files.IndexSnapshotEntry{
		"a.txt": {Name: "a.txt", Base: "a"},
	})
	data, _ := json.Marshal(env)
	_ = m.Put(context.Background(), "index/ownerB", data)

	svc := &fakeIndexService{applyRev: true}
	loop := newIndexSyncLoop(context.Background(), &syncStoreWrapper{memStore: m}, svc, "index/", quietLogger())
	ch := make(chan state.Change, 4)
	ch <- state.Change{Key: "index/ownerA", Op: "delete"} // 非 put ⇒ 跳过
	ch <- state.Change{Key: "index/", Op: "put"}          // owner 空 ⇒ 跳过
	ch <- state.Change{Key: "other/ownerC", Op: "put"}    // 非本前缀（TrimPrefix 不变）⇒ 跳过
	ch <- state.Change{Key: "index/ownerB", Op: "put"}    // 唯一有效
	close(ch)
	loop.consume(ch)
	if got := svc.reloaded.Load(); got != 1 {
		t.Fatalf("只应处理 1 条有效 put，got %d", got)
	}
	if got := svc.reloadedOwner(); got != "ownerB" {
		t.Fatalf("owner = %q, want ownerB", got)
	}
}

// syncStoreWrapper 让内存存储同时满足 Watcher（供 newIndexSyncLoop 参数类型）。
type syncStoreWrapper struct{ *memStore }

func (s *syncStoreWrapper) Watch(context.Context, string) (<-chan state.Change, error) {
	return make(chan state.Change), nil
}

// TestIndexSyncLoop_HandleChangeBranches：装配错（非 StateStore）/损坏信封（Invalidate）/
// 旧 rev（不改状态）。
func TestIndexSyncLoop_HandleChangeBranches(t *testing.T) {
	t.Parallel()

	// ① Watcher 不实现 StateStore ⇒ 只告警，不 panic 不调 svc。
	svc1 := &fakeIndexService{applyRev: true}
	loop1 := newIndexSyncLoop(context.Background(), &watcherOnlyStore{ch: make(chan state.Change)}, svc1, "index/", quietLogger())
	loop1.handleChange("ownerA")
	if svc1.reloaded.Load() != 0 || svc1.invalidatedCount() != 0 {
		t.Fatalf("装配错不应触达 svc: reloaded=%d invalidated=%d", svc1.reloaded.Load(), svc1.invalidatedCount())
	}

	// ② 信封损坏（非 JSON）⇒ fail-safe 调 InvalidateIndex（全量重建）。
	m := newMemStore()
	_ = m.Put(context.Background(), "index/ownerBad", []byte("not-json"))
	svc2 := &fakeIndexService{applyRev: true}
	loop2 := newIndexSyncLoop(context.Background(), &syncStoreWrapper{memStore: m}, svc2, "index/", quietLogger())
	loop2.handleChange("ownerBad")
	if svc2.invalidatedCount() != 1 {
		t.Fatalf("损坏信封应 InvalidateIndex（fail-safe），got %d", svc2.invalidatedCount())
	}
	if svc2.reloaded.Load() != 0 {
		t.Fatal("损坏信封不应调用 ReloadIndex")
	}

	// ③ 有效信封但 ReloadIndex 返回 false（旧 rev）⇒ 不误清、不重载。
	m2 := newMemStore()
	env := files.NewIndexEnvelope(1, "node-1", map[string]*files.IndexSnapshotEntry{"x.txt": {Name: "x.txt"}})
	data, _ := json.Marshal(env)
	_ = m2.Put(context.Background(), "index/ownerOld", data)
	svc3 := &fakeIndexService{applyRev: false}
	loop3 := newIndexSyncLoop(context.Background(), &syncStoreWrapper{memStore: m2}, svc3, "index/", quietLogger())
	loop3.handleChange("ownerOld")
	if svc3.reloaded.Load() != 0 || svc3.invalidatedCount() != 0 {
		t.Fatalf("旧 rev 不应改状态: reloaded=%d invalidated=%d", svc3.reloaded.Load(), svc3.invalidatedCount())
	}
}

// TestIndexSyncAdapter_PublishAndLoadErrors：存储错误原样上抛；损坏载荷 Load 报错。
func TestIndexSyncAdapter_PublishAndLoadErrors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	m := newMemStore()
	a := &IndexSyncAdapter{st: m, logger: quietLogger(), prefix: "index/"}

	// Publish 成功 → Load 读回信封（字段/条目一致）。
	entries := map[string]*files.IndexSnapshotEntry{"a.txt": {Name: "a.txt", Base: "a"}}
	if err := a.Publish(ctx, "ownerA", entries); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	got, err := a.Load(ctx, "ownerA")
	if err != nil || got == nil || len(got.Entries) != 1 || got.Entries["a.txt"].Base != "a" {
		t.Fatalf("Load: env=%+v err=%v", got, err)
	}

	// Put 失败 ⇒ Publish 原样上抛。
	m.putErr = errors.New("put 失败")
	if err := a.Publish(ctx, "ownerB", entries); !errors.Is(err, m.putErr) {
		t.Fatalf("Publish 应上抛存储错误，got %v", err)
	}
	m.putErr = nil

	// Get 未命中 ⇒ Load 返回 ErrKeyNotFound。
	if _, err := a.Load(ctx, "ownerMissing"); !errors.Is(err, state.ErrKeyNotFound) {
		t.Fatalf("缺失键应 ErrKeyNotFound，got %v", err)
	}
	// Get 通用错误 ⇒ 原样上抛。
	m.getErr = errors.New("get 失败")
	if _, err := a.Load(ctx, "ownerA"); !errors.Is(err, m.getErr) {
		t.Fatalf("Load 应上抛存储错误，got %v", err)
	}
	m.getErr = nil
	// 载荷损坏 ⇒ Load 报错（unmarshal）。
	_ = m.Put(ctx, "index/ownerCorrupt", []byte("{bad"))
	if _, err := a.Load(ctx, "ownerCorrupt"); err == nil {
		t.Fatal("损坏载荷 Load 应报错")
	}
}

// TestResyncLoop_Branches：interval 默认值；List 失败；跨前缀键跳过；旧 rev ⇒ Invalidate。
func TestResyncLoop_Branches(t *testing.T) {
	t.Parallel()
	// interval <= 0 ⇒ 默认 5 分钟。
	if l := newResyncLoop(context.Background(), newMemStore(), &fakeIndexService{}, "index/", 0, quietLogger()); l.interval != 5*time.Minute {
		t.Fatalf("interval=0 应默认 5m，got %v", l.interval)
	}
	if l := newResyncLoop(context.Background(), newMemStore(), &fakeIndexService{}, "index/", -time.Second, quietLogger()); l.interval != 5*time.Minute {
		t.Fatalf("interval<0 应默认 5m，got %v", l.interval)
	}

	// List 失败 ⇒ 记日志返回（不 panic、不触达 svc）。
	mErr := newMemStore()
	mErr.listErr = errors.New("list 失败")
	svcErr := &fakeIndexService{applyRev: true}
	newResyncLoop(context.Background(), mErr, svcErr, "index/", time.Minute, quietLogger()).resyncOnce()
	if svcErr.reloaded.Load() != 0 {
		t.Fatal("List 失败不应调用 ReloadIndex")
	}

	// 混合键（跨前缀 / 根键 / 损坏 / 旧 rev）：只有有效条目触达 svc，且旧 rev ⇒ Invalidate。
	m := newMemStore()
	good := files.NewIndexEnvelope(2, "node-1", map[string]*files.IndexSnapshotEntry{"x.txt": {Name: "x.txt"}})
	goodData, _ := json.Marshal(good)
	_ = m.Put(context.Background(), "index/ownerOld", goodData)
	_ = m.Put(context.Background(), "index/", goodData)        // owner 空 ⇒ 跳过
	_ = m.Put(context.Background(), "other/foreign", goodData) // 非本前缀
	_ = m.Put(context.Background(), "index/ownerCorrupt", []byte("bad"))

	svcOld := &fakeIndexService{applyRev: false}
	newResyncLoop(context.Background(), m, svcOld, "index/", time.Minute, quietLogger()).resyncOnce()
	if svcOld.reloaded.Load() != 0 {
		t.Fatalf("旧 rev 不应重载，got %d", svcOld.reloaded.Load())
	}
	if svcOld.invalidatedCount() != 1 {
		t.Fatalf("ReloadIndex false 应 InvalidateIndex 兜底重建，got %d", svcOld.invalidatedCount())
	}

	// 有效条目（applyRev=true）⇒ 重载一次。
	svcOK := &fakeIndexService{applyRev: true}
	newResyncLoop(context.Background(), m, svcOK, "index/", time.Minute, quietLogger()).resyncOnce()
	if svcOK.reloaded.Load() != 1 || svcOK.reloadedOwner() != "ownerOld" {
		t.Fatalf("应重载 ownerOld 一次: reloaded=%d owner=%q", svcOK.reloaded.Load(), svcOK.reloadedOwner())
	}
}

// TestStartClusterIndexSync_Branches：nil 入参 no-op；无 Watcher 退化为仅 resync；
// 负 interval 关闭周期兜底；返回的 stop 可重复调用。
func TestStartClusterIndexSync_Branches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// nil 入参 ⇒ 返回 no-op stop（可调用不 panic）。
	stopNil := StartClusterIndexSync(ctx, nil, &files.Service{}, time.Second, nil)
	stopNil()
	stopNil()
	stopNil2 := StartClusterIndexSync(ctx, newMemStore(), nil, time.Second, nil)
	stopNil2()

	// 无 Watcher 的 StateStore + 零值 Service（AttachIndexSync nil 安全）⇒ 仅 resync；
	// 负 interval 关闭 resync ⇒ 不启任何循环，stop 仍可调。
	stopNoWatch := StartClusterIndexSync(ctx, newMemStore(), &files.Service{}, 20*time.Millisecond, nil)
	stopNoWatch()

	stopNoResync := StartClusterIndexSync(ctx, newMemStore(), &files.Service{}, -1, quietLogger())
	stopNoResync()

	// 真实 LocalStateStore（实现 Watcher）⇒ 启动 watch + resync，stop 收尾不阻塞。
	st := state.NewLocalStateStore(t.TempDir(), quietLogger(), state.WithPollInterval(20*time.Millisecond))
	stopBoth := StartClusterIndexSync(t.Context(), st, &files.Service{}, 30*time.Millisecond, quietLogger())
	var wg sync.WaitGroup
	wg.Add(1)
	stopped := atomic.Bool{}
	go func() {
		defer wg.Done()
		stopBoth()
		stopped.Store(true)
	}()
	wg.Wait()
	if !stopped.Load() {
		t.Fatal("stop 应完成")
	}
}
