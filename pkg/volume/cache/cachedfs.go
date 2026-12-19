// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// cachedfs.go 是远程卷的**本地缓存读路径 + 写穿接线 + 能力全量转发**装饰器（设计
// §8.1/§8.2/§8.3/§8.6）。
//
// 装配位置：整卷唯一入口 `WrapStorageVolume` 内部（`capacity` 装饰之内、远程 FS 之上），
// 因此配置卷 / 用户卷 / secretdata / 恢复卷自动继承，且卷 FS 仍只取一次（R27 预算不变）。
// 装饰后链：`... → CapacityFS → CachedFS → 远程 FS`。
//
// 职责刻意收窄：
//   - **读**：命中 clean/awaiting_upload/unverified 直接读本地（awaiting_upload 仅本节点可见）；
//     未命中回源，整文件读边读边落盘（**读到 EOF 才 Commit**，调用方提前 Close ⇒ Abort）；
//     Range 读按 **4 MiB 对齐窗口**查/落部分条目；`policy[].part=whole` 的文件**只停新建**
//     Part 条目——既有的 Part 仍可命中，miss 时直读请求区间不落盘（整文件条目照常缓存）。
//     `OpenRangeRead` 自行实现（不透传）。
//   - **结构面**：`ListDir`/`Stat`/`MakeDir` 透传——缓存层**不制造第二套目录视图**（R40）；
//     `Stat` 的唯一合成例外是 `awaiting_upload`（远端还没有该对象，需本节点可见）。
//   - **写**：同步**写穿**（`cachedfs_write.go`）——源流经容错 tee 同时喂给远端与本地，
//     远端成功转 clean、远端失败但本地完整转 awaiting_upload（待补传）。
//   - **能力面**：实现 `sync.DecoratorCapabilities` 全量转发（R21/R24），底层未实现的能力
//     一律返回 `sync.ErrUnsupported`，避免装饰链上层断言恒 false ⇒ 静默降级。
//
// 失败一律 **fail-open**：缓存读/写失败只影响「这次有没有加速」，绝不中断业务读写；本地
// 文件读写错误（含淘汰/自愈）直接视为未命中回源。回源去重（single-flight）按
// `(volume, path, part)` 用 `pkg/waitq` 串行化，避免同一窗口被并发重复下载。
package cache

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// windowSize 是部分条目的**对齐窗口**大小（4 MiB）。
//
// 取值与分块上传 / 秒传对账的块粒度（sync.BlockMD5Size）一致：窗口是缓存的物理落盘单位，
// 一次未命中最多回源一个窗口，命中则可直接按偏移读本地。
const windowSize int64 = 4 << 20

// defaultFlightWait 是读 miss 单飞的**等待上限**。
//
// 单飞名额由 leader 持有到其读流 EOF/Close：若 leader 句柄泄漏（既不读完也不关闭），
// 同键读者不能无限阻塞。超时即放弃去重、自行回源（代价是多一次远端读，正确性不受影响）。
// 取值偏保守：正常整文件流式读远快于此；仅异常泄漏才触发。
const defaultFlightWait = time.Minute

// FSOptions 是 CachedFS 的构造参数（由装配层按卷给出）。
type FSOptions struct {
	// Volume 是卷名（条目身份的一部分；布局 v1 本地物理名以卷名为首段）。
	Volume string
	// Policy 是缓存策略；nil 表示使用**内置默认策略**（允许缓存，但保留内置排除：
	// 非法路径 / 私密卷（未显式允许）/ 非 user 桶 / `.meta` 与 `.sproxy-` 前缀）。
	// 装配层应显式提供策略以启用用户规则。
	Policy *Policy
	// Entry 是卷级条目上下文（Private 由装配层按卷私密性注入，内置规则据此排除未显式
	// 允许的私密卷）。IllegalPath 供装配层在「整卷路径已知不可安全落盘」时注入；本层
	// **不写**该字段——逐条路径的安全校验走 EntryRef.Validate，失败即 nocache。
	Entry EntryContext
	// SizeCacheTTL 是区间读**远端大小**探测结果的缓存时长（P2-1）。
	// 0 = 默认 2s；>0 = 指定 TTL；**<0 = 关闭缓存**（每次区间读都重新确认远端大小）。
	// 缓存只影响「带外变更多快可见」，不影响命中内容本身（条目窗口缺失仍回源）。
	SizeCacheTTL time.Duration
}

