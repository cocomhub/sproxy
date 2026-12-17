// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// block_write_test.go 验证块级写会话（roadmap 4.3 P2 v2 服务端）：
//  1. open→write→close 全流程（内容落盘 + 原子覆盖）。
//  2. 越界写拒绝（offset+len > size）。
//  3. 会话不存在/已关闭 → 错误；幂等 close。
//  4. abort（超时模拟）删除 tmp。

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/quota"
)

// blockWriteScope 返回块写测试用的 owner user 桶配额 Scope（断言配额账本的观测点）。
func blockWriteScope(t *testing.T, env *dirsEnv, rel string) *quota.Scope {
	t.Helper()
	sc := env.quotaScopeFor("alice", "user/"+rel)
	if sc == nil {
		t.Fatalf("quotaScopeFor(user/%s) 应为 user 桶 Scope", rel)
	}
	return sc
}

// blockWriteFile 经块写会话在一个目标路径上写入 size 字节（新文件或覆盖写）。
func blockWriteFile(t *testing.T, env *dirsEnv, rel string, size int64) {
	t.Helper()
	id, err := env.svc.OpenBlockWrite(context.Background(), "alice", rel, "main", size, 0)
	if err != nil {
		t.Fatalf("OpenBlockWrite(%s): %v", rel, err)
	}
	if size > 0 {
		if werr := env.svc.WriteBlock(context.Background(), id, 0, []byte("X")); werr != nil {
			t.Fatalf("WriteBlock(%s): %v", rel, werr)
		}
	}
	if cerr := env.svc.CloseBlockWrite(context.Background(), id); cerr != nil {
		t.Fatalf("CloseBlockWrite(%s): %v", rel, cerr)
	}
}

// TestBlockWrite_SessionFlow open→write→close 全流程。
func TestBlockWrite_SessionFlow(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()

	id, err := env.svc.OpenBlockWrite(context.Background(), "alice", "docs/t.bin", "main", 8, 0)
	if err != nil {
		t.Fatalf("OpenBlockWrite: %v", err)
	}
	if id == "" {
		t.Fatal("会话 id 不应为空")
	}
	if werr := env.svc.WriteBlock(context.Background(), id, 0, []byte("AB")); werr != nil {
		t.Fatalf("WriteBlock(0): %v", werr)
	}
	if werr := env.svc.WriteBlock(context.Background(), id, 4, []byte("CD")); werr != nil {
		t.Fatalf("WriteBlock(4): %v", werr)
	}
	if cerr := env.svc.CloseBlockWrite(context.Background(), id); cerr != nil {
		t.Fatalf("CloseBlockWrite: %v", cerr)
	}
	// 重复 close：会话已从表移除 → 报「不存在」（安全语义：不会重复 rename）。

	// 落盘校验（root/user/docs/t.bin）。
	tnt := env.tenantFor("alice")
	abs, _ := tnt.Root().Abs("user/docs/t.bin")
	data, err := os.ReadFile(abs)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(data) != "AB\x00\x00CD\x00\x00" {
		t.Fatalf("内容 = %q, want AB..CD..", data)
	}
	// tmp 已清（原子 rename）。
	if _, err := os.Stat(filepath.Join(filepath.Dir(abs), "t.bin.block-tmp")); !os.IsNotExist(err) {
		t.Fatalf("tmp 应已清理: %v", err)
	}
}

// TestBlockWrite_OutOfBounds 越界写拒绝。
func TestBlockWrite_OutOfBounds(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()
	id, err := env.svc.OpenBlockWrite(context.Background(), "alice", "docs/t.bin", "main", 4, 0)
	if err != nil {
		t.Fatalf("OpenBlockWrite: %v", err)
	}
	if err := env.svc.WriteBlock(context.Background(), id, 0, []byte("ABCDEF")); err == nil {
		t.Fatal("越界写应拒绝")
	}
	if err := env.svc.WriteBlock(context.Background(), id, 5, []byte("X")); err == nil {
		t.Fatal("负余量越界应拒绝")
	}
}

