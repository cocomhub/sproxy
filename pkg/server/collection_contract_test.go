// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// collection_contract_test.go —— **列表类响应的空集合契约**（`[]` 而不是 `null`）。
//
// 背景（2026-12-03 独立端口部署实测，空存储目录）：空实例上逐个打列表端点，抓到 7 处
// `"<key>": null`：
//
//	/api/files            {"files":null}          ← 卷视图归并列表为 nil（回落路径有归一）
//	/api/trash            {"entries":null}
//	/api/volumes/user     {"volumes":null}
//	/api/secrets          {"secrets":null}
//	/api/cloud/tasks      {"tasks":null}
//	/api/cloud/groups     {"groups":null}
//	/api/sync/conflicts   {"conflicts":null}
//
// 为什么既有用例全绿：夹具里**永远有数据**，或者走了错误分支（提前返回 `[]`）。
// 这个用例的做法就是「空实例 + 逐个列表端点 + 断言 key 是数组」——与部署实测同口径。
//
// 维护约定：**新增列表端点时把 {path, key} 加进下表**（这是唯一需要人工维护的地方，
// 但它把「空集合序列化成 null」这个类别挡在 CI 里）。

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/netutil"
)

// collectionEndpoints 是「响应里必须有数组字段」的端点清单。
var collectionEndpoints = []struct {
	path string
	key  string
	// method 为空 = GET；body 非空时按 JSON POST。
	method string
	body   string
	// want 是期望状态码（0 = 200）。**非 200 的条目必须显式登记**——不允许用「跳过」
	// 掩盖状态码漂移（见下方断言注释）。
	want int
}{
	{path: "/api/files", key: "files"},
	{path: "/api/files?subdir=", key: "files"},
	{path: "/api/files/search?q=zzz-no-such-file", key: "files"},
	{path: "/api/trash", key: "entries"},
	{path: "/api/volumes/user", key: "volumes"},
	{path: "/api/secrets", key: "secrets"},
	{path: "/api/cloud/tasks", key: "tasks"},
	{path: "/api/cloud/groups", key: "groups"},
	// 同步引擎未装配 ⇒ 这两个端点回 400（既有契约，文案 `sync not configured` 被 Web UI
	// 直接透传）；此处显式登记期望码，任何漂移（500/403/404）都会红。
	{path: "/api/sync/tasks", key: "tasks", want: http.StatusBadRequest},
	{path: "/api/sync/conflicts", key: "conflicts", want: http.StatusBadRequest},
	{path: "/api/cache/pools", key: "pools"},
	{path: "/api/dedup/report?mode=ledger", key: "groups"},
	// POST 端点：巡检报告同样有三个集合字段（全一致时曾返回 null）。
	{path: "/api/verify", key: "mismatched", method: http.MethodPost, body: `{"volume":"","force":true}`},
	{path: "/api/verify", key: "missing", method: http.MethodPost, body: `{"volume":"","force":true}`},
	{path: "/api/verify", key: "errors", method: http.MethodPost, body: `{"volume":"","force":true}`},
}

