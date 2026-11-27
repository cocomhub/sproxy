<!--
Copyright 2026 The Cocomhub Authors. All rights reserved.
SPDX-License-Identifier: Apache-2.0
-->

# 远程卷本地缓存卷（Cache Volume / Cache Pool）设计

> 状态：**设计待审**（2026-11-27）。决策人：用户。
> 关联：`pkg/sync`（FS 抽象与装饰器）、`pkg/volume/registry`（外部后端）、`pkg/volume/capacity`（容量记账）、
> `pkg/volume/secretdata`（块缓存现状）、`pkg/volumestate`（目录视图缓存）、`pkg/server`（装配与 HTTP 面）、
> `web/static`（卷控制台）。
> 前置阅读：`docs/secret-volume.md` §3.10、`docs/decorator-capability-forwarding.md`、`docs/gates.md`。

## 1. 背景与目标

云端存储（WebDAV / SFTP / FTP / S3 / baidupcs / federated）在当前实现中**读写全部直连远端**，
没有任何本地内容缓存。直接后果：

1. 下载/打开文件完全依赖带宽与远端 RTT；重复访问同一文件零收益。
2. `secretdata` 卷把单文件切成多块（`shardseal`），随机读需要多次远端 Range 请求；完整上传依赖带宽。
3. 现有 workaround 是 `secretdata` 私有的一套磁盘缓存（span 密文跨度 + stage 窗口），
   只能服务单一卷型，其他远程卷享受不到，且各自维护淘汰/清扫/配额逻辑。

**目标**：新增「缓存卷」能力——以**本地多个存储目录**组成缓存池，按远端路径 1:1 落盘，
远程卷开启后读写自动加速；本地空间不足按 LRU 过期；带完善的状态管理与动态开关；
并把 `secretdata` 现有磁盘缓存、本地 staging 中间态**收敛**到同一套实现，避免多套缓存并存。

**核心约束（用户 2026-11-27 明示）**：

- 缓存池封装**多个真实本地目录**；远程卷只选择缓存池并开启加速，不配置目录；
  内部路径 `<localStorage>/<owner-ak>/<volumeName>/<path>` 自动拼接。
- 完整文件名**必须与远端一致**；部分数据（块位点）允许在完整文件名后拼接位点后缀。
- 上传为**同步写穿**：返回成功 ⇒ 远端已成功；本地副本随即成为普通缓存条目。
- 关闭缓存支持选择是否删除缓存；Web UI 在每个启用缓存的远程卷下提供配置。
- 只有确定的**无效状态**文件才可删除；`local_only`（已落本地、未同步远端）**必须继续补传**，禁止删除。
- 涉及 staging 的操作统一替换到缓存卷下（中间文件必须带特殊后缀，完整文件名恒可用）。
- 缓存策略需可扩展（路径正则 + 体积区间等），抽象为通用内核，对齐 `shardseal/policy` 的规则模式。
- **既有能力不得丢失或退化**，新方案必须覆盖现有场景（见 §14 对照表）。

**明确不做**：

- 不做跨节点共享缓存（缓存是节点本地资源，与 `volumestate`、容量账本同约定）。
- 不缓存本地卷（本身已是本地 I/O）。
- S3/对象存储的 **presign 直传**路径不经缓存（客户端直连对象存储），设计文档标注为已知边界。
- 不把 `secretdata` 的**元数据**缓存（L0/L1a/L1b/预热/并发闸）并入内容缓存——语义不同（§13）。
- 不迁 baidupcs 的 `resume`/`uploadcore` WAL（属任务状态，归 `pkg/recovery`）。

## 2. 现状事实（读码核实，设计的事实基础）

