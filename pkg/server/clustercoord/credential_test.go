// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package clustercoord

import (
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/clustercred"
	"github.com/cocomhub/sproxy/pkg/server/config"
)

// TestCredentialFor_NilSetSafe nil 凭证集 ⇒ 未授权（不 panic）。
func TestCredentialFor_NilSetSafe(t *testing.T) {
	t.Parallel()
	var s *CredentialSet
	if _, ok := s.CredentialFor("vol", "fp"); ok {
		t.Fatal("nil 凭证集不得授权")
	}
}

// TestCredentialFor_UnknownFingerprint 未知指纹 ⇒ 未授权（不泄露存在性）。
func TestCredentialFor_UnknownFingerprint(t *testing.T) {
	t.Parallel()
	s := &CredentialSet{creds: map[string]clustercred.Credential{}}
	if _, ok := s.CredentialFor("vol", "nope"); ok {
		t.Fatal("未知指纹不得授权")
	}
}

// TestCredentialFor_VolumeMismatch **越权防护**：凭证授的卷 ≠ 请求卷 ⇒ 拒绝。
//
// 安全判据：集群出口凭证绑定到具体卷，跨卷复用即越权（fail-closed，
// 且不得泄露「该指纹存在」）。
func TestCredentialFor_VolumeMismatch(t *testing.T) {
	t.Parallel()
	sk := make([]byte, 32)
	for i := range sk {
		sk[i] = byte(i)
	}
	// 构造**真签名有效**的凭证，确保断言走的是「卷不匹配」分支而非「验签失败」。
	cred := clustercred.Credential{
		Node: "n1", Volume: "vol-a", Owner: "alice", Recipient: "fp1",
		IssuedAt: time.Now().Unix(), ExpiresAt: time.Now().Add(time.Hour).Unix(), Scope: "read",
	}
	cred.Sign(sk)
	s := &CredentialSet{signKey: sk, creds: map[string]clustercred.Credential{"fp1": cred}}

	// 签名有效 + 卷匹配 ⇒ 授权。
	if _, ok := s.CredentialFor("vol-a", "fp1"); !ok {
		t.Fatal("签名有效且卷匹配应授权")
	}
	// 签名有效但**请求另一个卷** ⇒ 必须拒绝（跨卷越权）。
	if _, ok := s.CredentialFor("vol-b", "fp1"); ok {
		t.Fatal("凭证授 vol-a 却请求 vol-b ⇒ 必须拒绝（跨卷越权）")
	}
}

// TestMinDuration 取较小值（纯函数）。
func TestMinDuration(t *testing.T) {
	t.Parallel()
	if got := MinDuration(3*time.Second, 5*time.Second); got != 3*time.Second {
		t.Fatalf("got %v，期望 3s", got)
	}
	if got := MinDuration(9*time.Second, 2*time.Second); got != 2*time.Second {
		t.Fatalf("got %v，期望 2s", got)
	}
}

// TestNewCredentialSet_EmptyPool 未配置凭证池 ⇒ (nil, nil)（未装配，零回归）。
func TestNewCredentialSet_EmptyPool(t *testing.T) {
	t.Parallel()
	s, err := NewCredentialSet(&config.Config{}, nil)
	if err != nil || s != nil {
		t.Fatalf("空池应返回 (nil,nil)，got (%v,%v)", s, err)
	}
}

// TestNewCredentialSet_BadSignKey 配了凭证但 SK 非法 ⇒ 报错（装配 fail-closed）。
func TestNewCredentialSet_BadSignKey(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{}
	cfg.Cluster.Credentials = append(cfg.Cluster.Credentials, config.ClusterCredentialConfig{})
	cfg.Cluster.CredentialSignKey = "short"
	if _, err := NewCredentialSet(cfg, nil); err == nil {
		t.Fatal("非法 SK 应报错（不得静默丢弃凭证语义）")
	}
}
