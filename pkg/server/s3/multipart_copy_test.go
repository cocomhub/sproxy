// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

import (
	"encoding/xml"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func (f *testFixture) putPartCopy(key, uploadID string, num int, source, rng string) *httptest.ResponseRecorder {
	f.t.Helper()
	target := fmt.Sprintf("/s3/%s?partNumber=%d&uploadId=%s", key, num, uploadID)
	req := httptest.NewRequest(http.MethodPut, target, nil)
	signRequest(req, nil, time.Now(), testS3SKHex())
	req.Header.Set("x-amz-copy-source", source)
	if rng != "" {
		req.Header.Set("x-amz-copy-source-range", rng)
	}
	rec := httptest.NewRecorder()
	f.svc.Handler(rec, req)
	return rec
}

func parseCopyPartETag(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("UploadPartCopy = %d body=%q", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Header().Get("Content-Type"), "xml") {
		t.Fatalf("Content-Type=%q want xml", rec.Header().Get("Content-Type"))
	}
	var out struct {
		ETag string `xml:"ETag"`
	}
	if err := xml.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("parse CopyPartResult: %v body=%q", err, rec.Body.String())
	}
	if out.ETag == "" {
		t.Fatalf("CopyPartResult 缺 ETag: %q", rec.Body.String())
	}
	return out.ETag
}

func TestUploadPartCopy_RangeAndMixedComplete(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("short")
	}
	f := newTestFixture(t)
	data := make([]byte, 5000)
	for i := range data {
		data[i] = byte((i*29 + 7) & 255)
	}
	f.writeUserFile("src-copy.bin", data)
	key := "dst-copy.bin"
	uploadID := f.initiate(key)

	full := parseCopyPartETag(t, f.putPartCopy(key, uploadID, 1, "/src-copy.bin", ""))
	if NormalizeETag(full) != md5Hex(data) {
		t.Fatalf("part1 ETag=%q want %q", full, md5Hex(data))
	}
	part2 := data[100:400]
	rng := parseCopyPartETag(t, f.putPartCopy(key, uploadID, 2, "/src-copy.bin", "bytes=100-399"))
	if NormalizeETag(rng) != md5Hex(part2) {
		t.Fatalf("part2 ETag=%q want %q", rng, md5Hex(part2))
	}
	normal := []byte("normal-put-part")
	if rec := f.putPart(key, uploadID, 3, normal); rec.Code != http.StatusOK {
		t.Fatalf("normal part = %d body=%q", rec.Code, rec.Body.String())
	}
	rec := f.complete(key, uploadID, []CompletePart{
		{PartNumber: 1, ETag: `"` + NormalizeETag(full) + `"`},
		{PartNumber: 2, ETag: NormalizeETag(rng)},
		{PartNumber: 3, ETag: md5Hex(normal)},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("complete = %d body=%q", rec.Code, rec.Body.String())
	}
	want := append(append(append([]byte{}, data...), part2...), normal...)
	if got := f.readUserFile(t, key); got != string(want) {
		t.Fatalf("目标内容长度=%d want=%d", len(got), len(want))
	}
}

func TestUploadPartCopy_RejectsInvalidRangesAndSource(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	data := make([]byte, 1000)
	f.writeUserFile("src-invalid.bin", data)
	key := "dst-invalid.bin"
	uploadID := f.initiate(key)

	cases := []struct {
		name   string
		source string
		rng    string
		want   int
	}{
		{"源不存在", "/missing-source.bin", "", http.StatusNotFound},
		{"缺范围格式", "/src-invalid.bin", "100-200", http.StatusBadRequest},
		{"起点大于终点", "/src-invalid.bin", "bytes=200-100", http.StatusBadRequest},
		{"后缀范围不支持", "/src-invalid.bin", "bytes=-100", http.StatusBadRequest},
		{"范围越界", "/src-invalid.bin", "bytes=0-1000", http.StatusRequestedRangeNotSatisfiable},
		{"多区间不支持", "/src-invalid.bin", "bytes=0-1,4-5", http.StatusBadRequest},
	}
	for _, tc := range cases {
		rec := f.putPartCopy(key, uploadID, 1, tc.source, tc.rng)
		if rec.Code != tc.want {
			t.Fatalf("%s: status=%d want %d body=%q", tc.name, rec.Code, tc.want, rec.Body.String())
		}
	}
	if f.exists(f.partRel(uploadID, 1)) {
		t.Fatal("失败的上传不应留下 part 文件")
	}
}
