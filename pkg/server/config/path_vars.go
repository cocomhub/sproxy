// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"bytes"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	pathEnvPrefix       = "SPROXY_PATH_"
	pathFileEnv         = "SPROXY_PATHS_FILE"
	defaultPathsYAML    = "sproxy.paths.yaml"
	defaultPathsYML     = "sproxy.paths.yml"
	defaultPathsEnvFile = "sproxy.paths.env"
	maxPathVarDepth     = 16
)

var pathVarNameRE = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// PathLoadOptions 是路径变量/锚点解析的显式输入（不依赖进程全局状态）。
type PathLoadOptions struct {
	ConfigDir    string            // 配置文件目录；用于自动发现默认 paths 文件与相对 base_dir 解析
	PathVarsFile string            // 显式路径变量文件；空则使用 SPROXY_PATHS_FILE / 自动发现
	Vars         map[string]string // 最高优先级变量（如 CLI 注入）
}

// expandPathString 展开 ${VAR}；$$ 为字面 $；未定义变量/环/depth 超限 fail-closed。
func expandPathString(raw string, vars map[string]string, stack map[string]bool, depth int) (string, error) {
	if depth > maxPathVarDepth {
		return "", fmt.Errorf("路径变量展开超过最大深度 %d", maxPathVarDepth)
	}
	var b strings.Builder
	for i := 0; i < len(raw); {
		if raw[i] != '$' || i+1 >= len(raw) {
			b.WriteByte(raw[i])
			i++
			continue
		}
		switch raw[i+1] {
		case '$':
			b.WriteByte('$')
			i += 2
		case '{':
			val, next, err := expandPathPlaceholder(raw, i, vars, stack, depth)
			if err != nil {
				return "", err
			}
			b.WriteString(val)
			i = next
		default:
			b.WriteByte(raw[i])
			i++
		}
	}
	return b.String(), nil
}

func expandPathPlaceholder(raw string, start int, vars map[string]string, stack map[string]bool, depth int) (string, int, error) {
	end := strings.IndexByte(raw[start+2:], '}')
	if end < 0 {
		return "", 0, fmt.Errorf("未闭合的路径变量占位符: %q", raw)
	}
	name := raw[start+2 : start+2+end]
	if !pathVarNameRE.MatchString(name) {
		return "", 0, fmt.Errorf("非法路径变量名 %q", name)
	}
	if stack[name] {
		return "", 0, fmt.Errorf("路径变量循环引用: %s", name)
	}
	val, ok := vars[name]
	if !ok {
		return "", 0, fmt.Errorf("未定义的路径变量 ${%s}", name)
	}
	stack[name] = true
	expanded, err := expandPathString(val, vars, stack, depth+1)
	delete(stack, name)
	if err != nil {
		return "", 0, err
	}
	return expanded, start + 2 + end + 1, nil
}

func validatePathVarName(name string) error {
	if !pathVarNameRE.MatchString(name) {
		return fmt.Errorf("非法路径变量名 %q（要求 [A-Z][A-Z0-9_]*）", name)
	}
	return nil
}

// resolveConfigPaths 在 SetDefaults 之后、Validate 之前解析 base_dir 与白名单路径字段。
// 未配置 base_dir/变量时保持旧相对路径语义不变。
func resolveConfigPaths(c *Config, opts PathLoadOptions) error {
	vars, err := collectPathVars(c, opts)
	if err != nil {
		return err
	}
	usedVars := false
	baseDir, err := resolveBaseDir(c.BaseDir, vars, opts)
	if err != nil {
		return err
	}
	c.BaseDir = baseDir
	if err := resolveAllConfigPathFields(c, vars, baseDir, &usedVars); err != nil {
		return err
	}
	if usedVars {
		c.resolvedPathVars = cloneStringMap(vars)
	} else {
		c.resolvedPathVars = nil
	}
	return nil
}

