// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// volume_cache_settings.go 把**卷级缓存开关**接入既有通用「卷设置分区」
// （`GET /api/volumes/{name}/settings`、`PUT /api/volumes/{name}/settings/cache`，
// 不新增专用路由）。
//
// 配置模型（对齐 secretdata block_policy 先例，设计 §5.2）：
//   - **声明式基线**：卷 `extra.cache`（enabled/pool/persist_private/purge_on_disable）；
//   - **运行期覆盖**：设置 store 里的 `enabled`（持久化、跨重启生效）；
//   - **`effective_source` 回显**：runtime / baseline —— 让运维能区分「没配」与
//     「配了但运行期被覆盖」。
//
// 为什么运行期只开放 `enabled`：`pool`/`persist_private` 决定**装配期**的策略实例
// （池引用与私密放行在 NewCachedFS 时固化），运行期改它们需要重建装饰链；而开关按
// 设计只需「停止命中/回填/写穿」——装饰器恒存在，改一个原子开关即可。

package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"

	"github.com/cocomhub/sproxy/internal/httpjson"
	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/state"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// cacheSettingsStorePrefix 是缓存开关在设置 store 中的**独立命名空间**。
//
// 为什么不与 `volume_policy/<卷名>` 共用键：卷设置 store 的值是「分区载荷」——secretdata
// 存规则集、缓存存开关，形状不同；同一键会被后写者覆盖（读方还会把对方的载荷当成自己的）。
// `cache/<卷名>` 经 StateStore 后落 `volume_policy/cache/<卷名>.json`，与规则键互不干扰。
const cacheSettingsStorePrefix = "cache/"

// cacheSettingsStoreKey 返回缓存开关的持久化键。
func cacheSettingsStoreKey(volume string) string { return cacheSettingsStorePrefix + volume }

// cacheRuntimeOverride 是运行期覆盖的持久化载荷（只含可安全热更新的字段）。
type cacheRuntimeOverride struct {
	Enabled *bool `json:"enabled,omitempty"`
}

// cacheSettingsBaseline 是 `extra.cache` 声明式基线的回显形状。
type cacheSettingsBaseline struct {
	Enabled        bool   `json:"enabled"`
	Pool           string `json:"pool"`
	PersistPrivate bool   `json:"persist_private"`
	PurgeOnDisable bool   `json:"purge_on_disable"`
}

// cacheSettingsView 是 `cache` 分区的回显形状。
type cacheSettingsView struct {
	// Enabled 是**实际生效**的开关（运行期覆盖优先）。
	Enabled bool   `json:"enabled"`
	Pool    string `json:"pool"`
	// EffectiveSource ∈ {runtime, baseline}：当前生效值的来源。
	EffectiveSource string                `json:"effective_source"`
	Baseline        cacheSettingsBaseline `json:"baseline"`
	Version         int64                 `json:"version"`
}

// cacheBaseline 返回某卷的声明式缓存基线（未声明/不可装饰/未引用**可用池** ⇒ false）。
//
// 判据与装饰决策同源（`decorateRemote`/`buildCachedFS`）：只有「确实会被缓存装饰」的
// 远程卷才暴露 `cache` 分区——否则分区可写却无对象可控制（包装卷、池未声明/被禁用等），
// 会让运维以为开关生效。
//
// **私密卷必须同样返回 true**（Important-2）：装饰链对私密卷恒存在（策略默认 nocache，
// 密文前缀在请求期实时判定），若这里因「未 persist_private / 暂无密文前缀」返回 false，
// 就会出现 GET 不列出分区而 PUT 405、与「装饰器实际存在」自相矛盾的情形。
//
// 用户卷专用池（declared==0）没有静态声明可证明「本卷会被装饰」，因此追加
// `cachedFS != nil`：只有**确实已装配装饰器**的卷才暴露分区。否则守卫跳过的卷会
// 「GET 列出可写分区、PUT 却 405」——违反 GET 列出 ⇔ 装饰器存在的不变式。
func (w *cacheWiring) cacheBaseline(name string) (config.VolumeCacheExtra, bool) {
	ex, ok := w.cacheBaselineShape(name)
	if !ok {
		return config.VolumeCacheExtra{}, false
	}
	if declared, _ := w.poolVolumeSet(ex.Pool); len(declared) == 0 {
		if w.cachedFS(name) == nil {
			return config.VolumeCacheExtra{}, false
		}
	}
	return ex, true
}

