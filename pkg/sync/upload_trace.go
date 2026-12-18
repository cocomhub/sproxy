// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

// upload_trace.go 承载「上传阶段耗时」的跨层收集器：请求入口创建/注入 ctx，
// files / secretdata / baidupcs 等层按阶段记录起止，最终由审计上传记录输出结构化 trace。
//
// 设计约束：
//   - 不做全局状态：trace 通过 ctx 传递，nil/未注入时所有 Record/Set 调用为 no-op；
//   - 阶段可并发上报（secretdata 块级并发）⇒ 累加器持锁，合并时取最早开始/最晚结束/最大 bytes；
//   - 总耗时取根 startedAt→结束，**不把阶段耗时相加**（encrypt 与 remote 可重叠）；
//   - MD5 统计默认按「首次上传即收敛」初始化，后端验证发现未权威时用 SetUploadMD5 覆盖。

import (
	"context"
	"sort"
	"sync"
	"time"
)

// UploadPhase 是上传阶段名（受控枚举）。
type UploadPhase string

const (
	// PhaseIngest 是客户端内容到达/分块写入阶段。
	PhaseIngest UploadPhase = "ingest"
	// PhaseMerge 是分块合并与全文件校验阶段。
	PhaseMerge UploadPhase = "merge"
	// PhaseRoute 是路径解析/归属定位/卷路由/配额预检阶段。
	PhaseRoute UploadPhase = "route"
	// PhaseEncrypt 是 secretdata 加密阶段。
	PhaseEncrypt UploadPhase = "encrypt"
	// PhaseRemote 是远端卷上传阶段（baidupcs 等）。
	PhaseRemote UploadPhase = "remote_upload"
	// PhaseVerify 是上传后批量校验（含 MD5 权威性判定）阶段。
	PhaseVerify UploadPhase = "verify"
	// PhaseWrite 是写入内核整体阶段（包含加密/远端上传，作为宽阶段）。
	PhaseWrite UploadPhase = "write"
	// PhaseCommit 是提交/收尾阶段（台账、sidecar、缓存转正等）。
	PhaseCommit UploadPhase = "commit"
)

// UploadPhaseTiming 是单个阶段耗时（StartMS 相对上传根开始）。
type UploadPhaseTiming struct {
	Name    string `json:"name"`
	StartMS int64  `json:"start_ms"`
	DurMS   int64  `json:"dur_ms"`
	Bytes   int64  `json:"bytes,omitempty"`
}

// UploadMD5Summary 是上传记录里的 MD5 收敛统计。
//
// 文件级计数与 blob 级计数并存：
//   - 文件级：TotalFiles / ConvergedFiles / FirstPassConverged；
//   - blob 级：TotalBlobs / ConvergedBlobs / PendingBlobs（延迟批量校验路径给出）。
type UploadMD5Summary struct {
	Status             string `json:"status"` // converged | pending
	TotalFiles         int    `json:"total_files"`
	ConvergedFiles     int    `json:"converged_files"`
	FirstPassConverged bool   `json:"first_pass_converged"`
	TotalBlobs         int    `json:"total_blobs,omitempty"`
	ConvergedBlobs     int    `json:"converged_blobs,omitempty"`
	PendingBlobs       int    `json:"pending_blobs,omitempty"`
}

func defaultMD5Summary() UploadMD5Summary {
	return UploadMD5Summary{
		Status:             "converged",
		TotalFiles:         1,
		ConvergedFiles:     1,
		FirstPassConverged: true,
	}
}

// UploadTraceSnapshot 是 upload_trace 的 JSON 输出形态（供审计 Meta 与上传记录使用）。
type UploadTraceSnapshot struct {
	Version   int                 `json:"version"`
	Mode      string              `json:"mode"`
	Status    string              `json:"status"`
	StartedAt string              `json:"started_at"`
	TotalMS   int64               `json:"total_ms"`
	Bytes     int64               `json:"bytes,omitempty"`
	BwBps     int64               `json:"bw_bps,omitempty"`
	Phases    []UploadPhaseTiming `json:"phases"`
	MD5       UploadMD5Summary    `json:"md5"`
}

type phaseAgg struct {
	start time.Time
	end   time.Time
	bytes int64
}

// UploadTrace 是一次上传的阶段耗时/MD5 统计收集器（并发安全）。
type UploadTrace struct {
	mu     sync.Mutex
	start  time.Time
	mode   string
	status string
	bytes  int64
	phases map[UploadPhase]*phaseAgg
	md5    UploadMD5Summary
}

// NewUploadTrace 创建收集器；start 为零值时取当前时间。
func NewUploadTrace(mode string, start time.Time) *UploadTrace {
	if start.IsZero() {
		start = time.Now()
	}
	if mode == "" {
		mode = "simple"
	}
	return &UploadTrace{
		start:  start,
		mode:   mode,
		status: "completed",
		phases: map[UploadPhase]*phaseAgg{},
		md5:    defaultMD5Summary(),
	}
}

