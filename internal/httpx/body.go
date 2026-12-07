// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package httpx

// body.go 承载**请求体收尾**的统一实现。
//
// 为什么需要（协议要求）：SproxySig 的 `bodyValidator` 在请求体读到 **EOF** 时才完成哈希比对；
// 而 `json.Decoder` / `ParseMultipartForm` 读到自身所需数据就返回、**不读到 EOF** ⇒
// 若不强制读完，body 篡改（哈希不匹配）会被静默放行。故每个「解析过 body」的写端点都必须
// 调用本函数，并在出错时**响应前拒绝**（400）。

import (
	"io"
	"net/http"
)

// DrainAndVerifyBody 强制消费请求体剩余部分，触发 SproxySig bodyValidator 的 EOF 哈希比对。
//
// 返回 error ⇒ body 被篡改（哈希不匹配）或读失败，调用方应回 400。
//
// 返回值语义：`io.Copy` 到 `io.Discard` 的错误（bodyValidator 在 EOF 处返回不匹配错误）。
//
// 收敛历史（2026-12-05）：该函数此前在 `pkg/files`、`pkg/server`、`pkg/server/relaystream`
// **各写一份**同样的一行实现，靠 `helper_impl_drift_test.go` 的一致性门禁维持同步。
// 现在只有这一处实现。
func DrainAndVerifyBody(r *http.Request) error {
	if r == nil || r.Body == nil {
		return nil
	}
	_, err := io.Copy(io.Discard, r.Body)
	return err
}
