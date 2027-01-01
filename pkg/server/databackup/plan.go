// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

const internalLockDir = ".__locks"

// PlanOptions 是 BuildPlanWithOptions 的可选输入。
type PlanOptions struct {
	// ExternalStateSnapshot 是运维独立生成的外部 StateStore/集群状态快照目录
	// （目录会被作为 RootStateStore 打包，并要求 --accept-external-state 之外可自动豁免对应阻断项）。
	ExternalStateSnapshot string
	// CacheScope 控制 full 备份缓存内容范围（full|pending|config；空=full）。
	CacheScope CacheScope
}

// BuildPlan 根据当前配置构建备份计划（只读，不启动服务、不读取凭据）。
func BuildPlan(cfg *config.Config, profile Profile) (*Plan, error) {
	return BuildPlanWithOptions(cfg, profile, PlanOptions{})
}

// BuildPlanWithOptions 是 BuildPlan 的带选项版本。
func BuildPlanWithOptions(cfg *config.Config, profile Profile, opts PlanOptions) (*Plan, error) {
	plan, profile, err := initBackupPlan(cfg, profile)
	if err != nil {
		return nil, err
	}
	scope, err := normalizeCacheScope(opts.CacheScope)
	if err != nil {
		return nil, err
	}
	plan.CacheScope = scope
	snap := cfg.PathResolveSnapshot()
	plan.PathBaseDir = snap.BaseDir
	if len(snap.Variables) > 0 {
		plan.PathVariables = clonePathVariables(snap.Variables)
	}
	candidates, err := collectPlanRoots(cfg, profile, opts)
	if err != nil {
		return nil, err
	}
	var uiPools []config.CachePoolConfig
	switch profile {
	case ProfileFull:
		dyn, warnings := discoverDynamicLocalVolumeRoots(cfg)
		candidates = append(candidates, dyn...)
		plan.Warnings = append(plan.Warnings, warnings...)
		pools, uerr := discoverUICachePools(cfg)
		if uerr != nil {
			return nil, uerr
		}
		uiPools = pools
		uiRoots, uiWarnings := discoverUICacheRoots(cfg, uiPools)
		candidates = append(candidates, uiRoots...)
		plan.Warnings = append(plan.Warnings, uiWarnings...)
	case ProfileMeta:
		dyn, warnings := discoverDynamicLocalVolumeRoots(cfg)
		plan.Warnings = append(plan.Warnings, warnings...)
		plan.Warnings = append(plan.Warnings, metaExternalLocalVolumeWarnings(dyn, plan.StorageRoot)...)
	}
	plan.Roots = buildRootGraph(candidates)
	plan.Excluded = append(plan.Excluded, planExcludedRules(profile)...)
	plan.ExternalDependencies = discoverExternalDependencies(cfg)
	plan.Warnings = append(plan.Warnings, planRootWarnings(plan)...)
	appendProfilePlanDetails(plan, cfg, profile, opts, uiPools)
	return plan, nil
}

func initBackupPlan(cfg *config.Config, profile Profile) (*Plan, Profile, error) {
	if cfg == nil {
		return nil, "", fmt.Errorf("databackup: 配置为空")
	}
	if profile == "" {
		profile = ProfileFull
	}
	if profile != ProfileFull && profile != ProfileConfig && profile != ProfileMeta {
		return nil, "", fmt.Errorf("databackup: 不支持的 profile %q（仅 full|meta|config）", profile)
	}
	storageRoot := canonicalRootPath(cfg.StorageRoot)
	if storageRoot == "" {
		return nil, "", fmt.Errorf("databackup: storage_root 为空")
	}
	return &Plan{Profile: profile, StorageRoot: storageRoot}, profile, nil
}

func collectPlanRoots(cfg *config.Config, profile Profile, opts PlanOptions) ([]RootSpec, error) {
	snapshot := strings.TrimSpace(opts.ExternalStateSnapshot)
	if profile != ProfileFull && profile != ProfileMeta {
		if snapshot != "" {
			return nil, fmt.Errorf("databackup: --external-state-snapshot 仅支持 full/meta profile")
		}
		return nil, nil
	}
	candidates := []RootSpec{{ID: "storage", Kind: RootStorage, OriginalPath: canonicalRootPath(cfg.StorageRoot)}}
	candidates = append(candidates, discoverConfigRoots(cfg, profile == ProfileFull)...)
	candidates = append(candidates, discoverLocalStateStoreRoot(cfg)...)
	if snapshot != "" {
		snap, err := externalSnapshotRoot(snapshot)
		if err != nil {
			return nil, err
		}
		candidates = append(candidates, snap)
	}
	return candidates, nil
}

