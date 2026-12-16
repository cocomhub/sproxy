// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// baidupcs_sync.go 是百度网盘存储后端（P4）的装配：把 `syncexec` 的 `BaidupcsFSFactory`
// 接到 `pkg/volume/ext/baidupcs` 的 VolumeBackend，使 `sync_remotes[].kind=baidupcs` 的同步任务
// 真正可执行（本地↔网盘双向同步）。
//
// 与 mesh 载体同构（见 mesh_sync.go）：`cmd/sproxy` 是唯一装配层，领域包（pkg/volume/ext/baidupcs、
// pkg/syncexec）互不依赖——syncexec 只消费 `sync.FS` 抽象 + 工厂签名，baidupcs 只提供
// 卷构造器，卷名→StorageFS 的映射关系在装配层维护。
//
// quota 融合（P5 per-owner，2026-10-10 改 per-request 包装）：staging 配额按**任务 owner**
// 分桶——工厂签名带 owner，装配层经 trackerFor(owner) 解析该 owner 的 staging tracker，返回
// **包了 `syncpkg.StagingQuotaGateFS` 的实例**（写前预留/写后释放）。**不再注入卷共享
// 单例**（同卷多 owner 并发会互相覆盖，见下）；与卷自身容量配额（ReserveSpace/卷 Pool）
// 严格区分：后者管远端网盘容量，前者只记本地暂存。scopeFor 为 nil 或返回 nil Scope 时
// 不包装（兼容无配额装配）。
// 适配器语义：ReserveUsage = TryReserve + Commit（计数器）→ ReleaseUsage = 从 committed 扣减。

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"strings"
	"sync"

	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/syncexec"
	"github.com/cocomhub/sproxy/pkg/syncmgr"
	"github.com/cocomhub/sproxy/pkg/volume"
	baidupcs "github.com/cocomhub/sproxy/pkg/volume/ext/baidupcs"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
	"github.com/cocomhub/sproxy/pkg/volume/trusted"
)

// reconcileWiring 是装配期注入的「blob md5 待复查」接线（见 blob_reconcile_wiring.go）。
// 由装配根在创建 IssueCenter 后设置一次（`setupBaidupcsReconcileWiring`）；nil ⇒ 该能力关闭：
// 上传后仍会保留本地副本，但不登记事项（不会自动重试）。**仅 baidupcs 后端使用**。
var reconcileWiring *blobReconcileWiring

// baidupcsStorageFactory 构造网盘 Storage（可注入，测试用内存 fake）。
// nil（生产）时用 baidupcs.DefaultFactory().New。
type baidupcsStorageFactory func(cfg baidupcs.StorageConfig) (baidupcs.StorageAPI, error)