// fsBinding 是一次「缓存池 + 策略」绑定快照。用原子指针整体替换，使运行期改绑定
// 不需要重建卷 FS 链（原池的在途操作继续使用旧快照，不出现池/策略错配）。
type fsBinding struct {
	pool   *Pool
	policy *Policy
}

// CachedFS 是远程卷的本地缓存读装饰器（并发安全）。
type CachedFS struct {
	inner syncpkg.FS
	// bind 是当前绑定（原子替换；Rebind 改池/策略）。nil 表示未初始化（容错回落）。
	bind atomic.Pointer[fsBinding]
	opts FSOptions
	// enabled 是**运行期开关**（设计 §5.2）：关闭时全部读写透传底层，不命中、不回填、
	// 不写穿；**不删除已落盘条目**（重新开启即可复用）。默认 true（构造即可用）。
	// 独立于策略：策略决定「哪些路径可缓存」，本开关决定「缓存功能是否启用」。
	enabled atomic.Bool
	// staging 是惰性构造的 staging 提供者（每卷实例；见 StagingProvider），随绑定的
	// (pool, policy) 变化重建——旧提供者由在途上传继续持有。
	staging        syncpkg.StagingProvider
	stagingMu      sync.Mutex
	stagingBinding *fsBinding
	// flights 是读 miss 的单飞表（per 条目、进程内）。
	flights *flights
	// storeWarnAt 是「无可写缓存盘」WARN 的节流时间戳（UnixNano；每分钟最多一条）。
	storeWarnAt atomic.Int64
	// storeFailWarnAt 是「窗口落盘失败（非无可写盘，如权限/IO 错误）」WARN 的节流时间戳。
	storeFailWarnAt atomic.Int64
	// panicHook 在指定缓存侧操作入口注入一次 panic（生产恒 nil）。仅测试用来确定性覆盖
	// P1-8 的 recover 路径：注入点选定在**不持锁**的位置，避免把池/状态库的互斥量留在
	// 锁定状态（那会让测试自身的清理死锁，而不是验证 recover）。
	panicHook func(op string)
	// sizeCache 是区间读的远端大小短 TTL 缓存（P2-1：连续窗口读只 Stat 一次）。
	sizeCache *sizeCache
}

// maybePanic 在配置了测试注入点时按操作名触发 panic（生产为空操作）。
func (c *CachedFS) maybePanic(op string) {
	if c != nil && c.panicHook != nil {
		c.panicHook(op)
	}
}

// NewCachedFS 用底层远程 FS 与缓存池构造读缓存装饰器。
//
// 构造期校验装配参数（fail-closed，不静默降级为全透传）：inner 必须非 nil；Volume 必须是
// 合法段名（条目身份/失效前缀都依赖它）。pool 为 nil 表示缓存未启用，此时本层退化为纯
// 透传（仍要求 Volume 合法，避免装配点「以为开了缓存其实没有」而无法定位）。
func NewCachedFS(inner syncpkg.FS, pool *Pool, opts FSOptions) (*CachedFS, error) {
	if inner == nil {
		return nil, errors.New("cache: NewCachedFS 需要底层 FS")
	}
	if !storage.ValidSegmentName(opts.Volume) {
		return nil, fmt.Errorf("cache: 非法卷名 %q（不能为空/含路径分隔符/保留设备名）", opts.Volume)
	}
	if opts.Policy == nil {
		opts.Policy = fallbackPolicy()
	}
	c := &CachedFS{inner: inner, opts: opts, flights: newFlights(),
		sizeCache: newSizeCache(opts.SizeCacheTTL)}
	c.bind.Store(&fsBinding{pool: pool, policy: opts.Policy})
	// 默认开启：构造即可用（装配层随后按声明式基线/运行期覆盖修正）。
	c.enabled.Store(true)
	return c, nil
}

// currentBinding 返回当前绑定快照（永不为 nil；未初始化时回落内置安全策略、无池）。
func (c *CachedFS) currentBinding() *fsBinding {
	if c == nil {
		return &fsBinding{policy: fallbackPolicy()}
	}
	if b := c.bind.Load(); b != nil {
		return b
	}
	return &fsBinding{policy: fallbackPolicy()}
}

// currentPool 返回当前绑定池（nil = 未绑定/缓存不可用）。
func (c *CachedFS) currentPool() *Pool { return c.currentBinding().pool }

// currentPolicy 返回当前绑定策略（永不为 nil）。
func (c *CachedFS) currentPolicy() *Policy {
	if b := c.currentBinding(); b.policy != nil {
		return b.policy
	}
	return fallbackPolicy()
}

