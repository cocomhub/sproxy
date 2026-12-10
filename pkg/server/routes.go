// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// routes.go 是**路由注册面**：RegisterRoutesOpts 选项结构体、RegisterRoutes（全部 HTTP 端点
// 的装配与挂载，含主 mux 的 SproxySig 认证中间件与 localMux 隧道内层路由），以及路由级辅助
// （localMuxGate / fileRoute；分类查表见 route_class_index.go）。
//
// 拆分说明见 handlers.go 顶部。

package server

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/uservolume"

	"github.com/cocomhub/sproxy/pkg/server/volumeexport"

	"github.com/cocomhub/sproxy/pkg/server/versioning"

	"github.com/cocomhub/sproxy/pkg/server/volumesettings"

	"github.com/cocomhub/sproxy/pkg/server/backupview"
	"github.com/cocomhub/sproxy/pkg/server/syncview"

	"github.com/cocomhub/sproxy/pkg/server/credentials"

	"github.com/cocomhub/sproxy/pkg/server/eventbus"

	"github.com/cocomhub/sproxy/pkg/server/totp"

	"github.com/cocomhub/sproxy/pkg/server/secretsview"

	"github.com/cocomhub/sproxy/pkg/server/volumeinspect"

	"github.com/cocomhub/sproxy/pkg/server/uiprefs"

	"github.com/cocomhub/sproxy/pkg/server/chunkrepair"
	"github.com/cocomhub/sproxy/pkg/server/config"

	"github.com/cocomhub/sproxy/pkg/server/clustercoord"

	"github.com/cocomhub/sproxy/pkg/server/signaling"

	"github.com/cocomhub/sproxy/pkg/server/volumecache"

	"github.com/cocomhub/sproxy/internal/slogutil"
	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/downloader"
	"github.com/cocomhub/sproxy/pkg/leader"
	"github.com/cocomhub/sproxy/pkg/server/alerts"
	"github.com/cocomhub/sproxy/pkg/server/metrics"
	"github.com/cocomhub/sproxy/pkg/server/notify"
	"github.com/cocomhub/sproxy/pkg/server/ratelimit"
	"github.com/cocomhub/sproxy/pkg/server/router"
	"github.com/cocomhub/sproxy/pkg/server/share"
	"github.com/cocomhub/sproxy/pkg/sproxysig"
	"github.com/cocomhub/sproxy/pkg/state"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/telemetry"
	"github.com/cocomhub/sproxy/pkg/tunnel/hub"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
	"github.com/cocomhub/sproxy/pkg/volume/trusted"
)

