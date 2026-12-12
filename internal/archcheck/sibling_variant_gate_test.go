// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package archcheck

// sibling_variant_gate_test.go（R81）是**同族变体棘轮**：装配根里
// 「`func (h *Handlers) XxxFor<Domain>(` 且函数体 ≤3 行、只做转发/类型转换」的方法数
// **只减不增**（当前基线 0）。
//
// 为什么需要它（判据 43，2026-12-11 实证）：Phase 1–3 下放 32 个域包后，继续拆包的
// 边际成本没有下降 —— 根因是「解析入口只有一个、且挂在 God object 上」，于是每下放一个域
// 就要在装配根补一个**只差签名**的适配器。实测同一条解析被复制成 4 份：
//
//	locateOwnerFile             （真身）
//	locateOwnerFileForFiles     （纯类型转换）
//	locateOwnerFileForVerify    （纯字段拆包）
//	locateOwnerFileForVersioning（**逐字委托** ForVerify）
//
// 这种变体不会让功能出错，只会让**下一次拆包变贵**，所以没有任何既有门禁能发现它。
// 本门禁把「数量」变成可观测的棘轮：一旦有人（或 AI）再写一个 `XxxFor<Domain>` 薄转发，
// CI 立刻红，并指向正确的姿势（先把能力收敛到 pkg/ 的唯一实现，再让域包注入**一个**能力）。
//
// 判据（与判据 43 逐字一致）：
//   - 名字形如 `XxxFor<Domain>`（`For` 后首字母大写）；
//   - 函数体**有效行**（去空行与纯注释行）≤ 3；
//   - 函数体内**不出现** `http.`/`w http.ResponseWriter`（排除 HTTP handler 适配器，
//     那类方法有真实装配语义）。

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const (
	siblingVariantTSV = "sibling_variants.tsv"
	// siblingVariantBodyMaxLines 是「薄转发」的函数体上限（有效行）。
	siblingVariantBodyMaxLines = 3
)

// siblingVariantName 匹配 `XxxFor<Domain>` 形式的装配根方法名。
var siblingVariantName = regexp.MustCompile(`^\w+For[A-Z]\w*$`)

// siblingVariantSite 是一个命中点。
type siblingVariantSite struct {
	file string
	name string
}

// TestSiblingVariantRatchet 校验装配根的同族变体数不超过棘轮基线。
func TestSiblingVariantRatchet(t *testing.T) {
	t.Parallel()
	root := repoRootFor(t)
	limit := readSiblingVariantLimit(t, filepath.Join(root, "internal", "archcheck", siblingVariantTSV))
	sites, scanned, err := scanSiblingVariants(filepath.Join(root, "pkg", "server"))
	if err != nil {
		t.Fatalf("扫描装配根失败: %v", err)
	}
	// 覆盖探针：扫描面被改窄（例如目录名变更）必须红，否则门禁假绿。
	if scanned < 60 {
		t.Fatalf("扫描面异常：只扫到 %d 个非测试文件（应 ≥60）", scanned)
	}
	if len(sites) > limit {
		var names []string
		for _, s := range sites {
			names = append(names, s.name+" ("+s.file+")")
		}
		sort.Strings(names)
		t.Errorf("装配根同族变体 %d > 棘轮上限 %d：\n  %s\n\n"+
			"这类「XxxFor<Domain> 且函数体 ≤3 行只转发」的适配器是拆包成本的计量单位（判据 43）：\n"+
			"  正确姿势：先把该能力收敛为 pkg/ 里的唯一实现（先例 pkg/volume/locate.go、pkg/volume/resolve.go），\n"+
			"  再让域包注入**一个**能力——不要为每个域再写一个只差签名的转发。\n"+
			"  确需例外时登记到 %s 并写明理由。",
			len(sites), limit, strings.Join(names, "\n  "), siblingVariantTSV)
	}
}