| # | 事实 | 位置 |
|---|---|---|
| F1 | 远程卷 webdav/sftp/ftp/s3/federated **均无本地缓存/暂存**，FS 读写直连远端 | `pkg/volume/webdav/webdav_fs.go`、`sftp`、`ftp`、`ext/s3/s3_fs.go`、`federated/fs.go` |
| F2 | `extra.local_root` 是 webdav/s3 的**预留未接线**字段 | `pkg/volume/webdav/backend.go:86`、`pkg/volume/ext/s3/backend.go:103` |
| F3 | 统一取卷入口 `VolumeView(name,use)`；生产装饰链 `volumestate.CacheFS(trusted.Guard(trusted.Wrap(raw)))` | `pkg/volume/registry/views.go:67`、`pkg/server/routes.go:202-210` |
| F4 | 外部卷统一经 `capacity.WrapStorageVolume`；`be.FS()` 调用者（转存/DAV/S3/接缝）共享同一后端视图 | `pkg/server/volumes.go:343`、`capacity/capacity.go:117` |
| F5 | 封装卷（secretdata）取源经 `enclosure.UnsealedSource(be)` ⇒ **`be.FS()`**，不经 `VolumeView` | `pkg/volume/enclosure/sealfs.go:371`、`attach.go:163/227` |
| F6 | 封印装饰器套在 capacity 之外，`be.FS()` 的所有调用者自动继承 | `pkg/server/volumes_enclosure.go:66` |
| F7 | 本地 staging 目前只有**配额门卫**，无统一目录；仅 baidupcs 自管 `Layout{staging,resume,cache,tmp}` | `pkg/sync/staging_gate.go:79`、`pkg/volume/ext/baidupcs/layout.go:16` |
| F8 | `secretdata` 现有内容缓存：块明文内存 64 MiB、窗口密文内存 256 MiB、span 磁盘 512 MiB（`index.json`+`blk-<sha256(key)>`，atime LRU + TTL sweeper，ENOSPC 清空）、stage 窗口磁盘（`<rel>/<name>.<chunk>.W<win>.<encStart>-<encEnd>.blk`） | `blocklet_cache.go:22`、`window_blob_cache.go:27`、`span_disk_cache.go:52`、`stage_downloader.go:52` |
| F9 | `volumestate` 是 list/checksum 派生值的**唯一**缓存提供方（R40 门禁） | `pkg/volumestate/doc.go`、`internal/archcheck/list_cache_gate_test.go` |
| F10 | 透明装饰器必须实现 `sync.DecoratorCapabilities` 全量转发（编译期断言 + R21/R24） | `pkg/sync/decorator_capabilities.go:30`、`capability_parity_gate_test.go` |
| F11 | `volume.StateGeneration`（`StateGen(ctx,path)`）已定义但**无任何实现** | `pkg/volume/storage_volume.go:119` |
| F12 | 卷设置分区能力已具备：`SettingsProvider/Writer/Store/Reloader/StoreSetter` | `pkg/volume/registry/settings.go:43-79` |
| F13 | 字节大小配置必须用 `pkg/units/sizex.ByteSize`（硬规则 19） | `pkg/units/sizex` |
| F14 | 统一恢复协调器 `pkg/recovery`（`Register/RegisterLegacy/Run`），长任务必须开作用域（R37） | `pkg/recovery` |

## 3. 术语与边界

| 术语 | 含义 |
|---|---|
| **缓存池（Cache Pool）** | 一组本地存储目录（`LocalStorage`）+ 统一容量/淘汰/状态管理。用户面配置实体，不是承载用户文件的存储卷。 |
| **本地存储（LocalStorage）** | 池内的一个物理目录（如 `/mnt/ssd1/sproxy-cache`），有独立 `max_bytes` 与水位。 |
| **缓存条目（Entry）** | 一个被缓存的远端对象的本地副本，状态见 §7。 |
| **完整条目** | `Part` 为空，物理名 = 完整远端路径。 |
| **部分条目** | `Part` 非空（chunk/window/offset-size），物理名 = 完整路径 + 位点后缀。 |
| **仅本地（`local_only`）** | 数据已完整落本地、尚未成功上传远端；**不可删除，必须补传**。 |
| **中间文件（staging）** | 写入过程中的半成品，带特殊后缀，未完成状态，启动可清理。 |

边界：缓存是**加速器**，不是真相源。缓存缺失/损坏一律回源；缓存故障 fail-open 降级直连，
不得中断业务（与 `volumestate`「卷是真相源」同一口径）。

## 4. 架构

### 4.1 分层与包位置

为收敛可见范围、避免 `pkg/` 顶层包继续膨胀，复用既有父包：

