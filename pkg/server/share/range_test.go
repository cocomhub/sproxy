// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package share

import (
	"slices"
	"strings"
	"testing"
)

func TestResolveShareRanges(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		header  string
		size    int64
		want    []shareByteRange
		present bool
		wantErr bool
	}{
		{name: "no header", header: "", size: 10, present: false},
		{name: "explicit", header: "bytes=2-5", size: 10, want: []shareByteRange{{Start: 2, End: 5, Length: 4}}, present: true},
		{name: "open ended", header: "bytes=0-", size: 10, want: []shareByteRange{{Start: 0, End: 9, Length: 10}}, present: true},
		{name: "clamp end", header: "bytes=5-999", size: 10, want: []shareByteRange{{Start: 5, End: 9, Length: 5}}, present: true},
		{name: "suffix", header: "bytes=-4", size: 10, want: []shareByteRange{{Start: 6, End: 9, Length: 4}}, present: true},
		{name: "suffix larger than file", header: "bytes=-999", size: 10, want: []shareByteRange{{Start: 0, End: 9, Length: 10}}, present: true},
		{name: "suffix zero", header: "bytes=-0", size: 10, wantErr: true},
		{name: "start at size", header: "bytes=10-", size: 10, wantErr: true},
		{name: "empty file", header: "bytes=0-0", size: 0, wantErr: true},
		{name: "multi", header: "bytes=0-1,5-6", size: 10, want: []shareByteRange{{Start: 0, End: 1, Length: 2}, {Start: 5, End: 6, Length: 2}}, present: true},
		{name: "multi mixed suffix", header: "bytes=0-1,-3", size: 10, want: []shareByteRange{{Start: 0, End: 1, Length: 2}, {Start: 7, End: 9, Length: 3}}, present: true},
		{name: "multi one unsatisfiable", header: "bytes=99-,0-1", size: 10, want: []shareByteRange{{Start: 0, End: 1, Length: 2}}, present: true},
		{name: "multi all unsatisfiable", header: "bytes=99-,-0", size: 10, wantErr: true},
		{name: "malformed", header: "bytes=abc", size: 10, wantErr: true},
		{name: "reversed", header: "bytes=20-10", size: 10, wantErr: true},
		{name: "overflow", header: "bytes=999999999999999999999-", size: 10, wantErr: true},
		{name: "too many parts", header: "bytes=" + strings.Repeat("0-0,", maxShareRangeParts) + "0-0", size: 10, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, present, err := resolveShareRanges(tc.header, tc.size)
			if (err != nil) != tc.wantErr {
				t.Fatalf("resolveShareRanges(%q,%d) err=%v wantErr=%v", tc.header, tc.size, err, tc.wantErr)
			}
			if present != tc.present || (!tc.wantErr && present && !slices.Equal(got, tc.want)) {
				t.Fatalf("resolveShareRanges(%q,%d) = (%+v,%v), want (%+v,%v)", tc.header, tc.size, got, present, tc.want, tc.present)
			}
		})
	}
}
