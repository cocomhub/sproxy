// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package share

// list_view.go 是 `/api/shares` 的**列表投影**（排序 → 投影 → 分页）。
//
// 为什么放在 share 域而不是装配层：投影只依赖 `Link` 字段与 `time.Now()`，是纯逻辑；
// 放在 `pkg/server` 会让装配根持有业务规则（棘轮 `assembly_budget.tsv` 的意图正是把这类
// 逻辑下放），也无法脱离 HTTP 单测。
//
// 三条不变量：
//  1. **确定性排序**（`OrderLinks`）：`Store.List` 遍历内存 map ⇒ 每次顺序不同，UI 每次
//     刷新行都在跳；按「创建时间倒序 + token 升序」固定。
//  2. **不泄露口令哈希**（`ItemView`）：只暴露 `PasswordProtected` 布尔。
//  3. **分页必须标注截断**（`PageItems`）：没有服务端上限时「只给了 N 个」不能被读成
//     「只有 N 个」。

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// DefaultListLimit 是分享列表的默认页大小（可用 `limit` 覆盖，上限 1000）。
const DefaultListLimit = 200

// maxListLimit 是 `limit` 的硬上限（防单次请求拉爆响应体）。
const maxListLimit = 1000

// ItemView 是 `/api/shares` 的对外投影（列表是运维视图：只暴露「有无口令」，
// **绝不暴露哈希**）。
type ItemView struct {
	Token        string `json:"token"`
	Filename     string `json:"filename"`
	Volume       string `json:"volume,omitempty"`
	CreatedAt    string `json:"created_at"`
	ExpiresAt    string `json:"expires_at"`
	MaxDownloads int    `json:"max_downloads"`
	Downloads    int    `json:"downloads"`
	OneTime      bool   `json:"one_time"`
	ReadOnly     bool   `json:"readonly,omitempty"`
	Watermark    string `json:"watermark,omitempty"`
	// PasswordProtected 只暴露「有无口令」，**绝不暴露哈希**。
	PasswordProtected bool `json:"password_protected,omitempty"`
	Expired           bool `json:"expired"`
}

// OrderLinks 按「创建时间倒序 + token 升序」就地排序并返回同一切片。
//
// token 作 tie-break：同秒创建的两条记录否则会随机换位（排序不稳定在 UI 上等于「行在跳」）。
func OrderLinks(links []*Link) []*Link {
	sort.SliceStable(links, func(i, j int) bool {
		if !links[i].CreatedAt.Equal(links[j].CreatedAt) {
			return links[i].CreatedAt.After(links[j].CreatedAt)
		}
		return links[i].Token < links[j].Token
	})
	return links
}

// BuildItems 把已排序的 Link 投影为对外条目（`expired` 按 now 判定）。
func BuildItems(links []*Link, now time.Time) []ItemView {
	items := make([]ItemView, 0, len(links))
	for _, l := range links {
		if l == nil {
			continue
		}
		expired := !now.Before(l.ExpiresAt) || (l.MaxDownloads > 0 && l.Downloads >= l.MaxDownloads)
		items = append(items, ItemView{
			Token:             l.Token,
			Filename:          l.Filename,
			Volume:            l.Volume,
			CreatedAt:         l.CreatedAt.Format(time.RFC3339),
			ExpiresAt:         l.ExpiresAt.Format(time.RFC3339),
			MaxDownloads:      l.MaxDownloads,
			Downloads:         l.Downloads,
			OneTime:           l.OneTime,
			ReadOnly:          l.ReadOnly,
			Watermark:         l.WatermarkSeed,
			PasswordProtected: l.PasswordHash != "",
			Expired:           expired,
		})
	}
	return items
}

// validateSharePaging 校验显式 limit/offset（非整数 / limit<=0 / offset<0 ⇒ 400）。
func validateSharePaging(rawLimit, rawOffset string) (string, bool) {
	if v := strings.TrimSpace(rawLimit); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return fmt.Sprintf("limit 必须为正整数（收到 %q）", v), false
		}
	}
	if v := strings.TrimSpace(rawOffset); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return fmt.Sprintf("offset 必须为非负整数（收到 %q）", v), false
		}
	}
	return "", true
}

// PageItems 按 `limit`/`offset` 切页并给出总量与是否截断（纯函数）。
//
// 边界语义：**恰好等于上限不判截断**（`truncated` 的经典 off-by-one）；`offset` 越界返回
// 空页且不判截断（没有「还有更多」可言）。
func PageItems(all []ItemView, rawLimit, rawOffset string) (page []ItemView, total int, truncated bool, offset int) {
	total = len(all)
	limit := DefaultListLimit
	if n, err := strconv.Atoi(rawLimit); err == nil && n > 0 {
		limit = n
	}
	if limit > maxListLimit {
		limit = maxListLimit
	}
	if n, err := strconv.Atoi(rawOffset); err == nil && n > 0 {
		offset = n
	}
	if offset >= total {
		return []ItemView{}, total, false, offset
	}
	end := min(offset+limit, total)
	return all[offset:end], total, end < total, offset
}
