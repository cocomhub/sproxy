// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// chunked_store_cleanup_tmp_tolerance_test.go 钉住「原子写的在途临时名不得让清理整体失败」。
//
// 背景（2026-12-09，Windows CI 红灯）：`TestUploadStore_CleanupSessionIfCurrent_KeepsReplacedSession`
// 在 Windows runner 上偶发失败 —— 清理删到 `.session.json.tmp*` 时被杀毒/索引器瞬时占用
// （`The process cannot access the file because it is being used by another process`），
// 旧实现把它当致命错误 ⇒ 保留 session.json ⇒ **整个会话目录留在磁盘上**（清理被一次瞬时占用打败）。
//
// 判据：
//  1. `.session.json.tmp*` 删不掉时**不得**让清理失败（它不是会话数据）；
//  2. 正常路径（tmp 可删）行为不变 —— 由既有 `removeSessionDirDataFirst` 用例覆盖。

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRemoveSessionDirDataFirst_ToleratesUndeletableAtomicTmp(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, chunkSessionJSONName), []byte("{}"), 0o600); err != nil {
		t.Fatalf("写 session.json: %v", err)
	}
	// 用**非空目录**冒充「删不掉的临时名」：os.Remove 对它必然失败（目录非空），
	// 且名字命中原子写临时名形态 ⇒ 必须被跳过而不是让清理失败（跨平台可确定性复现）。
	tmpDir := filepath.Join(dir, "."+chunkSessionJSONName+".tmp123456")
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		t.Fatalf("构造临时名目录: %v", err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "keep"), []byte("x"), 0o600); err != nil {
		t.Fatalf("填充临时名目录: %v", err)
	}

	if err := removeSessionDirDataFirst(dir); err != nil {
		t.Fatalf("原子写在途临时名删不掉时，清理不得失败: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, chunkSessionJSONName)); !os.IsNotExist(err) {
		t.Fatalf("清理成功后 session.json 应被删除, stat err=%v", err)
	}
}
