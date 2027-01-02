// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

func buildTestArchive(t *testing.T, root string, cfgData []byte) string {
	t.Helper()
	cfg := &config.Config{StorageRoot: root, ConfigVersion: 1}
	plan, err := BuildPlan(cfg, ProfileFull)
	if err != nil {
		t.Fatalf("BuildPlan: %v", err)
	}
	archive := filepath.Join(filepath.Dir(root), "src.tar.gz")
	f, err := os.OpenFile(archive, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Create(context.Background(), plan, CreateOptions{
		ToolVersion: "test", ConfigVersion: 1, ConfigPath: "sproxy.yaml", ConfigData: cfgData,
		CreatedAt: time.Unix(1700000000, 0),
	}, f); err != nil {
		_ = f.Close()
		t.Fatalf("Create: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return archive
}

func TestApplyRestore_FullRoundTripAndPathRewrite(t *testing.T) {
	t.Parallel()
	base := canonicalRootPath(t.TempDir())
	oldRoot := filepath.Join(base, "old-data")
	if err := os.MkdirAll(filepath.Join(oldRoot, "alice", "user"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldRoot, "alice", "user", "a.txt"), []byte("restore-me"), 0o600); err != nil {
		t.Fatal(err)
	}
	// 用户卷记录：root 位于旧 storage_root 内，恢复后应随路径映射改写，且保留 extra_enc/未知字段。
	volDir := filepath.Join(oldRoot, "alice", "meta", "volume")
	if err := os.MkdirAll(volDir, 0o755); err != nil {
		t.Fatal(err)
	}
	oldVolRoot := filepath.Join(oldRoot, "__local_volumes", "localv")
	recBody := map[string]any{
		"name": "localv", "type": "local", "owner": "alice", "root": oldVolRoot,
		"extra_enc": "opaque-cipher-bytes", "future_field": map[string]any{"k": "v"},
	}
	recBytes, _ := json.MarshalIndent(recBody, "", "  ")
	if err := os.WriteFile(filepath.Join(volDir, "localv.json"), recBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	cfgData := []byte("storage_root: " + oldRoot + "\n")
	archive := buildTestArchive(t, oldRoot, cfgData)

	newRoot := filepath.Join(base, "new-data")
	cfgOut := filepath.Join(base, "new-sproxy.yaml")
	journal := filepath.Join(base, "restore.json")
	report, err := ApplyRestore(context.Background(), archive, RestoreOptions{
		TargetMap:   map[string]string{"storage": newRoot},
		ConfigOut:   cfgOut,
		JournalPath: journal,
	})
	if err != nil {
		t.Fatalf("ApplyRestore: %v", err)
	}
	if report.VolumeRecordsRewritten != 1 {
		t.Fatalf("应改写 1 条用户卷记录，got %d", report.VolumeRecordsRewritten)
	}
	if data, rerr := os.ReadFile(filepath.Join(newRoot, "alice", "user", "a.txt")); rerr != nil || string(data) != "restore-me" {
		t.Fatalf("恢复内容不符: %v %q", rerr, data)
	}
	gotCfg, err := os.ReadFile(cfgOut)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(gotCfg), newRoot) || strings.Contains(string(gotCfg), oldRoot) {
		t.Fatalf("配置未重写路径: %s", gotCfg)
	}
	if _, lerr := config.LoadConfig(cfgOut); lerr != nil {
		t.Fatalf("恢复配置应可加载: %v", lerr)
	}
	gotRecRaw, err := os.ReadFile(filepath.Join(newRoot, "alice", "meta", "volume", "localv.json"))
	if err != nil {
		t.Fatal(err)
	}
	var gotRec map[string]any
	if err := json.Unmarshal(gotRecRaw, &gotRec); err != nil {
		t.Fatal(err)
	}
	wantRoot := filepath.Join(newRoot, "__local_volumes", "localv")
	if gotRec["root"] != wantRoot {
		t.Fatalf("用户卷 root 未重写: got %v want %v", gotRec["root"], wantRoot)
	}
	if gotRec["extra_enc"] != "opaque-cipher-bytes" || gotRec["future_field"] == nil {
		t.Fatalf("用户卷记录未知字段/extra_enc 丢失: %s", gotRecRaw)
	}
	if _, err := os.Stat(journal); !os.IsNotExist(err) {
		t.Fatalf("成功后 journal 应删除: %v", err)
	}
}

func TestApplyRestore_ForceBacksUpExistingTarget(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	oldRoot := filepath.Join(base, "old")
	if err := os.MkdirAll(filepath.Join(oldRoot, "alice", "user"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldRoot, "alice", "user", "new.txt"), []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	archive := buildTestArchive(t, oldRoot, []byte("storage_root: "+oldRoot+"\n"))
	newRoot := filepath.Join(base, "existing")
	if err := os.MkdirAll(newRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(newRoot, "old.txt"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	// 未 --force 拒绝
	if _, err := ApplyRestore(context.Background(), archive, RestoreOptions{
		TargetMap: map[string]string{"storage": newRoot},
	}); err == nil {
		t.Fatal("目标已存在且未 --force 应拒绝")
	}
	report, err := ApplyRestore(context.Background(), archive, RestoreOptions{
		TargetMap:   map[string]string{"storage": newRoot},
		ConfigOut:   filepath.Join(base, "cfg.yaml"),
		JournalPath: filepath.Join(base, "j.json"),
		Force:       true,
	})
	if err != nil {
		t.Fatalf("ApplyRestore force: %v", err)
	}
	if len(report.PreRestoreBackups) != 1 {
		t.Fatalf("应记录 pre-restore 备份: %+v", report.PreRestoreBackups)
	}
	if data, err := os.ReadFile(filepath.Join(report.PreRestoreBackups[0], "old.txt")); err != nil || string(data) != "old" {
		t.Fatalf("旧目标备份内容不符: %v %q", err, data)
	}
	if data, err := os.ReadFile(filepath.Join(newRoot, "alice", "user", "new.txt")); err != nil || string(data) != "new" {
		t.Fatalf("新目标内容不符: %v %q", err, data)
	}
}

func TestApplyRestore_ConfigInvalidRollsBackStaging(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	oldRoot := filepath.Join(base, "old")
	if err := os.MkdirAll(filepath.Join(oldRoot, "alice", "user"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldRoot, "alice", "user", "a.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	archive := buildTestArchive(t, oldRoot, []byte("config_version: 99\nstorage_root: "+oldRoot+"\n"))
	newRoot := filepath.Join(base, "new")
	journal := filepath.Join(base, "j.json")
	_, applyErr := ApplyRestore(context.Background(), archive, RestoreOptions{
		TargetMap:   map[string]string{"storage": newRoot},
		ConfigOut:   filepath.Join(base, "out.yaml"),
		JournalPath: journal,
	})
	if applyErr == nil {
		t.Fatal("未来 config_version 应导致恢复失败")
	}
	if _, err := os.Stat(newRoot); !os.IsNotExist(err) {
		t.Fatalf("失败恢复不得触碰目标: %v", err)
	}
	if _, err := os.Stat(journal); !os.IsNotExist(err) {
		t.Fatalf("失败回滚后 journal 应清理（applyErr=%v）: %v", applyErr, err)
	}
}

func TestRecoverRestoreJournal_RestoresOldTarget(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	target := filepath.Join(base, "data")
	pre := target + ".pre-restore-x"
	staging := filepath.Join(base, ".sproxy-restore-storage-test")
	if err := os.MkdirAll(pre, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pre, "old.txt"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "new.txt"), []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	journalPath := filepath.Join(base, ".sproxy-restore-journal.json")
	j := &RestoreJournal{
		Format: RestoreJournalFormat, StartedAt: "2026-01-01T00:00:00Z", ArchivePath: "a.tar.gz",
		Targets: []JournalTarget{{RootID: "storage", Target: target, Staging: staging, PreRestore: pre, TargetExisted: true, State: JournalStatePromoted}},
	}
	if err := writeRestoreJournal(journalPath, j); err != nil {
		t.Fatal(err)
	}
	if err := RecoverRestoreJournal(journalPath); err != nil {
		t.Fatalf("RecoverRestoreJournal: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(target, "old.txt")); err != nil || string(data) != "old" {
		t.Fatalf("旧目标应恢复: %v %q", err, data)
	}
	if _, err := os.Stat(filepath.Join(target, "new.txt")); !os.IsNotExist(err) {
		t.Fatalf("新目标应移除: %v", err)
	}
	if _, err := os.Stat(journalPath); !os.IsNotExist(err) {
		t.Fatalf("journal 应删除: %v", err)
	}
	_ = bytes.MinRead
}

func TestBuildRestorePlan_RejectsCrossLayoutVersion(t *testing.T) {
	t.Parallel()
	manifest := Manifest{
		Format:  Format,
		Profile: ProfileFull,
		Roots: []RootSpec{{
			ID: "storage", Kind: RootStorage, OriginalPath: "/old/data",
			LayoutVer: "1", Exists: true,
		}},
	}
	_, err := BuildRestorePlan("a.tar.gz", manifest, RestoreOptions{
		TargetMap: map[string]string{"storage": filepath.Join(t.TempDir(), "new")},
	})
	if err == nil || !strings.Contains(err.Error(), "布局版本") {
		t.Fatalf("跨布局版本应拒绝，got %v", err)
	}
}

func TestApplyRestore_RewritesStateStoreDir(t *testing.T) {
	t.Parallel()
	base := canonicalRootPath(t.TempDir())
	oldRoot := filepath.Join(base, "old-data")
	oldState := filepath.Join(base, "old-state")
	if err := os.MkdirAll(filepath.Join(oldRoot, "alice", "user"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldRoot, "alice", "user", "a.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(oldState, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldState, "state.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		StorageRoot: oldRoot, ConfigVersion: 1,
		StateStore: config.StateStoreConfig{Type: "local", Dir: oldState},
	}
	plan, err := BuildPlan(cfg, ProfileFull)
	if err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(base, "state.tar.gz")
	f, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	cfgData := []byte("storage_root: " + oldRoot + "\nstate_store:\n  type: local\n  dir: " + oldState + "\n")
	if _, cerr := Create(context.Background(), plan, CreateOptions{
		ConfigVersion: 1, ConfigPath: "sproxy.yaml", ConfigData: cfgData, CreatedAt: time.Unix(1700000000, 0),
	}, f); cerr != nil {
		_ = f.Close()
		t.Fatal(cerr)
	}
	if cerr := f.Close(); cerr != nil {
		t.Fatal(cerr)
	}
	newRoot := filepath.Join(base, "new-data")
	newState := filepath.Join(base, "new-state")
	cfgOut := filepath.Join(base, "new.yaml")
	journal := filepath.Join(base, "j.json")
	if _, aerr := ApplyRestore(context.Background(), archive, RestoreOptions{
		TargetMap:   map[string]string{"storage": newRoot, "state_store": newState},
		ConfigOut:   cfgOut,
		JournalPath: journal,
	}); aerr != nil {
		t.Fatalf("ApplyRestore: %v", aerr)
	}
	got, err := os.ReadFile(cfgOut)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), newState) || strings.Contains(string(got), oldState) {
		t.Fatalf("state_store.dir 未重写: %s", got)
	}
	if data, err := os.ReadFile(filepath.Join(newState, "state.json")); err != nil || string(data) != "{}" {
		t.Fatalf("state_store 数据未恢复: %v %q", err, data)
	}
}

func TestRewriteOwnerVolumeRecords_FailsClosedOnReadOrBadRoot(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	plan := &RestorePlan{PathMap: []PathMapping{{OldRoot: filepath.Join(base, "old"), NewRoot: filepath.Join(base, "new")}}}
	dir := filepath.Join(base, "b", "meta", "volume")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	rec := filepath.Join(dir, "v.json")
	if err := os.WriteFile(rec, []byte(`{"root":123}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := rewriteOwnerVolumeRecords(dir, plan); err == nil {
		t.Fatal("root 非字符串记录应报错（不得静默保留旧路径）")
	}
	if err := os.WriteFile(rec, []byte(`{bad json`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := rewriteOwnerVolumeRecords(dir, plan); err == nil {
		t.Fatal("损坏记录应报错（不得静默跳过 root 改写）")
	}
}

func TestBuildRestorePlan_RejectsPathsInsideTargets(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	target := filepath.Join(base, "new-data")
	manifest := Manifest{
		Format:  Format,
		Profile: ProfileFull,
		Roots:   []RootSpec{{ID: "storage", Kind: RootStorage, OriginalPath: filepath.Join(base, "old"), LayoutVer: "2", Exists: true}},
	}
	cases := []struct {
		name string
		opts RestoreOptions
	}{
		{
			name: "config-out inside target",
			opts: RestoreOptions{
				TargetMap: map[string]string{"storage": target},
				ConfigOut: filepath.Join(target, "sproxy.yaml"),
			},
		},
		{
			name: "config-out equals target",
			opts: RestoreOptions{
				TargetMap: map[string]string{"storage": target},
				ConfigOut: target,
			},
		},
		{
			name: "journal inside target",
			opts: RestoreOptions{
				TargetMap:   map[string]string{"storage": target},
				JournalPath: filepath.Join(target, "restore.json"),
			},
		},
		{
			name: "archive inside target",
			opts: RestoreOptions{
				TargetMap: map[string]string{"storage": target},
			},
		},
	}
	for _, tc := range cases {
		archive := "a.tar.gz"
		if tc.name == "archive inside target" {
			archive = filepath.Join(target, "a.tar.gz")
		}
		if _, err := BuildRestorePlan(archive, manifest, tc.opts); err == nil {
			t.Errorf("%s 应拒绝", tc.name)
		}
	}
}

func TestRecoverRestoreJournal_OldMovedRestoresAndCleansStaging(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	target := filepath.Join(base, "data")
	pre := filepath.Join(base, "data.pre-restore-x")
	staging := filepath.Join(base, ".sproxy-restore-storage-test")
	if err := os.MkdirAll(pre, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pre, "old.txt"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(staging, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staging, "new.txt"), []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	journalPath := filepath.Join(base, "j.json")
	j := &RestoreJournal{
		Format: RestoreJournalFormat, StartedAt: "2026-01-01T00:00:00Z", ArchivePath: "a.tar.gz",
		Targets: []JournalTarget{{
			RootID: "storage", Target: target, Staging: staging, PreRestore: pre,
			TargetExisted: true, State: JournalStateOldMoved,
		}},
	}
	if err := writeRestoreJournal(journalPath, j); err != nil {
		t.Fatal(err)
	}
	if err := RecoverRestoreJournal(journalPath); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(target, "old.txt")); err != nil || string(data) != "old" {
		t.Fatalf("旧目标应恢复: %v %q", err, data)
	}
	if _, err := os.Stat(staging); !os.IsNotExist(err) {
		t.Fatalf("old_moved 回滚应清理 staging: %v", err)
	}
}

func TestSafeRootID_AvoidsSanitizeCollision(t *testing.T) {
	t.Parallel()
	a := safeRootID("volume:a:b")
	b := safeRootID("volume:a-b")
	if a == b {
		t.Fatalf("不同 root ID 消毒后不应碰撞: %q", a)
	}
}

func TestBuildRestorePlan_RejectsUnsafeCoveredRelativePath(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	manifest := Manifest{
		Format:  Format,
		Profile: ProfileFull,
		Roots: []RootSpec{
			{ID: "storage", Kind: RootStorage, OriginalPath: filepath.Join(base, "old"), LayoutVer: "2", Exists: true},
			{
				ID: "volume:nested", Kind: RootVolume, OriginalPath: filepath.Join(base, "escape"),
				CoveredBy: "storage", RelativePath: "../escape", LayoutVer: "2", Exists: true,
			},
		},
	}
	_, err := BuildRestorePlan("a.tar.gz", manifest, RestoreOptions{
		TargetMap: map[string]string{"storage": filepath.Join(base, "new")},
	})
	if err == nil {
		t.Fatal("covered_by 相对路径逃逸应被拒绝")
	}
}

func TestExtractRestoreArchive_RejectsArchiveNotMatchingManifest(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	rootA := filepath.Join(base, "root-a")
	rootB := filepath.Join(base, "root-b")
	for _, root := range []string{rootA, rootB} {
		if err := os.MkdirAll(filepath.Join(root, "alice", "user"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(rootA, "alice", "user", "a.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rootB, "alice", "user", "a.txt"), []byte("world"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgData := []byte("storage_root: /same\n")
	archiveA := buildTestArchive(t, rootA, cfgData)
	f, err := os.Open(archiveA)
	if err != nil {
		t.Fatal(err)
	}
	manifestA, _, verr := VerifyArchive(f)
	_ = f.Close()
	if verr != nil {
		t.Fatal(verr)
	}
	archiveB := buildTestArchive(t, rootB, cfgData)
	staging := filepath.Join(base, "staging")
	if err := os.MkdirAll(staging, 0o755); err != nil {
		t.Fatal(err)
	}
	journal := &RestoreJournal{Targets: []JournalTarget{{RootID: "storage", Staging: staging}}}
	plan := &RestorePlan{Manifest: manifestA}
	if _, err := extractRestoreArchive(context.Background(), archiveB, plan, journal, nil); err == nil {
		t.Fatal("与 manifest 不一致的归档提取应拒绝")
	}
}

func TestBuildRestorePlan_RejectsUnknownTargetMapRoot(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	manifest := Manifest{
		Format:  Format,
		Profile: ProfileFull,
		Roots:   []RootSpec{{ID: "storage", Kind: RootStorage, OriginalPath: filepath.Join(base, "old"), LayoutVer: "2", Exists: true}},
	}
	_, err := BuildRestorePlan("a.tar.gz", manifest, RestoreOptions{
		TargetMap: map[string]string{
			"storage": filepath.Join(base, "new"),
			"typo":    filepath.Join(base, "other"),
		},
	})
	if err == nil || !strings.Contains(err.Error(), "未知 root ID") {
		t.Fatalf("未知 target-map key 应拒绝，got %v", err)
	}
}

func TestRestoreExtractVerifier_RejectsMalformedManifestPayload(t *testing.T) {
	t.Parallel()
	manifest := &Manifest{Format: Format, Profile: ProfileFull}
	v := newRestoreExtractVerifier(manifest)
	payload := []byte("{not-json")
	hdr := &tar.Header{Typeflag: tar.TypeReg, Size: int64(len(payload))}
	if err := v.handleManifest(bytes.NewReader(payload), hdr); err == nil {
		t.Fatal("非 JSON manifest 载荷应拒绝")
	}
}

func TestRecoverRestoreJournal_RejectsUnsafePathStructure(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	cases := []*RestoreJournal{
		{
			Format: RestoreJournalFormat, StartedAt: "2026-01-01T00:00:00Z", ArchivePath: "a.tar.gz",
			Targets: []JournalTarget{{
				RootID: "storage", Target: filepath.Join(base, "data"),
				Staging: filepath.Join(base, "wrong-parent", ".sproxy-restore-x"),
				State:   JournalStateStaged,
			}},
		},
		{
			Format: RestoreJournalFormat, StartedAt: "2026-01-01T00:00:00Z", ArchivePath: "a.tar.gz",
			Targets: []JournalTarget{{
				RootID: "storage", Target: filepath.Join(base, "data"),
				Staging:    filepath.Join(base, ".sproxy-restore-x"),
				PreRestore: filepath.Join(base, "other.pre-restore-x"),
				State:      JournalStateOldMoved,
			}},
		},
	}
	for i, j := range cases {
		path := filepath.Join(base, "j.json")
		if err := writeRestoreJournal(path, j); err != nil {
			t.Fatal(err)
		}
		if err := RecoverRestoreJournal(path); err == nil {
			t.Errorf("case %d 非法 journal 路径结构应拒绝", i)
		}
	}
}

func TestBuildRestorePlan_RejectsInconsistentCoveredOriginalPath(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	manifest := Manifest{
		Format:  Format,
		Profile: ProfileFull,
		Roots: []RootSpec{
			{ID: "storage", Kind: RootStorage, OriginalPath: filepath.Join(base, "old"), LayoutVer: "2", Exists: true},
			{
				ID: "volume:nested", Kind: RootVolume, OriginalPath: filepath.Join(base, "other"),
				CoveredBy: "storage", RelativePath: "nested", LayoutVer: "2", Exists: true,
			},
		},
	}
	_, err := BuildRestorePlan("a.tar.gz", manifest, RestoreOptions{
		TargetMap: map[string]string{"storage": filepath.Join(base, "new")},
	})
	if err == nil || !strings.Contains(err.Error(), "original_path") {
		t.Fatalf("original_path 与 relative_path 不一致应拒绝，got %v", err)
	}
}

func TestReadRestoreJournal_RejectsDuplicateRootID(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	j := &RestoreJournal{
		Format: RestoreJournalFormat, StartedAt: "2026-01-01T00:00:00Z", ArchivePath: "a.tar.gz",
		Targets: []JournalTarget{
			{RootID: "storage", Target: filepath.Join(base, "a", "data"), Staging: filepath.Join(base, "a", ".sproxy-restore-x"), State: JournalStateStaged},
			{RootID: "storage", Target: filepath.Join(base, "b", "data"), Staging: filepath.Join(base, "b", ".sproxy-restore-x"), State: JournalStateStaged},
		},
	}
	path := filepath.Join(base, "j.json")
	if err := writeRestoreJournal(path, j); err != nil {
		t.Fatal(err)
	}
	if _, err := readRestoreJournal(path); err == nil || !strings.Contains(err.Error(), "重复 root_id") {
		t.Fatalf("重复 root_id 应拒绝，got %v", err)
	}
}

func TestApplyRestore_RejectsExistingStagingDirectory(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	oldRoot := filepath.Join(base, "old")
	if err := os.MkdirAll(filepath.Join(oldRoot, "alice", "user"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldRoot, "alice", "user", "a.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	archive := buildTestArchive(t, oldRoot, []byte("storage_root: "+oldRoot+"\n"))
	newRoot := filepath.Join(base, "new")
	now := time.Unix(1700000000, 0)
	suffix := now.UTC().Format("20060102-150405.000000000")
	staging := filepath.Join(base, ".sproxy-restore-"+safeRootID("storage")+"-"+suffix)
	if err := os.MkdirAll(staging, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staging, "stale.txt"), []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyRestore(context.Background(), archive, RestoreOptions{
		TargetMap:   map[string]string{"storage": newRoot},
		ConfigOut:   filepath.Join(base, "new.yaml"),
		JournalPath: filepath.Join(base, "j.json"),
		Now:         now,
	}); err == nil {
		t.Fatal("已存在的 staging 目录应拒绝复用（避免陈旧文件被带入恢复目标）")
	}
}

func TestApplyRestore_RejectsExistingConfigStagingPath(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	oldRoot := filepath.Join(base, "old")
	if err := os.MkdirAll(filepath.Join(oldRoot, "alice", "user"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldRoot, "alice", "user", "a.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	archive := buildTestArchive(t, oldRoot, []byte("storage_root: "+oldRoot+"\n"))
	now := time.Unix(1700000000, 0)
	suffix := now.UTC().Format("20060102-150405.000000000")
	cfgOut := filepath.Join(base, "new.yaml")
	cfgStaging := filepath.Join(filepath.Dir(cfgOut), ".sproxy-restore-config-"+suffix+".tmp")
	if err := os.WriteFile(cfgStaging, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyRestore(context.Background(), archive, RestoreOptions{
		TargetMap:   map[string]string{"storage": filepath.Join(base, "new")},
		ConfigOut:   cfgOut,
		JournalPath: filepath.Join(base, "j.json"),
		Now:         now,
	}); err == nil {
		t.Fatal("已存在的配置 staging 路径应拒绝复用")
	}
}

func TestApplyRestore_LegacyExtraRootSecretsAndLegacyKeys(t *testing.T) {
	t.Parallel()
	base := canonicalRootPath(t.TempDir())
	oldRoot := filepath.Join(base, "old-storage")
	oldKeys := filepath.Join(base, "old-keys")
	if err := os.MkdirAll(filepath.Join(oldRoot, "alice", "user"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldRoot, "alice", "user", "a.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(oldKeys, "secrets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldKeys, "secrets", "datakey"), []byte("secret-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		StorageRoot: oldRoot, ConfigVersion: 1,
		Volumes: []config.VolumeConfig{
			{Name: "default", Type: "local", Extra: map[string]any{"root": oldRoot}},
			{Name: "mykeys", Type: "secrets", Extra: map[string]any{"target": "local", "root": oldKeys}},
		},
	}
	plan, err := BuildPlan(cfg, ProfileFull)
	if err != nil {
		t.Fatal(err)
	}
	oldLog := filepath.Join(base, "old-logs", "sproxy.log")
	oldLocal := filepath.Join(base, "old-local")
	cfgData := []byte("storage_root: " + oldRoot + "\n" +
		"trusted_volume:\n  direct_download: 500MB\n" +
		"logging:\n  file: " + oldLog + "\n" +
		"volumes:\n" +
		"- name: default\n  type: local\n  extra:\n    root: " + oldRoot + "\n    local_root: " + oldLocal + "\n" +
		"- name: mykeys\n  type: secrets\n  extra:\n    target: local\n    root: " + oldKeys + "\n")
	archive := filepath.Join(base, "legacy.tar.gz")
	f, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	if _, cerr := Create(context.Background(), plan, CreateOptions{
		ConfigVersion: 1, ConfigPath: "sproxy.yaml", ConfigData: cfgData, CreatedAt: time.Unix(1700000000, 0),
	}, f); cerr != nil {
		_ = f.Close()
		t.Fatal(cerr)
	}
	if cerr := f.Close(); cerr != nil {
		t.Fatal(cerr)
	}
	newRoot := filepath.Join(base, "new-storage")
	newKeys := filepath.Join(base, "new-keys")
	cfgOut := filepath.Join(base, "new.yaml")
	report, err := ApplyRestore(context.Background(), archive, RestoreOptions{
		TargetMap:   map[string]string{"storage": newRoot, "volume:mykeys": newKeys},
		ConfigOut:   cfgOut,
		JournalPath: filepath.Join(base, "j.json"),
	})
	if err != nil {
		t.Fatalf("ApplyRestore: %v", err)
	}
	out, err := os.ReadFile(cfgOut)
	if err != nil {
		t.Fatal(err)
	}
	txt := string(out)
	for _, want := range []string{newRoot, newKeys, "direct_download: 500MB", "config_version: 1"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("恢复配置缺少 %q: %s", want, txt)
		}
	}
	if strings.Contains(txt, oldRoot) || strings.Contains(txt, oldKeys) || strings.Contains(txt, "local_root:") || strings.Contains(txt, oldLog) {
		t.Fatalf("恢复配置仍含旧路径/local_root: %s", txt)
	}
	wantLog := filepath.Join(filepath.Dir(cfgOut), "logs", "sproxy.log")
	if !strings.Contains(txt, wantLog) {
		t.Fatalf("logging.file 应重定位到 %q: %s", wantLog, txt)
	}
	joined := strings.Join(report.Warnings, "\n")
	if !strings.Contains(joined, "logging.file") || !strings.Contains(joined, "extra.local_root") {
		t.Fatalf("恢复报告应告警重定位: %s", joined)
	}
	if data, rerr := os.ReadFile(filepath.Join(newKeys, "secrets", "datakey")); rerr != nil || string(data) != "secret-key" {
		t.Fatalf("secrets 卷数据未恢复: %v %q", rerr, data)
	}
}

func TestApplyRestore_PreservesSymlinkAndHardlink(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	oldRoot := filepath.Join(base, "old")
	if err := os.MkdirAll(filepath.Join(oldRoot, "alice", "user", "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(oldRoot, "alice", "user", "dir", "a.txt")
	if err := os.WriteFile(src, []byte("link-target"), 0o600); err != nil {
		t.Fatal(err)
	}
	hard := filepath.Join(oldRoot, "alice", "user", "dir", "hard.txt")
	hardOK := os.Link(src, hard) == nil
	sym := filepath.Join(oldRoot, "alice", "user", "dir", "sym.txt")
	symOK := os.Symlink("a.txt", sym) == nil
	archive := buildTestArchive(t, oldRoot, []byte("storage_root: "+oldRoot+"\n"))
	newRoot := filepath.Join(base, "new")
	if _, err := ApplyRestore(context.Background(), archive, RestoreOptions{
		TargetMap:   map[string]string{"storage": newRoot},
		ConfigOut:   filepath.Join(base, "new.yaml"),
		JournalPath: filepath.Join(base, "j.json"),
	}); err != nil {
		t.Fatalf("ApplyRestore: %v", err)
	}
	newFile := filepath.Join(newRoot, "alice", "user", "dir", "a.txt")
	if data, err := os.ReadFile(newFile); err != nil || string(data) != "link-target" {
		t.Fatalf("主文件恢复不符: %v %q", err, data)
	}
	if hardOK {
		newHard := filepath.Join(newRoot, "alice", "user", "dir", "hard.txt")
		fi1, err1 := os.Stat(newFile)
		fi2, err2 := os.Stat(newHard)
		if err1 != nil || err2 != nil || !os.SameFile(fi1, fi2) {
			t.Fatalf("硬链接关系丢失: err1=%v err2=%v same=%v", err1, err2, os.SameFile(fi1, fi2))
		}
	}
	if symOK {
		newSym := filepath.Join(newRoot, "alice", "user", "dir", "sym.txt")
		target, err := os.Readlink(newSym)
		if err != nil || filepath.ToSlash(target) != "a.txt" {
			t.Fatalf("符号链接恢复不符: %v %q", err, target)
		}
	}
}

func TestApplyRestore_ConfigProfileOnly(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	oldRoot := filepath.Join(base, "old")
	cfg := &config.Config{StorageRoot: oldRoot, ConfigVersion: 1}
	plan, err := BuildPlan(cfg, ProfileConfig)
	if err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(base, "cfg.tar.gz")
	f, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	cfgData := []byte("storage_root: " + oldRoot + "\nlogging:\n  file: " + filepath.Join(base, "old.log") + "\n")
	if _, cerr := Create(context.Background(), plan, CreateOptions{
		ConfigVersion: 1, ConfigPath: "sproxy.yaml", ConfigData: cfgData, CreatedAt: time.Unix(1700000000, 0),
	}, f); cerr != nil {
		_ = f.Close()
		t.Fatal(cerr)
	}
	if cerr := f.Close(); cerr != nil {
		t.Fatal(cerr)
	}
	cfgOut := filepath.Join(base, "out.yaml")
	if _, aerr := ApplyRestore(context.Background(), archive, RestoreOptions{
		ConfigOut: cfgOut, JournalPath: filepath.Join(base, "j.json"),
	}); aerr != nil {
		t.Fatalf("config restore: %v", aerr)
	}
	data, err := os.ReadFile(cfgOut)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "config_version: 1") || !strings.Contains(string(data), "storage_root: "+oldRoot) {
		t.Fatalf("config profile 恢复结果不符: %s", data)
	}
}

func TestApplyRestore_MetaProfileKeepsMetaOnly(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	oldRoot := filepath.Join(base, "old")
	oldKeys := filepath.Join(base, "keys")
	if err := os.MkdirAll(filepath.Join(oldRoot, "alice", "user"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldRoot, "alice", "user", "secret-data.txt"), []byte("user-data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(oldRoot, "alice", "meta", "volume"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldRoot, "alice", "meta", "volume", "v.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(oldKeys, "secrets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldKeys, "secrets", "datakey"), []byte("key"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		StorageRoot: oldRoot, ConfigVersion: 1,
		Volumes: []config.VolumeConfig{
			{Name: "default", Type: "local", Root: oldRoot},
			{Name: "mykeys", Type: "secrets", Extra: map[string]any{"target": "local", "root": oldKeys}},
		},
	}
	plan, err := BuildPlan(cfg, ProfileMeta)
	if err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(base, "meta.tar.gz")
	f, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	cfgData := []byte("storage_root: " + oldRoot + "\nvolumes:\n- name: default\n  type: local\n  root: " + oldRoot + "\n- name: mykeys\n  type: secrets\n  extra:\n    target: local\n    root: " + oldKeys + "\n")
	if _, cerr := Create(context.Background(), plan, CreateOptions{
		ConfigVersion: 1, ConfigPath: "sproxy.yaml", ConfigData: cfgData, CreatedAt: time.Unix(1700000000, 0),
	}, f); cerr != nil {
		_ = f.Close()
		t.Fatal(cerr)
	}
	if cerr := f.Close(); cerr != nil {
		t.Fatal(cerr)
	}
	newRoot := filepath.Join(base, "new")
	newKeys := filepath.Join(base, "newkeys")
	if _, err := ApplyRestore(context.Background(), archive, RestoreOptions{
		TargetMap:   map[string]string{"storage": newRoot, "volume:mykeys": newKeys},
		ConfigOut:   filepath.Join(base, "out.yaml"),
		JournalPath: filepath.Join(base, "j.json"),
	}); err != nil {
		t.Fatalf("meta restore: %v", err)
	}
	if _, err := os.Stat(filepath.Join(newRoot, "alice", "meta", "volume", "v.json")); err != nil {
		t.Fatalf("元数据未恢复: %v", err)
	}
	if _, err := os.Stat(filepath.Join(newRoot, "alice", "user", "secret-data.txt")); !os.IsNotExist(err) {
		t.Fatalf("meta 恢复不应包含用户数据: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(newKeys, "secrets", "datakey")); err != nil || string(data) != "key" {
		t.Fatalf("secrets 未恢复: %v %q", err, data)
	}
}

func TestApplyRestore_PreservesDirectoryMtime(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	oldRoot := filepath.Join(base, "old")
	sub := filepath.Join(oldRoot, "alice", "user", "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "a.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	wantSub := time.Unix(1700000000, 123456789)
	wantUser := time.Unix(1699999000, 987654321)
	if err := os.Chtimes(sub, wantSub, wantSub); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(oldRoot, "alice", "user"), wantUser, wantUser); err != nil {
		t.Fatal(err)
	}
	archive := buildTestArchive(t, oldRoot, []byte("storage_root: "+oldRoot+"\n"))
	newRoot := filepath.Join(base, "new")
	if _, err := ApplyRestore(context.Background(), archive, RestoreOptions{
		TargetMap:   map[string]string{"storage": newRoot},
		ConfigOut:   filepath.Join(base, "new.yaml"),
		JournalPath: filepath.Join(base, "j.json"),
	}); err != nil {
		t.Fatalf("ApplyRestore: %v", err)
	}
	gotSub, err := os.Stat(filepath.Join(newRoot, "alice", "user", "sub"))
	if err != nil {
		t.Fatal(err)
	}
	if absNanos(gotSub.ModTime().UnixNano()-wantSub.UnixNano()) > 1000 {
		t.Fatalf("目录 mtime 未保持: got=%d want=%d", gotSub.ModTime().UnixNano(), wantSub.UnixNano())
	}
	gotUser, err := os.Stat(filepath.Join(newRoot, "alice", "user"))
	if err != nil {
		t.Fatal(err)
	}
	if absNanos(gotUser.ModTime().UnixNano()-wantUser.UnixNano()) > 1000 {
		t.Fatalf("父目录 mtime 未保持: got=%d want=%d", gotUser.ModTime().UnixNano(), wantUser.UnixNano())
	}
}

func absNanos(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

func TestApplyRestore_PreservesReadOnlyDirectory(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	oldRoot := filepath.Join(base, "old")
	roDir := filepath.Join(oldRoot, "alice", "user", "readonly")
	if err := os.MkdirAll(roDir, 0o755); err != nil {
		t.Fatal(err)
	}
	filePath := filepath.Join(roDir, "a.txt")
	if err := os.WriteFile(filePath, []byte("readonly-dir-content"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filePath, 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(roDir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(roDir, 0o755)
		_ = os.Chmod(filePath, 0o600)
	})
	archive := buildTestArchive(t, oldRoot, []byte("storage_root: "+oldRoot+"\n"))
	newRoot := filepath.Join(base, "new")
	if _, err := ApplyRestore(context.Background(), archive, RestoreOptions{
		TargetMap:   map[string]string{"storage": newRoot},
		ConfigOut:   filepath.Join(base, "new.yaml"),
		JournalPath: filepath.Join(base, "j.json"),
	}); err != nil {
		t.Fatalf("ApplyRestore read-only dir: %v", err)
	}
	gotDir := filepath.Join(newRoot, "alice", "user", "readonly")
	gotFile := filepath.Join(gotDir, "a.txt")
	t.Cleanup(func() {
		_ = os.Chmod(gotDir, 0o755)
		_ = os.Chmod(gotFile, 0o600)
	})
	if data, err := os.ReadFile(gotFile); err != nil || string(data) != "readonly-dir-content" {
		t.Fatalf("只读目录内文件恢复失败: %v %q", err, data)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(filepath.Join(newRoot, "alice", "user", "readonly"))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o555 {
			t.Fatalf("只读目录权限未保持: got=%o", fi.Mode().Perm())
		}
		ffi, err := os.Stat(gotFile)
		if err != nil {
			t.Fatal(err)
		}
		if ffi.Mode().Perm() != 0o400 {
			t.Fatalf("只读文件权限未保持: got=%o", ffi.Mode().Perm())
		}
	}
}

func TestBuildRestorePlan_RejectsCaseCollisionOnCaseInsensitiveFS(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "windows" && runtime.GOOS != "darwin" {
		t.Skip("大小写不敏感平台限定")
	}
	base := t.TempDir()
	manifest := Manifest{
		Format:  Format,
		Profile: ProfileFull,
		Roots:   []RootSpec{{ID: "storage", Kind: RootStorage, OriginalPath: filepath.Join(base, "old"), LayoutVer: "2", Exists: true}},
		Entries: []Entry{
			{Root: "storage", Path: "owner/user/A.txt", Type: "file", Size: 1, SHA256: "aa"},
			{Root: "storage", Path: "owner/user/a.txt", Type: "file", Size: 1, SHA256: "bb"},
		},
	}
	if _, err := BuildRestorePlan("a.tar.gz", manifest, RestoreOptions{
		TargetMap: map[string]string{"storage": filepath.Join(base, "new")},
	}); err == nil || !strings.Contains(err.Error(), "大小写冲突") {
		t.Fatalf("大小写冲突应拒绝，got %v", err)
	}
}

func TestBuildRestorePlan_RejectsWindowsReservedName(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "windows" {
		t.Skip("Windows 平台限定")
	}
	base := t.TempDir()
	manifest := Manifest{
		Format:  Format,
		Profile: ProfileFull,
		Roots:   []RootSpec{{ID: "storage", Kind: RootStorage, OriginalPath: filepath.Join(base, "old"), LayoutVer: "2", Exists: true}},
		Entries: []Entry{{Root: "storage", Path: "owner/user/CON.txt", Type: "file", Size: 1, SHA256: "aa"}},
	}
	if _, err := BuildRestorePlan("a.tar.gz", manifest, RestoreOptions{
		TargetMap: map[string]string{"storage": filepath.Join(base, "new")},
	}); err == nil || !strings.Contains(err.Error(), "保留设备名") {
		t.Fatalf("Windows 保留名应拒绝，got %v", err)
	}
}

func TestApplyRestore_ForceOverwritesExistingConfig(t *testing.T) {
	t.Parallel()
	base := canonicalRootPath(t.TempDir())
	oldRoot := filepath.Join(base, "old")
	if err := os.MkdirAll(filepath.Join(oldRoot, "alice", "user"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldRoot, "alice", "user", "a.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	archive := buildTestArchive(t, oldRoot, []byte("storage_root: "+oldRoot+"\n"))
	cfgOut := filepath.Join(base, "existing.yaml")
	if err := os.WriteFile(cfgOut, []byte("old-config"), 0o600); err != nil {
		t.Fatal(err)
	}
	newRoot := filepath.Join(base, "new")
	report, err := ApplyRestore(context.Background(), archive, RestoreOptions{
		TargetMap:   map[string]string{"storage": newRoot},
		ConfigOut:   cfgOut,
		JournalPath: filepath.Join(base, "j.json"),
		Force:       true,
	})
	if err != nil {
		t.Fatalf("force 覆盖已有配置应成功: %v", err)
	}
	data, rerr := os.ReadFile(cfgOut)
	if rerr != nil || !strings.Contains(string(data), newRoot) {
		t.Fatalf("配置未更新: %v %s", rerr, data)
	}
	foundBackup := false
	for _, b := range report.PreRestoreBackups {
		if content, rerr := os.ReadFile(b); rerr == nil && string(content) == "old-config" {
			foundBackup = true
		}
	}
	if !foundBackup {
		t.Fatalf("应保留旧配置 pre-restore 备份: %+v", report.PreRestoreBackups)
	}
}

func TestBuildRestorePlan_WarnsExternalDependenciesAndCachePending(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	manifest := Manifest{
		Format:       Format,
		Profile:      ProfileFull,
		Roots:        []RootSpec{{ID: "storage", Kind: RootStorage, OriginalPath: filepath.Join(base, "old"), LayoutVer: "2", Exists: true}},
		Warnings:     []string{"backup-warning"},
		CachePending: []CachePendingSummary{{Pool: "p", Count: 2}},
		ExternalDependencies: []ExternalDependency{
			{Type: "state_store", Name: "mongo", Required: true, Detail: "needs dump"},
			{Type: "remote_volume", Name: "remote", Required: false},
		},
	}
	plan, err := BuildRestorePlan("a.tar.gz", manifest, RestoreOptions{
		TargetMap: map[string]string{"storage": filepath.Join(base, "new")},
	})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(plan.Warnings, "\n")
	for _, want := range []string{"backup-warning", "awaiting_upload", "state_store", "mongo"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("恢复 plan 应提示 %q: %s", want, joined)
		}
	}
	if strings.Contains(joined, "remote") {
		t.Fatalf("非必需 remote_volume 不应产生必需依赖告警: %s", joined)
	}
}

func TestRollbackRestoreJournal_AfterPartialPromotion(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	journalPath := filepath.Join(base, "journal.json")
	targets := []JournalTarget{
		{
			RootID: "storage", Target: filepath.Join(base, "t1"),
			Staging: filepath.Join(base, ".sproxy-restore-t1"), PreRestore: filepath.Join(base, "t1.pre-restore-x"),
			TargetExisted: true, State: JournalStateStaged,
		},
		{
			RootID: "volume:mykeys", Target: filepath.Join(base, "t2"),
			Staging: filepath.Join(base, ".sproxy-restore-t2"), PreRestore: filepath.Join(base, "t2.pre-restore-x"),
			TargetExisted: true, State: JournalStateStaged,
		},
	}
	for i, tgt := range targets {
		if err := os.MkdirAll(tgt.Target, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(tgt.Target, "old.txt"), []byte(fmt.Sprintf("old-%d", i)), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(tgt.Staging, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(tgt.Staging, "new.txt"), []byte(fmt.Sprintf("new-%d", i)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	j := &RestoreJournal{Format: RestoreJournalFormat, StartedAt: "2026-01-01T00:00:00Z", Targets: targets}
	if err := writeRestoreJournal(journalPath, j); err != nil {
		t.Fatal(err)
	}
	if err := promoteJournalTarget(journalPath, j, 0, &j.Targets[0], restoreHooks{}); err != nil {
		t.Fatalf("promote first: %v", err)
	}
	// 让第二个 target 的 pre-restore 路径被非空目录占用，模拟切换失败
	obstacle := filepath.Join(j.Targets[1].PreRestore, "obstacle")
	if err := os.MkdirAll(filepath.Dir(obstacle), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(obstacle, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := promoteJournalTarget(journalPath, j, 1, &j.Targets[1], restoreHooks{}); err == nil {
		t.Fatal("second promote should fail on occupied pre-restore path")
	}
	if err := rollbackRestoreJournal(j); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(j.Targets[0].Target, "old.txt")); err != nil || string(data) != "old-0" {
		t.Fatalf("first target old data not restored: %v %q", err, data)
	}
	if _, err := os.Stat(filepath.Join(j.Targets[0].Target, "new.txt")); !os.IsNotExist(err) {
		t.Fatalf("first target new data should be removed after rollback: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(j.Targets[1].Target, "old.txt")); err != nil || string(data) != "old-1" {
		t.Fatalf("second target old data changed: %v %q", err, data)
	}
	for _, tgt := range j.Targets {
		if _, err := os.Stat(tgt.Staging); !os.IsNotExist(err) {
			t.Fatalf("staging %s should be cleaned after rollback: %v", tgt.Staging, err)
		}
	}
}

func TestRollbackRestoreJournal_RemovesReadOnlyPromotedTarget(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	target := filepath.Join(base, "data")
	pre := filepath.Join(base, "data.pre-restore-x")
	roDir := filepath.Join(target, "ro")
	if err := os.MkdirAll(roDir, 0o755); err != nil {
		t.Fatal(err)
	}
	roFile := filepath.Join(roDir, "a.txt")
	if err := os.WriteFile(roFile, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(pre, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pre, "old.txt"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(roFile, 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(roDir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(roDir, 0o755)
		_ = os.Chmod(roFile, 0o600)
	})
	tgt := &JournalTarget{
		RootID: "storage", Target: target, Staging: filepath.Join(base, ".sproxy-restore-storage-x"),
		PreRestore: pre, TargetExisted: true, State: JournalStatePromoted,
	}
	if err := rollbackJournalTarget(tgt); err != nil {
		t.Fatalf("回滚应能清理只读新目标: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(target, "old.txt")); err != nil || string(data) != "old" {
		t.Fatalf("旧目标应恢复: %v %q", err, data)
	}
}

func TestApplyRestore_EmptyStorageRoot(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	oldRoot := filepath.Join(base, "old-empty")
	if err := os.MkdirAll(oldRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	archive := buildTestArchive(t, oldRoot, []byte("storage_root: "+oldRoot+"\n"))
	newRoot := filepath.Join(base, "new-empty")
	if _, err := ApplyRestore(context.Background(), archive, RestoreOptions{
		TargetMap:   map[string]string{"storage": newRoot},
		ConfigOut:   filepath.Join(base, "new.yaml"),
		JournalPath: filepath.Join(base, "j.json"),
	}); err != nil {
		t.Fatalf("empty root restore: %v", err)
	}
	fi, err := os.Stat(newRoot)
	if err != nil || !fi.IsDir() {
		t.Fatalf("空目标 root 应恢复为目录: %v %+v", err, fi)
	}
	entries, err := os.ReadDir(newRoot)
	if err != nil || len(entries) != 0 {
		t.Fatalf("空目标 root 应保持空: err=%v entries=%v", err, entries)
	}
}

func TestApplyRestore_CanceledContextRollsBack(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	oldRoot := filepath.Join(base, "old")
	if err := os.MkdirAll(filepath.Join(oldRoot, "alice", "user"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldRoot, "alice", "user", "a.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	archive := buildTestArchive(t, oldRoot, []byte("storage_root: "+oldRoot+"\n"))
	target := filepath.Join(base, "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "old.txt"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	journal := filepath.Join(base, "j.json")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ApplyRestore(ctx, archive, RestoreOptions{
		TargetMap:   map[string]string{"storage": target},
		ConfigOut:   filepath.Join(base, "new.yaml"),
		JournalPath: journal,
		Force:       true,
	}); err == nil {
		t.Fatal("已取消 ctx 应导致恢复失败")
	}
	if data, err := os.ReadFile(filepath.Join(target, "old.txt")); err != nil || string(data) != "old" {
		t.Fatalf("取消后旧目标应保持: %v %q", err, data)
	}
	if _, err := os.Stat(filepath.Join(target, "alice")); !os.IsNotExist(err) {
		t.Fatalf("取消后不应残留新恢复内容: %v", err)
	}
	if _, err := os.Stat(journal); !os.IsNotExist(err) {
		t.Fatalf("取消回滚后 journal 应清理: %v", err)
	}
	if list, _ := filepath.Glob(filepath.Join(base, ".sproxy-restore-*")); len(list) != 0 {
		t.Fatalf("取消回滚后 staging 应清理: %v", list)
	}
}

func TestRewriteRestoreConfig_LogPathAvoidsTargetRoot(t *testing.T) {
	t.Parallel()
	base := canonicalRootPath(t.TempDir())
	targetLogs := filepath.Join(base, "logs")
	plan := &RestorePlan{
		ConfigOut: filepath.Join(base, "sproxy.yaml"),
		Roots: []RestoreRoot{
			{RootID: "storage", Target: targetLogs},
		},
	}
	raw := []byte("storage_root: " + filepath.Join(base, "old") + "\nlogging:\n  file: " + filepath.Join(base, "old.log") + "\n")
	out, warnings, _, err := rewriteRestoreConfig(raw, plan, false)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(base, "logs-1", "old.log")
	if !strings.Contains(string(out), want) {
		t.Fatalf("日志重定位应避开 target root %q: %s", targetLogs, out)
	}
	if len(warnings) == 0 || !strings.Contains(strings.Join(warnings, "\n"), "logging.file") {
		t.Fatalf("应告警日志重定位: %v", warnings)
	}
}

func TestBuildPlanAndRestore_DynamicLocalUserVolumeRootOutsideStorage(t *testing.T) {
	t.Parallel()
	base := canonicalRootPath(t.TempDir())
	storage := filepath.Join(base, "storage")
	extRoot := filepath.Join(base, "external-local-vol")
	if err := os.MkdirAll(filepath.Join(storage, "alice", "meta", "volume"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(extRoot, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extRoot, "sub", "data.txt"), []byte("dynamic-local"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec, merr := json.Marshal(map[string]any{
		"name": "localv", "type": "local", "owner": "alice",
		"root": extRoot,
	})
	if merr != nil {
		t.Fatal(merr)
	}
	if werr := os.WriteFile(filepath.Join(storage, "alice", "meta", "volume", "localv.json"), rec, 0o600); werr != nil {
		t.Fatal(werr)
	}
	cfg := &config.Config{StorageRoot: storage, ConfigVersion: 1}
	plan, err := BuildPlan(cfg, ProfileFull)
	if err != nil {
		t.Fatal(err)
	}
	const wantID = "user:alice:localv"
	found := false
	for _, r := range plan.Roots {
		if r.ID == wantID {
			found = true
			if r.CoveredBy != "" || r.Kind != RootVolume {
				t.Fatalf("外部动态本地卷应为独立物理 root: %+v", r)
			}
		}
	}
	if !found {
		t.Fatalf("plan 未发现动态本地用户卷 root %s: %+v", wantID, plan.Roots)
	}
	archive := filepath.Join(base, "src.tar.gz")
	f, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	cfgData := []byte("storage_root: " + storage + "\nconfig_version: 1\n")
	if _, cErr := Create(context.Background(), plan, CreateOptions{
		ToolVersion: "test", ConfigVersion: 1, ConfigPath: "sproxy.yaml", ConfigData: cfgData,
		CreatedAt: time.Unix(1700000000, 0),
	}, f); cErr != nil {
		_ = f.Close()
		t.Fatalf("Create: %v", cErr)
	}
	if clErr := f.Close(); clErr != nil {
		t.Fatal(clErr)
	}
	newStorage := filepath.Join(base, "new-storage")
	newExt := filepath.Join(base, "new-external-local-vol")
	if _, aErr := ApplyRestore(context.Background(), archive, RestoreOptions{
		TargetMap:   map[string]string{"storage": newStorage, wantID: newExt},
		ConfigOut:   filepath.Join(base, "out.yaml"),
		JournalPath: filepath.Join(base, "journal.json"),
	}); aErr != nil {
		t.Fatalf("ApplyRestore: %v", aErr)
	}
	if data, dErr := os.ReadFile(filepath.Join(newExt, "sub", "data.txt")); dErr != nil || string(data) != "dynamic-local" {
		t.Fatalf("外部动态本地卷内容未恢复: %v %q", dErr, data)
	}
	rawRec, rErr := os.ReadFile(filepath.Join(newStorage, "alice", "meta", "volume", "localv.json"))
	if rErr != nil {
		t.Fatal(rErr)
	}
	var recOut struct {
		Root string `json:"root"`
	}
	if err := json.Unmarshal(rawRec, &recOut); err != nil {
		t.Fatal(err)
	}
	if filepath.Clean(recOut.Root) != filepath.Clean(newExt) {
		t.Fatalf("用户卷记录的 root 未随映射改写: got %q want %q", recOut.Root, newExt)
	}
}

func TestRecoverRestoreJournal_RestoresConfigAndMixedTargets(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	target := filepath.Join(base, "data")
	preTarget := target + ".pre-restore-a"
	stagingTarget := filepath.Join(base, ".sproxy-restore-storage-a")
	if err := os.MkdirAll(preTarget, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(preTarget, "old.txt"), []byte("old-data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "new.txt"), []byte("new-data"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgTarget := filepath.Join(base, "sproxy.yaml")
	cfgPre := cfgTarget + ".pre-restore-a"
	cfgStaging := filepath.Join(base, ".sproxy-restore-config-a")
	if err := os.WriteFile(cfgPre, []byte("old-config\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgTarget, []byte("new-config\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	journalPath := filepath.Join(base, ".sproxy-restore-journal.json")
	j := &RestoreJournal{
		Format: RestoreJournalFormat, StartedAt: "2026-01-01T00:00:00Z", ArchivePath: "a.tar.gz",
		Targets: []JournalTarget{{RootID: "storage", Target: target, Staging: stagingTarget, PreRestore: preTarget, TargetExisted: true, State: JournalStatePromoted}},
		Config:  &JournalFile{Target: cfgTarget, Staging: cfgStaging, PreRestore: cfgPre, Existed: true, State: JournalStatePromoted},
	}
	if err := writeRestoreJournal(journalPath, j); err != nil {
		t.Fatal(err)
	}
	if err := RecoverRestoreJournal(journalPath); err != nil {
		t.Fatalf("RecoverRestoreJournal: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(target, "old.txt")); err != nil || string(data) != "old-data" {
		t.Fatalf("旧目标应恢复: %v %q", err, data)
	}
	if got, err := os.ReadFile(cfgTarget); err != nil || string(got) != "old-config\n" {
		t.Fatalf("旧配置应恢复: %v %q", err, got)
	}
	if _, err := os.Stat(journalPath); !os.IsNotExist(err) {
		t.Fatalf("journal 应删除: %v", err)
	}
}

func TestRecoverRestoreJournal_ConfigStagedAndOldMoved(t *testing.T) {
	t.Parallel()
	t.Run("staged", func(t *testing.T) {
		t.Parallel()
		base := t.TempDir()
		cfgTarget := filepath.Join(base, "sproxy.yaml")
		cfgStaging := filepath.Join(base, ".sproxy-restore-config-s")
		if err := os.WriteFile(cfgTarget, []byte("old\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cfgStaging, []byte("new\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		journalPath := filepath.Join(base, ".sproxy-restore-journal.json")
		j := &RestoreJournal{Format: RestoreJournalFormat, Config: &JournalFile{
			Target: cfgTarget, Staging: cfgStaging, Existed: true, State: JournalStateStaged,
		}}
		if err := writeRestoreJournal(journalPath, j); err != nil {
			t.Fatal(err)
		}
		if err := RecoverRestoreJournal(journalPath); err != nil {
			t.Fatalf("RecoverRestoreJournal: %v", err)
		}
		if got, err := os.ReadFile(cfgTarget); err != nil || string(got) != "old\n" {
			t.Fatalf("staged 回滚不得改动旧配置: %v %q", err, got)
		}
		if _, err := os.Stat(cfgStaging); !os.IsNotExist(err) {
			t.Fatalf("config staging 应清理: %v", err)
		}
	})
	t.Run("old_moved", func(t *testing.T) {
		t.Parallel()
		base := t.TempDir()
		cfgTarget := filepath.Join(base, "sproxy.yaml")
		cfgPre := cfgTarget + ".pre-restore-o"
		cfgStaging := filepath.Join(base, ".sproxy-restore-config-o")
		if err := os.WriteFile(cfgPre, []byte("old\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cfgStaging, []byte("new\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		journalPath := filepath.Join(base, ".sproxy-restore-journal.json")
		j := &RestoreJournal{Format: RestoreJournalFormat, Config: &JournalFile{
			Target: cfgTarget, Staging: cfgStaging, PreRestore: cfgPre, Existed: true, State: JournalStateOldMoved,
		}}
		if err := writeRestoreJournal(journalPath, j); err != nil {
			t.Fatal(err)
		}
		if err := RecoverRestoreJournal(journalPath); err != nil {
			t.Fatalf("RecoverRestoreJournal: %v", err)
		}
		if got, err := os.ReadFile(cfgTarget); err != nil || string(got) != "old\n" {
			t.Fatalf("old_moved 应恢复旧配置: %v %q", err, got)
		}
		if _, err := os.Stat(cfgStaging); !os.IsNotExist(err) {
			t.Fatalf("config staging 应清理: %v", err)
		}
	})
}

func TestApplyRestore_CacheAwaitingUploadPreserved(t *testing.T) {
	t.Parallel()
	base := canonicalRootPath(t.TempDir())
	storage := filepath.Join(base, "storage")
	cacheDir := filepath.Join(base, "cache-disk")
	if err := os.MkdirAll(filepath.Join(storage, "meta", "cache"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(cacheDir, "entries"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cacheDir, "entries", "blob.bin"), []byte("cache-content"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := cache.OpenStore(filepath.Join(storage, "meta", "cache", "pool.json"))
	if err != nil {
		t.Fatal(err)
	}
	if putErr := store.Put(cache.Entry{
		Owner: "alice", Volume: "mydisk", Path: "alice/user/pending.txt",
		Size: 13, State: cache.StateAwaitingUpload, AccessAt: 1,
	}); putErr != nil {
		t.Fatal(putErr)
	}
	if flushErr := store.Flush(); flushErr != nil {
		t.Fatal(flushErr)
	}
	cfg := &config.Config{
		StorageRoot: storage, ConfigVersion: 1,
		CachePools: []config.CachePoolConfig{{
			Name: "pool", Storages: []config.CacheStorageConfig{{Path: cacheDir}},
		}},
	}
	plan, err := BuildPlan(cfg, ProfileFull)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.CachePending) != 1 || plan.CachePending[0].Count != 1 {
		t.Fatalf("源计划缓存待上传汇总不符: %+v", plan.CachePending)
	}
	cfgData := []byte("storage_root: " + storage + "\nconfig_version: 1\ncache_pools:\n  - name: pool\n    storages:\n      - path: " + cacheDir + "\n")
	archive := filepath.Join(base, "cache.tar.gz")
	f, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	if _, cErr := Create(context.Background(), plan, CreateOptions{
		ToolVersion: "test", ConfigVersion: 1, ConfigPath: "sproxy.yaml", ConfigData: cfgData,
		CreatedAt: time.Unix(1700000000, 0),
	}, f); cErr != nil {
		_ = f.Close()
		t.Fatalf("Create: %v", cErr)
	}
	if clErr := f.Close(); clErr != nil {
		t.Fatal(clErr)
	}
	newStorage := filepath.Join(base, "new-storage")
	newCache := filepath.Join(base, "new-cache-disk")
	cfgOut := filepath.Join(base, "new.yaml")
	if _, aErr := ApplyRestore(context.Background(), archive, RestoreOptions{
		TargetMap: map[string]string{
			"storage":      newStorage,
			"cache:pool:0": newCache,
		},
		ConfigOut:   cfgOut,
		JournalPath: filepath.Join(base, "journal.json"),
	}); aErr != nil {
		t.Fatalf("ApplyRestore: %v", aErr)
	}
	if data, rErr := os.ReadFile(filepath.Join(newCache, "entries", "blob.bin")); rErr != nil || string(data) != "cache-content" {
		t.Fatalf("缓存盘内容未恢复: %v %q", rErr, data)
	}
	restoredStore, err := cache.OpenStore(filepath.Join(newStorage, "meta", "cache", "pool.json"))
	if err != nil {
		t.Fatalf("读取恢复后缓存状态失败: %v", err)
	}
	entries := restoredStore.Snapshot()
	if len(entries) != 1 || entries[0].State != cache.StateAwaitingUpload || entries[0].Path != "alice/user/pending.txt" {
		t.Fatalf("恢复后 awaiting_upload 状态丢失: %+v", entries)
	}
	rawCfg, rErr := os.ReadFile(cfgOut)
	if rErr != nil || !strings.Contains(string(rawCfg), newCache) {
		t.Fatalf("恢复配置未改写 cache path: err=%v cfg=%s", rErr, rawCfg)
	}
	restoredCfg := &config.Config{
		StorageRoot: newStorage, ConfigVersion: 1,
		CachePools: []config.CachePoolConfig{{
			Name: "pool", Storages: []config.CacheStorageConfig{{Path: newCache}},
		}},
	}
	restoredPlan, err := BuildPlan(restoredCfg, ProfileFull)
	if err != nil {
		t.Fatal(err)
	}
	if len(restoredPlan.CachePending) != 1 || restoredPlan.CachePending[0].Count != 1 {
		t.Fatalf("恢复后重新计划应仍识别缓存待上传: %+v", restoredPlan.CachePending)
	}
}

func TestBuildPlan_MetaProfileWarnsDynamicExternalLocalVolume(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	storage := filepath.Join(base, "storage")
	extRoot := filepath.Join(base, "external-local-vol")
	if err := os.MkdirAll(filepath.Join(storage, "alice", "meta", "volume"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(extRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	rec, merr := json.Marshal(map[string]any{
		"name": "localv", "type": "local", "owner": "alice", "root": extRoot,
	})
	if merr != nil {
		t.Fatal(merr)
	}
	if werr := os.WriteFile(filepath.Join(storage, "alice", "meta", "volume", "localv.json"), rec, 0o600); werr != nil {
		t.Fatal(werr)
	}
	cfg := &config.Config{StorageRoot: storage, ConfigVersion: 1}
	plan, err := BuildPlan(cfg, ProfileMeta)
	if err != nil {
		t.Fatal(err)
	}
	foundRoot := false
	for _, r := range plan.Roots {
		if r.ID == "user:alice:localv" {
			foundRoot = true
		}
	}
	if foundRoot {
		t.Fatalf("meta profile 不应把外部数据 root 纳入归档 roots: %+v", plan.Roots)
	}
	joined := strings.Join(plan.Warnings, "\n")
	if !strings.Contains(joined, "user:alice:localv") || !strings.Contains(joined, "meta profile 不包含") {
		t.Fatalf("meta profile 应对未归档的外部动态卷 root 告警: %v", plan.Warnings)
	}
}

func TestBuildPlanAndRestore_TwoOwnersSameLocalVolumeName(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	storage := filepath.Join(base, "storage")
	type vol struct {
		owner string
		root  string
	}
	vols := []vol{
		{owner: "alice", root: filepath.Join(base, "alice-localv")},
		{owner: "bob", root: filepath.Join(base, "bob-localv")},
	}
	for _, v := range vols {
		if err := os.MkdirAll(filepath.Join(storage, v.owner, "meta", "volume"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(v.root, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(v.root, v.owner+".txt"), []byte(v.owner), 0o600); err != nil {
			t.Fatal(err)
		}
		rec, err := json.Marshal(map[string]any{"name": "localv", "type": "local", "owner": v.owner, "root": v.root})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(storage, v.owner, "meta", "volume", "localv.json"), rec, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := &config.Config{StorageRoot: storage, ConfigVersion: 1}
	plan, err := BuildPlan(cfg, ProfileFull)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, r := range plan.Roots {
		if strings.HasPrefix(r.ID, "user:") {
			seen[r.ID] = true
		}
	}
	if !seen["user:alice:localv"] || !seen["user:bob:localv"] {
		t.Fatalf("两个 owner 同名本地卷应生成不同 root ID: %v", seen)
	}
	archive := filepath.Join(base, "two-owners.tar.gz")
	f, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	cfgData := []byte("storage_root: " + storage + "\nconfig_version: 1\n")
	if _, cErr := Create(context.Background(), plan, CreateOptions{
		ToolVersion: "test", ConfigVersion: 1, ConfigPath: "sproxy.yaml", ConfigData: cfgData,
		CreatedAt: time.Unix(1700000000, 0),
	}, f); cErr != nil {
		_ = f.Close()
		t.Fatalf("Create: %v", cErr)
	}
	if clErr := f.Close(); clErr != nil {
		t.Fatal(clErr)
	}
	newStorage := filepath.Join(base, "new-storage")
	newAlice := filepath.Join(base, "new-alice")
	newBob := filepath.Join(base, "new-bob")
	if _, aErr := ApplyRestore(context.Background(), archive, RestoreOptions{
		TargetMap: map[string]string{
			"storage":           newStorage,
			"user:alice:localv": newAlice,
			"user:bob:localv":   newBob,
		},
		ConfigOut:   filepath.Join(base, "out.yaml"),
		JournalPath: filepath.Join(base, "journal.json"),
	}); aErr != nil {
		t.Fatalf("ApplyRestore: %v", aErr)
	}
	for _, tc := range []struct{ path, want string }{
		{filepath.Join(newAlice, "alice.txt"), "alice"},
		{filepath.Join(newBob, "bob.txt"), "bob"},
	} {
		data, rErr := os.ReadFile(tc.path)
		if rErr != nil || string(data) != tc.want {
			t.Fatalf("恢复卷文件不符 %s: %v %q", tc.path, rErr, data)
		}
	}
}

func TestBuildRestorePlan_ConfigProfileWarnsManualPaths(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	manifest := Manifest{Format: Format, Profile: ProfileConfig}
	plan, err := BuildRestorePlan(filepath.Join(base, "cfg.tar.gz"), manifest, RestoreOptions{
		JournalPath: filepath.Join(base, "journal.json"),
	})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(plan.Warnings, "\n")
	if !strings.Contains(joined, "config profile") || !strings.Contains(joined, "不会自动改写") {
		t.Fatalf("config profile 应提示路径需手工调整: %v", plan.Warnings)
	}
}

func TestCreateRestore_PreservesSpecialPermissionBits(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Unix special mode bits")
	}
	base := t.TempDir()
	oldRoot := filepath.Join(base, "old")
	stickyDir := filepath.Join(oldRoot, "alice", "user", "sticky")
	if err := os.MkdirAll(stickyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(stickyDir, 0o777|os.ModeSticky); err != nil {
		t.Skipf("chmod sticky unsupported: %v", err)
	}
	suid := filepath.Join(stickyDir, "helper.sh")
	if err := os.WriteFile(suid, []byte("#!/bin/sh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(suid, 0o750|os.ModeSetuid); err != nil {
		t.Skipf("chmod setuid unsupported: %v", err)
	}
	archive := buildTestArchive(t, oldRoot, []byte("storage_root: "+oldRoot+"\n"))
	f, err := os.Open(archive)
	if err != nil {
		t.Fatal(err)
	}
	manifest, _, verr := VerifyArchive(f)
	_ = f.Close()
	if verr != nil {
		t.Fatalf("VerifyArchive: %v", verr)
	}
	foundFile, foundDir := false, false
	for _, e := range manifest.Entries {
		switch e.Path {
		case "alice/user/sticky/helper.sh":
			foundFile = true
			if e.Mode&0o4000 == 0 {
				t.Fatalf("manifest 未记录 setuid 位: mode=%o", e.Mode)
			}
		case "alice/user/sticky":
			foundDir = true
			if e.Mode&0o1000 == 0 {
				t.Fatalf("manifest 未记录 sticky 位: mode=%o", e.Mode)
			}
		}
	}
	if !foundFile || !foundDir {
		t.Fatalf("manifest 缺少特殊权限条目: %v", manifest.Entries)
	}
	newRoot := filepath.Join(base, "new")
	if _, rerr := ApplyRestore(context.Background(), archive, RestoreOptions{
		TargetMap:   map[string]string{"storage": newRoot},
		ConfigOut:   filepath.Join(base, "out.yaml"),
		JournalPath: filepath.Join(base, "journal.json"),
	}); rerr != nil {
		t.Fatalf("ApplyRestore: %v", rerr)
	}
	fi, err := os.Stat(filepath.Join(newRoot, "alice", "user", "sticky", "helper.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&os.ModeSetuid == 0 || fi.Mode().Perm() != 0o750 {
		t.Fatalf("文件 setuid/权限未保留: mode=%v", fi.Mode())
	}
	di, err := os.Stat(filepath.Join(newRoot, "alice", "user", "sticky"))
	if err != nil {
		t.Fatal(err)
	}
	if di.Mode()&os.ModeSticky == 0 || di.Mode().Perm() != 0o777 {
		t.Fatalf("目录 sticky/权限未保留: mode=%v", di.Mode())
	}
}

func TestCompareEntries_LegacyModeCompatibility(t *testing.T) {
	t.Parallel()
	base := Entry{Root: "storage", Path: "a.txt", Type: "file", Size: 1, SHA256: "x", Mode: 0o644}
	legacyTar := base
	legacyTar.Mode = 0o4644
	if err := compareEntries(base, legacyTar); err != nil {
		t.Fatalf("旧归档 manifest 无特殊位、tar 带特殊位应兼容: %v", err)
	}
	withSpecial := base
	withSpecial.Mode = 0o4644
	if err := compareEntries(withSpecial, base); err == nil {
		t.Fatal("manifest 声明特殊位但实际缺失应报错")
	}
}

func TestApplyRestore_UnicodeAndLongPath(t *testing.T) {
	t.Parallel()
	base := canonicalRootPath(t.TempDir())
	oldRoot := filepath.Join(base, "old")
	unicodeDir := filepath.Join(oldRoot, "alice", "user")
	if err := os.MkdirAll(unicodeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	unicodeName := "中文 文件-üñîçødé.txt"
	if err := os.WriteFile(filepath.Join(unicodeDir, unicodeName), []byte("unicode"), 0o600); err != nil {
		t.Fatal(err)
	}
	longRel := filepath.Join("alice", "user")
	for i := range 8 {
		longRel = filepath.Join(longRel, fmt.Sprintf("segment-%02d-abcdefghijklmnopqrstuvwx", i))
	}
	if err := os.MkdirAll(filepath.Join(oldRoot, longRel), 0o755); err != nil {
		t.Fatalf("create long path: %v", err)
	}
	longFile := filepath.Join(oldRoot, longRel, "deep.txt")
	if err := os.WriteFile(longFile, []byte("deep"), 0o600); err != nil {
		t.Fatalf("write long path: %v", err)
	}
	archive := buildTestArchive(t, oldRoot, []byte("storage_root: "+oldRoot+"\n"))
	newRoot := filepath.Join(base, "new")
	if _, err := ApplyRestore(context.Background(), archive, RestoreOptions{
		TargetMap:   map[string]string{"storage": newRoot},
		ConfigOut:   filepath.Join(base, "out.yaml"),
		JournalPath: filepath.Join(base, "journal.json"),
	}); err != nil {
		t.Fatalf("ApplyRestore: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(newRoot, "alice", "user", unicodeName)); err != nil || string(data) != "unicode" {
		t.Fatalf("Unicode 文件名恢复失败: %v %q", err, data)
	}
	if data, err := os.ReadFile(filepath.Join(newRoot, longRel, "deep.txt")); err != nil || string(data) != "deep" {
		t.Fatalf("长路径恢复失败: %v %q", err, data)
	}
}

func TestApplyRestore_FailedRestoreCleansCreatedParents(t *testing.T) {
	t.Parallel()
	base := canonicalRootPath(t.TempDir())
	oldRoot := filepath.Join(base, "old")
	if err := os.MkdirAll(filepath.Join(oldRoot, "alice", "user"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldRoot, "alice", "user", "a.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	archive := buildTestArchive(t, oldRoot, []byte("config_version: 99\nstorage_root: "+oldRoot+"\n"))
	newParent := filepath.Join(base, "new-parent", "nested")
	target := filepath.Join(newParent, "storage")
	cfgParent := filepath.Join(base, "new-cfg-parent", "nested")
	cfgOut := filepath.Join(cfgParent, "out.yaml")
	if _, err := ApplyRestore(context.Background(), archive, RestoreOptions{
		TargetMap:   map[string]string{"storage": target},
		ConfigOut:   cfgOut,
		JournalPath: filepath.Join(base, "journal.json"),
	}); err == nil {
		t.Fatal("未来 config_version 应导致恢复失败")
	}
	for _, p := range []string{newParent, cfgParent} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("失败恢复应清理新建的空父目录 %s: %v", p, err)
		}
	}
}

func TestRecoverRestoreJournal_CleansCreatedDirsAndRejectsForeign(t *testing.T) {
	t.Parallel()
	t.Run("cleans_created_dirs", func(t *testing.T) {
		t.Parallel()
		base := canonicalRootPath(t.TempDir())
		created := filepath.Join(base, "new-parent", "nested")
		target := filepath.Join(created, "storage")
		if err := os.MkdirAll(created, 0o755); err != nil {
			t.Fatal(err)
		}
		staging := filepath.Join(created, ".sproxy-restore-storage-x")
		if err := os.Mkdir(staging, 0o755); err != nil {
			t.Fatal(err)
		}
		journalPath := filepath.Join(base, "journal.json")
		j := &RestoreJournal{
			Format: RestoreJournalFormat, StartedAt: "2026-01-01T00:00:00Z", ArchivePath: "a.tar.gz",
			Targets: []JournalTarget{{
				RootID: "storage", Target: target, Staging: staging, State: JournalStateStaged,
			}},
			CreatedDirs: []string{filepath.Join(base, "new-parent"), created},
		}
		if err := writeRestoreJournal(journalPath, j); err != nil {
			t.Fatal(err)
		}
		if err := RecoverRestoreJournal(journalPath); err != nil {
			t.Fatalf("RecoverRestoreJournal: %v", err)
		}
		if _, err := os.Stat(filepath.Join(base, "new-parent")); !os.IsNotExist(err) {
			t.Fatalf("recover 应清理新建空父目录: %v", err)
		}
	})
	t.Run("foreign_created_dir_rejected", func(t *testing.T) {
		t.Parallel()
		base := canonicalRootPath(t.TempDir())
		target := filepath.Join(base, "data")
		journalPath := filepath.Join(base, "journal.json")
		j := &RestoreJournal{
			Format: RestoreJournalFormat, StartedAt: "2026-01-01T00:00:00Z", ArchivePath: "a.tar.gz",
			Targets: []JournalTarget{{
				RootID: "storage", Target: target, Staging: filepath.Join(base, ".sproxy-restore-storage-x"), State: JournalStateStaged,
			}},
			CreatedDirs: []string{filepath.Join(base, "unrelated-empty")},
		}
		if err := writeRestoreJournal(journalPath, j); err != nil {
			t.Fatal(err)
		}
		if err := RecoverRestoreJournal(journalPath); err == nil ||
			!strings.Contains(err.Error(), "created_dirs") {
			t.Fatalf("非目标祖先的 created_dirs 应拒绝, got %v", err)
		}
	})
}

func TestApplyRestore_RejectsUnwritableTargetParent(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits")
	}
	base := canonicalRootPath(t.TempDir())
	oldRoot := filepath.Join(base, "old")
	if err := os.MkdirAll(filepath.Join(oldRoot, "alice", "user"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldRoot, "alice", "user", "a.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	archive := buildTestArchive(t, oldRoot, []byte("storage_root: "+oldRoot+"\n"))
	lockedParent := filepath.Join(base, "locked-parent")
	if err := os.MkdirAll(lockedParent, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(lockedParent, 0o555); err != nil {
		t.Skipf("chmod unsupported: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(lockedParent, 0o755) })
	journal := filepath.Join(base, "journal.json")
	if _, err := ApplyRestore(context.Background(), archive, RestoreOptions{
		TargetMap:   map[string]string{"storage": filepath.Join(lockedParent, "target")},
		ConfigOut:   filepath.Join(base, "out.yaml"),
		JournalPath: journal,
	}); err == nil {
		t.Fatal("不可写父目录应导致 staging 创建失败")
	}
	if _, err := os.Stat(journal); !os.IsNotExist(err) {
		t.Fatalf("staging 创建失败不应遗留 journal: %v", err)
	}
}

func TestApplyRestore_RewritesRelativePathsUsingManifestWorkDir(t *testing.T) {
	t.Parallel()
	base := canonicalRootPath(t.TempDir())
	oldRoot := filepath.Join(base, "storage")
	oldVol := filepath.Join(base, "volumes", "v1")
	if err := os.MkdirAll(filepath.Join(oldRoot, "alice", "user"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldRoot, "alice", "user", "a.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(oldVol, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldVol, "v.txt"), []byte("vol"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		StorageRoot: oldRoot, ConfigVersion: 1,
		Volumes: []config.VolumeConfig{{Name: "v1", Type: "local", Root: oldVol}},
	}
	plan, err := BuildPlan(cfg, ProfileFull)
	if err != nil {
		t.Fatal(err)
	}
	cfgData := []byte("storage_root: storage\nvolumes:\n- name: v1\n  type: local\n  root: volumes/v1\n")
	archive := filepath.Join(base, "rel.tar.gz")
	f, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	if _, cErr := Create(context.Background(), plan, CreateOptions{
		ToolVersion: "test", WorkDir: base, ConfigVersion: 1, ConfigPath: "sproxy.yaml", ConfigData: cfgData,
		CreatedAt: time.Unix(1700000000, 0),
	}, f); cErr != nil {
		_ = f.Close()
		t.Fatalf("Create: %v", cErr)
	}
	if clErr := f.Close(); clErr != nil {
		t.Fatal(clErr)
	}
	newRoot := filepath.Join(base, "new-storage")
	newVol := filepath.Join(base, "new-vol")
	cfgOut := filepath.Join(base, "new.yaml")
	if _, aErr := ApplyRestore(context.Background(), archive, RestoreOptions{
		TargetMap:   map[string]string{"storage": newRoot, "volume:v1": newVol},
		ConfigOut:   cfgOut,
		JournalPath: filepath.Join(base, "journal.json"),
	}); aErr != nil {
		t.Fatalf("ApplyRestore: %v", aErr)
	}
	rawCfg, err := os.ReadFile(cfgOut)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawCfg), newVol) || strings.Contains(string(rawCfg), "volumes/v1") {
		t.Fatalf("相对卷路径应按 manifest.work_dir 解析并改写: %s", rawCfg)
	}
	if data, err := os.ReadFile(filepath.Join(newVol, "v.txt")); err != nil || string(data) != "vol" {
		t.Fatalf("卷内容未恢复: %v %q", err, data)
	}
}

func TestApplyRestore_ChecksArchiveSHA256AtApply(t *testing.T) {
	t.Parallel()
	base := canonicalRootPath(t.TempDir())
	oldRoot := filepath.Join(base, "old")
	if err := os.MkdirAll(filepath.Join(oldRoot, "alice", "user"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldRoot, "alice", "user", "a.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	archive := buildTestArchive(t, oldRoot, []byte("storage_root: "+oldRoot+"\n"))
	target := filepath.Join(base, "target")
	cfgOut := filepath.Join(base, "out.yaml")
	journal := filepath.Join(base, "journal.json")
	if _, err := ApplyRestore(context.Background(), archive, RestoreOptions{
		TargetMap:     map[string]string{"storage": target},
		ConfigOut:     cfgOut,
		JournalPath:   journal,
		ArchiveSHA256: strings.Repeat("0", 64),
	}); err == nil || !strings.Contains(err.Error(), "归档 sha256 不匹配") {
		t.Fatalf("ApplyRestore 应校验调用方提供的归档摘要, got %v", err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("摘要不匹配不得触碰目标: %v", err)
	}
	if _, err := os.Stat(journal); !os.IsNotExist(err) {
		t.Fatalf("摘要不匹配不应遗留 journal: %v", err)
	}
	sum, err := SHA256File(archive)
	if err != nil {
		t.Fatal(err)
	}
	rep, err := ApplyRestore(context.Background(), archive, RestoreOptions{
		TargetMap:     map[string]string{"storage": target},
		ConfigOut:     cfgOut,
		JournalPath:   journal,
		ArchiveSHA256: sum,
	})
	if err != nil {
		t.Fatalf("正确摘要应恢复成功: %v", err)
	}
	if rep.ArchiveSHA256 != sum {
		t.Fatalf("report.ArchiveSHA256=%q want %q", rep.ArchiveSHA256, sum)
	}
}

func TestRecoverRestoreJournal_RejectsSymlinkAndWidePermissions(t *testing.T) {
	t.Parallel()
	base := canonicalRootPath(t.TempDir())
	journalPath := filepath.Join(base, "journal.json")
	j := &RestoreJournal{Format: RestoreJournalFormat, StartedAt: "2026-01-01T00:00:00Z", ArchivePath: "a.tar.gz"}
	if err := writeRestoreJournal(journalPath, j); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(journalPath, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := RecoverRestoreJournal(journalPath); err == nil || !strings.Contains(err.Error(), "权限过宽") {
			t.Fatalf("宽权限 journal 应拒绝, got %v", err)
		}
		if err := os.Chmod(journalPath, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(base, "journal-link.json")
	if err := os.Symlink(journalPath, link); err == nil {
		if err := RecoverRestoreJournal(link); err == nil || !strings.Contains(err.Error(), "普通文件") {
			t.Fatalf("符号链接 journal 应拒绝, got %v", err)
		}
	}
}

func TestApplyRestore_ExternalStateSnapshotRoundTrip(t *testing.T) {
	t.Parallel()
	base := canonicalRootPath(t.TempDir())
	root := filepath.Join(base, "storage")
	snapshot := filepath.Join(base, "snapshot")
	if err := os.MkdirAll(filepath.Join(root, "alice", "user"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "alice", "user", "a.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(snapshot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(snapshot, "dump.json"), []byte("{\"ok\":true}"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		StorageRoot: root, ConfigVersion: 1,
		StateStore: config.StateStoreConfig{Type: "mongo"},
	}
	plan, err := BuildPlanWithOptions(cfg, ProfileFull, PlanOptions{ExternalStateSnapshot: snapshot})
	if err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(base, "snap.tar.gz")
	f, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	cfgData := []byte("storage_root: " + root + "\nconfig_version: 1\nstate_store:\n  type: mongo\n  mongo:\n    uri: mongodb://127.0.0.1:27017\n")
	if _, cErr := Create(context.Background(), plan, CreateOptions{
		ToolVersion: "test", ConfigVersion: 1, ConfigPath: "sproxy.yaml", ConfigData: cfgData,
		CreatedAt: time.Unix(1700000000, 0), AcceptExternalState: true,
	}, f); cErr != nil {
		_ = f.Close()
		t.Fatalf("Create: %v", cErr)
	}
	if clErr := f.Close(); clErr != nil {
		t.Fatal(clErr)
	}
	newRoot := filepath.Join(base, "new-storage")
	newSnap := filepath.Join(base, "new-snapshot")
	cfgOut := filepath.Join(base, "new.yaml")
	if _, aErr := ApplyRestore(context.Background(), archive, RestoreOptions{
		TargetMap: map[string]string{
			"storage":                 newRoot,
			"external_state_snapshot": newSnap,
		},
		ConfigOut:   cfgOut,
		JournalPath: filepath.Join(base, "journal.json"),
	}); aErr != nil {
		t.Fatalf("ApplyRestore: %v", aErr)
	}
	if data, rErr := os.ReadFile(filepath.Join(newSnap, "dump.json")); rErr != nil || string(data) != "{\"ok\":true}" {
		t.Fatalf("外部状态快照未恢复: %v %q", rErr, data)
	}
}

func TestRecoverRestoreJournal_RejectsOversizedAndTooManyEntries(t *testing.T) {
	t.Parallel()
	base := canonicalRootPath(t.TempDir())
	t.Run("oversized", func(t *testing.T) {
		t.Parallel()
		p := filepath.Join(base, "big-journal.json")
		if err := os.WriteFile(p, bytes.Repeat([]byte(" "), maxRestoreJournalBytes+1), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := RecoverRestoreJournal(p); err == nil || !strings.Contains(err.Error(), "过大") {
			t.Fatalf("超大 journal 应拒绝, got %v", err)
		}
	})
	t.Run("too_many_targets", func(t *testing.T) {
		t.Parallel()
		p := filepath.Join(base, "many-targets.json")
		j := &RestoreJournal{Format: RestoreJournalFormat, Targets: make([]JournalTarget, maxRestoreJournalTargets+1)}
		if err := writeRestoreJournal(p, j); err != nil {
			t.Fatal(err)
		}
		if err := RecoverRestoreJournal(p); err == nil || !strings.Contains(err.Error(), "目标数量过多") {
			t.Fatalf("超多 target journal 应拒绝, got %v", err)
		}
	})
	t.Run("too_many_created_dirs", func(t *testing.T) {
		t.Parallel()
		p := filepath.Join(base, "many-dirs.json")
		dirs := make([]string, maxRestoreJournalCreatedDirs+1)
		for i := range dirs {
			dirs[i] = filepath.Join(base, ".sproxy-restore-x", fmt.Sprintf("d%d", i))
		}
		j := &RestoreJournal{Format: RestoreJournalFormat, CreatedDirs: dirs}
		if err := writeRestoreJournal(p, j); err != nil {
			t.Fatal(err)
		}
		if err := RecoverRestoreJournal(p); err == nil || !strings.Contains(err.Error(), "created_dirs 数量过多") {
			t.Fatalf("超多 created_dirs journal 应拒绝, got %v", err)
		}
	})
}

func TestBuildRestorePlan_WarnsExistingPreRestoreBackups(t *testing.T) {
	t.Parallel()
	base := canonicalRootPath(t.TempDir())
	target := filepath.Join(base, "data")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"data.pre-restore-old1", "data.pre-restore-old2"} {
		if err := os.WriteFile(filepath.Join(base, name), []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	manifest := Manifest{
		Format: Format, Profile: ProfileFull,
		Roots: []RootSpec{{ID: "storage", Kind: RootStorage, OriginalPath: filepath.Join(base, "old"), LayoutVer: "2", Exists: true}},
	}
	plan, err := BuildRestorePlan(filepath.Join(base, "a.tar.gz"), manifest, RestoreOptions{
		TargetMap:   map[string]string{"storage": target},
		JournalPath: filepath.Join(base, "journal.json"),
		Force:       true,
	})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(plan.Warnings, "\n")
	if !strings.Contains(joined, "2 份历史 .pre-restore-* 备份") {
		t.Fatalf("应提示历史 pre-restore 备份: %v", plan.Warnings)
	}
}

func TestRewriteYAMLExternalValues_NestedMapAndSequence(t *testing.T) {
	t.Parallel()
	oldPath := filepath.Join(t.TempDir(), "cert.pem")
	if err := os.WriteFile(oldPath, []byte("CERT"), 0o600); err != nil {
		t.Fatal(err)
	}
	targetRoot := t.TempDir()
	target := filepath.Join(targetRoot, "files", "0001")
	var doc yaml.Node
	raw := strings.Join([]string{"top: " + oldPath, "nested:", "  inner: " + oldPath, "list:", "  - " + oldPath, "  - name: other", ""}, "\n")
	if err := yaml.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatal(err)
	}
	plan := &RestorePlan{
		Roots: []RestoreRoot{{RootID: ExternalFilesRootID, Target: targetRoot}},
	}
	rewriteYAMLExternalValues(doc.Content[0], plan, map[string]string{
		canonicalRootPath(oldPath): target,
	})
	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	if err := enc.Encode(&doc); err != nil {
		t.Fatal(err)
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if strings.Count(got, target) != 3 {
		t.Fatalf("嵌套 map/sequence 中 3 处路径应全部改写: %s", got)
	}
	if strings.Contains(got, oldPath) {
		t.Fatalf("仍残留旧路径: %s", got)
	}
}

func TestApplyRestore_TargetBaseAutoMapsRoots(t *testing.T) {
	t.Parallel()
	base := canonicalRootPath(t.TempDir())
	oldStorage := filepath.Join(base, "old-storage")
	oldVol := filepath.Join(base, "old-vol")
	oldCache := filepath.Join(base, "old-cache")
	mustMkdir(t, filepath.Join(oldStorage, "alice", "user"))
	mustWrite(t, filepath.Join(oldStorage, "alice", "user", "s.txt"), []byte("storage-data"))
	mustMkdir(t, oldVol)
	mustWrite(t, filepath.Join(oldVol, "v.txt"), []byte("vol-data"))
	mustMkdir(t, oldCache)
	mustWrite(t, filepath.Join(oldCache, "c.bin"), []byte("cache-data"))
	cfg := &config.Config{
		StorageRoot: oldStorage, ConfigVersion: 1,
		Volumes:    []config.VolumeConfig{{Name: "v1", Type: "local", Root: oldVol}},
		CachePools: []config.CachePoolConfig{{Name: "pool", Storages: []config.CacheStorageConfig{{Path: oldCache}}}},
	}
	plan, err := BuildPlan(cfg, ProfileFull)
	if err != nil {
		t.Fatal(err)
	}
	cfgData := strings.Join([]string{
		"config_version: 1",
		"storage_root: " + oldStorage,
		"volumes:",
		"  - name: v1",
		"    type: local",
		"    root: " + oldVol,
		"cache_pools:",
		"  - name: pool",
		"    storages:",
		"      - path: " + oldCache,
		"",
	}, "\n")
	archive := filepath.Join(base, "target-base.tar.gz")
	f, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	if _, createErr := Create(context.Background(), plan, CreateOptions{
		ToolVersion: "test", ConfigVersion: 1, ConfigPath: "sproxy.yaml", ConfigData: []byte(cfgData),
		CreatedAt: time.Unix(1700000000, 0),
	}, f); createErr != nil {
		_ = f.Close()
		t.Fatal(createErr)
	}
	if closeErr := f.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	newBase := filepath.Join(base, "new-base")
	cfgOut := filepath.Join(base, "new-sproxy.yaml")
	if _, applyErr := ApplyRestore(context.Background(), archive, RestoreOptions{
		TargetBase:  newBase,
		ConfigOut:   cfgOut,
		JournalPath: filepath.Join(base, "journal.json"),
	}); applyErr != nil {
		t.Fatalf("ApplyRestore target-base: %v", applyErr)
	}
	if data, readErr := os.ReadFile(filepath.Join(newBase, "data", "alice", "user", "s.txt")); readErr != nil || string(data) != "storage-data" {
		t.Fatalf("storage auto target 不符: %v %q", readErr, data)
	}
	if data, readErr := os.ReadFile(filepath.Join(newBase, "volumes", "v1", "v.txt")); readErr != nil || string(data) != "vol-data" {
		t.Fatalf("volume auto target 不符: %v %q", readErr, data)
	}
	if data, readErr := os.ReadFile(filepath.Join(newBase, "cache", "pool-0", "c.bin")); readErr != nil || string(data) != "cache-data" {
		t.Fatalf("cache auto target 不符: %v %q", readErr, data)
	}
	raw, err := os.ReadFile(cfgOut)
	if err != nil {
		t.Fatal(err)
	}
	txt := string(raw)
	for _, want := range []string{
		filepath.Join(newBase, "data"),
		filepath.Join(newBase, "volumes", "v1"),
		filepath.Join(newBase, "cache", "pool-0"),
	} {
		if !strings.Contains(txt, want) {
			t.Fatalf("恢复配置缺少自动目标 %q:\n%s", want, txt)
		}
	}
	// 显式 TargetMap 优先于 TargetBase
	overrideBase := filepath.Join(base, "override")
	customStorage := filepath.Join(base, "custom-storage")
	_, overrideErr := ApplyRestore(context.Background(), archive, RestoreOptions{
		TargetBase:  overrideBase,
		TargetMap:   map[string]string{"storage": customStorage},
		ConfigOut:   filepath.Join(base, "override.yaml"),
		JournalPath: filepath.Join(base, "journal2.json"),
	})
	if overrideErr != nil {
		t.Fatalf("ApplyRestore override: %v", overrideErr)
	}
	if _, err := os.Stat(filepath.Join(customStorage, "alice", "user", "s.txt")); err != nil {
		t.Fatalf("显式 TargetMap 未覆盖 storage: %v", err)
	}
	if _, err := os.Stat(filepath.Join(overrideBase, "volumes", "v1", "v.txt")); err != nil {
		t.Fatalf("未显式映射的 volume 应落 TargetBase: %v", err)
	}
	// TargetBase 必须是绝对路径
	manifest := Manifest{Format: Format, Profile: ProfileFull, Roots: []RootSpec{{ID: "storage", Kind: RootStorage, OriginalPath: oldStorage, Exists: true}}}
	if _, err := resolvePhysicalTargets(manifest, RestoreOptions{TargetBase: "relative/base"}, runtime.GOOS); err == nil {
		t.Fatal("相对 TargetBase 应拒绝")
	}
}
