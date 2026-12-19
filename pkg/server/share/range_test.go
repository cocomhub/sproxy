// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package share

import "testing"

func TestResolveShareRange(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		header  string
		size    int64
		want    shareByteRange
		present bool
		wantErr bool
	}{
		{name: "no header", header: "", size: 10, present: false},
		{name: "explicit", header: "bytes=2-5", size: 10, want: shareByteRange{Start: 2, End: 5, Length: 4}, present: true},
		{name: "open ended", header: "bytes=0-", size: 10, want: shareByteRange{Start: 0, End: 9, Length: 10}, present: true},
		{name: "clamp end", header: "bytes=5-999", size: 10, want: shareByteRange{Start: 5, End: 9, Length: 5}, present: true},
		{name: "suffix", header: "bytes=-4", size: 10, want: shareByteRange{Start: 6, End: 9, Length: 4}, present: true},
		{name: "suffix larger than file", header: "bytes=-999", size: 10, want: shareByteRange{Start: 0, End: 9, Length: 10}, present: true},
		{name: "suffix zero", header: "bytes=-0", size: 10, wantErr: true},
		{name: "start at size", header: "bytes=10-", size: 10, wantErr: true},
		{name: "empty file", header: "bytes=0-0", size: 0, wantErr: true},
		{name: "multi ignored", header: "bytes=0-1,5-6", size: 10, present: false},
		{name: "malformed", header: "bytes=abc", size: 10, wantErr: true},
		{name: "reversed", header: "bytes=20-10", size: 10, wantErr: true},
		{name: "overflow", header: "bytes=999999999999999999999-", size: 10, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, present, err := resolveShareRange(tc.header, tc.size)
			if (err != nil) != tc.wantErr {
				t.Fatalf("resolveShareRange(%q,%d) err=%v wantErr=%v", tc.header, tc.size, err, tc.wantErr)
			}
			if present != tc.present || (!tc.wantErr && present && got != tc.want) {
				t.Fatalf("resolveShareRange(%q,%d) = (%+v,%v), want (%+v,%v)", tc.header, tc.size, got, present, tc.want, tc.present)
			}
		})
	}
}
