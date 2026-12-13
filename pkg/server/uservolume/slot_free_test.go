// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package uservolume

// slot_free_test.go 覆盖建卷前的**占用检查**（`CheckUserVolumeSlotFree` 此前 0%）。
//
// 三道闸门都在「装饰/装配之前」拦截，顺序与状态码都有讲究：
//  1. **重名** ⇒ 409。必须挡在 `cacheNoteVolume` / `WrapStorageVolume` 之前：否则一次失败的
//     重名尝试会把既有卷的装饰器换掉，回滚时又让核对看到「0 卷」而停掉**仍然存活**的卷 worker
//     （无重启路径 ⇒ unverified 永不收敛）。
//  2. **全局卷名占用** ⇒ 409。卷名空间是全局的（缓存登记按 name 维度），跨 owner 同名也不可注册。
//  3. **封装声明校验** ⇒ 400（防成环/越权封装）。失败时不落盘、不注册 Set。
//
// 注意判据顺序：先重名（409）再看全局占用（409）最后封装校验（400）——同一次请求若既重名
// 又是非法封装，应报 409（「已存在」比「参数错」更准确）。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// slotFixture 是占用检查的夹具（真实 Store + 真实卷集）。
type slotFixture struct {
	svc   *Service
	store *Store
	set   *registry.Set
}

// newSlotFixture 构造夹具：store 落在临时目录，卷集含默认本地卷 main。
func newSlotFixture(t *testing.T) *slotFixture {
	t.Helper()
	root := t.TempDir()
	store := New(root)
	// R60：NewSet 内部持有 storage.Root 等资源 ⇒ 必须登记关闭（否则 Windows 上
	// t.TempDir() 清理失败）。本夹具传 nil roots，但按门禁口径统一登记。
	set := registry.NewSet([]volume.Volume{{Name: "main", Type: volume.TypeLocal, RootDir: root}},
		nil, nil, nil, "main")
	t.Cleanup(func() { _ = set.Close() })
	svc := &Service{}
	svc.SetDeps(store, nil, func() *registry.Set { return set }, nil, nil, nil, nil, nil, nil)
	return &slotFixture{svc: svc, store: store, set: set}
}

// checkSlot 驱动占用检查并返回 (ok, 状态码, 回包)。
func (f *slotFixture) checkSlot(t *testing.T, owner string, req createUserVolumeRequest) (bool, int, map[string]string) {
	t.Helper()
	rec := httptest.NewRecorder()
	ok := f.svc.CheckUserVolumeSlotFree(rec, owner, req)
	var body map[string]string
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("回包必须可解析: %v（%s）", err, rec.Body.String())
		}
	}
	return ok, rec.Code, body
}

// TestCheckUserVolumeSlotFree_DuplicateNameIs409：重名 ⇒ 409（且不得进入装饰）。
func TestCheckUserVolumeSlotFree_DuplicateNameIs409(t *testing.T) {
	t.Parallel()
	f := newSlotFixture(t)
	if err := f.store.Create("alice", Volume{Name: "dup", Type: "s3"}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	ok, code, body := f.checkSlot(t, "alice", createUserVolumeRequest{Name: "dup", Type: "s3"})
	if ok {
		t.Fatal("重名必须被拒")
	}
	if code != http.StatusConflict {
		t.Fatalf("重名应 409，got %d（%v）", code, body)
	}
	if !strings.Contains(body["error"], "已存在") {
		t.Fatalf("文案应点明已存在，got %q", body["error"])
	}
}

// TestCheckUserVolumeSlotFree_GlobalNameTakenIs409：卷集合里已有同名卷（跨 owner）⇒ 409。
func TestCheckUserVolumeSlotFree_GlobalNameTakenIs409(t *testing.T) {
	t.Parallel()
	f := newSlotFixture(t)
	// main 是卷集里的全局卷名（不属于任何用户卷 store）。
	ok, code, body := f.checkSlot(t, "alice", createUserVolumeRequest{Name: "main", Type: "s3"})
	if ok {
		t.Fatal("全局卷名占用必须被拒")
	}
	if code != http.StatusConflict {
		t.Fatalf("全局占用应 409，got %d（%v）", code, body)
	}
	if !strings.Contains(body["error"], "已被占用") {
		t.Fatalf("文案应点明已被占用，got %q", body["error"])
	}
}

// TestCheckUserVolumeSlotFree_InvalidWrapperIs400：封装声明非法（target 指向不存在的卷）⇒ 400。
func TestCheckUserVolumeSlotFree_InvalidWrapperIs400(t *testing.T) {
	t.Parallel()
	f := newSlotFixture(t)
	// secretdata 是 wrapper 类型；target 指向不存在的卷 ⇒ 防环/存在性校验失败。
	ok, code, body := f.checkSlot(t, "alice", createUserVolumeRequest{
		Name:  "enc1",
		Type:  "secretdata",
		Extra: map[string]any{"target": "no-such-volume"},
	})
	if ok {
		t.Fatal("非法封装声明必须被拒")
	}
	if code != http.StatusBadRequest {
		t.Fatalf("封装校验失败应 400，got %d（%v）", code, body)
	}
}

// TestCheckUserVolumeSlotFree_PassesForFreshName：全新名字（普通外部卷）⇒ 通过且不写响应。
func TestCheckUserVolumeSlotFree_PassesForFreshName(t *testing.T) {
	t.Parallel()
	f := newSlotFixture(t)
	ok, code, body := f.checkSlot(t, "alice", createUserVolumeRequest{Name: "brand-new", Type: "s3"})
	if !ok {
		t.Fatalf("全新名字应通过，got %d（%v）", code, body)
	}
	if code != http.StatusOK || len(body) != 0 {
		t.Fatalf("通过时不得写响应，got %d（%v）", code, body)
	}
}

// TestCheckUserVolumeSlotFree_DuplicateBeatsInvalidWrapper：既重名又非法封装 ⇒ 报 409（先判重名）。
func TestCheckUserVolumeSlotFree_DuplicateBeatsInvalidWrapper(t *testing.T) {
	t.Parallel()
	f := newSlotFixture(t)
	if err := f.store.Create("alice", Volume{Name: "dup2", Type: "s3"}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	ok, code, _ := f.checkSlot(t, "alice", createUserVolumeRequest{
		Name:  "dup2",
		Type:  "secretdata",
		Extra: map[string]any{"target": "no-such-volume"},
	})
	if ok {
		t.Fatal("必须被拒")
	}
	if code != http.StatusConflict {
		t.Fatalf("重名应优先报 409（比 400 更准确），got %d", code)
	}
}
