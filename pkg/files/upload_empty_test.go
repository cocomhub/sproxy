// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// TestWriteTargetError_ZeroByteUnsupportedIs400 锁定「卷能力限制 ≠ 服务器故障」：
// secretdata/加密卷要求 size>0，0 字节上传被拒时此前映射为 **500「保存文件失败」**
// （真机 2026-12-11：用户与运维都无从判断）⇒ 必须 400 + 明确原因。
//
// 注：**本地卷仍支持 0 字节上传 200**（既有 E2E 契约 `TestE2E_Upload_EmptyFile`），不要拒绝。
func TestWriteTargetError_ZeroByteUnsupportedIs400(t *testing.T) {
	t.Parallel()
	err := writeTargetError(testLogger(), t.Context(), "zero.txt", false,
		fmt.Errorf("写面: %w", syncpkg.ErrUnsupported))
	he, ok := err.(*HTTPError)
	if !ok {
		t.Fatalf("应返回 *HTTPError，实际 %T", err)
	}
	if he.Status != http.StatusBadRequest {
		t.Fatalf("零字节不支持应 400，实际 %d（%s）", he.Status, he.Message)
	}
	if !strings.Contains(he.Message, "0 字节") {
		t.Fatalf("错误文案应点明原因：%s", he.Message)
	}
	// 其它未知错误仍是 500（不误伤）。
	if other, _ := writeTargetError(testLogger(), t.Context(), "x.txt", false, fmt.Errorf("disk io")).(*HTTPError); other != nil && other.Status == http.StatusBadRequest {
		t.Fatalf("普通写失败不应变 400：%d", other.Status)
	}
}

// TestExternalWrite_UnsupportedIs400 锁定**外部卷写路径**的错误映射：
// `a.route.Sink.WriteFile` 返回 `syncpkg.ErrUnsupported`（如 secretdata 不支持 0 字节）
// 时必须 400 + 明确原因，而不是 500「保存文件失败」。
//
// 真机 2026-12-11：`vaultlocal`（secretdata）上传 0 字节 ⇒ 500，日志里才看得到
// 「该卷不支持零字节文件」——说明映射漏在这条路径（writeTargetError 只覆盖另一条）。
func TestExternalWrite_UnsupportedIs400(t *testing.T) {
	t.Parallel()
	he := unsupportedOnVolumeHTTPError(fmt.Errorf("secretdata: 该卷不支持零字节文件: %w", syncpkg.ErrUnsupported))
	if he == nil || he.Status != http.StatusBadRequest {
		t.Fatalf("能力边界应映射 400：%+v", he)
	}
	if he != nil && !strings.Contains(he.Message, "不支持") {
		t.Fatalf("文案应说明不支持：%s", he.Message)
	}
	// 普通错误不映射（返回 nil ⇒ 调用方回落 500）。
	if got := unsupportedOnVolumeHTTPError(fmt.Errorf("disk io")); got != nil {
		t.Fatalf("普通错误不应映射：%+v", got)
	}
}

// errSink 是「写面恒失败」的外部卷替身：WriteFile 直接返回注入的错误，
// 用于锁定「外部卷写失败 ⇒ 统一错误映射收口」这一契约。
type errSink struct{ werr error }

func (s *errSink) MakeDir(context.Context, string) error { return nil }
func (s *errSink) WriteFile(context.Context, string, io.Reader, int64, int64) error {
	return s.werr
}
func (s *errSink) Stat(context.Context, string) (int64, bool, error) { return 0, false, nil }
func (s *errSink) Remove(context.Context, string) error              { return nil }

var _ UploadSink = (*errSink)(nil)

// externalWriteFailCases 是「外部卷写失败」的四类错误 → 期望状态码（= writeTargetError 的收口口径）。
func externalWriteFailCases() []struct {
	name string
	werr error
	want int
} {
	return []struct {
		name string
		werr error
		want int
	}{
		// 卷能力边界（secretdata 不支持 0 字节）⇒ 400：客户端可改内容/换卷，不是服务端故障。
		{"能力边界_400", fmt.Errorf("secretdata: 该卷不支持零字节文件: %w", syncpkg.ErrUnsupported), http.StatusBadRequest},
		// 后端不可达（网盘/WebDAV 连不上/超时）⇒ 502：可重试，且与「磁盘写坏」区分为两类。
		{"后端不可达_502", &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}, http.StatusBadGateway},
		// 目标不可写（权限拒绝/只读文件系统）⇒ 500 + 点明原因（服务端存储配置问题）。
		{"目标不可写_500", fmt.Errorf("open: %w", os.ErrPermission), http.StatusInternalServerError},
		// 封印拒绝 ⇒ 409（语义性拒绝，不是服务端故障）。
		{"封印拒绝_409", fmt.Errorf("write: %w", storage.ErrSealed), http.StatusConflict},
	}
}

func assertHTTPStatus(t *testing.T, err error, want int) {
	t.Helper()
	he, ok := err.(*HTTPError)
	if !ok {
		t.Fatalf("应返回 *HTTPError，实际 %T（%v）", err, err)
	}
	if he.Status != want {
		t.Fatalf("状态码 = %d，want %d（%s）", he.Status, want, he.Message)
	}
}

// TestWriteTargetExternalSettleFailure_UnifiedErrorMapping 锁定统一写内核的**外部卷写路径**
// （writeTargetExternalSettle，S3/DAV/版本恢复/跨卷复制写外部卷）走同一错误映射收口：
// 此前该分支直返 500「保存文件失败」⇒ 能力边界/后端不可达/封印全部丢失归类。
//
// 回归来源：#2285 只补了 write_ops.go 的 sink 直写路径与 writeTargetError，漏了这里。
func TestWriteTargetExternalSettleFailure_UnifiedErrorMapping(t *testing.T) {
	t.Parallel()
	for _, tc := range externalWriteFailCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := writeTargetEnv(t)
			route := UploadRoute{VolumeName: "ext", Sink: &errSink{werr: tc.werr}, Release: func() {}}
			_, err := e.svc.writeTargetExternalSettle(context.Background(), testLogger(), "alice",
				"user/a.bin", "a.bin",
				WriteTargetInput{Owner: "alice", RemotePath: "a.bin", ClientSize: 0},
				route, strings.NewReader(""))
			assertHTTPStatus(t, err, tc.want)
		})
	}
}

// TestWriteExternalSettleFailure_UnifiedErrorMapping 同一映射也须覆盖 HTTP 上传的 sink 直写
// 路径（writeExternalSettle）：#2285 只把 unsupported→400 补进来，后端不可达仍 500。
func TestWriteExternalSettleFailure_UnifiedErrorMapping(t *testing.T) {
	t.Parallel()
	for _, tc := range externalWriteFailCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := writeTargetEnv(t)
			route := UploadRoute{VolumeName: "ext", Sink: &errSink{werr: tc.werr}, Release: func() {}}
			_, err := e.svc.writeExternalSettle(context.Background(), testLogger(), externalWriteArgs{
				owner: "alice", rel: "user/a.bin", remotePath: "a.bin",
				input: WriteFileInput{Owner: "alice", RemotePath: "a.bin", ClientSize: 0},
				route: route, src: strings.NewReader(""),
			})
			assertHTTPStatus(t, err, tc.want)
		})
	}
}
