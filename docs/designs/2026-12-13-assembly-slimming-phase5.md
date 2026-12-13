# 装配根瘦身 Phase 5：收敛「生命周期」与「配额状态」两个 God-group

<!-- Copyright 2026 The Cocomhub Authors. All rights reserved. -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

> **状态**：设计（待实施）。承接 `2026-12-05-server-assembly-slimming.md`（Phase 1–3）与
> `2026-12-11-assembly-slimming-phase4.md`（Phase 4，已完成）。
> **触发**：Phase 4 完成后，`pkg/server` 的**文件/行数/方法数**都已进入 R78 预算内
> （126 文件 / 20,570 行 / ≤454 handler），但**继续加功能仍在往同一处堆状态** ——
> 本文用实测数据定位「堆在哪」，并给出针对性收敛方案。

---

## 1. 经验总结（Phase 1–4，累计 40+ PR 的实证）

| # | 教训 | 证据 |
|---|---|---|
| 1 | **依赖数是最可靠的领域边界信号**（判据 26） | ≤5 拆出成功；>10 全是装配 adapter |
| 2 | **一次性搬完（源码+测试）比分批容易** | 分批制造"残留符号"假象（判据 21）|
| 3 | **搬域不得改对外可见行为**（判据 32）| 错误文案翻译 ⇒ 3 个 UI E2E 红 |
| 4 | **nil 安全三层**（接收者/字段/闭包）| 45+ 个 nil 缺口，几乎全靠"补测试"发现（判据 42）|
| 5 | **拆包成本由「注入样板数」计量**，不由行数（判据 44）| 45 域包 137 能力名；解析类注入 37→30 |
| 6 | **门禁代替收敛是反模式**（判据 46）| `locateForRead` 靠源码级等价门禁维持两份实现 |
| 7 | **门禁必须能区分「问题形态」与「正确形态」**（判据 47）| R81 误伤「委托到 pkg/ 唯一实现」的正确答案 |
| 8 | **注释指向不存在的代码，比没有注释更糟** | `routes_dataplane.go` 40 行孤儿注释（已清）|

**第 9 条（本轮新增，Phase 5 的起点）：**

> **9. 「文件/行数」达标 ≠ 「状态不再增长」。**
> R78 只约束文件数/行数/方法数；但新功能的**状态字段**会继续堆进 `Handlers` 的
> 某个分组结构体里 —— 该分组会变成新的 God-group，而门禁完全看不到。

---

## 2. 实测数据（2026-12-13）

### 2.1 装配根已达标（R78）

```
files=126（预算 126）  lines=20,570（预算 20,629）  handler_methods≤454（预算 454）
```

### 2.2 `Handlers` = 12 个分组 / **135 字段**

| 分组 | 字段数 | 性质 |
|---|---|---|
| **`volumeDeps`** | **43** | **混合了 4 类关注点（见 §2.3）** |
| `filesDeps` | 17 | 文件面服务/接缝 |
| `authDeps` | 13 | 认证/凭据 |
| `clusterDeps` | 13 | 集群/协调 |
| `coreDeps` | 12 | cfg/logger/metrics |
| `hubDeps` | 10 | 中继 |
| `aiDeps` | 8 | AI |
| `opsDeps` | 6 | 运维 |
| `httpDeps` | 5 | mux/中间件 |
| `cloudDeps` | 4 | 云任务 |
| `auditDeps` | 3 | 审计 |
| `shareDeps` | 1 | 分享 |

### 2.3 `volumeDeps`（43 字段）实际混了 4 类关注点

| 类别 | 字段 | 数量 |
|---|---|---|
| **A. 后台循环句柄** | `mirrorStop/Wg`、`indexSaveStop/Wg`、`tierStop/Wg`、`retentionStop/Wg`、`rotationStop/Wg`（+ `uploadingStop` 在 `coreDeps`）| **10–11** |
| **B. 配额/存储核心状态** | `globalRoot`、`globalPool`、`tenants`、`quotaScopes`、`quotaBuckets`、`stagingScopes`、`stagingPool`、`stagingTrackers`、`stagingMu`、`quotaMu`、`checksumMu`、`uploadMu`、`dedupMu`、`quotaWaitTimeout` | **14** |
| **C. 域服务句柄** | `stateCache`、`metaAuditSvc`、`hubViewSvc`、`backendsSvc`、`externalSrcSvc`、`volumeInspect`、`secretsView`、`healthProber`、`cacheWiring`、`userVolumes`、`volumeSettingsLocalStore` | **11** |
| **D. 装配/一次性/杂项** | `jobs`、`rebalanceProg`、`usage`、`volSet`、`externalSrcOnce`、`healthOnce`、`userVolumeStatus` | **7** |

