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

	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/client"
	"github.com/spf13/cobra"
)

// TestLoadDownloadManifest_Parse 锁定清单解析：注释/空行跳过、local 省略、remote 必填。
func TestLoadDownloadManifest_Parse(t *testing.T) {
	t.Parallel()
	p := writeManifest(t,
		`# 注释`,
		`{"remote":"jav/a/x.mp4","local":"/tmp/x.mp4"}`,
		``,
		`{"remote":"jav/b/y.mp4"}`,
	)
	entries, err := loadDownloadManifest(p)
	if err != nil {
		t.Fatalf("loadDownloadManifest: %v", err)
	}
	if len(entries) != 2 || entries[0].Remote != "jav/a/x.mp4" || entries[0].Local != "/tmp/x.mp4" {
		t.Fatalf("解析不符：%+v", entries)
	}
	if entries[1].Local != "" {
		t.Fatalf("local 省略应保持空：%+v", entries[1])
	}
}

// TestDownloadManifest_Invalid 锁定失败语义：缺 remote / remote 重复 / 空清单 / 非法 JSON。
func TestDownloadManifest_Invalid(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, line, want string }{
		{"缺remote", `{"local":"/tmp/a"}`, "缺少 remote"},
		{"非法JSON", `{"remote":`, "JSON 无效"},
		{"空清单", ``, "没有任何条目"},
	}
	for _, c := range cases {
		if _, err := loadDownloadManifest(writeManifest(t, c.line)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s：err=%v，期望包含 %q", c.name, err, c.want)
		}
	}
	if _, err := loadDownloadManifest(writeManifest(t,
		`{"remote":"a/b.txt"}`, `{"remote":"a/b.txt"}`)); err == nil || !strings.Contains(err.Error(), "重复") {
		t.Fatalf("remote 重复应报错：%v", err)
	}
}

// TestManifestTargets_DefaultsAndConflicts 锁定目标补全与冲突：
// local 省略 ⇒ basename；两个不同 remote 落到同一 local ⇒ 报错（否则后者静默覆盖）。
func TestManifestTargets_DefaultsAndConflicts(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	items, err := manifestTargets([]downloadManifestEntry{
		{Remote: "jav/a/x.mp4"},
		{Remote: "jav/b/y.mp4", Local: filepath.Join(dir, "sub", "y.mp4")},
	}, "")
	if err != nil {
		t.Fatalf("manifestTargets: %v", err)
	}
	if items[0].local != "x.mp4" {
		t.Fatalf("local 省略应取 basename：%q", items[0].local)
	}
	if _, serr := os.Stat(filepath.Join(dir, "sub")); serr != nil {
		t.Fatalf("应创建父目录：%v", serr)
	}
	if _, err := manifestTargets([]downloadManifestEntry{
		{Remote: "a/z.mp4", Local: "same.mp4"},
		{Remote: "b/z.mp4", Local: "./same.mp4"},
	}, ""); err == nil || !strings.Contains(err.Error(), "同一本地路径") {
		t.Fatalf("本地路径冲突应报错：%v", err)
	}
}

// TestSortTargetsByRemote 锁定输出顺序稳定（并发完成顺序不可靠）。
func TestSortTargetsByRemote(t *testing.T) {
	t.Parallel()
	items := []localTarget{{remote: "c.txt"}, {remote: "a.txt"}, {remote: "b.txt"}}
	sortTargetsByRemote(items)
	if items[0].remote != "a.txt" || items[2].remote != "c.txt" {
		t.Fatalf("排序不符：%+v", items)
	}
}

// TestDownloadTargetsConcurrently_Summary 锁定批量语义：并发执行、失败不中断其余、
// 汇总失败清单、withMeta 时逐文件写侧车（侧车失败计入失败而非谎报成功）。
func TestDownloadTargetsConcurrently_Summary(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	f := &manifestFakeDownloader{failOn: map[string]bool{"bad": true}}
	items := []localTarget{
		{remote: "ok1", local: filepath.Join(dir, "ok1")},
		{remote: "bad", local: filepath.Join(dir, "bad")},
		{remote: "ok2", local: filepath.Join(dir, "ok2")},
	}
	ok, err := downloadTargetsConcurrently(context.Background(),
		cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, f, items, 2, false)
	if ok != 2 {
		t.Fatalf("成功数 = %d，期望 2", ok)
	}
	if err == nil || !strings.Contains(err.Error(), "1/3") || !strings.Contains(err.Error(), "bad") {
		t.Fatalf("失败汇总不符：%v", err)
	}
	if len(f.got) != 3 {
		t.Fatalf("应尝试下载 3 个（失败不中断其余），实得 %d", len(f.got))
	}

	// withMeta：meta 为空 ⇒ 不写侧车；写入 appearance 由 GetFileMetaInfo 返回值驱动。
	f2 := &manifestFakeDownloader{meta: client.FileMetaInfo{
		Extra: map[string]any{"code": "X"}, Tags: []string{"t"}}}
	ok2, err2 := downloadTargetsConcurrently(context.Background(),
		cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, f2,
		[]localTarget{{remote: "r", local: filepath.Join(dir, "r")}}, 1, true)
	if err2 != nil || ok2 != 1 {
		t.Fatalf("withMeta 应成功：ok=%d err=%v", ok2, err2)
	}
	raw, rerr := os.ReadFile(filepath.Join(dir, "r") + metaSidecarSuffix)
	if rerr != nil {
		t.Fatalf("应写侧车：%v", rerr)
	}
	if !strings.Contains(string(raw), `"tags"`) || !strings.Contains(string(raw), `"code"`) {
		t.Fatalf("侧车应含 extra.tags 与 code：%s", raw)
	}
}

