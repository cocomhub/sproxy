# CLAUDE.md

本文件是 sproxy 子项目的 **AI 上下文权威源**（面向所有编码代理：Codex / Claude Code / 其它）。

> **权威源约定**：`AGENTS.md` 是唯一权威；`CLAUDE.md` 是其**同步副本**（仅因工具约定文件名而存在）。
> **修改本文件后必须同步 `CLAUDE.md`**（两者内容应保持一致，避免分叉后代理读到不同规则）。

> 上级目录 `../AGENTS.md` 与 `../CLAUDE.md` 为工作区通用指南（中文回复、UTF-8 无 BOM、SPDX 许可证头、最小改动等），全部适用于本子项目；以下内容仅补充 sproxy 专属要点，与上级冲突时以本文件为准。

## 依赖策略

- **Go 标准库优先**：功能可用标准库实现时优先使用标准库。
- **`golang.org/x/` 系列**：Go 团队维护的准标准库（如 `golang.org/x/crypto`、`golang.org/x/sys`、`golang.org/x/net` 等）可自由使用，无需额外评审。
- **第三方库**：新增非 `golang.org/x/` 的第三方依赖需审慎评估，优先选择纯 Go 实现、API 稳定、社区活跃的库。

`github.com/cocomhub/sproxy` 是一个**轻量文件上传/下载/删除服务 + 加密隧道**，附带 `sclient` 客户端二进制。Go 1.27，依赖（新增）`github.com/spf13/cobra`、`github.com/spf13/viper`、`github.com/adrg/xdg` + `gopkg.in/yaml.v3` + `golang.org/x/sys` + `golang.org/x/crypto`。

> 历史：早期版本曾包含 `/{host}/{filepath...}` HTTPS 透明转发与 `/bandwidth` 端点，已于重构移除，定位收敛为文件服务 + 隧道。

## 前端（v2）能力矩阵

> **`web/static/v2/` 有独立的能力表**：`docs/webui-capabilities.md`（同构于下文的后端能力矩阵）。
> 改动 Web UI 前**先查那张表**：最新请求胜出（`latest.js`）/ 防重复提交（`inflight.js`）/
> 数量三态（`count.js`）/ 空态门控（`dom.emptyGate`）/ 错误文案（`error-text.js`）/
> 中英切换（`i18n.js`）/ 模态与焦点陷阱（`confirm.js` + `focus-trap.auto()`）/
> 分页（`paging.js`）/ 轮询门控（`poll-gate.js`）等**都已有唯一实现**。
>
> 纪律同上：**缺能力就扩展那张表里的模块**（+ 补门禁），**不要在视图里另造一份**。
> 已有门禁强制：`latest-usage-gate` / `i18n-coverage` / `css-class-gate` /
> `error-impl-single` / `util-layer`（`make web-test` 全跑）。

## 能力矩阵与收敛原则（**写代码前先查表**）

> 目标：**不要重复实现已有能力**。新增需求先查本表；表里没有、但形态相近的，在**既有能力包**
> 里加一个**可选能力接口**（+ `Assert*` 查询助手）并在相关实现补齐 —— **不要**在消费包里
> 另造同形接口。判据：若两个包出现语义相同的接口/函数，就是重复实现 ✗。

| 能力 | 提供方（唯一实现） | 关键 API | 约定 / 用法 |
| --- | --- | --- | --- |
| 外部卷 sidecar meta 原子写（UploadSink 的可选 FS 能力） | `pkg/files`（`UploadSinkFS` 可选能力）+ 装配层（`externalUploadSink`） | `AssertUploadSinkFS` / `MetaFS() syncpkg.FS` | **可选能力**：`UploadSink` 的四个方法（MakeDir/WriteFile/Stat/Remove）**不足以原子写**；暴露底层 FS 后由 `pkg/volume/metastore` 做 tmp→rename 覆盖（**中断绝不破坏既有 meta**）。不暴露 FS 的 sink ⇒ **跳过 meta 写入并 Warn**，绝不退化为直接覆盖目标路径。 |
| 卷 meta 原子读写（任意 FS，含只读卷降级） | `pkg/volume/metastore` | `Store`（`Read`/`Write`/`Delete`，**字节级**）/ `NewFSStore(fs, prefix)` | **volume 层业务逻辑**（不改 `sync.FS` 原语）：写 `<base>.<nano>.tmp` → `Rename` 覆盖 ⇒ 中间态对读者不可见；只读卷（pikpak 无 `WriteFile`、cluster `Rename`/`Delete` 只读）由调用方传**默认卷** FS 即得「meta 落本地」降级，**无需第二套实现**。接口只搬字节 ⇒ 不依赖 `pkg/files`（避免成环）。 |
| 文件标签并入 meta（tags 与 meta 同源） | `pkg/files`（`MetaTagsUpdater` 可选能力）+ `pkg/server`（`filesMetaPolicy`） | `AssertMetaTagsUpdater` / `UpdateMetaTags` | **可选能力**（不扩 `FileMetaPolicy` 主接口，避免破坏测试替身）：打标 = 读 meta → 改 `FileMeta.Tags` → 原子写（复用 `writeMetaBlob` 的 tmp→rename + meta 桶配额）；meta 缺失 ⇒ `ErrMetaUnavailable`（拒绝凭空造，`Validate` 要求 `TotalSHA256`/`ChunkSize`）。不支持 ⇒ 调用方回落独立 `.tags` 文件（只读卷/外部卷过渡期）。 |
| 文件系统读写（本地/外部/加密/远端统一） | `pkg/sync` | `FS`：`ListDir`/`Stat`/`OpenRead`/`WriteFile`/`Rename`/`Delete`/`MakeDir` | 卷层的 `volume.Volume.FS()` 就是这个接口；**换目的地只换 FS** |
| 幂等写（目标存在即不覆盖） | `pkg/sync` | 可选 `WriteIfAbsent`（类型断言查询） | LocalFS / PrefixFS / StagingQuotaGateFS 已实现；归档/转存类写入首选 |
| 区间随机读 | `pkg/sync` | 可选 `RangeReader.OpenRangeRead` + `AssertRangeReader` + `RangeReadAll` | 远端只传输所需区间；未实现 ⇒ `ErrUnsupported`（**不得**静默整文件下载 ✗） |
| 递归枚举 | `pkg/sync` | `WalkEntries(ctx, fs, root, recursive, followSymlinks, filters)` | 取代手写 walk |
| 卷侧容量预检 | `pkg/sync` | 可选 `ReserveSpace` | 转存前预检（fail-closed） |
| 目录/对象扩展元数据 | `pkg/sync` | 可选 `MetaExtraUpdater` + `AssertMetaExtraUpdater` | 可信卷 sidecar |
| 直传 URL（presign 类） | `pkg/sync` | 可选 `DirectURLProvider` + `AssertDirectURL` | |
| 中间文件落点（staging 路径） | `pkg/sync` | `StagingProvider`（`StagingPath`/`CommitStaging`/`AbortStaging`）+ `StagingProviderSettable`（装配注入 `SetStagingProvider`）+ `AssertStagingProviderSettable`（类型断言查询） | **非 FS 能力**（不参与 `DecoratorCapabilities` 转发：staging 路径属具体后端实现，注入目标是 `Innermost`）；实现方在 `pkg/volume/ext/baidupcs`（`StorageFS`），缓存池侧实现是 `pkg/volume/cache.NewStagingProvider`；**不要**另造同形 staging 接口 ✗ |
| 用户可见文件写/读（锁 + 双账本 + sidecar + 台账） | `pkg/files` | `Service.WriteTarget` / `WriteFile` / `OpenPath` / `StatPath` | **用户内容必须走这里**；不要直连 `storage.Root`/裸 FS ✗（R25/R26） |
| 卷解析与归属 | `pkg/volume` + `registry` | `Volume.FS()`、`ResolveUserLocation`、`QuotaVolume`（`UserUsage`/`WaitStats`） | 外部/加密/封装卷都走同一层 |
| 配额记账与等待 | `pkg/quota` | `Scope/Pool.WaitReserve`、`ProbeReserve`、`Pool.WaitStats` | 排队能力由 `pkg/waitq` 提供 |
| 通用等待/排队 | `pkg/waitq` | `Queue.Acquire/AcquireUnder`、`Stats`、`Resource` 适配器 | 新排队场景复用；**禁止**再写 `sync.Cond` ✗（R36-b） |
| 统一任务恢复（WAL 续跑） | `pkg/recovery` | `Coordinator.Register/RegisterLegacy/Run` | 长任务必须 `Open` 作用域；恢复只走协调器（R37） |
| 审计（唯一提供方） | `pkg/audit` | `Service`/`Scope`/`Entry`/`Journal`；`ArchiveSealed`+`SegmentArchiver`；`QueryCold`/`OpenRange`；`OnSeal` | 归档与冷读均经 `pkg/sync.FS`；**不要**另造 sink/store 接口 ✗ |
| 长时卷扫描进度/断点续扫 | `pkg/volume`（可选 `ScanJournal` 接口）+ `pkg/volume/secretdata`（`OpenAuditScanJournal` / `.scan` 检查点）+ `pkg/audit`（`Scope.Save`/`MarkDone`/`Reopen`）+ `pkg/recovery`（legacy `user-volume-scan`） | `WithScanJournal` / `ScanJournalFrom` / `OpenAuditScanJournal` / `Scope.Reopen` | **可选能力**：`ScanJournal.Save(ctx,phase,done,total)` 写审计 WAL 进度；仅实际写进度才 `MarkDone`（完整快照命中不追加冗余 WAL），同进程重建/重扫首次 Save 前按需 `Reopen`；`.scan` Partial 检查点分阶段 `containers`→`dir_metas`→`file_metas`（只续扫、**绝不直接当索引服务**，写失效同时清理）；默认注入边界：远端 target 仅 `scan_checkpoint_path`（续扫失败可继续，不持久/信任完整快照），本地 target 或显式 `index_snapshot_path` 才启用完整快照。 |
| 用户卷生命周期（异步创建/启动恢复/运行时状态） | `pkg/server/uservolume`（`Service`/`Store`/`RuntimeState`）+ `cmd/sproxy`（`restoreUserVolumesAsync`）+ `pkg/syncmgr`（`RecoverGate`） | `GET /api/volumes/user` `state=active|scanning|disabled`；`POST /api/volumes/user?async=true` / `GET /api/volumes/user/status`；`RuntimeState.State/MarkScanning/MarkDisabled/Clear`；`ManagerOptions.RecoverGate` | **server 作用域**；状态键 `(owner,卷名)`（删除/重建成功清除旧状态）；启动恢复非阻塞、独立卷 `restoreMaxParallel=4` 有界并发 + 嵌套卷按源卷分轮，`done` 与每卷完成门放行 `syncmgr` 持久化任务（`kind=volume` 按卷等待，direct/mesh 不等）；初始失败按 30s→10m 退避后台重试，重试/注册前后复核 store 记录，删除即停止不复活；异步创建 `(owner,name)` 单飞；远程扫描态 UI 3s→30s 退避轮询 + 页面隐藏暂停。 |
| 云下载/转存内核 | `pkg/transfer` + `pkg/cloud` | `Execute` / `writeUnique` / 预处理器选型 | 归档=转存+预处理，复用同一内核 |
| HTTP 传输隔离 | `pkg/netutil` | `IsolatedTransport()` | 禁裸 `&http.Transport{}`（R19） |











