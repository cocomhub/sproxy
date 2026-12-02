// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package chart

// helmtmpl_test.go 是一个**最小 Helm 模板求值器**（只覆盖本 chart 用到的语法）。
//
// 为什么需要它：本仓 CI 不保证有 helm 二进制（既有 ingress_test.go 也只做模板文本断言），
// 而「`.Values.resources` 与硬编码 `resources` 重复」这类缺陷**只有渲染后才能发现**——
// 模板文本里两处独立出现，看不出它们是同一个 YAML mapping 的同一个键。
//
// 支持的语法（遇到未支持的写法**直接失败**，绝不静默跳过）：
//
//	{{ .Values.a.b }}  {{ .Chart.AppVersion }}  {{ .Release.Name }}
//	{{ EXPR | quote }}  {{ EXPR | default OTHER }}
//	{{ include "name" . }}          （资源名统一替换成 "sproxy"，测试只关心结构）
//	{{- with EXPR }} ... {{- end }} （EXPR 为空时整块不输出）
//	{{- if EXPR }} ... {{- else }} ... {{- end }}（EXPR 支持 and / not / 真值判断）
//	{{- range $k, $v := EXPR }} ... {{- end }}
//	{{- toYaml EXPR | nindent N }}
//
// 求值结果是**文本**，随后交给 yaml.v3 做严格解析（重复键会报错）。

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// tmplValues 加载 values.yaml 并允许用例改值。
func tmplValues(t *testing.T) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(chartDir(t), "values.yaml"))
	if err != nil {
		t.Fatalf("读 values.yaml: %v", err)
	}
	var m map[string]any
	if uerr := yaml.Unmarshal(raw, &m); uerr != nil {
		t.Fatalf("解析 values.yaml: %v", uerr)
	}
	return m
}

// chartAppVersion 从 Chart.yaml 取 appVersion（供 `.Chart.AppVersion`）。
func chartAppVersion(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(chartDir(t), "Chart.yaml"))
	if err != nil {
		t.Fatalf("读 Chart.yaml: %v", err)
	}
	var m map[string]any
	if uerr := yaml.Unmarshal(raw, &m); uerr != nil {
		t.Fatalf("解析 Chart.yaml: %v", uerr)
	}
	if v, ok := m["appVersion"].(string); ok {
		return v
	}
	return ""
}

// actionRe 匹配单个模板动作（含 trim 标记）。
var actionRe = regexp.MustCompile(`\{\{-?\s*([\s\S]*?)\s*-?\}\}`)

// renderer 持有求值上下文。
type renderer struct {
	t      *testing.T
	values map[string]any
	appVer string
	vars   map[string]any // range 变量
	dot    any            // `with` 作用域的 `.`（nil = values 根）
}

// render 求值整份模板。
func render(t *testing.T, tpl string, values map[string]any) string {
	t.Helper()
	r := &renderer{t: t, values: values, appVer: chartAppVersion(t), vars: map[string]any{}}
	out, _ := r.renderBlock(tpl, 0)
	if strings.Contains(out, "{{") {
		idx := strings.Index(out, "{{")
		end := idx + 100
		if end > len(out) {
			end = len(out)
		}
		t.Fatalf("渲染结果仍残留模板标记（语法未被支持）：%q", out[idx:end])
	}
	return out
}

// blockEnd 判断动作是否为块结束/分支动作，返回要交给上层的动作名。
func blockKind(expr string) (kind string, ok bool) {
	switch {
	case expr == "end":
		return "end", true
	case expr == "else":
		return "else", true
	case strings.HasPrefix(expr, "if "):
		return "if " + strings.TrimPrefix(expr, "if "), true
	case strings.HasPrefix(expr, "with "):
		return "with " + strings.TrimPrefix(expr, "with "), true
	case strings.HasPrefix(expr, "range "):
		return "range " + strings.TrimPrefix(expr, "range "), true
	}
	return "", false
}

