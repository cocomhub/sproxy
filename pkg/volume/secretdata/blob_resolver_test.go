// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import (
	"bytes"
	"errors"
	"path"
	"strconv"
	"testing"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// newBlobResolverFS 构造带 VolumeName 的 secretdata FS（小块策略，便于一个文件多 chunk）。
func newBlobResolverFS(t *testing.T) *SecretdataFS {
	t.Helper()
	fs, err := NewFS(syncpkg.NewLocalFS(t.TempDir(), nil), Options{
		Secret:     []byte("test-secret-key-000"),
		Algorithm:  testAlgo,
		VolumeName: "baidu",
		Block:      shardseal.BlockPolicy{Mode: "random", Min: 64, Max: 128, BlockletMode: "fixed", BlockletMin: 32, BlockletMax: 64},
		TempDir:    t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	return fs
}

// firstChunkBlob 返回 rel 的第一个 chunk 的物理路径与 chunk 元数据。
func firstChunkBlob(t *testing.T, fs *SecretdataFS, rel string) (string, *shardseal.Meta, int) {
	t.Helper()
	fs.mu.RLock()
	e := fs.index[rel]
	fs.mu.RUnlock()
	if e == nil {
		t.Fatalf("索引中缺少 %q", rel)
	}
	if err := fs.ensureEntryMeta(t.Context(), e); err != nil {
		t.Fatalf("ensureEntryMeta: %v", err)
	}
	m, _, _, ok := fs.entryMetaSnapshot(e)
	if !ok || m == nil {
		t.Fatal("meta 未加载")
	}
	if len(m.Chunks) == 0 {
		t.Fatal("meta 无 chunks")
	}
	fs.mu.RLock()
	seg := fs.dataSeg(e)
	fs.mu.RUnlock()
	return path.Join(seg, m.Chunks[0].FileName), m, len(m.Chunks)
}

// TestResolveBlob_MapsToLogicalFileAndRanges 锁定：物理 blob → 原始文件 + chunk + 区间表。
func TestResolveBlob_MapsToLogicalFileAndRanges(t *testing.T) {
	t.Parallel()
	fs := newBlobResolverFS(t)
	rel := "jav/makers/example/EXAMPLE-001/EXAMPLE-001.mp4"
	data := bytes.Repeat([]byte("0123456789abcdef"), 40) // 640 B
	if err := fs.WriteFile(t.Context(), syncpkg.LogicalKey{}, rel, bytes.NewReader(data), int64(len(data)), 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	blobPath, m, nChunks := firstChunkBlob(t, fs, rel)
	mapping, err := fs.ResolveBlob(t.Context(), blobPath)
	if err != nil {
		t.Fatalf("ResolveBlob(%q): %v", blobPath, err)
	}
	if mapping.LogicalVolume != "baidu" || mapping.LogicalPath != rel {
		t.Fatalf("mapping = %+v, want baidu:%s", mapping, rel)
	}
	if mapping.FileSize != int64(len(data)) {
		t.Fatalf("file size = %d, want %d", mapping.FileSize, len(data))
	}
	if mapping.ChunkIndex != m.Chunks[0].Index || mapping.ChunkOffset != m.Chunks[0].Offset ||
		mapping.ChunkOrigSize != m.Chunks[0].OrigSize {
		t.Fatalf("chunk 映射 = %+v, want %+v", mapping, m.Chunks[0])
	}
	if nChunks > 1 {
		t.Logf("文件共 %d 个 chunk（多 chunk 场景由第一个覆盖）", nChunks)
	}
	if len(mapping.Ranges) == 0 {
		t.Fatal("区间表为空（blocklet 映射必须存在）")
	}
	for _, r := range mapping.Ranges {
		if r.EncSize <= 0 || r.OrigSize <= 0 {
			t.Fatalf("非法区间: %+v", r)
		}
		if r.OrigOffset < 0 || r.OrigOffset+r.OrigSize > mapping.FileSize {
			t.Fatalf("区间越出文件: %+v file=%d", r, mapping.FileSize)
		}
		if r.EncOffset < 0 {
			t.Fatalf("密文偏移为负: %+v", r)
		}
	}
	// 首个 blocklet 应从原文件 0 开始（fixed 策略）。
	if mapping.Ranges[0].OrigOffset != 0 {
		t.Fatalf("首个 blocklet 起点 = %d, want 0", mapping.Ranges[0].OrigOffset)
	}
}

// TestResolveBlob_AfterFileRenameReturnsNewLogicalPath 锁定：文件改名后物理分块不变，但解析结果必须指向新逻辑路径（e.rel 随索引键迁移）。
func TestResolveBlob_AfterFileRenameReturnsNewLogicalPath(t *testing.T) {
	t.Parallel()
	fs := newBlobResolverFS(t)
	oldRel := "a/old.bin"
	newRel := "a/new.bin"
	data := bytes.Repeat([]byte("abcdef0123456789"), 40)
	if err := fs.WriteFile(t.Context(), syncpkg.LogicalKey{}, oldRel, bytes.NewReader(data), int64(len(data)), 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	blobPath, _, _ := firstChunkBlob(t, fs, oldRel)
	if err := fs.Rename(t.Context(), oldRel, newRel); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	mapping, err := fs.ResolveBlob(t.Context(), blobPath)
	if err != nil {
		t.Fatalf("ResolveBlob(%q): %v", blobPath, err)
	}
	if mapping.LogicalPath != newRel {
		t.Fatalf("LogicalPath = %q, want %q", mapping.LogicalPath, newRel)
	}
}

// TestResolveBlob_AfterDirRenameReturnsNewLogicalPath 锁定：目录改名迁移索引键后，子树内条目的解析路径必须同步到新前缀。
func TestResolveBlob_AfterDirRenameReturnsNewLogicalPath(t *testing.T) {
	t.Parallel()
	fs := newBlobResolverFS(t)
	oldRel := "dirOld/f.bin"
	newRel := "dirNew/f.bin"
	data := bytes.Repeat([]byte("0123456789abcdef"), 40)
	if err := fs.WriteFile(t.Context(), syncpkg.LogicalKey{}, oldRel, bytes.NewReader(data), int64(len(data)), 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	blobPath, _, _ := firstChunkBlob(t, fs, oldRel)
	if err := fs.Rename(t.Context(), "dirOld", "dirNew"); err != nil {
		t.Fatalf("Rename dir: %v", err)
	}
	mapping, err := fs.ResolveBlob(t.Context(), blobPath)
	if err != nil {
		t.Fatalf("ResolveBlob(%q): %v", blobPath, err)
	}
	if mapping.LogicalPath != newRel {
		t.Fatalf("LogicalPath = %q, want %q", mapping.LogicalPath, newRel)
	}
}

// TestResolveBlob_UnknownBlobAndMissingMeta 锁定降级原因（不静默成功）。
func TestResolveBlob_UnknownBlobAndMissingMeta(t *testing.T) {
	t.Parallel()
	fs := newBlobResolverFS(t)
	rel := "jav/makers/example/EXAMPLE-002/EXAMPLE-002.mp4"
	data := bytes.Repeat([]byte("x"), 200)
	if err := fs.WriteFile(t.Context(), syncpkg.LogicalKey{}, rel, bytes.NewReader(data), int64(len(data)), 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	blobPath, _, _ := firstChunkBlob(t, fs, rel)

	// 同容器但文件名不存在 ⇒ not_found。
	unknown := path.Join(path.Dir(blobPath), "ffffffffffffffffffffffffffffffff")
	if _, err := fs.ResolveBlob(t.Context(), unknown); !errors.Is(err, syncpkg.ErrBlobUnresolved) {
		t.Fatalf("未知 blob err = %v, want ErrBlobUnresolved", err)
	} else {
		var rerr *syncpkg.BlobResolveError
		if !errors.As(err, &rerr) || rerr.Reason != "not_found" {
			t.Fatalf("未知 blob reason = %+v, want not_found", err)
		}
	}
	// 完全无关的容器 ⇒ not_found。
	if _, err := fs.ResolveBlob(t.Context(), "s/zz/zz/deadbeef"); !errors.Is(err, syncpkg.ErrBlobUnresolved) {
		t.Fatalf("无关容器 err = %v, want ErrBlobUnresolved", err)
	}
	// 空路径 ⇒ not_found（不 panic）。
	if _, err := fs.ResolveBlob(t.Context(), "/"); !errors.Is(err, syncpkg.ErrBlobUnresolved) {
		t.Fatalf("空路径 err = %v, want ErrBlobUnresolved", err)
	}
}

// TestResolveBlob_TooManyCandidates 锁定候选上限（避免一次查询加载上百份 meta）。
func TestResolveBlob_TooManyCandidates(t *testing.T) {
	t.Parallel()
	fs := newBlobResolverFS(t)
	rel := "jav/makers/example/EXAMPLE-003/EXAMPLE-003.mp4"
	data := bytes.Repeat([]byte("y"), 100)
	if err := fs.WriteFile(t.Context(), syncpkg.LogicalKey{}, rel, bytes.NewReader(data), int64(len(data)), 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	blobPath, _, _ := firstChunkBlob(t, fs, rel)
	dir := path.Dir(blobPath)

	// 直接向索引注入同容器候选（同包测试可访问内部结构），超过上限。
	fs.mu.Lock()
	for i := range blobResolveMaxCandidates + 1 {
		rel := path.Join("synthetic", strconv.Itoa(i))
		fs.index[rel] = &metaEntry{rel: rel, dirSeg: dir, size: 1}
	}
	fs.mu.Unlock()
	if _, err := fs.ResolveBlob(t.Context(), blobPath); !errors.Is(err, syncpkg.ErrBlobUnresolved) {
		t.Fatalf("候选超限 err = %v, want ErrBlobUnresolved", err)
	} else {
		var rerr *syncpkg.BlobResolveError
		if !errors.As(err, &rerr) || rerr.Reason != "too_many_candidates" {
			t.Fatalf("reason = %+v, want too_many_candidates", err)
		}
	}
}

// TestBlobRanges_SkipsUnusedBlocklets 锁定区间投影跳过 padding/未使用段。
func TestBlobRanges_SkipsUnusedBlocklets(t *testing.T) {
	t.Parallel()
	bs := []shardseal.BlockletInfo{
		{Offset: 0, Size: 10, EncOffset: 0, EncSize: 30, Used: true},
		{Offset: 10, Size: 5, EncOffset: 30, EncSize: 15, Used: false}, // padding
		{Offset: 15, Size: 7, EncOffset: 45, EncSize: 21, Used: true},
	}
	got := blobRanges(bs)
	if len(got) != 2 {
		t.Fatalf("ranges = %+v, want 2（跳过 padding）", got)
	}
	if got[0].EncOffset != 0 || got[0].OrigOffset != 0 || got[0].OrigSize != 10 {
		t.Fatalf("ranges[0] = %+v", got[0])
	}
	if got[1].EncOffset != 45 || got[1].OrigOffset != 15 || got[1].OrigSize != 7 {
		t.Fatalf("ranges[1] = %+v", got[1])
	}
}

// TestResolveBlob_ImplementsCapability 锁定能力断言（装配层据此登记）。
func TestResolveBlob_ImplementsCapability(t *testing.T) {
	t.Parallel()
	fs := newBlobResolverFS(t)
	if syncpkg.AssertBlobToLogical(fs) == nil {
		t.Fatal("SecretdataFS 应实现 BlobToLogicalResolver")
	}
}

// TestResolveBlob_NestedContainerPath 锁定**多级嵌套容器**的解析（2026-12-01 生产缺陷）：
// 分块落在最内层容器，物理路径形如 `a/b/c/<blob>`；此前只按 `path.Dir(blob)` 精确匹配 ⇒
// 只匹配最内层那一级，深层结构下解析失败（生产 6 条里 5 条 not_found）。
func TestResolveBlob_NestedContainerPath(t *testing.T) {
	t.Parallel()
	fs := newBlobResolverFS(t)
	rel := "jav/makers/example/EXAMPLE-009/EXAMPLE-009.mp4"
	data := bytes.Repeat([]byte("z"), 128)
	if err := fs.WriteFile(t.Context(), syncpkg.LogicalKey{}, rel, bytes.NewReader(data), int64(len(data)), 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	blobPath, _, _ := firstChunkBlob(t, fs, rel)

	// 构造深一层前缀（模拟生产的多级嵌套容器）：把条目 dataSeg 改到 `<seg>/lvl1/lvl2`。
	fs.mu.Lock()
	e := fs.index[rel]
	deepSeg := e.dirSeg + "/lvl1/lvl2"
	e.dataDir = deepSeg
	fs.mu.Unlock()

	deepBlob := path.Join(deepSeg, path.Base(blobPath))
	mapping, err := fs.ResolveBlob(t.Context(), deepBlob)
	if err != nil {
		t.Fatalf("嵌套容器解析应成功（自底向上匹配），got %v", err)
	}
	if mapping.LogicalPath != rel {
		t.Fatalf("映射路径 = %q, want %q", mapping.LogicalPath, rel)
	}
	// 说明：本用例把条目的 dataSeg 改到了深层前缀，因此「原路径」已不再是该条目的物理位置，
	// 不应再断言它可解析（旧布局的解析由其它用例覆盖）。
	// 完全无关路径仍 not_found（不因放宽匹配而误命中）。
	if _, err := fs.ResolveBlob(t.Context(), "zz/yy/deadbeef"); !errors.Is(err, syncpkg.ErrBlobUnresolved) {
		t.Fatalf("无关路径应 ErrBlobUnresolved, got %v", err)
	}
}
