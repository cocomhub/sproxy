// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// 写入事务的哨兵错误。除 ErrNoStorage/ErrInvalidSize（定义于 selector.go）外，
// 这些错误都是**可识别的降级信号**：调用方（CachedFS）据此在尚未消费输入流时
// fail-open 直连远端，而不是把缓存层的局部失败升级为用户可见错误。
var (
	// ErrPoolClosed 表示缓存池已关闭，不再接受写入与度量更新。
	ErrPoolClosed = errors.New("cache: 缓存池已关闭")
	// ErrInvalidRef 表示条目身份不可安全落盘（见 EntryRef.Validate）。
	ErrInvalidRef = errors.New("cache: 非法缓存条目身份")
	// ErrEntryTooLarge 表示本次写入超过单条目字节上限（Config.MaxEntryBytes）或
	// 所选存储盘的可用预算（声明大小 + 盘剩余额度）。
	ErrEntryTooLarge = errors.New("cache: 条目超过单条目/存储盘允许的大小上限")
	// ErrLocalNameTooLong 表示本地物理名（含中间文件后缀）超过文件系统段名上限。
	ErrLocalNameTooLong = errors.New("cache: 本地物理名过长")
	// ErrPathConflict 表示目标物理路径已存在且不属于本条目，或存在仅大小写不同的
	// 同名项（大小写不敏感文件系统上会互相覆盖）。
	ErrPathConflict = errors.New("cache: 目标路径存在物理名冲突")
	// ErrWriteHandleDone 表示写句柄已提交或已中止，不能再写。
	ErrWriteHandleDone = errors.New("cache: 写句柄已结束")
	// ErrInvalidState 表示条目状态非法（只允许 clean/awaiting_upload/unverified）。
	ErrInvalidState = errors.New("cache: 非法条目状态")
	// ErrRebuilding 表示启动重建正在进行，池暂不接受任何写入/变更。
	//
	// 这是**可识别的降级信号**：重建只在池对外暴露之前执行，因此正常装配下不会出现；
	// 若出现（装配顺序错误或并发调用），调用方应 fail-open 直连远端，不要把它当致命错误。
	ErrRebuilding = errors.New("cache: 缓存池正在启动重建")
	// ErrAwaitingUploadPending 表示清空请求命中尚未补传的 awaiting_upload 条目，且调用方未要求
	// force 丢弃。调用方据此返回「待补传条数」（Pending 计数随错误返回），**不删除任何条目**。
	ErrAwaitingUploadPending = errors.New("cache: 存在待补传的 awaiting_upload 条目")
	// ErrAlreadyBuilt 表示启动重建已完成，运行期再次调用被拒绝（二次重建会删除在途
	// staging 中间文件，破坏正在进行的写事务）。
	ErrAlreadyBuilt = errors.New("cache: 启动重建已执行过（只允许一次）")
)

const (
	// stagingNamespace 是中间文件的专属目录（保留前缀 .sproxy-，远端路径不可能命中）。
	// 中间文件与目标文件同盘，保证 rename 不跨文件系统。
	stagingNamespace = ".sproxy-staging"
	// stagingInfix 是中间文件名中的标记段：<basename>.sproxy-staging.<nonce>.tmp。
	stagingInfix = ".sproxy-staging."
	// stagingSuffix 是中间文件后缀。
	stagingSuffix = ".tmp"
	// stagingNonceHex 是随机名长度（8 字节 → 16 个 hex 字符）。
	stagingNonceHex = 16
	// maxSegmentBytes 是文件系统单个路径段的字节上限（与 storage.ValidSegmentName 一致）。
	maxSegmentBytes = 255
)

// stagingOverhead 是中间文件在目标段名之上追加的字节数（.sproxy-staging.<nonce>.tmp）。
const stagingOverhead = len(stagingInfix) + stagingNonceHex + len(stagingSuffix)