// setupBaidupcsFSFactory 装配 baidupcs 载体工厂（V3 接入 T3：工厂查 registry external；
// P5：staging quota 按任务 owner 分桶）。
//
// 语义（fail-closed，仿 setupMeshFSFactory）：
//   - set 是装配后卷集合（assembleVolumes 产物）：type=baidupcs 的卷由 V3 装配层经
//     registry.NewBackend 构造并持有在 Set.external（T1 backend 插件 + T2 volumes[] 配置）；
//   - 工厂按 remote.Volume 查 Set.External（统一寻址，**不再自建 map**）；
//   - scopeFor 按任务 owner 解析配额 Scope（owner_quotas 的 user 桶）：非 nil 时返回
//     **包了逐请求 staging 配额门卫**的 FS（per-owner 记账）；nil（装配层无 quota）
//     或返回 nil Scope（该 owner 无配额）→ 不包装（兼容，配额由外部兜底）；
//   - 工厂总是注入：Set.External 查不到卷时在**调用点**报错（fail-closed，绝不回落
//     direct——回落会让「已声明本机卷」的配置静默走远程 HTTP，破坏卷寻址语义）。
//   - set 为 nil（未装配卷集合）→ 不注入（防御；正常装配下恒非 nil）。
func setupBaidupcsFSFactory(exec *syncexec.Executor, set *registry.Set, log *slog.Logger, trackerFor func(owner string) syncpkg.StagingQuotaTracker, wrapOpts ...trusted.Options) {
	if exec == nil || set == nil {
		return
	}
	if log == nil {
		log = slog.Default()
	}
	exec.SetBaidupcsFSFactory(func(ctx context.Context, remote syncmgr.RemoteConfig, owner string) (syncpkg.FS, func(), error) {
		be := set.ExternalFor(owner, remote.Volume)
		if be == nil {
			return nil, nil, fmt.Errorf("remote %q: baidupcs 卷 %q 未装配（volumes[] 需含 type=baidupcs 且 name 匹配）", remote.Name, remote.Volume)
		}
		fs := be.FS()
		// P2 修复（第 5 轮对抗评审）：push 到外部卷同样叠 `Guard(Wrap(...))`——此前该入口
		// 是全仓唯一未包可信卷的写面，推送落盘的文件**不生成 sidecar** → 该卷 `/download`
		// 取不到 FileMeta 而静默零校验。与 HTTP 上传（externalSinkFor）/转存（TransferFSFor）/
		// 备份（backupTargetFSBase）同一装配形状；wrapOpts 由装配层注入（缺省零值 = 自适应分块）。
		if len(wrapOpts) > 0 {
			fs = trusted.Guard(trusted.Wrap(fs, wrapOpts[0]))
		}
		// C1 修复（P0，数据面）：同步引擎传的是**用户相对路径**（`syncmgr.validateSyncPath`
		// 明示「恒落 user/ 桶内」，`pkg/sync/engine.go` 只做 joinSlash），而外部卷键空间恒
		// `<owner>/<bucket>/...`（`volume.Location.FSPath`）。此前本入口缺前缀视图 →
		// ① 用户文件落卷根而非 `<owner>/user/`（与 HTTP 上传/下载/转存键空间不一致）；
		// ② sidecar 走 `meta.MetaPath` 无桶段回落，落**用户可见**键空间 → 与用户真实
		// `x.meta` 同路径互盖、`IsMetaPath` 不过滤（同步引擎把 sidecar 当用户文件：push
		// 判远端多余而删、pull 下载成垃圾）；
		// ③ 下载侧按 `<owner>/meta/x.meta` 定位不到 → 零校验。
		// 与上传/转存/备份同一装配形状：Guard(Wrap(PrefixFS(<owner>/user/)))。
		fs = syncpkg.NewPrefixFS(fs, storage.NormalizeOwner(owner)+"/user/")
		// 2026-10-10：staging 配额改**per-request/per-owner 包装实例**——不再向卷共享
		// 单例注入（旧 WithQuota 覆盖会跨 owner 串账）。
		// P1 修复：改用**与 HTTP 上传/转存/备份同一个 per-owner staging tracker**
		// （独立 `/staging/<owner>` Scope + 同一 cond 实例）——此前绑 owner user 桶
		// （owner_quotas）Scope，导致 staging_quota_bytes 在该入口失效、且本地配额将满时
		// 误拒「根本不落本地盘」的推送，同一资源两本账、跨任务广播全失效。
		if trackerFor != nil {
			if t := trackerFor(owner); t != nil {
				fs = syncpkg.WrapStagingQuota(fs, t)
			}
		}
		return fs, func() { /* 无清理 */ }, nil
	})
	log.Info("baidupcs 载体已装配（工厂查 registry.Set.External；staging quota per-request 包装）")
}

// ---- V3 接入（T1）：baidupcs backend 插件（RegisterBackend 可插拔）----

// baidupcsExternalBackend 是 baidupcs 卷的 ExternalBackend 实现：持有 StorageFS 同步视图，
// Close 无连接资源（幂等安全）。
type baidupcsExternalBackend struct {
	fs syncpkg.FS
	// core 是上传内核路径计数来源（可选；nil = 不支持该能力）。
	// 转发是必须的：/metrics 抓取时经 registry.External(name) 探测该能力（见
	// pkg/server/metrics_handlers.go 的 uploadCoreCountsProvider），不转发则恒探测不到。
	core uploadCoreStatsSource
}

// coreStatsAdapter 把 baidupcs.StorageAPI（接口）适配成 5 元组窄接口。
// 用运行时能力探测：fake 工厂注入的替身不实现 UploadCoreStats ⇒ 返回全 0（零回归）。
type coreStatsAdapter struct{ storage baidupcs.StorageAPI }

func (a coreStatsAdapter) UploadCoreStats() (used, degraded, failed, legacyMode, noDeps int64) {
	s, ok := a.storage.(interface {
		UploadCoreStats() baidupcs.UploadCoreStats
	})
	if !ok {
		return 0, 0, 0, 0, 0
	}
	v := s.UploadCoreStats()
	return v.Used, v.Degraded, v.Failed, v.LegacyMode, v.NoDeps
}

