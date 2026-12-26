// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// user_volume_restore_test.go 验证用户卷重启恢复（U4）：ScanRestore →（嵌套封装卷经装配层
// 翻译走 enclosure 底座；其余类型走 registry.NewBackend）→ 注册进卷集（单卷失败跳过 + 告警）。

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/uservolume"

	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/enclosure"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
	"github.com/cocomhub/sproxy/pkg/volume/secrets"
)

// registerUVRestoreWrapper 为测试类型注册**同名封装处理层**：使「该类型 + 嵌套 target」的用户
// 卷声明在恢复时被翻译出封装声明词汇（嵌套装配的先决条件；卷 Type 保持 wrapper 类型）。
func registerUVRestoreWrapper() {
	uvRestoreWrapperOnce.Do(func() {
		enclosure.RegisterWrapper(uvRestorePassthru{})
	})
}

var uvRestoreWrapperOnce sync.Once

// uvRestorePassthru 是「原样透传源视图」的封装处理层替身（只做区域映射，不改字节）。
type uvRestorePassthru struct{}

func (uvRestorePassthru) Name() string { return uvRestoreTestType }

func (uvRestorePassthru) Build(_ context.Context, _ volume.Volume, src syncpkg.FS, _ map[string]any) (registry.ExternalBackend, error) {
	return &fakeUVRestoreBackend{fs: src}, nil
}

// uvRestoreTestType 是 cmd 侧测试后端类型（唯一，避免与生产 baidupcs 冲突）。
const uvRestoreTestType = "user-vol-restore-test"

var uvRestoreBackendOnce sync.Once

// registerUVRestoreBackend 注册测试后端（sync.Once 防重复 panic）。
func registerUVRestoreBackend() {
	uvRestoreBackendOnce.Do(func() {
		registry.RegisterBackend(uvRestoreTestType, func(_ context.Context, v volume.Volume) (registry.ExternalBackend, error) {
			return &fakeUVRestoreBackend{}, nil
		})
	})
}

type fakeUVRestoreBackend struct{ fs syncpkg.FS }

func (f *fakeUVRestoreBackend) FS() syncpkg.FS { return f.fs }
func (f *fakeUVRestoreBackend) Close() error   { return nil }

// fakeUVRestoreFS 占位 FS 类型（不实例化；ExternalBackend.FS 返回 nil 已满足接口）。

// badUVType 是构造必败的后端类型（恢复单卷失败跳过验证）。
const badUVType = "user-vol-restore-bad"

var badUVBackendOnce sync.Once

func registerBadUVBackend() {
	badUVBackendOnce.Do(func() {
		registry.RegisterBackend(badUVType, func(_ context.Context, v volume.Volume) (registry.ExternalBackend, error) {
			return nil, context.DeadlineExceeded
		})
	})
}

// TestRestoreUserVolumes_PartialFail 单卷恢复失败跳过 + 其余恢复（不整体失败）。
func TestRestoreUserVolumes_PartialFail(t *testing.T) {
	t.Parallel()
	registerUVRestoreBackend()
	registerBadUVBackend()

	root := t.TempDir()
	store := uservolume.New(root)
	if err := store.Create("alice", uservolume.Volume{Name: "good-disk", Type: uvRestoreTestType}); err != nil {
		t.Fatalf("store.Create(good): %v", err)
	}
	if err := store.Create("alice", uservolume.Volume{Name: "bad-disk", Type: badUVType}); err != nil {
		t.Fatalf("store.Create(bad): %v", err)
	}

	set := registry.NewSet([]volume.Volume{}, nil, map[string]registry.ExternalBackend{}, nil, "")
	// registry.Set 内部为每个卷懒建 TenantCache，缓存着**租户子根**（独立 os.Root，无
	// finalizer）：不关时请求路径懒建的租户根会持有 <卷根>/<owner>/ 目录句柄，
	// Windows 上 t.TempDir() 的 RemoveAll 报 `being used by another process`。
	t.Cleanup(func() { _ = set.Close() })

	if err := restoreUserVolumes(set, store, discardLoggerMain()); err != nil {
		t.Fatalf("restoreUserVolumes: %v", err)
	}
	if set.External("good-disk") == nil {
		t.Fatal("good-disk 应恢复（坏卷失败不应阻塞）")
	}
	if set.External("bad-disk") != nil {
		t.Fatal("bad-disk 构造失败应跳过（不进 Set.external）")
	}
}