// Config 是缓存池的构造参数。
//
// MaxEntryBytes <= 0 表示不限制单条目大小；Watermark/ReserveMin 直接交给选盘器
// （见 SelectorOptions）。Storages 的 Used 字段只作选盘器的初始快照，Open 后以
// 状态库条目为准重建记账（见 Open）。Policy 由装配层填充**仅供其自身取用**：
// 按裁决，策略判定发生在消费层 CachedFS，Pool 不在写入路径重复判定。
type Config struct {
	Storages   []Storage
	Store      *Store
	Policy     *Policy
	Watermark  float64
	ReserveMin int64
	// MaxEntryBytes 是单条目字节上限（<=0 表示不限制）。
	MaxEntryBytes int64
	// Volumes 是本池服务的卷名集合（装配层据配置给出）。布局 v1 起物理名首段即卷名，
	// 启动重建按首段**确定性**归属卷（可接受集合 = 本声明 ∪ 状态库记录里出现的卷，
	// 覆盖 `declared==0` 的用户卷专用池），无需启发式推断。
	//   - 空集合 ⇒ 新布局条目仍按首段归属；仅**旧布局**文件无法归属（并打 Warn）。
	//   - 旧布局一次性迁移的归属仍只看本声明（单卷直接归属，多卷只接受唯一可推断者）。
	Volumes []string
	// RebuildPause 是启动重建每处理一批文件后的停顿（0 = 只让出调度、不停顿）。
	// 用于大池启动时避免长时间独占磁盘/CPU。
	RebuildPause time.Duration
	// PinLease 是单次 Pin 的读保护租约（<=0 使用 DefaultPinLease）。
	// 租约到期后 pin 自动失效（见 evict.go），防止调用方忘记 Unpin 的引用计数把条目永久钉死。
	PinLease time.Duration
}

// reservation 是一条在途预留：BeginWrite 选盘后立即记账，Commit/Abort 时释放。
type reservation struct {
	storage int
	size    int64
}

// cacheRoot 是一块缓存盘的本地根：绝对路径 + 持有的 os.Root 目录句柄。
//
// 安全边界（**所有条目 IO 的唯一入口**）：MkdirAll/OpenFile/Rename/Remove/Lstat/ReadDir/Walk
// 一律相对 h 执行。句柄在 Open 时打开并持有到 Pool.Close——启动校验之后即便根目录被换成
// 符号链接（或被移走），写路径仍落在原始目录，绝不被重定向到根外；os.Root 另保证相对路径
// 的任何分量都不会经符号链接逃逸出根。
//
// path 只用于诊断/错误信息与 Pool.Root 回显，**不得**用于条目 IO（那正是本类型要消除的
// path-based 逃逸面）。句柄必须显式 Close：不依赖 os.Root 的 GC 最终化时机——目录 fd 的
// 回收时机不确定，测试/装配（尤其 Windows 的 t.TempDir 清理）需要确定性关闭。
type cacheRoot struct {
	path string
	h    *os.Root
	// dir 是同一盘根的**原始目录句柄**：Unix 读路径用它的 fd 做 openat2/逐段 openat
	// （判定与打开同一次系统调用，不存在 Lstat→Open 的 TOCTOU 窗口）。与 h 同时打开、
	// 同时关闭；上层写/改名/淘汰仍走 h（os.Root 的路径围栏）。
	dir *os.File
	// pool 是所属池（用于把「自动清理的空目录数」计入池级观测）。
	//
	// 为什么挂在 cacheRoot 上：pruneEmptyParents 是**每次删除后自动触发**的（evict/purge/
	// 失效/staging abort/写句柄 abort/重建），调用点众多；把计数放在这里可以避免给每个
	// 调用点加参数，且保持「删除即检查」的单一实现不被分散。
	pool *Pool
}

// open 按 "/" 分隔的 root 相对名打开条目文件。
func (r *cacheRoot) open(rel string) (*os.File, error) { return r.h.Open(rel) }

