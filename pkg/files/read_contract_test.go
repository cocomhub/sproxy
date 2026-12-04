// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// read_contract_test.go 是只读面的**HTTP 契约钉住测试**（D-2 第 1 片的前置）。
//
// 为什么需要它：P2-a 把列表/搜索/stat/下载的领域逻辑搬进 `read_ops.go`、处理器降为薄适配。
// 「HTTP 契约零改动」不能只靠"测试都过了"来声称——既有用例覆盖的是**功能**，而本次重构
// 的真正风险在**失败路径的响应形状**（状态码 / body 形状 / 历史不对称）。本文件把那些
// 分支逐条钉成断言，从而：
//
//  1. 重构前跑：证明这些形状是**现状**（不是我以为的现状）；
//  2. 重构后跑：证明它们**没变**。
//
// 已知的历史不对称（**刻意保留**，改动它属契约变更、需单独决策）：
//   - `?volume= 不在视图` → 404 且 body **带**请求的 offset/limit；
//   - `subdir 非法` → 400 且 body **只含** files:[]（total/offset/limit 全为 0，即使请求带了 offset）；
//   - 旧装配路径的目录读取失败 → 500 且 body 是 `{"files":[]}`（**不是** ListResponse 形状）。
//
// 旧装配路径（VolSet 未装配）复用同一套用例：`dirsEnv.svc.rt.volSet()` 为 nil 时即该路径。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// withFileResolve 装配下载路径解析替身（把 ?filename= 映射到 alice 的 user/<name>）并重建 Service。
//
// 为什么必须显式装配：`dirsEnv` 的 `resolveDownloadPath` 默认 nil，此时 Resolve 返回
// **零值 DownloadPath + nil error**（生产侧恒有装配层注入的真实解析器，故生产不存在该形态）。
// 未装配就直接调 Stat/Download 会 nil 解引用——本帮助函数即为此而设。
func withFileResolve(t *testing.T, env *dirsEnv, owner string) {
	t.Helper()
	tnt := env.tenantFor(owner)
	env.resolveDownloadPath = func(r *http.Request) (DownloadPath, error) {
		name := r.URL.Query().Get("filename")
		return DownloadPath{Filename: name, Tenant: tnt, Rel: "user/" + name}, nil
	}
	env.rebuild()
}

// TestReadContract_ListVolumeNotInView_404WithPaging 钉住 404 分支：body 带请求的
// offset/limit（历史形状），Files 为空数组（非 null）。
func TestReadContract_ListVolumeNotInView_404WithPaging(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	env := newDirsEnv(t)
	// 必须走**多卷装配**：旧装配路径（VolSet nil）下 ?volume= 不参与过滤，恒 200。
	env.enableVolumes(t, "main")
	rr := env.serve(env.svc.ListFiles, "alice", "GET", "/api/files?volume=nope&offset=7&limit=3")
	if rr.Code != http.StatusNotFound {
		t.Fatalf("未知卷应 404, got %d: %s", rr.Code, rr.Body.String())
	}
	// ListResponse 无 omitempty ⇒ 四个字段恒出现；历史形状的关键是 **offset/limit 带请求值**。
	if got := strings.TrimSpace(rr.Body.String()); got != `{"files":[],"total":0,"offset":7,"limit":3}` {
		t.Fatalf("404 body 应为 %s，got %s", `{"files":[],"total":0,"offset":7,"limit":3}`, got)
	}
}

// TestReadContract_ListBadSubdir_400BareFiles 钉住 400 分支：body **只含** files:[]，
// 即使请求带了 offset/limit 也不回填（历史不对称，刻意保留）。
func TestReadContract_ListBadSubdir_400BareFiles(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	env := newDirsEnv(t)
	rr := env.serve(env.svc.ListFiles, "alice", "GET", "/api/files?subdir=../etc&offset=7&limit=3")
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("穿越 subdir 应 400, got %d: %s", rr.Code, rr.Body.String())
	}
	// 历史不对称：400 的 offset/limit 恒为 0（不回填请求值），即使客户端传了 offset=7&limit=3。
	if got := strings.TrimSpace(rr.Body.String()); got != `{"files":[],"total":0,"offset":0,"limit":0}` {
		t.Fatalf("400 body 应为全零分页（历史形状），got %s", got)
	}
}

