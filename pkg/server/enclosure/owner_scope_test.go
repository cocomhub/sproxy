// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package enclosure

// owner_scope_test.go 锁定用户维度卷命名空间下的封装声明作用域：不同 owner 可以拥有同名
// 封装卷（如都叫 enc1），运行期装配/校验/拆除必须按 owner 作用域解析声明，不能按卷名
// 误取另一 owner 的声明（否则后端挂到他人路径、重启恢复错路径、删卷误擦他人区间）。

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	volenclosure "github.com/cocomhub/sproxy/pkg/volume/enclosure"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

const ownerScopeWrapperName = "owner-scope-test-wrapper"

type ownerScopeWrapper struct{}

func (ownerScopeWrapper) Name() string { return ownerScopeWrapperName }

func (ownerScopeWrapper) Build(_ context.Context, _ volume.Volume, src syncpkg.FS, _ map[string]any) (registry.ExternalBackend, error) {
	return &ownerScopeBackend{fs: src}, nil
}

type ownerScopeBackend struct{ fs syncpkg.FS }

func (b *ownerScopeBackend) FS() syncpkg.FS { return b.fs }
func (b *ownerScopeBackend) Close() error   { return nil }

var ownerScopeWrapperOnce sync.Once

func registerOwnerScopeWrapper() {
	ownerScopeWrapperOnce.Do(func() {
		volenclosure.RegisterWrapper(ownerScopeWrapper{})
	})
}

func ownerScopeVolume(owner, name, source string) volume.Volume {
	return volume.Volume{
		Name:  name,
		Owner: owner,
		Type:  ownerScopeWrapperName,
		Extra: map[string]any{"source": source},
	}
}

func writeThroughBackend(t *testing.T, fsys syncpkg.FS, owner, name, data string) {
	t.Helper()
	if err := fsys.WriteFile(context.Background(), storage.LogicalKey{Owner: owner, Rel: name}, name, strings.NewReader(data), int64(len(data)), 0); err != nil {
		t.Fatalf("WriteFile(%s): %v", name, err)
	}
}

func assertFileExists(t *testing.T, path string, want bool) {
	t.Helper()
	_, err := os.Stat(path)
	if want && err != nil {
		t.Fatalf("期望文件存在 %s: %v", path, err)
	}
	if !want && err == nil {
		t.Fatalf("期望文件不存在 %s", path)
	}
}

// TestAttachEnclosureVolume_CrossOwnerSameNameUsesOwnDeclaration：alice 与 bob 各自拥有同名
// 封装卷 enc1、分别指向 main:alice-enc1 / main:bob-enc1。后建者必须按自己的 owner 作用域
// 解析到自己的路径，且两份后端写入各自物理目录；两处区间都被封印。
func TestAttachEnclosureVolume_CrossOwnerSameNameUsesOwnDeclaration(t *testing.T) {
	t.Parallel()
	registerOwnerScopeWrapper()
	dir := t.TempDir()
	set := encTestSet(t, dir)
	va := ownerScopeVolume("alice", "enc1", "main:alice-enc1")
	vb := ownerScopeVolume("bob", "enc1", "main:bob-enc1")

	if err := AttachEnclosureVolume(context.Background(), set, encLogger(), dir, va); err != nil {
		t.Fatalf("attach alice/enc1: %v", err)
	}
	d, _, err := ValidateEnclosureDecl(set, vb)
	if err != nil {
		t.Fatalf("ValidateEnclosureDecl(bob/enc1): %v", err)
	}
	if d.Path != "bob-enc1" {
		t.Fatalf("bob/enc1 声明路径 = %q, want %q（不得误取 alice 同名卷声明）", d.Path, "bob-enc1")
	}
	if err := AttachEnclosureVolume(context.Background(), set, encLogger(), dir, vb); err != nil {
		t.Fatalf("attach bob/enc1: %v", err)
	}

	bea := set.ExternalFor("alice", "enc1")
	beb := set.ExternalFor("bob", "enc1")
	if bea == nil || beb == nil {
		t.Fatalf("同名封装卷必须各自装配：alice=%v bob=%v", bea, beb)
	}
	writeThroughBackend(t, bea.FS(), "alice", "a.txt", "alice-data")
	writeThroughBackend(t, beb.FS(), "bob", "b.txt", "bob-data")

	assertFileExists(t, filepath.Join(dir, "alice-enc1", "a.txt"), true)
	assertFileExists(t, filepath.Join(dir, "bob-enc1", "b.txt"), true)
	assertFileExists(t, filepath.Join(dir, "alice-enc1", "b.txt"), false)

	root := set.Root("main")
	if root.SealAt("alice-enc1/a.txt") == nil {
		t.Fatal("alice/enc1 区间应被封印")
	}
	if root.SealAt("bob-enc1/b.txt") == nil {
		t.Fatal("bob/enc1 区间应被封印（装配 bob 不得清掉/覆盖 alice 后的聚合规则）")
	}
}

