#!/usr/bin/env python3
# Copyright 2026 The Cocomhub Authors. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
"""blob-restore：按 `blob_chunk_missing` 事项，从**原始 URL**恢复缺失分块的数据。

背景（2026-12-04 真机）：某卷 28 个文件各缺 1 个数据分块（远端 blob 丢失，且未启用
`erasure` ⇒ 不可自愈）。这些文件的卷内 meta **已经保存**恢复所需的一切：

  - `extra.source_url`（或 `share_url`）：原始分享链接（keepshare / 磁力）；
  - `extra.authority_hash`（或 `share_hash`）：pikpak GCID（内容权威标识）；
  - `extra.checksum`：明文 **sha256**（恢复后必须逐字节一致）。

本工具把「事项清单 → 逐文件重传 → 校验 → 结论」做成可重复、可审计的一步：

  1. 读取事项（默认 `<storage_root>/meta/state/issues.json`，只取 `blob_chunk_missing`）；
  2. 逐条读卷内 meta，取出 `source_url` / `checksum` / `authority_hash`；
  3. `--apply` 时提交 cloud-download（**转存到同一路径 + 覆盖 + 期望 checksum + 完整性必须通过**）；
  4. 成功后再读 meta 校验 checksum，并跑 `volume trace --disk` 确认无 `blob_missing`；
  5. 输出逐文件结论（`restored` / `source_unavailable` / `checksum_mismatch` / `no_source_url`）。

关键安全约束（刻意写死，不做“聪明”的自动处理）：

  - **只覆盖请求里指定的那个 rel**（`--transfer-path`），绝不批量删除/位移其它对象；
  - **必须 checksum 一致**才算成功（`--expect-checksum` + 恢复后二次校验）；
  - 源不可用（分享失效/被截断）时**只记录原因**、不改数据、不乱重试 —— 该文件继续
    `needs_human`（人工换源），避免“看起来在修复”的假进展；
  - 默认 **dry-run**，必须显式 `--apply` 才动数据。

用法（在能访问 sproxy 的机器上，sclient 已配置）：

  # 1) 先看计划（不动数据）
  python3 tools/blob-restore/restore.py --volume baidu --limit 5

  # 2) 恢复单个文件（试点）
  python3 tools/blob-restore/restore.py --volume baidu --path 'jav/.../X.mp4' --apply

  # 3) 批量（建议配合 --limit 分批推进）
  python3 tools/blob-restore/restore.py --volume baidu --apply --limit 3 --out build/restore-report.json
"""

import argparse
import json
import os
import re
import subprocess
import sys

DEFAULT_ISSUES = os.path.expanduser("~/sproxy-local/data/meta/state/issues.json")


def run(cmd, timeout=0):
    """执行命令并返回 (rc, stdout+stderr)。timeout=0 表示不设超时。"""
    try:
        p = subprocess.run(cmd, capture_output=True, text=True, timeout=(timeout or None))
        return p.returncode, (p.stdout or "") + (p.stderr or "")
    except subprocess.TimeoutExpired:
        return 124, "timeout"
    except FileNotFoundError as e:
        return 127, "命令不存在: %s" % e


def decode_json_streams(raw):
    """`sclient meta --json` 输出可能是多个顶层 JSON（文件信息 + meta 详情）。"""
    dec = json.JSONDecoder()
    i, out = 0, []
    while i < len(raw):
        while i < len(raw) and raw[i] in " \n\r\t":
            i += 1
        if i >= len(raw):
            break
        try:
            obj, j = dec.raw_decode(raw, i)
        except ValueError:
            break
        out.append(obj)
        i = j
    return out


def meta_extra(sclient, volume, rel):
    """读卷内 meta，返回 (extra, size, checksum)。失败返回 ({}, 0, "")。"""
    rc, out = run([sclient, "meta", "%s:/%s" % (volume, rel), "--json"])
    if rc != 0:
        return {}, 0, ""
    extra, size, checksum = {}, 0, ""
    for obj in decode_json_streams(out):
        if not isinstance(obj, dict):
            continue
        if isinstance(obj.get("size"), int) and obj["size"] > 0:
            size = obj["size"]
        if isinstance(obj.get("checksum"), str) and obj["checksum"]:
            checksum = obj["checksum"]
        if isinstance(obj.get("extra"), dict):
            extra = obj["extra"]
    return extra, size, checksum


def issue_rels(issues_path, volume=None):
    """从 issues.json 取 blob_chunk_missing 的 rel（去 owner/user 前缀）。"""
    with open(issues_path, "r", encoding="utf-8") as f:
        items = json.load(f)
    if isinstance(items, dict):
        items = items.get("items") or items.get("Items") or []
    rels = []
    seen = set()
    for it in items:
        if str(it.get("kind")) != "blob_chunk_missing":
            continue
        if volume and str(it.get("volume")) != volume:
            continue
        p = str(it.get("path") or "")
        # 事项里的 path 是卷内 rel（`<owner>/<bucket>/...`），API 以 actor 为 owner ⇒ 去前缀。
        p = re.sub(r"^[^/]+/(user|cloud|archive|chunk|version|meta)/", "", p)
        if p and p not in seen:
            seen.add(p)
            rels.append(p)
    return rels


