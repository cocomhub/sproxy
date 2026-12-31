// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

type faultRestoreFixture struct {
	base, target, cfgOut, journal string
	oldCfg                        []byte
}

func prepareFaultRestoreFixture(t *testing.T) faultRestoreFixture {
	t.Helper()
	base := canonicalRootPath(t.TempDir())
	srcRoot := filepath.Join(base, "src-data")
	mustMkdir(t, filepath.Join(srcRoot, "alice", "user"))
	mustWrite(t, filepath.Join(srcRoot, "alice", "user", "a.txt"), []byte("archive-content"))
	_ = buildTestArchive(t, srcRoot, []byte("storage_root: "+srcRoot+"\n"))
	target := filepath.Join(base, "restore-data")
	mustMkdir(t, filepath.Join(target, "alice", "user"))
	mustWrite(t, filepath.Join(target, "alice", "user", "a.txt"), []byte("old-target-content"))
	cfgOut := filepath.Join(base, "sproxy.yaml")
	oldCfg := []byte("storage_root: /old-config\n")
	mustWrite(t, cfgOut, oldCfg)
	return faultRestoreFixture{
		base: base, target: target, cfgOut: cfgOut,
		journal: filepath.Join(base, "restore-journal.json"), oldCfg: oldCfg,
	}
}

func assertFaultRestoreRolledBack(t *testing.T, f faultRestoreFixture) {
	t.Helper()
	if got, err := os.ReadFile(filepath.Join(f.target, "alice", "user", "a.txt")); err != nil || string(got) != "old-target-content" {
		t.Fatalf("失败后旧数据应保持: err=%v body=%q", err, got)
	}
	if got, err := os.ReadFile(f.cfgOut); err != nil || !bytes.Equal(got, f.oldCfg) {
		t.Fatalf("失败后旧配置应保持: err=%v body=%q", err, got)
	}
	if _, err := os.Stat(f.journal); !os.IsNotExist(err) {
		t.Fatalf("失败回滚后 journal 应删除: %v", err)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(f.base, ".sproxy-restore-*")); len(leftovers) != 0 {
		t.Fatalf("失败回滚后不应残留 staging: %v", leftovers)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(f.base, "*.pre-restore-*")); len(leftovers) != 0 {
		t.Fatalf("失败回滚后应恢复并清理 pre-restore: %v", leftovers)
	}
}

func TestApplyRestore_InjectedENOSPCAndEIO(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		hook func(f faultRestoreFixture) restoreHooks
		want error
	}{
		{
			name: "config_stage_enospc",
			want: syscall.ENOSPC,
			hook: func(f faultRestoreFixture) restoreHooks {
				return restoreHooks{failWrite: func(p string) error {
					if strings.Contains(filepath.Base(p), ".sproxy-restore-config-") {
						return syscall.ENOSPC
					}
					return nil
				}}
			},
		},
		{
			name: "journal_initial_eio",
			want: syscall.EIO,
			hook: func(f faultRestoreFixture) restoreHooks {
				return restoreHooks{failWrite: func(p string) error {
					if p == f.journal {
						return syscall.EIO
					}
					return nil
				}}
			},
		},
		{
			name: "journal_transition_enospc",
			want: syscall.ENOSPC,
			hook: func(f faultRestoreFixture) restoreHooks {
				writes := 0
				return restoreHooks{failWrite: func(p string) error {
					if p != f.journal {
						return nil
					}
					writes++
					if writes >= 3 {
						return syscall.ENOSPC
					}
					return nil
				}}
			},
		},
		{
			name: "promote_old_config_enospc",
			want: syscall.ENOSPC,
			hook: func(f faultRestoreFixture) restoreHooks {
				return restoreHooks{failRename: func(oldPath, newPath string) error {
					if oldPath == f.cfgOut && strings.Contains(filepath.Base(newPath), ".pre-restore-") {
						return syscall.ENOSPC
					}
					return nil
				}}
			},
		},
		{
			name: "promote_new_config_eio",
			want: syscall.EIO,
			hook: func(f faultRestoreFixture) restoreHooks {
				return restoreHooks{failRename: func(oldPath, newPath string) error {
					if strings.Contains(filepath.Base(oldPath), ".sproxy-restore-config-") && newPath == f.cfgOut {
						return syscall.EIO
					}
					return nil
				}}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := prepareFaultRestoreFixture(t)
			archive := filepath.Join(f.base, "src.tar.gz")
			_, err := applyRestoreWithHooks(context.Background(), archive, RestoreOptions{
				TargetMap:   map[string]string{"storage": f.target},
				ConfigOut:   f.cfgOut,
				JournalPath: f.journal,
				Force:       true,
			}, tc.hook(f))
			if err == nil || !errors.Is(err, tc.want) {
				t.Fatalf("错误应匹配 %v，got %v", tc.want, err)
			}
			assertFaultRestoreRolledBack(t, f)
		})
	}
}

