// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package histogram

import (
	"math/rand"
	"testing"
	"time"
)

// 本测试原在 pkg/server/metrics（`durationHistogram`），2026-12-09 与
// pkg/volume/cache 的 `latencyHistogram` 收敛为本包后**随实现一起迁移**：
// 它是这套桶语义（Prometheus le 累计）的唯一锁。

func TestBuckets_ObserveBoundary(t *testing.T) {
	t.Parallel()

	h := New([]int64{
		int64(5 * time.Millisecond), int64(10 * time.Millisecond), int64(25 * time.Millisecond),
	})
	h.Observe(int64(5 * time.Millisecond))                 // 恰在边界（<= 归首桶）
	h.Observe(int64(5*time.Millisecond + time.Nanosecond)) // 越首桶 → 第二桶
	h.Observe(0)                                           // 非正防御性落首桶
	h.Observe(int64(-time.Nanosecond))                     // 负时长落首桶

	buckets, _, count := h.Snapshot()
	want := []int64{3, 4, 4, 4} // Prometheus 累计：首桶 3（含非正/负），第二桶起累计 4，+Inf 桶 4
	for i := range want {
		if i >= len(buckets) || buckets[i] != want[i] {
			t.Fatalf("buckets = %v, want %v", buckets, want)
		}
	}
	if count != 4 {
		t.Fatalf("count = %d, want 4", count)
	}
}

func TestBuckets_CumulativeInvariant(t *testing.T) {
	t.Parallel()

	th := make([]int64, 0, 8)
	for _, d := range []time.Duration{
		5 * time.Millisecond, 10 * time.Millisecond, 25 * time.Millisecond,
		50 * time.Millisecond, 100 * time.Millisecond, 250 * time.Millisecond,
		500 * time.Millisecond, time.Second,
	} {
		th = append(th, int64(d))
	}
	h := New(th)
	rng := rand.New(rand.NewSource(42))
	const n = 1000
	var sum int64
	for range n {
		v := rng.Int63n(int64(2 * time.Second))
		h.Observe(v)
		sum += v
	}

	buckets, sumNanos, count := h.Snapshot()
	for i := 1; i < len(buckets); i++ {
		if buckets[i] < buckets[i-1] {
			t.Fatalf("累计不变量破坏：buckets[%d]=%d < buckets[%d]=%d", i, buckets[i], i-1, buckets[i-1])
		}
	}
	if count != n || sumNanos != sum {
		t.Fatalf("count/sum = %d/%d，want %d/%d", count, sumNanos, n, sum)
	}
	if buckets[len(buckets)-1] != n {
		t.Fatalf("+Inf 桶必须等于样本数，got %d", buckets[len(buckets)-1])
	}
}

func TestBuckets_OverflowAndNil(t *testing.T) {
	t.Parallel()

	h := New([]int64{int64(time.Second)})
	h.Observe(int64(10 * time.Second)) // 超最大桶（1s）→ +Inf 桶
	h.Observe(int64(time.Hour))        // 超长时长同样落 +Inf，不丢计
	buckets, _, count := h.Snapshot()
	if len(buckets) != 2 || buckets[1] != 2 || count != 2 {
		t.Fatalf("buckets=%v count=%d，want [0 2]/2", buckets, count)
	}

	// nil 接收者必须安全（调用方大量用「未装配 ⇒ nil 直方图」表达关闭）。
	var nilH *Buckets
	nilH.Observe(1)
	if b, sum, c := nilH.Snapshot(); b != nil || sum != 0 || c != 0 {
		t.Fatalf("nil 直方图必须返回零值，got %v/%d/%d", b, sum, c)
	}
}

// TestBuckets_BoundsCopied 钉住「构造后外部改切片不影响直方图」：
// 边界来自调用方的包级变量（如 cache 的 HitLatencyNanosThresholds），
// 共享同一底层数组会让一次意外写入静默改变所有实例的桶定义。
func TestBuckets_BoundsCopied(t *testing.T) {
	t.Parallel()

	bounds := []int64{10, 20}
	h := New(bounds)
	bounds[0] = 99
	if got := h.Bounds(); got[0] != 10 {
		t.Fatalf("New 未拷贝 bounds：%v", got)
	}
	got := h.Bounds()
	got[0] = 77
	if again := h.Bounds(); again[0] != 10 {
		t.Fatalf("Bounds 返回值与内部共享底层数组：%v", again)
	}
}
