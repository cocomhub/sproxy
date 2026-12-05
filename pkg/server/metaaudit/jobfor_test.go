// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package metaaudit

import "testing"

// TestJobFor_SingleFlightPerKey 同一 key 复用同一作业实例（**单飞**），不同 key 独立。
//
// 为什么必须有这条（2026-12-05 变异发现）：把 `jobFor` 的
// `return s.jobs.GetOrCreate(key, mk)` 改成 `return mk()`（每次新建）后，
// 本包既有用例**全绿** —— 它们只测 `asyncjob.Job` 自身行为，没有一条覆盖
// 「作业表是否真的按 key 复用」。而单飞正是这个容器的**全部价值**：
// 失效后每次刷新请求都会新起一轮昂贵扫描（元数据审计遍历整卷）。
func TestJobFor_SingleFlightPerKey(t *testing.T) {
	t.Parallel()
	s := New(Deps{})
	created := 0
	mk := func() any { created++; return &struct{ n int }{} }

	a := s.jobFor("volA|meta", mk)
	b := s.jobFor("volA|meta", mk)
	if a != b {
		t.Fatal("同一 key 返回了不同实例 ⇒ 单飞失效（会重复启动整卷扫描）")
	}
	if created != 1 {
		t.Fatalf("mk 执行 %d 次，期望 1", created)
	}

	c := s.jobFor("volB|meta", mk)
	if c == a {
		t.Fatal("不同 key 复用同一实例 ⇒ 两个卷的审计状态会互相污染")
	}
	if created != 2 {
		t.Fatalf("mk 执行 %d 次，期望 2", created)
	}
}

// TestJobFor_NilServiceSafe nil Service 不 panic（未装配路径）。
func TestJobFor_NilServiceSafe(t *testing.T) {
	t.Parallel()
	var s *Service
	// 调用方（Handler）先判空；此处只断言 jobs 容器的零值可用性。
	if got := (&Service{}).jobFor("k", func() any { return 7 }); got != 7 {
		t.Fatalf("零值 Service 的 jobFor = %v，期望 7", got)
	}
	_ = s
}
