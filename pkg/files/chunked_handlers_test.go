// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/checksum"
	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// handlers_test.go 是分块子包的**域级处理器测试**：以真实下层能力（pkg/storage 租户根、
// pkg/checksum 台账）+ 本文件内的最小替身能力接口，直接驱动本包的 HTTP 处理器（不经 pkg/server）。
//
// 存在理由：`pkg/server` 的集成测试虽经完整装配覆盖同样路径，但 Go 的覆盖率归属按包切分
// （无 -coverpkg），迁出的处理器若只由 pkg/server 测试驱动，本包覆盖率会虚低。故此处覆盖
// 「会话生命周期 + 分块直写 + 合并且校验」主路径与关键拒绝路径（与 pkg/server 侧用例**互补**，
// 不追求逐字重复）。
//
// 桩的诚实声明（等价范围）：
//   - Route 恒返回默认租户且**不预留**（无 scope/pool 预留）——覆盖单卷零回归路径；
//     多卷路由/双账本预留由 pkg/server 集成测试覆盖（本文件不复制）。
//   - Resolve 直接指向构造好的租户与相对路径（不覆盖 kind=cloud_task 的归属校验，
//     属读面/云域，由 pkg/server 覆盖）。
//   - 版本策略恒关闭 ⇒ 覆盖写不触发版本保存（本包 SaveVersion 及其清理路径不达）；
//     锁池 TryMark/Acquire 为真实内建实现（可测 409 互斥）。
//   - Locate 恒未命中（单卷语义）。
//
// 装配方式：`chunkedTestEnv` 自身实现领域声明的能力接口，经 `New` + Option 构造（与生产
// 装配同一路径）。

type chunkedTestEnv struct {
	dir    string
	root   *storage.Root
	tnt    *storage.Tenant
	cs     *checksum.ChecksumStore
	us     *UploadStore
	logger *slog.Logger
	// uploading 是真实内建锁池（分块 init / complete 的排他上传检查）。
	uploading sync.Map
	// capacity 是容量回退预留（P5）的替身接缝；默认 nil = 不启用 P5 预留（既有用例零变化）。
	capacity StorageManager
	// bandwidth 是带宽限速器替身接缝（默认 nil = 不限速，既有用例零变化）。
	bandwidth BandwidthLimiter
	// routeReleases 记录 Route 返回的 Release 的调用次数（init「会话已被并发删除」回滚路径断言用）。
	routeReleases int
	// routeHook 若非 nil，在 Route 返回前调用：用例借此确定性注入「routeUpload 期间会话被并发
	// 删除」等交错（审计登记项 P2-2 的验收），无需 sleep 或生产 hook。
	routeHook func()
	// metrics 是计量器替身接缝（默认 nil = 不计量，既有用例零变化）；写路径用例经此断言
	// 分块上传 complete 成功路径的 RecordUpload / RecordUploadForOwner / RecordVolumeIO 落点。
	metrics *fakeMetrics
}

