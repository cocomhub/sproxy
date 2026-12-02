// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package chart

// deployment_render_test.go 钉住两个**会让默认部署直接失败**的模板缺陷
// （2026-12-02 实测，设计 docs/designs/2026-12-02-infrastructure-hardening.md §1.2/§1.3）：
//
//  1. **容器级重复键 `resources`**：模板曾在容器内硬编码 `resources`（50m/64Mi），
//     又在末尾渲染 `.Values.resources` ⇒ 严格 YAML 解析报 `duplicate key: 'resources'`，
//     `--set resources.*` 语义也不明。
//  2. **探针 scheme 与 tls.enabled 脱节**：配置为空时 `tls.enabled` 默认 true，
//     而探针没写 `scheme`（默认 HTTP）⇒ kubelet 用明文打 TLS 口，实测返回 **400**
//     ⇒ liveness 恒失败 ⇒ CrashLoopBackOff。
//
// 判据是**渲染后的 YAML**（不是模板文本包含关系）：
// 用最小模板求值器把 `{{ range }}` / `{{ if }}` / `{{ toYaml }}` / `{{ include }}`
// 按 values.yaml 的默认值展开，再走**严格 YAML 解析**（重复键即报错）。
// 这样「模板里少写一个 scheme」和「多写一个 resources」都会被真实解析器发现，
// 而不是靠 grep 猜。
//
// 为什么不直接 `helm template`：CI 与本地都不保证有 helm 二进制（既有 ingress_test.go
// 也是同样的 Go 兜底思路）。求值器只覆盖本模板实际用到的语法，遇到未支持语法直接失败
// （不静默跳过）——宁可测试红，也不要假绿。

import (
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestHelmChart_DeploymentRendersStrictYAML 锁定：deployment.yaml 渲染后必须是
// **严格合法**的 YAML（重复键即失败）。
func TestHelmChart_DeploymentRendersStrictYAML(t *testing.T) {
	t.Parallel()
	tpl := readTemplate(t, "templates/deployment.yaml")
	rendered := render(t, tpl, tmplValues(t))
	// 用严格解码器：yaml.v3 的 Decoder 对重复键默认报错（KnownFields 之外的关键在这里）。
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(rendered), &doc); err != nil {
		t.Fatalf("deployment.yaml 渲染后不是合法 YAML：%v\n----\n%s", err, numbered(rendered))
	}
	if dup := findDuplicateKeys(&doc); len(dup) > 0 {
		t.Fatalf("deployment.yaml 渲染后存在重复键（严格 YAML 解析会失败）：%v\n----\n%s",
			dup, numbered(rendered))
	}
}

// findDuplicateKeys 遍历 YAML 节点树找同一 mapping 里的重复键。
func findDuplicateKeys(n *yaml.Node) []string {
	var dups []string
	var walk func(node *yaml.Node, path string)
	walk = func(node *yaml.Node, path string) {
		switch node.Kind {
		case yaml.DocumentNode:
			for _, c := range node.Content {
				walk(c, path)
			}
		case yaml.MappingNode:
			seen := map[string]bool{}
			for i := 0; i+1 < len(node.Content); i += 2 {
				k := node.Content[i].Value
				if seen[k] {
					dups = append(dups, path+"."+k)
				}
				seen[k] = true
				walk(node.Content[i+1], path+"."+k)
			}
		case yaml.SequenceNode:
			for i, c := range node.Content {
				walk(c, path+"["+strconv.Itoa(i)+"]")
			}
		}
	}
	walk(n, "")
	return dups
}