**A 与 B 是真正的「结构性重复」**（C 已是域包句柄，D 是装配杂项）。

### 2.4 后台循环：6 组同构代码（可量化）

```go
// deps.go：每个循环 2 个字段
mirrorStop chan struct{};    mirrorWg sync.WaitGroup
tierStop chan struct{};      tierWg sync.WaitGroup
retentionStop chan struct{}; retentionWg sync.WaitGroup
rotationStop chan struct{};  rotationWg sync.WaitGroup
indexSaveStop chan struct{}; indexSaveWg sync.WaitGroup
uploadingStop chan struct{}  // coreDeps（旧装配路径）

// handlers_lifecycle.go closeBackgroundOnce：6 个 if + close
if h.rotationStop != nil { close(h.rotationStop) }
if h.mirrorStop != nil { close(h.mirrorStop) }
…（6 段）

// Close()：5 个 Wait
h.rotationWg.Wait(); h.mirrorWg.Wait(); …（5 行）
```

⇒ 新增一个后台循环 = **2 个字段 + 2 处接线**；漏一处就是「停机不等待 → 关闭期间仍在写盘」
（这类缺陷只在关机竞态下出现，测试几乎抓不到）。

### 2.5 域包仍注入 46 个「卷/解析」能力（22 个包）

| 注入数 | 包数 | 例子 |
|---|---|---|
| 4 | 3 | `backends`（Owner+VolSet）、`verify`（Locate+TenantFor）、`volumecache`（Owner+VolSet）|
| 3 | 3 | `chunkrepair`、`dav`、`s3` |
| 2 | 9 | `externalops`、`metaaudit`、`share`、`tiermanager`、`uservolume`… |
| 1 | 7 | `cloudtasks`(Volumes)、`eventbus`(ownerOf)、`uiprefs`(ownerOf)… |

Phase 4 把「owner+rel → 卷/租户」收敛成 `volume.Resolver` 后，**注入点从 37 降到 30**；
剩余 46（本轮口径含 `Owner`/`Volumes`）中，**`VolSet`(12) + `Owner`(8) + `Volumes`(4) +
`TenantFor`/`Locate`(7)** 仍分散在各包。

---

## 3. 核心卡点（按「继续加功能的边际成本」排序）

| # | 卡点 | 后果 | 证据 |
|---|---|---|---|
| **K1** | **后台循环的登记/停止是逐处手写的** | 新循环 = +2 字段 + 2 处接线；漏一处 ⇒ 停机竞态 | §2.4 |
| **K2** | **配额/存储核心状态（14 字段 + 4 个互斥锁）散在 `volumeDeps`** | 任何配额相关改动都要在 God-group 里改，且锁与状态不同源 | §2.3-B |
| **K3** | **卷/解析能力仍按「每个域注入几个函数」扩散** | 新域 = 新样板（判据 44）| §2.5 |
| — | 大文件 `volumes_api.go`(51 refs)/`routes_setup.go`(86) | **不是卡点**：判据 26 判定为装配 adapter，不再切 | §2.1 |

---

## 4. 方案（分三片，按风险递增）

### P5-A（首选，低风险）：`internal/lifecycle` —— 后台循环唯一登记点

```go
// internal/lifecycle/group.go（L0，零业务依赖）
type Group struct { mu sync.Mutex; loops []*loop; closed bool }

// Go 启动一个可停止的循环并登记（重复 Stop 安全；Stop 后不再启动）。
func (g *Group) Go(name string, fn func(stop <-chan struct{}))

// StopAndWait 统一 close 全部 stop 通道并等待全部 goroutine 退出（幂等）。
func (g *Group) StopAndWait()
```

**收益（可量化）**：

| 指标 | 现在 | 之后 |
|---|---|---|
| `volumeDeps` 循环字段 | 10 | **1**（`loops *lifecycle.Group`）|
| `closeBackgroundOnce` 关闭分支 | 6 段 `if+close` | **1 行** `h.loops.StopAndWait()` |
| `Close()` 的 `Wait()` | 5 行 | **0**（并入 StopAndWait）|
| 新增循环成本 | 2 字段 + 2 接线 | **1 行 `h.loops.Go(...)`** |

