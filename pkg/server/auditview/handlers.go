// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package auditview

// handlers.go 是审计读面的三个 HTTP 端点（列表 / 导出 / 冷段区间读）。
// 权限裁决、失败语义与响应契约与迁移前逐字一致（判据 32）。

import (
	"fmt"
	"io"
	"net/http"
	"strconv"

	"github.com/cocomhub/sproxy/internal/httpjson"
	"github.com/cocomhub/sproxy/pkg/audit"
)

// maxAuditListLimit 是 GET /api/audit 的 limit 上限（超过 clamp 到该值）。
const maxAuditListLimit = 500

// defaultAuditListLimit 是未提供 limit 时的默认值。
const defaultAuditListLimit = 100

// maxColdRangeBytes 是单次冷段区间读的上限（防一次拉满整段）。
const maxColdRangeBytes = 4 << 20

// HandleList 处理 GET /api/audit——Web UI 审计日志查看面板。
//
// 设计要点：
//   - 双注册：主 mux 走 authMiddleware；localMux（隧道内层）—— 审计是浏览器隧道模式下的
//     用户面操作，隧道内层必须可达（鉴权/可见性收敛见设计 §2.5/§5.7，属 M1-11/M1-15）。
//   - 未启用审计（AuditService/auditJournal 皆 nil）时返回 200 + 空 events + total 0（不 404）。
//
// query 参数：limit（缺省 100；非负整数，0 返回空页，>500 clamp；非整数/负数 ⇒ 400）、
// action/actor/mesh、since（RFC3339，非法 ⇒ 400）。
func (s *Service) HandleList(w http.ResponseWriter, r *http.Request) {
	if !s.readAllowed(r) {
		httpjson.Send(w, http.StatusForbidden, map[string]string{"error": "审计读面仅限管理员"})
		return
	}
	q := r.URL.Query()
	limit, lerr := parseAuditListLimit(q.Get("limit"))
	if lerr != nil {
		http.Error(w, "limit 参数非法，需为非负整数（0 返回空页）", http.StatusBadRequest)
		return
	}

	f, ok := FilterFromQuery(q, "since")
	if !ok {
		http.Error(w, "since 参数非法，需为 RFC3339 时间（如 2026-09-01T12:00:00Z）", http.StatusBadRequest)
		return
	}

	// 多读 1 条判断「是否还有更早的历史」（读面契约，2026-12-04）：
	// 此前 `total` 恒等于本次返回条数 ⇒ limit 截断时客户端无法区分「就这么多」与「还有更多」。
	events, degraded := s.ReadEvents(r.Context(), f, limit+1, true)
	truncated := len(events) > limit
	if truncated {
		events = events[:limit]
	}
	resp := Response{
		Events: events, Total: len(events), Truncated: truncated,
		Partial: len(degraded) > 0, PartialReasons: degraded,
	}
	if f.Action == "upload" {
		// 上传记录聚合统计需覆盖全部匹配记录（不受 limit 截断影响；仅管理员读面按需查询）。
		allEvents, _ := s.ReadEvents(r.Context(), f, 0, false)
		sum := audit.SummarizeUploads(allEvents)
		resp.UploadSummary = &sum
	}
	httpjson.Send(w, http.StatusOK, resp)
}

// parseAuditListLimit 解析审计列表的 limit（缺省 100；非负整数；>500 clamp）。
func parseAuditListLimit(raw string) (int, error) {
	if raw == "" {
		return defaultAuditListLimit, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("非法 limit: %q", raw)
	}
	if n > maxAuditListLimit {
		n = maxAuditListLimit
	}
	return n, nil
}

