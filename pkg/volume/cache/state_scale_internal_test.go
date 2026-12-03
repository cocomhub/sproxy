// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

// state_scale_internal_test.go 锁定 P0-1 的场景级回归：**大池重启后条目与 awaiting_upload
// 完整**（旧实现 40 万条目 ≈ 78 MiB 超 64 MiB 上限 ⇒ 重启 Len=0 ⇒ awaiting_upload 被重建登记
// 为 unverified(Rebuilt) ⇒ 幽灵保护永久拒绝补传）。
//
// 规模：本用例用 Store 直接写入 40 万条（不落物理文件），覆盖「旧上限」的体积与条数量级；
// 更小的 15 万条 >64 MiB 体积用例见 TestStore_LoadsFileAboveLegacyByteLimit。

import (
	"path/filepath"
	"strconv"
	"testing"
)

// TestStore_LargePoolRestartKeepsEntriesAndAwaitingUpload 锁定 40 万条目重启后条目数完整，
// 且 awaiting_upload 条目（含补传判定字段）一条不少。
func TestStore_LargePoolRestartKeepsEntriesAndAwaitingUpload(t *testing.T) {
	// 该用例要真实读写 ~60 MiB 状态文件，属 IO 密集回归证据；串行避免并行放大磁盘抖动。
	// sproxy:serial: 需要真实落盘数十万条目以复现「大池重启」场景，占用较大磁盘带宽
	const total = 400_000
	dir := t.TempDir()
	path := filepath.Join(dir, "pool.json")
	s := openStoreForTest(t, path)
	for i := range total {
		state := StateClean
		hash := ""
		existed := false
		if i%16_000 == 0 {
			// 均匀铺开 awaiting_upload，覆盖分片与侧文件两条恢复路径（0,16000,...,384000 ⇒ 25 条）。
			state, hash, existed = StateAwaitingUpload, "deadbeef", true
		}
		e := Entry{Owner: "o", Volume: "v",
			Path: "o/user/f-" + strconv.Itoa(i), Size: int64(i % 4096),
			State: state, Storage: i % 2, AccessAt: int64(i), LocalHash: hash, RemoteExisted: existed}
		if err := s.Put(e); err != nil {
			t.Fatalf("Put(%d): %v", i, err)
		}
	}
	flushStoreForTest(t, s)

	reopened := openStoreForTest(t, path)
	if got := reopened.Len(); got != total {
		t.Fatalf("大池重启后条目必须完整：Len=%d, want %d", got, total)
	}
	var gotAwaitingUpload int
	reopened.Range(func(e Entry) bool {
		if e.State == StateAwaitingUpload {
			gotAwaitingUpload++
			if e.LocalHash == "" || !e.RemoteExisted {
				t.Fatalf("awaiting_upload 的补传判据字段必须完整恢复：%+v", e)
			}
		}
		return true
	})
	if gotAwaitingUpload != 25 {
		t.Fatalf("awaiting_upload 条目必须全部恢复：got %d, want 25", gotAwaitingUpload)
	}
}