| 包 | 内容 | 依赖 |
|---|---|---|
| `pkg/sync/cache` | `Pool`（选盘/水位/LRU/淘汰/状态库）、`Entry`/`EntryRef`、`CachedFS`（FS 装饰器）、`StagingProvider` 实现 | `pkg/sync`、`pkg/units/sizex`；恢复经**窄接口**注入（见 §7.1），**不**直接 import `pkg/recovery`——后者经 `pkg/audit` 反向依赖 `pkg/sync`，直接依赖会把 G0 缓存核心拖进审计栈 |
| `pkg/sync/cache/policy` | 缓存规则编译/匹配内核（`Compile`/`Resolve`/`MatchString`） | 纯 stdlib |
| `pkg/volume/cache` | `CachedBackend`（包装 `registry.ExternalBackend`，逐项转发后端可选能力） | `pkg/volume/registry`、`pkg/sync/cache` |
| `pkg/server` | 仅装配与 HTTP/UI 接线（不承载缓存逻辑） | 以上 |

依赖方向：`volume/cache → sync/cache → sync`；`pkg/sync` 不反向依赖任何卷包（保持 G0）。
`pkg/sync` 已有子包先例（`httptransport`、`internal/fsutil`）。

### 4.2 接入点（决定性事实 F5）

`secretdata` 读源走 `be.FS()`，**不经过** `VolumeView`/`StorageVolume` 装饰链。
因此缓存必须包在**后端 FS 的最内层**：

```
远程 FS raw
  └─ CachedFS                ← 本设计（内容缓存 + 写穿）
       └─ CapacityFS         ← 既有：容量记账（只对远端发生）
            └─ SealFS        ← 既有：封印（拒绝发生在缓存之外，不泄露被封数据）
                 └─ trusted.Wrap / Guard
                      └─ volumestate.CacheFS   ← 既有：list/checksum 缓存
```

- 装配位置：`assembleExternalVolume` 中 `capacity.WrapStorageVolume` **之前**，用 `cache.WrapBackend(be, pool, cfg)`
  （仅在卷开启缓存时）。
- 收益：`be.FS()` 的十余处调用者（封装卷取源、转存、cloud、DAV、S3 面、备份）自动继承，
  与封印/容量装饰同一装配哲学。
- 缓存层**不参与容量记账**：写穿经 `CapacityFS` 记远端容量；本地缓存占用由池自身的水位/配额管理。

### 4.3 缓存层必须透传的能力

- `sync.DecoratorCapabilities` **全量转发**（R21/R24 编译期强制），包括 `RangeReader`、
  `WriteIfAbsent`、`Mover/Copier/Linker`、`StorageInspector/TreeInspector`、`ContentLocator` 等。
- `registry.ExternalBackend` 可选能力逐项转发：`Presigner`、`URLResolver`、`MetaPrewarmer`、
  `IndexRefresher`、`HealthProbe`、`VolumeStatsProvider`、`UsageProvider`、`Settings*`、`SecretsManagerAny`。
- `ListDir`/`Stat` **一律透传、绝不做目录视图缓存**（R40）。

## 5. 配置面

### 5.1 顶层缓存池

```yaml
cache_pools:
  - name: default
    storages:
      - path: /mnt/ssd1/sproxy-cache
        max_bytes: 200GiB        # ByteSize；0 = 动态（按可用空间 × watermark）
      - path: /mnt/ssd2/sproxy-cache
        max_bytes: 0
    max_bytes: 0                 # 池总上限；0 = 各盘之和
    watermark: 0.9               # 单盘使用率水位
    reserve_min: 1GiB            # 单盘最小保留可用空间（ByteSize）
    ttl_verify: 24h              # 后台新鲜度核对周期；0 = 关闭
    policy:                      # 可选：用户自定义规则（内置规则恒先匹配，见 §10）
      - match: "^[^/]+/user/media/"
        min_bytes: 4MiB
        action: cache
        part: whole
```

- 路径校验（fail-closed）：必须为目录、不得是符号链接、不得与任何用户卷根/`storage_root` 重叠。
- `name` 缺省使用 `default`；远程卷不写 `pool` 时取默认池。
- 字节字段一律 `sizex.ByteSize`（硬规则 19）。

### 5.2 卷级开关

```yaml
volumes:
  - name: cloud
    type: webdav
    extra:
      cache:
        enabled: true
        pool: default
        purge_on_disable: false   # 关闭缓存时是否清空本卷条目（默认 false）
```