// trimLeft 去掉 buf 末尾的空白（对应 `{{-` 的左裁剪）。
func trimLeft(buf []byte) []byte {
	return bytes.TrimRight(buf, " \t\n\r")
}

// trimRight 去掉 rest 开头的空白（对应 `-}}` 的右裁剪）。
func trimRight(s string) string { return strings.TrimLeft(s, " \t\n\r") }

// renderBlock 渲染一段（可能含嵌套块）文本。返回 (输出, 未消费的尾部动作)。
//
// **必须支持 `{{-` / `-}}` 裁剪标记**：本 chart 的 `{{- toYaml . | nindent 4 }}`
// 依赖「左裁剪掉行首缩进 + nindent 重新加缩进」，否则渲染出的 YAML 缩进错乱。
func (r *renderer) renderBlock(tpl string, depth int) (string, string) {
	if depth > 20 {
		r.t.Fatal("模板嵌套过深（求值器防死循环）")
	}
	var b []byte
	rest := tpl
	for {
		loc := actionRe.FindStringSubmatchIndex(rest)
		if loc == nil {
			b = append(b, rest...)
			return string(b), ""
		}
		raw := rest[loc[0]:loc[1]]
		leftTrim := strings.HasPrefix(raw, "{{-")
		rightTrim := strings.HasSuffix(raw, "-}}")
		seg := rest[:loc[0]]
		if leftTrim {
			seg = string(trimLeft(append(b, seg...)))
			b = nil
			b = append(b, seg...)
		} else {
			b = append(b, seg...)
		}
		expr := strings.TrimSpace(rest[loc[2]:loc[3]])
		after := rest[loc[1]:]
		if rightTrim {
			after = trimRight(after)
		}

		if kind, isBlock := blockKind(expr); isBlock {
			switch kind {
			case "end":
				// 把尾部交回上层。
				return string(b), "end"
			case "else":
				return string(b), "else"
			}
			// 打开一个块：找到配对的 end/else，切出主体。
			body, tail, stop := splitBlock(after)
			switch {
			case strings.HasPrefix(kind, "if "):
				cond := strings.TrimPrefix(kind, "if ")
				thenOut := r.renderIfBody(cond, body, tail, stop, depth)
				b = append(b, thenOut...)
			case strings.HasPrefix(kind, "with "):
				src := strings.TrimPrefix(kind, "with ")
				scoped := r.evalExpr(src)
				if r.truthy(scoped) {
					prevDot := r.dot
					r.dot = scoped
					out, _ := r.renderBlock(body, depth+1)
					r.dot = prevDot
					b = append(b, out...)
				}
			case strings.HasPrefix(kind, "range "):
				rng := strings.TrimPrefix(kind, "range ")
				b = append(b, r.renderRange(rng, body, depth)...)
			}
			// 消费到配对 end 之后。
			//
			// `{{ if }}...{{ else }}...{{ end }}` 的 splitBlock 只把 tail 定位到 else 分支
			// **内部**（还没跳过它的 `{{ end }}`）。必须再切一刀，否则外层循环会把
			// else 分支重复渲染一次（实测：`{{ if }}HTTPS{{ else }}HTTP{{ end }}` 出 HTTPSHTTP）。
			if stop == "else" {
				_, afterEnd, _ := splitBlock(tail)
				rest = afterEnd
			} else {
				rest = tail
			}
			continue
		}

		b = append(b, r.evalAction(expr)...)
		rest = after
	}
}

