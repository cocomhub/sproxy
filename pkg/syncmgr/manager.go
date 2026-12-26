// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package syncmgr 是文件同步任务的**任务管理器**领域：任务生命周期（排队/运行/取消/失败）、
// 并发度与信号量、进度与配额结算、元数据持久化与进程重启恢复。
//
// 边界：本包只做「任务管理」，**不做同步执行**——实际传输由 pkg/syncexec 的 Executor
// 实现（经 Executor 接口注入，构造方是 cmd/sproxy）。本包也不依赖 pkg/sync（后者经
// pkg/client 的 HTTPTransport 依赖 pkg/client，会成环），故零仓内依赖。
//
// 依赖方向：本包是**顶层领域包**（G0，零 pkg/* 内部依赖）。2026-09 之前它住在
// `pkg/server/syncmgr`，而 pkg/syncexec 需要导入其 Executor/TenantRootResolver 类型
// ⇒ 领域包反向依赖装配层（全仓唯一一条生产分层倒置）。S1 抽取把它提升为顶层包，并由
// 门禁 R4（领域包不得导入装配层）永久把守。
package syncmgr

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/cocomhub/sproxy/pkg/authn"

	"github.com/cocomhub/sproxy/internal/slogutil"
)

// syncReservePlaceholder 未知大小同步任务的本地存储占位大小（1 GiB，对齐 cloud 下载占位）。
const syncReservePlaceholder = int64(1024 * 1024 * 1024)

// TenantRootResolver 按任务 owner 解析租户 user 根与 meta/sync 持久化目录的绝对路径。
// 空 owner 归一为 anonymous 租户；租户不可用（非法 owner / 存储根未装配）返回 ok=false
// （写路径 fail-closed，绝不回落全局根）。装配层用 storage.NewTenant(owner, globalRoot)
// 派生（见 pkg/server/sync_handler.go 的 Handlers.syncTenantRoot）。
type TenantRootResolver func(owner string) (userRootAbs, persistDirAbs string, ok bool)

// ErrStorageFull 存储配额不足（对齐 pkg/storage/capacity.ErrStorageFull 语义）。
var ErrStorageFull = errors.New("storage quota exceeded")

// ErrNotFound 任务不存在。
var ErrNotFound = errors.New("sync task not found")

// ErrUserVolumeNotOwned 用户卷不属于当前 owner（跨用户访问，404 防枚举）。
// 语义与 ErrNotFound 一致：不泄露卷是否存在，仅按 owner 过滤后的"不可见"。
var ErrUserVolumeNotOwned = errors.New("user volume not owned")

// QuotaStore 抽象存储配额接口（由 pkg/storage/capacity.StorageManager 实现）。
// cat 是存储分类（pkg/storage/capacity.StorageCategory），syncmgr 只使用 CategoryUserFiles。
type QuotaStore interface {
	TryReserve(size int64, cat int) error
	Release(size int64, cat int)
	Usage() int64
	MaxBytes() int64
}

// Config 是 SyncManager 配置。
type Config struct {
	MaxConcurrent int           // 最大并发同步任务数，默认 3
	TaskTTL       time.Duration // 完成任务保留时间，默认 24h
	// MaxRetries 瞬时网络错误（可重试）最大重试次数，默认 10（对齐 cloud retry）。
	MaxRetries int
	// RetryDelay 指数退避基准延迟（第 1 次重试的等待时长），默认 10s。
	RetryDelay time.Duration
	// RetryBackoff 指数退避倍率（每次重试延迟乘以此值，如 2 = 2x），默认 2。
	// 用 float64 表达倍率而非 time.Duration（time.Duration 是纳秒计数，无法表达"2 倍"）。
	// 退避上限封顶 RetryDelay*10（对齐 cloud 重试预算，避免长尾任务卡死）。
	RetryBackoff float64
	// PerFileReserve 启用 sync 逐文件预预留（syncexec.Executor 注入 user 桶 Scope guard）：
	// pull 本地写侧每个文件写前 TryReserve(size)、写成功 Commit 入账。启用后 reconcile 在
	// completed 时释放创建期占位预留（ReservedSize=0 已由逐文件 guard 等额入账，delta 对账
	// 会双计），不再按 BytesDone 收敛。与 root.go 装配同步：PerFileReserve=true 时同步注入
	// Executor.TenantScope（= quotaBucketFor(owner,"user")）。旧装配（PerFileReserve=false，
	// 默认）保留占位 delta 对账语义。
	PerFileReserve bool
}

// applyConfigDefaults 为 Config 零值字段填充默认值。
func applyConfigDefaults(cfg *Config) {
	if cfg.MaxConcurrent < 1 {
		cfg.MaxConcurrent = 3
	}
	if cfg.TaskTTL <= 0 {
		cfg.TaskTTL = 24 * time.Hour
	}
	if cfg.MaxRetries < 1 {
		cfg.MaxRetries = 10
	}
	if cfg.RetryDelay <= 0 {
		cfg.RetryDelay = 10 * time.Second
	}
	if cfg.RetryBackoff <= 0 {
		cfg.RetryBackoff = 2
	}
}

// RemoteKind 是远程节点的**载体类型**：它决定「怎么到对端」，与「同步什么」正交。
//
// 两种载体解决的是不同问题，**不是冗余**：
//   - direct：HTTP 直连对端 sproxy（需对端可达地址 + SproxySig 凭据）；
//   - mesh：经 mesh 隧道（零信任：双向 Ed25519 指纹 pin + 卷授权，**无需对端可达**）。
//
// 模型在此**一次定清**：新增载体只需加一个 Kind 取值与一组参数，不改任务模型、不改
// 持久化格式、不改 syncmgr 的校验骨架（避免将来为「再加一种通路」二次迁移）。
type RemoteKind string

const (
	// RemoteKindDirect 是 HTTP 直连（现状默认；零值等价于它，保证旧配置语义不变）。
	RemoteKindDirect RemoteKind = "direct"
	// RemoteKindMesh 是 mesh 隧道载体（写批次装配；参数见 RemoteConfig 的 mesh 组）。
	RemoteKindMesh RemoteKind = "mesh"
	// RemoteKindBaidupcs 是本机百度网盘卷（无网络对端；参数见 RemoteConfig 的 volume 组——
	// baidupcs 远端用 Volume 指本机卷名，FS 工厂直接构造 StorageFS，不经网络拨号）。
	// **兼容别名**：kind=baidupcs 归一为 RemoteKindVolume（零迁移，见 KindOrDirect）。
	RemoteKindBaidupcs RemoteKind = "baidupcs"
	// RemoteKindVolume 是通用本机卷（WebDAV/baidupcs 等**任意已注册外部后端**统一载体）：
	// remote.volume 指卷名（volumes[] type=xxx 或用户卷），装配层工厂查 registry.Set.External
	// 返回对应 sync.FS。无网络对端、无需 URL/凭据（可达性来自本机卷装配）。
	RemoteKindVolume RemoteKind = "volume"
)

// RemoteConfig 是同步远程节点配置。
//
// 字段按载体分组：direct 组（URL/凭据）与 mesh 组（Node/Volume/PeerPins/Transport）。
// 校验由装配层按 Kind 分别施加（见 pkg/server 的 Config.Validate 与 syncmgr 的
// validateRemote）：**任一载体缺其必需参数即拒**，不做跨载体回落（回落会破坏授权语义）。
type RemoteConfig struct {
	Name string
	// Kind 为载体类型；空串按 RemoteKindDirect 处理（旧配置零迁移）。
	Kind RemoteKind

	// ---- direct 组 ----
	URL             string // http(s)://host:port
	AccessKey       string
	AccessKeySecret string
	AccessKeyID     string // SproxySig SK 条目 ID（skey-id，v2 必传）

	// ---- mesh 组（写批次 P3 装配；当前仅解析与校验，未接执行）----
	Node      string   // 对端 mesh 节点 ID
	Volume    string   // 对端卷名（remote://<node>/<vol>）
	PeerPins  []string // 对端 Ed25519 指纹 pin（**空 = 拒绝**，不 TOFU）
	Transport string   // auto | relay | webrtc（空 = auto）
}

// Kind 归一：空串 → direct（旧配置语义不变）；baidupcs → volume（兼容别名，
// 旧配置零迁移——kind=baidupcs 与 kind=volume 同构：都是本机卷，查 Set.External）。
func (r RemoteConfig) KindOrDirect() RemoteKind {
	switch r.Kind {
	case "":
		return RemoteKindDirect
	case RemoteKindBaidupcs:
		return RemoteKindVolume
	default:
		return r.Kind
	}
}

