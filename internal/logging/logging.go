// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package logging 是进程级日志管线的**唯一实现**：级别（可热更新）/ 格式（text|json）/
// 落盘文件（可选，按大小轮转）。
//
// 为什么需要它（背景）：此前服务端日志**只能写 stdout**（cmd/sproxy 的 initLogger 与
// pkg/server 的 rebuildLogger 各有一份几乎相同的构造逻辑），以 `nohup ./sproxy &` 之类的
// 方式启动后日志随终端丢失，运维无法回看——只能重启进程并重放。
//
// 设计要点：
//   - **级别用 slog.LevelVar**：级别热更新对**已派生的 logger 立即生效**（LevelVar 是
//     handler 的引用，不是拷贝值）。
//   - **sink 用稳定代理（sinkRef）**：文件热切换只换代理内部目标，不会让已构造的 handler
//     写到已关闭的文件；审计 logger 等第三方消费者也可持有同一写出端。
//   - **格式变更需重建 handler**：text↔json 编译进 handler，故 Apply 会换 handler 并
//     `slog.SetDefault`；此前已 `With(...)` 派生的 logger 仍用旧 handler（与仓库既有
//     热重载语义一致，不额外承诺）。
//   - **轮转交给 lumberjack**（gopkg.in/natefinch/lumberjack.v2）：MaxSize 语义为 MiB
//     粒度（库本身约束，配置层文档写明）。max_size=0 ⇒ **不轮转**，退化为普通追加文件
//     （`logrotate` 外部轮转仍然可用，但重命名后本进程会继续写旧 inode —— 文档已写明）。
//   - **fail-closed**：文件打不开/目录建不了 ⇒ 返回错误由装配层拒绝启动，绝不静默降级
//     到只写 stdout（否则运维以为日志落盘了）。
package logging

import (
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"gopkg.in/natefinch/lumberjack.v2"
)

// 日志级别/格式的合法取值（配置校验与归一复用同一份常量，避免字符串字面量散落）。
const (
	LevelDebug = "debug"
	LevelInfo  = "info"
	LevelWarn  = "warn"
	LevelError = "error"

	FormatText = "text"
	FormatJSON = "json"
)

// Options 是日志管线的构造参数（由 `pkg/server/config` 的 `logging` 段映射而来）。
type Options struct {
	// Level 是级别：debug/info/warn/error；空 = info。
	Level string
	// Format 是格式：text/json；空 = text。
	Format string
	// File 是落盘路径；空 = 仅标准输出（零回归）。
	File string
	// MaxSize 是轮转阈值（字节）；0 = 不轮转。>0 时按 MiB 粒度生效（lumberjack 约束）。
	MaxSize int64
	// MaxArchives 是保留归档份数（MaxSize>0 时生效，>=1）。
	MaxArchives int
	// KeepStdout 为 true 时**同时**写标准输出（文件 + stdout 双写）。
	KeepStdout bool
	// Compress 为 true 时归档 gzip 压缩。
	Compress bool
	// Stdout 是标准输出落点；nil = os.Stdout。生产恒 nil；测试注入 buffer 以免污染测试输出。
	Stdout io.Writer
}

// NormalizeLevel 把级别归一为合法值（非法/空 ⇒ info）。
func NormalizeLevel(s string) string {
	switch s {
	case LevelDebug, LevelInfo, LevelWarn, LevelError:
		return s
	default:
		return LevelInfo
	}
}

// NormalizeFormat 把格式归一为合法值（非法/空 ⇒ text）。
func NormalizeFormat(s string) string {
	switch s {
	case FormatJSON:
		return FormatJSON
	default:
		return FormatText
	}
}