func newChunkedTestEnv(t *testing.T) *chunkedTestEnv {
	t.Helper()
	dir := t.TempDir()
	root, err := storage.OpenRoot(dir)
	if err != nil {
		t.Fatalf("打开存储根失败: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	tnt, err := storage.NewTenant("alice", root)
	if err != nil {
		t.Fatalf("建租户失败: %v", err)
	}
	if mkErr := tnt.Root().MkdirAll("meta", 0o755); mkErr != nil {
		t.Fatalf("建 meta 桶失败: %v", mkErr)
	}
	chunkAbs, ok := tnt.Root().Abs("chunk")
	if !ok {
		t.Fatal("派生 chunk 桶失败")
	}
	us, err := NewUploadStore(chunkAbs, time.Hour, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("建 UploadStore 失败: %v", err)
	}
	t.Cleanup(us.Stop)
	// checksum 台账带 debounce 落盘协程（savemerger）：不 Close 会在测试结束后仍写一次，
	// 与 t.TempDir() 的 RemoveAll 撞车（Windows 实测 `The directory is not empty`）。
	cs := checksum.NewChecksumStore(tnt.Root(), "meta/checksums.json", nil)
	t.Cleanup(func() { _ = cs.Close() })
	return &chunkedTestEnv{
		dir: dir, root: root, tnt: tnt,
		cs:     cs,
		us:     us,
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

// ---- chunkedTestEnv 实现领域能力接口（Option 构造） ----

func (e *chunkedTestEnv) TenantFor(string) *storage.Tenant { return e.tnt }

func (e *chunkedTestEnv) Actor(*http.Request) string { return "alice" }

func (e *chunkedTestEnv) Volumes() VolumeSet { return nil }

func (e *chunkedTestEnv) Tenant(string, string) *storage.Tenant { return e.tnt }

func (e *chunkedTestEnv) Locate(string, string) (FileLocation, bool) { return FileLocation{}, false }

func (e *chunkedTestEnv) Route(ctx context.Context, owner, rel, explicitVol string, size int64, forceHomeVol string) (UploadRoute, error) {
	if e.routeHook != nil {
		e.routeHook()
	}
	if explicitVol != "" && explicitVol != "default" {
		return UploadRoute{}, &HTTPError{Status: http.StatusConflict, Message: "卷不存在"}
	}
	return UploadRoute{VolumeName: "", Tenant: e.tnt, Release: func() { e.routeReleases++ }}, nil
}

// RouteTarget 显式卷（不查重）：回落 Route。
func (e *chunkedTestEnv) RouteTarget(ctx context.Context, owner, rel, volName string, size int64) (UploadRoute, error) {
	return e.Route(ctx, owner, rel, volName, size, "")
}

func (e *chunkedTestEnv) ScopeFor(string, string) *quota.Scope { return nil }

func (e *chunkedTestEnv) ChecksumStoreFor(string) checksum.ChecksumStoreIface { return e.cs }

func (e *chunkedTestEnv) UploadStoreFor(string) *UploadStore { return e.us }

func (e *chunkedTestEnv) Capacity() StorageManager { return e.capacity }

func (e *chunkedTestEnv) Enabled() bool { return false }

func (e *chunkedTestEnv) MaxVersions() int { return 0 }

func (e *chunkedTestEnv) Retention() time.Duration { return 0 }

func (e *chunkedTestEnv) TryMark(owner, rel, value string) (func(), bool) {
	key := normalizeOwner(owner) + "\x00" + rel
	if _, loaded := e.uploading.LoadOrStore(key, value); loaded {
		return nil, false
	}
	return func() { e.uploading.Delete(key) }, true
}

func (e *chunkedTestEnv) Acquire(owner, rel string) (func(), bool) {
	return e.TryMark(owner, rel, fileLockTxnMarker)
}

func (e *chunkedTestEnv) Resolve(r *http.Request) (DownloadPath, error) {
	name := r.URL.Query().Get("filename")
	rel, ok := e.tnt.UserRel(name)
	if !ok {
		return DownloadPath{}, &HTTPError{Status: http.StatusBadRequest, Message: "无效的文件名"}
	}
	return DownloadPath{Filename: name, Tenant: e.tnt, Rel: rel}, nil
}

func (e *chunkedTestEnv) Record(context.Context, string, string, string, string) {}

// handlers 装配本包处理器（真实下层能力 + 替身接口），chunkSize 为配置分块大小。
func (e *chunkedTestEnv) handlers(chunkSize int64) *Service {
	opts := []Option{
		WithLogger(func() *slog.Logger { return e.logger }),
		WithActor(e),
		WithVolumes(e),
		WithQuota(e),
		WithChecksumLedger(e),
		WithDownloadPaths(e),
		WithFileLocks(e),
		WithChunkedUploads(e),
		WithVersioning(e),
		WithAudit(e),
		WithChunkSize(func() int64 { return chunkSize }),
		WithBandwidthLimiter(e.bandwidth),
	}
	// metrics 仅在用例注入时装配（nil = 不计量，与既有零回归一致）。
	if e.metrics != nil {
		opts = append(opts, WithMetrics(e.metrics))
	}
	svc, err := New(e, opts...)
	if err != nil {
		panic("测试装配 files.New 失败: " + err.Error())
	}
	return svc
}

func (e *chunkedTestEnv) doJSON(t *testing.T, h *Service, method, target string, fn http.HandlerFunc, body any) *httptest.ResponseRecorder {
	t.Helper()
	var rd io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal 请求体: %v", err)
		}
		rd = bytes.NewReader(buf)
	}
	req := httptest.NewRequest(method, target, rd)
	if body != nil {
		req.Header.Set(headerContentType, "application/json")
	}
	rec := httptest.NewRecorder()
	fn(rec, req)
	return rec
}

// TestService_ChunkedUploadLifecycle_FullFlow 覆盖 init → chunk → status → complete 主链路：
// 分块直写整临时文件、逐块校验、complete 全文件校验后 rename 为正式名并写 checksum 台账。
// 断言落盘副作用（磁盘文件内容与 checksum），不只看状态码。
func TestService_ChunkedUploadLifecycle_FullFlow(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	env := newChunkedTestEnv(t)
	h := env.handlers(4)

	content := []byte("0123456789")
	fileCS := sha256Hex(content)
	uploadID := "lifecycle-1"
	filename := "dir/flow.bin"

	// init → chunk 0/1/2 → status → sessions → complete（每段独立 helper 断言落盘副作用）
	tempAbs := initChunkedFlow(t, h, env, uploadID, filename, content)
	uploadChunksFlow(t, h, uploadID, content)
	chunkedStatusFlow(t, env, h, uploadID)
	chunkedSessionsFlow(t, env, h, uploadID)
	completeChunkedFlow(t, env, h, uploadID, fileCS)
	assertFlowFullSideEffects(t, env, filename, content, fileCS, tempAbs)
}

// TestChunkedUpload_LocalVolume_RecordsUploadMetricsOnce 钉住「一次成功的分块上传（本地卷目标）
// 恰好记一次全局 + per-owner 上传计量与一次成功卷 IO」这条不变量：分块内容经 init/chunk 多次
// 写请求到达（均不计），`POST /upload/complete` 是分块上传请求的**唯一**计量落点。
// 缺陷背景：此前 complete 成功路径完全不记指标 ⇒ Prometheus BytesUploaded/FilesUploaded 与
// per-owner `GET /api/usage/report` 均**遗漏全部分块上传**（单次 `/upload` 处理器已记，分块无）。
func TestChunkedUpload_LocalVolume_RecordsUploadMetricsOnce(t *testing.T) {
	t.Parallel()
	env := newChunkedTestEnv(t)
	env.metrics = &fakeMetrics{}
	h := env.handlers(4)

	content := []byte("0123456789")
	fileCS := sha256Hex(content)
	uploadID := "metrics-local-1"

	_ = initChunkedFlow(t, h, env, uploadID, "dir/m.bin", content)
	uploadChunksFlow(t, h, uploadID, content)
	completeChunkedFlow(t, env, h, uploadID, fileCS)

	want := int64(len(content))
	if env.metrics.uploadCalls != 1 || env.metrics.uploadBytes != want {
		t.Fatalf("分块上传全局计量应恰好 1 次/%d 字节, got calls=%d bytes=%d",
			want, env.metrics.uploadCalls, env.metrics.uploadBytes)
	}
	if env.metrics.uploadOwnerCalls != 1 || env.metrics.uploadOwnerBytes != want || env.metrics.uploadOwner != "alice" {
		t.Fatalf("分块上传 per-owner 计量应恰好 1 次/%d 字节/alice, got %+v", want, env.metrics)
	}
	if env.metrics.volumeIOUploadCalls != 1 || env.metrics.volumeIOUploadOK != 1 {
		t.Fatalf("分块上传成功应恰好记一次卷 IO（且成功）, got %+v", env.metrics)
	}
}

// TestChunkedUpload_LocalVolume_RenameFailure_RecordsFailedVolumeIO 钉住「本地卷分块上传最终
// rename（落位）失败这一**真实卷 IO 失败**恰好记一次 ok=false 卷 IO，且**不**计全局/per-owner
// 上传字节（那些只在成功落盘时计）」这条不变量。缺陷背景同外部卷用例：complete 此前只在成功
// 路径记卷 IO，真实落位失败在 metrics/告警中完全不可见。
// 构造：分块全部到齐后、complete 前，在目标相对路径上**预置一个目录**（user 桶内）⇒
// 文件→已存在目录的 rename 在 Windows/Linux 均确定性失败（EISDIR / ERROR_ACCESS_DENIED），
// 无需 hook 或 sleep。（目录必须**后于** init 创建，否则 init 的「同名文件已存在」检查会先 409。）
func TestChunkedUpload_LocalVolume_RenameFailure_RecordsFailedVolumeIO(t *testing.T) {
	t.Parallel()
	env := newChunkedTestEnv(t)
	env.metrics = &fakeMetrics{}
	h := env.handlers(4)

	content := []byte("0123456789")
	uploadID := "rename-fail-1"
	filename := "dir/fail.bin"

	_ = initChunkedFlow(t, h, env, uploadID, filename, content)
	uploadChunksFlow(t, h, uploadID, content)

	rel, ok := env.tnt.UserRel(filename)
	if !ok {
		t.Fatal("目标相对路径派生失败")
	}
	if err := env.tnt.Root().MkdirAll(rel, 0o755); err != nil {
		t.Fatalf("预置目标目录失败: %v", err)
	}

	rec := env.doJSON(t, h, http.MethodPost, "/upload/complete", h.UploadComplete, map[string]any{"upload_id": uploadID})
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("落位失败应 500, got %d body=%s", rec.Code, rec.Body.String())
	}
	if env.metrics.volumeIOUploadCalls != 1 || env.metrics.volumeIOUploadFailures != 1 || env.metrics.volumeIOUploadOK != 0 {
		t.Fatalf("rename 失败应恰好记一次失败卷 IO, got %+v", env.metrics)
	}
	if env.metrics.uploadCalls != 0 || env.metrics.uploadOwnerCalls != 0 {
		t.Fatalf("失败上传不得计全局/per-owner 上传字节, got %+v", env.metrics)
	}
}

// initChunkedFlow 发起 init（含在途临时文件按 TotalSize 预占断言），返回 TempPath 的落盘绝对路径。
func initChunkedFlow(t *testing.T, h *Service, env *chunkedTestEnv, uploadID, filename string, content []byte) string {
	t.Helper()
	rec := env.doJSON(t, h, http.MethodPost, "/upload/init", h.UploadInit, map[string]any{
		"upload_id": uploadID, "filename": filename, "total_size": len(content),
		"chunk_size": 4, "total_chunks": 3, "file_checksum": sha256Hex(content), "file_mod_time": 0,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("init 状态=%d body=%s", rec.Code, rec.Body.String())
	}
	var initResp ChunkedInitResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &initResp); err != nil {
		t.Fatalf("解析 init 响应: %v", err)
	}
	if !initResp.Success || initResp.UploadID != uploadID || initResp.ChunkSize != 4 {
		t.Fatalf("init 响应异常: %+v", initResp)
	}
	sess := env.us.GetSession(uploadID)
	if sess == nil || sess.TempPath == "" {
		t.Fatalf("会话未建立或 TempPath 为空: %+v", sess)
	}
	tempAbs, ok := env.tnt.Root().Abs(sess.TempPath)
	if !ok {
		t.Fatal("TempPath 越界")
	}
	if fi, err := os.Stat(tempAbs); err != nil || fi.Size() != int64(len(content)) {
		t.Fatalf("在途临时文件应为 %d 字节: err=%v", len(content), err)
	}
	return tempAbs
}

// uploadChunksFlow 按 4 字节分块逐块上传并断言 200 与逐块响应（末片短于 chunk_size）。
func uploadChunksFlow(t *testing.T, h *Service, uploadID string, content []byte) {
	t.Helper()
	for i := range 3 {
		start := i * 4
		end := min(start+4, len(content))
		data := content[start:end]
		rr := httptest.NewRecorder()
		h.UploadChunk(rr, newChunkRequest(t, uploadID, i, data))
		if rr.Code != http.StatusOK {
			t.Fatalf("chunk %d 状态=%d body=%s", i, rr.Code, rr.Body.String())
		}
		var cr ChunkUploadResponse
		if err := json.Unmarshal(rr.Body.Bytes(), &cr); err != nil {
			t.Fatalf("解析 chunk 响应: %v", err)
		}
		if !cr.Success || cr.ChunkIndex != i {
			t.Fatalf("chunk %d 响应异常: %+v", i, cr)
		}
	}
}

// chunkedStatusFlow 查询全部分片已接收的 status。
func chunkedStatusFlow(t *testing.T, env *chunkedTestEnv, h *Service, uploadID string) {
	t.Helper()
	rec := env.doJSON(t, h, http.MethodGet, "/upload/status?upload_id="+uploadID, h.UploadStatus, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status 状态=%d body=%s", rec.Code, rec.Body.String())
	}
	var st ChunkStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatalf("解析 status: %v", err)
	}
	if !st.Success || st.ReceivedCount != 3 || len(st.MissingChunks) != 0 {
		t.Fatalf("status 异常: %+v", st)
	}
}

