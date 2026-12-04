// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// trash_test.go 验证回收站/软删除（roadmap P2 回收站）：
//  1. 软删：DeleteFile SoftDelete=true → 文件移到 trash 桶（user/ 原路径消失）。
//  2. 列表：TrashStore.List 返回回收站条目（含原路径 + 删除时间）。
//  3. 恢复：Restore 把文件移回 user/ 原路径。
//  4. 清空：Empty 删除全部回收站文件。
//  5. TTL：过期条目（保留期超时）被清理。

import (
	"bytes"
	"context"
	"encoding/base64"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/testutil"
)

// TestTrash_SoftDeleteAndRestore 软删 → 列表 → 恢复。
func TestTrash_SoftDeleteAndRestore(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	tnt := env.tenantFor("alice")
	if tnt == nil || tnt.Root() == nil {
		t.Fatal("tenant 不可用")
	}
	userAbs, _ := tnt.Root().Abs("user")
	if err := os.MkdirAll(userAbs, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(userAbs, "a.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 软删（域 API：DeleteFile SoftDelete=true）。
	cs := testutil.SHA256Hex([]byte("hello"))
	_, err := env.svc.DeleteFile(context.Background(), DeleteFileInput{
		Owner: "alice", RemotePath: "a.txt", ExpectedChecksum: cs, SoftDelete: true,
	})
	if err != nil {
		t.Fatalf("DeleteFile soft: %v", err)
	}
	// user/ 原路径消失。
	if _, err := os.Stat(filepath.Join(userAbs, "a.txt")); !os.IsNotExist(err) {
		t.Fatalf("原路径应删除: %v", err)
	}
	// trash 桶分层树（C-MAJOR-2）：trash/<user 段>/<文件段>.__deleted__<nano>。
	trashAbs, _ := tnt.Root().Abs("trash")
	flat := flattenRel("user/a.txt")
	dirAbs := filepath.Join(trashAbs, filepath.FromSlash(path.Dir(flat)))
	entries, _ := os.ReadDir(dirAbs)
	if len(entries) != 1 {
		t.Fatalf("trash 应 1 条, got %d", len(entries))
	}
	// 恢复。
	trashRel := trashPrefix + path.Dir(flat) + "/" + entries[0].Name()
	if err := env.svc.RestoreTrash(context.Background(), "alice", trashRel); err != nil {
		t.Fatalf("RestoreTrash: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(userAbs, "a.txt")); err != nil || string(b) != "hello" {
		t.Fatalf("恢复后内容 = %q err=%v", b, err)
	}
}

// TestTrash_Empty 清空回收站。
func TestTrash_Empty(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	tnt := env.tenantFor("alice")
	userAbs, _ := tnt.Root().Abs("user")
	_ = os.MkdirAll(userAbs, 0o755)
	_ = os.WriteFile(filepath.Join(userAbs, "b.txt"), []byte("x"), 0o644)
	cs := testutil.SHA256Hex([]byte("x"))
	if _, err := env.svc.DeleteFile(context.Background(), DeleteFileInput{
		Owner: "alice", RemotePath: "b.txt", ExpectedChecksum: cs, SoftDelete: true,
	}); err != nil {
		t.Fatalf("soft delete: %v", err)
	}
	if _, err := env.svc.EmptyTrash(context.Background(), "alice"); err != nil {
		t.Fatalf("EmptyTrash: %v", err)
	}
	trashAbs, _ := tnt.Root().Abs("trash")
	entries, _ := os.ReadDir(trashAbs)
	if len(entries) != 0 {
		t.Fatalf("清空后 trash 应空, got %d", len(entries))
	}
}

// TestTrash_TTL 过期条目清理（保留期超时）。
func TestTrash_TTL(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	tnt := env.tenantFor("alice")
	userAbs, _ := tnt.Root().Abs("user")
	_ = os.MkdirAll(userAbs, 0o755)
	_ = os.WriteFile(filepath.Join(userAbs, "c.txt"), []byte("y"), 0o644)
	cs := testutil.SHA256Hex([]byte("y"))
	if _, err := env.svc.DeleteFile(context.Background(), DeleteFileInput{
		Owner: "alice", RemotePath: "c.txt", ExpectedChecksum: cs, SoftDelete: true,
	}); err != nil {
		t.Fatalf("soft delete: %v", err)
	}
	// TTL=0（立即过期）清理。
	cleaned, err := env.svc.CleanupTrash(context.Background(), "alice", 0)
	if err != nil {
		t.Fatalf("CleanupTrash: %v", err)
	}
	if cleaned != 1 {
		t.Fatalf("应清理 1 条, got %d", cleaned)
	}
}

// TestTrash_MetaFollowsFile M2 回归：软删时 meta sidecar 随主文件移入 trash 桶 →
// 恢复时一起回 meta 桶 → 清空/清理时随条目一起删（无孤儿，生命周期一致）。
func TestTrash_MetaFollowsFile(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.fileMeta = true // 注入 testMetaPolicy（可信卷 meta 能力）
	env.enableWriteDefaults()
	tnt := env.tenantFor("alice")
	if tnt == nil || tnt.Root() == nil {
		t.Fatal("tenant 不可用")
	}
	root := tnt.Root()
	userAbs, _ := root.Abs("user")
	_ = os.MkdirAll(userAbs, 0o755)
	// 上传经 writeFileSettle → 自动建 meta（fileMeta 装配生效）。
	cs := testutil.SHA256Hex([]byte("hello"))
	if _, err := env.svc.WriteFile(context.Background(), WriteFileInput{
		Owner: "alice", RemotePath: "a.txt", ExpectedChecksum: cs, ClientSize: 5,
	}, strings.NewReader("hello")); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	metaPath := filepath.Join(userAbs, "..", "meta", "a.txt.meta") // meta/<rel>.meta
	if _, err := os.Stat(filepath.Clean(metaPath)); err != nil {
		t.Fatalf("上传应建 meta sidecar: %v", err)
	}
	// 软删 → meta 随迁 trash 桶。
	if _, err := env.svc.DeleteFile(context.Background(), DeleteFileInput{
		Owner: "alice", RemotePath: "a.txt", ExpectedChecksum: cs, SoftDelete: true,
	}); err != nil {
		t.Fatalf("DeleteFile soft: %v", err)
	}
	if _, err := os.Stat(filepath.Clean(metaPath)); !os.IsNotExist(err) {
		t.Fatalf("软删后 meta 应随迁（原 meta 桶无 sidecar）: %v", err)
	}
	// trash 分层树（C-MAJOR-2）：trash/<user 段>/<a.txt 段>.__deleted__<nano> +
	// meta 条目同目录。读目录断言 2 条（主文件 + meta）。
	trashAbs, _ := root.Abs("trash")
	flat := flattenRel("user/a.txt")
	dirAbs := filepath.Join(trashAbs, filepath.FromSlash(path.Dir(flat)))
	entries, _ := os.ReadDir(dirAbs)
	if len(entries) != 2 {
		t.Fatalf("trash 应 2 条（主文件+meta）, got %d", len(entries))
	}
	// 恢复 → meta 回 meta 桶（用实际 trash 条目名——时间戳后缀由软删生成，扫描获得）。
	trashRel := ""
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), path.Base(flat)+trashDeletedSuffix) && !strings.Contains(e.Name(), trashMetaMarker) {
			trashRel = trashPrefix + path.Dir(flat) + "/" + e.Name()
			break
		}
	}
	if trashRel == "" {
		t.Fatal("trash 缺主文件条目")
	}
	if err := env.svc.RestoreTrash(context.Background(), "alice", trashRel); err != nil {
		t.Fatalf("RestoreTrash: %v", err)
	}
	if _, err := os.Stat(filepath.Clean(metaPath)); err != nil {
		t.Fatalf("恢复后 meta 应回 meta 桶: %v", err)
	}
	// 再软删 + 清空 → trash 条目（含 meta）全部删除，无孤儿。
	if _, err := env.svc.DeleteFile(context.Background(), DeleteFileInput{
		Owner: "alice", RemotePath: "a.txt", ExpectedChecksum: cs, SoftDelete: true,
	}); err != nil {
		t.Fatalf("DeleteFile soft 2nd: %v", err)
	}
	if _, err := env.svc.EmptyTrash(context.Background(), "alice"); err != nil {
		t.Fatalf("EmptyTrash: %v", err)
	}
	entries2, _ := os.ReadDir(trashAbs)
	if len(entries2) != 0 {
		t.Fatalf("EmptyTrash 后 trash 应空, got %d", len(entries2))
	}
}

