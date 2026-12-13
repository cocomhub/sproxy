# 装配根瘦身 Phase 6：HTTP 面归域（Routes() 全量收口）

<!-- Copyright 2026 The Cocomhub Authors. All rights reserved. -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

> **状态**：设计（待实施）。承接 `2026-12-05-server-assembly-slimming.md`（Phase 1–3）、
> `2026-12-11-assembly-slimming-phase4.md`（Phase 4）、`2026-12-13-assembly-slimming-phase5.md`（Phase 5）。
> **触发**：Phase 4/5 已把「解析」「生命周期」「配额状态」三个 God-group 收口，R78 达标
> （126 文件 / 20,518 行 / 452 handler）。但**装配根仍是每个新特性的落点** —— 本文用实测数据
> 说明「剩下的 2 万行到底是什么」，并给出唯一还有量级的收敛方案。

---

## 1. 从 Phase 1–5 学到的（累计 45+ PR）

| # | 教训 | 证据 |
|---|---|---|
| 1 | 依赖数是最可靠的领域边界信号（判据 26）| ≤5 拆出成功；>10 全是装配 adapter |
| 2 | 一次性搬完（源码 + 测试）比分批容易（判据 21）| 分批制造"残留符号"假象 |
| 3 | 搬域不得改对外可见行为（判据 32）| 错误文案翻译 ⇒ 3 个 UI E2E 红 |
| 4 | 拆包成本由「注入样板数」计量（判据 44）| 45 域包 137 能力名 |
| 5 | 门禁代替收敛是反模式（判据 46/47）| `locateForRead` 两份实现、R81 误伤 |
| 6 | 「文件/行数」达标 ≠ 「状态不再增长」| `volumeDeps` 43 字段 |

**本轮新增 3 条：**

> **7. 「行数」不是卡点，「归属」是。**
> 装配根 20,518 行里，**8,126 行（219 个 handler）属于已存在的域包**，只是 HTTP 面没搬过去。
> 剩下的 8,742 行才是真装配（路由表 / wiring / 生命周期 / 配置）。

> **8. 迁移成本由「横切能力数」决定，不由 handler 数决定。**
> 实测：`files` 批次 22 handler 只碰 **17** 个能力 ⇒ 可直接迁；
> `volumes` 批次 61 handler 碰 **80** 个能力 ⇒ 必须先建窄能力，否则每个 handler 都要拖一条依赖链。

> **9. 进度计量可以复用既有棘轮，不必新增门禁。**
> R78（`assembly_budget.tsv`）已同时约束 **文件数 / 行数 / `func (h *Handlers)` 方法数**，
> 正是本阶段需要的进度表。**本设计不新增门禁**（门禁铁律）。

---

## 2. 实测数据（2026-12-14，commit `ecc9f1da4`）

### 2.1 装配根三分

| 类 | 规模 | 性质 | 处置 |
|---|---|---|---|
| **HTTP 面** | 84 文件 / **452 handler** / **16,414 行** | 其中 **8,126 行**属已有域包 | **本阶段迁出**（P6-1..P6-6）|
| 装配 / 横切 | ~8,742 行（`routes*.go` 1,741、`handlers*.go` 1,214、`*_wiring.go` ~2,300、`config_api` 410、`volumes.go` 999、`files_service` 536 …）| 持有装配态（`*registry.Set`/`cfgPtr`/`credentialRing`/mux）| **判据 26 不切**；只做依赖收窄 |
| 非方法函数 | 5,188 行 | wiring helper（构造/注册/生命周期）| 判据 26 不切 |

### 2.2 可下放清单（按依赖数排序，越小越先做）

| 批 | 目标域 | handler | 行数 | 触达能力数 | 关键能力 |
|---|---|---|---|---|---|
| **P6-1** | `files`（+ `filesmeta`）| 22 | **523** | **17** | `fileService` 16、`tenantFor` 3、`RecordAudit` 2、`cloudMgr` 2 |
| **P6-6** | `filesmeta`/`externalops`/`sourceview`/`syncview`/`verify` | 21 | 651 | 24 | `volSet` 13、`RecordAudit` 9、`tenantFor` 6 |
| **P6-5** | `archive`/`ai`/`audit` | 26 | 1,234 | 32 | `archiveStream`、`aiSample`、`auditJournal`、`auditSvc` |
| **P6-4** | `authstate`/`credentials`/`totp` | 38 | 1,636 | 46 | `credentialRing` 25、`RecordAudit` 30、`totpPending` |
| **P6-2** | `ops`/`metrics`/`slo` | 51 | 1,790 | 70 | `metrics` 16、`volSet` 14、`storageMgr` 7、`routeTable` 5 |
| **P6-3** | `volumesettings`/`volumeinspect`/`volumeexport`/`uservolume`/`versioning` | 61 | 2,292 | 80 | `volSet` 43、`RecordAudit` 22、`userVolumeStatus` 11 |
| | **合计** | **219** | **8,126** | — | — |

