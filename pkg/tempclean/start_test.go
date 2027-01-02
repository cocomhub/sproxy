// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package tempclean

// start_test.go 覆盖周期清理入口 `Start`（此前 0 覆盖）：启动立即跑一次、按间隔续跑、
// stop 幂等、ctx 取消停止；以及 interval/maxAge <= 0 的默认值分支与 logger=nil。
//
// 这些用例必须**重定向系统临时目录**（t.Setenv）才能安全驱动 CleanupStale（否则会扫真实
// %TEMP%）；按 R18 串行棘轮的豁免条件①（用例体内含 t.Setenv）自动识别为串行。

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/testutil"
)

// redirectTemp 把 os.TempDir 指向一个全新的临时目录。
// 注：调用方必须在**用例体内**直接出现 t.Setenv（串行棘轮按函数体文本扫描判定豁免）。
func redirectTempDir(t *testing.T) string {
	t.Helper()
	return t.TempDir()
}

// TestStart_ImmediateRunAndStopIdempotent 锁定 Start 的核心语义：
// **启动立即跑一次**（清理超龄孤儿并打 Info 日志）、`stop()` 幂等、stop 后不再清理。
func TestStart_ImmediateRunAndStopIdempotent(t *testing.T) {
	dir := redirectTempDir(t)
	t.Setenv("TMPDIR", dir)
	t.Setenv("TMP", dir)
	t.Setenv("TEMP", dir)
	// 造一个超龄孤儿：<Temp>/sproxy-secretdata-xyz（历史散落前缀，按自身 mtime 判定）。
	orphan := filepath.Join(dir, "sproxy-secretdata-abc")
	if err := os.Mkdir(orphan, 0o755); err != nil {
		t.Fatalf("Mkdir orphan: %v", err)
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(orphan, old, old); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}

	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	ctx := context.Background()
	stop := Start(ctx, logger, time.Hour, time.Hour)

	// 启动立即跑过一次 ⇒ 孤儿被清掉。
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatalf("Start 应立即清理超龄孤儿，stat=%v", err)
	}
	if !bytes.Contains(buf.Bytes(), []byte("tempclean: 已清理孤儿临时项")) {
		t.Errorf("清理后应打 Info 日志，got %q", buf.String())
	}
	// stop 幂等（重复调用不得 panic / 阻塞）。
	stop()
	stop()
}

// TestStart_PeriodicTickAndContextCancel 锁定周期 tick 分支与 ctx 取消停止：
// 间隔短于超龄阈值时，运行期新产生的超龄孤儿会被下一个 tick 清掉。
func TestStart_PeriodicTickAndContextCancel(t *testing.T) {
	dir := redirectTempDir(t)
	t.Setenv("TMPDIR", dir)
	t.Setenv("TMP", dir)
	t.Setenv("TEMP", dir)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stop := Start(ctx, nil, 10*time.Millisecond, time.Hour) // logger=nil 也必须安全
	defer stop()

	orphan := filepath.Join(dir, "multipart-123")
	if err := os.WriteFile(orphan, []byte("x"), 0o644); err != nil {
		t.Fatalf("WriteFile orphan: %v", err)
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(orphan, old, old); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}
	// 等下一个 tick 清掉它（统一等待助手，不裸 time.Sleep——R14 睡眠棘轮）。
	if !testutil.WaitForBool(testutil.ScaleTimeout(5*time.Second), func() bool {
		_, err := os.Stat(orphan)
		return os.IsNotExist(err)
	}) {
		t.Fatal("周期 tick 未在 5s 内清理孤儿")
	}
	// ctx 取消同样终止循环（defer cancel 后不再 panic/阻塞）。
	cancel()
	stop()
}

// TestStart_DefaultIntervalAndMaxAge 锁定 <=0 入参走默认值（interval→DefaultInterval、
// maxAge→DefaultMaxAge）且不 panic：默认 6h 阈值下刚建的文件不得被清掉。
func TestStart_DefaultIntervalAndMaxAge(t *testing.T) {
	dir := redirectTempDir(t)
	t.Setenv("TMPDIR", dir)
	t.Setenv("TMP", dir)
	t.Setenv("TEMP", dir)
	// 新建的（未超龄）孤儿：默认 6h 阈值下必须**保留**。
	fresh := filepath.Join(dir, "sproxy-client")
	if err := os.Mkdir(fresh, 0o755); err != nil {
		t.Fatalf("Mkdir fresh: %v", err)
	}
	inner := filepath.Join(fresh, "recent.tmp")
	if err := os.WriteFile(inner, []byte("x"), 0o644); err != nil {
		t.Fatalf("WriteFile inner: %v", err)
	}
	stop := Start(context.Background(), nil, 0, 0)
	defer stop()
	if _, err := os.Stat(inner); err != nil {
		t.Fatalf("未超龄的临时项不得被清掉: %v", err)
	}
}
