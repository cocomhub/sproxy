// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// dirs_test.go 是目录族（Mkdir/Rmdir）的**域级测试**：用真实下层能力
// （pkg/storage 的租户根、pkg/checksum 台账、pkg/quota 池）+ 注入的最小装配件
// （假 actor / 租户解析 / 配额 Scope 解析）直接构造 files.Service。
//
// 与 pkg/server 的 dirs_owner_test.go 的分工：那边经**生产装配**（Handlers 薄适配 →
// pkg/files）跑跨族集成（mkdir/rmdir/list 三面互验）；这边覆盖域本身的边界与副作用
// （配额释放、checksum 清理、多卷逐卷删除），不依赖 pkg/server——领域包反向依赖装配层
// 会让门禁规则③判红，故此处的装配件是手写替身，而非 pkg/server 的实现。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/checksum"
	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// testLogger 返回丢弃输出的 slog.Logger（域级测试不校验日志内容时使用）。
func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))
}

// dirsEnv 是目录族域级测试环境：真实存储根 + 真实配额池/checksum 台账 + 替身装配件。
type dirsEnv struct {
	// loggerFn 是可选的日志器访问器覆盖（默认 nil → 返回 e.logger）；供
	// TestService_LoggerIsLiveAccessor 验证「形状 1：取用函数」语义。
	loggerFn func() *slog.Logger
	// resolveDownloadPath 是可选的下载路径解析覆盖（默认 nil → 恒解析为不可用路径）；
	// 只读面（download/stat）的域级用例用它注入真实 (租户, rel)，避免依赖装配层的
	// resolveDownloadPath。设置后需调用 rebuild() 生效。
	resolveDownloadPath func(*http.Request) (DownloadPath, error)

	// 以下为写面族（upload/rename/delete）的可选钩子：nil 时 deps() 用既有桩（既有族的
	// 行为不变）。写面族用例在 newDirsEnv 后按需赋值并调用 rebuild() 生效。
	locateOwnerFile func(owner, rel string) (FileLocation, bool)
	routeUpload     func(ctx context.Context, owner, rel, explicitVol string, size int64, forceHomeVol string) (UploadRoute, error)
	// routeTarget 可选：显式卷目标路由（不查重，与生产 RouteTarget 同义）；nil 回落 routeUpload。
	routeTarget     func(ctx context.Context, owner, rel, volName string, size int64) (UploadRoute, error)
	acquireFileLock func(owner, rel string) (func(), bool)
	// versioningEnabled / versioningMaxVersions / versioningRetention 供覆盖写版本化分支
	// （默认 false / 0 / 0，与迁移前装配层同缺省；Retention 0 = 不启用保留期清理）。
	versioningEnabled     bool
	eventSink             EventListener
	versioningMaxVersions int
	versioningRetention   time.Duration
	// dedupEnabled 为 true 时注入内容寻址去重能力（DedupStoreFor 懒建 per-owner 台账）。
	dedupEnabled bool
	// phys 是可选的卷物理足迹能力（默认 nil = 无该能力，回落公式）——供「释放与结算同源」
	// 类用例注入与公式不同的足迹（模拟 secretdata 的 parity + meta pad）。
	phys VolumePhysFootprinter
	// contentIndex 为 true 时启用内容索引（WithContentIndex）——默认 false 零回归。
	contentIndex        bool
	disableRemoteSearch bool
	// contentLocator 非 nil 时注入按内容反查能力（LocateByChecksumHTTP 用例）。
	contentLocator VolumeContentLocator

	// metrics 非 nil 时注入为领域计量能力（断言 RecordUpload/RecordDelete 调用）。
	metrics *fakeMetrics
	// audits 累积本环境收到的审计行（testRuntime.Record 追加）——批量族与审计归一化
	// 契约测试据此断言「留痕」与 Detail 文案。
	audits []auditRow

	root     string // 默认卷根（<root>/<owner>/user/...）
	logger   *slog.Logger
	pool     *quota.Pool
	tenants  map[string]*storage.Tenant
	checksum map[string]*checksum.ChecksumStore
	// dedupStores 是 per-owner 去重台账缓存（enableDedup 后懒建，meta/dedup.json）。
	dedupStores map[string]*DedupStore
	buckets     map[string]*quota.Scope // key = owner + "/" + 功能桶名
	volSet      *registry.Set           // nil = 单卷（旧装配语义）
	volDirs     map[string]string       // 卷名 → 卷根绝对路径（断言磁盘副作用用）
	pools       map[string]*quota.Pool
	// volRoots 是 enableVolumes 为本地卷建好的根句柄（enableExternalVolume 重建卷集时
	// 复用，registry.NewSet 需要完整 roots 表）。与 volSet.roots 同源。
	volRoots map[string]*storage.Root
	// externalVols 是卷名 → 外部卷条目 fake：viewListSet 优先返回它（模拟外部卷列举）。
	externalVols map[string]*fakeExternalVolume
	// bucketLimits 是 bucket_limits 配置（键如 "user/sub"，值是子目录 Scope 上限）；
	// 非空时 quotaScopeFor 会按它 EnsureScope 子目录，供 rename 跨子目录配额转移用例使用。
	bucketLimits map[string]int64
	// metaPolicy 非 nil 时用它替代 testMetaPolicy（测试可注入**计数型**策略观测台账/自愈触达）。
	metaPolicy FileMetaPolicy
	// fileMeta 为 true 时注入可信卷 meta 能力（WithFileMeta testMetaPolicy）——软删
	// 随迁 meta/恢复/清理联动用例需要它；默认 false 零回归（不落 .meta）。
	fileMeta bool
	// viewList 非 nil 时把卷集适配为 files.VolumeViewLister（模拟装配层 ListDirView；
	// nil = 不提供该能力 ⇒ 领域侧走索引路径）。
	viewList VolumeViewLister
	// externalOps 是外部卷对象操作接缝替身（非 nil 时注入 Service；MoveFile/外部卷用例用）。
	externalOps ExternalVolumeOps
	// volumeClassifier 是卷类型分类能力替身（非 nil 时经 WithVolumeTypeClassifier 注入；
	// nil = 未注入 → 领域侧回落内置基线名单，见 volumeCategoryFor）。
	volumeClassifier VolumeTypeClassifier
	// uploading 是替身锁池（TryMark/Acquire 共用，rebuild 时重置——与旧 deps() 每次新建
	// &sync.Map{} 同语义）。
	uploading sync.Map
	svc       *Service
}

