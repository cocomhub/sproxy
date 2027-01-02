// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/storage"
	"golang.org/x/text/unicode/norm"
)

// RestoreOptions 控制恢复计划/执行。
type RestoreOptions struct {
	// TargetMap 是物理 root ID → 新绝对路径映射（如 storage=/new/data；必填）。
	TargetMap map[string]string
	// TargetBase 是可选统一目标基目录：为未在 TargetMap 显式映射的物理 root 自动推导目标路径
	// （storage→<base>/data、volume:<name>→<base>/volumes/<name>、cache:*→<base>/cache/<safeID> 等）。
	// 与 TargetMap 同时提供时显式 TargetMap 优先。
	TargetBase string
	// JournalPath 是恢复 journal 路径；空则默认放在目标/配置父目录的 .sproxy-restore-journal.json。
	JournalPath string
	// ConfigOut 是配置输出路径（归档含配置时必填）。
	ConfigOut string
	// Force 允许目标/配置输出已存在（先重命名为 pre-restore 备份）。
	Force bool
	// KeepUnknown 透传给配置迁移（默认未知键 fail-closed）。
	KeepUnknown bool
	// Now 仅测试注入固定时间（影响 pre-restore 后缀与 journal 时间）。
	Now time.Time
	// EncryptKey 是加密归档的 32B 密钥（明文归档为 nil）。
	EncryptKey []byte `json:"-"`
	// ArchiveSHA256 是可选的期望归档摘要（磁盘字节 sha256）；非空时 ApplyRestore 在
	// 同一次打开/校验归档流时核对，防止 plan 校验后归档被替换。
	ArchiveSHA256 string `json:"-"`
	// TargetOS 是恢复目标平台校验口径（linux|darwin|windows；空=runtime.GOOS）；
	// 用于跨平台预检（macOS 大小写/Unicode 冲突、路径长度、setuid 告警；Windows 非法名）。
	TargetOS string `json:"-"`
	// PortableConfig 保留配置中的 base_dir/相对路径与单变量模板，并生成路径变量绑定；
	// 需配合 PathsOut 写出新机器路径变量文件。
	PortableConfig bool `json:"-"`
	// PathsOut 是 portable-config 生成的机器路径变量文件路径（不得位于恢复目标内）。
	PathsOut string `json:"-"`
	// PreRestoreKeep 是成功恢复后每个目标旁保留的最新 .pre-restore-* 备份数；
	// 0（默认）=不清理保留全部；必须 >=0。
	PreRestoreKeep int `json:"-"`
	// Progress 可选：每恢复一个归档条目回调一次（回调实现方负责节流；错误不影响恢复）。
	Progress func(Progress) `json:"-"`
}

// RestoreRoot 是恢复计划中的一条 root 映射。
type RestoreRoot struct {
	RootID       string   `json:"root_id"`
	Kind         RootKind `json:"kind"`
	OldPath      string   `json:"old_path"`
	Target       string   `json:"target"`
	CoveredBy    string   `json:"covered_by,omitempty"`
	RelativePath string   `json:"relative_path,omitempty"`
	Exists       bool     `json:"exists"`
	TargetExists bool     `json:"target_exists,omitempty"`
}

// PathMapping 记录旧 root 前缀 → 新 root 前缀（用于配置与用户卷记录改写；长前缀优先）。
type PathMapping struct {
	OldRoot string `json:"old_root"`
	NewRoot string `json:"new_root"`
}

// RestorePlan 是验证归档后的恢复计划。
type RestorePlan struct {
	ArchivePath    string               `json:"archive_path"`
	Profile        Profile              `json:"profile"`
	Manifest       Manifest             `json:"manifest"`
	Roots          []RestoreRoot        `json:"roots"`
	PathMap        []PathMapping        `json:"path_map"`
	ConfigOut      string               `json:"config_out,omitempty"`
	JournalPath    string               `json:"journal_path"`
	TargetOS       string               `json:"target_os,omitempty"`
	TargetBase     string               `json:"target_base,omitempty"`
	PortableConfig bool                 `json:"portable_config,omitempty"`
	PathsOut       string               `json:"paths_out,omitempty"`
	PreRestoreKeep int                  `json:"pre_restore_keep,omitempty"`
	Stats          ManifestStats        `json:"stats"`
	Warnings       []string             `json:"warnings,omitempty"`
	External       []ExternalDependency `json:"external_dependencies,omitempty"`
}

