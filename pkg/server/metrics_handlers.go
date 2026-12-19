// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"bufio"
	"crypto/subtle"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/internal/httpx"

	"github.com/cocomhub/sproxy/pkg/server/hubview"

	"github.com/cocomhub/sproxy/pkg/cloud"
	"github.com/cocomhub/sproxy/pkg/volume/registry"

	"github.com/cocomhub/sproxy/pkg/server/metrics"
	"github.com/cocomhub/sproxy/pkg/server/slo"
	"github.com/cocomhub/sproxy/pkg/tunnel/hub"
	"github.com/cocomhub/sproxy/pkg/tunnel/mux"
	"github.com/cocomhub/sproxy/pkg/tunnel/xfer/builtin"
	"github.com/cocomhub/sproxy/pkg/volume/capacity"
)

// RecordMeshDial 记录一次 mesh 载体建链（转发到 metrics.Metrics；无 metrics 时不 panic）。
func (h *Handlers) RecordMeshDial(carrier, node, service, path string, fellBack bool) {
	h.metrics.RecordMeshDial(carrier, node, service, path, fellBack)
}

// RecordRemoteWriteDenied 记录一次跨节点写面授权拒绝（转发到 metrics.Metrics；无 metrics 时不 panic）。
func (h *Handlers) RecordRemoteWriteDenied(reason, node string) {
	h.metrics.RecordRemoteWriteDenied(reason, node)
}

// writeHubNodeMetrics 输出 per-node 链路质量指标（roadmap P2 节点级状态仪表）：
// sproxy_hub_node_quality{node}（0/1/2 分档）+ sproxy_hub_node_retransmits{node} +
// sproxy_hub_node_errors{node} + sproxy_hub_node_connected_seconds{node}。
func (h *Handlers) writeHubNodeMetrics(b *strings.Builder, r *http.Request) {
	mesh := meshFromRequest(r)
	for _, n := range hubNodesForRequest(h.routeTable, mesh) {
		writeHubNodeGauge(b, h, n, mesh)
	}
}

// hubNodesForRequest 返回请求涉及的节点集合：指定 mesh 时列该 mesh；否则跨全部
// mesh 按节点 ID 去重汇总。
func hubNodesForRequest(rt *hub.MeshRouteTable, mesh string) []hub.NodeInfo {
	if mesh != "" {
		return rt.List(mesh)
	}
	seen := map[hub.NodeID]bool{}
	var nodes []hub.NodeInfo
	for _, m := range rt.AllMeshes() {
		for _, n := range rt.List(m) {
			if !seen[n.ID] {
				seen[n.ID] = true
				nodes = append(nodes, n)
			}
		}
	}
	return nodes
}

// writeHubNodeGauge 输出单个节点的质量分档与链路指标明细（质量/重传/错误/连接时长/RTT）。
func writeHubNodeGauge(b *strings.Builder, h *Handlers, n hub.NodeInfo, mesh string) {
	node := string(n.ID)
	q := hubview.QualityRank(h.ensureHubViewService().QualityFor(node, mesh))
	metrics.WriteLabeledGauge(b, "sproxy_hub_node_quality", "Per-node link quality tier (0=healthy 1=degraded 2=stale)", map[string]string{"node": node}, int64(q))
	metrics.WriteHubNodeLinkGauge(b, n, node)
}

// aggregateMuxMetrics 从 MeshRouteTable 中所有已注册 mux 实例聚合 mux 级指标
// （跨全部 mesh 汇总，/metrics 为运维面，不区分调用方 mesh）。
// 返回 nil 表示没有可用的 mux 实例。
func (h *Handlers) aggregateMuxMetrics() *mux.Metrics {
	if h.routeTable == nil {
		return nil
	}
	var total mux.Metrics
	found := false
	for _, mesh := range h.routeTable.AllMeshes() {
		for _, n := range h.routeTable.List(mesh) {
			if n.Mux == nil {
				continue
			}
			found = true
			metrics.AccumulateNodeMuxMetrics(&total, n)
		}
	}
	if !found {
		return nil
	}
	return &total
}

// uploadCoreCountsProvider 是**可选能力**：外部后端上报「上传内核路径计数」（原始整数，
// 避免 pkg/server 依赖具体后端类型）。实现方：pkg/volume/ext/baidupcs 的 Storage 经
// cmd/sproxy 的 backend 包装器**转发**（透明装饰器必须转发能力，否则此处恒探测不到）。
type uploadCoreCountsProvider interface {
	UploadCoreStatsCounts() (used, degraded, failed, legacyMode, noDeps int64)
}

// uploadCoreCountsOf 探测外部后端是否提供上传内核路径计数。
func uploadCoreCountsOf(ext registry.ExternalBackend) (used, degraded, failed, legacyMode, noDeps int64, ok bool) {
	if ext == nil {
		return 0, 0, 0, 0, 0, false
	}
	p, okp := ext.(uploadCoreCountsProvider)
	if !okp {
		return 0, 0, 0, 0, 0, false
	}
	used, degraded, failed, legacyMode, noDeps = p.UploadCoreStatsCounts()
	return used, degraded, failed, legacyMode, noDeps, true
}