// Manager 管理同步任务生命周期（照搬 CloudDownloadManager 模式）。
// 实际同步执行由注入的 Executor 完成（模块边界：syncmgr 不依赖 pkg/sync → pkg/client）。
type Manager struct {
	// OnTaskFailed 是同步任务失败回调（装配层注入 → 告警引擎；nil = 不通知零回归）。
	// 在任务转 failed 终态时调用（重试耗尽 / 未知状态 / 存储不足）。
	OnTaskFailed func(taskID, detail string)
	tasks        map[string]*SyncTask
	mu           sync.RWMutex
	tenantRoot   TenantRootResolver // 按任务 owner 解析租户 user 根 / meta/sync 持久化目录
	listTenants  func() []string    // 返回全部租户名（恢复扫描；磁盘扫描，非内存缓存）
	quota        QuotaStore
	quotaFor     func(owner string) QuotaStore // 可选：按 owner 解析 per-tenant 配额存储（P4/P5）
	quotaForMu   sync.RWMutex                  // 独立于 mu 的读写锁，守卫 quotaFor（taskQuota 在持/不持 mu 时均被调用）
	// userVolumeOwner 是用户卷归属校验 resolver（U4）：判定 (owner, volumeName) 是否归属。
	// 装配层注入闭包查 UserVolumeStore（UserVolume.Owner == owner）；nil = 未装配用户卷功能
	// （旧装配兼容，不校验——用户卷仅外部类型，kind=baidupcs 的 remote.volume 是用户卷名时
	// 才走本校验）。
	userVolumeOwner   func(owner, volumeName string) bool
	userVolumeOwnerMu sync.RWMutex // 独立锁（仿 quotaForMu：本函数在持/不持 mu 下均可能被调）
	quotaCat          int
	remotes           map[string]RemoteConfig
	executor          Executor
	logger            *slog.Logger
	semaphore         chan struct{}
	config            *Config
	cancelFuncs       map[string]context.CancelFunc
	running           map[string]bool
	wg                sync.WaitGroup
	stopCleanup       chan struct{}
	closeOnce         sync.Once
	recoverAfter      <-chan struct{}
	recoverGate       func(owner, volume string) <-chan struct{}
}

// ManagerOptions 是 NewManager 的装配参数（S107：8 参数 → 结构体）。
// TenantRoot/ListTenants 为 nil 时分别回退 fail-closed 与跳过恢复；Quota 为 nil 时
// 不启用配额追踪；Executor 为 nil 时任务执行失败（CreateTask 仍可用）。
type ManagerOptions struct {
	TenantRoot  TenantRootResolver
	ListTenants func() []string
	Quota       QuotaStore
	QuotaCat    int
	Remotes     []RemoteConfig
	Executor    Executor
	Logger      *slog.Logger
	Config      *Config
	// RecoverAfter 非 nil 时：持久化任务的恢复（recoverTasks）等该通道关闭后再执行。
	// 用于启动时用户卷后台恢复尚未完成的场景（避免中断重启的同步任务误判卷不存在）。
	RecoverAfter <-chan struct{}
	// RecoverGate 非 nil 时：按任务引用的用户卷（remote.kind=volume）单独等待对应恢复门
	// （owner, volume）→ 该卷恢复完成即关闭的通道；非用户卷任务（direct/mesh）不等门。
	// 启动时用户卷并发恢复下，健康卷的同步任务不再被单个慢卷全局阻塞。
	// 返回 nil ⇒ 该任务无门依赖（立即恢复）；与 RecoverAfter 不同时使用（RecoverAfter 优先兼容）。
	RecoverGate func(owner, volume string) <-chan struct{}
}

// NewManager 创建 SyncManager 并恢复持久化任务。
// tenantRoot 按任务 owner 解析租户 user 根 / meta/sync 持久化目录（nil 时持久化与本地执行
// 路径 fail-closed）；listTenants 返回全部租户名供恢复扫描（nil 时跳过恢复）。
// quota 可为 nil（不启用配额追踪），executor 可为 nil（任务执行时失败，CreateTask 仍可用）。
// 持久化目录在首次 saveTask 时按租户懒创建（不再预先创建全局目录）。
func NewManager(opts ManagerOptions) *Manager {
	tenantRoot := opts.TenantRoot
	listTenants := opts.ListTenants
	quota := opts.Quota
	quotaCat := opts.QuotaCat
	remotes := opts.Remotes
	executor := opts.Executor
	logger := opts.Logger
	cfg := opts.Config

	if cfg == nil {
		cfg = &Config{}
	}
	applyConfigDefaults(cfg)
	log := slogutil.Default(logger)
	if tenantRoot == nil {
		tenantRoot = func(string) (string, string, bool) { return "", "", false }
	}
	if listTenants == nil {
		listTenants = func() []string { return nil }
	}

	rmap := make(map[string]RemoteConfig, len(remotes))
	for _, r := range remotes {
		rmap[r.Name] = r
	}

	m := &Manager{
		tasks:        make(map[string]*SyncTask),
		tenantRoot:   tenantRoot,
		listTenants:  listTenants,
		quota:        quota,
		quotaCat:     quotaCat,
		remotes:      rmap,
		executor:     executor,
		logger:       log,
		semaphore:    make(chan struct{}, cfg.MaxConcurrent),
		config:       cfg,
		cancelFuncs:  make(map[string]context.CancelFunc),
		running:      make(map[string]bool),
		stopCleanup:  make(chan struct{}),
		recoverAfter: opts.RecoverAfter,
		recoverGate:  opts.RecoverGate,
	}
	if quota == nil {
		m.quota = noopQuota{}
	}

	m.logger.Info("sync manager initialized",
		"max_concurrent", cfg.MaxConcurrent,
		"task_ttl", cfg.TaskTTL,
		"remotes", len(rmap),
	)

	if opts.RecoverAfter != nil && opts.RecoverGate == nil {
		m.wg.Go(func() {
			select {
			case <-opts.RecoverAfter:
				m.recoverTasks()
			case <-m.stopCleanup:
			}
		})
	} else {
		m.recoverTasks()
	}
	m.wg.Go(func() { m.cleanupExpired() })
	return m
}

// noopQuota 是不做任何计数的 QuotaStore（quota 为 nil 时的兜底）。
type noopQuota struct{}

func (noopQuota) TryReserve(_ int64, _ int) error { return nil }
func (noopQuota) Release(_ int64, _ int)          { /* noop：不计费 */ }
func (noopQuota) Usage() int64                    { return 0 }
func (noopQuota) MaxBytes() int64                 { return 0 }

// SetUserVolumeOwner 注入用户卷归属校验 resolver（U4：用户卷 owner 匹配）。
// 未注入（无用户卷功能）→ CreateTask 对 kind=baidupcs 的 remote 不校验 owner（兼容旧装配）。
func (m *Manager) SetUserVolumeOwner(f func(owner, volumeName string) bool) {
	m.userVolumeOwnerMu.Lock()
	defer m.userVolumeOwnerMu.Unlock()
	m.userVolumeOwner = f
}

// userVolumeOwnerCheck 返回归属校验结果（注入 resolver 时）或 true（未注入，不校验）。
func (m *Manager) userVolumeOwnerCheck(owner, volumeName string) bool {
	m.userVolumeOwnerMu.RLock()
	f := m.userVolumeOwner
	m.userVolumeOwnerMu.RUnlock()
	if f == nil {
		return true // 未装配用户卷功能：不校验（兼容）
	}
	return f(owner, volumeName)
}

// SetQuotaResolver 注入 per-owner 配额解析器（P4/P5：sync pull 按任务 owner 在 user 桶
// Scope 上预留/对账，替代全局 StorageManager 适配器，使 owner_quotas 对同步生效）。
// 未注入时回退 NewManager 传入的单一 QuotaStore（既有测试/旧装配保持全局语义）。
// 注入后 NewManager 的 quota 仅作 fallback（resolver 对某 owner 返回 nil 时）。
func (m *Manager) SetQuotaResolver(quotaFor func(owner string) QuotaStore) {
	m.quotaForMu.Lock()
	defer m.quotaForMu.Unlock()
	m.quotaFor = quotaFor
}

// taskQuota 返回任务 owner 的配额存储：注入 resolver 时按 owner 解析（nil 回退单一 quota），
// 否则直接返回单一 quota（测试/旧装配）。quotaFor 经独立 quotaForMu 读写锁守卫，
// 因为本函数在持 m.mu（CreateTask/CancelTask/failTask/reconcileQuotaLocked）与不持 m.mu
// （DeleteTask）两种上下文下均被调用——用独立锁可避免与 m.mu 的锁序耦合/死锁。
func (m *Manager) taskQuota(owner string) QuotaStore {
	m.quotaForMu.RLock()
	qf := m.quotaFor
	m.quotaForMu.RUnlock()
	if qf != nil {
		if q := qf(owner); q != nil {
			return q
		}
	}
	return m.quota
}