// BuildRestorePlan 依据已校验的 manifest 与 target-map 计算恢复映射并做冲突预检。
func BuildRestorePlan(archivePath string, manifest Manifest, opts RestoreOptions) (*RestorePlan, error) {
	if manifest.Format != Format {
		return nil, fmt.Errorf("databackup: 不支持的 manifest 格式 %q", manifest.Format)
	}
	if err := validateRootCoverageGraph(manifest.Roots); err != nil {
		return nil, err
	}
	targetOS, osErr := normalizeRestoreTargetOS(opts.TargetOS)
	if osErr != nil {
		return nil, osErr
	}
	if err := validateRestoreEntryPathsForOS(manifest, targetOS); err != nil {
		return nil, err
	}
	if err := validateRestoreLayoutVersions(manifest); err != nil {
		return nil, err
	}
	targetBase := strings.TrimSpace(opts.TargetBase)
	if targetBase != "" {
		targetBase = canonicalRootPath(targetBase)
	}
	if opts.PreRestoreKeep < 0 {
		return nil, errors.New("databackup: --pre-restore-keep 不能为负数（0=保留全部）")
	}
	plan := &RestorePlan{
		ArchivePath: archivePath, Profile: manifest.Profile, Manifest: manifest,
		Stats:       SummarizeManifest(manifest),
		JournalPath: strings.TrimSpace(opts.JournalPath), External: manifest.ExternalDependencies,
		TargetOS: targetOS, TargetBase: targetBase, PortableConfig: opts.PortableConfig,
		PreRestoreKeep: opts.PreRestoreKeep,
	}
	physical, err := resolvePhysicalTargets(manifest, opts, targetOS)
	if err != nil {
		return nil, err
	}
	roots, mappings, warnings, err := buildRestoreRoots(manifest, opts, physical)
	if err != nil {
		return nil, err
	}
	plan.Roots, plan.PathMap, plan.Warnings = roots, mappings, warnings
	plan.Warnings = append(plan.Warnings, restoreDependencyWarnings(manifest)...)
	plan.Warnings = append(plan.Warnings, existingPreRestoreWarnings(plan)...)
	plan.Warnings = append(plan.Warnings, darwinSpecialModeWarnings(manifest, targetOS)...)
	plan.Warnings = append(plan.Warnings, windowsFileTypeWarnings(manifest, targetOS)...)
	plan.Warnings = append(plan.Warnings, windowsSourceModeWarnings(manifest, targetOS)...)
	if manifest.Profile == ProfileConfig {
		plan.Warnings = append(plan.Warnings, "config profile 仅恢复配置，不包含数据 root；storage_root/卷/cache/state_store 等绝对路径不会自动改写，请在启动前按新环境调整")
	}
	if err := finalizeRestorePaths(plan, manifest, opts); err != nil {
		return nil, err
	}
	pathsOut, perr := validatePortableRestoreOptions(manifest, opts)
	if perr != nil {
		return nil, perr
	}
	plan.PathsOut = pathsOut
	if err := validateRestorePathSafety(plan); err != nil {
		return nil, err
	}
	return plan, nil
}

func validatePortableRestoreOptions(manifest Manifest, opts RestoreOptions) (string, error) {
	if !opts.PortableConfig {
		if strings.TrimSpace(opts.PathsOut) != "" {
			return "", errors.New("databackup: --paths-out 需配合 --portable-config 使用")
		}
		return "", nil
	}
	if manifest.Config == nil {
		return "", errors.New("databackup: 归档不含配置，无法使用 --portable-config")
	}
	if manifest.PathBaseDir == "" && len(manifest.PathVariables) == 0 && strings.TrimSpace(opts.TargetBase) == "" {
		return "", errors.New("databackup: 归档配置未使用 base_dir/path_vars；--portable-config 需要 --target-base 以合成新 base_dir")
	}
	pathsOut := strings.TrimSpace(opts.PathsOut)
	if pathsOut == "" {
		return "", errors.New("databackup: --portable-config 需要 --paths-out <路径变量文件>")
	}
	if !filepath.IsAbs(pathsOut) {
		return "", fmt.Errorf("databackup: --paths-out 必须为绝对路径: %q", pathsOut)
	}
	return filepath.Clean(pathsOut), nil
}

// validateRestorePathSafety 拒绝归档/config 输出/journal 位于任何恢复目标 root 内，
// 避免 staging 提前创建目标父目录或切换时把归档/journal 一起移走。
func validateRestorePathSafety(plan *RestorePlan) error {
	for _, item := range []struct{ label, path string }{
		{"归档", plan.ArchivePath},
		{"配置文件输出", plan.ConfigOut},
		{"恢复 journal", plan.JournalPath},
		{"paths-out", plan.PathsOut},
	} {
		if err := checkRestorePathOutsideRoots(plan, item.label, item.path); err != nil {
			return err
		}
	}
	if err := validateRestoreAuxPathsDistinct(plan); err != nil {
		return err
	}
	for _, item := range []struct{ label, path string }{
		{"配置文件输出", plan.ConfigOut},
		{"恢复 journal", plan.JournalPath},
		{"paths-out", plan.PathsOut},
	} {
		if err := validateRestoreAuxPathWritable(item.label, item.path); err != nil {
			return err
		}
	}
	return nil
}

