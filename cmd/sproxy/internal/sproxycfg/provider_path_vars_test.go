// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sproxycfg

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/config"
)

func TestViperProvider_ConfigDirAndPathVars(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	base := filepath.Join(dir, "base")
	if err := os.WriteFile(filepath.Join(dir, "sproxy.paths.yaml"), []byte("variables:\n  BASE_DIR: "+base+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "sproxy.yaml")
	if err := os.WriteFile(cfgPath, []byte("base_dir: ${BASE_DIR}\nstorage_root: data\npath_vars:\n  EXTRA: "+filepath.Join(dir, "extra")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadFromProvider(New(cfgPath))
	if err != nil {
		t.Fatalf("LoadFromProvider: %v", err)
	}
	if cfg.BaseDir != base || cfg.StorageRoot != filepath.Join(base, "data") {
		t.Fatalf("base_dir/path vars 未解析: base=%q storage=%q", cfg.BaseDir, cfg.StorageRoot)
	}
	if len(cfg.PathVars) == 0 {
		t.Fatalf("config path_vars 丢失: %+v", cfg.PathVars)
	}
}
