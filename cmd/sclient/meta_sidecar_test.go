// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestMetaSidecar_RoundTrip 锁定侧车读写：extra/tags/内容摘要往返一致，且写入是原子的。
func TestMetaSidecar_RoundTrip(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	local := filepath.Join(dir, "a.bin")
	if err := os.WriteFile(local, []byte("x"), 0o644); err != nil {
		t.Fatalf("写源文件: %v", err)
	}
	// 不存在 ⇒ nil（不报错）。
	if sc, err := loadSidecarMeta(local); err != nil || sc != nil {
		t.Fatalf("无侧车应返回 (nil,nil)：%v %v", sc, err)
	}
	want := sidecarMeta{Extra: map[string]any{"code": "EXAMPLE-001", "tags": []any{"t1", "t2"}},
		SourceSHA256: "abc", SourceSize: 1}
	if err := writeSidecarMeta(local, want); err != nil {
		t.Fatalf("writeSidecarMeta: %v", err)
	}
	got, err := loadSidecarMeta(local)
	if err != nil || got == nil {
		t.Fatalf("loadSidecarMeta: %v %v", got, err)
	}
	if got.Extra["code"] != "EXAMPLE-001" || len(got.sidecarTags()) != 2 || got.SourceSize != 1 {
		t.Fatalf("往返不一致：%+v", got)
	}
	// 不应残留 tmp 文件。
	if _, serr := os.Stat(sidecarPathFor(local) + ".tmp"); !os.IsNotExist(serr) {
		t.Fatalf("残留 tmp 文件：%v", serr)
	}
}

// TestMetaSidecar_InvalidRejected 锁定：非法 JSON / 空侧车必须报错（不静默当"无 meta"）。
func TestMetaSidecar_InvalidRejected(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	local := filepath.Join(dir, "b.bin")
	cases := []struct{ name, body, want string }{
		{"非法JSON", `{"extra":`, "JSON 无效"},
		{"空侧车", `{}`, "既无 extra 也无 tags"},
	}
	for _, c := range cases {
		if err := os.WriteFile(sidecarPathFor(local), []byte(c.body), 0o644); err != nil {
			t.Fatalf("写侧车: %v", err)
		}
		_, err := loadSidecarMeta(local)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s：err=%v，期望包含 %q", c.name, err, c.want)
		}
	}
}

// TestIsMetaSidecarPath 锁定排除规则（`-r` 上传不得把这些当内容）。
func TestIsMetaSidecarPath(t *testing.T) {
	t.Parallel()
	yes := []string{"a.bin.spxmeta.json", "/x/y/z.spxmeta.json"}
	no := []string{"a.bin", "a.spxmeta.json.bak", ".spxmeta.json", "meta.json"}
	for _, p := range yes {
		if !isMetaSidecarPath(p) {
			t.Fatalf("%s 应判为侧车", p)
		}
	}
	for _, p := range no {
		if isMetaSidecarPath(p) {
			t.Fatalf("%s 不应判为侧车", p)
		}
	}
}

