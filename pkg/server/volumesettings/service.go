// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumesettings

// volume_settings_api.go 实现**卷详情与设置分区**的 HTTP 面
// （设计 docs/designs/2026-11-26-secretdata-block-policy-rules.md §8）。
//
// 形态选择（用户裁定 2026-11-26「每个卷新增详情按钮，在 secretdata 卷详细中新增分块规则模块，
// 后续不同类型的卷新增配置功能都采用类似方式」）：详情与设置是**通用容器**——分区列表由后端
// 能力（registry.SettingsProvider/SettingsWriter）驱动，装配层不含任何卷型专有分支。后续卷型
// 新增配置只需实现能力并声明字段，**不改路由、不改前端框架**。
//
// 路径为什么是 `/{name}/detail` 而不是 `/{name}`：卷名只受 storage.ValidSegmentName 约束，
// `export`/`user`/`refresh` 等都是**合法卷名**；若详情挂在两段通配路径上，名为 export 的卷
// 永远打不开详情（字面段优先于通配段）。三段形态与既有 `/meta-audit`、`/orphans`、`/trace`、
// `/explain` 同风格，结构性无歧义（已用最小 ServeMux 用例实测）。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"sync"

	"github.com/cocomhub/sproxy/internal/textx"
	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/storage"

	"github.com/cocomhub/sproxy/pkg/server/volumecache"

	"github.com/cocomhub/sproxy/pkg/server/externalsource"

	"github.com/cocomhub/sproxy/internal/httpjson"
	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/state"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// auditActionVolumeSettingsUpdate 是「写卷设置」的业务审计动作（R35-b 登记项）。

// 业务审计结果取值（**必须**用既有契约 success/denied/error）：审计控制台、/api/audit?result=
// 筛选与通知规则都按这套值判定；自造 ok/failed 会让成功事件显示成红「失败」且筛不到。
const (
	auditResultSuccess = "success"
	auditResultDenied  = "denied"
	auditResultError   = "error"
)

// volumeSettingsMaxBody 是设置写入请求体上限（规则集是文本，1 MiB 远超实际需要）。
const volumeSettingsMaxBody = 1 << 20

// volumeSettingsAccess 是卷设置面的访问判定结果。
type volumeSettingsAccess struct {
	vol volume.Volume
	be  registry.ExternalBackend
}

// resolveVolumeSettingsAccess 执行权限门（顺序不可交换，见设计 §8.1）：
//
//	① 可见性：卷必须在 externalsource.EgressVisibleView(AllowedVolumes(all, owner), owner) 内，否则 404
//	   （他人私有卷是 owner-only ACL ⇒ 在这里就 404，不泄露「该卷存在且属于别人」）；
//	② 写权限：卷在**请求者自己的**用户卷内 ⇒ 允许；否则需 admin ⇒ 否则 403。
//
// 读只需 ①。返回 (ok=false, status) 时调用方直接回该状态码（并记审计）。
func (s *Service) ResolveAccess(r *http.Request, name string, write bool) (volumeSettingsAccess, int, string) {
	owner := storage.NormalizeOwner(authn.ActorFrom(r.Context()))
	if s.set() == nil {
		return volumeSettingsAccess{}, http.StatusServiceUnavailable, "卷功能未装配"
	}
	visible := externalsource.EgressVisibleView(volume.AllowedVolumes(s.set().All(), owner), owner)
	var vol volume.Volume
	found := false
	for _, v := range visible {
		if v.Name == name {
			vol, found = v, true
			break
		}
	}
	if !found {
		return volumeSettingsAccess{}, http.StatusNotFound, "卷不存在"
	}
	// **be 可以为 nil**：本地卷（默认卷）没有外部后端，但它是可见卷、卷表里有「详情」按钮
	// ⇒ 必须 200 + 空 settings（「此卷暂无可调配置」），不能报「卷不存在」。
	be := s.set().ExternalFor(owner, name)
	if !write {
		return volumeSettingsAccess{vol: vol, be: be}, http.StatusOK, ""
	}
	if s.isOwnUserVolume(r, owner, name) {
		return volumeSettingsAccess{vol: vol, be: be}, http.StatusOK, ""
	}
	if roleOfRequest(r) != string(accesskey.RoleAdmin) {
		return volumeSettingsAccess{vol: vol, be: be}, http.StatusForbidden,
			"卷设置仅卷所有者或管理员可修改"
	}
	return volumeSettingsAccess{vol: vol, be: be}, http.StatusOK, ""
}

