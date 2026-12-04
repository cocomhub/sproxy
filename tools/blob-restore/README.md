# blob-restore：从原始 URL 恢复缺失分块

> 场景：`blob_chunk_missing` 事项（某文件的数据分块 blob 在远端丢失，读取会在该块失败）。

## 前提：卷内 meta 已保存恢复所需信息（实测 22/22 覆盖）

| meta 字段 | 用途 |
| --- | --- |
| `extra.source_url`（或 `share_url`） | 原始分享链接（keepshare/磁力） |
| `extra.authority_hash`（或 `share_hash`） | pikpak GCID（内容权威标识，用于换源比对） |
| `extra.checksum` | 明文 **sha256**（恢复后必须一致） |

若 `source_url` 缺失，按 GCID 从 sdserver（`download_manager.njavtv` 的
`extra.magnet_list[].resolve`）补齐后写回 meta；本工具会对缺失项报 `no_source_url`。

## 用法

```bash
# 1) 看计划（默认 dry-run，不动数据）
python3 tools/blob-restore/restore.py --volume baidu --limit 5

# 2) 试点恢复单个文件
python3 tools/blob-restore/restore.py --volume baidu --path 'jav/.../X.mp4' --apply

# 3) 分批批量（建议每次 2-3 个，观察结论）
python3 tools/blob-restore/restore.py --volume baidu --apply --limit 3 --out build/restore-report.json
```

## 语义与安全约束

- **只覆盖指定 rel**（`--transfer-path`），不删除/不位移其它对象；
- 传输带 `--expect-checksum` + `--integrity-must-pass`，恢复后再**二次校验**（meta checksum + `trace --disk` 无 `blob_missing`）；
- 收敛档（AlgoV2GCM）下已存在的分块**零传输**（`skipExistingConvergentBlob`）⇒ 只补缺失块；
- **源不可用**（分享失效/被截断）⇒ 记为 `source_unavailable`，**不改数据**、不盲目重试；
  该文件继续 `needs_human`，需人工换源（重新抓取/新分享）后重跑；
- 结论可落 JSON，便于批量跟踪。

## 状态含义

| status | 含义 | 下一步 |
| --- | --- | --- |
| `planned` | dry-run 计划 | 加 `--apply` 执行 |
| `restored` | checksum 一致 + trace 无缺失 | 可在事项面 resolve |
| `source_unavailable` | 源失效/截断（不可自动修复） | 换源后重跑 |
| `verify_failed` | 传输成功但校验不一致 | 立即停手，人工核查 |
| `no_source_url` / `no_checksum` | meta 信息不全 | 先补 meta，再重跑 |
