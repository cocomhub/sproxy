// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// write_outcome_test.go 钉住 `POST /upload` 的**成功语义可机器判定**（2026-12-04）。
//
// 历史缺口：三种成功只靠中文 Message 区分（`文件上传成功` / `文件已上传成功`），而
// **「覆盖」与「新建」的文案完全相同** ⇒ 客户端/UI 既无法区分，也只能解析文案才知道
// 「是否真的传了字节」——正是本项目禁止的「判定绑文案」。本片在响应里加 `outcome`。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestUpload_OutcomeCreatedForNewFile 新文件 ⇒ outcome=created。
func TestUpload_OutcomeCreatedForNewFile(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()

	body := []byte("brand-new")
	rr := env.upload(t, "alice", "new.txt", body, sha256Hex(body), 0)
	if rr.Code != http.StatusOK {
		t.Fatalf("上传应 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if got := uploadOutcome(t, rr); got != UploadOutcomeCreated {
		t.Fatalf("新文件 outcome=%q want %q", got, UploadOutcomeCreated)
	}
}

// TestUpload_OutcomeUnchangedForIdempotentRetry 同名同 checksum 重传 ⇒ outcome=unchanged（未写盘）。
func TestUpload_OutcomeUnchangedForIdempotentRetry(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()

	body := []byte("same-content")
	sum := sha256Hex(body)
	if rr := env.upload(t, "alice", "same.txt", body, sum, 0); rr.Code != http.StatusOK {
		t.Fatalf("首次上传应 200, got %d", rr.Code)
	}
	rr := env.upload(t, "alice", "same.txt", body, sum, 0)
	if rr.Code != http.StatusOK {
		t.Fatalf("幂等重传应 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if got := uploadOutcome(t, rr); got != UploadOutcomeUnchanged {
		t.Fatalf("幂等命中 outcome=%q want %q（旧版与新建同文案，只能靠它判定）", got, UploadOutcomeUnchanged)
	}
}

// TestUpload_OutcomeReplacedForVersionedOverwrite versioning 开启 + 内容不同 ⇒ outcome=replaced。
func TestUpload_OutcomeReplacedForVersionedOverwrite(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()
	env.versioningEnabled = true

	body1 := []byte("v1-content")
	body2 := []byte("v2-content-different")
	if rr := env.upload(t, "alice", "doc.txt", body1, sha256Hex(body1), 0); rr.Code != http.StatusOK {
		t.Fatalf("首次上传应 200, got %d: %s", rr.Code, rr.Body.String())
	}
	rr := env.upload(t, "alice", "doc.txt", body2, sha256Hex(body2), 0)
	if rr.Code != http.StatusOK {
		t.Fatalf("版本化覆盖应 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if got := uploadOutcome(t, rr); got != UploadOutcomeReplaced {
		t.Fatalf("覆盖写 outcome=%q want %q", got, UploadOutcomeReplaced)
	}
}

// TestUpload_OutcomeAlwaysPresentAndMachineReadable 成功响应必须带 outcome 且取值在枚举内
// （空值会让客户端只能回落解析中文文案）。
func TestUpload_OutcomeAlwaysPresentAndMachineReadable(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()

	body := []byte("enum-check")
	rr := env.upload(t, "alice", "enum.txt", body, sha256Hex(body), 0)
	got := uploadOutcome(t, rr)
	switch got {
	case UploadOutcomeCreated, UploadOutcomeReplaced, UploadOutcomeUnchanged:
	default:
		t.Fatalf("outcome=%q 不在枚举内（created/replaced/unchanged）", got)
	}
}

// uploadOutcome 从响应体解出 outcome 字段（缺失即空串，由调用方断言）。
func uploadOutcome(t *testing.T, rr *httptest.ResponseRecorder) string {
	t.Helper()
	var resp map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析响应体: %v", err)
	}
	s, _ := resp["outcome"].(string)
	return s
}

// TestUpload_ExplicitVolume_IdenticalResendIsIdempotent 显式 `?volume=` 下同名同 checksum 重传
// 必须仍是**幂等成功**（outcome=unchanged），不得被唯一性检查判 409。
//
// 背景（2026-12-04）：`?volume=` 的语义是「目标卷限定」，不是「必须新文件」。此前显式卷整段
// 跳过重复检测 ⇒ 重试被 409（`目标卷 "main" 已存在同名文件`）。而 Web UI **必须**带具体卷
// （聚合视图无法确定目标）⇒ 幂等能力在唯一 UI 上不可达。
func TestUpload_ExplicitVolume_IdenticalResendIsIdempotent(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableVolumes(t, "main")
	env.enableWriteDefaults()

	body := []byte("explicit-volume-same")
	sum := sha256Hex(body)
	upload := func() *httptest.ResponseRecorder {
		req := uploadReq(t, "alice", "ev.txt", body, sum, 0)
		req.URL.RawQuery = "volume=main"
		rr := httptest.NewRecorder()
		env.svc.Upload(rr, req)
		return rr
	}
	if rr := upload(); rr.Code != http.StatusOK {
		t.Fatalf("首次上传应 200, got %d: %s", rr.Code, rr.Body.String())
	}
	rr := upload()
	if rr.Code != http.StatusOK {
		t.Fatalf("显式卷下同名同内容重传应 200（幂等），got %d: %s", rr.Code, rr.Body.String())
	}
	if got := uploadOutcome(t, rr); got != UploadOutcomeUnchanged {
		t.Fatalf("显式卷幂等重传 outcome=%q want %q", got, UploadOutcomeUnchanged)
	}
}

// TestUpload_ExplicitVolume_VersionedOverwriteReplaces 显式 `?volume=` + versioning 开启时，
// 内容不同必须是**版本化覆盖**（outcome=replaced），而不是 409。
func TestUpload_ExplicitVolume_VersionedOverwriteReplaces(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableVolumes(t, "main")
	env.enableWriteDefaults()
	env.versioningEnabled = true

	upload := func(body []byte) *httptest.ResponseRecorder {
		req := uploadReq(t, "alice", "ev2.txt", body, sha256Hex(body), 0)
		req.URL.RawQuery = "volume=main"
		rr := httptest.NewRecorder()
		env.svc.Upload(rr, req)
		return rr
	}
	if rr := upload([]byte("ev-v1")); rr.Code != http.StatusOK {
		t.Fatalf("首次上传应 200, got %d: %s", rr.Code, rr.Body.String())
	}
	rr := upload([]byte("ev-v2-different"))
	if rr.Code != http.StatusOK {
		t.Fatalf("显式卷下 versioning 覆盖应 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if got := uploadOutcome(t, rr); got != UploadOutcomeReplaced {
		t.Fatalf("显式卷版本化覆盖 outcome=%q want %q", got, UploadOutcomeReplaced)
	}
}

// TestMkdir_OutcomeDistinguishesCreatedFromExisting `MkdirAll` 幂等 ⇒ 必须区分「真建了」与
// 「本来就有」，否则界面在用户复用一个已有目录名时声称「已创建」。
func TestMkdir_OutcomeDistinguishesCreatedFromExisting(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableVolumes(t, "main")
	env.enableWriteDefaults()

	rr := env.post("alice", "/mkdir?dirname=mk1&volume=main")
	if rr.Code != http.StatusOK {
		t.Fatalf("首次 mkdir 应 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if got := uploadOutcome(t, rr); got != UploadOutcomeCreated {
		t.Fatalf("首次 mkdir outcome=%q want %q", got, UploadOutcomeCreated)
	}
	// 第二次同路径：MkdirAll 幂等 ⇒ unchanged，且文案不得声称「已创建」。
	rr = env.post("alice", "/mkdir?dirname=mk1&volume=main")
	if rr.Code != http.StatusOK {
		t.Fatalf("重复 mkdir 应 200（幂等）, got %d: %s", rr.Code, rr.Body.String())
	}
	if got := uploadOutcome(t, rr); got != UploadOutcomeUnchanged {
		t.Fatalf("重复 mkdir outcome=%q want %q", got, UploadOutcomeUnchanged)
	}
	var resp map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析: %v", err)
	}
	if msg, _ := resp["message"].(string); strings.Contains(msg, "已创建") {
		t.Fatalf("目录已存在时文案不得声称「已创建」: %q", msg)
	}
}

// TestRename_OutcomeDistinguishesNoOp 源=目标的重命名必须标 `unchanged`（历史只靠中文文案区分）。
func TestRename_OutcomeDistinguishesNoOp(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()

	body := []byte("rename-me")
	sum := sha256Hex(body)
	if rr := env.upload(t, "alice", "rn.txt", body, sum, 0); rr.Code != http.StatusOK {
		t.Fatalf("上传应 200, got %d", rr.Code)
	}
	// 同源同目标 ⇒ 短路成功：outcome=unchanged，且**未发生改名**。
	req := httptest.NewRequest("POST", "/rename?from=rn.txt&to=rn.txt", nil)
	req.Header.Set(headerFileChecksum, sum)
	req.Header.Set("X-Test-Actor", "alice")
	rr := httptest.NewRecorder()
	env.svc.Rename(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("同源同目标重命名应 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if got := uploadOutcome(t, rr); got != RenameOutcomeUnchanged {
		t.Fatalf("同源同目标 outcome=%q want %q", got, RenameOutcomeUnchanged)
	}
	// 真正改名 ⇒ renamed。
	req2 := httptest.NewRequest("POST", "/rename?from=rn.txt&to=rn2.txt", nil)
	req2.Header.Set(headerFileChecksum, sum)
	req2.Header.Set("X-Test-Actor", "alice")
	rr2 := httptest.NewRecorder()
	env.svc.Rename(rr2, req2)
	if rr2.Code != http.StatusOK {
		t.Fatalf("改名应 200, got %d: %s", rr2.Code, rr2.Body.String())
	}
	if got := uploadOutcome(t, rr2); got != RenameOutcomeRenamed {
		t.Fatalf("改名 outcome=%q want %q", got, RenameOutcomeRenamed)
	}
}

// TestDelete_OutcomeDistinguishesAbsent 单条删除对不存在的文件是 **404**（不伪造成「已删除」）；
// 批量族用 `AllowMissing` 幂等成功，并以 `outcome=absent` 明确「本来就不存在」。
func TestDelete_OutcomeDistinguishesAbsent(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()

	body := []byte("delete-me")
	sum := sha256Hex(body)
	if rr := env.upload(t, "alice", "del.txt", body, sum, 0); rr.Code != http.StatusOK {
		t.Fatalf("上传应 200, got %d", rr.Code)
	}
	del := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/delete?filename=del.txt", nil)
		req.Header.Set(headerFileChecksum, sum)
		req.Header.Set("X-Test-Actor", "alice")
		rr := httptest.NewRecorder()
		env.svc.Delete(rr, req)
		return rr
	}
	rr := del()
	if rr.Code != http.StatusOK {
		t.Fatalf("首次删除应 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if got := uploadOutcome(t, rr); got != DeleteOutcomeDeleted {
		t.Fatalf("首次删除 outcome=%q want %q", got, DeleteOutcomeDeleted)
	}
	// 单条族：已不存在 ⇒ 404（不谎称「已删除」）。
	if rr = del(); rr.Code != http.StatusNotFound {
		t.Fatalf("删除不存在的文件应 404, got %d: %s", rr.Code, rr.Body.String())
	}

	// 批量族：AllowMissing ⇒ 幂等成功，且 outcome=absent（机器可判定）。
	batch := `{"files":[{"filename":"del.txt","checksum":"` + sum + `"}]}`
	req := httptest.NewRequest("POST", "/api/batch/delete", strings.NewReader(batch))
	req.Header.Set("X-Test-Actor", "alice")
	rrc := httptest.NewRecorder()
	env.svc.BatchDelete(rrc, req)
	if rrc.Code != http.StatusOK {
		t.Fatalf("批量删除应 200, got %d: %s", rrc.Code, rrc.Body.String())
	}
	var resp BatchResponse
	if err := json.Unmarshal(rrc.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析批量响应: %v", err)
	}
	if len(resp.Results) != 1 || !resp.Results[0].Success {
		t.Fatalf("缺失文件在批量族应幂等成功, got %+v", resp.Results)
	}
	if resp.Results[0].Outcome != DeleteOutcomeAbsent {
		t.Fatalf("批量删除缺失项 outcome=%q want %q", resp.Results[0].Outcome, DeleteOutcomeAbsent)
	}
}