func planExcludedRules(profile Profile) []ExcludedRule {
	if profile != ProfileFull && profile != ProfileMeta {
		return nil
	}
	out := []ExcludedRule{{Root: "storage", Pattern: internalLockDir + "/**", Reason: "runtime_lock"}}
	if profile == ProfileMeta {
		out = append(out, ExcludedRule{Root: "*", Pattern: "non-metadata paths (user/cloud/archive/chunk/version/trash/backup)", Reason: "meta_profile"})
	}
	return out
}

func appendProfilePlanDetails(plan *Plan, cfg *config.Config, profile Profile, opts PlanOptions, uiPools []config.CachePoolConfig) {
	if profile == ProfileMeta {
		layout := MetaProfileLayoutSpec()
		plan.MetaLayout = &layout
		return
	}
	if profile != ProfileFull {
		return
	}
	plan.Blockers = append(plan.Blockers, discoverExternalBlockers(cfg, strings.TrimSpace(opts.ExternalStateSnapshot) != "")...)
	pending, warnings := scanCachePending(cfg, uiPools)
	plan.CachePending = pending
	plan.Warnings = append(plan.Warnings, warnings...)
	plan.Warnings = append(plan.Warnings, cacheScopeWarnings(plan.CacheScope, pending)...)
}

func discoverConfigRoots(cfg *config.Config, includeCache bool) []RootSpec {
	out := discoverLocalVolumeRoots(cfg)
	if includeCache {
		out = append(out, discoverCacheRoots(cfg)...)
	}
	return out
}

func discoverLocalVolumeRoots(cfg *config.Config) []RootSpec {
	var out []RootSpec
	for i, vc := range cfg.Volumes {
		switch strings.TrimSpace(vc.Type) {
		case "", volume.TypeLocal:
			rootPath := localVolumeRootPath(cfg, i, vc)
			if rootPath == "" {
				continue
			}
			out = append(out, RootSpec{
				ID: "volume:" + vc.Name, Kind: RootVolume, OriginalPath: canonicalRootPath(rootPath),
			})
		case "secrets":
			rootPath := extraRootPath(vc)
			if rootPath == "" {
				rootPath = strings.TrimSpace(vc.Root)
			}
			if rootPath == "" {
				continue
			}
			out = append(out, RootSpec{
				ID: "volume:" + vc.Name, Kind: RootSecrets, OriginalPath: canonicalRootPath(rootPath),
			})
		}
	}
	return out
}

func localVolumeRootPath(cfg *config.Config, i int, vc config.VolumeConfig) string {
	rootPath := strings.TrimSpace(vc.Root)
	if rootPath == "" {
		rootPath = extraRootPath(vc)
	}
	if i == 0 {
		if rootPath == "" || rootPath == config.DefaultStorageRoot {
			rootPath = cfg.StorageRoot
		}
	}
	return rootPath
}

func extraRootPath(vc config.VolumeConfig) string {
	return extraString(vc, "root")
}

func extraString(vc config.VolumeConfig, key string) string {
	if vc.Extra == nil {
		return ""
	}
	s, _ := vc.Extra[key].(string)
	return strings.TrimSpace(s)
}

func discoverCacheRoots(cfg *config.Config) []RootSpec {
	var out []RootSpec
	for i := range cfg.CachePools {
		pool := &cfg.CachePools[i]
		for j, st := range pool.Storages {
			if strings.TrimSpace(st.Path) == "" {
				continue
			}
			out = append(out, RootSpec{
				ID: fmt.Sprintf("cache:%s:%d", pool.Name, j), Kind: RootCache, OriginalPath: canonicalRootPath(st.Path),
			})
		}
	}
	return out
}

