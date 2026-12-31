// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package versioning

// restore_quota_test.go 覆盖**版本恢复的配额预留/结算**（此前 ReserveRestoreQuota 42.4%、
// SettleRestoreQuota 20%）。
//
// 两条容易写错且出错即「误拒」或「幽灵占用」的契约：
//   - **覆盖写只预留净增量**（`max(newPhys - prev, 0)`）：配额恰好用满时同大小/缩小恢复
//     不得被 507 误拒（全量预留会让「已用满的用户永远无法恢复版本」）；
//   - **双账本任一失败必须回滚另一侧**：scope 预留成功但卷池不足 ⇒ scope 的预留必须
//     `Release`（否则每次被拒的恢复都留下一笔幽灵占用）。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// restoreQuotaFixture 组装「真实租户 + 注入的 scope/pool + 审计缓冲」的版本服务。
func restoreQuotaFixture(t *testing.T, scopeLimit, poolLimit, fileSize int64, targetRel string) (*Service, *quota.Pool, *quota.Scope, *storage.Tenant, *[]Record) {
	t.Helper()
	dir := t.TempDir()
	root, err := storage.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	tnt, terr := storage.OpenTenant(root, "alice")
	if terr != nil {
		t.Fatalf("OpenTenant: %v", terr)
	}
	t.Cleanup(func() { _ = tnt.Close() })
	if mkErr := tnt.Root().MkdirAll("user", 0o755); mkErr != nil {
		t.Fatalf("mkdir user: %v", mkErr)
	}
	if fileSize > 0 {
		f, ferr := tnt.Root().OpenFile(targetRel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if ferr != nil {
			t.Fatalf("创建目标文件: %v", ferr)
		}
		if _, werr := f.Write(make([]byte, fileSize)); werr != nil {
			t.Fatalf("写目标文件: %v", werr)
		}
		if cerr := f.Close(); cerr != nil {
			t.Fatalf("关闭目标文件: %v", cerr)
		}
	}
	// scope 与卷池在生产里属于**两套独立账本**（owner 全局池 vs 卷容量池），
	// 所以这里也分开建池——否则「scope 放行但卷池不足」这一分支构造不出来。
	scopePool := quota.NewPool(scopeLimit)
	scope := scopePool.Scope("alice/user", scopeLimit)
	pool := quota.NewPool(poolLimit)
	audits := &[]Record{}
	s := &Service{}
	s.SetDeps(nil,
		func(string) *storage.Tenant { return tnt },
		nil, nil,
		func(string, string) *quota.Scope { return scope },
		func(*storage.Tenant) *quota.Pool { return pool },
		nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
		func(_ context.Context, evt Record) { *audits = append(*audits, evt) })
	return s, pool, scope, tnt, audits
}

// TestReserveRestoreQuota_OverwriteSameSizeAllowedWhenFull：配额恰好用满时**同大小覆盖**
// 必须放行（只预留净增量 0），不得被 507 误拒。
func TestReserveRestoreQuota_OverwriteSameSizeAllowedWhenFull(t *testing.T) {
	t.Parallel()
	const size = 400
	s, pool, scope, tnt, audits := restoreQuotaFixture(t, size, size, size, "user/target.bin")
	// 目标文件已占满配额（400/400）：owner scope 与卷池都填满。
	fill, ferr := scope.TryReserve(size)
	if ferr != nil {
		t.Fatalf("预填配额: %v", ferr)
	}
	fill.Commit(size)
	pfill, pferr := pool.TryReserve(size)
	if pferr != nil {
		t.Fatalf("预填卷池: %v", pferr)
	}
	pfill.Commit(size)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/versions/restore", nil)
	_, _, res, poolRes, prev, releaseRes, ok := s.ReserveRestoreQuota(rec, req, "target.bin", "alice", "user/target.bin", tnt, size)
	if !ok {
		t.Fatalf("同大小覆盖恢复不得被拒（应由 0 增量预留放行），got %d body=%s", rec.Code, rec.Body.String())
	}
	defer releaseRes()
	if prev != size {
		t.Fatalf("prev 应取到既有文件大小 %d，got %d", size, prev)
	}
	if res == nil || poolRes == nil {
		t.Fatalf("scope 与卷池都应完成预留（0 增量也要有句柄用于结算），got res=%v poolRes=%v", res, poolRes)
	}
	if len(*audits) != 0 {
		t.Fatalf("放行时不得写拒绝审计，got %+v", *audits)
	}
	// 结算：写成同大小 → 两账都保持 size，且无残留预留。
	s.SettleRestoreQuota(scope, pool, res, poolRes, prev, size)
	if got := scope.Usage(); got != size {
		t.Fatalf("结算后 scope 用量应保持 %d，got %d", size, got)
	}
	if got := scope.Reserved(); got != 0 {
		t.Fatalf("结算后不得残留预留，got %d", got)
	}
	if got := pool.Usage(); got != size {
		t.Fatalf("结算后卷池用量应保持 %d，got %d", size, got)
	}
	if got := pool.Reserved(); got != 0 {
		t.Fatalf("结算后卷池不得残留预留，got %d", got)
	}
}

// TestReserveRestoreQuota_NewFileRefusedWhenFull：新文件（prev=0）在配额满时 507 + 审计，
// 且**不留预留**。
func TestReserveRestoreQuota_NewFileRefusedWhenFull(t *testing.T) {
	t.Parallel()
	const size = 400
	s, _, scope, tnt, audits := restoreQuotaFixture(t, size, size, 0, "user/new.bin")
	fill, ferr := scope.TryReserve(size)
	if ferr != nil {
		t.Fatalf("预填配额: %v", ferr)
	}
	fill.Commit(size)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/versions/restore", nil)
	_, _, _, _, _, releaseRes, ok := s.ReserveRestoreQuota(rec, req, "new.bin", "alice", "user/new.bin", tnt, size)
	if ok {
		t.Fatal("配额满时新文件恢复必须被拒")
	}
	if rec.Code != http.StatusInsufficientStorage {
		t.Fatalf("应回 507，got %d", rec.Code)
	}
	if releaseRes != nil {
		t.Fatal("拒绝时不应返回可用 release（预留已回滚）")
	}
	if got := scope.Reserved(); got != 0 {
		t.Fatalf("被拒后不得残留预留，got %d", got)
	}
	if len(*audits) != 1 || (*audits)[0].Result != ResultError {
		t.Fatalf("配额拒绝必须留失败审计，got %+v", *audits)
	}
}

// TestReserveRestoreQuota_RollsBackScopeWhenPoolFails：scope 放行但卷池不足 ⇒ 507 且
// **scope 的预留必须回滚**（否则每次被拒的恢复都留幽灵占用）。
func TestReserveRestoreQuota_RollsBackScopeWhenPoolFails(t *testing.T) {
	t.Parallel()
	// scope 充足（10000）但卷池很小（100）。
	s, pool, scope, tnt, audits := restoreQuotaFixture(t, 10000, 100, 0, "user/new.bin")

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/versions/restore", nil)
	_, _, _, _, _, _, ok := s.ReserveRestoreQuota(rec, req, "new.bin", "alice", "user/new.bin", tnt, 400)
	if ok {
		t.Fatal("卷池不足时必须被拒")
	}
	if rec.Code != http.StatusInsufficientStorage {
		t.Fatalf("应回 507，got %d", rec.Code)
	}
	if got := scope.Reserved(); got != 0 {
		t.Fatalf("卷池失败后 scope 预留必须回滚（防幽灵占用），got Reserved=%d", got)
	}
	if got := scope.Available(); got != 10000 {
		t.Fatalf("scope 可用额度应恢复为 10000，got %d", got)
	}
	if got := pool.Reserved(); got != 0 {
		t.Fatalf("卷池不得残留预留，got %d", got)
	}
	if len(*audits) != 1 || (*audits)[0].Detail == "" {
		t.Fatalf("卷池拒绝必须留失败审计，got %+v", *audits)
	}
}