// RegisterRoutesOpts 是 RegisterRoutes 的选项参数结构体。
type RegisterRoutesOpts struct {
	Mux        *http.ServeMux
	CfgPtr     *atomic.Pointer[Config]
	Version    string
	BuildAt    string
	Logger     *slog.Logger
	RouteTable *hub.MeshRouteTable // 每 mesh 独立路由表的聚合（M-9）
	// HubPersist 是 hub 状态持久化器（配置 hub.persist_file 时由 flag 层注入）。
	HubPersist *hub.Persister
	// HubRestoredMessages 是启动时从持久化文件恢复的信令收件箱快照
	// （nodes 已在 routeTable 恢复；messages 需在 SignalBroker 创建后灌入队列）。
	HubRestoredMessages []hub.MessageSnap
	// AuditLogger 是操作审计专用 logger（nil 时默认固定 JSON 到 stdout；注入了
	// LogManager 时跟随其落点，见 RegisterRoutes 内注释）。
	// 独立于业务 Logger：格式不随 logging.format 切换，审计行始终可机器检索。
	AuditLogger *slog.Logger
	// LogManager 是进程级日志管线的窄接口（装配层 `internal/logging.Manager` 适配注入；
	// nil = 不接管，`PUT /api/config` 的日志变更只重建 stdout handler）。
	// 非 nil 时：业务 logger 经管线派生（保留 tracer 包装）、审计 logger 写同一落点、
	// 运行期日志变更经管线 Apply 落地（落盘/轮转参数由装配层持有）。
	LogManager LogManager
	// Tracer 是请求路径的可选 telemetry.Tracer（nil = 不接通，requestLogMiddleware
	// 保持自生成 trace/span id 的既有行为；非 nil = 请求 span 由该 tracer 建立，
	// 如 ext/otel 经 provider 装配的 OTel tracer）。由 cmd/sproxy 在
	// telemetry.enabled=true 时注入，打通 OTel ↔ slog 日志链路。
	Tracer telemetry.Tracer
	// AllowInsecureLoopback 是测试专用瞬态覆盖：默认 false；测试注入空 Ring 时经
	// RegisterRoutesOpts 一并设为 true（等价旧 --allow-no-auth 全放行调试语义），
	// 使无凭据测试直连被兜底放行。为一次性读取（不写入 cfg，避免 SIGHUP/cfgPtr
	// 并发覆盖污染；多测试并发各用独立 RegisterRoutes，无竞态）。
	AllowInsecureLoopback bool
	// InsecureLoopbackRole 覆盖无认证回环兜底合成的 Principal 角色（**装配/测试瞬态**，
	// 空 ⇒ user）。仅供 e2e/本地联调需要管理员身份的场景（如审计读面 admin-only）。
	InsecureLoopbackRole string
	// CredentialRing 是 SproxySig 凭据表（Ring）。nil 时 RegisterRoutes 自动装配：
	// 从 CredentialStore 载入；仍空则 **U3 零凭据启动**——不生成 anonymous，系统以
	// 零凭据等待注册（register 公开端点唯一入口，首位回环注册者原子授 admin）。
	// 测试/xfer 集成可显式注入（配合 AllowInsecureLoopback）。
	CredentialRing *accesskey.Ring
	// CredentialStore 是凭据 store（nil = 不载入/不持久化，纯内存 Ring 场景，
	// 如注入空 Ring 的无认证测试）。持 accesskey.CredentialStorer（接口提取后
	// 外部可注入 KMS 等 storer 实现；*CredentialStore 自动满足）。
	CredentialStore accesskey.CredentialStorer
	// Authenticators 是认证面插件化宿主嵌入点（DEC-C，R3-I1/I2）：非 nil →
	// **replace 默认链**（宿主全权掌控，需含 RingAuthenticator 则自行加入）；nil →
	// 默认装配 []Authenticator{RingAuthenticator{...}}。宿主可注入自有实现（映射
	// 自有用户/会话 → Principal），文件操作按 Principal.AK 落桶（宿主把目标桶 ID
	// 放入 Principal.AK，保持 4A 按 AK 落桶现状零回归）。
	Authenticators []Authenticator
	// TotpRateLimit 是 totp_limiter（nonce/login 共用）的测试专用瞬态覆盖（每分钟
	// 请求数；0 = 默认 10/min）。与 AllowInsecureLoopback 同为一次性读取的测试瞬态，
	// 不写入 cfg（避免 SIGHUP/cfgPtr 并发覆盖污染）。
	TotpRateLimit int
	// LoginRateLimit 是 login_limiter 的测试专用瞬态覆盖（每分钟请求数；
	// 0 = 默认 10/min）。同 TotpRateLimit 语义，供登录黑盒测试避免过早限流。
	LoginRateLimit int
	// QuotaWaitTimeout 是写路径「配额不足 ⇒ 排队重试」的等待上限覆盖（测试瞬态；
	// 0 = 默认 quota.DefaultWaitTimeout 30s）。**仅供测试注入短值**：生产恒 0，语义不变；
	// 否则「配额故意打满断言 507」的用例各白等 30s，批量累计触发包超时。
	// 同构先例：TotpRateLimit/LoginRateLimit（测试装配瞬态，不写入 cfg）。
	QuotaWaitTimeout time.Duration
	// XferMetrics 是传输层扩展指标提供者（装配层注入；nil = 不输出 WS/QUIC
	// 指标行）。cmd/sproxy 经 go.work import ext/ws、ext/quic 提供——pkg/server
	// 不直接依赖独立 module（web/e2e 等子 module 经 pkg/server 间接编译不破）。
	XferMetrics metrics.XferMetricsProvider
	// CloudExitDial 是云端下载的经 mesh 出口拨号函数（装配层注入；nil = 服务端本地直连）。
	// 非 nil 时覆写 cloud 下载器的 Transport.DialContext（本地直连优先 → 失败回退经出口节点）。
	// cmd/sproxy 在 cloud_download_exit_node 配置启用时用 newMeshHubClient + mesh 路由构造。
	CloudExitDial func(ctx context.Context, addr string) (net.Conn, error)
	// ExternalAuthHandlers 是外部认证（OIDC/LDAP）登录面宿主嵌入点（roadmap 11.7-⑥）：
	// ext/oidcldap 提供的 Provider 实现 pkg/authn.ExternalAuthHandler（独立 go module，
	// pkg/server 不 import ext module——与 XferMetrics/CloudExitDial 注入同构）。
	// 装配语义：
	//   - Routes() 返回的登录/回调端点**同时注册**主 mux 与隧道内层 localMux（浏览器
	//     隧道模式下登录页可达）；
	//   - Authenticators（由各外部认证器实现 pkg/authn.Authenticator）追加到认证链
	//     **尾部**（RingAuthenticator 在前、外部在后——外部凭据格式（Bearer/会话
	//     cookie）与 SproxySig 互斥，先后无冲突）；
	//   - 未配置（nil）= 零回归：无外部端点、认证链默认链不变。
	ExternalAuthHandlers []authn.ExternalAuthHandler
	// WriteGuard 是集群写面门（roadmap 12.1-2 只读副本接入）：非 nil 时写面路由
	// （文件写子组 + cloud/trash/verify/config/credentials/volumes/notify/ai/sync）
	// 前置 Authorize()——非主节点 ErrNotLeader → 503。nil = 未装配（单节点零回归，
	// 写面全放行）。由 cmd/sproxy 在 cluster.enabled 时装配
	// （LocalLeaderElector + NewWriteGuard，replica 角色恒 follower）。
	WriteGuard *leader.WriteGuard
	// StateStore 是状态存储后端（statestore.md §5.2）：非 nil 时分享/索引适配器切
	// StateStore 后端（双读单写零回归）；nil = 未装配（分享/索引走原本地 JSON 落盘）。
	StateStore state.StateStore
	// RemoveMovedSource 是 move 删源实现（nil = 默认 storage.Root.Remove）。**测试注入
	// opt（用户裁定 2026-10-07：禁止测试依赖全局函数/并发修改包级 seam）**：构造时注入
	// Handlers 实例字段，运行期不可变；测试模拟「并发 delete 已删源」的 IsNotExist 竞态。
	RemoveMovedSource func(root *storage.Root, rel string) error
	// URLResolver 是通用 URL 解析注册表（POST /api/resolve 用）。nil = 不装配解析接口
	// （/api/resolve 返回 503）。cmd/sproxy 在 pikpak 注册后注入
	// downloader.DefaultRegistry（含 pikpak 分享解析扩展）。
	URLResolver ResolverRegistry
}

