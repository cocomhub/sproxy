// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/databackup"
)

func writeBackupFixture(t *testing.T) (root, cfgPath string) {
	t.Helper()
	base := t.TempDir()
	root = filepath.Join(base, "data")
	if err := os.MkdirAll(filepath.Join(root, "alice", "user"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "alice", "user", "a.txt"), []byte("backup-content"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgPath = filepath.Join(base, "sproxy.yaml")
	if err := os.WriteFile(cfgPath, []byte("storage_root: "+root+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return root, cfgPath
}

func TestBackupCLI_CreateVerifyRoundTrip(t *testing.T) {
	t.Parallel()
	root, cfgPath := writeBackupFixture(t)
	archive := filepath.Join(filepath.Dir(root), "backup.tar.gz")
	var out bytes.Buffer
	if err := runBackupCreate(context.Background(), cfgPath, backupCreateOptions{
		Profile: "full", Output: archive, Offline: true, AllowPlaintext: true,
	}, &out); err != nil {
		t.Fatalf("create: %v", err)
	}
	if !strings.Contains(out.String(), "备份完成") {
		t.Fatalf("create 输出缺失: %s", out.String())
	}
	if _, err := os.Stat(archive + ".sha256"); err != nil {
		t.Fatalf("缺少 sidecar: %v", err)
	}
	out.Reset()
	if err := runBackupVerify(backupVerifyOptions{Archive: archive}, &out); err != nil {
		t.Fatalf("verify: %v", err)
	}
	if !strings.Contains(out.String(), "校验通过") {
		t.Fatalf("verify 输出缺失: %s", out.String())
	}
	// 无 --offline 拒绝
	if err := runBackupCreate(context.Background(), cfgPath, backupCreateOptions{Output: archive + "2"}, &out); err == nil {
		t.Fatal("缺 --offline 应拒绝")
	}
	// 未显式允许明文拒绝
	if err := runBackupCreate(context.Background(), cfgPath, backupCreateOptions{Output: archive + "3", Offline: true}, &out); err == nil {
		t.Fatal("未 --allow-plaintext 应拒绝")
	}
}

func TestBackupCLI_RejectsRunningServiceAndUnsafeOutput(t *testing.T) {
	t.Parallel()
	root, cfgPath := writeBackupFixture(t)
	lock, err := acquireServerProcessLock(root)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := runBackupCreate(context.Background(), cfgPath, backupCreateOptions{
		Output: filepath.Join(filepath.Dir(root), "b.tar.gz"), Offline: true, AllowPlaintext: true,
	}, &out); err == nil || !strings.Contains(err.Error(), "占用") {
		_ = lock.Release()
		t.Fatalf("服务持锁时 create 应拒绝，got %v", err)
	}
	_ = lock.Release()
	if err := runBackupCreate(context.Background(), cfgPath, backupCreateOptions{
		Output: filepath.Join(root, "inside.tar.gz"), Offline: true, AllowPlaintext: true,
	}, &out); err == nil {
		t.Fatal("输出位于 storage_root 内应拒绝")
	}
}

func TestBackupCLI_VerifyDetectsTamperAndMissingSidecar(t *testing.T) {
	t.Parallel()
	root, cfgPath := writeBackupFixture(t)
	archive := filepath.Join(filepath.Dir(root), "b.tar.gz")
	var out bytes.Buffer
	if err := runBackupCreate(context.Background(), cfgPath, backupCreateOptions{
		Output: archive, Offline: true, AllowPlaintext: true, Profile: "config",
	}, &out); err != nil {
		t.Fatalf("create config profile: %v", err)
	}
	if err := runBackupVerify(backupVerifyOptions{Archive: archive, SHA256: strings.Repeat("0", 64)}, &out); err == nil {
		t.Fatal("错误期望 sha256 应失败")
	}
	if err := os.Remove(archive + ".sha256"); err != nil {
		t.Fatal(err)
	}
	if err := runBackupVerify(backupVerifyOptions{Archive: archive}, &out); err == nil {
		t.Fatal("无 sidecar 应拒绝")
	}
	if err := runBackupVerify(backupVerifyOptions{Archive: archive, AllowNoSHA256: true}, &out); err != nil {
		t.Fatalf("--allow-no-sha256 应通过: %v", err)
	}
}

func TestBackupCLI_PlanJSON(t *testing.T) {
	t.Parallel()
	_, cfgPath := writeBackupFixture(t)
	var out bytes.Buffer
	if err := runBackupPlan(cfgPath, backupPlanOptions{Profile: "full", JSON: true}, &out); err != nil {
		t.Fatalf("plan: %v", err)
	}
	if !strings.Contains(out.String(), `"profile":"full"`) || !strings.Contains(out.String(), `"id":"storage"`) {
		t.Fatalf("plan JSON 不符: %s", out.String())
	}
}

func TestBackupCLI_ExternalStateRequiresExplicitAccept(t *testing.T) {
	t.Parallel()
	root, cfgPath := writeBackupFixture(t)
	cfgData, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfgData = append(cfgData, []byte("state_store:\n  type: mongo\n  mongo:\n    uri: mongodb://127.0.0.1:27017\n")...)
	if err := os.WriteFile(cfgPath, cfgData, 0o600); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(filepath.Dir(root), "ext.tar.gz")
	var out bytes.Buffer
	if err := runBackupCreate(context.Background(), cfgPath, backupCreateOptions{
		Output: archive, Offline: true, AllowPlaintext: true,
	}, &out); err == nil || !strings.Contains(err.Error(), "外部状态") {
		t.Fatalf("外部 StateStore 未确认应拒绝，got %v", err)
	}
	if err := runBackupCreate(context.Background(), cfgPath, backupCreateOptions{
		Output: archive, Offline: true, AllowPlaintext: true, AcceptExternalState: true,
	}, &out); err != nil {
		t.Fatalf("--accept-external-state 后应成功: %v", err)
	}
}

func TestBackupCLI_ExternalStateSnapshotIncluded(t *testing.T) {
	t.Parallel()
	root, cfgPath := writeBackupFixture(t)
	cfgData, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfgData = append(cfgData, []byte("state_store:\n  type: mongo\n  mongo:\n    uri: mongodb://127.0.0.1:27017\n")...)
	if err := os.WriteFile(cfgPath, cfgData, 0o600); err != nil {
		t.Fatal(err)
	}
	snapshot := filepath.Join(filepath.Dir(root), "snapshot")
	if err := os.MkdirAll(snapshot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(snapshot, "dump.json"), []byte("{\"ok\":true}"), 0o600); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(filepath.Dir(root), "with-snapshot.tar.gz")
	var out bytes.Buffer
	if err := runBackupCreate(context.Background(), cfgPath, backupCreateOptions{
		Output: archive, Offline: true, AllowPlaintext: true, ExternalStateSnapshot: snapshot,
	}, &out); err != nil {
		t.Fatalf("with external snapshot create: %v", err)
	}
	if err := runBackupVerify(backupVerifyOptions{Archive: archive}, &out); err != nil {
		t.Fatalf("verify: %v", err)
	}
}

func TestBackupCLI_RejectsConflictingPlaintextAndEncryptFlags(t *testing.T) {
	t.Parallel()
	root, cfgPath := writeBackupFixture(t)
	base := filepath.Dir(root)
	keyPath := filepath.Join(base, "k.bin")
	if err := os.WriteFile(keyPath, bytes.Repeat([]byte{1}, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err := runBackupCreate(context.Background(), cfgPath, backupCreateOptions{
		Output: filepath.Join(base, "b.tar.gz"), Offline: true, AllowPlaintext: true, EncryptKeyFile: keyPath,
	}, &out)
	if err == nil || !strings.Contains(err.Error(), "不能同时使用") {
		t.Fatalf("互斥参数应拒绝，got %v", err)
	}
}

func TestBackupCLI_ConfigProfileDoesNotCreateMissingStorageRoot(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	missingRoot := filepath.Join(base, "not-created")
	cfgPath := filepath.Join(base, "sproxy.yaml")
	if err := os.WriteFile(cfgPath, []byte("storage_root: "+missingRoot+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(base, "cfg.tar.gz")
	var out bytes.Buffer
	if err := runBackupCreate(context.Background(), cfgPath, backupCreateOptions{
		Profile: "config", Output: archive, Offline: true, AllowPlaintext: true,
	}, &out); err != nil {
		t.Fatalf("config profile create: %v", err)
	}
	if _, err := os.Stat(missingRoot); !os.IsNotExist(err) {
		t.Fatalf("config profile 不应创建缺失的 storage_root: %v", err)
	}
}

func TestBackupCLI_ExistingOutputRejectedBeforeLockArtifacts(t *testing.T) {
	t.Parallel()
	root, cfgPath := writeBackupFixture(t)
	archive := filepath.Join(filepath.Dir(root), "existing.tar.gz")
	if err := os.WriteFile(archive, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err := runBackupCreate(context.Background(), cfgPath, backupCreateOptions{
		Profile: "full", Output: archive, Offline: true, AllowPlaintext: true,
	}, &out)
	if err == nil || !strings.Contains(err.Error(), "输出文件已存在") {
		t.Fatalf("已存在输出应拒绝, got %v", err)
	}
	if data, rerr := os.ReadFile(archive); rerr != nil || string(data) != "keep" {
		t.Fatalf("已存在输出不得被改写: %v %q", rerr, data)
	}
	if _, serr := os.Stat(filepath.Join(root, ".__locks")); !os.IsNotExist(serr) {
		t.Fatalf("输出已存在应在加锁前拒绝，不得创建 .__locks: %v", serr)
	}
}

func TestBackupCLI_CanceledContextCleansTempFiles(t *testing.T) {
	t.Parallel()
	root, cfgPath := writeBackupFixture(t)
	outDir := t.TempDir()
	archive := filepath.Join(outDir, "canceled.tar.gz")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out bytes.Buffer
	if err := runBackupCreate(ctx, cfgPath, backupCreateOptions{
		Profile: "full", Output: archive, Offline: true, AllowPlaintext: true,
	}, &out); err == nil {
		t.Fatal("已取消 ctx 的 backup create 应失败")
	}
	if _, err := os.Stat(archive); !os.IsNotExist(err) {
		t.Fatalf("失败不应产出归档: %v", err)
	}
	if list, _ := filepath.Glob(filepath.Join(filepath.Dir(root), ".sproxy-backup-*.tmp")); len(list) != 0 {
		t.Fatalf("取消后应清理临时归档: %v", list)
	}
}

func TestBackupCLI_RejectsUnsafeEncryptKey(t *testing.T) {
	t.Parallel()
	root, cfgPath := writeBackupFixture(t)
	base := filepath.Dir(root)
	var out bytes.Buffer
	insideKey := filepath.Join(root, "inside.key")
	if err := os.WriteFile(insideKey, bytes.Repeat([]byte{2}, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	err := runBackupCreate(context.Background(), cfgPath, backupCreateOptions{
		Output: filepath.Join(base, "b.tar.gz"), Offline: true, EncryptKeyFile: insideKey,
	}, &out)
	if err == nil || !strings.Contains(err.Error(), "加密密钥文件") {
		t.Fatalf("位于备份 root 内的密钥应拒绝, got %v", err)
	}
	wideKey := filepath.Join(base, "wide.key")
	if werr := os.WriteFile(wideKey, bytes.Repeat([]byte{3}, 32), 0o644); werr != nil {
		t.Fatal(werr)
	}
	if runtime.GOOS != "windows" {
		err = runBackupCreate(context.Background(), cfgPath, backupCreateOptions{
			Output: filepath.Join(base, "b.tar.gz"), Offline: true, EncryptKeyFile: wideKey,
		}, &out)
		if err == nil || !strings.Contains(err.Error(), "权限过宽") || !strings.Contains(err.Error(), "chmod 600") {
			t.Fatalf("权限过宽密钥应拒绝并提示 chmod 600, got %v", err)
		}
	}
}

func TestBackupCLI_OutputPermissions(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits")
	}
	_, cfgPath := writeBackupFixture(t)
	archive := filepath.Join(filepath.Dir(cfgPath), "perm.tar.gz")
	var out bytes.Buffer
	if err := runBackupCreate(context.Background(), cfgPath, backupCreateOptions{
		Profile: "config", Output: archive, Offline: true, AllowPlaintext: true,
	}, &out); err != nil {
		t.Fatalf("create config profile: %v", err)
	}
	for _, p := range []string{archive, archive + ".sha256"} {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s 权限应为 0600, got %o", p, fi.Mode().Perm())
		}
	}
}

func TestCommitBackupArchive_NoOverwrite(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	output := filepath.Join(dir, "out.tar.gz")
	if err := os.WriteFile(output, []byte("existing"), 0o600); err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(dir, "tmp.tar.gz")
	if err := os.WriteFile(tmp, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := commitBackupArchive(tmp, output); err == nil || !strings.Contains(err.Error(), "输出文件已存在") {
		t.Fatalf("已存在输出应由提交阶段拒绝, got %v", err)
	}
	if data, err := os.ReadFile(output); err != nil || string(data) != "existing" {
		t.Fatalf("已存在输出不得被覆盖: %v %q", err, data)
	}
	if _, err := os.Stat(tmp); err != nil {
		t.Fatalf("失败提交不得删除临时文件（由调用方 defer 清理）: %v", err)
	}
}

func TestCommitBackupArchive_SuccessRemovesTemp(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tmp := filepath.Join(dir, "tmp.tar.gz")
	if err := os.WriteFile(tmp, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(dir, "out.tar.gz")
	if err := commitBackupArchive(tmp, output); err != nil {
		t.Fatalf("提交失败: %v", err)
	}
	if data, err := os.ReadFile(output); err != nil || string(data) != "new" {
		t.Fatalf("提交内容不符: %v %q", err, data)
	}
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Fatalf("成功后应删除临时文件: %v", err)
	}
}

func TestBackupCLI_ExistingSidecarRejectedBeforeLockArtifacts(t *testing.T) {
	t.Parallel()
	root, cfgPath := writeBackupFixture(t)
	archive := filepath.Join(filepath.Dir(root), "with-stale.tar.gz")
	sidecar := archive + ".sha256"
	if err := os.WriteFile(sidecar, []byte("stale\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err := runBackupCreate(context.Background(), cfgPath, backupCreateOptions{
		Profile: "full", Output: archive, Offline: true, AllowPlaintext: true,
	}, &out)
	if err == nil || !strings.Contains(err.Error(), "摘要 sidecar 已存在") {
		t.Fatalf("已存在 sidecar 应拒绝, got %v", err)
	}
	if _, serr := os.Stat(archive); !os.IsNotExist(serr) {
		t.Fatalf("拒绝时不得创建归档: %v", serr)
	}
	if data, rerr := os.ReadFile(sidecar); rerr != nil || string(data) != "stale\n" {
		t.Fatalf("旧 sidecar 不得被改写: %v %q", rerr, data)
	}
	if _, serr := os.Stat(filepath.Join(root, ".__locks")); !os.IsNotExist(serr) {
		t.Fatalf("sidecar 已存在应在加锁前拒绝: %v", serr)
	}
}

func TestCommitBackupSidecar_RollsBackArchiveOnFailure(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	archive := filepath.Join(dir, "a.tar.gz")
	if err := os.WriteFile(archive, []byte("archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	sidecar := archive + ".sha256"
	if err := os.WriteFile(sidecar, []byte("existing"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := commitBackupSidecar(archive, strings.Repeat("a", 64))
	if err == nil || !strings.Contains(err.Error(), "输出文件已存在") {
		t.Fatalf("已有 sidecar 应提交失败, got %v", err)
	}
	if _, serr := os.Stat(archive); !os.IsNotExist(serr) {
		t.Fatalf("sidecar 提交失败应回滚刚提交的归档: %v", serr)
	}
	if data, rerr := os.ReadFile(sidecar); rerr != nil || string(data) != "existing" {
		t.Fatalf("已有 sidecar 不得被覆盖: %v %q", rerr, data)
	}
	if list, _ := filepath.Glob(filepath.Join(dir, ".sproxy-backup-sidecar-*.tmp")); len(list) != 0 {
		t.Fatalf("失败后不应残留 sidecar 临时文件: %v", list)
	}
}

func TestBackupCLI_VerifyPrintsWarnings(t *testing.T) {
	t.Parallel()
	root, cfgPath := writeBackupFixture(t)
	cacheDir := filepath.Join(filepath.Dir(root), "cache-disk")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgData, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfgData = append(cfgData, []byte("cache_pools:\n  - name: pool\n    storages:\n      - path: "+cacheDir+"\n")...)
	if err := os.WriteFile(cfgPath, cfgData, 0o600); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(filepath.Dir(root), "warn.tar.gz")
	var out bytes.Buffer
	if err := runBackupCreate(context.Background(), cfgPath, backupCreateOptions{
		Output: archive, Offline: true, AllowPlaintext: true,
	}, &out); err != nil {
		t.Fatalf("create: %v", err)
	}
	out.Reset()
	if err := runBackupVerify(backupVerifyOptions{Archive: archive}, &out); err != nil {
		t.Fatalf("verify: %v", err)
	}
	if !strings.Contains(out.String(), "warning:") {
		t.Fatalf("verify 文本输出应包含 warning: %s", out.String())
	}
}

func TestBackupCLI_IncludeExternalFilesRejectsMissing(t *testing.T) {
	t.Parallel()
	root, cfgPath := writeBackupFixture(t)
	base := filepath.Dir(root)
	cfgData := "storage_root: " + root + "\ntls:\n  cert_file: " + filepath.Join(base, "missing-cert.pem") + "\n  key_file: " + filepath.Join(base, "missing-key.pem") + "\n"
	if err := os.WriteFile(cfgPath, []byte(cfgData), 0o600); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(base, "missing.tar.gz")
	var out bytes.Buffer
	err := runBackupCreate(context.Background(), cfgPath, backupCreateOptions{
		Output: archive, Offline: true, AllowPlaintext: true, IncludeExternalFiles: true,
	}, &out)
	if err == nil || !strings.Contains(err.Error(), "外部文件") || !strings.Contains(err.Error(), "不可用") {
		t.Fatalf("缺失外部文件应 fail-closed, got %v", err)
	}
	if _, serr := os.Stat(archive); !os.IsNotExist(serr) {
		t.Fatalf("失败不得产出归档: %v", serr)
	}
}

func TestBackupCLI_PlanIncludeExternalFiles(t *testing.T) {
	t.Parallel()
	root, cfgPath := writeBackupFixture(t)
	base := filepath.Dir(root)
	certPath := filepath.Join(base, "plan-cert.pem")
	keyPath := filepath.Join(base, "plan-key.pem")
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
	var out bytes.Buffer
	if err := runBackupPlan(cfgPath, backupPlanOptions{Profile: "full", IncludeExternalFiles: true, JSON: true}, &out); err != nil {
		t.Fatalf("plan: %v", err)
	}
	txt := out.String()
	if !strings.Contains(txt, `"external_files"`) || !strings.Contains(txt, "files/0001") || !strings.Contains(txt, "plan-cert.pem") {
		t.Fatalf("plan 应包含将纳入的外部文件清单: %s", txt)
	}
}

func TestBackupCLI_PlanMetaShowsLayout(t *testing.T) {
	t.Parallel()
	root, cfgPath := writeBackupFixture(t)
	_ = root
	var out bytes.Buffer
	if err := runBackupPlan(cfgPath, backupPlanOptions{Profile: "meta"}, &out); err != nil {
		t.Fatalf("plan meta: %v", err)
	}
	txt := out.String()
	if !strings.Contains(txt, "meta-layout version_file=LAYOUT_VERSION") ||
		!strings.Contains(txt, "excluded_buckets=") ||
		strings.Contains(txt, "excluded_buckets=meta") {
		t.Fatalf("meta plan 应展示权威 layout 且不含 meta 桶: %s", txt)
	}
}

func TestBackupCLI_PlanResolvesBaseDirAndPathVarsFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	base := filepath.Join(dir, "base")
	if err := os.MkdirAll(filepath.Join(base, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sproxy.paths.yaml"), []byte("variables:\n  BASE_DIR: "+base+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "sproxy.yaml")
	if err := os.WriteFile(cfgPath, []byte("base_dir: ${BASE_DIR}\nstorage_root: data\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := runBackupPlan(cfgPath, backupPlanOptions{Profile: "full", JSON: true}, &out); err != nil {
		t.Fatalf("plan with path vars: %v", err)
	}
	var plan struct {
		StorageRoot string `json:"storage_root"`
	}
	if err := json.Unmarshal(out.Bytes(), &plan); err != nil {
		t.Fatalf("plan json: %v", err)
	}
	if plan.StorageRoot != filepath.Join(base, "data") {
		t.Fatalf("plan storage_root=%q want %q", plan.StorageRoot, filepath.Join(base, "data"))
	}
}

func TestBackupCLI_PlanCacheScopeJSON(t *testing.T) {
	t.Parallel()
	_, cfgPath := writeBackupFixture(t)
	var out bytes.Buffer
	if err := runBackupPlan(cfgPath, backupPlanOptions{Profile: "full", CacheScope: "pending", JSON: true}, &out); err != nil {
		t.Fatalf("plan cache-scope pending: %v", err)
	}
	var plan struct {
		CacheScope string `json:"cache_scope"`
	}
	if err := json.Unmarshal(out.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	if plan.CacheScope != "pending" {
		t.Fatalf("cache_scope=%q want pending", plan.CacheScope)
	}
	out.Reset()
	if err := runBackupPlan(cfgPath, backupPlanOptions{Profile: "full", CacheScope: "bad-scope", JSON: true}, &out); err == nil {
		t.Fatal("非法 cache-scope 应报错")
	}
}

func TestBackupCLI_SummaryStatsCreateVerifyRestore(t *testing.T) {
	t.Parallel()
	root, cfgPath := writeBackupFixture(t)
	base := filepath.Dir(root)
	archive := filepath.Join(base, "stats.tar.gz")
	var createOut bytes.Buffer
	if err := runBackupCreate(context.Background(), cfgPath, backupCreateOptions{
		Profile: "full", Output: archive, Offline: true, AllowPlaintext: true, JSON: true,
	}, &createOut); err != nil {
		t.Fatalf("create: %v", err)
	}
	var created struct {
		Archive      string                   `json:"archive"`
		ArchiveBytes int64                    `json:"archive_bytes"`
		SourceOS     string                   `json:"source_os"`
		CreatedAt    string                   `json:"created_at"`
		Stats        databackup.ManifestStats `json:"stats"`
	}
	if err := json.Unmarshal(createOut.Bytes(), &created); err != nil {
		t.Fatalf("create json: %v\n%s", err, createOut.String())
	}
	if created.Archive != archive || created.ArchiveBytes <= 0 || created.SourceOS == "" || created.CreatedAt == "" {
		t.Fatalf("create summary 字段缺失: %+v", created)
	}
	if created.Stats.Files != 1 || created.Stats.TotalBytes != int64(len("backup-content")) || created.Stats.Entries < 2 {
		t.Fatalf("create stats 不符: %+v", created.Stats)
	}
	var textOut bytes.Buffer
	archive2 := filepath.Join(base, "stats-text.tar.gz")
	if err := runBackupCreate(context.Background(), cfgPath, backupCreateOptions{
		Profile: "full", Output: archive2, Offline: true, AllowPlaintext: true,
	}, &textOut); err != nil {
		t.Fatalf("create text: %v", err)
	}
	if !strings.Contains(textOut.String(), "统计：entries=") {
		t.Fatalf("create 文本输出缺少统计行: %s", textOut.String())
	}
	var verifyOut bytes.Buffer
	if err := runBackupVerify(backupVerifyOptions{Archive: archive, JSON: true}, &verifyOut); err != nil {
		t.Fatalf("verify: %v", err)
	}
	var verified struct {
		Stats databackup.ManifestStats `json:"stats"`
	}
	if err := json.Unmarshal(verifyOut.Bytes(), &verified); err != nil {
		t.Fatal(err)
	}
	if verified.Stats != created.Stats {
		t.Fatalf("verify stats=%+v want %+v", verified.Stats, created.Stats)
	}
	newBase := filepath.Join(base, "restored")
	var restoreOut bytes.Buffer
	if err := runRestoreApply(context.Background(), restoreApplyOptions{
		Archive: archive, TargetBase: newBase, ConfigOut: filepath.Join(newBase, "sproxy.yaml"),
		Journal: filepath.Join(newBase, "journal.json"), Offline: true, JSON: true,
	}, &restoreOut); err != nil {
		t.Fatalf("restore apply: %v\n%s", err, restoreOut.String())
	}
	var restored struct {
		Stats databackup.ManifestStats `json:"stats"`
	}
	if err := json.Unmarshal(restoreOut.Bytes(), &restored); err != nil {
		t.Fatal(err)
	}
	if restored.Stats != created.Stats {
		t.Fatalf("restore stats=%+v want %+v", restored.Stats, created.Stats)
	}
}

func TestBackupCLI_CreateReportsWarnings(t *testing.T) {
	t.Parallel()
	root, cfgPath := writeBackupFixture(t)
	base := filepath.Dir(root)
	logFile := filepath.Join(base, "external.log")
	cfgData, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfgData = append(cfgData, []byte("logging:\n  file: "+logFile+"\n")...)
	if err := os.WriteFile(cfgPath, cfgData, 0o600); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(base, "warn.tar.gz")
	var out bytes.Buffer
	if err := runBackupCreate(context.Background(), cfgPath, backupCreateOptions{
		Profile: "full", Output: archive, Offline: true, AllowPlaintext: true, IncludeExternalFiles: true, JSON: true,
	}, &out); err != nil {
		t.Fatalf("create: %v", err)
	}
	var created struct {
		Warnings []string `json:"warnings"`
	}
	if err := json.Unmarshal(out.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, w := range created.Warnings {
		if strings.Contains(w, "logging.file") {
			found = true
		}
	}
	if !found {
		t.Fatalf("create --json 应输出 logging.file 排除告警: %v", created.Warnings)
	}
	archive2 := filepath.Join(base, "warn-text.tar.gz")
	out.Reset()
	if err := runBackupCreate(context.Background(), cfgPath, backupCreateOptions{
		Profile: "full", Output: archive2, Offline: true, AllowPlaintext: true, IncludeExternalFiles: true,
	}, &out); err != nil {
		t.Fatalf("create text: %v", err)
	}
	if !strings.Contains(out.String(), "warning:") || !strings.Contains(out.String(), "logging.file") {
		t.Fatalf("create 文本输出应包含 warning: %s", out.String())
	}
}

func TestBackupCLI_CreateWithVerifySelfCheck(t *testing.T) {
	t.Parallel()
	root, cfgPath := writeBackupFixture(t)
	base := filepath.Dir(root)
	archive := filepath.Join(base, "verified.tar.gz")
	var out bytes.Buffer
	if err := runBackupCreate(context.Background(), cfgPath, backupCreateOptions{
		Profile: "full", Output: archive, Offline: true, AllowPlaintext: true, Verify: true, JSON: true,
	}, &out); err != nil {
		t.Fatalf("create verify: %v", err)
	}
	if _, err := os.Stat(archive + ".sha256"); err != nil {
		t.Fatalf("sidecar: %v", err)
	}
	// 加密路径同样自检通过
	keyPath := filepath.Join(base, "key.bin")
	if err := os.WriteFile(keyPath, bytes.Repeat([]byte{7}, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	archive2 := filepath.Join(base, "verified-enc.tar.gz")
	out.Reset()
	if err := runBackupCreate(context.Background(), cfgPath, backupCreateOptions{
		Profile: "full", Output: archive2, Offline: true, EncryptKeyFile: keyPath, Verify: true,
	}, &out); err != nil {
		t.Fatalf("create encrypted verify: %v", err)
	}
	if _, err := os.Stat(archive2 + ".sha256"); err != nil {
		t.Fatalf("encrypted sidecar: %v", err)
	}
}

func TestFinalizeBackupArchive_VerifyFailureRemovesArchive(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	archive := filepath.Join(base, "broken.tar.gz")
	if err := os.WriteFile(archive, []byte("not a valid archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := finalizeBackupArchive(archive, "deadbeef", nil, true, nil)
	if err == nil || !strings.Contains(err.Error(), "归档创建后自检失败") {
		t.Fatalf("自检失败应返回错误, got %v", err)
	}
	if _, serr := os.Stat(archive); !os.IsNotExist(serr) {
		t.Fatalf("自检失败应删除归档: %v", serr)
	}
	if _, serr := os.Stat(archive + ".sha256"); !os.IsNotExist(serr) {
		t.Fatalf("自检失败不应写 sidecar: %v", serr)
	}
}
