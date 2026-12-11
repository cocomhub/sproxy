// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package xfer

import (
	"context"
	"errors"
	"testing"
)

// TestRegister_And_Get 锁定注册表：注册后可按名取到；未注册返回 nil。
//
// 用**独立名字**（`test-transport-*`）避免与内置/扩展传输冲突。
func TestRegister_And_Get(t *testing.T) { // sproxy:serial: 操作全局 TransportRegistry，与同包用例隔离
	// 串行：本用例操作**全局注册表**（TransportRegistry），与同包其它用例隔离。
	name := "test-transport-registry"
	tr := &Transport{
		Name:   name,
		Dial:   func(context.Context, string) (Conn, error) { return nil, errors.New("stub") },
		Listen: func(context.Context, string) (Listener, error) { return nil, errors.New("stub") },
	}
	Register(tr)
	t.Cleanup(func() { TransportRegistry.Delete(name) })

	if got := Get(name); got == nil || got.Name != name {
		t.Fatalf("Get(%q) = %+v, want 注册的实例", name, got)
	}
	if got := Get("test-transport-does-not-exist"); got != nil {
		t.Fatalf("未注册应返回 nil，得到 %+v", got)
	}
}

// TestIsDefault_ReflectsExternalRegistration 锁定「是否使用内置兜底」的判据：
// 注册一个外部 Transport 后 `IsDefault()` 必须变 false，删除后恢复 true。
func TestIsDefault_ReflectsExternalRegistration(t *testing.T) { // sproxy:serial: 操作全局 TransportRegistry
	// 串行：操作全局注册表。
	if !IsDefault() {
		t.Skip("已有外部传输注册（该包被其它 init 装配），本用例的默认态前提不成立")
	}
	name := "test-transport-default"
	Register(&Transport{
		Name:   name,
		Dial:   func(context.Context, string) (Conn, error) { return nil, errors.New("stub") },
		Listen: func(context.Context, string) (Listener, error) { return nil, errors.New("stub") },
	})
	t.Cleanup(func() { TransportRegistry.Delete(name) })

	if IsDefault() {
		t.Fatal("注册外部传输后 IsDefault() 应为 false")
	}
	TransportRegistry.Delete(name)
	if !IsDefault() {
		t.Fatal("删除后 IsDefault() 应恢复 true")
	}
}

// TestAssertReceiveInto 锁定可选能力查询：实现者返回自身，未实现返回 nil（调用方回退 Receive）。
func TestAssertReceiveInto(t *testing.T) {
	t.Parallel()
	if got := AssertReceiveInto(fakeConn{}); got != nil {
		t.Fatalf("未实现 ReceiveInto 应返回 nil，得到 %+v", got)
	}
	ri := fakeReceiveInto{}
	got := AssertReceiveInto(ri)
	if got == nil {
		t.Fatal("实现者应返回非 nil")
	}
	if got != ri {
		t.Fatalf("应返回同一实例，得到 %+v", got)
	}
}

// fakeConn 是只实现 Conn 的最小替身（无 ReceiveInto）。
type fakeConn struct{}

func (fakeConn) Send(context.Context, []byte) error      { return nil }
func (fakeConn) Receive(context.Context) ([]byte, error) { return nil, nil }
func (fakeConn) Close() error                            { return nil }

// fakeReceiveInto 额外实现 ReceiveInto（能力断言应命中）。
type fakeReceiveInto struct{ fakeConn }

func (fakeReceiveInto) ReceiveInto(context.Context, []byte) (int, error) { return 0, nil }
