// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"context"
	"testing"

	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// delete_soft_external_test.go 钉住「外部卷软删必须 fail-closed」这条破坏性语义契约。
//
// 背景：软删是**显式**请求（`?soft=true` ⇒ 回收站、可恢复），而外部卷（加密/远端）没有回收站实现
// （trash 桶在本地租户根）。此前 `deleteExternalVolume` **无条件硬删** ⇒ 用户显式要求「可恢复删除」
// 却得到「不可恢复删除」= **静默降级 + 数据丢失**（本项目明令禁止的缺陷形态）。
//
// 变异：去掉 SoftDelete 的 fail-closed 分支 ⇒ 第一条用例红（ExternalDelete 被调用 = 数据已不可恢复）。

// TestDeleteFile_ExternalVolume_SoftDeleteFailClosed：显式软删 ⇒ 必须报错且**不触碰数据**。
func TestDeleteFile_ExternalVolume_SoftDeleteFailClosed(t *testing.T) {
	t.Parallel()
	ops := &fakeExternalOps{delOK: true}
	env := renameExternalEnv(t, ops)

	_, err := env.svc.DeleteFile(context.Background(), DeleteFileInput{
		Owner: "alice", RemotePath: "a.bin", ExplicitVol: "vault",
		SoftDelete: true, SkipChecksumVerify: true,
	})
	if err == nil {
		t.Fatal("外部卷软删必须 fail-closed（禁止静默降级为不可恢复硬删）")
	}
	// 决定性断言：被拒时**不得**调用 ExternalDelete——否则数据已经不可恢复，报错也晚了。
	if len(ops.deletes) != 0 {
		t.Fatalf("软删被拒时不得调用 ExternalDelete，got %d 次（%+v）", len(ops.deletes), ops.deletes)
	}
}

// TestDeleteFile_ExternalVolume_HardDeleteStillWorks：硬删（非 soft）不受影响（零回归）。
func TestDeleteFile_ExternalVolume_HardDeleteStillWorks(t *testing.T) {
	t.Parallel()
	ops := &fakeExternalOps{delOK: true}
	env := renameExternalEnv(t, ops)

	if _, err := env.svc.DeleteFile(context.Background(), DeleteFileInput{
		Owner: "alice", RemotePath: "a.bin", ExplicitVol: "vault",
		SkipChecksumVerify: true,
	}); err != nil {
		t.Fatalf("外部卷硬删失败: %v", err)
	}
	if len(ops.deletes) != 1 {
		t.Fatalf("硬删应调用 ExternalDelete 恰好 1 次，got %d", len(ops.deletes))
	}
}

// TestDeleteFile_LocalSoftDeleteWithExternalVolume_Implicit 锁定多卷部署的**本地软删**：
// owner 视图里只要存在任一外部卷，旧的 deleteExternalVolume 在「未指定卷」时无条件拒绝
// soft=true ⇒ 默认卷里的普通文件也无法软删（真机 2026-12-14：配了 baidu 卷后，Web 删除
// 默认卷文件一律 400「外部卷暂不支持回收站删除」）。回收站只依赖本地租户根，文件在本地
// 就应按本地软删处理，外部卷是否有回收站无关。
func TestDeleteFile_LocalSoftDeleteWithExternalVolume_Implicit(t *testing.T) {
	t.Parallel()
	ops := &fakeExternalOps{delOK: true}
	env := newDirsEnv(t)
	env.externalOps = ops
	env.enableVolumes(t, "default")
	// 在**同一份**本地卷根之上追加一个无本地 Root 的外部卷（复用 enableVolumes 的句柄，
	// 避免测试自建 os.Root 在 Windows 上遗留句柄导致 TempDir 清理失败）。
	env.volSet = registry.NewSet(
		[]volume.Volume{
			{Name: "default", RootDir: env.root},
			{Name: "vault", RootDir: t.TempDir()}, // 无本地 Root ⇒ 外部卷
		},
		map[string]*storage.Root{"default": env.volRoots["default"]}, nil, env.pools, "default")
	t.Cleanup(func() { _ = env.volSet.Close() })
	env.enableWriteDefaults()

	const body = "local-soft-delete"
	writeUserFile(t, env, "alice", "user/local.txt", body)

	res, err := env.svc.DeleteFile(context.Background(), DeleteFileInput{
		Owner: "alice", RemotePath: "local.txt", SoftDelete: true,
		ExpectedChecksum: sha256Hex([]byte(body)),
	})
	if err != nil {
		t.Fatalf("多卷部署下本地文件必须可软删: %v", err)
	}
	if res.Outcome != DeleteOutcomeDeleted {
		t.Fatalf("outcome=%q want deleted", res.Outcome)
	}
	// 决定性断言：不触碰外部卷（软删与外部卷无关）。
	if len(ops.deletes) != 0 {
		t.Fatalf("本地软删不得调用 ExternalDelete，got %d", len(ops.deletes))
	}
}

// TestDeleteFile_ExternalOnlyFile_ImplicitSoftDeleteRejected 未指定卷、文件**确实在外部卷**上时
// 仍必须 fail-closed（提示改硬删），但拒绝判据必须是「外部卷真的持有该文件」，而不是「存在外部卷」。
func TestDeleteFile_ExternalOnlyFile_ImplicitSoftDeleteRejected(t *testing.T) {
	t.Parallel()
	ops := &fakeExternalOps{delOK: true, statSize: 4096}
	env := renameExternalEnv(t, ops)

	_, err := env.svc.DeleteFile(context.Background(), DeleteFileInput{
		Owner: "alice", RemotePath: "a.bin", SoftDelete: true, SkipChecksumVerify: true,
	})
	if err == nil {
		t.Fatal("文件只在外部卷上时，软删必须 fail-closed")
	}
	if len(ops.deletes) != 0 {
		t.Fatalf("软删被拒时不得调用 ExternalDelete，got %d", len(ops.deletes))
	}
}
