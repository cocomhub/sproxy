// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package relaystream

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/federation"
)

// --- 防环头解析（跨 hub 转发的安全边界）---

// TestRelayHopFrom_Parsing 锁定跳数头解析的 fail-safe 语义。
//
// **安全语义**：缺省/非法值一律按 0 处理。为什么不是拒绝或最大 ——
// 各 hub 在转发前基于**收到的值递增并检查上限**，链条长度仍受 maxHops 约束；
// 把非法值当成大数反而会「帮助」攻击者提前触顶（内容无害但语义混乱）。
func TestRelayHopFrom_Parsing(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		header string
		set    bool
		want   int
	}{
		{"缺失", "", false, 0},
		{"空串", "", true, 0},
		{"合法 0", "0", true, 0},
		{"合法 3", "3", true, 3},
		{"带空白", "  2  ", true, 2},
		{"负数 ⇒ 0", "-1", true, 0},
		{"非数字 ⇒ 0", "abc", true, 0},
		{"超大值（溢出）⇒ 0", "999999999999999999999", true, 0},
		{"小数 ⇒ 0", "1.5", true, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/hub/relay", nil)
			if c.set {
				req.Header.Set(federation.RelayForwardHopHeader, c.header)
			}
			if got := relayHopFrom(req); got != c.want {
				t.Fatalf("relayHopFrom = %d, want %d", got, c.want)
			}
		})
	}
}

// TestRelayPathFrom_Parsing 锁定路径头解析：去空白、丢空段、保序。
func TestRelayPathFrom_Parsing(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		header string
		want   []string
	}{
		{"缺失", "", nil},
		{"单个", "hub-a", []string{"hub-a"}},
		{"多个", "hub-a,hub-b", []string{"hub-a", "hub-b"}},
		{"带空白", " hub-a , hub-b ", []string{"hub-a", "hub-b"}},
		{"空段被丢弃", "hub-a,,hub-b", []string{"hub-a", "hub-b"}},
		{"全空段 ⇒ 空", ",,", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/hub/relay", nil)
			if c.header != "" {
				req.Header.Set(federation.RelayForwardPathHeader, c.header)
			}
			got, ok := relayPathFrom(req)
			if !ok {
				t.Fatal("未超限的路径头必须 ok=true")
			}
			if len(got) != len(c.want) {
				t.Fatalf("relayPathFrom = %v, want %v", got, c.want)
			}
			for i := range got {
				if got[i] != c.want[i] {
					t.Fatalf("relayPathFrom = %v, want %v", got, c.want)
				}
			}
		})
	}
}

// TestRelayPathFrom_OversizeRejected 锁定路径头超限 ⇒ ok=false（拒绝）。
//
// **安全语义（防头部放大）**：恶意客户端可发 MB 级路径头，本 hub 若原样写回对端，
// 会触发对端 `max_header_bytes` 兜底（表现为对端 431/断连）。必须在入口拒绝。
func TestRelayPathFrom_OversizeRejected(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodPost, "/api/hub/relay", nil)
	// 刚好超限 1 字节。
	big := strings.Repeat("a", MaxRelayPathBytes+1)
	req.Header.Set(federation.RelayForwardPathHeader, big)
	if _, ok := relayPathFrom(req); ok {
		t.Fatalf("超过 MaxRelayPathBytes(%d) 必须拒绝", MaxRelayPathBytes)
	}
	// 边界：恰好等于上限 ⇒ 接受（判据是「超过」而非「达到」）。
	req2 := httptest.NewRequest(http.MethodPost, "/api/hub/relay", nil)
	req2.Header.Set(federation.RelayForwardPathHeader, strings.Repeat("a", MaxRelayPathBytes))
	if _, ok := relayPathFrom(req2); !ok {
		t.Fatal("恰好等于上限必须接受（判据是超过）")
	}
}

// TestNetConnStream_CloseOnlyFallsBackToClose 锁定半关闭退化路径。
//
// 判据：适配器必须同时支持「支持半关闭的底层」与「不支持的底层」——
// 后者退化为 Close（语义稍强但正确：不会留下永远不关的写半边）。
type closeOnlyConn struct{ closed bool }

func (c *closeOnlyConn) Read([]byte) (int, error)         { return 0, nil }
func (c *closeOnlyConn) Write([]byte) (int, error)        { return 0, nil }
func (c *closeOnlyConn) Close() error                     { c.closed = true; return nil }
func (c *closeOnlyConn) LocalAddr() net.Addr              { return dummyAddr{} }
func (c *closeOnlyConn) RemoteAddr() net.Addr             { return dummyAddr{} }
func (c *closeOnlyConn) SetDeadline(time.Time) error      { return nil }
func (c *closeOnlyConn) SetReadDeadline(time.Time) error  { return nil }
func (c *closeOnlyConn) SetWriteDeadline(time.Time) error { return nil }

func TestNetConnStream_CloseOnlyFallsBackToClose(t *testing.T) {
	t.Parallel()
	c := &closeOnlyConn{}
	s := netConnStream{c}
	if err := s.CloseWrite(); err != nil {
		t.Fatalf("CloseWrite: %v", err)
	}
	if !c.closed {
		t.Fatal("底层不支持半关闭时必须退化为 Close（否则写半边永不关闭）")
	}
}
