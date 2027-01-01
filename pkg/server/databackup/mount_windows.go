// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package databackup

func diskFreeBytes(_ string) (uint64, bool, error) {
	return 0, false, nil
}

func deviceID(_ string) (uint64, error) {
	return 0, nil
}
