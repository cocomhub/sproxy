// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// move_verify_test.go 锁定「跨卷移动在删源前必须校验目标」（2026-12-03）。
//
// 缺陷：`MoveFile` = CopyFile → deleteMovedSource。复制路径的「写后校验」只比**源流哈希**
// （`feedChecksumRewindable`）⇒ 目标落盘损坏不可见 ⇒ **删源后数据彻底丢失**。

import (
	"context"
	"errors"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// statOps 是只用于校验判定的外部卷接缝替身（可控 size/checksum）。
type statOps struct {
	ExternalVolumeOps
	size     int64
	checksum string
	statErr  error
}

func (o *statOps) ExternalStat(context.Context, string, string, string) (int64, string, error) {
	return o.size, o.checksum, o.statErr
}

// newVerifySvc 构造只带 externalOps 的最小 Service（verifyMovedTarget 只用该依赖）。
func newVerifySvc(ops ExternalVolumeOps) *Service {
	s := &Service{}
	s.rt.externalOps = ops
	return s
}

// TestVerifyMovedTarget_RejectsSizeMismatch 目标大小不符 ⇒ 必须报 mismatch（不删源）。
func TestVerifyMovedTarget_RejectsSizeMismatch(t *testing.T) {
	t.Parallel()
	s := newVerifySvc(&statOps{size: 999, checksum: "abc"})
	err := s.verifyMovedTarget(context.Background(), "anon",
		MoveFileInput{Owner: "anon", To: "x.bin", ToVol: "volB"},
		CopyFileResult{Checksum: "abc", Size: 100})
	if !errors.Is(err, syncpkg.ErrWriteVerifyMismatch) {
		t.Fatalf("大小不符必须报 mismatch（否则删源丢数据）：%v", err)
	}
}

// TestVerifyMovedTarget_RejectsChecksumMismatch SHA-256 不符 ⇒ mismatch。
func TestVerifyMovedTarget_RejectsChecksumMismatch(t *testing.T) {
	t.Parallel()
	s := newVerifySvc(&statOps{size: 100, checksum: "deadbeef"})
	err := s.verifyMovedTarget(context.Background(), "anon",
		MoveFileInput{Owner: "anon", To: "x.bin", ToVol: "volB"},
		CopyFileResult{Checksum: "cafebabe", Size: 100})
	if !errors.Is(err, syncpkg.ErrWriteVerifyMismatch) {
		t.Fatalf("checksum 不符必须报 mismatch：%v", err)
	}
}

// TestVerifyMovedTarget_RejectsMissingTarget 目标不存在（size<0）⇒ mismatch。
func TestVerifyMovedTarget_RejectsMissingTarget(t *testing.T) {
	t.Parallel()
	s := newVerifySvc(&statOps{size: -1})
	// 源未给 size（Size=0）⇒ 只走「目标存在性」判据。
	err := s.verifyMovedTarget(context.Background(), "anon",
		MoveFileInput{Owner: "anon", To: "x.bin", ToVol: "volB"},
		CopyFileResult{Checksum: "abc"})
	if !errors.Is(err, syncpkg.ErrWriteVerifyMismatch) {
		t.Fatalf("目标缺失必须报 mismatch：%v", err)
	}
}

// TestVerifyMovedTarget_PassesWhenMatch 大小与 SHA-256 均一致 ⇒ 通过（可删源）。
func TestVerifyMovedTarget_PassesWhenMatch(t *testing.T) {
	t.Parallel()
	s := newVerifySvc(&statOps{size: 100, checksum: "ABCDEF"})
	if err := s.verifyMovedTarget(context.Background(), "anon",
		MoveFileInput{Owner: "anon", To: "x.bin", ToVol: "volB"},
		CopyFileResult{Checksum: "abcdef", Size: 100}); err != nil {
		t.Fatalf("一致应通过（hex 大小写不敏感）：%v", err)
	}
}

// TestVerifyMovedTarget_SkipsWhenNoChecksum 源无 checksum（外部只读源未提供）⇒ 跳过。
func TestVerifyMovedTarget_SkipsWhenNoChecksum(t *testing.T) {
	t.Parallel()
	s := newVerifySvc(&statOps{size: 1, checksum: "x"})
	if err := s.verifyMovedTarget(context.Background(), "anon",
		MoveFileInput{Owner: "anon", To: "x.bin", ToVol: "volB"},
		CopyFileResult{}); err != nil {
		t.Fatalf("无 checksum 应跳过：%v", err)
	}
}
