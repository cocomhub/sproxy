// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package remote_test

// blockaccess_edges_test.go 补齐 BlockAccessor（块级随机读写）的**错误与边界分支**
// （blockaccess.go 五个方法此前 60~70%）：
//   - OpenReaderAt：非法路径 / Stat 失败 / 不存在（st==nil）；
//   - ReadAt：负偏移 / 越界（io.EOF）/ 末尾截断（buffer 大于剩余）/ 打开失败 / 响应体短于请求；
//   - OpenWriterAt：非法路径 / 无写面拨号器 / open 失败 / 畸形 JSON / 空 block_id；
//   - WriteAt：已关闭会话 / 非 200；
//   - Close：幂等（二次 nil）/ 非 200 报错。

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/remote"
	"github.com/cocomhub/sproxy/pkg/tunnel"
)

// blockEdgeFS 用给定 handler 起假对端并返回（带写面拨号器的）BlockAccessor。
func blockEdgeFS(t *testing.T, handler http.Handler) blockAccessor {
	t.Helper()
	aID, err := tunnel.GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	f := newFakeBEnd(t, aID.Fingerprint(), handler)
	c := remote.New(f.dialer,
		remote.WithIdentity(aID),
		remote.WithPeerPin(testNodeA, f.bFP),
		remote.WithWriteDialer(f.dialer),
	)
	t.Cleanup(func() { _ = c.Close() })
	ba, ok := c.FS(remote.Ref{Node: testNodeA, Volume: testVol}).(blockAccessor)
	if !ok {
		t.Fatal("remoteFS 应实现 BlockAccessor")
	}
	return ba
}

// blockAccessor 抽取 BlockAccessor 两个方法（remoteFS 实现）。
type blockAccessor interface {
	OpenReaderAt(context.Context, string) (io.ReaderAt, io.Closer, error)
	OpenWriterAt(context.Context, string, int64, int64) (io.WriterAt, io.Closer, error)
}

