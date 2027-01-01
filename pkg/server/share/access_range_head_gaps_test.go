// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package share

// access_range_head_gaps_test.go 补齐分享公网面的 **Range / HEAD / multipart** 与访问校验分支
// （此前 `streamRangeFile` 0%、`streamMultiRangeFile` 0%、`serveShareHead` 32.3%、
// `serveShareSingleRange` 50%、`resolveAccess` 41.7%、`HandleRevoke` 47.1%、
// `shareIfRangeAllowsRange` 33.3%、`shareTTLString.UnmarshalJSON` 46.7%、`Routes` 0%）：
//
//   - HEAD 不消耗额度、支持单区间 206 / 非法区间 416 / 多区间 multipart 头 / If-Range 失配回 200；
//   - GET 单区间 206 内容正确、多区间 multipart/byteranges 分段内容正确、非法区间 416 **不烧额度**、
//     If-Range 匹配走 206 / 失配忽略 Range 回 200 全量；
//   - 访问校验：未知/过期 404、额度用尽 409、口令缺失/错误 401（且不消耗额度）、`Rel` 越桶 404、
//     源消失 410、一次性链接消费后再访问 404（Peek 缺失）；
//   - 撤销：nil 503 / 缺 token 400 / 未知 404 / 成功 200 + `share_revoke` 审计 / 重复撤销 404；
//   - TTL 字符串兼容 JSON 字符串与数字；路由表形状与两端分类。

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/server/router"
	"github.com/cocomhub/sproxy/pkg/server/sourceview"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// shareAccessFixture 是「真实 Store + 真实租户根 + 本地源解析」的公网面夹具。
type shareAccessFixture struct {
	svc    *Service
	store  *Store
	audits []Record
	tnt    *storage.Tenant
}

