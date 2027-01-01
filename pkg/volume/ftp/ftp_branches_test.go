// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package ftp

// ftp_branches_test.go 用**按脚本应答的极简 FTP 控制连接**驱动登录握手/负回复/数据命令
// 拒绝等分支 —— 这些分支无法用完整 fake 服务端精确构造（它总是「照常成功」）。
//
// 只绑 127.0.0.1；每个 FTPFS 实例独立连接（无共享连接池）。

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// scriptedFTPServer 按脚本逐行应答：连上先发 script[0]，之后每读到一条命令发下一行。
// 脚本元素可含 "\r\n"（多行响应）；特殊值 "CLOSE" 表示直接断开（模拟对端 EOF）。
func scriptedFTPServer(t *testing.T, script []string) string {
	t.Helper()
	ln, lerr := net.Listen("tcp", "127.0.0.1:0")
	if lerr != nil {
		t.Fatalf("监听: %v", lerr)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			go serveScripted(conn, script)
		}
	}()
	return ln.Addr().String()
}

func serveScripted(conn net.Conn, script []string) {
	defer func() { _ = conn.Close() }()
	i := 0
	send := func() bool {
		if i >= len(script) {
			_, _ = fmt.Fprint(conn, "500 script exhausted\r\n")
			return true
		}
		entry := script[i]
		i++
		if entry == "CLOSE" {
			_ = conn.Close()
			return false
		}
		_, _ = fmt.Fprintf(conn, "%s\r\n", entry)
		return true
	}
	if !send() {
		return
	}
	r := bufio.NewReader(conn)
	for {
		if _, rerr := r.ReadString('\n'); rerr != nil {
			return
		}
		if !send() {
			return
		}
	}
}

// loginScript 是成功登录的最小应答序列（greeting → USER → PASS → TYPE）。
func loginScript(extra ...string) []string {
	return append([]string{"220 ready", "331 need pass", "230 logged in", "200 type ok"}, extra...)
}

// TestNewFTPFS_LoginFailureModes 锁定登录握手的每条 fail-closed 分支。
func TestNewFTPFS_LoginFailureModes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		script  []string
		wantSub string // 空 = 只要求报错
	}{
		{"服务端未就绪（非 220）", []string{"421 service not ready"}, "未就绪"},
		{"用户名被拒（非 331）", []string{"220 ready", "530 no such user"}, "用户名被拒"},
		{"密码被拒（非 230）", []string{"220 ready", "331 need pass", "530 bad pass"}, "登录失败"},
		{"首行格式非法", []string{"abc def"}, "响应格式非法"},
		{"握手期对端断开", []string{"220 ready", "CLOSE"}, ""},
		{"多行响应中途断开", []string{"220-line1", "CLOSE"}, "握手失败"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			addr := scriptedFTPServer(t, tc.script)
			_, err := NewFTPFS(ClientConfig{
				URL:         "ftp://user@" + addr,
				Password:    "pw",
				DialTimeout: 3 * time.Second,
			})
			if err == nil {
				t.Fatal("应登录失败")
			}
			if tc.wantSub != "" && !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("错误应含 %q，得到 %v", tc.wantSub, err)
			}
		})
	}
}

// TestNewFTPFS_MultilineGreetingAccepted 锁定多行响应（RFC 959：`220-` 续行到 `220 `）被正确吞掉。
func TestNewFTPFS_MultilineGreetingAccepted(t *testing.T) {
	t.Parallel()
	// 多行响应的续行必须在同一"脚本槽"里一起发出（客户端读到 `220-` 会继续读，不再发命令）。
	addr := scriptedFTPServer(t, []string{"220-Welcome to test server\r\n220 ready", "331 ok", "230 ok", "200 ok"})
	fs, err := NewFTPFS(ClientConfig{URL: "ftp://u@" + addr, Password: "p", DialTimeout: 3 * time.Second})
	if err != nil {
		t.Fatalf("多行 greeting 应登录成功: %v", err)
	}
	_ = fs.Close()
}

// TestPing_Non200Reply 锁定 NOOP 非 200 ⇒ 探测失败（不得报 healthy）。
func TestPing_Non200Reply(t *testing.T) {
	t.Parallel()
	addr := scriptedFTPServer(t, loginScript("502 command not implemented"))
	fs, err := NewFTPFS(ClientConfig{URL: "ftp://u@" + addr, Password: "p", DialTimeout: 3 * time.Second})
	if err != nil {
		t.Fatalf("NewFTPFS: %v", err)
	}
	perr := fs.Ping(context.Background())
	if perr == nil || !strings.Contains(perr.Error(), "NOOP 502") {
		t.Fatalf("NOOP 502 应探测失败，得到 %v", perr)
	}
}

