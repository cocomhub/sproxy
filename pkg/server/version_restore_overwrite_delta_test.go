// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestQuota_VersionRestoreOverwriteAtLimitUsesNetDelta 覆盖式版本恢复只应按净增量预留配额：
// 目标文件已占用 prev 字节时，同大小/缩小恢复不应因「旧字节已在账上」再预留全量而 507；
// 缩小恢复后结算应释放差额。
func TestQuota_VersionRestoreOverwriteAtLimitUsesNetDelta(t *testing.T) {
	t.Parallel()
	env := newOwnerEnv(t)
	env.setOwnerQuota("alice", 60)
	mux := actorUploadDeleteMux(env.h, "alice")
	body := []byte(strings.Repeat("a", 60))
	if code, resp := uploadAs(t, mux, "f.txt", body); code != http.StatusOK {
		t.Fatalf("上传 60 应 200, got %d: %s", code, resp)
	}
	if got := env.h.quotaFor("alice").Usage(); got != 60 {
		t.Fatalf("前置 usage=%d want 60", got)
	}
	tnt := env.h.tenantFor("alice")
	reserve := func(verSize int64) (*httptest.ResponseRecorder, bool, func()) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/versions/restore?filename=f.txt&version_id=1", nil)
		scope, pool, res, poolRes, prev, release, ok := env.h.versionSvc.ReserveRestoreQuota(
			rec, req, "f.txt", "alice", "user/f.txt", tnt, verSize)
		if !ok {
			return rec, false, nil
		}
		if prev != 60 {
			t.Fatalf("prev=%d want 60", prev)
		}
		env.h.versionSvc.SettleRestoreQuota(scope, pool, res, poolRes, prev, verSize)
		return rec, true, release
	}
	// 同大小覆盖此前的版本：净增 0，必须放行且用量保持 60。
	if rec, ok, release := reserve(60); !ok {
		t.Fatalf("配额满时同大小版本恢复应放行, got %d body=%s", rec.Code, rec.Body.String())
	} else {
		release()
	}
	if got := env.h.quotaFor("alice").Usage(); got != 60 {
		t.Fatalf("同大小恢复后 usage=%d want 60", got)
	}
	// 缩小覆盖：仍应放行，结算后用量释放到 40。
	if rec, ok, release := reserve(40); !ok {
		t.Fatalf("配额满时缩小版本恢复应放行, got %d body=%s", rec.Code, rec.Body.String())
	} else {
		release()
	}
	if got := env.h.quotaFor("alice").Usage(); got != 40 {
		t.Fatalf("缩小恢复后 usage=%d want 40", got)
	}
}
