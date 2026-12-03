// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// routes_golden_test.go 是 `RegisterRoutes` 的**行为黄金锁**（重构前置基线）。
//
// 背景：`RegisterRoutes` 是仓库里最长的函数（~430 行），拆分时最大的风险不是「少写一行」，
// 而是**注册顺序变化**——本仓有若干隐式顺序约束（限流器必须先创建再注册、Root 变异观察者
// 必须先于租户创建安装、缓存池必须先 Open 再 install……），`go build` 与单测都抓不到。
//
// 本测试的判据（可执行、不靠人看）：
//  1. **静态侧**：`internal/archcheck/route_classes.tsv` 的 319 行是 R38 从注册源码机械提取
//     的路由全集。拆文件后 TSV **必须逐字节不变**（R38 已双向强制，这里再断言行数下限
//     防解析器退化）。
//  2. **动态侧**：对 TSV 里每条 `srvMux` 路由，用 `mux.Handler(probe)` 探测**实际注册结果**
//     ——pattern、有无注册、method 是否一致。这是对「拆分后路由真的还在」的运行期证据
//     （TSV 只证明源码文本没变；这一层证明 mux 里的确有它）。
//
// 为什么不用 `len(mux)` 之类的规模断言：Go 的 ServeMux 不暴露已注册 pattern 列表，
// 逐条探测是唯一能给出「哪条丢了」的方式（规模断言只能给出「少了几条」，定位要靠猜）。