func newShareAccessFixture(t *testing.T) *shareAccessFixture {
	t.Helper()
	root, err := storage.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	tnt, err := storage.OpenTenant(root, "alice")
	if err != nil {
		t.Fatalf("OpenTenant: %v", err)
	}
	t.Cleanup(func() { _ = tnt.Close() })
	if mkErr := tnt.Root().MkdirAll("user", 0o755); mkErr != nil {
		t.Fatalf("mkdir user: %v", mkErr)
	}
	f, oerr := tnt.Root().OpenFile("user/data.txt", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if oerr != nil {
		t.Fatalf("create user/data.txt: %v", oerr)
	}
	if _, werr := f.WriteString("0123456789"); werr != nil {
		t.Fatalf("write: %v", werr)
	}
	if cerr := f.Close(); cerr != nil {
		t.Fatalf("close: %v", cerr)
	}

	fx := &shareAccessFixture{tnt: tnt}
	fx.store = NewStore(slog.New(slog.DiscardHandler))
	fx.svc = &Service{}
	fx.svc.SetDeps(fx.store,
		func(owner string) *storage.Tenant {
			if owner == "alice" {
				return tnt
			}
			return nil
		},
		func(_ context.Context, owner, rel, _ string) (*sourceview.Source, bool) {
			if owner != "alice" {
				return nil, false
			}
			fi, serr := tnt.Root().Stat(rel)
			if serr != nil || fi.IsDir() {
				return nil, false
			}
			return &sourceview.Source{
				TenantID: owner, Rel: rel, Local: tnt.Root(), Volume: "main", Size: fi.Size(),
			}, true
		},
		func() *registry.Set { return nil },
		nil, slog.New(slog.DiscardHandler),
		func(_ context.Context, evt Record) { fx.audits = append(fx.audits, evt) },
		nil)
	return fx
}

// accessReq 发一次公网访问请求（method GET/HEAD；pathToken 为空 token 时走无 token 路径）。
func (fx *shareAccessFixture) accessReq(method, token, rangeH, ifRange, password string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/s/"+token, nil)
	if rangeH != "" {
		req.Header.Set("Range", rangeH)
	}
	if ifRange != "" {
		req.Header.Set("If-Range", ifRange)
	}
	if password != "" {
		req.Header.Set("X-Share-Password", password)
	}
	req.SetPathValue("token", token)
	rec := httptest.NewRecorder()
	fx.svc.HandleAccess(rec, req)
	return rec
}

func (fx *shareAccessFixture) createLink(spec Spec) *Link {
	if spec.TTL == 0 {
		spec.TTL = time.Hour
	}
	link, err := fx.store.Create(spec)
	if err != nil {
		panic(err)
	}
	return link
}

// TestHandleAccess_HeadAndRange 覆盖 HEAD / GET 的全量、单区间、多区间、非法区间与 If-Range。
func TestHandleAccess_HeadAndRange(t *testing.T) {
	t.Parallel()
	fx := newShareAccessFixture(t)
	link := fx.createLink(Spec{
		Filename: "data.txt", TenantID: "alice", Rel: "user/data.txt", Volume: "main", Owner: "alice",
		ReadOnly: true, WatermarkSeed: "seed-1",
	})

	// HEAD 全量：200 + 语义头；**不消耗访问额度**。
	rec := fx.accessReq(http.MethodHead, link.Token, "", "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("HEAD 全量应 200，got %d（%s）", rec.Code, rec.Body.String())
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("HEAD 不应有响应体，got %q", rec.Body.String())
	}
	hdr := rec.Header()
	if hdr.Get("Content-Length") != "10" {
		t.Fatalf("HEAD Content-Length=%q want 10", hdr.Get("Content-Length"))
	}
	if hdr.Get("Accept-Ranges") != "bytes" {
		t.Fatalf("HEAD 应声明 Accept-Ranges: bytes，got %q", hdr.Get("Accept-Ranges"))
	}
	if hdr.Get("Last-Modified") == "" {
		t.Fatal("HEAD 应带 Last-Modified（源 mtime 已知）")
	}
	if hdr.Get("X-Share-ReadOnly") != "true" || hdr.Get("X-Share-Watermark") != "seed-1" {
		t.Fatalf("分享语义头缺失: readonly=%q watermark=%q", hdr.Get("X-Share-ReadOnly"), hdr.Get("X-Share-Watermark"))
	}
	if !strings.Contains(hdr.Get("Content-Disposition"), "inline") {
		t.Fatalf("Content-Disposition 应为 inline: %q", hdr.Get("Content-Disposition"))
	}
	if hdr.Get("Cache-Control") == "" || hdr.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("缓存/来源策略头缺失: cc=%q rp=%q", hdr.Get("Cache-Control"), hdr.Get("Referrer-Policy"))
	}
	if got := fx.store.Peek(link.Token).Downloads; got != 0 {
		t.Fatalf("HEAD 不得消耗额度，Downloads=%d", got)
	}
	lastMod := hdr.Get("Last-Modified")

	// HEAD 单区间 ⇒ 206 + Content-Range/Content-Length。
	rec = fx.accessReq(http.MethodHead, link.Token, "bytes=2-5", "", "")
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("HEAD 单区间应 206，got %d", rec.Code)
	}
	if rec.Header().Get("Content-Length") != "4" || rec.Header().Get("Content-Range") != "bytes 2-5/10" {
		t.Fatalf("HEAD 206 头不符: len=%q cr=%q", rec.Header().Get("Content-Length"), rec.Header().Get("Content-Range"))
	}
	if got := fx.store.Peek(link.Token).Downloads; got != 0 {
		t.Fatalf("HEAD 206 不得消耗额度，Downloads=%d", got)
	}

	// HEAD 非法区间 ⇒ 416 + Content-Range: bytes */<size>。
	rec = fx.accessReq(http.MethodHead, link.Token, "bytes=99-", "", "")
	if rec.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("HEAD 非法区间应 416，got %d", rec.Code)
	}
	if rec.Header().Get("Content-Range") != "bytes */10" {
		t.Fatalf("416 Content-Range=%q", rec.Header().Get("Content-Range"))
	}

	// HEAD 多区间 ⇒ 206 + multipart/byteranges 的 boundary 头。
	rec = fx.accessReq(http.MethodHead, link.Token, "bytes=0-1,4-5", "", "")
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("HEAD 多区间应 206，got %d", rec.Code)
	}
	ct := rec.Header().Get("Content-Type")
	if !strings.HasPrefix(ct, "multipart/byteranges; boundary=") {
		t.Fatalf("HEAD 多区间 Content-Type=%q", ct)
	}

	// HEAD If-Range 失配（旧日期）⇒ 忽略 Range 回 200 全量。
	rec = fx.accessReq(http.MethodHead, link.Token, "bytes=2-5", time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat), "")
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Length") != "10" {
		t.Fatalf("HEAD If-Range 失配应 200 全量，got %d len=%q", rec.Code, rec.Header().Get("Content-Length"))
	}

	// GET 全量 ⇒ 200 + 内容；消耗 1 次额度。
	rec = fx.accessReq(http.MethodGet, link.Token, "", "", "")
	if rec.Code != http.StatusOK || rec.Body.String() != "0123456789" {
		t.Fatalf("GET 全量不符: code=%d body=%q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Content-Length") != "10" {
		t.Fatalf("GET 全量 Content-Length=%q", rec.Header().Get("Content-Length"))
	}
	if got := fx.store.Peek(link.Token).Downloads; got != 1 {
		t.Fatalf("GET 成功应消耗一次额度，Downloads=%d", got)
	}

	// GET 单区间 ⇒ 206 + 内容 "2345"。
	rec = fx.accessReq(http.MethodGet, link.Token, "bytes=2-5", "", "")
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "2345" {
		t.Fatalf("GET 单区间不符: code=%d body=%q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Content-Range") != "bytes 2-5/10" || rec.Header().Get("Content-Length") != "4" {
		t.Fatalf("GET 单区间头不符: cr=%q len=%q", rec.Header().Get("Content-Range"), rec.Header().Get("Content-Length"))
	}
	if got := fx.store.Peek(link.Token).Downloads; got != 2 {
		t.Fatalf("GET 单区间应消耗额度，Downloads=%d", got)
	}

	// GET 多区间 ⇒ 206 multipart/byteranges，逐段内容与 Content-Range 正确。
	rec = fx.accessReq(http.MethodGet, link.Token, "bytes=0-1,4-5", "", "")
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("GET 多区间应 206，got %d（%s）", rec.Code, rec.Body.String())
	}
	mediaType, params, perr := mime.ParseMediaType(rec.Header().Get("Content-Type"))
	if perr != nil || mediaType != "multipart/byteranges" || params["boundary"] == "" {
		t.Fatalf("多区间 Content-Type 不符: %q (%v)", rec.Header().Get("Content-Type"), perr)
	}
	mr := multipart.NewReader(rec.Body, params["boundary"])
	gotParts := 0
	for {
		part, nerr := mr.NextPart()
		if nerr == io.EOF {
			break
		}
		if nerr != nil {
			t.Fatalf("读 multipart 段: %v", nerr)
		}
		body, rerr := io.ReadAll(part)
		if rerr != nil {
			t.Fatalf("读段内容: %v", rerr)
		}
		wantCR := []string{"bytes 0-1/10", "bytes 4-5/10"}[gotParts]
		wantBody := []string{"01", "45"}[gotParts]
		if part.Header.Get("Content-Range") != wantCR || string(body) != wantBody {
			t.Fatalf("段 %d 不符: CR=%q body=%q", gotParts, part.Header.Get("Content-Range"), body)
		}
		gotParts++
	}
	if gotParts != 2 {
		t.Fatalf("多区间应有 2 段，got %d", gotParts)
	}
	if got := fx.store.Peek(link.Token).Downloads; got != 3 {
		t.Fatalf("GET 多区间应消耗额度，Downloads=%d", got)
	}

	// GET 非法区间 ⇒ 416 且**不消耗额度**。
	rec = fx.accessReq(http.MethodGet, link.Token, "bytes=99-", "", "")
	if rec.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("GET 非法区间应 416，got %d", rec.Code)
	}
	if rec.Header().Get("Content-Range") != "bytes */10" {
		t.Fatalf("GET 416 Content-Range=%q", rec.Header().Get("Content-Range"))
	}
	if got := fx.store.Peek(link.Token).Downloads; got != 3 {
		t.Fatalf("416 不得消耗额度，Downloads=%d", got)
	}

	// GET If-Range 匹配（Last-Modified 原值）⇒ 206。
	rec = fx.accessReq(http.MethodGet, link.Token, "bytes=2-5", lastMod, "")
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "2345" {
		t.Fatalf("If-Range 匹配应 206，got %d body=%q", rec.Code, rec.Body.String())
	}

	// GET If-Range 失配（旧日期）⇒ 忽略 Range 回 200 全量（不能回 206 造成拼接错乱）。
	rec = fx.accessReq(http.MethodGet, link.Token, "bytes=2-5", time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat), "")
	if rec.Code != http.StatusOK || rec.Body.String() != "0123456789" {
		t.Fatalf("If-Range 失配应回 200 全量，got %d body=%q", rec.Code, rec.Body.String())
	}

	// 开放尾区间与后缀区间。
	rec = fx.accessReq(http.MethodGet, link.Token, "bytes=8-", "", "")
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "89" {
		t.Fatalf("开放尾区间不符: code=%d body=%q", rec.Code, rec.Body.String())
	}
	rec = fx.accessReq(http.MethodGet, link.Token, "bytes=-3", "", "")
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "789" {
		t.Fatalf("后缀区间不符: code=%d body=%q", rec.Code, rec.Body.String())
	}
}

