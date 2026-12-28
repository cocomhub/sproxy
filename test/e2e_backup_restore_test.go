// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package sproxy_test

import (
	"bytes"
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
	baseURL := "http://" + addr
	client := &http.Client{Timeout: time.Second, Transport: netutil.IsolatedTransport()}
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
	if err := os.WriteFile(configPath, cfgWithRoot, 0o600); err != nil {
		t.Fatal(err)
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
		"--keep-unknown",
	)

	newBaseURL, stopRestored := startRestoredServer(t, bin, newConfig)
	defer stopRestored()
	dlStatus, _, dlBody := downloadFile(t, newBaseURL, "backup-e2e.txt")
	if dlStatus != http.StatusOK || !bytes.Equal(dlBody, content) {
		t.Fatalf("恢复后下载内容不符: status=%d body=%q", dlStatus, dlBody)
	}
}
