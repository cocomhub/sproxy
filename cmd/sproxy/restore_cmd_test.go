// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/server/databackup"
)

func TestRestoreCLI_PlanApplyAndConfigRewrite(t *testing.T) {
	t.Parallel()
	root, cfgPath := writeBackupFixture(t)
	archive := filepath.Join(filepath.Dir(root), "b.tar.gz")
	var out bytes.Buffer
	if err := runBackupCreate(context.Background(), cfgPath, backupCreateOptions{
		Output: archive, Offline: true, AllowPlaintext: true,
	}, &out); err != nil {
		t.Fatalf("create: %v", err)
	}
	newRoot := filepath.Join(filepath.Dir(root), "restored")
	cfgOut := filepath.Join(filepath.Dir(root), "restored.yaml")
	journal := filepath.Join(filepath.Dir(root), "restore.json")
	targets := []string{"storage=" + newRoot}
	// plan 不触碰目标
	if err := runRestorePlan(restorePlanOptions{
		Archive: archive, TargetMap: targets, ConfigOut: cfgOut, Journal: journal,
	}, &out); err != nil {
		t.Fatalf("restore plan: %v", err)
	}
	if _, err := os.Stat(newRoot); !os.IsNotExist(err) {
		t.Fatalf("plan 不应创建目标: %v", err)
	}
	// 缺 --offline 拒绝
	if err := runRestoreApply(context.Background(), restoreApplyOptions{
		Archive: archive, TargetMap: targets, ConfigOut: cfgOut, Journal: journal,
	}, &out); err == nil {
		t.Fatal("缺 --offline 应拒绝")
	}
	if err := runRestoreApply(context.Background(), restoreApplyOptions{
		Archive: archive, TargetMap: targets, ConfigOut: cfgOut, Journal: journal, Offline: true,
	}, &out); err != nil {
		t.Fatalf("restore apply: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(newRoot, "alice", "user", "a.txt")); err != nil || string(data) != "backup-content" {
		t.Fatalf("恢复内容不符: %v %q", err, data)
	}
	cfgData, err := os.ReadFile(cfgOut)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(cfgData), newRoot) || strings.Contains(string(cfgData), root) {
		t.Fatalf("恢复配置未重写路径: %s", cfgData)
	}
	if _, err := os.Stat(journal); !os.IsNotExist(err) {
		t.Fatalf("成功后 journal 应删除: %v", err)
	}
}