// persistDirFor 返回任务 owner 租户 meta/sync 持久化目录绝对路径。租户不可用返回 ""。
func (m *Manager) persistDirFor(owner string) string {
	_, p, ok := m.tenantRoot(owner)
	if !ok || p == "" {
		return ""
	}
	// 相对路径会让落盘位置依赖进程 cwd（曾导致测试把 sync-*.json 写进 pkg/server/alice/）。
	// 持久化目录必须是绝对路径；否则 fail-closed 不落盘（内存任务不受影响）。
	if !filepath.IsAbs(p) {
		m.logger.Warn("sync: 租户持久化目录不是绝对路径，跳过落盘", "owner", owner, "dir", p)
		return ""
	}
	return p
}

// validateRemote 校验并返回 remote 配置（fail-closed；按载体分支，见 ValidateForTask）。
func (m *Manager) validateRemote(name string) (*RemoteConfig, error) {
	if name == "" {
		return nil, fmt.Errorf("remote 不能为空")
	}
	rc, ok := m.remotes[name]
	if !ok {
		return nil, fmt.Errorf("remote %q 未配置（sync_remotes 中需包含该名称）", name)
	}
	if err := rc.ValidateForTask(); err != nil {
		return nil, err
	}
	cp := rc
	return &cp, nil
}

// ValidateForTask 校验「该远端**此刻能否用于创建同步任务**」（fail-closed，**按载体分支**）。
//
// 与配置加载期校验（pkg/server/config.go 的 sync_remotes 校验）职责不同、互补：
//   - 配置期查「配置本身自洽」：name 唯一/非空、URL 形式、kind 参数（node/volume/pins/transport）齐备、
//     未知 kind 拒绝；**不查凭据**（允许先登记远端、后补凭据）。
//   - 任务期（本方法）查「现在能不能真的跑」：direct 还必须有 access_key/secret；
//     mesh 必须有 node/volume/pins（零信任）且 transport 受支持——**mesh 不要求 URL/凭据**
//     （它的可达性来自 mesh 隧道，凭据是身份指纹 pin）。
//
// 单源的理由：写批次引入第二载体后，若两处各写一套 kind 分支，必然出现「配置放行但创建任务
// 拒绝」或反之的分叉；此处把**任务期**规则收在一处，配置期规则保持既有职责。
func (r RemoteConfig) ValidateForTask() error {
	name := r.Name
	switch r.KindOrDirect() {
	case RemoteKindDirect:
		return validateDirectRemote(name, r)
	case RemoteKindMesh:
		return validateMeshRemote(name, r)
	case RemoteKindVolume:
		return validateVolumeRemote(name, r)
	default:
		return fmt.Errorf("remote %q 未知载体类型 %q（可选：direct|mesh|volume）", name, r.Kind)
	}
}

// validateDirectRemote 校验 direct 载体任务期规则（URL 形式 + access_key/secret 齐备）。
func validateDirectRemote(name string, r RemoteConfig) error {
	// 逐字保留既有文案（既有用例按此断言）。
	u, err := url.Parse(r.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("remote %q URL 非法（应为 http(s)://host:port）: %q", name, r.URL)
	}
	if r.AccessKey == "" || r.AccessKeySecret == "" {
		return fmt.Errorf("remote %q 未配置 access_key/access_key_secret，无法创建远程同步任务（fail-closed）", name)
	}
	return nil
}

// validateMeshRemote 校验 mesh 载体任务期规则（node/volume/pins 齐备 + transport 受支持）。
func validateMeshRemote(name string, r RemoteConfig) error {
	if r.Node == "" {
		return fmt.Errorf("remote %q（kind=mesh）node 为空（mesh 载体需要对端节点 ID）", name)
	}
	if r.Volume == "" {
		return fmt.Errorf("remote %q（kind=mesh）volume 为空（remote://<node>/<vol>）", name)
	}
	if len(r.PeerPins) == 0 {
		return fmt.Errorf("remote %q（kind=mesh）peer_pins 为空（fail-closed：无指纹 pin 将接受任意对端，不 TOFU）", name)
	}
	switch r.Transport {
	case "", "auto", "relay", "webrtc":
	default:
		return fmt.Errorf("remote %q（kind=mesh）transport %q 无效（可选 auto|relay|webrtc）", name, r.Transport)
	}
	return nil
}

// validateVolumeRemote 校验 volume 载体任务期规则（卷名非空）。
func validateVolumeRemote(name string, r RemoteConfig) error {
	// volume = 通用本机卷（WebDAV/baidupcs 等；kind=baidupcs 已归一到此）：要求卷名非空；
	// URL/凭据均不要求（可达性来自本机卷装配 Set.External，非网络拨号）。
	if r.Volume == "" {
		return fmt.Errorf("remote %q（kind=volume）volume 为空（本机卷名，volumes[] 或用户卷）", name)
	}
	return nil
}

// validateSyncPath 校验同步路径：拒绝绝对路径与路径穿越（"" 表示 FS 根，合法）。
// 不再拒绝 .__ 前缀段——同步 src/dst 相对租户 user 根解析，用户路径恒落在 user/ 桶内，
// 与租户根顶层功能桶（cloud/chunk/version/meta）物理隔离，天然无法访问功能数据或
// 同步任务持久化状态（审查 I-3 的原 .__ 拒绝逻辑已随布局迁移删除）。
func validateSyncPath(p, field string) error {
	if p == "" {
		return nil
	}
	if strings.ContainsRune(p, 0) {
		return fmt.Errorf("%s 包含空字节", field)
	}
	normalized := strings.ReplaceAll(p, "\\", "/")
	if strings.HasPrefix(normalized, "/") {
		return fmt.Errorf("%s 不能是绝对路径: %q", field, p)
	}
	if len(normalized) >= 2 && normalized[1] == ':' {
		return fmt.Errorf("%s 不能是绝对路径（盘符）: %q", field, p)
	}
	for seg := range strings.SplitSeq(normalized, "/") {
		if seg == ".." {
			return fmt.Errorf("%s 不能包含路径穿越: %q", field, p)
		}
	}
	return nil
}

// validateCreateRequest 校验并规范化创建请求。
func (m *Manager) validateCreateRequest(req *CreateRequest) error {
	if req.Direction != string(DirectionPush) && req.Direction != string(DirectionPull) && req.Direction != string(DirectionBoth) {
		return fmt.Errorf("direction %q 无效，仅支持 push/pull/both", req.Direction)
	}
	switch req.ConflictPolicy {
	case "", ConflictSkip:
		req.ConflictPolicy = ConflictSkip
	case ConflictOverwrite, ConflictLWW, ConflictRename:
	default:
		return fmt.Errorf("conflict_policy %q 无效，仅支持 skip/overwrite/lww/conflict_rename", req.ConflictPolicy)
	}
	// 删除传播策略：默认 skip（零回归），可选 propagate。
	switch req.DeletePolicy {
	case "", "skip":
		req.DeletePolicy = "skip"
	case "propagate":
	default:
		return fmt.Errorf("delete_policy %q 无效，仅支持 skip/propagate", req.DeletePolicy)
	}
	rc, err := m.validateRemote(req.Remote)
	if err != nil {
		return err
	}
	// 用户卷归属校验（U4）：kind=baidupcs 且 remote.Volume 是用户卷名时，task.Owner 必须
	// 匹配卷.Owner（跨 owner 404 防枚举）。resolver 未注入（无用户卷功能）不校验（兼容旧装配）。
	if rc.KindOrDirect() == RemoteKindVolume && rc.Volume != "" && !m.userVolumeOwnerCheck(req.Owner, rc.Volume) {
		return fmt.Errorf("%w: remote %q 用户卷 %q 不属于当前用户", ErrUserVolumeNotOwned, req.Remote, rc.Volume)
	}
	if err := validateSyncPath(req.Src, "src"); err != nil {
		return err
	}
	if err := validateSyncPath(req.Dst, "dst"); err != nil {
		return err
	}
	return nil
}

