// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package remotefs

// listener_start_test.go 钉住两个远程面共用的启动序列里的 **fail-closed 检查**
// （2026-12-05 收敛）。这四条检查都是安全前提 —— 收敛成一份之后必须逐条仍生效：
//
//	① 实际监听地址非 loopback ⇒ 拒绝（且不留下占用端口）；
//	② 对端指纹白名单为空 ⇒ 拒绝（无 pin 等同于接受任意对端）。

import (
	"net"
	"testing"

	"github.com/cocomhub/sproxy/pkg/netutil"
	"github.com/cocomhub/sproxy/pkg/server/config"
)

// TestStartListener_NonLoopbackRejected 锁①：绑定到非回环地址必须拒绝启动。
func TestStartListener_NonLoopbackRejected(t *testing.T) {
	t.Parallel()
	fx := newFixture(t, remoteReadTestConfigACL(t, &config.VolumeACLConfig{Mode: config.VolumeACLAllow}))
	ln, _, _, _, err := startListener(fx.deps, listenerPlan{
		site:      "remote_read",
		addr:      "0.0.0.0:0", // 非 loopback
		pins:      []string{"fingerprint-a"},
		pinsField: "pinned_readers",
		pinsEmpty: "无指纹",
	})
	if err == nil {
		t.Fatal("非 loopback 监听必须拒绝启动")
	}
	if ln != nil {
		t.Fatal("拒绝启动时不得返回 listener")
	}
}

// TestStartListener_EmptyPinsRejected 锁②：无 pin 必须 fail-closed（无 pin = 接受任意对端）。
func TestStartListener_EmptyPinsRejected(t *testing.T) {
	t.Parallel()
	fx := newFixture(t, remoteReadTestConfigACL(t, &config.VolumeACLConfig{Mode: config.VolumeACLAllow}))
	ln, _, _, _, err := startListener(fx.deps, listenerPlan{
		site:      "remote_write",
		addr:      "127.0.0.1:0",
		pins:      nil,
		pinsField: "pinned_writers",
		pinsEmpty: "没有任何授权条目",
	})
	if err == nil {
		t.Fatal("无指纹白名单必须拒绝启动")
	}
	if ln != nil {
		t.Fatal("拒绝启动时不得返回 listener（端口必须已释放）")
	}
}

// TestStartListener_Success 锁通过路径：loopback + 非空 pin ⇒ 返回可用 listener 派生的
// 静态密钥（两面对端用同一派生函数，收敛后仍必须一致）。
func TestStartListener_Success(t *testing.T) {
	t.Parallel()
	fx := newFixture(t, remoteReadTestConfigACL(t, &config.VolumeACLConfig{Mode: config.VolumeACLAllow}))
	ln, log, id, staticKey, err := startListener(fx.deps, listenerPlan{
		site:      "remote_read",
		addr:      "127.0.0.1:0",
		pins:      []string{"fingerprint-a"},
		pinsField: "pinned_readers",
		pinsEmpty: "无指纹",
	})
	if err != nil {
		t.Fatalf("startListener: %v", err)
	}
	defer func() { _ = ln.Close() }()
	if log == nil || id == nil {
		t.Fatal("成功路径必须返回 logger 与身份")
	}
	if len(staticKey) == 0 {
		t.Fatal("静态密钥必须由身份指纹派生（非空）")
	}
	host, _, serr := net.SplitHostPort(ln.Addr().String())
	if serr != nil || !netutil.IsLoopbackHost(host) {
		t.Fatalf("实际监听地址必须是 loopback: %s", ln.Addr().String())
	}
}
