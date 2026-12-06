// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import "sync"

// deleteBlobConcurrency 是单文件物理删分块的并发上限。
//
// 真机 `POST /delete` p50 2.2s / p95 9.6s：meta 删后逐块串行 Delete（19 块 ⇒ N×RTT）。
// meta 已先删（重启锚点安全），分块/parity 删除彼此独立且是 best-effort ⇒ 可并行；
// 上限 8 足以把 19 块压到 3 轮，又不会对网盘删除接口造成明显压力。
const deleteBlobConcurrency = 8

// deletePathsParallel 对 paths 最多 limit 路并发执行 fn（fn 内部自行处理错误/上报）。
// 不短路：删除是 best-effort，任何单块失败都不应阻止其余块继续清理（与旧串行语义一致）。
func deletePathsParallel(paths []string, limit int, fn func(string)) {
	if len(paths) == 0 {
		return
	}
	if limit < 1 {
		limit = 1
	}
	sem := make(chan struct{}, limit)
	var wg sync.WaitGroup
	for _, p := range paths {
		sem <- struct{}{}
		wg.Add(1)
		go func(path string) {
			defer wg.Done()
			defer func() { <-sem }()
			fn(path)
		}(p)
	}
	wg.Wait()
}