// renderVolumeWatermarks 把每卷已用/容量水位注入指标并输出（装配层版：卷集合来自 Handlers）。
func (h *Handlers) renderVolumeWatermarks(b *strings.Builder, m *metrics.Metrics) {
	if h != nil && h.volSet != nil {
		for _, v := range h.volSet.All() {
			// 未知用量不写指标（写 0 会让水位告警误以为卷是空的）。
			if usage, known := h.volumeUsageCached(v, metricsVolumeUsageTTL); known {
				m.SetVolumeUsage(v.Name, usage, v.Capacity)
			}
			// 上传内核路径计数（仅当后端提供该能力时输出；本地卷/未实现后端不产生噪声）。
			if used, deg, fail, legacy, nodeps, ok := uploadCoreCountsOf(h.volSet.ExternalFor(v.Owner, v.Name)); ok {
				m.SetVolumeUploadCore(v.Name, used, deg, fail, legacy, nodeps)
			}
		}
	}
	metrics.WriteGaugeSamples(b, "sproxy_storage_usage_bytes", "Per-volume used bytes (disk watermark)", m.VolumeUsageSamples())
	metrics.WriteGaugeSamples(b, "sproxy_storage_capacity_bytes", "Per-volume capacity bytes (0/absent = unlimited)", m.VolumeCapSamples())
	// 上传内核路径计数（按卷+mode）：生产可直接看出"内核在不在跑、为何没跑"。
	metrics.WriteLabeledCounter(b, "sproxy_volume_upload_core_total",
		"Per-volume upload-core path counts by mode (used/degraded/failed/legacy_mode/no_deps)",
		m.VolumeUploadCoreSamples())
}

// MetricsHandler 返回 GET /metrics 的 HTTP handler。
// 使用 Prometheus 文本格式（仅标准库，无依赖）。
func (h *Handlers) MetricsHandler(w http.ResponseWriter, r *http.Request) {
	m := h.metrics
	w.Header().Set(headerContentType, httpx.ContentTypeTextPlain)
	if m == nil {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("# No metrics collected\n"))
		return
	}

	w.WriteHeader(http.StatusOK)

	var b strings.Builder
	// 按子系统分块渲染（拆分只为可读性；**输出顺序与逐字节内容必须保持原样**，
	// 因为面板/告警按指标名消费，顺序变化会让 golden diff 无谓抖动）。
	h.renderCoreMetrics(&b, m)
	h.renderXferMetrics(&b)
	h.renderMuxMetrics(&b)
	h.renderHubMetrics(&b, r, m)
	h.renderUsageAndVolumeIO(&b, m)
	h.renderVolumeStateAndCache(&b, m)
	h.renderQuotaAndRuntime(&b, m)
	h.renderCloudMetrics(&b)

	_, _ = w.Write([]byte(b.String()))
}

// renderCoreMetrics 输出最基础的一组：请求分档 / SLO / per-route / 字节与文件计数 /
// 审计丢弃与轮转 / 关键帧统计。
func (h *Handlers) renderCoreMetrics(b *strings.Builder, m *metrics.Metrics) {
	metrics.WriteMetric(b, "sproxy_requests_total", "counter", "Total HTTP requests", m.RequestsTotal.Load())
	metrics.WriteMetric(b, "sproxy_requests_2xx", "counter", "HTTP 2xx requests", m.Requests2XX.Load())
	metrics.WriteMetric(b, "sproxy_requests_4xx", "counter", "HTTP 4xx requests", m.Requests4XX.Load())
	metrics.WriteMetric(b, "sproxy_requests_5xx", "counter", "HTTP 5xx requests", m.Requests5XX.Load())
	m.RenderSLOMetrics(b)
	// SLO 错误预算（配置驱动；未配置 ⇒ 整组不输出，与 gauge 语义一致）。
	h.renderErrorBudgetMetrics(b)
	// per-route 指标（设计 §2.2）：route × class 计数 + 单路由延迟直方图。
	m.WriteRouteMetrics(b)
	metrics.WriteMetric(b, "sproxy_bytes_uploaded", "counter", "Total bytes uploaded", m.BytesUploaded.Load())
	metrics.WriteMetric(b, "sproxy_bytes_downloaded", "counter", "Total bytes downloaded", m.BytesDownloaded.Load())
	metrics.WriteMetric(b, "sproxy_active_connections", "gauge", "Currently active connections", m.ActiveConnections.Load())
	metrics.WriteMetric(b, "sproxy_files_uploaded", "counter", "Total files uploaded", m.FilesUploaded.Load())
	metrics.WriteMetric(b, "sproxy_files_downloaded", "counter", "Total files downloaded", m.FilesDownloaded.Load())
	metrics.WriteMetric(b, "sproxy_files_deleted", "counter", "Total files deleted", m.FilesDeleted.Load())
	metrics.WriteMetric(b, "sproxy_audit_dropped_total", "counter", "Audit entries dropped WITHOUT being persisted (real loss)", m.AuditDropped.Load())
	metrics.WriteMetric(b, "sproxy_audit_evicted_total", "counter", "Audit entries evicted from the hot index after being persisted (not a loss)", m.AuditEvicted.Load())
	metrics.WriteMetric(b, "sproxy_audit_write_failed_total", "counter", "Audit journal write failures", m.AuditWriteFailed.Load())
	metrics.WriteMetric(b, "sproxy_audit_hook_panics_total", "counter", "Audit downstream hook panics (isolated)", m.AuditHookPanics.Load())
	metrics.WriteLabeledCounter(b, "sproxy_audit_rotate_total", "Audit segment rotations by reason", m.AuditRotateSamples())
	metrics.WriteLabeledCounter(b, "sproxy_cloud_task_failed_total",
		"Cloud download task failures by reason class", m.CloudTaskFailedSamples())
	metrics.WriteMetric(b, "sproxy_keyframe_fmp4_total", "counter", "Uploads detected as fragmented MP4 (fMP4, no global stss) — decision input for mp4ff switch", m.KeyframeFragmented.Load())
}