// cacheBaselineShape 是 cacheBaseline 的「不含多卷守卫」部分（声明式基线的形状判定）。
//
// 供 `decoratedVolumesForPool` 等内部枚举使用：守卫本身依赖该枚举，这里若再查守卫会
// 相互递归（declared==0 的池上无限下探）。
func (w *cacheWiring) cacheBaselineShape(name string) (config.VolumeCacheExtra, bool) {
	if w == nil {
		return config.VolumeCacheExtra{}, false
	}
	info, ok := w.volumeInfo(name)
	if !ok || info.typ == "" || info.typ == volume.TypeLocal {
		return config.VolumeCacheExtra{}, false
	}
	if info.enclosure || isCacheWrapperType(info.typ) {
		return config.VolumeCacheExtra{}, false
	}
	ex, configured, err := volumeCacheExtra(name, info.extra)
	if err != nil || !configured || ex.Pool == "" {
		return config.VolumeCacheExtra{}, false
	}
	// 池必须**已打开且未关闭**（重建失败/被其它进程占用而禁用的池：开关没有对象可控制）。
	if w.pool(ex.Pool) == nil {
		return config.VolumeCacheExtra{}, false
	}
	declared, ok := w.poolVolumeSet(ex.Pool)
	if !ok {
		return config.VolumeCacheExtra{}, false
	}
	if len(declared) > 0 {
		if _, in := declared[name]; !in {
			return config.VolumeCacheExtra{}, false
		}
	}
	return ex, true
}

// baselineEnabled 返回声明式基线的初始开关（`enabled` 缺省 = 开启）。
func baselineEnabled(ex config.VolumeCacheExtra) bool {
	return !ex.EnabledSet || ex.Enabled
}

// settingsStore 返回已绑定的设置持久化后端（未绑定 ⇒ nil）。
func (w *cacheWiring) settingsStore() registry.SettingsStore {
	if w == nil {
		return nil
	}
	if p := w.settings.Load(); p != nil && *p != nil {
		return *p
	}
	return nil
}

// bindSettingsStore 绑定设置持久化后端并把已持久化的运行期开关应用到**全部**已装配
// 装饰器（启动收敛；运行期新建卷由 buildCachedFS 自行应用）。
//
// store 为 nil 表示「无持久化」：分区保持只读（明确拒绝写入，不静默只改内存）。
func (w *cacheWiring) bindSettingsStore(store registry.SettingsStore) {
	if w == nil {
		return
	}
	w.settings.Store(&store)
	w.applyRuntimeSettings()
}

// loadCacheOverride 读取某卷的运行期覆盖（无记录 ⇒ 零值 + 当前版本 0）。
func (w *cacheWiring) loadCacheOverride(ctx context.Context, name string) (cacheRuntimeOverride, int64, error) {
	store := w.settingsStore()
	if store == nil {
		return cacheRuntimeOverride{}, 0, nil
	}
	raw, version, err := store.Load(ctx, cacheSettingsStoreKey(name))
	if err != nil {
		return cacheRuntimeOverride{}, 0, err
	}
	if raw == nil {
		return cacheRuntimeOverride{}, version, nil
	}
	var o cacheRuntimeOverride
	if uerr := json.Unmarshal(raw, &o); uerr != nil {
		return cacheRuntimeOverride{}, version, fmt.Errorf("缓存运行期开关载荷损坏: %w", uerr)
	}
	return o, version, nil
}

