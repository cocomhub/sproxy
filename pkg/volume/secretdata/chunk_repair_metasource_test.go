// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// chunk_repair_metasource_test.go 钉住「按 meta.source_url 自动解析直链后修复」（2026-12-06）：
// 这是缺块自动恢复的最后一块（来源信息本来就写在 meta 里）。

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"testing"
	"time"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// TestRepairChunksFromMetaSource_HealsDeletedChunk meta 有 source_url ⇒ 解析成直链后修复，内容一致。
func TestRepairChunksFromMetaSource_HealsDeletedChunk(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fs := newErasureTestFS(t) // 复用：收敛档 + 小块（不需要 erasure 本身）
	want := bytes.Repeat([]byte("meta-source-heal-"), 5000)
	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, "a/x.bin", bytes.NewReader(want), int64(len(want)), time.Now().UnixNano()); err != nil {
		t.Fatalf("写入: %v", err)
	}
	// 直链服务（必须支持 Range：http.ServeContent 满足）。
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "x.bin", time.Unix(0, 0), bytes.NewReader(want))
	}))
	t.Cleanup(srv.Close)

	fs.mu.RLock()
	e := fs.index["a/x.bin"]
	fs.mu.RUnlock()
	if e == nil || e.meta == nil || len(e.meta.Chunks) < 2 {
		t.Fatalf("夹具应多分块：%+v", e)
	}
	// 注入 meta.SourceURL（模拟上传/转存时记录）。
	fs.mu.Lock()
	e.meta.SourceURL = "https://share.example/p/REALSHAREID001"
	fs.mu.Unlock()
	// 删一个数据分块。
	victim := e.meta.Chunks[1]
	if err := fs.inner.Delete(ctx, path.Join(fs.dataSeg(e), victim.FileName)); err != nil {
		t.Fatalf("删分块: %v", err)
	}

	fs.repairHTTP = srv.Client() // 注入 httptest 的自签证书客户端（仅测试）
	var askedURL string
	var askedSize int64
	resolve := func(_ context.Context, sourceURL string, size int64, _ string) (string, error) {
		askedURL, askedSize = sourceURL, size
		return srv.URL + "/x.bin", nil
	}
	rep, err := fs.RepairChunksFromMetaSource(ctx, "a/x.bin", t.TempDir(), false, resolve)
	if err != nil {
		t.Fatalf("修复: %v", err)
	}
	if askedURL != "https://share.example/p/REALSHAREID001" || askedSize != int64(len(want)) {
		t.Fatalf("解析器参数错误：url=%q size=%d", askedURL, askedSize)
	}
	if len(rep.Repaired) != 1 || len(rep.StillMissing) != 0 {
		t.Fatalf("应修复 1 块且无残留：%+v", rep)
	}
	if got := readAllParity(t, fs, "a/x.bin"); !bytes.Equal(got, want) {
		t.Fatalf("修复后内容不一致（got %d）", len(got))
	}
}

// TestRepairChunksFromMetaSource_NoSourceURL meta 未记录来源 ⇒ 明确报错（不猜）。
func TestRepairChunksFromMetaSource_NoSourceURL(t *testing.T) {
	t.Parallel()
	fs := newErasureTestFS(t)
	if err := fs.WriteFile(context.Background(), syncpkg.LogicalKey{}, "a/y.bin",
		strings.NewReader("hello"), 5, 0); err != nil {
		t.Fatalf("写入: %v", err)
	}
	_, err := fs.RepairChunksFromMetaSource(context.Background(), "a/y.bin", t.TempDir(), true,
		func(context.Context, string, int64, string) (string, error) { return "", nil })
	if !errors.Is(err, ErrMetaSourceMissing) {
		t.Fatalf("应返回 ErrMetaSourceMissing，实际 %v", err)
	}
}

// TestRepairChunksFromMetaSource_ResolverReturnsHTTPIsInvalid 解析器给非 https ⇒ 拒绝（fail-closed）。
func TestRepairChunksFromMetaSource_ResolverReturnsHTTPIsInvalid(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fs := newErasureTestFS(t)
	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, "a/z.bin",
		bytes.NewReader(bytes.Repeat([]byte("q"), 40_000)), 40_000, 0); err != nil {
		t.Fatalf("写入: %v", err)
	}
	fs.mu.RLock()
	e := fs.index["a/z.bin"]
	fs.mu.RUnlock()
	fs.mu.Lock()
	e.meta.SourceURL = "https://share.example/p/X"
	fs.mu.Unlock()

	_, err := fs.RepairChunksFromMetaSource(ctx, "a/z.bin", t.TempDir(), true,
		func(context.Context, string, int64, string) (string, error) { return "http://insecure.example/x", nil })
	if err == nil || !strings.Contains(err.Error(), "must be https") && !strings.Contains(err.Error(), "必须是 https") {
		t.Fatalf("非 https 直链必须拒绝，实际 %v", err)
	}
}