// discoverLocalStateStoreRoot 枚举本地 StateStore 自定义目录（cluster/state_store 使用）。
func discoverLocalStateStoreRoot(cfg *config.Config) []RootSpec {
	stateType := strings.TrimSpace(cfg.StateStore.Type)
	if stateType != "" && stateType != "local" {
		return nil
	}
	dir := strings.TrimSpace(cfg.StateStore.Dir)
	if dir == "" {
		return nil
	}
	return []RootSpec{{ID: "state_store", Kind: RootStateStore, OriginalPath: canonicalRootPath(dir)}}
}

func externalSnapshotRoot(path string) (RootSpec, error) {
	abs := canonicalRootPath(path)
	fi, err := os.Stat(abs)
	if err != nil {
		return RootSpec{}, fmt.Errorf("databackup: 外部状态快照目录 %q 不可用: %w", path, err)
	}
	if !fi.IsDir() {
		return RootSpec{}, fmt.Errorf("databackup: 外部状态快照必须为目录（如 mongodump 输出目录）: %q", path)
	}
	return RootSpec{ID: "external_state_snapshot", Kind: RootStateStore, OriginalPath: abs}, nil
}

// buildRootGraph 规范化去重并建立嵌套覆盖关系（仅最外层物理 root 进入实际打包）。
func buildRootGraph(candidates []RootSpec) []RootSpec {
	candidates = normalizeRootCandidates(candidates)
	var out []RootSpec
	for _, c := range candidates {
		if c.OriginalPath == "" {
			continue
		}
		c = markCoveredByOrdered(c, out)
		c = enrichRootSpec(c)
		if keepRootSpec(c) {
			out = append(out, c)
		}
	}
	sortRootsForManifest(out)
	return out
}

func normalizeRootCandidates(candidates []RootSpec) []RootSpec {
	for i := range candidates {
		candidates[i].OriginalPath = canonicalRootPath(candidates[i].OriginalPath)
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		li, lj := len(candidates[i].OriginalPath), len(candidates[j].OriginalPath)
		if li != lj {
			return li < lj
		}
		return candidates[i].ID < candidates[j].ID
	})
	return candidates
}

func markCoveredByOrdered(c RootSpec, prior []RootSpec) RootSpec {
	for i := range prior {
		if prior[i].CoveredBy != "" {
			continue
		}
		if rel, ok := pathWithin(c.OriginalPath, prior[i].OriginalPath); ok {
			c.CoveredBy = prior[i].ID
			c.RelativePath = rel
			return c
		}
	}
	return c
}

func enrichRootSpec(c RootSpec) RootSpec {
	c.Exists = rootExists(c.OriginalPath)
	c.LayoutVer = readLayoutVersion(c.OriginalPath)
	return c
}

func keepRootSpec(c RootSpec) bool {
	if c.CoveredBy == "" {
		// 尚不存在的缓存池盘不打包；其余缺失根保留在 plan 供警告/创建时报错。
		return c.Kind != RootCache || c.Exists
	}
	return c.Kind == RootVolume || c.Kind == RootStorage
}

func sortRootsForManifest(roots []RootSpec) {
	sort.SliceStable(roots, func(i, j int) bool {
		if (roots[i].CoveredBy == "") != (roots[j].CoveredBy == "") {
			return roots[i].CoveredBy == ""
		}
		return roots[i].ID < roots[j].ID
	})
}

func discoverExternalDependencies(cfg *config.Config) []ExternalDependency {
	var deps []ExternalDependency
	deps = append(deps, discoverVolumeDependencies(cfg)...)
	deps = append(deps, discoverStateDependencies(cfg)...)
	deps = append(deps, discoverExternalFileDependencies(cfg)...)
	return deps
}

func discoverVolumeDependencies(cfg *config.Config) []ExternalDependency {
	var deps []ExternalDependency
	for _, vc := range cfg.Volumes {
		if keyPath := extraString(vc, "encrypt_key_file"); keyPath != "" {
			appendExternalFileDep(&deps, "volume:"+vc.Name+".encrypt_key_file", keyPath,
				"卷加密密钥文件不默认入归档；恢复后需单独安全恢复密钥并保持路径一致")
		}
		if binPath := extraString(vc, "binary_path"); binPath != "" {
			appendExternalFileDep(&deps, "volume:"+vc.Name+".binary_path", binPath,
				"外部后端依赖的二进制/插件路径不默认入归档；新机需确保存在")
		}
		if vc.Type == "" || vc.Type == volume.TypeLocal || vc.Type == "secrets" {
			continue
		}
		deps = append(deps, ExternalDependency{
			Type: "remote_volume", Name: vc.Name, Detail: "type=" + vc.Type + "：远端内容不在本机归档内",
		})
	}
	return deps
}

