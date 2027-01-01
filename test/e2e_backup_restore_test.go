// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package sproxy_test

import (
	"bytes"
	"crypto/tls"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/netutil"
	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/testutil"
)

func runBackupCLI(t *testing.T, bin string, args ...string) string {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Env = e2eServerEnv()
	cmd.Dir = e2eModuleRoot()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("sproxy %v 失败: %v\n%s", args, err, out)
	}
	return string(out)
}

func startRestoredServer(t *testing.T, bin, configPath string) (string, func()) {
	t.Helper()
	return startRestoredServerMode(t, bin, configPath, false)
}

func startRestoredServerTLS(t *testing.T, bin, configPath string) (string, func()) {
	t.Helper()
	return startRestoredServerMode(t, bin, configPath, true)
}

func startRestoredServerMode(t *testing.T, bin, configPath string, useTLS bool) (string, func()) {
	t.Helper()
	addr := testutil.FreeLoopbackAddr(t)
	cmd := exec.Command(bin, "--config", configPath, "--addr", addr)
	cmd.Env = e2eServerEnv()
	cmd.Dir = e2eModuleRoot()
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("启动恢复后的 sproxy 失败: %v", err)
	}
	scheme := "http"
	if useTLS {
		scheme = "https"
	}
	baseURL := scheme + "://" + addr
	tr := netutil.IsolatedTransport()
	if useTLS {
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // 测试自签证书探测
	}
	client := &http.Client{Timeout: time.Second, Transport: tr}
	testutil.WaitFor(t, 30*time.Second, func() bool {
		resp, err := client.Get(baseURL + "/healthz")
		if err != nil {
			return false
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK && strings.TrimSpace(string(body)) == "OK"
	}, "恢复后的 sproxy 未就绪")
	cleanup := func() {
		if runtime.GOOS == "windows" {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			return
		}
		_ = cmd.Process.Signal(os.Interrupt)
		done := make(chan struct{})
		go func() { _ = cmd.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
		if t.Failed() {
			t.Logf("restored stdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
		}
	}
	return baseURL, cleanup
}

func TestE2E_BackupCreateRestoreAndRestart(t *testing.T) {
	t.Parallel()
	baseURL, storageRoot, _, stop := startSPROXYServe(t, sproxyServeOpts{})
	stopped := false
	stopOnce := func() {
		if !stopped {
			stop()
			stopped = true
		}
	}
	defer stopOnce()

	content := []byte("backup-e2e-content")
	status, body := uploadFile(t, baseURL, "backup-e2e.txt", content, map[string]string{
		"X-File-Checksum": sha256hex(content),
	})
	if status != http.StatusOK {
		t.Fatalf("上传失败: status=%d body=%s", status, body)
	}
	stopOnce()

	bin := e2eBinPath(t, "cmd/sproxy")
	configPath := filepath.Join(filepath.Dir(storageRoot), "sproxy.yaml")
	rawCfg, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	// 真实部署配置通常显式包含 storage_root；E2E 启动参数此前通过 CLI flag 注入，这里落回配置文件。
	cfgWithRoot := append(append([]byte(nil), rawCfg...), []byte("\nstorage_root: "+storageRoot+"\n")...)
	if werr := os.WriteFile(configPath, cfgWithRoot, 0o600); werr != nil {
		t.Fatal(werr)
	}

	archive := filepath.Join(filepath.Dir(storageRoot), "backup.tar.gz")
	runBackupCLI(t, bin, "backup", "create", "--config", configPath, "--output", archive, "--offline", "--allow-plaintext")
	runBackupCLI(t, bin, "backup", "verify", "--archive", archive)

	newStorage := filepath.Join(filepath.Dir(storageRoot), "restored-storage")
	newConfig := filepath.Join(filepath.Dir(storageRoot), "restored-sproxy.yaml")
	journal := filepath.Join(filepath.Dir(storageRoot), "restore-journal.json")
	runBackupCLI(t, bin, "restore", "apply",
		"--archive", archive,
		"--target-map", "storage="+newStorage,
		"--config-out", newConfig,
		"--journal", journal,
		"--offline",
	)

	newBaseURL, stopRestored := startRestoredServer(t, bin, newConfig)
	defer stopRestored()
	dlStatus, _, dlBody := downloadFile(t, newBaseURL, "backup-e2e.txt")
	if dlStatus != http.StatusOK || !bytes.Equal(dlBody, content) {
		t.Fatalf("恢复后下载内容不符: status=%d body=%q", dlStatus, dlBody)
	}
}

func sameRestoredFile(a, b string) bool {
	ai, aerr := os.Stat(a)
	bi, berr := os.Stat(b)
	return aerr == nil && berr == nil && os.SameFile(ai, bi)
}

func TestE2E_BackupExternalFilesTLSRestart(t *testing.T) {
	t.Parallel()
	_, storageRoot, certFile, stop := startSPROXYServe(t, sproxyServeOpts{tls: true})
	stop()
	baseDir := filepath.Dir(storageRoot)
	keyFile := filepath.Join(filepath.Dir(certFile), "key.pem")
	configPath := filepath.Join(baseDir, "sproxy.yaml")
	origCert, err := os.ReadFile(certFile)
	if err != nil {
		t.Fatal(err)
	}
	origKey, err := os.ReadFile(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	rawCfg, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	cfgWithRoot := append(append([]byte(nil), rawCfg...), []byte("\nstorage_root: "+storageRoot+"\n")...)
	if werr := os.WriteFile(configPath, cfgWithRoot, 0o600); werr != nil {
		t.Fatal(werr)
	}

	bin := e2eBinPath(t, "cmd/sproxy")
	archive := filepath.Join(baseDir, "external-tls-backup.tar.gz")
	runBackupCLI(t, bin, "backup", "create", "--config", configPath, "--output", archive, "--offline", "--allow-plaintext", "--include-external-files")
	runBackupCLI(t, bin, "backup", "verify", "--archive", archive)

	newStorage := filepath.Join(baseDir, "restored-ext-storage")
	newExt := filepath.Join(baseDir, "restored-ext-files")
	newConfig := filepath.Join(baseDir, "restored-ext-tls.yaml")
	journal := filepath.Join(baseDir, "restored-ext-journal.json")
	runBackupCLI(t, bin, "restore", "apply",
		"--archive", archive,
		"--target-map", "storage="+newStorage,
		"--target-map", "external_files="+newExt,
		"--config-out", newConfig,
		"--journal", journal,
		"--offline",
	)
	restoredCert := filepath.Join(newExt, "files", "0001")
	restoredKey := filepath.Join(newExt, "files", "0002")
	if data, cerr := os.ReadFile(restoredCert); cerr != nil || !bytes.Equal(data, origCert) {
		t.Fatalf("恢复证书内容不符: %v", cerr)
	}
	if data, kerr := os.ReadFile(restoredKey); kerr != nil || !bytes.Equal(data, origKey) {
		t.Fatalf("恢复私钥内容不符: %v", kerr)
	}
	restoredCfg, err := config.LoadConfig(newConfig)
	if err != nil {
		t.Fatalf("恢复配置应可加载: %v", err)
	}
	if !sameRestoredFile(restoredCfg.TLS.CertFile, restoredCert) || !sameRestoredFile(restoredCfg.TLS.KeyFile, restoredKey) {
		t.Fatalf("恢复配置未指向恢复后的外部文件: cert=%q key=%q", restoredCfg.TLS.CertFile, restoredCfg.TLS.KeyFile)
	}
	restoredBaseURL, stopRestored := startRestoredServerTLS(t, bin, newConfig)
	defer stopRestored()
	resp, err := (&http.Client{Timeout: 5 * time.Second, Transport: func() *http.Transport {
		tr := netutil.IsolatedTransport()
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // 测试自签证书探测
		return tr
	}()}).Get(restoredBaseURL + "/healthz")
	if err != nil {
		t.Fatalf("恢复 TLS 服务健康检查失败: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("恢复 TLS 服务 /healthz 状态异常: %d", resp.StatusCode)
	}
}

func TestE2E_BackupPortablePathMigration(t *testing.T) {
	t.Parallel()
	rootTmp := t.TempDir()
	oldBase := filepath.Join(rootTmp, "old base 路径")
	oldStorage := filepath.Join(oldBase, "data")
	oldExtVol := filepath.Join(oldBase, "extvol")
	if err := os.MkdirAll(filepath.Join(oldStorage, "alice", "user"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(oldExtVol, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldStorage, "alice", "user", "portable.txt"), []byte("portable-e2e-content"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldExtVol, "ext.txt"), []byte("external-volume-content"), 0o600); err != nil {
		t.Fatal(err)
	}
	pathsFile := filepath.Join(oldBase, "sproxy.paths.yaml")
	if err := os.WriteFile(pathsFile, []byte("variables:\n  BASE_DIR: "+oldBase+"\n  VOL_ROOT: "+oldExtVol+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(oldBase, "sproxy.yaml")
	cfg := strings.Join([]string{
		"config_version: 1",
		"base_dir: ${BASE_DIR}",
		"storage_root: data",
		"tls:",
		"  enabled: false",
		"volumes:",
		"  - name: main",
		"    root: data",
		"  - name: ext",
		"    type: local",
		"    root: ${VOL_ROOT}",
		"",
	}, "\n")
	if err := os.WriteFile(configPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := e2eBinPath(t, "cmd/sproxy")
	archive := filepath.Join(oldBase, "portable-e2e.tar.gz")
	runBackupCLI(t, bin, "backup", "create", "--config", configPath, "--output", archive, "--offline", "--allow-plaintext")
	newBase := filepath.Join(rootTmp, "new base 空间")
	newConfig := filepath.Join(newBase, "sproxy.yaml")
	newPaths := filepath.Join(newBase, "sproxy.paths.yaml")
	journal := filepath.Join(newBase, "restore-journal.json")
	runBackupCLI(t, bin, "restore", "apply",
		"--archive", archive,
		"--target-base", newBase,
		"--portable-config",
		"--paths-out", newPaths,
		"--config-out", newConfig,
		"--journal", journal,
		"--offline",
	)
	if data, err := os.ReadFile(filepath.Join(newBase, "data", "alice", "user", "portable.txt")); err != nil || string(data) != "portable-e2e-content" {
		t.Fatalf("恢复 storage 内容不符: %v %q", err, data)
	}
	if data, err := os.ReadFile(filepath.Join(newBase, "volumes", "ext", "ext.txt")); err != nil || string(data) != "external-volume-content" {
		t.Fatalf("恢复外部卷内容不符: %v %q", err, data)
	}
	rawCfg, err := os.ReadFile(newConfig)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawCfg), oldBase) ||
		!strings.Contains(string(rawCfg), "base_dir: ${BASE_DIR}") ||
		!strings.Contains(string(rawCfg), "storage_root: data") ||
		!strings.Contains(string(rawCfg), "root: ${VOL_ROOT}") {
		t.Fatalf("portable 恢复配置模板不符: %s", rawCfg)
	}
	if _, err := os.Stat(newPaths); err != nil {
		t.Fatalf("paths-out 应生成: %v", err)
	}
	baseURL, stop := startRestoredServer(t, bin, newConfig)
	defer stop()
	if baseURL == "" {
		t.Fatal("恢复服务未启动")
	}
}