// chunkedSessionsFlow 断言未完成会话出现在列表中。
func chunkedSessionsFlow(t *testing.T, env *chunkedTestEnv, h *Service, uploadID string) {
	t.Helper()
	rec := env.doJSON(t, h, http.MethodGet, "/upload/sessions", h.UploadSessions, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("sessions 状态=%d", rec.Code)
	}
	var list ChunkSessionsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("解析 sessions: %v", err)
	}
	if len(list.Sessions) != 1 || list.Sessions[0].UploadID != uploadID || list.Sessions[0].Status != "uploading" {
		t.Fatalf("sessions 异常: %+v", list.Sessions)
	}
}

// completeChunkedFlow 完成合并并断言响应带最终 checksum。
func completeChunkedFlow(t *testing.T, env *chunkedTestEnv, h *Service, uploadID, fileCS string) {
	t.Helper()
	rec := env.doJSON(t, h, http.MethodPost, "/upload/complete", h.UploadComplete, map[string]any{"upload_id": uploadID})
	if rec.Code != http.StatusOK {
		t.Fatalf("complete 状态=%d body=%s", rec.Code, rec.Body.String())
	}
	var cr ChunkCompleteResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &cr); err != nil {
		t.Fatalf("解析 complete: %v", err)
	}
	if !cr.Success || cr.FileChecksum != fileCS {
		t.Fatalf("complete 响应异常: %+v", cr)
	}
}

