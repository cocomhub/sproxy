// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// bandwidth.go 是文件级带宽限速（roadmap §6 P1）：upload/download 可选带宽上限，
// 纯 stdlib 令牌桶实现，per-owner 独立桶互不影响。
//
// 设计：
//   - TokenBucket：字节令牌桶（rate = bytes/sec，burst = 单次突发上限）。WaitN(ctx, n)
//     阻塞直到 n 字节可用（按 elapsed 时间 refill）。rate<=0 = 不限速（默认关零回归）。
//   - BandwidthLimiter：按 owner 返回 *TokenBucket 的能力接口（nil = 该 owner 不限速）。
//     领域 Upload/Download 在 io.Copy 处包一层限速 Reader/Writer，经 WithBandwidthLimiter
//     注入；装配层（pkg/server）实现 per-owner 桶映射（懒建 + cfg.RateLimit.Bandwidth.*）。
//   - 可观测：首次触发限速（WaitN 实际阻塞 >0）时记一条 Warn 日志；限速生效状态
//     经 PUT /api/config 的 bandwidth 字段可查（见 pkg/server/config_api.go）。

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/cocomhub/sproxy/internal/sourcepath"
)

// TokenBucket 是字节令牌桶（纯 stdlib，thread-safe）。
// rate 为 refill 速率（bytes/sec）；burst 为桶容量（单次可突发字节数）。
// rate<=0 表示不限速（WaitN 直接返回 nil，零回归）。
type TokenBucket struct {
	mu       sync.Mutex
	rate     float64 // bytes/sec
	burst    float64 // 桶容量
	tokens   float64
	lastTime time.Time
	// coord 是可选的跨实例协调器（coord_backend=file）：WaitN 放行前先查协调配额，
	// 配额耗尽时等待重试（不拒绝请求——带宽限速语义是慢速传输）。nil = 不协调
	// （默认 local 单实例 token 桶，零回归）。
	coord QuotaCoordinator
	key   string
}

// QuotaCoordinator 是跨实例字节配额协调窄接口（领域层不依赖装配层类型）。
// Consume(key, n) 尝试在协调后端消耗 n 字节配额：成功返回 true；配额不足返回 false
// （调用方应等待后重试，等待有界防挂起）。实现必须并发安全。
type QuotaCoordinator interface {
	Consume(key string, n int64) bool
}

// SetCoordinator 装配跨实例协调器（owner key）。nil 取消协调（回退纯内存 token 桶）。
func (b *TokenBucket) SetCoordinator(key string, c QuotaCoordinator) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.key = key
	b.coord = c
}

// NewTokenBucket 构造字节令牌桶。rate<=0 → 不限速（WaitN 恒立即成功）。
// burst<=0 时回落 rate（即单次突发 = 1 秒配额）。
func NewTokenBucket(rate, burst int64) *TokenBucket {
	r := float64(rate)
	b := float64(burst)
	if r <= 0 {
		return &TokenBucket{rate: 0, burst: 0, tokens: 0}
	}
	if b <= 0 {
		b = r
	}
	return &TokenBucket{
		rate:     r,
		burst:    b,
		tokens:   b,
		lastTime: time.Now(),
	}
}

// WaitN 阻塞直到 n 字节可用（耗尽时按 refill 速率等待）。
// ctx 取消/超时返回 ctx.Err()。rate<=0（不限速）时立即返回 nil。
//
// 协调（coord_backend=file）：WaitN 前先查协调配额（QuotaCoordinator.Consume）。
// 配额不足时等待重试（带宽限速语义：慢速传输不拒绝）——重试间隔 100ms，最大等待
// maxCoordWait（5s），超时按未限速继续（协调后端故障不挂起传输，记审计由调用方）。
func (b *TokenBucket) WaitN(ctx context.Context, n int64) error {
	if n <= 0 || b == nil || b.rate <= 0 {
		return nil
	}
	// 协调配额检查（仅装配了协调器时）。
	if b.coord != nil && !b.waitCoord(ctx, n) {
		// 协调等待超时：按未限速继续（协调后端故障兜底，传输不挂起）。
		return nil
	}
	need := float64(n)
	wait := b.consumeOrDebt(need)
	if wait <= 0 {
		return nil
	}
	timer := time.NewTimer(wait)
	select {
	case <-ctx.Done():
		timer.Stop()
		b.refund(need) // 取消：回滚预支，避免白扣额度
		return ctx.Err()
	case <-timer.C:
	}
	return nil
}

