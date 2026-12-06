// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package backends 承载**外部后端（直传 URL）运维面**：后端列表 + presign 签发/完成。
//
// 下放依据（P3，逐项核对签名后）：`backends_api.go` 的 16 个 `h.xxx` 中，
// **12 个是本文件自己的方法**（`presignBackendFor` / `presignVolumeFor` / `presignSealedGuard` …），
// 真正外部依赖只有 **4 个**：
//
//	VolSet（卷集合）/ FileService（文件服务）/ EnclosureSealedAt（封装卷封印）/ Audit（审计）
//
// 依赖经 `Deps` 以**函数类型**注入；**调用点必须经 nil 安全访问器**（本会话第 3 次踩的教训）。
package backends

import (
	"context"
	"net/http"

	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// Deps 是 backends 面所需的全部外部能力。
type Deps struct {
	// VolSet 返回卷集合（nil = 未装配）。
	VolSet func() *registry.Set
	// FileService 返回文件服务（nil = 未装配）。
	FileService func() *files.Service
	// EnclosureSealedAt 检查封装卷是否已封印（nil = 无封装卷，恒不封印）。
	EnclosureSealedAt func(volName, rootRel string) error
	// Owner 从请求派生 owner（装配层 inject ownerFromRequest）。
	Owner func(*http.Request) string
	// NormalizeOwner 归一化 owner（装配层 inject normalizeOwner）。
	NormalizeOwner func(string) string
	// CacheInvalidatePresignTarget 失效 presign 目标的缓存（nil = 不失效）。
	CacheInvalidatePresignTarget func(name, owner, path string)
	// Audit 记录业务审计（nil = 不记）。
	Audit func(ctx context.Context, action, objectType, object, result, detail string)
}

// Service 是 backends 面处理器集合。
type Service struct{ d Deps }

// New 构造 backends 服务。
func New(d Deps) *Service { return &Service{d: d} }

// volSet / fileService / enclosureSealedAt / audit 是 nil 安全访问器。
func (s *Service) volSet() *registry.Set {
	if s.d.VolSet == nil {
		return nil
	}
	return s.d.VolSet()
}

func (s *Service) fileService() *files.Service {
	if s.d.FileService == nil {
		return nil
	}
	return s.d.FileService()
}

func (s *Service) enclosureSealedAt(volName, rootRel string) error {
	if s.d.EnclosureSealedAt == nil {
		return nil
	}
	return s.d.EnclosureSealedAt(volName, rootRel)
}

func (s *Service) audit(ctx context.Context, action, objectType, object, result, detail string) {
	if s.d.Audit == nil {
		return
	}
	s.d.Audit(ctx, action, objectType, object, result, detail)
}

func (s *Service) owner(r *http.Request) string {
	if s.d.Owner == nil {
		return ""
	}
	return s.d.Owner(r)
}

func (s *Service) normalizeOwner(v string) string {
	if s.d.NormalizeOwner == nil {
		return v
	}
	return s.d.NormalizeOwner(v)
}

func (s *Service) cacheInvalidatePresignTarget(name, owner, path string) {
	if s.d.CacheInvalidatePresignTarget == nil {
		return
	}
	s.d.CacheInvalidatePresignTarget(name, owner, path)
}
