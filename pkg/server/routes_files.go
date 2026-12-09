// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// routes_files.go 是**文件域路由表**：本域每条路由只在此声明一次，主 mux 与隧道内层
// 两个面由 `router.Register` 分别按 `Server` / `Local` 分类派生包装器——
// 不再在 routes.go 里手工配对两遍（此前 45 条路由 × 2 个 mux = 90 处注册）。
//
// 分类语义（本表即**单一事实源**，运行期经 route_class_index.go 按 r.Pattern 查表；
// 见 docs/archive/2026-11-03-route-class-single-source.md）：
//   - `Server: ClassUser`   ⇒ fileRoute（写子组，requireRole(user)）
//   - `Server: ClassReader` ⇒ fileRouteRead（只读子组，requireRole(reader)）
//   - `Local:  ClassTunnel` ⇒ 隧道内层裸注册（隧道加密即认证；角色门由 localMuxGate 收口）
//
// 门禁 R38 静态解析本文件（RoutePrefix + Route 字面量）并与 route_classes.tsv 双向比对；
// 改分类必须同时改本表与 TSV，diff 可见、无法静默漂移。

import (
	"net/http"

	"github.com/cocomhub/sproxy/pkg/server/uservolumeview"

	"github.com/cocomhub/sproxy/pkg/server/volumeexport"

	"github.com/cocomhub/sproxy/pkg/server/versioning"

	"github.com/cocomhub/sproxy/pkg/server/volumesettings"

	"github.com/cocomhub/sproxy/pkg/server/secretsview"

	"github.com/cocomhub/sproxy/pkg/server/volumeinspect"

	"github.com/cocomhub/sproxy/pkg/server/chunkrepair"

	"github.com/cocomhub/sproxy/pkg/server/volumecache"

	"github.com/cocomhub/sproxy/pkg/server/router"
)

// filesRoutePrefix 是文件域路由组的**空前缀**（路径本身已是绝对路径）。
// 文件域横跨 /upload、/download、/api/files、/api/volumes 等多个顶层路径，
// 故整域用空前缀 + 绝对 Path 声明（router 支持空前缀 = 根组）。
const filesRoutePrefix = ""

