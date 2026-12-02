"""Offline-only launcher for installed coding CLIs. No inherited profile or IP sockets."""
import json
import os
from pathlib import Path
import resource
import runpy
import sys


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
        args = ["--model", "openai/logical/chat", "--no-git", "--no-auto-commits",
                "--no-check-update", "--no-analytics", "--no-show-model-warnings", "--no-pretty",
                "--no-suggest-shell-commands", "--no-attribute-commit-message-author",
                "--no-auto-lint", "--no-auto-test", "--stream", "--chat-mode", "ask",
                "--message", prompt]
    else:
        raise ValueError("unsupported fixture CLI")
    os.chdir(work)
    runpy.run_path(str(Path(__file__).with_name("claude_code_fixture.py")))["unix_only"]()
    os.execve(binary, [str(binary), *args], env)


if __name__ == "__main__":
    main()
