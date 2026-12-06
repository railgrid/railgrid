#!/usr/bin/env python3

# Copyright 2026 The Railgrid Authors.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

"""The upstream Switchboard forwards to in the dev loop when no real one is
configured (hack/dev/switchboard.sh): an OpenAI-compatible server on loopback
that lists one model and answers every chat with one line, streamed or not.

    switchboard-standin.py <port>
"""

import json
import sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

REPLY = "This is Switchboard's stand-in upstream: set SWITCHBOARD_UPSTREAM_KEY for a real model."
USAGE = {"prompt_tokens": 8, "completion_tokens": 16, "total_tokens": 24}


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, fmt, *args):
        sys.stderr.write("stand-in upstream: " + fmt % args + "\n")

    def send_json(self, body):
        data = json.dumps(body).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        self.send_json({"object": "list", "data": [{"id": "stand-in", "object": "model", "owned_by": "stand-in"}]})

    def do_POST(self):
        request = json.loads(self.rfile.read(int(self.headers.get("Content-Length", 0))) or b"{}")
        model = request.get("model", "stand-in")
        if not request.get("stream"):
            self.send_json({
                "id": "stand-in", "object": "chat.completion", "model": model, "usage": USAGE,
                "choices": [{"index": 0, "finish_reason": "stop", "message": {"role": "assistant", "content": REPLY}}],
            })
            return

        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.send_header("Cache-Control", "no-cache")
        self.send_header("Connection", "close")
        self.end_headers()

        def event(body):
            text = body if isinstance(body, str) else json.dumps(body)
            self.wfile.write(("data: " + text + "\n\n").encode())
            self.wfile.flush()

        def chunk(delta, finish=None):
            return {"id": "stand-in", "object": "chat.completion.chunk", "model": model,
                    "choices": [{"index": 0, "delta": delta, "finish_reason": finish}]}

        event(chunk({"role": "assistant", "content": ""}))
        for word in REPLY.split(" "):
            event(chunk({"content": word + " "}))
        event(chunk({}, "stop"))
        # The usage chunk a client asks for with stream_options.include_usage;
        # Switchboard meters from it.
        event({"id": "stand-in", "object": "chat.completion.chunk", "model": model, "choices": [], "usage": USAGE})
        event("[DONE]")
        self.close_connection = True


if __name__ == "__main__":
    ThreadingHTTPServer(("127.0.0.1", int(sys.argv[1])), Handler).serve_forever()
