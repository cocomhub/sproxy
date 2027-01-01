// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

// stagedpath_encrypted_edges_test.go 覆盖三组边界：
//   - stagedpath ctx 载体：空路径不入 ctx、往返、**WithoutStagedLocalPath 遮蔽**（安全边界：
//     处理层不得把调用方的 staged 路径当自己的产物，否则明文被写进密文位置）；
//   - StagingQuotaGateFS.Inner（0 覆盖）：透明暴露底层，使 Innermost 下探不被本层截断；
//   - EncryptedFS.OpenRead：底层打开失败透传 / 密文头畸形 ⇒ **关流并报错**（不得 panic 或漏关 fd）；
//   - PrefixFS.Stat 视图根：底层明确报 NotExist 时仍须**合成空目录**（首次 pull 的前提）。

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
)

// TestStagedLocalPathCtx 锁定 ctx 载体语义与「遮蔽」安全边界。
func TestStagedLocalPathCtx(t *testing.T) {
	t.Parallel()
	base := context.Background()
	if p, ok := StagedLocalPathFrom(base); ok || p != "" {
		t.Fatalf("未携带应 (\"\",false)，got (%q,%v)", p, ok)
	}
	// 空路径 ⇒ 不改动 ctx（返回原 ctx）。
	if ctx := WithStagedLocalPath(base, ""); ctx != base {
		t.Error("空路径不应入 ctx")
	}
	ctx := WithStagedLocalPath(base, "/tmp/staged-1")
	if p, ok := StagedLocalPathFrom(ctx); !ok || p != "/tmp/staged-1" {
		t.Fatalf("应读回路径，got (%q,%v)", p, ok)
	}
	// 遮蔽后不可见（StagedLocalPathFrom 必须 false）。
	if p, ok := StagedLocalPathFrom(WithoutStagedLocalPath(ctx)); ok || p != "" {
		t.Fatalf("遮蔽后应不可见，got (%q,%v)", p, ok)
	}
	// 未携带时 Without 返回原 ctx（不无谓分配）。
	if got := WithoutStagedLocalPath(base); got != base {
		t.Error("未携带 staged 路径时 Without 应返回原 ctx")
	}
}

// TestStagingQuotaGate_InnerExposesUnderlying 锁定 Inner 透明暴露（此前 0 覆盖）：
// 否则 Innermost 下探会被本层截断 ⇒ 能力探测/配额注入判定错。
func TestStagingQuotaGate_InnerExposesUnderlying(t *testing.T) {
	t.Parallel()
	inner := NewLocalFS(t.TempDir(), nil)
	g := WrapStagingQuota(inner, nil)
	if g.Inner() != inner {
		t.Fatal("Inner 应返回被包装的 FS")
	}
	if got := Innermost(g); got != inner {
		t.Fatalf("Innermost 应下探到内层，got %T", got)
	}
}

// brokenEncFS 的 OpenRead 返回一段畸形密文（用于验证解密头解析失败时关流并报错）。
type brokenEncFS struct {
	bareCapsFS
	openErr   error
	payload   string
	closedCnt *int
}

func (f *brokenEncFS) OpenRead(context.Context, string) (io.ReadCloser, error) {
	if f.openErr != nil {
		return nil, f.openErr
	}
	return &countCloser{r: strings.NewReader(f.payload), n: f.closedCnt}, nil
}

// countCloser 关闭时计数（验证失败路径真的关了底层流）。
type countCloser struct {
	r io.Reader
	n *int
}

func (c *countCloser) Read(p []byte) (int, error) { return c.r.Read(p) }
func (c *countCloser) Close() error {
	if c.n != nil {
		*c.n++
	}
	return nil
}

// TestEncryptedFS_OpenRead_ErrorBranches 锁定解密读的两条失败路径：
// 底层打不开 ⇒ 原样透传；密文头畸形 ⇒ 返回错误且**关闭底层流**（不漏 fd）。
func TestEncryptedFS_OpenRead_ErrorBranches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	key := []byte("0123456789abcdef0123456789abcdef")

	// ① 底层打开失败 ⇒ 透传错误。
	fEnc := NewEncryptedFS(&brokenEncFS{openErr: errors.New("open boom")}, key)
	if _, err := fEnc.OpenRead(ctx, "a.bin"); err == nil {
		t.Fatal("底层打开失败应透传错误")
	}

	// ② 密文头畸形（非本格式的短字节）⇒ 报错且关闭底层流。
	closed := 0
	bad := &brokenEncFS{payload: "not-a-cipher-header", closedCnt: &closed}
	fEnc2 := NewEncryptedFS(bad, key)
	if _, err := fEnc2.OpenRead(ctx, "a.bin"); err == nil {
		t.Fatal("畸形密文头应报错")
	}
	if closed != 1 {
		t.Fatalf("失败路径必须关闭底层流（否则漏 fd），closed=%d", closed)
	}
}

// TestPrefixFS_Stat_ViewRootSynthesizesOnNotExist 锁定视图根的「合成空目录」契约：
// 底层明确报 NotExist（或返回 nil）时，`Stat("")` 仍须返回目录条目 —— 首次 pull 的源根
// 可能尚未创建，不合成会让同步直接报「源路径不存在」。
func TestPrefixFS_Stat_ViewRootSynthesizesOnNotExist(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// 底层 Stat("") 返回 (nil, os.ErrNotExist)。
	notExist := &statNotExistFS{}
	e, err := NewPrefixFS(notExist, "alice/user/").Stat(ctx, "")
	if err != nil || e == nil || !e.IsDir || e.Path != "" {
		t.Fatalf("视图根缺失应合成空目录: %+v / %v", e, err)
	}

	// 非根路径的 NotExist 不得被合成（必须把错误透传）。
	if e2, err2 := NewPrefixFS(notExist, "alice/user/").Stat(ctx, "docs"); err2 == nil || e2 != nil {
		t.Fatalf("非根路径缺失应透传错误: %+v / %v", e2, err2)
	}
}

// statNotExistFS 的 Stat 恒返回 NotExist。
type statNotExistFS struct{ bareCapsFS }

func (statNotExistFS) Stat(context.Context, string) (*Entry, error) { return nil, os.ErrNotExist }
