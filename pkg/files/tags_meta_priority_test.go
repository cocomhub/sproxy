// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// tags_meta_priority_test.go 钉住「tags 读写/meta 优先」的三层回落（S2b）：
//  1. policy 支持 `MetaTagsUpdater` 且 meta 存在 ⇒ 走 `FileMeta.Tags`；
//  2. 否则（替身 / 只读卷 / 外部卷过渡期）⇒ 回落独立 `.tags` 文件；
//  3. **惰性迁移**：命中 `.tags` 而 meta 可用 ⇒ 搬进 meta 并删旧文件。

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// tagsMetaPolicy 支持 `MetaTagsUpdater`：Tags 存在内存（sidecar 存在性仍走真实读，
// 以保持"meta 缺失 ⇒ ErrMetaUnavailable"的生产语义）。
type tagsMetaPolicy struct {
	testMetaPolicy
	mu   sync.Mutex
	tags map[string][]string // mrel -> tags
}

var (
	_ FileMetaPolicy  = (*tagsMetaPolicy)(nil)
	_ MetaTagsUpdater = (*tagsMetaPolicy)(nil)
)

func newTagsMetaPolicy() *tagsMetaPolicy {
	return &tagsMetaPolicy{tags: map[string][]string{}}
}

// ReadMetaRaw 返回含 Tags 的真实 sidecar JSON（sidecar 不存在 ⇒ 原始错误）。
func (p *tagsMetaPolicy) ReadMetaRaw(ctx context.Context, root *storage.Root, mrel string) ([]byte, error) {
	if _, err := p.testMetaPolicy.ReadMetaRaw(ctx, root, mrel); err != nil {
		return nil, err
	}
	p.mu.Lock()
	tags := p.tags[mrel]
	p.mu.Unlock()
	// 必须构造**能通过 meta.Unmarshal 校验**的合法 meta（校验是 fail-closed：
	// Version/TotalSHA256/ChunkSize 缺一即拒），否则读路径会把合法数据当损坏。
	return meta.Marshal(&meta.FileMeta{
		Version:     1,
		Size:        0, // 零字节文件：无分块合法
		TotalSHA256: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
		ChunkSize:   64 << 10,
		Tags:        tags,
	})
}

// UpdateMetaTags 与生产同语义：meta 缺失 ⇒ ErrMetaUnavailable；否则覆盖 Tags。
func (p *tagsMetaPolicy) UpdateMetaTags(ctx context.Context, _ string, root *storage.Root, rel string, tags []string) error {
	mrel := meta.MetaPath(rel)
	if _, err := p.testMetaPolicy.ReadMetaRaw(ctx, root, mrel); err != nil {
		return ErrMetaUnavailable
	}
	p.mu.Lock()
	p.tags[mrel] = tags
	p.mu.Unlock()
	return nil
}

// TestTagsFor_PrefersMeta 支持能力 ⇒ 打标只写 meta，不产生独立 `.tags` 文件。
func TestTagsFor_PrefersMeta(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	pol := newTagsMetaPolicy()
	env.metaPolicy = pol // 创建 Service 前注入（enableWriteDefaults 内部会 rebuild）
	env.enableWriteDefaults()
	tnt := env.tenantFor("alice")

	body := []byte("meta-priority")
	env.upload(t, "alice", "m.txt", body, sha256Hex(body), 0)
	if err := env.svc.TagFiles("alice", []string{"m.txt"}, []string{"red"}); err != nil {
		t.Fatalf("TagFiles: %v", err)
	}

	// 写：**落点必须是 meta.Tags**（只断言"读回正确"会漏掉"实际写进了 .tags"的变异）。
	if tags := pol.tags[meta.MetaPath("user/m.txt")]; len(tags) != 1 || tags[0] != "red" {
		t.Fatalf("支持能力时应写入 meta.Tags, got %v", tags)
	}
	// 读：tagsFor 命中 meta。
	got := env.svc.tagsFor("alice", tnt, "m.txt")
	if len(got) != 1 || got[0] != "red" {
		t.Fatalf("tagsFor = %v, want [red]", got)
	}
	if _, err := tnt.Root().Stat(tagsStoreRel("m.txt")); !os.IsNotExist(err) {
		t.Fatalf("支持能力时不应产生独立 .tags 文件, stat err = %v", err)
	}
}

// TestTagsFor_FallsBackToFile 不支持能力 ⇒ 回落 `.tags`（现状路径，零回归）。
func TestTagsFor_FallsBackToFile(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t) // 默认 testMetaPolicy 不实现 MetaTagsUpdater
	env.enableWriteDefaults()
	tnt := env.tenantFor("alice")

	body := []byte("file-fallback")
	env.upload(t, "alice", "f.txt", body, sha256Hex(body), 0)
	if err := env.svc.TagFiles("alice", []string{"f.txt"}, []string{"blue"}); err != nil {
		t.Fatalf("TagFiles: %v", err)
	}
	if got := env.svc.tagsFor("alice", tnt, "f.txt"); len(got) != 1 || got[0] != "blue" {
		t.Fatalf("回落读 = %v, want [blue]", got)
	}
	if _, err := tnt.Root().Stat(tagsStoreRel("f.txt")); err != nil {
		t.Fatalf("回落路径应写独立 .tags 文件: %v", err)
	}
}

// TestTagsFor_MigratesLegacyFile 存量 `.tags` + meta 可用 ⇒ 首次读取即迁移（并删旧文件）。
func TestTagsFor_MigratesLegacyFile(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.fileMeta = true // 上传写 sidecar；testMetaPolicy 不支持 MetaTagsUpdater ⇒ 打标走 .tags
	env.enableWriteDefaults()
	tnt := env.tenantFor("alice")

	body := []byte("legacy-migrate")
	env.upload(t, "alice", "l.txt", body, sha256Hex(body), 0)
	// 先按**旧路径**落一个标签文件（模拟升级前打的标；此时 policy 还不支持 meta tags）。
	if err := env.svc.TagFiles("alice", []string{"l.txt"}, []string{"legacy"}); err != nil {
		t.Fatalf("TagFiles: %v", err)
	}
	if _, err := tnt.Root().Stat(tagsStoreRel("l.txt")); err != nil {
		t.Fatalf("前置：应有独立 .tags 文件: %v", err)
	}

	// 换成支持能力的 policy（模拟升级后的装配）⇒ 首次读触发迁移。
	pol := newTagsMetaPolicy()
	env.metaPolicy = pol
	env.rebuild()
	if got := env.svc.tagsFor("alice", tnt, "l.txt"); len(got) != 1 || got[0] != "legacy" {
		t.Fatalf("迁移读 = %v, want [legacy]", got)
	}
	// 迁移后：meta 有值、旧文件已删。
	if tags := pol.tags[meta.MetaPath("user/l.txt")]; len(tags) != 1 || tags[0] != "legacy" {
		t.Fatalf("迁移后 meta.Tags = %v, want [legacy]", tags)
	}
	if _, err := tnt.Root().Stat(tagsStoreRel("l.txt")); !os.IsNotExist(err) {
		t.Fatalf("迁移后旧 .tags 应删除, stat err = %v", err)
	}
	// 标签内容不含控制字符（防误判为损坏）。
	if strings.ContainsAny(pol.tags[meta.MetaPath("user/l.txt")][0], "\x00") {
		t.Fatal("迁移内容异常")
	}
}
