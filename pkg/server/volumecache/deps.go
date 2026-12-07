// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumecache

import (
	"context"
	"net/http"

	"github.com/cocomhub/sproxy/internal/httpjson"
	"github.com/cocomhub/sproxy/pkg/server/metrics"
	"github.com/cocomhub/sproxy/pkg/state"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/enclosure"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// Deps 是本域需要的**跨域能力**（装配层在 Build 时注入）。
//
// 为什么用函数类型而非接口：装配根的方法集随请求变化（ctx 注入/deps 分组），
// 函数类型让装配层只需提供闭包，且本包不 import 装配根（R6）。
//
// 全部为 nil 安全：未装配时相应能力退化为「无」（见各访问器）。
type Deps struct {
	// VolSet 返回卷集合（建池期未就绪 ⇒ nil；BindVolumeSet 之后可用）。
	VolSet func() *registry.Set
	// VolumeAllowedFor 判定 owner 是否可用某卷（ACL）。
	VolumeAllowedFor func(owner, volName string) bool
	// Owner 从请求解析归属租户（未认证 ⇒ 空串）。
	Owner func(*http.Request) string
	// NormalizeOwner 归一化 owner 名（大小写/别名）。
	NormalizeOwner func(string) string
	// RoleOfRequest 解析请求角色（admin/user）。
	RoleOfRequest func(*http.Request) string
	// EmitEvent 上报事件（装配层映射为审计条目）。
	EmitEvent func(ctx context.Context, evt Event)

	// SettingsStateStore 返回卷设置的共享状态后端（**已含**本地兜底；未装配 ⇒ nil）。
	SettingsStateStore func() state.StateStore
	// SettingsStateDir 返回本地设置落盘目录（StateStore 也为 nil 时的最终兜底）。
	SettingsStateDir func() string
	// CollectVolumeSettings 枚举卷设置（供总览）。
	CollectVolumeSettings func(ctx context.Context, be registry.ExternalBackend) ([]registry.VolumeSettings, bool, error)
	// AuditSettings 落卷设置审计（result/detail 由调用方给）。
	AuditSettings func(ctx context.Context, name, section, result, detail string)

	// Metrics 返回运行期指标注册表（未注入 ⇒ 缓存侧指标不记录）。
	Metrics func() *metrics.Metrics
}

// Event 是本域的审计事件形态（装配层映射到 server.AuditEvent）。
//
// 为什么包内自定：审计结构含装配层专属字段（Actor/Mesh/RequestID/SourceIP 由 ctx 派生），
// 本域只关心业务维度 ⇒ 自带最小结构，由 Deps.AuditEvent 完成补齐。
type Event struct {
	Action     string
	Volume     string
	ObjectType string
	Object     string
	Result     string
	Detail     string
}

// 审计结果取值（与 pkg/audit.Result* 同值；包内自带避免跨域字面量）。
const (
	auditResultSuccess = "success"
	auditResultDenied  = "denied"
	auditResultError   = "error"
)

// volumeTypePrivate 判定卷内容是否「私有」（不进共享缓存）。
//
// 与 pkg/server 同语义：加密卷恒私有；其余按是否直链判定。
func volumeTypePrivate(typ string, directLink bool) bool {
	if typ == volume.TypeSecretdata {
		return true
	}
	return !directLink
}

// vcExtraStr 读取卷 extra 的字符串键（缺省空串）。
func vcExtraStr(extra map[string]any, key string) string {
	if extra == nil {
		return ""
	}
	str, _ := extra[key].(string)
	return str
}

// isEnclosureDecl 判定卷声明是否为封装卷（nested enclosure）。
func isEnclosureDecl(typ string, extra map[string]any) bool {
	return enclosure.IsDeclared(volume.Volume{Type: typ, Extra: extra})
}

// sendJSON 写出 JSON 响应（唯一实现 internal/httpjson；参数顺序 body→code 与本域一致）。
func sendJSON(w http.ResponseWriter, body any, code int) {
	httpjson.Send(w, code, body)
}

// sendJSONResponse 是本域历史名（等价 sendJSON）。
func sendJSONResponse(w http.ResponseWriter, body any, code int) {
	sendJSON(w, body, code)
}
