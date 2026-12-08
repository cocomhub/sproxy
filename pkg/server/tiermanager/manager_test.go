// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package tiermanager

import (
	"io"

	"log/slog"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/config"
)

// TestShouldDowngradeFile 锁定降级阈值判定（两侧边界都要断言，防 `>` 写成 `>=`）。
func TestShouldDowngradeFile(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	old := FileEntry{RelName: "a.mp4", Size: 2048, MTime: now.Add(-2 * time.Hour)}
	fresh := FileEntry{RelName: "b.mp4", Size: 2048, MTime: now.Add(-10 * time.Minute)}
	small := FileEntry{RelName: "c.txt", Size: 16, MTime: now.Add(-2 * time.Hour)}

	cases := []struct {
		name          string
		f             FileEntry
		maxAge        time.Duration
		minSize       config.ByteSize
		wantDowngrade bool
	}{
		{"龄+大小均达（都 >0）", old, time.Hour, 1024, true},
		{"龄未达 ⇒ 不降级（差 1s）", FileEntry{MTime: now.Add(-time.Hour + time.Second), Size: 2048}, time.Hour, 1024, false},
		{"恰等于阈值 ⇒ 降级（判据是 >= 而非 >）", FileEntry{MTime: now.Add(-time.Hour), Size: 1024}, time.Hour, 1024, true},
		{"太小 ⇒ 不降级", small, time.Hour, 1024, false},
		{"龄为 0 = 不限龄", fresh, 0, 1024, true},
		{"大小为 0 = 不限大小", small, 0, 0, true},
		{"阈值为 0 全通过", fresh, 0, 0, true},
	}
	for _, c := range cases {
		if got := shouldDowngradeFile(c.f, c.maxAge, c.minSize, now); got != c.wantDowngrade {
			t.Errorf("%s: shouldDowngradeFile=%v want %v", c.name, got, c.wantDowngrade)
		}
	}
}

// TestManager_NilDepsFailClosed 锁定零值 Deps 下不 panic 且 fail-closed（不迁移）。
func TestManager_NilDepsFailClosed(t *testing.T) {
	t.Parallel()
	m := New(Deps{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}, time.Minute)
	if m == nil {
		t.Fatal("New 必须返回非 nil Manager")
	}
	// 卷集未装配 ⇒ 扫描直接返回（不 panic）。
	m.ScanOnce()
	m.Close()
}
