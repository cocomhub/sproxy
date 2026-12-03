# 缓存「按原始文件聚合 + 分块进度网格」设计（secretdata 优先，能力通用）

- 状态：**已评审通过（2026-12-01），P1 实施中**
- 目标读者：sproxy 维护者
- 相关：`docs/api.md`（缓存运维面）、`pkg/volume/cache`、`pkg/volume/secretdata`、
  `pkg/cryptox/shardseal`、`pkg/cloud/task_progress.go`、`web/static/cloud-tasks.js`

## 1. 目标与非目标

### 目标
1. **按原始文件聚合**：缓存面板对 secretdata 卷（wrapper）默认以**原始明文文件**为单位展示，
   而不是按 `<dataSeg>/<chunkFileName>` 的密文 blob 逐条罗列。
2. **分块进度网格**：点开某文件后看到的是**块进度网格**（不是二进制内容），每格有明确状态：
   已完成 / 下载中 / 等待 / 已完成但未填满 / 失败 / 跳过 / 未知。
3. **语义化位置**：网格横轴是**原始文件的逻辑偏移**（`offset`、`长度`、`区块序号`、
   `00:12:34.500` 形式的时间位点可选），hover/详情展示该区间对应的**物理落点**
   （目标卷 + 密文 blob 路径 + blob 内偏移），并给出易读的「原始文件第 N 块 / 第 X–Y 字节」。
4. **通用能力**：网格模型与渲染做成 pkg + JS 双端共享实现，云下载任务（已有一版块矩阵）、
   后续分块上传/转存等进度都复用它（P2 起逐项迁移）。

### 非目标
- 不做二进制内容查看（已有 `GET .../entry` 的 hex+ASCII，保持现状，**不**放进本视图）。
- 不在本阶段做「缓存预热 / 按块预取」等写操作。
- 不改缓存条目的物理布局、窗口大小（4 MiB）、blocklet 大小策略。
- 不改 cloud 下载内核；只做可视化层复用（P2）。

## 2. 事实依据（现状，代码指针）

| 事实 | 位置 |
| --- | --- |
| 缓存条目 = `(owner, volume, path)` + 可选 `Part{Window, Off, End}`；`Off/End` 是**blob 内**偏移 | `pkg/volume/cache/entry.go:41` |
| 区间读窗口固定 **4 MiB** 对齐 | `pkg/volume/cache/cachedfs.go:55` |
| secretdata 分块 meta：`ChunkInfo{FileName, Offset(原文件偏移), OrigSize, EncSize, Blocklets[]}` | `pkg/cryptox/shardseal/meta.go:47` |
| blocklet：`{Offset(原文件绝对偏移), Size(明文), EncOffset(blob 内密文起点), EncSize}` | `pkg/cryptox/shardseal/meta.go:85` |
| 密文 blob 物理路径 = `path.Join(dataSeg(e), chunk.FileName)`（目标卷相对路径） | `pkg/volume/secretdata/fs.go`（`OpenRangeRead` / `readChunkBlob`） |
| 索引快照含 `Rel/DirSeg/DataDir/Size/MetaName`（**不含 meta**，冷结构惰性加载） | `pkg/volume/secretdata/index_snapshot.go:76` |
| 云任务已有「块矩阵」投影（状态/位图），但渲染与缓存面板各自实现 | `pkg/cloud/task_progress.go`、`web/static/cloud-tasks.js` |

**关键结论**：blob 内密文区间 ↔ 原文件明文区间的映射是**纯算术**（`EncOffset/EncSize` ↔
`Offset/Size`），**无需解密**，所以「已缓存但未填满」可以精确到字节。

## 3. 通用能力：`pkg/progressgrid`

### 3.1 数据模型（与消费者无关）

