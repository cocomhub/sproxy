// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package socks5

// socks5_edges_test.go 补齐协议解析/应答的**错误与边界分支**（77.5% 中余下的都在这里）：
//   - negotiate：缺字节 / 版本不符 / nmethods=0（回 0xFF）/ 无可接受方法；
//   - authenticate：认证版本不符 / 用户名与密码长度与内容截断 / 凭据被拒（回 [1,1]）；
//   - readRequest：版本不符 / RSV 非零 / 不支持地址类型 / 各类地址与端口截断 / IPv6 地址；
//   - writeReply：IPv6 绑定地址与 nil（回落全零 IPv4）；
//   - replyForDialError 四态、localIP/localPort 对非 TCPAddr 的回落。
//
// 用 net.Pipe 直接驱动协议函数：这对「线上字节」的判定最精确，也不需要起监听端口。

import (
	"bytes"
	"errors"
	"io"
	"net"
	"testing"
)

// pipePair 返回 (server, client) 两端（net.Pipe，无缓冲：读写必须成对）。
func pipePair(t *testing.T) (net.Conn, net.Conn) {
	t.Helper()
	sc, cc := net.Pipe()
	t.Cleanup(func() {
		_ = sc.Close()
		_ = cc.Close()
	})
	return sc, cc
}

// TestNegotiate_Edges 锁定方法协商的每条失败与边界分支。
func TestNegotiate_Edges(t *testing.T) {
	t.Parallel()

	t.Run("header 截断", func(t *testing.T) {
		t.Parallel()
		sc, cc := pipePair(t)
		go func() { _, _ = cc.Write([]byte{Version5}); _ = cc.Close() }()
		s := New(Config{Logger: testLogger()})
		if _, err := s.negotiate(sc); err == nil {
			t.Fatal("缺 method 计数应报错")
		}
	})

	t.Run("版本不符", func(t *testing.T) {
		t.Parallel()
		sc, cc := pipePair(t)
		go func() { _, _ = cc.Write([]byte{4, 1, MethodNoAuth}); _ = cc.Close() }()
		s := New(Config{Logger: testLogger()})
		if _, err := s.negotiate(sc); err == nil {
			t.Fatal("非 SOCKS5 版本应报错")
		}
	})

	t.Run("nmethods=0 回 0xFF", func(t *testing.T) {
		t.Parallel()
		sc, cc := pipePair(t)
		go func() {
			_, _ = cc.Write([]byte{Version5, 0})
			buf := make([]byte, 2)
			_, _ = io.ReadFull(cc, buf)
			_ = cc.Close()
		}()
		s := New(Config{Logger: testLogger()})
		m, err := s.negotiate(sc)
		if err != nil || m != MethodNoAcceptable {
			t.Fatalf("nmethods=0 应 MethodNoAcceptable，got %d / %v", m, err)
		}
	})

	t.Run("无可接受方法", func(t *testing.T) {
		t.Parallel()
		sc, cc := pipePair(t)
		go func() {
			_, _ = cc.Write([]byte{Version5, 1, MethodUserPass}) // 服务端未配 Auth ⇒ 只接受 NoAuth
			buf := make([]byte, 2)
			_, _ = io.ReadFull(cc, buf)
			_ = cc.Close()
		}()
		s := New(Config{Logger: testLogger()})
		m, err := s.negotiate(sc)
		if err != nil || m != MethodNoAcceptable {
			t.Fatalf("方法不匹配应 MethodNoAcceptable，got %d / %v", m, err)
		}
	})

	t.Run("methods 列表截断", func(t *testing.T) {
		t.Parallel()
		sc, cc := pipePair(t)
		go func() { _, _ = cc.Write([]byte{Version5, 3, MethodNoAuth}); _ = cc.Close() }()
		s := New(Config{Logger: testLogger()})
		if _, err := s.negotiate(sc); err == nil {
			t.Fatal("methods 列表截断应报错")
		}
	})
}