func validateRestoreAuxPathsDistinct(plan *RestorePlan) error {
	seen := map[string]string{}
	aux := []struct{ label, path string }{
		{"归档", plan.ArchivePath},
		{"配置文件输出", plan.ConfigOut},
		{"恢复 journal", plan.JournalPath},
		{"paths-out", plan.PathsOut},
	}
	for _, item := range aux {
		if strings.TrimSpace(item.path) == "" {
			continue
		}
		key := canonicalRootPath(item.path)
		if prev, dup := seen[key]; dup {
			return fmt.Errorf("databackup: %s 与 %s 不能使用同一路径: %q", prev, item.label, item.path)
		}
		seen[key] = item.label
	}
	return nil
}

func validateRestoreAuxPathWritable(label, path string) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	parent, err := nearestExistingDir(filepath.Dir(canonicalRootPath(path)))
	if err != nil {
		return fmt.Errorf("databackup: %s %q 父目录预检失败: %w", label, path, err)
	}
	if werr := checkDirWritable(parent); werr != nil {
		return fmt.Errorf("databackup: %s %q 不可写: %w", label, path, werr)
	}
	return nil
}

func checkRestorePathOutsideRoots(plan *RestorePlan, label, p string) error {
	if strings.TrimSpace(p) == "" {
		return nil
	}
	cand := canonicalRootPath(p)
	for _, r := range plan.Roots {
		if r.Target == "" {
			continue
		}
		if _, ok := pathWithin(cand, r.Target); ok {
			return fmt.Errorf("databackup: %s %q 位于恢复目标 root %s（%s）内，拒绝", label, p, r.RootID, r.Target)
		}
	}
	return nil
}

func normalizeRestoreTargetOS(raw string) (string, error) {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "" || v == "auto" {
		return runtime.GOOS, nil
	}
	switch v {
	case "linux", "darwin", "windows":
		return v, nil
	default:
		return "", fmt.Errorf("databackup: 不支持的 --target-os %q（仅 linux|darwin|windows）", raw)
	}
}

// validateRestoreEntryPathsForOS 防跨平台恢复静默覆盖/非法路径：
// Windows/darwin 大小写不敏感冲突；darwin 额外检查 Unicode NFC 归一化冲突与路径长度。
func validateRestoreEntryPathsForOS(manifest Manifest, goos string) error {
	if goos != "windows" && goos != "darwin" {
		return nil
	}
	type pathKey struct{ root, path string }
	seenFold := make(map[string]pathKey, len(manifest.Entries))
	var seenNorm map[string]pathKey
	if goos == "darwin" {
		seenNorm = make(map[string]pathKey, len(manifest.Entries))
	}
	for _, e := range manifest.Entries {
		if err := validatePlatformEntryPathForOS(e.Path, goos); err != nil {
			return fmt.Errorf("databackup: 条目 %s/%s 在目标平台不安全: %w", e.Root, e.Path, err)
		}
		cur := pathKey{root: e.Root, path: e.Path}
		foldKey := e.Root + "/" + strings.ToLower(e.Path)
		if prev, ok := seenFold[foldKey]; ok && prev != cur {
			return fmt.Errorf("databackup: 条目 %s/%s 与 %s/%s 在当前平台大小写冲突（拒绝静默覆盖）",
				e.Root, e.Path, prev.root, prev.path)
		}
		seenFold[foldKey] = cur
		if seenNorm == nil {
			continue
		}
		normKey := e.Root + "/" + strings.ToLower(norm.NFC.String(e.Path))
		if prev, ok := seenNorm[normKey]; ok && prev != cur {
			return fmt.Errorf("databackup: 条目 %s/%s 与 %s/%s 在当前平台 Unicode 归一化冲突（拒绝静默覆盖）",
				e.Root, e.Path, prev.root, prev.path)
		}
		seenNorm[normKey] = cur
	}
	return nil
}

func validatePlatformEntryPathForOS(rel, goos string) error {
	switch goos {
	case "windows":
		for seg := range strings.SplitSeq(rel, "/") {
			if err := validateWindowsPathSegment(seg); err != nil {
				return err
			}
		}
		return nil
	case "darwin":
		return validateDarwinEntryPath(rel)
	default:
		return nil
	}
}

func validateDarwinEntryPath(rel string) error {
	const maxDarwinPathBytes = 1024
	const maxDarwinComponentBytes = 255
	if len(rel) > maxDarwinPathBytes {
		return fmt.Errorf("路径总长度 %d 字节超过 macOS 上限 %d", len(rel), maxDarwinPathBytes)
	}
	for seg := range strings.SplitSeq(rel, "/") {
		if len(seg) > maxDarwinComponentBytes {
			return fmt.Errorf("路径段 %q 长度 %d 字节超过 macOS 上限 %d", seg, len(seg), maxDarwinComponentBytes)
		}
		for _, r := range seg {
			if r < 0x20 {
				return fmt.Errorf("路径段 %q 含控制字符", seg)
			}
		}
	}
	return nil
}

