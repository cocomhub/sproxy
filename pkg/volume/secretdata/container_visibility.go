// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// container_visibility.go：新容器树**远端可见性窗口**的进程内记账（2026-12-06）。
//
// 真机事实（docs/external-dependencies.md §7.9）：新建目录树在远端 5–10 分钟内可能列举不全。
// 写后「全块可见」断言（chunk_presence.go）若在窗口内执行，会把「还没可见」误报成
// `blob_chunk_missing`（needs_human，不可自愈）——真机实测：`testdata/t3.txt`（4 字节、1 个分块）
// 被报「缺 2 个分块」，而随后 `sclient meta` 显示文件与 checksum 均正常。
//
// 因此：本进程新建的容器在**宽限期**内跳过写后断言（仍会由周期元数据审计在宽限期后复核）。

import (
	"time"
)

// containerVisibilityGrace 是新容器树的宽限期（与文档登记的 5–10 分钟一致，取上界）。
const containerVisibilityGrace = 10 * time.Minute

// recentContainerCap 限制记账表大小（长跑进程写很多新目录时防止无界增长）。
const recentContainerCap = 4096

// noteRecentContainerLocked 记录容器创建时刻（调用方持 s.mu；幂等：已存在则保留最早时间）。
func (s *SecretdataFS) noteRecentContainerLocked(container string) {
	if container == "" {
		return
	}
	if s.recentContainers == nil {
		s.recentContainers = make(map[string]time.Time, 64)
	}
	if _, ok := s.recentContainers[container]; ok {
		return
	}
	// 超上限时做一次**整表裁剪**（删掉已过宽限期的；仍超则清空——记账只影响断言时机，
	// 不是正确性来源，宁可多断言也不无限增长）。
	if len(s.recentContainers) >= recentContainerCap {
		now := time.Now()
		for k, at := range s.recentContainers {
			if now.Sub(at) >= containerVisibilityGrace {
				delete(s.recentContainers, k)
			}
		}
		if len(s.recentContainers) >= recentContainerCap {
			s.recentContainers = make(map[string]time.Time, 64)
		}
	}
	s.recentContainers[container] = time.Now()
}

// inContainerVisibilityWindow 报告容器是否仍在「本进程创建后」的可见性宽限期内。
//
// 调用方持 s.mu（读或写）。
func (s *SecretdataFS) inContainerVisibilityWindow(container string) bool {
	at, ok := s.recentContainers[container]
	if !ok {
		return false
	}
	return time.Since(at) < containerVisibilityGrace
}