// ParseLevel 把级别字符串转为 slog.Level（非法/空 ⇒ Info）。
func ParseLevel(s string) slog.Level {
	switch NormalizeLevel(s) {
	case LevelDebug:
		return slog.LevelDebug
	case LevelWarn:
		return slog.LevelWarn
	case LevelError:
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// Validate 校验日志参数（供配置层 fail-closed 复用；不做 IO）。
func Validate(opts Options) error {
	switch opts.Level {
	case "", LevelDebug, LevelInfo, LevelWarn, LevelError:
	default:
		return fmt.Errorf("logging.level 非法：%q（可选 debug/info/warn/error）", opts.Level)
	}
	switch opts.Format {
	case "", FormatText, FormatJSON:
	default:
		return fmt.Errorf("logging.format 非法：%q（可选 text/json）", opts.Format)
	}
	if opts.MaxSize < 0 {
		return fmt.Errorf("logging.max_size 不能为负，当前 %d（0=不轮转）", opts.MaxSize)
	}
	if opts.MaxArchives < 0 {
		return fmt.Errorf("logging.max_archives 不能为负，当前 %d（0=按默认份数）", opts.MaxArchives)
	}
	if opts.MaxSize > 0 && opts.MaxArchives == 0 {
		return fmt.Errorf("logging.max_size>0 时 logging.max_archives 必须 >=1（0 会让归档无界增长）")
	}
	return nil
}

// sinkTarget 是 atomic.Value 的**固定具体类型**载体。
//
// 为什么需要它：`atomic.Value` 要求每次 Store 的具体类型一致，而落点可能是
// *os.File / *lumberjack.Logger / io.MultiWriter 等不同实现——直接存 io.Writer 会在
// 热切换时 panic（实测）。包一层固定结构体即可（接口值仍在内部）。
type sinkTarget struct {
	w io.Writer
}

// sinkRef 是可换目标的稳定写出端：handler 与审计 logger 都持有同一个 ref，
// Apply 只替换内部目标 ⇒ 热切换不会让消费者写到已关闭的文件。
type sinkRef struct {
	v atomic.Value // sinkTarget
}

func newSinkRef(w io.Writer) *sinkRef {
	r := &sinkRef{}
	r.v.Store(sinkTarget{w: w})
	return r
}

// Write 把字节转交给当前目标。
//
// 刻意**不**在此吞掉写入错误：slog 的 handler 契约就是「返回 err 让上层感知」（Write
// 是 io.Writer 实现）。errcheck 因此需显式标注——返回值的消费者是 slog，而非本函数。
func (r *sinkRef) Write(p []byte) (int, error) {
	//nolint:errcheck // io.Writer 契约：错误必须原样上抛给 slog
	return r.v.Load().(sinkTarget).w.Write(p)
}

func (r *sinkRef) store(w io.Writer) { r.v.Store(sinkTarget{w: w}) }

// Manager 持有进程级日志管线（级别 + sink + handler）。并发安全。
type Manager struct {
	mu      sync.Mutex
	level   *slog.LevelVar
	opts    Options
	ref     *sinkRef
	closer  io.Closer // 文件 sink 的关闭器（nil = 无文件）
	handler slog.Handler
	logger  *slog.Logger
	closed  bool
	// bridged 表示本管线已接管进程级 std log（见 BridgeStdLog）。
	bridged bool
}

// New 按 opts 构建日志管线（会打开/创建落盘文件）。失败即返回错误，不降级。
func New(opts Options) (*Manager, error) {
	if err := Validate(opts); err != nil {
		return nil, err
	}
	m := &Manager{level: new(slog.LevelVar)}
	m.level.Set(ParseLevel(opts.Level))
	if err := m.Apply(opts); err != nil {
		return nil, err
	}
	return m, nil
}

// Logger 返回当前 logger（格式热更新后会换成新实例）。
func (m *Manager) Logger() *slog.Logger {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.logger
}

// SetDefault 把当前 logger 设为进程默认（等价 slog.SetDefault(m.Logger())）。
func (m *Manager) SetDefault() {
	slog.SetDefault(m.Logger())
}

// Level 返回当前生效级别。
func (m *Manager) Level() slog.Level { return m.level.Level() }

// LevelName 返回当前生效级别的规范名（debug/info/warn/error）。
func (m *Manager) LevelName() string {
	switch level := m.Level(); {
	case level <= slog.LevelDebug:
		return LevelDebug
	case level < slog.LevelWarn:
		return LevelInfo
	case level < slog.LevelError:
		return LevelWarn
	default:
		return LevelError
	}
}

// Options 返回当前生效参数（Fail-safe：日志文件路径可观测，便于运维确认落盘位置）。
func (m *Manager) Options() Options {
	m.mu.Lock()
	defer m.mu.Unlock()
	o := m.opts
	o.Stdout = nil
	return o
}

// Output 返回日志写出端（审计 logger 等固定格式消费者可复用同一落点，随热更新跟随）。
func (m *Manager) Output() io.Writer {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.ref
}

// Apply 应用新参数：级别立即生效；格式/落点变化时重建 handler 与文件 sink
// （旧文件在新 sink 就绪后才关闭——切换期写入不会丢到已关闭句柄）。
// 失败返回错误且**保持原状态不变**（fail-closed，绝不留半配置）。
func (m *Manager) Apply(opts Options) error {
	if err := Validate(opts); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return fmt.Errorf("logging: manager 已关闭，不能再应用配置")
	}
	m.level.Set(ParseLevel(opts.Level))
	// 级别之外的参数没变 ⇒ 只需更新缓存，不必重建 handler/重开文件。
	if m.handler != nil && m.opts.samePipeline(opts) {
		m.opts = opts
		return nil
	}
	if err := m.applyPipelineLocked(opts); err != nil {
		return err
	}
	// 已桥接（进程级管线）时，让 std log 跟上新的 handler/sink。
	if m.bridged {
		m.bridgeStdLogLocked()
	}
	return nil
}

// applyPipelineLocked 重建落点/handler（调用方持锁且已确认参数确有变化）。
//
// 拆出来只为把 Apply 的认知复杂度压在 15 以下（gocognit）；行为与拆分前逐行一致。
func (m *Manager) applyPipelineLocked(opts Options) error {
	sinkChanged := m.ref == nil || !m.opts.sameSink(opts)
	formatChanged := m.handler == nil || NormalizeFormat(m.opts.Format) != NormalizeFormat(opts.Format)

	var sink io.Writer
	var closer io.Closer
	if sinkChanged {
		var err error
		if sink, closer, err = buildSink(opts); err != nil {
			return err
		}
	}
	if m.ref == nil {
		m.ref = newSinkRef(sink)
	} else if sinkChanged {
		m.ref.store(sink)
	}
	if formatChanged {
		m.handler = newHandler(opts.Format, m.ref, m.level)
		m.logger = slog.New(m.handler)
	}
	m.opts = opts
	if !sinkChanged {
		return nil
	}
	// 只有换落点时才替换关闭器：格式热更新复用同一文件句柄，
	// 若在此把 m.closer 置 nil 会丢句柄引用（Close 时文件关不掉）。
	oldCloser := m.closer
	m.closer = closer
	if oldCloser != nil {
		_ = oldCloser.Close()
	}
	return nil
}

// Close 关闭文件 sink（幂等）。关闭后 Apply 会失败；Logger 仍可写 stdout。
func (m *Manager) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil
	}
	m.closed = true
	// **不动进程级 std log**：Close 常发生在进程退出/实例替换，此时若把 log 指回
	// os.Stderr 或上一实例的已关闭文件，要么丢日志、要么写出 `file already closed`。
	// 进程退出后 std log 归位是操作系统的事，不需要我们「恢复」。
	if m.closer != nil {
		err := m.closer.Close()
		m.closer = nil
		return err
	}
	return nil
}