func collectPathVars(c *Config, opts PathLoadOptions) (map[string]string, error) {
	vars, err := normalizeConfigPathVars(c.PathVars)
	if err != nil {
		return nil, err
	}
	if err := loadPathVarsFile(vars, opts); err != nil {
		return nil, err
	}
	if err := applyEnvPathVars(vars); err != nil {
		return nil, err
	}
	for name, val := range opts.Vars {
		if err := validatePathVarName(name); err != nil {
			return nil, fmt.Errorf("--path-var: %w", err)
		}
		vars[name] = val
	}
	return vars, nil
}

func normalizeConfigPathVars(pathVars map[string]string) (map[string]string, error) {
	vars := map[string]string{}
	rawNames := map[string]string{}
	for name, val := range pathVars {
		norm := strings.ToUpper(strings.TrimSpace(name))
		if err := validatePathVarName(norm); err != nil {
			return nil, fmt.Errorf("path_vars: %w", err)
		}
		if prev, ok := rawNames[norm]; ok && prev != name {
			return nil, fmt.Errorf("path_vars: 变量 %s 与 %s 归一后冲突", prev, name)
		}
		rawNames[norm] = name
		vars[norm] = val
	}
	return vars, nil
}

func resolveBaseDir(rawBase string, vars map[string]string, opts PathLoadOptions) (string, error) {
	baseRaw := strings.TrimSpace(rawBase)
	if baseRaw == "" {
		baseRaw = vars["BASE_DIR"]
	}
	if baseRaw == "" {
		return "", nil
	}
	expanded, err := expandPathString(baseRaw, vars, map[string]bool{}, 0)
	if err != nil {
		return "", fmt.Errorf("base_dir: %w", err)
	}
	expanded = strings.TrimSpace(expanded)
	if expanded == "" {
		return "", nil
	}
	if filepath.IsAbs(expanded) {
		return filepath.Clean(expanded), nil
	}
	if opts.ConfigDir != "" && opts.ConfigDir != "." {
		expanded = filepath.Join(opts.ConfigDir, expanded)
	}
	abs, err := filepath.Abs(expanded)
	if err != nil {
		return "", fmt.Errorf("解析 base_dir 失败: %w", err)
	}
	return filepath.Clean(abs), nil
}

func loadPathVarsFile(vars map[string]string, opts PathLoadOptions) error {
	file, explicit, err := findPathVarsFile(opts)
	if err != nil || file == "" {
		return err
	}
	data, err := os.ReadFile(file)
	if err != nil {
		if !explicit && os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("读取路径变量文件 %q 失败: %w", file, err)
	}
	loaded, err := parsePathVarsFile(file, data)
	if err != nil {
		return err
	}
	maps.Copy(vars, loaded)
	return nil
}

func findPathVarsFile(opts PathLoadOptions) (string, bool, error) {
	file := strings.TrimSpace(opts.PathVarsFile)
	explicit := file != ""
	if file == "" {
		if envFile := strings.TrimSpace(os.Getenv(pathFileEnv)); envFile != "" {
			return envFile, true, nil
		}
	}
	if file != "" {
		return file, explicit, nil
	}
	if strings.TrimSpace(opts.ConfigDir) == "" {
		return "", false, nil
	}
	var found []string
	for _, name := range []string{defaultPathsYAML, defaultPathsYML, defaultPathsEnvFile} {
		p := filepath.Join(opts.ConfigDir, name)
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			found = append(found, p)
		}
	}
	if len(found) > 1 {
		return "", false, fmt.Errorf("配置目录存在多个路径变量文件（请仅保留一个或设置 %s）: %s", pathFileEnv, strings.Join(found, ", "))
	}
	if len(found) == 1 {
		return found[0], false, nil
	}
	return "", false, nil
}

func parsePathVarsFile(path string, data []byte) (map[string]string, error) {
	ext := strings.ToLower(filepath.Ext(path))
	if ext == ".yaml" || ext == ".yml" {
		return parsePathVarsYAML(data)
	}
	return parsePathVarsDotEnv(data)
}

