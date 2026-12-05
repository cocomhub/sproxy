// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package webdavcore

// memory_bound_test.go 钉住 WebDAV 挂载面的**内存边界**（2026-12-04 审计）：
//
// 缺陷：读路径 `io.ReadAll` 整对象、写路径 `bytes.Buffer` 整对象 ⇒ 一次 6 GiB 的
// GET/PUT 就是 6 GiB 堆（外部可触发 OOM）。DAV 是挂载面（Explorer/rclone mount/编辑器
// 都会整目录读写），可被触发性很高。
//
// 判据（确定性，不看内存占用）：
//   - `OpenFile` 返回时**一字节都不读**（旧实现此时已读完全文件）；
//   - 顺序流后端的 Range 请求仍按 RFC 返回 206/416；
//   - 超过内存阈值的 PUT，`writeFile` 的 `mem` 缓冲不超过阈值（唯一副本在临时文件），
//     且落盘内容完整。

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	filesync "github.com/cocomhub/sproxy/pkg/sync"
)

// countingFS 记录 OpenRead 后**被真正读走**的字节数（用于断言「打开不等于读完」）。
type countingFS struct {
	*memFS
	read atomic.Int64
	// seekable=false 时 OpenRead 返回纯顺序读（模拟远端/加密流）。
	seekable bool
}

func (c *countingFS) OpenRead(ctx context.Context, rel string) (io.ReadCloser, error) {
	rc, err := c.memFS.OpenRead(ctx, rel)
	if err != nil {
		return nil, err
	}
	return &countingReadCloser{rc: rc, n: &c.read, seekable: c.seekable}, nil
}

type countingReadCloser struct {
	rc       io.ReadCloser
	n        *atomic.Int64
	seekable bool
	pos      int64
}

func (c *countingReadCloser) Read(p []byte) (int, error) {
	n, err := c.rc.Read(p)
	c.n.Add(int64(n))
	c.pos += int64(n)
	return n, err
}

func (c *countingReadCloser) Close() error { return c.rc.Close() }

// Seek 只在 seekable 时可用（顺序流不该被当成 io.Seeker）。
func (c *countingReadCloser) Seek(off int64, whence int) (int64, error) {
	if !c.seekable {
		return 0, fmt.Errorf("countingReadCloser: 不支持 Seek")
	}
	switch whence {
	case io.SeekStart:
		c.pos = off
	case io.SeekCurrent:
		c.pos += off
	}
	return c.pos, nil
}

// nonSeekerReader 隐藏 Seek 方法（顺序流语义）。
type nonSeekerReader struct{ io.ReadCloser }

func (n nonSeekerReader) Read(p []byte) (int, error) { return n.ReadCloser.Read(p) }

// openNonSeekable 让 countingFS 的 OpenRead 返回**不含 Seek 方法**的类型。
type nonSeekableFS struct{ *countingFS }

func (n nonSeekableFS) OpenRead(ctx context.Context, rel string) (io.ReadCloser, error) {
	rc, err := n.countingFS.OpenRead(ctx, rel)
	if err != nil {
		return nil, err
	}
	return nonSeekerReader{rc}, nil
}

// TestWebdavcore_OpenReadIsLazy `OpenFile` 返回时不得读走内容（旧实现 io.ReadAll）。
func TestWebdavcore_OpenReadIsLazy(t *testing.T) {
	t.Parallel()
	fs := &countingFS{memFS: newMemFS(), seekable: true}
	body := bytes.Repeat([]byte("x"), 4<<20) // 4 MiB
	fs.files["big.bin"] = body

	dav := newHandlerWithFS(fs)
	f, err := dav.OpenFile(context.Background(), "/big.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatalf("OpenFile: %v", err)
	}
	defer f.Close()
	if got := fs.read.Load(); got != 0 {
		t.Fatalf("OpenFile 后已读走 %d 字节（应为 0：必须流式）", got)
	}
}

