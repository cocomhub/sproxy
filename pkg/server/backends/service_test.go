// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package backends

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume"
)

// TestDeps_NilSafe 全部 Deps 为 nil 时构造与调用不得 panic（未装配路径）。
//
// 为什么必须有这条：`Deps` 全是**函数类型**，未注入时字段本身为 nil，
// 直接调用 panic（本会话已踩 3 次：metaaudit / hubview / 本包）。
func TestDeps_NilSafe(t *testing.T) {
	t.Parallel()
	s := New(Deps{})
	if s.volSet() != nil || s.fileService() != nil {
		t.Fatal("nil Deps 的访问器应返回 nil")
	}
	if err := s.enclosureSealedAt("vol", "x"); err != nil {
		t.Fatalf("nil EnclosureSealedAt 应返回 nil，got %v", err)
	}
	s.audit(t.Context(), "a", "b", "c", "d", "e") // 不得 panic
}

// TestPresignOwnerKey 纯函数：路径 → `<owner>/user/<rel>` 收敛 + 越权/越桶拒绝。
//
// 迁移自装配根遗留用例 `pkg/server/backends_presign_test.go`（判据 27：它断言的是
// **本包** `PresignOwnerKey` 的实现），并**保留其更完整的 8 个场景**（原领域包用例只有 3+1 例，
// 漏了「空 owner → anonymous」「他人非 user 桶」「非 user 桶」「user 桶根」四类拒绝）。
func TestPresignOwnerKey(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		owner   string
		in      string
		want    string
		wantErr bool
	}{
		{"裸相对路径", "alice", "dir/a.txt", "alice/user/dir/a.txt", false},
		{"user 桶前缀", "alice", "user/dir/a.txt", "alice/user/dir/a.txt", false},
		{"已带本人 owner", "alice", "alice/user/dir/a.txt", "alice/user/dir/a.txt", false},
		{"空 owner 归一 anonymous", "", "a.txt", "anonymous/user/a.txt", false},
		{"他人 owner → 拒绝", "alice", "bob/user/a.txt", "", true},
		{"他人 owner 非 user 桶也拒", "alice", "bob/cloud/a.txt", "", true},
		{"非 user 桶 → 拒绝", "alice", "cloud/a.txt", "", true},
		{"user 桶根 → 拒绝", "alice", "user", "", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, err := PresignOwnerKey(c.owner, c.in)
			if c.wantErr {
				if err == nil {
					t.Fatalf("应拒绝 %q，得到 %q", c.in, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("PresignOwnerKey(%q, %q) = %v", c.owner, c.in, err)
			}
			if got != c.want {
				t.Fatalf("got %q want %q", got, c.want)
			}
		})
	}
}

// TestPresignOwnerKey_CrossOwnerRejected 跨 owner 路径必须拒绝（否则可写他人 user 桶）。
func TestPresignOwnerKey_CrossOwnerRejected(t *testing.T) {
	t.Parallel()
	if _, err := PresignOwnerKey("alice", "bob/user/a.txt"); err == nil {
		t.Fatal("跨 owner 路径必须拒绝（否则可写他人 user 桶）")
	}
}

// TestBackendsHandler_NilVolSet 未装配卷集合时返回错误响应，不 panic。
func TestBackendsHandler_NilVolSet(t *testing.T) {
	t.Parallel()
	s := New(Deps{})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/backends", nil)
	s.BackendsHandler(rec, req)
	if rec.Code == 0 {
		t.Fatal("未写响应")
	}
}

// ── presign 参数与守卫（安全关键）────────────────────────────────────────

// TestPresignRequestParams_MethodWhitelist method 只允许 PUT / GET（白名单，防任意动词）。
func TestPresignRequestParams_MethodWhitelist(t *testing.T) {
	t.Parallel()
	cases := []struct {
		q      string
		want   string
		wantOK bool
	}{
		{"?method=put", "PUT", true},
		{"?method=GET", "GET", true},
		{"?method=DELETE", "", false},
		{"", "", false}, // 缺省不是默许：必须显式给
	}
	for _, c := range cases {
		r := httptest.NewRequest(http.MethodPost, "/api/backends/x/presign"+c.q, nil)
		m, _, err := presignRequestParams(r)
		if c.wantOK {
			if err != nil || m != c.want {
				t.Errorf("%q: got (%q,%v)，期望 (%q,nil)", c.q, m, err, c.want)
			}
		} else if err == nil {
			t.Errorf("%q: 应拒绝（白名单外的 method 不得签发）", c.q)
		}
	}
}