// setupRouteLogging 装配路由层日志：业务 logger（tracer 包装）与审计 logger。
//
// 业务 logger：用 WithContextHandler 包装，使 InfoContext/DebugContext(ctx, ...) 自动
// 读取 ctx 中的 SpanContext 带上 trace_id/span_id。注入 LogManager 时改为**经管线**包装
// 同一 handler —— 格式热更新后管线会重建 handler，这里再套 tracer 包装，否则热更新后
// trace_id/span_id 会从业务日志里消失。
//
// 审计 logger：固定 JSON 格式（不随 logging.format 切换），默认写 stdout；注入 LogManager
// 时**跟随**其落点（否则配了 logging.file 后审计行仍只进终端）——写出端是稳定代理，
// 热切换自动跟随。调用方可在 RegisterRoutesOpts.AuditLogger 注入自定义（测试 buffer）。
func setupRouteLogging(opts RegisterRoutesOpts) (logManagerHolder, *slog.Logger, *slog.Logger) {
	var mgr logManagerHolder
	base := slogutil.Default(opts.Logger)
	if opts.LogManager != nil {
		mgr = logManagerHolder{outer: opts.LogManager}
	}
	if wrapped := mgr.initial(); wrapped != nil {
		base = wrapped
	} else {
		base = wrapTelemetryLogger(base)
	}
	auditLogger := opts.AuditLogger
	if auditLogger == nil {
		var auditOut io.Writer = os.Stdout
		if opts.LogManager != nil {
			auditOut = opts.LogManager.Output()
		}
		auditLogger = slog.New(slog.NewJSONHandler(auditOut, &slog.HandlerOptions{Level: slog.LevelInfo}))
	}
	return mgr, base, auditLogger
}

// ResolverRegistry 是 /api/resolve 依赖的最小接口（避免 pkg/server 直接 import
// 具体注册表类型；满足 downloader.Registry 即可）。
type ResolverRegistry interface {
	ResolveURL(ctx context.Context, rawURL string) (*downloader.ResolveInfo, error)
}

