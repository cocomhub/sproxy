// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/client"
	"github.com/cocomhub/sproxy/pkg/testutil"
	"github.com/cocomhub/sproxy/pkg/tunnel/hub"
)

func TestRelayCmd_Usage(t *testing.T) {
	t.Parallel()
	cmd := NewCmdRelay(clientfactory.NewMock(nil, nil), cli.IOStreams{Out: io.Discard}, nil)
	if cmd.Use != "relay" {
		t.Errorf("expected Use=relay, got %s", cmd.Use)
	}
	if cmd.Short != "中继节点管理" {
		t.Errorf("expected Short=中继节点管理, got %s", cmd.Short)
	}
}

func TestRelayCmd_HasSubcommands(t *testing.T) {
	t.Parallel()
	cmd := NewCmdRelay(clientfactory.NewMock(nil, nil), cli.IOStreams{Out: io.Discard}, nil)
	cmds := cmd.Commands()
	names := make(map[string]bool)
	for _, c := range cmds {
		names[c.Name()] = true
	}
	for _, name := range []string{"start", "status", "stop", "remove-node", "stats", "dial"} {
		if !names[name] {
			t.Errorf("expected subcommand %s, not found", name)
		}
	}
}

func TestRelayStartCmd_UseAndArgs(t *testing.T) {
	t.Parallel()
	cmd := NewCmdRelayStart(clientfactory.NewMock(nil, nil), cli.IOStreams{Out: io.Discard}, nil)
	if cmd.Use != "start" {
		t.Errorf("expected Use 'start', got %q", cmd.Use)
	}
	if cmd.Short != "启动中继节点，连接到 Hub" {
		t.Errorf("expected Short '启动中继节点，连接到 Hub', got %q", cmd.Short)
	}
	for _, name := range []string{"hub", "local", "node-id", "dial-allow", "service", "dial-allow-cidr"} {
		if cmd.Flags().Lookup(name) == nil {
			t.Errorf("missing flag: %s", name)
		}
	}
}

func TestRelayStopCmd_UseAndArgs(t *testing.T) {
	t.Parallel()
	cmd := NewCmdRelayStop(cli.IOStreams{Out: io.Discard})
	if cmd.Use != "stop" {
		t.Errorf("expected Use 'stop', got %q", cmd.Use)
	}
	if cmd.Short != "停止中继节点" {
		t.Errorf("expected Short '停止中继节点', got %q", cmd.Short)
	}
}

func TestRelayStatsCmd_Integration(t *testing.T) {
	t.Parallel()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/hub/stats" && r.Method == "GET" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"nodes_connected":3}`))
			return
		}
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer ts.Close()

	var buf strings.Builder
	cmd := NewCmdRelayStats(clientfactory.NewMock(client.NewFileClient(ts.URL), nil), cli.IOStreams{Out: &buf, ErrOut: io.Discard}, nil)
	cmd.Flags().Set("hub", ts.URL)
	cmd.SetArgs(nil)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("stats command failed: %v", err)
	}
	if !strings.Contains(buf.String(), "3") {
		t.Errorf("expected output to contain node count, got: %s", buf.String())
	}
}

func TestRelayStatusCmd_Integration(t *testing.T) {
	t.Parallel()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/hub/nodes" && r.Method == "GET" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[{"id":"node-1","addr":"192.168.1.1:54321","connected":"2026-07-24T10:30:00+08:00"}]`))
			return
		}
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer ts.Close()

	var buf strings.Builder
	cmd := NewCmdRelayStatus(clientfactory.NewMock(client.NewFileClient(ts.URL), nil), cli.IOStreams{Out: &buf, ErrOut: io.Discard}, nil)
	cmd.Flags().Set("hub", ts.URL)
	cmd.SetArgs([]string{})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("failed: %v", err)
	}
	if !strings.Contains(buf.String(), "node-1") {
		t.Errorf("expected output to contain node-1, got: %s", buf.String())
	}
}