| 归档打包（tar 助手） | `pkg/server/archive` | `archive.AddFileToTar` / `DefaultMaxArchiveSize` | **server 作用域**；纯函数无装配状态，HTTP 面留在装配层 |
| 跨 hub 中继转发（联邦数据面） | `pkg/server/federation` | `FederationForwarder` / `NewFederationForwarder` / `StatusError` / `DefaultRelayMaxHops` | **server 作用域**；只负责「向一个联邦对端转发一条拨号」+ 防环头；HTTP 解析/故障转移/回写留在装配层 `RelayStreamHandler` |
| 跨进程文件锁原语 | `pkg/server/filelock` | `filelock.Lock` / `filelock.Unlock` | **server 作用域**；多进程 read-modify-write 同一共享文件的互斥（Unix flock），**非选主语义**（选主走 `pkg/leader`）；进程内互斥由调用方承担（flock 同进程可重入）；Windows 降级为空操作 |
| JSON 响应写出（**唯一实现**） | `internal/httpjson` | `Send` / `SendOpt` / `SendErr` / `SendError` / `WriteBody` / `SetLogger` | **L0 横切**；装配根 `sendJSONResponse`、`pkg/files.Service.sendJSON`、`cloudtasks.writeJSON`、ratelimit 429、remotefs helper 均委托它；字节契约（成功无尾随换行 / 失败体带尾随换行）不得改；`SendErr` 用于「写失败必须被调用方感知」（信令 I5），`WriteBody` 用于预序列化字节（缓存命中）；裸写由 **R54 硬禁止**（`json_response_gate_test.go`，无基线表） |
| 路由表数据化 + 双 mux 注册 | `pkg/server/router` | `router.Route[H]` / `router.Register` / `Class` | **server 作用域（L0）**；子包用 `Routes()` 声明自己的 URL 子路径（相对前缀）+ 两端分类，装配层经 `router.Register` 一次注册到 srvMux/localMux，并注入「分类 → 包装器」映射（`h.routeWrapper`）；**分类是装配层决定**，子包不能自选 wrapper；R38 静态解析字面量表。已下放：`cloudtasks` / `share` / `notify` / `ai` / `verify` |
| 限流（滑动窗口 / per-IP 令牌桶 / 端点维度 / 并发闸 / 跨实例协调） | `pkg/server/ratelimit` | `RateLimiter` / `NewRateLimiter` / `Coordinator` / `NewCoordinator` / `NormalizeRemoteIP` | **server 作用域**；装配根经 `SetMetrics`/`SetClientIPFn`/`SetCoordinator` 注入依赖，路由挂载与 429 回包在装配层；协调计数文件 key 归一走 `internal/coordkey` |
| 跨节点读写面（只读/写协议 + loopback listener） | `pkg/server/remotefs` | `Deps` / `NewReadHandler` / `NewWriteHandler` / `StartReadListener` / `StartWriteListener` | **server 作用域**；`Deps` 恒 8 字段（装配态经窄接口注入，不反向依赖装配根）；写面只做授权 + 调 `pkg/files` 域方法（checksum/改名/版本/配额/文件锁/卷路由留在领域层）；`StartRemote*Listener` 与 listener 类型别名留在装配层（`cmd/sproxy` 是独立 module） |
| 封装卷（nested enclosure）翻译与运行期装配 | `pkg/server/enclosure` | `TranslateNestedVolume` / `TranslateNestedDecl` / `ParseNestedTarget` / `AttachEnclosureVolume` / `DetachEnclosureVolume` / `SealedAt` | **server 作用域**；**唯一职责是「用户面 `type: <wrapper>` + `extra.target: "<卷>/<子路径>"` → 装配词汇 `extra.source`」的翻译与装配编排**——翻译语义是用户面兼容面，**不改 schema**（持久化/回显保持原形态，翻译只在内存）；只接收显式参数（`*registry.Set`/logger/storage root），不持有 `*Handlers`，不反向 import `pkg/server`（R6）；封印注入/容量池继承/后端构造复用 `pkg/volume/enclosure` 单一实现 |
| 阈值告警引擎（规则/状态机/水位） | `pkg/server/alerts` | `alerts.NewFromConfig` / `Engine.On*` / `AdoptNotifyChannels` | **server 作用域**；分发复用 `pkg/server/notify`；AI 建议挂点经 `pkg/server/ai` |
| 用量统计（du / 存储分类） | `pkg/server/ops` | `WalkRoot` / `WalkFS` / `WalkUploadStats*` / `CategoriesFromBuckets` | **server 作用域**；纯遍历无装配状态，HTTP 面留在装配层 |
| checksum 巡检（全仓一致性审计） | `pkg/server/verify` | `verify.New(Deps)` / `VerifyOnce` / `Report` | **server 作用域**；依赖经 `verify.Deps` 注入；摘要统一走 `checksum.File` |
| 运行时指标注册表/渲染 | `pkg/server/metrics` | `Metrics` / `WriteMetric` / `WriteHistogram` / `RebalanceProgress` | **server 作用域**；`/metrics` HTTP 面与装配态渲染段留在装配层 |
| 分享存储（进程内/StateStore） | `pkg/server/share` | `Store` / `StateBackedStore` / `StoreIface` | **server 作用域**；HTTP 面在装配层，经别名调用 |
| AI 洞察/建议/配额/隐私 | `pkg/server/ai` | `AIInsight` / `AIAdvisor` / `AIQuota` / `AIPrivacy` / `AIEventConsumer` | **server 作用域**；事件源经 `ai.EventSource` 注入（不反向依赖装配层） |
| 服务端 WebDAV 挂载面 | `pkg/server/dav` | `dav.New(Deps)` / `Service.Handler` | **server 作用域**；`MetaPolicy` 窄接口（sidecar 联动），不反向依赖装配层 |
| S3 兼容网关（SigV4/对象/multipart） | `pkg/server/s3` | `s3.New(Deps)` / `Service.Handler` | **server 作用域**；依赖经 `s3.Deps` 注入（`MetaPolicy` 窄接口），不反向依赖装配层 |
| 周期任务调度 | `pkg/server/scheduler` | `Scheduler.Register/Start/Stop`、`Task` | **server 作用域**（零 pkg/* 依赖，L0）；任务注册内容留在装配层 |
| 通知中心（规则路由/去抖/重试/渠道/feed 渲染） | `pkg/server/notify` | `NotifyCenter.Dispatch` / `NewFromConfig` / `History` | **server 作用域**；只接受 `notify.Event`（装配层在 RecordAudit 做字段映射） |
| 批量校验（逐项表达 + 允许后端自愈） | `pkg/sync` | 可选 `BatchVerifier.VerifyMany` + `AssertBatchVerifier`；判定用 `AllVerified` | **逐项**表达结果（不得因单项不可见返回整体错误）；out-of-band 写入后调用方须 `VerifyMany` 批量确认 |
| 秒传刷新远端摘要（零传输自愈） | `pkg/sync` | 可选 `RapidRefresher.RapidRefresh` + `AssertRapidRefresher` | 外部卷 md5 不可靠时**首选**手段（比重传快几个数量级）；未命中 ⇒ 调用方回落重传 |
| 轻量摘要读取（避开冷结构 meta） | `pkg/files/meta` | 可选 `ChecksumProvider.ChecksumAndSize` + `AssertChecksumProvider` | 只有 `TotalSHA256`+`Size` 需求的热路径（如 `ExternalStat`）用它；未知时报错不伪装成功；未实现 ⇒ 回落 `Provider.FileMeta` |
| 按内容摘要反查路径 | `pkg/sync` | 可选 `ContentLocator.LookupByChecksum` + `AssertContentLocator` | 只读索引/meta，**不得**为此下载内容；未实现 ⇒ `Assert` 返回 nil（调用方按「不支持」处理，**不得**当「无命中」） |
| 目录 meta 陈旧清理 | `pkg/sync` | 可选 `DirMetaCleaner.CleanupStaleDirMeta` + `AssertDirMetaCleaner` | **幂等**（无残留 ⇒ `(0,nil)`，可重复执行）；只删本卷目录 meta，不读写用户内容 |
| 写入面自报校验键 | `pkg/files` | 可选 `UploadSinkVerifier.VerifyKey(rel)` + `AssertUploadSinkVerifier` | 写后校验必须用**写入面自报的卷内键**（`ownerKey` 映射），否则拿域侧 rel 去卷 FS 上 Stat 必然「不可见」⇒ 误判 mismatch ⇒ **删掉正确文件 + 上传 500**（2026-12-03 真机实测）；写入面未提供该能力 ⇒ **跳过校验（fail-open）**，键口径未知时宁可少校验也不误删。 |
| 缓存条目失效 | `pkg/sync` | 可选 `CacheInvalidator.InvalidateCachedObject(ctx, rel)` + `AssertCacheInvalidator` | **卷层**在检测到解密/校验失败时调用 ⇒ 缓存损坏从「永久读失败」变「一次 miss 后自动恢复」；缓存层只看密文窗口、**无法自行判定**内容损坏（判定权在卷层）；已纳入 `DecoratorCapabilities`（装饰器漏转发编译期失败）；失效失败**不重试**（重试必再命中同一坏条目） |
| 带 md5 的目录列举 | `pkg/sync` | 可选 `MD5Lister.ListDirWithMD5` + `AssertMD5Lister` | 一次 `ls -l` 拿到 md5+可靠性（同目录实测快约 95 倍）；`Size` 是**近似值**，要精确走 `ListDir`；`MD5Unreliable` 的摘要**不得**当权威 |
| 目录名枚举（不含 size） | `pkg/sync` | 可选 `NameLister.ListDirNames` + `AssertNameLister` | 外部卷逐条补精确 size 会触发网盘限流 ⇒ 只需 Name/IsDir 时用它 |
| 元数据只读审计 | `pkg/sync` | 可选 `MetaAuditor.AuditMeta` + `AssertMetaAuditor` | 只读审计卷 meta 层；**所有透明包装器必须转发**（已纳入 `DecoratorCapabilities`） |
| 孤儿块审计（清理前出清单） | `pkg/sync` | 可选 `OrphanAuditor.OrphanChunks` + `AssertOrphanAuditor` | 出**清单供人工评审**（不是 GC）；必须转发（R21/R24），未实现 ⇒ 按「不支持」处理 |
| 源文件 stat（跳过改写层） | `pkg/sync` | 可选 `SourceStatter.SourceStat` + `AssertSourceStatter` | 取装饰链**最外层**能力（不是 `Innermost`）；不可用 ⇒ 回落普通 `Stat`（fail-open） |
| meta 预热（外部卷） | `pkg/volume/secretdata` | 可选 `MetaPrewarmer.StartMetaPrewarm` + `AssertMetaPrewarmer` | 只对**外部卷**预热（本地卷是纯开销）；`disable_meta_prewarm` 默认 false=启用 |
| 不可靠 md5 对账（外部后端） | `pkg/volume/ext/baidupcs` | `ReconcileCapable`：`ScanUnreliableMD5`/`PendingReconcile`/`RetryBlobMD5Reconcile`/`RemovePendingReconcile` | 对账「内容已在云端但 md5 未收敛」；`RepairUnreliableMD5` 枚举走 `ListWithMD5`（20+ 分钟 → 8.5 分钟） |
| staging 配额回填（事后注入） | `pkg/volume/ext/baidupcs` | `StagingQuotaSettable.SetStagingQuota` | 必须在 `RegisterRoutes` **之后**注入（卷装配期拿不到 tracker）；按卷级专用作用域分账 |
| 真实存储审查（逻辑 ↔ 物理落点） | `pkg/volume` + 各卷实现 | `StorageInspector`（`Trace` / `Explain`）+ `TreeInspector`（`TraceTree` 递归树）+ `AssertStorageInspector` | **布局事实只由卷提供**；只解 meta 不读内容、只读不修复；未实现 ⇒ 501/明确报错（**禁止空结果**） |
| 服务端配置 schema / 校验 / 默认值 | `pkg/server/config` | `Config` / `Default` / `SetDefaults` / `Validate` / `LoadFromProvider` | **server 作用域**（仅 sproxy 服务端）；`pkg/server/config_alias.go` 是迁移期兼容层（新代码直接 import 本包） |
| 凭据存储与主密钥解析 | `pkg/server/credentials` | `BootstrapServerCredentials` / `ResolveCredentialMasterKey` / `BestCredential` / `BestFirstCredential` | **server 作用域**；边界＝**快照 store（StateStore 后端/双读单写/静态加密包装）+ 主密钥与 Vault token 来源解析 + Ring 凭据选取**。启动编排（`bootstrapCredentials`/`SelfCredential`/凭据轮换循环）仍留装配层；不反向依赖 `pkg/server`（R6） |
| 远程卷本地内容缓存（缓存池 + 写穿 + local_only 补传 + staging provider） | `pkg/volume/cache` | `Open`/`Pool`、`NewCachedFS`、`PurgePrefix`、`RecoverManager`、`NewStagingProvider`、`Pool.StartVerify` | **Global 能力包（无服务端依赖；当前由服务端装配消费，sclient/sproxy-mcp 尚未导入；作用域例外的显式理由：池/窗口/条目内存状态与 `pkg/sync` 的 FS 装饰器契约紧耦合，且不含任何服务端装配态，故留在 `pkg/` 而非 `pkg/server/`）**；池 = 多块本地目录 + 水位/LRU/状态快照（`<storage_root>/meta/cache/<pool>.json`，非 WAL）；`CachedFS` 是 `sync.FS` 装饰器，装配点在 `capacity.WrapStorageVolume` **内部**（`SetFSDecorator`），4 个卷入口零改动继承；缓存只加速内容（list/元数据缓存仍归 `pkg/volumestate`，R40）；故障 fail-open，`local_only` 永不淘汰、只能补传或 force purge。配置/API/迁移见 `docs/config.md`、`docs/api.md`、`docs/secret-volume.md` §3.11 |

### ★ 能力矩阵维护硬规则（用户明示 2026-12-03）

1. **能力矩阵必须实时准确，不得过时**：新增/修改/删除任何**通用基础能力**
   （`pkg/sync` 可选能力接口、`pkg/volume` 卷能力、`pkg/server/<x>` 能力包、
   `internal/<x>` 横切实现…）**必须在同一个 PR 内**同步更新本节表格与
   `docs/webui-capabilities.md`（前端侧）；**不允许**"先合代码、文档下次再说"。
2. **判据**：若 PR 里出现了新的 `type X interface`（能力接口）、新的 `AssertX(` 查询助手、
   新的 `pkg/server/<x>` 包、或删改了上述任一项的语义 —— **就必须有矩阵 diff**。
3. **门禁强制（不靠记性）**：`internal/archcheck/capability_index_gate_test.go`
   会**扫描代码**并与本表格比对：
   - 带 `Assert*` 查询助手的**能力接口**必须在本表格登记（否则红灯）；
   - 表格里登记为 `pkg/**` 的提供方路径必须真实存在（防表漂移）；
   - 表格登记的能力接口若已从代码删除，也必须同步删表项（否则红灯）。
4. **语义变更也要写**：能力语义/契约变化（如「未实现 ⇒ 返回 nil 而非空结果」）必须更新
   「约定 / 用法」列 —— 那一列是**给下一个人看的判断依据**，过时比缺失更危险。


### 标识符命名：只用 ASCII，禁止中文（用户明示 2026-12-03）

**Go 的声明标识符（函数 / 方法 / 类型 / 变量 / 常量，含测试函数）必须只用 ASCII。**
中文解释写在**注释 / 日志 / 错误信息**里（那是给人读的）；标识符是机器标识，属代码。

为什么（实测，非风格偏好）：
1. **工具链静默漏检**：本仓曾有 40 个中文命名的测试函数（如
   `TestReconcileScanPresets_包装卷翻译到基础卷`）。R66 的函数名正则 `[A-Za-z0-9_]+`
   匹配不到它们 ⇒ **这些函数整段不被扫描**，其中 3 处「secretdata 卷声明缺 `algorithm`」
   逃过门禁，直到人工逐文件核对才发现。任何「按标识符名做扫描」的门禁/脚本都踩同一个坑。
2. **可搜索性**：中文标识符无法用英文关键词 grep，编辑器符号索引与 CI 日志检索退化。

门禁 **R69**（`internal/archcheck/ident_ascii_gate_test.go`）强制此约定；
新增/改名时直接用英文描述行为（`TestBlobReconcileWiring_LooksUpCopyByRelAndRoutes`）。

### 收敛原则（必须遵守）

1. **先查表**：动手前确认能力矩阵里是否已有同类实现；有则复用（含"少写一个适配层"）。
2. **缺口的正确姿势 = 扩展能力包**：在 `pkg/sync` / `pkg/volume` / `pkg/files` 等**能力包**新增
   **可选能力接口** + `Assert*` 查询助手，并在相关实现（LocalFS/PrefixFS/各卷 FS/装饰器）补齐；
   消费方只做「查能力 → 用能力」。这样所有消费方共享一份实现 ✓。
3. **消费包禁止定义与既有能力同形的接口**：曾出现 `audit.SegmentSink`（≈ `WriteIfAbsent`）与
   `audit.SegmentStore`（≈ `FS.ListDir`+`RangeReader`）被新造后又删除 ✗ —— 这是反面教材。
4. **同一语义只留一份实现**：解码/过滤/拷贝/等待/配额记账等，跨层共用；出现第二份就是缺陷。
5. **"我加个适配层"的念头要停一下**：先问「这个能力能否上移到既有能力包？」，能则上移；
   确实只能在装配层做的（需要多子系统装配态）才留在 `pkg/server`，并写明理由。
6. **构造点收敛**：同一类对象（如冷段目录 FS）只保留**一个构造函数**，便于门禁白名单与替换
   （例：`newColdArchiveFS`，`sync.NewLocalFS` 全仓仅此一处）。
7. **门禁兜底**：新增直连点会被 R19（Transport）/R25（用户内容经 Root）/R26（`NewLocalFS` 白名单）
   /R34/R36（配额/等待）/R37（恢复）/R38（路由）拦住 ⇒ 先想"扩展能力"，而不是加白名单 ✗；
   确需例外时必须写明「为什么可以不经既有能力」。
8. **命名必须编码作用域**：`pkg/<x>` = 通用能力（server/client/tools 均可消费）；只在服务端有意义的进 `pkg/server/<x>`；只服务单个二进制的进 `cmd/<bin>/internal/<x>`。判据可执行：被 `cmd/sclient`/`cmd/sproxy-mcp` 可达才可留 `pkg/`（详见 `docs/architecture.md` §作用域分层，门禁 R6）。
9. **装配层依赖必须分域**：`Handlers` 只允许嵌入 `deps.go` 里的 `*Deps` 分组（R7 门禁，直接字段 ≤ 12）；新增依赖加到对应分组，禁止再往 `Handlers` 本体加扁平字段。

## 执行偏好

- **worktree（强制；用户 2026-11-13 明示，取代此前的「禁用 worktree」）**：
  **所有 agent 一律在独立 git worktree 内改动代码**，**绝对禁止直接在主库工作区修改任何文件**
  （含源码 / docs / 配置 / 脚本）。
  - 开工前先建：`git worktree add .worktrees/<task> -b <branch> origin/master`；
  - 之后**只在 `.worktrees/<task>/` 内**编辑、提交、推送；
  - **主库工作区只读**：仅允许 `git fetch` / `git worktree` / `git branch --show-current` 等**只读**操作；
    严禁在主库 checkout 分支、编辑文件、跑 `make fmt`/`gofmt -w` 之类**会改文件**的命令。
  - 理由（实测教训）：并发会话与子代理共享同一主库 ⇒ 直改主库会**互相覆盖**、
    **污染他人在途改动**、使 `rebase`/diff 不可控（本仓已发生过他人在我分支上 rebase 导致
    `cannot lock ref ... expected <sha>` 的事件）。
- **子代理开发**：多步骤实现计划优先使用 `subagent-driven-development` 技能；
  **每个子代理必须独占一个 worktree**（`subagent({workflow:"parallel"})` 的 `worktree:true`，
  或显式 `cwd` 指向其专属 worktree），**不得共享工作区**。

## 数据面硬化纪律（2026-12-09 沉淀）

> 详细案例、失败矩阵与门禁踩坑见
> [`docs/archive/2026-12-09-data-plane-hardening-lessons.md`](./docs/archive/2026-12-09-data-plane-hardening-lessons.md)。
> 本节只保留**必须执行**的规则；新增删除/并发/账本改动前先读归档。

1. **用户数据删除 = 数据文件先、meta 最后**：分块/parity/去重池/回收站主文件全部成功后才删 meta；
   数据删除失败 **保留 meta** 并可重试。meta 删除失败（数据已删）需按 ghost 方向登记事项/GC 收敛。
   不得依赖 `os.RemoveAll`/`WalkDir` 的顺序；显式按 `KindChunk → KindFileMeta → KindDirMeta`。
2. **长删除不得持池锁/卷锁**：锁内标 `deleting` 栅栏/生成计划 → 锁外物理删除 → 回锁内只摘
   **仍与快照完全一致**的记录；并发写回的新记录必须保留。读路径遇 deleting ⇒ miss 回源。
   删除失败恢复状态/记账时同时恢复盘亲和；不要把 deleting 检查与 Pin 拆成两次热路径锁。
3. **删除/清理入口必须校验路径形态**：回收站硬删/恢复只接受主条目，meta sidecar 路径 400；
   会话清理/回滚统一 `数据 → session.json → 目录`，不得直接 `RemoveAll`。
4. **分块下载短读必须 500**：本地/加密/external 一律拒绝「200 + 少于 Content-Length」；加密流
   定位用 `Seek/SeekPlain`，禁止 `CopyN` 丢弃前缀；缓冲池 release 必须覆盖成功/短读/错误路径。
5. **能力放对层，禁止业务 `.Inner()`（R22）**：需要穿透装饰器的可选能力（如搜索直读索引）应在
   装饰层转发（如 `CapacityFS.ListAllEntries`），装配层类型断言；新包/新能力同步满足
   notest、R6 Levels、R21/R24、R27、R78。
6. **慢外部卷不能拖死/吞掉搜索**：单卷 3s 上限 + `truncated`；即使前卷截断也要继续合并其它卷；
   搜索入口支持 `--volume`/`?volume=`。预算/深度/截断语义不得放宽。
7. **账本实例身份必须稳定**：用本地槽位（`host-slot-N`）而非 `hostname-PID`；旧 shard 合并必须先
   原子写 journal（names+total）、Total 加 total 并跳过旧名、再删旧文件；崩溃窗口不双计。
   非 Linux 的 PID 存活判定保守跳过；绝不无跨进程协调地「先删后加」。
8. **测试必须覆盖失败与并发**：删除顺序、故障注入、快照比较、队列竞态、短读、账本合并都要有
   红灯测试与变异验证；Linux 专属测试需看 CI Linux，不能以本地 skip 为绿。
9. **性能先测再改**：先区分慢在本栈还是外部卷/凭据；能定向（`--volume`）和限制单卷超时的先做，
   再考虑持久化/索引设计。默认行为高效可靠，昂贵能力保持 opt-in。
10. **提交/文档/PR 脱敏**：仓库与 PR 不留真实番号/文件名/分享 URL/凭据/真实环境名；
    统一占位符。详细结论进权威文档，案例进 `docs/archive/`，不保留操作日志。

### 工作区知识库（`cocomhub/knowledge/`，**三仓库通用**）

> 权威维护指南（结构 / 维护约定 / 为何不保留 archive / git 用法）：**`cocomhub/knowledge/README.md`**；
> 工作区级 `cocomhub/AGENTS.md` + `CLAUDE.md` 亦已载明该约定（三子项目同时生效）。**本节只作指针。**

1. **先读后探**：需要环境信息时**先查 `knowledge/`**；已有 ⇒ 直接采用，**不重复探测**。
2. **探到即维护**：得到**新的/修正的**事实 ⇒ 更新 `knowledge/local/{env,data}`；结论性经验写 `knowledge/local/notes/`，
   并在**该独立仓库**内提交（**不要**写进任何子项目仓库）。
3. **只写事实与指针**：路径/端口/开关/行为/版本/**结论**；实现细节用「文件:行」或函数名**指针**，
   **不复制代码**；**不写**操作日志 / 任务拆解 / 验收清单。
4. **凭据只记位置**（如 `~/.config/BaiduPCS-Go/pcs_config.json`）；**绝不**写入 token / 密钥 / 分享 URL（硬规则 21/21b）。
5. **过期即订正**：与现状不符直接改；旧值由 **git 历史**保留（`git log --oneline -- local/`）；
   **不再维护 `archive/<name>.<时间戳>` 副本**（与 git 重复 ⇒ 实测 53% 噪声）；
   仅需脱离 git 携带时用 `bash <cocomhub>/knowledge/export.sh`。
6. **路径用绝对路径** `<cocomhub>/knowledge/` ⇒ **任何 worktree** 读到同一份（各自另建会产生分叉）。
- **使用中文思考**
- **提交/发布相关任务先加载项目 skill**：`.pi/skills/sproxy-release-discipline/SKILL.md`（提交信息格式、破坏性变更标注与补救、release-please 发布纪律）——凡涉及 commit message 规范、BREAKING CHANGE 标注、squash 合并、release PR 审校、版本号校验的任务，按需加载该 skill 后执行。
- **文档产出/合并前先加载项目 skill**：`.pi/skills/sproxy-docs-lifecycle/SKILL.md`（文档生命周期纪律）——凡涉及设计/计划/规格文档产出、PR 合并前文档完整性审核、docs/ 结构变动、文档清理/归档的任务，按需加载该 skill 后执行。**核心约束：每次 PR 合并前将已完成的设计文档合并到权威文档（docs/*.md）；squash 合并前审核文档完整性正确性；多阶段任务允许跨 PR 但最终必须收敛成权威文档或归档精华（docs/archive/），过程产物不留 master。**
- **roadmap 规划/批量设计先加载项目 skill**：`.pi/skills/roadmap-feature-planning/SKILL.md`（roadmap 规划与批量设计）——凡涉及基于已有功能规划下一阶段路线图、为规划项批量产出设计文档（子代理并行）、汇总设计决策、合并 roadmap PR 的任务，按需加载该 skill 后执行。核心：每项规划必须有设计文件依据；子代理简报精确路径+禁 web_search；决策统一汇总；docs-only 走分支合并绝不直接提交 master。
- **并行批次实施先加载项目 skill**：`.pi/skills/parallel-batch-implementation/SKILL.md`（并行批次实施）——凡涉及 roadmap 分批并行实施、多条独立 PR 同时推进、worker 子代理分派（worktree 隔离）、子代理超时/401/失败 resume 重试、任务拆分粒度、PR 创建前 rebase、squash 合并 body 功能维度、CI flake 记录待办+rerun+积累单 PR、主 agent 只调配不亲做的任务，按需加载该 skill 后执行。核心：单任务粒度（4+ 项必拆分）；每批只启 2-3 个子代理防 401 超配额；rebase 冲突直接处理；设计文档为权威。
- **功能对抗审查先加载项目 skill**：`.pi/skills/feature-adversarial-review/SKILL.md`（功能对抗审查）——凡涉及对已合入 master 的新实现做四维度代码审核（正确性/可用性/安全性/可维护性）、按批次逐功能核验、P0-P3 分级定位缺陷并开修复 PR 的任务，按需加载该 skill 后执行。核心：修复必须 TDD + 变异命中；审查报告落盘 docs/feature-review/；审查档案 PR 永远 OPEN 不合并。

## 门禁铁律（用户明示 2026-11-13，最高优先级）

### 铁律
**门禁只能减少，不能新增。绝对禁止无声静默增加门禁。**

### 新功能"违反门禁"时的决策流程（按序判断，不得跳过）
1. **先考虑实现成本**；
2. **成本不高 ⇒ 立刻实现**（把功能做成不违反门禁的形态）⇒ **避免门禁增加** ✓；
3. **成本高 ⇒ 分析功能是否紧急**：
   - **不紧急** ⇒ **先开独立 PR 设计基础架构、提供能力并合并**；
     然后**当前功能 rebase 到最新 master，基于该新能力实现**；
   - **非常紧急** ⇒ **必须经人工确认**后，才允许增加门禁；
4. ⇒ **绝对禁止**：不声不响地把门禁基线/登记表往上调（那属「静默增加门禁」）。

### 正确姿势：把能力上移到合适的层（而非给门禁加一行）
- 需要 FS 之外的能力时，**不要直连 `FS()`**（`be.FS()` / `volume.FS()`）——那会产生 R27 直连点；
- 应**设计能力接口**并让该层实现者提供，消费方经**该层句柄**断言：
  - **后端级**：`pkg/volume/registry/backend.go` 的 `ExternalBackend` 可选能力
    （先例：`Presigner` / `URLResolver` / `MetaPrewarmer`）；
  - **卷级**：`pkg/volume/storage_volume.go` 的能力接口
    （先例：`Footprinter` / `PhysBound` / `CapacityOwner` / `StatsProvider` / `StateGeneration`）；
  - **FS 级**：`pkg/sync` 的可选能力（先例：`WriteIfAbsent` / `RangeReader` / `StorageInspector`），
    且**所有透明装饰器必须转发**（R21/R24，聚合接口 `sync.DecoratorCapabilities` 编译期强制）；
- **实例**：#1142 用 `be.FS()` + 登记 `external_fs_calls.tsv` ⇒ 违规；
  #1144 改为 `registry.MetaPrewarmer` 后端能力 ⇒ 合规（装配层 `.FS()` 计数 = 0）。

## 协作与流程硬规则（pi agent 必读）

> 完整版（含用户已确认的设计决策与全部踩坑记录）：`docs/archive/agent-operating-rules.md`；
> CI/合并细节：`docs/archive/ci-merge-process.md`。以下是必须无条件遵守的硬规则：

1. **等 CI 全绿再合并**：本仓 `master` 有 ruleset 必检 7 项（`Test`×2 / `E2E`×2 / `Test Sub-Modules` / `UI E2E` / `SonarQube`；判定以 `gh pr checks` 全绿为准）
   ⇒ 轮询 `gh pr checks` 到 `total≥14 且 pending=0`，**不用 `--auto`**；**合并后删分支**（远端 + 本地）。
2. **Benchmark 手动触发后超时即取消重试**：Benchmark 已从 PR 检查拆出为**手动触发** workflow
   （`.github/workflows/benchmark-manual.yml`，web 页面 Actions → Benchmark (manual) → Run workflow）；
   PR 不再自动跑 Benchmark ⇒ 不再因此失败阻塞。手动 run 的 job 设 `timeout-minutes: 15`（GitHub 兜底，
   超时即 cancelled），卡死由 tools/benchwatch（进程外看门狗）~2 分钟以非零码失败给出诊断；
   需要重试时对失败/取消的 job：`gh run rerun <run-id> --failed`（rerun 产生**新 job id**，必须动态取）。
3. **纯文档 PR 走 docs-only 占位通道，可秒合并**：`*.md`/`docs/**`/`CHANGELOG.md` 等在 `ci.yml` 的 `paths-ignore` 内 ⇒ `ci.yml` 不触发；但 **`ci-docs-only.yml`**（`paths` 恰好为反向）会触发并用**与 ruleset 必检 8 项同名**的秒级占位检查报 success ⇒ 必检被满足、**无需跑完整 CI**、直接 squash 合并（2026-09-17 落地并实测：README 单行改动只触发 `CI (docs-only)`，8 项占位检查全 pass，`gh pr merge --squash` 成功）。**不再需要**「文档搭在代码 PR 里」的旧手法（历史原因：此前 `bypass_actors=[]` 且 `--admin` 也绕不过必检；见 `ci-docs-only.yml` 头注释）。若改动**混有代码**（含 workflow 本身），`ci.yml` 照常触发、仍须全绿。
4. **CI 等待期并行做下一片**；上片合并后 `git rebase --onto origin/master <已合并提交>` 再开 PR（PR 里不得夹带已合并提交），推自有分支用 `--force`。
5. **TDD + 变异验证**：先写红灯测试（要有失败输出）；声称测试能抓 bug 前先**断言变异已命中**（否则「无输出」= 假绿）。
6. **提交与推送**：只 `git add` 本任务文件；多重 `-m`；**不加署名行**；推送走 https 或 SSH（本机 SSH 已验证可用：`ssh -T git@github.com` 需返回成功）；提交前
   `export PATH="$PATH:$(go env GOPATH)/bin"`（pre-commit 需 `golangci-lint`/`addlicense`）。
   **绝对禁止跳过检查直接 commit / push**（用户明示硬规则，2026-09-18 起、2026-10-02 扩展）：
   - 严禁 `git commit --no-verify` 与 `git push --no-verify`：pre-commit 为增量轻量门禁（gofmt / SPDX /
     go vet / golangci-lint / check-loopback，仅本次 commit 涉及文件），pre-push 为全量门禁
     （fmt-all → lint-all → check-ci）；两者检查结果必须真实跑通，日志落盘 `build/hooks/*.log`
     （失败后直接查看该日志定位，无需重跑）。
   - **出现环境问题或脚本故障时直接修复环境/脚本，不得以「绕过后 CI 会兜底」为由跳过**——绕过只是把
     失败推迟到 CI，并会在 master 留下未格式化/未 lint 残留（历史教训：10 文件 go fix 残留，
     见 `docs/archive/gofix-before-pr.md`）。
7. **禁用 `git stash`**（本仓有他人遗留 stash，会弹错 WIP）；不要用 sed/python 多行改 Makefile（用 Edit 工具）。
8. **子 module 改动**：新增跨 module 依赖要补 `require`+`replace`，并在 **`GOWORK=off`** 下独立构建/测试通过。
9. **接口字段用接口类型**（避免 typed-nil 陷阱）；领域包不得 import 装配层（`pkg/server`）。
10. **Web UI 改动必须带自动化测试 + 过真实浏览器 e2e**（用户明示）：纯函数补 `node --test` 单测、交互/渲染补
    Playwright e2e（`web/e2e`，必检项 `UI E2E Tests`）、新 JS 登记进 Makefile `web-test`（门禁 R10 守）。
    `make web-test` 现已挂进 ui-e2e job。
11. **交付自检**：`gofmt -l` **与 `goimports -l`** 均无输出（CI 的 golangci-lint 启用 goimports，`gofmt` 覆盖不到 import 分组）、
    `go build ./...`+`make build-all`、`make lint`+`make lint-all` 0 issues、`go test ./pkg/... ./internal/...`、
    `make test-all`、`-race`；门禁类自测必跑 `make deadcode-check`、`go test ./internal/archcheck/`（含 R14 睡眠棘轮、
    R18 并发注册门禁等）；收尾片还要 `make check-ci`（含 70% 覆盖率门禁）+ `make test-e2e`。
    **本地全绿后才 push 触发 CI**（见第 14 条）。
12. **CHANGELOG 由 release-please 生成，不再手工维护**：`CHANGELOG.md` 与版本号是 release-please 的**单一事实源**
    （`release-please-config.json` + `.github/workflows/release-please.yml`）。硬要求落在**提交信息**上：
    ① 类型正确（`feat`→Added、`fix`→Fixed、`perf`/`refactor`/`deps`→Changed；破坏性变更加 `!` 或 `BREAKING CHANGE:`）；
    ② subject 写成**用户可读的能力描述**——它会直接成为 changelog 条目。**`CHANGELOG.md` 不得保留 `## [Unreleased]` 段**
    （release-please 以第一个版本标题为插入锚点，该段因 `[` 命中正则 ⇒ 新版本段被插到它上面，且它从不被消费）；
    删除对外 API 用 `remove(<scope>): ...` 提交类型（已映射 `### Removed`），其余无法用类型表达的条目在
    **release PR** 里一次性补进该版本段。`chore`/`docs`/`ci`/`test`/`build`/`style` **也会**进 changelog（`release-please-config.json` 已移除 `hidden`，
    统一落在 `### Changed` 段；即 Conventional 类型全枚举 ⇒「未匹配类型」为空集，任何提交都不会从 CHANGELOG 消失）
    （内容重要时改用 `feat`/`fix`）。发布流程见 `RELEASING.md`；门禁 **R12** 守配置与规则的一致性。

    **提交信息与 PR 描述原则（2026-09-15 用户明示，长期有效）**：
    ① subject 一句话说清**「做了什么」（能力/行为）**，不要只写实现细节；
    ② commit 正文回答**「怎么做 + 为什么」**（背景/根因 → 改动要点 → 验证证据）；
    ③ 多个语义独立的改动拆多条 commit（每个功能/修复一条）；
    ④ **PR body 以功能维度为主**（交付了什么能力 → 背景 → 改动要点 → 验证证据），
       不要只罗列 commit 标题（好例子：#250/#255/#266/#273）；
    ⑤ **分支最后一个 commit 的 subject/正文会成为 squash 合并进 master 的信息** ⇒ 合并前把它的正文写成功能总结，
       别指望 PR body 能救回它（squash 合并后 GitHub 只把 PR 标题带进提交，正文是分支 commit 的）；
    ⑥ 合并后**不补 amend**（见硬规则 16）；
    ⑦ **不认可「squash 信息仅含 PR 标题 + commit 列表」为完成态**（2026-09-15 用户反馈：最近几批 PR 的合并信息过于单薄）。
    ⑧ **squash 合并信息格式（2026-10-02 用户明示，强制）**：
       - **title 必须包含 `(#PR号)`**（如 `feat(secret): secret 加密卷（#723）`）；
       - **body 必须按功能修改维度总结**（能力 → 背景 → 改动要点 → 验证证据），
       - **禁止**直接把所有 commit 的 subject/body 逐条拼接成 body（那是「commit 列表」，不是「功能总结」）。
13. **测试并发注册门禁（R18）**：新增测试**直接满足设计**——顶层 `func TestX(t *testing.T)` 默认必须 `t.Parallel()`；
    无法并发的测试必须**显式记录**（`internal/archcheck` 的 `TestSerialRatchet` 会**扫描全仓**并拦截），豁免条件（任一即可）:① 用例体内含 `t.Setenv/t.Chdir/os.Chdir`； ② 函数体内含标记注释 `// sproxy:serial: <短理由>`；
    ③ `internal/archcheck/serial_budgets.tsv` 白名单棘轮（**两层**：逐文件计数 + 全仓总数，**只减不增**； 上行须同步
    `docs/testing/virtual-time-conversions.md` 登记理由）。另设覆盖探针：扫描面被改窄（扫到的文件数/串行数低于下限）即红。
    历史教训：一次 +975 处 t.Parallel 的批量修补花费一个完整周期——**不要让下一次出现同类二次返工**。
    全局能力可测试化策略（2026-10-05 用户明示，长期有效）：测试**不得依赖全局可变状态**
    （包级全局注册表/共享 provider 等）来凑并行——凡全局能力，生产代码提供三件套使其可测试化：
      - **内部类型 opt**：把全局行为参数化（如 `*downloader.Registry` 等内部类型）；
      - **内部全局变量**：真实全局（如 `downloader.DefaultRegistry`）保留给生产路径；
      - **可导出全局方法**：提供取**本地实例**的构造器（`NewRegistry()`）与**按参注册**的入口
        （`RegisterXxx(reg, cfg)`——注册目标经参数注入，生产传全局、测试传本地）；包内结构提供
        内部方法直接接收内部类型变量控制全局行为。
    效果：测试用本地实例注入，不触碰全局 → 可 `t.Parallel()`。**新测试默认先问「能否并行」，
    不得默认登记串行**——只有真写共享全局/真实端口/进程外资源的才放弃 `t.Parallel()` 并登记
    `serial_budgets.tsv`。教训（#734）：一次性登记 30+ 串行把棘轮基线顶到 1810，CI merge 树
    （pull_request 合并 master 侧新增串行）因 master 侧未显式登记、slack 被吃光而红灯——
    并行化 + 同步 master + 补登记后归位到 1781。
14. **本地先过后触发 CI**：CI 里所有可本地执行的 job（lint / test / test-cover / e2e / web-test /
    notest / deadcode-check / check-loopback / 棘轮与并发门禁 )**必须在本地全绿后才 push 触发 GitHub CI**；
    逐 job 失败根因从 `gh api repos/{owner}/{repo}/actions/jobs/<id>/logs` 精确取证后修复，禁止靠猜。
15. **PR 复用纪律**：简单项直接复用**当前最新的 OPEN PR**（追加 commit）；需要特殊设计的内容
    （如一个新的测试基建门禁、一次性大改)另开后续 PR，避免历史 PR 无限膨胀。
16. **禁止 amend 已合并到远端 master 的 squash 提交**：`git commit --amend` 一旦作用在
    已 push 且合并的 squash 上，会造成历史改写且与远端 diverge ——
    修复内容必须走**新分支 + 新 PR**。本教训来自 PR #273 事故（改写已合并 squash 导致 PR diff 混入上一 PR 全部 179 文件）。
17. **测试网络客户端必须隔离（硬规则）**：测试里**禁止**使用 `http.DefaultClient` / 共享的
    `http.DefaultTransport`——并行用例的 `httptest.Server.Close()` 会打断其它用例在途的 idle 连接，表现为
    `transport connection broken: http: CloseIdleConnections called`（本仓已在 `pkg/client`(FileClient)、
    `pkg/testutil/syncmock`、`cmd/sclient` 多次实证）。做法：每测试自建 `&http.Client{Transport: &http.Transport{}}`
    （生产侧库默认也应为每实例独立连接池）。
18. **双引擎排除纪律（lint + Sonar，用户明示 2026-10-02）**：golangci-lint 与 Sonar 是两套独立引擎，
    「一处豁免、另一处误报/漏报」的漂移是质量债。规则：
    ① **优先设计修复，禁止自动排除**：新告警（复杂度 S3776/gocognit=15、结构体 ctx S8242/containedctx 等）
       先通过拆分/收编参数/状态机方法化等**设计手段**消除；只有**人工确认**「设计特意保留」（如长期驻留循环持有 ctx、
       webdav.File 接口无 ctx 参数的存储请求 ctx、状态机编排）的场景才允许加排除标记。
    ② **双标记格式（必须同时被两引擎认）**：golangci 的 `//nolint` 必须位于**注释开头**（同一注释内
       `// NOSONAR //nolint:gosec` 无效——nolint 被忽略）；正确写法是**上一行 `//nolint:linter // 理由` + 被标记行行尾 `code // NOSONAR: Sxxx — 理由`**，
       或同行 `code /*nolint:linter*/ // NOSONAR: Sxxx — 理由`（块注释 nolint 也认）。
       理由与 NOSONAR 规则号必须成对（如 `//nolint:containedctx` + `// NOSONAR: S8242`），缺一即为漂移。
    ③ **仅允许同类双排除**：排除必须同时覆盖 Sonar 规则号与 golangci linter 名，禁止只写一侧。
    ④ **复杂度红线**：认知复杂度阈值 = 15（gocognit min-complexity 15，与 Sonar S3776 一致）；
       新函数超限前必须拆 helper/早返回，禁止直接 nolint。
    ⑤ 门禁对齐：`_test.go` 与 `tools/` 已在两引擎同时豁免（sonar.test.inclusions / sonar.exclusions ↔ .golangci exclusions），
       这些目录不适用本规则。
