// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package tunnel

import (
	"bytes"
	"encoding/binary"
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