// openNoFollow 打开读路径条目文件并拒绝符号链接（实现见 root_open_*.go：
// Linux=openat2、其他 Unix=逐段 openat、Windows/js=Lstat+Open）。
func (r *cacheRoot) openNoFollow(rel string) (*os.File, error) { return r.openNoFollowPlatform(rel) }

// openEntryNames 按序打开条目可能存在的物理名（新布局在前，见 entryLocalNames），返回
// 首个成功打开的句柄与所用相对名。全部不存在时返回最后一个 ErrNotExist。
//
// 旧布局迁移失败的 awaiting_upload（LegacyPath）由此获得读路径双路径兜底：新路径不存在时
// 回落到不含卷名段的旧路径。
func openEntryNames(root *cacheRoot, e Entry) (*os.File, string, error) {
	names := entryLocalNames(e)
	var firstErr error
	for _, rel := range names {
		f, oerr := root.openNoFollow(filepath.FromSlash(rel))
		if oerr == nil {
			return f, rel, nil
		}
		if firstErr == nil {
			firstErr = oerr
		}
	}
	return nil, "", firstErr
}

// abs 把 root 相对名拼成绝对路径（仅用于错误信息/日志，不用于 IO）。
func (r *cacheRoot) abs(rel string) string {
	if rel == "" || rel == "." {
		return r.path
	}
	return filepath.Join(r.path, filepath.FromSlash(rel))
}

// closeCacheRoots 关闭给定的盘根句柄（逐个汇总错误）。构造失败的清理路径与 Pool.Close 共用。
func closeCacheRoots(roots map[int]*cacheRoot) error {
	var errs []error
	for _, root := range roots {
		if root.dir != nil {
			if cerr := root.dir.Close(); cerr != nil {
				errs = append(errs, fmt.Errorf("cache: 关闭盘根目录句柄 %q: %w", root.path, cerr))
			}
		}
		if cerr := root.h.Close(); cerr != nil {
			errs = append(errs, fmt.Errorf("cache: 关闭盘根句柄 %q: %w", root.path, cerr))
		}
	}
	return errors.Join(errs...)
}

