// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package sproxy_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

func runBackupCLIWithEnv(t *testing.T, bin string, extraEnv []string, args ...string) string {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Env = append(e2eServerEnv(), extraEnv...)
	cmd.Dir = e2eModuleRoot()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("sproxy %v 失败: %v\n%s", args, err, out)
	}
	return string(out)
}

func runBackupCLIExpectFail(t *testing.T, bin string, args ...string) string {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Env = e2eServerEnv()
	cmd.Dir = e2eModuleRoot()
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("sproxy %v 应失败但成功:\n%s", args, out)
	}
	return string(out)
}

type backupCacheFixture struct {
	base, storage, cacheDir, configPath string
}

func newBackupCacheFixture(t *testing.T, withAwaiting bool) backupCacheFixture {
	t.Helper()
	base := t.TempDir()
	storage := filepath.Join(base, "storage")
	cacheDir := filepath.Join(base, "cache 缓存")
	if err := os.MkdirAll(filepath.Join(storage, "meta", "cache"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}
	store, err := cache.OpenStore(filepath.Join(storage, "meta", "cache", "pool.json"))
	if err != nil {
		t.Fatal(err)
	}
	pool, err := cache.Open(cache.Config{
		Storages:      []cache.Storage{{Index: 0, Root: cacheDir, MaxBytes: 1 << 30}},
		Store:         store,
		Watermark:     0.9,
		MaxEntryBytes: 1 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	commit := func(path, payload string, state cache.State) {
		ref := cache.EntryRef{Owner: "alice", Volume: "mydisk", Path: path}
		h, berr := pool.BeginWrite(ref, int64(len(payload)))
		if berr != nil {
			t.Fatal(berr)
		}
		if _, werr := h.Write([]byte(payload)); werr != nil {
			h.Abort()
			t.Fatal(werr)
		}
		if cerr := h.Commit(int64(len(payload)), state); cerr != nil {
			t.Fatal(cerr)
		}
	}
	if withAwaiting {
		commit("alice/user/sample-pending.txt", "pending-e2e-content", cache.StateAwaitingUpload)
	}
	commit("alice/user/sample-clean.txt", "clean-e2e-content", cache.StateClean)
	if ferr := store.Flush(); ferr != nil {
		t.Fatal(ferr)
	}
	if cerr := pool.Close(); cerr != nil {
		t.Fatal(cerr)
	}
	cfgPath := filepath.Join(base, "sproxy.yaml")
	cfg := "config_version: 1\nstorage_root: " + storage + "\ntls:\n  enabled: false\ncache_pools:\n  - name: pool\n    storages:\n      - path: " + cacheDir + "\n"
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return backupCacheFixture{base: base, storage: storage, cacheDir: cacheDir, configPath: cfgPath}
}

func TestE2E_BackupCacheScopePending(t *testing.T) {
	t.Parallel()
	f := newBackupCacheFixture(t, true)
	bin := e2eBinPath(t, "cmd/sproxy")
	archive := filepath.Join(f.base, "pending-e2e.tar.gz")
	runBackupCLI(t, bin, "backup", "create", "--config", f.configPath, "--output", archive,
		"--offline", "--allow-plaintext", "--cache-scope", "pending")
	newBase := filepath.Join(f.base, "restored")
	newConfig := filepath.Join(newBase, "sproxy.yaml")
	runBackupCLI(t, bin, "restore", "apply", "--archive", archive, "--target-base", newBase,
		"--config-out", newConfig, "--journal", filepath.Join(newBase, "journal.json"), "--offline")
	cacheOut := filepath.Join(newBase, "cache", "pool-0")
	if data, err := os.ReadFile(filepath.Join(cacheOut, "mydisk", "alice", "user", "sample-pending.txt")); err != nil || string(data) != "pending-e2e-content" {
		t.Fatalf("pending 缓存文件未恢复: %v %q", err, data)
	}
	if _, err := os.Stat(filepath.Join(cacheOut, "mydisk", "alice", "user", "sample-clean.txt")); !os.IsNotExist(err) {
		t.Fatalf("pending scope 不应恢复 clean 缓存: %v", err)
	}
	_, stop := startRestoredServer(t, bin, newConfig)
	defer stop()
}

func TestE2E_BackupCacheScopeConfig(t *testing.T) {
	t.Parallel()
	withPending := newBackupCacheFixture(t, true)
	bin := e2eBinPath(t, "cmd/sproxy")
	rejectOutput := runBackupCLIExpectFail(t, bin, "backup", "create", "--config", withPending.configPath,
		"--output", filepath.Join(withPending.base, "reject.tar.gz"), "--offline", "--allow-plaintext", "--cache-scope", "config")
	if !strings.Contains(rejectOutput, "cache-scope=config") {
		t.Fatalf("config scope 存在 awaiting 应拒绝: %s", rejectOutput)
	}
	cleanOnly := newBackupCacheFixture(t, false)
	archive := filepath.Join(cleanOnly.base, "config-e2e.tar.gz")
	runBackupCLI(t, bin, "backup", "create", "--config", cleanOnly.configPath, "--output", archive,
		"--offline", "--allow-plaintext", "--cache-scope", "config")
	newBase := filepath.Join(cleanOnly.base, "restored")
	runBackupCLI(t, bin, "restore", "apply", "--archive", archive, "--target-base", newBase,
		"--config-out", filepath.Join(newBase, "sproxy.yaml"), "--journal", filepath.Join(newBase, "journal.json"), "--offline")
	if _, err := os.Stat(filepath.Join(newBase, "cache", "pool-0", "mydisk", "alice", "user", "sample-clean.txt")); !os.IsNotExist(err) {
		t.Fatalf("config scope 不应恢复缓存物理内容: %v", err)
	}
}

func TestE2E_BackupDarwinPreflightCollision(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("需大小写敏感 Linux 文件系统构造 A/a 冲突文件")
	}
	base := t.TempDir()
	storage := filepath.Join(base, "storage")
	if err := os.MkdirAll(storage, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(storage, "sample-a.txt"), []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(storage, "SAMPLE-A.txt"), []byte("A"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(base, "sproxy.yaml")
	if err := os.WriteFile(cfgPath, []byte("config_version: 1\nstorage_root: "+storage+"\ntls:\n  enabled: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := e2eBinPath(t, "cmd/sproxy")
	archive := filepath.Join(base, "case-collision.tar.gz")
	runBackupCLI(t, bin, "backup", "create", "--config", cfgPath, "--output", archive, "--offline", "--allow-plaintext")
	out := runBackupCLIExpectFail(t, bin, "restore", "plan", "--archive", archive,
		"--target-base", filepath.Join(base, "new"), "--target-os", "darwin",
		"--config-out", filepath.Join(base, "restored.yaml"), "--journal", filepath.Join(base, "journal.json"))
	if !strings.Contains(out, "大小写冲突") {
		t.Fatalf("darwin 预检应拒绝大小写冲突: %s", out)
	}
}

func TestE2E_BackupPathEnvFileAndEnvPrecedence(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	fileBase := filepath.Join(base, "file base")
	envBase := filepath.Join(base, "env base")
	fileCache := filepath.Join(base, "file cache")
	envCache := filepath.Join(base, "env cache")
	if err := os.MkdirAll(filepath.Join(fileBase, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(envBase, "data", "alice", "user"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fileBase, "data", "wrong.txt"), []byte("file-value-should-lose"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(envBase, "data", "alice", "user", "sample-env.txt"), []byte("env-content"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(fileCache, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(envCache, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgDir := filepath.Join(base, "config")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	pathsFile := filepath.Join(cfgDir, "sproxy.paths.env")
	pathsContent := "BASE_DIR=\"" + fileBase + "\"\nCACHE_ROOT=\"" + fileCache + "\"\n"
	if err := os.WriteFile(pathsFile, []byte(pathsContent), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(cfgDir, "sproxy.yaml")
	cfg := strings.Join([]string{
		"config_version: 1",
		"base_dir: ${BASE_DIR}",
		"storage_root: data",
		"tls:",
		"  enabled: false",
		"cache_pools:",
		"  - name: pool",
		"    storages:",
		"      - path: ${CACHE_ROOT}",
		"",
	}, "\n")
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := e2eBinPath(t, "cmd/sproxy")
	envExtra := []string{
		"SPROXY_PATH_BASE_DIR=" + envBase,
		"SPROXY_PATH_CACHE_ROOT=" + envCache,
	}
	archive := filepath.Join(base, "env-precedence.tar.gz")
	runBackupCLIWithEnv(t, bin, envExtra, "backup", "create", "--config", cfgPath, "--output", archive,
		"--offline", "--allow-plaintext")
	newBase := filepath.Join(base, "restored base")
	newConfig := filepath.Join(newBase, "sproxy.yaml")
	newPaths := filepath.Join(newBase, "sproxy.paths.yaml")
	runBackupCLI(t, bin, "restore", "apply", "--archive", archive,
		"--target-base", newBase, "--portable-config", "--paths-out", newPaths,
		"--config-out", newConfig, "--journal", filepath.Join(newBase, "journal.json"), "--offline")
	if data, err := os.ReadFile(filepath.Join(newBase, "data", "alice", "user", "sample-env.txt")); err != nil || string(data) != "env-content" {
		t.Fatalf("SPROXY_PATH_* 应覆盖 .env 文件: %v %q", err, data)
	}
	if _, err := os.Stat(filepath.Join(newBase, "data", "wrong.txt")); !os.IsNotExist(err) {
		t.Fatalf(".env 文件值不应生效: %v", err)
	}
	rawCfg, err := os.ReadFile(newConfig)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawCfg), "base_dir: ${BASE_DIR}") || !strings.Contains(string(rawCfg), "path: ${CACHE_ROOT}") {
		t.Fatalf("portable 模板未保留: %s", rawCfg)
	}
	if _, err := os.Stat(newPaths); err != nil {
		t.Fatalf("paths-out 应生成: %v", err)
	}
	_, stop := startRestoredServer(t, bin, newConfig)
	defer stop()
}
