// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package tunnel

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/netutil"
	"github.com/cocomhub/sproxy/pkg/tunnel/mux"
	"github.com/cocomhub/sproxy/pkg/tunnel/xfer/xfertest"
)

// TestTunnelProto_Negotiation 锁定流帧版本协商（v1 兼容 + v2 自动升级）：
//
//   - 新客户端首请求走 v1（旧服务端可互通），看到响应 V>=2 后自动升级；
//   - 旧服务端（不认 V、固定 v1 帧）与新客户端可完整互通，客户端保持 v1；
//   - 旧客户端（不带 V、v1 帧）访问新服务端正常，且响应 meta 广告 V=2。
func TestTunnelProto_Negotiation(t *testing.T) {
	t.Parallel()

	t.Run("新客户端 + 新服务端：首请求 v1，次请求升级 v2", func(t *testing.T) {
		t.Parallel()
		local := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			_, _ = w.Write(append([]byte("ok:"), body...))
		})
		ts := httptest.NewServer(withTunnelKey(testKey, NewLocalHandler(nil, local, nil)))
		defer ts.Close()

		client, err := NewClient(testHexKey, ts.URL, 5*time.Second, nil)
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		if got := client.proto.Load(); got != 0 {
			t.Fatalf("新建 client 的 proto 应为 0（未学习 = v1），got %d", got)
		}

		for i, want := range []string{"ok:first", "ok:second"} {
			req, _ := http.NewRequest("POST", "/echo", strings.NewReader(strings.TrimPrefix(want, "ok:")))
			resp, derr := client.Do(req)
			if derr != nil {
				t.Fatalf("第 %d 次 Do: %v", i+1, derr)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK || string(body) != want {
				t.Fatalf("第 %d 次响应 = %d %q, want 200 %q", i+1, resp.StatusCode, body, want)
			}
			if i == 0 && client.proto.Load() < TunnelProtoV2 {
				t.Fatalf("首请求响应广告 V2 后应升级，got %d", client.proto.Load())
			}
		}
	})

	t.Run("新客户端 + 旧服务端（固定 v1）：双向互通且保持 v1", func(t *testing.T) {
		t.Parallel()
		ts := httptest.NewServer(withTunnelKey(testKey, oldV1Server(testKey)))
		defer ts.Close()

		client, err := NewClient(testHexKey, ts.URL, 5*time.Second, nil)
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		req, _ := http.NewRequest("POST", "/echo", strings.NewReader("payload"))
		resp, derr := client.Do(req)
		if derr != nil {
			t.Fatalf("Do: %v", derr)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || string(body) != "legacy" {
			t.Fatalf("响应 = %d %q", resp.StatusCode, body)
		}
		if got := client.proto.Load(); got >= TunnelProtoV2 {
			t.Fatalf("旧服务端未广告 V2，客户端不应升级，got %d", got)
		}
	})

	t.Run("旧客户端（v1 帧，无 V）+ 新服务端：正常响应且广告 V2", func(t *testing.T) {
		t.Parallel()
		local := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			_, _ = w.Write(append([]byte("ok:"), body...))
		})
		ts := httptest.NewServer(withTunnelKey(testKey, NewLocalHandler(nil, local, nil)))
		defer ts.Close()

		meta := Request{Method: "POST", URL: "/echo", Headers: map[string]string{}}
		metaJSON, _ := json.Marshal(meta)
		encMeta, err := Encrypt(testKey, metaJSON, []byte(AADMeta))
		if err != nil {
			t.Fatalf("Encrypt meta: %v", err)
		}
		var body bytes.Buffer
		if _, werr := EncryptStream(testKey, strings.NewReader("old"), &body, []byte(AADStream)); werr != nil {
			t.Fatalf("EncryptStream: %v", werr)
		}

		var reqBody bytes.Buffer
		_ = binary.Write(&reqBody, binary.BigEndian, uint32(len(encMeta)))
		reqBody.Write(encMeta)
		reqBody.Write(body.Bytes())

		hc := &http.Client{Transport: netutil.IsolatedTransport()}
		httpReq, _ := http.NewRequest("POST", ts.URL, &reqBody)
		httpReq.Header.Set("Content-Type", "application/x-tunnel-frame")
		httpResp, err := hc.Do(httpReq)
		if err != nil {
			t.Fatalf("POST: %v", err)
		}
		defer httpResp.Body.Close()

		var lenBuf [4]byte
		if _, rerr := io.ReadFull(httpResp.Body, lenBuf[:]); rerr != nil {
			t.Fatalf("read resp meta len: %v", rerr)
		}
		respMetaRaw := make([]byte, binary.BigEndian.Uint32(lenBuf[:]))
		if _, rerr := io.ReadFull(httpResp.Body, respMetaRaw); rerr != nil {
			t.Fatalf("read resp meta: %v", rerr)
		}
		plain, rerr := Decrypt(testKey, respMetaRaw, []byte(AADMeta))
		if rerr != nil {
			t.Fatalf("Decrypt resp meta: %v", rerr)
		}
		var respMeta Response
		if err := json.Unmarshal(plain, &respMeta); err != nil {
			t.Fatalf("unmarshal resp meta: %v", err)
		}
		if respMeta.V != TunnelProtoV2 {
			t.Fatalf("新服务端响应应广告 V=%d，got %d", TunnelProtoV2, respMeta.V)
		}
		var respBody bytes.Buffer
		if _, err := DecryptStream(testKey, httpResp.Body, &respBody, []byte(AADStream)); err != nil {
			t.Fatalf("DecryptStream: %v", err)
		}
		if got := respBody.String(); got != "ok:old" {
			t.Fatalf("响应体 = %q", got)
		}
	})
}