// TestHandleAccess_RejectionsAndPassword 覆盖访问校验各拒绝态与口令校验（失败不烧额度）。
func TestHandleAccess_RejectionsAndPassword(t *testing.T) {
	t.Parallel()
	fx := newShareAccessFixture(t)

	// 未知 token ⇒ 404。
	unknownRec := fx.accessReq(http.MethodGet, "does-not-exist", "", "", "")
	if unknownRec.Code != http.StatusNotFound {
		t.Fatalf("未知 token 应 404，got %d", unknownRec.Code)
	}

	// 已过期（TTL 为负）⇒ 404。
	expired := fx.createLink(Spec{
		Filename: "data.txt", TenantID: "alice", Rel: "user/data.txt", Volume: "main", Owner: "alice",
		TTL: -time.Minute,
	})
	if rec := fx.accessReq(http.MethodGet, expired.Token, "", "", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("过期链接 GET 应 404，got %d", rec.Code)
	}
	if rec := fx.accessReq(http.MethodHead, expired.Token, "", "", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("过期链接 HEAD 也必须 404（不得泄漏元数据），got %d", rec.Code)
	}

	// 口令保护：缺失/错误 401 且不消耗额度；头与查询参数两种正确途径均 200。
	hash, herr := HashSharePassword("secret")
	if herr != nil {
		t.Fatalf("HashSharePassword: %v", herr)
	}
	pw := fx.createLink(Spec{
		Filename: "data.txt", TenantID: "alice", Rel: "user/data.txt", Volume: "main", Owner: "alice",
		MaxDownloads: 5, PasswordHash: hash,
	})
	if rec := fx.accessReq(http.MethodGet, pw.Token, "", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("缺口令应 401，got %d", rec.Code)
	}
	if rec := fx.accessReq(http.MethodGet, pw.Token, "", "", "wrong"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("错误口令应 401，got %d", rec.Code)
	}
	if got := fx.store.Peek(pw.Token).Downloads; got != 0 {
		t.Fatalf("401 不得消耗额度，Downloads=%d", got)
	}
	// 查询参数 ?password= 兼容途径。
	qReq := httptest.NewRequest(http.MethodGet, "/s/"+pw.Token+"?password=secret", nil)
	qReq.SetPathValue("token", pw.Token)
	qRec := httptest.NewRecorder()
	fx.svc.HandleAccess(qRec, qReq)
	if qRec.Code != http.StatusOK || qRec.Body.String() != "0123456789" {
		t.Fatalf("?password= 正确口令应 200，got %d body=%q", qRec.Code, qRec.Body.String())
	}
	// 头部途径。
	if rec := fx.accessReq(http.MethodGet, pw.Token, "", "", "secret"); rec.Code != http.StatusOK {
		t.Fatalf("X-Share-Password 正确口令应 200，got %d", rec.Code)
	}
	if got := fx.store.Peek(pw.Token).Downloads; got != 2 {
		t.Fatalf("两次成功应计 2 次，Downloads=%d", got)
	}

	// 额度用尽 ⇒ 409（在 Range 校验与 HEAD 之前拒绝）。
	limited := fx.createLink(Spec{
		Filename: "data.txt", TenantID: "alice", Rel: "user/data.txt", Volume: "main", Owner: "alice",
		MaxDownloads: 1,
	})
	if rec := fx.accessReq(http.MethodGet, limited.Token, "", "", ""); rec.Code != http.StatusOK {
		t.Fatalf("首次应 200，got %d", rec.Code)
	}
	if rec := fx.accessReq(http.MethodGet, limited.Token, "", "", ""); rec.Code != http.StatusConflict {
		t.Fatalf("额度用尽应 409，got %d", rec.Code)
	}
	if rec := fx.accessReq(http.MethodHead, limited.Token, "", "", ""); rec.Code != http.StatusConflict {
		t.Fatalf("额度用尽的 HEAD 也应 409（不泄漏元数据），got %d", rec.Code)
	}

	// Rel 未在 user/ 桶下 ⇒ 404（纵深防御，防越桶引用）。
	evil := fx.createLink(Spec{
		Filename: "evil.txt", TenantID: "alice", Rel: "meta/checksums.json", Volume: "main", Owner: "alice",
	})
	if rec := fx.accessReq(http.MethodGet, evil.Token, "", "", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("非 user/ 前缀 Rel 应 404，got %d", rec.Code)
	}

	// 源文件已消失（解析失败）⇒ 410 fail-closed。
	gone := fx.createLink(Spec{
		Filename: "gone.txt", TenantID: "alice", Rel: "user/gone.txt", Volume: "main", Owner: "alice",
	})
	if rec := fx.accessReq(http.MethodGet, gone.Token, "", "", ""); rec.Code != http.StatusGone {
		t.Fatalf("源消失应 410，got %d（%s）", rec.Code, rec.Body.String())
	}

	// 一次性链接：第一次成功，之后链接已被消费（Peek 缺失）⇒ 404。
	one := fx.createLink(Spec{
		Filename: "data.txt", TenantID: "alice", Rel: "user/data.txt", Volume: "main", Owner: "alice",
		OneTime: true,
	})
	if rec := fx.accessReq(http.MethodGet, one.Token, "", "", ""); rec.Code != http.StatusOK {
		t.Fatalf("一次性链接首次应 200，got %d", rec.Code)
	}
	if rec := fx.accessReq(http.MethodGet, one.Token, "", "", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("一次性链接消费后应 404，got %d", rec.Code)
	}

	// 空 token（路径未带 token）⇒ 400。
	emptyRec := fx.accessReq(http.MethodGet, "", "", "", "")
	if emptyRec.Code != http.StatusBadRequest {
		t.Fatalf("缺 token 应 400，got %d", emptyRec.Code)
	}
}

