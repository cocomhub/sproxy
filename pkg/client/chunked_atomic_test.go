// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package client

// chunked_atomic_test.go 锁定「分块下载必须原子提交」（2026-12-03）。
//
// 缺陷：分块下载直接写**最终路径**并 `Truncate(fileSize)` 预分配 ⇒ 进程被 SIGKILL /
// 容器重启 / 超时杀掉时，最终路径上留下**大小完全正确、内容含零洞**的半成品：
//   - `os.Remove` 只在 ctx 取消的 `defer` 里，SIGKILL 走不到；
//   - 用户/脚本看到「文件在、大小对」⇒ 直接使用 ⇒ **静默使用损坏数据**。
//
// 修复：写 `<output>.part`，**全部块成功 + 完整性校验通过**后才 `os.Rename` 为最终名。
// ⇒ `.part` 明确表示半成品；最终名只有「已校验成品」。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
)

// atomicTestServer 是极简分块下载服务端：HEAD 给 size/checksum，GET /download/chunk 给块。
type atomicTestServer struct {
	content []byte
	// failChunk 非负时该块返回 500（模拟网络/服务端故障）。
	failChunk int
	mu        sync.Mutex
	hits      map[int]int
}

func (s *atomicTestServer) checksum() string {
	sum := sha256.Sum256(s.content)
	return hex.EncodeToString(sum[:])
}

func (s *atomicTestServer) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/files/stat", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-File-Size", strconv.Itoa(len(s.content)))
		w.Header().Set("X-File-Checksum", s.checksum())
		w.Header().Set("X-File-MTime", "0")
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/download/chunk", func(w http.ResponseWriter, r *http.Request) {
		off, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		ln, _ := strconv.Atoi(r.URL.Query().Get("length"))
		idx := off / max(ln, 1)
		s.mu.Lock()
		s.hits[idx]++
		s.mu.Unlock()
		if s.failChunk == idx {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		end := min(off+ln, len(s.content))
		if off >= len(s.content) {
			http.Error(w, "range", http.StatusRequestedRangeNotSatisfiable)
			return
		}
		_, _ = w.Write(s.content[off:end])
	})
	return mux
}

func newAtomicServer(t *testing.T, content []byte) (*atomicTestServer, *FileClient) {
	t.Helper()
	srv := &atomicTestServer{content: content, failChunk: -1, hits: map[int]int{}}
	hs := httptest.NewServer(srv.handler())
	t.Cleanup(hs.Close)
	c := NewFileClient(hs.URL)
	return srv, c
}

func testContent(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*7 + 3)
	}
	return b
}

// TestChunkedDownload_AtomicCommit 正常路径：最终文件存在、内容正确、`.part` 与 sidecar 消失。
func TestChunkedDownload_AtomicCommit(t *testing.T) {
	t.Parallel()
	content := testContent(3 << 20)
	srv, c := newAtomicServer(t, content)
	out := filepath.Join(t.TempDir(), "out.bin")
	if err := c.ChunkedDownload(context.Background(), "out.bin", out,
		WithChunkedChunkSize(1<<20), WithChunkedConcurrency(2), WithChunkedResume(true)); err != nil {
		t.Fatalf("下载失败：%v", err)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("读最终文件：%v", err)
	}
	if string(got) != string(content) {
		t.Fatalf("内容不符：got %d 字节，want %d", len(got), len(content))
	}
	sum := sha256.Sum256(got)
	if hex.EncodeToString(sum[:]) != srv.checksum() {
		t.Fatal("最终文件 sha256 与源不一致")
	}
	if _, err := os.Stat(out + downloadPartialSuffix); !os.IsNotExist(err) {
		t.Fatalf("成功后 .part 必须消失，实际 %v", err)
	}
	if _, err := os.Stat(downloadResumePath(out + downloadPartialSuffix)); !os.IsNotExist(err) {
		t.Fatalf("成功后 sidecar 必须消失，实际 %v", err)
	}
}

