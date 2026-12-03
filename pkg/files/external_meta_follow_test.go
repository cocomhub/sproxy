// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// external_meta_follow_test.go 钉住「外部卷写同卷侧车 meta」
// （2026-12 用户裁定：**meta 必须跟随数据**——否则文件在远端、元数据只在服务器本地，
// 本地数据清理/重建后元数据（含标签）即丢失）。

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files/meta"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/testutil"
)

// metaCapableSink 是暴露 `MetaFS` 的替身（真实后端 baidupcs/s3 都有 Rename，故能原子写）。
type metaCapableSink struct {
	*fakeExternalSink
	fs syncpkg.FS
}

func (m *metaCapableSink) MetaFS() syncpkg.FS { return m.fs }

func newMetaCapableSink(t *testing.T) (*metaCapableSink, string) {
	t.Helper()
	dir := t.TempDir()
	return &metaCapableSink{fakeExternalSink: newFakeExternalSink(), fs: syncpkg.NewLocalFS(dir, nil)}, dir
}

// readMetaAt 读 dir 下指定 meta 相对路径的字节。
func readMetaAt(t *testing.T, dir, mrel string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(mrel)))
	if err != nil {
		t.Fatalf("读 %s: %v", mrel, err)
	}
	return b
}

// TestWriteExternalMetaSidecar_ValidSingleChunk 复用整文件 SHA-256 产出**合法**单块 meta。
func TestWriteExternalMetaSidecar_ValidSingleChunk(t *testing.T) {
	t.Parallel()
	sink, dir := newMetaCapableSink(t)
	s := &Service{}
	body := "external-meta-follow"
	sum := sha256Hex([]byte(body))

	s.writeExternalMetaSidecar(context.Background(), testutil.DiscardLogger(), sink,
		"user/x.txt", sum, int64(len(body)), 0)

	raw := readMetaAt(t, dir, meta.MetaPath("user/x.txt"))
	fm, uerr := meta.Unmarshal(raw)
	if uerr != nil {
		t.Fatalf("meta 应通过 Unmarshal/Validate: %v", uerr)
	}
	if fm.TotalSHA256 != sum {
		t.Fatalf("TotalSHA256 = %q, want %q（必须复用上传时算好的哈希，不额外读一遍）", fm.TotalSHA256, sum)
	}
	if fm.Size != int64(len(body)) {
		t.Fatalf("Size = %d, want %d", fm.Size, int64(len(body)))
	}
	if len(fm.Chunks) != 1 || fm.Chunks[0].Size != int64(len(body)) {
		t.Fatalf("应为单块 meta, got %d 块", len(fm.Chunks))
	}
}

// TestWriteExternalMetaSidecar_EmptyFile 空文件：合法形态是**无分块**（Validate 语义）。
func TestWriteExternalMetaSidecar_EmptyFile(t *testing.T) {
	t.Parallel()
	sink, dir := newMetaCapableSink(t)
	s := &Service{}
	emptySum := sha256Hex(nil)

	s.writeExternalMetaSidecar(context.Background(), testutil.DiscardLogger(), sink, "user/e.bin", emptySum, 0, 0)

	raw := readMetaAt(t, dir, meta.MetaPath("user/e.bin"))
	fm, uerr := meta.Unmarshal(raw)
	if uerr != nil {
		t.Fatalf("空文件 meta 应合法: %v", uerr)
	}
	if len(fm.Chunks) != 0 {
		t.Fatalf("空文件不应有分块, got %d", len(fm.Chunks))
	}
}

// TestWriteExternalMetaSidecar_SkipWhenNoChecksum 无 checksum（异常路径）⇒ 跳过，不写坏 meta。
func TestWriteExternalMetaSidecar_SkipWhenNoChecksum(t *testing.T) {
	t.Parallel()
	sink, dir := newMetaCapableSink(t)
	s := &Service{}
	s.writeExternalMetaSidecar(context.Background(), testutil.DiscardLogger(), sink, "user/n.txt", "", 1, 0)
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(meta.MetaPath("user/n.txt")))); !os.IsNotExist(err) {
		t.Fatalf("无 checksum 时不应写 meta, stat err = %v", err)
	}
}

// recMetaFS 记录写/改名调用（验证 meta 写入是**原子替换**：tmp → rename 覆盖）。
type recMetaFS struct {
	syncpkg.FS
	writes  []string
	renames [][2]string
}

func (r *recMetaFS) WriteFile(ctx context.Context, key syncpkg.LogicalKey, path string, rd io.Reader, size, mtime int64) error {
	r.writes = append(r.writes, path)
	return r.FS.WriteFile(ctx, key, path, rd, size, mtime)
}

