// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// manager.go 是云下载管理器的**核心定义**：领域类型（任务/组/配置）、依赖解析器接口、
// 管理器结构体与其构造、路径与配额接缝、以及装配层需要的只读访问器。
//
// D3 拆分（2026-09-14）：本文件原为 2328 行单文件，按职责切为 6 个同包文件（**零 API 变更**，
// 纯代码搬迁）：manager.go（本文件：类型/构造/接缝/访问器）、manager_task.go（任务创建与执行）、
// manager_query.go（任务查询与取消/删除）、manager_persist.go（持久化/恢复/清理/ID）、
// manager_group.go（任务组）、manager_lifecycle.go（等待停止/续传/脏刷/关闭）。

package cloud

import (
	"context"
	"io"
	"log/slog"
	"maps"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cocomhub/sproxy/internal/slogutil"
	"github.com/cocomhub/sproxy/pkg/audit"
	"github.com/cocomhub/sproxy/pkg/checksum"
	"github.com/cocomhub/sproxy/pkg/downloader"
	"github.com/cocomhub/sproxy/pkg/integrity"
	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/units/sizex"
	"github.com/cocomhub/sproxy/pkg/volume"
	"golang.org/x/sync/semaphore"
)

// CloudTask 表示一个云端下载任务。
// Owner 是任务级多租户隔离字段（阶段 6 工作项 C）：创建时由请求 AK 派生
// （SproxySig → AK；api_keys → key 名；未认证 → 空串）。过滤规则见 ownerVisible：
// 空 owner（全局/旧任务/未认证创建）对所有人可见；非空 owner 只对匹配用户
// （或空 owner 的管理员/未认证）可见。List/Get/Cancel/Delete/Resume 均按 owner 过滤，
// 跨 owner 视为不存在（404 防枚举）。
// DownloadStats 是下载实测统计（用户裁定 2026-10-28）：从 downloader.Result 落库，
// 同时写入转存产物 meta extra（x_download_* 键），便于后续审计与统计。
type DownloadStats struct {
	StartedAt      time.Time `json:"started_at"`
	FinishedAt     time.Time `json:"finished_at"`
	DurationMs     int64     `json:"duration_ms,omitempty"`
	AnonymousBytes int64     `json:"anonymous_bytes,omitempty"` // 匿名（免账号）通道字节
	AccountBytes   int64     `json:"account_bytes,omitempty"`   // 账号通道字节
	BytesPerSecond int64     `json:"bytes_per_second,omitempty"`
	SourceCreated  time.Time `json:"source_created_at"` // 源文件创建时间（带外）
	SourceModified time.Time `json:"source_modified_at"`
}

// newDownloadStats 从下载结果构造统计（零值字段省略语义由 omitempty 承担）。
func newDownloadStats(res *downloader.Result) *DownloadStats {
	if res == nil {
		return nil
	}
	st := &DownloadStats{
		StartedAt: res.StartedAt, FinishedAt: res.FinishedAt,
		AnonymousBytes: res.AnonymousBytes, AccountBytes: res.AccountBytes,
		BytesPerSecond: res.BytesPerSecond,
		SourceCreated:  res.SourceCreatedTime, SourceModified: res.ModTime,
	}
	if !res.StartedAt.IsZero() && !res.FinishedAt.IsZero() && res.FinishedAt.After(res.StartedAt) {
		st.DurationMs = res.FinishedAt.Sub(res.StartedAt).Milliseconds()
	}
	return st
}

