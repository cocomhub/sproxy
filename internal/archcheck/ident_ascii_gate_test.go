// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package archcheck

// ident_ascii_gate_test.go 是门禁 **R69**：Go 的**声明标识符**（函数 / 方法 / 类型 /
// 变量 / 常量）必须只用 ASCII，**禁止中文命名**。
//
// 动机（2026-12-03 用户明示「注意函数名中禁止使用中文」）：
// 本仓曾有 40 个中文命名的测试函数（如 `TestBlobReconcileWiring_按rel反查副本并路由`、
// `TestReconcileScanPresets_包装卷翻译到基础卷`）。它造成两类**真实**问题：
//
//  1. **工具链静默漏检**：R66（KDF 档位门禁）的函数名正则是 `[A-Za-z0-9_]+`，
//     中文名函数**整段不被扫描** ⇒ 其中 3 处「secretdata 卷声明缺 algorithm」逃过门禁，
//     直到人工逐文件核对才发现。任何「按标识符名做扫描」的门禁/脚本都会踩同一个坑
//     （`go test -run '^TestFoo$'` 手抄也易错）。
//  2. **可搜索性**：中文标识符无法用英文关键词 grep，跨语言协作与外部工具（编辑器符号
//     索引、CI 日志检索）都退化。
//
// ⇒ 定位：**标识符是机器标识，属代码而非注释**——中文解释写在注释/日志里（那是给人读的），
// 标识符保持 ASCII。
//
// 判据：
//  1. 扫全仓 `*.go`（排除 `.worktrees/`、`build/`、`vendor/`、`node_modules/`、
//     `testdata/`），逐文件找 `^func` / `^type` / `^var` / `^const` 声明，取声明名；
//     含任何非 ASCII 字符且未登记 ⇒ 红。
//  2. 扫描面下限（文件数 ≥ 400）防「目录被排除后空转」。
//  3. 识别面自测（`TestR69_RegexRecognizesDeclForms`）：正则写窄会让门禁对某类声明
//     静默失明，而**判据本身不会红**（树已干净）——必须由自测钉住。

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// identDeclRE 匹配顶层声明行并捕获标识符名：
//
//	func Name(                      —— 普通函数
//	func (r *T) Name(               —— 方法（接收者先吃掉）
//	func Name[T any](               —— 泛型函数
//	type Name ...                   —— 类型
//	var Name ... / const Name ...   —— 变量/常量
//
// 捕获组 1 = 标识符名（`[^(\s\[]+`：遇到 `(`/`[`/空白即止，兼容泛型与参数列表）。
var identDeclRE = regexp.MustCompile(`(?m)^(?:func\s+(?:\([^)]*\)\s+)?|type\s+|var\s+|const\s+)([^(\s\[]+)`)

// identNonASCIIRE 判定标识符含非 ASCII 字符。
var identNonASCIIRE = regexp.MustCompile(`[^\x00-\x7F]`)

// identScanSkipDirs 是扫描时整棵跳过的目录名（构建产物/依赖/独立 worktree）。
var identScanSkipDirs = map[string]bool{
	".git":         true,
	".worktrees":   true,
	"build":        true,
	"vendor":       true,
	"node_modules": true,
	"testdata":     true,
}

// identScanMinFiles 是扫描面下限（防目录被排除后门禁空转）。
const identScanMinFiles = 400

// TestR69_IdentifiersAreASCII 断言 Go 声明标识符只用 ASCII。
func TestR69_IdentifiersAreASCII(t *testing.T) {
	t.Parallel()
	root := moduleRoot(t)
	var violations []string
	files, entries := scanIdentDecls(t, root)
	for _, e := range entries {
		if identNonASCIIRE.MatchString(e.name) {
			violations = append(violations, e.where+" "+e.name)
		}
	}
	if files < identScanMinFiles {
		t.Fatalf("R69：只扫到 %d 个 .go 文件（下限 %d）——扫描面被改窄或目录被排除，门禁失效",
			files, identScanMinFiles)
	}
	if len(violations) > 0 {
		sort.Strings(violations)
		t.Errorf("R69：Go 声明标识符必须只用 ASCII（禁止中文命名），共 %d 处：\n  %s\n"+
			"中文解释请写在**注释/日志/错误信息**里（那是给人读的），标识符是机器标识。\n"+
			"背景：中文函数名会让「按标识符名扫描」的门禁/脚本静默漏检（R66 曾因此漏掉 3 处）。",
			len(violations), strings.Join(violations, "\n  "))
	}
}

// identDecl 是一条声明（用于判据与自测）。
type identDecl struct {
	name  string
	where string
}

// scanIdentDecls 遍历 root 下所有 .go 文件并抽取声明标识符。
func scanIdentDecls(t *testing.T, root string) (files int, out []identDecl) {
	t.Helper()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, werr error) error {
		if werr != nil || d == nil {
			return nil
		}
		if d.IsDir() {
			if path != root && identScanSkipDirs[d.Name()] {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}
		files++
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			t.Fatalf("读取 %s: %v", path, rerr)
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			t.Fatalf("相对化 %s: %v", path, relErr)
		}
		rel = filepath.ToSlash(rel)
		for _, loc := range identDeclRE.FindAllStringSubmatchIndex(string(data), -1) {
			name := string(data[loc[2]:loc[3]])
			// 跳过 Go 关键字误捕（`type (` 分组、`var (` 分组等）。
			if name == "(" || name == ")" {
				continue
			}
			line := 1 + strings.Count(string(data[:loc[0]]), "\n")
			out = append(out, identDecl{name: name, where: rel + ":" + strconv.Itoa(line)})
		}
		return nil
	})
	if err != nil {
		t.Fatalf("遍历 %s: %v", root, err)
	}
	return files, out
}

// TestR69_RegexRecognizesDeclForms 钉住扫描器的**识别面**：正则一旦写窄，某类声明会被
// 静默漏检（门禁依旧全绿——这是本门禁最危险的失效形态，与 R66/R18 同类）。
func TestR69_RegexRecognizesDeclForms(t *testing.T) {
	t.Parallel()
	accepted := map[string]string{
		"func TestFoo(t *testing.T) {":                      "TestFoo",
		"func TestFoo_中文名(t *testing.T) {":                  "TestFoo_中文名",
		"func (s *Suite) methodX(t *testing.T) {":           "methodX",
		"func Generic[T any](v T) T {":                      "Generic",
		"type userVolume struct {":                          "userVolume",
		"var handlerOnce sync.Once":                         "handlerOnce",
		"const maxRetries = 3":                              "maxRetries",
		"func TestReconcileScanPresets_包装卷(t *testing.T) {": "TestReconcileScanPresets_包装卷",
	}
	for line, want := range accepted {
		m := identDeclRE.FindStringSubmatch(line)
		if m == nil || m[1] != want {
			t.Errorf("应识别出 %q 却得到 %v（该声明整段不会被扫描）：%s", want, m, line)
		}
	}
	rejected := []string{
		"// func TestFoo(t *testing.T) {",
		"\tfunc nested(t *testing.T) {", // 缩进的不是顶层声明
		"if x {",
	}
	for _, line := range rejected {
		if identDeclRE.MatchString(line) {
			t.Errorf("不该识别却识别了：%s", line)
		}
	}
}
