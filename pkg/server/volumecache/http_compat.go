// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumecache

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/cocomhub/sproxy/internal/httpjson"
	"github.com/cocomhub/sproxy/internal/textx"
	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

const (
	// msgInvalidRequestBody 是请求体校验失败的统一文案。
	msgInvalidRequestBody = "请求体不合法"
	// volumeSettingsMaxBody 是卷设置请求体上限。
	volumeSettingsMaxBody = 1 << 20
)

// settingsErrorStatus 把后端设置错误映射为 HTTP 状态码（400 判据：用户输入问题）。
// SettingsErrorStatus 把卷设置注册表的哨兵错误映射为 HTTP 状态码。
//
// 唯一实现（2026-12-05 收敛）：`pkg/server` 侧原有一份逐字相同的副本
// （`volume_settings_api.go`），现委托本函数。
func SettingsErrorStatus(err error) int {
	switch {
	case errors.Is(err, registry.ErrSettingsVersionConflict):
		return http.StatusConflict
	case errors.Is(err, registry.ErrSettingsSectionUnsupported):
		return http.StatusMethodNotAllowed
	case errors.Is(err, registry.ErrSettingsPayloadInvalid):
		return http.StatusBadRequest
	default:
		return http.StatusInternalServerError
	}
}

// safeSettingsError 生成**可入审计**的错误摘要（客户端输入类保留原因，内部错误只留类别）。
func safeSettingsError(err error) string {
	switch SettingsErrorStatus(err) {
	case http.StatusBadRequest, http.StatusConflict, http.StatusMethodNotAllowed:
		return truncateIssuesDetail(err.Error(), 200)
	default:
		return "内部错误"
	}
}

// truncateIssuesDetail 按 rune 边界截断（含省略提示）。
func truncateIssuesDetail(s string, n int) string {
	return textx.TruncateRunes(s, n, "…")
}

// CacheSettingsSection 是卷设置里的缓存分区名。
const CacheSettingsSection = "cache"

// SettingsStoreKey 返回给定卷的缓存设置存储键（按卷名隔离）。
func SettingsStoreKey(volume string) string { return cacheSettingsStoreKey(volume) }

// RunCacheRecover 对全部池执行一轮 `awaiting_upload` 补传（周期任务入口）。
func (s *Service) RunCacheRecover(ctx context.Context) {
	if s == nil {
		return
	}
	mgrs := s.CacheRecoverManagers(s.VerifyViewsSnapshot())
	if mgrs == nil {
		return
	}
	_, _ = RunCacheRecoverOnce(ctx, mgrs)
}

// RunCacheRecoverOnce 顺序执行各池补传并汇总（单池失败不阻断其余池）。
func RunCacheRecoverOnce(ctx context.Context, managers []*cache.RecoverManager) (int, error) {
	return runCacheRecover(ctx, managers)
}

// MetricsHandler 渲染本域自己的指标段（供测试与装配层 `/metrics` 拼接）。
func (s *Service) MetricsHandler(w http.ResponseWriter, _ *http.Request) {
	var b strings.Builder
	s.RenderRemoteCacheMetrics(&b)
	_, _ = io.WriteString(w, b.String())
}

// PolicyForForTest 暴露池策略（**仅供测试**：跨包测试需要构造与生产一致的装饰器）。
func (s *Service) PolicyForForTest(poolName, volumeName string, allowPrivate bool, prefixProvider func() []string) (*cache.Policy, error) {
	return s.policyFor(poolName, volumeName, allowPrivate, prefixProvider)
}

// CipherPrefixesProviderForTest 暴露密文前缀提供者（**仅供测试**）。
func (s *Service) CipherPrefixesProviderForTest(volumeName string) func() []string {
	return s.cipherPrefixesProvider(volumeName)
}

// CacheSettingsRoutesForTest 挂载卷设置路由（**仅供测试**：只覆盖 cache 分区，
// 权限判定属装配层 routeWrapper 职责）。
func (s *Service) CacheSettingsRoutesForTest() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/volumes/{name}/settings", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		view, verr := s.cacheSettingsView(r.Context(), name)
		if verr != nil {
			code := SettingsErrorStatus(verr)
			httpjson.Send(w, code, map[string]any{"success": false, "message": verr.Error()})
			return
		}
		httpjson.Send(w, http.StatusOK, map[string]any{"success": true, "settings": []any{
			map[string]any{"key": CacheSettingsSection, "label": "缓存", "value": view},
		}})
	})
	mux.HandleFunc("PUT /api/volumes/{name}/settings/{section}", func(w http.ResponseWriter, r *http.Request) {
		s.HandleCacheSettingsPut(w, r, r.PathValue("name"), r.PathValue("section"))
	})
	return mux
}

// SetDeps 注入跨域能力（装配层在 RegisterRoutes 内一次性调用；测试可同入口覆盖）。
// 未装配时各访问器退化为「无」（见 deps_accessors.go），绝不 panic。
func (s *Service) SetDeps(d Deps) { s.d = d }

// CachedFSForTest 返回某卷的缓存装饰器（**仅供测试**）。
func (s *Service) CachedFSForTest(name string) *cache.CachedFS { return s.cachedFS(name) }

// VerifyBindingForTest 暴露核对 worker 的绑定快照（**仅供测试**）。
func (s *Service) VerifyBindingForTest(poolName string) (volName string, running, known bool) {
	return s.verifyBinding(poolName)
}

// MarkCipherSourceForTest 记录密文来源（**仅供测试**：跨包测试需构造非空密文视图）。
func (s *Service) MarkCipherSourceForTest(wrapper, volumeName, prefix string) {
	s.markCipherSource(wrapper, volumeName, prefix)
}

// CipherPrefixesForTest 返回某卷的密文源前缀（**仅供测试**）。
func (s *Service) CipherPrefixesForTest(volumeName string) []string {
	return s.cipherPrefixes(volumeName)
}

// VolumeCacheExtra 解析卷 extra 里的 cache 段（装配层与跨包测试的只读入口）。
func VolumeCacheExtra(name string, extra map[string]any) (config.VolumeCacheExtra, bool, error) {
	return volumeCacheExtra(name, extra)
}