// TestExpandUploadArgs_ExcludesAndRejectsSidecar 锁定上传侧车行为：
// 目录递归跳过侧车；直接把侧车当参数 ⇒ 明确报错（指路 --meta-sidecar）。
func TestExpandUploadArgs_ExcludesAndRejectsSidecar(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sub := filepath.Join(dir, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	writeFileT(t, filepath.Join(sub, "a.txt"), "a")
	writeFileT(t, sidecarPathFor(filepath.Join(sub, "a.txt")), `{"extra":{"code":"X"}}`)

	items, err := expandUploadArgs([]string{dir}, true)
	if err != nil {
		t.Fatalf("expandUploadArgs: %v", err)
	}
	if len(items) != 1 || items[0].remote != "sub/a.txt" && !strings.HasSuffix(items[0].remote, "/a.txt") {
		t.Fatalf("侧车未被排除：%+v", items)
	}
	for _, it := range items {
		if isMetaSidecarPath(it.local) {
			t.Fatalf("侧车出现在上传列表：%+v", it)
		}
	}

	if _, err := expandUploadArgs([]string{sidecarPathFor(filepath.Join(sub, "a.txt"))}, false); err == nil ||
		!strings.Contains(err.Error(), "--meta-sidecar") {
		t.Fatalf("直接上传侧车应报错并指路：%v", err)
	}
}

// TestUploadOptions_ExtraPriority 锁定优先级：manifest > --meta-extra > 侧车。
func TestUploadOptions_ExtraPriority(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	local := filepath.Join(dir, "c.bin")
	writeFileT(t, local, "c")
	writeFileT(t, sidecarPathFor(local), mustJSON(t, map[string]any{"extra": map[string]any{"code": "SIDE"}}))

	it := uploadItem{local: local}
	// 侧车（隐式）默认不读 ⇒ nil。
	if e, err := (uploadOptions{}).extraFor(it); err != nil || e != nil {
		t.Fatalf("未开 --meta-sidecar 不应读侧车：%v %v", e, err)
	}
	// 开侧车 ⇒ 读到 SIDE。
	if e, err := (uploadOptions{metaSidecar: true}).extraFor(it); err != nil || e["code"] != "SIDE" {
		t.Fatalf("侧车未生效：%v %v", e, err)
	}
	// --meta-extra 覆盖侧车。
	if e, _ := (uploadOptions{metaSidecar: true, metaExtra: map[string]any{"code": "FLAG"}}).extraFor(it); e["code"] != "FLAG" {
		t.Fatalf("--meta-extra 未优先：%v", e)
	}
	// manifest 优先于二者。
	m := &metaManifest{byKey: map[string]map[string]any{"c.bin": {"code": "MANI"}}, used: map[string]bool{}}
	if e, _ := (uploadOptions{metaSidecar: true, metaExtra: map[string]any{"code": "FLAG"}, metaManifest: m}).extraFor(it); e["code"] != "MANI" {
		t.Fatalf("manifest 未优先：%v", e)
	}
}

// writeFileT 写测试文件（父目录需已存在）。
func writeFileT(t *testing.T, p, body string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatalf("写 %s: %v", p, err)
	}
}

// mustJSON 序列化测试数据（失败即 Fatal）。
func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(b)
}

// TestSidecar_LegacyTopLevelTagsMigrated 锁定旧侧车格式兼容：
// 旧文件是 `{"extra":{...},"tags":[...]}` ⇒ 读取时 tags 合并进 extra.tags（统一形态），
// 写回后不再有顶层 tags（迁移幂等、不丢标签）。
func TestSidecar_LegacyTopLevelTagsMigrated(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	local := filepath.Join(dir, "old.bin")
	writeFileT(t, local, "x")
	legacy := `{"extra":{"code":"EXAMPLE-9","tags":["b"]},"tags":["a","b"]}`
	writeFileT(t, sidecarPathFor(local), legacy)

	sc, err := loadSidecarMeta(local)
	if err != nil || sc == nil {
		t.Fatalf("loadSidecarMeta: %v %v", sc, err)
	}
	if got := sc.sidecarTags(); len(got) != 2 || got[0] != "b" || got[1] != "a" {
		// 去重保序（b 先出现在 extra，a 来自顶层）；顺序不排序，仅去重。
		t.Fatalf("旧顶层 tags 未合并：%v", got)
	}
	if sc.LegacyTags != nil {
		t.Fatalf("迁移后应清空 LegacyTags：%v", sc.LegacyTags)
	}
	// 写回 ⇒ 新格式（无顶层 tags）。
	if werr := writeSidecarMeta(local, *sc); werr != nil {
		t.Fatalf("writeSidecarMeta: %v", werr)
	}
	raw, rerr := os.ReadFile(sidecarPathFor(local))
	if rerr != nil {
		t.Fatalf("读侧车: %v", rerr)
	}
	if strings.Contains(string(raw), `"tags": [
    "a"`) {
		t.Fatalf("写回后不应保留顶层 tags：%s", raw)
	}
	if !strings.Contains(string(raw), `"extra"`) {
		t.Fatalf("应保留 extra：%s", raw)
	}
}