19. **字节大小配置一律用 `pkg/units/sizex.ByteSize`（2026-10-03 用户裁决，强制）**：字节大小配置字段
    （如 `vol_capacity`、`max_upload_bytes`、`owner_quotas`、secretdata 的 `meta_pad_bytes`/`max_file_bytes`）
    必须使用 `pkg/units/sizex.ByteSize`（"1GiB" 人类可读或纯数字字节；支持 YAML/viper UnmarshalText、
    JSON 字符串/数字 UnmarshalJSON、CLI flag Set/Type、String()、Bytes()），**禁止在 config/Options 结构
    裸写 `int64` 字节字段**。单位类抽象统一放 `pkg/units` 下（子包按单位类型：`pkg/units/sizex` 为字节；
    时长/速率等后续单位类型按需新增子包，父包仅承载方向文档、不提前造接口）。`pkg/server/config/config.go` 的
    `ByteSize` 是 `pkg/units/sizex.ByteSize` 的 alias（保持既有引用零回归）。新增字节/单位类字段须遵循。
20. **外部行为依赖必须测试锁定（2026-10-05 用户明示）**：一切依赖外部系统/协议/服务的行为
    （第三方 CLI/REST/直链/CDN、网络边界、外部服务语义等）必须**逐项测试锁定**——每项外部契约
    行为在对应测试中显式断言（fake/mock 或真实链路）。维护时：
    - 新增外部依赖 → 先在 `docs/external-dependencies.md` 按分类登记条目 + 补测试锁定
      （TDD 红灯 → 实现 → 绿）；绝不允许「外部行为无锁、改了也不红」；
    - 测试红时**先对照该文档**判断「外部行为变化（依赖变更）」还是「实现回归」，禁止静默改
      实现适配未登记的依赖变化；
    - 外部行为确实变化 → 更新 `docs/external-dependencies.md` + 适配实现（测试继续锁）；
      实现回归 → 修实现，文档不动。
    目标：**外部行为变化可见、可追踪、有锁，绝不让其静默改变行为**（教训：PikPak 分享直链
    416 边界/expire 签名/keepshare 301 等若无锁，实现漂移会静默损坏下载）。