// TestAuthenticate_Edges 锁定 RFC 1929 子协商的每条错误分支。
func TestAuthenticate_Edges(t *testing.T) {
	t.Parallel()
	// Auth 恒成功 / 恒失败的两种服务端。
	sOK := New(Config{Logger: testLogger(), Auth: func(string, string) bool { return true }})
	sDeny := New(Config{Logger: testLogger(), Auth: func(string, string) bool { return false }})

	t.Run("认证版本不符", func(t *testing.T) {
		t.Parallel()
		sc, cc := pipePair(t)
		go func() { _, _ = cc.Write([]byte{2, 0}); _ = cc.Close() }()
		if err := sOK.authenticate(sc); err == nil {
			t.Fatal("认证版本非 1 应报错")
		}
	})
	t.Run("用户名截断", func(t *testing.T) {
		t.Parallel()
		sc, cc := pipePair(t)
		go func() { _, _ = cc.Write([]byte{1, 5, 'a', 'b'}); _ = cc.Close() }()
		if err := sOK.authenticate(sc); err == nil {
			t.Fatal("用户名截断应报错")
		}
	})
	t.Run("密码长度截断", func(t *testing.T) {
		t.Parallel()
		sc, cc := pipePair(t)
		go func() { _, _ = cc.Write([]byte{1, 1, 'u'}); _ = cc.Close() }()
		if err := sOK.authenticate(sc); err == nil {
			t.Fatal("缺密码长度字节应报错")
		}
	})
	t.Run("密码内容截断", func(t *testing.T) {
		t.Parallel()
		sc, cc := pipePair(t)
		go func() { _, _ = cc.Write([]byte{1, 1, 'u', 4, 'p'}); _ = cc.Close() }()
		if err := sOK.authenticate(sc); err == nil {
			t.Fatal("密码内容截断应报错")
		}
	})
	t.Run("凭据被拒回 [1,1]", func(t *testing.T) {
		t.Parallel()
		sc, cc := pipePair(t)
		reply := make(chan []byte, 1)
		go func() {
			_, _ = cc.Write([]byte{1, 1, 'u', 1, 'p'})
			buf := make([]byte, 2)
			_, _ = io.ReadFull(cc, buf)
			reply <- buf
			_ = cc.Close()
		}()
		if err := sDeny.authenticate(sc); err == nil {
			t.Fatal("凭据被拒应返回错误")
		}
		if got := <-reply; got[0] != 1 || got[1] != 1 {
			t.Errorf("拒绝应答应为 [1,1]，got %v", got)
		}
	})
}

// TestReadRequest_Edges 锁定请求解析的每条失败分支与 IPv6 地址解析。
func TestReadRequest_Edges(t *testing.T) {
	t.Parallel()
	type tc struct {
		name  string
		input []byte
		want  string // 非空 = 期望成功解析出的 host:port
	}
	cases := []tc{
		{"版本不符", []byte{4, CmdConnect, 0, AtypIPv4}, ""},
		{"RSV 非零", []byte{Version5, CmdConnect, 1, AtypIPv4}, ""},
		{"不支持的地址类型", []byte{Version5, CmdConnect, 0, 0x09}, ""},
		{"IPv4 地址截断", []byte{Version5, CmdConnect, 0, AtypIPv4, 127, 0}, ""},
		{"IPv6 地址截断", append([]byte{Version5, CmdConnect, 0, AtypIPv6}, 1, 2, 3), ""},
		{"域名长度截断", []byte{Version5, CmdConnect, 0, AtypDomain}, ""},
		{"域名内容截断", []byte{Version5, CmdConnect, 0, AtypDomain, 5, 'a', 'b'}, ""},
		{"端口截断", []byte{Version5, CmdConnect, 0, AtypIPv4, 127, 0, 0, 1, 0x1f}, ""},
		{"IPv6 成功解析", append([]byte{Version5, CmdConnect, 0, AtypIPv6}, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 0x00, 0x50), "[::1]:80"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			sc, cc := pipePair(t)
			go func() { _, _ = cc.Write(c.input); _ = cc.Close() }()
			cmd, addr, err := readRequest(sc)
			if c.want == "" {
				if err == nil {
					t.Fatalf("应报错，却解析出 cmd=%d addr=%q", cmd, addr)
				}
				return
			}
			if err != nil || addr != c.want {
				t.Fatalf("解析结果 = %q / %v，want %q", addr, err, c.want)
			}
			if cmd != CmdConnect {
				t.Errorf("cmd = %d，want %d", cmd, CmdConnect)
			}
		})
	}
}

