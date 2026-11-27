// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache_test

import (
	"errors"
	"math"
	"sync"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// TestSelector_PicksMostAvailableAboveWatermark 锁定「超水位的盘不参与分配」：
// 盘 0 已用 90/100（水位 0.9），再放 10 会到 100 > 90，必须被跳过；
// 因而选中的是盘 1。
func TestSelector_PicksMostAvailableAboveWatermark(t *testing.T) {
	t.Parallel()
	sel := cache.NewSelector([]cache.Storage{
		{Index: 0, Root: "/a", MaxBytes: 100, Used: 90}, // 90% 超水位
		{Index: 1, Root: "/b", MaxBytes: 100, Used: 10},
	}, cache.SelectorOptions{Watermark: 0.9, ReserveMin: 0})
	st, err := sel.Pick(10)
	if err != nil || st.Index != 1 {
		t.Fatalf("st=%+v err=%v", st, err)
	}
}

// TestSelector_AffinityWins 锁定文件亲和：已绑定的文件即使别的盘更空，
// Affinity 也返回首次绑定的盘。
func TestSelector_AffinityWins(t *testing.T) {
	t.Parallel()
	sel := cache.NewSelector([]cache.Storage{
		{Index: 0, Root: "/a", MaxBytes: 100, Used: 10},
		{Index: 1, Root: "/b", MaxBytes: 100, Used: 10},
	}, cache.SelectorOptions{Watermark: 0.9})
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	if err := sel.Bind(ref, 1); err != nil {
		t.Fatal(err)
	}
	if st, ok := sel.Affinity(ref); !ok || st.Index != 1 {
		t.Fatal("affinity lost")
	}
}

// TestSelector_PicksLargestRemaining 锁定「取剩余最多者」（两盘都满足水位时）。
func TestSelector_PicksLargestRemaining(t *testing.T) {
	t.Parallel()
	sel := cache.NewSelector([]cache.Storage{
		{Index: 0, Root: "/a", MaxBytes: 100, Used: 10}, // 剩余 80
		{Index: 1, Root: "/b", MaxBytes: 100, Used: 50}, // 剩余 40
	}, cache.SelectorOptions{Watermark: 0.9})
	st, err := sel.Pick(10)
	if err != nil || st.Index != 0 {
		t.Fatalf("st=%+v err=%v", st, err)
	}
	if st.Root != "/a" || st.Used != 10 || st.MaxBytes != 100 {
		t.Fatalf("返回的盘信息不完整: %+v", st)
	}
}

// TestSelector_SkipsUnavailable 锁定不可用盘被移出候选，恢复标记后重新参与。
func TestSelector_SkipsUnavailable(t *testing.T) {
	t.Parallel()
	sel := cache.NewSelector([]cache.Storage{
		{Index: 0, Root: "/a", MaxBytes: 100, Used: 10}, // 更空
		{Index: 1, Root: "/b", MaxBytes: 100, Used: 50},
	}, cache.SelectorOptions{Watermark: 0.9})
	sel.MarkUnavailable(0, true)
	if st, err := sel.Pick(10); err != nil || st.Index != 1 {
		t.Fatalf("不可用盘仍被选中: st=%+v err=%v", st, err)
	}
	sel.MarkUnavailable(0, false)
	if st, err := sel.Pick(10); err != nil || st.Index != 0 {
		t.Fatalf("恢复后应重新选中盘 0: st=%+v err=%v", st, err)
	}
	// 未知索引不得 panic（无操作）。
	sel.MarkUnavailable(99, true)
	sel.MarkUnavailable(-1, true)
}

// TestSelector_WatermarkRejectsAboveLimit 锁定水位比例本身参与判定（而不只是「取剩余
// 最多」的排序）：单盘 Used=90/100、水位 0.9 时再放 1 字节就越过 90 的上限。
func TestSelector_WatermarkRejectsAboveLimit(t *testing.T) {
	t.Parallel()
	sel := cache.NewSelector([]cache.Storage{
		{Index: 0, Root: "/a", MaxBytes: 100, Used: 90},
	}, cache.SelectorOptions{Watermark: 0.9})
	if _, err := sel.Pick(1); !errors.Is(err, cache.ErrNoStorage) {
		t.Fatalf("90+1 越过水位 0.9*100: err=%v", err)
	}
}

// TestSelector_ReserveMinBlocks 锁定 reserve_min 参与判定：盘 0 放 10+5 会越过水位，
// 只能落到盘 1。
func TestSelector_ReserveMinBlocks(t *testing.T) {
	t.Parallel()
	sel := cache.NewSelector([]cache.Storage{
		{Index: 0, Root: "/a", MaxBytes: 100, Used: 80}, // 80+10+5 > 90
		{Index: 1, Root: "/b", MaxBytes: 100, Used: 50}, // 50+10+5 <= 90
	}, cache.SelectorOptions{Watermark: 0.9, ReserveMin: 5})
	st, err := sel.Pick(10)
	if err != nil || st.Index != 1 {
		t.Fatalf("st=%+v err=%v", st, err)
	}

	// 单盘边界：80+10=90 恰好到水位，但加上 reserve 5 后越界，必须拒绝。
	only := cache.NewSelector([]cache.Storage{
		{Index: 0, Root: "/a", MaxBytes: 100, Used: 80},
	}, cache.SelectorOptions{Watermark: 0.9, ReserveMin: 5})
	if _, err := only.Pick(10); !errors.Is(err, cache.ErrNoStorage) {
		t.Fatalf("80+10+5 > 90 应拒绝: err=%v", err)
	}
}

// TestSelector_NoEligibleStorage 锁定无候选时返回可识别的哨兵错误。
func TestSelector_NoEligibleStorage(t *testing.T) {
	t.Parallel()
	sel := cache.NewSelector([]cache.Storage{
		{Index: 0, Root: "/a", MaxBytes: 100, Used: 99},
	}, cache.SelectorOptions{Watermark: 0.9})
	st, err := sel.Pick(10)
	if !errors.Is(err, cache.ErrNoStorage) {
		t.Fatalf("err=%v，期望 ErrNoStorage", err)
	}
	if st != nil {
		t.Fatalf("失败时不得返回盘: %+v", st)
	}
}

// TestSelector_AllUnavailable 锁定全部盘不可用时同样返回 ErrNoStorage。
func TestSelector_AllUnavailable(t *testing.T) {
	t.Parallel()
	sel := cache.NewSelector([]cache.Storage{
		{Index: 0, Root: "/a", MaxBytes: 100},
		{Index: 1, Root: "/b", MaxBytes: 100},
	}, cache.SelectorOptions{Watermark: 0.9})
	sel.MarkUnavailable(0, true)
	sel.MarkUnavailable(1, true)
	if _, err := sel.Pick(1); !errors.Is(err, cache.ErrNoStorage) {
		t.Fatalf("err=%v，期望 ErrNoStorage", err)
	}
}

// TestSelector_DynamicUsesAvailable 锁定动态盘（MaxBytes<=0）：以 Available 作为
// 实际可用空间，先取可用最多者，且 size+reserve 不得超过它。
func TestSelector_DynamicUsesAvailable(t *testing.T) {
	t.Parallel()
	sel := cache.NewSelector([]cache.Storage{
		{Index: 0, Root: "/a", MaxBytes: 0, Available: 50, AvailableKnown: true},
		{Index: 1, Root: "/b", MaxBytes: 0, Available: 500, AvailableKnown: true},
	}, cache.SelectorOptions{Watermark: 0.9})
	if st, err := sel.Pick(100); err != nil || st.Index != 1 {
		t.Fatalf("超过盘 0 可用空间应落到盘 1: st=%+v err=%v", st, err)
	}
	if st, err := sel.Pick(10); err != nil || st.Index != 1 {
		t.Fatalf("应选可用最多的盘 1: st=%+v err=%v", st, err)
	}

	// 边界：require size+reserve <= Available。
	only := cache.NewSelector([]cache.Storage{
		{Index: 0, Root: "/a", MaxBytes: 0, Available: 50, AvailableKnown: true},
	}, cache.SelectorOptions{Watermark: 0.9, ReserveMin: 5})
	if _, err := only.Pick(46); !errors.Is(err, cache.ErrNoStorage) {
		t.Fatalf("46+5 > 50 应拒绝: err=%v", err)
	}
	if st, err := only.Pick(45); err != nil || st.Index != 0 {
		t.Fatalf("45+5 <= 50 应接受: st=%+v err=%v", st, err)
	}
}

// TestSelector_DynamicUnlimitedWithoutAvailable 锁定未探测容量的盘仍可作为候选
// （不预检空间，交给真实写入兜底）；并列时按索引最小者取（结果确定性）。
func TestSelector_DynamicUnlimitedWithoutAvailable(t *testing.T) {
	t.Parallel()
	sel := cache.NewSelector([]cache.Storage{
		{Index: 2, Root: "/c", MaxBytes: 0},
		{Index: 0, Root: "/a", MaxBytes: 0},
	}, cache.SelectorOptions{Watermark: 0.9})
	st, err := sel.Pick(1 << 40)
	if err != nil || st.Index != 0 {
		t.Fatalf("未探测可用空间仍可作为候选并取索引最小者: st=%+v err=%v", st, err)
	}
}

// TestSelector_WatermarkAboveOneClamped 锁定 watermark>1 时按 1 处理，
// 绝不越过 MaxBytes 上限（MaxBytes 是物理容量上限）。
func TestSelector_WatermarkAboveOneClamped(t *testing.T) {
	t.Parallel()
	sel := cache.NewSelector([]cache.Storage{
		{Index: 0, Root: "/a", MaxBytes: 100, Used: 100},
	}, cache.SelectorOptions{Watermark: 2.0})
	if _, err := sel.Pick(1); !errors.Is(err, cache.ErrNoStorage) {
		t.Fatalf("watermark 超 1 不得越过 MaxBytes: err=%v", err)
	}
}

// TestSelector_ZeroWatermarkDisablesCaching 锁定 watermark<=0 时任何盘都不满足
// （fail-closed：本次不缓存，调用方直连远端）。
func TestSelector_ZeroWatermarkDisablesCaching(t *testing.T) {
	t.Parallel()
	sel := cache.NewSelector([]cache.Storage{
		{Index: 0, Root: "/a", MaxBytes: 100},
	}, cache.SelectorOptions{Watermark: 0})
	if _, err := sel.Pick(1); !errors.Is(err, cache.ErrNoStorage) {
		t.Fatalf("watermark=0 应禁用缓存: err=%v", err)
	}
}

// TestSelector_PickReturnsCopy 锁定 Pick 返回副本：调用方修改返回对象
// 不得污染选盘器的内部状态（并发下也避免与 MarkUnavailable 竞争同一内存）。
func TestSelector_PickReturnsCopy(t *testing.T) {
	t.Parallel()
	sel := cache.NewSelector([]cache.Storage{
		{Index: 0, Root: "/a", MaxBytes: 100, Used: 10},
	}, cache.SelectorOptions{Watermark: 0.9})
	first, err := sel.Pick(1)
	if err != nil {
		t.Fatal(err)
	}
	first.Used = 900
	first.Unavailable = true
	second, err := sel.Pick(1)
	if err != nil {
		t.Fatalf("内部状态被返回对象污染: %v", err)
	}
	if second.Used != 10 || second.Unavailable {
		t.Fatalf("内部状态被返回对象污染: %+v", second)
	}
}

// TestSelector_BindUnknownStorageErrors 锁定绑定未知盘报错且不产生亲和。
func TestSelector_BindUnknownStorageErrors(t *testing.T) {
	t.Parallel()
	sel := cache.NewSelector([]cache.Storage{
		{Index: 0, Root: "/a", MaxBytes: 100},
		{Index: 1, Root: "/b", MaxBytes: 100},
	}, cache.SelectorOptions{Watermark: 0.9})
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	for _, idx := range []int{-1, 5} {
		if err := sel.Bind(ref, idx); err == nil {
			t.Fatalf("Bind 到不存在的盘 %d 应报错", idx)
		}
	}
	if _, ok := sel.Affinity(ref); ok {
		t.Fatal("失败的 Bind 不得产生亲和")
	}
}

// TestSelector_BindFirstWins 锁定「首次绑定优先」：重复 Bind 不改变已有亲和，
// 保证同一文件不会在盘之间漂移（成组淘汰的前提）。
func TestSelector_BindFirstWins(t *testing.T) {
	t.Parallel()
	sel := cache.NewSelector([]cache.Storage{
		{Index: 0, Root: "/a", MaxBytes: 100},
		{Index: 1, Root: "/b", MaxBytes: 100},
	}, cache.SelectorOptions{Watermark: 0.9})
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	if err := sel.Bind(ref, 0); err != nil {
		t.Fatal(err)
	}
	if err := sel.Bind(ref, 1); err != nil {
		t.Fatal(err)
	}
	if st, ok := sel.Affinity(ref); !ok || st.Index != 0 {
		t.Fatalf("首次绑定应保持不变: st=%+v ok=%v", st, ok)
	}
}

// TestSelector_AffinityIgnoresPart 锁定亲和键是 (Owner,Volume,Path)：部分条目与
// 完整条目共享同一块盘（成组淘汰/成组失效依赖此点）。
func TestSelector_AffinityIgnoresPart(t *testing.T) {
	t.Parallel()
	sel := cache.NewSelector([]cache.Storage{
		{Index: 0, Root: "/a", MaxBytes: 100},
		{Index: 1, Root: "/b", MaxBytes: 100},
	}, cache.SelectorOptions{Watermark: 0.9})
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	if err := sel.Bind(ref, 1); err != nil {
		t.Fatal(err)
	}
	part := ref
	part.Part = &cache.Part{Window: 0, Off: 0, End: 4 << 20}
	if st, ok := sel.Affinity(part); !ok || st.Index != 1 {
		t.Fatalf("部分条目应共享完整条目的亲和: st=%+v ok=%v", st, ok)
	}
	// 用部分条目做首次绑定，同样落在文件级亲和的既有绑定上。
	if err := sel.Bind(part, 0); err != nil {
		t.Fatal(err)
	}
	if st, _ := sel.Affinity(ref); st.Index != 1 {
		t.Fatalf("部分条目的 Bind 不得改写文件亲和: %+v", st)
	}
}

// TestSelector_AffinityUnavailableStillReturned 锁定盘不可用后亲和仍返回该盘
// （带 Unavailable 标记），供上层失效存量条目并等待复查恢复。
func TestSelector_AffinityUnavailableStillReturned(t *testing.T) {
	t.Parallel()
	sel := cache.NewSelector([]cache.Storage{
		{Index: 0, Root: "/a", MaxBytes: 100},
		{Index: 1, Root: "/b", MaxBytes: 100},
	}, cache.SelectorOptions{Watermark: 0.9})
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	if err := sel.Bind(ref, 1); err != nil {
		t.Fatal(err)
	}
	sel.MarkUnavailable(1, true)
	st, ok := sel.Affinity(ref)
	if !ok || st.Index != 1 || !st.Unavailable {
		t.Fatalf("不可用盘的亲和应仍返回且带标记: st=%+v ok=%v", st, ok)
	}
	if picked, err := sel.Pick(1); err != nil || picked.Index != 0 {
		t.Fatalf("Pick 不得选中不可用盘: st=%+v err=%v", picked, err)
	}
}

// TestSelector_SetUsageChangesPick 锁定运行期用量更新（I1）：SetUsage 抬高盘 0 的
// 已用字节后，Pick 必须改选盘 1；若 SetUsage 不真正写回用量，本用例红。
func TestSelector_SetUsageChangesPick(t *testing.T) {
	t.Parallel()
	sel := cache.NewSelector([]cache.Storage{
		{Index: 0, Root: "/a", MaxBytes: 100, Used: 10},
		{Index: 1, Root: "/b", MaxBytes: 100, Used: 50},
	}, cache.SelectorOptions{Watermark: 0.9})
	if st, err := sel.Pick(10); err != nil || st.Index != 0 {
		t.Fatalf("初始应选剩余最多的盘 0: st=%+v err=%v", st, err)
	}
	if err := sel.SetUsage(0, 90, -1); err != nil {
		t.Fatal(err)
	}
	if st, err := sel.Pick(10); err != nil || st.Index != 1 {
		t.Fatalf("SetUsage 后应改选盘 1: st=%+v err=%v", st, err)
	}
}

// TestSelector_SetUsageUpdatesAvailable 锁定动态盘可用空间的运行期更新，以及
// 「负值 = 未探测」约定：未知时不再预检，回落为候选。
func TestSelector_SetUsageUpdatesAvailable(t *testing.T) {
	t.Parallel()
	sel := cache.NewSelector([]cache.Storage{
		{Index: 0, Root: "/a", MaxBytes: 0, Available: 10, AvailableKnown: true},
	}, cache.SelectorOptions{Watermark: 0.9})
	if _, err := sel.Pick(5); err != nil {
		t.Fatal(err)
	}
	if err := sel.SetUsage(0, 0, 3); err != nil {
		t.Fatal(err)
	}
	if _, err := sel.Pick(5); !errors.Is(err, cache.ErrNoStorage) {
		t.Fatalf("可用空间缩到 3 后应拒绝 5: err=%v", err)
	}
	if err := sel.SetUsage(0, 0, -1); err != nil {
		t.Fatal(err)
	}
	if st, err := sel.Pick(5); err != nil || st.Index != 0 {
		t.Fatalf("未知可用空间应回落为候选: st=%+v err=%v", st, err)
	}
}

// TestSelector_SetUsageRejectsBadInput 锁定 SetUsage 的输入校验：未知索引 / 负 used
// 报错且不修改该盘。
func TestSelector_SetUsageRejectsBadInput(t *testing.T) {
	t.Parallel()
	sel := cache.NewSelector([]cache.Storage{
		{Index: 0, Root: "/a", MaxBytes: 100, Used: 10},
	}, cache.SelectorOptions{Watermark: 0.9})
	if err := sel.SetUsage(7, 0, 0); err == nil {
		t.Fatal("未知索引应报错")
	}
	if err := sel.SetUsage(0, -1, 0); err == nil {
		t.Fatal("负 used 应报错")
	}
	if st, err := sel.Pick(1); err != nil || st.Used != 10 {
		t.Fatalf("失败的 SetUsage 不得修改用量: st=%+v err=%v", st, err)
	}
}

// TestSelector_UnknownCapacityRanksLast 锁定 I2：未探测容量的动态盘不参与「剩余最多」
// 比较、排在任何已知可用盘之后；只有已知盘都不满足时才作为候选；「已知为 0」与
// 「未探测」必须区分。
func TestSelector_UnknownCapacityRanksLast(t *testing.T) {
	t.Parallel()
	// 已探测固定盘 vs 未探测动态盘：优先固定盘（未探测不再以 MaxInt64 恒胜）。
	sel := cache.NewSelector([]cache.Storage{
		{Index: 0, Root: "/a", MaxBytes: 100, Used: 10}, // 剩余 80
		{Index: 1, Root: "/b", MaxBytes: 0},             // 未探测
	}, cache.SelectorOptions{Watermark: 0.9})
	if st, err := sel.Pick(10); err != nil || st.Index != 0 {
		t.Fatalf("应优先已知容量的固定盘: st=%+v err=%v", st, err)
	}

	// 已探测动态盘正常参与剩余比较：500 > 80 ⇒ 选动态盘。
	known := cache.NewSelector([]cache.Storage{
		{Index: 0, Root: "/a", MaxBytes: 100, Used: 10},
		{Index: 1, Root: "/b", MaxBytes: 0, Available: 500, AvailableKnown: true},
	}, cache.SelectorOptions{Watermark: 0.9})
	if st, err := known.Pick(10); err != nil || st.Index != 1 {
		t.Fatalf("已知动态盘应参与剩余比较: st=%+v err=%v", st, err)
	}

	// 已知盘都放不下时才回落到未探测盘；已知为 0 的盘不等于未探测。
	fallback := cache.NewSelector([]cache.Storage{
		{Index: 0, Root: "/a", MaxBytes: 100, Used: 99},
		{Index: 1, Root: "/b", MaxBytes: 0, Available: 0, AvailableKnown: true},
		{Index: 2, Root: "/c", MaxBytes: 0},
	}, cache.SelectorOptions{Watermark: 0.9})
	if st, err := fallback.Pick(10); err != nil || st.Index != 2 {
		t.Fatalf("应回落到未探测盘 2: st=%+v err=%v", st, err)
	}

	// 只有已知为 0 的动态盘：拒绝（未探测与已知 0 必须区分）。
	zero := cache.NewSelector([]cache.Storage{
		{Index: 0, Root: "/a", MaxBytes: 0, Available: 0, AvailableKnown: true},
	}, cache.SelectorOptions{Watermark: 0.9})
	if _, err := zero.Pick(1); !errors.Is(err, cache.ErrNoStorage) {
		t.Fatalf("已知 0 可用空间应拒绝: err=%v", err)
	}
}

// TestSelector_OverflowBoundary 锁定 M1：接近 int64 上限时比较不得因
// size+ReserveMin / Used+need 回绕而误接受。
func TestSelector_OverflowBoundary(t *testing.T) {
	t.Parallel()
	sel := cache.NewSelector([]cache.Storage{
		{Index: 0, Root: "/a", MaxBytes: math.MaxInt64, Used: math.MaxInt64 - 10},
	}, cache.SelectorOptions{Watermark: 1})
	if _, err := sel.Pick(11); !errors.Is(err, cache.ErrNoStorage) {
		t.Fatalf("只剩 10 字节时 11 字节应拒绝: err=%v", err)
	}
	if st, err := sel.Pick(10); err != nil || st.Index != 0 {
		t.Fatalf("恰好 10 字节应接受: st=%+v err=%v", st, err)
	}

	withReserve := cache.NewSelector([]cache.Storage{
		{Index: 0, Root: "/a", MaxBytes: math.MaxInt64},
	}, cache.SelectorOptions{Watermark: 1, ReserveMin: 5})
	if _, err := withReserve.Pick(math.MaxInt64 - 4); !errors.Is(err, cache.ErrNoStorage) {
		t.Fatalf("size+reserve 越界应拒绝: err=%v", err)
	}
	if st, err := withReserve.Pick(math.MaxInt64 - 5); err != nil || st.Index != 0 {
		t.Fatalf("size+reserve 恰好到上限应接受: st=%+v err=%v", st, err)
	}
}

// TestSelector_NegativeSize 锁定 M2：负 size 返回明确哨兵错误，而不是静默按 0 处理。
func TestSelector_NegativeSize(t *testing.T) {
	t.Parallel()
	sel := cache.NewSelector([]cache.Storage{
		{Index: 0, Root: "/a", MaxBytes: 100},
	}, cache.SelectorOptions{Watermark: 0.9})
	st, err := sel.Pick(-1)
	if !errors.Is(err, cache.ErrInvalidSize) || st != nil {
		t.Fatalf("负 size 应返回 ErrInvalidSize 且不选盘: st=%+v err=%v", st, err)
	}
}

// TestSelector_DuplicateIndexFirstWins 锁定 M3：重复 Index 时 NewSelector 按首次出现
// 建立规范映射，Pick / MarkUnavailable / Affinity 三者统一。
func TestSelector_DuplicateIndexFirstWins(t *testing.T) {
	t.Parallel()
	sel := cache.NewSelector([]cache.Storage{
		{Index: 0, Root: "/a", MaxBytes: 100, Used: 10},   // 规范位置（首次出现）
		{Index: 0, Root: "/dup", MaxBytes: 100, Used: 50}, // 重复项，应被忽略
		{Index: 1, Root: "/b", MaxBytes: 100, Used: 80},
	}, cache.SelectorOptions{Watermark: 0.9})
	if st, err := sel.Pick(1); err != nil || st.Index != 0 || st.Root != "/a" || st.Used != 10 {
		t.Fatalf("重复 Index 应只认首次出现者: st=%+v err=%v", st, err)
	}
	sel.MarkUnavailable(0, true)
	if st, err := sel.Pick(1); err != nil || st.Index != 1 {
		t.Fatalf("标记不可用后重复项不得再被选中: st=%+v err=%v", st, err)
	}
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	if err := sel.Bind(ref, 0); err != nil {
		t.Fatal(err)
	}
	if st, ok := sel.Affinity(ref); !ok || st.Root != "/a" || st.Used != 10 {
		t.Fatalf("Affinity 应与 Pick 使用同一规范位置: st=%+v ok=%v", st, ok)
	}
}

// TestSelector_NonFiniteWatermark 锁定 M5：NaN/Inf 水位在 selector 内 fail-closed。
func TestSelector_NonFiniteWatermark(t *testing.T) {
	t.Parallel()
	for _, wm := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		sel := cache.NewSelector([]cache.Storage{
			{Index: 0, Root: "/a", MaxBytes: 100},
		}, cache.SelectorOptions{Watermark: wm})
		if _, err := sel.Pick(1); !errors.Is(err, cache.ErrNoStorage) {
			t.Errorf("watermark=%v 应 fail-closed: err=%v", wm, err)
		}
	}
}

