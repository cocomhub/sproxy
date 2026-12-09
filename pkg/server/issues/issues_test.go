// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package issues

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// fakeClock 让重试时间判定可测（不依赖真实时间流逝，测试可并行）。
type fakeClock struct{ now time.Time }

func (c *fakeClock) Now() time.Time          { return c.now }
func (c *fakeClock) Advance(d time.Duration) { c.now = c.now.Add(d) }

func ctx1(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return ctx
}

// TestReport_NewItemIsOpenAndRetryable 锁定：新登记事项默认 open；可自动重试的带下次重试时间。
func TestReport_NewItemIsOpenAndRetryable(t *testing.T) {
	t.Parallel()
	clk := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	m := New(Options{Clock: clk.Now, Store: NewMemStore()})

	it := m.Report(Item{
		Kind:      KindDirMetaCleanupFailed,
		Volume:    "baidu",
		Path:      "OypEIkI8i9Y5/abc",
		Detail:    "删除旧目录 meta 失败：网络 5xx",
		Retryable: true,
	})
	if it.Status != StatusOpen {
		t.Fatalf("新事项状态 = %q，期望 open", it.Status)
	}
	if it.ID == "" {
		t.Fatal("应生成稳定 ID")
	}
	if it.Attempts != 0 {
		t.Fatalf("Attempts = %d，期望 0", it.Attempts)
	}
	if it.NextRetryAt.IsZero() {
		t.Fatal("可重试事项应设置 NextRetryAt")
	}
	if it.FirstSeen.IsZero() || it.LastSeen.IsZero() {
		t.Fatal("应记录首次/最近发现时间")
	}
}

// TestReport_NeedsHumanIsNotRetried 锁定用户核心要求：
// **无法自主决策的残留数据必须人工感知** ⇒ 标 needs_human 且**不自动重试**。
func TestReport_NeedsHumanIsNotRetried(t *testing.T) {
	t.Parallel()
	clk := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	m := New(Options{Clock: clk.Now, Store: NewMemStore()})

	it := m.Report(Item{
		Kind:      KindDirMetaAmbiguous,
		Volume:    "baidu",
		Path:      "c1",
		Detail:    "容器内有 2 个 dir-meta（异常布局）；需人工仲裁后清理",
		Retryable: false, // 不可自主决策
	})
	if it.Status != StatusNeedsHuman {
		t.Fatalf("不可自主决策的事项状态 = %q，期望 needs_human", it.Status)
	}
	if got := m.Due(ctx1(t), clk.now.Add(24*time.Hour)); len(got) != 0 {
		t.Fatalf("needs_human 不得进入自动重试队列，got %d", len(got))
	}
}

// TestReport_IdempotentByKindVolumePath 锁定：同一 (Kind,Volume,Path) 重复登记**合并**为一条
// （累加次数、更新 LastSeen/Detail），不产生重复条目 —— 否则重试循环会无限增长。
func TestReport_IdempotentByKindVolumePath(t *testing.T) {
	t.Parallel()
	clk := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	m := New(Options{Clock: clk.Now, Store: NewMemStore()})
	base := Item{Kind: KindDirMetaCleanupFailed, Volume: "baidu", Path: "c1", Detail: "第一次失败", Retryable: true}

	a := m.Report(base)
	clk.Advance(time.Minute)
	base.Detail = "第二次失败（新原因）"
	b := m.Report(base)

	if a.ID != b.ID {
		t.Fatalf("同一 (Kind,Volume,Path) 应合并为同一条：%s vs %s", a.ID, b.ID)
	}
	if b.Occurrences != 2 {
		t.Fatalf("Occurrences = %d，期望 2", b.Occurrences)
	}
	if b.Detail != "第二次失败（新原因）" {
		t.Fatalf("Detail 应更新为最新原因，got %q", b.Detail)
	}
	if !b.LastSeen.After(b.FirstSeen) {
		t.Fatal("LastSeen 应晚于 FirstSeen")
	}
	if got := len(m.List(ListFilter{})); got != 1 {
		t.Fatalf("应只有 1 条，got %d", got)
	}
}

