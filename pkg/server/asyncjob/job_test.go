// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package asyncjob

// job_test.go 钉住通用后台任务的语义（2026-12-05 从装配根上移时补测，
// 这些语义被孤儿审计 / 元数据审计 / 卷刷新共同依赖）：
//   - 单飞：运行中重复 Start 不重复执行；
//   - 结果缓存：结束后 Snapshot 给出 Result / Err；
//   - WaitDone 不轮询（done 通道）；
//   - 失败不写 Result（避免把上次结果当本次）。

import (
	"context"
	"errors"
	"testing"
)

// TestJob_SingleFlight 运行中重复 Start ⇒ 只执行一次。
func TestJob_SingleFlight(t *testing.T) {
	t.Parallel()
	var j Job[int]
	release := make(chan struct{})
	started := make(chan struct{})
	run := func(context.Context) (int, error) {
		close(started)
		<-release
		return 1, nil
	}
	j.Start("t", run, nil)
	<-started
	j.Start("t", run, nil) // 单飞：应被忽略
	close(release)
	if !j.WaitDone(2e9) {
		t.Fatal("任务未结束")
	}
	if got := j.Snapshot().Result; got != 1 {
		t.Fatalf("Result=%d want 1", got)
	}
}

// TestJob_ErrorRecordedAndResultKept 失败只记 Err，不覆盖既有 Result。
func TestJob_ErrorRecordedAndResultKept(t *testing.T) {
	t.Parallel()
	var j Job[int]
	j.Start("t", func(context.Context) (int, error) { return 7, nil }, nil)
	if !j.WaitDone(2e9) {
		t.Fatal("首次任务未结束")
	}
	boom := errors.New("boom")
	j.Start("t", func(context.Context) (int, error) { return 0, boom }, nil)
	if !j.WaitDone(2e9) {
		t.Fatal("第二次任务未结束")
	}
	st := j.Snapshot()
	if st.Err != "boom" {
		t.Fatalf("Err=%q want boom", st.Err)
	}
	if st.Result != 7 {
		t.Fatalf("失败不得覆盖上次 Result，得到 %d", st.Result)
	}
	if st.Running {
		t.Fatal("结束后 Running 必须 false")
	}
}
