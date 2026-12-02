<!--
Copyright 2026 The Cocomhub Authors. All rights reserved.
SPDX-License-Identifier: Apache-2.0
-->

# CI 耗时治理总结（2026-11-25 ~ 12-02）

> 本文是 8 轮优化的**收口总结**：整体效果、每轮数据、当前瓶颈、以及被数据否决的候选。
> 逐轮细节与取证命令见 [`docs/testing/ci-critical-path.md`](./ci-critical-path.md)。

## 1. 整体效果

**主指标：workflow wall clock（run 创建 → 最后一个 job 结束）**

| 阶段 | 样本 | wall 中位数 | 相对基线 |
| --- | --- | --- | --- |
| **基线**（11-25 ~ 12-01 09:00） | 234 | **830s（13m50s）** | — |
| #1419 注入短窗口 + 重包拆 job | 34 | 856s | ±0（被排队盖住） |
| #1431 fuzz 拆 job + 子模块/lint 并行 | 31 | **604s** | **−27%** |
| #1439 UI e2e 复用进程级 browser | 11 | 555s | −33% |
| #1444 + #1448 heavy / e2e 拆两段 | 30 | 539s | −35% |
| #1457 cache/server 拆 + #1460 Build 合一 | 6 | **494s（8m14s）** | **−40%** |

- **最优单 run：400s**（12-02 07:17）；**最新常态：444–594s**。
- 注意 #1419 后中位数**没动**（856s）：那一轮的收益（单例 −341s）当场被**并发排队**吃掉 ——
  这也是后来把方向转向「减少 job 实例 / 缩短 `max(needs)`」的原因（见 §3）。

**成本指标：每 run 的 runner-minutes**

| 阶段 | runner-min 中位数 |
| --- | --- |
| 基线 | **67.8 min** |
| 最新 | **64.4 min**（−5%） |

⇒ wall 降 40% 而 runner-min 只降 5%：多数轮次是「**用更多并行机器换 wall**」（本仓是 public repo，
runner 免费且不计配额，这个交换是值得的；若将来私有化按分钟计费，需要重新权衡，见 §4）。

**稳定性（没有为了快而放松门禁）**

| 指标 | 基线 | 最新 |
| --- | --- | --- |
| 近 100 run 的 failure 数 | — | **3**（历史 300 run 共 24 次，多为已知 flake） |
| master 近 100 run failure | — | **3**（UI E2E 1 / Test-ubuntu 1 / Test-windows 1，各 1 次） |
| 覆盖/门禁强度 | — | 不变（新增 2 个 flake 修复、删 1 处重复步骤，见 §2） |

## 2. 逐轮做了什么（只列有效项）

| PR | 手段 | 关键数据 | 结果 |
| --- | --- | --- | --- |
| **#1419** | ① 测试注入短窗口（baidupcs 290s→5s、secretdata 50s→2.7s / 33s→2.9s）② 重包从 test job 拆出 ③ dependabot `groups`+limit 3 ④ 去 `check-latest` ⑤ 删无用 artifact/arm64 矩阵 | 关键路径 857s→**559s**（单 run 独占时） | ✅ 合并 |
| **#1431** | fuzz 拆独立 job；`test-cover-all` / `lint-all` 改 `xargs -P3`（子模块 262s→107s、lint 76s→45s） | chaos 244s→**44s** | ✅ 合并 |
| **#1439** | UI e2e 进程级共享 Playwright+Chromium，每用例独立 `BrowserContext` | 本机 605s→**258s**；CI UI e2e 388s→**233s**；变异（共享 context）⇒ 7 例红 | ✅ 合并 |
| **#1444** | `Test Heavy` 拆 secretdata / cache+server 两段 | 先验证「包级并行已饱和」（sum 913s vs wall 466s） | ✅ 合并 |
| **#1448** | e2e 拆 CLI/rest 两段；**顺手修掉 chaos 在两个 job 重复跑**（windows 白跑 168s） | 本机 198s→103s/146s | ✅ 合并 |
| **#1457** | cache 与 server 拆开 | 合跑 172s ≈ 63+116（同 runner 不重叠）⇒ 拆成两 job | ✅ 合并 |
| **#1460** | Build 矩阵 3 job → 1 | 发现 `build-all` 用 `RAW_GO`（无 GOOS）⇒ 三个 job 都在编 host，白跑 2 遍 | ✅ 合并 |
| **#1480** | 删 `test`/`test-windows` 里重复的 `go vet` | 证明 golangci-lint(govet+shadow) 覆盖它，且**在 ubuntu 上也分析 `_windows.go`** | ✅ 合并 |

