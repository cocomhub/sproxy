# 服务端配置「声明 ↔ 读取」对账（config-audit）

> 状态：**工具已落地**（2026-12，`scripts/config-audit.sh`）。本文件记录判据与踩坑，
> 避免下次重复设计。配置字段的权威清单仍是 `pkg/server/config/*.go` + `docs/config.md`。

## 为什么需要

`pkg/server/config` 有 **440 条字段声明**（319 个唯一 yaml 名），**声明**集中在一个包，
**读取**散落全仓。两者之间**没有编译器约束** ⇒ 字段可以永远不生效，而 `docs/config.md`
照样承诺它的行为。

B4（2026-12，见 [infra-hardening §3](../designs/2026-12-02-infrastructure-hardening.md)）
实测 4 个真死配置：

| 配置 | 性质 | 处置 |
| --- | --- | --- |
| `apdex_threshold` | 漏实现（有实现+单测，零生产调用点） | 接线 |
| `cluster.index_resync_interval` | 漏实现（整条链零调用点） | 接线 |
| `ai.search.topk` | 漏实现（恒走硬编码 10） | 接线 |
| `notify.channels.webhook.clock_skew` | 无效内容（本仓无入站接收端点） | 删字段 + 删文档行 |

## 判据（关键：用 Go 字段名，不是 yaml 名）

```
声明侧：从 pkg/server/config/*.go 抽 <GoField> ... `... yaml:"<name>" ...`
读取侧：git grep -nE '\.<GoField>\b'，排除 pkg/server/config/ 与 _test.go
外部读取点 = 0 ⇒ 候选死配置
```

**为什么必须用 Go 字段名**：yaml 名与字段名**不机械对应**——
`auto_tls` → `AutoTLS`、`allow_ips` → `AllowIPs`、`dht_seeds` → `DHTSeeds`。
按 yaml 名机械推导（`auto_tls` → `AutoTls`）会漏掉真实字段，产生**大量假阳性**
（实测：440 条声明里误报 69 个，包括 `tls`/`webdav`/`ai_advisor` 这些明显在用的）。

## 已知假阴性（工具覆盖不到，必须知道）

| 形态 | 例子 | 为什么漏 |
| --- | --- | --- |
| 组合字面量传递 | `certmgr.Options{ACME: cfg.TLS.ACME}` | 读取点是 `TLS.ACME`，不是 `.ACME`；下游 `cfg.ACME.Domains` 里的 `ACME` 是**另一个类型**的同名字段，grep 无法区分 |
| 反射 / viper 解码 | 集合类字段 | 不经 `.Field` 选择器 |

⇒ **工具零输出 ≠ 没有死配置**，只说明「没有 `.Field` 形态的漏读」。
真要做全覆盖，得走类型信息（`go/types`）的字段级数据流分析，成本远大于收益。

## 用法

```bash
bash scripts/config-audit.sh              # 报告（exit 0，可随时跑）
bash scripts/config-audit.sh --strict     # 有死配置则 exit 1（人工 check 用）
bash scripts/config-audit.sh --verbose    # 逐字段打印读取点数量
bash scripts/config-audit.sh --field Addr # 只查单个字段（调试用）
```

豁免登记：`scripts/config_audit_aliases.tsv`（`Go字段名<TAB>理由`）。当前仅
`MaintenanceWindow`——它由 `ParseMaintenanceWindow` 读取对象本身。

## 为什么**不做成门禁**

- 假阳性太高（组合字面量形态会把 `ACME`/`WebDAV`/`TLS` 等**正在使用**的字段报成死配置，
  逐条登记会把 allowlist 变成噪声收集器，反而让真实死配置淹没在里面）；
- 「门禁只能减少不能新增」——做不准的门禁比没有门禁更糟（会训练人跳过它）。

工具作为**人用的对账报告**，在新增加配置字段时跑一次即可。

## 实测（2026-12-02，master `2cfc983bb`）

```
$ bash scripts/config-audit.sh
config-audit: 声明字段 346 个｜豁免 1 个｜生产外部读取点=0 的 0 个
```

B4 修完后归零。**变异验证**（证明工具真的能发现死配置）：

| 变异 | 结果 |
| --- | --- |
| 新增 `DeadProbe string \`yaml:"dead_probe"\`` 字段（无人读取） | 报 `DeadProbe (dead_probe)`，`--strict` exit 1 ✓ |
| 注释掉 `routes.go` 里 `cfg.ApdexThreshold` 的唯一读取点 | 报 `ApdexThreshold (apdex_threshold)` ✓ |
| 恢复 | 归零，exit 0 ✓ |
