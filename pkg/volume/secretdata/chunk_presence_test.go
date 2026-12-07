// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// chunk_presence_test.go 钉住「写后全块可见断言」（2026-12-04）。
//
// 背景：某卷 28 个文件各缺 1 个分块，证据指向「meta 提交后块才消失」；此前写后校验只校验
// 「写到的那份内容」，不校验 meta 里其余分块是否还在 ⇒ 单块消失可完全静默。
// 断言语义（防误报）：
//   - 只在容器**已存在**时做（新容器树有 5–10 分钟可见性延迟）；
//   - 列举失败 ⇒ 跳过（无法判定 ≠ 缺失）；
//   - 确认缺失 ⇒ Error 日志 + `blob_chunk_missing` 事项（needs_human），不改调用方结果。

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// writeConvFile 在收敛档 FS 上写一个多分块文件，返回 (fs, rel, container, metaName, 全部分块名)。
func writeConvFile(t *testing.T, rep IssueReporter) (*SecretdataFS, *syncpkg.LocalFS, string) {
	t.Helper()
	root := t.TempDir()
	inner := syncpkg.NewLocalFS(root, nil)
	fs, err := NewFS(inner, Options{
		Secret:    convTestSecret,
		Algorithm: shardseal.AlgorithmNameConvergent,
		// **分块大小 4–8 KiB**（2026-12-07）：此前 64–128 B，对 ~660 KiB payload 意味着约
		// **7000 个分块**（每块一个独立 blob 文件）；本文件只需「多分块」这一性质。
		// 分块数由 checkTestChunkBudget 兜底（见 testfixture_budget_internal_test.go）。
		// 实测（各 2 次）：`TestAssertChunksPresent_DetectsMissing` 37.5/37.5s → 9.22/9.76s。
		// 见 docs/testing/ci-hotspot-analysis.md §18。
		Block:         testConvMultiChunkBlock,
		TempDir:       t.TempDir(),
		IssueReporter: rep,
		VolumeName:    "vol1",
	})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	payload := bytes.Repeat([]byte("chunk-presence-"), 40<<10)
	// 夹具代价预算（与 chunk_repair_test.go 共用同一策略常量）。
	if berr := checkTestChunkBudget(int64(len(payload)), testConvMultiChunkBlock); berr != nil {
		t.Fatalf("夹具预算: %v", berr)
	}
	if werr := fs.WriteFile(context.Background(), syncpkg.LogicalKey{}, "a/b.bin", bytes.NewReader(payload), int64(len(payload)), 0); werr != nil {
		t.Fatalf("WriteFile: %v", werr)
	}
	return fs, inner, root
}

// chunkNamesOf 返回条目声明的分块名（需 fs 索引可见）。
func chunkNamesOf(t *testing.T, fs *SecretdataFS, rel string) (container, metaName string, names []string) {
	t.Helper()
	fs.mu.RLock()
	defer fs.mu.RUnlock()
	e, ok := fs.index[rel]
	if !ok {
		t.Fatalf("索引无 %q", rel)
	}
	if e.meta == nil {
		t.Fatalf("条目 meta 未加载（夹具要求已加载）")
	}
	for _, ch := range e.meta.Chunks {
		names = append(names, ch.FileName)
	}
	return e.dirSeg, e.metaName, names
}

// TestAssertChunksPresent_DetectsMissing 删掉一个分块 blob ⇒ 断言必须报缺失（事项 + 日志）。
func TestAssertChunksPresent_DetectsMissing(t *testing.T) {
	t.Parallel()
	rep := &recordingReporter{}
	fs, _, root := writeConvFile(t, rep)
	container, metaName, names := chunkNamesOf(t, fs, "a/b.bin")
	if len(names) < 2 {
		t.Fatalf("夹具应产生多分块（got %d）", len(names))
	}
	// 模拟「提交之后丢块」：直接删掉容器里的第 1 个分块。
	victim := names[1]
	if err := os.Remove(filepath.Join(root, filepath.FromSlash(container), victim)); err != nil {
		t.Fatalf("删除分块: %v", err)
	}

	fs.mu.RLock()
	mm := fs.index["a/b.bin"].meta
	fs.mu.RUnlock()
	fs.assertChunksPresent(context.Background(), "a/b.bin", container, metaName, mm)

	got := rep.snapshot()
	if len(got) != 1 {
		t.Fatalf("必须恰好登记 1 条缺失事项：%+v", got)
	}
	if got[0].kind != "blob_chunk_missing" || got[0].path != "a/b.bin" || got[0].retryable {
		t.Fatalf("事项内容不符（需 needs_human + rel）：%+v", got[0])
	}
	if !strings.Contains(got[0].detail, victim) {
		t.Fatalf("detail 应含缺失分块名便于定位：%q", got[0].detail)
	}
}