- 运行期开关走既有卷设置分区（`SettingsProvider/Writer/Store`），
  `PATCH /api/volumes/{name}/cache`（`enabled` / `purge_on_disable` / `purge=true`）。
- 关闭语义：立即停止命中与回填（读透传），**已存在的 `local_only` 仍继续补传**直到完成或用户 `force` 清除。
- `purge=true` 按卷前缀删除 `clean` 条目；遇 `local_only` 默认拒绝并返回待补传数量，`force=true` 才丢弃。

### 5.3 Web UI

- 每个**支持缓存的远程卷**配置卡片新增「本地缓存」段：开关、池选择、当前占用/条目数/命中率、
  「清空缓存」按钮（破坏性动作走统一确认流程）。
- 新增「缓存池」管理页（池/盘水位、条目统计、淘汰计数）。
- 纯函数格式化补 `node --test`，交互/渲染补 Playwright e2e（硬规则 10）。

## 6. 本地布局与多盘管理

### 6.1 路径拼接

```
<localStorage>/<owner-ak>/<volumeName>/<path>                       # 完整条目
<localStorage>/<owner-ak>/<volumeName>/<path>.sproxy-part.<位点>    # 部分条目
<localStorage>/.sproxy-staging/<owner-ak>/<volumeName>/<path>.<nonce>.tmp  # 中间文件
```

- 完整条目物理名**严格等于**远端 `path`（满足「完整文件名一定和远端一致」）。
- 部分条目位点格式：`<chunkIdx>.<offset>-<size>` 或 `<chunkIdx>.W<winIdx>.<encStart>-<encEnd>`
  （沿用 `secretdata` stage 现有命名语义，便于迁移对照）。
- 物理名冲突（远端恰好存在同名 `<path>.sproxy-part.*` 文件）不影响正确性：**状态库是权威**，
  条目类型以状态库记录为准，不以文件名猜测。
- `owner-ak` 与 `volumeName` 必须通过安全字符校验（拒绝 `/`、`..`、空、控制字符）；
  Windows 非法字符（`:` `*` `?` `"` `<` `>` `|`）出现在远端路径时，该路径走内置 `nocache` 规则并计数上报
  （完整文件名约束优先于缓存收益）。

### 6.2 选盘：水位优先 + 文件亲和

- 分配时枚举各盘：可用空间 `> 需求 + reserve_min`（默认 1 GiB，可配）且已用/上限 `< watermark`；取可用最多者。
- **文件亲和**：同一 `(owner, volume, path)` 的完整条目与全部部分条目固定在首次分配的盘
  （状态库记录 `storage`），保证成组淘汰、避免半文件散落。
- 选盘失败（全部盘不满足）⇒ 本次不缓存（fail-open），写路径继续直连远端。
- 盘不可用（ENOSPC/EACCES/掉盘）⇒ 标记不可用并移除分配候选，后台复查恢复。

## 7. 状态机与删除白名单（核心）

```
filling ──完整写完──▶ local_only ──补传租约──▶ uploading ──成功──▶ clean ──LRU/清空──▶ evicting ──▶ 物理删除
   │                     │                          │
   │                     │                          └──失败/崩溃──▶ 回退 local_only（指数退避）
   │                     └──同步写穿路径：直接上传成功──▶ clean
   └──启动残留(半成品)──▶ 允许删除

损坏（落盘 checksum 不符）──▶ 删除并回源
```

| 状态 | 可读 | 可淘汰/删除 | 说明 |
|---|---|---|---|
| `filling` | 否 | **是**（仅启动清理/Abort） | 中间文件，带 `.tmp` 后缀 |
| `local_only` | 是（仅本节点） | **否** | 业务已接受、远端未成功；必须补传 |
| `uploading` | 是 | 否 | 补传进行中（带租约超时可回收） |
| `clean` | 是 | 是（LRU/显式清空） | 已与远端一致 |
| `evicting` | 否 | 是（残留） | 淘汰中间态 |

**关键规则**：

1. `local_only`/`uploading` 是**业务数据**，优先级高于缓存。池满时先补传转 `clean`，再淘汰 `clean`；
   **绝不为腾空间删除 `local_only`**。
2. 崩溃恢复：启动扫描状态库——`filling` 清物理文件并移除记录；`local_only` 注册续传任务到
   `pkg/recovery`（R37），与上传 WAL 同一协调器；`uploading` 租约过期后回退为 `local_only` 重试。