// maxCoordWait 是协调配额等待的最大时长（协调后端故障/配额长期不足时兜底，防传输挂起）。
const maxCoordWait = 5 * time.Second

// coordRetryInterval 是协调配额不足时的重试间隔。
const coordRetryInterval = 100 * time.Millisecond

// waitCoord 等待协调配额可用：循环 Consume（成功立即返回 true）；不足则 ctx-aware 休眠
// coordRetryInterval 后重试，直到 maxCoordWait 超时（返回 false，调用方按未限速继续）。
func (b *TokenBucket) waitCoord(ctx context.Context, n int64) bool {
	deadline := time.NewTimer(maxCoordWait)
	defer deadline.Stop()
	ticker := time.NewTicker(coordRetryInterval)
	defer ticker.Stop()
	for {
		if b.coord.Consume(b.key, n) {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-deadline.C:
			return false
		case <-ticker.C:
		}
	}
}

// consumeOrDebt 扣减 need 字节：够 ⇒ 立即扣并返回 0（无需等待）；不足 ⇒ **预支**
// （tokens 可为负）并返回需等待的时长（缺口 / rate，一次睡够）。
//
// **空闲信用封顶 burst**（2026-12-31 修）：refill 此前不封顶（为支持 n>burst 的一次性
// 累积），副作用是空闲期间无界累积 —— 4KB/s + burst=1 下空闲 0.8s 后 4KB 请求只等
// ~178ms（实测），限速被"空闲时间"免费补回来；CI 上表现为
// `TestBandwidthThrottlesDownload` 偶发「请求没走限速路径」的假缺陷。现在：
//   - 空闲累积的令牌**封顶在 burst**（burst 只决定"初始/空闲后最多可立即突发多少"）；
//   - need > burst 的大额申请仍可一次完成：不足时**预支**并睡够缺口，不依赖空闲累积
//     （也避免了旧实现「refill 封顶后 waitFor 死循环」的顾虑）。
func (b *TokenBucket) consumeOrDebt(need float64) time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refillLocked()
	if b.tokens > b.burst {
		b.tokens = b.burst
	}
	if b.tokens >= need {
		b.tokens -= need
		return 0
	}
	b.tokens -= need // 预支（负值），等待期间由 refill 补回
	wait := time.Duration(-b.tokens / b.rate * float64(time.Second))
	if wait <= 0 {
		wait = time.Millisecond // 防 busy-loop
	}
	return wait
}

// refillLocked 按 elapsed 时间补令牌（调用方持锁；不封顶，由 consumeOrDebt 归一）。
func (b *TokenBucket) refillLocked() {
	now := time.Now()
	if elapsed := now.Sub(b.lastTime).Seconds(); elapsed > 0 {
		b.tokens += elapsed * b.rate
		b.lastTime = now
	}
}

// refund 回滚一次预支（WaitN 在 ctx 取消时调用），避免取消也白扣额度。
func (b *TokenBucket) refund(need float64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.tokens += need
}

// BandwidthLimiter 是按 owner 提供带宽令牌桶的能力接口。
// BucketFor(owner) 返回该 owner 的桶（nil = 该 owner 不限速）。
type BandwidthLimiter interface {
	BucketFor(owner string) *TokenBucket
}

// BandwidthOption 是注入带宽限制器的配置项。
type BandwidthOption struct {
	Limiter BandwidthLimiter // nil = 不限速（默认关零回归）
	Logger  func() *io.Writer
}

// NewBandwidthLimiter 构造 per-owner 桶映射的默认实现：factory 决定每个 owner 的桶
// （nil 返回 = 该 owner 不限速）。线程安全：桶经 sync.Map 按 owner 懒建缓存。
func NewBandwidthLimiter(factory func(owner string) *TokenBucket) *PerOwnerBandwidthLimiter {
	return &PerOwnerBandwidthLimiter{factory: factory, buckets: &sync.Map{}}
}