## 3. 当前瓶颈（数据）

**单 run 独占时已接近下界**：

| 指标 | 值 |
| --- | --- |
| 中位 wall | 492s |
| 中位下界 = `max(needs 结束) + Sonar 自身` | 472s |
| 中位「超出下界」= 排队 | **4s** |

**下界由谁决定**（30 个 run 统计，决定 Sonar 启动点的 job）：

| job | p50 | 决定次数 |
| --- | --- | --- |
| `Test Sub-Modules (cmd + ext + hub + mesh)` | 224s | **16** |
| `Test Heavy (race)`（单包 secretdata） | 229s | **11** |
| 其余 3 个 needs | 118–168s | 3 |

⇒ 想再降 wall，只能动这两个之一，而它们**都已被证明拆不动**（见 §4）。

**并发时 wall 由账号级 slot 主导**：40 个 run 的 `wall` vs `max(queue)` 相关系数 **0.88**；
同机 8 个 run 并发时非 Sonar job 排队 +270s、wall 680s（vs 独占 407s）。

## 4. 被数据否决的候选（避免重复试）

| 候选 | 数据 | 结论 |
| --- | --- | --- |
| 子 module 按 `cmd/*` vs 其余拆两个 job（#1472） | CI 实测：拆分前单 job **p50 200s**；拆分后 cmd/* job **229s**、pkg job 125s。用「sum vs step 差额」定位根因：拆分前 +4~26s（编译被测试 IO 隐藏），拆分后 **+112s** | ❌ 关闭。**单 job 里 module 越多，编译(CPU)与测试(IO)交错越好**；拆到 3 个 module 后编译无处隐藏 |
| `Test Heavy (race)` 按用例二分 | 本机 -cpu4 全包 608s、402 用例 sum 7156s；贪心二分两半各 3578s，A 组 220 例单跑 293s ⇒ 两 job 各 ~290s vs 现在 229s | ❌ 无收益（包内并行已饱和） |
| `cmd/sproxy` 封装卷夹具注入 mockkdf | 单例 84s→54s，但**整包 85s→138s** | ❌ 不为单例优化整包 |
| Git for Windows 自带 make 替换 `choco install make` | runner 镜像清单**无** GNU make；本机 Git 无 `usr/bin/make.exe` | ❌ 不可验证的替换不做（choco med 9s） |
| Fuzz + Chaos 并 job | 合并后 ~278s > 现 217s，只省 1 slot | ⏸ 暂不做 |

## 5. 方法论沉淀（可复用）

1. **关键路径 = run 创建 → 最后一个 job 结束**，必须同时看 `started_at - created_at`（排队）。
   只看 job 时长会漏掉「worker 不足」这个主导项。
2. **单例自证**：`go test -run '^TestX$'` 计时。实测 baidupcs 包 293s 里 **289s 是 1 条用例**。
3. **注入而非拉长**：等待类断言一律注入短窗口，绝不放宽生产默认值（与 R14/R63 门禁一致）。
4. **★ 拆/合 module 测试必须用「sum vs step 差额」判断编译是否被隐藏**，且复测环境必须
   **冷 build cache + 同核数**（本地 20 核暖缓存会把「亏」测成「赚」）。
5. **等价性先证明再删**：删 `go vet` 前注入 printf 错误，确认另有门禁同报；
   并**专门验证 build-tag 覆盖**（在 ubuntu 上确认 `_windows.go` 也会被 lint 分析）。
6. **冲突的取舍写在 body 里**：每轮都写明「wall 降多少 / runner-min 升多少」，避免后人只看 wall。

## 6. 若还要继续（按性价比）

1. **减 job 实例**（现 19–20 个，接近账号 20 slot）：合并 `E2E real`+`E2E rest`（合计 103+150s、
   无共享状态）；**必须连测 3 个 run** 对比 wall 与排队量再决定，不能用本地推断（§4 的教训）。
2. **Sonar 收窄 `needs`**：省 ~2 分钟，代价是失去「有 job 失败就不跑 Sonar」的保护，需产品判断。
3. **windows runner 磁盘慢**是 `Test Heavy*`/`E2E` windows 段的主因（同组 ubuntu 160s vs windows 316s，
   **2.0×**）；减少 windows job 数量（而非裁包）收益更直接。
