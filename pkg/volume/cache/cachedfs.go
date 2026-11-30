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
//   - **读**：命中 clean/local_only/unverified 直接读本地（local_only 仅本节点可见）；
//     未命中回源，整文件读边读边落盘（**读到 EOF 才 Commit**，调用方提前 Close ⇒ Abort）；
//     Range 读按 **4 MiB 对齐窗口**查/落部分条目；`policy[].part=whole` 的文件**只停新建**
//     Part 条目——既有的 Part 仍可命中，miss 时直读请求区间不落盘（整文件条目照常缓存）。
//     `OpenRangeRead` 自行实现（不透传）。
//   - **结构面**：`ListDir`/`Stat`/`MakeDir` 透传——缓存层**不制造第二套目录视图**（R40）；
//     `Stat` 的唯一合成例外是 `local_only`（远端还没有该对象，需本节点可见）。
//   - **写**：同步**写穿**（`cachedfs_write.go`）——源流经容错 tee 同时喂给远端与本地，
//     远端成功转 clean、远端失败但本地完整转 local_only（待补传）。
//   - **能力面**：实现 `sync.DecoratorCapabilities` 全量转发（R21/R24），底层未实现的能力
//     一律返回 `sync.ErrUnsupported`，避免装饰链上层断言恒 false ⇒ 静默降级。
//
// 失败一律 **fail-open**：缓存读/写失败只影响「这次有没有加速」，绝不中断业务读写；本地
// 文件读写错误（含淘汰/自愈）直接视为未命中回源。回源去重（single-flight）按
// `(volume, path, part)` 用 `pkg/waitq` 串行化，避免同一窗口被并发重复下载。
package cache

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	stdfs "io/fs"
	"log/slog"
	"math"
	"path"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/waitq"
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

// CachedFS 是远程卷的本地缓存读装饰器（并发安全）。
type CachedFS struct {
	inner syncpkg.FS
	pool  *Pool
	opts  FSOptions
	// enabled 是**运行期开关**（设计 §5.2）：关闭时全部读写透传底层，不命中、不回填、
	// 不写穿；**不删除已落盘条目**（重新开启即可复用）。默认 true（构造即可用）。
	// 独立于策略：策略决定「哪些路径可缓存」，本开关决定「缓存功能是否启用」。
	enabled atomic.Bool
	// staging/stagingOnce 是惰性构造的 staging 提供者（每卷实例；见 StagingProvider）。
	staging     syncpkg.StagingProvider
	stagingOnce sync.Once
	// flights 是读 miss 的单飞表（per 条目、进程内）。
	flights *flights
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
	c := &CachedFS{inner: inner, pool: pool, opts: opts, flights: newFlights(),
		sizeCache: newSizeCache(opts.SizeCacheTTL)}
	// 默认开启：构造即可用（装配层随后按声明式基线/运行期覆盖修正）。
	c.enabled.Store(true)
	return c, nil
}

// SetEnabled 设置运行期开关（关闭 ⇒ 纯透传：不命中、不回填、不写穿；**不删除**已落盘条目）。
//
// 装配层经卷设置分区调用（`PUT /api/volumes/{name}/settings/cache`）。关闭后再开启无需
// 重建装饰器，既有条目重新可用；`local_only` 补传不受影响（本开关只管缓存读写）。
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
	if c.pool == nil {
		return nil
	}
	c.stagingOnce.Do(func() {
		c.staging = &gatedStagingProvider{
			inner: newStagingProvider(c.pool, c.opts.Policy, c.opts.Entry),
			owner: c,
		}
	})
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
	return c.pool != nil && c.enabled.Load()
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

// Stat 透传远端元信息；**唯一例外**是 `local_only` 与 `unverified && Rebuilt`——两者都
// 属于「本地有数据、远端证据尚未确认」：`local_only` 的远端写入失败/尚未补传；`Rebuilt`
// 是启动重建登记、尚未与远端核对。此时远端**通常不存在**该对象（典型来源是写穿**失败**
// 留下的 local_only 在状态库丢失后被重建为 unverified；其次是远端对象被带外删除）。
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

// SourceStat 实现 `sync.SourceStatter`：返回**底层事实**的 Stat，跳过本层的 `local_only`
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
// 状态：`local_only` 与 `unverified && Rebuilt`（见 Stat 的注释）。仅当策略**仍允许**
// 缓存该路径时才返回 true——否则 Stat 会报告本层已不再服务的本地副本，令存在性门误判
// 远端有文件（安全 MEDIUM）。
//
// 运行期开关关闭 / 路径不可缓存 / 记录不存在 / 策略已排除 ⇒ ok=false（纯透传）。
func (c *CachedFS) lookupLocalState(p string) (Entry, bool) {
	e, ok := c.lookupLocalEntry(p)
	if !ok {
		return Entry{}, false
	}
	if e.State != StateLocalOnly && (e.State != StateUnverified || !e.Rebuilt) {
		return Entry{}, false
	}
	if !c.cacheable(c.wholeRef(p), e.Size) {
		return Entry{}, false
	}
	return e, true
}

// lookupLocalEntry 按路径取本地条目记录（Validate → Lookup），不判状态、不套策略。
// 供状态判定与 DirectURL 的 local_only 拒直链共用。
func (c *CachedFS) lookupLocalEntry(p string) (Entry, bool) {
	if !c.cacheUsable() {
		return Entry{}, false
	}
	ref := c.wholeRef(p)
	if err := ref.Validate(); err != nil {
		return Entry{}, false
	}
	return c.pool.Lookup(ref)
}