type CloudTask struct {
	ID           string    `json:"id"`
	Owner        string    `json:"owner,omitempty"` // 任务归属（创建者 AK / API key 名；空 = 全局兼容）
	URL          string    `json:"url"`
	Method       string    `json:"method"`     // "url" | "upload"
	Filename     string    `json:"filename"`   // 云端存储文件名
	Status       string    `json:"status"`     // pending | downloading | completed | failed | cancelled
	TotalSize    int64     `json:"total_size"` // -1 表示未知
	Downloaded   int64     `json:"downloaded"`
	Checksum     string    `json:"checksum"`
	ETag         string    `json:"etag,omitempty"`       // 服务端 ETag，用于版本标识与二次校验（可能为空）
	FileMTime    int64     `json:"file_mtime,omitempty"` // 原始文件修改时间（UnixNano），从 URL 的 Last-Modified 提取
	Error        string    `json:"error"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
	ExpiresAt    time.Time `json:"expires_at"`
	ReservedSize int64     `json:"-"`                  // 实际预留量（storageMgr + Scope），不持久化
	GroupID      string    `json:"group_id,omitempty"` // 所属组 ID（可选）
	// Submitted 表示「已被 SubmitAndStart/SubmitAndStartGroup 接管」（可能仍在排队等并发槽）。
	// 为什么需要（评审 R14 C1）：磁盘状态要等拿到并发槽才写成 downloading ⇒ 排队中的任务在
	// 重启时仍是 pending，被当作「从未启动的孤儿」转 failed（批量任务重启后大面积不继续）。
	// 用独立布尔而不是新增 status：pending 的**去重语义**（findByURL 吸收同 URL）必须保持不变。
	Submitted bool `json:"submitted,omitempty"`
	// DownloadDone/DownloadedSize/DownloadedChecksum 记录「下载产物已完整落盘」。
	// 为什么需要（评审 R14 C2）：下载完成后产物由 `.partial` 改名而来，重启时续传逻辑只认
	// `.partial` ⇒ 已下完的字节被丢弃、整文件重下。有了该标记，恢复时可直接进入转存。
	DownloadDone       bool   `json:"download_done,omitempty"`
	DownloadedSize     int64  `json:"downloaded_size,omitempty"`
	DownloadedChecksum string `json:"downloaded_checksum,omitempty"`
	// Transfer 是转存目标（客户端任务参数）：下载完成后把产物转存到指定卷
	// （secretdata 自动加密 / 普通卷纯上传）。null = 不转存（仅下载本地）。
	Transfer *TransferSpec `json:"transfer,omitempty"`
	// TransferURL 是转存成功后的目标 URL（secretdata://<卷>/<rel> 或卷路径），
	// 供客户端经 ResolveURL 取用。
	TransferURL string `json:"transfer_url,omitempty"`
	// TransferErr 是转存失败原因（重试耗尽后记录；后续告警接入）。
	TransferErr string `json:"transfer_err,omitempty"`
	// DownloadStats 是**下载实测统计**（下载器上报；供审计/统计：耗时、起止、分通道字节、
	// 带宽）。零值 = 下载器未统计（不得编造）。随任务持久化，客户端可经 GET 任务读取。
	DownloadStats *DownloadStats `json:"download_stats,omitempty"`
	// MetaExtra 是客户端随转存提供的自定义元数据（转存成功后合并进目标卷 meta.Extra）。
	// 服务端另叠加来源信息（source=transfer / source_url / etag / transferred_at），
	// 供下游区分「转存产物」与「直接上传」并溯源（用户裁定 2026-10-27）。
	MetaExtra map[string]any `json:"meta_extra,omitempty"`
	// DownloadLocal 客户端是否下载本地（链式拉取 cloud 桶文件）。false = 服务端可
	// 转存后即删（不需保留给客户端拉取）。true 时即便无 transfer/save 语义也成立
	// （客户端会拉取），创建期真空洞校验以此消歧。
	DownloadLocal bool `json:"download_local,omitempty"`
	// Save 是否保留 cloud 桶副本（服务端化 keep-files 语义；默认 true 零回归）。
	// false = 任务完成（含转存）后服务端自动删除 cloud 桶文件——客户端异常也不残留，
	// 清理状态记入 CleanupStatus 供审计。
	Save bool `json:"save"`
	// CleanupStatus 是 cloud 桶文件清理状态（审计）。当前实现只写两值（见 cleanupTaskCloud）：
	//   - cleaned：Save=false 任务完成后 cloud 桶文件已删除（成功）；
	//   - failed：删除失败（文件仍在盘，CleanupErr 供告警；前端据此保留下载按钮）。
	// pending/skipped 为预留枚举（尚无生产者；前端把非 cleaned 一律视为「文件存在」）。
	CleanupStatus string `json:"cleanup_status,omitempty"`
	// CleanupAt 清理时间（审计）。
	CleanupAt time.Time `json:"cleanup_at"`
	// ArtifactsRemoved / ArtifactsRemovedAt 表示**产物已按保留策略清除、任务记录仍保留**。
	//
	// 语义分离（用户裁定 2026-12-01：「任务记录和产物保留期分离，过期只删除产物，记录长期可查」）：
	//   - 产物（cloud 桶文件 / 断点）按 `cloud_task_ttl`/`cloud_failed_task_ttl` 清理；
	//   - 记录（session JSON，体积极小）按 `cloud_task_record_ttl`（默认 0 = 永不删除）清理。
	// 置位后：记录仍可列表/查询（大小、校验和、来源、结果都在），但**不能**再下载/续传/仅重做转存；
	// 需要重新获取内容时用 `retry_from_url`（或重新提交同一 URL）。
	ArtifactsRemoved   bool      `json:"artifacts_removed,omitempty"`
	ArtifactsRemovedAt time.Time `json:"artifacts_removed_at"`
	// CleanupErr 清理失败原因（后续告警接入）。
	CleanupErr string `json:"cleanup_err,omitempty"`
	// Audit 是本任务执行阶段（download/transfer，以及加密卷写路径的 encrypt）的审计行，
	// 终态收口时由 executeDownload 从审计 sink 复制并经 saveTask 随任务持久化。
	// 不泄密：Row.Meta 与持久化不含原始凭据/口令/secret 明文。
	Audit []audit.Entry `json:"audit,omitempty"`

	// ExpectedChecksum / FallbackSources / SourceIndex 是「多源 + 校验闭环」状态
	// （2026-11-21）：来源可轮换，索引持久化以便重启后从下一条继续。
	ExpectedChecksum string   `json:"expected_checksum,omitempty"`
	FallbackSources  []string `json:"fallback_sources,omitempty"`
	SourceIndex      int      `json:"source_index,omitempty"`

	// Actions 是**当前可用的处理动作**（服务端计算，随列表/详情返回；不持久化）。
	// 判据（产物是否完整/是否有备选源）只有服务端知道 ⇒ 前端直接渲染，不重复推断。
	Actions []TaskActionPlan `json:"actions,omitempty"`
	// Chunks 是**分块状态**（phase/done/length），供 v2 块矩阵（一行一个 chunk、行内多小块）。
	Chunks []downloader.ChunkState `json:"chunks,omitempty"`
	// rebuildFirst 是**运行时**标记：本次执行先尝试「零尾扫描 + 定点补片」（damaged 恢复），
	// 失败/不可用再回落整份下载。不持久化（重启后由 resume 重新置位）。
	rebuildFirst bool
	// Progress 是**进度采样环形缓冲**（时间/已下/总/窗口速率/阶段），供增量进度接口与
	// v2 页面速率曲线（随任务持久化，重启后历史仍在；上限 progressSampleCap）。
	Progress []ProgressSample `json:"progress,omitempty"`
	// Diagnostics 是**持久化诊断快照**（阶段/尝试次数/失败归类/部分产物）。
	// 为什么需要（2026-11-21）：失败任务此前只留 error 文本且 1h 后即被清理 ⇒ 用户看不到
	// 任务、看不出进度、无从重试。诊断随任务持久化后，失败仍可查、可据此决定重试策略。
	Diagnostics *TaskDiagnostics `json:"diagnostics,omitempty"`

	// IntegrityStatus 是下载完整性判定结果（校验管道写入；"" = 未校验/未生效）：
	//   - verified：权威匹配（下载器 ModeAuthority）或语义校验通过；
	//   - damaged：语义校验两次一致仍异常（默认放行，文件标记损坏）。
	IntegrityStatus string `json:"integrity_status,omitempty"`
	// IntegrityMustPass 强制完整性：语义校验失败（即使两次一致）不放行，任务失败（阻断）。
	IntegrityMustPass bool `json:"integrity_must_pass,omitempty"`
	// integritySames 是「本地 checksum 一致但语义校验仍失败」的累计次数（跨 attempt 保留，
	// 判定永久损坏用）。2 次 → 不再重下（permanent）。运行时状态，不持久化。
	integritySames int
	// integrityLastChecksum 是上次校验失败 attempt 的本地 checksum（R1-C2：仅当两次
	// checksum 一致才累计 integritySames；不同 = 瞬态损坏可恢复 → 重置重试）。
	integrityLastChecksum string
	// resumeSelfOverwrite 是 ResumeTask 恢复 completed+damaged 任务时置的运行时标记
	// （E-M2 修复，不持久化）：damaged 任务重下自愈——目标卷旧损坏副本允许被本任务
	// 覆盖（W1/W3 拒绝覆写只对他人/外部存在生效，任务自愈语义）。executeDownload
	// 的转存路径读取后清除。
	resumeSelfOverwrite bool

	// 以下为 P4 租户配额（Scope）运行时状态，不持久化（json:"-"）。
	// account 是本任务在 Scope 中的配额唯一所有权（TaskAccount：reserved+committed），
	// 由 downloadSinkFactory 创建/复用（跨重试/续传保留同一 account），终态/删除时
	// releaseTaskScope 收敛为 account.Release（幂等归零）。nil = scope 未装配（仅全局账本）。
	// 不持久化：重启恢复的任务由磁盘扫描校准（Restored 语义），不再重建 account。
	account *quota.TaskAccount `json:"-"`
}

// CloudTaskGroup 表示一个云端下载任务组。
// 每个子任务仍是独立的 CloudTask（文件保存在租户 cloud 桶 <root>/<tenant>/cloud/<taskID>/ 下），
// 组只负责聚合元数据与组级操作（归档/取消/恢复）。
// Owner 与子任务一致（创建组的请求 AK 派生），组级 List/Get/Cancel/Delete 按 owner 过滤。
type CloudTaskGroup struct {
	ID          string    `json:"id"`
	Owner       string    `json:"owner,omitempty"` // 组归属（创建者 AK / API key 名；空 = 全局兼容）
	Name        string    `json:"name"`
	Status      string    `json:"status"` // downloading | completed | failed | cancelled
	TaskIDs     []string  `json:"task_ids"`
	TotalTasks  int       `json:"total_tasks"`
	Completed   int       `json:"completed"`
	Failed      int       `json:"failed"`
	Cancelled   int       `json:"cancelled"`
	Error       string    `json:"error,omitempty"`
	ArchiveFile string    `json:"archive_file,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
	ExpiresAt   time.Time `json:"expires_at"`
}

// CloudDownloadConfig 云端下载配置。
type CloudDownloadConfig struct {
	SyncThreshold int64 // 同步模式阈值（字节），默认 20 MiB
	MaxConcurrent int   // 最大并发下载数，默认 3
	// TransferConcurrency 转存并发上限（NM5：转存写卷独立限流，默认与 MaxConcurrent 同）。
	TransferConcurrency int
	MaxBatchURLs        int           // 批量/组下载单次最大 URL 数，默认 100；0 使用默认值
	TaskTTL             time.Duration // 完成任务保留时间，默认 24h
	// OnTaskFailed 是任务失败观察者（装配层注入：登记事项/告警）。nil = 不通知。
	OnTaskFailed TaskFailureObserver

	FailedTaskTTL time.Duration // 失败任务保留时间，默认 7d（2026-11-21：1h 太短，失败后无从重试）
	// RecordTTL 是**任务记录**的保留期（0 = 永不删除，默认）。与 TaskTTL/FailedTaskTTL（**产物**保留期）
	// 分离：产物到期只清文件（记录标 artifacts_removed 继续可查），记录到期才删 session JSON。
	RecordTTL       time.Duration
	AllowPrivate    bool          // 允许私有 IP 下载（仅测试用）
	DownloadTimeout time.Duration // 单次下载尝试整体超时，默认 30m；0 表示不限制
	IdleTimeout     time.Duration // 响应体读取空闲超时，默认 60s；0 表示不限制
	MaxRetries      int           // **总尝试次数**（含首次），默认 10；重试 = MaxRetries−1（runRetryLoop 为 `for attempt := range maxRetries`）
	// DiscardPartialOnTransientFailure 关闭「瞬态失败保留断点」（默认 false = 保留）。
	// 语义反转（bool 默认 false 规则）：瞬态失败（源不可达/限流/认证）**保留已下字节**，
	// 使 retry_download 真能续传；显式 true 才恢复"失败即删"的旧行为（空间优先）。
	DiscardPartialOnTransientFailure bool
	RetryDelay                       time.Duration // 重试间隔，默认 10s
	Downloader                       string        // 下载器名称，默认 "http"（配置 cloud_downloader 后生效）
	// MaxCheckMemBytes 完整性校验内存配额（ByteSize 语义；**<=0（含 0/负值/缺省）一律按
	// 默认 512 MiB**——用户裁定 2026-10-07：0 处理成默认大小，配额治理默认生效）。
	// 校验器按 Check 前估算占用排队（不足等待释放）；单文件估算超配额 → 跳过校验
	// 标记 unverified（无校验能力 ≠ 损坏，不误判 damaged）。
	MaxCheckMemBytes sizex.ByteSize
	// SkipVerify 跳过转存写后读侧校验（trusted_volume.skip_verify 接线；缺省 false =
	// 校验开启——默认可信行为）。**只关读侧校验，不关 meta 生成/桶隔离**（meta 恒生成、
	// 凭据保护恒生效；skip_verify 仅放宽读侧下载校验，极端性能场景）。
	SkipVerify bool
	// ExitDial 是下载器出站拨号函数注入（装配层构造）：nil = 默认直连。
	// 非 nil 时覆写下载器 http.Transport.DialContext（本地直连优先 → 失败回退经 mesh 出口）。
	// 领域包不依赖 mesh（R1 分层）——函数字段注入解耦，对齐 downloader 的 httpClient 注入模式。
	ExitDial func(ctx context.Context, addr string) (net.Conn, error)
}

