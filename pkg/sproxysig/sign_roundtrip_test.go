// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sproxysig

// sign_roundtrip_test.go 补**签名侧**（`SignRequest` / `SignRequestWithSkeyID` / `NewNonce`）
// 与 `ParseHeaderAllowMissingSkeyID`（此前全 0 覆盖）。
//
// 为什么必须钉：`Verify`（服务端）已有较全覆盖，但**签/验必须对称** ——
// `SignRequest` 负责构造 Authorization 头，`Verify` 负责校验；两者对 canonical 串
// （方法/路径/查询/body 哈希）任何一处不一致都表现为「**所有请求 401**」或更糟的
// 「签名可被跨方法/跨路径重放」。单独测 `Verify` 抓不到这类不对称。

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const sigTestSK = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// verifyHeader 用包内 `Verify` 校验签名头，返回错误（nonceSeen 恒 false）。
func verifyHeader(t *testing.T, h Header, req Request) error {
	t.Helper()
	return Verify(sigTestSK, h, req, time.Now(), 0, 0, func(string, string, int64) bool { return false })
}

// TestSignRequest_RoundTrip 锁定 **SignRequest ⇒ ParseHeaderAllowMissingSkeyID ⇒ Verify** 全链路。
//
// 注意配对：`SignRequest` 不携带 skey-id ⇒ 解析必须走**宽容变体**（严格 `ParseHeader`
// 会拒），这是两个解析入口存在的理由。
func TestSignRequest_RoundTrip(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18083/api/files?subdir=docs", nil)
	SignRequest(req, "ak-1", sigTestSK)

	auth := req.Header.Get("Authorization")
	if auth == "" {
		t.Fatal("SignRequest 必须写入 Authorization 头")
	}
	// **配对关系**：`SignRequest` 不写 skey-id（v2 头的 EntryID 为空）⇒ 只能用**宽容变体**
	// 解析；严格 `ParseHeader` 会以「缺 skey-id」拒绝（这正是两个解析入口的分工）。
	h, err := ParseHeaderAllowMissingSkeyID(auth)
	if err != nil {
		t.Fatalf("ParseHeaderAllowMissingSkeyID: %v", err)
	}
	if h.EntryID != "" {
		t.Fatalf("SignRequest 不写 skey-id，EntryID 应为空，得到 %q", h.EntryID)
	}
	if h.AK != "ak-1" {
		t.Fatalf("AK = %q", h.AK)
	}
	if h.BodySHA256 != EmptyBodyHash() {
		t.Fatalf("无 body 签名必须用 EmptyBodyHash，得到 %q", h.BodySHA256)
	}
	if err := verifyHeader(t, h, Request{Method: req.Method, Path: req.URL.EscapedPath(), Query: req.URL.RawQuery}); err != nil {
		t.Fatalf("自签自验必须通过: %v", err)
	}

	// 不对称检测：换方法 / 换路径 / 换查询都必须验签失败（防跨请求重放）。
	base := Request{Method: req.Method, Path: req.URL.EscapedPath(), Query: req.URL.RawQuery}
	for name, mut := range map[string]Request{
		"换方法": {Method: http.MethodPost, Path: base.Path, Query: base.Query},
		"换路径": {Method: base.Method, Path: "/api/other", Query: base.Query},
		"换查询": {Method: base.Method, Path: base.Path, Query: "subdir=other"},
	} {
		if verr := verifyHeader(t, h, mut); verr == nil {
			t.Fatalf("%s 必须验签失败（签名绑定 method/path/query）", name)
		}
	}
}

// TestSignRequest_EmptySK_Skips 锁定：sk 为空 ⇒ 不打签名头（无认证开发环境），且不 panic。
func TestSignRequest_EmptySK_Skips(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18083/healthz", nil)
	SignRequest(req, "ak-1", "")
	if got := req.Header.Get("Authorization"); got != "" {
		t.Fatalf("sk 为空不得写签名头，得到 %q", got)
	}
}

