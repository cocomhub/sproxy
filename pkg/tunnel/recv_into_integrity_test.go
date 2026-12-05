// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package tunnel_test

import (
	"bytes"
	"context"
	"io"
	"math/rand"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/iostream"
	"github.com/cocomhub/sproxy/pkg/tunnel/mux"
	"github.com/cocomhub/sproxy/pkg/tunnel/xfer/builtin"
)

// TestReceiveIntoPooledDataIntegrity 用**真实 TCP 传输**（tcpConn 实现 ReceiveInto）验证
// mux 的零分配收帧 + payload 池化不损坏字节：多流并发、随机帧长、逐字节比对回显。
// 关键风险是「池化块归还太早 ⇒ 后续帧覆盖正在被读的内容」，故用小帧/大帧混合 + 高并发。
func TestReceiveIntoPooledDataIntegrity(t *testing.T) {
	t.Parallel()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	// 门禁 3：256 并发流 × 随机帧长 + 逐字节内容校验（覆盖池化好/坏两条路径）。
	const streams = 256
	const framesPerStream = 6
	const maxPayload = 60 << 10

	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()

	srvErr := make(chan error, 1)
	go func() {
		conn, aerr := ln.Accept()
		if aerr != nil {
			srvErr <- aerr
			return
		}
		// 客户端会同时 Open 256 条流：acceptCh 默认 64，CI 慢调度下未及时 Accept 会拒绝新流，
		// 放大缓冲以专注验证数据完整性（生产侧背压行为不受影响）。
		m := mux.NewWithOpts(builtin.FromNetConn(conn), mux.RoleListener, mux.WithAcceptChSize(512))
		defer m.Close()
		var wg sync.WaitGroup
		for range streams {
			s, aerr := m.Accept(ctx)
			if aerr != nil {
				srvErr <- aerr
				wg.Wait()
				return
			}
			wg.Go(func() {
				defer s.Close()
				buf := make([]byte, maxPayload)
				for {
					n, rerr := s.Read(buf)
					if n > 0 {
						if werr := iostream.WriteFull(s, buf[:n]); werr != nil {
							return
						}
					}
					if rerr != nil {
						return
					}
				}
			})
		}
		wg.Wait()
		srvErr <- nil
	}()

	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	cli := mux.New(builtin.FromNetConn(conn), mux.RoleDialer)
	defer cli.Close()

	var wg sync.WaitGroup
	errCh := make(chan error, streams)
	for i := range streams {
		wg.Add(1)
		go func(seed int64) {
			defer wg.Done()
			s, oerr := cli.Open(ctx)
			if oerr != nil {
				errCh <- oerr
				return
			}
			defer s.Close()
			rnd := rand.New(rand.NewSource(seed)) //nolint:gosec // 测试数据，无需密码学随机
			echo := make([]byte, maxPayload)
			for range framesPerStream {
				size := 1 + rnd.Intn(maxPayload)
				payload := make([]byte, size)
				if _, rerr := rnd.Read(payload); rerr != nil {
					errCh <- rerr
					return
				}
				if werr := iostream.WriteFull(s, payload); werr != nil {
					errCh <- werr
					return
				}
				if _, rerr := io.ReadFull(s, echo[:size]); rerr != nil {
					errCh <- rerr
					return
				}
				if !bytes.Equal(echo[:size], payload) {
					errCh <- io.ErrUnexpectedEOF
					return
				}
			}
		}(int64(i) + 1)
	}
	wg.Wait()
	close(errCh)
	for e := range errCh {
		t.Fatalf("并发流数据损坏/错误: %v", e)
	}
	if err := <-srvErr; err != nil {
		t.Fatalf("server: %v", err)
	}
}
