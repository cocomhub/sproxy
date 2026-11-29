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

// ErrInvalidSize 表示请求分配的字节数为负（调用方错误，不属降级路径）。
var ErrInvalidSize = errors.New("cache: 待分配字节数不能为负")

// Storage 描述缓存池中的一块本地盘（一个物理目录）。
//
// Index 是状态库 Entry.Storage 记录的盘索引，池内必须唯一（重复时以首次出现者为准）；
// Root 是本地目录；MaxBytes 是该盘允许缓存占用的字节上限，**<=0 表示不设上限（动态盘，
// 以物理 Available 为准，watermark 不适用）**；Used 是池已记账的占用字节（Selector 只读，
// 由调用方经 SetUsage 维护，须非负）；Available 是调用方探测到的文件系统实际可用字节，
// AvailableKnown 表明该探测值是否有效（false = 未探测，因此能区分「未探测」与「已知为 0」）；
// Unavailable 标记该盘当前不可用（ENOSPC/EACCES/掉盘/挂起超时等）。
type Storage struct {
	Index          int
	Root           string
	MaxBytes       int64
	Used           int64
	Available      int64
	AvailableKnown bool
	Unavailable    bool
}

// SelectorOptions 是选盘参数。
//
// Watermark 是水位比例（已用/上限），取值 (0,1]：>1 按 1 处理（MaxBytes 是物理上限，
// 不允许越界），<=0 或 NaN/Inf 时任何盘都不满足 ⇒ 本次不缓存（fail-closed）。
// ReserveMin 是每次分配额外保留的字节数（负值按 0 处理）。
type SelectorOptions struct {
	Watermark  float64
	ReserveMin int64
}

// Selector 在多个本地盘之间做「水位优先 + 文件亲和」选盘，并发安全。
//
// 分配：跳过不可用盘，要求 Used+size+ReserveMin 不超过该盘水位内的容量
// （MaxBytes*Watermark；MaxBytes<=0 的动态盘改用 Available），取剩余最多者，
// 并列时取 Index 最小者（结果确定性）。容量尚未探测（AvailableKnown=false）的
// 动态盘不参与「剩余最多」比较，排在任何已知可用盘之后，只有已知盘都不满足时才
// 作为候选（无需预检，交给真实写入的 ENOSPC 兜底）。亲和：同一 (Owner,Volume,Path)
// 的完整条目与全部部分条目固定在首次绑定的盘上，是成组淘汰/成组失效的前提。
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
// storages 会被拷贝，调用方之后修改原切片不影响选盘器；运行期的用量/可用性变化经
// SetUsage 与 MarkUnavailable 更新。Index 重复时按**首次出现**建立映射，Pick、
// MarkUnavailable、Affinity 统一只认该规范位置。
func NewSelector(storages []Storage, opt SelectorOptions) *Selector {
	s := &Selector{
		storages:   append([]Storage(nil), storages...),
		posByIndex: make(map[int]int, len(storages)),
		affinity:   make(map[affinityKey]int),
		watermark:  opt.Watermark,
		reserveMin: opt.ReserveMin,
	}
	// NaN/Inf 一律 fail-closed（禁用缓存），避免实现相关的浮点转换放大出任意上限。
	// NaN/Inf 一律 fail-closed（禁用缓存），避免实现相关的浮点转换放大出任意上限。
	if math.IsNaN(s.watermark) || math.IsInf(s.watermark, 0) {
		s.watermark = 0
	} else if s.watermark > 1 {
		s.watermark = 1
	}
	if s.reserveMin < 0 {
		s.reserveMin = 0
	}
	for i := range s.storages {
		if _, ok := s.posByIndex[s.storages[i].Index]; !ok {
			s.posByIndex[s.storages[i].Index] = i
		}
	}
	return s
}