// localOnlyEntry 返回 p 对应的 local_only 条目（不存在/非 local_only 返回 false）。
// **不套策略门**：DirectURL 依据它拒绝签发直链——local_only 的远端尚无对象，签出的直链
// 必然 404；策略后来排除该路径不改变「远端仍无此对象」这一事实。
// 运行期开关关闭时不做本地合成（纯透传，由底层表达远端事实）。
func (c *CachedFS) localOnlyEntry(p string) (Entry, bool) {
	e, ok := c.lookupLocalEntry(p)
	if !ok || e.State != StateLocalOnly {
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

// openRemoteWhole 未命中时回源：先取远端大小（策略体积规则 + 写事务预留都用它），
// 再在单飞名额内二次查本地（可能与前一读者刚提交的条目竞争）。
func (c *CachedFS) openRemoteWhole(ctx context.Context, p string, ref EntryRef) (io.ReadCloser, error) {
	if !c.cacheUsable() {
		return c.inner.OpenRead(ctx, p)
	}
	remoteSize, ok := c.remoteFileSize(ctx, p)
	if !ok {
		c.recordMiss()
		return c.inner.OpenRead(ctx, p)
	}
	if !c.cacheable(ref, remoteSize) {
		return c.inner.OpenRead(ctx, p)
	}
	// 单飞：同一文件同一时刻只有一个读者回源，其余排队后重新查本地（命中即用）。
	unlock := c.flights.enter(ctx, c.flightKey(ref))
	if rc, hit := c.openLocalWhole(ref); hit {
		unlock()
		return rc, nil
	}
	h, err := c.pool.BeginWrite(ref, remoteSize)
	if err != nil {
		c.recordMiss()
		c.recordDegraded()
		unlock()
		return c.inner.OpenRead(ctx, p)
	}
	src, err := c.inner.OpenRead(ctx, p)
	if err != nil {
		h.Abort()
		unlock()
		return nil, err
	}
	c.recordMiss()
	return &teeReadCloser{src: src, handle: h, expected: remoteSize, unlock: unlock}, nil
}

// remoteFileSize 返回远端文件大小；不可判定（不存在/目录/Stat 错误）返回 ok=false。
//
// 整文件读路径**不**把「不可判定」伪装成不存在：ok=false 时调用方直接透传
// `inner.OpenRead`，由底层表达其真实语义（不存在 / 网络错误 / 权限），保持 fail-open。
func (c *CachedFS) remoteFileSize(ctx context.Context, p string) (int64, bool) {
	e, err := c.inner.Stat(ctx, p)
	if err != nil || e == nil || e.IsDir || e.Size < 0 {
		return 0, false
	}
	return e.Size, true
}

// openLocalWhole 在本地打开整文件条目；未命中/本地不可读返回 false（调用方回源）。
//
// 复用 `Pool.OpenEntry`（Pin 先于 Lookup，关闭「Lookup 后、打开前被淘汰」的窗口；
// 同一条目读取入口供 CachedFS 与其它消费层共用一份实现）。
//
// 命中与命中延迟在此计数；未命中不在此计（同一文件在单飞内会被探测两次，见 openRemoteWhole）。
// 缓存侧 panic 视为未命中（P1-8：读路径必须 fail-open，不得让池实现缺陷穿透 handler）。
func (c *CachedFS) openLocalWhole(ref EntryRef) (rc io.ReadCloser, hit bool) {
	defer c.recoverCachePanic("openLocalWhole", ref.Path, func() { rc, hit = nil, false })
	c.maybePanic("openLocalWhole")
	start := time.Now()
	rc, ok := c.pool.OpenEntry(ref) // OpenEntry 命中时内部推进 accessAt（LRU）
	if ok {
		c.recordHit(time.Since(start))
		return rc, true
	}
	return nil, false
}

// OpenRangeRead 实现区间定点读（**不得**透传 inner，否则窗口读完全绕过缓存）。
//
// 契约（sync.RangeReader）：size==0 ⇒ 空流成功；offset/size 为负、或 offset+size 越出
// 文件大小 ⇒ 错误；size>0 时必须恰好可读 size 字节（提前 EOF 由 RangeExactReader 转错误）。
//
// 文件大小的解析分两级（I1）：**本地缓存已完整覆盖请求区间时用本地已知大小**，不触远端
// Stat（远端 Stat 瞬时失败不影响纯本地命中；也避免每个窗口一次网盘 API）；只有本地覆盖
// 不足才查远端 Stat——仅当**明确判定不存在**（nil 或 `fs.ErrNotExist`）才返回 ErrNotExist，
// 其余 Stat 错误原样透传（不得伪装成不存在，否则破坏 openread_notexist 语义）。
//
// 命中判定顺序：整文件条目 / 全部窗口部分条目覆盖请求区间 ⇒ 直接读本地；否则按 4 MiB
// 对齐窗口查部分条目，未命中回源该窗口并落盘（fail-open：落盘失败仍正常返回本次数据）。
//
// panic 兜底（P1-8）：缓存判定 panic 时记 degraded 并 fail-open 透传 inner 的区间读；
// 校验类错误（负区间/溢出/越界/不存在）由 openRange 正常返回，**不**被吞掉。
func (c *CachedFS) OpenRangeRead(ctx context.Context, p string, offset, size int64) (rc io.ReadCloser, err error) {
	if offset < 0 || size < 0 {
		return nil, fmt.Errorf("cache: 非法区间 offset=%d size=%d", offset, size)
	}
	if size == 0 {
		return syncpkg.EmptyRangeReader(), nil
	}
	if offset > math.MaxInt64-size {
		return nil, fmt.Errorf("cache: 区间溢出 offset=%d size=%d", offset, size)
	}
	if !c.cacheUsable() {
		// 运行期开关关闭：不查本地、不落盘，直接透传 inner 的区间能力（无该能力则整文件读截取）。
		return c.passThroughRange(ctx, p, offset, size)
	}
	defer c.recoverCachePanic("OpenRangeRead", p, func() {
		rc, err = c.passThroughRange(ctx, p, offset, size)
	})
	c.maybePanic("OpenRangeRead")
	return c.openRange(ctx, p, offset, size)
}

// openRange 是 OpenRangeRead 的缓存判定主体（panic 由外层统一兜底，P1-8）。
//
// 策略判定在确定文件大小后进行（体积规则依赖 size），Decision 随流下传：PartWhole 时
// `loadRangeChunk` 只停新建 Part，miss 直读请求区间；已存在的 Part 仍可命中。
func (c *CachedFS) openRange(ctx context.Context, p string, offset, size int64) (io.ReadCloser, error) {
	end := offset + size
	if fileSize, ok := c.localRangeBound(p, offset, end); ok {
		ref, decision, cached := c.cacheableRef(p, fileSize)
		if !cached {
			return c.passThroughRange(ctx, p, offset, size)
		}
		return c.serveRange(ctx, p, ref, decision, fileSize, offset, end, size), nil
	}
	fileSize, err := c.remoteRangeSize(ctx, p)
	if err != nil {
		// 远端大小不可判定（Stat 瞬时失败等）但请求区间**已被本地窗口完整覆盖**：fail-open
		// 按本地读（缓存是加速层，元信息探测失败不得让本来可读的本地数据变成读失败）。
		// 此时没有可信的远端大小，窗口裁剪取本轮请求终点 `end`（只会少读、不会读到窗口外）。
		if ref, decision, cached := c.cacheableRef(p, end); cached && c.localPartsCover(p, offset, end) {
			return c.serveRange(ctx, p, ref, decision, end, offset, end, size), nil
		}
		// **inner 具备区间能力**时 fail-open 直读（2026-11-30 生产实测修正）：外部后端
		// （百度网盘）的直接 Stat 可能不可靠——对存在的密文 blob 返回「不存在」，若把该错误
		// 上抛，缓存就把**本来可读**的读变成失败（secretdata 段读被打断：
		// `cache: 范围读 "s/<blob>": file does not exist`；同一路径禁用缓存后读取正常）。
		// 有 RangeReader ⇒ 直读是廉价且可信的替代路径，真实「不存在」仍由 inner 表达。
		// 无区间能力则保留原错误（I1：不得把真错误伪装成"不存在"，也不为此做整文件放大）。
		if syncpkg.AssertRangeReader(c.inner) != nil {
			return c.passThroughRange(ctx, p, offset, size)
		}
		return nil, err
	}
	if end > fileSize {
		// 请求区间超出**远端 Stat 报的大小**：外部后端（百度网盘等）的大小可能滞后/近似
		// （新写入对象可见性延迟），此时若硬性报错，会把本来可读的读变成失败——违反
		// 「缓存故障一律 fail-open」契约（2026-11-30 生产实测：secretdata 段读被这条校验
		// 打断，`范围读取失败（无 parity 可恢复…）`，同一路径禁用缓存后读取正常）。
		// 改为直读请求区间：真实越界时由 inner 自己给出错误/短读（与无缓存路径一致）。
		return c.passThroughRange(ctx, p, offset, size)
	}
	ref, decision, cached := c.cacheableRef(p, fileSize)
	if !cached {
		return c.passThroughRange(ctx, p, offset, size)
	}
	return c.serveRange(ctx, p, ref, decision, fileSize, offset, end, size), nil
}

// serveRange 构造覆盖 [offset,end) 的惰性窗口读流。
//
// 惰性读的 panic 同样不得穿透业务：`load` 闭包内的缓存判定失败回落为「直接回源该段」，
// 因此 handler 在 Read 阶段最多看到 inner 的错误，而不是进程级 panic（P1-8）。
func (c *CachedFS) serveRange(ctx context.Context, p string, ref EntryRef, decision Decision,
	fileSize, offset, end, size int64) io.ReadCloser {
	stream := &rangeStream{
		fileSize: fileSize,
		pos:      offset,
		end:      end,
		load: func(start, wantEnd int64) (buf []byte, err error) {
			defer c.recoverCachePanic("loadRangeChunk", p, func() {
				c.recordMiss()
				buf, err = c.fetchSegment(ctx, p, start, wantEnd-start)
			})
			return c.loadRangeChunk(ctx, p, ref, decision, start, wantEnd, fileSize)
		},
	}
	return syncpkg.ExactRangeReader(stream, size)
}

// localRangeBound 返回**可证明文件上界**的本地大小；ok=false 表示本地证据不足，需要远端
// 大小（越界校验与窗口裁剪），即「宁可回源」。
//
// 两类证据（均为 O(1)，只读状态库内存索引，不做 Lstat，见 P1-4）：
//   - **整文件条目** Size 覆盖请求终点（该 Size 是填充缓存时观测到的完整文件大小）；
//   - 请求**末窗**的部分条目是「文件末端窗口」（size < 窗口跨度）且覆盖请求终点：
//     末端窗口的 size 由 `min(win.End, fileSize)` 裁剪而来 ⇒ `win.Off+size` 就是文件末端。
//
// **满窗部分条目不构成上界**：它只证明文件在该窗口之前存在（下界），无法证明文件当前
// 仍有这么大。I1 的反例：8 MiB 文件缓存的 W1 满窗条目在文件被外部截短到 2 MiB 后仍在，
// 若把 `end` 伪造成 fileSize 就会把 [4 MiB,8 MiB) 的陈旧字节当成功返回。因此满窗命中必须
// 回源取真实大小，越界按远端分支同口径拒绝。同理，末端窗口的 size 不足以覆盖请求终点时
// （文件可能在缓存后增长）也不作为上界。
// panic（池实现缺陷）⇒ 当作「本地证据不足」，回源取远端大小（P1-8 fail-open）。
func (c *CachedFS) localRangeBound(p string, offset, end int64) (size int64, ok bool) {
	defer c.recoverCachePanic("localRangeBound", p, func() { size, ok = 0, false })
	if c.pool == nil {
		return 0, false
	}
	ref := c.wholeRef(p)
	if err := ref.Validate(); err != nil {
		return 0, false
	}
	if whole, found := c.pool.Entry(ref); found && whole.Size >= end {
		return whole.Size, true
	}
	win := windowFor(end - 1)
	e, ok := c.pool.Entry(refWithPart(ref, win))
	if !ok {
		return 0, false
	}
	span := win.End - win.Off
	if e.Size >= span || e.Size < end-win.Off {
		return 0, false
	}
	return win.Off + e.Size, true
}

// localPartsCover 报告请求区间是否已被窗口部分条目**完整覆盖**（全部按内存记录判定）。
//
// 只作为「远端大小不可判定」（Stat 瞬时失败）时的 fail-open 退路：此时无法做远端口径的
// 越界校验，但缓存是加速层——本地数据已覆盖请求时不应让一次元信息探测失败变成读失败。
// 常规路径不调用它（P1-5：512 窗口请求不再请求前逐窗扫描）。
// panic ⇒ 视为「未覆盖」（fail-open：宁可不走本地加速）。
func (c *CachedFS) localPartsCover(p string, offset, end int64) (covered bool) {
	defer c.recoverCachePanic("localPartsCover", p, func() { covered = false })
	if c.pool == nil {
		return false
	}
	ref := c.wholeRef(p)
	if err := ref.Validate(); err != nil {
		return false
	}
	for cur := offset; cur < end; {
		win := windowFor(cur)
		wantEnd := min(end, win.End)
		e, ok := c.pool.Entry(refWithPart(ref, win))
		if !ok || e.Size < wantEnd-win.Off {
			return false
		}
		cur = win.End
	}
	return true
}

// remoteRangeSize 查询远端文件大小供区间越界校验。
//
// 只有**明确的「不存在」**（Stat 返回 nil 或 os.ErrNotExist）才表达为 ErrNotExist；
// 其它 Stat 错误原样透传（伪装成不存在会让调用方错误地走「文件缺失」分支）。
//
// 成功结果进**短 TTL 大小缓存**（P2-1）：同一文件的连续窗口读只打一次 Stat；错误不缓存，
// 写/删/改名/显式失效会清掉对应缓存（见 invalidate* / sizes.go）。
func (c *CachedFS) remoteRangeSize(ctx context.Context, p string) (int64, error) {
	if size, ok := c.sizeCache.get(p); ok {
		return size, nil
	}
	e, err := c.inner.Stat(ctx, p)
	if err != nil {
		if errors.Is(err, stdfs.ErrNotExist) {
			return 0, fmt.Errorf("cache: 范围读 %q: %w", p, err)
		}
		return 0, fmt.Errorf("cache: 读取 %q 的元信息: %w", p, err)
	}
	if e == nil {
		return 0, fmt.Errorf("cache: 范围读 %q: %w", p, stdfs.ErrNotExist)
	}
	if e.IsDir {
		return 0, fmt.Errorf("cache: 范围读目标 %q 是目录", p)
	}
	if e.Size < 0 {
		return 0, fmt.Errorf("cache: 范围读 %q 的元信息大小非法: %d", p, e.Size)
	}
	c.sizeCache.put(p, e.Size)
	return e.Size, nil
}

// passThroughRange 是不缓存路径的区间读：inner 实现 RangeReader 则直接用它（流式转发，
// 长度契约由 inner 承诺），否则整文件读并跳过前缀（按精确长度组装）。
func (c *CachedFS) passThroughRange(ctx context.Context, p string, offset, size int64) (io.ReadCloser, error) {
	if rr := syncpkg.AssertRangeReader(c.inner); rr != nil {
		return rr.OpenRangeRead(ctx, p, offset, size)
	}
	buf, err := c.fetchSegment(ctx, p, offset, size)
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(buf)), nil
}

// loadRangeChunk 返回 [start, wantEnd) 的字节：先整文件条目、再窗口部分条目，都没有
// 则按 Decision.Part 处置——PartWindow 回源该对齐窗口并落盘；PartWhole **不新建 Part**，
// 直读请求区间（既不整文件回填也不落盘）。单飞粒度是**窗口**（同一窗口的并发读者只回源
// 一次）；PartWhole 因不落盘仍按窗口去重（只减少回源次数，不改变「不写盘」语义）。
func (c *CachedFS) loadRangeChunk(ctx context.Context, p string, ref EntryRef, decision Decision,
	start, wantEnd, fileSize int64) ([]byte, error) {
	if buf, ok := c.readLocalAt(ref, 0, start, wantEnd); ok {
		return buf, nil
	}
	win := windowFor(start)
	winEnd := min(win.End, fileSize)
	if decision.Part == PartWhole {
		return c.loadWholeModeChunk(ctx, p, ref, win, start, wantEnd)
	}
	if winEnd <= win.Off {
		// 窗口下界溢出/非法（极端超大偏移）：不缓存，按需精确回源。
		c.recordMiss()
		return c.fetchSegment(ctx, p, start, wantEnd-start)
	}
	partRef := refWithPart(ref, win)
	unlock := c.flights.enter(ctx, c.flightKey(partRef))
	defer unlock()
	if buf, ok := c.readLocalAt(ref, 0, start, wantEnd); ok {
		return buf, nil
	}
	if buf, ok := c.readLocalAt(partRef, win.Off, start, wantEnd); ok {
		return buf, nil
	}
	c.recordMiss()
	data, err := c.fetchSegment(ctx, p, win.Off, winEnd-win.Off)
	if err != nil {
		return nil, err
	}
	if start < win.Off || wantEnd <= start || wantEnd > win.Off+int64(len(data)) {
		// 窗口不变量（win.Off <= start < wantEnd <= winEnd）被破坏：不缓存，按需精确回源，
		// 绝不越界切片（读路径不 panic 是 fail-open 的底线）。
		return c.fetchSegment(ctx, p, start, wantEnd-start)
	}
	c.storePart(partRef, data)
	buf := data[start-win.Off : wantEnd-win.Off]
	return buf, nil
}

// loadWholeModeChunk 是 `part=whole` 的窗口级加载：命中既有 Part 照常读（历史 PartWindow
// 写入或 secretdata stage_downloader 直写的内容有效），miss **直读请求区间**且不落盘。
//
// 与 PartWindow 同样按窗口单飞去重（同一窗口并发读者只回源一次），区别仅在「不新建条目」。
func (c *CachedFS) loadWholeModeChunk(ctx context.Context, p string, ref EntryRef, win Part,
	start, wantEnd int64) ([]byte, error) {
	partRef := refWithPart(ref, win)
	unlock := c.flights.enter(ctx, c.flightKey(partRef))
	defer unlock()
	if buf, ok := c.readLocalAt(ref, 0, start, wantEnd); ok {
		return buf, nil
	}
	if buf, ok := c.readLocalAt(partRef, win.Off, start, wantEnd); ok {
		return buf, nil
	}
	c.recordMiss()
	return c.fetchSegment(ctx, p, start, wantEnd-start)
}

// readLocalAt 从本地条目 ref 读取 [start, wantEnd)（base 是该条目在远端坐标中的起点：
// 整文件条目为 0，部分条目为窗口起点）。
//
// 覆盖判据用**物理文件大小**（打开后的 fstat）：记录大小不足以覆盖请求区间，或物理文件
// 被外部截短，都视为未命中，由调用方回源刷新该窗口（fail-open）。打开走
// `Pool.openPinnedEntry`（Pin + 打开 + fstat；Unix 为单次 openat，Windows/js 为
// Lstat+Open 两次解析，见 P1-4/P2-2）。
// 命中与命中延迟在此计数；未命中在真正回源处计一次（`loadRangeChunk`），避免一个窗口内
// 「整文件条目 → 部分条目」两次尝试把分母重复放大。
// panic ⇒ 视为未命中（fail-open，P1-8）。
func (c *CachedFS) readLocalAt(ref EntryRef, base, start, wantEnd int64) (buf []byte, ok bool) {
	defer c.recoverCachePanic("readLocalAt", ref.Path, func() { buf, ok = nil, false })
	c.maybePanic("readLocalAt")
	begin := time.Now()
	if c.pool == nil {
		return nil, false
	}
	f, size, ok := c.pool.openPinnedEntry(ref)
	if !ok {
		return nil, false
	}
	// Unpin 先于 Close 的次序不影响语义（pin 只阻止整组淘汰），两者都必须执行。
	defer c.pool.Unpin(ref)
	defer func() { _ = f.Close() }()
	if size < wantEnd-base {
		return nil, false
	}
	buf = make([]byte, wantEnd-start)
	if _, rerr := f.ReadAt(buf, start-base); rerr != nil {
		return nil, false
	}
	c.pool.TouchEntry(ref) // 读命中推进 accessAt（LRU 依据，秒级节流）
	c.recordHit(time.Since(begin))
	return buf, true
}

// fetchSegment 从 inner 取 [off, off+n)：优先窗口级 RangeReader，未实现则整文件读并跳过前缀。
func (c *CachedFS) fetchSegment(ctx context.Context, p string, off, n int64) ([]byte, error) {
	if n <= 0 {
		return nil, nil
	}
	if rr := syncpkg.AssertRangeReader(c.inner); rr != nil {
		return readExactly(func() (io.ReadCloser, error) {
			return rr.OpenRangeRead(ctx, p, off, n)
		}, n, p)
	}
	rc, err := c.inner.OpenRead(ctx, p)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	if off > 0 {
		if _, cerr := io.CopyN(io.Discard, rc, off); cerr != nil {
			return nil, fmt.Errorf("cache: 跳过前缀 %d 字节（%q）: %w", off, p, cerr)
		}
	}
	buf := make([]byte, n)
	if _, rerr := io.ReadFull(rc, buf); rerr != nil {
		return nil, fmt.Errorf("cache: 读取区间 [%d,+%d)（%q）: %w", off, n, p, rerr)
	}
	return buf, nil
}

// readExactly 从 open 打开的流读取恰好 n 字节（不足即错误，防静默短读）。
func readExactly(open func() (io.ReadCloser, error), n int64, p string) ([]byte, error) {
	rc, err := open()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	buf := make([]byte, n)
	if _, rerr := io.ReadFull(rc, buf); rerr != nil {
		return nil, fmt.Errorf("cache: 区间读 %q 未读满 %d 字节: %w", p, n, rerr)
	}
	return buf, nil
}

// storePart 把对齐窗口数据落为部分条目（fail-open：任何失败只放弃缓存）。
func (c *CachedFS) storePart(partRef EntryRef, data []byte) {
	h, err := c.pool.BeginWrite(partRef, int64(len(data)))
	if err != nil {
		return
	}
	if _, werr := h.Write(data); werr != nil {
		if isStorageUnavailableErr(werr) {
			_ = c.pool.MarkStorageUnavailable(h.storage)
		}
		h.Abort()
		return
	}
	// Commit 失败时数据可能已转正（由启动重建兜底），Abort 幂等。
	_ = h.Commit(int64(len(data)), StateClean)
}

// 写路径（WriteFile / WriteIfAbsent / WriteFromStagedPath）是**同步写穿**，见
// cachedfs_write.go：源流经容错 tee 同时喂给远端与本地，远端成功转 clean、远端失败但
// 本地完整转 local_only（待补传）。

// Rename 透传改名，采用**前置 + 后置双失效**作用于目标前缀，源前缀在成功后失效。
//
// 为什么目标要失效两次（TOCTOU 闭合）：前置失效（设计 §8.5「to 旧条目先失效」）只覆盖
// 「改名开始前已存在的 to 旧缓存」；而前置失效与底层改名完成之间，并发读者可能按**旧 to**
// 回源并把内容重新回填为 clean 条目 ⇒ 改名成功后仍会命中陈旧 to。因此成功分支必须再失效
// 一次 to，把这段窗口内被回填的条目一并清掉。失败时不再失效 to 之外的东西：此时 to 内容
// 未变（改名未发生），多清一次只多一次回源，代价可忽略。
//
// **local_only 语义（Critical-1）**：前后两次前缀失效都只清 clean/unverified
// （`invalidateClean`）——底层操作**失败**时不能销毁目标路径上待补传的唯一本地副本。
// 只有底层**成功**后才追加一次**对象精确**的 `invalidateObject(to)`：此时远端 to 的内容
// 已被本次改名替换，旧的 local_only 描述的正是被替换掉的旧内容，必须清掉（否则本节点读到
// 陈旧数据）；而 `a` 与 `a/b` 是不同对象，对象精确语义不会误伤同前缀的其它路径。
//
// 不可反过来「先失效 from」——那会在改名失败时白白丢掉仍然有效的缓存，且 local_only
// 数据会失去可见性。
func (c *CachedFS) Rename(ctx context.Context, from, to string) error {
	c.invalidateClean(to)
	if err := c.inner.Rename(ctx, from, to); err != nil {
		return err
	}
	c.invalidateClean(to)   // 后置：清掉改名完成前被并发回填的 to 缓存（见上方 TOCTOU 说明）
	c.invalidateObject(to)  // 对象精确：远端 to 已被本次改名替换，旧 local_only 必须让位
	c.invalidateClean(from) // 保留源路径上仍待补传的 local_only
	return nil
}

// Delete 透传删除；远端确认删除（或远端本就不存在）后失效本地 **clean/unverified** 条目。
//
// 顺序不可颠倒（数据安全）：远端删除**失败**时必须保留本地副本（尤其 `local_only`
// 尚未上传的数据），否则会出现「远端没有、本地也删了」的丢失。
//
// 幂等（任务 12b）：inner 返回 `fs.ErrNotExist` 视为**成功**——远端对象已被带外删除时，
// 本地 `clean` 条目正是需要清理的残留，不看这条分支会在缓存里永久占位直到核对/重建。
//
// **`local_only` 不被删除路径清除**（任务 13-I2 闭口）：它是尚未上传的**唯一本地副本**，
// 而调用方（如 `pkg/transfer.writeUnique` 的写失败自清）会把 `Delete` 当作失败清理手段——
// 若这里连带删除 local_only，唯一副本就被抹掉（数据丢失）。local_only 只能由补传成功
// （转 clean）或用户显式 force purge（`Invalidate` / 整卷删除，走 `InvalidatePrefix`）处置。
func (c *CachedFS) Delete(ctx context.Context, p string) error {
	err := c.inner.Delete(ctx, p)
	if err == nil {
		c.invalidateClean(p)
		return nil
	}
	if !errors.Is(err, stdfs.ErrNotExist) {
		return err
	}
	// 远端本就不存在 ⇒ 删除目标状态已满足，清掉本地 clean 残留后按成功返回。
	c.invalidateClean(p)
	return nil
}

// invalidateAfterPassthrough 是本层**放弃缓存写穿、把内容完全交给 inner 直传**成功后的
// 统一收尾：按**对象精确**语义失效该远端对象在缓存里的全部条目（整文件 + 全部窗口部分
// 条目，**含 `local_only`**）。
//
// 为什么必须连 `local_only` 一起清（而不是"保留唯一副本"）：本次写入**已在远端成功**，
// 该对象此刻的内容由本次字节决定；同路径遗留的 `local_only` 描述的是**旧内容**：① 读侧仍
// 会命中它（`OpenRead` 不看状态、直接读本地），返回已被覆盖的旧字节；② 补传流程会在远端正
// 常时把它当作"待补传副本"，把远端最新成功写入静默回滚；③ `Stat` 会继续为该路径合成旧
// 大小 —— 而外层 `trusted` 的写后交叉校验（`metaContentMatches`）正是用 `Stat` 复核，
// 于是刚写好的正确 sidecar 被判"主文件与 meta 不一致"而删除，该对象从此无校验（实测复现，
// 回归见 `pkg/volume/trusted/cache_meta_verify_test.go`）。
//
// 为什么不再按前缀清（旧实现顺带调了 `invalidateClean(p)`）：`p` 与 `p/xxx` 在对象存储里
// 是**不同对象**，写 `p` 不改变 `p/xxx` 的内容 ⇒ 那些条目仍然有效，动它们只会白白损失命中率。
//
// 对象精确（而非前缀）语义保证不误伤 `a/b` 这类同前缀的其它对象。
// 失效本身是 best-effort：缓存问题从不升级为业务错误（本次远端写入已成功）。
//
// **成本控制**：`InvalidateObject` 是状态库的 O(条目数) 遍历。直传路径在池打满
// （`Reserve` 持续失败）时会**每次上传都走到这里**，40 万条目的池上不可接受 ⇒ 先用
// **文件级索引**（`Store.KeyCountForFile`，O(1)）判该对象是否有任何条目（完整条目 + 全部
// 窗口部分条目），没有就直接返回。策略拒绝 / 首写等直传主流场景本就无条目。
func (c *CachedFS) invalidateAfterPassthrough(p string) {
	c.sizeCache.invalidatePrefix(p)
	if c.pool == nil {
		return
	}
	trimmed := strings.Trim(p, "/")
	if c.pool.keyCountForPath(c.opts.Volume, trimmed) == 0 {
		return // 该对象在缓存里没有任何条目：无需失效
	}
	if _, err := c.pool.InvalidateObject(c.opts.Volume, trimmed); err != nil {
		slog.Warn("缓存对象失效失败（不阻断业务）", "volume", c.opts.Volume, "path", p, "error", err)
	}
}

// invalidateClean 只失效 p 前缀的 clean/unverified 条目，**保留 local_only**（best-effort）。
//
// 用于删除类路径（`Delete`）：删除请求只作用于可丢弃的缓存副本，待补传的唯一副本
// 由补传流程或显式 force purge 处置。也是写面**前置失效**的统一形态（覆盖写、改名/复制/
// 移动的目标、RegisterMeta 前）：底层操作可能失败，失败时不得销毁目标路径上的唯一副本。
func (c *CachedFS) invalidateClean(p string) {
	c.sizeCache.invalidatePrefix(p)
	if c.pool == nil {
		return
	}
	if _, err := c.pool.InvalidateCleanPrefix(c.opts.Volume, strings.Trim(p, "/")); err != nil {
		slog.Warn("缓存 clean 前缀失效失败（不阻断业务）", "volume", c.opts.Volume, "path", p, "error", err)
	}
}

// Invalidate 显式失效 p 前缀的缓存并返回错误（**强一致入口 / force purge**）。
//
// 供装配层在「内容已被本层不可见的方式替换」时使用（如 presign 直传完成后 settle），
// 与内部 best-effort 失效共用同一实现；缓存未启用（pool==nil）时为空操作。
// **含 local_only**：这是用户显式清理入口，其在设计 §7 中优先于 local_only 保护。
func (c *CachedFS) Invalidate(p string) error {
	c.sizeCache.invalidatePrefix(p)
	if c.pool == nil {
		return nil
	}
	return c.pool.InvalidatePrefix(c.opts.Volume, strings.Trim(p, "/"))
}

// InvalidateObject 精确失效 p 这个**远端对象**的全部缓存条目（整文件 + 全部窗口部分条目，
// **含 local_only**），不影响同前缀下的其它路径（对象存储里 `a` 与 `a/b` 可同时是不同对象）。
//
// 用于「该对象在远端的内容已不由本层写入决定」的场景：`WriteIfAbsent` 返回「已存在」
// （本次字节被远端拒绝）时，同 ref 的 local_only 描述的是被拒绝的字节，必须清掉，否则
// 幂等读回会命中它而把真实冲突当成已交付。
func (c *CachedFS) InvalidateObject(p string) error {
	c.sizeCache.invalidatePath(p)
	if c.pool == nil {
		return nil
	}
	_, err := c.pool.InvalidateObject(c.opts.Volume, strings.Trim(p, "/"))
	return err
}

// invalidateObject 是 InvalidateObject 的 best-effort 版本（失败仅告警）。
func (c *CachedFS) invalidateObject(p string) {
	if err := c.InvalidateObject(p); err != nil {
		slog.Warn("缓存对象失效失败（不阻断业务）", "volume", c.opts.Volume, "path", p, "error", err)
	}
}

// ---- 条目身份与策略 ----

// wholeRef 返回 p 的完整条目身份（Owner = 路径首段：外部卷键空间 `<owner>/<bucket>/...`）。
func (c *CachedFS) wholeRef(p string) EntryRef {
	return EntryRef{Owner: ownerOf(p), Volume: c.opts.Volume, Path: p}
}

// refWithPart 返回 p 的窗口部分条目身份。
func refWithPart(ref EntryRef, win Part) EntryRef {
	return EntryRef{Owner: ref.Owner, Volume: ref.Volume, Path: ref.Path, Part: &win}
}

// cacheableRef 构造并校验 p 的完整条目身份，并给出该条目的策略决策；不可安全落盘或策略
// 拒绝 ⇒ ok=false。Decision 供区间读区分 PartWindow / PartWhole（whole 只停新建 Part）。
func (c *CachedFS) cacheableRef(p string, size int64) (EntryRef, Decision, bool) {
	if c.pool == nil || c.inner == nil {
		return EntryRef{}, Decision{}, false
	}
	ref := c.wholeRef(p)
	if err := ref.Validate(); err != nil {
		return EntryRef{}, Decision{}, false
	}
	decision := c.decisionFor(ref, size)
	if decision.Action != ActionCache {
		return EntryRef{}, Decision{}, false
	}
	return ref, decision, true
}

// cacheable 判定策略是否允许缓存该条目（非法路径由 Validate 在上游提前排除）。
func (c *CachedFS) cacheable(ref EntryRef, size int64) bool {
	return c.decisionFor(ref, size).Action == ActionCache
}

// decisionFor 按条目身份调用缓存策略（构造期已把 nil 归一为内置默认策略，见 fallbackPolicy）。
//
// 以 EntryRef 为参数而非裸路径：粒度的运行期归属需要卷维度（`FSOptions.Volume` 已固化在
// ref 中），且与核对侧 `TTLFunc(ref, size)` 同口径。
func (c *CachedFS) decisionFor(ref EntryRef, size int64) Decision {
	return c.decide(ref.Path, size)
}

// decide 调用缓存策略（构造期已把 nil 归一为内置默认策略，见 fallbackPolicy）。
func (c *CachedFS) decide(rel string, size int64) Decision {
	return c.opts.Policy.Decide(rel, size, c.opts.Entry)
}

// flightKey 是单飞键：卷 + 本地物理名（含窗口位点）即可唯一定位一条缓存条目。
func (c *CachedFS) flightKey(ref EntryRef) string {
	return ref.Volume + "\x00" + ref.LocalName()
}

// ownerOf 已定义于 rebuild.go（同一包内复用，不重复实现）。
// windowFor 返回 offset 所在的对齐窗口（[n*4MiB, (n+1)*4MiB)，End 为开区间）。
func windowFor(offset int64) Part {
	index := offset / windowSize
	return Part{Window: int(index), Off: index * windowSize, End: (index + 1) * windowSize}
}

// ---- 读句柄 ----

// pinnedReadCloser 是带读保护 pin 的本地文件句柄：Close 时释放 pin（幂等）。
type pinnedReadCloser struct {
	rc      io.ReadCloser
	release func()
	once    sync.Once
}

func (p *pinnedReadCloser) Read(b []byte) (int, error) { return p.rc.Read(b) }

func (p *pinnedReadCloser) Close() error {
	err := p.rc.Close()
	p.once.Do(p.release)
	return err
}

// teeReadCloser 把 inner 读取的字节同时写入缓存中间文件（**容错 tee**）。
//
// 语义：
//   - 读到 **EOF** 才 Commit（提交条目并释放单飞名额）；调用方提前 Close 或源中途出错 ⇒ Abort；
//   - **长度完整性**：EOF 时实际写入字节必须等于构造期已知的远端大小（`expected`），
//     源提前 EOF/并发截断/后端不校验长度 ⇒ Abort（绝不把截断内容持久化为 clean）；
//   - 本地写失败（ENOSPC/EIO/超上限）只放弃本地副本，**不中断**业务读（仍返回源字节）；
//   - Commit 失败同样是 fail-open（数据已完整交给业务；缓存缺失只影响下次是否命中）。
type teeReadCloser struct {
	src      io.ReadCloser
	handle   *WriteHandle
	expected int64
	unlock   func()

	mu          sync.Mutex
	written     int64
	localFailed bool
	done        bool
}

func (t *teeReadCloser) Read(p []byte) (int, error) {
	n, err := t.src.Read(p)
	var werr error
	t.mu.Lock()
	if n > 0 && !t.localFailed {
		if _, werr = t.handle.Write(p[:n]); werr != nil {
			t.localFailed = true // 容错 tee：只放弃本地副本
		} else {
			t.written += int64(n)
		}
	}
	t.mu.Unlock()
	if werr != nil && t.handle.pool != nil {
		// 读回填的本地写失败必须计入 teeFail（与写穿 tee 同口径）：否则「读路径磁盘
		// 故障」在指标上完全不可见（Minor 修复：此前只有写路径计数）。
		t.handle.pool.stats.teeFail.Add(1)
		if isStorageUnavailableErr(werr) {
			_ = t.handle.pool.MarkStorageUnavailable(t.handle.storage)
		}
	}
	if err != nil {
		t.finish(errors.Is(err, io.EOF))
	}
	return n, err
}

func (t *teeReadCloser) Close() error {
	err := t.src.Close()
	t.finish(false)
	return err
}

// finish 结束本次缓存写入（只执行一次；Commit 与 Abort 由 commit 参数决定）。
//
// 干净的 EOF 也只在实际字节数等于构造期已知的远端大小时才提交：源提前 EOF（后端未校验
// 长度/通道提前关闭/并发截断）必须 Abort，绝不能把截断内容持久化为 clean。
func (t *teeReadCloser) finish(commit bool) {
	t.mu.Lock()
	if t.done {
		t.mu.Unlock()
		return
	}
	t.done = true
	written, failed := t.written, t.localFailed
	t.mu.Unlock()
	if commit && !failed && written == t.expected {
		_ = t.handle.Commit(written, StateClean)
	} else {
		t.handle.Abort()
	}
	if t.unlock != nil {
		t.unlock()
	}
}

// rangeStream 是区间读的惰性逐窗口读流：每次 Read 最多产出一个窗口内的连续字节。
//
// ctx 经 load 闭包捕获（结构体不持 context.Context 字段——containedctx）。
type rangeStream struct {
	fileSize int64
	pos      int64
	end      int64
	load     func(start, wantEnd int64) ([]byte, error)

	buf      []byte
	bufStart int64
	err      error
}

func (r *rangeStream) Read(p []byte) (int, error) {
	if r.err != nil {
		return 0, r.err
	}
	if len(p) == 0 {
		return 0, nil
	}
	if r.pos >= r.end {
		return 0, io.EOF
	}
	cur := r.pos
	if !r.buffered(cur) {
		wantEnd := min(r.end, min(windowFor(cur).End, r.fileSize))
		buf, err := r.load(cur, wantEnd)
		if err != nil {
			r.err = err
			return 0, err
		}
		if len(buf) == 0 {
			r.err = fmt.Errorf("cache: 区间读在 %d 处无数据（请求终点 %d）: %w", cur, r.end, io.ErrUnexpectedEOF)
			return 0, r.err
		}
		r.buf, r.bufStart = buf, cur
	}
	n := copy(p, r.buf[cur-r.bufStart:])
	r.pos += int64(n)
	return n, nil
}

// buffered 报告 cur 是否落在当前缓冲区覆盖的区间内。
func (r *rangeStream) buffered(cur int64) bool {
	return len(r.buf) > 0 && cur >= r.bufStart && cur < r.bufStart+int64(len(r.buf))
}

// Close 释放读流（缓冲在内存中，无持久句柄）。
func (r *rangeStream) Close() error { return nil }

// ---- 单飞去重（pkg/waitq） ----

// flights 是读 miss 的单飞表：同一缓存条目同时只允许一个读者回源，其余读者经
// `pkg/waitq` 排队（FIFO / ctx 取消 / 定向唤醒），醒来后重新查本地——命中即用，
// 未命中（前一读者中止）则自己成为新的回源者。
//
// 不引入第二套等待原语（不自造 sync.Cond）：等待语义复用通用能力包。
//
// mu 同时承担两个职责：保护 res 引用表，并作为 waitq.AcquireUnder 的**协作锁**——
// 释放侧「改状态（Release）+ 唤醒（Notify）」与等待侧「查状态 + 入队」在同一把锁下，
// 结构性消除丢唤醒窗口（否则 DefaultWait=0 的等待者可能永远睡下去）。
type flights struct {
	q    *waitq.Queue
	mu   sync.Mutex
	res  map[string]*flightResource
	wait time.Duration // 等待上限（见 defaultFlightWait）；测试可注入更短值
}

// flightResource 是一条条目的单飞名额（容量 1）。
type flightResource struct {
	name string
	held atomic.Bool
	// refs 是引用计数（受 flights.mu 保护）：归零时从表中移除，避免 map 无限增长。
	refs int
}

func newFlights() *flights {
	return &flights{q: waitq.New(waitq.Options{}), res: make(map[string]*flightResource), wait: defaultFlightWait}
}

// Name 实现 waitq.Resource（键唯一）。
func (r *flightResource) Name() string { return r.name }

// Capacity 实现 waitq.Resource（单飞 = 容量 1）。
func (r *flightResource) Capacity() int64 { return 1 }

// Used 实现 waitq.Resource。
func (r *flightResource) Used() int64 {
	if r.held.Load() {
		return 1
	}
	return 0
}

// TryAcquire 实现 waitq.Resource（非阻塞占用）。
func (r *flightResource) TryAcquire(int64) error {
	if !r.held.CompareAndSwap(false, true) {
		return waitq.ErrInsufficient
	}
	return nil
}

// Release 实现 waitq.Resource（唤醒由调用方经 Queue.Notify 完成）。
func (r *flightResource) Release(int64) { r.held.Store(false) }

// enter 获取 key 的单飞名额，返回释放函数。
//
// 等待有上限（`f.wait`，ctx 更早则按 ctx）：leader 句柄泄漏（既不读完也不 Close）时，
// 后续读者超时后**放弃去重、自行回源**——正确性不受影响，代价是一次重复远端读。
// 获取失败（超时/ctx 取消/队列关闭）同样不阻塞业务：返回空的释放函数。
// 获取与释放共用 f.mu 与 waitq 协作（见类型注释），结构性消除丢唤醒窗口。
func (f *flights) enter(ctx context.Context, key string) func() {
	r := f.resource(key)
	req := waitq.Request{Group: []waitq.Resource{r}, N: 1, Label: "cache-read", Timeout: f.wait}
	lease, err := f.q.AcquireUnder(ctx, req, &f.mu)
	if err != nil {
		f.drop(key, r)
		return func() {}
	}
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		lease.Release()
		f.q.Notify(r)
		f.dropLocked(key, r)
	}
}

