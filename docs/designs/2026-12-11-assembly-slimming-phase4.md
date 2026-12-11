# 装配根瘦身 Phase 4：把「存储上下文解析」抽出装配根

<!-- Copyright 2026 The Cocomhub Authors. All rights reserved. -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

> **状态**：设计（待实施）。承接 `2026-12-05-server-assembly-slimming.md`（Phase 1–3 已落地）。
> **触发**：Phase 1–3 下放 32 个域包后，装配根从 153/38,746/630 降到 126/20,629/454，
> 但**继续拆包的边际成本没有下降** —— 本文件用实证数据解释原因，并给出针对性方案。

---

## 1. 经验总结（Phase 1–3 的 34 个 PR，实证教训）

| # | 教训 | 证据 |
|---|---|---|
| 1 | **依赖数是最可靠的领域边界信号**（判据 26） | ≤5 拆出成功；>10 全是装配 adapter（`volumes_api.go` 51 refs / `routes_setup.go` 86 refs）|
| 2 | **「一次性搬完（源码 + 测试）」比分批容易** | 分批制造"残留符号"假象（判据 21）|
| 3 | **搬域不得改对外可见行为**（判据 32） | 把 `{"error":"sync not configured"}` 译成中文 ⇒ 3 个 UI E2E 红 |
| 4 | **nil 安全是三层**（接收者 / Deps 字段 / 闭包内） | 45+ 个 nil 缺口，几乎全部由"补测试"发现（判据 42）|
| 5 | **补测试是最有效的缺陷发现手段** | 本会话补 13 包覆盖，抓到 10 个真实缺陷 |
| 6 | **薄转发类型必须 nil 安全**（判据 39） | `dav_wiring.go` 零值 policy ⇒ 4 个 WebDAV/S3 用例 500 |
| 7 | **值注入 Deps 后必须重接线**（判据 30） | `SetShareStore` / `AttachVolumeSettingsStores` 各踩一次 |
| 8 | **不要因一个类型引用成环就拆同一领域**（判据 38） | `uservolumeview` 创建后又合并回 `uservolume` |

**第 9 条是本次新增的，也是 Phase 4 的起点：**

> **9. 拆包成本由「注入样板」决定，不由文件行数决定。**
> 每下放一个域，装配根要为它写 3–5 个"只差签名"的能力适配器；域的复杂度并不高，
> 但样板是线性叠加的 —— 45 个域包已经积累了 137 个能力名、81 个解析类注入点。

---

## 2. 实证数据（2026-12-11 采集，`origin/master`）

### 2.1 装配根现状

```
pkg/server 非测试：126 文件 / 20,629 行
pkg/server 测试：  358 文件 / 78,010 行
域包子包：         45 个
```

最大文件（非测试）及其**真外部依赖数**（`h.<field>` 去重引用）：

| 文件 | 行数 | 函数 | `h.` 依赖 | import |
|---|---|---|---|---|
| `volumes_api.go` | 1291 | 54 | **51** | 25 |
| `volumes.go` | 1046 | 44 | 24 | 20 |
| `routes_setup.go` | 1016 | 28 | **86** | 32 |
| `register_handler.go` | 964 | 29 | 30 | 16 |
| `handlers.go` | 847 | 51 | 61 | 24 |
| `routes.go` | 731 | 12 | 46 | 46 |
| `volumes_mirror.go` | 656 | 20 | 29 | 17 |
| `metrics_handlers.go` | 612 | 31 | 26 | 17 |
| `archive.go` | 558 | 18 | 19 | 22 |
| `files_service.go` | 546 | 49 | 27 | 23 |

⇒ **按判据 26，这些都不该再拆**（>10 依赖 = 装配 adapter）。

### 2.2 域包的能力注入重复度（`Deps` 结构体 / 函数字段统计）

| 能力 | 出现在几个域包 | 域包 |
|---|---|---|
| `Logger` | **12** | cloudtasks, dav, externalops, externalsource, filesmeta, hubview, metaaudit, remotefs, s3, tiermanager, trash, verify |
| `VolSet` / `volSet` | **12** | backends, chunkrepair, externalops, externalsource, metaaudit, tiermanager, volumecache, share, uservolume, volumeexport, volumeinspect, volumesettings |
| `recordAudit` | **7** | backupview, share, syncview, uservolume, versioning, volumeexport, volumesettings |
| owner/tenant 解析族（`ownerOf`/`Owner`/`NormalizeOwner`/`normalizeOwnerFn`/`tenantFor`） | **13** | chunkrepair, eventbus, secretsview, uiprefs, volumeinspect, share, syncview, versioning, volumeexport, backends, meshview, trash, volumecache |
| `emitEvent` | 5 | chunkrepair, notify, secretsview, share, uiprefs |
| `Volumes`（卷列表视图） | 4 | cloudtasks, dav, remotefs, s3 |

**解析类能力的注入点合计 81 个，分布在 32 个域包**（45 个域包中的 71%）。

### 2.3 核心卡点：同一语义的 per-domain 变体

`owner + rel → (租户, 卷名)` 这条解析，在装配根被复制成 **4 个变体**：