func TestRelayStatusCmd_Empty(t *testing.T) {
	t.Parallel()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/hub/nodes" && r.Method == "GET" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[]`))
			return
		}
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer ts.Close()

	var buf strings.Builder
	cmd := NewCmdRelayStatus(clientfactory.NewMock(client.NewFileClient(ts.URL), nil), cli.IOStreams{Out: &buf, ErrOut: io.Discard}, nil)
	cmd.Flags().Set("hub", ts.URL)
	cmd.SetArgs([]string{})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("failed: %v", err)
	}
	if !strings.Contains(buf.String(), "暂无已连接节点") {
		t.Errorf("expected empty message, got: %s", buf.String())
	}
}

func TestRunRelayWithRetry_CtxCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := runRelayWithRetry(ctx, &relayStartParams{
		transport: "ws", nodeID: "test-node", hubURL: "ws://hub", local: "http://local",
	}, "", hub.DefaultVirtualSubnet, testutil.DiscardLogger())
	// With cancelled context, runRelayOnce will fail quickly (ws dial fails),
	// then runRelayWithRetry returns the error (ctx.Err() != nil)
	if err == nil {
		t.Fatal("expected error after context cancellation")
	}
}

// TestIsTerminalRelayError 验证鉴权错误识别只采信 hub 显式 REG_ERR 帧（"注册失败"）。
// EOF / 连接断开 / 超时等网络波动不得被当作配置/鉴权错误——它们应继续重连。
func TestIsTerminalRelayError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"hub 明确拒绝 invalid token（REG_ERR 帧）", fmt.Errorf("%w: invalid token", hub.ErrRegisterRejected), true},
		{"hub 明确拒绝 bad register frame", fmt.Errorf("%w: bad register frame", hub.ErrRegisterRejected), true},
		{"未知注册响应", fmt.Errorf("%w: 收到未知注册响应 %q", hub.ErrRegisterRejected, "???"), true},
		// I43 契约回归锁：外层 %w 包装后 errors.Is 仍必须命中终态判定，
		// 防止未来文案改写/包装导致无效 token 退化为无限重连。
		{"多层 %w 包装后 errors.Is 仍命中", fmt.Errorf("relay: %w", fmt.Errorf("%w: invalid token", hub.ErrRegisterRejected)), true},
		// 网络波动：不得判为终态
		{"等待 ACK 超时（EOF）", fmt.Errorf("等待注册 ACK 失败: %w", io.EOF), false},
		{"连接断开 EOF", io.EOF, false},
		{"连接到 Hub 失败", fmt.Errorf("连接到 Hub 失败: %w", io.ErrClosedPipe), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := isTerminalRelayError(tc.err); got != tc.want {
				t.Fatalf("isTerminalRelayError() = %v, want %v (err=%v)", got, tc.want, tc.err)
			}
		})
	}
}

// TestParseRegisterAck 验证注册 ACK 三段解析（I1）：
// REG_OK 纯串 / REG_OK:<secret> / REG_ERR:<msg> 三种形态正确分类。
// 回归锁：声明 per-node-secret 能力后 hub 回 "REG_OK:<base64url secret>"，
// 若用精确比较会误判为未知响应导致 relay start 终止（B1 复检 bug）。
func TestParseRegisterAck(t *testing.T) {
	secret, err := hub.ParseRegisterAck(hub.RegisterAckOK)
	if err != nil || secret != "" {
		t.Fatalf("expected REG_OK to no secret, got secret=%q err=%v", secret, err)
	}

	const wantSecret = "abc123"
	secret, err = hub.ParseRegisterAck(hub.RegisterAckOK + ":" + wantSecret)
	if err != nil {
		t.Fatalf("expected REG_OK:secret parse success, got %v", err)
	}
	if secret != wantSecret {
		t.Fatalf("expected secret %q, got %q", wantSecret, secret)
	}
	// REG_OK:secret 不是终态错误（不终止重连）
	if isTerminalRelayError(err) {
		t.Fatal("REG_OK:secret 不应被 isTerminalRelayError 判为终态")
	}

	_, err = hub.ParseRegisterAck(hub.RegisterAckErr + "invalid token")
	if err == nil || !strings.Contains(err.Error(), "invalid token") {
		t.Fatalf("expected REG_ERR error containing reason, got %v", err)
	}
	if !isTerminalRelayError(err) {
		t.Fatal("REG_ERR 应被 isTerminalRelayError 判为终态")
	}

	_, err = hub.ParseRegisterAck(hub.RegisterAckOK + ":")
	if err == nil {
		t.Fatal("expected error for empty secret after REG_OK:")
	}
	if !isTerminalRelayError(err) {
		t.Fatal("异常 REG_OK（secret 为空）应判为终态")
	}

	_, err = hub.ParseRegisterAck("???")
	if err == nil || !strings.Contains(err.Error(), "未知注册响应") {
		t.Fatalf("expected unknown-response error, got %v", err)
	}
}