// TestWriteReply_IPv6AndNil 锁定应答编码：nil 绑定地址回落全零 IPv4；IPv6 绑定地址用 ATYP IPv6。
func TestWriteReply_IPv6AndNil(t *testing.T) {
	t.Parallel()
	// nil ⇒ ATYP IPv4 + 0.0.0.0 + 端口 0。
	sc, cc := pipePair(t)
	got := make(chan []byte, 1)
	go func() {
		buf := make([]byte, 10)
		_, _ = io.ReadFull(cc, buf)
		got <- buf
	}()
	if err := writeReply(sc, ReplySuccess, nil, 0); err != nil {
		t.Fatalf("writeReply(nil): %v", err)
	}
	b := <-got
	if b[0] != Version5 || b[1] != ReplySuccess || b[3] != AtypIPv4 {
		t.Errorf("IPv4 应答头部不符: %v", b)
	}
	if !bytes.Equal(b[4:8], []byte{0, 0, 0, 0}) || b[8] != 0 || b[9] != 0 {
		t.Errorf("绑定地址/端口应为全零: %v", b)
	}

	// IPv6 绑定地址 ⇒ ATYP IPv6 + 16 字节地址 + 端口。
	sc2, cc2 := pipePair(t)
	got2 := make(chan []byte, 1)
	go func() {
		buf := make([]byte, 22)
		_, _ = io.ReadFull(cc2, buf)
		got2 <- buf
	}()
	v6 := net.ParseIP("2001:db8::1")
	if err := writeReply(sc2, ReplySuccess, v6, 8080); err != nil {
		t.Fatalf("writeReply(IPv6): %v", err)
	}
	b2 := <-got2
	if b2[3] != AtypIPv6 {
		t.Errorf("IPv6 绑定地址应回 ATYP IPv6，got %d", b2[3])
	}
	if !net.IP(b2[4:20]).Equal(v6) {
		t.Errorf("IPv6 地址编码不符: %v", net.IP(b2[4:20]))
	}
	if port := int(b2[20])<<8 | int(b2[21]); port != 8080 {
		t.Errorf("端口编码 = %d，want 8080", port)
	}
}

// TestReplyForDialError_AllStates 锁定拨号错误到应答码的四态映射。
func TestReplyForDialError_AllStates(t *testing.T) {
	t.Parallel()
	if got := replyForDialError(nil); got != ReplyGeneralFailure {
		t.Errorf("nil 错误应 GeneralFailure，got %d", got)
	}
	if got := replyForDialError(&net.OpError{Op: "dial"}); got != ReplyConnectionRefused {
		t.Errorf("dial 操作错误应 ConnectionRefused，got %d", got)
	}
	if got := replyForDialError(&net.OpError{Op: "read"}); got != ReplyHostUnreachable {
		t.Errorf("非 dial 的 OpError 应 HostUnreachable，got %d", got)
	}
	if got := replyForDialError(errors.New("plain")); got != ReplyHostUnreachable {
		t.Errorf("普通错误应 HostUnreachable，got %d", got)
	}
}

// fakeAddr 是非 TCPAddr 的 net.Addr（验证 localIP/localPort 的回落分支）。
type fakeAddr struct{}

func (fakeAddr) Network() string { return "fake" }
func (fakeAddr) String() string  { return "fake" }

// TestLocalIPPort_NonTCPAddrFallback 锁定非 *net.TCPAddr 时的零值回落（不 panic）。
func TestLocalIPPort_NonTCPAddrFallback(t *testing.T) {
	t.Parallel()
	if ip := localIP(fakeAddr{}); !ip.Equal(net.IPv4zero) {
		t.Errorf("非 TCPAddr 应回落 0.0.0.0，got %v", ip)
	}
	if p := localPort(fakeAddr{}); p != 0 {
		t.Errorf("非 TCPAddr 应回落端口 0，got %d", p)
	}
	// TCPAddr 正常取值。
	ta := &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 9000}
	if ip := localIP(ta); !ip.Equal(net.ParseIP("127.0.0.1")) {
		t.Errorf("TCPAddr IP 不符: %v", ip)
	}
	if p := localPort(ta); p != 9000 {
		t.Errorf("TCPAddr 端口不符: %d", p)
	}
}
