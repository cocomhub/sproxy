<!--
Copyright 2026 The Cocomhub Authors. All rights reserved.
SPDX-License-Identifier: Apache-2.0
-->

# 远程卷本地缓存卷（Cache Volume / Cache Pool）设计

> 状态：**已实现（2026-11-28 收敛）**。本文件保留为历史设计；现行配置/行为以
> `docs/config.md`、`docs/architecture.md`、`docs/api.md`、`docs/secret-volume.md` 为准。
> 实现与设计原文的差异已就地订正（指标名、Rename/Delete 时序、secretdata 整卷放行、
> 补传台账边界、staging 覆盖面、布局物理名、门禁 R26）。
> 决策人：用户。
> 关联：`pkg/sync`（FS 抽象与装饰器）、`pkg/volume/registry`（外部后端）、`pkg/volume/capacity`（容量记账）、
> `pkg/volume/secretdata`（块缓存现状）、`pkg/volumestate`（目录视图缓存）、`pkg/server`（装配与 HTTP 面）、
> `web/static`（卷控制台）。
> 前置阅读：`docs/secret-volume.md` §3.10、`docs/decorator-capability-forwarding.md`、`docs/gates.md`、
> `docs/design-avoid-boot-full-scan.md`。

## 1. 背景与目标

云端存储（WebDAV / SFTP / FTP / S3 / baidupcs / federated）在读写在当前实现中**全部直连远端**，
没有本地内容缓存。直接后果：

1. 下载/打开文件完全依赖带宽与远端 RTT；重复访问同一文件零收益。
2. `secretdata` 把单文件切成多块（`shardseal`），随机读需要多次远端 Range 请求；完整上传依赖带宽。
3. 现有 workaround 是 `secretdata` 私有磁盘缓存（span 密文跨度 + stage 窗口），只服务单一卷型，
   其他远程卷享受不到，且各自维护淘汰/清扫/配额。

**目标**：新增「缓存卷」能力——以**本地多个存储目录**组成缓存池，按远端路径 1:1 落盘，
远程卷开启后读写自动加速；本地空间不足按 LRU 过期；带完善的状态管理与动态开关；
把 `secretdata` 现有磁盘缓存、本地 staging 中间态**收敛**到同一套实现。

**核心约束（用户 2026-11-27 明示）**：

- 缓存池封装**多个真实本地目录**；远程卷只选择缓存池并开启加速，不配置目录；
  内部路径由缓存层自动拼接。
- 完整文件名**必须与远端一致**；部分数据（块位点）允许在完整文件名后拼接位点后缀。
- 上传为**同步写穿**：返回成功 ⇒ 远端已成功；本地副本随即成为普通缓存条目。
- 关闭缓存支持选择是否删除缓存；Web UI 在每个启用缓存的远程卷下提供配置。
- 只有确定的**无效状态**文件才可删除；`awaiting_upload`（已落本地、未同步远端）**必须继续补传**，禁止删除。
- 涉及 staging 的操作统一替换到缓存卷下（中间文件必须带特殊后缀，完整文件名恒可用）。
- 缓存策略可扩展（路径正则 + 体积区间等），抽象为通用内核，对齐 `shardseal/policy` 的规则模式。
- **既有能力不得丢失或退化**，新方案必须覆盖现有场景（§14）。

**安全与性能边界（审查新增）**：

- 私密卷（`secretdata` / 非直链外部卷）**默认不缓存内容**（对齐 `volume_state.persist_private`）；
  显式 `extra.cache.persist_private: true` 才允许。`secretdata` 的源卷由装配按 `extra.target`
  / `extra.source` **子路径前缀**自动标记「密文可缓存」；**整卷 target（空子路径）不自动放行**
  （封装足迹对整卷跳过形态校验，无法证明密文专用）⇒ 需对该目标卷显式 `persist_private`；
  `extra.secret_url` 指向的密钥卷永不登记（密钥材料不得落缓存）。
- 写穿必须**流水线化**（tee 双写），不得把上传拆成「写本地 → 再上传」的串行三段。
- 缓存失效时必须**fail-open**，但 fail-open 只在「尚未消费输入流」时成立（§8.4）。

**明确不做**：

- 不做跨节点共享缓存（缓存是节点本地资源）。
- 不缓存本地卷（本身已是本地 I/O）。
- S3/对象存储的 **presign 直传**不经缓存（客户端直连对象存储）——但直传完成后必须显式失效对应条目（§8.5）。
- 不把 `secretdata` 的**元数据**缓存（L0/L1a/L1b/预热/并发闸）并入内容缓存（§13）。
- 不迁 baidupcs 的 `resume`/`uploadcore` WAL（属任务状态，归 `pkg/recovery`）。

## 2. 现状事实（读码核实，设计的事实基础）

