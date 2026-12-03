// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// volume_meta_issue_test.go 锁定「卷级 meta 全不可解密必须登记事项」（2026-12-04）。
//
// 真实数据（WSL 部署实例 3 天日志）：`secretdata: 卷非空但**无任何容器目录 meta 可解密**
// ⇒ 按既有语义放行挂载（读时会失败）` 共 **64 条 ERROR**。该状态下：
//   - 卷照常挂载（既有锁定语义），但**每次读取都失败**（日志里 48+25 条范围读取失败是其症状）；
//   - 用户只看到「文件下载 500」，运维只能靠翻日志看见根因（密钥不一致 / 密文损坏）。
// ⇒ 登记一条**卷级**事项（path 为空 ⇒ 每卷一条），把根因直接暴露在 `/api/issues`。

import (
	"testing"
)

// TestValidateNestedContainers_ReportsVolumeMetaUndecryptable
// 全部容器解不开 ⇒ 放行挂载（既有语义不变）+ 登记 1 条卷级事项（needs_human）。
func TestValidateNestedContainers_ReportsVolumeMetaUndecryptable(t *testing.T) {
	t.Parallel()
	rep := &recordingReporter{}
	s := &SecretdataFS{opts: Options{VolumeName: "vol1", Algorithm: testAlgo, IssueReporter: rep}}
	// res 非空（卷非空），但没有任何容器解析成根；decryptedDirs=0（全部解不开）。
	res := []dirRes{{ok: false}, {ok: false}}

	if err := s.validateNestedContainers(res, 0); err != nil {
		t.Fatalf("密钥/配置错误场景按既有语义必须放行挂载（读时失败）：%v", err)
	}
	got := rep.snapshot()
	if len(got) != 1 {
		t.Fatalf("必须恰好登记 1 条卷级事项：%+v", got)
	}
	if got[0].volume != "vol1" || got[0].kind != "volume_meta_undecryptable" || got[0].path != "" {
		t.Fatalf("卷级事项应为 (vol1, volume_meta_undecryptable, 空 path)：%+v", got[0])
	}
	if got[0].retryable {
		t.Fatal("密钥不一致/密文损坏无法自动重试（重试必然复现）⇒ retryable 必须 false")
	}
}

// TestValidateNestedContainers_CorruptionDoesNotReportVolumeMeta
// `decryptedDirs>0` 是**损坏**（拒绝挂载），不得误报成「密钥错误」这一类卷级事项。
func TestValidateNestedContainers_CorruptionDoesNotReportVolumeMeta(t *testing.T) {
	t.Parallel()
	rep := &recordingReporter{}
	s := &SecretdataFS{opts: Options{VolumeName: "vol1", Algorithm: testAlgo, IssueReporter: rep}}

	if err := s.validateNestedContainers([]dirRes{{ok: false}}, 1); err == nil {
		t.Fatal("有容器可解密却无根 ⇒ 必须 fail-closed 拒绝挂载")
	}
	if got := rep.snapshot(); len(got) != 0 {
		t.Fatalf("损坏场景由挂载错误表达，不得再报「meta 全不可解密」：%+v", got)
	}
}
