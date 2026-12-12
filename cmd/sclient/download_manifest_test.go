// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/cmd/sclient/internal/state"
	"github.com/cocomhub/sproxy/cmd/sclient/internal/volumectx"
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
	ok, stats, err := downloadTargetsConcurrently(context.Background(),
		cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, f, items, downloadOpts{jobs: 2, withMeta: false})
	if ok != 2 {
		t.Fatalf("成功数 = %d，期望 2", ok)
	}
	if err == nil || !strings.Contains(err.Error(), "1/3") || !strings.Contains(err.Error(), "bad") {
		t.Fatalf("失败汇总不符：%v", err)
	}
	// 统计必须包含成功文件（并发下也是线程安全的）。
	if stats == nil || len(stats.Files) != 2 {
		t.Fatalf("统计应有 2 个成功文件，实际 %+v", stats)
	}
	if len(f.got) != 3 {
		t.Fatalf("应尝试下载 3 个（失败不中断其余），实得 %d", len(f.got))
	}

	// withMeta：meta 为空 ⇒ 不写侧车；写入 appearance 由 GetFileMetaInfo 返回值驱动。
	f2 := &manifestFakeDownloader{meta: client.FileMetaInfo{
		Extra: map[string]any{"code": "X"}, Tags: []string{"t"}}}
	ok2, stats2, err2 := downloadTargetsConcurrently(context.Background(),
		cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, f2,
		[]localTarget{{remote: "r", local: filepath.Join(dir, "r")}}, downloadOpts{jobs: 1, withMeta: true})
	if stats2 == nil || len(stats2.Files) != 1 {
		t.Fatalf("withMeta 统计应有 1 个文件，实际 %+v", stats2)
	}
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

// TestManifestVolumeOf 锁定「卷信息在清单里」的判定（0/1/多卷）。
func TestManifestVolumeOf(t *testing.T) {
	t.Parallel()
	none := manifestVolumeOf([]downloadManifestEntry{{Remote: "a/b.txt"}, {Remote: "/x/y.txt"}})
	if len(none) != 0 {
		t.Fatalf("纯路径不应声明卷：%v", none)
	}
	one := manifestVolumeOf([]downloadManifestEntry{{Remote: "volv:/a/b.txt"}, {Remote: "volv:/c.txt"}})
	if len(one) != 1 || one[0] != "volv" {
		t.Fatalf("同卷应去重为 1：%v", one)
	}
	two := manifestVolumeOf([]downloadManifestEntry{{Remote: "vol1:/a"}, {Remote: "vol2:/b"}})
	if len(two) != 2 || two[0] != "vol1" || two[1] != "vol2" {
		t.Fatalf("多卷应按名排序：%v", two)
	}
}

// TestApplyManifestVolume 锁定卷上下文规则（在创建客户端之前）：
// 单卷 ⇒ 设为该卷；与已有卷冲突 ⇒ 报错；多卷 ⇒ 报错（单次清单只支持同卷）。
func TestApplyManifestVolume(t *testing.T) {
	t.Parallel()
	// 未声明卷 ⇒ 不改上下文。
	cmd := &cobra.Command{}
	if err := applyManifestVolume(cmd, []downloadManifestEntry{{Remote: "a/b.txt"}}); err != nil {
		t.Fatalf("纯路径不应报错：%v", err)
	}
	if _, ok := volumectx.From(cmd.Context()); ok {
		t.Fatal("未声明卷不应设置上下文")
	}
	// 单卷 ⇒ 设置（无需 cd/--volume）。
	cmd2 := &cobra.Command{}
	if err := applyManifestVolume(cmd2, []downloadManifestEntry{{Remote: "volA:/a"}}); err != nil {
		t.Fatalf("单卷应成功：%v", err)
	}
	if got, ok := volumectx.From(cmd2.Context()); !ok || got != "volA" {
		t.Fatalf("卷上下文未设置：%q %v", got, ok)
	}
	// 与 cd 的历史卷不同 ⇒ **清单优先**（显式覆盖隐式）。
	cmd3 := &cobra.Command{}
	cmd3.SetContext(volumectx.With(context.Background(), "volB"))
	if err := applyManifestVolume(cmd3, []downloadManifestEntry{{Remote: "volA:/a"}}); err != nil {
		t.Fatalf("清单应覆盖 cd 卷：%v", err)
	}
	if got, _ := volumectx.From(cmd3.Context()); got != "volA" {
		t.Fatalf("清单卷未生效（应为 volA，实际 %q）", got)
	}
	// 多卷 ⇒ 报错。
	cmd4 := &cobra.Command{}
	if err := applyManifestVolume(cmd4, []downloadManifestEntry{{Remote: "vol1:/a"}, {Remote: "vol2:/b"}}); err == nil ||
		!strings.Contains(err.Error(), "跨 2 个卷") {
		t.Fatalf("多卷应报错：%v", err)
	}
}