// TestSignRequestWithSkeyID_RoundTrip 锁定 v2 精确入口：`skey-id` 落在头上、可解析、可验签。
func TestSignRequestWithSkeyID_RoundTrip(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18083/api/shares?x=1", strings.NewReader(""))
	SignRequestWithSkeyID(req, "ak-1", "sk-42", sigTestSK)

	auth := req.Header.Get("Authorization")
	if !strings.Contains(auth, "skey-id=sk-42") {
		t.Fatalf("Authorization 必须含 skey-id=sk-42: %s", auth)
	}
	h, err := ParseHeader(auth)
	if err != nil {
		t.Fatalf("ParseHeader: %v", err)
	}
	if h.EntryID != "sk-42" {
		t.Fatalf("EntryID = %q want sk-42", h.EntryID)
	}
	if err := verifyHeader(t, h, Request{Method: req.Method, Path: req.URL.EscapedPath(), Query: req.URL.RawQuery}); err != nil {
		t.Fatalf("带 skey-id 的自签自验必须通过: %v", err)
	}
	// 篡改 EntryID（指向另一条 SK）⇒ 验签必须失败（否则可用 A 的签名冒充 B 的条目）。
	h2 := h
	h2.EntryID = "sk-other"
	if verr := verifyHeader(t, h2, Request{Method: req.Method, Path: req.URL.EscapedPath(), Query: req.URL.RawQuery}); verr == nil {
		t.Fatal("篡改 EntryID 必须验签失败")
	}
}

// TestNewNonce 锁定：16 字节 hex（32 字符）、两次不同（随机性冒烟）。
func TestNewNonce(t *testing.T) {
	t.Parallel()
	a := NewNonce()
	b := NewNonce()
	if len(a) != 32 {
		t.Fatalf("nonce 长度 = %d，want 32（16B hex）", len(a))
	}
	if _, err := hex.DecodeString(a); err != nil {
		t.Fatalf("nonce 必须是合法 hex: %v", err)
	}
	if a == b {
		t.Fatal("两次 NewNonce 不得相同（随机源异常）")
	}
	// 与 crypto/rand 同源：再取一次 16B 也不应撞（极低概率，仅冒烟）。
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		t.Fatalf("rand.Read: %v", err)
	}
	if hex.EncodeToString(buf) == a {
		t.Fatal("nonce 与随机缓冲撞车（随机源异常）")
	}
}

// TestParseHeaderAllowMissingSkeyID_AllowsMissing 锁定该变体与 `ParseHeader` 的**唯一差异**：
// 允许缺 `skey-id`（返回空 EntryID），其它字段缺失仍按 malformed 拒绝。
//
// 用途：老客户端/未装配 skey 的环境仍能取到 ak/ts/exp 以做**定向错误**（而非笼统 401）。
func TestParseHeaderAllowMissingSkeyID_AllowsMissing(t *testing.T) {
	t.Parallel()
	now := time.Now()
	h := Header{Version: Version, AK: "ak-1", TS: now.UnixMilli(), Exp: now.Add(time.Minute).UnixMilli(),
		Nonce: NewNonce(), BodySHA256: EmptyBodyHash()}
	v := SignAndFormat(sigTestSK, h, http.MethodGet, "/x", "")

	// 无 skey-id 的头：严格解析必须失败。
	if _, err := ParseHeader(v); err == nil {
		t.Fatal("严格 ParseHeader 必须拒绝缺 skey-id 的头（v2 强制）")
	}
	// 宽容变体必须成功，且 EntryID 为空。
	got, err := ParseHeaderAllowMissingSkeyID(v)
	if err != nil {
		t.Fatalf("宽容变体应接受缺 skey-id 的头: %v", err)
	}
	if got.EntryID != "" {
		t.Fatalf("缺 skey-id 时 EntryID 必须为空，得到 %q", got.EntryID)
	}
	if got.AK != "ak-1" || got.Sig == "" {
		t.Fatalf("其它字段必须照常解析: %+v", got)
	}
}

// TestParseHeaderAllowMissingSkeyID_StillRejectsMalformed 锁定宽容≠放水：
// 方案前缀错误 / 缺关键字段 仍然 malformed。
func TestParseHeaderAllowMissingSkeyID_StillRejectsMalformed(t *testing.T) {
	t.Parallel()
	if _, err := ParseHeaderAllowMissingSkeyID("Bearer token"); err == nil {
		t.Fatal("方案前缀错误必须拒绝")
	}
	now := time.Now()
	h := Header{Version: Version, AK: "ak-1", TS: now.UnixMilli(), Exp: now.Add(time.Minute).UnixMilli(),
		Nonce: NewNonce(), BodySHA256: EmptyBodyHash()}
	v := SignAndFormat(sigTestSK, h, http.MethodGet, "/x", "")
	// 去掉 body_sha256 段 ⇒ 必填字段缺失 ⇒ 拒绝。
	broken := strings.Replace(v, " body_sha256="+EmptyBodyHash(), "", 1)
	if _, err := ParseHeaderAllowMissingSkeyID(broken); err == nil {
		t.Fatal("缺 body_sha256 必须拒绝（宽容只针对 skey-id）")
	}
}