// TestReadContract_ListEmptyDir_200WithPaging 钉住「目录不存在」成功分支：200 且带分页参数。
func TestReadContract_ListEmptyDir_200WithPaging(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	env := newDirsEnv(t)
	writeUserFile(t, env, "alice", "user/a.txt", "A")
	rr := env.serve(env.svc.ListFiles, "alice", "GET", "/api/files?subdir=absent&offset=2&limit=5")
	if rr.Code != http.StatusOK {
		t.Fatalf("不存在的子目录应 200 空列表, got %d: %s", rr.Code, rr.Body.String())
	}
	if got := strings.TrimSpace(rr.Body.String()); got != `{"files":[],"total":0,"offset":2,"limit":5}` {
		t.Fatalf("200 空列表 body 应为带请求分页的空数组，got %s", got)
	}
}

// TestReadContract_SearchEmptyQuery_400BareFiles 钉住搜索的空查询 400 形状（裸 files:[]）。
func TestReadContract_SearchEmptyQuery_400BareFiles(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	env := newDirsEnv(t)
	for _, target := range []string{"/api/files/search", "/api/files/search?q=", "/api/files/search?q=%20%20"} {
		rr := env.serve(env.svc.SearchFiles, "alice", "GET", target)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("%s 应 400, got %d: %s", target, rr.Code, rr.Body.String())
		}
		if got := strings.TrimSpace(rr.Body.String()); got != `{"files":[],"total":0,"offset":0,"limit":0}` {
			t.Fatalf("%s 的 400 body 应为全零分页，got %s", target, got)
		}
	}
}

// TestReadContract_SearchLimitEqualsTotal 钉住搜索的响应形状：Offset 恒 0、
// Limit == Total（历史语义：搜索不分页，用 limit 回填结果数）。
func TestReadContract_SearchLimitEqualsTotal(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	env := newDirsEnv(t)
	writeUserFile(t, env, "alice", "user/hit-1.txt", "A")
	writeUserFile(t, env, "alice", "user/sub/hit-2.txt", "B")

	rr := env.serve(env.svc.SearchFiles, "alice", "GET", "/api/files/search?q=hit")
	if rr.Code != http.StatusOK {
		t.Fatalf("应 200, got %d: %s", rr.Code, rr.Body.String())
	}
	resp := decodeList(t, rr)
	if resp.Total != 2 || resp.Offset != 0 || resp.Limit != 2 {
		t.Fatalf("搜索应 Offset=0 且 Limit==Total=2, got total=%d offset=%d limit=%d", resp.Total, resp.Offset, resp.Limit)
	}
}

// TestReadContract_StatNotFound_PlainText404 钉住 stat 的 404 形状：**纯文本** "not found\n"
// （不是 JSON），因为 stat 用 http.Error 而非 sendJSON。
func TestReadContract_StatNotFound_PlainText404(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	env := newDirsEnv(t)
	withFileResolve(t, env, "alice")
	rr := env.serve(env.svc.Stat, "alice", "HEAD", "/api/files/stat?filename=absent.txt")
	if rr.Code != http.StatusNotFound {
		t.Fatalf("不存在应 404, got %d", rr.Code)
	}
	if got := rr.Body.String(); got != "not found\n" {
		t.Fatalf("stat 404 body 必须是纯文本 \"not found\\n\"，got %q", got)
	}
}

