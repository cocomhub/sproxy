// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// log_read_failure_throttle_test.go 钉住读失败日志的**有界去抖**（2026-12-05）。
// 背景：114 条 ERROR 全部指向同一个缺分块文件的每次重试 ⇒ ERROR 率被单一故障刷满。

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"
)

// TestReadFailureThrottle_WindowSuppressesRepeats 窗口内重复被抑制并累计数量。
func TestReadFailureThrottle_WindowSuppressesRepeats(t *testing.T) {
	t.Parallel()
	var th readFailureThrottle
	now := time.Unix(1000, 0)
	key := "f.avi|range_read"
	if ok, sup := th.log(key, now); !ok || sup != 0 {
		t.Fatalf("首次必须上报：ok=%v sup=%d", ok, sup)
	}
	for i := 0; i < 3; i++ {
		if ok, sup := th.log(key, now.Add(time.Second)); ok || sup != i+1 {
			t.Fatalf("窗口内第 %d 次应被抑制：ok=%v sup=%d", i+1, ok, sup)
		}
	}
	// 窗口过后：再次上报，并带出累计抑制数（信息不丢）。
	if ok, sup := th.log(key, now.Add(readFailureWindow+time.Second)); !ok || sup != 3 {
		t.Fatalf("窗口过后应上报并带出 suppressed=3：ok=%v sup=%d", ok, sup)
	}
}

// TestReadFailureClass_StableCategories 错误类别必须稳定（不把哈希/路径带进 key）。
func TestReadFailureClass_StableCategories(t *testing.T) {
	t.Parallel()
	cases := map[string]error{
		"range_read": errors.New("secretdata: 范围读取失败（无 parity 可恢复）: chunk AAA/BBB"),
		"chunk":      errors.New("分块缺失"),
		"verify":     errors.New("校验和不一致"),
		"timeout":    context.DeadlineExceeded,
		"other":      errors.New("disk on fire"),
	}
	for want, err := range cases {
		if got := readFailureClass(err); got != want {
			t.Fatalf("class(%v)=%q want %q", err, got, want)
		}
	}
}

// levelCounter 是记录各级别条数的 slog.Handler（只关心 Error/Debug 计数）。
type levelCounter struct {
	mu      sync.Mutex
	errors  int
	debugs  int
	lastErr []any
}

func (c *levelCounter) Enabled(context.Context, slog.Level) bool { return true }

func (c *levelCounter) Handle(_ context.Context, rec slog.Record) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case rec.Level >= slog.LevelError:
		c.errors++
		c.lastErr = c.lastErr[:0]
		rec.Attrs(func(a slog.Attr) bool { c.lastErr = append(c.lastErr, a.Key, a.Value.Any()); return true })
	case rec.Level == slog.LevelDebug:
		c.debugs++
	}
	return nil
}

func (c *levelCounter) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *levelCounter) WithGroup(string) slog.Handler      { return c }

func (c *levelCounter) counts() (int, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.errors, c.debugs
}

// newThrottleTestService 构造仅含 logger 的最小 Service（其余能力不参与本用例）。
func newThrottleTestService(c *levelCounter) *Service {
	lg := slog.New(c)
	return &Service{rt: runtime{loggerFn: func() *slog.Logger { return lg }}}
}

// TestLogReadFailureThrottled_SecondFailureIsDebug 同一 (文件, 类别) 的重复失败：
// 第一条 Error，第二条降 Debug（窗口内），错误信息不丢（带 throttled 标记）。
func TestLogReadFailureThrottled_SecondFailureIsDebug(t *testing.T) {
	t.Parallel()
	c := &levelCounter{}
	s := newThrottleTestService(c)
	err := errors.New("secretdata: 范围读取失败（无 parity 可恢复）: chunk AAA")
	s.logReadFailureThrottled("f.avi", "baidu", err)
	s.logReadFailureThrottled("f.avi", "baidu", err)
	if e, d := c.counts(); e != 1 || d != 1 {
		t.Fatalf("应 1 Error + 1 Debug，实际 error=%d debug=%d", e, d)
	}
}

// TestLogReadFailureThrottled_CancelNotCounted 客户端取消 ⇒ 只打 Debug，且**不占用窗口**
// （随后同一文件的真实故障仍必须上报 Error）。
func TestLogReadFailureThrottled_CancelNotCounted(t *testing.T) {
	t.Parallel()
	c := &levelCounter{}
	s := newThrottleTestService(c)
	s.logReadFailureThrottled("f.avi", "baidu", context.Canceled)
	if e, d := c.counts(); e != 0 || d != 1 {
		t.Fatalf("取消应只 Debug：error=%d debug=%d", e, d)
	}
	s.logReadFailureThrottled("f.avi", "baidu", errors.New("secretdata: 范围读取失败: chunk AAA"))
	if e, _ := c.counts(); e != 1 {
		t.Fatalf("取消不得抑制真实故障：error=%d", e)
	}
}