// cacheSettingsView 计算某卷 `cache` 分区的回显值。
func (w *cacheWiring) cacheSettingsView(ctx context.Context, name string) (cacheSettingsView, error) {
	ex, ok := w.cacheBaseline(name)
	if !ok {
		return cacheSettingsView{}, fmt.Errorf("%w: %q", registry.ErrSettingsSectionUnsupported, cacheSettingsSection)
	}
	o, version, err := w.loadCacheOverride(ctx, name)
	if err != nil {
		return cacheSettingsView{}, err
	}
	enabled, source := baselineEnabled(ex), "baseline"
	if o.Enabled != nil {
		enabled, source = *o.Enabled, "runtime"
	}
	return cacheSettingsView{
		Enabled:         enabled,
		Pool:            ex.Pool,
		EffectiveSource: source,
		Baseline: cacheSettingsBaseline{
			Enabled:        baselineEnabled(ex),
			Pool:           ex.Pool,
			PersistPrivate: ex.PersistPrivate,
			PurgeOnDisable: ex.PurgeOnDisable,
		},
		Version: version,
	}, nil
}

// applyRuntimeFor 把某卷的运行期开关应用到其装饰器（无覆盖 ⇒ 声明式基线）。
//
// 读 store 失败只告警并回落到基线（缓存是加速层；配置不可读不应阻断装配/请求）。
func (w *cacheWiring) applyRuntimeFor(name string, cfs *cache.CachedFS) {
	if cfs == nil {
		return
	}
	ex, ok := w.cacheBaseline(name)
	if !ok {
		return
	}
	enabled := baselineEnabled(ex)
	o, _, err := w.loadCacheOverride(context.Background(), name)
	if err != nil {
		w.log.Warn("读取缓存运行期开关失败（回落到声明式基线）", "volume", name, "error", err)
	} else if o.Enabled != nil {
		enabled = *o.Enabled
	}
	cfs.SetEnabled(enabled)
}

// applyRuntimeSettings 把持久化开关应用到全部已装配装饰器（绑定 store 时一次）。
func (w *cacheWiring) applyRuntimeSettings() {
	w.mu.Lock()
	cfs := make(map[string]*cache.CachedFS, len(w.liveCFS))
	maps.Copy(cfs, w.liveCFS)
	w.mu.Unlock()
	for name, c := range cfs {
		w.applyRuntimeFor(name, c)
	}
}

// setCacheEnabled 热更新某卷开关并**尽力**作用到已装配装饰器（返回是否命中装饰器）。
func (w *cacheWiring) setCacheEnabled(name string, enabled bool) bool {
	cfs := w.cachedFS(name)
	if cfs == nil {
		return false
	}
	cfs.SetEnabled(enabled)
	return true
}

