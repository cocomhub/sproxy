// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/spf13/cobra"

	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/client"
)

// TestSkipExistingLocal 锁定 `download -r --skip-existing` 的判据：
// **远端大小已知且本地文件大小相同** ⇒ 跳过；大小不同 ⇒ 下载；远端大小未知 ⇒ 下载（保守）。
func TestSkipExistingLocal(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	local := filepath.Join(dir, "a.bin")
	if err := os.WriteFile(local, make([]byte, 10), 0o644); err != nil {
		t.Fatal(err)
	}
	ios := cli.IOStreams{Out: os.Stdout, ErrOut: os.Stderr}

	cases := []struct {
		name    string
		size    int64
		enabled bool
		want    bool
	}{
		{"大小一致", 10, true, true},
		{"大小不同", 11, true, false},
		{"远端大小未知", -1, true, false},
		{"未启用", 10, false, false},
	}
	for _, c := range cases {
		it := localTarget{remote: "a.bin", local: local, size: c.size}
		got, err := skipExistingLocal(ios, it, c.enabled)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got != c.want {
			t.Fatalf("%s: want %v got %v", c.name, c.want, got)
		}
	}

	// 本地不存在 ⇒ 不跳过（正常下载）。
	missing := localTarget{remote: "b.bin", local: filepath.Join(dir, "b.bin"), size: 10}
	if got, err := skipExistingLocal(ios, missing, true); err != nil || got {
		t.Fatalf("本地不存在不应跳过：%v %v", got, err)
	}
	// 本地落点是目录 ⇒ 明确报错（不是静默跳过）。
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := skipExistingLocal(ios, localTarget{remote: "sub", local: sub, size: 1}, true); err == nil {
		t.Fatal("落点是目录应报错")
	}
}

// TestValidateDownloadFlagCombos_SkipExisting 锁定「`--skip-existing` 只支持 `-r`」：
// 单文件/清单没有远端大小信息 ⇒ 静默无效，必须显式拒绝并指路。
func TestValidateDownloadFlagCombos_SkipExisting(t *testing.T) {
	t.Parallel()
	newCmd := func(recursive bool) *cobra.Command {
		c := &cobra.Command{}
		c.Flags().Bool("recursive", recursive, "")
		c.Flags().Bool("skip-existing", true, "")
		c.Flags().String(flagDownloadManifest, "", "")
		c.Flags().Int64("offset", 0, "")
		c.Flags().Int64("length", 0, "")
		c.Flags().Bool("decrypt", false, "")
		c.Flags().String("e2ee-key", "", "")
		c.Flags().Bool(flagWithMeta, false, "")
		return c
	}
	err := validateDownloadFlagCombos(newCmd(false))
	if err == nil || !strings.Contains(err.Error(), "-r") {
		t.Fatalf("单文件 + --skip-existing 应报错并指路 -r：%v", err)
	}
	if err := validateDownloadFlagCombos(newCmd(true)); err != nil {
		t.Fatalf("-r + --skip-existing 应通过：%v", err)
	}
}

// TestDownloadTargetsConcurrently_SkipsExisting 锁定批量下载的跳过接线：
// 大小一致的本地文件**不被下载**（替身的 DownloadResumable 不应被调用）。
func TestDownloadTargetsConcurrently_SkipsExisting(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	same := filepath.Join(dir, "same.bin")
	if err := os.WriteFile(same, make([]byte, 5), 0o644); err != nil {
		t.Fatal(err)
	}
	diff := filepath.Join(dir, "diff.bin")
	if err := os.WriteFile(diff, make([]byte, 5), 0o644); err != nil {
		t.Fatal(err)
	}
	f := &fakeDownloader{}
	items := []localTarget{
		{remote: "same.bin", local: same, size: 5}, // 一致 ⇒ 跳过
		{remote: "diff.bin", local: diff, size: 9}, // 不一致 ⇒ 下载
	}
	ok, stats, err := downloadTargetsConcurrently(context.Background(),
		cli.IOStreams{Out: os.Stdout, ErrOut: os.Stderr}, f, items,
		downloadOpts{jobs: 2, skipExisting: true})
	if err != nil {
		t.Fatalf("下载: %v", err)
	}
	if ok != 1 || stats.Skipped != 1 {
		t.Fatalf("应下载 1 跳过 1：ok=%d skipped=%d", ok, stats.Skipped)
	}
	if got := f.callsSnapshot(); len(got) != 1 || got[0] != "diff.bin" {
		t.Fatalf("只应下载 size 不一致的文件：%v", got)
	}
}

// fakeDownloader 是 remoteDownloader 的替身。**必须并发安全**：
// `--jobs > 1` 时多个 goroutine 同时调用（CI `-race` 抓到过未加锁的第一版）。
type fakeDownloader struct {
	mu    sync.Mutex
	calls []string
}

func (f *fakeDownloader) DownloadResumable(ctx context.Context, remote, local string) error {
	f.mu.Lock()
	f.calls = append(f.calls, remote)
	f.mu.Unlock()
	return os.WriteFile(local, make([]byte, 9), 0o644)
}

// callsSnapshot 返回调用记录副本（避免在锁外读共享切片）。
func (f *fakeDownloader) callsSnapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeDownloader) GetFileMetaInfo(ctx context.Context, filename string) (client.FileMetaInfo, error) {
	return client.FileMetaInfo{}, nil
}