```go
// State 是块状态（全仓统一词汇；消费者只做映射，不新造同义词）。
type State string

const (
    StatePending   State = "pending"   // 等待（尚未开始）
    StateActive    State = "active"    // 进行中（下载/写入/校验中）
    StateDone      State = "done"      // 已完成（区间被完整覆盖）
    StatePartial   State = "partial"   // 已完成但未填满（有字节但未覆盖整格）
    StateFailed    State = "failed"    // 失败
    StateSkipped   State = "skipped"   // 跳过（策略决定不做）
    StateUnknown   State = "unknown"   // 未知（元数据缺失/不可判定）
)

// Cell 是一个网格单元（逻辑区间）。
type Cell struct {
    Index  int    `json:"index"`
    Offset int64  `json:"offset"`  // 逻辑（原文件）偏移
    Length int64  `json:"length"`
    Filled int64  `json:"filled"`  // 已覆盖字节（0..Length）
    State  State  `json:"state"`
    // Refs 是该单元背后的物理落点（缓存条目/分块/请求），供 hover 展示。
    Refs []Ref `json:"refs,omitempty"`
    Note string `json:"note,omitempty"`
}

// Ref 是物理落点（不携带内容）。
type Ref struct {
    Volume   string `json:"volume"`            // 物理卷（如 mydisk）
    Path     string `json:"path"`              // 物理路径（密文 blob 或普通文件）
    Offset   int64  `json:"offset,omitempty"`  // 物理内偏移
    Length   int64  `json:"length,omitempty"`
    State    State  `json:"state,omitempty"`   // 该物理片段自身的状态
    Kind     string `json:"kind,omitempty"`    // window|whole|chunk|blocklet
}

// Grid 是整份文件的网格投影。
type Grid struct {
    Total      int64  `json:"total"`       // 逻辑文件大小
    Basis      int64  `json:"basis"`       // 单元粒度（字节）
    Cells      []Cell `json:"cells"`
    Covered    int64  `json:"covered"`     // 已覆盖字节（Σ filled）
    CoverageBP int    `json:"coverage_bp"` // 覆盖率（万分比，避免浮点）
    Truncated  bool   `json:"truncated"`   // 单元数超上限（见 §3.3）
}
```

### 3.2 构造 API

```go
type Builder struct{ /* total, basis, cells, refs */ }

func New(total, basis int64) *Builder
func (b *Builder) SetRange(offset, length int64, st State, ref *Ref)  // 覆盖/部分覆盖
func (b *Builder) AddRef(offset, length int64, ref Ref)              // 只登记物理落点
func (b *Builder) Finish() Grid
```

规则：
- 单元状态由**覆盖率**决定：`filled == 0` ⇒ `pending`；`0 < filled < Length` ⇒ `partial`；
  `filled == Length` ⇒ `done`。调用方可用 `SetRange(..., StateActive, ...)` 显式覆盖
  （下载中/失败优先于覆盖率推断）。
- `AddRef` 不改变状态，只补充 hover 信息（例如同一逻辑区间被两个物理 blob 覆盖：窗口+整块）。
- 单元上限 `maxCells = 8192`（超限 ⇒ 自动放大 `Basis`（2× 递增）并置 `Truncated`），
  保证 100 GiB 文件也能渲染（8192 × 16 MiB）。

### 3.3 JS 渲染（`web/static/progress-grid.js`）

纯函数 + 一个 DOM 装配函数：

- `pgLayout(grid)` → `{cols, rows, cells:[{x,y,cls,title}]}`（纯函数，Node 可测）；
- `pgLegend()` → 状态→中文文案/颜色（单一事实源，cloud/缓存共用）；
- `pgRender(el, grid, opts)` → 渲染 CSS Grid + 状态色 + hover tooltip（`title` 与详情卡）。

**云任务迁移（P2）**：`cloud-tasks.js` 现有块矩阵改为调用 `pgRender`（保留其原有数据源
`task_progress.go` 的 `BlockMatrix`，经适配函数映射到 `Grid`）。同一 PR 内不动下载内核。

## 4. 映射层：`BlobResolver` 可选能力（secretdata 实现）

### 4.1 能力接口（放能力包，避免装配层硬编码）

`pkg/sync`（与 `WriteIfAbsent`/`RangeReader` 同族，可选能力 + `Assert*`）：

```go
// BlobToLogicalResolver 把「密文卷上的物理 blob 路径」映射回原始文件与区间。
type BlobToLogicalResolver interface {
    ResolveBlob(ctx context.Context, physicalPath string) (BlobMapping, error)
}

type BlobMapping struct {
    LogicalVolume string  // wrapper 卷名（如 baidu）
    LogicalPath   string  // 原始逻辑路径（用户可见）
    FileSize      int64
    ChunkIndex    int
    ChunkOffset   int64   // 该 chunk 在原文件中的起始偏移
    ChunkOrigSize int64
    // Ranges 是 chunk 内「密文区间 ↔ 明文区间」的映射表（来自 Blocklets，纯算术）。
    Ranges []BlobRange
}

type BlobRange struct {
    EncOffset int64  // blob 内密文起点
    EncSize   int64
    OrigOffset int64 // 原文件明文起点
    OrigSize   int64
}
```