// renderXferMetrics 输出传输层连接级指标（xfer TCP 内置 + 装配层注入的 WS/QUIC）。
//
// `h.xferMetrics == nil` ⇒ 只输出 TCP 组（零回归：未装配 ext 模块时不伪造 WS/QUIC 行）。
func (h *Handlers) renderXferMetrics(b *strings.Builder) {
	// 传输层连接级指标（xfer TCP：FromNetConn 包装的连接消息/字节计数）。
	tm := builtin.Metrics()
	// WS/QUIC 传输级指标（roadmap 6.x P1 残余）：装配层注入的 provider
	// （cmd/sproxy 经 go.work import ext/ws + ext/quic）；nil = 不输出。
	var wm, qm metrics.XferConnMetrics
	if h.xferMetrics != nil {
		xm := h.xferMetrics.XferMetrics()
		wm = xm.WS
		qm = xm.QUIC
	}
	metrics.WriteMetric(b, "sproxy_xfer_tcp_conns_opened_total", "counter", "TCP xfer connections opened (FromNetConn wraps)", tm.ConnsOpened)
	metrics.WriteMetric(b, "sproxy_xfer_tcp_conns_closed_total", "counter", "TCP xfer connections closed", tm.ConnsClosed)
	metrics.WriteMetric(b, "sproxy_xfer_tcp_messages_sent_total", "counter", "TCP xfer messages sent", tm.MessagesSent)
	metrics.WriteMetric(b, "sproxy_xfer_tcp_messages_recv_total", "counter", "TCP xfer messages received", tm.MessagesRecv)
	metrics.WriteMetric(b, "sproxy_xfer_tcp_bytes_sent_total", "counter", "TCP xfer payload bytes sent", tm.BytesSent)
	metrics.WriteMetric(b, "sproxy_xfer_tcp_bytes_recv_total", "counter", "TCP xfer payload bytes received", tm.BytesRecv)
	metrics.WriteMetric(b, "sproxy_xfer_ws_conns_opened_total", "counter", "WS xfer connections opened", wm.ConnsOpened)
	metrics.WriteMetric(b, "sproxy_xfer_ws_conns_closed_total", "counter", "WS xfer connections closed", wm.ConnsClosed)
	metrics.WriteMetric(b, "sproxy_xfer_ws_messages_sent_total", "counter", "WS xfer messages sent", wm.MessagesSent)
	metrics.WriteMetric(b, "sproxy_xfer_ws_messages_recv_total", "counter", "WS xfer messages received", wm.MessagesRecv)
	metrics.WriteMetric(b, "sproxy_xfer_ws_bytes_sent_total", "counter", "WS xfer payload bytes sent", wm.BytesSent)
	metrics.WriteMetric(b, "sproxy_xfer_ws_bytes_recv_total", "counter", "WS xfer payload bytes received", wm.BytesRecv)
	metrics.WriteMetric(b, "sproxy_xfer_quic_conns_opened_total", "counter", "QUIC xfer connections opened", qm.ConnsOpened)
	metrics.WriteMetric(b, "sproxy_xfer_quic_conns_closed_total", "counter", "QUIC xfer connections closed", qm.ConnsClosed)
	metrics.WriteMetric(b, "sproxy_xfer_quic_messages_sent_total", "counter", "QUIC xfer messages sent", qm.MessagesSent)
	metrics.WriteMetric(b, "sproxy_xfer_quic_messages_recv_total", "counter", "QUIC xfer messages received", qm.MessagesRecv)
	metrics.WriteMetric(b, "sproxy_xfer_quic_bytes_sent_total", "counter", "QUIC xfer payload bytes sent", qm.BytesSent)
	metrics.WriteMetric(b, "sproxy_xfer_quic_bytes_recv_total", "counter", "QUIC xfer payload bytes received", qm.BytesRecv)
}

// renderMuxRejectMetrics 输出进程级拒流计数（total / acceptCh 满 / maxStreams）。
// 单独 helper 便于单测精确断言字节输出，不依赖 RouteTable 装配。
func renderMuxRejectMetrics(b *strings.Builder, total, acceptChFull, maxStreams int64) {
	metrics.WriteMetric(b, "sproxy_mux_streams_rejected_total", "counter",
		"Mux streams rejected in this process (acceptCh full + max streams + peer reject)", total)
	metrics.WriteMetric(b, "sproxy_mux_streams_rejected_accept_ch_total", "counter",
		"Mux streams rejected because acceptCh was full", acceptChFull)
	metrics.WriteMetric(b, "sproxy_mux_streams_rejected_max_streams_total", "counter",
		"Mux streams rejected because maxStreams was reached", maxStreams)
}

