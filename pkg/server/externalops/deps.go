// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package externalops

import (
	"log/slog"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// ExternalFSFor 按 (owner, volName) 取卷用户视图（用户维度卷命名空间）。
func ExternalFSFor(set *registry.Set, owner, volName string) (syncpkg.FS, bool) {
	if set == nil || volName == "" {
		return nil, false
	}
	fs, ok := set.VolumeViewFor(owner, volName, registry.ViewUser)
	if !ok || fs == nil {
		return nil, false
	}
	return fs, true
}

// Deps 是外部卷对象操作的 5 个能力。
type Deps struct {
	VolSet     func() *registry.Set
	Logger     *slog.Logger
	ExternalFS func(volName string) (syncpkg.FS, bool)
	// ExternalFSFor 按 (owner, volName) 取卷视图（用户维度命名空间；nil ⇒ 回落 ExternalFS）。
	ExternalFSFor    func(set *registry.Set, owner, volName string) (syncpkg.FS, bool)
	InvalidateObject func(volName, key string)
	InvalidatePath   func(volName, key string)
}

// New 构造实例。
func New(d Deps) Service { return Service{d: d} }

// --- nil 安全访问器（判据 16 / 36：判返回值而非函数本身）---

func (o Service) set() *registry.Set {
	if o.d.VolSet == nil {
		return nil
	}
	return o.d.VolSet()
}

func (o Service) log() *slog.Logger {
	if o.d.Logger == nil {
		return slog.Default()
	}
	return o.d.Logger
}

func (o Service) externalFS(owner, volName string) (syncpkg.FS, bool) {
	if o.d.ExternalFSFor != nil {
		return o.d.ExternalFSFor(o.set(), owner, volName)
	}
	if o.d.ExternalFS == nil {
		return nil, false
	}
	return o.d.ExternalFS(volName)
}

func (o Service) invalidateObject(volName, key string) {
	if o.d.InvalidateObject == nil {
		return
	}
	o.d.InvalidateObject(volName, key)
}

func (o Service) invalidatePath(volName, key string) {
	if o.d.InvalidatePath == nil {
		return
	}
	o.d.InvalidatePath(volName, key)
}

func (o Service) invalidateObjectFor(owner, volName, key string) {
	o.invalidateObject(invalidateVolumeKey(owner, volName), key)
}

func (o Service) invalidatePathFor(owner, volName, key string) {
	o.invalidatePath(invalidateVolumeKey(owner, volName), key)
}

func invalidateVolumeKey(owner, volName string) string {
	if owner == "" {
		return volName
	}
	return volume.VolumeInstanceKey(owner, volName)
}