// BindingPool 返回当前绑定池（供装配层判断有效绑定；nil = 未绑定）。
func (c *CachedFS) BindingPool() *Pool { return c.currentPool() }

// Rebind 运行期切换缓存绑定（池 + 策略）。旧绑定被在途操作持有时继续有效，新操作
// 立刻使用新绑定；已有池条目不做搬迁（由各池自己的淘汰/核对/清空处理）。
func (c *CachedFS) Rebind(pool *Pool, policy *Policy) {
	if c == nil {
		return
	}
	if policy == nil {
		policy = fallbackPolicy()
	}
	c.bind.Store(&fsBinding{pool: pool, policy: policy})
}

// SetEnabled 设置运行期开关（关闭 ⇒ 纯透传：不命中、不回填、不写穿；**不删除**已落盘条目）。
//
// 装配层经卷设置分区调用（`PUT /api/volumes/{name}/settings/cache`）。关闭后再开启无需
// 重建装饰器，既有条目重新可用；`awaiting_upload` 补传不受影响（本开关只管缓存读写）。
func (c *CachedFS) SetEnabled(on bool) { c.enabled.Store(on) }

// Enabled 返回当前运行期开关状态（默认 true）。
func (c *CachedFS) Enabled() bool { return c.enabled.Load() }

// StagingProvider 返回本卷的 staging 提供者（装配层注入到具体后端实现，如 baidupcs
// 的上传中间文件）。pool 为 nil ⇒ 返回 nil（未开缓存的卷不注入，零退化）。
//
// 与 `NewStagingProvider(pool)` 的差别（安全 M2）：provider 使用**本卷真实策略与条目
// 上下文**（`c.opts.Policy` / `c.opts.Entry`）——`StagingPath`/`CommitStaging` 与
// `cacheableRef` 同一判据，不会为 cipher-prefix / private / nocache 路径分配 staging 或
// 登记缓存条目。同时尊重运行期开关：关闭时分配返回 ErrStagingDisabled、转正改为放弃。
func (c *CachedFS) StagingProvider() syncpkg.StagingProvider {
	b := c.currentBinding()
	if b.pool == nil {
		return nil
	}
	c.stagingMu.Lock()
	defer c.stagingMu.Unlock()
	if c.staging != nil && c.stagingBinding == b {
		return c.staging
	}
	c.staging = &gatedStagingProvider{
		inner: newStagingProvider(b.pool, c.currentPolicy(), c.opts.Entry),
		owner: c,
	}
	c.stagingBinding = b
	return c.staging
}

// gatedStagingProvider 是受 CachedFS 运行期开关约束的 staging 提供者包装。
type gatedStagingProvider struct {
	inner syncpkg.StagingProvider
	owner *CachedFS
}

// StagingPath 在开关关闭时拒绝分配（调用方回退既有本地临时目录）。
func (g *gatedStagingProvider) StagingPath(ctx context.Context, ref syncpkg.StagingRef) (string, error) {
	if !g.owner.cacheUsable() {
		return "", ErrStagingDisabled
	}
	return g.inner.StagingPath(ctx, ref)
}

// CommitStaging 在开关关闭时**放弃**中间文件（不转成缓存条目，但清理磁盘），并返回
// ErrStagingDisabled；调用方按「本次未缓存」处理。
func (g *gatedStagingProvider) CommitStaging(ctx context.Context, ref syncpkg.StagingRef, stagedPath string) error {
	if !g.owner.cacheUsable() {
		_ = g.inner.AbortStaging(context.WithoutCancel(ctx), ref, stagedPath)
		return ErrStagingDisabled
	}
	return g.inner.CommitStaging(ctx, ref, stagedPath)
}

// AbortStaging 恒委托（放弃是清理动作，不受开关影响）。
func (g *gatedStagingProvider) AbortStaging(ctx context.Context, ref syncpkg.StagingRef, stagedPath string) error {
	return g.inner.AbortStaging(ctx, ref, stagedPath)
}

var _ syncpkg.StagingProvider = (*gatedStagingProvider)(nil)

// cacheUsable 报告缓存读写路径是否可用（池存在且开关开启）。
func (c *CachedFS) cacheUsable() bool {
	return c.currentPool() != nil && c.enabled.Load()
}