```go
// volumes.go:953  —— 真身
func (h *Handlers) locateOwnerFile(owner, rel string) (*fileLocation, bool)

// files_service.go:361 —— 纯类型转换（fileLocation → files.FileLocation）
func (h *Handlers) locateOwnerFileForFiles(owner, rel string) (files.FileLocation, bool)

// verify_wiring.go:30 —— 纯字段拆包
func (h *Handlers) locateOwnerFileForVerify(owner, rel string) (*storage.Tenant, string, bool)

// versioning_wiring.go:80 —— **逐字委托** ForVerify
func (h *Handlers) locateOwnerFileForVersioning(owner, rel string) (*storage.Tenant, string, bool) {
	return h.locateOwnerFileForVerify(owner, rel)
}
```

同族的还有：

- `h.tenantFor(owner)` —— 一行转发 `h.tenants.TenantFor(normalizeOwner(owner))`
- `normalizeOwner(owner)` —— 薄封装 `storage.NormalizeOwner`（域包为此多注入了 10+ 次函数字段）
- `h.quotaScopeFor(owner, rel)` —— 依赖 `ensureTenantQuotaLocked`（装配态，暂不可搬）

**结论：域包拆不动的真正原因不是"域太大"，而是「解析入口只有一个、且挂在 God object 上」**，
于是每个域只能拿一个专门为它写的签名变体。

### 2.4 已有先例（同一模式已成功一次）

`pkg/volume/locate.go` 头注释：

> 「按显式卷名定位文件」的策略（**唯一实现**）。此前在 `pkg/files` 与 `pkg/server`
> 各写一份逐字相同的实现 …… 放 `pkg/volume` 的理由：只依赖 `Volume`/`storage.Root`。

⇒ Phase 4 就是把**同族的下一个策略**（「按 owner+rel 定位」）照同样方式收敛。

---

## 3. 方案

### 3.0 分层定位

| 能力 | 应放哪 | 理由 |
|---|---|---|
| `NormalizeOwner` | 域包**直接调** `storage.NormalizeOwner` | 已是导出纯函数，注入毫无必要 |
| `Locate(owner, rel) → Location` | **`pkg/volume`**（新增 `resolve.go`） | 与 `locate.go` 同族；`pkg/volume` 已依赖 `pkg/storage`，无环 |
| `TenantFor(owner)` | 同上 | `storage.TenantCache` 是 `pkg/storage` 类型 |
| `QuotaScopeFor(owner, rel)` | **暂留装配根** | 依赖 `ensureTenantQuotaLocked` 的配额桶装配态（判据 26：装配本质） |

为什么不是新包 `pkg/storagectx`：
- 已有 `pkg/volume` 承载同族策略（`locate.go` / `router.go` / `AllowedVolumes`），新增包会造成"两个地方都能定位"；
- 收敛原则 2：**缺口优先在既有能力包扩展**；
- 新包还要过 R79 命名对齐与 layers 登记，收益不如扩展。

### 3.1 P1：消除 `NormalizeOwner` 注入（免费，零风险）

**做什么**：域包内 `d.NormalizeOwner(x)` → `storage.NormalizeOwner(x)`；删除 `Deps` 里的
`NormalizeOwner` / `normalizeOwnerFn` / `ownerOf` 字段（若与 `storage.NormalizeOwner` 语义一致）。

**影响**：约 10 个域包 / ~20 个注入点。
**风险**：极低 —— `pkg/server.normalizeOwner` 本身就是 `storage.NormalizeOwner` 的薄封装
（本会话已确认，属"薄封装冒充领域函数"第 4 形态）。
**判据**：`grep -c "NormalizeOwner:" pkg/server/*_wiring.go` → 0。
**注意**：`ownerOf(owner) string` 在 `secretsview` 等包里可能带**额外语义**（空 owner → `"anonymous"`
或路径拼接），**必须先逐个核验再删**，不得盲替换。

### 3.2 P2：抽 `volume.Resolver`（主体）

```go
// pkg/volume/resolve.go
package volume

// Location 是「owner + 卷内相对路径」的解析结果。
type Location struct {
    VolumeName string             // 空串 = 未装配卷集（旧装配路径）
    Tenant     *storage.Tenant    // nil = 非法 owner / 缓存未装配（调用方 fail-closed）
}

// Resolver 是「owner+rel → 卷/租户」的**唯一实现**（装配根与 pkg/files 共用）。
type Resolver struct {
    router    *Router
    tenants   *storage.TenantCache
    defaultVolume func() string   // 默认卷名回填（装配态，函数注入；nil 安全）
}

func NewResolver(router *Router, tenants *storage.TenantCache, defaultVolume func() string) *Resolver

func (r *Resolver) Locate(owner, rel string) (Location, bool) // = 现 locateOwnerFile
func (r *Resolver) TenantFor(owner string) *storage.Tenant    // = 现 tenantFor
```

**逐字搬语义**（零行为变更）：

- `Locate`：`router.Locate` → 默认卷名回填（`loc.Volume == "" && defaultVolume != nil`）
- `TenantFor`：`tenants.TenantFor(storage.NormalizeOwner(owner))`，未装配 → `nil`

