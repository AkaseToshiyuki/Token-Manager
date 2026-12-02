"""Opt-in serial smoke for a specific authorized OpenAI-compatible model.

No redirects, OS tools, history files, implicit cloud endpoints or retries.
Outputs only invariant names, status and counts. Run with --help.
"""
import argparse
import http.client
import ipaddress
import json
import os
import signal
import sys
import time
from urllib.parse import urlsplit


class AcceptanceFailure(Exception):
    pass


def require(condition, message):
    if not condition:
        raise AcceptanceFailure(message)


class Endpoint:
    def __init__(self, base, model):
        self.url = urlsplit(base)
        self.model = model
        self.key = os.environ.get("TM_ACCEPTANCE_KEY")
        require(self.url.scheme in ("http", "https") and self.url.hostname
                and not self.url.query and not self.url.fragment
                and self.url.username is None and self.url.password is None,
                "invalid endpoint")
        if self.key and self.url.scheme != "https":
            require(self.url.hostname == "localhost" or ipaddress.ip_address(self.url.hostname).is_loopback,
                    "credentials require TLS or loopback")

    def open(self, path, payload=None):
        cls = http.client.HTTPSConnection if self.url.scheme == "https" else http.client.HTTPConnection
        conn = cls(self.url.hostname, self.url.port, timeout=10)
        headers = {"Accept": "application/json" if payload is None else "text/event-stream"}
        if self.key:
            headers["Authorization"] = "Bearer " + self.key
        if payload is not None:
            headers["Content-Type"] = "application/json"
        try:
            conn.request("GET" if payload is None else "POST", self.url.path.rstrip("/") + path,
                         None if payload is None else json.dumps(payload), headers)
            resp = conn.getresponse()
            require(resp.status == 200, "endpoint HTTP " + str(resp.status))
            return conn, resp
        except BaseException:
            conn.close()
            raise

    def stream(self, messages, tools=None, cancel=False):
        payload = {"model": self.model, "messages": messages, "stream": True, "max_tokens": 256,
                   "temperature": 0, "stream_options": {"include_usage": True}}
        if tools:
            payload.update(tools=tools, tool_choice="auto")
        conn, resp = self.open("/chat/completions", payload)
        text, calls, replay = "", {}, {}
        finish, usage, chunks, done, size = None, None, 0, False, 0
        try:
            require(resp.getheader("Content-Type", "").split(";")[0] == "text/event-stream", "no SSE")
            start = time.monotonic()
            while True:
                raw = resp.readline(131073)
                if not raw:
                    break
                size += len(raw)
                require(len(raw) <= 131072 and size <= 2 ** 20 and time.monotonic() - start < 20,
                        "stream outside smoke limits")
                if not raw.startswith(b"data:"):
                    continue
                data = raw[5:].strip()
                if data == b"[DONE]":
                    done = True
                    break
                event = json.loads(data)
                require(not event.get("error"), "in-stream error")
                if event.get("usage"):
                    usage = event["usage"].get("total_tokens")
                    require(usage is None or type(usage) is int and 0 <= usage <= 2**53 - 1,
                            "invalid usage counter")
                for choice in event.get("choices", []):
                    require(choice.get("index") == 0, "unexpected choice index")
                    delta = choice.get("delta") or {}
                    chunks += 1
                    if cancel and any(delta.get(k) for k in ("content", "reasoning", "reasoning_content", "tool_calls")) and not choice.get("finish_reason"):
                        return None  # finally closes the socket before terminal event.
                    text += delta.get("content") or ""
                    for field in ("reasoning", "reasoning_content", "reasoning_text"):
                        if isinstance(delta.get(field), str):
                            replay[field] = replay.get(field, "") + delta[field]
                    for call in delta.get("tool_calls") or []:
                        idx = call.get("index")
                        require(idx == 0, "unexpected parallel tool")
                        item = calls.setdefault(idx, {"id": "", "type": "function", "function": {"name": "", "arguments": ""}})
                        item["id"] += call.get("id") or ""
                        for key in ("name", "arguments"):
                            item["function"][key] += (call.get("function") or {}).get(key) or ""
                    finish = choice.get("finish_reason") or finish
        finally:
            resp.close()
            conn.close()
        require(done and finish and chunks > 0, "incomplete stream")
        return text, list(calls.values()), replay, finish, chunks, usage


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--base", required=True, help="operator-confirmed Base URL including /v1")
    parser.add_argument("--model", required=True)
    parser.add_argument("--generate", action="store_true", help="authorize up to three short serial model requests")
    args = parser.parse_args()
    def stop(_signum, _frame):
        raise AcceptanceFailure("20-second total wall-clock budget exhausted; no retry")
    require(hasattr(signal, "SIGALRM"), "this bounded smoke requires a POSIX alarm")
    signal.signal(signal.SIGALRM, stop)
    signal.alarm(20)
    api = Endpoint(args.base, args.model)
    conn, resp = api.open("/models")
    try:
        body = resp.read(1048577)
        require(len(body) <= 1048576, "model list outside limits")
        rows = [x for x in json.loads(body)["data"] if x.get("id") == args.model]
        require(len(rows) == 1, "model missing or ambiguous")
        row = rows[0]
        for field in ("context_length", "max_model_len"):
            if type(row.get(field)) is int:
                print(field, row[field])
    finally:
        resp.close()
        conn.close()
    if not args.generate:
        return
    tools = [{"type": "function", "function": {"name": "fixture_lookup",
              "description": "Look up a synthetic test code by integer slot.",
              "parameters": {"type": "object", "properties": {"slot": {"type": "integer"}}, "required": ["slot"]}}}]
    history = [{"role": "user", "content": "Call fixture_lookup with slot 3. Then reply with the exact code returned by the tool."}]
    text, calls, replay, finish, chunks, usage = api.stream(history, tools)
    require(finish == "tool_calls" and len(calls) == 1 and calls[0]["id"]
            and calls[0]["function"]["name"] == "fixture_lookup"
            and json.loads(calls[0]["function"]["arguments"]) == {"slot": 3},
            "auto tool selection or arguments failed")
    print("streamed_tool_call PASS chunks", chunks, "usage_total", usage)
    marker = "FIXTURE_9317"
    history += [{"role": "assistant", "content": text or None, "tool_calls": calls, **replay},
                {"role": "tool", "tool_call_id": calls[0]["id"], "content": json.dumps({"code": marker})}]
    text, calls, _, finish, chunks, usage = api.stream(history, tools)
    require(finish == "stop" and marker in text and not calls, "tool result not reflected in final text")
    print("multi_turn_tool_result PASS chunks", chunks, "usage_total", usage)
    require(api.stream([{"role": "user", "content": "Count aloud from one to thirty."}], cancel=True) is None,
            "no partial event before terminal")
    print("downstream_close_before_finish PASS (engine resource release not inferred)")


if __name__ == "__main__":
    try:
        main()
    except (AcceptanceFailure, ValueError, TypeError, KeyError, OSError, http.client.HTTPException) as error:
        # A parser error or exception must never log raw model text or credentials.
        print("FAIL", str(error) if isinstance(error, AcceptanceFailure) else type(error).__name__, file=sys.stderr)
        sys.exit(1)
