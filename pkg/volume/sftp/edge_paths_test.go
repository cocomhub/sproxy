// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sftp

// edge_paths_test.go 补 SFTP 后端的失败路径与后端访问器（此前 `FS`/`OpenURL`/`Close`
// 0%，`buildSSHAuth` 37.5%、`Delete` 50%、`Ping` 60%、`WriteFile` 64.7%、`Rename` 66.7%、
// `ListDir` 75%、`OpenRead` 75%、`NewSFTPFS` 75.9%、`Stat` 77.8%、`MakeDir` 83.3%）。

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// TestBuildSSHAuth_States：私钥优先 / 密码兜底 / 两者皆空 fail-closed / 坏私钥报错。
func TestBuildSSHAuth_States(t *testing.T) {
	t.Parallel()
	if _, err := buildSSHAuth("", ""); err == nil {
		t.Fatal("两者都空应报错（fail-closed：SFTP 无匿名目标）")
	}
	auth, err := buildSSHAuth("", "pw")
	if err != nil || len(auth) != 1 {
		t.Fatalf("仅密码应 1 个方法: n=%d err=%v", len(auth), err)
	}
	if _, badErr := buildSSHAuth("not-a-pem", "pw"); badErr == nil || !strings.Contains(badErr.Error(), "私钥解析失败") {
		t.Fatalf("坏私钥应报「私钥解析失败」，got %v", badErr)
	}

	key, gerr := rsa.GenerateKey(rand.Reader, 2048)
	if gerr != nil {
		t.Fatalf("生成 RSA: %v", gerr)
	}
	blk, merr := ssh.MarshalPrivateKey(key, "")
	if merr != nil {
		t.Fatalf("MarshalPrivateKey: %v", merr)
	}
	pemText := string(pem.EncodeToMemory(blk))
	auth, err = buildSSHAuth(pemText, "pw")
	if err != nil || len(auth) != 1 {
		t.Fatalf("合法私钥应 1 个方法（且私钥优先）: n=%d err=%v", len(auth), err)
	}
}

// errReader 在第一次 Read 后返回错误，用于驱动 WriteFile 的「写入中途失败」分支。
type errReader struct{ done bool }

func (r *errReader) Read(p []byte) (int, error) {
	if r.done {
		return 0, errors.New("模拟读源失败")
	}
	r.done = true
	copy(p, "partial")
	return 7, nil
}

// TestSFTPFS_ErrorPaths：幂等删除 / 缺文件 / 目录当文件写 / 写入中途失败 / 重命名失败 /
// 重复建目录 / Close 幂等与关闭后 Ping。
func TestSFTPFS_ErrorPaths(t *testing.T) {
	t.Parallel()
	fs := newTestSFTPClient(t, nil)
	ctx := t.Context()

	// 不存在路径：ListDir → (nil,nil)；Stat → (nil,nil)；Delete → 幂等 nil；OpenRead/Rename 报错。
	if got, err := fs.ListDir(ctx, "nope-dir"); err != nil || len(got) != 0 {
		t.Fatalf("不存在目录应空列表: len=%d err=%v", len(got), err)
	}
	if e, err := fs.Stat(ctx, "nope-file"); err != nil || e != nil {
		t.Fatalf("不存在条目应 (nil,nil): %+v err=%v", e, err)
	}
	if err := fs.Delete(ctx, "nope-file"); err != nil {
		t.Fatalf("删除不存在文件应幂等 nil，got %v", err)
	}
	if rc, err := fs.OpenRead(ctx, "nope-file"); err == nil {
		_ = rc.Close()
		t.Fatal("打开不存在文件应报错")
	}
	if err := fs.Rename(ctx, "nope-a", "b"); err == nil {
		t.Fatal("重命名不存在源应报错")
	}

	// 重复建目录 → 幂等 nil。
	if err := fs.MakeDir(ctx, "d"); err != nil {
		t.Fatalf("首次 MakeDir: %v", err)
	}
	if err := fs.MakeDir(ctx, "d"); err != nil {
		t.Fatalf("重复 MakeDir 应幂等 nil，got %v", err)
	}

	// 把目录当文件写：Create 失败 → 报错。
	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, "d", strings.NewReader("x"), 1, 0); err == nil {
		t.Fatal("目标为目录时 WriteFile 应报错")
	}

	// 写入中途失败：报错且**不留下半写临时文件**。
	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, "mid.txt", &errReader{}, 7, 0); err == nil {
		t.Fatal("源读失败时 WriteFile 应报错")
	}
	if e, err := fs.Stat(ctx, "mid.txt.sproxy-tmp"); err != nil || e != nil {
		t.Fatalf("失败后不得残留临时文件: %+v err=%v", e, err)
	}

	// 根条目：Stat("") 名称为空（区别于普通条目）。
	if e, err := fs.Stat(ctx, ""); err != nil || e == nil || e.Name != "" {
		t.Fatalf("Stat(\"\") 应根条目且名称为空: %+v err=%v", e, err)
	}

	// Ping 正常；Close 幂等；关闭后 Ping 明确报「连接已关闭」（而不是 nil panic）。
	if err := fs.Ping(ctx); err != nil {
		t.Fatalf("Ping: %v", err)
	}
	if err := fs.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := fs.Close(); err != nil {
		t.Fatalf("Close 第二次应幂等 nil，got %v", err)
	}
	if err := fs.Ping(ctx); err == nil || !strings.Contains(err.Error(), "连接已关闭") {
		t.Fatalf("关闭后 Ping 应报连接已关闭，got %v", err)
	}
}