// renderMuxMetrics 输出 mux 级指标（从 RouteTable 实时聚合；无 RouteTable ⇒ 聚合组不输出）。
// 拒流计数是**进程级**（含不在 RouteTable 的 xfer listener mux），故无条件输出。
func (h *Handlers) renderMuxMetrics(b *strings.Builder) {
	total, accChFull, maxStreams := mux.ProcessStreamRejections()
	renderMuxRejectMetrics(b, total, accChFull, maxStreams)

	// Mux 级指标（从 RouteTable 实时聚合）
	if mm := h.aggregateMuxMetrics(); mm != nil {
		metrics.WriteMetric(b, "sproxy_mux_streams_opened", "counter", "Mux streams opened", mm.Streams.Opened.Load())
		metrics.WriteMetric(b, "sproxy_mux_streams_active", "gauge", "Currently active mux streams (acceptor-side streams are only reaped when the peer closes; a growing count with idle streams hints at a stuck peer)", mm.Streams.Active.Load())
		metrics.WriteMetric(b, "sproxy_mux_streams_active_max", "gauge", "Peak concurrent active mux streams", mm.Streams.MaxActive.Load())
		metrics.WriteMetric(b, "sproxy_mux_stream_longest_idle_nanos", "gauge", "Longest idle time among currently active mux streams in nanoseconds (growing = suspected leaked stream from a stuck peer)", mm.LongestIdleNanos.Load())
		metrics.WriteMetric(b, "sproxy_mux_bytes_read", "counter", "Mux bytes read", mm.Streams.BytesRead.Load())
		metrics.WriteMetric(b, "sproxy_mux_bytes_written", "counter", "Mux bytes written", mm.Streams.BytesWritten.Load())
		metrics.WriteMetric(b, "sproxy_mux_frames_sent", "counter", "Mux frames sent", mm.FramesSent.Load())
		metrics.WriteMetric(b, "sproxy_mux_frames_received", "counter", "Mux frames received", mm.FramesReceived.Load())
		metrics.WriteMetric(b, "sproxy_mux_pings_sent", "counter", "Mux pings sent", mm.PingsSent.Load())
		metrics.WriteMetric(b, "sproxy_mux_pongs_received", "counter", "Mux pongs received", mm.PongsReceived.Load())
		metrics.WriteMetric(b, "sproxy_mux_pongs_sent", "counter", "Mux pongs written in reply to pings", mm.PongsSent.Load())
		metrics.WriteMetric(b, "sproxy_mux_pongs_coalesced", "counter", "Ping replies deferred to the ticker because the write queue was full", mm.PongsCoalesced.Load())
		metrics.WriteMetric(b, "sproxy_mux_pongs_dropped", "counter", "Ping replies dropped because the send failed (self-healing; not counted as errors)", mm.PongsDropped.Load())
		metrics.WriteMetric(b, "sproxy_mux_datagram_handler_drops", "counter", "Datagrams dropped by the registered datagram handler (reported by the handler)", mm.DatagramHandlerDrops.Load())
		metrics.WriteMetric(b, "sproxy_mux_stream_datach_max_frames", "gauge", "Max observed per-stream receive channel occupancy in frames (capacity 64; overflow goes to the per-stream overflow buffer)", mm.DataChMaxFrames.Load())
		metrics.WriteMetric(b, "sproxy_mux_stream_overflow_spills", "counter", "Frames moved to the per-stream overflow buffer because the receive channel was full (previously blocked the read loop)", mm.StreamOverflowSpills.Load())
		metrics.WriteMetric(b, "sproxy_mux_stream_window_violations", "counter", "Streams aborted because the peer exceeded its flow-control window (fail-closed, connection kept alive)", mm.StreamWindowViolations.Load())
		metrics.WriteMetric(b, "sproxy_mux_retransmits_total", "counter", "Frames successfully retransmitted after a transient send failure (growing = connection quality degradation)", mm.Retransmits.Load())
		metrics.WriteMetric(b, "sproxy_mux_retransmit_queue_full_total", "counter", "Muxes closed because the retransmit queue filled (>=256 pending frames failed to send; connection unusable)", mm.RetransmitQueueFull.Load())
		metrics.WriteMetric(b, "sproxy_mux_retransmit_exhausted_total", "counter", "Muxes closed because retransmit retries were exhausted (backoff budget spent; connection unusable)", mm.RetransmitExhausted.Load())
		metrics.WriteMetric(b, "sproxy_mux_stream_buffered_max_bytes", "gauge", "Max observed bytes received but not yet consumed by the application for a single stream (window-bounded)", mm.MaxBufferedBytes.Load())
		metrics.WriteReadLoopBlock(b, "push", "a stream receive-buffer push (receiver-side backpressure)", &mm.ReadLoopPush)
		metrics.WriteReadLoopBlock(b, "datagram", "a synchronous datagram handler call", &mm.ReadLoopDatagram)
		metrics.WriteReadLoopBlock(b, "pong", "a ping reply", &mm.ReadLoopPong)
		metrics.WriteMetric(b, "sproxy_mux_errors", "counter", "Mux errors", mm.Errors.Load())
		metrics.WriteMetric(b, "sproxy_mux_stream_errors", "counter", "Mux stream errors", mm.Streams.Errors.Load())
	}
}

