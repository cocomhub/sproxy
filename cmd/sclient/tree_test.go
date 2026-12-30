// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/cmd/sclient/internal/state"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/client"
)

// tree_test.go 钉住 tree 的**递归渲染语义**（Linux 习惯输出）：目录在前并带 `/`、分支符号、
// 深度限制、dirs-only、结尾统计行。用内存树注入（treeLister 接缝）⇒ 与网络/卷无关。
func TestWalkTree_RendersLinuxStyleTree(t *testing.T) {
	t.Parallel()
	tree := map[string][]client.FileInfo{
		"/a": {
			{Name: "x.bin", Size: 10},
			{Name: "b", IsDir: true},
			{Name: "c.txt", Size: 20},
		},
		"/a/b": {{Name: "deep.txt", Size: 5}},
	}
	list := func(dir string) ([]client.FileInfo, error) { return tree[dir], nil }

	var out bytes.Buffer
	var st treeStats
	if err := walkTree(list, "/a", "", 0, false, &out, &st); err != nil {
		t.Fatalf("walkTree: %v", err)
	}
	got := out.String()
	// 目录优先（b/ 在 c.txt 前），缩进与分支符号正确。
	want := "├── b/\n" +
		"│   └── deep.txt\n" +
		"├── c.txt\n" +
		"└── x.bin\n"
	if got != want {
		t.Fatalf("tree 渲染不符:\n got=%q\nwant=%q", got, want)
	}
	if st.dirs != 1 || st.files != 3 {
		t.Fatalf("统计 dirs=%d files=%d，want 1/3", st.dirs, st.files)
	}

	// --depth 1：只列当前层（不递归）。
	out.Reset()
	st = treeStats{}
	if err := walkTree(list, "/a", "", 1, false, &out, &st); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "deep.txt") {
		t.Fatalf("depth=1 不应递归: %q", out.String())
	}
	// --dirs-only：只显示目录。
	out.Reset()
	st = treeStats{}
	if err := walkTree(list, "/a", "", 0, true, &out, &st); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "c.txt") || strings.Contains(out.String(), "x.bin") {
		t.Fatalf("dirs-only 不应显示文件: %q", out.String())
	}
	if !strings.Contains(out.String(), "b/") {
		t.Fatalf("dirs-only 应显示目录: %q", out.String())
	}
}

// TestTreeCmd_RegisteredWithURIHelp：tree 命令已注册、支持卷 URI 形态的用法说明。
func TestTreeCmd_RegisteredWithURIHelp(t *testing.T) {
	t.Parallel()
	cmd := NewCmdTree(nil, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, nil)
	if cmd.Use != "tree [path]" {
		t.Fatalf("Use=%q", cmd.Use)
	}
	if !strings.Contains(cmd.Long, "卷 URI") {
		t.Fatalf("帮助应说明卷 URI 寻址:\n%s", cmd.Long)
	}
}

// TestBuildTree_StructureDepthAndDirsOnly 锁定 `tree --json` 的结构语义：
// 与文本模式**同一排序/过滤/深度规则**（避免两套口径漂移）。
func TestBuildTree_StructureDepthAndDirsOnly(t *testing.T) {
	t.Parallel()
	tree := map[string][]client.FileInfo{
		"/":    {{Name: "b", IsDir: true}, {Name: "a.txt", Size: 9}},
		"/b":   {{Name: "c", IsDir: true}, {Name: "d.txt"}},
		"/b/c": {{Name: "e.txt"}},
	}
	list := func(dir string) ([]client.FileInfo, error) {
		ents, ok := tree[dir]
		if !ok {
			return nil, fmt.Errorf("no dir %s", dir)
		}
		return ents, nil
	}
	nodes, stats, err := buildTree(list, "/", 0, false)
	if err != nil {
		t.Fatalf("buildTree: %v", err)
	}
	if len(nodes) != 2 || nodes[0].Name != "b" || !nodes[0].IsDir || nodes[1].Name != "a.txt" {
		t.Fatalf("排序/结构不符（目录在前、名字升序）：%+v", nodes)
	}
	if len(nodes[0].Children) != 2 || nodes[0].Children[1].Name != "d.txt" {
		t.Fatalf("子节点不符：%+v", nodes[0].Children)
	}
	if len(nodes[0].Children[0].Children) != 1 {
		t.Fatalf("孙节点不符：%+v", nodes[0].Children[0])
	}
	if stats.dirs != 2 || stats.files != 3 {
		t.Fatalf("统计不符：dirs=%d files=%d", stats.dirs, stats.files)
	}

	// depth=1 ⇒ 只有一层（目录不展开）。
	nodes1, _, derr := buildTree(list, "/", 1, false)
	if derr != nil {
		t.Fatalf("buildTree depth1: %v", derr)
	}
	if len(nodes1[0].Children) != 0 {
		t.Fatalf("depth=1 不应展开子目录：%+v", nodes1[0].Children)
	}

	// dirs-only ⇒ 只留目录。
	nodesD, _, derr2 := buildTree(list, "/", 0, true)
	if derr2 != nil {
		t.Fatalf("buildTree dirs-only: %v", derr2)
	}
	for _, n := range nodesD {
		if !n.IsDir {
			t.Fatalf("dirs-only 不应包含文件：%+v", n)
		}
	}
}

// TestTreeJSON_UsesFileInfoShape 锁定 `tree --json` 的节点形状与 `list/search --json` **一致**：
// 复用 client.FileInfo（name/size/checksum/mod_time/is_dir/volume）+ children。
// 回归背景：此前 tree 自定义 `{name,is_dir,size}` ⇒ 同一个文件两套解析形状且缺字段。
func TestTreeJSON_UsesFileInfoShape(t *testing.T) {
	t.Parallel()
	nodes, _, err := buildTree(func(dir string) ([]client.FileInfo, error) {
		if dir != "/" {
			return nil, nil
		}
		return []client.FileInfo{{Name: "f.bin", Size: 7, Checksum: "abc", ModTime: 123, Volume: "v"}}, nil
	}, "/", 0, false)
	if err != nil {
		t.Fatalf("buildTree: %v", err)
	}
	if len(nodes) != 1 {
		t.Fatalf("节点数 %d", len(nodes))
	}
	if nodes[0].Size != 7 || nodes[0].Checksum != "abc" || nodes[0].ModTime != 123 || nodes[0].Volume != "v" {
		t.Fatalf("节点必须携带完整 FileInfo 字段：%+v", nodes[0].FileInfo)
	}
	b, merr := json.Marshal(nodes[0])
	if merr != nil {
		t.Fatalf("marshal: %v", merr)
	}
	for _, k := range []string{`"name"`, `"size"`, `"checksum"`, `"mod_time"`, `"is_dir"`, `"volume"`} {
		if !strings.Contains(string(b), k) {
			t.Fatalf("JSON 缺字段 %s：%s", k, b)
		}
	}
}

// TestTreeCmd_RejectsNegativeDepth 锁定 tree --depth 负数必须报错：
// 旧实现 renderTreeEntry/buildTree 对 depth<0 走「depth != 1 / depth>1=false ⇒ next=0」分支
// ⇒ 负数被静默当 0（不限深度），显式参数被忽略。
func TestTreeCmd_RejectsNegativeDepth(t *testing.T) {
	t.Parallel()
	factory := clientfactory.NewMock(client.NewFileClient("http://127.0.0.1:1"), nil)
	cmd := NewCmdTree(factory, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, &state.State{})
	cmd.SetArgs([]string{"--depth", "-1", "/"})
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "--depth") {
		t.Fatalf("tree --depth -1 应报错并提及 --depth, got %v", err)
	}
}