func TestRunRelayStart_AutoNodeID(t *testing.T) {
	cmd := NewCmdRelayStart(clientfactory.NewMock(nil, nil), cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, nil)
	// Check default flag values
	// P2-配置3：--hub flag 默认改为空，由 runRelayStart 在「--hub → 配置 hub_url →
	// 本地默认 ws://127.0.0.1:18084/ws」链中解析。
	hub, _ := cmd.Flags().GetString("hub")
	if hub != "" {
		t.Errorf("expected empty hub flag default（配置回落），got %q", hub)
	}
	local, _ := cmd.Flags().GetString("local")
	if local != "http://127.0.0.1:8080" {
		t.Errorf("expected default local flag, got %q", local)
	}
	nodeID, _ := cmd.Flags().GetString("node-id")
	if nodeID != "" {
		t.Errorf("expected empty node-id, got %q", nodeID)
	}
}

func TestRunRelayStart_EmptyHubURL(t *testing.T) {
	// Use a short timeout context to prevent the retry loop from hanging
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()

	cmd := NewCmdRelayStart(clientfactory.NewMock(nil, nil), cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, nil)
	_ = cmd.Flags().Set("hub", "")
	cmd.SetContext(ctx)
	err := cmd.RunE(cmd, []string{})
	if err == nil {
		t.Error("expected error when hub URL is empty")
	}
}

func TestRelayStopCmd(t *testing.T) {
	t.Parallel()
	var buf strings.Builder
	cmd := NewCmdRelayStop(cli.IOStreams{Out: &buf, ErrOut: io.Discard})
	cmd.SetArgs([]string{})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("failed: %v", err)
	}
	if !strings.Contains(buf.String(), "SIGINT") {
		t.Errorf("expected output to contain SIGINT, got: %s", buf.String())
	}
}

// TestRelayRegisterCaps 验证 relay 注册帧能力列表组装（最终审查 Minor-5 回归）：
// - dialAllow=false：基线 caps（per-node-secret + virtual-ip），不含 outbound-dial
// - dialAllow=true：追加 outbound-dial（本节点作为 SmartDial 多跳中间节点的可发现性标记）
func TestRelayRegisterCaps(t *testing.T) {
	t.Parallel()
	base := relayRegisterCaps(false)
	if len(base) != 2 {
		t.Fatalf("baseline caps = %v, want [per-node-secret virtual-ip]", base)
	}
	if !slices.Contains(base, hub.CapabilityPerNodeSecret) {
		t.Fatalf("baseline 缺 per-node-secret: %v", base)
	}
	if !slices.Contains(base, hub.CapabilityVirtualIP) {
		t.Fatalf("baseline 缺 virtual-ip: %v", base)
	}
	if slices.Contains(base, hub.CapabilityOutboundDial) {
		t.Fatalf("baseline 不应含 outbound-dial: %v", base)
	}

	withExit := relayRegisterCaps(true)
	if !slices.Contains(withExit, hub.CapabilityOutboundDial) {
		t.Fatalf("dialAllow 应含 outbound-dial: %v", withExit)
	}
	if !slices.Contains(withExit, hub.CapabilityPerNodeSecret) || !slices.Contains(withExit, hub.CapabilityVirtualIP) {
		t.Fatalf("dialAllow 应保留基线 caps: %v", withExit)
	}
}

