// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package databackup

import "os"

func describeUnsupportedEntry(_ string, _ os.FileMode) string {
	return "特殊文件"
}
