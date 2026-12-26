// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package secretdata 是 secret_data 加密封装卷（设计 docs/archive/2026-10-01-secret-volume.md
// §6.2）：wrapper 卷，写入手动分块加密上传底层卷随机容器目录、读取经 meta 解密还原。
// 实现 sync.FS，对上层透明（OpenRead/WriteFile/Stat/Delete/MakeDir 转发）。
//
// 卷内布局（无顶层 data/meta 结构词，全随机容器）：
//
//	<secretdata根>/<randDir 5-30>/           # 一个逻辑目录 = 一个随机命名容器目录
//	      目录meta（q 标记，含逻辑 path，加密）
//	      文件meta（z 标记，含文件根信息，加密）
//	      加密分块（无标记）
//
// 寻址 `secretdata://<卷名>/<path>`；旧卷加载 = 扫描容器目录 meta → path、文件 meta →
// name 重建完整路径索引 + 按需还原（修复 F-1：逻辑路径与索引键在写路径与重启恢复一致）。
package secretdata

import (
	"context" //nolint:gosec // 密文块 md5（baidupcs ETag 复核/秒传基准），非安全用途
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math/rand"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal/policy"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/units/sizex"
	volumepkg "github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// Options 是 SecretdataFS 的构造参数（装配层从 v.Extra 解析填充）。
type Options struct {
	// Secret 是密钥字节（来自 secrets:// 卷，装配层解析后注入；必填）。
	Secret []byte
	// Algorithm 加密算法（默认 shardseal/aes-256-gcm）。
	Algorithm string
	// Block 分块策略（默认 random 1MB-200MB）。
	Block shardseal.BlockPolicy
	// TempDir 本地临时空间（默认 os.MkdirTemp 随机目录，0700 不可预测）。
	TempDir string
	// MetaPadBytes 文件/目录 meta 加密落盘的 pad 目标基准（默认 = Block.Min）。
	// pad 目标 = MetaPadBytes + rand(MetaPadBytes)，受统一格式 R 地板（8B 长度头 196B）约束：
	// 取 max(196, 目标) 使 meta blob 与底层分块大小分布重叠，难以凭文件大小区分。
	// 装配层从 extra.meta_pad_bytes 传入（任务 6）。字节大小配置统一 sizex.ByteSize
	// （2026-10-03 用户裁决：禁止 config 裸 int64 字节字段；内部 int64 计算处显式转换）。
	MetaPadBytes sizex.ByteSize

	// PreserveMTime 是否透传原始 mtime 到底层 blob（默认 false = blob mtime 打散）。
	// 默认：底层 blob/容器 meta 文件系统 mtime = 原始 mtime + 随机偏移（0-48h，防同文件
	// 分片时间聚类特征）；PreserveMTime=true 才透传原始 mtime。逻辑层 Stat/ListDir 恒用
	// meta 内原始 mtime 排序，不受打散影响。装配层从 extra.preserve_mtime 传入。
	PreserveMTime bool

	// Dedup 是否启用整文件内容去重（**实验性，默认 false=预留能力，不实现整文件池常驻**）。
	// 方案 A 裁决：Dedup 从「可启用功能」**降级为预留**——装配层不接线（secret_register.go
	// 不解析 extra.dedup 键，生产不可达）；实现路径（writeFileDedup/卷级池/引用计数）保留
	// 为**实验代码**（features.go，未生产验证，未来由独立内容寻址子系统承接），测试框住
	// 实验代码正确性但注释明确实验性。true 时同卷内相同内容的整文件复用同一加密分块
	// （卷级内容池），meta 引用计数管理，归零物理删。跨 secret 卷共享由底层 blob 自包含
	// 保证（不必跨实例）。
	//
	// **已知边界（M-6，2026-10-05 升级）**：去重内容池键 = 整文件完整 SHA-256（**256-bit**，
	// 不再 48/64bit 截断——完整熵消除内容寻址碰撞歧义；键即 Chunks[0].OrigSHA256，重启可重建）。
	Dedup bool

	// GCInterval 周期孤儿/墓碑 GC 间隔（0=默认禁用，GC 为**可选维护工具**：仅在远程卷 /
	// 多进程场景作为孤儿兜底，不再作为默认正确性依赖；调用方显式 fs.GC() 触发或
	// >0 时 NewFS 启动后台 goroutine 周期清理）。
	GCInterval time.Duration
	// SnapshotRebuildDelay 是**写操作后重建索引快照**的 debounce 延迟（0 = 默认 5 分钟）。
	// 仅供测试注入更短值；生产不需要配置（快照 256 KB，重建成本可忽略）。
	SnapshotRebuildDelay time.Duration

	// UploadConcurrency 是**块级上传并发度**（≤0 = DefaultUploadConcurrency）。
	// 背景（2026-11-04 实测）：外部卷 blocklet=256KiB，交错上传原本**逐块串行**，
	// 且每块底层都会单独调用一次（baidupcs 甚至每块 exec 一次 BaiduPCS-Go 进程）⇒
	// 1.4GiB 文件 = ~5600 次串行调用，实测仅 1.41 MiB/s。块级并发可让网络/进程启动
	// 开销重叠（并发 4-8 实测提升 3-6 倍），与「单文件内块顺序无关」的 meta 语义一致。
	// 上限 MaxUploadConcurrency（防下游限流/本地磁盘压力）。
	UploadConcurrency int
	// RepairAccountLinkResolver 由装配层注入：把 `meta.source_url`（分享地址）转成**账号区**直链
	// （pikpak：转存到自有网盘后取直链）。nil = 只用匿名直链（受「匿名分享区」比例限制）。
	RepairAccountLinkResolver ResolveAccountLink
	// AutoRepairChunks 表示「本部署能自动修复缺失分块」（装配层按 `repair_auto_backup_dir`
	// 非空 + 卷支持 parity/来源解析 判定）。为 true 时，域内上报的 `blob_chunk_missing` 事项
	// 会标记 `retryable=true` ⇒ 进入事项引擎的自动修复链路；false 时仍 needs_human（零回归）。
	//
	// 为什么必须在域内判定：读路径/写后断言是最早发现缺块的地方（比周期审计更早），
	// 若它们硬编码 retryable=false，则即便配了自动修复，这些事项也永远不会被自动处理。
	AutoRepairChunks bool

	// OrphanAuditConcurrency 是**孤儿审计**（`OrphanChunks`）的并发度（≤0 = 默认 16）。
	//
	// 审计需要逐容器列举 + 读/解密每个 file meta（生产卷约 1800 次远端往返）；
	// 串行会超过客户端超时（曾有 30 分钟未返回的实测）⇒ 默认有界并发。
	OrphanAuditConcurrency int

	// IssueReporter 上报**无法自主决策或需要重试**的存储问题（可选；nil = 不上报，零回归）。
	//
	// 为什么需要（用户裁定 2026-11-10）：「记录失败事件审计重试能力，后续定期重试处理，最终必须
	// 成功，支持 web ui 人工查看…提供详细失败原因便于人工接入处理；特别是这种启动时发现残留数据
	// 无法自主决策的情况必须能人工感知」。此前问题只写一条 WARN 日志 ⇒ 运维无从感知、无从重试。
	//
	// 用**最小接口**注入（装配层适配到 `pkg/server/issues`）⇒ `pkg/volume` 不反向依赖 `pkg/server`。
	IssueReporter IssueReporter

	// VolumeName 是本卷名（装配层从卷声明注入）。上报存储问题时随带上，
	// 便于人工在多卷部署下**按卷定位**（"哪个卷残留"是第一信息）；同时是
	// `Options.CachePool` 条目身份的一部分（布局 v1 物理名以卷名为首段；空值 + 池非空
	// ⇒ 窗口缓存不装配，fail-open 直连远端）。
	VolumeName string

	// Erasure 是否启用 XOR 奇偶纠错（k-of-k+1，纯 XOR、纯 stdlib）。**实验性**：k-of-k+1
	// XOR parity，**单块**损坏/丢失恢复，未生产验证（§13.3 标注）。写入时对 ≥2 个数据分块
	// 按 max 长度补零对齐后逐字节 XOR 生成奇偶校验段（独立加密分块文件，同 blob 格式），
	// meta.Parity 记录映射；读取时某分块缺失（底层读失败）→ 按 parity ^ 其余分块恢复其
	// 明文再解密。属可选能力，默认关闭不影响既有单卷行为。
	Erasure bool

	// Targets 是多 target 复制的副本卷名列表（装配元数据；写路径把容器复制到全部
	// target——容器自包含、blob 不变；读取主 target 失败 → 回退副本。实际底层副本映射
	// 由 NewFSMultiplicas 注入的底层 FS 承担；此处记录配置名供审计/装配）。
	Targets []string

	// MaxFileBytes 单文件最大字节上限（0=不限制）。写路径**在读取全文前**按调用方传入
	// size 拦截超限文件（ErrMaxFileBytes），防大文件整读内存峰值不可控。
	//
	// 字节大小配置统一 sizex.ByteSize（2026-10-03 用户裁决：禁止 config 裸 int64 字节
	// 字段）；与 size 比较处显式 int64 转换。
	//
	// 背景（2026-10-19 更正）：写路径**已有逐块流式变体**——可 seek 源走
	// `writeFileStream`（`EncryptShardsReaderToChunks` 逐块产出 + 块级交错上传，内存 O(1 块)）；
	// 非 seek 源与 dedup/erasure 仍走内存明文变体（`EncryptShardsBytes`，峰值 1× 文件）。
	// 故超限拦截是「**内存写路径**大文件防护」的兜底，部署侧按卷容量/内存设置。
	// 注：`size<0`（未知长度）时按声明值的预检不可用，内存路径改按本上限 +1 读取并超限拒绝
	// （`readAllBounded`，2026-10-19），流式路径对未知长度直接 fail-closed（ErrUnknownSourceSize）。
	MaxFileBytes sizex.ByteSize

	// BlockletCacheBytes 是 blocklet 级明文 LRU 缓存的**字节预算**（2026-10-22 缺陷
	// 修复，见 blocklet_cache.go）。0 = 默认 64MiB；**负值 = 关闭缓存**（测试/极小内存
	// 场景显式关）。
	//
	// 为何需要：RangeSeeker 外部卷窗口 256KiB « 视频 GOP blocklet（可达 10MB）⇒ 无缓存
	// 时每窗口重拉整段密文（实测 10MB 顺序读发 120 次 Range GET，且窗口超时中断使下载
	// 内容错位）。缓存把「窗口读」与「网络读」解耦（同一 blocklet 只取一次、只解一次）。
	BlockletCacheBytes sizex.ByteSize

	// CachePool 是**共享缓存池**（`pkg/volume/cache`）：窗口密文条目的唯一落盘/淘汰/恢复
	// 实现（2026-11-27 设计 §13，取代此前的 span 磁盘 + stage 磁盘两套私有缓存）。
	// nil = 不缓存（**默认关闭零回归**）。
	//
	// 与旧键 `span_cache_dir`/`span_cache_bytes` 的关系：后者已**删除**（release-please
	// `remove(secretdata)`），装配层把它们映射成池配置（见 cmd/sproxy/secret_register.go）。
	CachePool *cache.Pool

	// IndexSnapshotPath 是装配期索引快照的加密落盘路径（空 = 禁用，默认零回归）。
	// 装配层按 `<storage_root>/meta/secretdata-index/<volume>.idx` 设置：快照命中时
	// 跳过全部文件 meta blob 的下载+解密（外部卷实测 20-30 分钟 → 秒级），仅在容器
	// 集合/抽样校验/密钥指纹/算法档位任一不符时回退全量扫描。
	//
	// 同路径 `.scan` 后缀文件保存**断点续扫检查点**（Partial 标记；仅用于继续未完成的
	// 首次扫描，绝不作为可用索引直接服务）。
	IndexSnapshotPath string
	// ScanCheckpointPath 是独立的断点续扫检查点路径（空 ⇒ 由 IndexSnapshotPath+".scan" 派生）。
	// 用于远端 target 默认场景：只启用续扫检查点而不保存/信任完整索引快照（避免多实例/
	// 带外改写后陈旧快照被长期信任），扫描成功后删除检查点，下次重启重新全量扫描。
	ScanCheckpointPath string

	// ScanJournal 是长扫描进度日志（可选；由装配层从 ctx 注入审计 WAL 作用域实现）。
	// nil = 不记录（仍可通过 `.scan` 检查点断点续扫）。
	ScanJournal volumepkg.ScanJournal
	// scanCheckpointEvery 是断点续扫检查点的容器间隔（0 ⇒ defaultScanCheckpointEvery）。
	// 仅测试/装配注入更小值以便确定性验证。
	scanCheckpointEvery int
	// scanResumeDisabled 显式关闭断点续扫（仅测试用于对比零回归路径）。
	scanResumeDisabled bool

	// NormalizeNames 是容器名规范化动作（""=不动 / "audit"=只审计 / "apply"=执行迁移）。
	// 背景：容器名原为随机 ⇒ 同一逻辑目录可能产生多个容器（重复容器，装配期映射冲突）。
	// 现已改用确定性命名（shardseal.DirNameFor）杜绝新增；本开关处理**历史遗留**：
	//   - "audit"：扫描并打印重复容器组（含争议内容检测），**不修改任何数据**；
	//   - "apply"：逐个把容器移动到确定性名下；**有争议的组自动跳过**（等人工确认）。
	// 默认空（不动，零回归）；幂等（可重复执行/中断续跑）。
	// 另支持 "export"：把重复容器组的**落选容器**递归解码导出到 `NormalizeExportDir`
	// （供人工核对争议内容；每个容器独立子目录 ⇒ 同名文件不覆盖）。
	NormalizeNames string
	// NormalizeExportDir 是 normalize_names="export" 的输出根目录（空 = "./dup-export"）。
	NormalizeExportDir string
	// NormalizeMaxMoves 是**单次装配最多迁移的容器数**（0 = 不限）。
	// 迁移需数百次 rename，易触发外部限流 ⇒ 建议分批（如 100/次），多次重启收敛（幂等）。
	NormalizeMaxMoves int
	// NormalizeMoveInterval 是相邻 rename 的**最小间隔**（0 = 250ms，限速防限流）。
	NormalizeMoveInterval time.Duration
	// NormalizeTimeout 是装配期运维动作（审计/导出/清理/迁移）的**总超时上限**
	// （0 = defaultNormalizeTimeout）。超时即收口为「部分完成 + 可续跑」（迁移幂等），
	// 避免外部限流/超大卷把挂载阻塞到不可控时长（批次 16 P2-1）。
	NormalizeTimeout time.Duration
	// ContainerMoveRetryBase 是容器改名失败**指数退避的基数**（0 ⇒ containerMoveRetryInterval）。
	// 仅为测试缩短等待而暴露（生产不设，走默认）。
	ContainerMoveRetryBase time.Duration
	// listRetryBase 是**装配期列目录退避的基数**（0 ⇒ defaultListInnerRetryBase，即生产 5s/20s）。
	// 同 ContainerMoveRetryBase：结构体私有字段，仅供测试注入短退避——否则任一
	// 「注入 ListDir 失败」的用例都要真实等 5s+20s（实测单例 50s，是分包前 Test(windows) 的大头）。
	listRetryBase time.Duration
	// listRetryAttempts 是装配期列举的**总尝试次数**（0 ⇒ defaultListInnerAttempts）；
	// 同样仅供测试注入（否则持续失败用例要真实等 ≈4.6 分钟）。
	listRetryAttempts int
	// metaRetryAttempts 是续扫严格模式下单个文件 meta 读取失败的**总尝试次数**
	// （0 ⇒ defaultScanMetaAttempts；仅测试注入小值；默认生产 3 次含首次）。
	metaRetryAttempts int
	// metaRetryBase 是文件 meta 重试退避基数（0 ⇒ defaultScanMetaRetryBase = 5s）。
	metaRetryBase time.Duration

	// MetaCacheDir 是装配期 meta blob 的**本机磁盘密文缓存**目录（空 = 禁用，默认零回归）。
	// 外部卷每读一个 meta 都要起一次下载 CLI 并落随机临时目录（Close 即删）⇒ 每次重启
	// 重下 452 个 meta（20-30 分钟）。缓存密文后重启直接本地读；解密失败（GCM 认证）即删
	// 缓存重下（自愈）。装配层按 `<storage_root>/state/<卷>/metacache` 设置。
	MetaCacheDir string

	// MetaCacheBytes 是**元数据内存缓存 L1b** 的字节上限（零值 ⇒ 默认 256 MiB；**负值 ⇒ 关闭缓存**）。
	//
	// 依据实测（见 docs/designs/2026-11-12-...lazy-meta-and-cache-layers.md §4.3）：
	// 单条大 meta 常驻 ~82 MB ⇒ 默认 256 MiB 约容纳 3 条；**再大也无益**
	// （加载吞吐在并发 4 之后饱和 ⇒ 内存才是瓶颈）。
	MetaCacheBytes sizex.ByteSize

	// MetaCacheQuotaBytes 是该缓存目录的**磁盘配额**（默认见 defaultMetaCacheQuotaBytes = 2 GiB；
	// 零值 ⇒ 用默认；**负值 ⇒ 不限制**）。超配额时按**最旧优先**（mtime 升序）淘汰 ——
	// 缓存可重建，时间淘汰足够且无需维护访问序。
	//
	// 为什么要它（实测 2026-11-13）：此前无上限，本地缓存曾涨到 **5.29 GB / 9,489 文件**
	// （单文件最大 86.98 MB）⇒ 持续吃本地磁盘。
	MetaCacheQuotaBytes sizex.ByteSize

	// DisableMetaPrewarm 关闭「启动后后台限速预热 L1a（磁盘）」（**默认 false = 默认开启**，
	// 遵守「bool 配置必须默认 false」纪律：用**关闭语义**表达"默认开启"）。
	// 预热只写磁盘（不常驻内存）、复用既有 `readFileMetaFast`、与正常读共用并发闸，且**限速**
	// （对远端卷是必需的节流）。装配层可只对外部卷开启。
	DisableMetaPrewarm bool

	// Policy 是**静态基线**（装配层从 extra.block_rules 解析并 policy.Compile 预编译；nil = 无基线）。
	// **运行期规则不经过本字段**：它们由 SetSettingsStore/ReloadSettings 从 StateStore 载入后经
	// SetPolicy 注入（两级优先级：运行期 > 基线 > 卷默认，见 effectivePolicy）。
	// 规则按「用户可见相对路径 + 体积区间」命中，只覆盖块级（Mode/Max）；blocklet 仍由既有
	// 扩展名/显式配置选型。
	// 设计 docs/designs/2026-11-26-secretdata-block-policy-rules.md。
	Policy *policy.Compiled

	// OnBlockModeResolved 在写路径确定块级模式后调用（nil = 不上报）。命中规则与未命中**都**
	// 调，便于区分「规则没生效」与「规则没命中」——装配层接到 metrics 计数。
	OnBlockModeResolved func(rel, mode string, matched bool)
}

// ErrMaxFileBytes 是单文件超上限哨兵错误（writeFile 在读取前拦截）。
var ErrMaxFileBytes = fmt.Errorf("secretdata: 文件超过单文件大小上限")

// ErrVersionConflict 是乐观锁版本冲突哨兵错误：WriteFileIfVersion/DeleteIfVersion 传入的
// 期望版本与卷当前版本不一致（多进程写前 CAS 失败）。
var ErrVersionConflict = fmt.Errorf("secretdata: 乐观锁版本冲突")

// ErrUnknownSourceSize 报告「可 seek 源 + 未知长度（size<0）」的流式写被拒绝：分块规划需要
// 确定长度（Plan 要求 size>0），未知长度源应走内存路径（非 seek）或先确定长度。
var ErrUnknownSourceSize = fmt.Errorf("secretdata: 未知长度源不可流式加密")

// errEntryExists 是 WriteIfAbsent 哨兵（包内）：提交时刻目标 rel 已被写入（含被并发
// 者抢先）→ 回滚本写并拒绝覆盖。WriteIfAbsent 把它映射为 (false,nil)。
var errEntryExists = errors.New("secretdata: 目标条目已存在")

// metaEntry 是索引条目：逻辑文件路径 ↔ 底层容器/分块位置。
type metaEntry struct {
	size     int64
	mtime    int64  // 逻辑层 mtime（meta 内原始值，不被 blob mtime 打散影响）
	dirSeg   string // 随机容器目录名（5-30）
	metaName string // 文件 meta 加密 blob 名（含 z 标记）
	// origSHA256 是**热字段**：整文件明文 SHA-256（从 `meta.Original.SHA256` 提升）。
	// 为什么要提升（P1，2026-11-12）：`Stat` 要自报 checksum，若为此把整个 `meta`
	// （含 blocklets，单文件实测可常驻 78 MB）读进内存，就把热路径拖进了冷数据。
	// meta 为 nil 时本字段仍可用 ⇒ 热路径零加载。
	origSHA256 string

	// meta 是**冷结构**（Chunks/Blocklets/Parity/...），**可为 nil**：
	// 快照不再承载它（P1），只有真正需要时（openRead/OpenRangeRead/纠删恢复/GC 确认）
	// 才由 ensureEntryMeta 从 metacache/meta blob 惰性加载。
	meta *shardseal.Meta
	// dataDir 是数据分块所在的容器目录。默认 = dirSeg（自包含 blob）；去重引用文件时
	// 指向卷级去重容器（分块在该容器，meta blob 仍在 dirSeg）。"" = 与 dirSeg 相同。
	dataDir string
	// baseVersion 是本条目的乐观锁版本（来自 meta.BaseVersion，写/删 CAS 用）。
	baseVersion int64
	// phys 是本条目在**本卷**的物理落盘字节（内容分块 EncSize 之和 + meta blob 含 pad 与
	// parity 的落盘长度；去重引用条目只计本条目 meta blob，共享内容归 dedupBlob 计数）。
	// 由写路径/加载路径填充，供 TrueUsage/TrueSize 报告真值（trueusage.go）。
	phys int64

	// rel 是本条目的逻辑相对路径（= 它在 `s.index` 中的键）。
	// 为什么要存（P2，2026-11-12）：元数据内存缓存 L1b 按 rel 索引，**淘汰时**需要
	// 回到 `s.index[rel]` 把 `meta` 置空 —— 否则 `e.meta` 会脱离缓存上限约束而持续累积
	// （读 100 个大文件就回退到 OOM）。由 `commitLocked`（唯一安装点）与加载路径填充。
	rel string
}

// hotOrigSHA256 返回整文件明文 SHA-256：热字段优先，必要时回退到已加载的 meta。
func (e *metaEntry) hotOrigSHA256() string {
	if e.origSHA256 != "" {
		return e.origSHA256
	}
	if e.meta != nil {
		return e.meta.Original.SHA256
	}
	return ""
}

// dedupBlob 是去重内容池条目：一个整文件内容对应一个共享加密分块 blob 与其引用计数。
// 计数 = 当前卷内引用该 blob 的文件 meta 数；归零物理删。meta 是首个写入者的完整 Meta
// 模板（Salt/Chunks/Extra），供后续引用文件克隆（读路径复用同一 salt/key）。
type dedupBlob struct {
	name string // dedupDir 内的分块 blob 文件名（内容寻址三段哈希）
	refs int64
	meta *shardseal.Meta
	// phys 是该共享内容 blob 的物理落盘字节（内容分块 + parity；meta 归各引用条目）。
	// 卷真值里每 blob 只计一次（多引用不重复计），见 trueusage.go。
	phys int64
}

// dirMeta 是目录 meta 的加密 JSON（q 标记，记录本目录逻辑名与父目录 dir_id；目录移动/改名
// 仅重写本容器 meta 的 Name/ParentDirID 一个文件，子树零改动——目录间完全解耦）。
// 旧格式（存完整逻辑 path，耦合父目录）loadIndex fail-closed（未上线，见 decryptDirMeta）。
type dirMeta struct {
	Version   int    `json:"version"`
	Algorithm string `json:"algorithm"`
	KDF       string `json:"kdf"`
	Type      string `json:"type"` // "dir"
	Name      string `json:"name"` // 本目录逻辑名（不含路径；根容器为空串）
	// DirID 由**自身目录名**派生（父无关）。**不再有 parent_dir_id**：
	// 目录树由**物理嵌套**表达（容器目录即父子）⇒ 移动 = 纯物理 mv，同目录在任何父下完全一致。
	DirID string `json:"dir_id"`
	MTime string `json:"mtime"`
}

// dirCreation 是一次写路径新建容器的记录（失败回滚按空目录回收；含叶子与祖先链）。
type dirCreation struct {
	dirPath   string // 逻辑目录
	container string // 随机容器目录名
	dmName    string // 目录 meta blob 名
}

// IssueReporter 是「存储问题上报」的最小能力接口（装配层适配 `pkg/server/issues`）。
//
// `retryable=false` 表示**引擎无法自主决策**（需要人工接入）；`true` 表示可自动重试。
// detail 必须写明「发生了什么 + 为何不能自动决策 + 人工需要做什么」。
type IssueReporter interface {
	// volume 是**本卷名**（由 Options.VolumeName 传入）——人工需要按卷定位问题
	// （多卷部署时"哪个卷残留"是第一信息）。
	ReportStorageIssue(volume, kind, path, detail string, retryable bool)
}

// 上报用的稳定类型码（与 pkg/server/issues.Kind 对齐）。
const (
	issueKindDirMetaCleanupFailed = "dir_meta_cleanup_failed"
	// issueKindBlobCleanupFailed：**删旧 blob 失败**（打标换 meta、改名删源 meta、删除文件删分块、
	// dedup 引用归零等）⇒ 远端留下无人引用的孤儿 ⇒ 占用卷容量/网盘配额。
	// **可自动重试**（删指定路径直到成功），复用 `KindDirMetaCleanupFailed` 的既有模式。
	//
	// 为什么必须上报而不是 best-effort 吞掉（用户裁定 2026-12-04）：
	// 「删除等失败记录 issue 后续重试维护就行 —— 应该杜绝孤儿」。此前这 6 处直接丢弃错误，
	// 而回收依赖 `GCInterval`（**默认 0 = 禁用**，注释自承「可选维护工具」）⇒ 只要没人工配
	// `gc_interval`，孤儿就永久累积（远程卷上直接吃网盘配额）。
	issueKindBlobCleanupFailed = "blob_cleanup_failed"
	// issueKindBlobPendingVerify：块已按 inner 成功落盘，但**远端可见性尚未收敛**（百度新目录树
	// Stat 延迟 5–10 分钟，见 uploadLocalChunk 内注释）⇒ 无法在写路径内确认。属「待复核」，
	// 交后台机制复核（**不是内容错误**，不得回 500 —— 用户 2026-11-17 实测口径）。
	issueKindBlobPendingVerify = "blob_pending_verify"
	// issueKindBlobReadFailed：**读取时**发现存储数据不可解密（缓存失效重试后仍失败）——
	// **不可自动重试**：MAC 失败是确定性的，重试必然复现；只能从源重传 ⇒ 直接 needs_human。
	issueKindBlobReadFailed = "blob_read_failed"
	// issueKindVolumeMetaUndecryptable：**卷级**——卷非空但所有容器目录 meta 都解不开
	// （错密钥或密文损坏）⇒ 该卷所有读取必然失败。不可自动重试，需人工核对密钥/恢复 meta。
	issueKindVolumeMetaUndecryptable = "volume_meta_undecryptable"
	// issueKindDirContainerDuplicate：同一逻辑目录存在**多个容器**（历史随机命名遗留）——
	// 保留权威容器，其余**数据保留但未挂载**；落选容器可能有权威容器不存在的内容 ⇒ 需人工核对
	// （比对/导出）后清理，禁止自动删除 ⇒ 直接 needs_human。
	issueKindDirContainerDuplicate = "dir_container_duplicate"
	// issueKindBlobChunkMissing：**写后断言**发现 meta 声明的分块在容器里找不到
	// （写入已提交，但块缺失）⇒ 文件不可读/不完整，**不可自愈**，只能从源重传。
	// 与 `pkg/server/issues.KindBlobChunkMissing` 同值（两侧各有常量；值由测试锁定）。
	issueKindBlobChunkMissing = "blob_chunk_missing"
	// issueKindSupersededMetaConflict：同 rel 存在**同版本但内容不同**的 meta（两个写者）——
	// 真冲突，禁止自动删除，需人工确认；`needs_human`。
	issueKindSupersededMetaConflict = "meta_superseded_conflict"
)

// reportStorageIssue 是 nil-safe 的上报封装（未装配 reporter ⇒ 静默 no-op，零回归）。
func (s *SecretdataFS) reportStorageIssue(kind, p, detail string, retryable bool) {
	if s == nil || s.opts.IssueReporter == nil {
		return
	}
	s.opts.IssueReporter.ReportStorageIssue(s.opts.VolumeName, kind, p, detail, retryable)
}

// deleteBlobOrReport 删除一个远端 blob：成功或对象本就不存在 ⇒ 静默返回；**其它失败**
// ⇒ 上报 `blob_cleanup_failed`（可自动重试）并 Warn。
//
// 这是全仓**删除远端 blob 的唯一收口点**：此前各处 `_ = s.inner.Delete(...)` 直接丢弃错误
// （共 6 处高风险位点：打标换 meta、改名删源 meta、删除文件删分块、dedup 归零/淘汰）。
//
// 为什么不只用 GC：`GCInterval` 默认 0（禁用）且需人工配置 ⇒ 不能作为「孤儿必然被回收」的
// 依赖。上报 + 周期重试把「留孤儿」变成「有记录、会自动收敛」。
//
// ctx 约定：调用方负责传入**有界且不被其自身取消打断**的 ctx（`boundedCleanupCtx`），
// 否则远端 Delete 挂起会拖住调用链（既有 P2 口径）。
func (s *SecretdataFS) deleteBlobOrReport(ctx context.Context, p string) bool {
	if s == nil {
		return false
	}
	derr := s.inner.Delete(ctx, p)
	if derr == nil || errors.Is(derr, fs.ErrNotExist) {
		return true
	}
	slog.Warn("secretdata: 删除旧 blob 失败，已登记可重试事项（暂无孤儿回收）",
		"volume", s.opts.VolumeName, "blob", p, "error", derr)
	s.reportStorageIssue(issueKindBlobCleanupFailed, p,
		"删除旧 blob 失败 ⇒ 远端残留无人引用的孤儿（占用卷容量/配额）。应重试删除该路径直到成功"+
			"（成功后本事项自动解除）；若长期失败请检查后端权限/配额。err="+derr.Error(),
		true)
	return false
}

// VolumeName 返回本 FS 归属的卷名（Options.VolumeName；空 = 内部匿名 FS）。
//
// 用途：日志/事项必须能指明「哪个卷」；内部实现（如 pikpak 凭据存储）也应给出稳定名字，
// 否则同一类告警在多卷部署里无法定位（2026-12-04 部署实测）。
func (s *SecretdataFS) VolumeName() string {
	if s == nil {
		return ""
	}
	return s.opts.VolumeName
}

// SecretdataFS 是透明加解密的 sync.FS 包装，底层为任意 sync.FS。
// index/dirs/dirSegs 是内存态：index 逻辑文件 → meta；dirs 逻辑目录集合；
// dirSegs 逻辑目录 → 随机容器目录名（写路径定位/创建容器，旧卷加载由目录 meta 重建）。
type SecretdataFS struct {
	inner  syncpkg.FS
	secret []byte
	opts   Options
	// algoVer 是 Options.Algorithm 解析出的已注册算法版本（NewFS fail-fast 校验；
	// 写路径 DeriveKey/EncryptShards 用，不硬编码版本——只经注册表）。
	algoVer shardseal.AlgoVersion
	// convergent 报告本卷写路径是否用**确定性密文**（AlgoV2GCM）：名字与 meta blob 也走
	// 确定性构造（见 features.go encryptMetaBlob / createContainerLocked / writeDirMetaLocked）。
	convergent bool
	// policy 是**运行期分块规则快照**（atomic：热更新时整体替换，写路径读快照无锁竞争）。
	// 与 basePolicy 构成两级优先级（见 block_policy.go 的 effectivePolicy）。
	policy policyPtr
	// basePolicy 是**静态基线**（`Options.Policy` = extra.block_rules，构造期固定、不再变）。
	// 运行期规则清空时回落到它；两者都为空 ⇒ 卷默认策略（零回归）。
	basePolicy *policy.Compiled
	temp       string
	// ownedTemp 标记 temp 目录由 NewFS 自建（os.MkdirTemp 随机目录），
	// backend.Close 负责清理；显式配置的 TempDir 不清理（调用方所有）。
	ownedTemp bool
	// stagingQuota 是**本地 staging 配额**句柄（装配层经 StagingQuotaCapable 注入，
	// 2026-10-18）：本卷的写路径会在 temp 目录落**加密分块目录 + meta blob**（≈ 明文 + pad），
	// 这些本地临时物由本卷**自管记账**（ReserveUsage/ReleaseUsage）——复用装配层既有的
	// 独立 staging Scope（`syncpkg.ApplyStagingQuota` 的 StagingQuotaCapable 分支），
	// 不另造机制；未装配（nil）= 不记账（与 gate 的零回归口径一致）。
	// stagingMu 保护注入与读（装配期注入、服务期读取）。
	stagingMu    sync.RWMutex
	stagingQuota syncpkg.StagingQuotaTracker
	// tmpDirMu 是**确定性临时目录**的进程内互斥（每目录一把、refcount 自动回收，见 newChunkTempDir）。
	// 目的：同一逻辑任务（rel）并发写者串行化，避免两个写入者共用同一确定性目录时互相踩踏。
	tmpDirMu tmpDirLocks

	// blockCache 是 blocklet 级明文 LRU 缓存（2026-10-22 缺陷修复，见 blocklet_cache.go）。
	// 无缓存（未装配/预算<=0）时 nil，读路径零回归。写/删后经 invalidatePrefix 失效对应文件
	// 条目，防陈旧明文被后续读命中。
	blockCache *blockletCache

	// metaCache 是**元数据内存缓存 L1b**（2026-11-12，P2，见 meta_l1b.go）：按字节预算 LRU，
	// 键为逻辑 rel。两个作用：①同一文件重复读 ⇒ 零远端 + 零反序列化；
	// ②给「按需加载后被挂到 `metaEntry.meta` 的常驻量」设**硬上限**（淘汰时须回清 `e.meta`）。
	// nil = 关闭缓存（各方法对 nil 安全 ⇒ 退化为每次直读，零回归）。
	metaCache *metaEntryCache

	// missingMu/missingChunks 是读路径缺失分块的 10s 负缓存（见 read_missing_cache.go）。
	missingMu     sync.Mutex
	missingChunks map[string]missingChunkMark

	// metaLoadGate 限制「同时加载 meta」的并发数（P3，2026-11-13）：实测单条加载瞬时峰值
	// 可达 ~350 MB（常驻 ~82 MB），并发雪崩会直接 OOM；L1b 的字节预算只管"已加载常驻量"，
	// 管不了"正在加载的峰值" ⇒ 由本闸兜住（上限见 metaLoadConcurrency）。
	metaLoadGate metaLoadGate

	// metaCacheWrites 是精简缓存（L1a）的写计数：**低频**触发磁盘配额检查用
	// （每次写都全扫目录不划算）。
	metaCacheWrites atomic.Int64
	// stageDL 是**窗口级缓存下载器**（2026-10-25 v2；2026-11-27 落盘迁移到缓存池，见
	// stage_downloader.go）：块 blob 的 blocklet 按密文边界聚合为 ≤4MiB 窗口，每窗独立
	// Range 下载 + 一条池 Part 条目；读只下目标窗。
	// nil = 未装配（`Options.CachePool`/`VolumeName` 缺失或底层是本地卷，默认关闭零回归）。
	stageDL *stageDL

	// refreshing 标记「正在重建索引」（写屏障 + 状态端点读；见 refresh_shadow.go）。
	refreshing   atomic.Bool
	refreshPhase atomic.Int32
	// disableSnapshot 让扫描路径**忽略索引快照**（影子重建必须真扫；构造期为 false）。
	disableSnapshot bool
	// shadowScan 标记当前实例是**影子重建**用的扫描镜像（进度日志只在重建时打）。
	shadowScan bool
	// recentContainers 记录**本进程新建容器**的时间（容器路径 → 创建时刻），供写后断言判断
	// 「是否仍在远端可见性窗口内」——新容器树 5–10 分钟才完全可见（docs/external-dependencies §7.9），
	// 立即断言会把「还没可见」误报成 `blob_chunk_missing`（needs_human）。受 s.mu 保护。
	recentContainers map[string]time.Time
	// repairHTTP 是「远端源修复」的 HTTP 执行器注入点（nil ⇒ 生产默认 `httpc` + 隔离传输）。
	// 只在**创建时**注入（测试用 httptest TLS 服务端；运行期不可变 ⇒ 并发安全）。
	repairHTTP httpDoer

	mu      sync.RWMutex
	index   map[string]*metaEntry
	dirs    map[string]struct{} // 已知逻辑目录（子目录发现/进入用）
	dirSegs map[string]string   // 逻辑目录 → 容器目录名
	// snapCache 是**解密后的索引快照缓存**（P0 内存优化，2026-11-12）。
	// 为什么必须缓存：快照文件实测 241.8 MB，`loadIndexSnapshot` 每次都要
	// ReadFile(242MB) + gcm.Open(242MB) + json.Unmarshal(放大 2-3×) ——
	// pprof 实测它占 inuse_space 的 **56.9%**（790MB/1388MB）。
	// 而 `tryLoadIndexSnapshotFast`（不列举容器树）与 `tryLoadIndexSnapshot`
	// （容器集合一致）**各自独立调用 loadIndexSnapshot()** ⇒ 两条快速路径都走到时
	// 会**重复加载两次**（峰值翻倍，实测 RSS 冲到 15.3GB 被打 OOM）。
	// 加缓存后：同一进程只解密/解析一次，后续调用零成本。
	snapMu    sync.Mutex
	snapCache *indexSnapshot
	snapOK    bool // 缓存有效性（区分"尚未加载"与"加载失败"）
	snapDone  bool
	// dupGroups 是装配期发现的**重复容器组**（同一逻辑路径多容器；落选者数据保留、未加载）。
	// 供审计（有无争议内容）与容器名规范化（有争议则跳过，等人工确认）使用。
	dupGroups []dupContainerGroup
	// dirPhysTotal 是**全部目录 meta blob 的落盘字节之和**（真值报告用；见 trueusage.go）。
	// 为什么必须跟踪：目录 meta 也 pad 到 [base, 2·base)（默认 1–2MB/目录）——「每目录数百字节」
	// 的旧假设已不成立；若不计入，周期对账（TrueUsage → 卷池校准）会把刚记的目录字节**改回去**
	// （账本与磁盘漂移）。三处维护：目录 meta 写入 +、容器回收 −（列目录时顺带求和，零额外 I/O）、
	// 挂载扫描 +（Phase 1 已读每个 dir meta blob）。
	dirPhysTotal int64
	// snapshotContainers 缓存**装配期列举到的物理容器列表**：异步重建快照需要它，而全量扫描
	// 只在装配期做一次。存只读切片（atomic.Pointer）。
	//
	// 为什么可以缓存（正确性）：外部改动卷（增删容器）⇒ 下次启动 `snapshotRootMatches` /
	// `verifySnapshotSample` 会发现不一致 ⇒ **回退全量扫描**（安全方向，不会误用陈旧快照）。
	snapshotContainers atomic.Pointer[[]string]
	// snapshotRebuildPending 保证**同一时刻只有一个**重建 goroutine（debounce）。
	snapshotRebuildPending atomic.Bool
	// snapshotRebuildStop 在 backend.Close 时关闭 ⇒ 后台重建 goroutine 立即退出（避免关闭后写盘）。
	// 用 stop channel 而非 context.Context 字段（后者违反 `containedctx`，且这里只需「关闭信号」）。
	snapshotRebuildStop chan struct{}
	snapshotRebuildOnce sync.Once
	// snapshotGen 是快照**代际号**：每次 `invalidateIndexSnapshot` 自增。慢路径写入在提交
	// （rename）**前**比对代际 ⇒ gzip+GCM+写盘窗口内发生的写操作不会被陈旧快照覆盖（批次 16 P1-2）。
	snapshotGen atomic.Uint64
	// dirIDs 是逻辑目录 → 该容器目录 meta 的 dir_id（写新容器 meta 的 parent_dir_id、
	// 目录移动改写父引用用）。
	dirIDs map[string]string
	// dirParents 是逻辑目录 → 其父逻辑目录（空目录回收/子树判定用；根无条目）。
	dirParents map[string]string
	// dirMTime 是逻辑目录 → 目录 meta 内原始 mtime（UnixNano；未知/未维护 = 0）。`dirs` 集合只表达
	// 「目录存在」，而 Stat/ListDir 的**目录条目**同样要暴露 mod_time（P2 修复，2026-10-18：此前目录
	// 条目 MTime 恒 0 ⇒ `list --json` 的目录行 mod_time=0）。维护点：加载（resolveContainerPaths）、
	// 新建（ensureContainerLocked）、目录移动（applyDirMoveLocked 键迁移）、空目录回收（prune 删除）。
	dirMTime map[string]int64
	// keyCache 是派生密钥小容量 LRU 缓存（(salt)→key；并行 loadIndex 缓解重复 scrypt，
	// 去重克隆 meta 共享 salt）。
	keyCache *deriveCache
	// supersededMetaGroups 记录加载期发现的「同 rel 多 meta」中的**落选** meta blob
	// （保留最高 BaseVersion 者）。用于可审计的收敛清理：**只删确认落选且内容不更新的**，
	// 中断后重跑可继续（幂等）。
	supersededMetaGroups []supersededMetaGroup

	// deleteFaultForTest 是**测试注入**的删除故障钩子（生产恒 nil）：nil = 正常删除。
	// 走结构体私有字段而非包级变量（AGENTS 7b：禁止运行期替换全局 seam）；运行期只读 ⇒ 并发安全。
	deleteFaultForTest func(container string) error
	// loadGate 是 loadIndex 并行派生并发上界（Imp-C）：并发 = maxParallelLoads(alg)，随
	// KDF 档位**真实 scrypt 内存**（high 128MiB、standard 16MiB、low 4MiB）自适应，使
	// 并发×单次派生内存 ≤ maxLoadMemBudget（512MiB），无界并行不炸内存、低档不被拖慢。
	loadGate chan struct{}
	// scanMetaGate 限制装配期「容器内文件 meta 并发读取」上界（≤ maxContainerScanParallel）：
	// 远程卷大量文件时避免瞬时并发过高触发网盘限流（31034）；nil（测试直构）⇒ 不限。
	scanMetaGate chan struct{}

	// volVersion 是卷级乐观锁基版本（loadIndex 初始化为现存 meta.BaseVersion 最大值，
	// 每次写/删 +1）。等版本写路径并发安全；跨进程 CAS 用 WriteFileIfVersion。
	volVersion int64
	// usage 是卷级已用字节（写入累计 - 删除释放；loadIndex 按 meta size 累加）。
	usage int64
	// dedupPool 是去重内容池（key=整文件明文 SHA-16hex，value=blob+引用计数）。
	// 仅 opts.Dedup 时有值；调用方持 s.mu。
	dedupPool map[string]*dedupBlob
	// dedupDir 是卷级去重分块容器（仅 opts.Dedup 时存在；懒创建在首个去重写路径）。
	dedupDir string

	// writesInFlight 是正在途写入计数（写路径开始持锁 +1、defer endWrite −1）。
	// GC 借此判定没有在途写（避免把未提交分块当孤立删掉），且 GC 全程持锁扫描，
	// 故在途写一旦归零、GC 持锁期间不会有新写插入（check-then-act 窗口被锁关闭）。
	writesInFlight int64
	// gcCancel 取消后台 GC goroutine（backend.Close / loadIndex 失败路径调用停止）。
	gcCancel context.CancelFunc
	// uploads 是在途上传注册表（审查能力据此展示「上传中」；GC 另由 writesInFlight 守卫）。
	uploads uploadTracker
	// presenceRetryDelays 是「疑似缺失」后的复核退避（**实例级**，测试可注入；
	// 不得用包级变量做测试 seam —— 并发用例互相干扰，见 AGENTS 7b）。
	// nil ⇒ 用包级默认 chunkPresenceRetryDelays。
	presenceRetryDelays []time.Duration
	// presenceRetryDisabled 显式**禁用**退避（等价「零次重试」）。
	//
	// 为什么需要独立开关：`presenceRetryDelays` 的 nil 语义是「用默认」，无法表达
	// 「显式不要退避」；而测试若为此改写包级 `chunkPresenceRetryDelays` 会与并行用例
	// 形成 DATA RACE（2026-12-11 CI `-race` 实测命中）。
	presenceRetryDisabled bool
}

// attachStageDownloader 装配窗口级缓存下载器（CachePool + VolumeName 齐备时；
// 缺失任一 ⇒ 不装配，读路径直连远端，零回归）。
//
// 落盘由池承担（Part 条目）；本层只管窗口规划 / 前瞻调度 / 进程内 L1。
// **只在外部/网盘卷有意义**：本地卷底层 OpenRead 已是本地读，窗口缓存无收益。
func attachStageDownloader(fs *SecretdataFS, opts Options) {
	if opts.CachePool == nil || opts.VolumeName == "" {
		return
	}
	if lv, ok := fs.inner.(syncpkg.LocalVolume); ok && lv.IsLocalVolume() {
		return // 本地卷无需窗口缓存（避免多一份磁盘占用）
	}
	fs.stageDL = newStageDL(opts.CachePool, opts.VolumeName, fs)
}

// prepareTempDir 解析并创建临时目录：未配置时用 os.MkdirTemp（随机名 + 0700，避免
// os.TempDir() 下固定可预测的公开可写路径，Sonar go:S5445）；显式配置的同样收紧为 0700。
// 返回 owned=true 表示目录由本 FS 自建（Close 时清理）。
func prepareTempDir(opts *Options) (owned bool, err error) {
	if opts.TempDir == "" {
		dir, mkErr := newDefaultTempDir()
		if mkErr != nil {
			return false, fmt.Errorf("secretdata: 创建默认临时目录失败: %w", mkErr)
		}
		opts.TempDir = dir
		owned = true
	}
	if mkErr := os.MkdirAll(opts.TempDir, 0o700); mkErr != nil {
		return false, fmt.Errorf("secretdata: 创建临时目录 %s 失败: %w", opts.TempDir, mkErr)
	}
	return owned, nil
}

// NewFS 构造 secretdata FS。inner：底层卷 FS（secretdata 根视图）；opts：参数。
// ctxs 可选：传入后 loadIndex 的扫描受该 ctx 取消/超时控制（不传 ⇒ context.Background，
// 保持既有调用兼容）；后端构造路径（NewBackend）必须传入请求/任务 ctx。
func NewFS(inner syncpkg.FS, opts Options, ctxs ...context.Context) (*SecretdataFS, error) {
	scanCtx := context.Background()
	if len(ctxs) > 0 && ctxs[0] != nil {
		scanCtx = ctxs[0]
	}
	if opts.Secret == nil {
		return nil, fmt.Errorf("secretdata: 密钥未提供（Options.Secret 必填）")
	}
	if opts.Algorithm == "" {
		// 缺省 = **收敛档**（确定性密文）：同一明文在同一卷上两次加密产出逐字节相同的
		// 密文/名 ⇒ 重复上传零重复、网盘秒传可命中、跨路径去重（设计
		// docs/designs/2026-11-16-deterministic-blob-convergent-encryption.md §5/§6）。
		// 旧 v1 blob 仍按自身 meta.AlgoVersion 解密，不受影响。
		opts.Algorithm = shardseal.AlgorithmNameConvergent
	}
	// 创建路径 fail-fast 解析算法版本：未知/未注册算法立刻报错，不静默回落默认
	// （写路径按此版本加密、读路径按 meta 内版本解密，secretdata 只经注册表）。
	algoVer, err := shardseal.ResolveAlgorithm(opts.Algorithm)
	if err != nil {
		return nil, fmt.Errorf("secretdata: 加密算法 %q 未注册（fail-fast）: %w", opts.Algorithm, err)
	}
	// 取已注册算法的完整定义（含 KDF 档位参数），loadGate 并发上界随档位派生内存自适应。
	alg, ok := shardseal.AlgoByVersion(algoVer)
	if !ok {
		return nil, fmt.Errorf("secretdata: 加密算法版本 %d 未注册（fail-fast）", algoVer)
	}
	if opts.Block.Min <= 0 || opts.Block.Max <= 0 {
		opts.Block = defaultBlockPolicyFor(inner)
	}
	// Erasure 与 Dedup 组合未支持（去重文件走卷级单 blob 池，无可纠的 k 分块）：
	// 显式互斥 fail-closed，避免组合下用户以为有纠错而实际没有。
	if opts.Erasure && opts.Dedup {
		return nil, fmt.Errorf("secretdata: Erasure 与 Dedup 互斥（纠错仅常规写路径，组合未支持）")
	}
	ownedTemp, terr := prepareTempDir(&opts)
	if terr != nil {
		return nil, terr
	}
	// **启动清理陈旧明文残留**（Step 3，2026-10-18）：Step 2 起读路径**按需解密、不落任何临时
	// 文件** ⇒ temp 目录里任何 `decrypt-*` 都只能是**升级前崩溃**遗留的明文 ⇒ 启动时 best-effort
	// 清除，避免明文长期驻留磁盘。写路径的临时物是**密文**（分块目录），前缀不同、不会被误删。
	cleanupStaleReadTemp(opts.TempDir)
	fs := &SecretdataFS{
		inner: inner, secret: opts.Secret, opts: opts, algoVer: algoVer, convergent: alg.Convergent, temp: opts.TempDir, ownedTemp: ownedTemp,
		index: map[string]*metaEntry{}, dirs: map[string]struct{}{}, dirSegs: map[string]string{},
		dirIDs: map[string]string{}, dirParents: map[string]string{},
		dirMTime: map[string]int64{}, keyCache: newDeriveCache(64),
		loadGate:     make(chan struct{}, maxParallelLoads(&alg)),
		scanMetaGate: make(chan struct{}, min(maxParallelLoads(&alg), maxContainerScanParallel)),
		dedupPool:    map[string]*dedupBlob{},
		blockCache:   newBlockletCache(opts.BlockletCacheBytes.Bytes()),
		metaCache:    newMetaEntryCache(metaCacheBudget(opts.MetaCacheBytes.Bytes())),
		metaLoadGate: make(metaLoadGate, metaLoadConcurrency(metaCacheBudget(opts.MetaCacheBytes.Bytes()))),
	}
	// 分块规则快照（装配层已编译；nil = 无规则）。用 atomic.Pointer 持有 ⇒ 运行期可整体替换。
	// 基线只进 basePolicy（**不**写入运行期快照）：运行期快照专指「持久化覆盖」，
	// effectivePolicy() 在快照为 nil 时回落基线。若把基线也塞进快照，回显会误报
	// 「来源 = runtime」，且「清空运行期规则」与「用基线」两种状态无法区分。
	fs.basePolicy = opts.Policy
	// 窗口级缓存下载器（可选；装配层注入池 + 卷名才启用，缺失即直连远端）。
	attachStageDownloader(fs, opts)
	if err := fs.loadIndex(scanCtx); err != nil {
		return nil, err
	}
	// 快照异步重建的停止信号（**总是**创建：写操作后需要它；Close 负责 close）
	fs.snapshotRebuildStop = make(chan struct{})
	if opts.GCInterval > 0 {
		// 后台 GC 用可取消 ctx：backend.Close 负责 cancel，避免 ticker 无法停止。
		ctx, cancel := context.WithCancel(context.Background())
		fs.gcCancel = cancel
		fs.startGC(ctx)
	}
	fs.runNormalizeNamesAction(opts.NormalizeNames)
	return fs, nil
}

// sampleVolumeSampleN 是快照命中后随机采样的容器数量（成本 ≈ N 次 Stat，秒级）。
const sampleVolumeSampleN = 8

// sampleVerifySnapshot 快照命中后**随机采样**若干容器，校验：
//  1. 物理位置与逻辑父一致（容器确实在 `dirSegs[父]` 下）；
//  2. 命名符合确定性机制（`DirNameFor(secret, 父容器, rel)`）。
//
// 不一致 ⇒ 告警（提示需配置 `normalize_names: "audit"` 做全量审计），**不阻断挂载**
// （采样是尽力而为的漂移探测，不是正确性依赖——读取路径本身按 dirSegs 工作）。
func (s *SecretdataFS) sampleVerifySnapshot(ctx context.Context) {
	if len(s.secret) == 0 {
		return
	}
	s.mu.RLock()
	rels := make([]string, 0, len(s.dirSegs))
	segs := make(map[string]string, len(s.dirSegs))
	for rel, c := range s.dirSegs {
		if rel != "" {
			rels = append(rels, rel)
		}
		segs[rel] = c
	}
	s.mu.RUnlock()
	if len(rels) == 0 {
		return
	}
	// 随机采样（map 遍历本身随机；再 shuffle 保证均匀）
	rand.Shuffle(len(rels), func(i, j int) { rels[i], rels[j] = rels[j], rels[i] })
	n := min(sampleVolumeSampleN, len(rels))
	drift, anomalous := 0, 0
	for _, rel := range rels[:n] {
		switch s.classifySampleDrift(segs, rel) {
		case sampleDriftNone:
		case sampleDriftUnmigrated:
			drift++
		case sampleDriftAnomalous:
			drift++
			anomalous++
		}
	}
	if drift > 0 {
		slog.Warn("secretdata: 容器名采样校验：存在未迁移/异常命名（建议低峰期配置 normalize_names=apply 分批收敛）",
			"sampled", n, "drift", drift, "anomalous", anomalous)
	}
}

// sampleDriftKind 是采样校验对单个逻辑目录的判定结果。
type sampleDriftKind int

const (
	sampleDriftNone       sampleDriftKind = iota // 命名符合机制
	sampleDriftUnmigrated                        // 父未迁移 ⇒ 子名必然不同，属**预期态**（Debug）
	sampleDriftAnomalous                         // 父符合机制而自身不符合 ⇒ 疑似外部直改盘（Warn）
)

// classifySampleDrift 判定单个逻辑目录的容器命名状态（并输出对应级别日志）。
//
// **区分「未迁移」与「异常」**（批次 16 P2-3）：容器名由父容器派生 ⇒ 父不符合机制时子容器名
// 必然不同（未迁移卷的**预期态**），逐条 Warn 会在每次启动刷满日志、造成告警疲劳；只有
// 「父符合机制而自身不符合」才是真异常。
func (s *SecretdataFS) classifySampleDrift(segs map[string]string, rel string) sampleDriftKind {
	want, err := s.targetContainerPath(segs[parentDirOf(rel)], rel)
	if err != nil {
		return sampleDriftNone
	}
	cur := segs[rel]
	if cur == want {
		return sampleDriftNone
	}
	if s.parentContainerCanonical(segs, rel) {
		slog.Warn("secretdata: 采样发现容器名异常（父符合确定性机制而自身不符合，疑似外部直改盘）",
			"rel", rel, "current", cur, "expected", want)
		return sampleDriftAnomalous
	}
	slog.Debug("secretdata: 采样发现容器名未迁移（父未迁移 ⇒ 预期态）", "rel", rel, "current", cur)
	return sampleDriftUnmigrated
}

// parentContainerCanonical 报告 rel 的**父容器命名**是否符合确定性机制（无父视为符合）。
func (s *SecretdataFS) parentContainerCanonical(segs map[string]string, rel string) bool {
	p := parentDirOf(rel)
	if p == "" {
		// **顶层**：其容器名由**卷根容器**派生 ⇒ 必须先确认根容器自身合规，否则「未迁移的卷」
		// 里每个顶层容器都会被误报为"异常/外部直改盘"（批次 16 修复轮 F1，实测误导排查方向）。
		// 根容器合规性用 (`""`,`""`) 的派生名比对（与创建路径 `createContainerLocked` 同源）。
		if segs[""] == "" {
			return true // 无根容器（容器直接落在卷根）⇒ 顶层名可直接判定
		}
		wantRoot, err := s.targetContainerPath("", "")
		return err == nil && segs[""] == wantRoot
	}
	pw, err := s.targetContainerPath(segs[parentDirOf(p)], p)
	return err == nil && segs[p] == pw
}

// trySnapshotFastPath 尝试「快照快路径」（不列举容器树）；命中则做**采样校验**并返回 true。
// 全量扫描只用于一次性审计/迁移（`normalize_names` 非空 ⇒ allow=false）——
// 快照不含重复容器组信息，命中会让审计/导出恒为 0。
func (s *SecretdataFS) trySnapshotFastPath(ctx context.Context, root []syncpkg.Entry, allow bool) bool {
	if !allow || !s.tryLoadIndexSnapshotFast(ctx, root) {
		return false
	}
	// 快照命中后的**随机采样校验**（用户裁定 2026-11-07）：常态装配保持秒级启动，同时用
	// 少量采样探测「外部直改盘 / 未迁移容器」造成的命名漂移并告警。
	s.sampleVerifySnapshot(ctx)
	return true
}

// defaultNormalizeTimeout 是装配期运维动作的默认总超时上限（批次 16 P2-1）。
const defaultNormalizeTimeout = 10 * time.Minute

// normalizeMaxRounds 是「apply」动作在一轮装配内的最大批次数（收敛护栏；正常 ≤2 轮）。
const normalizeMaxRounds = 200

// runNormalizeNamesAction 按配置执行容器名规范化动作（装配末尾；"" = 不动）。
// 失败**不阻断装配**（只告警）：审计/迁移是运维动作，卷可用性优先。
// 整段带**总超时**（NormalizeTimeout），超时即收口为「部分完成 + 可续跑」。
func (s *SecretdataFS) runNormalizeNamesAction(action string) {
	timeout := s.opts.NormalizeTimeout
	if timeout <= 0 {
		timeout = defaultNormalizeTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "audit":
		s.runAuditAction(ctx)
	case "export":
		s.runExportAction(ctx)
	case "cleanup-empty":
		s.runCleanupEmptyAction(ctx)
	case "cleanup-safe":
		s.runCleanupSafeAction(ctx)
	case "cleanup-superseded-meta":
		s.runCleanupSupersededMetaAction(ctx)
	case "apply":
		s.runApplyAction(ctx)
	}
}

// runApplyAction 循环**分批迁移直到收敛**（批次 16 P2-5）：`NormalizeMaxMoves` 是每轮上限，
// 原先只跑一轮 ⇒ 需人工多次重启才能迁完全量容器。循环以「本轮 moved==0」或超时/出错收口，
// 每轮幂等且失败即提交已完成部分（可续跑）。
func (s *SecretdataFS) runApplyAction(ctx context.Context) {
	// 审计**只做一次**（批次 16 修复轮 F3）：重复容器组在迁移期间不变 ⇒ 每轮重算会让
	// 「分批迁移」退化成 O(轮数 × 全量审计 + 解密）。
	blocked, berr := s.normalizeBlockedRels(ctx)
	if berr != nil {
		slog.Error("secretdata: 容器名规范化前置审计失败（本轮跳过）", "error", berr)
		return
	}
	totalMoved, rounds := 0, 0
	for rounds < normalizeMaxRounds {
		moved, skipped, err := s.normalizeContainerNamesWithBlocked(ctx, false, blocked)
		totalMoved += moved
		rounds++
		if err != nil && moved == 0 {
			// **零进展**才收口：单容器失败已被降级为「跳过 + 累计」，但若整轮一个都没迁成，
			// 说明本阶段确实推不动（限流/外部故障）⇒ 停止并保留已完成部分（可重跑续跑）。
			slog.Error("secretdata: 容器名规范化本轮无进展（已迁移部分保持确定性名，可重跑续跑）",
				"error", err, "moved_total", totalMoved, "rounds", rounds)
			return
		}
		if err != nil {
			slog.Warn("secretdata: 容器名规范化本轮部分失败（已跳过若干目录，继续下一轮）",
				"error", err, "moved", moved, "moved_total", totalMoved, "rounds", rounds)
		}
		if moved == 0 {
			slog.Warn("secretdata: 容器名规范化完成", "moved", totalMoved, "skipped", skipped, "rounds", rounds)
			return
		}
		if ctx.Err() != nil {
			slog.Warn("secretdata: 容器名规范化超时收口（可重启续跑）",
				"moved_total", totalMoved, "rounds", rounds, "error", ctx.Err())
			return
		}
	}
	slog.Warn("secretdata: 容器名规范化达到单次装配轮次上限（可重启续跑）",
		"moved_total", totalMoved, "rounds", rounds)
}
