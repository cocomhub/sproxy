// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package tunnel

import (
	"bytes"
	"io"
	"testing"

	"github.com/cocomhub/sproxy/pkg/tunnel/mux"
)

// benchReadStream 是只读的内存 Stream（隔离 mux 网络开销，只测 streamBody 读路径）。
type benchReadStream struct{ r *bytes.Reader }

func (s *benchReadStream) Read(p []byte) (int, error) { return s.r.Read(p) }
func (s *benchReadStream) Write([]byte) (int, error)  { return 0, io.ErrClosedPipe }
func (s *benchReadStream) Close() error               { return nil }
func (s *benchReadStream) CloseWrite() error          { return nil }
func (s *benchReadStream) Abort() error               { return nil }
func (s *benchReadStream) ID() mux.StreamID           { return 0 }

// benchmarkStreamBodyRead 测 v2 加密响应体读取（32 KiB 缓冲，模拟 io.Copy）。
// 小 body 用于衡量 64 KiB 预读缓冲的固定成本（xfer 隧道上的 /api 列表类请求）。
func benchmarkStreamBodyRead(b *testing.B, size int) {
	b.Helper()
	payload := bytes.Repeat([]byte("x"), size)
	var cipher bytes.Buffer
	enc, err := NewBoundStreamEncryptor(testKey, DefaultChunkSize, DirServerToClient)
	if err != nil {
		b.Fatal(err)
	}
	if _, err := enc.EncryptStream(bytes.NewReader(payload), &cipher, []byte(AADStream)); err != nil {
		b.Fatal(err)
	}
	cipherBytes := cipher.Bytes()
	buf := make([]byte, 32*1024)

	b.SetBytes(int64(size))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		body := &streamBody{
			stream: &benchReadStream{r: bytes.NewReader(cipherBytes)},
			key:    testKey,
			proto:  TunnelProtoV2,
		}
		if _, err := io.CopyBuffer(io.Discard, body, buf); err != nil {
			b.Fatalf("copy: %v", err)
		}
		_ = body.Close()
	}
}

func BenchmarkStreamBodyRead1KiB(b *testing.B) { benchmarkStreamBodyRead(b, 1<<10) }
func BenchmarkStreamBodyRead1MiB(b *testing.B) { benchmarkStreamBodyRead(b, 1<<20) }
