// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package archcheck

// write_verify_gate_selftest_test.go 是门禁 R67 的**自测**（2026-12-03）。
//
// 为什么门禁需要自测：R67 曾在重构后**误报**——写入点从 `verifyWrittenTarget(` 改成
// `verifyWrittenTargetBySink(` 后，门禁正则仍只认前者 ⇒ 把两处**已校验**的写入点报成
// 「没有写后校验」，白跑一轮 CI。同类教训在 R66 也发生过（函数名正则只认 ASCII，
// 导致含中文名的测试函数整段不被扫描 ⇒ 门禁全绿但漏判）。
//
// ⇒ 门禁的**识别能力**必须用合成样本自测，而不是只靠「当前代码库恰好全绿」。

import (
	"strings"
	"testing"
)

// TestR67_WriteCallRegexRecognizesAllForms 写入调用正则必须认出全部形态。
func TestR67_WriteCallRegexRecognizesAllForms(t *testing.T) {
	t.Parallel()
	cases := []string{
		`	if err := sink.WriteFile(ctx, rel, r, size, mt); err != nil {`,
		`	if err := s.Sink.WriteFile(ctx, rel, r, size, mt); err != nil {`,
		`	if err := route.Sink.WriteFile(ctx, rel, r, size, mt); err != nil {`,
		`	err := sp.WriteFromStagedPath(ctx, rel, staged, size, mt)`,
		`	if werr := sink.WriteFromStagedPath(ctx, rel, abs, size); werr != nil {`,
	}
	for _, src := range cases {
		if !writeCallRe.MatchString(src) {
			t.Fatalf("R67 未识别该写入形态（会漏判 → 静默放过无校验写入）：\n  %s", strings.TrimSpace(src))
		}
	}
	// 反向：不是写入的语句不得误报（避免门禁噪声）。
	for _, src := range []string{
		`	out, err := os.Create(path)`,
		`	if werr := root.WriteFile(rel, data); werr != nil {`,
		`	payload := sink.Stat(ctx, rel)`,
	} {
		if writeCallRe.MatchString(src) {
			t.Fatalf("R67 误报非写入语句：\n  %s", strings.TrimSpace(src))
		}
	}
}

// TestR67_VerifyCallRegexRecognizesBothEntries 校验调用正则必须同时认「直接」与「by-sink」入口。
//
// 事故背景：外部卷写入点改为 `verifyWrittenTargetBySink`（键映射）后，R67 只认
// `verifyWrittenTarget(` ⇒ 误报「已校验的写入点没有校验」。
func TestR67_VerifyCallRegexRecognizesBothEntries(t *testing.T) {
	t.Parallel()
	for _, src := range []string{
		`	if verr := s.verifyWrittenTarget(ctx, fsys, rel, d, logger); verr != nil {`,
		`	if verr := s.verifyWrittenTargetBySink(ctx, sink, rel, d, logger); verr != nil {`,
	} {
		if !writeVerifyCallRe.MatchString(src) {
			t.Fatalf("R67 未识别该写后校验入口（会把已校验写入点误报为缺失）：\n  %s", strings.TrimSpace(src))
		}
	}
}
