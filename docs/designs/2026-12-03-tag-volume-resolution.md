# 打标卷解析单一协商点（修复「tags 不落原生 meta」）

## 背景（真机实测，2026-12-03）

部署 18084 后对 `baidu:/testdata/x.bin`（secretdata 卷）打标：

| 观测 | 结果 |
| --- | --- |
| `tag add` / `show` / `remove` / `clear` | ✅ 全部成功，读回正确 |
| 应用层下载 md5（打标前/后/清空/再打标共 5 次） | ✅ 完全一致 `480383666a5c…` |
| **网盘侧 `BaiduPCS-Go ls -l` 数据分块 md5** | ✅ 不变 `9efb3742…`（数据安全） |
| **网盘侧 meta blob md5 / mtime** | ❌ **未变**（`d8314b1d…` / 22:40:49 = 上传时刻） |
| blob 总数 | ❌ 20 → 20（无新 meta blob） |
| 日志 | ⚠️ `外部卷 meta 原子写入失败（…trusted: meta 桶不可达…）` |

**结论**：打标只在内存生效，**没有写进 secretdata 原生 meta**，重启即丢。

## 根因

`tagBackendFor` 的第 1 条判据依赖 `locateForRead`：

```go
if loc, found := s.locateForRead(owner, userRelKey(rel), ""); found &&
    loc.Tenant == nil && loc.VolumeName != "" { … nativeMetaTags … }
```

`locateForRead` **依赖卷索引**，而 secretdata / 新上传文件可能尚未进索引
（`ls` 可见、下载正常，但索引探测不到——这正是 #1595/#1597 修 404 的同一根因）。

⇒ `found == false` ⇒ 跳过第 1 条 ⇒ 落到第 3 条 `localMetaTags`（本地 meta 桶）
⇒ 外部卷无 meta 桶 ⇒ `ErrMetaUnavailable` ⇒ 回落 `fileTags`（**本地 `.tags` 兜底**）
⇒ **永远到不了 `nativeMetaTags`**。

## 方案：单一卷解析点

新增 `resolveTagVolume`（`pkg/files/tags_volume.go`），**`fileExistsForTag` 与 `tagBackendFor` 共用**：

```
resolveTagVolume(owner, userRel) (tagVolume, bool)

1. locateForRead 命中且 Tenant != nil        ⇒ 本地卷
2. locateForRead 命中且 VolumeName != ""      ⇒ 外部卷（经 AssertExternalFS 取 FS）
3. 索引完全未命中 ⇒ 遍历 AllowedVolumes，
   ExternalStat(size>=0) 命中 ⇒ 外部卷（不依赖索引）
4. 都不命中 ⇒ false
```

`tagVolume{Name, FS, Tnt}`：`FS != nil` ⇒ 外部卷；`Tnt != nil` ⇒ 本地卷。

调用方：
- `fileExistsForTag` = `_, ok := resolveTagVolume(...)`
- `tagBackendFor`：`ok && v.FS != nil` ⇒ `nativeMetaTags`（有 `meta.Provider`+`MetaExtraUpdater`）
  或 `fsMetaTags`；`ok && v.Tnt != nil` ⇒ `localMetaTags`；否则 `fileTags`。

## 附带修复：上传路径跳过额外 `.meta`

`writeExternalMetaSidecar` 对**自带原生 meta 的卷**（`meta.Provider` + `MetaExtraUpdater`）
应跳过——原生 meta 已承载，额外 `.meta` 必然失败（trusted meta 桶隔离），只会刷 WARN。
判据与 `tagBackendFor` **同一个**（抽 `hasNativeMeta(fs)`）。

## 测试矩阵（锁定所有出过问题的场景）

| # | 场景 | 断言 |
| --- | --- | --- |
| T1 | 外部卷 + 文件**未进索引** + `ExternalStat` 命中 | `fileExistsForTag` = true（#1595/#1597 回归锁） |
| T2 | 外部卷 + 文件**未进索引** + 卷有原生 meta | `tagBackendFor` 必须返回 `nativeMetaTags`（**本次缺陷**） |
| T3 | 外部卷 + 未进索引 + 卷**无**原生 meta | 返回 `fsMetaTags`（写 `.meta`），**不得**回落 `.tags` |
| T4 | 本地卷 | 返回 `localMetaTags` |
| T5 | 无任何可写通道 | 回落 `fileTags` |
| T6 | 上传到原生 meta 卷 | `writeExternalMetaSidecar` **不调用**（无 WARN） |
| T7 | 上传到裸外部卷 | `writeExternalMetaSidecar` 调用 ✓ |
| T8 | `nativeMetaTags.store` 后 `load` 读回 | 标签在 `Extra["tags"]`，`.tags` 文件数 **0** |

**反向锁（防回归）**：T2 若把 `resolveTagVolume` 退回纯 `locateForRead` ⇒ 必须红。

## 不做的事

- 不改 `sync.FS` 接口（`ExternalStat` 已是既有 `ExternalVolumeOps` 能力）
- 不为「单实例测试环境」保留兼容层（用户既有裁定）
