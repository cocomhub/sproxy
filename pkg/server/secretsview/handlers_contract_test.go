// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretsview

// handlers_contract_test.go 覆盖 **import / list / export / delete** 四个 handler 与
// 审计契约（此前 import 0%、export 17.6%、list 27.3%、delete 51.7%）。
//
// 这些路径的安全语义：
//   - **import** 只接受 64 位小写 hex（防把任意纯文本当密钥写入）；空值/非法值 ⇒ 400；
//   - **list** 空集合必须是 `[]` 不是 `null`（前端按数组消费）；
//   - **export** 是明文外泄点：不存在 ⇒ 404、非法名 ⇒ 400，**失败必须留审计**且
//     Detail **只写状态码**（审计条目的低权限可读面不能扩散 secret 值）；
//   - **delete** 不存在必须 fail-closed（404，不静默 200）。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/authn"
)

// secretAuditSink 捕获审计事件，供断言「有没有留痕 / Detail 有没有泄密」。
type secretAuditSink struct {
	events []Event
}

func (a *secretAuditSink) attach(s *Service) {
	s.SetEventSink(func(_ context.Context, evt Event) { a.events = append(a.events, evt) })
}

func (a *secretAuditSink) reset() { a.events = nil }

// secretReq 构造带 actor（与可选 path 参数）的请求。
func secretReq(method, target, body, actor, pathName string) *http.Request {
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, target, nil)
	} else {
		r = httptest.NewRequest(method, target, strings.NewReader(body))
	}
	if pathName != "" {
		r.SetPathValue("name", pathName)
	}
	return r.WithContext(authn.WithActor(r.Context(), actor))
}

// createSecret 经 handler 建一个随机 secret，返回明文值（供 export 断言）。
func createSecret(t *testing.T, s *Service, name string) string {
	t.Helper()
	rec := httptest.NewRecorder()
	s.HandleCreateSecret(rec, secretReq(http.MethodPost, "/api/secrets",
		`{"name":"`+name+`","mode":"random"}`, "alice", ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("建 secret %q 失败：%d %s", name, rec.Code, rec.Body.String())
	}
	var out SecretCreateResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("回包 JSON: %v", err)
	}
	if len(out.Value) != 64 {
		t.Fatalf("random secret 应为 64 hex 字符，got %d", len(out.Value))
	}
	return out.Value
}

// TestHandleCreateSecret_ImportMode：合法 64-hex 可导入且可读回；非法/空值 ⇒ 400 + 审计。
func TestHandleCreateSecret_ImportMode(t *testing.T) {
	t.Parallel()
	const valid = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	t.Run("合法导入并可 export 读回", func(t *testing.T) {
		t.Parallel()
		s := newSecretTestService(t)
		sink := &secretAuditSink{}
		sink.attach(s)
		rec := httptest.NewRecorder()
		s.HandleCreateSecret(rec, secretReq(http.MethodPost, "/api/secrets",
			`{"name":"imp-ok","mode":"import","value":"`+valid+`"}`, "alice", ""))
		if rec.Code != http.StatusOK {
			t.Fatalf("导入应 200，got %d %s", rec.Code, rec.Body.String())
		}
		var out SecretCreateResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("回包 JSON: %v", err)
		}
		if out.Origin != "import" {
			t.Fatalf("默认 origin 应为 import，got %q", out.Origin)
		}
		// 导入值必须可读回（覆盖写语义：与 random 同落盘路径）。
		exportRec := httptest.NewRecorder()
		s.HandleExportSecret(exportRec, secretReq(http.MethodGet, "/api/secrets/imp-ok", "", "alice", "imp-ok"))
		if exportRec.Code != http.StatusOK {
			t.Fatalf("export 应 200，got %d", exportRec.Code)
		}
		var got SecretCreateResponse
		_ = json.Unmarshal(exportRec.Body.Bytes(), &got)
		if got.Value != valid {
			t.Fatalf("读回值 = %q，want 导入值", got.Value)
		}
		if len(sink.events) < 2 {
			t.Fatalf("导入与导出都应留审计，got %d 条", len(sink.events))
		}
	})

	t.Run("空值与非法值都拒绝", func(t *testing.T) {
		t.Parallel()
		for _, c := range []struct{ name, body string }{
			{"空值", `{"name":"imp-empty","mode":"import","value":""}`},
			{"非 hex", `{"name":"imp-bad","mode":"import","value":"not-a-hex-default"}`},
			{"大写 hex", `{"name":"imp-upper","mode":"import","value":"` + strings.ToUpper(valid) + `"}`},
		} {
			s := newSecretTestService(t)
			sink := &secretAuditSink{}
			sink.attach(s)
			rec := httptest.NewRecorder()
			s.HandleCreateSecret(rec, secretReq(http.MethodPost, "/api/secrets", c.body, "alice", ""))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s：应 400，got %d %s", c.name, rec.Code, rec.Body.String())
			}
			// 不得落盘（拒绝必须是真拒绝，不能「写了再报错」）。
			listRec := httptest.NewRecorder()
			s.HandleListSecrets(listRec, secretReq(http.MethodGet, "/api/secrets", "", "alice", ""))
			if strings.Contains(listRec.Body.String(), "imp-") {
				t.Fatalf("%s：拒绝后不得有 secret 落盘，got %s", c.name, listRec.Body.String())
			}
		}
	})

	t.Run("未知 mode 400", func(t *testing.T) {
		t.Parallel()
		s := newSecretTestService(t)
		rec := httptest.NewRecorder()
		s.HandleCreateSecret(rec, secretReq(http.MethodPost, "/api/secrets",
			`{"name":"x","mode":"bogus","value":"`+valid+`"}`, "alice", ""))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("未知 mode 应 400，got %d", rec.Code)
		}
	})
}