// uploadCoreStatsSource 是「能报告上传内核路径计数」的窄接口（由 baidupcs.Storage 满足）。
type uploadCoreStatsSource interface {
	UploadCoreStats() (used, degraded, failed, legacyMode, noDeps int64)
}

// UploadCoreStatsCounts 暴露上传内核路径计数（原始整数；供 /metrics 抓取时探测）。
func (b *baidupcsExternalBackend) UploadCoreStatsCounts() (used, degraded, failed, legacyMode, noDeps int64) {
	if b.core == nil {
		return 0, 0, 0, 0, 0
	}
	return b.core.UploadCoreStats()
}

func (b *baidupcsExternalBackend) FS() syncpkg.FS { return b.fs }

// OpenURL 实现 registry.URLResolver（M7：普通卷补 OpenURL，转存产物可 ResolveURL 取用）。
// URL 形如 <scheme>://<volume>/<relPath>；取 path 段后 FS.OpenRead。fail-closed。
func (b *baidupcsExternalBackend) OpenURL(ctx context.Context, urlStr string) (io.ReadCloser, error) {
	u, err := url.Parse(urlStr)
	if err != nil {
		return nil, fmt.Errorf("baidupcs OpenURL: 解析 %q 失败: %w", urlStr, err)
	}
	rel := strings.TrimPrefix(u.Path, "/")
	if rel == "" {
		return nil, fmt.Errorf("baidupcs OpenURL: %q 无路径（空 rel）", urlStr)
	}
	rc, err := b.fs.OpenRead(ctx, rel)
	if err != nil {
		return nil, fmt.Errorf("baidupcs OpenURL: 读取 %q: %w", rel, err)
	}
	return rc, nil
}

func (b *baidupcsExternalBackend) Close() error { return nil }

// Ping 实现 registry.HealthProbe：根目录列举有界探测（超时由 volumehealth.Prober 注入 ctx）。
func (b *baidupcsExternalBackend) Ping(ctx context.Context) error {
	if b == nil || b.fs == nil {
		return fmt.Errorf("baidupcs backend: 未初始化")
	}
	_, err := b.fs.ListDir(ctx, "")
	return err
}

var _ registry.HealthProbe = (*baidupcsExternalBackend)(nil)

// newBaidupcsBackendWithFactory 按卷描述构造 baidupcs 外部后端（V3 可插拔）；
// Storage 工厂可注入（测试用 fake，nil = 默认 baidupcs.DefaultFactory().New）。
//
// 从 v.Extra 读类型特有配置（map[string]any，值须为 string）：
//   - "bduss"：百度网盘登录凭据（库兜底需要）；
//   - "baidu_root"：网盘根路径（如 /disk1；空 = "/"）；
//   - "binary_path"：BaiduPCS-Go 可执行路径（空 = PATH 查找）；
//   - "upload_core"：上传编排内核选择（空/auto = 内核优先、失败降级；legacy = 只用既有路径；
//     nucleus = 只用内核、失败即报错）。**默认空 = auto**（硬规则 7c：string 配置默认空串）。
//     注：内核目前只在**单片（≤4MiB）**上验证过 md5 权威（多分片缺陷见 docs/external-dependencies.md），
//     超过该尺寸会自动改走既有路径。
//   - "local_root"：本地中间态基目录（staging/resume/cache/tmp 落它之下，用户硬规则；
//     空时回落 v.RootDir——V3 框架外部卷 RootDir 恒空，故正常走 extra.local_root）。
//
// 凭据（fail-closed）：bduss 与 binary_path 至少一个非空——否则二进制优先（PATH 查找）
// 与库兜底（bduss）都没有可用执行路径，明确报错而非静默跳过。
// extraInt 读取外部卷 extra 中的整数配置（YAML 可能给出 int/int64/float64）；
// 缺失或类型不符 ⇒ 0（含义由领域层定义：多数配置 0 = 用默认值）。
func extraInt(extra map[string]any, key string) int {
	switch v := extra[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	default:
		return 0
	}
}

