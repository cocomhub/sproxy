// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package filesmeta

import (
	"log/slog"

	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/server/config"
)

// Deps 是 meta sidecar 策略的最小依赖（4 个能力）。
type Deps struct {
	Logger        *slog.Logger
	Config        func() *config.Config
	VerifySkipped func() bool
	QuotaScopeFor func(owner, rel string) *quota.Scope
}

// New 构造策略实例。
func New(d Deps) Service { return Service{d: d} }

// --- nil 安全访问器（判据 16）---

func (p Service) log() *slog.Logger {
	if p.d.Logger == nil {
		return slog.Default()
	}
	return p.d.Logger
}

func (p Service) cfg() *config.Config {
	if p.d.Config == nil {
		return config.Default()
	}
	if c := p.d.Config(); c != nil {
		return c
	}
	return config.Default()
}

func (p Service) verifySkipped() bool {
	if p.d.VerifySkipped == nil {
		return false
	}
	return p.d.VerifySkipped()
}

func (p Service) scopeFor(owner, rel string) *quota.Scope {
	if p.d.QuotaScopeFor == nil {
		return nil
	}
	return p.d.QuotaScopeFor(owner, rel)
}
