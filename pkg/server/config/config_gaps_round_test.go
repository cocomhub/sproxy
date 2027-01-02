// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package config

// config_gaps_round_test.go 补齐 config 包剩余低覆盖纯函数：
//   - EffectiveTrashRetention / EffectiveDownloadTokenTTL（0%）：<=0 默认 / >0 透传；
//   - MarkUICachePool（0%）与 nil Config 安全；
//   - ValidateNewCachePool（0%）：合法/非法名/重复/空盘/路径重叠/数值越界；
//   - PathResolveSnapshot（0%）与 ResolvePathExpression（0%）/ResolvePathExpressionForOS；
//   - resolvePeerPathFields / validatePeerPathTemplateSyntax / validateCachePoolPathTemplateSyntax；
//   - extraIntValue（60%）、ensureConfigVersion（71.4%）、validateMigratedBytes（64.3%）分支。

import (
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestEffectiveRetentionAndTokenTTL(t *testing.T) {
	t.Parallel()
	if got := EffectiveTrashRetention(0); got != DefaultTrashRetention {
		t.Fatalf("ttl=0 应默认 %v，got %v", DefaultTrashRetention, got)
	}
	if got := EffectiveTrashRetention(-time.Hour); got != DefaultTrashRetention {
		t.Fatalf("ttl<0 应默认 %v，got %v", DefaultTrashRetention, got)
	}
	if got := EffectiveTrashRetention(2 * time.Hour); got != 2*time.Hour {
		t.Fatalf("ttl>0 应透传，got %v", got)
	}
	if got := EffectiveDownloadTokenTTL(0); got != DefaultDownloadTokenTTL {
		t.Fatalf("ttl=0 应默认 %v，got %v", DefaultDownloadTokenTTL, got)
	}
	if got := EffectiveDownloadTokenTTL(-time.Minute); got != DefaultDownloadTokenTTL {
		t.Fatalf("ttl<0 应默认 %v，got %v", DefaultDownloadTokenTTL, got)
	}
	if got := EffectiveDownloadTokenTTL(15 * time.Minute); got != 15*time.Minute {
		t.Fatalf("ttl>0 应透传，got %v", got)
	}
}

func TestMarkUICachePoolAndNilConfig(t *testing.T) {
	t.Parallel()
	var nilCfg *Config
	nilCfg.MarkUICachePool("p", true)
	if nilCfg.UICachePool("p") || nilCfg.RemoveCachePool("p") {
		t.Fatal("nil Config 应安全返回 false")
	}

	c := Default()
	if c.UICachePool("ui-pool") {
		t.Fatal("未登记不应视为 UI 池")
	}
	c.MarkUICachePool("ui-pool", true)
	if !c.UICachePool("ui-pool") {
		t.Fatal("MarkUICachePool(true) 应登记")
	}
	c.MarkUICachePool("ui-pool", false)
	if c.UICachePool("ui-pool") {
		t.Fatal("MarkUICachePool(false) 应撤销")
	}
	// 未初始化的 map 上撤销也不 panic。
	raw := &Config{}
	raw.MarkUICachePool("ghost", false)
	if raw.UICachePool("ghost") {
		t.Fatal("撤销后不应存在")
	}

	// RemoveCachePool 仅移除同名声明并清 UI 归属。
	c.CachePools = []CachePoolConfig{{Name: "keep"}, {Name: "drop"}}
	c.MarkUICachePool("drop", true)
	if !c.RemoveCachePool("drop") {
		t.Fatal("RemoveCachePool 应返回 true")
	}
	if len(c.CachePools) != 1 || c.CachePools[0].Name != "keep" || c.UICachePool("drop") {
		t.Fatalf("RemoveCachePool 结果不符: %+v ui=%v", c.CachePools, c.UICachePool("drop"))
	}
	if c.RemoveCachePool("ghost") {
		t.Fatal("移除不存在池应 false")
	}
}

func TestValidateNewCachePool_Branches(t *testing.T) {
	t.Parallel()
	var nilCfg *Config
	if err := nilCfg.ValidateNewCachePool(CachePoolConfig{Name: "p"}); err == nil {
		t.Fatal("nil Config 应报错")
	}

	c := Default()
	c.StorageRoot = t.TempDir()
	valid := CachePoolConfig{Name: "p1", Storages: []CacheStorageConfig{{Path: t.TempDir(), MaxBytes: 1 << 20}}}
	if err := c.ValidateNewCachePool(valid); err != nil {
		t.Fatalf("合法新池应通过: %v", err)
	}
	if len(c.CachePools) != 0 {
		t.Fatalf("ValidateNewCachePool 不应把声明并入配置: %+v", c.CachePools)
	}

	cases := []struct {
		name string
		decl CachePoolConfig
		want string
	}{
		{"empty_name", CachePoolConfig{Storages: valid.Storages}, "name 为空"},
		{"bad_name", CachePoolConfig{Name: "../bad", Storages: valid.Storages}, "非法"},
		{"no_storages", CachePoolConfig{Name: "p2"}, "未配置任何 storages"},
		{"neg_max_bytes", CachePoolConfig{Name: "p3", MaxBytes: -1, Storages: valid.Storages}, "不能为负"},
		{"watermark_high", CachePoolConfig{Name: "p4", Watermark: 1.5, Storages: valid.Storages}, "watermark"},
		{"watermark_nan", CachePoolConfig{Name: "p5", Watermark: math.NaN(), Storages: valid.Storages}, "watermark"},
		{"watermark_inf", CachePoolConfig{Name: "p6", Watermark: math.Inf(1), Storages: valid.Storages}, "watermark"},
		{"overlap_storage_root", CachePoolConfig{Name: "p7", Storages: []CacheStorageConfig{{Path: filepath.Join(c.StorageRoot, "cache"), MaxBytes: 1 << 20}}}, "重叠"},
		{"overlap_same_root", CachePoolConfig{Name: "p8", Storages: []CacheStorageConfig{{Path: c.StorageRoot, MaxBytes: 1 << 20}}}, "重叠"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := c.ValidateNewCachePool(tc.decl)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("%s: err=%v want 含 %q", tc.name, err, tc.want)
			}
		})
	}

	// 与现有池重名 ⇒ 拒绝。
	cDup := Default()
	cDup.StorageRoot = t.TempDir()
	cDup.CachePools = []CachePoolConfig{{Name: "dup", Watermark: 0.8, Storages: []CacheStorageConfig{{Path: t.TempDir(), MaxBytes: 1 << 20}}}}
	if err := cDup.ValidateNewCachePool(CachePoolConfig{Name: "dup", Storages: []CacheStorageConfig{{Path: t.TempDir(), MaxBytes: 1 << 20}}}); err == nil || !strings.Contains(err.Error(), "重复") {
		t.Fatalf("重名应报重复，got %v", err)
	}
}

