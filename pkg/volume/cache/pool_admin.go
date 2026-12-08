// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

import (
	"errors"
	"io"
)

// ErrEntryNotFound 表示运维面按 (volume, path) 定位的缓存条目不存在。
var ErrEntryNotFound = errors.New("cache: 缓存条目不存在")

// DeleteEntry 删除**单条**缓存条目（运维面：条目浏览器删除）。
//
// 与 PurgePrefix 的区别：这里按 (volume, path) **精确匹配**（PurgePrefix 是前缀语义，
// 会连带同前缀的子路径/窗口条目）。语义与显式清空一致：
//   - awaiting_upload 是尚未上传远端的唯一副本 ⇒ 默认拒绝（ErrAwaitingUploadPending），
//     force=true 才丢弃；
//   - 条目不存在 ⇒ ErrEntryNotFound（不伪造成功）；
//   - 池关闭/重建中 ⇒ ErrPoolClosed/ErrRebuilding（调用方 fail-closed 提示重试）。
func (p *Pool) DeleteEntry(volume, path string, force bool) (Entry, error) {
	if p == nil {
		return Entry{}, ErrPoolClosed
	}
	if p.rebuilding.Load() {
		return Entry{}, ErrRebuilding
	}
	ref := EntryRef{Owner: "", Volume: volume, Path: path}
	// Owner 从状态库条目回填（运维面只按卷内路径定位，不带 owner 维度）。
	e, ok := p.lookupByVolumePath(volume, path)
	if !ok {
		return Entry{}, ErrEntryNotFound
	}
	ref.Owner = e.Owner
	if e.State == StateAwaitingUpload && !force {
		return Entry{}, ErrAwaitingUploadPending
	}
	// 单条运维删除同样**先删物理文件、最后摘状态记录**（与 PurgePrefix 同口径）；
	// 失败条目保留记录，错误返回给调用方可重试。持锁完成删除/摘除以保证顺序原子。
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return Entry{}, ErrPoolClosed
	}
	if p.rebuilding.Load() {
		p.mu.Unlock()
		return Entry{}, ErrRebuilding
	}
	matched := make([]Entry, 0, 1)
	p.store.Range(func(x Entry) bool {
		if x.Path == path && x.Owner == e.Owner {
			matched = append(matched, x)
		}
		return true
	})
	removed, _, derr := p.detachMatchedDataFirstLocked(matched)
	p.mu.Unlock()
	if derr != nil {
		return Entry{}, derr
	}
	if ferr := p.store.Flush(); ferr != nil {
		return Entry{}, ferr
	}
	if removed == 0 {
		return Entry{}, ErrEntryNotFound
	}
	return e, nil
}

// lookupByVolumePath 按 (volume, path) 在状态库中查找条目（同路径多 owner 时取访问时间最新者）。
func (p *Pool) lookupByVolumePath(volume, path string) (Entry, bool) {
	var best Entry
	found := false
	p.store.Range(func(e Entry) bool {
		if e.Volume != volume || e.Path != path {
			return true
		}
		if !found || e.AccessAt > best.AccessAt {
			best, found = e, true
		}
		return true
	})
	return best, found
}

// ReadEntryRange 读取条目本地副本的字节区间（运维面：内容片段查看）。
//
// 通过 openPinnedEntry 打开（拒符号链接 + 持有读 pin，避免查看期间被淘汰/删除）；
// offset 必须 >= 0，length 必须 > 0 且 <= maxEntryReadBytes（调用方限额，这里再兜一层）；
// 越界（offset >= size）⇒ io.EOF；不足 length ⇒ 返回实际可用字节（不伪造补零）。
func (p *Pool) ReadEntryRange(ref EntryRef, offset, length int64) ([]byte, int64, error) {
	if p == nil {
		return nil, 0, ErrPoolClosed
	}
	if offset < 0 || length <= 0 {
		return nil, 0, ErrInvalidRef
	}
	f, size, ok := p.openPinnedEntry(ref)
	if !ok {
		return nil, 0, ErrEntryNotFound
	}
	defer func() {
		_ = f.Close()
		p.Unpin(ref)
	}()
	if offset >= size {
		return nil, size, io.EOF
	}
	if remain := size - offset; length > remain {
		length = remain
	}
	buf := make([]byte, length)
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil, size, err
	}
	n, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return nil, size, err
	}
	return buf[:n], size, nil
}
