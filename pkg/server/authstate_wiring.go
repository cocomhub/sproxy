// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"time"

	"github.com/cocomhub/sproxy/pkg/server/authstate"
)

// 装配根保留**类型别名 + 常量别名**（既有调用点零改动；别名不是薄封装）。
type (
	totpNoncePool    = authstate.NoncePool
	loginFailTracker = authstate.FailTracker
)

const (
	maxTotpNoncePool           = authstate.MaxNoncePool
	totpNonceTTL               = authstate.NonceTTL
	loginFailTrackerMaxEntries = authstate.MaxFailTrackerEntries
)

// 哨兵错误别名（login handler 按分类计费用）。
// errNonceUnknown 是「nonce 未知」哨兵别名（login handler 按分类计费用）。
var errNonceUnknown = authstate.ErrNonceUnknown

// newTotpNoncePool 构造 nonce 池（时钟注入 ⇒ 测试可控）。
func newTotpNoncePool(clock func() time.Time) *totpNoncePool {
	return authstate.NewNoncePool(clock)
}

// newLoginFailTracker 构造失败锁定表。
func newLoginFailTracker() *loginFailTracker { return authstate.NewFailTracker() }
