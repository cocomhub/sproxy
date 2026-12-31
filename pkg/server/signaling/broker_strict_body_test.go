// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package signaling

import (
	"net/http"
	"testing"

	"github.com/cocomhub/sproxy/pkg/tunnel/hub"
)

// TestSignalBroker_StrictBody 信令消息体必须严格解析：未知字段 / 尾随 JSON 或垃圾
// ⇒ 400（不得入队/持久化，旧实现会接受并投递）。
func TestSignalBroker_StrictBody(t *testing.T) {
	t.Parallel()
	const valid = `{"to":"peer-b","sdp":"v=0"}`
	cases := []struct{ name, body string }{
		{"unknown_field", `{"to":"peer-b","sdp":"v=0","typo":1}`},
		{"trailing_json", valid + `{"to":"peer-a"}`},
		{"trailing_garbage", valid + `garbage`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := newSignalTestBroker(t)
			w := newRecordingResponse()
			b.HandleSignalPost(w, signalReq(http.MethodPost, "/api/signal/offer", "peer-a", c.body), hub.SignalOffer)
			if w.code != http.StatusBadRequest {
				t.Fatalf("%s：status=%d want 400", c.name, w.code)
			}
			if w.code == http.StatusAccepted {
				t.Fatalf("%s：非法消息不得入队", c.name)
			}
		})
	}
}

type recordingResponse struct {
	header http.Header
	code   int
}

func newRecordingResponse() *recordingResponse {
	return &recordingResponse{header: http.Header{}}
}

func (r *recordingResponse) Header() http.Header         { return r.header }
func (r *recordingResponse) Write(b []byte) (int, error) { return len(b), nil }
func (r *recordingResponse) WriteHeader(code int)        { r.code = code }