// resource 取（或创建）key 的名额并增加引用。
func (f *flights) resource(key string) *flightResource {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := f.res[key]
	if r == nil {
		r = &flightResource{name: key}
		f.res[key] = r
	}
	r.refs++
	return r
}

// drop 减少引用；归零时移除表项（仅当表项仍是同一指针）。
func (f *flights) drop(key string, r *flightResource) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dropLocked(key, r)
}

// dropLocked 是 drop 的持锁版本（调用方须持有 f.mu）。
func (f *flights) dropLocked(key string, r *flightResource) {
	r.refs--
	if r.refs <= 0 && f.res[key] == r {
		delete(f.res, key)
	}
}

// ---- 能力全量转发（R21/R24）----
//
// 透明装饰器必须实现全部可选能力接口：漏转发时编译仍通过，但上层 `fs.(能力)` 断言恒
// false ⇒ **静默降级**。底层未实现 ⇒ 返回 `sync.ErrUnsupported`，由调用方按「未实现」
// 处置（而不是让断言失败）。

// WriteIfAbsent 与 WriteFromStagedPath 是**写穿**实现（非纯转发），见 cachedfs_write.go。
//
// ReserveSpace 转发卷容量预检；底层未实现 ⇒ ErrUnsupported（调用方跳过卷配额检查）。
func (c *CachedFS) ReserveSpace(ctx context.Context, relPath string, size int64) error {
	rs, ok := c.inner.(syncpkg.ReserveSpace)
	if !ok {
		return fmt.Errorf("CachedFS: 底层未实现 ReserveSpace: %w", syncpkg.ErrUnsupported)
	}
	return rs.ReserveSpace(ctx, relPath, size)
}

