// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package vpn

// facade_test.go 覆盖三处「装配兜底/诊断」门面（此前 0% 覆盖）：
//
//  1. `NewMemoryTUN` / `emptyConn`：`NewRouter(nil)` 与 `mesh up --tun` 在平台实现
//     fail-closed 时用它兜底。它必须**读 EOF、写丢弃、关闭无错** —— 否则 CLI 形态会
//     卡在「设备不返回 EOF」的主循环里（表现为命令 hang，而不是报错）。
//  2. `Router.Dropped`：诊断口径。丢包计数是「数据面单向失败」的唯一可观测输出，
//     门面读错（比如读错计数器）会让运维误判链路健康。
//  3. `SetProbeTUNForTest` / `RestoreProbeTUN`：`cmd/sclient` 装配测试经它注入平台探测桩，
//     避免依赖本机真实 tun 能力。恢复必须回到**平台实现**（桩泄漏会污染后续用例）。

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/netip"
	"testing"

	"github.com/cocomhub/sproxy/pkg/tunnel/mesh"
)

// TestNewMemoryTUN_DiscardsAndEOF：读立即 EOF、写丢弃并返回全长、关闭无错。
func TestNewMemoryTUN_DiscardsAndEOF(t *testing.T) {
	t.Parallel()
	dev := NewMemoryTUN()
	defer func() {
		if err := dev.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
	}()

	buf := make([]byte, 8)
	n, err := dev.Read(buf)
	if n != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("Read 必须立即 EOF（否则 Serve 主循环 hang）: n=%d err=%v", n, err)
	}
	n, err = dev.Write([]byte("packet"))
	if err != nil || n != len("packet") {
		t.Fatalf("Write 必须丢弃并返回全长: n=%d err=%v", n, err)
	}
}

// TestRouter_NilDeviceUsesEmptyConnAndDroppedStartsZero：
// `NewRouter(nil)` 走 emptyConn 兜底，Serve 立即 EOF 结束；Dropped 初值 0。
func TestRouter_NilDeviceUsesEmptyConnAndDroppedStartsZero(t *testing.T) {
	t.Parallel()
	// dial 未装配时 Serve 会先返回装配错误（fail-closed）——这里显式给一个「永不被调用」的
	// dial，才能走到「空设备读 EOF ⇒ 正常结束」这条兜底路径。
	noDial := func(context.Context, string) (io.ReadWriteCloser, error) {
		t.Error("空设备不应触发拨号")
		return nil, errors.New("unreachable")
	}
	r := NewRouter(nil, noDial, mesh.NewVipTable(netip.MustParsePrefix("100.64.0.0/10")),
		netip.MustParsePrefix("100.64.0.0/10"))
	if got := r.Dropped(); got != 0 {
		t.Fatalf("初始丢包计数应为 0，got %d", got)
	}
	if err := r.Serve(t.Context()); err != nil {
		t.Fatalf("nil 设备应在读 EOF 后正常结束，got %v", err)
	}
	if got := r.Dropped(); got != 0 {
		t.Fatalf("空设备不应产生丢包计数，got %d", got)
	}
}

// TestSetProbeTUNForTest_RestorePlatformImpl：桩生效、Restore 后回到平台实现。
func TestSetProbeTUNForTest_RestorePlatformImpl(t *testing.T) {
	// sproxy:serial: 注入点是包级探针（PlatformProbe 的唯一实现），运行期不可并行替换
	t.Parallel()
	sentinel := errors.New("stub probe")
	ok, err := PlatformProbe()
	_ = ok
	_ = err // 记录基线（不断言值：平台相关）

	SetProbeTUNForTest(func() (bool, error) { return true, sentinel })
	t.Cleanup(RestoreProbeTUN)

	ok, err = PlatformProbe()
	if !ok || !errors.Is(err, sentinel) {
		t.Fatalf("桩必须生效: ok=%v err=%v", ok, err)
	}
	RestoreProbeTUN()
	ok, err = PlatformProbe()
	if errors.Is(err, sentinel) {
		t.Fatal("RestoreProbeTUN 必须恢复平台实现（桩泄漏会污染后续用例）")
	}
	// 平台实现要么可用（ok=true, err=nil），要么明确报错 —— 不得两者皆空。
	if !ok && err == nil {
		t.Fatal("平台实现的三态里不允许出现 (false, nil)")
	}
}

// TestEmptyConn_FullCoverage：emptyConn 的三个方法直接驱动一遍（NewMemoryTUN 之外的
// 构造路径，`NewRouter(nil)` 内部也用它）。
func TestEmptyConn_FullCoverage(t *testing.T) {
	t.Parallel()
	var c io.ReadWriteCloser = emptyConn{}
	if n, err := c.Read(bytes.Repeat([]byte{0}, 4)); n != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("emptyConn.Read: n=%d err=%v", n, err)
	}
	if n, err := c.Write([]byte("abc")); n != 3 || err != nil {
		t.Fatalf("emptyConn.Write: n=%d err=%v", n, err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("emptyConn.Close: %v", err)
	}
}
