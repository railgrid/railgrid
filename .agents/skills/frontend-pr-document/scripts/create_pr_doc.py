#!/usr/bin/env python3
"""Create a Railgrid-dev Worksuite document with uploaded PR screenshots.

Uses only the Python 3 standard library. Authenticates with a ServiceAccount-
backed Workspace Token via environment variables or a local env file (default:
~/.config/railgrid/frontend-pr-document.env). Never prints the bearer token.
"""

from __future__ import annotations

import argparse
import json
import mimetypes
import os
from pathlib import Path
import re
import sys
import urllib.error
import urllib.parse
import urllib.request
import uuid

DEFAULT_ENV_FILE = Path.home() / ".config" / "railgrid" / "frontend-pr-document.env"
MAX_IMAGE_BYTES = 8 * 1024 * 1024

MCP_URL_RE = re.compile(r"^(https?://[^/]+)/services/mcp/clusters/([^/]+)/mcp/?$")
DOCUMENTS_URL_RE = re.compile(r"^(https?://[^/]+/.+/addons/worksuite/documents)/?$")
ENV_KEY_RE = re.compile(r"^[A-Za-z_][A-Za-z0-9_]*$")
PLACEHOLDER_RE = re.compile(r"\{\{image:([A-Za-z0-9._-]+)\}\}")


def parse_documents_url(documents_url: str) -> str:
    match = DOCUMENTS_URL_RE.match(documents_url.strip())
    if not match:
        raise ValueError(
            "RAILGRID_DEV_DOCUMENTS_URL must match "
            "'https://<console-host>/<org-id>/<workspace-id>/addons/worksuite/documents'"
        )
    return match.group(1)


def canonical_doc_url(documents_url: str, doc_name: str) -> str:
    encoded = urllib.parse.quote(doc_name, safe="")
    return f"{documents_url.rstrip('/')}/documents/{encoded}"


def parse_env_file(path: Path) -> dict[str, str]:
    values: dict[str, str] = {}
    if not path.is_file():
        return values
    for raw_line in path.read_text(encoding="utf-8").splitlines():
        line = raw_line.strip()
        if not line or line.startswith("#"):
            continue
        if line.startswith("export "):
            line = line[len("export ") :].strip()
        if "=" not in line:
            continue
        key, val = line.split("=", 1)
        key = key.strip()
        val = val.strip()
        if not ENV_KEY_RE.match(key):
            continue
        if len(val) >= 2 and val[0] == val[-1] and val[0] in ("'", '"'):
            val = val[1:-1]
        if val:
            values[key] = val
    return values


def parse_mcp_url(mcp_url: str) -> tuple[str, str]:
    match = MCP_URL_RE.match(mcp_url.strip())
    if not match:
        raise ValueError(
            "RAILGRID_DEV_MCP_URL must match "
            "'https://<api-host>/services/mcp/clusters/<cluster>/mcp'"
        )
    api_url = match.group(1).rstrip("/")
    cluster = urllib.parse.unquote(match.group(2)).strip()
    if not cluster:
        raise ValueError("RAILGRID_DEV_MCP_URL is missing a cluster ID")
    return api_url, cluster


