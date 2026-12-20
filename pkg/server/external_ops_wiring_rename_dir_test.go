// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"testing"
)

func TestExternalVolumeOps_ExternalRenameDirZeroValueSafe(t *testing.T) {
	t.Parallel()
	var o externalVolumeOps
	handled, err := o.ExternalRenameDir(context.Background(), "alice", "ext", "old", "new")
	if handled || err != nil {
		t.Fatalf("zero value should be nil-safe (false,nil), got (%v,%v)", handled, err)
	}
}

func TestExternalVolumeOps_ExternalRenameForceZeroValueSafe(t *testing.T) {
	t.Parallel()
	var o externalVolumeOps
	handled, err := o.ExternalRenameForce(context.Background(), "alice", "ext", "old", "new", "", true)
	if handled || err != nil {
		t.Fatalf("zero value should be nil-safe (false,nil), got (%v,%v)", handled, err)
	}
}