// manifestFakeDownloader 是 remoteDownloader 的替身（线程安全：并发调用）。
type manifestFakeDownloader struct {
	mu     sync.Mutex
	got    []string
	failOn map[string]bool
	meta   client.FileMetaInfo
}

func (f *manifestFakeDownloader) DownloadResumable(_ context.Context, remote, local string) error {
	f.mu.Lock()
	f.got = append(f.got, remote)
	fail := f.failOn[remote]
	f.mu.Unlock()
	if fail {
		return fmt.Errorf("模拟失败")
	}
	return os.WriteFile(local, []byte(remote), 0o644)
}

func (f *manifestFakeDownloader) GetFileMetaInfo(_ context.Context, _ string) (client.FileMetaInfo, error) {
	return f.meta, nil
}

// TestDownloadViaManifestIfRequested_BranchOrder 锁定**分支顺序**（2026-12-10 真机 panic）：
// 清单模式必须早于 `args[0]` 访问——`runDownload` 里若放在位置参数解析之后，
// 零位置参数的清单下载会 panic: index out of range。
//
// 这里断言：未指定 --manifest ⇒ handled=false（继续走位置参数路径）；指定 ⇒ handled=true 且执行清单。
func TestDownloadViaManifestIfRequested_BranchOrder(t *testing.T) {
	t.Parallel()
	f := &manifestFakeDownloader{}
	ios := cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}

	// 未指定 ⇒ 不接管。
	cmdPlain := &cobra.Command{}
	cmdPlain.Flags().String(flagDownloadManifest, "", "")
	cmdPlain.Flags().Int("jobs", 1, "")
	cmdPlain.Flags().Bool(flagWithMeta, false, "")
	if handled, err := downloadViaManifestIfRequested(cmdPlain, ios, f); handled || err != nil {
		t.Fatalf("未指定 --manifest 不应接管：handled=%v err=%v", handled, err)
	}

	// 指定 ⇒ 接管并执行（零位置参数）。
	dir := t.TempDir()
	manifest := writeManifest(t, `{"remote":"r1","local":"`+filepath.ToSlash(filepath.Join(dir, "r1"))+`"}`)
	cmdM := &cobra.Command{}
	cmdM.Flags().String(flagDownloadManifest, "", "")
	cmdM.Flags().Int("jobs", 1, "")
	cmdM.Flags().Bool(flagWithMeta, false, "")
	if err := cmdM.Flags().Set(flagDownloadManifest, manifest); err != nil {
		t.Fatalf("set flag: %v", err)
	}
	handled, err := downloadViaManifestIfRequested(cmdM, ios, f)
	if !handled || err != nil {
		t.Fatalf("指定 --manifest 必须接管：handled=%v err=%v", handled, err)
	}
	if len(f.got) != 1 || f.got[0] != "r1" {
		t.Fatalf("清单项未执行：%v", f.got)
	}
}

// TestResolveManifestRemote_VolumeScope 锁定清单的卷边界（2026-12-10 真机 404 教训）：
// 清单模式无位置参数 ⇒ 卷只能来自 --volume/cd；清单里写别的卷必须**报错**，
// 否则请求会打到当前卷（用户看到 404 以为文件丢了）。
func TestResolveManifestRemote_VolumeScope(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		remote  string
		cur     string
		want    string
		wantErr string
	}{
		{"纯路径-有卷", "jav/a.txt", "vaultlocal", "jav/a.txt", ""},
		{"纯路径-无卷", "jav/a.txt", "", "jav/a.txt", ""},
		{"同卷URI", "vaultlocal:/jav/a.txt", "vaultlocal", "jav/a.txt", ""},
		{"跨卷URI", "other:/jav/a.txt", "vaultlocal", "", "不一致"},
		{"有URI无卷", "vaultlocal:/jav/a.txt", "", "", "--volume vaultlocal"},
	}
	for _, c := range cases {
		got, err := resolveManifestRemote(c.remote, c.cur)
		if c.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("%s：err=%v，期望包含 %q", c.name, err, c.wantErr)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Fatalf("%s：got (%q,%v)，期望 %q", c.name, got, err, c.want)
		}
	}
}
