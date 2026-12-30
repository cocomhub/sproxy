// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sourceview

// range_test.go 锁定 `OpenRangeRead` 的**回落链与失败语义**（此前 60%）：
//
//   - 底层实现可选 `RangeReader` ⇒ **必须直读区间**，不得退化成「整文件 OpenRead」；
//   - `RangeReader` 返回 `ErrUnsupported` ⇒ 才回落 `OpenRead + 定位`；
//   - `RangeReader` 返回**其它错误** ⇒ 必须**上报**，绝不能悄悄回落或返回空流
//     （静默回落会把「后端故障」变成「重新整文件下载」，并可能把错误当成功）；
//   - 无 Seek 能力的源 ⇒ 丢弃前缀（`CopyN`）；**offset 越界必须报错**，不得返回空流当成功；
//   - 非法区间（负 offset/length）必须拒绝；`length == 0` 是合法的空区间。

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// rangeFS 是「支持区间读」的最小 FS：记录 RangeReader 调用，OpenRead 默认报错
// （若实现走了整文件回落，测试会立刻红）。
type rangeFS struct {
	syncpkg.FS
	ranges  int
	lastOff int64
	lastLen int64
	err     error
	body    []byte
}

func (f *rangeFS) OpenRead(context.Context, string) (io.ReadCloser, error) {
	return nil, errors.New("不应回落整文件 OpenRead")
}

func (f *rangeFS) OpenRangeRead(_ context.Context, _ string, offset, size int64) (io.ReadCloser, error) {
	f.ranges++
	f.lastOff, f.lastLen = offset, size
	if f.err != nil {
		return nil, f.err
	}
	end := min(offset+size, int64(len(f.body)))
	return io.NopCloser(bytes.NewReader(f.body[offset:end])), nil
}

// TestOpenRangeRead_UsesRangeReaderDirectly 支持区间读的源必须直读，不得整文件回落。
func TestOpenRangeRead_UsesRangeReaderDirectly(t *testing.T) {
	t.Parallel()
	fs := &rangeFS{body: []byte("0123456789")}
	s := &Source{FS: fs, Key: "user/f.bin", Size: 10}
	rc, err := s.OpenRangeRead(context.Background(), 2, 4)
	if err != nil {
		t.Fatalf("OpenRangeRead: %v", err)
	}
	defer rc.Close()
	got, _ := io.ReadAll(rc)
	if string(got) != "2345" {
		t.Fatalf("区间内容 = %q，want %q", got, "2345")
	}
	if fs.ranges != 1 || fs.lastOff != 2 || fs.lastLen != 4 {
		t.Fatalf("应经 RangeReader 直读 [2,+4)，实际 ranges=%d off=%d len=%d",
			fs.ranges, fs.lastOff, fs.lastLen)
	}
}

// TestOpenRangeRead_RangeErrorPropagates 非 ErrUnsupported 的区间错误必须上报（不回落、不吞）。
func TestOpenRangeRead_RangeErrorPropagates(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("backend 500")
	fs := &rangeFS{err: sentinel, body: []byte("0123")}
	s := &Source{FS: fs, Key: "user/f.bin", Size: 4}
	_, err := s.OpenRangeRead(context.Background(), 1, 2)
	if !errors.Is(err, sentinel) {
		t.Fatalf("区间读错误必须原样上报（可 errors.Is），got %v", err)
	}
	if fs.ranges != 1 {
		t.Fatalf("应只尝试一次区间读（不重试/不回落），ranges=%d", fs.ranges)
	}
}

// TestOpenRangeRead_UnsupportedFallsBack 返回 ErrUnsupported ⇒ 回落整文件 + 定位。
func TestOpenRangeRead_UnsupportedFallsBack(t *testing.T) {
	t.Parallel()
	// 回落时走 s.FS.OpenRead：rangeFallbackFS 区间读恒 ErrUnsupported、整文件可读。
	s := &Source{FS: rangeFallbackFS{}, Key: "k", Size: 10}
	rc, err := s.OpenRangeRead(context.Background(), 3, 4)
	if err != nil {
		t.Fatalf("ErrUnsupported 应回落成功: %v", err)
	}
	defer rc.Close()
	got, _ := io.ReadAll(rc)
	if string(got) != "3456" {
		t.Fatalf("回落区间 = %q，want %q", got, "3456")
	}
}

// rangeFallbackFS 区间读恒 ErrUnsupported，整文件可读（seeker）。
type rangeFallbackFS struct{ syncpkg.FS }

func (rangeFallbackFS) OpenRangeRead(context.Context, string, int64, int64) (io.ReadCloser, error) {
	return nil, syncpkg.ErrUnsupported
}

func (rangeFallbackFS) OpenRead(context.Context, string) (io.ReadCloser, error) {
	return &readSeekCloser{Reader: bytes.NewReader([]byte("0123456789"))}, nil
}

// readSeekCloser 把 *bytes.Reader 补成 ReadCloser（可 Seek）。
type readSeekCloser struct{ *bytes.Reader }

