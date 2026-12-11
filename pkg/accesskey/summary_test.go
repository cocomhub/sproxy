// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package accesskey_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/accesskey"
)

// TestSummaryWireShape 钉住 AK/SK 摘要的线上形状（服务端产出 ↔ SDK 解析的唯一事实源）。
//
// 重点：`wrapped_secret` 必须是**包裹后的密文**（绝不出现明文 SK），字段名一旦漂移
// SDK 就拿不到凭据而只能报「未知错误」。
func TestSummaryWireShape(t *testing.T) {
	t.Parallel()

	ak, err := json.Marshal(accesskey.AKSummary{AK: "ak-x", Owner: "o", SKCount: 2, AliveSK: 1})
	if err != nil {
		t.Fatalf("marshal AKSummary: %v", err)
	}
	const wantAK = `{"ak":"ak-x","owner":"o","sk_count":2,"alive_sk":1}`
	if string(ak) != wantAK {
		t.Fatalf("AKSummary 形状漂移：\n got=%s\nwant=%s", ak, wantAK)
	}

	ws := &accesskey.WrappedSecret{}
	sk, _ := json.Marshal(accesskey.SKEntrySummary{
		SKID: "sk1", Status: accesskey.StatusActive, MetaType: "initial", WrappedSecret: ws,
		Created: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	})
	if got := string(sk); got == "" || !strings.Contains(got, `"sk_id":"sk1"`) || !strings.Contains(got, `"wrapped_secret"`) {
		t.Fatalf("SKEntrySummary 形状异常: %s", got)
	}

	totp, _ := json.Marshal(accesskey.TOTPRegisterResponse{AK: "ak-x", OTPAuthURI: "otpauth://x", Base32Secret: "B32"})
	const wantTOTP = `{"ak":"ak-x","owner":"","admin":false,"otpauth_uri":"otpauth://x","base32_secret":"B32"}`
	if string(totp) != wantTOTP {
		t.Fatalf("TOTPRegisterResponse 形状漂移：\n got=%s\nwant=%s", totp, wantTOTP)
	}
}
