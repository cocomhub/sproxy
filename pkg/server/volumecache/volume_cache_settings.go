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

package volumecache

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strings"

	"github.com/cocomhub/sproxy/internal/httpjson"
	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/state"
	"github.com/cocomhub/sproxy/pkg/storage"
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
func cacheSettingsStoreKey(key string) string {
	if owner, name, ok := volume.SplitVolumeInstanceKey(key); ok {
		return cacheSettingsStorePrefix + owner + "/" + name
	}
	return cacheSettingsStorePrefix + key
}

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

// CacheSettingsBaseline 是 cache 分区基线形状的导出别名（跨包测试/装配层引用）。
type CacheSettingsBaseline = cacheSettingsBaseline

// cacheSettingsView 是 `cache` 分区的回显形状。
type cacheSettingsView struct {
	// Enabled 是**实际生效**的开关（运行期覆盖优先）。
	Enabled bool   `json:"enabled"`
	Pool    string `json:"pool"`
	// PoolSource ∈ {runtime, baseline}：有效池的来源（运行期覆盖 > 声明式基线）。
	PoolSource string `json:"pool_source"`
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
func (s *Service) CacheBaseline(name string) (config.VolumeCacheExtra, bool) {
	ex, ok := s.CacheBaselineShape(name)
	if !ok {
		return config.VolumeCacheExtra{}, false
	}
	if declared, _ := s.poolVolumeSet(ex.Pool); len(declared) == 0 {
		if s.cachedFS(name) == nil {
			return config.VolumeCacheExtra{}, false
		}
	}
	return ex, true
}

// cacheBaselineShape 是 cacheBaseline 的「不含多卷守卫」部分（声明式基线的形状判定）。
//
// 供 `decoratedVolumesForPool` 等内部枚举使用：守卫本身依赖该枚举，这里若再查守卫会
// 相互递归（declared==0 的池上无限下探）。
func (s *Service) CacheBaselineShape(name string) (config.VolumeCacheExtra, bool) {
	if s == nil {
		return config.VolumeCacheExtra{}, false
	}
	info, ok := s.VolumeInfo(name)
	if !ok || info.typ == "" || info.typ == volume.TypeLocal {
		return config.VolumeCacheExtra{}, false
	}
	if info.enclosure || isCacheWrapperType(info.typ) {
		return config.VolumeCacheExtra{}, false
	}
	ex, configured, fromRuntime, err := s.effectiveCacheExtra(name, info)
	if err != nil || !configured || ex.Pool == "" {
		return config.VolumeCacheExtra{}, false
	}
	// 池必须**已打开且未关闭**（重建失败/被其它进程占用而禁用的池：开关没有对象可控制）。
	if s.PoolByName(ex.Pool) == nil {
		return config.VolumeCacheExtra{}, false
	}
	declared, ok := s.poolVolumeSet(ex.Pool)
	if !ok {
		return config.VolumeCacheExtra{}, false
	}
	// 运行期显式绑定覆盖不受静态声明卷集合守卫限制（与 decorateRemote 同口径）。
	if !fromRuntime && len(declared) > 0 {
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
func (s *Service) SettingsStore() registry.SettingsStore {
	if s == nil {
		return nil
	}
	if p := s.settings.Load(); p != nil && *p != nil {
		return *p
	}
	return nil
}

// bindSettingsStore 绑定设置持久化后端并把已持久化的运行期开关应用到**全部**已装配
// 装饰器（启动收敛；运行期新建卷由 buildCachedFS 自行应用）。
//
// store 为 nil 表示「无持久化」：分区保持只读（明确拒绝写入，不静默只改内存）。
func (s *Service) BindSettingsStore(store registry.SettingsStore) {
	if s == nil {
		return
	}
	s.settings.Store(&store)
	s.ApplyRuntimeSettings()
}

// loadCacheOverride 读取某卷的运行期覆盖（无记录 ⇒ 零值 + 当前版本 0）。
func (s *Service) loadCacheOverride(ctx context.Context, name string) (cacheRuntimeOverride, int64, error) {
	store := s.SettingsStore()
	if store == nil {
		return cacheRuntimeOverride{}, 0, nil
	}
	raw, version, err := store.Load(ctx, cacheSettingsStoreKey(name))
	if err != nil {
		return cacheRuntimeOverride{}, 0, err
	}
	if raw == nil {
		if _, legacyName, ok := volume.SplitVolumeInstanceKey(name); ok {
			if lraw, _, lerr := store.Load(ctx, cacheSettingsStorePrefix+legacyName); lerr == nil && lraw != nil {
				var o cacheRuntimeOverride
				if json.Unmarshal(lraw, &o) == nil {
					return o, 0, nil
				}
			}
		}
		return cacheRuntimeOverride{}, version, nil
	}
	var o cacheRuntimeOverride
	if uerr := json.Unmarshal(raw, &o); uerr != nil {
		return cacheRuntimeOverride{}, version, fmt.Errorf("缓存运行期开关载荷损坏: %w", uerr)
	}
	return o, version, nil
}

// cacheSettingsView 计算某卷 `cache` 分区的回显值。
//
// `Pool` 是**有效池**（运行期覆盖优先）；`Baseline` 始终回显声明式基线（不受运行期覆盖影响），
// 供 UI 显示「配置默认」并支持恢复。
func (s *Service) cacheSettingsView(ctx context.Context, name string) (cacheSettingsView, error) {
	ex, ok := s.CacheBaseline(name)
	if !ok {
		return cacheSettingsView{}, fmt.Errorf("%w: %q", registry.ErrSettingsSectionUnsupported, cacheSettingsSection)
	}
	o, version, err := s.loadCacheOverride(ctx, name)
	if err != nil {
		return cacheSettingsView{}, err
	}
	enabled, source := baselineEnabled(ex), "baseline"
	if o.Enabled != nil {
		enabled, source = *o.Enabled, "runtime"
	}
	base := cacheSettingsBaseline{
		Enabled:        baselineEnabled(ex),
		Pool:           ex.Pool,
		PersistPrivate: ex.PersistPrivate,
		PurgeOnDisable: ex.PurgeOnDisable,
	}
	if info, ok := s.VolumeInfo(name); ok {
		if bex, bconf, berr := volumeCacheExtra(name, info.extra); berr == nil && bconf {
			base = cacheSettingsBaseline{
				Enabled:        baselineEnabled(bex),
				Pool:           bex.Pool,
				PersistPrivate: bex.PersistPrivate,
				PurgeOnDisable: bex.PurgeOnDisable,
			}
		} else if berr == nil {
			base = cacheSettingsBaseline{Enabled: true}
		}
	}
	poolSource := "baseline"
	if s.runtimeBinding(name) != "" {
		source = "runtime"
		poolSource = "runtime"
	}
	return cacheSettingsView{
		Enabled:         enabled,
		Pool:            ex.Pool,
		PoolSource:      poolSource,
		EffectiveSource: source,
		Baseline:        base,
		Version:         version,
	}, nil
}

// applyRuntimeFor 把某卷的运行期开关应用到其装饰器（无覆盖 ⇒ 声明式基线）。
//
// 读 store 失败只告警并回落到基线（缓存是加速层；配置不可读不应阻断装配/请求）。
func (s *Service) applyRuntimeFor(name string, cfs *cache.CachedFS) {
	if cfs == nil {
		return
	}
	ex, ok := s.CacheBaseline(name)
	if !ok {
		return
	}
	enabled := baselineEnabled(ex)
	o, _, err := s.loadCacheOverride(context.Background(), name)
	if err != nil {
		s.log.Warn("读取缓存运行期开关失败（回落到声明式基线）", "volume", name, "error", err)
	} else if o.Enabled != nil {
		enabled = *o.Enabled
	}
	cfs.SetEnabled(enabled)
}

// applyRuntimeSettings 把持久化开关应用到全部已装配装饰器（绑定 store 时一次）。
func (s *Service) ApplyRuntimeSettings() {
	s.mu.Lock()
	cfs := make(map[string]*cache.CachedFS, len(s.liveCFS))
	maps.Copy(cfs, s.liveCFS)
	s.mu.Unlock()
	for name, c := range cfs {
		s.applyRuntimeFor(name, c)
	}
}

// setCacheEnabled 热更新某卷开关并**尽力**作用到已装配装饰器（返回是否命中装饰器）。
func (s *Service) SetCacheEnabled(name string, enabled bool) bool {
	cfs := s.cachedFS(name)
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
// cacheUpdatePlan 是 PUT settings/cache 的预校验结果（写盘前完成全部校验）。
type cacheUpdatePlan struct {
	storePayload  []byte
	curVer        int64
	enabledVal    bool
	effEx         config.VolumeCacheExtra
	pool          *cache.Pool
	policy        *cache.Policy
	targetBinding string
	poolChanged   bool
	enabledGiven  bool
}

func (s *Service) updateCacheSettings(ctx context.Context, name string, payload []byte) (int64, string, error) {
	ex, ok := s.CacheBaseline(name)
	if !ok {
		return 0, "", s.cacheSectionUnsupportedErr(name)
	}
	store := s.SettingsStore()
	if store == nil {
		return 0, "", fmt.Errorf("%w: 本卷未装配设置持久化后端（需要 state_store）", registry.ErrSettingsPayloadInvalid)
	}
	cfs := s.cachedFS(name)
	// 没有装饰器就写开关/绑定会「保存成功但永不生效」⇒ 按「该分区不适用」拒绝（405）。
	if cfs == nil {
		return 0, "", fmt.Errorf("%w: %q（本卷当前未装配缓存装饰器：池被禁用或装配失败）",
			registry.ErrSettingsSectionUnsupported, cacheSettingsSection)
	}
	plan, perr := s.planCacheUpdate(ctx, name, ex, store, payload)
	if perr != nil {
		return 0, "", perr
	}
	newVer, serr := s.persistCacheUpdate(ctx, name, store, plan)
	if serr != nil {
		return 0, "", serr
	}
	// 应用绑定与开关（失败只可能来自并发关闭；此时设置已落盘，重启后一致生效）。
	s.applyEffectiveCache(name, cfs, plan.effEx, plan.pool, plan.policy, plan.enabledVal)
	purge := ""
	if plan.enabledGiven && !plan.enabledVal {
		purge = s.purgeOnDisableIfConfigured(ctx, name, plan.effEx)
	}
	return newVer, purge, nil
}

// planCacheUpdate 校验请求体/目标池/策略并计算归一化 store 载荷（不落盘）。
func (s *Service) planCacheUpdate(ctx context.Context, name string, ex config.VolumeCacheExtra,
	store registry.SettingsStore, payload []byte) (*cacheUpdatePlan, error) {
	p, derr := decodeCacheSettingsPayload(payload)
	if derr != nil {
		return nil, derr
	}
	curRaw, curVer, lerr := store.Load(ctx, cacheSettingsStoreKey(name))
	if lerr != nil {
		return nil, fmt.Errorf("读取当前缓存开关版本: %w", lerr)
	}
	var cur cacheRuntimeOverride
	if len(curRaw) > 0 {
		if uerr := json.Unmarshal(curRaw, &cur); uerr != nil {
			return nil, fmt.Errorf("%w: 既有缓存开关载荷损坏: %w", registry.ErrSettingsPayloadInvalid, uerr)
		}
	}
	info, _ := s.VolumeInfo(name)
	baseEx, baseConfigured, _ := volumeCacheExtra(name, info.extra)
	plan := &cacheUpdatePlan{curVer: curVer, targetBinding: s.runtimeBinding(name)}
	if p.Pool != nil {
		want := strings.TrimSpace(*p.Pool)
		if want != plan.targetBinding {
			plan.targetBinding = want
			plan.poolChanged = true
		}
	}
	plan.effEx = s.planEffectiveExtra(ex, baseEx, baseConfigured, plan)
	enabledVal := baselineEnabled(plan.effEx)
	if cur.Enabled != nil {
		enabledVal = *cur.Enabled
	}
	if p.Enabled != nil {
		enabledVal = *p.Enabled
		plan.enabledGiven = true
	}
	plan.enabledVal = enabledVal
	effEx := plan.effEx
	policy, err := s.validatePlannedPool(name, effEx)
	if err != nil {
		return nil, err
	}
	plan.policy = policy
	plan.pool = s.PoolByName(effEx.Pool)
	plan.storePayload, err = json.Marshal(cacheRuntimeOverride{Enabled: &enabledVal})
	if err != nil {
		return nil, fmt.Errorf("序列化缓存开关: %w", err)
	}
	return plan, nil
}

// planEffectiveExtra 按目标绑定计算有效缓存配置（pool 改变时在基线之上应用目标绑定）。
func (s *Service) planEffectiveExtra(cur config.VolumeCacheExtra, baseEx config.VolumeCacheExtra,
	baseConfigured bool, plan *cacheUpdatePlan) config.VolumeCacheExtra {
	if !plan.poolChanged {
		return cur
	}
	eff := baseEx
	if !baseConfigured {
		eff = config.VolumeCacheExtra{}
	}
	if plan.targetBinding != "" {
		eff.Pool = plan.targetBinding
	} else if !baseConfigured {
		eff.Pool = ""
	}
	return eff
}

// validatePlannedPool 预校验目标池与策略（空池 = 合法解除绑定）。
func (s *Service) validatePlannedPool(name string, ex config.VolumeCacheExtra) (*cache.Policy, error) {
	if ex.Pool == "" {
		return nil, nil
	}
	if s.PoolByName(ex.Pool) == nil {
		return nil, fmt.Errorf("%w: 缓存池 %q 不存在或未启用", registry.ErrSettingsPayloadInvalid, ex.Pool)
	}
	pol, err := s.policyFor(ex.Pool, name, ex.PersistPrivate, s.cipherPrefixesProvider(name))
	if err != nil {
		return nil, fmt.Errorf("%w: 缓存策略不可用: %v", registry.ErrSettingsPayloadInvalid, err)
	}
	return pol, nil
}

// persistCacheUpdate 先写运行期绑定覆盖文件，再以 CAS 写 enabled 覆盖；后一步失败回滚绑定。
//
// 绑定「改内存 → 落盘 → 设置 CAS → 失败回滚」必须整体持 bindingUpdateMu 且回滚目标取
// **进入临界区时的实际绑定**（不能用规划阶段捕获的 oldBinding）：两个并发 PUT 基于同一
// 旧版本规划（A=p2, B=p3）时，A 成功后 B 的 CAS 冲突回滚若写回旧值 "" 会把 A 的成功绑定
// 清掉（响应成功但池绑定丢失，重启后不一致）。
func (s *Service) persistCacheUpdate(ctx context.Context, name string, store registry.SettingsStore, plan *cacheUpdatePlan) (int64, error) {
	if !plan.poolChanged {
		return store.Save(ctx, cacheSettingsStoreKey(name), plan.storePayload, plan.curVer)
	}
	s.bindingUpdateMu.Lock()
	defer s.bindingUpdateMu.Unlock()
	prev := s.runtimeBinding(name)
	s.setRuntimeBinding(name, plan.targetBinding)
	if serr := s.saveRuntimeBindings(); serr != nil {
		s.setRuntimeBinding(name, prev)
		return 0, fmt.Errorf("保存运行期缓存绑定失败: %w", serr)
	}
	newVer, serr := store.Save(ctx, cacheSettingsStoreKey(name), plan.storePayload, plan.curVer)
	if serr != nil {
		s.setRuntimeBinding(name, prev)
		if rerr := s.saveRuntimeBindings(); rerr != nil && s.log != nil {
			s.log.Warn("恢复缓存运行期绑定失败（本次设置已回滚，内存已恢复；重启后可能残留）",
				"volume", name, "error", rerr)
		}
		return 0, serr // ErrSettingsVersionConflict 由装配层映射 409
	}
	return newVer, nil
}

// applyEffectiveCache 把目标池/策略/开关应用到已装配的 CachedFS（运行期热切换）。
// 池为 nil 表示该卷当前无有效池（清除绑定且没有声明式基线）⇒ 退化为纯透传。
func (s *Service) applyEffectiveCache(name string, cfs *cache.CachedFS, ex config.VolumeCacheExtra,
	pool *cache.Pool, policy *cache.Policy, enabled bool) {
	_ = ex
	if cfs == nil {
		return
	}
	if pool == nil {
		cfs.Rebind(nil, nil)
		cfs.SetEnabled(false)
		s.applyRuntimeFor(name, cfs)
		return
	}
	cfs.Rebind(pool, policy)
	cfs.SetEnabled(enabled)
	// staging 提供者随绑定重建：绑定到新池后把新提供者重新注入最内层后端（幂等）。
	s.injectStagingProvider(name, cfs, s.attachedRawFor(name))
	s.applyRuntimeFor(name, cfs)
	s.tryStartVerifyVolume(name)
}

// cacheSectionUnsupportedErr 生成「本卷无 cache 分区」的 405 错误。
func (s *Service) cacheSectionUnsupportedErr(name string) error {
	return fmt.Errorf("%w: %q（本卷未声明缓存池）", registry.ErrSettingsSectionUnsupported, cacheSettingsSection)
}

// cacheSettingsPayload 是 PUT `settings/cache` 的请求体（enabled / pool 至少提供一个；
// `pool: ""` 表示清除运行期绑定、回到声明式基线）。
type cacheSettingsPayload struct {
	Enabled *bool   `json:"enabled,omitempty"`
	Pool    *string `json:"pool,omitempty"`
}

// decodeCacheSettingsPayload 严格解码缓存设置载荷（拒绝未知字段与尾部多余内容）。
func decodeCacheSettingsPayload(payload []byte) (cacheSettingsPayload, error) {
	var o cacheSettingsPayload
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&o); err != nil {
		return o, fmt.Errorf("%w: 缓存设置载荷非法: %w", registry.ErrSettingsPayloadInvalid, err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return o, fmt.Errorf("%w: 缓存设置载荷含多余内容", registry.ErrSettingsPayloadInvalid)
	}
	if o.Enabled == nil && o.Pool == nil {
		return o, fmt.Errorf("%w: 必须提供 enabled（布尔）或 pool（字符串）", registry.ErrSettingsPayloadInvalid)
	}
	return o, nil
}

// purgeOnDisableIfConfigured 按声明式基线清理该卷 `clean`/`unverified` 条目，**保留
// `awaiting_upload`**（唯一本地副本，只能补传或显式 force purge 处置）。
//
// 返回审计摘要片段：未配置 ⇒ 空串；成功 ⇒ `clean:<n>`；失败 ⇒ `error:<类别>`（固定类别，
// 不把原始错误写进审计）。失败只记 Warn，不向上传播——调用方已落盘并生效开关。
//
// 只允许从「PUT 显式关闭」路径调用（见 updateCacheSettings）。
func (s *Service) purgeOnDisableIfConfigured(ctx context.Context, name string, ex config.VolumeCacheExtra) string {
	if !ex.PurgeOnDisable {
		return ""
	}
	pool := s.PoolByName(ex.Pool)
	if pool == nil {
		s.log.WarnContext(ctx, "关闭缓存时清理本地条目失败：缓存池不可用（设置已生效）",
			"volume", name, "pool", ex.Pool)
		return "error:" + cachePurgeErrorClass(cache.ErrPoolClosed)
	}
	// 池内条目的 Volume 字段是**物理卷段**（配置卷=卷名；用户卷=owner+name 哈希段，
	// 见 cacheSegment）；直接传内部实例键（owner NUL name）永远匹配不到用户卷条目。
	removed, err := pool.InvalidateCleanPrefix(s.cacheSegment(name), "")
	if err != nil {
		// 原始错误只进服务端日志；审计只留固定类别（错误文本可能含物理路径）。
		s.log.WarnContext(ctx, "关闭缓存时清理本地条目失败（设置已生效，条目可能残留到下次重建/核对）",
			"volume", name, "pool", ex.Pool, "error", err)
		return "error:" + cachePurgeErrorClass(err)
	}
	s.log.InfoContext(ctx, "关闭缓存时已清理本地缓存条目（保留 awaiting_upload）",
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

// ---- 装配层 HTTP 粘合 ----

// ensureCacheSettingsStore 惰性补绑定设置持久化后端（与后端分区同一纪律）。
//
// 启动装配（`AttachVolumeSettingsStores`）已绑定时为空操作；手构的 Handlers/旧装配路径
// 首次读写设置时补上，避免「分区恒只读」而无从下手的死路。
func (s *Service) EnsureCacheSettingsStore() {
	if s == nil || s.SettingsStore() != nil {
		return
	}
	st := s.settingsState()
	if st == nil {
		// 默认单机部署（无 StateStore，也未跑过 AttachVolumeSettingsStores）：与后端分区
		// 同一本地兜底目录 ⇒ 缓存开关在默认部署下同样可持久化。
		// 经 nil 安全访问器取目录（不得直读 s.d）；目录为空时不得用空根构造 LocalStateStore
		// （会退化成相对当前工作目录写 state，绑定后分区显示只读=false 却写错位置）。
		if dir := s.settingsStateDir(); dir != "" {
			st = state.NewLocalStateStore(dir, nil)
		}
	}
	store := registry.NewStateSettingsStore(st)
	if store == nil {
		return
	}
	s.BindSettingsStore(store)
}

// cacheVolumeSettingsSection 返回某卷的 `cache` 分区（无缓存基线 ⇒ ok=false）。
func (s *Service) CacheVolumeSettingsSection(ctx context.Context, name string) (registry.VolumeSettings, bool, error) {
	if s == nil {
		return registry.VolumeSettings{}, false, nil
	}
	// 与 HandleCacheSettingsPut 的 owner 归一同口径（空 actor → anonymous）：
	// 否则无认证部署访问 anonymous 命名空间的用户卷时 GET/DELETE 用显示名键、
	// PUT 用 owner 实例键（cache/<name> vs cache/anonymous/<name>），运行期覆盖读不到。
	owner := storage.NormalizeOwner(authn.ActorFrom(ctx))
	key := s.resolveKeyFor(owner, name)
	if _, ok := s.CacheBaseline(key); !ok {
		return registry.VolumeSettings{}, false, nil
	}
	s.EnsureCacheSettingsStore()
	view, err := s.cacheSettingsView(ctx, key)
	if err != nil {
		return registry.VolumeSettings{}, true, err
	}
	raw, merr := json.Marshal(view)
	if merr != nil {
		return registry.VolumeSettings{}, true, fmt.Errorf("序列化缓存设置失败: %w", merr)
	}
	return registry.VolumeSettings{
		Key:     cacheSettingsSection,
		Label:   "本地缓存",
		LabelEN: "Local cache",
		Description: "远程卷内容的本地缓存开关与缓存池绑定。关闭后立即停止命中与回填（读写纯透传）；" +
			"默认保留已缓存内容，重新开启即可复用（卷声明 extra.cache.purge_on_disable: true 时，" +
			"关闭会清理 clean/unverified 条目，仅保留待补传的 awaiting_upload）。" +
			"缓存池可在运行期切换（立即生效并持久化，优先级高于卷配置 extra.cache.pool）；" +
			"私密内容策略由卷配置 extra.cache 决定。",
		DescriptionEN: "Local cache switch and pool binding for remote volume content. When disabled, reads/writes pass through immediately; " +
			"cached entries are kept for reuse unless extra.cache.purge_on_disable is true (then clean/unverified entries are purged, awaiting_upload kept). " +
			"The cache pool can be switched at runtime (effective immediately, persisted, overrides extra.cache.pool); " +
			"private-content policy still comes from extra.cache in the volume config.",
		Fields: []registry.FieldSchema{
			{Key: "enabled", Label: "启用本地缓存", LabelEN: "Enable local cache", Type: "bool"},
			{Key: "pool", Label: "缓存池（运行期覆盖）", LabelEN: "Cache pool (runtime override)", Type: "string"},
		},
		Value:    raw,
		ReadOnly: s.SettingsStore() == nil,
	}, true, nil
}

// collectAllVolumeSettings 合并后端分区与装配层提供的 `cache` 分区。
//
// 后端分区语义不变（见 collectVolumeSettings）；`cache` 分区由缓存装配持有（策略/池/
// 装饰器都在装配层），因此在此追加而不是要求每个后端都实现 SettingsProvider。
func (s *Service) CollectAllVolumeSettings(ctx context.Context, name string, be registry.ExternalBackend) ([]registry.VolumeSettings, bool, error) {
	sections, ok, err := s.collectVolumeSettings(ctx, be)
	if err != nil {
		return nil, ok, err
	}
	sec, has, cerr := s.CacheVolumeSettingsSection(ctx, name)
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
func (s *Service) HandleCacheSettingsPut(w http.ResponseWriter, r *http.Request, name, section string) {
	if s == nil {
		_ = name
		httpjson.Send(w, http.StatusMethodNotAllowed,
			map[string]any{"success": false, "message": "该卷不支持缓存设置（缓存未装配）"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, volumeSettingsMaxBody)
	payload, rerr := io.ReadAll(r.Body)
	if rerr != nil {
		s.auditSetting(r.Context(), name, section, auditResultError, "请求体读取失败")
		httpjson.Send(w, http.StatusBadRequest, map[string]any{"success": false, "message": "请求体读取失败（超限或非法）"})
		return
	}
	s.EnsureCacheSettingsStore()
	owner := storage.NormalizeOwner(s.requestOwner(r))
	key := s.resolveKeyFor(owner, name)
	version, purge, uerr := s.updateCacheSettings(r.Context(), key, payload)
	if uerr != nil {
		code := SettingsErrorStatus(uerr)
		s.auditSetting(r.Context(), name, section, auditResultError, safeSettingsError(uerr))
		msg := uerr.Error()
		if code >= http.StatusInternalServerError {
			msg = "保存失败（服务端内部错误，详见服务端日志）"
			s.log.Warn("volume settings: 缓存开关写入失败", "volume", name, "error", uerr)
		}
		httpjson.Send(w, code, map[string]any{"success": false, "message": msg})
		return
	}
	s.auditSetting(r.Context(), name, section, auditResultSuccess, cacheSettingsSummary(payload, purge))
	httpjson.Send(w, http.StatusOK, map[string]any{"success": true, "version": version})
}

// cacheSettingsSummary 生成缓存开关载荷的审计摘要（不含原始载荷全文）。
//
// `purge` 是关闭时的清理结果片段（空串 = 未配置/本次为开启）：附在摘要尾部，让审计能
// 回答「这次关闭有没有清条目、清了几条、是不是失败了」。
func cacheSettingsSummary(payload []byte, purge string) string {
	var o cacheSettingsPayload
	if err := json.Unmarshal(payload, &o); err != nil || (o.Enabled == nil && o.Pool == nil) {
		return "载荷非法"
	}
	parts := make([]string, 0, 3)
	if o.Enabled != nil {
		parts = append(parts, fmt.Sprintf("enabled=%t", *o.Enabled))
	}
	if o.Pool != nil {
		parts = append(parts, fmt.Sprintf("pool=%q", strings.TrimSpace(*o.Pool)))
	}
	summary := strings.Join(parts, " ")
	if purge != "" {
		summary += " purge=" + purge
	}
	return summary
}

// CacheSettingsView 是 `cache` 分区的回显形状（导出别名）。
type CacheSettingsView = cacheSettingsView
