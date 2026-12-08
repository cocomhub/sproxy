// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumeinspect

import (
	"log/slog"
	"net/http"
	"sync"

	"github.com/cocomhub/sproxy/internal/slogutil"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// Service 是存储审查面的装配态（卷集合 + 归属解析 + 日志）。
//
// 为什么用字段：三项装配态、装配期一次写入之后只读；字段让包内测试可
// `&Service{}` 零值构造再逐项赋值（与其它下放域同形）。
type Service struct {
	volSet           func() *registry.Set
	ownerOf          func(*http.Request) string
	normalizeOwnerFn func(string) string
	logger           *slog.Logger

	// traceMu / traceCache 是存储审查 trace 的 5s 短时缓存（见 inspect.go 头注释）。
	// 随包走：它是本域的唯一状态，搬出去后 deps.go 的两个字段删除。
	traceMu    sync.Mutex
	traceCache map[string]traceCacheEntry
}

// SetVolSet 注入卷集合（nil ⇒ 审查面返回 501「不可审查」）。
func (s *Service) SetVolSet(fn func() *registry.Set) {
	if s == nil {
		return
	}
	s.volSet = fn
}

// SetOwnerResolver 注入归属解析（nil ⇒ 空串/恒等）。
func (s *Service) SetOwnerResolver(ownerOf func(*http.Request) string, normalize func(string) string) {
	if s == nil {
		return
	}
	s.ownerOf = ownerOf
	s.normalizeOwnerFn = normalize
}

// SetLogger 注入日志器（nil ⇒ 默认）。
func (s *Service) SetLogger(l *slog.Logger) {
	if s == nil {
		return
	}
	s.logger = l
}

// set 返回卷集合（nil 安全）。
func (s *Service) set() *registry.Set {
	if s == nil || s.volSet == nil {
		return nil
	}
	return s.volSet()
}

// requestOwner 解析请求归属（nil 安全）。
func (s *Service) requestOwner(r *http.Request) string {
	if s == nil || s.ownerOf == nil {
		return ""
	}
	return s.ownerOf(r)
}

// normalizeOwner 归一化 owner（nil 安全 ⇒ 恒等）。
func (s *Service) normalizeOwner(name string) string {
	if s == nil || s.normalizeOwnerFn == nil {
		return name
	}
	return s.normalizeOwnerFn(name)
}

// loggerOrDefault 返回日志器（nil 安全）。
func (s *Service) loggerOrDefault() *slog.Logger {
	if s == nil { // nil 接收者也要安全：搬迁/测试里存在未装配实例直接取日志器
		return slog.Default()
	}
	return slogutil.Default(s.logger)
}

// externalFSFor 取卷的**用户视图**（装配期已套 Guard(Wrap) 装饰链）。
//
// 包内自实现而非注入：实现只有 5 行且完全由 `registry.Set.VolumeView` 决定——
// 为一个纯查询注入 Deps 项不划算（不为抽离而抽离）。
func (s *Service) externalFSFor(volName string) (syncpkg.FS, bool) {
	set := s.set()
	if set == nil {
		return nil, false
	}
	fsys, ok := set.VolumeView(volName, registry.ViewUser)
	if !ok || fsys == nil {
		return nil, false
	}
	return fsys, true
}