// oldV1Server 模拟旧版服务端：忽略 Request.V，请求体与响应体都固定 v1 帧，
// 响应 meta 不带 V。用于验证新客户端的兼容回落。
func oldV1Server(key []byte) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var lenBuf [4]byte
		if _, err := io.ReadFull(r.Body, lenBuf[:]); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		metaRaw := make([]byte, binary.BigEndian.Uint32(lenBuf[:]))
		if _, err := io.ReadFull(r.Body, metaRaw); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if _, err := Decrypt(key, metaRaw, []byte(AADMeta)); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		// 旧实现固定按 v1 解请求体（不认 V）。
		if _, err := DecryptStream(key, r.Body, io.Discard, []byte(AADStream)); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}

		respMetaJSON, _ := json.Marshal(Response{Proto: "HTTP/1.1", Status: http.StatusOK, ContentLength: -1})
		encMeta, _ := Encrypt(key, respMetaJSON, []byte(AADMeta))
		w.Header().Set(headerContentType, frameContentType)
		w.WriteHeader(http.StatusOK)
		var lb [4]byte
		binary.BigEndian.PutUint32(lb[:], uint32(len(encMeta)))
		_, _ = w.Write(lb[:])
		_, _ = w.Write(encMeta)
		if _, err := EncryptStream(key, strings.NewReader("legacy"), w, []byte(AADStream)); err != nil {
			return
		}
	})
}

// TestTunnelMuxProto_Negotiation 锁定 mux 隧道（`Tunnel.Do`）的同一套协商：
// 首请求 v1、次请求升级 v2，且服务端两种版本都能解（3 次往返全成功 + 客户端已升级）。
func TestTunnelMuxProto_Negotiation(t *testing.T) {
	t.Parallel()

	a, b := xfertest.Pipe()
	muxA := mux.New(a, mux.RoleDialer)
	muxB := mux.New(b, mux.RoleListener)
	defer muxA.Close()
	defer muxB.Close()

	tunA := NewTunnel(muxA, testKey)
	tunB := NewTunnel(muxB, testKey)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	srvErr := make(chan error, 1)
	go func() {
		srvErr <- tunB.Serve(ctx, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			_, _ = w.Write(append([]byte("ok:"), body...))
		}))
	}()

	for i, payload := range []string{"one", "two", "three"} {
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "/echo", strings.NewReader(payload))
		resp, err := tunA.Do(req)
		if err != nil {
			t.Fatalf("第 %d 次 Do: %v", i+1, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if got, want := string(body), "ok:"+payload; got != want {
			t.Fatalf("第 %d 次响应 = %q, want %q", i+1, got, want)
		}
	}
	if tunA.proto.Load() < TunnelProtoV2 {
		t.Fatalf("mux 客户端首响应后应升级 v2，got %d", tunA.proto.Load())
	}
	cancel()
	<-srvErr
}
