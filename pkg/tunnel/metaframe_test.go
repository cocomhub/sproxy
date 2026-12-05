// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package tunnel

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"
)

// countingWriter 记录 Write 调用次数与内容。
type countingWriter struct {
	calls int
	buf   bytes.Buffer
}

func (w *countingWriter) Write(p []byte) (int, error) {
	w.calls++
	return w.buf.Write(p)
}

// TestWriteMetaFrame_SingleWrite 锁定 len+meta 合并为**一次** Write（少一个 mux 帧）；
// 字节格式维持 [4B BE len][meta]。
func TestWriteMetaFrame_SingleWrite(t *testing.T) {
	t.Parallel()
	meta := []byte("encrypted-metadata")
	w := &countingWriter{}
	if err := writeMetaFrame(w, meta); err != nil {
		t.Fatalf("writeMetaFrame: %v", err)
	}
	if w.calls != 1 {
		t.Fatalf("Write 调用次数 = %d, want 1（len+meta 必须合并成一次写）", w.calls)
	}
	got := w.buf.Bytes()
	if len(got) != 4+len(meta) {
		t.Fatalf("长度 = %d, want %d", len(got), 4+len(meta))
	}
	if n := binary.BigEndian.Uint32(got[:4]); int(n) != len(meta) {
		t.Fatalf("前缀长度 = %d, want %d", n, len(meta))
	}
	if !bytes.Equal(got[4:], meta) {
		t.Fatalf("meta = %q, want %q", got[4:], meta)
	}
}

// TestWriteMetaAndEncryptedBody_SingleWriteAndRoundtrip 锁定「meta + 首块 body」合并为
// 一次 Write（少一个 mux 帧），且字节流可被标准解密器还原（meta 前缀 + 后续 chunk）。
func TestWriteMetaAndEncryptedBody_SingleWriteAndRoundtrip(t *testing.T) {
	t.Parallel()
	key := bytes.Repeat([]byte{0x5c}, 32)
	meta := []byte("meta-bytes")
	tun := &Tunnel{crypto: newTunnelCrypto()}

	w := &countingWriter{}
	if err := tun.writeMetaAndEncryptedBody(w, meta, strings.NewReader("hello-world"), key, DirClientToServer, TunnelProtoV2); err != nil {
		t.Fatalf("writeMetaAndEncryptedBody: %v", err)
	}
	if w.calls != 1 {
		t.Fatalf("Write 调用次数 = %d, want 1（meta+首块必须合并）", w.calls)
	}
	data := w.buf.Bytes()
	metaLen := binary.BigEndian.Uint32(data[:4])
	if int(metaLen) != len(meta) || !bytes.Equal(data[4:4+metaLen], meta) {
		t.Fatalf("meta 前缀不匹配: len=%d", metaLen)
	}

	dec, err := NewBoundStreamDecryptor(key, DefaultChunkSize+64, DirClientToServer)
	if err != nil {
		t.Fatalf("NewBoundStreamDecryptor: %v", err)
	}
	var plain bytes.Buffer
	if _, err := dec.DecryptStream(bytes.NewReader(data[4+metaLen:]), &plain, []byte(AADStream)); err != nil {
		t.Fatalf("DecryptStream: %v", err)
	}
	if plain.String() != "hello-world" {
		t.Fatalf("body = %q, want hello-world", plain.String())
	}
}

// TestWriteMetaAndEncryptedBody_EmptyBody 锁定空 body 只写 meta（一次 Write）。
func TestWriteMetaAndEncryptedBody_EmptyBody(t *testing.T) {
	t.Parallel()
	key := bytes.Repeat([]byte{0x5d}, 32)
	tun := &Tunnel{crypto: newTunnelCrypto()}
	w := &countingWriter{}
	if err := tun.writeMetaAndEncryptedBody(w, []byte("m"), strings.NewReader(""), key, DirClientToServer, TunnelProtoV2); err != nil {
		t.Fatalf("writeMetaAndEncryptedBody: %v", err)
	}
	if w.calls != 1 || w.buf.Len() != 1+4 {
		t.Fatalf("calls=%d len=%d, want 1/%d", w.calls, w.buf.Len(), 1+4)
	}
}
