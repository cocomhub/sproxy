// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package searchview 承载搜索的「索引直读」装配逻辑（从装配根下沉，R78）。
package searchview

import (
	"context"
	"net/http"

	"github.com/cocomhub/sproxy/pkg/files"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// Set 是 ListAll 需要的最小卷集接口（filesVolumeSet 的结构化适配）。
type Set interface {
	ByNameFor(owner, name string) (volume.Volume, bool)
	ExternalFor(owner, name string) registry.ExternalBackend
	HasLocalRootFor(owner, name string) bool
}

// ListAll 尝试从外部卷后端 FS 的可选 ListAllEntries 索引直接返回全部条目。
// ready=false（装配根未就绪）/非外部卷/后端未实现 ⇒ supported=false，调用方回落遍历。
func ListAll(ctx context.Context, set Set, ready bool, volName, owner string) ([]files.ExternalEntry, bool, error) {
	if !ready || set == nil {
		return nil, false, nil
	}
	v, ok := set.ByNameFor(owner, volName)
	if !ok || !v.Authorize(owner) || set.HasLocalRootFor(owner, volName) {
		return nil, false, nil
	}
	fsys := ExternalFS(set, ready, owner, volName)
	if fsys == nil {
		return nil, false, nil
	}
	lister, ok := fsys.(interface {
		ListAllEntries(context.Context, string) ([]syncpkg.Entry, error)
	})
	if !ok {
		return nil, false, nil
	}
	loc, lerr := v.ResolveUserLocation(owner, "")
	if lerr != nil {
		return nil, true, &files.HTTPError{Status: http.StatusBadRequest, Message: "无效路径"}
	}
	entries, err := lister.ListAllEntries(ctx, loc.FSPath())
	if err != nil {
		return nil, true, err
	}
	out := make([]files.ExternalEntry, 0, len(entries))
	for _, e := range entries {
		fi := files.ExternalEntry{Name: e.Name, Path: e.Path, IsDir: e.IsDir, Size: e.Size, MTime: e.MTime}
		if e.ChecksumType == "sha256" && e.Checksum != "" {
			fi.Checksum = e.Checksum
		}
		out = append(out, fi)
	}
	return out, true, nil
}