> **顺序依据**：P6-1 依赖最少（模式验证 + 立契约样例）→ P6-6 → P6-5 → P6-4 → P6-2 → P6-3（依赖最多，最后）。
> 每批完成后 R78 的三条预算同步下调（只减不增）。

### 2.3 域自带路由现状：**8 / 54**

已有 `Routes()` 的域：`cloudtasks` / `share` / `notify` / `ai` / `verify` / `trash` / `meshview` / `issues`。
`router.Route[H]` + `router.Register` + 「分类 → wrapper」由装配层映射（R38）已落地并跑通 ——
**缺的不是机制，是契约与推进**。

### 2.4 域卷能力注入面（K5 的量）

| 指标 | 数值 |
|---|---|
| 域包注入点（精确口径：`Deps`/`Service` 的字段，类型或字段名表达「卷集合 / 租户解析 / 路径解析」）| **27 点 / 18 包** |
| `*registry.Set` 导出方法 | 26 |
| 域实际调用到的 `Set` 方法 | **18**（`Root` 29 次、`ByName` 8、`UserRoot` 6、`External` 5、`IsLocal` 4、`UserRel` 4、`Allowed` 3、`TransferFS` 3 …）|
| 解析类注入（owner+rel → 卷/租户）| 已收敛为 `volume.Resolver`（`Locate` / `TenantFor`）|
| 跨域同名类型（潜在重复定义）| 仅 3 对：`Audit`(cloudtasks/remotefs)、`MetaPolicy`(dav/s3)、`ChecksumStore`(versioning/volumeexport) |

**结论**：K5 的收窄空间已不大（18/26 是真实读取需求），**它不再是核心卡点，而是 P6 的「迁移阻力」**。

### 2.5 横切能力可用性

| 能力 | 现状 | P6 需要 |
|---|---|---|
| 审计 | `pkg/audit` 已有 `Metrics`/`Journal`/`Notifier`/`Index` 接口；根侧是 `RecordAudit` 函数（89 次使用）| 域收 `audit.Recorder` 窄接口（`Record(action, target, detail)`），不传 `*Handlers.RecordAudit` |
| 指标 | `pkg/server/metrics` 是具体类型 `*Metrics` | 域只收**窄 sink**（`IncCounter`/`Observe`），不传整包 |
| 配置 | `config.Config` 是全局快照 | 域收**所需分区**（如 `MaxUploadBytes`），不传 `*config.Config` |
| 配额 / 等待 | `pkg/quota` + `pkg/waitq` 已是能力包 | 直接复用 |
| 日志 | 域已统一收 `*slog.Logger` | 不变 |

---

## 3. 核心卡点

### K4（本轮唯一还有量级的卡点）：HTTP 面与域实现分居

**现象**：域已拆出去（54 个包），但每个域的 HTTP 面仍留在 `pkg/server`。

**三条后果（都有实测证据）**：

1. **新特性仍长在装配根** —— R78 的三条预算每加一个特性就要重新谈一次，Phase 1–5 共 45+ PR 都在这条曲线上。
2. **测试跟着堆回装配根** —— 实测装配根 `*_test.go` **346 个 / 76,913 行**（非测试仅 126 文件 /
   20,518 行 ⇒ 测试:实现 ≈ 3.7:1）。上一轮「遗留测试迁移」审计的 112 个可达标文件里，
   92 个仍是装配级（构造整个 `Handlers`）—— 根因就是 handler 在根。
3. **拆包没有「完成态」** —— 每次都要现场判断「这个 handler 能不能走」；判据 26 只能回答「>10 依赖不要切」，回答不了「已有域包的 handler 应该在哪」。

**为什么以前没做**：`cloudtasks`/`trash`/`share` 等 8 个域已证明可行，但**没有写下来的契约**
（域包成员构成、能力注入白名单、路由声明与装配的边界），所以每个域迁法不同、后人不愿follow。