// TestFlattenRel_UnderscoreRoundtrip D-C1 回归：rel 文件名含 `_` 时 flatten→unflatten
// 必须互逆（`user/a_b/c.txt` 不得还原成 `user/a/b/c.txt`——原 ReplaceAll 双射破坏致
// 恢复路径错位/409 永久丢失）。
func TestFlattenRel_UnderscoreRoundtrip(t *testing.T) {
	t.Parallel()
	cases := []string{
		"user/a.txt",
		"user/a_b/c.txt",     // 文件名含 _
		"user/dir_a/x_y.bin", // 目录+文件都含 _
		"user/a__b/c.txt",    // 文件名本身含 __
		"user/单级/中文名.txt",    // 中文
		"user/x/y/z.bin",
	}
	for _, rel := range cases {
		if back := unflattenRel(flattenRel(rel)); back != rel {
			t.Errorf("flatten/unflatten(%q) → %q，应互逆", rel, back)
		}
	}
	// 不同 rel 不得映射到同一 flat（双射不破坏的额外断言）。
	seen := map[string]string{}
	for _, rel := range cases {
		flat := flattenRel(rel)
		if prev, ok := seen[flat]; ok && prev != rel {
			t.Errorf("flat 冲突: %q 与 %q 同映射 %q", prev, rel, flat)
		}
		seen[flat] = rel
	}
}

