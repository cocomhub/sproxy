// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package uservolume

import "sync"

// RuntimeState 是用户卷的**运行时**装配状态（不落盘：重启由恢复流程重新计算）：
//   - scanning：启动后台恢复扫描中（列表显示「扫描中…」，数据面暂不可用）；
//   - disabled：装配失败（含原因，可删除后重建）；
//   - active：正常可用。
//
// 零值可用；并发安全。键为 **(owner, 卷名)**：用户卷命名空间是 owner 维度的，不同
// owner 可以有同名卷，状态互不可见/互相阻塞（删除/列表均按当前 owner 过滤）。
type RuntimeState struct {
	mu       sync.RWMutex
	fail     map[string]string
	scanning map[string]string
}

func runtimeStateKey(owner, name string) string {
	return owner + "\x00" + name
}

// MarkScanning 标记某 owner 的用户卷正在后台扫描恢复（幂等覆盖；清除既有失败原因）。
func (s *RuntimeState) MarkScanning(owner, name string) {
	if s == nil || name == "" {
		return
	}
	key := runtimeStateKey(owner, name)
	s.mu.Lock()
	if s.scanning == nil {
		s.scanning = map[string]string{}
	}
	s.scanning[key] = "正在扫描卷目录（后台进行中）"
	delete(s.fail, key)
	s.mu.Unlock()
}

// ClearScanning 清除扫描中标记（恢复完成/失败时调用）。
func (s *RuntimeState) ClearScanning(owner, name string) {
	if s == nil || name == "" {
		return
	}
	s.mu.Lock()
	delete(s.scanning, runtimeStateKey(owner, name))
	s.mu.Unlock()
}

// MarkDisabled 记录某 owner 的用户卷装配失败及原因（幂等覆盖；清除扫描中标记）。
func (s *RuntimeState) MarkDisabled(owner, name, reason string) {
	if s == nil || name == "" {
		return
	}
	key := runtimeStateKey(owner, name)
	s.mu.Lock()
	if s.fail == nil {
		s.fail = map[string]string{}
	}
	s.fail[key] = reason
	delete(s.scanning, key)
	s.mu.Unlock()
}

// Clear 清除该卷的全部运行时状态（恢复成功 / 删除 / 重建成功时调用）。
func (s *RuntimeState) Clear(owner, name string) {
	if s == nil || name == "" {
		return
	}
	key := runtimeStateKey(owner, name)
	s.mu.Lock()
	delete(s.fail, key)
	delete(s.scanning, key)
	s.mu.Unlock()
}

// ClearDisabled 清除失败记录（装配成功时调用）；同时清扫描中标记。
func (s *RuntimeState) ClearDisabled(owner, name string) {
	s.Clear(owner, name)
}

// DisabledReason 返回该 owner 卷的装配失败原因（未失败 ⇒ false）。
func (s *RuntimeState) DisabledReason(owner, name string) (string, bool) {
	if s == nil {
		return "", false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	reason, ok := s.fail[runtimeStateKey(owner, name)]
	return reason, ok
}

// State 返回该 owner 卷的运行时状态：disabled（含原因）/ scanning / active。
func (s *RuntimeState) State(owner, name string) (state, reason string) {
	if s == nil {
		return "active", ""
	}
	key := runtimeStateKey(owner, name)
	s.mu.RLock()
	defer s.mu.RUnlock()
	if r, ok := s.fail[key]; ok {
		return "disabled", r
	}
	if r, ok := s.scanning[key]; ok {
		return "scanning", r
	}
	return "active", ""
}
