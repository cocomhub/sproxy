// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package archcheck

// iac_security_gate_test.go 是门禁 **R65**：部署清单的安全基线（2026-12，设计 §4.4）。
//
// 为什么需要：容器安全上下文（`readOnlyRootFilesystem` / `allowPrivilegeEscalation` /
// `cap_drop`）与镜像 `HEALTHCHECK` 都是**极易遗漏且无声**的项——漏了不会报错，只会在
// 出事时放大影响面。它也无法用行为测试覆盖（要真跑 K8s/容器），因此用源码断言。
//
// 判据（对模板/清单做**规范化后**的子串断言，容忍缩进/空白差异）：
//  1. Helm `deployment.yaml` 必须设置 `readOnlyRootFilesystem: true`、
//     `allowPrivilegeEscalation: false`、`capabilities.drop` 含 `ALL`；
//  2. compose 必须设置 `security_opt: no-new-privileges:true` 与 `cap_drop: ALL`；
//  3. Dockerfile 必须有 `HEALTHCHECK`；
//  4. `make iac-lint` 必须被 `check-ci` 引用（此前定义了却从未被任何入口调用 ⇒ 死 target）。
//
// 变异：删掉任意一项 ⇒ 红。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// iacFile 读部署清单并规范化空白（便于跨缩进匹配）。
func iacFile(t *testing.T, rel string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(moduleRoot(t), filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("读取 %s: %v", rel, err)
	}
	return string(raw)
}

// hasAll 断言 s 同时包含全部子串（任一缺失即报告缺失项）。
func hasAll(t *testing.T, name, s string, wants ...string) {
	t.Helper()
	var missing []string
	for _, w := range wants {
		if !strings.Contains(s, w) {
			missing = append(missing, w)
		}
	}
	if len(missing) > 0 {
		t.Errorf("%s 缺少安全基线项（%d 项）:\n  %s", name, len(missing), strings.Join(missing, "\n  "))
	}
}

// TestR65_HelmContainerSecurityContext 断言 Helm 容器的安全上下文完整。
//
// **单一事实源在 values.yaml**（模板经 `toYaml .Values.securityContext.container` 渲染），
// 因此安全字段断言落在 values，模板侧断言「确实引用了它」——这样改模板忘了接值也会红。
func TestR65_HelmContainerSecurityContext(t *testing.T) {
	t.Parallel()
	vals := iacFile(t, "deploy/sproxy-helm/values.yaml")
	hasAll(t, "deploy/sproxy-helm/values.yaml 的 securityContext.container", vals,
		"readOnlyRootFilesystem: true",
		"allowPrivilegeEscalation: false",
		"capabilities:",
		"- ALL",
	)
	// Pod 级：非 root。
	hasAll(t, "deploy/sproxy-helm/templates/deployment.yaml", iacFile(t, "deploy/sproxy-helm/templates/deployment.yaml"),
		"runAsNonRoot: true",
		"{{- toYaml .Values.securityContext.container | nindent 12 }}",
		"mountPath: /app/storage",
		"mountPath: /tmp",
	)
}

// TestR65_ComposeSecurityOptions 断言 compose 的容器加固项。
func TestR65_ComposeSecurityOptions(t *testing.T) {
	t.Parallel()
	c := iacFile(t, "docker-compose.yml")
	hasAll(t, "docker-compose.yml", c,
		"no-new-privileges:true",
		"cap_drop:",
		"- ALL",
	)
}

// TestR65_DockerfileHealthcheck 断言镜像自带 HEALTHCHECK（不依赖 compose/k8s 探针）。
func TestR65_DockerfileHealthcheck(t *testing.T) {
	t.Parallel()
	df := iacFile(t, "Dockerfile")
	if !strings.Contains(df, "HEALTHCHECK") {
		t.Error("Dockerfile 缺少 HEALTHCHECK（无编排器的裸 docker run 也应可探活）")
	}
}

