// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package pikpak

// normalize_share_url_test.go 钉住「分享地址归一」判据（2026-12-07 真机）：
// keepshare 镜像的 id 是容器 id ⇒ 必须跟随重定向拿真实 pikpak share id，
// 否则匿名/账号区解析恒 NOT_FOUND。

import (
	"context"
	"strings"
	"testing"
)

func TestNormalizeShareURL_DirectMyPikPak(t *testing.T) {
	t.Parallel()
	u, id, err := NormalizeShareURL(context.Background(), nil, "https://mypikpak.com/s/ABC123")
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if id != "ABC123" || u == "" {
		t.Fatalf("应直接返回 share id：url=%q id=%q", u, id)
	}
}

// TestNormalizeShareURL_NonKeepshareNoFollow 非 keepshare ⇒ 不跟随重定向，直接解析 id
// （keepshare 分支由既有 followKeepshareShareID 用例覆盖；此处锁定「不该 follow 的场景」）。
func TestNormalizeShareURL_NonKeepshareNoFollow(t *testing.T) {
	t.Parallel()
	u, id, err := NormalizeShareURL(context.Background(), nil, "https://mypikpak.net/s/XYZ789")
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if id != "XYZ789" || !strings.Contains(u, "XYZ789") {
		t.Fatalf("url=%q id=%q", u, id)
	}
}

func TestNormalizeShareURL_Invalid(t *testing.T) {
	t.Parallel()
	if _, _, err := NormalizeShareURL(context.Background(), nil, "https://example.com/not-a-share"); err == nil ||
		!strings.Contains(err.Error(), "share") {
		t.Fatalf("非法分享地址必须报错：%v", err)
	}
}

// TestNormalizeShareURL_KeepshareNeedsClient keepshare 且 client=nil ⇒ 明确报错
// （否则容器 id 被当 share id ⇒ 下游恒 NOT_FOUND，真机 2026-12-07 踩到）。
func TestNormalizeShareURL_KeepshareNeedsClient(t *testing.T) {
	t.Parallel()
	_, _, err := NormalizeShareURL(context.Background(), nil,
		"https://keepshare.org/pXXXXXXX/magnet:?xt=urn:btih:EXAMPLE")
	if err == nil || !strings.Contains(err.Error(), "HTTP client") {
		t.Fatalf("keepshare 缺 client 必须报错：%v", err)
	}
}
