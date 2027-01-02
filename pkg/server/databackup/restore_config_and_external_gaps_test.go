// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

// restore_config_and_external_gaps_test.go 补齐离线备份的剩余低覆盖面：
//   - `NewArchiveEncryptWriter`（0%）：加密写端 → `OpenArchiveReader` 回路（缺/错 key 拒绝）；
//   - `StageExternalFiles`/`stageOneExternalFile`（0%）：0600 staging 复制成功、源缺失/非普通文件/
//     目标已存在（O_EXCL）/ staging 目录不可建；
//   - `validateExternalFileRecords`（10.5%）：字段缺失/非法 archive_path/重复 name/重复 path/
//     归档条目缺失或类型不符/成功；
//   - `isAbsolutePortablePathValue`（0%）与 `rewriteScalarSeqNode`（0%）：跨 OS 绝对路径判定与标量序列重写；
//   - `rewriteVolumeExtraValue`（22.2%）：字符串映射/相对不动/未映射 local_root 移除、嵌套 map、[]any、非字符串标量；
//   - `oldConfigPathResolver.resolveNestedMaps`/`resolveLocalVolumeRoots`（vault/hub federation peers/local roots）。

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestArchiveEncryptWriter_RoundTrip：加密归档写端可被 OpenArchiveReader 用同一 key 读回；
// 缺 key / 错 key 拒绝。
func TestArchiveEncryptWriter_RoundTrip(t *testing.T) {
	t.Parallel()
	key := bytes.Repeat([]byte{0x5a}, 32)
	var buf bytes.Buffer
	w, err := NewArchiveEncryptWriter(key, &buf)
	if err != nil {
		t.Fatalf("NewArchiveEncryptWriter: %v", err)
	}
	payload := []byte("encrypted-archive-payload")
	if _, werr := w.Write(payload); werr != nil {
		t.Fatalf("写加密归档: %v", werr)
	}
	if cerr := w.Close(); cerr != nil {
		t.Fatalf("关闭加密归档（写认证末块）: %v", cerr)
	}
	if !bytes.HasPrefix(buf.Bytes(), []byte(ArchiveEncryptedMagic)) {
		t.Fatal("密文应带加密归档魔数")
	}

	r, err := OpenArchiveReader(bytes.NewReader(buf.Bytes()), key)
	if err != nil {
		t.Fatalf("OpenArchiveReader 同 key: %v", err)
	}
	got, rerr := io.ReadAll(r)
	if rerr != nil || !bytes.Equal(got, payload) {
		t.Fatalf("解密回路不符: %q err=%v", got, rerr)
	}

	if _, oerr := OpenArchiveReader(bytes.NewReader(buf.Bytes()), nil); oerr == nil {
		t.Fatal("缺 key 读加密归档应拒绝")
	}
	wrongKey := bytes.Repeat([]byte{0x11}, 32)
	bad, berr := OpenArchiveReader(bytes.NewReader(buf.Bytes()), wrongKey)
	if berr == nil {
		if _, rerr := io.ReadAll(bad); rerr == nil {
			t.Fatal("错 key 读取加密归档必须报错")
		}
	}
}