// TestRestoreUserVolumes 重启恢复：ScanRestore 的卷经 NewBackend 构造后 AddExternalVolume。
func TestRestoreUserVolumes(t *testing.T) {
	t.Parallel()
	registerUVRestoreBackend()

	root := t.TempDir()
	store := uservolume.New(root)
	if err := store.Create("alice", uservolume.Volume{Name: "disk-1", Type: uvRestoreTestType, Capacity: 100}); err != nil {
		t.Fatalf("store.Create: %v", err)
	}
	if err := store.Create("bob", uservolume.Volume{Name: "disk-2", Type: uvRestoreTestType, Capacity: 200}); err != nil {
		t.Fatalf("store.Create: %v", err)
	}

	set := registry.NewSet([]volume.Volume{}, nil, map[string]registry.ExternalBackend{}, nil, "")
	// registry.Set 内部为每个卷懒建 TenantCache，缓存着**租户子根**（独立 os.Root，无
	// finalizer）：不关时请求路径懒建的租户根会持有 <卷根>/<owner>/ 目录句柄，
	// Windows 上 t.TempDir() 的 RemoveAll 报 `being used by another process`。
	t.Cleanup(func() { _ = set.Close() })

	if err := restoreUserVolumes(set, store, discardLoggerMain()); err != nil {
		t.Fatalf("restoreUserVolumes: %v", err)
	}
	// 两卷都应恢复进 Set（External 可查）。
	if set.External("disk-1") == nil {
		t.Fatal("disk-1 应恢复到 Set.external")
	}
	if set.External("disk-2") == nil {
		t.Fatal("disk-2 应恢复到 Set.external")
	}
	// 卷元数据含 Type/Capacity（AddExternalVolume 的 Volume 完整）；Owner 由 store 闭包校验
	// （Set 不存 owner——SetUserVolumeOwner 查 store.Get(owner,name)）。
	if v, ok := set.ByName("disk-1"); !ok || v.Type != uvRestoreTestType || v.Capacity != 100 {
		t.Fatalf("disk-1 元数据 = %+v, want type=%s cap=100", v, uvRestoreTestType)
	}
}

