// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package credentials

// handlers_pure_test.go 覆盖凭据管理面里**纯函数形态的安全判定**（此前 0% 覆盖）。
//
// 这些函数都不需要 HTTP 栈即可驱动，而它们的错误方向直接决定安全边界：
//   - `parseAKAddRole`：**admin 不得经添加端点创建**（否则普通 admin 端点可自我提权链）；
//   - `akAddResolveSecret`：显式 secret 必须严格 64-hex（否则弱密钥进入 Ring）；
//   - `credentialWrapKey`：wrap 密钥必须**绑定 ak + mesh**（跨 AK/跨 mesh 可解 = 信封失效）；
//   - `cloneSK`：必须深拷贝（否则 renew 与并发 AddKey 共享底层数组）；
//   - `remoteIP`/`isAlive`：审计归属与「过期不计数」的判定口径。

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/accesskey"
)

// TestParseAKAddRole_RejectsAdminAndUnknown：
// 合法值只有 node / user / 空（空归一 user）；admin 与其它值一律拒绝。
func TestParseAKAddRole_RejectsAdminAndUnknown(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in   string
		role accesskey.Role
		ok   bool
	}{
		{"", accesskey.RoleUser, true},
		{"user", accesskey.RoleUser, true},
		{"node", accesskey.RoleNode, true},
		{"admin", "", false}, // 提权面：admin 只经 register 首条原子授予
		{"root", "", false},
		{"ADMIN", "", false}, // 大小写不宽容（避免绕过）
	}
	for _, tc := range cases {
		w := httptest.NewRecorder()
		role, ok := parseAKAddRole(w, tc.in)
		if ok != tc.ok || role != tc.role {
			t.Fatalf("parseAKAddRole(%q) = (%q,%v), want (%q,%v)", tc.in, role, ok, tc.role, tc.ok)
		}
		if !tc.ok && w.Code != 400 {
			t.Fatalf("非法 role %q 必须回 400，got %d", tc.in, w.Code)
		}
		if !tc.ok && !strings.Contains(w.Body.String(), "admin") {
			t.Fatalf("拒绝文案必须点明 admin 不可创建: %s", w.Body.String())
		}
	}
}

// TestAkAddResolveSecret_ExplicitMustBeExactly64Hex：显式 secret 的长度/字符集必须严格。
func TestAkAddResolveSecret_ExplicitMustBeExactly64Hex(t *testing.T) {
	t.Parallel()
	valid := strings.Repeat("ab", 32) // 64 hex = 32 字节
	cases := []struct {
		name   string
		secret string
		ok     bool
	}{
		{"合法 64-hex", valid, true},
		{"太短", strings.Repeat("ab", 16), false},
		{"太长", strings.Repeat("ab", 33), false},
		{"非 hex", strings.Repeat("zz", 32), false},
		{"奇数长度", valid[:63], false},
	}
	for _, tc := range cases {
		w := httptest.NewRecorder()
		sk, ok := akAddResolveSecret(w, &AkAddRequest{Secret: tc.secret})
		if ok != tc.ok {
			t.Fatalf("%s: ok=%v want %v（status=%d body=%s）", tc.name, ok, tc.ok, w.Code, w.Body.String())
		}
		if ok && sk != tc.secret {
			t.Fatalf("%s: 合法 secret 必须原样返回: %q", tc.name, sk)
		}
		if !ok && w.Code != 400 {
			t.Fatalf("%s: 非法 secret 必须回 400，got %d", tc.name, w.Code)
		}
	}
}

// TestAkAddResolveSecret_Generates32ByteHexWhenOmitted：未给 secret ⇒ 生成 32 字节随机（64-hex）。
func TestAkAddResolveSecret_Generates32ByteHexWhenOmitted(t *testing.T) {
	t.Parallel()
	w := httptest.NewRecorder()
	sk, ok := akAddResolveSecret(w, &AkAddRequest{})
	if !ok {
		t.Fatalf("未给 secret 应自动生成: status=%d body=%s", w.Code, w.Body.String())
	}
	dec, err := hex.DecodeString(sk)
	if err != nil || len(dec) != 32 {
		t.Fatalf("自动生成的 secret 必须是 32 字节 hex: %q err=%v len=%d", sk, err, len(dec))
	}
	// 两次生成必须不同（随机段不是常量）。
	w2 := httptest.NewRecorder()
	sk2, ok2 := akAddResolveSecret(w2, &AkAddRequest{})
	if !ok2 || sk2 == sk {
		t.Fatalf("两次生成不得相同（随机性）: %q vs %q", sk, sk2)
	}
}

