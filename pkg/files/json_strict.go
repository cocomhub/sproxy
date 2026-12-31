// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
)

var errJSONExtraContent = errors.New("请求体含多余内容")

// decodeStrictJSONBody 严格解析 pkg/files 的 JSON 请求体：未知字段/尾部多余内容一律报错。
// 调用方负责在成功后读至 EOF 触发 bodyValidator 哈希校验（httpx.DrainAndVerifyBody）。
func decodeStrictJSONBody(r *http.Request, dst any) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return errJSONExtraContent
	}
	return nil
}
