// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// routes_dataplane.go 是 `RegisterRoutes` 的**数据面双 mux 路由注册**段
// （原 430 行函数的中间 200 行）。
//
// 拆分边界是**语义**的，不是行数的：
//   - 本段：文件域 / 运维域 / 云任务 / 同步 / Hub / 凭据 / 外部认证的**双 mux 注册**；
//   - `routes_public.go`：健康检查、/metrics、/tunnel、DAV、S3、Web UI 等**单 mux 端点**；
//   - `RegisterRoutes` 本体：只留装配前（卷/审计/缓存/Handlers）与装配后（中间件链）的编排。
//
// ## 顺序约束（拆分时最容易破坏、且编译器抓不到）
//
//  1. **限流器必须在 `credentialRoutes()` 注册之前创建**。方法值会捕获 nil 指针 ⇒
//     隧道内层请求在运行期 panic（历史真实故障：客户端只见 EOF）。本函数把限流器
//     创建与凭据注册放在同一段并保持原顺序。
//  2. `buildTunnelHandlers` 必须在文件域路由之前（它装配 localMux 的中间件链）。
//  3. `registerHubRoutes` 依赖 `opts.RouteTable`/`cfg.Hub`，位置不变（在 ops 之后）。
//
// 行为锁：`routes_golden_test.go` 对 319 条路由做「TSV 静态比对 + srvMux 运行期探测」，
// 拆文件后任何一条漏注册都会红（变异验证过：删 `GET /livez` ⇒ 红）。

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/trash"

	"github.com/cocomhub/sproxy/pkg/server/issues"

	"github.com/cocomhub/sproxy/pkg/server/ai"
	"github.com/cocomhub/sproxy/pkg/server/archive"
	"github.com/cocomhub/sproxy/pkg/server/auditview"
	"github.com/cocomhub/sproxy/pkg/server/cloudtasks"
	"github.com/cocomhub/sproxy/pkg/server/configview"
	"github.com/cocomhub/sproxy/pkg/server/dedupview"
	"github.com/cocomhub/sproxy/pkg/server/externalsource"
	"github.com/cocomhub/sproxy/pkg/server/fileops"
	"github.com/cocomhub/sproxy/pkg/server/filesmeta"
	"github.com/cocomhub/sproxy/pkg/server/notify"
	"github.com/cocomhub/sproxy/pkg/server/ops"
	"github.com/cocomhub/sproxy/pkg/server/ratelimit"
	"github.com/cocomhub/sproxy/pkg/server/router"
	"github.com/cocomhub/sproxy/pkg/server/share"
	"github.com/cocomhub/sproxy/pkg/server/verify"
)

