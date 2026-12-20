// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package client

import "testing"

func TestShouldAutoChunkDownload(t *testing.T) {
	t.Parallel()
	const large = int64(200 * 1024 * 1024)
	cases := []struct {
		name   string
		allow  bool
		statOK bool
		size   int64
		want   bool
	}{
		{name: "disabled large", allow: false, statOK: true, size: large, want: false},
		{name: "enabled large", allow: true, statOK: true, size: large, want: true},
		{name: "enabled small", allow: true, statOK: true, size: 1024, want: false},
		{name: "stat failed", allow: true, statOK: false, size: large, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := shouldAutoChunkDownload(tc.allow, tc.statOK, tc.size); got != tc.want {
				t.Fatalf("shouldAutoChunkDownload(%v,%v,%d) = %v, want %v", tc.allow, tc.statOK, tc.size, got, tc.want)
			}
		})
	}
}