// assertFlowFullSideEffects 断言落盘内容 == 客户端内容、checksum 入台账、在途临时文件已随
// rename 消失。
func assertFlowFullSideEffects(t *testing.T, env *chunkedTestEnv, filename string, content []byte, fileCS, tempAbs string) {
	t.Helper()
	rel, _ := env.tnt.UserRel(filename)
	abs, ok := env.tnt.Root().Abs(rel)
	if !ok {
		t.Fatal("落盘路径派生失败")
	}
	got, err := os.ReadFile(abs)
	if err != nil {
		t.Fatalf("读取落盘文件失败: %v", err)
	}
	if !bytes.Equal(got, content) {
		t.Fatalf("落盘内容不一致: got=%q want=%q", got, content)
	}
	if csVal, ok := env.cs.Get(rel); !ok || csVal != fileCS {
		t.Fatalf("checksum 台账未记录: ok=%v val=%q", ok, csVal)
	}
	if _, err := os.Stat(tempAbs); !os.IsNotExist(err) {
		t.Fatalf("在途临时文件应已随 rename 消失: %v", err)
	}
}

// TestService_ChunkedInit_RejectsBadInput 覆盖 init 的字段校验拒绝路径。
func TestService_ChunkedInit_RejectsBadInput(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	env := newChunkedTestEnv(t)
	h := env.handlers(4)
	base := func() map[string]any {
		return map[string]any{
			"upload_id": "b", "filename": "a.bin", "total_size": 8,
			"chunk_size": 4, "total_chunks": 2,
			"file_checksum": sha256Hex([]byte("01234567")),
		}
	}
	cases := []struct {
		name string
		mut  func(m map[string]any)
	}{
		{"缺少 upload_id", func(m map[string]any) { m["upload_id"] = "" }},
		{"upload_id 非法", func(m map[string]any) { m["upload_id"] = "../x" }},
		{"文件名穿越", func(m map[string]any) { m["filename"] = "../x.bin" }},
		{"total_size 非正", func(m map[string]any) { m["total_size"] = 0 }},
		{"chunk_size 非正", func(m map[string]any) { m["chunk_size"] = 0 }},
		{"chunk_size*total_chunks 不足", func(m map[string]any) { m["total_chunks"] = 1 }},
		{"file_checksum 非 hex", func(m map[string]any) { m["file_checksum"] = "zz" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := base()
			tc.mut(m)
			rec := env.doJSON(t, h, http.MethodPost, "/upload/init", h.UploadInit, m)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("应 400，得到 %d body=%s", rec.Code, rec.Body.String())
			}
		})
	}
}

