// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretsview

import (
	"reflect"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

func TestReferencedVolumes_OwnerScoped(t *testing.T) {
	t.Parallel()
	set := registry.NewSet([]volume.Volume{
		{Name: "globalref", Extra: map[string]any{"secret_url": "secrets://default-secrets/k"}},
		{Name: "alicev", Owner: "alice", Extra: map[string]any{"secret_url": "secrets://default-secrets/k"}},
		{Name: "bobv", Owner: "bob", Extra: map[string]any{"secret_url": "secrets://default-secrets/k"}},
		{Name: "other", Owner: "alice", Extra: map[string]any{"secret_url": "secrets://mykeys/k"}},
	}, nil, nil, nil, "")
	t.Cleanup(func() { _ = set.Close() })
	if got := ReferencedVolumes(set, "alice", "k"); !reflect.DeepEqual(got, []string{"alicev", "globalref"}) {
		t.Fatalf("alice refs = %v, want [alicev globalref]", got)
	}
	if got := ReferencedVolumes(set, "bob", "k"); !reflect.DeepEqual(got, []string{"bobv", "globalref"}) {
		t.Fatalf("bob refs = %v, want [bobv globalref]", got)
	}
	if got := ReferencedVolumes(set, "alice", "missing"); len(got) != 0 {
		t.Fatalf("missing refs = %v, want empty", got)
	}
	if got := ReferencedVolumes(nil, "alice", "k"); got != nil {
		t.Fatalf("nil set refs = %v, want nil", got)
	}
}
