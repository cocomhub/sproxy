# `pkg/server` 装配根瘦身（Server 域下放）设计与分期

> 状态：方案（待实施）· 2026-12-05
> 相关：`docs/architecture.md` §作用域分层（Assembly / Server / Global）、R2/R6 门禁、`pkg/server/router`

## 1. 为什么做

`pkg/server` 根包（装配根）当前规模：

| 指标 | 数值 |
|---|---|
| 顶层非测试文件 | **153** |
| 顶层测试文件 | **381** |
| 非测试代码行数 | **38,746** |
| `func (h *Handlers)` 方法 | **630** |
| `deps.go` 聚合字段 | **114**（13 个 `xxxDeps` 分组） |
| 已有下放子包 | **22**（`share`/`cloudtasks`/`verify`/`router`/`ai`/`notify`/…） |

**代价**（可度量）：

- **`make lint` 单包耗时最长**（该包 500+ 文件需全包类型检查；`--new-from-rev` 只是过滤报告、不减少分析）；
- `go test ./pkg/server/` 单次 **40~50s**（全包编译 + 串行用例）；
- **新人理解成本**：630 个方法平铺在同一包，域的边界只靠文件名约定；
- **改动爆炸半径不可见**：任何一处改 `Handlers` 字段，全包 500+ 文件参与重编译。

而**机制早已就绪**（这不是引入新架构，是搬完剩下的）：

- `pkg/server/router` 提供 `Route[H]` / `Register` / `Routes()` 下放契约；
- `pkg/server/verify` 等已下放包示范了 **`Deps` 函数类型窄接口**（而非 `*Handlers`）；
- 门禁 **R2**（子包只允许父域子树 + 装配层导入）、**R6**（子包不得导装配根，且必须登记 `Levels`）。

## 2. 现状测量（2026-12-05，`origin/master`）

### 2.1 耦合度：依赖图**极稀疏**，拆包可行

扫描同包 153 个文件的「跨文件符号引用」：

| 指标 | 数值 | 含义 |
|---|---|---|
| 扇出（本文件依赖的其它文件数）中位数 | **1.0** | 绝大多数文件只依赖 1 个文件 |
| 扇出平均 | **1.6** | |
| **扇出 = 0 的文件** | **64 / 153** | 自包含，搬迁零成本 |
| 扇出 ≥ 4 的文件 | 12 个 | |

扇入（被依赖）Top：

| 文件 | 被 N 文件依赖 | 性质 |
|---|---|---|
| `handlers.go` | **40** | 装配根（`*Handlers` 接收者） |
| `response.go` | 36 | 响应辅助（横切） |
| `auth.go` | 31 | 认证辅助（横切） |
| `volumes.go` | 11 | 卷路由（横切能力） |
| `delete_handler.go` / `handlers_lifecycle.go` | 11 / 11 | |

⇒ **结论**：除「装配根 + 少量横切辅助」外，**单个域的耦合面很小**。

### 2.2 各候选域规模与耦合

`deps 组` = 该域文件引用到的 `xxxDeps` 分组数（越少越易拆）。

| 域 | 文件 | 行数 | 方法 | deps 组 | 可拆性 |
|---|---|---|---|---|---|
| `volumes` | 17 | 7,466 | 100 | **8** | ✗ 最后做 |
| `auth` | 4 | 2,562 | 46 | 4 | △ |
| `cache` | 4 | 2,141 | 26 | 2 | ✓ |
| `user` | 3 | 1,272 | 21 | 3 | △ |
| `external` | 3 | 986 | 20 | 3 | △ |
| `issues` | 5 | 910 | 2 | **1** | ✓✓ |
| `audit` | 5 | 745 | 11 | 3 | △ |
| `relay` | 1 | 671 | 0 | 2 | ✓ |
| `backup` | 2 | 644 | 7 | 2 | ✓ |
| `cluster` | 3 | 612 | 5 | 2 | ✓ |
| `usage` | 2 | 575 | 5 | 3 | △ |
| `quota` | 3 | 547 | 16 | 2 | ✓ |
| `config` | 2 | 522 | 10 | 4 | △ |
| `ai` | 5 | 429 | 7 | **1** | ✓✓ |
| `meta` | 4 | 411 | 6 | 3 | △ |
| `cloud` | 4 | 292 | 13 | 3 | △ |
| `mesh` | 2 | 249 | 4 | 2 | ✓ |
| `stats` | 3 | 240 | 0 | **0** | ✓✓ |
| `hub` | 1 | 317 | 9 | 2 | ✓ |
| `s3/dav` | 2 | 81 | 2 | 3 | ✗ 太小 |
| `checksum` | 1 | 65 | 1 | 1 | ✗ 太小 |
| **未归类**（装配根 / 中间件 / 域残片） | 77 | 17,009 | — | — | 见 §2.3 |

