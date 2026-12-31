// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMigrateRawYAML_AddsConfigVersionPreservesComment(t *testing.T) {
	t.Parallel()
	raw := []byte("# keep this comment\nstorage_root: /data\naddr: \":18084\"\n")
	out, report, err := MigrateRawYAML(raw, MigrateOptions{})
	if err != nil {
		t.Fatalf("MigrateRawYAML: %v", err)
	}
	if report.FromVersion != 1 || report.ToVersion != ConfigVersionCurrent {
		t.Fatalf("report version = %d→%d, want 1→%d", report.FromVersion, report.ToVersion, ConfigVersionCurrent)
	}
	txt := string(out)
	if !strings.Contains(txt, "config_version: 1") {
		t.Fatalf("输出缺少 config_version: %s", txt)
	}
	if !strings.Contains(txt, "# keep this comment") {
		t.Fatalf("输出丢失注释: %s", txt)
	}
	cfg, err := LoadConfig(writeTempConfig(t, txt))
	if err != nil {
		t.Fatalf("迁移输出应可加载: %v", err)
	}
	if cfg.ConfigVersion != ConfigVersionCurrent || cfg.Addr != ":18084" {
		t.Fatalf("迁移配置字段不保真: %+v", cfg)
	}
}

func TestMigrateRawYAML_RejectsFutureAndInvalidVersion(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"future", "config_version: 2\n"},
		{"zero", "config_version: 0\n"},
		{"negative", "config_version: -1\n"},
		{"non-int", "config_version: abc\n"},
	} {
		if _, _, err := MigrateRawYAML([]byte(tc.raw), MigrateOptions{}); err == nil {
			t.Errorf("%s: 应拒绝", tc.name)
		}
	}
	if _, err := LoadConfig(writeTempConfig(t, "config_version: 2\n")); err == nil || !strings.Contains(err.Error(), "高于当前") {
		t.Fatalf("LoadConfig 应拒绝未来版本配置，got %v", err)
	}
}

func TestMigrateRawYAML_UnknownFieldFailClosedUnlessOptIn(t *testing.T) {
	t.Parallel()
	raw := []byte("storage_root: /data\nunknown_future_key: 123\n")
	if _, _, err := MigrateRawYAML(raw, MigrateOptions{}); err == nil {
		t.Fatal("未知键默认应拒绝")
	}
	out, _, err := MigrateRawYAML(raw, MigrateOptions{KeepUnknown: true})
	if err != nil {
		t.Fatalf("KeepUnknown: %v", err)
	}
	if !strings.Contains(string(out), "unknown_future_key: 123") {
		t.Fatalf("KeepUnknown 应保留未知键: %s", out)
	}
}

func TestMigrateRawYAML_EmptyConfig(t *testing.T) {
	t.Parallel()
	out, _, err := MigrateRawYAML(nil, MigrateOptions{})
	if err != nil {
		t.Fatalf("空配置迁移: %v", err)
	}
	if !strings.Contains(string(out), "config_version: 1") {
		t.Fatalf("应写入 config_version: %s", out)
	}
}

func writeTempConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sproxy.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadConfigBytes_MatchesSingleSnapshot(t *testing.T) {
	t.Parallel()
	data := []byte("config_version: 1\nstorage_root: ./snap-data\n")
	cfg, err := LoadConfigBytes(data)
	if err != nil {
		t.Fatalf("LoadConfigBytes: %v", err)
	}
	if cfg.ConfigVersion != ConfigVersionCurrent || cfg.StorageRoot != "./snap-data" {
		t.Fatalf("解析结果不符: version=%d root=%q", cfg.ConfigVersion, cfg.StorageRoot)
	}
}

