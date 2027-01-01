// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFileTest(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadConfigWithOptions_PathVarsAndBaseDir(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	base := filepath.Join(dir, "base")
	cache := filepath.Join(dir, "cache")
	writeFileTest(t, filepath.Join(dir, "sproxy.paths.yaml"), "variables:\n  BASE_DIR: "+base+"\n  CACHE_ROOT: "+cache+"\n")
	cfgPath := filepath.Join(dir, "sproxy.yaml")
	writeFileTest(t, cfgPath, strings.Join([]string{
		"storage_root: data",
		"base_dir: ${BASE_DIR}",
		"path_vars:",
		"  DATA: ./fallback-data",
		"logging:",
		"  file: logs/sproxy.log",
		"tls:",
		"  cert_file: ${BASE_DIR}/certs/cert.pem",
		"  key_file: ${BASE_DIR}/certs/key.pem",
		"volumes:",
		"  - name: main",
		"    root: data",
		"  - name: keys",
		"    type: secrets",
		"    extra:",
		"      root: keys",
		"      index_snapshot_path: ${BASE_DIR}/data/meta/state/index.enc",
		"      secret_url: secrets://${BASE_DIR}/not-expanded",
		"cache_pools:",
		"  - name: main",
		"    storages:",
		"      - path: ${CACHE_ROOT}",
		"state_store:",
		"  dir: state",
		"pikpak:",
		"  download_dir: downloads",
		"repair_auto_backup_dir: repair",
		"protocol_salt_key: ${SECRET_NOT_EXPANDED}",
		"",
	}, "\n"))
	cwdBefore, _ := os.Getwd()
	opts := PathLoadOptions{Vars: map[string]string{"CACHE_ROOT": filepath.Join(dir, "cache-override")}}
	cfg, err := LoadConfigWithOptions(cfgPath, opts)
	if err != nil {
		t.Fatalf("LoadConfigWithOptions: %v", err)
	}
	cwdAfter, _ := os.Getwd()
	if cwdBefore != cwdAfter {
		t.Fatalf("解析路径不应改变 cwd: %q -> %q", cwdBefore, cwdAfter)
	}
	if cfg.BaseDir != base {
		t.Fatalf("base_dir=%q want %q", cfg.BaseDir, base)
	}
	if cfg.StorageRoot != filepath.Join(base, "data") {
		t.Fatalf("storage_root=%q", cfg.StorageRoot)
	}
	if cfg.Logging.File != filepath.Join(base, "logs", "sproxy.log") {
		t.Fatalf("logging.file=%q", cfg.Logging.File)
	}
	if cfg.TLS.CertFile != filepath.Join(base, "certs", "cert.pem") ||
		cfg.TLS.KeyFile != filepath.Join(base, "certs", "key.pem") {
		t.Fatalf("tls paths=%q/%q", cfg.TLS.CertFile, cfg.TLS.KeyFile)
	}
	if len(cfg.Volumes) != 2 || cfg.Volumes[0].Root != filepath.Join(base, "data") ||
		cfg.Volumes[1].Extra["root"] != filepath.Join(base, "keys") {
		t.Fatalf("volumes=%+v", cfg.Volumes)
	}
	if cfg.Volumes[1].Extra["index_snapshot_path"] != filepath.Join(base, "data", "meta", "state", "index.enc") {
		t.Fatalf("extra path=%v", cfg.Volumes[1].Extra["index_snapshot_path"])
	}
	if cfg.Volumes[1].Extra["secret_url"] != "secrets://${BASE_DIR}/not-expanded" {
		t.Fatalf("非路径 extra 不应展开: %v", cfg.Volumes[1].Extra["secret_url"])
	}
	if cfg.ProtocolSaltKey != "${SECRET_NOT_EXPANDED}" {
		t.Fatalf("非路径字段不应展开: %q", cfg.ProtocolSaltKey)
	}
	if cfg.CachePools[0].Storages[0].Path != filepath.Join(dir, "cache-override") {
		t.Fatalf("opts.Vars 应最高优先级: %q", cfg.CachePools[0].Storages[0].Path)
	}
	if cfg.StateStore.Dir != filepath.Join(base, "state") ||
		cfg.Pikpak.DownloadDir != filepath.Join(base, "downloads") ||
		cfg.RepairAutoBackupDir != filepath.Join(base, "repair") {
		t.Fatalf("其他路径字段未解析: state=%q pikpak=%q repair=%q", cfg.StateStore.Dir, cfg.Pikpak.DownloadDir, cfg.RepairAutoBackupDir)
	}
}

