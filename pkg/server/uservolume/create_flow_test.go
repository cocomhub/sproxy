// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package uservolume

// create_flow_test.go 覆盖**建卷主流程**（`HandleCreate` / `CreatePlainUserVolume` 此前 0%）。
//
// 这条链路是「用户自建卷」的唯一入口，成功与失败的副作用都必须精确：
//   - 成功：store 落盘（运行时事实源）+ Set 登记（可被请求路由到）+ 审计留痕；
//   - **类型守卫**：`local` 与空串**不得**经 API 创建（否则调用方可指定任意 RootDir ⇒
//     路径/权限面），未注册类型 ⇒ 400；
//   - **重名**：store 拒绝 ⇒ 409，且**不得**把既有同名卷的缓存事实/装饰器换掉（回滚按
//     全局 name 键空间快照恢复，而不是按 owner 猜）；
//   - 失败一律**不落盘**（store 无记录、Set 无登记）。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/authn"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// createFlowType 是本文件自有的后端类型（每用例唯一名，避免一次性注册串味）。
const createFlowTypePrefix = "uservol-create-flow-"

// createFlowBackend 是最小 ExternalBackend（FS 用内存 LocalFS 视图，够 NewBackend 分派）。
type createFlowBackend struct{ fs syncpkg.FS }

func (b createFlowBackend) FS() syncpkg.FS { return b.fs }
func (createFlowBackend) Close() error     { return nil }

// registerCreateFlowType 注册一个可创建的后端类型（每用例唯一名 + 清理）。
func registerCreateFlowType(t *testing.T) string {
	t.Helper()
	typ := createFlowTypePrefix + strings.NewReplacer("/", "-", "_", "-", " ", "-").Replace(t.Name())
	registry.RegisterBackend(typ, func(context.Context, volume.Volume) (registry.ExternalBackend, error) {
		return createFlowBackend{fs: syncpkg.NewLocalFS(t.TempDir(), nil)}, nil
	})
	t.Cleanup(func() { registry.UnregisterBackendForTest(typ) })
	return typ
}

// createFixture 构造建卷夹具（真实 Store + 真实卷集 + 该用例的后端类型）。
type createFixture struct {
	svc *Service
	typ string
	set *registry.Set
}

// newCreateFixture 构造夹具。
func newCreateFixture(t *testing.T) *createFixture {
	t.Helper()
	root := t.TempDir()
	store := New(root)
	set := registry.NewSet([]volume.Volume{{Name: "main", Type: volume.TypeLocal, RootDir: root}},
		nil, nil, nil, "main")
	t.Cleanup(func() { _ = set.Close() })
	svc := &Service{}
	svc.SetDeps(store, nil, func() *registry.Set { return set }, nil, nil, nil, nil, nil, nil)
	return &createFixture{svc: svc, typ: registerCreateFlowType(t), set: set}
}

// post 发一次建卷请求并解析回包。
func (f *createFixture) post(t *testing.T, owner, body string) (int, map[string]any) {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/api/volumes/user", strings.NewReader(body))
	r = r.WithContext(authn.WithActor(r.Context(), owner))
	rec := httptest.NewRecorder()
	f.svc.HandleCreate(rec, r)
	out := map[string]any{}
	if rec.Body.Len() > 0 {
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
	}
	return rec.Code, out
}