// TestDue_TakesExpiredOpenItems 锁定：只把**到期且 open/retrying** 的事项交给重试器。
func TestDue_TakesExpiredOpenItems(t *testing.T) {
	t.Parallel()
	clk := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	m := New(Options{Clock: clk.Now, Store: NewMemStore(), RetryBackoff: time.Minute})
	m.Report(Item{Kind: KindDirMetaCleanupFailed, Volume: "v", Path: "p1", Retryable: true})

	if got := m.Due(ctx1(t), clk.now); len(got) != 0 {
		t.Fatalf("刚登记（未到期）不应进入重试，got %d", len(got))
	}
	clk.Advance(2 * time.Minute)
	if got := m.Due(ctx1(t), clk.now); len(got) != 1 {
		t.Fatalf("到期后应进入重试，got %d", len(got))
	}
}

// TestResolve_AutoRetrySucceeds 锁定「最终必须成功」：可重试事项在执行器成功后置 resolved。
func TestResolve_AutoRetrySucceeds(t *testing.T) {
	t.Parallel()
	clk := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	m := New(Options{Clock: clk.Now, Store: NewMemStore(), RetryBackoff: time.Minute})
	m.Report(Item{Kind: KindDirMetaCleanupFailed, Volume: "v", Path: "p1", Retryable: true})
	clk.Advance(2 * time.Minute)

	calls := 0
	res := m.RunDue(ctx1(t), clk.now, map[Kind]RetryFunc{
		KindDirMetaCleanupFailed: func(context.Context, Item) error { calls++; return nil },
	})
	if calls != 1 {
		t.Fatalf("执行器应被调用 1 次，got %d", calls)
	}
	if res.Succeeded != 1 || res.Failed != 0 {
		t.Fatalf("结果 = %+v", res)
	}
	id := m.List(ListFilter{})[0].ID
	it, ok := m.Get(id)
	if !ok || it.Status != StatusResolved {
		t.Fatalf("应置为 resolved：%+v", it)
	}
	if it.ResolvedAt.IsZero() {
		t.Fatal("应记录解决时间")
	}
	if len(m.Due(ctx1(t), clk.now.Add(time.Hour))) != 0 {
		t.Fatal("已解决事项不应再进重试队列")
	}
}

// TestRunDue_BoundedRetriesThenNeedsHuman 锁定「有界 + 最终转人工」：
// 持续失败 ⇒ 重试到上限后**转 needs_human**（而不是无限重试或静默放弃）。
func TestRunDue_BoundedRetriesThenNeedsHuman(t *testing.T) {
	t.Parallel()
	clk := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	m := New(Options{Clock: clk.Now, Store: NewMemStore(), RetryBackoff: time.Minute, MaxAttempts: 3})
	m.Report(Item{Kind: KindDirMetaCleanupFailed, Volume: "v", Path: "p1", Retryable: true})

	fail := map[Kind]RetryFunc{
		KindDirMetaCleanupFailed: func(context.Context, Item) error { return errors.New("远端 5xx") },
	}
	var last Item
	for range 5 {
		clk.Advance(10 * time.Minute)
		m.RunDue(ctx1(t), clk.now, fail)
		last, _ = m.Get(m.List(ListFilter{})[0].ID)
		if last.Status == StatusNeedsHuman {
			break
		}
	}
	if last.Status != StatusNeedsHuman {
		t.Fatalf("达到重试上限后应转 needs_human（当前 attempts=%d status=%q）", last.Attempts, last.Status)
	}
	if last.LastError == "" {
		t.Fatal("应保留最后一次失败原因（供人工判断）")
	}
	if last.Attempts != 3 {
		t.Fatalf("Attempts 应停在上限 3，got %d", last.Attempts)
	}
	if len(m.Due(ctx1(t), clk.now.Add(100*time.Hour))) != 0 {
		t.Fatal("needs_human 后不得继续自动重试")
	}
}

// TestRunDue_NoExecutorMarksNeedsHuman 锁定：没有为该 Kind 注册执行器时**不得**静默消费，
// 应转 needs_human（人工接入）—— 避免"以为是自动重试其实永远没跑"。
func TestRunDue_NoExecutorMarksNeedsHuman(t *testing.T) {
	t.Parallel()
	clk := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	m := New(Options{Clock: clk.Now, Store: NewMemStore(), RetryBackoff: time.Minute})
	m.Report(Item{Kind: KindContainerNotIndexed, Volume: "v", Path: "p1", Retryable: true})
	clk.Advance(2 * time.Minute)

	m.RunDue(ctx1(t), clk.now, nil)
	it, _ := m.Get(m.List(ListFilter{})[0].ID)
	if it.Status != StatusNeedsHuman {
		t.Fatalf("无执行器应转 needs_human，got %q", it.Status)
	}
	if it.LastError == "" {
		t.Fatal("应写明原因（无自动处理能力）")
	}
}