// renderHubMetrics 输出 Hub 级 + 跨节点带标签指标（W4）。
func (h *Handlers) renderHubMetrics(b *strings.Builder, r *http.Request, m *metrics.Metrics) {
	// Hub 级指标：按调用方 mesh 统计（无 mesh 请求时汇总所有 mesh）。
	if rt := h.routeTable; rt != nil {
		count := 0
		if mesh := meshFromRequest(r); mesh != "" {
			count = rt.NodeCount(mesh)
		} else {
			for _, m := range rt.AllMeshes() {
				count += rt.NodeCount(m)
			}
		}
		metrics.WriteMetric(b, "sproxy_hub_nodes_connected", "gauge", "Current number of connected relay nodes", int64(count))
		// 节点级状态仪表（roadmap P2）：per-node 质量分档 + 链路指标明细。
		// 质量分档：0=healthy 1=degraded 2=stale（与 /api/hub/services 同语义）。
		h.writeHubNodeMetrics(b, r)
	}
	// W4：跨节点带标签指标（载体/回落/写面拒绝）。
	metrics.WriteLabeledCounter(b, "sproxy_mesh_dial_total", "Successful mesh link establishments by carrier and target", m.MeshDialSamples())
	metrics.WriteLabeledCounter(b, "sproxy_mesh_dial_fallback_total", "Mesh dials that fell back to relay after a failed direct attempt", m.MeshDialFallbackSamples())
	metrics.WriteLabeledCounter(b, "sproxy_remote_write_denied_total", "Remote write authorization denials by reason and peer node", m.RemoteWriteDeniedSamples())
	// 限流拒绝计数（roadmap 12.1-6 片 2）：scope=ip/endpoint/global/concurrent。
	metrics.WriteLabeledCounter(b, "sproxy_rate_limit_rejected_total", "Rate limit rejections by scope and request path", m.RateLimitRejectedSamples())
}

// renderUsageAndVolumeIO 输出 owner 维度计量报告与卷健康指标。
func (h *Handlers) renderUsageAndVolumeIO(b *strings.Builder, m *metrics.Metrics) {
	// 计量报告（roadmap 11.10-⑩）owner 维度：per-owner 上传/下载字节（运维可对账）。
	metrics.WriteLabeledCounter(b, "sproxy_usage_upload_bytes_total", "Per-owner upload bytes (usage report)", m.UsageUploadSamples())
	metrics.WriteLabeledCounter(b, "sproxy_usage_download_bytes_total", "Per-owner download bytes (usage report)", m.UsageDownloadSamples())

	// 卷健康指标（roadmap §3 P1）：每卷读写延迟/失败率（volume+op 标签）。
	metrics.WriteLabeledCounter(b, "sproxy_volume_io_total", "Per-volume IO requests by operation (upload/download)", m.VolumeIOSamples())
	metrics.WriteLabeledCounter(b, "sproxy_volume_io_failures_total", "Per-volume IO failures by operation (failure rate = failures / total)", m.VolumeIOFailuresSamples())
	metrics.WriteLabeledCounter(b, "sproxy_volume_io_latency_nanos_total", "Per-volume cumulative IO latency in nanoseconds by operation", m.VolumeIOLatencySamples())

	// 请求级 RangeIntent（2026-12-19）：判断顺序提升/精确读/跳过原因是否生效。
	metrics.WriteLabeledCounter(b, "sproxy_range_intent_total", "Range download requests with request-level RangeIntent by endpoint and mode (exact/promote/normal)", m.RangeIntentSamples())
	metrics.WriteLabeledCounter(b, "sproxy_range_intent_requested_bytes_total", "Requested bytes carried by RangeIntent by endpoint and mode", m.RangeIntentBytesSamples())
	metrics.WriteLabeledCounter(b, "sproxy_range_intent_skipped_total", "Range download requests where RangeIntent was skipped by endpoint and reason", m.RangeIntentSkippedSamples())
}

// renderVolumeStateAndCache 输出卷磁盘水位、派生状态（卷状态缓存 + 搜索索引）与
// 远程卷本地缓存池指标。
func (h *Handlers) renderVolumeStateAndCache(b *strings.Builder, m *metrics.Metrics) {
	// 卷磁盘水位（roadmap 11.5-⑪）：每卷 usage/capacity gauge（Prometheus 告警模板
	// sproxy_storage_usage_bytes / sproxy_storage_capacity_bytes 消费；从卷集合注入）。
	h.renderVolumeWatermarks(b, m)

	// 派生状态（卷状态缓存 + 搜索索引）的可观测面（审计 2026-10-29 P2-5）：
	// 命中率判断缓存是否生效/被进程外改动打穿；索引规模与重建次数判断内存与陈旧。
	h.renderIndexCacheMetrics(b, m)

	// 远程卷本地缓存池（设计 §15）：命中率/淘汰/核对/降级与逐池用量。
	// 与上方 `sproxy_volume_cache_*`（卷状态**内存**缓存，同为 "cache" 但另一子系统）
	// 前缀刻意不同（`sproxy_remote_cache_*`），避免面板上两个语义混在一起。
	h.cacheWiring.RenderRemoteCacheMetrics(b)
}

