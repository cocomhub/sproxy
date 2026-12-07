// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
)

// skipSeeker 记录 SkipPrefix 是否走 Seek：可 Seek 的源必须 O(1) 定位，
// 不能 Read/CopyN 丢弃前缀（整流/缓存回源在大 offset 会放大成整段读取）。
type skipSeeker struct {
	reads int
	seeks []int64
	err   error
}

func (s *skipSeeker) Read(p []byte) (int, error) {
	s.reads++
	return 0, io.EOF
}

func (s *skipSeeker) Close() error { return nil }

func (s *skipSeeker) Seek(offset int64, whence int) (int64, error) {
	if whence != io.SeekStart {
		return 0, errors.New("unexpected whence")
	}
	s.seeks = append(s.seeks, offset)
	return offset, s.err
}

func TestSkipPrefix_UsesSeekForSeekable(t *testing.T) {
	t.Parallel()
	src := &skipSeeker{}
	if err := SkipPrefix(src, 7<<20); err != nil {
		t.Fatalf("SkipPrefix: %v", err)
	}
	if len(src.seeks) != 1 || src.seeks[0] != 7<<20 {
		t.Fatalf("Seek 调用 = %v，want [7MiB]", src.seeks)
	}
	if src.reads != 0 {
		t.Fatalf("定位阶段读到 %d 次（应 Seek 跳前缀）", src.reads)
	}
}

func TestSkipPrefix_NonSeekableFallsBackToDiscard(t *testing.T) {
	t.Parallel()
	r := bytes.NewBufferString("0123456789")
	if err := SkipPrefix(struct{ io.Reader }{r}, 5); err != nil {
		t.Fatalf("SkipPrefix: %v", err)
	}
	rest, _ := io.ReadAll(r)
	if string(rest) != "56789" {
		t.Fatalf("剩余 = %q，want 56789", rest)
	}
}

func TestSkipPrefix_ZeroNoop(t *testing.T) {
	t.Parallel()
	src := &skipSeeker{}
	if err := SkipPrefix(src, 0); err != nil {
		t.Fatalf("SkipPrefix(0): %v", err)
	}
	if len(src.seeks) != 0 || src.reads != 0 {
		t.Fatalf("n=0 不应 Seek/Read：seeks=%v reads=%d", src.seeks, src.reads)
	}
}

func TestSkipPrefix_PropagatesSeekError(t *testing.T) {
	t.Parallel()
	want := errors.New("seek fail")
	src := &skipSeeker{err: want}
	if err := SkipPrefix(src, 1); !errors.Is(err, want) {
		t.Fatalf("err = %v，want %v", err, want)
	}
}

// seekOnlyFS 只实现 StreamSeeker 需要的 OpenRead；其余 FS 方法由嵌入接口占位。
type seekOnlyFS struct {
	FS
	rc io.ReadCloser
}

func (f seekOnlyFS) OpenRead(context.Context, string) (io.ReadCloser, error) {
	return f.rc, nil
}

func TestStreamSeeker_SkipsPrefixBySeek(t *testing.T) {
	t.Parallel()
	src := &skipSeeker{}
	seeker := NewStreamSeeker(t.Context(), seekOnlyFS{rc: src}, "big.bin", 10<<20)
	if _, err := seeker.Seek(7<<20, io.SeekStart); err != nil {
		t.Fatalf("Seek: %v", err)
	}
	_, _ = seeker.Read(make([]byte, 1)) // 触发 OpenRead + 前缀定位
	if len(src.seeks) != 1 || src.seeks[0] != 7<<20 {
		t.Fatalf("StreamSeeker 定位 Seek = %v，want [7MiB]", src.seeks)
	}
	if src.reads > 1 {
		t.Fatalf("前缀定位读到 %d 次（应仅本次数据 Read）", src.reads)
	}
}