// CreateTask 创建同步任务（不启动执行），返回 (任务, 是否新建)。
// 去重 + 预留 + 插入整体在写锁内完成（闭合 TOCTOU，审查 I-1：并发同 key 的
// CreateTask 只有一个能通过，避免双任务并发写同一 dst 路径/远程 session 踩踏）。
// pull 方向本地落盘，按占位大小预留配额（TryReserve 失败降级为按需预留，不拒绝任务——
// 1GiB 占位对 owner_quota < 1GiB 的租户放不下时，由 reconcileQuotaLocked 在下载字节
// 实际到达时按增量强制配额）；push 方向远程自行预留，本地不预留。
func (m *Manager) CreateTask(req CreateRequest) (*SyncTask, bool, error) {
	// 多节点扇出：Remotes 非空 → 逐 remote 建子任务 + 父任务（聚合视图）。
	// 单值兼容零回归：Remotes 空 = 走下方单任务路径。
	if len(req.Remotes) > 0 {
		return m.createFanoutTask(req)
	}
	if err := m.validateCreateRequest(&req); err != nil {
		return nil, false, err
	}
	m.mu.Lock()
	// 写锁内去重（retrying 仍是活跃任务，同样去重复用）。
	// 去重限**对请求者 owner 可见**的任务（同 owner 或空 owner 全局兼容）：跨 owner 的
	// 同参任务不吸收——否则 B 提交与 A 相同的 push 任务会返回 A 的任务（泄露 A 的归属
	// 与进度，且 B 无法建立自己的同步），与 cloud findByURL 的去重语义保持一致。
	for _, t := range m.tasks {
		if t.Direction == req.Direction && t.Remote == req.Remote && t.Src == req.Src && t.Dst == req.Dst &&
			authn.OwnerVisible(t.Owner, req.Owner) &&
			(t.Status == StatusPending || t.Status == StatusSyncing || t.Status == StatusRetrying) {
			// **必须深拷贝**（2026-11-27，与 pkg/cloud 的 R62 同族）：该快照被**直接返回给
			// 调用方**（HTTP 层随后解锁序列化）。`SyncTask` 含被**原地改写**的引用字段——
			// `Results`（`backfillRetryResults` 在写锁内改写 `stored.Results[i].Action/...`）、
			// `Carriers`（执行结束回填）、`Include`/`Exclude`——浅拷贝会让调用方与写者共享
			// 底层数组（读到半更新条目 / DATA RACE）。
			c := deepCopySyncTask(t)
			m.mu.Unlock()
			m.logger.Info("duplicate sync task request, reusing existing",
				"task_id", c.ID,
				"direction", c.Direction,
				"remote", c.Remote,
				"status", c.Status,
			)
			return c, false, nil
		}
	}

	reserved := int64(0)
	if req.Direction == string(DirectionPull) {
		// 占位预留是 best-effort（P5 建议：按需占位）：1GiB 占位对 owner_quota < 1GiB 的租户
		// 放不下时**不拒绝任务**——降级为 0 预留（reserved=0），由 reconcileQuotaLocked 在下载
		// 字节实际到达时按 delta 增量 TryReserve 强制配额（提交永不超限；仅头部预占降级）。
		// 配额余量检查仍被保留：reconcile 失败释放预留并使任务 failed（见
		// TestReconcileQuota_TryReserveFailOnCompletion），不破坏已写入文件。
		q := m.taskQuota(req.Owner) // P4/P5：按 owner 解析（resolver 未注入时回退全局 quota）
		if err := q.TryReserve(syncReservePlaceholder, m.quotaCat); err != nil {
			m.logger.Warn("sync storage headroom reservation failed, degrade to on-demand reservation",
				"remote", req.Remote,
				"owner", req.Owner,
				"requested", syncReservePlaceholder,
				"usage", q.Usage(),
				"max", q.MaxBytes(),
				"error", err,
			)
		} else {
			reserved = syncReservePlaceholder
		}
	}

	// 载体可见性（W1）：创建即回填 kind（归一为 direct|mesh）与 transport，供 web/CLI 展示
	// 「这个任务走什么载体」。取自已校验的远端配置；查不到时留空（不阻断创建）。
	var kind, transport string
	if rc, ok := m.remotes[req.Remote]; ok {
		kind = string(rc.KindOrDirect())
		if rc.KindOrDirect() == RemoteKindMesh {
			transport = rc.Transport
		}
	}

	now := time.Now()
	task := &SyncTask{
		ID:             newSyncTaskID(),
		Owner:          req.Owner, // 服务端派生（ActorFrom ctx），客户端不可伪造
		Direction:      req.Direction,
		Remote:         req.Remote,
		Kind:           kind,
		Transport:      transport,
		Src:            req.Src,
		Dst:            req.Dst,
		Recursive:      req.Recursive,
		Include:        append([]string(nil), req.Include...),
		Exclude:        append([]string(nil), req.Exclude...),
		ConflictPolicy: req.ConflictPolicy,
		DeletePolicy:   req.DeletePolicy,
		SyncEmptyDirs:  req.SyncEmptyDirs,
		FollowSymlinks: req.FollowSymlinks,
		VerifyAfter:    req.VerifyAfter,
		Status:         StatusPending,
		CreatedAt:      now,
		UpdatedAt:      now,
		ExpiresAt:      now.Add(m.config.TaskTTL),
		ReservedSize:   reserved,
	}

	m.tasks[task.ID] = task
	m.mu.Unlock()
	_ = m.saveTask(task)
	m.logger.Info("sync task created",
		"task_id", task.ID,
		"direction", task.Direction,
		"remote", task.Remote,
		"src", task.Src,
		"dst", task.Dst,
	)
	return task, true, nil
}

// SubmitAndStart 创建任务并立即启动执行（异步），返回 (任务, 是否新建)。
func (m *Manager) SubmitAndStart(req CreateRequest) (*SyncTask, bool, error) {
	// 多节点扇出：父任务不执行（聚合视图）；只启动各 remote 子任务（独立执行/独立失败）。
	if len(req.Remotes) > 0 {
		parent, isNew, err := m.CreateTask(req)
		if err != nil {
			return nil, false, err
		}
		for _, r := range req.Remotes {
			child := m.GetFanoutChild(parent.ID, r)
			if child == nil {
				continue
			}
			sub := req
			sub.Remote = r
			sub.Remotes = nil
			if _, _, serr := m.SubmitAndStart(sub); serr != nil {
				m.logger.Warn("扇出子任务启动失败", "remote", r, "error", serr)
			}
		}
		return parent, isNew, nil
	}
	task, isNew, err := m.CreateTask(req)
	if err != nil {
		return nil, false, err
	}
	// 写锁内复查 pending + 同步置位 running，闭合"检查→启动"竞态窗口：
	// 并发 SubmitAndStart 对同一任务只有一个能拿到 running，避免双 goroutine 并发执行。
	m.mu.Lock()
	realTask, ok := m.tasks[task.ID]
	if !ok || realTask.Status != StatusPending || m.running[realTask.ID] {
		m.mu.Unlock()
		return task, isNew, nil
	}
	m.running[realTask.ID] = true
	m.mu.Unlock()

	m.logger.Info("starting async sync task", "task_id", realTask.ID, "direction", realTask.Direction, "remote", realTask.Remote)
	//nolint:gosec // 后台执行需要独立 context
	m.wg.Add(1)
	go m.executeSync(context.Background(), realTask) //nolint:gosec
	return task, isNew, nil
}

// deepCopySyncTask 返回任务的深拷贝快照（调用方持 m.mu 读锁）。
//
// **唯一实现**：所有「把任务交出去」的出口都经它（CreateTask 去重复用 / Get）。
// `SyncTask` 的引用字段全部显式复制——`Results`（元素也会被原地改写，必须复制切片）、
// `Carriers`（map，执行结束回填）、`Include`/`Exclude`（切片）。
// 背景：去重复用此前是浅拷贝 `c := *t` 后把 `&c` **直接返回给调用方**，与写锁内的
// `backfillRetryResults`（原地改写 `Results[i]`）共享底层数组 ⇒ 读到半更新条目 / DATA RACE
// （与 pkg/cloud 的 R62 同族，2026-11-27）。
func deepCopySyncTask(t *SyncTask) *SyncTask {
	if t == nil {
		return nil
	}
	c := *t
	c.Include = append([]string(nil), t.Include...)
	c.Exclude = append([]string(nil), t.Exclude...)
	c.Results = append([]SyncFileResult(nil), t.Results...)
	c.Carriers = copyCarriers(t.Carriers)
	return &c
}

// Get 返回任务深拷贝（切片字段隔离，防止调用方误改污染活任务，审查 M-7），
// 不存在或对请求者 owner 不可见（跨 owner，IDOR 防护）时返回 nil。
func (m *Manager) Get(id, owner string) *SyncTask {
	m.mu.RLock()
	defer m.mu.RUnlock()
	t, ok := m.tasks[id]
	if !ok || !authn.OwnerVisible(t.Owner, owner) {
		return nil
	}
	return deepCopySyncTask(t)
}

