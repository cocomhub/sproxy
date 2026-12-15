// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// tags_volume.go 是**打标路径唯一的卷解析点**（2026-12-03）。
//
// 背景（真机缺陷）：`tagBackendFor` 原先用 `locateForRead` 判卷，而它**依赖卷索引**；
// 外部卷（secretdata / 云盘）的新上传文件不在索引里 ⇒ 协商失败 ⇒ 落到本地 `.tags`
// 兜底 ⇒ tags 只在内存/本地，**从不写进卷原生 meta**（网盘侧 meta blob 的 md5/mtime
// 实测完全不变，重启即丢）。
//
// 修复：卷解析与"是否进索引"解耦——索引未命中时对外部卷用 `ExternalStat` 直连后端探测
// （与 `fileExistsForTag` 的 404 兜底同一实现，见 #1595/#1597）。解析结果 `tagVolume`
// 同时被 `fileExistsForTag` 与 `tagBackendFor` 消费，保证"存在性判断"与"写入后端选择"
// 永远同源。

import (
	"context"
	"path"
	"strings"

	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/metastore"
)

// tagVolume 是打标解析出的目标卷：`FS != nil` ⇒ 外部卷；`Tnt != nil` ⇒ 本地卷。
type tagVolume struct {
	Name string          // 卷名
	FS   syncpkg.FS      // 非 nil = 外部卷的存储
	Tnt  *storage.Tenant // 非 nil = 本地卷租户
}

// resolveTagVolume 是打标路径**唯一的卷解析入口**。
//
// 顺序：
//  1. `locateForRead`（卷索引）命中且是本地卷 ⇒ 本地；
//  2. 命中且是外部卷 ⇒ 外部（经 `ExternalFS` 取 FS）；
//  3. **未命中** ⇒ 遍历允许的卷，`ExternalStat` 直连后端探测（**不依赖索引**，
//     这是本缺陷的根因所在）；探测路径必须剥 `user/` 前缀（`ExternalStat` 契约）。
func (s *Service) resolveTagVolume(ctx context.Context, owner, userRel string) (tagVolume, bool) {
	vs := s.rt.volSet()
	if loc, found := s.locateForRead(owner, userRel, ""); found {
		if loc.Tenant != nil && loc.Tenant.Root() != nil {
			return tagVolume{Name: loc.VolumeName, Tnt: loc.Tenant}, true
		}
		if loc.VolumeName != "" {
			return s.externalTagVolume(owner, vs, loc.VolumeName), true
		}
	}
	ops := s.rt.externalVolOps()
	if ops == nil || vs == nil {
		return tagVolume{}, false
	}
	visible := strings.TrimPrefix(userRel, "user/")
	for _, v := range volume.AllowedVolumes(vs.All(), owner) {
		if sz, _, serr := ops.ExternalStat(ctx, owner, v.Name, visible); serr == nil && sz >= 0 {
			return s.externalTagVolume(owner, vs, v.Name), true
		}
	}
	return tagVolume{}, false
}

// externalTagVolume 组装外部卷解析结果（owner-scoped 优先；卷集不支持取 FS 时 FS 为 nil）。
func (s *Service) externalTagVolume(owner string, vs VolumeSet, name string) tagVolume {
	tv := tagVolume{Name: name}
	if p, ok := AssertExternalFS(vs); ok {
		tv.FS = p.ExternalFS(owner, name)
	}
	return tv
}

// tagBackendForVolume 把卷解析结果映射为标签后端（**协商逻辑的纯函数部分**）。
//
//	外部卷 + 原生 meta（`meta.Provider` + `MetaExtraUpdater`）⇒ nativeMetaTags
//	外部卷（无原生 meta）                              ⇒ fsMetaTags（该卷 .meta）
//	本地卷                                            ⇒ localMetaTags（meta 桶）
//	未解析                                            ⇒ fileTags（.tags 兜底）
func tagBackendForVolume(v tagVolume, fm FileMetaPolicy, owner, rel string) tagBackend {
	if v.FS != nil {
		if prov, hasProv := metaAssertProvider(v.FS); hasProv {
			if upd, hasUpd := syncpkg.AssertMetaExtraUpdater(v.FS); hasUpd && prov != nil && upd != nil {
				// **卷内完整路径**：secretdata 等卷的索引键 = 容器逻辑路径 + basename，而容器
				// 逻辑路径含 owner（`<owner>/user/<rel>`）。传 `user/<rel>` 会索引不命中 ⇒
				// `UpdateMetaExtra` 报「文件不存在」（2026-12-03 真机踩到）。
				return nativeMetaTags{prov: prov, upd: upd, rel: path.Join(owner, userRelKey(rel))}
			}
		}
		return fsMetaTags{st: metastore.NewFSStoreRaw(v.FS), rel: rel}
	}
	if v.Tnt != nil && v.Tnt.Root() != nil {
		if upd, ok := AssertMetaTagsUpdater(fm); ok && upd != nil {
			return localMetaTags{upd: upd, policy: fm, root: v.Tnt.Root(), owner: owner, rel: rel,
				fallback: fileTags{tnt: v.Tnt, rel: rel}}
		}
		return fileTags{tnt: v.Tnt, rel: rel}
	}
	return fileTags{rel: rel}
}

// hasNativeMeta 报告卷 FS 是否自带原生 meta（标签可进 `Extra`，无需额外 `.meta` 文件）。
// 判据必须**同时**看读（`meta.Provider`）与写（`MetaExtraUpdater`）——只有读没有写无法承载标签。
func hasNativeMeta(fs syncpkg.FS) bool {
	if fs == nil {
		return false
	}
	if _, ok := metaAssertProvider(fs); !ok {
		return false
	}
	_, ok := syncpkg.AssertMetaExtraUpdater(fs)
	return ok
}
