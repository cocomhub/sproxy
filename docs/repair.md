# 缺失分块修复链路（权威）

> 本文描述「文件缺失若干数据分块」时的**完整自动修复链路**：判定、取源、重算、校验、闭环，
> 以及运维命令与失败分类。实现坐标在 `pkg/volume/secretdata/chunk_repair*.go`、
> `pkg/server/chunkrepair/`、`cmd/sproxy/pikpak_repair_link.go`、`pkg/server/issues/`。
>
> 相关：`docs/secret-volume.md`（卷布局 / erasure）、`docs/cli.md`（命令）、`docs/api.md`（事项 HTTP 面）。

## 1. 什么时候需要修

分块 blob 在容器里**不存在**（不是读失败、不是解密失败）时：

- 读路径命中后端 `not found` ⇒ 返回错误 + 登记 `blob_chunk_missing`（`docs/secret-volume.md` §3.7.1）；
- 写后全块断言（新容器有 10 分钟可见性宽限）确认缺失 ⇒ 同样登记；
- 卷级 `meta-audit` / `volume repair-chunks --dry-run` 复核一致。

## 2. 判定：能不能修（先判再读，绝不白读）

| 判定 | 依据 | 结论 |
| --- | --- | --- |
| 算法版本 | `meta.AlgoVersion` | v2（收敛档）/ v1（随机档）**都可修**；未知版本 ⇒ `ErrReencryptUnsupported`（读源前就拒绝） |
| 明文能否核对 | `ChunkInfo.OrigSHA256` | 读到的明文必须与之相等，否则中止（「用错源」） |
| 源能否取到 | 见 §3 | 取不到 ⇒ 见 §5 分类 |

## 3. 取源（按成本从低到高，**不冗余下载**）

```
⓪ 卷内同内容副本（**零外部依赖**，最便宜）
   索引里找整文件 sha256 相同、且自身**无缺失分块**的另一条 rel
   → 经本卷 OpenRangeRead 读缺失块的明文区间（复用 blocklet 定位/解密，不新造下载器）
   → 逐块仍校验 OrigSHA256（不符即拒绝写入，绝不写错块）
   无副本 / 副本自身也缺块 ⇒ `ErrNoVolumeCopy`（**不适用**，不是失败：换源即可）
   触发方式：`repair-chunks <卷>:<路径>`（未给任何源时**自动**先试）或显式 `--from-copy`

① 匿名直链（零转存）
   meta.source_url / meta.Extra["source_url"] → 分享地址归一（keepshare 容器 id ⇒ 跟随重定向拿真实 share id）
   → 解析器挑**唯一**文件（size 已知则**必须同大小**；多个则按名字收敛；0 个 ⇒ 报错不转存）
② 直链可用性
   长度必须与 meta 一致（不一致 ⇒ 视作「源不可用」）；**尾部探测** `Range: bytes=<size-1>` 必须 206
   （416 ⇒ 源被截断，换通道也无用 ⇒ 立即转人工）
   读取按 4 MiB 分窗；窗口被截断自动减半；中途失效换链续读（有界次数）
③ 账号区（仅当 ①/② 判定为「链接级不可用」）
   restore（异步）→ 定位真实文件（可能是文件夹 `Pack From Shared`，列举必须排除回收站，容忍 `x(1).ext`）
   → **先比大小**（与 meta 不符 ⇒ 源被替换，立即停）→ 取直链 → 读取 → **永久删除**本次副本
```

Dry-run **永不转存**；`owned`（本就在自有网盘）的源文件**永不删除**。

## 4. 重算与写入

| 档位 | 做法 | meta |
| --- | --- | --- |
| v2 收敛档 | 用 `(secret, CID, salt, blockIdx)` **逐字节复现**原密文与名字 | **不改**（校验 `EncSHA256/EncMD5/EncSize` 后上传同名 blob） |
| v1 随机档 | 重新加密（随机 nonce/gap）；按新密文派生新名字 | **必须改写**：`Chunks[i].{FileName,EncSize,EncSHA256,EncMD5,EncCRC32,Blocklets,Windows}`，原子换入新 meta blob（CAS + 失效索引快照 + 删旧 meta blob） |

写入前**逐 blocklet 解密自校验**（新 blob 解回明文必须等于源）；任何一步失败 ⇒ 删除新 blob
（文件保持「缺块」而不是「损坏」）。

## 4b. 审计指标口径（2026-12-08 修订）

`meta-audit` 的 `missing_chunks` 只有在**可归因**时才能当门禁断言：

