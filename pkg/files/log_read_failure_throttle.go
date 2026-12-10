// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// log_read_failure_throttle.go：读取失败日志的**有界去抖**（2026-12-05，真实数据驱动）。
//
// 判据：部署实例日志里 `打开文件失败` 共 114 条 ERROR，**全部指向同一个文件**（缺分块的存量
// 文件）——每次读取重试（播放器 seek / 重连）都再打一条。后果：
//   - ERROR 率被单一故障刷满，掩盖其它真错误；
//   - 运维无法从计数判断「还在坏」还是「又坏了一个」。
//
// 约定（与既有 `logReadFailure` 的取消分级叠加）：
//   - **每 (文件, 错误类别) 每 2 分钟最多一条 Error**；窗口内的重复降为 Debug 并累计
//     `suppressed`（下次 Error 时带出，信息不丢）；
//   - 客户端取消/断连（`context.Canceled`/`DeadlineExceeded`）仍走原规则 ⇒ Debug（不占窗口）；
//   - 错误类别按已知成因归并（缺分块 / 校验不符 / 超时 / 其它），避免长尾错误文本把
//     同一故障拆成多条。

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/cocomhub/sproxy/pkg/errtext"
)

// readFailureWindow 是同一 (文件, 类别) 的 Error 上报间隔。
const readFailureWindow = 2 * time.Minute

// readFailureThrottle 记录每个 (文件, 类别) 的上报时间与窗口内被抑制次数。
type readFailureThrottle struct {
	mu   sync.Mutex
	last map[string]readFailureEntry
}

type readFailureEntry struct {
	at         time.Time
	suppressed int
}

// log 返回 (是否应打 Error, 自上次上报以来被抑制的次数)。
func (t *readFailureThrottle) log(key string, now time.Time) (bool, int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.last == nil {
		t.last = map[string]readFailureEntry{}
	}
	e, ok := t.last[key]
	if ok && now.Sub(e.at) < readFailureWindow {
		e.suppressed++
		t.last[key] = e
		return false, e.suppressed
	}
	// 首次 / 窗口已过：上报并把累计数交回调用方（信息不丢）。
	t.last[key] = readFailureEntry{at: now}
	return true, e.suppressed
}

// readFailureClass 把错误归并为**稳定类别**（不把变化的路径/哈希带进 key）。
func readFailureClass(err error) string {
	if err == nil {
		return "unknown"
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "范围读取失败"):
		return "range_read"
	case strings.Contains(msg, "分块"):
		return "chunk"
	case strings.Contains(msg, "校验"):
		return "verify"
	case strings.Contains(msg, "超时") || errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	default:
		return "other"
	}
}

// logReadFailureThrottled 是读失败日志的**唯一生产入口**（分级 + 去抖）。
//
// 客户端取消不占窗口（用户点了暂停不该抑制真实故障的上报）。
func (s *Service) logReadFailureThrottled(filename, volume string, err error) {
	logger := s.rt.logger()
	if logger == nil {
		return
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		logReadFailure(logger, filename, volume, err) // 复用既有分级（⇒ Debug）
		return
	}
	class := readFailureClass(err)
	report, suppressed := s.readFailureThrottle().log(filename+"|"+class, time.Now())
	args := []any{"file_name", filename, "class", class, "error", errtext.StringOrUnknown(err)}
	if volume != "" {
		args = append(args, "volume", volume)
	}
	if suppressed > 0 {
		args = append(args, "suppressed", suppressed)
	}
	if !report {
		args = append(args, "throttled", true)
		logger.Debug("打开文件失败（窗口内已上报，本次降噪）", args...)
		return
	}
	logger.Error("打开文件失败", args...)
}

// readFailureThrottle 惰性初始化（无需改动构造函数）。
func (s *Service) readFailureThrottle() *readFailureThrottle {
	s.readFailMu.Lock()
	defer s.readFailMu.Unlock()
	if s.readFail == nil {
		s.readFail = &readFailureThrottle{}
	}
	return s.readFail
}
