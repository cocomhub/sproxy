// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package mesh

import (
	"io"
	"net"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/iostream"
)

var e2eTestKey = []byte("0123456789abcdef0123456789abcdef")

// cwFakeConn 是支持 CloseWrite 的外层 net.Conn 替身。
type cwFakeConn struct {
	closeCalls, closeWriteCalls int
}

func (c *cwFakeConn) Read([]byte) (int, error)         { return 0, io.EOF }
func (c *cwFakeConn) Write(p []byte) (int, error)      { return len(p), nil }
func (c *cwFakeConn) Close() error                     { c.closeCalls++; return nil }
func (c *cwFakeConn) LocalAddr() net.Addr              { return dummyAddr{} }
func (c *cwFakeConn) RemoteAddr() net.Addr             { return dummyAddr{} }
func (c *cwFakeConn) SetDeadline(time.Time) error      { return nil }
func (c *cwFakeConn) SetReadDeadline(time.Time) error  { return nil }
func (c *cwFakeConn) SetWriteDeadline(time.Time) error { return nil }
func (c *cwFakeConn) CloseWrite() error                { c.closeWriteCalls++; return nil }

// noCWConn 是不具备半关闭能力的外层 net.Conn 替身。
type noCWConn struct{ closeCalls int }

func (c *noCWConn) Read([]byte) (int, error)         { return 0, io.EOF }
func (c *noCWConn) Write(p []byte) (int, error)      { return len(p), nil }
func (c *noCWConn) Close() error                     { c.closeCalls++; return nil }
func (c *noCWConn) LocalAddr() net.Addr              { return dummyAddr{} }
func (c *noCWConn) RemoteAddr() net.Addr             { return dummyAddr{} }
func (c *noCWConn) SetDeadline(time.Time) error      { return nil }
func (c *noCWConn) SetReadDeadline(time.Time) error  { return nil }
func (c *noCWConn) SetWriteDeadline(time.Time) error { return nil }

// TestE2EStreamConn_CloseWriteForwardsHalfClose 锁定半关闭转发：relay/iostream.Pump
// 在一方向结束后调用 CloseWrite；e2eStreamConn 必须把写半关闭转发到外层连接，
// 而不是退化成整连接 Close（那会截断反向在途数据）。
func TestE2EStreamConn_CloseWriteForwardsHalfClose(t *testing.T) {
	t.Parallel()
	outer := &cwFakeConn{}
	c, err := newE2EStreamConn(outer, e2eTestKey, true)
	if err != nil {
		t.Fatalf("newE2EStreamConn: %v", err)
	}
	iostream.CloseWrite(c)
	if outer.closeCalls != 0 {
		t.Fatalf("CloseWrite 退化为整关连接（closeCalls=%d）——会截断反向在途数据", outer.closeCalls)
	}
	if outer.closeWriteCalls != 1 {
		t.Fatalf("外层 CloseWrite 应被调用 1 次，got %d", outer.closeWriteCalls)
	}
}

// TestE2EStreamConn_CloseWriteWithoutOuterCapability 外层不支持半关闭时：保持写侧
// 打开（返回 nil），同样不得整关；最终由 Close 收尾。
func TestE2EStreamConn_CloseWriteWithoutOuterCapability(t *testing.T) {
	t.Parallel()
	outer := &noCWConn{}
	c, err := newE2EStreamConn(outer, e2eTestKey, true)
	if err != nil {
		t.Fatalf("newE2EStreamConn: %v", err)
	}
	iostream.CloseWrite(c)
	if outer.closeCalls != 0 {
		t.Fatalf("外层无半关闭能力时不得整关连接（closeCalls=%d）", outer.closeCalls)
	}
}

// TestE2EStreamConn_CloseStillCloses 整关语义不变。
func TestE2EStreamConn_CloseStillCloses(t *testing.T) {
	t.Parallel()
	outer := &cwFakeConn{}
	c, err := newE2EStreamConn(outer, e2eTestKey, true)
	if err != nil {
		t.Fatalf("newE2EStreamConn: %v", err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if outer.closeCalls != 1 {
		t.Fatalf("Close 应关闭外层 1 次，got %d", outer.closeCalls)
	}
}
