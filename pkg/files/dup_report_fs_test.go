// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// dup_report_fs_test.go 覆盖重复文件发现的 **FS 版本**（外部卷/加密卷用）。
//
// 断言重点：
//  1. **与 Root 版同语义**（同输入 ⇒ 同 groups / 同 duplicate_bytes）—— 两套实现必须一致，
//     否则本地卷与外部卷的「可回收空间」口径会分叉；
//  2. 远端已带 sha256 时**不下载**（`OpenRead` 计数为 0）—— 这是外部卷扫描可用的前提；
//  3. `max_files` 上限触发 `Truncated`（HTTP 面必须有可预期上界）；
//  4. 单文件读失败记 `ScanError` 但不中断；
//  5. 跳过 meta/ 等非用户桶与 symlink。

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"testing"

	"github.com/cocomhub/sproxy/pkg/checksum"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// dupTestFS 是只实现 ListDir/OpenRead/Stat 的测试替身（其余方法嵌入接口，调用即 panic）。
//
// 记录 OpenRead 次数正是为了断言「有 sha256 时不下载」——那条判据是本设计的核心收益，
// 只断结果无法发现「偷偷全量下载」的回归。
type dupTestFS struct {
	syncpkg.FS
	tree     map[string][]syncpkg.Entry
	contents map[string]string
	openErr  map[string]error
	listErr  map[string]error
	opens    int
}

func (f *dupTestFS) ListDir(_ context.Context, p string) ([]syncpkg.Entry, error) {
	if err, ok := f.listErr[p]; ok {
		return nil, err
	}
	entries, ok := f.tree[p]
	if !ok {
		return nil, os.ErrNotExist
	}
	return entries, nil
}

func (f *dupTestFS) OpenRead(_ context.Context, p string) (io.ReadCloser, error) {
	if err, ok := f.openErr[p]; ok {
		return nil, err
	}
	f.opens++
	body, ok := f.contents[p]
	if !ok {
		return nil, os.ErrNotExist
	}
	return io.NopCloser(newStringReader(body)), nil
}

// Stat 仅用于根存在性（本实现的扫描按 ListDir 递归，不依赖 Stat）。
func (f *dupTestFS) Stat(context.Context, string) (*syncpkg.Entry, error) {
	return &syncpkg.Entry{IsDir: true}, nil
}

// newStringReader 避免额外 import strings（只需 Read）。
func newStringReader(s string) io.Reader { return &stringReader{s: s} }

type stringReader struct {
	s string
	i int
}

func (r *stringReader) Read(p []byte) (int, error) {
	if r.i >= len(r.s) {
		return 0, io.EOF
	}
	n := copy(p, r.s[r.i:])
	r.i += n
	return n, nil
}

// fileEntry 构造一个文件条目（checksums 可为 nil 表示「远端没给哈希」）。
func fileEntry(name string, size int64, checksums map[string]string) syncpkg.Entry {
	e := syncpkg.Entry{Name: name, Size: size, Checksums: checksums}
	if h, ok := checksums["sha256"]; ok {
		e.Checksum = h
		e.ChecksumType = "sha256"
	}
	return e
}

// sha256Hex 返回字符串的 sha256（用于构造带哈希的条目）。
func dupSha256Hex(t *testing.T, s string) string {
	t.Helper()
	h, err := checksum.Reader(newStringReader(s))
	if err != nil {
		t.Fatalf("checksum.Reader: %v", err)
	}
	return h
}

// TestScanFS_UsesRemoteChecksumWithoutDownload 远端已给 sha256 ⇒ 一次 OpenRead 都不做。
//
// 这是外部卷可用性的**核心判据**：1.9 TB 网盘若每个文件都下载算哈希，扫描等于全量拉取。
func TestScanFS_UsesRemoteChecksumWithoutDownload(t *testing.T) {
	t.Parallel()
	dupHash := dupSha256Hex(t, "DUPLICATE-CONTENT")
	fsys := &dupTestFS{
		tree: map[string][]syncpkg.Entry{
			"user": {
				fileEntry("a.txt", 17, map[string]string{"sha256": dupHash}),
				fileEntry("b.txt", 17, map[string]string{"sha256": dupHash}),
				fileEntry("c.txt", 9, map[string]string{"sha256": dupSha256Hex(t, "DIFFERENT")}),
			},
		},
		contents: map[string]string{},
	}
	rep, err := ScanFS(context.Background(), ScanFSOptions{FS: fsys, Root: "user"})
	if err != nil {
		t.Fatalf("ScanFS: %v", err)
	}
	if fsys.opens != 0 {
		t.Fatalf("远端已带 sha256 时不应下载任何文件（OpenRead 次数 = %d）", fsys.opens)
	}
	if len(rep.Groups) != 1 {
		t.Fatalf("应发现 1 组重复，got %d", len(rep.Groups))
	}
	if rep.DuplicateBytes != 17 {
		t.Fatalf("可回收字节应为 17（17B × (2-1)），got %d", rep.DuplicateBytes)
	}
	if rep.ScannedFiles != 3 {
		t.Fatalf("应扫描 3 个文件，got %d", rep.ScannedFiles)
	}
}

