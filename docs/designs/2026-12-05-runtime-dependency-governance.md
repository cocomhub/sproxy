# 运行时依赖治理：是否需要抽象 `runtime` 包

> 状态：**分析 + 方案对比（结论：不建全局 runtime 包）** · 2026-12-05
> 前置：`docs/designs/2026-12-05-server-assembly-slimming.md`（装配根瘦身，实测判据）

用户提出的方案是「抽象出 `runtime` 包负责所有运行时管理，便于各包汇总基础依赖」。
本文用实测数据回答：**可行，但不是最优**；推荐**方案 C（容器分层 + 域私有 runtime）**。

## 1. 现状数据（`pkg/server/deps.go`，2026-12-05 实测）

| 指标 | 数值 |
|---|---|
| `Handlers` 聚合字段 | **116** |
| `xxxDeps` 分组 | 13 |
| **被 ≥5 个文件使用的字段** | **15** |
| **被 1 个文件使用的字段** | **49**（42%） |

### 1.1 高频字段（跨域共享面）

| 字段 | 使用文件数 | 类型 | 类型归属层 |
|---|---|---|---|
| `logger` | **51** | `*slog.Logger` | 标准库 |
| `volSet` | **44** | `*registry.Set` | `pkg/volume/registry` ✅ 已在 `pkg/` |
| `cfgPtr` | **26** | `*atomic.Pointer[Config]` | **装配根私有** |
| `storageMgr` | 10 | `*capacity.StorageManager` | `pkg/storage/capacity` ✅ |
| `cacheWiring` | 9 | `*cacheWiring` | **装配根私有** |
| `metrics` | 9 | `*metrics.Metrics` | `pkg/server/metrics` ✅ |
| `credentialRing` | 8 | `*accesskey.Ring` | `pkg/accesskey` ✅ |
| `globalRoot` | 8 | 存储根 | `pkg/storage` ✅ |
| `quotaWaitTimeout` | 7 | `time.Duration` | 配置值 |
| `cloudMgr` | 7 | `*cloud.CloudDownloadManager` | `pkg/cloud` ✅ |
| `alertEngine` | 7 | `*alerts.Engine` | `pkg/server/alerts` ✅ |
| `routeTable` | 6 | `*hub.MeshRouteTable` | `pkg/tunnel/hub` ✅ |
| `scheduler` | 6 | `*scheduler.Scheduler` | `pkg/server/scheduler` ✅ |
| `shareStore` | 5 | `share.StoreIface` | `pkg/server/share` ✅ |
| `tenants` | 5 | 租户表 | `pkg/storage` ✅ |

### 1.2 ★ 决定性观察

**15 个高频字段里，14 个的类型已经定义在合适的层**（`pkg/` 或 `pkg/server/<sub>`），
只有 `cfgPtr` 与 `cacheWiring` 是装配根私有类型。

⇒ **「类型该放哪」这个问题，实际上已经解决了。**
真正未解的是：**实例由谁持有、生命周期由谁管、域包如何拿到它而不反向依赖装配根**。

这也解释了本会话两次回滚（`hub` / `meta`）的根因：
卡点不是类型缺失，而是**共享状态容器（`volSet` / `auditJobs` / `jobFor`）的访问器长在装配根上**。

## 2. 三个候选方案

### 方案 A：全局 `pkg/server/runtime` 包（用户提议）

```go
package runtime   // pkg/server/runtime

type Runtime struct {
    Logger       *slog.Logger
    VolSet       *registry.Set
    StorageMgr   *capacity.StorageManager
    // ... 15+ 个共享能力
}
func (r *Runtime) VolSetOrNil() *registry.Set   // nil 安全访问器
```

各域包 `import runtime` 并持有 `*runtime.Runtime`。

