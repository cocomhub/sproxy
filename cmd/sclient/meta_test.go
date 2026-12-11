// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/cmd/sclient/internal/state"
	"github.com/cocomhub/sproxy/cmd/sclient/internal/volumectx"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/client"
	"github.com/cocomhub/sproxy/pkg/netutil"
	"github.com/spf13/cobra"
)

// newMetaTestRoot 构造带上 meta 子命令的测试根命令，并注册 server/auth-token 两个 persistent flag。
func newMetaTestRoot(svc *client.FileClient, ios cli.IOStreams) *cobra.Command {
	root := &cobra.Command{Use: "sclient"}
	root.PersistentFlags().String("server", "", "")
	root.PersistentFlags().String("access-key", "", "")
	root.PersistentFlags().String("access-key-secret", "", "")
	// 注册其余 factory 依赖的 persistent flags（NewClient 会读取 json/insecure 等）
	root.PersistentFlags().String("chunk-size", "", "")
	root.PersistentFlags().Bool("json", false, "")
	root.PersistentFlags().String("client-cert", "", "")
	root.PersistentFlags().String("client-key", "", "")
	root.PersistentFlags().Bool("client-cert-allow-missing", false, "")
	root.PersistentFlags().Bool("allow-transport-fallback", false, "")
	root.PersistentFlags().Bool("insecure", false, "")
	root.PersistentFlags().String("ca-file", "", "")
	root.AddCommand(NewCmdMeta(clientfactory.NewMock(svc, nil), ios, &state.State{}))
	return root
}

func TestMetaCmd_Use(t *testing.T) {
	factory := clientfactory.NewMock(nil, nil)
	cmd := NewCmdMeta(factory, cli.IOStreams{Out: io.Discard}, &state.State{})
	if !strings.HasPrefix(cmd.Use, "meta") {
		t.Errorf("metaCmd.Use = %q, want prefix 'meta'", cmd.Use)
	}
	found := false
	for _, c := range cmd.Commands() {
		if c.Name() == "version" {
			found = true
		}
	}
	if !found {
		t.Error("expected meta to have 'version' subcommand")
	}
}

func TestMetaVersionListCmd_Integration(t *testing.T) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/versions" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"versions": []client.VersionInfo{
				{Filename: "file.txt", VersionID: 1, Size: 100, CreatedAt: "2026-01-01T00:00:00Z"},
			},
		})
	}))
	defer mock.Close()

	var buf strings.Builder
	svc := client.NewFileClient(mock.URL)
	root := newMetaTestRoot(svc, cli.IOStreams{Out: &buf, ErrOut: io.Discard})
	root.SetArgs([]string{"meta", "version", "list", "file.txt", "--server", mock.URL})
	if err := root.Execute(); err != nil {
		t.Fatalf("meta version list failed: %v", err)
	}
	if !strings.Contains(buf.String(), "file.txt") {
		t.Errorf("expected output to contain 'file.txt', got: %s", buf.String())
	}
}

func TestMetaVersionRestoreCmd_Integration(t *testing.T) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/api/versions/restore" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"success":true,"message":"restored"}`))
	}))
	defer mock.Close()

	var buf strings.Builder
	svc := client.NewFileClient(mock.URL)
	root := newMetaTestRoot(svc, cli.IOStreams{Out: &buf, ErrOut: io.Discard})
	root.SetArgs([]string{"meta", "version", "restore", "file.txt", "2", "--server", mock.URL})
	if err := root.Execute(); err != nil {
		t.Fatalf("meta version restore failed: %v", err)
	}
	if !strings.Contains(buf.String(), "已恢复") {
		t.Errorf("expected output to contain '已恢复', got: %s", buf.String())
	}
}

