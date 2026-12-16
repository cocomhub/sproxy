# 用户维度卷命名空间（User-scoped volume namespace）设计

- 日期：2026-12-15
- 状态：设计定稿 / 分阶段实施
- 关联：AD-4（同一 owner 视图内同 rel 至多一卷）、显式卷契约、`GET /api/volumes/locate`

## 1. 目标与约束

1. **用户维度隔离**：每个用户拥有自己的卷命名空间；不同用户可各自创建同名**用户卷**，互不可见、互不干扰（本来也看不到其他用户的卷）。
2. **同一用户内卷名唯一**：同 owner 的命名空间内卷名不得重复；配置声明的共享/系统卷继续使用全局名，并作为保留名（用户卷不得与之同名，避免同一 owner 视图内 `?volume=` 歧义）。
3. **所有操作明确携带卷**：读/写/删/改名/移动/批量/元数据/版本/分享/回收站/缓存/配额等操作都必须以 `(owner, volume)` 定位；不再依赖「全局唯一 rel/卷名」的隐含推断。
4. **安全 fail-closed**：owner 上下文的卷查询必须只落在本人可见卷（ACL 放行）内；无法唯一归属时返回不存在/明确错误，绝不回落到其他 owner 的卷。
5. **零数据迁移**：用户卷磁盘布局已是 `<storage_root>/<owner>/meta/volume/<name>.json`（按 owner 天然隔离），文件布局也按 `<owner>/user`；本次只改运行期寻址与命名冲突规则。

## 2. 现状与根因（代码事实）

| 层 | 现状 | 影响 |
| --- | --- | --- |
| 持久化 `uservolume.Store` | 已按 `(owner, name)` 落盘；`ListByOwner` 按 owner 隔离 | 天然支持跨 owner 同名 |
| `uservolume.Store.byName` 缓存索引 | 全局按卷名索引；不同 owner 同名 ⇒ 置 `nil` 哨兵，`IndexedVolume(name)` 查不到 | 缓存装饰对同名用户卷 fail-open（不缓存），需 owner 化 |
| `volume.Volume` | 无 `Owner` 字段，卷名即身份 | 无法区分不同 owner 的同名卷 |
| `registry.Set` | `volumes` 切片、`external`/`pools`/`storageVolumes`/`roots`/`caches` 全部按**显示卷名**作 key；`AddExternalVolume` 全局重名直接报错 | 第二个 owner 无法创建同名卷 |
| `uservolume.CheckUserVolumeSlotFree` | 只要 `set.ByName(name)` 已占用（含其他 owner 私有用户卷）即 409 | 跨 owner 同名被误拒 |
| `restoreUserVolumes` | 以 `set.ByName` 判「配置已定义」并 `AddExternalVolume`（全局唯一名） | 重启恢复多 owner 同名会冲突/跳过 |
| 文件域 `files.Service` | 通过 `VolumeSet.ByName/Root/Pool/HasLocalRoot` 以卷名寻址（owner 在方法参数里但未参与卷解析） | 同名时无法 owner-scoped |
| 服务端适配 `filesVolumeSet` / `externalops` / `volumes_api` / `volumes.go` | 多数经 `Set.ByName`/`Set.External`/`Set.Pool` 按名查 | 同名时可能取错 owner 卷（必须 getAll 前先 owner 化） |
| 缓存 `volumecache` | `VolumeInfo(name)`、`liveCFS`、`EditRef.Volume`、cache 盘路径 `<卷名>/...` 都按卷名 | 同名用户卷会串缓存条目 |
| 配额 | `volume-<owner>/meta/volume/<name>.limit` 已按 owner 落盘；内存 `Set.pools` 按卷名；`quota.Scope` 按 owner+path | 运行期 pool 表需 owner 化 |
| `secretdata target` | `target: "<卷名>/<子路径>"` 解析无 owner | 用户卷作为 target 时需在 owner 上下文解析 |
| 搜索/版本/标签/回收站/分享/云任务 | 多处 `VolumeSet.ByName`、`VolumeView(name)` 以卷名寻址 | 同名用户卷需补 owner 维度（否则 fail-closed 不支持） |