| 维度 | 评价 |
|---|---|
| ✅ 统一注入点 | 装配根只构造一个 `Runtime`，各域 `New(rt)` |
| ✅ nil 语义单点 | 访问器集中，未装配语义只定义一次 |
| ❌ **成为新的 god object** | 15+ 字段的中央结构体 = 装配根换了个名字，域包与它**全耦合** |
| ❌ **生命周期无处安放** | `cacheWiring`（有 Close）、`scheduler`（有 Start/Stop）、`cloudMgr`（有 Shutdown）**生命周期不同**，塞进一个结构体后谁负责按序关闭？必然退化成「装配根仍要管」 |
| ❌ **测试成本上升** | 域包测试要构造 `Runtime`（15 字段），要么全 nil 要么造全套 ⇒ 比现在的窄 `Deps` 更重 |
| ❌ **扩展性反向** | 新增一个共享能力要改 `Runtime`（公共类型）⇒ 所有域包重新编译；而 `Deps` 是每域独立的私有契约 |
| ❌ **依赖方向模糊** | `runtime` 依赖 `pkg/server/{metrics,alerts,scheduler,share}` ⇒ 域包依赖 `runtime` 就等于**间接依赖所有兄弟域包**，R6 形同虚设 |

**结论：不推荐。** 它把「装配根的 116 字段」压缩成「runtime 的 15 字段」，
但把耦合从**单点（装配根）**扩散到**全图（每个域包 → runtime → 所有兄弟）**。

### 方案 B：每域私有 runtime（照 `pkg/files` 现有模板）

`pkg/files/runtime.go` 已经这么做了：私有 `runtime` struct（**包内不可导出**）+ 能力接口 + Option 构造 + nil 安全访问器。

| 维度 | 评价 |
|---|---|
| ✅ 已验证 | `pkg/files` 是这个形态且工作良好 |
| ✅ 零跨域耦合 | 每域 `Deps` 只收自己用的 3~10 个 |
| ✅ 测试轻 | 域测试只造自己的 `Deps` |
| ❌ **不解决共享容器** | 每个域各自持有一份 `*registry.Set` 指针（共享同一实例，但**装配者要逐个填**） |
| ❌ **装配根仍是唯一知道全部的地方** | 装配根要写 N 个 `New(Deps{...})`，每个填 5 个函数 ⇒ 只是搬了样板 |

**结论：可作为「域内形态」的默认（已在用），但单独不够** —— 它没解决「谁来填这些 Deps」。

### 方案 C（推荐）：容器分层 + 域私有 runtime + 装配根做「一次性折叠」

三层职责，各自单一：

| 层 | 职责 | 落点 |
|---|---|---|
| **容器层** | 持有**有生命周期**的共享实例（卷集合、存储管理、凭据环、缓存池、作业注册表、调度器） | 已在 `pkg/` 或 `pkg/server/<x>`（`registry`/`capacity`/`accesskey`/`cache`/`scheduler`） |
| **域层** | 每域私有 `Deps`（函数类型窄接口，3~10 个），实现 + `Routes()` | `pkg/server/<domain>` |
| **装配层** | 构造容器 → 按序启动/关闭 → 把容器**折叠成每域的 Deps 函数** | `pkg/server`（**不含业务逻辑**） |

关键点：

1. **不新增中央结构体**：共享能力由**各自的容器包**持有（已经是现状），装配根只是**引用**它们；
2. **域 `Deps` 用函数类型而非接口/指针**：`VolSet func() *registry.Set` —— 这样
   - 域包不依赖容器包的具体装配态（只要签名）；
   - 测试传闭包即可；
   - 惰性求值 ⇒ 装配顺序不受限（`RegisterRoutes` 期容器未就绪也不 panic）；
3. **生命周期由装配根统一按序管理**（`cleanups []func()` 已有），容器自己有 `Close()/Stop()`；
4. **`cfgPtr` 保持 atomic 快照语义**（它是热更新点，**不应**被塞进 runtime 变成可变字段）。

## 3. 判据：什么时候该「上移到容器」，什么时候该「留域内」