// List 返回任务元信息列表（CreatedAt 降序），按请求者 owner 过滤：
// owner 非空时只含匹配 owner 与空 owner（全局兼容）的任务；空 owner（管理员/未认证）返回全部。
func (m *Manager) List(owner string) []SyncTaskMeta {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]SyncTaskMeta, 0, len(m.tasks))
	for _, t := range m.tasks {
		if !authn.OwnerVisible(t.Owner, owner) {
			continue
		}
		out = append(out, SyncTaskMeta{
			ID: t.ID, Owner: t.Owner, Direction: t.Direction, Remote: t.Remote,
			Src: t.Src, Dst: t.Dst, Status: t.Status, Retries: t.Retries,
			FilesTotal: t.FilesTotal, FilesDone: t.FilesDone,
			BytesTotal: t.BytesTotal, BytesDone: t.BytesDone,
			FilesDeleted: t.FilesDeleted,
			VerifyFailed: t.VerifyFailed,
			Error:        t.Error, CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt, ExpiresAt: t.ExpiresAt,
			// 载体可见性（W1）：Web UI 的载体徽标靠这三个字段；投影与 SyncTask 必须同步
			// （漂移门禁见 task_meta_drift_test.go）。
			Kind: t.Kind, Transport: t.Transport, Carriers: copyCarriers(t.Carriers),
			FanoutRemote: t.FanoutRemote, FanoutParentID: t.FanoutParentID,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].ID > out[j].ID
		}
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out
}