3. 返回值语义不变：写穿 API 返回成功 ⇔ 当时远端已成功（`clean`）。补传队列只兜底瞬时网络失败与崩溃，
   客户端重试幂等（`WriteIfAbsent`/覆盖语义由远端既有实现保证）。
4. 读命中 `local_only`：本节点可读（本地为准，比远端新）；其他节点不可见——明确写入一致性边界（§12）。
5. 手动 `purge`：默认只删 `clean`；存在 `local_only` 时拒绝并返回待补传数量；`force=true` 才连同丢弃，
   UI 必须二次确认并展示将丢弃的字节数。

### 7.1 状态库

- 位置：`<storage_root>/meta/cache/pool-<name>/`（节点本地，与 `meta/quota`、`meta/state` 同约定；
  **不进卷、不进远端、不被 `du/stats` 计入用户文件**）。
- 结构：追加日志（WAL）+ 周期快照；恢复**经窄接口注入**（`type Resumer interface{ Register(name string, fn func(ctx context.Context) error) }`），
  生产装配传入 `pkg/recovery` 的协调器，`pkg/sync/cache` 不直接依赖 `pkg/recovery`/`pkg/audit`（依赖倒置）。
- 条目记录：`(owner, volume, path, part?, size, mtime, etag?, state, storage, localPath, accessAt, lastVerifyAt)`。
- 可重建：删除状态库后，启动扫描物理目录——完整条目按路径重建为 `clean`（标记 `rebuilt=true`，
  首次读校验 size/mtime）；部分条目解析位点后缀重建；无法解析的 `.tmp` 一律清理。
- 并发：条目级锁（读共享/写独占）；淘汰时对在读者 `pin`（引用计数），`pin` 期间跳过淘汰。

## 8. 读写路径

### 8.1 读

1. `OpenRead`/`OpenRangeRead`：`policy` 判定 → `Pool.Lookup(ref)`。
2. 命中 `clean`/`local_only`：打开本地文件；Range 读直接本地偏移（不整文件加载）。
3. 未命中：`inner` 回源。
   - 整文件读且 `part=whole`：流式 tee —— 同时返回给调用方并写中间文件，完成后 rename 转 `clean`；
     调用方提前断开（下载取消）⇒ 丢弃中间文件。
   - Range 读且 `part=part`：按 `Part` 条目缓存该区间；回源失败不落半成品。
4. 本地文件校验失败/缺失（状态 `clean` 但物理不存在）⇒ 移除记录并回源。

### 8.2 写（同步写穿）

1. `policy` 判定；命中 `nocache` 或池不可用 ⇒ 直接 `inner.WriteFile`（不缓存）。
2. 可缓存：
   a. 开中间文件 `<localStorage>/.sproxy-staging/.../<path>.<nonce>.tmp`，写入 + fsync；
   b. rename 为完整条目路径，状态写 `local_only`（先落状态日志再 rename，保证崩溃后可识别）；
   c. 调 `inner.WriteFile`（`CapacityFS` 记账 + 远端上传）；
   d. 成功 ⇒ `clean`；失败 ⇒ 保留 `local_only` + 入恢复队列，返回该错误。
3. `WriteIfAbsent`：远端返回 `false`（已存在）⇒ 本地条目标记 `clean`（以远端为准，必要时回源校验）。
4. 本地写失败（ENOSPC 等）⇒ **不阻塞业务**：降级为 `inner.WriteFile` 直传（fail-open），并计数。

### 8.3 删除 / 改名 / 覆盖

- `Delete`：先按 `(owner, vol, path)` 前缀失效本地条目（含部分条目），再调 `inner`；
  `inner` 失败不回滚本地删除（缓存只是加速）。
- `Rename`：失效 `from` 前缀；`to` 目标若有旧条目先失效。
- 覆盖写：同路径旧条目先失效，再走 §8.2。

### 8.4 必须透传

`ListDir`、`Stat`、`MakeDir`、`ContentLocator`、审查类能力**全部透传**，缓存层不制造第二套目录视图/索引
（R40）。`Stat` 命中本地时只返回本地元信息，不改变远端语义。

## 9. staging 统一（中间态收敛）