// TestCollectionEndpoints_EmptyIsArrayNotNull 在**空实例**上逐个打列表端点。
func TestCollectionEndpoints_EmptyIsArrayNotNull(t *testing.T) {
	t.Parallel()
	base, _ := newTestServerWithAllRoutes(t, nil)
	cl := &http.Client{Transport: netutil.IsolatedTransport()}
	for _, c := range collectionEndpoints {
		t.Run(c.path+"#"+c.key, func(t *testing.T) {
			method := c.method
			if method == "" {
				method = http.MethodGet
			}
			var reqBody io.Reader
			if c.body != "" {
				reqBody = strings.NewReader(c.body)
			}
			req, rerr := http.NewRequest(method, base+c.path, reqBody)
			if rerr != nil {
				t.Fatalf("构造请求 %s %s: %v", method, c.path, rerr)
			}
			if c.body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			resp, err := cl.Do(req)
			if err != nil {
				t.Fatalf("%s %s: %v", method, c.path, err)
			}
			defer func() { _ = resp.Body.Close() }()
			raw, _ := io.ReadAll(resp.Body)
			body := strings.TrimSpace(string(raw))
			// 非 2xx **一律失败**（2026-12-13 修）：此前这里是 `t.Skipf`，于是端点回归成
			// 500/403 时用例**静默变绿**——而本夹具（`newTestServerWithAllRoutes`）本就
			// 装配了全部能力，「未装配」不是合法解释。若某端点确实不适用，应从
			// `collectionEndpoints` 表里显式删掉，而不是在这里跳过。
			wantCode := c.want
			if wantCode == 0 {
				wantCode = http.StatusOK
			}
			if resp.StatusCode != wantCode {
				t.Fatalf("%s %s 应 HTTP %d（空集合契约用例），got %d: %s",
					method, c.path, wantCode, resp.StatusCode, body)
			}
			if wantCode != http.StatusOK {
				return // 非 200 条目只锁状态码，不断言集合形状
			}
			if strings.Contains(body, `"`+c.key+`":null`) {
				t.Fatalf("%s 的 %q 被序列化成 null（契约要求 []）：%s", c.path, c.key, body)
			}
			var m map[string]json.RawMessage
			if uerr := json.Unmarshal(raw, &m); uerr != nil {
				t.Fatalf("%s 响应不是 JSON 对象: %v (%s)", c.path, uerr, body)
			}
			field, ok := m[c.key]
			if !ok {
				t.Fatalf("%s 响应缺少字段 %q：%s", c.path, c.key, body)
			}
			if len(field) == 0 || field[0] != '[' {
				t.Fatalf("%s 的 %q 不是数组（got %s）：%s", c.path, c.key, field, body)
			}
		})
	}
}

// TestUserFacingErrorMessages_AreChinese 钉住「面向用户的错误文案必须是中文」。
//
// 背景（2026-12-03 部署实测）：`volume not allowed` / `invalid request body` / `not found`
// / `failed to create archive directory` 这些**英文开发者短语**被原样放进 JSON 的
// `message`/`error` 与界面横幅 —— 中文界面里出现英文，用户既读不懂也判断不出下一步。
//
// 判据：这两处的错误消息常量表里，**除日志专用**（`msgJSONEncode` 等）外不得出现纯英文。
// 这里直接扫源码常量定义，新增英文文案会立刻红。
func TestUserFacingErrorMessages_AreChinese(t *testing.T) {
	t.Parallel()
	// 日志/内部专用（不进用户可见响应体）——新增豁免必须写明理由。
	allowedEnglish := map[string]string{
		"msgJSONEncode": "仅作为 httpjson.Opt.Msg 落日志，不进响应体",
	}
	files := []string{"errors.go", "cloudtasks/archive.go", "cloudtasks/download.go"}
	var bad []string
	for _, rel := range files {
		data, err := os.ReadFile(filepath.Join(".", rel))
		if err != nil {
			t.Fatalf("读取 %s: %v", rel, err)
		}
		for i, line := range strings.Split(string(data), "\n") {
			m := regexpMsgConst.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			name, val := m[1], m[2]
			if _, ok := allowedEnglish[name]; ok {
				continue
			}
			if cjkRe.MatchString(val) {
				continue
			}
			bad = append(bad, rel+":"+strconv.Itoa(i+1)+"  "+name+" = "+val)
		}
	}
	if len(bad) > 0 {
		t.Fatalf("以下错误文案是纯英文（会原样显示给中文用户）：\n  %s\n"+
			"修法：改成中文；确属日志专用的，加进 allowedEnglish 并写明理由。", strings.Join(bad, "\n  "))
	}
}

// regexpMsgConst 匹配 `msgXxx = "…"` / `errMsgXxx = "…"` 形式的消息常量定义。
var regexpMsgConst = regexp.MustCompile(`^\s*((?:errMsg|msg)\w+)\s*=\s*"([^"]*)"`)

// cjkRe 匹配任意汉字。
var cjkRe = regexp.MustCompile(`[\p{Han}]`)