// TestRestoreUserVolumes_NestedInheritsSourcePool（阶段 2 迁移）：封装卷（用户面
// `target: "<源卷>/<子目录>"`）重启恢复后，其容量池必须是**继承源卷池的子池**
// （`quota.NewPoolWithParent(源卷池, max_bytes)`）——取代过渡层的 `DelegatePool` 子 Scope。
// 语义等价物：提交进自身池即沿父链聚合到源卷池（整体不超源卷配额），且 `max_bytes`
// （= UserVolume.Capacity）作为自身上限生效。
//
// 变异：去掉 restore 路径的封装装配（或翻译）→ Pool(wrap)==nil → 红。
func TestRestoreUserVolumes_NestedInheritsSourcePool(t *testing.T) {
	t.Parallel()
	registerUVRestoreBackend()
	registerUVRestoreWrapper()

	root := t.TempDir()
	rt, oerr := storage.OpenRoot(root)
	if oerr != nil {
		t.Fatalf("OpenRoot: %v", oerr)
	}
	// os.Root 持目录 fd 且无 finalizer：不关会让 t.TempDir() 的 RemoveAll 在 Windows 上失败。
	t.Cleanup(func() { _ = rt.Close() })
	store := uservolume.New(t.TempDir())
	if err := store.Create("alice", uservolume.Volume{
		Name: "wrap", Type: uvRestoreTestType, Capacity: 50,
		Extra: map[string]any{"target": "base/xyz"},
	}); err != nil {
		t.Fatalf("store.Create(wrap): %v", err)
	}
	// 非嵌套用户卷（不受影响：按普通外部卷 + CapacityFS 计数器恢复）。
	if err := store.Create("alice", uservolume.Volume{Name: "plain", Type: uvRestoreTestType, Capacity: 30}); err != nil {
		t.Fatalf("store.Create(plain): %v", err)
	}

	basePool := quota.NewPool(1000)
	set := registry.NewSet(
		[]volume.Volume{{Name: "base", Type: volume.TypeLocal, RootDir: root}},
		map[string]*storage.Root{"base": rt},
		map[string]registry.ExternalBackend{},
		map[string]*quota.Pool{"base": basePool},
		"base",
	)
	t.Cleanup(func() { _ = set.Close() })
	if err := restoreUserVolumes(set, store, discardLoggerMain()); err != nil {
		t.Fatalf("restoreUserVolumes: %v", err)
	}
	// 继承池已建（MaxBytes = UserVolume.Capacity；父 = 源卷池）。
	p := set.Pool("wrap")
	if p == nil {
		t.Fatal("wrap 继承池未重建（Pool(wrap) = nil）——配额上限重启后失效")
	}
	if p.MaxBytes() != 50 {
		t.Fatalf("wrap 继承池 MaxBytes=%d want 50", p.MaxBytes())
	}
	if p.Parent() != basePool {
		t.Fatal("wrap 池应挂到源卷池之下（配额继承）")
	}
	// 父链聚合：子池入账自动传播到底层池。
	res, rerr := p.TryReserve(10)
	if rerr != nil {
		t.Fatalf("TryReserve: %v", rerr)
	}
	res.Commit(10)
	if p.Usage() != 10 {
		t.Fatalf("wrap 子池 Usage=%d want 10", p.Usage())
	}
	if basePool.Usage() != 10 {
		t.Fatalf("base 底层池 Usage=%d want 10（继承父链聚合）", basePool.Usage())
	}
	// 非嵌套卷不建继承池（回落 pools——本 set 无该卷池 → nil）。
	if set.Pool("plain") != nil {
		t.Fatalf("plain 不应有继承池（非嵌套 target 不继承）")
	}
	// 源卷封印生效（占用区间只读是封装卷的核心不变量）。
	if rt.SealAt("xyz/x") == nil {
		t.Fatalf("恢复封装卷后源卷 base 的 xyz 区间应被封印, rules=%+v", rt.Seals())
	}
}

// TestRestoreUserVolumes_ChainedPoolOrder（阶段 2 迁移）：链式嵌套恢复按依赖分轮——
// 底层卷名序在封装卷后（base "zzz" 名序在 wrapper "aaa" 之后，ScanRestore 按 (owner,name)
// 升序返回 aaa 先于 zzz）时，封装卷的装配不再因源卷未就绪而早失败。断言两层继承池均重建且
// 外层池挂在**内层池**之下（父链一路聚合到基底 base 卷池）。
func TestRestoreUserVolumes_ChainedPoolOrder(t *testing.T) {
	t.Parallel()
	registerUVRestoreBackend()
	registerUVRestoreWrapper()

	baseRoot := t.TempDir()
	rt, oerr := storage.OpenRoot(baseRoot)
	if oerr != nil {
		t.Fatalf("OpenRoot: %v", oerr)
	}
	// os.Root 持目录 fd 且无 finalizer：不关会让 t.TempDir() 的 RemoveAll 在 Windows 上失败。
	t.Cleanup(func() { _ = rt.Close() })
	store := uservolume.New(t.TempDir())
	// 名称序：aaa < zzz（ScanRestore 升序返回 aaa 先），zzz 是 aaa 的底层。
	if err := store.Create("alice", uservolume.Volume{
		Name: "aaa", Type: uvRestoreTestType, Capacity: 20,
		Extra: map[string]any{"target": "zzz/xyz"},
	}); err != nil {
		t.Fatalf("store.Create(aaa): %v", err)
	}
	if err := store.Create("alice", uservolume.Volume{
		Name: "zzz", Type: uvRestoreTestType, Capacity: 30,
		Extra: map[string]any{"target": "base/x1"},
	}); err != nil {
		t.Fatalf("store.Create(zzz): %v", err)
	}

	basePool := quota.NewPool(1000)
	set := registry.NewSet(
		[]volume.Volume{{Name: "base", Type: volume.TypeLocal, RootDir: baseRoot}},
		map[string]*storage.Root{"base": rt},
		map[string]registry.ExternalBackend{},
		map[string]*quota.Pool{"base": basePool},
		"base",
	)
	t.Cleanup(func() { _ = set.Close() })
	if err := restoreUserVolumes(set, store, discardLoggerMain()); err != nil {
		t.Fatalf("restoreUserVolumes: %v", err)
	}
	// zzz 继承池已重建（源 base）。
	pz := set.Pool("zzz")
	if pz == nil || pz.MaxBytes() != 30 {
		t.Fatalf("zzz 继承池未重建（base 名序在后不应影响源卷）: %+v", pz)
	}
	// aaa 继承池已重建（挂 zzz 池之下）——链式依赖未因排序早失败。
	pa := set.Pool("aaa")
	if pa == nil || pa.MaxBytes() != 20 {
		t.Fatalf("aaa 继承池未重建（依赖 zzz，先扫到的 aaa 应被分轮推迟）: %+v", pa)
	}
	// 继承挂在**有效源卷**（Enclosure.EffectiveTarget 沿链回溯到真正承载字节的基底卷）之下：
	// 链式嵌套的两个池都直挂 base 池（与装配期 inheritPools 同口径——避免同一字节在中间层
	// 重复计一次）。
	if pa.Parent() != basePool {
		t.Fatal("aaa 池应挂在有效源卷 base 池之下（EffectiveTarget 回溯）")
	}
	// 父链聚合：aaa 入账传导到底层 base 池。
	res, rerr := pa.TryReserve(7)
	if rerr != nil {
		t.Fatalf("TryReserve: %v", rerr)
	}
	res.Commit(7)
	if basePool.Usage() != 7 {
		t.Fatalf("父链聚合失败: base=%d want 7", basePool.Usage())
	}
	if pz.Usage() != 0 {
		t.Fatalf("zzz 自身无占用（aaa 的字节不经 zzz 池记账）: %d", pz.Usage())
	}
}