新增可选能力（`pkg/sync/cache` 实现，`pkg/sync` 接口声明或本包声明）：

```go
type StagingRef struct{ Owner, Volume, Path string }

type StagingProvider interface {
    StagingPath(ctx context.Context, ref StagingRef) (string, error)
    CommitStaging(ctx context.Context, ref StagingRef, path string) error
    AbortStaging(ctx context.Context, ref StagingRef, path string) error
}
```

- 使用方：缓存写穿、baidupcs 上传、cloud 转存、备份、归档转存——统一向卷接口查询 staging 路径，
  不再各自拼本地目录。
- 中间文件**恒带特殊后缀**（`.sproxy-staging.<nonce>.tmp`），`CommitStaging` 成功后才出现完整文件名。
- 便捷封装：`OpenStagingWriter(ctx, ref) (w io.Writer, commit func(upload func(io.Reader) error) error, abort func())`，
  自动处理「写完 → 转正 → 上传 → 失败保留/重试」。
- 既有 `StagingQuotaGateFS` **保留**配额预留/释放语义（R34/R37 相关门禁不变），但其本地目录来源改为池；
  未开缓存的卷回退现有行为（不退化）。
- baidupcs 的 `staging` 目录接入池；`resume`/`uploadcore` WAL 不迁移。

## 10. 缓存策略引擎

`pkg/sync/cache/policy`，规则 = **路径正则 + 体积区间 → 动作**，形态对齐 `pkg/cryptox/shardseal/policy`：

```go
type Rule struct {
    Match    string        // 路径正则（相对卷根，正斜杠）
    MinBytes int64         // 0 = 不限
    MaxBytes int64         // 0 = 不限
    Action   Action        // cache | nocache
    Part     PartMode      // whole | part
    Priority int           // 淘汰序（越大越不易淘汰）
    TTL      time.Duration // 覆盖池级 ttl_verify；0 = 继承
}
type Compiled interface {
    Resolve(rel string, size int64) Decision
}
```

- `Compile` 是校验与预编译的**唯一实现**（静态配置、运行期写入、装配载入共用）；写路径只做 `MatchString`。
- **内置规则恒先生效**（用户规则不能覆盖）：
  `meta/` 桶、`*.meta` sidecar、配额账本路径、`.sproxy-staging/`、Windows 非法字符路径 → `nocache`。
- 未命中任何规则：默认 `cache`（`part=whole`），可被池级 `default_action` 调整。
- 扩展：新增维度（如内容类型、访问频次）只加字段与匹配分支，不改引擎接口。

## 11. 淘汰与容量

- LRU 依据：条目 `accessAt`（命中时更新，内存聚合 + 周期落盘，避免每读一次写日志）。
- 淘汰单元：同一 `(owner, vol, path)` 的全部条目**成组**（文件亲和保证同盘）。
- 顺序：先低 `priority`，同优先级按 `accessAt` 最旧；`part` 条目与完整条目同组处理。
- 触发：写前水位检查（§6.2）、后台 sweeper（`ttl_verify` 周期 + 低水位触发的温和淘汰）。
- 保留：`local_only`/`uploading`/`pin` 中的条目**永不淘汰**。
- 池级预算：`max_bytes`（0 = 动态）与各盘 `max_bytes` 叠加；任一触顶即触发该范围淘汰。
- ENOSPC：立即停止该盘分配，淘汰该盘 `clean` 条目后重试一次，仍失败则 fail-open 不缓存。

## 12. 新鲜度与一致性

- 读命中**不回源校验**（用户裁定：不校验 + TTL 后台核对），最大化加速。
- 后台核对：每 `ttl_verify` 对 `clean` 条目抽样 `Stat` 远端（或卷自报 `etag/version`），
  `size/mtime` 不一致 ⇒ 删除条目；核对限速，避免打满远端。
- 本系统内写/删/改名立即失效（§8.3），跨节点/外部工具的修改在 TTL 窗口内可能读到旧副本，
  这是**明确的最终一致边界**（写入 `docs/config.md` 与架构文档）。
- `StateGeneration`（F11）：远程卷若实现该可选能力，命中前做廉价代际比对，可替代部分 TTL 核对；
  未实现则退化 TTL，不阻塞。
- 写穿期间与之后：本节点读本地为准；其他节点在远端写入成功后才可见（同步语义的天然边界）。

