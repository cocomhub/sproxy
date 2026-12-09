// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package authstate 是**认证运行期状态**（有界内存 + 时间窗口 + 惰性清理）：
//
//   - `NoncePool`：TOTP 登录 nonce 池（签发/消费/过期/IP 绑定；`ObtainClassify` 区分
//     「未知」与「找到但无效」，供登录按分类计费）。
//   - `FailTracker`：per-AK 登录失败计数与锁定（滑动窗口 + 条目上限）。
//
// 两者都是**纯内存结构、零装配依赖**（时钟经构造注入 ⇒ 可测），故独立成包：
// 装配根只持有实例，不关心其内部实现（判据：依赖数是最可靠的领域边界信号）。
package authstate

import (
	"errors"
	"sync"
	"time"
)

const MaxNoncePool = 4096

// NonceTTL 是 nonce 的有效期（60s，专用于 wrap-key context 的一次性子密钥，
// 短 TTL 压缩 replay 窗口，与签名防重放 nonce 的独立生命周期）。
const NonceTTL = 60 * time.Second

// nonceEntry 是 nonce 池的单条记录（expiresAt 决定过期剪枝，ip 绑定消费来源）。
type nonceEntry struct {
	expiresAt time.Time
	// ip 是签发时的来源 IP（ratelimit.NormalizeRemoteIP 归一后的纯 IP）。消费时要求来源匹配，
	// 防止攻击者把 nonce 转发给他人用于爆破（D5/IP 绑定）。
	ip string
}

// NoncePool 是 server 端管制的登录 nonce 单向池（task 8，D5/M10）。
//
// **不复用 sproxysig.NoncePool**：那是按 (ak, nonce) 去重的**签名防重放池**（SproxySig
// 请求头 nonce），语义与本池不同——本池按裸 nonce 键、**单次消费**（任何消费尝试即删，
// 防同 nonce 爆破）、**绑定来源 IP**、TTL 60s、**无 AK 前缀**、池上限 4096。故单独实现。
//
// 并发安全：mu 保护 map；Add 在超过上限时淘汰最旧条目；obtain 在命中时立即删除并
// 校验 IP 与过期；插入/消费时惰性清理过期项。
type NoncePool struct {
	mu sync.Mutex
	m  map[string]nonceEntry
	// max 是池上限（可注入便于测试验证淘汰语义；生产 = MaxNoncePool）。
	max   int
	ttl   time.Duration
	nowFn func() time.Time
}

// NewNoncePool 创建 nonce 池（生产上限 MaxNoncePool、TTL 60s）。
//
// clock 是**构造注入**的时钟（nil = time.Now）。测试用严格递增时钟让每个 nonce 的
// expiresAt 互不相同，使「池满淘汰最旧」的断言确定。
//
// 为什么不在装配后 Set*（2026-12 债务清理）：运行期替换字段是并发不安全的 seam，
// 且与 AGENTS 7b「测试注入走构造、不做运行期 Set*」相违；构造注入后测试直接替换
// 整个 pool 实例（同包可访问字段）即可，语义等价且无并发窗口。
func NewNoncePool(clock func() time.Time) *NoncePool {
	return &NoncePool{
		m:     make(map[string]nonceEntry),
		max:   MaxNoncePool,
		ttl:   NonceTTL,
		nowFn: clock,
	}
}

// add 打入一个来源 IP 绑定的 nonce，返回其过期时间。超过池上限时淘汰最旧条目
// （按 expiresAt 升序找最早，不删 new）并惰性清掉所有已过期项。调用方持有 mu。
func (p *NoncePool) Add(nonce, ip string, now time.Time) time.Time {
	expiresAt := now.Add(p.ttl)
	// 惰性清理：先清已过期项（防内存无限增长 + 池满误判）。
	for n, e := range p.m {
		if !e.expiresAt.After(now) {
			delete(p.m, n)
		}
	}
	if len(p.m) >= p.max {
		// 池满 → 确定性淘汰过期时间最早的一条（求 expiresAt 最小者删除，为新条目
		// 腾位；非 LRU——只保证语义是「最早过期的先被淘汰」，与
		// TestNonceEndpoint_PoolCap「最早 nonce 被淘汰」断言一致，避免 map 随机序
		// 遍历导致的间歇 flake）。expiresAt 相同（同批注入）时按 nonce 字典序最小者
		// 删除，使淘汰结果完全确定。
		oldestKey := ""
		var oldestAt time.Time
		for n, e := range p.m {
			if oldestKey == "" || e.expiresAt.Before(oldestAt) || (e.expiresAt.Equal(oldestAt) && n < oldestKey) {
				oldestAt = e.expiresAt
				oldestKey = n
			}
		}
		if oldestKey != "" {
			delete(p.m, oldestKey)
		}
	}
	p.m[nonce] = nonceEntry{expiresAt: expiresAt, ip: ip}
	return expiresAt
}