func darwinSpecialModeWarnings(manifest Manifest, goos string) []string {
	if goos != "darwin" {
		return nil
	}
	var count int
	var sample string
	for _, e := range manifest.Entries {
		if e.Mode&0o6000 == 0 {
			continue
		}
		count++
		if sample == "" {
			sample = e.Root + "/" + e.Path
		}
	}
	if count == 0 {
		return nil
	}
	return []string{fmt.Sprintf("macOS 恢复：%d 个条目含 setuid/setgid 位（如 %s），非 root 用户可能无法保留该位", count, sample)}
}

// windowsFileTypeWarnings 提示 Windows 目标平台的条目类型限制（符号链接权限/硬链接文件系统/特殊权限位）。
func windowsFileTypeWarnings(manifest Manifest, goos string) []string {
	if goos != "windows" {
		return nil
	}
	var symlinks, hardlinks, special, executables int
	for _, e := range manifest.Entries {
		switch e.Type {
		case EntryTypeSymlink:
			symlinks++
		case EntryTypeHardlink:
			hardlinks++
		}
		if e.Mode&0o7000 != 0 {
			special++
		}
		if e.Type != EntryTypeDir && e.Type != EntryTypeSymlink && e.Mode&0o111 != 0 {
			executables++
		}
	}
	var warnings []string
	if symlinks > 0 {
		warnings = append(warnings, fmt.Sprintf("Windows 恢复：%d 个符号链接条目需要管理员或开发者模式符号链接权限，否则恢复会失败", symlinks))
	}
	if hardlinks > 0 {
		warnings = append(warnings, fmt.Sprintf("Windows 恢复：%d 个硬链接条目要求目标文件系统支持硬链接（NTFS/ReFS；FAT/exFAT 将失败）", hardlinks))
	}
	if special > 0 {
		warnings = append(warnings, fmt.Sprintf("Windows 恢复：%d 个条目含 setuid/setgid/sticky 特殊权限位，Windows 不会保留该权限语义", special))
	}
	if executables > 0 {
		warnings = append(warnings, fmt.Sprintf("Windows 恢复：%d 个条目含可执行位，Windows 不保留可执行权限语义", executables))
	}
	return warnings
}

// windowsSourceModeWarnings 提示旧 Windows 归档在 POSIX 目标恢复时会按跨平台安全默认归一化权限位。
func windowsSourceModeWarnings(manifest Manifest, targetOS string) []string {
	if targetOS == "windows" || detectManifestOldPathFlavor(manifest) != oldPathWindows {
		return nil
	}
	var count int
	for _, e := range manifest.Entries {
		if normalizeLegacyWindowsModeForEntry(e.Mode, e.Type) != e.Mode {
			count++
		}
	}
	if count == 0 {
		return nil
	}
	return []string{fmt.Sprintf("源平台为 Windows 的旧归档：%d 个条目权限位将按跨平台安全默认归一化（文件 0644/0444、目录 0755/0555）", count)}
}

func validateWindowsPathSegment(seg string) error {
	if strings.ContainsAny(seg, `<>:"|?*`) {
		return fmt.Errorf("路径段 %q 含 Windows 非法字符", seg)
	}
	for _, r := range seg {
		if r < 0x20 {
			return fmt.Errorf("路径段 %q 含控制字符", seg)
		}
	}
	if strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " ") {
		return fmt.Errorf("路径段 %q 以点/空格结尾", seg)
	}
	base := seg
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	if isWindowsReservedDevice(strings.ToUpper(base)) {
		return fmt.Errorf("路径段 %q 是 Windows 保留设备名", seg)
	}
	return nil
}

func isWindowsReservedDevice(name string) bool {
	switch name {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return true
	}
	return false
}

// validateRootCoverageGraph 校验 covered_by/relative_path 关系合法且相对路径不能逃逸外层 root。
func validateRootCoverageGraph(roots []RootSpec) error {
	byID := make(map[string]RootSpec, len(roots))
	for _, r := range roots {
		byID[r.ID] = r
	}
	for _, r := range roots {
		if r.CoveredBy == "" {
			continue
		}
		if err := validateOneCoveredRoot(r, byID); err != nil {
			return err
		}
	}
	return nil
}

func validateOneCoveredRoot(r RootSpec, byID map[string]RootSpec) error {
	if r.CoveredBy == r.ID {
		return fmt.Errorf("databackup: root %q 不能 covered_by 自身", r.ID)
	}
	outer, ok := byID[r.CoveredBy]
	if !ok {
		return fmt.Errorf("databackup: root %q covered_by 未知 root %q", r.ID, r.CoveredBy)
	}
	if r.RelativePath == "" {
		return fmt.Errorf("databackup: root %q covered_by 缺少 relative_path", r.ID)
	}
	if r.RelativePath != "." {
		if err := validateRelEntryPath(r.RelativePath); err != nil {
			return fmt.Errorf("databackup: root %q relative_path 非法: %w", r.ID, err)
		}
	}
	return validateCoveredOriginalPath(r, outer)
}