func TestPathResolveSnapshotAndExpressions(t *testing.T) {
	t.Parallel()
	var nilCfg *Config
	if got := nilCfg.PathResolveSnapshot(); got.BaseDir != "" || got.Variables != nil {
		t.Fatalf("nil Config 快照应零值: %+v", got)
	}
	c := &Config{BaseDir: "/base", resolvedPathVars: map[string]string{"ROOT": "/data"}}
	snap := c.PathResolveSnapshot()
	if snap.BaseDir != "/base" || snap.Variables["ROOT"] != "/data" {
		t.Fatalf("快照内容不符: %+v", snap)
	}
	snap.Variables["ROOT"] = "/changed"
	if c.resolvedPathVars["ROOT"] != "/data" {
		t.Fatal("快照变量应为副本，修改不得影响配置")
	}
	empty := (&Config{BaseDir: "/b"}).PathResolveSnapshot()
	if empty.Variables != nil {
		t.Fatalf("无变量时 Variables 应 nil，got %+v", empty.Variables)
	}

	// ResolvePathExpression：展开 + 相对 baseDir 规范化 + 缺变量报错（绝对路径用临时目录保证跨平台）。
	base := t.TempDir()
	dataDir := filepath.Join(base, "data")
	got, err := ResolvePathExpression("${ROOT}/sub", base, map[string]string{"ROOT": dataDir})
	if err != nil || got != filepath.Join(dataDir, "sub") {
		t.Fatalf("ResolvePathExpression 展开不符: %q err=%v", got, err)
	}
	got, err = ResolvePathExpression("rel/sub", base, nil)
	if err != nil || got != filepath.Join(base, "rel", "sub") {
		t.Fatalf("相对路径应拼 baseDir: %q err=%v", got, err)
	}
	if got, err := ResolvePathExpression("", base, nil); err != nil || got != "" {
		t.Fatalf("空串应返回空: %q %v", got, err)
	}
	if _, err := ResolvePathExpression("${MISSING}/x", base, nil); err == nil {
		t.Fatal("缺变量应报错")
	}

	// ResolvePathExpressionForOS：跨 OS 语义（Windows 路径在非 Windows 上仍识别）。
	if got, err := ResolvePathExpressionForOS("", "/base", nil, "windows"); err != nil || got != "" {
		t.Fatalf("空串应返回空: %q %v", got, err)
	}
	if _, err := ResolvePathExpressionForOS("${MISSING}/x", "/base", nil, "linux"); err == nil {
		t.Fatal("缺变量应报错")
	}
	if got, err := ResolvePathExpressionForOS(`C:\data\sub`, "", nil, "windows"); err != nil || got != "C:/data/sub" {
		t.Fatalf("Windows 路径应规范为正斜杠: %q err=%v", got, err)
	}
}