// updateCacheSettings 持久化运行期开关（CAS）并热生效，返回新版本与清除摘要。
//
// 顺序与 secretdata 一致：**先落盘后生效**（返回成功即已持久化；反过来会「内存生效但
// 重启丢失」）。分区/载荷非法返回 registry 哨兵（装配层映射 405/400）。
//
// `purge` 是「关闭后的 clean/unverified 清理」审计摘要片段（`clean:<n>` / `error:<类别>`；
// 未配置 `purge_on_disable` 或本次为开启 ⇒ 空串）。清理失败**不影响**本次写入结果——设置
// 已经生效，条目残留只是缓存卫生问题（下一次重建/核对兜底）。
func (w *cacheWiring) updateCacheSettings(ctx context.Context, name string, payload []byte) (int64, string, error) {
	ex, ok := w.cacheBaseline(name)
	if !ok {
		return 0, "", w.cacheSectionUnsupportedErr(name)
	}
	store := w.settingsStore()
	if store == nil {
		return 0, "", fmt.Errorf("%w: 本卷未装配设置持久化后端（需要 state_store）", registry.ErrSettingsPayloadInvalid)
	}
	// 没有装饰器就写开关会「保存成功但永不生效」⇒ 先按「该分区不适用」拒绝（405）。
	if w.cachedFS(name) == nil {
		return 0, "", fmt.Errorf("%w: %q（本卷当前未装配缓存装饰器：池被禁用或装配失败）",
			registry.ErrSettingsSectionUnsupported, cacheSettingsSection)
	}
	o, err := decodeCacheRuntimeOverride(payload)
	if err != nil {
		return 0, "", err
	}
	// 开启路径的**同池互斥**（P1）：关闭态卷仍占名额（见 poolOccupiedByOtherVolume），
	// 因此正常流程下占用卷重开启不会触发这里；但「关闭态卷关闭期间另一卷已进入（历史状态/
	// 手工置灰）」必须 fail-closed，否则会无窗口地造出两卷启用态（串卷读到错误数据）。
	// 在**落盘前**拒绝：不留下「已持久化但未生效」的开关。
	if *o.Enabled {
		if other, busy := w.poolOccupiedByOtherVolume(ex.Pool, name); busy {
			return 0, "", fmt.Errorf("%w: 池 %q 已被卷 %q 使用（一池一卷），本卷无法开启缓存",
				errCachePoolOccupied, ex.Pool, other)
		}
	}
	_, curVer, lerr := store.Load(ctx, cacheSettingsStoreKey(name))
	if lerr != nil {
		return 0, "", fmt.Errorf("读取当前缓存开关版本: %w", lerr)
	}
	newVer, serr := store.Save(ctx, cacheSettingsStoreKey(name), payload, curVer)
	if serr != nil {
		return 0, "", serr // ErrSettingsVersionConflict 由装配层映射 409
	}
	w.setCacheEnabled(name, *o.Enabled)
	// 只在**本次 PUT 显式关闭**时清理：`applyRuntimeFor`/启动绑定走 `setCacheEnabled`
	// 的等价路径，绝不调用这里（否则每次重启都会清掉已落盘条目）。
	if !*o.Enabled {
		return newVer, w.purgeOnDisableIfConfigured(ctx, name, ex), nil
	}
	return newVer, "", nil
}

// cacheSectionUnsupportedErr 生成「本卷无 cache 分区」的 405 错误，并在**被多卷守卫
// 跳过**时点名占用卷（避免运维误以为是「没配缓存」而反复重试）。
func (w *cacheWiring) cacheSectionUnsupportedErr(name string) error {
	if shape, ok := w.cacheBaselineShape(name); ok && w.cachedFS(name) == nil {
		if declared, _ := w.poolVolumeSet(shape.Pool); len(declared) == 0 {
			if other, busy := w.poolOccupiedByOtherVolume(shape.Pool, name); busy {
				return fmt.Errorf("%w: %q（缓存池 %q 已被卷 %q 使用，一池一卷；本卷未被装饰）",
					registry.ErrSettingsSectionUnsupported, cacheSettingsSection, shape.Pool, other)
			}
		}
	}
	return fmt.Errorf("%w: %q（本卷未声明缓存池）", registry.ErrSettingsSectionUnsupported, cacheSettingsSection)
}

// decodeCacheRuntimeOverride 严格解码缓存开关载荷（拒绝未知字段与尾部多余内容）。
func decodeCacheRuntimeOverride(payload []byte) (cacheRuntimeOverride, error) {
	var o cacheRuntimeOverride
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&o); err != nil {
		return o, fmt.Errorf("%w: 缓存开关载荷非法: %w", registry.ErrSettingsPayloadInvalid, err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return o, fmt.Errorf("%w: 缓存开关载荷含多余内容", registry.ErrSettingsPayloadInvalid)
	}
	if o.Enabled == nil {
		return o, fmt.Errorf("%w: 必须提供 enabled（布尔）", registry.ErrSettingsPayloadInvalid)
	}
	return o, nil
}