func TestMetaVersionDeleteCmd_Integration(t *testing.T) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "DELETE" || r.URL.Path != "/api/versions" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"success":true,"message":"deleted"}`))
	}))
	defer mock.Close()

	var buf strings.Builder
	svc := client.NewFileClient(mock.URL)
	root := newMetaTestRoot(svc, cli.IOStreams{Out: &buf, ErrOut: io.Discard})
	root.SetArgs([]string{"meta", "version", "delete", "file.txt", "3", "--server", mock.URL})
	if err := root.Execute(); err != nil {
		t.Fatalf("meta version delete failed: %v", err)
	}
	if !strings.Contains(buf.String(), "已删除") {
		t.Errorf("expected output to contain '已删除', got: %s", buf.String())
	}
}

func TestMetaCmd_FileInfo(t *testing.T) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/files/stat" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		w.Header().Set("X-File-Checksum", "abc123")
		w.Header().Set("X-File-Size", strconv.FormatInt(1024, 10))
		w.Header().Set("X-File-IsDir", "false")
		w.WriteHeader(http.StatusOK)
	}))
	defer mock.Close()

	var buf strings.Builder
	svc := client.NewFileClient(mock.URL)
	root := newMetaTestRoot(svc, cli.IOStreams{Out: &buf, ErrOut: io.Discard})
	root.SetArgs([]string{"meta", "file.txt", "--server", mock.URL})
	if err := root.Execute(); err != nil {
		t.Fatalf("meta command failed: %v", err)
	}
	if !strings.Contains(buf.String(), "file.txt") {
		t.Errorf("expected output to contain 'file.txt', got: %s", buf.String())
	}
}

// TestParseMetaSetArgs_ThreeModes 钉住 meta set 的三模式归一（默认合并非覆盖）。
// 变异：把默认 mode 改成 replace → 本用例红。
func TestParseMetaSetArgs_ThreeModes(t *testing.T) {
	t.Parallel()
	newCmd := func(extra, del string, replace bool) *cobra.Command {
		c := &cobra.Command{}
		c.Flags().String("extra", "", "")
		c.Flags().String("delete", "", "")
		c.Flags().Bool("replace", false, "")
		_ = c.Flags().Set("extra", extra)
		_ = c.Flags().Set("delete", del)
		_ = c.Flags().Set("replace", "false")
		if replace {
			_ = c.Flags().Set("replace", "true")
		}
		return c
	}
	// 默认 = merge（新增非覆盖）
	if _, mode, err := parseMetaSetArgs(newCmd(`{"code":"X"}`, "", false)); err != nil || mode != client.MetaUpdateMerge {
		t.Fatalf("默认应 merge, got %s err=%v", mode, err)
	}
	// --replace = 整表替换
	if _, mode, err := parseMetaSetArgs(newCmd(`{"code":"X"}`, "", true)); err != nil || mode != client.MetaUpdateReplace {
		t.Fatalf("--replace 应 replace, got %s err=%v", mode, err)
	}
	// --delete = 删键
	extra, mode, err := parseMetaSetArgs(newCmd("", "code,maker", false))
	if err != nil || mode != client.MetaUpdateDelete {
		t.Fatalf("--delete 应 delete, got %s err=%v", mode, err)
	}
	if _, ok := extra["code"]; !ok {
		t.Fatalf("--delete 应含 code 键: %v", extra)
	}
	// --delete 与 --extra 互斥
	if _, _, err := parseMetaSetArgs(newCmd(`{"code":"X"}`, "code", false)); err == nil {
		t.Fatal("--delete 与 --extra 应互斥")
	}
	// 空 --extra 无 --delete → 报错
	if _, _, err := parseMetaSetArgs(newCmd("", "", false)); err == nil {
		t.Fatal("空 --extra 应报错")
	}
}

// TestPrintMetaJSON_SingleDocument 锁定 `meta --json` 只输出**一个** JSON 文档。
//
// 真机回归（2026-12-10）：此前 PrintStat + printMetaExtraFor 各输出一段 ⇒
// `json.load` 报 "Extra data: line 2 column 1"，脚本无法解析。
func TestPrintMetaJSON_SingleDocument(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/files/meta" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"extra":{"code":"X"},"mtime":"2026-12-10T00:00:00Z","tags":["a"]}`))
	}))
	t.Cleanup(srv.Close)
	svc := client.NewFileClient(srv.URL, client.WithHTTPClient(&http.Client{Transport: netutil.IsolatedTransport()}))

	cmd := &cobra.Command{}
	cmd.Flags().Bool("json", false, "")
	cmd.Flags().Bool("raw", false, "")
	if err := cmd.Flags().Set("json", "true"); err != nil {
		t.Fatalf("set flag: %v", err)
	}
	var buf bytes.Buffer
	ios := cli.IOStreams{Out: &buf, ErrOut: io.Discard}
	info := &client.FileInfo{Name: "a.bin", Size: 7, Checksum: "abc", ModTime: 5, Volume: "v"}
	if err := printMetaJSON(cmd, ios, svc, "a.bin", info); err != nil {
		t.Fatalf("printMetaJSON: %v", err)
	}
	// 整个输出必须能被**一次**解析（多文档会报 Extra data）。
	var doc map[string]any
	if err := json.Unmarshal(buf.Bytes(), &doc); err != nil {
		t.Fatalf("输出不是单个 JSON 文档: %v\n%s", err, buf.String())
	}
	if doc["name"] != "a.bin" || doc["type"] != "file" || doc["volume"] != "v" {
		t.Fatalf("文件字段不符：%v", doc)
	}
	if tags, _ := doc["tags"].([]any); len(tags) != 1 || tags[0] != "a" {
		t.Fatalf("tags 投影丢失：%v（doc=%v）", doc["tags"], doc)
	}
	if extra, _ := doc["extra"].(map[string]any); extra["code"] != "X" {
		t.Fatalf("extra 丢失：%v", doc["extra"])
	}
}

