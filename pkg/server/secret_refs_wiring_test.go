// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"reflect"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

func TestSecretRefVolumes_OwnerScoped(t *testing.T) {
	t.Parallel()
	set := registry.NewSet([]volume.Volume{
		{Name: "globalref", Extra: map[string]any{"secret_url": "secrets://default-secrets/k"}},
		{Name: "alicev", Owner: "alice", Extra: map[string]any{"secret_url": "secrets://default-secrets/k"}},
		{Name: "bobv", Owner: "bob", Extra: map[string]any{"secret_url": "secrets://default-secrets/k"}},
		{Name: "other", Owner: "alice", Extra: map[string]any{"secret_url": "secrets://mykeys/k"}},
	}, nil, nil, nil, "")
	h := &Handlers{volSet: set}
	if got := h.secretRefVolumes("alice", "k"); !reflect.DeepEqual(got, []string{"alicev", "globalref"}) {
		t.Fatalf("alice refs = %v, want [alicev globalref]", got)
	}
	if got := h.secretRefVolumes("bob", "k"); !reflect.DeepEqual(got, []string{"bobv", "globalref"}) {
		t.Fatalf("bob refs = %v, want [bobv globalref]", got)
	}
	if got := h.secretRefVolumes("alice", "missing"); len(got) != 0 {
		t.Fatalf("missing refs = %v, want empty", got)
	}
	var nilH *Handlers
	if got := nilH.secretRefVolumes("alice", "k"); got != nil {
		t.Fatalf("nil handler refs = %v, want nil", got)
	}
}