// purgeOnDisableIfConfigured 按声明式基线清理该卷 `clean`/`unverified` 条目，**保留
// `local_only`**（唯一本地副本，只能补传或显式 force purge 处置）。
//
// 返回审计摘要片段：未配置 ⇒ 空串；成功 ⇒ `clean:<n>`；失败 ⇒ `error:<类别>`（固定类别，
// 不把原始错误写进审计）。失败只记 Warn，不向上传播——调用方已落盘并生效开关。
//
// 只允许从「PUT 显式关闭」路径调用（见 updateCacheSettings）。
func (w *cacheWiring) purgeOnDisableIfConfigured(ctx context.Context, name string, ex config.VolumeCacheExtra) string {
	if !ex.PurgeOnDisable {
		return ""
	}
	pool := w.pool(ex.Pool)
	if pool == nil {
		w.log.WarnContext(ctx, "关闭缓存时清理本地条目失败：缓存池不可用（设置已生效）",
			"volume", name, "pool", ex.Pool)
		return "error:" + cachePurgeErrorClass(cache.ErrPoolClosed)
	}
	removed, err := pool.InvalidateCleanPrefix(name, "")
	if err != nil {
		// 原始错误只进服务端日志；审计只留固定类别（错误文本可能含物理路径）。
		w.log.WarnContext(ctx, "关闭缓存时清理本地条目失败（设置已生效，条目可能残留到下次重建/核对）",
			"volume", name, "pool", ex.Pool, "error", err)
		return "error:" + cachePurgeErrorClass(err)
	}
	w.log.InfoContext(ctx, "关闭缓存时已清理本地缓存条目（保留 local_only）",
		"volume", name, "pool", ex.Pool, "removed", removed)
	return fmt.Sprintf("clean:%d", removed)
}

// cachePurgeErrorClass 把清理失败归为固定类别（审计用；不泄露原始错误/物理路径）。
func cachePurgeErrorClass(err error) string {
	switch {
	case errors.Is(err, cache.ErrRebuilding):
		return "rebuilding"
	case errors.Is(err, cache.ErrPoolClosed):
		return "closed"
	default:
		return "failed"
	}
}

// errCachePoolOccupied 是「开启缓存时同池已有其它卷」的哨兵（装配层映射 409）。
//
// 不用 ErrSettingsVersionConflict：那不是版本竞争，而是池的物理名安全约束（一池一卷）。
var errCachePoolOccupied = errors.New("缓存池已被其它卷占用（一池一卷）")

// ---- 装配层 HTTP 粘合 ----

// ensureCacheSettingsStore 惰性补绑定设置持久化后端（与后端分区同一纪律）。
//
// 启动装配（`AttachVolumeSettingsStores`）已绑定时为空操作；手构的 Handlers/旧装配路径
// 首次读写设置时补上，避免「分区恒只读」而无从下手的死路。
func (h *Handlers) ensureCacheSettingsStore() {
	if h.cacheWiring == nil || h.cacheWiring.settingsStore() != nil {
		return
	}
	if h.settingsStateStore() == nil && h.volumeSettingsLocalStore == nil {
		// 默认单机部署（无 StateStore，也未跑过 AttachVolumeSettingsStores）：与后端分区
		// 同一本地兜底目录 ⇒ 缓存开关在默认部署下同样可持久化。
		h.volumeSettingsLocalStore = state.NewLocalStateStore(h.volumeSettingsStateDir(), nil)
	}
	store := registry.NewStateSettingsStore(h.settingsStateStore())
	if store == nil {
		return
	}
	h.cacheWiring.bindSettingsStore(store)
}

// cacheVolumeSettingsSection 返回某卷的 `cache` 分区（无缓存基线 ⇒ ok=false）。
func (h *Handlers) cacheVolumeSettingsSection(ctx context.Context, name string) (registry.VolumeSettings, bool, error) {
	if h.cacheWiring == nil {
		return registry.VolumeSettings{}, false, nil
	}
	if _, ok := h.cacheWiring.cacheBaseline(name); !ok {
		return registry.VolumeSettings{}, false, nil
	}
	h.ensureCacheSettingsStore()
	view, err := h.cacheWiring.cacheSettingsView(ctx, name)
	if err != nil {
		return registry.VolumeSettings{}, true, err
	}
	raw, merr := json.Marshal(view)
	if merr != nil {
		return registry.VolumeSettings{}, true, fmt.Errorf("序列化缓存设置失败: %w", merr)
	}
	return registry.VolumeSettings{
		Key:   cacheSettingsSection,
		Label: "本地缓存",
		Description: "远程卷内容的本地缓存开关。关闭后立即停止命中与回填（读写纯透传）；" +
			"默认保留已缓存内容，重新开启即可复用（卷声明 extra.cache.purge_on_disable: true 时，" +
			"关闭会清理 clean/unverified 条目，仅保留待补传的 local_only）。" +
			"池与私密策略由卷配置 extra.cache 决定。",
		Fields:   []registry.FieldSchema{{Key: "enabled", Label: "启用本地缓存", Type: "bool"}},
		Value:    raw,
		ReadOnly: h.cacheWiring.settingsStore() == nil,
	}, true, nil
}

