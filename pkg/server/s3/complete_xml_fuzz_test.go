// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

// complete_xml_fuzz_test.go 给 CompleteMultipartUpload 的 XML body 解析加 fuzz
// （2026-12，设计 §4.8）。
//
// 为什么选它：CompleteMultipartUpload 的 body 是**攻击者完全可控的 XML**，
// 走 `xml.Unmarshal` → `ValidateCompleteParts` → 排序 → 拼目标文件。XML 解析器
// 有已知的「深层嵌套/超长标签/巨大实体」类风险，而本仓此前对外部 XML 输入**零 fuzz**。
//
// 断言不变量：
//   - 任意 XML **不 panic**，也不长时间阻塞；
//   - `ValidateCompleteParts` 对任意解析结果都**不 panic**，且拒绝一切非法 PartNumber；
//   - 解析出的 PartNumber 全部在 [1, MaxParts] 内时校验必通过（正例不变式）。

import (
	"encoding/xml"
	"fmt"
	"testing"
)

// parseCompleteParts 镜像 s3CompletePrepare 的第 4 步解析（同一 struct 形状），
// 以便 fuzz 只压「XML → []CompletePart」这一段，不触碰存储/凭据。
func parseCompleteParts(body []byte) ([]CompletePart, error) {
	var req struct {
		Parts []CompletePart `xml:"Part"`
	}
	if err := xml.Unmarshal(body, &req); err != nil {
		return nil, err
	}
	return req.Parts, nil
}

func FuzzCompleteMultipartXML(f *testing.F) {
	seeds := []string{
		`<CompleteMultipartUpload></CompleteMultipartUpload>`,
		`<CompleteMultipartUpload><Part><PartNumber>1</PartNumber><ETag>"a"</ETag></Part></CompleteMultipartUpload>`,
		`<CompleteMultipartUpload><Part><PartNumber>0</PartNumber></Part></CompleteMultipartUpload>`,
		`<CompleteMultipartUpload><Part><PartNumber>99999999</PartNumber></Part></CompleteMultipartUpload>`,
		`<CompleteMultipartUpload><Part><PartNumber>1</PartNumber></Part><Part><PartNumber>1</PartNumber></Part></CompleteMultipartUpload>`,
		`<Part><PartNumber>2</PartNumber></Part>`,
		`not xml at all`,
		`<a>` + repeatTag(500) + `</a>`,
		`<?xml version="1.0"?><!DOCTYPE x [<!ENTITY e "boom">]><CompleteMultipartUpload/>`,
	}
	for _, s := range seeds {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, body string) {
		parts, err := parseCompleteParts([]byte(body))
		if err != nil {
			return // 解析失败是允许的结果（调用方回 400）
		}
		// 不变量 1：校验器对任意解析结果都不 panic。
		verr := ValidateCompleteParts(parts)

		// 不变量 2：若所有 PartNumber 合法且唯一，校验必须通过（正例方向）。
		allValid := true
		seen := map[int]struct{}{}
		for _, p := range parts {
			if p.PartNumber < 1 || p.PartNumber > MaxParts {
				allValid = false
				break
			}
			if _, dup := seen[p.PartNumber]; dup {
				allValid = false
				break
			}
			seen[p.PartNumber] = struct{}{}
		}
		if allValid && verr != nil {
			t.Fatalf("全部合法（%d 个 part）却校验失败: %v", len(parts), verr)
		}
		if !allValid && verr == nil && len(parts) > 0 {
			t.Fatalf("含非法/重复 PartNumber 却校验通过: %+v", parts)
		}
	})
}

// repeatTag 生成深层嵌套（探测 XML 解析器递归深度）。
func repeatTag(n int) string {
	var b []byte
	for i := 0; i < n; i++ {
		b = append(b, fmt.Sprintf("<a%d>", i)...)
	}
	return string(b)
}