func TestRestoreCLI_RejectsRunningTarget(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	root := filepath.Join(base, "src")
	if err := os.MkdirAll(filepath.Join(root, "alice", "user"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "alice", "user", "a.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(base, "sproxy.yaml")
	if err := os.WriteFile(cfgPath, []byte("storage_root: "+root+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(base, "b.tar.gz")
	var out bytes.Buffer
	if err := runBackupCreate(context.Background(), cfgPath, backupCreateOptions{
		Output: archive, Offline: true, AllowPlaintext: true,
	}, &out); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(base, "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	lock, err := acquireServerProcessLock(target)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	manifest, _, err := databackup.VerifyArchiveFile(archive, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	plan, err := databackup.BuildRestorePlan(archive, manifest, databackup.RestoreOptions{
		TargetMap:   map[string]string{"storage": target},
		ConfigOut:   filepath.Join(base, "cfg.yaml"),
		JournalPath: filepath.Join(base, "j.json"), Force: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := checkRestoreStorageNotRunning(plan); err == nil || !strings.Contains(err.Error(), "占用") {
		t.Fatalf("目标有服务持锁应拒绝，got %v", err)
	}
}

func TestBackupRestoreCLI_EncryptedArchiveRoundTrip(t *testing.T) {
	t.Parallel()
	root, cfgPath := writeBackupFixture(t)
	base := filepath.Dir(root)
	keyPath := filepath.Join(base, "archive.key")
	if err := os.WriteFile(keyPath, bytes.Repeat([]byte{0x5a}, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(base, "encrypted.sproxy.tar.gz")
	var out bytes.Buffer
	if err := runBackupCreate(context.Background(), cfgPath, backupCreateOptions{
		Output: archive, Offline: true, EncryptKeyFile: keyPath,
	}, &out); err != nil {
		t.Fatalf("encrypted create: %v", err)
	}
	if err := runBackupVerify(backupVerifyOptions{Archive: archive}, &out); err == nil {
		t.Fatal("无密钥校验加密归档应拒绝")
	}
	if err := runBackupVerify(backupVerifyOptions{Archive: archive, EncryptKeyFile: keyPath}, &out); err != nil {
		t.Fatalf("加密归档 verify: %v", err)
	}
	newRoot := filepath.Join(base, "restored")
	cfgOut := filepath.Join(base, "restored.yaml")
	journal := filepath.Join(base, "restore.json")
	if err := runRestoreApply(context.Background(), restoreApplyOptions{
		Archive: archive, TargetMap: []string{"storage=" + newRoot},
		ConfigOut: cfgOut, Journal: journal, Offline: true, EncryptKeyFile: keyPath,
	}, &out); err != nil {
		t.Fatalf("encrypted restore: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(newRoot, "alice", "user", "a.txt")); err != nil || string(data) != "backup-content" {
		t.Fatalf("恢复内容不符: %v %q", err, data)
	}
	wrongKey := filepath.Join(base, "wrong.key")
	if err := os.WriteFile(wrongKey, bytes.Repeat([]byte{0x6b}, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runRestorePlan(restorePlanOptions{
		Archive: archive, TargetMap: []string{"storage=" + filepath.Join(base, "x")},
		ConfigOut: filepath.Join(base, "x.yaml"), Journal: filepath.Join(base, "x.json"),
		EncryptKeyFile: wrongKey,
	}, &out); err == nil {
		t.Fatal("错误密钥应拒绝")
	}
}

func TestRestoreCLI_StoppedTargetCheckDoesNotCreateLockArtifacts(t *testing.T) {
	t.Parallel()
	target := filepath.Join(t.TempDir(), "existing")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	plan := &databackup.RestorePlan{Roots: []databackup.RestoreRoot{{RootID: "storage", Target: target}}}
	if err := checkRestoreStorageNotRunning(plan); err != nil {
		t.Fatalf("无锁目标应视为未运行: %v", err)
	}
	if _, err := os.Stat(filepath.Join(target, ".__locks")); !os.IsNotExist(err) {
		t.Fatalf("检查停止状态不应在被覆盖目标内创建锁目录/文件: %v", err)
	}
}

func TestRestoreCLI_ChecksAllPhysicalTargetsForRunningService(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	storageTarget := filepath.Join(base, "storage")
	stateTarget := filepath.Join(base, "state-store")
	for _, d := range []string{storageTarget, stateTarget} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	lock, err := acquireServerProcessLock(stateTarget)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	plan := &databackup.RestorePlan{Roots: []databackup.RestoreRoot{
		{RootID: "storage", Target: storageTarget},
		{RootID: "state_store", Target: stateTarget},
	}}
	if err := checkRestoreStorageNotRunning(plan); err == nil || !strings.Contains(err.Error(), "占用") {
		t.Fatalf("任意物理目标被占用都应拒绝，got %v", err)
	}
}

func TestRestoreApply_PinnedDigestRejectsArchiveAndSidecarSwap(t *testing.T) {
	t.Parallel()
	root, cfgPath := writeBackupFixture(t)
	base := filepath.Dir(root)
	archive := filepath.Join(base, "first.tar.gz")
	var out bytes.Buffer
	if err := runBackupCreate(context.Background(), cfgPath, backupCreateOptions{
		Output: archive, Offline: true, AllowPlaintext: true,
	}, &out); err != nil {
		t.Fatalf("create first: %v", err)
	}
	target := filepath.Join(base, "target")
	cfgOut := filepath.Join(base, "restored.yaml")
	journal := filepath.Join(base, "journal.json")
	opts := restoreApplyOptions{
		Archive: archive, TargetMap: []string{"storage=" + target},
		ConfigOut: cfgOut, Journal: journal, Offline: true,
	}
	plan, pinnedSHA, err := prepareRestoreApply(opts)
	if err != nil {
		t.Fatalf("prepareRestoreApply: %v", err)
	}
	// 替换归档内容并同时替换 sidecar（模拟规划后归档与伴随 sidecar 一起被更换）。
	if werr := os.WriteFile(filepath.Join(root, "alice", "user", "a.txt"), []byte("swapped-content"), 0o600); werr != nil {
		t.Fatal(werr)
	}
	second := filepath.Join(base, "second.tar.gz")
	if err := runBackupCreate(context.Background(), cfgPath, backupCreateOptions{
		Output: second, Offline: true, AllowPlaintext: true,
	}, &out); err != nil {
		t.Fatalf("create second: %v", err)
	}
	for _, pair := range [][2]string{{second, archive}, {second + ".sha256", archive + ".sha256"}} {
		if rerr := os.Remove(pair[1]); rerr != nil && !os.IsNotExist(rerr) {
			t.Fatal(rerr)
		}
		if rerr := os.Rename(pair[0], pair[1]); rerr != nil {
			t.Fatal(rerr)
		}
	}
	if aerr := applyPreparedRestore(context.Background(), opts, plan, pinnedSHA, &out); aerr == nil ||
		!strings.Contains(aerr.Error(), "归档 sha256 不匹配") {
		t.Fatalf("规划后同时替换归档与 sidecar 应按 pinned digest 拒绝, got %v", aerr)
	}
	if _, serr := os.Stat(target); !os.IsNotExist(serr) {
		t.Fatalf("摘要不匹配不得触碰目标: %v", serr)
	}
	if _, serr := os.Stat(journal); !os.IsNotExist(serr) {
		t.Fatalf("摘要不匹配不应遗留 journal: %v", serr)
	}
}

func TestBackupRestoreCLI_IncludeExternalFilesRoundTrip(t *testing.T) {
	t.Parallel()
	root, cfgPath := writeBackupFixture(t)
	base := filepath.Dir(root)
	certPath := filepath.Join(base, "cert.pem")
	keyPath := filepath.Join(base, "key.pem")
	if err := os.WriteFile(certPath, []byte("CERT"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, []byte("KEY"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgData := "storage_root: " + root + "\ntls:\n  cert_file: " + certPath + "\n  key_file: " + keyPath + "\n"
	if err := os.WriteFile(cfgPath, []byte(cfgData), 0o600); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(base, "ext.tar.gz")
	var out bytes.Buffer
	if err := runBackupCreate(context.Background(), cfgPath, backupCreateOptions{
		Output: archive, Offline: true, AllowPlaintext: true, IncludeExternalFiles: true,
	}, &out); err != nil {
		t.Fatalf("create with external files: %v", err)
	}
	if err := runBackupVerify(backupVerifyOptions{Archive: archive}, &out); err != nil {
		t.Fatalf("verify: %v", err)
	}
	target := filepath.Join(base, "new-root")
	extTarget := filepath.Join(base, "new-ext")
	cfgOut := filepath.Join(base, "restored.yaml")
	out.Reset()
	if err := runRestoreApply(context.Background(), restoreApplyOptions{
		Archive: archive,
		TargetMap: []string{
			"storage=" + target,
			"external_files=" + extTarget,
		},
		ConfigOut: cfgOut,
		Journal:   filepath.Join(base, "journal.json"),
		Offline:   true,
	}, &out); err != nil {
		t.Fatalf("restore apply: %v", err)
	}
	certNew := filepath.Join(extTarget, "files", "0001")
	keyNew := filepath.Join(extTarget, "files", "0002")
	if data, err := os.ReadFile(certNew); err != nil || string(data) != "CERT" {
		t.Fatalf("恢复证书不符: %v %q", err, data)
	}
	if data, err := os.ReadFile(keyNew); err != nil || string(data) != "KEY" {
		t.Fatalf("恢复私钥不符: %v %q", err, data)
	}
	rawCfg, err := os.ReadFile(cfgOut)
	if err != nil {
		t.Fatal(err)
	}
	txt := string(rawCfg)
	if !strings.Contains(txt, certNew) || !strings.Contains(txt, keyNew) {
		t.Fatalf("配置未指向恢复后的外部文件: %s", txt)
	}
	if strings.Contains(txt, certPath) || strings.Contains(txt, keyPath) {
		t.Fatalf("配置仍残留旧外部文件路径: %s", txt)
	}
	if _, err := config.LoadConfig(cfgOut); err != nil {
		t.Fatalf("恢复配置应可加载: %v", err)
	}
	if strings.Contains(out.String(), "name=tls.cert_file") {
		t.Fatalf("已纳入的外部文件不应再出现手工外部依赖告警: %s", out.String())
	}
}

func TestBackupRestoreCLI_IncludeExternalFilesEncrypted(t *testing.T) {
	t.Parallel()
	root, cfgPath := writeBackupFixture(t)
	base := filepath.Dir(root)
	certPath := filepath.Join(base, "cert.pem")
	keyPath := filepath.Join(base, "key.pem")
	if err := os.WriteFile(certPath, []byte("ENC-CERT"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, []byte("ENC-KEY"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgData := strings.Join([]string{"storage_root: " + root, "tls:", "  cert_file: " + certPath, "  key_file: " + keyPath, ""}, "\n")
	if err := os.WriteFile(cfgPath, []byte(cfgData), 0o600); err != nil {
		t.Fatal(err)
	}
	encKey := filepath.Join(base, "backup.key")
	if err := os.WriteFile(encKey, bytes.Repeat([]byte{0x42}, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(base, "enc-ext.tar.gz")
	var out bytes.Buffer
	if err := runBackupCreate(context.Background(), cfgPath, backupCreateOptions{
		Output: archive, Offline: true, EncryptKeyFile: encKey, IncludeExternalFiles: true,
	}, &out); err != nil {
		t.Fatalf("create encrypted external: %v", err)
	}
	if err := runBackupVerify(backupVerifyOptions{Archive: archive, EncryptKeyFile: encKey}, &out); err != nil {
		t.Fatalf("verify encrypted external: %v", err)
	}
	extTarget := filepath.Join(base, "enc-ext-out")
	if err := runRestoreApply(context.Background(), restoreApplyOptions{
		Archive: archive, EncryptKeyFile: encKey,
		TargetMap: []string{"storage=" + filepath.Join(base, "enc-root"), "external_files=" + extTarget},
		ConfigOut: filepath.Join(base, "enc-restored.yaml"),
		Journal:   filepath.Join(base, "enc-journal.json"), Offline: true,
	}, &out); err != nil {
		t.Fatalf("restore encrypted external: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(extTarget, "files", "0001")); err != nil || string(data) != "ENC-CERT" {
		t.Fatalf("恢复加密归档证书不符: %v %q", err, data)
	}
}

func TestBackupRestoreCLI_IncludeExternalFilesSymlinkSource(t *testing.T) {
	t.Parallel()
	root, cfgPath := writeBackupFixture(t)
	base := filepath.Dir(root)
	realCert := filepath.Join(base, "real-cert.pem")
	linkCert := filepath.Join(base, "link-cert.pem")
	if err := os.WriteFile(realCert, []byte("SYMLINK-CERT"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realCert, linkCert); err != nil {
		t.Skipf("symlink not supported: %v", err)
	}
	keyPath := filepath.Join(base, "key.pem")
	if err := os.WriteFile(keyPath, []byte("SYMLINK-KEY"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgData := strings.Join([]string{"storage_root: " + root, "tls:", "  cert_file: " + linkCert, "  key_file: " + keyPath, ""}, "\n")
	if err := os.WriteFile(cfgPath, []byte(cfgData), 0o600); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(base, "link-ext.tar.gz")
	var out bytes.Buffer
	if err := runBackupCreate(context.Background(), cfgPath, backupCreateOptions{
		Output: archive, Offline: true, AllowPlaintext: true, IncludeExternalFiles: true,
	}, &out); err != nil {
		t.Fatalf("create symlink external: %v", err)
	}
	extTarget := filepath.Join(base, "link-ext-out")
	cfgOut := filepath.Join(base, "link-restored.yaml")
	if err := runRestoreApply(context.Background(), restoreApplyOptions{
		Archive:   archive,
		TargetMap: []string{"storage=" + filepath.Join(base, "link-root"), "external_files=" + extTarget},
		ConfigOut: cfgOut, Journal: filepath.Join(base, "link-journal.json"), Offline: true,
	}, &out); err != nil {
		t.Fatalf("restore symlink external: %v", err)
	}
	rawCfg, err := os.ReadFile(cfgOut)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawCfg), linkCert) {
		t.Fatalf("恢复配置不应保留旧 symlink 路径: %s", rawCfg)
	}
	if !strings.Contains(string(rawCfg), filepath.Join(extTarget, "files", "0001")) {
		t.Fatalf("恢复配置未指向 symlink 解析后的外部文件: %s", rawCfg)
	}
}

func TestBackupRestoreCLI_ExternalFilesExistingTargetBoundary(t *testing.T) {
	t.Parallel()
	root, cfgPath := writeBackupFixture(t)
	base := filepath.Dir(root)
	certPath := filepath.Join(base, "cert.pem")
	keyPath := filepath.Join(base, "key.pem")
	if err := os.WriteFile(certPath, []byte("CERT"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, []byte("KEY"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgData := strings.Join([]string{"storage_root: " + root, "tls:", "  cert_file: " + certPath, "  key_file: " + keyPath, ""}, "\n")
	if err := os.WriteFile(cfgPath, []byte(cfgData), 0o600); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(base, "existing-ext.tar.gz")
	var out bytes.Buffer
	if err := runBackupCreate(context.Background(), cfgPath, backupCreateOptions{
		Output: archive, Offline: true, AllowPlaintext: true, IncludeExternalFiles: true,
	}, &out); err != nil {
		t.Fatalf("create: %v", err)
	}
	extTarget := filepath.Join(base, "existing-ext")
	if err := os.MkdirAll(extTarget, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extTarget, "old.txt"), []byte("OLD"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgOut := filepath.Join(base, "existing-restored.yaml")
	journal := filepath.Join(base, "existing-journal.json")
	// 无 --force：已存在非空 external_files 目标应拒绝且不破坏旧内容。
	err := runRestoreApply(context.Background(), restoreApplyOptions{
		Archive:   archive,
		TargetMap: []string{"storage=" + filepath.Join(base, "existing-root"), "external_files=" + extTarget},
		ConfigOut: cfgOut, Journal: journal, Offline: true,
	}, &out)
	if err == nil {
		t.Fatal("已存在非空 external_files 目标且未 --force 应拒绝")
	}
	if data, rerr := os.ReadFile(filepath.Join(extTarget, "old.txt")); rerr != nil || string(data) != "OLD" {
		t.Fatalf("拒绝时不应破坏旧目标内容: %v %q", rerr, data)
	}
	// --force：成功恢复，旧目标保留为 .pre-restore-* 目录。
	out.Reset()
	if err := runRestoreApply(context.Background(), restoreApplyOptions{
		Archive: archive, Force: true,
		TargetMap: []string{"storage=" + filepath.Join(base, "existing-root2"), "external_files=" + extTarget},
		ConfigOut: cfgOut, Journal: journal, Offline: true,
	}, &out); err != nil {
		t.Fatalf("force restore existing external target: %v", err)
	}
	if data, rerr := os.ReadFile(filepath.Join(extTarget, "files", "0001")); rerr != nil || string(data) != "CERT" {
		t.Fatalf("force 恢复后外部文件不符: %v %q", rerr, data)
	}
	preBackups, _ := filepath.Glob(extTarget + ".pre-restore-*")
	if len(preBackups) != 1 {
		t.Fatalf("force 恢复应保留旧目标备份，实际 %v", preBackups)
	}
	if data, rerr := os.ReadFile(filepath.Join(preBackups[0], "old.txt")); rerr != nil || string(data) != "OLD" {
		t.Fatalf("旧目标备份内容不符: %v %q", rerr, data)
	}
}

func TestBackupRestoreCLI_TargetBaseAutoMapping(t *testing.T) {
	t.Parallel()
	root, cfgPath := writeBackupFixture(t)
	_ = root
	base := filepath.Dir(cfgPath)
	archive := filepath.Join(base, "target-base-cli.tar.gz")
	var out bytes.Buffer
	if err := runBackupCreate(context.Background(), cfgPath, backupCreateOptions{
		Output: archive, Offline: true, AllowPlaintext: true,
	}, &out); err != nil {
		t.Fatalf("create: %v", err)
	}
	newBase := filepath.Join(base, "cli-target-base")
	cfgOut := filepath.Join(base, "cli-target-base.yaml")
	if err := runRestoreApply(context.Background(), restoreApplyOptions{
		Archive: archive, TargetBase: newBase,
		ConfigOut: cfgOut, Journal: filepath.Join(base, "cli-target-base-journal.json"), Offline: true,
	}, &out); err != nil {
		t.Fatalf("restore apply target-base: %v", err)
	}
	if data, rerr := os.ReadFile(filepath.Join(newBase, "data", "alice", "user", "a.txt")); rerr != nil || string(data) != "backup-content" {
		t.Fatalf("target-base 自动映射 recovery 数据不符: %v %q", rerr, data)
	}
	raw, rerr := os.ReadFile(cfgOut)
	if rerr != nil || !strings.Contains(string(raw), filepath.Join(newBase, "data")) {
		t.Fatalf("恢复配置未指向 target-base 自动目标: err=%v cfg=%s", rerr, raw)
	}
}

func TestBackupRestoreCLI_PortableConfigPathsOut(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	oldBase := filepath.Join(dir, "old-base")
	if err := os.MkdirAll(filepath.Join(oldBase, "data", "alice", "user"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldBase, "data", "alice", "user", "a.txt"), []byte("portable-cli"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sproxy.paths.yaml"), []byte("variables:\n  BASE_DIR: "+oldBase+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "sproxy.yaml")
	if err := os.WriteFile(cfgPath, []byte("config_version: 1\nbase_dir: ${BASE_DIR}\nstorage_root: data\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(dir, "portable-cli.tar.gz")
	var out bytes.Buffer
	if err := runBackupCreate(context.Background(), cfgPath, backupCreateOptions{
		Output: archive, Offline: true, AllowPlaintext: true,
	}, &out); err != nil {
		t.Fatalf("create: %v", err)
	}
	newBase := filepath.Join(dir, "new-base")
	cfgOut := filepath.Join(newBase, "sproxy.yaml")
	pathsOut := filepath.Join(newBase, "sproxy.paths.yaml")
	if err := runRestoreApply(context.Background(), restoreApplyOptions{
		Archive: archive, TargetBase: newBase, PortableConfig: true, PathsOut: pathsOut,
		ConfigOut: cfgOut, Journal: filepath.Join(dir, "portable-cli-journal.json"), Offline: true,
	}, &out); err != nil {
		t.Fatalf("restore portable: %v", err)
	}
	rawCfg, err := os.ReadFile(cfgOut)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawCfg), oldBase) || !strings.Contains(string(rawCfg), "base_dir: ${BASE_DIR}") || !strings.Contains(string(rawCfg), "storage_root: data") {
		t.Fatalf("portable config 模板不符: %s", rawCfg)
	}
	if _, statErr := os.Stat(pathsOut); statErr != nil {
		t.Fatalf("paths-out 应生成: %v", statErr)
	}
	restored, err := config.LoadConfigWithOptions(cfgOut, config.PathLoadOptions{PathVarsFile: pathsOut})
	if err != nil {
		t.Fatalf("portable config + paths-out 应可加载: %v", err)
	}
	if restored.StorageRoot != filepath.Join(newBase, "data") {
		t.Fatalf("storage_root=%q want %q", restored.StorageRoot, filepath.Join(newBase, "data"))
	}
	if data, err := os.ReadFile(filepath.Join(newBase, "data", "alice", "user", "a.txt")); err != nil || string(data) != "portable-cli" {
		t.Fatalf("恢复数据不符: %v %q", err, data)
	}
	if err := precheckPortablePathsOut(pathsOut, false); err == nil || !strings.Contains(err.Error(), "已存在") {
		t.Fatalf("已存在 paths-out 无 --force 应拒绝, got %v", err)
	}
	out.Reset()
	if err := runRestoreApply(context.Background(), restoreApplyOptions{
		Archive: archive, TargetBase: filepath.Join(dir, "missing-out"), PortableConfig: true,
		ConfigOut: filepath.Join(dir, "missing-out", "sproxy.yaml"),
		Journal:   filepath.Join(dir, "missing-out-journal.json"), Offline: true,
	}, &out); err == nil {
		t.Fatal("portable-config 缺少 paths-out 应拒绝")
	}
}

func TestRestorePlanCLI_StatsJSONAndText(t *testing.T) {
	t.Parallel()
	root, cfgPath := writeBackupFixture(t)
	base := filepath.Dir(root)
	archive := filepath.Join(base, "plan-stats.tar.gz")
	var createOut bytes.Buffer
	if err := runBackupCreate(context.Background(), cfgPath, backupCreateOptions{
		Profile: "full", Output: archive, Offline: true, AllowPlaintext: true,
	}, &createOut); err != nil {
		t.Fatalf("create: %v", err)
	}
	newBase := filepath.Join(base, "restored")
	opts := restorePlanOptions{
		Archive: archive, TargetBase: newBase, ConfigOut: filepath.Join(newBase, "sproxy.yaml"),
		Journal: filepath.Join(newBase, "journal.json"), JSON: true,
	}
	var out bytes.Buffer
	if err := runRestorePlan(opts, &out); err != nil {
		t.Fatalf("plan json: %v", err)
	}
	var plan struct {
		Stats databackup.ManifestStats `json:"stats"`
	}
	if err := json.Unmarshal(out.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	if plan.Stats.Files != 1 || plan.Stats.TotalBytes != int64(len("backup-content")) || plan.Stats.Entries < 2 {
		t.Fatalf("restore plan stats=%+v", plan.Stats)
	}
	opts.JSON = false
	out.Reset()
	if err := runRestorePlan(opts, &out); err != nil {
		t.Fatalf("plan text: %v", err)
	}
	if !strings.Contains(out.String(), "统计：entries=") {
		t.Fatalf("restore plan 文本缺少统计行: %s", out.String())
	}
}
