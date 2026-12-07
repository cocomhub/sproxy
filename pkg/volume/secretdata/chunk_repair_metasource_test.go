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

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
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

// TestMetaSourceURL_PrefersTopLevelThenExtra 来源地址读取优先级（2026-12-06 真机）：
// 真机夹具：meta 顶层 `source_url` 为空，实际在 `extra.source_url`（keepshare 分享页）。
func TestMetaSourceURL_PrefersTopLevelThenExtra(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		m    *shardseal.Meta
		want string
	}{
		{"nil", nil, ""},
		{"顶层优先", &shardseal.Meta{SourceURL: "https://top", Extra: map[string]any{"source_url": "https://extra"}}, "https://top"},
		{"回落 extra.source_url", &shardseal.Meta{Extra: map[string]any{"source_url": "https://extra"}}, "https://extra"},
		{"再回落 extra.share_url", &shardseal.Meta{Extra: map[string]any{"share_url": "https://share"}}, "https://share"},
		{"非字符串忽略", &shardseal.Meta{Extra: map[string]any{"source_url": 42}}, ""},
		{"全空", &shardseal.Meta{Extra: map[string]any{}}, ""},
		{"空白串视为空", &shardseal.Meta{SourceURL: "  ", Extra: map[string]any{"source_url": "  "}}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := metaSourceURL(c.m); got != c.want {
				t.Fatalf("metaSourceURL=%q want %q", got, c.want)
			}
		})
	}
}

// TestRepairChunksFromMetaSource_UsesExtraSourceURL 端到端：只写 extra.source_url 也能修复。
func TestRepairChunksFromMetaSource_UsesExtraSourceURL(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fs := newErasureTestFS(t)
	want := bytes.Repeat([]byte("extra-source-heal-"), 5000)
	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, "a/e.bin", bytes.NewReader(want), int64(len(want)), 0); err != nil {
		t.Fatalf("写入: %v", err)
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "e.bin", time.Unix(0, 0), bytes.NewReader(want))
	}))
	t.Cleanup(srv.Close)
	fs.repairHTTP = srv.Client()

	fs.mu.RLock()
	e := fs.index["a/e.bin"]
	fs.mu.RUnlock()
	// **只写 extra**（顶层留空）—— 真机数据的形态。
	fs.mu.Lock()
	e.meta.Extra = map[string]any{"source_url": "https://share.example/p/REALSHAREID002"}
	fs.mu.Unlock()

	victim := e.meta.Chunks[1]
	if err := fs.inner.Delete(ctx, path.Join(fs.dataSeg(e), victim.FileName)); err != nil {
		t.Fatalf("删分块: %v", err)
	}
	var asked string
	rep, err := fs.RepairChunksFromMetaSource(ctx, "a/e.bin", t.TempDir(), false,
		func(_ context.Context, src string, _ int64, _ string) (string, error) {
			asked = src
			return srv.URL + "/e.bin", nil
		})
	if err != nil {
		t.Fatalf("修复: %v", err)
	}
	if asked != "https://share.example/p/REALSHAREID002" {
		t.Fatalf("应把 extra.source_url 交给解析器，实际 %q", asked)
	}
	if len(rep.Repaired) != 1 || len(rep.StillMissing) != 0 {
		t.Fatalf("应修复 1 块：%+v", rep)
	}
	if got := readAllParity(t, fs, "a/e.bin"); !bytes.Equal(got, want) {
		t.Fatal("修复后内容不一致")
	}
}

// TestRepairChunksFromMetaSourceWith_UsesAccountArea 账号区直链优先（覆盖整块），且修完清理转存副本。
//
// 真机依据（2026-12-07）：pikpak 匿名分享直链只开放 56.9%（越界 416），账号区（转存后）无此限制。
// TestRepairChunksFromMetaSourceWith_DirectFirstNoTransfer 直链可用时**绝不转存**
// （用户口径「不冗余下载」：150 MB 的块不该先转存 1.6 GB 整文件副本）。
func TestRepairChunksFromMetaSourceWith_DirectFirstNoTransfer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fs := newErasureTestFS(t)
	want := bytes.Repeat([]byte("direct-first-"), 6000)
	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, "a/dm.bin", bytes.NewReader(want), int64(len(want)), 0); err != nil {
		t.Fatalf("写入: %v", err)
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "dm.bin", time.Unix(0, 0), bytes.NewReader(want))
	}))
	t.Cleanup(srv.Close)
	fs.repairHTTP = srv.Client()

	fs.mu.RLock()
	e := fs.index["a/dm.bin"]
	fs.mu.RUnlock()
	fs.mu.Lock()
	e.meta.SourceURL = "https://share.example/p/REALSHAREID004"
	fs.mu.Unlock()
	victim := e.meta.Chunks[1]
	if err := fs.inner.Delete(ctx, path.Join(fs.dataSeg(e), victim.FileName)); err != nil {
		t.Fatalf("删分块: %v", err)
	}
	directCalled, acctCalled := 0, 0
	direct := func(context.Context, string, int64, string) (string, error) {
		directCalled++
		return srv.URL + "/dm.bin", nil
	}
	account := func(context.Context, string, string, int64) (AccountLink, error) {
		acctCalled++
		return AccountLink{}, errors.New("直链可用时不得转存")
	}
	rep, err := fs.RepairChunksFromMetaSourceWith(ctx, "a/dm.bin", t.TempDir(), false, direct, account)
	if err != nil {
		t.Fatalf("修复: %v", err)
	}
	if directCalled == 0 || acctCalled != 0 {
		t.Fatalf("应只用直链、不转存（direct=%d acct=%d）", directCalled, acctCalled)
	}
	if rep.SourcePath != "meta-source" {
		t.Fatalf("来源标签应为 meta-source，实际 %q", rep.SourcePath)
	}
	if len(rep.Repaired) != 1 || len(rep.StillMissing) != 0 {
		t.Fatalf("应修复 1 块：%+v", rep)
	}
	if got := readAllParity(t, fs, "a/dm.bin"); !bytes.Equal(got, want) {
		t.Fatal("直链修复后内容不一致")
	}
}

