// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import "testing"

func TestChooseChunkedMode(t *testing.T) {
	t.Parallel()
	const large = int64(200 * 1024 * 1024)
	cases := []struct {
		name    string
		flag    bool
		changed bool
		size    int64
		known   bool
		want    bool
	}{
		{name: "explicit false disables auto for large", flag: false, changed: true, size: large, known: true, want: false},
		{name: "explicit true forces small", flag: true, changed: true, size: 1024, known: true, want: true},
		{name: "unset auto enables large", flag: false, changed: false, size: large, known: true, want: true},
		{name: "unset stays single for small", flag: false, changed: false, size: 10 * 1024 * 1024, known: true, want: false},
		{name: "unset unknown size stays single", flag: false, changed: false, known: false, want: false},
		{name: "explicit false unknown stays single", flag: false, changed: true, known: false, want: false},
		{name: "explicit false and true consistency", flag: true, changed: true, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := chooseChunkedMode(tc.flag, tc.changed, tc.size, tc.known); got != tc.want {
				t.Fatalf("chooseChunkedMode(%v,%v,%d,%v) = %v, want %v", tc.flag, tc.changed, tc.size, tc.known, got, tc.want)
			}
		})
	}
}
