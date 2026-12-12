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
)

// fakeTree 是 remoteTree 的替身：按目录返回条目，下载时记录 (remote, local)。
type fakeTree struct {
	mu         sync.Mutex // 并发下载时多 goroutine 写 downloaded（-race 实测）
	tree       map[string][]client.FileInfo
	downloaded []string
	errOn      string
}

func (f *fakeTree) List(_ context.Context, subdirs ...string) ([]client.FileInfo, error) {
	d := ""
	if len(subdirs) > 0 {
		d = subdirs[0]
	}
	ents, ok := f.tree[d]
	if !ok {
		return nil, fmt.Errorf("no such dir: %s", d)
	}
	return ents, nil
}

func (f *fakeTree) DownloadResumable(_ context.Context, remote, local string) error {
	if remote == f.errOn {
		return fmt.Errorf("boom")
	}
	if err := os.MkdirAll(filepath.Dir(local), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(local, []byte("x"), 0o600); err != nil {
		return err
	}
	f.mu.Lock()
	f.downloaded = append(f.downloaded, remote+"->"+local)
	f.mu.Unlock()
	return nil
}

// GetFileMetaInfo 让 fakeTree 满足 remoteDownloader（无 meta ⇒ 不写侧车）。
func (f *fakeTree) GetFileMetaInfo(_ context.Context, _ string) (client.FileMetaInfo, error) {
	return client.FileMetaInfo{}, nil
}

// TestWalkLocalTargets_RecursiveStructure 递归下载：**保留相对结构**、目录先建、逐文件下载。
func TestWalkLocalTargets_RecursiveStructure(t *testing.T) {
	t.Parallel()
	tree := &fakeTree{tree: map[string][]client.FileInfo{
		"series":     {{Name: "a.txt"}, {Name: "sub", IsDir: true}},
		"series/sub": {{Name: "b.txt"}},
	}}
	out := filepath.Join(t.TempDir(), "out")
	var total int
	if err := walkLocalTargets(context.Background(), nil, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, tree, "series", out, new(int), &total, 1, false, new(*TransferStats), downloadDecryptor{}); err != nil {
		t.Fatalf("walk: %v", err)
	}
	if total != 2 {
		t.Fatalf("应下载 2 个文件，实得 %d", total)
	}
	for _, rel := range []string{"a.txt", filepath.Join("sub", "b.txt")} {
		if _, err := os.Stat(filepath.Join(out, rel)); err != nil {
			t.Fatalf("本地应存在 %s（结构保留）: %v", rel, err)
		}
	}
	tree.mu.Lock()
	got := len(tree.downloaded)
	tree.mu.Unlock()
	if got != 2 {
		t.Fatalf("下载调用应 2 次，实得 %d", got)
	}
}

// TestWalkLocalTargets_FailsFast 单文件失败 ⇒ 立即返回错误（不静默继续）。
func TestWalkLocalTargets_FailsFast(t *testing.T) {
	t.Parallel()
	tree := &fakeTree{
		tree:  map[string][]client.FileInfo{"series": {{Name: "bad.bin"}, {Name: "ok.bin"}}},
		errOn: "series/bad.bin",
	}
	var total int
	err := walkLocalTargets(context.Background(), nil, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, tree, "series", t.TempDir(), new(int), &total, 1, false, new(*TransferStats), downloadDecryptor{})
	if err == nil {
		t.Fatal("单文件下载失败必须报错")
	}
}

// TestWalkLocalTargets_EmptyDir 空目录 ⇒ total=0（调用方据此报「空或不存在」，不静默成功）。
func TestWalkLocalTargets_EmptyDir(t *testing.T) {
	t.Parallel()
	tree := &fakeTree{tree: map[string][]client.FileInfo{"empty": {}}}
	var total int
	if err := walkLocalTargets(context.Background(), nil, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, tree, "empty", t.TempDir(), new(int), &total, 1, false, new(*TransferStats), downloadDecryptor{}); err != nil {
		t.Fatalf("walk: %v", err)
	}
	if total != 0 {
		t.Fatalf("空目录应 0 个文件，实得 %d", total)
	}
}

// TestWalkLocalTargets_ConcurrentJobs 并发下载（jobs=3）：全部成功、结构保留、计数正确。
func TestWalkLocalTargets_ConcurrentJobs(t *testing.T) {
	t.Parallel()
	tree := &fakeTree{tree: map[string][]client.FileInfo{
		"series":     {{Name: "a.txt"}, {Name: "b.txt"}, {Name: "c.txt"}},
		"series/sub": {{Name: "d.txt"}},
	}}
	out := filepath.Join(t.TempDir(), "out")
	var total int
	if err := walkLocalTargets(context.Background(), nil, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, tree, "series", out, new(int), &total, 3, false, new(*TransferStats), downloadDecryptor{}); err != nil {
		t.Fatalf("walk: %v", err)
	}
	if total != 3 {
		t.Fatalf("应下载 3 个文件，实得 %d", total)
	}
}

// TestWalkLocalTargets_ConcurrentFailureAggregated 并发模式下单个失败 ⇒ 其余仍下载，最后**汇总报错**
// （批量场景尽最大努力，但绝不静默成功）。
func TestWalkLocalTargets_ConcurrentFailureAggregated(t *testing.T) {
	t.Parallel()
	tree := &fakeTree{
		tree:  map[string][]client.FileInfo{"series": {{Name: "bad.bin"}, {Name: "ok1.bin"}, {Name: "ok2.bin"}}},
		errOn: "series/bad.bin",
	}
	var total int
	err := walkLocalTargets(context.Background(), nil, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, tree, "series", t.TempDir(), new(int), &total, 3, false, new(*TransferStats), downloadDecryptor{})
	if err == nil {
		t.Fatal("存在失败文件必须返回错误（不静默成功）")
	}
	if !strings.Contains(err.Error(), "1/3") {
		t.Fatalf("错误应汇总失败数（1/3），实得: %v", err)
	}
	if total != 2 {
		t.Fatalf("其余 2 个文件仍应下载成功，实得 %d", total)
	}
}

// TestPlanLocalTargets_ConcurrentStableOrder 锁定并发规划的**输出稳定性**（2026-12-11）：
// 子目录并发列举后，结果必须按目录条目的原始顺序合并（与并发完成顺序无关）。
func TestPlanLocalTargets_ConcurrentStableOrder(t *testing.T) {
	t.Parallel()
	// 6 个子目录（> planConcurrency），每个含 2 个文件。
	tree := map[string][]client.FileInfo{}
	for _, d := range []string{"d1", "d2", "d3", "d4", "d5", "d6"} {
		tree["root/"+d] = []client.FileInfo{{Name: "a.txt"}, {Name: "b.txt"}}
	}
	root := []client.FileInfo{}
	for _, d := range []string{"d1", "d2", "d3", "d4", "d5", "d6"} {
		root = append(root, client.FileInfo{Name: d, IsDir: true})
	}
	tree["root"] = root
	f := &fakeTree{tree: tree}
	for i := range 5 { // 重复 5 次：并发完成顺序随机，输出必须一致
		items, err := planLocalTargets(context.Background(), f, "root", t.TempDir())
		if err != nil {
			t.Fatalf("planLocalTargets: %v", err)
		}
		if len(items) != 12 {
			t.Fatalf("应有 12 个文件，实际 %d", len(items))
		}
		want := []string{"root/d1/a.txt", "root/d1/b.txt", "root/d2/a.txt", "root/d2/b.txt",
			"root/d3/a.txt", "root/d3/b.txt", "root/d4/a.txt", "root/d4/b.txt",
			"root/d5/a.txt", "root/d5/b.txt", "root/d6/a.txt", "root/d6/b.txt"}
		for j, w := range want {
			if items[j].remote != w {
				t.Fatalf("第 %d 轮顺序不稳定：items[%d]=%s want %s", i, j, items[j].remote, w)
			}
		}
	}
}