// addFor 是 add 的公开入口（生产时钟；成功返回过期时间）。供 handler 与测试使用。
func (p *NoncePool) AddFor(nonce, ip string) time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.Now()
	return p.Add(nonce, ip, now)
}

// obtain 消费一个 nonce（任何消费尝试即删除条目——单次使用，D5）。成功条件：
//   - nonce 在池中；
//   - 未过期；
//   - 来源 IP 与签发时绑定 IP 一致。
//
// 返回 (expiresAt, true)；未知 / 已消费 / 过期 / IP 不匹配均 (零值, false)。语义对齐
// 任务⑨ login 的 R2-N2：池中存在的无效 nonce（重放/IP 不匹配）与未知 nonce 区分——
// 但本方法只负责消费状态判定，失败计数由 login handler 按返回分类。
func (p *NoncePool) Obtain(nonce, ip string) (time.Time, bool) {
	exp, err := p.ObtainClassify(nonce, ip)
	return exp, err == nil
}

// nonce 消费分类哨兵错误（login R2-N2 计费语义的精确区分依据）。obtainClassify
// 返回：
//   - (expiresAt, nil)：池中存在且有效（未过期、IP 匹配），已被本调用消费；
//   - (零值, ErrNonceExpired / ErrNonceIPMismatch)：池中存在但无效（找到但无效），
//     已被本调用消费（防同 nonce 爆破——失败也消费，D5）；
//   - (零值, ErrNonceUnknown)：池中不存在（未知 nonce），无可消费（也从不会有过）。
var (
	ErrNonceExpired    = errors.New("nonce 过期")
	ErrNonceIPMismatch = errors.New("nonce IP 不匹配")
	ErrNonceUnknown    = errors.New("nonce 未知")
)

// obtainClassify 是 obtain 的三态分类版本（login handler 专用，R2-N2）：
//   - found 有效 → (expiresAt, nil)；
//   - 池中存在但无效（过期 / IP 不匹配）→ (零值, ErrNonceExpired / ErrNonceIPMismatch)，
//     同时条目被删除（消费）；
//   - 池中不存在（未知）→ (零值, ErrNonceUnknown)，不产生任何删除。
//
// 与 obtain 的区别：obtain 把「未知」与「找到但无效」都折叠为 false，无法支撑
// R2-N2 的「垃圾 nonce 不计失败」语义；本方法显式区分三者，供 login 按分类计费。
func (p *NoncePool) ObtainClassify(nonce, ip string) (time.Time, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.Now()
	e, ok := p.m[nonce]
	if !ok {
		return time.Time{}, ErrNonceUnknown // 未知 nonce（从未存在）
	}
	// 单次消费：无论有效与否都删（防止同一 nonce 被反复提交爆破）。
	delete(p.m, nonce)
	if !e.expiresAt.After(now) {
		return time.Time{}, ErrNonceExpired // 过期
	}
	if e.ip != ip {
		return time.Time{}, ErrNonceIPMismatch // IP 绑定不匹配
	}
	return e.expiresAt, nil
}

// size 返回当前池中（含已过期未清理）条目数（测试透视用）。
func (p *NoncePool) Size() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.m)
}

// now 返回当前时钟（可注入）。
func (p *NoncePool) Now() time.Time {
	if p.nowFn != nil {
		return p.nowFn()
	}
	return time.Now()
}

const MaxFailTrackerEntries = 1024

// failEntry 是单个 AK 的失败计数与锁定截止状态。
type failEntry struct {
	failCount   int
	lockedUntil time.Time
}

