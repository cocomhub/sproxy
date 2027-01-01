// state-write-exempt: 备份恢复的原始配置/卷记录/journal staging 写盘，不属 StateStore 状态存储。
// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/cocomhub/sproxy/internal/atomicfile"
	"github.com/cocomhub/sproxy/pkg/server/config"
	"gopkg.in/yaml.v3"
)

// rewriteRestoreConfig 重写配置中的 root 路径（yaml.Node 保留注释/未知字段），随后执行配置 schema 迁移与校验。
func rewriteRestoreConfig(raw []byte, plan *RestorePlan, keepUnknown bool) ([]byte, []string, map[string]string, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil, nil, fmt.Errorf("databackup: 归档配置为空")
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, nil, nil, fmt.Errorf("databackup: 解析归档配置失败: %w", err)
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, nil, nil, fmt.Errorf("databackup: 归档配置根不是映射")
	}
	root := doc.Content[0]
	mat, err := materializeOldConfigPaths(root, plan)
	if err != nil {
		return nil, nil, nil, err
	}
	warnings := rewriteConfigRootPaths(root, plan)
	var bindings map[string]string
	if plan != nil && plan.PortableConfig {
		pw, pb, perr := portableizeRestoreConfig(root, plan, mat)
		warnings = append(warnings, pw...)
		if perr != nil {
			return nil, warnings, nil, perr
		}
		bindings = pb
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if encErr := enc.Encode(&doc); encErr != nil {
		return nil, warnings, bindings, fmt.Errorf("databackup: 序列化恢复配置失败: %w", encErr)
	}
	if closeErr := enc.Close(); closeErr != nil {
		return nil, warnings, bindings, closeErr
	}
	migrateOpts := config.MigrateOptions{KeepUnknown: keepUnknown}
	if plan != nil && plan.PortableConfig {
		migrateOpts.PathVars = bindings
	}
	migrated, _, err := config.MigrateRawYAML(buf.Bytes(), migrateOpts)
	if err != nil {
		return nil, warnings, bindings, fmt.Errorf("databackup: 恢复配置校验/迁移失败: %w", err)
	}
	return migrated, warnings, bindings, nil
}

// materializeOldConfigPaths 在路径变量/base_dir 配置恢复时，先把白名单路径字段还原成旧绝对路径，
// 再交给既有 root 映射/重定位逻辑改写；同时移除已展开的 base_dir/path_vars，避免新环境缺变量启动失败。
type oldConfigPathMaterialize struct {
	originals   []pathNodeOriginal
	baseDirNode *yaml.Node
	baseDirRaw  string
}

type pathNodeOriginal struct {
	node  *yaml.Node
	raw   string
	label string
}

func materializeOldConfigPaths(root *yaml.Node, plan *RestorePlan) (*oldConfigPathMaterialize, error) {
	if plan == nil {
		return &oldConfigPathMaterialize{}, nil
	}
	hasPathContext := plan.Manifest.PathBaseDir != "" || len(plan.Manifest.PathVariables) > 0 || plan.PortableConfig
	if !hasPathContext {
		return &oldConfigPathMaterialize{}, nil
	}
	oldBase := plan.Manifest.PathBaseDir
	if oldBase == "" {
		oldBase = plan.Manifest.WorkDir
	}
	r := &oldConfigPathResolver{baseDir: oldBase, vars: plan.Manifest.PathVariables, flavor: planOldPathFlavor(plan)}
	if err := r.resolveAll(root); err != nil {
		return nil, err
	}
	mat := &oldConfigPathMaterialize{originals: r.originals}
	if n, ok := findYamlMapValue(root, "base_dir"); ok && n.Kind == yaml.ScalarNode {
		mat.baseDirNode = n
		mat.baseDirRaw = strings.TrimSpace(n.Value)
	}
	if !plan.PortableConfig {
		removeYAMLMapKey(root, "base_dir")
		removeYAMLMapKey(root, "path_vars")
	}
	return mat, nil
}

type oldConfigPathResolver struct {
	baseDir   string
	vars      map[string]string
	flavor    oldPathFlavor
	originals []pathNodeOriginal
}

func (r *oldConfigPathResolver) resolveNode(label string, n *yaml.Node) error {
	if n == nil || n.Kind != yaml.ScalarNode {
		return nil
	}
	raw := strings.TrimSpace(n.Value)
	if raw == "" {
		return nil
	}
	val, err := config.ResolvePathExpressionForOS(raw, r.baseDir, r.vars, r.flavor.goos())
	if err != nil {
		return fmt.Errorf("databackup: 解析旧配置路径 %s 失败: %w", label, err)
	}
	r.originals = append(r.originals, pathNodeOriginal{node: n, raw: raw, label: label})
	n.Value = val
	return nil
}