结论：**不能只删掉冲突检查**——必须在运行期引入「卷实例键 = (owner, name)」，并把所有用户上下文寻址迁移到 owner-scoped 查询。

## 3. 目标模型

### 3.1 卷身份

- `volume.Volume` 增加 `Owner string`（配置/系统卷为空串 = 全局卷；用户卷为创建者 owner）。
- 新增内部键：

```go
type VolumeKey struct {
    Owner string // "" = 全局配置卷
    Name  string // 用户可见卷名
}
```

- **对外名称始终是 `Name`**（API/CLI/UI 不变）；`Owner` 只作为命名空间维度，不从卷名里拼接（避免 `owner/name` 暴露/污染缓存路径与审计字段）。
- `registry.Set` 内部所有 map（`external`/`pools`/`storageVolumes`/`roots`/`caches`）改以 `VolumeKey` 为键；提供：
  - 现有非 owner 方法 `ByName/External/Pool/StorageVolume/Root/HasLocalRoot/VolumeView/Tenant`：**仅适用于全局卷或在全集中唯一可见**；若同 `Name` 存在多个 owner 卷 ⇒ 视为歧义，返回 `false`/`nil`（fail-closed，绝不任取其一）。
  - owner-scoped 方法：`ByNameFor(owner, name)`、`ExternalFor(owner, name)`、`PoolFor(owner, name)`、`StorageVolumeFor(owner, name)`、`RootFor(owner, name)`、`HasLocalRootFor(owner, name)`、`VolumeViewFor(owner, name, use)`、`Tenant(volName, owner)`（已有 owner，改为按 `VolumeKey{owner,name}` 取本地租户缓存）。
  - 解析顺序（`ByNameFor`）：同 owner 用户卷 >（若该 owner 被 ACL 放行的）全局卷；同名冲突在创建期就拒绝（见 3.2），运行期无歧义。
  - `AddExternalVolume` 以 `v.Owner + v.Name` 判重：同 owner 重名仍报错；不同 owner 同名允许；与全局卷同名仍拒绝（保留名）。

### 3.2 命名冲突规则

- **全局卷（配置/系统）**：启动期全局唯一，名称登记为保留集合（任何 owner 的用户卷都不能与已存在的全局卷同名——包括该 owner 看不到的全局卷，避免管理员视角/卷名解析分叉）。
- **用户卷**：
  - 同 owner：`store.Get(owner, name)` 存在 ⇒ 409（沿用「用户卷已存在」）；
  - 与全局卷同名 ⇒ 409（明确提示保留名）；
  - 与其他 owner 的用户卷同名 ⇒ **允许**（对方卷不在本人视图内）。
- 错误文案区分三类：`用户卷已存在: <name>` / `卷名与系统卷冲突: <name>` /（不再出现「卷名已被占用」的跨 owner 误报）。

### 3.3 各子系统迁移要点

1. **uservolume 生命周期**
   - `CheckUserVolumeSlotFree`：删除 `set.ByName(name)` 的全局占用判据，改为上述规则（`store.Get(owner,name)` + 全局卷集合 `globalVolumeNames()`）。
   - `Create*`/`HandleDelete`/`HandleList`/settings/detail：`Set` 查询带 owner；`NoteCache/Forget/Invalidate` 以 `VolumeKey` 为键（cache service 接口加 owner 或传 canonical key）。
   - `restoreUserVolumes`：同 owner 冲突才跳过；不同 owner 同名都恢复；不再以 `set.ByName` 判断「配置已定义」，改用全局卷集合判断（只有全局配置卷才跳过持久化记录恢复）。
   - `Store.byName` 索引改为 `map[VolumeKey]*IndexedVolume` 或 owner 参数化 `IndexedVolumeFor(owner, name)`；保留旧 `IndexedVolume(name)` 仅对唯一全局/唯一用户卷可用（兼容旧装配），同名时返回 not found（安全 fail-open 不缓存）。