func TestMigrateRawYAML_KnownLegacyKeysWarnAndPreserve(t *testing.T) {
	t.Parallel()
	raw := []byte("storage_root: /data\naccess_keys:\n  - key: k\n    secret: s\nlog_level: debug\nlog_format: json\ntunnel_key: legacy\n")
	out, report, err := MigrateRawYAML(raw, MigrateOptions{})
	if err != nil {
		t.Fatalf("已知历史废弃键不应被当作未知键拒绝: %v", err)
	}
	if len(report.Warnings) < 4 {
		t.Fatalf("应输出废弃键告警: %+v", report.Warnings)
	}
	txt := string(out)
	for _, key := range []string{"access_keys:", "log_level: debug", "log_format: json", "tunnel_key: legacy"} {
		if !strings.Contains(txt, key) {
			t.Fatalf("废弃键应原样保留 %q: %s", key, txt)
		}
	}
	// 与真正未知键同现时仍 fail-closed
	bad := append(append([]byte(nil), raw...), []byte("unknown_future_key: 1\n")...)
	if _, _, err := MigrateRawYAML(bad, MigrateOptions{}); err == nil {
		t.Fatal("历史废弃键与真正未知键同现时仍应拒绝未知键")
	}
}

func TestMigrateRawYAML_KnownLegacyNestedKey(t *testing.T) {
	t.Parallel()
	raw := []byte("storage_root: /data\ntrusted_volume:\n  direct_download: 500MB\n")
	out, report, err := MigrateRawYAML(raw, MigrateOptions{})
	if err != nil {
		t.Fatalf("trusted_volume.direct_download 历史键应容忍: %v", err)
	}
	if len(report.Warnings) == 0 {
		t.Fatalf("应告警保留历史嵌套键: %+v", report)
	}
	if !strings.Contains(string(out), "direct_download: 500MB") {
		t.Fatalf("历史嵌套键应保留: %s", out)
	}
}

func TestMigrateRawYAML_Idempotent(t *testing.T) {
	t.Parallel()
	raw := []byte("# comment\nconfig_version: 1\nstorage_root: /data\n")
	first, _, err := MigrateRawYAML(raw, MigrateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	second, _, err := MigrateRawYAML(first, MigrateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if string(first) != string(second) {
		t.Fatalf("二次迁移应幂等:\nfirst=%s\nsecond=%s", first, second)
	}
}

func TestMigrateRawYAML_CRLFCommentsAnchors(t *testing.T) {
	t.Parallel()
	raw := []byte("# keep comment\r\nstorage_root: /data\r\ntls:\r\n  enabled: &disabled false\r\nlogging:\r\n  keep_stdout: *disabled\r\n")
	out, _, err := MigrateRawYAML(raw, MigrateOptions{})
	if err != nil {
		t.Fatalf("MigrateRawYAML: %v", err)
	}
	txt := string(out)
	if !strings.Contains(txt, "# keep comment") || !strings.Contains(txt, "config_version: 1") {
		t.Fatalf("CRLF/注释/版本处理异常: %s", txt)
	}
	cfg, err := LoadConfig(writeTempConfig(t, txt))
	if err != nil {
		t.Fatalf("迁移输出应可加载: %v", err)
	}
	if cfg.TLS.Enabled || cfg.Logging.KeepStdout {
		t.Fatalf("锚点/别名值不保真: tls.enabled=%v keep_stdout=%v", cfg.TLS.Enabled, cfg.Logging.KeepStdout)
	}
	again, _, err := MigrateRawYAML(out, MigrateOptions{})
	if err != nil || string(again) != txt {
		t.Fatalf("复杂配置二次迁移应幂等: err=%v", err)
	}
}

func TestMigrateRawYAML_MergeKey(t *testing.T) {
	t.Parallel()
	raw := []byte("<<: &base\n  storage_root: /data\ntls:\n  enabled: false\n")
	out, _, err := MigrateRawYAML(raw, MigrateOptions{})
	if err != nil {
		t.Fatalf("merge key 配置迁移: %v (out=%s)", err, out)
	}
	cfg, err := LoadConfig(writeTempConfig(t, string(out)))
	if err != nil {
		t.Fatalf("merge key 输出应可加载: %v", err)
	}
	if cfg.StorageRoot != "/data" {
		t.Fatalf("merge key 值丢失: root=%q", cfg.StorageRoot)
	}
}
