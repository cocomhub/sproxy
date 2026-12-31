// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package fileops

// routes.go 是本域路由的**单一声明点**（Phase 6 / 判据 52）：装配层的
// `routes_files.go` 只保留尚未归域的条目，本表经 `router.Register` 注册到两个 mux。
//
// 分类语义与原来逐字一致（迁移不得改对外行为，判据 32）：
//   - `ClassUser`   ⇒ fileRoute（写子组）
//   - `ClassReader` ⇒ fileRouteRead（只读子组）
//   - `ClassTunnel` ⇒ 隧道内层裸注册（隧道加密即认证）
//
// 方法表达式绑定（`(*Service).Upload`）⇒ handler 改名/删除在编译期失败，不会静默失配。

import (
	"net/http"

	"github.com/cocomhub/sproxy/pkg/server/router"
)

// RoutePrefix 是文件操作路由组的空前缀（路径本身是绝对路径，与装配层 filesRoutePrefix 一致）。
const RoutePrefix = ""

// Routes 返回文件操作 HTTP 面的全部路由。
func (s *Service) Routes() []router.Route[http.HandlerFunc] {
	return []router.Route[http.HandlerFunc]{
		{Method: "POST", Path: "/upload", Server: router.ClassUser, Local: router.ClassTunnel, H: s.Upload},
		{Method: "POST", Path: "/delete", Server: router.ClassUser, Local: router.ClassTunnel, H: s.Delete},
		{Method: "POST", Path: "/rename", Server: router.ClassUser, Local: router.ClassTunnel, H: s.Rename},
		{Method: "GET", Path: "/api/files", Server: router.ClassReader, Local: router.ClassTunnel, H: s.ListFiles},
		{Method: "GET", Path: "/download", Server: router.ClassReader, Local: router.ClassTunnel, H: s.Download},
		{Method: "HEAD", Path: "/api/files/stat", Server: router.ClassReader, Local: router.ClassTunnel, H: s.Stat},
		{Method: "GET", Path: "/api/files/locate", Server: router.ClassReader, Local: router.ClassTunnel, H: s.LocateByChecksum},
		{Method: "GET", Path: "/api/volumes/locate", Server: router.ClassReader, Local: router.ClassTunnel, H: s.LocateVolumes},
		{Method: "POST", Path: "/mkdir", Server: router.ClassUser, Local: router.ClassTunnel, H: s.Mkdir},
		{Method: "POST", Path: "/rmdir", Server: router.ClassUser, Local: router.ClassTunnel, H: s.Rmdir},
		{Method: "GET", Path: "/api/files/search", Server: router.ClassReader, Local: router.ClassTunnel, H: s.SearchFiles},
		{Method: "GET", Path: "/api/search/semantic", Server: router.ClassReader, Local: router.ClassTunnel, H: s.SemanticSearch},
		{Method: "POST", Path: "/api/tags", Server: router.ClassUser, Local: router.ClassTunnel, H: s.Tags},
		{Method: "GET", Path: "/api/tags", Server: router.ClassUser, Local: router.ClassTunnel, H: s.TagsRead},
		{Method: "POST", Path: "/api/batch/delete", Server: router.ClassUser, Local: router.ClassTunnel, H: s.BatchDelete},
		{Method: "POST", Path: "/api/batch/rename", Server: router.ClassUser, Local: router.ClassTunnel, H: s.BatchRename},
		// 运维修复面：checksum 台账重建（跨租户仅 admin，权限在 handler 内判定 ⇒ ClassAuth，
		// 与迁移前一致）。
		{Method: "POST", Path: "/api/checksums/rebuild", Server: router.ClassAuth, Local: router.ClassTunnel, H: s.HandleChecksumRebuild, Mutating: true},
	}
}
