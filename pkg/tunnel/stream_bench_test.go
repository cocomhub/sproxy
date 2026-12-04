// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package tunnel

import (
	"bytes"
	"io"
	"testing"
)

// benchPayload 是 1 MiB 基准载荷（16 个 64 KiB 块）。
func benchPayload() []byte {
	p := make([]byte, 1<<20)
	for i := range p {
		p[i] = byte(i % 251)
	}
	return p
}

// benchEncryptStream 对比 v1（固定 AAD）与 v2（方向子密钥 + 序号）的加密吞吐与分配。
func benchEncryptStream(b *testing.B, bound bool) {
	b.Helper()
	payload := benchPayload()
	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var enc *StreamEncryptor
		var err error
		if bound {
			enc, err = NewBoundStreamEncryptor(testKey, DefaultChunkSize, DirClientToServer)
		} else {
			enc, err = NewStreamEncryptor(testKey, DefaultChunkSize)
		}
		if err != nil {
			b.Fatal(err)
		}
		if _, err := enc.EncryptStream(bytes.NewReader(payload), io.Discard, []byte(AADStream)); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkEncryptStreamV1(b *testing.B) { benchEncryptStream(b, false) }
func BenchmarkEncryptStreamV2(b *testing.B) { benchEncryptStream(b, true) }

// benchDecryptStream 对比解密吞吐（密文预生成，避免把加密成本计入解密基准）。
func benchDecryptStream(b *testing.B, bound bool) {
	b.Helper()
	payload := benchPayload()
	var cipher bytes.Buffer
	var err error
	if bound {
		enc, encErr := NewBoundStreamEncryptor(testKey, DefaultChunkSize, DirClientToServer)
		if encErr != nil {
			b.Fatal(encErr)
		}
		_, err = enc.EncryptStream(bytes.NewReader(payload), &cipher, []byte(AADStream))
	} else {
		enc, encErr := NewStreamEncryptor(testKey, DefaultChunkSize)
		if encErr != nil {
			b.Fatal(encErr)
		}
		_, err = enc.EncryptStream(bytes.NewReader(payload), &cipher, []byte(AADStream))
	}
	if err != nil {
		b.Fatal(err)
	}
	cipherBytes := cipher.Bytes()

	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var dec *StreamDecryptor
		if bound {
			dec, err = NewBoundStreamDecryptor(testKey, DefaultChunkSize+64, DirClientToServer)
		} else {
			dec, err = NewStreamDecryptor(testKey, DefaultChunkSize+64)
		}
		if err != nil {
			b.Fatal(err)
		}
		if _, err := dec.DecryptStream(bytes.NewReader(cipherBytes), io.Discard, []byte(AADStream)); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDecryptStreamV1(b *testing.B) { benchDecryptStream(b, false) }
func BenchmarkDecryptStreamV2(b *testing.B) { benchDecryptStream(b, true) }

// benchEncryptChunk 测单块加密（含帧写入），隔离「每块分配」成本。
func benchEncryptChunk(b *testing.B, bound bool) {
	b.Helper()
	chunk := benchPayload()[:DefaultChunkSize]
	var enc *StreamEncryptor
	var err error
	if bound {
		enc, err = NewBoundStreamEncryptor(testKey, DefaultChunkSize, DirClientToServer)
	} else {
		enc, err = NewStreamEncryptor(testKey, DefaultChunkSize)
	}
	if err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(len(chunk)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := enc.EncryptChunk(chunk, io.Discard, []byte(AADStream)); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkEncryptChunkV1(b *testing.B) { benchEncryptChunk(b, false) }
func BenchmarkEncryptChunkV2(b *testing.B) { benchEncryptChunk(b, true) }