// fileDomainRoutes 返回文件域的全部路由（绝对路径 + 两端分类 + 方法表达式绑定）。
//
// 用方法表达式（如 (*Handlers).upload）而非字符串键：handler 改名/删除会在编译期
// 立刻失败，不会静默失配。
func fileDomainRoutes() []router.Route[func(*Handlers, http.ResponseWriter, *http.Request)] {
	return []router.Route[func(*Handlers, http.ResponseWriter, *http.Request)]{
		{Method: "POST", Path: "/upload", Server: router.ClassUser, Local: router.ClassTunnel, H: (*Handlers).upload},
		{Method: "GET", Path: "/download", Server: router.ClassReader, Local: router.ClassTunnel, H: (*Handlers).download},
		{Method: "POST", Path: "/delete", Server: router.ClassUser, Local: router.ClassTunnel, H: (*Handlers).delete},
		{Method: "POST", Path: "/rename", Server: router.ClassUser, Local: router.ClassTunnel, H: (*Handlers).rename},
		{Method: "GET", Path: "/api/files", Server: router.ClassReader, Local: router.ClassTunnel, H: (*Handlers).listFiles},
		{Method: "HEAD", Path: "/api/files/stat", Server: router.ClassReader, Local: router.ClassTunnel, H: (*Handlers).stat},
		{Method: "GET", Path: "/api/files/locate", Server: router.ClassReader, Local: router.ClassTunnel, H: (*Handlers).locateByChecksum},
		{Method: "GET", Path: "/api/du", Server: router.ClassReader, Local: router.ClassTunnel, H: (*Handlers).duHandler},
		{Method: "POST", Path: "/upload/init", Server: router.ClassUser, Local: router.ClassTunnel, H: (*Handlers).uploadInit},
		{Method: "POST", Path: "/upload/chunk", Server: router.ClassUser, Local: router.ClassTunnel, H: (*Handlers).uploadChunk},
		{Method: "GET", Path: "/upload/status", Server: router.ClassUser, Local: router.ClassTunnel, H: (*Handlers).uploadStatus},
		{Method: "GET", Path: "/upload/sessions", Server: router.ClassUser, Local: router.ClassTunnel, H: (*Handlers).uploadSessions},
		{Method: "POST", Path: "/upload/complete", Server: router.ClassUser, Local: router.ClassTunnel, H: (*Handlers).uploadComplete},
		{Method: "GET", Path: "/download/chunk", Server: router.ClassReader, Local: router.ClassTunnel, H: (*Handlers).downloadChunk},
		{Method: "POST", Path: "/mkdir", Server: router.ClassUser, Local: router.ClassTunnel, H: (*Handlers).mkdir},
		{Method: "POST", Path: "/rmdir", Server: router.ClassUser, Local: router.ClassTunnel, H: (*Handlers).rmdir},
		{Method: "GET", Path: "/api/files/search", Server: router.ClassReader, Local: router.ClassTunnel, H: (*Handlers).searchFiles},
		{Method: "PUT", Path: "/api/files/meta", Server: router.ClassUser, Local: router.ClassTunnel, H: (*Handlers).updateFileMeta},
		{Method: "GET", Path: "/api/files/meta", Server: router.ClassReader, Local: router.ClassTunnel, H: (*Handlers).getFileMeta},
		{Method: "GET", Path: "/api/search/semantic", Server: router.ClassReader, Local: router.ClassTunnel, H: (*Handlers).semanticSearchHandler},
		{Method: "POST", Path: "/api/tags", Server: router.ClassUser, Local: router.ClassTunnel, H: (*Handlers).tagsHandler},
		// 读标签（2026-12，配套 sclient tag show）：只读，不改状态。
		{Method: "GET", Path: "/api/tags", Server: router.ClassUser, Local: router.ClassTunnel, H: (*Handlers).tagsReadHandler},
		{Method: "POST", Path: "/api/batch/delete", Server: router.ClassUser, Local: router.ClassTunnel, H: (*Handlers).batchDelete},
		{Method: "POST", Path: "/api/batch/rename", Server: router.ClassUser, Local: router.ClassTunnel, H: (*Handlers).batchRename},
		{Method: "POST", Path: "/api/archive", Server: router.ClassUser, Local: router.ClassTunnel, H: (*Handlers).archiveHandler},
		{Method: "GET", Path: "/api/archive-dir", Server: router.ClassReader, Local: router.ClassTunnel, H: (*Handlers).archiveDirHandler},
		{Method: "GET", Path: "/api/versions", Server: router.ClassReader, Local: router.ClassTunnel, H: versioningRoute((*versioning.Service).HandleList)},
		{Method: "POST", Path: "/api/versions/restore", Server: router.ClassUser, Local: router.ClassTunnel, H: versioningRoute((*versioning.Service).HandleRestore)},
		{Method: "DELETE", Path: "/api/versions", Server: router.ClassUser, Local: router.ClassTunnel, H: versioningRoute((*versioning.Service).HandleDelete)},
		{Method: "GET", Path: "/api/volumes", Server: router.ClassReader, Local: router.ClassTunnel, H: (*Handlers).listVolumesHandler},
		{Method: "POST", Path: "/api/volumes/move", Server: router.ClassUser, Local: router.ClassTunnel, H: (*Handlers).moveVolumeHandler},
		{Method: "POST", Path: "/api/volumes/rebalance", Server: router.ClassUser, Local: router.ClassTunnel, H: (*Handlers).rebalanceVolumeHandler},
		{Method: "POST", Path: "/api/volumes/copy", Server: router.ClassUser, Local: router.ClassTunnel, H: (*Handlers).copyVolumeHandler},
		{Method: "POST", Path: "/api/volumes/refresh", Server: router.ClassUser, Local: router.ClassTunnel, H: (*Handlers).refreshVolumeHandler},
		{Method: "GET", Path: "/api/volumes/refresh/status", Server: router.ClassUser, Local: router.ClassTunnel, H: (*Handlers).refreshVolumeStatusHandler},
		{Method: "GET", Path: "/api/volumes/export", Server: router.ClassReader, Local: router.ClassTunnel, H: volumeexportRoute((*volumeexport.Service).HandleExport)},
		// 真实存储审查（只读；设计 docs/archive/2026-11-04-secretdata-storage-inspection.md）：
		// 正向落点 + 反向解释。仅实现 StorageInspector 的卷可用（其它卷 501）。
		// 「只修复缺失分块」：写操作（会写 blob）⇒ ClassWriter + Mutating。
		{Method: "POST", Path: "/api/volumes/{name}/repair-chunks", Server: router.ClassUser, Local: router.ClassTunnel, H: chunkRepairRoute((*chunkrepair.Service).ChunkRepairHandler), Mutating: true},
		// 「回收索引外 meta」：写操作（会删 meta/块）⇒ ClassWriter + Mutating；默认 dry-run。
		// 「卷 GC」：写操作（删墓碑/孤儿块）⇒ ClassWriter + Mutating；显式触发（默认不随进程跑）。
		{Method: "POST", Path: "/api/volumes/{name}/gc", Server: router.ClassUser, Local: router.ClassTunnel, H: gcRoute, Mutating: true},
		{Method: "POST", Path: "/api/volumes/{name}/reclaim-stray", Server: router.ClassUser, Local: router.ClassTunnel, H: strayReclaimRoute, Mutating: true},
		// 「回收孤儿块」：写操作（删块）⇒ ClassWriter + Mutating；默认 dry-run + 必落盘清单。
		{Method: "POST", Path: "/api/volumes/{name}/reclaim-orphans", Server: router.ClassUser, Local: router.ClassTunnel, H: orphanReclaimRoute, Mutating: true},
		{Method: "GET", Path: "/api/volumes/{name}/meta-audit", Server: router.ClassReader, Local: router.ClassTunnel, H: metaAuditRoute},
		{Method: "GET", Path: "/api/volumes/{name}/orphans", Server: router.ClassReader, Local: router.ClassTunnel, H: orphansRoute},
		{Method: "GET", Path: "/api/volumes/{name}/trace", Server: router.ClassReader, Local: router.ClassTunnel, H: volumeInspectRoute((*volumeinspect.Service).VolumeTraceHandler)},
		// 卷详情与设置分区（设计 docs/designs/2026-11-26-secretdata-block-policy-rules.md §8）：
		// 通用容器——分区由后端 SettingsProvider/SettingsWriter 能力驱动，后续卷型新增配置
		// 无需改路由。详情用 /{name}/detail（三段）而非 /{name}：卷名可合法取 export/user 等，
		// 两段通配会与既有字面路由撞名。写权限在 handler 内按「所有者或 admin」判定。
		{Method: "GET", Path: "/api/volumes/{name}/detail", Server: router.ClassReader, Local: router.ClassTunnel, H: volumesettingsRoute((*volumesettings.Service).HandleDetail)},
		{Method: "GET", Path: "/api/volumes/{name}/settings", Server: router.ClassReader, Local: router.ClassTunnel, H: volumesettingsRoute((*volumesettings.Service).HandleGet)},
		// 分类取 ClassUser（= requireRole(user)：放行 user/admin、拒绝 reader/node）——文件域只允许
		// ClassUser/ClassReader（routes_file_face_test 锁定）。「所有者或 admin」的细粒度判定在
		// handler 内完成：ClassUser 已排除 reader/node，剩余区分（普通 user 写系统卷）由 handler 403。
		{Method: "PUT", Path: "/api/volumes/{name}/settings/{section}", Server: router.ClassUser, Local: router.ClassTunnel, H: volumesettingsRoute((*volumesettings.Service).HandlePut), Mutating: true},
		{Method: "GET", Path: "/api/volumes/{name}/explain", Server: router.ClassReader, Local: router.ClassTunnel, H: volumeInspectRoute((*volumeinspect.Service).VolumeExplainHandler)},
		{Method: "POST", Path: "/api/volumes/import", Server: router.ClassUser, Local: router.ClassTunnel, H: volumeexportRoute((*volumeexport.Service).HandleImport)},
		{Method: "POST", Path: "/api/volumes/user", Server: router.ClassUser, Local: router.ClassTunnel, H: uservolumeviewRoute((*uservolumeview.Service).HandleCreate)},
		{Method: "GET", Path: "/api/volumes/user", Server: router.ClassReader, Local: router.ClassTunnel, H: uservolumeviewRoute((*uservolumeview.Service).HandleList)},
		{Method: "GET", Path: "/api/quota", Server: router.ClassReader, Local: router.ClassTunnel, H: (*Handlers).userQuotaHandler},
		{Method: "DELETE", Path: "/api/volumes/user", Server: router.ClassUser, Local: router.ClassTunnel, H: uservolumeviewRoute((*uservolumeview.Service).HandleDelete)},
		{Method: "GET", Path: "/api/backends", Server: router.ClassReader, Local: router.ClassTunnel, H: backendsRoute},
		{Method: "POST", Path: "/api/backends/{type}/presign", Server: router.ClassUser, Local: router.ClassTunnel, H: backendPresignRoute},
		{Method: "POST", Path: "/api/backends/{type}/presign/complete", Server: router.ClassUser, Local: router.ClassTunnel, H: backendPresignCompleteRoute},
		{Method: "POST", Path: "/api/secrets", Server: router.ClassUser, Local: router.ClassTunnel, H: secretsViewRoute((*secretsview.Service).HandleCreateSecret)},
		{Method: "GET", Path: "/api/secrets", Server: router.ClassReader, Local: router.ClassTunnel, H: secretsViewRoute((*secretsview.Service).HandleListSecrets)},
		{Method: "GET", Path: "/api/secrets/{name}", Server: router.ClassReader, Local: router.ClassTunnel, H: secretsViewRoute((*secretsview.Service).HandleExportSecret)},
		{Method: "DELETE", Path: "/api/secrets/{name}", Server: router.ClassUser, Local: router.ClassTunnel, H: secretsViewRoute((*secretsview.Service).HandleDeleteSecret)},
		// 远程卷本地缓存池的运维面（设计 §15）：池/单卷只读状态 + 按卷清空。
		// 清空是变更型：文件域的写面索引由 `Server==ClassUser` 派生（route_class_index.go），
		// 故 `Mutating` 在本表**不参与写面判定**（保留仅为声明形态与其它域一致，并防未来
		// 迁移到非文件域时静默丢失写面语义）；业务审计 action=cache_purge 由 R35-b 登记。
		// 默认拒绝丢弃 awaiting_upload（409 + pending 数），只有 force=true 才连待补传副本一起清——
		// 这是「远端已有正确内容但条目永不收敛」的唯一运维出口（任务 14 审查 Ruling）。
		{Method: "GET", Path: "/api/cache/pools", Server: router.ClassReader, Local: router.ClassTunnel, H: cacheSvcRoute((*volumecache.Service).CachePoolsHandler)},
		{Method: "GET", Path: "/api/cache/volumes/{name}", Server: router.ClassReader, Local: router.ClassTunnel, H: cacheSvcRoute((*volumecache.Service).CacheVolumeHandler)},
		{Method: "POST", Path: "/api/cache/purge", Server: router.ClassUser, Local: router.ClassTunnel, H: cacheSvcRoute((*volumecache.Service).CachePurgeHandler), Mutating: true},
		// 缓存池运维面（Web UI）：创建/删除池 + 条目浏览/内容片段/单条删除。
		// 全部 admin 专属（handler 内 `requireCacheAdmin`）：条目路径是跨租户远端路径，
		// 内容片段是缓存原始字节（密文卷为密文），建/删池是服务端全局拓扑变更。
		// 路由分类只能用 ClassUser（routeWrapper 未注册 ClassAdmin），因此角色门在 handler 内。
		{Method: "POST", Path: "/api/cache/pools", Server: router.ClassUser, Local: router.ClassTunnel, H: cacheSvcRoute((*volumecache.Service).CachePoolsCreateHandler), Mutating: true},
		{Method: "DELETE", Path: "/api/cache/pools/{name}", Server: router.ClassUser, Local: router.ClassTunnel, H: cacheSvcRoute((*volumecache.Service).CachePoolsDeleteHandler), Mutating: true},
		{Method: "GET", Path: "/api/cache/pools/{name}/entries", Server: router.ClassUser, Local: router.ClassTunnel, H: cacheSvcRoute((*volumecache.Service).CachePoolEntriesHandler)},
		{Method: "GET", Path: "/api/cache/pools/{name}/entry", Server: router.ClassUser, Local: router.ClassTunnel, H: cacheSvcRoute((*volumecache.Service).CachePoolEntryContentHandler)},
		{Method: "DELETE", Path: "/api/cache/pools/{name}/entry", Server: router.ClassUser, Local: router.ClassTunnel, H: cacheSvcRoute((*volumecache.Service).CachePoolEntryDeleteHandler), Mutating: true},
		// 按原始文件聚合 + 分块进度网格（设计 2026-12-01）：secretdata 的密文条目经装配期登记的
		// BlobResolver 映射回原始文件与逻辑区间（纯算术，不解密）；只回显路径/偏移/状态，无内容。
		{Method: "GET", Path: "/api/cache/pools/{name}/files", Server: router.ClassUser, Local: router.ClassTunnel, H: cacheSvcRoute((*volumecache.Service).CacheFilesHandler)},
		{Method: "GET", Path: "/api/cache/pools/{name}/file", Server: router.ClassUser, Local: router.ClassTunnel, H: cacheSvcRoute((*volumecache.Service).CacheFileGridHandler)},
		{Method: "GET", Path: "/api/cache/pools/{name}/fs-stat", Server: router.ClassUser, Local: router.ClassTunnel, H: cacheSvcRoute((*volumecache.Service).CacheFSStatHandler)},
	}
}