func discoverStateDependencies(cfg *config.Config) []ExternalDependency {
	var deps []ExternalDependency
	stateType := strings.TrimSpace(cfg.StateStore.Type)
	if stateType == "" {
		stateType = "local"
	}
	if stateType != "local" {
		deps = append(deps, ExternalDependency{
			Type: "state_store", Name: stateType, Path: cfg.StateStore.Dir,
			Detail: "外部 StateStore 需独立快照（如 mongodump）", Required: true,
		})
	}
	if cfg.Cluster.Enabled {
		deps = append(deps, ExternalDependency{
			Type: "cluster", Name: cfg.Cluster.NodeID, Detail: "集群节点状态不在单机归档内；需停集群并确认外部状态快照", Required: true,
		})
	}
	if cfg.CredentialStore.Encrypt && cfg.CredentialStore.Backend == "vault" {
		deps = append(deps, ExternalDependency{
			Type: "vault", Name: cfg.CredentialStore.Vault.KeyName, Path: cfg.CredentialStore.Vault.Addr,
			Detail: "凭据密文依赖 Vault Transit key", Required: true,
		})
	}
	return deps
}

func discoverExternalFileDependencies(cfg *config.Config) []ExternalDependency {
	var deps []ExternalDependency
	appendExternalFileDep(&deps, "logging.file", cfg.Logging.File,
		"日志文件不默认纳入归档；跨机恢复时请确认新路径可写或调整 logging.file")
	appendExternalFileDep(&deps, "credential_store.master_key_file", cfg.CredentialStore.MasterKeyFile,
		"主密钥文件不默认入归档，需单独安全保管/恢复")
	appendExternalFileDep(&deps, "credential_store.vault.token_file", cfg.CredentialStore.Vault.TokenFile,
		"Vault token 文件不默认入归档，需按密钥单独保管/恢复")
	appendExternalFileDep(&deps, "credential_store.vault.ca_file", cfg.CredentialStore.Vault.CAFile,
		"Vault CA 文件不默认入归档，恢复后需提供可信 CA")
	appendExternalFileDep(&deps, "tls.cert_file", cfg.TLS.CertFile,
		"TLS 证书文件不默认入归档；跨机恢复需手工复制并按新路径调整")
	appendExternalFileDep(&deps, "tls.key_file", cfg.TLS.KeyFile,
		"TLS 私钥文件不默认入归档；跨机恢复需手工复制并按新路径调整")
	appendExternalFileDep(&deps, "tls.client_ca", cfg.TLS.ClientCA,
		"mTLS 客户端 CA 文件不默认入归档；跨机恢复需手工复制并调整")
	appendExternalFileDep(&deps, "hub.persist_file", cfg.Hub.PersistFile,
		"Hub 状态持久化文件不默认入归档；跨机恢复需保留/复制，否则节点注册/信令状态丢失")
	appendExternalFileDep(&deps, "hub.dht_persist_file", cfg.Hub.DHTPersistFile,
		"DHT 路由表持久化文件不默认入归档；跨机恢复需保留/复制，否则发现缓存丢失")
	appendExternalFileDep(&deps, "hub.xfer_identity_file", cfg.Hub.XferIdentityFile,
		"xfer Ed25519 身份文件不默认入归档；跨机恢复需保留/复制，否则指纹 pinning 失效")
	appendExternalFileDep(&deps, "hub.federation.persist_file", cfg.Hub.Federation.PersistFile,
		"联邦候选持久化文件不默认入归档；跨机恢复需保留/复制，否则候选缓存丢失")
	for i, peer := range cfg.Hub.Federation.Peers {
		name := fmt.Sprintf("hub.federation.peers[%d].ca_file", i)
		appendExternalFileDep(&deps, name, peer.CAFile, "联邦对端 CA 文件不默认入归档，恢复后需提供可信 CA")
	}
	return deps
}