// samePipeline 判断"除级别以外"的管线参数是否完全一致（一致 ⇒ 无需重建）。
func (o Options) samePipeline(next Options) bool {
	return o.sameSink(next) && NormalizeFormat(o.Format) == NormalizeFormat(next.Format)
}

// sameSink 判断写出端参数是否一致（一致 ⇒ 复用已打开的文件，避免无谓重开）。
func (o Options) sameSink(next Options) bool {
	return o.File == next.File &&
		o.MaxSize == next.MaxSize &&
		o.MaxArchives == next.MaxArchives &&
		o.KeepStdout == next.KeepStdout &&
		o.Compress == next.Compress &&
		o.Stdout == next.Stdout
}

// BridgeStdLog 把标准库 `log` 的输出接管到本管线的 handler（幂等）。
//
// **这是进程级决定，只应由「进程级管线」的宿主调用一次**（`cmd/sproxy` 装配期），
// 不要在每个 Manager 实例上自动启用：`log` 是进程全局状态，多实例各自接管会互相覆盖
// （测试里尤其明显——一个用例的 sink 被另一个用例顶替，表现为「写已关闭的文件」）。
//
// 用途说明（**结论经 Go 1.27 stdlib 源码核对 + 实测**）：
//
//	Go 1.27 的 `slog.SetDefault` 本身就会把 std log 指向新 handler
//	（`log/slog/logger.go` 的 `SetDefault` 里 `log.SetOutput(&handlerWriter{...})`），
//	所以「业务日志进文件而 panic 堆栈进 stderr」**只在有人显式调过 `log.SetOutput`**
//	时发生（我第一次实验即如此，结论已订正）。
//
// 本函数的真实价值在**热重载**：`Apply` 重建 handler 后不会自动重设 `slog.SetDefault`
// （那是宿主的职责），std log 仍指向**旧 handler** ⇒ 「业务日志已切到新文件/新格式，
// panic 堆栈还写旧文件」。`Apply` 内部在已桥接时会自动刷新（见 Apply 末尾）。
//
// 级别语义：`log.Printf` 映射为 INFO，因此受当前级别（LevelVar 动态生效）过滤；
// 需要无条件可见的崩溃现场由 `recoverMiddleware` 用 slog.Error 显式记录。
func (m *Manager) BridgeStdLog() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	m.bridgeStdLogLocked()
}