// TestValidateEnclosureDecl_CrossOwnerSameNameOverlapRejected：不同 owner 的同名封装卷若
// 指向同一物理区间，必须按物理足迹重叠拒绝（不能被同名不同 owner 绕过）。
func TestValidateEnclosureDecl_CrossOwnerSameNameOverlapRejected(t *testing.T) {
	t.Parallel()
	registerOwnerScopeWrapper()
	dir := t.TempDir()
	set := encTestSet(t, dir)
	va := ownerScopeVolume("alice", "enc1", "main:alice-enc1")
	if err := set.AddExternalVolume(va, &ownerScopeBackend{fs: syncpkg.NewLocalFS(dir, nil)}); err != nil {
		t.Fatalf("AddExternalVolume(alice/enc1): %v", err)
	}
	vb := ownerScopeVolume("bob", "enc1", "main:alice-enc1")
	_, _, err := ValidateEnclosureDecl(set, vb)
	if err == nil {
		t.Fatal("跨 owner 同名封装卷指向同一物理区间必须拒绝")
	}
	if !errors.Is(err, volenclosure.ErrFootprintOverlap) {
		t.Fatalf("错误应包装 ErrFootprintOverlap，got %v", err)
	}
	// 不得向客户端泄露另一 owner 标识/卷名/存在性。
	for _, leak := range []string{"alice", "bob", "ak-"} {
		if strings.Contains(err.Error(), leak) {
			t.Fatalf("跨 owner 冲突错误不得泄露 %q：%v", leak, err)
		}
	}
}

// TestDetachEnclosureVolume_CrossOwnerSameNameOnlyErasesOwnRegion：拆除 alice/enc1 时，集合里
// 仍有 bob 的同名 enc1；只能擦除 alice 自己的区间，bob 区间必须原样保留且继续被封印。
func TestDetachEnclosureVolume_CrossOwnerSameNameOnlyErasesOwnRegion(t *testing.T) {
	t.Parallel()
	registerOwnerScopeWrapper()
	dir := t.TempDir()
	set := encTestSet(t, dir)
	if err := os.MkdirAll(filepath.Join(dir, "alice-enc1"), 0o755); err != nil {
		t.Fatalf("mkdir alice: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "bob-enc1"), 0o755); err != nil {
		t.Fatalf("mkdir bob: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "alice-enc1", "evict.txt"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write alice: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bob-enc1", "keep.txt"), []byte("keep"), 0o644); err != nil {
		t.Fatalf("write bob: %v", err)
	}

	vb := ownerScopeVolume("bob", "enc1", "main:bob-enc1")
	if err := set.AddExternalVolume(vb, &ownerScopeBackend{fs: syncpkg.NewLocalFS(dir, nil)}); err != nil {
		t.Fatalf("AddExternalVolume(bob/enc1): %v", err)
	}
	va := ownerScopeVolume("alice", "enc1", "main:alice-enc1")

	DetachEnclosureVolume(set, encLogger(), va)

	assertFileExists(t, filepath.Join(dir, "alice-enc1"), false)
	assertFileExists(t, filepath.Join(dir, "bob-enc1", "keep.txt"), true)
	if got, ok := set.ByNameFor("bob", "enc1"); !ok || got.Name != "enc1" {
		t.Fatalf("拆除 alice/enc1 不得摘除 bob/enc1 元数据：%+v ok=%v", got, ok)
	}
}