// TestService_ChunkedStatus_NotFoundOrByUploadID 覆盖 status 的 404 与命中路径。
func TestService_ChunkedStatus_NotFoundOrByUploadID(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	env := newChunkedTestEnv(t)
	h := env.handlers(4)

	rec := env.doJSON(t, h, http.MethodGet, "/upload/status?upload_id=nope", h.UploadStatus, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("未知 upload_id 应 404，得到 %d", rec.Code)
	}

	sess, err := env.us.CreateSession("sid-1", "s.bin", 8, 4, 2, strings.Repeat("a", 64), 0)
	if err != nil {
		t.Fatalf("建会话: %v", err)
	}
	rec = env.doJSON(t, h, http.MethodGet, "/upload/status?upload_id="+sess.UploadID, h.UploadStatus, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("命中会话应 200，得到 %d body=%s", rec.Code, rec.Body.String())
	}
	var st ChunkStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatalf("解析: %v", err)
	}
	if st.UploadID != "sid-1" || st.TotalChunks != 2 || len(st.MissingChunks) != 2 {
		t.Fatalf("status 异常: %+v", st)
	}
}

// TestService_DownloadChunk_RangeAndErrors 覆盖分块下载的 200 与 400/404/416 路径。
func TestService_DownloadChunk_RangeAndErrors(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	env := newChunkedTestEnv(t)
	h := env.handlers(4)

	content := []byte("abcdefghij")
	rel, _ := env.tnt.UserRel("dl.bin")
	if err := env.tnt.Root().MkdirAll(filepath.Dir(rel), 0o755); err != nil {
		t.Fatal(err)
	}
	abs, ok := env.tnt.Root().Abs(rel)
	if !ok {
		t.Fatal("目标路径派生失败")
	}
	if err := os.WriteFile(abs, content, 0o600); err != nil {
		t.Fatalf("写目标文件: %v", err)
	}
	env.cs.Set(rel, sha256Hex(content))

	rec := env.doJSON(t, h, http.MethodGet, "/download/chunk?filename=dl.bin&offset=2&length=4", h.DownloadChunk, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("分块下载应 200，得到 %d body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Body.String(); got != "cdef" {
		t.Fatalf("分块内容=%q want cdef", got)
	}
	if cr := rec.Header().Get("Content-Range"); cr != "bytes 2-5/10" {
		t.Fatalf("Content-Range=%q", cr)
	}
	if cs := rec.Header().Get("X-Chunk-Checksum"); cs != sha256Hex([]byte("cdef")) {
		t.Fatalf("X-Chunk-Checksum=%q", cs)
	}
	if cs := rec.Header().Get(headerFileChecksum); cs != sha256Hex(content) {
		t.Fatalf("%s=%q", headerFileChecksum, cs)
	}

	// 非法 offset / length → 400
	for _, q := range []string{"offset=-1", "length=0"} {
		badRec := env.doJSON(t, h, http.MethodGet, "/download/chunk?filename=dl.bin&"+q, h.DownloadChunk, nil)
		if badRec.Code != http.StatusBadRequest {
			t.Fatalf("%s 应 400，得到 %d", q, badRec.Code)
		}
	}
	// 路径穿越 → 400（由下载路径解析桩拒绝）
	rec = env.doJSON(t, h, http.MethodGet, "/download/chunk?filename=../x", h.DownloadChunk, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("穿越应 400，得到 %d", rec.Code)
	}
	// 文件不存在 → 404
	rec = env.doJSON(t, h, http.MethodGet, "/download/chunk?filename=missing.bin", h.DownloadChunk, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("缺文件应 404，得到 %d", rec.Code)
	}
	// offset 超出文件大小 → 416
	rec = env.doJSON(t, h, http.MethodGet, "/download/chunk?filename=dl.bin&offset=99", h.DownloadChunk, nil)
	if rec.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("越界 offset 应 416，得到 %d", rec.Code)
	}
}