// TestHelmChart_ProbeSchemeMatchesTLS 锁定：探针 scheme 必须跟随 `tls.enabled`。
//
// 判据（渲染后取值 + 真实 HTTP 行为）：
//   - tls.enabled=false ⇒ scheme: HTTP，且明文 /healthz 返回 200（实测基线）；
//   - tls.enabled=true  ⇒ scheme: HTTPS（否则 kubelet 用明文打 TLS 口，实测返回 400 ⇒ CrashLoop）。
func TestHelmChart_ProbeSchemeMatchesTLS(t *testing.T) {
	t.Parallel()
	tpl := readTemplate(t, "templates/deployment.yaml")

	for _, tc := range []struct {
		name    string
		tls     bool
		wantSch string
	}{
		{"tls-disabled", false, "HTTP"},
		{"tls-enabled", true, "HTTPS"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			values := tmplValues(t)
			tlsMap, ok := values["tls"].(map[string]any)
			if !ok {
				t.Fatalf("values.yaml 缺少 tls 段（探针 scheme 无法跟随 tls.enabled）")
			}
			tlsMap["enabled"] = tc.tls
			rendered := render(t, tpl, values)

			var doc yaml.Node
			if err := yaml.Unmarshal([]byte(rendered), &doc); err != nil {
				t.Fatalf("渲染失败: %v", err)
			}
			schemes := probeSchemes(&doc)
			// **每个** httpGet 探针都必须显式写 scheme：漏写一处即默认 HTTP，
			// tls.enabled=true 时该探针就会 400（实测）。只断言「已有值都对」会漏掉漏写，
			// 所以这里必须比对**数量**。
			if len(schemes) != wantProbeCount {
				t.Fatalf("探针 scheme 数量 = %d，期望 %d（每个 httpGet 探针都必须显式写 scheme；"+
					"漏写即默认 HTTP，tls.enabled=true 时该探针会 400）：\n%s",
					len(schemes), wantProbeCount, numbered(rendered))
			}
			for _, s := range schemes {
				if s != tc.wantSch {
					t.Errorf("tls.enabled=%v 时探针 scheme 应为 %s，实际 %s", tc.tls, tc.wantSch, s)
				}
			}
		})
	}
}

// wantProbeCount 是本 chart 的 httpGet 探针数量（liveness + readiness）。
// 新增探针时同步上调——「漏写 scheme」正是要靠这个数量断言抓出来。
const wantProbeCount = 2

// probeSchemes 从渲染后的 YAML 里收集所有 httpGet 的 scheme 值。
func probeSchemes(n *yaml.Node) []string {
	var out []string
	var walk func(node *yaml.Node, inHTTPGet bool)
	walk = func(node *yaml.Node, inHTTPGet bool) {
		switch node.Kind {
		case yaml.DocumentNode:
			for _, c := range node.Content {
				walk(c, false)
			}
		case yaml.MappingNode:
			for i := 0; i+1 < len(node.Content); i += 2 {
				k := node.Content[i].Value
				v := node.Content[i+1]
				next := inHTTPGet
				if k == "httpGet" {
					next = true
				}
				if inHTTPGet && k == "scheme" {
					out = append(out, v.Value)
				}
				walk(v, next)
			}
		case yaml.SequenceNode:
			for _, c := range node.Content {
				walk(c, inHTTPGet)
			}
		}
	}
	walk(n, false)
	return out
}

// TestHelmChart_ResourcesSingleDefinition 锁定 resources 只有一处定义
// （变异：把硬编码块加回来 ⇒ 重复键检测红）。
func TestHelmChart_ResourcesSingleDefinition(t *testing.T) {
	t.Parallel()
	dep := readTemplate(t, "templates/deployment.yaml")
	if n := strings.Count(dep, "\n          resources:"); n != 1 {
		t.Fatalf("容器级 `resources:` 应恰好 1 处，实际 %d 处（重复定义 ⇒ 严格 YAML 解析失败 / --set 语义不明）", n)
	}
}

// numbered 给渲染结果加行号，便于失败时定位。
func numbered(s string) string {
	lines := strings.Split(s, "\n")
	var b strings.Builder
	for i, l := range lines {
		b.WriteString(strconv.Itoa(i + 1))
		b.WriteString(" | ")
		b.WriteString(l)
		b.WriteByte('\n')
	}
	return b.String()
}

// TestHelmChart_RendersContainerSecurityContext 锁定渲染后的容器安全上下文
// （2026-12，设计 §4.4）：`values.securityContext.container` 必须真的被渲染进容器，
// 而不是只躺在 values.yaml 里（「配置了但没接上」是本仓反复出现的缺陷形态）。
func TestHelmChart_RendersContainerSecurityContext(t *testing.T) {
	t.Parallel()
	rendered := render(t, readTemplate(t, "templates/deployment.yaml"), tmplValues(t))
	for _, want := range []string{
		"readOnlyRootFilesystem: true",
		"allowPrivilegeEscalation: false",
		"drop:",
		"mountPath: /tmp",
	} {
		if !strings.Contains(rendered, want) {
			t.Errorf("渲染后的 deployment 缺少 %q（安全上下文未接线？）\n%s", want, numbered(rendered))
		}
	}
}
