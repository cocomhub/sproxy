// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretsview

import (
	"sort"
	"strings"

	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// ReferencedVolumes 返回引用默认 secrets 桶某密钥的卷名（owner 视图 + 全局卷；
// 配置/用户卷均查 Extra.secret_url）。结果去重并排序，供删除密钥前拦截使用。
func ReferencedVolumes(set *registry.Set, owner, name string) []string {
	if set == nil {
		return nil
	}
	target := "secrets://default-secrets/" + name
	seen := map[string]bool{}
	var out []string
	for _, v := range set.All() {
		if v.Owner != "" && v.Owner != owner {
			continue
		}
		if v.Extra == nil {
			continue
		}
		s, _ := v.Extra["secret_url"].(string)
		if strings.TrimSpace(s) != target || seen[v.Name] {
			continue
		}
		seen[v.Name] = true
		out = append(out, v.Name)
	}
	sort.Strings(out)
	return out
}
