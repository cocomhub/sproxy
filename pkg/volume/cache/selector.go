// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

import (
	"errors"
	"fmt"
	"math"
	"sync"
)

// ErrNoStorage 表示选盘失败：没有「可用且满足水位与空间约束」的本地盘。
//
// 选盘失败是**正常降级路径**：本次不缓存（fail-open），写路径继续直连远端，
// 因此调用方通常只需把它当作「跳过缓存」的信号，而不是致命错误。
var ErrNoStorage = errors.New("cache: 无满足水位与空间约束的可用存储盘")

// Storage 描述缓存池中的一块本地盘（一个物理目录）。
//
// Index 是状态库 Entry.Storage 记录的盘索引，池内必须唯一；Root 是本地目录；
// MaxBytes 是该盘允许缓存占用的字节上限，**<=0 表示不设上限（动态盘）**；
// Used 是池已记账的占用字节（Selector 只读，由调用方维护）；Available 是调用方
// 探测到的文件系统实际可用字节（**<=0 表示未知**，仅在动态盘上参与判定）；
// Unavailable 标记该盘当前不可用（ENOSPC/EACCES/掉盘/挂起超时等）。
type Storage struct {
	Index       int
	Root        string
	MaxBytes    int64
	Used        int64
	Available   int64
	Unavailable bool
}

// SelectorOptions 是选盘参数。
//
// Watermark 是水位比例（已用/上限），取值 (0,1]：>1 按 1 处理（MaxBytes 是物理上限，
// 不允许越界），<=0 时任何盘都不满足 ⇒ 本次不缓存（fail-closed）。
// ReserveMin 是每次分配额外保留的字节数。
type SelectorOptions struct {
	Watermark  float64
	ReserveMin int64
}

// Selector 在多个本地盘之间做「水位优先 + 文件亲和」选盘，并发安全。
//
// 分配：跳过不可用盘，要求 Used+size+ReserveMin 不超过该盘水位内的容量
// （MaxBytes*Watermark；MaxBytes<=0 的动态盘改用 Available），取剩余最多者，
// 并列时取 Index 最小者（结果确定性）。亲和：同一 (Owner,Volume,Path) 的完整条目
// 与全部部分条目固定在首次绑定的盘上，是成组淘汰/成组失效的前提。
type Selector struct {
	mu         sync.RWMutex
	storages   []Storage
	posByIndex map[int]int
	affinity   map[affinityKey]int
	watermark  float64
	reserveMin int64
}

// affinityKey 是文件级亲和键：Part 不参与（同一文件的全部部分条目共享一块盘）。
type affinityKey struct {
	owner  string
	volume string
	path   string
}

// NewSelector 用盘的当前快照构造选盘器。
//
// storages 会被拷贝，调用方之后修改原切片不影响选盘器；运行期的可用性变化经
// MarkUnavailable 更新。
func NewSelector(storages []Storage, opt SelectorOptions) *Selector {
	s := &Selector{
		storages:   append([]Storage(nil), storages...),
		posByIndex: make(map[int]int, len(storages)),
		affinity:   make(map[affinityKey]int),
		watermark:  opt.Watermark,
		reserveMin: opt.ReserveMin,
	}
	if s.watermark > 1 {
		s.watermark = 1
	}
	for i := range s.storages {
		s.posByIndex[s.storages[i].Index] = i
	}
	return s
}

// Pick 为 size 字节的新条目选择一块盘，返回盘信息的**副本**（修改返回值不影响内部状态）。
//
// 跳过 Unavailable；对固定盘要求 Used+size+ReserveMin <= floor(MaxBytes*Watermark)，
// 对动态盘（MaxBytes<=0）要求 size+ReserveMin <= Available，Available 未知（<=0）时
// 视为不限。满足约束的盘中取剩余空间最多者，并列取 Index 最小者。无候选返回
// ErrNoStorage（调用方据此降级为直连远端）。
func (s *Selector) Pick(size int64) (*Storage, error) {
	if size < 0 {
		size = 0
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	best := -1
	var bestRemaining int64
	for i := range s.storages {
		st := &s.storages[i]
		if st.Unavailable {
			continue
		}
		remaining, ok := s.remaining(*st, size)
		if !ok {
			continue
		}
		if best < 0 || remaining > bestRemaining ||
			(remaining == bestRemaining && st.Index < s.storages[best].Index) {
			best, bestRemaining = i, remaining
		}
	}
	if best < 0 {
		return nil, ErrNoStorage
	}
	chosen := s.storages[best]
	return &chosen, nil
}

// remaining 判定盘能否容纳 size 字节，并在可容纳时返回用于比较的剩余空间。
//
// 固定盘以水位内容量为准；动态盘（MaxBytes<=0）以调用方探测到的 Available 为准，
// Available 未知时视为不限（无法预检 ⇒ 交给真实写入的 ENOSPC 处理）。
func (s *Selector) remaining(st Storage, size int64) (int64, bool) {
	need := size + s.reserveMin
	if st.MaxBytes > 0 {
		limit := s.watermarkBytes(st.MaxBytes)
		if limit <= 0 || st.Used+need > limit {
			return 0, false
		}
		return limit - st.Used, true
	}
	if st.Available > 0 {
		if need > st.Available {
			return 0, false
		}
		return st.Available, true
	}
	return math.MaxInt64, true
}

// watermarkBytes 计算水位内的容量上限（向下取整）。watermark 为 1（或更大）时直接
// 返回 maxBytes，避免大数值经 float64 往返丢失精度；watermark<=0 返回 0（禁用缓存）。
func (s *Selector) watermarkBytes(maxBytes int64) int64 {
	if s.watermark >= 1 {
		return maxBytes
	}
	if s.watermark <= 0 {
		return 0
	}
	return int64(math.Floor(float64(maxBytes) * s.watermark))
}

// Bind 记录 ref 所属文件的亲和盘（文件级：Part 不参与）。
//
// 首次绑定优先：同一文件已绑定时不改变（返回 nil），保证同一文件的全部条目不会
// 在盘之间漂移。storage 必须是已知盘的 Index，否则返回错误且不写入亲和。
func (s *Selector) Bind(ref EntryRef, storage int) error {
	key := affinityKey{owner: ref.Owner, volume: ref.Volume, path: ref.Path}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.posByIndex[storage]; !ok {
		return fmt.Errorf("cache: 存储盘 %d 不存在", storage)
	}
	if _, ok := s.affinity[key]; ok {
		return nil
	}
	s.affinity[key] = storage
	return nil
}

// Affinity 返回 ref 所属文件已绑定的盘。
//
// 未绑定（或绑定的盘已不在池中）返回 (Storage{}, false)。若该盘被标记不可用，
// 仍返回并带 Unavailable=true——上层据此失效该盘上的存量条目并等待复查恢复，
// 而不是静默回落到别的盘（那会破坏成组淘汰）。
func (s *Selector) Affinity(ref EntryRef) (Storage, bool) {
	key := affinityKey{owner: ref.Owner, volume: ref.Volume, path: ref.Path}
	s.mu.RLock()
	defer s.mu.RUnlock()
	idx, ok := s.affinity[key]
	if !ok {
		return Storage{}, false
	}
	pos, ok := s.posByIndex[idx]
	if !ok {
		return Storage{}, false
	}
	return s.storages[pos], true
}

// MarkUnavailable 设置某个盘的不可用标记。未知索引为无操作。
func (s *Selector) MarkUnavailable(idx int, unavailable bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	pos, ok := s.posByIndex[idx]
	if !ok {
		return
	}
	s.storages[pos].Unavailable = unavailable
}
