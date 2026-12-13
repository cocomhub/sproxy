// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package trash 承载回收站的**用户面**（列/恢复/彻底删除/清空）。
//
// 下放依据（装配根瘦身 P2 收尾）：本域只读 `files.Service` 的回收站方法 + 日志，
// 不持有任何跨域状态（依赖数 4，判据 ≤8）。
//
// 依赖经 `Deps` 以**函数类型**注入（照 pkg/server/verify 模板）：本包不持有 `*Handlers`，
// 也不 import `pkg/server`（R6）。
package trash

import (
	"log/slog"
	"net/http"

	"github.com/cocomhub/sproxy/pkg/authn"

	"github.com/cocomhub/sproxy/internal/slogutil"
	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/server/router"
)

// RoutePrefix 是本包路由组前缀（R38 依赖该常量的字面量）。
const RoutePrefix = "/api/trash"

// Deps 是回收站面所需的全部外部能力。
type Deps struct {
	// Files 返回文件服务（nil = 未装配，端点返回 503）。
	Files func() *files.Service
	// Logger 是业务日志器（nil → slog.Default）。
	Logger *slog.Logger
}

// Service 是回收站面处理器集合。
type Service struct{ d Deps }

// New 构造回收站服务。
func New(d Deps) *Service { return &Service{d: d} }

// Routes 声明本包拥有的 URL 子路径（鉴权分类由装配层决定）。
func (s *Service) Routes() []router.Route[http.HandlerFunc] {
	return []router.Route[http.HandlerFunc]{
		{Method: "GET", Path: "", Server: router.ClassAuth, Local: router.ClassTunnel, H: s.ListHandler},
		{Method: "POST", Path: "/restore", Server: router.ClassAuth, Local: router.ClassTunnel, H: s.RestoreHandler, Mutating: true},
		{Method: "DELETE", Path: "", Server: router.ClassAuth, Local: router.ClassTunnel, H: s.PurgeHandler, Mutating: true},
		{Method: "POST", Path: "/empty", Server: router.ClassAuth, Local: router.ClassTunnel, H: s.EmptyHandler, Mutating: true},
	}
}

func (s *Service) owner(r *http.Request) string {
	// 唯一实现：authn.ActorFrom（装配层不再注入 —— 判据 45）。
	if r == nil {
		return ""
	}
	return authn.ActorFrom(r.Context())
}

func (s *Service) files() *files.Service {
	if s.d.Files == nil {
		return nil
	}
	return s.d.Files()
}

// logger 是 nil 安全的日志器（未注入 ⇒ slog.Default）。
//
// 为什么需要它（2026-12-05）：`trashEntryOp` 的「非 HTTPError 真实失败」分支
// 直接写 `s.d.Logger.Error(...)` —— Deps.Logger 为 nil 时 panic（判据 16：
// 写了访问器 ≠ 用了访问器；本包此前漏了这一处）。
func (s *Service) logger() *slog.Logger {
	return slogutil.Default(s.d.Logger)
}
