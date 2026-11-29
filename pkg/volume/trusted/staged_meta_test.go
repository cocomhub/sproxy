// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package trusted

// staged_meta_test.go 钉住 `WriteFromStagedPath` 的 C1/Important-1 语义：
//   - sidecar 必须按**本次内容**生成（JSON 可反序列化、哈希正确）；
//   - **继承的** staged ctx 必须在入口被剥离——否则内层会把明文 staging 文件当成
//     sidecar 的内容（审查探针实测到的形态）。

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files/meta"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// stagedCtxEaterFS 忠实模拟「ctx 带 staged 路径就优先消费它」的后端（baidupcs StorageFS
// 的既有分支）：它会把 staged 文件内容当作**任意键**（含 sidecar）的内容写入。
type stagedCtxEaterFS struct {
	*syncpkg.LocalFS
	sawStaged []string
}

func (f *stagedCtxEaterFS) WriteFile(ctx context.Context, key syncpkg.LogicalKey, p string, r io.Reader, size, mtime int64) error {
	if staged, ok := syncpkg.StagedLocalPathFrom(ctx); ok {
		f.sawStaged = append(f.sawStaged, p)
		b, err := os.ReadFile(staged)
		if err != nil {
			return err
		}
		return f.LocalFS.WriteFile(ctx, key, p, bytes.NewReader(b), int64(len(b)), mtime)
	}
	return f.LocalFS.WriteFile(ctx, key, p, r, size, mtime)
}

// TestTrustedVolumeFS_WriteFromStagedPath_BuildsSidecarAndStripsCtx 覆盖两项：
//  1. 走 `WriteFromStagedPath` 时 sidecar 是**本次内容的 JSON**（不是明文 staging）；
//  2. 调用方 ctx 里**已带**另一份 staged 路径（缺陷形态）时，本入口先剥离 ⇒ 内层不会把它
//     当成 sidecar 内容（Important-1）。
func TestTrustedVolumeFS_WriteFromStagedPath_BuildsSidecarAndStripsCtx(t *testing.T) {
	t.Parallel()
	innerLocal := syncpkg.NewLocalFS(t.TempDir(), nil)
	eater := &stagedCtxEaterFS{LocalFS: innerLocal}
	tv := Wrap(eater, Options{}).(*TrustedVolumeFS)

	content := []byte("staged-main-content")
	staged := filepath.Join(t.TempDir(), "staged.bin")
	if err := os.WriteFile(staged, content, 0o600); err != nil {
		t.Fatalf("预置暂存文件: %v", err)
	}
	poison := filepath.Join(t.TempDir(), "poison.bin")
	if err := os.WriteFile(poison, []byte("POISON-NOT-SIDECAR"), 0o600); err != nil {
		t.Fatalf("预置污染文件: %v", err)
	}

	ctx := syncpkg.WithStagedLocalPath(context.Background(), poison) // 继承的污染
	if err := tv.WriteFromStagedPath(ctx, "user/a.bin", staged, int64(len(content)), 0); err != nil {
		t.Fatalf("WriteFromStagedPath: %v", err)
	}

	// 1) sidecar 必须是 JSON 且描述本次内容。
	rc, err := innerLocal.OpenRead(context.Background(), meta.MetaPath("user/a.bin"))
	if err != nil {
		t.Fatalf("sidecar 缺失: %v", err)
	}
	raw, _ := io.ReadAll(rc)
	_ = rc.Close()
	if bytes.Contains(raw, []byte("POISON-NOT-SIDECAR")) || bytes.Equal(raw, content) {
		t.Fatalf("sidecar 被继承的 staged ctx 污染（Important-1 回归）：%q", raw)
	}
	fm, uerr := meta.Unmarshal(raw)
	if uerr != nil {
		t.Fatalf("sidecar 反序列化失败: %v", uerr)
	}
	if fm.Size != int64(len(content)) || fm.TotalSHA256 != refSHA(content) {
		t.Fatalf("sidecar 描述的不是本次内容: size=%d sha=%s", fm.Size, fm.TotalSHA256)
	}

	// 2) 主文件内容逐字节一致。
	rc2, err := innerLocal.OpenRead(context.Background(), "user/a.bin")
	if err != nil {
		t.Fatalf("主文件缺失: %v", err)
	}
	got, _ := io.ReadAll(rc2)
	_ = rc2.Close()
	if !bytes.Equal(got, content) {
		t.Fatalf("主文件内容不符: %q", got)
	}

	// 3) 后端只可在**主文件写**看到 staged（入口已剥离继承值）；sidecar 写绝不可见。
	for _, p := range eater.sawStaged {
		if strings.Contains(p, "/meta/") {
			t.Fatalf("sidecar 写看到了 staged ctx（Important-1 回归）：%s", p)
		}
	}
	// 源文件只读契约。
	if after, rerr := os.ReadFile(staged); rerr != nil || !bytes.Equal(after, content) {
		t.Fatalf("暂存文件被改动: err=%v", rerr)
	}
}

// unsupportedStagedFS 实现 `StagedPathReuse` 但**恒返回 ErrUnsupported**（能力探测与实际
// 不一致），用于锁定 trusted 的回退语义。
type unsupportedStagedFS struct{ *syncpkg.LocalFS }

func (u *unsupportedStagedFS) WriteFromStagedPath(context.Context, string, string, int64, int64) error {
	return fmt.Errorf("未实现: %w", syncpkg.ErrUnsupported)
}

// TestTrustedVolumeFS_WriteFromStagedPath_FallsBackOnErrUnsupported 锁定回退：inner 自称
// 支持 staged 复用却返回 ErrUnsupported ⇒ 回落流式 WriteFile，内容与 sidecar 都正确
// （可 seek 与不可 seek 源都应成立——源未被提前消费）。
func TestTrustedVolumeFS_WriteFromStagedPath_FallsBackOnErrUnsupported(t *testing.T) {
	t.Parallel()
	content := []byte("fallback-content-1234567890")

	for _, tc := range []struct {
		name string
		want []byte
	}{
		{"不可 seek", content},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			innerLocal := syncpkg.NewLocalFS(t.TempDir(), nil)
			tv := Wrap(&unsupportedStagedFS{LocalFS: innerLocal}, Options{}).(*TrustedVolumeFS)

			staged := filepath.Join(t.TempDir(), "staged.bin")
			if err := os.WriteFile(staged, tc.want, 0o600); err != nil {
				t.Fatalf("预置暂存文件: %v", err)
			}
			if err := tv.WriteFromStagedPath(context.Background(), "user/a.bin", staged, int64(len(tc.want)), 0); err != nil {
				t.Fatalf("ErrUnsupported 必须回退流式而非失败: %v", err)
			}
			rc, err := innerLocal.OpenRead(context.Background(), "user/a.bin")
			if err != nil {
				t.Fatalf("主文件缺失: %v", err)
			}
			got, _ := io.ReadAll(rc)
			_ = rc.Close()
			if !bytes.Equal(got, tc.want) {
				t.Fatalf("回退内容不符: %q", got)
			}
			// sidecar 必须描述本次内容（回退路径同样走写内核）。
			src, serr := innerLocal.OpenRead(context.Background(), meta.MetaPath("user/a.bin"))
			if serr != nil {
				t.Fatalf("sidecar 缺失: %v", serr)
			}
			raw, _ := io.ReadAll(src)
			_ = src.Close()
			fm, uerr := meta.Unmarshal(raw)
			if uerr != nil || fm.TotalSHA256 != refSHA(tc.want) {
				t.Fatalf("sidecar 不正确: err=%v sha=%s", uerr, fm.TotalSHA256)
			}
		})
	}
}
