// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/testutil"
)

const (
	killHelperEnv       = "SPROXY_TEST_RESTORE_KILL_HELPER"
	killHelperArchive   = "SPROXY_TEST_RESTORE_KILL_ARCHIVE"
	killHelperTarget    = "SPROXY_TEST_RESTORE_KILL_TARGET"
	killHelperConfigOut = "SPROXY_TEST_RESTORE_KILL_CONFIG_OUT"
	killHelperJournal   = "SPROXY_TEST_RESTORE_KILL_JOURNAL"
	killHelperPhase     = "SPROXY_TEST_RESTORE_KILL_PHASE"
	killHelperMarker    = "SPROXY_TEST_RESTORE_KILL_MARKER"
)

type lockedTestBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedTestBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedTestBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestRestoreKillHelperProcess 仅作为真实 SIGKILL 注入的子进程入口：命中阶段写标记后永久阻塞。
func TestRestoreKillHelperProcess(t *testing.T) {
	t.Parallel()
	if os.Getenv(killHelperEnv) == "" {
		t.Skip("helper process only")
	}
	archive := os.Getenv(killHelperArchive)
	target := os.Getenv(killHelperTarget)
	configOut := os.Getenv(killHelperConfigOut)
	journal := os.Getenv(killHelperJournal)
	phase := os.Getenv(killHelperPhase)
	marker := os.Getenv(killHelperMarker)
	block := func() {
		_ = os.WriteFile(marker, []byte("blocked"), 0o600)
		select {}
	}
	isConfigOld := func(oldPath, newPath string) bool {
		return oldPath == configOut && strings.Contains(filepath.Base(newPath), ".pre-restore-")
	}
	isConfigStage := func(oldPath, newPath string) bool {
		return strings.Contains(filepath.Base(oldPath), ".sproxy-restore-config-") && newPath == configOut
	}
	hooks := restoreHooks{
		beforeRename: func(oldPath, newPath string) {
			switch phase {
			case "config_old_before":
				if isConfigOld(oldPath, newPath) {
					block()
				}
			case "config_promote_before":
				if isConfigStage(oldPath, newPath) {
					block()
				}
			}
		},
		afterRename: func(oldPath, newPath string) {
			switch phase {
			case "config_old_after":
				if isConfigOld(oldPath, newPath) {
					block()
				}
			case "config_promote_after":
				if isConfigStage(oldPath, newPath) {
					block()
				}
			}
		},
		beforeRemove: func(path string) {
			if phase == "journal_remove_before" && path == journal {
				block()
			}
		},
	}
	_, err := applyRestoreWithHooks(context.Background(), archive, RestoreOptions{
		TargetMap:   map[string]string{"storage": target},
		ConfigOut:   configOut,
		JournalPath: journal,
		Force:       true,
	}, hooks)
	if err != nil {
		t.Fatalf("helper restore failed: %v", err)
	}
	t.Fatalf("helper restore finished without hitting phase %q", phase)
}

func TestRestore_ConfigPromoteSIGKILLRecover(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{
		"config_old_before",
		"config_old_after",
		"config_promote_before",
		"config_promote_after",
		"journal_remove_before",
	} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			runConfigPromoteKillCase(t, phase)
		})
	}
}

func runConfigPromoteKillCase(t *testing.T, phase string) {
	t.Helper()
	base := canonicalRootPath(t.TempDir())
	srcRoot := filepath.Join(base, "src-data")
	mustMkdir(t, filepath.Join(srcRoot, "alice", "user"))
	mustWrite(t, filepath.Join(srcRoot, "alice", "user", "a.txt"), []byte("archive-content"))
	archive := buildTestArchive(t, srcRoot, []byte("storage_root: "+srcRoot+"\n"))
	target := filepath.Join(base, "restore-data")
	mustMkdir(t, filepath.Join(target, "alice", "user"))
	mustWrite(t, filepath.Join(target, "alice", "user", "a.txt"), []byte("old-target-content"))
	cfgOut := filepath.Join(base, "sproxy.yaml")
	oldCfg := []byte("storage_root: /old-config\n")
	mustWrite(t, cfgOut, oldCfg)
	journal := filepath.Join(base, "restore-journal.json")
	marker := filepath.Join(base, "phase.marker")

	cmd := exec.Command(os.Args[0], "-test.run=^TestRestoreKillHelperProcess$")
	cmd.Env = append(os.Environ(),
		killHelperEnv+"=1",
		killHelperArchive+"="+archive,
		killHelperTarget+"="+target,
		killHelperConfigOut+"="+cfgOut,
		killHelperJournal+"="+journal,
		killHelperPhase+"="+phase,
		killHelperMarker+"="+marker,
	)
	var out lockedTestBuffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper: %v", err)
	}
	reaped := false
	defer func() {
		if !reaped {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	testutil.WaitFor(t, testutil.ScaleTimeout(15*time.Second), func() bool {
		_, err := os.Stat(marker)
		return err == nil
	}, "helper 未命中阶段 "+phase+": "+out.String())
	if err := cmd.Process.Kill(); err != nil {
		t.Fatalf("kill helper: %v", err)
	}
	_ = cmd.Wait()
	reaped = true

	if err := RecoverRestoreJournal(journal); err != nil {
		t.Fatalf("restore recover after SIGKILL: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(target, "alice", "user", "a.txt")); err != nil || string(got) != "old-target-content" {
		t.Fatalf("恢复后旧数据应保持: err=%v body=%q", err, got)
	}
	if got, err := os.ReadFile(cfgOut); err != nil || !bytes.Equal(got, oldCfg) {
		t.Fatalf("恢复后旧配置应保持: err=%v body=%q", err, got)
	}
	if _, err := os.Stat(journal); !os.IsNotExist(err) {
		t.Fatalf("recover 应删除 journal: %v", err)
	}
	leftovers, _ := filepath.Glob(filepath.Join(base, ".sproxy-restore-*"))
	if len(leftovers) != 0 {
		t.Fatalf("recover 后不应残留 staging: %v", leftovers)
	}
	// 锁应已随子进程死亡释放，可重新 complete（覆盖旧目标/配置）。
	report, err := ApplyRestore(context.Background(), archive, RestoreOptions{
		TargetMap:   map[string]string{"storage": target},
		ConfigOut:   cfgOut,
		JournalPath: journal,
		Force:       true,
	})
	if err != nil {
		t.Fatalf("recover 后重新 apply 失败: %v", err)
	}
	if report == nil {
		t.Fatal("apply 应返回 report")
	}
	if got, err := os.ReadFile(filepath.Join(target, "alice", "user", "a.txt")); err != nil || string(got) != "archive-content" {
		t.Fatalf("重新 apply 后内容不符: err=%v body=%q", err, got)
	}
	if got, err := os.ReadFile(cfgOut); err != nil || !strings.Contains(string(got), target) {
		t.Fatalf("重新 apply 后配置未指向新 root: err=%v body=%q", err, got)
	}
}