// TestWebdavcore_SequentialStreamRange 顺序流（无 Seek 能力）仍要支持 Range：206 + 416。
func TestWebdavcore_SequentialStreamRange(t *testing.T) {
	t.Parallel()
	base := &countingFS{memFS: newMemFS()}
	body := []byte("0123456789")
	base.files["seq.bin"] = body
	h := NewHandler(nonSeekableFS{base})
	if h == nil {
		t.Fatal("NewHandler 返回 nil")
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/seq.bin", nil)
	req.Header.Set("Range", "bytes=3-6")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("顺序流 Range 应 206, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != "3456" {
		t.Fatalf("区间内容 = %q, want \"3456\"", rec.Body.String())
	}
	if got := rec.Header().Get("Content-Range"); got != "bytes 3-6/10" {
		t.Fatalf("Content-Range = %q, want \"bytes 3-6/10\"", got)
	}

	// 越界 ⇒ 416（不得整对象 200）。
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/seq.bin", nil)
	req.Header.Set("Range", "bytes=50-60")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("越界 Range 应 416, got %d", rec.Code)
	}

	// 无 Range ⇒ 200 全量。
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/seq.bin", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != string(body) {
		t.Fatalf("无 Range 应 200 全量, got %d %q", rec.Code, rec.Body.String())
	}
}

// TestWebdavcore_PutSpillsToDisk 超阈值的 PUT 不得把整对象留在内存。
func TestWebdavcore_PutSpillsToDisk(t *testing.T) {
	t.Parallel()
	fs := newMemFS()
	w := &writeFile{ctx: context.Background(), fs: fs, rel: "big.bin"}
	chunk := bytes.Repeat([]byte("y"), 1<<20)
	for range 3 { // 3 MiB > davWriteMemLimit(1 MiB)
		if _, err := w.Write(chunk); err != nil {
			t.Fatalf("Write: %v", err)
		}
		if w.buf.Len() > davWriteMemLimit {
			t.Fatalf("内存缓冲 %d 超过阈值 %d（应已 spill 到临时文件）", w.buf.Len(), davWriteMemLimit)
		}
	}
	if w.spool == nil {
		t.Fatal("超过阈值后应已 spill 到临时文件")
	}
	spoolName := w.spool.Name()
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := len(fs.files["big.bin"]); got != 3<<20 {
		t.Fatalf("落盘大小 = %d, want %d", got, 3<<20)
	}
	if !bytes.Equal(fs.files["big.bin"][:4], []byte("yyyy")) {
		t.Fatalf("落盘内容不对: %q", fs.files["big.bin"][:4])
	}
	if _, err := os.Stat(spoolName); !os.IsNotExist(err) {
		t.Fatalf("临时文件未清理: %v", err)
	}
}

// TestWebdavcore_PutLargeBodyThroughHandler 端到端：2 MiB PUT 经 handler 后内容一致。
func TestWebdavcore_PutLargeBodyThroughHandler(t *testing.T) {
	t.Parallel()
	fs := newMemFS()
	h := NewHandler(fs)
	payload := bytes.Repeat([]byte("z"), 2<<20)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/big-put.bin", bytes.NewReader(payload)))
	if rec.Code/100 != 2 {
		t.Fatalf("PUT = %d body=%q", rec.Code, rec.Body.String())
	}
	if !bytes.Equal(fs.files["big-put.bin"], payload) {
		t.Fatalf("落盘内容不一致: got %d bytes", len(fs.files["big-put.bin"]))
	}
	if strings.Contains(rec.Body.String(), "sproxy-dav-put-") {
		t.Fatalf("响应体泄露临时文件名: %q", rec.Body.String())
	}
}

// newHandlerWithFS 返回可访问内部 OpenFile 的助手（同包白盒）。
func newHandlerWithFS(fs filesync.FS) *webdavFS { return &webdavFS{fs: fs} }