// TestChunkedDownload_InterruptedLeavesNoFinalName 锁定**核心不变量**：
// 下载中断（块永久失败）⇒ **最终名不得出现**（只有 `.part` 半成品）。
//
// 这是「中间态冒充成品」的直接防线：只要最终名不存在，任何"看文件/看大小"的下游都不会误用。
func TestChunkedDownload_InterruptedLeavesNoFinalName(t *testing.T) {
	t.Parallel()
	content := testContent(4 << 20)
	srv, c := newAtomicServer(t, content)
	srv.failChunk = 2 // 让第 3 块永久失败（重试耗尽）
	out := filepath.Join(t.TempDir(), "out.bin")
	err := c.ChunkedDownload(context.Background(), "out.bin", out,
		WithChunkedChunkSize(1<<20), WithChunkedConcurrency(2))
	t.Logf("下载返回 err=%v；服务端 hits=%v", err, srv.hitSnapshot())
	if err == nil {
		t.Fatal("存在永久失败块 ⇒ 必须报错")
	}
	if _, serr := os.Stat(out); !os.IsNotExist(serr) {
		t.Fatalf("中断后**最终名不得存在**（否则大小正确、内容含洞 ⇒ 静默损坏）；实际 %v", serr)
	}
}

// TestChunkedDownload_ResumeReusesPartial 续传必须复用 `.part` 已完成块（不重下）。
func TestChunkedDownload_ResumeReusesPartial(t *testing.T) {
	t.Parallel()
	content := testContent(4 << 20)
	srv, c := newAtomicServer(t, content)
	srv.failChunk = 3
	out := filepath.Join(t.TempDir(), "out.bin")
	opts := []ChunkedOption{WithChunkedChunkSize(1 << 20), WithChunkedConcurrency(1), WithChunkedResume(true)}
	if err := c.ChunkedDownload(context.Background(), "out.bin", out, opts...); err == nil {
		t.Fatal("首次（有失败块）应报错")
	}
	if _, err := os.Stat(out + downloadPartialSuffix); err != nil {
		t.Fatalf("续传模式失败后应保留 .part：%v", err)
	}
	firstHits := srv.totalHits()
	if firstHits == 0 {
		t.Fatal("首轮应有失败块请求")
	}
	srv.mu.Lock()
	srv.failChunk = -1
	srv.hits = map[int]int{}
	srv.mu.Unlock()

	if err := c.ChunkedDownload(context.Background(), "out.bin", out, opts...); err != nil {
		t.Fatalf("续传应成功：%v", err)
	}
	got, _ := os.ReadFile(out)
	if string(got) != string(content) {
		t.Fatal("续传后内容不符")
	}
	// **强断言**：续传必须真正复用位图 ⇒ 第二轮只补缺失的那 1 块
	// （弱断言 `h < firstHits` 抓不到「sidecar 绑错路径 ⇒ 位图丢失 ⇒ 全量重下」的退化）。
	if h := srv.totalHits(); h > 1 {
		t.Fatalf("续传应只补缺失块（第二轮 hits=%d，期望 1）——位图未复用说明 sidecar 绑错了路径", h)
	}
}

// TestChunkedDownload_ChecksumMismatchLeavesNoFinalName 校验失败 ⇒ 最终名不得出现。
func TestChunkedDownload_ChecksumMismatchLeavesNoFinalName(t *testing.T) {
	t.Parallel()
	content := testContent(2 << 20)
	srv, c := newAtomicServer(t, content)
	// 让服务端声明一个**错误**的 checksum ⇒ 收尾校验必失败
	srv.content = append([]byte(nil), content...)
	badSrv := &badChecksumServer{srv: srv}
	hs := httptest.NewServer(badSrv)
	t.Cleanup(hs.Close)
	c2 := NewFileClient(hs.URL)
	out := filepath.Join(t.TempDir(), "out.bin")
	if err := c2.ChunkedDownload(context.Background(), "out.bin", out,
		WithChunkedChunkSize(1<<20), WithChunkedConcurrency(1)); err == nil {
		t.Fatal("checksum 不符 ⇒ 必须报错")
	}
	if _, serr := os.Stat(out); !os.IsNotExist(serr) {
		t.Fatalf("校验失败后**最终名不得存在**；实际 %v", serr)
	}
	_ = c
}

// badChecksumServer 把 stat 的 checksum 改成全 0（内容本身正确）。
type badChecksumServer struct{ srv *atomicTestServer }

func (b *badChecksumServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/api/files/stat" {
		w.Header().Set("X-File-Size", strconv.Itoa(len(b.srv.content)))
		w.Header().Set("X-File-Checksum", "0000000000000000000000000000000000000000000000000000000000000000")
		w.Header().Set("X-File-MTime", "0")
		w.WriteHeader(http.StatusOK)
		return
	}
	b.srv.handler().ServeHTTP(w, r)
}

func (s *atomicTestServer) hitSnapshot() map[int]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[int]int, len(s.hits))
	maps.Copy(out, s.hits)
	return out
}

func (s *atomicTestServer) totalHits() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, v := range s.hits {
		n += v
	}
	return n
}