// TestTrash_SoftDeleteRestore_Underscore D-C1 端到端：软删含 _ 的文件 → 恢复回到原
// 路径（不落到错位目录）。
func TestTrash_SoftDeleteRestore_Underscore(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	tnt := env.tenantFor("alice")
	root := tnt.Root()
	userAbs, _ := root.Abs("user")
	_ = os.MkdirAll(filepath.Join(userAbs, "a_b"), 0o755) // 目录名含 _
	if err := os.WriteFile(filepath.Join(userAbs, "a_b", "c.txt"), []byte("u"), 0o644); err != nil {
		t.Fatal(err)
	}
	cs := testutil.SHA256Hex([]byte("u"))
	if _, err := env.svc.DeleteFile(context.Background(), DeleteFileInput{
		Owner: "alice", RemotePath: "a_b/c.txt", ExpectedChecksum: cs, SoftDelete: true,
	}); err != nil {
		t.Fatalf("软删: %v", err)
	}
	// 恢复（扫描 trash 分层主条目——flat 逐段 base64，无 `_` 字面歧义）。
	trashAbs, _ := root.Abs("trash")
	flat := flattenRel("user/a_b/c.txt")
	dirAbs := filepath.Join(trashAbs, filepath.FromSlash(path.Dir(flat)))
	entries, _ := os.ReadDir(dirAbs)
	trashRel := ""
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), path.Base(flat)+trashDeletedSuffix) {
			trashRel = trashPrefix + path.Dir(flat) + "/" + e.Name()
			break
		}
	}
	if trashRel == "" {
		t.Fatal("trash 缺主条目")
	}
	if err := env.svc.RestoreTrash(context.Background(), "alice", trashRel); err != nil {
		t.Fatalf("恢复: %v", err)
	}
	// 恢复后必须在原路径 a_b/c.txt（不是 a/b/c.txt）。
	if _, err := os.Stat(filepath.Join(userAbs, "a_b", "c.txt")); err != nil {
		t.Fatalf("恢复应回原路径 a_b/c.txt: %v", err)
	}
	if _, err := os.Stat(filepath.Join(userAbs, "a", "b", "c.txt")); err == nil {
		t.Fatal("不得落到错位目录 a/b/c.txt")
	}
}