def resolve_credentials(env_file_arg: str | None = None) -> dict[str, str]:
    env_file_raw = env_file_arg or os.environ.get("RAILGRID_DEV_ENV_FILE")
    env_path = Path(env_file_raw).expanduser() if env_file_raw else DEFAULT_ENV_FILE
    file_vals = parse_env_file(env_path)

    keys = (
        "RAILGRID_DEV_TOKEN",
        "RAILGRID_DEV_MCP_URL",
        "RAILGRID_DEV_API_URL",
        "RAILGRID_DEV_CLUSTER",
        "RAILGRID_DEV_DOCUMENTS_URL",
    )
    resolved: dict[str, str] = {}
    sources: dict[str, str] = {}
    for key in keys:
        proc_val = os.environ.get(key, "").strip()
        if proc_val:
            resolved[key] = proc_val
            sources[key] = "env"
        elif key in file_vals:
            resolved[key] = file_vals[key]
            sources[key] = str(env_path)

    api_url = resolved.get("RAILGRID_DEV_API_URL", "").rstrip("/")
    cluster = resolved.get("RAILGRID_DEV_CLUSTER", "").strip()
    mcp_url = resolved.get("RAILGRID_DEV_MCP_URL", "").strip()
    documents_url_raw = resolved.get("RAILGRID_DEV_DOCUMENTS_URL", "").strip()

    if mcp_url and (not api_url or not cluster):
        derived_api, derived_cluster = parse_mcp_url(mcp_url)
        if not api_url:
            api_url = derived_api
            sources["RAILGRID_DEV_API_URL"] = f"derived from {sources['RAILGRID_DEV_MCP_URL']}"
        if not cluster:
            cluster = derived_cluster
            sources["RAILGRID_DEV_CLUSTER"] = f"derived from {sources['RAILGRID_DEV_MCP_URL']}"

    token = resolved.get("RAILGRID_DEV_TOKEN", "").strip()

    missing: list[str] = []
    if not token:
        missing.append("RAILGRID_DEV_TOKEN")
    if not api_url:
        missing.append("RAILGRID_DEV_API_URL (or RAILGRID_DEV_MCP_URL)")
    if not cluster:
        missing.append("RAILGRID_DEV_CLUSTER (or RAILGRID_DEV_MCP_URL)")
    if not documents_url_raw:
        missing.append("RAILGRID_DEV_DOCUMENTS_URL")

    if missing:
        raise RuntimeError(
            "Missing required credentials: "
            + ", ".join(missing)
            + f".\nSet them as environment variables or fill in {env_path}."
        )

    documents_url = parse_documents_url(documents_url_raw)
    source_parts = sorted(set(sources.values()))
    return {
        "api_url": api_url,
        "cluster": cluster,
        "documents_url": documents_url,
        "token": token,
        "env_path": str(env_path),
        "source": ", ".join(source_parts),
    }


def detect_image_mime(data: bytes) -> str | None:
    if data.startswith(b"\x89PNG\r\n\x1a\n"):
        return "image/png"
    if data.startswith(b"\xff\xd8\xff"):
        return "image/jpeg"
    if data.startswith((b"GIF87a", b"GIF89a")):
        return "image/gif"
    if len(data) >= 12 and data[0:4] == b"RIFF" and data[8:12] == b"WEBP":
        return "image/webp"
    return None


def load_and_validate_image(path_str: str) -> tuple[str, str, bytes]:
    path = Path(path_str).expanduser()
    if not path.is_file():
        raise FileNotFoundError(f"Image file not found: {path}")
    size = path.stat().st_size
    if size == 0:
        raise ValueError(f"Image file is empty: {path}")
    if size > MAX_IMAGE_BYTES:
        raise ValueError(
            f"Image file exceeds Worksuite's 8 MiB limit ({size} bytes): {path}"
        )
    data = path.read_bytes()
    mime = detect_image_mime(data)
    if not mime:
        guessed, _ = mimetypes.guess_type(path.name)
        raise ValueError(
            f"Unsupported or invalid image format for {path} "
            f"(detected: none, guessed: {guessed or 'unknown'}). "
            "Supported formats: PNG, JPEG, GIF, WebP."
        )
    return path.name, mime, data


def build_multipart_body(
    field_name: str, filename: str, content_type: str, file_bytes: bytes
) -> tuple[bytes, str]:
    boundary = f"----railgrid-{uuid.uuid4().hex}"
    safe_name = filename.replace('"', "").replace("\r", "").replace("\n", "")
    header = (
        f"--{boundary}\r\n"
        f'Content-Disposition: form-data; name="{field_name}"; filename="{safe_name}"\r\n'
        f"Content-Type: {content_type}\r\n\r\n"
    ).encode("utf-8")
    footer = f"\r\n--{boundary}--\r\n".encode("utf-8")
    body = header + file_bytes + footer
    return body, f"multipart/form-data; boundary={boundary}"


def unwrap_envelope(payload: dict) -> dict:
    if isinstance(payload.get("data"), dict):
        return payload["data"]
    if isinstance(payload.get("result"), dict):
        return payload["result"]
    return payload


def worksuite_base_url(api_url: str, cluster: str) -> str:
    encoded_cluster = urllib.parse.quote(cluster, safe="")
    return f"{api_url.rstrip('/')}/clusters/{encoded_cluster}/apis/worksuite.railgrid.ai/v1alpha1"