**装配根改动**：

- `handlers.go` 增加 `resolver *volume.Resolver`（在 `NewHandlers` 里构造一次）；
- `h.locateOwnerFile` / `h.tenantFor` 改为 **3 行委托**（保留调用点零改动）；
- 删除 `locateOwnerFileForVerify` / `locateOwnerFileForVersioning`（改注入 `h.resolver.Locate` 的
  窄包装，或直接给域包 `volume.Location` 签名）；
- `locateOwnerFileForFiles` 保留（仍是 `files.FileLocation` 类型转换），但实现改调 `resolver.Locate`。

**域包改动**（逐包，可并行）：`Deps` 从 `LocateOwnerFile + TenantFor (+ NormalizeOwner)` 收成
**一个** `Locate func(owner, rel string) (volume.Location, bool)`。

**收益**：81 个解析类注入点 → 约 35（-57%）；装配根 -4 个变体。

### 3.3 P3：收尾与门禁

- 删除 `pkg/server.fileLocation` 私有类型（改 `volume.Location`），除非有语义差异（`volumeName` 小写 ⇒ 改导出字段，逐点核验）。
- 新增门禁 **R81（同族变体棘轮）**：`internal/archcheck/sibling_variant_gate_test.go`
  —— 检测 `pkg/server` 里形如 `func (h *Handlers) XxxFor<Domain>(` 且函数体 ≤3 行、仅委托另一
  `h.Xxx` 的方法；数量登记在 `sibling_variants.tsv`，**只减不增**。
  理由：这类变体是"拆包成本"的计量单位，必须可观测。

---

## 4. 不做的事（明确边界）

| 不做 | 理由 |
|---|---|
| 继续按文件切开 `volumes_api.go` / `routes_setup.go` / `volumes.go` | 判据 26：`h.` 依赖 24–86，是装配 adapter |
| 把 `quotaScopeFor` 搬出装配根 | 依赖 `ensureTenantQuotaLocked` 的桶装配态；搬出去要把配额桶一起搬（另一个领域）|
| 把 `Logger` 收敛成全局单例 | AGENTS 7b：全局可变是 data race 源；12 次注入是**有意**的可测试化形态 |
| 新建 `pkg/storagectx` | 与 `pkg/volume/locate.go` 同族，应扩展现有包而非新增 |
| 一次性改 32 个域包 | 违背"每片可独立回滚"；按包分 PR，每 PR ≤3 个包 |

---

## 5. 验收指标

| 指标 | 现状 | P1 后 | P2 后 | 采集方式 |
|---|---|---|---|---|
| 解析类能力注入点 | 81 | ~61 | **≤35** | `cap_dup.py`（同 §2.2 口径）|
| `locateOwnerFile*` 变体数 | 4 | 4 | **1** | `grep -c "func (h \*Handlers) locateOwnerFile"` |
| `NormalizeOwner:` 注入 | ~10 | **0** | 0 | `grep -c "NormalizeOwner:" pkg/server/*_wiring.go` |
| 装配根非测试行数 | 20,629 | ~20,600 | ≤20,650（可略增，含 resolver 委托）| `wc -l` |
| 域包 import `pkg/storage` 的比例 | 部分 | 上升（预期）| — | 直接调 `NormalizeOwner` 的自然结果 |

> **注意**：P2 **不以"减少行数"为目标**（委托会持平）。目标是**降低后续拆包成本**（每个域少注入 2–4 个能力）。

---

## 6. 风险

| 风险 | 缓解 |
|---|---|
| `Locate` 语义漂移（默认卷名回填） | P2 先写**表驱动对照测试**：新旧两实现按同一夹具逐例断言相等，再接调用点 |
| 域包签名改动遗漏 | 每包改动后 `go build ./...`；`Deps` 字段删除后编译器会精确定位所有调用点 |
| `ownerOf` 带隐式语义 | P1 前逐个核验实现体（判据：函数体必须逐字等于 `storage.NormalizeOwner`）|
| `volume.Location.Tenant` 生命周期 | `*storage.Tenant` 由 `TenantCache` 持有，`Resolver` 不负责关闭（与现状一致）|

---

## 7. 分片清单（建议顺序）

| 片 | 内容 | 预估 |
|---|---|---|
| P1-1 | 核验 10 个 `ownerOf`/`NormalizeOwner` 语义 → 改直调 → 删字段 | 1 PR |
| P2-1 | `pkg/volume/resolve.go` + `Resolver` + 对照测试（**不接调用点**）| 1 PR |
| P2-2 | 装配根 `h.locateOwnerFile`/`h.tenantFor` 改委托 + 删 2 个变体 | 1 PR |
| P2-3..n | 域包逐个收成单 `Locate`（每 PR 2–3 包，按 §2.2 高频优先：volumecache → backends → chunkrepair → cloudtasks → uservolume → …）| 8–11 PR |
| P3-1 | 删 `fileLocation` + R81 棘轮门禁 | 1 PR |

合计约 **12–15 PR**；每片独立可回滚，且每片都有可量化的验收指标。