// RegisterRoutes 将所有 HTTP 路由注册到 mux 上，并返回 *Handlers。
// 调用方应在进程退出前调用 (*Handlers).Close() 以释放后台 goroutine 与持久化资源。
func RegisterRoutes(ctx context.Context, opts RegisterRoutesOpts) *Handlers {
	// ctx 当前未使用（保留在签名里：装配层已按进程生命周期注入，将来用于 graceful shutdown
	// 或请求级超时控制时无需改所有调用点）。注意请求级上下文在各 handler 内是 r.Context()。
	srvMux := opts.Mux
	cfg := opts.CfgPtr.Load()
	mgr, log, auditLogger := setupRouteLogging(opts)

	// 审计服务装配：有界内存环形缓冲 + 落盘存储（BufferSize>0 时启用；打开失败
	// 降级 ring-only，审计绝不阻断启动）。详细语义见 setupAuditServices。
	// 冷段归档目的地**延迟解析**：可能是**卷**（`audit.archive_volume`）⇒ 需卷集合就绪后
	// 才能拿到卷 FS。assemble 期先拿一个闭包，卷集合装配完成后再回填（轮转归档在运行期触发 ✓）。
	var coldVolSet *registry.Set
	// 指标实例提前创建：审计装配（journal/service）与 Handlers 共用同一实例 ⇒ `audit_dropped`
	// 等审计计数能经 `/metrics` 暴露（评审 R13 P1：此前无人注入 ⇒ 恒 NullMetrics）。
	mx := metrics.NewMetrics()
	// Apdex 满意阈值 T 来自 `apdex_threshold`（文档承诺「启动装配」，此前**从未接线** ——
	// 2026-12 实测：SetApdexThreshold 只有测试调用 ⇒ 配置改了也恒按 500ms 分档）。
	if cfg.ApdexThreshold > 0 {
		mx.SetApdexThreshold(cfg.ApdexThreshold)
	}
	auditSvc, auditJournal := setupAuditServices(cfg, func() syncpkg.FS {
		return newColdArchiveFS(cfg, coldVolSet, log)
	}, newAuditMetrics(mx), log)

	// 卷集合装配（多卷，任务 3）：按 cfg.Volumes 逐卷 MkdirAll + storage.OpenRoot
	// （LAYOUT_VERSION 写入/校验）+ 卷容量 Pool + ACL 解析。缺省形态（YAML 只配
	// storage_root 未配 volumes）由 resolveDefaultVolumeRoot 裁决为 cfg.StorageRoot——
	// F1 门禁：Volumes[0].Root 占位（defaultStorageRoot）时不按它建根，防存储根静默漂移
	// 到 ./storage（单卷零回归红线）。失败（目录无法打开 / 布局版本不匹配）是致命装配
	// 错误：记 Error 并 panic 拒绝启动，绝不静默继续（否则文件服务会在错误的存储根上运行）。
	warnIfVerifySkipped(cfg, log)
	// 远程卷本地缓存池（设计 §4.2/任务 12）：池必须完成 Open+Rebuild 后才能安装整卷 FS
	// 装饰器——`WrapStorageVolume` 在 assembleVolumes 内取到 raw 就立即调用装饰器，
	// 晚于本步安装会让本轮装配的配置卷漏接（装配顺序硬约束，见 volume_cache_wiring.go）。
	// 未配置 cache_pools ⇒ install 为空操作（不触碰进程级全局，零回归）。
	cachePools, cacheErr := volumecache.Build(ctx, cfg, cfg.StorageRoot, log)
	if cacheErr != nil {
		log.Error("缓存池装配失败", "error", cacheErr)
		panic("缓存池装配失败: " + cacheErr.Error())
	}
	cachePools.Install()
	vs, err := assembleVolumes(cfg, log)
	if err != nil {
		cachePools.Disable()
		log.Error("卷集合装配失败", "error", err)
		panic("卷集合装配失败: " + err.Error())
	}
	cachePools.BindVolumeSet(vs)
	// 卷集合就绪 ⇒ 冷段归档装配（单一入口：解析目的地 + 配置校验 + 启动期归档一次）。
	coldVolSet = vs
	wireAuditColdArchive(cfg, vs, auditJournal, log)

	// U2：装配期注入卷视图装饰器（`VolumeView` 的唯一取卷入口）——本地卷也经同一
	// recipe（trusted.Guard(Wrap) + capacity）成为可信卷；staging 是 per-owner 瞬态，
	// 由消费方 `ApplyStagingQuota` 在取值时套（registry 不 import server，避免成环）。
	// 卷状态缓存（唯一装配点，设计 docs/archive/2026-10-28-volume-state-maintenance.md）：
	// 未启用 ⇒ nil（零回归）；启用 ⇒ 为非本地卷在**最外层**套「读缓存 + 写自动失效」。
	stateCache := newVolumeStateCache(cfg, vs, log)
	vs.SetVolumeViewDecorator(func(name string, use registry.ViewUse, raw syncpkg.FS) syncpkg.FS {
		switch use {
		case registry.ViewMeta:
			return trusted.Guard(raw)
		default: // ViewUser
			return wrapVolumeState(stateCache,
				name, use, trusted.Guard(trusted.Wrap(raw, trusted.Options{Logger: log})))
		}
	})

	// SLO 错误预算（配置驱动；空 objectives ⇒ nil，请求热路径零成本）。配置非法 ⇒ panic
	// 拒绝启动：与 assembleVolumes/volumecache.Build 同一策略（不允许「配了但永不生效」）。
	sloRegistry, sloErr := newSLORegistry(cfg)
	if sloErr != nil {
		log.Error("SLO 配置非法", "error", sloErr)
		panic("SLO 配置非法: " + sloErr.Error())
	}

	h := &Handlers{
		cfgPtr: opts.CfgPtr,
		// 集群协调面：配置指针与日志器在建 Handlers 时即注入（节点注册表随后
		// 由 SetNodeRegistry 补上；未启用集群时全部 no-op，单节点零回归）。
		clusterCoord:      &clustercoord.Service{},
		chunkRepair:       &chunkrepair.Service{},
		volumeInspect:     &volumeinspect.Service{},
		secretsView:       &secretsview.Service{},
		events:            &eventbus.Service{},
		credentials:       &credentials.Service{},
		backup:            &backupview.Service{},
		syncView:          &syncview.Service{},
		shareSvc:          &share.Service{},
		volumeSettings:    &volumesettings.Service{},
		versionSvc:        &versioning.Service{},
		volumeExport:      &volumeexport.Service{},
		userVolumeSvc:     &uservolume.Service{},
		version:           opts.Version,
		buildAt:           opts.BuildAt,
		logger:            log,
		auditLogger:       auditLogger,
		logManager:        mgr,
		metrics:           mx,
		rebalanceProg:     metrics.NewRebalanceProgress(),
		shareStore:        share.NewStore(log.With("component", "share")),
		routeTable:        opts.RouteTable,
		signalBroker:      signaling.NewSignalBroker(opts.RouteTable),
		hubPersist:        opts.HubPersist,
		hubID:             cfg.Hub.NodeID,
		removeMovedSource: opts.RemoveMovedSource, // 测试注入 opt；nil = 默认 storage.Root.Remove
		uploadingStop:     make(chan struct{}),
		noncePool:         sproxysig.NewNoncePool(),
		totpNoncePool:     newTotpNoncePool(nil),
		tracer:            opts.Tracer,
		auditSvc:          auditSvc,
		auditJournal:      auditJournal,
		notifyCenter:      notify.NewFromConfig(cfg.Notify, log),
		notifySvc:         &notify.Service{},
		uiPrefs:           &uiprefs.Service{},
		alertEngine:       alerts.NewFromConfig(cfg.Alerts, log),
		sloRegistry:       sloRegistry,
		// per-AK 失败锁定表（U4）：恒装配（登录端点存在即需；上限 + 惰性清理见
		// loginFailTracker 注释）。
		loginFailTracker: newLoginFailTracker(),
		totpPending:      totp.NewTable(nil),
		// 测试注入空 Ring 时的无认证调试兜底（一次性读取；生产走 cfg.AllowInsecureLoopback）。
		allowInsecureLoopback: opts.AllowInsecureLoopback,
		insecureLoopbackRole:  opts.InsecureLoopbackRole,
		quotaWaitTimeout:      opts.QuotaWaitTimeout,
		volSet:                vs,
		stateCache:            stateCache,
		cacheWiring:           cachePools,
		xferMetrics:           opts.XferMetrics,
		writeGuard:            opts.WriteGuard,
		urlResolver:           opts.URLResolver,
	}
	// **早期装 Root 变异观察者**：必须在 initStorageLayout 创建 anonymous 租户**之前**——
	// 租户子根只在创建时继承观察者，晚装会让已缓存子根永不发事件（见
	// volume_mutation_wiring.go 的两阶段说明）。真正的处理函数在 files.Service 装配后绑定。
	h.installLocalVolumeObservers()

	// 装配多租户存储布局 + 告警引擎（磁盘水位轮询 / 配额预警）。详细语义见
	// initStorageLayout。依赖 Handlers 字面量已注入 volSet/xferMetrics/writeGuard。
	h.initStorageLayout(vs, cfg, log)

	h.signalBroker.SetPersister(opts.HubPersist)

	// 分享链接持久化（§10-③）：分享是服务级资源（token 全局唯一、跨租户可访问），
	// 落盘到 anonymous 租户 meta/share（<默认卷根>/anonymous/meta/share/）。依赖
	// anonymous 租户已预建（上面 tenantFor(anonymousOwner) 检查通过 ⇒ meta 桶存在）。
	// 集群模式切 StateStore 后端（statestore.md §5.2）。详细语义见 initSharePersist。
	h.initSharePersist(opts, cfg, log)

	// 凭据装配（凭据 store 化）：SproxySig 权威表 = Ring。
	//   - opts.CredentialRing 显式注入（测试 / cmd 装配）优先；
	//   - 否则从 opts.CredentialStore 载入快照重建；
	//   - **U3 零凭据启动**——store 为空不再生成首启 anonymous 凭据，系统以零凭据
	//     等待注册：register 公开端点是唯一用户入口，首个经回环注册的用户由
	//     AddRegistration 原子授 admin（DEC-F/D2）。空 store 时 bootstrapCredentials
	//     记启动日志提示「首次注册经回环，将成为 admin」（S2）。
	// storer 归一（typed-nil → nil）在 bootstrapCredentials 内完成（见 normalizeStorer）。
	h.bootstrapCredentials(opts)

	// 凭据自动轮换周期 goroutine、认证链装配（DEC-C）、外部认证（OIDC/LDAP）登录面、
	// 信令收件箱恢复、路由表快照持久化回调。详细语义见 initAuthAndRestore。
	// 依赖 bootstrapCredentials 已装配 credentialRing。
	h.initAuthAndRestore(opts, cfg, log)

	// 统一任务调度器装配：uploading 清理 / share-cleanup / trash-gc / version-gc /
	// checksum-verify 周期任务 + 计量报告 + 搜索索引快照 + 卷镜像 + 冷热分层 +
	// 卷级保留期清理 goroutine。详细语义见 initSchedulerTasks。
	h.initSchedulerTasks(cfg, log)
	// 初始化 StorageManager 和 CloudDownloadManager。详细语义见 initStorageManagers。
	h.initStorageManagers(vs, cfg, log, opts)

	// M3：统一恢复协调器 = **启动恢复的唯一编排点**。放在存储/云下载等子系统装配**之后**
	// （legacy 恢复需要看到已就绪的 manager；此处仍属单线程装配期 ⇒ 无数据竞争）。
	// 顺序：legacy 先（子系统资源就绪）→ 再 WAL 作用域重放。
	// legacy 集合 = 云任务 + 容量账本（本地热账本启动重建，2026-10-22）+ 上传内核续传（G1：只登记
	// 待续传会话，不触发网络请求 —— 真正续传在下次上传同一文件时由 uploadcore.ResumeScope 完成）
	// + 缓存 awaiting_upload 补传（任务 14：补传经完整卷视图，uploader/Stat 由装配层注入）。
	uploadSink := newUploadResumeSink(log)
	legacies := append(cloudLegacies(h), ledgerLegacies(h)...)
	legacies = append(legacies, uploadLegacies(h, uploadSink)...)
	legacies = append(legacies, cachePools.CacheRecoverLegacies(cachePools.VerifyViewsSnapshot())...)
	// **周期补传**（2026-12-04 用户裁定）：启动补传只跑一轮，远端瞬时写失败后若长期不重启，
	// `awaiting_upload` 条目会一直滞留（本地占空间、远端缺数据）。周期任务与启动恢复
	// **共用** `cacheRecoverManagers`，无第二套构造。
	registerCacheRecoverTask(h, cachePools, log)
	if coord := setupRecovery(auditSvc, log, nil, legacies); coord != nil {
		// **同步**执行：与「云任务构造期恢复」的既有语义一致（恢复完成再对外服务），
		// 且不留下跨生命周期的后台 goroutine（否则 Close 后仍可能持有存储文件句柄 ✗——
		// 实测会让测试/运维的目录清理失败）。runStartupRecovery 内以 startupRecoveryTimeout 兜底。
		runStartupRecovery(context.Background(), coord, log)
	}

	// 本地路由子 mux（无 authMiddleware，隧道密钥已提供认证）
	localMux := http.NewServeMux()

	// 数据面（文件域/运维域/云任务/同步/Hub/凭据/外部认证）的双 mux 注册：
	// 200 行注册段已移到 routes_dataplane.go（顺序约束见该文件头注释）。
	registerDataPlaneRoutes(h, srvMux, localMux, opts, cfg, log)

	// 公开端点（健康检查/metrics/隧道/DAV/S3/Web UI）：见 routes_public.go。
	registerPublicRoutes(h, srvMux, localMux, cfg, log)

	// 文件面 srvMux 也走 gzip（roadmap P2 残余：Accept-Encoding 协商 + Content-Type
	// 白名单自动压缩；apiHandler 已有，srvMux 的文件下载/列表响应同样受益）。
	// 集群写面门（roadmap 12.1-2）：writeGuard 非 nil 时**外层 srvMux 同样受门**
	// （cloud/config/sync/credentials 等非文件组写路由在此层）——apiHandler 只覆盖
	// 隧道内层，外层必须独立挂 writeGuardMiddleware。
	// 链序（由外到内）：metrics → requestLog → gzip → **auditVolume**（先把卷维度绑进 ctx，
	// 保证内层审计中间件与业务 handler 都能读到）→ audit（传输兜底）→ writeGuard → 路由。
	// recover 必须最外层：panic 时它先记日志 + 5xx 指标 + 回 500，再把控制权交回
	// metricsMiddleware 的 deferred 记账（否则外层因 panic 直接跳过，/metrics 里
	// 看不到这次 5xx —— 2026-12 实测缺陷）。
	h.handler = h.recoverMiddleware(h.metricsMiddleware(h.requestLogMiddleware(GzipMiddleware(log.With("component", "gzip"))(
		h.auditVolumeMiddleware(h.auditMiddleware(h.writeGuardMiddleware(srvMux, srvMux)))))))

	// 缓存淘汰的「源可达性」判定：此时路由/解析器装配已完成，可安全注入。
	// 只在**淘汰候选排序**里用（不可达优先），不参与读写语义；解析器未装配 ⇒ 判定恒真。
	// 见 cache_reachability.go 与 docs/designs/2026-12-04-cache-unresolved-origin-and-convergence.md。
	h.cacheWiring.InstallCacheReachability()
	// 缓存域的跨域能力（角色/归属/ACL/审计/设置持久化）：必须在路由可访问前注入。
	// 不注入时 `/api/cache/pools/{name}/entries|files` 对所有人 403（含 admin）——
	// 详见 wireCacheDeps 注释。
	wireCacheDeps(h)

	// 集群协调面：配置指针 + 日志器（节点注册表已由 SetNodeRegistry 注入）。
	h.clusterCoord.SetConfig(h.cfgPtr)
	h.clusterCoord.SetLogger(h.logger)
	// 缺失分块修复面：卷集合 + 配置 + 事项中心 + 审计/归属解析。
	h.chunkRepair.SetVolSet(h.volSet)
	h.chunkRepair.SetConfig(h.cfgPtr)
	h.chunkRepair.SetIssueCenter(h.issueCenter)
	h.chunkRepair.SetOwnerResolver(ownerFromRequest, normalizeOwner)
	// 通知中心 HTTP 面：中心 + 配置读取 + 日志 + 审计映射。
	h.notifySvc.SetCenter(h.notifyCenter)
	h.notifySvc.SetConfigGetter(func() *config.Config { return h.cfgPtr.Load() })
	h.notifySvc.SetLogger(h.logger)
	h.notifySvc.SetEventSink(func(c context.Context, evt notify.Record) {
		h.RecordAudit(c, AuditEvent{
			Action: evt.Action, Volume: evt.Volume, ObjectType: evt.ObjectType,
			Object: evt.Object, Result: evt.Result, Detail: evt.Detail,
		})
	})
	// 凭据运维面：Ring + store + 配置 + 请求身份 + 日志 + 审计映射。
	h.credentials.SetRingStore(h.credentialRing, h.credentialStore)
	h.credentials.SetConfigGetter(func() *config.Config { return h.cfgPtr.Load() })
	h.credentials.SetEventSink(func(c context.Context, evt credentials.AuditRecord) {
		h.RecordAudit(c, AuditEvent{
			Action: evt.Action, Volume: evt.Volume, ObjectType: evt.ObjectType,
			Object: evt.Object, Result: evt.Result, Detail: evt.Detail,
		})
	})
	h.wireBackup()
	h.wireSyncView()
	h.wireShare()
	h.wireVolumeSettings()
	h.wireVersioning()
	h.wireVolumeExport()
	h.wireUserVolumeSvc()
	// 存储审查面：卷集合（惰性）+ 归属解析 + 日志（trace 缓存随包走）。
	h.volumeInspect.SetVolSet(func() *registry.Set { return h.volSet })
	h.volumeInspect.SetOwnerResolver(ownerFromRequest, normalizeOwner)
	h.volumeInspect.SetLogger(h.logger)
	// 页面配置面：租户解析 + 归属解析 + 审计映射。
	h.uiPrefs.SetTenantResolver(tenantResolver(h))
	h.uiPrefs.SetOwnerResolver(ownerFromRequest, normalizeOwner)
	h.uiPrefs.SetEventSink(func(c context.Context, evt uiprefs.Event) {
		h.RecordAudit(c, AuditEvent{
			Action: evt.Action, Volume: evt.Volume, ObjectType: evt.ObjectType,
			Object: evt.Object, Result: evt.Result, Detail: evt.Detail,
		})
	})
	h.chunkRepair.SetEventSink(func(c context.Context, evt chunkrepair.Event) {
		h.RecordAudit(c, AuditEvent{
			Action: evt.Action, Volume: evt.Volume, ObjectType: evt.ObjectType,
			Object: evt.Object, Result: evt.Result, Detail: evt.Detail,
		})
	})

	return h
}