// newDirsEnv 构造单卷（VolSet == nil）域级测试环境。
func newDirsEnv(t *testing.T) *dirsEnv {
	t.Helper()
	root := t.TempDir()
	e := &dirsEnv{
		root:         root,
		logger:       testLogger(),
		pool:         quota.NewPool(0),
		tenants:      map[string]*storage.Tenant{},
		checksum:     map[string]*checksum.ChecksumStore{},
		buckets:      map[string]*quota.Scope{},
		externalVols: map[string]*fakeExternalVolume{},
		volRoots:     map[string]*storage.Root{},
	}
	e.rebuild()
	t.Cleanup(func() {
		// checksum 台账带 **debounce 落盘协程**（savemerger）：不 Close 会在测试结束后仍写一次，
		// 与 t.TempDir() 的 RemoveAll 撞车 —— Windows 实测
		// `TempDir RemoveAll cleanup: ... The directory is not empty.`
		// 顺序也有讲究：先停协程，再关 root 句柄。
		for _, cs := range e.checksum {
			if cs != nil {
				_ = cs.Close()
			}
		}
		// checksum 台账带 **debounce 落盘协程**（savemerger）：不 Close 会在测试结束后仍写一次，
		// 与 t.TempDir() 的 RemoveAll 撞车 —— Windows 实测
		// `TempDir RemoveAll cleanup: ... The directory is not empty.`
		// LIFO 顺序：先停协程，再关 root 句柄。
		for _, cs := range e.checksum {
			if cs != nil {
				_ = cs.Close()
			}
		}
		for _, tnt := range e.tenants {
			if tnt != nil && tnt.Root() != nil {
				_ = tnt.Root().Close()
			}
		}
		for _, r := range e.volRoots {
			if r != nil {
				_ = r.Close()
			}
		}
		if e.volSet != nil {
			_ = e.volSet.Close()
		}
	})
	return e
}

// rebuild 按当前环境状态重建 Service（重建即可切换 VolSet 等装配件）。
//
// **替身与生产装配的等价范围（如实声明）**：本替身复刻生产的五件事——① 默认卷租户懒建
// （含 meta 桶预建，由 TestDirsEnv_TenantForParityWithProduction 钉住）；② 卷集合租户懒建
// 与默认卷委托；③ per-owner checksum 台账懒建并缓存；④ 配额 Scope 的**功能桶白名单闸门**
// （首段非 user/cloud/archive/chunk/version/meta → nil，由
// TestService_QuotaScopeFor_NonBucketSegmentIgnored 钉住）；⑤ **bucket_limits 子目录分层
// Scope**（写面 rename 的跨子目录配额转移用例需要它）：quotaScopeFor 沿功能桶的 children
// 段树 Resolve 最长前缀，bucketLimits 非空时按配置 EnsureScope 子目录（与生产
// ensureTenantQuotaLocked 的装配同构）。
//
// **不复刻的（有意，逐条列明以免误导后续族）**：
//   - 租户/台账的**锁**（生产 tenantMu / ChecksumStore 互斥）——测试单线程；
//   - 生产 `tenantFor` 的 `globalRoot == nil`（未装配存储根）fail-closed 分支及一路
//     `h.logger.Warn("非法租户名/路径越界/创建租户根目录失败…")` 告警——替身恒有 `e.root`，
//     永不进入该分支；本族用例不依赖它（该分支由 pkg/server 侧覆盖）。
//
// newService 按当前装配状态构造 Service（rebuild 与需要自定义日志器的用例共用）。
//
// 用 **Option 构造**（与生产装配同路径）：testRuntime 实现领域声明的全部能力接口，nil 语义
// （未装配卷集合/容量）由它在接口方法内判 nil 表达。分块族在本环境恒未装配（UploadStoreFor
// 返回 nil）——目录/只读/写面用例不触达分块路径。
func (e *dirsEnv) newService() *Service {
	loggerFn := e.loggerFn
	if loggerFn == nil {
		loggerFn = func() *slog.Logger { return e.logger }
	}
	rt := testRuntime{e: e}
	opts := []Option{
		WithLogger(loggerFn),
		WithActor(rt),
		WithVolumes(rt),
		WithQuota(rt),
		WithChecksumLedger(rt),
		WithDownloadPaths(rt),
		WithFileLocks(rt),
		WithChunkedUploads(rt),
		WithVersioning(rt),
		WithDedup(rt),
		WithEventSink(e.eventSink),
		WithAudit(rt),
		WithContentIndex(e.contentIndex),
		WithDisableRemoteSearch(func() bool { return e.disableRemoteSearch }),
	}
	if e.metaPolicy != nil {
		opts = append(opts, WithFileMeta(e.metaPolicy))
	} else if e.fileMeta {
		opts = append(opts, WithFileMeta(testMetaPolicy{}))
	}
	if e.phys != nil {
		opts = append(opts, WithPhysFootprinter(e.phys))
	}
	if e.externalOps != nil {
		opts = append(opts, WithExternalOps(e.externalOps))
	}
	if e.volumeClassifier != nil {
		opts = append(opts, WithVolumeTypeClassifier(e.volumeClassifier))
	}
	if e.metrics != nil {
		opts = append(opts, WithMetrics(e.metrics))
	}
	if e.contentLocator != nil {
		opts = append(opts, WithVolumeContentLocator(e.contentLocator))
	}
	svc, err := New(rt, opts...)
	if err != nil {
		panic("测试装配 files.New 失败: " + err.Error())
	}
	// 测试基建对齐生产装配（设计 2026-10-30 Phase 2）：Root 变异事件是**唯一**索引入口。
	// 生产形态 = 观察者装在**卷根**，租户经 `OpenTenant` 子根继承（Rel 自动带 `<owner>/`
	// 前缀、`m.Root` 恒为卷根）。此处同构：只装卷根，懒建租户自动继承。
	if root := e.defaultRoot(); root != nil {
		root.SetMutationObserver("main", svc.ApplyRootMutation)
	}
	return svc
}

