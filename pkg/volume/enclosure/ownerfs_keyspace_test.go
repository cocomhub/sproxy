// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package enclosure

// ownerfs_keyspace_test.go 钉住「携带 key 的可选能力必须做键空间映射」（2026-12-02）。
//
// 与 `pkg/sync/prefixfs.go` 同型缺陷：ownerFS 的 OpenRead 走 `o.key()`（加
// `<owner>/<bucket>/<sub>/`），但 VerifyMany / RapidRefresh 裸透传 ⇒ 底层按缺映射的 key
// 查 ⇒ 全部 not found ⇒ 上层读成「对象不可见」⇒ 只退避不计失败 ⇒ pending_verify 永不收敛
// （用户卷形态；生产前者已修，这里补齐同一缺陷面）。

import (
	"context"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

type recBatchFS struct {
	syncpkg.FS
	keys    []string
	refresh []string
}

func (f *recBatchFS) VerifyMany(_ context.Context, items []syncpkg.VerifyItem) []syncpkg.VerifyResult {
	out := make([]syncpkg.VerifyResult, len(items))
	for i, it := range items {
		f.keys = append(f.keys, it.Key)
		out[i] = syncpkg.VerifyResult{Item: it, State: syncpkg.VerifyOK}
	}
	return out
}

func (f *recBatchFS) RapidRefresh(_ context.Context, item syncpkg.VerifyItem) (bool, error) {
	f.refresh = append(f.refresh, item.Key)
	return true, nil
}

// TestOwnerFS_VerifyManyMapsKeyspace 用户键必须映射为源卷键，结果 `Item.Key` 必须还原。
func TestOwnerFS_VerifyManyMapsKeyspace(t *testing.T) {
	t.Parallel()
	inner := &recBatchFS{}
	o := &ownerFS{FS: inner, owner: "alice", vol: "v", sub: "s"}
	got := o.VerifyMany(context.Background(), []syncpkg.VerifyItem{
		{Key: "alice/user/a.bin"}, {Key: "alice/user/b.bin"},
	})
	if len(inner.keys) != 2 {
		t.Fatalf("底层应收到 2 项，实际 %d", len(inner.keys))
	}
	// sub 非空 ⇒ 映射会插入 sub 段（这才是能检出「裸透传」的强断言）。
	if inner.keys[0] != "alice/user/s/a.bin" || inner.keys[1] != "alice/user/s/b.bin" {
		t.Fatalf("底层 key 必须含 sub 映射（未修必红：裸透传 ⇒ 查 alice/user/a.bin 不存在）：%v", inner.keys)
	}
	// 结果里的 Item.Key 必须还原为调用方键（否则调用方按 index 关联会错位）。
	if got[0].Item.Key != "alice/user/a.bin" || got[1].Item.Key != "alice/user/b.bin" {
		t.Fatalf("Item.Key 必须还原为调用方键：%+v", got)
	}
}

// TestOwnerFS_VerifyManyRejectsBadKeyPerItem 键不可映射（owner 不符）⇒ 该项 Invisible+Reason，
// **不**静默成功、**不**伪造 mismatch；其余合法项照常校验（fail-closed 但不连坐）。
func TestOwnerFS_VerifyManyRejectsBadKeyPerItem(t *testing.T) {
	t.Parallel()
	inner := &recBatchFS{}
	o := &ownerFS{FS: inner, owner: "alice", vol: "v", sub: "s"}
	got := o.VerifyMany(context.Background(), []syncpkg.VerifyItem{
		{Key: "bob/user/x.bin"}, {Key: "alice/user/ok.bin"},
	})
	if len(got) != 2 {
		t.Fatalf("长度应保持 2，实际 %d", len(got))
	}
	if got[0].State != syncpkg.VerifyInvisible || got[0].Reason == "" {
		t.Fatalf("越权键应判 Invisible 且带原因，实际 %+v", got[0])
	}
	if got[0].Item.Key != "bob/user/x.bin" {
		t.Fatalf("越权项 key 必须原样返回给调用方：%q", got[0].Item.Key)
	}
	if got[1].State != syncpkg.VerifyOK || got[1].Item.Key != "alice/user/ok.bin" {
		t.Fatalf("合法项应正常校验并还原 key：%+v", got[1])
	}
	if len(inner.keys) != 1 {
		t.Fatalf("只应把合法项下探，实际 %v", inner.keys)
	}
}

// TestOwnerFS_RapidRefreshMapsKeyspace 秒传刷新同样必须映射。
func TestOwnerFS_RapidRefreshMapsKeyspace(t *testing.T) {
	t.Parallel()
	inner := &recBatchFS{}
	o := &ownerFS{FS: inner, owner: "alice", vol: "v", sub: "s"}
	hit, err := o.RapidRefresh(context.Background(), syncpkg.VerifyItem{Key: "alice/user/a.bin"})
	if err != nil || !hit {
		t.Fatalf("应透传结果：%v/%v", hit, err)
	}
	if len(inner.refresh) != 1 || inner.refresh[0] != "alice/user/s/a.bin" {
		t.Fatalf("底层 key 必须含 sub 映射：%v", inner.refresh)
	}
}

// TestOwnerFS_RapidRefreshRejectsBadKey 越权键 ⇒ 返回错误（不得打到别人区域）。
func TestOwnerFS_RapidRefreshRejectsBadKey(t *testing.T) {
	t.Parallel()
	inner := &recBatchFS{}
	o := &ownerFS{FS: inner, owner: "alice", vol: "v"}
	if _, err := o.RapidRefresh(context.Background(), syncpkg.VerifyItem{Key: "bob/user/a.bin"}); err == nil {
		t.Fatal("越权键应报错（fail-closed）")
	}
	if len(inner.refresh) != 0 {
		t.Fatalf("越权键不得下探，实际 %v", inner.refresh)
	}
}