// TestDownloadTargetsConcurrently_ProgressLines 锁定并发下载的**逐文件输出**（与 upload --jobs 对称）：
// 每个文件完成即打印 `[i/n] 下载: remote → local`，用户能看到进度而不是静默到底。
func TestDownloadTargetsConcurrently_ProgressLines(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	f := &manifestFakeDownloader{}
	var buf bytes.Buffer
	items := []localTarget{
		{remote: "a", local: filepath.Join(dir, "a")},
		{remote: "b", local: filepath.Join(dir, "b")},
		{remote: "c", local: filepath.Join(dir, "c")},
	}
	if _, _, err := downloadTargetsConcurrently(context.Background(),
		cli.IOStreams{Out: &buf, ErrOut: io.Discard}, f, items, downloadOpts{jobs: 2, withMeta: false}); err != nil {
		t.Fatalf("downloadTargetsConcurrently: %v", err)
	}
	out := buf.String()
	// 完成顺序不确定（并发），只要求三条进度行齐全且每个文件都有行。
	for _, want := range []string{"[1/3] 下载:", "[2/3] 下载:", "[3/3] 下载:"} {
		if !strings.Contains(out, want) {
			t.Fatalf("缺少进度行 %q：\n%s", want, out)
		}
	}
	for _, remote := range []string{"下载: a ", "下载: b ", "下载: c "} {
		if !strings.Contains(out, remote) {
			t.Fatalf("缺少文件 %q 的进度行：\n%s", remote, out)
		}
	}
}

// TestDownloadTargetsConcurrently_DisablesProgress 锁定并发下载会**关闭字节级进度**
// （与 upload --jobs 同语义）。
//
// 真机回归（2026-12-11）：`progressSettable` 接口少写 `label` 参数 ⇒ 断言恒 false
// ⇒ 清不掉回调，并发下载仍打印交错进度行。
func TestDownloadTargetsConcurrently_DisablesProgress(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	f := &progressRecorderDownloader{}
	if _, _, err := downloadTargetsConcurrently(context.Background(),
		cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, f,
		[]localTarget{{remote: "a", local: filepath.Join(dir, "a")}}, downloadOpts{jobs: 3, withMeta: false}); err != nil {
		t.Fatalf("downloadTargetsConcurrently: %v", err)
	}
	if !f.progressCleared() {
		t.Fatal("jobs>1 时必须 SetProgress(nil)（否则并发进度行交错/多余）")
	}
}

// progressRecorderDownloader 记录是否被清空进度回调。
type progressRecorderDownloader struct {
	manifestFakeDownloader
	mu       sync.Mutex
	cleared  bool
	assigned bool
}

func (p *progressRecorderDownloader) SetProgress(fn func(label string, read, total int64)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if fn == nil {
		p.cleared = true
	} else {
		p.assigned = true
	}
}

func (p *progressRecorderDownloader) progressCleared() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cleared
}

// TestManifestTargets_LocalIsDir 锁定可诊断错误（2026-12-11）：清单 local 是**已存在目录**时，
// 此前会在下载阶段以「is a directory」失败；现在带行号提示改成完整文件路径。
func TestManifestTargets_LocalIsDir(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	entries := []downloadManifestEntry{{Remote: "a/b.txt", Local: dir, line: 7}}
	_, err := manifestTargets(entries, "v")
	if err == nil || !strings.Contains(err.Error(), "第 7 行") || !strings.Contains(err.Error(), "是目录") {
		t.Fatalf("应带行号提示目录：%v", err)
	}
	if !strings.Contains(err.Error(), "完整文件路径") {
		t.Fatalf("应指路：%v", err)
	}
	// 正常文件路径不受影响。
	items, err := manifestTargets([]downloadManifestEntry{
		{Remote: "a/b.txt", Local: filepath.Join(dir, "b.txt")},
	}, "v")
	if err != nil || len(items) != 1 {
		t.Fatalf("正常路径应通过：%v %+v", err, items)
	}
}

// TestDownloadArgs_ReversedOrder 锁定 download 的**顺序写反**提示（2026-12-11）：
// `download ./local volx:/remote` ⇒ 第 1 个参数被当远端路径 ⇒ 服务端 404（误以为文件不存在）。
func TestDownloadArgs_ReversedOrder(t *testing.T) {
	t.Parallel()
	cmd := NewCmdDownload(clientfactory.NewMock(nil, errFakeInit), cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, &state.State{})
	cmd.SetArgs([]string{"./local.txt", "volx:/remote.txt"})
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "顺序可能写反") {
		t.Fatalf("应提示顺序写反：%v", err)
	}
}

// errFakeInit 是构造失败场景的哨兵错误（顺序校验应先于建客户端触发）。
var errFakeInit = io.ErrUnexpectedEOF