// rebuild 按当前装配状态重建 Service（enableVolumes 与多卷用例调用）。
// 锁池随重建重置。
func (e *dirsEnv) rebuild() {
	e.uploading = sync.Map{}
	e.svc = e.newService()
}

// testRuntime 把 dirsEnv 的替身装配适配为 pkg/files 的能力接口（Option 构造）。
// 一个类型实现全部接口：方法集不相交（ChecksumStoreFor / UploadStoreFor 已按消费方命名）。
type testRuntime struct{ e *dirsEnv }

func (r testRuntime) TenantFor(owner string) *storage.Tenant { return r.e.tenantFor(owner) }

func (r testRuntime) Actor(req *http.Request) string { return req.Header.Get("X-Test-Actor") }

func (r testRuntime) Volumes() VolumeSet {
	if r.e.volSet == nil {
		return nil
	}
	if r.e.viewList != nil {
		return viewListAdapter{VolumeSet: r.e.volSet, lister: r.e.viewList}
	}
	return r.e.volSet
}

func (r testRuntime) Tenant(volName, owner string) *storage.Tenant {
	return r.e.volumeTenant(volName, owner)
}

func (r testRuntime) Locate(owner, rel string) (FileLocation, bool) {
	if r.e.locateOwnerFile == nil {
		return FileLocation{}, false
	}
	return r.e.locateOwnerFile(owner, rel)
}

func (r testRuntime) Route(ctx context.Context, owner, rel, explicitVol string, size int64, forceHomeVol string) (UploadRoute, error) {
	if r.e.routeUpload == nil {
		return UploadRoute{}, nil
	}
	return r.e.routeUpload(context.Background(), owner, rel, explicitVol, size, forceHomeVol)
}

// RouteTarget 显式卷（不查重）：优先测试注入的 routeTarget；否则回落 routeUpload 的显式卷形态。
func (r testRuntime) RouteTarget(ctx context.Context, owner, rel, volName string, size int64) (UploadRoute, error) {
	if r.e.routeTarget != nil {
		return r.e.routeTarget(ctx, owner, rel, volName, size)
	}
	return r.e.routeUpload(context.Background(), owner, rel, volName, size, "")
}

func (r testRuntime) ScopeFor(owner, rel string) *quota.Scope { return r.e.quotaScopeFor(owner, rel) }

func (r testRuntime) ChecksumStoreFor(owner string) checksum.ChecksumStoreIface {
	return r.e.checksumStoreFor(owner)
}

func (r testRuntime) UploadStoreFor(string) *UploadStore { return nil }

func (r testRuntime) Capacity() StorageManager { return nil }

func (r testRuntime) Enabled() bool { return r.e.versioningEnabled }

func (r testRuntime) MaxVersions() int { return r.e.versioningMaxVersions }

func (r testRuntime) Retention() time.Duration { return r.e.versioningRetention }

// Dedup 能力（内容寻址去重）：启用 + per-owner 台账懒建（meta/dedup.json）。
func (r testRuntime) DedupEnabled() bool { return r.e.dedupEnabled }

func (r testRuntime) DedupStoreFor(owner string) *DedupStore {
	if !r.e.dedupEnabled {
		return nil
	}
	return r.e.dedupStoreFor(owner)
}

func (r testRuntime) TryMark(owner, rel, value string) (func(), bool) {
	key := normalizeOwner(owner) + "\x00" + rel
	if _, loaded := r.e.uploading.LoadOrStore(key, value); loaded {
		return nil, false
	}
	return func() { r.e.uploading.Delete(key) }, true
}

func (r testRuntime) Acquire(owner, rel string) (func(), bool) {
	if r.e.acquireFileLock != nil {
		return r.e.acquireFileLock(owner, rel)
	}
	return r.TryMark(owner, rel, fileLockTxnMarker)
}

func (r testRuntime) Resolve(req *http.Request) (DownloadPath, error) {
	if r.e.resolveDownloadPath == nil {
		return DownloadPath{}, nil
	}
	return r.e.resolveDownloadPath(req)
}

// auditRow 是本环境捕获到的一条审计行（供契约测试断言审计痕迹与 Detail 文案）。
type auditRow struct {
	action string
	object string
	result string
	detail string
	volume string
}

func (r testRuntime) Record(ctx context.Context, action, object, result, detail string) {
	r.e.audits = append(r.e.audits, auditRow{action: action, object: object, result: result, detail: detail, volume: AuditVolumeFrom(ctx)})
}

// testMetaPolicy 是最小 FileMetaPolicy 替身：Enabled 恒 true；WriteMeta 写入 meta 桶
// 的 `meta/<rel>.meta` 占位文件（内容无关——软删随迁/恢复/清理联动只关心 sidecar
// 文件的落点与存在性，不校验 JSON 语义）。配额：按 meta 实际字节 ReleaseUsage 对称
// 释放由被测生命周期代码处理（软删/恢复/清 trash 各自联动）。
type testMetaPolicy struct{}

