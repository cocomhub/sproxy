// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package versionapi_test

import (
	"encoding/json"
	"testing"

	"github.com/cocomhub/sproxy/pkg/versionapi"
)

// TestWireShape 钉住版本条目的线上形状（SDK 与服务端共用的唯一事实源）。
func TestWireShape(t *testing.T) {
	t.Parallel()
	b, err := json.Marshal(versionapi.VersionInfo{
		Filename: "a.txt", VersionID: 1700000000000001, Size: 5, Checksum: "sha256:ab", CreatedAt: "2026-01-01T00:00:00Z",
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	const want = `{"filename":"a.txt","version_id":1700000000000001,"size":5,"checksum":"sha256:ab","created_at":"2026-01-01T00:00:00Z"}`
	if string(b) != want {
		t.Fatalf("VersionInfo 线上形状漂移：\n got=%s\nwant=%s", b, want)
	}
	// Checksum 为 omitempty：无校验和的版本不得凭空塞字段。
	b2, _ := json.Marshal(versionapi.VersionInfo{Filename: "a.txt"})
	if string(b2) != `{"filename":"a.txt","version_id":0,"size":0,"created_at":""}` {
		t.Fatalf("空 checksum 形状 = %s", b2)
	}
}
