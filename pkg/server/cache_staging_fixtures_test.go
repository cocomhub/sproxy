// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// cacheWiringTestPool 是测试池名。
const cacheWiringTestPool = "pool1"

// cacheWiringExtra 构造卷 extra 里的 cache 段。
func cacheWiringExtra(persistPrivate bool) map[string]any {
	return map[string]any{"cache": map[string]any{
		"pool":            cacheWiringTestPool,
		"persist_private": persistPrivate,
	}}
}