// TestAssertChunksPresent_AllPresentNoIssue 全部可见 ⇒ 不登记任何事项（防噪声）。
func TestAssertChunksPresent_AllPresentNoIssue(t *testing.T) {
	t.Parallel()
	rep := &recordingReporter{}
	fs, _, _ := writeConvFile(t, rep)
	container, metaName, _ := chunkNamesOf(t, fs, "a/b.bin")
	fs.mu.RLock()
	mm := fs.index["a/b.bin"].meta
	fs.mu.RUnlock()

	fs.assertChunksPresent(context.Background(), "a/b.bin", container, metaName, mm)
	if got := rep.snapshot(); len(got) != 0 {
		t.Fatalf("全部可见时不得登记事项：%+v", got)
	}
}

// TestAssertChunksPresent_ListingFailureSkips 列举失败 ⇒ 跳过（无法判定 ≠ 缺失）。
func TestAssertChunksPresent_ListingFailureSkips(t *testing.T) {
	t.Parallel()
	rep := &recordingReporter{}
	fs, _, _ := writeConvFile(t, rep)
	container, metaName, _ := chunkNamesOf(t, fs, "a/b.bin")
	fs.mu.RLock()
	mm := fs.index["a/b.bin"].meta
	fs.mu.RUnlock()

	// 容器名指向不存在路径 ⇒ 列举失败。
	fs.assertChunksPresent(context.Background(), "a/b.bin", container+"/missing-child", metaName, mm)
	if got := rep.snapshot(); len(got) != 0 {
		t.Fatalf("列举失败时不得报缺失（无法判定）：%+v", got)
	}
}

// TestAssertEntryChunksPresent_SkipsWhenNewContainersCreated 本次写新建了容器 ⇒ 跳过断言
// （新目录树的远端可见性延迟 5–10 分钟 ⇒ 立即断言会误报）。
func TestAssertEntryChunksPresent_SkipsWhenNewContainersCreated(t *testing.T) {
	t.Parallel()
	rep := &recordingReporter{}
	fs, _, root := writeConvFile(t, rep)
	container, metaName, names := chunkNamesOf(t, fs, "a/b.bin")
	// 制造缺失
	if err := os.Remove(filepath.Join(root, filepath.FromSlash(container), names[0])); err != nil {
		t.Fatalf("删除分块: %v", err)
	}
	fs.mu.RLock()
	e := fs.index["a/b.bin"]
	fs.mu.RUnlock()

	wc := writeCtx{rel: "a/b.bin", created: []dirCreation{{}}}
	fs.assertEntryChunksPresent(context.Background(), wc, e)
	if got := rep.snapshot(); len(got) != 0 {
		t.Fatalf("新建容器时不得断言（避免可见性延迟误报）：%+v", got)
	}
	// 对照：没有新建容器 ⇒ 必须报。
	wc2 := writeCtx{rel: "a/b.bin"}
	fs.assertEntryChunksPresent(context.Background(), wc2, e)
	got := rep.snapshot()
	if len(got) != 1 {
		t.Fatalf("容器已存在时应报缺失：%+v", got)
	}
	if !strings.Contains(got[0].detail, metaName) && !strings.Contains(got[0].detail, names[0]) {
		// detail 至少含缺失块名之一（names[0] 或 meta 名）
		t.Fatalf("detail 应含缺失名：%q", got[0].detail)
	}
}

// TestUpdateMetaExtra_AssertsChunks 生产路径接线：meta 重写后若块缺失 ⇒ 立刻登记事项。
func TestUpdateMetaExtra_AssertsChunks(t *testing.T) {
	t.Parallel()
	rep := &recordingReporter{}
	fs, _, root := writeConvFile(t, rep)
	container, _, names := chunkNamesOf(t, fs, "a/b.bin")
	if err := os.Remove(filepath.Join(root, filepath.FromSlash(container), names[0])); err != nil {
		t.Fatalf("删除分块: %v", err)
	}

	if err := fs.UpdateMetaExtra(context.Background(), "a/b.bin", map[string]any{"tag": "x"}); err != nil {
		t.Fatalf("UpdateMetaExtra: %v", err)
	}
	got := rep.snapshot()
	if len(got) != 1 || got[0].kind != "blob_chunk_missing" {
		t.Fatalf("meta 重写后必须断言到缺失并登记事项：%+v", got)
	}
}

