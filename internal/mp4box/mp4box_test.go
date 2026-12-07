// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package mp4box

// mp4box_test.go 钉住 box 遍历的三条规范边界（2026-12-05 收敛为唯一实现）。

import (
	"bytes"
	"testing"
)

// box 构造一个合法 box（大端 size + 4 字符 type + 载荷）。
func box(typ string, payload int) []byte {
	size := uint32(8 + payload)
	b := []byte{byte(size >> 24), byte(size >> 16), byte(size >> 8), byte(size)}
	b = append(b, []byte(typ)...)
	return append(b, bytes.Repeat([]byte{'x'}, payload)...)
}

func TestReadHeaderAndAdvance(t *testing.T) {
	t.Parallel()
	data := append(box("ftyp", 4), box("moov", 0)...)

	size, typ, ok := ReadHeader(bytes.NewReader(data), 0)
	if !ok || typ != "ftyp" || size != 12 {
		t.Fatalf("首 box = (%d,%q,%v), want (12,ftyp,true)", size, typ, ok)
	}
	next, stop, ok := Advance(bytes.NewReader(data), 0, size)
	if !ok || stop || next != 12 {
		t.Fatalf("普通 box 推进 = (%d,%v,%v), want (12,false,true)", next, stop, ok)
	}
	if size2, typ2, ok2 := ReadHeader(bytes.NewReader(data), next); !ok2 || typ2 != "moov" || size2 != 8 {
		t.Fatalf("第二 box = (%d,%q,%v), want (8,moov,true)", size2, typ2, ok2)
	}
}

func TestAdvance_SizeZeroMeansToEOF(t *testing.T) {
	t.Parallel()
	next, stop, ok := Advance(bytes.NewReader(box("mdat", 40)), 0, 0)
	if stop != true || ok != false || next != 0 {
		t.Fatalf("size==0 必须表示「延伸文件尾」: got (%d,%v,%v)", next, stop, ok)
	}
}

// TestAdvance_LargeSize64 锁 64 位扩展 size（size 字段 == 1 时读 off+8 的 8 字节）。
func TestAdvance_LargeSize64(t *testing.T) {
	t.Parallel()
	buf := []byte{0, 0, 0, 1} // size 字段 = 1 ⇒ 走 64 位扩展
	buf = append(buf, []byte("mdat")...)
	large := uint64(1 << 32) // > 4GiB：32 位字段装不下
	for i := 7; i >= 0; i-- {
		buf = append(buf, byte(large>>(8*uint(i))))
	}
	next, stop, ok := Advance(bytes.NewReader(buf), 0, 1)
	if !ok || stop {
		t.Fatalf("64 位扩展应可推进: (stop=%v ok=%v)", stop, ok)
	}
	if uint64(next) != large {
		t.Fatalf("nextOff = %d, want %d", next, large)
	}
}

// TestReadHeader_Truncated 锁「读不全 ⇒ ok=false」（不得当作空 box 继续遍历）。
func TestReadHeader_Truncated(t *testing.T) {
	t.Parallel()
	if _, _, ok := ReadHeader(bytes.NewReader([]byte{0, 0, 0}), 0); ok {
		t.Fatal("不足 8 字节的头必须 ok=false")
	}
	// 扩展 size 字段越界同理。
	if _, _, ok := Advance(bytes.NewReader(make([]byte, 10)), 0, 1); ok {
		t.Fatal("扩展 size 读不到必须 ok=false")
	}
}