// Pick 为 size 字节的新条目选择一块盘，返回盘信息的**副本**（修改返回值不影响内部状态）。
//
// size 为负返回 ErrInvalidSize。跳过 Unavailable；对固定盘要求
// Used+size+ReserveMin <= floor(MaxBytes*Watermark)，对动态盘（MaxBytes<=0）要求
// size+ReserveMin <= Available（watermark 不适用），Available 未探测时排最后、不预检。
// 满足约束的已知盘中取剩余空间最多者，并列取 Index 最小者；没有已知盘满足时才回落到
// 未探测容量的动态盘。无候选返回 ErrNoStorage（调用方据此降级为直连远端）。
func (s *Selector) Pick(size int64) (*Storage, error) {
	if size < 0 {
		return nil, ErrInvalidSize
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	chosen := s.selectPosition(size)
	if chosen < 0 {
		return nil, ErrNoStorage
	}
	cp := s.storages[chosen]
	return &cp, nil
}

// selectPosition 返回选中盘的切片位置；无候选返回 -1。调用方须持读锁。
//
// 已知容量的盘按剩余空间比较（并列取 Index 最小）；未探测容量的盘不参与该比较，
// 只在没有任何已知盘满足时作为候选（同样取 Index 最小）。
func (s *Selector) selectPosition(size int64) int {
	bestKnown, bestUnknown := -1, -1
	var bestKnownRemaining int64
	for i := range s.storages {
		if !s.candidateAt(i) {
			continue
		}
		remaining, known, ok := s.capacity(s.storages[i], size)
		if !ok {
			continue
		}
		if !known {
			if s.preferUnknown(bestUnknown, i) {
				bestUnknown = i
			}
			continue
		}
		if s.preferKnown(i, remaining, bestKnown, bestKnownRemaining) {
			bestKnown, bestKnownRemaining = i, remaining
		}
	}
	if bestKnown >= 0 {
		return bestKnown
	}
	return bestUnknown
}

// candidateAt 报告切片位置 i 是否参与选盘：必须是该 Index 的规范位置（重复 Index 只认
// 首次出现者）且未标记不可用。
func (s *Selector) candidateAt(i int) bool {
	st := &s.storages[i]
	if st.Unavailable {
		return false
	}
	pos, ok := s.posByIndex[st.Index]
	return ok && pos == i
}

// preferKnown 报告已知候选 i 是否优于当前已知最优：剩余更多，或并列但 Index 更小。
func (s *Selector) preferKnown(i int, remaining int64, best int, bestRemaining int64) bool {
	if best < 0 || remaining > bestRemaining {
		return true
	}
	return remaining == bestRemaining && s.storages[i].Index < s.storages[best].Index
}

// preferUnknown 报告未探测候选 i 是否优于当前未知最优（Index 更小）。
func (s *Selector) preferUnknown(best, i int) bool {
	return best < 0 || s.storages[i].Index < s.storages[best].Index
}

// capacity 判定盘能否容纳 size 字节，并在可容纳时返回用于比较的剩余空间与容量是否已知。
//
// 比较一律用减法形式（size > headroom-reserve），避免 size+ReserveMin / Used+need
// 在接近 int64 上限时回绕。动态盘（MaxBytes<=0）以物理 Available 为准，watermark 不适用；
// AvailableKnown=false 时返回 known=false（不参与剩余比较，也不做空间预检）。
func (s *Selector) capacity(st Storage, size int64) (remaining int64, known, ok bool) {
	reserve := s.reserveMin
	if st.MaxBytes > 0 {
		limit := s.watermarkBytes(st.MaxBytes)
		used := max(st.Used, 0)
		if limit <= 0 {
			return 0, true, false
		}
		headroom := limit - used // limit>=0、used>=0 ⇒ 不会回绕
		if headroom < reserve || size > headroom-reserve {
			return 0, true, false
		}
		return headroom, true, true
	}
	if !st.AvailableKnown || st.Available < 0 {
		return 0, false, true
	}
	available := st.Available
	if available < reserve || size > available-reserve {
		return 0, true, false
	}
	return available, true, true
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

// Unbind 释放 ref 所属文件的亲和绑定（幂等）。
//
// 由池在「该文件的全部缓存条目都已摘除」后调用（淘汰 / 失效 / 清空 / 物理缺失自愈）；
// 亲和只对仍有条目的文件有意义，留着会让历史路径无限堆积（P2-9）。Part 不参与键，
// 因此任一窗口条目调用都能释放同一文件的绑定。
func (s *Selector) Unbind(ref EntryRef) {
	key := affinityKey{owner: ref.Owner, volume: ref.Volume, path: ref.Path}
	s.mu.Lock()
	delete(s.affinity, key)
	s.mu.Unlock()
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

// SetUsage 替换某盘的已用字节与实际可用字节（Commit/淘汰后由 Pool 调用以驱动水位）。
//
// available < 0 表示可用空间未知（等同上一次探测失效：AvailableKnown=false）；
// available >= 0 表示已知（0 = 确实已满）。used 必须非负。
// 未知索引或负 used 返回错误且不修改该盘。
//
// Pick 与提交路径的并发预留（已选盘但尚未落盘期间的 Used 临时增量）由 **Pool 侧串行化**；
// Selector 只保证自身字段读写的原子性。
func (s *Selector) SetUsage(idx int, used, available int64) error {
	if used < 0 {
		return fmt.Errorf("cache: 存储盘 %d 的已用字节不能为负: %d", idx, used)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	pos, ok := s.posByIndex[idx]
	if !ok {
		return fmt.Errorf("cache: 存储盘 %d 不存在", idx)
	}
	s.storages[pos].Used = used
	if available < 0 {
		s.storages[pos].Available = 0
		s.storages[pos].AvailableKnown = false
		return nil
	}
	s.storages[pos].Available = available
	s.storages[pos].AvailableKnown = true
	return nil
}

// EvictTarget 返回该盘后台淘汰的目标已用字节上限。
//
// 固定盘 = max(floor(MaxBytes*Watermark) - ReserveMin, 0)：Pick 的判据是
// Used+size+ReserveMin <= 水位容量，若淘汰到恰好水位容量，连 ReserveMin 的余量都不剩，
// 该盘会停在「无法再分配任何字节」的状态；预留这段 slack 后至少恢复水位内的预留余量，
// 且整组淘汰通常远超 reserve，实际会留出更大的写入空间。
//
// 动态盘（MaxBytes<=0）没有按用量的预算，但有**物理余量**约束：当最近一次探测的
// Available 跌破 ReserveMin 时，按 `ReserveMin - Available` 的缺口超额淘汰，目标为
// `Used - 缺口`（即淘汰出足以恢复 ReserveMin 物理余量的字节）；余量充足时返回
// known=false（不触发）。探测未知（AvailableKnown=false）同样不触发（没有可信依据）。
//
// 不可用盘与未知索引返回 known=false（不参与后台淘汰的触发）。
func (s *Selector) EvictTarget(idx int) (target int64, known bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	pos, ok := s.posByIndex[idx]
	if !ok {
		return 0, false
	}
	st := s.storages[pos]
	if st.Unavailable {
		return 0, false
	}
	if st.MaxBytes > 0 {
		limit := s.watermarkBytes(st.MaxBytes)
		if limit > s.reserveMin {
			return limit - s.reserveMin, true
		}
		return 0, true
	}
	return dynamicEvictTarget(st, s.reserveMin)
}

// dynamicEvictTarget 计算动态盘的派生淘汰目标：只有物理可用量跌破 ReserveMin 时才触发，
// 目标让「已用 + ReserveMin <= 已用 + Available - 缺口 ⇒ Available 恢复 ReserveMin」。
func dynamicEvictTarget(st Storage, reserveMin int64) (int64, bool) {
	if !st.AvailableKnown || st.Available < 0 || st.Available >= reserveMin {
		return 0, false
	}
	need := reserveMin - st.Available
	target := max(st.Used, 0) - need
	return max(target, 0), true
}

// FreeAfter 返回在为 size 字节预留之后，该盘还能容纳的**额外**字节数（>=0）。
//
// 用于写入事务的硬预算：BeginWrite 按声明大小预留，但流式源可能写入更多；调用方
// 以「声明大小 + FreeAfter」为上限拒绝超额写入，避免用远超声明的数据把盘写满。
// 调用方只应在 size 已被 Pick（或等价预检）判定可容纳之后使用。
//
// 固定盘（MaxBytes>0）按水位内的剩余额度计算（Used 已含本次预留）；动态盘以物理
// Available 为准（Available 不含本次预留，故扣除 size 与 ReserveMin）；容量未知的
// 动态盘没有可信上界 ⇒ 返回 0（只允许写入声明大小）。未知索引返回 0。
func (s *Selector) FreeAfter(idx int, size int64) int64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	pos, ok := s.posByIndex[idx]
	if !ok {
		return 0
	}
	st := s.storages[pos]
	if st.MaxBytes > 0 {
		used := max(st.Used, 0)
		free := s.watermarkBytes(st.MaxBytes) - used
		if free < 0 {
			return 0
		}
		return free
	}
	if !st.AvailableKnown || st.Available < 0 {
		return 0
	}
	free := st.Available - size - s.reserveMin
	if free < 0 {
		return 0
	}
	return free
}

// Snapshot 返回各盘当前状态的独立副本（按配置声明顺序；供运维展示与测试观测）。
//
// 只读快照、不改任何状态；Storage 是纯值结构，复制不共享内部引用。
func (s *Selector) Snapshot() []Storage {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Storage, len(s.storages))
	copy(out, s.storages)
	return out
}
