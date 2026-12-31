// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package archcheck

// route_classification_gate_test.go 是门禁 **R38**：**路由分类表 + deny-by-default**。
//
// 设计 docs/archive/2026-10-19-audit-service.md §2.5（tunnel 鉴权 A 改良版）要求
// 「**单一路由分类表**，两个 mux 同源」：每个已注册路由都必须显式归类（public / auth /
// reader / user / node / admin / tunnel），未登记的新路由即红 —— 防止「顺手加一条无鉴权或
// 无角色门的路由」这类**静默扩大攻击面**的改动（历史上 `/api/audit` 就是这样漏掉角色门的，
// 见 M1-11 审核 P0）。
//
// 断言是**双向**的（严格一一对应）：
//   - 已注册但未登记 ⇒ 红（新增路由必须显式归类）；
//   - 已登记但未注册 ⇒ 红（删路由必须同步删表，避免表腐化成噪声）；
//   - 分类值必须在已知集合内 ⇒ 防拼写错误静默通过。

import (
	"bufio"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// routeRegistrationFiles 是路由注册所在文件（新增注册文件需加入本表）。
var routeRegistrationFiles = []string{
	"pkg/server/routes.go",
	"pkg/server/routes_dataplane.go", // 数据面双 mux 注册段（2026-12 从 routes.go 拆出）
	"pkg/server/routes_public.go",    // 公开端点段（健康检查/metrics/隧道/DAV/S3/Web UI）
	"pkg/server/routes_setup.go",
	"pkg/server/routes_extra.go",
	"pkg/server/routes_hub.go",
	"pkg/server/routes_hub_extra.go",
	"pkg/server/pprof_handlers.go",
}

// routeClasses 是允许的分类值（与 route_classes.tsv 表头注释同源）。
var routeClasses = map[string]bool{
	"public": true, "auth": true, "reader": true, "user": true,
	"node": true, "admin": true, "tunnel": true,
}

// routeRegRe 匹配 `<mux>.HandleFunc("METHOD /path", ...)` 与 `<mux>.Handle("METHOD /path", ...)`
// （允许跨行注册）。
//
// 两种形态都必须扫：只用 HandleFunc 时，`Handle("POST /api/credentials/register", ...)` 这类
// 带中间件包装的注册对 R38 隐形（实测 12 处，含 /metrics、pprof、DAV）——与 R35-a
// （审计调用点只扫 internal/）同类：**扫描面错了比没有门禁更危险**。
var routeRegRe = regexp.MustCompile(`(\w+Mux)\.(?:HandleFunc|Handle)\(\s*"([A-Z]+ [^"]+)"`)

// routeMountRe 匹配仅路径的挂载 `<mux>.Handle("/prefix/", ...)`（协议挂载：DAV / S3）。
// 这类路由不带 method（子树全方法），TSV 键形如 `srvMux\t/dav/`。
var routeMountRe = regexp.MustCompile(`(\w+Mux)\.Handle\(\s*"(/[^"]*/)"\s*,`)

// parenBalanced 报告 s 中左右圆括号数量是否相等（跨行注册拼接的终止条件）。
func parenBalanced(s string) bool {
	return strings.Count(s, "(") == strings.Count(s, ")")
}

// registeredRoutes 解析路由注册文件，返回 (mux, pattern) 集合。
func registeredRoutes(t *testing.T) map[string]string {
	t.Helper()
	root := moduleRoot(t)
	out := map[string]string{}
	for _, rel := range routeRegistrationFiles {
		full := filepath.Join(root, filepath.FromSlash(rel))
		f, err := os.Open(full)
		if err != nil {
			continue // 文件不存在 = 该文件无注册（允许列表冗余）
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 0, 1<<20), 1<<20)
		line := 0
		for sc.Scan() {
			line++
			text := sc.Text()
			// 两种注册形态都要进入解析：只认 HandleFunc 会让 Handle(...) 静默绕过分类表。
			if !strings.Contains(text, ".HandleFunc(") && !strings.Contains(text, ".Handle(") {
				continue
			}
			// 跨行注册：拼接到括号平衡（最多 5 行，足够覆盖现有形态）。
			for i := 0; i < 5 && !parenBalanced(text); i++ {
				if !sc.Scan() {
					break
				}
				line++
				text += " " + strings.TrimSpace(sc.Text())
			}
			m := routeRegRe.FindStringSubmatch(text)
			if m == nil {
				if mm := routeMountRe.FindStringSubmatch(text); mm != nil {
					out[mm[1]+"\t"+mm[2]] = rel + ":" + strconv.Itoa(line)
				}
				continue
			}
			out[m[1]+"\t"+m[2]] = rel + ":" + strconv.Itoa(line)
		}
		_ = f.Close()
	}
	return out
}