2. **文件域（pkg/files）**
   - `VolumeSet` 增加可选能力接口 `OwnerVolumeSet`（`ByNameFor/ExternalFor/PoolFor/RootFor/HasLocalRootFor`），不破坏现有测试替身；`filesVolumeSet` 实现委托给 `registry.Set` 的 owner-scoped 方法。
   - `runtime` 增加 `volByName(owner,name)`/`volPool(owner,name)`/`volRoot(owner,name)` 等 helper，替换 `s.rt.volSet().ByName/...` 调用（约 30 处；全部在带 owner 的域方法里）。
   - `ExternalVolumeOps` 实现（`externalops` Deps）增加 owner 感知的 `ExternalFSFor(owner,name)` / 内部 `ByNameFor(owner,name)`；`VolumeKey` 计算不变（`ResolveUserLocation(owner, path)`）。
   - 读定位 `volume.Router` 已用 `AllowedVolumes(All(), owner)`（ACL 过滤只留本人卷），无需改路由算法；只需确保 `Router.Tenant`/`existingVolumeTenant` 对 owner 卷取到正确租户（按 `VolumeKey`）。
   - `GET /api/volumes/locate` 扩充为返回 owner 视图内的候选卷（同名用户卷仅本人可见，天然不跨 owner）。
3. **缓存 `volumecache`**
   - `VolumeInfo/NoteVolume/ForgetVolume/Decorate` 以 `(owner,name)` 为键：装配期配置卷 Owner=""；用户卷注记 owner；`CacheSettings` 的 store key 增加 owner 命名空间（`cache/<owner>/<name>` 对用户卷；配置卷沿用 `cache/<name>`，兼容旧数据）。
   - `CachedFS`/`EntryRef.Volume` 需要**物理缓存卷段唯一**：使用内部规范段（例如 `u.<owner>.<name>`，满足 `ValidSegmentName`）作为缓存卷段；API/审计仍显示 `name`。旧用户卷缓存条目（按裸卷名）属可丢弃加速层：升级后旧条目不再命中，由启动重建/淘汰清理（不迁移用户数据）。
   - 运行期所属权集合 `declared`/`PoolUsers`/`decoratedVolumesForPool` 用 VolumeKey 比较。
4. **配额/账本**
   - 容量账本文件路径已按 owner：`<storage_root>/<owner>/meta/volume/<name>.limit`（无需迁移）；内存 `Set.pools` 改 `map[VolumeKey]*quota.Pool`；`PoolFor(owner,name)`。
   - `quota` 账本目录键在调用方已含 owner/rel；确认 `quota.ScopeFor(owner, rel)` 不依赖卷名（现状已按 owner）。
5. **封装/secretdata**
   - 用户卷作为 `extra.target` / `source` 时在 owner 上下文解析（建卷/恢复请求已有 owner）；持久化保持用户输入原名；`enclosure.Attach` 增加 owner 参数或使用 `ByNameFor(owner, name)`。
   - 全局配置 wrapper 只能引用全局卷（保持现状），用户 wrapper 只能引用本人可见卷/全局卷（fail-closed）。
6. **其它 service 面（后续补齐）**
   - `volumes_api`（detail/settings/refresh/export/...）、S3/DAV/WebDAV、备份/镜像、云任务产物卷、分享、版本/标签/搜索/回收站：逐项改用 owner-scoped 查询；未迁移的路径在重名场景返回明确「需要 owner 上下文」错误（fail-closed），不得回落到错误卷。
   - **AD-4**：仍保持「同一 owner 视图内同 rel 至多一卷」；显式卷操作在请求里必须带 `volume`，服务端在迁移完成后切换为「缺失 volume ⇒ 400/409 要求明确卷」（先保留现有默认回落兼容期，再统一收紧）。