var _ FileMetaPolicy = testMetaPolicy{}

func (testMetaPolicy) Enabled() bool { return true }

func (testMetaPolicy) WriteMeta(ctx context.Context, owner string, root *storage.Root, rel string, _ map[string]any) error {
	mrel := meta.MetaPath(rel)
	if dir := filepath.ToSlash(filepath.Dir(mrel)); dir != "." {
		if err := root.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	f, ferr := root.OpenFile(mrel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if ferr != nil {
		return ferr
	}
	_, werr := f.Write([]byte("test-meta"))
	_ = f.Close()
	return werr
}

// VerifyDownload 测试替身：不包装（返回 nil = 直通，域测试不测下载校验）。
func (testMetaPolicy) VerifyDownload(ctx context.Context, root *storage.Root, rel string, r SeekReadCloser) (SeekReadCloser, error) {
	return nil, nil
}

// ReadMetaRaw 测试替身：读 meta 桶 sidecar 原始字节（缺失 => os.ErrNotExist）。
func (testMetaPolicy) ReadMetaRaw(ctx context.Context, root *storage.Root, mrel string) ([]byte, error) {
	rc, err := root.Open(mrel)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	return io.ReadAll(rc)
}

// UpdateMetaExtra 测试替身：本族用例不测补录，报不存在（零副作用）。
func (testMetaPolicy) UpdateMetaExtra(context.Context, string, *storage.Root, string, map[string]any) error {
	return os.ErrNotExist
}

// findAudit 返回首条匹配 action/object 的审计行（未命中 ok=false）。
func (e *dirsEnv) findAudit(action, object string) (auditRow, bool) {
	for _, row := range e.audits {
		if row.action == action && row.object == object {
			return row, true
		}
	}
	return auditRow{}, false
}

// enableDedup 装配内容寻址去重能力（dedupEnabled=true），并重建 Service。
func (e *dirsEnv) enableDedup() {
	e.dedupEnabled = true
	e.dedupStores = map[string]*DedupStore{}
	e.rebuild()
}

// enableVolumes 装配多卷（首卷为默认卷，物理根 = e.root），并重建 Service。
func (e *dirsEnv) enableVolumes(t *testing.T, names ...string) {
	t.Helper()
	// 重建卷集前关闭旧卷根句柄（Windows 上未关句柄会让 t.TempDir cleanup 报
	// "being used by another process"；`defaultRoot()` 懒建的句柄也在旧 map 里）。
	for _, old := range e.volRoots {
		if old != nil {
			_ = old.Close()
		}
	}
	vols := make([]volume.Volume, 0, len(names))
	roots := map[string]*storage.Root{}
	e.volDirs = map[string]string{}
	e.pools = map[string]*quota.Pool{}
	e.volRoots = map[string]*storage.Root{}
	for i, name := range names {
		dir := e.root
		if i > 0 {
			dir = t.TempDir()
		}
		rt, err := storage.OpenRoot(dir)
		if err != nil {
			t.Fatalf("OpenRoot(%s): %v", name, err)
		}
		// os.Root 持目录 fd 且无 finalizer：不关会让 t.TempDir() 的 RemoveAll 在 Windows 上失败。
		t.Cleanup(func() { _ = rt.Close() })
		roots[name] = rt
		e.volRoots[name] = rt
		e.volDirs[name] = dir
		e.pools[name] = quota.NewPool(0)
		vols = append(vols, volume.Volume{Name: name, RootDir: dir})
	}
	e.volSet = registry.NewSet(vols, roots, nil, e.pools, names[0])
	// registry.Set 内部为每个卷懒建 TenantCache，缓存着**租户子根**（独立 os.Root，无
	// finalizer）：不关时请求路径懒建的租户根会持有 <卷根>/<owner>/ 目录句柄，
	// Windows 上 t.TempDir() 的 RemoveAll 报 `being used by another process`。
	t.Cleanup(func() { _ = e.volSet.Close() })

	e.rebuild()
}

// tenantFor 复刻 pkg/server 默认卷租户语义：空 owner → anonymous、懒创建、非法名 fail-closed。
func (e *dirsEnv) tenantFor(owner string) *storage.Tenant {
	owner = normalizeOwner(owner)
	if tnt, ok := e.tenants[owner]; ok {
		return tnt
	}
	if !storage.ValidSegmentName(owner) {
		return nil
	}
	parent := e.defaultRoot()
	if parent == nil {
		return nil
	}
	// 与生产一致：租户子根经 `OpenTenant` 创建 —— 继承卷根观察者（事件 Rel 自动加
	// `<owner>/` 前缀、`m.Root` 恒为卷根）并预建 meta 桶。
	tnt, err := storage.OpenTenant(parent, owner, storage.WithMetaBucket())
	if err != nil {
		return nil
	}
	e.tenants[owner] = tnt
	return tnt
}

// defaultRoot 返回默认卷的**卷根**句柄（懒建并缓存；单卷 env 以 e.root 为卷根）。
func (e *dirsEnv) defaultRoot() *storage.Root {
	if e.volRoots == nil {
		e.volRoots = map[string]*storage.Root{}
	}
	if r, ok := e.volRoots["main"]; ok && r != nil {
		return r
	}
	if e.volSet != nil {
		if r := e.volSet.Root(e.volSet.Default().Name); r != nil {
			e.volRoots["main"] = r
			return r
		}
	}
	r, err := storage.OpenRoot(e.root)
	if err != nil {
		return nil
	}
	// 关闭由 dirsEnv 的 t.Cleanup（遍历 e.volRoots）统一负责，此处不重复登记。
	e.volRoots["main"] = r
	return r
}

// volumeTenant 复刻 pkg/server 语义：默认卷委托 tenantFor，其余卷走卷集合懒建。
func (e *dirsEnv) volumeTenant(volName, owner string) *storage.Tenant {
	owner = normalizeOwner(owner)
	if e.volSet == nil || volName == "" || volName == e.volSet.Default().Name {
		return e.tenantFor(owner)
	}
	return e.volSet.Tenant(volName, owner, e.logger)
}

// checksumStoreFor 复刻 pkg/server 语义：台账落在租户 meta 桶，按 owner 懒建并缓存。
func (e *dirsEnv) checksumStoreFor(owner string) checksum.ChecksumStoreIface {
	owner = normalizeOwner(owner)
	if cs, ok := e.checksum[owner]; ok {
		return cs
	}
	tnt := e.tenantFor(owner)
	if tnt == nil {
		return nil
	}
	// 台账经租户**卷句柄**读写（与生产同口径：加密卷透明加解密 + 封印判定）。
	cs := checksum.NewChecksumStore(tnt.Root(), "meta/checksums.json", e.logger)
	e.checksum[owner] = cs
	return cs
}

// dedupStoreFor 复刻装配层语义：去重台账落在租户 meta 桶（dedup.json），按 owner 懒建并缓存。
func (e *dirsEnv) dedupStoreFor(owner string) *DedupStore {
	owner = normalizeOwner(owner)
	if ds, ok := e.dedupStores[owner]; ok {
		return ds
	}
	tnt := e.tenantFor(owner)
	if tnt == nil {
		return nil
	}
	metaAbs, ok := tnt.Root().Abs("meta")
	if !ok {
		return nil
	}
	if err := os.MkdirAll(metaAbs, 0o755); err != nil {
		return nil
	}
	ds := newDedupStore(filepath.Join(metaAbs, "dedup.json"), e.logger)
	e.dedupStores[owner] = ds
	return ds
}

// quotaBucketNames 复刻 pkg/server 的功能桶白名单（handlers.go 同名变量）：
// 只有这些首段才有配额子 Scope，其余首段一律 nil。
var quotaBucketNames = []string{"user", "cloud", "archive", "chunk", "version", "meta"}

// quotaBucketRoot 返回 owner 指定功能桶根的 Scope（懒建并缓存）。bucketLimits 非空时
// 按配置对子目录逐个 EnsureScope（复刻生产 ensureTenantQuotaLocked 的 bucket_limits 分层
// 装配：子 Scope 沿父链聚合到功能桶 → 租户 → 全局池）。
func (e *dirsEnv) quotaBucketRoot(owner, bucket string) *quota.Scope {
	if e.pool == nil {
		return nil
	}
	key := owner + "/" + bucket
	if sc, ok := e.buckets[key]; ok {
		return sc
	}
	root := e.pool.Scope("/tenant/"+owner, 0).Mount(bucket, 0)
	for path, limit := range e.bucketLimits {
		segs := strings.Split(filepath.ToSlash(path), "/")
		if len(segs) < 2 || segs[0] != bucket {
			continue
		}
		root.EnsureScope(segs[1:], limit)
	}
	e.buckets[key] = root
	return root
}

// quotaScopeFor 复刻 pkg/server 语义到功能桶粒度并沿 children 段树 Resolve 最长前缀：
// 空池 → nil；**首段不在功能桶白名单 → nil**；无子目录键时回落功能桶根。
func (e *dirsEnv) quotaScopeFor(owner, rel string) *quota.Scope {
	owner = normalizeOwner(owner)
	segs := strings.Split(filepath.ToSlash(rel), "/")
	if len(segs) == 0 || segs[0] == "" {
		return nil
	}
	if !slices.Contains(quotaBucketNames, segs[0]) {
		return nil // 非功能桶首段 → 无子 Scope
	}
	root := e.quotaBucketRoot(owner, segs[0])
	if root == nil {
		return nil
	}
	if len(segs) == 1 {
		return root // 功能桶根内的文件（user/a.txt）
	}
	return root.Resolve(segs[1:])
}

// post 以指定 actor 发起 POST 请求（actor 空 = 未认证 → anonymous）。

// download 直接调 svc.Download（transform 缓存域级测试用）。
func (e *dirsEnv) download(actor, target string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", target, nil)
	if actor != "" {
		req.Header.Set("X-Test-Actor", actor)
	}
	rr := httptest.NewRecorder()
	e.svc.Download(rr, req)
	return rr
}

func (e *dirsEnv) post(actor, target string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", target, nil)
	if actor != "" {
		req.Header.Set("X-Test-Actor", actor)
	}
	rr := httptest.NewRecorder()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /mkdir", e.svc.Mkdir)
	mux.HandleFunc("POST /rmdir", e.svc.Rmdir)
	mux.ServeHTTP(rr, req)
	return rr
}

// decodeResp 解析 UploadResponse 外壳。
func decodeResp(t *testing.T, rr *httptest.ResponseRecorder) UploadResponse {
	t.Helper()
	var out UploadResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("响应体不是合法 JSON（%v）: %s", err, rr.Body.String())
	}
	return out
}

// TestService_Mkdir_CreatesDirInUserBucket 验证 Mkdir 成功路径落盘位置与响应体：
// 目录建在 <root>/<owner>/user/<rel>，200 + {"success":true,"message":"目录已创建: cloud"}，
// 且 Content-Type 为 application/json（与 pkg/server 迁移前一致）。
func TestService_Mkdir_CreatesDirInUserBucket(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	env := newDirsEnv(t)

	rr := env.post("alice", "/mkdir?dirname=cloud")
	if rr.Code != http.StatusOK {
		t.Fatalf("mkdir 应 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if ct := rr.Header().Get(headerContentType); ct != "application/json" {
		t.Fatalf("Content-Type=%q want application/json", ct)
	}
	resp := decodeResp(t, rr)
	if !resp.Success || resp.Message != "目录已创建: cloud" {
		t.Fatalf("响应=%+v want {true, 目录已创建: cloud}", resp)
	}
	if _, err := os.Stat(filepath.Join(env.root, "alice", "user", "cloud")); err != nil {
		t.Fatalf("应落盘 alice/user/cloud: %v", err)
	}
	// 子目录路径同样保留层级。
	if rr := env.post("alice", "/mkdir?dirname=a/b/c"); rr.Code != http.StatusOK {
		t.Fatalf("mkdir a/b/c 应 200, got %d", rr.Code)
	}
	if _, err := os.Stat(filepath.Join(env.root, "alice", "user", "a", "b", "c")); err != nil {
		t.Fatalf("应落盘 alice/user/a/b/c: %v", err)
	}
}

// TestService_Mkdir_RejectsBadInput 验证 Mkdir 的三条 400 分支：空 dirname、
// 非法路径（含 ..）、非法 owner（租户 fail-closed → 无效的目录路径）。
func TestService_Mkdir_RejectsBadInput(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	env := newDirsEnv(t)

	cases := []struct {
		name    string
		actor   string
		target  string
		wantMsg string
	}{
		{"空 dirname", "alice", "/mkdir", "dirname 不能为空"},
		{"路径穿越", "alice", "/mkdir?dirname=../evil", "无效的目录名: "},
		{"非法 owner", "..", "/mkdir?dirname=cloud", errMsgInvalidDirPath},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rr := env.post(tc.actor, tc.target)
			if rr.Code != http.StatusBadRequest {
				t.Fatalf("应 400, got %d: %s", rr.Code, rr.Body.String())
			}
			resp := decodeResp(t, rr)
			if resp.Success || !strings.HasPrefix(resp.Message, tc.wantMsg) {
				t.Fatalf("响应=%+v want message 前缀 %q", resp, tc.wantMsg)
			}
		})
	}
}