// classifiedRoutes 读取 route_classes.tsv，返回 (mux, pattern) → class。
func classifiedRoutes(t *testing.T) map[string]string {
	t.Helper()
	root := moduleRoot(t)
	f, err := os.Open(filepath.Join(root, "internal", "archcheck", "route_classes.tsv"))
	if err != nil {
		t.Fatalf("读取 route_classes.tsv: %v", err)
	}
	defer f.Close()
	out := map[string]string{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) < 3 {
			t.Fatalf("route_classes.tsv 行格式非法（需 <mux>\\t<pattern>\\t<class>）: %q", line)
		}
		key := parts[0] + "\t" + parts[1]
		if _, dup := out[key]; dup {
			t.Fatalf("route_classes.tsv 重复条目: %q", line)
		}
		out[key] = parts[2]
	}
	return out
}

// routeTableFiles 是**数据化路由表**所在文件（`router.Route` 字面量表 + RoutePrefix 常量）。
// 子包把 URL 子路径声明成数据后，注册不再出现在 mux 调用上，因此必须从表里解析，
// 否则 R38 会把「已迁入子包的路由」当成已删除（假红）或漏检（假绿）。
//
// 装配层自己的表（如文件域 routes_files.go）同样在此登记：它横跨多个顶层路径，
// 用**空前缀 + 绝对 Path** 声明（见 routeTablePrefixRe 允许空串）。
var routeTableFiles = []string{
	"pkg/server/routes_files.go",
	"pkg/server/routes_sync.go",
	"pkg/server/trash/service.go",
	"pkg/server/routes_ops.go",
	"pkg/server/routes_credentials.go",
	"pkg/server/cloudtasks/routes.go",
	"pkg/server/share/routes.go",
	"pkg/server/notify/routes.go",
	"pkg/server/ai/routes.go",
	// 2026-12 补登：IssuesAPI.Routes() 是数据化路由表，此前遗漏 ⇒ issues 5 条路由的
	// 鉴权分类从未被 R38 校验（同时前端 /api/issues/stats 调用在服务端不存在）。
	"pkg/server/issues/api.go",
	"pkg/server/meshview/service.go",
	// 2026-12-14 Phase 6：文件操作 HTTP 面归域到 pkg/server/fileops（12 条路由的单一声明点）。
	"pkg/server/fileops/routes.go",
	// 2026-12-14 Phase 6 P6-2：文件 meta 读写两端的单一声明点归域 filesmeta。
	"pkg/server/filesmeta/routes.go",
	// 2026-12-14 Phase 6 P6-3：/api/resolve 单一声明点归域 externalsource。
	"pkg/server/externalsource/routes.go",
	// 2026-12-14 Phase 6 P6-3c：/api/quota 单一声明点归域 ops。
	"pkg/server/ops/routes.go",
	// 2026-12-14 Phase 6 P6-3f：/api/dedup/report 单一声明点归域 dedupview。
	"pkg/server/dedupview/routes.go",
	// 2026-12-14 Phase 6 P6-3g：审计读面 3 条路由的声明点归域 auditview。
	"pkg/server/auditview/routes.go",
	// 2026-12-14 Phase 6 P6-3i：归档打包两条路由的声明点归域 archive。
	"pkg/server/archive/routes.go",
	// 2026-12-14 Phase 6 P6-3k：公开探针与基础端点（5 条）的声明点归域 health。
	"pkg/server/health/health.go",
	// 2026-12-14 Phase 6 P6-3l：/api/config 两条路由的声明点归域 configview。
	"pkg/server/configview/routes.go",
	"pkg/server/verify/routes.go",
}

// routeTablePrefixRe 匹配路由表文件里的组前缀常量字面量（允许空串 = 根组）。
var routeTablePrefixRe = regexp.MustCompile(`RoutePrefix\s*(?::=|=)\s*"([^"]*)"`)

