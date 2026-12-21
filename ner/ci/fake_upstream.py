"""Minimal OpenAI-compatible upstream for the image smoke test.

Decodes every received chat request and appends the text of its messages (one
message content per line) to the file given as the first argument, then answers with a fixed chat completion. Usage:
python3 -I fake_upstream.py <received-file> <port>
"""
import json
import sys
from http.server import BaseHTTPRequestHandler, HTTPServer

OUT = sys.argv[1]
PORT = int(sys.argv[2])


class Handler(BaseHTTPRequestHandler):
    def do_POST(self):
        length = int(self.headers.get("Content-Length", 0))
        body = self.rfile.read(length)
        text = ""
        try:
            for message in json.loads(body).get("messages", []):
                content = message.get("content", "")
                if isinstance(content, list):
                    content = " ".join(part.get("text", "") for part in content if isinstance(part, dict))
                text += str(content) + "\n"
        except (ValueError, AttributeError):
            text = "undecodable request\n"
        with open(OUT, "a", encoding="utf-8") as f:
            f.write(text)
        resp = json.dumps({
            "id": "x", "object": "chat.completion", "created": 1, "model": "fake",
            "choices": [{"index": 0, "message": {"role": "assistant", "content": "ok"}, "finish_reason": "stop"}],
            "usage": {"prompt_tokens": 5, "completion_tokens": 1, "total_tokens": 6},
        }).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(resp)))
        self.end_headers()
        self.wfile.write(resp)

    def log_message(self, *args):
        pass


HTTPServer(("0.0.0.0", PORT), Handler).serve_forever()