// TestService_Mkdir_AnonymousWhenNoActor 验证未认证请求（actor 为空）经注入的
// ActorFromRequest + 领域包内的 normalizeOwner 落到 anonymous 租户。
func TestService_Mkdir_AnonymousWhenNoActor(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	env := newDirsEnv(t)

	if rr := env.post("", "/mkdir?dirname=pub"); rr.Code != http.StatusOK {
		t.Fatalf("匿名 mkdir 应 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if _, err := os.Stat(filepath.Join(env.root, "anonymous", "user", "pub")); err != nil {
		t.Fatalf("匿名目录应落盘 anonymous/user/pub: %v", err)
	}
}

// TestService_Rmdir_ForceRequired 验证未带 force 拒绝删除（400）且目录仍在。
func TestService_Rmdir_ForceRequired(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	env := newDirsEnv(t)
	target := filepath.Join(env.root, "alice", "user", "sub")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}

	rr := env.post("alice", "/rmdir?dirname=sub")
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("无 force 应 400, got %d: %s", rr.Code, rr.Body.String())
	}
	if resp := decodeResp(t, rr); resp.Message != "请使用 ?force=true 确认删除" {
		t.Fatalf("响应 message=%q", resp.Message)
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("未确认时目录不应被删除: %v", err)
	}
}

