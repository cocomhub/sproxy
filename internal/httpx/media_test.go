// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package httpx

import (
	"mime"
	"strings"
	"testing"
)

func TestContentTypeForName(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		want string
	}{
		{"movie.mp4", "video/mp4"},
		{"movie.MP4", "video/mp4"},
		{"clip.avi", "video/x-msvideo"},
		{"clip.wmv", "video/x-ms-wmv"},
		{"clip.mkv", "video/x-matroska"},
		{"clip.rmvb", "application/vnd.rn-realmedia-vbr"},
		{"clip.ts", "video/mp2t"},
		{"clip.m2ts", "video/mp2t"},
		{"clip.mpg", "video/mpeg"},
		{"clip.mpeg", "video/mpeg"},
		{"VTS_01_1.VOB", "video/mpeg"},
		{"disc.iso", "application/x-iso9660-image"},
		{"cover.jpg", "image/jpeg"},
		{"subtitle.srt", "application/x-subrip"},
		{"page.html", ContentTypeOctetStream},
		{"script.js", ContentTypeOctetStream},
		{"vector.svg", ContentTypeOctetStream},
		{"noext", ContentTypeOctetStream},
		{"", ContentTypeOctetStream},
	}
	for _, c := range cases {
		if got := ContentTypeForName(c.name); got != c.want {
			t.Errorf("ContentTypeForName(%q) = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestContentDispositionInline(t *testing.T) {
	t.Parallel()
	cases := []string{"movie.mp4", "日本語 VOB.vob"}
	for _, name := range cases {
		h := ContentDispositionInline(name)
		if !strings.HasPrefix(h, "inline") {
			t.Fatalf("ContentDispositionInline(%q) = %q, want inline prefix", name, h)
		}
		mt, params, err := mime.ParseMediaType(h)
		if err != nil {
			t.Fatalf("解析失败: %v (%q)", err, h)
		}
		if mt != "inline" {
			t.Fatalf("mediatype = %q, want inline (%q)", mt, h)
		}
		if params["filename"] != name {
			t.Fatalf("解析文件名 = %q, want %q (%q)", params["filename"], name, h)
		}
		if got := countDispositionParam(h, "filename*"); got != 1 {
			t.Fatalf("filename* 出现 %d 次（必须恰好 1 次）: %q", got, h)
		}
	}
	if got := ContentDispositionInline(""); got != "inline" {
		t.Fatalf("ContentDispositionInline(\"\") = %q, want inline", got)
	}
}