// routeTableEntryRe 匹配 `{Method: "GET", Path: "/x", Server: router.ClassAuth, Local: router.ClassTunnel, ...}`。
var routeTableEntryRe = regexp.MustCompile(`\{Method:\s*"([A-Z]+)",\s*Path:\s*"([^"]*)",\s*Server:\s*router\.(\w+),\s*Local:\s*router\.(\w+)(?:,\s*Guard:\s*\w+)?`)

// tableRoute 是数据表里的一条路由：来源文件 + 声明分类（class 已归一化为 TSV 口径）。
type tableRoute struct {
	file  string
	class string
}

// tableRoutes 解析数据化路由表，返回 (mux, pattern) → 声明分类。两端分类非 ClassNone 时各记一条。
func tableRoutes(t *testing.T) map[string]tableRoute {
	t.Helper()
	root := moduleRoot(t)
	out := map[string]tableRoute{}
	for _, rel := range routeTableFiles {
		full := filepath.Join(root, filepath.FromSlash(rel))
		data, err := os.ReadFile(full)
		if err != nil {
			continue // 文件不存在 = 该表未启用（允许列表冗余）
		}
		text := string(data)
		pm := routeTablePrefixRe.FindStringSubmatch(text)
		if pm == nil {
			t.Fatalf("R38：%s 缺少 RoutePrefix 常量字面量（解析器无法推导完整路径）", rel)
		}
		prefix := pm[1]
		for _, m := range routeTableEntryRe.FindAllStringSubmatch(text, -1) {
			method, path, srvClass, localClass := m[1], m[2], m[3], m[4]
			pattern := method + " " + prefix + path
			if srvClass != "ClassNone" {
				out["srvMux\t"+pattern] = tableRoute{file: rel, class: classToTSV(srvClass)}
			}
			if localClass != "ClassNone" {
				out["localMux\t"+pattern] = tableRoute{file: rel, class: classToTSV(localClass)}
			}
		}
	}
	return out
}

// classToTSV 把 Go 常量名（ClassUser）归一化为 TSV 口径（user）。
func classToTSV(c string) string {
	return strings.ToLower(strings.TrimPrefix(c, "Class"))
}

// TestR38_RouteClassificationIsExhaustive 断言注册路由与分类表**严格一一对应**。
func TestR38_RouteClassificationIsExhaustive(t *testing.T) {
	t.Parallel()
	registered := registeredRoutes(t)
	tables := tableRoutes(t)
	for key, tr := range tables {
		registered[key] = tr.file
	}
	maps.Copy(registered, externalAuthRoutes(t))
	classified := classifiedRoutes(t)

	if len(registered) == 0 {
		t.Fatal("未解析到任何路由注册 —— 解析器或注册文件列表失效（门禁假绿）")
	}

	// 1) 已注册但未归类 ⇒ 红（deny-by-default）。
	var missing []string
	for key, loc := range registered {
		if _, ok := classified[key]; !ok {
			missing = append(missing, key+"  ("+loc+")")
		}
	}
	if len(missing) > 0 {
		t.Fatalf("R38：以下路由未在 internal/archcheck/route_classes.tsv 归类（deny-by-default）：\n  %s\n"+
			"新增路由必须显式归类（public/auth/reader/user/node/admin/tunnel）并说明理由。",
			strings.Join(missing, "\n  "))
	}

	// 2) 已归类但未注册 ⇒ 红（表腐化）。
	var stale []string
	for key := range classified {
		if _, ok := registered[key]; !ok {
			stale = append(stale, key)
		}
	}
	if len(stale) > 0 {
		t.Fatalf("R38：route_classes.tsv 中以下条目已无对应注册（删除路由需同步删表）：\n  %s",
			strings.Join(stale, "\n  "))
	}

	// 3) 分类值合法（防拼写错误静默通过）。
	for key, class := range classified {
		if !routeClasses[class] {
			t.Fatalf("R38：路由 %q 的分类 %q 非法（允许：public/auth/reader/user/node/admin/tunnel）", key, class)
		}
	}

	// 5) 数据表声明的分类必须与 route_classes.tsv 逐条一致（双向锁）。
	//
	// 没有这一步时，把表里的 ClassUser 改成 ClassReader（= 放宽/收紧鉴权）门禁**不会红**
	// —— 审计表只校验「有没有登记」，不校验「登记的是什么」。本仓已有实测：变异表内分类
	// 后 R38 仍绿。要求改分类必须同时改两处（diff 可见，无法静默漂移）。
	var classDrift []string
	for key, tr := range tables {
		if want, ok := classified[key]; ok && want != tr.class {
			classDrift = append(classDrift, fmt.Sprintf("%s: 表声明 %s ≠ route_classes.tsv %s  (%s)",
				key, tr.class, want, tr.file))
		}
	}
	if len(classDrift) > 0 {
		sort.Strings(classDrift)
		t.Fatalf("R38：路由分类在「实现表」与「审计表」之间不一致（改分类须同时改两处）：\n  %s",
			strings.Join(classDrift, "\n  "))
	}

	// 4) 两个 mux 的规模护栏（防止解析器退化到只读到一个 mux 而假绿）。
	byMux := map[string]int{}
	for key := range registered {
		byMux[strings.SplitN(key, "\t", 2)[0]]++
	}
	if byMux["localMux"] == 0 || byMux["srvMux"] == 0 {
		t.Fatalf("R38：两个 mux 都应解析到路由（srvMux=%d localMux=%d）——解析器退化即门禁假绿",
			byMux["srvMux"], byMux["localMux"])
	}
}