func TestLoadConfig_DotEnvAutoAndEnvOverride(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "base env")
	cache := filepath.Join(dir, "cache env")
	writeFileTest(t, filepath.Join(dir, "sproxy.paths.env"), "# paths\nexport BASE_DIR=\""+base+"\"\nCACHE_ROOT='"+cache+"'\n")
	cfgPath := filepath.Join(dir, "sproxy.yaml")
	writeFileTest(t, cfgPath, "base_dir: ${BASE_DIR}\nstorage_root: ${DATA}\ntls:\n  cert_file: ${CACHE_ROOT}/cert.pem\n")
	t.Setenv("SPROXY_PATH_DATA", "env-data")
	t.Setenv("SPROXY_PATH_CACHE_ROOT", filepath.Join(dir, "cache-env-override"))
	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.StorageRoot != filepath.Join(base, "env-data") {
		t.Fatalf("env DATA 覆盖失败: %q", cfg.StorageRoot)
	}
	if cfg.TLS.CertFile != filepath.Join(dir, "cache-env-override", "cert.pem") {
		t.Fatalf("env CACHE_ROOT 覆盖失败: %q", cfg.TLS.CertFile)
	}
}

func TestLoadConfig_PathVarsErrorsFailClosed(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		cfg  string
		want string
	}{
		{"missing", "storage_root: ${NO_SUCH_VAR}\n", "未定义"},
		{"invalid_name", "base_dir: /tmp\nstorage_root: ${bad-name}\n", "非法路径变量名"},
		{"cycle", "path_vars:\n  A: ${B}\n  B: ${A}\nstorage_root: ${A}\n", "循环引用"},
		{"bad_config_var", "path_vars:\n  bad-name: /tmp\nstorage_root: /tmp\n", "非法路径变量名"},
		{"unclosed", "base_dir: /tmp\nstorage_root: ${NOPE\n", "未闭合"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := LoadConfigBytesWithOptions([]byte(tc.cfg), PathLoadOptions{ConfigDir: t.TempDir()})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("错误应包含 %q, got %v", tc.want, err)
			}
		})
	}
}

func TestLoadConfig_BaseDirEnvFallback(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "from-env")
	cfgPath := filepath.Join(dir, "sproxy.yaml")
	writeFileTest(t, cfgPath, "storage_root: data\n")
	t.Setenv("SPROXY_PATH_BASE_DIR", base)
	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.BaseDir != base || cfg.StorageRoot != filepath.Join(base, "data") {
		t.Fatalf("BASE_DIR env 未生效: base=%q storage=%q", cfg.BaseDir, cfg.StorageRoot)
	}
}

func TestLoadConfig_MultipleAutoPathFilesRejected(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeFileTest(t, filepath.Join(dir, "sproxy.paths.yaml"), "variables: {}\n")
	writeFileTest(t, filepath.Join(dir, "sproxy.paths.env"), "A=/tmp\n")
	cfgPath := filepath.Join(dir, "sproxy.yaml")
	writeFileTest(t, cfgPath, "base_dir: /tmp\n")
	_, err := LoadConfig(cfgPath)
	if err == nil || !strings.Contains(err.Error(), "多个路径变量文件") {
		t.Fatalf("多 paths 文件应拒绝, got %v", err)
	}
}