func validateCoveredOriginalPath(r, outer RootSpec) error {
	if outer.OriginalPath == "" || r.OriginalPath == "" {
		return nil
	}
	want := filepath.Clean(outer.OriginalPath)
	if r.RelativePath != "." {
		want = filepath.Clean(filepath.Join(want, filepath.FromSlash(r.RelativePath)))
	}
	if filepath.Clean(r.OriginalPath) != want {
		return fmt.Errorf("databackup: root %q original_path 与 covered_by=%q relative_path=%q 不一致",
			r.ID, r.CoveredBy, r.RelativePath)
	}
	return nil
}

// validateRestoreLayoutVersions 拒绝跨 LAYOUT_VERSION 恢复（Phase 1 不静默降级；
// 旧布局迁移由后续独立工具完成）。
func validateRestoreLayoutVersions(manifest Manifest) error {
	if manifest.Profile == ProfileConfig {
		return nil
	}
	for _, r := range manifest.Roots {
		if r.LayoutVer == "" || r.LayoutVer == storage.LayoutVersion {
			continue
		}
		return fmt.Errorf("databackup: root %s 布局版本 %s 与当前支持的布局版本 %s 不兼容（拒绝跨布局版本恢复）",
			r.ID, r.LayoutVer, storage.LayoutVersion)
	}
	return nil
}

// existingPreRestoreWarnings 提示目标/配置旁已有历史 .pre-restore-* 备份（不自动清理）。
func existingPreRestoreWarnings(plan *RestorePlan) []string {
	var out []string
	seen := map[string]struct{}{}
	for _, target := range restorePreRestoreScanTargets(plan) {
		if _, ok := seen[target]; ok {
			continue
		}
		seen[target] = struct{}{}
		n := countPreRestoreBackups(filepath.Dir(target), filepath.Base(target))
		if n > 0 {
			if plan.PreRestoreKeep > 0 {
				out = append(out, fmt.Sprintf("目标 %s 已存在 %d 份历史 .pre-restore-* 备份（成功恢复后将保留最新 %d 份，其余自动清理）", target, n, plan.PreRestoreKeep))
				continue
			}
			out = append(out, fmt.Sprintf("目标 %s 目录已存在 %d 份历史 .pre-restore-* 备份（--force 不会自动清理，请人工确认/清理）", target, n))
		}
	}
	return out
}

func restorePreRestoreScanTargets(plan *RestorePlan) []string {
	targets := make([]string, 0, len(plan.Roots)+1)
	for _, r := range plan.Roots {
		if r.CoveredBy == "" && r.Target != "" {
			targets = append(targets, r.Target)
		}
	}
	if plan.ConfigOut != "" {
		targets = append(targets, plan.ConfigOut)
	}
	return targets
}

func countPreRestoreBackups(parent, base string) int {
	entries, err := os.ReadDir(parent)
	if err != nil {
		return 0
	}
	prefix := base + ".pre-restore-"
	n := 0
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), prefix) {
			n++
		}
	}
	return n
}

func restoreDependencyWarnings(manifest Manifest) []string {
	var out []string
	out = append(out, manifest.Warnings...)
	for _, c := range manifest.CachePending {
		if c.Count > 0 {
			out = append(out, fmt.Sprintf("缓存池 %s 含 %d 条 awaiting_upload 唯一副本（恢复后请确认补传完成）", c.Pool, c.Count))
		}
	}
	included := make(map[string]struct{}, len(manifest.ExternalFiles))
	for _, spec := range manifest.ExternalFiles {
		included[canonicalRootPath(spec.OriginalPath)] = struct{}{}
	}
	for _, dep := range manifest.ExternalDependencies {
		if skipDependencyWarning(dep, included) {
			continue
		}
		name := dep.Name
		if name == "" {
			name = dep.Type
		}
		out = append(out, fmt.Sprintf("外部依赖需恢复后自行确认: type=%s name=%s path=%s %s", dep.Type, name, dep.Path, dep.Detail))
	}
	return out
}

func skipDependencyWarning(dep ExternalDependency, included map[string]struct{}) bool {
	if dep.Type == "external_file" && dep.Path != "" {
		if _, ok := included[canonicalRootPath(dep.Path)]; ok {
			return true
		}
	}
	return !dep.Required && dep.Type != "external_file"
}

func validateTargetMapKeys(manifest Manifest, targetMap map[string]string) error {
	known := make(map[string]struct{}, len(manifest.Roots))
	for _, r := range manifest.Roots {
		known[r.ID] = struct{}{}
	}
	for id := range targetMap {
		if strings.TrimSpace(id) == "" {
			return errors.New("databackup: --target-map 的 root ID 不能为空")
		}
		if _, ok := known[id]; !ok {
			return fmt.Errorf("databackup: --target-map 引用未知 root ID %q", id)
		}
	}
	return nil
}