// cloudReservePlaceholder 未知大小任务的存储占位**上界**（1 GiB）。
const cloudReservePlaceholder = int64(1024 * 1024 * 1024)

// cloudReservePlaceholderMin 是未知大小任务的占位**下限**（低于此值视为真的没空间）。
const cloudReservePlaceholderMin = int64(16 * 1024 * 1024)

// placeholderFor 返回未知大小任务的存储占位：取「上界 1 GiB」与「**当前可用空间 / 并发槽**」
// 的较小值，下限 cloudReservePlaceholderMin。
//
// 为何不能是固定 1 GiB（独立审核 P3，2026-10-18）：固定常量**既不是上界也不是紧估计** ✗ ——
// 批量/组下载（MaxBatchURLs 默认 100）创建 N 条未知大小任务时各占 1 GiB ⇒ 50 GiB 上限下
// N≥50 即把额度吃光 ⇒ **合法的中小文件下载被 507 拒**（用户可见故障），而占位本就只是估计
// （完成/失败时按磁盘真值收敛：reconcileReservedSize / stored.ReservedSize = result.Size）。
// 改为「可用空间按并发分摊」⇒ 单任务不能独占、N 条并发不耗尽额度；可用空间极小时仍由下限
// 兜住 ⇒ 真正没空间时照旧 fail-closed（507）。
func (m *CloudDownloadManager) placeholderFor() int64 {
	placeholder := cloudReservePlaceholder
	if maxBytes := m.storage.MaxBytes(); maxBytes > 0 {
		free := maxBytes - m.storage.Usage()
		slots := max(int64(m.maxConcurrent), 1)
		if share := free / slots; share < placeholder {
			placeholder = share
		}
	}
	if placeholder < cloudReservePlaceholderMin {
		placeholder = cloudReservePlaceholderMin
	}
	return placeholder
}

// ownerVisible 判定任务 owner 对请求者 owner 是否可见（多租户隔离规则，与
// syncmgr.ownerVisible 一致）：
//   - 请求者 owner 为空（管理员/未认证）→ 可见全部；
//   - 请求者 owner 非空 → 任务 owner 为空（全局/旧任务，兼容所有用户）或与请求者一致才可见。
//
// 空 owner 任务对所有人可见是刻意设计：不破坏现有未认证/单用户部署（旧任务与
// 未认证创建的任务无归属），且让空 owner 请求者承担管理员语义。
func ownerVisible(taskOwner, reqOwner string) bool {
	if reqOwner == "" {
		return true
	}
	return taskOwner == "" || taskOwner == reqOwner
}

// applyCloudConfigDefaults 为 CloudDownloadConfig 的零值字段填充默认值。
func applyCloudConfigDefaults(cfg *CloudDownloadConfig) {
	if cfg.SyncThreshold <= 0 {
		cfg.SyncThreshold = 20 * 1024 * 1024
	}
	if cfg.MaxConcurrent < 1 {
		cfg.MaxConcurrent = 3
	}
	if cfg.TransferConcurrency < 1 {
		cfg.TransferConcurrency = cfg.MaxConcurrent
	}
	if cfg.MaxBatchURLs == 0 {
		cfg.MaxBatchURLs = 100
	}
	if cfg.TaskTTL <= 0 {
		cfg.TaskTTL = 24 * time.Hour
	}
	if cfg.FailedTaskTTL <= 0 {
		// 2026-11-21 用户裁定：失败任务必须**可长期复查与重试**（此前 1h 即被清理，
		// 实测导致"任务消失、无法人工重试"）。7d 覆盖周末/隔日排查场景。
		cfg.FailedTaskTTL = 7 * 24 * time.Hour
	}
	if cfg.DownloadTimeout <= 0 {
		cfg.DownloadTimeout = 30 * time.Minute
	}
	if cfg.IdleTimeout <= 0 {
		cfg.IdleTimeout = 1 * time.Minute
	}
	if cfg.MaxRetries < 1 {
		cfg.MaxRetries = 10
	}
	if cfg.RetryDelay <= 0 {
		cfg.RetryDelay = 10 * time.Second
	}
	if cfg.Downloader == "" {
		cfg.Downloader = "http"
	}
	// MaxCheckMemBytes<=0（含 0/负值/缺省）一律按默认 512 MiB 处理（用户裁定 2026-10-07：
	// **0 处理成默认大小，保证服务默认行为安全可用**——完整性校验内存配额治理默认生效，
	// 不因缺省/显式 0 而禁用，防并发校验 OOM）。配额信号量由 newCheckMemSem 构造，
	// 永不因配置缺省而 nil（nil 仅防御性保留：直接构造 manager 时）。
	if cfg.MaxCheckMemBytes <= 0 {
		cfg.MaxCheckMemBytes = sizex.ByteSize(512) * (1 << 20) // 默认 512 MiB（ByteSize 语义）
	}
}

// TenantResolver 按 owner 返回租户（空 owner → anonymous；非法 owner 或存储根不可用返回 nil）。
// 与 Handlers.tenantFor 同签名，RegisterRoutes 装配时直接传 h.tenantFor。
type TenantResolver func(owner string) *storage.Tenant

// ChecksumResolver 按 owner 返回 per-tenant checksum 存储（不可用返回 nil）。
// 与 Handlers.checksumStoreFor 同签名，RegisterRoutes 装配时直接传 h.checksumStoreFor。
// 2026-09 F2a：返回类型放宽为 checksum.ChecksumStoreIface（StateStore 适配器或本地
// JSON 实现），领域包（pkg/cloud）只消费接口方法，不依赖具体类型。
type ChecksumResolver func(owner string) checksum.ChecksumStoreIface

// QuotaResolver 按 owner 返回租户配额 Scope（未装配返回 nil）。
// 与 Handlers.quotaFor 同签名，RegisterRoutes 装配时直接传 h.quotaFor。
type QuotaResolver func(owner string) *quota.Scope

// StorageManager 是云下载域需要的**容量核算**能力（消费者定义接口）。
//
// 为什么是接口而不是直接 import `pkg/storage/capacity`：门禁 R2（子包可见性）规定
// `pkg/storage/capacity` 只允许 `pkg/storage` 子树与装配层导入——本包是**另一个领域**，
// 不得直接依赖它。装配层的适配器（pkg/server 的 cloudStorageManager）把类别固定为
// `capacity.CategoryCloud` 后注入，领域侧只表达「云下载桶的预留/归还」。
type StorageManager interface {
	TryReserveCloud(size int64) error
	ReleaseCloud(size int64)
	Usage() int64
	MaxBytes() int64
}