// scanSiblingVariants 返回 pkg/server 顶层非测试文件里的同族变体命中点与扫描文件数。
func scanSiblingVariants(dir string) ([]siblingVariantSite, int, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, 0, err
	}
	fset := token.NewFileSet()
	var sites []siblingVariantSite
	scanned := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, rerr := os.ReadFile(filepath.Join(dir, name))
		if rerr != nil {
			return nil, 0, rerr
		}
		lines := strings.Split(string(src), "\n")
		f, perr := parser.ParseFile(fset, filepath.Join(dir, name), src, 0)
		if perr != nil {
			return nil, 0, perr
		}
		scanned++
		ast.Inspect(f, func(n ast.Node) bool {
			fd, ok := n.(*ast.FuncDecl)
			if !ok || fd.Recv == nil || fd.Body == nil {
				return true
			}
			if !siblingVariantName.MatchString(fd.Name.Name) {
				return true
			}
			if bodyLines(fset, fd.Body, lines) > siblingVariantBodyMaxLines {
				return true
			}
			if looksLikeHTTPAdapter(fd) {
				return true
			}
			// **只拦「转发到同接收者的另一个方法」**（真正的只差签名适配器）。
			//
			// 反例（**不算**变体）：`locateForRead` 末尾委托 `volume.LocateForRead(...)`
			// —— 那是把能力收敛到 `pkg/` 唯一实现后的**期望形态**，正是本门禁要促成的结果；
			// 若把它也算命中，门禁就会惩罚正确答案。
			// 正例（**算**）：`fooForBar` 函数体 `return h.locateOwnerFile(...)` —— 为某个域
			// 在装配根补一层只差签名的转发。
			if !forwardsToSameReceiver(fd) {
				return true
			}
			sites = append(sites, siblingVariantSite{file: name, name: fd.Name.Name})
			return true
		})
	}
	return sites, scanned, nil
}

// bodyLines 返回函数体的有效行数（去空行与纯注释行）。src 是整文件按行切分的结果。
func bodyLines(fset *token.FileSet, body *ast.BlockStmt, src []string) int {
	file := fset.File(body.Pos())
	if file == nil {
		return 0
	}
	lines := 0
	for l := file.Line(body.Lbrace) + 1; l < file.Line(body.Rbrace); l++ {
		if l-1 < 0 || l-1 >= len(src) {
			continue
		}
		text := strings.TrimSpace(src[l-1])
		if text == "" || strings.HasPrefix(text, "//") {
			continue
		}
		lines++
	}
	return lines
}

// readSiblingVariantLimit 读取棘轮基线（文件缺失视为 0）。
func readSiblingVariantLimit(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatalf("读取 %s 失败: %v", siblingVariantTSV, err)
	}
	limit := 0
	for line := range strings.SplitSeq(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		n, cerr := strconv.Atoi(fields[1])
		if cerr != nil {
			t.Fatalf("%s 数值非法: %q", siblingVariantTSV, line)
		}
		if fields[0] == "variants" {
			limit = n
		}
	}
	return limit
}

// forwardsToSameReceiver 判断函数体是否调用了「与方法接收者同名标识符」上的方法
// （例如接收者 `h` 的方法里出现 `h.xxx(`）。这是「只差签名的转发适配器」的判据。
func forwardsToSameReceiver(fd *ast.FuncDecl) bool {
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return false
	}
	recvName := ""
	if ids := fd.Recv.List[0].Names; len(ids) > 0 {
		recvName = ids[0].Name
	}
	if recvName == "" {
		return false
	}
	found := false
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		// **只认方法调用** `h.foo(...)`：字段选择器 / 方法值（`h.foo` 作实参）都不算
		// —— 后者正是「把接缝注入到 pkg/ 唯一实现」的期望形态。
		if id, ok := sel.X.(*ast.Ident); ok && id.Name == recvName {
			found = true
			return false
		}
		return true
	})
	return found
}

// looksLikeHTTPAdapter 判断该函数是否是 HTTP handler 适配器（那类方法有真实装配语义，
// 不计入「只差签名的薄转发」）。
func looksLikeHTTPAdapter(fd *ast.FuncDecl) bool {
	if fd.Type.Results == nil || len(fd.Type.Results.List) != 0 {
		return false
	}
	found := false
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if id, ok := sel.X.(*ast.Ident); ok && id.Name == "http" {
			found = true
			return false
		}
		return true
	})
	return found
}
