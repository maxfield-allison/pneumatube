"""Serve a scripted Gemini conversation for the offline transport check."""

import json
import sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

USAGE = {
    "promptTokenCount": 1000,
    "candidatesTokenCount": 10,
    "thoughtsTokenCount": 3,
    "cachedContentTokenCount": 200,
    "totalTokenCount": 1013,
}


class Handler(BaseHTTPRequestHandler):
    """Ask agy to call one fixture tool, then return a fixed answer."""

    tool_name = "echo"
    tool_arguments = {"text": "offline fixture"}

    def log_message(self, _format: str, *_args: object) -> None:
        # The offline model never records requests or headers.
        return

    def reply(self, body: bytes, content_type: str) -> None:
        self.send_response(200)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self) -> None:
        self.reply(b'{"models":[]}', "application/json")

    def do_POST(self) -> None:
        if "countTokens" in self.path:
            self.reply(b'{"totalTokens":1000}', "application/json")
            return
        request = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        answered = any(
            "functionResponse" in part
            for content in request.get("contents", [])
            for part in content.get("parts", [])
        )
        part = {"text": "2"}
        if request.get("tools") and not answered:
            part = {
                "functionCall": {
                    "name": "call_mcp_tool",
                    "args": {
                        "ServerName": "fake",
                        "ToolName": self.tool_name,
                        "Arguments": self.tool_arguments,
                    },
                }
            }
        answer = {
            "candidates": [{"content": {"role": "model", "parts": [part]}, "finishReason": "STOP"}],
            "usageMetadata": USAGE,
        }
        body = json.dumps(answer).encode()
        if "stream" in self.path:
            self.reply(b"data: " + body + b"\r\n\r\n", "text/event-stream")
        else:
            self.reply(body, "application/json")


if __name__ == "__main__":
    if sys.argv[1] == "pneumatube":
        Handler.tool_name = "search"
        Handler.tool_arguments = {"query": "list open items"}
    ThreadingHTTPServer(("127.0.0.1", 8089), Handler).serve_forever()