// fallbackPolicy 返回未注入策略时的**安全默认**：默认允许缓存，但内置排除（非法路径 /
// 私密卷 / 非 user 桶 / `.meta` 与 `.sproxy-` 前缀）恒先生效——nil 策略绝不等于
// 「什么都缓存」（否则漏传策略的装配点会把 sidecar/内部桶也落盘）。
func fallbackPolicy() *Policy {
	p, err := NewPolicy(PolicyConfig{DefaultAction: ActionCache}, BuiltinContext{})
	if err != nil {
		// 常量配置（无用户规则、合法默认动作）构造失败即编程错误。
		panic("cache: 内置默认策略构造失败: " + err.Error())
	}
	return p
}

// Inner 透明暴露被包装 FS（`sync.Innermost` 据 `Inner() FS` 逐层下探到原始卷）。
func (c *CachedFS) Inner() syncpkg.FS { return c.inner }

// ListDir 透传目录列举（缓存层不持有目录视图，R40）。
func (c *CachedFS) ListDir(ctx context.Context, dir string) ([]syncpkg.Entry, error) {
	return c.inner.ListDir(ctx, dir)
}

// MakeDir 透传建目录（与列表同口径：结构面不缓存）。
func (c *CachedFS) MakeDir(ctx context.Context, dir string) error {
	return c.inner.MakeDir(ctx, dir)
}

// Stat 透传远端元信息；**唯一例外**是 `awaiting_upload` 与 `unverified && Rebuilt`——两者都
// 属于「本地有数据、远端证据尚未确认」：`awaiting_upload` 的远端写入失败/尚未补传；`Rebuilt`
// 是启动重建登记、尚未与远端核对。此时远端**通常不存在**该对象（典型来源是写穿**失败**
// 留下的 awaiting_upload 在状态库丢失后被重建为 unverified；其次是远端对象被带外删除）。
// 若 Stat 报不存在而 OpenRead 又能读到内容，用户视图会自相矛盾（“Stat 不存在但能读到”），
// 直到核对 salvage 才收敛。
//
// **与 OpenRead 的一致性只覆盖上述「远端证据未确认」子集**：`clean` 已由核对证明与远端
// 一致，Stat 必须透传远端（不能把缓存元信息伪装成远端事实——Stat 被存在性门消费，如
// presign complete / 配额 prev-size / 备份预检，合成会误判「远端有文件」）。
//
// 已知边界（裁定：安全优先）：**非 `Rebuilt` 的 unverified**（side/清单代数不一致时的
// 回滚降级态）也读得到本地，但 Stat 仍透传远端。它们通常「远端从未有该内容」，若合成
// 存在性会让上述存在性门误判远端有文件（数据面错误）；矛盾只影响极罕见的代数回滚降级态，
// 且会被后台核对收敛（`ttl_verify` 按远端 Stat 判定并清出/降级），故接受。
//
// 选择「Stat 合成」而不是「OpenRead 回源」：回源会让重建后的每个 unverified 读都先付一次
// 远端往返（正是缓存要消除的成本），而 Stat 合成不改变读路径的命中语义。
//
// 缓存侧逻辑 panic 一律 recover（P1-8）：记 degraded + Error（含 stack）后透传 inner。
func (c *CachedFS) Stat(ctx context.Context, p string) (e *syncpkg.Entry, err error) {
	defer c.recoverCachePanic("Stat", p, func() { e, err = c.inner.Stat(ctx, p) })
	c.maybePanic("Stat")
	if e, ok := c.lookupLocalState(p); ok {
		return &syncpkg.Entry{Name: path.Base(p), Path: p, Size: e.Size, MTime: e.MTime}, nil
	}
	return c.inner.Stat(ctx, p)
}

// SourceStat 实现 `sync.SourceStatter`：返回**底层事实**的 Stat，跳过本层的 `awaiting_upload`
// / `unverified && Rebuilt` 元信息合成。
//
// 为什么必须提供：外层 `trusted` 的写后/前置交叉校验要回答「**远端内容**是否仍与 sidecar
// 一致」，读到合成值会得出错误结论（典型后果：把刚写好的正确 sidecar 判成陈旧而删除，
// 该对象此后读路径无校验）。消费方经 `sync.AssertSourceStatter` 取本能力，不可用时回落
// 普通 `Stat`（旧链行为）。
//
// 语义等价于「若本层不在链上，内层会返回什么」：普通路径本来就直接透传（`Stat` 的透传
// 分支），这里对**所有**路径一律透传，不做任何改写。
func (c *CachedFS) SourceStat(ctx context.Context, p string) (*syncpkg.Entry, error) {
	return c.inner.Stat(ctx, p)
}