// TestService_Rmdir_ErrorMapping 验证 404 / 400 的错误映射：目录不存在 → 404；
// 普通文件 → 400「指定路径不是目录」；符号链接 → 400「不允许删除符号链接」（建链接
// 需要权限，建不出则跳过该子场景）。
func TestService_Rmdir_ErrorMapping(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	env := newDirsEnv(t)
	userDir := filepath.Join(env.root, "alice", "user")
	if err := os.MkdirAll(userDir, 0o755); err != nil {
		t.Fatal(err)
	}

	t.Run("目录不存在", func(t *testing.T) {
		assertRmdirDirNotExist(t, env)
	})

	t.Run("普通文件不是目录", func(t *testing.T) {
		assertRmdirPlainFileRejected(t, env, userDir)
	})

	t.Run("符号链接", func(t *testing.T) {
		assertRmdirSymlinkRejected(t, env, userDir)
	})
}

// assertRmdirDirNotExist 目录不存在 → 404。
func assertRmdirDirNotExist(t *testing.T, env *dirsEnv) {
	t.Helper()
	rr := env.post("alice", "/rmdir?dirname=ghost&force=true")
	if rr.Code != http.StatusNotFound {
		t.Fatalf("应 404, got %d: %s", rr.Code, rr.Body.String())
	}
	if resp := decodeResp(t, rr); resp.Message != "目录不存在" {
		t.Fatalf("响应 message=%q", resp.Message)
	}
}

// assertRmdirPlainFileRejected 普通文件 → 400「指定路径不是目录」。
func assertRmdirPlainFileRejected(t *testing.T, env *dirsEnv, userDir string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(userDir, "plain.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	rr := env.post("alice", "/rmdir?dirname=plain.txt&force=true")
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("应 400, got %d: %s", rr.Code, rr.Body.String())
	}
	if resp := decodeResp(t, rr); resp.Message != "指定路径不是目录" {
		t.Fatalf("响应 message=%q", resp.Message)
	}
}

