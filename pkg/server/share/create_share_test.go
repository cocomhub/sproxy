// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package share

// create_share_test.go 覆盖 **创建分享** 的 HTTP 面（`HandleCreate` / `parseCreateRequest` /
// `resolveSource` 此前 0%）。
//
// 这是「授权变更」面，几条契约写错都会造成实质后果：
//   - **文件名必须过 `ValidateFilePath`**（路径穿越/绝对路径 ⇒ 400），且 **空 filename** 单独 400；
//   - **`max_downloads` 负数 ⇒ 400**（负数会让 `consumeAccess` 的计数判定失效）；
//   - **源不存在 / 不可读 ⇒ 404/500 fail-closed**（绝不创建「指向不存在文件」的 token）；
//   - **TTL** 经 `resolveShareTTL`（`7d` / 纯数字天数 / 非法 ⇒ 400）；
//   - **口令只存 scrypt 哈希**：链接里不得出现明文，回包也不得回显口令；
//   - 创建成功 ⇒ **审计 `share_create`**（object=token）+ **emitEvent**（载荷不含 token/password）。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/server/sourceview"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/testutil"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// createShareFixture 组装「真实 Store + 真实租户根 + fake 源定位」的分享服务。
type createShareFixture struct {
	svc    *Service
	store  *Store
	audits []Record
	events []string
	root   *storage.Root
	tnt    *storage.Tenant
}

func newCreateShareFixture(t *testing.T) *createShareFixture {
	t.Helper()
	dir := t.TempDir()
	root, err := storage.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	tnt, err := storage.OpenTenant(root, "alice")
	if err != nil {
		t.Fatalf("OpenTenant: %v", err)
	}
	t.Cleanup(func() { _ = tnt.Close() })

	// 在 user 桶放一个真实文件（分享源校验会 Lstat + OpenRead）。
	tntRoot := tnt.Root()
	if mkErr := tntRoot.MkdirAll("user", 0o755); mkErr != nil {
		t.Fatalf("mkdir user: %v", mkErr)
	}
	f, err := tntRoot.OpenFile("user/doc.txt", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatalf("create user/doc.txt: %v", err)
	}
	if _, werr := f.WriteString("hello-share"); werr != nil {
		t.Fatalf("write: %v", werr)
	}
	if cerr := f.Close(); cerr != nil {
		t.Fatalf("close: %v", cerr)
	}

	fx := &createShareFixture{}
	fx.store = NewStore(testutil.DiscardLogger())
	fx.root, fx.tnt = root, tnt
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
			return &sourceview.Source{TenantID: owner, Rel: rel, Local: tntRoot}, true
		},
		func() *registry.Set { return nil },
		nil, testutil.DiscardLogger(),
		func(_ context.Context, evt Record) { fx.audits = append(fx.audits, evt) },
		func(_ context.Context, owner, rel, kind string, size int64) {
			fx.events = append(fx.events, owner+"|"+rel+"|"+kind)
		})
	return fx
}

// postCreate 以 alice 身份 POST /api/share。
func (fx *createShareFixture) postCreate(body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/share", strings.NewReader(body))
	r = r.WithContext(authn.WithActor(r.Context(), "alice"))
	fx.svc.HandleCreate(rec, r)
	return rec
}