// TestList_Filters 锁定 UI/API 需要的筛选能力（按状态、按卷、按类型、仅未解决）。
func TestList_Filters(t *testing.T) {
	t.Parallel()
	clk := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	m := New(Options{Clock: clk.Now, Store: NewMemStore()})
	m.Report(Item{Kind: KindDirMetaAmbiguous, Volume: "baidu", Path: "p1"})
	m.Report(Item{Kind: KindDirMetaCleanupFailed, Volume: "baidu", Path: "p2", Retryable: true})
	m.Report(Item{Kind: KindDirMetaCleanupFailed, Volume: "main", Path: "p3", Retryable: true})

	if got := m.List(ListFilter{Status: StatusNeedsHuman}); len(got) != 1 {
		t.Fatalf("按状态筛选 = %d，期望 1", len(got))
	}
	if got := m.List(ListFilter{Volume: "baidu"}); len(got) != 2 {
		t.Fatalf("按卷筛选 = %d，期望 2", len(got))
	}
	if got := m.List(ListFilter{Kind: KindDirMetaCleanupFailed}); len(got) != 2 {
		t.Fatalf("按类型筛选 = %d，期望 2", len(got))
	}
	if got := m.List(ListFilter{UnresolvedOnly: true}); len(got) != 3 {
		t.Fatalf("未解决列表 = %d，期望 3", len(got))
	}
}

// TestPersistence_SurvivesReload 锁定：事项与重试进度**必须持久化**（重启后仍可见、可继续重试）。
func TestPersistence_SurvivesReload(t *testing.T) {
	t.Parallel()
	clk := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	st := NewMemStore()
	m := New(Options{Clock: clk.Now, Store: st, RetryBackoff: time.Minute})
	m.Report(Item{Kind: KindDirMetaCleanupFailed, Volume: "v", Path: "p1", Detail: "d1", Retryable: true})

	m2 := New(Options{Clock: clk.Now, Store: st})
	got := m2.List(ListFilter{})
	if len(got) != 1 || got[0].Detail != "d1" {
		t.Fatalf("重载后应保留事项：%+v", got)
	}
}

// TestResolveManual_NeedsHumanBecomesResolved 锁定人工接入闭环：
// 人工处理后调用 `Resolve`（或 `/api/issues/{id}/resolve`）⇒ 事项转 resolved 并从列表消失。
func TestResolveManual_NeedsHumanBecomesResolved(t *testing.T) {
	t.Parallel()
	clk := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	m := New(Options{Clock: clk.Now, Store: NewMemStore()})
	m.Report(Item{Kind: KindDirMetaAmbiguous, Volume: "baidu", Path: "c1", Detail: "需人工仲裁"})

	id := m.List(ListFilter{})[0].ID
	if !m.Resolve(id, "人工已仲裁并清理旧 meta（保留 Version 较大者）") {
		t.Fatal("Resolve 应返回 true")
	}
	it, _ := m.Get(id)
	if it.Status != StatusResolved {
		t.Fatalf("状态 = %q，期望 resolved", it.Status)
	}
	if it.Resolution == "" {
		t.Fatal("应记录人工处理说明（审计）")
	}
	if got := m.List(ListFilter{UnresolvedOnly: true}); len(got) != 0 {
		t.Fatalf("解决后未解决列表应为空，got %d", len(got))
	}
}