- `AssertBlobToLogical(fs sync.FS) (BlobToLogicalResolver, bool)`；
- 所有透明装饰器必须转发（R21/R24：加入 `DecoratorCapabilities` 编译期断言）；
- `ErrBlobUnresolved`（哨兵）：元数据缺失/容器候选超限 ⇒ 调用方降级为 blob 视图并说明原因。

### 4.2 secretdata 实现（懒解析 + 有界）

`SecretdataFS.ResolveBlob(ctx, blobPath)`：

1. `blobPath` 形如 `<dataSeg>/<chunkFileName>`；用索引（`rel → dirSeg/dataDir`）找到
   **容器前缀匹配**的候选文件集合（`dataSeg(e) == dirPrefix`）。
2. 候选数 > `maxContainerCandidates = 64` ⇒ 返回 `ErrBlobUnresolved`（附原因
   `too_many_candidates`），避免一次请求加载上百份 meta。
3. 对候选文件**惰性加载 meta**（`ensureEntryMeta`，已有并发闸），查 `Chunks[].FileName == basename`；
   命中即构造 `BlobMapping`（含 Blocklets → `Ranges`）。
4. **结果缓存**：`map[dataSeg]map[blobName]BlobMapping`（LRU，容量 4096；写/改名/删除/GC
   使该容器失效）。缓存只存映射（字节级元数据），不存内容。
5. 失败原因分类（供 UI 文案）：`meta_missing` / `chunk_not_found` / `too_many_candidates`。

### 4.3 装配

`cmd/sproxy` 装配 secretdata 卷时，把该 wrapper 的 resolver 登记到
`map[物理卷名]resolver`（同一物理卷可能被多个 wrapper 指向 ⇒ 取第一个并 WARN 说明歧义）；
缓存运维面按条目 `entry.Volume` 查 resolver。未登记 ⇒ 走「非 secretdata」路径（§5.2）。

## 5. HTTP API（admin，沿用 `requireCacheAdmin`）

### 5.1 按文件聚合列表

`GET /api/cache/pools/{name}/files?volume=&prefix=&limit=&offset=`

```json
{"pool":"mydisk-cipher","total":3,"files":[
 {"volume":"mydisk","logical_volume":"baidu",
  "path":"jav/makers/prestige/…/ABP-001 水咲ローラ….mp4",
  "size":199123673,"cached_bytes":209715200,"coverage_bp":10000,
  "entries":12,"unresolved":0}]}
```

- secretdata：条目经 resolver 聚合到 `(logical_volume, logical_path)`；`unresolved>0` 的文件
  仍显示，并标注「N 条物理条目未能解析（原因）」。
- 非 secretdata：`path` = 条目路径去掉窗口后缀（窗口条目按文件聚合），`logical_volume` = 物理卷。

### 5.2 单文件网格

`GET /api/cache/pools/{name}/file?volume=&path=&basis=`

```json
{"volume":"mydisk","logical_volume":"baidu","path":"jav/…/ABP-001 ….mp4",
 "size":199123673,"basis":4194304,
 "grid":{"total":199123673,"basis":4194304,"covered":209715200,"coverage_bp":10000,
   "cells":[{"index":0,"offset":0,"length":4194304,"filled":4194304,"state":"done",
     "refs":[{"volume":"mydisk","path":"s/ab12/cd34/9f8e…","offset":0,"length":4194304,"kind":"window"}]}],
   "truncated":false},
 "unresolved":[{"physical":"s/ab12/cd34/ffff…","reason":"meta_missing"}]}
```

- `basis` 缺省 = 4 MiB（缓存窗口）；可选 `blocklet`（按 blocklet 明文边界切分，仅 secretdata，
  单元数上限同样 8192，超限回落到 4 MiB）。
- 网格状态映射（缓存消费者）：
  - 条目 `state=clean` 且覆盖整格 ⇒ `done`；窗口片段部分覆盖 ⇒ `partial`；
  - 条目 `state=awaiting_upload` ⇒ `partial`/`done` 但 `refs[].state=awaiting_upload`（UI 用黄框提示
    「尚未补传」）；
  - 未命中任何条目 ⇒ `pending`；
  - 无 resolver / 解析失败 ⇒ 该格 `unknown` + `unresolved` 说明。
