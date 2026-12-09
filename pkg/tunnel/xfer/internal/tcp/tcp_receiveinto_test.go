// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package tcp

import (
	"net"
	"testing"

	"github.com/cocomhub/sproxy/pkg/tunnel/xfer/xfertest"
)

// TestReceiveInto_ReadsMessageAndRespectsBuffer 锁定 tcp 的 ReceiveInto 可选能力
// （跨传输一致性套件：读到调用方缓冲；dst 不足 ⇒ ErrReceiveBufferTooSmall 不截断）。
func TestReceiveInto_ReadsMessageAndRespectsBuffer(t *testing.T) {
	t.Parallel()
	server, client := net.Pipe()
	defer func() { _ = server.Close() }()
	defer func() { _ = client.Close() }()

	xfertest.ReceiveIntoSuite(t,
		xfertest.ReceiveIntoPairNext(FromNetConn(client), FromNetConn(server)))
}