21. **PR 绝对禁止泄露真实数据（2026-10-05 用户明示，强制）**：创建 PR 时，代码、配置、文档、
    commit 信息与 **PR body** 一律禁止携带真实外部数据——真实分享 URL/链接（含子路径 token）、
    账号凭据/token、密钥/指纹、真实日志片段等。需要真实数据验证的场景：**用环境变量或 CLI flag
    在运行期传入**（默认值留空/占位），禁止硬编码入库。合并前用 `git grep` 扫描真实 URL/凭据
    模式；CI/Sonar 不豁免，泄露即数据事故。教训（#734）：tool/pikpak-hybrid 三个诊断工具曾
    硬编码真实分享 URL（含子路径 token）；URL 类真实数据按常见规范用 **CLI flag 运行期传入**
    （`-share`，默认留空 + 强制校验），凭据/密钥类用环境变量。

21b. **sproxy 全仓禁止真实/敏感数据，测试一律通用假数据（2026-10-28 用户明示，强制）**：
    **绝对禁止**在 sproxy 代码/测试/注释/文档中出现任何真实信息——真实分享 URL/容器 id/
    分享 id/网盘文件 id、真实番号（任何站点实际 code）、真实文件名/标题（含中文/日文真实内容）、
    真实 IP/域名/端口、凭据/token/密钥。一律使用**通用假数据**：`EXAMPLE-*` 占位番号、
    `REALSHAREID001`/`p5containerid` 占位分享 id、纯占位中文（无真实语义）、`example.com`/
    `127.0.0.1` 等通用地址。提交前 `git grep` 扫描：
    `keepshare.org/p<id>`、`mypikpak.com/s/<id>`、真实文件名/标题、真实 IP（凭据/分享 URL 模式见硬规则 21）；
    命中即改假数据再提交（教训 2026-10-28：normalize/restore/urlresolver 测试曾留真实番号
    与真实分享 id，全仓扫描后逐一占位化）。