// renderQuotaAndRuntime 输出配额账本健康面、备份任务计数、rebalance 进度与进程堆分配。
func (h *Handlers) renderQuotaAndRuntime(b *strings.Builder, m *metrics.Metrics) {
	// 重复文件发现（11.5-⑦）：扫描是重 IO 操作，必须能回答「有人在跑吗」「上次扫出多少」。
	// 扫描计数恒输出 HELP/TYPE（counter 语义：累计量要可发现）；可回收字节只在扫过之后输出
	// （gauge 语义：从未扫描 ⇒ 指标不存在，而不是显示 0 —— 0 是合法结果「确实没有重复」）。
	metrics.WriteLabeledCounter(b, "sproxy_dedup_scan_total",
		"Duplicate-finder scans by result (ok/truncated/error)", m.DedupScanSamples())
	if n := m.DedupDuplicateBytes(); n >= 0 {
		metrics.WriteMetric(b, "sproxy_dedup_duplicate_bytes", "gauge",
			"Reclaimable bytes found by the last duplicate-finder scan", n)
	}
	// 配额账本（**唯一实现**）的健康面：分片损坏与「降级 ⇒ 拒写」都必须可告警
	// （「限额被静默放宽」是本项目认定的最危险形态）。
	metrics.WriteMetric(b, "sproxy_quota_ledger_corrupt_total", "counter",
		"Quota ledger shards found corrupt/unparsable (writes fail closed until repaired)",
		capacity.CorruptLedgerCount())
	metrics.WriteMetric(b, "sproxy_quota_ledger_degraded_total", "counter",
		"Writes rejected because the quota ledger is degraded",
		capacity.LedgerDegradedCount())
	// 账本退回内存（卷 FS 承载不了账本）：进程内强制仍在，但**跨进程可见性失效** ⇒
	// 必须可告警（「降级必须可观测」是既定原则，设计 §3.6.2）。
	metrics.WriteMetric(b, "sproxy_quota_ledger_mem_fallback_total", "counter",
		"Volumes whose quota ledger fell back to in-memory (cross-process visibility lost; local enforcement retained)",
		capacity.LedgerMemFallbackCount())

	// 基线注入失败（盘满/远端抖动）⇒ 基线丢失 ⇒ 重建后从 0 起算（fail-open）⇒ 该卷已
	// fail-closed 拒写；此计数是唯一的可观测面（独立审核 P2，2026-10-18）。
	metrics.WriteMetric(b, "sproxy_quota_ledger_baseline_fail_total", "counter",
		"Volumes whose quota ledger baseline injection failed (volume is fail-closed until fixed)",
		capacity.LedgerBaselineFailCount())

	// 备份/同步任务计数（roadmap 11.5-⑪）：配合 SproxyBackupSyncFailures 告警。
	metrics.WriteMetric(b, "sproxy_backup_tasks_total", "counter", "Total backup/sync tasks recorded", m.BackupTasks())
	metrics.WriteMetric(b, "sproxy_backup_tasks_failed_total", "counter", "Total backup/sync tasks that failed", m.BackupTasksFailed())

	// rebalance 迁移进度（roadmap 3.3 P1 残余：#440 后补）：按 from/to 维度输出进行中任务的
	// 迁移百分比（gauge；无任务时无样本——与 volume_io 不同，进度是「瞬时」而非「累计」）。
	metrics.WriteGaugeSamples(b, "sproxy_rebalance_progress", "Volume rebalance migration progress percent by from/to volume pair (in-flight only)", h.rebalanceProg.Samples())

	// 进程级堆分配指标（roadmap 6.3 P2 内存观测）：runtime.MemStats 拉取时采样。
	writeHeapMetrics(b)
}

// renderCloudMetrics 输出云端下载/转存/hybrid/GCID 指标。
func (h *Handlers) renderCloudMetrics(b *strings.Builder) {
	// 云端下载指标
	if cm := h.cloudMgr; cm != nil && cm.Metrics() != nil {
		cmMetrics := cm.Metrics()
		metrics.WriteMetric(b, "sproxy_cloud_tasks_created", "counter", "Total cloud download tasks created", cmMetrics.TasksCreated.Load())
		metrics.WriteMetric(b, "sproxy_cloud_tasks_completed", "counter", "Total cloud download tasks completed", cmMetrics.TasksCompleted.Load())
		metrics.WriteMetric(b, "sproxy_cloud_tasks_failed", "counter", "Total cloud download tasks failed", cmMetrics.TasksFailed.Load())
		metrics.WriteMetric(b, "sproxy_cloud_tasks_cancelled", "counter", "Total cloud download tasks cancelled", cmMetrics.TasksCancelled.Load())
		// 人工处理动作（按 action + result 分标签）：观察用户最常用哪种处理方式。
		metrics.WriteLabeledCounter(b, "sproxy_cloud_task_actions_total",
			"Cloud task manual actions by action and result", cloudTaskActionSamples(cmMetrics))
		metrics.WriteMetric(b, "sproxy_cloud_bytes_downloaded", "counter", "Total bytes downloaded by cloud downloader", cmMetrics.BytesDownloaded.Load())
		metrics.WriteMetric(b, "sproxy_cloud_active_downloads", "gauge", "Currently active cloud downloads", cmMetrics.ActiveDownloads.Load())
		// 转存（transfer）指标（NH-P2：此前计数但零导出，不可观测）
		metrics.WriteMetric(b, "sproxy_cloud_transfers_succeeded", "counter", "Total transfer (download to volume) succeeded", cmMetrics.TransfersSucceeded.Load())
		metrics.WriteMetric(b, "sproxy_cloud_transfers_failed", "counter", "Total transfer failed", cmMetrics.TransfersFailed.Load())
		metrics.WriteMetric(b, "sproxy_cloud_transfer_target_errors", "counter", "Transfer target volume errors", cmMetrics.TransferTargetErrors.Load())
		metrics.WriteMetric(b, "sproxy_cloud_transfer_file_errors", "counter", "Transfer file content errors", cmMetrics.TransferFileErrors.Load())
	}
	metrics.WriteHybridMetrics(b)
	metrics.WriteGCIDMetrics(b)
}