// CancelTask 取消任务（pending/syncing/retrying 可取消；排队中任务也可取消）。
// 按请求者 owner 过滤：跨 owner 任务返回 ErrNotFound（404 防枚举，不泄露存在性）。
func (m *Manager) CancelTask(id, owner string) error {
	m.mu.Lock()
	t, ok := m.tasks[id]
	if !ok || !authn.OwnerVisible(t.Owner, owner) {
		m.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	if t.Status != StatusPending && t.Status != StatusSyncing && t.Status != StatusRetrying {
		m.mu.Unlock()
		return fmt.Errorf("cannot cancel task in status %q", t.Status)
	}
	if !transitionTask(t, StatusCancelled) {
		m.mu.Unlock()
		return fmt.Errorf("cannot cancel task in status %q", t.Status)
	}
	t.ExpiresAt = time.Now().Add(m.config.TaskTTL)
	// 释放预留配额（释放后归零防二次释放）。
	// 注意（审查 M-4）：pull 已落盘的本地文件不在此处清理（散落 uploadsDir，无法安全
	// 区分用户文件 vs 同步残留），释放预留后磁盘残留字节在下次周期扫描（≤30min）前
	// 未入账，属接受的瞬时欠计。
	if t.ReservedSize > 0 {
		m.taskQuota(t.Owner).Release(t.ReservedSize, m.quotaCat)
		t.ReservedSize = 0
	}
	// 触发执行取消（排队中任务也已注册 cancelFuncs，可立即生效）
	if cancel, ok := m.cancelFuncs[id]; ok {
		cancel()
		delete(m.cancelFuncs, id)
	}
	m.mu.Unlock()

	// 终态持久化失败会丢失 cancelled 状态，必须显式报错
	if err := m.saveTask(t); err != nil {
		m.logger.Error("persist cancelled sync task state, state may be lost on restart",
			"task_id", id, "error", err)
	}
	m.logger.Info("sync task cancelled", "task_id", id)
	return nil
}

// DeleteTask 删除任务（任何状态均可删除），释放预留配额并移除持久化文件。
// 按请求者 owner 过滤：跨 owner 任务返回 ErrNotFound（404 防枚举，不泄露存在性）。
func (m *Manager) DeleteTask(id, owner string) error {
	m.mu.Lock()
	t, ok := m.tasks[id]
	if !ok || !authn.OwnerVisible(t.Owner, owner) {
		m.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	if cancel, ok := m.cancelFuncs[id]; ok {
		cancel()
		delete(m.cancelFuncs, id)
	}
	delete(m.tasks, id)
	// 锁内归零防二次释放（failTask/完成路径可能在持锁时读 ReservedSize）
	reserved := t.ReservedSize
	if reserved > 0 {
		t.ReservedSize = 0
	}
	m.mu.Unlock()

	// 释放预留配额。与 CancelTask 同理（审查 M-4）：pull 已落盘文件不清理，残留字节
	// 在下次周期扫描前未入账，属接受的瞬时欠计。
	if reserved > 0 {
		m.taskQuota(t.Owner).Release(reserved, m.quotaCat)
		m.logger.Debug("storage released", "task_id", id, "size", reserved)
	}
	m.logger.Info("deleting sync task", "task_id", id, "status", t.Status)

	if persistDir := m.persistDirFor(t.Owner); persistDir != "" {
		persistFile := filepath.Join(persistDir, t.ID+".json")
		if err := os.Remove(persistFile); err != nil && !os.IsNotExist(err) {
			m.logger.Warn("failed to remove sync task persist file", "task_id", id, "error", err)
		}
	}
	m.logger.Info("sync task deleted", "task_id", id)
	return nil
}

// executeSync 执行一次同步（push/pull 由 task.Direction 决定）。
// 调用者必须保证在调用前已调 m.wg.Add(1)，函数退出时自动 m.wg.Done()。
func (m *Manager) executeSync(ctx context.Context, task *SyncTask) {
	defer m.wg.Done()

	// 可取消 context：排队中的任务也能被取消/删除。
	// 必须在等待信号量之前注册 cancelFuncs。
	syncCtx, cancel := context.WithCancel(context.Background()) // NOSONAR: S8239 — 刻意从 Background 派生：排队任务可独立于调用方取消
	defer cancel()

	m.mu.Lock()
	m.cancelFuncs[task.ID] = cancel
	m.running[task.ID] = true
	m.mu.Unlock()

	cleanupRunning := func() {
		m.mu.Lock()
		delete(m.cancelFuncs, task.ID)
		delete(m.running, task.ID)
		m.mu.Unlock()
	}
	defer cleanupRunning()

	// panic recovery 放在最外层 defer（最先执行），确保 panic 时先 failTask 再清理 running。
	defer func() {
		if r := recover(); r != nil {
			m.logger.Error("panic in sync task", "task_id", task.ID, "panic", r)
			m.failTask(task, fmt.Sprintf("panic: %v", r))
		}
	}()

	// 启动前复查取消
	if m.syncCancelled(task) {
		m.logger.Info("sync task skipped, cancelled before start", "task_id", task.ID)
		return
	}

	// 排队等待信号量（排队期间可取消）
	if !m.syncAcquireSlot(syncCtx, task) {
		return
	}
	defer func() { <-m.semaphore }()

	// 取得信号量后复查一次
	if m.syncCancelled(task) {
		m.logger.Info("sync task skipped, cancelled while acquiring slot", "task_id", task.ID)
		return
	}

	// 允许 retrying（重启恢复的 retrying 任务继续执行）：一律重置为 syncing 重新开始本轮执行
	if !m.syncMarkStarted(task) {
		return
	}

	m.logger.Info("sync task started", "task_id", task.ID, "direction", task.Direction, "remote", task.Remote)

	// 解析并校验远程配置，然后委托 Executor 执行同步。
	remote, err := m.validateRemote(task.Remote)
	if err != nil {
		m.failTask(task, err.Error())
		return
	}
	if m.executor == nil {
		m.failTask(task, "sync executor not configured")
		return
	}

	// 重试循环（阶段 6 工作项 A）：执行器返回可重试的瞬时错误（网络中断/超时/5xx）时
	// 自动指数退避重试，达 MaxRetries 上限转 failed（错误信息含已重试次数）。
	// 重试等待期间可取消/删除（waitRetryBackoff 监听 syncCtx.Done）；completed 后不再重试。
	m.runSyncWithRetries(syncCtx, task, remote)
}

// syncCancelled 检查任务是否已被取消（持读锁）。
func (m *Manager) syncCancelled(task *SyncTask) bool {
	m.mu.RLock()
	cancelled := task.Status == StatusCancelled
	m.mu.RUnlock()
	return cancelled
}

// syncAcquireSlot 排队等待信号量（排队期间可取消），取得信号量返回 true。
// 排队期间被取消时返回 false（CancelTask 已置 cancelled，这里不 failTask，终态由 CancelTask 写入）。
func (m *Manager) syncAcquireSlot(syncCtx context.Context, task *SyncTask) bool {
	select {
	case m.semaphore <- struct{}{}:
		return true
	case <-syncCtx.Done():
		m.logger.Info("queued sync task cancelled", "task_id", task.ID)
		return false
	}
}

// syncMarkStarted 把任务从 pending/syncing/retrying 重置为 syncing 并落盘，成功返回 true。
// 任务已删除或已进入终态时返回 false（调用方停止执行）。
func (m *Manager) syncMarkStarted(task *SyncTask) bool {
	m.mu.Lock()
	stored, ok := m.tasks[task.ID]
	if !ok ||
		(stored.Status != StatusPending && stored.Status != StatusSyncing && stored.Status != StatusRetrying) {
		m.mu.Unlock()
		return false
	}
	if !transitionTask(task, StatusSyncing) {
		m.mu.Unlock()
		return false
	}
	m.mu.Unlock()
	_ = m.saveTask(task)
	return true
}

// runSyncWithRetries 执行同步并处理可重试瞬时错误（指数退避重试，达 MaxRetries 上限转 failed）。
// attempt 语义：0 = 首次执行；第 N 次重试前先置 retrying 状态 + 退避等待（attempt=N）。
func (m *Manager) runSyncWithRetries(syncCtx context.Context, task *SyncTask, remote *RemoteConfig) {
	maxRetries := m.config.MaxRetries
	var lastErr string
	for attempt := 0; ; attempt++ {
		if attempt > 0 {
			// 进入重试：置 retrying（保留重试计数）+ 指数退避等待（等待期间可取消/删除）
			if !m.markRetrying(task, lastErr) {
				return
			}
			if !m.waitRetryBackoff(syncCtx, task, attempt) {
				return
			}
		}

		var stop bool
		lastErr, stop = m.syncRunOnce(syncCtx, task, remote, lastErr, attempt, maxRetries)
		if stop {
			return
		}
	}
}

// syncRunOnce 执行一次同步并处理结果，返回是否停止重试循环及新的 lastErr。
func (m *Manager) syncRunOnce(syncCtx context.Context, task *SyncTask, remote *RemoteConfig,
	lastErr string, attempt, maxRetries int,
) (string, bool) {
	runResult, runErr := m.executor.Run(syncCtx, task, *remote)

	// 执行器在构造阶段失败（无法创建远程传输等）：无 RunResult，确定性错误，不重试
	if runResult == nil {
		m.syncRunNilResult(task, runErr)
		return lastErr, true
	}

	// 执行中取消：引擎已按 ctx 取消返回 cancelled，走终态收尾（applyRunResult
	// 对已 cancelled 任务不覆盖状态）
	if runResult.Status == StatusCancelled {
		m.finishTask(task, runResult, runErr)
		return lastErr, true
	}

	// 可重试错误（瞬时网络错误）：达上限转 failed；否则记录后进入下一次重试
	// 审查 I-1：上限用持久化计数 task.Retries（markRetrying 每次重试前已自增），
	// 而非循环局部 attempt——重启恢复的 retrying 任务保留 Retries，正确消耗"剩余
	// 预算"，避免跨重启超预算重试（错误文本"已重试 N 次"与 MaxRetries 语义自洽）。
	if runResult.Status == StatusFailed && runResult.Retryable {
		if task.Retries >= maxRetries {
			errMsg := fmt.Sprintf("同步任务已重试 %d 次仍失败: %s", task.Retries, pickErrorText(runResult, runErr))
			m.syncRetryExhausted(task, runResult, runErr, errMsg)
			return lastErr, true
		}
		nextLastErr := pickErrorText(runResult, runErr)
		m.logger.Warn("sync task transient error, will retry",
			"task_id", task.ID, "attempt", attempt+1, "max", maxRetries, "error", nextLastErr)
		return nextLastErr, false
	}

	// 非可重试结果（完成/业务失败/未知状态）：直接收尾
	m.finishTask(task, runResult, runErr)
	return lastErr, true
}

// syncRunNilResult 处理执行器构造阶段失败（无 RunResult，确定性错误，不重试）。
func (m *Manager) syncRunNilResult(task *SyncTask, runErr error) {
	if runErr != nil {
		m.failTask(task, runErr.Error())
	} else {
		m.failTask(task, "sync executor returned no result")
	}
}

// syncRetryExhausted 应用重试耗尽终态（错误改写 + 持久化 + 终态日志）。
func (m *Manager) syncRetryExhausted(task *SyncTask, runResult *RunResult, runErr error, errMsg string) {
	m.applyRunResultWithError(task, runResult, runErr, errMsg)
	if serr := m.saveTask(task); serr != nil {
		m.logger.Error("persist retry-exhausted sync task state, state may be lost on restart",
			"task_id", task.ID, "error", serr)
	}
	m.logger.Error("sync task failed after retries exhausted",
		"task_id", task.ID, "retries", task.Retries, "error", task.Error)
}

// markRetrying 把任务置为 retrying 并持久化重试计数。任务已被取消/删除时返回 false
// （调用方停止重试）。
func (m *Manager) markRetrying(task *SyncTask, lastErr string) bool {
	m.mu.Lock()
	stored, ok := m.tasks[task.ID]
	if !ok || (stored.Status != StatusSyncing && stored.Status != StatusRetrying) {
		// 任务已删除或已进入终态（取消）：不再重试
		m.mu.Unlock()
		return false
	}
	task.Retries++
	if !transitionTask(task, StatusRetrying) {
		m.logger.Warn("markRetrying transition 拒绝", "task_id", task.ID, "cur", stored.Status, "want", StatusRetrying)
		m.mu.Unlock()
		return false
	}
	if lastErr != "" {
		task.Error = lastErr
	}
	task.UpdatedAt = time.Now()
	m.mu.Unlock()
	if err := m.saveTask(task); err != nil {
		m.logger.Error("persist retrying sync task state, state may be lost on restart",
			"task_id", task.ID, "error", err)
	}
	return true
}

// waitRetryBackoff 指数退避等待（第 attempt 次重试前）。等待期间任务被取消/删除
// （syncCtx 取消）时返回 false，调用方停止重试。
func (m *Manager) waitRetryBackoff(syncCtx context.Context, task *SyncTask, attempt int) bool {
	delay := m.retryBackoffDelay(attempt)
	m.logger.Info("sync task waiting before retry",
		"task_id", task.ID, "attempt", attempt, "retries", task.Retries, "delay", delay)
	// 用可停止的 timer（而非 time.After）：任务在长退避等待中被取消时立即停止 timer，
	// 避免定时器泄漏到延迟结束才触发。
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-syncCtx.Done():
		// 任务被取消/删除：终态由 CancelTask/DeleteTask 写入，这里不覆盖
		m.logger.Info("sync task retry cancelled during backoff", "task_id", task.ID)
		return false
	}
}

// retryBackoffDelay 计算第 attempt 次（1-based）重试前的等待延迟。
// 指数退避：base * backoff^(attempt-1)，封顶 base*10（对齐 cloud 重试预算，避免长尾）。
// 审查 M-3：backoff 上界校验（超大/NaN 会导致 float64 乘法溢出为负，time.NewTimer(负)
// 立即触发退化为忙循环），超上界回落默认 2。
func (m *Manager) retryBackoffDelay(attempt int) time.Duration {
	base := m.config.RetryDelay
	if base <= 0 {
		base = 10 * time.Second
	}
	backoff := m.config.RetryBackoff
	if backoff <= 0 || backoff > 100 || math.IsNaN(backoff) {
		backoff = 2
	}
	capDelay := base * 10
	delay := base
	for i := 1; i < attempt; i++ {
		// 乘法前检查：float64 溢出（+Inf）转 int64 为负 → 负 delay 忙循环。先判 cap。
		if float64(delay) >= float64(capDelay)/backoff {
			return capDelay
		}
		delay = time.Duration(float64(delay) * backoff)
	}
	return delay
}

// finishTask 应用终态 RunResult 并持久化（回填进度/状态/错误 + 落盘 + 终态日志）。
func (m *Manager) finishTask(task *SyncTask, runResult *RunResult, runErr error) {
	m.applyRunResult(task, runResult, runErr)
	if err := m.saveTask(task); err != nil {
		m.logger.Error("persist sync task state failed, state may be lost on restart",
			"task_id", task.ID, "error", err)
	}
	m.logTaskResult(task.ID)
}

// applyRunResult 在写锁内回填任务进度/状态/错误（终态）。
func (m *Manager) applyRunResult(task *SyncTask, runResult *RunResult, runErr error) {
	m.applyRunResultWithError(task, runResult, runErr, "")
}

// applyRunResultWithError 在写锁内回填任务进度/状态/错误。
// errorOverride 非空且结果为 failed 时覆盖 Error（用于重试耗尽：保留进度回填但
// 错误改写为"已重试 N 次"）。用 defer 释放写锁，panic 时外层 recover 的 failTask
// 不会自锁（审查 M-6）。
func (m *Manager) applyRunResultWithError(task *SyncTask, runResult *RunResult, runErr error, errorOverride string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	stored, ok := m.tasks[task.ID]
	if !ok {
		// 任务已被删除：不再写状态/对账
		return
	}
	if stored.Status == StatusCancelled {
		// 取消即放弃：终态由 CancelTask 写入，这里不覆盖
		return
	}
	task.FilesTotal = runResult.FilesTotal
	task.FilesDone = runResult.FilesDone
	task.BytesTotal = runResult.BytesTotal
	task.BytesDone = runResult.BytesDone
	task.FilesDeleted = runResult.FilesDeleted
	task.VerifyFailed = runResult.VerifyFailed
	task.Results = runResult.Results
	// 载体计数（W1）：仅在上报时覆盖（未上报保持空，避免 UI 把「无载体概念」显示成「无载体可用」）。
	if len(runResult.Carriers) > 0 {
		task.Carriers = runResult.Carriers
	}
	if !transitionTask(task, runResult.Status) {
		// 终态不可变/非法迁移：保留现状（回填入口已校验 stored.Status 非终态，
		// 理论不可达；防御性拒绝防未来旁路）。
		m.logger.Warn("applyRunResult transition 拒绝", "task_id", task.ID, "cur", task.Status, "want", runResult.Status)
		return
	}

	if errorOverride != "" && task.Status == StatusFailed {
		task.Error = errorOverride
		return
	}

	m.applyRunResultStatus(task, runResult, runErr)
}

// applyRunResultStatus 在写锁内按终态分支回填错误/过期时间/配额释放（调用方须已持 m.mu）。
func (m *Manager) applyRunResultStatus(task *SyncTask, runResult *RunResult, runErr error) {
	switch task.Status {
	case StatusCompleted:
		task.ExpiresAt = time.Now().Add(m.config.TaskTTL)
		task.Error = ""
		m.reconcileQuotaLocked(task)
	case StatusCancelled:
		// 死代码（审查 M-5）：syncCtx 仅被 CancelTask/DeleteTask 取消，二者都已置
		// cancelled 或删除任务，回填入口的 stored.Status==StatusCancelled 已先返回；
		// 保留作防御（执行器未来若自判取消可落到此处）。
		task.Error = runResult.Error
	case StatusFailed:
		switch {
		case runResult.Error != "":
			task.Error = runResult.Error
		case runErr != nil:
			task.Error = runErr.Error()
		default:
			task.Error = "同步失败"
		}
		// 审查 M-2：failed 终态释放预留配额（pull 任务创建时 TryReserve 1GiB 占位）——
		// 不释放会永久钉住配额（failed 不可取消，用户只能手动 DeleteTask 或重启）。
		// 释放后归零防二次释放；磁盘残留由下次周期扫描记账。
		m.releasePullReservedLocked(task)
	default:
		if !transitionTask(task, StatusFailed) {
			return
		}
		if task.Error == "" {
			task.Error = "同步执行器返回未知状态"
		}
		// 同上：未知状态落 failed 也释放预留配额。
		m.releasePullReservedLocked(task)
	}
}

// releasePullReservedLocked 释放 pull 任务失败时的预留配额（调用方须已持 m.mu）。
// 释放后归零防二次释放；磁盘残留由下次周期扫描记账。
func (m *Manager) releasePullReservedLocked(task *SyncTask) {
	if task.Direction == string(DirectionPull) && task.ReservedSize > 0 {
		m.taskQuota(task.Owner).Release(task.ReservedSize, m.quotaCat)
		task.ReservedSize = 0
	}
}

// logTaskResult 记录终态结果日志。
// 按任务 ID 持读锁从 m.tasks 取最新快照再日志，**不直接使用执行器的 task 指针**——
// 该指针与 m.tasks 内对象同引用，而 InjectResultsForTest 等测试路径会在持写锁时修改
// 同一对象（Status/Error/Results）；若锁外直接读指针字段，与写者构成 DATA RACE
// （CI 实测：logTaskResult 读 task.Error vs InjectResultsForTest 写，见 manager.go:1027）。
func (m *Manager) logTaskResult(taskID string) {
	m.mu.RLock()
	stored, ok := m.tasks[taskID]
	if !ok {
		m.mu.RUnlock()
		return
	}
	status, id, files, bytes, errMsg := stored.Status, stored.ID, stored.FilesDone, stored.BytesDone, stored.Error
	m.mu.RUnlock()

	switch status {
	case StatusCompleted:
		m.logger.Info("sync task completed",
			"task_id", id, "files", files, "bytes", bytes)
	case StatusCancelled:
		m.logger.Info("sync task cancelled during execution", "task_id", id)
	case StatusFailed:
		m.logger.Error("sync task failed", "task_id", id, "error", errMsg)
	}
}

// pickErrorText 从 RunResult/error 中取错误文本（优先 RunResult.Error）。
func pickErrorText(runResult *RunResult, runErr error) string {
	if runResult != nil && runResult.Error != "" {
		return runResult.Error
	}
	if runErr != nil {
		return runErr.Error()
	}
	return "同步失败"
}

// reconcileQuotaLocked 按 BytesDone 对账预留配额（调用方须持有写锁）。
// pull 方向本地落盘：预留占位 → 收敛到实际写入字节。
// 恢复任务（Restored）不重新 TryReserve：启动时 StorageManager 已按磁盘扫描记账
// （pkg/storage/capacity/manager.go ScanAndRecalculate），否则磁盘已记账字节被二次预留、配额虚高
// 瞬时 507（审查 I-2）。
func (m *Manager) reconcileQuotaLocked(task *SyncTask) {
	if task.Direction != string(DirectionPull) {
		return // push 方向本地不预留
	}
	if task.Restored {
		task.ReservedSize = task.BytesDone // 磁盘扫描已记账，仅记录实际大小，不动 quota
		return
	}
	q := m.taskQuota(task.Owner) // P4/P5：按 owner 解析（resolver 未注入时回退全局 quota）
	if m.config.PerFileReserve {
		// 逐文件 guard 模式：每个文件已在写前 TryReserve(size) 并 Commit 入账（Executor 侧），
		// 此处 completed 只须释放创建期的占位预留（ReservedSize），**不**再按 BytesDone 收敛
		// ——否则占位 P + guard 逐文件 F 已成 committed，delta(actual=F,P)−P 会把 guard 已入账
		// 的 F 再扣掉成 0（双计；实际应保留 F 作为磁盘真实占用）。释放占位后归零防二次释放。
		if reserved := task.ReservedSize; reserved > 0 {
			q.Release(reserved, m.quotaCat)
			task.ReservedSize = 0
		}
		task.ReservedSize = task.BytesDone // 记录实际大小（仅记账字段，不代表 quota 预留）
		return
	}
	reserved := task.ReservedSize
	actual := task.BytesDone
	delta := actual - reserved
	switch {
	case delta > 0:
		if err := q.TryReserve(delta, m.quotaCat); err != nil {
			// 存储不足，无法容纳实际大小：释放旧占位，任务失败（不破坏已写入文件）
			if reserved > 0 {
				q.Release(reserved, m.quotaCat)
			}
			task.ReservedSize = 0
			if !transitionTask(task, StatusFailed) {
				return
			}
			task.Error = "storage full after sync"
			return
		}
		task.ReservedSize = actual
	case delta < 0:
		q.Release(-delta, m.quotaCat)
		task.ReservedSize = actual
	}
}

// failTask 将任务标记为失败并释放预留配额。
func (m *Manager) failTask(task *SyncTask, errMsg string) {
	m.mu.Lock()
	if task.Status == StatusFailed || task.Status == StatusCompleted || task.Status == StatusCancelled {
		m.mu.Unlock()
		return
	}
	if task.ReservedSize > 0 {
		m.taskQuota(task.Owner).Release(task.ReservedSize, m.quotaCat)
		task.ReservedSize = 0
	}
	if !transitionTask(task, StatusFailed) {
		m.mu.Unlock()
		return
	}
	task.Error = errMsg
	m.mu.Unlock()
	if m.OnTaskFailed != nil {
		m.OnTaskFailed(task.ID, errMsg)
	}
	if err := m.saveTask(task); err != nil {
		m.logger.Error("persist failed sync task state, state may be lost on restart",
			"task_id", task.ID, "error", err)
	}
	m.logger.Error("sync task failed", "task_id", task.ID, "error", errMsg)
}

// saveTask 持久化单个任务，返回写盘错误（终态调用方必须显式处理）。
func (m *Manager) saveTask(t *SyncTask) error {
	m.mu.RLock()
	_, exists := m.tasks[t.ID]
	m.mu.RUnlock()
	if !exists {
		m.logger.Debug("skip persisting deleted sync task", "id", t.ID)
		return nil
	}
	m.mu.RLock()
	data, err := json.Marshal(t)
	m.mu.RUnlock()
	if err != nil {
		m.logger.Warn("failed to marshal sync task", "id", t.ID, "error", err)
		return err
	}
	persistDir := m.persistDirFor(t.Owner)
	if persistDir == "" {
		m.logger.Warn("租户不可用，跳过任务持久化", "id", t.ID, "owner", t.Owner)
		return fmt.Errorf("tenant unavailable for task %s", t.ID)
	}
	if err := os.MkdirAll(persistDir, 0755); err != nil {
		m.logger.Warn("创建持久化目录失败", "dir", persistDir, "error", err)
		return err
	}
	if err := os.WriteFile(filepath.Join(persistDir, t.ID+".json"), data, 0644); err != nil {
		m.logger.Warn("failed to persist sync task", "id", t.ID, "error", err)
		return err
	}
	return nil
}

// recoverTasks 从磁盘恢复任务，仅重启 syncing/retrying 状态（pending 不自动启动）。
// 遍历全部租户的 meta/sync 目录（listTenants 磁盘扫描，非内存缓存），按任务落盘目录
// 逐租户读取。retrying 任务（重试等待/重试执行中崩溃）与 syncing 一样中断续执行，
// 保留已累计的重试计数。
func (m *Manager) recoverTasks() {
	recovered := 0
	restarted := 0
	for _, tenant := range m.listTenants() {
		persistDir := m.persistDirFor(tenant)
		if persistDir == "" {
			continue
		}
		entries, err := os.ReadDir(persistDir)
		if err != nil {
			continue
		}
		tenantRecovered, tenantRestarted := m.recoverTaskEntries(persistDir, entries)
		recovered += tenantRecovered
		restarted += tenantRestarted
	}
	if recovered > 0 {
		m.logger.Info("sync tasks recovered", "count", recovered, "restarted", restarted)
	}
}

// recoverTaskEntries 恢复目录下全部持久化任务文件，返回恢复/重启计数。
func (m *Manager) recoverTaskEntries(persistDir string, entries []os.DirEntry) (recovered, restarted int) {
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		fileRecovered, fileRestarted := m.recoverTaskFile(persistDir, e.Name())
		if fileRecovered {
			recovered++
		}
		if fileRestarted {
			restarted++
		}
	}
	return
}

