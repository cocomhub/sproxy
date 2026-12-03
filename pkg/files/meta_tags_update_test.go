// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// meta_tags_update_test.go 钉住「tags 并入 meta」的**能力层**查询语义
// （2026-12 用户裁定：tags 与 meta 同源，不再单独维护 `.tags` 文件）。
//
// 接线（TagFiles / loadTagsFromStore 走 meta）在后续分片；本文件只锁：
//   - 可选能力查询正确区分「支持 / 不支持 / nil」；
//   - 不支持时调用方必须能安全回落（这里用 nil 返回值体现）。

import (
	"context"
	"errors"
	"testing"

	"github.com/cocomhub/sproxy/pkg/storage"
)

// TestAssertMetaTagsUpdater 可选能力查询：nil / 不支持 / 支持 三种情况。
func TestAssertMetaTagsUpdater(t *testing.T) {
	t.Parallel()
	if _, ok := AssertMetaTagsUpdater(nil); ok {
		t.Fatal("nil policy 不应报告支持")
	}
	if _, ok := AssertMetaTagsUpdater(minimalMetaPolicy{}); ok {
		t.Fatal("未实现 UpdateMetaTags 的 policy 不应报告支持")
	}
	u, ok := AssertMetaTagsUpdater(tagsCapablePolicy{})
	if !ok || u == nil {
		t.Fatal("实现了 UpdateMetaTags 的 policy 应报告支持")
	}
}

// minimalMetaPolicy 只满足 FileMetaPolicy 最小集（**不支持** tags 能力）。
type minimalMetaPolicy struct{}

func (minimalMetaPolicy) Enabled() bool { return true }

func (minimalMetaPolicy) WriteMeta(context.Context, string, *storage.Root, string, map[string]any) error {
	return nil
}

func (minimalMetaPolicy) VerifyDownload(_ context.Context, _ *storage.Root, _ string, r SeekReadCloser) (SeekReadCloser, error) {
	return r, nil
}

func (minimalMetaPolicy) ReadMetaRaw(context.Context, *storage.Root, string) ([]byte, error) {
	return nil, errors.New("not implemented")
}

func (minimalMetaPolicy) UpdateMetaExtra(context.Context, string, *storage.Root, string, map[string]any) error {
	return nil
}

// tagsCapablePolicy 在 minimal 基础上实现 UpdateMetaTags（可选能力）。
type tagsCapablePolicy struct{ minimalMetaPolicy }

func (tagsCapablePolicy) UpdateMetaTags(context.Context, string, *storage.Root, string, []string) error {
	return nil
}

// 编译期：两者都仍是合法 FileMetaPolicy（可选能力不影响主接口）。
var (
	_ FileMetaPolicy = minimalMetaPolicy{}
	_ FileMetaPolicy = tagsCapablePolicy{}
)