func (r *oldConfigPathResolver) resolveMapKeys(m *yaml.Node, prefix string, keys ...string) error {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for _, key := range keys {
		if n, ok := findYamlMapValue(m, key); ok {
			if err := r.resolveNode(prefix+"."+key, n); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *oldConfigPathResolver) resolveAll(root *yaml.Node) error {
	if err := r.resolveMapKeys(root, "", "storage_root", "repair_auto_backup_dir", "resolve_ffprobe_path"); err != nil {
		return err
	}
	nested := []struct {
		key  string
		keys []string
	}{
		{"logging", []string{"file"}},
		{"tls", []string{"cert_file", "key_file", "client_ca"}},
		{"credential_store", []string{"master_key_file"}},
		{"hub", []string{"persist_file", "dht_persist_file", "xfer_identity_file"}},
		{"state_store", []string{"dir"}},
		{"audit", []string{"archive_dir"}},
		{"archive", []string{"key_file"}},
		{"pikpak", []string{"binary_path", "install_dir", "download_dir", "secrets_dir"}},
	}
	for _, item := range nested {
		if m, ok := findYamlMapValue(root, item.key); ok {
			if err := r.resolveMapKeys(m, item.key, item.keys...); err != nil {
				return err
			}
		}
	}
	if err := r.resolveNestedMaps(root); err != nil {
		return err
	}
	if err := r.resolveVolumes(root); err != nil {
		return err
	}
	return r.resolveCachePools(root)
}

func (r *oldConfigPathResolver) resolveNestedMaps(root *yaml.Node) error {
	if err := r.resolveCredentialVaultPaths(root); err != nil {
		return err
	}
	return r.resolveHubFederationPaths(root)
}

func (r *oldConfigPathResolver) resolveCredentialVaultPaths(root *yaml.Node) error {
	cs, ok := findYamlMapValue(root, "credential_store")
	if !ok {
		return nil
	}
	vault, ok := findYamlMapValue(cs, "vault")
	if !ok {
		return nil
	}
	return r.resolveMapKeys(vault, "credential_store.vault", "token_file", "ca_file")
}

func (r *oldConfigPathResolver) resolveHubFederationPaths(root *yaml.Node) error {
	hub, ok := findYamlMapValue(root, "hub")
	if !ok {
		return nil
	}
	fed, ok := findYamlMapValue(hub, "federation")
	if !ok {
		return nil
	}
	if err := r.resolveMapKeys(fed, "hub.federation", "persist_file"); err != nil {
		return err
	}
	return r.resolveFederationPeerPaths(fed)
}

func (r *oldConfigPathResolver) resolveFederationPeerPaths(fed *yaml.Node) error {
	peers, pok := findYamlMapValue(fed, "peers")
	if !pok || peers.Kind != yaml.SequenceNode {
		return nil
	}
	for i, peer := range peers.Content {
		if err := r.resolveMapKeys(peer, fmt.Sprintf("hub.federation.peers[%d]", i), "ca_file"); err != nil {
			return err
		}
	}
	return nil
}

func (r *oldConfigPathResolver) resolveVolumes(root *yaml.Node) error {
	vols, ok := findYamlMapValue(root, "volumes")
	if !ok || vols.Kind != yaml.SequenceNode {
		return nil
	}
	for i, vc := range vols.Content {
		label := fmt.Sprintf("volumes[%d]", i)
		if err := r.resolveMapKeys(vc, label, "root"); err != nil {
			return err
		}
		extra, ok := findYamlMapValue(vc, "extra")
		if !ok || extra.Kind != yaml.MappingNode {
			continue
		}
		for _, key := range []string{"root", "local_root", "index_snapshot_path", "meta_cache_dir", "encrypt_key_file", "binary_path"} {
			if err := r.resolveMapKeys(extra, label+".extra", key); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *oldConfigPathResolver) resolveCachePools(root *yaml.Node) error {
	if err := r.resolveLocalVolumeRoots(root); err != nil {
		return err
	}
	pools, ok := findYamlMapValue(root, "cache_pools")
	if !ok || pools.Kind != yaml.SequenceNode {
		return nil
	}
	for i, pool := range pools.Content {
		if err := r.resolveCachePoolStorages(pool, i); err != nil {
			return err
		}
	}
	return nil
}

func (r *oldConfigPathResolver) resolveLocalVolumeRoots(root *yaml.Node) error {
	seq, ok := findYamlMapValue(root, "local_volume_roots")
	if !ok || seq.Kind != yaml.SequenceNode {
		return nil
	}
	for i, item := range seq.Content {
		if err := r.resolveNode(fmt.Sprintf("local_volume_roots[%d]", i), item); err != nil {
			return err
		}
	}
	return nil
}

func (r *oldConfigPathResolver) resolveCachePoolStorages(pool *yaml.Node, poolIdx int) error {
	storages, ok := findYamlMapValue(pool, "storages")
	if !ok || storages.Kind != yaml.SequenceNode {
		return nil
	}
	for j, st := range storages.Content {
		if err := r.resolveMapKeys(st, fmt.Sprintf("cache_pools[%d].storages[%d]", poolIdx, j), "path"); err != nil {
			return err
		}
	}
	return nil
}

type portableConfigContext struct {
	plan       *RestorePlan
	oldBase    string
	newBase    string
	oldBaseRes string
	flavor     oldPathFlavor
	bindings   map[string]string
	warnings   []string
}

func (c *portableConfigContext) bind(name, val string) bool {
	if existing, ok := c.bindings[name]; ok {
		return existing == val
	}
	c.bindings[name] = val
	return true
}

func portableizeRestoreConfig(root *yaml.Node, plan *RestorePlan, mat *oldConfigPathMaterialize) ([]string, map[string]string, error) {
	ctx := &portableConfigContext{
		plan: plan, oldBase: plan.Manifest.PathBaseDir,
		flavor: planOldPathFlavor(plan), bindings: map[string]string{}, oldBaseRes: plan.Manifest.WorkDir,
	}
	if strings.TrimSpace(plan.TargetBase) != "" {
		ctx.newBase = canonicalRootPath(plan.TargetBase)
	} else if ctx.oldBase != "" {
		derived, err := derivePortableNewBase(plan, ctx.oldBase)
		if err != nil {
			return nil, nil, err
		}
		ctx.newBase = derived
	}
	if ctx.oldBase != "" {
		ctx.oldBaseRes = ctx.oldBase
	}
	if ctx.newBase != "" {
		if err := preservePortableBaseDir(root, plan, mat, ctx.newBase, ctx.bind, &ctx.warnings); err != nil {
			return nil, nil, err
		}
	}
	for _, orig := range mat.originals {
		ctx.portableizeNode(orig)
	}
	sanitizePortablePathVars(root, ctx.bindings)
	return ctx.warnings, ctx.bindings, nil
}

// sanitizePortablePathVars 清理 portable 配置里机器相关的 path_vars 默认值：
// 已被 paths-out 绑定接管的变量与绝对路径默认值一律移除，避免把旧主机路径带入新配置。
func sanitizePortablePathVars(root *yaml.Node, bindings map[string]string) {
	n, ok := findYamlMapValue(root, "path_vars")
	if !ok || n.Kind != yaml.MappingNode {
		return
	}
	out := make([]*yaml.Node, 0, len(n.Content))
	for i := 0; i+1 < len(n.Content); i += 2 {
		key := strings.ToUpper(strings.TrimSpace(n.Content[i].Value))
		valNode := n.Content[i+1]
		raw := ""
		if valNode != nil && valNode.Kind == yaml.ScalarNode {
			raw = strings.TrimSpace(valNode.Value)
		}
		_, bound := bindings[key]
		if bound || isAbsolutePortablePathValue(raw) {
			continue
		}
		out = append(out, n.Content[i], valNode)
	}
	if len(out) == 0 {
		removeYAMLMapKey(root, "path_vars")
		return
	}
	n.Content = out
}

func isAbsolutePortablePathValue(raw string) bool {
	if raw == "" {
		return false
	}
	if filepath.IsAbs(raw) || strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, `\\`) {
		return true
	}
	return len(raw) >= 3 && ((raw[0] >= 'A' && raw[0] <= 'Z') || (raw[0] >= 'a' && raw[0] <= 'z')) &&
		raw[1] == ':' && (raw[2] == '\\' || raw[2] == '/')
}

func (c *portableConfigContext) portableizeNode(orig pathNodeOriginal) {
	if orig.node == nil || strings.TrimSpace(orig.node.Value) == "" {
		return
	}
	if strings.Contains(orig.raw, "${") {
		portableizeVarNode(orig, c.plan, c.oldBaseRes, c.flavor, c.newBase, c.bind, &c.warnings)
		return
	}
	if c.newBase != "" {
		portableizeRelativeNode(orig, c.newBase)
	}
}

func derivePortableNewBase(plan *RestorePlan, oldBase string) (string, error) {
	if strings.TrimSpace(plan.TargetBase) != "" {
		return canonicalRootPath(plan.TargetBase), nil
	}
	newStorage := restoreRootTarget(plan, "storage")
	if newStorage == "" {
		return "", errors.New("databackup: --portable-config 无法推导新 base_dir（缺少 storage 映射；请使用 --target-base 或提供 storage target-map）")
	}
	oldStorage := ""
	for _, r := range plan.Manifest.Roots {
		if r.ID == "storage" {
			oldStorage = r.OriginalPath
			break
		}
	}
	if oldStorage == "" {
		return "", errors.New("databackup: --portable-config 无法推导新 base_dir（manifest 缺少 storage root；请使用 --target-base）")
	}
	flavor := planOldPathFlavor(plan)
	rel, ok := oldRelWithin(oldStorage, oldBase, flavor)
	if !ok {
		return "", errors.New("databackup: --portable-config 旧 storage_root 不在旧 base_dir 下（请使用 --target-base 明确新 base_dir）")
	}
	if rel == "." {
		return canonicalRootPath(newStorage), nil
	}
	suffix := string(filepath.Separator) + filepath.FromSlash(rel)
	if !strings.HasSuffix(canonicalRootPath(newStorage), suffix) {
		return "", fmt.Errorf("databackup: --portable-config 无法从 storage 目标推导新 base_dir（目标需以 %s 结尾；或使用 --target-base）", suffix)
	}
	return filepath.Clean(strings.TrimSuffix(canonicalRootPath(newStorage), suffix)), nil
}

func preservePortableBaseDir(root *yaml.Node, plan *RestorePlan, mat *oldConfigPathMaterialize, newBase string, bind func(string, string) bool, warnings *[]string) error {
	_ = plan
	if mat.baseDirNode != nil {
		raw := mat.baseDirRaw
		if name, suffix, ok := parseSimpleVarExpr(raw); ok && suffix == "" {
			if !bind(name, newBase) {
				*warnings = append(*warnings, fmt.Sprintf("base_dir 变量 ${%s} 与其他字段映射冲突，已保留绝对路径 %q", name, newBase))
				mat.baseDirNode.Value = newBase
				return nil
			}
			mat.baseDirNode.Value = raw
			return nil
		}
		if !bind("BASE_DIR", newBase) {
			*warnings = append(*warnings, fmt.Sprintf("base_dir 无法保留模板（BASE_DIR 冲突），已写为绝对路径 %q", newBase))
			mat.baseDirNode.Value = newBase
			return nil
		}
		mat.baseDirNode.Value = "${BASE_DIR}"
		return nil
	}
	if !bind("BASE_DIR", newBase) {
		*warnings = append(*warnings, fmt.Sprintf("base_dir 无法写入模板（BASE_DIR 冲突），已写为绝对路径 %q", newBase))
		appendYAMLMapScalar(root, "base_dir", newBase)
		return nil
	}
	appendYAMLMapScalar(root, "base_dir", "${BASE_DIR}")
	return nil
}

func appendYAMLMapScalar(root *yaml.Node, key, val string) {
	root.Content = append(root.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: val},
	)
}

func portableVarFallback(orig pathNodeOriginal, newBase, reason string, warnings *[]string) {
	if newBase != "" {
		if rel, ok := portableRelPathInside(orig.node.Value, newBase); ok {
			orig.node.Value = rel
			*warnings = append(*warnings, fmt.Sprintf("portable-config: 路径字段 %s 表达式 %q 无法保留（%s），已改写为相对路径 %q", orig.label, orig.raw, reason, rel))
			return
		}
	}
	*warnings = append(*warnings, fmt.Sprintf("portable-config: 路径字段 %s 表达式 %q 无法保留（%s），已改写为绝对路径 %q", orig.label, orig.raw, reason, orig.node.Value))
}

func portableizeVarNode(orig pathNodeOriginal, plan *RestorePlan, oldBase string, flavor oldPathFlavor, newBase string, bind func(string, string) bool, warnings *[]string) {
	fallback := func(reason string) {
		portableVarFallback(orig, newBase, reason, warnings)
	}
	varName, suffix, ok := parseSimpleVarExpr(orig.raw)
	if !ok {
		fallback("仅支持单变量表达式")
		return
	}
	oldVarRaw, ok := plan.Manifest.PathVariables[varName]
	if !ok {
		fallback("旧变量值缺失")
		return
	}
	goos := flavor.goos()
	oldVarVal, err := config.ResolvePathExpressionForOS(oldVarRaw, "", plan.Manifest.PathVariables, goos)
	if err != nil {
		fallback("旧变量展开失败")
		return
	}
	oldAbs, err := config.ResolvePathExpressionForOS(orig.raw, oldBase, plan.Manifest.PathVariables, goos)
	if err != nil {
		fallback("旧表达式解析失败")
		return
	}
	suffixOld := suffix
	if flavor == oldPathWindows {
		suffixOld = strings.ReplaceAll(suffixOld, `\`, "/")
	}
	if suffixOld != "" && !strings.HasPrefix(suffixOld, "/") {
		fallback("后缀必须以路径分隔符开头")
		return
	}
	oldCombined := config.CleanPathForOS(oldVarVal+"/"+strings.TrimLeft(suffixOld, "/"), "", goos)
	if !oldPathSame(config.CleanPathForOS(oldAbs, "", goos), oldCombined, flavor) {
		fallback("旧路径与变量值不匹配")
		return
	}
	suffixNative := filepath.FromSlash(suffixOld)
	final := strings.TrimSpace(orig.node.Value)
	if !filepath.IsAbs(final) {
		fallback("映射结果不是绝对路径")
		return
	}
	newVar := final
	if suffixNative != "" {
		if !strings.HasSuffix(final, suffixNative) {
			fallback("新目标不再保留原后缀")
			return
		}
		newVar = strings.TrimSuffix(final, suffixNative)
		if newVar == "" {
			fallback("变量值推导为空")
			return
		}
	}
	if !bind(varName, newVar) {
		fallback("同一变量映射到不同目标")
		return
	}
	orig.node.Value = orig.raw
}

func portableRelPathInside(final, newBase string) (string, bool) {
	if !filepath.IsAbs(final) || strings.TrimSpace(newBase) == "" {
		return "", false
	}
	rel, err := filepath.Rel(newBase, final)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

func portableizeRelativeNode(orig pathNodeOriginal, newBase string) {
	final := strings.TrimSpace(orig.node.Value)
	if !filepath.IsAbs(final) {
		return
	}
	rel, err := filepath.Rel(newBase, final)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return
	}
	orig.node.Value = filepath.ToSlash(rel)
}

func parseSimpleVarExpr(raw string) (name, suffix string, ok bool) {
	if !strings.HasPrefix(raw, "${") {
		return "", "", false
	}
	end := strings.IndexByte(raw[2:], '}')
	if end < 0 {
		return "", "", false
	}
	name = raw[2 : 2+end]
	if !validPathVarName(name) {
		return "", "", false
	}
	suffix = raw[2+end+1:]
	if strings.Contains(suffix, "${") {
		return "", "", false
	}
	return name, suffix, true
}

func validPathVarName(name string) bool {
	if name == "" || name[0] < 'A' || name[0] > 'Z' {
		return false
	}
	for i := 1; i < len(name); i++ {
		c := name[i]
		if (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' {
			continue
		}
		return false
	}
	return true
}

func rewriteConfigRootPaths(root *yaml.Node, plan *RestorePlan) []string {
	var warnings []string
	rewriteStorageRootNode(root, plan)
	if n, ok := findYamlMapValue(root, "volumes"); ok {
		rewriteVolumesNode(n, plan, &warnings)
	}
	if n, ok := findYamlMapValue(root, "local_volume_roots"); ok {
		rewriteScalarSeqNode(n, plan)
	}
	if n, ok := findYamlMapValue(root, "cache_pools"); ok {
		rewriteCachePoolsNode(n, plan)
	}
	if n, ok := findYamlMapValue(root, "state_store"); ok {
		if dir, dok := findYamlMapValue(n, "dir"); dok && dir.Kind == yaml.ScalarNode {
			dir.Value = rewriteRestorePathValue(dir.Value, plan)
		}
	}
	rewriteRestoreLoggingFile(root, plan, &warnings)
	rewriteOwnedConfigPaths(root, plan, &warnings)
	rewriteRootContainedScalars(root, plan)
	rewriteExternalFileConfigPaths(root, plan)
	return warnings
}

// rewriteOwnedConfigPaths 处理独立于 root 映射、但仍有本地路径语义的配置字段：
// 在旧 root 内则跟随 root 映射；不在映射内的绝对路径重定位到恢复配置目录或明确告警，
// 避免恢复后的配置继续指向原部署路径（例如 18084 的 index_snapshot_path/meta_cache_dir）。
func rewriteOwnedConfigPaths(root *yaml.Node, plan *RestorePlan, warnings *[]string) {
	cfgDir := ""
	if plan != nil && strings.TrimSpace(plan.ConfigOut) != "" {
		cfgDir = filepath.Dir(filepath.Clean(plan.ConfigOut))
	}
	if pk, ok := findYamlMapValue(root, "pikpak"); ok && pk.Kind == yaml.MappingNode {
		rewriteOwnedPathValue(pk, "download_dir", plan, cfgDir, "pikpak-dl", "pikpak.download_dir", warnings)
		rewriteOwnedPathValue(pk, "secrets_dir", plan, cfgDir, "pikpak-secrets", "pikpak.secrets_dir", warnings)
		warnUnmappedExternalPath(pk, "binary_path", "pikpak.binary_path", plan, warnings)
		warnUnmappedExternalPath(pk, "install_dir", "pikpak.install_dir", plan, warnings)
	}
	rewriteOwnedPathValue(root, "repair_auto_backup_dir", plan, cfgDir, "repair-backup", "repair_auto_backup_dir", warnings)
	warnUnmappedExternalPath(root, "resolve_ffprobe_path", "resolve_ffprobe_path", plan, warnings)
}

func rewriteOwnedPathValue(m *yaml.Node, key string, plan *RestorePlan, cfgDir, fallbackDir, label string, warnings *[]string) {
	n, ok := findYamlMapValue(m, key)
	if !ok || n.Kind != yaml.ScalarNode {
		return
	}
	v := strings.TrimSpace(n.Value)
	if v == "" {
		return
	}
	if mapped, mappedOK := mapConfigPath(v, plan); mappedOK {
		n.Value = mapped
		return
	}
	if !isOldOrNewAbsPath(v, plan) {
		return
	}
	if cfgDir == "" {
		*warnings = append(*warnings, fmt.Sprintf("%s %q 不在恢复映射内且未指定配置输出目录，保留原路径", label, v))
		return
	}
	relocated := filepath.Join(cfgDir, fallbackDir)
	n.Value = relocated
	*warnings = append(*warnings, fmt.Sprintf("%s %q 不在恢复映射内，已重定位为 %q", label, v, relocated))
}

func warnUnmappedExternalPath(m *yaml.Node, key, label string, plan *RestorePlan, warnings *[]string) {
	n, ok := findYamlMapValue(m, key)
	if !ok || n.Kind != yaml.ScalarNode {
		return
	}
	v := strings.TrimSpace(n.Value)
	if v == "" || !isOldOrNewAbsPath(v, plan) {
		return
	}
	if _, mappedOK := mapConfigPath(v, plan); mappedOK {
		return
	}
	*warnings = append(*warnings, fmt.Sprintf("外部路径 %s（%s）未包含在归档中；恢复后请确认该路径在新环境存在或调整", label, v))
}

// rewriteRootContainedScalars 将配置中任意落在旧备份 root 内的路径值映射到新目标，
// 覆盖 volumes[].extra.index_snapshot_path/meta_cache_dir 等新增字段，避免恢复后继续读写旧部署目录。
func rewriteRootContainedScalars(node *yaml.Node, plan *RestorePlan) {
	if node == nil {
		return
	}
	switch node.Kind {
	case yaml.MappingNode:
		for i := 1; i < len(node.Content); i += 2 {
			rewriteRootContainedScalars(node.Content[i], plan)
		}
	case yaml.SequenceNode:
		for _, item := range node.Content {
			rewriteRootContainedScalars(item, plan)
		}
	case yaml.ScalarNode:
		val := strings.TrimSpace(node.Value)
		if val == "" || !isOldOrNewAbsPath(val, plan) {
			return
		}
		if mapped, ok := mapConfigPath(val, plan); ok {
			node.Value = mapped
		}
	}
}

func rewriteExternalFileConfigPaths(root *yaml.Node, plan *RestorePlan) {
	if len(plan.Manifest.ExternalFiles) == 0 {
		return
	}
	target := restoreRootTarget(plan, ExternalFilesRootID)
	if target == "" {
		return
	}
	mapping := make(map[string]string, len(plan.Manifest.ExternalFiles)*2)
	for _, spec := range plan.Manifest.ExternalFiles {
		dest := filepath.Join(target, filepath.FromSlash(spec.ArchivePath))
		for _, key := range externalPathKeys(spec.OriginalPath, plan) {
			mapping[key] = dest
		}
	}
	rewriteYAMLExternalValues(root, plan, mapping)
}

func rewriteYAMLExternalValues(node *yaml.Node, plan *RestorePlan, mapping map[string]string) {
	if node == nil {
		return
	}
	switch node.Kind {
	case yaml.MappingNode:
		for i := 1; i < len(node.Content); i += 2 {
			rewriteYAMLExternalValues(node.Content[i], plan, mapping)
		}
	case yaml.SequenceNode:
		for _, item := range node.Content {
			rewriteYAMLExternalValues(item, plan, mapping)
		}
	case yaml.ScalarNode:
		val := strings.TrimSpace(node.Value)
		if val == "" {
			return
		}
		for _, key := range externalPathKeys(oldConfigPath(val, plan), plan) {
			if newPath, ok := mapping[key]; ok {
				node.Value = newPath
				return
			}
		}
	}
}

func rewriteStorageRootNode(root *yaml.Node, plan *RestorePlan) {
	target := restoreRootTarget(plan, "storage")
	if target == "" {
		return
	}
	if n, ok := findYamlMapValue(root, "storage_root"); ok {
		n.Value = target
		return
	}
	root.Content = append(root.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "storage_root"},
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: target},
	)
}

func rewriteVolumesNode(seq *yaml.Node, plan *RestorePlan, warnings *[]string) {
	rewriteYAMLSequence(seq, func(item *yaml.Node) {
		if item.Kind != yaml.MappingNode {
			return
		}
		name := ""
		if nn, ok := findYamlMapValue(item, "name"); ok && nn.Kind == yaml.ScalarNode {
			name = nn.Value
		}
		if rn, ok := findYamlMapValue(item, "root"); ok {
			rn.Value = rewriteRestorePathValue(rn.Value, plan)
		}
		extra, ok := findYamlMapValue(item, "extra")
		if !ok || extra.Kind != yaml.MappingNode {
			return
		}
		if er, eok := findYamlMapValue(extra, "root"); eok && er.Kind == yaml.ScalarNode {
			er.Value = rewriteRestorePathValue(er.Value, plan)
		}
		rewriteRestoreLocalRoot(extra, name, plan, warnings)
	})
}

func rewriteRestoreLocalRoot(extra *yaml.Node, volumeName string, plan *RestorePlan, warnings *[]string) {
	localRoot, ok := findYamlMapValue(extra, "local_root")
	if !ok || localRoot.Kind != yaml.ScalarNode {
		return
	}
	oldPath := strings.TrimSpace(localRoot.Value)
	if oldPath == "" {
		return
	}
	if mapped, mappedOK := mapConfigPath(oldPath, plan); mappedOK {
		localRoot.Value = mapped
		return
	}
	if !isOldOrNewAbsPath(oldPath, plan) {
		return
	}
	removeYAMLMapKey(extra, "local_root")
	*warnings = append(*warnings, fmt.Sprintf("卷 %q 的 extra.local_root %q 不在恢复映射内，已移除（将使用后端默认临时目录）", volumeName, oldPath))
}

func removeYAMLMapKey(m *yaml.Node, key string) {
	if m == nil || m.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			m.Content = append(m.Content[:i], m.Content[i+2:]...)
			return
		}
	}
}

func rewriteRestoreLoggingFile(root *yaml.Node, plan *RestorePlan, warnings *[]string) {
	logging, ok := findYamlMapValue(root, "logging")
	if !ok || logging.Kind != yaml.MappingNode {
		return
	}
	fileNode, ok := findYamlMapValue(logging, "file")
	if !ok || fileNode.Kind != yaml.ScalarNode {
		return
	}
	oldPath := strings.TrimSpace(fileNode.Value)
	if oldPath == "" {
		return
	}
	if mapped, mappedOK := mapConfigPath(oldPath, plan); mappedOK {
		fileNode.Value = mapped
		return
	}
	if !isOldOrNewAbsPath(oldPath, plan) || plan.ConfigOut == "" {
		return
	}
	newPath := relocatedLogPath(plan, oldPath)
	*warnings = append(*warnings, fmt.Sprintf("logging.file %q 不在恢复映射内，已重定位为 %q", oldPath, newPath))
	fileNode.Value = newPath
}

func relocatedLogPath(plan *RestorePlan, oldPath string) string {
	baseDir := filepath.Dir(plan.ConfigOut)
	baseName := filepath.Base(oldPath)
	for i := range 1000 {
		sub := "logs"
		if i > 0 {
			sub = fmt.Sprintf("logs-%d", i)
		}
		cand := filepath.Join(baseDir, sub, baseName)
		if !pathInAnyRestoreTarget(plan, cand) {
			return cand
		}
	}
	return filepath.Join(filepath.Dir(plan.ConfigOut), "logs", baseName)
}

func pathInAnyRestoreTarget(plan *RestorePlan, candidate string) bool {
	cand := canonicalRootPath(candidate)
	for _, r := range plan.Roots {
		if r.Target == "" {
			continue
		}
		if _, ok := pathWithin(cand, r.Target); ok {
			return true
		}
	}
	return false
}

func mapConfigPath(v string, plan *RestorePlan) (string, bool) {
	trim := strings.TrimSpace(v)
	oldPath := oldConfigPath(trim, plan)
	return plan.MapOldPath(oldPath)
}

func rewriteScalarSeqNode(seq *yaml.Node, plan *RestorePlan) {
	rewriteYAMLSequence(seq, func(item *yaml.Node) {
		if item.Kind == yaml.ScalarNode {
			item.Value = rewriteRestorePathValue(item.Value, plan)
		}
	})
}

func rewriteCachePoolsNode(seq *yaml.Node, plan *RestorePlan) {
	rewriteYAMLSequence(seq, func(pool *yaml.Node) {
		if pool.Kind != yaml.MappingNode {
			return
		}
		st, ok := findYamlMapValue(pool, "storages")
		if !ok {
			return
		}
		rewriteYAMLSequence(st, func(item *yaml.Node) {
			if item.Kind != yaml.MappingNode {
				return
			}
			if pn, ok := findYamlMapValue(item, "path"); ok {
				pn.Value = rewriteRestorePathValue(pn.Value, plan)
			}
		})
	})
}

func restoreRootTarget(plan *RestorePlan, rootID string) string {
	if plan == nil {
		return ""
	}
	for _, r := range plan.Roots {
		if r.RootID == rootID {
			return r.Target
		}
	}
	return ""
}

func rewriteRestorePathValue(v string, plan *RestorePlan) string {
	trim := strings.TrimSpace(v)
	if trim == "" || trim == config.DefaultStorageRoot {
		if t := restoreRootTarget(plan, "storage"); t != "" {
			return t
		}
	}
	if mapped, ok := mapConfigPath(trim, plan); ok {
		return mapped
	}
	return v
}

func oldConfigPath(v string, plan *RestorePlan) string {
	if v == "" {
		return ""
	}
	flavor := planOldPathFlavor(plan)
	if isOldOrNewAbsPath(v, plan) {
		return oldCanonicalPath(v, "", flavor)
	}
	if plan != nil && plan.Manifest.WorkDir != "" {
		return oldCanonicalPath(v, plan.Manifest.WorkDir, flavor)
	}
	return oldCanonicalPath(v, "", flavor)
}

func findYamlMapValue(m *yaml.Node, key string) (*yaml.Node, bool) {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil, false
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1], true
		}
	}
	return nil, false
}

func rewriteYAMLSequence(seq *yaml.Node, fn func(*yaml.Node)) {
	if seq == nil || seq.Kind != yaml.SequenceNode {
		return
	}
	for _, item := range seq.Content {
		fn(item)
	}
}

// rewriteStagedVolumeRecords 重写 staging 中用户卷记录 JSON 的 root 与 extra 路径字段（保留 extra_enc/未知字段）。
func rewriteStagedVolumeRecords(stagingRoots []string, plan *RestorePlan) (int, []string, error) {
	total := 0
	var warnings []string
	for _, staging := range stagingRoots {
		n, ws, err := rewriteVolumeRecordsUnderStaging(staging, plan)
		if err != nil {
			return total, warnings, err
		}
		total += n
		warnings = append(warnings, ws...)
	}
	return total, warnings, nil
}

func rewriteVolumeRecordsUnderStaging(staging string, plan *RestorePlan) (int, []string, error) {
	owners, err := os.ReadDir(staging)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil, nil
		}
		return 0, nil, err
	}
	total := 0
	var warnings []string
	for _, owner := range owners {
		if !owner.IsDir() {
			continue
		}
		n, ws, oerr := rewriteOwnerVolumeRecords(filepath.Join(staging, owner.Name(), "meta", "volume"), plan)
		if oerr != nil {
			return total, warnings, oerr
		}
		total += n
		warnings = append(warnings, ws...)
	}
	return total, warnings, nil
}

func rewriteOwnerVolumeRecords(dir string, plan *RestorePlan) (int, []string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil, nil
		}
		return 0, nil, fmt.Errorf("databackup: 读取用户卷记录目录 %q 失败: %w", dir, err)
	}
	count := 0
	var warnings []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		changed, ws, rerr := rewriteVolumeRecordJSON(filepath.Join(dir, e.Name()), plan)
		if rerr != nil {
			return count, warnings, rerr
		}
		if changed {
			count++
		}
		warnings = append(warnings, ws...)
	}
	return count, warnings, nil
}

func rewriteVolumeRecordJSON(path string, plan *RestorePlan) (bool, []string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return false, nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var obj map[string]any
	if uerr := dec.Decode(&obj); uerr != nil {
		return false, nil, fmt.Errorf("databackup: 解析用户卷记录 %q 失败: %w", path, uerr)
	}
	changed := false
	var warnings []string
	if rawRoot, ok := obj["root"]; ok {
		oldRoot, ok := rawRoot.(string)
		if !ok {
			return false, warnings, fmt.Errorf("databackup: 用户卷记录 %q 的 root 不是字符串", path)
		}
		if newRoot, mapped := plan.MapOldPath(oldRoot); mapped && newRoot != oldRoot {
			obj["root"] = newRoot
			changed = true
		}
	}
	if extra, ok := obj["extra"].(map[string]any); ok {
		if rewriteVolumeExtraMap(extra, filepath.Base(path), plan, &warnings) {
			changed = true
		}
	}
	if !changed {
		return false, warnings, nil
	}
	out, err := json.MarshalIndent(obj, "", "  ")
	if err != nil {
		return false, warnings, err
	}
	if err := atomicfile.WriteFile(path, out, 0o600); err != nil {
		return false, warnings, fmt.Errorf("databackup: 写回用户卷记录 %q 失败: %w", path, err)
	}
	return true, warnings, nil
}

func rewriteVolumeExtraMap(m map[string]any, recordName string, plan *RestorePlan, warnings *[]string) bool {
	changed := false
	for k, v := range m {
		if rewriteVolumeExtraValue(k, v, m, recordName, plan, warnings) {
			changed = true
		}
	}
	return changed
}

func rewriteVolumeExtraValue(k string, v any, parent map[string]any, recordName string, plan *RestorePlan, warnings *[]string) bool {
	switch tv := v.(type) {
	case string:
		return rewriteVolumeExtraString(k, tv, parent, recordName, plan, warnings)
	case map[string]any:
		return rewriteVolumeExtraMap(tv, recordName, plan, warnings)
	case []any:
		changed := false
		for _, item := range tv {
			if im, ok := item.(map[string]any); ok && rewriteVolumeExtraMap(im, recordName, plan, warnings) {
				changed = true
			}
		}
		return changed
	default:
		return false
	}
}

func rewriteVolumeExtraString(k, value string, parent map[string]any, recordName string, plan *RestorePlan, warnings *[]string) bool {
	if value == "" {
		return false
	}
	absPath := isOldOrNewAbsPath(value, plan)
	if absPath {
		if mapped, ok := mapConfigPath(value, plan); ok && mapped != value {
			parent[k] = mapped
			return true
		}
	}
	if k == "local_root" && absPath {
		delete(parent, k)
		*warnings = append(*warnings, fmt.Sprintf("用户卷记录 %s 的 extra.local_root %q 不在恢复映射内，已移除（将使用后端默认本地目录）", recordName, value))
		return true
	}
	return false
}

// rewriteStagedUIPools 重写动态 UI 缓存池声明文件（storage/meta/cache-pools.ui.yaml）中的本地盘路径。
func rewriteStagedUIPools(stagingRoots []string, plan *RestorePlan) ([]string, error) {
	var warnings []string
	for _, staging := range stagingRoots {
		ws, err := rewriteOneStagedUIPools(filepath.Join(staging, "meta", "cache-pools.ui.yaml"), plan)
		warnings = append(warnings, ws...)
		if err != nil {
			return warnings, err
		}
	}
	return warnings, nil
}

func rewriteOneStagedUIPools(p string, plan *RestorePlan) ([]string, error) {
	data, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var doc yaml.Node
	if uerr := yaml.Unmarshal(data, &doc); uerr != nil {
		return nil, fmt.Errorf("databackup: 解析动态缓存池文件 %q 失败: %w", p, uerr)
	}
	root := &doc
	if len(doc.Content) > 0 {
		root = doc.Content[0]
	}
	var warnings []string
	if !rewriteUIPoolsNode(root, plan, &warnings) {
		return warnings, nil
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if encErr := enc.Encode(&doc); encErr != nil {
		_ = enc.Close()
		return warnings, encErr
	}
	if closeErr := enc.Close(); closeErr != nil {
		return warnings, closeErr
	}
	if werr := atomicfile.WriteFile(p, buf.Bytes(), 0o600); werr != nil {
		return warnings, fmt.Errorf("databackup: 写回动态缓存池文件 %q 失败: %w", p, werr)
	}
	return warnings, nil
}

func rewriteUIPoolsNode(root *yaml.Node, plan *RestorePlan, warnings *[]string) bool {
	pools, ok := findYamlMapValue(root, "pools")
	if !ok || pools.Kind != yaml.SequenceNode {
		return false
	}
	changed := false
	for _, pool := range pools.Content {
		if rewriteUIPoolNode(pool, plan, warnings) {
			changed = true
		}
	}
	return changed
}

func rewriteUIPoolNode(pool *yaml.Node, plan *RestorePlan, warnings *[]string) bool {
	if pool.Kind != yaml.MappingNode {
		return false
	}
	poolName := "pool"
	if nn, ok := findYamlMapValue(pool, "name"); ok && nn.Kind == yaml.ScalarNode && strings.TrimSpace(nn.Value) != "" {
		poolName = strings.TrimSpace(nn.Value)
	}
	storages, ok := findYamlMapValue(pool, "storages")
	if !ok || storages.Kind != yaml.SequenceNode {
		return false
	}
	changed := false
	for idx, st := range storages.Content {
		if rewriteUIPoolStoragePath(st, plan, poolName, idx, warnings) {
			changed = true
		}
	}
	return changed
}

func rewriteUIPoolStoragePath(st *yaml.Node, plan *RestorePlan, poolName string, idx int, warnings *[]string) bool {
	pathNode := findYAMLStoragePath(st)
	if pathNode == nil {
		return false
	}
	oldPath := strings.TrimSpace(pathNode.Value)
	if mapped, mappedOK := mapConfigPath(oldPath, plan); mappedOK {
		if mapped == oldPath {
			return false
		}
		pathNode.Value = mapped
		return true
	}
	if oldPath == "" || !isOldOrNewAbsPath(oldPath, plan) {
		return false
	}
	relocated, warn := relocateUIPoolPath(plan, oldPath, poolName, idx)
	if relocated == oldPath {
		return false
	}
	pathNode.Value = relocated
	if warn != "" {
		*warnings = append(*warnings, warn)
	}
	return true
}

func findYAMLStoragePath(st *yaml.Node) *yaml.Node {
	if st == nil || st.Kind != yaml.MappingNode {
		return nil
	}
	pathNode, ok := findYamlMapValue(st, "path")
	if !ok || pathNode.Kind != yaml.ScalarNode {
		return nil
	}
	return pathNode
}

func relocateUIPoolPath(plan *RestorePlan, oldPath, poolName string, idx int) (string, string) {
	if plan == nil || strings.TrimSpace(plan.ConfigOut) == "" {
		return oldPath, fmt.Sprintf("动态缓存池 %s 盘路径 %q 不在恢复映射内且未指定配置输出目录，保留原路径", poolName, oldPath)
	}
	cfgDir := filepath.Dir(filepath.Clean(plan.ConfigOut))
	relocated := filepath.Join(cfgDir, "cache-pools", fmt.Sprintf("%s-%d", safeRootID(poolName), idx))
	return relocated, fmt.Sprintf("动态缓存池 %s 盘路径 %q 不在恢复映射内，已重定位为 %q", poolName, oldPath, relocated)
}