// assertRmdirSymlinkRejected 符号链接 → 400「不允许删除符号链接」（建链失败则跳过该场景）。
func assertRmdirSymlinkRejected(t *testing.T, env *dirsEnv, userDir string) {
	t.Helper()
	link := filepath.Join(userDir, "link")
	if err := os.Symlink(userDir, link); err != nil {
		t.Skipf("本环境无法创建符号链接（%v），跳过", err)
	}
	rr := env.post("alice", "/rmdir?dirname=link&force=true")
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("应 400, got %d: %s", rr.Code, rr.Body.String())
	}
	if resp := decodeResp(t, rr); resp.Message != "不允许删除符号链接" {
		t.Fatalf("响应 message=%q", resp.Message)
	}
}

// TestService_Rmdir_ReleasesQuotaAndCleansChecksum 验证删除的副作用：
//   - 各文件按自身 rel 分键释放配额子 Scope；
//   - per-tenant checksum 台账清理 rel 前缀与 rel 自身，目录外记录不受影响。
func TestService_Rmdir_ReleasesQuotaAndCleansChecksum(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	env := newDirsEnv(t)
	dir := filepath.Join(env.root, "alice", "user", "subdir")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	payload := strings.Repeat("a", 30)
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte(payload), 0o644); err != nil {
		t.Fatal(err)
	}

	// 配额：先记账 30 字节（预留 + Commit）。
	scope := env.quotaScopeFor("alice", "user/subdir/a.txt")
	if scope == nil {
		t.Fatal("quotaScopeFor 应返回 user 桶 Scope")
	}
	res, err := scope.TryReserve(int64(len(payload)))
	if err != nil {
		t.Fatalf("TryReserve: %v", err)
	}
	res.Commit(int64(len(payload)))
	if got := scope.Usage(); got != int64(len(payload)) {
		t.Fatalf("记账后 Usage=%d want %d", got, len(payload))
	}

	cs := env.checksumStoreFor("alice")
	if cs == nil {
		t.Fatal("checksumStoreFor 应返回台账")
	}
	cs.Set("user/subdir/a.txt", "sha256hex")
	cs.Set("user/subdir", "dirchecksum")
	cs.Set("user/other.txt", "other")

	rr := env.post("alice", "/rmdir?dirname=subdir&force=true")
	if rr.Code != http.StatusOK {
		t.Fatalf("rmdir 应 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if resp := decodeResp(t, rr); !resp.Success || resp.Message != "目录已删除: subdir" {
		t.Fatalf("响应=%+v", resp)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("目录应已删除")
	}
	if got := scope.Usage(); got != 0 {
		t.Fatalf("删除后 Usage=%d want 0（按文件 rel 分键释放）", got)
	}
	if _, ok := cs.Get("user/subdir/a.txt"); ok {
		t.Fatal("子文件 checksum 应被 DeletePrefix(rel + \"/\") 清理")
	}
	if _, ok := cs.Get("user/subdir"); ok {
		t.Fatal("目录自身 checksum 应被 Delete(rel) 清理")
	}
	if _, ok := cs.Get("user/other.txt"); !ok {
		t.Fatal("目录外 checksum 不应被误删")
	}
}

// TestService_Rmdir_MultiVolumeDeletesEachAndReleasesPool 验证多卷路径：同一相对路径
// 在两个卷上并存时逐卷删除，且各卷容量池按本卷被删字节释放。
func TestService_Rmdir_MultiVolumeDeletesEachAndReleasesPool(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	env := newDirsEnv(t)
	env.enableVolumes(t, "main", "disk2")

	sizes := map[string]int{"main": 20, "disk2": 35}
	for name, volDir := range env.volDirs {
		dir := filepath.Join(volDir, "alice", "user", "subdir")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name+".txt"), []byte(strings.Repeat("b", sizes[name])), 0o644); err != nil {
			t.Fatal(err)
		}
		pool := env.pools[name]
		res, err := pool.TryReserve(int64(sizes[name]))
		if err != nil {
			t.Fatalf("%s TryReserve: %v", name, err)
		}
		res.Commit(int64(sizes[name]))
	}

	rr := env.post("alice", "/rmdir?dirname=subdir&force=true")
	if rr.Code != http.StatusOK {
		t.Fatalf("多卷 rmdir 应 200, got %d: %s", rr.Code, rr.Body.String())
	}
	for name, volDir := range env.volDirs {
		if _, err := os.Stat(filepath.Join(volDir, "alice", "user", "subdir")); !os.IsNotExist(err) {
			t.Fatalf("卷 %s 上的 subdir 应已删除", name)
		}
		if got := env.pools[name].Usage(); got != 0 {
			t.Fatalf("卷 %s 池 Usage=%d want 0（按本卷被删字节释放）", name, got)
		}
	}
}

// TestService_Rmdir_MissingOnAllVolumesReturns404 验证多卷下「目录不存在于任何卷」→ 404。
func TestService_Rmdir_MissingOnAllVolumesReturns404(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	env := newDirsEnv(t)
	env.enableVolumes(t, "main", "disk2")

	rr := env.post("alice", "/rmdir?dirname=ghost&force=true")
	if rr.Code != http.StatusNotFound {
		t.Fatalf("应 404, got %d: %s", rr.Code, rr.Body.String())
	}
}

// TestService_LoggerIsLiveAccessor 验证接缝的「取用函数而非快照」约定（形状 1）：Service
// 构造后装配层替换日志器，后续日志应写到**新**日志器（与 pkg/server 热更新 h.logger 同语义）。
func TestService_LoggerIsLiveAccessor(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	env := newDirsEnv(t)
	var first, second bytes.Buffer
	cur := slog.New(slog.NewTextHandler(&first, nil))
	env.loggerFn = func() *slog.Logger { return cur }
	env.svc = env.newService()

	// 替换「当前生效」的日志器后再请求。
	cur = slog.New(slog.NewTextHandler(&second, nil))
	if rr := env.post("alice", "/mkdir?dirname=swap"); rr.Code != http.StatusOK {
		t.Fatalf("mkdir 应 200, got %d", rr.Code)
	}
	if first.Len() != 0 {
		t.Fatalf("旧日志器不应再收到日志: %s", first.String())
	}
	if !strings.Contains(second.String(), "目录已创建") {
		t.Fatalf("新日志器应收到日志: %q", second.String())
	}
}