// TestSelector_Concurrent 在 -race 下运行，锁定 Pick/Bind/Affinity/MarkUnavailable/
// SetUsage 并发调用无数据竞争。
func TestSelector_Concurrent(t *testing.T) {
	t.Parallel()
	sel := cache.NewSelector([]cache.Storage{
		{Index: 0, Root: "/a", MaxBytes: 1 << 20, Used: 1 << 10},
		{Index: 1, Root: "/b", MaxBytes: 1 << 20, Used: 2 << 10},
		{Index: 2, Root: "/c", MaxBytes: 0, Available: 1 << 20, AvailableKnown: true},
	}, cache.SelectorOptions{Watermark: 0.9, ReserveMin: 64})
	refs := []cache.EntryRef{
		{Owner: "o", Volume: "v", Path: "o/user/a"},
		{Owner: "o", Volume: "v", Path: "o/user/b"},
		{Owner: "p", Volume: "v", Path: "p/user/c"},
	}
	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				ref := refs[(w+i)%len(refs)]
				if _, err := sel.Pick(1 << 10); err != nil && !errors.Is(err, cache.ErrNoStorage) {
					t.Errorf("Pick: %v", err)
					return
				}
				if err := sel.Bind(ref, i%3); err != nil {
					t.Errorf("Bind: %v", err)
					return
				}
				_, _ = sel.Affinity(ref)
				sel.MarkUnavailable(i%3, i%2 == 0)
				if err := sel.SetUsage(i%3, int64(i)<<10, int64(i)<<12); err != nil {
					t.Errorf("SetUsage: %v", err)
					return
				}
			}
		}(w)
	}
	wg.Wait()
}