// TestRename_Rejections 锁定 RNFR/RNTO 负回复（非 350 / 非 250）都 fail-closed。
func TestRename_Rejections(t *testing.T) {
	t.Parallel()
	t.Run("RNFR 被拒", func(t *testing.T) {
		t.Parallel()
		addr := scriptedFTPServer(t, loginScript("550 no such file"))
		fs, err := NewFTPFS(ClientConfig{URL: "ftp://u@" + addr, Password: "p", DialTimeout: 3 * time.Second})
		if err != nil {
			t.Fatalf("NewFTPFS: %v", err)
		}
		rerr := fs.Rename(context.Background(), "a.txt", "b.txt")
		if rerr == nil || !strings.Contains(rerr.Error(), "RNFR") || !strings.Contains(rerr.Error(), "被拒") {
			t.Fatalf("RNFR 550 应报被拒，得到 %v", rerr)
		}
	})
	t.Run("RNTO 被拒", func(t *testing.T) {
		t.Parallel()
		addr := scriptedFTPServer(t, loginScript("350 ready for target", "550 permission denied"))
		fs, err := NewFTPFS(ClientConfig{URL: "ftp://u@" + addr, Password: "p", DialTimeout: 3 * time.Second})
		if err != nil {
			t.Fatalf("NewFTPFS: %v", err)
		}
		rerr := fs.Rename(context.Background(), "a.txt", "b.txt")
		if rerr == nil || !strings.Contains(rerr.Error(), "RNTO") || !strings.Contains(rerr.Error(), "被拒") {
			t.Fatalf("RNTO 550 应报被拒，得到 %v", rerr)
		}
	})
}

// TestListDir_OpenDataFailureModes 锁定数据面建立失败的四种分支：
// PASV 非 227 / PASV 地址非法 / 数据命令被拒（not-found ⇒ 包装 os.ErrNotExist）/
// 数据命令权限拒绝（**不得**当 not-found）。
func TestListDir_OpenDataFailureModes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		replies   []string
		wantSub   string
		wantNotEx bool
	}{
		{"PASV 非 227", []string{"425 use PASV first"}, "PASV 失败", false},
		{"PASV 响应无地址", []string{"227 no address"}, "PASV 响应无地址", false},
		{"LIST 被拒（not found）", []string{"227 Entering Passive Mode (127,0,0,1,4,2)", "550 No such file"}, "", true},
		{"LIST 被拒（权限）", []string{"227 Entering Passive Mode (127,0,0,1,4,2)", "550 Permission denied"}, "被拒", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			addr := scriptedFTPServer(t, loginScript(tc.replies...))
			fs, err := NewFTPFS(ClientConfig{URL: "ftp://u@" + addr, Password: "p", DialTimeout: 3 * time.Second})
			if err != nil {
				t.Fatalf("NewFTPFS: %v", err)
			}
			_, lerr := fs.ListDir(context.Background(), "")
			if lerr == nil {
				t.Fatal("应报错")
			}
			if got := errors.Is(lerr, os.ErrNotExist); got != tc.wantNotEx {
				t.Fatalf("errors.Is(ErrNotExist)=%v，want %v（err=%v）", got, tc.wantNotEx, lerr)
			}
			if tc.wantSub != "" && !strings.Contains(lerr.Error(), tc.wantSub) {
				t.Fatalf("错误应含 %q，得到 %v", tc.wantSub, lerr)
			}
		})
	}
}

// TestListDir_DataDialFailure 锁定「PASV 成功但数据端口拨不通」⇒ 明确报数据连接失败。
func TestListDir_DataDialFailure(t *testing.T) {
	t.Parallel()
	// PASV 端口 1（127.0.0.1:1 无监听 ⇒ 立即 refused）。
	addr := scriptedFTPServer(t, loginScript("227 Entering Passive Mode (127,0,0,1,0,1)", "150 opening"))
	fs, err := NewFTPFS(ClientConfig{URL: "ftp://u@" + addr, Password: "p", DialTimeout: 3 * time.Second})
	if err != nil {
		t.Fatalf("NewFTPFS: %v", err)
	}
	if _, lerr := fs.ListDir(context.Background(), ""); lerr == nil || !strings.Contains(lerr.Error(), "数据连接拨号失败") {
		t.Fatalf("数据端口不通应报拨号失败，得到 %v", lerr)
	}
}

// TestResolveDataHost 锁定 PASV 地址回退策略（与 curl/lftp 同）：通配/回环 ⇒ 用控制主机；
// 控制主机本身也是通配/回环 ⇒ 保留 PASV 原值。
func TestResolveDataHost(t *testing.T) {
	t.Parallel()
	cases := []struct {
		dialHost string
		pasvHost string
		want     string
	}{
		{"10.1.2.3", "127.0.0.1", "10.1.2.3"}, // 回环 PASV ⇒ 回退控制主机
		{"10.1.2.3", "0.0.0.0", "10.1.2.3"},   // 通配 PASV ⇒ 回退控制主机
		{"10.1.2.3", "8.8.8.8", "8.8.8.8"},    // 真实 PASV 地址 ⇒ 原样使用
		{"10.1.2.3", "example.com", "example.com"},
		{"127.0.0.1", "127.0.0.1", "127.0.0.1"}, // 控制主机亦回环 ⇒ 保留原值
		{"127.0.0.1", "0.0.0.0", "0.0.0.0"},
		{"0.0.0.0", "127.0.0.1", "127.0.0.1"},
	}
	for _, tc := range cases {
		f := &FTPFS{dialHost: tc.dialHost}
		if got := f.resolveDataHost(tc.pasvHost); got != tc.want {
			t.Errorf("dialHost=%q pasv=%q ⇒ %q，want %q", tc.dialHost, tc.pasvHost, got, tc.want)
		}
	}
}

