// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretsview

import (
	"bytes"
	"context"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/storage"
)

// TestRootSecretsFS_ChmodSecretHardensMode 经 Root 的视图必须以**回调**方式保留「本地 0600」
// 加固：`secrets.Manager` 的权限收紧此前靠 `*syncpkg.LocalFS` 类型断言，而经 Root 的视图不是
// LocalFS ⇒ 断言会静默跳过（加固消失）。`ChmodSecret` 提供等价能力。
//
// 变异：回调不接线（`Manager.chmodSecret` 忽略回调）→ 权限停留在写入时的 0644 → 红。
func TestRootSecretsFS_ChmodSecretHardensMode(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Windows 无 POSIX 权限位语义（os.Chmod 仅只读位）")
	}
	rt := newEncryptedSecretsRoot(t)
	fsys := NewRootSecretsFS(rt, "secrets", nil)
	rootFS, ok := fsys.(*rootSecretsFS)
	if !ok {
		t.Fatalf("视图类型 = %T", fsys)
	}
	if err := fsys.WriteFile(context.Background(), storage.LogicalKey{}, "k", strings.NewReader("v"), 1, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	abs, _ := rt.Abs("secrets/k")
	before, serr := os.Stat(abs)
	if serr != nil {
		t.Fatal(serr)
	}
	if before.Mode().Perm() == 0o600 {
		t.Fatal("前置条件不成立：写后权限应尚未收紧（否则本用例不具区分力）")
	}
	if err := rootFS.ChmodSecret("k"); err != nil {
		t.Fatalf("ChmodSecret: %v", err)
	}
	after, serr := os.Stat(abs)
	if serr != nil {
		t.Fatal(serr)
	}
	if after.Mode().Perm() != 0o600 {
		t.Fatalf("权限应收紧为 0600, got %o", after.Mode().Perm())
	}
}

// newEncryptedSecretsRoot 建一个已启用 at-rest 加密的卷根。
func newEncryptedSecretsRoot(t *testing.T) *storage.Root {
	t.Helper()
	rt, err := storage.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = rt.Close() })
	if serr := rt.SetEncryption(bytes.Repeat([]byte{3}, 32)); serr != nil {
		t.Fatalf("SetEncryption: %v", serr)
	}
	return rt
}