func resolvePhysicalTargets(manifest Manifest, opts RestoreOptions, targetOS string) (map[string]string, error) {
	if err := validateTargetMapKeys(manifest, opts.TargetMap); err != nil {
		return nil, err
	}
	requiredBytes := manifestRootSizes(manifest)
	targetBase := strings.TrimSpace(opts.TargetBase)
	if targetBase != "" {
		if !filepath.IsAbs(targetBase) {
			return nil, fmt.Errorf("databackup: --target-base 必须为绝对路径: %q", targetBase)
		}
		targetBase = canonicalRootPath(targetBase)
	}
	targets := map[string]string{}
	var seen []string
	for _, r := range manifest.Roots {
		if r.CoveredBy != "" || !r.Exists {
			continue
		}
		target, err := resolveOnePhysicalTarget(r, opts, targetBase, targetOS, requiredBytes[r.ID], targets, seen)
		if err != nil {
			return nil, err
		}
		targets[r.ID], seen = target, append(seen, r.ID)
	}
	return targets, nil
}

func resolveOnePhysicalTarget(r RootSpec, opts RestoreOptions, targetBase, targetOS string, requiredBytes uint64, targets map[string]string, seen []string) (string, error) {
	raw := strings.TrimSpace(opts.TargetMap[r.ID])
	if raw == "" && targetBase != "" {
		raw = autoTargetPathForRoot(targetBase, r.ID)
	}
	if raw == "" {
		return "", fmt.Errorf("databackup: 缺少物理 root %q 的目标路径（--target-map %s=<path> 或 --target-base <dir>）", r.ID, r.ID)
	}
	if !filepath.IsAbs(raw) {
		return "", fmt.Errorf("databackup: root %q 的目标路径必须为绝对路径: %q", r.ID, raw)
	}
	target := canonicalRootPath(raw)
	if err := validateRestoreTarget(r.ID, target, opts.Force); err != nil {
		return "", err
	}
	if err := validateRestoreTargetPreflight(r.ID, target, targetOS, requiredBytes); err != nil {
		return "", err
	}
	for _, prior := range seen {
		if pathOverlaps(target, targets[prior]) {
			return "", fmt.Errorf("databackup: 目标路径冲突/重叠: %s=%s 与 %s=%s", r.ID, target, prior, targets[prior])
		}
	}
	return target, nil
}

func manifestRootSizes(manifest Manifest) map[string]uint64 {
	sizes := map[string]uint64{}
	for _, e := range manifest.Entries {
		if e.Size <= 0 {
			continue
		}
		cur := sizes[e.Root]
		add := uint64(e.Size)
		if ^uint64(0)-cur < add {
			sizes[e.Root] = ^uint64(0)
			continue
		}
		sizes[e.Root] = cur + add
	}
	return sizes
}

func validateRestoreTargetPreflight(rootID, target, targetOS string, requiredBytes uint64) error {
	if targetOS == "darwin" {
		if err := validateDarwinVolumesMount(rootID, target); err != nil {
			return err
		}
	}
	ancestor, err := nearestExistingDir(target)
	if err != nil {
		return fmt.Errorf("databackup: root %q 目标 %q 预检失败: %w", rootID, target, err)
	}
	writeParent, err := nearestExistingDir(filepath.Dir(target))
	if err != nil {
		return fmt.Errorf("databackup: root %q 目标 %q 父目录预检失败: %w", rootID, target, err)
	}
	if werr := checkDirWritable(writeParent); werr != nil {
		return fmt.Errorf("databackup: root %q 目标 %q 不可恢复（需要在其父目录创建 staging/执行切换）: %w", rootID, target, werr)
	}
	if requiredBytes == 0 {
		return nil
	}
	free, known, derr := diskFreeBytes(ancestor)
	if derr != nil {
		return fmt.Errorf("databackup: 检查 root %q 目标 %q 所在文件系统空间失败: %w", rootID, target, derr)
	}
	if known && requiredBytes > free {
		return fmt.Errorf("databackup: root %q 目标 %q 所在文件系统剩余空间不足: 需要 %d 字节，可用 %d 字节", rootID, target, requiredBytes, free)
	}
	return nil
}

