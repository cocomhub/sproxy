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

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// writeConvFile 在收敛档 FS 上写一个多分块文件，返回 (fs, rel, container, metaName, 全部分块名)。
func writeConvFile(t *testing.T, rep IssueReporter) (*SecretdataFS, *syncpkg.LocalFS, string) {
	t.Helper()
	root := t.TempDir()
	inner := syncpkg.NewLocalFS(root, nil)
	fs, err := NewFS(inner, Options{
		Secret:        convTestSecret,
		Algorithm:     shardseal.AlgorithmNameConvergent,
		Block:         shardseal.BlockPolicy{Mode: "random", Min: 64, Max: 128},
		TempDir:       t.TempDir(),
		IssueReporter: rep,
		VolumeName:    "vol1",
	})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	payload := bytes.Repeat([]byte("chunk-presence-"), 40<<10)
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