// TestHandleCreate_PlainVolumeSucceeds：普通外部卷建卷成功 ⇒ 200 + store 落盘 + Set 登记。
func TestHandleCreate_PlainVolumeSucceeds(t *testing.T) {
	t.Parallel()
	f := newCreateFixture(t)
	body := `{"name":"v1","type":"` + f.typ + `","capacity":1024}`
	code, out := f.post(t, "alice", body)
	if code != http.StatusOK {
		t.Fatalf("建卷应 200，got %d（%v）", code, out)
	}
	if out["success"] != true {
		t.Fatalf("回包应 success=true，got %v", out)
	}
	// store 落盘（运行时唯一事实源）。
	got, err := f.svc.userVolumes.Get("alice", "v1")
	if err != nil || got == nil {
		t.Fatalf("store 应已落盘: %v / %v", got, err)
	}
	if got.Owner != "alice" {
		t.Fatalf("Owner 必须写入（键空间稳定性），got %q", got.Owner)
	}
	if got.Capacity != 1024 {
		t.Fatalf("生效上限应落盘（否则重启会抹掉），got %d", got.Capacity)
	}
	// owner-only ACL：非 owner 不得访问。
	if got.ACL.Mode != volume.ModeAllow {
		t.Fatalf("新卷 ACL 必须 Mode=allow，got %v", got.ACL.Mode)
	}
	// 用卷级 Authorize（ACL 是卷的字段，判定在 Volume 上）。
	asVol := volume.Volume{Name: got.Name, ACL: got.ACL}
	if !asVol.Authorize("alice") {
		t.Fatal("owner 本人必须可访问")
	}
	if asVol.Authorize("bob") {
		t.Fatal("非 owner 必须被拒（owner-only ACL）")
	}
	// Set 登记：卷可被路由到。
	if _, ok := f.set.ByName("v1"); !ok {
		t.Fatal("建卷后必须登记进卷集合")
	}
}

// TestHandleCreate_RejectsLocalAndUnregisteredType：`local` 与未注册类型 ⇒ 400（不落盘）。
func TestHandleCreate_RejectsLocalAndUnregisteredType(t *testing.T) {
	t.Parallel()
	f := newCreateFixture(t)
	for _, typ := range []string{"local", "", "no-such-type"} {
		body := `{"name":"bad","type":"` + typ + `"}`
		code, out := f.post(t, "alice", body)
		if code != http.StatusBadRequest {
			t.Fatalf("type=%q 应 400，got %d（%v）", typ, code, out)
		}
		if got, _ := f.svc.userVolumes.Get("alice", "bad"); got != nil {
			t.Fatalf("type=%q 失败时不得落盘", typ)
		}
		if _, ok := f.set.ByName("bad"); ok {
			t.Fatalf("type=%q 失败时不得登记进卷集合", typ)
		}
	}
}

// TestHandleCreate_DuplicateNameIs409：重名 ⇒ 409，且既有卷不受影响。
func TestHandleCreate_DuplicateNameIs409(t *testing.T) {
	t.Parallel()
	f := newCreateFixture(t)
	body := `{"name":"dup","type":"` + f.typ + `"}`
	if code, out := f.post(t, "alice", body); code != http.StatusOK {
		t.Fatalf("首次建卷应 200，got %d（%v）", code, out)
	}
	code, out := f.post(t, "alice", body)
	if code != http.StatusConflict {
		t.Fatalf("重名应 409，got %d（%v）", code, out)
	}
	// 既有卷仍在（回滚不得删掉别人的卷）。
	if got, _ := f.svc.userVolumes.Get("alice", "dup"); got == nil {
		t.Fatal("重名失败不得删除既有卷")
	}
	if _, ok := f.set.ByName("dup"); !ok {
		t.Fatal("重名失败不得把既有卷从集合摘掉")
	}
}

// TestHandleCreate_InvalidBodyIs400：非法 JSON / 缺字段 ⇒ 400。
func TestHandleCreate_InvalidBodyIs400(t *testing.T) {
	t.Parallel()
	f := newCreateFixture(t)
	for _, body := range []string{`{bad`, `{}`, `{"name":"x"}`} {
		code, _ := f.post(t, "alice", body)
		if code != http.StatusBadRequest {
			t.Fatalf("body=%q 应 400，got %d", body, code)
		}
	}
}

