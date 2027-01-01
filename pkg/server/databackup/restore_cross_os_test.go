// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/config"
	"gopkg.in/yaml.v3"
)

func crossOSConfigRaw() string {
	return strings.Join([]string{
		"config_version: 1",
		"base_dir: ${BASE_DIR}",
		"storage_root: data",
		"volumes:",
		"  - name: main",
		"    root: data",
		"  - name: ext",
		"    type: local",
		"    root: ${VOL_ROOT}",
		"cache_pools:",
		"  - name: cache",
		"    storages:",
		"      - path: ${CACHE_ROOT}",
		"",
	}, "\n")
}

func TestMapOldPath_CrossOSFlavor(t *testing.T) {
	t.Parallel()
	newBase := canonicalRootPath(t.TempDir())
	windowsPlan := &RestorePlan{
		Manifest: Manifest{
			SourceOS:    "windows",
			PathBaseDir: `C:\Users\Alice\sproxy`,
			Roots: []RootSpec{
				{ID: "storage", OriginalPath: `C:\Users\Alice\sproxy\data`, Exists: true},
				{ID: "volume:ext", OriginalPath: `D:\Volumes\ext`, Exists: true},
			},
		},
		PathMap: []PathMapping{
			{OldRoot: `C:\Users\Alice\sproxy\data`, NewRoot: filepath.Join(newBase, "data")},
			{OldRoot: `D:\Volumes\ext`, NewRoot: filepath.Join(newBase, "volumes", "ext")},
		},
	}
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{`C:\Users\Alice\sproxy\data\alice\f.txt`, filepath.Join(newBase, "data", "alice", "f.txt"), true},
		{`c:/users/alice/SPROXY/data/alice/f.txt`, filepath.Join(newBase, "data", "alice", "f.txt"), true},
		{`D:\Volumes\ext\x.bin`, filepath.Join(newBase, "volumes", "ext", "x.bin"), true},
		{`C:\Users\Alice\sproxy2\data\x`, "", false},
	}
	for _, tc := range cases {
		got, ok := windowsPlan.MapOldPath(tc.in)
		if ok != tc.ok {
			t.Fatalf("MapOldPath(%q) ok=%v want %v (got %q)", tc.in, ok, tc.ok, got)
		}
		if tc.ok && got != tc.want {
			t.Fatalf("MapOldPath(%q)=%q want %q", tc.in, got, tc.want)
		}
	}
	posixPlan := &RestorePlan{
		Manifest: Manifest{
			SourceOS: "linux",
			Roots:    []RootSpec{{ID: "storage", OriginalPath: "/srv/alice/sproxy/data", Exists: true}},
		},
		PathMap: []PathMapping{{OldRoot: "/srv/alice/sproxy/data", NewRoot: filepath.Join(newBase, "data")}},
	}
	if got, ok := posixPlan.MapOldPath("/srv/alice/sproxy/data/a.txt"); !ok || got != filepath.Join(newBase, "data", "a.txt") {
		t.Fatalf("POSIX MapOldPath got=%q ok=%v", got, ok)
	}
	if _, ok := posixPlan.MapOldPath("/SRV/alice/sproxy/data/a.txt"); ok {
		t.Fatal("POSIX 路径应大小写敏感")
	}
}

