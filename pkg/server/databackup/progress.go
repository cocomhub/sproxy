// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import "io"

// progressByteStep 是大文件复制期间进度回调的字节步长（8 MiB）；小文件不产生中间事件，
// 避免逐条目回调语义被高频噪声干扰。
const progressByteStep = 8 << 20

// byteProgressWriter 在写入字节跨过步长时回调已写入字节数（同 goroutine 调用）。
type byteProgressWriter struct {
	w    io.Writer
	done int64
	next int64
	emit func(done int64)
}

func newByteProgressWriter(w io.Writer, total int64, emit func(done int64)) *byteProgressWriter {
	next := int64(progressByteStep)
	if total > 0 && total < next {
		next = total
	}
	return &byteProgressWriter{w: w, next: next, emit: emit}
}

func (p *byteProgressWriter) Write(b []byte) (int, error) {
	n, err := p.w.Write(b)
	if n > 0 {
		p.done += int64(n)
		if p.done >= p.next {
			p.emit(p.done)
			for p.next <= p.done {
				p.next += progressByteStep
			}
		}
	}
	return n, err
}

// VerifyOptions 控制归档校验行为。
type VerifyOptions struct {
	// Progress 可选：校验过程逐条目/大文件字节进度回调（回调实现方负责节流）。
	Progress func(Progress)
}

// Progress 是备份/恢复/校验过程的轻量进度事件（按条目触发，回调实现方负责节流）。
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
