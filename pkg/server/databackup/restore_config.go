// state-write-exempt: 备份恢复的原始配置/卷记录/journal staging 写盘，不属 StateStore 状态存储。
// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/cocomhub/sproxy/internal/atomicfile"
	"github.com/cocomhub/sproxy/pkg/server/config"
	"gopkg.in/yaml.v3"
)

// rewriteRestoreConfig 重写配置中的 root 路径（yaml.Node 保留注释/未知字段），随后执行配置 schema 迁移与校验。
func rewriteRestoreConfig(raw []byte, plan *RestorePlan, keepUnknown bool) ([]byte, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, fmt.Errorf("databackup: 归档配置为空")
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("databackup: 解析归档配置失败: %w", err)
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("databackup: 归档配置根不是映射")
	}
	root := doc.Content[0]
	rewriteConfigRootPaths(root, plan)
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return nil, fmt.Errorf("databackup: 序列化恢复配置失败: %w", err)
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	migrated, _, err := config.MigrateRawYAML(buf.Bytes(), config.MigrateOptions{KeepUnknown: keepUnknown})
	if err != nil {
		return nil, fmt.Errorf("databackup: 恢复配置校验/迁移失败: %w", err)
	}
	return migrated, nil
}

func rewriteConfigRootPaths(root *yaml.Node, plan *RestorePlan) {
	rewriteStorageRootNode(root, plan)
	if n, ok := findYamlMapValue(root, "volumes"); ok {
		rewriteVolumesNode(n, plan)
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

func rewriteVolumesNode(seq *yaml.Node, plan *RestorePlan) {
	rewriteYAMLSequence(seq, func(item *yaml.Node) {
		if item.Kind != yaml.MappingNode {
			return
		}
		if rn, ok := findYamlMapValue(item, "root"); ok {
			rn.Value = rewriteRestorePathValue(rn.Value, plan)
		}
		if extra, ok := findYamlMapValue(item, "extra"); ok && extra.Kind == yaml.MappingNode {
			if er, eok := findYamlMapValue(extra, "root"); eok && er.Kind == yaml.ScalarNode {
				er.Value = rewriteRestorePathValue(er.Value, plan)
			}
		}
	})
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
	oldPath := oldConfigPath(trim, plan)
	if mapped, ok := plan.MapOldPath(oldPath); ok {
		return mapped
	}
	return v
}

func oldConfigPath(v string, plan *RestorePlan) string {
	if v == "" || filepath.IsAbs(v) {
		return v
	}
	if plan != nil && filepath.IsAbs(plan.Manifest.WorkDir) {
		return filepath.Join(plan.Manifest.WorkDir, v)
	}
	return v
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

// rewriteStagedVolumeRecords 重写 staging 中用户卷记录 JSON 的 root 字段（保留 extra_enc/未知字段）。
func rewriteStagedVolumeRecords(stagingRoots []string, plan *RestorePlan) (int, error) {
	total := 0
	for _, staging := range stagingRoots {
		n, err := rewriteVolumeRecordsUnderStaging(staging, plan)
		if err != nil {
			return total, err
		}
		total += n
	}
	return total, nil
}

func rewriteVolumeRecordsUnderStaging(staging string, plan *RestorePlan) (int, error) {
	owners, err := os.ReadDir(staging)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	total := 0
	for _, owner := range owners {
		if !owner.IsDir() {
			continue
		}
		n, oerr := rewriteOwnerVolumeRecords(filepath.Join(staging, owner.Name(), "meta", "volume"), plan)
		if oerr != nil {
			return total, oerr
		}
		total += n
	}
	return total, nil
}

func rewriteOwnerVolumeRecords(dir string, plan *RestorePlan) (int, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("databackup: 读取用户卷记录目录 %q 失败: %w", dir, err)
	}
	count := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		changed, rerr := rewriteVolumeRecordJSON(filepath.Join(dir, e.Name()), plan)
		if rerr != nil {
			return count, rerr
		}
		if changed {
			count++
		}
	}
	return count, nil
}

func rewriteVolumeRecordJSON(path string, plan *RestorePlan) (bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	var obj map[string]json.RawMessage
	if uerr := json.Unmarshal(data, &obj); uerr != nil {
		return false, fmt.Errorf("databackup: 解析用户卷记录 %q 失败: %w", path, uerr)
	}
	raw, ok := obj["root"]
	if !ok {
		return false, nil
	}
	var oldRoot string
	if uerr := json.Unmarshal(raw, &oldRoot); uerr != nil {
		return false, fmt.Errorf("databackup: 用户卷记录 %q 的 root 不是字符串: %w", path, uerr)
	}
	newRoot, mapped := plan.MapOldPath(oldRoot)
	if !mapped || newRoot == oldRoot {
		return false, nil
	}
	encoded, err := json.Marshal(newRoot)
	if err != nil {
		return false, err
	}
	obj["root"] = encoded
	out, err := json.MarshalIndent(obj, "", "  ")
	if err != nil {
		return false, err
	}
	if err := atomicfile.WriteFile(path, out, 0o600); err != nil {
		return false, fmt.Errorf("databackup: 写回用户卷记录 %q 失败: %w", path, err)
	}
	return true, nil
}
