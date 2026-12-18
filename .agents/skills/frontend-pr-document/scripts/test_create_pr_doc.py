#!/usr/bin/env python3
"""Unit and mock-server tests for create_pr_doc.py (stdlib only)."""

from __future__ import annotations

import contextlib
import http.server
import importlib.util
import io
import json
import os
from pathlib import Path
import tempfile
import threading
import unittest
from unittest import mock

SCRIPT_PATH = Path(__file__).with_name("create_pr_doc.py")
SPEC = importlib.util.spec_from_file_location("create_pr_doc", SCRIPT_PATH)
assert SPEC and SPEC.loader
MOD = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(MOD)

# Minimal valid 1x1 PNG.
TINY_PNG = (
    b"\x89PNG\r\n\x1a\n"
    b"\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x02\x00\x00\x00\x90wS\xde"
    b"\x00\x00\x00\x0cIDATx\x9cc\xf8\xcf\xc0\x00\x00\x03\x01\x01\x00\x18\xdd\x8d\xb0"
    b"\x00\x00\x00\x00IEND\xaeB`\x82"
)
DOCUMENTS_URL = "https://console-dev.railgrid.ai/org-example/ws-example/addons/worksuite/documents"
CLUSTER = "cluster-example"


class _MockWorksuiteState:
    def __init__(self) -> None:
        self.calls: list[dict[str, object]] = []
        self.check_status = 200
        self.check_body: dict[str, object] = {"data": {"items": [{"name": "doc-existing"}]}}
        self.fail_upload_status = 0
        self.fail_edit_status = 0
        self.doc_name = "doc-1234abcd"
        self.doc_uid = "uid-1234"
        self.upload_counter = 0


def _make_handler(state: _MockWorksuiteState):
    class Handler(http.server.BaseHTTPRequestHandler):
        def log_message(self, format: str, *args: object) -> None:  # noqa: A002
            return

        def _send_json(self, status: int, payload: dict[str, object]) -> None:
            raw = json.dumps(payload).encode("utf-8")
            self.send_response(status)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(raw)))
            self.end_headers()
            self.wfile.write(raw)

        def do_POST(self) -> None:  # noqa: N802
            length = int(self.headers.get("Content-Length", "0"))
            body = self.rfile.read(length)
            state.calls.append(
                {
                    "path": self.path,
                    "auth": self.headers.get("Authorization"),
                    "user_agent": self.headers.get("User-Agent"),
                    "content_type": self.headers.get("Content-Type", ""),
                    "body": body,
                }
            )
            if self.path.endswith("/documentlibraries/default/list-documents"):
                self._send_json(state.check_status, state.check_body)
                return
            if self.path.endswith("/documentlibraries/default/create-document"):
                self._send_json(
                    200,
                    {"data": {"document": {"name": state.doc_name, "uid": state.doc_uid}}},
                )
                return
            if self.path.endswith(f"/documents/{state.doc_name}/upload-image"):
                if state.fail_upload_status:
                    self._send_json(state.fail_upload_status, {"error": "upload boom"})
                    return
                state.upload_counter += 1
                self._send_json(201, {"data": {"id": f"img-{state.upload_counter}"}})
                return
            if self.path.endswith(f"/documents/{state.doc_name}/edit"):
                if state.fail_edit_status:
                    self._send_json(state.fail_edit_status, {"error": "edit boom"})
                    return
                self._send_json(200, {"data": {"document": {"name": state.doc_name}}})
                return
            self._send_json(404, {"error": f"unexpected path {self.path}"})

    return Handler


