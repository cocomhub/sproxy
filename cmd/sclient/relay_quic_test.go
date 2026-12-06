// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/testutil"
	"github.com/cocomhub/sproxy/pkg/tunnel/hub"
	"github.com/cocomhub/sproxy/pkg/tunnel/xfer"
	_ "github.com/cocomhub/sproxy/pkg/tunnel/xfer/builtin"  // 注册内置 tcp 传输
	_ "github.com/cocomhub/sproxy/pkg/tunnel/xfer/ext/quic" // 注册 QUIC 传输层
)

// TestRelayStart_QUICTransport_NoWS_RelayDial 是 QUIC 装配的 CLI 级端到端验证：
// 经真实 runRelayOnce（--transport quic）注册叶子到**仅 QUIC** 的 hub，再经
// relay dial 语义（/api/relay/stream）拨号 echo 服务成功。
//
// 拓扑：echo server ⇄ leaf(relay.Serve, 出口模式, 服务宣告 echo) ⇄ hub(仅 QUIC)
// ⇄ RelayStreamHandler ⇄ caller(原始 TCP CONNECT 风格)。
//
// 与 TestRelayStart_TCPTransport_NoWS_RelayDial 完全同构，仅传输层从 tcp 换成
// quic（UDP）：hub 用 xfer.Get("quic").Listen + hubSrv.AcceptTCP（AcceptTCP 是
// 通用 xfer.Listener 抽象，传输无关），leaf 用 runRelayOnce(transport="quic")。
// QUIC 自带 TLS，需注入互相校验的证书 env（SPROXY_QUIC_CERT_FILE/KEY/CA_CERT）。
func TestRelayStart_QUICTransport_NoWS_RelayDial(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("QUIC network tests not supported on Windows (UDP connectivity issues)")
	}
	setupQUICTestCertEnv(t)

	// 90s = 正常预算的 3 倍（AGENTS.md 测试注意事项：`-race` 下含 goroutine 的用例耗时显著增加）。
	// 实测（2026-12-06 CI）：30s 预算在低核 runner 上会被「leaf 注册 + 首次 QUIC 握手」吃满，
	// 表现为 30.04s 超时失败——不是产品缺陷，是预算不足。重试逻辑保留不变。
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()

	const (
		ak = "ak-relay-quic-00000000000000000000"
		sk = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	)
	echoAddr := startTestEchoServer(t)
	rt, hubAddr := startTestQUICHub(ctx, t, ak, sk)
	leafErr := startTestRelayLeaf(ctx, "quic", "leaf-cli-quic", hubAddr, echoAddr, ak, sk)

	testutil.WaitFor(t, 30*time.Second, func() bool { return rt.Has("leaf-cli-quic") },
		"leaf-cli-quic not registered in time")

	// **QUIC 在 CI（低核 + UDP）下握手偶发慢**：`assertRelayStreamEcho` 现在自带 30s IO deadline
	// （此前无 deadline ⇒ 卡死到 go test 的 5 分钟硬超时，实测 4m59s）。这里再给 2 次重试：
	// 首轮因握手未就绪而失败时，隔 1s 再试 —— 让"偶发慢"收敛为通过，而不是让整个 job 失败。
	var echoErr error
	for attempt := 1; attempt <= 3; attempt++ {
		echoErr = tryRelayStreamEcho(rt, "leaf-cli-quic", echoAddr, []byte("cli-quic-relay-dial-ok"))
		if echoErr == nil {
			break // 成功：继续走收尾（cancel + 等 leaf 退出）
		}
		if attempt < 3 {
			select {
			case <-ctx.Done():
				t.Fatalf("relay 回显失败（ctx 已取消）: %v", echoErr)
			case <-time.After(time.Second):
			}
		}
	}
	if echoErr != nil {
		t.Fatalf("relay 回显失败（已重试 3 次）: %v", echoErr)
	}

	cancel()
	select {
	case <-leafErr:
	case <-time.After(2 * time.Second):
		t.Fatal("runRelayOnce 未退出")
	}
}

// startTestQUICHub 起一个仅 QUIC 传输的 hub（SproxySig 准入），返回路由表与地址。
func startTestQUICHub(ctx context.Context, t *testing.T, ak, sk string) (*hub.MeshRouteTable, string) {
	t.Helper()
	rt := hub.NewMeshRouteTable()
	hs := hub.NewHubServer(rt, hub.NewAuthenticator(accesskey.NewRingFromKeyPairs([]accesskey.KeyPair{{Key: ak, Secret: sk}})), testutil.DiscardLogger())
	qTP := xfer.Get("quic")
	if qTP == nil {
		t.Fatal("quic 传输层未注册（ext/quic import 应触发 init 注册）")
	}
	qln, err := qTP.Listen(ctx, "127.0.0.1:0")
	if err != nil {
		t.Fatalf("hub QUIC listen 失败: %v", err)
	}
	t.Cleanup(func() { _ = qln.Close() })
	go func() { _ = hs.AcceptTCP(ctx, qln) }()
	return rt, qln.(interface{ Addr() string }).Addr()
}

// setupQUICTestCertEnv 生成一套可互相校验的 QUIC TLS 证书环境并注入 env：
// Listen 加载 leaf（SPROXY_QUIC_CERT_FILE/KEY_FILE），Dial 用 CA 池校验
// （SPROXY_QUIC_CA_CERT）。与 ext/quic 测试的 setupQUICTLS 同构（纯 stdlib）。
// 注意：t.Setenv 不能在 t.Parallel 后调用，本测试未并行化（quic 网络测试）。
func setupQUICTestCertEnv(t *testing.T) {
	t.Helper()
	certPath, keyPath, caPath := writeQUICTestCertFiles(t, t.TempDir())
	t.Setenv("SPROXY_QUIC_CERT_FILE", certPath)
	t.Setenv("SPROXY_QUIC_KEY_FILE", keyPath)
	t.Setenv("SPROXY_QUIC_CA_CERT", caPath)
}

// writeQUICTestCertFiles 生成 CA + leaf 证书对（与 ext/quic tls_test_helper 同构，
// 全部运行时 ecdsa 生成，无静态私钥）。返回 leaf 证书、leaf 私钥、CA 证书文件路径；
// leaf 带 127.0.0.1 / ::1 / localhost SAN 与 ServerAuth 用途。
func writeQUICTestCertFiles(t *testing.T, dir string) (certPath, keyPath, caPath string) {
	t.Helper()

	now := time.Now()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate CA key: %v", err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "sproxy-quic-test-ca"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(24 * time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create CA cert: %v", err)
	}

	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate leaf key: %v", err)
	}
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caTmpl, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create leaf cert: %v", err)
	}

	leafPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER})
	leafKeyDER, _ := x509.MarshalPKCS8PrivateKey(leafKey)
	leafKeyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: leafKeyDER})
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})

	certFile := filepath.Join(dir, "leaf.pem")
	keyFile := filepath.Join(dir, "leaf-key.pem")
	caFile := filepath.Join(dir, "ca.pem")
	for path, data := range map[string][]byte{certFile: leafPEM, keyFile: leafKeyPEM, caFile: caPEM} {
		if werr := os.WriteFile(path, data, 0o600); werr != nil {
			t.Fatalf("write %s: %v", path, werr)
		}
	}
	return certFile, keyFile, caFile
}
