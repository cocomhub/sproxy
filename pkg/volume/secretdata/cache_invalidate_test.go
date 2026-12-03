// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// cache_invalidate_test.go 锁定「解密失败 ⇒ 让下游缓存失效 ⇒ 重试一次」（2026-12-03）。
//
// 真机实测背景：篡改缓存窗口密文 1 字节后 `secretdata` 解密失败 ⇒ 500 ⇒ 客户端失败。
// fail-closed 本身正确（未返回坏数据），但缓存是**加速层**：其数据损坏应表现为 **miss**
// （回源重取），而不是让该文件永久读失败（此前只能人工清缓存）。

import (
	"context"
	"errors"
	"sync"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// recordingInvalidator 记录失效调用（嵌入 FS 复用其余方法）。
type recordingInvalidator struct {
	syncpkg.FS
	mu      sync.Mutex
	got     []string
	failErr error
}

func (r *recordingInvalidator) InvalidateCachedObject(_ context.Context, rel string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got = append(r.got, rel)
	return r.failErr
}

func (r *recordingInvalidator) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.got...)
}

// TestWithCacheInvalidateRetry_NoInvalidatorReturnsOrig 无缓存层 ⇒ 直接返回原错误（不重试）。
func TestWithCacheInvalidateRetry_NoInvalidatorReturnsOrig(t *testing.T) {
	t.Parallel()
	orig := errors.New("decrypt failed")
	called := false
	got, ok, err := (&SecretdataFS{}).withCacheInvalidateRetry(context.Background(), "s/x", nil, func() ([]byte, error) {
		called = true
		return nil, nil
	}, orig)
	if called {
		t.Fatal("无失效能力时不得重试（避免无谓拉取）")
	}
	if !ok || !errors.Is(err, orig) || got != nil {
		t.Fatalf("应原样返回原错误：ok=%v err=%v", ok, err)
	}
}

// TestWithCacheInvalidateRetry_InvalidateFailsSkipsRetry 失效失败 ⇒ 不重试（否则必再命中坏条目）。
func TestWithCacheInvalidateRetry_InvalidateFailsSkipsRetry(t *testing.T) {
	t.Parallel()
	inv := &recordingInvalidator{failErr: errors.New("pool err")}
	orig := errors.New("decrypt failed")
	called := false
	_, ok, err := (&SecretdataFS{}).withCacheInvalidateRetry(context.Background(), "s/x", inv, func() ([]byte, error) {
		called = true
		return []byte("ok"), nil
	}, orig)
	if called {
		t.Fatal("失效失败时不得重试")
	}
	if !ok || !errors.Is(err, orig) {
		t.Fatalf("应返回原错误：%v", err)
	}
	if g := inv.snapshot(); len(g) != 1 || g[0] != "s/x" {
		t.Fatalf("应调用失效且传视图相对键：%v", g)
	}
}

// TestWithCacheInvalidateRetry_RetrySucceeds 失效成功 + 重试成功 ⇒ 返回新数据。
func TestWithCacheInvalidateRetry_RetrySucceeds(t *testing.T) {
	t.Parallel()
	inv := &recordingInvalidator{}
	want := []byte("fresh-from-remote")
	got, ok, err := (&SecretdataFS{}).withCacheInvalidateRetry(context.Background(), "s/y", inv, func() ([]byte, error) {
		return want, nil
	}, errors.New("decrypt failed"))
	if err != nil || !ok {
		t.Fatalf("重试成功应返回数据：ok=%v err=%v", ok, err)
	}
	if string(got) != string(want) {
		t.Fatalf("应返回重试结果：%q", got)
	}
	if g := inv.snapshot(); len(g) != 1 {
		t.Fatalf("应失效一次：%v", g)
	}
}

// TestWithCacheInvalidateRetry_RetryFailsReturnsRetryErr 重试仍失败 ⇒ 返回**重试的**错误（真损坏）。
func TestWithCacheInvalidateRetry_RetryFailsReturnsRetryErr(t *testing.T) {
	t.Parallel()
	inv := &recordingInvalidator{}
	orig := errors.New("decrypt failed (cached)")
	retryErr := errors.New("decrypt failed (remote)")
	_, ok, err := (&SecretdataFS{}).withCacheInvalidateRetry(context.Background(), "s/z", inv, func() ([]byte, error) {
		return nil, retryErr
	}, orig)
	if !ok || !errors.Is(err, retryErr) {
		t.Fatalf("应返回重试错误（区分缓存损坏 vs 真损坏）：%v", err)
	}
	if errors.Is(err, orig) {
		t.Fatal("不应返回原（缓存）错误 —— 否则无法区分缓存损坏与真损坏")
	}
}

// TestWithCacheInvalidateRetry_RetryUnavailableReturnsOrig 重试不可用（拉取失败）⇒ 原错误。
func TestWithCacheInvalidateRetry_RetryUnavailableReturnsOrig(t *testing.T) {
	t.Parallel()
	inv := &recordingInvalidator{}
	orig := errors.New("decrypt failed")
	_, ok, err := (&SecretdataFS{}).withCacheInvalidateRetry(context.Background(), "s/w", inv, func() ([]byte, error) {
		return nil, errCacheRetryUnavailable
	}, orig)
	if !ok || !errors.Is(err, orig) {
		t.Fatalf("重试不可用应返回原错误：%v", err)
	}
}
