// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package api_test

// wire_test.go 是**线上形状的唯一锁**：每个域一组逐字节断言（含零值 / omitempty 语义）。
// 这些断言替代了此前「两侧结构体 + 漂移守卫」的做法 —— 类型只有一个定义，剩下的风险是
// 「有人无意改了 json 形状」，这里逐字节盯着。

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/api"
)

func TestMeshWireShape(t *testing.T) {
	t.Parallel()

	// 注意：`signaling_enabled` **没有** omitempty ⇒ 全关时线上是 `{"signaling_enabled":false}`
	// （SDK 注释里写的「返回 {}」是服务端**合并**视角，不是单类型序列化结果；这里钉的是
	// 单类型的线形状，别让注释与代码再次分叉）。
	if b, err := json.Marshal(api.MeshStatus{}); err != nil || string(b) != `{"signaling_enabled":false}` {
		t.Fatalf("空 MeshStatus = %s (err=%v)，want {\"signaling_enabled\":false}", b, err)
	}

	full := api.MeshStatus{
		RemoteRead:       &api.MeshFaceStatus{Enabled: true, Addr: "127.0.0.1:1", Pinned: 2},
		RemoteWrite:      &api.MeshFaceStatus{Enabled: false},
		Node:             &api.MeshNodeStatus{Running: true, NodeID: "n1", WebRTC: true, Services: []string{"s"}},
		HubURL:           "ws://hub",
		SignalingEnabled: true,
	}
	b, err := json.Marshal(full)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	const want = `{"remote_read":{"enabled":true,"addr":"127.0.0.1:1","pinned":2},` +
		`"remote_write":{"enabled":false,"pinned":0},` +
		`"node":{"running":true,"node_id":"n1","webrtc":true,"services":["s"]},` +
		`"hub_url":"ws://hub","signaling_enabled":true}`
	if string(b) != want {
		t.Fatalf("MeshStatus 线上形状漂移：\n got=%s\nwant=%s", b, want)
	}

	acl, err := json.Marshal(api.MeshACL{Owner: "o", Entries: []api.MeshACLEntry{
		{Volume: "v", Node: "n", Fingerprint: "sha256:aa", Scope: "rw"},
	}})
	if err != nil {
		t.Fatalf("marshal acl: %v", err)
	}
	const wantACL = `{"owner":"o","entries":[{"volume":"v","node":"n","fingerprint":"sha256:aa","scope":"rw"}]}`
	if string(acl) != wantACL {
		t.Fatalf("MeshACL 线上形状漂移：\n got=%s\nwant=%s", acl, wantACL)
	}
}

