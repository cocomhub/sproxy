// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// owner_scope.go 是文件域访问卷集的 owner 维度兼容层：
// 装配层 `filesVolumeSet`（内嵌 *registry.Set）提供 ByNameFor/RootFor/HasLocalRootFor/PoolFor；
// 旧测试替身未实现这些可选能力时回落到按名方法（单卷/唯一卷语义不变）。

package files

import (
	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
)

type ownerVolumeSet interface {
	ByNameFor(owner, name string) (volume.Volume, bool)
	RootFor(owner, name string) *storage.Root
	HasLocalRootFor(owner, name string) bool
	PoolFor(owner, name string) *quota.Pool
}

func (s *Service) ownerSet() ownerVolumeSet {
	if s == nil {
		return nil
	}
	vs := s.rt.volSet()
	if vs == nil {
		return nil
	}
	ov, _ := vs.(ownerVolumeSet)
	return ov
}

func (s *Service) volByName(owner, name string) (volume.Volume, bool) {
	vs := s.rt.volSet()
	if vs == nil {
		return volume.Volume{}, false
	}
	if ov := s.ownerSet(); ov != nil {
		return ov.ByNameFor(owner, name)
	}
	return vs.ByName(name)
}

func (s *Service) volRoot(owner, name string) *storage.Root {
	vs := s.rt.volSet()
	if vs == nil {
		return nil
	}
	if ov := s.ownerSet(); ov != nil {
		return ov.RootFor(owner, name)
	}
	return vs.Root(name)
}

func (s *Service) volHasLocalRoot(owner, name string) bool {
	vs := s.rt.volSet()
	if vs == nil {
		return false
	}
	if ov := s.ownerSet(); ov != nil {
		return ov.HasLocalRootFor(owner, name)
	}
	return vs.HasLocalRoot(name)
}

func (s *Service) volPool(owner, name string) *quota.Pool {
	vs := s.rt.volSet()
	if vs == nil {
		return nil
	}
	if ov := s.ownerSet(); ov != nil {
		return ov.PoolFor(owner, name)
	}
	return vs.Pool(name)
}