class CreatePRDocTests(unittest.TestCase):
    def setUp(self) -> None:
        self._tmpdir = tempfile.TemporaryDirectory()
        self.tmp = Path(self._tmpdir.name)
        self.before = self.tmp / "before.png"
        self.after = self.tmp / "after.png"
        self.before.write_bytes(TINY_PNG)
        self.after.write_bytes(TINY_PNG)

    def tearDown(self) -> None:
        self._tmpdir.cleanup()

    def _run_main(self, args: list[str], env: dict[str, str]) -> tuple[int, str, str]:
        stdout = io.StringIO()
        stderr = io.StringIO()
        with (
            mock.patch.dict(os.environ, env, clear=True),
            contextlib.redirect_stdout(stdout),
            contextlib.redirect_stderr(stderr),
        ):
            code = MOD.main(args)
        return code, stdout.getvalue(), stderr.getvalue()

    def _start_server(self) -> tuple[http.server.ThreadingHTTPServer, _MockWorksuiteState, str]:
        state = _MockWorksuiteState()
        server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), _make_handler(state))
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(server.shutdown)
        self.addCleanup(server.server_close)
        port = server.server_address[1]
        return server, state, f"http://127.0.0.1:{port}"

    def _base_env(self, api_url: str) -> dict[str, str]:
        return {
            "RAILGRID_DEV_API_URL": api_url,
            "RAILGRID_DEV_CLUSTER": CLUSTER,
            "RAILGRID_DEV_DOCUMENTS_URL": DOCUMENTS_URL,
            "RAILGRID_DEV_TOKEN": "test-token",
            "RAILGRID_DEV_ENV_FILE": str(self.tmp / "nonexistent.env"),
        }

    def test_parse_mcp_and_documents_urls(self) -> None:
        api, cluster = MOD.parse_mcp_url(
            "https://api-dev.railgrid.ai/services/mcp/clusters/org%3Aws/mcp/"
        )
        self.assertEqual(api, "https://api-dev.railgrid.ai")
        self.assertEqual(cluster, "org:ws")
        with self.assertRaises(ValueError):
            MOD.parse_mcp_url("https://api-dev.railgrid.ai/wrong/path")

        self.assertEqual(MOD.parse_documents_url(DOCUMENTS_URL + "/"), DOCUMENTS_URL)
        self.assertEqual(
            MOD.canonical_doc_url(DOCUMENTS_URL, "doc-1"),
            f"{DOCUMENTS_URL}/documents/doc-1",
        )
        with self.assertRaises(ValueError):
            MOD.parse_documents_url("https://console-dev.railgrid.ai/org-example/ws-example")

    def test_resolve_credentials_env_precedence_and_missing_vars(self) -> None:
        env_file = self.tmp / "creds.env"
        env_file.write_text(
            "\n".join(
                [
                    "# comment",
                    f'RAILGRID_DEV_DOCUMENTS_URL="{DOCUMENTS_URL}"',
                    "RAILGRID_DEV_MCP_URL=https://api-dev.railgrid.ai/services/mcp/clusters/from-file/mcp",
                    "export RAILGRID_DEV_TOKEN='from-file-token'",
                ]
            )
            + "\n",
            encoding="utf-8",
        )
        with mock.patch.dict(os.environ, {"RAILGRID_DEV_TOKEN": "from-env-token"}, clear=True):
            creds = MOD.resolve_credentials(str(env_file))
        self.assertEqual(creds["token"], "from-env-token")
        self.assertEqual(creds["api_url"], "https://api-dev.railgrid.ai")
        self.assertEqual(creds["cluster"], "from-file")
        self.assertEqual(creds["documents_url"], DOCUMENTS_URL)

        with (
            mock.patch.dict(os.environ, {}, clear=True),
            self.assertRaisesRegex(RuntimeError, "RAILGRID_DEV_DOCUMENTS_URL"),
        ):
            MOD.resolve_credentials(str(self.tmp / "missing.env"))

    def test_prevalidation_rejects_bad_upload_and_markdown_args_without_http(self) -> None:
        _, state, api_url = self._start_server()
        env = self._base_env(api_url)

        # --upload without --markdown-file
        code, _, err = self._run_main(
            [
                "--title",
                "PR: Test",
                "--pair",
                f"View::{self.before}::{self.after}",
                "--upload",
                f"extra={self.before}",
            ],
            env,
        )
        self.assertEqual(code, 1)
        self.assertIn("--upload requires --markdown-file", err)

        # Empty / whitespace-only --markdown-file
        empty_md = self.tmp / "empty.md"
        empty_md.write_text("   \n\t\n", encoding="utf-8")
        code, _, err = self._run_main(
            ["--title", "PR: Test", "--markdown-file", str(empty_md)], env
        )
        self.assertEqual(code, 1)
        self.assertIn("--markdown-file must not be empty", err)

        # Non-empty --markdown-file with zero images total
        text_only_md = self.tmp / "text.md"
        text_only_md.write_text("Hello world\n", encoding="utf-8")
        code, _, err = self._run_main(
            ["--title", "PR: Test", "--markdown-file", str(text_only_md)], env
        )
        self.assertEqual(code, 1)
        self.assertIn("At least one screenshot", err)

        # Unused --upload key
        code, _, err = self._run_main(
            [
                "--title",
                "PR: Test",
                "--markdown-file",
                str(text_only_md),
                "--upload",
                f"unused={self.before}",
            ],
            env,
        )
        self.assertEqual(code, 1)
        self.assertIn("unused", err)

        # Missing --upload key
        ref_md = self.tmp / "ref.md"
        ref_md.write_text("![shot]({{image:shot1}})\n", encoding="utf-8")
        code, _, err = self._run_main(
            ["--title", "PR: Test", "--markdown-file", str(ref_md)], env
        )
        self.assertEqual(code, 1)
        self.assertIn("shot1", err)

        # Duplicate --upload key
        code, _, err = self._run_main(
            [
                "--title",
                "PR: Test",
                "--markdown-file",
                str(ref_md),
                "--upload",
                f"shot1={self.before}",
                "--upload",
                f"shot1={self.after}",
            ],
            env,
        )
        self.assertEqual(code, 1)
        self.assertIn("Duplicate --upload key", err)

        self.assertEqual(state.calls, [])

    def test_check_happy_and_error_hints(self) -> None:
        _, state, api_url = self._start_server()
        env = self._base_env(api_url)

        code, out, err = self._run_main(["--check", "--json"], env)
        self.assertEqual(code, 0, err)
        payload = json.loads(out)
        self.assertTrue(payload["ok"])
        self.assertEqual(payload["documentsUrl"], DOCUMENTS_URL)
        self.assertEqual(state.calls[0]["user_agent"], "railgrid-frontend-pr-document/1.0")
        self.assertEqual(state.calls[0]["auth"], "Bearer test-token")

        state.check_status = 401
        state.check_body = {"error": "unauthorized"}
        code, _, err = self._run_main(["--check"], env)
        self.assertEqual(code, 1)
        self.assertIn("token invalid, revoked, or expired", err)

        state.check_status = 403
        state.check_body = {"error": "forbidden"}
        code, _, err = self._run_main(["--check"], env)
        self.assertEqual(code, 1)
        self.assertIn("token lacks permission", err)

        state.check_status = 403
        state.check_body = {"cloudflare_error": True, "error_code": 1010}
        code, _, err = self._run_main(["--check"], env)
        self.assertEqual(code, 1)
        self.assertIn("blocked by Cloudflare", err)

    def test_create_with_pair_and_with_markdown_template(self) -> None:
        _, state, api_url = self._start_server()
        env = self._base_env(api_url)

        code, out, err = self._run_main(
            [
                "--title",
                "PR: Tiny tweak",
                "--pair",
                f"Home::{self.before}::{self.after}",
                "--json",
            ],
            env,
        )
        self.assertEqual(code, 0, err)
        payload = json.loads(out)
        self.assertEqual(payload["url"], f"{DOCUMENTS_URL}/documents/{state.doc_name}")
        self.assertEqual(len(payload["images"]), 2)
        edit_call = state.calls[-1]
        edit_body = json.loads(edit_call["body"].decode("utf-8"))
        self.assertIn("worksuite-image://img-1", edit_body["input"]["markdown"])
        self.assertIn("worksuite-image://img-2", edit_body["input"]["markdown"])

        state.calls.clear()
        tpl = self.tmp / "tpl.md"
        tpl.write_text("Before: ![]({{image:b}})\nAfter: ![]({{image:a}})\n", encoding="utf-8")
        code, out, err = self._run_main(
            [
                "--title",
                "PR: Custom layout",
                "--markdown-file",
                str(tpl),
                "--upload",
                f"b={self.before}",
                "--upload",
                f"a={self.after}",
                "--json",
            ],
            env,
        )
        self.assertEqual(code, 0, err)
        payload = json.loads(out)
        self.assertEqual(len(payload["images"]), 2)
        edit_body = json.loads(state.calls[-1]["body"].decode("utf-8"))
        self.assertNotIn("{{image:", edit_body["input"]["markdown"])
        self.assertIn("worksuite-image://img-3", edit_body["input"]["markdown"])
        self.assertIn("worksuite-image://img-4", edit_body["input"]["markdown"])

    def test_midflight_failure_reports_created_document_url(self) -> None:
        _, state, api_url = self._start_server()
        env = self._base_env(api_url)
        expected_url = f"{DOCUMENTS_URL}/documents/{state.doc_name}"

        state.fail_upload_status = 500
        code, _, err = self._run_main(
            ["--title", "PR: Fail upload", "--pair", f"Home::{self.before}::{self.after}"],
            env,
        )
        self.assertEqual(code, 1)
        self.assertIn(state.doc_name, err)
        self.assertIn(expected_url, err)
        self.assertIn("was created but not completed", err)

        state.fail_upload_status = 0
        state.fail_edit_status = 500
        code, _, err = self._run_main(
            ["--title", "PR: Fail edit", "--pair", f"Home::{self.before}::{self.after}"],
            env,
        )
        self.assertEqual(code, 1)
        self.assertIn(state.doc_name, err)
        self.assertIn(expected_url, err)
        self.assertIn("was created but not completed", err)


if __name__ == "__main__":
    unittest.main()