// matchedPattern 返回请求在 next mux 上的**已匹配模式**（形如 "POST /upload"）。
//
// 为什么不能直接用 r.Pattern：包住 mux 的中间件在 mux 匹配**之前**执行，此时
// r.Pattern 仍为空（它由 ServeMux 在调用 handler 时写入）。`mux.Handler(r)` 只做
// 匹配、不执行 handler，因此能在中间件层拿到同一个模式串——查表的键与注册键同构。
// 非 mux（测试替身/自定义 handler）回落 r.Pattern（可能为空 = 视为未声明）。
func matchedPattern(mux *http.ServeMux, r *http.Request) string {
	if mux != nil {
		if _, pattern := mux.Handler(r); pattern != "" {
			return pattern
		}
	}
	return r.Pattern
}

// authorizeTunnelFileClass 按声明分类对隧道内层文件域请求收口角色门禁。
// 返回 false 表示已写回错误响应（调用方直接返回）。
//
// principal 为 nil（xfer 直连，无外层身份）时放行——xfer 会话由握手密钥 /
// Ed25519 pinning 闭合身份（见 localMuxGate 的说明）。
func authorizeTunnelFileClass(w http.ResponseWriter, r *http.Request, class router.Class) bool {
	p := authn.PrincipalFrom(r.Context())
	if p == nil {
		return true
	}
	minRole := string(accesskey.RoleUser)
	if class == router.ClassReader {
		minRole = string(accesskey.RoleReader)
	}
	if err := requireRole(p, minRole); err != nil {
		status := http.StatusForbidden
		if errors.Is(err, errUnauthorized) {
			status = http.StatusUnauthorized
		}
		http.Error(w, err.Error(), status)
		return false
	}
	return true
}