import (
	"bufio"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// routeGoldenTSV 是 R38 的路由分类表（拆分的静态黄金）。
const routeGoldenTSV = "internal/archcheck/route_classes.tsv"

// routeGoldenProbedFloor 是「实际探测到路由」的数量下限。
//
// TSV 共 319 行 = srvMux 165 + localMux 154。本测试只探测 srvMux（localMux 是隧道内层，
// 生产入口是解密后的请求，最小夹具不构造隧道）。165 条里 15 条依赖运行期装配条件
// （见 conditionalRouteReasons）⇒ 期望探测到 ~150。取 145 留余量：掉到 145 以下说明
// 夹具退化（配置被覆盖 / mux 换实例等），那时「missing 都是已知条件路由」会变成假绿。
const routeGoldenProbedFloor = 145

// conditionalRouteReasons 是「最小夹具下不注册属正常」的路由与理由。
//
// 这些路由的注册被运行期条件包裹（RouteTable 非 nil / 外部认证插件已装配等），
// 最小夹具不构造这些条件。**新增条目必须写清理由**，否则白名单会沦为噪声收集器。
var conditionalRouteReasons = map[string]string{
	// hub 路由由 registerHubRoutes 在 RouteTable 非 nil 时注册（中继/信令/联邦都是 hub 能力）。
	"GET /api/hub/nodes":               "需 RouteTable（hub 模式）",
	"DELETE /api/hub/nodes/{id}":       "需 RouteTable（hub 模式）",
	"GET /api/hub/stats":               "需 RouteTable（hub 模式）",
	"GET /api/hub/services":            "需 RouteTable（hub 模式）",
	"GET /api/hub/federation/nodes":    "需 RouteTable（hub 联邦）",
	"GET /api/hub/federation/services": "需 RouteTable（hub 联邦）",
	"POST /api/relay/stream":           "需 RouteTable（中继数据面）",
	"POST /api/signal/offer":           "需 RouteTable（信令）",
	"POST /api/signal/answer":          "需 RouteTable（信令）",
	"POST /api/signal/candidate":       "需 RouteTable（信令）",
	"GET /api/signal/poll/{peer}":      "需 RouteTable（信令）",
	// 外部认证登录面是**动态**路由：随 authn 插件配置生成（R38 经 externalAuthRoutes 静态解析）。
	"GET /auth/oidc/login":    "需 OIDC 插件已配置装配",
	"GET /auth/oidc/callback": "需 OIDC 插件已配置装配",
	"POST /auth/ldap/login":   "需 LDAP 插件已配置装配",
}

// routeGoldenMinRows 是 TSV 行数下限（防解析器退化后「零路由也绿」）。
//
// 实测基线 319（2026-12）。取 300 留余量：删路由属正常演进（会同步删 TSV 行），
// 但一次掉到 300 以下必是解析/提取出了问题。
const routeGoldenMinRows = 300

// TestRoutesGolden_TSVRowCount 静态侧：TSV 行数不低于下限（防提取器退化）。
func TestRoutesGolden_TSVRowCount(t *testing.T) {
	t.Parallel()
	rows := readRouteGoldenRows(t)
	if len(rows) < routeGoldenMinRows {
		t.Fatalf("route_classes.tsv 只有 %d 行（下限 %d）——提取器退化或门禁假绿",
			len(rows), routeGoldenMinRows)
	}
}

// TestRoutesGolden_ServerMuxPatternsRegistered 动态侧：TSV 里每条 srvMux 路由都真的注册了。
//
// 探测方式：构造 `METHOD path` 形式的请求，`mux.Handler(req)` 返回匹配模式。
// 未注册 ⇒ 返回空 pattern（ServeMux 的约定：无匹配时 pattern 为空）。
//
// 路径里的路径参数（`/api/items/{id}`）在探测时填一个占位值——ServeMux 的
// 通配符匹配对具体值不敏感，所以能命中同一个注册项。
func TestRoutesGolden_ServerMuxPatternsRegistered(t *testing.T) {
	t.Parallel()
	srvMux := buildGoldenServerMux(t)
	rows := readRouteGoldenRows(t)

	probed, missing := 0, []string{}
	for _, row := range rows {
		parts := strings.Split(row, "\t")
		if len(parts) < 2 || parts[0] != "srvMux" {
			continue
		}
		method, path, ok := splitRouteKey(parts[1])
		if !ok {
			continue
		}
		req, err := http.NewRequest(method, probePath(path), nil)
		if err != nil {
			continue
		}
		_, pattern := srvMux.Handler(req)
		if pattern == "" {
			missing = append(missing, parts[1])
		}
		probed++
	}
	if probed == 0 {
		t.Fatal("未探测到任何 srvMux 路由——解析或装配失败（本测试会假绿）")
	}
	// 已知「依赖运行期装配条件」的路由：最小夹具下不注册属正常（不是漏注册）。
	// 每条必须写清**为什么**——否则白名单会沦为噪声收集器，真漏注册被淹没。
	var unexpected []string
	for _, key := range missing {
		if _, ok := conditionalRouteReasons[key]; ok {
			continue
		}
		unexpected = append(unexpected, key)
	}
	if len(unexpected) > 0 {
		t.Fatalf("以下 %d 条 srvMux 路由在 route_classes.tsv 里登记，但 mux 里**探测不到**："+
			"\n  %s\n（拆分 RegisterRoutes 时漏注册的典型症状）",
			len(unexpected), strings.Join(unexpected, "\n  "))
	}
	if got := probed - len(missing); got < routeGoldenProbedFloor {
		t.Fatalf("实际探测到的路由只有 %d 条（下限 %d）——夹具退化会让本测试整体假绿",
			got, routeGoldenProbedFloor)
	}
}

// buildGoldenServerMux 起一套真实装配并返回它注册到的 srvMux。
//
// 用最小配置（temp dir 存储根 + 无认证注入）：装配路径与生产一致，但不需要凭据/外部卷。
func buildGoldenServerMux(t *testing.T) *http.ServeMux {
	t.Helper()
	cfg := Default()
	cfg.StorageRoot = t.TempDir()
	// 开启**可选能力**，让条件注册的路由也进入黄金锁（否则它们永远探测不到，
	// 拆分时漏掉也发现不了）。
	cfg.DebugPprofEnabled = true // /debug/pprof/
	cfg.Hub.Enabled = true       // /api/hub/**（还需 RouteTable，见白名单）
	cfg.WebDAV.Enabled = true    // /dav/
	var cfgPtr atomic.Pointer[Config]
	cfgPtr.Store(cfg)
	noAuth := defaultNoAuthRegOpts()
	mux := http.NewServeMux()
	h := RegisterRoutes(t.Context(), RegisterRoutesOpts{
		Mux:                   mux,
		CfgPtr:                &cfgPtr,
		Version:               "test",
		BuildAt:               "test",
		Logger:                testLogger(),
		AuditLogger:           testLogger(),
		CredentialRing:        noAuth.CredentialRing,
		CredentialStore:       noAuth.CredentialStore,
		AllowInsecureLoopback: noAuth.AllowInsecureLoopback,
	})
	t.Cleanup(func() { _ = h.Close() })
	return mux
}

// readRouteGoldenRows 读取 TSV 的数据行（跳过注释与空行）。
func readRouteGoldenRows(t *testing.T) []string {
	t.Helper()
	// 测试进程的 cwd 是包目录（pkg/server），TSV 在模块根下 ⇒ 用相对模块根的路径。
	f, err := os.Open(filepath.Join("..", "..", filepath.FromSlash(routeGoldenTSV)))
	if err != nil {
		t.Fatalf("打开 %s 失败: %v", routeGoldenTSV, err)
	}
	defer func() { _ = f.Close() }()

	var rows []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		rows = append(rows, line)
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("读取 %s 失败: %v", routeGoldenTSV, err)
	}
	return rows
}

// splitRouteKey 把 `"GET /api/files"` 拆成方法 + 路径。
func splitRouteKey(key string) (method, path string, ok bool) {
	method, path, ok = strings.Cut(key, " ")
	if !ok || method == "" || path == "" {
		return "", "", false
	}
	return method, path, true
}

// probePath 把注册模式转成可探测的具体路径（通配段填占位值）。
//
// 注意：不能简单地「每段前补 '/'」——`strings.Split("/upload","/")` 的第一段是空串，
// 那样会得到 `//upload`（首段写成 `{$}` 时也会退化），导致所有路由都探测不到、测试假红。
func probePath(pattern string) string {
	segs := strings.Split(strings.TrimPrefix(pattern, "/"), "/")
	out := make([]string, 0, len(segs))
	for _, seg := range segs {
		switch {
		case seg == "":
			// 空段（根路径或尾部斜杠）跳过
		case seg == "{$}":
			// 末尾精确匹配标记不属于 URL
		case strings.HasPrefix(seg, "{"):
			out = append(out, "probe")
		default:
			out = append(out, seg)
		}
	}
	if len(out) == 0 {
		return "/"
	}
	return "/" + strings.Join(out, "/")
}