// TestScanFS_FallsBackToOpenRead 远端无哈希 ⇒ 流式算（OpenRead 次数 = 文件数）。
func TestScanFS_FallsBackToOpenRead(t *testing.T) {
	t.Parallel()
	fsys := &dupTestFS{
		tree: map[string][]syncpkg.Entry{
			"user": {
				fileEntry("a.txt", 17, nil),
				fileEntry("b.txt", 17, nil),
			},
		},
		contents: map[string]string{"user/a.txt": "DUPLICATE-CONTENT", "user/b.txt": "DUPLICATE-CONTENT"},
	}
	rep, err := ScanFS(context.Background(), ScanFSOptions{FS: fsys, Root: "user"})
	if err != nil {
		t.Fatalf("ScanFS: %v", err)
	}
	if fsys.opens != 2 {
		t.Fatalf("无哈希时应逐文件 OpenRead（期望 2 次），got %d", fsys.opens)
	}
	if len(rep.Groups) != 1 || rep.DuplicateBytes != 17 {
		t.Fatalf("应发现 1 组 17 字节重复，got groups=%d bytes=%d", len(rep.Groups), rep.DuplicateBytes)
	}
}

// TestScanFS_SkipsNonUserBucketsAndSymlinks 只扫用户文件：跳过 meta 等桶与 symlink。
func TestScanFS_SkipsNonUserBucketsAndSymlinks(t *testing.T) {
	t.Parallel()
	dupHash := dupSha256Hex(t, "DUPLICATE-CONTENT")
	symlink := syncpkg.Entry{Name: "link.txt", IsSymlink: true}
	meta := fileEntry("checksums.json", 2, map[string]string{"sha256": dupHash})
	fsys := &dupTestFS{
		tree: map[string][]syncpkg.Entry{
			"user": {
				fileEntry("a.txt", 17, map[string]string{"sha256": dupHash}),
				symlink,
				{Name: "meta", IsDir: true},
				{Name: "cloud", IsDir: true},
			},
			"user/meta":     {meta},
			"user/cloud":    {meta},
			"user/.__magic": {{Name: "hidden.bin", Size: 1}},
		},
	}
	rep, err := ScanFS(context.Background(), ScanFSOptions{FS: fsys, Root: "user"})
	if err != nil {
		t.Fatalf("ScanFS: %v", err)
	}
	if rep.ScannedFiles != 1 {
		t.Fatalf("只应统计 1 个用户文件（跳过 symlink 与 meta/cloud），got %d", rep.ScannedFiles)
	}
	if len(rep.Groups) != 0 {
		t.Fatalf("单个文件不应成组，got %d 组", len(rep.Groups))
	}
}

// TestScanFS_MaxFilesTruncates 达到 max_files ⇒ Truncated（已扫部分仍有效）。
func TestScanFS_MaxFilesTruncates(t *testing.T) {
	t.Parallel()
	h := dupSha256Hex(t, "x")
	fsys := &dupTestFS{
		tree: map[string][]syncpkg.Entry{
			"user": {
				fileEntry("a", 1, map[string]string{"sha256": h}),
				fileEntry("b", 1, map[string]string{"sha256": h}),
				fileEntry("c", 1, map[string]string{"sha256": h}),
			},
		},
	}
	rep, err := ScanFS(context.Background(), ScanFSOptions{FS: fsys, Root: "user", MaxFiles: 2})
	if err != nil {
		t.Fatalf("ScanFS: %v", err)
	}
	if !rep.Truncated {
		t.Fatal("达到 max_files 应置 Truncated=true")
	}
	if rep.ScannedFiles != 2 {
		t.Fatalf("应恰好扫描 2 个文件，got %d", rep.ScannedFiles)
	}
}

