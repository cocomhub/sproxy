// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package authn

// identity.go 是**请求身份上下文**的唯一实现：把 HTTP 请求的认证结果（Principal /
// actor / entryID）放进 `context.Context` 并读回。
//
// 为什么住在 `pkg/authn` 而不是装配根（2026-12 上移）：这些 key 与读写函数操作的是
// `authn.Principal` 本身 —— 「Principal 的类型」和「它怎么进出 ctx」是同一件事的两面。
// 放在装配根会让任何需要读身份的层（gateway / syncmgr / tools）都得 import 装配根
// （R6 反向依赖）；上移后它们只依赖 `pkg/authn`。

import (
	"context"
)

type actorCtxKey struct{}
type entryIDCtxKey struct{}
type principalCtxKey struct{}

// WithActor 把操作主体（AccessKey / APIKey 名）写入请求 ctx。
func WithActor(ctx context.Context, actor string) context.Context {
	return context.WithValue(ctx, actorCtxKey{}, actor)
}

// ActorFrom 返回请求 ctx 中的操作主体（未认证时返回 ""）。
func ActorFrom(ctx context.Context) string {
	v, _ := ctx.Value(actorCtxKey{}).(string)
	return v
}

// WithEntryID 把本次验签**实际命中**的 SK 条目 ID 写入 ctx。
func WithEntryID(ctx context.Context, entryID string) context.Context {
	return context.WithValue(ctx, entryIDCtxKey{}, entryID)
}

// EntryIDFrom 返回 ctx 中的 SK 条目 ID（未设置返回 ""）。
func EntryIDFrom(ctx context.Context) string {
	v, _ := ctx.Value(entryIDCtxKey{}).(string)
	return v
}

// WithPrincipal 把认证命中的 Principal 写入 ctx。
func WithPrincipal(ctx context.Context, p *Principal) context.Context {
	return context.WithValue(ctx, principalCtxKey{}, p)
}

// PrincipalFrom 返回 ctx 中的 Principal（未认证返回 nil）。
func PrincipalFrom(ctx context.Context) *Principal {
	p, _ := ctx.Value(principalCtxKey{}).(*Principal)
	return p
}

// OwnerVisible 报告请求者是否可见某任务（**唯一实现**：cloud 与 syncmgr 共用）。
//
//   - 请求者 owner 为空（管理员 / 未认证）⇒ 可见全部；
//   - 请求者 owner 非空 ⇒ 任务 owner 为空（全局 / 旧任务，兼容所有用户）或与请求者一致才可见。
//
// 空 owner 任务对所有人可见是刻意设计：不破坏现有未认证/单用户部署（旧任务与未认证
// 创建的任务无归属），且让空 owner 请求者承担管理员语义。
func OwnerVisible(taskOwner, reqOwner string) bool {
	if reqOwner == "" {
		return true
	}
	return taskOwner == "" || taskOwner == reqOwner
}