func TestResolvePeerPathFieldsAndTemplateSyntax(t *testing.T) {
	t.Parallel()
	baseDir := t.TempDir()
	certsDir := filepath.Join(baseDir, "certs")
	cfg := &Config{Hub: HubConfig{Federation: FederationConfig{Peers: []FederationPeerConfig{
		{CAFile: "${CA_DIR}/ca.pem"},
		{CAFile: "relative/ca.pem"},
	}}}}
	used := false
	if err := resolvePeerPathFields(cfg, map[string]string{"CA_DIR": certsDir}, baseDir, &used); err != nil {
		t.Fatalf("resolvePeerPathFields: %v", err)
	}
	if !used {
		t.Fatal("使用变量时应置 usedVars=true")
	}
	if got := cfg.Hub.Federation.Peers[0].CAFile; got != filepath.Join(certsDir, "ca.pem") {
		t.Fatalf("peer[0].ca_file 展开不符: %q", got)
	}
	if got := cfg.Hub.Federation.Peers[1].CAFile; got != filepath.Join(baseDir, "relative", "ca.pem") {
		t.Fatalf("peer[1].ca_file 应拼 baseDir: %q", got)
	}
	// 缺变量 ⇒ 错误。
	bad := &Config{Hub: HubConfig{Federation: FederationConfig{Peers: []FederationPeerConfig{{CAFile: "${NOPE}/ca.pem"}}}}}
	if err := resolvePeerPathFields(bad, nil, "", nil); err == nil {
		t.Fatal("缺变量应报错")
	}
	// 空 peer 列表 ⇒ nil。
	if err := resolvePeerPathFields(&Config{}, nil, "", nil); err != nil {
		t.Fatalf("无 peers 应 nil，got %v", err)
	}

	// 模板语法校验：合法占位符通过；未闭合 / 非法变量名拒绝。
	good := &Config{Hub: HubConfig{Federation: FederationConfig{Peers: []FederationPeerConfig{{CAFile: "${CA_DIR}/ca.pem"}}}}}
	if err := validatePeerPathTemplateSyntax(good); err != nil {
		t.Fatalf("合法 peer 模板应通过: %v", err)
	}
	unclosed := &Config{Hub: HubConfig{Federation: FederationConfig{Peers: []FederationPeerConfig{{CAFile: "${BAD"}}}}}
	if err := validatePeerPathTemplateSyntax(unclosed); err == nil || !strings.Contains(err.Error(), "未闭合") {
		t.Fatalf("未闭合模板应报错，got %v", err)
	}
	badName := &Config{Hub: HubConfig{Federation: FederationConfig{Peers: []FederationPeerConfig{{CAFile: "${1bad}/x"}}}}}
	if err := validatePeerPathTemplateSyntax(badName); err == nil || !strings.Contains(err.Error(), "非法路径变量名") {
		t.Fatalf("非法变量名应报错，got %v", err)
	}

	poolGood := &Config{CachePools: []CachePoolConfig{{Storages: []CacheStorageConfig{{Path: "${POOL_DIR}/a"}}}}}
	if err := validateCachePoolPathTemplateSyntax(poolGood); err != nil {
		t.Fatalf("合法 pool 模板应通过: %v", err)
	}
	poolBad := &Config{CachePools: []CachePoolConfig{{Storages: []CacheStorageConfig{{Path: "${BROKEN"}}}}}
	if err := validateCachePoolPathTemplateSyntax(poolBad); err == nil || !strings.Contains(err.Error(), "未闭合") {
		t.Fatalf("pool 未闭合模板应报错，got %v", err)
	}
}