func TestApplyRestore_JournalRemoveEIOReportsWarning(t *testing.T) {
	t.Parallel()
	f := prepareFaultRestoreFixture(t)
	archive := filepath.Join(f.base, "src.tar.gz")
	report, err := applyRestoreWithHooks(context.Background(), archive, RestoreOptions{
		TargetMap:   map[string]string{"storage": f.target},
		ConfigOut:   f.cfgOut,
		JournalPath: f.journal,
		Force:       true,
	}, restoreHooks{failRemove: func(p string) error {
		if p == f.journal {
			return syscall.EIO
		}
		return nil
	}})
	if err != nil {
		t.Fatalf("journal 删除失败应作为 warning 不阻断成功: %v", err)
	}
	if report == nil || len(report.Warnings) == 0 {
		t.Fatalf("应记录清理 journal 失败 warning: %+v", report)
	}
	if got, rerr := os.ReadFile(filepath.Join(f.target, "alice", "user", "a.txt")); rerr != nil || string(got) != "archive-content" {
		t.Fatalf("新数据应已恢复: err=%v body=%q", rerr, got)
	}
	if _, serr := os.Stat(f.journal); serr != nil {
		t.Fatalf("journal 删除被注入失败后应仍存在: %v", serr)
	}
}

func TestApplyRestore_InjectedExtractAndSyncFailures(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		skipWin bool
		want    error
		hook    func(f faultRestoreFixture) restoreHooks
	}{
		{
			name: "extract_write_enospc",
			want: syscall.ENOSPC,
			hook: func(f faultRestoreFixture) restoreHooks {
				return restoreHooks{failExtractWrite: func(rel string) error {
					if rel == "alice/user/a.txt" {
						return syscall.ENOSPC
					}
					return nil
				}}
			},
		},
		{
			name: "file_sync_eio",
			want: syscall.EIO,
			hook: func(f faultRestoreFixture) restoreHooks {
				return restoreHooks{failFileSync: func(rel string) error {
					if rel == "alice/user/a.txt" {
						return syscall.EIO
					}
					return nil
				}}
			},
		},
		{
			name:    "dir_sync_eio",
			skipWin: true,
			want:    syscall.EIO,
			hook: func(f faultRestoreFixture) restoreHooks {
				return restoreHooks{failSync: func(path string) error {
					if strings.Contains(path, ".sproxy-restore-") {
						return syscall.EIO
					}
					return nil
				}}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.skipWin && runtime.GOOS == "windows" {
				t.Skip("Windows 目录 fsync 不支持")
			}
			f := prepareFaultRestoreFixture(t)
			archive := filepath.Join(f.base, "src.tar.gz")
			_, err := applyRestoreWithHooks(context.Background(), archive, RestoreOptions{
				TargetMap:   map[string]string{"storage": f.target},
				ConfigOut:   f.cfgOut,
				JournalPath: f.journal,
				Force:       true,
			}, tc.hook(f))
			if err == nil || !errors.Is(err, tc.want) {
				t.Fatalf("错误应匹配 %v，got %v", tc.want, err)
			}
			assertFaultRestoreRolledBack(t, f)
		})
	}
}

func TestApplyRestore_RollbackFailureKeepsJournalForRecover(t *testing.T) {
	t.Parallel()
	f := prepareFaultRestoreFixture(t)
	archive := filepath.Join(f.base, "src.tar.gz")
	hooks := restoreHooks{failRename: func(oldPath, newPath string) error {
		if oldPath == f.cfgOut && strings.Contains(filepath.Base(newPath), ".pre-restore-") {
			return syscall.ENOSPC
		}
		if strings.Contains(filepath.Base(oldPath), ".pre-restore-") && newPath == f.target {
			return syscall.EIO
		}
		return nil
	}}
	_, err := applyRestoreWithHooks(context.Background(), archive, RestoreOptions{
		TargetMap:   map[string]string{"storage": f.target},
		ConfigOut:   f.cfgOut,
		JournalPath: f.journal,
		Force:       true,
	}, hooks)
	if err == nil || !errors.Is(err, syscall.ENOSPC) || !strings.Contains(err.Error(), "自动回滚失败，已保留 journal") {
		t.Fatalf("回滚失败应返回保留 journal 错误，got %v", err)
	}
	if _, serr := os.Stat(f.journal); serr != nil {
		t.Fatalf("回滚失败后必须保留 journal: %v", serr)
	}
	if err := RecoverRestoreJournal(f.journal); err != nil {
		t.Fatalf("故障解除后 recover 应成功: %v", err)
	}
	if got, rerr := os.ReadFile(filepath.Join(f.target, "alice", "user", "a.txt")); rerr != nil || string(got) != "old-target-content" {
		t.Fatalf("recover 后旧数据应恢复: err=%v body=%q", rerr, got)
	}
	if got, rerr := os.ReadFile(f.cfgOut); rerr != nil || !bytes.Equal(got, f.oldCfg) {
		t.Fatalf("recover 后旧配置应恢复: err=%v body=%q", rerr, got)
	}
	if _, serr := os.Stat(f.journal); !os.IsNotExist(serr) {
		t.Fatalf("recover 后 journal 应删除: %v", serr)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(f.base, ".sproxy-restore-*")); len(leftovers) != 0 {
		t.Fatalf("recover 后不应残留 staging: %v", leftovers)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(f.base, "*.pre-restore-*")); len(leftovers) != 0 {
		t.Fatalf("recover 后不应残留 pre-restore: %v", leftovers)
	}
}