// bridgeStdLogLocked 把标准库 `log` 的输出接管到当前 handler（调用方持锁）。
//
// 为什么必须做：`slog.SetDefault` **不接管** std log。`net/http` 的 panic 恢复、
// 第三方库（如 pion / 部分 TLS 辅助）都用 std log —— 不桥接的话，配了
// `logging.file` 之后业务日志进了文件，而**崩溃现场仍在 stderr**（实测：
// 「日志文件含 panic = false / std log 目标含 panic = true」）。
//
// 级别语义：`log.Printf` 映射为 INFO，因此受 `m.level`（LevelVar 动态生效）过滤；
// 需要无条件可见的 panic 堆栈由 `recoverMiddleware` 用 `slog.Error` 显式记录。
func (m *Manager) bridgeStdLogLocked() {
	if m.handler == nil {
		return
	}
	m.bridged = true
	// 每次都重新派生 logger：handler 可能已因格式变更而重建。
	bridge := slog.NewLogLogger(m.handler, slog.LevelInfo)
	log.SetOutput(bridge.Writer())
	// 清掉 std log 的时间戳/文件前缀，避免污染结构化日志行（时间与级别已由 handler 提供）。
	log.SetFlags(0)
}

// newHandler 按格式构建 slog handler（未知格式回落 text）。
func newHandler(format string, w io.Writer, level slog.Leveler) slog.Handler {
	opts := &slog.HandlerOptions{Level: level}
	if NormalizeFormat(format) == FormatJSON {
		return slog.NewJSONHandler(w, opts)
	}
	return slog.NewTextHandler(w, opts)
}

// buildSink 构造写出端：无文件 ⇒ stdout；有文件 ⇒ 文件（可选双写 stdout）。
// 返回的 closer 非 nil 时由 Manager 负责关闭（拒绝启动时调用方关闭已打开的文件）。
func buildSink(opts Options) (io.Writer, io.Closer, error) {
	stdout := opts.Stdout
	if stdout == nil {
		stdout = os.Stdout
	}
	if opts.File == "" {
		return stdout, nil, nil
	}
	w, err := openFileSink(opts)
	if err != nil {
		return nil, nil, err
	}
	if opts.KeepStdout {
		return io.MultiWriter(stdout, w), w, nil
	}
	return w, w, nil
}

// openFileSink 打开落盘目标：max_size>0 ⇒ lumberjack 轮转；否则普通追加文件。
func openFileSink(opts Options) (io.WriteCloser, error) {
	path, err := filepath.Abs(opts.File)
	if err != nil {
		return nil, fmt.Errorf("logging.file 路径无法解析（%q）: %w", opts.File, err)
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if mkErr := os.MkdirAll(dir, 0o750); mkErr != nil {
			return nil, fmt.Errorf("logging.file 目录创建失败（%s）: %w", dir, mkErr)
		}
	}
	if opts.MaxSize == 0 {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
		if err != nil {
			return nil, fmt.Errorf("logging.file 打开失败（%s）: %w", path, err)
		}
		return f, nil
	}
	return &lumberjack.Logger{
		Filename: path,
		// lumberjack 的 MaxSize 单位是 MiB：字节值向上取整到 MiB（>=1），不足 1 MiB 也按 1 MiB。
		MaxSize:    maxSizeMiB(opts.MaxSize),
		MaxBackups: opts.MaxArchives,
		// MaxAge=0 ⇒ 不按时间清理（只按份数，磁盘占用可预测）。
		MaxAge:    0,
		Compress:  opts.Compress,
		LocalTime: true,
	}, nil
}

// maxSizeMiB 把字节阈值换算为 MiB（向上取整，最小 1）。
func maxSizeMiB(bytes int64) int {
	const mib = int64(1) << 20
	n := max((bytes+mib-1)/mib, 1)
	// int 在 32 位平台也有 21 亿，足够表达任何合理阈值；仍做一次上界收敛防溢出。
	const maxInt = int64(^uint(0) >> 1)
	if n > maxInt {
		return int(maxInt)
	}
	return int(n)
}
