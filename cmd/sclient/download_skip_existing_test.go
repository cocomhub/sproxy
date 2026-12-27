// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/cmd/sclient/internal/state"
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

// TestValidateDownloadFlagCombos_SkipExisting 锁定 `--skip-existing` 的组合规则：
// - **单文件支持**（用一次 `Stat` 拿远端大小）；
// - **清单不支持**（逐条探测代价高）⇒ 显式拒绝并指路。
func TestValidateDownloadFlagCombos_SkipExisting(t *testing.T) {
	t.Parallel()
	newCmd := func(manifest string) *cobra.Command {
		c := &cobra.Command{}
		c.Flags().Bool("recursive", false, "")
		c.Flags().Bool("skip-existing", true, "")
		c.Flags().String(flagDownloadManifest, manifest, "")
		c.Flags().Int64("offset", 0, "")
		c.Flags().Int64("length", 0, "")
		c.Flags().Bool("decrypt", false, "")
		c.Flags().String("e2ee-key", "", "")
		c.Flags().Bool(flagWithMeta, false, "")
		return c
	}
	// 单文件与清单现在都**通过校验**（清单是否可跳过由条目是否带 size 决定，在 runManifestDownload 里判）。
	for _, m := range []string{"", "list.jsonl"} {
		if err := validateDownloadFlagCombos(newCmd(m)); err != nil {
			t.Fatalf("manifest=%q 应通过：%v", m, err)
		}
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

// TestDownloadTargetsConcurrently_SkippedStillWritesSidecar 锁定「跳过 ≠ 什么都不做」：
// `--skip-existing --with-meta` 时，被跳过的文件**仍要写 meta 侧车**
// （否则用户拿到的是一半有侧车、一半没有，且无从判断原因）。
func TestDownloadTargetsConcurrently_SkippedStillWritesSidecar(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	local := filepath.Join(dir, "a.bin")
	if err := os.WriteFile(local, make([]byte, 5), 0o644); err != nil {
		t.Fatal(err)
	}
	f := &sidecarDownloader{meta: client.FileMetaInfo{Extra: map[string]any{"code": "X"}}}
	items := []localTarget{{remote: "a.bin", local: local, size: 5}}
	_, stats, err := downloadTargetsConcurrently(context.Background(),
		cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, f, items,
		downloadOpts{jobs: 1, withMeta: true, skipExisting: true})
	if err != nil {
		t.Fatalf("下载: %v", err)
	}
	if stats.Skipped != 1 {
		t.Fatalf("应跳过 1：%+v", stats)
	}
	if _, serr := os.Stat(sidecarPathFor(local)); serr != nil {
		t.Fatalf("跳过的文件也应写侧车：%v", serr)
	}
	if n := f.downloads(); n != 0 {
		t.Fatalf("不应真的下载：%d", n)
	}
}

type sidecarDownloader struct {
	mu   sync.Mutex
	hits int
	meta client.FileMetaInfo
}

func (d *sidecarDownloader) DownloadResumable(ctx context.Context, remote, local string) error {
	d.mu.Lock()
	d.hits++
	d.mu.Unlock()
	return os.WriteFile(local, make([]byte, 5), 0o644)
}

func (d *sidecarDownloader) GetFileMetaInfo(ctx context.Context, filename string) (client.FileMetaInfo, error) {
	return d.meta, nil
}

func (d *sidecarDownloader) downloads() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.hits
}

// TestValidateDownloadFlagCombos_SkipExistingWithDecrypt 锁定「`--skip-existing` 与 `--decrypt` 互斥」：
// 跳过判据比较远端**密文**大小，而本地落盘是**明文** ⇒ 条件永不成立（静默失效），必须显式拒绝。
func TestValidateDownloadFlagCombos_SkipExistingWithDecrypt(t *testing.T) {
	t.Parallel()
	c := &cobra.Command{}
	c.Flags().Bool("recursive", true, "")
	c.Flags().Bool("skip-existing", true, "")
	c.Flags().Bool("decrypt", true, "")
	c.Flags().String(flagDownloadManifest, "", "")
	c.Flags().Int64("offset", 0, "")
	c.Flags().Int64("length", 0, "")
	c.Flags().String("e2ee-key", "x", "")
	c.Flags().Bool(flagWithMeta, false, "")
	err := validateDownloadFlagCombos(c)
	if err == nil || !strings.Contains(err.Error(), "decrypt") {
		t.Fatalf("应拒绝 --skip-existing + --decrypt：%v", err)
	}
}

// TestValidateDownloadFlagCombos_ChunkOnlyFlags 锁定**下载侧与上传对称**：
// `--chunk-size`/`--concurrency` 只在 `--chunked` 下生效，否则静默无效。
func TestValidateDownloadFlagCombos_ChunkOnlyFlags(t *testing.T) {
	t.Parallel()
	newCmd := func(setup func(c *cobra.Command)) *cobra.Command {
		c := &cobra.Command{}
		c.Flags().Bool("chunked", false, "")
		c.Flags().Int64("chunk-size", 0, "")
		c.Flags().Int("concurrency", 0, "")
		c.Flags().Bool("recursive", false, "")
		c.Flags().Bool("skip-existing", false, "")
		c.Flags().Bool("decrypt", false, "")
		c.Flags().Bool(flagWithMeta, false, "")
		c.Flags().String(flagDownloadManifest, "", "")
		c.Flags().Int64("offset", 0, "")
		c.Flags().Int64("length", 0, "")
		c.Flags().String("e2ee-key", "", "")
		if setup != nil {
			setup(c)
		}
		return c
	}
	if err := validateDownloadFlagCombos(newCmd(nil)); err != nil {
		t.Fatalf("默认不应报错：%v", err)
	}
	if err := validateDownloadFlagCombos(newCmd(func(c *cobra.Command) {
		_ = c.Flags().Set("chunk-size", "1048576")
	})); err == nil || !strings.Contains(err.Error(), "--chunked") {
		t.Fatalf("--chunk-size 无 --chunked 应报错并指路：%v", err)
	}
	if err := validateDownloadFlagCombos(newCmd(func(c *cobra.Command) {
		_ = c.Flags().Set("concurrency", "0") // 显式默认值也算意图
	})); err == nil {
		t.Fatal("显式 --concurrency 0 也应报错")
	}
	if err := validateDownloadFlagCombos(newCmd(func(c *cobra.Command) {
		_ = c.Flags().Set("chunked", "true")
		_ = c.Flags().Set("chunk-size", "1048576")
		_ = c.Flags().Set("concurrency", "8")
	})); err != nil {
		t.Fatalf("--chunked 下应通过：%v", err)
	}
}

// TestResolveDownloadLocal 锁定单文件下载的本地落点规则（与 client 默认一致：
// `--output` 为空时用远端路径本身）。
func TestResolveDownloadLocal(t *testing.T) {
	t.Parallel()
	if got := resolveDownloadLocal("dir/a.bin", ""); got != filepath.FromSlash("dir/a.bin") {
		t.Fatalf("空 output 应取远端路径：%q", got)
	}
	if got := resolveDownloadLocal("dir/a.bin", "out.bin"); got != "out.bin" {
		t.Fatalf("显式 output 应优先：%q", got)
	}
}

// TestSkipSingleStatsShape 锁定「单文件跳过」时的统计口径（`--json` 依赖它）：
// 必须能构造出 `skipped=1 / file_count=0` 的 stats 文档（此前 stdout 为 0 字节）。
func TestSkipSingleStatsShape(t *testing.T) {
	t.Parallel()
	st := NewTransferStats()
	st.AddSkipped("v/a.bin")
	st.Finalize()
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if doc["skipped"].(float64) != 1 || doc["file_count"].(float64) != 0 {
		t.Fatalf("跳过统计口径不符：%v", doc)
	}
}

// TestValidateSkipExisting_RejectsRange 锁定「`--skip-existing` 与区间下载互斥」。
//
// 语义冲突（真机推演）：区间只取片段，而跳过判据是「本地 == 远端**整文件**大小」——
// 恰好相等 ⇒ 用户拿不到区间；不相等 ⇒ 区间结果覆盖成本地片段（丢掉原文件）。
func TestValidateSkipExisting_RejectsRange(t *testing.T) {
	t.Parallel()
	newCmd := func(setup func(c *cobra.Command)) *cobra.Command {
		c := &cobra.Command{}
		c.Flags().Bool("skip-existing", true, "")
		c.Flags().Bool("recursive", false, "")
		c.Flags().Bool("decrypt", false, "")
		c.Flags().Bool("chunked", false, "")
		c.Flags().Bool(flagWithMeta, false, "")
		c.Flags().String(flagDownloadManifest, "", "")
		c.Flags().String("e2ee-key", "", "")
		c.Flags().Int64("offset", 0, "")
		c.Flags().Int64("length", 0, "")
		c.Flags().Int64("chunk-size", 0, "")
		c.Flags().Int("concurrency", 0, "")
		if setup != nil {
			setup(c)
		}
		return c
	}
	for _, set := range []func(*cobra.Command){
		func(c *cobra.Command) { _ = c.Flags().Set("offset", "100") },
		func(c *cobra.Command) { _ = c.Flags().Set("length", "200") },
	} {
		err := validateDownloadFlagCombos(newCmd(set))
		if err == nil || !strings.Contains(err.Error(), "offset") {
			t.Fatalf("区间 + --skip-existing 应被拒绝：%v", err)
		}
	}
	// 都不设 ⇒ 通过。
	if err := validateDownloadFlagCombos(newCmd(nil)); err != nil {
		t.Fatalf("普通单文件应通过：%v", err)
	}
}

// TestPrintPartialStats_OnlyTextMode 锁定「部分失败时打印已成功统计」的两个边界：
// ① 没有成功项 ⇒ 不打印（避免空统计噪声）；② `--json` ⇒ 不打印（stdout 只能有一个文档）。
func TestPrintPartialStats_OnlyTextMode(t *testing.T) {
	t.Parallel()
	newCmd := func(json bool) *cobra.Command {
		c := &cobra.Command{}
		c.Flags().Bool("json", json, "")
		return c
	}
	empty := NewTransferStats()
	empty.Finalize()
	var textBuf, jsonBuf bytes.Buffer
	// 无成功项 ⇒ 文本模式也不打印。
	printPartialStats(newCmd(false), cli.IOStreams{Out: &textBuf, ErrOut: io.Discard}, empty)
	if textBuf.Len() != 0 {
		t.Fatalf("无成功项不应打印：%q", textBuf.String())
	}
	// 有成功项 + --json ⇒ 仍不打印（避免双文档）。
	st := NewTransferStats()
	st.AddFile("a.bin", 4, time.Millisecond)
	st.Finalize()
	printPartialStats(newCmd(true), cli.IOStreams{Out: &jsonBuf, ErrOut: io.Discard}, st)
	if jsonBuf.Len() != 0 {
		t.Fatalf("--json 下不应打印统计：%q", jsonBuf.String())
	}
	// 有成功项 + 文本 ⇒ 打印一行统计。
	var okBuf bytes.Buffer
	printPartialStats(newCmd(false), cli.IOStreams{Out: &okBuf, ErrOut: io.Discard}, st)
	if !strings.Contains(okBuf.String(), "文件 1") {
		t.Fatalf("文本模式应打印统计：%q", okBuf.String())
	}
}

// TestLoadDownloadManifest_RejectsDotDot 锁定清单的**路径穿越预检**（含行号）。
//
// 清单可能来自外部工具：远端穿越有服务端兜底，但**本地落点没有** ⇒ 必须在解析期拒绝。
func TestLoadDownloadManifest_RejectsDotDot(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cases := []struct {
		name string
		line string
		want string
	}{
		{"remote 穿越", `{"remote":"../etc/passwd","local":"/tmp/x"}`, "remote"},
		{"remote 中段穿越", `{"remote":"a/../../b","local":"/tmp/x"}`, "remote"},
		{"local 穿越", `{"remote":"ok/a.bin","local":"../../tmp/x"}`, "local"},
	}
	for _, c := range cases {
		path := filepath.Join(dir, "m.jsonl")
		if err := os.WriteFile(path, []byte(c.line+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := loadDownloadManifest(path)
		if err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "第 1 行") {
			t.Fatalf("%s: 应报错并带行号：%v", c.name, err)
		}
	}
	// 正常路径（含单点 `.`）不受影响。
	ok := filepath.Join(dir, "ok.jsonl")
	if err := os.WriteFile(ok, []byte(`{"remote":"a/b.bin","local":"out/b.bin"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadDownloadManifest(ok); err != nil {
		t.Fatalf("正常清单不应报错：%v", err)
	}
}

// TestRunManifestDownload_SkipExistingNeedsSize 锁定「清单 + --skip-existing 必须每条带 size」：
// 缺 size ⇒ 报错并指路（**不做逐条 Stat** —— 清单可能上百条，那正是当初拒绝该组合的理由）。
func TestRunManifestDownload_SkipExistingNeedsSize(t *testing.T) {
	t.Parallel()
	f := &manifestFakeDownloader{}
	sz4 := int64(4)
	dir := t.TempDir()
	local := filepath.Join(dir, "nested", "a.bin")
	entries := []downloadManifestEntry{
		{Remote: "v/a.bin", Local: local, Size: &sz4},
		{Remote: "v/b.bin"}, // 缺 size
	}
	ios := cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}
	err := runManifestDownload(&cobra.Command{}, ios, f, entries, "m.jsonl",
		downloadOpts{jobs: 1, skipExisting: true})
	if err == nil || !strings.Contains(err.Error(), "size") {
		t.Fatalf("缺 size 应报错并指路：%v", err)
	}
	if len(f.got) != 0 {
		t.Fatalf("应在任何下载前失败：%d", len(f.got))
	}
	// **预检在建目录之前**：失败时不得留下 `nested/` 空目录（副作用）。
	if _, serr := os.Stat(filepath.Join(dir, "nested")); !os.IsNotExist(serr) {
		t.Fatalf("预检失败不应创建本地目录（serr=%v）", serr)
	}
}

// TestManifestSizeZeroIsKnown 锁定清单 `size: 0` 是**合法已知值**（空文件），不是「缺省」：
// `int64` + `omitempty` 会把 0 当缺省 ⇒ 空文件永远不被跳过，且 `--skip-existing` 误报「缺 size」。
func TestManifestSizeZeroIsKnown(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "m.jsonl")
	if err := os.WriteFile(path, []byte(`{"remote":"v/empty.bin","local":"`+
		filepath.ToSlash(filepath.Join(dir, "empty.bin"))+`","size":0}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	entries, err := loadDownloadManifest(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(entries) != 1 || entries[0].Size == nil || *entries[0].Size != 0 {
		t.Fatalf("size:0 应解析为已知 0：%+v", entries)
	}
	items, err := manifestTargets(entries, "")
	if err != nil {
		t.Fatalf("targets: %v", err)
	}
	if len(items) != 1 || items[0].size != 0 {
		t.Fatalf("size 应保留 0（不是 -1 未知）：%+v", items)
	}
	// 缺 size ⇒ 保持 -1 未知。
	path2 := filepath.Join(dir, "m2.jsonl")
	if werr := os.WriteFile(path2, []byte(`{"remote":"v/x.bin","local":"`+
		filepath.ToSlash(filepath.Join(dir, "x.bin"))+`"}`+"\n"), 0o644); werr != nil {
		t.Fatal(werr)
	}
	e2, err := loadDownloadManifest(path2)
	if err != nil {
		t.Fatalf("load2: %v", err)
	}
	items2, err := manifestTargets(e2, "")
	if err != nil {
		t.Fatalf("targets2: %v", err)
	}
	if len(items2) != 1 || items2[0].size != -1 {
		t.Fatalf("缺 size 应为 -1：%+v", items2)
	}
	// size:0 + 本地空文件 ⇒ `--skip-existing` 可跳过（不再报「缺 size」）。
	f := &manifestFakeDownloader{}
	ios := cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}
	emptyLocal := filepath.Join(dir, "empty.bin")
	if werr := os.WriteFile(emptyLocal, nil, 0o644); werr != nil {
		t.Fatal(werr)
	}
	ok, stats, derr := downloadTargetsConcurrently(context.Background(), ios, f,
		[]localTarget{{remote: "v/empty.bin", local: emptyLocal, size: *entries[0].Size}},
		downloadOpts{jobs: 1, skipExisting: true})
	if derr != nil || ok != 0 || stats.Skipped != 1 {
		t.Fatalf("空文件应跳过：ok=%d skipped=%d err=%v", ok, stats.Skipped, derr)
	}
}

// TestSkipSingleDownload_WritesSidecarWithMeta 锁定单文件跳过**仍写 meta 侧车**
// （与 `-r` 的跳过分支一致：跨文件覆盖 `--with-meta`）。
func TestSkipSingleDownload_WritesSidecarWithMeta(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	local := filepath.Join(dir, "a.bin")
	if err := os.WriteFile(local, []byte("abcd"), 0o644); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/files/stat":
			w.Header().Set("X-File-Size", "4")
			w.Header().Set("X-File-Checksum", "x")
			w.WriteHeader(http.StatusOK)
		case "/api/files/meta":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"extra":{"code":"TEST-1"},"size":4}`))
		default:
			http.Error(w, "unexpected: "+r.URL.Path, http.StatusInternalServerError)
		}
	}))
	t.Cleanup(ts.Close)
	svc := client.NewFileClient(ts.URL)

	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	cmd.Flags().Bool("skip-existing", true, "")
	cmd.Flags().Bool(flagWithMeta, true, "")
	ios := cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}
	done, err := skipSingleDownload(cmd, ios, svc, "v/a.bin", local)
	if err != nil || !done {
		t.Fatalf("应跳过：done=%v err=%v", done, err)
	}
	if _, serr := os.Stat(sidecarPathFor(local)); serr != nil {
		t.Fatalf("跳过也应写侧车：%v", serr)
	}
}

// TestRejectDirDownloadOutput 锁定单文件下载的**落点预检**：
// 输出路径是已存在目录 ⇒ 下载前报错并指路（否则整文件下完才在 rename 时报 `file exists`）。
func TestRejectDirDownloadOutput(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sub := filepath.Join(dir, "outdir")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	err := rejectDirDownloadOutput(sub)
	if err == nil || !strings.Contains(err.Error(), "download -r") {
		t.Fatalf("目录输出应报错并指路 -r：%v", err)
	}
	// 普通文件 / 不存在路径 / 空串 都放行。
	f := filepath.Join(dir, "a.bin")
	if werr := os.WriteFile(f, []byte("x"), 0o644); werr != nil {
		t.Fatal(werr)
	}
	if err := rejectDirDownloadOutput(f); err != nil {
		t.Fatalf("文件输出应放行：%v", err)
	}
	if err := rejectDirDownloadOutput(filepath.Join(dir, "not-exist")); err != nil {
		t.Fatalf("不存在路径应放行：%v", err)
	}
	if err := rejectDirDownloadOutput(""); err != nil {
		t.Fatalf("空输出应放行：%v", err)
	}
}

// TestRejectDirDownloadOutput_TrailingSlash 锁定「输出路径以 `/` 结尾」的单文件预检：
// 即使目录还不存在，也不能当文件路径（真机：整文件下完后 rename 报 file exists，还顺手建空目录）。
func TestRejectDirDownloadOutput_TrailingSlash(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, p := range []string{
		filepath.Join(dir, "newdir") + "/",
		filepath.Join(dir, "newdir") + string(filepath.Separator),
	} {
		err := rejectDirDownloadOutput(p)
		if err == nil || !strings.Contains(err.Error(), "download -r") {
			t.Fatalf("尾分隔符应报错并指路 -r：%q → %v", p, err)
		}
	}
}

// TestRunRecursiveDownload_OutputIsFile 锁定 `-r` 输出目录是已存在文件时**下载前**指路
// （否则只得到 `mkdir <path>: not a directory`）。
func TestRunRecursiveDownload_OutputIsFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	f := filepath.Join(dir, "afile")
	if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := runRecursiveDownload(&cobra.Command{}, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard},
		nil, "series", f, 1, downloadDecryptor{})
	if err == nil || !strings.Contains(err.Error(), "输出目录") {
		t.Fatalf("输出是文件应报错指路：%v", err)
	}
}

// TestEmptyRemoteDirError_DistinguishesFile 锁定 `download -r` 指向单文件时的诊断：
// 旧文案「远端目录为空或不存在」会误导用户以为路径写错；Stat 显示是文件 ⇒ 提示去掉 -r。
func TestEmptyRemoteDirError_DistinguishesFile(t *testing.T) {
	t.Parallel()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/files/stat" {
			w.Header().Set("X-File-IsDir", "false")
			w.Header().Set("X-File-Size", "2")
			w.WriteHeader(http.StatusOK)
			return
		}
		http.Error(w, "unexpected: "+r.URL.Path, http.StatusInternalServerError)
	}))
	t.Cleanup(ts.Close)
	svc := client.NewFileClient(ts.URL)

	err := emptyRemoteDirError(context.Background(), svc, "rof/a.bin")
	if err == nil || !strings.Contains(err.Error(), "去掉 -r") || strings.Contains(err.Error(), "不存在") {
		t.Fatalf("是文件时应指路去掉 -r：%v", err)
	}

	// Stat 404 ⇒ 保留「为空或不存在」。
	ts2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(ts2.Close)
	svc2 := client.NewFileClient(ts2.URL)
	err2 := emptyRemoteDirError(context.Background(), svc2, "nope")
	if err2 == nil || !strings.Contains(err2.Error(), "空或不存在") {
		t.Fatalf("404 应保持空/不存在文案：%v", err2)
	}
}

// TestDownload_RecursiveRequiresOutputDir 锁定 `-r` 缺本地目录参数时的报错与指路
// （旧：一路走到 `os.MkdirAll("")` ⇒ `创建本地目录 : mkdir : no such file or directory`）。
func TestDownload_RecursiveRequiresOutputDir(t *testing.T) {
	t.Parallel()
	svc := client.NewFileClient("http://127.0.0.1:1")
	factory := clientfactory.NewMock(svc, nil)
	var out, errOut strings.Builder
	cmd := NewCmdDownload(factory, cli.IOStreams{Out: &out, ErrOut: &errOut}, &state.State{})
	cmd.SetArgs([]string{"-r", "v/a.bin"})
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "本地目录参数") {
		t.Fatalf("应提示需要本地目录参数：%v", err)
	}
}

// TestRunManifestDownload_AllSkippedSummary 锁定清单全被 `--skip-existing` 跳过时的提示：
// 与 `-r` 对称输出「无需下载」，而不是「已下载 0 个文件」（易误读为失败/没执行）。
func TestRunManifestDownload_AllSkippedSummary(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	local := filepath.Join(dir, "a.bin")
	if err := os.WriteFile(local, []byte("abcd"), 0o644); err != nil {
		t.Fatal(err)
	}
	sz := int64(4)
	entries := []downloadManifestEntry{{Remote: "v/a.bin", Local: local, Size: &sz}}
	f := &manifestFakeDownloader{}
	var buf bytes.Buffer
	ios := cli.IOStreams{Out: &buf, ErrOut: &buf}
	if err := runManifestDownload(&cobra.Command{}, ios, f, entries, "m.jsonl",
		downloadOpts{jobs: 1, skipExisting: true}); err != nil {
		t.Fatalf("runManifestDownload: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "无需下载") {
		t.Fatalf("全跳过应输出「无需下载」：%s", out)
	}
	if strings.Contains(out, "已下载 0 个文件") {
		t.Fatalf("不应输出「已下载 0 个文件」：%s", out)
	}
	if len(f.got) != 0 {
		t.Fatalf("不应发起下载：%v", f.got)
	}
}
