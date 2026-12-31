// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import (
	"slices"

	"github.com/cocomhub/sproxy/pkg/storage"
)

const (
	metaLayoutVersionFile  = "LAYOUT_VERSION"
	metaLayoutMetaDir      = "meta"
	metaLayoutLegacyState  = "state"
	metaLayoutOwnerMetaDir = "meta"
)

// MetaProfileLayout 是 `--profile meta` 的权威归档布局说明（同时输出到 backup plan）。
type MetaProfileLayout struct {
	LayoutVersionFile string   `json:"layout_version_file"`
	TopLevelRoots     []string `json:"top_level_roots"`
	OwnerMetaSubdir   string   `json:"owner_meta_subdir"`
	ExcludedBuckets   []string `json:"excluded_reserved_buckets"`
}

// MetaProfileLayoutSpec 返回 meta profile 的权威路径规则；archive walker 与测试共用同一事实源。
func MetaProfileLayoutSpec() MetaProfileLayout {
	var excluded []string
	for _, b := range storage.ReservedBucketNames() {
		if b != metaLayoutOwnerMetaDir {
			excluded = append(excluded, b)
		}
	}
	slices.Sort(excluded)
	return MetaProfileLayout{
		LayoutVersionFile: metaLayoutVersionFile,
		TopLevelRoots:     []string{metaLayoutMetaDir, metaLayoutLegacyState},
		OwnerMetaSubdir:   metaLayoutOwnerMetaDir,
		ExcludedBuckets:   excluded,
	}
}

func isExcludedMetaBucket(name string) bool {
	if name == metaLayoutOwnerMetaDir {
		return false
	}
	return storage.IsReservedBucketName(name)
}
