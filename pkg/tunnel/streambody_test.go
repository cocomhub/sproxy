// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package tunnel

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/tunnel/mux"
	"github.com/cocomhub/sproxy/pkg/tunnel/xfer/xfertest"
)

// newStreamBodyFixture 建一条 mux 流，返回服务端写端 + 客户端 streamBody 读端。
// key 非 nil 时 streamBody 走加密路径（proto 决定 v1/v2 帧版本）。
func newStreamBodyFixture(tb testing.TB, key []byte, proto int) (mux.Stream, *streamBody, func()) {
	tb.Helper()
	a, b := xfertest.Pipe()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	mA := mux.NewWithOpts(a, mux.RoleDialer, mux.WithLogger(log))
	mB := mux.NewWithOpts(b, mux.RoleListener, mux.WithLogger(log))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	cleanup := func() {
		cancel()
		_ = mA.Close()
		_ = mB.Close()
	}
	tb.Cleanup(cleanup)

	acceptCh := make(chan mux.Stream, 1)
	acceptErr := make(chan error, 1)
	go func() {
		s, err := mB.Accept(ctx)
		if err != nil {
			acceptErr <- err
			return
		}
		acceptCh <- s
	}()

	client, err := mA.Open(ctx)
	if err != nil {
		tb.Fatalf("Open: %v", err)
	}
	var server mux.Stream
	select {
	case server = <-acceptCh:
	case err := <-acceptErr:
		tb.Fatalf("Accept: %v", err)
	case <-ctx.Done():
		tb.Fatal("Accept 超时")
	}
	return server, &streamBody{stream: client, key: key, proto: proto}, cleanup
}

// TestStreamBody_EncryptedRoundTrip 覆盖 v1/v2、多种载荷大小（含空、跨块、最大块）
// 与多种调用方读缓冲大小：必须逐字节一致且以 io.EOF 结束，绝不返回 (0, nil)。
func TestStreamBody_EncryptedRoundTrip(t *testing.T) {
	t.Parallel()

	payloads := [][]byte{
		{},
		[]byte("x"),
		bytes.Repeat([]byte("ab"), 40_000),
		bytes.Repeat([]byte("Z"), DefaultChunkSize),
		bytes.Repeat([]byte("Q"), DefaultChunkSize+36),
	}
	readSizes := []int{1, 7, 4096, 70_000}

	for _, proto := range []int{1, TunnelProtoV2} {
		for pi, payload := range payloads {
			for _, rs := range readSizes {
				proto, payload, rs := proto, payload, rs
				t.Run("", func(t *testing.T) {
					t.Parallel()
					server, body, cleanup := newStreamBodyFixture(t, testKey, proto)
					defer cleanup()

					writeErr := make(chan error, 1)
					go func() {
						_, werr := encryptStreamByProto(testKey, bytes.NewReader(payload), server, []byte(AADStream), DirServerToClient, proto)
						if cerr := server.CloseWrite(); werr == nil {
							werr = cerr
						}
						writeErr <- werr
					}()

					var got bytes.Buffer
					buf := make([]byte, rs)
					for {
						n, rerr := body.Read(buf)
						got.Write(buf[:n])
						if errors.Is(rerr, io.EOF) {
							break
						}
						if rerr != nil {
							t.Fatalf("proto=%d payload=%d readSize=%d: Read: %v", proto, pi, rs, rerr)
						}
						if n == 0 {
							t.Fatalf("proto=%d payload=%d readSize=%d: Read 返回 (0, nil)", proto, pi, rs)
						}
					}
					if werr := <-writeErr; werr != nil {
						t.Fatalf("proto=%d payload=%d: write: %v", proto, pi, werr)
					}
					if !bytes.Equal(got.Bytes(), payload) {
						t.Fatalf("proto=%d payload=%d readSize=%d: 内容不一致 got %d bytes want %d", proto, pi, rs, got.Len(), len(payload))
					}
				})
			}
		}
	}
}