- 非 secretdata 卷：`path` 为文件路径，refs 指向普通缓存条目（窗口/整块）。

## 6. UI（缓存面板）

新增「**按原始文件**」标签（默认对 secretdata 卷启用）：

1. 文件表：语义路径（`baidu:jav/…/ABP-001 ….mp4`）、大小、缓存覆盖率、条目数、未解析数。
2. 点击 → 网格视图：
   - 顶部：文件信息 + 覆盖率 + 图例（已完成/部分/进行中/等待/失败/未知）；
   - 网格：每格 = 一个 `basis` 区间，`title` 展示「第 N 格 · 逻辑 0–4 MiB · 已缓存 3.2 MiB（80%）
     · 物理 s/ab12/…@0–3.2MiB」；
   - 侧栏/抽屉：选中格的明细（逻辑区间、物理落点列表、条目状态）；
   - 未解析条目单独列表（含原因），不静默隐藏。
3. 语义化位置：`formatLogicalRange(offset,length)` → `00:12:34.500 – 00:12:38.500`（若有
   duration meta）或 `第 3 块 · 8.0–12.0 MiB`；路径分段加粗/折叠（长路径中间省略）。

## 7. 分阶段交付

| 阶段 | 内容 | 独立 PR |
| --- | --- | --- |
| **P1（本设计主体）** | `pkg/progressgrid` + JS 渲染器 + `BlobResolver`（secretdata）+ 两个 API + 缓存面板「按原始文件」视图 + 测试 | 是 |
| **P2** | 云下载任务详情改用 `progressgrid`（数据源不变），删除 cloud 侧重复渲染 | 是 |
| **P3** | 分块上传 / 转存进度接入（如需要） | 按需 |

## 8. 测试计划

- Go 单测：`progressgrid` 覆盖率/部分/显式状态/单元上限放大；`BlobResolver` 映射算术
  （blocklet 部分重叠、padding 段、chunk 边界）；候选超限与 meta 缺失的降级；
  `DecoratorCapabilities` 转发（变异：不转发 ⇒ R24 红）。
- API 测试：聚合列表（secretdata/非 secretdata）、网格 JSON 形状、`basis=blocklet` 回落、
  权限 403、池不存在 404。
- JS 单测：`pgLayout`（列数/行数/状态类）、`pgLegend`、`formatLogicalRange`。
- Playwright：进入缓存面板 → 文件表渲染（语义路径）→ 点开网格 → hover title 含逻辑/物理位置 →
  未解析条目可见（受控 route mock）。
- 变异验证：把 `filled` 恒等于 `Length`（丢 partial）⇒ 网格用例红；把 blob→orig 映射去掉
  `EncOffset` 偏移 ⇒ 区间断言红。

## 9. 风险与取舍

| 风险 | 处置 |
| --- | --- |
| meta 加载开销（大文件 meta 数十 MB） | 只在打开「按原始文件」视图时按容器惰性加载；单请求候选 ≤64、总耗时 ≤2s，超限降级为 blob 视图并说明 |
| 一个 blob 命中多个文件（理论上不应发生） | 返回 `ambiguous`，UI 标注，不猜测 |
| 非 secretdata 卷语义 | 复用同一视图（`logical_volume == volume`），无 resolver 时按条目路径聚合 |
| 单元数爆炸（100 GiB / 256 KiB = 40 万格） | `maxCells=8192` 自动放大 basis + `truncated` 标记 |
| 权限 | 全部 admin；只回显路径/偏移/状态，不回显内容 |

## 10. 已确认决策（2026-12-01 评审通过）

1. **网格粒度 = 4 MiB**（与缓存窗口对齐）+ 格内**填充比例**；hover 展示 blocklet 级细节
   （不提供 blocklet 全局网格切换）。
2. **未解析条目 = `unknown` + 原因**：网格格标 `unknown`，另有未解析列表（`meta_missing` /
   `too_many_candidates` / `ambiguous`），不静默隐藏。
3. **不显示视频时间位点**：只给「第 N 块 · 字节区间 · 百分比」（不依赖 duration meta）。
4. **P1 先合并，P2 另开 PR**（云任务迁移不并入本轮）。