### 2.3 未归类的 77 文件解剖

| 类别 | 代表文件 | 行数 | 处置 |
|---|---|---|---|
| **装配根（不可拆）** | `handlers.go` 815 / `deps.go` 402 / `routes.go` 624 / `routes_setup.go` 1010 / `routes_dataplane.go` 240 / `handlers_lifecycle.go` 202 | ≈3,300 | **保留在根** |
| **横切中间件** | `auth.go` 737 / `cors.go` / `gzip.go` 177 / `client_ip.go` / `metrics_handlers.go` 590 | ≈1,700 | 保留（或被所有域调用） |
| **域装配适配** | `files_service.go` 1,694 / `volumes.go` 1,090 / `share.go` 472 / `cloudtasks_wiring.go` 284 / `*_wiring.go` | ≈4,000 | 随域下放或在根做接线 |
| **域残片** | `version.go` 665 / `archive.go` 556 / `sync_handler.go` 462 / `tier_manager.go` 356 / `signaling_handlers.go` 354 / `download_handler.go` 310 / `uiprefs.go` 260 / `dup_report_api.go` 240 / `events.go` 230 / … | ≈6,000 | 归到对应域 |

## 3. 判据（什么该拆、拆成什么样）

### 3.1 可拆条件（**四条同时满足**）

1. **URL 前缀独立**：该域独占 `/api/<x>/*` 或 `/s/*` 等前缀（`router.Routes()` 能完整表达）；
2. **`h.xxx` 引用数 ≤ 8**（**2026-12-05 实测修正**：原判据是「`Deps` ≤ 3 个分组」，
   实测**严重低估** —— `backup_api.go` 只落在 2 个分组却引用 **16** 个字段，
   `stats.go`+`usage_report.go` 同理 23 个）；
3. **无反向依赖**：不 import `pkg/server` 根包（R6 已强制）；
4. **≥ 300 非测试行**：低于此拆包只增加跳转成本。

### 3.1b 难度因子（**字段数不足，必须逐项核查** —— 实测血泪）

`h.xxx` 字段数只是**必要条件**。真实难度还要看下面五项，**缺一项都可能让「易拆」变「难拆」**：

| # | 因子 | 为什么致命 | 实测案例 |
|---|---|---|---|
| 1 | **装配器 setter**（`func (h *Handlers) SetX(...)` 写字段） | 该状态**必须留在装配根**，新包只能经 `Deps` 读 ⇒ 无法整体搬迁 | `hub` 的 `SetDHT`、`SetMeshRuntimeInfo`、`SetSyncMgr` |
| 2 | **根包私有函数被调用** | 每个都要额外注入；漏一个就编译失败 | `hub` 调 `meshFromRequest`（mesh 隔离关键） |
| 3 | **被调方法的真实签名** | 按名字猜到参数形态，实测不符就要返工 | `RouteTable.List(mesh)` 实际报 `want ()` |
| 4 | **路由是否条件注册** | `Routes()` 需 `Options` 参数，`router.Register` 调用形态随之变化 | `hub` 的联邦两条仅 `cfg.Hub.Federation.Enabled` 时注册 |
| 5 | **实现是否跨多文件** | 按单文件估规模会漏 | `federationServicesHandler` 在另一个文件 |

⇒ **正确做法：先读每个 `h.xxx` 的定义与签名，再估难度**（不能只看名字）。

### 3.1c 天然阻力点：`opsRoutes()` 方法表达式表

`pkg/server/routes_ops.go` 用 **`(*Handlers).method` 方法表达式**声明路由：

```go
{Method: "GET", Path: "/api/mesh/status", …, H: (*Handlers).meshStatusHandler}
```

⇒ 这些路由**天然无法下放**（表达式绑定了 `*Handlers` 接收者）。
每搬一个域，必须把它的路由从 `opsRoutes()` 改为**子包 `Routes()`**（数据化表），
并在 `route_class_index.go` 加 `for _, rt := range <pkg>.Routes()` 派生写面索引。

**已改造**：`meshview`（#1756）、`trash`（#1766）。
**未改造**：`hub`、`metrics`、`backup`、`config`、`audit`、`cluster_*` 等仍在 `opsRoutes()`。

### 3.2 粒度目标