// TestHandleListSecrets_EmptyIsArrayNotNull：空集合是 `[]`，不是 `null`。
func TestHandleListSecrets_EmptyIsArrayNotNull(t *testing.T) {
	t.Parallel()
	s := newSecretTestService(t)
	rec := httptest.NewRecorder()
	s.HandleListSecrets(rec, secretReq(http.MethodGet, "/api/secrets", "", "alice", ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("list 应 200，got %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), `"secrets":null`) {
		t.Fatalf("空集合不得序列化为 null：%s", rec.Body.String())
	}
	var out SecretsListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("回包 JSON: %v", err)
	}
	if out.Secrets == nil || len(out.Secrets) != 0 {
		t.Fatalf("空列表应为非 nil 空切片，got %#v", out.Secrets)
	}
}

// TestHandleListSecrets_SortedWithItems：建两个 secret 后列表为升序数组。
func TestHandleListSecrets_SortedWithItems(t *testing.T) {
	t.Parallel()
	s := newSecretTestService(t)
	createSecret(t, s, "zeta")
	createSecret(t, s, "alpha")
	rec := httptest.NewRecorder()
	s.HandleListSecrets(rec, secretReq(http.MethodGet, "/api/secrets", "", "alice", ""))
	var out SecretsListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("回包 JSON: %v", err)
	}
	if len(out.Secrets) != 2 || out.Secrets[0] != "alpha" || out.Secrets[1] != "zeta" {
		t.Fatalf("列表应为排序后 [alpha zeta]，got %v", out.Secrets)
	}
}

// TestHandleExportSecret_ErrorMatrixAndAudit：404 / 400 都要留审计且**不泄露 secret 值**。
func TestHandleExportSecret_ErrorMatrixAndAudit(t *testing.T) {
	t.Parallel()
	s := newSecretTestService(t)
	sink := &secretAuditSink{}
	sink.attach(s)
	secretValue := createSecret(t, s, "existing")
	sink.reset()

	t.Run("不存在 → 404 + 失败审计", func(t *testing.T) {
		rec := httptest.NewRecorder()
		s.HandleExportSecret(rec, secretReq(http.MethodGet, "/api/secrets/ghost", "", "alice", "ghost"))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("不存在的 secret 应 404，got %d", rec.Code)
		}
		if len(sink.events) != 1 || sink.events[0].Action != "secret_export" || sink.events[0].Result != auditResultError {
			t.Fatalf("导出失败必须留审计（action=secret_export, result=error），got %+v", sink.events)
		}
		// Detail 只写状态码，绝不写入 secret 值。
		if strings.Contains(sink.events[0].Detail, secretValue) {
			t.Fatalf("审计 Detail 不得包含 secret 值：%q", sink.events[0].Detail)
		}
	})

	t.Run("非法名（路径穿越）→ 400", func(t *testing.T) {
		sink.reset()
		rec := httptest.NewRecorder()
		s.HandleExportSecret(rec, secretReq(http.MethodGet, "/api/secrets/..", "", "alice", "../escape"))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("非法 secret 名应 400，got %d", rec.Code)
		}
		if len(sink.events) != 1 || sink.events[0].Result != auditResultError {
			t.Fatalf("非法名导出必须留失败审计，got %+v", sink.events)
		}
	})
}

// TestHandleDeleteSecret_FailClosedAndSuccess：不存在 fail-closed（404）；存在删后读回 404。
func TestHandleDeleteSecret_FailClosedAndSuccess(t *testing.T) {
	t.Parallel()
	s := newSecretTestService(t)
	sink := &secretAuditSink{}
	sink.attach(s)
	createSecret(t, s, "to-delete")
	sink.reset()

	// 不存在 ⇒ 404（不得静默 200）。
	rec := httptest.NewRecorder()
	s.HandleDeleteSecret(rec, secretReq(http.MethodDelete, "/api/secrets/ghost", "", "alice", "ghost"))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("删除不存在的 secret 必须 404（fail-closed），got %d", rec.Code)
	}
	if len(sink.events) != 1 || sink.events[0].Action != "secret_delete" || sink.events[0].Result != auditResultError {
		t.Fatalf("删除失败必须留审计，got %+v", sink.events)
	}

	// 存在 ⇒ 200 + 留成功审计 + 之后 export 404。
	sink.reset()
	rec = httptest.NewRecorder()
	s.HandleDeleteSecret(rec, secretReq(http.MethodDelete, "/api/secrets/to-delete", "", "alice", "to-delete"))
	if rec.Code != http.StatusOK {
		t.Fatalf("删除应 200，got %d %s", rec.Code, rec.Body.String())
	}
	if len(sink.events) != 1 || sink.events[0].Result != auditResultSuccess {
		t.Fatalf("删除成功应留成功审计，got %+v", sink.events)
	}
	exportRec := httptest.NewRecorder()
	s.HandleExportSecret(exportRec, secretReq(http.MethodGet, "/api/secrets/to-delete", "", "alice", "to-delete"))
	if exportRec.Code != http.StatusNotFound {
		t.Fatalf("删除后 export 应 404，got %d", exportRec.Code)
	}
}

// TestReadOwnerDefaultSecret_InvalidOwnerFailsClosed：非法 owner 必须 fail-closed。
func TestReadOwnerDefaultSecret_InvalidOwnerFailsClosed(t *testing.T) {
	t.Parallel()
	// 未装配默认根 ⇒ 哨兵（已有用例覆盖 nil set）；这里补「非法 owner 在根可用时」。
	if _, err := ReadOwnerDefaultSecret(context.Background(), nil, "../evil", "s", nil); err == nil {
		t.Fatal("非法 owner 必须报错（fail-closed）")
	}
}