func (readSeekCloser) Close() error { return nil }

// nonSeekFS 返回**不可 Seek** 的 reader，走 positionReadCloser 的 CopyN 丢前缀分支。
type nonSeekFS struct {
	syncpkg.FS
	body string
}

func (f nonSeekFS) OpenRead(context.Context, string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(f.body)), nil
}

// TestOpenRangeRead_NonSeekerDropsPrefix 无 Seek 能力 ⇒ 丢弃前缀（CopyN）。
func TestOpenRangeRead_NonSeekerDropsPrefix(t *testing.T) {
	t.Parallel()
	s := &Source{FS: nonSeekFS{body: "0123456789"}, Key: "k", Size: 10}
	rc, err := s.OpenRangeRead(context.Background(), 6, 3)
	if err != nil {
		t.Fatalf("OpenRangeRead: %v", err)
	}
	defer rc.Close()
	got, _ := io.ReadAll(rc)
	if string(got) != "678" {
		t.Fatalf("区间 = %q，want %q", got, "678")
	}
}

// TestOpenRangeRead_OffsetBeyondEOFErrors offset 超过文件长度 ⇒ 必须报错（不得当空流成功）。
func TestOpenRangeRead_OffsetBeyondEOFErrors(t *testing.T) {
	t.Parallel()
	// 不可 Seek 的源：CopyN 会返回 EOF。
	s := &Source{FS: nonSeekFS{body: "abc"}, Key: "k", Size: 3}
	rc, err := s.OpenRangeRead(context.Background(), 10, 2)
	if err == nil {
		if rc != nil {
			_ = rc.Close()
		}
		t.Fatal("offset 越界必须报错（静默空流会让客户端以为下载成功）")
	}
}

// TestOpenRangeRead_SeekFallbackBeyondEOFErrors 可 Seek 的回落源**也不得**越界成功。
//
// 缺陷（2026-12-14）：无 Seek 的源走 `io.CopyN` ⇒ 越界返回 `io.EOF` 错误；而可 Seek 的源
// （本地文件）`Seek(offset)` 允许定位到文件尾之后 ⇒ `LimitReader` 读到 0 字节且 **err=nil**
// —— 同一方法两种结果，且空流会被当成「下载成功 0 字节」。`RangeReader` 契约要求
// `offset+size > 文件大小 ⇒ 错误（fail-closed）`，回落路径必须同口径。
func TestOpenRangeRead_SeekFallbackBeyondEOFErrors(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "f.bin"), []byte("abc"), 0o600); err != nil {
		t.Fatalf("写夹具: %v", err)
	}
	fs := fsWithoutRange{syncpkg.NewLocalFS(dir, nil)}
	for _, c := range []struct {
		name       string
		off, limit int64
		wantErr    bool
	}{
		{"offset 越界", 10, 2, true},
		{"offset+length 越界", 2, 5, true},
		{"恰好到文件尾合法", 1, 2, false},
	} {
		s := &Source{FS: fs, Key: "f.bin", Size: 3}
		rc, err := s.OpenRangeRead(context.Background(), c.off, c.limit)
		if c.wantErr {
			if err == nil {
				if rc != nil {
					_ = rc.Close()
				}
				t.Fatalf("%s：必须 fail-closed 报错（否则空流被当成功）", c.name)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s：不应报错: %v", c.name, err)
		}
		got, _ := io.ReadAll(rc)
		_ = rc.Close()
		if string(got) != "bc" {
			t.Fatalf("%s：内容 = %q，want %q", c.name, got, "bc")
		}
	}
}

// TestOpenRangeRead_RejectsNegativeAndZeroLength 非法区间拒绝；length==0 是合法空区间。
func TestOpenRangeRead_RejectsNegativeAndZeroLength(t *testing.T) {
	t.Parallel()
	s := &Source{FS: &rangeFS{body: []byte("abcd")}, Key: "k", Size: 4}
	for _, c := range []struct {
		name       string
		off, limit int64
		wantErr    bool
	}{
		{"负 offset", -1, 1, true},
		{"负 length", 0, -1, true},
		{"length=0 合法", 2, 0, false},
	} {
		rc, err := s.OpenRangeRead(context.Background(), c.off, c.limit)
		if c.wantErr {
			if err == nil {
				t.Fatalf("%s：应报错", c.name)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s：不应报错: %v", c.name, err)
		}
		got, _ := io.ReadAll(rc)
		_ = rc.Close()
		if len(got) != 0 {
			t.Fatalf("%s：应返回空流，got %q", c.name, got)
		}
	}
}

// TestOpenRangeRead_NilSourceErrors nil 源不得 panic。
func TestOpenRangeRead_NilSourceErrors(t *testing.T) {
	t.Parallel()
	var s *Source
	if _, err := s.OpenRangeRead(context.Background(), 0, 1); err == nil {
		t.Fatal("nil Source 的 OpenRangeRead 必须报错")
	}
}
