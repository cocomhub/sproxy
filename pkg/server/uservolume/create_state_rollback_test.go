// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package uservolume

import (
	"errors"
	"net/http"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume/capacity"
)

// TestCreatePlainUserVolume_FailedCreateDoesNotPersistLimitState 创建失败不得在
// <meta/volume>/<name>.capacity 落盘生效上限/用量基线：旧实现先 WriteVolumeState
// 再 store.Create，重名/存储失败后残留状态，同名重试（capacity:0）会静默继承失败请求的上限。
func TestCreatePlainUserVolume_FailedCreateDoesNotPersistLimitState(t *testing.T) {
	t.Parallel()
	f := newCreateFixture(t)
	store := f.svc.userVolumes
	store.createFailHook = func(owner, name string) error {
		if owner == "alice" && name == "stale" {
			return errors.New("injected store create failure")
		}
		return nil
	}
	code, out := f.post(t, "alice", `{"name":"stale","type":"`+f.typ+`","capacity":1024}`)
	store.createFailHook = nil
	if code < http.StatusBadRequest {
		t.Fatalf("注入失败应返回错误状态，got %d（%v）", code, out)
	}
	limitPath := capacity.VolumeLimitPath(store.Root(), "alice", "stale")
	if got := capacity.LoadVolumeLimit(limitPath, 0, false); got != 0 {
		t.Fatalf("失败创建不得残留容量状态文件: LoadVolumeLimit=%d want 0", got)
	}
	// 同名重试 capacity:0 不得继承上一次失败请求的 1024。
	code, out = f.post(t, "alice", `{"name":"stale","type":"`+f.typ+`"}`)
	if code != http.StatusOK {
		t.Fatalf("重试建卷应 200，got %d（%v）", code, out)
	}
	got, err := store.Get("alice", "stale")
	if err != nil || got == nil {
		t.Fatalf("重试后应有卷记录: %v %v", got, err)
	}
	if got.Capacity != 0 {
		t.Fatalf("重试（capacity:0）继承到失败请求残留上限: capacity=%d want 0", got.Capacity)
	}
}
