// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package clustercoord

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files"
)

// recordingStore 是 state.StateStore 的最小替身（只记录 Put 的键与值）。
type recordingStore struct {
	puts map[string][]byte
}

func (r *recordingStore) Get(context.Context, string) ([]byte, error) { return nil, nil }
func (r *recordingStore) Put(_ context.Context, key string, data []byte) error {
	if r.puts == nil {
		r.puts = map[string][]byte{}
	}
	r.puts[key] = data
	return nil
}
func (r *recordingStore) Delete(context.Context, string) error              { return nil }
func (r *recordingStore) List(context.Context, string) ([]string, error)    { return nil, nil }
func (r *recordingStore) CAS(context.Context, string, []byte, []byte) error { return nil }

// TestIndexSyncAdapter_Publish_WritesEnvelope 锁定 Publish 的**落 store 行为**与信封内容。
//
// 为什么要这一条（2026-12-05）：本文件随 cluster 域下放时，把 Publish 的
// `return a.st.Put(...)` 改成 `return nil`（**不落 store**），既有 4 个用例**全绿**
// —— 它们只覆盖消费/重放路径，没有覆盖「发布是否真的写进去了」。
// 这是「测读得到 ≠ 测写到哪」的老坑：断言必须落在**写侧**。
func TestIndexSyncAdapter_Publish_WritesEnvelope(t *testing.T) {
	t.Parallel()
	st := &recordingStore{}
	a := &IndexSyncAdapter{st: st, prefix: "idx/"}
	entries := map[string]*files.IndexSnapshotEntry{"a.txt": {Name: "a.txt"}}
	if err := a.Publish(context.Background(), "owner1", entries); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	raw, ok := st.puts["idx/owner1"]
	if !ok {
		t.Fatalf("Publish 未写入 store（键 idx/owner1），实际键: %v", keysOf(st.puts))
	}
	var env files.IndexEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("信封不是合法 JSON: %v", err)
	}
	if env.Node != "local" {
		t.Errorf("信封 Node = %q，期望 local", env.Node)
	}
	if len(env.Entries) != 1 {
		t.Errorf("信封 Entries = %d，期望 1", len(env.Entries))
	}
	if env.Rev == 0 || env.Updated == 0 {
		t.Errorf("信封 Rev/Updated 不得为 0（got rev=%d updated=%d）", env.Rev, env.Updated)
	}
}

func keysOf(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