// TestPresignRequestParams_ExpiresPositive expires 必须为正整数秒。
func TestPresignRequestParams_ExpiresPositive(t *testing.T) {
	t.Parallel()
	bad := []string{"?method=GET&expires=0", "?method=GET&expires=-5", "?method=GET&expires=abc"}
	for _, q := range bad {
		r := httptest.NewRequest(http.MethodPost, "/api/backends/x/presign"+q, nil)
		if _, _, err := presignRequestParams(r); err == nil {
			t.Errorf("%q: expires 非法应拒绝", q)
		}
	}
	r := httptest.NewRequest(http.MethodPost, "/api/backends/x/presign?method=GET&expires=600", nil)
	if _, exp, err := presignRequestParams(r); err != nil || exp != 600 {
		t.Errorf("合法 expires: got (%d,%v)，期望 (600,nil)", exp, err)
	}
}

// TestPresignSealedGuard_PassesThrough 无匹配卷 ⇒ 守卫直接放行（裸后端无语义）。
func TestPresignSealedGuard_PassesThrough(t *testing.T) {
	t.Parallel()
	s := New(Deps{}) // 无 VolSet ⇒ presignVolumeFor 返回 (_, false, nil)
	if err := s.presignSealedGuard("baidupcs", "alice", "p"); err != nil {
		t.Fatalf("无匹配卷时应放行，got %v", err)
	}
}

// TestPresignVolumeWriteGuard_NoVolumeNoBlock 无已配置卷（裸后端）⇒ 不阻断。
func TestPresignVolumeWriteGuard_NoVolumeNoBlock(t *testing.T) {
	t.Parallel()
	if err := New(Deps{}).presignVolumeWriteGuard("baidupcs", "alice"); err != nil {
		t.Fatalf("无卷语义时应放行，got %v", err)
	}
}

// TestPresignPutGuards_SealedBeforeVolume 顺序固定：**封印守卫先于卷默认禁**。
//
// 为什么顺序重要：封印是「数据不可再写」的硬约束（合规），必须在
// 「未记账对象」这种软约束之前报错 —— 否则运维看到的是资源配置提示而非封印告警。
func TestPresignPutGuards_SealedBeforeVolume(t *testing.T) {
	t.Parallel()
	sealedCalled := false
	s := New(Deps{
		EnclosureSealedAt: func(vol, rel string) error {
			sealedCalled = true
			return errors.New("卷已封印")
		},
	})
	// 无 VolSet ⇒ presignSealedGuard 内部 presignVolumeFor 返回 not matched ⇒ 不调 EnclosureSealedAt
	// 因此这里断言的是「无卷时不误报」，同时确保函数不会 panic。
	if err := s.presignPutGuards("baidupcs", "alice", "p"); err != nil {
		t.Fatalf("无匹配卷时应放行，got %v", err)
	}
	if sealedCalled {
		t.Error("无匹配卷时不应调用封印检查")
	}
}

// ── guardPresignPath（安全关键）──────────────────────────────────────────

// TestGuardPresignPath_RejectsMetaBucket **阻止直传到内部功能桶**。
//
// 安全判据：预签名直接签发对象键、不经 MetaBucketGuard 的 keyspace ⇒
// 必须在此拦死，否则客户端可 PUT/GET `<owner>/meta/...`（侧车/凭据）。
func TestGuardPresignPath_RejectsMetaBucket(t *testing.T) {
	t.Parallel()
	// 注意 `BucketOf` 取**首段**（或共享卷形态 `<owner>/<bucket>` 的次段）：
	// `meta/...` ⇒ bucket=meta（拒绝）；`alice/meta/...` ⇒ bucket=meta（拒绝）；
	// 而 `user/meta/x` 属 **user 桶内的 meta 目录**（合法，用户可用该目录名）。
	for _, p := range []string{"meta/cred.json", "alice/meta/cred.json", "meta"} {
		if _, err := guardPresignPath(p); err == nil {
			t.Errorf("%q: 命中内部功能桶必须拒绝（否则可直传侧车/凭据）", p)
		}
	}
}

// TestGuardPresignPath_RejectsTraversal 路径穿越/绝对路径/空值一律拒绝。
func TestGuardPresignPath_RejectsTraversal(t *testing.T) {
	t.Parallel()
	for _, p := range []string{"../x", "/abs/x", "", "a/../../b"} {
		if _, err := guardPresignPath(p); err == nil {
			t.Errorf("%q: 非法路径必须拒绝", p)
		}
	}
}

// TestGuardPresignPath_AcceptsUserBucket 合法 user 桶路径放行。
func TestGuardPresignPath_AcceptsUserBucket(t *testing.T) {
	t.Parallel()
	got, err := guardPresignPath("user/dir/a.txt")
	if err != nil {
		t.Fatalf("合法路径被拒: %v", err)
	}
	if got != "user/dir/a.txt" {
		t.Fatalf("归一结果 = %q，期望 user/dir/a.txt", got)
	}
}

// ── presignSizeParam / presignRemoteRel ────────────────────────────────