| 维度 | 目标 | 理由 |
|---|---|---|
| 单包大小 | **300 ~ 3,000 行** | 低于 300 不值得；超过 3,000 再按子域拆 |
| 新增包总数 | **~12**（不是 21） | 小域合并：`stats`+`usage` → `opsapi`；`checksum`+`meta` → `filesapi` 或并入 `files`；`s3/dav` 已独立在子包 |
| 装配根目标 | **≤ 4,000 行**（现 38,746） | 只留：Deps 聚合 + 路由注册 + 中间件 + 生命周期 |

### 3.3 解耦形态（照既有 `verify` 模板，**不发明新机制**）

```go
// pkg/server/<domain>/service.go
type Deps struct {
    Logger   *slog.Logger                  // nil → slog.Default
    TenantFor func(owner string) *storage.Tenant
    // ... 只列该域真正需要的，全部是**函数类型**（窄接口）
}

func New(d Deps) *Service           // 零必需能力校验；nil 语义单点定义
func (s *Service) Routes() []router.Route[Handler]
```

- **函数类型**而非接口类型：无需 mock、无 typed-nil 陷阱、调用点零适配；
- **`Deps` 只收该域要用的**（当前 `deps.go` 114 字段是「全包共享」，子包应收窄到 3~10 个）；
- 装配根负责「把 `Handlers` 的字段/方法折叠成 `Deps` 函数」并 `router.Register`。

## 3.5 实施进度（2026-12-05 更新）

| 刀 | PR | 内容 | 搬迁行数 |
|---|---|---|---|
| P0 | #1725 | 方案 + 判据 + **R78 棘轮** | — |
| P1-1 | #1732 | `issues`（领域 + HTTP 面合并） | 831 |
| P1-2 | #1745 | `ops` 基础设施（带宽协调 / 用量存储 / 磁盘容量） | 579 |
| P2-1 | #1751 | `clustercoord`（凭证池 + 索引同步） | 425 |
| P2-2 | #1756 | `meshview`（status / acl） | 247 |
| — | #1762 | **命名收敛 + R79 门禁**（合并 `xxxapi` 到领域包、职责后缀消歧） | — |
| P2-3 | #1766 | `trash`（回收站用户面） | 181 |

装配根：**153 → 141 文件**、**38,746 → 36,754 行**（-1,992 行）。

反回退：R78 棘轮（`assembly_budget.tsv`）已逐刀下调，数值只减不增。

### 命名规范（#1762，R79 门禁强制）

| 规则 | 内容 |
|---|---|
| 1 | **包名全仓唯一**（Go 同文件引用同名包必须起别名 = 长期摩擦源） |
| 2 | **禁止 `api` 后缀**（HTTP 面是域的一部分，先例 `ai`/`share`/`verify`/`cloudtasks`） |
| 3 | 有既有领域包时必须**并入同包**，不得新建 `pkg/server/<x>api` |

撞名时用**职责后缀**：`clustercoord`（协调）vs `cluster`（存储后端）、`meshview`（视图）vs `mesh`（隧道）、
`hubview`（待拆；`hub` 被 `pkg/tunnel/hub` 占用）。

### 剩余域的真实评估（逐项核过签名后）

| 域 | `h` 字段 | 行数 | 主要阻力 |
|---|---|---|---|
| `hub` | 7 | 316 | **`SetDHT` 是装配器** + `meshFromRequest` 需注入 + `RouteTable.List` 签名 + 联邦条件注册 + 跨 2 文件 ⇒ **实测比预估难，已回滚** |
| `meta` | 10 | 411 | `auditVolumesOnce`/`externalFSFor`/`issueCenter` 需注入 |
| `relay` | 12 | 671 | `forwardWithFailover`/`forwarder`（数据面，与 `hubview` 边界重叠） |
| `cloud` | 13 | 292 | `cloudServiceOnce`（sync.Once 装配器） |
| `backup` | 16 | 644 | `backupTargetFS*`/`trustedWrapOpts`（存储装配态） |
| `audit` | 17 | 880 | `Hijack`/`auditJournal`/`auditColdFS`（审计子系统全量） |
| `config` | 17 | 522 | `applyConfigUpdates` 等（配置变更编排） |
| `cache` | 19 | 2,141 | `CachePool` + 聚合/审计系列 |
| `quota` | 20 | 547 | `adjustVolumePool`/`calibrateQuotaKey`（配额引擎内部） |
| `user` | 22 | 1,272 | 卷/缓存/审计多子系统交叉 |
| `ops`(stats+usage) | 23 | 517 | `fillAdminStatsUsage` 等方法需一并搬迁 |
| `external` | 25 | 986 | 25 个后端/直传/缓存失效能力 |
| `version` | 29 | 665 | 文件锁 + 版本桶 + 备份恢复 |
| `auth` | **56** | 3,368 | **横切能力**：应上移到 `pkg/` 域而非成包 |
| `volumes` | **131** | 8,689 | **横切能力**：卷路由被 11 个文件依赖，应先上移解析层 |