// IsLocalVolume 转发本地性自述（未实现 = 外部卷，全仓「未实现默认外部」）。
func (c *CachedFS) IsLocalVolume() bool {
	lv, ok := c.inner.(syncpkg.LocalVolume)
	return ok && lv.IsLocalVolume()
}

// Move 转发同卷移动；目标前缀前置 + 后置双失效（TOCTOU 与 Rename 同因），成功后再做一次
// **对象精确**失效清掉被替换的旧 local_only，源前缀成功后只清 clean（保留待补传副本）；
// 底层未实现 ⇒ ErrUnsupported。
func (c *CachedFS) Move(ctx context.Context, from, to string) error {
	m, ok := c.inner.(syncpkg.Mover)
	if !ok {
		return fmt.Errorf("CachedFS: 底层未实现 Move: %w", syncpkg.ErrUnsupported)
	}
	c.invalidateClean(to)
	if err := m.Move(ctx, from, to); err != nil {
		return err
	}
	c.invalidateClean(to)   // 后置：清掉移动完成前被并发回填的 to 缓存
	c.invalidateObject(to)  // 对象精确：旧 local_only 描述的是被替换掉的远端内容
	c.invalidateClean(from) // 保留源路径的 local_only
	return nil
}

// Copy 转发同卷复制；目标前缀为写入目标，故与 Rename/Move 同口径做**前置 + 后置双失效**
// （成功路径不再残留「复制完成前被并发回填的 to 旧内容」），成功后追加对象精确失效清掉
// 被替换的旧 local_only；底层未实现 ⇒ ErrUnsupported。
func (c *CachedFS) Copy(ctx context.Context, from, to string) error {
	cp, ok := c.inner.(syncpkg.Copier)
	if !ok {
		return fmt.Errorf("CachedFS: 底层未实现 Copy: %w", syncpkg.ErrUnsupported)
	}
	c.invalidateClean(to)
	if err := cp.Copy(ctx, from, to); err != nil {
		return err
	}
	c.invalidateClean(to)
	c.invalidateObject(to)
	return nil
}