## 4. 分阶段实施计划

| 阶段 | 内容 | 交付/测试 |
| --- | --- | --- |
| P0（基础原语，✅ 已落地） | `volume.Volume.Owner`；`registry.Set` 改为 `VolumeKey` 内部 map + owner-scoped 方法（`ByNameFor`/`ExternalFor`/`PoolFor`/`StorageVolumeFor`/`VolumeViewFor`/`ReplaceExternalFor`/`RemoveExternalVolumeFor`）；非 owner 方法在歧义时 fail-closed；`VolumeFrom` 填 Owner；`Store.IndexedVolumeFor` owner 索引 | 单测：`TestSet_OwnerScopedDuplicateUserVolumes`（两 owner 同名外部卷共存、owner 查询、非 owner 歧义 false、保留名/同 owner 重名拒绝、移除互不影响）；`TestStore_IndexedVolumeFor_OwnerScoped`；既有全量单测零回归 |
| P1（用户卷生命周期，✅ 核心已落地） | 创建冲突规则改为 owner 命名空间 + 全局保留名；`restoreUserVolumes` 支持多 owner 同名并恢复；删除/列表/settings 用 owner 查询；cache/service 接口带 owner | 单测：两个 owner 各建 `foo` 成功、同 owner 再建 409、与全局卷同名 409；重启恢复两个 `foo`；删除只删本人 `foo`；跨 owner 不可见 |
| P2（文件面显式 owner+volume，✅ 核心已落地） | `pkg/files`/`filesVolumeSet`/`externalops` 迁移 owner-scoped；`GET /api/volumes/locate` 返回本人视图；S3/DAV 等核心读写面 | e2e：alice/bob 各建 `foo` 并上传同名文件互不干扰；下载/删除/改名/批量/缓存开关均按 (owner,volume) 生效；`locate` 只返回本人卷 |
| P3（其余面 + 收紧） | 版本/标签/搜索/回收站/分享/云任务/备份镜像等剩余按名查询迁移；明确卷错误统一；文档能力矩阵与 API 更新 | 全量回归 + archcheck（禁止新增非 owner-scoped 的 `ByName/External` 调用点，新增棘轮门禁） |

