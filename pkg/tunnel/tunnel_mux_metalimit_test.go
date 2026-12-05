// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package tunnel

import (
	"encoding/binary"
	"errors"
	"io"
	"testing"

	"github.com/cocomhub/sproxy/pkg/tunnel/mux"
)

// oversizeMetaStream 只提供 Read：先返回伪造的长度前缀，随后 EOF（模拟恶意对端）。
type oversizeMetaStream struct {
	mux.Stream
	prefix []byte
}

func (s *oversizeMetaStream) Read(p []byte) (int, error) {
	if len(s.prefix) == 0 {
		return 0, io.EOF
	}
	n := copy(p, s.prefix)
	s.prefix = s.prefix[n:]
	return n, nil
}

// TestTunnelReadResponseMeta_RejectsOversizedLength 锁定客户端读响应 metadata 的长度上限：
// 对端可伪造 4B 长度前缀，若不校验会 make([]byte, metaLen)（最大 4 GiB）⇒ 远程 OOM。
// 服务端 readAndDecryptMeta / 传统隧道 readEncMeta 都已有 MaxMetadataBytes 校验，客户端
// 响应路径此前缺失。
func TestTunnelReadResponseMeta_RejectsOversizedLength(t *testing.T) {
	t.Parallel()

	var prefix [4]byte
	binary.BigEndian.PutUint32(prefix[:], MaxMetadataBytes+1)
	stream := &oversizeMetaStream{prefix: prefix[:]}

	if _, err := (&Tunnel{}).readResponseMeta(stream); !errors.Is(err, ErrMetadataTooLarge) {
		t.Fatalf("超限长度应返回 ErrMetadataTooLarge，got %v", err)
	}
}
