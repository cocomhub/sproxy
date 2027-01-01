// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cloudtasks

// archive_atomic_test.go 锁定「归档落盘必须原子提交」（2026-12-03）。
//
// 缺陷：`openArchiveOutput` 用 `O_EXCL` **直接创建最终归档文件**，只有 `succeeded=false` 的
// `defer` 才清理。进程被 SIGKILL / 容器重启时 defer 走不到 ⇒ 最终路径上留下**不完整 tar.gz**
// （用户拿到一个"能打开但内容截断"的归档）。
//
// 修法：写 `<outRel>.part` → 全部收尾成功 → `rename` 为最终名。中断只会留 `.part`（明确半成品）。

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/storage"
)

// archiveTmpSuffix 是归档落盘的工作文件后缀（与最终名同目录）。
const archiveTmpSuffix = ".part"

// TestCreateTarGz_LeavesNoPartialFinalNameOnSourceError 源文件缺失 ⇒ 最终归档名不得出现。
func TestCreateTarGz_LeavesNoPartialFinalNameOnSourceError(t *testing.T) {
	t.Parallel()
	root := openArchiveTestRoot(t)
	if err := root.MkdirAll("out", 0o755); err != nil {
		t.Fatalf("MkdirAll out: %v", err)
	}
	if _, err := createTarGz(root, "missing.bin", "missing.bin", root, "out/x.tar.gz", testArchiveLogger(t)); err == nil {
		t.Fatal("源缺失必须报错")
	}
	assertNoArchiveArtifacts(t, root, "out/x.tar.gz")
}

// TestCreateTarGz_AtomicCommitOnSuccess 成功 ⇒ 只有最终名（无 .part）。
func TestCreateTarGz_AtomicCommitOnSuccess(t *testing.T) {
	t.Parallel()
	root := openArchiveTestRoot(t)
	writeArchiveTestFile(t, root, "src.bin", []byte("hello-archive"))
	if err := root.MkdirAll("out", 0o755); err != nil {
		t.Fatalf("MkdirAll out: %v", err)
	}
	sum, err := createTarGz(root, "src.bin", "src.bin", root, "out/ok.tar.gz", testArchiveLogger(t))
	if err != nil {
		t.Fatalf("归档失败：%v", err)
	}
	if sum == "" {
		t.Fatal("应返回 checksum")
	}
	if _, serr := root.Stat("out/ok.tar.gz"); serr != nil {
		t.Fatalf("最终归档必须存在：%v", serr)
	}
	assertNoArchivePartFiles(t, root, "out/ok.tar.gz")
	// 内容可解（tar.gz 完整）
	rf, rerr := root.OpenFile("out/ok.tar.gz", os.O_RDONLY, 0)
	if rerr != nil {
		t.Fatalf("读归档：%v", rerr)
	}
	data, _ := io.ReadAll(rf)
	_ = rf.Close()
	if !isValidTarGz(t, data) {
		t.Fatal("归档必须能被 gzip+tar 完整解析（证明尾块已收尾）")
	}
}

// TestCreateTarGz_PartNameNotVisibleAsFinal 模拟中断：手工留 .part ⇒ 最终名不存在（不冒充成品）。
func TestCreateTarGz_PartNameNotVisibleAsFinal(t *testing.T) {
	t.Parallel()
	root := openArchiveTestRoot(t)
	writeArchiveTestFile(t, root, "out/broken.tar.gz"+archiveTmpSuffix, []byte("half"))
	if _, serr := root.Stat("out/broken.tar.gz"); !os.IsNotExist(serr) {
		t.Fatalf("只有 .part 时最终名不得存在，实际 %v", serr)
	}
}

// ---- 测试辅助 ----

func openArchiveTestRoot(t *testing.T) *storage.Root {
	t.Helper()
	return openTestRoot(t) // 复用既有 helper（含 t.Cleanup 关 root，避免 Windows 句柄占用）
}

func writeArchiveTestFile(t *testing.T, root *storage.Root, rel string, data []byte) {
	t.Helper()
	if err := root.MkdirAll(filepath.Dir(rel), 0o755); err != nil && filepath.Dir(rel) != "." {
		t.Fatalf("MkdirAll: %v", err)
	}
	f, err := root.OpenFile(rel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		t.Fatalf("OpenFile %s: %v", rel, err)
	}
	if _, werr := f.Write(data); werr != nil {
		_ = f.Close()
		t.Fatalf("Write %s: %v", rel, werr)
	}
	if cerr := f.Close(); cerr != nil {
		t.Fatalf("Close %s: %v", rel, cerr)
	}
}

func assertNoArchiveArtifacts(t *testing.T, root *storage.Root, rel string) {
	t.Helper()
	if _, err := root.Stat(rel); !os.IsNotExist(err) {
		t.Fatalf("失败后最终归档不得存在：%v", err)
	}
	assertNoArchivePartFiles(t, root, rel)
}