// isOwnUserVolume 报告 name 是否属于请求者自己的用户卷。
// 用**请求者自己的** store 查询（不做跨 owner 扫描：O(owners) 且会引入新的枚举面）。
func (s *Service) isOwnUserVolume(r *http.Request, owner, name string) bool {
	uv := s.userVols()
	if uv == nil {
		return false
	}
	v, err := uv.Get(owner, name)
	return err == nil && v != nil
}

// roleOfRequest 返回请求主体角色（空角色按 user 处理，与 requireRole 同口径）。
func roleOfRequest(r *http.Request) string {
	p := authn.PrincipalFrom(r.Context())
	if p == nil || p.Role == "" {
		return string(accesskey.RoleUser)
	}
	return p.Role
}

// auditSettings 记录设置面审计（成功与拒绝都记；Detail 只含分区/条数/摘要，**不含规则全文**）。
// 分区名并入 Object（`<卷名>/<分区>`），避免为它单开一个不存在的审计字段。
func (s *Service) auditSettings(ctx context.Context, name, section, result, detail string) {
	s.audit(ctx, name, section, result, detail)
}

// settingsSummary 生成规则载荷的**摘要**（条数 + 前 8 位 sha256），审计用。
func settingsSummary(payload []byte) string {
	if len(payload) == 0 {
		return "空载荷"
	}
	var p struct {
		Rules []json.RawMessage `json:"rules"`
	}
	if err := json.Unmarshal(payload, &p); err != nil {
		return "载荷非法"
	}
	raw := sha256.Sum256(payload)
	sum := hex.EncodeToString(raw[:])
	if len(sum) > 8 {
		sum = sum[:8]
	}
	return fmt.Sprintf("%d 条规则, 摘要 %s", len(p.Rules), sum)
}

// volumeDetailHandler 处理 GET /api/volumes/{name}/detail：基础信息 + 设置分区 + 能力列表。
func (s *Service) HandleDetail(w http.ResponseWriter, r *http.Request) {
	if s == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	name := r.PathValue("name")
	acc, status, msg := s.ResolveAccess(r, name, false)
	if status != http.StatusOK {
		httpjson.Send(w, status, map[string]any{"success": false, "message": msg})
		return
	}
	usage, _, state := s.statusMeta(acc.vol, storage.NormalizeOwner(authn.ActorFrom(r.Context())))
	s.EnsureStoreInjectedFor(storage.NormalizeOwner(authn.ActorFrom(r.Context())), name, acc.be) // 运行期新建卷的惰性补注入
	caps := []string{}
	settings, ok, serr := s.collectAll(r.Context(), name, acc.be)
	if serr != nil {
		// 读取失败与「没有可调配置」必须可区分：把服务端故障显示成「暂无可调配置」会让
		// 运维以为卷型不支持，从而彻底放弃排查。
		slog.Warn("volume settings: 读取设置分区失败", "volume", name, "error", serr)
		httpjson.Send(w, http.StatusInternalServerError,
			map[string]any{"success": false, "message": "读取卷设置失败（服务端内部错误，详见服务端日志）"})
		return
	}
	if ok {
		caps = append(caps, "settings")
	}
	httpjson.Send(w, http.StatusOK, map[string]any{
		"volume": map[string]any{
			"name": acc.vol.Name, "type": acc.vol.Type, "mode": string(acc.vol.ACL.Mode),
			"capacity": s.displayCapacity(acc.vol), "usage": usage, "state": state,
		},
		"capabilities": caps,
		"settings":     settings,
	})
}

