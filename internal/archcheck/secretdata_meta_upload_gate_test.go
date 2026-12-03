// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package archcheck

// secretdata_meta_upload_gate_test.go（R68）防止「meta blob 上传能力再次分叉」。
//
// 教训（2026-12-04）：`secretdata` 有两条上传路径——`uploadBlob`（内存直传）与
// `uploadBlobStagedDeferred`（暂存 + DeferVerify）。两者**语义不同**：百度卷远端可见性
// 延迟 5–10 分钟 ⇒ 只有后者能避免「即时 ETag 复核必然失败 ⇒ 3 次重试 ⇒ 500」。
// 打标路径（`UpdateMetaExtra`）曾误用前者，导致 tags 永远写不进卷原生 meta。
//
// 门禁：**任何 meta blob 的直传点必须在本表登记并写明理由**；新增未登记 ⇒ 红灯。

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// metaUploadRegistry 是 R68 的登记文件（相对仓库根）。
const metaUploadRegistry = "internal/archcheck/secretdata_meta_upload.tsv"

// metaTokenRe 匹配「该 uploadBlob 调用与 meta blob 有关」的行内特征。
var metaTokenRe = regexp.MustCompile(`metaName|metaPath|MetaPath|metaBlob|MetaBlob`)

// uploadBlobCallRe 匹配对 uploadBlob 的调用（不含定义与 defer/注释）。
var uploadBlobCallRe = regexp.MustCompile(`\.uploadBlob\(`)

// TestSecretdataMetaUpload_Registered 断言 secretdata 包内所有 meta 直传点都已登记。
func TestSecretdataMetaUpload_Registered(t *testing.T) {
	t.Parallel()
	root := repoRootFor(t)
	dir := filepath.Join(root, "pkg", "volume", "secretdata")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("读 secretdata 目录: %v", err)
	}
	registered := loadMetaUploadRegistry(t, filepath.Join(root, metaUploadRegistry))

	scanned := 0
	var unregistered []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		scanned++
		lines := readSourceLines(t, filepath.Join(dir, e.Name()))
		fn := ""
		for _, ln := range lines {
			if m := funcDeclRe.FindStringSubmatch(ln); m != nil {
				fn = m[1]
			}
			if !uploadBlobCallRe.MatchString(ln) || !metaTokenRe.MatchString(ln) {
				continue
			}
			key := "pkg/volume/secretdata/" + e.Name() + " " + fn
			if _, ok := registered[key]; !ok {
				unregistered = append(unregistered, key+"（行: "+strings.TrimSpace(ln)+"）")
			}
		}
	}
	// 覆盖探针：扫描面被改窄（文件数异常少）⇒ 红，防止门禁“空转”。
	if scanned < 20 {
		t.Fatalf("扫描面异常：只扫到 %d 个 secretdata 源文件（应 >= 20）", scanned)
	}
	if len(unregistered) > 0 {
		t.Fatalf("发现未登记的 meta 直传点（须改用 uploadBlobStagedDeferred，或登记 %s 并写明理由）:\n%s",
			metaUploadRegistry, strings.Join(unregistered, "\n"))
	}
}

// readSourceLines 读取文件全部行（归一 CRLF）。
func readSourceLines(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
}

// loadMetaUploadRegistry 解析登记表（`#` 开头/空行为注释）。
func loadMetaUploadRegistry(t *testing.T, path string) map[string]struct{} {
	t.Helper()
	out := map[string]struct{}{}
	for _, ln := range readSourceLines(t, path) {
		trimmed := strings.TrimSpace(ln)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		fields := strings.Fields(trimmed)
		if len(fields) < 3 {
			t.Fatalf("%s 行格式应为 `<文件> <函数> <理由>`: %q", metaUploadRegistry, ln)
		}
		out[fields[0]+" "+fields[1]] = struct{}{}
	}
	return out
}

// funcDeclRe 匹配函数声明（用于记录当前所在函数名）。
var funcDeclRe = regexp.MustCompile(`^func (?:\([^)]*\) )?(\w+)`)
