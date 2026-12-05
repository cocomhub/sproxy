// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// superseded_meta_helper_test.go：superseded 收敛用例的底层夹具（本地 FS + 真加密 meta blob）。

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// supersededTestSecret 是用例密钥（通用假数据）。
var supersededTestSecret = []byte("superseded-test-secret-0001")

type supersededTestInner struct {
	root string
	fs   *SecretdataFS
	// 生产实现（LocalFS）：用例只需 inner.Stat/Delete/OpenRead。
	innerFS syncpkg.FS
}

func newSupersededTestInner(t *testing.T) *supersededTestInner {
	t.Helper()
	root := t.TempDir()
	lf := syncpkg.NewLocalFS(root, nil)
	av, aerr := shardseal.ResolveAlgorithm(testAlgo)
	if aerr != nil {
		t.Fatalf("ResolveAlgorithm(%s): %v", testAlgo, aerr)
	}
	return &supersededTestInner{root: root, innerFS: lf,
		fs: &SecretdataFS{inner: lf, secret: supersededTestSecret, algoVer: av,
			opts: Options{Algorithm: testAlgo}}}
}

// putMeta 在 ctr/ 下写一个**真实加密**的 meta blob（版本/内容可自定义），返回 blob 名。
func (s *supersededTestInner) putMeta(t *testing.T, name string, ver int64, contentSeed string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(s.root, "ctr"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	blob, err := s.fs.encryptTestMeta(ver, contentSeed)
	if err != nil {
		t.Fatalf("encryptTestMeta: %v", err)
	}
	if werr := os.WriteFile(filepath.Join(s.root, "ctr", name), blob, 0o600); werr != nil {
		t.Fatalf("write meta: %v", werr)
	}
	return name
}

func (s *supersededTestInner) exists(name string) bool {
	_, err := os.Stat(filepath.Join(s.root, "ctr", name))
	return err == nil
}

// seedHash 把内容种子转成**合法 64 hex**（meta 校验要求），保证不同种子 ⇒ 不同摘要。
func seedHash(seed string) string {
	sum := sha256.Sum256([]byte(seed))
	return hex.EncodeToString(sum[:])
}

// encryptTestMeta 构造一个指定版本的最小 meta，并用**生产加密路径**封装（含内嵌盐）。
//
// 复用 `encryptMetaBlob`（唯一实现）：它按 `Meta.Salt` 派生 key ⇒ 解密侧 `decryptBlob`
// 读内嵌盐即可还原 ⇒ 用例覆盖真实加解密链路。
func (s *SecretdataFS) encryptTestMeta(ver int64, seed string) ([]byte, error) {
	salt := make([]byte, shardseal.SaltLen)
	for i := range salt {
		salt[i] = byte(i*7 + len(seed))
	}
	m := &shardseal.Meta{
		Version: 1, Algorithm: "test/algo", AlgoVersion: s.algoVer, KDF: "scrypt",
		Salt:        base64.StdEncoding.EncodeToString(salt),
		BaseVersion: ver,
		Original:    shardseal.OriginalInfo{Name: seed, Size: 1, SHA256: seedHash(seed)},
	}
	_, blob, err := s.encryptMetaBlob(m)
	return blob, err
}
