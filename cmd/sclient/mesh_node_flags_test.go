// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"io"
	"testing"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/pkg/cli"
)

// TestCmdMeshNode_MaxStreamsFlag 锁定 mesh node 暴露 --max-streams（默认 0 = Serve 默认 256）。
func TestCmdMeshNode_MaxStreamsFlag(t *testing.T) {
	t.Parallel()
	cmd := newCmdMeshNode(clientfactory.NewMock(nil, nil), cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, nil)
	f := cmd.Flags().Lookup("max-streams")
	if f == nil {
		t.Fatal("mesh node 缺少 --max-streams")
	}
	if f.DefValue != "0" {
		t.Fatalf("--max-streams 默认值 = %q, want \"0\"", f.DefValue)
	}
}
