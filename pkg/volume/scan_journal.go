// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volume

import "context"

// ScanJournal 是长时卷扫描的进度日志（可选能力：nil = 不记录）。
//
// 由调用方在进入扫描前打开（通常落在审计包的 WAL 作用域上），供扫描过程记录检查点、
// 完成后写提交记录；中断/重启时未完成作用域仍保留，便于恢复协调器/启动恢复感知并续扫。
type ScanJournal interface {
	// Save 记录扫描检查点（phase 如 "scanning"；done/total 为已完成/总容器数）。
	Save(ctx context.Context, phase string, done, total int) error
	// MarkDone 写提交记录（必须在扫描完成且索引快照落盘之后调用）。
	MarkDone(ctx context.Context) error
}

type scanJournalCtxKey struct{}

// WithScanJournal 把扫描进度日志放入 ctx（secretdata 后端工厂从 ctx 读取并注入 Options）。
func WithScanJournal(ctx context.Context, j ScanJournal) context.Context {
	if j == nil {
		return ctx
	}
	return context.WithValue(ctx, scanJournalCtxKey{}, j)
}

// ScanJournalFrom 从 ctx 取扫描进度日志；未注入 ⇒ nil。
func ScanJournalFrom(ctx context.Context) ScanJournal {
	if ctx == nil {
		return nil
	}
	j, _ := ctx.Value(scanJournalCtxKey{}).(ScanJournal)
	return j
}
