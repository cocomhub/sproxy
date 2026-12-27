// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
)

const internalLockDir = ".__locks"

// BuildPlan 根据当前配置构建备份计划（只读，不启动服务、不读取凭据）。
func BuildPlan(cfg *config.Config, profile Profile) (*Plan, error) {
	if cfg == nil {
		return nil, fmt.Errorf("databackup: 配置为空")
	}
	if profile == "" {
		profile = ProfileFull
	}
	if profile != ProfileFull && profile != ProfileConfig {
		return nil, fmt.Errorf("databackup: 不支持的 profile %q（仅 full|config）", profile)
	}
	plan := &Plan{Profile: profile, StorageRoot: canonicalRootPath(cfg.StorageRoot)}
	if plan.StorageRoot == "" {
		return nil, fmt.Errorf("databackup: storage_root 为空")
	}
	var candidates []RootSpec
	if profile == ProfileFull {
		candidates = append(candidates, RootSpec{ID: "storage", Kind: RootStorage, OriginalPath: plan.StorageRoot})
		candidates = append(candidates, discoverConfigRoots(cfg)...)
	}
	plan.Roots = buildRootGraph(candidates)
	if profile == ProfileFull {
		plan.Excluded = append(plan.Excluded, ExcludedRule{Root: "storage", Pattern: internalLockDir + "/**", Reason: "runtime_lock"})
	}
	plan.ExternalDependencies = discoverExternalDependencies(cfg)
	plan.Warnings = append(plan.Warnings, planRootWarnings(plan)...)
	return plan, nil
}

func discoverConfigRoots(cfg *config.Config) []RootSpec {
	var out []RootSpec
	for i, vc := range cfg.Volumes {
		if vc.Type != "" && vc.Type != volume.TypeLocal {
			continue
		}
		rootPath := strings.TrimSpace(vc.Root)
		// 首卷 root 为 DefaultStorageRoot 占位值时，装配期真实根跟随 storage_root（resolveDefaultVolumeRoot 同口径）。
		if i == 0 && rootPath == config.DefaultStorageRoot {
			rootPath = cfg.StorageRoot
		}
		if rootPath == "" {
			continue
		}
		out = append(out, RootSpec{
			ID:           "volume:" + vc.Name,
			Kind:         RootVolume,
			OriginalPath: canonicalRootPath(rootPath),
		})
	}
	for i := range cfg.CachePools {
		pool := &cfg.CachePools[i]
		for j, st := range pool.Storages {
			if strings.TrimSpace(st.Path) == "" {
				continue
			}
			out = append(out, RootSpec{
				ID:           fmt.Sprintf("cache:%s:%d", pool.Name, j),
				Kind:         RootCache,
				OriginalPath: canonicalRootPath(st.Path),
			})
		}
	}
	return out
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
	for _, vc := range cfg.Volumes {
		if vc.Type == "" || vc.Type == volume.TypeLocal {
			continue
		}
		deps = append(deps, ExternalDependency{
			Type: "remote_volume", Name: vc.Name, Detail: "type=" + vc.Type + "：远端内容不在本机归档内",
		})
	}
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
	if cfg.CredentialStore.Encrypt && cfg.CredentialStore.Backend == "vault" {
		deps = append(deps, ExternalDependency{
			Type: "vault", Name: cfg.CredentialStore.Vault.KeyName, Path: cfg.CredentialStore.Vault.Addr,
			Detail: "凭据密文依赖 Vault Transit key", Required: true,
		})
	}
	if cfg.CredentialStore.MasterKeyFile != "" {
		deps = append(deps, ExternalDependency{
			Type: "external_file", Name: "credential_store.master_key_file", Path: cfg.CredentialStore.MasterKeyFile,
			Detail: "主密钥文件不默认入归档，需单独安全保管/恢复",
		})
	}
	if cfg.TLS.CertFile != "" || cfg.TLS.KeyFile != "" {
		deps = append(deps, ExternalDependency{
			Type: "external_file", Name: "tls.cert/key", Path: cfg.TLS.CertFile,
			Detail: "TLS 证书/私钥文件不默认入归档",
		})
	}
	return deps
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
	if resolved, rerr := filepath.EvalSymlinks(abs); rerr == nil {
		return filepath.Clean(resolved)
	}
	return filepath.Clean(abs)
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
	v := strings.TrimSpace(string(data))
	if v != "" && v != storage.LayoutVersion {
		return v + " (unsupported)"
	}
	return v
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
	if p == nil {
		return nil
	}
	cand := canonicalRootPath(output)
	for _, r := range p.Roots {
		if r.CoveredBy != "" || !r.Exists {
			continue
		}
		if _, ok := pathWithin(cand, r.OriginalPath); ok {
			return fmt.Errorf("输出路径 %q 位于被备份 root %s（%s）内，拒绝递归自包含", output, r.ID, r.OriginalPath)
		}
	}
	return nil
}