// collectAllVolumeSettings 合并后端分区与装配层提供的 `cache` 分区。
//
// 后端分区语义不变（见 collectVolumeSettings）；`cache` 分区由缓存装配持有（策略/池/
// 装饰器都在装配层），因此在此追加而不是要求每个后端都实现 SettingsProvider。
func (h *Handlers) collectAllVolumeSettings(ctx context.Context, name string, be registry.ExternalBackend) ([]registry.VolumeSettings, bool, error) {
	sections, ok, err := h.collectVolumeSettings(ctx, be)
	if err != nil {
		return nil, ok, err
	}
	sec, has, cerr := h.cacheVolumeSettingsSection(ctx, name)
	if cerr != nil {
		return nil, true, cerr
	}
	if has {
		sections = append(sections, sec)
		ok = true
	}
	return sections, ok, nil
}

// handleCacheSettingsPut 处理 `PUT .../settings/cache`（装配层分区，不分派给后端）。
func (h *Handlers) handleCacheSettingsPut(w http.ResponseWriter, r *http.Request, name, section string) {
	if h.cacheWiring == nil {
		h.auditSettings(r.Context(), name, section, auditResultDenied, "缓存未装配")
		httpjson.Send(w, http.StatusMethodNotAllowed,
			map[string]any{"success": false, "message": "该卷不支持缓存设置（缓存未装配）"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, volumeSettingsMaxBody)
	payload, rerr := io.ReadAll(r.Body)
	if rerr != nil {
		h.auditSettings(r.Context(), name, section, auditResultError, "请求体读取失败")
		httpjson.Send(w, http.StatusBadRequest, map[string]any{"success": false, "message": "请求体读取失败（超限或非法）"})
		return
	}
	h.ensureCacheSettingsStore()
	version, purge, uerr := h.cacheWiring.updateCacheSettings(r.Context(), name, payload)
	if uerr != nil {
		code := settingsErrorStatus(uerr)
		h.auditSettings(r.Context(), name, section, auditResultError, safeSettingsError(uerr))
		msg := uerr.Error()
		if code >= http.StatusInternalServerError {
			msg = "保存失败（服务端内部错误，详见服务端日志）"
			h.logger.Warn("volume settings: 缓存开关写入失败", "volume", name, "error", uerr)
		}
		httpjson.Send(w, code, map[string]any{"success": false, "message": msg})
		return
	}
	h.auditSettings(r.Context(), name, section, auditResultSuccess, cacheSettingsSummary(payload, purge))
	httpjson.Send(w, http.StatusOK, map[string]any{"success": true, "version": version})
}

// cacheSettingsSummary 生成缓存开关载荷的审计摘要（不含原始载荷全文）。
//
// `purge` 是关闭时的清理结果片段（空串 = 未配置/本次为开启）：附在摘要尾部，让审计能
// 回答「这次关闭有没有清条目、清了几条、是不是失败了」。
func cacheSettingsSummary(payload []byte, purge string) string {
	var o cacheRuntimeOverride
	if err := json.Unmarshal(payload, &o); err != nil || o.Enabled == nil {
		return "载荷非法"
	}
	summary := fmt.Sprintf("enabled=%t", *o.Enabled)
	if purge != "" {
		summary += " purge=" + purge
	}
	return summary
}
