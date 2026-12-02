#!/usr/bin/env bash
# Copyright 2026 The Cocomhub Authors. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
#
# config-audit.sh — 配置字段「声明 ↔ 读取」对账：找出声明了 yaml tag 但生产代码
# 从不读取的字段（死配置）。
#
# 为什么需要它（docs/designs/2026-12-02-infrastructure-hardening.md §3）：400+ 配置
# 字段的**声明**集中在 pkg/server/config/*.go，**读取**散落全仓，两者之间没有编译器
# 约束 ⇒ 字段可以不生效而文档照样承诺其行为（B4 实测 4 个真死：apdex_threshold /
# cluster.index_resync_interval / notify.channels.webhook.clock_skew / ai.search.topk）。
#
# 判据（与设计文档 §3 同源）：
#   1. 从 pkg/server/config/*.go 抽 `<GoField> <Type> \`... yaml:"<name>" ...\`` 三元组；
#   2. 用 **Go 字段名**（不是 yaml 名）做 `git grep -nE '\.<GoField>\b'`——
#      yaml 名与字段名不机械对应（`auto_tls` → `AutoTLS`、`allow_ips` → `AllowIPs`），
#      按 yaml 名反推字段名会产生大量**假阳性**（实测 440 字段里假报 69 个）。
#   3. 排除 pkg/server/config/ 自身（声明处）与 `_test.go`（测试不算生产读取）；
#   4. 外部读取点 = 0 ⇒ 候选死配置。
#
# **为什么是报告而不是门禁**（AGENTS.md「门禁只能减少不能新增」）：默认 exit 0 只输出
# 报告；`--strict` 供人工按需使用，不接进 CI 必检。
#
# 已知豁免（读取形态不是 `.Field`）：scripts/config_audit_aliases.tsv
#
# 用法：
#   scripts/config-audit.sh                 # 报告（exit 0）
#   scripts/config-audit.sh --strict        # 有死配置则 exit 1
#   scripts/config-audit.sh --verbose       # 逐字段打印读取点数量
#   scripts/config-audit.sh --field <GoField>   # 只查单个字段（调试用）

set -uo pipefail

STRICT=0
VERBOSE=0
ONE_FIELD=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --strict) STRICT=1 ;;
    --verbose) VERBOSE=1 ;;
    --field)
      ONE_FIELD="${2:-}"
      [[ -z "$ONE_FIELD" ]] && {
        echo "FAIL: --field 需要一个 Go 字段名" >&2
        exit 2
      }
      shift
      ;;
    -h | --help)
      sed -n '5,34p' "$0" | sed 's/^# \{0,1\}//'
      exit 0
      ;;
    *)
      echo "FAIL: 未知参数 $1" >&2
      exit 2
      ;;
  esac
  shift
done

REPO_ROOT="$(git rev-parse --show-toplevel 2>/dev/null)" || {
  echo "FAIL: 不在 git 仓库内" >&2
  exit 2
}
cd "$REPO_ROOT" || exit 2

CONFIG_DIR="pkg/server/config"
ALIAS_FILE="scripts/config_audit_aliases.tsv"

if [[ ! -d "$CONFIG_DIR" ]]; then
  echo "FAIL: 找不到 $CONFIG_DIR（请在 sproxy 仓库根执行）" >&2
  exit 2
fi

# 声明侧抽取：只取**同一行**同时含 Go 字段名、类型与 yaml tag 的字段声明。
# 该形态覆盖本仓全部结构体字段（含嵌入结构体字段与 slice/map 类型）。
declared="$(grep -hE '^[[:space:]]+[A-Z][A-Za-z0-9_]*[[:space:]]+[^`]*`[^`]*yaml:"[^"]+"' "$CONFIG_DIR"/*.go 2>/dev/null |
  sed -E 's/^[[:space:]]+([A-Z][A-Za-z0-9_]*).*yaml:"([^"]+)".*/\1\t\2/' | sort -u)"

# 声明侧为空 = 脚本会空转出「全绿」（scripts/check-test-files.sh 的历史假绿正是这一类）
# ⇒ fail-closed。
if [[ -z "$declared" ]]; then
  echo "FAIL: 从 $CONFIG_DIR 抽不到任何带 yaml tag 的字段声明（脚本会空转，拒绝出报告）" >&2
  exit 2
fi

# 豁免清单：Go 字段名<TAB>理由
declare -A aliased=()
if [[ -f "$ALIAS_FILE" ]]; then
  while IFS=$'\t' read -r name reason || [[ -n "${name:-}" ]]; do
    name="${name%%#*}"
    name="$(echo "$name" | xargs)"
    [[ -z "$name" ]] && continue
    aliased["$name"]="$reason"
  done <"$ALIAS_FILE"
fi

count_refs() {
  # 生产外部读取点：`.Field` 形态，排除声明目录与测试文件。
  # --untracked：新加但还没 git add 的 Go 文件也必须扫（否则「刚写的接线」被当成不存在；
  # 实测踩到：slo 装配写在未跟踪文件里 ⇒ 误报 Steps 为死配置）。
  git grep --untracked -nE "\.$1\b" -- '*.go' 2>/dev/null |
    grep -v "^${CONFIG_DIR}/" | grep -v '_test\.go:' | grep -c .
}

total=0
exempt=0
dead=0
dead_list=()
while IFS=$'\t' read -r field yaml_name; do
  [[ -z "${field:-}" ]] && continue
  if [[ -n "$ONE_FIELD" && "$field" != "$ONE_FIELD" ]]; then
    continue
  fi
  total=$((total + 1))
  refs="$(count_refs "$field")"
  [[ "$VERBOSE" == "1" ]] && printf '%-32s %-40s refs=%s\n' "$field" "$yaml_name" "$refs"
  if [[ "$refs" -gt 0 ]]; then
    continue
  fi
  if [[ -n "${aliased[$field]:-}" ]]; then
    exempt=$((exempt + 1))
    [[ "$VERBOSE" == "1" ]] && printf '  ↑ 豁免：%s\n' "${aliased[$field]}"
    continue
  fi
  dead=$((dead + 1))
  dead_list+=("$field ($yaml_name)")
done <<<"$declared"

echo "config-audit: 声明字段 ${total} 个｜豁免 ${exempt} 个｜生产外部读取点=0 的 ${dead} 个"

if [[ "$dead" -gt 0 ]]; then
  echo
  echo "疑似死配置（配置改了也不生效）："
  for item in "${dead_list[@]}"; do
    echo "  - $item"
  done
  echo
  echo "处置（二选一，判据见设计文档 §3）："
  echo "  漏实现 ⇒ 接线（有完整实现+单测、只缺生产调用点，B4 的 3 项都是这一类）"
  echo "  无效内容 ⇒ 删字段 + 删 docs/config.md 对应行（B4 的 clock_skew）"
  echo "  由非 \`.Field\` 形态读取的 ⇒ 登记 $ALIAS_FILE（Go字段名<TAB>理由）"
  if [[ "$STRICT" == "1" ]]; then
    exit 1
  fi
fi

exit 0