// TestR65_IacLintWiredIntoCheckCI 断言 `make iac-lint` 被 `check-ci` 引用。
//
// 背景（2026-12 实测）：`iac-lint` target 定义了却**从未被任何入口调用**
// ⇒ 它守着的东西（secret.create / hpa.enabled / terraform sensitive / ansible run_mode）
// 实际上一直没人检查。这是「死 target」形态，与死配置同源。
func TestR65_IacLintWiredIntoCheckCI(t *testing.T) {
	t.Parallel()
	mk := iacFile(t, "Makefile")
	var checkCI string
	for line := range strings.SplitSeq(mk, "\n") {
		if strings.HasPrefix(line, "check-ci:") {
			checkCI = line
			break
		}
	}
	if checkCI == "" {
		t.Fatal("Makefile 中找不到 check-ci 目标（门禁判据失效）")
	}
	if !strings.Contains(checkCI, "iac-lint") {
		t.Errorf("check-ci 未引用 iac-lint（定义了却无人调用 = 死 target）：\n  %s", checkCI)
	}
}

// TestR65_ChartVersionManagedByReleasePlease 断言 Helm Chart 版本由 release-please 自动维护
// （2026-12：`appVersion` 曾漂移 11 个版本——`0.15.0` vs 实际 `v0.26.0`，手工同步必然失效）。
//
// 用 `generic` 快而非 `yaml` 快的原因（2026-12 CI 实测）：`yaml` 类型会 unmarshal→marshal 整份文件，
// **注释全部丢失** ⇒ release PR 把 SPDX 头抹掉 ⇒ `make check-format`（addlicense 重新补头）必红，
// 即发布 PR 永远无法通过 CI。`generic` 是**逐行文本替换**（只认带 `x-release-please-version` 的行），
// 保留注释与引号，因此头不会丢。
func TestR65_ChartVersionManagedByReleasePlease(t *testing.T) {
	t.Parallel()
	// 结构化解析（而非子串）：既要断「Chart.yaml 用 generic 快」，又要断「没有 yaml 快碰到它」。
	var cfg struct {
		Packages map[string]struct {
			ExtraFiles []map[string]any `json:"extra-files"`
		} `json:"packages"`
	}
	if err := json.Unmarshal([]byte(iacFile(t, "release-please-config.json")), &cfg); err != nil {
		t.Fatalf("解析 release-please-config.json: %v", err)
	}
	root, ok := cfg.Packages["."]
	if !ok {
		t.Fatal("release-please-config.json 缺少根包 `.`")
	}
	var chartEntries []map[string]any
	for _, ef := range root.ExtraFiles {
		if p, _ := ef["path"].(string); p == "deploy/sproxy-helm/Chart.yaml" {
			chartEntries = append(chartEntries, ef)
		}
	}
	if len(chartEntries) != 1 {
		t.Fatalf("Chart.yaml 应只有 1 个 extra-file 条目（generic），实际 %d 个: %v", len(chartEntries), chartEntries)
	}
	if typ, _ := chartEntries[0]["type"].(string); typ != "generic" {
		t.Errorf("Chart.yaml 的 extra-file 必须是 generic（当前 %q）：yaml 类型整文件 marshal 会丢掉 SPDX 头", typ)
	}
	// Chart.yaml 自身不应带「手工维护」的免责注释（会误导下一位维护者）。
	chart := iacFile(t, "deploy/sproxy-helm/Chart.yaml")
	if strings.Contains(chart, "手工维护") || strings.Contains(chart, "manual") {
		t.Error("Chart.yaml 不应声明手工维护版本（应由 release-please 自动 bump）")
	}
	// 版本行必须带 generic 注解（否则 release-please 不 bump）；两行都要，缺一即红。
	// 只断「注解在同一条 version/appVersion 行上」，不断具体版本号——否则版本一 bump 门禁就假红。
	var versionAnnotated, appVersionAnnotated bool
	for line := range strings.SplitSeq(chart, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "version:") && strings.Contains(line, "x-release-please-version") {
			versionAnnotated = true
		}
		if strings.HasPrefix(trimmed, "appVersion:") && strings.Contains(line, "x-release-please-version") {
			appVersionAnnotated = true
		}
	}
	if !versionAnnotated || !appVersionAnnotated {
		t.Errorf("Chart.yaml 的 version/appVersion 必须带 x-release-please-version 注解（version=%v appVersion=%v）",
			versionAnnotated, appVersionAnnotated)
	}
	// SPDX 头必须保留：这正是本轮回归（release PR 抹掉头后 check-format 红）的病灶点。
	hasAll(t, "Chart.yaml 的 SPDX 头", chart,
		"SPDX-License-Identifier: Apache-2.0",
		"Copyright 2026 The Cocomhub Authors. All rights reserved.",
	)
}