// PerOwnerBandwidthLimiter 是 BandwidthLimiter 的默认实现：owner → TokenBucket 懒建缓存。
type PerOwnerBandwidthLimiter struct {
	factory func(owner string) *TokenBucket
	buckets *sync.Map
}

// BucketFor 返回 owner 的令牌桶（懒建缓存；factory 返回 nil = 不限速）。
func (l *PerOwnerBandwidthLimiter) BucketFor(owner string) *TokenBucket {
	if l == nil || l.factory == nil {
		return nil
	}
	if v, ok := l.buckets.Load(owner); ok {
		return v.(*TokenBucket) //nolint:errcheck // 类型断言安全：只存 *TokenBucket
	}
	b := l.factory(owner)
	if b == nil {
		return nil
	}
	actual, _ := l.buckets.LoadOrStore(owner, b)
	return actual.(*TokenBucket) //nolint:errcheck
}

// rateLimitReader 包一层令牌桶限速的 io.Reader：先读实际字节数，再按实际消费配额。
// （修正：先 WaitN(len(p)) 再读会在 copy 用大 buffer（如 32KB）时按请求长度等待——
// 限速 1KB/s 时每次 Read(32KB) 先等 32s，即使文件只有 10KB；且 http.Server 背景读 +
// 无超时 client 会让上传慢到超时。先读后 WaitN 只为实际读到的字节等待，准确且无过度等待。）
type rateLimitReader struct {
	bucket *TokenBucket
	r      io.Reader
}

// Read 限速读：先读实际 n 字节，再按 n 消费配额（n==0/EOF 直接返回不等待）。
func (rl *rateLimitReader) Read(p []byte) (int, error) {
	if rl.bucket == nil {
		return rl.r.Read(p)
	}
	n, err := rl.r.Read(p)
	if n > 0 {
		if werr := rl.bucket.WaitN(context.Background(), int64(n)); werr != nil {
			return n, fmt.Errorf("带宽限速等待失败: %w", werr)
		}
	}
	return n, err
}

// rateLimitResponseWriter 是限速 + 透传的 http.ResponseWriter（ServeContent 用）。
// 内嵌 countingWriter 获得 Header/WriteHeader/Flush；Write 先写实际字节再按实际量消费配额。
type rateLimitResponseWriter struct {
	*countingWriter
	bucket *TokenBucket
}

// Write 限速写：先写实际 n 字节，再按 n 消费配额（n==0 直接返回）。
func (rl *rateLimitResponseWriter) Write(p []byte) (int, error) {
	if rl.bucket == nil {
		return rl.countingWriter.Write(p)
	}
	// 写前等配额：数据字节在配额放行后才发给客户端，下载完成时间才真正受限速约束。
	// （先写后 WaitN 会让数据先发出、等待发生在「下载已完成」之后——完成时间不受限速。）
	// WaitN 在 n>burst（如 ServeContent 用 32KB buffer）时不会死循环：refill 不封顶，
	// 直到累积令牌 >= n 一次性扣减（见 waitFor 注释）。
	if err := rl.bucket.WaitN(context.Background(), int64(len(p))); err != nil {
		return 0, fmt.Errorf("带宽限速等待失败: %w", err)
	}
	return rl.countingWriter.Write(p)
}