## 13. 与既有能力的收敛

| 现有实现 | 处理 |
|---|---|
| `secretdata/span_disk_cache.go`（512 MiB，index+blk） | **删除实现**，由池的 `Part` 条目承担；保留同名配置项语义映射到池 |
| `secretdata/stage_downloader.go` 磁盘窗口落盘 + 清扫 | **删除磁盘部分**；内存 `windowBlobCache` 与前瞻调度 `lookAheadTracker` 保留 |
| `secretdata/blocklet_cache.go`（块明文明文 64 MiB） | **保留**（进程内 L1，避免重复解密/GCM） |
| `secretdata/meta_cache.go`（L1a 元数据磁盘）+ L1b + 预热 + 并发闸 | **保留**（元数据层，非内容；后续可单独评估接 TTL 核对） |
| `secretdata/index_snapshot.go` | 保留（索引快照，非内容缓存） |
| `pkg/volumestate` | 保留（list/checksum 唯一提供方，R40）；缓存层透传 |
| `StagingQuotaGateFS` / `ApplyStagingQuota` | 保留配额语义，目录来源换池（§9） |
| baidupcs `Layout.staging` | 接入池；`resume`/`uploadcore` 保留 |
| `pkg/sync/budgetLRU`（secretdata 内部泛型） | 若池需要同类 LRU，上移为 `pkg/sync/cache` 的通用 LRU，**只留一份实现** |

目标：内容缓存**只有一份磁盘实现**（池），secretdata 只保留进程内 L1 与调度；元数据缓存独立成层。

## 14. 能力不退化对照表（必须逐项测试锁定）

| 现有能力 | 新落点 | 锁定方式 |
|---|---|---|
| span 磁盘 512 MiB 预算 | 池/盘 `max_bytes` + 水位 | 超预算淘汰单测 |
| `index.json` + `blk-<sha256(key)>` | 状态库 + `<path>.sproxy-part.*` | 删状态库重建测试 |
| atime LRU + TTL sweeper | `accessAt` LRU + 后台 sweeper | 定时淘汰测试 |
| ENOSPC 降级清空 | 盘排除 + fail-open 重试一次 | 注入 ENOSPC 测试 |
| stage 窗口落盘 + 前缀失效 | `Part` 条目 + 前缀失效 | 失效回归 |
| 窗口 checksum 校验 | 落盘 sha256 + 读校验 | 损坏回源测试 |
| blocklet 明文内存 64 MiB | 保留 | secretdata `-race` 回归 |
| 窗口密文内存 256 MiB | 保留 | 回归 |
| 前瞻预取 | 保留 | 回归 |
| meta L0/L1a/L1b/预热/并发闸 | 保留 | 回归 |
| staging 配额预留/释放 | 同池水位/配额 + `StagingProvider` | 配额单测 + e2e |
| volumestate list/checksum | 保留，缓存层透传 | R40 门禁 + 回归 |
| 本地卷零拷贝 | 不装饰本地卷 | 装配单测 |
| 未开缓存卷回退 | 直连远端 | 回退 e2e |
| 封印区间 | 缓存位于封印之内 | 封印回归 |
| presign 直传 | 明确绕过（文档标注） | 保持既有测试 |

另需覆盖：封装卷多层嵌套、DAV/S3 面读写、转存/归档、cloud 下载、备份、`WriteIfAbsent`、Range 读、
崩溃恢复（进程在 `filling`/`local_only` 各阶段被杀）。

## 15. 观测与运维

- Metrics：`sproxy_cache_hits_total`、`misses_total`、`bytes{state}`、`evictions_total`、
  `storages_used_bytes{storage}`、`entries{volume,state}`、`verify_mismatch_total`、`degraded_total`。
- API（经路由表数据化注册，R38）：
  - `GET /api/cache/pools` —— 池/盘水位、条目统计、命中率
  - `GET /api/cache/volumes/{name}` —— 卷维度条目/命中/待补传数
  - `PATCH /api/volumes/{name}/cache` —— 动态开关
  - `POST /api/cache/purge` —— `{pool?, volume?, force?}`；JSON 响应统一 `internal/httpjson`（R54）
- 运维：缓存池状态纳入 `/api/stats` 与 UI 概览卡片；异常（盘不可用、核对失败率突增）走 `notify`。