func parsePathVarsYAML(data []byte) (map[string]string, error) {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	if len(bytes.TrimSpace(data)) == 0 {
		return map[string]string{}, nil
	}
	var doc struct {
		Variables map[string]string `yaml:"variables"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("解析路径变量 YAML 失败: %w", err)
	}
	if doc.Variables == nil {
		return map[string]string{}, nil
	}
	return validatePathVarMap(doc.Variables, "YAML")
}

func parsePathVarsDotEnv(data []byte) (map[string]string, error) {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	out := map[string]string{}
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	for idx, line := range lines {
		key, val, skip, err := parseDotEnvLine(line, idx+1)
		if err != nil {
			return nil, err
		}
		if !skip {
			out[key] = val
		}
	}
	return out, nil
}

func parseDotEnvLine(line string, lineNo int) (key, val string, skip bool, err error) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return "", "", true, nil
	}
	if after, ok := strings.CutPrefix(trimmed, "export "); ok {
		trimmed = strings.TrimSpace(after)
	}
	k, v, ok := strings.Cut(trimmed, "=")
	if !ok {
		return "", "", false, fmt.Errorf("路径变量文件第 %d 行格式非法（需要 KEY=VALUE）", lineNo)
	}
	k = strings.TrimSpace(k)
	if verr := validatePathVarName(k); verr != nil {
		return "", "", false, fmt.Errorf("路径变量文件第 %d 行: %w", lineNo, verr)
	}
	v = strings.TrimSpace(v)
	if len(v) >= 2 && ((v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'')) {
		v = v[1 : len(v)-1]
	}
	return k, v, false, nil
}

func validatePathVarMap(m map[string]string, source string) (map[string]string, error) {
	for k := range m {
		if err := validatePathVarName(k); err != nil {
			return nil, fmt.Errorf("%s 路径变量: %w", source, err)
		}
	}
	return m, nil
}

func applyEnvPathVars(vars map[string]string) error {
	for _, item := range os.Environ() {
		k, v, ok := strings.Cut(item, "=")
		if !ok || !strings.HasPrefix(k, pathEnvPrefix) {
			continue
		}
		name := strings.TrimPrefix(k, pathEnvPrefix)
		if name == "" {
			continue
		}
		if err := validatePathVarName(name); err != nil {
			continue // 非变量命名环境的无关 SPROXY_PATH_* 不报错
		}
		vars[name] = v
	}
	return nil
}

func resolvePathField(raw, field string, vars map[string]string, baseDir string) (string, error) {
	if raw == "" {
		return "", nil
	}
	expanded, err := expandPathString(raw, vars, map[string]bool{}, 0)
	if err != nil {
		return "", fmt.Errorf("路径字段 %s: %w", field, err)
	}
	changed := expanded != raw
	if baseDir != "" && !filepath.IsAbs(expanded) {
		expanded = filepath.Join(baseDir, expanded)
		changed = true
	}
	if changed {
		expanded = filepath.Clean(expanded)
	}
	return expanded, nil
}

func resolveAllConfigPathFields(c *Config, vars map[string]string, baseDir string, usedVars *bool) error {
	if err := resolveCorePathFields(c, vars, baseDir, usedVars); err != nil {
		return err
	}
	if err := resolvePeerPathFields(c, vars, baseDir, usedVars); err != nil {
		return err
	}
	if err := resolveVolumePathFields(c, vars, baseDir, usedVars); err != nil {
		return err
	}
	return resolveCachePoolPathFields(c, vars, baseDir, usedVars)
}

func resolveTrackedPathField(raw, field string, vars map[string]string, baseDir string, usedVars *bool) (string, error) {
	if usedVars != nil && strings.Contains(raw, "${") {
		*usedVars = true
	}
	return resolvePathField(raw, field, vars, baseDir)
}

type configPathField struct {
	name string
	ptr  *string
}

func coreConfigPathFields(c *Config) []configPathField {
	return []configPathField{
		{"storage_root", &c.StorageRoot},
		{"logging.file", &c.Logging.File},
		{"tls.cert_file", &c.TLS.CertFile},
		{"tls.key_file", &c.TLS.KeyFile},
		{"tls.client_ca", &c.TLS.ClientCA},
		{"credential_store.master_key_file", &c.CredentialStore.MasterKeyFile},
		{"credential_store.vault.token_file", &c.CredentialStore.Vault.TokenFile},
		{"credential_store.vault.ca_file", &c.CredentialStore.Vault.CAFile},
		{"hub.persist_file", &c.Hub.PersistFile},
		{"hub.dht_persist_file", &c.Hub.DHTPersistFile},
		{"hub.xfer_identity_file", &c.Hub.XferIdentityFile},
		{"hub.federation.persist_file", &c.Hub.Federation.PersistFile},
		{"state_store.dir", &c.StateStore.Dir},
		{"audit.archive_dir", &c.Audit.ArchiveDir},
		{"archive.key_file", &c.Archive.KeyFile},
		{"pikpak.binary_path", &c.Pikpak.BinaryPath},
		{"pikpak.install_dir", &c.Pikpak.InstallDir},
		{"pikpak.download_dir", &c.Pikpak.DownloadDir},
		{"pikpak.secrets_dir", &c.Pikpak.SecretsDir},
		{"repair_auto_backup_dir", &c.RepairAutoBackupDir},
		{"resolve_ffprobe_path", &c.ResolveFFProbePath},
	}
}

func resolveCorePathFields(c *Config, vars map[string]string, baseDir string, usedVars *bool) error {
	for _, f := range coreConfigPathFields(c) {
		val, err := resolveTrackedPathField(*f.ptr, f.name, vars, baseDir, usedVars)
		if err != nil {
			return err
		}
		*f.ptr = val
	}
	return nil
}

func resolvePeerPathFields(c *Config, vars map[string]string, baseDir string, usedVars *bool) error {
	for i := range c.Hub.Federation.Peers {
		name := fmt.Sprintf("hub.federation.peers[%d].ca_file", i)
		val, err := resolveTrackedPathField(c.Hub.Federation.Peers[i].CAFile, name, vars, baseDir, usedVars)
		if err != nil {
			return err
		}
		c.Hub.Federation.Peers[i].CAFile = val
	}
	return nil
}

func resolveVolumePathFields(c *Config, vars map[string]string, baseDir string, usedVars *bool) error {
	for i := range c.Volumes {
		vc := &c.Volumes[i]
		val, err := resolveTrackedPathField(vc.Root, fmt.Sprintf("volumes[%d].root", i), vars, baseDir, usedVars)
		if err != nil {
			return err
		}
		vc.Root = val
		if err := resolveVolumeExtraPaths(vc, i, vars, baseDir, usedVars); err != nil {
			return err
		}
	}
	return nil
}

func resolveVolumeExtraPaths(vc *VolumeConfig, idx int, vars map[string]string, baseDir string, usedVars *bool) error {
	if vc.Extra == nil {
		return nil
	}
	keys := make([]string, 0, len(vc.Extra))
	for k := range vc.Extra {
		if isResolvableVolumeExtraPathKey(k) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		raw, ok := vc.Extra[k].(string)
		if !ok {
			continue
		}
		expanded, err := resolveTrackedPathField(raw, fmt.Sprintf("volumes[%d].extra.%s", idx, k), vars, baseDir, usedVars)
		if err != nil {
			return err
		}
		vc.Extra[k] = expanded
	}
	return nil
}

func resolveCachePoolPathFields(c *Config, vars map[string]string, baseDir string, usedVars *bool) error {
	for pi := range c.CachePools {
		for si := range c.CachePools[pi].Storages {
			name := fmt.Sprintf("cache_pools[%d].storages[%d].path", pi, si)
			val, err := resolveTrackedPathField(c.CachePools[pi].Storages[si].Path, name, vars, baseDir, usedVars)
			if err != nil {
				return err
			}
			c.CachePools[pi].Storages[si].Path = val
		}
	}
	return nil
}

// validatePathTemplateSyntax 只校验路径表达式语法（${NAME} 名称与闭合、$$ 转义），
// 不要求变量有定义；用于 config migrate 等不依赖本机 variables 文件的场景。
func validatePathTemplateSyntax(raw string) error {
	for i := 0; i < len(raw); {
		if raw[i] != '$' || i+1 >= len(raw) {
			i++
			continue
		}
		switch raw[i+1] {
		case '$':
			i += 2
		case '{':
			end := strings.IndexByte(raw[i+2:], '}')
			if end < 0 {
				return fmt.Errorf("未闭合的路径变量占位符: %q", raw)
			}
			name := raw[i+2 : i+2+end]
			if !pathVarNameRE.MatchString(name) {
				return fmt.Errorf("非法路径变量名 %q", name)
			}
			i = i + 2 + end + 1
		default:
			i++
		}
	}
	return nil
}

func validatePathTemplateField(raw, label string) error {
	if raw == "" {
		return nil
	}
	if err := validatePathTemplateSyntax(raw); err != nil {
		return fmt.Errorf("路径字段 %s: %w", label, err)
	}
	return nil
}

// validateConfigPathTemplateSyntax 在不解析变量值的前提下校验所有白名单路径字段的占位符语法。
func validateConfigPathTemplateSyntax(c *Config) error {
	if err := validatePathTemplateField(c.BaseDir, "base_dir"); err != nil {
		return err
	}
	if err := validatePathVarsTemplateSyntax(c.PathVars); err != nil {
		return err
	}
	for _, f := range coreConfigPathFields(c) {
		if err := validatePathTemplateField(*f.ptr, f.name); err != nil {
			return err
		}
	}
	if err := validatePeerPathTemplateSyntax(c); err != nil {
		return err
	}
	if err := validateVolumePathTemplateSyntax(c); err != nil {
		return err
	}
	return validateCachePoolPathTemplateSyntax(c)
}

func validatePathVarsTemplateSyntax(pathVars map[string]string) error {
	normVars, err := normalizeConfigPathVars(pathVars)
	if err != nil {
		return err
	}
	for name, val := range normVars {
		if err := validatePathTemplateField(val, "path_vars."+name); err != nil {
			return err
		}
	}
	return nil
}

func validatePeerPathTemplateSyntax(c *Config) error {
	for i := range c.Hub.Federation.Peers {
		label := fmt.Sprintf("hub.federation.peers[%d].ca_file", i)
		if err := validatePathTemplateField(c.Hub.Federation.Peers[i].CAFile, label); err != nil {
			return err
		}
	}
	return nil
}

func validateVolumePathTemplateSyntax(c *Config) error {
	for i := range c.Volumes {
		vc := &c.Volumes[i]
		if err := validatePathTemplateField(vc.Root, fmt.Sprintf("volumes[%d].root", i)); err != nil {
			return err
		}
		for k, v := range vc.Extra {
			if !isResolvableVolumeExtraPathKey(k) {
				continue
			}
			raw, ok := v.(string)
			if !ok {
				continue
			}
			if err := validatePathTemplateField(raw, fmt.Sprintf("volumes[%d].extra.%s", i, k)); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateCachePoolPathTemplateSyntax(c *Config) error {
	for pi := range c.CachePools {
		for si := range c.CachePools[pi].Storages {
			label := fmt.Sprintf("cache_pools[%d].storages[%d].path", pi, si)
			if err := validatePathTemplateField(c.CachePools[pi].Storages[si].Path, label); err != nil {
				return err
			}
		}
	}
	return nil
}

// PathIsAbsForOS 按指定操作系统的路径语义判断绝对路径（供跨系统恢复在非源 OS 上解析旧路径）。
func PathIsAbsForOS(raw, goos string) bool {
	p := strings.TrimSpace(raw)
	if p == "" {
		return false
	}
	if goos == "windows" {
		return isWindowsAbsPathForOS(p)
	}
	return strings.HasPrefix(p, "/")
}

func isWindowsAbsPathForOS(p string) bool {
	if strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, "/") || strings.HasPrefix(p, `\`) {
		return true
	}
	return len(p) >= 3 && isASCIIAlpha(p[0]) && p[1] == ':' && (p[2] == '\\' || p[2] == '/')
}

func isASCIIAlpha(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
}

// CleanPathForOS 按指定 OS 语义规范化路径：统一为正斜杠规范形式（Windows 保留盘符/UNC），
// 相对路径在 baseDir 非空时相对 baseDir 解析。不做变量展开。
func CleanPathForOS(raw, baseDir, goos string) string {
	p := strings.TrimSpace(raw)
	if p == "" {
		return ""
	}
	windows := goos == "windows"
	if windows {
		p = strings.ReplaceAll(p, `\`, "/")
		if !isWindowsAbsPathForOS(p) && strings.TrimSpace(baseDir) != "" {
			p = joinSlashPath(baseDir, p, true)
		}
		return cleanSlashPath(p, true)
	}
	if !strings.HasPrefix(p, "/") && strings.TrimSpace(baseDir) != "" {
		p = joinSlashPath(baseDir, p, false)
	}
	return cleanSlashPath(p, false)
}

func joinSlashPath(base, rel string, windows bool) string {
	base = strings.TrimSpace(base)
	rel = strings.TrimSpace(rel)
	if rel == "" {
		return cleanSlashPath(base, windows)
	}
	if windows {
		rel = strings.ReplaceAll(rel, `\`, "/")
		if isWindowsAbsPathForOS(rel) {
			return cleanSlashPath(rel, true)
		}
		base = strings.ReplaceAll(base, `\`, "/")
	} else if strings.HasPrefix(rel, "/") {
		return cleanSlashPath(rel, false)
	}
	if base == "" {
		return cleanSlashPath(rel, windows)
	}
	return cleanSlashPath(strings.TrimRight(base, "/")+"/"+strings.TrimLeft(rel, "/"), windows)
}

func cleanSlashPath(p string, windows bool) string {
	if p == "" {
		return ""
	}
	if !windows {
		return path.Clean(p)
	}
	unc := strings.HasPrefix(p, "//")
	if unc {
		p = "/" + strings.TrimLeft(p, "/")
	}
	cleaned := path.Clean(p)
	if unc && !strings.HasPrefix(cleaned, "//") {
		cleaned = "/" + cleaned
	}
	if len(cleaned) == 2 && isASCIIAlpha(cleaned[0]) && cleaned[1] == ':' {
		cleaned += "/"
	}
	return cleaned
}

// ResolvePathExpressionForOS 按指定源 OS 的路径语义展开变量并规范化路径
// （返回正斜杠规范形式；供跨系统恢复在非源 OS 上还原旧配置路径）。
func ResolvePathExpressionForOS(raw, baseDir string, vars map[string]string, goos string) (string, error) {
	if raw == "" {
		return "", nil
	}
	expanded, err := expandPathString(raw, vars, map[string]bool{}, 0)
	if err != nil {
		return "", fmt.Errorf("路径字段 path: %w", err)
	}
	return CleanPathForOS(expanded, baseDir, goos), nil
}

// PathResolveSnapshot 是加载期解析结果快照（供备份 manifest 记录，恢复时还原旧路径）。
type PathResolveSnapshot struct {
	BaseDir   string
	Variables map[string]string
}

// PathResolveSnapshot 返回配置加载时使用的 base_dir 与路径变量值（副本）。
func (c *Config) PathResolveSnapshot() PathResolveSnapshot {
	if c == nil {
		return PathResolveSnapshot{}
	}
	baseDir := c.BaseDir
	return PathResolveSnapshot{BaseDir: baseDir, Variables: cloneStringMap(c.resolvedPathVars)}
}

// ResolvePathExpression 按配置加载同口径展开 ${VAR} 并相对 baseDir 规范化为绝对路径。
// 供 restore 把归档中的原始路径表达式还原为旧绝对路径（再走 root 映射重写）。
func ResolvePathExpression(raw, baseDir string, vars map[string]string) (string, error) {
	return resolvePathField(raw, "path", vars, baseDir)
}

func cloneStringMap(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	maps.Copy(out, m)
	return out
}

func isResolvableVolumeExtraPathKey(key string) bool {
	switch key {
	case "root", "local_root", "index_snapshot_path", "meta_cache_dir", "encrypt_key_file", "binary_path":
		return true
	default:
		return false
	}
}