// TestMetaSet_VolumeURIParsed 锁定 `meta set` 与其它命令**同一卷上下文语义**：
// `<卷>:/<路径>` 必须被剥离并设卷，而不是当成相对路径拼上 cwd。
//
// 真机回归（2026-12-10）：`sclient meta set vaultlocal:/mjobs/src/x.txt --extra …`
// 发出 `filename=testdata/era/vaultlocal:/mjobs/src/x.txt`（cwd 前缀 + 未剥离 URI）⇒ 409。
func TestMetaSet_VolumeURIParsed(t *testing.T) {
	t.Parallel()
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && r.URL.Path == "/api/files/meta" {
			gotQuery = r.URL.RawQuery
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"success":true}`))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	svc := client.NewFileClient(srv.URL, client.WithHTTPClient(&http.Client{Transport: netutil.IsolatedTransport()}))

	st := &state.State{CurrentDir: "testdata/era"}
	f := &volRecordingFactory{svc: svc}
	cmd := newCmdMetaSet(f, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, st)
	root := &cobra.Command{Use: "meta"}
	root.AddCommand(cmd)
	root.SetArgs([]string{"set", "volX:/dir/a.txt", "--extra", `{"code":"X"}`})
	if err := root.Execute(); err != nil {
		t.Fatalf("execute: %v", err)
	}
	q, err := url.ParseQuery(gotQuery)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if got := q.Get("filename"); got != "dir/a.txt" {
		t.Fatalf("filename 应为剥离卷 URI 后的纯路径，实际 %q", got)
	}
	// 卷上下文经 cmd.Context() 传给客户端工厂（真实 factory 据此设置 client.volume）。
	if f.vol != "volX" {
		t.Fatalf("工厂收到的卷上下文应为 volX，实际 %q", f.vol)
	}
}

// volRecordingFactory 记录 NewClient 时命令上下文里的卷（真实 factory 正是这么读的）。
type volRecordingFactory struct {
	svc *client.FileClient
	vol string
}

func (f *volRecordingFactory) NewClient(cmd *cobra.Command) (*client.FileClient, error) {
	if v, ok := volumectx.From(cmd.Context()); ok {
		f.vol = v
	}
	return f.svc, nil
}