// TestStreamBody_ZeroLengthRead 零长读不应消费数据（与 net.Conn/io.Reader 惯例一致）。
func TestStreamBody_ZeroLengthRead(t *testing.T) {
	t.Parallel()
	server, body, cleanup := newStreamBodyFixture(t, testKey, TunnelProtoV2)
	defer cleanup()
	go func() {
		_, _ = encryptStreamByProto(testKey, bytes.NewReader([]byte("hello")), server, []byte(AADStream), DirServerToClient, TunnelProtoV2)
		_ = server.CloseWrite()
	}()

	if n, err := body.Read(nil); n != 0 || err != nil {
		t.Fatalf("零长读应为 (0,nil)，got (%d,%v)", n, err)
	}
	got, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if string(got) != "hello" {
		t.Fatalf("零长读后数据被消费: %q", got)
	}
}

// TestStreamBody_CorruptChunkSurfacesError 认证失败必须返回非 EOF 错误（旧实现经
// pw.CloseWithError 透传；改造后不得被误映射成干净结束）。
func TestStreamBody_CorruptChunkSurfacesError(t *testing.T) {
	t.Parallel()
	server, body, cleanup := newStreamBodyFixture(t, testKey, TunnelProtoV2)
	defer cleanup()

	enc, err := NewBoundStreamEncryptor(testKey, DefaultChunkSize, DirServerToClient)
	if err != nil {
		t.Fatalf("encryptor: %v", err)
	}
	var framed bytes.Buffer
	if _, err := enc.EncryptChunk([]byte("hello"), &framed, []byte(AADStream)); err != nil {
		t.Fatalf("EncryptChunk: %v", err)
	}
	raw := framed.Bytes()
	raw[len(raw)-1] ^= 0xff // 翻转 GCM tag
	if _, err := server.Write(raw); err != nil {
		t.Fatalf("write corrupt frame: %v", err)
	}
	_ = server.CloseWrite()

	if _, err := body.Read(make([]byte, 64)); err == nil || errors.Is(err, io.EOF) {
		t.Fatalf("损坏分块应返回非 EOF 错误，got %v", err)
	}
}

// TestStreamBody_PlainRoundTrip 明文路径（key=nil）行为不变（回归守卫）。
func TestStreamBody_PlainRoundTrip(t *testing.T) {
	t.Parallel()
	server, body, cleanup := newStreamBodyFixture(t, nil, TunnelProtoV2)
	defer cleanup()
	payload := bytes.Repeat([]byte("plain"), 20_000)
	go func() {
		for off := 0; off < len(payload); {
			n, err := server.Write(payload[off:])
			if err != nil {
				return
			}
			off += n
		}
		_ = server.CloseWrite()
	}()

	got, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("明文路径内容不一致 got %d want %d", len(got), len(payload))
	}
}

// TestStreamBody_CloseIsIdempotent Close 幂等，且关闭后再读返回错误/EOF（不阻塞）。
func TestStreamBody_CloseIsIdempotent(t *testing.T) {
	t.Parallel()
	_, body, cleanup := newStreamBodyFixture(t, testKey, TunnelProtoV2)
	defer cleanup()
	if err := body.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := body.Close(); err != nil {
		t.Fatalf("二次 Close: %v", err)
	}
	if _, err := body.Read(make([]byte, 8)); err == nil {
		t.Fatal("Close 后 Read 应返回错误/EOF")
	}
}

// TestStreamBody_CloseUnblocksRead 锁定 Close 的收尾语义：响应体未读完/对端仍可能写时，
// Close 必须解除阻塞中的 Read（关闭管道与流），不得让解密 goroutine 或调用方挂死。
func TestStreamBody_CloseUnblocksRead(t *testing.T) {
	t.Parallel()
	server, body, cleanup := newStreamBodyFixture(t, testKey, TunnelProtoV2)
	defer cleanup()

	go func() {
		// 只写一个块、不 CloseWrite：ReadAll 读完该块后会阻塞等待后续数据/EOF。
		_, _ = encryptStreamByProto(testKey, bytes.NewReader([]byte("hello")), server, []byte(AADStream), DirServerToClient, TunnelProtoV2)
	}()

	done := make(chan error, 1)
	go func() {
		_, err := io.ReadAll(body)
		done <- err
	}()

	time.Sleep(50 * time.Millisecond)
	if err := body.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("流被关闭后 ReadAll 应返回错误")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Close 未能解除阻塞的 Read（goroutine/流泄漏）")
	}
}