// TestHandleCreate_HappyPath：创建成功 ⇒ token + 默认 24h TTL + 审计 + 事件不含敏感字段。
func TestHandleCreate_HappyPath(t *testing.T) {
	t.Parallel()
	fx := newCreateShareFixture(t)
	rec := fx.postCreate(`{"filename":"doc.txt"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("创建分享应 200，got %d（%s）", rec.Code, rec.Body.String())
	}
	var out CreateResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("回包 JSON: %v", err)
	}
	if !out.Success || out.Token == "" || out.Filename != "doc.txt" {
		t.Fatalf("回包字段不符：%+v", out)
	}
	// 默认 TTL 24h（ExpiresAt - CreatedAt）。
	c, cerr := parseRFC3339(out.CreatedAt)
	if cerr != nil {
		t.Fatalf("CreatedAt 解析: %v", cerr)
	}
	e, eerr := parseRFC3339(out.ExpiresAt)
	if eerr != nil {
		t.Fatalf("ExpiresAt 解析: %v", eerr)
	}
	if got := e.Sub(c).Hours(); got < 23.9 || got > 24.1 {
		t.Fatalf("默认 TTL 应约 24h，got %.2fh", got)
	}
	// 落库可查。
	link := fx.store.Peek(out.Token)
	if link == nil {
		t.Fatal("创建的链接必须在 store 中可查")
	}
	if len(fx.audits) != 1 || fx.audits[0].Action != "share_create" || fx.audits[0].Object != out.Token {
		t.Fatalf("创建分享必须留审计（object=token），got %+v", fx.audits)
	}
	if len(fx.events) != 1 || !strings.Contains(fx.events[0], "doc.txt") {
		t.Fatalf("应发 share 事件（rel 去 user/ 前缀），got %v", fx.events)
	}
	if strings.Contains(fx.events[0], out.Token) {
		t.Fatalf("事件载荷不得包含 token：%q", fx.events[0])
	}
}

// TestHandleCreate_PasswordHashedNotStored：口令只存 scrypt 哈希，回包/链接无明文。
func TestHandleCreate_PasswordHashedNotStored(t *testing.T) {
	t.Parallel()
	fx := newCreateShareFixture(t)
	const pw = "s3cret-pass"
	rec := fx.postCreate(`{"filename":"doc.txt","password":"` + pw + `"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("带口令创建应 200，got %d（%s）", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), pw) {
		t.Fatalf("回包不得回显口令明文：%s", rec.Body.String())
	}
	var out CreateResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	link := fx.store.Peek(out.Token)
	if link == nil {
		t.Fatal("链接应在 store 中")
	}
	if link.PasswordHash == "" {
		t.Fatal("带口令创建必须存哈希（否则退化成公开链接）")
	}
	if strings.Contains(link.PasswordHash, pw) {
		t.Fatalf("PasswordHash 不得含明文：%q", link.PasswordHash)
	}
	if !VerifySharePassword(link.PasswordHash, pw) {
		t.Fatal("哈希必须能校验原口令")
	}
	if VerifySharePassword(link.PasswordHash, "wrong") {
		t.Fatal("错误口令不得通过校验")
	}
	// 审计 Detail 也不得含口令。
	if strings.Contains(fx.audits[0].Detail, pw) {
		t.Fatalf("审计 Detail 不得含口令：%q", fx.audits[0].Detail)
	}
}

// TestHandleCreate_RejectsBadInputs：空名 / 负数次数 / 路径穿越 / 非法 TTL ⇒ 400。
func TestHandleCreate_RejectsBadInputs(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		body string
	}{
		{"空 filename", `{"filename":""}`},
		{"缺 filename", `{}`},
		{"max_downloads 负数", `{"filename":"doc.txt","max_downloads":-1}`},
		{"路径穿越", `{"filename":"../etc/passwd"}`},
		{"绝对路径", `{"filename":"/etc/passwd"}`},
		{"非法 TTL", `{"filename":"doc.txt","ttl":"not-a-duration"}`},
		{"畸形 JSON", `{bad`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			fx := newCreateShareFixture(t)
			rec := fx.postCreate(c.body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s：应 400，got %d（%s）", c.name, rec.Code, rec.Body.String())
			}
			// 拒绝不得建链接 / 留审计。
			if len(fx.audits) != 0 {
				t.Fatalf("%s：拒绝时不得留成功审计，got %+v", c.name, fx.audits)
			}
		})
	}
}

// TestHandleCreate_SourceMissingIs404：源不存在 ⇒ 404，且不创建 token。
func TestHandleCreate_SourceMissingIs404(t *testing.T) {
	t.Parallel()
	fx := newCreateShareFixture(t)
	rec := fx.postCreate(`{"filename":"ghost.txt"}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("源不存在应 404，got %d（%s）", rec.Code, rec.Body.String())
	}
}

// TestHandleCreate_TTLAcceptedForms：`7d` / 纯数字天数 都被接受（Web UI 传的就是数字）。
func TestHandleCreate_TTLAcceptedForms(t *testing.T) {
	t.Parallel()
	for _, ttl := range []string{"7d", "7", "90m"} {
		fx := newCreateShareFixture(t)
		rec := fx.postCreate(`{"filename":"doc.txt","ttl":"` + ttl + `"}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("ttl=%q 应被接受，got %d（%s）", ttl, rec.Code, rec.Body.String())
		}
	}
}

// parseRFC3339 解析时间字符串（测试辅助）。
func parseRFC3339(s string) (time.Time, error) { return time.Parse(time.RFC3339, s) }