// FailTracker 是 per-AK TOTP 登录失败锁定表（U4）：
//
//   - 同一 AK 连续失败达 cfg.Registration.LoginFailLimit（默认 5）→
//     lockedUntil = now + LoginFailWindow（默认 15m）；锁定窗口内该 AK 登录一律
//     401（**含正确动态码，不随 IP 变化失效**——防分布式 botnet 爆破）；
//   - 登录成功清零 failCount；
//   - 失败计数语义（R2-N2）：仅「已知但无效的凭据尝试」（重放/已消费/过期/IP
//     不匹配的 nonce、TOTP 动态码错误）计失败；**未知 nonce（池中不存在）不计**
//     ——防攻击者用随机垃圾 nonce 低成本锁定任意 AK 的 DoS；
//   - map 上限 MaxFailTrackerEntries（1024）+ 惰性清理（R2-N1）：插入时若
//     已达上限，先修剪 lockedUntil 已过期的条目，仍满则淘汰最早插入条目；
//   - 空 AK 键不登记。
type FailTracker struct {
	mu sync.Mutex
	m  map[string]*failEntry
}

func NewFailTracker() *FailTracker {
	return &FailTracker{m: make(map[string]*failEntry)}
}

// isLocked 判定该 AK 当前是否处于锁定窗口（锁定非零且未到解锁时间）。
func (t *FailTracker) IsLocked(ak string, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	e, ok := t.m[ak]
	if !ok || e.lockedUntil.IsZero() {
		return false
	}
	if now.Before(e.lockedUntil) {
		return true
	}
	// 已到期：清除条目（避免 map 积累已解锁但未清除的残留）。
	delete(t.m, ak)
	return false
}

// recordFailure 记录一次失败，返回是否因本次失败触发锁定。
// now 由调用方注入（ring/tracker 共用同一时钟窗）。
func (t *FailTracker) RecordFailure(ak string, limit int, window time.Duration, now time.Time) bool {
	if ak == "" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	e, ok := t.m[ak]
	if !ok {
		// 新 AK 键：若已达上限，先修剪 lockedUntil 已过期的条目，仍满则按 map 迭代
		// 序淘汰任意一条（无严格 LRU 语义——go map 迭代无序，这里只钳制无界增长，
		// 淘汰哪条都不影响安全语义；措辞见任务⑨简报 R2-N1）。
		if len(t.m) >= MaxFailTrackerEntries {
			t.pruneExpiredEntries(now)
		}
		e = &failEntry{}
		t.m[ak] = e
	}
	if !e.lockedUntil.IsZero() && now.Before(e.lockedUntil) {
		// 已在锁定期：维持锁定态。
		return true
	}
	e.failCount++
	if limit <= 0 {
		limit = 5
	}
	if e.failCount >= limit {
		e.lockedUntil = now.Add(window)
		e.failCount = 0
		return true
	}
	return false
}

// pruneExpiredEntries 修剪已过期的锁定条目，仍满则按 map 迭代序淘汰任意一条
// （无 LRU），防病态 map 膨胀。调用方持有 t.mu。
func (t *FailTracker) pruneExpiredEntries(now time.Time) {
	for k, v := range t.m {
		if !v.lockedUntil.IsZero() && !v.lockedUntil.After(now) {
			delete(t.m, k)
		}
	}
	if len(t.m) >= MaxFailTrackerEntries {
		// 仍满：按 map 迭代序淘汰任意一条（无 LRU），防病态 map 膨胀。
		for k := range t.m {
			delete(t.m, k)
			break
		}
	}
}

// clear 登录成功清零该 AK 计数与锁定态（U4）。
func (t *FailTracker) Clear(ak string) {
	if ak == "" {
		return
	}
	t.mu.Lock()
	delete(t.m, ak)
	t.mu.Unlock()
}

// lockedUntil 返回该 AK 当前锁定截止时间（零值 = 未锁定）。测试透视用。
func (t *FailTracker) LockedUntil(ak string) time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()
	if e, ok := t.m[ak]; ok {
		return e.lockedUntil
	}
	return time.Time{}
}

// --- 测试探针（受控例外）---

// ExpireForTest 直接改写池中该 nonce 的过期时刻（白盒注入，模拟时钟前进）。
//
// 为什么需要：nonce 池的有效期判定依赖 `time.Time` 比较，测试若只靠真实时钟推进
// 会引入秒级 sleep（R14 睡眠棘轮）；探针让用例保持零睡眠。
// 仅测试使用：生产代码不得调用（`deadcode-check` 会因无调用方而报警，故实现内留自证）。
func (p *NoncePool) ExpireForTest(nonce string, at time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e, ok := p.m[nonce]; ok {
		e.expiresAt = at
		p.m[nonce] = e
	}
}