// renderIndexCacheMetrics 输出卷状态缓存与搜索索引的指标（gauge/counter）。
// 未装配（nil）⇒ 不输出该组（零回归，不伪造 0）。
func (h *Handlers) renderIndexCacheMetrics(b *strings.Builder, m *metrics.Metrics) {
	if h == nil {
		return
	}
	if c := h.stateCache; c != nil {
		hits, misses, entries := c.Stats()
		metrics.WriteMetric(b, "sproxy_volume_cache_hits_total", "counter",
			"Volume state cache hits (list served without回源)", hits)
		metrics.WriteMetric(b, "sproxy_volume_cache_misses_total", "counter",
			"Volume state cache misses (list回源 to the volume FS)", misses)
		metrics.WriteMetric(b, "sproxy_volume_cache_entries", "gauge",
			"Volume state cache entries currently held in memory (LRU)", int64(entries))
		sidecarReads, sidecarErrs := c.SidecarStats()
		metrics.WriteMetric(b, "sproxy_volume_sidecar_reads_total", "counter",
			"Local-volume sidecar reads performed to fill list checksums (cache miss)", sidecarReads)
		metrics.WriteMetric(b, "sproxy_volume_sidecar_errors_total", "counter",
			"Sidecar reads that failed or had no checksum (fall back to stat/all-unknown)", sidecarErrs)
	}
	if svc := h.fileService(); svc != nil {
		owners, entries, rebuilds := svc.IndexStats()
		metrics.WriteMetric(b, "sproxy_search_index_owners", "gauge",
			"Owners whose search index is resident in memory (LRU bounded)", int64(owners))
		metrics.WriteMetric(b, "sproxy_search_index_entries", "gauge",
			"Search index entries resident in memory", int64(entries))
		metrics.WriteMetric(b, "sproxy_search_index_rebuilds_total", "counter",
			"Search index full rebuilds (cold start / invalidation / LRU eviction)", int64(rebuilds))
	}
}

// metricsResponseWriter 包装 http.ResponseWriter，捕获状态码。
type metricsResponseWriter struct {
	http.ResponseWriter
	statusCode  int
	wroteHeader bool
	reqActor    string // 已认证操作主体（authMiddleware 写入，供请求日志记录）
}

func newMetricsResponseWriter(w http.ResponseWriter) *metricsResponseWriter {
	return &metricsResponseWriter{ResponseWriter: w, statusCode: http.StatusOK}
}

// setActor 记录已认证操作主体（实现 actorCarrier，供 requestLogMiddleware 读取）。
func (mw *metricsResponseWriter) setActor(a string) { mw.reqActor = a }

// actor 返回已认证操作主体（未认证为空串）。
func (mw *metricsResponseWriter) actor() string { return mw.reqActor }
func (mw *metricsResponseWriter) WriteHeader(code int) {
	if !mw.wroteHeader {
		mw.statusCode = code
		mw.wroteHeader = true
		mw.ResponseWriter.WriteHeader(code)
	}
}
func (mw *metricsResponseWriter) Write(b []byte) (int, error) {
	if !mw.wroteHeader {
		mw.WriteHeader(http.StatusOK)
	}
	return mw.ResponseWriter.Write(b)
}

// Hijack 实现 http.Hijacker，委托给底层 ResponseWriter。
func (mw *metricsResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if hj, ok := mw.ResponseWriter.(http.Hijacker); ok {
		return hj.Hijack()
	}
	return nil, nil, fmt.Errorf("metricsResponseWriter: underlying ResponseWriter does not implement http.Hijacker")
}

// Flush 实现 http.Flusher，委托给底层 ResponseWriter。
// WroteHeader 报告响应头是否已写出（供 recoverMiddleware 判定能否回 500）。
func (mw *metricsResponseWriter) WroteHeader() bool { return mw.wroteHeader }

func (mw *metricsResponseWriter) Flush() {
	if f, ok := mw.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// metricsMiddleware 自动记录请求状态码和活跃连接数。
// 在 Handler 链外层使用，捕获所有响应的状态码。
func (h *Handlers) metricsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.metrics == nil {
			next.ServeHTTP(w, r)
			return
		}
		h.metrics.ActiveConnections.Add(1)
		defer h.metrics.ActiveConnections.Add(-1)

		start := time.Now()
		mw := newMetricsResponseWriter(w)
		next.ServeHTTP(mw, r)

		// route 标签用**模板路径**（爬取后 pattern 形如 "GET /api/files"）；
		// 回落 requestPathLabel（请求路径收敛）以覆盖未匹配路由与隧道内层。
		elapsed := time.Since(start)
		h.metrics.RecordRequest(mw.statusCode)
		h.metrics.RecordRequestLatency(elapsed)
		// per-route：**单次加锁**同时完成计数与延迟（两次抢锁曾让全包测试 2× 变慢）。
		h.metrics.RecordRouteRequest(requestPathLabel(r), mw.statusCode, elapsed)
		// SLO 错误预算：与 requests/Apdex 同源同口径（5xx 计入失败；nil registry = 空操作）。
		// 放在 metricsMiddleware 内而不是各 handler 里，保证「每个请求恰好记一次」。
		h.sloRegistry.Observe(mw.statusCode < http.StatusInternalServerError)
	})
}