**为什么放 `internal/`**：不含任何 sproxy 业务类型（只用 `chan`/`WaitGroup`/`sync`），
`cmd/*` 与 `pkg/*` 都可消费；不需要进 `pkg/`（没有跨 module 消费方）。

**风险**：停机顺序敏感（`uploadingStop` 必须在 UploadStore 之前关）。方案：`Group.Go`
接受**显式顺序**（登记序 = 关闭序，倒序关闭可选），或保留 `uploadingStop` 在 `coreDeps`
不动（先只收敛 5 个同构循环）—— **建议先做后者**（零顺序风险）。

**验收**：`handlers_lifecycle_test.go` 断言「StopAndWait 幂等 + 全部 goroutine 退出
（用 `atomic` 计数）+ Stop 后 Go 不再启动」。

> **实施结果（2026-12-13）**：P5-A 已落地（`internal/lifecycle`，5 循环，`volumeDeps` 43→34）；
> P5-B **第一步**已落地（`quotaState` 收敛 7 个配额/staging 字段，34→**28**，并入 `handlers.go`
> 以避开 R78 files 上限）；**第二步（globalRoot/globalPool/tenants/quotaWaitTimeout 并入）经评估不做**
> —— 实测 47 处调用点 + 8 个测试文件换 3 个字段，收益/风险不划算（判据：重构收益 > 调用点×评审风险）。

### P5-B（中风险）：`pkg/server/quotastate` —— 配额状态单一持有者

把 §2.3-B 的 14 字段 + 4 锁收敛为一个类型：

```go
// pkg/server/quotastate（装配态持有者，非域策略）
type State struct{ … }
func (s *State) Scope(owner string) *quota.Scope          // = 现 quotaScopeFor
func (s *State) Bucket(owner, bucket string) *quota.Scope
func (s *State) StagingScope(owner string) *quota.Scope
func (s *State) StagingTracker(owner string) *quota.StagingTracker
func (s *State) Tenants() *storage.TenantCache
func (s *State) WaitTimeout() time.Duration
```

**收益**：`volumeDeps` 43 → **~15**；配额锁与状态同源（现在 4 个锁分散在 God-group 里，
「哪把锁保护哪些 map」只能靠读代码）。

**风险**：热路径（`quotaScopeFor` 每次写都调）—— 必须先做**行为等价测试**
（`-race` + 现有 quota 用例），且不改签名（保留 `h.quotaScopeFor` 一行转发）。

### P5-C（可选）：`volume.Access` —— 卷访问单句柄

把 `VolSet` + `TenantFor` + `Volumes` + `Allowed` 打包为一个句柄注入（`Resolver` 已是其中
一半）。**收益有限**（46 → ~28 注入点），且要动 22 个域包 ⇒ **排最后，按需**。

---

## 5. 不做的事

| 不做 | 理由 |
|---|---|
| 继续按行切 `volumes_api.go` / `routes_setup.go` | 判据 26：51/86 个 `h.` 依赖 = 装配 adapter |
| 把 `volumeDeps` 拆成更多**分组**（仅换名字） | 只转移复杂度，不改「状态与锁同源」这一实质 |
| 把 `Handlers` 改成接口注入（DI 容器） | 与现有 `Deps` 分组等价，收益低、改动面巨大 |
| 为 P5-A 引入第三方库（如 oklog/run） | 标准库足够（`chan`+`WaitGroup`+`sync.Once`）|

---

## 6. 分片与验收

| 片 | 内容 | 验收指标 |
|---|---|---|
| P5-A | `internal/lifecycle` + 5 个循环迁移 | `volumeDeps` 循环字段 10 → **1**；`closeBackgroundOnce` 分支 6 → **1**；新增用例（幂等/全退出/Stop 后不启动）+ 变异命中 |
| P5-B | `pkg/server/quotastate` + 14 字段迁移 | `volumeDeps` 43 → **≤16**；`quotaScopeFor` 保持 1 行转发；`-race` 全绿；行为等价测试（新旧对照）|
| P5-C（按需）| `volume.Access` | 卷/解析注入点 46 → **≤30**；域包逐个迁移，每 PR 2–3 包 |

**每片都必须**：`go build` / `make lint` / `archcheck`（含 R78 预算、R81 变体棘轮）/
相关包 `-race` / 变异验证命中。
