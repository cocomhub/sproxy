// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"net/http"
	"strings"
	"testing"
)

func TestDownloadHeaders_MediaContentType(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	writeUserFile(t, env, "alice", "user/a.vob", "AAA")
	withFileResolve(t, env, "alice")

	rr := env.serve(env.svc.Download, "alice", "GET", "/download?filename=a.vob")
	if rr.Code != http.StatusOK {
		t.Fatalf("应 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get(headerContentType); got != "video/mpeg" {
		t.Fatalf("Content-Type=%q want video/mpeg", got)
	}
	if got := rr.Header().Get("Content-Disposition"); !strings.Contains(got, "attachment") {
		t.Fatalf("Content-Disposition=%q 应含 attachment", got)
	}
}
