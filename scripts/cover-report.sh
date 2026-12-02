#!/usr/bin/env bash
# Copyright 2026 The Cocomhub Authors. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
#
# cover-report.sh —— **per-package 覆盖率报告**（2026-12，设计 §4.1）。
#
# 为什么要它：`make cover-check` 只有**全局**阈值（70%），全局 ~79% 会把
# `pkg/server/enclosure` 27.9% / `pkg/server/federation` 27.7% 这类极低包掩盖掉。
# 本脚本**不是门禁**（按项目规则「门禁只能减少不能新增」），只把低覆盖包显式列出，
# 让补测有明确目标；CI nightly 里跑并把表格贴进 job summary。
#
# 用法：
#   bash scripts/cover-report.sh                 # 现算（全量 go test -cover，慢）
#   bash scripts/cover-report.sh -reuse          # 复用已有 build/cover.out
#   COVER_REPORT_THRESHOLD=60 bash scripts/cover-report.sh   # 列出 < 60% 的包
#
# 退出码：0 恒成功（**不是门禁**）；采集失败或参数错误为 1/2。
set -uo pipefail

BUILD_DIR="${BUILD_DIR:-build}"
PROFILE="$BUILD_DIR/cover.out"
THRESHOLD="${COVER_REPORT_THRESHOLD:-60}"
REUSE=0

while [ $# -gt 0 ]; do
  case "$1" in
    -reuse) REUSE=1; shift ;;
    -threshold) THRESHOLD="$2"; shift 2 ;;
    -h|--help) sed -n '3,18p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) echo "未知参数: $1" >&2; exit 2 ;;
  esac
done

if [ "$REUSE" != "1" ]; then
  echo "==> 采集覆盖率（全量，可能需要几分钟）…" >&2
  mkdir -p "$BUILD_DIR"
  go test -count=1 -coverprofile="$PROFILE" ./... >/dev/null 2>&1 || {
    echo "FAIL: go test 失败（保留 $PROFILE 供排查）" >&2
    exit 1
  }
fi

if [ ! -f "$PROFILE" ]; then
  echo "FAIL: 找不到 $PROFILE（先不带 -reuse 跑一次）" >&2
  exit 1
fi

# 按包聚合：go tool cover -func 逐函数给出百分比；按**函数数加权**求包均值
# （够用于「找出明显偏低的包」；精确口径用 make cover-html）。
# 输出：低覆盖包按覆盖率**升序**（最差优先），最后给全局值与统计。
go tool cover -func="$PROFILE" | awk -v th="$THRESHOLD" '
  /^total:/ { total = $NF; next }
  NF < 3 { next }
  {
    pct = $NF
    sub(/%$/, "", pct)
    if (pct !~ /^[0-9.]+$/) next
    loc = $1
    sub(/:[0-9]+:$/, "", loc)
    n = split(loc, parts, "/")
    if (n < 2) next
    pkg = parts[1]
    for (i = 2; i < n; i++) pkg = pkg "/" parts[i]
    sum[pkg] += pct
    cnt[pkg]++
  }
  END {
    bad = 0
    for (p in sum) {
      avg = sum[p] / cnt[p]
      if (avg < th) {
        bad++
        pkgname[bad] = p
        pkgavg[bad] = avg
        pkgcnt[bad] = cnt[p]
      }
    }
    for (i = 2; i <= bad; i++) {
      a = pkgavg[i]; b = pkgname[i]; c = pkgcnt[i]
      j = i - 1
      while (j >= 1 && pkgavg[j] > a) {
        pkgavg[j+1] = pkgavg[j]; pkgname[j+1] = pkgname[j]; pkgcnt[j+1] = pkgcnt[j]
        j--
      }
      pkgavg[j+1] = a; pkgname[j+1] = b; pkgcnt[j+1] = c
    }
    hdr1 = "PACKAGE（低覆盖优先）"
    hdr2 = "----------"
    printf "%-58s %8s %6s\n", hdr1, "COVER%", "FUNCS"
    printf "%-58s %8s %6s\n", hdr2, "------", "-----"
    for (i = 1; i <= bad; i++) printf "%-58s %7.1f%% %6d\n", pkgname[i], pkgavg[i], pkgcnt[i]
    print ""
    printf "全局覆盖率: %s\n", (total == "" ? "n/a" : total)
    printf "低于 %s%% 的包: %d 个（**非门禁**，仅用于定位补测目标）\n", th, bad
  }
'