func (r *recMetaFS) Rename(ctx context.Context, from, to string) error {
	r.renames = append(r.renames, [2]string{from, to})
	return r.FS.Rename(ctx, from, to)
}

// TestWriteExternalMetaSidecar_AtomicReplace **用户的强制要求**：绝不直接覆盖目标路径，
// 必须写临时文件 → Rename 覆盖（中断时旧 meta 不受损）。
func TestWriteExternalMetaSidecar_AtomicReplace(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	rec := &recMetaFS{FS: syncpkg.NewLocalFS(dir, nil)}
	sink := &metaCapableSink{fakeExternalSink: newFakeExternalSink(), fs: rec}
	s := &Service{}
	body := "atomic-meta"

	s.writeExternalMetaSidecar(context.Background(), testutil.DiscardLogger(), sink,
		"user/a.txt", sha256Hex([]byte(body)), int64(len(body)), 0)

	if len(rec.writes) != 1 {
		t.Fatalf("应恰好 1 次 WriteFile, got %d: %v", len(rec.writes), rec.writes)
	}
	if !strings.HasSuffix(rec.writes[0], ".tmp") {
		t.Fatalf("必须写临时文件（以 .tmp 结尾）, got %q", rec.writes[0])
	}
	if len(rec.renames) != 1 {
		t.Fatalf("应恰好 1 次 Rename, got %d: %v", len(rec.renames), rec.renames)
	}
	if rec.renames[0][0] != rec.writes[0] {
		t.Fatalf("Rename 源应为临时文件, got %v", rec.renames[0])
	}
	if rec.renames[0][1] != meta.MetaPath("user/a.txt") {
		t.Fatalf("Rename 目标应为正式 meta 路径, got %q", rec.renames[0][1])
	}
}

// TestWriteExternalMetaSidecar_SkipWithoutFS 无 MetaFS（无 Rename 能力）⇒ 跳过，
// **绝不退化为直写**（用户要求：中断不得破坏原始 meta）。
func TestWriteExternalMetaSidecar_SkipWithoutFS(t *testing.T) {
	t.Parallel()
	sink := newFakeExternalSink() // 不实现 MetaFS
	s := &Service{}
	s.writeExternalMetaSidecar(context.Background(), testutil.DiscardLogger(), sink,
		"user/x.txt", sha256Hex([]byte("x")), 1, 0)
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if len(sink.files) != 0 {
		t.Fatalf("无原子能力时应跳过，不得直写, got %v", sink.files)
	}
}

// nativeMetaSink 的 `MetaFS` **自带原生 meta**（secretdata / trusted 形态）。
type nativeMetaSink struct {
	*metaCapableSink
	nat *fakeNative
}

func (n *nativeMetaSink) MetaFS() syncpkg.FS { return fakeNativeFS{nat: n.nat} }

// TestWriteExternalMetaSidecar_SkipsNativeMetaVolume 是**缺陷 2 的回归锁**（2026-12 真机实测）：
// 卷自带原生 meta ⇒ 必须**跳过**额外 `.meta`，否则必然失败并刷
// `外部卷 meta 原子写入失败（trusted: meta 桶不可达）` WARN，且留下无人读取的垃圾。
func TestWriteExternalMetaSidecar_SkipsNativeMetaVolume(t *testing.T) {
	t.Parallel()
	base, dir := newMetaCapableSink(t)
	sink := &nativeMetaSink{metaCapableSink: base, nat: &fakeNative{}}
	env := newDirsEnv(t)
	logger := testutil.DiscardLogger()

	env.svc.writeExternalMetaSidecar(context.Background(), logger, sink, "user/testdata/x.bin",
		strings.Repeat("a", 64), 3, 0)

	mrel := meta.MetaPath("user/testdata/x.bin")
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(mrel))); err == nil {
		t.Fatalf("原生 meta 卷不得写额外 .meta（%s 不应存在）", mrel)
	}
}

// TestWriteExternalMetaSidecar_WritesForPlainExternalFS 反证：**无**原生 meta 的卷仍必须写
// （否则"跳过"会退化成"全都不写"）。
func TestWriteExternalMetaSidecar_WritesForPlainExternalFS(t *testing.T) {
	t.Parallel()
	sink, dir := newMetaCapableSink(t)
	env := newDirsEnv(t)
	logger := testutil.DiscardLogger()

	env.svc.writeExternalMetaSidecar(context.Background(), logger, sink, "user/testdata/x.bin",
		strings.Repeat("a", 64), 3, 0)

	mrel := meta.MetaPath("user/testdata/x.bin")
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(mrel))); err != nil {
		t.Fatalf("裸外部卷必须写 .meta（%s）: %v", mrel, err)
	}
}