func appendExternalFileDep(deps *[]ExternalDependency, name, path, detail string) {
	path = strings.TrimSpace(path)
	if path == "" {
		return
	}
	*deps = append(*deps, ExternalDependency{Type: "external_file", Name: name, Path: path, Detail: detail})
}

func planRootWarnings(plan *Plan) []string {
	var out []string
	for _, r := range plan.Roots {
		if r.CoveredBy == "" && !r.Exists && r.Kind != RootCache {
			out = append(out, fmt.Sprintf("root %s（%s）不存在：%s", r.ID, r.Kind, r.OriginalPath))
		}
		if r.Kind == RootCache && r.Exists {
			out = append(out, fmt.Sprintf("缓存池 root %s 默认整体纳入 full 备份（后续切片再区分 derived/待补传条目）", r.ID))
		}
	}
	return out
}

func canonicalRootPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	return resolveExistingAncestorSymlinks(abs)
}

// resolveExistingAncestorSymlinks 解析路径中最深已存在祖先的符号链接并拼回不存在后缀，
// 使输出/密钥等尚未创建路径也能按真实落点做 root 包含判断（防经目录 symlink 逃逸）。
func resolveExistingAncestorSymlinks(abs string) string {
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(resolved)
	}
	cur := abs
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(abs)
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		resolved, err := filepath.EvalSymlinks(parent)
		if err == nil {
			parts := append([]string{resolved}, tail...)
			return filepath.Clean(filepath.Join(parts...))
		}
		cur = parent
	}
}

func rootExists(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}