// Start 返回上传根开始时刻（没有 trace 时调用方自行 now）。
func (t *UploadTrace) Start() time.Time {
	if t == nil {
		return time.Time{}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.start
}

// SetMode 设置上传模式（simple/chunked）。
func (t *UploadTrace) SetMode(mode string) {
	if t == nil || mode == "" {
		return
	}
	t.mu.Lock()
	t.mode = mode
	t.mu.Unlock()
}

// SetStatus 设置最终任务状态（默认 completed）。
func (t *UploadTrace) SetStatus(status string) {
	if t == nil || status == "" {
		return
	}
	t.mu.Lock()
	t.status = status
	t.mu.Unlock()
}

// SetBytes 设置上传文件字节数（取最大值，避免晚到的小值覆盖）。
func (t *UploadTrace) SetBytes(n int64) {
	if t == nil || n <= 0 {
		return
	}
	t.mu.Lock()
	if n > t.bytes {
		t.bytes = n
	}
	t.mu.Unlock()
}

// SetMD5 覆盖 MD5 收敛统计（后端批量校验结果）。
func (t *UploadTrace) SetMD5(s UploadMD5Summary) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.md5 = s
	t.mu.Unlock()
}

// RecordPhase 记录一次阶段耗时；同一阶段多次记录合并为「最早开始→最晚结束」，
// bytes 取最大值（并发进度上报为累计值）。
func (t *UploadTrace) RecordPhase(phase UploadPhase, start, end time.Time, bytes int64) {
	if t == nil || phase == "" {
		return
	}
	if start.IsZero() {
		start = time.Now()
	}
	if end.IsZero() || end.Before(start) {
		end = start
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	agg := t.phases[phase]
	if agg == nil {
		t.phases[phase] = &phaseAgg{start: start, end: end, bytes: bytes}
		return
	}
	if start.Before(agg.start) {
		agg.start = start
	}
	if end.After(agg.end) {
		agg.end = end
	}
	if bytes > agg.bytes {
		agg.bytes = bytes
	}
}

// Snapshot 返回当前快照；now 为零值时取当前时间作为上传结束时刻。
func (t *UploadTrace) Snapshot(now time.Time) UploadTraceSnapshot {
	if t == nil {
		return UploadTraceSnapshot{}
	}
	if now.IsZero() {
		now = time.Now()
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	total := max(now.Sub(t.start), 0)
	snap := UploadTraceSnapshot{
		Version:   1,
		Mode:      t.mode,
		Status:    t.status,
		StartedAt: t.start.Format(time.RFC3339Nano),
		TotalMS:   total.Milliseconds(),
		Bytes:     t.bytes,
		MD5:       t.md5,
	}
	if snap.TotalMS > 0 && t.bytes > 0 {
		snap.BwBps = t.bytes * 1000 / snap.TotalMS
	}
	out := make([]UploadPhaseTiming, 0, len(t.phases))
	for name, agg := range t.phases {
		dur := max(agg.end.Sub(agg.start), 0)
		startMS := max(agg.start.Sub(t.start).Milliseconds(), 0)
		out = append(out, UploadPhaseTiming{
			Name: string(name), StartMS: startMS, DurMS: dur.Milliseconds(), Bytes: agg.bytes,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].StartMS != out[j].StartMS {
			return out[i].StartMS < out[j].StartMS
		}
		return out[i].Name < out[j].Name
	})
	snap.Phases = out
	return snap
}

type uploadTraceCtxKey struct{}

// WithUploadTrace 把 trace 注入 ctx；trace 为 nil 返回原 ctx。
func WithUploadTrace(ctx context.Context, trace *UploadTrace) context.Context {
	if trace == nil {
		return ctx
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, uploadTraceCtxKey{}, trace)
}

// UploadTraceFrom 取出 ctx 中的收集器；未注入 ⇒ (nil,false)。
func UploadTraceFrom(ctx context.Context) (*UploadTrace, bool) {
	if ctx == nil {
		return nil, false
	}
	t, ok := ctx.Value(uploadTraceCtxKey{}).(*UploadTrace)
	return t, ok && t != nil
}

// EnsureUploadTrace 取出已有 trace；没有则按 mode/now 创建并注入。
func EnsureUploadTrace(ctx context.Context, mode string) (context.Context, *UploadTrace) {
	if t, ok := UploadTraceFrom(ctx); ok {
		return ctx, t
	}
	t := NewUploadTrace(mode, time.Now())
	return WithUploadTrace(ctx, t), t
}

// RecordUploadPhase 便捷记录（ctx 无 trace ⇒ no-op）。
func RecordUploadPhase(ctx context.Context, phase UploadPhase, start, end time.Time, bytes int64) {
	if t, ok := UploadTraceFrom(ctx); ok {
		t.RecordPhase(phase, start, end, bytes)
	}
}

// SetUploadMD5 便捷设置 MD5 摘要（ctx 无 trace ⇒ no-op）。
func SetUploadMD5(ctx context.Context, summary UploadMD5Summary) {
	if t, ok := UploadTraceFrom(ctx); ok {
		t.SetMD5(summary)
	}
}