func TestExtraIntValueAndEnsureConfigVersionAndMigratedBytes(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		in   any
		want int
	}{
		{int(3), 3},
		{int64(4), 4},
		{float64(5.9), 5},
		{"6", 0},
		{nil, 0},
	} {
		if got := extraIntValue(c.in); got != c.want {
			t.Fatalf("extraIntValue(%#v)=%d want %d", c.in, got, c.want)
		}
	}

	// ensureConfigVersion：已存在且已是当前版本 ⇒ 无变更；旧版本 ⇒ 更新并记 changes；缺失 ⇒ 追加并记 changes。
	nodeFrom := func(src string) *yaml.Node {
		t.Helper()
		var doc yaml.Node
		if err := yaml.Unmarshal([]byte(src), &doc); err != nil {
			t.Fatalf("yaml.Unmarshal: %v", err)
		}
		return doc.Content[0]
	}
	same := nodeFrom("config_version: 1\n")
	sameVer, ok := findMapValue(same, "config_version")
	if !ok {
		t.Fatal("构造节点应含 config_version")
	}
	report := &ConfigMigrationReport{}
	ensureConfigVersion(same, sameVer, true, ConfigVersionCurrent, report)
	if len(report.Changes) != 0 {
		t.Fatalf("已是当前版本不应记 changes: %v", report.Changes)
	}
	old := nodeFrom("config_version: 0\n")
	oldVer, _ := findMapValue(old, "config_version")
	report = &ConfigMigrationReport{}
	ensureConfigVersion(old, oldVer, true, 0, report)
	if oldVer.Value != "1" || len(report.Changes) != 1 || !strings.Contains(report.Changes[0], "config_version 0 → 1") {
		t.Fatalf("旧版本更新不符: value=%q changes=%v", oldVer.Value, report.Changes)
	}
	missing := nodeFrom("storage_root: /x\n")
	report = &ConfigMigrationReport{}
	ensureConfigVersion(missing, nil, false, ConfigVersionCurrent, report)
	if _, ok := findMapValue(missing, "config_version"); !ok {
		t.Fatal("缺失 config_version 应追加")
	}
	if len(report.Changes) != 1 || !strings.Contains(report.Changes[0], "补充 config_version") {
		t.Fatalf("补充版本 changes 不符: %v", report.Changes)
	}

	// validateMigratedBytes：合法通过；坏 YAML / 非法版本 / 模板语法错误拒绝。
	if err := validateMigratedBytes([]byte("config_version: 1\n"), nil); err != nil {
		t.Fatalf("最小合法迁移结果应通过: %v", err)
	}
	if err := validateMigratedBytes([]byte(":\n- bad"), nil); err == nil {
		t.Fatal("坏 YAML 应报错")
	}
	if err := validateMigratedBytes([]byte("config_version: 99\n"), nil); err == nil {
		t.Fatal("高于当前版本应报错")
	}
	if err := validateMigratedBytes([]byte("config_version: 1\nstorage_root: \"${BAD\"\n"), nil); err == nil || !strings.Contains(err.Error(), "模板") {
		t.Fatalf("路径模板语法错误应报错，got %v", err)
	}
}
