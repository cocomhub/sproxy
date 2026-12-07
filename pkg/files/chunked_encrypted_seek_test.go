// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"os"
	"testing"
)

// seekRecorder 记录 Seek 调用并统计 Read：加密分块定位必须走 Seek（块头跳过），
// 不能靠 Read/CopyN 丢弃前缀（O(offset) 解密）。
type seekRecorder struct {
	reads int
	seeks []int64
	err   error
}

func (r *seekRecorder) Read(p []byte) (int, error) {
	r.reads++
	return 0, io.EOF
}

func (r *seekRecorder) Seek(offset int64, whence int) (int64, error) {
	if whence != io.SeekStart {
		return 0, errors.New("unexpected whence")
	}
	r.seeks = append(r.seeks, offset)
	if r.err != nil {
		return 0, r.err
	}
	return offset, nil
}

func TestSeekDecryptedStart_UsesSeekNotCopy(t *testing.T) {
	t.Parallel()
	rec := &seekRecorder{}
	if err := seekDecryptedStart(rec, 7<<20); err != nil {
		t.Fatalf("seekDecryptedStart: %v", err)
	}
	if len(rec.seeks) != 1 || rec.seeks[0] != 7<<20 {
		t.Fatalf("Seek 调用 = %v，want [7MiB]", rec.seeks)
	}
	if rec.reads != 0 {
		t.Fatalf("定位前读到 %d 次（说明仍在 CopyN 丢弃前缀，O(offset) 解密）", rec.reads)
	}
}

func TestSeekDecryptedStart_ZeroDoesNotSeek(t *testing.T) {
	t.Parallel()
	rec := &seekRecorder{}
	if err := seekDecryptedStart(rec, 0); err != nil {
		t.Fatalf("seekDecryptedStart: %v", err)
	}
	if len(rec.seeks) != 0 {
		t.Fatalf("offset=0 不应重开解密流，Seek 调用 = %v", rec.seeks)
	}
}

func TestSeekDecryptedStart_PropagatesSeekError(t *testing.T) {
	t.Parallel()
	rec := &seekRecorder{err: io.ErrUnexpectedEOF}
	if err := seekDecryptedStart(rec, 1<<20); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("err = %v，want UnexpectedEOF", err)
	}
}

func TestDownloadChunk_EncryptedLargeOffset(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	withFileResolve(t, env, "alice")
	root := env.tenants["alice"].Root()
	if err := root.SetEncryption(bytes.Repeat([]byte{7}, 32)); err != nil {
		t.Fatalf("SetEncryption: %v", err)
	}
	if err := root.MkdirAll("user", 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	const size = 8 << 20
	plain := make([]byte, size)
	for i := range plain {
		plain[i] = byte(i * 31)
	}
	w, err := root.OpenFileEncrypted("user/big.bin", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatalf("OpenFileEncrypted: %v", err)
	}
	if _, err := w.Write(plain); err != nil {
		_ = w.Close()
		t.Fatalf("write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	const offset = 7 << 20
	rr := getChunk(t, env, "filename=big.bin&offset=7340032&length=4194304")
	if rr.Code != http.StatusOK {
		t.Fatalf("chunk code=%d body=%s", rr.Code, rr.Body.String())
	}
	want := plain[offset:]
	if !bytes.Equal(rr.Body.Bytes(), want) {
		t.Fatalf("offset=%d 读回不一致: got %d bytes, want %d", offset, rr.Body.Len(), len(want))
	}
}
