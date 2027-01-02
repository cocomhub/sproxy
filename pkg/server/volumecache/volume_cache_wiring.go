// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// volume_cache_wiring.go 是「远程卷本地缓存卷」的装配接线（设计
// docs/designs/2026-11-27-remote-cache-volume.md §4.2/§5）：
//
//  1. 按 `cache_pools` 构造缓存池：`cache.Open → Rebuild → 启动后台淘汰 worker`，
//     池状态库落 `<storage_root>/meta/cache/<pool>.json`；每块 cache 盘用
//     `pkg/server/filelock` **非阻塞**加跨进程互斥——已被其它进程占用 ⇒ 禁用该池并继续
//     启动（绝不阻塞、绝不无锁共用）；Windows 无 flock 等价 ⇒ 启动日志显式声明无互斥。
//  2. 把 `capacity.SetFSDecorator` 注入**整卷唯一入口** `capacity.WrapStorageVolume`
//     （任务 9 的进程级 setter），使配置卷 / 用户卷 / secretdata / 恢复卷 4 个装配入口
//     零改动自动继承，且卷 FS 仍只取一次（R27 预算不上调）。
//  3. 生命周期：池完成 Open+Rebuild 之后才安装 decorator（`WrapStorageVolume` 在装配
//     过程中**取到 raw 就立即**调用装饰器——晚装会让本轮装配的卷漏接）；关闭时**首先**
//     `SetFSDecorator(nil)`（此后新请求不再进缓存层），再 cancel ctx、停 worker、关闭池
//     （Flush 状态库）、最后释放文件锁。
//
// 装饰语义（设计 §5.2）：
//   - 卷未声明 `extra.cache` 或 `enabled: false` ⇒ 返回 raw（纯透传，零回归）；
//   - 私密卷（`volumePrivate`：secretdata 或非直链外部卷）默认不缓存内容，
//     `extra.cache.persist_private: true` 才允许；**密文容器前缀**（`type: secretdata`
//     的 `extra.target: <卷>/<owner>/<桶>/<子路径>`，或装配词汇 `extra.source: "<卷>:<子路径>"`）
//     由装配自动标记「密文可缓存」——前缀自身必须是 user 桶，命中后整棵密文子树放行
//     （容器内是 hash 目录 + blob，无 `<owner>/<桶>` 段）。**整卷形态不自动放行**（封装足迹
//     对整卷跳过形态校验），需要整卷缓存时由用户显式 `extra.cache.persist_private: true`；
//   - 卷参与缓存链路但本侧未启用 `extra.cache`（含显式 `enabled:false` 之外的情形）⇒
//     记一次性 Warn 说明「该卷不会被缓存」及其原因；`extra.secret_url` 只做
//     scheme/归属校验（密钥材料不算内容来源），非法引用一次性 Warn。
//   - 池的 `Volumes` 声明（`cache.Config.Volumes`，来自 `cache_pools` 与卷 `extra.cache.pool`
//     的交叉引用）是重建期**旧布局**迁移的归属约束：池已声明卷集合但**不含**当前卷 ⇒
//     不装饰（避免把已下线卷的内容当作本卷缓存）；空声明（用户卷专用池）允许装饰。
//     布局 v1 起物理路径含卷名段，新布局条目按首段确定性归属，**同池多卷受支持**。
//   - 一切构造失败（池缺失/策略非法/CachedFS 参数非法）**fail-open 返回 raw**：缓存是
//     加速层，绝不因缓存问题阻断卷装配或业务读写。

package volumecache

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	neturl "net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/uservolume"

	"github.com/cocomhub/sproxy/internal/slogutil"
	"github.com/cocomhub/sproxy/pkg/server/config"
	serverenclosure "github.com/cocomhub/sproxy/pkg/server/enclosure"
	"github.com/cocomhub/sproxy/pkg/server/filelock"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
	"github.com/cocomhub/sproxy/pkg/volume/capacity"
	"github.com/cocomhub/sproxy/pkg/volume/enclosure"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
	"github.com/cocomhub/sproxy/pkg/volume/secrets"
)

const (
	// CacheStateDirName 是池状态库目录名（`<storage_root>/meta/cache`）。
	CacheStateDirName = "cache"
	// cacheLockFileName 是每块 cache 盘的跨进程互斥锁文件名。
	//
	// 单段文件名（不含 "/"）：池重建把「路径至少两段」的文件才当缓存条目
	// （rebuild.go 的 validRebuiltPath），因此锁文件不会被误登记为条目（只会计一次
	// skipped_invalid 诊断计数）。
	cacheLockFileName = ".sproxy-cache.lock"
	// cacheSettingsSection 是本卷暴露的设置分区标识（URL 段 `cache`）。
	cacheSettingsSection = "cache"
	// cacheProbeInterval 是动态盘可用空间的探测周期。
	//
	// 动态盘（`max_bytes<=0`）的选盘依赖物理可用量：探测不到 ⇒ 选盘器按「未知」把它
	// 排在任何已知盘之后（不误判为已满，也不参与剩余比较）。周期不宜过密（Statfs 代价低
	// 但会打盘），也不宜过疏（盘满后长时间仍被选中 ⇒ ENOSPC 由真实写入兜底）。
	cacheProbeInterval = time.Minute
)

// cacheProbeTarget 是一块需周期探测可用量的动态缓存盘。
type cacheProbeTarget struct {
	pool  string
	index int
	root  string
}

// cacheDiskLock 是一条已获取的 cache 盘跨进程锁（pool 用于重建失败时按池回收）。
type cacheDiskLock struct {
	pool string
	f    *os.File
}

// volumeCacheInfo 是装饰决策所需的卷事实。
//
// 配置卷来自 `cfg.Volumes`；运行时用户卷来自卷集合或用户卷 store。字段是
// `volumePrivate`/`extra.cache` 判定的**最小投影**（不持有整份 volume.Volume）。
type volumeCacheInfo struct {
	typ        string
	owner      string
	display    string
	directLink bool
	extra      map[string]any
	// Extra/Typ/DirectLink 是导出访问面（装配层与跨包测试只读引用的同一份事实，
	// 不复制结构 ⇒ 零漂移风险）。
	// enclosure 标记封装声明卷（wrapper 类型 + extra.source）：它们不承载真实字节，
	// 数据面由源卷的 FS 提供（缓存也只应装饰源卷）⇒ 装饰器直接透传。
	enclosure bool
}

// VolumeCacheInfoExtra 读取卷缓存事实里的 extra（跨包只读访问）。
func (v volumeCacheInfo) VolumeCacheInfoExtra() map[string]any { return v.extra }

// Service 持有缓存池、后台 worker、文件锁与装饰器生命周期。
//
// 并发契约：pools/workers/locks/closed/installed 由 mu 保护；volSet/uvStore 是装配期
// 一次写入、之后只读的迟绑定句柄（atomic.Pointer，避免与运行期装饰调用构成数据竞争）。
// 装饰决策的卷事实与策略缓存放 sync.Map（只增不删，卷配置在运行期不可变）。
type Service struct {
	cfg *config.Config
	log *slog.Logger

	// d 是装配层注入的跨域能力（全部 nil 安全）。
	d Deps

	mu sync.Mutex
	// disabledPools 是「配置了但装配失败被禁用」的池 → 原因（fail-open 不阻断启动）。
	//
	// 为什么必须记（2026-12-04）：`openCachePool` 重建失败返回 `(nil, nil)`，该池既不在
	// `s.pools` 也不在任何响应里 ⇒ 运维改了 `cache_pools` 却发现「池不存在」，只能翻启动日志
	// （可能已轮转）。记下来后 `GET /api/cache/pools` 的 `disabled[]` 直接给出原因。
	disabledPools map[string]string
	// reachability 是可选「源可达性」判定（未注入 ⇒ 不启用，零回归）。
	// 见 cache_reachability.go 与 docs/designs/2026-12-04-cache-unresolved-origin-and-convergence.md。
	reachability cache.ReachabilityJudge
	pools        map[string]*cache.Pool
	workers      []*cache.EvictWorker
	// workersByPool 是「池名 → 淘汰 worker」（运行期删池时精确停止；Close 仍走 workers 全量）。
	workersByPool map[string]*cache.EvictWorker
	// cfgMu 串行化运行期缓存池的增删（cfg.CachePools 的追加/移除 + 池装配/关闭），
	// 避免「两个 UI 请求同时建同名池」或「删除与装饰并发」。
	cfgMu sync.Mutex
	// storeDir 是缓存状态库目录（运行期建池复用同一目录）。
	storeDir  string
	locks     []cacheDiskLock
	cancel    context.CancelFunc
	closed    bool
	installed bool

	// probeCancel 取消动态盘探测循环（Close 调用；不持有 context.Context 字段 ——
	// 循环在 startDiskProbe 内部派生自己的 ctx）。
	probeCancel context.CancelFunc
	// closeWait 是 Close 等待后台 goroutine 退出的**上限**（P1-7；缺省 30s）。
	//
	// 实例字段而非包级变量：装配期一次写入、之后只读；测试可直接改 fixture 实例的
	// 值（并行用例互不影响），避免包级全局被并行改写的数据竞争。
	closeWait time.Duration
	// probeWG 跟踪动态盘探测 goroutine：Close 取消后 join，确保池/盘根关闭后不再有探测
	// 在跑（否则会对已关闭的盘根发出 Statfs/句柄 IO，且在测试中泄漏到进程退出）。
	probeWG sync.WaitGroup
	// liveCFS 是「卷名 → 已装配的缓存装饰器」。运行期开关（settings 分区）只改这里的
	// 实例（`SetEnabled`），不重建装饰链；卷删除/同名重建时随 forgetVolume 摘除。
	liveCFS map[string]*cache.CachedFS
	// attachedRaw 记录被缓存装饰的卷的原始 FS（运行期改绑定时重新注入 staging provider 用；
	// 不直接下探装饰器内部，遵守 R22/InnerEscapeGate）。
	attachedRaw map[string]syncpkg.FS
	// segmentKeys 是「缓存物理卷段 → 卷实例键」映射（用户卷段为哈希，核对/失效按段回查）。
	segmentKeys map[string]string
	// decorateMu 串行化「装饰器构造 + 登记」（见 buildCachedFS）：构造后的 `rememberCachedFS`
	// 必须与其它装饰/删除卷互斥，避免并发装饰同一卷时出现「后登记的旧实例覆盖新实例」或与
	// forgetVolume 的摘除交错。装饰只发生在装配期/建卷期，代价可忽略。
	// （历史用途：多卷共池运行期守卫「检查占用 → 占位」的原子性；布局 v1 起已不再需要守卫。）
	decorateMu sync.Mutex
	// settings 是卷设置持久化后端（`AttachVolumeSettingsStores` 装配后绑定；
	// nil = 未绑定/无持久化 ⇒ 设置分区只读）。
	settings atomic.Pointer[registry.SettingsStore]
	// bindingsPath/bindings 是运行期「卷 → 缓存池」覆盖（见 volume_cache_bindings.go）。
	// bindingsMu 保护 bindingsPath/bindings 的读写；bindingUpdateMu 串行化「改内存绑定 +
	// 落盘 + 设置 CAS + 失败回滚」复合操作（防止并发更新/回滚互相覆盖）。
	bindingsMu      sync.Mutex
	bindingUpdateMu sync.Mutex
	bindingsPath    string
	bindings        map[string]string
	// verifyPools 是已启动核对 worker 的池（生命周期观测/停止；Close 时 StopVerify）。
	verifyPools map[string]*cache.Pool
	// verifyVolume 是「池名 → worker 绑定的卷」（重估时判断绑定是否失效）。
	verifyVolume map[string]string
	// verifyMu/verifyPoolMu 是按池分片的重估互斥（快照→决策→Start/Stop→登记需原子）。
	verifyMu     sync.Mutex
	verifyPoolMu map[string]*sync.Mutex
	// verifyViews 是核对接线的卷视图来源（bindVolumeSet 时注入；运行期新建卷复用）。
	verifyViews cacheVerifyViews
	// probeFn 是动态盘可用空间探测原语（nil = 平台实现 ops.DiskStats）；仅测试注入。
	probeFn func(context.Context, string) (int64, error)
	// probeTargets 是需周期探测的动态盘（`max_bytes<=0`，装配期一次计算、之后只读）。
	probeTargets []cacheProbeTarget
	probeStarted bool

	// declared 是「池名 → 该池声明的卷名集合」（装配期构造，之后只读）。
	declared map[string]map[string]struct{}
	// volList 是「池名 → 声明卷名列表」（保持 cfg 声明序，用于诊断日志/测试）。
	volList map[string][]string
	// cfgVolumes 是配置声明卷的事实（装配期构造，之后只读）。
	cfgVolumes map[string]volumeCacheInfo

	// locker 是 cache 盘加锁原语（nil = filelock.LockNonBlocking）。仅供测试注入
	// 竞争/错误分支，生产恒 nil。
	locker func(*os.File) error

	// cipherSources 是「密文内容目标卷 → 允许缓存的 user 桶前缀」映射（永不登记空前缀）。
	//
	// 这些卷上**只有登记前缀之下**的对象是密文（secretdata 容器）；卷的其余路径（如
	// `<owner>/user/...`）仍是普通明文 ⇒ 不得因卷被登记而整卷绕过 persist_private。
	// 装配期由配置声明扫描填充；运行期新增 secretdata 卷补登。cipherMu 保护。
	cipherMu      sync.Mutex
	cipherSources map[string][]string
	// cipherWrappers 是「wrapper 卷名 → 该 wrapper 贡献的前缀键」，删除 wrapper 时按此撤销
	// （Important-3：同一目标前缀可能被多个 wrapper 引用 ⇒ 必须按引用计数决定是否真的撤销）。
	cipherWrappers map[string][]cipherSourceKey
	// cipherRefs 是「(目标卷, 前缀) → 引用计数」；归零才从 cipherSources 摘除。cipherMu 保护。
	cipherRefs map[cipherSourceKey]int
	// explicitCipher 是「目标卷 → 操作者显式声明的密文前缀」（extra.cache.cipher_prefixes）。
	// 与 cipherSources 的差别：这些前缀**不要求自身属于 user 桶**（装配期已校验它们落在
	// secretdata wrapper 的封印子树内 ⇒ 只有 wrapper 能写 ⇒ 内容只能是密文）。cipherMu 保护。
	explicitCipher map[string][]string
	// warned 记录已告警过的一次性诊断（避免每个请求/每条路径刷屏）。
	warned sync.Map // map[string]struct{}

	// infos 缓存运行期解析到的卷事实（用户卷 store 扫描较贵；卷配置运行期不可变）。
	infos sync.Map // map[string]volumeCacheInfo
	// policies 缓存「(池, allowPrivate) → 编译后策略」。
	policies sync.Map // map[string]*cache.Policy

	volSet  atomic.Pointer[registry.Set]
	uvStore atomic.Pointer[uservolume.Store]

	// recoverMu/recoverInflight 是「按卷补传」的单飞表（键 = 卷名）：晚装配卷被装饰后触发
	// 的补传与启动期整体补传可能重叠，单飞避免同一卷被两轮并发扫描（两轮都幂等，重叠只是
	// 白跑远端写）。受 recoverMu 保护。
	recoverMu       sync.Mutex
	recoverInflight map[string]struct{}
	// recoverWG 跟踪按卷补传的 goroutine；Close 取消 runCtx 后 join，确保池/卷视图关闭时
	// 不再有补传在跑（否则可能对已关闭的盘根句柄/后端发出 IO）。
	recoverWG sync.WaitGroup
	// runCtx 是后台运维（含晚装配卷补传）的生命周期根 ctx：Close 取消以中断在途远端 IO。
	//nolint:containedctx // S8242 已评估：与 wiring 同生命周期的装配根（Close 取消/join），非请求作用域——与下行 NOSONAR 双抑制
	runCtx context.Context // NOSONAR: S8242 — 同理由：生命周期根 ctx，非请求侧驻留
}