### K5（次要，是 P6 的阻力而非目标）：域拿到的能力面偏宽

27 个注入点 / 18 包；`Set` 26 个导出方法里域用了 18 个。**不构成独立目标**（判据 49：收益 < 改动面），
但迁移时**必须**顺手按 §5.2 的白名单收窄，否则域包会把装配态一起拖走。

---

## 4. 方案对比

| 方案 | 内容 | 收益 | 风险 | 判定 |
|---|---|---|---|---|
| **A** | 只做 K5（继续收窄注入），不动 HTTP 面 | 小（注入点 27 → 约 20）| 无 | ✗ 不解决 K4 |
| **B** | 无契约地全量把 handler 搬进域 | 大（-8.1k 行）| **高**：每个域各写一套 Deps/路由/错误包装；域包里出现 `*Handlers` 式回引；分类漂移 | ✗ |
| **C（推荐）** | **契约化归域**：定义域 HTTP 面四件套 + 能力白名单 + 装配三职责；按依赖数分批迁移；用 R78 作进度棘轮 | 大且可控 | 中（受 R38 分类门禁 + 判据 32 保护）| ✓ |

---

## 5. 目标架构

### 5.1 域包成员构成（四类文件，命名固定）

```
pkg/server/<domain>/
  service.go     # 领域逻辑（既有）
  deps.go        # 窄能力注入（既有；按 §5.2 白名单）
  routes.go      # Routes() []router.Route[...]：URL 子路径 + 两端分类 + Mutating
  handlers.go    # HTTP 面：解析请求 → 调 service → 写响应（委托 internal/httpjson）
```

**完成态判据（可静态判定）**：
1. 域声明了 `Routes()`；
2. `pkg/server` 顶层**不存在**该域的 handler 文件（映射登记见 §7）；
3. 该域的 HTTP 测试在域包内（判据 27）；
4. 装配根只剩一行 `router.Register(prefix, svc.Routes())`。

### 5.2 能力注入白名单 / 黑名单

| 允许 | 形态 | 例 |
|---|---|---|
| 惰性访问器 | `func() *T`（装配期未就绪 ⇒ nil，端点 503）| `Files func() *files.Service` |
| 窄接口 | **≤6 个方法**，语义单一 | `cloudtasks.Tasks` / `verify.Locate` |
| 领域包类型 | 已是能力包的导出类型 | `*files.Service`、`*quota.Pool`、`*audit.Service` |
| 横切窄面 | `*slog.Logger`、`audit.Recorder`、`metrics.Sink` | — |

| 禁止 | 原因 |
|---|---|
| `*Handlers` / 任何装配层类型 | R6 分层门禁；域不得反向依赖装配层 |
| `*registry.Set`（可变全集）| 域只需读；改 `volume.Resolver`（解析）+ `volume.Catalog`（列举）或既有的 `registry.StorageVolume` 句柄 |
| `*config.Config`（全量快照）| 域只该看自己那几个字段；传分区 |
| `*metrics.Metrics`（整包）| 域只该记自己的指标；传 sink |
| `RecordAudit func(...)`（根侧闭包）| 传 `audit.Recorder`；根侧实现该接口 |

> **新增能力前先查能力矩阵**（AGENTS.md「能力矩阵与收敛原则」）：已有能力包能表达就直接用，
> 不在域包另造同形接口。

### 5.3 装配层只剩三件职责

1. **构造**：`svc := domain.New(domain.Deps{...窄能力...})`；
2. **注册**：`router.Register(srvMux, localMux, domain.Prefix, svc.Routes())`；
3. **分类 → wrapper 映射**：仍是装配层决定（R38，域只声明 `Server`/`Local` 分类与 `Mutating`）。

中间件链（认证 / 限流 / 审计 / 日志）**不进域包** —— 装配层用 wrapper 包住 `router.Register` 的产物。

### 5.4 依赖方向

```
cmd/sproxy (装配) ──► pkg/server (装配根) ──► pkg/server/<domain> ──► pkg/*（能力包）
                                              ▲
                                              └── 禁止 ──► pkg/server（R6）
```

---

## 6. 分批计划