| 信号 | 处置 |
|---|---|
| 字段被 **≥3 个域**使用，且**有生命周期**（Close/Stop/Start） | 上移到 `pkg/<domain>` 或 `pkg/server/<x>` 容器，域经 `Deps` 函数取 |
| 字段被 **≥3 个域**使用，**无状态/单向**（logger、metrics、clock） | 保持为**每域 `Deps` 的一项**（不要为此建包） |
| 字段被 **1~2 个文件**使用（49 个字段，42%） | **跟着域走**：搬 handler 时一起走，`Deps` 里 1 项 |
| 字段是**热更新快照**（`cfgPtr`） | 保持 `atomic.Pointer`，**不进任何 runtime**（避免"读到的配置"与"快照"语义混淆） |
| 字段是**装配根私有装配态**（`cacheWiring`） | 拆出**容器**（`pkg/volume/cache` 已有池/窗口概念）或留在装配根只做接线 |

## 4. 分阶段路径（每阶段独立可发布）

### P1：容器归属清单（**只写文档 + 门禁，不改代码**）

- 产出「共享容器清单」：字段 → 使用文件数 → 当前类型层 → **生命周期** → 归属结论；
- 新增门禁：`deps.go` 新增字段若被 ≥3 个域使用且**有生命周期**，必须登记该清单并声明归属
  （防止再来一个 `auditJobs` 式的"根包私有共享容器"）。

> 这一步直接解决本会话两次回滚暴露的问题：**先定容器归属，再搬 handler**。

### P2：容器就位（逐容器，风险低）

优先处理**已经跨 ≥5 域但仍长在装配根**的：
- `auditJobs` / `jobFor`（作业注册表，被 meta/audit/backup/verify 使用）→ `pkg/server/jobreg`
- `cacheWiring` → 并入 `pkg/volume/cache`（已有池/窗口/状态概念）

每搬一个容器，装配根减一层，域包获得独立的 `Deps` 取值点。

### P3：域下放（按 §2 方案 C 的判据推进）

域 `Deps` 全部是函数类型；装配根只做「容器 → 闭包」的折叠。

### P4：装配根目标

| 指标 | 现状 | 目标 |
|---|---|---|
| 非测试行数 | 36,754 | ≤ 4,000 |
| 字段数 | 116 | ≤ 30（容器引用 + 装配态） |
| 业务逻辑 | 大量 | **0**（只剩构造/注册/生命周期） |

## 5. 反模式（明确禁止）

| 反模式 | 为什么错 |
|---|---|
| **`pkg/server/runtime` 中央结构体** | god object；把单点耦合扩散为全图耦合；生命周期混杂 |
| **`runtime` 包 export 15+ 字段** | 任何新增能力都改公共类型 ⇒ 全量重编译；且域包能访问到**它不该知道的**能力 |
| **把 `cfgPtr` 塞进 runtime** | 配置热更新靠 `atomic.Pointer` 快照；放进可变结构体会诱使"读一次缓存起来"的 bug |
| **域包 import `pkg/server`（哪怕是 runtime）** | R6 直接失效；且 `runtime` 引用兄弟域包 ⇒ 隐式环 |
| **为无状态能力建包**（如 `clock`、`logger`） | 每域 `Deps` 里一项就够；建包只是增加跳转 |

## 6. 结论

| 问题 | 回答 |
|---|---|
| 「抽象 runtime 包」可行吗？ | **技术上可行，但会造成 god object 与生命周期混乱** |
| 有更好方案吗？ | **有：方案 C（容器分层 + 域私有 Deps 函数）** |
| 核心判断 | 真正的瓶颈是**共享容器的归属与生命周期**，不是「类型放哪」（14/15 已就位） |
| 立即行动 | **P1：写容器清单 + 门禁**（不改代码），再按 P2 逐容器上移 |

**最小可行改进**：先做 P1 —— 一张「共享容器归属表」+ 一条门禁，
就能把「每拆一个域都要现场判断」变成「查表执行」，并防止新的根包私有共享容器出现。
