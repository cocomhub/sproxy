// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// sidecarPolicy 只实现 checksum 读取所需的 ReadMetaRaw（其余嵌入接口不调用）。
type sidecarPolicy struct {
	FileMetaPolicy
	raw []byte
	err error
}

func (p sidecarPolicy) ReadMetaRaw(context.Context, *storage.Root, string) ([]byte, error) {
	return p.raw, p.err
}

// TestChecksumFromSidecar_NoContentRead 锁定 stat 的台账缺失回退：只读 sidecar 摘要，
// 不读文件内容；sidecar 缺失 ⇒ 空（不触发整文件哈希）。
func TestChecksumFromSidecar_NoContentRead(t *testing.T) {
	t.Parallel()
	root, err := storage.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	raw, err := json.Marshal(meta.FileMeta{Version: 1, ChunkSize: 1 << 20, TotalSHA256: "8525a3a0dee7e3f65921a3263107595f129535095e764add38e7f05d517ebb9a"})
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{rt: runtime{fileMeta: sidecarPolicy{raw: raw}}}
	if got := s.checksumFromSidecar(context.Background(), root, "user/a.txt"); got != "8525a3a0dee7e3f65921a3263107595f129535095e764add38e7f05d517ebb9a" {
		t.Fatalf("sidecar checksum=%q，want sidecar hash", got)
	}
	s2 := &Service{rt: runtime{fileMeta: sidecarPolicy{err: errors.New("缺失")}}}
	if got := s2.checksumFromSidecar(context.Background(), root, "user/a.txt"); got != "" {
		t.Fatalf("sidecar 缺失应返回空，got %q", got)
	}
}
