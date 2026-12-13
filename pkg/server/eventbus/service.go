// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package eventbus

import (
	"net/http"
	"sync"

	"github.com/cocomhub/sproxy/pkg/authn"
)

// Service 是文件变更事件面（SSE）的装配态：包内持有 EventBus 单例（懒建）。
//
// 为什么 trace 式的懒建放包内：EventBus 是**进程级唯一**（每 owner 一个环形缓冲 +
// 订阅者集合），与装配层无关；包内 `sync.Once` 既保证唯一又让测试可零值构造。
type Service struct {
	once sync.Once
	bus  *EventBus
}

// requestOwner 解析归属（nil 安全）。
func (s *Service) requestOwner(r *http.Request) string {
	if s == nil {
		return ""
	}
	if r == nil { // 调用方可能传 nil（测试/诊断路径）；ctx 派生需要非 nil 请求
		return ""
	}
	return authn.ActorFrom(r.Context())
}

// Bus 返回（并懒建）事件总线单例。
//
// 装配层用它做两件事：① `filesRuntime.OnFileEvent` 上报；② AI 事件消费者订阅。
func (s *Service) Bus() *EventBus {
	if s == nil {
		return nil
	}
	s.once.Do(func() { s.bus = NewEventBus() })
	return s.bus
}

// headerContentType 是 Content-Type 头名（与 internal/httpx 同值；本包只此一处用途）。
const headerContentType = "Content-Type"
