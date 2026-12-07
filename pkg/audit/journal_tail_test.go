// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package audit

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// TestReadSegmentTailFiltered_LastN 锁定尾读：从大段末尾倒读只返回最新 limit 条（升序），
// 且过滤器生效。
func TestReadSegmentTailFiltered_LastN(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "audit.log")
	var buf []byte
	for i := range 200 {
		e := Entry{Seq: uint64(i), Action: "a", Actor: "u"}
		if i%10 == 0 {
			e.Action = "hit"
		}
		line, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		buf = append(buf, line...)
		buf = append(buf, '\n')
	}
	if err := os.WriteFile(path, buf, 0o600); err != nil {
		t.Fatal(err)
	}
	got, ok := readSegmentTailFiltered(path, EntryFilter{}, 5)
	if !ok || len(got) != 5 {
		t.Fatalf("tail = %d 条 ok=%v，want 5/true", len(got), ok)
	}
	for i, e := range got {
		if e.Seq != uint64(195+i) {
			t.Fatalf("第 %d 条 Seq=%d，want %d", i, e.Seq, 195+i)
		}
	}
	got, ok = readSegmentTailFiltered(path, EntryFilter{Action: "hit"}, 3)
	if !ok || len(got) != 3 {
		t.Fatalf("filtered tail = %d 条 ok=%v，want 3/true", len(got), ok)
	}
	for i, e := range got {
		if e.Action != "hit" || e.Seq != uint64(170+i*10) {
			t.Fatalf("第 %d 条 = %+v，want hit seq %d", i, e, 170+i*10)
		}
	}
}

// BenchmarkAuditReadTail 对比全量解析 vs 尾读（5 万行段）。
func BenchmarkAuditReadTail(b *testing.B) {
	path := filepath.Join(b.TempDir(), "audit.log")
	var buf []byte
	for i := range 50000 {
		line, _ := json.Marshal(Entry{Seq: uint64(i), Action: "a", Actor: "u"})
		buf = append(buf, line...)
		buf = append(buf, '\n')
	}
	if err := os.WriteFile(path, buf, 0o600); err != nil {
		b.Fatal(err)
	}
	b.Run("full", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			if _, err := readSegmentFile(path); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("tail", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			if _, ok := readSegmentTailFiltered(path, EntryFilter{}, 20); !ok {
				b.Fatal("tail failed")
			}
		}
	})
}