21c. **新功能必须自带「兜底 / 杜绝 / 收敛」四件套（2026-12-04 用户明示，强制）**：
    **优先把功能做对的同时，必须搭配审计 / issue / 测试用例 / 门禁等配套设计**，把「高可用的兜底、
    彻底杜绝、长期收敛」一次性设计到位——**不允许"先上功能，兜底以后再说"**。

    | 配套 | 硬要求 | 本仓真实反例（都是修过的缺陷） |
    | --- | --- | --- |
    | **审计 / 可观测** | 失败必须留下日志或上报；**禁止** `_ = f()` 静默吞掉**远端/持久化**操作错误 | `applyTagsToStoreAndIndex` 只回「标签保存失败」⇒ 真实原因（`UpdateMetaExtra 文件不存在`）彻底丢失，误判成密钥损坏 |
    | **issue / 重试** | 可自愈的失败 ⇒ 登记可重试事项（`Kind*` + 执行器 + **周期**任务）；**不得**依赖「可选 GC」 | 14 处 `_ = s.inner.Delete(...)` ⇒ 孤儿永久累积；`GCInterval` 默认 0（禁用）⇒「由 GC 上收」等于永不回收 |
    | **测试用例** | 正向 + **反向（失败路径）** + 边界；**夹具必须在被测层的真实执行路径上** | `pkg/files` 的 tags 夹具把标签存独立 map ⇒ 覆盖写丢标签的缺陷被 fake 掩盖（测试"通过"却没测到） |
    | **门禁** | 新增能力/接线必须可静态扫描校验：未登记即红 + **扫描面下限**（防门禁空转） | `PutHints.DeferVerify` 定义两年**从未被读取**；周期任务注册后单测全绿但装配点被删也全绿（须源码扫描式接线测试） |

    **判据（写代码前自问四句，任一答"否"即不算交付完成）**：
    1. 这条失败路径**看得见**吗？（日志 / issue / 指标）
    2. 失败后**会自动收敛**吗？（重试 / 自愈 —— 「可选 GC 默认禁用」不算收敛）
    3. 有**反向测试**吗？（不是只测成功路径；变异必须命中）
    4. 有人**再犯**时能被**门禁**拦住吗？（含接线测试：单测注册函数 ≠ 接线生效）

    配套落地时**优先复用既有能力**（`pkg/server/issues` 的 `Kind*`/执行器/`RegisterIssuesRetryTask`、
    `pkg/tempclean`、`pkg/sync` 的能力接口），**不要**为单个功能另造一套同类机制（违反收敛原则）。

    审计方法论与「九类高发模式 + 判据 + 反例」见 **`docs/auditing-playbook.md`**：审计前先过那张表，
    按「信号 → 判据 → 反例」三步走，**避免把设计取舍误判成缺陷**（该文档同时列出了被证伪的 6 个「假缺陷」）。