// Link 转发硬链接；目标前缀同 Copy 做**前置 + 后置双失效**，成功后追加对象精确失效；
// 底层未实现 ⇒ ErrUnsupported。
func (c *CachedFS) Link(ctx context.Context, from, to string) error {
	l, ok := c.inner.(syncpkg.Linker)
	if !ok {
		return fmt.Errorf("CachedFS: 底层未实现 Link: %w", syncpkg.ErrUnsupported)
	}
	c.invalidateClean(to)
	if err := l.Link(ctx, from, to); err != nil {
		return err
	}
	c.invalidateClean(to)
	c.invalidateObject(to)
	return nil
}

// WriteFromStagedPath 是 staging 路径复用的**写穿**实现（复制进缓存 + inner），见 cachedfs_write.go。

// ListDirNames 转发轻量列举（底层未实现时回落 ListDir）。
func (c *CachedFS) ListDirNames(ctx context.Context, relPath string) ([]syncpkg.Entry, error) {
	if nl, ok := syncpkg.AssertNameLister(c.inner); ok {
		return nl.ListDirNames(ctx, relPath)
	}
	return c.inner.ListDir(ctx, relPath)
}

// DirectURL 转发直链；`local_only` 时拒绝直链（远端还没有该对象，签发的直链会 404）
// 并回落本地服务（ok=false）。
func (c *CachedFS) DirectURL(ctx context.Context, relPath string) (string, bool, error) {
	d, ok := c.inner.(syncpkg.DirectURLProvider)
	if !ok {
		return "", false, fmt.Errorf("CachedFS: 底层未实现 DirectURL: %w", syncpkg.ErrUnsupported)
	}
	if _, local := c.localOnlyEntry(relPath); local {
		return "", false, nil
	}
	return d.DirectURL(ctx, relPath)
}

