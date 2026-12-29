// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"

	"github.com/cocomhub/sproxy/pkg/leader"
)

// restorePlanLockPaths 返回一次恢复需要独占的逻辑路径（目标 root、配置输出、journal）。
func restorePlanLockPaths(plan *RestorePlan) []string {
	paths := []string{plan.JournalPath}
	if plan.ConfigOut != "" {
		paths = append(paths, plan.ConfigOut)
	}
	for _, r := range plan.Roots {
		if r.Target != "" {
			paths = append(paths, r.Target)
		}
	}
	return paths
}

// restoreJournalLockPaths 返回 journal 回滚需要独占的逻辑路径。
func restoreJournalLockPaths(journalPath string, j *RestoreJournal) []string {
	paths := []string{journalPath}
	if j.Config != nil && j.Config.Target != "" {
		paths = append(paths, j.Config.Target)
	}
	for i := range j.Targets {
		if j.Targets[i].Target != "" {
			paths = append(paths, j.Targets[i].Target)
		}
	}
	return paths
}

type restoreLockKey struct {
	canonical string
	display   string
}

// acquireRestoreLocks 为恢复操作获取进程级排他锁（按规范路径排序，避免多进程死锁）。
func acquireRestoreLocks(paths []string) ([]*leader.FileLock, error) {
	seen := make(map[string]struct{}, len(paths))
	keys := make([]restoreLockKey, 0, len(paths))
	for _, p := range paths {
		if p == "" {
			continue
		}
		canon := canonicalRootPath(p)
		if canon == "" {
			continue
		}
		if _, ok := seen[canon]; ok {
			continue
		}
		seen[canon] = struct{}{}
		keys = append(keys, restoreLockKey{canonical: canon, display: p})
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].canonical < keys[j].canonical })
	lockDir := filepath.Join(os.TempDir(), "sproxy-restore-locks")
	locks := make([]*leader.FileLock, 0, len(keys))
	for _, k := range keys {
		sum := sha256.Sum256([]byte(k.canonical))
		lockPath := filepath.Join(lockDir, hex.EncodeToString(sum[:16])+".lock")
		l, err := leader.AcquireFileLockNonBlocking(lockPath)
		if err != nil {
			releaseRestoreLocks(locks)
			if errors.Is(err, leader.ErrFileLockBusy) {
				return nil, fmt.Errorf("databackup: 恢复路径 %q 正在被另一个恢复操作占用", k.display)
			}
			return nil, fmt.Errorf("databackup: 获取恢复锁失败（%s）: %w", k.display, err)
		}
		locks = append(locks, l)
	}
	return locks, nil
}

func releaseRestoreLocks(locks []*leader.FileLock) {
	for _, lock := range slices.Backward(locks) {
		if lock != nil {
			_ = lock.Release()
		}
	}
}