// TestHandleRevoke_StatusAndAudit 覆盖撤销端点各状态码与审计。
func TestHandleRevoke_StatusAndAudit(t *testing.T) {
	t.Parallel()
	fx := newShareAccessFixture(t)

	var nilSvc *Service
	rec := httptest.NewRecorder()
	nilSvc.HandleRevoke(rec, httptest.NewRequest(http.MethodDelete, "/api/shares/x", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil 服务应 503，got %d", rec.Code)
	}

	revoke := func(svc *Service, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodDelete, "/api/shares/"+token, nil)
		if token != "" {
			req.SetPathValue("token", token)
		}
		rr := httptest.NewRecorder()
		svc.HandleRevoke(rr, req)
		return rr
	}
	if r := revoke(fx.svc, ""); r.Code != http.StatusBadRequest {
		t.Fatalf("缺 token 应 400，got %d", r.Code)
	}
	if r := revoke(fx.svc, "ghost"); r.Code != http.StatusNotFound {
		t.Fatalf("未知 token 应 404，got %d", r.Code)
	}

	link := fx.createLink(Spec{
		Filename: "data.txt", TenantID: "alice", Rel: "user/data.txt", Volume: "main", Owner: "alice",
	})
	// 以 alice 身份撤销：200 + 审计 + 链接消失；重复撤销 404。
	req := httptest.NewRequest(http.MethodDelete, "/api/shares/"+link.Token, nil)
	req.SetPathValue("token", link.Token)
	req = req.WithContext(authn.WithActor(req.Context(), "alice"))
	rr := httptest.NewRecorder()
	fx.svc.HandleRevoke(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("撤销应 200，got %d（%s）", rr.Code, rr.Body.String())
	}
	if fx.store.Peek(link.Token) != nil {
		t.Fatal("撤销后链接应消失")
	}
	if len(fx.audits) != 1 {
		t.Fatalf("撤销应记一条审计，got %d", len(fx.audits))
	}
	ev := fx.audits[0]
	if ev.Action != "share_revoke" || ev.ObjectType != "share" || ev.Object != link.Token || ev.Result != ResultSuccess {
		t.Fatalf("审计记录不符: %+v", ev)
	}
	if r := revoke(fx.svc, link.Token); r.Code != http.StatusNotFound {
		t.Fatalf("重复撤销应 404，got %d", r.Code)
	}
}

