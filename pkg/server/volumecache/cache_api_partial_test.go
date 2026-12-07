// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumecache

// cache_api_partial_test.go 锁定 P3-4 的清空**部分失败**语义：条目摘除（状态库 + 记账）在
// 锁内原子完成后，物理删除/状态快照落盘失败只代表「残留」，请求目标已达成 ⇒ 200 + 固定类别
// `warning`（不是 500），审计记 success 并携带 warn 类别（记 denied 会误导排障）。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// TestCachePurge_PartialFailureReturns200WithWarning 以「状态库路径被替换成同名目录」
// 制造确定的落盘失败（平台无关：rename(tmp, 目录) 在两平台都失败）。
func TestCachePurge_PartialFailureReturns200WithWarning(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, nil)
	pool := w.PoolByName(cacheWiringTestPool)
	commitCacheEntry(t, pool, cache.Entry{
		Volume: "ext", Path: "alice/user/gone.bin", Size: 5, State: cache.StateClean,
	})
	// 让 PurgePrefix 末尾的 store.Flush 必然失败：状态库正式路径变成目录。
	// Commit 只标脏、由合并 flusher 周期落盘 ⇒ 此刻状态库文件（及其父目录）可能尚未创建，
	// 「不存在」是正常态；目录占位保证 rename(tmp, 目录) 在两个平台都失败。
	stateDir := filepath.Join(w.cfg.StorageRoot, "meta", CacheStateDirName)
	statePath := filepath.Join(stateDir, cacheWiringTestPool+".json")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatalf("创建状态库目录: %v", err)
	}
	if err := os.Remove(statePath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("移除状态库: %v", err)
	}
	if err := os.Mkdir(statePath, 0o700); err != nil {
		t.Fatalf("占位为目录: %v", err)
	}

	h := newCacheOpsHandlers(t, w)
	var buf bytes.Buffer
	w.d.EmitEvent = testAuditRecorder(slog.New(slog.NewJSONHandler(&buf, nil)))

	rr := doSettingsReq(t, cacheAPIRoutes(h), context.Background(), http.MethodPost,
		"/api/cache/purge", []byte(`{"volume":"ext"}`))
	if rr.Code != http.StatusOK {
		t.Fatalf("部分失败应 200 + warning，got %d body=%s", rr.Code, rr.Body.String())
	}
	var resp cachePurgeResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v body=%s", err, rr.Body.String())
	}
	if !resp.Success || resp.Removed != 1 || resp.Warning != cachePurgeResidualWarning {
		t.Fatalf("回包 = %+v, want success removed=1 warning=%q", resp, cachePurgeResidualWarning)
	}
	if strings.Contains(rr.Body.String(), "清空缓存失败") {
		t.Fatalf("已执行的清空不得报「失败」：%s", rr.Body.String())
	}
	// 条目确实已从状态库摘除（逻辑清空生效）。
	if got := len(pool.Entries()); got != 0 {
		t.Fatalf("条目未摘除：entries=%d", got)
	}
	audit := buf.String()
	if !strings.Contains(audit, auditActionCachePurge) || !strings.Contains(audit, `"result":"success"`) {
		t.Fatalf("部分失败应记 success 审计：%s", audit)
	}
	if strings.Contains(audit, `"result":"denied"`) {
		t.Fatalf("已执行的清空不得记 denied（状态已改变）：%s", audit)
	}
	if !strings.Contains(audit, "warn="+cachePurgeResidualWarning) {
		t.Fatalf("审计缺少残留类别：%s", audit)
	}
}