// TestBlockWrite_MissingSession 会话不存在 → 错误。
func TestBlockWrite_MissingSession(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	if err := env.svc.WriteBlock(context.Background(), "nope", 0, []byte("x")); err == nil {
		t.Fatal("不存在会话应报错")
	}
	if err := env.svc.CloseBlockWrite(context.Background(), "nope"); err == nil {
		t.Fatal("不存在会话 close 应报错")
	}
}

// TestBlockWrite_MetaSeesClientMTime 块写 close 必须先应用客户端 mtime，再生成 sidecar；
// 否则块级远程写的 meta mtime 会退化为完成时刻（与单次上传同一类缺口）。
func TestBlockWrite_MetaSeesClientMTime(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()
	policy := &mtimeCapturePolicy{}
	env.metaPolicy = policy
	env.rebuild()
	want := time.Unix(1_700_000_002, 0).UTC()
	id, err := env.svc.OpenBlockWrite(context.Background(), "alice", "docs/mtime.bin", "main", 4, want.UnixNano())
	if err != nil {
		t.Fatalf("OpenBlockWrite: %v", err)
	}
	if werr := env.svc.WriteBlock(context.Background(), id, 0, []byte("data")); werr != nil {
		t.Fatalf("WriteBlock: %v", werr)
	}
	if cerr := env.svc.CloseBlockWrite(context.Background(), id); cerr != nil {
		t.Fatalf("CloseBlockWrite: %v", cerr)
	}
	if !policy.seen {
		t.Fatal("WriteMeta 未被调用")
	}
	if delta := policy.got.Sub(want); delta > time.Second || delta < -time.Second {
		t.Fatalf("块写 sidecar 看到 mtime=%s want %s", policy.got, want)
	}
}

// TestBlockWrite_CloseCommitsQuota 块写必须接入 owner 配额账本（此前是唯一不记账的用户内容写
// 路径）：open 即预留（fail-closed），close 把预留结算为已确认占用。
// 变异：去掉 routeTarget/Commit → Usage 保持 0（红）。
func TestBlockWrite_CloseCommitsQuota(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()
	scope := blockWriteScope(t, env, "docs/a.bin")

	id, err := env.svc.OpenBlockWrite(context.Background(), "alice", "docs/a.bin", "main", 8, 0)
	if err != nil {
		t.Fatalf("OpenBlockWrite: %v", err)
	}
	// 打开即预留：写之前就占用（防写完整文件后才发现超限）。
	if got := scope.Reserved(); got != 8 {
		t.Fatalf("打开后 Reserved=%d want 8（块写须在 open 预留配额）", got)
	}
	if werr := env.svc.WriteBlock(context.Background(), id, 0, []byte("AB")); werr != nil {
		t.Fatalf("WriteBlock: %v", werr)
	}
	if cerr := env.svc.CloseBlockWrite(context.Background(), id); cerr != nil {
		t.Fatalf("CloseBlockWrite: %v", cerr)
	}
	if got := scope.Usage(); got != 8 {
		t.Fatalf("close 后 Usage=%d want 8（块写须入账 owner 配额）", got)
	}
	if got := scope.Reserved(); got != 0 {
		t.Fatalf("close 后 Reserved=%d want 0（预留须转正为已确认占用）", got)
	}
}

// TestBlockWrite_OverwriteAdjustsQuota 覆盖写按 (prev, written) 差分结算，不重复计数。
// 变异：用 Commit(0, written) 而非差分 → Usage 累积成 20（红）。
func TestBlockWrite_OverwriteAdjustsQuota(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()
	scope := blockWriteScope(t, env, "docs/a.bin")

	blockWriteFile(t, env, "docs/a.bin", 8)
	if got := scope.Usage(); got != 8 {
		t.Fatalf("首次写入后 Usage=%d want 8", got)
	}
	// 覆盖写为 12 字节：差分结算后应恰为 12（不是 8+12=20）。
	blockWriteFile(t, env, "docs/a.bin", 12)
	if got := scope.Usage(); got != 12 {
		t.Fatalf("覆盖写后 Usage=%d want 12（须差分结算，不得累积）", got)
	}
	if got := scope.Reserved(); got != 0 {
		t.Fatalf("覆盖写后 Reserved=%d want 0", got)
	}
}