// TestAssertChunksPresent_RetriesTransientInvisibility 锁定「疑似缺失先重试，避免可见性延迟误报」。
//
// 生产实测（2026-12-04）：容器**已存在**时列举仍看不到刚写的块（`AAAin49e…` 断言时缺、
// 数分钟后 `BaiduPCS-Go ls` 可见）⇒ 立即报会刷 ERROR，并把 `blob_chunk_missing`
// （needs_human、不可自愈）写进运维清单，**掩盖真正丢失**。
//
// 设计：正常路径（块可见）零额外开销；只有**疑似缺失**才做有界重试（2s/5s）。
func TestAssertChunksPresent_RetriesTransientInvisibility(t *testing.T) {
	// 不能并行：临时缩短重试间隔（包级变量）。
	prev := chunkPresenceRetryDelays
	chunkPresenceRetryDelays = []time.Duration{time.Millisecond, time.Millisecond}
	t.Cleanup(func() { chunkPresenceRetryDelays = prev })

	meta := &shardseal.Meta{Chunks: []shardseal.ChunkInfo{
		{FileName: "chunk-a"}, {FileName: "chunk-b"},
	}}
	// 第一次列举只见 chunk-a（模拟可见性延迟），之后完整。
	lister := &flakyNameLister{missingFirstN: 1, names: []string{"chunk-a", "chunk-b", "meta-x"}}
	fs := newChunkPresenceFS(t, lister)

	rep := &recordingReporter{}
	fs.opts.IssueReporter = rep
	fs.assertChunksPresent(context.Background(), "a/b.bin", "c/d", "meta-x", meta)

	if len(rep.snapshot()) != 0 {
		t.Fatalf("可见性延迟不得登记缺失事项（重试后已可见），实际登记 %d 条", len(rep.snapshot()))
	}
	if lister.calls != 2 {
		t.Fatalf("列举次数 = %d，want 2（首次缺 ⇒ 重试一次）", lister.calls)
	}
}

// TestAssertChunksPresent_ReportsAfterRetriesExhausted 锁定「重试后仍缺 ⇒ 上报」。
func TestAssertChunksPresent_ReportsAfterRetriesExhausted(t *testing.T) {
	prev := chunkPresenceRetryDelays
	chunkPresenceRetryDelays = []time.Duration{time.Millisecond, time.Millisecond}
	t.Cleanup(func() { chunkPresenceRetryDelays = prev })

	meta := &shardseal.Meta{Chunks: []shardseal.ChunkInfo{{FileName: "chunk-a"}, {FileName: "chunk-b"}}}
	// 始终只见 chunk-a ⇒ chunk-b 真缺失。
	lister := &flakyNameLister{missingFirstN: 1 << 20, names: []string{"chunk-a", "meta-x"}}
	fs := newChunkPresenceFS(t, lister)
	rep := &recordingReporter{}
	fs.opts.IssueReporter = rep

	fs.assertChunksPresent(context.Background(), "a/b.bin", "c/d", "meta-x", meta)
	if len(rep.snapshot()) != 1 {
		t.Fatalf("重试耗尽后应登记 1 条缺失事项，实际 %d", len(rep.snapshot()))
	}
	// 首次 + 两次重试 = 3 次列举。
	if lister.calls != 3 {
		t.Fatalf("列举次数 = %d，want 3", lister.calls)
	}
}

// flakyNameLister 是「前 N 次列举少返回一个名字」的假 FS（模拟上传可见性延迟）。
type flakyNameLister struct {
	syncpkg.FS    // 嵌入接口：只实现用到的方法（其余调用即 panic，测试不会走到）
	names         []string
	missingFirstN int
	calls         int
}

func (f *flakyNameLister) ListDirNames(_ context.Context, _ string) ([]syncpkg.Entry, error) {
	f.calls++
	out := make([]syncpkg.Entry, 0, len(f.names))
	for i, n := range f.names {
		// 前 missingFirstN 次少返回**最后一个**名字，模拟「刚写还没可见」。
		if i == len(f.names)-1 && f.calls <= f.missingFirstN {
			continue
		}
		out = append(out, syncpkg.Entry{Name: n})
	}
	return out, nil
}

func (f *flakyNameLister) ListDir(ctx context.Context, dir string) ([]syncpkg.Entry, error) {
	return f.ListDirNames(ctx, dir)
}

// newChunkPresenceFS 构造一个只用于断言的 SecretdataFS（inner 注入假列举器）。
func newChunkPresenceFS(t *testing.T, lister *flakyNameLister) *SecretdataFS {
	t.Helper()
	return &SecretdataFS{inner: lister, opts: Options{VolumeName: "vol1", Algorithm: testAlgo}}
}
