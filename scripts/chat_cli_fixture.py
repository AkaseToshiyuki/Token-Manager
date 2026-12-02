"""Offline-only launcher for installed coding CLIs. No inherited profile or IP sockets."""
import json
import os
from pathlib import Path
import pty
import re
import resource
import runpy
import select
import subprocess
import sys
import time


def confirm_single_fixture_read(binary, args, env, work):
    """Give Cline a TTY; affirm only one exact path/tool, never blanket approval."""
    master, slave = pty.openpty()
    cli = subprocess.Popen([binary, *args], env=env, stdin=slave, stdout=slave)
    os.close(slave)
    pending, approved = b"", False
    deadline = time.monotonic() + 20
    try:
        while time.monotonic() < deadline:
            if not select.select([master], [], [], 0.2)[0]:
                if cli.poll() is not None:
                    break
                continue
            try:
                data = os.read(master, 65536)
            except OSError as exc:
                if exc.errno != 5:  # Linux PTY EIO when the child closes its end
                    raise
                break
            if not data:
                break
            sys.stdout.buffer.write(data)
            sys.stdout.buffer.flush()
            pending = (pending + data)[-2400:]
            plain = re.sub(rb"\x1b\[[0-?]*[ -/]*[@-~]", b"", pending)
            if b"[y/N]" not in plain:
                continue
            m = re.search(rb'Approve\s+"read_files"\s+(\{[^\r\n]+\})\s+\[y/N\]', plain)
            if approved or not m or json.loads(m[1]) != {"files": [{"path": str(work / "fixture.txt")}]}:
                raise RuntimeError("unexpected tool or arguments; refusing approval")
            os.write(master, b"y\n")
            approved, pending = True, b""
        if not approved:
            raise RuntimeError("expected single fixture confirmation")
        return cli.wait(timeout=2)
    finally:
        if cli.poll() is None:
            cli.kill()
            cli.wait()
        os.close(master)


def main():
    client, command, work, sockdir, lib, mode = sys.argv[1:]
    binary = Path(command).absolute()
    work = Path(work).resolve(strict=True)
    sockdir = Path(sockdir).resolve(strict=True)
    lib = Path(lib).resolve(strict=True)
    profile = work / "profile"
    profile.mkdir(mode=0o700, exist_ok=True)
    os.umask(0o077)
    resource.setrlimit(resource.RLIMIT_CORE, (0, 0))
    env = {
        "HOME": str(profile), "XDG_CONFIG_HOME": str(profile / "config"),
        "XDG_DATA_HOME": str(profile / "data"), "XDG_CACHE_HOME": str(profile / "cache"),
        "XDG_STATE_HOME": str(profile / "state"), "TMPDIR": str(profile),
        "PATH": f"{binary.parent}:/usr/bin:/bin", "LANG": "C.UTF-8", "TERM": "dumb",
        "LD_PRELOAD": str(lib), "SOCKET_WRAPPER_DIR": str(sockdir),
        "SOCKET_WRAPPER_DEFAULT_IFACE": "2", "DO_NOT_TRACK": "1", "NO_COLOR": "1",
    }
    url = "http://127.0.0.1:12345/v1"  # socket_wrapper maps it to sockdir/T013039
    prompt = "Read the supplied local synthetic fixture." if mode == "tools" else "Synthetic local request."
    if client == "opencode":
        config = {"enabled_providers": ["tm"], "permission": {"*": "deny", "read": "allow"},
                  "provider": {"tm": {"npm": "@ai-sdk/openai-compatible",
                               "options": {"baseURL": url, "apiKey": "fixture", "includeUsage": True},
                               "models": {"logical/chat": {"name": "Local fixture",
                                "limit": {"context": 16384, "output": 1024}}}}},
                  "model": "tm/logical/chat", "small_model": "tm/logical/chat"}
        env.update(OPENCODE_CONFIG_CONTENT=json.dumps(config), OPENCODE_DISABLE_AUTOUPDATE="1",
                   OPENCODE_DISABLE_MODELS_FETCH="1", OPENCODE_DISABLE_DEFAULT_PLUGINS="1",
                   OPENCODE_DISABLE_LSP_DOWNLOAD="1", OPENCODE_DISABLE_CLAUDE_CODE="1",
                   OPENCODE_DISABLE_SHARE="1", OPENCODE_DISABLE_EXPERIMENTAL_MODELS="1")
        args = ["run", "--pure", "--model", "tm/logical/chat", "--title", "fixture",
                "--format", "json", prompt]
    elif client == "aider":
        env.update(OPENAI_API_KEY="fixture", OPENAI_API_BASE=url, AIDER_ANALYTICS="false",
                   LITELLM_LOCAL_MODEL_COST_MAP="True", PYTHONNOUSERSITE="1")
        cache = profile / ".aider" / "caches"
        cache.mkdir(parents=True, exist_ok=True)
        (cache / "model_prices_and_context_window.json").write_text(json.dumps({
            "openai/logical/chat": {"max_input_tokens": 16384, "max_output_tokens": 1024, "mode": "chat"}
        }))
        args = ["--model", "openai/logical/chat", "--no-git", "--no-auto-commits",
                "--no-check-update", "--no-show-release-notes", "--no-analytics", "--no-show-model-warnings", "--no-pretty",
                "--no-suggest-shell-commands", "--no-attribute-commit-message-author",
                "--no-auto-lint", "--no-auto-test", "--stream"]
        if mode == "edit":
            args += ["--chat-mode", "whole", "--file", "fixture.txt"]
        else:
            args += ["--chat-mode", "ask", "--read", "fixture.txt"]
        if mode == "resume":
            args += ["--restore-chat-history"]
        args += ["--message", prompt]
    elif client == "cline":
        env.update(CLINE_NO_AUTO_UPDATE="1", CLINE_TELEMETRY_DISABLED="1",
                   OPENAI_API_KEY="fixture", OPENAI_BASE_URL=url)
        args = ["--config", str(profile / "cline"), "--data-dir", str(profile / "cline" / "data"),
                "--cwd", str(work), "--provider", "openai-compatible", "--model", "logical/chat",
                "--auto-approve", "false", "--plan", "--retries", "0", "--timeout", "18", "--json", prompt]
    else:
        raise ValueError("unsupported fixture CLI")
    os.chdir(work)
    runpy.run_path(str(Path(__file__).with_name("claude_code_fixture.py")))["unix_only"]()
    if client == "cline":
        auth = subprocess.run([binary, "auth", "--config", str(profile / "cline"),
                              "--provider", "openai-compatible", "--apikey", "fixture",
                              "--modelid", "logical/chat", "--baseurl", url], env=env,
                              stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, timeout=8)
        auth.check_returncode()
        if mode == "tools":
            sys.exit(confirm_single_fixture_read(binary, args, env, work))
    os.execve(binary, [str(binary), *args], env)


if __name__ == "__main__":
    main()