// TestRunDue_StillInvisibleDoesNotCountAsFailure 锁定（用户裁定 2026-12-01）：
// 「重校验时对象仍不可见」**不得计入失败次数**。
//
// 为什么必须：百度对已写入对象的元数据/列举可见性可能长期滞后（实测 `ls -l` 报 31066，
// 但同一文件经 sproxy 完整下载成功、SHA-256 与 meta.checksum 完全一致）。
// 若当失败 ⇒ 几百个事项几轮内就耗尽 attempts → needs_human → **永久无人处理**
// （而它们其实会随可见性收敛自动好）。
func TestRunDue_StillInvisibleDoesNotCountAsFailure(t *testing.T) {
	t.Parallel()
	clk := &fakeClock{now: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
	m := New(Options{Clock: clk.Now, MaxAttempts: 2, RetryBackoff: time.Minute, Store: NewMemStore()})
	it := m.Report(Item{
		Kind: "blob_pending_verify", Volume: "baidu", Path: "rel/a.bin",
		Detail: "d", Retryable: true,
	})
	execs := map[Kind]RetryFunc{
		"blob_pending_verify": func(context.Context, Item) error {
			return syncpkg.ErrStillInvisible
		},
	}
	// 连跑 5 轮（远超 MaxAttempts=2），必须保持 open、Attempts 不变。
	for i := range 5 {
		clk.Advance(10 * time.Minute)
		res := m.RunDue(context.Background(), clk.Now(), execs)
		if res.Failed != 0 {
			t.Fatalf("「仍不可见」不得计入 Failed（第 %d 轮 got %d）", i+1, res.Failed)
		}
	}
	got, ok := m.Get(it.ID)
	if !ok {
		t.Fatal("事项应仍在（不得被清理）")
	}
	if got.Attempts != 0 {
		t.Fatalf("「仍不可见」不得累加 Attempts，实际 %d", got.Attempts)
	}
	if got.Status != StatusOpen {
		t.Fatalf("应保持 open（退避重排），实际 %s", got.Status)
	}
	if got.LastError == "" {
		t.Fatal("仍应记录 LastError（运维可查），只是不计失败")
	}
}

// TestRunDue_RealMismatchStillCountsAsFailure 锁定零回归：
// 真不一致（普通错误）仍按失败计数，达上限转 needs_human（语义不放宽）。
func TestRunDue_RealMismatchStillCountsAsFailure(t *testing.T) {
	t.Parallel()
	clk := &fakeClock{now: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
	m := New(Options{Clock: clk.Now, MaxAttempts: 2, RetryBackoff: time.Minute, Store: NewMemStore()})
	it := m.Report(Item{
		Kind: "blob_pending_verify", Volume: "baidu", Path: "rel/b.bin",
		Detail: "d", Retryable: true,
	})
	execs := map[Kind]RetryFunc{
		"blob_pending_verify": func(context.Context, Item) error {
			return errors.New("远端 block_list 与本地不一致")
		},
	}
	for range 3 {
		clk.Advance(10 * time.Minute)
		m.RunDue(context.Background(), clk.Now(), execs)
	}
	got, _ := m.Get(it.ID)
	if got.Attempts == 0 {
		t.Fatal("真不一致必须累加 Attempts")
	}
	if got.Status != StatusNeedsHuman {
		t.Fatalf("达上限应转 needs_human，实际 %s", got.Status)
	}
}

// TestRunDue_ObsoleteResolves 目标已不成立（文件被改名/移动/删除）⇒ 事项**自动闭环**，
// 不再无限重试（真机 2026-12-07：`修复分块失败（文件不在索引）` 每轮都跑）。
func TestRunDue_ObsoleteResolves(t *testing.T) {
	t.Parallel()
	m := New(Options{Store: NewMemStore(), Clock: func() time.Time { return time.Unix(1000, 0) }})
	it := m.Report(Item{Kind: KindBlobChunkMissing, Volume: "v", Path: "a/b.bin", Retryable: true})
	execs := map[Kind]RetryFunc{
		KindBlobChunkMissing: func(context.Context, Item) error {
			return fmt.Errorf("%w: 目标已不存在（改名/移动/删除）", ErrObsolete)
		},
	}
	res := m.RunDue(context.Background(), time.Unix(1000+3600, 0), execs)
	if res.Succeeded != 1 || res.Failed != 0 {
		t.Fatalf("失效事项应按成功闭环：%+v", res)
	}
	got, _ := m.Get(it.ID)
	if got.Status != StatusResolved {
		t.Fatalf("状态应为 resolved，实际 %s", got.Status)
	}
	if !strings.Contains(got.Resolution, "失效") {
		t.Fatalf("闭环原因应说明目标失效：%q", got.Resolution)
	}
}

// TestRunDue_CanceledDoesNotBurnAttempts 执行器被 ctx 取消（重启/关停）⇒ 只延后，
// **不累加 Attempts**（否则几次重启就把额度烧光，事项被误判为需人工）。
func TestRunDue_CanceledDoesNotBurnAttempts(t *testing.T) {
	t.Parallel()
	m := New(Options{Store: NewMemStore(), Clock: func() time.Time { return time.Unix(1000, 0) }})
	it := m.Report(Item{Kind: KindBlobChunkMissing, Volume: "v", Path: "a/b.go", Retryable: true})
	execs := map[Kind]RetryFunc{
		KindBlobChunkMissing: func(context.Context, Item) error {
			return fmt.Errorf("读取源区间失败: %w", context.Canceled)
		},
	}
	res := m.RunDue(context.Background(), time.Unix(1000+3600, 0), execs)
	if res.Deferred != 1 || res.Failed != 0 {
		t.Fatalf("取消应计延后而非失败：%+v", res)
	}
	got, _ := m.Get(it.ID)
	if got.Attempts != 0 {
		t.Fatalf("不得累加 attempts（实际 %d）", got.Attempts)
	}
	if got.Status != StatusOpen && got.Status != StatusRetrying {
		t.Fatalf("应保持可重试状态，实际 %s", got.Status)
	}
}

// TestManager_Reopen 重新排队：needs_human ⇒ 可重试、attempts 归零、清空错误与解决信息。
// 场景：运维补齐自动修复能力后一键重排（旧做法是"先 resolve 再全量审计重报"，既绕又语义不实）。
func TestManager_Reopen(t *testing.T) {
	t.Parallel()
	clk := &fakeClock{now: time.Unix(1000, 0)}
	m := New(Options{Store: NewMemStore(), Clock: clk.Now})
	it := m.Report(Item{Kind: KindBlobChunkMissing, Volume: "v", Path: "a/b.bin", Retryable: false})
	if it.Status != StatusNeedsHuman {
		t.Fatalf("不可重试项应为 needs_human，实际 %s", it.Status)
	}
	if !m.Reopen(it.ID, true) { // force：清除「上报时记为不可重试」的过期标记
		t.Fatal("应成功重排")
	}
	got, _ := m.Get(it.ID)
	if got.Status != StatusOpen {
		t.Fatalf("重排后状态应为 open，实际 %s", got.Status)
	}
	if got.Attempts != 0 || got.LastError != "" || got.Resolution != "" || !got.ResolvedAt.IsZero() {
		t.Fatalf("重排必须清零额度/错误/解决信息：%+v", got)
	}
	if !got.NextRetryAt.After(clk.now) {
		t.Fatal("重排必须给出下次重试时刻（避免与当前 tick 竞争）")
	}
	if m.Reopen("不存在", true) {
		t.Fatal("不存在的事项应返回 false")
	}
}

// TestRunDue_PerItemTimeoutDoesNotStarveOthers 单条卡住不得吃掉整轮：
// 每条各自超时（判**失败**、计入 attempt），本轮其余事项照常执行。
// 真机 2026-12-08：一条网络超时把整轮拖到 45 分钟，25 条要跑十几小时。
func TestRunDue_PerItemTimeoutDoesNotStarveOthers(t *testing.T) {
	t.Parallel()
	clk := &fakeClock{now: time.Unix(1000, 0)}
	m := New(Options{Store: NewMemStore(), Clock: clk.Now, ItemTimeout: 30 * time.Millisecond})
	for i := range 3 {
		m.Report(Item{Kind: KindBlobChunkMissing, Volume: "v", Path: fmt.Sprintf("a/%d.bin", i), Retryable: true})
	}
	var ran int
	execs := map[Kind]RetryFunc{
		KindBlobChunkMissing: func(ctx context.Context, _ Item) error {
			ran++
			<-ctx.Done() // 模拟卡住：直到本条超时
			return fmt.Errorf("网络超时: %w", ctx.Err())
		},
	}
	start := time.Now()
	res := m.RunDue(context.Background(), time.Unix(1000+3600, 0), execs)
	elapsed := time.Since(start)
	if ran != 3 {
		t.Fatalf("三条都应被尝试（实际 %d）", ran)
	}
	// 单条超时按**真实失败**计（2026-12-08 修正：否则超时源会永久 open，永远不转人工）。
	if res.Failed != 3 || res.Deferred != 0 {
		t.Fatalf("单条超时应计失败：%+v", res)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("单条超时应各自生效（总耗时 %v）", elapsed)
	}
}

// TestNewIssueCenterWith_Tuning 零值 ⇒ 内建默认；显式值 ⇒ 生效（运维可调）。
// 教训（2026-12-08 真机）：一条卡住的执行器会把 tick 从 5 分钟拖到 45 分钟 ⇒ 节奏必须可调。
func TestNewIssueCenterWith_Tuning(t *testing.T) {
	t.Parallel()
	def := NewIssueCenter("")
	if got := def.Manager().opts.TickBudget; got != defaultTickBudget {
		t.Fatalf("默认 tick 预算应为 %d，实际 %d", defaultTickBudget, got)
	}
	if got := def.Manager().opts.ItemTimeout; got != defaultItemTimeout {
		t.Fatalf("默认单条超时应为 %v，实际 %v", defaultItemTimeout, got)
	}
	custom := NewIssueCenterWith("", Tuning{TickBudget: 3, ItemTimeout: 30 * time.Second, MaxAttempts: 2})
	if custom.Manager().opts.TickBudget != 3 || custom.Manager().opts.ItemTimeout != 30*time.Second {
		t.Fatalf("显式节奏未生效：%+v", custom.Manager().opts)
	}
	if custom.Manager().opts.MaxAttempts != 2 {
		t.Fatalf("显式 max attempts 未生效：%d", custom.Manager().opts.MaxAttempts)
	}
}

// TestRunDue_ItemTimeoutCountsAttempts 单条超时是**真实失败信号**（源站过慢/卡死）⇒
// 计入 attempt 并退避，达上限转人工；否则会与"进程关停"混淆，导致超时事项永久 open。
func TestRunDue_ItemTimeoutCountsAttempts(t *testing.T) {
	t.Parallel()
	clk := &fakeClock{now: time.Unix(1000, 0)}
	m := New(Options{Store: NewMemStore(), Clock: clk.Now, ItemTimeout: 20 * time.Millisecond, MaxAttempts: 1})
	it := m.Report(Item{Kind: KindBlobChunkMissing, Volume: "v", Path: "a/t.bin", Retryable: true})
	execs := map[Kind]RetryFunc{
		KindBlobChunkMissing: func(ctx context.Context, _ Item) error {
			<-ctx.Done()
			return fmt.Errorf("源站超时: %w", ctx.Err())
		},
	}
	res := m.RunDue(context.Background(), time.Unix(1000+3600, 0), execs)
	if res.Failed != 1 || res.Deferred != 0 {
		t.Fatalf("单条超时应计失败（不是延后）：%+v", res)
	}
	got, _ := m.Get(it.ID)
	if got.Attempts == 0 {
		t.Fatal("单条超时必须累加 attempts")
	}
	if got.Status != StatusNeedsHuman {
		t.Fatalf("达上限应转人工（实际 %s）", got.Status)
	}
	if !strings.Contains(got.LastError, "item_timeout") {
		t.Fatalf("错误应说明是单条超时：%q", got.LastError)
	}
}

// TestRunDue_OuterCancelStillDefers 外层 ctx 取消（进程关停）仍只延后、不烧额度。
func TestRunDue_OuterCancelStillDefers(t *testing.T) {
	t.Parallel()
	clk := &fakeClock{now: time.Unix(1000, 0)}
	m := New(Options{Store: NewMemStore(), Clock: clk.Now, ItemTimeout: time.Minute})
	it := m.Report(Item{Kind: KindBlobChunkMissing, Volume: "v", Path: "a/o.bin", Retryable: true})
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // 模拟关停
	m.RunDue(ctx, time.Unix(1000+3600, 0), map[Kind]RetryFunc{
		KindBlobChunkMissing: func(ctx context.Context, _ Item) error { return fmt.Errorf("x: %w", ctx.Err()) },
	})
	got, _ := m.Get(it.ID)
	if got.Attempts != 0 {
		t.Fatalf("关停取消不得累加额度（实际 %d）", got.Attempts)
	}
}

// TestCenter_ResolveIssue_ClosesExistingItem 锁定 Center.ResolveIssue 的生产路径语义：
// 已存在的事项被闭环（返回 true），不存在的返回 false（幂等无害）。
func TestCenter_ResolveIssue_ClosesExistingItem(t *testing.T) {
	t.Parallel()
	c := NewIssueCenter("")
	mgr := c.Manager()
	if mgr == nil {
		t.Fatal("Center 必须提供 Manager")
	}
	mgr.Report(Item{Kind: KindBlobStrayMeta, Volume: "v1", Path: "(volume)/stray_meta", Detail: "detail"})
	id := ItemID(KindBlobStrayMeta, "v1", "(volume)/stray_meta")
	if !c.ResolveIssue(id, "审计复核：已无索引外 meta") {
		t.Fatalf("存在的事项必须被闭环（id=%s）", id)
	}
	// 重复闭环是幂等的（仍返回 true，语义是"最终是该状态"）；不存在才返回 false。
	if !c.ResolveIssue(id, "重复闭环") {
		t.Fatal("重复闭环应幂等返回 true")
	}
	if c.ResolveIssue(ItemID(KindBlobStrayMeta, "v1", "never-existed"), "x") {
		t.Fatal("不存在的事项 ⇒ false")
	}
}