// Build 按 `cfg.CachePools` 构造并打开全部缓存池。
//
// 装配顺序是硬约束（设计 §4.2/任务 12）：每个池完成 `Open → Rebuild` 后才启动淘汰
// worker，且调用方必须在 `assembleVolumes` **之前** `install()` decorator。返回的 wiring
// 即使未配置任何池也可安全使用（install/decorate 均空操作）。
//
// 失败语义：
//   - 配置/IO 硬错误（池配置不符、状态库打不开、策略编译失败）⇒ 返回 error，启动 fail-fast；
//   - 单池 `Rebuild` 失败 ⇒ 记 Error 并**禁用该池**（缓存是加速层，不阻断启动）；
//   - 文件锁不可用 ⇒ 记 Warn 降级（`pkg/server/filelock` 在 Windows 恒为空操作）。
func Build(ctx context.Context, cfg *config.Config, storageRoot string, log *slog.Logger) (*Service, error) {
	return BuildWith(ctx, cfg, storageRoot, log, nil)
}

// BuildWith 是 Build 的可注入变体（locker 仅供测试注入加锁竞争/错误
// 分支；生产恒 nil ⇒ filelock.LockNonBlocking）。
func BuildWith(ctx context.Context, cfg *config.Config, storageRoot string, log *slog.Logger, locker func(*os.File) error) (*Service, error) {
	log = slogutil.Default(log)
	s := &Service{
		cfg:            cfg,
		log:            log,
		pools:          map[string]*cache.Pool{},
		declared:       map[string]map[string]struct{}{},
		volList:        map[string][]string{},
		disabledPools:  map[string]string{},
		cfgVolumes:     map[string]volumeCacheInfo{},
		cipherSources:  map[string][]string{},
		explicitCipher: map[string][]string{},
		liveCFS:        map[string]*cache.CachedFS{},
		attachedRaw:    map[string]syncpkg.FS{},
		segmentKeys:    map[string]string{},
		locker:         locker,
		closeWait:      defaultCacheCloseWait,
		bindings:       map[string]string{},
	}
	// 运行期绑定覆盖文件必须在卷装配（assembleVolumes → Decorate）之前读取。
	s.loadRuntimeBindings(storageRoot)
	if err := s.MarkExplicitCipherPrefixes(); err != nil {
		return nil, err
	}
	// **状态库目录与生命周期 ctx 必须无条件初始化**（2026-12-14 空配置实测）：此前
	// `len(cfg.CachePools)==0` 提前 return，`s.storeDir` 恒空 ⇒ 运行期建池
	// （POST /api/cache/pools）在「启动时零池」的部署上**永远失败**（缓存状态库目录未初始化），
	// 而 Web UI/API 恰恰把「新建第一个池」作为标准入口 —— 新部署无法自举缓存能力。
	storeDir := filepath.Join(storageRoot, "meta", CacheStateDirName)
	s.storeDir = storeDir
	if err := os.MkdirAll(storeDir, 0o700); err != nil {
		return nil, fmt.Errorf("创建缓存状态库目录 %q: %w", storeDir, err)
	}
	// worker 的 ctx 绑定到 wiring 自身（Close 取消），不继承装配期 ctx——后者可能在
	// 装配结束后被取消，导致 worker 静默退出。
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	s.cancel = cancel
	s.runCtx = runCtx
	// 配置卷事实必须在任何池/绑定存在时都可解析（运行期绑定解释 extra 需要）。
	s.rememberConfigVolumes(cfg)
	if cfg == nil || len(cfg.CachePools) == 0 {
		return s, nil
	}
	// 密文目标卷（secretdata 的 target/targets、secret_url 引用的具名卷）：装配期一次
	// 扫描登记 ⇒ 这些卷无需 persist_private 即允许缓存（内容只以密文存在）。
	s.markCipherSourcesFromConfig()
	for i := range cfg.CachePools {
		name := cfg.CachePools[i].Name
		names := cfg.CachePoolVolumes(name)
		set := make(map[string]struct{}, len(names))
		for _, vol := range names {
			set[vol] = struct{}{}
		}
		s.declared[name] = set
		s.volList[name] = names
	}
	s.probeTargets = s.dynamicProbeTargets()
	for i := range cfg.CachePools {
		name := cfg.CachePools[i].Name
		pool, err := s.OpenCachePool(runCtx, name, storeDir)
		if err != nil {
			s.closeResources()
			cancel()
			return nil, err
		}
		if pool != nil {
			s.mu.Lock()
			s.pools[name] = pool
			s.mu.Unlock()
		}
	}
	// 注意：`len(s.pools)==0`（全部池被禁用）时**不得** cancel runCtx —— 运行期
	// CreatePoolRuntime 仍要在这个 ctx 上启动 worker；此时取消会让随后新建的池 worker
	// 立刻退出（池“打开成功”但永不淘汰/核对）。取消权只属于 Close。
	// 报告「无主状态产物」（历史删池漏清的残留）。只告警不删：删除权在
	// CreatePoolRuntime（重建同名池时自动清理）或人工。
	//
	// 为什么要报（2026-12-04 生产实测）：`<meta/cache>/legacy-mydisk.*`、
	// `probe-cli.awaiting_upload.json` 长期存在且完全静默 —— 运维既不知道有残留，也不知道
	// 「用同名重建池会继承旧唯一副本清单」。
	s.reportOrphanStateBases(storeDir)
	return s, nil
}

// rememberConfigVolumes 缓存配置卷的缓存决策事实（nil cfg 为空操作）。
func (s *Service) rememberConfigVolumes(cfg *config.Config) {
	if cfg == nil {
		return
	}
	for i := range cfg.Volumes {
		vc := &cfg.Volumes[i]
		s.cfgVolumes[vc.Name] = volumeCacheInfo{
			typ:        vc.Type,
			directLink: vc.DirectLink,
			extra:      vc.Extra,
			enclosure:  isEnclosureDecl(vc.Type, vc.Extra),
		}
	}
}

// openCachePool 构造并打开单个池；返回 (nil,nil) 表示该池被禁用（Rebuild 失败）。
func (s *Service) OpenCachePool(ctx context.Context, name, storeDir string) (*cache.Pool, error) {
	cc, err := s.cfg.CacheConfig(name)
	if err != nil {
		return nil, fmt.Errorf("缓存池 %q 构造配置: %w", name, err)
	}
	poolCfg, ok := s.cfg.CachePoolByName(name)
	if !ok {
		return nil, fmt.Errorf("缓存池 %q 未在 cache_pools 声明", name)
	}
	policyCfg, err := poolCfg.ToPolicyConfig()
	if err != nil {
		return nil, fmt.Errorf("缓存池 %q 策略: %w", name, err)
	}
	policy, err := cache.NewPolicy(policyCfg, cache.BuiltinContext{})
	if err != nil {
		return nil, fmt.Errorf("缓存池 %q 策略非法: %w", name, err)
	}
	store, err := cache.OpenStore(filepath.Join(storeDir, name+".json"))
	if err != nil {
		return nil, fmt.Errorf("缓存池 %q 状态库: %w", name, err)
	}
	cc.Store = store
	cc.Policy = policy
	pool, err := cache.Open(cc)
	if err != nil {
		return nil, fmt.Errorf("缓存池 %q 打开: %w", name, err)
	}
	if lerr := s.lockPoolDisks(name, cc.Storages); lerr != nil {
		_ = pool.Close()
		s.unlockDisksForPool(name)
		// 盘锁被占用（另一个 sproxy 进程/实例正在用同一缓存盘）。
		s.MarkPoolDisabled(name, "缓存盘加锁失败："+lerr.Error())
		return nil, nil
	}
	if err := pool.Rebuild(); err != nil {
		// 状态库落盘失败等硬错误：禁用本池（fail-open），不阻断启动。
		s.log.Error("缓存池启动重建失败，本池已禁用（缓存是加速层，不阻断启动）",
			"pool", name, "error", err)
		_ = pool.Close()
		s.unlockDisksForPool(name)
		s.MarkPoolDisabled(name, "启动重建失败："+err.Error())
		return nil, nil
	}
	worker := pool.NewEvictWorker(cache.DefaultEvictInterval)
	worker.Start(ctx)
	s.mu.Lock()
	s.workers = append(s.workers, worker)
	if s.workersByPool == nil {
		s.workersByPool = map[string]*cache.EvictWorker{}
	}
	s.workersByPool[name] = worker
	s.mu.Unlock()
	s.log.Info("缓存池装配完成（Open → Rebuild → worker）",
		"pool", name, "storages", len(cc.Storages), "volumes", s.volList[name])
	return pool, nil
}

