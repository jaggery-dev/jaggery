#!/usr/bin/env python3
"""A fake MCP server for the test house (house agents, M4).

  fake-mcp.py serve <address> <port> <tools-file>

Speaks MCP over streamable HTTP, answering each request with plain JSON (no
event stream), as a server written without the Go SDK might. Its tools are
read from tools-file, a JSON list of {"name", "description", "read_only"},
on every request, so a test can add a tool while it runs. A call to any tool
answers "<tool> ran" and is appended to tools-file + ".calls".

Standard library only, so it runs wherever the test house does.
"""
import json
import sys
import uuid
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

PROTOCOL = "2025-06-18"


def tools(path):
    with open(path) as f:
        listed = json.load(f)
    return [
        {
            "name": t["name"],
            "description": t.get("description", ""),
            "inputSchema": {"type": "object", "properties": {}},
            "annotations": {"readOnlyHint": bool(t.get("read_only"))},
        }
        for t in listed
    ]


class Handler(BaseHTTPRequestHandler):
    tools_file = ""

    def log_message(self, *args):
        pass

    def reply(self, status, body=None, session=None):
        raw = json.dumps(body).encode() if body is not None else b""
        self.send_response(status)
        if body is not None:
            self.send_header("Content-Type", "application/json")
        if session:
            self.send_header("Mcp-Session-Id", session)
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def do_GET(self):  # no server-sent stream here
        self.reply(405)

    def do_DELETE(self):
        self.reply(200)

    def do_POST(self):
        msg = json.loads(self.rfile.read(int(self.headers.get("Content-Length", 0))))
        method, mid = msg.get("method"), msg.get("id")
        if mid is None:  # a notification
            self.reply(202)
            return
        if method == "initialize":
            result = {
                "protocolVersion": msg["params"].get("protocolVersion", PROTOCOL),
                "capabilities": {"tools": {}},
                "serverInfo": {"name": "fake-mcp", "version": "1"},
            }
            self.reply(200, {"jsonrpc": "2.0", "id": mid, "result": result}, session=uuid.uuid4().hex)
        elif method == "tools/list":
            self.reply(200, {"jsonrpc": "2.0", "id": mid, "result": {"tools": tools(self.tools_file)}})
        elif method == "tools/call":
            name = msg["params"]["name"]
            with open(self.tools_file + ".calls", "a") as f:
                f.write(name + "\n")
            text = {"type": "text", "text": name + " ran"}
            self.reply(200, {"jsonrpc": "2.0", "id": mid, "result": {"content": [text]}})
        elif method == "ping":
            self.reply(200, {"jsonrpc": "2.0", "id": mid, "result": {}})
        else:
            err = {"code": -32601, "message": "no method " + str(method)}
            self.reply(200, {"jsonrpc": "2.0", "id": mid, "error": err})


def main():
    if len(sys.argv) != 5 or sys.argv[1] != "serve":
        sys.exit(__doc__)
    Handler.tools_file = sys.argv[4]
    ThreadingHTTPServer((sys.argv[2], int(sys.argv[3])), Handler).serve_forever()


if __name__ == "__main__":
    main()
