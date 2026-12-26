// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// scan_journal.go：把扫描进度日志接到 pkg/audit 的 WAL 作用域（复用既有审计/恢复原语，
// 不新造持久化框架）。作用域 ID 由 (owner, 卷名) 确定性派生 ⇒ 重启可找回未完成扫描。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"sync/atomic"

	"github.com/cocomhub/sproxy/pkg/audit"
	volumepkg "github.com/cocomhub/sproxy/pkg/volume"
)

// ScanScopeID 派生某卷扫描的确定性审计作用域 ID（同 owner+卷名 ⇒ 恒定同一作用域）。
func ScanScopeID(owner, name string) audit.ScopeID {
	sum := sha256.Sum256([]byte(owner + "\x00" + name))
	return audit.ScopeID("volscan." + sanitizeScopeSeg(owner) + "." + sanitizeScopeSeg(name) + "." + hex.EncodeToString(sum[:4]))
}

// sanitizeScopeSeg 把卷名/owner 收敛为作用域合法段（非 [A-Za-z0-9_-] 替换为 '_'，截断 24）。
func sanitizeScopeSeg(s string) string {
	if s == "" {
		return "anonymous"
	}
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	out := b.String()
	if len(out) > 24 {
		out = out[:24]
	}
	return out
}

// auditScanJournal 以审计 WAL 作用域实现 volume.ScanJournal。
type auditScanJournal struct {
	scope    *audit.Scope
	reopened atomic.Bool
	saved    atomic.Bool
}

// OpenAuditScanJournal 打开（或复用）某卷扫描的审计作用域；audit 服务为 nil 时返回 (nil,nil)。
func OpenAuditScanJournal(ctx context.Context, svc *audit.Service, owner, name string) (volumepkg.ScanJournal, error) {
	if svc == nil {
		return nil, nil
	}
	sc, err := svc.Open(ctx, ScanScopeID(owner, name))
	if err != nil {
		return nil, err
	}
	return &auditScanJournal{scope: sc}, nil
}

// Save 记录当前扫描进度（幂等键 scan.state 覆盖写，WAL 逐条追加）。
//
// 若同名作用域之前已完成（MarkDone，已关闭）⇒ 静默忽略（后续重扫仍由 `.scan` 检查点
// 保障断点续扫，不为已提交作用域反复产生 WARN）。
func (j *auditScanJournal) Save(ctx context.Context, phase string, done, total int) error {
	if j == nil || j.scope == nil {
		return nil
	}
	// 确定性作用域可能在上一次扫描中已 MarkDone（同进程重建/重扫）⇒ 首写前重开。
	if j.reopened.CompareAndSwap(false, true) {
		j.scope.Reopen()
	}
	err := j.scope.Save(ctx, "scan.state", map[string]any{"phase": phase, "done": done, "total": total})
	if errors.Is(err, audit.ErrScopeClosed) {
		return nil
	}
	if err == nil {
		j.saved.Store(true)
	}
	return err
}

// MarkDone 写扫描完成提交记录。
func (j *auditScanJournal) MarkDone(ctx context.Context) error {
	if j == nil || j.scope == nil {
		return nil
	}
	// 本次进程/本次扫描未写过任何进度（例如完整快照命中直接启动）⇒ 不往 WAL 追加
	// 冗余 KindDone（否则每次启动每个卷都多一条提交记录）。
	if !j.saved.Load() {
		return nil
	}
	return j.scope.MarkDone(ctx)
}