// TestFTPBackend_ExternalEndpoints 覆盖 ftpExternalBackend 的 FS / OpenURL / Close（此前 0 覆盖）：
// FS 暴露同步视图、OpenURL 走 URLResolver 取 rel 后 OpenRead、Close 关闭控制连接（幂等）。
func TestFTPBackend_ExternalEndpoints(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	srv := newFakeFTPServer(t, "testuser", "testpass")
	srv.mu.Lock()
	srv.files["a.txt"] = "hello-ftp"
	srv.mu.Unlock()

	be, err := newFTPBackend(ctx, volume.Volume{Name: "v", Type: "ftp", Extra: map[string]any{
		"url":      "ftp://testuser@" + srv.addr(),
		"password": "testpass",
	}})
	if err != nil {
		t.Fatalf("newFTPBackend: %v", err)
	}
	if be.FS() == nil {
		t.Fatal("FS() 不得为 nil")
	}
	res, ok := be.(registry.URLResolver)
	if !ok {
		t.Fatal("ftp 后端应实现 registry.URLResolver（OpenURL）")
	}
	rc, oerr := res.OpenURL(ctx, "ftp://v/a.txt")
	if oerr != nil {
		t.Fatalf("OpenURL: %v", oerr)
	}
	body, rerr := io.ReadAll(rc)
	_ = rc.Close()
	if rerr != nil || string(body) != "hello-ftp" {
		t.Fatalf("OpenURL 读回 %q / %v", body, rerr)
	}
	// 空路径 ⇒ URLResolver 明确拒绝（不静默读根）。
	if _, eerr := res.OpenURL(ctx, "ftp://v/"); eerr == nil {
		t.Fatal("空 rel 的 OpenURL 应报错")
	}
	if cerr := be.Close(); cerr != nil {
		t.Fatalf("Close: %v", cerr)
	}
}

// TestNewFTPBackend_ClientConstructFailure 锁定「配置齐备但连不上」⇒ 构造失败（fail-closed 装配）。
func TestNewFTPBackend_ClientConstructFailure(t *testing.T) {
	t.Parallel()
	// 127.0.0.1:1 无监听 ⇒ 拨号立即被拒。
	_, err := newFTPBackend(context.Background(), volume.Volume{Name: "v", Type: "ftp", Extra: map[string]any{
		"url":      "ftp://u@127.0.0.1:1",
		"password": "p",
	}})
	if err == nil || !strings.Contains(err.Error(), "客户端构造失败") {
		t.Fatalf("连不上应构造失败并说明原因，得到 %v", err)
	}
}

// TestParseList_MalformedLines 锁定 LIST 行解析的 fail-closed：缺字段 / size 非数字 /
// 未知类型一律报错（不得静默丢条目 —— 丢条目会让同步引擎以为远端没有该文件）。
func TestParseList_MalformedLines(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		raw     string
		wantSub string
	}{
		{"文件行字段不足", "-rw-r--r-- 1 u g 12", "字段不足"},
		{"文件行 size 非法", "-rw-r--r-- 1 u g abc Jan 1 00:00 x.txt", "size 非法"},
		{"未知类型首字符", "?rw-r--r-- 1 u g 12 Jan 1 00:00 x.txt", "类型未知"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := parseList(tc.raw); err == nil || !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("应报 %q，得到 %v", tc.wantSub, err)
			}
		})
	}
	// 合法行仍要解析正确（防修过头）：目录 / 文件 / 软链。
	got, err := parseList("drwxr-xr-x 2 u g 4096 Jan 1 00:00 sub\n-rw-r--r-- 1 u g 12 Jan 1 00:00 a.txt\nlrwxrwxrwx 1 u g 4 Jan 1 00:00 link -> a.txt\n")
	if err != nil {
		t.Fatalf("合法 LIST 解析失败: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("应解析 3 条，得到 %d（%+v）", len(got), got)
	}
	if !got[0].IsDir || got[0].Name != "sub" {
		t.Errorf("目录条目解析错误: %+v", got[0])
	}
	if got[1].IsDir || got[1].Size != 12 || got[1].Name != "a.txt" {
		t.Errorf("文件条目解析错误: %+v", got[1])
	}
	if !got[2].IsSymlink || got[2].Name != "link" {
		t.Errorf("软链条目解析错误: %+v", got[2])
	}
}
