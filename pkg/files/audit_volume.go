// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import "context"

type auditVolumeKey struct{}

// WithAuditVolume 把本次文件操作的卷归属注入 ctx，供审计适配器写入结构化 Volume。
// 为空时返回原 ctx（旧装配/无卷场景零回归）。
func WithAuditVolume(ctx context.Context, volume string) context.Context {
	if volume == "" {
		return ctx
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, auditVolumeKey{}, volume)
}

// AuditVolumeFrom 取出 ctx 中注入的卷归属（未注入返回空串）。
func AuditVolumeFrom(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(auditVolumeKey{}).(string)
	return v
}