// TestOwnerNormalization_Contract 钉住匿名租户名契约：`normalizeOwner("")` = "anonymous"、
// 非空原样返回。pkg/server 侧同名实现由 `pkg/server/response_drift_test.go` 经领域 handler
// 的落盘路径反查本包实现，两侧任一侧改动都会变红。
func TestOwnerNormalization_Contract(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	if anonymousOwner != "anonymous" {
		t.Fatalf("匿名租户名契约变更: %q（存储布局 <root>/<owner>/… 的 owner 段）", anonymousOwner)
	}
	if got := normalizeOwner(""); got != "anonymous" {
		t.Fatalf("normalizeOwner(\"\")=%q want \"anonymous\"", got)
	}
	if got := normalizeOwner("alice"); got != "alice" {
		t.Fatalf("normalizeOwner(\"alice\")=%q want \"alice\"", got)
	}
}

// TestDirsEnv_TenantForParityWithProduction 钉住替身 `tenantFor` 与生产的语义对齐点之一：
// 生产在创建租户后**预建 meta 桶**（pkg/server/handlers.go 的 tenantFor 末段，供 per-tenant
// checksum / meta 记录写入），替身必须同样预建。
//
// 为什么需要专门钉：替身的 `checksumStoreFor` 自己也会 `MkdirAll(meta)`，会**掩盖**预建缺失
// （移除预建后其余用例仍全绿）——即该行为无其它用例承重，只有本用例能拦住对齐失效。
func TestDirsEnv_TenantForParityWithProduction(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	env := newDirsEnv(t)

	tnt := env.tenantFor("alice")
	if tnt == nil {
		t.Fatal("tenantFor(alice) 应创建租户")
	}
	metaPath := filepath.Join(env.root, "alice", "meta")
	fi, err := os.Stat(metaPath)
	if err != nil {
		t.Fatalf("替身应与生产一致预建 meta 桶（%s）: %v", metaPath, err)
	}
	if !fi.IsDir() {
		t.Fatalf("%s 应为目录（生产用 MkdirAll(\"meta\", 0o755)）", metaPath)
	}
	// 匿名租户同样预建（生产：空 owner → anonymous 走同一路径）。
	if env.tenantFor("") == nil {
		t.Fatal("tenantFor(\"\") 应创建 anonymous 租户")
	}
	if _, err := os.Stat(filepath.Join(env.root, "anonymous", "meta")); err != nil {
		t.Fatalf("anonymous 租户也应预建 meta: %v", err)
	}
}

// TestService_QuotaScopeFor_NonBucketSegmentIgnored 钉住接缝 QuotaScopeFor 的语义边界：
// rel 首段不在功能桶白名单时返回 nil（与生产 quotaScopeFor 一致）。这是替身与生产对齐后
// 新增的守卫——此前替身会无条件 Mount 任意首段，与它自己的注释相悖。
func TestService_QuotaScopeFor_NonBucketSegmentIgnored(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	env := newDirsEnv(t)
	if sc := env.quotaScopeFor("alice", "notabucket/x.txt"); sc != nil {
		t.Fatalf("非功能桶首段应返回 nil, got %v", sc)
	}
	if env.quotaScopeFor("alice", "user/x.txt") == nil {
		t.Fatal("功能桶首段 user 应返回非 nil")
	}
}

// withEventSink 注入事件接收器并重建 Service（返回重建后的 Service）。
func (e *dirsEnv) withEventSink(sink EventListener) *Service {
	e.eventSink = sink
	e.rebuild()
	return e.svc
}

// TestDirCreateHTTPError_Attributable 钉住「建目录失败可归因」（2026-10-15 代码审核第 6 项）：
// 此前一律 500 + 固定文案「创建目录失败」⇒ 真实原因被吞掉（客户端与 CI 都无从判断，实测定位时
// 只能临时插桩）。现在：卷层路径非法 ⇒ 400 + reasonPathInvalid；无权 ⇒ 403；其余 ⇒ 500 但**携带原因**。
func TestDirCreateHTTPError_Attributable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		err        error
		wantStatus int
		wantReason string
		wantSub    string
	}{
		{"路径非法", volume.ErrInvalidUserPath, http.StatusBadRequest, reasonPathInvalid, "非法用户路径"},
		{"路径非法（%w 包装）", fmt.Errorf("封装卷写路径: %w", volume.ErrInvalidUserPath), http.StatusBadRequest, reasonPathInvalid, "非法用户路径"},
		{"无权", volume.ErrVolumeNotAuthorized, http.StatusForbidden, "", "无权访问"},
		{"其它", errors.New("no space left on device"), http.StatusInternalServerError, "", "no space left"},
	} {
		he := dirCreateHTTPError(tc.err)
		if he.Status != tc.wantStatus {
			t.Errorf("%s: status=%d want %d", tc.name, he.Status, tc.wantStatus)
		}
		if he.Reason != tc.wantReason {
			t.Errorf("%s: reason=%q want %q", tc.name, he.Reason, tc.wantReason)
		}
		if !strings.Contains(he.Message, errMsgCreateDirFailed) {
			t.Errorf("%s: 应保留原语义文案前缀，got %q", tc.name, he.Message)
		}
		if !strings.Contains(he.Message, tc.wantSub) {
			t.Errorf("%s: 应携带原因 %q，got %q", tc.name, tc.wantSub, he.Message)
		}
	}
}
