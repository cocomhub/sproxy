# 真机负载分析（2026-12-07）：瓶颈在后端与缓存覆盖，不在隧道协议开销

> 数据来源：WSL `UbuntuOld` 上长期运行的 sproxy（`/home/leonli/go/bin/sproxy`，
> 配置 `~/sproxy-local/sproxy-18084.yaml`），以及 2026-12-04 17:13–18:35 的 DEBUG 日志
> （`/tmp/sp_tail.log`，1960 条「请求完成」）。实例当前空闲（/metrics 仅 healthz/version 等少量请求）。
> 本文只记录**结论与判据**，不复述操作步骤。

## 1. 路由延迟（真实负载，按 `msg=请求完成` 统计）

| 路由 | 状态 | 次数 | avg | p50 | p95 | max |
|---|---|---|---|---|---|---|
| `/tunnel` | 200 | 876 | 4.34 s | 1.16 s | 15.27 s | 45.39 s |
| `/download/chunk` | 200 | 355 | **9.64 s** | 9.53 s | 17.98 s | 45.39 s |
| `/download/chunk` | 500 | 120 | 1.40 s | 1.16 s | 3.24 s | 8.33 s |
| `/api/files/meta` | 200 | 52 | **605 ms** | 616 ms | 871 ms | 993 ms |
| `/api/files/stat` | 200 | 62 | 23.9 ms | 0.62 ms | 86.7 ms | 468 ms |
| `/api/volumes/baidu/trace` | 200 | 41 | 1.11 s | 1.22 s | 2.24 s | 2.65 s |
| `/api/cache/pools/mydisk-cipher/file` | 200 | 32 | 8.3 ms | 7.8 ms | 13.7 ms | 14.1 ms |

**关键对照**：最慢的 `/tunnel`（45.392 s）与其内层 `/download/chunk`（45.391 s）几乎相等
⇒ 隧道协议（加密/framing/唤醒）在真实链路中**不是瓶颈**，时间全花在后端读取。

## 2. 错误与根因

- **114× `打开文件失败`**：同一文件 `EXAMPLE-035` 的同一 blob：
  `baidupcs: locate download "...": not found: file does not exist`（范围 `[136,+32)`），
  secretdata 判定「无 parity 可恢复，不回落整块」⇒ `/download/chunk` 500。
  这是**后端数据缺失**（非缓存/隧道缺陷），需要修复（parity 自愈或从源重传）。
- 62× `auth: SproxySig 条目未找到或不可用`（凭据轮换窗口，已知）。
- 29× `secretdata: 装配期列容器失败，退避后重试`（网盘抖动/限流）。
- 19× `secretdata: 采样发现容器名异常（父符合确定性机制而自身不符合）` + 6× meta 冲突
  ⇒ 存在历史外部直改盘/迁移遗留，需审计。

## 3. 后端读放大（rangeGET 统计）

- `baidupcs rangeGET` 共 **1279 次**（每次 4 MiB）≈ **5.0 GiB** 后端读取；
- 涉及 **18 个 key**，唯一 `(key,offset)` 仅 **378** 个；**253** 个被重复读取（最多 16×）；
- 重复间隔 p50 **3.2 s**、p90 6.5 s ⇒ 多为**顺序重试**（用户对同一 chunk 反复 `download/chunk`，
  日志中 `offset=813694976` 出现 6 次），不是并发重复读；但说明失败重试会**整段重读**。

## 4. 缓存覆盖：配置存在，但真实读取未命中

- 配置：`cache_pools.mydisk-cipher`（512 MiB，`default_action: nocache`，规则 `^s/ ⇒ cache/window`）
  + `mydisk.extra.cache{pool, cipher_prefixes:["s"]}`；
- 运行日志仍有：`secretdata 的内容目标子路径不是 user 桶，自动密文缓存不生效`（自动推导路径的告警，
  显式前缀应已授权）；
- 但实测 `/metrics`：`sproxy_volume_cache_hits_total = 0`，且日志中 `s/...` 读取直接出现
  `baidupcs rangeGET`（没有 cache hit/miss 记录）⇒ **secretdata 内层读取没有经过缓存装饰器**
  （或当前运行二进制早于该接线）。这是最值得验证的「真实数据缺口」。

## 5. 结论与建议（按优先级）

1. **升级真机到当前 master 后再测**（当前实例 `Version: dev`，日志来自旧构建）：
   - 新代码含 parity 自愈（#1810）、repair-chunks、issue 上报、缓存接线修正；
   - 用 `repair-chunks --dry-run` 处理 `EXAMPLE-035`；若 parity 缺失则从源重传该文件。
2. **验证缓存是否真正覆盖 secretdata 内层读取**（升级后）：
   - 判据：`download/chunk` 期间的 `baidupcs rangeGET` 次数应显著下降，且
     `sproxy_volume_cache_hits_total` 增长；
   - 若仍为 0：说明 secretdata 的 target FS 绕过了 `capacity.WrapStorageVolume` 的缓存装饰器
     ——这是**下一个代码优化项**（让 secretdata 内层使用目标卷的装饰后 FS），而不是继续调隧道。
3. **`/api/files/meta` 600 ms p50**：单次元数据读也走网盘；若升级后仍慢，再评估
   meta 预热/轻量读取路径（已有 `MetaPrewarmer`/`ChecksumProvider` 能力，先确认接线与配置）。
4. **不再针对该负载优化隧道微观开销**：真机数据显示隧道耗时 ≈ 内层后端耗时；
   本轮已交付的 P0/P1/P4 只影响小请求固定成本（~0.2–0.3 ms 量级），对 9.6 s 的 chunk 读无意义。

## 6. 后续实验（升级后）

| 实验 | 判据 |
|---|---|
| 单文件 4 MiB chunk 连续读 3 次 | `rangeGET` 次数 3 → 1（window 缓存命中）；命中率指标 > 0 |
| `repair-chunks --dry-run` EXAMPLE-035 | 报告可修复块数 / 需人工项；不再出现 `not found` 未分类 |
| `/api/files/meta` 10 次 | p50 是否下降（预热/轻量读取生效） |
| `/tunnel` vs 内层路由耗时对比 | 隧道增量应 < 10 ms（当前已满足） |
