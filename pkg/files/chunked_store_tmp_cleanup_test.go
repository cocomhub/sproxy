// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestNewUploadStore_CleansOrphanPersistTemps 钉住启动期清理 #2158 引入的 baseDir 点临时文件：
// 崩溃遗留的 .session.json.tmp* 不会被 recoverSessions（只扫目录）处理，必须显式清理。
func TestNewUploadStore_CleansOrphanPersistTemps(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	orphan := filepath.Join(dir, ".session.json.tmp-orphan")
	if err := os.WriteFile(orphan, []byte("stale"), 0o600); err != nil {
		t.Fatalf("write orphan: %v", err)
	}
	us, err := NewUploadStore(dir, time.Hour, nil)
	if err != nil {
		t.Fatalf("NewUploadStore: %v", err)
	}
	t.Cleanup(us.Stop)
	if _, serr := os.Stat(orphan); !os.IsNotExist(serr) {
		t.Fatalf("启动应清理遗留临时文件, stat err=%v", serr)
	}
}
