// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package files 是文件服务领域根：承载文件服务的 HTTP 处理器（按能力族分文件），
// 以及它们的能力接缝。
//
// # 构造入口
//
// 推荐 `New(tenants, opts...)`（见 options.go）：唯一必需项是租户解析，其余能力由 Option
// 注入接口，未注入的回落内建「最小可用」默认（单卷、无配额、无台账、无版本、无审计、
// 无计量、内建锁池）。领域代码只经 runtime 的 nil 安全访问器取用能力（见 runtime.go）。
//
// # 接缝形态（本工作后续各片一律遵守）
//
// 领域包只 import 下层能力包的**顶层包**（pkg/pathguard、pkg/checksum、pkg/storage、
// pkg/quota、pkg/volume）；**不得 import 子包**（如 pkg/volume/registry、
// pkg/storage/capacity）也**不得 import pkg/server**：
//
//   - 子包由门禁 R2（子包可见性）保护——只允许父域子树与装配层导入。跨域消费一律走
//     「消费者定义接口」（见 VolumeSet：领域包声明所需能力，装配层注入真实实现）；
//   - pkg/server 是装配层，反向依赖它既违反层级方向（门禁规则③：未登记包）也会成环。
//
// 因此凡是「只有装配层才知道」的东西（配置、日志器、租户/配额/校验和台账的懒建缓存、
// 装配后的卷集合、请求主体），一律经能力接口以**窄函数/窄接口**取用——绝不把 pkg/server
// 的类型（*Config / *Metrics / *Handlers…）放进接缝。
//
// # 两层：域操作 API 与 HTTP 面（D-2）
//
// 每个能力族都是**两层**，不要混写：
//
//	域操作（write_ops.go / read_ops.go）  领域逻辑：入参出参**不含 HTTP 类型**，失败以
//	                                      `*HTTPError`（状态码 + 文案 + 可选 Reason 原因码）表达
//	HTTP 面（read.go / write.go / dirs.go / rename.go / delete.go）
//	                                      薄适配：解析请求/头/参数 → 调域方法 → 写状态码与响应体
//
// 落地清单（域方法 → HTTP 面）：
//
//	WriteFile   → Upload            （POST /upload）
//	MakeDir     → Mkdir             （POST /mkdir）
//	RemoveDir   → Rmdir             （POST /rmdir）
//	RenameFile  → Rename            （POST /rename）＋ BatchRename（循环调域方法）
//	DeleteFile  → Delete            （POST /delete）＋ BatchDelete（循环调域方法）
//	List/Search → ListFiles/SearchFiles（GET /api/files、/api/files/search）
//	StatPath    → Stat              （HEAD /api/files/stat）
//	OpenPath    → Download          （GET /download）
//
// 为什么坚持两层：写面语义（checksum 门禁、mtime、原子改名、版本保存、配额双账本、文件锁、
// 卷路由）是**不变量**，必须只有一份实现——多一个写表面（分块 complete、未来的远程写面、
// 批量族）就多一处会分叉的复制。批量族已按此收敛（P2-c：只做「调域方法 → 文案映射 → 结果
// 聚合」），分块 complete 亦复用同一份副作用内核（P2-d，门禁见
// internal/archcheck/upload_side_effect_test.go）。
//
// # 组织单位是「文件」，不是「包」（R34 / P1）
//
// 本包**不再往下切子包**：只读面（列表 / 搜索 / 下载 / stat）、写面（单次上传 / 重命名 /
// 删除 / 批量）、分块族（会话存储 + init/chunk/status/complete + 分块下载）、目录族与版本族
// 的**存储侧**平铺在同一领域包内，按**文件**组织（read.go / write.go / rename.go /
// delete.go / chunked_store.go / chunked_upload.go / chunked_download.go /
// chunked_response.go / dirs.go / version_store.go）。
//
// 版本族的分工：`/api/versions` 的 HTTP 处理器（list/restore/delete）属**附属 API 面**，
// 留在装配层 pkg/server；本包承载其存储侧（version_store.go）。
//
// 只读面的分工：`/download` 与 `/api/files/stat` 的**路径解析**（kind 白名单 / 跨卷读定位 /
// 云任务归属校验）留在装配层，经能力 `DownloadPathResolver.Resolve` 交进来；处理器本身
// （ListFiles / SearchFiles / Download / Stat）在本包（read.go）。
//
// 写面的分工：`/upload`（含路径校验、并发互斥、重复检测/版本化覆盖、卷路由双账本）、
// `/rename`、`/delete` 与两个 `/api/batch/*` 的处理器全部在本包（write.go / rename.go /
// delete.go），装配层只留一行薄适配；**卷路由（VolumeRouter.Route）与文件级锁池的实现在装配层**，
// 经接缝交进来（领域包不重写第二份）。
//
// 判据（P6）：子包**只应是** ① 可复用的扩展工具集合，或 ② 真正的子领域。
// 「某个功能的处理器 + 它的存储」**不属于任何一类**——强行拆包会把父域读/写面的能力
// （卷路由、读定位、版本备份…）成批推上接缝（实测：拆包形态下 19 个接缝字段里 12 个
// 是处理器需要、存储 0 个；该实测取于写面迁入前），既没有换来边界，也把「同族必然一起改」
// 的代码拆到两个包。
//
// # 依赖方向与护栏
//
// 本包只 import 下层能力的**顶层包**（pkg/pathguard、pkg/checksum、pkg/storage、pkg/quota、
// pkg/volume）；**不得 import 子包**（pkg/volume/registry、pkg/storage/capacity 等——门禁
// R2 只允许其父域子树与装配层导入），也**不得 import pkg/server**（装配层，反向依赖既违反
// 层级方向、门禁规则③也会成环）。跨域消费一律走「消费者定义接口」（见 VolumeSet /
// StorageManager：领域包声明所需能力，装配层注入结构上满足的真实实现）。
//
// 因此凡是「只有装配层才知道」的东西（配置、日志器、租户/配额/校验和台账的懒建缓存、
// 装配后的卷集合、容量账本、锁池、卷路由与读定位、审计），一律经能力接口以**窄函数/窄接口**
// 取用——绝不把 pkg/server 的类型（*Config / *Metrics / *Handlers…）放进接缝。
//
// # 能力接口与 Option 构造（判据）
//
//  1. **唯一必需项放在编译期**：`New(tenants, opts...)` 的第一个参数（`TenantResolver`）
//     是「没有它文件服务无法工作」的能力（决定请求落到哪个存储根）；其余全部是 Option。
//  2. **默认即最小可用**：未注入的 Option 回落内建默认（单卷 `singleVolume`、无配额、
//     无台账、无版本、无审计、无计量、内建锁池、下载仅普通文件），零 Option 即可完成
//     单卷的列表/上传/下载/删除/改名/目录/批量。
//  3. **能力是接口**：`TenantResolver` / `ActorResolver` / `VolumeRouter` / `QuotaScopeProvider` /
//     `ChecksumLedgerProvider` / `DownloadPathResolver` / `FileLocks` / `ChunkedUploads` / `Versioning` /
//     `Auditor` / `Metrics`——方法每次调用读实时状态，故**不存在「取用函数 vs 快照值」的
//     形状歧义**，配置热更新天然可见（例：`Logger` 是 `func() *slog.Logger` 取用函数）。
//  4. **nil 语义由实现表达**：未装配的卷集合/容量/台账/配额在 runtime 访问器（runtime.go）
//     或装配层适配器（pkg/server 的 filesRuntime.Volumes/Capacity）内部判 nil 后返回
//     nil 接口，调用点按既有语义跳过；装配层**不需要**「nil 具体指针装入接口会变成非 nil
//     接口」的 typed-nil 守卫。
//  5. **配置原子化（C1+C2）**：配置跟随它所配置的能力——`ChunkedUploads` 自带容量回退
//     预留、`Versioning` 自带启停与保留上限；独立可调的纯配置项（`ChunkSize`）走
//     `WithChunkSize` 单独覆盖。
//
// # DTO 与响应写出
//
// HTTP 契约 DTO 按**族**分文件，定义在写出它的处理器所在处，响应统一经本包的 `sendJSON`
// （在 `service.go`）写出。三种形态（判据：`pkg/server` 侧是否存在同一契约的第二份定义）：
//
//  1. **单一事实源**——只读面列表契约 `FileInfo` / `ListResponse`（`read.go`）与写面的批量
//     契约 `BatchOperationResult` / `BatchResponse`（`service.go`）及批量请求体
//     （`BatchDeleteRequest` / `BatchDeleteFile` 在 `delete.go`，`BatchRenameRequest` /
//     `BatchRenameOp` 在 `rename.go`）：处理器已在本包，`pkg/server` 侧**没有**同名外壳
//     （其测试直接引用 `files.*`），故**不存在**跨侧漂移面，无需守卫。
//  2. **两份定义 + 逐字节守卫**——通用外壳 `UploadResponse`（`service.go`）：`pkg/server` 侧的
//     同名类型被 cloud/auth/share 等 400+ 处使用（不属本域，无法随本域删走），两侧 JSON 形状
//     由 `pkg/server/response_drift_test.go` 逐字节守卫（字段名 + tag + 序列化字节）。
//  3. **冻结表 + 三方守卫**——分块族 DTO（`chunked_response.go`）：与
//     `pkg/server/chunked_wire_drift_test.go` 的冻结表、SDK（`pkg/client`）及 Web UI 构造
//     三方对齐，防「服务端解析 ↔ 客户端构造」分叉。
//
// 注：批量族 DTO 与 SDK（`pkg/client` 的同名类型）构成**客户端侧第二份定义**，两侧由
// 各自的读写路径行为测试覆盖（本包无跨侧断言，与迁移前的 `pkg/server` ↔ SDK 关系相同）。
//
// # 跨族共享的纯函数
//
// `fileChecksumRoot`、`atomicRenameRoot`、`drainAndVerifyBody`、
// `defaultVolumeAllows`、`locateForRead`（五个都在本文件末尾，按此顺序）
// 与 `formatContentDisposition`
// （在 `chunked_response.go`）、`volumePoolForTenant`（在 `version_store.go`）、
// `volumeFileExists`（在 `read.go`）、`copyWithContext`（已收敛到 `internal/iocopy`）
// 在 `pkg/server` 侧另有消费者，
// 既不能随本族从那边删走、本包也无法 import `pkg/server`（规则③）。故本包持**语义等价的
// 本地实现**，逐条注明对应实现，并由 `pkg/server` 的源码级等价断言守卫
// `atomicRenameRoot`、`volumePoolForTenant`、`volumeFileExists`、`copyWithContext`、
// `defaultVolumeAllows`、`locateForRead`、`drainAndVerifyBody`、`formatContentDisposition`、
// `normalizeOwner` 与两个 `*ChecksumRoot` 包装。
//
// `checksumReader` **不属**此类：它已改为委托 G0 基础包 `checksum.Reader`（单一事实源），
// 不再与 `pkg/server.Checksum` 各持一份 sha256 实现；守卫改判为「两侧都必须委托
// `checksum.Reader`」（重新内联本地实现即红）。
//
// `verifyFileWithChecksumRoot`（同为本文件末尾）**不属于**此类：写面迁入后其消费者全部在
// 本包，pkg/server 侧的同名实现已随之删除 ⇒ 单一事实源。
//
// # 构造函数规则
//
// `New` 只强制**唯一必需项**（`TenantResolver`）；其余能力未注入即回落内建默认，不再有
// 「缺一即 panic」的全量表。默认与降级分三类：① 有缺省值（`Logger` 回落 `slog.Default()`、
// 分块大小回落 internal/size 默认）；② 有单卷默认实现（`VolumeRouter` 由 `TenantResolver`
// 派生）；③ 未装配即 nil（配额/台账/审计/计量/分块），调用点按既有语义跳过。
package files

