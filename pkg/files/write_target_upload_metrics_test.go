// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"testing"
)

// write_target_upload_metrics_test.go 钉住统一写内核 `WriteTarget` 的**计量双账本对齐**不变量：
// 任何经内核成功写入**本地卷**的字节（S3 put / DAV put / 版本恢复 / 跨卷复制 / presign 直传
// 登记等非 HTTP 写面）都必须与写**外部卷**同口径上报全局 `RecordUpload` + per-owner
// `RecordUploadForOwner`。此前只有外部卷分支（`writeTargetExternalSettle` /
// `settlePresentExternal`）上报，本地卷分支（`writeTargetLocalSettle` /
// `writeTargetSettleCommon` / `writeTargetPresentSettle` 本地分支）**静默遗漏** ⇒ 这些写面
// 在 `GET /api/usage/report`（owner 维度）与全局 Snapshot 里系统性少计。
//
// 反例不变量：HTTP `POST /upload` 的唯一计量落点是处理器尾部（write.go），它**不**经
// `WriteTarget`（走 `writeFileSettle`）⇒ 本文件新增的本地落点不会与处理器重复计数
// （由既有 TestService_Upload_ExternalVolume_RecordsUploadMetricOnce 覆盖外部侧不翻倍）。
//
// 变异：删任一本地上报落点 ⇒ 对应用例红。

// uploadMetricsEnv 建带 Metrics 替身的写面装配（enableWriteDefaults 内部 rebuild 注入）。
func uploadMetricsEnv(t *testing.T) *dirsEnv {
	t.Helper()
	e := newDirsEnv(t)
	e.metrics = &fakeMetrics{}
	e.fileMeta = true
	e.enableWriteDefaults()
	return e
}

// TestWriteTarget_LocalVolume_RecordsUploadMetric：本地卷新建 + 覆盖各上报一次。
func TestWriteTarget_LocalVolume_RecordsUploadMetric(t *testing.T) {
	t.Parallel()
	e := uploadMetricsEnv(t)
	body := []byte("local-target-metrics")
	if _, err := e.svc.WriteTarget(context.Background(), wtInput("alice", "m.bin"), bytes.NewReader(body)); err != nil {
		t.Fatalf("WriteTarget 新建: %v", err)
	}
	if e.metrics.uploadCalls != 1 || e.metrics.uploadBytes != int64(len(body)) {
		t.Fatalf("本地卷新建应记一次全局上传计量, got %+v", e.metrics)
	}
	if e.metrics.uploadOwnerCalls != 1 || e.metrics.uploadOwner != "alice" || e.metrics.uploadOwnerBytes != int64(len(body)) {
		t.Fatalf("本地卷新建应记一次 per-owner 上传计量, got %+v", e.metrics)
	}
	// 覆盖写：每次成功再记一次（与外部卷同口径：每次写面成功一次）。
	body2 := []byte("local-overwrite-longer")
	if _, err := e.svc.WriteTarget(context.Background(), wtInput("alice", "m.bin"), bytes.NewReader(body2)); err != nil {
		t.Fatalf("WriteTarget 覆盖: %v", err)
	}
	if e.metrics.uploadCalls != 2 || e.metrics.uploadBytes != int64(len(body)+len(body2)) {
		t.Fatalf("覆盖写应再记一次全局计量, got %+v", e.metrics)
	}
}

// TestWriteTarget_LocalVolume_Exclusive_RecordsUploadMetric：Exclusive（O_EXCL）本地新建也上报。
func TestWriteTarget_LocalVolume_Exclusive_RecordsUploadMetric(t *testing.T) {
	t.Parallel()
	e := uploadMetricsEnv(t)
	body := []byte("local-exclusive")
	in := wtInput("alice", "excl.bin")
	in.Exclusive = true
	if _, err := e.svc.WriteTarget(context.Background(), in, bytes.NewReader(body)); err != nil {
		t.Fatalf("WriteTarget Exclusive: %v", err)
	}
	if e.metrics.uploadCalls != 1 || e.metrics.uploadBytes != int64(len(body)) {
		t.Fatalf("本地卷 Exclusive 新建应记一次全局计量, got %+v", e.metrics)
	}
	if e.metrics.uploadOwnerCalls != 1 || e.metrics.uploadOwner != "alice" || e.metrics.uploadOwnerBytes != int64(len(body)) {
		t.Fatalf("本地卷 Exclusive 新建应记一次 per-owner 计量, got %+v", e.metrics)
	}
}

// TestRegisterDirectUpload_LocalVolume_RecordsUploadMetric：本地卷直传登记（内容已在位）也上报。
func TestRegisterDirectUpload_LocalVolume_RecordsUploadMetric(t *testing.T) {
	t.Parallel()
	payload := []byte("direct-local-metrics")
	e := uploadMetricsEnv(t)
	root := e.tenantFor("alice").Root()
	if merr := root.MkdirAll("user", 0o755); merr != nil {
		t.Fatalf("建 user 目录: %v", merr)
	}
	f, oerr := root.OpenFile("user/d.bin", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if oerr != nil {
		t.Fatalf("预置直传对象: %v", oerr)
	}
	if _, werr := f.Write(payload); werr != nil {
		_ = f.Close()
		t.Fatalf("写入直传对象: %v", werr)
	}
	if cerr := f.Close(); cerr != nil {
		t.Fatalf("关闭直传对象: %v", cerr)
	}
	sum := sha256.Sum256(payload)
	if _, err := e.svc.RegisterDirectUpload(context.Background(), DirectUploadInput{
		Owner: "alice", RemotePath: "d.bin", Size: int64(len(payload)), SHA256: hex.EncodeToString(sum[:]),
	}); err != nil {
		t.Fatalf("RegisterDirectUpload: %v", err)
	}
	if e.metrics.uploadCalls != 1 || e.metrics.uploadBytes != int64(len(payload)) {
		t.Fatalf("本地卷直传登记应记一次全局计量, got %+v", e.metrics)
	}
	if e.metrics.uploadOwnerCalls != 1 || e.metrics.uploadOwner != "alice" || e.metrics.uploadOwnerBytes != int64(len(payload)) {
		t.Fatalf("本地卷直传登记应记一次 per-owner 计量, got %+v", e.metrics)
	}
}