> 每阶段独立 PR，前一阶段不改变对外行为（P0 内部能力 + 测试），P1 开始对外允许跨 owner 同名用户卷，P2 保证文件数据面全链路隔离，P3 收尾其它面与门禁。
>
> **当前落地进度（2026-12-15）**：P0/P1/P2 核心已实现（`volume.Volume.Owner`、`registry.Set` VolumeKey + owner-scoped 方法、`Store.IndexedVolumeFor`、创建/删除/恢复/列表按 owner 隔离；文件域 `owner_scope` helper + `filesVolumeSet` ListDirView/ExternalSink + `externalops` owner-aware + `externalsource`/download/upload/delete/rename/mkdir/rmdir/usage/list 链路 owner-aware，`TestUserVolumeNamespace_SameNameAcrossOwnersE2E` 锁 alice/bob 同名卷上传/下载/删除互不干扰、`TestRestoreUserVolumes_SameNameAcrossOwners` 锁重启恢复）。
> **P3 进行中**：用户卷设置持久化键已 owner 化（`ownerScopedSettingsStore`，不同 owner 同名卷的 `block_policy` 等配置互不覆盖，兼容旧按名键读取；`InjectKeyFor` 注入缓存键 likewise）。用户卷删除的设置清理已按 owner 走 `ForgetFor`（`ownerScopedSettingsStore.Delete` 只清本人 scoped 键 + 注入缓存 `owner|name|` 前缀）；同一 owner 删除用户卷时若仍有其他 owner 同名卷，不触发按名的缓存 Forget/Invalidate（避免误清他人缓存事实）。**缓存 owner 化已落地（本批）**：新增 `volume.VolumeInstanceKey(owner,name)`（owner 为空 / 配置卷退化为裸名，用户卷 `owner\x00name`）与 `volume.CacheVolumeSegment(owner,name)`（配置卷为裸卷名，用户卷 `u-<sha256前16字节hex>`，满足 `ValidSegmentName`）；`capacity.WithFSDecoratorKey` 让卷装饰器内部 key 使用实例键；`volumecache` 的 `infos`/`liveCFS`/`cipherSources`/`segmentKeys` 按实例键隔离（跨 owner 同名用户卷各自拥有独立 `CachedFS`、物理缓存卷段与失效范围，`CacheVolumeSegment` 互不相同）；`cacheSettingsStoreKey` 对用户卷变为 `cache/<owner>/<name>`（读取兼容旧 `cache/<name>` 并回落 version=0）；运行期绑定覆盖文件 `cache-bindings.ui.yaml` 的记录增加 `owner` 字段并按实例键加载/保存；presign/删除/外部卷失效经 owner-aware 回调按实例键定位；`CachedFS` 的 `EntryRef.Volume` 为用户卷哈希段（旧按裸卷名的用户卷缓存条目属可丢弃加速层，不迁移，由启动重建/淘汰清理）。**仍待迁移**：**其余服务面（本批）**：审计卷维度中间件、备份目标/自备份判据、chunkrepair、关机账本刷新、metrics 上传内核计数、quota reconcile（按卷实例键聚合、账本收敛/分片压缩/恢复）、tier 读回迁卷查询、卷导出、卷审查（trace/inspect）、卷设置 refresh、跨卷 copy/mirror 外部判定与只读源、卷保留期清理全部改为 owner-scoped 查询（`ByNameFor`/`ExternalFor`/`PoolFor`/`VolumeViewFor`/`HasLocalRootFor`）；`externalops.ResolveTransferFS` 统一转存目标解析（owner 为空时仅全局唯一卷可解析，重名歧义 fail-closed）。**R85 棘轮存量已清零并扩展扫描面**：`ownerLookupBudget=0`，正则扩为任意 `*.ByName(...)` / `*.External(...)` 调用（忽略注释行），新增即红。本批补齐：DAV 选卷、S3 命名桶/桶列表/复制源/租户解析、搜索索引直读与 externalFS、文件物理足印（owner 入参路径 + 无 owner 边界能力唯一卷解析）、文件 `ExternalDeleter` owner 化、元审计回收 HTTP/预检、remotefs 只读/写面、enclosure 封印/池继承/SealedAtFor（含 backends presign 封印回调 owner 透传）、装配层 baidupcs 同步工厂/用户卷恢复/系统卷判定/secretdata 补装/归档卷装配、volumecache 无 owner 兼容回落。尚未带 owner 的兼容边界统一改用 `volume.FindUniqueVolumeByName`（重名歧义 fail-closed）。**本批补齐云转存链路**：`pkg/cloud` 的 `TransferFSFor/VolumeFor/VolumePoolChargeFor` 与 `pkg/server/cloudtasks` 的 `Volumes.TransferFS/IsLocal/LocalPool` 均增加 owner 入参，装配层改用 `externalVolumeTransferFS(owner,...)` / `ByNameFor(owner,...)` / `HasLocalRootFor` / `PoolFor(owner,...)`，跨 owner 同名用户卷的云下载转存与归档转存互不干扰。**remotefs 同名卷候选解析也已 owner-aware**：新增 `volume.VolumesByName`，只读/写面按指纹在全部同名卷候选中逐卷校验 `MeshReaderFor + AuthorizeMeshRead/Write`（命中授权卷）；凭证分支在跨 owner 同名多候选时要求 `cred.Owner` 精确匹配（否则 fail-closed）；不再使用唯一命中兜底。chunkrepair 事项执行器从索引键 rel（`<owner>/user/...`）提取 owner 并优先按 owner 解析后端；Enabled 元数据检查遍历全部同名候选卷（任一具备自愈能力即 true）；meta 回收预检优先取 ctx actor owner，无 actor 时同名候选中唯一具备 `StrayMetaReclaimer` 能力者可解析，否则 fail-closed。打标外部卷 FS 通过 `OwnerExternalFSProvider.ExternalFSFor(owner,name)` owner-aware（旧替身回落 `ExternalFS`）；物理量能力 `PhysBound/DirPhysBound` 接口增加 owner 入参，不再按唯一卷名猜 owner；用户卷恢复的源卷就绪判定移除跨 owner 唯一兜底（仅同 owner/全局卷）。
> **缺失 `volume` 语义（已定决策）**：兼容期保留「单卷 / 唯一命中 / 默认卷回落」（旧客户端 `FileClient.Volume=""` auto 契约不破坏）；未指定 `volume` 且同一目标在 owner 可见多个卷中同时存在时，delete / rename 返回 **409 `reason=volume_required`**（提示显式 `?volume=`），不再任取首个或默认卷。全面强制显式卷属于破坏性 API 变更，未默认开启（待在版本化/客户端全部显式传卷后再评估）。