// TestWarnOpenACLUserVolumes 钉住「存量卷 ACL 未收紧」的启动可观测性（2026-10-15 代码审核 A 轮）：
// S1 的 owner-only 注入只覆盖新建/恢复路径，**旧 store 文件零值 ACL = 默认开放**（任意 owner
// 可枚举/写）⇒ 必须启动时汇总告警（此前完全静默）。判据与 volume.Authorize 同源。
func TestWarnOpenACLUserVolumes(t *testing.T) {
	t.Parallel()
	ownerOnly := uservolume.Volume{Name: "v1", Owner: "alice",
		ACL: volume.ACL{Mode: volume.ModeAllow, Owners: map[string]struct{}{"alice": {}}}}
	legacyZero := uservolume.Volume{Name: "v2", Owner: "bob"}                                           // 旧文件：零值 ACL
	legacyDeny := uservolume.Volume{Name: "v3", Owner: "carol", ACL: volume.ACL{Mode: volume.ModeDeny}} // 默认开放
	allowEmpty := uservolume.Volume{Name: "v4", Owner: "dave", ACL: volume.ACL{Mode: volume.ModeAllow}} // 白名单空

	// 全 owner-only ⇒ 不告警。
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	warnOpenACLUserVolumes([]uservolume.Volume{ownerOnly}, log)
	if buf.Len() != 0 {
		t.Fatalf("owner-only 卷不应告警，got: %s", buf.String())
	}

	// 含未收紧卷 ⇒ 单条聚合告警，含数量与卷名样本。
	buf.Reset()
	warnOpenACLUserVolumes([]uservolume.Volume{ownerOnly, legacyZero, legacyDeny, allowEmpty}, log)
	got := buf.String()
	if !strings.Contains(got, "ACL 未收紧") {
		t.Fatalf("应告警 ACL 未收紧，got: %s", got)
	}
	for _, want := range []string{"count=3", "bob/v2", "carol/v3", "dave/v4"} {
		if !strings.Contains(got, want) {
			t.Errorf("告警应含 %q，got: %s", want, got)
		}
	}
	if strings.Contains(got, "alice/v1") {
		t.Errorf("owner-only 卷不应出现在告警样本里，got: %s", got)
	}

	// 空列表 / nil logger：安全 no-op。
	warnOpenACLUserVolumes(nil, log)
	warnOpenACLUserVolumes([]uservolume.Volume{legacyZero}, nil)
}

