// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build unix && !linux

package cache

// openNoFollowAt 在其他 Unix 上直接用逐段 openat（无 openat2）。
func openNoFollowAt(rootFd int, rel string) (int, error) { return openNoFollowWalk(rootFd, rel) }