type CloudDownloadManager struct {
	// recovered 是 RecoverAll 的幂等守卫（M3 统一恢复协调器；重复调用不得重复挂载任务）。
	recovered atomic.Bool

	tasks map[string]*CloudTask
	mu    sync.RWMutex
	// maxConcurrent 是下载并发上限（构造时从配置固化）：placeholderFor 用它把**未知大小任务**的
	// 占位按「可用空间 / 并发槽」分摊（避免固定 1 GiB 占位在批量创建时吃光额度 ⇒ 虚假 507）。
	maxConcurrent    int
	uploadsDir       string
	tenantFor        TenantResolver   // 按任务 owner 解析租户（空 owner → anonymous）
	checksumStoreFor ChecksumResolver // 按任务 owner 解析 per-tenant checksum 存储
	quotaFor         QuotaResolver    // 按任务 owner 解析租户配额 Scope（nil = 未装配，仅全局账本）
	listTenants      func() []string  // 返回全部租户名（恢复扫描；磁盘扫描，非内存缓存）
	storage          StorageManager
	logger           *slog.Logger
	semaphore        chan struct{}
	// transferSem 转存并发限流（NM5）：转存写卷独立于下载槽（下载完成后转存不占
	// MaxConcurrent 槽阻塞后续下载），自身有界防风暴（容量 TransferConcurrency）。
	transferSem chan struct{}
	config      *CloudDownloadConfig
	dl          downloader.Downloader
	// transferFSFor 解析转存目标卷 (FS, scheme, shared)（编排层注入；nil = 转存不可用）。
	// 远程性不在此返回（由 FS 自述 syncpkg.LocalVolume，transfer.go 查询）。
	transferFSFor func(volume string) (syncpkg.FS, string)
	// volumeFor 解析转存目标卷的 volume.Volume（供 ResolveLocation 键空间计算）。
	// 装配层注入 vs.ByName；nil = 转存不可用（与 transferFSFor 同门）。
	volumeFor func(volume string) (volume.Volume, bool)
	// targetScopeFor 解析转存产物所在的 owner 配额 Scope（见 CloudManagerOptions 同名选项）。
	targetScopeFor func(owner, userBucketRel string) *quota.Scope
	// recordBypassWrite 登记旁路写产物的**派生状态**（checksum 台账 + 搜索索引）——转存
	// 产物直接写目标卷 user 桶（不经 pkg/files 写内核）⇒ 不登记则 list 条目缺失 /
	// checksum 空（R16 缺陷族）。装配层注入 files.Service.RecordBypassWrite；nil = 跳过。
	recordBypassWrite func(owner, rel string, size int64, checksum, volume string, root *storage.Root)
	// volumePoolChargeFor 解析转存目标**本地卷**的卷级容量池（R16 P1：本地卷 rootfs 无
	// CapacityFS，卷池权威在路由层 Pool；装配层注入 h.volSet.Pool）。nil = 不结算本地卷
	// 卷池（零回归）。外部卷不经此（CapacityFS 层已记）。
	volumePoolChargeFor func(volName string) *quota.Pool
	// targetPhysChargeFor 测量转存目标对象的记账字节（与删除侧同一测量函数；见同名选项）。
	targetPhysChargeFor func(volume, owner, remotePath string) (int64, bool)
	// stagingQuotaFor 返回 owner 的本地 staging 配额钩子（装配层注入；nil = 无独立
	// staging 配额，转存不包 gate——零回归）。
	stagingQuotaFor func(owner string) syncpkg.StagingQuotaTracker
	// targetWriteLock 是 per-(owner,rel) 写锁获取钩子（装配层注入；nil = 不加锁）。
	targetWriteLock func(owner, rel string) (release func(), ok bool)
	// integrityLookup 按文件名分发完整性校验器（装配层注入 integrity.Lookup 代理；
	// nil = 无校验器，语义校验跳过视为通过——Review Focus 1）。
	integrityLookup func(name string) integrity.Checker
	// removeFile 是任务产物删除的单次尝试实现（nil = os.Remove 默认）。**测试注入
	// opt（2026-10-07 用户裁定：绝对禁止测试依赖全局函数——包级 seam 可被并发替换/恢复
	// 制造 race）**：结构体内部变量，只能在**创建时**注入，运行期不可变（无外部修改行为）。
	// 测试用 newCloudTestManager 等构造点注入本地实现模拟删除失败/钉住时序。
	removeFile func(string) error
	// checkMemSem 完整性校验内存配额信号量（Weighted，按 Check 前估算字节排队等待释放；
	// nil = 配额禁用。单文件估算超配额 → 跳过校验标记 unverified，不误判 damaged）。
	checkMemSem *semaphore.Weighted
	// checkMemMax 校验内存配额总预算（构造时快照 cfg.MaxCheckMemBytes；Weighted 无 size 查询）。
	checkMemMax int64
	// registry 是下载器注册表（自动发现用）；nil = 默认 DefaultRegistry。
	// 测试可注入本地 NewRegistry 避免全局注册表竞态。
	registry    *downloader.Registry
	cancelFuncs map[string]context.CancelFunc // 任务取消函数
	running     map[string]bool               // 任务是否有执行中的下载 goroutine（含排队）
	// runningDone 是「running 清除」的事件通知：taskID → 关闭即表示 goroutine 已退出。
	// waitTaskStopped 用它做**事件等待**（而非 100ms 轮询 + 墙钟上限）——CI 低配 runner 上
	// 轮询粒度会把「退出耗时」放大成误判（flake）。`running[id]=true` 时创建、清除时 close+删。
	runningDone map[string]chan struct{}
	metrics     *CloudMetrics

	// 批量持久化进度更新
	dirtyTasks  map[string]struct{}
	dirtyMu     sync.Mutex
	flushNow    chan struct{}
	stopFlush   chan struct{}
	stopCleanup chan struct{} // 停止 cleanupExpired 后台 goroutine
	// 失败观察者（装配层后置注入；见 task_failure_observer.go）。
	failureMu       sync.RWMutex
	failureObserver TaskFailureObserver
	wg              sync.WaitGroup // 追踪所有执行中的 goroutine
	closeOnce       sync.Once      // 确保 Close 只执行一次

	// TaskGroup 支持
	groups  map[string]*CloudTaskGroup
	groupMu sync.RWMutex
	// groupSaveMu 串行化组持久化：saveGroup 的 marshal 与 write 必须原子（相对彼此），
	// 否则一个持有旧快照的保存可能在更新保存之后落盘，导致重启恢复出陈旧组状态
	// （Completed/Status 回退，TestCloudDownloadManager_GroupLifecycleAndPersistence 偶发 flake）。
	groupSaveMu sync.Mutex
}

// CloudMetrics 云端下载 Prometheus 指标。
type CloudMetrics struct {
	TasksCreated    atomic.Int64 // 创建的任务总数
	TasksCompleted  atomic.Int64 // 完成的任务数
	TasksFailed     atomic.Int64 // 失败的任务数
	TasksCancelled  atomic.Int64 // 取消的任务数
	TasksRetried    atomic.Int64 // 重试的任务数
	BytesDownloaded atomic.Int64 // 云端下载总字节数
	// RecoverySkipped 是启动恢复时**读不出/解析不了**而被跳过的任务数（评审 R14 NEW-2：
	// 此前仅 Warn 跳过，不计入任何指标 ⇒ 「重启续传看起来全部成功」）。
	RecoverySkipped atomic.Int64
	ActiveDownloads atomic.Int64 // 当前活跃下载数
	// 转存（transfer）指标：下载后转存到目标卷的次数/失败（含目标卷异常、文件异常）。
	TransfersSucceeded   atomic.Int64 // 转存成功次数
	TransfersFailed      atomic.Int64 // 转存失败次数（重试耗尽终止）
	TransferTargetErrors atomic.Int64 // 目标卷异常次数（转存层写失败；告警接入点）
	TransferFileErrors   atomic.Int64 // 文件内容异常次数（两次校验和一致仍转存失败）
	// TaskActions 是人工处理动作计数（按 action + result 分标签；用户 2026-11-26）。
	// 用互斥表而非固定字段：动作集合会演进，标签化才能观察"用户最常用哪种处理"。
	TaskActions TaskActionCounters
}

// TaskActionCounters 是「动作 → 结果 → 次数」的并发安全计数表。
type TaskActionCounters struct {
	mu   sync.Mutex
	byID map[string]int64
}

// Inc 记一次动作（action ∈ retry_download/...，result ∈ success/error）。
func (c *TaskActionCounters) Inc(action, result string) {
	if action == "" {
		return
	}
	c.mu.Lock()
	if c.byID == nil {
		c.byID = map[string]int64{}
	}
	c.byID[action+"|"+result]++
	c.mu.Unlock()
}

// Snapshot 返回副本（key = "action|result"），供指标渲染。
func (c *TaskActionCounters) Snapshot() map[string]int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string]int64, len(c.byID))
	maps.Copy(out, c.byID)
	return out
}

// recoveryGuard 包装一个需要 panic recovery 的 goroutine 循环函数。
// 当 fn 发生 panic 时，记录日志并重新启动（除非 stopCh 已关闭）。
func recoveryGuard(name string, logger *slog.Logger, wg *sync.WaitGroup, stopCh <-chan struct{}, fn func()) {
	defer func() {
		if r := recover(); r != nil {
			logger.Error("goroutine panicked, restarting", "name", name, "panic", r)
			select {
			case <-stopCh:
				return
			case <-time.After(10 * time.Second):
			}
			wg.Go(func() {
				recoveryGuard(name, logger, wg, stopCh, fn)
			})
		}
	}()
	fn()
}