// TestHandleCreate_SameNameAcrossOwnersIsolated 锁用户维度卷命名空间：不同 owner 可各自
// 创建同名用户卷、互不可见；删除只影响本人。
func TestHandleCreate_SameNameAcrossOwnersIsolated(t *testing.T) {
	t.Parallel()
	f := newCreateFixture(t)
	body := `{"name":"shared","type":"` + f.typ + `"}`
	if code, out := f.post(t, "alice", body); code != http.StatusOK {
		t.Fatalf("alice 建 shared 应 200，got %d（%v）", code, out)
	}
	if code, out := f.post(t, "bob", body); code != http.StatusOK {
		t.Fatalf("bob 建同名 shared 应 200（跨 owner 允许），got %d（%v）", code, out)
	}
	if _, ok := f.set.ByName("shared"); ok {
		t.Fatal("跨 owner 同名卷存在时，非 owner 按名查询必须歧义 fail-closed")
	}
	va, ok := f.set.ByNameFor("alice", "shared")
	if !ok || va.Owner != "alice" {
		t.Fatalf("ByNameFor(alice,shared) = %+v ok=%v", va, ok)
	}
	vb, ok := f.set.ByNameFor("bob", "shared")
	if !ok || vb.Owner != "bob" {
		t.Fatalf("ByNameFor(bob,shared) = %+v ok=%v", vb, ok)
	}
	if f.set.ExternalFor("alice", "shared") == f.set.ExternalFor("bob", "shared") {
		t.Fatal("不同 owner 同名卷必须各自独立后端")
	}
	if f.set.ExternalFor("carol", "shared") != nil {
		t.Fatal("非 owner 不可见他人用户卷")
	}
	// 与全局卷同名（保留名）拒绝。
	if code, _ := f.post(t, "carol", `{"name":"main","type":"`+f.typ+`"}`); code != http.StatusConflict {
		t.Fatalf("用户卷与全局卷同名应 409，got %d", code)
	}
	// 删除 alice 的 shared：只删除本人，bob 的仍在。
	req := httptest.NewRequest(http.MethodDelete, "/api/volumes/user?name=shared", nil)
	req = req.WithContext(authn.WithActor(req.Context(), "alice"))
	rec := httptest.NewRecorder()
	f.svc.HandleDelete(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("删除 alice/shared 应 200，got %d（%s）", rec.Code, rec.Body.String())
	}
	if f.set.ExternalFor("alice", "shared") != nil {
		t.Fatal("alice/shared 应从卷集摘除")
	}
	if f.set.ExternalFor("bob", "shared") == nil {
		t.Fatal("删除 alice/shared 不得影响 bob/shared")
	}
	if got, _ := f.svc.userVolumes.Get("bob", "shared"); got == nil {
		t.Fatal("bob/shared store 记录应保留")
	}
	if got, _ := f.svc.userVolumes.Get("alice", "shared"); got != nil {
		t.Fatal("alice/shared store 记录应删除")
	}
}

// TestHandleCreate_InheritedCapacityAppliedToRuntimeVolume 锁定 delete+recreate（capacity:0）
// 继承持久化上限时，**运行时卷集登记**的 Volume.Capacity 也必须回填为生效上限（不只是 store
// 落盘值）：旧实现用请求里的 v（Capacity=0）登记 Set ⇒ `/api/volumes` 等运行时视图显示「不限」，
// 与已生效的配额上限（及 `/api/volumes/user` 的 store 视图）矛盾。
func TestHandleCreate_InheritedCapacityAppliedToRuntimeVolume(t *testing.T) {
	t.Parallel()
	f := newCreateFixture(t)
	if code, out := f.post(t, "alice", `{"name":"capinh","type":"`+f.typ+`","capacity":1024}`); code != http.StatusOK {
		t.Fatalf("首次建卷应 200，got %d (%v)", code, out)
	}
	// 模拟删除后同名重建（保留容量计数文件/持久化上限）。
	if err := f.set.RemoveExternalVolumeFor("alice", "capinh"); err != nil {
		t.Fatalf("RemoveExternalVolumeFor: %v", err)
	}
	if derr := f.svc.userVolumes.Delete("alice", "capinh"); derr != nil {
		t.Fatalf("store.Delete: %v", derr)
	}
	if code, out := f.post(t, "alice", `{"name":"capinh","type":"`+f.typ+`","capacity":0}`); code != http.StatusOK {
		t.Fatalf("重建（capacity:0 继承上限）应 200，got %d (%v)", code, out)
	}
	rv, ok := f.set.ByNameFor("alice", "capinh")
	if !ok {
		t.Fatal("重建后卷未登记进运行时卷集")
	}
	if rv.Capacity != 1024 {
		t.Fatalf("运行时卷 Volume.Capacity=%d，want 继承上限 1024（旧实现为请求值 0）", rv.Capacity)
	}
}
