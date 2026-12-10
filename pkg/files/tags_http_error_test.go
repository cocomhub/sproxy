// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// TestTagSaveHTTPError_Mapping 锁定「标签保存失败」的状态码映射：
// 能力未实现 ⇒ **501**（真机 2026-12-10：外部卷返回 500，用户误以为服务器故障）；
// 文件不存在 ⇒ 404（并发 rename/delete）；其它 ⇒ 500。
func TestTagSaveHTTPError_Mapping(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"未实现能力", fmt.Errorf("底层未实现 UpdateMetaExtra: %w", syncpkg.ErrUnsupported), http.StatusNotImplemented},
		{"文件不存在", fmt.Errorf("stat: %w", os.ErrNotExist), http.StatusNotFound},
		{"普通失败", errors.New("boom"), http.StatusInternalServerError},
	}
	for _, c := range cases {
		if got := tagSaveHTTPError(c.err).Status; got != c.want {
			t.Fatalf("%s：状态码 %d，期望 %d", c.name, got, c.want)
		}
	}
}