// TestRepairChunksFromMetaSourceWith_AccountFallbackOnTruncation 直链被截断（只给前一半）
// ⇒ 才回落到账号区；且修复后清理副本。
func TestRepairChunksFromMetaSourceWith_AccountFallbackOnTruncation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fs := newErasureTestFS(t)
	want := bytes.Repeat([]byte("acct-fallback-"), 6000)
	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, "a/acct.bin", bytes.NewReader(want), int64(len(want)), 0); err != nil {
		t.Fatalf("写入: %v", err)
	}
	// 截断源：任何 Range 都只回前 1/4 数据（模拟匿名直链 56.9% 上限）。
	trunc := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		src := bytes.NewReader(want[:len(want)/4])
		http.ServeContent(w, r, "acct.bin", time.Unix(0, 0), src)
	}))
	t.Cleanup(trunc.Close)
	full := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "acct.bin", time.Unix(0, 0), bytes.NewReader(want))
	}))
	t.Cleanup(full.Close)
	fs.repairHTTP = trunc.Client()

	fs.mu.RLock()
	e := fs.index["a/acct.bin"]
	fs.mu.RUnlock()
	fs.mu.Lock()
	e.meta.SourceURL = "https://share.example/p/REALSHAREID003"
	fs.mu.Unlock()
	victim := e.meta.Chunks[1]
	if err := fs.inner.Delete(ctx, path.Join(fs.dataSeg(e), victim.FileName)); err != nil {
		t.Fatalf("删分块: %v", err)
	}
	acctCalled, cleaned := 0, 0
	direct := func(context.Context, string, int64, string) (string, error) { return trunc.URL + "/acct.bin", nil }
	account := func(context.Context, string, string, int64) (AccountLink, error) {
		acctCalled++
		return AccountLink{URL: full.URL + "/acct.bin", Cleanup: func() error { cleaned++; return nil }}, nil
	}
	rep, err := fs.RepairChunksFromMetaSourceWith(ctx, "a/acct.bin", t.TempDir(), false, direct, account)
	if err != nil {
		t.Fatalf("截断应回落到账号区并成功：%v", err)
	}
	if acctCalled != 1 {
		t.Fatalf("截断后应转存一次，实际 %d", acctCalled)
	}
	if cleaned != 1 {
		t.Fatalf("修复后必须清理转存副本（cleaned=%d）", cleaned)
	}
	if len(rep.Repaired) != 1 || len(rep.StillMissing) != 0 {
		t.Fatalf("应修复 1 块：%+v", rep)
	}
	if got := readAllParity(t, fs, "a/acct.bin"); !bytes.Equal(got, want) {
		t.Fatal("账号区修复后内容不一致")
	}
}

// TestRepairChunksFromMetaSource_UnknownAlgoRejectedBeforeReading 未知算法版本 ⇒ **读源前**拒绝
// （无法判定能否重算，绝不白读整块；v1 已支持，见 TestRepairChunks_V1RandomFormat）。
func TestRepairChunksFromMetaSource_UnknownAlgoRejectedBeforeReading(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fs := newErasureTestFS(t)
	want := bytes.Repeat([]byte("unknown-algo-"), 5000)
	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, "c/x.bin", bytes.NewReader(want), int64(len(want)), time.Now().UnixNano()); err != nil {
		t.Fatalf("写入: %v", err)
	}
	fs.mu.RLock()
	e := fs.index["c/x.bin"]
	fs.mu.RUnlock()
	if e == nil || e.meta == nil || len(e.meta.Chunks) < 2 {
		t.Fatalf("夹具应多分块")
	}
	fs.mu.Lock()
	e.meta.SourceURL = "https://share.example/p/REALSHAREID001"
	e.meta.AlgoVersion = shardseal.AlgoVersion(99) // 未注册
	victim := e.meta.Chunks[1]
	fs.mu.Unlock()
	if err := fs.inner.Delete(ctx, path.Join(fs.dataSeg(e), victim.FileName)); err != nil {
		t.Fatalf("删分块: %v", err)
	}
	readCalled := false
	resolve := func(context.Context, string, int64, string) (string, error) {
		readCalled = true
		return "https://127.0.0.1:1/unused", nil
	}
	_, err := fs.RepairChunksFromMetaSource(ctx, "c/x.bin", t.TempDir(), false, resolve)
	if err == nil {
		t.Fatal("未知算法必须拒绝修复")
	}
	if !errors.Is(err, shardseal.ErrReencryptUnsupported) {
		t.Fatalf("应返回 ErrReencryptUnsupported（可判不适用），实际 %v", err)
	}
	if readCalled {
		t.Fatal("未知算法必须在**读源之前**拒绝（不得白读整个分块）")
	}
}