// UpdateMetaExtra 转发 sidecar Extra 更新（不改变内容，无需失效缓存）。
func (c *CachedFS) UpdateMetaExtra(ctx context.Context, rel string, extra map[string]any) error {
	u, ok := c.inner.(syncpkg.MetaExtraUpdater)
	if !ok {
		return fmt.Errorf("CachedFS: 底层未实现 UpdateMetaExtra: %w", syncpkg.ErrUnsupported)
	}
	return u.UpdateMetaExtra(ctx, rel, extra)
}

// RegisterMeta 转发 presign 直传的 meta 登记；成功后失效该路径缓存（直传内容已替换
// 旧副本，缓存必须让位）。
//
// **local_only 语义（Critical-1）**：登记失败时不动任何条目；成功后先清该路径前缀的
// clean/unverified（前置失效不区分成败的旧行为已废弃），再用**对象精确**失效清掉旧
// local_only——直传已把远端该对象替换成新内容，旧 local_only 正是被替换掉的那份。
// 对象精确语义不会误伤 `a/b` 这类同前缀的其它对象。
func (c *CachedFS) RegisterMeta(ctx context.Context, rel string, size int64, sha256 string, mtime int64, extra map[string]any) error {
	r, ok := c.inner.(syncpkg.MetaRegistrar)
	if !ok {
		return fmt.Errorf("CachedFS: 底层未实现 RegisterMeta: %w", syncpkg.ErrUnsupported)
	}
	if err := r.RegisterMeta(ctx, rel, size, sha256, mtime, extra); err != nil {
		return err
	}
	c.invalidateClean(rel)
	c.invalidateObject(rel)
	return nil
}