// TestService_UploadChunk_RejectsBadRequests 覆盖分块上传的拒绝路径。
func TestService_UploadChunk_RejectsBadRequests(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	env := newChunkedTestEnv(t)
	h := env.handlers(4)

	// 非 multipart 请求体 → 413
	req := httptest.NewRequest(http.MethodPost, "/upload/chunk", strings.NewReader("not-multipart"))
	rec := httptest.NewRecorder()
	h.UploadChunk(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("非 multipart 应 413，得到 %d", rec.Code)
	}

	// 缺少 upload_id / chunk_index / 非法 checksum → 400
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	_ = w.WriteField("chunk_index", "0")
	_ = w.WriteField("chunk_checksum", strings.Repeat("a", 64))
	fw, _ := w.CreateFormFile("chunk", "chunk")
	_, _ = fw.Write([]byte("abcd"))
	_ = w.Close()
	req = httptest.NewRequest(http.MethodPost, "/upload/chunk", &buf)
	req.Header.Set(headerContentType, w.FormDataContentType())
	rec = httptest.NewRecorder()
	h.UploadChunk(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("缺 upload_id 应 400，得到 %d", rec.Code)
	}

	// 会话不存在 → 404
	buf.Reset()
	w = multipart.NewWriter(&buf)
	_ = w.WriteField("upload_id", "missing-session")
	_ = w.WriteField("chunk_index", "0")
	_ = w.WriteField("chunk_checksum", strings.Repeat("a", 64))
	fw, _ = w.CreateFormFile("chunk", "chunk")
	_, _ = fw.Write([]byte("abcd"))
	_ = w.Close()
	req = httptest.NewRequest(http.MethodPost, "/upload/chunk", &buf)
	req.Header.Set(headerContentType, w.FormDataContentType())
	rec = httptest.NewRecorder()
	h.UploadChunk(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("未知会话应 404，得到 %d", rec.Code)
	}
}