func TestRewriteRestoreConfig_CrossOSWindowsArchivePortable(t *testing.T) {
	t.Parallel()
	newBase := canonicalRootPath(t.TempDir())
	newConfig := filepath.Join(newBase, "sproxy.yaml")
	plan := &RestorePlan{
		Manifest: Manifest{
			SourceOS:    "windows",
			PathBaseDir: `C:\Users\Alice\sproxy`,
			PathVariables: map[string]string{
				"BASE_DIR":   `C:\Users\Alice\sproxy`,
				"VOL_ROOT":   `D:\Volumes\ext`,
				"CACHE_ROOT": `C:\Users\Alice\sproxy\cache`,
			},
			Roots: []RootSpec{
				{ID: "storage", OriginalPath: `C:\Users\Alice\sproxy\data`, Exists: true},
				{ID: "volume:ext", OriginalPath: `D:\Volumes\ext`, Exists: true},
				{ID: "cache:cache:0", OriginalPath: `C:\Users\Alice\sproxy\cache`, Exists: true},
			},
		},
		PathMap: []PathMapping{
			{OldRoot: `C:\Users\Alice\sproxy\data`, NewRoot: filepath.Join(newBase, "data")},
			{OldRoot: `D:\Volumes\ext`, NewRoot: filepath.Join(newBase, "volumes", "ext")},
			{OldRoot: `C:\Users\Alice\sproxy\cache`, NewRoot: filepath.Join(newBase, "cache", "cache-0")},
		},
		ConfigOut:      newConfig,
		PortableConfig: true,
		TargetBase:     newBase,
	}
	out, warnings, bindings, err := rewriteRestoreConfig([]byte(crossOSConfigRaw()), plan, false)
	if err != nil {
		t.Fatalf("rewriteRestoreConfig: %v warnings=%v", err, warnings)
	}
	txt := string(out)
	for _, old := range []string{"Alice", `D:\Volumes`, "D:/Volumes", "C:/Users", `C:\Users`} {
		if strings.Contains(txt, old) {
			t.Fatalf("恢复配置不应含旧 Windows 路径片段 %q:\n%s", old, txt)
		}
	}
	if strings.Contains(txt, newBase) {
		t.Fatalf("portable 配置不应含新 base 绝对路径 %q:\n%s", newBase, txt)
	}
	for _, token := range []string{"base_dir: ${BASE_DIR}", "storage_root: data", "root: ${VOL_ROOT}", "path: ${CACHE_ROOT}"} {
		if !strings.Contains(txt, token) {
			t.Fatalf("portable 配置缺少模板 %q:\n%s", token, txt)
		}
	}
	if bindings["BASE_DIR"] != newBase ||
		bindings["VOL_ROOT"] != filepath.Join(newBase, "volumes", "ext") ||
		bindings["CACHE_ROOT"] != filepath.Join(newBase, "cache", "cache-0") {
		t.Fatalf("bindings=%v", bindings)
	}
	if werr := os.WriteFile(newConfig, out, 0o600); werr != nil {
		t.Fatal(werr)
	}
	restored, err := config.LoadConfigWithOptions(newConfig, config.PathLoadOptions{Vars: bindings})
	if err != nil {
		t.Fatalf("加载恢复配置失败: %v\n%s", err, txt)
	}
	if restored.StorageRoot != filepath.Join(newBase, "data") ||
		restored.CachePools[0].Storages[0].Path != filepath.Join(newBase, "cache", "cache-0") {
		t.Fatalf("解析结果不符: storage=%q cache=%q", restored.StorageRoot, restored.CachePools[0].Storages[0].Path)
	}
	foundExt := false
	for _, v := range restored.Volumes {
		if v.Name == "ext" {
			foundExt = true
			if v.Root != filepath.Join(newBase, "volumes", "ext") {
				t.Fatalf("ext root=%q", v.Root)
			}
		}
	}
	if !foundExt {
		t.Fatalf("volumes=%+v", restored.Volumes)
	}
}