⇒ 结论：**易拆域已全部完成**（`issues`/`ops` 基础设施/`clustercoord`/`meshview`/`trash`）；
剩余 12 域每域都需要**先设计 Deps 契约**（不是搬文件），且都要改造 `opsRoutes()`。
`auth`/`volumes` 属**架构动作**（能力上移），与本方案的「搬文件」性质不同。

## 3.6 搬迁前的**三类 grep**（本会话 6 次回滚的最终沉淀）

只看 `h.xxx` **必然漏**。搬迁前必须同时做三类检查：

| # | 检查 | 命令 | 漏了会怎样 |
|---|---|---|---|
| 1 | 字段/方法引用 | `grep -oE 'h\.[a-zA-Z_]+' <file> \| sort -u` | 低估依赖数 |
| 2 | **包内自由函数/类型** | `grep -oE '[A-Za-z_]\w*\(' <file> \| sort -u` 与包内定义求差集 | **编译才发现**（`isEnclosureDecl`/`volumeTypePrivate`/`cacheDisabledPoolView`…） |
| 3 | **接收者类型混用** | `grep -c 'func (w \*X)' <file>` vs `grep -c 'func (h \*Handlers)' <file>` | 同文件混用 ⇒ **必须先拆文件**，否则搬不动 |

> **判据 7**：「零 `h` 引用」≠「零外部符号」。
> **判据 8**：同文件混用两种接收者 ⇒ 先按接收者拆分，再搬。

## 3.7 已完成的下放（13 域 + 1 容器，-4,299 行）

| # | 包 | 行数 | PR |
|---|---|---|---|
| 1 | `issues`（含 HTTP 面） | 831 | #1732 |
| 2 | `ops` 基础设施 | 579 | #1745 |
| 3 | `clustercoord` | 425 | #1751 |
| 4 | `meshview` | 247 | #1756 |
| 5 | `trash` | 181 | #1766 |
| 6 | `metaaudit`（含 orphans） | ~330 | #1782 |
| 7 | `hubview` | 316 | #1790 |
| 8 | `relaystream` | 671 | #1796 |
| 9 | `backends` | 411 | #1814 |
| 10 | `externalsource` | 311 | #1819 |
| 11 | `uservolume`（前置） | 361 | #1836 |
| — | 容器 `jobreg`（Global） | — | #1776 |
| — | 类型收敛 `downloadPath` → `files.DownloadPath` | — | #1809 |
| — | 拆锁 `stagingMu` / `quotaMu` | — | #1826 / #1831 |

装配根：**153 → 134 文件**、**38,746 → 34,447 行**。

## 3.8 cache 域：唯一剩余的大块（**已实测完整清单**）

```bash
grep -rln "func (w \*cacheWiring)" pkg/server/*.go
```

| 文件 | 行数 | `*Wiring` 方法 | `*Handlers` 方法 |
|---|---|---|---|
| `volume_cache_wiring.go` | 1,826 | 60 | 1 |
| `cache_api.go` | 703 | 1 | ? |
| `volume_cache_settings.go` | 476 | 12 | **4** |
| `volume_cache_background.go` | 459 | 19 | 0 |
| `volume_cache_recover.go` | 413 | 7 | **1+** |
| `volume_cache_admin.go` | 227 | 6 | ? |
| **合计** | **4,104** | **105** | 若干 |

**执行步骤**（下个会话）：
1. 6 个文件逐个**按接收者拆分**（`*Wiring` ↔ `*Handlers`）；
2. 搬 `*Wiring` 部分到 `pkg/server/cachewiring/`（≈3,500 行）；
3. 处理外部符号：`IsEnclosureDecl`（3 行纯函数）、`volumeTypePrivate`、`cacheDisabledPoolView`、
   `auditResultDenied` / `volumeSettingsMaxBody`（常量，可复制）；
4. `cacheVerifyViews` → `VerifyViews` 随文件搬；`config.Config` / `uservolume.Store` 直接 import。

**已就位的前置**：`uservolume`（#1836）、`quotaMu`（#1831，配额懒建不再与租户解析争锁）。

## 4. 分期（按耦合升序，每期都是可发布的完整状态）

### P0 — 基线与判据（无代码搬迁）