// MetricsAuth 是 /metrics 的可选令牌门（roadmap 6.x P1；独立指标端口复用）。
// cfg.MetricsToken 为空 → 透传（默认匿名可读零回归）；非空 → 必须携带
// `?token=<t>` 或 `Authorization: Bearer <t>`（常量时间比较），否则 401。
// 独立于 authMiddleware（SproxySig/APIKey）：监控抓取通常不用业务凭据，
// 一个专用只读 token 更符合最小暴露。
func (h *Handlers) MetricsAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cfg := h.cfgPtr.Load()
		if cfg == nil || cfg.MetricsToken == "" {
			next.ServeHTTP(w, r)
			return
		}
		want := []byte(cfg.MetricsToken)
		got := []byte(r.URL.Query().Get("token"))
		if len(got) == 0 {
			if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
				got = []byte(strings.TrimPrefix(auth, "Bearer "))
			}
		}
		if subtle.ConstantTimeCompare(got, want) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// cloudTaskActionSamples 把动作计数表转成带标签样本（label 顺序固定，便于测试断言）。
func cloudTaskActionSamples(m *cloud.CloudMetrics) []metrics.LabeledSample {
	if m == nil {
		return nil
	}
	snap := m.TaskActions.Snapshot()
	out := make([]metrics.LabeledSample, 0, len(snap))
	for key, n := range snap {
		action, result, _ := strings.Cut(key, "|")
		out = append(out, metrics.LabeledSample{
			Labels: `action="` + action + `",result="` + result + `"`,
			Value:  n,
		})
	}
	return out
}

// renderErrorBudgetMetrics 输出 SLO 错误预算（配置 `slo.objectives` 驱动）。
//
// 无 SLO 配置 ⇒ 整组不输出（与 gauge 语义一致：指标不存在 = 未启用该能力；
// 而 counter 需要恒输出 HELP/TYPE 让累计量可发现，所以这里用 WriteGaugeSamplesTyped
// 而不是 WriteLabeledCounter）。
//
// 指标口径与 pkg/server/slo 的 Snapshot 一一对应：
//   - `sproxy_slo_requests_total{slo}`            窗口内观测总数
//   - `sproxy_slo_failed_total{slo}`              窗口内失败数（5xx）
//   - `sproxy_slo_error_budget_total{slo}`        窗口内允许的失败总数
//   - `sproxy_slo_error_budget_remaining{slo}`    剩余（>=0，烧穿钳到 0）
//   - `sproxy_slo_error_budget_ratio{slo}`        剩余比例（0..1；无流量 ⇒ 1）
//   - `sproxy_slo_burn_rate{slo}`                 实际失败率 / 允许失败率（1.0 = 按预算速度）
//   - `sproxy_slo_objective{slo}`                 目标成功率（0..1，面板画基线用）
//
// burn_rate 是最有运维价值的单值：SRE workbook 的多窗口告警直接用它当阈值
// （如 1h 窗口 14.4 倍 = 1h 内烧掉 2% 的 30 天预算）。它也是「预算耗尽 ⇒ 停止发布」
// 之外更早的预警信号。
func (h *Handlers) renderErrorBudgetMetrics(b *strings.Builder) {
	snaps := h.sloRegistry.Snapshots()
	if len(snaps) == 0 {
		return
	}
	writeInt := func(name, help, typ string, pick func(slo.Snapshot) int64) {
		samples := make([]metrics.LabeledSample, 0, len(snaps))
		for _, s := range snaps {
			samples = append(samples, metrics.LabeledSample{
				Labels: `slo="` + metrics.EscapeLabel(s.Name) + `"`,
				Value:  pick(s),
			})
		}
		metrics.WriteGaugeSamplesTyped(b, name, help, typ, samples)
	}
	writeFloat := func(name, help string, pick func(slo.Snapshot) float64) {
		samples := make([]metrics.LabeledFloatSample, 0, len(snaps))
		for _, s := range snaps {
			samples = append(samples, metrics.LabeledFloatSample{
				Labels: `slo="` + metrics.EscapeLabel(s.Name) + `"`,
				Value:  pick(s),
			})
		}
		metrics.WriteGaugeSamplesFloat(b, name, help, "gauge", samples)
	}
	writeInt("sproxy_slo_requests_total", "Requests observed in the SLO rolling window", "counter",
		func(s slo.Snapshot) int64 { return s.Total })
	writeInt("sproxy_slo_failed_total", "Failed requests observed in the SLO rolling window", "counter",
		func(s slo.Snapshot) int64 { return s.Bad })
	writeInt("sproxy_slo_error_budget_total", "Allowed failures in the SLO rolling window", "gauge",
		func(s slo.Snapshot) int64 { return s.Budget })
	writeInt("sproxy_slo_error_budget_remaining", "Remaining error budget (never negative)", "gauge",
		func(s slo.Snapshot) int64 { return s.Remaining })
	writeFloat("sproxy_slo_error_budget_ratio", "Remaining error budget ratio (0..1)",
		func(s slo.Snapshot) float64 { return s.RemainingRatio })
	writeFloat("sproxy_slo_burn_rate", "Actual failure rate / allowed failure rate (1.0 = on budget)",
		func(s slo.Snapshot) float64 { return s.BurnRate })
	writeFloat("sproxy_slo_objective", "SLO target success rate (0..1)",
		func(s slo.Snapshot) float64 { return s.Objective })
}