## 常用命令

```bash
make build           # 本地构建（含格式化）
make build-sproxy    # 只构建 sproxy（模式：build-<cmd-name>）
make build-sclient   # 只构建 sclient
make build-ci        # CI 构建（跳过格式化）
make test            # 快速单元测试（已取消 vet/check-loopback 依赖）
make test-cover-all  # 测试 + 覆盖率收集（含子 module）
make test-packages   # 分组运行测试，快速定位失败包
make test-all        # 测试所有子 module（含 ext/ws、ext/quic、ext/grpc 等）
make build-all       # 构建所有子 module
make cover-check     # 覆盖率门禁检查（默认 70%）
make cover-html      # 覆盖率 HTML 报告到 build/coverage/cover.html
make cover-trend     # 覆盖率趋势追踪
make vet             # go vet
make lint            # golangci-lint
make bench           # 基准测试（-count=5，含数据目录追踪）
make bench-compare   # 比较最近两次 benchmark 结果
make check-loopback  # 检查测试地址是否使用不安全监听
make notest          # 检查所有包有测试文件（.notestignore 控制免检）
make gofix           # go fix ./...
make fmt             # addlicense + go fix + gofmt -s
make clean           # 删除 build 目录
make check-ci        # 全量检查入口（提交前使用）
make addlicense      # 仅注入 SPDX 头（不格式化）
make sonar-analyze   # SonarQube Cloud 分析
make sonar-remediate # SonarQube Cloud 修复
make tools           # 安装构建工具（addlicense、benchstat）
make githooks        # 安装 git hooks
make run             # build + 用 build/config.yaml 运行 sproxy
make show-version    # 打印当前构建二进制的版本

Windows 首次运行需安装 make：
  pwsh scripts/install-make.ps1

所有 CI job 通过 `make <target>` 调用，不写裸 go 命令。
```

`addlicense` 由 `make fmt` 强制注入 SPDX 头；本地缺失时：`go install github.com/google/addlicense@latest`。

版本元数据通过 `-ldflags "-X main.Version=... -X main.BuildAt=..."` 注入到 `cmd/sproxy/main.go`、`cmd/sclient/main.go` 中的 `Version` / `BuildAt` 包级变量，**不要手工改这些常量**。

### 单测技巧

```bash
# 运行单个包测试（默认已开启 -race）
go test -count=1 ./pkg/server/...

# 运行单个测试函数
go test -count=1 -run TestValidateFilePath ./pkg/server/...

# 子 module 测试需 cd 进入对应目录
cd pkg/tunnel/xfer/ext/ws && go test ./...

# 覆盖率（排除 test/ tools/ 稀释）
go test -coverprofile=cover.out ./internal/... ./pkg/... ./cmd/...
```

## 多 module workspace

根 `go.work` 组合了以下独立 `go.mod` 模块（均需 `go.work` 或 `replace` 才能联动构建）：

| 模块路径 | 说明 |
|----------|------|
| `.` | 核心库（`go.mod`，`gopkg.in/yaml.v3` + `golang.org/x/sys` + `golang.org/x/crypto`） |
| `./cmd/sproxy` | sproxy 服务端二进制（cobra+viper，replace 指向根 module） |
| `./cmd/sclient` | sclient 客户端二进制（cobra+viper+xdg，replace 指向根 module） |
| `./pkg/tunnel/xfer/ext/ws` | WebSocket 传输层子模块（独立的 go.mod） |
| `./pkg/tunnel/xfer/ext/quic` | QUIC 传输层子模块 |
| `./pkg/tunnel/xfer/ext/grpc` | gRPC 传输层子模块 |
| `./pkg/tunnel/xfer/ext/webrtc` | WebRTC 传输层子模块 |
| `./pkg/tunnel/hub/ext/kad` | Kademlia DHT 路由表扩展子模块 |

构建/测试所有模块：`make build-all` / `make test-all`。单模块操作需 cd 进入目录。

## 仓库结构

```
cmd/
  sproxy/   # 服务端：root.go（cobra 入口）+ main.go（版本变量）
  sclient/  # 客户端：多文件组织（按子命令拆分）
    cd.go, upload.go, download.go, delete.go, list.go, stat.go
    tunnel.go, relay.go, genkey.go, config.go
    batch.go, batch_delete.go, batch_rename.go
    cloud_download.go, search.go, archive.go, diag.go, mv.go
    version.go, errors.go, output.go, root.go
    internal/sclientcfg/  # viper 配置提供者
pkg/
  server/            # 核心服务逻辑：Config / Handlers / ChecksumStore
                     # UploadStore / RateLimiter / auth / validate
                     # cloud_download / downloader/ / storage_manager
                     # archive / share / versioning
  client/            # FileClient Go SDK + chunked upload/download
  tunnel/            # AES-256-GCM 加密隧道 + 分层传输架构
    tunnel.go           # 传统隧道模式（NewLocalHandler, Client.Do）
    tunnel_mux.go       # 多路复用隧道模式（NewTunnel, Tunnel.Do/Serve）
    handler_client.go   # 客户端 handler 实现
    stream.go           # 流式读写
    mux/                # 虚拟流多路复用器（Stream RWC + 帧协议 + 心跳 + 重传）
    hub/                # 星型中继：RouteTable / 节点注册 / 中继转发
      ext/kad/          # Kademlia DHT 路由表扩展（独立 go.mod）
    p2p/                # 点对点直连（P2PConn + 中继穿透）
    xfer/               # 传输层抽象（Conn{ Send/Receive/Close }）
      internal/tcp/     # TCP 传输实现（内置）
      ext/ws/           # WebSocket 传输（独立 go.mod）
      ext/quic/         # QUIC 传输（独立 go.mod）
      ext/grpc/         # gRPC 传输（独立 go.mod）
      ext/webrtc/       # WebRTC 传输（独立 go.mod）
      xfertest/         # 跨传输实现的测试工具套件
    tracing/            # 分布式追踪（span + slog 集成）
  plugin/            # 可插拔组件注册表
  provider/          # 配置提供者抽象（用于 viper 解耦）
  testutil/          # 跨包测试辅助工具
    mockserver/         # mock HTTP server
    mockdht/            # mock DHT
    mockxfer/           # mock xfer.Conn
internal/
  shortid/           # 短 ID 生成（base62，6-12 字符）
  size/              # 人类可读字节大小解析（"1GiB" → int64）
web/static/          # 嵌入式 Web UI（index.html，支持子目录浏览）
test/                # 端到端测试（构建真实二进制 + 子进程启动）
tools/               # 开发工具（gencoverview, genbenchview, genreport, gentimingview）
certs/               # 测试用证书
config.example.yaml  # 参考配置
```

## 分层传输架构（`pkg/tunnel/`）

sproxy v2 引入了可插拔传输层抽象，从下到上共 4 层（详见 `docs/architecture.md`）：

```
应用层: HTTP 路由 + sclient CLI + FileClient Go SDK
  ↑  hub 层: 节点注册 / 路由表 / 流中继 (RouteTable / RelayStreamHandler)
  ↑  tunnel 层: HTTP 请求-响应交换 (Tunnel.Do/Serve, AES-256-GCM)
  ↑  mux 层: 虚拟流多路复用 (Stream RWC + 心跳 30s/90s)
  ↑  xfer 层: 传输层抽象 (Conn{ Send/Receive/Close })
       ├── TCP (内置, xfer/internal/tcp)
       ├── WebSocket (xfer/ext/ws, 独立 module)
       ├── QUIC (xfer/ext/quic, 独立 module)
       ├── gRPC (xfer/ext/grpc, 独立 module)
       └── WebRTC (xfer/ext/webrtc, 独立 module)
```

**关键接口（`pkg/tunnel/xfer/core.go`）：**

```go
type Conn interface {
    Send(ctx context.Context, msg []byte) error
    Receive(ctx context.Context) ([]byte, error)
    io.Closer
}
```

任何传输层只需实现这 3 个方法，通过 `xfer.Register()` 即可接入上层复用系统。

