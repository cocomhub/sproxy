// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package logging

import (
	"errors"
	"io"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/testutil"
)

// syncBuffer 是并发安全的 buffer（Manager 由多 goroutine 写；测试读时不能数据竞争）。
type syncBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// readFile 读取落盘日志（测试辅助）。
func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取日志文件 %s: %v", path, err)
	}
	return string(b)
}

func TestNormalizeLevelAndFormat(t *testing.T) {
	t.Parallel()
	levels := map[string]string{
		"": "info", "bogus": "info", "INFO": "info",
		"debug": "debug", "warn": "warn", "error": "error", "info": "info",
	}
	for in, want := range levels {
		if got := NormalizeLevel(in); got != want {
			t.Errorf("NormalizeLevel(%q) = %q, want %q", in, got, want)
		}
	}
	formats := map[string]string{"": "text", "xml": "text", "json": "json", "text": "text"}
	for in, want := range formats {
		if got := NormalizeFormat(in); got != want {
			t.Errorf("NormalizeFormat(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestValidate 锁定配置校验的 fail-closed 语义（含「max_size>0 必须有归档份数上限」）。
func TestValidate(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		opts    Options
		wantErr bool
	}{
		{"默认零值合法", Options{}, false},
		{"合法完整配置", Options{Level: "debug", Format: "json", File: "/tmp/x.log", MaxSize: 1 << 20, MaxArchives: 3}, false},
		{"非法级别", Options{Level: "verbose"}, true},
		{"非法格式", Options{Format: "xml"}, true},
		{"负 max_size", Options{MaxSize: -1}, true},
		{"负 max_archives", Options{MaxArchives: -1}, true},
		{"轮转无归档上限", Options{MaxSize: 1 << 20, MaxArchives: 0}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if err := Validate(tc.opts); (err != nil) != tc.wantErr {
				t.Fatalf("Validate(%+v) err = %v, wantErr %v", tc.opts, err, tc.wantErr)
			}
		})
	}
}

// TestManager_StdoutOnly 锁定默认形态：不配 file ⇒ 只写 stdout（零回归），且不创建任何文件。
func TestManager_StdoutOnly(t *testing.T) {
	t.Parallel()
	out := &syncBuffer{}
	m, err := New(Options{Level: "info", Format: "text", Stdout: out})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	m.Logger().Info("hello")
	if !strings.Contains(out.String(), "hello") {
		t.Fatalf("stdout 未收到日志，got %q", out.String())
	}
	if got := m.Options().File; got != "" {
		t.Fatalf("Options().File = %q, want empty", got)
	}
}

// TestManager_FileSinkPersists 锁定核心诉求：配 file 后日志**落盘**（启动方式无关）。
func TestManager_FileSinkPersists(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "sproxy.log") // 目录不存在 ⇒ 自动创建
	m, err := New(Options{Level: "info", Format: "text", File: path})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	m.Logger().Info("落盘测试", "k", "v")
	if got := readFile(t, path); !strings.Contains(got, "落盘测试") || !strings.Contains(got, "k=v") {
		t.Fatalf("日志未落盘或字段缺失，got %q", got)
	}
}

// TestManager_KeepStdoutTees 锁定「文件 + stdout 双写」。
func TestManager_KeepStdoutTees(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "sproxy.log")
	out := &syncBuffer{}
	m, err := New(Options{File: path, KeepStdout: true, Stdout: out})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	m.Logger().Info("双写")
	if !strings.Contains(out.String(), "双写") {
		t.Fatalf("stdout 未收到日志，got %q", out.String())
	}
	if !strings.Contains(readFile(t, path), "双写") {
		t.Fatalf("文件未收到日志")
	}
}