## 16. 门禁与架构约束

| 规则 | 应对 |
|---|---|
| R21/R24 装饰器能力全量转发 | `CachedFS` 加入 `decoratorsForGate()`，`var _ sync.DecoratorCapabilities`；逐项断言或显式豁免 |
| R23 包装型 FS 自动发现 | `CachedFS` 登记进 R21 集合 |
| R25 用户内容经 Root | 缓存目录是服务端内部数据，不经 Root；在设计与代码注释写明 |
| R26 `NewLocalFS` 白名单 | 缓存池构造点登记白名单，理由：节点本地缓存根，非用户可见内容 |
| R27 `.FS()` 直连预算 | `CachedBackend` 在装配层持一次 `be.FS()`，按需登记预算 |
| R40 list 缓存唯一提供方 | 缓存层不透传 list 缓存；状态库需在 `list_cache_types.tsv` 说明为「内容条目索引」或经评审修订 |
| R37 恢复 | `local_only` 续传经窄接口注入 `pkg/recovery` 协调器（作用域在装配层开） |
| R38 路由数据化 | 新 API 用 `router.Routes()` 声明 |
| R54 JSON 响应 | 统一 `internal/httpjson` |
| R18 测试并行 | 新测试默认 `t.Parallel()`；需串行的登记棘轮 |
| R19/R20 HTTP 隔离 | 远端操作沿用 `netutil.IsolatedTransport()` |
| 依赖政策 | 仅标准库 + `golang.org/x/*`；不新增第三方依赖 |

## 17. 测试策略

1. **单元**：`policy` 编译/匹配（表驱动 + fuzz）、选盘水位、LRU/成组淘汰、状态机迁移、状态库重建、
   路径安全（owner/volume/path 校验、Windows 非法字符）。
2. **集成**：`CachedFS` over 内存/fake FS —— 读命中/未命中、整文件 tee、Range 部分条目、写穿成功/失败、
   `WriteIfAbsent`、删除/改名失效、fail-open 降级。
3. **崩溃恢复**：在 `filling`、`local_only`、`uploading` 三段分别模拟重启，断言
   `filling` 被清、`local_only` 被补传、`uploading` 租约回退。
4. **回归**：`secretdata` 全量（`-race`）、`volumestate`、staging 配额、封印、转存/归档、cloud。
5. **端到端**：真实 webdav/sftp/s3（可用 fake 服务端）读写加速、动态开关、purge 在 `local_only` 存在时拒绝。
6. **Web UI**：纯函数 `node --test` + Playwright e2e（开关/清空确认/统计渲染）。
7. **变异验证**：关键断言（删除白名单、`local_only` 不淘汰、前缀失效）做变异命中确认。

## 18. 分阶段实施（每阶段独立 PR，可回退）

| 阶段 | 内容 | 交付判据 |
|---|---|---|
| S1 | `pkg/sync/cache` 内核（Pool/状态库/LRU/选盘）+ `policy` + 单测 | 核心逻辑全绿，无装配改动 |
| S2 | `CachedBackend`/`CachedFS` 装配 + 读缓存 + fail-open + 门禁登记 | webdav/sftp 读加速 e2e；R21/R24/R26/R27 通过 |
| S3 | 同步写穿 + `local_only` 恢复 + `StagingProvider` + staging 迁移 | 崩溃恢复测试；staging 配额回归 |
| S4 | `secretdata` 磁盘层迁移（删 span/stage 磁盘）+ 回归 | secretdata `-race` 全绿、能力对照表逐项通过 |
| S5 | 策略引擎运行期化 + Web UI + 观测/API + 文档 | UI e2e + metrics；`docs/config.md`/架构文档更新 |

回退：每阶段卷开关默认关闭；S4 保留配置兼容（旧 `span_cache_dir` 映射到池，未配置则用默认池）。

## 19. 未决与后续

- `StateGeneration` 由哪些远程卷实现（s3 ETag/version 可优先）。
- 跨池迁移/预热（把 `local_only` 或热点条目预取到新盘）——本轮不做。
- 缓存条目与 `audit` 的关系（命中是否记审计）——沿用现有读路径审计口径，不新增。
- 多进程共享同一缓存目录：明确不支持（节点本地），装配期检测并告警。