func TestRewriteRestoreConfig_CrossOSPOSIXArchivePortable(t *testing.T) {
	t.Parallel()
	newBase := canonicalRootPath(t.TempDir())
	newConfig := filepath.Join(newBase, "sproxy.yaml")
	plan := &RestorePlan{
		Manifest: Manifest{
			SourceOS:    "linux",
			PathBaseDir: "/srv/alice/sproxy",
			PathVariables: map[string]string{
				"BASE_DIR":   "/srv/alice/sproxy",
				"VOL_ROOT":   "/mnt/volumes/ext",
				"CACHE_ROOT": "/srv/alice/sproxy/cache",
			},
			Roots: []RootSpec{
				{ID: "storage", OriginalPath: "/srv/alice/sproxy/data", Exists: true},
				{ID: "volume:ext", OriginalPath: "/mnt/volumes/ext", Exists: true},
				{ID: "cache:cache:0", OriginalPath: "/srv/alice/sproxy/cache", Exists: true},
			},
		},
		PathMap: []PathMapping{
			{OldRoot: "/srv/alice/sproxy/data", NewRoot: filepath.Join(newBase, "data")},
			{OldRoot: "/mnt/volumes/ext", NewRoot: filepath.Join(newBase, "volumes", "ext")},
			{OldRoot: "/srv/alice/sproxy/cache", NewRoot: filepath.Join(newBase, "cache", "cache-0")},
		},
		ConfigOut:      newConfig,
		PortableConfig: true,
		TargetBase:     newBase,
	}
	out, warnings, bindings, err := rewriteRestoreConfig([]byte(crossOSConfigRaw()), plan, false)
	if err != nil {
		t.Fatalf("rewriteRestoreConfig: %v warnings=%v", err, warnings)
	}
	txt := string(out)
	if strings.Contains(txt, "/srv/alice") || strings.Contains(txt, "/mnt/volumes") || strings.Contains(txt, newBase) {
		t.Fatalf("portable 恢复配置不应含旧/新绝对路径:\n%s", txt)
	}
	for _, token := range []string{"base_dir: ${BASE_DIR}", "storage_root: data", "root: ${VOL_ROOT}", "path: ${CACHE_ROOT}"} {
		if !strings.Contains(txt, token) {
			t.Fatalf("portable 配置缺少模板 %q:\n%s", token, txt)
		}
	}
	if bindings["BASE_DIR"] != newBase ||
		bindings["VOL_ROOT"] != filepath.Join(newBase, "volumes", "ext") ||
		bindings["CACHE_ROOT"] != filepath.Join(newBase, "cache", "cache-0") {
		t.Fatalf("bindings=%v", bindings)
	}
}

func TestRewriteRestoreConfig_LegacyAbsoluteConfigPortableWithTargetBase(t *testing.T) {
	t.Parallel()
	newBase := canonicalRootPath(t.TempDir())
	newConfig := filepath.Join(newBase, "sproxy.yaml")
	plan := &RestorePlan{
		Manifest: Manifest{
			SourceOS: "windows",
			WorkDir:  `C:\Users\Alice\sproxy`,
			Roots: []RootSpec{
				{ID: "storage", OriginalPath: `C:\Users\Alice\sproxy\data`, Exists: true},
				{ID: "volume:ext", OriginalPath: `D:\Volumes\ext`, Exists: true},
				{ID: "cache:cache:0", OriginalPath: `C:\Users\Alice\sproxy\cache`, Exists: true},
			},
		},
		PathMap: []PathMapping{
			{OldRoot: `C:\Users\Alice\sproxy\data`, NewRoot: filepath.Join(newBase, "data")},
			{OldRoot: `D:\Volumes\ext`, NewRoot: filepath.Join(newBase, "volumes", "ext")},
			{OldRoot: `C:\Users\Alice\sproxy\cache`, NewRoot: filepath.Join(newBase, "cache", "cache-0")},
		},
		ConfigOut:      newConfig,
		TargetBase:     newBase,
		PortableConfig: true,
	}
	raw := strings.Join([]string{
		"config_version: 1",
		`storage_root: C:\Users\Alice\sproxy\data`,
		"volumes:",
		"  - name: main",
		`    root: C:\Users\Alice\sproxy\data`,
		"  - name: ext",
		"    type: local",
		`    root: D:\Volumes\ext`,
		"cache_pools:",
		"  - name: cache",
		"    storages:",
		`      - path: C:\Users\Alice\sproxy\cache`,
		"",
	}, "\n")
	out, warnings, bindings, err := rewriteRestoreConfig([]byte(raw), plan, false)
	if err != nil {
		t.Fatalf("rewriteRestoreConfig: %v warnings=%v", err, warnings)
	}
	txt := string(out)
	for _, old := range []string{"Alice", `D:\Volumes`, "D:/Volumes", "C:/Users", `C:\Users`} {
		if strings.Contains(txt, old) {
			t.Fatalf("恢复配置不应含旧 Windows 路径片段 %q:\n%s", old, txt)
		}
	}
	if strings.Contains(txt, newBase) {
		t.Fatalf("portable 配置不应含新 base 绝对路径 %q:\n%s", newBase, txt)
	}
	for _, token := range []string{"base_dir: ${BASE_DIR}", "storage_root: data", "root: data", "root: volumes/ext", "path: cache/cache-0"} {
		if !strings.Contains(txt, token) {
			t.Fatalf("portable 配置缺少模板/相对路径 %q:\n%s", token, txt)
		}
	}
	if bindings["BASE_DIR"] != newBase {
		t.Fatalf("bindings=%v want BASE_DIR=%q", bindings, newBase)
	}
	if werr := os.WriteFile(newConfig, out, 0o600); werr != nil {
		t.Fatal(werr)
	}
	restored, err := config.LoadConfigWithOptions(newConfig, config.PathLoadOptions{Vars: bindings})
	if err != nil {
		t.Fatalf("加载恢复配置失败: %v\n%s", err, txt)
	}
	if restored.StorageRoot != filepath.Join(newBase, "data") {
		t.Fatalf("storage_root=%q", restored.StorageRoot)
	}
}