// volumeSettingsGetHandler 处理 GET /api/volumes/{name}/settings：只返回分区列表。
func (s *Service) HandleGet(w http.ResponseWriter, r *http.Request) {
	if s == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	name := r.PathValue("name")
	acc, status, msg := s.ResolveAccess(r, name, false)
	if status != http.StatusOK {
		httpjson.Send(w, status, map[string]any{"success": false, "message": msg})
		return
	}
	s.EnsureStoreInjectedFor(storage.NormalizeOwner(authn.ActorFrom(r.Context())), name, acc.be)
	settings, _, serr := s.collectAll(r.Context(), name, acc.be)
	if serr != nil {
		slog.Warn("volume settings: 读取设置分区失败", "volume", name, "error", serr)
		httpjson.Send(w, http.StatusInternalServerError,
			map[string]any{"success": false, "message": "读取卷设置失败（服务端内部错误，详见服务端日志）"})
		return
	}
	httpjson.Send(w, http.StatusOK, map[string]any{"settings": settings})
}

// CollectBackendSections 取后端设置分区（缓存域 `CollectAllVolumeSettings` 合并用）。
//
// 三态：`ErrUnsupported`（包装器表达「inner 没这个能力」）⇒ (空列表, false, nil)；
// 其它错误 ⇒ (空列表, true, err) 让调用方回 5xx——**不能**把服务端故障伪装成「没有配置」。
func (s *Service) CollectBackendSections(ctx context.Context, be registry.ExternalBackend) ([]registry.VolumeSettings, bool, error) {
	sp, ok := be.(registry.SettingsProvider)
	if !ok {
		return []registry.VolumeSettings{}, false, nil
	}
	sections, err := sp.Settings(ctx)
	if err != nil {
		if errors.Is(err, syncpkg.ErrUnsupported) {
			return []registry.VolumeSettings{}, false, nil
		}
		return []registry.VolumeSettings{}, true, err
	}
	if sections == nil {
		sections = []registry.VolumeSettings{}
	}
	return sections, true, nil
}