// Flush 透传给底层（http.ResponseWriter 完整接口需要）。
func (rl *rateLimitResponseWriter) Flush() {
	if f, ok := rl.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// limitReader 用 owner 桶包装 reader（bucket=nil 时原样返回）。
func limitReader(l BandwidthLimiter, owner string, r io.Reader) io.Reader {
	if l == nil {
		return r
	}
	b := l.BucketFor(owner)
	if b == nil {
		return r
	}
	base := rateLimitReader{bucket: b, r: r}
	// **透传随机读能力**（P2 修复，2026-10-19）：下游流式卷（如 secretdata）按
	// io.Seeker/io.ReaderAt 判定能否走「逐块流式 + 块级交错」路径（secretdata.canStream）。
	// 若这里只暴露 Read，源被降级为纯流 ⇒ 整份明文进内存 + 本地临时峰值回到 O(文件)，
	// 且「源可重读」判据失效（staging 配额不足时直接 fail-closed 而非降级）——等于**限速
	// 开关静默关掉交错上传与回退链**。故内层同时支持 ReaderAt + Seeker 时返回增强包装。
	if ra, aok := r.(io.ReaderAt); aok {
		if sk, sok := r.(io.Seeker); sok {
			return &rateLimitReadAtReader{rateLimitReader: base, ra: ra, s: sk}
		}
	}
	return &base
}

// rateLimitReadAtReader 在限速 Reader 之上**透传 Seek / ReadAt**（见 limitReader 注释）。
//
// 关键：ReadAt 也必须**计入限速**（随机读若不消耗令牌 = 限速被架空）；Seek 不消耗带宽，
// 直接透传。
type rateLimitReadAtReader struct {
	rateLimitReader
	ra io.ReaderAt
	s  io.Seeker
}

// ReadAt 限速随机读：先读实际 n 字节，再按 n 消费配额（与 Read 同口径）。
func (r *rateLimitReadAtReader) ReadAt(p []byte, off int64) (int, error) {
	n, err := r.ra.ReadAt(p, off)
	if n > 0 && r.bucket != nil {
		if werr := r.bucket.WaitN(context.Background(), int64(n)); werr != nil {
			return n, fmt.Errorf("带宽限速等待失败: %w", werr)
		}
	}
	return n, err
}

// Seek 透传（定位不消耗带宽）。
func (r *rateLimitReadAtReader) Seek(offset int64, whence int) (int64, error) {
	return r.s.Seek(offset, whence)
}

// SourcePath 透传内层的**本地可重读路径**（若有）：secretdata 的块级交错回退链按它判定
// 「源可重读 ⇒ 本地 staging 不可用时降级为内存交付」（见 pkg/volume/secretdata.replayableSourcePath）。
// 结构化约定（双方各自声明接口），避免 pkg/volume 反向依赖 pkg/files。
func (r *rateLimitReadAtReader) SourcePath() string {
	return sourcepath.PathFrom(r.r)
}

var (
	_ io.ReaderAt = (*rateLimitReadAtReader)(nil)
	_ io.Seeker   = (*rateLimitReadAtReader)(nil)
)

// limitResponseWriter 用 owner 桶包装 countingWriter 为限速 ResponseWriter
// （bucket=nil 时原样返回 countingWriter，保持原行为）。
func limitResponseWriter(l BandwidthLimiter, owner string, cw *countingWriter) http.ResponseWriter {
	if l == nil {
		return cw
	}
	b := l.BucketFor(owner)
	if b == nil {
		return cw
	}
	return &rateLimitResponseWriter{countingWriter: cw, bucket: b}
}

// LimitWriter 把 w 包成按**请求主体**（owner）限速的 ResponseWriter：与 /download 主链同一
// 口径、同一个桶（匿名请求 owner 为空 ⇒ 落在 "" 桶，与匿名 /download 完全一致）。
//
// 为什么导出：分享面（公网匿名直链）是**域外**的大文件下发通道，它此前直接写 w ⇒ 开启
// rate_limit.bandwidth 仍不限速（限速只覆盖 /download 与分块下载——分块那次的绕过已按同款
// 方式修复），等于运维以为总量上限已覆盖下载、实际公网通道不受限。限速的唯一实现留在本域，
// 域外通道只借用，不复制第二份令牌桶语义。
//
// 未装配限速器 / 限速开关关闭 / 该 owner 无桶时**原样返回 w**（不引入多余包装，底层
// Flusher 等能力不受影响；零回归）。
func (s *Service) LimitWriter(w http.ResponseWriter, r *http.Request) http.ResponseWriter {
	if s == nil || w == nil {
		return w
	}
	l := s.rt.bandwidthLimiter()
	if l == nil {
		return w
	}
	cw := &countingWriter{ResponseWriter: w}
	limited := limitResponseWriter(l, normalizeOwner(s.rt.actorOf(r)), cw)
	if limited == cw {
		return w
	}
	return limited
}
