// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package uservolume

import "sync"

// RuntimeState 是用户卷的**运行时**装配状态（不落盘：重启由恢复流程重新计算）：
//   - scanning：启动后台恢复扫描中（列表显示「扫描中…」，数据面暂不可用）；
//   - disabled：装配失败（含原因，可删除后重建）；
//   - active：正常可用。
//
// 零值可用；并发安全。键为卷名（与既有 disabled 状态口径一致）。
type RuntimeState struct {
	mu       sync.RWMutex
	fail     map[string]string
	scanning map[string]string
}

// MarkScanning 标记某用户卷正在后台扫描恢复（幂等覆盖；清除既有失败原因）。
func (s *RuntimeState) MarkScanning(name string) {
	if s == nil || name == "" {
		return
	}
	s.mu.Lock()
	if s.scanning == nil {
		s.scanning = map[string]string{}
	}
	s.scanning[name] = "正在扫描卷目录（后台进行中）"
	delete(s.fail, name)
	s.mu.Unlock()
}

// ClearScanning 清除扫描中标记（恢复完成/失败时调用）。
func (s *RuntimeState) ClearScanning(name string) {
	if s == nil || name == "" {
		return
	}
	s.mu.Lock()
	delete(s.scanning, name)
	s.mu.Unlock()
}

// MarkDisabled 记录某用户卷装配失败及原因（幂等覆盖；清除扫描中标记）。
func (s *RuntimeState) MarkDisabled(name, reason string) {
	if s == nil || name == "" {
		return
	}
	s.mu.Lock()
	if s.fail == nil {
		s.fail = map[string]string{}
	}
	s.fail[name] = reason
	delete(s.scanning, name)
	s.mu.Unlock()
}

// ClearDisabled 清除失败记录（装配成功或卷被删除时调用）；同时清扫描中标记。
func (s *RuntimeState) ClearDisabled(name string) {
	if s == nil || name == "" {
		return
	}
	s.mu.Lock()
	delete(s.fail, name)
	delete(s.scanning, name)
	s.mu.Unlock()
}

// DisabledReason 返回该用户卷的装配失败原因（未失败 ⇒ false）。
func (s *RuntimeState) DisabledReason(name string) (string, bool) {
	if s == nil {
		return "", false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	reason, ok := s.fail[name]
	return reason, ok
}

// State 返回该用户卷的运行时状态：disabled（含原因）/ scanning / active。
func (s *RuntimeState) State(name string) (state, reason string) {
	if s == nil {
		return "active", ""
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if r, ok := s.fail[name]; ok {
		return "disabled", r
	}
	if r, ok := s.scanning[name]; ok {
		return "scanning", r
	}
	return "active", ""
}
