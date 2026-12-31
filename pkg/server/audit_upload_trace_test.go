// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/audit"
	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/server/auditview"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/testutil"
)

func TestFilesRuntimeRecord_CarriesAuditVolume(t *testing.T) {
	t.Parallel()
	h := &Handlers{auditLogger: testLogger()}
	attachTestAudit(t, h)
	ctx := files.WithAuditVolume(context.Background(), "volA")
	filesRuntime{h: h}.Record(ctx, "upload", "a.bin", "success", "volume=volA sink=true")
	es, degraded := h.auditView().ReadEvents(context.Background(), audit.EntryFilter{Action: "upload"}, 10, true)
	if len(degraded) != 0 || len(es) != 1 {
		t.Fatalf("审计读取失败: n=%d degraded=%v", len(es), degraded)
	}
	if es[0].Volume != "volA" {
		t.Fatalf("上传审计缺少结构化 Volume: %+v", es[0])
	}
}

func TestAuditEventFromEntry_CarriesTraceFields(t *testing.T) {
	t.Parallel()
	meta := map[string]any{"upload_trace": map[string]any{"version": 1}}
	ev := auditEventFromEntry(audit.Entry{
		Action: "upload", ObjType: "file", Object: "a.bin", Result: audit.ResultSuccess,
		Step: "upload", StartMS: 111, DurMS: 222, Bytes: 333, BwBps: 444, Meta: meta,
	})
	if ev.Step != "upload" || ev.StartMS != 111 || ev.DurMS != 222 || ev.Bytes != 333 || ev.BwBps != 444 {
		t.Fatalf("审计投影丢失阶段耗时字段: %+v", ev)
	}
	if _, ok := audit.UploadTraceFromMeta(ev.Meta); !ok {
		t.Fatalf("审计投影丢失 meta.upload_trace: %+v", ev.Meta)
	}
}

func TestSummarizeUploadAudits_FirstPassCounted(t *testing.T) {
	t.Parallel()
	mk := func(object string, md5 syncpkg.UploadMD5Summary) AuditEvent {
		tr := syncpkg.NewUploadTrace("simple", time.Unix(10, 0))
		tr.SetBytes(100)
		tr.SetMD5(md5)
		return AuditEvent{
			Action: "upload", ObjectType: "file", Object: object, Result: "success",
			Meta: map[string]any{"upload_trace": tr.Snapshot(time.Unix(11, 0))},
		}
	}
	events := []AuditEvent{
		mk("first-pass.bin", syncpkg.UploadMD5Summary{Status: "converged", TotalFiles: 1, ConvergedFiles: 1, FirstPassConverged: true, TotalBlobs: 2, ConvergedBlobs: 2}),
		mk("pending.bin", syncpkg.UploadMD5Summary{Status: "pending", TotalFiles: 1, ConvergedFiles: 0, FirstPassConverged: false, TotalBlobs: 3, ConvergedBlobs: 1, PendingBlobs: 2}),
	}
	sum := audit.SummarizeUploads(events)
	if sum.TotalFiles != 2 || sum.ConvergedFiles != 1 || sum.FirstPassConvergedFiles != 1 || sum.PendingFiles != 1 {
		t.Fatalf("文件计数不符: %+v", sum)
	}
	if sum.TotalBlobs != 5 || sum.ConvergedBlobs != 3 || sum.PendingBlobs != 2 {
		t.Fatalf("blob 计数不符: %+v", sum)
	}
}

func TestRecordAudit_UploadTraceEnrichesEvent(t *testing.T) {
	t.Parallel()
	h := &Handlers{auditLogger: testLogger()}
	attachTestAudit(t, h)
	start := time.Unix(1000, 0)
	tr := syncpkg.NewUploadTrace("chunked", start)
	tr.SetBytes(2048)
	tr.SetMD5(syncpkg.UploadMD5Summary{Status: "converged", TotalFiles: 1, ConvergedFiles: 1, FirstPassConverged: true, TotalBlobs: 2, ConvergedBlobs: 2})
	tr.RecordPhase(syncpkg.PhaseIngest, start, start.Add(500*time.Millisecond), 2048)
	tr.RecordPhase(syncpkg.PhaseRemote, start.Add(500*time.Millisecond), start.Add(2500*time.Millisecond), 2048)
	ctx := syncpkg.WithUploadTrace(context.Background(), tr)
	h.RecordAudit(ctx, AuditEvent{
		Action: "upload", ObjectType: "file", Object: "trace.bin", Result: "success", TS: start.Add(3 * time.Second),
	})
	es, degraded := h.auditView().ReadEvents(context.Background(), audit.EntryFilter{Action: "upload"}, 10, true)
	if len(degraded) != 0 || len(es) != 1 {
		t.Fatalf("审计读取失败: n=%d degraded=%v", len(es), degraded)
	}
	ev := es[0]
	if ev.Step != "upload" || ev.DurMS != 3000 || ev.Bytes != 2048 || ev.BwBps <= 0 || ev.Meta == nil {
		t.Fatalf("上传审计未带上 trace 摘要字段: %+v", ev)
	}
	snap, ok := audit.UploadTraceFromMeta(ev.Meta)
	if !ok || len(snap.Phases) != 2 || !snap.MD5.FirstPassConverged || snap.MD5.TotalFiles != 1 || snap.MD5.ConvergedFiles != 1 {
		t.Fatalf("meta.upload_trace 不符: ok=%v snap=%+v", ok, snap)
	}
}