func newBaidupcsBackendWithFactory(ctx context.Context, v volume.Volume, factory baidupcsStorageFactory) (registry.ExternalBackend, error) {
	if v.Type == "" || v.Type == volume.TypeLocal {
		return nil, fmt.Errorf("baidupcs backend: 卷 %q 类型 %q 不是外部 baidupcs 卷", v.Name, v.Type)
	}
	bduss, _ := v.Extra["bduss"].(string)
	baiduRoot, _ := v.Extra["baidu_root"].(string)
	binaryPath, _ := v.Extra["binary_path"].(string)
	uploadCore, _ := v.Extra["upload_core"].(string)
	// upload_concurrency：每卷「同时进行的上传动作」数上限（G2 并发闸；0/缺省 ⇒ 领域层默认 4）。
	uploadConcurrency := extraInt(v.Extra, "upload_concurrency")
	localRoot, _ := v.Extra["local_root"].(string)
	if localRoot == "" {
		localRoot = v.RootDir
	}
	if bduss == "" && binaryPath == "" {
		return nil, fmt.Errorf("baidupcs backend: 卷 %q 需配置 bduss 或 binary_path 至少一个（fail-closed：否则二进制优先与库兜底都无可用执行路径）", v.Name)
	}
	if factory == nil {
		factory = func(cfg baidupcs.StorageConfig) (baidupcs.StorageAPI, error) {
			return baidupcs.DefaultFactory().New(cfg)
		}
	}
	storage, err := factory(baidupcs.StorageConfig{
		Root:              baiduRoot,
		TempDir:           localRoot,
		BDUSS:             bduss,
		BinaryPath:        binaryPath,
		UploadCore:        uploadCore,
		UploadConcurrency: uploadConcurrency,
		Logger:            slog.Default(),
		// 「内容已确认在云端但 md5 未权威」时上报待复查项（装配根接线；nil ⇒ 只保留副本不登记）。
		Reconcile: reconcileWiring.reporterFor(v.Name),
	})
	if err != nil {
		return nil, fmt.Errorf("baidupcs backend: 卷 %q Storage 构造失败: %w", v.Name, err)
	}
	// 登记该卷的「blob md5 重试」能力（issues 执行器按卷名路由到此；不支持则忽略）。
	reconcileWiring.register(v.Name, storage)

	vb, err := baidupcs.NewVolumeBackend(ctx, baidupcs.VolumeBackendConfig{
		Name:      v.Name,
		Storage:   storage,
		LocalRoot: localRoot, // 已解析的 local_root（优先）或 RootDir 兜底——NewVolumeBackend 内部 MkdirAll
	})
	if err != nil {
		return nil, fmt.Errorf("baidupcs backend: 卷 %q VolumeBackend 构造失败: %w", v.Name, err)
	}
	// P5：quota 装配上移到工厂闭包（per-owner，见 setupBaidupcsFSFactory）——backend 构造
	// 不再挂卷级 quota（避免双重记账/跨 owner 串桶）。
	return &baidupcsExternalBackend{fs: vb.FS, core: coreStatsAdapter{storage: storage}}, nil
}

// registerBaidupcsBackendWithFactory 注册 baidupcs 后端类型构造器（测试可注入 fake 工厂，
// 用独立类型名避免与生产注册冲突）。重复注册 → registry panic（编程错误）。
// protocols 变参声明协议（M7：OpenURL/ResolveURL 按 scheme 寻址——生产 "baidupcs" 声明
// "baidupcs" 协议；测试注入独立类型名不传协议，避免多个测试类型同时声明同协议冲突）。

func registerBaidupcsBackendWithFactory(typ string, factory baidupcsStorageFactory, protocols ...string) {
	registry.RegisterBackend(typ, func(ctx context.Context, v volume.Volume) (registry.ExternalBackend, error) {
		return newBaidupcsBackendWithFactory(ctx, v, factory)
	}, protocols...)
}

// registerBaidupcsBackend 注册 baidupcs 后端（生产默认工厂）。装配层（root.go）调用。
// 用 sync.Once 保证只注册一次：多装配/多测试并发调 runServer 时避免重复注册 panic
// （registry.RegisterBackend 重复注册即 panic，T1 设计）。
var registerBaidupcsOnce sync.Once

func registerBaidupcsBackend() {
	registerBaidupcsOnce.Do(func() {
		// 生产类型声明协议 "baidupcs"（M7：ResolveURL/transferURL 按 scheme 寻址）。
		registerBaidupcsBackendWithFactory("baidupcs", nil, "baidupcs")
	})
}