// CloudManagerOptions 是 NewCloudDownloadManager 的装配参数（S107：8 参数 → 结构体）。
// 除 Config 外均可省略（对应 resolver 为 nil 时回退为不可用，写路径 fail-closed）。
type CloudManagerOptions struct {
	// DeferRecovery 为 true 时**构造期不执行**任务恢复，改由统一恢复协调器
	// （pkg/recovery legacy 注册）在启动恢复阶段调用 RecoverAll 触发（M3）。
	// 默认 false ⇒ 构造期恢复（既有行为，零变更）。
	DeferRecovery bool

	UploadsDir       string
	Storage          StorageManager
	TenantFor        TenantResolver
	ChecksumStoreFor ChecksumResolver
	ListTenants      func() []string
	Logger           *slog.Logger
	Config           *CloudDownloadConfig
	QuotaFor         []QuotaResolver
	// TransferFSFor 解析转存目标卷的 (FS 视图, 协议 scheme)。scheme 用于生成可被
	// ResolveURL 解析的转存 URL。**注意**：历史第三个返回值「是否共享」已删除（m5，第 7 轮
	// MINOR）——共享卷的 owner 前缀隔离现由 `volume.ResolveLocation` 唯一入口承担，
	// 该值在转存路径上从未被消费（死值）。
	TransferFSFor func(volume string) (syncpkg.FS, string)
	// StagingQuotaFor 返回 owner 的本地 staging 配额钩子（用户裁定 2026-10-10：外部卷
	// 转存写本地暂存统一过独立 staging 配额——防本地磁盘打满；转存目标 FS 未实现
	// StagingQuotaExempt/StagingQuotaCapable 时包 StagingQuotaGateFS 强制预留）。
	// nil = 无独立 staging 配额（零回归，不包 gate）。装配层注入（pkg/server 实现）。
	StagingQuotaFor func(owner string) syncpkg.StagingQuotaTracker
	// TargetWriteLock 返回 owner+rel 的**文件级写锁**（与 HTTP 上传/删除/改名/DAV/S3
	// 共用同一键空间；装配层注入 filesRuntime.Acquire 语义）。转存不经 pkg/files 写路径，
	// 若无此锁，与其它写面同 rel 并发写会产出「主文件与 sidecar 错位」的固化状态
	// （远端卷写后回读交叉校验被跳过 → 读侧逐分块校验恒失配、永久 fail-closed）。
	// nil = 不加锁（零回归：单写面装配不受影响）。
	TargetWriteLock func(owner, rel string) (release func(), ok bool)
	// VolumeFor 解析转存目标卷的 volume.Volume（用于 ResolveLocation 键空间计算——
	// 权限门/路径安全/共享前缀由 volume 唯一入口承担）。装配层注入 vs.ByName；
	// nil = 转存不可用（与 TransferFSFor 同门）。
	VolumeFor func(volume string) (volume.Volume, bool)
	// RecordBypassWrite 登记转存产物的派生状态（checksum 台账 + 搜索索引）：转存写目标卷
	// user 桶不经写内核 ⇒ 不登记则 list 缺条目 / checksum 空（R16）。装配层注入
	// `h.fileService().RecordBypassWrite`；nil = 跳过（零回归）。
	RecordBypassWrite func(owner, rel string, size int64, checksum, volume string, root *storage.Root)
	// VolumePoolChargeFor 返回转存目标**本地卷**的卷级容量池（R16 P1 修复②/③）：
	// 本地卷 rootfs 无 ReserveSpace/CapacityFS ⇒ 卷池漏记 + 删除幻影释放。装配层注入
	// `h.volSet.Pool`；nil = 不结算（零回归）。**只对本地卷**生效（外部卷 CapacityFS 已记，
	// 双记会重复占用）。
	VolumePoolChargeFor func(volName string) *quota.Pool
	// TargetQuotaScopeFor 返回转存**产物所在**的 owner 配额 Scope：键空间为「用户桶相对路径」
	// （`user/<rel>`，与 HTTP 上传路由的预留/结算、删除侧的释放是**同一个解析器**——装配层
	// 注入 Handlers.quotaScopeFor / files.Runtime.ScopeFor）。转存写成功后按它结算（见
	// transfer.go 的 settleTransferCharge）：否则删除该产物时 `releaseExternalDeleteQuota`
	// 会做「未曾提交的释放」（幻影释放 ⇒ 扣同账本其它占用 ⇒ 少计/过度准入）。nil = 不结算
	// （零回归：未装配配额的部署无 Scope 可结算）。
	TargetQuotaScopeFor func(owner, userBucketRel string) *quota.Scope
	// TargetPhysChargeFor 返回转存目标对象的**记账字节**（物理足迹优先，与删除侧
	// `files.physChargeFor` 同一测量函数；装配层注入 filesPhysFootprinter.PhysFootprint）。
	// nil / ok=false ⇒ 回落目标卷 Stat 大小（与删除侧 ExternalStat 回落同义）。
	// **必须与释放侧同源**：写入侧按逻辑字节记、释放侧按物理字节放会让账本恒偏。
	TargetPhysChargeFor func(volume, owner, remotePath string) (int64, bool)
	// IntegrityLookup 按文件名分发完整性校验器（integrity.Lookup 代理）。
	// nil = 无校验器（语义校验跳过视为通过——Review Focus 1：未装配不误报 damaged）。
	IntegrityLookup func(name string) integrity.Checker
	// RemoveFile 是任务产物删除的单次尝试实现（nil = os.Remove 默认）。**测试注入
	// opt（2026-10-07 用户裁定：禁止测试依赖全局函数/并发修改包级 seam）**：构造时
	// 注入结构体内部变量，运行期不可变。生产装配不传（零回归）。
	RemoveFile func(string) error
}