func TestLoadConfig_DefaultsVolumeRootToStorageRootUnderBaseDir(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	base := filepath.Join(dir, "base")
	writeFileTest(t, filepath.Join(dir, "sproxy.paths.yaml"), "variables:\n  BASE_DIR: "+base+"\n")
	cfgPath := filepath.Join(dir, "sproxy.yaml")
	writeFileTest(t, cfgPath, "base_dir: ${BASE_DIR}\nstorage_root: data\n")
	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if len(cfg.Volumes) != 1 || cfg.Volumes[0].Name != "default" || cfg.Volumes[0].Root != filepath.Join(base, "data") {
		t.Fatalf("默认卷应跟随 storage_root（解析后）：%+v", cfg.Volumes)
	}
}

func TestParsePathVarsDotEnv_CrossPlatformSyntax(t *testing.T) {
	t.Parallel()
	body := "\xef\xbb\xbf# comment\r\n" +
		"BASE_DIR=C:\\Users\\Alice Smith\\sproxy\r\n" +
		"export CACHE_ROOT='D:\\cache dir\\'\r\n" +
		"QUOTED=\"C:\\Program Files\\sproxy\"\r\n" +
		"HASH=value#not-comment\r\n" +
		"EQ=a=b=c\r\n" +
		"EXPORTED_OK=FALSE\r\n"
	got, err := parsePathVarsDotEnv([]byte(body))
	if err != nil {
		t.Fatalf("parsePathVarsDotEnv: %v", err)
	}
	want := map[string]string{
		"BASE_DIR":    `C:\Users\Alice Smith\sproxy`,
		"CACHE_ROOT":  `D:\cache dir\`,
		"QUOTED":      `C:\Program Files\sproxy`,
		"HASH":        "value#not-comment",
		"EQ":          "a=b=c",
		"EXPORTED_OK": "FALSE",
	}
	if len(got) != len(want) {
		t.Fatalf("变量数量不符: got=%v want=%v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("%s=%q want %q", k, got[k], v)
		}
	}
}

func TestParsePathVarsDotEnv_InvalidLines(t *testing.T) {
	t.Parallel()
	cases := []struct {
		body string
		want string
	}{
		{"NO_EQUALS\n", "格式非法"},
		{"lower_case=/tmp\n", "非法路径变量名"},
		{"1BAD=/tmp\n", "非法路径变量名"},
		{"BAD-NAME=/tmp\n", "非法路径变量名"},
	}
	for _, tc := range cases {
		if _, err := parsePathVarsDotEnv([]byte(tc.body)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("body=%q 错误应包含 %q, got %v", tc.body, tc.want, err)
		}
	}
}

func TestLoadConfig_PathVarSourcePrecedence(t *testing.T) {
	dir := t.TempDir()
	configBase := filepath.Join(dir, "config-base")
	autoBase := filepath.Join(dir, "auto-base")
	fileBase := filepath.Join(dir, "file-base")
	envBase := filepath.Join(dir, "env-base")
	cfgPath := filepath.Join(dir, "sproxy.yaml")
	writeFileTest(t, cfgPath, "path_vars:\n  BASE_DIR: "+configBase+"\nbase_dir: ${BASE_DIR}\nstorage_root: data\n")
	assertBase := func(stage, want string) {
		t.Helper()
		cfg, err := LoadConfig(cfgPath)
		if err != nil {
			t.Fatalf("%s: LoadConfig: %v", stage, err)
		}
		if cfg.BaseDir != want || cfg.StorageRoot != filepath.Join(want, "data") {
			t.Fatalf("%s: base=%q storage=%q want base=%q", stage, cfg.BaseDir, cfg.StorageRoot, want)
		}
	}
	assertBase("config path_vars", configBase)
	writeFileTest(t, filepath.Join(dir, "sproxy.paths.yaml"), "variables:\n  BASE_DIR: "+autoBase+"\n")
	assertBase("auto paths file", autoBase)
	explicit := filepath.Join(dir, "explicit.paths.yaml")
	writeFileTest(t, explicit, "variables:\n  BASE_DIR: "+fileBase+"\n")
	t.Setenv("SPROXY_PATHS_FILE", explicit)
	assertBase("SPROXY_PATHS_FILE", fileBase)
	t.Setenv("SPROXY_PATH_BASE_DIR", envBase)
	assertBase("SPROXY_PATH_BASE_DIR", envBase)
	t.Setenv("SPROXY_PATHS_FILE", filepath.Join(dir, "missing.paths.yaml"))
	if _, err := LoadConfig(cfgPath); err == nil || !strings.Contains(err.Error(), "读取路径变量文件") {
		t.Fatalf("显式 SPROXY_PATHS_FILE 缺失应 fail-closed, got %v", err)
	}
}

func TestMigrateRawYAML_PathTemplateSyntaxValidation(t *testing.T) {
	t.Parallel()
	valid := []byte("config_version: 1\nbase_dir: ${BASE_DIR}\nstorage_root: data\ntls:\n  cert_file: ${CERTS_ROOT}/cert.pem\n")
	out, _, err := MigrateRawYAML(valid, MigrateOptions{})
	if err != nil {
		t.Fatalf("无本机变量时合法模板应通过语法校验: %v", err)
	}
	if !strings.Contains(string(out), "base_dir: ${BASE_DIR}") || !strings.Contains(string(out), "cert_file: ${CERTS_ROOT}/cert.pem") {
		t.Fatalf("迁移不应展开/丢弃模板: %s", out)
	}
	badCases := []struct {
		name string
		body string
		want string
	}{
		{"invalid_name", "storage_root: ${bad-name}\n", "非法路径变量名"},
		{"unclosed", "storage_root: ${NOPE\n", "未闭合"},
		{"path_vars_invalid_name", "path_vars:\n  A: ${bad-name}\nstorage_root: data\n", "非法路径变量名"},
		{"volume_extra_unclosed", "storage_root: data\nvolumes:\n  - name: v\n    extra:\n      root: ${BROKEN\n", "未闭合"},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, _, merr := MigrateRawYAML([]byte(tc.body), MigrateOptions{})
			if merr == nil || !strings.Contains(merr.Error(), tc.want) {
				t.Fatalf("错误应包含 %q, got %v", tc.want, merr)
			}
		})
	}
}

func TestPathStyleHelpers_CrossPlatform(t *testing.T) {
	t.Parallel()
	windowsVars := map[string]string{
		"BASE_DIR": `C:\Users\Alice\sproxy`,
		"VOL_ROOT": `D:\Volumes\外部`,
	}
	cases := []struct {
		name    string
		raw     string
		base    string
		goos    string
		vars    map[string]string
		want    string
		wantAbs bool
	}{
		{"win_var_suffix", "${BASE_DIR}/data", "", "windows", windowsVars, "C:/Users/Alice/sproxy/data", true},
		{"win_relative_base", "data", `C:\Users\Alice\sproxy`, "windows", windowsVars, "C:/Users/Alice/sproxy/data", true},
		{"win_dotdot", "../other", `C:\Users\Alice\sproxy\sub`, "windows", windowsVars, "C:/Users/Alice/sproxy/other", true},
		{"win_other_drive", "${VOL_ROOT}/x", `C:\Users\Alice\sproxy`, "windows", windowsVars, "D:/Volumes/外部/x", true},
		{"win_relative_no_base", "data", "", "windows", windowsVars, "data", false},
		{"posix_var_suffix", "${BASE_DIR}/data", "", "linux", map[string]string{"BASE_DIR": "/home/alice/sproxy"}, "/home/alice/sproxy/data", true},
		{"posix_relative_base", "data", "/home/alice/sproxy", "linux", nil, "/home/alice/sproxy/data", true},
		{"posix_dotdot", "../other", "/home/alice/sproxy/sub", "linux", nil, "/home/alice/sproxy/other", true},
		{"posix_relative_no_base", "data", "", "linux", nil, "data", false},
	}
	for _, tc := range cases {
		got, err := ResolvePathExpressionForOS(tc.raw, tc.base, tc.vars, tc.goos)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got != tc.want {
			t.Fatalf("%s: got %q want %q", tc.name, got, tc.want)
		}
		if gotAbs := PathIsAbsForOS(got, tc.goos); gotAbs != tc.wantAbs {
			t.Fatalf("%s: PathIsAbsForOS(%q)=%v want %v", tc.name, got, gotAbs, tc.wantAbs)
		}
	}
}