// TestStageExternalFiles_Branches：成功 staging 与各失败路径。
func TestStageExternalFiles_Branches(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	src1 := filepath.Join(base, "key1.pem")
	src2 := filepath.Join(base, "key2.pem")
	if err := os.WriteFile(src1, []byte("k1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src2, []byte("k2"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 成功：按 ArchivePath 落 staging（含嵌套目录）。
	stage := filepath.Join(base, "stage")
	specs := []ExternalFileSpec{
		{Name: "tls.key_file", OriginalPath: src1, ArchivePath: "files/0001"},
		{Name: "tls.cert_file", OriginalPath: src2, ArchivePath: "nested/files/0002"},
	}
	if err := StageExternalFiles(specs, stage); err != nil {
		t.Fatalf("StageExternalFiles: %v", err)
	}
	for rel, want := range map[string]string{"files/0001": "k1", "nested/files/0002": "k2"} {
		got, rerr := os.ReadFile(filepath.Join(stage, filepath.FromSlash(rel)))
		if rerr != nil || string(got) != want {
			t.Fatalf("staged %s=%q err=%v", rel, got, rerr)
		}
	}

	// 源缺失 ⇒ 打开失败。
	if err := StageExternalFiles([]ExternalFileSpec{{Name: "missing", OriginalPath: filepath.Join(base, "nope"), ArchivePath: "files/0001"}}, filepath.Join(base, "s2")); err == nil || !strings.Contains(err.Error(), "打开外部文件") {
		t.Fatalf("源缺失应报打开失败，got %v", err)
	}
	// 源非普通文件（目录）⇒ 拒绝。
	if err := StageExternalFiles([]ExternalFileSpec{{Name: "dir", OriginalPath: base, ArchivePath: "files/0001"}}, filepath.Join(base, "s3")); err == nil || !strings.Contains(err.Error(), "不是普通文件") {
		t.Fatalf("目录源应被拒，got %v", err)
	}
	// 目标已存在（O_EXCL）⇒ 创建失败。
	dupStage := filepath.Join(base, "s4")
	if err := os.MkdirAll(filepath.Join(dupStage, "files"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dupStage, "files", "0001"), []byte("exists"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := StageExternalFiles([]ExternalFileSpec{{Name: "dup", OriginalPath: src1, ArchivePath: "files/0001"}}, dupStage); err == nil || !strings.Contains(err.Error(), "创建外部文件 staging 失败") {
		t.Fatalf("目标已存在应 O_EXCL 失败，got %v", err)
	}
	// staging 目录不可建（父路径是普通文件）。
	blocker := filepath.Join(base, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := StageExternalFiles(nil, filepath.Join(blocker, "sub")); err == nil || !strings.Contains(err.Error(), "创建外部文件 staging 目录失败") {
		t.Fatalf("staging 目录不可建应报错，got %v", err)
	}
}

// TestValidateExternalFileRecords：字段/路径/重复/归档条目与类型逐项拒绝 + 成功。
func TestValidateExternalFileRecords(t *testing.T) {
	t.Parallel()
	good := ExternalFileSpec{Name: "tls.key_file", OriginalPath: "/x/k", ArchivePath: "files/0001"}
	goodEntry := map[string]Entry{entryKey(ExternalFilesRootID, "files/0001"): {Type: EntryTypeFile}}
	if err := validateExternalFileRecords(Manifest{}, nil); err != nil {
		t.Fatalf("无 external_files 应 nil，got %v", err)
	}
	if err := validateExternalFileRecords(Manifest{ExternalFiles: []ExternalFileSpec{good}}, goodEntry); err != nil {
		t.Fatalf("合法记录应通过，got %v", err)
	}

	cases := []struct {
		name    string
		files   []ExternalFileSpec
		entries map[string]Entry
		want    string
	}{
		{"missing_fields", []ExternalFileSpec{{Name: "", OriginalPath: "/x", ArchivePath: "files/0001"}}, nil, "字段缺失"},
		{"path_traversal", []ExternalFileSpec{{Name: "a", OriginalPath: "/x", ArchivePath: "../evil"}}, nil, "archive_path 非法"},
		{"path_abs", []ExternalFileSpec{{Name: "a", OriginalPath: "/x", ArchivePath: "/abs/file"}}, nil, "archive_path 非法"},
		{"dup_name", []ExternalFileSpec{good, {Name: good.Name, OriginalPath: "/y", ArchivePath: "files/0002"}}, map[string]Entry{
			entryKey(ExternalFilesRootID, "files/0001"): {Type: EntryTypeFile},
			entryKey(ExternalFilesRootID, "files/0002"): {Type: EntryTypeFile},
		}, "重复 name"},
		{"dup_path", []ExternalFileSpec{good, {Name: "other", OriginalPath: "/y", ArchivePath: "files/./0001"}}, map[string]Entry{
			entryKey(ExternalFilesRootID, "files/0001"): {Type: EntryTypeFile},
		}, "重复 archive_path"},
		{"missing_entry", []ExternalFileSpec{good}, map[string]Entry{}, "缺少对应归档条目"},
		{"entry_not_file", []ExternalFileSpec{good}, map[string]Entry{
			entryKey(ExternalFilesRootID, "files/0001"): {Type: EntryTypeDir},
		}, "缺少对应归档条目"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			err := validateExternalFileRecords(Manifest{ExternalFiles: c.files}, c.entries)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("%s: err=%v want 含 %q", c.name, err, c.want)
			}
		})
	}
}

// TestIsAbsolutePortablePathValue：POSIX/Windows 绝对路径与相对路径判定。
func TestIsAbsolutePortablePathValue(t *testing.T) {
	t.Parallel()
	cases := []struct {
		raw  string
		want bool
	}{
		{"", false},
		{"/abs/path", true},
		{`\\server\share`, true},
		{`C:\dir\file`, true},
		{`d:/dir/file`, true},
		{"relative/path", false},
		{"C:", false},
		{"a:b", false},
	}
	for _, c := range cases {
		if got := isAbsolutePortablePathValue(c.raw); got != c.want {
			t.Fatalf("isAbsolutePortablePathValue(%q)=%v want %v", c.raw, got, c.want)
		}
	}
}

// TestRewriteScalarSeqNode_AndVolumeExtraValue：标量序列重写与卷 extra 递归重写各分支。
func TestRewriteScalarSeqNode_AndVolumeExtraValue(t *testing.T) {
	t.Parallel()
	base := canonicalRootPath(t.TempDir())
	oldRoot := filepath.Join(base, "old")
	newRoot := filepath.Join(base, "new")
	plan := &RestorePlan{
		Manifest: Manifest{WorkDir: base},
		PathMap:  []PathMapping{{OldRoot: oldRoot, NewRoot: newRoot}},
		Roots:    []RestoreRoot{{RootID: "storage", Target: newRoot}},
	}

	// ① rewriteScalarSeqNode：序列里的路径标量被映射，非路径/数字标量不动。
	var seqDoc yaml.Node
	raw := "- " + oldRoot + "/a.txt\n- " + oldRoot + "/b\n- /unrelated/c\n- 42\n"
	if err := yaml.Unmarshal([]byte(raw), &seqDoc); err != nil {
		t.Fatalf("yaml.Unmarshal: %v", err)
	}
	seq := seqDoc.Content[0]
	rewriteScalarSeqNode(seq, plan)
	got := []string{}
	for _, it := range seq.Content {
		got = append(got, it.Value)
	}
	want := []string{
		filepath.Join(newRoot, "a.txt"),
		filepath.Join(newRoot, "b"),
		"/unrelated/c",
		"42",
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("rewriteScalarSeqNode[%d]=%q want %q（all=%v）", i, got[i], want[i], got)
		}
	}

	// ② rewriteVolumeExtraValue：
	//  - 字符串命中映射 ⇒ 改父 map 且 changed=true；
	//  - 相对路径 ⇒ 不动 false；
	//  - 未映射的绝对 local_root ⇒ 删除并记 warning；
	//  - 嵌套 map / []any 递归；非字符串标量 false；
	//  - 空字符串 false。
	parent := map[string]any{
		"root":       oldRoot + "/sub",
		"rel":        "relative/path",
		"local_root": "/definitely/not/mapped/local-root",
		"nested":     map[string]any{"encrypt_key_file": oldRoot + "/key"},
		"list": []any{
			map[string]any{"root": oldRoot + "/in-list"},
			"plain-item",
			123,
		},
		"num":   7,
		"empty": "",
	}
	var warnings []string
	if !rewriteVolumeExtraValue("root", parent["root"], parent, "rec", plan, &warnings) {
		t.Fatal("命中映射的字符串应 changed=true")
	}
	if parent["root"] != filepath.Join(newRoot, "sub") {
		t.Fatalf("root 未映射: %v", parent["root"])
	}
	if rewriteVolumeExtraValue("rel", parent["rel"], parent, "rec", plan, &warnings) {
		t.Fatal("相对路径不应改写")
	}
	if !rewriteVolumeExtraValue("local_root", parent["local_root"], parent, "rec", plan, &warnings) {
		t.Fatal("未映射的 local_root 应被移除并返回 changed=true")
	}
	if _, still := parent["local_root"]; still {
		t.Fatal("未映射 local_root 应被删除")
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "extra.local_root") {
		t.Fatalf("应记 local_root 移除告警，got %v", warnings)
	}
	if !rewriteVolumeExtraValue("nested", parent["nested"], parent, "rec", plan, &warnings) {
		t.Fatal("嵌套 map 应递归改写并返回 changed")
	}
	if got := parent["nested"].(map[string]any)["encrypt_key_file"]; got != filepath.Join(newRoot, "key") {
		t.Fatalf("嵌套 map 路径未映射: %v", got)
	}
	if !rewriteVolumeExtraValue("list", parent["list"], parent, "rec", plan, &warnings) {
		t.Fatal("[]any 中的 map 应递归改写并返回 changed")
	}
	list := parent["list"].([]any)
	if got := list[0].(map[string]any)["root"]; got != filepath.Join(newRoot, "in-list") {
		t.Fatalf("[]any 内路径未映射: %v", got)
	}
	if rewriteVolumeExtraValue("num", parent["num"], parent, "rec", plan, &warnings) {
		t.Fatal("非字符串标量应返回 false")
	}
	if rewriteVolumeExtraValue("empty", parent["empty"], parent, "rec", plan, &warnings) {
		t.Fatal("空字符串应返回 false")
	}
}

// TestOldConfigPathResolver_NestedAndLocalRoots：credential_store.vault / hub.federation（含 peers）/
// local_volume_roots 的旧路径解析。
func TestOldConfigPathResolver_NestedAndLocalRoots(t *testing.T) {
	t.Parallel()
	base := "/old-base"
	raw := strings.Join([]string{
		"credential_store:",
		"  vault:",
		"    token_file: /old/vault-token",
		"    ca_file: /old/vault-ca.pem",
		"hub:",
		"  federation:",
		"    persist_file: /old/federation.json",
		"    peers:",
		"      - ca_file: /old/peer-ca.pem",
		"local_volume_roots:",
		"  - /old/local-root",
		"",
	}, "\n")
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatalf("yaml.Unmarshal: %v", err)
	}
	root := doc.Content[0]
	r := &oldConfigPathResolver{baseDir: base, flavor: oldPathPOSIX}
	if err := r.resolveNestedMaps(root); err != nil {
		t.Fatalf("resolveNestedMaps: %v", err)
	}
	if err := r.resolveLocalVolumeRoots(root); err != nil {
		t.Fatalf("resolveLocalVolumeRoots: %v", err)
	}
	// 共 5 个旧路径节点被解析并登记原始值（vault token/ca、federation persist、peer ca、local root）。
	if len(r.originals) != 5 {
		t.Fatalf("应解析 5 个旧路径节点，got %d: %+v", len(r.originals), r.originals)
	}
	labels := map[string]bool{}
	for _, o := range r.originals {
		labels[o.label] = true
	}
	for _, want := range []string{
		"credential_store.vault.token_file",
		"credential_store.vault.ca_file",
		"hub.federation.persist_file",
		"hub.federation.peers[0].ca_file",
		"local_volume_roots[0]",
	} {
		if !labels[want] {
			t.Fatalf("缺少解析标签 %q（got %v）", want, labels)
		}
	}
}