## 关键路由（`pkg/server/handlers.go`）

`RegisterRoutes` 在 `cmd/sproxy/root.go` 中挂到 `http.NewServeMux`。支持两层认证：主 mux 走 SproxySig 请求签名（`authMiddleware`，凭据 Ring 非空时启用；`api_keys` 仍走独立 Bearer 多用户模式），`localMux` 走隧道密钥（`POST /tunnel` 内部路由时跳过认证）。

### 基础
- `GET /` — 301 重定向到 `/ui/v2/`
- `GET /ui/` — 嵌入式 Web UI 静态文件（CSP: default-src 'self'）；`GET /ui/{$}`（精确 `/ui/`）301 到 `/ui/v2/`
- `GET /healthz` — 文本 `OK`
- `GET /version` — 文本 `Version: x\nBuildAt: y`
- `GET /metrics` — Prometheus 风格的 metrics

### 文件操作（需 `X-File-Checksum` 头）
- `POST /upload` — multipart 字段名 `file`，文件名通过 `ValidateFilePath` 校验，支持子目录路径
- `GET /download?filename=<name>` — `ValidateFilePath` 校验防穿越；支持 `Range` header
- `POST /delete?filename=<name>` — 匹配 checksum后才删
- `POST /rename?from=<old>&to=<new>` — 重命名/移动文件

### 目录操作
- `POST /mkdir?dirname=<name>` — 创建空目录
- `POST /rmdir?dirname=<name>` — 删除空目录

### API
- `GET /api/files?subdir=path` — JSON `{files: [{name, size, checksum, mod_time, is_dir}]}`
- `HEAD /api/files/stat?filename=<name>` — 单文件元信息（响应头）
- `GET /api/files/search?q=<query>&subdir=<subdir>` — 文件名搜索（子字符串匹配）
- `POST /api/batch/delete` — 批量删除（JSON body: `{files: [...]}`）
- `POST /api/batch/rename` — 批量重命名（JSON body: `{operations: [{from, to}]}`）

### 分块上传/下载
- `POST /upload/init` — 初始化分块上传会话
- `POST /upload/chunk` — 上传一个分块
- `GET /upload/status?upload_id=<id>` — 查询分块上传进度
- `POST /upload/complete?upload_id=<id>` — 完成分块上传
- `GET /download/chunk?filename=<name>&offset=<n>&size=<n>` — 分块下载

### 文件版本管理（需配置 `versioning.enabled: true`）
- `GET /api/versions?filename=<name>` — 列出版本历史
- `POST /api/versions/restore?filename=<name>&version=<id>` — 恢复指定版本
- `DELETE /api/versions?filename=<name>&version=<id>` — 删除指定版本

### 文件分享
- `POST /api/share` — 创建分享链接（JSON body: `{filename, password?, expire_in?}`）
- `GET /s/{token}` — 通过分享 token 访问文件
- **持久化**：分享链接落 `<默认卷根>/anonymous/meta/share/<token>.json`（原子写，重启恢复未过期链接；一次性/计数/撤销/过期同步删文件；纯内存形态 = 未装配持久化目录时）

### 云端下载
- `POST /api/cloud/download` — 创建云端下载任务
- `POST /api/cloud/download/batch` — 批量创建云端下载任务
- `GET /api/cloud/tasks` — 列出云端下载任务
- `GET /api/cloud/tasks/{id}` — 查询单个任务
- `POST /api/cloud/tasks/{id}/cancel` — 取消任务
- `DELETE /api/cloud/tasks/{id}` — 删除任务

### 存档（archive 压缩/解压缩）
- `POST /api/archive` — 创建存档任务（压缩/解压缩）
- `GET /api/archive-dir` — 获取可存档目录列表

### 统计 & 存储
- `GET /api/stats` — 服务端统计信息
- `PUT /api/config` — 更新运行时配置（含 `max_storage_bytes` 动态调整）

### Hub 中继管理（需配置 `hub.enabled: true` + `RouteTable`）
- `GET /api/hub/nodes` — 列出已注册节点
- `DELETE /api/hub/nodes/{id}` — 移除节点
- `GET /api/hub/stats` — Hub 统计

### 隧道
- `POST /tunnel` — `tunnel.NewLocalHandler(nil, localMux)`，AES-256-GCM 加密的请求转发

## 配置（`pkg/server/config/`）

### 加载方式（viper，来自 `cmd/sproxy/root.go`）

1. 默认值（`Default()`）
2. 配置文件 YAML（`--config` 指定，默认 `sproxy.yaml`）
3. 环境变量（前缀 `SPROXY_`，如 `SPROXY_ADDR`、`SPROXY_STORAGE_ROOT`）
4. CLI 标志（`--addr`、`--storage-root`、`--no-tls`、`--allow-no-auth`）

优先级：CLI 标志 > 环境变量 > 配置文件 > 默认值。

配置**文件不存在时**：不报错，仅使用默认值+flag/env 覆盖（不再自动创建默认配置文件）。

`LoadConfig(path)` 函数保留用于测试兼容，不由新 CLI 调用。

### 完整配置字段

| 字段 | 类型 | 默认 | 说明 |
|------|------|------|------|
| `addr` | string | `:18083` | 监听地址 |
| `storage_root` | string | `./storage` | 多租户存储根（`<tenant>/{user,cloud,archive,chunk,version,meta}/` 桶布局） |
| `tunnel_key` | string | 已废除（忽略） | **已废除**：隧道密钥由凭据 Ring 中条目的 SK 经 HKDF 自动派生；配置该键仅历史兼容 |
| `logging.level` | string | (空→`info`) | debug/info/warn/error |
| `logging.format` | string | (空→`text`) | text/json |
| `logging.file` | string | (空) | 日志落盘路径；空 = 仅 stdout。打开失败拒绝启动（fail-closed） |
| `logging.max_size` | ByteSize | `0` | 按大小轮转阈值（MiB 粒度）；0 = 不轮转 |
| `logging.max_archives` | int | `0` | 归档份数；`max_size>0` 时必须 >=1 |
| `logging.keep_stdout` | bool | `false` | 文件 + stdout 双写 |
| `logging.compress` | bool | `false` | 归档 gzip |
| `max_header_bytes` | int | 1048576 | 最大 HTTP 头字节数 |
| `max_upload_bytes` | ByteSize | `1 GiB` | 普通（非分块）上传请求体上限（可配置；`0`/缺省 = 1 GiB 默认，超限 413） |
| `server_timeouts.read_header` | duration | `5s` | |
| `server_timeouts.read` | duration | `30s` | |
| `server_timeouts.write` | duration | `30s` | |
| `server_timeouts.idle` | duration | `60s` | |
| `server_timeouts.shutdown` | duration | `30s` | graceful shutdown 超时 |
| `tls.enabled` | bool | true | |
| `tls.cert_file` / `tls.key_file` | string | | |
| `tls.auto_tls` | bool | true | 自动生成 ECDSA P-256 自签证书 |
| `tls.client_ca` | string | | mTLS CA 证书路径 |
| `access_keys` | []AccessKey | 已废除（忽略） | **已废除**：SproxySig 凭据改由服务端凭据 Ring 承担（`<storage_root>/<owner>/meta/credentials.json` store 化）；yaml 该键被忽略，登记/轮换走 `sclient trust` / `POST /api/credentials/register` |
| `api_keys.enabled` / `.keys` | | 关闭 | 多用户 API 密钥（独立 Bearer 特性，与 store 凭据互斥，优先） |
| `rate_limit.enabled` / `.requests` / `.window` | | 关闭 | tunnel handler 限流 |
| `chunk_size` | int | 4 MB | 分块上传每块大小 |
| `max_chunk_size` | int | 64 MB | 客户端最大分块大小 |
| `upload_session_ttl` | duration | 24h | 未完成上传会话过期时间 |
| `versioning.enabled` / `.max_versions` / `.retention` / `.gc_interval` | | 关闭 | 文件版本管理（`.retention` 保留期 0=关闭，`.gc_interval` 周期 GC 间隔 0=关闭） |
| `hub.enabled` / `.node_id` | | 关闭 | 中继 Hub 配置（`relay_token` 已废除：注册准入由凭据 Ring 的 SproxySig AK+HMAC proof 提供） |
| `hub.transports.ws.enabled` / `.listen` | | 关闭 | WebSocket 传输 |
| `cors.allowed_origins` | []string | | CORS 配置 |
| `cloud_download.concurrent` | int | 3 | 云端下载并发数 |
| `cloud_download.sync_threshold` | size | 100MB | 同步阈值 |
| `provider.default` | string | | 云端下载提供者 |
| `provider.timeout` / `.retry` | | | 提供者超时/重试 |
| `max_storage_bytes` | int64 | 0（不限） | 存储上限 |

所有超时字段使用 Go duration 语法（`"30s"`、`"5m"`）。`tunnel_key` 已废除（配置忽略，见 `docs/config.md`）；隧道密钥由凭据 SK 经 HKDF 自动派生。

SIGHUP 重载范围有限：仅 `logging`（整段）与其他"软配置"会生效；`addr`/`storage_root`/`owner_quotas`/`rate_limit`/`server_timeouts`/`max_header_bytes`/`tls.enabled` 需要重启进程（`tunnel_key`/`access_keys` 已随凭据 store 化移除——凭据管理与轮换走 `sclient trust`/`/api/credentials`，与 SIGHUP 无关）。

## sclient CLI（`cmd/sclient/`）

基于 **cobra** + **pflag**，无手动解析。子命令：

| 命令 | 用途 |
|------|------|
| `upload <file>...` | 上传文件，路径保留目录结构 |
| `download <filename> [output]` | 下载文件 |
| `delete <filename>` | 删除文件 |
| `batch <file>` | 从文件逐行读取命令批量执行 |
| `batch-delete <file>` | 批量删除（从文件读取文件名列表） |
| `batch-rename <file>` | 批量重命名（从文件读取 from/to 对） |
| `list` | 列出文件（支持 `--subdir`，受 `cd` 影响） |
| `stat <filename>` | 查询单文件元信息 |
| `search <query>` | 搜索文件名 |
| `mv <from> <to>` | 重命名/移动文件 |
| `archive <name> <path>...` | 创建归档 |
| `cloud-download <url>...` | 创建云端下载任务 |
| `tunnel [flags] <url>` | 隧道请求 |
| `relay [flags]` | 中继节点模式（连接 Hub） |
| `genkey` | 生成 64 hex 密钥 |
| `config [show\|set <k> <v>]` | 配置管理 |
| `diag` | 诊断连接问题 |
| `version` | 版本 + 配置信息 |
| `cd [path]` | 切换当前目录 |
| `pwd` | 打印当前目录 |

### sclient 当前目录（`cd`/`pwd`）

`cmd/sclient/cd.go` 提供工作目录概念：
- `cd <path>` 切换目录，后续 upload/download/list/delete 等命令以当前目录为基准
- `cd /` 回到根目录，`cd ..` 返回上级
- `cd` 无参打印当前目录
- `pwd` 打印当前目录
- 相对路径自动拼接 `currentDir`；`/` 开头的绝对路径绕过当前目录

### 配置路径

基于 XDG（`github.com/adrg/xdg`）：
- Linux: `~/.config/sproxy/sclient.yaml`
- macOS: `~/Library/Application Support/sproxy/sclient.yaml`
- Windows: `%LOCALAPPDATA%/sproxy/sclient.yaml`

旧路径 `~/.sclient.yaml` 读取并提示迁移。`--config` flag 可完全覆盖默认路径。

环境变量前缀 `SCLIENT_`（如 `SCLIENT_SERVER_URL`）。

## 多层级目录支持

