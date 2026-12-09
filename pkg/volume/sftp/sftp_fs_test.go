// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sftp

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"fmt"
	"net"
	"testing"
	"time"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/sync/fstest"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// newTestSFTPClient 起一个内存 SFTP server（ssh + sftp，只绑 127.0.0.1），
// 返回客户端配置 URL + 密码。测试结束自动关闭 server 与客户端。
func newTestSFTPClient(t *testing.T, clientCfg *ClientConfig) *SFTPFS {
	t.Helper()
	// 内存 FS 根（测试临时目录）：sftp server 绑定该目录为工作目录
	//    （不绑则用进程 CWD——CI runner 只读/权限差异导致 Mkdir/Create 失败）。
	root := t.TempDir()
	ln, sshCfg := newSFTPTestServer(t, root)
	go serveSFTPTestConns(ln, sshCfg, root)
	// 构造客户端配置。
	host, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatalf("监听地址: %v", err)
	}
	_ = host // 127.0.0.1
	cfg := ClientConfig{
		URL:         fmt.Sprintf("sftp://testuser@127.0.0.1:%s", port),
		Password:    "testpass",
		DialTimeout: 5 * time.Second,
	}
	// 客户端 root 设为 server 工作目录（绝对路径合法且隔离）：
	// 否则 root 空 → abs() 返回 "/sub"（系统根绝对路径）绕过 WithServerWorkingDirectory
	// → CI 非 root 用户 Mkdir /sub 权限拒绝（本地 PASS 因环境可写）。
	if clientCfg != nil && clientCfg.Root != "" {
		cfg.Root = clientCfg.Root
	} else {
		cfg.Root = root
	}
	fs, err := NewSFTPFS(cfg)
	if err != nil {
		t.Fatalf("NewSFTPFS: %v", err)
	}
	t.Cleanup(func() { _ = fs.Close() })
	return fs
}

// newSFTPTestServer 生成临时 ssh host key + ssh server 配置，监听 127.0.0.1。
func newSFTPTestServer(t *testing.T, root string) (net.Listener, *ssh.ServerConfig) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("生成 host key: %v", err)
	}
	hostKey, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatalf("host key signer: %v", err)
	}
	// ssh server 配置（密码认证 testpass；host key；no shell）。
	sshCfg := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			if string(pass) == "testpass" {
				return nil, nil
			}
			return nil, fmt.Errorf("密码错误")
		},
	}
	sshCfg.AddHostKey(hostKey)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("监听: %v", err)
	}
	t.Cleanup(func() { ln.Close() })
	return ln, sshCfg
}

// serveSFTPTestConns accept 循环：每个连接跑 sftp server。
func serveSFTPTestConns(ln net.Listener, sshCfg *ssh.ServerConfig, root string) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go handleSFTPTestConn(conn, sshCfg, root)
	}
}

// handleSFTPTestConn 跑单个 ssh + sftp 会话。
func handleSFTPTestConn(conn net.Conn, sshCfg *ssh.ServerConfig, root string) {
	defer conn.Close()
	_, chans, reqs, connErr := ssh.NewServerConn(conn, sshCfg)
	if connErr != nil {
		return
	}
	go ssh.DiscardRequests(reqs)
	for newChan := range chans {
		if newChan.ChannelType() != "session" {
			newChan.Reject(ssh.UnknownChannelType, "unknown channel type")
			continue
		}
		ch, requests, chanErr := newChan.Accept()
		if chanErr != nil {
			continue
		}
		go func(in <-chan *ssh.Request) {
			for req := range in {
				ok := req.Type == "subsystem" && len(req.Payload) > 4 && string(req.Payload[4:]) == "sftp"
				req.Reply(ok, nil)
			}
		}(requests)
		server, srvErr := sftp.NewServer(ch, sftp.WithServerWorkingDirectory(root))
		if srvErr != nil {
			continue
		}
		go func() {
			defer server.Close()
			_ = server.Serve()
		}()
	}
}

// TestSFTPFS_WriteReadDelete 验证 Write/Read/Delete 往返。
//
// 断言已抽到 `pkg/sync/fstest.CoreSuite`：此前这里只断言「删除后 Stat 的 err 为 nil」，
// 漏了 `(nil,nil)` 的条目检查（ftp 那边是查的）—— 同一契约两种强度，已统一。
func TestSFTPFS_WriteReadDelete(t *testing.T) {
	t.Parallel()
	fstest.CoreSuite(t, func(t *testing.T) (syncpkg.FS, func()) {
		t.Helper()
		fs := newTestSFTPClient(t, nil)
		return fs, func() { _ = fs.Close() }
	})
}

// TestSFTPFS_MakeDirRename 验证建目录 + 重命名（共用 fstest 核心契约套件）。
func TestSFTPFS_MakeDirRename(t *testing.T) {
	t.Parallel()
	fstest.CoreSuite(t, func(t *testing.T) (syncpkg.FS, func()) {
		t.Helper()
		fs := newTestSFTPClient(t, nil)
		return fs, func() { _ = fs.Close() }
	})
}

// TestSFTPFS_Ping 验证健康探针（可达 healthy）。
func TestSFTPFS_Ping(t *testing.T) {
	t.Parallel()
	fs := newTestSFTPClient(t, nil)
	if err := fs.Ping(context.Background()); err != nil {
		t.Fatalf("Ping 应 healthy: %v", err)
	}
}
