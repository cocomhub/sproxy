// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// stale_meta_test.go 钉住「覆盖写失败后 sidecar 不得描述旧内容」的信任语义。
//
// 场景（审查 P1）：v1 已上传（远端 v1 + sidecar v1）→ v2 覆盖写遇到**瞬时**远端错误 ⇒
// `CachedFS` 把完整的本地副本转 `awaiting_upload`（v2 字节，唯一副本）⇒ `trusted` 主写失败、
// 不更新 sidecar（仍是 v1）。此时读路径 `CachedFS.OpenRead` 命中本地并返回 **v2**，而
// `meta.VerifyReadSeeker` 用 sidecar v1 校验 ⇒ 长度不符 ⇒ 下载**恒失败**（且核对/补传/
// 幽灵保护会让该状态长期持续，客户端重试也只会撞同一个失配）。
//
// 修法：sidecar 是「内容完整性证据」而非内容本身——旧 sidecar 描述的内容已被替换（哪怕
// 替换只落在本地副本上），留着它只会把「本次写入未成功」升级成「该对象永久不可读」。
// 因此主写失败时按既有 C1 原则（宁可无校验、不可恒失配）**失效 sidecar**，读路径退化为
// 「无 sidecar ⇒ 不校验」。

package trusted_test

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files/meta"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/trusted"
)

// TestTrustedOverwriteFailureInvalidatesStaleSidecar 锁定：覆盖写**失败**后，描述旧内容的
// sidecar 必须失效（否则本地副本若已是新内容，读路径按旧 sidecar 校验恒失配）。
func TestTrustedOverwriteFailureInvalidatesStaleSidecar(t *testing.T) {
	t.Parallel()
	chain, _, _ := newCachedChain(t, 1<<20)
	const p = "alice/user/docs/a.bin"
	v1 := []byte("version-one!")
	v2 := []byte("version-two-is-longer")
	if err := chain.WriteFile(t.Context(), syncpkg.LogicalKey{}, p, strings.NewReader(string(v1)), int64(len(v1)), 0); err != nil {
		t.Fatalf("写入 v1: %v", err)
	}
	pv, ok := chain.(meta.Provider)
	if !ok {
		t.Fatal("链上应实现 meta.Provider")
	}
	fm, ferr := pv.FileMeta(t.Context(), p)
	if ferr != nil {
		t.Fatalf("v1 写后 sidecar 必须存在: %v", ferr)
	}
	if fm.Size != int64(len(v1)) {
		t.Fatalf("sidecar.Size = %d，want %d", fm.Size, len(v1))
	}

	// v2 覆盖写：注入永久性错误（不保留 awaiting_upload），验证「失败即失效 sidecar」本身。
	failing := &failMainWriteFS{FS: chain}
	tv := trusted.Wrap(failing, trusted.Options{})
	if err := tv.WriteFile(t.Context(), syncpkg.LogicalKey{}, p, strings.NewReader(string(v2)), int64(len(v2)), 0); err == nil {
		t.Fatal("覆盖写失败必须返回错误")
	}
	got, oerr := pv.FileMeta(t.Context(), p)
	if oerr == nil && got != nil {
		t.Fatalf("覆盖写失败后旧 sidecar（描述 v1）必须失效，实际仍存在：Size=%d", got.Size)
	}
	// 读路径随后必须能读到**未失效**的内容（本地仍是 v1 或回源 v1）而不报校验失配。
	rc, rerr := chain.OpenRead(t.Context(), p)
	if rerr != nil {
		t.Fatalf("OpenRead: %v", rerr)
	}
	b, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(b) != string(v1) {
		t.Fatalf("内容 = %q，want 未被提交的 v1", b)
	}
}

// TestTrustedStagedWriteFailureInvalidatesStaleSidecar 同口径覆盖 staged 交付的失败分支。
func TestTrustedStagedWriteFailureInvalidatesStaleSidecar(t *testing.T) {
	t.Parallel()
	chain, _, _ := newCachedChain(t, 1<<20)
	const p = "alice/user/docs/b.bin"
	v1 := []byte("staged-v1")
	if err := chain.WriteFile(t.Context(), syncpkg.LogicalKey{}, p, strings.NewReader(string(v1)), int64(len(v1)), 0); err != nil {
		t.Fatalf("写入 v1: %v", err)
	}
	pv := chain.(meta.Provider)
	if _, ferr := pv.FileMeta(t.Context(), p); ferr != nil {
		t.Fatalf("v1 写后 sidecar 必须存在: %v", ferr)
	}
	failing := &failMainWriteFS{FS: chain}
	tv, ok := trusted.Wrap(failing, trusted.Options{}).(*trusted.TrustedVolumeFS)
	if !ok {
		t.Fatal("Wrap 应返回 *TrustedVolumeFS")
	}
	if err := tv.WriteFromStagedPath(t.Context(), p, writeTemp(t, "staged-v2-longer"), 16, 0); err == nil {
		t.Fatal("staged 覆盖写失败必须返回错误")
	}
	if got, oerr := pv.FileMeta(t.Context(), p); oerr == nil && got != nil {
		t.Fatalf("staged 覆盖写失败后旧 sidecar 必须失效，实际仍存在：Size=%d", got.Size)
	}
}

// TestTrustedWriteFailureKeepsRemoteUnchanged 对照：失败路径**不得**改动远端内容（失效 sidecar
// 是唯一的副作用；删主文件会把「写失败」升级成数据丢失）。
func TestTrustedWriteFailureKeepsRemoteUnchanged(t *testing.T) {
	t.Parallel()
	chain, _, inner := newCachedChain(t, 1<<20)
	const p = "alice/user/docs/c.bin"
	v1 := []byte("keep-me")
	if err := chain.WriteFile(t.Context(), syncpkg.LogicalKey{}, p, strings.NewReader(string(v1)), int64(len(v1)), 0); err != nil {
		t.Fatalf("写入 v1: %v", err)
	}
	failing := &failMainWriteFS{FS: chain}
	tv := trusted.Wrap(failing, trusted.Options{})
	if err := tv.WriteFile(t.Context(), syncpkg.LogicalKey{}, p, strings.NewReader("nope"), 4, 0); err == nil {
		t.Fatal("应返回写入错误")
	}
	if e, serr := inner.Stat(t.Context(), p); serr != nil || e == nil || e.Size != int64(len(v1)) {
		t.Fatalf("失败路径不得删除/改动远端主文件：e=%+v err=%v", e, serr)
	}
}

// writeTemp 在临时目录落一份内容并返回其路径（staged 交付用例共用）。
func writeTemp(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "staged.bin")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatalf("预置 staging 文件: %v", err)
	}
	return p
}
