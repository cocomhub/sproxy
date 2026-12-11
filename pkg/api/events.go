// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package api

// FileEvent 是一条文件变更事件（游标单调递增）。
type FileEvent struct {
	Cursor uint64 `json:"cursor"`
	Action string `json:"action"`
	Owner  string `json:"owner"`
	Rel    string `json:"rel"`
	Size   int64  `json:"size,omitempty"`
}