| # | 事实 | 位置 |
|---|---|---|
| F1 | 远程卷 webdav/sftp/ftp/s3/federated **均无本地内容缓存**，FS 读写直连远端 | `pkg/volume/webdav/webdav_fs.go`、`sftp`、`ftp`、`ext/s3/s3_fs.go`、`federated/fs.go` |
| F2 | `extra.local_root` 是 webdav/s3 的**预留未接线**字段 | `pkg/volume/webdav/backend.go:86`、`pkg/volume/ext/s3/backend.go:103` |
| F3 | 统一取卷入口 `VolumeView(name,use)`；生产装饰链 `volumestate.CacheFS(trusted.Guard(trusted.Wrap(raw)))` | `pkg/volume/registry/views.go:67`、`pkg/server/routes.go:202-210` |
| F4 | `capacity.WrapStorageVolume(name,be,scopes,pool,maxBytes,baselineUsed,opts...)` 是整卷容量**唯一构造入口**，内部 `raw := be.FS()` **只取一次** | `pkg/volume/capacity/capacity.go:117`、`internal/archcheck/external_fs_calls.tsv` |
| F5 | `WrapStorageVolume` 有 **4 个装配入口**：配置卷、用户卷、secretdata、恢复卷 | `pkg/server/volumes.go:343`、`pkg/server/user_volume_api.go:289`、`cmd/sproxy/secret_register.go:900`、`cmd/sproxy/user_volume_restore.go:177` |
| F6 | 封装卷（secretdata）取源经 `enclosure.UnsealedSource(be)` ⇒ **`be.FS()`**，不经 `VolumeView` | `pkg/volume/enclosure/sealfs.go:371`、`attach.go:163/227` |
| F7 | 封印装饰器套在 capacity 之外，`be.FS()` 的所有调用者自动继承 | `pkg/server/volumes_enclosure.go:66` |
| F8 | 本地 staging 只有**配额门卫**（`StagingQuotaGateFS` 不持有目录）；真正产生本地中间文件的是 baidupcs `Layout.staging`、分块上传的 `StagingVolume`、secretdata `TempDir` | `pkg/sync/staging_gate.go:79`、`pkg/volume/ext/baidupcs/layout.go:16`、`pkg/files/chunked_store.go:73` |
| F9 | `secretdata` 内容缓存四套：块明文内存 64 MiB、窗口密文内存 256 MiB、span 磁盘 512 MiB、stage 窗口磁盘 | `blocklet_cache.go:22`、`window_blob_cache.go:27`、`span_disk_cache.go:52`、`stage_downloader.go:52` |
| F10 | 现有 span 磁盘缓存**只缓存密文**（关键安全约束）；窗口键含精确区间曾导致实测 3.9x 远端放大，故引入 `alignSpanToWindow`（4 MiB 对齐） | `span_disk_cache.go:13`、`erasure.go:438-441`、`erasure.go:591` |
| F11 | 主下载路径：有 `RangeReader` 的卷走 `RangeSeeker`（4 MiB 窗口反复 `OpenRangeRead`，永不发起整文件请求）；否则 `StreamSeeker`（seek 时丢弃前缀） | `pkg/server/external_source.go:80-92`、`pkg/sync/range_seek.go` |
| F12 | webdav/sftp/ftp **未实现** `RangeReader`；secretdata/baidupcs/cluster/federated/**s3**（2026-12-02）实现 | 各 FS 实现 |
| F13 | `volumestate` 是 list/checksum 派生值的**唯一**缓存提供方（R40） | `pkg/volumestate/doc.go`、`internal/archcheck/list_cache_gate_test.go` |
| F14 | 透明装饰器必须实现 `sync.DecoratorCapabilities` 全量转发，且必须实现 `Inner()`（`Innermost`/`TrueUsageOf`/`stateGenOf` 依赖） | `pkg/sync/decorator_capabilities.go:30`、`pkg/sync/staging_gate.go:31`、`capacity/trueusage.go:51`、`volumestate/wrap.go:206` |
| F15 | 卷键空间是 `<owner>/<bucket>/...`；`volume.BucketOf` 是结构判定唯一入口；内部桶（meta/trash/version/chunk/audit-archive…）不得当用户内容 | `pkg/volume/volume_path.go:325`、`pkg/storage` |
| F16 | 保密判定 `volumePrivate = secretdata || !DirectLink`；`volume_state.persist_private` 默认 false | `pkg/server/volumes.go:374`、`pkg/server/volume_state_wiring.go:69` |
| F17 | `pkg/recovery` 的注册形态：`Register(Registration)` 或 `RegisterLegacy(Legacy{Kind, Recover func(ctx)(int,error)})`；R37 要求唯一编排入口 | `pkg/recovery/recovery.go:50/186` |
| F18 | 分块上传在默认卷产生 staging 全量副本，完成后经 Sink 写目标卷 | `pkg/files/chunked_upload.go:436-496`、`chunked_store.go:73` |

## 3. 术语与边界

| 术语 | 含义 |
|---|---|
| **缓存池（Cache Pool）** | 一组本地存储目录 + 统一容量/淘汰/状态管理。用户面配置实体，不承载用户文件。 |
| **本地存储（LocalStorage）** | 池内一个物理目录，有独立 `max_bytes` 与水位。 |
| **完整条目** | `Part` 为空，物理名 = 完整远端路径。 |
| **部分条目** | `Part` 非空（对齐窗口），物理名 = 完整路径 + 位点后缀。 |
| **`awaiting_upload`** | 数据已落本地、尚未上传远端；**不可删除，必须补传**。 |
| **中间文件** | 写入中的半成品，带 `.sproxy-staging.<nonce>.tmp` 后缀。 |

不变量：

- 缓存是**加速器**，不是真相源；缺失/损坏一律回源。
- 缓存故障 fail-open（§8.4），不得中断业务。
- 只有 `clean` 可被淘汰；`awaiting_upload`/`unverified` 永不因容量删除。

## 4. 架构

### 4.1 包位置（单包 + 共享规则内核）

| 包 | 内容 | 依赖 |
|---|---|---|
| `pkg/volume/cache` | `Pool`（选盘/水位/LRU/淘汰/状态库）、`Entry`/`EntryRef`、`CachedFS`、`StagingProvider` 实现、生命周期 | `pkg/sync`、`pkg/units/sizex`、`pkg/waitq`（可选）；恢复经窄接口注入 |
| `pkg/matchrule` | 「路径正则 + 体积区间 + 优先级」的编译/匹配内核（纯函数） | 仅 stdlib |
| `pkg/cryptox/shardseal/policy` | 改为基于 `pkg/matchrule` 实现（行为不变） | `pkg/matchrule` |
| `pkg/server` | 装配、HTTP/UI 接线 | 以上 |

**不新增** `pkg/sync/cache`、`pkg/volume/cache/policy`、`CachedBackend` 包装器。
`pkg/matchrule` 是必要的共享内核（用户明示「抽象成通用包收敛核心逻辑」），用于消除与
`shardseal/policy` 的第二份正则/区间匹配实现。新包需在 `internal/archcheck/layers.go` 登记层级。

### 4.2 装配（唯一入口内装饰，覆盖 4 个卷来源）

决定性事实：`secretdata` 读源走 `be.FS()`，不经 `VolumeView`；`WrapStorageVolume` 有 4 个装配入口。
因此缓存必须是 `WrapStorageVolume` **内部**的一个 FS 装饰，而不是某个装配点的义务：

```go
// pkg/volume/capacity（新增，进程级装配期一次性设置）
// setter 内部保存 decorator；WrapStorageVolume 取 raw 后应用；账本底座仍用 raw。
func SetFSDecorator(fn func(volumeName string, raw syncpkg.FS) syncpkg.FS)
```

`WrapStorageVolume` 内：

```
raw := be.FS()                      // 仅一次，R27 预算不变
data := raw
if d := currentFSDecorator(); d != nil { data = d(name, raw) }
counter = newVolumeLedgerCounter(raw, ...)   // 账本底座 = 未缓存 raw
return &Backend{ExternalBackend: be, fs: Wrap(data, counter), quota: qv}
```

- 4 个入口零改动 ⇒ 配置卷/用户卷/secretdata/恢复卷自动继承（对齐「节点标识内部自算 ⇒ 不可能漏接」的既有先例）。
- `be.FS()` 调用次数不变（仍在 `WrapStorageVolume` 内），**不上调 R27 基线**。
- 不新增第二个 `ExternalBackend` 包装器 ⇒ 不触发 R29/R61 的成倍维护。
- 装饰后链：`CM... → CapacityFS → CachedFS → 远程 FS`；封印在 capacity 外，缓存不泄露被封数据。
- 账本底座用 `raw`：容量记账不受缓存影响，也不把缓存字节计入远端容量。
- 测试用 `capacity.SetFSDecorator(nil)` + `t.Cleanup` 隔离；提供 `WrapStorageVolumeWith` 参数化构造供单测（不依赖全局）。

### 4.3 CachedFS 契约

- 实现 `sync.FS` 全部 7 方法 + `Inner() sync.FS`（F14，防止 `Innermost`/`TrueUsageOf`/`stateGenOf` 静默退化）。
- 实现 `sync.DecoratorCapabilities` 全量转发（R21/R24），并登记进 `decoratorsForGate()`：
  `WriteIfAbsent`、`ReserveSpace`、`RangeReader`（**自行实现**，见 §8.2）、`Mover/Copier/Linker`、
  `StagedPathReuse`、`NameLister`、`DirectURLProvider`、`MetaExtraUpdater`、
  `BatchVerifier/RapidRefresher`、`StorageInspector/TreeInspector`、`DirMetaCleaner`、`ContentLocator`、
  `OrphanAuditor/MetaAuditor`。
- `ListDir`/`Stat`/`MakeDir` **透传**；`Stat` 对 `awaiting_upload` 与 `unverified && Rebuilt` 合成元信息（§8.3）。
  非 `Rebuilt` 的 `unverified`（代数回滚降级）仍透传远端，与 OpenRead 的差异依赖核对收敛（安全优先的已知边界）。
- `Close` 委托 inner。
- 后端级能力由 `Backend.ExternalBackend`（原 `be`）继续提供，不经缓存层。

## 5. 配置面

### 5.1 顶层缓存池（静态配置，改动需重启）

```yaml
cache_pools:
  - name: default
    storages:
      - path: /mnt/ssd1/sproxy-cache
        max_bytes: 200GiB
      - path: /mnt/ssd2/sproxy-cache
    max_bytes: 0                 # 0 = 各盘之和
    watermark: 0.9
    reserve_min: 1GiB
    max_entry_bytes: 16GiB       # 单条目上限，0 = 池的 1/4；超限 nocache
    ttl_verify: 24h
    verify_budget: 2000          # 每轮最多核对的条目数；0 = 按条目数自动（以 24h 覆盖全量、速率上限 8/s）
    default_action: cache        # 未命中任何规则时的动作
    policy:                      # 用户规则（内置规则恒先匹配）
      - match: "^[^/]+/user/media/"
        min_bytes: 4MiB
        action: cache
        part: window
        priority: 10
```

- 路径校验（fail-closed）：必须为目录、非符号链接、不得与用户卷根/`storage_root` 重叠；
  同一物理目录不得被两块盘/两个池共用或嵌套。
- 字节字段一律 `sizex.ByteSize`（硬规则 19）。
- `cache_pools` 为静态配置；在 `docs/config.md` 的重启限制段说明。
- **零值语义（任务 11）**：`watermark` 与 `ttl_verify` 的显式 `0` 无法与「未配置」区分（viper
  零值歧义）⇒ 一律归一到缺省（0.9 / 24h），**没有「ttl_verify=0 关闭核对」的语义**。
- **池级 `max_bytes` 不是硬闸（任务 11 裁决）**：**仅用于 `max_entry_bytes` 缺省推导**（池容量 1/4），
  不进选盘、也不参与用量展示（`/api/cache/pools` 的 `capacity` 按各盘 `max_bytes` 累加）；
  选盘硬约束按每盘 `max_bytes`；需要池总量上限时把额度分摊到各盘。

### 5.2 卷级开关（复用通用卷设置分区）

```yaml
volumes:
  - name: cloud
    type: webdav
    extra:
      cache:
        enabled: true
        pool: default
        persist_private: false    # 私密卷默认 false；显式 true 才允许明文落盘
        purge_on_disable: false    # 运行期经 PUT 显式关闭时清理 clean/unverified 条目（保留 awaiting_upload；2026-11-30 接线）
```

- **不新增** `PATCH /api/volumes/{name}/cache`。复用既有
  `GET /api/volumes/{name}/settings` 与 `PUT /api/volumes/{name}/settings/cache`（`pkg/server/routes_files.go:80/84`）。
- 配置模型对齐 `secretdata` 的 block_policy 先例：**声明式基线**（`extra.cache`）+ **运行期覆盖**
  （settings store）+ **`effective_source` 回显**；UI 展示实际生效来源。
- 关闭语义：立即停止命中与回填（读透传）；已存在的 `awaiting_upload` 继续补传。
- 按卷（可选路径前缀）清空：命中范围内无 `awaiting_upload` 时删除**命中范围内全部条目**（含 `clean` 与
  `unverified`）；存在 `awaiting_upload` 时默认拒绝并返回待补传数量（**不删任何条目**），`force=true`
  才连同 `awaiting_upload` 一起丢弃（UI 二次确认 + 展示字节数）。

### 5.3 Web UI

- 每个**支持缓存的远程卷**配置卡片新增「本地缓存」段（开关/池/占用/条目/命中率/待补传/清空）。
- 新增「缓存池」管理页（池/盘水位、条目统计、淘汰计数、核对失败率）。
- 破坏性动作走统一确认流程；纯函数补 `node --test`，交互补 Playwright e2e（硬规则 10）。

## 6. 本地布局与多盘管理

### 6.1 路径拼接

```
<localStorage>/<volume>/<relPath>                               # 完整条目（布局 v1：卷名段 + FS 相对路径）
<localStorage>/.sproxy-parts/<volume>/<relPath>.W<w>.<off>-<end> # 部分条目（4 MiB 对齐窗口，保留命名空间）
<localStorage>/.sproxy-staging/<volume>/<relPath>.<nonce>.tmp    # 中间文件
```

> 实现订正（任务 2）：部分条目落在保留命名空间 `.sproxy-parts/` 内（而非与完整条目同级），
> 避免远端真实文件名恰为 `*.sproxy-part.*` 时物理覆盖；状态库仍是类型判定的权威。
>
> 布局 v1 订正（多卷共池）：物理名首段为**卷名**，使同一池内多卷写同一相对路径互不覆盖，
> 且重建可仅凭物理名确定性归属卷。旧布局（不含卷名段）由启动重建一次性迁移（`layout` 清单
> 字段）；`awaiting_upload` 迁移失败时保留旧文件（`Entry.LegacyPath`，读/补传双路径兜底）。
> 卷名不得命中保留前缀 `.sproxy-`（`EntryRef.Validate` 拒绝）。

- 完整条目物理名 = 卷名段 + 远端相对路径（保留「完整文件名与远端一致」的可读语义，
  卷名段用于多卷隔离与确定性归属）。
- **不使用 `owner-ak`**：`sync.FS` 读路径不带凭据，写路径 `LogicalKey` 常为零值；owner 归属以
  `relPath` 首段（owner 名）为准，**不从路径解析 AK**（审查修正）。
- 部分条目位点 = **4 MiB 对齐窗口**（`alignSpanToWindow` 语义）。不得用请求的精确 `offset-size`
  作键（实测 3.9x 放大，F10）。通用 FS 层拿不到 chunk 序号，键定义为 `(path, win, off, end)`。
- 大小写不敏感文件系统（Windows/macOS）：建条目时检测同目录同物理名冲突，冲突路径走内置 `nocache`；
  不做原名 → 哈希名映射（保持完整文件名约束）。
- Windows 非法字符/保留名（`CON`/`NUL`/`AUX`…）/尾随点空格/超长：走内置 `nocache` 并计数。
- 物理名冲突（远端真实存在 `*.sproxy-part.*`）不影响类型判定（状态库权威）；为避免物理覆盖，
  实现把部分条目统一放 `.sproxy-parts/` 保留命名空间（见 §6.1 的实现订正）。

### 6.2 选盘：水位优先 + 文件亲和

- 分配：可用空间 `> 需求 + reserve_min` 且已用/上限 `< watermark`，取可用最多者。
- **文件亲和**：同一 `(owner, volume, path)` 的完整条目与全部部分条目固定在首次分配的盘（状态库记录 `storage`）。
- 选盘失败 ⇒ 本次不缓存（fail-open），写路径继续直连远端。
- 盘不可用（ENOSPC/EACCES/掉盘/挂起超时）⇒ 标记不可用、移除候选、后台复查恢复；存量条目批量失效。
- 多进程共用同一池目录：**不支持**；启动期用 `pkg/server/filelock` **非阻塞**互斥——命中占用即
  禁用整池（fail-open，不阻断启动），Windows 无跨进程锁实现（见 §19）。

## 7. 状态机与删除白名单

**持久状态只有三个**（审查收敛，减少竞态面）：

```
unverified ──远端 Stat 一致──▶ clean ──LRU/清空──▶ （删除）
     │                            ▲
     └──远端不存在/上传未成──▶ awaiting_upload ──补传成功──▶ clean
```

- `filling` = 中间文件后缀派生（不持久化）；
- `uploading` = 内存租约（租约过期回退 `awaiting_upload`）；
- `evicting` = `clean` 记录 + 物理文件缺失的自愈态。

| 状态 | 可读 | 可淘汰/删除 | 说明 |
|---|---|---|---|
| `awaiting_upload` | 是（仅本节点，Stat 合成元信息） | **否** | 业务已接受、远端未成功；必须补传 |
| `unverified` | 是 | 否 | 重建后未与远端核对；核对后才可淘汰 |
| `clean` | 是 | 是（LRU/显式清空） | 已与远端一致 |
| （中间文件） | 否 | 是（仅启动清理/Abort） | `.tmp` 后缀 |

**删除白名单**：只有 `clean` 可被 LRU/清空删除；中间文件与损坏的 `clean` 可删；
`awaiting_upload`/`unverified` **永不因容量删除**。

**用户意图优先**：用户显式 `Delete` 同一路径时，**先成功删除远端**，再删除本地条目并撤销补传任务；
远端删除失败 ⇒ 保留 `awaiting_upload` 并返回错误（不得出现「远端没有、本地也删了」的数据丢失）。
覆盖写同一路径时，旧条目在新写穿成功后失效；`purge` 不适用此例外。

**崩溃恢复**（R37）：

- 状态库为**单文件快照 + tmp/rename**（对齐 `pkg/volumestate/store.go`），**不自造 WAL**。
- 启动扫描：中间文件（`.tmp`）清理；快照中的 `awaiting_upload` 注册 `recovery.Legacy{Kind:"cache"}` 续传；
  `unverified` 由后台核对转 `clean`（远端不存在 ⇒ `awaiting_upload`）。
- **快照丢失重建**：完整条目一律建为 `unverified`（绝不假定 `clean`）；与远端 `Stat` 一致才升 `clean`；
  远端不存在且本地有完整文件 ⇒ `awaiting_upload`（待补传，但无法得知原 mtime/checksum，标记 `rebuilt` 并告警）；
  无法判断 ⇒ 保留 `unverified`（不可淘汰）。
- 顺序：写中间文件 → fsync 中间文件（`WriteHandle.finishFile` 对每次提交都 `Sync()`，非仅
  `awaiting_upload`）→ rename → 落状态。**状态库落盘按状态分流**：`awaiting_upload` **同步 Flush**（唯一
  本地副本，崩溃窗口内也不能丢；否则重启重建登记为 `unverified(Rebuilt)`、salvage 后仍受幽灵保护
  而不补传），其余状态合并落盘（标脏 → 30s flusher；退出/运维入口同步）。状态写失败时按远端
  `Stat` 复核并重放，保证幂等。
- 补传**必须经完整装饰链**（capacity + trusted）：由装配层注入
  `upload func(ctx, ref, localPath) error`，内部走 `VolumeView(ViewUser).WriteFile`，
  保证**容量账本、可信卷 sidecar、volumestate 失效**齐全。
  **订正（任务 14）**：补传不经 `pkg/files` 域 ⇒ **不产生 files 域 checksum 台账与审计事件**
  （台账由后续读路径/巡检回填）。幽灵保护：重建来源（`rebuilt`）或写穿时 `RemoteExisted`
  保守记 true 的条目，远端缺失时**不回写**；远端后端普遍无 checksum 能力 ⇒ 部分 `awaiting_upload`
  可能永不收敛且不可淘汰，运维出口为 `POST /api/cache/purge`（**JSON body** `{"volume": ..., "force": true}`；
  `force` 只从 body 解码）（原因见
  `GET /api/cache/volumes/{name}`）。
- 状态库损坏/丢失时 `awaiting_upload` 无法重建 ⇒ 明确「接受补传丢失」并在启动告警（不冒充 `clean`）。

### 7.1 状态库

- 位置：`<storage_root>/meta/cache/<pool>.json`（单文件快照；节点本地；`0700`）。
- 走既有 `state_store` 约束：若门禁要求经 `pkg/state.StateStore`，则用其实现；否则按 `volumestate`
  先例登记白名单并写明「节点本地、可丢弃、可重建」。
- 条目字段：`(owner, volume, path, part?, size, mtime, etag?, localHash, state, storage, accessAt, lastVerifyAt, rebuilt)`。
  `localHash` 用于损坏检测（F10 窗口 checksum 的等价物）。
- 读命中不写盘；`accessAt` 内存聚合、**全部变更周期合并落盘**（30s flusher），`awaiting_upload`
  提交**同步落盘**（唯一本地副本，不等合并窗口）；退出/运维入口（Close / purge / rebuild /
  核对与补传的状态迁移）同步收尾。
- 条目级锁（读共享/写独占）；`os.Remove` 等 IO 一律在池锁外执行（对齐 `budget_lru` 的返回淘汰列表模式）。

## 8. 读写路径

### 8.1 读

1. `OpenRead`/`OpenRangeRead`：策略判定 → `Pool.Lookup`。
2. 命中 `clean`/`awaiting_upload`/`unverified`：打开本地；Range 读按本地偏移。
3. 未命中：
   - **整文件读（从 0 到 EOF）**：`io.TeeReader(inner.OpenRead, localTmp)`，读完且到 EOF 才 rename 提交；
     调用方提前断开 ⇒ 丢弃中间文件，不提交。
   - **Range 读（part=window）**：先 `alignToWindow(offset,size)`；命中窗口直接读；未命中委托
     `inner.OpenRangeRead`（若实现）或整文件回退读该段；按**对齐窗口**落 Part 条目。
   - **Range 读（part=whole）**：**只停新建 Part**——已存在的 Part 条目（历史 window 写入或
     secretdata `stage_downloader` 直写）仍可命中；miss 时**直读请求区间**（`fetchSegment`），
     不整文件回填、不落盘。整文件 `OpenRead` 仍缓存完整条目（whole 的核心价值）。
     密文源（secretdata 目标卷）建议保持 window：whole 下 secretdata 的窗口缓存退化为直读，
     装配期对该组合记一次性 Warn。
4. `StreamSeeker` 型卷（webdav/sftp/ftp/s3）：非零起点的 seek 会产生前缀丢弃，**禁止** tee 提交
   （只有从 0 读到 EOF 才提交）；建议后续为这些卷实现原生 `OpenRangeRead`。
5. 读 miss 单飞：per-`(volume,path,part)` single-flight（`pkg/waitq`），回源并发与带宽预算受限。
6. 本地文件缺失/`localHash` 不符 ⇒ 移除记录并回源；损坏的 `awaiting_upload` 标记不可恢复并告警（不删）。

### 8.2 `OpenRangeRead` 必须自行实现

`CachedFS.OpenRangeRead` 不得透传 inner（否则 secretdata/baidupcs 的窗口读完全绕过缓存，S4 删除
span/stage 后能力净丢失）。实现：命中本地窗口 → 读本地；未命中 → 委托 inner 的 `OpenRangeRead`
（未实现则整文件读该段）并写入对齐窗口。`part=whole` 时落盘步骤省略：仍查既有整文件/窗口条目，
miss 直读请求区间（见 §8.1）。

### 8.3 写（同步写穿，流水线）

1. 策略判定；`nocache`/池不可用/超过 `max_entry_bytes` ⇒ 直接 `inner.WriteFile`。
2. 可缓存：`tee := io.TeeReader(src, localTmp)`，把 `tee` 交给 `inner.WriteFile`（**并行**：本地与远端同时消费）。
   - 本地写错误（ENOSPC/EIO）⇒ 只标记「本地失败」，**不中断**远端流（容错 tee）；远端成功后不产生缓存条目。
   - 远端成功 ⇒ fsync 本地 tmp → rename 为完整条目 → 状态 `clean`（写穿正常路径不需要 `awaiting_upload`）。
   - 远端失败 ⇒ 若本地已完整写完，`awaiting_upload` + 入补传队列；否则丢弃中间文件并返回错误。
3. `WriteIfAbsent`：**先探测** `inner.(WriteIfAbsent)`，未实现立即返回 `ErrUnsupported`（**不得消费 reader**）；
   实现则 tee 写穿；inner 返回 `(false,nil)` ⇒ 本地条目标 `clean`（以远端为准）。
4. `WriteFromStagedPath`（`StagedPathReuse`）：实现为「复制到缓存 + 调 inner」，远端成功转 `clean`。
5. `Stat`：恒透传远端；**唯一例外**：`awaiting_upload` 与 `unverified && Rebuilt` 合成本地元信息（size/mtime），
   不改变其余语义。非 `Rebuilt` 的 `unverified`（side/清单代数不一致的回滚降级态）不合成——它们通常
   「远端从未有该内容」，合成会让 presign complete / 配额 prev-size / 备份预检等存在性门误判远端有文件；
   与 OpenRead 的差异由后台核对（`ttl_verify`）收敛。
6. 覆盖写：同路径先失效旧条目，再走 1-5。

### 8.4 fail-open 的精确边界

- 只有在**尚未消费输入流**时（选盘失败、空间预检失败、策略 nocache）才可降级为 `inner.WriteFile` 直传。
- 已消费部分字节后不得回退（会截断）；只能返回错误（并保留完整本地副本供补传）。
- 预检：写前做空间探测（`sync.ReserveSpace` 能力存在则用，否则 `pkg/quota.ProbeReserve`），
  失败即不进入缓存路径。

### 8.5 删除 / 改名 / 失效

> **实现时序订正（与任务 10/12 落地一致）**：
> - `Delete`：**先删远端成功，再删本地条目**（含部分条目）。远端失败 ⇒ **保留** `awaiting_upload`
>   本地副本并返回错误（防止「远端没删掉、本地唯一副本先丢」）。唯一例外是用户显式删除意图
>   下远端返回「不存在」⇒ 按幂等成功并清本地（任务 13）。
> - `Rename` / `Move`：**目标前缀先失效 → 底层改名 → 成功后再次失效目标前缀**，源前缀在成功后
>   失效。后置失效是为了**收窄**「前置失效后、改名完成前并发读者按旧目标回填」的 TOCTOU 窗口
>   ——是收窄而非数学闭合。失败路径不额外失效（改名未发生，目标内容未变）。
> - `Copy` / `Link`：目标前缀前置失效 + 成功后复核，同口径。
> - 缓存失效全部 **best-effort**（失败只可能多一次回源，不阻断业务）；需要强一致的点
>   （presign 直传 settle）显式走 `CachedFS.Invalidate`（返回错误）。

- `Delete`：见上——远端成功后才失效本地条目。
- `Rename`：见上——目标前缀双失效（前置 + 成功后），源前缀成功后失效。
- **presign 直传完成**（`ContentPresent` settle）：装配层显式调用缓存失效入口（按 `(owner,vol,path)` 前缀），
  否则直传覆盖后会读到旧副本（最长 `ttl_verify`）。
- `DirectURL`：`awaiting_upload` 时拒绝直链并回落本地服务（远端不存在，签发的直链会 404）。
- `Mover/Copier/Linker`：转发；若 inner 实现且产生内容变更，按 `from`/`to` 前缀失效。

### 8.6 必须透传

`ListDir`、`MakeDir`、审查类能力、`ContentLocator` **全部透传**；缓存层不制造第二套目录视图/索引（R40）。

## 9. staging 统一（中间态收敛）

- `StagingQuotaGateFS` **只做配额预留/释放，不持有目录**（修正原设计错误表述）；`StagingProvider` 为其补充
  「本地路径」能力。
- 能力声明在 `pkg/sync`（与 `StagedPathReuse` 同域），实现放 `pkg/volume/cache`：

```go
type StagingRef struct{ Owner, Volume, Path string; Size int64 } // Size 声明大小（<=0 未知）
type StagingProvider interface {
    StagingPath(ctx context.Context, ref StagingRef) (string, error)
    CommitStaging(ctx context.Context, ref StagingRef, path string) error
    AbortStaging(ctx context.Context, ref StagingRef, path string) error
}
```

> 实现订正（任务 15）：`StagingRef` 增加 `Size`（按声明大小做事前容量预留 / 写入限界）。
> `CommitStaging` 的语义前提是**调用方已成功写入远端**（与写穿一致）；越界/形态不符一律
> 拒绝且不删除任何文件（禁止对共享目录做通配 `.tmp` 清理）。

- 使用方：**已接入** `baidupcs`（仅当其 `extra.local_root` 未配置）与缓存写穿；
  **未接入**：cloud 转存、备份、归档转存、分块上传的在途整文件（仍用各自既有临时目录，
  接入需与重试/续传/清理语义一并设计）。已开缓存卷上 provider 与 CachedFS tee 会产生
  **瞬时 2× 池占用与写放大**（已知取舍，消除需让两者共用同一 staging，未排期）。
- 中间文件恒带 `.sproxy-staging.<nonce>.tmp`；`CommitStaging` 成功后才出现完整文件名。
- 启动清理**只按缓存自有状态记录/专属前缀**清理；禁止对共享 staging 目录做通配 `.tmp` 清理
  （避免删掉 baidupcs/cloud/备份正在续跑的中间文件）。
- 未开缓存的卷回退现有行为（不退化）；baidupcs `resume`/`uploadcore` 不迁移。

## 10. 缓存策略引擎

- 内核在 `pkg/matchrule`：`Rule{Match, MinBytes, MaxBytes, Priority}` + `Compile` + `Resolve`。
- `pkg/cryptox/shardseal/policy` 改为基于 `pkg/matchrule`（行为不变、测试保留）。
- `pkg/volume/cache` 的规则在 matchrule 之上加 `Action(cache|nocache)`、`Part(window|whole)`、`TTL`。
- `Compile` 是校验与预编译**唯一实现**；写路径只 `MatchString`。
- **内置规则恒先生效**（用户不可覆盖）：
  - 非 `user` 桶（`volume.BucketOf` 结构判定）：`meta/trash/version/chunk/archive/audit-archive` 等全部 `nocache`；
    只缓存 `user` 桶（或显式白名单）。
  - `*.meta` sidecar、配额账本路径、`.sproxy-staging/` 前缀。
  - 私密卷且 `persist_private=false` ⇒ `nocache`（装配注入卷级标记）。
    **例外（任务 12a 裁决）**：`secretdata` 源卷按 `extra.target` / `extra.source` 推导出的
    **非空、且自身属于 `user` 桶**的路径前缀自动放行（内容只以密文存在）；命中后按密文子树整体
    放行（底层是无桶结构的随机容器）。**空前缀（整卷）不自动放行**——只能经显式 `persist_private`，
    否则装配期 Warn 并忽略；`extra.secret_url` 指向的密钥卷永不登记。
  - Windows 非法/保留名/超长/大小写冲突 ⇒ `nocache`。
- 默认动作 `cache`，`part=window`（可被池级 `default_action` 调整）。
- 匹配维度可扩展（内容类型、访问频次）只加字段与分支，不改引擎接口。
- **`Decision.Part` 接线（读路径）**：`CachedFS` 用 `decisionFor(ref, size)` 取整份决策并随
  区间读下传。`PartWindow`：未命中按 4 MiB 对齐窗口回源并落 Part；`PartWhole`：**不再新建**
  Part 条目；Range miss 直读请求区间（不整文件回填、不落盘），
  整文件 `OpenRead` 仍缓存完整条目；**既有 Part 条目仍可命中且不得删除**（只停新建、不废读）。
  密文源命中 `PartWhole` 时启动/登记期一次性 Warn（建议 window 粒度）。
- **`Decision.TTL` 接线（核对路径）**：`TTL` 是**条目级核对到期时间**，不是硬删除定时器。
  `Pool.VerifyOnce`/`StartVerify` 接受可选 `TTLFunc(ref, size)`（由装配层按 `ref.Volume` 路由到
  该卷 `Policy.Decide(...).TTL`，每次现算）。候选判定：
  `effectiveTTL = entryTTL > 0 ? entryTTL : 0`，仅 `LastVerifyAt==0 || effectiveTTL==0 ||
  now >= LastVerifyAt+effectiveTTL` 的组进入候选；排序按到期时间
  `LastVerifyAt+effectiveTTL` 升序（再 `accessAt`、身份键），`verify_budget` 截断时先核最早到期。
  **TTL=0 表示无额外限制（每轮都是候选），不退化为池 interval**——否则 `LastVerifyAt` 的
  秒级精度会让下一 tick 在精确边界整轮跳过，实际周期约 2× `ttl_verify`（P2 回归教训）。
  核对一致刷新 `LastVerifyAt`；不一致/远端不存在走既有陈旧/缺失处置；**TTL 到期不直接删条目**。
  `awaiting_upload` 豁免（不参与核对）；`unverified` 同样适用 TTL（否则永不收敛）。
  worker ticker 仍为池 `interval` ⇒ 短 TTL（< `ttl_verify`）最多晚一个 interval 才核对。
- `Entry.LocalHash` 不属于策略层：它由写路径收口为 `awaiting_upload` 时计算并随条目持久化，
  **仅用于补传前的内容一致性校验**（本地实算 hash 不符 ⇒ 不补传、不转正）；读路径**不做**
  hash 校验（命中即读，本地内容被带外篡改由后台核对按远端基线收敛）。归属状态库而非 `Decision`。

## 11. 淘汰与容量

- LRU 依据 `accessAt`（命中内存聚合，周期落盘）。
- 淘汰单元：同一 `(owner, vol, path)` 成组；先低 `priority`，同优先级最旧。
- 淘汰由**后台 worker** 执行；写者只做空间预留/等待，不各自触发全盘扫描（防惊群）。
- 保留：`awaiting_upload`/`unverified`/`pin` 中的条目永不淘汰。
- 池满 + 远端不可达：`awaiting_upload` 无法补传时，达到硬上限后**暂停缓存写**（fail-open 直传）并告警；
  不删除数据。
- ENOSPC：停止该盘分配 → 后台淘汰 `clean` → 重试一次；仍失败 fail-open。
- pin 带租约/超时，Close 有兜底（防引用计数泄漏导致容量只增不减）。

## 12. 新鲜度与一致性

- 读命中不回源校验；后台按 `ttl_verify` 抽样核对（`verify_budget` 限速，与用户读共用远端预算；
  sproxy 无 per-domain limiter，须在缓存层设并发/请求预算与失败退避）。
- 核对：`Stat` 远端比对 `size/mtime`（或 etag/version）；不一致删条目；远端不存在 ⇒ 删 `clean`。
- 本系统内写/删/改名/presign 直传立即失效（§8.5）。
- **不把 `StateGeneration` 当内容新鲜度依据**：其语义是「子树结构视图与内容派生值」，S3 的
  LastModified 对删除/外部覆盖不敏感；内容缓存以 `Stat` 比对为准。
- 明确最终一致边界（跨节点/外部工具修改在 TTL 窗口内可能读到旧副本），写入 `docs/config.md` 与
  架构文档；UI 标注。

## 13. 与既有能力的收敛

| 现有实现 | 处理 |
|---|---|
| `secretdata/span_disk_cache.go` | 删除实现，由池的 `Part` 条目承担；**迁移前必须实测**新方案命中率 ≥ 现有（否则不得删） |
| `secretdata/stage_downloader.go` 磁盘落盘 + 清扫 | 删除磁盘部分；内存 `windowBlobCache` 与前瞻 `lookAheadTracker` 保留 |
| `secretdata/blocklet_cache.go`（明文 64 MiB） | 保留（进程内 L1） |
| `secretdata/meta_cache.go` L1a/L1b/预热/并发闸 | 保留（元数据层，非内容） |
| `secretdata/index_snapshot.go` | 保留 |
| `pkg/volumestate` | 保留（R40）；缓存层透传 |
| `StagingQuotaGateFS` / `ApplyStagingQuota` | 保留配额语义；`StagingProvider` 补路径能力 |
| baidupcs `Layout.staging` | 接入池；`resume`/`uploadcore` 保留 |
| `pkg/volume/secretdata/budget_lru.go` | **明确上移**到 `pkg/sync`（通用字节/条目预算 LRU），secretdata 与缓存池共用；不留「若需要则上移」 |
| `pkg/cryptox/shardseal/policy` | 改为基于 `pkg/matchrule`，不新建第二套匹配实现 |

S4 迁移（实现订正）：旧 `span_cache_dir` 非空 ⇒ **仅内存**映射为专用池 `legacy-<目标卷>`（单盘 =
旧目录，预算 `span_cache_bytes` 缺省 512MiB）并为目标卷派生 `extra.cache`（不写回配置）；旧目录内容
**不迁移、不删除**（仅作新池盘位；旧格式条目重建时跳过）。目标卷已有显式 `extra.cache` ⇒ 新配置优先；
整卷密文目标不自动开启（需显式 `persist_private`）。库 API 删除按 release-please 标 `remove(...)` +
`BREAKING CHANGE`。

## 14. 能力不退化对照表（逐项测试锁定）

| 现有能力 | 新落点 | 锁定方式 |
|---|---|---|
| span 磁盘 512 MiB 预算 | 池/盘 `max_bytes` + 水位 | 超预算淘汰单测 |
| `index.json` + `blk-<sha256>` | 快照状态库 + Part 条目 | 删状态库重建测试（`unverified`） |
| atime LRU + TTL sweeper | `accessAt` LRU + 后台核对（`ttl_verify`，按 `Stat` 新鲜度删条目）；条目级 `policy[].ttl` 控制核对到期（跳过未到期、优先最早到期） | 定时淘汰/核对测试。TTL 不是硬删除定时器：到期只触发核对（见 §10） |
| ENOSPC 降级 | 盘排除 + 后台淘汰 + 重试一次 | 注入 ENOSPC 测试 |
| stage 窗口落盘 + 前缀失效 | 对齐窗口 Part 条目 + 前缀失效 | 失效回归 |
| 窗口 checksum 校验 | 条目 `localHash` | 损坏回源测试 |
| blocklet 明文内存 64 MiB | 保留 | secretdata `-race` 回归 |
| 窗口密文内存 256 MiB | 保留 | 回归 |
| 前瞻预取 | 保留 | 回归 |
| meta L0/L1a/L1b/预热/并发闸 | 保留 | 回归 |
| staging 配额预留/释放 | 同池水位/配额 + `StagingProvider` | 配额单测 + e2e |
| volumestate list/checksum | 保留，缓存层透传 | R40 门禁 + 回归 |
| 本地卷零拷贝 | 不装饰本地卷 | 装配单测 |
| 未开缓存卷回退 | 直连远端 | 回退 e2e |
| 封印区间 | 缓存位于封印之内 | 封印回归 |
| presign 直传 | 明确绕过 + 完成后失效 | 失效 e2e |
| 分块上传 staging | **未纳入** `StagingProvider`（在途整文件仍落默认卷 `user/.inflight-*.part`）；complete 边界改为经 `StagedPathReuse` 把已校验整文件路径下传，写面零额外拷贝复用 | 既有分块上传回归 + 外部卷 staged 通道断言 |

已修正的覆盖面（审查）：DAV/S3 面读的是租户本地根，**不经过外部卷缓存**；联邦中继（HTTP 转发）
不经 `be.FS()`，均不计入缓存覆盖；`secretdata` 源卷由其目标卷的缓存提供密文加速。

## 15. 观测与运维

- Metrics（**指标名订正（任务 17）**：实现统一为 `sproxy_remote_cache_*`，原文的
  `sproxy_cache_*` 不再使用）：
  `sproxy_remote_cache_hits_total`、`_misses_total`、
  `sproxy_remote_cache_entries{pool,volume,state}` / `_bytes{…}`、
  `sproxy_remote_cache_evicted_entries_total` / `_evicted_bytes_total`、
  `sproxy_remote_cache_storage_used_bytes{pool,storage}` / `_storage_capacity_bytes` /
  `_used_bytes{pool}` / `_capacity_bytes{pool}`、
  `sproxy_remote_cache_verify_checked_total` / `_verify_mismatch_total`、
  `sproxy_remote_cache_tee_fail_total`、`sproxy_remote_cache_degraded_total`、
  `sproxy_remote_cache_hit_latency_seconds` 直方图、
  `sproxy_remote_cache_awaiting_upload_entries{pool,volume,reason}` 与
  `sproxy_remote_cache_total_entries` / `_total_awaiting_upload` / `_total_used_bytes` /
  `_total_capacity_bytes`。
  **与既有 `sproxy_volume_cache_*` 是不同子系统**（后者是卷状态**内存**缓存 / list 数据源）——
  近名会让面板把两个语义混在一起，故刻意加 `remote_` 前缀。全量清单见 `docs/api.md`。
- API（路由表数据化，R38；JSON 统一 `internal/httpjson`，R54）：
  - `GET /api/cache/pools`、`GET /api/cache/volumes/{name}`
  - `PUT /api/volumes/{name}/settings/cache`（复用通用分区）、`POST /api/cache/purge`
  - 授权边界：`purge` 是 **admin 或卷级 ACL 归属者**（`volumeAllowedFor`），**不是 per-owner
    前缀过滤**——配置声明的共享卷上，任意已认证 user 可 force 清该卷内他人 owner 前缀的缓存
    副本（影响面是缓存副本/待补传副本，远端源数据不受影响）；两个 GET 是 `reader` 且**不按
    owner 过滤**（`storages[].root` 仅对 admin 回显）。需要按 owner 隔离时请用 per-owner 用户卷。
- 生命周期：sweeper/核对 worker 由装配层显式 `Start/Stop`（复用 `pkg/server/scheduler` 或注入 ctx），
  禁止库内裸 goroutine+ticker。
- 盘不可用、核对失败率突增、`awaiting_upload` 积压走 `notify`。

## 16. 门禁与架构约束

| 规则 | 应对 |
|---|---|
| R21/R24 装饰器能力全量转发 | `CachedFS` 登记 `decoratorsForGate()`；`var _ sync.DecoratorCapabilities`；逐项断言或显式豁免 |
| R21 包装型 FS 自动发现 | `CachedFS` 自动纳入（无需 R23；原设计 R23 编号有误） |
| `Inner()` 链 | `CachedFS.Inner()` 必须实现；补「Innermost 可达原始卷」测试 |
| R25 用户内容经 Root | 缓存目录是服务端内部数据，不经 Root；注释写明 |
| R26 `NewLocalFS` 白名单 | **实现指出**：缓存池不调 `sync.NewLocalFS`（直接 `os.OpenRoot` 自有缓存盘根，不在任何卷根内、不承载用户可见内容）⇒ R26 无新增条目（R26 扫描面是 `NewLocalFS` 调用点） |
| R27 `.FS()` 预算 | **不上调**：装饰在 `WrapStorageVolume` 内部应用，`.FS()` 次数不变 |
| R29 整卷包装唯一入口 | 不新增 `WrapBackend` 调用点；装饰走 `SetFSDecorator` |
| R61 后端能力转发 | 不新增 backend 包装器 ⇒ 无新增转发面 |
| R40 list 缓存唯一提供方 | 缓存层不做 list 缓存；状态库命名避开 `Cache/Index` 后缀或按理由登记 |
| R37 恢复 | `recovery.Legacy{Kind:"cache", Recover}` 注册；不自造 WAL |
| R38 路由数据化 | 新 API 经 `router.Routes()`；不新增卷级专用路由 |
| R54 JSON 响应 | `internal/httpjson` |
| R18 测试并行 | 新测试默认 `t.Parallel()`；需串行登记 |
| R19/R20 HTTP 隔离 | 远端操作 `netutil.IsolatedTransport()` |
| R42/R39/R55/R56/R43/openread | 随实现补齐：派生状态登记、删除失效、`docs/api.md`、门禁索引、配置默认值、`openread_notexist.tsv` |
| 依赖政策 | 仅标准库 + `golang.org/x/*` |

## 17. 测试策略

1. **单元**：`matchrule`（表驱动 + fuzz）、选盘水位、LRU 成组淘汰、状态机迁移、快照重建
   （`unverified` 不冒充 `clean`）、路径安全（非法/保留名/大小写冲突/超长）。
2. **集成**：`CachedFS` over fake FS —— 读命中/未命中、tee 双写、Range 对齐窗口、`WriteIfAbsent`
   先探测（未消费 reader）、删除/改名失效、fail-open 未消费边界、`Inner()` 链。
3. **崩溃恢复**：`awaiting_upload` 补传经完整装饰链（容量账本/sidecar/volumestate 失效齐全；**不产生
   files 域 checksum 台账与审计**，见 §7 订正）；中间文件清理；
   状态库删除后的重建语义；用户显式删除优先。
4. **回归**：`secretdata` 全量（`-race`）、`volumestate`、staging 配额、封印、转存/归档、cloud、
   分块上传（无双份全量副本）。
5. **端到端**：webdav/sftp/s3（fake 服务端）读写加速、动态开关、presign 直传后失效、
   `purge` 在 `awaiting_upload` 存在时拒绝。
6. **安全**：私密卷默认不缓存（缓存目录无明文/真实文件名）；`persist_private=true` 才落盘。
7. **Web UI**：`node --test` + Playwright e2e。
8. **变异验证**：删除白名单、`awaiting_upload` 不淘汰、`WriteIfAbsent` 探测顺序、窗口对齐。

## 18. 分阶段实施（每阶段独立 PR，可回退）

| 阶段 | 内容 | 交付判据 |
|---|---|---|
| S0 | `pkg/matchrule` 抽取 + `shardseal/policy` 改基于它 | 既有 policy 测试全绿 |
| S1 | `pkg/volume/cache` 内核（Pool/快照/LRU/选盘/策略） | 单测全绿，无装配改动 |
| S2 | `capacity.SetFSDecorator` + `CachedFS` 装配 + 读缓存 + `Inner()` + 门禁登记 | webdav/sftp 读加速 e2e；R21/R24/R26 通过，R27 未上调 |
| S3 | 流水线写穿 + `awaiting_upload` 恢复（完整装饰链）+ `StagingProvider` + 分块上传 | 崩溃恢复测试；账本/sidecar 校验 |
| S4 | secretdata 磁盘层迁移（**前置：实测命中率 ≥ 现有**）+ 旧配置兼容 | secretdata `-race` 全绿；对照表逐项通过 |
| S5 | 策略运行期化 + Web UI + 观测/API + 权威文档收敛 | UI e2e + metrics；`docs/config.md`/`architecture.md`/`secret-volume.md` 更新 |

回退：每阶段卷开关默认关闭；S4 保留旧配置映射。

## 19. 未决与后续

- ~~S3 原生 `OpenRangeRead`~~ —— **已实现（2026-12-02）**：`pkg/volume/ext/s3/s3_fs.go` 用
  `GetObjectOptions.SetRange` 精确取段，契约四态（空区间/非法/越界/精确长度）逐条有测试，
  上游忽略 Range 时由 `sync.ExactRangeReader` 裁到恰好 size（见 `s3_range_read_test.go`）。
- webdav/sftp/ftp 原生 `OpenRangeRead`（消除 seek 前缀写放大/丢弃）。
- `StateGeneration` 的卷实现（仅用于结构视图，不用于内容新鲜度）。
- 跨池迁移/预热（本轮不做）。
- 读命中仍付 `trusted.Wrap` 逐块校验 CPU（缓存不省校验开销，文档明示）。
- 多进程共享同一缓存目录：**不支持**（节点本地）；Unix 启动期非阻塞 `flock`，被占用即**禁用该池**
  （缓存是加速层，不阻断启动）；Windows 无跨进程锁实现（仅进程内互斥，启动日志 Warn）。