// ---- 插件登录面路由（R38 动态注册盲区）----
//
// 这组路由由装配层的 `for _, extRoute := range h.externalAuthRoutes` 循环动态注册
// （pattern 是变量，`mux.Handle` 正则看不到）——若不单独解析，插件路由会绕开 R38
// 分类表（deny-by-default 失效）。路径/Method 常量与字面量都在同一文件里，两步解析。

var (
	// externalAuthRouteRe 匹配 `{Method: X, Pattern: Y, Handler: ...}`（注意不要匹配到
	// 切片类型名 `[]authn.ExternalAuthRoute{`——否则只能看到首条）。
	externalAuthRouteRe = regexp.MustCompile(`\{Method:\s*([^,\s]+),\s*Pattern:\s*([\w"]+),`)
	// goStringConstRe 匹配字符串常量（含 `const x = "..."` 与常量块内的 `x = "..."`）。
	goStringConstRe = regexp.MustCompile(`(?m)^\s*(?:const\s+)?(\w+)\s*=\s*"([^"]+)"`)
)

// externalAuthRouteFiles 是声明插件登录面路由的文件（新增认证插件需加入本表）。
var externalAuthRouteFiles = []string{
	"pkg/authn/ext/oidcldap/ldap.go",
	"pkg/authn/ext/oidcldap/oidc.go",
}

// externalAuthRoutes 解析插件登录面路由：装配层对每条双注册——
// localMux 裸注册（tunnel）、srvMux 经 ipGate（public）。
func externalAuthRoutes(t *testing.T) map[string]string {
	t.Helper()
	root := moduleRoot(t)
	out := map[string]string{}
	for _, rel := range externalAuthRouteFiles {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			continue
		}
		text := string(data)
		consts := map[string]string{}
		for _, cm := range goStringConstRe.FindAllStringSubmatch(text, -1) {
			consts[cm[1]] = cm[2]
		}
		for _, m := range externalAuthRouteRe.FindAllStringSubmatch(text, -1) {
			method := resolveHTTPMethodConst(m[1])
			pattern := strings.Trim(m[2], `"`)
			if v, ok := consts[pattern]; ok {
				pattern = v
			}
			if method == "" || pattern == "" {
				t.Fatalf("R38：%s 的 ExternalAuthRoute 无法解析（method=%q pattern=%q）", rel, m[1], m[2])
			}
			key := method + " " + pattern
			out["srvMux\t"+key] = rel
			out["localMux\t"+key] = rel
		}
	}
	return out
}

// resolveHTTPMethodConst 把 http.MethodXxx 常量或字面量解析为方法名。
func resolveHTTPMethodConst(s string) string {
	switch s {
	case "http.MethodGet":
		return "GET"
	case "http.MethodPost":
		return "POST"
	case "http.MethodPut":
		return "PUT"
	case "http.MethodDelete":
		return "DELETE"
	case "http.MethodHead":
		return "HEAD"
	}
	return strings.Trim(s, `"`)
}

