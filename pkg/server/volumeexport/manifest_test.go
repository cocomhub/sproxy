// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumeexport

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"testing"
)

// buildTar 构造 tar 流（name → content）。manifest 用固定名 "manifest.json"。
func buildTar(t *testing.T, files map[string]string) *tar.Reader {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatalf("WriteHeader(%s): %v", name, err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatalf("Write(%s): %v", name, err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar Close: %v", err)
	}
	return tar.NewReader(&buf)
}

// TestCollectImportEntries_SplitsManifestAndFiles 锁定导入流切分：
// manifest 单独取出、普通条目进 pending、目录/非普通文件跳过。
func TestCollectImportEntries_SplitsManifestAndFiles(t *testing.T) {
	t.Parallel()
	tr := buildTar(t, map[string]string{
		"manifest.json": `{"volume":"main","files":[]}`,
		"user/a.txt":    "alpha",
		"user/b.txt":    "beta",
	})
	dir := t.TempDir()
	raw, pending, errs, merr := collectImportEntries(tr, dir)
	if merr != nil {
		t.Fatalf("不应有 manifest 读取错误: %v", merr)
	}
	if len(errs) != 0 {
		t.Fatalf("不应有扫描错误: %v", errs)
	}
	if len(raw) == 0 {
		t.Fatal("manifest 原始字节应被取出")
	}
	if len(pending) != 2 {
		t.Fatalf("应有 2 个待导入条目，得到 %d", len(pending))
	}
	// 内容必须落到 spool 目录临时文件（内存不驻留整批条目），且大小/内容可回读。
	for _, p := range pending {
		if p.blob.path == "" || p.blob.size == 0 {
			t.Fatalf("%s 应 spool 到临时文件: %+v", p.name, p.blob)
		}
		if !strings.HasPrefix(p.blob.path, dir) {
			t.Fatalf("spool 文件应位于传入目录: %q", p.blob.path)
		}
		got, err := os.ReadFile(p.blob.path)
		if err != nil || int64(len(got)) != p.blob.size {
			t.Fatalf("spool 内容读取失败: got=%q err=%v", got, err)
		}
	}
}

// TestParseImportManifest 锁定 manifest 解析的三态：缺失 / 合法 / 畸形。
func TestParseImportManifest(t *testing.T) {
	t.Parallel()
	if _, have, err := parseImportManifest(nil); have || err != nil {
		t.Fatalf("缺失应为 (_,false,nil)，得到 have=%v err=%v", have, err)
	}
	mf, have, err := parseImportManifest([]byte(`{"volume":"v1","files":[{"path":"user/a.txt","size":5,"checksum":"abc"}]}`))
	if !have || err != nil {
		t.Fatalf("合法 manifest 应解析成功: have=%v err=%v", have, err)
	}
	if mf.Volume != "v1" || len(mf.Files) != 1 {
		t.Fatalf("解析结果不符: %+v", mf)
	}
	if _, _, err := parseImportManifest([]byte("{not json")); err == nil {
		t.Fatal("畸形 manifest 必须报错（不得静默当空）")
	}
	// JSON `null` 是合法 JSON 但不是 manifest 对象：旧实现 Unmarshal 成零值 Manifest
	// 且 err=nil ⇒ 被当「有清单」（空映射）而跳过全部 checksum/size 校验。
	if _, _, err := parseImportManifest([]byte(" null ")); err == nil {
		t.Fatal("manifest=null 必须报错（不得当成空清单/无校验导入）")
	}
}

// TestManifestIndex 锁定索引形状：path → checksum / size。
func TestManifestIndex(t *testing.T) {
	t.Parallel()
	cs, sz := manifestIndex(Manifest{Files: []ManifestEntry{
		{Path: "user/a.txt", Size: 5, Checksum: "aa"},
		{Path: "user/b.txt", Size: 7, Checksum: "bb"},
	}})
	if cs["user/a.txt"] != "aa" || sz["user/b.txt"] != 7 {
		t.Fatalf("索引不符: cs=%v sz=%v", cs, sz)
	}
}

// TestManifestMismatch 锁定「有 manifest 时校验、无 manifest 时放行」的判据。
func TestManifestMismatch(t *testing.T) {
	t.Parallel()
	content := []byte("alpha")
	sum := sha256.Sum256(content)
	hexSum := hex.EncodeToString(sum[:])

	// 无 manifest ⇒ 不判定（false）。
	if bad, err := manifestMismatch("user/a.txt", content, false, nil); bad || err != nil {
		t.Fatalf("无 manifest 应放行: bad=%v err=%v", bad, err)
	}
	// 有 manifest 且一致 ⇒ 放行。
	if bad, err := manifestMismatch("user/a.txt", content, true, map[string]string{"user/a.txt": hexSum}); bad || err != nil {
		t.Fatalf("摘要一致应放行: bad=%v err=%v", bad, err)
	}
	// 有 manifest 且不一致 ⇒ 判定为 mismatch。
	other := sha256.Sum256([]byte("different"))
	if bad, _ := manifestMismatch("user/a.txt", content, true, map[string]string{"user/a.txt": hex.EncodeToString(other[:])}); !bad {
		t.Fatal("摘要不一致必须判定 mismatch")
	}
	// manifest 里没有该条目 / 该条目 checksum 为空 ⇒ **放行**（宽松语义）：
	// 判定只在「manifest 显式记录了摘要」时生效，避免旧 manifest 覆盖新条目时误拒。
	if bad, _ := manifestMismatch("user/a.txt", content, true, map[string]string{}); bad {
		t.Fatal("manifest 缺条目时应放行（宽松语义）")
	}
	if bad, _ := manifestMismatch("user/a.txt", content, true, map[string]string{"user/a.txt": ""}); bad {
		t.Fatal("manifest 条目 checksum 为空时应放行")
	}
}

// TestSafeManifestName_NoPathSeparator 锁定净化结果不含路径分隔符（防 tar 穿越）。
func TestSafeManifestName_NoPathSeparator(t *testing.T) {
	t.Parallel()
	for _, in := range []string{"../../etc/passwd", "user/../x", "a/../b", ""} {
		got := SafeManifestName(in)
		if bytes.ContainsAny([]byte(got), "/\\") {
			t.Fatalf("SafeManifestName(%q)=%q 仍含分隔符", in, got)
		}
	}
}

var _ = errors.Is

// TestSpoolImportEntry 锁定导入条目的磁盘暂存语义：正常内容落盘回读一致；
// 超 1 GiB 上限直接拒绝且不创建临时文件；短读（tar 截断）失败并清理残文件。
func TestSpoolImportEntry(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	blob, err := spoolImportEntry(strings.NewReader("alpha"), 5, dir)
	if err != nil {
		t.Fatalf("正常 spool 失败: %v", err)
	}
	got, rerr := os.ReadFile(blob.path)
	if rerr != nil || string(got) != "alpha" || blob.size != 5 {
		t.Fatalf("spool 内容不符: got=%q size=%d err=%v", got, blob.size, rerr)
	}

	before, _ := os.ReadDir(dir)
	if _, err := spoolImportEntry(strings.NewReader(""), maxImportEntryBytes+1, dir); err == nil || !strings.Contains(err.Error(), "超过") {
		t.Fatalf("超限条目应拒绝并说明原因，得到 %v", err)
	}
	if _, err := spoolImportEntry(strings.NewReader("ab"), 5, dir); err == nil {
		t.Fatal("短读应失败")
	}
	after, _ := os.ReadDir(dir)
	if len(after) != len(before) {
		t.Fatalf("拒绝/失败不得遗留临时文件: before=%d after=%d", len(before), len(after))
	}
}
