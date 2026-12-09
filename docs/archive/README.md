<!--
Copyright 2026 The Cocomhub Authors. All rights reserved.
SPDX-License-Identifier: Apache-2.0
-->

# 历史经验归档（Archive）

> 本目录存放已实现功能与历史过程的**经验沉淀**（非现行事实源）。
> 现行事实源：`docs/` 根级文档（api / architecture / cli / config / deploy / tunnel / mesh-testing）、
> `AGENTS.md`、`README.md` 与代码本身。
> 归档内容按**功能维度**提炼，记录「当时怎么做的、踩过什么坑、哪些判断仍然有效」，
> 供后续开发与代码审查参考，不代表当前实现细节。

## 目录

- [协作与实施规则](./agent-operating-rules.md) — 用户明示的操作要求、已确认设计决策、实施踩坑与验证手法（2026-09-20 自 learnings 移入）
- [CI 与合并流程](./ci-merge-process.md) — ruleset 必检项、Benchmark 超时处置、合并后删分支、推送 https（原 `2026-09-13-ci-merge-process.md` 移入）
- [Benchmark I/O 塌陷根因与处置](./benchmark-ci-timeout-disk-io.md) — 夹具写盘把 runner 磁盘带宽写进计时路径的取证、三形态、进程外看门狗（原 `2026-09-15-benchmark-ci-timeout-disk-io.md` 移入）
- [提交前 make build（go fix）教训](./gofix-before-pr.md) — 10 文件残留 stdlib 现代化的根因与防再发（原 `2026-09-18-gofix-before-pr.md` 移入）
- [代码审查经验总结](./code-review.md) — 跨 10+ 轮 pkg/client / pkg/server 审查沉淀的问题模式、流程方法论与测试最佳实践（含 `build/` 早期学习记录与子代理开发纪律）
- [组网与传输演进](./mesh-evolution.md) — mesh 完全组网（阶段 2–4）子任务复盘：mDNS/DHT/SOCKS5/UDP/TCP relay/联邦/虚拟 IP/文件同步
- [架构决策与协议选择](./architecture-decisions.md) — 分层架构评估、协议取舍、跨墙场景分析、过度设计识别
- [Benchmark 与 CI 稳定性](./benchmark-ci.md) — benchmark 夹具 I/O 塌陷取证、go test -timeout 对 benchmark 无效、进程外看门狗方案（概要版）

> 说明：`docs/superpowers/learnings/` 目录已于 2026-09-20 移除（4 份内容移入本目录上述文件），原路径已删除。
> 权威文档与代码引用已全部改指向本目录。`docs/testing/virtual-time-conversions.md`（固定等待清理台账，被 R14 门禁引用）仍保留原路径。

## 统一卷模型（2026-10-28）

- [unified-volume-model.md](./unified-volume-model.md) — 按用途封装的本地卷 + 唯一取卷入口（StorageVolume/VolumeView）的决策与踩坑

## 下载续传与弱网（2026-11）

- [download-resume-weak-network.md](./download-resume-weak-network.md) — 弱网大文件下载失败三根因（整请求 Timeout / `--resume` 空操作 / CLI 刷 Usage）与 sidecar 续传口径
- [stream-write-deadline.md](./stream-write-deadline.md) — **服务端** `server_timeouts.write` 掐断长时流式响应（下载/隧道/SSE）的根因与滑动写截止修复（含真实 A/B E2E）

## 门禁棘轮削减（2026-11）

- [gate-ratchet-reduction.md](./gate-ratchet-reduction.md) — 全部门禁棘轮可降性逐条分析、批次 1 交付、批次 2+ 计划与 5 个待裁定决策点（含 R27/R28/R46/R51/R57/R18 的具体降幅与风险）

## 数据面删除/并发/账本硬化（2026-12）

- [data-plane-hardening-lessons.md](./2026-12-09-data-plane-hardening-lessons.md) — 删除顺序（数据 → meta）、
  deleting 栅栏与锁外删除、回收站/会话清理、短读 500、搜索索引直读、账本稳定身份与旧 shard 合并、
  R6/R21/R22/R27/R78 门禁踩坑与脱敏纪律。

## 存储/缓存优化决策（2026-12）

- [2026-12-09-storage-cache-optimization-decisions.md](./2026-12-09-storage-cache-optimization-decisions.md) — P0/P1/P2 已交付；
  搜索预热/快照、父目录 fsync、secretdata 内层缓存的剩余决策、重启条件与真机验证口径。