def request_json(
    url: str,
    token: str,
    method: str = "POST",
    body: bytes | None = None,
    content_type: str = "application/json",
    timeout: int = 60,
) -> dict:
    headers = {
        "Authorization": f"Bearer {token}",
        "Accept": "application/json",
        "Content-Type": content_type,
        "User-Agent": "railgrid-frontend-pr-document/1.0",
    }
    req = urllib.request.Request(url, data=body, headers=headers, method=method)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            raw = resp.read().decode("utf-8")
    except urllib.error.HTTPError as exc:
        err_body = exc.read().decode("utf-8", errors="replace").strip()
        hint = ""
        if exc.code == 401:
            hint = " (token invalid, revoked, or expired — mint a new Workspace Token)"
        elif exc.code == 403:
            if "cloudflare_error" in err_body:
                hint = " (blocked by Cloudflare before reaching the Railgrid API)"
            else:
                hint = " (token lacks permission for Worksuite documents in this workspace)"
        raise RuntimeError(
            f"HTTP {exc.code} calling {url}{hint}: {err_body[:500]}"
        ) from None
    except urllib.error.URLError as exc:
        raise RuntimeError(f"Network error calling {url}: {exc.reason}") from None

    if not raw.strip():
        return {}
    parsed = json.loads(raw)
    if not isinstance(parsed, dict):
        return {"data": parsed}
    return unwrap_envelope(parsed)


def post_verb(base_url: str, token: str, resource: str, name: str, verb: str, input_obj: dict) -> dict:
    url = (
        f"{base_url}/{resource}/{urllib.parse.quote(name, safe='')}/{verb}"
    )
    body = json.dumps({"input": input_obj}).encode("utf-8")
    return request_json(url, token, method="POST", body=body)


def upload_image(
    base_url: str, token: str, doc_name: str, filename: str, mime: str, data: bytes
) -> dict:
    url = f"{base_url}/documents/{urllib.parse.quote(doc_name, safe='')}/upload-image"
    body, content_type = build_multipart_body("file", filename, mime, data)
    return request_json(url, token, method="POST", body=body, content_type=content_type)


def parse_pair_arg(raw: str) -> tuple[str, str, str]:
    parts = raw.split("::")
    if len(parts) != 3 or not all(p.strip() for p in parts):
        raise ValueError(
            f"Invalid --pair value {raw!r}; expected 'Label::/path/before.png::/path/after.png'"
        )
    return parts[0].strip(), parts[1].strip(), parts[2].strip()


def parse_image_arg(raw: str) -> tuple[str, str, str]:
    parts = raw.split("::")
    if len(parts) != 3 or not all(p.strip() for p in parts):
        raise ValueError(
            f"Invalid --image value {raw!r}; expected 'Heading::Caption::/path/file.png'"
        )
    return parts[0].strip(), parts[1].strip(), parts[2].strip()


def parse_upload_arg(raw: str) -> tuple[str, str]:
    if "=" not in raw:
        raise ValueError(f"Invalid --upload value {raw!r}; expected 'key=/path/file.png'")
    key, path = raw.split("=", 1)
    key = key.strip()
    path = path.strip()
    if not key or not path or not re.match(r"^[A-Za-z0-9._-]+$", key):
        raise ValueError(
            f"Invalid --upload value {raw!r}; key must match [A-Za-z0-9._-]+"
        )
    return key, path


def build_pr_body_snippet(title: str, url: str) -> str:
    return (
        "## Visual Changes\n\n"
        f"Before and after screenshots are documented in Railgrid: [{title}]({url})"
    )


