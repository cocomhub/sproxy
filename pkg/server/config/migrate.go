// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package config

// migrate.go 承载配置 schema 版本与原始 YAML 迁移：
//   - 版本缺省/缺失 = 1（历史配置兼容）；高于当前版本 fail-closed；
//   - MigrateRawYAML 只操作原始 YAML（保留注释/格式），不读取 Viper/env/flag 生效值；
//   - 迁移链按版本 N→N+1 纯函数追加，当前版本 1 尚无跨版本步骤（框架就绪）。

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strconv"

	"gopkg.in/yaml.v3"
)

// MigrateOptions 控制原始 YAML 配置迁移。
type MigrateOptions struct {
	// KeepUnknown 允许保留当前 Config 模型未识别的键（默认 false：未知键 fail-closed，
	// 防迁移写回时静默丢配置）。
	KeepUnknown bool
	// PathVars 可选：非空时校验迁移结果前用这些路径变量解析 base_dir/${VAR}
	// （供 restore --portable-config 校验保留模板的配置；不写回文件）。
	PathVars map[string]string
}

// ConfigMigrationReport 是配置迁移报告（CLI --json 可直接输出）。
type ConfigMigrationReport struct {
	FromVersion int      `json:"from_version"`
	ToVersion   int      `json:"to_version"`
	Steps       []string `json:"steps"`
	Changes     []string `json:"changes"`
	Warnings    []string `json:"warnings,omitempty"`
	Blockers    []string `json:"blockers,omitempty"`
	// Error 仅 CLI JSON 错误输出时填充（迁移失败原因；正常报告为空）。
	Error string `json:"error,omitempty"`
}

// rawConfigMigration 是单版本原始 YAML 迁移步骤（from → from+1）。
type rawConfigMigration struct {
	name  string
	apply func(root *yaml.Node) ([]string, error)
}

// rawConfigMigrations 按 from 版本索引；后续版本在此追加，禁止跳号。
var rawConfigMigrations = map[int]rawConfigMigration{}

func checkConfigVersion(v int) error {
	if v < 1 {
		return fmt.Errorf("config_version=%d 非法（须 >= 1）", v)
	}
	if v > ConfigVersionCurrent {
		return fmt.Errorf("config_version=%d 高于当前二进制支持版本 %d（请升级 sproxy）", v, ConfigVersionCurrent)
	}
	return nil
}

// MigrateRawYAML 对原始配置 YAML 执行 schema 版本迁移（不读写文件、不接触 env/flag）。
func MigrateRawYAML(data []byte, opts MigrateOptions) ([]byte, ConfigMigrationReport, error) {
	report := ConfigMigrationReport{ToVersion: ConfigVersionCurrent}
	checkData, legacyKeys, lerr := stripKnownLegacyConfigKeys(data)
	if lerr != nil {
		return nil, report, lerr
	}
	if !opts.KeepUnknown {
		if err := checkKnownConfigFields(checkData); err != nil {
			return nil, report, fmt.Errorf("配置含未知键（如确认保留请显式 --keep-unknown）: %w", err)
		}
	}
	for _, key := range legacyKeys {
		report.Warnings = append(report.Warnings, fmt.Sprintf("配置键 %s 已废弃/被忽略，迁移保留原样；请按文档迁移", key))
	}
	doc, err := parseConfigDocument(data)
	if err != nil {
		return nil, report, err
	}
	root := doc.Content[0]
	versionNode, existing, from, err := detectConfigVersion(root)
	if err != nil {
		return nil, report, err
	}
	report.FromVersion = from
	if merr := applyConfigMigrations(root, from, &report); merr != nil {
		return nil, report, merr
	}
	ensureConfigVersion(root, versionNode, existing, from, &report)
	out, eerr := encodeAndValidateConfig(doc, opts.PathVars)
	if eerr != nil {
		return nil, report, eerr
	}
	return out, report, nil
}

func parseConfigDocument(data []byte) (*yaml.Node, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}}, nil
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("解析配置 YAML 失败: %w", err)
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("配置根必须是 YAML 映射")
	}
	return &doc, nil
}

func detectConfigVersion(root *yaml.Node) (node *yaml.Node, existing bool, from int, err error) {
	node, existing = findMapValue(root, "config_version")
	if !existing {
		return nil, false, ConfigVersionCurrent, nil
	}
	if node.Kind != yaml.ScalarNode {
		return nil, true, 0, errors.New("config_version 必须是整数")
	}
	v, convErr := strconv.Atoi(node.Value)
	if convErr != nil {
		return nil, true, 0, fmt.Errorf("config_version=%q 非法: 须为整数", node.Value)
	}
	if verr := checkConfigVersion(v); verr != nil {
		return nil, true, 0, verr
	}
	return node, true, v, nil
}

func applyConfigMigrations(root *yaml.Node, from int, report *ConfigMigrationReport) error {
	for v := from; v < ConfigVersionCurrent; v++ {
		step, ok := rawConfigMigrations[v]
		if !ok {
			return fmt.Errorf("缺少配置迁移步骤 %d→%d", v, v+1)
		}
		changes, err := step.apply(root)
		if err != nil {
			return fmt.Errorf("配置迁移 %s 失败: %w", step.name, err)
		}
		report.Steps = append(report.Steps, step.name)
		report.Changes = append(report.Changes, changes...)
	}
	return nil
}

