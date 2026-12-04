# Copyright 2026 The Cocomhub Authors. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
"""restore.py 的纯函数/决策单测（不依赖网络；用 stub 替换 sclient）。

运行： python3 tools/blob-restore/restore_test.py
"""
import json
import os
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import restore  # noqa: E402


class FakeRunner:
    """替换 restore.run：按命令返回预置输出。"""

    def __init__(self, handlers):
        self.handlers = handlers
        self.calls = []

    def __call__(self, cmd, timeout=0):
        self.calls.append(cmd)
        for pred, resp in self.handlers:
            if pred(cmd):
                return resp
        return 1, "unexpected command: %s" % (cmd,)


def meta_json(extra, size=10, checksum=""):
    return json.dumps({"size": size, "checksum": checksum}) + "\n" + json.dumps({"extra": extra})


class TestRestoreDecisions(unittest.TestCase):
    def setUp(self):
        self._orig_run = restore.run

    def tearDown(self):
        restore.run = self._orig_run

    def args(self, apply=False):
        a = type("A", (), {})()
        a.volume = "baidu"
        a.sclient = "sclient"
        a.apply = apply
        a.timeout = 5
        a.poll_interval = 1
        return a

    def test_no_source_url_does_not_apply(self):
        restore.run = FakeRunner([
            (lambda c: "meta" in c, (0, meta_json({"checksum": "abc"}, checksum="abc"))),
        ])
        rec = restore.restore_one(self.args(apply=True), "a/b.mp4")
        self.assertEqual(rec["status"], "no_source_url")
        # 关键：没有 URL 时**绝不能**提交 cloud-download（不得盲目覆盖）。
        self.assertFalse(any("cloud-download" in c for c in restore.run.calls))

    def test_no_checksum_refuses_to_overwrite(self):
        restore.run = FakeRunner([
            (lambda c: "meta" in c, (0, meta_json({"source_url": "https://x/y"}, checksum=""))),
        ])
        rec = restore.restore_one(self.args(apply=True), "a/b.mp4")
        self.assertEqual(rec["status"], "no_checksum")
        self.assertFalse(any("cloud-download" in c for c in restore.run.calls))

    def test_dry_run_only_plans(self):
        restore.run = FakeRunner([
            (lambda c: "meta" in c, (0, meta_json({"source_url": "https://x/y", "checksum": "AB"}, checksum="AB"))),
        ])
        rec = restore.restore_one(self.args(apply=False), "a/b.mp4")
        self.assertEqual(rec["status"], "planned")
        self.assertFalse(any("cloud-download" in c for c in restore.run.calls))

    def test_source_unavailable_is_recorded_without_data_change(self):
        restore.run = FakeRunner([
            (lambda c: "meta" in c, (0, meta_json({"source_url": "https://x/y", "checksum": "AB"}, checksum="AB"))),
            (lambda c: "cloud-download" in c, (1, "sclient: 链式下载失败: unexpected EOF")),
        ])
        rec = restore.restore_one(self.args(apply=True), "a/b.mp4")
        self.assertEqual(rec["status"], "source_unavailable")
        self.assertIn("EOF", rec["detail"])
        # 源失败后不得再做任何验证/改动动作（trace 也不应被调用）。
        self.assertFalse(any("trace" in c for c in restore.run.calls))

    def test_restored_requires_checksum_match_and_trace_clean(self):
        def trace_pred(c):
            return "trace" in c
        restore.run = FakeRunner([
            (lambda c: "meta" in c, (0, meta_json({"source_url": "https://x/y", "checksum": "AB"}, checksum="AB"))),
            (lambda c: "cloud-download" in c, (0, "下载完成")),
            (trace_pred, (0, "无差异")),
        ])
        rec = restore.restore_one(self.args(apply=True), "a/b.mp4")
        self.assertEqual(rec["status"], "restored")

    def test_verify_failed_when_trace_still_missing(self):
        restore.run = FakeRunner([
            (lambda c: "meta" in c, (0, meta_json({"source_url": "https://x/y", "checksum": "AB"}, checksum="AB"))),
            (lambda c: "cloud-download" in c, (0, "下载完成")),
            (lambda c: "trace" in c, (3, "[blob_missing] .../AAA")),
        ])
        rec = restore.restore_one(self.args(apply=True), "a/b.mp4")
        self.assertEqual(rec["status"], "verify_failed")
        self.assertIn("trace_still_missing", rec["detail"])

    def test_issue_rels_strips_owner_and_bucket_and_dedupes(self):
        items = [
            {"kind": "blob_chunk_missing", "volume": "baidu", "path": "ak-1/user/a/x.mp4"},
            {"kind": "blob_chunk_missing", "volume": "baidu", "path": "ak-1/user/a/x.mp4"},
            {"kind": "blob_chunk_missing", "volume": "other", "path": "ak-1/user/a/y.mp4"},
            {"kind": "blob_delete_failed", "volume": "baidu", "path": "ak-1/user/a/z.mp4"},
        ]
        with tempfile.NamedTemporaryFile("w", suffix=".json", delete=False, encoding="utf-8") as f:
            json.dump(items, f)
            path = f.name
        try:
            self.assertEqual(restore.issue_rels(path, "baidu"), ["a/x.mp4"])
        finally:
            os.unlink(path)


if __name__ == "__main__":
    unittest.main(verbosity=2)