// recoverCachePanic 是缓存层所有**业务读/写入口**的统一 panic 兜底（P1-8）。
//
// 为什么必须 recover：`CachedFS` 挂在业务读路径上，panic 会穿透到 HTTP handler，把
// 「缓存只加速、失败 fail-open」变成请求失败。捕获后记 degraded 计数 + 带 stack 的 Error，
// 并调用 fallback 完成本次调用（通常是把工作交给 inner 或返回其错误）——**不得**返回半开
// 句柄：fallback 是全新的一次执行，与 panic 前的局部状态无关。
//
// 写路径的 fallback 必须已消费输入（见 cachedfs_write.go 的调用点注释）。
func (c *CachedFS) recoverCachePanic(op, p string, fallback func()) {
	r := recover()
	if r == nil {
		return
	}
	c.recordPanicRecovered()
	slog.Error("缓存层 panic 已恢复（fail-open 继续服务）", "volume", c.opts.Volume, "op", op,
		"path", p, "panic", r, "stack", string(debug.Stack()))
	fallback()
}

// lookupLocalState 返回 p 对应的本地条目，且该条目属于「远端证据未确认」的**可合成**
// 状态：`awaiting_upload` 与 `unverified && Rebuilt`（见 Stat 的注释）。仅当策略**仍允许**
// 缓存该路径时才返回 true——否则 Stat 会报告本层已不再服务的本地副本，令存在性门误判
// 远端有文件（安全 MEDIUM）。
//
// 运行期开关关闭 / 路径不可缓存 / 记录不存在 / 策略已排除 ⇒ ok=false（纯透传）。
func (c *CachedFS) lookupLocalState(p string) (Entry, bool) {
	e, ok := c.lookupLocalEntry(p)
	if !ok {
		return Entry{}, false
	}
	if e.State != StateAwaitingUpload && (e.State != StateUnverified || !e.Rebuilt) {
		return Entry{}, false
	}
	if !c.cacheable(c.wholeRef(p), e.Size) {
		return Entry{}, false
	}
	return e, true
}

// lookupLocalEntry 按路径取本地条目记录（Validate → Lookup），不判状态、不套策略。
// 供状态判定与 DirectURL 的 awaiting_upload 拒直链共用。
func (c *CachedFS) lookupLocalEntry(p string) (Entry, bool) {
	if !c.cacheUsable() {
		return Entry{}, false
	}
	ref := c.wholeRef(p)
	if err := ref.Validate(); err != nil {
		return Entry{}, false
	}
	return c.currentPool().Lookup(ref)
}

// localOnlyEntry 返回 p 对应的 awaiting_upload 条目（不存在/非 awaiting_upload 返回 false）。
// **不套策略门**：DirectURL 依据它拒绝签发直链——awaiting_upload 的远端尚无对象，签出的直链
// 必然 404；策略后来排除该路径不改变「远端仍无此对象」这一事实。
// 运行期开关关闭时不做本地合成（纯透传，由底层表达远端事实）。
func (c *CachedFS) localOnlyEntry(p string) (Entry, bool) {
	e, ok := c.lookupLocalEntry(p)
	if !ok || e.State != StateAwaitingUpload {
		return Entry{}, false
	}
	return e, true
}

// OpenRead 打开整文件读：命中本地直接读；未命中回源并以「边读边落盘」方式缓存。
//
// 只有读到 **EOF** 才提交条目；调用方提前 Close 视为放弃本次缓存（Abort 中间文件）。
// 回源读取失败/缓存不可用一律降级为直连 inner（fail-open），不改变 inner 的 not-exist
// 语义（Stat 返回空 ⇒ 直接透传 inner.OpenRead，由底层表达「不存在」）。
// **运行期开关关闭时纯透传**（不查、不落盘）。
func (c *CachedFS) OpenRead(ctx context.Context, p string) (rc io.ReadCloser, err error) {
	defer c.recoverCachePanic("OpenRead", p, func() { rc, err = c.inner.OpenRead(ctx, p) })
	if !c.cacheUsable() {
		return c.inner.OpenRead(ctx, p)
	}
	ref, _, ok := c.cacheableRef(p, -1)
	if !ok {
		return c.inner.OpenRead(ctx, p)
	}
	if rc, hit := c.openLocalWhole(ref); hit {
		return rc, nil
	}
	return c.openRemoteWhole(ctx, p, ref)
}
