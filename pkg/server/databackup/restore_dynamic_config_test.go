// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestApplyRestore_RewritesDynamicUIPoolsAndVolumeExtra(t *testing.T) {
	t.Parallel()
	base := canonicalRootPath(t.TempDir())
	oldRoot := filepath.Join(base, "old-data")
	newRoot := filepath.Join(base, "new-data")
	cfgOut := filepath.Join(base, "restored", "sproxy.yaml")
	cfgDir := filepath.Dir(cfgOut)
	externalPoolRoot := filepath.Join(base, "outside-shared-cache")

	mustMkdir(t, filepath.Join(oldRoot, "meta"))
	mustMkdir(t, filepath.Join(oldRoot, "alice", "meta", "volume"))
	uiPoolsOld := strings.Join([]string{
		"version: 1",
		"pools:",
		"  - name: tmp",
		"    storages:",
		"      - path: " + filepath.ToSlash(externalPoolRoot),
		"        max_bytes: \"536870912\"",
		"  - name: inside",
		"    storages:",
		"      - path: " + filepath.Join(oldRoot, "custom-cache"),
		"        max_bytes: \"0\"",
		"",
	}, "\n")
	mustWrite(t, filepath.Join(oldRoot, "meta", "cache-pools.ui.yaml"), []byte(uiPoolsOld))
	localRoot := filepath.Join(base, "old-local-root")
	recordOld := `{
  "name": "v1",
  "type": "baidupcs",
  "owner": "alice",
  "root": "` + filepath.ToSlash(filepath.Join(oldRoot, "localvol")) + `",
  "extra": {
    "local_root": "` + filepath.ToSlash(localRoot) + `",
    "index_snapshot_path": "` + filepath.ToSlash(filepath.Join(oldRoot, "meta", "state", "index.enc")) + `",
    "meta_cache_dir": "` + filepath.ToSlash(filepath.Join(oldRoot, "meta", "state", "metacache")) + `",
    "secret_url": "secrets://mykeys/datakey",
    "binary_path": "/opt/baidupcs"
  },
  "extra_enc": "opaque-cipher",
  "future_field": {"k": "v"}
}`
	mustWrite(t, filepath.Join(oldRoot, "alice", "meta", "volume", "v1.json"), []byte(recordOld))
	archive := buildTestArchive(t, oldRoot, []byte("storage_root: "+oldRoot+"\n"))

	report, err := ApplyRestore(context.Background(), archive, RestoreOptions{
		TargetMap:   map[string]string{"storage": newRoot},
		ConfigOut:   cfgOut,
		JournalPath: filepath.Join(base, "journal.json"),
	})
	if err != nil {
		t.Fatalf("ApplyRestore: %v", err)
	}
	uiRaw, err := os.ReadFile(filepath.Join(newRoot, "meta", "cache-pools.ui.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(uiRaw), oldRoot) || strings.Contains(string(uiRaw), "outside-shared-cache") {
		t.Fatalf("UI 缓存池仍残留旧路径:\n%s", uiRaw)
	}
	var uiDoc struct {
		Pools []struct {
			Name     string `yaml:"name"`
			Storages []struct {
				Path string `yaml:"path"`
			} `yaml:"storages"`
		} `yaml:"pools"`
	}
	if uerr := yaml.Unmarshal(uiRaw, &uiDoc); uerr != nil {
		t.Fatalf("UI 缓存池 YAML 非法: %v", uerr)
	}
	paths := map[string]string{}
	for _, p := range uiDoc.Pools {
		if len(p.Storages) > 0 {
			paths[p.Name] = p.Storages[0].Path
		}
	}
	if paths["inside"] != filepath.Join(newRoot, "custom-cache") {
		t.Fatalf("root 内 UI 缓存池路径未映射: %q", paths["inside"])
	}
	wantTmp := filepath.Join(cfgDir, "cache-pools", safeRootID("tmp")+"-0")
	if paths["tmp"] != wantTmp {
		t.Fatalf("外部 UI 缓存池路径应重定位: got=%q want=%q", paths["tmp"], wantTmp)
	}

	recRaw, err := os.ReadFile(filepath.Join(newRoot, "alice", "meta", "volume", "v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	txt := string(recRaw)
	for _, old := range []string{oldRoot, filepath.ToSlash(localRoot)} {
		if strings.Contains(txt, old) {
			t.Fatalf("用户卷记录仍残留旧路径 %q:\n%s", old, txt)
		}
	}
	var rec map[string]any
	if jerr := json.Unmarshal(recRaw, &rec); jerr != nil {
		t.Fatalf("用户卷记录不是合法 JSON: %v", jerr)
	}
	extra, _ := rec["extra"].(map[string]any)
	if rec["root"] != filepath.Join(newRoot, "localvol") ||
		extra["index_snapshot_path"] != filepath.Join(newRoot, "meta", "state", "index.enc") ||
		extra["meta_cache_dir"] != filepath.Join(newRoot, "meta", "state", "metacache") ||
		extra["secret_url"] != "secrets://mykeys/datakey" ||
		extra["binary_path"] != "/opt/baidupcs" {
		t.Fatalf("用户卷记录字段改写不符: %s", txt)
	}
	if _, exists := extra["local_root"]; exists {
		t.Fatalf("未映射的 external local_root 应移除: %s", txt)
	}
	if rec["extra_enc"] != "opaque-cipher" || rec["future_field"] == nil {
		t.Fatalf("extra_enc/未知字段丢失: %s", txt)
	}
	if report.VolumeRecordsRewritten != 1 {
		t.Fatalf("VolumeRecordsRewritten=%d want 1", report.VolumeRecordsRewritten)
	}
	joined := strings.Join(report.Warnings, "\n")
	for _, want := range []string{"extra.local_root", "动态缓存池 tmp"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("warning 应包含 %q: %s", want, joined)
		}
	}
}