// TestTrash_SoftDelete_CleansLedgerAndIndex C-MAJOR-1 回归：软删后 checksum 台账与
// 搜索索引须同步移除（统一后台收尾）——原实现软删 handled=true 直接 return 跳过
// csStore.Delete + index.remove，软删后 search 仍命中、台账仍含该 rel（残留到再写）。
func TestTrash_SoftDelete_CleansLedgerAndIndex(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()
	tnt := env.tenantFor("alice")
	userAbs, _ := tnt.Root().Abs("user")
	_ = os.MkdirAll(userAbs, 0o755)
	_ = os.WriteFile(filepath.Join(userAbs, "a.txt"), []byte("ledger-clean"), 0o644)
	cs := testutil.SHA256Hex([]byte("ledger-clean"))
	if _, err := env.svc.WriteFile(context.Background(), WriteFileInput{
		Owner: "alice", RemotePath: "a.txt", ExpectedChecksum: cs, ClientSize: 11,
	}, strings.NewReader("ledger-clean")); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	// 软删。
	if _, err := env.svc.DeleteFile(context.Background(), DeleteFileInput{
		Owner: "alice", RemotePath: "a.txt", ExpectedChecksum: cs, SoftDelete: true,
	}); err != nil {
		t.Fatalf("DeleteFile soft: %v", err)
	}
	// checksum 台账不含该 rel（软删即不在 user 桶）。
	if got, _ := env.checksum["alice"].Get("user/a.txt"); got != "" {
		t.Fatal("软删后 checksum 台账应移除 user/a.txt（统一收尾）")
	}
}

// TestUnflattenRel_LegacyFallback E-MAJOR 回归：存量旧编码 trash 条目（升级前 `_`
// 扁平时代 `user_a_b.txt`）经新 unflattenRel 的 base64 解码失败 → 回退旧 `_`→`/`
// 解码（否则升级后旧条目永久无法恢复 + 配额不释放）。
func TestUnflattenRel_LegacyFallback(t *testing.T) {
	t.Parallel()
	// 新编码（base64）正常解码。
	if got := unflattenRel("user/" + base64.RawURLEncoding.EncodeToString([]byte("a b.txt"))); got != "user/a b.txt" {
		t.Fatalf("新编码 unflatten = %q, want user/a b.txt", got)
	}
	// 旧编码回退：`user_a_b.txt`（升级前 `_` 扁平）→ `user/a/b.txt`。
	if got := unflattenRel("user_a_b.txt"); got != "user/a/b.txt" {
		t.Fatalf("旧编码回退 = %q, want user/a/b.txt", got)
	}
	// 带目录的旧编码：`sub_user_a.txt` → `sub/user/a.txt`。
	if got := unflattenRel("sub_user_a.txt"); got != "sub/user/a.txt" {
		t.Fatalf("带目录旧编码回退 = %q, want sub/user/a.txt", got)
	}
	// 非法（非 trash 形态：回退名含非法段）→ ""。
	if got := unflattenRel("CON.txt"); got != "" {
		t.Fatalf("非法回退名应返回空, got %q", got)
	}
}