func readLayoutVersion(root string) string {
	data, err := os.ReadFile(filepath.Join(root, "LAYOUT_VERSION"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func pathWithin(path, base string) (rel string, ok bool) {
	r, err := filepath.Rel(base, path)
	if err != nil {
		return "", false
	}
	if r == "." {
		return ".", true
	}
	if r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
		return "", false
	}
	return filepath.ToSlash(r), true
}

// CheckOutputPath 拒绝输出路径位于任何将被打包的物理 root 内（避免递归自包含）。
func (p *Plan) CheckOutputPath(output string) error {
	return p.CheckPathOutsideRoots(output, "输出路径")
}

// CheckPathOutsideRoots 检查 path 不位于任何被备份物理 root 内（输出/加密密钥文件等）。
func (p *Plan) CheckPathOutsideRoots(path, label string) error {
	if p == nil {
		return nil
	}
	cand := canonicalRootPath(path)
	for _, r := range p.Roots {
		if r.CoveredBy != "" || !r.Exists {
			continue
		}
		if _, ok := pathWithin(cand, r.OriginalPath); ok {
			return fmt.Errorf("%s %q 位于被备份 root %s（%s）内，拒绝递归自包含", label, path, r.ID, r.OriginalPath)
		}
	}
	return nil
}

// discoverExternalBlockers 返回 full 备份的阻断项：外部 StateStore/集群状态无法由本机归档
// 自证一致，必须由运维独立快照并在 create 时显式确认。
func discoverExternalBlockers(cfg *config.Config, hasExternalSnapshot bool) []string {
	var out []string
	stateType := strings.TrimSpace(cfg.StateStore.Type)
	if stateType != "" && stateType != "local" && !hasExternalSnapshot {
		out = append(out, fmt.Sprintf("state_store.type=%s 属外部状态：请独立快照（如 mongodump）后以 --accept-external-state 确认", stateType))
	}
	if cfg.Cluster.Enabled {
		out = append(out, "cluster.enabled=true：集群节点/外部状态需独立快照并确认各节点一致后以 --accept-external-state 确认")
	}
	return out
}

// scanCachePending 只读汇总各缓存池 awaiting_upload 条目（唯一本地副本）。
// 当前 full 归档保守包含整个缓存 root（含等待条目），因此该扫描只提供可见性，不阻断备份。
func scanCachePending(cfg *config.Config, uiPools []config.CachePoolConfig) ([]CachePendingSummary, []string) {
	var pending []CachePendingSummary
	var warnings []string
	stateDir := filepath.Join(cfg.StorageRoot, "meta", "cache")
	pools := append(append([]config.CachePoolConfig(nil), cfg.CachePools...), uiPools...)
	for i := range pools {
		pool := &pools[i]
		summary, warn := scanPoolPending(stateDir, pool.Name)
		if warn != "" {
			warnings = append(warnings, warn)
		}
		if summary.Count > 0 {
			pending = append(pending, summary)
			warnings = append(warnings, fmt.Sprintf("缓存池 %s 有 %d 条 awaiting_upload（唯一本地副本；full 归档保守包含整个缓存 root）", pool.Name, summary.Count))
		}
	}
	sort.Slice(pending, func(i, j int) bool { return pending[i].Pool < pending[j].Pool })
	return pending, warnings
}

func scanPoolPending(stateDir, poolName string) (CachePendingSummary, string) {
	summary := CachePendingSummary{Pool: poolName}
	statePath := filepath.Join(stateDir, poolName+".json")
	// awaiting 侧文件独立于主清单（主快照缺失/损坏时仍可能是唯一副本依据），优先读取。
	sidePath := strings.TrimSuffix(statePath, ".json") + ".awaiting_upload.json"
	if _, err := os.Stat(sidePath); err == nil {
		count, samples, serr := scanAwaitingSidecarFile(sidePath)
		if serr != nil {
			return summary, fmt.Sprintf("缓存池 %s awaiting 侧文件解析失败（已按整 root 保守备份）: %v", poolName, serr)
		}
		summary.Count, summary.Samples = count, samples
		return summary, ""
	} else if !os.IsNotExist(err) {
		return summary, fmt.Sprintf("缓存池 %s awaiting 侧文件检查失败（已按整 root 保守备份）: %v", poolName, err)
	}
	if _, err := os.Stat(statePath); err != nil {
		if os.IsNotExist(err) {
			return summary, ""
		}
		return summary, fmt.Sprintf("缓存池 %s 状态文件检查失败（已按整 root 保守备份）: %v", poolName, err)
	}
	// 兼容旧状态库（无独立 awaiting 侧文件）时才加载完整快照。
	store, err := cache.OpenStore(statePath)
	if err != nil {
		return summary, fmt.Sprintf("缓存池 %s 状态库打开失败（已按整 root 备份）: %v", poolName, err)
	}
	store.Range(func(e cache.Entry) bool {
		if e.State != cache.StateAwaitingUpload {
			return true
		}
		summary.Count++
		if len(summary.Samples) < 5 {
			summary.Samples = append(summary.Samples, e.Owner+"/"+e.Volume+"/"+e.Path)
		}
		return true
	})
	sort.Strings(summary.Samples)
	return summary, ""
}

type awaitingSideEntry struct {
	Owner  string `json:"Owner"`
	Volume string `json:"Volume"`
	Path   string `json:"Path"`
	State  string `json:"State"`
}

// scanAwaitingSidecarFile 流式读取 <pool>.awaiting_upload.json：只统计 awaiting 条目与少量样例，
// 不把整个缓存状态分片载入内存（避免大池 plan/create 内存峰值）。
func scanAwaitingSidecarFile(path string) (int, []string, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, nil, err
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	if err := expectJSONDelim(dec, '{'); err != nil {
		return 0, nil, fmt.Errorf("awaiting 侧文件根格式非法: %w", err)
	}
	var summary CachePendingSummary
	for dec.More() {
		keyTok, kerr := dec.Token()
		if kerr != nil {
			return 0, nil, kerr
		}
		key, _ := keyTok.(string)
		if key != "entries" {
			var skip json.RawMessage
			if derr := dec.Decode(&skip); derr != nil {
				return 0, nil, derr
			}
			continue
		}
		if serr := scanAwaitingEntries(dec, &summary); serr != nil {
			return 0, nil, serr
		}
	}
	if err := expectJSONDelim(dec, '}'); err != nil {
		return 0, nil, fmt.Errorf("awaiting 侧文件未正常结束: %w", err)
	}
	if tok, err := dec.Token(); err == nil {
		return 0, nil, fmt.Errorf("awaiting 侧文件末尾存在多余 token %v", tok)
	} else if err != io.EOF {
		return 0, nil, err
	}
	sort.Strings(summary.Samples)
	return summary.Count, summary.Samples, nil
}

func expectJSONDelim(dec *json.Decoder, want json.Delim) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	d, ok := tok.(json.Delim)
	if !ok || d != want {
		return fmt.Errorf("期望 %q 实际 %v", want, tok)
	}
	return nil
}

func scanAwaitingEntries(dec *json.Decoder, summary *CachePendingSummary) error {
	if err := expectJSONDelim(dec, '['); err != nil {
		return fmt.Errorf("awaiting entries 不是数组: %w", err)
	}
	for dec.More() {
		var e awaitingSideEntry
		if err := dec.Decode(&e); err != nil {
			return err
		}
		if e.State != string(cache.StateAwaitingUpload) {
			continue
		}
		summary.Count++
		if len(summary.Samples) < 5 {
			summary.Samples = append(summary.Samples, e.Owner+"/"+e.Volume+"/"+e.Path)
		}
	}
	if err := expectJSONDelim(dec, ']'); err != nil {
		return fmt.Errorf("awaiting entries 数组未正常结束: %w", err)
	}
	return nil
}

// localUserVolumeRecord 是用户卷 store 记录的最小解析视图（仅识别管理员本地用户卷的外部 root）。
type localUserVolumeRecord struct {
	Type string `json:"type"`
	Root string `json:"root"`
}

// discoverDynamicLocalVolumeRoots 扫描 <storage_root>/<owner>/meta/volume/*.json 中
// type=local 的用户卷 root，将位于 storage_root 之外的本地卷根纳入物理 root 图；
// 位于 storage_root 内的根由 storage root 覆盖，不重复打包。
func discoverDynamicLocalVolumeRoots(cfg *config.Config) ([]RootSpec, []string) {
	storageRoot := canonicalRootPath(cfg.StorageRoot)
	if storageRoot == "" {
		return nil, nil
	}
	owners, err := os.ReadDir(storageRoot)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, []string{fmt.Sprintf("扫描动态本地用户卷失败（%s）: %v", storageRoot, err)}
	}
	var out []RootSpec
	var warnings []string
	for _, oe := range owners {
		if !oe.IsDir() || strings.HasPrefix(oe.Name(), ".") || oe.Name() == "__local_volumes" {
			continue
		}
		roots, warns := discoverOwnerLocalVolumeRoots(storageRoot, oe.Name())
		out = append(out, roots...)
		warnings = append(warnings, warns...)
	}
	return out, warnings
}