// TestReadContract_StatHeaders 钉住 stat 成功时的响应头集合与取值语义。
func TestReadContract_StatHeaders(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	env := newDirsEnv(t)
	writeUserFile(t, env, "alice", "user/a.txt", "AAA")
	env.checksumStoreFor("alice").Set("user/a.txt", sha256Hex([]byte("AAA")))
	withFileResolve(t, env, "alice")

	rr := env.serve(env.svc.Stat, "alice", "HEAD", "/api/files/stat?filename=a.txt")
	if rr.Code != http.StatusOK {
		t.Fatalf("应 200, got %d", rr.Code)
	}
	if got := rr.Header().Get("X-File-Size"); got != "3" {
		t.Fatalf("X-File-Size=%q want 3", got)
	}
	if got := rr.Header().Get(headerFileChecksum); got != sha256Hex([]byte("AAA")) {
		t.Fatalf("%s=%q want 台账值", headerFileChecksum, got)
	}
	if rr.Header().Get(headerFileMTime) == "" {
		t.Fatal("X-File-MTime 应存在")
	}
	if got := rr.Header().Get("X-File-IsDir"); got != "" {
		t.Fatalf("普通文件不应有 X-File-IsDir，got %q", got)
	}

	// 目录：X-File-IsDir=true 且 Size 仍给出（历史行为）
	if err := os.MkdirAll(filepath.Join(env.root, "alice", "user", "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	rr = env.serve(env.svc.Stat, "alice", "HEAD", "/api/files/stat?filename=dir")
	if rr.Code != http.StatusOK {
		t.Fatalf("目录 stat 应 200, got %d", rr.Code)
	}
	if got := rr.Header().Get("X-File-IsDir"); got != "true" {
		t.Fatalf("目录应有 X-File-IsDir=true, got %q", got)
	}
}

// TestReadContract_DownloadHeaders 钉住下载成功时的响应头（Content-Disposition /
// Content-Type / Accept-Ranges / checksum / mtime）。
func TestReadContract_DownloadHeaders(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	env := newDirsEnv(t)
	writeUserFile(t, env, "alice", "user/a.txt", "AAA")
	env.checksumStoreFor("alice").Set("user/a.txt", sha256Hex([]byte("AAA")))
	withFileResolve(t, env, "alice")

	rr := env.serve(env.svc.Download, "alice", "GET", "/download?filename=a.txt")
	if rr.Code != http.StatusOK {
		t.Fatalf("应 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if got := rr.Body.String(); got != "AAA" {
		t.Fatalf("body=%q want AAA", got)
	}
	if got := rr.Header().Get("Accept-Ranges"); got != "bytes" {
		t.Fatalf("Accept-Ranges=%q want bytes", got)
	}
	if got := rr.Header().Get(headerContentType); got != contentTypeOctetStream {
		t.Fatalf("Content-Type=%q want %q", got, contentTypeOctetStream)
	}
	if got := rr.Header().Get("Content-Disposition"); !strings.Contains(got, "attachment") {
		t.Fatalf("Content-Disposition=%q 应含 attachment", got)
	}
	if got := rr.Header().Get(headerFileChecksum); got != sha256Hex([]byte("AAA")) {
		t.Fatalf("%s=%q want 台账值", headerFileChecksum, got)
	}
	if rr.Header().Get(headerFileMTime) == "" {
		t.Fatal("X-File-MTime 应存在")
	}
}

// TestReadContract_DownloadNotFound_JSON 钉住下载 404 形状：**JSON** UploadResponse
// （与 stat 的纯文本不同——两者历史上就不一致，刻意保留）。
func TestReadContract_DownloadNotFound_JSON(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	env := newDirsEnv(t)
	withFileResolve(t, env, "alice")
	rr := env.serve(env.svc.Download, "alice", "GET", "/download?filename=absent.txt")
	if rr.Code != http.StatusNotFound {
		t.Fatalf("不存在应 404, got %d", rr.Code)
	}
	var resp UploadResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("下载 404 body 必须是 UploadResponse JSON: %v（body=%s）", err, rr.Body.String())
	}
	if resp.Success || resp.Message != errMsgFileNotFound {
		t.Fatalf("下载 404 body=%+v want {Success:false Message:%q}", resp, errMsgFileNotFound)
	}
}

// TestPaginateEntries_EmptySliceIsNotNull 钉住分页的唯一出口：**空结果必须是 `[]`**。
//
// 背景（2026-12-03 独立端口部署实测）：真实卷视图装配下，空目录 `GET /api/files`
// 返回 `{"files":null,…}` —— 与同文件其它用例钉住的 `files":[]` 相反。
// 根因：卷视图路径的归并列表是 `var out []FileInfo`（空时 nil），
// `paginateEntries(nil, 0, 0)` = `nil[0:0]` **仍是 nil** ⇒ JSON `null`；
// 回落路径因 `allFiles = []FileInfo{}` 归一而看不到这个缺陷。
//
// 为什么在**这一层**测：`paginateEntries` 是所有列表路径（卷视图 / 回落）的唯一出口，
// 在这里保证「空 ⇒ 非 nil」比在每个调用点 `if x == nil` 更不容易漏。
func TestPaginateEntries_EmptySliceIsNotNull(t *testing.T) {
	t.Parallel()
	cases := map[string][]FileInfo{
		"nil 输入": nil,
		"空切片输入":  {},
	}
	for name, in := range cases {
		got := paginateEntries(in, 0, 0)
		if got == nil {
			t.Fatalf("%s: 返回 nil（JSON 会序列化成 null，契约要求 []）", name)
		}
		raw, err := json.Marshal(got)
		if err != nil {
			t.Fatalf("%s: 序列化: %v", name, err)
		}
		if string(raw) != "[]" {
			t.Fatalf("%s: 序列化结果 = %s，want []", name, raw)
		}
	}
}

// TestMkdir_FileOccupiesPath_409Not500 钉住「目录名被同名文件占用」的状态码。
//
// 背景（2026-12-03 独立端口部署实测）：`POST /mkdir?dirname=<已存在的文件名>` 返回
// `500 {"message":"创建目录失败"}` —— 客户端参数合法、什么都没做错，这是**状态冲突**（409）。
// 500 会让界面显示「服务端内部错误」，也让监控把一次用户误操作算成服务端故障。
func TestMkdir_FileOccupiesPath_409Not500(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	writeUserFile(t, env, "alice", "user/taken.txt", "x")
	rr := env.serve(env.svc.Mkdir, "alice", "POST", "/mkdir?dirname=taken.txt")
	if rr.Code != http.StatusConflict {
		t.Fatalf("同名文件占用目录路径应 409，got %d: %s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "同名文件") {
		t.Fatalf("409 文案应说明「同名文件占用」，got %s", rr.Body.String())
	}
	// 目录已存在是**幂等成功**（MkdirAll 语义），不能被 409 误伤。
	env2 := newDirsEnv(t)
	if r2 := env2.serve(env2.svc.Mkdir, "alice", "POST", "/mkdir?dirname=dupdir"); r2.Code != http.StatusOK {
		t.Fatalf("首次建目录应 200，got %d: %s", r2.Code, r2.Body.String())
	}
	if r3 := env2.serve(env2.svc.Mkdir, "alice", "POST", "/mkdir?dirname=dupdir"); r3.Code != http.StatusOK {
		t.Fatalf("重复建同名目录应保持幂等 200，got %d: %s", r3.Code, r3.Body.String())
	}
}

// TestListExplicitVolume_BackendUnreachable_Errors 钉住「显式单卷列举失败必须上抛」。
//
// 背景（2026-12-03 独立端口部署实测）：把 `?volume=<后端不可达的外部卷>` 传给 `/api/files`
// 时返回 **200 + `files:[]`** —— 聚合路径的「单卷失败只 Warn 后跳过」被用在了**显式单卷**上，
// 于是「读不到」被显示成「目录是空的」（用户会以为文件丢了）。
//
// 判据：
//
//	· 显式 `?volume=` + 列举报错 ⇒ **5xx 且带卷名**（不得 200 空列表）；
//	· 聚合视图（无 `?volume=`）仍保持失败隔离（其它卷的内容不受影响、不整体报错）。
func TestListExplicitVolume_BackendUnreachable_Errors(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableVolumes(t, "main")
	writeUserFile(t, env, "alice", "user/keep.txt", "K")
	env.enableExternalVolume(t, volume.Volume{Name: "dead", Type: "fakeext"},
		&fakeExternalVolume{listErr: errors.New("webdav: PROPFIND: connect: connection refused")})

	// ① 显式单卷失败 ⇒ 上抛（不得 200 空列表）。
	rr := env.serve(env.svc.ListFiles, "alice", "GET", "/api/files?volume=dead")
	if rr.Code < 500 {
		t.Fatalf("后端不可达的显式卷应 5xx，got %d: %s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "dead") {
		t.Fatalf("错误信息应点明是哪个卷读不了：%s", rr.Body.String())
	}

	// ② 聚合视图：坏卷被跳过，好卷内容仍在（隔离语义不能丢）。
	rr2 := env.serve(env.svc.ListFiles, "alice", "GET", "/api/files")
	if rr2.Code != http.StatusOK {
		t.Fatalf("聚合视图应 200（坏卷隔离），got %d: %s", rr2.Code, rr2.Body.String())
	}
	if !strings.Contains(rr2.Body.String(), "keep.txt") {
		t.Fatalf("聚合视图丢了正常卷的内容：%s", rr2.Body.String())
	}
}

// TestMkdir_ExplicitVolumeAnonymousOwner_Not404 钉住「显式卷 mkdir 的 owner 归一顺序」。
//
// 背景（2026-12-03 独立端口部署实测）：`POST /mkdir?dirname=dd&volume=<owner-only 卷>` 对
// **匿名调用方**恒 404「文件不存在」，而同一个卷的 `GET /api/files?volume=` 正常。
// 根因：显式卷分支里的 `v.Authorize(owner)` 拿到的是**未归一**的空串（匿名应为 "anonymous"），
// ACL 比对失败 ⇒ 被当成「卷不存在」（防枚举的统一文案）。
//
// 注意：必须用 **owner-only ACL 的卷**才能暴露这个缺陷 —— 默认卷是 open 模式，
// `Authorize("")` 恒真，归一与否都通过（第一版用例就是这样假绿的）。
func TestMkdir_ExplicitVolumeAnonymousOwner_Not404(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableExternalVolume(t, volume.Volume{
		Name: "own-anon",
		Type: "fakeext",
		ACL:  volume.ACL{Mode: volume.ModeAllow, Owners: map[string]struct{}{"anonymous": {}}},
	}, &fakeExternalVolume{})
	// **必须装配外部卷接缝**：否则 mkdir 会当成「非外部卷」回落本地流程（恒 200），
	// 用例就测不到 `Authorize(owner)` 这一步（第一版就是这样假绿的）。
	env.externalOps = &fakeExternalVolumeOps{ext: env.externalVols["own-anon"]}
	env.rebuild()

	// 匿名（actor=""）显式在该卷建目录：owner 归一后应是 anonymous，必须有权限。
	rr := env.serve(env.svc.Mkdir, "", "POST", "/mkdir?dirname=dd&volume=own-anon")
	if rr.Code == http.StatusNotFound {
		t.Fatalf("匿名 owner 被误判为无权（owner 未归一）: %d %s", rr.Code, rr.Body.String())
	}
}

// TestSealedRegionWrite_409Not500 钉住「写封装卷占用的源区间 ⇒ 409（语义冲突）」。
//
// 背景（2026-12-04 独立端口部署实测）：创建封装卷
// `type: secrets, target: default/<owner>/user/sealed` 后，往该区间 upload / mkdir：
//
//	· upload → `500 创建目录失败: storage: 路径 "user\sealed" 由封装卷 "w2" 管理，禁止直接写入`
//	· mkdir  → `500 创建目录失败`（**原因都丢了**）
//
// 封印是**语义性拒绝**（客户端请求了被占用区间），不是服务端故障 —— 500 会让界面说
// 「服务端内部错误」，也让监控把用户误操作算成事故。
//
// 两条写面（mkdir / upload）共用 `dirCreateHTTPError`，所以这里既测映射函数、也测 mkdir 端到端。
func TestSealedRegionWrite_409Not500(t *testing.T) {
	t.Parallel()

	// ① 映射函数：封印 ⇒ 409 + 明确文案（upload 与 mkdir 共用）。
	if he := dirCreateHTTPError(fmt.Errorf("mkdir: %w", storage.ErrSealed)); he.Status != http.StatusConflict {
		t.Fatalf("封印应映射 409，got %d（%s）", he.Status, he.Message)
	} else if !strings.Contains(he.Message, "封装卷") {
		t.Fatalf("409 文案应点明「由封装卷管理」，got %s", he.Message)
	}

	// ② mkdir 端到端：封印区间 ⇒ 409（此前 500 且丢原因）。
	env := newDirsEnv(t)
	env.enableVolumes(t, "main")
	rt := env.volSet.Root("main")
	if err := rt.SetSeals([]storage.SealRule{{Path: "alice/user/sealed", Wrapper: "w1", Mode: storage.SealHidden}}); err != nil {
		t.Fatalf("SetSeals: %v", err)
	}
	rr := env.serve(env.svc.Mkdir, "alice", "POST", "/mkdir?dirname=sealed/sub&volume=main")
	if rr.Code != http.StatusConflict {
		t.Fatalf("封印区间 mkdir 应 409，got %d: %s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "封装卷") {
		t.Fatalf("409 文案应点明「由封装卷管理」，got %s", rr.Body.String())
	}

	// ③ 未封印路径仍可建（防「一封全封」回归）。
	if r2 := env.serve(env.svc.Mkdir, "alice", "POST", "/mkdir?dirname=normal&volume=main"); r2.Code != http.StatusOK {
		t.Fatalf("未封印路径应 200，got %d: %s", r2.Code, r2.Body.String())
	}
}

// TestTargetUnwritable_ClassifiedNotGeneric 钉住「目标不可写（权限/只读）」的错误分类。
//
// 背景（2026-12-04 部署实测）：把卷目录设为只读（Windows deny Write）后：
//
//	· upload → `500 保存文件失败`（原因丢失）
//	· mkdir  → `500 创建目录失败`（原因丢失）
//
// 仍是 500（这是**服务端**存储配置问题，不是客户端做错），但必须点明「权限拒绝/只读」，
// 否则运维无法区分「盘满」「盘坏」「权限」「只读」。
//
// 判据必须是**错误链**（`fs.ErrPermission` / `EACCES` / `EPERM` / `EROFS`），不是文案。
func TestTargetUnwritable_ClassifiedNotGeneric(t *testing.T) {
	t.Parallel()
	// ① 判据：错误链（含包装）命中，其它错误不命中。
	wrapped := fmt.Errorf("写入: %w", os.ErrPermission)
	if !IsTargetUnwritable(wrapped) {
		t.Fatalf("包装后的 ErrPermission 应判为「不可写」")
	}
	if !IsTargetUnwritable(fmt.Errorf("mkdir: %w", syscall.EROFS)) {
		t.Fatalf("EROFS（只读文件系统）应判为「不可写」")
	}
	if IsTargetUnwritable(errors.New("permission denied")) {
		t.Fatalf("纯文案**不应**被判为不可写（判定不绑文案）")
	}
	if IsTargetUnwritable(context.Canceled) {
		t.Fatalf("取消不是「不可写」")
	}

	// ② 映射：写入路径与 mkdir 都必须给出明确文案（不得是 generic）。
	werr := writeTargetError(testLogger(), t.Context(), "a.bin", false, wrapped)
	whe, ok := werr.(*HTTPError)
	if !ok {
		t.Fatalf("writeTargetError 应返回 *HTTPError，got %T", werr)
	}
	if whe.Status != http.StatusInternalServerError {
		t.Fatalf("服务端存储不可写应 500，got %d", whe.Status)
	}
	if !strings.Contains(whe.Message, "不可写") {
		t.Fatalf("文案应点明「不可写」，got %q", whe.Message)
	}
	he2 := dirCreateHTTPError(wrapped)
	if !strings.Contains(he2.Message, "不可写") {
		t.Fatalf("mkdir 映射文案应点明「不可写」，got %q", he2.Message)
	}
}