// lockPoolDisks 为每块 cache 盘加跨进程互斥（**非阻塞**）。
//
// 平台/竞争语义：
//   - Windows（`filelock.CrossProcessLocking == false`）：锁原语是空操作，**没有**
//     跨进程互斥——启动日志显式声明（绝不假装已互斥）；
//   - Unix：`LockNonBlocking` 已被另一进程持有（EWOULDBLOCK）⇒ 返回 `filelock.ErrBusy`，
//     调用方**禁用该池**并继续启动。绝不能阻塞：第二实例指向同一 cache 盘时阻塞版
//     `LOCK_EX` 会把 RegisterRoutes 无限期挂死，而缓存是可选加速层，放弃使用代价为零；
//     更不能「Warn 后照常共用」——两个进程会各自维护**独立**的状态库/在途预留与淘汰，
//     同一批物理文件被双份记账与并发删改（物理名含卷名只隔离了不同卷，隔离不了同一
//     卷的多进程并发写）。
//   - 其它打开/加锁错误（权限等）⇒ Warn 降级为该盘无锁（缓存内容仍正确，仅失去互斥）。
func (s *Service) lockPoolDisks(poolName string, storages []cache.Storage) error {
	for _, st := range storages {
		if err := os.MkdirAll(st.Root, 0o700); err != nil {
			s.log.Warn("缓存盘目录不可创建，跳过文件锁", "pool", poolName, "root", st.Root, "error", err)
			continue
		}
		f, err := os.OpenFile(filepath.Join(st.Root, cacheLockFileName), os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			s.log.Warn("缓存锁文件不可打开，降级为无跨进程互斥", "pool", poolName, "root", st.Root, "error", err)
			continue
		}
		if err := s.tryLock(f); err != nil {
			_ = f.Close()
			if errors.Is(err, filelock.ErrBusy) {
				s.log.Warn("缓存盘已被其它进程占用，本池禁用（缓存是可选加速层，不阻塞启动）",
					"pool", poolName, "root", st.Root, "error", err)
				return err
			}
			s.log.Warn("缓存盘文件锁获取失败，降级为无跨进程互斥", "pool", poolName, "root", st.Root, "error", err)
			continue
		}
		s.mu.Lock()
		s.locks = append(s.locks, cacheDiskLock{pool: poolName, f: f})
		s.mu.Unlock()
	}
	if !filelock.CrossProcessLocking {
		s.log.Warn("当前平台无跨进程文件锁实现（filelock 降级为空操作）：多个实例指向同一缓存盘时无互斥保护",
			"pool", poolName)
	}
	return nil
}

// tryLock 用注入的加锁原语（测试可替换）对 cache 盘加锁。
func (s *Service) tryLock(f *os.File) error {
	if s.locker != nil {
		return s.locker(f)
	}
	return filelock.LockNonBlocking(f)
}

// closeResources 回收构造失败路径上已打开的池、worker 与文件锁（Close 之外的清理口）。
func (s *Service) closeResources() {
	s.mu.Lock()
	workers := s.workers
	pools := make([]*cache.Pool, 0, len(s.pools))
	for _, p := range s.pools {
		pools = append(pools, p)
	}
	locks := s.locks
	s.workers, s.locks = nil, nil
	s.pools = map[string]*cache.Pool{}
	s.mu.Unlock()
	for _, worker := range workers {
		worker.Stop()
	}
	for _, pool := range pools {
		_ = pool.Close()
	}
	for _, l := range locks {
		_ = filelock.Unlock(l.f)
		_ = l.f.Close()
	}
}

// unlockDisksForPool 释放某池已持有的文件锁（Rebuild 失败时回收）。
func (s *Service) unlockDisksForPool(poolName string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := s.locks[:0]
	for _, l := range s.locks {
		if l.pool == poolName {
			_ = filelock.Unlock(l.f)
			_ = l.f.Close()
			continue
		}
		kept = append(kept, l)
	}
	s.locks = kept
}

// install 把装饰器安装进整卷唯一入口（`capacity.SetFSDecorator`）。
//
// 调用方必须保证：所有池已完成 Open+Rebuild（Build 返回即满足），且本调用在
// `assembleVolumes` **之前**（`WrapStorageVolume` 在装配时立即应用装饰器）。未开任何池时
// 为空操作（不触碰进程级全局，零回归）；已安装时幂等返回（运行期首个池创建后补装不重复）。
func (s *Service) Install() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.closed || s.installed || len(s.pools) == 0 {
		s.mu.Unlock()
		return
	}
	s.installed = true
	s.mu.Unlock()
	capacity.SetFSDecorator(s.Decorate)
	// 后台运维接线（任务 12b）：动态盘可用量探测立即开始（选盘依赖它）；核对 worker 需要
	// 卷视图（`bindVolumeSet` 之后）⇒ 由 `startVerify` 另行触发。
	s.StartDiskProbe()
}

// Disable 清除进程级装饰器并回收本 wiring 的全部资源（装配失败路径）。
//
// **必须走完整 Close 而非只摘装饰器**（P3-1）：装配失败时池、淘汰 worker、探测协程与 cache
// 盘跨进程锁都已持有；只 `SetFSDecorator(nil)` 会把这些资源泄漏到进程退出（尤其文件锁会
// 挡住下一次启动的同盘加锁）。Close 幂等，且额外摘除装饰器（`installed` 分支）。
func (s *Service) Disable() {
	if s == nil {
		return
	}
	if err := s.Close(); err != nil {
		s.log.Warn("缓存装配失败路径回收池资源时出错（继续退出）", "error", err)
	}
}

// bindVolumeSet 迟绑定运行时卷集合（供装饰器解析运行时用户卷的 extra）。
//
// 绑定后即可启动新鲜度核对 worker：`StatFunc` 需要 `VolumeView`（唯一取卷入口），
// 而它只在卷集合装配完成后可用；此处属于装配期（assembleVolumes 之后、对外服务之前）。
func (s *Service) BindVolumeSet(set *registry.Set) {
	if s == nil {
		return
	}
	s.volSet.Store(set)
	s.StartVerify(set)
}

// bindUserVolumeStore 迟绑定用户卷 store（重启恢复与运行期建卷的卷事实来源）。
//
// 绑定时机在生产是「用户卷恢复之前」（cmd/sproxy 先 SetUserVolumeStore 再
// restoreUserVolumes）⇒ 这里先扫一遍已持久化声明，把密文目标卷登记好，使**恢复期**
// 包装目标卷时即按「密文可缓存」判定（否则目标卷先被包装、secretdata 后登记就晚了）。
func (s *Service) BindUserVolumeStore(store *uservolume.Store) {
	if s == nil {
		return
	}
	s.uvStore.Store(store)
	if store == nil {
		return
	}
	uvs, err := store.ScanRestore()
	if err != nil {
		return
	}
	for i := range uvs {
		v := volume.Volume{Name: uvs[i].Name, Type: uvs[i].Type, Extra: uvs[i].Extra}
		s.addCipherSources(v, uvs[i].Owner)
		s.validateSecretURL(v, uvs[i].Owner)
	}
}

// Close 停止 worker、关闭全部池（Flush 状态库）、释放文件锁并清除装饰器（幂等）。
func (s *Service) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	installed := s.installed
	s.installed = false
	cancel := s.cancel
	probeCancel := s.probeCancel
	workers := s.workers
	pools := make([]*cache.Pool, 0, len(s.pools))
	for _, p := range s.pools {
		pools = append(pools, p)
	}
	locks := s.locks
	s.cancel, s.probeCancel, s.workers, s.locks = nil, nil, nil, nil
	s.pools = map[string]*cache.Pool{}
	s.verifyPools = nil
	s.verifyVolume = nil
	s.mu.Unlock()

	if installed {
		capacity.SetFSDecorator(nil)
	}
	if probeCancel != nil {
		probeCancel()
	}
	if cancel != nil {
		cancel()
	}
	// 先取消再 join 按卷补传（其远端 IO 依赖 runCtx）：池/卷视图关闭时不得有补传在跑。
	s.waitGroupBounded("按卷补传", &s.recoverWG)
	// 探测协程同样 join：它会对盘根发 Statfs/句柄 IO，必须在池 Close 之前退出。
	s.waitGroupBounded("动态盘探测", &s.probeWG)
	// 核对 worker 停止统一走 stopVerify（单一实现：注销登记 + StopVerify + 清卷视图），
	// 不再在 Close 里重复一份循环（P3-3：两处分支易漂移）。
	s.stopVerifyBounded()
	for _, worker := range workers {
		worker.Stop()
	}
	var errs []error
	for _, pool := range pools {
		if err := pool.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	for _, l := range locks {
		_ = filelock.Unlock(l.f)
		_ = l.f.Close()
	}
	return errors.Join(errs...)
}

// defaultCacheCloseWait 是 Close 等待后台 goroutine 退出的缺省上限（P1-7）。
//
// 取消之后正常应在毫秒级退出（补传/探测都是 ctx 感知的短任务）；这里只兜住「外部阻塞
// 无法中断」的极端情况（对端不响应的远端 IO 等）：超时记 Warn 并继续关闭池句柄，
// 不让进程退出被一个卡住的协程无限期拖住。缓存是加速层，放弃一次调查即可。
//
// 实例值经 `Service.closeWait` 生效（测试按 fixture 覆盖，避免包级全局竞争）。
const defaultCacheCloseWait = 30 * time.Second

// closeTimeout 返回本 wiring 生效的关闭等待上限（未初始化时回落到缺省值）。
func (s *Service) closeTimeout() time.Duration {
	if s == nil || s.closeWait <= 0 {
		return defaultCacheCloseWait
	}
	return s.closeWait
}

// waitGroupBounded 在限定时间内等待 wg 归零；超时只记 Warn（不让 Close 挂死）。
func (s *Service) waitGroupBounded(what string, wg *sync.WaitGroup) {
	limit := s.closeTimeout()
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		s.log.Warn("缓存关闭等待超时，继续关闭（缓存是加速层，放弃在途任务）", "task", what, "timeout", limit)
	}
}

// stopVerifyBounded 在限定时间内等待核对 worker 退出（同 waitGroupBounded 的口径）。
func (s *Service) stopVerifyBounded() {
	if s == nil {
		return
	}
	limit := s.closeTimeout()
	done := make(chan struct{})
	go func() {
		s.stopVerify()
		close(done)
	}()
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		s.log.Warn("缓存核对 worker 停止超时，继续关闭", "timeout", limit)
	}
}