| 字段 | 含义 | 行动 |
| --- | --- | --- |
| `missing_chunks` | 缺失分块总数（含不可归因） | — |
| `missing_owners` | 能映射到文件 rel 的缺失（≤200 条） | 生成 `blob_chunk_missing` 事项（可修/可换源） |
| `missing_unattributed` | **无法归因**的缺失（所属容器不在索引） | 先 `sclient volume refresh <卷>` 重建索引后重跑审计；仍不可归因 ⇒ 孤儿容器，人工核查 |
| `missing_parity` | parity 段缺失（数据仍可读，仅失去 1 块自愈） | `blob_parity_missing`（转人工） |
| `stray_metas` | **索引里没有归属**的存活 meta（历史残留/索引漏登记）；其引用的块缺失**不计**入 `missing_chunks` | 生成 `blob_stray_meta` 事项（转人工，detail 带**位置+摘要**（size/sha256/missing_chunks））；先 `volume refresh`，仍出现 ⇒ `sclient volume reclaim-stray --volume <卷> --backup-dir <dir> --dry-run=false`（先备份 meta blob 再删 meta 与其无引用块；**整文件 sha256 命中索引文件 ⇒ 视为冗余 meta，只删 meta 不删块**；**不得**算作某文件的缺块） |

**取现场值必须 `--refresh`**：`meta-audit` 默认返回服务端**上次审计结果**（缓存）；CLI 会打印
「以上为上次审计结果（未刷新）」提示。判读「缺块是否仍在」时务必加 `--refresh`，否则会看到旧结论。

审计的**防假阳性**两道闸门：① 本进程新建容器在可见性宽限期（10 min）内不判定；
② 快照里看不到的块用**现场列举**复核（有界重试）；复核无法判定时**不报**。

## 5. 失败分类（决定「重试 / 闭环 / 转人工」）

| 类别 | 例 | 处置 |
| --- | --- | --- |
| 已失效 | 目标文件已被改名/移动/删除 | **自动闭环**（`issues.ErrObsolete`） |
| 已无缺失 | 复核时一块不缺（审计快照过期） | **自动闭环** |
| 被打断 | 进程关停/重启取消执行 | 仅延后，**不累加额度** |
| 本单超时 | 单条超过 `issues.item_timeout` | 计失败退避（否则永不收敛） |
| 不适用 | v1 以外的未知档、源被截断、分享已下架、parity 段缺失 | **转人工**（不耗额度） |
| 真失败 | 传输错误、明文摘要不符等 | 退避重试，达 `issues.max_attempts` 转人工 |

## 6. 运维命令

```bash
# 计划（dry-run，默认）与执行（必须给备份目录；先备份再写）
sclient volume repair-chunks "baidu:/a/x.mp4" --source /local/x.mp4
sclient volume repair-chunks "baidu:/a/x.mp4" --source /local/x.mp4 --backup-dir ~/sproxy-local/repair-backup --dry-run=false

# 有 parity（归档卷启用了 erasure）⇒ 无需外部源即可自愈
sclient volume repair-chunks "baidu:/a/x.mp4" --from-parity --backup-dir ~/sproxy-local/repair-backup --dry-run=false

# 事项面
sclient issues --kind blob_chunk_missing            # 看清单（含 last_error 与处置）
sclient issues-retry --kind blob_chunk_missing --all --force --dry-run=false   # 能力补齐后重排
sclient issues-resolve <id> --note "…"              # 人工闭环（写入审计）
```

## 7. 参数与默认

| 配置 | 默认 | 说明 |
| --- | --- | --- |
| `repair_auto_backup_dir` | 空（关闭自动修复） | 备份根；非空才启用引擎自动修复 |
| `repair_resolve_source` | false | 允许按 `meta.source_url` 解析直链 |
| `repair_account_area` | false | 允许回落到 pikpak 账号区（会临时占用网盘空间） |
| `repair_source_allow_hosts` | 空（禁用远端源） | `--source-url` 的主机白名单 |
| `issues.tick_budget` | 20 | 单轮最多执行条数 |
| `issues.item_timeout` | 3m | 单条执行超时 |
| `issues.max_attempts` | 5 | 单条重试上限 |

## 8. 三条硬判据（历史教训）

1. **取源优先级按成本**：卷内同内容副本（零外部调用）→ 直链（零转存）→ 转存（一次，先比大小）→ 尾部探测；
   避免为了读 150 MB 先转存 1.6 GB。真机 2026-12-08 的「最后一条缺块」正是靠⓪修好的（本地原件已删、分享已下架）。
2. **「失败」必须四分**（失效 / 被打断 / 不适用 / 真失败）——混在一起会让额度被白烧、事项永不收敛。
3. **「修不了」的结论必须由实际重试证伪**：2026-12-08 有 2 条被判「源被替换」，重排后却修好了
   （此前失败是转存副本/链接的瞬时状态）。
