// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

// ManifestStats 是归档 manifest 的条目类型/字节统计（备份/校验/恢复摘要共用）。
// TotalBytes 为实际归档的普通文件内容字节数之和（硬链接 size=0，不重复计数）。
type ManifestStats struct {
	Entries    int   `json:"entries"`
	Files      int   `json:"files"`
	Dirs       int   `json:"dirs"`
	Symlinks   int   `json:"symlinks"`
	Hardlinks  int   `json:"hardlinks"`
	TotalBytes int64 `json:"total_bytes"`
}

// SummarizeManifest 汇总 manifest 条目统计，供备份/校验/恢复输出可观测摘要。
func SummarizeManifest(m Manifest) ManifestStats {
	var s ManifestStats
	for _, e := range m.Entries {
		s.Entries++
		switch e.Type {
		case EntryTypeFile:
			s.Files++
		case EntryTypeDir:
			s.Dirs++
		case EntryTypeSymlink:
			s.Symlinks++
		case EntryTypeHardlink:
			s.Hardlinks++
		}
		if e.Size > 0 {
			s.TotalBytes += e.Size
		}
	}
	return s
}