// NewCloudDownloadManager 创建云端下载管理器。
//
// 迁移后云任务文件与状态按任务 owner 落租户桶：
//   - 任务文件 → tenantFor(owner).Root() 下 cloud 桶（<root>/<tenant>/cloud/<taskID>/<file>）
//   - 任务状态 → meta/cloud 桶（<root>/<tenant>/meta/cloud/<taskID>.json）
//   - 组状态 → meta/cloud/groups（<root>/<tenant>/meta/cloud/groups/<gid>.json）
//
// tenantFor/checksumStoreFor/listTenants 由 RegisterRoutes 装配传入（h.tenantFor /
// h.checksumStoreFor / h.listTenantIDs）；任一为 nil 时回退为不可用（写路径 fail-closed，
// 不 panic）。空 owner 任务落 anonymous 租户。
func NewCloudDownloadManager(opts CloudManagerOptions) *CloudDownloadManager {
	uploadsDir := opts.UploadsDir
	sm := opts.Storage
	tenantFor := opts.TenantFor
	checksumStoreFor := opts.ChecksumStoreFor
	listTenants := opts.ListTenants
	logger := opts.Logger
	cfg := opts.Config
	quotaFor := opts.QuotaFor

	if tenantFor == nil {
		tenantFor = func(string) *storage.Tenant { return nil }
	}
	if checksumStoreFor == nil {
		checksumStoreFor = func(string) checksum.ChecksumStoreIface { return nil }
	}
	if listTenants == nil {
		listTenants = func() []string { return nil }
	}
	var qf QuotaResolver
	if len(quotaFor) > 0 {
		qf = quotaFor[0]
	}

	// 零值字段填充默认值（超时/重试等必须在这里生效，不依赖调用方接线）
	applyCloudConfigDefaults(cfg)

	mgr := &CloudDownloadManager{
		tasks:               make(map[string]*CloudTask),
		uploadsDir:          uploadsDir,
		tenantFor:           tenantFor,
		checksumStoreFor:    checksumStoreFor,
		quotaFor:            qf,
		listTenants:         listTenants,
		storage:             sm,
		logger:              slogutil.Default(logger),
		semaphore:           make(chan struct{}, cfg.MaxConcurrent),
		transferSem:         make(chan struct{}, cfg.TransferConcurrency),
		checkMemSem:         newCheckMemSem(int64(cfg.MaxCheckMemBytes)),
		checkMemMax:         int64(cfg.MaxCheckMemBytes),
		config:              cfg,
		dl:                  newDefaultDownloader(cfg),
		transferFSFor:       opts.TransferFSFor,
		volumeFor:           opts.VolumeFor,
		stagingQuotaFor:     opts.StagingQuotaFor,
		targetWriteLock:     opts.TargetWriteLock,
		maxConcurrent:       cfg.MaxConcurrent,
		targetScopeFor:      opts.TargetQuotaScopeFor,
		volumePoolChargeFor: opts.VolumePoolChargeFor,
		recordBypassWrite:   opts.RecordBypassWrite,
		targetPhysChargeFor: opts.TargetPhysChargeFor,
		integrityLookup:     opts.IntegrityLookup,
		removeFile:          opts.RemoveFile, // 测试注入 opt；nil = 默认 os.Remove
		cancelFuncs:         make(map[string]context.CancelFunc),
		running:             make(map[string]bool),
		runningDone:         make(map[string]chan struct{}),
		metrics:             &CloudMetrics{},
		recovered:           atomic.Bool{}, // M3：RecoverAll 幂等守卫
		dirtyTasks:          make(map[string]struct{}),
		flushNow:            make(chan struct{}, 1),
		stopFlush:           make(chan struct{}),
		stopCleanup:         make(chan struct{}),
		groups:              make(map[string]*CloudTaskGroup),
	}

	mgr.logger.Info("cloud download manager initialized",
		"max_concurrent", cfg.MaxConcurrent,
		"max_batch_urls", cfg.MaxBatchURLs,
		"sync_threshold", cfg.SyncThreshold,
		"task_ttl", cfg.TaskTTL,
		"failed_task_ttl", cfg.FailedTaskTTL,
		"download_timeout", cfg.DownloadTimeout,
		"idle_timeout", cfg.IdleTimeout,
		"max_retries", cfg.MaxRetries,
		"retry_delay", cfg.RetryDelay,
	)

	// 允许私有 IP 时跳过 SSRF 后验证（仅测试用）
	// 注意：必须创建副本而非修改共享注册表的下载器，避免 data race
	if hd, ok := mgr.dl.(*downloader.HTTPDownloader); ok {
		clone := *hd
		if cfg.AllowPrivate {
			clone.ValidateURLAfterDo = nil
		}
		if cfg.DownloadTimeout > 0 {
			clone.Timeout = cfg.DownloadTimeout
		}
		if cfg.IdleTimeout > 0 {
			clone.IdleTimeout = cfg.IdleTimeout
		}
		if cfg.ExitDial != nil {
			clone.SetDialContext(cfg.ExitDial)
		}
		mgr.dl = &clone
	}

	// 恢复持久化的任务与任务组。
	// 顺序不能倒：recoverGroups 会按 m.tasks 修剪组内已不存在的任务引用，故必须先恢复任务；
	// 而孤儿 pending 所属的组记录要到 recoverGroups 之后才在内存里，故组状态刷新只能放在其后
	// （否则 UpdateGroupStatus 会因组不存在而空转，Web UI 会一直看到 downloading）。
	// M3：抽成 RecoverAll（唯一入口，幂等）。默认构造期即执行（零行为变更 ✓）；
	// 装配层置 DeferRecovery=true 时改由统一恢复协调器触发。
	if !opts.DeferRecovery {
		mgr.recoverOnConstruct()
	}

	// 启动过期任务清理 (wg 跟踪)
	mgr.wg.Go(func() {
		recoveryGuard("cleanupExpired", mgr.logger, &mgr.wg, mgr.stopCleanup, mgr.cleanupExpired)
	})

	// 启动批量持久化 goroutine (wg 跟踪)
	mgr.wg.Go(func() {
		recoveryGuard("flushLoop", mgr.logger, &mgr.wg, mgr.stopFlush, mgr.flushLoop)
	})

	return mgr
}

// recoverOnConstruct 是构造期的默认恢复调用（M3：真正实现在 RecoverAll；此处只负责告警）。
// 拆成 helper 只为把 NewCloudDownloadManager 的认知复杂度留在门禁阈值内。
func (mgr *CloudDownloadManager) recoverOnConstruct() {
	if _, err := mgr.RecoverAll(context.Background()); err != nil {
		mgr.logger.Warn("cloud download recovery failed", "error", err)
	}
}

// cloudDirFor 返回 owner 租户 cloud 桶的绝对路径（<root>/<tenant>/cloud）。
// 租户不可用（非法 owner / 存储根未装配）时返回 ""。
// CloudDirFor 返回 owner 租户的云任务根目录（`<租户根>/cloud`）。租户不可用（非法 owner /
// 存储根未装配）时返回 ""。**布局是领域契约**：任务文件落 `<CloudDirFor>/<taskID>/<filename>`
// （存档路径 pkg/server/cloud_archive_handler.go 亦按此布局经 FeatureRel 取文件）。
//
// 导出理由：装配层（含其测试）需要按该布局断言磁盘状态；把它留在包内会迫使调用方**复制**
// 一份布局知识（第二事实源）。
// UploadsDir 返回本管理器装配时的存储根（任务目录均在其租户子目录之下）。
// 供装配层与其测试定位落盘产物（导出理由同 CloudDirFor）。
func (m *CloudDownloadManager) UploadsDir() string { return m.uploadsDir }

func (m *CloudDownloadManager) CloudDirFor(owner string) string {
	tnt := m.tenantFor(owner)
	if tnt == nil {
		return ""
	}
	abs, _ := tnt.Root().Abs("cloud")
	return abs
}

// cloudStateRootFor 返回 owner 租户状态目录（meta/cloud）所在的 Root；租户不可用 → nil。
// 状态 JSON 一律经该 Root 读写（卷自己的语义：加密卷由卷加密、封印区间写入恒拒），
// 见 manager_persist.go 的 cloudStateRel。
func (m *CloudDownloadManager) cloudStateRootFor(owner string) *storage.Root {
	tnt := m.tenantFor(owner)
	if tnt == nil {
		return nil
	}
	return tnt.Root()
}

// persistDirFor 返回 owner 租户云任务状态目录（<root>/<tenant>/meta/cloud）。
// 租户不可用时返回 ""。
// PersistDirFor 返回 owner 租户的云任务**状态**目录（`<租户根>/meta/cloud`），
// 任务状态落 `<PersistDirFor>/<taskID>.json`、组状态落 `<PersistDirFor>/groups/<groupID>.json`。
// 导出理由同 CloudDirFor（装配层测试需按布局断言/构造磁盘状态）。**仅供布局断言/排查**：
// 状态 I/O 一律经 cloudStateRootFor（加密卷由卷加密、封印区间写入恒拒）。
func (m *CloudDownloadManager) PersistDirFor(owner string) string {
	tnt := m.tenantFor(owner)
	if tnt == nil {
		return ""
	}
	abs, _ := tnt.Root().Abs("meta/cloud")
	return abs
}

// taskDirFor 返回 owner 租户下任务文件目录（<root>/<tenant>/cloud/<taskID>）。
// 租户不可用时返回 ""。
// TaskDirFor 返回 owner 租户下某任务的落盘目录（`<CloudDirFor>/<taskID>`）。
func (m *CloudDownloadManager) TaskDirFor(owner, taskID string) string {
	base := m.CloudDirFor(owner)
	if base == "" {
		return ""
	}
	return filepath.Join(base, taskID)
}

// removeTaskDir 尽力删除 owner 租户下任务文件目录（租户不可用时为空操作）。
// removeTaskDir 删除任务目录；返回错误供调用方做「删除确认后再归还」（os.RemoveAll 对不存在的
// 路径返回 nil ⇒ nil 即"确认消失"）。独立复审 P2，2026-10-18：此前恒忽略错误。
func (m *CloudDownloadManager) removeTaskDir(owner, taskID string) error {
	dir := m.TaskDirFor(owner, taskID)
	if dir == "" {
		return nil
	}
	return os.RemoveAll(dir)
}

// removeTaskDirWithRetry 删除任务文件目录，并对瞬时占用做有界重试（见 removeWithRetry）。
// 返回最终错误（目录不存在/租户不可用视为成功）：调用方可据此判断「清理未完成」是否
// 需要对用户可观（并入 task.Error）。
func (m *CloudDownloadManager) removeTaskDirWithRetry(owner, taskID string) error {
	dir := m.TaskDirFor(owner, taskID)
	if dir == "" {
		return nil
	}
	return removeWithRetry(func() error { return os.RemoveAll(dir) })
}

