// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/cocomhub/sproxy/pkg/server/config"
)

// ExternalFilesRootID 是 opt-in 外部文件在归档中的逻辑 root ID。
const ExternalFilesRootID = "external_files"

type externalFileRef struct {
	name string
	path string
}

func collectExternalFileRefs(cfg *config.Config) []externalFileRef {
	var refs []externalFileRef
	add := func(name, p string) {
		if strings.TrimSpace(p) != "" {
			refs = append(refs, externalFileRef{name: name, path: p})
		}
	}
	add("tls.cert_file", cfg.TLS.CertFile)
	add("tls.key_file", cfg.TLS.KeyFile)
	add("tls.client_ca", cfg.TLS.ClientCA)
	add("credential_store.master_key_file", cfg.CredentialStore.MasterKeyFile)
	add("credential_store.vault.token_file", cfg.CredentialStore.Vault.TokenFile)
	add("credential_store.vault.ca_file", cfg.CredentialStore.Vault.CAFile)
	add("hub.persist_file", cfg.Hub.PersistFile)
	add("hub.dht_persist_file", cfg.Hub.DHTPersistFile)
	add("hub.xfer_identity_file", cfg.Hub.XferIdentityFile)
	add("hub.federation.persist_file", cfg.Hub.Federation.PersistFile)
	for i, peer := range cfg.Hub.Federation.Peers {
		add(fmt.Sprintf("hub.federation.peers[%d].ca_file", i), peer.CAFile)
	}
	for _, vc := range cfg.Volumes {
		add("volume:"+vc.Name+".encrypt_key_file", extraString(vc, "encrypt_key_file"))
	}
	return refs
}

// CollectExternalFiles 收集 opt-in 外部文件并为每个唯一真实路径分配归档相对路径。
// 位于已备份物理 root 内的文件跳过（由 root 映射自动覆盖）；缺失/非普通文件 fail-closed。
func CollectExternalFiles(cfg *config.Config, plan *Plan) ([]ExternalFileSpec, []string, error) {
	var specs []ExternalFileSpec
	var warnings []string
	seen := map[string]struct{}{}
	for _, ref := range collectExternalFileRefs(cfg) {
		canon := canonicalRootPath(ref.path)
		if canon == "" {
			continue
		}
		if plan != nil && planPathInsideAnyRoot(plan, canon) {
			continue
		}
		if _, ok := seen[canon]; ok {
			continue
		}
		fi, err := os.Stat(canon)
		if err != nil {
			return nil, warnings, fmt.Errorf("databackup: 外部文件 %s（%s）不可用: %w", ref.name, ref.path, err)
		}
		if !fi.Mode().IsRegular() {
			return nil, warnings, fmt.Errorf("databackup: 外部文件 %s（%s）不是普通文件", ref.name, ref.path)
		}
		seen[canon] = struct{}{}
		specs = append(specs, ExternalFileSpec{Name: ref.name, OriginalPath: canon})
	}
	sort.Slice(specs, func(i, j int) bool { return specs[i].Name < specs[j].Name })
	for i := range specs {
		specs[i].ArchivePath = fmt.Sprintf("files/%04d", i+1)
	}
	warnings = append(warnings, excludedExternalFileWarnings(cfg)...)
	return specs, warnings, nil
}

func excludedExternalFileWarnings(cfg *config.Config) []string {
	var warnings []string
	if cfg == nil {
		return nil
	}
	if p := strings.TrimSpace(cfg.Logging.File); p != "" {
		warnings = append(warnings, fmt.Sprintf("外部文件 logging.file（%s）不纳入 --include-external-files（日志文件按运行环境适配，恢复后请确认路径可写/调整）", p))
	}
	for _, vc := range cfg.Volumes {
		if p := extraString(vc, "binary_path"); p != "" {
			warnings = append(warnings, fmt.Sprintf("外部文件 volume:%s.binary_path（%s）不纳入 --include-external-files（外部后端二进制/插件需在新机准备）", vc.Name, p))
		}
	}
	return warnings
}

func planPathInsideAnyRoot(plan *Plan, canonical string) bool {
	for _, r := range plan.Roots {
		if r.CoveredBy != "" || strings.TrimSpace(r.OriginalPath) == "" {
			continue
		}
		if _, ok := pathWithin(canonical, canonicalRootPath(r.OriginalPath)); ok {
			return true
		}
	}
	return false
}

// StageExternalFiles 将外部文件以 0600 复制到 staging root，供归档后整体清理。
func StageExternalFiles(specs []ExternalFileSpec, dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("databackup: 创建外部文件 staging 目录失败: %w", err)
	}
	for _, spec := range specs {
		if err := stageOneExternalFile(spec, dir); err != nil {
			return err
		}
	}
	return nil
}

func stageOneExternalFile(spec ExternalFileSpec, dir string) error {
	src, err := os.Open(spec.OriginalPath)
	if err != nil {
		return fmt.Errorf("databackup: 打开外部文件 %s（%s）失败: %w", spec.Name, spec.OriginalPath, err)
	}
	defer src.Close()
	before, err := src.Stat()
	if err != nil || !before.Mode().IsRegular() {
		return fmt.Errorf("databackup: 外部文件 %s（%s）不是普通文件或不可 stat", spec.Name, spec.OriginalPath)
	}
	rel := filepath.FromSlash(spec.ArchivePath)
	dstPath := filepath.Join(dir, rel)
	if merr := os.MkdirAll(filepath.Dir(dstPath), 0o700); merr != nil {
		return fmt.Errorf("databackup: 创建外部文件目录失败: %w", merr)
	}
	dst, err := os.OpenFile(dstPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("databackup: 创建外部文件 staging 失败: %w", err)
	}
	n, copyErr := io.Copy(dst, src)
	if copyErr == nil {
		copyErr = dst.Sync()
	}
	closeErr := dst.Close()
	if copyErr != nil {
		return fmt.Errorf("databackup: 复制外部文件 %s 失败: %w", spec.Name, copyErr)
	}
	if closeErr != nil {
		return fmt.Errorf("databackup: 关闭外部文件 %s staging 失败: %w", spec.Name, closeErr)
	}
	after, err := os.Stat(spec.OriginalPath)
	if err != nil {
		return fmt.Errorf("databackup: 复查外部文件 %s 失败: %w", spec.Name, err)
	}
	if n != before.Size() || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return fmt.Errorf("databackup: 外部文件 %s 在复制期间被修改", spec.Name)
	}
	return nil
}