// TestSelector_FreeAfter 锁定写入事务的硬预算口径：固定盘按水位内剩余额度、
// 动态盘按物理 Available 扣除预留与 reserve、容量未知的动态盘返回 0（只允许声明大小）。
func TestSelector_FreeAfter(t *testing.T) {
	t.Parallel()
	// 固定盘：水位 1，MaxBytes=100，Used=30（含本次预留 10）⇒ 还能再写 70。
	fixed := cache.NewSelector([]cache.Storage{{Index: 0, MaxBytes: 100, Used: 30}},
		cache.SelectorOptions{Watermark: 1})
	if got := fixed.FreeAfter(0, 10); got != 70 {
		t.Fatalf("fixed FreeAfter = %d, want 70", got)
	}
	// 水位 0.5：水位内上限 50，Used=30 ⇒ 20。
	half := cache.NewSelector([]cache.Storage{{Index: 0, MaxBytes: 100, Used: 30}},
		cache.SelectorOptions{Watermark: 0.5})
	if got := half.FreeAfter(0, 10); got != 20 {
		t.Fatalf("half FreeAfter = %d, want 20", got)
	}
	// 动态盘：Available=100，本次预留 20，reserve=5 ⇒ 75。
	dyn := cache.NewSelector([]cache.Storage{{Index: 1, MaxBytes: 0, Available: 100, AvailableKnown: true}},
		cache.SelectorOptions{Watermark: 1, ReserveMin: 5})
	if got := dyn.FreeAfter(1, 20); got != 75 {
		t.Fatalf("dynamic FreeAfter = %d, want 75", got)
	}
	// 容量未知的动态盘与未知索引 ⇒ 0（无可信上界）。
	unknown := cache.NewSelector([]cache.Storage{{Index: 2, MaxBytes: 0}}, cache.SelectorOptions{Watermark: 1})
	if got := unknown.FreeAfter(2, 0); got != 0 {
		t.Fatalf("unknown FreeAfter = %d, want 0", got)
	}
	if got := dyn.FreeAfter(9, 0); got != 0 {
		t.Fatalf("missing index FreeAfter = %d, want 0", got)
	}
	// 预留已超出剩余额度 ⇒ 下限 0（不得为负）。
	tight := cache.NewSelector([]cache.Storage{{Index: 0, MaxBytes: 10, Used: 10}}, cache.SelectorOptions{Watermark: 1})
	if got := tight.FreeAfter(0, 10); got != 0 {
		t.Fatalf("tight FreeAfter = %d, want 0", got)
	}
}