func TestValidatePortableRestoreOptions_RequiresTargetBaseForLegacyConfig(t *testing.T) {
	t.Parallel()
	manifest := Manifest{Config: &ConfigRecord{}}
	pathsOut := filepath.Join(t.TempDir(), "sproxy.paths.yaml")
	opts := RestoreOptions{PortableConfig: true, PathsOut: pathsOut}
	if _, err := validatePortableRestoreOptions(manifest, opts); err == nil || !strings.Contains(err.Error(), "--target-base") {
		t.Fatalf("缺少 base_dir/path_vars 且无 target-base 应拒绝, got %v", err)
	}
	opts.TargetBase = t.TempDir()
	if _, err := validatePortableRestoreOptions(manifest, opts); err != nil {
		t.Fatalf("提供 target-base 应允许合成 portable 配置: %v", err)
	}
}

func TestCrossOSRewrite_ExternalFilesAndUIPoolsAndVolumeRecord(t *testing.T) {
	t.Parallel()
	newBase := canonicalRootPath(t.TempDir())
	newExternal := filepath.Join(newBase, "external")
	newCache := filepath.Join(newBase, "cache", "uitest", "0")
	newVolRoot := filepath.Join(newBase, "volumes", "u1")
	plan := &RestorePlan{
		Manifest: Manifest{
			SourceOS: "windows",
			Roots: []RootSpec{
				{ID: "external_files", OriginalPath: "", Exists: true},
				{ID: "cache:uitest:0", OriginalPath: `C:\Users\Alice\sproxy\ui-cache`, Exists: true},
				{ID: "volume:u1", OriginalPath: `D:\Volumes\u1`, Exists: true},
			},
			ExternalFiles: []ExternalFileSpec{
				{Name: "tls.cert_file", OriginalPath: `C:\Users\Alice\certs\cert.pem`, ArchivePath: "files/0000"},
			},
		},
		Roots: []RestoreRoot{
			{RootID: "external_files", Target: newExternal},
		},
		PathMap: []PathMapping{
			{OldRoot: `C:\Users\Alice\sproxy\ui-cache`, NewRoot: newCache},
			{OldRoot: `D:\Volumes\u1`, NewRoot: newVolRoot},
		},
	}
	raw := "config_version: 1\ntls:\n  cert_file: C:\\Users\\Alice\\certs\\cert.pem\nstorage_root: /tmp/unused\n"
	out, _, _, err := rewriteRestoreConfig([]byte(raw), plan, false)
	if err != nil {
		t.Fatalf("rewrite external: %v", err)
	}
	wantCert := filepath.Join(newExternal, "files", "0000")
	if !strings.Contains(string(out), wantCert) {
		t.Fatalf("external cert 未映射到新目标 %q:\n%s", wantCert, out)
	}

	poolsPath := filepath.Join(t.TempDir(), "cache-pools.ui.yaml")
	if werr := os.WriteFile(poolsPath, []byte("version: 1\npools:\n  - name: uitest\n    storages:\n      - path: \"C:\\\\Users\\\\Alice\\\\sproxy\\\\ui-cache\"\n"), 0o600); werr != nil {
		t.Fatal(werr)
	}
	if _, rerr := rewriteOneStagedUIPools(poolsPath, plan); rerr != nil {
		t.Fatalf("rewrite UI pools: %v", rerr)
	}
	poolsOut, err := os.ReadFile(poolsPath)
	if err != nil {
		t.Fatal(err)
	}
	var poolsDoc struct {
		Pools []struct {
			Storages []struct {
				Path string `yaml:"path"`
			} `yaml:"storages"`
		} `yaml:"pools"`
	}
	if yerr := yaml.Unmarshal(poolsOut, &poolsDoc); yerr != nil {
		t.Fatal(yerr)
	}
	if len(poolsDoc.Pools) != 1 || len(poolsDoc.Pools[0].Storages) != 1 || poolsDoc.Pools[0].Storages[0].Path != newCache {
		t.Fatalf("UI pool 路径未跨 OS 映射: got=%+v want=%q\n%s", poolsDoc, newCache, poolsOut)
	}

	volRecord := filepath.Join(t.TempDir(), "u1.json")
	body := `{"root":"D:\\Volumes\\u1","extra":{"local_root":"D:\\Volumes\\u1\\local","title":"data"}}`
	if werr := os.WriteFile(volRecord, []byte(body), 0o600); werr != nil {
		t.Fatal(werr)
	}
	if changed, warnings, werr := rewriteVolumeRecordJSON(volRecord, plan); werr != nil || !changed {
		t.Fatalf("rewrite volume record changed=%v err=%v warnings=%v", changed, werr, warnings)
	}
	recOut, err := os.ReadFile(volRecord)
	if err != nil {
		t.Fatal(err)
	}
	var rec map[string]any
	if err := json.Unmarshal(recOut, &rec); err != nil {
		t.Fatal(err)
	}
	if rec["root"] != newVolRoot {
		t.Fatalf("volume root 未映射: %v want %q", rec["root"], newVolRoot)
	}
	extra, _ := rec["extra"].(map[string]any)
	if extra["local_root"] != filepath.Join(newVolRoot, "local") {
		t.Fatalf("local_root 未映射: %v", extra["local_root"])
	}
	if extra["title"] != "data" {
		t.Fatalf("普通元数据不应被改写: %v\n%s", extra["title"], recOut)
	}
}