// TestService_ChunkedComplete_Errors 覆盖 complete 的拒绝路径（缺 upload_id / 未知会话）。
func TestService_ChunkedComplete_Errors(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	env := newChunkedTestEnv(t)
	h := env.handlers(4)

	rec := env.doJSON(t, h, http.MethodPost, "/upload/complete", h.UploadComplete, map[string]any{})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("缺 upload_id 应 400，得到 %d", rec.Code)
	}
	rec = env.doJSON(t, h, http.MethodPost, "/upload/complete", h.UploadComplete, map[string]any{"upload_id": "nope"})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("未知会话应 404，得到 %d", rec.Code)
	}
	// 分片未收齐 → 400
	if _, err := env.us.CreateSession("partial", "p.bin", 8, 4, 2, strings.Repeat("b", 64), 0); err != nil {
		t.Fatal(err)
	}
	rec = env.doJSON(t, h, http.MethodPost, "/upload/complete", h.UploadComplete, map[string]any{"upload_id": "partial"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("分片未齐应 400，得到 %d body=%s", rec.Code, rec.Body.String())
	}
}

// spyBandwidthLimiter 记录被咨询的 owner（返回 nil 桶 = 只验证「是否咨询限速器」）。
type spyBandwidthLimiter struct {
	mu     sync.Mutex
	owners []string
}

func (s *spyBandwidthLimiter) BucketFor(owner string) *TokenBucket {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.owners = append(s.owners, owner)
	return nil
}

func (s *spyBandwidthLimiter) consulted() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.owners...)
}

// TestService_DownloadChunk_ConsultsBandwidthLimiter 回归：本地卷 /download/chunk 此前
// 直写 c.w，未包 limitResponseWriter ⇒ 开启 rate_limit.bandwidth 时整文件下载受限、分块
// 下载完全绕过（公平性缺口，E2E 实测 8MiB/s 代理下 plain 15.6MB/s、chunked 431MB/s）。
func TestService_DownloadChunk_ConsultsBandwidthLimiter(t *testing.T) {
	t.Parallel()
	env := newChunkedTestEnv(t)
	spy := &spyBandwidthLimiter{}
	env.bandwidth = spy
	h := env.handlers(4)

	content := []byte("abcdefghij")
	rel, _ := env.tnt.UserRel("bw.bin")
	if err := env.tnt.Root().MkdirAll(filepath.Dir(rel), 0o755); err != nil {
		t.Fatal(err)
	}
	abs, ok := env.tnt.Root().Abs(rel)
	if !ok {
		t.Fatal("目标路径派生失败")
	}
	if err := os.WriteFile(abs, content, 0o600); err != nil {
		t.Fatalf("写目标文件: %v", err)
	}
	env.cs.Set(rel, sha256Hex(content))

	rec := env.doJSON(t, h, http.MethodGet, "/download/chunk?filename=bw.bin&offset=0&length=10", h.DownloadChunk, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("分块下载应 200，得到 %d body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Body.String(); got != string(content) {
		t.Fatalf("分块内容=%q want %q", got, content)
	}
	owners := spy.consulted()
	if len(owners) == 0 {
		t.Fatal("本地 /download/chunk 必须经带宽限速器（此前直写 c.w 绕过限速）")
	}
	if owners[0] != "alice" {
		t.Fatalf("限速 owner=%q want alice", owners[0])
	}
}
