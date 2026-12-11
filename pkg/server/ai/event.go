// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package ai

import (
	"strings"

	"github.com/cocomhub/sproxy/pkg/api"
)

// FileEvent 是文件变更事件的**领域视图** —— 别名到线上契约 `api.FileEvent`
// （与 `eventbus.Snapshot` 同一类型，2026-12-09 收敛：此前装配层逐字段拷贝，加字段会搬漏）。
type FileEvent = api.FileEvent

// EventSource 是事件源窄接口（装配层用 EventBus 适配），避免 AI 域反向依赖装配层。
type EventSource interface {
	DrainFileEvents() []FileEvent
}

// IsFileAction 判断事件是否文件变更动作（upload/delete/rename/mkdir/rmdir/version 族）。
func IsFileAction(action string) bool {
	switch action {
	case "upload", "delete", "rename", "mkdir", "rmdir", "version", "restore":
		return true
	}
	return strings.HasPrefix(action, "file.")
}