func metaExternalLocalVolumeWarnings(roots []RootSpec, storageRoot string) []string {
	var warnings []string
	for _, r := range roots {
		if _, ok := pathWithin(r.OriginalPath, storageRoot); ok {
			continue
		}
		warnings = append(warnings, fmt.Sprintf("meta profile 不包含动态本地用户卷 %s 的物理数据 root %q；恢复后该卷记录路径保持不变，需单独恢复/映射数据", r.ID, r.OriginalPath))
	}
	return warnings
}

func discoverOwnerLocalVolumeRoots(storageRoot, owner string) ([]RootSpec, []string) {
	volDir := filepath.Join(storageRoot, owner, "meta", "volume")
	entries, err := os.ReadDir(volDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, []string{fmt.Sprintf("扫描用户卷元数据目录失败（%s）: %v", volDir, err)}
	}
	var out []RootSpec
	var warnings []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		rec, warns := loadLocalUserVolumeRecord(filepath.Join(volDir, e.Name()))
		warnings = append(warnings, warns...)
		if rec == nil || strings.TrimSpace(rec.Type) != volume.TypeLocal || strings.TrimSpace(rec.Root) == "" {
			continue
		}
		name := strings.TrimSuffix(e.Name(), ".json")
		out = append(out, RootSpec{
			ID:           "user:" + owner + ":" + name,
			Kind:         RootVolume,
			OriginalPath: canonicalRootPath(rec.Root),
		})
	}
	return out, warnings
}

func loadLocalUserVolumeRecord(recPath string) (*localUserVolumeRecord, []string) {
	raw, err := os.ReadFile(recPath)
	if err != nil {
		return nil, []string{fmt.Sprintf("读取用户卷元数据失败（%s）: %v", recPath, err)}
	}
	var rec localUserVolumeRecord
	if jerr := json.Unmarshal(raw, &rec); jerr != nil {
		return nil, []string{fmt.Sprintf("解析用户卷元数据失败（%s）: %v", recPath, jerr)}
	}
	return &rec, nil
}