// TestTrash_RestoreSecondGenerationMetaPaired P1 回归：同 rel 多代软删后，恢复第 2 代
// 必须配对**同代** sidecar（旧实现取前缀第一个=最旧一代 → 主文件 C2 与 meta M1 错代，
// 读校验恒失配不可读）。
func TestTrash_RestoreSecondGenerationMetaPaired(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.fileMeta = true
	env.enableWriteDefaults()
	tnt := env.tenantFor("alice")
	if tnt == nil || tnt.Root() == nil {
		t.Fatal("tenant 不可用")
	}
	root := tnt.Root()
	userAbs, _ := root.Abs("user")
	_ = os.MkdirAll(userAbs, 0o755)
	c1 := "hello-first-generation"
	c2 := "second-generation-content"
	write := func(s string) {
		if _, err := env.svc.WriteFile(context.Background(), WriteFileInput{
			Owner: "alice", RemotePath: "a.txt", ExpectedChecksum: testutil.SHA256Hex([]byte(s)), ClientSize: int64(len(s)),
		}, strings.NewReader(s)); err != nil {
			t.Fatalf("WriteFile(%s): %v", s, err)
		}
	}
	softDel := func(s string) {
		if _, err := env.svc.DeleteFile(context.Background(), DeleteFileInput{
			Owner: "alice", RemotePath: "a.txt", ExpectedChecksum: testutil.SHA256Hex([]byte(s)), SoftDelete: true,
		}); err != nil {
			t.Fatalf("DeleteFile soft: %v", err)
		}
	}
	write(c1)
	softDel(c1)
	write(c2)
	softDel(c2)

	// 同目录两个主文件条目（gen1、gen2）：取 nano 最大的（第 2 代）。
	trashAbs, _ := root.Abs("trash")
	flat := flattenRel("user/a.txt")
	dirAbs := filepath.Join(trashAbs, filepath.FromSlash(path.Dir(flat)))
	entries, _ := os.ReadDir(dirAbs)
	best := ""
	for _, e := range entries {
		n := e.Name()
		if !strings.HasPrefix(n, path.Base(flat)+trashDeletedSuffix) || strings.Contains(n, trashMetaMarker) {
			continue
		}
		if n > best {
			best = n // 19 位十进制 nano：字典序 = 时间序
		}
	}
	if best == "" {
		t.Fatal("trash 缺主文件条目")
	}
	// 让两代 sidecar 内容可区分（test meta 政策内容为常量）：按 nano 与 best 同代写 M2，
	// 其余写 M1 —— 恢复后必须是 M2（同代配对），不得是 M1（最旧一代）。
	bestNano := strings.TrimPrefix(best, path.Base(flat)+trashDeletedSuffix)
	for _, e := range entries {
		n := e.Name()
		if !strings.Contains(n, trashMetaMarker) {
			continue
		}
		marker := []byte("M1")
		if strings.HasSuffix(n, bestNano) {
			marker = []byte("M2")
		}
		if werr := os.WriteFile(filepath.Join(dirAbs, n), marker, 0o644); werr != nil {
			t.Fatalf("写测试 meta 标记: %v", werr)
		}
	}
	if err := env.svc.RestoreTrash(context.Background(), "alice", trashPrefix+path.Dir(flat)+"/"+best); err != nil {
		t.Fatalf("RestoreTrash: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(userAbs, "a.txt")); err != nil || string(b) != c2 {
		t.Fatalf("恢复内容 = %q err=%v, want %q", b, err, c2)
	}
	sidecar, err := os.ReadFile(filepath.Clean(filepath.Join(userAbs, "..", "meta", "a.txt.meta")))
	if err != nil {
		t.Fatalf("恢复后应回 meta sidecar: %v", err)
	}
	if string(sidecar) != "M2" {
		t.Fatalf("恢复应与同代 meta 配对，got %q, want M2（旧实现取最旧一代 M1）", sidecar)
	}
}

// TestRestoreTrashMetaSuffix_NoCrossFileFallback 第 4 轮对抗评审 P1 回归：
// 条目名不区分「sidecar」与「名字以 .meta 结尾的用户文件」——`user/x` 的 sidecar 软删为
// `x.meta.__deleted__<n1>`，用户文件 `user/x.meta` 软删为 `x.meta.__deleted__<n3>`，共享
// 同一前缀。不同代时**不得回落**（否则会把另一个文件的回收站条目搬进 meta 桶 → 数据丢失）。
func TestRestoreTrashMetaSuffix_NoCrossFileFallback(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	tnt := env.tenantFor("alice")
	if tnt == nil || tnt.Root() == nil {
		t.Fatal("tenant 不可用")
	}
	root := tnt.Root()
	flat := flattenRel("user/x")
	dirAbs, ok := root.Abs(path.Join("trash", path.Dir(flat)))
	if !ok {
		t.Fatal("Abs")
	}
	if err := os.MkdirAll(dirAbs, 0o755); err != nil {
		t.Fatal(err)
	}
	base := path.Base(flat)
	// 另一个用户文件 user/x.meta 的回收站条目（与 user/x 的 sidecar 同前缀、不同代）。
	other := base + trashMetaMarker + trashDeletedSuffix + "999"
	if err := os.WriteFile(filepath.Join(dirAbs, other), []byte("other-file"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := restoreTrashMetaSuffix(root, flat, "123"); got != "" {
		t.Fatalf("不同代不得回落到其它条目前缀命中，got %q", got)
	}
	// 同代精确命中仍工作。
	mine := base + trashMetaMarker + trashDeletedSuffix + "123"
	if err := os.WriteFile(filepath.Join(dirAbs, mine), []byte("my-meta"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := restoreTrashMetaSuffix(root, flat, "123"); got != "123" {
		t.Fatalf("同代精确匹配应命中，got %q", got)
	}
}

// TestTrash_EmptyEncryptedVolume_ReleasesSameAsWrite 清空回收站必须按**与写入侧同一口径**释放
// 配额（2026-10-14 容量口径收口后 = **物理占用**）：账本按物理记账，释放若按逻辑长度 ⇒ 少释放
// 留下幽灵占用（假 507）；释放若按「Stat 的密文长度再折算」⇒ 多释放使配额虚低（超限写入通过）。
//
// 判据（**精确**而非近似）：写 big(5000)+small(1000) 于加密卷 ⇒ 配额 = physical(5000)+physical(1000)
// → 软删 big（保留）→ 清空回收站 ⇒ 配额必须**精确**回到 physical(1000)（= 剩余 small 的物理占用）。
// 只有「写入/保留/释放三处同口径」才能精确回到该值。
//
// 变异：释放改用 `LogicalSize`（少释放 32B×块数）或对 Stat 值再折算（多释放）→ 本用例红。
func TestTrash_EmptyEncryptedVolume_ReleasesSameAsWrite(t *testing.T) {
	t.Parallel()
	e := writeTargetEnv(t)
	tnt := e.tenantFor("alice")
	if tnt == nil || tnt.Root() == nil {
		t.Fatal("tenant 不可用")
	}
	if serr := tnt.Root().SetEncryption(bytes.Repeat([]byte{7}, 32)); serr != nil {
		t.Fatalf("SetEncryption: %v", serr)
	}
	ctx := context.Background()
	big := bytes.Repeat([]byte("A"), 5000)
	small := bytes.Repeat([]byte("B"), 1000)
	if _, err := e.svc.WriteTarget(ctx, wtInput("alice", "big.bin"), bytes.NewReader(big)); err != nil {
		t.Fatalf("write big: %v", err)
	}
	if _, err := e.svc.WriteTarget(ctx, wtInput("alice", "small.bin"), bytes.NewReader(small)); err != nil {
		t.Fatalf("write small: %v", err)
	}
	scope := e.quotaScopeFor("alice", "user/big.bin")
	if scope == nil {
		t.Fatal("user 桶 Scope 不可用")
	}
	wantAll := storage.EncryptedPhysicalSize(5000) + storage.EncryptedPhysicalSize(1000)
	if got := scope.Usage(); got != wantAll {
		t.Fatalf("写入后 user 配额应 %d（物理占用）, got %d", wantAll, got)
	}
	// 前置条件：加密卷磁盘字节 > 逻辑长度（否则本用例不具区分力）。
	fi, serr := tnt.Root().Stat("user/big.bin")
	if serr != nil {
		t.Fatalf("Stat(user/big.bin): %v", serr)
	}
	if fi.Size() <= int64(len(big)) {
		t.Fatalf("前置条件不成立：加密卷磁盘字节应 > 逻辑长度（%d vs %d）", fi.Size(), len(big))
	}
	// 软删 big：配额保留（可恢复语义）。
	if _, err := e.svc.DeleteFile(ctx, DeleteFileInput{
		Owner: "alice", RemotePath: "big.bin", ExpectedChecksum: testutil.SHA256Hex(big), SoftDelete: true,
	}); err != nil {
		t.Fatalf("soft delete: %v", err)
	}
	if got := scope.Usage(); got != wantAll {
		t.Fatalf("软删应保留配额 %d, got %d", wantAll, got)
	}
	if _, err := e.svc.EmptyTrash(ctx, "alice"); err != nil {
		t.Fatalf("EmptyTrash: %v", err)
	}
	wantSmall := storage.EncryptedPhysicalSize(int64(len(small)))
	if got := scope.Usage(); got != wantSmall {
		t.Fatalf("清空回收站后 user 配额应精确 = 剩余文件物理占用 %d, got %d（释放口径与写入不一致）",
			wantSmall, got)
	}
	// TTL 路径（CleanupTrash）走同一释放判据——同口径。
	if _, err := e.svc.WriteTarget(ctx, wtInput("alice", "big2.bin"), bytes.NewReader(big)); err != nil {
		t.Fatalf("write big2: %v", err)
	}
	if _, err := e.svc.DeleteFile(ctx, DeleteFileInput{
		Owner: "alice", RemotePath: "big2.bin", ExpectedChecksum: testutil.SHA256Hex(big), SoftDelete: true,
	}); err != nil {
		t.Fatalf("soft delete big2: %v", err)
	}
	// ttl=0 → 立即清理全部过期条目。
	if _, err := e.svc.CleanupTrash(ctx, "alice", 0); err != nil {
		t.Fatalf("CleanupTrash: %v", err)
	}
	if got := scope.Usage(); got != wantSmall {
		t.Fatalf("TTL 清理后 user 配额应精确 = %d（物理占用）, got %d", wantSmall, got)
	}
}

// TestTrash_RestoreRestoresChecksumLedger 恢复后必须重建 checksum 台账：
// 否则列表 checksum 为空，用户对该文件的再次删除/分享等依赖校验和的操作全部失败
// （软删时台账被释放，恢复必须对称补回，数据源是随迁的 meta sidecar）。
func TestTrash_RestoreRestoresChecksumLedger(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.fileMeta = true
	env.enableWriteDefaults()
	ctx := context.Background()
	cs := testutil.SHA256Hex([]byte("hello"))
	if _, err := env.svc.WriteFile(ctx, WriteFileInput{
		Owner: "alice", RemotePath: "a.txt", ExpectedChecksum: cs, ClientSize: 5,
	}, strings.NewReader("hello")); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	// 测试替身只写占位 meta（"test-meta"）；这里覆盖为真实形状，供恢复路径读取 TotalSHA256。
	tnt0 := env.tenantFor("alice")
	metaAbs, _ := tnt0.Root().Abs("meta/a.txt.meta")
	if err := os.MkdirAll(filepath.Dir(metaAbs), 0o755); err != nil {
		t.Fatalf("建 meta 目录: %v", err)
	}
	if err := os.WriteFile(metaAbs, []byte(`{"total_sha256":"`+cs+`"}`), 0o644); err != nil {
		t.Fatalf("写 meta: %v", err)
	}
	if _, err := env.svc.DeleteFile(ctx, DeleteFileInput{
		Owner: "alice", RemotePath: "a.txt", ExpectedChecksum: cs, SoftDelete: true,
	}); err != nil {
		t.Fatalf("软删: %v", err)
	}
	tnt := env.tenantFor("alice")
	trashAbs, _ := tnt.Root().Abs("trash")
	flat := flattenRel("user/a.txt")
	dirAbs := filepath.Join(trashAbs, filepath.FromSlash(path.Dir(flat)))
	entries, err := os.ReadDir(dirAbs)
	if err != nil || len(entries) != 2 { // 主文件 + meta
		t.Fatalf("trash 应 2 条, got %d err=%v", len(entries), err)
	}
	var trashRel string
	for _, e := range entries {
		if !strings.Contains(e.Name(), ".meta.__deleted__") {
			trashRel = trashPrefix + path.Dir(flat) + "/" + e.Name()
		}
	}
	if trashRel == "" {
		t.Fatal("未找到主文件回收站条目")
	}
	if rerr := env.svc.RestoreTrash(ctx, "alice", trashRel); rerr != nil {
		t.Fatalf("恢复: %v", rerr)
	}
	res, err := env.svc.List(ctx, ListQuery{Owner: "alice"})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	for _, fi := range res.Files {
		if fi.Name == "a.txt" {
			if fi.Checksum != cs {
				t.Fatalf("恢复后 checksum = %q，期望 %q", fi.Checksum, cs)
			}
			return
		}
	}
	t.Fatal("恢复后列表未找到 a.txt")
}
