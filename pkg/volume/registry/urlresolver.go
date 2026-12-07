// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package registry

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"strings"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// OpenURLFromFS 是**普通外部后端 `OpenURL` 的唯一实现**：把
// `<scheme>://<volume>/<relPath>` 形式的 URL 解析为卷内相对路径 `relPath`，
// 再经该卷的 `sync.FS.OpenRead` 读取内容。
//
// 语义（fail-closed，绝不"猜"一个路径出来）：
//   - URL 解析失败 / 无 path / path 去掉前导 `/` 后为空 ⇒ 报错；
//   - 读失败 ⇒ 错误带 `rel`（便于定位是「路径错」还是「后端不可用」）；
//   - 不做主机/卷名校验：那是装配层 ResolveURL 的职责（本函数只做 **卷内** 寻址）。
//
// 为什么收敛（2026-12-05）：`ftp` / `sftp` / `webdav` / `ext/s3` 四个外部后端各写一份
// 逐字相同的实现，只有错误文案前缀不同。转存/直接读链路依赖这条解析，四处漂移意味着
// 「同一个 URL 在不同卷类型下解析结果不同」——这是最难查的一类缺陷。
func OpenURLFromFS(ctx context.Context, label string, fs syncpkg.FS, urlStr string) (io.ReadCloser, error) {
	u, err := url.Parse(urlStr)
	if err != nil {
		return nil, fmt.Errorf("%s OpenURL: 解析 %q 失败: %w", label, urlStr, err)
	}
	rel := strings.TrimPrefix(u.Path, "/")
	if rel == "" {
		return nil, fmt.Errorf("%s OpenURL: %q 无路径（空 rel）", label, urlStr)
	}
	rc, err := fs.OpenRead(ctx, rel)
	if err != nil {
		return nil, fmt.Errorf("%s OpenURL: 读取 %q: %w", label, rel, err)
	}
	return rc, nil
}
