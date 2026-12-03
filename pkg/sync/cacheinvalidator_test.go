// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

// cacheinvalidator_test.go 锁定「缓存失效」可选能力（2026-12-03）。
//
// 语义：缓存是加速层，其数据损坏应表现为 **miss**（回源重取）而非读失败。
// 判定权在卷层（它知道密文边界），故卷层在解密/校验失败时调用本能力失效该对象。

import (
	"context"
	"errors"
	"testing"
)

// fakeInvalidator 记录失效调用。
type fakeInvalidator struct {
	FS
	got []string
	err error
}

func (f *fakeInvalidator) InvalidateCachedObject(_ context.Context, rel string) error {
	f.got = append(f.got, rel)
	return f.err
}

// TestAssertCacheInvalidator_Detects 能力探测：实现者被识别，未实现者返回 nil。
func TestAssertCacheInvalidator_Detects(t *testing.T) {
	t.Parallel()
	impl := &fakeInvalidator{}
	if AssertCacheInvalidator(impl) == nil {
		t.Fatal("实现 CacheInvalidator 的 FS 必须被识别")
	}
	if AssertCacheInvalidator(&fakePlainFS{}) != nil {
		t.Fatal("未实现该能力的 FS 必须返回 nil（调用方据此跳过）")
	}
	if AssertCacheInvalidator(nil) != nil {
		t.Fatal("nil FS 必须返回 nil")
	}
}

// TestCacheInvalidator_PropagatesError 错误必须上抛（调用方据此记 Warn，但不阻断业务）。
func TestCacheInvalidator_PropagatesError(t *testing.T) {
	t.Parallel()
	wantErr := errors.New("boom")
	impl := &fakeInvalidator{err: wantErr}
	if err := AssertCacheInvalidator(impl).InvalidateCachedObject(context.Background(), "a/b"); !errors.Is(err, wantErr) {
		t.Fatalf("错误必须上抛：%v", err)
	}
	if len(impl.got) != 1 || impl.got[0] != "a/b" {
		t.Fatalf("应收到视图相对键：%v", impl.got)
	}
}

// forwardInvalidator 是「装饰器」测试替身：只转发不漏接（验证链式传播）。
type forwardInvalidator struct {
	FS
	next CacheInvalidator
	got  []string
}

func (f *forwardInvalidator) InvalidateCachedObject(ctx context.Context, rel string) error {
	f.got = append(f.got, rel)
	if f.next == nil {
		return nil
	}
	return f.next.InvalidateCachedObject(ctx, rel)
}

// TestCacheInvalidator_ChainPropagates 锁定「装饰链上逐层转发，最终到达缓存层」。
//
// 这是本能力最容易被漏掉的一环：任一中间装饰器不转发 ⇒ `AssertCacheInvalidator` 在
// 视图 FS 上仍成立（类型恒实现）但**调用会静默无效** ⇒ 失效永不生效。
// R24 聚合接口（`DecoratorCapabilities`）用**编译期**保证所有装饰器都转发，本用例用
// **运行期**再确认一次传播语义。
func TestCacheInvalidator_ChainPropagates(t *testing.T) {
	t.Parallel()
	leaf := &fakeInvalidator{}
	mid := &forwardInvalidator{next: leaf}
	outer := &forwardInvalidator{next: mid}

	if err := AssertCacheInvalidator(outer).InvalidateCachedObject(context.Background(), "s/a/b"); err != nil {
		t.Fatalf("失效链应成功：%v", err)
	}
	if len(leaf.got) != 1 || leaf.got[0] != "s/a/b" {
		t.Fatalf("最内层（缓存层）必须收到失效键：%v", leaf.got)
	}
	if len(outer.got) != 1 || len(mid.got) != 1 {
		t.Fatalf("每一层都应转达：outer=%v mid=%v", outer.got, mid.got)
	}
}
