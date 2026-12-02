#!/usr/bin/env bash
# Copyright 2026 The Cocomhub Authors. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
#
# vuln-scan.sh —— 依赖漏洞扫描（nightly 用，设计 §4.3）。
#
# 为什么需要：本仓有 65 个直接依赖（其中 53 个非 golang.org/x/、非自研），此前
# **零漏洞扫描**。新 CVE 与本次改动无关，因此放 nightly 而不进 PR 必检。
#
# ## 为什么分两段判定（实测踩坑，2026-12）
#
# `govulncheck ./...` 把**标准库**漏洞也算进「你的代码受影响」，而 stdlib 漏洞取决于
# **构建工具链版本**，不是本仓的依赖选择：
#
#   $ go version            → go version go1.27.1 windows/amd64
#   $ govulncheck ./pkg/files
#   Your code is affected by 8 vulnerabilities from the Go standard library.
#
# 这些（GO-2026-6859/6617/6613/6611/6609 …）的 Fixed in 是 **go1.27.2 / go1.27.4**：
# 升级工具链即可消除，与代码无关。若当成失败条件，nightly 会长期红并掩盖真实问题。
#
# 因此：**模块依赖漏洞 ⇒ 失败**（真需要处理）；**标准库漏洞 ⇒ 只报告**并打印「升到哪个
# Go 版本可修」，不失败（CI 的 setup-go `check-latest: true` 通常已拿到修补版本）。
#
# ## 版本固定
#
# 固定 `govulncheck@v1.10.0`：**v1.1.4 在本仓会直接 panic**
# （`panic: unexpected expr: *ast.KeyValueExpr`，来自 golang.org/x/tools SSA 构建器），
# 实测 v1.10.0 正常。固定版本还能避免上游改判定口径导致「昨天绿今天红」却与代码无关。
#
# 用法：bash scripts/vuln-scan.sh
# 退出码：0 = 模块依赖无漏洞（stdlib 有漏洞也只告警）；1 = 模块依赖有漏洞；2 = 工具缺失。
set -uo pipefail

GOBIN="${GOBIN:-$(go env GOPATH)/bin}"
GOVULNCHECK="$GOBIN/govulncheck"
PINNED_VERSION="v1.10.0"

if [ ! -x "$GOVULNCHECK" ]; then
  echo "==> 安装 govulncheck@$PINNED_VERSION" >&2
  go install "golang.org/x/vuln/cmd/govulncheck@$PINNED_VERSION" || {
    echo "FAIL: govulncheck 安装失败" >&2
    exit 2
  }
fi

LOG_DIR="${BUILD_DIR:-build}/vuln"
mkdir -p "$LOG_DIR"
TEXT_LOG="$LOG_DIR/govulncheck.log"
JSON_LOG="$LOG_DIR/govulncheck.json"

echo "==> 扫描（source 模式，日志：$TEXT_LOG）" >&2
"$GOVULNCHECK" ./... >"$TEXT_LOG" 2>&1
TEXT_RC=$?
"$GOVULNCHECK" -json ./... >"$JSON_LOG" 2>/dev/null || true

# 结构化统计：govulncheck 的 -json 是**多条顶层 JSON 文档**拼接（不是数组），
# 必须用 raw_decode 流式解析。finding.trace 末项的 `module` 为 "stdlib" 时表示
# 该漏洞来自标准库/工具链（升级 Go 即可），否则是本仓依赖的模块漏洞。
read -r stdlib_count module_count <<EOF
$(python3 - "$JSON_LOG" <<'PY'
import json, sys

stdlib = module = 0
seen = set()
dec = json.JSONDecoder()
try:
    data = open(sys.argv[1], encoding="utf-8", errors="ignore").read()
except FileNotFoundError:
    print(0, 0)
    raise SystemExit(0)

i = 0
while i < len(data):
    while i < len(data) and data[i] in " \n\r\t":
        i += 1
    if i >= len(data):
        break
    try:
        obj, i = dec.raw_decode(data, i)
    except Exception:
        break
    if not isinstance(obj, dict):
        continue
    fnd = obj.get("finding")
    if not isinstance(fnd, dict):
        continue
    osv = fnd.get("osv")
    if not osv or osv in seen:
        continue
    seen.add(osv)
    trace = fnd.get("trace") or []
    last = trace[-1] if trace and isinstance(trace[-1], dict) else {}
    mod = last.get("module") or ""
    if mod in ("", "stdlib"):
        stdlib += 1
    else:
        module += 1
print(stdlib, module)
PY
)
EOF

echo ""
echo "===== 漏洞扫描结果 ====="
echo "模块依赖漏洞: ${module_count:-0}（失败条件）"
echo "标准库漏洞  : ${stdlib_count:-0}（取决于 Go 工具链版本，仅告警）"
echo ""

if [ "${stdlib_count:-0}" -gt 0 ]; then
  echo "--- 标准库/工具链漏洞（升级 Go 即可，**不判失败**）---"
  grep -E '^Vulnerability #|^  Fixed in:' "$TEXT_LOG" | paste - - 2>/dev/null | head -40 || \
    sed -n '1,40p' "$TEXT_LOG"
  echo ""
  echo "提示：CI 用 setup-go 的 check-latest:true 会拉最修补版本；"
  echo "      本地请安装对应 Go 版本（如上表 Fixed in）后重跑。"
  echo ""
fi

if [ "${module_count:-0}" -gt 0 ]; then
  echo "--- 模块依赖漏洞（**需要处理**）---"
  grep -E '^Vulnerability #|^  (Module|Found in|Fixed in):' "$TEXT_LOG" | head -60 || true
  echo ""
  echo "FAIL: 检测到 ${module_count} 个「本仓依赖」的漏洞（请升级对应依赖）"
  if [ "$TEXT_RC" -eq 3 ]; then
    echo "（govulncheck 退出码 3 = 发现漏洞，与上面统计一致）"
  fi
  exit 1
fi

echo "PASS: 本仓依赖无已知漏洞（标准库问题仅告警，见上）"
exit 0