// localMuxGate 包装隧道内层 localMux（含传统 POST /tunnel 与 xfer 直连两路径共用的
// apiHandler 链）：对「文件域路由」按**声明分类**收口角色门禁。
//
// 分类来源是 `route_class_index.go` 的查表（键 = ServeMux 已匹配模式 `r.Pattern`），
// 不再用请求路径重新推导字符串白名单——那套写法曾把「模式串 vs 具体路径」的歧义变成
// **静默越权**（漏列 ⇒ 判为非文件组 ⇒ 完全不做角色检查）。
func (h *Handlers) localMuxGate(mux *http.ServeMux, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		class, declared := fileDomainClass(matchedPattern(mux, r))
		if !declared || (class != router.ClassUser && class != router.ClassReader) {
			// 非文件域（cloud/credentials/audit/stats/config/hub/信令…）：
			// 保持既有裸注册（隧道加密即认证 / 免身份语义）。
			next.ServeHTTP(w, r)
			return
		}
		// 文件域：principal 非 nil（传统隧道路径外层已认证）才收口；nil（xfer
		// 直连，无外层身份）跳过——xfer 会话由握手密钥 / Ed25519 pinning 闭合身份。
		// 前提：HubXferKey 候选必须是 user/admin 凭据（node AK 不应进入 xfer 握手
		// 密钥候选集——若 node 凭据排序在前，xfer 面会对该 node 开放文件面），见
		// task-3-report.md「隧道内层门禁收口说明」。
		if !authorizeTunnelFileClass(w, r, class) {
			return
		}
		next.ServeHTTP(w, r)
	})
}