// TestRelayRegisterFrameJSON 验证注册帧 JSON 的 Capabilities 字段与 relayRegisterCaps
// 一致（防 NewRegisterFrame 序列化/字段名漂移导致 hub 侧看不到 outbound-dial）。
func TestRelayRegisterFrameJSON(t *testing.T) {
	t.Parallel()
	b := hub.NewRegisterFrame("node-a", "ak-1", "proof", 123, "nonce", hub.Meta{}, relayRegisterCaps(true)...)
	var frame struct {
		NodeID       string   `json:"node_id"`
		Capabilities []string `json:"capabilities,omitempty"`
	}
	if err := json.Unmarshal(b, &frame); err != nil {
		t.Fatalf("注册帧 JSON 反解失败: %v", err)
	}
	if frame.NodeID != "node-a" {
		t.Fatalf("node_id = %q, want node-a", frame.NodeID)
	}
	if !slices.Contains(frame.Capabilities, hub.CapabilityOutboundDial) {
		t.Fatalf("注册帧 JSON capabilities 缺 outbound-dial: %v", frame.Capabilities)
	}
	if !slices.Contains(frame.Capabilities, hub.CapabilityPerNodeSecret) {
		t.Fatalf("注册帧 JSON capabilities 缺 per-node-secret: %v", frame.Capabilities)
	}
}

// TestApplyWSPath 验证自定义 WS 路径拼接（roadmap §5.3 P1 被动伪装层）：
//   - 默认路径 /ws 原样（零回归）
//   - 自定义路径替换（--hub 无路径时）
//   - --hub 已带显式路径优先保留
//   - 非 ws:// URL 不修改
func TestApplyWSPath(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, hub, wsPath, want string
	}{
		{"默认路径不修改", "ws://127.0.0.1:18084/ws", "/ws", "ws://127.0.0.1:18084/ws"},
		{"自定义路径替换", "ws://127.0.0.1:18084", "/api/v1/stream", "ws://127.0.0.1:18084/api/v1/stream"},
		{"hub 显式路径优先", "ws://127.0.0.1:18084/custom", "/api/v1/stream", "ws://127.0.0.1:18084/custom"},
		{"非 ws URL 不修改", "127.0.0.1:18084", "/api/v1/stream", "127.0.0.1:18084"},
		{"wss 支持", "wss://hub.example.com", "/stream", "wss://hub.example.com/stream"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := applyWSPath(c.hub, c.wsPath)
			if got != c.want {
				t.Fatalf("applyWSPath(%q, %q) = %q, want %q", c.hub, c.wsPath, got, c.want)
			}
		})
	}
}

func TestRelayServeOpts_MaxStreams(t *testing.T) {
	t.Parallel()
	opts, err := relayServeOpts(hub.DefaultVirtualSubnet, netip.Addr{}, nil, nil, "", nil, 7)
	if err != nil {
		t.Fatalf("relayServeOpts: %v", err)
	}
	if len(opts) != 1 || opts[0].MaxConcurrentStreams != 7 {
		t.Fatalf("MaxConcurrentStreams want 7, got %+v", opts)
	}
	// 0 = 交回 Serve 的默认 256（不在这里硬编码第二份默认值）
	opts0, err := relayServeOpts(hub.DefaultVirtualSubnet, netip.Addr{}, nil, nil, "", nil, 0)
	if err != nil {
		t.Fatalf("relayServeOpts(0): %v", err)
	}
	if len(opts0) != 1 || opts0[0].MaxConcurrentStreams != 0 {
		t.Fatalf("MaxConcurrentStreams want 0 (Serve default), got %+v", opts0)
	}
}

func TestRelayStartCmd_MaxStreamsFlag(t *testing.T) {
	t.Parallel()
	cmd := NewCmdRelayStart(clientfactory.NewMock(nil, nil), cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, nil)
	f := cmd.Flags().Lookup("max-streams")
	if f == nil {
		t.Fatal("relay start 缺少 --max-streams")
	}
	if f.DefValue != "0" {
		t.Fatalf("--max-streams 默认值 = %q, want \"0\"（0 = Serve 默认 256）", f.DefValue)
	}
}