import (
	"context"
	"io"
	"io/fs"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/cocomhub/sproxy/internal/httpjson"
	"github.com/cocomhub/sproxy/pkg/checksum"
	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// VolumeSet 是文件服务域需要的**运行时卷集合**能力（消费者定义接口）：枚举卷（含默认卷，
// 声明序）、取默认卷（ACL 回落护栏与默认卷名解析）、按卷名取卷（`?volume=` 列表过滤用，
// `ByName` 返回的 Volume 与 `All()` 同源）、按卷名取卷根（存在性探测）、按卷名取容量池
// （删除后释放）。
//
// 为什么是接口而不是直接 import `*registry.Set`：门禁 R2（子包可见性）规定
// pkg/volume/registry 只允许 pkg/volume 子树与装配层导入——pkg/files 是**另一个领域**，
// 不得直接依赖它（这也是 R2 存在的意义：跨域消费走能力接口，而非伸进对方内部）。
// 装配层的 `*registry.Set` 结构上满足本接口，无需任何适配代码。
//
// **接口宽度只随域内实际消费增长**（不是「装配层有什么就搬什么」）：`ByName` 由只读面的
// `?volume=` 过滤引入（ListFiles），`Default` 由写面的默认卷 ACL 护栏引入
// （defaultVolumeAllows / locateForRead，rename 与 delete 用）；两者取的都是**同一个已注入
// 对象**上的既有方法，不新增接缝字段、也无需任何适配代码。
//
// **nil 语义**：未装配卷集合时 runtime 访问器返回 nil（见 runtime.go），装配层适配器只需
// 在方法内判 nil 后返回 nil 接口（`filesRuntime.Volumes()`），无需逐字段 typed-nil 守卫。
type VolumeSet interface {
	Default() volume.Volume
	All() []volume.Volume
	ByName(name string) (volume.Volume, bool)
	Root(name string) *storage.Root
	// HasLocalRoot 报告该卷是否为**本地根形态**（有 *storage.Root；外部/封装卷为 false）。
	// M3：取代 `Root(name) != nil` 这类**间接探针**（把「是否本地卷」语义显式化，并减少裸
	// root 访问器面；`Root` 的剩余调用点由 archcheck R28 棘轮登记）。
	HasLocalRoot(name string) bool
	Pool(name string) *quota.Pool
}

// ExternalEntry 是外部卷（非本地后端）目录条目的领域视图（逻辑目录浏览的明文信息）：
// 只含 Name/Size/MTime/IsDir，不暴露底层分片名与加密 meta。装配层（pkg/server）在适配
// sync.FS 的 ListDir 结果时转换为本类型。
type ExternalEntry struct {
	Name  string
	IsDir bool
	Size  int64
	// MTime 是条目修改时间（UnixNano；0 = 未知）。列表给出 mod_time 需要它。
	MTime int64
	// Checksum 是底层 FS 自报的**整文件 SHA-256**（`sync.Entry.ChecksumType == "sha256"` 时
	// 透传；空 = 未知，由消费方 stat 兜底）。只认 sha256——ETag 等非 SHA-256 算法不得填入
	// （它会直达 Web UI 的 checksum 门禁）。
	Checksum string
}

// VolumeViewLister 是**唯一的目录列举能力**（设计 docs/archive/2026-10-28-volume-state-maintenance.md §15.2）：
// 经卷视图（装配层 `VolumeView`，含可信封装/容量/状态缓存装饰）列出任意可见卷的直接子项。
//
// **本地卷与外部卷共用这一条路径**（2026-10-29 收敛：`ExternalList` / `ExternalVolumeSource`
// 已删除）——键空间差异（共享卷 owner 前缀 / 独立卷无前缀）由装配层用
// `Volume.ResolveUserLocation` 统一处理，领域层只传 `(owner, subdir)`。
//
// supported=false 表示「本层不提供该能力」（卷集未装配 / 卷不存在或未授权）⇒ 调用方回落实时
// 扫描（本地卷）或空结果。缓存开关（`volume_state.disable`）不影响本能力——它决定视图是否带缓存。
type VolumeViewLister interface { // NOSONAR: S8196 — 能力接口（非 -er 角色命名），设计保留
	ListDirView(ctx context.Context, volName, owner, subdir string) (entries []ExternalEntry, supported bool, err error)
}

// VolumeContentLocator 是「按内容哈希反查卷内路径」能力（可选注入，2026-11-17）。
//
// 为什么需要：上传结果/manifest 记录的是**上传当时**的 rel，文件事后可能被**改名纠正**或
// **目录搬移**（`docs/` 里 #42/#47 都是既有能力）⇒ 用旧 rel 做 Stat 会 `not found`，调用方只能
// 保守拒绝（如"删除本地原件"的重入校验）✗。按**内容哈希**反查即可解耦路径变化。
//
// 语义：返回该卷内与 checksum 匹配的**全部** rel（卷内相对路径，不含 owner 前缀）；无命中 ⇒ 空。
// 只读索引/元数据，**不下载内容**。未注入 ⇒ 上层按"不支持"处理（不得当成无命中 ✗）。
type VolumeContentLocator interface { // NOSONAR: S8196 — 能力接口（非 -er 角色命名），设计保留
	LocateByChecksum(ctx context.Context, volumeName, owner, checksum string) ([]string, bool)
}

// ExternalDeleter 是外部卷删除能力（C2，2026-10-06）：files 域用它在不 import pkg/sync
// 的前提下删除外部卷文件（secretdata 等无 *storage.Tenant 的后端）。rel 为用户桶内相对
// 路径（如 user/videos/x）——实现侧负责 owner 前缀/键空间适配（ResolveUserPath）。
type ExternalDeleter interface {
	// StatSize 返回卷上 owner 的 rel 文件大小与存在性（删除前计量；目录 → (0,true,nil)）。
	StatSize(ctx context.Context, volumeName, owner, rel string) (int64, bool, error)
	// Delete 删除卷上 owner 的 rel 文件（整流，外部卷无原子 quarantine；失败原样返回）。
	Delete(ctx context.Context, volumeName, owner, rel string) error
}

// VolumeTypeClassifier 是卷**类型 → schema category**的分类能力（可选注入，经
// WithVolumeTypeClassifier）：CategoryOf(typ) 返回 wrapper|linked|mt-local|""。
//
// 为什么需要它：卷的展示分类（`volume_category`）事实源是 `registry.CategoryOf`——它含
// **wrapper 处理层注册表的动态投影**（enclosure.RegisterWrapper 经 MarkWrapperType 登记），
// 而 pkg/files 不得 import pkg/volume/registry（门禁 R2：跨域消费走能力接口），故由装配层
// 适配器转发注入。
//
// **未注入 → 领域侧回落内置基线名单**（见 Service.volumeCategoryFor：secretdata/secrets/
// egress，零回归兜底；生产装配恒注入）。因此新增 wrapper 类型**只须在 registry 侧登记**
// 即可被列表分类识别，无需改动领域包。
type VolumeTypeClassifier interface {
	// CategoryOf 返回类型 typ 的 schema category。实现方按 registry 语义给出：
	// wrapper 封装卷 → "wrapper"、本地类型 → "mt-local"、其余外部类型 → "linked"；
	// 领域侧只在 == "wrapper" 时填展示分类，其余一律留空。
	CategoryOf(typ string) string
}

// ExternalVolumeDeleter 是 VolumeSet 的**可选扩展**：按卷名返回外部卷删除能力。
// 未知卷名/非外部卷（本地卷）→ nil。files 域在删除路径用类型断言探测——
// 断言失败 = 未提供外部删除能力，delete 走既有本地卷路径（零回归）。
type ExternalVolumeDeleter interface {
	ExternalDeleter(name string) ExternalDeleter
}

// ExternalSinkSource 是 VolumeSet 的**可选扩展**：按卷名返回外部卷**写入面**（UploadSink）。
//
// 为什么需要：分块上传外部卷（2026-10-22 缺陷修复）在 init 时经 `Route` 拿到 Sink，但
// complete 可能发生在**进程重启之后**（断点续传）⇒ 不能把 Sink 存在会话里（接口不可序列化），
// 而必须按 `session.Volume` 重新解析。本能力与 `ExternalVolumeDeleter` 同模式：装配层适配器
// 实现，领域侧按需类型断言（未实现 = 无外部写面，外部卷分块上传 fail-closed）。
//
// 与 `RouteTarget` 的区别：本接口**不做预留**（分块上传的预留已在 init 由 Route 完成并挂在
// 会话上）——重新 RouteTarget 会双计配额。
// owner 用于键空间映射（共享卷 owner 前缀）；已存在卷/类型不支持 → nil。
type ExternalSinkSource interface {
	ExternalSink(owner, volName string) UploadSink
}

// ExternalFileChecksum 是 ExternalDeleter 的**可选扩展**（评审 CRIT-1，2026-10-07）：
// 返回卷上 owner 的 rel 文件的实际内容 SHA-256（hex，明文）。deleteExternalFile 用它
// 做「ExpectedChecksum 非空且与实际不符 → 保留文件 + 400」门禁（对齐本地删除契约——
// 否则外部封装卷删除完全绕过 checksum 校验，客户端随手带错 checksum 即删）。
//
// 未实现（未来非 FS 后端）→ 删除路径在 ExpectedChecksum 非空时**无法校验**，回落
// StatSize 的 size 锚做弱校验并告警（记录取舍：强内容校验由实现侧提供，缺失即降级）。
type ExternalFileChecksum interface {
	FileChecksum(ctx context.Context, volumeName, owner, rel string) (string, error)
}

// StorageManager 是本域需要的**容量核算**能力（P5 回退预留路径：quota 未装配时按字节
// 预留/释放，超限拒绝上传）。
//
// 为什么是接口而不是直接 import `*capacity.StorageManager`：`pkg/storage/capacity` 是
// `pkg/storage` 的**子包**，门禁规则②不允许本包直接 import（跨域消费走能力接口）。
//
// **类别由装配层适配器固定**（`capacity.CategoryChunked`），故方法名带 Chunked 而非 category
// 形参——领域包不得重复该类别常量（重复即两处定义、可漂移）。
//
// **typed-nil 陷阱**：nil 的具体指针装入本接口会得到非 nil 接口，使 `deps.StorageManager != nil`
// （P5 回退路径闸门）判断失效。装配层必须先判 nil 再赋值。
type StorageManager interface {
	// WaitReserveChunked 预留分块上传所需的全局容量（**不足时排队重试**，非立即失败）。
	// ctx 用于在客户端断连/请求取消时立即打断等待。
	WaitReserveChunked(ctx context.Context, bytes int64) error
	ReleaseChunked(bytes int64)
	Usage() int64
	MaxBytes() int64
}

// Metrics 是本域需要的计量能力（分块下载成功写出后记传输字节；写面记上传字节/文件数与
// 删除数）。nil = 未装配计量。
//
// 方法集只随**域内实际消费**增长：`RecordUpload` / `RecordDelete` 由单次上传与删除族引入
// （`RecordDownload` 由分块下载引入）——三者都是装配层 `*Metrics` 上的既有方法，加宽接口
// 不新增接缝字段、无需适配代码。
//
// **nil 语义**同 StorageManager：未装配即 nil（runtime 访问器已判 nil）。
type Metrics interface {
	RecordUpload(bytes int64)
	RecordDownload(bytes int64)
	RecordDelete()
	// RecordVolumeIO 记一次卷 IO（upload/download）指标（roadmap §3 P1）：请求总数 + 失败数 +
	// 累计延迟，按卷+操作打标签。volume 空 = 卷未装配（旧路径）。
	RecordVolumeIO(volume, op string, latency time.Duration, ok bool)
	// RecordUploadForOwner / RecordDownloadForOwner 记 per-owner 上传/下载字节（计量报告
	// roadmap 11.10-⑩ 片 2）：成功路径按请求主体记入 usageStore 与 /metrics owner 序列。
	RecordUploadForOwner(owner string, bytes int64)
	RecordDownloadForOwner(owner string, bytes int64)
}

// DownloadPath 是 `ResolveDownloadPath` 的解析结果：目标租户 + 租户根内相对路径 + 用户可见名。
// 所有下载 kind（普通 / cloud_task / cloud_archive）都被装配层解析为同一形状后交进来。
//
// **外部卷读分化（2026-10-05 通用文件获取）**：secretdata/baidupcs 等外部卷没有
// *storage.Tenant（Tenant 为 nil），装配层经 RedirectURL / Source 两个可选字段分化——
// `files` 域只消费分化好的值，不经 registry 接触外部后端（R2 门禁）。
type DownloadPath struct {
	// Filename 是用户可见文件名（Content-Disposition / 日志用）。
	Filename string
	// VolumeName 是文件所在卷名（空 = 卷未装配/默认卷旧路径；卷 IO 指标用）。
	VolumeName string
	// Tenant 是文件所属租户（经 Tenant.Root() 打开，os.Root 防符号链接逃逸）。
	// 外部卷（secretdata/baidupcs）为 nil——走 RedirectURL/Source 分支。
	Tenant *storage.Tenant
	// Rel 是租户根内相对路径（如 user/dir/f.txt、cloud/<taskID>/<file>、archive/<name>）。
	Rel string
	// RedirectURL 是 302 直链目标（B 态：明文外部卷且未私密）。非空时 Download /
	// DownloadChunk 在打开文件前 http.Redirect(302)，流量不经服务端；Stat 不据此
	// 重定向（仍回元信息，经 Source）。
	RedirectURL string
	// Source 是可选的「服务端读取源」（A/C 态：secretdata 加密卷 / 私密外部卷）。
	// 非 nil 时 OpenPath/StatPath 改经它打开/stat，绕过 dp.Tenant.Root()（本地卷
	// 恒 nil → 零回归）。
	Source DownloadSource
	// Ciphertext 为 true 时请求 at-rest 加密卷的**存储原样字节**（不解密）——加密只在
	// 存储层，用户常规访问恒为明文；此开关供备份/迁移/带外校验等需要密文的场景。
	// 非加密卷该标志无副作用（原始字节 == 明文）。
	Ciphertext bool
}

// SeekReadCloser 是服务端读取流形态（2026-10-05）：同时满足 io.ReadSeeker（http.
// ServeContent 消费）与 io.ReadCloser（OpenedFile.File 关闭语义）。实现方把
// OpenRangeRead 适配为此形态（如 syncpkg.RangeSeeker：Read/Seek/Close）。
type SeekReadCloser interface {
	io.Reader
	io.Seeker
	io.Closer
}

// DownloadSource 是装配层提供的服务端读取源消费者接口（2026-10-05）：
// `files` 域用它在不 import pkg/volume/registry / pkg/sync 的前提下读取外部卷
// （secretdata 加密卷解密转发 / 私密明文外部卷整流）。本地卷恒 nil（走 Tenant.Root()）。
type DownloadSource interface {
	// Stat 返回文件元信息（size/modtime；Dir 判定供「不能下载目录」）。
	Stat(ctx context.Context) (fs.FileInfo, error)
	// Open 打开服务端读取流（SeekReadCloser——http.ServeContent 消费；调用方 Close）。
	Open(ctx context.Context) (SeekReadCloser, error)
}

// ChecksumSource 是可选的「服务端读取源就地提供**明文**整文件 SHA-256」能力（StatPath 用）。
//
// 为什么需要：加密卷（secretdata）的实体在卷内是加密容器，`Stat` 只能给出大小/时间；而
// 客户端 `mv`/校验需要**明文**整文件哈希。可信外部卷（secretdata 的 `meta.Provider`、
// trusted.Wrap 的 sidecar）能就地给出该值，故经本可选接口上抛；不实现该接口的读取源
// 保持旧行为（checksum 空，不误报、不伪造）。
type ChecksumSource interface {
	// Checksum 返回明文整文件 SHA-256；不可用（无 meta 能力/读取失败/无记录值）→ ok=false。
	Checksum(ctx context.Context) (string, bool)
}

// ChunkSource 是可选的「分块下载专用读取源」能力：底层已具备逐块完整性校验（secretdata
// 的 GCM/窗口摘要、trusted 的 sidecar 流式校验）时，分块读取无需再包整文件
// VerifyReadSeeker（后者要读整块 FileMeta，真机 ~600ms/请求）。
//
// 未实现 ⇒ 调用方回落 DownloadSource.Open（保持旧行为）。
type ChunkSource interface {
	OpenChunk(ctx context.Context) (SeekReadCloser, error)
}

// FileLocation 是 `LocateOwnerFile` 的定位结果：目标文件所在卷名（空 = 默认卷）与该卷租户。
type FileLocation struct {
	VolumeName string
	Tenant     *storage.Tenant
}

// UploadSink 是装配层提供的「外部卷写入源」消费者接口（2026-10-05 用户裁定：
// 普通上传进外部卷 + 统一 user/ 前缀）。`files` 域用它在不 import pkg/sync 的前提
// 下把文件写入外部卷（baidupcs / secretdata 等无 *storage.Tenant 的后端）。
// 本地卷恒 nil（走 route.Tenant.Root()）。
//
// 语义（外部卷是远程后端）：无原子写（临时文件+rename）、无硬链接去重、无版本
// 管理——这些是本地 inode 语义，外部卷天然不适用，域侧对 Sink 非 nil 跳过。
type UploadSink interface {
	// MakeDir 创建目录（含中间目录语义；已存在幂等）。
	MakeDir(ctx context.Context, path string) error
	// WriteFile 写入文件（整流；size 为预期大小，mtime 为 mod time）。
	WriteFile(ctx context.Context, path string, r io.Reader, size, mtime int64) error
	// Stat 返回路径大小；不存在 → (0, false, nil)（覆盖写差分用）。
	Stat(ctx context.Context, path string) (size int64, exists bool, err error)
	// Remove 删除路径（checksum 校验失败清理用）。
	Remove(ctx context.Context, path string) error
}

// UploadSinkFS 是 `UploadSink` 的**可选能力**：暴露底层 `sync.FS`，使侧车 meta 能经
// `pkg/volume/metastore` 做**原子替换**（写 `<base>.<nano>.tmp` → Rename 覆盖）。
//
// 为什么必须可选：`UploadSink` 的四个方法（MakeDir/WriteFile/Stat/Remove）不足以原子写；
// 而外部卷后端（baidupcs/s3）本身都有 `Rename`，只是这个窄接口没暴露。不暴露 FS 的替身
// （测试 mock、确实无原子能力的后端）⇒ 调用方**跳过 meta 写入**并 Warn，
// **绝不退化为"直接覆盖目标路径"**（中断会留下半成品，破坏原始 meta）。
type UploadSinkFS interface { // NOSONAR: S8196 — 能力接口（非 -er 角色命名），设计保留
	MetaFS() syncpkg.FS
}

// UploadSinkVerifier 是 `UploadSink` 的**可选能力**：自报「写后校验应使用的卷内键」。
//
// 为什么必须：写入面把**域侧 rel**（`user/a/b.bin`）经 `ownerKey` 映射为**卷内键**
// （`<owner>/user/a/b.bin`）后才写；写后校验若直接用域侧 rel 去卷 FS 上 Stat/VerifyMany，
// 必然「不可见」⇒ 被误判 mismatch ⇒ **删掉正确文件 + 上传 500**（2026-12-03 真机实测）。
// 单测替身不校验键时发现不了，故做成显式能力并由生产 sink 实现。
type UploadSinkVerifier interface { // NOSONAR: S8196 — 能力接口（非 -er 角色命名），设计保留
	VerifyKey(rel string) (key string, ok bool)
}

// AssertUploadSinkVerifier 查询写入面是否自报校验键（不支持 ⇒ nil，调用方跳过校验）。
func AssertUploadSinkVerifier(s UploadSink) UploadSinkVerifier {
	if s == nil {
		return nil
	}
	v, ok := s.(UploadSinkVerifier)
	if !ok {
		return nil
	}
	return v
}

// ExternalFSProvider 是 `VolumeSet` 的**可选能力**：取外部卷的 `sync.FS`（只读或可写）。
//
// 用途（2026-12）：打标/读 meta 时需要访问文件**所在卷**的存储——本地卷经
// `rootfs.New(Tenant.Root())`，外部卷只能经卷后端 FS。`VolumeSet` 主接口不扩（会破坏
// 全部测试替身），故做成可选能力 + `Assert*`。
type ExternalFSProvider interface { // NOSONAR: S8196 — 能力接口（非 -er 角色命名），设计保留
	ExternalFS(volName string) syncpkg.FS
}

// AssertExternalFS 查询卷集合是否支持取外部卷 FS。
func AssertExternalFS(vs VolumeSet) (ExternalFSProvider, bool) {
	if vs == nil {
		return nil, false
	}
	p, ok := vs.(ExternalFSProvider)
	return p, ok
}

// AssertUploadSinkFS 查询 sink 是否支持原子 meta 写。
func AssertUploadSinkFS(s UploadSink) (UploadSinkFS, bool) {
	if s == nil {
		return nil, false
	}
	v, ok := s.(UploadSinkFS)
	return v, ok
}

// UploadRoute 是 `RouteUpload` 的结果：目标卷租户 + owner 全局 Scope 预留 + 卷容量池预留
// （双账本，AD-7；未装配卷集合/配额时对应字段为 nil）。
type UploadRoute struct {
	VolumeName string
	Tenant     *storage.Tenant
	// Sink 是外部卷写入源（2026-10-05）：非 nil = 目标卷是外部后端（baidupcs/
	// secretdata），WriteFile 经它写（无原子/去重/版本）；nil = 本地卷走 Tenant.Root()。
	Sink UploadSink
	// Scope 是预留所依据的 owner 全局/user 桶 Scope（与 ScopeRes 同源；覆盖写用它的
	// Adjust 做差分结算）。必须由 RouteUpload 一并交回：装配层按同一 (owner, rel) 解析出的
	// 就是本预留使用的那个 Scope，领域侧重解析（QuotaScopeFor）在配置热更新下不保证同对象。
	Scope *quota.Scope
	// ScopeRes 是 owner 全局/user 桶 Scope 预留（双账本之一）。
	ScopeRes *quota.Reservation
	// Pool/PoolRes 是卷容量池预留（双账本之二，未装配卷集合时为 nil）。
	Pool    *quota.Pool
	PoolRes *quota.Reservation
	// PhysSize 是「逻辑字节 → 物理字节」换算（nil = 恒等）。**加密卷**（at-rest，`extra.encrypt`）
	// 装配为 `storage.EncryptedPhysicalSize`：容量账本按**物理占用**记账（2026-10-14 容量口径收口）。
	// 为什么必须按物理：加密块每 64KiB 多 32B（4B 长度前缀 + nonce + GCM tag）+ 22B 文件头，
	// 此前按逻辑长度记账 ⇒ 账本低估（卷池靠周期对账收敛，**owner 配额侧永不收敛** ⇒ 短时可超限）。
	PhysSize func(int64) int64
	// Release 双回滚（预留全额归还），供路由后失败路径调用。
	Release func()
}

// Commit 结算双账本预留：覆盖写（prev > 0）按 (prev, written) 差分收敛后释放预留，
// 新文件（prev == 0）把预留 Commit 成 written。
//
// 本方法是该结算规则的**单一事实源**：装配层 routeUpload 的 *volumeRoute 已不再持有
// commit 方法（唯一调用方随写面迁入本包），故两侧的账单收敛结果结构性不可分叉。
// Scope 字段即为此处覆盖写差分所需（见其字段注释）。
// physicalSize 把逻辑字节折算为本次路由的记账口径（nil = 恒等；<=0 原样返回）。
func (r *UploadRoute) physicalSize(size int64) int64 {
	if r.PhysSize == nil || size <= 0 {
		return size
	}
	return r.PhysSize(size)
}

// PhysicalSize 导出同一口径：**预留与结算必须同口径**（路由实现方在 TryReserve 前用它折算）。
func (r *UploadRoute) PhysicalSize(size int64) int64 { return r.physicalSize(size) }

// settleSize 返回本次写入应结算的**物理**字节（写内核唯一入口）。
//
// 优先级：① 卷自报**实测足迹**（`VolumePhysFootprinter.PhysFootprint`——secretdata 的 parity +
// **meta pad** 无法由逻辑长度推出，必须实测）；② 回落 `PhysicalSize`（加密卷公式折算）；③ 恒等。
//
// **释放侧必须同口径**（同一 helper / 同一能力），否则：少释放 = 幽灵占用/假 507；
// 多释放 = 配额虚低/超真实配额。
func (s *Service) settleSize(route UploadRoute, owner, remotePath string, written int64) int64 {
	// 不要求 VolumeName 非空：能力由装配层判定（未知卷/无能力 ⇒ ok=false 回落），单卷旧装配下
	// 卷名为空但能力仍可能装配（能力实现自行裁决）。
	if s.rt.phys != nil {
		if n, ok := s.rt.phys.PhysFootprint(route.VolumeName, owner, remotePath); ok && n > 0 {
			return n
		}
	}
	return route.physicalSize(written)
}

// physChargeFor 返回 volName 卷上对象的**记账字节**（卷自报实测足迹优先；无能力 ⇒ ok=false）。
// 释放侧与写入侧必须同源（`settleSize`）——否则少释放 = 幽灵占用/假 507、多释放 = 超真实配额。
func (s *Service) physChargeFor(volName, owner, remotePath string) (int64, bool) {
	if s.rt.phys == nil || remotePath == "" {
		return 0, false
	}
	n, ok := s.rt.phys.PhysFootprint(volName, owner, remotePath)
	if !ok || n <= 0 {
		return 0, false
	}
	return n, true
}

// prevCharge 返回覆盖写场景的**旧值**——必须与**结算同源**。
//
// 为什么（对账矩阵实测的幽灵占用）：结算走 `settleSize`（**卷自报足迹优先**），而旧值原先用
// **测量尺寸**——对 secretdata 这类卷，测量到的是**逻辑**长度、结算是**物理**足迹（meta pad
// + parity）⇒ `Commit/Adjust(prev, new)` 每次覆盖写都泄漏 `(足迹 − 逻辑)` 字节的幽灵占用
// （实测 3MB 足迹卷覆盖写后配额多记 ≈3MB，且随覆盖次数累积 ⇒ 假 507）。
// 故旧值优先取**同一来源**的卷自报足迹；能力缺失时回落测量值（明文/加密本地两口径本就一致）。
func (s *Service) prevCharge(route UploadRoute, owner, remotePath string, measured int64) int64 {
	if n, ok := s.physChargeFor(route.VolumeName, owner, remotePath); ok {
		return n
	}
	return measured
}

// Commit 结算双账本（prev → written 差分）。
//
// **口径契约（易错）**：两个参数都必须是**物理**字节——`prev` 来自 `root.Stat`（加密卷上已是密文
// 长度），`written` 必须由调用方经 `Service.settleSize`（卷自报实测足迹优先，否则 `PhysicalSize`
// 折算）得到。**本方法不再折算**：折算只允许发生在 `settleSize` 一处，否则「谁折算了」不可知 ⇒
// 双重折算（过度释放/幽灵占用）或漏折算（配额虚低）都是静默错。
func (r *UploadRoute) Commit(prev, written int64) {
	if r.ScopeRes != nil {
		if prev > 0 {
			r.Scope.Adjust(prev, written)
			r.ScopeRes.Release()
		} else {
			r.ScopeRes.Commit(written)
		}
	}
	if r.PoolRes != nil {
		if prev > 0 {
			r.Pool.Adjust(prev, written)
			r.PoolRes.Release()
		} else {
			r.PoolRes.Commit(written)
		}
	}
}

// HTTPError 是「带 HTTP 状态码的失败原因」（用户可见文案 + 状态码），由装配层把 pkg/server
// 的对应错误类型映射而来：卷路由拒绝（403/409/507）与下载路径解析失败（400/404）。
// 本域按它原样回包；非本类型按各调用点的兜底状态码处理（卷路由 500 / 下载 400）。
type HTTPError struct {
	Status  int
	Message string
	// Reason 是**可选**的机器可读原因码（见 reason* 常量）：让上层按**稳定标识**分派，
	// 而不是比对中文文案——批量族要把它映射回自己的历史文案，未来的远程写面要把它映射
	// 回隧道响应。留空表示「无更细分类，按 Message 处理」。
	Reason string
	// RetryAfter 是**可选**的建议重试间隔（秒）：仅「暂时不可用」类（如卷索引重建中，503）
	// 设置，服务端据此写 `Retry-After` 头——客户端/网关可据此退避，而不是把 503 当故障。
	RetryAfter int
	// Checksum 是**可选**的附加信息：目前只有「上传冲突」用它附带服务端文件的实际
	// SHA-256（历史契约的一部分，方便客户端决策下一步）。其余失败一律留空。
	Checksum string
}

// HTTPError.Reason 的原因码（**稳定标识：勿改字面量**——批量族与（将来的）远程写面按它分派）。
//
// 只列「上层确实需要区分」的原因：其余失败按 Message 处理即可，不额外造码。
const (
	// reasonPathInvalid 是路径非法（pathguard / UserRel / 租户不可用）的失败。
	reasonPathInvalid = "path_invalid"
	// reasonChecksumMissing 是客户端未提供 X-File-Checksum 的失败。
	reasonChecksumMissing = "checksum_missing"
	reasonConflict        = "conflict"
	// reasonMkdirFailed 是重命名时创建目标父目录失败的失败。
	reasonMkdirFailed = "mkdir_failed"
	// reasonRemoveFailed 是删除时 os.Remove 失败的失败。
	reasonRemoveFailed = "remove_failed"
)

func (e *HTTPError) Error() string { return e.Message }

// Service 是文件服务领域实例：持有已解析的能力运行时，承载各能力族的 HTTP 处理器。
//
// 并发安全**来自下层能力**（装配层的 tenantMu 串行化懒建、checksum 台账自带互斥、
// 配额池自带锁），不来自本类型；本类型自身不做共享可变状态（runtime 构造后只读），
// 故同一实例可被并发请求使用。
//
// 能力入口统一经 `s.rt.<accessor>()`（nil 安全）；构造入口是 `New(tenants, opts...)`。
//
// deleteBeforeRemoveHook 是删除族的**测试接缝**（默认 nil，零行为）：在「checksum 校验已通过、
// 删除尚未执行」之间被调用，供 TOCTOU 用例注入并发替换（见 delete_toctou_test.go）。
// 生产路径永不设置；字段挂在实例上（非包级），避免并行测试间串扰。
type Service struct {
	rt runtime
	// deleteBeforeRemoveHook 见上方注释（TOCTOU 测试接缝）。
	deleteBeforeRemoveHook func()
	// linkFunc 是硬链接测试接缝（默认 nil = root.Link 真实行为）：供 FAT/exFAT 无硬链接
	// 回退复制用例注入失败（返回 ENOTSUP 等）；生产路径永不设置（同 deleteBeforeRemoveHook
	// 模式，字段挂实例非包级避免并行串扰）。
	linkFunc func(oldRel, newRel string) error
	// uploadProgress 是**服务端写入阶段进度**注册表（进度可视化二期 T4，2026-11-10）：
	// 把卷层上报的 encrypt/remote 阶段进度按逻辑路径暂存，供 GET /upload/status 读出。
	// **惰性初始化**（见 progressRegistry）⇒ 无需改动任何既有构造函数；**只做可观测**，不参与写入逻辑。
	uploadProgress     *uploadProgressRegistry
	uploadProgressOnce sync.Once
	// index 是按 owner 维度的文件搜索索引（roadmap P0）：首次使用全量构建 + 写路径
	// 增量维护；nil 仅存在于直接零值构造的 Service（测试/旧装配不触达搜索路径时）。
	index *searchIndex
	// vector 是语义搜索向量索引（roadmap 11.9-④）：nil = 未装配（端点 404 零回归）。
	vector *VectorStore
	// vectorTopKDefault 是语义搜索的默认返回条数（配置 `notify.ai_search.topk`；
	// <=0 = 用内置默认 10）。经 SetVectorTopKDefault 在装配期注入。
	vectorTopKDefault int
	// readFail / readFailMu：读取失败日志的去抖状态（见 log_read_failure_throttle.go）。
	// 惰性初始化 ⇒ 不改变任何构造函数。
	readFail   *readFailureThrottle
	readFailMu sync.Mutex
	// checksumRebuild 记录「已尝试过从 meta 重建台账」的 owner（每 owner 仅一次，防列表路径
	// 反复全量遍历）。值为 struct{}。
	checksumRebuild sync.Map
	// metaInfoMu / metaInfoCache 是外部卷 meta 读取的 5s 报告缓存（惰性初始化；
	// 写入成功即失效，见 meta_info_cache.go）。
	metaInfoMu    sync.Mutex
	metaInfoCache map[string]metaInfoCacheEntry
	// tagCacheMu / tagCache 是标签读取的 5s 报告缓存（写/删/改名显式失效，见 tag_read_cache.go）。
	tagCacheMu sync.Mutex
	tagCache   map[string]tagReadCacheEntry
	// metaInfoMiss 是外部卷 meta 404 的 2s 负缓存（避免反复扫全部卷）。
	metaInfoMiss map[string]metaMissEntry
}

// SetVectorTopKDefault 注入语义搜索的默认返回条数（配置 `notify.ai_search.topk`）。
//
// <=0 = 保持内置默认（10）。**必须有调用点**，否则该配置项只是「看起来生效」
// （2026-12 实测：此前全仓无读取 ⇒ 改了配置恒走 10）。
func (s *Service) SetVectorTopKDefault(k int) {
	if s == nil || k <= 0 {
		return
	}
	s.vectorTopKDefault = k
}

// VectorTopKDefault 返回当前注入的默认返回条数（0 = 未注入，端点回落到内置 10）。
func (s *Service) VectorTopKDefault() int {
	if s == nil {
		return 0
	}
	return s.vectorTopKDefault
}

// SaveIndexSnapshots 保存全部已构建 owner 的索引快照（幂等；供装配层周期调用，
// 重启后载入免全量 WalkDir）。返回保存数。
func (s *Service) SaveIndexSnapshots() int {
	if s.index == nil {
		return 0
	}
	n := s.index.saveAll()
	// 集群态（roadmap 11.11 方案 A-④）：周期快照后统一 Publish dirty owner 到 StateStore。
	// 未装配 sync → publishDirty no-op（零回归）。
	s.index.publishDirty(context.Background())
	return n
}

// IndexMove 跨卷移动成功后**迁移 checksum 台账**（旁路面 /api/volumes/move、rebalance 物理
// 搬移后调用）。V4 阶段二：搜索索引不再在此维护——物理搬移经 `storage.Root`（目标卷写 /
// 源卷删）必然发出结构/内容写事件，索引由 `ApplyRootMutation` 自动跟进（源条目移除 + 目标
// 条目与卷归属更新）。此处只做事件观察不到的事：**台账键 → 值**的迁移。
//
// rel 为租户根相对路径（user/<name>）；size/toVol/toRoot 参数保留以兼容既有调用方（索引不再
// 使用）；checksum 为源卷台账读出的整文件 SHA-256（空 = 源无台账，回落读源 rel 旧值）。
func (s *Service) IndexMove(owner, rel string, size int64, checksum, toVol string, toRoot *storage.Root) {
	_, _, _ = size, toVol, toRoot // 索引改由 Root 事件维护；参数保留兼容（见 doc）
	if checksum == "" {
		if cs := s.rt.checksumStore(owner); cs != nil {
			if v, ok := cs.Get(rel); ok {
				checksum = v
			}
		}
	}
	if checksum != "" {
		if cs := s.rt.checksumStore(owner); cs != nil {
			// 目标卷维度键（§15.1.1）：跨卷 move 只迁 checksum，归属必须写到**目标卷**，
			// 否则同名文件在源卷条目上会互相张冠李戴。
			checksumSet(cs, toVol, rel, checksum)
		}
	}
}

// RecordBypassWrite 是**旁路写路径**（cloud 下载转存 / 归档转存 / 直接落 user 桶）的派生状态
// 统一登记入口（R16 缺陷族修复）：写 checksum 台账 + 搜索索引 upsert——否则这些产物的
// list 条目缺失 / checksum 空（普通上传经写内核自动登记；旁路写不经写内核）。
//
// rel 为租户根相对路径（含 user/ 前缀，如 user/transfer/x.bin）；size 为产物字节；
// checksum 为整文件 SHA-256（空 = 未知，跳过 store 写入——list 的 checksum 保持空可预期）；
// volume 为产物所在卷名（索引条目归属）；root 为产物所在卷租户根（取 mtime）。
//
// 幂等：同 rel 重复调用覆盖（与写内核 upsert 同语义）。
func (s *Service) RecordBypassWrite(owner, rel string, size int64, checksum, volume string, root *storage.Root) {
	if cs := s.rt.checksumStore(owner); cs != nil && checksum != "" {
		checksumSet(cs, volume, rel, checksum) // 卷维度（§15.1.1）
	}
	if s.index == nil {
		return
	}
	var modTime int64
	if root != nil {
		if fi, err := root.Stat(rel); err == nil {
			modTime = fi.ModTime().UnixNano()
		}
	}
	usr := strings.TrimPrefix(rel, "user/")
	s.index.upsert(owner, usr, size, modTime, volume, root, rel)
}

// RecordBypassChecksum 只登记旁路写的 **checksum 台账**（不碰搜索索引）。
//
// 用途（V4 收敛）：本地卷的搜索索引已由 `storage.Root` 事件自动维护（结构 + 内容写），
// 旁路写只需补 checksum；再调 `RecordBypassWrite` 会重复 upsert（幂等但白做一次整表 COW 克隆），
// 且对「被写入卷里并不存在的路径」会**造幽灵条目**（root=nil ⇒ 没有 Stat 兜底）。
// 外部卷仍走 `RecordBypassWrite`（无本地 Root 事件）。
func (s *Service) RecordBypassChecksum(owner, rel, checksum, vol string) {
	if checksum == "" {
		return
	}
	if cs := s.rt.checksumStore(owner); cs != nil {
		checksumSet(cs, vol, rel, checksum)
	}
}

// AttachIndexSync 挂载集群索引同步钩子（装配层调用；nil = 不装配零回归）。
func (s *Service) AttachIndexSync(sync IndexSync) {
	if s.index != nil {
		s.index.AttachIndexSync(sync)
	}
}

// AttachIndexPersist 挂载索引快照的 StateStore 后端（装配层调用；nil = 不装配，
// 本地 JSON 落盘零回归。statestore.md §5.1 P1 适配）。
func (s *Service) AttachIndexPersist(p *stateBackedIndexStore) {
	if s.index != nil {
		s.index.persist = p
	}
}

// ReloadIndex 校验 rev 后载入集群信封（副本侧；装配层 Watch 循环调用）。
// 返回 false = 未载入（旧 rev / 损坏 → 调用方 InvalidateIndex 全量重建）。
func (s *Service) ReloadIndex(owner string, env *indexEnvelope) bool {
	if s.index == nil {
		return false
	}
	return s.index.ReloadIndex(owner, env)
}

// MarkIndexDirty 写路径增量后置脏（装配层旁路写后调用）。
func (s *Service) MarkIndexDirty(owner string) {
	if s.index != nil {
		s.index.markDirty(owner)
	}
}

// anonymousOwner 是未认证请求的默认租户名（结构与其他租户完全同构）。
// 单源在 pkg/storage（租户名是存储布局契约：<root>/<owner>/…），装配层与领域包同值。
const anonymousOwner = storage.AnonymousOwner

// normalizeOwner 把空 owner 归一为 anonymous 租户名（未认证请求的默认租户）。
// 判定单源在 pkg/storage.NormalizeOwner（委托守卫见
// pkg/server/helper_impl_drift_test.go 的 TestNormalizeOwner_DelegatesToStorage）；
// 本函数保留仅为包内调用点稳定。
func normalizeOwner(owner string) string {
	return storage.NormalizeOwner(owner)
}

// UploadResponse 是文件服务的通用 JSON 响应外壳。
//
// JSON 形状与 pkg/server.UploadResponse 逐字一致（字段名/顺序/omitempty 相同）：迁移期
// 文件面响应体不得变化，pkg/server 侧的其余端点仍用自己的同名类型。**两份定义会被
// `pkg/server/response_drift_test.go` 逐字节守卫**（反射比对 tag + 三样本 Marshal 比对），
// 任一侧改动都会立即变红。
type UploadResponse struct {
	Success  bool   `json:"success"`
	Message  string `json:"message"`
	Checksum string `json:"file_checksum,omitempty"`
	// Outcome 是**机器可判定**的成功语义：created / replaced / unchanged。
	// 历史缺口：这三种语义此前只能靠中文 Message 区分，而 replaced 与 created 文案完全相同
	// ⇒ 客户端/UI 无法判断「是否覆盖了旧版本」「是否真的传了字节」。
	Outcome string `json:"outcome,omitempty"`
}

// BatchOperationResult 批量操作单条结果（批量删除与批量重命名共用同一响应形状）。
type BatchOperationResult struct {
	Filename string `json:"filename"`
	Success  bool   `json:"success"`
	Message  string `json:"message"`
	// Outcome 是机器可判定的单条结果（**成功时**才有意义）：
	//   - 批量删除：`deleted` / `absent`（文件本来就不存在，幂等成功）
	//   - 批量重命名：`renamed` / `unchanged`（源=目标短路）
	// 空 = 未标注（失败项或历史服务端）⇒ 调用方按 Success/失败文案处理。
	Outcome string `json:"outcome,omitempty"`
}

// BatchResponse 批量操作的响应体（批量删除与批量重命名共用）。
type BatchResponse struct {
	Results []BatchOperationResult `json:"results"`
}

// 审计结果取值：与 pkg/server 的 AuditResult* 同值——审计行的 result 字段是**跨层 JSON
// 契约**（`/api/audit` 直接序列化给 Web UI）。领域侧写面族的审计统一经 Auditor 能力
// 交装配层落盘（actor/mesh/TS 由装配层补齐）。
const (
	auditResultSuccess = "success"
	auditResultDenied  = "denied"
	auditResultError   = "error"
)

// sendJSON 写出 JSON 响应：委托 internal/httpjson（全仓唯一实现）。
//
// 告警日志仍用本服务实例的日志器（SendOpt），保持日志路由不变；此前本包持有一份
// 与 pkg/server.sendJSONResponse 等价的副本，现已收敛。
func (s *Service) sendJSON(w http.ResponseWriter, response any, statusCode int) {
	httpjson.SendOpt(w, statusCode, response, httpjson.Opt{Logger: s.rt.logger()})
}

// 本文件末尾是**跨族共享纯函数**在本包内的等价实现（checksumReader / fileChecksumRoot /
// atomicRenameRoot / drainAndVerifyBody / defaultVolumeAllows / locateForRead）与
// 本包**独有**的 verifyFileWithChecksumRoot（其 pkg/server 副本已随写面删除，见各函数注释）。
// 前六个在 pkg/server 侧各自另有消费者（读面/写面/版本族），既不能随本族迁走、本包也无法
// import pkg/server（规则③），按接缝判据（纯计算/纯策略不进接缝）只能下沉为本地实现。
// 逐条注明对应实现与等价依据。

// checksumReader 计算 src 的 SHA-256 十六进制摘要（小写）。会完全消耗 src，调用方负责
// 关闭实现 io.Closer 的入参。
//
// **委托单一事实源**：SHA-256 的算法实现（sha256 + hex + 256 KiB CopyBuffer）下沉到本包
// 依赖的 G0 基础包 `checksum.Reader`，本函数只保留域内名称。抽取期此处与 `pkg/server.Checksum`
// 各持一份逐字相同的实现（本包无法反向 import pkg/server，不能收敛），故改由两侧共同依赖的
// 下层包收口。等价性由 `pkg/server/helper_impl_drift_test.go` 的源码级断言守卫。
func checksumReader(src io.Reader) (string, error) {
	return checksum.Reader(src)
}

// fileChecksumRoot 计算 storage.Root 内相对路径文件的 SHA-256 十六进制摘要。
// 全程 root 内打开，防符号链接逃逸。对应 pkg/server.FileChecksumRoot（语义等价：
// 同经 root.Open 打开后哈希整文件）。
func fileChecksumRoot(root *storage.Root, rel string) (string, error) {
	// 用户可见语义（加密卷算明文摘要）由 checksum.File 单一实现承担。
	return checksum.File(root, rel)
}

// verifyFileWithChecksumRoot 验证 storage.Root 内相对路径文件的 SHA-256 checksum。
// 写面迁入后本包是本函数的**唯一定义**（pkg/server 侧的同名实现已随写面删除——其消费者
// 全部在 upload/rename/delete）。分支顺序与 pkg/server.verifyChecksum 逐字一致：
// **先 root.Open**（打开失败即不匹配，即使 expected 为空），打开成功后才做 `expected == ""`
// 空值短路。顺序刻意对齐——两处实现的行为必须可逐句对照。
func verifyFileWithChecksumRoot(root *storage.Root, rel, expectedChecksum string) bool {
	f, err := root.OpenDecrypted(rel)
	if err != nil {
		return false
	}
	defer f.Close()
	if expectedChecksum == "" {
		return true
	}
	actual, err := checksumReader(f)
	if err != nil {
		return false
	}
	return checksum.Equal(actual, expectedChecksum)
}

// atomicRenameRoot 在 storage.Root 内原子重命名 srcRel → dstRel。
// 对应 pkg/server.atomicRenameRoot（语义等价）：快速路径直接 Rename，失败（Windows 并发
// 场景）先删除目标再重命名，并使用短退避重试以应对 Windows 句柄释放延迟。
//
// 该函数在 pkg/server 侧另有 3 个消费者（单次上传 / rename / 跨卷 move），故两侧各留一份；
// **两份实现的 Windows 退避语义必须保持一致**——由 `pkg/server/helper_impl_drift_test.go`
// 的源码级等价断言守卫（重试次数 / 退避基数 / 调用次序；行为测试走不到慢速路径）。
// atomicRenameRoot 在 root 内原子重命名 srcRel → dstRel。
//
// 实现单源在 L1 存储域 `storage.Root.AtomicRename`（重试/退避是存储原语，不是领域规则）；
// 本包装保留只为调用点稳定与命名贴合领域语境。委托关系由
// `pkg/server/helper_impl_drift_test.go` 的 TestAtomicRenameRoot_DelegatesToStorage 守卫
// （任一侧重新内联重试循环即红）。
func atomicRenameRoot(root *storage.Root, srcRel, dstRel string) error {
	return root.AtomicRename(srcRel, dstRel)
}

// drainAndVerifyBody 强制消费请求体剩余部分，触发 SproxySig bodyValidator 的 EOF 哈希比对。
// json.Decoder / ParseMultipartForm 读到自身需要的数据后即返回、不读到 EOF，导致 bodyValidator
// 的哈希比对永不触发；此处兜底读完整个 body——body 被篡改（哈希不匹配）时返回错误，
// 调用方应在响应前拒绝（400）。
//
// 对应 pkg/server.drainAndVerifyBody（该函数在 pkg/server 侧另有 **19 个消费者**——口径：
// `grep -rn 'drainAndVerifyBody(' pkg/server/*.go` 去掉测试文件、注释行与函数声明行；
// 写面迁入前为 **22** 个，迁走的 **3** 个已改为调用本包实现）：
// 实现完全相同（io.Copy 到 io.Discard，返回其错误）。
func drainAndVerifyBody(r *http.Request) error {
	_, err := io.Copy(io.Discard, r.Body)
	return err
}

// defaultVolumeAllows 判断 owner 是否被默认卷 ACL 放行（读/删/改名「未命中回落默认租户」前
// 的护栏——默认卷不在 owner 视图时不得回落默认租户 Open，防经回落读到默认卷自身遗留文件）。
// VolSet 未装配（旧装配路径，无卷 ACL）→ 恒 true（唯一根即默认，零回归）。
//
// 本函数自 pkg/server/volumes.go **原样下沉**（函数体逐字未改，仅接缝项 h.volSet →
// s.rt.volSet()）：它只用**已注入**的卷集合做纯计算，不含 Handlers 私有状态——属**纯策略**，
// 按接缝判据（纯策略不进接缝）下沉为领域内方法。pkg/server 侧同名实现另有 3 个消费者
// （download/archive/version），等价性由 `pkg/server/helper_impl_drift_test.go` 的源码级断言守卫。
func (s *Service) defaultVolumeAllows(owner string) bool {
	// 未装配 ⇒ 恒 true。**先判 nil 再传**：nil 具体值传进接口参数会变成 typed-nil
	// （非 nil 接口）⇒ 下游在 nil 接收者上 panic（AGENTS.md typed-nil 陷阱）。
	vs := s.rt.volSet()
	if vs == nil {
		return true
	}
	// 判据唯一实现在 pkg/volume（与 pkg/server 同一函数，2026-12-05 收敛）。
	return volume.DefaultVolumeAllows(vs, normalizeOwner(owner))
}

// locateForRead 是读/删/改名路径的卷定位统一入口（带可选显式 volume 过滤）：
//   - explicitVol 非空 → 只在指定卷定位；未知卷名或 owner 不在该卷视图（ACL）→ 未命中
//     （fail-closed，调用方按 404，不泄卷存在性）；
//   - explicitVol 空 → 全视图定位（VolumeRouter.Locate）。
//
// 本函数自 pkg/server/volumes.go **原样下沉**（语义逐字未改，仅接缝项改为 s.rt.*，返回
// 类型由 *fileLocation 改为本包的值类型 FileLocation——旧装配路径的 `return nil, false`
// 对应新类型的零值）：它只用**已注入**的卷集合、本包的 volumeFileExists 纯函数与接缝的
// LocateOwnerFile/VolumeTenant 组合出结果，不含 Handlers 私有状态——属**纯策略**。
// pkg/server 侧同名实现另有 1 个消费者（下载路径解析），等价性由
// `pkg/server/helper_impl_drift_test.go` 的源码级断言守卫。
func (s *Service) locateForRead(owner, rel, explicitVol string) (FileLocation, bool) {
	owner = normalizeOwner(owner)
	if explicitVol != "" {
		if s.rt.volSet() == nil {
			return FileLocation{}, false
		}
		v, ok := s.rt.volSet().ByName(explicitVol)
		if !ok || !v.Authorize(owner) {
			return FileLocation{}, false
		}
		exists, err := volumeFileExists(s.rt.volSet(), v.Name, owner, rel)
		if err != nil || !exists {
			return FileLocation{}, false
		}
		tnt := s.rt.volumeTenant(v.Name, owner)
		if tnt == nil {
			return FileLocation{}, false
		}
		return FileLocation{VolumeName: v.Name, Tenant: tnt}, true
	}
	return s.rt.locateOwnerFile(owner, rel)
}
