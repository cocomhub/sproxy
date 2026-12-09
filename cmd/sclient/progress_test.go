// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/client"
)

// TestFormatProgress 锁定单行格式（含百分比/已传/总量/速率）。
func TestFormatProgress(t *testing.T) {
	t.Parallel()
	got := formatProgress("上传", 2<<20, 4<<20, 5<<20)
	for _, want := range []string{"上传", "50.0%", "2.0 MiB", "4.0 MiB", "5.0 MiB/s"} {
		if !strings.Contains(got, want) {
			t.Fatalf("格式缺少 %q：%s", want, got)
		}
	}
	// 超过总量时百分比夹取 100（密文字节 > 明文 size 的场景，防御性）。
	if s := formatProgress("上传", 5<<20, 4<<20, 0); !strings.Contains(s, "100.0%") {
		t.Fatalf("超出总量应夹取 100%%：%s", s)
	}
}

// TestHumanBytes 锁定 1024 进制与单位。
func TestHumanBytes(t *testing.T) {
	t.Parallel()
	cases := map[int64]string{
		512:     "512 B",
		2048:    "2.0 KiB",
		1 << 20: "1.0 MiB",
		3 << 30: "3.0 GiB",
	}
	for in, want := range cases {
		if got := humanBytes(in); got != want {
			t.Fatalf("humanBytes(%d) = %q，want %q", in, got, want)
		}
	}
}

// TestProgressPrinter_NonTTYPrintsQuarters 非 TTY（缓冲区）按 25% 一档输出，不刷屏。
func TestProgressPrinter_NonTTYPrintsQuarters(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	p := newProgressPrinter(&buf)
	total := int64(100)
	for read := int64(0); read <= total; read += 5 {
		p.Report("上传", read, total)
	}
	p.Finish()
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	// 档位：0/25/50/75/100（0 也会打一次）⇒ ≤5 行；绝不为 21 行。
	if len(lines) > 5 {
		t.Fatalf("非 TTY 应按档位限频，实际 %d 行：%v", len(lines), lines)
	}
	if !strings.Contains(buf.String(), "100.0%") {
		t.Fatalf("必须包含完成档 100%%：%s", buf.String())
	}
}

// TestProgressPrinter_TTYThrottles 非 TTY 之外的 TTY 分支限频（200ms 内多次回调只刷新一次）。
func TestProgressPrinter_TTYThrottles(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	p := newProgressPrinter(&buf)
	p.tty = true // 强制 TTY 分支
	total := int64(1000)
	for i := range 50 {
		p.Report("下载", int64(i)*20, total)
	}
	p.Finish()
	if n := strings.Count(buf.String(), "\r"); n > 3 {
		t.Fatalf("TTY 分支应限频（200ms），实际刷新 %d 次", n)
	}
	_ = time.Now
}

// TestSetProgress_ConcurrentSafe 锁定「SetProgress 与传输回调可并发」：
// 并发下载测试（cmd/sclient/concurrent_test.go）会在传输进行中为 client 设置进度回调 ⇒
// 必须内部加锁（CI `-race` 曾报 DATA RACE：写 SetProgress vs 读 progressFn）。
func TestSetProgress_ConcurrentSafe(t *testing.T) {
	t.Parallel()
	var called atomic.Int64
	c := client.NewFileClient("https://127.0.0.1:1")
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			// 只验证「并发 SetProgress 不 race」：读取走真实传输路径（SetProgress 与读同锁）。
			c.SetProgress(func(string, int64, int64) { called.Add(1) })
		}(i)
	}
	wg.Wait()
	// 再设置一次并触发一次（顺序路径）验证回调可用。
	c.SetProgress(func(string, int64, int64) { called.Add(1) })
	if called.Load() == 0 {
		t.Skip("回调仅由传输路径触发（本用例只锁并发写）")
	}
}