// recoverTaskFile 读取并恢复单个持久化任务文件，返回是否恢复、是否重启执行。
func (m *Manager) recoverTaskFile(persistDir, name string) (recovered, restarted bool) {
	data, err := os.ReadFile(filepath.Join(persistDir, name))
	if err != nil {
		m.logger.Warn("failed to read persisted sync task, skipping", "file", name, "error", err)
		return false, false
	}
	var task SyncTask
	if err := json.Unmarshal(data, &task); err != nil {
		m.logger.Warn("failed to unmarshal persisted sync task, skipping", "file", name, "error", err)
		return false, false
	}
	// 重启后 StorageManager 已按磁盘扫描校准计数器，任务不再持有预留（防二次释放）
	task.ReservedSize = 0
	task.Restored = true // 完成对账时不再 TryReserve（审查 I-2）
	m.mu.Lock()
	m.tasks[task.ID] = &task
	m.mu.Unlock()

	if task.Status == StatusSyncing || task.Status == StatusRetrying {
		m.logger.Info("restarting interrupted sync task", "task_id", task.ID, "remote", task.Remote, "retries", task.Retries)
		m.mu.Lock()
		m.running[task.ID] = true
		m.mu.Unlock()
		m.wg.Add(1)
		go m.startRecoveredTask(&task, m.taskRecoverAfter(task.Owner, task.Remote)) //nolint:gosec
		return true, true
	}
	return true, false
}