// TestShareTTLString_UnmarshalJSON：字符串与数字两种写法兼容，非法输入报错。
func TestShareTTLString_UnmarshalJSON(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		raw     string
		want    string
		wantErr bool
	}{
		{"string_number", `"7"`, "7", false},
		{"bare_number", `7`, "7", false},
		{"empty_string", `""`, "", false},
		{"null", `null`, "", false},
		{"invalid_ident", `abc`, "", true},
		{"object", `{}`, "", true},
		{"bad_string_escape", `"7`, "", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var got shareTTLString
			err := json.Unmarshal([]byte(c.raw), &got)
			if (err != nil) != c.wantErr {
				t.Fatalf("Unmarshal(%s) err=%v wantErr=%v", c.raw, err, c.wantErr)
			}
			if !c.wantErr && string(got) != c.want {
				t.Fatalf("Unmarshal(%s)=%q want %q", c.raw, got, c.want)
			}
		})
	}
}

// TestShareRoutes_Shape：路由表数据化形状与两端分类（R38）。
func TestShareRoutes_Shape(t *testing.T) {
	t.Parallel()
	if RoutePrefix != "/api" {
		t.Fatalf("RoutePrefix=%q want /api", RoutePrefix)
	}
	called := 0
	h := func(http.ResponseWriter, *http.Request) { called++ }
	routes := Routes(Endpoints{Create: h, List: h, Revoke: h})
	if len(routes) != 3 {
		t.Fatalf("应有 3 条路由，got %d", len(routes))
	}
	want := []struct{ method, path string }{
		{http.MethodPost, "/shares"},
		{http.MethodGet, "/shares"},
		{http.MethodDelete, "/shares/{token}"},
	}
	for i, r := range routes {
		if r.Method != want[i].method || r.Path != want[i].path {
			t.Fatalf("路由 %d 不符: %s %s", i, r.Method, r.Path)
		}
		if r.Local != router.ClassTunnel {
			t.Fatalf("路由 %d 隧道内层应为 ClassTunnel，got %v", i, r.Local)
		}
		if r.H == nil {
			t.Fatalf("路由 %d handler 不得为 nil", i)
		}
		r.H(httptest.NewRecorder(), httptest.NewRequest(r.Method, r.Path, nil))
	}
	if routes[0].Server != router.ClassUser || routes[1].Server != router.ClassReader || routes[2].Server != router.ClassUser {
		t.Fatalf("两端分类不符: %v %v %v", routes[0].Server, routes[1].Server, routes[2].Server)
	}
	if called != 3 {
		t.Fatalf("路由 handler 应可调用，called=%d", called)
	}
}
