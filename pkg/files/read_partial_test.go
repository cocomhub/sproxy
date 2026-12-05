// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// read_partial_test.go 钉住读面契约：**聚合视图下某卷列举失败时，结果必须显式标 partial**。
//
// 背景（2026-12-04）：失败隔离此前只写日志（`mergeVolumeViewError` 对聚合视图返回 nil 后
// `continue`）⇒ 用户看到的是一个**更短的列表**，与「真的只有这些文件」在界面上完全无法区分
// （「读不到」被显示成「没有」）。显式单卷失败仍走 502（那不变量已由 #1625 锁定）。

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"
)

// TestList_AggregateMarksPartialWhenOneVolumeFails 两卷（本地默认卷 + 坏外部卷）聚合列表：
// 本地卷内容照常返回，同时带 `Partial=true` 与失败卷名。
func TestList_AggregateMarksPartialWhenOneVolumeFails(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	// 两卷先一起启用（enableVolumes 会重建 Service/租户根），再上传，避免卷根被重建后文件丢失。
	env.enableVolumes(t, "default", "disk2")
	env.enableWriteDefaults()

	// 本地卷放一个文件（证明「其它卷内容不因一个坏卷而消失」）。
	body := []byte("local-ok")
	if rr := env.upload(t, "alice", "ok.txt", body, sha256Hex(body), 0); rr.Code != http.StatusOK {
		t.Fatalf("上传应 200, got %d: %s", rr.Code, rr.Body.String())
	}

	// disk2 的列举通过视图枚举器注入失败（聚合视图只含本地根卷）。
	env.failListViewVolume("disk2", errors.New("volume state backend unreachable"))

	rr := listFiles(env.svc, "alice", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("聚合列表应 200（失败隔离）, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp ListResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析列表响应: %v", err)
	}
	if !resp.Partial {
		t.Fatalf("某卷列举失败时结果必须标 partial（否则「读不到」= 「没有」）: %+v", resp)
	}
	if len(resp.FailedVolumes) != 1 || resp.FailedVolumes[0] != "disk2" {
		t.Fatalf("failed_volumes 应点名坏卷, got %v", resp.FailedVolumes)
	}
	// 本地卷的文件照常可见。
	found := false
	for _, f := range resp.Files {
		if f.Name == "ok.txt" {
			found = true
		}
	}
	if !found {
		t.Fatalf("好卷的文件不得因坏卷而消失: %+v", resp.Files)
	}
}

// TestList_ExplicitVolumeFailureStill502 显式 `?volume=` 的失败仍是 502（既有不变量不回归）。
func TestList_ExplicitVolumeFailureStill502(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableVolumes(t, "default")
	env.enableWriteDefaults()
	env.enableVolumes(t, "disk2")
	env.failListViewVolume("disk2", errors.New("volume state backend unreachable"))

	rr := listFiles(env.svc, "alice", "?volume=disk2")
	if rr.Code != http.StatusBadGateway {
		t.Fatalf("显式卷失败应 502, got %d: %s", rr.Code, rr.Body.String())
	}
	// 且**不得**用 partial 语义吞掉（502 响应体不需要 partial）。
	var resp ListResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err == nil && resp.Partial {
		t.Fatalf("502 不应标 partial（单卷失败必须整体失败）: %+v", resp)
	}
}
