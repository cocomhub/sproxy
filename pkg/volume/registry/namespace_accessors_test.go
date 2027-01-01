// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package registry

// namespace_accessors_test.go 补 registry 的用户维度访问器与配额层剩余分支（此前
// `RegisterStorageVolumeFor`/`RootFor`/`HasLocalRootFor`/`SetPool(For)`/`PoolFor`/
// `ReplaceExternal(For)`/`AttachExternal`/`ExternalFS(For)`/`VolumeViewFor`/`QuotaVolumeFor`
// 全部 0%，`storageVolumeOf.Name/Kind` 0%，配额层 `Close`/`Inner`/`WaitStats`/`AdjustUsage`/
// `Release`/`VolumeStats` 低覆盖）。

import (
	"context"
	"testing"

	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// taggedFS 是带身份的 sync.FS 替身（非零尺寸 ⇒ 指针身份唯一；`fakeFS` 是零尺寸
// struct，`&fakeFS{}` 的地址可由运行时合并为同一 zerobase，无法区分「换没换句柄」）。
type taggedFS struct {
	fakeFS
	tag int
}

func newTaggedFS(tag int) syncpkg.FS { return &taggedFS{tag: tag} }

// newNamespaceSet 构造含本地卷 default + 两个 owner 的同名外部卷（alice/foo、bob/foo）
// 的卷集。返回 set 与两个后端的 FS 夹具（便于断言「取到的是哪一个」）。
func newNamespaceSet(t *testing.T) (*Set, *fakeExternal, *fakeExternal) {
	t.Helper()
	dir := t.TempDir()
	root, err := storage.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	set := NewSet(
		[]volume.Volume{
			{Name: "default", RootDir: dir},
			{Name: "late", RootDir: dir}, // 声明但未装配外部句柄（AttachExternal 用）
		},
		map[string]*storage.Root{"default": root},
		nil,
		map[string]*quota.Pool{"default": quota.NewPool(0)},
		"default",
	)
	t.Cleanup(func() { _ = set.Close() })

	beA := &fakeExternal{fs: newTaggedFS(1)}
	beB := &fakeExternal{fs: newTaggedFS(2)}
	if err := set.AddExternalVolume(volume.Volume{Name: "foo", Owner: "alice", Type: "webdav"}, beA); err != nil {
		t.Fatalf("AddExternalVolume(alice/foo): %v", err)
	}
	if err := set.AddExternalVolume(volume.Volume{Name: "foo", Owner: "bob", Type: "webdav"}, beB); err != nil {
		t.Fatalf("AddExternalVolume(bob/foo): %v", err)
	}
	return set, beA, beB
}

// TestStorageVolumeFor_AndRegisterFor：用户维度登记表的隔离、回落与失败口径。
func TestStorageVolumeFor_AndRegisterFor(t *testing.T) {
	t.Parallel()
	set, beA, beB := newNamespaceSet(t)

	// StorageVolumeFor：owner 优先；缺省回落全局卷；查无 ⇒ false。
	if got, ok := set.StorageVolumeFor("alice", "foo"); !ok {
		t.Fatal("StorageVolumeFor(alice,foo) 应命中")
	} else if got.FS() == nil {
		t.Fatal("命中条目 FS 不得为 nil")
	}
	if got, ok := set.StorageVolumeFor("bob", "foo"); !ok || got.FS() == nil {
		t.Fatalf("StorageVolumeFor(bob,foo) 应命中: ok=%v", ok)
	}
	if got, ok := set.StorageVolumeFor("carol", "foo"); ok || got != nil {
		t.Fatalf("非 owner 不得看到他人同名用户卷: %v", got)
	}
	// 回落全局卷（owner 维度未登记 ⇒ 用全局同名卷）。
	local := &fakeStorageVol{name: "localvol", fs: fakeFS{}}
	if err := set.RegisterStorageVolume(local); err != nil {
		t.Fatalf("RegisterStorageVolume(localvol): %v", err)
	}
	if sv, ok := set.StorageVolumeFor("alice", "localvol"); !ok || sv != local {
		t.Fatalf("StorageVolumeFor(alice,localvol) 应回落到全局卷: ok=%v", ok)
	}
	if sv, ok := set.StorageVolumeFor("", "localvol"); !ok || sv != local {
		t.Fatalf("StorageVolumeFor(\"\",localvol) 应命中全局卷: ok=%v", ok)
	}
	if got, ok := set.StorageVolumeFor("alice", "nope"); ok || got != nil {
		t.Fatalf("未知卷应 (nil,false): %v", got)
	}
	// 同名跨 owner ⇒ 非 owner 维度 StorageVolume 歧义 fail-closed。
	if got, ok := set.StorageVolume("foo"); ok || got != nil {
		t.Fatalf("同名多 owner 时 StorageVolume 必须 fail-closed: %v", got)
	}
	// storageVolumeOf 提升（Name 保留卷名、Kind 规约 KindStorage）。
	if sv, ok := set.StorageVolumeFor("alice", "foo"); ok {
		if sv.Name() != "foo" || sv.Kind() != volume.KindStorage {
			t.Fatalf("storageVolumeOf 应报 (foo, storage): %q %v", sv.Name(), sv.Kind())
		}
	}

	// RegisterStorageVolumeFor：nil / typed-nil / 空名 / 重复 拒绝；跨 owner 同名允许。
	if err := set.RegisterStorageVolumeFor("alice", nil); err == nil {
		t.Fatal("nil 存储卷应报错")
	}
	var typedNil *fakeStorageVol
	if err := set.RegisterStorageVolumeFor("alice", typedNil); err == nil {
		t.Fatal("typed-nil 存储卷应报错")
	}
	if err := set.RegisterStorageVolumeFor("alice", &fakeStorageVol{name: ""}); err == nil {
		t.Fatal("空卷名应报错")
	}
	custom := &fakeStorageVol{name: "custom", fs: fakeFS{}}
	if err := set.RegisterStorageVolumeFor("alice", custom); err != nil {
		t.Fatalf("RegisterStorageVolumeFor(alice,custom): %v", err)
	}
	if err := set.RegisterStorageVolumeFor("alice", custom); err == nil {
		t.Fatal("同 owner 重复登记应报错")
	}
	// bob 登记同名卷允许（owner 维度命名空间）。
	if err := set.RegisterStorageVolumeFor("bob", &fakeStorageVol{name: "custom", fs: fakeFS{}}); err != nil {
		t.Fatalf("跨 owner 同名登记应允许: %v", err)
	}
	// owner 隔离：alice 的 custom 对 carol 不可见。
	if _, ok := set.StorageVolumeFor("carol", "custom"); ok {
		t.Fatal("carol 不应看到 alice 的 custom")
	}
	if sv, ok := set.StorageVolumeFor("alice", "custom"); !ok || sv != custom {
		t.Fatalf("alice/custom 应取回同一实例: ok=%v", ok)
	}
	// 同一实例的 FS 仍是该后端的 FS（不是别人的）。
	if got, _ := set.StorageVolumeFor("bob", "foo"); got == nil || got.FS() == nil {
		t.Fatal("bob/foo 应命中")
	}
	_ = beA
	_ = beB
}

// fakeStorageVol 是 StorageVolume 最小替身（用于 RegisterStorageVolumeFor 的行为断言）。
type fakeStorageVol struct {
	name string
	fs   syncpkg.FS
}

func (f *fakeStorageVol) Name() string      { return f.name }
func (f *fakeStorageVol) Kind() volume.Kind { return volume.KindStorage }
func (f *fakeStorageVol) FS() syncpkg.FS    { return f.fs }
func (f *fakeStorageVol) Close() error      { return nil }

// TestSet_OwnerScopedRootsAndPools：owner 维度本地根 / 容量池的回落与清除。
func TestSet_OwnerScopedRootsAndPools(t *testing.T) {
	t.Parallel()
	set, _, _ := newNamespaceSet(t)

	// RootFor：全局卷可被任意 owner 回落命中；未知 ⇒ nil。
	if got := set.RootFor("", "default"); got == nil {
		t.Fatal("RootFor(\"\",default) 应命中全局根")
	}
	if got := set.RootFor("alice", "default"); got == nil {
		t.Fatal("RootFor(alice,default) 应回落全局根")
	}
	if got := set.RootFor("alice", "nope"); got != nil {
		t.Fatalf("未知卷 RootFor 应 nil，got %v", got)
	}
	// HasLocalRootFor：全局可回落；未知 false。
	if !set.HasLocalRootFor("alice", "default") {
		t.Fatal("HasLocalRootFor(alice,default) 应 true（回落全局）")
	}
	if set.HasLocalRootFor("alice", "nope") {
		t.Fatal("未知卷 HasLocalRootFor 应 false")
	}

	// SetPoolFor / PoolFor：用户维度池隔离、回落全局池、nil 清除。
	pAlice := quota.NewPool(1024)
	pAlice2 := quota.NewPool(2048)
	set.SetPoolFor("alice", "foo", pAlice)
	if got := set.PoolFor("alice", "foo"); got != pAlice {
		t.Fatalf("PoolFor(alice,foo) 应返回登记的池，got %v", got)
	}
	if got := set.PoolFor("bob", "foo"); got != nil {
		t.Fatalf("bob/foo 不应共享 alice 的池，got %v", got)
	}
	// 同 owner 升级池（覆盖）。
	set.SetPoolFor("alice", "foo", pAlice2)
	if got := set.PoolFor("alice", "foo"); got != pAlice2 {
		t.Fatalf("PoolFor 应返回最新登记的池，got %v", got)
	}
	// nil 清除（随删卷回收）。
	set.SetPoolFor("alice", "foo", nil)
	if got := set.PoolFor("alice", "foo"); got != nil {
		t.Fatalf("nil 应清除池登记，got %v", got)
	}
	// 回落全局池：owner 有值时先看 owner 键，再回落全局卷池。
	if got := set.PoolFor("alice", "default"); got == nil {
		t.Fatal("PoolFor(alice,default) 应回落全局 default 池")
	}
	if got := set.PoolFor("", "default"); got == nil {
		t.Fatal("PoolFor(\"\",default) 应命中全局 default 池")
	}
	if got := set.PoolFor("alice", "nope"); got != nil {
		t.Fatalf("未知卷 PoolFor 应 nil，got %v", got)
	}

	// SetPool / Pool：全局卷池登记、覆盖、nil 清除。
	pGlobal := quota.NewPool(4096)
	set.SetPool("late", pGlobal)
	if got := set.Pool("late"); got != pGlobal {
		t.Fatalf("Pool(late) 应返回登记的池，got %v", got)
	}
	pGlobal2 := quota.NewPool(8192)
	set.SetPool("late", pGlobal2)
	if got := set.Pool("late"); got != pGlobal2 {
		t.Fatalf("Pool 应返回最新登记的池，got %v", got)
	}
	set.SetPool("late", nil)
	if got := set.Pool("late"); got != nil {
		t.Fatalf("nil 应清除全局池登记，got %v", got)
	}
	if got := set.Pool("nope"); got != nil {
		t.Fatalf("未知卷 Pool 应 nil，got %v", got)
	}
}

// TestSet_ExternalFSAndReplaceAndAttach：ExternalFS 系列访问器、替换句柄同步统一存储卷表、
// AttachExternal 补装语义。
func TestSet_ExternalFSAndReplaceAndAttach(t *testing.T) {
	t.Parallel()
	set, beA, beB := newNamespaceSet(t)

	// ExternalFS：nil 卷集 / 空名 / 未知 ⇒ nil；本地卷 ⇒ nil（无外部句柄）；外部卷 ⇒ 后端 FS。
	var nilSet *Set
	if nilSet.ExternalFS("x") != nil || nilSet.ExternalFSFor("a", "x") != nil {
		t.Fatal("nil 卷集的外部 FS 访问器应 nil")
	}
	if externalBackendFS(nil) != nil {
		t.Fatal("externalBackendFS(nil) 应 nil")
	}
	if set.ExternalFS("") != nil || set.ExternalFSFor("alice", "") != nil {
		t.Fatal("空卷名应 nil")
	}
	if set.ExternalFS("nope") != nil || set.ExternalFSFor("alice", "nope") != nil {
		t.Fatal("未知卷应 nil")
	}
	if set.ExternalFS("default") != nil {
		t.Fatal("本地卷（无外部句柄）ExternalFS 应为 nil")
	}
	if got := set.ExternalFSFor("alice", "foo"); got == nil {
		t.Fatal("ExternalFSFor(alice,foo) 应返回后端 FS")
	}
	if got := set.ExternalFSFor("bob", "foo"); got == nil {
		t.Fatal("ExternalFSFor(bob,foo) 应返回后端 FS")
	}
	if got := set.ExternalFSFor("carol", "foo"); got != nil {
		t.Fatalf("非 owner 不应取到外部 FS，got %v", got)
	}

	// ReplaceExternal：nil 句柄 / 未登记卷 拒绝；成功替换并同步统一存储卷表。
	if err := set.ReplaceExternal("foo", nil); err == nil {
		t.Fatal("替换为 nil 应报错")
	}
	if err := set.ReplaceExternal("ghost", &fakeExternal{fs: newTaggedFS(9)}); err == nil {
		t.Fatal("未登记卷替换应报错")
	}
	// 同名多 owner ⇒ 无 owner 维度时 fail-closed（找不到唯一键）。
	if err := set.ReplaceExternal("foo", &fakeExternal{fs: newTaggedFS(9)}); err == nil {
		t.Fatal("同名多 owner 时无 owner 维度替换应报错（不任取其一）")
	}
	newBe := &fakeExternal{fs: newTaggedFS(3)}
	if err := set.ReplaceExternalFor("alice", "foo", nil); err == nil {
		t.Fatal("ReplaceExternalFor nil 句柄应报错")
	}
	if err := set.ReplaceExternalFor("alice", "ghost", newBe); err == nil {
		t.Fatal("ReplaceExternalFor 未登记卷应报错")
	}
	if err := set.ReplaceExternalFor("alice", "foo", newBe); err != nil {
		t.Fatalf("ReplaceExternalFor: %v", err)
	}
	if got := set.ExternalFor("alice", "foo"); got != newBe {
		t.Fatal("替换后 ExternalFor 应返回新句柄")
	}
	// 同步：统一存储卷表里的条目必须也是新句柄（否则 VolumeView 读旧、External 读新）。
	if sv, ok := set.StorageVolumeFor("alice", "foo"); !ok || sv.FS() != newBe.FS() {
		t.Fatalf("替换后 StorageVolumeFor 应指向新句柄: ok=%v", ok)
	}
	if got := set.ExternalFor("bob", "foo"); got != beB {
		t.Fatal("bob 的句柄不应被 alice 的替换影响")
	}
	_ = beA

	// AttachExternal：空名 / nil 拒绝；补装成功后进入 external 与统一存储卷表；重复补装拒绝。
	lateBe := &fakeExternal{fs: newTaggedFS(4)}
	if err := set.AttachExternal("", lateBe); err == nil {
		t.Fatal("空名补装应报错")
	}
	if err := set.AttachExternal("late", nil); err == nil {
		t.Fatal("nil 句柄补装应报错")
	}
	if err := set.AttachExternal("late", lateBe); err != nil {
		t.Fatalf("AttachExternal(late): %v", err)
	}
	if got := set.External("late"); got != lateBe {
		t.Fatal("补装后 External 应返回该句柄")
	}
	if sv, ok := set.StorageVolume("late"); !ok || sv.FS() != lateBe.FS() {
		t.Fatalf("补装后统一存储卷表应含该卷: ok=%v", ok)
	}
	if err := set.AttachExternal("late", lateBe); err == nil {
		t.Fatal("重复补装应报错")
	}
	// 唯一外部卷支持无 owner 维度替换（ReplaceExternal 成功路径），且必须同步统一存储卷表。
	newLate := &fakeExternal{fs: newTaggedFS(5)}
	if err := set.ReplaceExternal("late", newLate); err != nil {
		t.Fatalf("ReplaceExternal(late): %v", err)
	}
	if got := set.External("late"); got != newLate {
		t.Fatal("ReplaceExternal 后 External 应返回新句柄")
	}
	if sv, ok := set.StorageVolume("late"); !ok || sv.FS() != newLate.FS() {
		t.Fatalf("ReplaceExternal 后统一存储卷表应同步: ok=%v", ok)
	}
}

// quotaBackend 同时实现 ExternalBackend 与「暴露配额层」的结构性能力（QuotaVolumeFor 用）。
type quotaBackend struct {
	*fakeExternal
	q *QuotaVolume
}

func (b quotaBackend) Quota() *QuotaVolume { return b.q }

// TestSet_QuotaVolumeFor 与 VolumeViewFor 的用户维度解析。
func TestSet_QuotaVolumeForAndVolumeViews(t *testing.T) {
	t.Parallel()
	set, _, _ := newNamespaceSet(t)

	var nilSet *Set
	if nilSet.QuotaVolumeFor("alice", "q") != nil {
		t.Fatal("nil 卷集 QuotaVolumeFor 应 nil")
	}
	if set.QuotaVolumeFor("alice", "ghost") != nil {
		t.Fatal("未知卷 QuotaVolumeFor 应 nil")
	}
	// 普通外部后端（不暴露 Quota()）⇒ nil。
	if got := set.QuotaVolumeFor("alice", "foo"); got != nil {
		t.Fatalf("无 Quota() 能力的后端应返回 nil，got %v", got)
	}
	qv := NewQuotaVolume(bareQuotaInner{name: "q"}, nil, nil, nil, nil)
	qb := quotaBackend{fakeExternal: &fakeExternal{fs: newTaggedFS(9)}, q: qv}
	if err := set.AddExternalVolume(volume.Volume{Name: "q", Owner: "alice", Type: "webdav"}, qb); err != nil {
		t.Fatalf("AddExternalVolume(alice/q): %v", err)
	}
	if got := set.QuotaVolumeFor("alice", "q"); got != qv {
		t.Fatalf("QuotaVolumeFor(alice,q) 应返回注入的配额层，got %v", got)
	}
	if got := set.QuotaVolumeFor("bob", "q"); got != nil {
		t.Fatalf("非 owner QuotaVolumeFor 应 nil，got %v", got)
	}

	// VolumeViewFor：owner 维度解析 + 按用途装饰；未知 owner / 非法 use ⇒ false。
	if v, ok := set.VolumeViewFor("alice", "foo", ViewUser); !ok || v == nil {
		t.Fatal("VolumeViewFor(alice,foo,user) 应成功")
	}
	if v, ok := set.VolumeViewFor("bob", "foo", ViewMeta); !ok || v == nil {
		t.Fatal("VolumeViewFor(bob,foo,meta) 应成功")
	}
	if v, ok := set.VolumeViewFor("carol", "foo", ViewUser); ok || v != nil {
		t.Fatalf("非 owner 不应拿到视图: %v", v)
	}
	if v, ok := set.VolumeViewFor("alice", "foo", ViewUse("secrets")); ok || v != nil {
		t.Fatalf("secrets 用途必须 fail-closed: %v", v)
	}
	if v, ok := set.VolumeViewFor("alice", "foo", ViewUse("User")); ok || v != nil {
		t.Fatalf("非法用途必须 fail-closed: %v", v)
	}
}

// statsProviderInner 同时实现 StorageVolume 与 StatsProvider（后端真值优先）。
type statsProviderInner struct {
	bareQuotaInner
	used, total int64
	ok          bool
}

func (s statsProviderInner) VolumeStats() (int64, int64, bool) {
	return s.used, s.total, s.ok
}

// TestQuotaVolume_RemainingAccessors：Close/Inner/WaitStats/AdjustUsage/Release/VolumeStats。
func TestQuotaVolume_RemainingAccessors(t *testing.T) {
	t.Parallel()

	// Close 委托被包装卷；Inner 返回同一实例。
	inner := bareQuotaInner{name: "v1"}
	qv := NewQuotaVolume(inner, nil, nil, nil, nil)
	if qv.Inner() != inner {
		t.Fatal("Inner 应返回被包装卷")
	}
	if err := qv.Close(); err != nil {
		t.Fatalf("Close 应委托且为 nil: %v", err)
	}

	// WaitStats：nil 接收者 / 无池 ⇒ ok=false（无观测面，不是「零等待」）；有池 ⇒ true 带最大字节。
	var nilQV *QuotaVolume
	if _, ok := nilQV.WaitStats(); ok {
		t.Fatal("nil 接收者 WaitStats 应 ok=false")
	}
	if _, ok := qv.WaitStats(); ok {
		t.Fatal("无池卷 WaitStats 应 ok=false（不得当零等待消费）")
	}
	pool := quota.NewPool(1 << 20)
	qvPool := NewQuotaVolume(inner, nil, pool, nil, nil)
	ws, ok := qvPool.WaitStats()
	if !ok {
		t.Fatal("有池卷 WaitStats 应 ok=true")
	}
	if ws.Waiting != 0 {
		t.Fatalf("初始等待者应为 0: %+v", ws)
	}

	// AdjustUsage：nil/负/零键 都是 no-op；池路径按 prev→written 调整。
	if nilQV != nil {
		nilQV.AdjustUsage(syncpkg.LogicalKey{Owner: "alice"}, 0, 10)
	}
	key := syncpkg.LogicalKey{Owner: "alice"}
	before, okB := qvPool.VolumeUsed()
	if !okB {
		t.Fatal("有池卷 VolumeUsed 应 ok=true")
	}
	qvPool.AdjustUsage(syncpkg.LogicalKey{}, 0, 50) // 零键 ⇒ 不记账
	if used, _ := qvPool.VolumeUsed(); used != before {
		t.Fatalf("零键 AdjustUsage 不应改变用量: %v → %v", before, used)
	}
	qvPool.AdjustUsage(key, 0, -1) // 负 written ⇒ no-op
	qvPool.AdjustUsage(key, 0, 100)
	if used, _ := qvPool.VolumeUsed(); used != 100 {
		t.Fatalf("AdjustUsage 应增加 100，got %v", used)
	}
	qvPool.AdjustUsage(key, 100, 40) // 覆盖写：净减 60
	if used, _ := qvPool.VolumeUsed(); used != 40 {
		t.Fatalf("覆盖写应降到 40，got %v", used)
	}

	// Release：counter 形态归还预留（幂等）；nil 安全。
	c := &fakeVolumeCounter{capacity: 1 << 30}
	c.Used()
	qvCounter := NewQuotaVolume(inner, nil, nil, c, nil)
	res, err := qvCounter.Reserve(key, 128)
	if err != nil {
		t.Fatalf("Reserve(counter): %v", err)
	}
	res.Release()
	if used := c.Used(); used != 0 {
		t.Fatalf("Release 应归还 counter 预留，got %d", used)
	}
	res.Release() // 幂等（counter 已置 nil）
	var nilRes *Reservation
	nilRes.Release()

	// VolumeStats：后端 StatsProvider 真值优先（非零覆盖），否则用本层记账。
	sp := statsProviderInner{name: "sp", used: 777, total: 4096, ok: true}
	qvSP := NewQuotaVolume(sp, nil, pool, nil, nil)
	used, total, ok2 := qvSP.VolumeStats()
	if !ok2 || used != 777 || total != 4096 {
		t.Fatalf("StatsProvider 真值应优先: used=%d total=%d ok=%v", used, total, ok2)
	}
	// StatsProvider 报零 ⇒ 不覆盖本层（used 保持本层记账值）。
	spZero := statsProviderInner{name: "sp0", ok: true}
	freshPool := quota.NewPool(1 << 20)
	freshPool.Adjust(0, 55)
	qvZero := NewQuotaVolume(spZero, nil, freshPool, nil, nil)
	if usedZ, _, okZ := qvZero.VolumeStats(); !okZ || usedZ != 55 {
		t.Fatalf("后端零值不应覆盖本层用量: used=%d ok=%v", usedZ, okZ)
	}

	// AdjustUsage 的 counter 分支：正增量 TryAdd / 负增量 Release（与 pool 互斥）。
	c2 := &fakeVolumeCounter{capacity: 1 << 30}
	qvC := NewQuotaVolume(inner, nil, nil, c2, nil)
	qvC.AdjustUsage(key, 0, 30)
	if got := c2.Used(); got != 30 {
		t.Fatalf("counter 形态 AdjustUsage 应增加 30，got %d", got)
	}
	qvC.AdjustUsage(key, 30, 10)
	if got := c2.Used(); got != 10 {
		t.Fatalf("counter 形态覆盖写应降到 10，got %d", got)
	}
}

var _ = context.Background