def build_arg_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        description=(
            "Create a Railgrid-dev Worksuite document and upload before/after "
            "PR screenshots using a Workspace Token."
        )
    )
    parser.add_argument(
        "--env-file",
        default=None,
        help=f"Path to credentials env file (default: $RAILGRID_DEV_ENV_FILE or {DEFAULT_ENV_FILE})",
    )
    parser.add_argument(
        "--check",
        action="store_true",
        help="Verify credentials and Worksuite document API access without creating a document.",
    )
    parser.add_argument("--title", help="Document title (e.g. 'PR: Short PR title').")
    parser.add_argument("--summary", default="", help="Optional summary paragraph.")
    parser.add_argument("--pr", default="", help="Optional PR number or GitHub PR URL.")
    parser.add_argument("--branch", default="", help="Optional source branch name.")
    parser.add_argument("--notes", default="", help="Optional verification notes section.")
    parser.add_argument(
        "--pair",
        action="append",
        default=[],
        metavar="LABEL::BEFORE::AFTER",
        help="Before/after screenshot pair (repeatable).",
    )
    parser.add_argument(
        "--image",
        action="append",
        default=[],
        metavar="HEADING::CAPTION::PATH",
        help="Standalone screenshot section (repeatable).",
    )
    parser.add_argument(
        "--markdown-file",
        default=None,
        help="Custom Markdown template file; use {{image:<key>}} placeholders with --upload.",
    )
    parser.add_argument(
        "--upload",
        action="append",
        default=[],
        metavar="KEY=PATH",
        help="Image to upload for --markdown-file {{image:KEY}} replacement (repeatable).",
    )
    parser.add_argument(
        "--json",
        action="store_true",
        help="Print structured JSON output instead of human-readable text.",
    )
    return parser


