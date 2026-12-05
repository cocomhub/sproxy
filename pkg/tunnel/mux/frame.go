// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package mux

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// StreamID 是虚拟流标识符。
// 控制流使用 StreamID=0，用户流从 1 开始。
type StreamID uint32

// FrameType 标识帧的用途。
type FrameType byte

const (
	FrameData         FrameType = 0x00 // 用户流数据
	FrameOpen         FrameType = 0x01 // 通知远端打开新流
	FrameClose        FrameType = 0x02 // 关闭指定流
	FramePing         FrameType = 0x03 // 心跳探测
	FramePong         FrameType = 0x04 // 心跳回复
	FrameCloseWrite   FrameType = 0x05 // 写半关闭（不再有更多数据发送）
	FrameReject       FrameType = 0x06 // 拒绝流创建（acceptCh 满或达到 maxStreams）
	FrameWindowUpdate FrameType = 0x07 // 窗口更新（流控）
	FramePadding      FrameType = 0x09 // 空闲填充（roadmap §5.3 P1：DPI 难判断连接空闲；对端忽略+计数）
)

// FrameHeaderSize 是帧头部的固定字节数。
const FrameHeaderSize = 8

// 帧头部格式：
//
//	[0:4]  StreamID  — 4 字节 big-endian，虚拟流标识符
//	[4]    FrameType — 1 字节，帧类型
//	[5]    Flags     — 1 字节，保留标志位（当前未使用）
//	[6:8]  Length    — 2 字节 big-endian，负载长度（最大 65535 字节）
const (
	headerStreamIDOff = 0
	headerTypeOff     = 4
	headerFlagsOff    = 5
	headerLengthOff   = 6
	headerSize        = 8
)

var (
	// ErrFrameTooShort 是帧数据不足 FrameHeaderSize 时的错误。
	ErrFrameTooShort = errors.New("mux: frame too short")
	// ErrFrameTruncated 是帧负载长度少于声明值时的错误。
	ErrFrameTruncated = errors.New("mux: frame payload truncated")
	// ErrFrameTooLarge 是负载超过 MaxFramePayload（无法编码）时的错误。
	ErrFrameTooLarge = errors.New("mux: frame payload too large")
)

// MaxFramePayload 是单帧负载的上限（帧头的 Length 字段为 2 字节）。
//
// **硬约束**：负载超过本值的帧**无法编码**。曾经此处是「静默截断到 65535」——
// 那会丢字节：发送方以为发出 N 字节、对端只收到 65535，字节流从此错位（上层分块加密
// 表现为 GCM 认证失败）。issue #213 的根因即此（流写窗口 DefaultWindowSize=65536
// 恰好越过该上限）。现在改为**显式错误**，并配合 stream.Write 的上限收敛。
const MaxFramePayload = 65535

// windowUpdateLen 是 FrameWindowUpdate 负载的固定长度（4 字节 big-endian uint32）。
//
// 编码（sendWindowUpdateUnsafe）与解码（handleWindowUpdateFrame）**必须**共用本常量：
// 2026-09-16 审计确认过一处真实缺陷——解码侧直接 `binary.BigEndian.Uint32(payload)` 而
// 无长度校验，对端只发 1 字节负载即可让 readLoop panic（**整个进程崩溃**，远程 DoS）。
const windowUpdateLen = 4

// EncodeFrame 编码一个完整帧。
//
// 负载超过 MaxFramePayload 返回 ErrFrameTooLarge（**绝不截断**：截断=静默丢字节）。
func EncodeFrame(streamID StreamID, ftype FrameType, payload []byte) ([]byte, error) {
	if payload == nil {
		payload = []byte{}
	}
	if len(payload) > MaxFramePayload {
		return nil, fmt.Errorf("%w: %d > %d", ErrFrameTooLarge, len(payload), MaxFramePayload)
	}
	buf := make([]byte, headerSize+len(payload))
	return encodeFrameInto(buf, streamID, ftype, payload), nil
}

// encodeFrameInto 把帧头 + payload 写入 dst（调用方保证 cap(dst) >= headerSize+len(payload)），
// 返回长度为 headerSize+len(payload) 的切片。
//
// 抽成独立函数的原因：writeLoop 用池化帧缓冲编码（m.encodeFrame）与公开的 EncodeFrame
// 必须共用同一份帧头布局，避免两处手写 offset 漂移。
func encodeFrameInto(dst []byte, streamID StreamID, ftype FrameType, payload []byte) []byte {
	n := headerSize + len(payload)
	binary.BigEndian.PutUint32(dst[headerStreamIDOff:], uint32(streamID))
	dst[headerTypeOff] = byte(ftype)
	dst[headerFlagsOff] = 0
	binary.BigEndian.PutUint16(dst[headerLengthOff:], uint16(len(payload)))
	copy(dst[headerSize:n], payload)
	return dst[:n]
}

// DecodeFrame 解码一个完整帧。payload 是**独立副本**（调用方可自由保留/修改）；
// 热路径（mux readLoop）用 DecodeFrameView 免拷贝。
func DecodeFrame(raw []byte) (StreamID, FrameType, []byte, error) {
	sid, ftype, payload, err := DecodeFrameView(raw)
	if err != nil {
		return 0, 0, nil, err
	}
	if len(payload) == 0 {
		return sid, ftype, payload, nil
	}
	cp := make([]byte, len(payload))
	copy(cp, payload)
	return sid, ftype, cp, nil
}

// DecodeFrameView 解码一个完整帧，payload 是 raw 的**子切片（零拷贝）**。
//
// 调用方必须保证 raw 在 payload 被消费完之前不被复用/修改（xfer.Conn.Receive 契约：
// 返回的 []byte 所有权归调用方，传输实现不得跨 Receive 复用缓冲；xfertest 的
// ReceiveOwnsBuffer 对每个传输锁定该契约）。mux readLoop 利用此契约把 payload 直接
// 推给流，省掉每帧一次 64 KiB 拷贝。
func DecodeFrameView(raw []byte) (StreamID, FrameType, []byte, error) {
	if len(raw) < headerSize {
		return 0, 0, nil, fmt.Errorf("%w: got %d bytes, need %d", ErrFrameTooShort, len(raw), headerSize)
	}
	sid := StreamID(binary.BigEndian.Uint32(raw[headerStreamIDOff:]))
	ftype := FrameType(raw[headerTypeOff])
	length := int(binary.BigEndian.Uint16(raw[headerLengthOff:]))
	if len(raw) < headerSize+length {
		return 0, 0, nil, fmt.Errorf("%w: declared %d, got %d", ErrFrameTruncated, length, len(raw)-headerSize)
	}
	return sid, ftype, raw[headerSize : headerSize+length], nil
}
