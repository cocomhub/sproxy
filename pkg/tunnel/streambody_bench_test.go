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

// BenchmarkStreamBodyRead1MiB 测 v2 加密响应体读取（32 KiB 缓冲，模拟 io.Copy）。
// 旧实现（origin/master）为 io.Pipe + 后台 goroutine，同基准可直接对比。
func BenchmarkStreamBodyRead1MiB(b *testing.B) {
	payload := bytes.Repeat([]byte("x"), 1<<20)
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

	b.SetBytes(int64(len(payload)))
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
	}
}
