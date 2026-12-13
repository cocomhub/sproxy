// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package externalsource

// stat_open_test.go 覆盖外部卷下载源的 `Stat` / `Open` 与 `externalFileInfo` 访问器
// （此前 0% / 部分覆盖）。
//
// 两条判据都在「时间/校验」语义上，写错不报错但用户能看到错数据：
//   - `Stat` 必须返回 **meta 里的逻辑 mtime**（客户端上传时声明），而不是 FS mtime
//     （外部卷的 FS mtime 往往是**上传时刻**）——否则列表与详情的时间对不上；
//   - 轻量路径：卷实现 `ChecksumProvider` 且已有 mtime ⇒ **不得**再读整块 meta
//     （真机实测单文件常驻 78 MB、解密+解析 ≈584ms）；
//   - `Open`：注入 meta 读取器时包装 `VerifyReadSeeker`（逐分块校验，静默损坏 fail-closed），
//     meta 缺失/读取失败 ⇒ **直通**（不得误报损坏）。

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/files/meta"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// bytesReader 把字节切片包成 io.Reader。
func bytesReader(b []byte) io.Reader { return bytes.NewReader(b) }

// sha256Hex 返回内容的 SHA-256 十六进制串。
func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// statFS 是最小 FS 替身；`light` 为 true 时实现 meta.ChecksumProvider（触发轻量路径）。
type statFS struct {
	syncpkg.FS
	light bool
}

func (f *statFS) ChecksumAndSize(context.Context, string) (string, int64, error) {
	return "sha256:abc", 3, nil
}

// newStatFS 构造替身（`light` 决定是否实现轻量 checksum 能力）。
func newStatFS(light bool) syncpkg.FS {
	base := syncpkg.NewLocalFS("/tmp", nil)
	if light {
		return &statFS{FS: base, light: true}
	}
	return base
}

// TestStat_ReturnsMetaMTimeAndFileInfoFields：meta 有 mtime ⇒ Stat 返回它，且 FileInfo 各字段正确。
func TestStat_ReturnsMetaMTimeAndFileInfoFields(t *testing.T) {
	t.Parallel()
	fsMTime := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	metaMTime := time.Date(2024, 6, 1, 12, 0, 0, 0, time.UTC)
	src := NewForTest(newStatFS(false), "alice/user/a.txt", 3, fsMTime,
		func(context.Context, string) (*meta.FileMeta, error) {
			return &meta.FileMeta{MTime: metaMTime.Format(time.RFC3339Nano), TotalSHA256: "abc"}, nil
		})

	fi, err := src.Stat(t.Context())
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if !fi.ModTime().Equal(metaMTime) {
		t.Fatalf("Stat 必须返回 meta 的逻辑 mtime，got %v want %v", fi.ModTime(), metaMTime)
	}
	if fi.Name() != "alice/user/a.txt" || fi.Size() != 3 {
		t.Fatalf("Name/Size 不对: %q %d", fi.Name(), fi.Size())
	}
	if fi.IsDir() {
		t.Fatal("下载源不得被判为目录（否则客户端会尝试「下载目录」）")
	}
	if fi.Mode() != 0o600 {
		t.Fatalf("Mode 应为 0600，got %o", fi.Mode())
	}
	if fi.Sys() != nil {
		t.Fatal("Sys 应返回 nil（无平台特定信息）")
	}
}

// TestStat_FallsBackToFSMTimeWhenMetaUnavailable：meta 读取失败 ⇒ 回落 FS mtime。
func TestStat_FallsBackToFSMTimeWhenMetaUnavailable(t *testing.T) {
	t.Parallel()
	fsMTime := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	src := NewForTest(newStatFS(false), "alice/user/a.txt", 3, fsMTime,
		func(context.Context, string) (*meta.FileMeta, error) {
			return nil, errors.New("sidecar missing")
		})
	fi, err := src.Stat(t.Context())
	if err != nil {
		t.Fatalf("Stat 不得因 meta 缺失而失败: %v", err)
	}
	if !fi.ModTime().Equal(fsMTime) {
		t.Fatalf("meta 不可用时应回落 FS mtime，got %v want %v", fi.ModTime(), fsMTime)
	}
}

// TestStat_LightPathSkipsMetaRead：卷实现 ChecksumProvider 且 mtime 非零 ⇒ 不读 meta。
func TestStat_LightPathSkipsMetaRead(t *testing.T) {
	t.Parallel()
	calls := 0
	src := NewForTest(newStatFS(true), "alice/user/a.txt", 3, time.Now(),
		func(context.Context, string) (*meta.FileMeta, error) {
			calls++
			return &meta.FileMeta{MTime: "2024-06-01T12:00:00Z"}, nil
		})
	if _, err := src.Stat(t.Context()); err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if calls != 0 {
		t.Fatalf("轻量路径不得读整块 meta（真机单文件 78MB / 584ms），got %d 次", calls)
	}
}

// TestStat_CanceledCtxReturnsError：ctx 取消 ⇒ 立即返回错误（不做无谓工作）。
func TestStat_CanceledCtxReturnsError(t *testing.T) {
	t.Parallel()
	src := NewForTest(newStatFS(false), "a.txt", 1, time.Now(), nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := src.Stat(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("ctx 取消应返回 context.Canceled，got %v", err)
	}
}

// TestOpen_MetaAvailableWrapsVerifier：有 meta ⇒ 返回带校验的 seeker（可读、可 seek）。
func TestOpen_MetaAvailableWrapsVerifier(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	fsys := syncpkg.NewLocalFS(dir, nil)
	content := []byte("abcdef")
	if err := fsys.WriteFile(t.Context(), syncpkg.LogicalKey{}, "a.txt", bytesReader(content), 6, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	// meta 的 TotalSHA256 必须与内容一致，否则校验器会报损坏。
	sum := sha256Hex(content)
	src := NewForTest(fsys, "a.txt", 6, time.Now(), func(context.Context, string) (*meta.FileMeta, error) {
		// 校验器要求 meta 结构合法（Version=1 + 分块计划与 Size 自洽），否则 fail-closed。
		return &meta.FileMeta{
			Version: 1, TotalSHA256: sum, Size: 6, ChunkSize: 6,
			Chunks: []meta.ChunkMeta{{Index: 0, Size: 6, SHA256: sum}},
		}, nil
	})

	rc, err := src.Open(t.Context())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = rc.Close() }()
	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("读取校验流: %v", err)
	}
	if string(got) != string(content) {
		t.Fatalf("内容不一致: %q", got)
	}
}

// TestOpen_MetaMissingPassesThrough：meta 缺失 ⇒ 直通（不得误报损坏）。
func TestOpen_MetaMissingPassesThrough(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	fsys := syncpkg.NewLocalFS(dir, nil)
	if err := fsys.WriteFile(t.Context(), syncpkg.LogicalKey{}, "b.txt", bytesReader([]byte("xyz")), 3, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	src := NewForTest(fsys, "b.txt", 3, time.Now(), func(context.Context, string) (*meta.FileMeta, error) {
		return nil, errors.New("no sidecar")
	})
	rc, err := src.Open(t.Context())
	if err != nil {
		t.Fatalf("meta 缺失时 Open 不得失败: %v", err)
	}
	defer func() { _ = rc.Close() }()
	got, rerr := io.ReadAll(rc)
	if rerr != nil {
		t.Fatalf("直通读取失败: %v", rerr)
	}
	if string(got) != "xyz" {
		t.Fatalf("内容不一致: %q", got)
	}
}
