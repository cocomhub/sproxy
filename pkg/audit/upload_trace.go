// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package audit

// upload_trace.go 承载审计读面中的上传记录扩展字段（阶段耗时/MD5 统计）与聚合统计。
// 放在 audit 域包：Entry 已有 Step/StartMS/DurMS/Bytes/BwBps/Meta，读面投影与汇总属同一域模型，
// 避免把这些逻辑堆进装配根（R78 装配根 budget）。

import (
	"context"
	"encoding/json"
	"time"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// UploadTraceFields 是事件投影中的阶段耗时/资源字段（匿名嵌入 AuditEvent，JSON 平铺）。
type UploadTraceFields struct {
	Step    string         `json:"step,omitempty"`
	StartMS int64          `json:"start_ms,omitempty"`
	DurMS   int64          `json:"dur_ms,omitempty"`
	Bytes   int64          `json:"bytes,omitempty"`
	BwBps   int64          `json:"bw_bps,omitempty"`
	Meta    map[string]any `json:"meta,omitempty"`
}

// UploadTraceFieldsFromEntry 从审计条目提取上传 trace 字段（唯一转换点）。
func UploadTraceFieldsFromEntry(e Entry) UploadTraceFields {
	return UploadTraceFields{
		Step: e.Step, StartMS: e.StartMS, DurMS: e.DurMS,
		Bytes: e.Bytes, BwBps: e.BwBps, Meta: e.Meta,
	}
}

// ApplyToEntry 把读面字段回填到待落盘审计条目（唯一回填点）。
func (f UploadTraceFields) ApplyToEntry(e *Entry) {
	if e == nil {
		return
	}
	e.Step, e.StartMS, e.DurMS, e.Bytes, e.BwBps, e.Meta = f.Step, f.StartMS, f.DurMS, f.Bytes, f.BwBps, f.Meta
}

// EnrichUploadTrace 把 ctx 中的 sync.UploadTrace 摘要注入上传审计事件。
// ctx 未注入 trace（旧路径/非上传）时保持事件不变，零回归。
func EnrichUploadTrace(ctx context.Context, fields *UploadTraceFields, now time.Time) {
	if fields == nil {
		return
	}
	tr, ok := syncpkg.UploadTraceFrom(ctx)
	if !ok || tr == nil {
		return
	}
	if now.IsZero() {
		now = time.Now()
	}
	snap := tr.Snapshot(now)
	if fields.Step == "" {
		fields.Step = "upload"
	}
	fields.StartMS = tr.Start().UnixMilli()
	fields.DurMS = snap.TotalMS
	fields.Bytes = snap.Bytes
	fields.BwBps = snap.BwBps
	if fields.Meta == nil {
		fields.Meta = map[string]any{}
	}
	fields.Meta["upload_trace"] = snap
}

// AuditEvent 是一次敏感操作的结构化审计事件（**对外 JSON 视图**）。
// 保留在 audit 域包供审计读面/导出/上层包共享；server.AuditEvent 是它的类型别名。
type AuditEvent struct {
	Action     string    `json:"action"` // 操作名
	Actor      string    `json:"actor"`  // 操作主体
	Mesh       string    `json:"mesh"`   // 所属 mesh
	Owner      string    `json:"owner,omitempty"`
	RequestID  string    `json:"request_id,omitempty"`
	SourceIP   string    `json:"source_ip,omitempty"`
	Volume     string    `json:"volume,omitempty"`
	ObjectType string    `json:"object_type"`
	Object     string    `json:"object"`
	Result     string    `json:"result"`
	Detail     string    `json:"detail"`
	TS         time.Time `json:"ts"`
	UploadTraceFields
}

// EventFromEntry 把统一审计条目投影为对外审计事件（唯一转换点）。
func EventFromEntry(e Entry) AuditEvent {
	return AuditEvent{
		Action:            e.Action,
		Actor:             e.Actor,
		Mesh:              e.Mesh,
		Owner:             e.Owner,
		RequestID:         e.RequestID,
		SourceIP:          e.SourceIP,
		Volume:            effectiveVolume(e),
		ObjectType:        e.ObjType,
		Object:            e.Object,
		Result:            string(e.Result),
		Detail:            e.Detail,
		TS:                e.TS,
		UploadTraceFields: UploadTraceFieldsFromEntry(e),
	}
}

// EventsFromEntries 批量投影（nil 入参 ⇒ 空切片，保持 JSON `[]` 而非 null）。
func EventsFromEntries(es []Entry) []AuditEvent {
	out := make([]AuditEvent, 0, len(es))
	for _, e := range es {
		out = append(out, EventFromEntry(e))
	}
	return out
}

// UploadAuditSummary 是上传记录（action=upload）的聚合统计（按 owner+volume+object 去重取最新）。
type UploadAuditSummary struct {
	TotalFiles              int `json:"total_files"`
	ConvergedFiles          int `json:"converged_files"`
	FirstPassConvergedFiles int `json:"first_pass_converged_files"`
	PendingFiles            int `json:"pending_files"`
	TotalBlobs              int `json:"total_blobs"`
	ConvergedBlobs          int `json:"converged_blobs"`
	PendingBlobs            int `json:"pending_blobs"`
	// UntrackedFiles 是没有 upload_trace 的旧版上传记录数（无法判定收敛，不计入 total_files）。
	UntrackedFiles int `json:"untracked_files,omitempty"`
}

type uploadRecordAgg struct {
	trace *syncpkg.UploadTraceSnapshot
}

// UploadTraceFromMeta 从审计 Meta 解析 upload_trace（兼容内存态 struct 与落盘后 map）。
func UploadTraceFromMeta(meta map[string]any) (syncpkg.UploadTraceSnapshot, bool) {
	if len(meta) == 0 {
		return syncpkg.UploadTraceSnapshot{}, false
	}
	raw, ok := meta["upload_trace"]
	if !ok || raw == nil {
		return syncpkg.UploadTraceSnapshot{}, false
	}
	if snap, ok := raw.(syncpkg.UploadTraceSnapshot); ok {
		return snap, true
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return syncpkg.UploadTraceSnapshot{}, false
	}
	var snap syncpkg.UploadTraceSnapshot
	if err := json.Unmarshal(b, &snap); err != nil {
		return syncpkg.UploadTraceSnapshot{}, false
	}
	return snap, true
}

// SummarizeUploads 聚合上传记录统计（按 owner/volume/object 去重；后续事件覆盖前值）。
//
// 首次上传即收敛也计入 converged_files/first_pass_converged_files（不能只统计后台修复）。
func SummarizeUploads(events []AuditEvent) UploadAuditSummary {
	byFile := collectUploadTraces(events)
	var out UploadAuditSummary
	for _, rec := range byFile {
		if rec.trace == nil {
			out.UntrackedFiles++
			continue
		}
		out.TotalFiles++
		addUploadTraceStats(&out, rec)
	}
	return out
}

func collectUploadTraces(events []AuditEvent) map[string]*uploadRecordAgg {
	byFile := make(map[string]*uploadRecordAgg, len(events))
	for i := range events {
		ev := &events[i]
		if ev.Action != "upload" || ev.Result != "success" {
			continue
		}
		vol := ev.Volume
		if vol == "" {
			vol = volumeFromDetail(ev.Detail)
		}
		key := ev.Owner + "\x00" + vol + "\x00" + ev.Object
		rec := byFile[key]
		if rec == nil {
			rec = &uploadRecordAgg{}
			byFile[key] = rec
		}
		if snap, ok := UploadTraceFromMeta(ev.Meta); ok {
			cp := snap
			rec.trace = &cp
		}
	}
	return byFile
}

func addUploadTraceStats(out *UploadAuditSummary, rec *uploadRecordAgg) {
	if rec == nil || rec.trace == nil {
		return
	}
	md5 := rec.trace.MD5
	if md5.Status == "converged" || md5.ConvergedFiles > 0 {
		out.ConvergedFiles++
	} else {
		out.PendingFiles++
	}
	if md5.FirstPassConverged {
		out.FirstPassConvergedFiles++
	}
	out.TotalBlobs += md5.TotalBlobs
	out.ConvergedBlobs += md5.ConvergedBlobs
	out.PendingBlobs += md5.PendingBlobs
}