每批的**验收**统一为：
1. `pkg/server` 的 handler 数 / 行数下降，**同步下调 `assembly_budget.tsv`**（只减不增）；
2. 该域的 HTTP 测试随包迁移（判据 27）；根侧只留装配级集成测试；
3. 路由表与分类不变：`routes_golden_test.go`（319 条路由）+ R38 分类门禁绿；
4. 对外行为零变化（判据 32 + UI E2E）；
5. 域 `Deps` 符合 §5.2 白名单（PR 描述里逐条列出该域收到的能力）。

| 批 | 内容 | 前置 | 预计收益 |
|---|---|---|---|
| **P6-0** | 本设计 + 判据 50–53（文档）| — | 契约落地 |
| **P6-1** | `files` 面：upload/list/delete/rename/dirs/checksum/download → `pkg/files`（22 handler / 523 行 / 17 能力）| 无 | 模式样例 + 立 rule |
| **P6-2** | `filesmeta`/`externalops`/`sourceview`/`syncview`/`verify`（21 / 651 / 24）| P6-1 | 6 域收口 |
| **P6-3** | `archive`/`ai`/`audit`（26 / 1,234 / 32）| P6-1 | 3 域收口 |
| **P6-4** | `authstate`/`credentials`/`totp`（38 / 1,636 / 46）| 需先抽 `authstate.Config` 窄结构 | 最大认证面 |
| **P6-5** | `ops`/`metrics`/`slo`（51 / 1,790 / 70）| 需先建 `metrics.Sink` + `volume.Catalog` | 运维面 |
| **P6-6** | `volumesettings`/`volumeinspect`/`volumeexport`/`uservolume`/`versioning`（61 / 2,292 / 80）| 需 `volume.Catalog` + 拆分 `volumes_api` 的编排函数（保留在根）| 最大收益 |

**P6-6 的关键约束**：`volumes_api.go` 里 `moveFileBetweenVolumes`（88 行 / 10 依赖）等**编排函数留在装配根**，
只有 handler 迁入域；域通过 `Move func(ctx, src, dst) error` 形态的能力回调（窄、单一语义）。

---

## 7. 门禁与度量

**不新增门禁**（门禁铁律）。进度由既有棘轮表达：

| 门禁 | 文件 | 现状 | 用法 |
|---|---|---|---|
| **R78** | `internal/archcheck/assembly_budget.tsv` | 126 文件 / 20,518 行 / ≤452 handler | 每批迁移后**同步下调**；新特性若加 `h.` handler ⇒ 必须同时下调别处 |

**半迁残留的防线**（不新增门禁）：
- 每批 PR **同一提交内**删除根侧旧 handler 文件（不允许"先加新的、下次删旧的"）；
- `routes_golden_test.go` + R38 分类门禁保证路由集合与分类不变；
- `make notest` 保证域包有测试（新域 handler 必须带测试）。

> 若后续确实需要「域 ⇄ 根文件」归属映射门禁（R85），**先经人工确认**再加。

---

## 8. 风险与回退

| 风险 | 缓解 |
|---|---|
| 路由分类漂移（域自选 wrapper）| 域只声明 `Class` + `Mutating`；wrapper 由装配层 `h.routeWrapper` 决定（R38 已有）|
| 对外行为变化（错误码/文案/响应形态）| 判据 32；每批跑 UI E2E；`routes_golden_test.go` |
| 域包变成新的装配层（塞进 `*Handlers`）| §5.2 黑名单 + R6 分层门禁（域 import 装配层直接红）|
| 一批太大难以评审 | 每批 ≤5 域 / ≤700 行；超出则再拆 |
| 迁移把测试留在根（假完成）| 完成态判据 §5.1 第 3 条 + PR 描述逐条列出 |

**回退**：每批独立 PR，revert 单批即回到上一状态（路由声明与 handler 同批移动，不存在"路由指向不存在的 handler"的中间态）。

---

## 9. 新增判据（50–53）

| # | 判据 | 来源 |
|---|---|---|
| **50** | **「行数」不是卡点，「归属」是**：装配根每一行必须能回答「为什么不能属于某个域包」；答不上来就是待迁项 | §1-7 |
| **51** | **迁移成本 = 横切能力数**：一个批次的触达能力 >30 ⇒ 先建窄能力（`Catalog`/`Sink`/`Recorder`），不要带着依赖链搬 | §1-8 |
| **52** | **域 HTTP 面的完成态是可静态判定的**（`Routes()` 存在 + 根无同名 handler 文件 + 测试在域） | §5.1 |
| **53** | **进度计量优先复用既有棘轮**（R78），不为"看得见进度"新增门禁 | §1-9 |