// Pool 是缓存池门面：条目状态、选盘记账与写入事务的唯一入口，并发安全。
//
// 并发与锁纪律：mu 只保护内存记账（accounted/available/pending/closed），
// Store 与 Selector 各自持有自己的锁，锁序恒为 mu → Store.mu/Selector.mu。
// **文件 IO（探测、建中间文件、fsync、rename、删除）一律在 mu 之外执行**，
// 与 BudgetLRU「返回待删列表、由调用方在锁外删除」的模式一致。
type Pool struct {
	cfg   Config
	sel   *Selector
	store *Store
	// roots 是「盘索引 → 已打开的盘根」的不可变映射（Open 后只读，可无锁并发访问）。
	// 根目录打开失败的盘（启动时未挂载/不可访问）**不在此表内**：该盘整体禁用（选盘器已
	// 标记不可用），其状态库记录由重建原样保留（与 Rebuild 的盘级容错一致）。
	roots map[int]*cacheRoot
	// reachability 是**可选**的「源可达性」判定（未注入 ⇒ 全部可达，零回归）。
	//
	// 用途：淘汰时让「源已不可解析」的条目**优先于 LRU** 被清掉。生产背景（2026-12-04）：
	// 重复容器/外部删除会留下「无归属」的缓存副本（`unresolved`），它们不可读、纯占容量，
	// 但旧实现只按 LRU 等容量压力慢慢挤，缓存长期不满水位时一直驻留。
	// 见 docs/designs/2026-12-04-cache-unresolved-origin-and-convergence.md。
	reachability ReachabilityJudge

	mu        sync.Mutex
	closed    bool
	accounted map[int]int64 // 每块盘已记账字节（含在途预留）
	available map[int]int64 // 每块盘最近一次探测到的可用字节（<0 = 未知）
	pending   map[uint64]reservation
	nextResID uint64
	// pins 是文件级读保护（键与 Selector 的文件亲和键相同：(owner, volume, path)）。
	// 条目被任一读者 pin 期间整组不可淘汰；租约到期自动失效（见 evict.go）。
	pins     map[affinityKey]pinState
	pinLease time.Duration
	// deleting 是「数据文件已开始删除、尚未摘状态」的 file 级栅栏（受 mu 保护）：
	// 读路径 openPinnedEntry 命中 deleting ⇒ 视为 miss（回源），避免返回正在删除的旧内容。
	// value 是**并发删除操作计数**：两个 purge/invalidate 同时命中同一文件时，先完成者
	// 不能清掉仍在删除中的栅栏。
	deleting map[affinityKey]int

	// rebuildMu 串行化启动重建：重建会整体改写状态库与记账，两次并发会互相覆盖；
	// 独立于 mu，使重建期间 Lookup/BeginWrite 不必等整盘扫描（盘级扫描在 mu 外进行）。
	rebuildMu sync.Mutex
	// built 标记启动重建已完成（受 mu 保护）：运行期二次 Rebuild 会删在途 staging，
	// 因此只允许一次（见 Rebuild / ErrAlreadyBuilt）。
	built bool
	// rebuilding 标记重建进行中（原子读，供写入入口在 mu 之外快速拒绝）。
	rebuilding atomic.Bool
	// rebuildEpoch 在每次重建**开始时**递增。淘汰的「锁外收集 → 锁内摘除」窗口用它在
	// 锁内比对：若窗口内发生过重建（哪怕已结束、rebuilding 已复位），本批候选作废
	// （重建可能已改写状态库/记账，按旧候选摘除会误删）。
	rebuildEpoch atomic.Uint64
	// evictSliceBudget 是淘汰「单次持锁时间片」的预算（0 = 内置 `evictLockBudget`；
	// 负数 = 预算恒已耗尽，只供测试注入「切片开头就超预算」的停顿场景）。
	// 实例字段而非包级变量：并行用例互不影响。
	evictSliceBudget time.Duration
	// evictWindowHook 在淘汰的锁外收集阶段之后、重新上锁之前被调用（生产恒为 nil）：
	// 只供测试注入「窗口内 Close/Rebuild/换卷」等确定性竞态。
	evictWindowHook func()
	// rebuildHook 在重建开始（rebuilding 已置位、尚未扫盘）时被调用，供测试注入确定性
	// 观察点（生产恒为 nil）。实例字段而非包级变量，并行用例互不影响。
	rebuildHook func()
	// verify 是后台新鲜度核对 worker（生命周期见 verify.go 的 StartVerify/StopVerify）。
	// 受 mu 保护：启停只在锁内改指针，轮次内部自行加池锁、在锁外做远端 IO。
	verify *VerifyWorker
	// verifyDone 是最近一次运行的 done 通道（注销后仍保留，供 VerifyRunning 探测
	// 「已注销但 goroutine 尚未退出」的窗口）。受 mu 保护。
	verifyDone chan struct{}
	// flusher 是状态库合并落盘 worker（与池同生命周期：Open 启动、Close 停止）。
	// 受 mu 保护。
	flusher *flusherWorker
	// accessSeen 是某条目最近一次已写进状态库的 accessAt（Unix 秒；0 = 未知）。
	// 读命中据此做秒级节流，避免热路径上每个请求都去改状态库。受 mu 保护。
	accessSeen map[affinityKey]int64
	// stats 是本池的进程内累计指标（原子计数，见 stats.go）。字段为值、恒以 *Pool
	// 访问，不复制，故内含的原子类型与直方图切片不会被拷贝破坏。
	stats cacheStats
	// commitPutFn 覆盖 commitEntry 的状态库写入（生产恒 nil = p.store.Put）。仅测试用来
	// 注入 Put 失败，锁定「先 Put 成功、后调整记账」的顺序（I4：先记账再 Put 失败会让
	// 账本与状态库长期漂移）。实例字段而非包级变量，并行用例互不影响。
	commitPutFn func(Entry) error
}

