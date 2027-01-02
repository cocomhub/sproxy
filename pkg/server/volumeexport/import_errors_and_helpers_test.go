// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumeexport

// import_errors_and_helpers_test.go 补齐导入错误分类/配额跳过/覆盖回退分支与访问器：
//   - volumeExportSource 访问器（RelName/VolName/Size）；
//   - ledgerGetVolume：无卷维度回落 Get、有卷维度走 GetInVolume、vol 空仍走 Get；
//   - isConflictError/isQuotaError（nil/非 HTTP/包装/各状态码）与 importQuotaSkip；
//   - resolveWriteError / retryOverwrite 的跳过/传播/未装配/非冲突分支；
//   - HandleImport 配额不足：单条跳过（skipped=1、不落盘、配额不变、errors 带原因）。

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files"
)

func TestVolumeExportSourceAccessors(t *testing.T) {
	t.Parallel()
	src := volumeExportSource{relName: "dir/a.txt", volName: "main", size: 42}
	if src.RelName() != "dir/a.txt" || src.VolName() != "main" || src.Size() != 42 {
		t.Fatalf("访问器不符: %q %q %d", src.RelName(), src.VolName(), src.Size())
	}
}

type ledgerOnlyGet struct{ got []string }

func (l *ledgerOnlyGet) Get(key string) (string, bool) {
	l.got = append(l.got, key)
	return "sum", true
}

type ledgerVolumeGet struct {
	ledgerOnlyGet
	volGot []string
}

func (l *ledgerVolumeGet) GetInVolume(vol, rel string) (string, bool) {
	l.volGot = append(l.volGot, vol+":"+rel)
	return "volsum", true
}

func TestLedgerGetVolume_FallbackAndVolumeKeyed(t *testing.T) {
	t.Parallel()
	plain := &ledgerOnlyGet{}
	if sum, ok := ledgerGetVolume(plain, "vol", "rel"); !ok || sum != "sum" || len(plain.got) != 1 || plain.got[0] != "rel" {
		t.Fatalf("无卷维度能力应回落 Get: %q %v %v", sum, ok, plain.got)
	}
	keyed := &ledgerVolumeGet{}
	if sum, ok := ledgerGetVolume(keyed, "vol", "rel"); !ok || sum != "volsum" || len(keyed.volGot) != 1 || keyed.volGot[0] != "vol:rel" {
		t.Fatalf("有卷维度能力应走 GetInVolume: %q %v %v", sum, ok, keyed.volGot)
	}
	if len(keyed.got) != 0 {
		t.Fatalf("有卷维度时不应回落 Get: %v", keyed.got)
	}
	// vol 为空 ⇒ 即使实现卷维度也走 Get（旧无卷键语义）。
	keyed2 := &ledgerVolumeGet{}
	if sum, ok := ledgerGetVolume(keyed2, "", "rel"); !ok || sum != "sum" || len(keyed2.volGot) != 0 || len(keyed2.got) != 1 {
		t.Fatalf("vol 空应回落 Get: %q %v got=%v volGot=%v", sum, ok, keyed2.got, keyed2.volGot)
	}
}

func TestImportErrorClassificationAndQuotaSkip(t *testing.T) {
	t.Parallel()
	if isConflictError(nil) || isQuotaError(nil) {
		t.Fatal("nil error 不应判冲突/配额")
	}
	plain := errors.New("boom")
	if isConflictError(plain) || isQuotaError(plain) {
		t.Fatal("普通 error 不应判冲突/配额")
	}
	conflict := &files.HTTPError{Status: http.StatusConflict, Message: "同名"}
	if !isConflictError(conflict) || isQuotaError(conflict) {
		t.Fatal("409 应判冲突且不判配额")
	}
	if !isConflictError(fmt.Errorf("包装: %w", conflict)) {
		t.Fatal("包装后的 409 应判冲突（errors.AsType）")
	}
	quotaErr := &files.HTTPError{Status: http.StatusInsufficientStorage, Message: "配额不足"}
	if !isQuotaError(quotaErr) || isConflictError(quotaErr) {
		t.Fatal("507 应判配额且不判冲突")
	}
	if isConflictError(&files.HTTPError{Status: http.StatusBadRequest}) {
		t.Fatal("400 不应判冲突")
	}

	res := &ImportResult{}
	if err := importQuotaSkip("user/big.txt", res); err != nil {
		t.Fatalf("importQuotaSkip 应返回 nil（已收尾），got %v", err)
	}
	if res.Skipped != 1 || len(res.Errors) != 1 || !strings.Contains(res.Errors[0], "配额不足（跳过）") {
		t.Fatalf("importQuotaSkip 记账不符: %+v", res)
	}
}