def verify(sclient, volume, rel, want_sha):
    """恢复后二次校验：meta checksum 一致 + trace --disk 无 blob_missing。"""
    _extra, _size, checksum = meta_extra(sclient, volume, rel)
    if want_sha and checksum.lower() != want_sha.lower():
        return False, "checksum_mismatch: meta=%s want=%s" % (checksum, want_sha)
    rc, out = run([sclient, "volume", "trace", "%s:/%s" % (volume, rel), "--disk"])
    if "blob_missing" in out:
        return False, "trace_still_missing"
    return True, "ok"


def restore_one(args, rel):
    extra, size, checksum = meta_extra(args.sclient, args.volume, rel)
    url = extra.get("source_url") or extra.get("share_url") or ""
    want = extra.get("checksum") or checksum
    gcid = extra.get("authority_hash") or extra.get("share_hash") or ""
    rec = {
        "path": rel,
        "size": size,
        "gcid": gcid,
        "checksum": want,
        "source_url": url,
        "status": "",
        "detail": "",
    }
    if not url:
        rec["status"] = "no_source_url"
        rec["detail"] = "meta 未保存 source_url/share_url（需从 sdserver 按 GCID 补齐）"
        return rec
    if not want:
        rec["status"] = "no_checksum"
        rec["detail"] = "meta 未保存 checksum ⇒ 无法验证恢复结果（拒绝盲目覆盖）"
        return rec
    if not args.apply:
        rec["status"] = "planned"
        return rec

    cmd = [
        args.sclient, "cloud-download", url,
        "--transfer-volume", args.volume,
        "--transfer-path", rel,
        "--transfer-overwrite",
        "--expect-checksum", want,
        "--integrity-must-pass",
        "--poll-interval", "%ds" % args.poll_interval,
    ]
    rc, out = run(cmd, timeout=args.timeout)
    tail = "\n".join([ln for ln in out.strip().splitlines()[-6:]])
    if rc != 0:
        # 源不可用（分享失效/被截断）是常见且**不可自动修复**的结论 ⇒ 原样记录，不改数据。
        rec["status"] = "source_unavailable"
        rec["detail"] = tail or "cloud-download failed"
        return rec
    ok, why = verify(args.sclient, args.volume, rel, want)
    if not ok:
        rec["status"] = "verify_failed"
        rec["detail"] = why
        return rec
    rec["status"] = "restored"
    rec["detail"] = "checksum 一致 + trace 无缺失"
    return rec


def main():
    ap = argparse.ArgumentParser(description="按 blob_chunk_missing 事项从原始 URL 恢复数据")
    ap.add_argument("--volume", default="baidu", help="卷名（默认 baidu）")
    ap.add_argument("--issues", default=DEFAULT_ISSUES, help="issues.json 路径")
    ap.add_argument("--sclient", default="sclient", help="sclient 可执行文件")
    ap.add_argument("--path", default="", help="只处理指定卷内 rel（跳过事项扫描）")
    ap.add_argument("--limit", type=int, default=0, help="最多处理 N 个（0 = 全部）")
    ap.add_argument("--apply", action="store_true", help="真正执行（默认 dry-run）")
    ap.add_argument("--timeout", type=int, default=3600, help="单文件 cloud-download 超时（秒）")
    ap.add_argument("--poll-interval", type=int, default=10, help="cloud-download 轮询间隔（秒）")
    ap.add_argument("--out", default="", help="把逐文件结论写成 JSON")
    args = ap.parse_args()

    rels = [args.path] if args.path else issue_rels(args.issues, args.volume)
    if args.limit > 0:
        rels = rels[: args.limit]
    if not rels:
        print("没有待恢复项（blob_chunk_missing = 0）")
        return 0

    print("模式: %s  卷: %s  待处理: %d" % ("APPLY" if args.apply else "dry-run", args.volume, len(rels)))
    results = []
    for i, rel in enumerate(rels, 1):
        rec = restore_one(args, rel)
        results.append(rec)
        print("[%d/%d] %-18s %s" % (i, len(rels), rec["status"], rel))
        if rec["detail"]:
            for ln in rec["detail"].splitlines()[:3]:
                print("        %s" % ln[:160])

    if args.out:
        with open(args.out, "w", encoding="utf-8") as f:
            json.dump(results, f, ensure_ascii=False, indent=2)
        print("报告: %s" % args.out)
    return 0


if __name__ == "__main__":
    sys.exit(main())
