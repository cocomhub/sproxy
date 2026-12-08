// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package tunnel

import (
	"encoding/binary"
	"fmt"
	"io"

	"github.com/cocomhub/sproxy/pkg/iostream"
)

// metaPrefix 返回 metadata 帧头 [4B big-endian len][meta]（不写）。
func metaPrefix(metaBytes []byte) []byte {
	prefix := make([]byte, 4+len(metaBytes))
	binary.BigEndian.PutUint32(prefix[:4], uint32(len(metaBytes)))
	copy(prefix[4:], metaBytes)
	return prefix
}

// pooledBuf 是 append 型 io.Writer，底层复用 chunkPool 缓冲（首块密文临时存放）。
type pooledBuf struct{ b []byte }

func (p *pooledBuf) Write(d []byte) (int, error) {
	p.b = append(p.b, d...)
	return len(d), nil
}

// writeMetaAndEncryptedBody 把 [4B len][meta] 与 **body 的第一个加密块**合并成一次
// writeFull，随后用同一加密器继续加密剩余 body。分隔 meta 与首块原本是两个 mux 帧
// （两次 writeLoop 唤醒 + conn.Send）；合并对协议字节流无影响。
//
// body 为空（首块即 EOF）时只写 meta。encKey 必须非 nil（明文路径不走本函数）。
func (t *Tunnel) writeMetaAndEncryptedBody(stream io.Writer, metaBytes []byte, body io.Reader, encKey []byte, dir Direction, proto int) error {
	prefix := metaPrefix(metaBytes)
	enc, err := t.crypto.newEncryptor(encKey, dir, proto)
	if err != nil {
		return err
	}
	fb := pooledBuf{b: getBuf(DefaultChunkSize + 64)[:0]}
	var written int64
	done, err := enc.encryptNextChunk(body, &fb, []byte(AADStream), &written)
	if err != nil {
		putBuf(fb.b, 0)
		return fmt.Errorf("tunnel: encrypt first chunk: %w", err)
	}
	if done { // body 为空：只写 meta
		putBuf(fb.b, 0)
		return iostream.WriteFull(stream, prefix)
	}

	combined := getBuf(len(prefix) + len(fb.b))
	copy(combined, prefix)
	copy(combined[len(prefix):], fb.b)
	putBuf(fb.b, 0)
	if werr := iostream.WriteFull(stream, combined); werr != nil {
		putBuf(combined, 0)
		return werr
	}
	putBuf(combined, 0)
	_, err = enc.EncryptStream(body, stream, []byte(AADStream))
	return err
}