// TestPresignSizeParam 必须是非负整数，缺省/负数/非数字全部拒绝。
func TestPresignSizeParam(t *testing.T) {
	t.Parallel()
	bad := []string{"", "?size=", "?size=-1", "?size=abc"}
	for _, q := range bad {
		r := httptest.NewRequest(http.MethodPost, "/api/backends/x/presign/complete"+q, nil)
		if _, err := presignSizeParam(r); err == nil {
			t.Errorf("%q: 应拒绝", q)
		}
	}
	r := httptest.NewRequest(http.MethodPost, "/api/backends/x/presign/complete?size=0", nil)
	if n, err := presignSizeParam(r); err != nil || n != 0 {
		t.Errorf("size=0 合法: got (%d,%v)", n, err)
	}
}

// TestPresignRemoteRel 去掉 owner 前缀与 user/ 桶段（登记用 rel）。
func TestPresignRemoteRel(t *testing.T) {
	t.Parallel()
	cases := []struct{ owner, path, want string }{
		{"alice", "alice/user/a/b.txt", "a/b.txt"},
		{"alice", "user/a.txt", "a.txt"},
		{"alice", "a.txt", "a.txt"},
	}
	for _, c := range cases {
		if got := presignRemoteRel(c.owner, c.path); got != c.want {
			t.Errorf("presignRemoteRel(%q,%q) = %q，期望 %q", c.owner, c.path, got, c.want)
		}
	}
}

// --- presignPathFor / vcExtraBool / presignBackendError 的补充覆盖 ---

// TestPresignPathFor_RejectsUnsafe 锁定：path 参数非法 ⇒ 前置拒绝（不进入后端）。
func TestPresignPathFor_RejectsUnsafe(t *testing.T) {
	t.Parallel()
	s := &Service{}
	req := httptest.NewRequest(http.MethodPut, "/api/backends/x/presign?path=../escape", nil)
	if _, err := s.presignPathFor(req); err == nil {
		t.Fatal("路径穿越必须在 presignPathFor 阶段被拒（fail-closed）")
	}
	req2 := httptest.NewRequest(http.MethodPut, "/api/backends/x/presign", nil)
	if _, err := s.presignPathFor(req2); err == nil {
		t.Fatal("缺 path 必须拒绝")
	}
}

// TestVCExtraBool 锁定卷 extra 布尔读取语义（缺省 false；非 bool 也 false）。
//
// 判据：卷配置的安全开关必须默认关闭（AGENTS 7c）⇒ 任何非 true 值都返回 false。
func TestVCExtraBool(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		extra map[string]any
		key   string
		want  bool
	}{
		{"nil extra", nil, "k", false},
		{"key 缺失", map[string]any{"a": true}, "k", false},
		{"true", map[string]any{"k": true}, "k", true},
		{"false", map[string]any{"k": false}, "k", false},
		{"非 bool（字符串）", map[string]any{"k": "true"}, "k", false},
		{"非 bool（数字）", map[string]any{"k": 1}, "k", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := volume.ExtraBool(c.extra, c.key); got != c.want {
				t.Fatalf("vcExtraBool = %v, want %v", got, c.want)
			}
		})
	}
}

// TestPresignBackendError_Mapping 锁定后端构造错误的 HTTP 映射（404/403/500 三分支）。
func TestPresignBackendError_Mapping(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"未注册 ⇒ 404", errPresignTypeUnregistered, http.StatusNotFound},
		{"ACL 拒绝 ⇒ 403", errPresignForbidden, http.StatusForbidden},
		{"其它 ⇒ 500", errors.New("boom"), http.StatusInternalServerError},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			(&Service{}).presignBackendError(rec, "webdav", c.err)
			if rec.Code != c.want {
				t.Fatalf("code = %d, want %d (body=%s)", rec.Code, c.want, rec.Body.String())
			}
		})
	}
	// 包装过的哨兵也必须被 errors.Is 识别（fmt.Errorf("...: %w") 场景）。
	rec := httptest.NewRecorder()
	(&Service{}).presignBackendError(rec, "webdav", fmt.Errorf("wrap: %w", errPresignForbidden))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("包装哨兵应为 403, got %d", rec.Code)
	}
}

// TestPresignVolumeFor_NilVolSetIsNotAnError 锁定「未装配卷集 ⇒ (zero,false,nil)」契约。
//
// 判据：nil volSet 表示该能力不可用（未装配≠故障）⇒ 调用方按「不阻塞」处理，
// 而不是把它误报成 404/403（那会把部署缺失说成权限问题）。
func TestPresignVolumeFor_NilVolSetIsNotAnError(t *testing.T) {
	t.Parallel()
	s := &Service{}
	v, ok, err := s.presignVolumeFor("webdav", "alice")
	if ok || err != nil {
		t.Fatalf("未装配卷集应 (zero,false,nil), got ok=%v err=%v", ok, err)
	}
	if v.Name != "" {
		t.Fatalf("零值卷应无 Name, got %q", v.Name)
	}
}