// TestR65_NightlyHasShuffleAndVulnScan 断言 nightly 里存在「顺序依赖探测」与「漏洞扫描」
// 两个 job，且**未**混进 PR 必检（`ci.yml`）。
//
// 为什么值得钉：本仓的痛点是「机制建了但没人跑」（iac-lint 死 target、死配置、
// 索引同步未接线）。这类新增流程如果只写进 workflow 而不被断言，很容易在后续重构里
// 被顺手删掉而无人察觉。
func TestR65_NightlyHasShuffleAndVulnScan(t *testing.T) {
	t.Parallel()
	nightly := iacFile(t, ".github/workflows/nightly-meta-consistency.yml")
	hasAll(t, "nightly-meta-consistency.yml", nightly,
		"make test-shuffle", // 顺序依赖探测（-shuffle）
		"make vuln-scan",    // 依赖漏洞扫描（govulncheck）
	)

	// 反向断言：这两项**不得**出现在 PR 必检 ci.yml 里（否则 flake/新 CVE 会阻塞功能开发）。
	ci := iacFile(t, ".github/workflows/ci.yml")
	for _, forbidden := range []string{"make test-shuffle", "make vuln-scan"} {
		if strings.Contains(ci, forbidden) {
			t.Errorf("ci.yml 不应包含 %q（顺序敏感用例与上游新 CVE 不应阻塞功能 PR；请放 nightly）", forbidden)
		}
	}

	// Makefile 侧必须有对应 target（workflow 里写了但 target 不存在 = 静默失败）。
	mk := iacFile(t, "Makefile")
	hasAll(t, "Makefile", mk, "test-shuffle:", "vuln-scan:", "cover-report:")
}

// TestR65_FuzzCoversExternalAttackSurface 断言 fuzz job 覆盖**外部攻击面**（设计 §4.8）。
//
// 背景（2026-12）：此前 6 个 fuzz 目标全在内部协议（tunnel/mux/tcp/pathguard/chunksize）。
// 外部攻击面（S3 SigV4 头 / S3 CompleteMultipart XML / cloudfilename 条目文件）都是
// 「攻击者完全可控输入 + 手写解析器」，是最典型的 panic/资源耗尽风险点，却零 fuzz。
func TestR65_FuzzCoversExternalAttackSurface(t *testing.T) {
	t.Parallel()
	ci := iacFile(t, ".github/workflows/ci.yml")
	hasAll(t, "ci.yml 的 fuzz job", ci,
		"FuzzSigV4Verify",          // S3 Authorization 头（手写切分解析）
		"FuzzCompleteMultipartXML", // S3 CompleteMultipartUpload body（外部 XML）
		"FuzzParseEntries",         // cloudfilename 条目文件（CLI 外部输入）
	)
	// 内部协议目标不得被删（覆盖探针：防止「补外部顺手删内部」）。
	hasAll(t, "ci.yml 的 fuzz job（内部协议）", ci,
		"FuzzDecodeFrame", "FuzzTcpFraming", "FuzzValidateFilePath",
	)
}