// assertNoArchivePartFiles 检查该归档名对应的任意工作文件（<rel>.part.*）均不存在。
func assertNoArchivePartFiles(t *testing.T, root *storage.Root, rel string) {
	t.Helper()
	entries, err := root.ReadDir(filepath.ToSlash(filepath.Dir(rel)))
	if err != nil {
		if os.IsNotExist(err) {
			return
		}
		t.Fatalf("ReadDir %s: %v", filepath.Dir(rel), err)
	}
	prefix := filepath.Base(rel) + archiveTmpSuffix
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), prefix) {
			t.Fatalf("工作文件未清理: %s", e.Name())
		}
	}
}

func isValidTarGz(t *testing.T, data []byte) bool {
	t.Helper()
	gr, gerr := gzip.NewReader(bytes.NewReader(data))
	if gerr != nil {
		return false
	}
	tr := tar.NewReader(gr)
	for {
		if _, err := tr.Next(); err != nil {
			return err == io.EOF
		}
	}
}

func testArchiveLogger(t *testing.T) *slog.Logger {
	t.Helper()
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// TestOpenArchiveOutput_WritesPartialNotFinal 锁定**核心不变量**：
// 归档写入的目标必须是 `<outRel>.part`，**最终名在 rename 之前不得存在**。
//
// 这是「SIGKILL 残留不完整归档」的直接防线：defer 里的清理在 SIGKILL 时走不到，
// 唯一能保证的是「最终名只在成功后由 rename 产生」。
func TestOpenArchiveOutput_WritesPartialNotFinal(t *testing.T) {
	t.Parallel()
	root := openArchiveTestRoot(t)
	if err := root.MkdirAll("out", 0o755); err != nil {
		t.Fatalf("MkdirAll out: %v", err)
	}
	w, partRel, created, err := openArchiveOutput(root, "out/a.tar.gz")
	if err != nil || !created {
		t.Fatalf("openArchiveOutput: created=%v err=%v", created, err)
	}
	if _, serr := root.Stat("out/a.tar.gz"); !os.IsNotExist(serr) {
		t.Fatalf("写入期间**最终名不得存在**（SIGKILL 会留下半成品）；实际 %v", serr)
	}
	if !strings.HasPrefix(partRel, "out/a.tar.gz"+archiveTmpSuffix+".") {
		t.Fatalf("工作文件必须是 <rel>.part.<unique>，got %q", partRel)
	}
	if _, serr := root.Stat(partRel); serr != nil {
		t.Fatalf("写入必须落在本请求工作文件：%v", serr)
	}
	if cerr := w.Close(); cerr != nil { // Windows：必须关闭句柄，否则测试清理失败
		t.Fatalf("Close: %v", cerr)
	}
}

// TestOpenArchiveOutput_PartExistsMeansNotCommitted 已有 `.part` 残留（上次被 SIGKILL）⇒
// 允许覆盖并继续（半成品不是成品，不应触发 errArchiveExists）。
func TestOpenArchiveOutput_PartExistsMeansNotCommitted(t *testing.T) {
	t.Parallel()
	root := openArchiveTestRoot(t)
	if err := root.MkdirAll("out", 0o755); err != nil {
		t.Fatalf("MkdirAll out: %v", err)
	}
	writeArchiveTestFile(t, root, "out/b.tar.gz"+archiveTmpSuffix, []byte("stale-half"))
	w, partRel, created, err := openArchiveOutput(root, "out/b.tar.gz")
	if err != nil {
		t.Fatalf("陈旧 .part 不应阻止重新归档：%v", err)
	}
	if !created {
		t.Fatal("陈旧 .part 应被视为未完成 ⇒ created=true")
	}
	if partRel == "out/b.tar.gz"+archiveTmpSuffix {
		t.Fatalf("不得复用固定 .part 路径")
	}
	_ = w.Close()
}

// TestOpenArchiveOutput_ExistingFinalRejected 最终名已存在 ⇒ errArchiveExists（保持 O_EXCL 语义）。
func TestOpenArchiveOutput_ExistingFinalRejected(t *testing.T) {
	t.Parallel()
	root := openArchiveTestRoot(t)
	if err := root.MkdirAll("out", 0o755); err != nil {
		t.Fatalf("MkdirAll out: %v", err)
	}
	writeArchiveTestFile(t, root, "out/c.tar.gz", []byte("existing"))
	_, _, created, err := openArchiveOutput(root, "out/c.tar.gz")
	if err != nil {
		t.Fatalf("应返回 (nil,false,nil) 表示已存在：%v", err)
	}
	if created {
		t.Fatal("最终名已存在 ⇒ created 必须为 false（调用方映射 409）")
	}
}
