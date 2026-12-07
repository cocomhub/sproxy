// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package storage

import (
	"errors"
	"io"
	"testing"
)

type seekPlainRecorder struct {
	reads int
	seeks []int64
	err   error
}

func (r *seekPlainRecorder) Read(p []byte) (int, error) {
	r.reads++
	return 0, io.EOF
}

func (r *seekPlainRecorder) SeekPlain(off int64) error {
	r.seeks = append(r.seeks, off)
	return r.err
}

type closeCounter struct{ closed int }

func (c *closeCounter) Close() error { c.closed++; return nil }

func newSeekTestReader(buf *seekPlainRecorder) *encReadCloser {
	return &encReadCloser{r: buf, c: &closeCounter{}, size: 10 << 20, open: func() (io.Reader, error) {
		return nil, errors.New("不应重开")
	}}
}

func TestEncReadCloser_SeekZeroNoReopen(t *testing.T) {
	t.Parallel()
	rec := &seekPlainRecorder{}
	e := newSeekTestReader(rec)
	if pos, err := e.Seek(0, io.SeekStart); err != nil || pos != 0 {
		t.Fatalf("Seek(0): pos=%d err=%v", pos, err)
	}
	if e.c.(*closeCounter).closed != 0 {
		t.Fatalf("Seek(0) 不应重开解密流（closed=%d）", e.c.(*closeCounter).closed)
	}
	if len(rec.seeks) != 0 {
		t.Fatalf("Seek(0) 不应 SeekPlain，got %v", rec.seeks)
	}
}

func TestEncReadCloser_SeekPositiveFromStartUsesSeekPlain(t *testing.T) {
	t.Parallel()
	rec := &seekPlainRecorder{}
	e := newSeekTestReader(rec)
	if pos, err := e.Seek(7<<20, io.SeekStart); err != nil || pos != 7<<20 {
		t.Fatalf("Seek(7MiB): pos=%d err=%v", pos, err)
	}
	if e.c.(*closeCounter).closed != 0 {
		t.Fatalf("首定位不应重开（closed=%d）", e.c.(*closeCounter).closed)
	}
	if len(rec.seeks) != 1 || rec.seeks[0] != 7<<20 {
		t.Fatalf("SeekPlain = %v，want [7MiB]", rec.seeks)
	}
	// 同一位置的重复 Seek 也不应产生任何底层动作。
	if _, err := e.Seek(7<<20, io.SeekStart); err != nil {
		t.Fatalf("重复 Seek: %v", err)
	}
	if len(rec.seeks) != 1 {
		t.Fatalf("同一位置重复 Seek 不应 SeekPlain，got %v", rec.seeks)
	}
}

func TestEncReadCloser_ReadThenSeekZeroReopens(t *testing.T) {
	t.Parallel()
	rec := &seekPlainRecorder{}
	opened := 0
	e := &encReadCloser{r: rec, c: &closeCounter{}, size: 10 << 20, open: func() (io.Reader, error) {
		opened++
		return &seekPlainRecorder{}, nil
	}}
	_, _ = e.Read(make([]byte, 1)) // 位置前进（记录器返回 0，但走 Read 路径）
	e.pos = 3                      // 明确模拟已读 3 字节
	if _, err := e.Seek(0, io.SeekStart); err != nil {
		t.Fatalf("Seek(0): %v", err)
	}
	if opened != 1 {
		t.Fatalf("读后回 0 必须重开，opened=%d", opened)
	}
	if e.pos != 0 {
		t.Fatalf("回 0 后 pos=%d", e.pos)
	}
}