// Open 校验配置并构造缓存池。
//
// 文件系统 IO 只有一项：为每块盘 `os.OpenRoot` 打开并**持有**根目录句柄（此后全部条目
// IO 相对该句柄执行，见 cacheRoot）。盘根目录尚不存在时先创建（保持既有「懒建缓存目录」
// 语义）；创建/打开失败（路径被普通文件占用、无权限属主变更、未挂载等）**不使 Open 失败**：
// 该盘被排除出池并标记选盘器不可用，其状态库记录原样保留（缓存是加速层，不得阻断启动；
// 与 Rebuild 的盘级容错同口径）。
//
// **全盘都不可打开时同样不返回错误**：返回「零根池（全盘 Unavailable）」，此后 BeginWrite
// 自然以 ErrNoStorage fail-open、Rebuild 经 retainUnjudgeable 原样保留记录。只有纯配置错误
// （无状态库/无盘/负上限）才返回 error——装配层无须为此把启动降级成 fail-closed panic。
//
// 已用字节（驱动水位选盘）以状态库条目为权威重建：遍历快照累加各盘条目大小，
// 因此 Config.Storages[].Used 会被覆盖（它只是调用方给出的初始快照）。这样
// 「状态库里有条目、盘上确有文件」与「重建后新发现的文件经 Commit 入账」都不会
// 重复或漏记。
func Open(cfg Config) (*Pool, error) {
	if err := validateOpenConfig(cfg); err != nil {
		return nil, err
	}
	roots, storages, err := openStorages(cfg.Storages)
	if err != nil {
		return nil, err
	}
	if len(roots) == 0 {
		slog.Warn("缓存池所有存储盘根目录都不可打开：本池降级为无缓存能力（缓存是加速层，继续启动）",
			"state_path", cfg.Store.path, "storages", len(storages))
	}
	p := &Pool{
		cfg:       cfg,
		sel:       NewSelector(storages, SelectorOptions{Watermark: cfg.Watermark, ReserveMin: cfg.ReserveMin}),
		store:     cfg.Store,
		roots:     roots,
		accounted: make(map[int]int64, len(roots)),
		available: make(map[int]int64, len(roots)),
		pending:   make(map[uint64]reservation),
		pins:      make(map[affinityKey]pinState),
		deleting:  make(map[affinityKey]int),
		pinLease:  pinLeaseOrDefault(cfg.PinLease),
	}
	p.stats.hitLatency = newHitLatencyHistogram()
	p.seedRootAccounting(storages)
	p.seedAccounting()
	p.mu.Lock()
	for idx := range p.accounted {
		p.syncUsageLocked(idx)
	}
	p.mu.Unlock()
	p.StartFlusher(DefaultFlushInterval)
	// 回填 cacheRoot.pool：`pruneEmptyParents` 是**每次删除后自动触发**的（evict/purge/失效/
	// staging abort/写句柄 abort/重建），计数挂在这里可避免给每个调用点加参数。
	for _, r := range p.roots {
		if r != nil {
			r.pool = p
		}
	}
	return p, nil
}

// validateOpenConfig 校验 Open 的纯配置约束（不做任何 IO）。
func validateOpenConfig(cfg Config) error {
	switch {
	case cfg.Store == nil:
		return errors.New("cache: 未提供状态库")
	case len(cfg.Storages) == 0:
		return errors.New("cache: 未提供任何存储盘")
	case cfg.MaxEntryBytes < 0:
		return fmt.Errorf("cache: 单条目上限不能为负: %d", cfg.MaxEntryBytes)
	}
	return nil
}

