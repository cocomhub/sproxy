// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sproxyauth

// sproxyauth_edges_test.go 补齐本轮发现的未覆盖/半覆盖分支（77.9%）：
//   - `WithRingLogger`（0 覆盖）/ `Name`（0 覆盖）；
//   - `IsLoopbackRemote`（0 覆盖）：回环判定（含 v6 与 localhost 大小写）与**非法/空 RemoteAddr
//     的 fail-closed**（非回环）；
//   - `parseSproxySigHeader`：自 renew 路径（宽松解析）与非法头的错误包装；
//   - `urlSigFromRequest`：nil URL / 无票回落请求头 / 非法转义回落原串；
//   - `verifyURLSig`：坏票 / 缺 skey-id（`ErrMissingSkeyID`）/ 未知条目 / `maxTTL<=0` 走默认 1h。

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/sproxysig"
)

// TestWithRingLoggerAndName 锁定 logger 选项与认证器名称（此前 0 覆盖）。
func TestWithRingLoggerAndName(t *testing.T) {
	t.Parallel()
	ring, _, _, _ := newURLSigRing(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	a := NewRingAuthenticator(ring, nil, WithRingLogger(logger))
	if a.log() != logger {
		t.Error("WithRingLogger 应注入指定 logger（log() 返回它）")
	}
	if got := a.Name(); got != "sproxysig" {
		t.Errorf("Name() = %q，want sproxysig", got)
	}
	// nil 选项被跳过（不得 panic），logger 回落默认非 nil。
	a2 := NewRingAuthenticator(ring, nil, nil)
	if a2.log() == nil {
		t.Error("默认 logger 不得为 nil")
	}
}

// TestIsLoopbackRemote 锁定回环来源判定（此前 0 覆盖）：
// 127.0.0.1 / ::1 / localhost（大小写不敏感）为真；**无端口或空串 fail-closed 为假**。
func TestIsLoopbackRemote(t *testing.T) {
	t.Parallel()
	cases := []struct {
		addr string
		want bool
	}{
		{"127.0.0.1:12345", true},
		{"127.0.0.2:80", true},
		{"[::1]:8080", true},
		{"localhost:9000", true},
		{"LOCALHOST:9000", true},
		{"192.168.1.10:80", false},
		{"8.8.8.8:443", false},
		{"", false},          // 空串（httptest 默认）⇒ fail-closed
		{"127.0.0.1", false}, // 无端口 ⇒ SplitHostPort 失败 ⇒ fail-closed
		{"not-a-host:80", false},
	}
	for _, tc := range cases {
		if got := IsLoopbackRemote(tc.addr); got != tc.want {
			t.Errorf("IsLoopbackRemote(%q) = %v，want %v", tc.addr, got, tc.want)
		}
	}
}

// TestParseSproxySigHeader_SelfRenewLoose 锁定自 renew 路径用**宽松解析**（允许缺 skey-id），
// 其它路径用严格解析；非法头都报错（不 panic）。
func TestParseSproxySigHeader_SelfRenewLoose(t *testing.T) {
	t.Parallel()
	ring, ak, sk, skeyID := newURLSigRing(t)
	a := NewRingAuthenticator(ring, nil)
	req := httptest.NewRequest(http.MethodPost, "/api/credentials/"+ak+"/renew", nil)

	// 带 skey-id 的合法头：两条解析路径都应成功。
	full := signURL(t, ak, sk, skeyID, http.MethodPost, "/api/credentials/"+ak+"/renew", "", 5*time.Minute)
	if _, err := a.parseSproxySigHeader(req, full, true); err != nil {
		t.Errorf("自 renew 严格候选项应可解析: %v", err)
	}
	// 缺 skey-id 的签名：严格解析拒绝（v2 必传段），宽松解析（自 renew）接受。
	noEntry := signURL(t, ak, sk, "", http.MethodPost, "/api/credentials/"+ak+"/renew", "", 5*time.Minute)
	if _, err := a.parseSproxySigHeader(req, noEntry, false); err == nil {
		t.Error("非 renew 路径缺 skey-id 应被严格解析拒绝")
	}
	if hdr, err := a.parseSproxySigHeader(req, noEntry, true); err != nil || hdr.EntryID != "" {
		t.Errorf("自 renew 宽松解析应接受缺 skey-id: %+v / %v", hdr, err)
	}
	// 彻底非法的头：两条路径都报错（且错误被包装为「非法 SproxySig 头」）。
	for _, renew := range []bool{false, true} {
		if _, err := a.parseSproxySigHeader(req, "not-a-valid-header", renew); err == nil {
			t.Errorf("非法头（renew=%v）应报错", renew)
		}
	}
}

// TestURLSigFromRequest_Edges 锁定票来源解析的边界：
// nil URL + 空头 ⇒ (\"\",false)；有备用头 ⇒ 用头；query 非法转义 / 空值 ⇒ 回落。
func TestURLSigFromRequest_Edges(t *testing.T) {
	t.Parallel()
	if raw, ok := urlSigFromRequest(nil, ""); ok || raw != "" {
		t.Errorf("nil URL + 空头应 (\"\",false)，got (%q,%v)", raw, ok)
	}
	if raw, ok := urlSigFromRequest(nil, "HDR"); !ok || raw != "HDR" {
		t.Errorf("nil URL + 备用头应用头，got (%q,%v)", raw, ok)
	}
	u, _ := url.Parse("http://example.com/download?filename=a.mp4")
	if raw, ok := urlSigFromRequest(u, "HDR"); !ok || raw != "HDR" {
		t.Errorf("无票时应回落备用头，got (%q,%v)", raw, ok)
	}
	if raw, ok := urlSigFromRequest(u, ""); ok || raw != "" {
		t.Errorf("无票且无头应 (\"\",false)，got (%q,%v)", raw, ok)
	}
	// 票存在 ⇒ 取值（并再解一层编码以容错二次编码）。
	u2 := &url.URL{Path: "/download", RawQuery: "spx_sig=" + url.QueryEscape("TOKEN")}
	if raw, ok := urlSigFromRequest(u2, ""); !ok || raw != "TOKEN" {
		t.Errorf("票应解出 TOKEN，got (%q,%v)", raw, ok)
	}
	// 非法转义（%zz）在 ParseQuery 阶段被跳过 ⇒ 票视为不存在，回落备用头。
	u3 := &url.URL{Path: "/download", RawQuery: "spx_sig=%zz"}
	if raw, ok := urlSigFromRequest(u3, "HDR"); !ok || raw != "HDR" {
		t.Errorf("非法转义的票应被忽略并回落备用头，got (%q,%v)", raw, ok)
	}
}

// TestVerifyURLSig_Edges 锁定 URL 票验签的失败分支：
// 坏票（解析失败）/ 缺 skey-id（ErrMissingSkeyID）/ 未知条目 / `maxTTL<=0` 走默认 1h。
func TestVerifyURLSig_Edges(t *testing.T) {
	t.Parallel()
	ring, ak, sk, skeyID := newURLSigRing(t)
	a := NewRingAuthenticator(ring, nil)
	u, _ := url.Parse("http://example.com/download?filename=a.mp4")

	// ① 坏票 ⇒ 解析错误。
	if _, err := a.verifyURLSig("garbage", http.MethodGet, u, time.Hour); err == nil {
		t.Error("坏票应报错")
	}
	// ② 缺 skey-id ⇒ 拒绝（URL 票没有 renew 例外，必须显式带）。
	//    当前严格 ParseHeader 直接判「头格式非法」；`hdr.EntryID == ""` 的 ErrMissingSkeyID
	//    是解析放松后的防御分支（保持自洽）。
	noEntry := signURL(t, ak, sk, "", http.MethodGet, "/download", "filename=a.mp4", time.Hour)
	if _, err := a.verifyURLSig(noEntry, http.MethodGet, u, time.Hour); err == nil {
		t.Error("缺 skey-id 的 URL 票必须被拒")
	}
	// ③ 未知 AK/条目 ⇒ 报错（GetEntry 未命中或已失活）。
	otherRing := NewRingAuthenticator(ring, nil)
	badAK := signURL(t, "ak-unknown", sk, skeyID, http.MethodGet, "/download", "filename=a.mp4", time.Hour)
	if _, err := otherRing.verifyURLSig(badAK, http.MethodGet, u, time.Hour); err == nil {
		t.Error("未知 AK 应报错")
	}
	// ④ maxTTL<=0 ⇒ 走默认 1h：30 分钟有效的票必须通过（若按 0 秒截断则会失败）。
	token := signURL(t, ak, sk, skeyID, http.MethodGet, "/download", "filename=a.mp4", 30*time.Minute)
	cred, err := a.verifyURLSig(token, http.MethodGet, u, 0)
	if err != nil || cred == nil || cred.ak != ak {
		t.Errorf("maxTTL<=0 应回落默认 1h 并验签成功，got %+v / %v", cred, err)
	}
	// ⑤ 过期票 ⇒ 报错（exp 早于 now）。
	expired := sproxysig.Header{
		Version: sproxysig.Version, AK: ak, EntryID: skeyID,
		TS: time.Now().Add(-2 * time.Hour).UnixMilli(), Exp: time.Now().Add(-time.Hour).UnixMilli(),
		Nonce: sproxysig.NewNonce(), BodySHA256: sproxysig.EmptyBodyHash(),
	}
	expTok := sproxysig.SignAndFormat(sk, expired, http.MethodGet, "/download", "filename=a.mp4")
	if _, err := a.verifyURLSig(expTok, http.MethodGet, u, time.Hour); err == nil {
		t.Error("过期票应报错")
	}
}

// TestAuthenticate_MissingAuthorization 锁定无 Authorization 头 ⇒ ErrMissingAuthorization
// （不是「非法头」：链的常规失败路径，后续成员仍可认证）。
func TestAuthenticate_MissingAuthorization(t *testing.T) {
	t.Parallel()
	ring, _, _, _ := newURLSigRing(t)
	a := NewRingAuthenticator(ring, nil)
	req := httptest.NewRequest(http.MethodGet, "/api/files", nil)
	if _, err := a.Authenticate(req.Context(), req); !errors.Is(err, ErrMissingAuthorization) {
		t.Errorf("无头应 ErrMissingAuthorization，got %v", err)
	}
}

// TestVerifySproxySigFromRing_Branches 锁定 Ring 验签主路径的其余分支：
// 非法头 / 自 renew 缺 skey-id 且 AK 唯一存活条目（成功补出 entryID）/ 多条目则拒 /
// 条目不存在 / 签名不匹配。
func TestVerifySproxySigFromRing_Branches(t *testing.T) {
	t.Parallel()
	ring, ak, sk, skeyID := newURLSigRing(t)
	a := NewRingAuthenticator(ring, nil)

	// ① 非法头 ⇒ 拒绝（并记 Warn，不写响应）。
	bad := httptest.NewRequest(http.MethodGet, "/api/files", nil)
	bad.Header.Set("Authorization", "garbage")
	if _, err := a.Authenticate(bad.Context(), bad); err == nil {
		t.Error("非法 Authorization 头应被拒")
	}

	// ② 自 renew + 缺 skey-id + AK 唯一存活条目 ⇒ 允许，entryID 由唯一存活条目补出。
	renewPath := "/api/credentials/" + ak + "/renew"
	noEntry := signURL(t, ak, sk, "", http.MethodPost, renewPath, "", 5*time.Minute)
	req := httptest.NewRequest(http.MethodPost, renewPath, nil)
	req.SetPathValue("ak", ak)
	req.Header.Set("Authorization", noEntry)
	cred, err := a.verifySproxySigFromRing(req)
	if err != nil {
		t.Fatalf("自 renew + 唯一存活条目应通过: %v", err)
	}
	if cred.ak != ak || cred.entryID != skeyID {
		t.Errorf("自 renew 应补出唯一条目 ID: %+v", cred)
	}

	// ③ 同 AK 再加一个存活条目 ⇒ 自 renew 缺 skey-id 无法定位 ⇒ ErrMissingSkeyID。
	if _, _, aerr := ring.AddRegistration(ak, "owner-urlsig", bytes.Repeat([]byte{9}, 32), nil, accesskey.RoleUser, time.Hour); aerr != nil {
		t.Fatalf("AddRegistration 第 2 条目: %v", aerr)
	}
	req2 := httptest.NewRequest(http.MethodPost, renewPath, nil)
	req2.SetPathValue("ak", ak)
	req2.Header.Set("Authorization", noEntry)
	if _, err2 := a.verifySproxySigFromRing(req2); !errors.Is(err2, ErrMissingSkeyID) {
		t.Errorf("多存活条目且缺 skey-id 应 ErrMissingSkeyID，got %v", err2)
	}

	// ④ 条目不存在（带显式但不存在的 skey-id）⇒ 拒绝。
	ghost := signURL(t, ak, sk, "skey-does-not-exist", http.MethodGet, "/api/files", "", 5*time.Minute)
	req3 := httptest.NewRequest(http.MethodGet, "/api/files", nil)
	req3.Header.Set("Authorization", ghost)
	if _, err3 := a.verifySproxySigFromRing(req3); err3 == nil {
		t.Error("不存在的条目应被拒")
	}

	// ⑤ 签名与 SK 不匹配 ⇒ 拒绝。
	badSK := signURL(t, ak, "0000000000000000000000000000000000000000000000000000000000000000",
		skeyID, http.MethodGet, "/api/files", "", 5*time.Minute)
	req4 := httptest.NewRequest(http.MethodGet, "/api/files", nil)
	req4.Header.Set("Authorization", badSK)
	if _, err4 := a.verifySproxySigFromRing(req4); err4 == nil {
		t.Error("错误 SK 签名应被拒")
	}
}