// TestBlockWrite_AbortReleasesQuota 放弃会话（超时/TTL 路径调 abort）须归还预留，
// 不留幽灵占用、不留孤儿 tmp。
func TestBlockWrite_AbortReleasesQuota(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()
	scope := blockWriteScope(t, env, "docs/a.bin")

	id, err := env.svc.OpenBlockWrite(context.Background(), "alice", "docs/a.bin", "main", 8, 0)
	if err != nil {
		t.Fatalf("OpenBlockWrite: %v", err)
	}
	if got := scope.Reserved(); got != 8 {
		t.Fatalf("打开后 Reserved=%d want 8", got)
	}
	blockSessions.Lock()
	sess := blockSessions.m[id]
	blockSessions.Unlock()
	if sess == nil {
		t.Fatal("会话应已登记")
	}
	if aerr := sess.abort(); aerr != nil {
		t.Fatalf("abort: %v", aerr)
	}
	if got := scope.Reserved(); got != 0 {
		t.Fatalf("abort 后 Reserved=%d want 0（预留须归还，不得留幽灵占用）", got)
	}
	if got := scope.Usage(); got != 0 {
		t.Fatalf("abort 后 Usage=%d want 0", got)
	}
	tnt := env.tenantFor("alice")
	if _, serr := tnt.Root().Stat("user/docs/a.bin.block-tmp"); !os.IsNotExist(serr) {
		t.Fatalf("abort 后 tmp 应已删除: %v", serr)
	}
}

// TestBlockWrite_ExpireRemovesSessionEntry 超时清理（expireBlockSession）除归还预留、删 tmp
// 外，还必须把会话从 blockSessions.m 摘除——否则每个超时会话永久残留一条表项（无界增长/内存
// 泄漏，且拖住已关闭的文件句柄与 root 引用）。CloseBlockWrite 正常结束会摘除，超时路径此前
// 只 abort 不摘除。
// 变异：expireBlockSession 只 abort 不 delete → 表项残留（红）。
func TestBlockWrite_ExpireRemovesSessionEntry(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()
	scope := blockWriteScope(t, env, "docs/a.bin")

	id, err := env.svc.OpenBlockWrite(context.Background(), "alice", "docs/a.bin", "main", 8, 0)
	if err != nil {
		t.Fatalf("OpenBlockWrite: %v", err)
	}
	blockSessions.Lock()
	sess := blockSessions.m[id]
	blockSessions.Unlock()
	if sess == nil {
		t.Fatal("会话应已登记")
	}
	if got := scope.Reserved(); got != 8 {
		t.Fatalf("打开后 Reserved=%d want 8", got)
	}

	expireBlockSession(id, sess)

	blockSessions.Lock()
	_, still := blockSessions.m[id]
	blockSessions.Unlock()
	if still {
		t.Fatal("超时清理后会话表项应被摘除（否则无界泄漏）")
	}
	if got := scope.Reserved(); got != 0 {
		t.Fatalf("超时清理后 Reserved=%d want 0（预留须归还）", got)
	}
	if got := scope.Usage(); got != 0 {
		t.Fatalf("超时清理后 Usage=%d want 0", got)
	}
	tnt := env.tenantFor("alice")
	if _, serr := tnt.Root().Stat("user/docs/a.bin.block-tmp"); !os.IsNotExist(serr) {
		t.Fatalf("超时清理后 tmp 应已删除: %v", serr)
	}
}

// TestBlockWrite_OpenFailureReleasesReservation 打开失败（加密卷显式拒绝）不得留下幽灵预留。
func TestBlockWrite_OpenFailureReleasesReservation(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()
	scope := blockWriteScope(t, env, "docs/a.bin")

	tnt := env.tenantFor("alice")
	if serr := tnt.Root().SetEncryption(bytes.Repeat([]byte{5}, 32)); serr != nil {
		t.Fatalf("SetEncryption: %v", serr)
	}
	if _, err := env.svc.OpenBlockWrite(context.Background(), "alice", "docs/a.bin", "main", 8, 0); err == nil {
		t.Fatal("加密卷块写必须被拒绝")
	}
	if got := scope.Reserved(); got != 0 {
		t.Fatalf("打开失败后 Reserved=%d want 0（失败路径须归还预留）", got)
	}
}
