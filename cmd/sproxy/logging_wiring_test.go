// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// logging_wiring_test.go 锁定装配层日志接线：启动期 fail-closed、SIGHUP 热重载
// 保留原管线、以及「配了 logging.file 后日志真的落盘」这一核心诉求。
package main

import (
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/internal/logging"
	"github.com/cocomhub/sproxy/pkg/server"
	"github.com/cocomhub/sproxy/pkg/server/config"
)

// TestInitLoggerStrict_WritesFile 锁定「配了 logging.file ⇒ 日志落盘」。
func TestInitLoggerStrict_WritesFile(t *testing.T) {
	// sproxy:serial: 写进程全局日志管线句柄与 slog 默认 logger（共享全局，见 tsv/文档登记）
	// 先取 TempDir 再注册清理：t.Cleanup 是 LIFO，TempDir 的清理必须**最后**跑
	// （否则 Windows 上文件仍被占用，目录删除失败——实测）。
	path := filepath.Join(t.TempDir(), "logs", "sproxy.log")
	prevDefault := slog.Default()
	t.Cleanup(func() {
		slog.SetDefault(prevDefault)
		closeLoggerManager()
	})
	cfg := server.Default()
	cfg.Logging = config.LoggingConfig{Level: "info", Format: "text", File: path}

	logger, err := initLoggerStrict(cfg)
	if err != nil {
		t.Fatalf("initLoggerStrict: %v", err)
	}
	logger.Info("落盘接线", "k", "v")

	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取日志文件: %v", err)
	}
	if !strings.Contains(string(b), "落盘接线") {
		t.Fatalf("日志未落盘，内容=%q", string(b))
	}
}

// TestInitLoggerStrict_FailClosed 锁定「日志文件不可打开 ⇒ 返回错误拒绝启动」。
func TestInitLoggerStrict_FailClosed(t *testing.T) {
	// 可并行：失败路径在 setLoggerManager / slog.SetDefault 之前就返回，
	// 不触碰任何进程全局状态（无需清理钩子）。
	t.Parallel()
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	cfg := server.Default()
	cfg.Logging.File = filepath.Join(blocker, "sub", "x.log")

	if _, err := initLoggerStrict(cfg); err == nil {
		t.Fatal("日志文件不可创建时应拒绝启动（fail-closed）")
	}
}

// TestInitLogger_HotReloadKeepsOldPipeline 锁定热重载容错：新配置非法/不可打开时
// **保留原管线**，不让正在运行的进程把日志打回终端。
func TestInitLogger_HotReloadKeepsOldPipeline(t *testing.T) {
	// sproxy:serial: 设置进程默认 logger 与全局日志管线句柄（共享全局）
	first := filepath.Join(t.TempDir(), "first.log")
	cfg := server.Default()
	cfg.Logging = config.LoggingConfig{File: first}
	if _, err := initLoggerStrict(cfg); err != nil {
		t.Fatalf("initLoggerStrict: %v", err)
	}
	t.Cleanup(closeLoggerManager)
	cur := currentLoggerManager()
	if cur == nil {
		t.Fatal("管线句柄未登记")
	}

	// 第二次配置指向不可创建的目录 ⇒ 必须失败但**不替换**现有管线。
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	bad := server.Default()
	bad.Logging.File = filepath.Join(blocker, "sub", "x.log")
	got := initLogger(bad)
	if got == nil {
		t.Fatal("initLogger 在失败时应返回现有 logger（不能返回 nil）")
	}
	if currentLoggerManager() != cur {
		t.Fatal("热重载失败后管线被替换（应保留原管线）")
	}
	if opt := cur.Options(); opt.File != first {
		t.Fatalf("管线落点被改动：%q → %q", first, opt.File)
	}
}

// TestLogManagerAdapter_Apply 锁定适配层把配置正确翻译成管线参数。
func TestLogManagerAdapter_Apply(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	m, err := logging.New(logging.Options{})
	if err != nil {
		t.Fatalf("logging.New: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	a := logManagerAdapter{m: m}
	target := filepath.Join(dir, "adapted.log")
	if applyErr := a.Apply(config.LoggingConfig{Level: "debug", Format: "json", File: target, MaxSize: 1 << 20, MaxArchives: 2, KeepStdout: false, Compress: true}); applyErr != nil {
		t.Fatalf("Apply: %v", applyErr)
	}
	opt := m.Options()
	if opt.File != target || opt.MaxArchives != 2 || !opt.Compress || opt.Format != "json" {
		t.Fatalf("参数翻译错误：%+v", opt)
	}
	if a.LevelName() != "debug" {
		t.Fatalf("LevelName = %q, want debug", a.LevelName())
	}
}

// TestInitLoggerStrict_BridgesStdLog 锁定**装配期**必须接管 std log：
// `net/http` 的 panic 堆栈、第三方库日志都走 std log；不桥接则配了 logging.file
// 之后崩溃现场仍只在 stderr（实测）。
func TestInitLoggerStrict_BridgesStdLog(t *testing.T) {
	// 串行 + 恢复：会改进程级 std log 与全局管线句柄。
	// 顺序要紧：**先**取 TempDir 再注册清理（t.Cleanup 是 LIFO，TempDir 的删除必须最后跑）。
	path := filepath.Join(t.TempDir(), "bridge.log")
	prevOut, prevFlags := log.Writer(), log.Flags()
	prevDefault := slog.Default()
	t.Cleanup(func() {
		// 先把 std log 从「写文件」的桥接端换走，再关文件（否则 Windows 上句柄仍占用，
		// TempDir 清理失败 —— 实测）。
		log.SetOutput(prevOut)
		log.SetFlags(prevFlags)
		slog.SetDefault(prevDefault)
		closeLoggerManager()
	})
	cfg := server.Default()
	cfg.Logging = config.LoggingConfig{Level: "info", File: path}
	if _, err := initLoggerStrict(cfg); err != nil {
		t.Fatalf("initLoggerStrict: %v", err)
	}

	log.Print("std-log-through-pipeline")

	b, rerr := os.ReadFile(path)
	if rerr != nil {
		t.Fatalf("读取日志文件: %v", rerr)
	}
	if !strings.Contains(string(b), "std-log-through-pipeline") {
		t.Fatalf("装配期未接管 std log（行未落盘）：\n%s", string(b))
	}
}