// quotaScope 返回 owner 的租户配额 Scope（未装配 quotaFor 时返回 nil）。
func (m *CloudDownloadManager) quotaScope(owner string) *quota.Scope {
	if m.quotaFor == nil {
		return nil
	}
	return m.quotaFor(owner)
}

// quotaSinkAdapter 把 *quota.TaskAccount 适配为 downloader.QuotaSink（任务 7 收敛）。
// 写盘字节经下载器直接进 account（边写边记 + 自动补留）：
//   - Finish(true, oldSize)：释放未用 reserve + 覆盖写 ReleaseUsage(oldSize)；
//   - Finish(false, _)：只释放未用 reserve（保留已 commit 供续传，语义同前）。
type quotaSinkAdapter struct {
	acc   *quota.TaskAccount
	scope *quota.Scope
	w     io.Writer // 底层写盘目标（下载器传入；CommitUp 记账后写盘，与旧 QuotaWriter.Write 同构）
}

func (a *quotaSinkAdapter) Write(p []byte) (int, error) {
	if err := a.acc.CommitUp(int64(len(p))); err != nil {
		return 0, err
	}
	return a.w.Write(p)
}

// Committed 委托 account 的已确认占用（测试与对账用）。
func (a *quotaSinkAdapter) Committed() int64 { return a.acc.Committed() }

// Finish 语义（对齐"下载失败保留 .partial 供续传"）：
//   - success=true：完成——释放未用 reserve（ReleaseReserve）+ 覆盖写 ReleaseUsage(oldSize)；
//   - success=false：失败/写超——只释放未用 reserve（ReleaseReserve），**保留已 commit 字节
//     继续占账**（.partial 在磁盘上，供 ResumeTask 续传复用；cancel/delete 时由
//     releaseTaskScope 收敛的 account.Release 回拨）。
func (a *quotaSinkAdapter) Finish(success bool, oldSize int64) {
	if success {
		a.acc.ReleaseReserve()
		// **必须走 account 的 ReleaseCommitted**（独立复审 P1，2026-10-18）：旧实现只
		// `a.scope.ReleaseUsage(oldSize)` ⇒ 只回拨 bucket，**不减 acc.committed** ⇒ 账户与 Scope
		// 分叉（账户恒大于磁盘足迹）。后果：`discardTaskOutputForRedownload` 用账户作「唯一权威」
		// 回拨时会**多释放**（ReleaseCommittedUp 只钳本层 committed，层内无归属）⇒ 吃掉同桶
		// 邻居的份额（邻居欠计 ⇒ 短时可越 owner/卷配额，fail-open）。ReleaseCommitted 幂等、
		// 钳上界，并**同时**回拨 Scope ⇒ 一处收敛、两账同源。
		a.acc.ReleaseCommitted(oldSize)
	} else {
		a.acc.ReleaseReserve()
	}
}

// newDefaultDownloader 返回配置指定的默认下载器（m.dl 兜底）。
// 与旧 `downloader.NewFromConfig(cfg.Downloader)` 的区别：**不依赖注册表 Active() 回退**。
// 原因：注册表 Active() 返回最高优先级插件——若 pikpak 等外部下载器已注册（Priority>0），
// `NewFromConfig("http")` 查不到名为 "http" 的注册条目时回退 Active()，会**返回 pikpak**，
// 使默认下载器被插件劫持（SSRF/超时/出口拨号 clone 配置全部丢失，普通 URL 也走 pikpak
// 而 parseShareID 失败）。默认下载器语义必须稳定为内置 HTTP。
func newDefaultDownloader(cfg *CloudDownloadConfig) downloader.Downloader {
	name := cfg.Downloader
	if name == "" || name == "http" {
		return downloader.NewHTTPDownloader()
	}
	// 显式配置非 http 名称（如未来注册的其它下载器）：按名取。
	if d, ok := downloader.DefaultRegistry.Get(name); ok {
		return d
	}
	return downloader.NewHTTPDownloader()
}

// downloaderFor 按 URL 自动发现下载器：注册表里 Supports(url) 的非默认插件
// （如 pikpak 匹配 mypikpak.com/s/ 分享 URL）命中时返回；否则回落配置默认
// 下载器 m.dl。
//
// 关键：内置 HTTPDownloader（名字 "http"）**不参与自动发现**——它是注册表兜底，
// 且 manager 构造时已 clone 注入 AllowPrivate/超时/出口拨号配置（m.dl）；直接
// 用注册表原始实例会丢失这些配置（SSRF 私有 IP 拦截等行为回归）。
func (m *CloudDownloadManager) downloaderFor(url string) downloader.Downloader {
	reg := m.registry
	if reg == nil {
		reg = downloader.DefaultRegistry
	}
	for _, name := range reg.Names() {
		if name == "http" {
			continue // 内置 HTTP 回落 m.dl（已 clone 配置）
		}
		d, ok := reg.Get(name)
		if !ok {
			continue
		}
		if d.Supports(url) {
			return d
		}
	}
	return m.dl
}

// downloadSinkFactory 返回把写盘目标包装为 QuotaWriter 的 SinkFactory（每次写盘会话调用）。
// scope 为 nil（未装配）时返回 nil factory（直写，仅全局 storageMgr 账本）。
// 复用 task.account（首次会话 NewTaskAccount 预留，续传/重试保留同一 account）：
//   - 跨重试/续传不重复预留（防双计）；RunResult 完成后 account 已结算（committed/reserved=0），
//     再次 New 仅当 task.account==nil 且 scope 可用——重启恢复的任务 account==nil 且 Restored
//     由磁盘扫描校准，不重建。
func (m *CloudDownloadManager) downloadSinkFactory(task *CloudTask) downloader.SinkFactory {
	scope := m.quotaScope(task.Owner)
	if scope == nil {
		return nil
	}
	return func(w io.Writer, contentLength int64, resume bool) (downloader.QuotaSink, error) {
		// task.account 是被下载 goroutine 独占的使用者（创建/CommitUp/ReleaseReserve 均在
		// 下载执行 goroutine 内调用本闭包），但 SnapshotTask/ListTasks 的浅拷贝会以指针形式
		// 把 task.account 暴露给锁外读者 → 拷贝端置 nil 后，此处读写与下载 goroutine 串行即可
		// 无 race（同一 goroutine，无并发）。防御：仍持 m.mu 保护，防止未来下载路径
		// 分裂成多 goroutine（如 retry 重入）时引入竞态。
		m.mu.Lock()
		defer m.mu.Unlock()
		if task.account == nil {
			var estimate int64
			if contentLength > 0 {
				estimate = contentLength
			}
			// estimate<=0 → NewTaskAccount 内部占位 1 GiB。
			acc, err := quota.NewTaskAccount(scope, estimate)
			if err != nil {
				return nil, err
			}
			task.account = acc
			return &quotaSinkAdapter{acc: acc, scope: scope, w: w}, nil
		}
		// 续传/重试：复用同一 account（保留已 commit 用于增量补预留）。
		return &quotaSinkAdapter{acc: task.account, scope: scope, w: w}, nil
	}
}

// releaseTaskScope 释放任务在租户 Scope 中的全部占用（取消/删除/放弃路径）：
//   - account.Release()：幂等回拨 committed + reserved（TaskAccount 统一所有权，
//     见 pkg/quota/task_account.go）；归零后置 nil（防二次释放）。
//   - 下载中 account 边写边记的 committed 一并回拨（防取消时 Scope 虚高）；
//   - 未用 reserve 由 account.Release 内部 releaseUp 归还（不再单独 ReleaseReserve——
//     避免与 Release 叠加双释放）。
//
// 幂等：复调/任务无占用/Scope 未装配均为空操作（account nil 直接跳过）。
//
// 前置条件（审计 F5，2026-09-16）：**桶的 committed 可能低于本任务账本**——周期 reconcile 的
// 「读 Usage() → Adjust」两拍非原子（pkg/server/quota_reconcile.go 自陈），若读取后被并发
// commitUp 夹在中间，桶会被压到低于任务账本；而 QW 的 `reserved` 只在两个窗口为 0：
// ①「estimate 恰好用尽、下一次 Write 尚未补留」（pkg/quota/quota_writer.go 的 Write 先补留后入账）；
// ② `Finish` 之后（预留已全部结算，`reserved` 恒 0）——② 无害（此时磁盘==账本，reconcile 的
// Adjust 净差为 0）。⇒ reconcile 的 `Reserved()>0` 跳过保护**并非绝对覆盖**。
// 此时本函数按任务账本释放即属**超额释放**：#302 之后 releaseCommittedUp / adjustUp 只传播
// **本层实际扣减量**，即只保证「**不多扣**」——若本层同时还持有**其它任务**的字节，清零会连它们
// 一起清，并向父层传播**等量**扣减（这是维持「祖先 ≥ 其子树之和」所必需的）⇒ 祖先**会**按本层
// 实际扣减量同步下降，但**绝不被超额扣减**；残留影响是「本层 + 祖先少计，直到下次扫描自愈」
// （fail-closed，可接受）。
// 若要根治需在 pkg/server 侧把两拍改为单锁原子写（如给 Pool 加 SetCommittedTo(n)）——
// 超出本包边界，已作为后续项登记。
func (m *CloudDownloadManager) releaseTaskScope(task *CloudTask) {
	if task.account != nil {
		task.account.Release() // 幂等：回拨 committed + reserved，归零后空操作
		task.account = nil
	}
	task.ReservedSize = 0 // 释放后归零防二次释放（storageMgr 侧由调用方另行处理）
}