// VerifyMany 转发批量校验；底层未实现 ⇒ nil（调用方按「无法判定」跳过，不得伪装成全 mismatch）。
func (c *CachedFS) VerifyMany(ctx context.Context, items []syncpkg.VerifyItem) []syncpkg.VerifyResult {
	bv, ok := c.inner.(syncpkg.BatchVerifier)
	if !ok {
		return nil
	}
	return bv.VerifyMany(ctx, items)
}

// RapidRefresh 转发秒传刷新；底层未实现 ⇒ ErrUnsupported（调用方回落重传）。
func (c *CachedFS) RapidRefresh(ctx context.Context, item syncpkg.VerifyItem) (bool, error) {
	rr, ok := c.inner.(syncpkg.RapidRefresher)
	if !ok {
		return false, fmt.Errorf("CachedFS: 底层未实现 RapidRefresh: %w", syncpkg.ErrUnsupported)
	}
	return rr.RapidRefresh(ctx, item)
}

// FileMeta 转发 sidecar 读取；底层未实现 ⇒ ErrUnsupported。
func (c *CachedFS) FileMeta(ctx context.Context, rel string) (*meta.FileMeta, error) {
	pv, ok := c.inner.(meta.Provider)
	if !ok {
		return nil, fmt.Errorf("CachedFS: 底层未实现 FileMeta: %w", syncpkg.ErrUnsupported)
	}
	return pv.FileMeta(ctx, rel)
}