// TestManager_LevelHotUpdate 锁定级别热更新：**已派生的 logger** 也立即遵守新级别
// （LevelVar 语义），无需重建 handler。
func TestManager_LevelHotUpdate(t *testing.T) {
	t.Parallel()
	out := &syncBuffer{}
	m, err := New(Options{Level: "warn", Stdout: out})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	derived := m.Logger().With("component", "test")

	derived.Info("应该被过滤")
	if strings.Contains(out.String(), "应该被过滤") {
		t.Fatalf("warn 级别下 info 未被过滤，got %q", out.String())
	}
	if err := m.Apply(Options{Level: "debug", Stdout: out}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	derived.Debug("现在应该出现")
	if !strings.Contains(out.String(), "现在应该出现") {
		t.Fatalf("级别热更新未对已派生 logger 生效，got %q", out.String())
	}
	if m.LevelName() != "debug" {
		t.Fatalf("LevelName = %q, want debug", m.LevelName())
	}
}

// TestManager_FormatHotUpdateRebuildsLogger 锁定格式热更新（text→json 需要重建 handler）。
func TestManager_FormatHotUpdateRebuildsLogger(t *testing.T) {
	t.Parallel()
	out := &syncBuffer{}
	m, err := New(Options{Format: "text", Stdout: out})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	m.Logger().Info("文本格式")
	if err := m.Apply(Options{Format: "json", Stdout: out}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	m.Logger().Info("json格式")
	got := out.String()
	if !strings.Contains(got, "level=INFO") {
		t.Fatalf("text 行未按 text 输出，got %q", got)
	}
	if !strings.Contains(got, `"msg":"json格式"`) {
		t.Fatalf("json 行未按 json 输出，got %q", got)
	}
}

// TestManager_FormatHotUpdateKeepsFileHandle 锁定「格式热更新不换落点时不丢文件句柄」：
// 更新后继续写入仍进同一文件；Close 后文件可被删除（Windows 下句柄未关会失败）。
func TestManager_FormatHotUpdateKeepsFileHandle(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "fmt.log")
	m, err := New(Options{File: path, Format: "text"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := m.Apply(Options{File: path, Format: "json"}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	m.Logger().Info("格式切换后")
	if got := readFile(t, path); !strings.Contains(got, "格式切换后") {
		t.Fatalf("格式热更新后日志未落盘，内容=%q", got)
	}
	if closeErr := m.Close(); closeErr != nil {
		t.Fatalf("Close: %v", closeErr)
	}
	// 句柄必须已随 Close 释放（Windows 上未释放时 Remove 会报 "being used by another process"）。
	testutil.WaitFor(t, testutil.ScaleTimeout(10*time.Second), func() bool {
		return os.Remove(path) == nil
	}, "Close 后日志文件应可删除（句柄已释放）")
}

// TestManager_FileHotSwitchKeepsOldHandlerWriting 锁定 sink 代理语义：格式不变、只换文件时
// 不重建 handler，但**旧 handler 的后续写入必须落到新文件**（不能写进已关闭的旧文件）。
func TestManager_FileHotSwitchKeepsOldHandlerWriting(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	first := filepath.Join(dir, "first.log")
	second := filepath.Join(dir, "second.log")
	m, err := New(Options{File: first})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	old := m.Logger() // 热切换前取得的 logger，切换后仍被使用
	old.Info("切换前")
	if err := m.Apply(Options{File: second}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	old.Info("切换后")
	if !strings.Contains(readFile(t, first), "切换前") {
		t.Fatalf("切换前的日志未写入 first.log")
	}
	if got := readFile(t, first); strings.Contains(got, "切换后") {
		t.Fatalf("切换后仍写旧文件（sink 代理失效），first.log = %q", got)
	}
	if !strings.Contains(readFile(t, second), "切换后") {
		t.Fatalf("切换后未写新文件")
	}
}

// TestManager_OutputFollows 锁定 Output() 的稳定代理：审计 logger 等消费者持有的写出端
// 在文件切换后仍写**新**目标。
func TestManager_OutputFollows(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	first := filepath.Join(dir, "a.log")
	second := filepath.Join(dir, "b.log")
	m, err := New(Options{File: first})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	out := m.Output()
	if _, err := out.Write([]byte("审计前\n")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := m.Apply(Options{File: second}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if _, err := out.Write([]byte("审计后\n")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if !strings.Contains(readFile(t, first), "审计前") {
		t.Fatalf("first.log 缺审计前")
	}
	if !strings.Contains(readFile(t, second), "审计后") {
		t.Fatalf("second.log 缺审计后（Output 未跟随切换）")
	}
}

// TestManager_Rotation 锁定真实轮转：极小阈值连续写入 ⇒ 产生归档文件，且保留份数受限。
// lumberjack 的 MaxSize 是 MiB 粒度，故这里用 1MiB 阈值写 >2MiB 触发一次轮转。
func TestManager_Rotation(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "rot.log")
	m, err := New(Options{File: path, MaxSize: 1, MaxArchives: 2}) // 1 字节 ⇒ 向上取整为 1 MiB
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	payload := strings.Repeat("x", 8<<10)
	for range 300 { // ≈2.4 MiB
		m.Logger().Info(payload)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	var rotated int
	for _, e := range entries {
		if name := e.Name(); name != "rot.log" {
			rotated++
			if !strings.HasPrefix(name, "rot-") {
				t.Fatalf("非预期归档文件名：%s", name)
			}
		}
	}
	if rotated == 0 {
		t.Fatalf("阈值 1MiB 写入 ~2.4MiB 后未产生归档文件（entries=%v）", entries)
	}
	if rotated > 2 {
		t.Fatalf("归档份数 %d 超过 max_archives=2", rotated)
	}
}

// TestManager_CompressArchives 锁定归档压缩开关。
func TestManager_CompressArchives(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "c.log")
	m, err := New(Options{File: path, MaxSize: 1, MaxArchives: 2, Compress: true})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	payload := strings.Repeat("y", 8<<10)
	for range 200 {
		m.Logger().Info(payload)
	}
	// lumberjack 的压缩是**异步**的（rotate 后 goroutine 压缩），条件轮询等待。
	testutil.WaitFor(t, testutil.ScaleTimeout(30*time.Second), func() bool {
		entries, rdErr := os.ReadDir(dir)
		if rdErr != nil {
			return false
		}
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".gz") {
				return true
			}
		}
		return false
	}, "压缩开启后应观察到 .gz 归档")
}

// TestManager_FailClosedOnUnopenable 锁定 fail-closed：文件不可打开 ⇒ 返回错误，
// 不静默降级为 stdout-only。
func TestManager_FailClosedOnUnopenable(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// 用一个**文件**当目录（filepath.Dir 必然 MkdirAll 失败）。
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	_, err := New(Options{File: filepath.Join(blocker, "sub", "x.log")})
	if err == nil {
		t.Fatal("期望 New 因目录不可创建而失败，实际成功（静默降级 ✗）")
	}
	if !strings.Contains(err.Error(), "logging.file") {
		t.Fatalf("错误未指明配置项，got %v", err)
	}
}

// TestManager_ApplyKeepsStateOnError 锁定 Apply 失败时保持原状态（不半应用）。
func TestManager_ApplyKeepsStateOnError(t *testing.T) {
	t.Parallel()
	out := &syncBuffer{}
	m, err := New(Options{Level: "warn", Format: "text", Stdout: out})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	if err := m.Apply(Options{Level: "bogus", Stdout: out}); err == nil {
		t.Fatal("非法级别应被拒绝")
	}
	if m.LevelName() != "warn" {
		t.Fatalf("失败后级别被改变：%q", m.LevelName())
	}
}

// TestManager_CloseIdempotent 锁定 Close 幂等且关闭后 Apply 报错（防用已关闭 manager 静默丢日志）。
func TestManager_CloseIdempotent(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	m, err := New(Options{File: filepath.Join(dir, "x.log")})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := m.Close(); err != nil {
		t.Fatalf("首次 Close: %v", err)
	}
	if err := m.Close(); err != nil {
		t.Fatalf("重复 Close 应幂等: %v", err)
	}
	if err := m.Apply(Options{File: filepath.Join(dir, "y.log")}); err == nil {
		t.Fatal("已关闭的 manager 不应接受新配置")
	}
}

// TestManager_SetDefault 锁定 SetDefault 让 slog 包级函数走本管线。
func TestManager_SetDefault(t *testing.T) {
	// sproxy:serial: 改动进程全局 slog 默认 logger（同包其它用例的 T.Cleanup 恢复顺序竞争）
	prev := slog.Default()
	dir := t.TempDir()
	path := filepath.Join(dir, "default.log")
	m, err := New(Options{File: path})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() {
		_ = m.Close()
		slog.SetDefault(prev)
	})
	m.SetDefault()
	slog.Info("默认logger")
	if !strings.Contains(readFile(t, path), "默认logger") {
		t.Fatal("slog 包级函数未走本管线")
	}
}

// errWriter 恒失败的 writer（保留给未来的失败注入用例）。
var _ io.Writer = errWriter{}

type errWriter struct{}

func (errWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

// TestManager_BridgesStdLog 锁定：标准库 `log` 与 `fmt` 系输出（`http.Server` 的 panic
// 堆栈走 std log）必须进入**同一落点**。
//
// 背景（实测）：`slog.SetDefault` 不接管 std log。配了 `logging.file` 后业务日志进了文件，
// 而 handler panic 的堆栈仍写 stderr ⇒ 日志文件里看不到崩溃现场（`日志文件含 panic = false`
// / `std log 目标含 panic = true`）。
func TestManager_BridgesStdLog(t *testing.T) {
	// 串行：会接管进程级 std log 输出（t.Cleanup 恢复）。
	prevOut, prevFlags := log.Writer(), log.Flags()
	t.Cleanup(func() {
		log.SetOutput(prevOut)
		log.SetFlags(prevFlags)
	})

	dir := t.TempDir()
	path := filepath.Join(dir, "bridge.log")
	m, err := New(Options{File: path, Level: "info"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	m.BridgeStdLog()

	log.Printf("std-log-line-marker %d", 42)

	got := readFile(t, path)
	if !strings.Contains(got, "std-log-line-marker 42") {
		t.Fatalf("std log 未进入 logging.file（桥接缺失）：\n%s", got)
	}
	if !strings.Contains(got, `msg="std-log-line-marker 42"`) {
		t.Fatalf("桥接行未按当前 slog 格式输出：\n%s", got)
	}
	// 桥接后不应再带前缀（时间戳/文件），否则解析会被污染。
	if strings.Contains(got, "log:") || strings.Contains(got, "2009/11/10") {
		t.Fatalf("桥接行带了 std log 前缀/标志：\n%s", got)
	}
}

// TestManager_BridgeFollowsSinkSwitch 锁定：热切换落点后，std log 也必须跟着走
// （否则切换后崩溃现场又丢回 stderr）。
func TestManager_BridgeFollowsSinkSwitch(t *testing.T) {
	prevOut, prevFlags := log.Writer(), log.Flags()
	t.Cleanup(func() {
		log.SetOutput(prevOut)
		log.SetFlags(prevFlags)
	})

	dir := t.TempDir()
	first := filepath.Join(dir, "a.log")
	second := filepath.Join(dir, "b.log")
	m, err := New(Options{File: first})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	m.BridgeStdLog()

	log.Print("std-before-switch")
	if err := m.Apply(Options{File: second}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	log.Print("std-after-switch")

	if got := readFile(t, first); !strings.Contains(got, "std-before-switch") {
		t.Fatalf("first.log 缺 std-before-switch")
	}
	if got := readFile(t, first); strings.Contains(got, "std-after-switch") {
		t.Fatalf("切换后 std log 仍写旧文件：%s", got)
	}
	if got := readFile(t, second); !strings.Contains(got, "std-after-switch") {
		t.Fatalf("切换后 std log 未写新文件：%s", got)
	}
}

// TestManager_BridgeRespectsLevel 锁定：桥接行遵守当前级别（warn 级别下 std log 的
// Info 记录被过滤——这与 io.Discard 语义不同，是可观测性的正确行为）。
func TestManager_BridgeRespectsLevel(t *testing.T) {
	prevOut, prevFlags := log.Writer(), log.Flags()
	t.Cleanup(func() {
		log.SetOutput(prevOut)
		log.SetFlags(prevFlags)
	})

	dir := t.TempDir()
	path := filepath.Join(dir, "level.log")
	m, err := New(Options{File: path, Level: "warn"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	m.BridgeStdLog()

	log.Print("should-be-filtered-at-warn")
	if got := readFile(t, path); strings.Contains(got, "should-be-filtered-at-warn") {
		t.Fatalf("warn 级别下 std log 的 Info 记录应被过滤，实际写入：%s", got)
	}
	// 反向断言防止「桥接根本没生效」造成的假绿：抬到 debug 后同一行必须出现
	// （std log 的 `log.Printf` 映射为 INFO，warn 级被过滤、debug 级可见）。
	if err := m.Apply(Options{File: path, Level: "debug"}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	log.Print("visible-at-debug")
	if got := readFile(t, path); !strings.Contains(got, "visible-at-debug") {
		t.Fatalf("debug 级别下 std log 仍不可见 ⇒ 桥接未生效（上一处断言是假绿）：\n%s", got)
	}
}