// statSizeHandler 对 /remote/stat 回 200 + 大小 10、/remote/download 回 body（或错误码）。
func statSizeHandler(status int, body string, size string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/remote/stat"):
			w.Header().Set("X-File-Size", size)
			w.WriteHeader(http.StatusOK)
		case strings.HasPrefix(r.URL.Path, "/remote/download"):
			w.WriteHeader(status)
			// 按 Range 头切片（`bytes=start-end`），模拟真实块读。
			if rng := r.Header.Get("Range"); strings.HasPrefix(rng, "bytes=") {
				var start, end int
				if _, err := fmt.Sscanf(strings.TrimPrefix(rng, "bytes="), "%d-%d", &start, &end); err == nil &&
					start >= 0 && end < len(body) && start <= end {
					_, _ = io.WriteString(w, body[start:end+1])
					return
				}
			}
			_, _ = io.WriteString(w, body)
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"success":true}`)
		}
	})
}

// TestOpenReaderAt_ErrorBranches 锁定 OpenReaderAt 的三条失败分支。
func TestOpenReaderAt_ErrorBranches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fs := blockEdgeFS(t, statSizeHandler(http.StatusOK, "0123456789", "10"))

	// ① 非法路径（含 ..）⇒ 拒绝。
	if _, _, err := fs.OpenReaderAt(ctx, "../escape"); err == nil {
		t.Error("含 .. 的路径必须拒绝")
	}
	// ② Stat 返回 500 ⇒ 报错。
	fs500 := blockEdgeFS(t, statusHandler(http.StatusInternalServerError, "boom"))
	if _, _, err := fs500.OpenReaderAt(ctx, "a.bin"); err == nil {
		t.Error("Stat 500 应报错")
	}
	// ③ Stat 返回 404 ⇒ (nil,nil) ⇒ 报「不存在」。
	fs404 := blockEdgeFS(t, statusHandler(http.StatusNotFound, ""))
	if _, _, err := fs404.OpenReaderAt(ctx, "a.bin"); err == nil || !strings.Contains(err.Error(), "不存在") {
		t.Errorf("Stat 404 应报「不存在」，got %v", err)
	}
}

// TestChunkReaderAt_ReadAtEdges 锁定 ReadAt 的边界：负偏移 / 越界 EOF / 末尾截断 /
// 打开失败 / 响应体短于请求（短读按 EOF 处理，返回实际字节数）。
func TestChunkReaderAt_ReadAtEdges(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fs := blockEdgeFS(t, statSizeHandler(http.StatusOK, "0123456789", "10"))
	ra, _, err := fs.OpenReaderAt(ctx, "a.bin")
	if err != nil {
		t.Fatalf("OpenReaderAt: %v", err)
	}

	// ① 负偏移 ⇒ 报错。
	if _, rerr := ra.ReadAt(make([]byte, 4), -1); rerr == nil {
		t.Error("负偏移应报错")
	}
	// ② 偏移 = 文件大小 ⇒ io.EOF。
	if n, rerr := ra.ReadAt(make([]byte, 4), 10); n != 0 || !errors.Is(rerr, io.EOF) {
		t.Errorf("越界读应 (0,EOF)，got (%d,%v)", n, rerr)
	}
	// ③ buffer 大于剩余字节 ⇒ 截断到剩余长度（读到 2 字节即停）。
	buf := make([]byte, 4)
	n, rerr := ra.ReadAt(buf, 8)
	if rerr != nil || n != 2 || string(buf[:n]) != "89" {
		t.Errorf("末尾截断读取不符合预期: n=%d err=%v buf=%q", n, rerr, buf[:n])
	}
	// ④ 正常整段读。
	full := make([]byte, 10)
	if n, rerr := ra.ReadAt(full, 0); rerr != nil || n != 10 || string(full) != "0123456789" {
		t.Errorf("整段读 = %q / %d / %v", full, n, rerr)
	}

	// ⑤ 打开失败（服务端 500）⇒ 报错。
	fsErr := blockEdgeFS(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/remote/stat") {
			w.Header().Set("X-File-Size", "10")
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, "boom")
	}))
	raErr, _, oerr := fsErr.OpenReaderAt(ctx, "a.bin")
	if oerr != nil {
		t.Fatalf("OpenReaderAt: %v", oerr)
	}
	if _, rerr := raErr.ReadAt(make([]byte, 4), 0); rerr == nil {
		t.Error("区间打开失败应报错")
	}

	// ⑥ 响应体短于请求（服务端只给 2 字节）⇒ 不报错，返回实际读到的字节数。
	fsShort := blockEdgeFS(t, statSizeHandler(http.StatusOK, "01", "10"))
	raShort, _, serr := fsShort.OpenReaderAt(ctx, "a.bin")
	if serr != nil {
		t.Fatalf("OpenReaderAt(short): %v", serr)
	}
	sbuf := make([]byte, 6)
	sn, srerr := raShort.ReadAt(sbuf, 0)
	if srerr != nil {
		t.Errorf("短读不应报错（按 EOF 处理），got %v", srerr)
	}
	if sn != 2 || string(sbuf[:sn]) != "01" {
		t.Errorf("短读应返回实际字节数 2，got n=%d buf=%q", sn, sbuf[:sn])
	}
}

// blockOpenHandler 按路径回预设状态：/remote/block/open 返 code+body，其余 200。
func blockOpenHandler(code int, body string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/remote/block/open") {
			w.WriteHeader(code)
			_, _ = io.WriteString(w, body)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "{}")
	})
}

// TestOpenWriterAt_ErrorBranches 锁定 OpenWriterAt 的四条失败分支。
func TestOpenWriterAt_ErrorBranches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// ① 非法路径。
	okFS := blockEdgeFS(t, blockOpenHandler(http.StatusOK, `{"block_id":"b1"}`))
	if _, _, err := okFS.OpenWriterAt(ctx, "../escape", 4, 0); err == nil {
		t.Error("含 .. 的路径必须拒绝")
	}
	// ② 无写面拨号器 ⇒ ErrWriteNotConfigured（fail-closed，不回落读面）。
	noWrite := newEdgeClient(t, blockOpenHandler(http.StatusOK, `{"block_id":"b1"}`))
	if _, _, err := noWrite.FS(remote.Ref{Node: testNodeA, Volume: testVol}).(blockAccessor).OpenWriterAt(ctx, "a.bin", 4, 0); err == nil {
		t.Error("无写面拨号器必须报错（不得回落读面）")
	}
	// ③ open 非 200。
	fs500 := blockEdgeFS(t, blockOpenHandler(http.StatusInternalServerError, "boom"))
	if _, _, err := fs500.OpenWriterAt(ctx, "a.bin", 4, 0); err == nil || !strings.Contains(err.Error(), "打开") {
		t.Errorf("open 500 应报错，got %v", err)
	}
	// ④ open 返回畸形 JSON。
	fsBad := blockEdgeFS(t, blockOpenHandler(http.StatusOK, "{not-json"))
	if _, _, err := fsBad.OpenWriterAt(ctx, "a.bin", 4, 0); err == nil {
		t.Error("畸形 JSON 应报错")
	}
	// ⑤ open 返回空 block_id。
	fsEmpty := blockEdgeFS(t, blockOpenHandler(http.StatusOK, `{"block_id":""}`))
	if _, _, err := fsEmpty.OpenWriterAt(ctx, "a.bin", 4, 0); err == nil || !strings.Contains(err.Error(), "空 id") {
		t.Errorf("空 block_id 应报错，got %v", err)
	}
}

// TestBlockWriterAt_WriteCloseEdges 锁定块写会话的边界：
// WriteAt 成功后已关闭 ⇒ 报错；非 200 ⇒ 报错；Close 幂等（二次返回 nil）；Close 非 200 ⇒ 报错。
func TestBlockWriterAt_WriteCloseEdges(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// ① 正常会话：写一次成功，Close 成功，二次 Close 返回 nil（幂等），关闭后 WriteAt 报错。
	var writeCode, closeCode int
	okHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/remote/block/open"):
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"block_id":"b1"}`)
		case strings.HasPrefix(r.URL.Path, "/remote/block/write"):
			w.WriteHeader(writeCode)
			_, _ = io.WriteString(w, "w")
		case strings.HasPrefix(r.URL.Path, "/remote/block/close"):
			w.WriteHeader(closeCode)
			_, _ = io.WriteString(w, "c")
		default:
			w.WriteHeader(http.StatusOK)
		}
	})
	writeCode, closeCode = http.StatusOK, http.StatusOK
	fs := blockEdgeFS(t, okHandler)
	w, closer, err := fs.OpenWriterAt(ctx, "a.bin", 4, 0)
	if err != nil {
		t.Fatalf("OpenWriterAt: %v", err)
	}
	if n, werr := w.WriteAt([]byte("ab"), 0); werr != nil || n != 2 {
		t.Fatalf("WriteAt = %d / %v", n, werr)
	}
	if cerr := closer.Close(); cerr != nil {
		t.Fatalf("Close: %v", cerr)
	}
	if cerr2 := closer.Close(); cerr2 != nil {
		t.Errorf("二次 Close 应幂等返回 nil，got %v", cerr2)
	}
	if _, werr := w.WriteAt([]byte("cd"), 2); werr == nil {
		t.Error("会话关闭后 WriteAt 应报错")
	}

	// ② WriteAt 非 200 ⇒ 报错。
	writeCode, closeCode = http.StatusInternalServerError, http.StatusOK
	fs2 := blockEdgeFS(t, okHandler)
	w2, c2, err2 := fs2.OpenWriterAt(ctx, "a.bin", 4, 0)
	if err2 != nil {
		t.Fatalf("OpenWriterAt(2): %v", err2)
	}
	if _, werr := w2.WriteAt([]byte("ab"), 0); werr == nil {
		t.Error("WriteAt 非 200 应报错")
	}
	_ = c2.Close()

	// ③ Close 非 200 ⇒ 报错。
	writeCode, closeCode = http.StatusOK, http.StatusInternalServerError
	fs3 := blockEdgeFS(t, okHandler)
	_, c3, err3 := fs3.OpenWriterAt(ctx, "a.bin", 4, 0)
	if err3 != nil {
		t.Fatalf("OpenWriterAt(3): %v", err3)
	}
	if cerr := c3.Close(); cerr == nil {
		t.Error("Close 非 200 应报错")
	}
}
