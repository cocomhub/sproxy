// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumecache

import (
	"errors"
	"sync"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/config"
)

// TestDeletePoolRuntime_ConcurrentDeleteIsIdempotent 锁定「并发删除同名池」不产生 500/panic。
//
// 缺陷面：`DeletePoolRuntime` 的 preflight（守卫检查）与 teardown（关池）**不在同一个
// cfgMu 临界区** —— 两个并发 DELETE 都能通过 preflight，随后都执行 teardown：第二次
// `pool.Close()` 作用在已关闭的池上，返回关闭错误 ⇒ 客户端看到 500 而不是幂等的 404/成功。
func TestDeletePoolRuntime_ConcurrentDeleteIsIdempotent(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, func(cfg *config.Config) {
		cfg.MarkUICachePool(cacheWiringTestPool, true)
	})
	const n = 4
	var wg sync.WaitGroup
	errs := make([]error, n)
	wg.Add(n)
	for i := range n {
		go func(i int) {
			defer wg.Done()
			errs[i] = w.DeletePoolRuntime(cacheWiringTestPool, false)
		}(i)
	}
	wg.Wait()
	ok, notFound := 0, 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, ErrCachePoolNotFound):
			notFound++
		default:
			t.Fatalf("并发删除出现非幂等错误：%v", err)
		}
	}
	if ok != 1 || notFound != n-1 {
		t.Fatalf("ok=%d notFound=%d，want 1/%d（恰好一次成功，其余幂等未找到）", ok, notFound, n-1)
	}
}
