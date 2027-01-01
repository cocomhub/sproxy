// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

import (
	"net/http"
	"strings"
	"testing"
)

// TestListObjectsV2_StartAfterDelimiterSkipsCommonPrefix 锁定 start-after + delimiter 与
// v1 marker 同口径：游标比较的是聚合后的项键（CommonPrefix 或原始键）。旧实现先按原始键
// 过滤再聚合，dir/ 下的键（dir/a.txt > dir/）仍通过过滤 ⇒ 游标 dir/ 被重新返回。
func TestListObjectsV2_StartAfterDelimiterSkipsCommonPrefix(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	f.writeUserFile("top.txt", []byte("a"))
	f.writeUserFile("dir/a.txt", []byte("b"))
	f.writeUserFile("z.txt", []byte("c"))

	body := f.do(http.MethodGet, "/s3/?list-type=2&delimiter=/&start-after=dir/", nil, true).Body.String()
	if strings.Contains(body, "<Prefix>dir/</Prefix>") {
		t.Fatalf("start-after=dir/ 不应再次返回 CommonPrefix dir/: %q", body)
	}
	if !strings.Contains(body, "<Key>top.txt</Key>") || !strings.Contains(body, "<Key>z.txt</Key>") {
		t.Fatalf("start-after 之后的对象应正常返回: %q", body)
	}
}