func ensureConfigVersion(root, versionNode *yaml.Node, existing bool, from int, report *ConfigMigrationReport) {
	if existing {
		if versionNode.Value != strconv.Itoa(ConfigVersionCurrent) {
			versionNode.Value = strconv.Itoa(ConfigVersionCurrent)
			report.Changes = append(report.Changes, fmt.Sprintf("config_version %d → %d", from, ConfigVersionCurrent))
		}
		return
	}
	root.Content = append(root.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "config_version"},
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.Itoa(ConfigVersionCurrent)},
	)
	report.Changes = append(report.Changes, fmt.Sprintf("补充 config_version=%d", ConfigVersionCurrent))
}

func encodeAndValidateConfig(doc *yaml.Node, pathVars map[string]string) ([]byte, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return nil, fmt.Errorf("序列化迁移配置失败: %w", err)
	}
	if err := enc.Close(); err != nil {
		return nil, fmt.Errorf("关闭配置编码器失败: %w", err)
	}
	out := buf.Bytes()
	if err := validateMigratedBytes(out, pathVars); err != nil {
		return nil, fmt.Errorf("迁移结果校验失败: %w", err)
	}
	return out, nil
}

func findMapValue(root *yaml.Node, key string) (*yaml.Node, bool) {
	if root == nil || root.Kind != yaml.MappingNode {
		return nil, false
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value == key {
			return root.Content[i+1], true
		}
	}
	return nil, false
}

// knownLegacyConfigKeys 是当前配置模型已不再读取、但历史部署仍可能存在的顶层键
// （LoadConfig 对其静默忽略/启动告警）。迁移校验不把它们当"未知键"拒绝，而是告警并原样保留。
var knownLegacyConfigKeys = map[string]struct{}{
	"access_keys": {},
	"tunnel_key":  {},
	"log_level":   {},
	"log_format":  {},
}

// knownLegacyNestedConfigKeys 是已知历史废弃的嵌套键（父键 → 子键集合）；
// 例如旧版 trusted_volume.direct_download 已移除，LoadConfig 忽略。
var knownLegacyNestedConfigKeys = map[string]map[string]struct{}{
	"trusted_volume": {"direct_download": {}},
}

func stripKnownLegacyConfigKeys(data []byte) ([]byte, []string, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		// 保留给后续 parseConfigDocument/decoder 报更精确的解析错误。
		return data, nil, nil
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return data, nil, nil
	}
	root := doc.Content[0]
	content, legacy := stripRootLegacyContent(root)
	if len(legacy) == 0 {
		return data, nil, nil
	}
	copyRoot := *root
	copyRoot.Content = content
	copyDoc := doc
	copyDoc.Content = []*yaml.Node{&copyRoot}
	out, err := yaml.Marshal(&copyDoc)
	if err != nil {
		return nil, nil, fmt.Errorf("剥离历史废弃键失败: %w", err)
	}
	return out, legacy, nil
}

func stripRootLegacyContent(root *yaml.Node) ([]*yaml.Node, []string) {
	content := make([]*yaml.Node, 0, len(root.Content))
	var legacy []string
	for i := 0; i+1 < len(root.Content); i += 2 {
		key := root.Content[i].Value
		val := root.Content[i+1]
		if _, ok := knownLegacyConfigKeys[key]; ok {
			legacy = append(legacy, key)
			continue
		}
		if nested, ok := knownLegacyNestedConfigKeys[key]; ok && val.Kind == yaml.MappingNode {
			filtered, removed := stripLegacyMapKeys(val, nested)
			if len(removed) > 0 {
				legacy = append(legacy, qualifyLegacyKeys(key, removed)...)
				content = append(content, root.Content[i], filtered)
				continue
			}
		}
		content = append(content, root.Content[i], val)
	}
	return content, legacy
}

func qualifyLegacyKeys(parent string, children []string) []string {
	out := make([]string, 0, len(children))
	for _, child := range children {
		out = append(out, parent+"."+child)
	}
	return out
}

func stripLegacyMapKeys(node *yaml.Node, legacy map[string]struct{}) (*yaml.Node, []string) {
	if node == nil || node.Kind != yaml.MappingNode {
		return node, nil
	}
	out := make([]*yaml.Node, 0, len(node.Content))
	var removed []string
	for i := 0; i+1 < len(node.Content); i += 2 {
		if _, ok := legacy[node.Content[i].Value]; ok {
			removed = append(removed, node.Content[i].Value)
			continue
		}
		out = append(out, node.Content[i], node.Content[i+1])
	}
	if len(removed) == 0 {
		return node, nil
	}
	cp := *node
	cp.Content = out
	return &cp, removed
}

func checkKnownConfigFields(data []byte) error {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	for {
		var probe Config
		err := dec.Decode(&probe)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func validateMigratedBytes(out []byte, pathVars map[string]string) error {
	cfg := Default()
	if err := yaml.Unmarshal(out, cfg); err != nil {
		return err
	}
	if err := checkConfigVersion(cfg.ConfigVersion); err != nil {
		return err
	}
	cfg.SetDefaults()
	if len(pathVars) > 0 {
		if err := resolveConfigPaths(cfg, PathLoadOptions{Vars: pathVars}); err != nil {
			return fmt.Errorf("路径变量解析失败: %w", err)
		}
	} else if err := validateConfigPathTemplateSyntax(cfg); err != nil {
		return fmt.Errorf("路径变量模板语法错误: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	return nil
}