func TestBuildManifest_SourceOSAndInference(t *testing.T) {
	t.Parallel()
	m := buildManifest(&Plan{}, CreateOptions{})
	if m.SourceOS == "" {
		t.Fatal("新归档 manifest 应记录 source_os")
	}
	m2 := buildManifest(&Plan{}, CreateOptions{SourceOS: "windows"})
	if m2.SourceOS != "windows" {
		t.Fatalf("显式 SourceOS 未生效: %q", m2.SourceOS)
	}
	inferred := Manifest{Roots: []RootSpec{{ID: "storage", OriginalPath: `C:\Users\Alice\sproxy\data`}}}
	if detectManifestOldPathFlavor(inferred) != oldPathWindows {
		t.Fatal("无 source_os 的旧 Windows 归档应按路径特征推断为 windows")
	}
	inferredPosix := Manifest{Roots: []RootSpec{{ID: "storage", OriginalPath: "/srv/alice/sproxy/data"}}}
	if detectManifestOldPathFlavor(inferredPosix) != oldPathPOSIX {
		t.Fatal("无 source_os 的 POSIX 归档应推断为 posix")
	}
}

func TestRewriteRestoreConfig_PortableExternalFileInsideBaseUsesRelative(t *testing.T) {
	t.Parallel()
	newBase := canonicalRootPath(t.TempDir())
	newConfig := filepath.Join(newBase, "sproxy.yaml")
	newExternal := filepath.Join(newBase, "external")
	plan := &RestorePlan{
		Manifest: Manifest{
			SourceOS:    "windows",
			PathBaseDir: `C:\Users\Alice\sproxy`,
			PathVariables: map[string]string{
				"BASE_DIR":   `C:\Users\Alice\sproxy`,
				"CERTS_ROOT": `C:\Users\Alice\certs`,
				"CACHE_ROOT": `C:\Users\Alice\sproxy\cache`,
			},
			Roots: []RootSpec{
				{ID: "storage", OriginalPath: `C:\Users\Alice\sproxy\data`, Exists: true},
				{ID: "external_files", OriginalPath: `C:\Users\Alice\AppData\Local\Temp\.sproxy-external-x`, Exists: true},
			},
			ExternalFiles: []ExternalFileSpec{
				{Name: "tls.cert_file", OriginalPath: `C:\Users\Alice\certs\cert.pem`, ArchivePath: "files/0000"},
				{Name: "tls.key_file", OriginalPath: `C:\Users\Alice\certs\key.pem`, ArchivePath: "files/0001"},
			},
		},
		Roots: []RestoreRoot{{RootID: "external_files", Target: newExternal}},
		PathMap: []PathMapping{
			{OldRoot: `C:\Users\Alice\sproxy\data`, NewRoot: filepath.Join(newBase, "data")},
			{OldRoot: `C:\Users\Alice\AppData\Local\Temp\.sproxy-external-x`, NewRoot: newExternal},
		},
		ConfigOut:      newConfig,
		TargetBase:     newBase,
		PortableConfig: true,
	}
	raw := strings.Join([]string{
		"config_version: 1",
		"base_dir: ${BASE_DIR}",
		"storage_root: data",
		"tls:",
		"  enabled: true",
		"  auto_tls: false",
		"  cert_file: ${CERTS_ROOT}/cert.pem",
		"  key_file: ${CERTS_ROOT}/key.pem",
		"",
	}, "\n")
	out, warnings, bindings, err := rewriteRestoreConfig([]byte(raw), plan, false)
	if err != nil {
		t.Fatalf("rewriteRestoreConfig: %v warnings=%v", err, warnings)
	}
	txt := string(out)
	if strings.Contains(txt, newBase) || strings.Contains(txt, "Alice") {
		t.Fatalf("portable 外部文件路径不应为绝对路径:\n%s", txt)
	}
	if !strings.Contains(txt, "cert_file: external/files/0000") || !strings.Contains(txt, "key_file: external/files/0001") {
		t.Fatalf("portable 外部文件路径应相对化:\n%s", txt)
	}
	foundRelWarn := false
	for _, w := range warnings {
		if strings.Contains(w, "相对路径") {
			foundRelWarn = true
		}
	}
	if !foundRelWarn {
		t.Fatalf("应产生相对路径降级告警: %v", warnings)
	}
	if err := os.WriteFile(newConfig, out, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := config.LoadConfigWithOptions(newConfig, config.PathLoadOptions{Vars: bindings}); err != nil {
		t.Fatalf("加载恢复配置失败: %v\n%s", err, txt)
	}
}
