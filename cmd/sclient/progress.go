// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// progress.go：传输进度显示（上传/下载共用唯一实现）。
//
// 背景（2026-12-10 实测）：`sclient upload` 对 GB 级文件**零输出**直到结束（只有最后的
// 「成功/失败」），用户看不到速率与剩余量。client 层早已有进度回调（分块上传/下载每块回调），
// 只是 CLI 没接线。
//
// 设计：
//   - TTY：单行刷新（`\r`），限频 200ms；
//   - 非 TTY（管道/日志）：按**每 25% 一行**输出，避免刷爆日志；
//   - 速率按「窗口内增量 / 窗口时长」计算（不是全程平均，避免早期虚高）；
//   - 完成时补一次 100% + 换行（否则 `\r` 行会与后续输出粘在一起）。

import (
	"fmt"
	"io"
	"os"
	"sync"
	"time"
)

// progressPrinter 是传输进度渲染器（并发安全：分块上传会在多个 goroutine 回调）。
type progressPrinter struct {
	mu       sync.Mutex
	out      io.Writer
	tty      bool
	minEvery time.Duration // 限频窗口
	lastAt   time.Time
	// lastPct 是「非 TTY 模式下已打印的百分比档位」（-1 = 尚未打印）。
	lastPct int
	// startedAt/startRead 用于速率窗口（首帧之后重置）。
	winStart time.Time
	winRead  int64
	label    string
}

// newProgressPrinter 构造渲染器；ios.Out 是字符设备 ⇒ 视为 TTY（单行刷新）。
func newProgressPrinter(out io.Writer) *progressPrinter {
	tty := false
	if f, ok := out.(*os.File); ok {
		if st, err := f.Stat(); err == nil && st.Mode()&os.ModeCharDevice != 0 {
			tty = true
		}
	}
	return &progressPrinter{out: out, tty: tty, minEvery: 200 * time.Millisecond, lastPct: -1}
}

// Report 接收进度回调（label/read/total），按策略渲染。
func (p *progressPrinter) Report(label string, read, total int64) {
	if total <= 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	p.label = label
	if p.winStart.IsZero() {
		p.winStart, p.winRead = now, 0
	}
	if !p.tty {
		// 非 TTY：每 25% 一档（且不重复打印同一档）。
		pct := int(read * 100 / total)
		bucket := (pct / 25) * 25
		if bucket == p.lastPct {
			return
		}
		p.lastPct = bucket
		_, _ = fmt.Fprintln(p.out, formatProgress(label, read, total, p.rate(now, read)))
		return
	}
	// TTY：限频刷新。
	if now.Sub(p.lastAt) < p.minEvery && read < total {
		return
	}
	p.lastAt = now
	line := formatProgress(label, read, total, p.rate(now, read))
	_, _ = fmt.Fprintf(p.out, "\r%s\033[K", line)
}

// Finish 结束显示：补 100% 并换行（仅在 TTY 下需要；非 TTY 已逐档换行）。
func (p *progressPrinter) Finish() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.tty && p.label != "" {
		_, _ = fmt.Fprintln(p.out)
	}
}

// rate 计算窗口速率（窗口 1s 滚动，避免全程平均值掩盖瞬时变化）。
func (p *progressPrinter) rate(now time.Time, read int64) float64 {
	elapsed := now.Sub(p.winStart)
	if elapsed >= time.Second {
		// 滚动窗口：用本窗口增量 / 窗口时长，然后重置窗口。
		r := float64(read-p.winRead) / elapsed.Seconds()
		p.winStart, p.winRead = now, read
		return r
	}
	if elapsed <= 0 {
		return 0
	}
	return float64(read-p.winRead) / elapsed.Seconds()
}

// formatProgress 渲染一行：`上传 42.3% (1.9/4.6 GiB) 5.8 MiB/s`。
func formatProgress(label string, read, total int64, bytesPerSec float64) string {
	pct := float64(read) * 100 / float64(total)
	if pct > 100 {
		pct = 100
	}
	return fmt.Sprintf("%s %.1f%% (%s/%s) %s/s",
		label, pct, humanBytes(read), humanBytes(total), humanBytes(int64(bytesPerSec)))
}

// humanBytes 是 1024 进制的人类可读字节（与 `ls -h` 口径一致）。
func humanBytes(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	units := []string{"KiB", "MiB", "GiB", "TiB"}
	v := float64(n)
	for _, u := range units {
		v /= 1024
		if v < 1024 {
			return fmt.Sprintf("%.1f %s", v, u)
		}
	}
	return fmt.Sprintf("%.1f PiB", v/1024)
}