func TestResolveWriteErrorAndRetryOverwriteBranches(t *testing.T) {
	t.Parallel()
	svc := &Service{}
	// 非覆盖 + 普通错误 ⇒ 原样返回。
	boom := errors.New("写盘失败")
	wc := &importWriteCtx{name: "user/a.txt", res: &ImportResult{}}
	if err := svc.resolveWriteError(wc, files.WriteFileInput{}, boom); !errors.Is(err, boom) {
		t.Fatalf("非覆盖普通错误应原样返回，got %v", err)
	}
	// 非覆盖 + 配额不足 ⇒ 跳过（返回 nil，skipped 记账）。
	wcQuota := &importWriteCtx{name: "user/big.txt", res: &ImportResult{}}
	quotaErr := &files.HTTPError{Status: http.StatusInsufficientStorage}
	if err := svc.resolveWriteError(wcQuota, files.WriteFileInput{}, quotaErr); err != nil {
		t.Fatalf("配额不足应跳过返回 nil，got %v", err)
	}
	if wcQuota.res.Skipped != 1 || !strings.Contains(strings.Join(wcQuota.res.Errors, "\n"), "配额不足") {
		t.Fatalf("配额跳过记账不符: %+v", wcQuota.res)
	}
	// 覆盖但 exists=false + 冲突 ⇒ 不触发覆盖删除，原样返回 409。
	conflict := &files.HTTPError{Status: http.StatusConflict}
	wcNoExist := &importWriteCtx{name: "user/a.txt", overwrite: true, exists: false, res: &ImportResult{}}
	if err := svc.resolveWriteError(wcNoExist, files.WriteFileInput{}, conflict); !errors.Is(err, conflict) {
		t.Fatalf("exists=false 冲突应原样返回，got %v", err)
	}
	// 覆盖 + exists=true + 冲突，但未注入 files 服务 ⇒ errNotWired。
	wcWired := &importWriteCtx{name: "user/a.txt", overwrite: true, exists: true, res: &ImportResult{}}
	if err := svc.resolveWriteError(wcWired, files.WriteFileInput{}, conflict); !errors.Is(err, errNotWired) {
		t.Fatalf("未注入 files 服务应 errNotWired，got %v", err)
	}
	// retryOverwrite 非冲突 ⇒ handled=false, nil。
	handled, err := svc.retryOverwrite(wcWired, files.WriteFileInput{}, boom)
	if handled || err != nil {
		t.Fatalf("非冲突不应 handled: %v %v", handled, err)
	}
	// retryOverwrite 冲突 + 未注入 files 服务 ⇒ handled=true + errNotWired。
	handled, err = svc.retryOverwrite(wcWired, files.WriteFileInput{}, conflict)
	if !handled || !errors.Is(err, errNotWired) {
		t.Fatalf("冲突未注入应 handled+errNotWired: %v %v", handled, err)
	}
}

// TestHandleImport_QuotaExceededSkipsFile 锁定配额不足的单条跳过语义：
// 不写文件、配额占用保持 0、响应 skipped=1 + errors 原因、整体 success=true。
func TestHandleImport_QuotaExceededSkipsFile(t *testing.T) {
	t.Parallel()
	f := newFixtureWithQuotaLimit(t, 5)
	body := strings.Repeat("x", 20) // 20 字节 > 5 字节上限
	tarBody := buildTarBytes(t, map[string]string{"user/big.txt": body})
	rec := httptest.NewRecorder()
	f.svc.HandleImport(rec, req(http.MethodPost, "/api/volumes/import?volume=main", "alice", bytes.NewReader(tarBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("配额不足导入应 200（单条跳过），got %d body=%s", rec.Code, rec.Body.String())
	}
	var res ImportResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("解析导入响应失败: %v body=%s", err, rec.Body.String())
	}
	if !res.Success || res.Imported != 0 || res.Skipped != 1 || res.Failed != 0 {
		t.Fatalf("配额不足应 imported=0 skipped=1 failed=0: %+v", res)
	}
	if len(res.Errors) != 1 || !strings.Contains(res.Errors[0], "配额不足（跳过）") {
		t.Fatalf("errors 应含配额跳过原因: %+v", res.Errors)
	}
	if _, err := os.Stat(filepath.Join(f.dir, "alice", "user", "big.txt")); !os.IsNotExist(err) {
		t.Fatalf("配额不足不得落盘，stat err=%v", err)
	}
	if got := f.quota.Usage(); got != 0 {
		t.Fatalf("配额不足后占用应保持 0，got %d", got)
	}
}
