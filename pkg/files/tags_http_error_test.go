// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// tags_http_error_test.go 锁定「标签写入失败 → HTTP 状态」的映射（2026-12-04）。
//
// 场景：打标与 rename/delete **并发**时，`UpdateMetaExtra` 的条目已被移走 ⇒ 必须映射
// **404「文件不存在」**（客户端可见的真实原因），而不是 500（误导为服务器故障）。
//
// 为什么要单独测这个纯函数：构造"预检通过 → 写入时条目已消失"需要**真实外部卷 +
// MetaExtraUpdater 后端**（`registry.Set.ExternalFS` 对本地卷返回 nil，现有夹具造不出），
// 而映射逻辑本身是纯的 ⇒ 抽成 `tagSaveHTTPError` 后用零夹具成本锁定。

import (
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"testing"
)

// TestTagSaveHTTPError_AbsentIs404 条目已不存在 ⇒ 404（并发 rename/delete 语义）。
func TestTagSaveHTTPError_AbsentIs404(t *testing.T) {
	t.Parallel()
	// 包装形态与卷层一致：`fmt.Errorf("...: %w", fs.ErrNotExist)`。
	err := fmt.Errorf("secretdata: UpdateMetaExtra 文件不存在: x.bin: %w", fs.ErrNotExist)
	he := tagSaveHTTPError(err)
	if he == nil || he.Status != http.StatusNotFound {
		t.Fatalf("条目已消失应 404, got %+v", he)
	}
	if he.Message != errMsgTagsFileNotFound {
		t.Fatalf("文案应为「文件不存在」, got %q", he.Message)
	}
}

// TestTagSaveHTTPError_OtherIs500 **反证**：非「不存在」类错误仍是 500（不得把真故障伪装成 404）。
func TestTagSaveHTTPError_OtherIs500(t *testing.T) {
	t.Parallel()
	for _, err := range []error{
		errors.New("上传失败"),
		fmt.Errorf("包装: %w", errors.New("disk full")),
		fs.ErrPermission,
	} {
		he := tagSaveHTTPError(err)
		if he == nil || he.Status != http.StatusInternalServerError {
			t.Fatalf("%v 应 500（不得伪装 404）, got %+v", err, he)
		}
	}
}