// writeGuardMiddleware 是集群写面门（roadmap 12.1-2 只读副本接入）：writeGuard 非 nil
// 时，写面路由前置 Authorize()——非主节点（replica/follower）ErrNotLeader → 503；nil =
// 单节点零回归（写面全放行）。判定口诀（设计 cluster-readonly-replica.md §2.2）：路由
// 语义「改状态（文件/meta/配置）」→ 设门；「只读状态」→ 不设门。
//
// 文件写子组按**声明分类**判定（表驱动，与 fileRoute 同源）；非文件组写面见
// isWriteFaceRoute 的清单（PUT /api/config、凭据/cloud/sync/volumes 写族、notify test、
// ai purge、verify、S3 写）。
func (h *Handlers) writeGuardMiddleware(mux *http.ServeMux, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.writeGuard == nil {
			next.ServeHTTP(w, r)
			return
		}
		if !isWriteFaceRoute(r.Method, matchedPattern(mux, r)) {
			next.ServeHTTP(w, r)
			return
		}
		if err := h.writeGuard.Authorize(); err != nil {
			if errors.Is(err, leader.ErrNotLeader) {
				http.Error(w, "cluster: 当前节点非写面主节点（只读副本）", http.StatusServiceUnavailable)
				return
			}
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// isWriteFaceRoute 判定路由是否属于写面（集群只读副本的写门）。
//
// 判据来自**声明表**（`mutatingPatterns`，见 route_class_index.go）：文件域/分享由
// ClassUser 派生，其余域在表里显式 `Mutating: true`。不再维护第二份路径清单——
// 那套清单漏改的后果是只读副本上仍可写入（副本与主分叉）。
//
// 特例：S3 兼容网关是 `/s3/` 子树挂载（不是一条 Route 声明），其写方法在此显式判定。
//
// pattern 传 ServeMux 已匹配模式（`mux.Handler(r)`）；兼容测试传入的纯路径（自动补方法前缀）。
func isWriteFaceRoute(method, pattern string) bool {
	full := pattern
	if !strings.HasPrefix(full, method+" ") {
		full = method + " " + pattern
	}
	if mut, ok := declaredMutating(full); ok {
		return mut
	}
	// S3 子树挂载：非 GET/HEAD 即写（P1：原先不在写面集合，副本可经 /s3/ 写入）。
	path := strings.TrimPrefix(full, method+" ")
	if strings.HasPrefix(path, "/s3/") && method != http.MethodGet && method != http.MethodHead {
		return true
	}
	return false
}

// fileRoute 包装文件操作**写**子组路由：authMiddleware 认证 + requireRole(user)
// 门禁（DEC-C，写面 zero-regression——与 RBAC 细分前完全一致）。认证面插件化后，
// 文件操作路由组要求 Role∈{user,admin}（minRole=user；R3-M4：空 Role 归一 user
// 放行）。未认证且非回环直通（principal==nil）→ 401；角色不足 → 403。
//
// 分类判定 = `route_class_index.go` 的查表（键为 `r.Pattern`）：未声明或分类不是
// ClassUser 一律 500 + Error 日志（fail-closed）——防止包装器被误用于非文件写子组，
// 或分类声明被改错却静默降低鉴权。非文件组路由继续用 authMiddleware。
func (h *Handlers) fileRoute(handler http.HandlerFunc) http.HandlerFunc {
	return h.authMiddleware(func(w http.ResponseWriter, r *http.Request) {
		if class, ok := fileDomainClass(r.Pattern); !ok || class != router.ClassUser {
			// fail-closed：本包装被错误用于非文件写子组路径（如未来把 cloud 路由误挂
			// fileRoute），显式拒绝并留痕，避免「看似受门禁实则裸放」的静默态。
			h.logger.Error("fileRoute 用于未列入文件组的路径（接线错误）", "method", r.Method, "path", r.URL.Path)
			http.Error(w, "internal: route not in file group", http.StatusInternalServerError)
			return
		}
		if err := requireRole(authn.PrincipalFrom(r.Context()), string(accesskey.RoleUser)); err != nil {
			status := http.StatusForbidden
			if errors.Is(err, errUnauthorized) {
				status = http.StatusUnauthorized
			}
			http.Error(w, err.Error(), status)
			return
		}
		handler(w, r)
	})
}

// fileRouteRead 是只读子组路由包装（RBAC 细分 11.5-①）：authMiddleware +
// requireRole(reader) 门禁（Role∈{reader,user,admin}）。与 fileRoute 仅差 minRole
// 与「非只读路径 fail-closed」；写路由保持 fileRoute（user/admin，零回归）。
func (h *Handlers) fileRouteRead(handler http.HandlerFunc) http.HandlerFunc {
	return h.authMiddleware(func(w http.ResponseWriter, r *http.Request) {
		if class, ok := fileDomainClass(r.Pattern); !ok || class != router.ClassReader {
			h.logger.Error("fileRouteRead 用于非文件只读子组的路径（接线错误）", "method", r.Method, "path", r.URL.Path)
			http.Error(w, "internal: route not in file group", http.StatusInternalServerError)
			return
		}
		if err := requireRole(authn.PrincipalFrom(r.Context()), string(accesskey.RoleReader)); err != nil {
			status := http.StatusForbidden
			if errors.Is(err, errUnauthorized) {
				status = http.StatusUnauthorized
			}
			http.Error(w, err.Error(), status)
			return
		}
		handler(w, r)
	})
}

// bindHandler 是「H 已是装配层 http.HandlerFunc」的路由组的 bind 参数（恒等映射）。
// 与 cloudtasks 的方法表达式不同，这些包的 handler 全在装配层（含 ctx→actor 闭包），
// 故经 Endpoints 绑定后无需再转换。
func bindHandler(fn http.HandlerFunc) http.HandlerFunc { return fn }

// guardWrapper 把 Guard 记号映射为**附加入口控制**（限流器 [+ 主 mux 的 IP 门]）。
//
// Guard 与 Class 的分工：Class 决定基础鉴权（auth/user/reader/public/tunnel），
// Guard 决定同一分类内的额外策略（如三个公开凭据入口各自的限流器）。
// 未知记号或未初始化的限流器**一律 panic**（fail-closed：不允许静默裸放公开入口）。
func (h *Handlers) guardWrapper(c router.Class, guard string) func(http.HandlerFunc) http.HandlerFunc {
	var limiter *ratelimit.RateLimiter
	switch guard {
	case guardCredentialRegister:
		limiter = h.registerLimiter
	case guardCredentialNonce:
		limiter = h.totpLimiter
	case guardCredentialLogin:
		limiter = h.loginLimiter
	default:
		panic("router: 未知 Guard " + guard + "（未在装配层定义）")
	}
	if limiter == nil {
		// 装配顺序错误（先注册后初始化）会让方法值捕获 nil 指针，请求期 panic 断连
		// ——隧道模式的三条公开凭据入口曾因此完全不可用。
		panic("router: Guard " + guard + " 的限流器未初始化（注册必须在限流器创建之后）")
	}
	return func(next http.HandlerFunc) http.HandlerFunc {
		mw := limiter.Middleware(next)
		if c == router.ClassPublic {
			// 白名单部署要求所有公开入口一致：主 mux 面额外挂 IP 门。
			mw = h.ipGate(mw)
		}
		return mw.ServeHTTP
	}
}

// routeWrapper 把路由分类映射为装配层的包装器（供 router.Register 使用）。
//
// **分类 → 包装策略的唯一定义处**：子包只声明分类，不能自带包装器，因此「是否鉴权、
// 走哪条角色门」的安全决定始终留在装配层。未列出的分类直接 panic（fail-closed）——
// 新增分类必须显式决定其包装策略，不允许静默裸注册。
func (h *Handlers) routeWrapper(c router.Class, guard string) func(http.HandlerFunc) http.HandlerFunc {
	if guard != "" {
		return h.guardWrapper(c, guard)
	}
	switch c {
	case router.ClassAuth:
		return h.authMiddleware
	case router.ClassUser:
		return h.fileRoute
	case router.ClassReader:
		return h.fileRouteRead
	case router.ClassPublic:
		return nil // 公开端裸注册（handler 内自带门禁，如 feed_token / 公开订阅源）
	case router.ClassTunnel:
		return nil // 隧道内层裸注册（隧道加密即认证，与既有 localMux 语义一致）
	}
	panic("router: 分类 " + string(c) + " 未在装配层定义包装策略")
}
