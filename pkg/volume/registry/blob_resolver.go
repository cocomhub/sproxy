// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package registry

import (
	"path"
	"strings"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// BlobResolverProvider 是**后端级**可选能力：把内容处理层（如 secretdata）的
// `BlobToLogicalResolver` 暴露给装配层登记（装配层不直连后端 FS 视图，符合 R27）。
//
// 实现者：secretdata backend（单卷与多副本同实现）。
type BlobResolverProvider interface {
	BlobResolver() syncpkg.BlobToLogicalResolver
}

// BlobResolverBinding 是「物理卷 → 解析器」的绑定。
//
// Prefix 是目标卷内的路径前缀（如 secretdata 的 `target: mydisk/s` ⇒ Prefix="s"）：
// 缓存条目的物理路径 = `<Prefix>/<resolver 内部路径>`，调用方必须先剥前缀再解析，
// 返回给用户时再拼回去（保证「看到的物理路径」与卷内真实路径一致）。
type BlobResolverBinding struct {
	Resolver syncpkg.BlobToLogicalResolver
	Prefix   string
}

// RegisterBlobResolver 把解析器绑定到**物理卷名**（装配期调用；同一物理卷多 wrapper 指向时
// 保留首个并忽略后续——歧义由调用方 WARN，不在此包做日志）。
func (s *Set) RegisterBlobResolver(physicalVolume, prefix string, r syncpkg.BlobToLogicalResolver) bool {
	if s == nil || r == nil || physicalVolume == "" {
		return false
	}
	prefix = strings.Trim(prefix, "/")
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.blobResolvers == nil {
		s.blobResolvers = map[string]BlobResolverBinding{}
	}
	if _, exists := s.blobResolvers[physicalVolume]; exists {
		return false
	}
	s.blobResolvers[physicalVolume] = BlobResolverBinding{Resolver: r, Prefix: prefix}
	return true
}

// BlobResolver 返回物理卷的解析器绑定（未登记 ⇒ false）。
func (s *Set) BlobResolver(physicalVolume string) (BlobResolverBinding, bool) {
	if s == nil {
		return BlobResolverBinding{}, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	b, ok := s.blobResolvers[physicalVolume]
	return b, ok
}

// RegisterBlobResolverForBackend 从后端可选能力登记解析器（装配层调用，避免直接断言 FS）。
//
// targetSpec 是卷声明的底层目标（`extra.target` 或封装翻译后的 `extra.source`），
// 形如 `<卷名>[/<子路径>]`；`local`/空 表示本地根（无物理卷可归属 ⇒ 不登记）。
// 返回 true 表示本次登记成功（重复登记同一物理卷返回 false）。
func (s *Set) RegisterBlobResolverForBackend(targetSpec string, be ExternalBackend) bool {
	if s == nil || be == nil {
		return false
	}
	prov, ok := be.(BlobResolverProvider)
	if !ok {
		return false
	}
	r := prov.BlobResolver()
	if r == nil {
		return false
	}
	vol, prefix := ParseTargetSpec(targetSpec)
	if vol == "" || vol == "local" {
		return false
	}
	return s.RegisterBlobResolver(vol, prefix, r)
}

// ParseTargetSpec 把 `<卷名>[/<子路径>]` 拆成（物理卷名, 子路径前缀）。
//
// `local`/空 ⇒ ("", "")；尾随斜杠与 `.` 段被归一（不解释 `..`：非法目标应由装配期校验拒绝）。
func ParseTargetSpec(spec string) (volumeName, prefix string) {
	spec = strings.TrimSpace(spec)
	spec = strings.Trim(spec, "/")
	if spec == "" {
		return "", ""
	}
	if i := strings.IndexByte(spec, '/'); i >= 0 {
		vol := spec[:i]
		rest := path.Clean(spec[i+1:])
		if rest == "." || rest == "/" {
			rest = ""
		}
		return vol, rest
	}
	return spec, ""
}