// TestWebUIAPICallsExist 断言 **Web UI 调用的 API 路径都真实存在于路由表**（R38 域的补充判据）。
//
// 背景（2026-12 接线审计）：`web/static/app.js` 长期请求 `GET /api/issues/stats`，而服务端
// **从未实现**该端点 —— 概览卡片的「待处理 / 需人工」两张卡永远显示 0（有未处理事项也看不到）。
// 这类「前端调了不存在的端点」没有任何门禁能发现：R38 只校验服务端注册与 tsv 的对应，
// R55 只校验 tsv 与 docs 的对应，**都不看前端**。本测试闭合该盲区。
//
// 判据：web/static 下非 vendor、非 *.test.js 的 JS 中，字符串/模板串字面量里的 `/api/...`
// 必须能在 `route_classes.tsv` 找到匹配（精确，或一方是另一方的前缀 —— 兼容前端拼接
// 模板串 “ `/api/volumes/${name}` “ 的形态）。
func TestWebUIAPICallsExist(t *testing.T) {
	t.Parallel()
	root := moduleRoot(t)

	registered := map[string]bool{}
	f, err := os.Open(filepath.Join(root, "internal", "archcheck", "route_classes.tsv"))
	if err != nil {
		t.Fatalf("读取 route_classes.tsv: %v", err)
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) < 2 {
			continue
		}
		pattern := parts[1]
		if i := strings.IndexByte(pattern, ' '); i >= 0 { // 去方法前缀
			pattern = pattern[i+1:]
		}
		registered[normalizeRoutePath(normalizeJSPlaceholders(pattern))] = true
	}
	if len(registered) == 0 {
		t.Fatal("路由表为空（判据失效）")
	}

	var jsFiles []string
	werr := filepath.WalkDir(filepath.Join(root, "web", "static"), func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".js") {
			return nil
		}
		jsFiles = append(jsFiles, p)
		return nil
	})
	if werr != nil {
		t.Fatalf("遍历 web/static: %v", werr)
	}

	callRe := regexp.MustCompile("[\"'`](/api/[^\"'`\\s?#]*)[\"'`]")
	seen := map[string]string{} // path → 首次出现的文件
	for _, p := range jsFiles {
		if strings.HasSuffix(filepath.Base(p), ".test.js") || strings.Contains(filepath.ToSlash(p), "/vendor/") {
			continue
		}
		data, rerr := os.ReadFile(p)
		if rerr != nil {
			continue
		}
		rel, _ := filepath.Rel(root, p)
		for _, m := range callRe.FindAllStringSubmatch(string(data), -1) {
			key := normalizeRoutePath(normalizeJSPlaceholders(m[1]))
			if _, ok := seen[key]; !ok {
				seen[key] = filepath.ToSlash(rel)
			}
		}
	}
	if len(seen) == 0 {
		t.Fatal("未解析到任何 Web UI API 调用（解析器失效，门禁假绿）")
	}

	var missing []string
	for path, file := range seen {
		ok := false
		for r := range registered {
			// 只允许「前端路径是路由前缀」（前端拼接 /api/x + 子段）；反方向不算——
			// 否则 /api/issues/stats 会被更短的 /api/issues 掩益（变异验证实测假绿）。
			if r == path || strings.HasPrefix(r, path) {
				ok = true
				break
			}
		}
		if !ok {
			missing = append(missing, path+"  ("+file+")")
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		t.Fatalf("R38：Web UI 调用了路由表中不存在的 API（用户点击即 404）：\n  %s\n"+
			"修复：在服务端实现该端点并登记 route_classes.tsv，或改正前端路径。", strings.Join(missing, "\n  "))
	}
}

// normalizeJSPlaceholders 把前端模板串的占位符归一化为 `*`（与 tsv 的 `{param}` 同口径）。
func normalizeJSPlaceholders(p string) string {
	p = regexp.MustCompile(`\$\{[^}]*\}`).ReplaceAllString(p, "*")
	p = regexp.MustCompile(`\{[^}]*\}`).ReplaceAllString(p, "*")
	return p
}