func TestUploadAuditRecord_SimpleIncludesTraceAndSummary(t *testing.T) {
	t.Parallel()
	url, _ := newAuditVolumeServer(t)
	body := []byte("upload-trace-payload")
	if st, resp := uploadFile(t, url, "trace-simple.txt", body, map[string]string{
		"X-File-Checksum": sha256hex(body),
	}); st != http.StatusOK {
		t.Fatalf("上传失败 status=%d body=%s", st, resp)
	}
	resp, err := http.Get(url + "/api/audit?action=upload")
	if err != nil {
		t.Fatalf("GET /api/audit: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/api/audit status=%d", resp.StatusCode)
	}
	var out auditview.Response
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode audit: %v", err)
	}
	if len(out.Events) != 1 {
		t.Fatalf("应恰好 1 条上传审计，实际 %d", len(out.Events))
	}
	ev := out.Events[0]
	if ev.Action != "upload" || ev.Step != "upload" || ev.Bytes != int64(len(body)) {
		t.Fatalf("上传记录字段不符: %+v", ev)
	}
	if ev.Volume != "default" {
		t.Fatalf("上传审计必须写入结构化 Volume（不能只写在 detail）: %+v", ev.Volume)
	}
	snap, ok := audit.UploadTraceFromMeta(ev.Meta)
	if !ok || snap.Mode != "simple" || len(snap.Phases) < 2 {
		t.Fatalf("upload_trace 缺失阶段: ok=%v snap=%+v", ok, snap)
	}
	hasIngest, hasWrite := false, false
	for _, p := range snap.Phases {
		if p.Name == string(syncpkg.PhaseIngest) && p.Bytes == int64(len(body)) {
			hasIngest = true
		}
		if p.Name == string(syncpkg.PhaseWrite) {
			hasWrite = true
		}
	}
	if !hasIngest || !hasWrite {
		t.Fatalf("应记录 ingest/write 阶段: %+v", snap.Phases)
	}
	if snap.MD5.Status != "converged" || snap.MD5.TotalFiles != 1 || snap.MD5.ConvergedFiles != 1 || !snap.MD5.FirstPassConverged {
		t.Fatalf("首次上传即收敛应计入记录: %+v", snap.MD5)
	}
	if out.UploadSummary == nil || out.UploadSummary.TotalFiles != 1 || out.UploadSummary.ConvergedFiles != 1 || out.UploadSummary.FirstPassConvergedFiles != 1 || out.UploadSummary.PendingFiles != 0 {
		t.Fatalf("上传记录汇总不符: %+v", out.UploadSummary)
	}
}

func TestUploadAuditRecord_ChunkedIncludesTraceAndSummary(t *testing.T) {
	t.Parallel()
	url, _ := newAuditVolumeServer(t)
	body := bytes.Repeat([]byte("chunked-trace-"), 400) // 5600B -> 2 chunks (4096)
	checksum := sha256hex(body)
	uploadID := initSession(t, url, "trace-chunked.bin", int64(len(body)), checksum)
	chunkSize := 4096
	for i := 0; i*chunkSize < len(body); i++ {
		end := min((i+1)*chunkSize, len(body))
		part := body[i*chunkSize : end]
		resp := uploadChunk(t, url, uploadID, i, sha256hex(part), part)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("chunk %d status=%d", i, resp.StatusCode)
		}
	}
	completeBody, _ := json.Marshal(map[string]string{"upload_id": uploadID})
	compResp, err := testutil.HTTPPost(url+"/upload/complete", contentTypeJSON, bytes.NewReader(completeBody))
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	defer compResp.Body.Close()
	if compResp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(compResp.Body)
		t.Fatalf("complete status=%d body=%s", compResp.StatusCode, b)
	}

	ar, err := http.Get(url + "/api/audit?action=upload")
	if err != nil {
		t.Fatalf("GET /api/audit: %v", err)
	}
	defer ar.Body.Close()
	var out auditview.Response
	if err := json.NewDecoder(ar.Body).Decode(&out); err != nil {
		t.Fatalf("decode audit: %v", err)
	}
	var ev *AuditEvent
	for i := range out.Events {
		if out.Events[i].Action == "upload" && out.Events[i].Object == "trace-chunked.bin" {
			ev = &out.Events[i]
			break
		}
	}
	if ev == nil {
		t.Fatalf("分块上传成功应产生 upload 审计记录: %+v", out.Events)
	}
	if ev.Volume != "default" {
		t.Fatalf("分块上传审计必须写入结构化 Volume: %+v", ev.Volume)
	}
	snap, ok := audit.UploadTraceFromMeta(ev.Meta)
	if !ok || snap.Mode != "chunked" || snap.Bytes != int64(len(body)) || !snap.MD5.FirstPassConverged {
		t.Fatalf("chunked upload_trace 不符: ok=%v snap=%+v", ok, snap)
	}
	need := map[string]bool{"ingest": false, "merge": false, "write": false}
	for _, p := range snap.Phases {
		if _, ok := need[p.Name]; ok {
			need[p.Name] = true
		}
	}
	for name, found := range need {
		if !found {
			t.Fatalf("chunked trace 缺少阶段 %q: %+v", name, snap.Phases)
		}
	}
	if out.UploadSummary == nil || out.UploadSummary.TotalFiles != 1 || out.UploadSummary.ConvergedFiles != 1 || out.UploadSummary.FirstPassConvergedFiles != 1 {
		t.Fatalf("chunked upload_summary 不符: %+v", out.UploadSummary)
	}
}