// newSFTPClientWithURLPath 起一个内存 SFTP server，并**用 URL path 指定远端根**
// （覆盖 `root = strings.TrimPrefix(u.Path, "/")` 分支，不设 cfg.Root）。
func newSFTPClientWithURLPath(t *testing.T, root string) *SFTPFS {
	t.Helper()
	ln, sshCfg := newSFTPTestServer(t, root)
	go serveSFTPTestConns(ln, sshCfg, root)
	_, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatalf("拆分监听地址: %v", err)
	}
	// URL path 必须与 root 同值（去掉前导 /），使 abs() 与既有夹具一致。
	urlRoot := strings.ReplaceAll(root, "\\", "/")
	urlRoot = strings.TrimPrefix(urlRoot, "/")
	cfg := ClientConfig{
		URL:         fmt.Sprintf("sftp://testuser@127.0.0.1:%s/%s", port, urlRoot),
		Password:    "testpass",
		DialTimeout: 5 * time.Second,
	}
	fs, err := NewSFTPFS(cfg)
	if err != nil {
		t.Fatalf("NewSFTPFS(url path root): %v", err)
	}
	t.Cleanup(func() { _ = fs.Close() })
	return fs
}

// TestNewSFTPFS_URLPathRootAndBadURL：URL path 作为根可用；非法 URL 报错。
func TestNewSFTPFS_URLPathRootAndBadURL(t *testing.T) {
	t.Parallel()
	fs := newSFTPClientWithURLPath(t, t.TempDir())
	if err := fs.WriteFile(t.Context(), syncpkg.LogicalKey{}, "a/b.txt", strings.NewReader("hi"), 2, 0); err != nil {
		t.Fatalf("URL path 根写入: %v", err)
	}
	if e, err := fs.Stat(t.Context(), "a/b.txt"); err != nil || e == nil || e.Size != 2 {
		t.Fatalf("URL path 根读取条目: %+v err=%v", e, err)
	}

	// 非法 URL（非 sftp scheme / 缺 user / 缺 host）全部报错。
	for _, bad := range []string{
		"http://user@host/x",
		"sftp://host/x",
		"sftp://user@/x",
		"sftp://%zz",
	} {
		if _, err := NewSFTPFS(ClientConfig{URL: bad, Password: "pw"}); err == nil {
			t.Fatalf("非法 URL %q 应报错", bad)
		}
	}
	// 默认端口（无 :port）→ 拨 22 失败（测试环境无 SFTP 22，仅验证错误被包装）。
	if _, err := NewSFTPFS(ClientConfig{URL: "sftp://user@127.0.0.1", Password: "pw", DialTimeout: 300 * time.Millisecond}); err == nil {
		t.Fatal("拨号失败应报错")
	}
}

// TestSFTPBackend_AccessorsAndOpenURL：ExternalBackend 三方法 + HealthProbe + URLResolver。
func TestSFTPBackend_AccessorsAndOpenURL(t *testing.T) {
	t.Parallel()
	fs := newTestSFTPClient(t, nil)
	b := &sftpExternalBackend{fs: fs}
	ctx := t.Context()

	if b.FS() != fs {
		t.Fatal("FS() 应返回持有的 SFTPFS")
	}
	if err := b.Ping(ctx); err != nil {
		t.Fatalf("Ping: %v", err)
	}
	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, "docs/a.txt", strings.NewReader("hello"), 5, 0); err != nil {
		t.Fatalf("写入夹具: %v", err)
	}

	// OpenURL 成功：取 path 段后 FS.OpenRead。
	rc, err := b.OpenURL(ctx, "sftp://vol/docs/a.txt")
	if err != nil {
		t.Fatalf("OpenURL 成功路径: %v", err)
	}
	got, rerr := io.ReadAll(rc)
	_ = rc.Close()
	if rerr != nil || string(got) != "hello" {
		t.Fatalf("OpenURL 内容不符: %q err=%v", got, rerr)
	}
	// 空路径 ⇒ fail-closed 报错（不得读根）。
	if rc, err := b.OpenURL(ctx, "sftp://vol/"); err == nil {
		_ = rc.Close()
		t.Fatal("空 rel 应报错")
	}
	// 非法 URL ⇒ 报错。
	if rc, err := b.OpenURL(ctx, "sftp://vol/\x01bad"); err == nil {
		_ = rc.Close()
		t.Fatal("非法 URL 应报错")
	}
	// Close 透传底层（幂等）。
	if err := b.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := b.Close(); err != nil {
		t.Fatalf("重复 Close 应幂等 nil，got %v", err)
	}
}

// TestNewSFTPBackend_ConstructionAndErrors：合法 Extra 构造（含 URL 拨通）与构造失败包装。
func TestNewSFTPBackend_ConstructionAndErrors(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	ln, sshCfg := newSFTPTestServer(t, root)
	go serveSFTPTestConns(ln, sshCfg, root)
	_, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatalf("拆分监听地址: %v", err)
	}
	v := volume.Volume{
		Name: "sftpv", Type: "sftp-edge",
		Extra: map[string]any{
			"url":      fmt.Sprintf("sftp://testuser@127.0.0.1:%s", port),
			"password": "testpass",
			"root":     root,
		},
	}
	be, berr := newSFTPBackend(t.Context(), v)
	if berr != nil {
		t.Fatalf("合法配置应构造成功: %v", berr)
	}
	t.Cleanup(func() { _ = be.Close() })
	if be.FS() == nil {
		t.Fatal("构造出的后端 FS 不得为 nil")
	}

	// 客户端构造失败（非法 URL）必须被包装成「客户端构造失败」。
	bad := v
	bad.Extra = map[string]any{"url": "http://user@host/x", "password": "pw"}
	if _, err := newSFTPBackend(t.Context(), bad); err == nil || !strings.Contains(err.Error(), "客户端构造失败") {
		t.Fatalf("非法 URL 应包装「客户端构造失败」，got %v", err)
	}
}
