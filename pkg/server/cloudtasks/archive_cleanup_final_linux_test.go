// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package cloudtasks

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/cloud"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/testutil"
)

// TestArchiveBatch_FailureDoesNotDeleteConcurrentFinal 锁定归档失败清理的边界：
// 失败路径只应清理本请求的工作文件（part），绝不能删除最终归档名——最终名可能由
// 并发请求刚提交。这里用 FIFO 把首个源文件的读取卡在「part 已创建、最终名尚未写入」
// 的窗口，期间创建最终名，再让打包因第二个源文件超限失败，断言既有最终名仍保留。
func TestArchiveBatch_FailureDoesNotDeleteConcurrentFinal(t *testing.T) {
	t.Parallel()
	root, err := storage.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	tnt, err := storage.OpenTenant(root, "alice")
	if err != nil {
		t.Fatalf("OpenTenant: %v", err)
	}
	t.Cleanup(func() { _ = tnt.Root().Close() })
	rt := tnt.Root()
	if merr := rt.MkdirAll("cloud/t1", 0o755); merr != nil {
		t.Fatalf("mkdir t1: %v", merr)
	}
	if merr := rt.MkdirAll("cloud/t2", 0o755); merr != nil {
		t.Fatalf("mkdir t2: %v", merr)
	}
	fifoAbs, ok := rt.Abs("cloud/t1/block.fifo")
	if !ok {
		t.Fatal("Abs fifo failed")
	}
	if ferr := syscall.Mkfifo(filepath.FromSlash(fifoAbs), 0o600); ferr != nil {
		t.Fatalf("Mkfifo: %v", ferr)
	}
	// 第二个源文件超过单文件归档限制（100MiB）⇒ 打包第一项之后必然失败。
	big, err := rt.OpenFile("cloud/t2/big.bin", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		t.Fatalf("create big: %v", err)
	}
	if terr := big.Truncate(101 << 20); terr != nil {
		_ = big.Close()
		t.Fatalf("truncate big: %v", terr)
	}
	if cerr := big.Close(); cerr != nil {
		t.Fatalf("close big: %v", cerr)
	}
	tasks := &stubTasks{tasks: map[string]*cloud.CloudTask{
		"t1": {ID: "t1", Owner: "alice", Filename: "block.fifo", Status: "completed"},
		"t2": {ID: "t2", Owner: "alice", Filename: "big.bin", Status: "completed"},
	}}
	svc := New(Deps{
		Tasks:   tasks,
		Tenants: perOwnerTenants{"alice": tnt},
		Quota:   &stubArchiveQuota{},
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/cloud/archive",
		strings.NewReader(`{"task_ids":["t1","t2"],"archive_name":"batch.tar.gz"}`))
	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.ArchiveBatch(rec, req, "alice")
	}()
	// 打开 FIFO 写端会在 B 打开读端（AddFileToTar 已进入首项读取）时返回：此刻 part
	// 已创建，而最终名尚未由 B 产生。
	wf, ferr := os.OpenFile(filepath.FromSlash(fifoAbs), os.O_WRONLY, 0)
	if ferr != nil {
		t.Fatalf("open fifo writer: %v", ferr)
	}
	t.Cleanup(func() { _ = wf.Close() })
	finalRel := "archive/batch.tar.gz"
	const existing = "existing-final-content"
	w, werr := rt.OpenFile(finalRel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if werr != nil {
		t.Fatalf("create existing final: %v", werr)
	}
	if _, werr := w.Write([]byte(existing)); werr != nil {
		_ = w.Close()
		t.Fatalf("write existing final: %v", werr)
	}
	if cerr := w.Close(); cerr != nil {
		t.Fatalf("close existing final: %v", cerr)
	}
	// 放行首个源文件读取（EOF），B 随后在第二项失败并进入清理。
	if cerr := wf.Close(); cerr != nil {
		t.Fatalf("close fifo writer: %v", cerr)
	}
	select {
	case <-done:
	case <-time.After(testutil.ScaleTimeout(10 * time.Second)):
		t.Fatal("ArchiveBatch 未在超时内结束")
	}
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("打包应失败 500，得到 %d body=%s", rec.Code, rec.Body.String())
	}
	rc, oerr := rt.Open(finalRel)
	if oerr != nil {
		t.Fatalf("失败清理误删并发提交的最终归档: %v", oerr)
	}
	defer func() { _ = rc.Close() }()
	got, rerr := io.ReadAll(rc)
	if rerr != nil {
		t.Fatalf("read final: %v", rerr)
	}
	if string(got) != existing {
		t.Fatalf("最终归档内容被改写: %q", string(got))
	}
}