// ChecksumAndSize 转发轻量校验路径；底层未实现 ⇒ ErrUnsupported。
func (c *CachedFS) ChecksumAndSize(ctx context.Context, rel string) (string, int64, error) {
	cp, ok := c.inner.(meta.ChecksumProvider)
	if !ok {
		return "", 0, fmt.Errorf("CachedFS: 底层未实现 ChecksumAndSize: %w", syncpkg.ErrUnsupported)
	}
	return cp.ChecksumAndSize(ctx, rel)
}

// LookupByChecksum 转发「按内容反查」（只读）；底层未实现 ⇒ nil。
func (c *CachedFS) LookupByChecksum(checksum string) []string {
	cl, ok := c.inner.(syncpkg.ContentLocator)
	if !ok {
		return nil
	}
	return cl.LookupByChecksum(checksum)
}

// Trace 转发存储审查（只读）；底层未实现 ⇒ ErrUnsupported。
func (c *CachedFS) Trace(ctx context.Context, rel string, mode syncpkg.InspectMode) (*syncpkg.PathTrace, error) {
	if f, ok := any(c.inner).(syncpkg.StorageInspector); ok {
		return f.Trace(ctx, rel, mode)
	}
	return nil, fmt.Errorf("CachedFS: 底层未实现存储审查: %w", syncpkg.ErrUnsupported)
}

// Explain 转发真实路径解释（只读）；底层未实现 ⇒ ErrUnsupported。
func (c *CachedFS) Explain(ctx context.Context, realRel string, mode syncpkg.InspectMode) (*syncpkg.RealExplanation, error) {
	if f, ok := any(c.inner).(syncpkg.StorageInspector); ok {
		return f.Explain(ctx, realRel, mode)
	}
	return nil, fmt.Errorf("CachedFS: 底层未实现存储审查: %w", syncpkg.ErrUnsupported)
}

// TraceTree 转发递归树审查（只读）；底层未实现 ⇒ ErrUnsupported。
func (c *CachedFS) TraceTree(ctx context.Context, rel string, depth int, mode syncpkg.InspectMode) (*syncpkg.PathTrace, error) {
	if f, ok := any(c.inner).(syncpkg.TreeInspector); ok {
		return f.TraceTree(ctx, rel, depth, mode)
	}
	return nil, fmt.Errorf("CachedFS: 底层未实现树审查: %w", syncpkg.ErrUnsupported)
}

// CleanupStaleDirMeta 转发目录 meta 清理；底层未实现 ⇒ ErrUnsupported。
func (c *CachedFS) CleanupStaleDirMeta(ctx context.Context, container string) (int, error) {
	if d, ok := any(c.inner).(syncpkg.DirMetaCleaner); ok {
		return d.CleanupStaleDirMeta(ctx, container)
	}
	return 0, fmt.Errorf("CachedFS: 底层未实现目录 meta 清理: %w", syncpkg.ErrUnsupported)
}

// OrphanChunks 转发孤儿审计（只读）；底层未实现 ⇒ ErrUnsupported。
func (c *CachedFS) OrphanChunks(ctx context.Context) (syncpkg.OrphanReport, error) {
	if a, ok := c.inner.(syncpkg.OrphanAuditor); ok {
		return a.OrphanChunks(ctx)
	}
	return syncpkg.OrphanReport{}, fmt.Errorf("CachedFS: 底层未实现孤儿审计: %w", syncpkg.ErrUnsupported)
}

// AuditMeta 转发元数据审计（只读）；底层未实现 ⇒ ErrUnsupported。
func (c *CachedFS) AuditMeta(ctx context.Context) (syncpkg.MetaAuditReport, error) {
	if a, ok := c.inner.(syncpkg.MetaAuditor); ok {
		return a.AuditMeta(ctx)
	}
	return syncpkg.MetaAuditReport{}, fmt.Errorf("CachedFS: 底层未实现元数据审计: %w", syncpkg.ErrUnsupported)
}

// WithStagingQuota 转发 staging 配额句柄（最内层自管卷需要它）。
func (c *CachedFS) WithStagingQuota(q syncpkg.StagingQuotaTracker) {
	if sc, ok := c.inner.(syncpkg.StagingQuotaCapable); ok {
		sc.WithStagingQuota(q)
	}
}

// ExemptStagingQuota 转发 staging 豁免自述（未实现 = 不豁免，默认强制 gate）。
func (c *CachedFS) ExemptStagingQuota() bool {
	ex, ok := c.inner.(syncpkg.StagingQuotaExempt)
	return ok && ex.ExemptStagingQuota()
}

// ---- 编译期能力断言（R21/R24）----

var (
	_ syncpkg.FS                    = (*CachedFS)(nil)
	_ syncpkg.DecoratorCapabilities = (*CachedFS)(nil)
	_ syncpkg.WriteIfAbsent         = (*CachedFS)(nil)
	_ syncpkg.ReserveSpace          = (*CachedFS)(nil)
	_ syncpkg.LocalVolume           = (*CachedFS)(nil)
	_ syncpkg.RangeReader           = (*CachedFS)(nil)
	_ syncpkg.MetaExtraUpdater      = (*CachedFS)(nil)
	_ syncpkg.MetaRegistrar         = (*CachedFS)(nil)
	_ syncpkg.NameLister            = (*CachedFS)(nil)
	_ syncpkg.DirectURLProvider     = (*CachedFS)(nil)
	_ syncpkg.BatchVerifier         = (*CachedFS)(nil)
	_ syncpkg.RapidRefresher        = (*CachedFS)(nil)
	_ syncpkg.DirMetaCleaner        = (*CachedFS)(nil)
	_ syncpkg.StorageInspector      = (*CachedFS)(nil)
	_ syncpkg.TreeInspector         = (*CachedFS)(nil)
	_ syncpkg.StagedPathReuse       = (*CachedFS)(nil)
	_ syncpkg.Mover                 = (*CachedFS)(nil)
	_ syncpkg.Copier                = (*CachedFS)(nil)
	_ syncpkg.Linker                = (*CachedFS)(nil)
	_ syncpkg.StagingQuotaCapable   = (*CachedFS)(nil)
	_ syncpkg.StagingQuotaExempt    = (*CachedFS)(nil)
	_ syncpkg.ContentLocator        = (*CachedFS)(nil)
	_ syncpkg.OrphanAuditor         = (*CachedFS)(nil)
	_ syncpkg.MetaAuditor           = (*CachedFS)(nil)
	_ meta.Provider                 = (*CachedFS)(nil)
	_ syncpkg.SourceStatter         = (*CachedFS)(nil)
	_ meta.ChecksumProvider         = (*CachedFS)(nil)
)