// poolVolumeSet 返回池声明的卷名集合（未知池返回 false）。
func (s *Service) poolVolumeSet(name string) (map[string]struct{}, bool) {
	if s == nil {
		return nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	set, ok := s.declared[name]
	return set, ok
}

// pool 返回已打开且未关闭的池（不存在/已关闭 ⇒ nil）。
func (s *Service) PoolByName(name string) *cache.Pool {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	return s.pools[name]
}

// injectStagingProvider 把某卷缓存装饰器的 staging 提供者注入到**最内层实现**。
//
// 为什么不注入装饰器：staging 路径属于具体后端实现（如 baidupcs 的上传中间文件），
// 装饰器透明转发无意义（`StagingProvider` 已登记为非 FS 能力，见 R21 排除表）。用
// `sync.Innermost` 下探到原始 FS 后做能力断言，未实现该注入点（本地卷/其它后端）即忽略。
//
// 用 `cfs.StagingProvider()`（而非池级实例）：它把本卷运行期开关纳入判定，关闭后消费方
// 立即回退既有本地临时目录，与「关闭 = 纯透传」的卷语义一致。
//
// **已知回退面（M7）**：secretdata 的**密文目标卷**常把 `extra.cache` 声明在 wrapper/引用方
// 一侧，目标卷自身看不到该声明 ⇒ 不装饰、不注入 ⇒ 目标卷写面（密文 blob）恒走各自本地
// 临时目录。这是**保守正确**的回退（不缓存也不出错），待密文目标卷的缓存声明收敛后再接入。
func (s *Service) injectStagingProvider(volumeName string, cfs *cache.CachedFS, raw syncpkg.FS) {
	if s == nil || cfs == nil || raw == nil {
		return
	}
	impl, ok := syncpkg.AssertStagingProviderSettable(syncpkg.Innermost(raw))
	if !ok {
		return
	}
	if sp := cfs.StagingProvider(); sp != nil {
		impl.SetStagingProvider(volumeName, sp)
	}
}

// cacheDisplayName 返回卷的对外显示名（配置卷键=名；用户卷实例键拆出 name；旧按名键原样）。
func (s *Service) cacheDisplayName(key string) string {
	if info, ok := s.VolumeInfo(key); ok && info.display != "" {
		return info.display
	}
	if _, name, ok := volume.SplitVolumeInstanceKey(key); ok {
		return name
	}
	return key
}

// cacheSegment 返回缓存条目物理卷段（配置卷=卷名；用户卷=owner+name 的确定性哈希段）。
func (s *Service) cacheSegment(key string) string {
	if owner, name, ok := volume.SplitVolumeInstanceKey(key); ok {
		if _, ok := s.cfgVolumes[name]; ok {
			return name
		}
		if info, ok := s.VolumeInfo(key); ok {
			if info.owner == "" {
				return name
			}
			if info.display != "" {
				name = info.display
			}
			return volume.CacheVolumeSegment(info.owner, name)
		}
		return volume.CacheVolumeSegment(owner, name)
	}
	return key
}

// resolveKeyFor 依据请求 owner + 显示卷名解析内部卷实例键：优先用户卷（(owner,name)
// 已装配/有事实），否则回落全局配置卷名（owner 为空或配置卷）。
func (s *Service) resolveKeyFor(owner, name string) string {
	if owner == "" || name == "" {
		return name
	}
	if _, _, ok := volume.SplitVolumeInstanceKey(name); ok {
		return name
	}
	key := volume.VolumeInstanceKey(owner, name)
	if _, ok := s.infos.Load(key); ok {
		return key
	}
	s.mu.Lock()
	_, live := s.liveCFS[key]
	s.mu.Unlock()
	if live {
		return key
	}
	if store := s.uvStore.Load(); store != nil {
		if _, ok := store.IndexedVolumeFor(owner, name); ok {
			return key
		}
	}
	// 全局配置卷（owner=""）按名可用：保持裸名键，避免被逗号/owner 化后对不上装饰期键。
	if _, ok := s.cfgVolumes[name]; ok {
		return name
	}
	if _, ok := s.infos.Load(name); ok {
		return name
	}
	return name
}

// decorate 是 `capacity.FSDecorator` 的实现：按卷事实与 `extra.cache` 决定是否包装。
//
// 恒 fail-open：任何「无法确定/无法构造」的情况都返回 raw（缓存是加速层）。
func (s *Service) Decorate(name string, raw syncpkg.FS) syncpkg.FS {
	if s == nil || raw == nil || s.isClosed() {
		return raw
	}
	info, ok := s.VolumeInfo(name)
	// 未知卷/本地卷：本地 I/O 无需缓存（设计「本地卷零拷贝」）。
	if !ok || info.typ == "" || info.typ == volume.TypeLocal {
		return raw
	}
	// 封装声明卷与密钥/加密包装卷（enclosure / secretdata / secrets）不承载可缓存的
	// 用户字节：secretdata 对外是**解密视图**（缓存它会落明文），内容加速作用于其
	// 密文目标卷；secrets 存的是密钥材料。若在包装层配了 extra.cache，明确告警不要静默。
	if info.enclosure || isCacheWrapperType(info.typ) {
		s.warnCacheDeclaredOnWrapperOnce(name, info)
		return raw
	}
	if fsys, wrapped := s.decorateRemote(name, info, raw); wrapped {
		return fsys
	}
	return raw
}

// isClosed 报告 wiring 是否已关闭（关闭后装饰链不得再挂缓存）。
func (s *Service) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// decorateRemote 对「已确认是远程非封装卷」执行 extra.cache 判定与装饰构造。
func (s *Service) decorateRemote(name string, info volumeCacheInfo, raw syncpkg.FS) (syncpkg.FS, bool) {
	display := cacheDisplayNameFor(name, info)
	ex, configured, fromRuntime, err := s.effectiveCacheExtra(name, info)
	if err != nil {
		s.log.Warn("卷 extra.cache 解析失败，跳过缓存", "volume", display, "error", err)
		return nil, false
	}
	if !configured || strings.TrimSpace(ex.Pool) == "" {
		// 缓存卷引用的「目标卷」（secretdata 内容目标 / secret_url 引用的 secrets 卷）
		// 其 extra.cache 常声明在**引用方**（wrapper/嵌套/secret_url 侧），本卷 side 不可见。
		// 静默不缓存会让运维以为配置生效 ⇒ 记一次告警说明真实原因。
		s.warnCacheExtraInvisibleOnce(name, info)
		return nil, false
	}
	// 运行期显式绑定覆盖是操作者的明确选择，不受 yaml 静态声明卷集合（volumes[].extra.cache.pool）
	// 的归属守卫限制；基线声明仍走静态守卫。
	if !fromRuntime && !s.poolDeclaresVolume(display, ex.Pool) {
		return nil, false
	}
	return s.buildCachedFS(name, info, ex, raw)
}

// poolDeclaresVolume 校验卷与池的声明关系：池必须已声明；池有卷集合时必须含本卷。
//
// 为什么必须有「集合内不含本卷 ⇒ 不缓存」：重启重建按 `cache.Config.Volumes` 归属盘上
// 物理文件（rebuild.go 的 volumeResolver），未在集合内的卷被装饰会把**别的卷**的文件
// 当成自己的缓存命中 ⇒ 串卷读到错误内容。
func (s *Service) poolDeclaresVolume(name, poolName string) bool {
	declared, ok := s.poolVolumeSet(poolName)
	if !ok {
		s.log.Warn("卷引用了未声明的缓存池，跳过缓存", "volume", name, "pool", poolName)
		return false
	}
	if len(declared) == 0 {
		return true
	}
	if _, ok := declared[name]; ok {
		return true
	}
	s.log.Warn("卷不在缓存池的声明卷列表内，跳过缓存（防重启重建归属错卷）",
		"volume", name, "pool", poolName)
	return false
}

// buildCachedFS 构造缓存装饰器：取池 → 构造策略 → 包装。
//
// **密文前缀是请求期实时判据**（Important-2）：策略里的密文放行前缀由
// `cipherPrefixesProvider(name)` 闭包提供，每次 `Decide` 现查 wiring 的实时登记——装饰
// 时刻的快照会让「装饰之后才登记的密文目标卷」永久 nocache（运行期新建 secretdata /
// 新建目标卷的次序无法由装配期决定）。
//
// **私密卷恒装饰（策略默认 nocache）**：运行期新建的目标卷在装饰时通常还没有任何
// secretdata 指向它（前缀随后登记）；若此时返回 raw，装饰链无法回溯 ⇒ 该卷永久 nocache，
// 且 GET settings（`cacheBaseline` 同一实时判据）说可用而 PUT 405，自相矛盾。装饰器保留、
// 判定留到请求期：无 `persist_private` 且无密文前缀命中时内置规则恒 `nocache`，不落任何
// 明文，安全性不降低。
func cacheDisplayNameFor(key string, info volumeCacheInfo) string {
	if info.display != "" {
		return info.display
	}
	if _, name, ok := volume.SplitVolumeInstanceKey(key); ok {
		return name
	}
	return key
}

func (s *Service) buildCachedFS(name string, info volumeCacheInfo, ex config.VolumeCacheExtra, raw syncpkg.FS) (syncpkg.FS, bool) {
	// 守卫与登记必须串行（见 decorateMu 注释）。
	s.decorateMu.Lock()
	defer s.decorateMu.Unlock()
	display := cacheDisplayNameFor(name, info)
	segment := name
	if owner, vname, isUser := volume.SplitVolumeInstanceKey(name); isUser {
		if info.owner != "" {
			owner = info.owner
		}
		if info.display != "" {
			vname = info.display
		}
		if owner == "" {
			segment = vname
		} else {
			segment = volume.CacheVolumeSegment(owner, vname)
		}
	}
	private := volume.TypePrivate(info.typ, info.directLink)
	// 密文目标卷（secretdata 内容目标 / 被 secretdata 的 secret_url 引用的卷）：对象在
	// 底层只以密文存在 ⇒ 装配自动允许缓存（设计 §1「secretdata 的源卷由装配自动标记
	// 密文可缓存」），无需 persist_private；仍受内置规则（user 桶 / 非 .meta / 非预留前缀）
	// 约束，私密性不降低。
	provider := s.cipherPrefixesProvider(name)
	pool := s.PoolByName(ex.Pool)
	if pool == nil {
		s.log.Warn("缓存池未就绪（重建失败/已关闭），跳过缓存", "volume", display, "pool", ex.Pool)
		return nil, false
	}
	// 多卷共池是**受支持**的（布局 v1 物理路径含卷名段：`<卷名>/<路径>`、
	// `.sproxy-parts/<卷名>/...`）⇒ 同池两卷同相对路径互不覆盖，无需运行期互斥守卫。
	// 静态配置校验的同池限制（历史 `validateOneVolumePerCachePool`）已一并移除。
	policy, err := s.policyFor(ex.Pool, name, ex.PersistPrivate, provider)
	if err != nil {
		s.log.Warn("缓存策略不可用，跳过缓存", "volume", display, "pool", ex.Pool, "error", err)
		return nil, false
	}
	cfs, err := cache.NewCachedFS(raw, pool, cache.FSOptions{
		Volume: segment,
		Policy: policy,
		Entry:  cache.EntryContext{Private: private},
	})
	if err != nil {
		s.log.Warn("缓存装饰器构造失败，跳过缓存", "volume", display, "error", err)
		return nil, false
	}
	// 运行期开关的初始值 = 声明式基线；`enabled` 缺省按「声明即开启」解释
	// （显式 `enabled:false` 才是纯透传）。运行期覆盖在 `applyRuntimeSettings` 里经
	// settings store 修正。装饰器**恒存在**（开关只控命中/回填/写穿），因此关闭时无需
	// 重建装配链。
	cfs.SetEnabled(!ex.EnabledSet || ex.Enabled)
	// 中间态收敛（设计 §9，任务 15）：本卷开启缓存 ⇒ 把**受本卷运行期开关约束**的 staging
	// 提供者注入到最内层实现（如 baidupcs 的 StorageFS）。此后其「未配置本地目录」的上传
	// 中间文件落本池 staging 命名空间，远端写成功后转正为本地缓存副本（中间态与缓存共用
	// 一份数据）；运行期关闭开关即停止分配/转正，与「关闭 = 纯透传」一致。
	// 未开缓存的卷不注入 ⇒ 维持各自既有本地临时目录（零退化）。注入是幂等的装配期动作。
	s.injectStagingProvider(display, cfs, raw)
	s.rememberCachedFS(name, cfs, raw)
	// 密文源（secretdata 目标卷）若策略判为 part=whole：一次性提示窗口缓存将退化为直读
	// （正确性不受影响；登记可能早于本装饰，故在此再检查一次）。
	s.warnWholePartForCipher(name)
	// 运行期新建卷（settings store 已绑定）：立即应用其持久化覆盖，而不是等到下次
	// settings 读写或重启（否则「已经关闭」的卷会短暂开始缓存）。
	s.applyRuntimeFor(name, cfs)
	// 刷新核对接线：用户卷专用池（声明集合为空）与重启恢复的用户卷都晚于 bindVolumeSet
	// 才被装饰 ⇒ 在此之前该池没有核对 worker（unverified 永不收敛）。此处幂等重试；
	// reconcileVerifyPool 会按池重估：单卷启动、多卷停掉已运行的 worker 并告警。
	s.tryStartVerifyVolume(name)
	// 晚装配卷的 awaiting_upload 补传：启动恢复协调器在 RegisterRoutes 内同步执行，此刻
	// secretdata/enclosure/用户卷可能尚未装配（视图不可用 ⇒ 恒失败且不会自愈）。卷被
	// 装饰后按卷再触发一次补传（幂等、单飞、异步；失败只 Warn），与核对 worker 同构。
	s.tryRecoverVolume(name)
	return cfs, true
}

// rememberCachedFS 登记某卷当前生效的装饰器实例（供运行期开关/改绑定直接下发）。
func (s *Service) rememberCachedFS(name string, cfs *cache.CachedFS, raw syncpkg.FS) {
	seg := s.cacheSegment(name)
	s.mu.Lock()
	if !s.closed {
		s.liveCFS[name] = cfs
		if raw != nil {
			s.attachedRaw[name] = raw
		}
		if seg != "" {
			s.segmentKeys[seg] = name
		}
	}
	s.mu.Unlock()
}

// attachedRawFor 返回某卷装饰前的原始 FS（供运行期绑定重建 staging 注入；未记录 ⇒ nil）。
func (s *Service) attachedRawFor(name string) syncpkg.FS {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.attachedRaw[name]
}

// cachedFS 返回某卷当前登记的装饰器（未装配/已关闭 ⇒ nil）。
func (s *Service) cachedFS(name string) *cache.CachedFS {
	if s == nil {
		return nil
	}
	name = s.normalizeCachedFSName(name)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	if cfs, ok := s.liveCFS[name]; ok {
		return cfs
	}
	return uniqueLiveByDisplayLocked(s.liveCFS, name)
}

// normalizeCachedFSName 把「配置卷的 owner 复合键」归一回裸卷名键（装饰期键就是裸名）；
// 用户卷复合键保持不变（跨 owner 同名隔离）。
func (s *Service) normalizeCachedFSName(name string) string {
	_, disp, isUser := volume.SplitVolumeInstanceKey(name)
	if !isUser {
		return name
	}
	if _, ok := s.cfgVolumes[disp]; ok {
		return disp
	}
	if info, ok := s.VolumeInfo(name); ok && info.owner == "" && info.display != "" {
		return info.display
	}
	return name
}

func uniqueLiveByDisplayLocked(live map[string]*cache.CachedFS, name string) *cache.CachedFS {
	if _, _, isUser := volume.SplitVolumeInstanceKey(name); isUser {
		return nil
	}
	var found *cache.CachedFS
	n := 0
	for k, cfs := range live {
		if _, disp, ok := volume.SplitVolumeInstanceKey(k); ok && disp == name {
			found, n = cfs, n+1
		}
	}
	if n == 1 {
		return found
	}
	return nil
}

// resolveVerifyView 按缓存条目卷段解析用于核对/补传的卷视图：
// 段→实例键→display+owner（用户卷哈希段），经 bound Set 的 owner-aware VolumeViewFor；
// 找不到映射/未装配时回落 views.VolumeView(段)（全局卷段=卷名与测试 stub 兼容）。
func (s *Service) resolveVerifyView(views cacheVerifyViews, segment string) (syncpkg.FS, bool) {
	key := s.segmentInstanceKey(segment)
	if info, ok := s.VolumeInfo(key); ok && info.display != "" {
		if fs, ok := s.boundVerifyView(info); ok {
			return fs, true
		}
		if key != segment && views != nil {
			if fs, ok := views.VolumeView(key, registry.ViewUser); ok && fs != nil {
				return fs, true
			}
		}
	}
	if views == nil {
		return nil, false
	}
	return views.VolumeView(segment, registry.ViewUser)
}

func (s *Service) segmentInstanceKey(segment string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if k, ok := s.segmentKeys[segment]; ok {
		return k
	}
	return segment
}

func (s *Service) boundVerifyView(info volumeCacheInfo) (syncpkg.FS, bool) {
	set := s.boundVolSet()
	if set == nil {
		return nil, false
	}
	fs, ok := set.VolumeViewFor(info.owner, info.display, registry.ViewUser)
	if !ok || fs == nil {
		return nil, false
	}
	return fs, true
}

// volumeInfo 解析卷事实：配置卷（装配期即用）→ 运行时卷集合 → 用户卷 store。
func (s *Service) VolumeInfo(name string) (volumeCacheInfo, bool) {
	if v, ok := s.infos.Load(name); ok {
		info, ok := v.(volumeCacheInfo)
		return info, ok
	}
	if v, ok := s.cfgVolumes[name]; ok {
		return v, true
	}
	if owner, vname, isUser := volume.SplitVolumeInstanceKey(name); isUser {
		return s.compositeVolumeInfo(name, owner, vname)
	}
	return s.bareVolumeInfo(name)
}

func (s *Service) compositeVolumeInfo(key, owner, vname string) (volumeCacheInfo, bool) {
	if set := s.boundVolSet(); set != nil {
		if v, ok := set.ByNameFor(owner, vname); ok {
			info := volumeCacheInfo{typ: v.Type, owner: v.Owner, display: vname, directLink: v.DirectLink, extra: v.Extra, enclosure: enclosure.IsDeclared(v)}
			s.infos.Store(key, info)
			if v.Owner == "" {
				s.infos.Store(vname, info)
			}
			return info, true
		}
	}
	if store := s.uvStore.Load(); store != nil {
		if info, ok := s.userVolumeInfoFromStoreFor(store, owner, vname); ok {
			s.infos.Store(key, info)
			return info, true
		}
	}
	return volumeCacheInfo{}, false
}

func (s *Service) bareVolumeInfo(name string) (volumeCacheInfo, bool) {
	if set := s.boundVolSet(); set != nil {
		if v, ok := volume.FindUniqueVolumeByName(set.All(), name); ok {
			info := volumeCacheInfo{typ: v.Type, owner: v.Owner, display: name, directLink: v.DirectLink, extra: v.Extra, enclosure: enclosure.IsDeclared(v)}
			s.infos.Store(name, info)
			return info, true
		}
	}
	if store := s.uvStore.Load(); store != nil {
		if info, ok := s.userVolumeInfoFromStore(store, name); ok {
			s.infos.Store(name, info)
			return info, true
		}
	}
	return volumeCacheInfo{}, false
}

func (s *Service) userVolumeInfoFromStore(store *uservolume.Store, name string) (volumeCacheInfo, bool) {
	uv, ok := store.IndexedVolume(name)
	if !ok || uv == nil {
		return volumeCacheInfo{}, false
	}
	// uservolume.Volume 不持久化 DirectLink（uservolume.VolumeFrom 亦不设置）⇒ 恒按非直链
	// （私密）处理，与恢复路径的 volumePrivate 判定一致。
	return volumeCacheInfo{typ: uv.Type, owner: uv.Owner, display: uv.Name, extra: uv.Extra}, true
}

// userVolumeInfoFromStoreFor 按 (owner, name) 从用户卷 store 解析事实（不同 owner 同名隔离）。
func (s *Service) userVolumeInfoFromStoreFor(store *uservolume.Store, owner, name string) (volumeCacheInfo, bool) {
	uv, ok := store.IndexedVolumeFor(owner, name)
	if !ok || uv == nil {
		return volumeCacheInfo{}, false
	}
	return volumeCacheInfo{typ: uv.Type, owner: uv.Owner, display: uv.Name, extra: uv.Extra}, true
}

// secretsVolumeType 是 secrets 后端类型字面量（密钥材料卷，数据面不承载用户内容）。
const secretsVolumeType = "secrets"

// isCacheWrapperType 报告该卷类型是「包装/密钥卷」：其数据面不是可直接缓存的内容。
func isCacheWrapperType(typ string) bool {
	return typ == volume.TypeSecretdata || typ == secretsVolumeType
}

// warnCacheDeclaredOnWrapperOnce 对「在包装/密钥卷上声明 extra.cache」记一次性告警。
//
// 为什么必须告警：这类卷的 extra.cache 不会生效（内容缓存作用于源/目标卷），静默会让
// 运维以为已开启缓存。只在确实声明了缓存配置时告警（无配置是常态，不打扰）。
func (s *Service) warnCacheDeclaredOnWrapperOnce(name string, info volumeCacheInfo) {
	ex, configured, err := volumeCacheExtra(name, info.extra)
	if err != nil || !configured {
		return
	}
	if !ex.Enabled && strings.TrimSpace(ex.Pool) == "" {
		return
	}
	if _, loaded := s.warned.LoadOrStore("cache-wrapper:"+name, struct{}{}); loaded {
		return
	}
	s.log.Warn("extra.cache 声明在封装/密钥卷上不会生效：内容缓存作用于其源卷（密文目标卷），"+
		"请把 extra.cache 配置到源卷", "volume", name, "type", info.typ)
}

// cipherPrefixes 返回某卷允许「密文可缓存」的前缀（副本；nil = 未登记）。
func (s *Service) cipherPrefixes(volumeName string) []string {
	candidates := s.cipherPrefixCandidates(volumeName)
	s.cipherMu.Lock()
	defer s.cipherMu.Unlock()
	for _, c := range candidates {
		if prefixes := s.cipherSources[c]; len(prefixes) > 0 {
			return append([]string(nil), prefixes...)
		}
	}
	return s.cipherAliasPrefixesLocked(volumeName)
}

func (s *Service) cipherPrefixCandidates(volumeName string) []string {
	candidates := []string{volumeName}
	if _, disp, ok := volume.SplitVolumeInstanceKey(volumeName); ok {
		if _, isCfg := s.cfgVolumes[disp]; isCfg {
			candidates = append(candidates, disp)
		}
	}
	s.mu.Lock()
	if key, ok := s.segmentKeys[volumeName]; ok && key != volumeName {
		candidates = append(candidates, key)
	}
	s.mu.Unlock()
	return candidates
}

// cipherAliasPrefixesLocked 处理无 owner/按显示名查询：仅当唯一用户卷命中时返回，
// 跨 owner 同名歧义 fail-closed。
func (s *Service) cipherAliasPrefixesLocked(name string) []string {
	if _, _, isUser := volume.SplitVolumeInstanceKey(name); isUser {
		return nil
	}
	var found []string
	n := 0
	for k, prefixes := range s.cipherSources {
		if _, disp, ok := volume.SplitVolumeInstanceKey(k); ok && disp == name {
			found, n = prefixes, n+1
		}
	}
	if n != 1 {
		return nil
	}
	return append([]string(nil), found...)
}

// cipherPrefixesProvider 返回某卷密文可缓存前缀的**实时查询闭包**。
//
// 策略在装饰期构造、装饰链运行期不重建，因此密文前缀只能是「每次判定现查」而不是构造期
// 快照（Important-2：运行期新建/删除 secretdata 卷后立即生效，未登记时天然全 nocache）。
func (s *Service) cipherPrefixesProvider(volumeName string) func() []string {
	return func() []string { return s.cipherPrefixes(volumeName) }
}

// isCipherSource 报告该卷是否有任何密文前缀登记。
func (s *Service) isCipherSource(volumeName string) bool {
	return len(s.cipherPrefixes(volumeName)) > 0
}

// markCipherSource 登记「wrapper 卷 → 目标卷 + 允许前缀」并**引用计数**（prefix 已归一：
// 去空白/首尾 "/"；调用方保证非空）。
//
// 为什么必须按 wrapper 记来源（Important-3）：同一 (目标卷, 前缀) 可能被多个 secretdata 卷
// 引用，删除其中一个 wrapper 不能直接撤销前缀（另一个仍在用）；反过来只按目标卷存前缀
// 集合时，删 wrapper 又无从知道该撤销哪些。因此：
//   - `cipherWrappers[wrapper]` 记录该 wrapper 贡献的前缀键（同一 wrapper 重复登记幂等）；
//   - `cipherRefs[key]` 是引用计数，归零才从 `cipherSources[target]` 摘除；
//   - `forgetVolume(wrapper)` 按记录逐键递减（见 `revokeCipherWrapperLocked`）。
func (s *Service) markCipherSource(wrapper, volumeName, prefix string) {
	prefix = strings.Trim(strings.TrimSpace(prefix), "/")
	if prefix == "" {
		return
	}
	s.markCipherSourceGuarded(wrapper, volumeName, prefix)
	// 告警检查放在释放 cipherMu 之后：它会经 policyFor 解析卷配置与策略缓存，并在内部
	// 再次查询密文前缀（cipherPrefixes 自己取 cipherMu ⇒ 持锁调用会自锁）。
	s.warnWholePartForCipher(volumeName)
}

// markCipherSourceGuarded 在独立作用域内完成密文前缀登记（持锁段封装成函数，用
// defer 释放 cipherMu）：即使 markCipherSourceLocked 内部 panic，锁也随栈展开释放，
// 不会让后续密文前缀查询/登记永久死锁。
func (s *Service) markCipherSourceGuarded(wrapper, volumeName, prefix string) {
	s.cipherMu.Lock()
	defer s.cipherMu.Unlock()
	s.markCipherSourceLocked(wrapper, volumeName, prefix)
}

// warnWholePartForCipher 检查某卷当前生效策略是否把密文前缀判为 `part=whole`；是则一次性
// 提示「密文源建议 window 粒度」——PartWhole 不再新建窗口条目，secretdata 依赖的窗口级
// 缓存（stage_downloader 预取/命中）会退化为逐段直读（正确性不变，只是失去窗口复用）。
//
// 只在密文前缀登记时与卷装饰时检查（两者覆盖「先登记后装饰」与「先装饰后登记」）。
func (s *Service) warnWholePartForCipher(volumeName string) {
	if s == nil || s.cfg == nil || volumeName == "" {
		return
	}
	prefixes := s.cipherPrefixes(volumeName)
	if len(prefixes) == 0 {
		return
	}
	info, ok := s.VolumeInfo(volumeName)
	if !ok || info.typ == "" || info.typ == volume.TypeLocal || info.enclosure || isCacheWrapperType(info.typ) {
		return
	}
	ex, configured, err := volumeCacheExtra(volumeName, info.extra)
	if err != nil || !configured || strings.TrimSpace(ex.Pool) == "" {
		return
	}
	policy, perr := s.policyFor(ex.Pool, volumeName, ex.PersistPrivate, s.cipherPrefixesProvider(volumeName))
	if perr != nil {
		return
	}
	ctx := cache.EntryContext{Private: volume.TypePrivate(info.typ, info.directLink)}
	for _, pre := range prefixes {
		if policy.Decide(pre+"/whole-part-probe", -1, ctx).Part != cache.PartWhole {
			continue
		}
		if _, loaded := s.warned.LoadOrStore("whole-part-cipher:"+volumeName, struct{}{}); !loaded {
			s.log.Warn("密文源建议 part=window：PartWhole 不新建窗口条目，secretdata 的窗口级缓存将退化为直读",
				"volume", volumeName, "prefix", pre)
		}
		return
	}
}

// markCipherSourceLocked 是 markCipherSource 的持锁版本（装配扫描/回滚共用）。调用方持 cipherMu。
func (s *Service) markCipherSourceLocked(wrapper, volumeName, prefix string) {
	if s.cipherSources == nil {
		s.cipherSources = map[string][]string{}
	}
	if s.cipherWrappers == nil {
		s.cipherWrappers = map[string][]cipherSourceKey{}
	}
	if s.cipherRefs == nil {
		s.cipherRefs = map[cipherSourceKey]int{}
	}
	key := cipherSourceKey{target: volumeName, prefix: prefix}
	if wrapper != "" && slices.Contains(s.cipherWrappers[wrapper], key) {
		return // 同一 wrapper 重复登记（恢复扫描/重试）不得抬高计数
	}
	if wrapper != "" {
		s.cipherWrappers[wrapper] = append(s.cipherWrappers[wrapper], key)
	}
	s.cipherRefs[key]++
	if !slices.Contains(s.cipherSources[volumeName], prefix) {
		s.cipherSources[volumeName] = append(s.cipherSources[volumeName], prefix)
	}
}

// cipherSourceKey 是一条密文前缀登记的身份（目标卷 + 前缀）。
type cipherSourceKey struct {
	target string
	prefix string
}

// revokeCipherWrapperLocked 撤销某 wrapper 的全部前缀贡献（引用计数归零才真正移除）。
//
// 返回是否真的移除了至少一个前缀（供调用方决定是否记日志）。调用方持 cipherMu。
func (s *Service) revokeCipherWrapperLocked(wrapper string) bool {
	keys, ok := s.cipherWrappers[wrapper]
	if !ok {
		return false
	}
	delete(s.cipherWrappers, wrapper)
	removed := false
	for _, key := range keys {
		s.cipherRefs[key]--
		if s.cipherRefs[key] > 0 {
			continue
		}
		delete(s.cipherRefs, key)
		if p, found := removeOnce(s.cipherSources[key.target], key.prefix); found {
			s.cipherSources[key.target] = p
			removed = true
			if len(p) == 0 {
				delete(s.cipherSources, key.target)
			}
		}
	}
	return removed
}

// removeOnce 返回删掉首个 v 之后的切片（found=false 表示 v 不在 s 中；删空时返回 nil 切片）。
func removeOnce(s []string, v string) ([]string, bool) {
	for i, cur := range s {
		if cur != v {
			continue
		}
		out := append(append(make([]string, 0, len(s)-1), s[:i]...), s[i+1:]...)
		return out, true
	}
	return s, false
}

// addCipherSources 从单条卷声明推导密文内容目标（**仅** `type: secretdata`），
// 校验目标卷存在且同 owner/显式服务级声明后登记前缀。
//
// 安全边界（审查 Important-1/2/3/4）：
//   - 只解析 `type == secretdata` 的 `extra.target` / `extra.source`；任意其它类型（尤其普通
//     user 卷）在 `extra.secret_url` 或其它键里写别的卷名都不能产生密文放行；
//   - 目标卷必须存在且归属同一 owner（配置声明卷 = 服务级显式共享语义）；
//   - **owner 非空时前缀首段必须等于 owner**（Important-3）：用户面 `target: base/<子路径>`
//     的子路径是「owner 键空间内的相对路径」，首段不是本 owner 的前缀意味着跨租户目录，
//     一律 Warn + fail-closed（不登记）；
//   - 只登记 **user 桶子路径前缀**（`base/<owner>/user/<子路径>`）；**整卷形态不自动放行**
//     （封装足迹对整卷跳过形态校验），需目标卷显式 `persist_private`（见 persistPrivateFor）；
//   - 登记按 wrapper 卷名索引并引用计数，删除 wrapper 时自动撤销（见 revokeCipherWrapperLocked）。
//
// `extra.secret_url` 指向的是**密钥材料**（secrets 卷），不是内容 ⇒ 永不登记为密文来源，
// 只做 scheme/归属校验并告警（见 validateSecretURL）。
func (s *Service) addCipherSources(v volume.Volume, owner string) {
	base, prefix, whole, ok := SecretdataCipherTarget(v)
	if !ok {
		return
	}
	if !s.volumeExistsForOwner(base, owner) {
		s.warnOnce("cipher-target:"+v.Name,
			"secretdata 卷的内容目标卷不存在或跨 owner，忽略密文缓存标记（fail-closed）",
			"volume", v.Name, "target", base, "owner", owner)
		return
	}
	if whole {
		// 整卷足迹（`target: <卷>` / `source: "<卷>:"`）**不自动放行**：封装足迹对整卷跳过
		// 形态校验，无法证明整卷密文专用；自动放行会把 meta/chunk/version 等非 user 桶一并
		// 纳入。整卷缓存必须由用户对目标卷显式 `extra.cache.persist_private: true`。
		if !s.persistPrivateFor(base, owner) {
			s.warnOnce("whole-cipher:"+v.Name,
				"整卷密文目标不自动放行缓存：如需整卷缓存请对目标卷显式 extra.cache.persist_private: true",
				"volume", v.Name, "target", base, "owner", owner)
		}
		return
	}
	if !cipherPrefixInOwnerScope(prefix, owner) {
		s.warnOnce("cipher-owner:"+v.Name,
			"secretdata 的内容目标子路径首段不是调用者 owner，忽略密文缓存标记（fail-closed：防跨租户放行）",
			"volume", v.Name, "target", base, "prefix", prefix, "owner", owner)
		return
	}
	// 自动推导只放行 **user 桶子路径**前缀（policy 侧同一判据是最终强制；此处提前诊断）。
	if bucket, _, bok := volume.BucketOf(prefix); !bok || !strings.EqualFold(bucket, "user") {
		s.warnOnce("cipher-prefix:"+v.Name,
			"secretdata 的内容目标子路径不是 user 桶，自动密文缓存不生效（需 <owner>/user/... 前缀）",
			"volume", v.Name, "target", base, "prefix", prefix)
		return
	}
	wrapperKey := v.Name
	if owner != "" {
		wrapperKey = volume.VolumeInstanceKey(owner, v.Name)
	}
	targetKey := base
	if _, isCfg := s.cfgVolumes[base]; !isCfg && owner != "" {
		targetKey = volume.VolumeInstanceKey(owner, base)
	}
	s.markCipherSource(wrapperKey, targetKey, prefix)
}

// cipherPrefixInOwnerScope 报告前缀首段是否属于 owner 键空间（owner 为空 = 配置声明卷的
// 服务级语义，不限制）。
func cipherPrefixInOwnerScope(prefix, owner string) bool {
	if owner == "" {
		return true
	}
	first, _, _ := strings.Cut(strings.Trim(prefix, "/"), "/")
	return strings.EqualFold(first, owner)
}

// persistPrivateFor 报告目标卷是否显式启用了 `extra.cache.persist_private`。
func (s *Service) persistPrivateFor(base, owner string) bool {
	if info, ok := s.cfgVolumes[base]; ok {
		ex, configured, err := volumeCacheExtra(base, info.extra)
		return err == nil && configured && ex.PersistPrivate
	}
	if owner == "" {
		return false
	}
	if store := s.uvStore.Load(); store != nil {
		if uv, err := store.Get(owner, base); err == nil && uv != nil {
			ex, configured, cerr := volumeCacheExtra(base, uv.Extra)
			return cerr == nil && configured && ex.PersistPrivate
		}
	}
	return false
}

// volumeExistsForOwner 校验卷存在且归属同 owner：配置声明卷视为服务级共享；用户卷必须
// 同 owner 存在于 store。
func (s *Service) volumeExistsForOwner(name, owner string) bool {
	if _, ok := s.cfgVolumes[name]; ok {
		return true
	}
	if owner == "" {
		return false
	}
	if store := s.uvStore.Load(); store != nil {
		if uv, err := store.Get(owner, name); err == nil && uv != nil {
			return true
		}
	}
	return false
}

// SecretdataCipherTarget 解析 secretdata 卷的内容容器：返回 (目标卷, 前缀, 是否整卷, ok)。
//
// 导出形态供装配/迁移翻译复用（同一解析实现，避免两处口径漂移）。
//
// 同时识别两种声明词汇（避免 config.example.yaml 推荐的 `extra.source` 形态不登记）：
//   - 用户面 `extra.target: "<卷>/<子路径>"`（嵌套）或 `"<卷>"`（整卷）；
//   - 装配词汇 `extra.source: "<卷>:<子路径>"`（`"<卷>:"` = 整卷）。
//
// `local`/空/绝对本地路径/`targets`（本地 root 列表）不产生卷名引用（ok=false）。
func SecretdataCipherTarget(v volume.Volume) (base, prefix string, whole, ok bool) {
	if v.Type != volume.TypeSecretdata {
		return "", "", false, false
	}
	t := strings.TrimSpace(volume.ExtraStr(v.Extra, "target"))
	if t != "" && t != "local" && !filepath.IsAbs(t) {
		if base, sub, nested := serverenclosure.ParseNestedTarget(t); nested {
			return base, strings.Trim(sub, "/"), false, true
		}
		if !strings.ContainsAny(t, `/\\:`) {
			return strings.Trim(t, "/"), "", true, true
		}
	}
	if raw := strings.TrimSpace(volume.ExtraStr(v.Extra, "source")); raw != "" {
		return parseEnclosureSource(raw)
	}
	return "", "", false, false
}

// parseEnclosureSource 解析装配词汇 `extra.source: "<卷>:<子路径>"`（`"<卷>:"` = 整卷）。
//
// 与 enclosure 包的 splitSource 同形态；此处只做安全解析（首冒号分段、拒绝 `..` 逃逸），
// 真正的声明合法性仍由 enclosure.Parse 在装配期 fail-closed 校验。
func parseEnclosureSource(raw string) (base, prefix string, whole, ok bool) {
	i := strings.IndexByte(raw, ':')
	if i <= 0 {
		return "", "", false, false
	}
	base = strings.TrimSpace(raw[:i])
	if base == "" {
		return "", "", false, false
	}
	p := strings.ReplaceAll(strings.TrimSpace(raw[i+1:]), `\`, "/")
	p = strings.Trim(p, "/")
	if p == "" {
		return base, "", true, true
	}
	clean := path.Clean(p)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", "", false, false
	}
	return base, clean, false, true
}

// validateSecretURL 校验 secretdata 的 `extra.secret_url`：scheme 必须是 secrets，具名目标卷
// 必须存在且同 owner（per-owner 默认 secrets 桶除外）。**不登记为密文内容来源**——那里存的是
// 密钥材料；本函数只为「配置指向了不可见的他人/未声明卷」提供一次性告警。
func (s *Service) validateSecretURL(v volume.Volume, owner string) {
	if v.Type != volume.TypeSecretdata {
		return
	}
	raw := strings.TrimSpace(volume.ExtraStr(v.Extra, "secret_url"))
	if raw == "" {
		return
	}
	if u, err := neturl.Parse(raw); err != nil || !strings.EqualFold(u.Scheme, "secrets") {
		s.warnOnce("secret-url-scheme:"+v.Name,
			"secretdata 卷的 extra.secret_url 非法（必须 secrets://<卷名>/<名>），忽略",
			"volume", v.Name)
		return
	}
	target, err := secrets.VolumeFromURL(raw)
	if err != nil || target == "" {
		s.warnOnce("secret-url-target:"+v.Name,
			"secretdata 卷的 extra.secret_url 无法解析目标卷，忽略", "volume", v.Name)
		return
	}
	if secrets.IsDefaultVolumeRef(raw) {
		return // per-owner 默认 secrets 桶：无具名卷可校验
	}
	if !s.volumeExistsForOwner(target, owner) {
		s.warnOnce("secret-url-scope:"+v.Name,
			"secretdata 卷的 extra.secret_url 指向不存在或跨 owner 的 secrets 卷（忽略，fail-closed）",
			"volume", v.Name, "target", target, "owner", owner)
	}
}

// markExplicitCipherPrefixes 登记并校验 `extra.cache.cipher_prefixes`（fail-closed）。
//
// 安全边界：显式前缀**绕过 user 桶判据**（密文容器首段是业务/容器名，不是 owner 桶），
// 因此必须能证明"该子树只可能存密文"——即它落在某个 `secretdata` 卷的**封印子树**内
// （enclosure 封印后只有 wrapper 能写）。做不到证明就拒绝启动，而不是静默放开明文落盘。
func (s *Service) MarkExplicitCipherPrefixes() error {
	if s == nil || s.cfg == nil {
		return nil
	}
	sealed := s.sealedCipherSubtrees()
	for i := range s.cfg.Volumes {
		vc := &s.cfg.Volumes[i]
		ex, declared, err := volumeCacheExtra(vc.Name, vc.Extra)
		if err != nil {
			return fmt.Errorf("卷 %q 的缓存配置非法: %w", vc.Name, err)
		}
		if !declared || len(ex.CipherPrefixes) == 0 {
			continue
		}
		if verr := validateExplicitPrefixes(vc.Name, ex.CipherPrefixes, sealed[vc.Name]); verr != nil {
			return verr
		}
		s.cipherMu.Lock()
		s.explicitCipher[vc.Name] = append([]string(nil), ex.CipherPrefixes...)
		s.cipherMu.Unlock()
	}
	return nil
}

// sealedCipherSubtrees 返回「目标卷 → secretdata 封印子树前缀」（"" = 整卷封印）。
func (s *Service) sealedCipherSubtrees() map[string][]string {
	sealed := map[string][]string{}
	for i := range s.cfg.Volumes {
		vc := &s.cfg.Volumes[i]
		v := volume.Volume{Name: vc.Name, Type: vc.Type, Extra: vc.Extra}
		base, prefix, whole, ok := SecretdataCipherTarget(v)
		if !ok {
			continue
		}
		if whole {
			prefix = ""
		}
		sealed[base] = append(sealed[base], prefix)
	}
	return sealed
}

// validateExplicitPrefixes 校验一个卷的显式密文前缀（fail-closed：无法证明只存密文即拒绝）。
func validateExplicitPrefixes(volumeName string, prefixes, sealed []string) error {
	if len(sealed) == 0 {
		return fmt.Errorf("卷 %q 声明了 extra.cache.cipher_prefixes，但它不是任何 secretdata 卷的内容目标"+
			"（fail-closed：无法证明该子树只存密文；明文卷请用 persist_private）", volumeName)
	}
	for _, pre := range prefixes {
		if !prefixWithinSealed(pre, sealed) {
			return fmt.Errorf("卷 %q 的 extra.cache.cipher_prefixes 前缀 %q 不在任何 secretdata 封印子树内 %v"+
				"（fail-closed：封印子树之外可能是明文）", volumeName, pre, sealed)
		}
	}
	return nil
}

// prefixWithinSealed 报告 pre 是否等于某封印子树或落在其下（"" = 整卷封印 ⇒ 恒真）。
func prefixWithinSealed(pre string, subs []string) bool {
	for _, sub := range subs {
		if sub == "" || pre == sub || strings.HasPrefix(pre, sub+"/") {
			return true
		}
	}
	return false
}

// explicitCipherPrefixesProvider 返回某卷显式密文前缀的**实时查询闭包**（与自动推导同口径）。
func (s *Service) explicitCipherPrefixesProvider(volumeName string) func() []string {
	return func() []string {
		s.cipherMu.Lock()
		defer s.cipherMu.Unlock()
		ps := s.explicitCipher[volumeName]
		if len(ps) == 0 {
			return nil
		}
		return append([]string(nil), ps...)
	}
}

// markCipherSourcesFromConfig 扫描全部配置声明卷（装配期一次）。
func (s *Service) markCipherSourcesFromConfig() {
	if s.cfg == nil {
		return
	}
	for i := range s.cfg.Volumes {
		vc := &s.cfg.Volumes[i]
		v := volume.Volume{Name: vc.Name, Type: vc.Type, Extra: vc.Extra}
		s.addCipherSources(v, "")
		s.validateSecretURL(v, "")
	}
}

// warnOnce 一次性告警（诊断去重）。
func (s *Service) warnOnce(key, msg string, args ...any) {
	if _, loaded := s.warned.LoadOrStore(key, struct{}{}); loaded {
		return
	}
	s.log.Warn(msg, args...)
}

// warnCacheExtraInvisibleOnce 对「缓存相关卷未启用 extra.cache」记一次性告警。
//
// 只在值得解释的情形告警：本卷有密文前缀登记（参与了 secretdata 缓存链路）且本侧没有
// 可用的 extra.cache；显式 `enabled: false` 是用户的明确选择，不告警。
func (s *Service) warnCacheExtraInvisibleOnce(name string, info volumeCacheInfo) {
	if !s.isCipherSource(name) || cacheExplicitlyDisabled(info.extra) {
		return
	}
	s.warnOnce("cache-extra:"+name,
		"卷是 secretdata 的密文内容目标但本侧未启用 extra.cache（enabled:true + pool），该卷不会被缓存",
		"volume", name, "type", info.typ)
}

// cacheExplicitlyDisabled 报告 extra.cache 是否显式写了 `enabled: false`（用户明确关闭）。
func cacheExplicitlyDisabled(extra map[string]any) bool {
	m, ok := extra["cache"].(map[string]any)
	if !ok {
		return false
	}
	enabled, ok := m["enabled"].(bool)
	return ok && !enabled
}

// forgetVolume 清除某卷的缓存事实（建卷失败回滚 / 卷删除）；不影响已落盘条目。
//
// 清除后必须按池**重估核对接线**：删除的卷可能正是 worker 的绑定视图（不重估会继续用
// 旧卷 FS Stat 新卷路径 ⇒ 误删条目），也可能让池从「单卷」变成「零卷」。重估同时覆盖
// 「同池卷删除 + 同名重建」：新卷装饰时绑定卷名相同但 FS 视图已换，reconcile 会停旧启新。
//
// **密文前缀按 wrapper 撤销**（Important-3）：被删卷可能正是某目标卷前缀的引用方；删除后
// 目标卷必须回到 nocache（引用计数归零时真正摘除前缀）。
func (s *Service) ForgetVolume(name string) {
	if s == nil {
		return
	}
	poolName := s.cachePoolForName(name)
	// 清除该卷的运行期池绑定（卷删除/建卷失败回滚）：否则已删卷仍占住缓存池并阻塞删池，
	// 同名重建还会继承旧池绑定。
	s.forgetRuntimeBinding(name)
	info, hasInfo := s.VolumeInfo(name)
	display, seg := forgetVolumeDisplaySegment(name, info, hasInfo)
	s.deleteVolumeInfos(name, display, info)
	s.cipherMu.Lock()
	s.revokeCipherWrapperLocked(name)
	s.cipherMu.Unlock()
	views := s.deleteVolumeLiveState(name, display, seg, info, hasInfo)
	if poolName != "" && views != nil {
		s.reconcileVerifyPool(poolName, views)
	}
}

func (s *Service) cachePoolForName(name string) string {
	if ex, ok := s.CacheBaseline(name); ok {
		return ex.Pool
	}
	return ""
}

func forgetVolumeDisplaySegment(name string, info volumeCacheInfo, hasInfo bool) (display, seg string) {
	display = name
	if hasInfo && info.display != "" {
		display = info.display
	} else if _, vn, ok := volume.SplitVolumeInstanceKey(name); ok {
		display = vn
	}
	seg = name
	if owner, vn, isUser := volume.SplitVolumeInstanceKey(name); isUser {
		if owner == "" {
			seg = vn
		} else {
			seg = volume.CacheVolumeSegment(owner, vn)
		}
	}
	if hasInfo && info.owner != "" {
		seg = volume.CacheVolumeSegment(info.owner, display)
	}
	return display, seg
}

func (s *Service) deleteVolumeInfos(name, display string, info volumeCacheInfo) {
	s.infos.Delete(name)
	if display == name {
		return
	}
	if pi, ok := s.infos.Load(display); ok {
		if pinfo, ok := pi.(volumeCacheInfo); ok && pinfo.owner == info.owner {
			s.infos.Delete(display)
		}
	}
}

func (s *Service) deleteVolumeLiveState(name, display, seg string, info volumeCacheInfo, hasInfo bool) cacheVerifyViews {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.liveCFS, name)
	delete(s.attachedRaw, name)
	if hasInfo && info.owner == "" && display != name {
		delete(s.liveCFS, display)
		delete(s.attachedRaw, display)
	}
	for sk, v := range s.segmentKeys {
		if v == name || sk == seg {
			delete(s.segmentKeys, sk)
		}
	}
	return s.verifyViews
}

// invalidateVolume 失效某卷在**全部池**中的缓存条目，并清除其卷事实与密文源登记
// （卷删除/同名重建前的安全收口）。
//
// 为什么必须做：卷删除后同名重建可能指向不同远端，旧条目仍是 clean/unverified 且可读
// ⇒ 会命中上一卷的内容（错误数据 + 隐私面），并长期占盘。条目的卷名是身份的一部分，
// 因此按卷名整卷失效即可覆盖该卷的全部路径与窗口条目。
//
// 失败（池已关闭/正在重建）只告警：重建本身会把盘上与状态库不一致的条目清理掉。
func (s *Service) InvalidateVolume(name string) {
	if s == nil {
		return
	}
	s.ForgetVolume(name)
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	pools := make([]*cache.Pool, 0, len(s.pools))
	for _, p := range s.pools {
		pools = append(pools, p)
	}
	s.mu.Unlock()
	seg := s.cacheSegment(name)
	for _, pool := range pools {
		if err := pool.InvalidatePrefix(seg, ""); err != nil {
			s.log.Warn("卷缓存失效失败（缓存条目可能残留到下次重建）", "volume", name, "error", err)
		}
	}
}

// invalidatePath 失效某卷内**单个路径前缀**的缓存条目（presign 直传完成后调用）。
//
// 优先走该卷已装配装饰器的 `CachedFS.Invalidate`（强一致入口，并已是「路径前缀失效」的
// 唯一实现）；装饰器尚未登记（如装配期之外的时间窗）时回落到该卷所在池的直接失效。
// 失败只告警——缓存是可丢弃的加速层，下一次重建会兜底。
func (s *Service) InvalidatePath(name, fsPath string) {
	s.invalidate(name, fsPath, false)
}

// invalidateObject 失效某卷内**单个远端对象**的全部缓存条目（含 `awaiting_upload`），不影响同前缀
// 的其它对象（对象存储里 `a` 与 `a/b` 可以是两个不同文件）。
//
// 用于「该对象的远端内容已由本层之外的写入决定」：presign 直传完成、以及**用户显式删除**
// （delete / rmdir 成功后该对象在用户视图已不存在——其 `awaiting_upload` 副本必须一并清掉，否则
// 仍可被 Stat 合成/OpenRead 命中，补传还会把它回写 = 删除后复活）。
func (s *Service) InvalidateObject(name, fsPath string) {
	s.invalidate(name, fsPath, true)
}

// invalidate 是失效入口的共同实现；object=true 走**对象精确**语义（含 awaiting_upload），
// 否则走路径前缀语义。
//
// ⚠️ 两个分支必须**互斥**（任务 13 第 4 轮 Important）：此前先无条件跑 `cfs.Invalidate`
// （= `pool.InvalidatePrefix`，含 awaiting_upload）再跑 `InvalidateObject`，使得生产热路径
// （装饰器存在）下「对象精确」实际退化回前缀语义——删除对象 `a` 会连带清掉 `a/b` 的条目
// 并销毁其 awaiting_upload 唯一副本（对象存储里 `a` 与 `a/b` 可以是两个不同对象）。
func (s *Service) invalidate(name, fsPath string, object bool) {
	if s == nil {
		return
	}
	if cfs := s.cachedFS(name); cfs != nil {
		var err error
		if object {
			err = cfs.InvalidateObject(fsPath)
		} else {
			err = cfs.Invalidate(fsPath)
		}
		if err != nil {
			s.log.Warn("缓存失效失败（条目可能残留到下次核对/重建）",
				"volume", name, "path", fsPath, "object", object, "error", err)
		}
		return
	}
	poolName := ""
	if ex, ok := s.CacheBaseline(name); ok {
		poolName = ex.Pool
	}
	pool := s.PoolByName(poolName)
	if pool == nil {
		return
	}
	var err error
	seg := s.cacheSegment(name)
	if object {
		_, err = pool.InvalidateObject(seg, fsPath)
	} else {
		err = pool.InvalidatePrefix(seg, fsPath)
	}
	if err != nil {
		s.log.Warn("缓存失效失败（条目可能残留到下次核对/重建）",
			"volume", name, "path", fsPath, "object", object, "error", err)
	}
}

// volumeCacheSnapshot 是某卷名缓存登记的快照（建卷失败回滚用）。
//
// 为什么按 name 快照：`infos`/`liveCFS`/`cipherSources` 是全局 name 维度，而建卷 store 是
// (owner,name) 维度；跨 owner 同名卷时不能按请求 owner 判断「该不该撤销」。
type volumeCacheSnapshot struct {
	info    volumeCacheInfo
	hasInfo bool
	cfs     *cache.CachedFS
	cipher  []string
	// cipherKeys 是该卷**以 wrapper 身份**贡献过的前缀键（引用计数恢复用）。
	cipherKeys []cipherSourceKey
}

// snapshotVolume 快照某卷名当前的缓存登记（无任何登记 ⇒ 返回 nil）。
func (s *Service) SnapshotVolume(name string) *volumeCacheSnapshot {
	if s == nil {
		return nil
	}
	info, hasInfo := s.VolumeInfo(name)
	cipher := s.cipherPrefixes(name)
	s.cipherMu.Lock()
	keys := append([]cipherSourceKey(nil), s.cipherWrappers[name]...)
	s.cipherMu.Unlock()
	s.mu.Lock()
	cfs := s.liveCFS[name]
	s.mu.Unlock()
	if !hasInfo && cfs == nil && len(cipher) == 0 && len(keys) == 0 {
		return nil
	}
	return &volumeCacheSnapshot{info: info, hasInfo: hasInfo, cfs: cfs, cipher: cipher, cipherKeys: keys}
}

// restoreVolume 把卷名的缓存登记恢复到快照（建卷失败回滚）。
//
// 恢复后按**全部池**重估核对接线：本次失败尝试可能把卷指向了别的池（noteVolume 覆盖了
// extra/pool），恢复旧事实后需要让旧池保留 worker、新池撤掉可能被错误启动的 worker。
func (s *Service) RestoreVolume(name string, snap *volumeCacheSnapshot) {
	if s == nil {
		return
	}
	if snap == nil {
		s.ForgetVolume(name)
		return
	}
	if snap.hasInfo {
		s.infos.Store(name, snap.info)
	} else {
		s.infos.Delete(name)
	}
	// 密文登记按「wrapper → 前缀键」恢复：先撤销本次尝试可能新增的贡献（含引用计数），
	// 再把快照中的键重新登记一次 ⇒ 计数与快照一致，不会把已有 wrapper 的共享计数清掉。
	s.cipherMu.Lock()
	s.revokeCipherWrapperLocked(name)
	for _, key := range snap.cipherKeys {
		s.markCipherSourceLocked(name, key.target, key.prefix)
	}
	s.cipherMu.Unlock()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	if snap.cfs != nil {
		s.liveCFS[name] = snap.cfs
	} else {
		delete(s.liveCFS, name)
	}
	views := s.verifyViews
	pools := make([]string, 0, len(s.pools))
	for poolName := range s.pools {
		pools = append(pools, poolName)
	}
	s.mu.Unlock()
	if views == nil {
		return
	}
	for _, poolName := range pools {
		s.reconcileVerifyPool(poolName, views)
	}
}

// noteVolume 登记一个运行期新增卷的缓存事实（建卷路径在 WrapStorageVolume 之前调用）。
//
// 为什么需要显式登记：运行期建卷时 `capacity.WrapStorageVolume` 早于 store 落盘与
// `Set` 注册 ⇒ 装饰器此刻既查不到卷集合也查不到 store；不登记会让新卷在**本进程内**
// 到重启前都不缓存（配置了 `extra.cache` 却无声不生效）。
func (s *Service) NoteVolume(owner string, v volume.Volume) {
	if s == nil {
		return
	}
	translated := v
	if tv, nested := serverenclosure.TranslateNestedVolume(v); nested {
		translated = tv
	}
	key := volume.VolumeInstanceKey(owner, v.Name)
	info := volumeCacheInfo{
		typ:        v.Type,
		owner:      owner,
		display:    v.Name,
		directLink: v.DirectLink,
		extra:      v.Extra,
		enclosure:  enclosure.IsDeclared(translated),
	}
	s.infos.Store(key, info)
	if key != v.Name {
		// 兼容旧按名查法（测试/单 owner 调用）：显示名未被其它 owner 占用时登记别名；
		// 跨 owner 同名冲突时删除别名（无 owner 查询 fail-closed，绝不任取其一）。
		if prev, loaded := s.infos.Load(v.Name); loaded {
			if pi, ok := prev.(volumeCacheInfo); ok && pi.owner != "" && pi.owner != owner {
				s.infos.Delete(v.Name)
			} else {
				s.infos.Store(v.Name, info)
			}
		} else {
			s.infos.Store(v.Name, info)
		}
	}
	s.addCipherSources(v, owner)
	s.validateSecretURL(v, owner)
}

func (s *Service) policyFor(poolName, volumeName string, allowPrivate bool, prefixProvider func() []string) (*cache.Policy, error) {
	if s == nil || s.cfg == nil {
		return nil, fmt.Errorf("缓存策略不可用：cache wiring 未装配配置")
	}
	key := poolName + "\x00" + volumeName + "\x00" + boolKey(allowPrivate)
	if v, ok := s.policies.Load(key); ok {
		if policy, ok := v.(*cache.Policy); ok {
			return policy, nil
		}
	}
	pcfg, ok := s.cfg.CachePoolByName(poolName)
	if !ok {
		return nil, fmt.Errorf("缓存池 %q 未声明", poolName)
	}
	pc, err := pcfg.ToPolicyConfig()
	if err != nil {
		return nil, err
	}
	policy, err := cache.NewPolicy(pc, cache.BuiltinContext{
		AllowPrivate:                   allowPrivate,
		PrivatePrefixProvider:          prefixProvider,
		ExplicitCipherPrefixesProvider: s.explicitCipherPrefixesProvider(volumeName),
	})
	if err != nil {
		return nil, err
	}
	s.policies.Store(key, policy)
	return policy, nil
}

// volumeCacheExtra 解析卷 `extra.cache`（复用 config 包的唯一解析/类型校验实现）。
func volumeCacheExtra(name string, extra map[string]any) (config.VolumeCacheExtra, bool, error) {
	return config.VolumeConfig{Name: name, Extra: extra}.CacheExtra()
}

// boolKey 把布尔值渲染为策略缓存键片段。
func boolKey(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// reportOrphanStateBases 记录无主状态产物（只读扫描，不删除）。
func (s *Service) reportOrphanStateBases(storeDir string) {
	known := make(map[string]struct{}, len(s.pools))
	s.mu.Lock()
	for name := range s.pools {
		known[name] = struct{}{}
	}
	s.mu.Unlock()
	// 声明了但因重建失败被禁用的池也要算「已知」：它们的状态文件是正常持久状态，
	// 不是残留（否则每次启动都会误报）。
	for _, name := range s.declaredNames() {
		known[name] = struct{}{}
	}
	orphans, err := cache.ListOrphanStateBases(storeDir, known)
	if err != nil {
		s.log.Warn("扫描缓存状态库残留失败（不影响缓存能力）", "dir", storeDir, "error", err)
		return
	}
	if len(orphans) == 0 {
		return
	}
	s.log.Warn("检测到无主缓存状态产物（历史删池漏清的残留；用同名重建池时会自动清理）",
		"dir", storeDir, "count", len(orphans), "bases", orphans)
}

// declaredNames 返回全部已声明的池名（含因重建失败被禁用的）。
func (s *Service) declaredNames() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.declared))
	for name := range s.declared {
		out = append(out, name)
	}
	return out
}

// markPoolDisabled 记录「该池被禁用」及原因（幂等覆盖）。
func (s *Service) MarkPoolDisabled(name, reason string) {
	if s == nil || strings.TrimSpace(name) == "" {
		return
	}
	s.mu.Lock()
	if s.disabledPools == nil {
		s.disabledPools = map[string]string{}
	}
	s.disabledPools[name] = reason
	s.mu.Unlock()
}

// unmarkPoolDisabled 清除禁用记录（池成功装配或已删除时调用）。
func (s *Service) unmarkPoolDisabled(name string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	delete(s.disabledPools, name)
	s.mu.Unlock()
}

// disabledPoolList 返回被禁用的池（按池名排序，结果确定）。
func (s *Service) DisabledPoolList() []cacheDisabledPoolView {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	out := make([]cacheDisabledPoolView, 0, len(s.disabledPools))
	for name, reason := range s.disabledPools {
		out = append(out, cacheDisabledPoolView{Name: name, Reason: reason})
	}
	s.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// disabledReason 返回「该池被禁用」的原因（未禁用 ⇒ false）。
func (s *Service) DisabledReason(name string) (string, bool) {
	if s == nil {
		return "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	reason, ok := s.disabledPools[name]
	return reason, ok
}

// SetPoolReachabilityJudge 注入「源可达性」判定并**应用到全部已装配池**（新建池同样继承）。
//
// 未调用 ⇒ 不启用（淘汰行为与旧版一致）。判定只影响「先淘汰谁」，不影响读写语义。
func (s *Service) SetPoolReachabilityJudge(judge cache.ReachabilityJudge) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.reachability = judge
	pools := make([]*cache.Pool, 0, len(s.pools))
	for _, p := range s.pools {
		pools = append(pools, p)
	}
	s.mu.Unlock()
	for _, p := range pools {
		p.SetReachabilityJudge(judge)
	}
}

// Cfg 返回装配时的配置快照（nil 安全：nil receiver 或未持 cfg ⇒ nil）。
//
// **为什么要有它**（2026-12-05）：api 层（`cache_api.go` / `cache_admin_api.go`）
// 此前直接读 `h.Service.cfg`（私有字段）⇒ 搬包后无法编译。
// 暴露「行为」（取配置）而不是「结构」（字段），是域包可搬迁的前提。
func (s *Service) Cfg() *config.Config {
	if s == nil {
		return nil
	}
	return s.cfg
}

// Log 返回装配时的日志器（nil 安全）。
func (s *Service) Log() *slog.Logger {
	if s == nil {
		return slog.Default()
	}
	return slogutil.Default(s.log)
}

// CachePool 按名取已装配的池（wiring 独占生命周期，消费层只借引用）。
func (s *Service) CachePool(name string) *cache.Pool {
	if s == nil {
		return nil
	}
	return s.PoolByName(name)
}

// CacheSnapshotAny 是不透明快照句柄（与 pkg/server/uservolume.CacheSnapshot 同构）。
type CacheSnapshotAny = any

// SnapshotVolumeHandle / RestoreVolumeHandle 是以**不透明句柄**表达快照的适配方法：
// 让 `pkg/server/uservolume` 的窄接口无需 import 本包（避免 uservolume ↔ volumecache 成环）。
func (s *Service) SnapshotVolumeHandle(name string) any {
	snap := s.SnapshotVolume(name)
	if snap == nil {
		// 不返回 typed-nil：`any` 里包着 nil *volumeCacheSnapshot 时 `snap == nil` 为 false，
		// 消费方（uservolume.RestoreCache）会误走非空分支（虽当前再委托最终仍 ForgetVolume，
		// 但接口契约「空快照 = nil」被破坏，任何 `!= nil` 校验都会误判）。
		return nil
	}
	return snap
}

// RestoreVolumeHandle 用 handle 回滚缓存状态（非本包产生的句柄视为空快照 ⇒ 失效）。
func (s *Service) RestoreVolumeHandle(name string, handle CacheSnapshotAny) {
	snap, _ := handle.(*volumeCacheSnapshot)
	s.RestoreVolume(name, snap)
}

// Snapshot 是卷缓存状态的只读快照（供 /api/volumes 回显）。
type Snapshot = volumeCacheSnapshot