// TestRestoreUserVolumes_SkipsConfigDefinedVolume 配置已定义的同名卷 ⇒ 跳过持久化记录的恢复。
//
// 真实数据（WSL 部署实例，2026-12-01..04）：每次重启都出现
//
//	`用户卷恢复跳过（注册失败） … error="外部卷 \"<name>\" 已存在（卷名必须唯一）"`
//
// 共 57 次。根因：该卷既在 config.yaml 定义（启动时已注册），又在 user_volumes 状态里留了
// 一条记录 ⇒ 恢复流程重复注册必然失败。这是**幂等缺陷**：以配置为准静默跳过，不报失败。
//
// 夹具必须复刻**生产形态**：配置卷登记在卷描述表（`volumes`）里，**不在** `external` 句柄
// 映射中（生产经 `RegisterStorageVolume`）。若夹具用 `AddExternalVolume`（两张表都填），
// 就会掩盖「判据看错表」的缺陷——实测部署后正是这样漏掉了一条 WARN。
func TestRestoreUserVolumes_SkipsConfigDefinedVolume(t *testing.T) {
	t.Parallel()
	registerUVRestoreBackend()

	set := registry.NewSet([]volume.Volume{{Name: "cfgvol", Type: uvRestoreTestType}}, nil,
		map[string]registry.ExternalBackend{}, nil, "")
	t.Cleanup(func() { _ = set.Close() })
	if _, ok := set.ByName("cfgvol"); !ok {
		t.Fatal("夹具失效：卷描述表应有 cfgvol")
	}
	if set.External("cfgvol") != nil {
		t.Fatal("夹具失效：配置卷不应出现在 external 映射（否则测不出判据用错表）")
	}
	store := uservolume.New(t.TempDir())
	if err := store.Create("alice", uservolume.Volume{Name: "cfgvol", Type: uvRestoreTestType}); err != nil {
		t.Fatalf("store.Create: %v", err)
	}

	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	if err := restoreUserVolumes(set, store, log); err != nil {
		t.Fatalf("restoreUserVolumes 不得整体失败：%v", err)
	}
	if strings.Contains(buf.String(), "注册失败") {
		t.Fatalf("不得再报「注册失败」（真实日志里 57 次）：%s", buf.String())
	}
	if !strings.Contains(buf.String(), "已在配置中定义") {
		t.Fatalf("必须给出「以配置为准」的可解释日志：%s", buf.String())
	}
	if _, ok := set.ByName("cfgvol"); !ok {
		t.Fatal("配置卷必须仍在卷集中（跳过恢复不得移除它）")
	}
}