// volumeSettingsPutHandler 处理 PUT /api/volumes/{name}/settings/{section}。
func (s *Service) HandlePut(w http.ResponseWriter, r *http.Request) {
	if s == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	name, section := r.PathValue("name"), r.PathValue("section")
	acc, status, msg := s.ResolveAccess(r, name, true)
	if status != http.StatusOK {
		s.auditSettings(r.Context(), name, section, "denied", msg)
		httpjson.Send(w, status, map[string]any{"success": false, "message": msg})
		return
	}
	s.EnsureStoreInjectedFor(storage.NormalizeOwner(authn.ActorFrom(r.Context())), name, acc.be) // 运行期新建卷：首次保存前补注入
	if section == volumecache.CacheSettingsSection {
		// 缓存开关是**装配层**分区（策略/池/装饰器都在缓存装配里），不分派给后端。
		// nil 守卫（判据 16）：缓存未装配时 `cacheWiring` 可能为 nil 接口 ⇒ 直接调用会 panic；
		// 语义与 `volumecache.Service` 的 nil 接收者分支一致（405 + 同一条文案）。
		if s.cacheWiring == nil {
			s.auditSettings(r.Context(), name, section, auditResultDenied, "该卷不支持缓存设置（缓存未装配）")
			httpjson.Send(w, http.StatusMethodNotAllowed,
				map[string]any{"success": false, "message": "该卷不支持缓存设置（缓存未装配）"})
			return
		}
		s.cacheWiring.HandleCacheSettingsPut(w, r, name, section)
		return
	}
	sw, ok := acc.be.(registry.SettingsWriter)
	if !ok {
		s.auditSettings(r.Context(), name, section, auditResultDenied, "卷不支持设置写入")
		httpjson.Send(w, http.StatusMethodNotAllowed,
			map[string]any{"success": false, "message": "该卷不支持设置写入"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, volumeSettingsMaxBody)
	payload, rerr := io.ReadAll(r.Body)
	if rerr != nil {
		// 超限（MaxBytesReader）也走 400：属于客户端输入问题，且不回内部细节。
		s.auditSettings(r.Context(), name, section, auditResultError, "请求体读取失败")
		httpjson.Send(w, http.StatusBadRequest, map[string]any{"success": false, "message": "请求体读取失败（超限或非法）"})
		return
	}
	if uerr := sw.UpdateSettings(r.Context(), section, payload); uerr != nil {
		code := settingsErrorStatus(uerr)
		s.auditSettings(r.Context(), name, section, auditResultError, safeSettingsError(uerr))
		// 客户端错误回原文（含规则下标，便于精确定位）；服务端内部错误只回通用文案
		// （CLAUDE.md：不把原始 error 抛给客户端，可能含路径/驱动细节）。
		msg := uerr.Error()
		if code >= http.StatusInternalServerError {
			msg = "保存失败（服务端内部错误，详见服务端日志）"
			slog.Warn("volume settings: 写入失败", "volume", name, "section", section, "error", uerr)
		}
		httpjson.Send(w, code, map[string]any{"success": false, "message": msg})
		return
	}
	s.auditSettings(r.Context(), name, section, auditResultSuccess, settingsSummary(payload))
	// 回显新版本（从后端重新读，保证与持久化一致）。
	sections, _, _ := s.collectAll(r.Context(), name, acc.be)
	version := int64(0)
	for _, s := range sections {
		if s.Key != section {
			continue
		}
		var v struct {
			Version int64 `json:"version"`
		}
		if err := json.Unmarshal(s.Value, &v); err == nil {
			version = v.Version
		}
	}
	httpjson.Send(w, http.StatusOK, map[string]any{"success": true, "version": version})
}

// settingsErrorStatus 把后端错误映射为 HTTP 状态码。
//
// 400 的判据：策略校验类错误（policy 包的错误都以 "policy:" 开头），它们是**用户输入问题**；
// 其余未知错误按 500（不把内部故障说成用户的错）。
func settingsErrorStatus(err error) int {
	// 唯一实现在 pkg/server/volumecache（与旧副本逐字等价，2026-12-05 收敛）。
	return volumecache.SettingsErrorStatus(err)
}

// safeSettingsError 生成**可入审计**的错误摘要：客户端输入类错误保留原因（便于追责），
// 服务端内部错误只留类别。
//
// 为什么不能直接落 err.Error()：正则编译错误的文本**内嵌原始表达式**（Go 的 regexp.Error
// 含 Expr）⇒ 会把用户配置的路径模式写进审计，违背「审计不含规则全文」的约束。
func safeSettingsError(err error) string {
	switch settingsErrorStatus(err) {
	case http.StatusBadRequest, http.StatusConflict, http.StatusMethodNotAllowed:
		return textx.TruncateRunes(err.Error(), 200, "")
	default:
		return "内部错误"
	}
}

// volumeSettingsStateDir 返回卷设置本地兜底存储目录（`<存储根>/state/volume-settings`）。
// 与 StateStore 的 `<存储根>/state` 同根不同子目录：即便将来启用 StateStore 也不会互相干扰。
func (s *Service) StateDir() string {
	if s == nil {
		return ""
	}
	root := ""
	if s.cfg != nil {
		if cfg := s.cfg(); cfg != nil {
			root = cfg.StorageRoot
		}
	}
	if root == "" {
		root = "."
	}
	return filepath.Join(root, "state", "volume-settings")
}

// InjectState 是注入结果的三态（值类型见下方常量）。
//
// 为什么要三态：「后端未实现该可选能力」与「注入真失败」必须区别对待——
//   - 未实现（`sync.ErrUnsupported`）：**能力缺口不是故障**，记一次后不再重试、不再 WARN
//     （真机每天 10 条 `注入持久化后端失败 volume=mykeys` 就是这类噪声）；
//   - 真失败：不缓存结果，下次刷新继续重试并保留 WARN（可观测故障）。
type InjectState int

const (
	// InjectApplied 表示持久化后端已成功注入。
	InjectApplied InjectState = iota + 1
	// InjectUnsupported 表示后端明确未实现该可选能力（只读是设计内行为）。
	InjectUnsupported
)

// StoreInjected 记录「已注入过持久化后端的后端」及其结果状态。
//
// 键 = `<卷名> + 后端实例指针`：只按卷名会让「卷被删除后重建」（新后端实例）复用旧的
// 「已注入」标记而**跳过注入**（该卷设置永久只读）。包级 map 在测试间也会串味。
var StoreInjected sync.Map

// forgetVolumeSettings 在**卷被删除**时清掉它的持久化设置与注入缓存。
//
// 为什么必须清（安全审查）：设置键只按卷名（`volume_policy/<卷名>`），若删除后残留，**同名
// 重建**的卷会静默继承旧规则——规则含路径语义，属跨身份残留状态（旧卷主可能仍能用规则影响
// 新卷主的文件布局）。与「容量计数文件保留」不同：本功能是**配置**而非占用事实，重建应从
// 默认/基线开始。
func (s *Service) Forget(ctx context.Context, name string) {
	s.ForgetFor(ctx, "", name)
}

// ForgetFor 删除指定 owner 的卷设置（用户维度命名空间：用 owner-scoped store 只删本人键；
// 注入缓存按 owner|name 前缀清理；owner=="" 与旧行为一致）。
func (s *Service) ForgetFor(ctx context.Context, owner, name string) {
	if s == nil {
		return
	}
	if store := registry.NewStateSettingsStore(s.storeOrLocal()); store != nil {
		volStore := store
		if owner != "" {
			volStore = ownerScopedSettingsStore{inner: store, scope: owner}
		}
		if err := volStore.Delete(ctx, name); err != nil {
			slog.Warn("volume settings: 删除卷设置失败（同名重建可能继承旧规则）", "volume", name, "error", err)
		}
		s.clearCacheSettingsKey(ctx, store, owner, name)
	}
	s.clearInjectedVolumeKeys(owner, name)
}

// clearCacheSettingsKey 清掉卷的缓存开关持久化键（owner-scoped；兼容旧裸名键）。
func (s *Service) clearCacheSettingsKey(ctx context.Context, store registry.SettingsStore, owner, name string) {
	cacheKey := name
	if owner != "" {
		cacheKey = volume.VolumeInstanceKey(owner, name)
	}
	if err := store.Delete(ctx, volumecache.SettingsStoreKey(cacheKey)); err != nil {
		slog.Warn("volume settings: 删除缓存开关失败（同名重建可能继承旧开关）", "volume", name, "error", err)
	}
	if cacheKey == name {
		return
	}
	if err := store.Delete(ctx, volumecache.SettingsStoreKey(name)); err != nil {
		slog.Warn("volume settings: 删除旧缓存开关键失败", "volume", name, "error", err)
	}
}

func (s *Service) clearInjectedVolumeKeys(owner, name string) {
	prefix := name + "|"
	if owner != "" {
		prefix = owner + "|" + name + "|"
	}
	StoreInjected.Range(func(k, _ any) bool {
		if key, ok := k.(string); ok && strings.HasPrefix(key, prefix) {
			StoreInjected.Delete(key)
		}
		return true
	})
}

// ReloadOutcome 是「重载卷设置」的**三态结论**（安全审查 2026-11-27）。
//
// 为什么必须三态：包装器（capacity.Backend）**恒实现** SettingsReloader（inner 未实现时返回
// 专用哨兵）⇒ 「接口断言」不能代表「真的支持重载」。文案与审计必须基于**结果**。
type ReloadOutcome int

const (
	// Reloaded 表示确实从持久化后端重新载入并生效。
	Reloaded ReloadOutcome = iota
	// ReloadNotSupported 表示该后端没有严格重载语义（只有装配式注入）。
	ReloadNotSupported
	// ReloadFailed 表示重载真的失败（错误必须可见，不得当作成功）。
	ReloadFailed
)

// String 供日志/审计使用（低基数、无内部细节）。
func (o ReloadOutcome) String() string {
	switch o {
	case Reloaded:
		return "reloaded"
	case ReloadNotSupported:
		return "not_supported"
	default:
		return "failed"
	}
}

// volumeSettingsRefreshOutcome 让支持持久化注入的后端**重新载入**卷设置，返回三态结论。
//
// 为什么挂在 refresh 上（审查 P1-2）：多实例共享 StateStore 时，A 保存规则后 B 仍用旧规则写
// ⇒ 同卷不同实例产出不同块布局。`POST /api/volumes/refresh` 是全仓既有的运维收敛通道。
//
// 错误分类（安全审查）：只有**专用哨兵** ErrSettingsReloadNotImplemented 才判「不支持」；
// 其余任何错误（包括 inner 意外 wrap 了通用 ErrUnsupported）都判 failed —— 绝不让真实失败
// 落回「吞错」的装配式注入而变成成功回执。
func (s *Service) RefreshOutcome(ctx context.Context, name string, be registry.ExternalBackend) (ReloadOutcome, error) {
	if s == nil {
		return ReloadNotSupported, nil
	}
	if be == nil {
		return ReloadNotSupported, nil
	}
	if rl, ok := be.(registry.SettingsReloader); ok {
		err := rl.ReloadSettings(ctx)
		switch {
		case err == nil:
			slog.Info("volume settings: refresh 触发规则重载", "volume", name)
			return Reloaded, nil
		case errors.Is(err, registry.ErrSettingsReloadNotImplemented):
			return ReloadNotSupported, nil
		default:
			slog.Warn("volume settings: 重载失败", "volume", name, "error", err)
			return ReloadFailed, err
		}
	}
	// 完全没实现 Reloader 的旧后端：走装配式注入（保持既有行为），但结论是「不支持严格重载」，
	// 不能对外宣称「已重载」。
	if setter, ok := be.(registry.SettingsStoreSetter); ok {
		if err := setter.SetSettingsStore(registry.NewStateSettingsStore(s.storeOrLocal())); err != nil {
			slog.Warn("volume settings: 装配式注入失败", "volume", name, "error", err)
			return ReloadFailed, err
		}
	}
	return ReloadNotSupported, nil
}

// volumeSettingsRefresh 是 outcome 版本的便捷包装（只需要「是否成功」的调用方用）。
func (s *Service) Refresh(ctx context.Context, name string) error {
	if s == nil {
		return nil
	}
	owner := storage.NormalizeOwner(authn.ActorFrom(ctx))
	be := s.set().ExternalFor(owner, name)
	outcome, err := s.RefreshOutcome(ctx, name, be)
	if outcome == ReloadFailed {
		return fmt.Errorf("重载卷设置失败: %w", err)
	}
	return nil
}

// settingsStateStore 返回卷设置用的持久化后端：优先装配好的 StateStore，其次本地兜底。
//
// **必须显式判 nil 再赋值**（不能 `st := s.stateStore; if st == nil { st = s.localStore }`）：
// 把 nil 的 `*state.LocalStateStore` 赋给 `state.StateStore` 接口会得到**非 nil 接口**
// （typed-nil），`NewStateSettingsStore` 的 `st == nil` 判空失效 ⇒ 包出一个调用即 panic 的实现。
func (s *Service) storeOrLocal() state.StateStore {
	if s == nil {
		return nil
	}
	if st := s.StateStoreFn(); st != nil {
		return st
	}
	if s.localStore != nil {
		return s.localStore
	}
	return nil
}

// InjectKey 生成注入缓存的键（卷名 + 后端实例地址）。
func InjectKey(name string, be registry.ExternalBackend) string {
	return fmt.Sprintf("%s|%p", name, be)
}

// InjectKeyFor 生成含 owner 的注入缓存键（用户维度命名空间：不同 owner 同名卷互不覆盖）。
func InjectKeyFor(owner, name string, be registry.ExternalBackend) string {
	if owner == "" {
		return InjectKey(name, be)
	}
	return fmt.Sprintf("%s|%s|%p", owner, name, be)
}

// ownerScopedSettingsStore 为**用户卷**设置持久化键加 owner 前缀（不同用户同名卷各自独立，
// 不共享 block_policy 等配置）；Load 在 scoped 无记录时回落旧按名键（升级兼容，version 返回 0
// 使下次保存写入 scoped 键）。
type ownerScopedSettingsStore struct {
	inner registry.SettingsStore
	scope string
}

func (s ownerScopedSettingsStore) scoped(key string) string { return s.scope + "/" + key }

func (s ownerScopedSettingsStore) Load(ctx context.Context, key string) (json.RawMessage, int64, error) {
	raw, ver, err := s.inner.Load(ctx, s.scoped(key))
	if err != nil || raw != nil {
		return raw, ver, err
	}
	legacy, _, lerr := s.inner.Load(ctx, key)
	if lerr == nil && legacy != nil {
		return legacy, 0, nil
	}
	return nil, 0, nil
}

func (s ownerScopedSettingsStore) Save(ctx context.Context, key string, payload json.RawMessage, expectedVersion int64) (int64, error) {
	return s.inner.Save(ctx, s.scoped(key), payload, expectedVersion)
}

func (s ownerScopedSettingsStore) Delete(ctx context.Context, key string) error {
	if err := s.inner.Delete(ctx, s.scoped(key)); err != nil {
		return err
	}
	return s.inner.Delete(ctx, key)
}

// ensureSettingsStoreInjected 幂等地给支持注入的后端装上持久化后端。
//
// 为什么需要惰性路径：`AttachVolumeSettingsStores` 在启动时跑一次，而运行期经
// `POST /api/volumes/user` 新建的卷在那之后才存在 ⇒ 若不补注入，用户新建卷打开详情
// 永远是只读，直到重启进程。
func (s *Service) EnsureStoreInjected(name string, be registry.ExternalBackend) {
	s.EnsureStoreInjectedFor("", name, be)
}

// EnsureStoreInjectedFor 按 (owner, name) 注入设置后端：用户卷使用 owner 前缀的 scoped
// 存储键（同名用户卷配置互不串扰）；owner=="" 与历史行为一致。
func (s *Service) EnsureStoreInjectedFor(owner, name string, be registry.ExternalBackend) {
	if s == nil {
		return
	}
	if be == nil {
		return
	}
	setter, ok := be.(registry.SettingsStoreSetter)
	if !ok {
		return
	}
	key := InjectKeyFor(owner, name, be)
	if v, done := StoreInjected.Load(key); done {
		// 已注入 / 已知不支持 ⇒ 都是终态（不重试）。真失败不落缓存 ⇒ 下次仍会重试。
		_ = v
		return
	}
	store := registry.NewStateSettingsStore(s.storeOrLocal())
	if owner != "" {
		store = ownerScopedSettingsStore{inner: store, scope: owner}
	}
	if err := setter.SetSettingsStore(store); err != nil {
		if errors.Is(err, syncpkg.ErrUnsupported) {
			// 能力缺口（如 mykeys 后端没有设置存储）：只读是设计内行为，记一次即止。
			StoreInjected.Store(key, InjectUnsupported)
			slog.Debug("volume settings: 该卷后端不支持持久化设置（分区只读）", "volume", name)
			return
		}
		slog.Warn("volume settings: 注入持久化后端失败（该卷设置将只读）", "volume", name, "error", err)
		return
	}
	StoreInjected.Store(key, InjectApplied)
}

// collectAllVolumeSettings 合并后端分区与缓存分区（缓存分区由缓存服务持有）。
func (s *Service) collectAll(ctx context.Context, name string, be registry.ExternalBackend) ([]registry.VolumeSettings, bool, error) {
	sections, ok, err := s.CollectBackendSections(ctx, be)
	if err != nil {
		return nil, ok, err
	}
	if s.cacheWiring != nil {
		sec, has, cerr := s.cacheWiring.CacheVolumeSettingsSection(ctx, name)
		if cerr != nil {
			return nil, true, cerr
		}
		if has {
			sections = append(sections, sec)
			ok = true
		}
	}
	return sections, ok, nil
}

// displayCapacity 返回卷的展示容量（卷池上限优先，回落卷声明容量）。
func (s *Service) displayCapacity(v volume.Volume) int64 {
	vs := s.set()
	if vs == nil {
		return v.Capacity
	}
	if p := vs.PoolFor(v.Owner, v.Name); p != nil {
		if mb := p.MaxBytes(); mb > 0 {
			return mb
		}
	}
	return v.Capacity
}