## 5. 兼容性与风险

- **兼容**：全局卷、单 owner 部署、既有数据布局与 API 形态不变；单 owner 用户卷缓存/设置键保持旧形态（可选：用户卷统一新键时清空可丢弃缓存）。
- **安全**：任何 owner 上下文查询必须先按 owner + ACL 过滤；非 owner 查询重名返回 not-found，不做「首个胜出」。跨 owner 同名卷的创建/恢复/删除有专门测试（不允许通过重名覆盖他人卷）。
- **风险点**：缓存/配额 map 键迁移、`secretdata` 封装解析 owner 上下文、S3/DAV 等外部面遗漏导致重名卷 fail-closed —— 通过 P2 核心 e2e + P3 扫描门禁（新增调用非 owner `ByName/External` 即红）收敛。
- **不做**：不引入路径前缀语法（如 `/@vol/`）；API 仍用 `?volume=<name>`（owner 由认证上下文给出），卷名不暴露 owner。

## 6. 已落地的前置项（本仓库现态）

- 文件行操作/批量 API 已显式携带 `volume`（Web UI）；`GET /api/volumes/locate` 已提供只读跨卷定位（当前 AD-4 下至多一卷命中），作为本设计 P2 冲突 UX 的基础。
- 运行期缓存绑定（`pool` 热切换 + 持久化）已落地；cache 卷键 owner 化在 P1/P2 中一并完成。
> **P3j 运行期封装声明 owner 作用域（2026-12-16 真机复测补齐）**：不同 owner 的同名封装用户卷（如 alice/bob 各建 `enc1`）在 `AttachEnclosureVolume` / 重启恢复 / `DetachEnclosureVolume` 中按 owner 作用域（全局卷 + 本人用户卷）解析声明，不再把 `set.All()` 全量交给 `enclosure.Parse` 按卷名覆盖；写入/准备列表/`EnclosureRefsOf`/源卷足印前置校验均带 owner。封印规则按物理基底卷身份聚合全 owner 声明后重设（全局源卷上各 owner 的区间并集保留；owner 私有同名基底层各自隔离）；跨 owner 同名声明若指向同一物理区间仍按 `ErrFootprintOverlap` fail-closed 拒绝。测试：`TestAttachEnclosureVolume_CrossOwnerSameNameUsesOwnDeclaration`、`TestValidateEnclosureDecl_CrossOwnerSameNameOverlapRejected`、`TestDetachEnclosureVolume_CrossOwnerSameNameOnlyErasesOwnRegion`、`TestRestoreUserVolumes_SameNameEnclosuresUseOwnDeclaration`。
