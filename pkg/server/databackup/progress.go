// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

// Progress 是备份/恢复过程的轻量进度事件（按条目触发，回调实现方负责节流）。
type Progress struct {
	Entries    int    `json:"entries"`
	Files      int    `json:"files"`
	Dirs       int    `json:"dirs"`
	Symlinks   int    `json:"symlinks"`
	Hardlinks  int    `json:"hardlinks"`
	TotalBytes int64  `json:"total_bytes"`
	Root       string `json:"root,omitempty"`
	Path       string `json:"path,omitempty"`
}

func (p *Progress) record(e Entry) {
	p.Entries++
	switch e.Type {
	case EntryTypeFile:
		p.Files++
	case EntryTypeDir:
		p.Dirs++
	case EntryTypeSymlink:
		p.Symlinks++
	case EntryTypeHardlink:
		p.Hardlinks++
	}
	if e.Size > 0 {
		p.TotalBytes += e.Size
	}
	p.Root, p.Path = e.Root, e.Path
}