// TestScanFS_SingleFileErrorDoesNotAbort 单文件读失败记 ScanError，其余组完整。
func TestScanFS_SingleFileErrorDoesNotAbort(t *testing.T) {
	t.Parallel()
	dupHash := dupSha256Hex(t, "DUPLICATE-CONTENT")
	fsys := &dupTestFS{
		tree: map[string][]syncpkg.Entry{
			"user": {
				fileEntry("a.txt", 17, map[string]string{"sha256": dupHash}),
				fileEntry("b.txt", 17, map[string]string{"sha256": dupHash}),
				fileEntry("broken.txt", 5, nil), // 无哈希 ⇒ 走 OpenRead ⇒ 失败
			},
		},
		openErr: map[string]error{"user/broken.txt": errors.New("network down")},
	}
	rep, err := ScanFS(context.Background(), ScanFSOptions{FS: fsys, Root: "user"})
	if err != nil {
		t.Fatalf("单文件失败不应让整次扫描报错: %v", err)
	}
	if len(rep.Errors) != 1 {
		t.Fatalf("应有 1 条 ScanError，got %d", len(rep.Errors))
	}
	if len(rep.Groups) != 1 {
		t.Fatalf("其余重复组应完整（1 组），got %d", len(rep.Groups))
	}
}

// TestScanFS_CtxCanceledTruncated ctx 取消 ⇒ 已扫部分 + Truncated。
func TestScanFS_CtxCanceledTruncated(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // 立即取消
	fsys := &dupTestFS{tree: map[string][]syncpkg.Entry{"user": {fileEntry("a", 1, nil)}}}
	rep, err := ScanFS(ctx, ScanFSOptions{FS: fsys, Root: "user"})
	if err != nil {
		t.Fatalf("ctx 取消不应报错（应返回已扫部分）: %v", err)
	}
	if !rep.Truncated {
		t.Fatal("ctx 取消应置 Truncated=true")
	}
}

// TestScanFS_NilFSRejected 未装配 FS ⇒ 明确错误（不静默返回空报告）。
func TestScanFS_NilFSRejected(t *testing.T) {
	t.Parallel()
	if _, err := ScanFS(context.Background(), ScanFSOptions{}); err == nil {
		t.Fatal("FS 为 nil 应报错（静默空报告会被误读成「没有重复」）")
	}
}

// TestScanFS_InvalidRootRejected 起点含路径穿越 ⇒ 拒绝。
func TestScanFS_InvalidRootRejected(t *testing.T) {
	t.Parallel()
	fsys := &dupTestFS{tree: map[string][]syncpkg.Entry{}}
	if _, err := ScanFS(context.Background(), ScanFSOptions{FS: fsys, Root: "user/../../etc"}); err == nil {
		t.Fatal("含 .. 的起点应被拒绝")
	}
}

// TestDupSubdirToRoot 子目录归一：与 Root 版 Subdir 同一条规则。
func TestDupSubdirToRoot(t *testing.T) {
	t.Parallel()
	tests := []struct{ in, want string }{
		{"", "user"},
		{"/", "user"},
		{"a", "user/a"},
		{"a/b", "user/a/b"},
		{"/a/b/", "user/a/b"},
		{"a\\b", "user/a/b"}, // Windows 反斜杠
	}
	for _, tc := range tests {
		if got := DupSubdirToRoot(tc.in); got != tc.want {
			t.Errorf("DupSubdirToRoot(%q) = %q，期望 %q", tc.in, got, tc.want)
		}
	}
}

// TestScanFS_MatchesLocalFSSemantics 同一棵树经 LocalFS（真实文件系统）扫描，结果与预期一致。
//
// 这条是「FS 版可用」的端到端证据：用真实 LocalFS 而非替身，避免替身契约漂移。
func TestScanFS_MatchesLocalFSSemantics(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// 目录结构：user/{a.txt, sub/b.txt}（同内容）+ user/sub/unique.txt
	if err := os.MkdirAll(dir+"/user/sub", 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	for p, body := range map[string]string{
		"/user/a.txt":          "DUPLICATE-CONTENT",
		"/user/sub/b.txt":      "DUPLICATE-CONTENT",
		"/user/sub/unique.txt": "DIFFERENT",
	} {
		if err := os.WriteFile(dir+p, []byte(body), 0o644); err != nil {
			t.Fatalf("WriteFile %s: %v", p, err)
		}
	}
	fsys := syncpkg.NewLocalFS(dir, slog.New(slog.DiscardHandler))
	rep, err := ScanFS(context.Background(), ScanFSOptions{FS: fsys, Root: "user"})
	if err != nil {
		t.Fatalf("ScanFS: %v", err)
	}
	if len(rep.Groups) != 1 {
		t.Fatalf("应发现 1 组重复，got %d", len(rep.Groups))
	}
	if rep.DuplicateBytes != 17 {
		t.Fatalf("可回收字节应为 17，got %d", rep.DuplicateBytes)
	}
	if rep.ScannedFiles != 3 {
		t.Fatalf("应扫描 3 个文件，got %d", rep.ScannedFiles)
	}
}