- 所有 handler 使用 `ValidateFilePath`（`pkg/server/validate.go`）校验用户路径
- 允许 `/` 作为目录分隔符，拒绝 `..`（路径穿越）、绝对路径、空字节、Windows 非法字符
- 服务端自动 `os.MkdirAll(filepath.Dir(target))` 创建中间目录
- ChecksumStore 的 key 包含完整相对路径（如 `dir1/dir2/file.txt`）
- API 返回的 `name` 字段使用 `filepath.ToSlash` 格式
- `GET /api/files?subdir=path` 按层级查询，默认返回根目录顶层文件
- Web UI 支持面包屑导航进入/返回子目录
- sclient `cd` 命令记录当前工作目录

## tunnel 包要点（`pkg/tunnel/`）

- **传统模式**：`NewLocalHandler(key, localMux)` → 标准 `http.Handler`，每个请求创建一个 HTTP POST（`key` 参数占位，真实密钥由认证层放入请求 ctx）
- **多路复用模式（推荐）**：`NewTunnel(mux, key)` → 在已有 mux 连接上创建隧道，`Tunnel.Do(req)` 通过虚拟流完成 HTTP 请求-响应交换
- AES-256-GCM + 随机 12 字节 nonce，nonce 前置于密文
- 统一帧协议（`application/x-tunnel-frame`）：`[4B BE metaLen][encrypted metadata][stream chunks...]`，其中 stream chunk = `[2B chunkLen][nonce|ciphertext|tag]`，默认 64 KB / chunk
- mux 层帧协议：`[4B StreamID][1B FrameType][1B Flags][2B PayloadLength][Payload...]`，帧类型含 `FrameData`/`FrameOpen`/`FrameClose`/`FrameCloseWrite`/`FramePing`/`FramePong`
- 心跳：30s Ping，90s 超时断开
- 隧道密钥由认证层根据 AK→SK 派生并放入请求 ctx，**不可热替换**（原 `UpdateKey` 已删除）

## 编码与日志

- 日志统一 `log/slog`，进程级管线是 `internal/logging`（**唯一实现**：级别 `LevelVar` 热更新 / text|json / 落盘 `logging.file` / lumberjack 按大小轮转）。新代码不要混入 `zap` / `logrus`，也不要自建第二套 sink
- 中文文案禁止 GBK/ANSI；Windows 终端注意 UTF-8 输出，避免"文件正确但终端乱码"误判
- 错误优先 `fmt.Errorf("...: %w", err)` 包装；handler 内不要把原始 error 直接抛给客户端，使用 `UploadResponse{Success,Message}` JSON 格式回包

## 测试规范

### 测试工具集
跨包可复用的测试辅助函数位于 **`pkg/testutil/`**（`github.com/cocomhub/sproxy/pkg/testutil`）：
- `TestKey()` — 64 hex char AES-256 测试密钥
- `DiscardLogger()` — 输出到 io.Discard 的 slog.Logger
- `SHA256Hex(data []byte)` — SHA-256 → hex string
- `CaptureStdout(fn)` / `CaptureStderr(fn)` — 捕获 CLI 输出

放置在 `pkg/` 而非 `internal/`，以兼顾未来 cmd 独立为 go module 时的可达性。

更多测试辅助：
- **`pkg/server/server_test_common_test.go`** — server 包内共享（testKey, testLogger, withHeader）
- **`pkg/server/integration_test.go`** — `newTestServer` + `newTestServerWithAllRoutes` 等变体
- **`pkg/client/client_test.go`** — `newMockServer`（sproxy 兼容的 mock 服务端）
- **`test/e2e_test.go`** — `startSPROXY`（构建真实二进制并启动的端到端测试辅助）
- **`pkg/tunnel/xfer/xfertest/`** — 跨传输实现的通用测试套件（`harness.go`, `pipe.go`, `suite.go`）
- **`pkg/testutil/mockserver/`** — mock HTTP server
- **`pkg/testutil/mockdht/`** — mock DHT
- **`pkg/testutil/mockxfer/`** — mock xfer.Conn

### 测试约束
1. **纯标准库测试** — 不使用 testify、gomock、gomega 等第三方断言/模拟库。延续现有 `t.Fatalf`/`t.Errorf` 模式。
2. **127.0.0.1 回环绑定** — 所有含 HTTP 服务的测试必须监听 127.0.0.1（`httptest.NewServer` 默认行为即 loopback），**禁止**监听 `0.0.0.0` 或 `localhost`（后者在 Windows 可能触发防火墙授权弹窗）。
3. **Windows 兼容** — 所有测试必须在 Windows 上通过（除标注 `//go:build !windows` 的 Unix-only 测试外）。路径分隔符使用 `filepath.Join` / `filepath.ToSlash` 处理跨平台差异。
4. **全局状态隔离** — 测试 `cmd/sproxy` 和 `cmd/sclient` 时须用 `t.Cleanup` 恢复包级全局变量（`cfgPtr`、`currentDir`、`cfgFile` 等）。
5. **Viper 隔离** — 测试优先使用 `viper.New()` 创建独立实例而非 `GetViper()` 全局单例（`LoadFromViper(v *viper.Viper)` 已接受参数）。

### 测试注意事项
1. **E2E 测试配置隔离** — 启动 sclient 子进程时，必须用 `--config` 指向临时配置文件，不要只用 `--server` flag。`--server` 不会阻止加载本地 `~/.config/sproxy/sclient.yaml` 中的 server_url/凭据等配置，导致测试行为被本机配置污染。
2. **`-race` 下超时翻倍** — 含 goroutine 的测试（特别是 mux/p2p）在 `-race` 下运行时间显著增加。Context timeout 设置时留足余量，推荐正常值的 3 倍。
3. **覆盖率测量排除`test/`和`tools/`** — `go test -cover ./...` 包含 E2E 测试包和工具包会稀释 total 覆盖率。正确做法：`go test -cover ./internal/... ./pkg/... ./cmd/...`
4. **Makefile 修改优先用 Edit tool** — sed 处理 Makefile 的多行模式（反斜杠续行、`$$` 转义、`{` `}`嵌套）极其脆弱。复杂修改用 Read + Edit 工具。

### 测试模式清单

| 模式 | 适用场景 | 示例文件 |
|------|----------|----------|
| **table-driven** | 多种输入/状态的函数级单元测试 | `handlers_test.go`, `gzip_test.go`, `cd_test.go` |
| **表驱动 + subtest** | 参数化场景分组执行 | `gzip_test.go:TestGzipMiddleware_TableDriven` |
| **httptest.Server** | HTTP handler 黑盒集成测试 | `integration_test.go:newTestServer` |
| **httptest.NewRecorder** | middleware 白盒测试 | `gzip_test.go`, `cors_test.go` |
| **mock server** | 客户端测试（模拟服务端） | `client_test.go:newMockServer` |
| **build+subprocess** | 二进制级别端到端测试 | `test/e2e_test.go:startSPROXY` |
| **fuzz** | 边界条件自动探索 | `validate_fuzz_test.go`, `calcchunksize_fuzz_test.go` |
| **chaos** | crash 恢复测试 | `e2e_test.go:TestChaos_*` |
| **concurrent** | 竞态检测 | 各 `_test.go` 中含 `sync.WaitGroup` 的测试 |

<!-- superpowers-zh:begin (do not edit between these markers) -->
# Superpowers-ZH 中文增强版

本项目已安装 superpowers-zh 技能框架（20 个 skills）。

## 核心规则

1. **收到任务时，先检查是否有匹配的 skill** — 哪怕只有 1% 的可能性也要检查
2. **设计先于编码** — 收到功能需求时，先用 brainstorming skill 做需求分析
3. **测试先于实现** — 写代码前先写测试（TDD）
4. **验证先于完成** — 声称完成前必须运行验证命令

## 可用 Skills

Skills 位于 `.Codex/skills/` 目录，每个 skill 有独立的 `SKILL.md` 文件。

<details>
<summary>展开查看 20 个 skills 列表</summary>

- **brainstorming**: 在任何创造性工作之前必须使用此技能——创建功能、构建组件、添加功能或修改行为。在实现之前先探索用户意图、需求和设计。
- **chinese-code-review**: 中文 review 沟通参考——话术模板、分级标注（必须修复/建议修改/仅供参考）、国内团队常见反模式应对。仅在用户显式 /chinese-code-review 时调用，不要根据上下文自动触发。
- **chinese-commit-conventions**: 中文 commit 与 changelog 配置参考——Conventional Commits 中文适配、commitlint/husky/commitizen 中文模板、conventional-changelog 中文配置。仅在用户显式 /chinese-commit-conventions 时调用，不要根据上下文自动触发。
- **chinese-documentation**: 中文文档排版参考——中英文空格、全半角标点、术语保留、链接格式、中文文案排版指北约定。仅在用户显式 /chinese-documentation 时调用，不要根据上下文自动触发。
- **chinese-git-workflow**: 国内 Git 平台配置参考——Gitee、Coding.net、极狐 GitLab、CNB 的 SSH/HTTPS/凭据/CI 接入差异与镜像同步配置。仅在用户显式 /chinese-git-workflow 时调用，不要根据上下文自动触发。
- **dispatching-parallel-agents**: 当面对 2 个以上可以独立进行、无共享状态或顺序依赖的任务时使用
- **executing-plans**: 当你有一份书面实现计划需要在单独的会话中执行，并设有审查检查点时使用
- **finishing-a-development-branch**: 当实现完成、所有测试通过、需要决定如何集成工作时使用——通过提供合并、PR 或清理等结构化选项来引导开发工作的收尾
- **mcp-builder**: MCP 服务器构建方法论 — 系统化构建生产级 MCP 工具，让 AI 助手连接外部能力
- **receiving-code-review**: 收到代码审查反馈后、实施建议之前使用，尤其当反馈不明确或技术上有疑问时——需要技术严谨性和验证，而非敷衍附和或盲目执行
- **requesting-code-review**: 完成任务、实现重要功能或合并前使用，用于验证工作成果是否符合要求
- **subagent-driven-development**: 当在当前会话中执行包含独立任务的实现计划时使用
- **systematic-debugging**: 遇到任何 bug、测试失败或异常行为时使用，在提出修复方案之前执行
- **test-driven-development**: 在实现任何功能或修复 bug 时使用，在编写实现代码之前
- **using-git-worktrees**: 当需要开始与当前工作区隔离的功能开发，或在执行实现计划之前使用——通过原生工具或 git worktree 回退机制确保隔离工作区存在
- **using-superpowers**: 在开始任何对话时使用——确立如何查找和使用技能，要求在任何响应（包括澄清性问题）之前调用 Skill 工具
- **verification-before-completion**: 在宣称工作完成、已修复或测试通过之前使用，在提交或创建 PR 之前——必须运行验证命令并确认输出后才能声称成功；始终用证据支撑断言
- **workflow-runner**: 在 Codex / OpenClaw / Cursor 中直接运行 agency-orchestrator YAML 工作流——无需 API key，使用当前会话的 LLM 作为执行引擎。当用户提供 .yaml 工作流文件或要求多角色协作完成任务时触发。
- **writing-plans**: 当你有规格说明或需求用于多步骤任务时使用，在动手写代码之前
- **writing-skills**: 当创建新技能、编辑现有技能或在部署前验证技能是否有效时使用

</details>

## 如何使用

当任务匹配某个 skill 时，使用 `Skill` 工具加载对应 skill 并严格遵循其流程。绝不要用 Read 工具读取 SKILL.md 文件。

如果你认为哪怕只有 1% 的可能性某个 skill 适用于你正在做的事情，你必须调用该 skill 检查。
<!-- superpowers-zh:end -->