// TestRestoreUserVolumes_ReportsFailureToObserver 是**接线守卫**：装配失败必须把原因交给观察者。
//
// 生产实测（2026-12-05）：用户卷 `vault` 因 `enclosure: 同一源路径被多个封装卷声明:
// baidu 与 vault 同时声明 "mydisk:s"` 装配失败，只打一条启动 WARN；而 `GET /api/volumes/user`
// 仍列出该卷 ⇒ 运维看到「卷存在」却读不到数据。观察者把原因同步到 API 后才可见。
func TestRestoreUserVolumes_ReportsFailureToObserver(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	store := uservolume.New(root)
	const owner = "ak-test-owner"
	// 未注册的 type ⇒ 装配必失败（生产等价于「封装卷装配失败」）。
	for _, name := range []string{"broken-a", "broken-b"} {
		if err := store.Create(owner, uservolume.Volume{Name: name, Type: "no-such-backend", Owner: owner}); err != nil {
			t.Fatalf("Create: %v", err)
		}
	}
	set := registry.NewSet(nil, nil, nil, nil, "")
	t.Cleanup(func() { _ = set.Close() })

	var failed []string
	var failedMu sync.Mutex
	var emptyReason bool
	err := restoreUserVolumes(set, store, discardLoggerMain(), restoreObserver{
		failed: func(owner, name, reason string) {
			failedMu.Lock()
			if reason == "" {
				emptyReason = true
			}
			failed = append(failed, name)
			failedMu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("restoreUserVolumes: %v", err)
	}
	failedMu.Lock()
	defer failedMu.Unlock()
	if emptyReason {
		t.Fatal("观察者失败原因不得为空")
	}
	if len(failed) != 2 {
		t.Fatalf("观察者应收到 2 条失败，实际 %v", failed)
	}
}

// uvOwnerCtxType 是“记录 ctx owner”的测试封装类型：用于锁定恢复路径必须把卷记录里的
// owner 注入 ctx（`secrets.WithOwner`），否则 `secrets://default-secrets/<名>` 这类
// per-owner 密钥引用在重启后必然装配失败。
const uvOwnerCtxType = "user-vol-restore-ownerctx"

var (
	uvOwnerCtxOnce sync.Once
	uvOwnerCtxMu   sync.Mutex
	uvOwnerCtxGot  string
)

type uvOwnerCtxWrapper struct{}

func (uvOwnerCtxWrapper) Name() string { return uvOwnerCtxType }

func (uvOwnerCtxWrapper) Build(ctx context.Context, _ volume.Volume, src syncpkg.FS, _ map[string]any) (registry.ExternalBackend, error) {
	uvOwnerCtxMu.Lock()
	uvOwnerCtxGot = secrets.OwnerFromContext(ctx)
	uvOwnerCtxMu.Unlock()
	return &fakeUVRestoreBackend{fs: src}, nil
}

// TestRestoreUserVolumes_InjectsOwnerContext 锁定恢复路径的 owner 贯穿（2026-12-14 真机缺陷）：
// 经 API 创建的 secretdata 用户卷可写 `secret_url: secrets://default-secrets/<名>`（per-owner
// 默认桶），创建路径注入 owner 所以当场可用；但重启恢复用裸 context.Background() ⇒
// 解析失败 ⇒ 卷 state=disabled（重启前可用、重启后永远不可用）。
func TestRestoreUserVolumes_InjectsOwnerContext(t *testing.T) {
	t.Parallel()
	uvOwnerCtxOnce.Do(func() { enclosure.RegisterWrapper(uvOwnerCtxWrapper{}) })

	root := t.TempDir()
	rt, err := storage.OpenRoot(root)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = rt.Close() })
	store := uservolume.New(t.TempDir())
	const owner = "alice"
	if err := store.Create(owner, uservolume.Volume{
		Name: "wrapctx", Type: uvOwnerCtxType, Owner: owner,
		Extra: map[string]any{"target": "base/ctxdir"},
	}); err != nil {
		t.Fatalf("store.Create: %v", err)
	}
	set := registry.NewSet(
		[]volume.Volume{{Name: "base", Type: volume.TypeLocal, RootDir: root}},
		map[string]*storage.Root{"base": rt},
		nil, nil, "base",
	)
	t.Cleanup(func() { _ = set.Close() })
	if err := restoreUserVolumes(set, store, discardLoggerMain()); err != nil {
		t.Fatalf("restoreUserVolumes: %v", err)
	}
	uvOwnerCtxMu.Lock()
	got := uvOwnerCtxGot
	uvOwnerCtxMu.Unlock()
	if got != owner {
		t.Fatalf("恢复路径 ctx owner = %q, want %q（per-owner secrets 解析会失败）", got, owner)
	}
	if _, ok := set.ByName("wrapctx"); !ok {
		t.Fatal("封装用户卷应恢复成功")
	}
}

// TestRestoreUserVolumes_SameNameAcrossOwners：不同 owner 同名用户卷重启后各自恢复（用户维度
// 卷命名空间），不因重名跳过，且 owner-scoped 查询分别命中。
func TestRestoreUserVolumes_SameNameAcrossOwners(t *testing.T) {
	t.Parallel()
	registerUVRestoreBackend()
	root := t.TempDir()
	store := uservolume.New(root)
	for _, owner := range []string{"alice", "bob"} {
		if err := store.Create(owner, uservolume.Volume{Name: "shared", Type: uvRestoreTestType}); err != nil {
			t.Fatalf("store.Create(%s/shared): %v", owner, err)
		}
	}
	set := registry.NewSet([]volume.Volume{}, nil, map[string]registry.ExternalBackend{}, nil, "")
	t.Cleanup(func() { _ = set.Close() })
	if err := restoreUserVolumes(set, store, discardLoggerMain()); err != nil {
		t.Fatalf("restoreUserVolumes: %v", err)
	}
	for _, owner := range []string{"alice", "bob"} {
		v, ok := set.ByNameFor(owner, "shared")
		if !ok || v.Owner != owner {
			t.Fatalf("恢复后 ByNameFor(%s,shared) = %+v ok=%v", owner, v, ok)
		}
		if set.ExternalFor(owner, "shared") == nil {
			t.Fatalf("恢复后 %s/shared 外部后端缺失", owner)
		}
	}
	if _, ok := set.ByNameFor("", "shared"); ok {
		t.Fatal("全局命名空间不应命中用户卷")
	}
}

