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

// metaTokenRe 匹配「该 uploadBlob 调用与 meta blob 有关」的行内特征（变量命名线索）。
var metaTokenRe = regexp.MustCompile(`metaName|metaPath|MetaPath|metaBlob|MetaBlob`)

// metaProducingRe 匹配**函数体内**「产出目录/文件 meta 字节」的调用（结构线索）。
//
// 为什么需要它（2026-12-04 实证缺陷）：只靠变量名启发式**可被命名绕过**——
// `rename_move.go` 的 `createContainerLocked` 写的是 dir meta（`EncryptMetaJSON` +
// `dirMetaNameFor`），但变量名叫 `blob` ⇒ 行内正则匹配不到 ⇒ 既未登记、也没有任何
// `Verify*` 兜底，收敛后变成「延迟且永不校验」的静默窗口。
// ⇒ 判定升级为**函数级**：函数体内出现 meta 产出调用 **且** 调用了 `uploadBlob` 即须登记。
var metaProducingRe = regexp.MustCompile(`EncryptMetaJSON|encryptMetaBlob|dirMetaNameFor`)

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
		for _, blk := range sourceFuncBlocks(lines) {
			if !blk.hasUploadBlob {
				continue
			}
			// 两条判据任一成立即视为 meta 直传点：行内命名线索 / 函数体内的 meta 产出调用。
			if !blk.metaLine && !blk.metaProducing {
				continue
			}
			key := "pkg/volume/secretdata/" + e.Name() + " " + blk.name
			if _, ok := registered[key]; !ok {
				unregistered = append(unregistered, key+"（行: "+strings.TrimSpace(blk.firstUploadLine)+"）")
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

// funcBlock 是「一个函数的扫描聚合」（函数级判据的载体）。
type funcBlock struct {
	name            string
	hasUploadBlob   bool   // 函数体内是否调用了 uploadBlob
	metaLine        bool   // uploadBlob 调用行是否含 meta 命名线索
	metaProducing   bool   // 函数体内是否产出 meta 字节（EncryptMetaJSON 等）
	firstUploadLine string // 首个 uploadBlob 调用行（报错定位用）
}

// sourceFuncBlocks 把源码切成函数块并聚合判据（R68 的函数级扫描）。
func sourceFuncBlocks(lines []string) []funcBlock {
	var out []funcBlock
	cur := funcBlock{}
	flush := func() {
		if cur.name != "" {
			out = append(out, cur)
		}
	}
	for _, ln := range lines {
		if m := funcDeclRe.FindStringSubmatch(ln); m != nil {
			flush()
			cur = funcBlock{name: m[1]}
			continue
		}
		if metaProducingRe.MatchString(ln) {
			cur.metaProducing = true
		}
		if uploadBlobCallRe.MatchString(ln) {
			cur.hasUploadBlob = true
			if cur.firstUploadLine == "" {
				cur.firstUploadLine = ln
			}
			if metaTokenRe.MatchString(ln) {
				cur.metaLine = true
			}
		}
	}
	flush()
	return out
}