// splitBlock 从 after 里切出块主体：返回 (body, tail, stop)。
// stop == "end" 时 tail 是 end 之后的内容；stop == "else" 时 tail 是 else 分支主体。
func splitBlock(after string) (body, tail, stop string) {
	depth := 0
	rest := after
	var bodyBuf strings.Builder
	for {
		loc := actionRe.FindStringSubmatchIndex(rest)
		if loc == nil {
			return bodyBuf.String() + rest, "", "end"
		}
		expr := strings.TrimSpace(rest[loc[2]:loc[3]])
		kind, isBlock := blockKind(expr)
		bodyBuf.WriteString(rest[:loc[0]])
		switch {
		case !isBlock:
			bodyBuf.WriteString(rest[loc[0]:loc[1]])
		case kind == "if " || strings.HasPrefix(kind, "if "), strings.HasPrefix(kind, "with "), strings.HasPrefix(kind, "range "):
			depth++
			bodyBuf.WriteString(rest[loc[0]:loc[1]])
		case kind == "end":
			if depth == 0 {
				return bodyBuf.String(), rest[loc[1]:], "end"
			}
			depth--
			bodyBuf.WriteString(rest[loc[0]:loc[1]])
		case kind == "else":
			if depth == 0 {
				return bodyBuf.String(), rest[loc[1]:], "else"
			}
			bodyBuf.WriteString(rest[loc[0]:loc[1]])
		}
		rest = rest[loc[1]:]
	}
}

// renderIfBody 渲染 if 块（含可能的 else 分支）。
func (r *renderer) renderIfBody(cond, body, elseTail, stop string, depth int) string {
	condTrue := r.truthy(r.evalExpr(cond))
	if stop == "else" {
		// body 是 then 分支；elseTail 里到 end 之前是 else 分支。
		elseBody, _, _ := splitBlock(elseTail)
		if condTrue {
			out, _ := r.renderBlock(body, depth+1)
			return out
		}
		out, _ := r.renderBlock(elseBody, depth+1)
		return out
	}
	if condTrue {
		out, _ := r.renderBlock(body, depth+1)
		return out
	}
	return ""
}

// renderRange 渲染 range 块。
func (r *renderer) renderRange(expr, body string, depth int) string {
	// 形如 `$k, $v := .Values.env` 或 `$v := LIST`
	lhs, src, ok := strings.Cut(expr, ":=")
	if !ok {
		r.t.Fatalf("range 语法未支持：%q", expr)
	}
	names := strings.Split(strings.TrimSpace(lhs), ",")
	for i := range names {
		names[i] = strings.TrimSpace(names[i])
	}
	v := r.evalExpr(src)
	var b strings.Builder
	switch x := v.(type) {
	case map[string]any:
		for _, k := range sortedKeys(x) {
			r.bind(names, k, x[k])
			out, _ := r.renderBlock(body, depth+1)
			b.WriteString(out)
			r.unbind(names)
		}
	case []any:
		for i, item := range x {
			r.bind(names, strconv.Itoa(i), item)
			out, _ := r.renderBlock(body, depth+1)
			b.WriteString(out)
			r.unbind(names)
		}
	}
	return b.String()
}

func (r *renderer) bind(names []string, k string, v any) {
	switch len(names) {
	case 1:
		r.vars[names[0]] = v
	case 2:
		r.vars[names[0]] = k
		r.vars[names[1]] = v
	}
}

func (r *renderer) unbind(names []string) {
	for _, n := range names {
		delete(r.vars, n)
	}
}

// evalAction 求值一个**非块**动作（含管道）。
func (r *renderer) evalAction(expr string) string {
	// {{- toYaml EXPR | nindent N }}
	if rest, ok := strings.CutPrefix(expr, "toYaml "); ok {
		src, indent, ok2 := strings.Cut(rest, "|")
		if !ok2 {
			r.t.Fatalf("toYaml 缺少 nindent：%q", expr)
		}
		n := parseNindent(r.t, indent)
		v := r.evalExpr(strings.TrimSpace(src))
		out, err := yaml.Marshal(v)
		if err != nil {
			r.t.Fatalf("toYaml %q: %v", src, err)
		}
		pad := strings.Repeat(" ", n)
		lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
		for i := range lines {
			lines[i] = pad + lines[i]
		}
		// nindent = **前置换行** + 逐行缩进（Sprig 语义）。少了前置换行会把
		// `strategy:` 与首行粘成 `strategy:    rollingUpdate:`（实测 yaml 解析失败）。
		return "\n" + strings.Join(lines, "\n")
	}
	return r.renderScalar(expr)
}

