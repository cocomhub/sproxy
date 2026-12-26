// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// user_volume_status.go —— 用户卷运行时状态（active / scanning / disabled + 原因）的
// 装配根薄委托：状态存储与并发语义在 pkg/server/uservolume.RuntimeState（不落盘，重启
// 重新计算）。保留这 3 个既有 Handlers 方法供既有测试/wiring 使用。
//
// 2026-12-27：启动恢复改为后台异步（远程加密卷扫描可达数分钟，不得阻塞监听）⇒ 恢复中的
// 卷标为 scanning（列表「扫描中…」，数据面 fail-closed）；成功转 active，失败转 disabled。

// MarkUserVolumeDisabled 记录某 owner 用户卷装配失败及原因（幂等覆盖）。
func (h *Handlers) MarkUserVolumeDisabled(owner, name, reason string) {
	if h != nil {
		h.UserVolumeRuntime.MarkDisabled(owner, name, reason)
	}
}

// ClearUserVolumeDisabled 清除失败记录（装配成功或卷被删除时调用）。
func (h *Handlers) ClearUserVolumeDisabled(owner, name string) {
	if h != nil {
		h.UserVolumeRuntime.ClearDisabled(owner, name)
	}
}

// UserVolumeDisabledReason 返回该 owner 用户卷的装配失败原因（未失败 ⇒ false）。
func (h *Handlers) UserVolumeDisabledReason(owner, name string) (string, bool) {
	if h == nil {
		return "", false
	}
	return h.UserVolumeRuntime.DisabledReason(owner, name)
}