func validateDarwinVolumesMount(rootID, target string) error {
	slashed := filepath.ToSlash(target)
	const prefix = "/Volumes/"
	if !strings.HasPrefix(slashed, prefix) {
		return nil
	}
	rest := strings.TrimPrefix(slashed, prefix)
	if rest == "" {
		return nil
	}
	volName, _, _ := strings.Cut(rest, "/")
	if volName == "" {
		return nil
	}
	mountRoot := filepath.FromSlash("/Volumes/" + volName)
	fi, err := os.Stat(mountRoot)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("databackup: root %q 目标 %q 位于 macOS /Volumes，但挂载卷 %q 不存在/未挂载", rootID, target, mountRoot)
		}
		return fmt.Errorf("databackup: root %q 目标 %q 检查 macOS 挂载卷 %q 失败: %w", rootID, target, mountRoot, err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("databackup: root %q 目标 %q 的 macOS 挂载卷 %q 不是目录", rootID, target, mountRoot)
	}
	if runtime.GOOS == "darwin" {
		volDev, verr := deviceID(mountRoot)
		if verr != nil {
			return fmt.Errorf("databackup: 检查 macOS 挂载卷 %q 设备失败: %w", mountRoot, verr)
		}
		volumesDev, verr := deviceID("/Volumes")
		if verr != nil {
			return fmt.Errorf("databackup: 检查 macOS /Volumes 设备失败: %w", verr)
		}
		if volDev == volumesDev {
			return fmt.Errorf("databackup: root %q 目标 %q 的 /Volumes/%s 未挂载（与 /Volumes 同设备，疑似根盘普通目录）", rootID, target, volName)
		}
	}
	return nil
}

func nearestExistingDir(path string) (string, error) {
	cur := filepath.Clean(path)
	for {
		fi, err := os.Stat(cur)
		if err == nil {
			if !fi.IsDir() {
				return "", fmt.Errorf("祖先路径 %q 不是目录", cur)
			}
			return cur, nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", fmt.Errorf("找不到可用的祖先目录: %q", path)
		}
		cur = parent
	}
}

func autoTargetPathForRoot(base, rootID string) string {
	switch {
	case rootID == "storage":
		return filepath.Join(base, "data")
	case strings.HasPrefix(rootID, "volume:"):
		name := strings.TrimPrefix(rootID, "volume:")
		return filepath.Join(base, "volumes", safeTargetComponent(name))
	case strings.HasPrefix(rootID, "cache:"):
		rest := strings.ReplaceAll(strings.TrimPrefix(rootID, "cache:"), ":", "-")
		return filepath.Join(base, "cache", safeTargetComponent(rest))
	case rootID == "state_store":
		return filepath.Join(base, "state")
	case rootID == "external_files":
		return filepath.Join(base, "external")
	case rootID == "external_state_snapshot":
		return filepath.Join(base, "external-state")
	default:
		return filepath.Join(base, "roots", safeRootID(rootID))
	}
}

func safeTargetComponent(s string) string {
	if s == "" || s == "." || s == ".." {
		if s == "" {
			return "root"
		}
		return "root"
	}
	clean := true
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			b.WriteRune(r)
			continue
		}
		clean = false
		b.WriteByte('_')
	}
	if clean && b.Len() > 0 {
		return b.String()
	}
	return safeRootID(s)
}

func validateRestoreTarget(rootID, target string, force bool) error {
	fi, err := os.Stat(target)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("databackup: 检查 root %q 目标 %q 失败: %w", rootID, target, err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("databackup: root %q 目标已存在且不是目录: %q", rootID, target)
	}
	if !force {
		return fmt.Errorf("databackup: root %q 目标已存在: %q（如确认覆盖请加 --force，旧目录将先备份为 .pre-restore-*）", rootID, target)
	}
	return nil
}

func validateRestoreConfigTarget(target string, force bool) error {
	fi, err := os.Stat(target)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("databackup: 检查配置输出 %q 失败: %w", target, err)
	}
	if fi.IsDir() {
		return fmt.Errorf("databackup: 配置输出路径已存在且是目录: %q", target)
	}
	if !force {
		return fmt.Errorf("databackup: 配置输出路径已存在: %q（如确认覆盖请加 --force，旧文件将先备份为 .pre-restore-*）", target)
	}
	return nil
}

func buildRestoreRoots(manifest Manifest, opts RestoreOptions, physical map[string]string) ([]RestoreRoot, []PathMapping, []string, error) {
	byID := make(map[string]RootSpec, len(manifest.Roots))
	for _, r := range manifest.Roots {
		byID[r.ID] = r
	}
	var roots []RestoreRoot
	var warnings []string
	for _, r := range manifest.Roots {
		target, err := resolveRootTarget(r, byID, physical, opts.TargetMap, map[string]bool{})
		if err != nil {
			return nil, nil, nil, err
		}
		targetExists := dirExists(target)
		if r.CoveredBy == "" && targetExists && opts.Force {
			warnings = append(warnings, fmt.Sprintf("目标 %s 已存在：Force 将先备份为 .pre-restore-*", target))
		}
		roots = append(roots, RestoreRoot{
			RootID: r.ID, Kind: r.Kind, OldPath: r.OriginalPath, Target: target,
			CoveredBy: r.CoveredBy, RelativePath: r.RelativePath, Exists: r.Exists, TargetExists: targetExists,
		})
	}
	mappings := makePathMappings(roots)
	return roots, mappings, warnings, nil
}

