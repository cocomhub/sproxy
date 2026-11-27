// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache_test

import (
	"errors"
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
		{Index: 0, Root: "/a", MaxBytes: 0, Available: 50},
		{Index: 1, Root: "/b", MaxBytes: 0, Available: 500},
	}, cache.SelectorOptions{Watermark: 0.9})
	if st, err := sel.Pick(100); err != nil || st.Index != 1 {
		t.Fatalf("超过盘 0 可用空间应落到盘 1: st=%+v err=%v", st, err)
	}
	if st, err := sel.Pick(10); err != nil || st.Index != 1 {
		t.Fatalf("应选可用最多的盘 1: st=%+v err=%v", st, err)
	}

	// 边界：require size+reserve <= Available。
	only := cache.NewSelector([]cache.Storage{
		{Index: 0, Root: "/a", MaxBytes: 0, Available: 50},
	}, cache.SelectorOptions{Watermark: 0.9, ReserveMin: 5})
	if _, err := only.Pick(46); !errors.Is(err, cache.ErrNoStorage) {
		t.Fatalf("46+5 > 50 应拒绝: err=%v", err)
	}
	if st, err := only.Pick(45); err != nil || st.Index != 0 {
		t.Fatalf("45+5 <= 50 应接受: st=%+v err=%v", st, err)
	}
}

// TestSelector_DynamicUnlimitedWithoutAvailable 锁定动态盘且未探测到可用空间时
// 视为不限；并列时按索引最小者取（结果确定性）。
func TestSelector_DynamicUnlimitedWithoutAvailable(t *testing.T) {
	t.Parallel()
	sel := cache.NewSelector([]cache.Storage{
		{Index: 2, Root: "/c", MaxBytes: 0},
		{Index: 0, Root: "/a", MaxBytes: 0},
	}, cache.SelectorOptions{Watermark: 0.9})
	st, err := sel.Pick(1 << 40)
	if err != nil || st.Index != 0 {
		t.Fatalf("未探测可用空间应视为不限并取索引最小者: st=%+v err=%v", st, err)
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

// TestSelector_Concurrent 在 -race 下运行，锁定 Pick/Bind/Affinity/MarkUnavailable
// 并发调用无数据竞争。
func TestSelector_Concurrent(t *testing.T) {
	t.Parallel()
	sel := cache.NewSelector([]cache.Storage{
		{Index: 0, Root: "/a", MaxBytes: 1 << 20, Used: 1 << 10},
		{Index: 1, Root: "/b", MaxBytes: 1 << 20, Used: 2 << 10},
		{Index: 2, Root: "/c", MaxBytes: 0, Available: 1 << 20},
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
			}
		}(w)
	}
	wg.Wait()
}
