// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package xfertest_test

import (
	"context"
	"errors"
	"testing"

	"github.com/cocomhub/sproxy/pkg/tunnel/xfer"
	"github.com/cocomhub/sproxy/pkg/tunnel/xfer/xfertest"
)

func TestConnSuiteWithPipe(t *testing.T) {
	xfertest.ConnSuite(t, func(_ *testing.T) (client, server xfer.Conn, cleanup func()) {
		a, b := xfertest.Pipe()
		return a, b, func() { a.Close(); b.Close() }
	})
}

// TestReceiveIntoSuite_SelfCheck 自测套件跑得通：最小「实现 ReceiveIntoer」的连接必须通过。
//
// 「未实现 ⇒ 套件报错」这条检出能力不做替身自测（替身拿不到独立 *testing.T，会把外层
// 测试连带判失败），改由真实传输的用例保证：任一传输漏实现 ReceiveIntoer 时，它自己的
// Test*ReceiveInto 就会红。
func TestReceiveIntoSuite_SelfCheck(t *testing.T) {
	t.Parallel()
	ch := make(chan []byte, 4)
	xfertest.ReceiveIntoSuite(t, xfertest.ReceiveIntoPairNext(&intoConn{send: ch}, &intoConn{recv: ch}))
}

// intoConn 是最小「会实现 ReceiveIntoer」的连接：Send 写入 channel，Receive/ReceiveInto 读出。
type intoConn struct {
	send chan []byte
	recv chan []byte
}

func (c *intoConn) Send(_ context.Context, msg []byte) error {
	if c.send == nil {
		return errors.New("只读连接")
	}
	c.send <- append([]byte(nil), msg...)
	return nil
}

func (c *intoConn) Receive(ctx context.Context) ([]byte, error) {
	select {
	case msg := <-c.recv:
		return msg, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *intoConn) ReceiveInto(ctx context.Context, dst []byte) (int, error) {
	msg, err := c.Receive(ctx)
	if err != nil {
		return 0, err
	}
	if len(msg) > len(dst) {
		return 0, xfer.ErrReceiveBufferTooSmall
	}
	return copy(dst, msg), nil
}

func (c *intoConn) Close() error { return nil }