func resolveRootTarget(r RootSpec, byID map[string]RootSpec, physical map[string]string,
	explicit map[string]string, visiting map[string]bool) (string, error) {
	if r.CoveredBy == "" {
		return physical[r.ID], nil
	}
	if visiting[r.ID] {
		return "", fmt.Errorf("databackup: root 覆盖关系成环 %q", r.ID)
	}
	visiting[r.ID] = true
	outer, ok := byID[r.CoveredBy]
	if !ok {
		return "", fmt.Errorf("databackup: root %q covered_by 未知 root %q", r.ID, r.CoveredBy)
	}
	outerTarget, err := resolveRootTarget(outer, byID, physical, explicit, visiting)
	if err != nil {
		return "", err
	}
	derived := canonicalRootPath(filepath.Join(outerTarget, filepath.FromSlash(r.RelativePath)))
	if _, ok := pathWithin(derived, outerTarget); !ok {
		return "", fmt.Errorf("databackup: 逻辑 root %q 推导目标 %q 逃逸外层 %q", r.ID, derived, outerTarget)
	}
	if raw := strings.TrimSpace(explicit[r.ID]); raw != "" {
		if !filepath.IsAbs(raw) {
			return "", fmt.Errorf("databackup: root %q 映射必须为绝对路径", r.ID)
		}
		if canonicalRootPath(raw) != derived {
			return "", fmt.Errorf("databackup: 逻辑 root %q 映射 %q 与外层 %q 推导 %q 不一致", r.ID, raw, outer.ID, derived)
		}
	}
	return derived, nil
}

func makePathMappings(roots []RestoreRoot) []PathMapping {
	seen := map[string]PathMapping{}
	for _, r := range roots {
		if r.OldPath == "" || r.Target == "" {
			continue
		}
		seen[r.OldPath] = PathMapping{OldRoot: r.OldPath, NewRoot: r.Target}
	}
	out := make([]PathMapping, 0, len(seen))
	for _, m := range seen {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return len(out[i].OldRoot) > len(out[j].OldRoot) })
	return out
}

func finalizeRestorePaths(plan *RestorePlan, manifest Manifest, opts RestoreOptions) error {
	configRaw := strings.TrimSpace(opts.ConfigOut)
	if manifest.Config != nil {
		if configRaw == "" {
			return errors.New("databackup: 归档包含配置，恢复必须提供 --config-out <path>")
		}
		if !filepath.IsAbs(configRaw) {
			return fmt.Errorf("databackup: --config-out 必须为绝对路径: %q", configRaw)
		}
		cfgOut := canonicalRootPath(configRaw)
		if err := validateRestoreConfigTarget(cfgOut, opts.Force); err != nil {
			return err
		}
		plan.ConfigOut = cfgOut
	} else if configRaw != "" {
		return errors.New("databackup: 归档不含配置，不要指定 --config-out")
	}
	if plan.JournalPath != "" {
		if !filepath.IsAbs(plan.JournalPath) {
			return fmt.Errorf("databackup: --journal 必须为绝对路径: %q", plan.JournalPath)
		}
		plan.JournalPath = filepath.Clean(plan.JournalPath)
		return nil
	}
	baseDir := restoreJournalBaseDir(plan)
	if baseDir == "" {
		return errors.New("databackup: 无法确定 journal 目录（请指定 --journal）")
	}
	plan.JournalPath = filepath.Join(baseDir, ".sproxy-restore-journal.json")
	return nil
}

func restoreJournalBaseDir(plan *RestorePlan) string {
	if plan.ConfigOut != "" {
		return filepath.Dir(plan.ConfigOut)
	}
	for _, r := range plan.Roots {
		if r.CoveredBy == "" {
			return filepath.Dir(r.Target)
		}
	}
	return ""
}

func dirExists(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}

func pathOverlaps(a, b string) bool {
	_, ok1 := pathWithin(a, b)
	_, ok2 := pathWithin(b, a)
	return ok1 || ok2
}

// MapOldPath 将旧 root 下的路径映射到新 target（长前缀优先）；未命中返回原值与 false。
// 支持跨系统归档：旧 root 路径按归档来源 OS 语义规范化匹配，目标路径按当前 OS 生成。
func (p *RestorePlan) MapOldPath(oldPath string) (string, bool) {
	if p == nil || oldPath == "" {
		return oldPath, false
	}
	flavor := planOldPathFlavor(p)
	candidates := []string{oldCanonicalPath(oldPath, "", flavor)}
	if config.PathIsAbsForOS(oldPath, runtime.GOOS) {
		candidates = append(candidates, canonicalRootPath(oldPath))
		if abs, err := filepath.Abs(oldPath); err == nil {
			candidates = append(candidates, filepath.Clean(abs))
		}
	}
	for _, m := range p.PathMap {
		oldRoot := oldCanonicalPath(m.OldRoot, "", flavor)
		for _, cand := range candidates {
			rel, ok := oldRelWithin(cand, oldRoot, flavor)
			if !ok {
				continue
			}
			if rel == "." {
				return m.NewRoot, true
			}
			return filepath.Join(m.NewRoot, filepath.FromSlash(rel)), true
		}
	}
	return oldPath, false
}