// TestDownloadCmd_RegistersSkipExisting 锁定 **flag 已注册到真实命令**。
//
// 回归（2026-12-11）：`--skip-existing` 只在组合校验/批量逻辑里被读取，却**从未注册**到
// `download` 命令 ⇒ 用户传该 flag 得到 `unknown flag`（或旧版本静默无效），而单测因为
// 自建 cobra 命令而全绿。**必须对真实命令做断言**。
func TestDownloadCmd_RegistersSkipExisting(t *testing.T) {
	t.Parallel()
	cmd := NewCmdDownload(nil, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, nil)
	for _, name := range []string{"skip-existing", flagDownloadManifest, flagWithMeta} {
		if cmd.Flags().Lookup(name) == nil {
			t.Fatalf("download 命令缺少 flag --%s", name)
		}
	}
}

// TestWalkLocalTargets_AllSkippedReportsPlanned 锁定**空目录判定用「规划数」而非「成功数」**。
//
// 真机回归（2026-12-11）：`download -r --skip-existing` 全部文件已是最新时成功数 = 0，
// `runRecursiveDownload` 用成功数判空 ⇒ 误报「远端目录为空或不存在」（还带非 0 退出码）。
func TestWalkLocalTargets_AllSkippedReportsPlanned(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	local := filepath.Join(dir, "a.bin")
	if err := os.WriteFile(local, make([]byte, 4), 0o644); err != nil {
		t.Fatal(err)
	}
	tree := &skipTree{files: []client.FileInfo{{Name: "a.bin", Size: 4}}}
	planned, ok := 0, 0
	if err := walkLocalTargets(context.Background(), nil,
		cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, tree, "series", dir,
		&planned, &ok, 1, false, new(*TransferStats), downloadDecryptor{}); err != nil {
		t.Fatalf("walkLocalTargets: %v", err)
	}
	// flag 未注册（cmd == nil）⇒ skipExisting 为 false，这里只验证 planned 口径：
	if planned != 1 {
		t.Fatalf("规划数应为 1（与是否跳过无关）：%d", planned)
	}
}

// skipTree 是 remoteRecursiveDownloader 的替身（单个文件、无子目录）。
type skipTree struct {
	files []client.FileInfo
}

func (s *skipTree) List(ctx context.Context, subdirs ...string) ([]client.FileInfo, error) {
	return s.files, nil
}

func (s *skipTree) DownloadResumable(ctx context.Context, remote, local string) error {
	return os.WriteFile(local, make([]byte, 4), 0o644)
}

func (s *skipTree) GetFileMetaInfo(ctx context.Context, filename string) (client.FileMetaInfo, error) {
	return client.FileMetaInfo{}, nil
}

// TestDownloadTargetsConcurrently_SkipPathRaceFree 锁定「跳过分支的打印不得在锁外读 done」。
//
// 回归背景（2026-12-09，CI `Test Sub-Modules` -race 命中）：跳过分支曾在 `mu.Unlock()`
// **之后**用 `done` 拼进度行，而下载分支在锁内 `done++` ⇒ 两者构成 data race。
// 手册只用 2 个文件（1 跳 1 下）窗口太小，本用例把并发拉满（半跳半下 + jobs=8），
// `-race` 下旧实现必红。
func TestDownloadTargetsConcurrently_SkipPathRaceFree(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	items := make([]localTarget, 0, 16)
	for i := range 8 {
		same := filepath.Join(dir, fmt.Sprintf("same-%d.bin", i))
		if err := os.WriteFile(same, make([]byte, 4), 0o644); err != nil {
			t.Fatal(err)
		}
		items = append(items, localTarget{remote: fmt.Sprintf("same-%d.bin", i), local: same, size: 4})
		diff := filepath.Join(dir, fmt.Sprintf("diff-%d.bin", i))
		if err := os.WriteFile(diff, make([]byte, 4), 0o644); err != nil {
			t.Fatal(err)
		}
		items = append(items, localTarget{remote: fmt.Sprintf("diff-%d.bin", i), local: diff, size: 9})
	}
	f := &concurrentFakeDownloader{}
	ok, stats, err := downloadTargetsConcurrently(context.Background(),
		cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, f, items,
		downloadOpts{jobs: 8, skipExisting: true})
	if err != nil {
		t.Fatalf("下载: %v", err)
	}
	if ok != 8 || stats.Skipped != 8 {
		t.Fatalf("应下载 8 跳过 8：ok=%d skipped=%d", ok, stats.Skipped)
	}
	if got := f.count(); got != 8 {
		t.Fatalf("只应下载大小不一致的 8 个文件，got %d", got)
	}
}

// concurrentFakeDownloader 是并发安全的替身（既有 fakeDownloader 的 calls 无锁，
// 只适合「最多一次调用」的场景；本用例并发 8 路必须加锁）。
type concurrentFakeDownloader struct {
	mu    sync.Mutex
	calls int
}

func (f *concurrentFakeDownloader) DownloadResumable(_ context.Context, _, local string) error {
	f.mu.Lock()
	f.calls++
	f.mu.Unlock()
	return os.WriteFile(local, make([]byte, 9), 0o644)
}

func (f *concurrentFakeDownloader) GetFileMetaInfo(context.Context, string) (client.FileMetaInfo, error) {
	return client.FileMetaInfo{}, nil
}

func (f *concurrentFakeDownloader) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}
