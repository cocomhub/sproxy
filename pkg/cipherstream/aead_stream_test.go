// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cipherstream

import (
	"bytes"
	"io"
	"testing"
)

func TestAEADStream_RoundTripSizes(t *testing.T) {
	t.Parallel()
	key := bytes.Repeat([]byte{0x42}, 32)
	cfg := AEADConfig{Magic: []byte("SPBK1\x00"), ChunkSize: 64, Label: "backup"}
	for _, size := range []int{0, 1, 63, 64, 65, 128, 193} {
		plain := bytes.Repeat([]byte("abcdefgh"), (size+7)/8)[:size]
		var enc bytes.Buffer
		w, werr := NewAEADWriter(key, &enc, cfg)
		if werr != nil {
			t.Fatal(werr)
		}
		if _, werr = w.Write(plain); werr != nil {
			t.Fatal(werr)
		}
		if werr = w.Close(); werr != nil {
			t.Fatal(werr)
		}
		r, rerr := NewAEADReader(key, bytes.NewReader(enc.Bytes()), cfg)
		if rerr != nil {
			t.Fatalf("size %d reader: %v", size, rerr)
		}
		got, rerr := io.ReadAll(r)
		if rerr != nil {
			t.Fatalf("size %d decrypt: %v", size, rerr)
		}
		if !bytes.Equal(got, plain) {
			t.Fatalf("size %d roundtrip mismatch", size)
		}
	}
}

func TestAEADStream_DetectsTamperTruncateAndTrailing(t *testing.T) {
	t.Parallel()
	key := bytes.Repeat([]byte{0x11}, 32)
	cfg := AEADConfig{Magic: []byte("SPBK1\x00"), ChunkSize: 16, Label: "backup"}
	var enc bytes.Buffer
	w, werr := NewAEADWriter(key, &enc, cfg)
	if werr != nil {
		t.Fatal(werr)
	}
	if _, werr = w.Write(bytes.Repeat([]byte{0x7a}, 40)); werr != nil {
		t.Fatal(werr)
	}
	if werr = w.Close(); werr != nil {
		t.Fatal(werr)
	}
	raw := enc.Bytes()
	if r, rerr := NewAEADReader(bytes.Repeat([]byte{0x22}, 32), bytes.NewReader(raw), cfg); rerr == nil {
		if _, derr := io.ReadAll(r); derr == nil {
			t.Fatal("wrong key should fail on decrypt")
		}
	}
	bad := append([]byte(nil), raw...)
	bad[len(bad)-1] ^= 0xff
	badReader, badErr := NewAEADReader(key, bytes.NewReader(bad), cfg)
	if badErr != nil {
		t.Fatal(badErr)
	}
	if _, readErr := io.ReadAll(badReader); readErr == nil {
		t.Fatal("tampered tag should fail")
	}
	trunc := raw[:len(raw)-10]
	truncReader, truncErr := NewAEADReader(key, bytes.NewReader(trunc), cfg)
	if truncErr == nil {
		_, truncErr = io.ReadAll(truncReader)
	}
	if truncErr == nil {
		t.Fatal("truncated archive should fail")
	}
	trail := append(append([]byte(nil), raw...), 'x')
	trailReader, _ := NewAEADReader(key, bytes.NewReader(trail), cfg)
	if _, readErr := io.ReadAll(trailReader); readErr == nil {
		t.Fatal("trailing bytes after final frame should fail")
	}
	badFlags := append([]byte(nil), raw...)
	off := len(cfg.Magic) + 14 + 4
	badFlags[off] = 0x80
	flagReader, _ := NewAEADReader(key, bytes.NewReader(badFlags), cfg)
	if _, readErr := io.ReadAll(flagReader); readErr == nil {
		t.Fatal("invalid flags should fail")
	}
}