func TestVersionWireShape(t *testing.T) {
	t.Parallel()
	b, err := json.Marshal(api.VersionInfo{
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
	b2, _ := json.Marshal(api.VersionInfo{Filename: "a.txt"})
	if string(b2) != `{"filename":"a.txt","version_id":0,"size":0,"created_at":""}` {
		t.Fatalf("空 checksum 形状 = %s", b2)
	}
}

func TestSecretsWireShape(t *testing.T) {
	t.Parallel()
	b, err := json.Marshal(api.SecretCreateResponse{
		Name: "k1", Value: "material", Origin: "random",
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	const want = `{"name":"k1","value":"material","origin":"random"}`
	if string(b) != want {
		t.Fatalf("SecretCreateResponse 线上形状漂移：\n got=%s\nwant=%s", b, want)
	}
	if !strings.Contains(string(b), `"value":"material"`) {
		t.Fatal("value 必须出现在 JSON 中（否则客户端拿不到唯一一次可见的密钥）")
	}
}

func TestEventsWireShape(t *testing.T) {
	t.Parallel()
	b, err := json.Marshal(api.FileEvent{Cursor: 7, Action: "write", Owner: "o", Rel: "a.txt"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	const want = `{"cursor":7,"action":"write","owner":"o","rel":"a.txt"}`
	if string(b) != want {
		t.Fatalf("FileEvent 线上形状漂移：\n got=%s\nwant=%s", b, want)
	}
	// 零值 cursor 也必须出现（= 从头消费），不得 omitempty。
	b2, _ := json.Marshal(api.FileEvent{})
	if string(b2) != `{"cursor":0,"action":"","owner":"","rel":""}` {
		t.Fatalf("游标零值形状 = %s（cursor 不得 omitempty）", b2)
	}
}

func TestChunkedWireShape(t *testing.T) {
	t.Parallel()

	init, err := json.Marshal(api.ChunkedInitRequest{
		UploadID: "u1", Filename: "a.bin", TotalSize: 8, ChunkSize: 4, TotalChunks: 2,
		FileChecksum: "sha256:aa", FileModTime: 1700000000000000000,
		Volume: "v1", MetaExtra: map[string]any{"k": "v"},
	})
	if err != nil {
		t.Fatalf("marshal init: %v", err)
	}
	const wantInit = `{"upload_id":"u1","filename":"a.bin","total_size":8,"chunk_size":4,"total_chunks":2,` +
		`"file_checksum":"sha256:aa","file_mod_time":1700000000000000000,"volume":"v1","meta_extra":{"k":"v"}}`
	if string(init) != wantInit {
		t.Fatalf("ChunkedInitRequest 形状漂移：\n got=%s\nwant=%s", init, wantInit)
	}

	done, _ := json.Marshal(api.ChunkedCompleteRequest{UploadID: "u1"})
	if string(done) != `{"upload_id":"u1"}` {
		t.Fatalf("ChunkedCompleteRequest 形状 = %s", done)
	}

	st, _ := json.Marshal(api.ChunkStatusResponse{
		Success: true, UploadID: "u1", ReceivedCount: 1, TotalChunks: 2,
		MissingChunks: []int{1}, Stage: "encrypt", EncryptDone: 4, EncryptTotal: 8,
	})
	const wantST = `{"success":true,"upload_id":"u1","received_count":1,"total_chunks":2,` +
		`"missing_chunks":[1],"stage":"encrypt","encrypt_done":4,"encrypt_total":8}`
	if string(st) != wantST {
		t.Fatalf("ChunkStatusResponse 形状漂移：\n got=%s\nwant=%s", st, wantST)
	}
	// 零值：全部 omitempty（含 completed=false）⇒ 只有 success 出现。
	z, _ := json.Marshal(api.ChunkStatusResponse{})
	if string(z) != `{"success":false}` {
		t.Fatalf("零值 ChunkStatusResponse = %s（其余字段必须 omitempty）", z)
	}
}

// TestCloudWireShape 钉住云下载相关三个契约的线上形状。
func TestCloudWireShape(t *testing.T) {
	t.Parallel()

	ds, err := json.Marshal(api.DownloadStats{DurationMs: 1500, AnonymousBytes: 10, BytesPerSecond: 100})
	if err != nil {
		t.Fatalf("marshal DownloadStats: %v", err)
	}
	const wantDS = `{"started_at":"0001-01-01T00:00:00Z","finished_at":"0001-01-01T00:00:00Z",` +
		`"duration_ms":1500,"anonymous_bytes":10,"bytes_per_second":100,` +
		`"source_created_at":"0001-01-01T00:00:00Z","source_modified_at":"0001-01-01T00:00:00Z"}`
	if string(ds) != wantDS {
		t.Fatalf("DownloadStats 形状漂移：\n got=%s\nwant=%s", ds, wantDS)
	}

	ps, _ := json.Marshal(api.ProgressSample{Downloaded: 5, Total: 10, RateBps: 2, Stage: "verifying"})
	const wantPS = `{"at":"0001-01-01T00:00:00Z","downloaded":5,"total":10,"rate_bps":2,"stage":"verifying"}`
	if string(ps) != wantPS {
		t.Fatalf("ProgressSample 形状漂移：\n got=%s\nwant=%s", ps, wantPS)
	}

	ar, _ := json.Marshal(api.CloudArchiveResult{Success: true, File: "a.tar", TaskCount: 2, SkippedTasks: []string{"t3"}})
	const wantAR = `{"success":true,"file":"a.tar","task_count":2,"skipped_tasks":["t3"]}`
	if string(ar) != wantAR {
		t.Fatalf("CloudArchiveResult 形状漂移：\n got=%s\nwant=%s", ar, wantAR)
	}
}

// TestDuUsageWireShape 钉住 du 用量的线上形状（全部字段恒出现，无 omitempty）。
func TestDuUsageWireShape(t *testing.T) {
	t.Parallel()
	b, err := json.Marshal(api.DuUsage{Path: "user/a", Dirs: 1, Files: 2, Size: 3})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	const want = `{"path":"user/a","dirs":1,"files":2,"size":3}`
	if string(b) != want {
		t.Fatalf("DuUsage 形状漂移：\n got=%s\nwant=%s", b, want)
	}
}

// TestRelayStreamRequestWireShape 钉住中继拨号请求的形状。
//
// `e2e` / `path` 为 omitempty：**默认值必须在线上消失**（旧 hub 收到未知字段会怎样不该赌），
// 这也是「零回归」的前提。
func TestRelayStreamRequestWireShape(t *testing.T) {
	t.Parallel()

	plain, err := json.Marshal(api.RelayStreamRequest{Target: "leaf-1", Type: "tcp", Addr: "10.0.0.1:22"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	const wantPlain = `{"target":"leaf-1","type":"tcp","addr":"10.0.0.1:22"}`
	if string(plain) != wantPlain {
		t.Fatalf("默认值未省略（零回归前提）：\n got=%s\nwant=%s", plain, wantPlain)
	}

	full, _ := json.Marshal(api.RelayStreamRequest{Target: "leaf-1", Type: "tcp", Addr: "a:1", E2E: true, Path: "via-relay"})
	const wantFull = `{"target":"leaf-1","type":"tcp","addr":"a:1","e2e":true,"path":"via-relay"}`
	if string(full) != wantFull {
		t.Fatalf("RelayStreamRequest 形状漂移：\n got=%s\nwant=%s", full, wantFull)
	}
}