// renderScalar 按管道求值并转成文本。
func (r *renderer) renderScalar(expr string) string {
	parts := splitPipes(expr)
	v := r.evalExpr(parts[0])
	for _, p := range parts[1:] {
		p = strings.TrimSpace(p)
		switch {
		case p == "quote":
			return strconv.Quote(scalarText(r.t, v))
		case strings.HasPrefix(p, "default "):
			if !r.truthy(v) {
				v = r.evalExpr(strings.TrimPrefix(p, "default "))
			}
		case strings.HasPrefix(p, "nindent "):
			n := parseNindent(r.t, p)
			pad := strings.Repeat(" ", n)
			return "\n" + pad + scalarText(r.t, v)
		default:
			r.t.Fatalf("未支持的管道操作：%q（expr=%q）", p, expr)
		}
	}
	return scalarText(r.t, v)
}

func parseNindent(t *testing.T, s string) int {
	t.Helper()
	fields := strings.Fields(strings.TrimSpace(s))
	if len(fields) < 2 {
		t.Fatalf("nindent 语法错误：%q", s)
	}
	n, err := strconv.Atoi(fields[len(fields)-1])
	if err != nil {
		t.Fatalf("nindent 数值非法：%q", s)
	}
	return n
}

// splitPipes 按 `|` 拆分管道（值里不含 `|`，足够本 chart）。
func splitPipes(expr string) []string {
	return strings.Split(expr, "|")
}

// evalExpr 求值表达式（.Values.x / .Chart.AppVersion / .Release.Name / include / 变量）。
func (r *renderer) evalExpr(expr string) any {
	expr = strings.TrimSpace(expr)
	switch {
	case expr == ".":
		if r.dot != nil {
			return r.dot
		}
		return r.values
	case expr == ".Release.Name":
		return "sproxy-test"
	case expr == ".Chart.AppVersion":
		return r.appVer
	case expr == ".Chart.Name":
		return "sproxy"
	case strings.HasPrefix(expr, "include "):
		return "sproxy" // 资源名不影响结构合法性断言
	case strings.HasPrefix(expr, ".Values."):
		return lookupValues(r.values, strings.TrimPrefix(expr, ".Values."))
	case strings.HasPrefix(expr, "$"):
		v, ok := r.vars[expr]
		if !ok {
			r.t.Fatalf("未定义变量 %q（range 绑定缺失）", expr)
		}
		return v
	case strings.HasPrefix(expr, "not "):
		return !r.truthy(r.evalExpr(strings.TrimPrefix(expr, "not ")))
	case strings.HasPrefix(expr, "and "):
		for _, p := range strings.Fields(strings.TrimPrefix(expr, "and ")) {
			if !r.truthy(r.evalExpr(p)) {
				return false
			}
		}
		return true
	case expr == "true":
		return true
	case expr == "false":
		return false
	}
	r.t.Fatalf("未支持的表达式：%q", expr)
	return nil
}

// lookupValues 按点分路径取值（含 `.` 表示当前块）。
func lookupValues(root map[string]any, path string) any {
	var cur any = root
	for _, seg := range strings.Split(path, ".") {
		if seg == "" {
			continue
		}
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = m[seg]
	}
	return cur
}

// truthy 实现 Helm/Sprig 的真值语义（nil/false/空串/0/空集合为假）。
func (r *renderer) truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case int:
		return x != 0
	case int64:
		return x != 0
	case float64:
		return x != 0
	case map[string]any:
		return len(x) > 0
	case []any:
		return len(x) > 0
	default:
		return true
	}
}

// scalarText 把值渲染成 YAML 标量文本。
func scalarText(t *testing.T, v any) string {
	t.Helper()
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		if x {
			return "true"
		}
		return "false"
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	default:
		out, err := yaml.Marshal(x)
		if err != nil {
			t.Fatalf("渲染 %T 失败: %v", v, err)
		}
		return strings.TrimRight(string(out), "\n")
	}
}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sortStrings(out)
	return out
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}