// registerDataPlaneRoutes 把数据面路由注册到两个 mux。
//
// srvMux = 主 mux（authMiddleware / SproxySig 验签），localMux = 隧道内层（隧道加密即认证）。
// 两个 mux 由调用方创建并传入（本函数不新建，避免注册落到被丢弃的实例上）。
func registerDataPlaneRoutes(h *Handlers, srvMux, localMux *http.ServeMux, opts RegisterRoutesOpts, cfg *Config, log *slog.Logger) {
	// hz 是「方法表达式 → http.HandlerFunc」的统一适配器（把当前 h 绑进去）。
	// 此前 5 处各写一遍同样的闭包，收敛成一处。
	hz := func(fn func(*Handlers, http.ResponseWriter, *http.Request)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { fn(h, w, r) }
	}

	// 已上传文件的元数据补录（方案②：旁路 Extra 更新，读-校验-合并-写 sidecar）。

	// 回收站（roadmap P2）：列表/恢复/清空（隧道内层裸注册同版本管理）。
	// 回收站 API：单一声明点见 routes_trash.go（3 条 × 2 个 mux → 一份表）。
	h.ensureTrashService()
	router.Register(srvMux, localMux, trash.RoutePrefix, h.trashSvc.Routes(),
		func(fn http.HandlerFunc) http.HandlerFunc { return fn },
		h.routeWrapper)
	// 以下各域路由的**单一声明点**（本函数只做一次 `router.Register` 到两个 mux）：
	//   `routes_files.go`（upload/download/files/volumes/secrets/backends/versions/tags/
	//   batch/archive/search/du/quota）、`routes_ops.go`（审计/集群/配置/统计/用量/mesh/
	//   checksum/解析/事件流/冷段）、`routes_sync.go`、`routes_credentials.go`、
	//   `routes_trash.go`。每个域的两端分类（Server / Local）随表一起声明 —— 不在本文件
	//   重述，避免注释与实际注册点脱节。
	//
	// 文件域路由（upload/download/files/volumes/…）：**单一声明点**见 routes_files.go；
	// 此处一次注册到两个 mux——Server 侧按分类取 fileRoute/fileRouteRead，Local 侧为
	// ClassTunnel（裸注册，角色门由 localMuxGate 收口）。此前 45 条路由 × 2 个 mux = 90 处手工配对。
	router.Register(srvMux, localMux, filesRoutePrefix, fileDomainRoutes(),
		hz,
		h.routeWrapper)
	// 文件操作 HTTP 面（上传/删除/重命名/建删目录/列表/搜索/标签/批量）：单一声明点是
	// `pkg/server/fileops`（Phase 6 判据 52：域自带 Routes()）。本处只做注册 + 分类映射。
	router.Register(srvMux, localMux, fileops.RoutePrefix, h.ensureFileopsService().Routes(),
		bindHandler, h.routeWrapper)
	// 通用 URL 解析（/api/resolve）：单一声明点是 `pkg/server/externalsource`。
	router.Register(srvMux, localMux, externalsource.RoutePrefix, h.ensureExternalSourceService().Routes(),
		bindHandler, h.routeWrapper)
	// 文件自定义元数据（extra）读写：单一声明点是 `pkg/server/filesmeta`。
	router.Register(srvMux, localMux, filesmeta.RoutePrefix, h.filesMetaSvc().Routes(),
		bindHandler, h.routeWrapper)
	// 跨卷配额视图（/api/quota）：单一声明点是 `pkg/server/ops`（Phase 6 归域）。
	router.Register(srvMux, localMux, ops.RoutePrefix, h.quotaView().Routes(),
		bindHandler, h.routeWrapper)
	router.Register(srvMux, localMux, ops.RoutePrefix, h.duView().Routes(),
		bindHandler, h.routeWrapper)
	router.Register(srvMux, localMux, ops.RoutePrefix, h.usageReport().Routes(),
		bindHandler, h.routeWrapper)
	router.Register(srvMux, localMux, ops.RoutePrefix, h.statsView().Routes(),
		bindHandler, h.routeWrapper)
	// 运行时配置（/api/config）：单一声明点是 `pkg/server/configview`。
	router.Register(srvMux, localMux, configview.RoutePrefix, h.configView().Routes(),
		bindHandler, h.routeWrapper)
	// 归档打包（/api/archive、/api/archive-dir）：单一声明点是 `pkg/server/archive`。
	router.Register(srvMux, localMux, archive.RoutePrefix, h.archiveSvc().Routes(),
		bindHandler, h.routeWrapper)
	// 审计读面（/api/audit /export /cold/seg）：单一声明点是 `pkg/server/auditview`。
	router.Register(srvMux, localMux, auditview.RoutePrefix, h.auditView().Routes(),
		bindHandler, h.routeWrapper)
	// 重复文件报告（/api/dedup/report）：单一声明点是 `pkg/server/dedupview`。
	router.Register(srvMux, localMux, dedupview.RoutePrefix, h.dedupView().Routes(),
		bindHandler, h.routeWrapper)

	router.Register(srvMux, localMux, notify.RoutePrefix, notify.Routes(h.notifySvc.Endpoints()),
		bindHandler, h.routeWrapper)

	// AI 文件洞察端点（roadmap 11.9-⑤；未装配（ai.insight.enabled=false）→ 400 零回归）：
	// 路由表由 pkg/server/ai 声明。summarize/tag 需要 ctx→owner 派生与 aiInsight
	// 装配态，闭包构造留在装配层，经 Endpoints 绑定；外部面 quota/privacy 为 public、
	// summarize/tag 不注册（ClassNone），隧道内层全部 tunnel。
	router.Register(srvMux, localMux, ai.RoutePrefix, ai.Routes(h.aiHTTP().Endpoints()),
		bindHandler, h.routeWrapper)
	// 分块上传/下载路由（本地）

	// 隧道内层中间件链（gzip + 速率限制 + CORS + localMuxGate 角色门禁 +
	// writeGuard 写面门 + requestLog 追踪）与 tunnelHandler/localHandler 装配。
	// 详细语义见 buildTunnelHandlers。
	h.buildTunnelHandlers(localMux, cfg, log)

	// 文件操作路由组（DEC-C）：authMiddleware + requireRole 门禁
	// （upload/download/delete/rename/list/stat/mkdir/rmdir/search/batch/chunk/
	// archive/versions/share…）。RBAC 细分（11.5-①）：只读子组（声明分类
	// ClassReader）走 fileRouteRead = requireRole(reader)
	// （Role∈{reader,user,admin}）；写子组保持 fileRoute = requireRole(user)
	// （Role∈{user,admin}，一字不改零回归）。
	// 全仓 checksum 巡检（roadmap 11.3-⑩）：POST /api/verify 是运维审计面，走
	// authMiddleware（SproxySig 验签）即可——与 /api/stats 同模式，不做文件组门禁
	// （巡检读全卷台账+重算，非 per-file 用户面）。路由表由 pkg/server/verify 声明。
	router.Register(srvMux, localMux, verify.RoutePrefix, h.verifyService().Routes(),
		bindHandler, h.routeWrapper)
	// **待处理事项运维面**（用户裁定 2026-11-10）：`GET /api/issues`（列表，含详细失败原因）、
	// `GET /api/issues/detail`、`POST /api/issues/resolve`（人工处置闭环，记录说明供审计）、
	// `POST /api/issues/scan`（立即触发存储审查）。分类 auth（已认证的运维面，同 /api/verify）。
	if h.issuesAPI == nil {
		h.issuesAPI = issues.NewIssuesAPI(nil) // center 由装配根在卷装配完成后注入（见 SetIssueCenter）
	}
	router.Register(srvMux, localMux, issues.RoutePrefix, h.issuesAPI.Routes(), bindHandler, h.routeWrapper)
	// 卷/备份/用户卷/配额/backend/secret/计量/mesh 视图等路由：**单一声明点**见
	// `routes_files.go`（按分类取 fileRoute / fileRouteRead）与 `routes_ops.go`（运维面）。
	// 此处不再重述各域语义（历史注释已与实际注册点脱节）。

	// 公网分发端点：独立前缀（/s）、仅主 mux、public 裸注册，**不属分享管理组**
	// （share.RoutePrefix 为 /api），故留在装配层注册。
	srvMux.HandleFunc("GET /s/{token}", h.shareSvc.HandleAccess)

	// 分享管理 API：路由表由 pkg/server/share 声明（前缀 + 相对路径 + 两端分类）。
	// 主 mux 走文件组角色门（创建/撤销 = 写子组 user，列表 = 只读子组 reader）；
	// 隧道内层三条均 tunnel（隧道加密即认证，裸注册）。
	router.Register(srvMux, localMux, share.RoutePrefix, share.Routes(share.Endpoints{
		Create: h.shareSvc.HandleCreate,
		List:   h.shareSvc.HandleList,
		Revoke: h.shareSvc.HandleRevoke,
	}), bindHandler, h.routeWrapper)

	// 云任务 CRUD（P1-c S2a）已迁入 pkg/server/cloudtasks：HTTP 面在包内自洽，owner
	// （任务归属与可见性）由 cloudTaskHandler 在装配层从认证上下文解析后显式传入
	// （authn.ActorFrom 的 ctx key 是装配层私有，core 不得持有 ctx→actor 键）。
	cloudTasks := h.cloudTaskService()

	// 云端下载/归档 API：路由表由 pkg/server/cloudtasks 声明（前缀 + 相对路径 + 两端分类），
	// 这里只提供 handler 绑定与「分类 → 包装器」映射；双 mux 一次注册，不会漏掉另一半。
	router.Register(srvMux, localMux, cloudtasks.RoutePrefix, cloudtasks.Routes(),
		func(fn cloudtasks.Handler) http.HandlerFunc {
			// 方法表达式适配：Service 实例在装配期已固定（单实例语义见 cloudTaskService）。
			return h.cloudTaskHandler(func(w http.ResponseWriter, r *http.Request, owner string) {
				fn(cloudTasks, w, r, owner)
			})
		},
		h.routeWrapper,
	)

	// 文件同步 API：单一声明点见 routes_sync.go（9 条路由 × 2 个 mux → 一份表）。
	// Server=auth（SproxySig 验签）/ Local=tunnel（隧道加密即认证）；syncMgr 未装配时
	// handler 返回 400。
	router.Register(srvMux, localMux, syncRoutePrefix, syncRoutes(),
		hz,
		h.routeWrapper)

	// 运维/管理面（审计/集群/配置/统计/用量/mesh/备份/checksum/解析/事件流）：
	// 单一声明点见 routes_ops.go（27 处手工注册 → 一份表 + 一次注册）。
	router.Register(srvMux, localMux, opsRoutePrefix, opsRoutes(),
		hz,
		h.routeWrapper)
	// mesh 视图（P2 收尾下放至 pkg/server/meshapi）：/api/mesh/status、/api/mesh/acl。
	h.registerMeshRoutes(srvMux, localMux, func(fn http.HandlerFunc) http.HandlerFunc { return fn })

	// Hub 中继管理 API（需鉴权）：中继流 / WebRTC 信令 / 节点与统计 / 联邦端点，
	// 以及隧道内层用户面裸注册。详细语义见 registerHubRoutes。
	registerHubRoutes(h, srvMux, localMux, opts, cfg, log)

	// 审计查看 / 文件变更事件流 / 审计导出 / 冷段区间读等运维面路由：**单一声明点**见
	// `routes_ops.go`（各条的两端分类随表声明：主 mux 经 authMiddleware；隧道内层裸注册，
	// 加密即认证）。本函数不再重述（历史注释与本处已无对应代码）。

	// 凭据 API：单一声明点见 routes_credentials.go（10 条 × 2 个 mux → 一份表）。
	//
	// 三条公开入口（register/nonce/login）各自独立限流器（login 与 nonce 隔离配额：
	// nonce 是预注册前的低频步骤，登录是高频爆破面）。**限流器必须在注册之前创建**——
	// 此前 localMux 侧先注册、后初始化，方法值捕获 nil 指针 ⇒ 隧道模式下请求 panic
	// 断连（客户端只见 EOF）。guardWrapper 对未初始化限流器 fail-closed panic，把顺序
	// 错误暴露在启动期而不是运行期。
	h.registerLimiter = ratelimit.NewRateLimiter(5, time.Minute, log.With("component", "register_limiter"))
	totpPerMin := 10
	if opts.TotpRateLimit > 0 {
		totpPerMin = opts.TotpRateLimit
	}
	h.totpLimiter = ratelimit.NewRateLimiter(totpPerMin, time.Minute, log.With("component", "totp_limiter"))
	loginPerMin := 10
	if opts.LoginRateLimit > 0 {
		loginPerMin = opts.LoginRateLimit
	}
	h.loginLimiter = ratelimit.NewRateLimiter(loginPerMin, time.Minute, log.With("component", "login_limiter"))
	router.Register(srvMux, localMux, credentialRoutePrefix, credentialRoutes(),
		hz,
		h.routeWrapper)
	// 外部认证（OIDC/LDAP，roadmap 11.7-⑥）登录面是**动态**路由（随配置生成），
	// 无法进静态表：主 mux 公开注册 + ipGate，隧道内层裸注册（与凭据登录同模式）。
	for _, extRoute := range h.externalAuthRoutes {
		srvMux.Handle(extRoute.Method+" "+extRoute.Pattern, h.ipGate(extRoute.Handler))
		localMux.Handle(extRoute.Method+" "+extRoute.Pattern, extRoute.Handler)
	}
}
