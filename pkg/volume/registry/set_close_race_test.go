// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package registry

// set_close_race_test.go 锁住「Close 与并发读不冲突」。
//
// 回归背景（2026-12-09，CI `Test Sub-Modules` 的 -race 命中）：`Close` 曾在关闭卷根后
// 顺手 `delete(vs.roots, name)`，而 `Root`/`DefaultRoot`/`Tenant` 都是**无锁读**该 map
// （结构体文档明确「装配后 roots 只读」）⇒ 服务关闭与在途请求并发时是 data race。
//
// 判据：幂等性必须由 `closeOnce` 承担，**不能**靠「关闭后删 map 项」——后者正是在
// 只读 map 上写，等于把一个「只读视图」变成竞态源。

import (
	"sync"
	"testing"
)

// TestSet_CloseConcurrentWithReadersIsRaceFree：并发读根句柄与 Close 同时进行。
//
// `-race` 下本用例在「Close 删除 roots 项」的实现上必红；修复后（closeOnce + 不删项）必绿。
func TestSet_CloseConcurrentWithReadersIsRaceFree(t *testing.T) {
	t.Parallel()
	set := newTestSet(t, 0, 0)

	const readers = 6
	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(readers)
	for range readers {
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				// 四种读路径都走一遍（Root / DefaultRoot / Tenant / LocalRoots 的快照）。
				_ = set.Root("default")
				_ = set.DefaultRoot()
				_ = set.LocalRoots()
				_ = set.HasLocalRoot("disk2")
			}
		}()
	}

	if err := set.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	close(stop)
	wg.Wait()

	// 重复 Close 必须幂等（closeOnce：不重复关句柄）。
	if err := set.Close(); err != nil {
		t.Fatalf("重复 Close 必须幂等: %v", err)
	}
	// 关闭语义：roots 被**在写锁内**清空 ⇒ 查询为 nil（与 TestSet_Close_ClosesRootsAndIsIdempotent 一致）。
	if set.DefaultRoot() != nil || set.Root("disk2") != nil {
		t.Fatal("Close 后根句柄应被清空")
	}
}
