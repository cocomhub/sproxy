# 衍生数据（Derived Data）生命周期

> 本文是「`pkg/files` 内不在 `user/` 桶、却按用户相对路径（rel）派生存储位置」的**衍生数据**的权威清单。
> 门禁 **R65**（`internal/archcheck/rel_derived_gate_test.go` + `rel_derived_stores.tsv`）强制本表与代码一致。

## 为什么需要这份清单

衍生数据不在 `user/` 桶内，**不会**随主文件自动改名/删除/复制。历史上同一类缺陷反复出现：

| 时间 | 缺陷 | 后果 |
|---|---|---|
| 2026-12 (#1485) | rename 不迁移 `version/` | 改名后查不到历史版本 + 孤儿 |
| 2026-12 (#1489) | rename 不迁移 `meta/tags/`（`sha256(rel)` 哈希派生） | 改名后标签丢失 + 孤儿 |
| 2026-12 | delete 不清理 `meta/tags/` | 硬删后永久孤儿：存储泄漏 + 打标行为残留 |

共同根因：**rel 派生的衍生数据在文件操作里被漏掉**。R65 把这件事变成机器约束。

## 清单

| 衍生数据 | 存储位置 | 键派生 | rename | delete | copy |
|---|---|---|---|---|---|
| meta sidecar | `meta/<rel>.meta` | 路径 | `renameFileMeta`（单文件）/ `renameDirMetaSubtree`（目录整棵） | `purge-on-hard-delete`（`removeFileMeta`；软删保留供恢复、硬链 unlink 必删） | 不复制（`not-copied`） |
| meta 目录 | `meta/<dir>.meta` | 路径 | 同上 | 同上 | 不复制 |
| 用户标签 | `meta/user/<rel>.tags` | **路径**（与 meta 同族） | `renameTagFile`（整文件改名） | `purge-on-hard-delete`（`removeTags`；软删保留） | **继承**（`copied`：`inheritTagsOnCopy`） |
| 版本 | `version/<owner>/<rel>/<id>/` | 路径 | `renameVersionDirs`（整棵搬） | `retained-for-restore`（误删可恢复；`versioning.retention` 收敛） | 不复制（新文件无历史） |
| checksum 台账 | StateStore 键 `(vol, user/<rel>)` | 路径 | `checksumRename` / `RenamePrefixInVolume`（前缀） | 删除时 `removeChecksum` | 不复制 |
| 搜索索引 | 内存 | 路径 | Root 事件自动（`ApplyRootMutation`） | Root 事件自动 | 自动 |
| 目录缓存 | 内存 | 路径 | `volumestate.Cache.Invalidate`（自身 + 后代 + 祖先冒泡） | 同左 | 不适用 |
| 配额 Scope | 配额树目录键 | 目录 | `transferDirQuota` | `releaseChargeFor` | 新文件重新记账 |
| 回收站 | `trash/<flattenRel>` | 展平路径 | 不涉及（改名不经过 trash） | 恢复 = rename 回原 rel | 不适用 |

**跨卷移动**：`meta/`、`meta/tags/`、checksum 台账都在**租户根**（owner 级，不按卷）⇒ rel 不变即天然保持；
`version/` 查询跨卷聚合（`versionDirLocations`）⇒ 仍可命中。**无需额外迁移**。

## 新增衍生数据时必须回答的四个问题

1. **存储位置与键派生**：放在 `user/` 桶内（自动跟随）还是外面（需显式处理）？键是路径前缀还是哈希？
2. **rename**：文件改名 / 目录改名分别怎么迁移？（哈希键必须逐文件；路径键可整目录搬）
3. **delete**：硬删清理还是保留供恢复？软删呢？孤儿由什么机制收敛？
4. **copy**：复制是否继承？（标签 `copied`；meta/version `not-copied` —— 元数据/历史不属于内容）

然后：① 在 rename 收尾调用迁移函数；② 在 `rel_derived_stores.tsv` 登记 6 列。**缺一即 CI 红。**

## 实现要点（踩过的坑）

- **写入与删除必须同源**：标签的唯一权威根是 `tagsTenant(owner)`（默认卷租户根）。删除路径拿到的 `f.root` 可能是**非默认卷**租户根 ⇒ `removeat` 失败、标签静默残留。同理 `removeFileMeta` 跟随主文件所在卷（meta 按卷存储），两者**不能混用**。
- **键口径必须与写入同源**：标签按**纯用户 rel**（`a.txt`）哈希，而删除路径的 `rel` 带桶前缀（`user/a.txt`）⇒ 必须 `TrimPrefix(rel, "user/")`，否则哈希完全对不上（实测 `18b7cb09` vs `f2aeaaa1`）。
- **配额记账对称**：`meta` 写侧 `WriteMeta` 记账 ⇒ 删除侧必须 `ReleaseUsage`；标签走 `Root.OpenFileEncrypted` 裸写（未记账）⇒ 删除侧**不**释放。
- **标签已改为路径派生**（2026-12 用户裁定）：`meta/user/<rel>.tags`（与 `meta/user/<rel>.meta`
  同族）。旧形态 `meta/tags/<sha256(rel)>.json` 的三类缺陷由此消除——rename 不必逐文件重算哈希、
  删除与 meta 同一处、心智模型统一。存量标签在**首次读取时惰性迁移**（`legacyTagsStoreRel` 回落）。
- **trash 条目名与标签键不同源**：trash 用 `flattenRel(原rel) + .__deleted__<nano>` ⇒ 永久删除时
  必须经 `unflattenRel` 还原原 rel 再拼标签路径（`trashEntryOrigRel`）；
  meta 条目（`<flat>.meta.__deleted__`）跳过（meta 不产生标签）。
- **两个永久删除入口都要接**：`PurgeTrashEntry`（单条）走 `purgeTrashAt`；`EmptyTrash` 走
  `emptyTrashAt` 的 `WalkDir`（**不经过** `purgeTrashAt`）——只在其中一处接线会漏另一处（实测踩到）。
- **best-effort 而非阻断**：所有衍生数据迁移失败只记 `Warn`，不回滚主操作——最坏退回「衍生数据留在旧路径」（与修复前一致，无新增丢失）。

## 已知边界（未覆盖，属独立演进项）

- **copy 不继承 meta/version**：语义是「复制内容 + 用户标签，不复制 sidecar 与历史版本」。
  标签继承见 `inheritTagsOnCopy`；version 是文件历史（新文件无历史）。
- **move 的标签语义**（`tags_lifecycle.go`）：同 rel 跨卷搬卷 = 保持；新 rel = 迁移。
  实现要点：`MoveFile` 在**删源前** `snapshotTags`、**删源后** `restoreTags`（删源走
  `DeleteFile` ⇒ 会 `removeTags`，不快照就会被清掉）。
