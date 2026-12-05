// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package tunnel

import (
	"bytes"
	"io"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/testutil"
)

// TestEncryptStream_PartialReadFlushesImmediately 锁定流式加密的**低延迟分块**语义：
// 一次 Read 返回的小块（远小于 chunkSize）必须立即形成独立密文块，而不是被
// io.ReadFull 聚合到 64 KiB / EOF。SSE（event-stream）依赖该语义：handler 写完
// 一个 event 后 Flush，客户端必须立刻能解出，而不是等后续数据凑满一块。
func TestEncryptStream_PartialReadFlushesImmediately(t *testing.T) {
	t.Parallel()

	key := bytes.Repeat([]byte{0x42}, 32)
	enc, err := NewStreamEncryptor(key, DefaultChunkSize)
	if err != nil {
		t.Fatalf("NewStreamEncryptor: %v", err)
	}
	dec, err := NewStreamDecryptor(key, DefaultChunkSize)
	if err != nil {
		t.Fatalf("NewStreamDecryptor: %v", err)
	}

	plainR, plainW := io.Pipe()
	cipherR, cipherW := io.Pipe()
	encDone := make(chan struct{})
	go func() {
		defer close(encDone)
		_, _ = enc.EncryptStream(plainR, cipherW, []byte(AADStream))
		_ = cipherW.Close()
	}()

	payload := []byte("data: hello\n\n")
	writeDone := make(chan error, 1)
	go func() {
		_, werr := plainW.Write(payload)
		writeDone <- werr
	}()

	got := make(chan []byte, 1)
	go func() {
		var b bytes.Buffer
		_, _ = dec.DecryptChunk(cipherR, &b, []byte(AADStream))
		got <- b.Bytes()
	}()

	select {
	case b := <-got:
		if !bytes.Equal(b, payload) {
			t.Fatalf("解出 %q, want %q", b, payload)
		}
	case <-time.After(testutil.ScaleTimeout(2 * time.Second)):
		t.Fatal("小块未立即形成独立分块（ReadFull 会聚合到 64 KiB/EOF，SSE 被卡住）")
	}

	// 收尾：关闭明文端让加密循环退出；未读的密文在关闭时丢弃即可。
	_ = plainW.Close()
	_ = cipherR.Close()
	<-encDone
	if err := <-writeDone; err != nil {
		t.Fatalf("Write: %v", err)
	}
}