// HandleColdSegment 处理 GET /api/audit/cold/seg——按区间读取**已归档冷段**的一段字节
// （取证式随机读：管理员按需取任意区间，不必整段下载）。
//
// 参数：`path`（必须来自 ListCold 的白名单，防目录穿越）、`offset`、`length`
// （缺省 0 / 64KiB，上限 maxColdRangeBytes）。响应带 `X-Audit-Segment-Size` 与
// `Content-Range: bytes off-end-1/size` 便于客户端续读。
//
// 能力来源：`pkg/audit.OpenRange`（→ `sync.RangeReader`）—— 远端卷也只传输所需区间。
func (s *Service) HandleColdSegment(w http.ResponseWriter, r *http.Request) {
	if !s.readAllowed(r) {
		httpjson.Send(w, http.StatusForbidden, map[string]string{"error": "审计读面仅限管理员"})
		return
	}
	coldFS := s.coldFS()
	if coldFS == nil {
		httpjson.Send(w, http.StatusNotFound, map[string]string{"error": "审计归档未启用"})
		return
	}
	ctx := r.Context()
	segs, err := audit.ListCold(ctx, coldFS, "")
	if err != nil {
		s.warn("审计冷段清单读取失败", err)
		http.Error(w, "冷段清单不可用", http.StatusInternalServerError)
		return
	}
	want := r.URL.Query().Get("path")
	var seg audit.ColdSegment
	found := false
	for _, seg0 := range segs {
		if seg0.Path == want {
			seg, found = seg0, true
			break
		}
	}
	if !found {
		// 不在白名单 ⇒ 404（不区分「不存在」与「无权」，避免探测）。
		http.NotFound(w, r)
		return
	}
	off, n, ok := coldRangeParams(r, seg.Size)
	if !ok {
		http.Error(w, "offset/length 非法", http.StatusBadRequest)
		return
	}
	if n == 0 { // 空区间：不调用 OpenRange（0=整段）/不设倒置 Content-Range，直接 200 空体
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.Header().Set("X-Audit-Segment-Size", strconv.FormatInt(seg.Size, 10))
		w.Header().Set("Content-Length", "0")
		w.WriteHeader(http.StatusOK)
		return
	}
	rc, oerr := audit.OpenRange(ctx, coldFS, seg, off, n)
	if oerr != nil {
		s.warn("审计冷段区间读失败", oerr)
		http.Error(w, "冷段区间读失败", http.StatusInternalServerError)
		return
	}
	data, rerr := readColdSegmentRange(rc, n)
	_ = rc.Close()
	if rerr != nil {
		s.warn("审计冷段区间读短读/失败", rerr)
		http.Error(w, "冷段区间读失败", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("X-Audit-Segment-Size", strconv.FormatInt(seg.Size, 10))
	w.Header().Set("Content-Length", strconv.FormatInt(n, 10))
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", off, off+n-1, seg.Size))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// readColdSegmentRange 从区间流精确读取 n 字节（短读/超读/读错均返回错误；不得静默截断）。
func readColdSegmentRange(r io.Reader, n int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, n+1))
	if err != nil {
		return nil, fmt.Errorf("读取冷段区间失败: %w", err)
	}
	if int64(len(data)) != n {
		return nil, fmt.Errorf("冷段区间长度不符: 期望 %d 字节，实际 %d", n, len(data))
	}
	return data, nil
}

// coldRangeParams 解析并夹紧 (offset,length) 到 [0,size)。
func coldRangeParams(r *http.Request, size int64) (off, n int64, ok bool) {
	q := r.URL.Query()
	off = 0
	if v := q.Get("offset"); v != "" {
		parsed, err := strconv.ParseInt(v, 10, 64)
		if err != nil || parsed < 0 {
			return 0, 0, false
		}
		off = parsed
	}
	n = 64 << 10
	if v := q.Get("length"); v != "" {
		parsed, err := strconv.ParseInt(v, 10, 64)
		if err != nil || parsed < 0 {
			return 0, 0, false
		}
		n = parsed
	}
	if n > maxColdRangeBytes {
		n = maxColdRangeBytes
	}
	if off > size {
		off = size
	}
	if off+n > size {
		n = size - off
	}
	return off, n, true
}

// HandleExport 处理 GET /api/audit/export——审计日志导出（JSON 数组，按 TS 升序）。
//
// 与 /api/audit 同一读面实现（ReadEvents），导出为全量正序（运维面：CLI/脚本/collector）。
// query 参数：action/actor/mesh（同 /api/audit）、after_ts（RFC3339，非法 ⇒ 400）。
func (s *Service) HandleExport(w http.ResponseWriter, r *http.Request) {
	if !s.readAllowed(r) {
		httpjson.Send(w, http.StatusForbidden, map[string]string{"error": "审计读面仅限管理员"})
		return
	}
	f, ok := FilterFromQuery(r.URL.Query(), "after_ts")
	if !ok {
		http.Error(w, "after_ts 参数非法，需为 RFC3339 时间（如 2026-09-01T12:00:00Z）", http.StatusBadRequest)
		return
	}
	events, degraded := s.ReadEvents(r.Context(), f, 0, false)
	if len(degraded) > 0 {
		// 导出是流式数组：不能塞字段 ⇒ 用响应头标注「这次导出不完整」（客户端可感知）。
		w.Header().Set("X-Audit-Partial", "1")
		for _, reason := range degraded {
			s.warn("审计导出不完整（"+reason+"）", nil)
		}
	}
	httpjson.Send(w, http.StatusOK, events)
}