- 落地本方案；
- 新增**度量脚本/门禁**：装配根行数、文件数、`Handlers` 方法数**上限棘轮**（只减不增）；
- 在 `docs/architecture.md` 增「装配根瘦身」小节指针。

### P1 — 零/单组依赖（最安全，验证流程）

| 包 | 源文件 | 行数 |
|---|---|---|
| `pkg/server/opsapi` | `stats.go` + `usage.go` + `diskstats*` + `bandwidth*` | ~1,000 |
| `pkg/server/issuesapi` | `issues_*`（5 文件） | 910 |
| `pkg/server/ai`（已是子包，补 HTTP 面） | `ai_*` 顶层 5 文件 | 429 |

### P2 — 双组依赖

`cacheapi`（2,141）· `quotapi`（547）· `backupapi`（644）· `clusterapi`（612）· `meshapi`（249）· `hubapi`（317）

### P3 — 三组依赖

`auditapi`（745）· `metaapi`（411）· `cloudapi`（292）· `externalapi`（986）

### P4 — 大域（最后做）

`userapi`（1,272）· `authapi`（2,562）· **`volumesapi`（7,466 / 8 组）**

> `volumes` 放最后：卷路由是**横切能力**（11 文件依赖 `volumes.go`），拆它需要先把「卷解析」上移到
> `pkg/volume`（已有）或独立 `pkg/server/volumesvc`，属于**另一次架构动作**，不与搬文件混做。

### P5 — 装配根瘦身收尾

`routes_setup.go`（1,010）按域拆文件；`files_service.go`（1,694）**评估**是否只留接线（见 §5 不做清单）。

## 5. 明确**不做**（避免过度拆分）

| 项 | 理由 |
|---|---|
| **`files_service.go`（1,694 行）不强拆** | 它是 `pkg/files` 的**装配适配 + 跨域编排**（files 域本体已在 `pkg/files`）；强拆会把「跨域编排」散到多个包，反而更难追踪 |
| **`metrics_handlers.go` 不拆** | 它聚合**所有域**的指标渲染，天然是横切 |
| **不按文件机械拆包** | 判据是「URL 前缀 + Deps 组数」，不是行数 |
| **不动对外 API** | HTTP 路由/请求/响应、`pkg/client` SDK、`sclient` CLI **零变化**（纯内部重构） |
| **不引入新门禁**（除度量棘轮） | R2/R6/R38 已覆盖边界 |

## 6. 正确性保障（每期必做）

| 项 | 做法 |
|---|---|
| **API 面零回归** | 现有 e2e（`test/`）+ `pkg/client` 测试 + `pkg/server` 全量用例是**外部行为契约**，每期全跑 |
| **测试跟包迁移** | 381 个测试文件按域随源文件搬；`pkg/server` 根保留装配/中间件测试 |
| **门禁** | 新包必须登记 `Levels`（R6）；路由用 `router.Register`（R38）；无反向依赖 |
| **变异验证** | 每期至少一处：删掉 `Deps` 接线 → 该域测试必红 |
| **单期验收** | `go build ./...` + 该域测试 + `./pkg/server/` 全量 + `./internal/archcheck/` + `make lint` 0 issues + gofmt/goimports 干净 |
| **可回滚** | 每期独立 PR；装配根只**减少**不增加 |

## 7. 预期收益（可度量）

| 指标 | 现状 | 目标 |
|---|---|---|
| 装配根非测试行数 | 38,746 | ≤ 4,000 |
| 装配根文件数 | 153 | ≤ 25 |
| `func (h *Handlers)` 方法 | 630 | ≤ 80（路由注册 + 生命周期） |
| `make lint` 单包耗时 | 最长（500+ 文件） | 分散到 12 个包，**每包 ≤ 3,000 行** |
| `go test ./pkg/server/` | 40~50s | 装配根测试 ≤ 15s（域测试各自并行） |
| 新人理解一个域 | 在 630 方法里找 | 打开一个 ≤ 3,000 行的包 |

## 8. 风险

| 风险 | 缓解 |
|---|---|
| **搬迁期测试大面积失效** | P1 先做 3 个最小域，验证「搬 + 迁移测试 + 门禁」全流程；确认无摩擦后再批量 |
| **`Deps` 设计不当（过宽/过窄）** | 以「该域测试能否只注入 3~10 个函数就构造」为验收 |
| **跨域调用变多**（原本同包直调） | 依赖图扇出中位数 1.0 ⇒ 风险低；真出现环形依赖时**上移到 `pkg/<domain>`**，不在 `pkg/server/*` 之间互相 import |
| **长期停在中间态** | 允许：每期结束都是可发布状态，棘轮保证「只减不增」防回退 |