// openStorages 规范化盘列表并为每块盘打开根句柄：返回「盘索引 → 已打开根」与去重后的盘
// 描述（含被标记不可用者，供选盘器跳过）。重复 Index 只认首次出现者（与选盘器一致）。
// 盘根打开失败只标记该盘不可用；全部盘都不可用**不是错误**（返回零根表，由 Open 降级）。
// 配置错误（空根/重复根）返回 error 前关闭已打开的句柄（不泄漏目录 fd）。
func openStorages(in []Storage) (map[int]*cacheRoot, []Storage, error) {
	roots := make(map[int]*cacheRoot, len(in))
	seenIndex := make(map[int]struct{}, len(in))
	seenRoots := make(map[string]struct{}, len(in))
	storages := make([]Storage, 0, len(in))
	for _, st := range in {
		if strings.TrimSpace(st.Root) == "" {
			return nil, nil, errors.Join(fmt.Errorf("cache: 存储盘 %d 的根目录为空", st.Index), closeCacheRoots(roots))
		}
		if _, dup := seenIndex[st.Index]; dup {
			continue
		}
		seenIndex[st.Index] = struct{}{}
		clean := filepath.Clean(st.Root)
		if _, dup := seenRoots[clean]; dup {
			return nil, nil, errors.Join(fmt.Errorf("cache: 存储盘根目录重复: %q", st.Root), closeCacheRoots(roots))
		}
		seenRoots[clean] = struct{}{}
		st.Root = clean
		root, err := openCacheRoot(clean)
		if err != nil {
			// 盘级异常：排除该盘（不注册根、标记选盘器不可用），记录保留。
			slog.Warn("缓存盘根目录不可打开，本池跳过该盘（缓存是加速层，不阻断启动）",
				"storage", st.Index, "root", clean, "error", err)
			st.Unavailable = true
			storages = append(storages, st)
			continue
		}
		roots[st.Index] = root
		storages = append(storages, st)
	}
	return roots, storages, nil
}

// seedRootAccounting 初始化各已打开盘的记账与最近一次探测值（未打开的盘不参与记账）。
func (p *Pool) seedRootAccounting(storages []Storage) {
	for _, st := range storages {
		if _, open := p.roots[st.Index]; !open {
			continue
		}
		p.accounted[st.Index] = 0
		p.available[st.Index] = -1
		if st.AvailableKnown {
			p.available[st.Index] = st.Available
		}
	}
}

// openCacheRoot 打开盘根目录句柄；目录尚不存在时先创建再重试。
//
// 为什么允许懒创建：首次装配时缓存盘目录通常还不存在（既有行为由中间文件目录懒建）。这里
// 把「建目录 + 打开句柄」提前到 Open，使条目 IO 不再走 path-based 接口（见 cacheRoot）。
// 创建失败（路径被普通文件占用/无权限/未挂载等）⇒ 返回错误，由 Open 把该盘标记为不可用并
// 保留其记录（不会被当成「空盘」对账掉）。
func openCacheRoot(path string) (*cacheRoot, error) {
	// 目录尚不存在时先创建（保持既有「懒建缓存目录」语义）并落实**独占**（Unix 0700 /
	// Windows 保护 DACL），随后做**启动期独占校验**：读路径在无 openat 的平台（Windows/js）
	// 退化为 Lstat→Open，其 TOCTOU 窗口由「盘根只允许服务账号写」兜底。校验失败 ⇒ 该盘
	// 不可用（缓存是加速层，不阻断启动，与其它盘级异常同口径）。父目录的可写性不由本函数
	// 校验，部署前提见 docs/config.md（盘根的父目录同样必须独占）。
	if err := ensureRootDir(path); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	dir, derr := os.Open(path)
	if derr != nil {
		_ = root.Close()
		return nil, fmt.Errorf("cache: 打开盘根目录句柄 %q: %w", path, derr)
	}
	return &cacheRoot{path: path, h: root, dir: dir}, nil
}