// releaseAbandonedTaskScope 在下载 goroutine 退出时释放「已放弃」任务的租户配额占用。
//
// 存在的理由（不变量：**goroutine 已停止 ⇒ 配额已归零**）：取消/删除时下载 goroutine
// 可能仍在写盘并 commit 字节，此时提前释放会被后续 commit 抬回（账本泄漏，CI run
// 34941359725 的 `cancel 后 cloud 桶 Usage()=200 want 0`）。故运行中的任务一律把释放
// 推迟到本 goroutine 退出（此时不可能再有 commit），由本函数统一回拨；releaseTaskScope
// 幂等，重复调用释放 0。
//
// 判据（T3 收敛）：释放条件 = `m.running[taskID]` 已清 ∧ 任务已放弃（不在 m.tasks 或
// Status==cancelled）。running 是唯一「还有 goroutine 可能 commit」的依据；已退即释放。
//   - cancelled / 已删除：放弃，释放；
//   - failed 保留 .partial：非放弃（磁盘占账对应 account committed），不释放——由
//     DeleteTask/过期清理的 releaseTaskScope 释放。
//   - pending：本函数调用点（goroutine 退出路径，cleanupRunning）任务状态恒为终态
//     （resume 写 pending 须先 waitTaskStopped 等 running 清除），「pending 覆盖
//     cancelled 且 goroutine 已退」在此实际不可达；若未来调用点顺序回归使此处见
//     pending，Status 判据拦截不释放（避免误伤 resume 已接管 account 的进行中任务），
//     由 DeleteTask/过期清理兜底。running 判据 + 顺序硬化（先清 running 后释放）
//     保证「goroutine 已停 ⇒ 配额已归零」不变量由结构成立，非行为修复。
//
// 调用方需持 m.mu，且与清理 running 标记同临界区（waitTaskStopped 返回 true 即释放完成）。
func (m *CloudDownloadManager) releaseAbandonedTaskScope(task *CloudTask) {
	// 释放条件 = running 已清 ∧ 任务已放弃（不在 m.tasks 或 Status==cancelled）。
	//   - running 检查：调用方（cleanupRunning）先清 running 再调本函数 ⇒ 此处恒 false，
	//     属防御性硬化（防未来调用点顺序回归，配 T3 顺序修正闭环）；
	//   - 任务放弃检查：failed 终态保留 .partial 占账（非放弃）不释放——由 DeleteTask/
	//     过期清理的 releaseTaskScope 负责（那里 account 保留 committed）。pending 覆盖
	//     cancelled 的极端交错下，goroutine 已退时任务 Status 若为 pending（被并发 resume
	//     改回）会在此拦截——该类任务随后由 DeleteTask/过期清理兜底释放（account 保留）。
	//   本函数不因 pending 强制释放，避免误伤「resume 已接管 account 的进行中任务」。
	if m.running[task.ID] {
		return
	}
	// 2026-11-26 语义更新：cancelled 不再等于"放弃"——取消保留断点与配额，只有**删除**
	// （或过期清理）才归还。因此这里仅在任务已从 m.tasks 消失（= 删除）时释放。
	if _, ok := m.tasks[task.ID]; ok {
		return
	}
	m.releaseTaskScope(task)
}

// CreateTask 创建云端下载任务（不启动下载）。
// owner 是请求认证派生的归属（SproxySig→AK / api_keys→key 名 / 未认证→空串），
// 由 handler 传入，服务端不信任客户端输入。
// Metrics 返回本管理器的运行指标（只读快照入口）。
//
// 导出理由：装配层的 Prometheus 暴露端（pkg/server/metrics.go）需要读取这些计数器，
// 而它不在本包内——原先靠「同包可访问未导出字段 m.metrics」实现，抽取后必须给出
// 显式访问器。返回的指针指向包内实例，调用方只应读取其原子计数器。
func (m *CloudDownloadManager) Metrics() *CloudMetrics { return m.metrics }

// AllowPrivate 报告 SSRF 策略是否允许下载私网地址（装配层做请求校验时需要）。
// 返回的是**构造期快照**（applyCloudConfigDefaults 之后的 cfg），与既有语义一致。
func (m *CloudDownloadManager) AllowPrivate() bool { return m.config.AllowPrivate }

// MaxBatchURLs 返回单次批量请求允许的最大 URL 数（装配层做请求校验时需要）。
func (m *CloudDownloadManager) MaxBatchURLs() int { return m.config.MaxBatchURLs }

// TransferSpec 是云下载任务的转存目标配置（客户端创建任务时指定）。
// 转存与「本地保存文件」独立：本地文件恒落 cloud 桶（现状），转存是额外行为——
// 下载完成后把产物复制到目标卷（secretdata 加密卷自动加密 / 普通卷纯上传），
// 流程层不感知加密（secretdata wrapper 的 WriteFile 透明加密）。
type TransferSpec struct {
	// Volume 是目标卷名（registry.Set.External(name) → sync.FS 视图；必填）。
	Volume string `json:"volume"`
	// Path 是目标路径（含文件名；空 = 自动派生：pikpak/<owner>/<taskID>/<filename>）。
	Path string `json:"path,omitempty"`
	// Overwrite 允许**覆盖已存在的目标**（默认 false = 目标唯一语义，拒绝静默覆盖）。
	//
	// 为什么需要（2026-11-24 实测）：修复受损文件时目标必然已存在 ⇒ 默认语义下转存被拒
	// （"已存在且幂等"），修复流程无法自动完成，只能人工先改名。显式 opt-in 覆盖把该场景
	// 变成可编排：调用方声明"我知道要替换"，服务端按覆盖语义写（版本化卷仍保留旧版本）。
	Overwrite bool `json:"overwrite,omitempty"`
	// 注：曾有 OwnerPrefix 字段（注释称「共享卷的 owner 隔离前缀，服务端注入」）——**无任何
	// 生产者/消费者**（独立审核 2026-10-18 确证）⇒ 已删除。owner 隔离由 `volume.ResolveLocation`
	// 恒 owner 前缀承担（pkg/volume/volume_path.go），该字段声称的「注入」从未存在。
}

// TaskParams 是云端下载任务的「三行为」语义参数（S107 收敛 + 正交性显式化）：
// 转存目标 / 是否下载本地 / 是否保留 cloud 桶副本——三个独立行为正交，任一可独立开关。
// 既有调用方（group/旧语义）用零值 Save=false 需显式传 TaskParams{Save:true}。
type TaskParams struct {
	Transfer      *TransferSpec
	DownloadLocal bool
	Save          bool
	// IntegrityMustPass 强制完整性：语义校验失败（即使两次一致）不放行，任务失败（阻断）。
	IntegrityMustPass bool
	// MetaExtra 是转存产物的自定义元数据（客户端传入；转存成功后与来源信息合并写入
	// 目标卷 meta.Extra）。仅 Transfer 非 nil 时有意义（无转存则丢弃）。
	MetaExtra map[string]any
	// ExpectedChecksum 是**期望的产物 checksum**（如修复场景取目标卷 meta 的 sha256）。
	// 非空时：下载完成、转存之前必须校验一致，否则任务失败并归类 content_mismatch
	// （→ 事项中心按"换源"策略重试）。空 = 不额外校验（沿用既有完整性管道）。
	ExpectedChecksum string
	// FallbackSources 是**备选源**（同内容的多条 URL，如备用分享/镜像）。
	// 主源失败且归类为源类问题（unreachable/throttled）或内容不一致时，自动切到下一条重试。
	FallbackSources []string
}
