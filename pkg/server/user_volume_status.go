// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// user_volume_status.go —— 用户卷的**运行时装配状态**（active / disabled + 原因）。
//
// 为什么需要（2026-12-05 生产实测）：某环境里用户卷 `vault` 声明的源目录与 YAML 卷 `baidu`
// 冲突（`enclosure: 同一源路径被多个封装卷声明: baidu 与 vault 同时声明 "mydisk:s"`），
// 恢复流程**只在启动日志打一条 WARN** 就跳过了 —— 而 `GET /api/volumes/user` 仍然把它列出来
// （记录还在），运维看到「卷存在」却读不到数据，且日志可能早已轮转。
//
// 设计：状态是**运行时的**（不落盘，重启重新计算）；装配成功即清空、失败即记录原因。

import "sync"

// userVolumeStatus 记录「装配失败的用户卷 → 原因」。
type userVolumeStatus struct {
	mu   sync.RWMutex
	fail map[string]string
}

// MarkUserVolumeDisabled 记录某用户卷装配失败及原因（幂等覆盖）。
func (h *Handlers) MarkUserVolumeDisabled(name, reason string) {
	if h == nil || name == "" {
		return
	}
	h.userVolumeStatus.mu.Lock()
	if h.userVolumeStatus.fail == nil {
		h.userVolumeStatus.fail = map[string]string{}
	}
	h.userVolumeStatus.fail[name] = reason
	h.userVolumeStatus.mu.Unlock()
}

// ClearUserVolumeDisabled 清除失败记录（装配成功或卷被删除时调用）。
func (h *Handlers) ClearUserVolumeDisabled(name string) {
	if h == nil || name == "" {
		return
	}
	h.userVolumeStatus.mu.Lock()
	delete(h.userVolumeStatus.fail, name)
	h.userVolumeStatus.mu.Unlock()
}

// UserVolumeDisabledReason 返回该用户卷的装配失败原因（未失败 ⇒ false）。
func (h *Handlers) UserVolumeDisabledReason(name string) (string, bool) {
	if h == nil {
		return "", false
	}
	h.userVolumeStatus.mu.RLock()
	defer h.userVolumeStatus.mu.RUnlock()
	reason, ok := h.userVolumeStatus.fail[name]
	return reason, ok
}