def main(argv: list[str] | None = None) -> int:
    parser = build_arg_parser()
    args = parser.parse_args(argv)

    try:
        creds = resolve_credentials(args.env_file)
    except Exception as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 1

    base_url = worksuite_base_url(creds["api_url"], creds["cluster"])

    if args.check:
        try:
            res = post_verb(
                base_url, creds["token"], "documentlibraries", "default", "list-documents", {"limit": 1}
            )
        except Exception as exc:
            print(f"error: {exc}", file=sys.stderr)
            return 1
        items = res.get("items") if isinstance(res.get("items"), list) else []
        if args.json:
            print(
                json.dumps(
                    {
                        "ok": True,
                        "apiUrl": creds["api_url"],
                        "cluster": creds["cluster"],
                        "documentsUrl": creds["documents_url"],
                        "source": creds["source"],
                        "accessibleDocumentsSample": len(items),
                    },
                    indent=2,
                )
            )
        else:
            print("OK: authenticated to Worksuite documents API")
            print(f"  API URL:       {creds['api_url']}")
            print(f"  Cluster:       {creds['cluster']}")
            print(f"  Documents URL: {creds['documents_url']}")
            print(f"  Source:        {creds['source']}")
            print(f"  Sample documents returned: {len(items)}")
        return 0

    if not args.title or not args.title.strip():
        parser.error("--title is required unless --check is used")

    if not args.pair and not args.image and not args.markdown_file:
        parser.error("provide at least one --pair, --image, or --markdown-file")

    # Pre-validate all arguments and local images before making any API calls.
    try:
        if args.upload and not args.markdown_file:
            raise ValueError("--upload requires --markdown-file")

        parsed_pairs = [parse_pair_arg(p) for p in args.pair]
        parsed_images = [parse_image_arg(i) for i in args.image]
        parsed_uploads = [parse_upload_arg(u) for u in args.upload]

        seen_upload_keys: set[str] = set()
        for key, _ in parsed_uploads:
            if key in seen_upload_keys:
                raise ValueError(f"Duplicate --upload key: {key}")
            seen_upload_keys.add(key)

        validated_pairs = [
            (
                label,
                load_and_validate_image(before_path),
                load_and_validate_image(after_path),
            )
            for label, before_path, after_path in parsed_pairs
        ]
        validated_images = [
            (heading, caption, load_and_validate_image(path))
            for heading, caption, path in parsed_images
        ]
        validated_uploads = [
            (key, load_and_validate_image(path)) for key, path in parsed_uploads
        ]
        template_text = ""
        if args.markdown_file:
            md_path = Path(args.markdown_file).expanduser()
            if not md_path.is_file():
                raise FileNotFoundError(f"Markdown file not found: {md_path}")
            template_text = md_path.read_text(encoding="utf-8")
            if not template_text.strip():
                raise ValueError(f"--markdown-file must not be empty: {md_path}")
            upload_keys = {k for k, _ in validated_uploads}
            referenced = set(PLACEHOLDER_RE.findall(template_text))
            missing_keys = sorted(referenced - upload_keys)
            if missing_keys:
                raise ValueError(
                    "Markdown file references missing --upload keys: "
                    + ", ".join(missing_keys)
                )
            unused_keys = sorted(upload_keys - referenced)
            if unused_keys:
                raise ValueError(
                    "--upload keys not referenced by {{image:<key>}} in --markdown-file: "
                    + ", ".join(unused_keys)
                )

        total_images = len(validated_pairs) * 2 + len(validated_images) + len(validated_uploads)
        if total_images == 0:
            raise ValueError(
                "At least one screenshot must be provided via --pair, --image, or --markdown-file with --upload"
            )
    except Exception as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 1

    title = args.title.strip()
    doc_name = ""
    try:
        created = post_verb(
            base_url,
            creds["token"],
            "documentlibraries",
            "default",
            "create-document",
            {"title": title, "markdown": ""},
        )
        doc = created.get("document") if isinstance(created.get("document"), dict) else created
        doc_name = str(doc.get("name", "")).strip()
        doc_uid = str(doc.get("uid", "")).strip()
        if not doc_name:
            raise RuntimeError(f"create-document response missing document.name: {created}")

        uploaded_records: list[dict[str, str]] = []

        def do_upload(img: tuple[str, str, bytes], role: str) -> str:
            filename, mime, data = img
            receipt = upload_image(base_url, creds["token"], doc_name, filename, mime, data)
            image_id = str(receipt.get("id", "")).strip()
            if not image_id:
                raise RuntimeError(f"upload-image response missing id for {filename}: {receipt}")
            uri = f"worksuite-image://{image_id}"
            uploaded_records.append(
                {"role": role, "filename": filename, "id": image_id, "uri": uri}
            )
            return uri

        sections: list[str] = [f"# {title}"]
        meta_lines: list[str] = []
        if args.pr.strip():
            meta_lines.append(f"- **PR**: {args.pr.strip()}")
        if args.branch.strip():
            meta_lines.append(f"- **Branch**: `{args.branch.strip()}`")
        if meta_lines:
            sections.append("\n".join(meta_lines))
        if args.summary.strip():
            sections.append(args.summary.strip())

        for label, before_img, after_img in validated_pairs:
            before_uri = do_upload(before_img, f"{label} (before)")
            after_uri = do_upload(after_img, f"{label} (after)")
            sections.append(
                f"## {label}\n\n"
                f"### Before\n\n![{label} — Before]({before_uri})\n\n"
                f"### After\n\n![{label} — After]({after_uri})"
            )

        for heading, caption, img in validated_images:
            img_uri = do_upload(img, heading)
            sections.append(f"## {heading}\n\n![{caption}]({img_uri})")

        if template_text:
            replacements: dict[str, str] = {}
            for key, img in validated_uploads:
                replacements[key] = do_upload(img, key)
            rendered = PLACEHOLDER_RE.sub(lambda m: replacements[m.group(1)], template_text)
            sections.append(rendered.strip())

        if args.notes.strip():
            sections.append(f"## Verification Notes\n\n{args.notes.strip()}")

        markdown = "\n\n".join(sections).strip() + "\n"

        post_verb(
            base_url,
            creds["token"],
            "documents",
            doc_name,
            "edit",
            {
                "markdown": markdown,
                "summary": "Upload before and after PR screenshots",
                "agent": True,
                "requestId": str(uuid.uuid4()),
            },
        )
    except Exception as exc:
        if doc_name:
            print(
                f"error: {exc}\n  document {doc_name} was created but not completed: {canonical_doc_url(creds['documents_url'], doc_name)}",
                file=sys.stderr,
            )
        else:
            print(f"error: {exc}", file=sys.stderr)
        return 1

    url = canonical_doc_url(creds["documents_url"], doc_name)
    pr_snippet = build_pr_body_snippet(title, url)

    if args.json:
        print(
            json.dumps(
                {
                    "name": doc_name,
                    "uid": doc_uid,
                    "title": title,
                    "url": url,
                    "images": uploaded_records,
                    "prBodySnippet": pr_snippet,
                },
                indent=2,
            )
        )
    else:
        print(f"Created Railgrid document: {url}")
        print(f"  Name:   {doc_name}")
        if doc_uid:
            print(f"  UID:    {doc_uid}")
        print(f"  Images: {len(uploaded_records)} uploaded")
        print("")
        print(pr_snippet)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
