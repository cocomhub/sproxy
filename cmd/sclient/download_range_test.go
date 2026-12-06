// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"io"
	"testing"

	"github.com/spf13/cobra"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/cmd/sclient/internal/state"
	"github.com/cocomhub/sproxy/pkg/cli"
)

func TestResolveRangeFlags(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		args       []string
		wantOffset int64
		wantLength int64
		wantOn     bool
		wantErr    bool
	}{
		{"none", nil, 0, 0, false, false},
		{"length only", []string{"--length", "8"}, 0, 8, true, false},
		{"offset+length", []string{"--offset", "16", "--length", "8"}, 16, 8, true, false},
		{"offset without length", []string{"--offset", "16"}, 0, 0, false, true},
		{"negative", []string{"--offset", "-1", "--length", "8"}, 0, 0, false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cmd := &cobra.Command{Use: "x"}
			cmd.Flags().Int64("offset", 0, "")
			cmd.Flags().Int64("length", 0, "")
			if err := cmd.Flags().Parse(tt.args); err != nil {
				t.Fatal(err)
			}
			off, ln, on, err := resolveRangeFlags(cmd)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err=%v wantErr=%v", err, tt.wantErr)
			}
			if on != tt.wantOn || off != tt.wantOffset || ln != tt.wantLength {
				t.Fatalf("got (%d,%d,%v), want (%d,%d,%v)", off, ln, on, tt.wantOffset, tt.wantLength, tt.wantOn)
			}
		})
	}
}

func TestDownloadCmd_RangeFlagsRegistered(t *testing.T) {
	t.Parallel()
	cmd := NewCmdDownload(clientfactory.NewMock(nil, nil), cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, &state.State{CurrentDir: ""})
	for _, name := range []string{"offset", "length"} {
		if cmd.Flags().Lookup(name) == nil {
			t.Fatalf("download 缺 flag --%s", name)
		}
	}
}