// TestRestoreUserVolumes_SameNameEnclosuresUseOwnDeclaration：不同 owner 的同名封装用户卷
// 重启后各自按 owner 作用域解析声明并挂到自己的源路径，不得因同名把两份后端都指向同一路径。
func TestRestoreUserVolumes_SameNameEnclosuresUseOwnDeclaration(t *testing.T) {
	t.Parallel()
	registerUVRestoreWrapper()
	dir := t.TempDir()
	root, err := storage.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	set := registry.NewSet(
		[]volume.Volume{{Name: "main", Type: volume.TypeLocal, RootDir: dir}},
		map[string]*storage.Root{"main": root},
		nil, nil, "main",
	)
	t.Cleanup(func() { _ = set.Close() })

	store := uservolume.New(t.TempDir())
	for _, uv := range []struct {
		owner, path string
	}{
		{"alice", "main/alice-enc1"},
		{"bob", "main/bob-enc1"},
	} {
		if cerr := store.Create(uv.owner, uservolume.Volume{
			Name: "enc1", Type: uvRestoreTestType,
			Extra: map[string]any{"target": uv.path},
		}); cerr != nil {
			t.Fatalf("store.Create(%s/enc1): %v", uv.owner, cerr)
		}
	}
	if rerr := restoreUserVolumes(set, store, discardLoggerMain()); rerr != nil {
		t.Fatalf("restoreUserVolumes: %v", rerr)
	}
	beAlice := set.ExternalFor("alice", "enc1")
	beBob := set.ExternalFor("bob", "enc1")
	if beAlice == nil || beBob == nil {
		t.Fatalf("同名封装卷应各自恢复：alice=%v bob=%v", beAlice, beBob)
	}
	if err := beAlice.FS().WriteFile(context.Background(), storage.LogicalKey{Owner: "alice", Rel: "a.txt"}, "a.txt", strings.NewReader("alice"), 5, 0); err != nil {
		t.Fatalf("write alice backend: %v", err)
	}
	if err := beBob.FS().WriteFile(context.Background(), storage.LogicalKey{Owner: "bob", Rel: "b.txt"}, "b.txt", strings.NewReader("bob"), 3, 0); err != nil {
		t.Fatalf("write bob backend: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "alice-enc1", "a.txt")); err != nil {
		t.Fatalf("alice 文件应落在 alice-enc1: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "bob-enc1", "b.txt")); err != nil {
		t.Fatalf("bob 文件应落在 bob-enc1: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "alice-enc1", "b.txt")); !os.IsNotExist(err) {
		t.Fatalf("bob 写入不得落到 alice 路径, stat err=%v", err)
	}
}

// restoreUserVolumes 是测试用同步恢复助手：生产启动走 restoreUserVolumesAsync（后台非阻塞），
// 既有用例需要同步等待恢复结果；复用同一恢复核心（restoreUserVolumeList）保证语义一致。
func restoreUserVolumes(set *registry.Set, store *uservolume.Store, log *slog.Logger, obs ...restoreObserver) error {
	if set == nil || store == nil {
		return nil
	}
	uvs, err := store.ScanRestore()
	if err != nil {
		return err
	}
	warnOpenACLUserVolumes(uvs, log)
	onFailed, onOK, _ := bindRestoreObserver(obs)
	run := &restoreRun{set: set, store: store, log: log, markFailed: onFailed, markOK: onOK}
	run.list(context.Background(), uvs)
	return nil
}