// taskRecoverAfter 返回某持久化同步任务恢复前需等待的用户卷恢复门（nil ⇒ 无依赖）。
// 仅 remote.kind=volume（本机卷，含用户卷）需要等对应 (owner, volume) 恢复完成；
// direct/mesh 对端任务不依赖本机用户卷恢复（不被启动扫描阻塞）。
func (m *Manager) taskRecoverAfter(owner, remoteName string) <-chan struct{} {
	if m.recoverGate != nil {
		rc, ok := m.remotes[remoteName]
		if ok && rc.KindOrDirect() == RemoteKindVolume && rc.Volume != "" {
			return m.recoverGate(owner, rc.Volume)
		}
		return nil
	}
	return m.recoverAfter
}

// startRecoveredTask 在调用方已 wg.Add(1) 后等待恢复门（可被 Stop 中断）再执行任务；
// executeSync 自带 wg.Done（未进入 executeSync 的取消路径在此补 Done）。
func (m *Manager) startRecoveredTask(task *SyncTask, gate <-chan struct{}) {
	if gate != nil {
		select {
		case <-gate:
		case <-m.stopCleanup:
			m.mu.Lock()
			delete(m.running, task.ID)
			m.mu.Unlock()
			m.wg.Done()
			return
		}
	}
	m.executeSync(context.Background(), task)
}

// cleanupExpiredOnce 清理超过 TTL 的终态任务，返回清理数量。
func (m *Manager) cleanupExpiredOnce() int {
	now := time.Now()
	m.mu.Lock()
	type expiredTask struct{ id, owner string }
	var expired []expiredTask
	for id, t := range m.tasks {
		switch t.Status {
		case StatusCompleted, StatusFailed, StatusCancelled:
		default:
			continue
		}
		if now.After(t.UpdatedAt.Add(m.config.TaskTTL)) {
			expired = append(expired, expiredTask{id: id, owner: t.Owner})
			delete(m.tasks, id)
		}
	}
	m.mu.Unlock()

	for _, et := range expired {
		if persistDir := m.persistDirFor(et.owner); persistDir != "" {
			_ = os.Remove(filepath.Join(persistDir, et.id+".json"))
		}
	}
	if len(expired) > 0 {
		m.logger.Info("expired sync tasks cleaned up", "count", len(expired))
	}
	return len(expired)
}

func (m *Manager) cleanupExpired() {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			m.cleanupExpiredOnce()
		case <-m.stopCleanup:
			m.cleanupExpiredOnce()
			return
		}
	}
}

// Stop 停止后台清理 goroutine 并等待执行中的任务退出（最多 30 秒）。
// 多次调用安全。
func (m *Manager) Stop() {
	m.closeOnce.Do(func() {
		close(m.stopCleanup)
		done := make(chan struct{})
		go func() {
			m.wg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			m.logger.Warn("sync manager Stop timed out waiting for goroutines")
		}
	})
}

// newSyncTaskID 生成唯一同步任务 ID（sync-<8hex>-<counter>）。
func newSyncTaskID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	syncIDCounter.mu.Lock()
	syncIDCounter.n++
	n := syncIDCounter.n
	syncIDCounter.mu.Unlock()
	return fmt.Sprintf("sync-%s-%d", hex.EncodeToString(b), n)
}

var syncIDCounter struct {
	mu sync.Mutex
	n  int64
}

// VolumeInUse 判定指定卷名是否被该 owner 的活跃同步任务引用（U3：用户卷删除前检查）。
// 活跃 = pending/syncing/retrying（进行中或排队）；completed/failed/cancelled 不阻塞删除。
//
// 判定依据：任务.Remote（sync_remote 名）对应的远端配置 Volume 字段 == 卷名
// （kind=baidupcs 的远端用 volume 指本机卷；用户卷 remote 名 = 卷名约定，见 U3）。
// owner 过滤：只查该 owner 可见任务（跨 owner 任务不引用本 owner 的用户卷）。
func (m *Manager) VolumeInUse(owner, volumeName string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, t := range m.tasks {
		if !authn.OwnerVisible(t.Owner, owner) {
			continue
		}
		switch t.Status {
		case StatusPending, StatusSyncing, StatusRetrying:
		default:
			continue // completed/failed/cancelled 不阻塞删除
		}
		rc, ok := m.remotes[t.Remote]
		if ok && rc.Volume == volumeName {
			return true
		}
	}
	return false
}