// TestCredentialWrapKey_BindsAKAndMesh：wrap 密钥必须随 ak 与 mesh 变化。
//
// 若忽略任一参数 ⇒ 同一个信封密钥可解**其它 AK/其它 mesh** 的包裹 ⇒ 密钥隔离失效。
func TestCredentialWrapKey_BindsAKAndMesh(t *testing.T) {
	t.Parallel()
	sk := make([]byte, 32)
	if _, err := rand.Read(sk); err != nil {
		t.Fatalf("rand: %v", err)
	}
	base, err := credentialWrapKey(sk, "AK-1", "")
	if err != nil {
		t.Fatalf("credentialWrapKey: %v", err)
	}
	if len(base) == 0 {
		t.Fatal("wrap 密钥不得为空")
	}
	otherAK, err := credentialWrapKey(sk, "AK-2", "")
	if err != nil {
		t.Fatalf("credentialWrapKey(AK-2): %v", err)
	}
	if bytes.Equal(base, otherAK) {
		t.Fatal("不同 AK 必须派生出不同 wrap 密钥（跨 AK 可解 = 信封失效）")
	}
	otherMesh, err := credentialWrapKey(sk, "AK-1", "mesh-a")
	if err != nil {
		t.Fatalf("credentialWrapKey(mesh-a): %v", err)
	}
	if bytes.Equal(base, otherMesh) {
		t.Fatal("不同 mesh 必须派生出不同 wrap 密钥（跨 mesh 可解 = 隔离失效）")
	}
	// 同一输入必须稳定（解包方要能重现同一密钥）。
	again, err := credentialWrapKey(sk, "AK-1", "")
	if err != nil || !bytes.Equal(base, again) {
		t.Fatalf("同一输入必须确定性派生: err=%v", err)
	}
}

// TestCloneSK_IsDeepCopy：cloneSK 必须复制底层数组（否则并发 AddKey 重排会导致读到被覆盖的 SK）。
func TestCloneSK_IsDeepCopy(t *testing.T) {
	t.Parallel()
	orig := []byte{1, 2, 3, 4}
	cp := cloneSK(orig)
	if !bytes.Equal(cp, orig) {
		t.Fatalf("内容必须相同: %v vs %v", cp, orig)
	}
	cp[0] = 99
	if orig[0] != 1 {
		t.Fatal("修改副本不得影响原切片（必须深拷贝）")
	}
	if got := cloneSK(nil); got != nil {
		t.Fatalf("nil 应保持 nil（append(nil) 语义）: %v", got)
	}
}

// TestRemoteIP_StripsPortAndFallback：审计归属取 host 段；无端口时原样返回。
func TestRemoteIP_StripsPortAndFallback(t *testing.T) {
	t.Parallel()
	cases := []struct{ in, want string }{
		{"192.0.2.10:53214", "192.0.2.10"},
		{"[2001:db8::1]:443", "2001:db8::1"},
		{"192.0.2.10", "192.0.2.10"},
		{"", ""},
	}
	for _, tc := range cases {
		if got := remoteIP(tc.in); got != tc.want {
			t.Fatalf("remoteIP(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// TestIsAlive_DisabledAndExpired：与 Ring 语义一致（禁用恒不存活；零值永久有效）。
func TestIsAlive_DisabledAndExpired(t *testing.T) {
	t.Parallel()
	now := time.Now()
	cases := []struct {
		name string
		e    accesskey.SKEntry
		want bool
	}{
		{"永久有效", accesskey.SKEntry{}, true},
		{"未过期", accesskey.SKEntry{ExpiresAt: now.Add(time.Hour)}, true},
		{"已过期", accesskey.SKEntry{ExpiresAt: now.Add(-time.Second)}, false},
		{"禁用且未过期", accesskey.SKEntry{Status: accesskey.StatusDisabled, ExpiresAt: now.Add(time.Hour)}, false},
		{"禁用的永久条目", accesskey.SKEntry{Status: accesskey.StatusDisabled}, false},
	}
	for _, tc := range cases {
		if got := isAlive(tc.e, now); got != tc.want {
			t.Fatalf("%s: isAlive=%v want %v", tc.name, got, tc.want)
		}
	}
}

// TestStateLooksLikePlaintextJSON：历史明文 store 的识别委托到 accesskey 唯一实现。
func TestStateLooksLikePlaintextJSON(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in   string
		want bool
	}{
		{`{"keys":[]}`, true},
		{`{"entries":[1],"keys":[{"ak":"a"}]}`, true},
		// 首个字节必须是 `{`（不做 trim）：合法快照来自 json.Marshal，无前导空白；
		// 这是刻意保留的廉价前置判定，不扩大识别面。
		{`  {"keys":[]}`, false},
		{`{"keysx":1}`, false},
		{`[]`, false},
		{"", false},
		{"not json", false},
	}
	for _, tc := range cases {
		if got := stateLooksLikePlaintextJSON([]byte(tc.in)); got != tc.want {
			t.Fatalf("stateLooksLikePlaintextJSON(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}
