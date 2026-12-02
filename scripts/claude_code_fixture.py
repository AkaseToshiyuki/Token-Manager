"""Linux-only test launcher: synthetic environment and Unix-socket-only egress.

Called by an opt-in integration test, not by the production gateway.
"""
import ctypes
import errno
import json
import os
from pathlib import Path
import resource
import socket
import sys


def unix_only():
    # No user namespace or privileged networking required. Apply in a fresh
    # single-threaded process, before exec; children inherit the filter.
    sc = ctypes.CDLL("libseccomp.so.2", use_errno=True)
    sc.seccomp_init.argtypes = [ctypes.c_uint32]
    sc.seccomp_init.restype = ctypes.c_void_p
    sc.seccomp_syscall_resolve_name.argtypes = [ctypes.c_char_p]
    sc.seccomp_rule_add_array.argtypes = [ctypes.c_void_p, ctypes.c_uint32, ctypes.c_int,
                                         ctypes.c_uint, ctypes.c_void_p]
    sc.seccomp_load.argtypes = [ctypes.c_void_p]
    ctx = sc.seccomp_init(0x7fff0000)  # SCMP_ACT_ALLOW
    if not ctx:
        raise RuntimeError("seccomp initialization failed")
    class ArgCmp(ctypes.Structure):
        _fields_ = [("arg", ctypes.c_uint), ("op", ctypes.c_int),
                    ("a", ctypes.c_uint64), ("b", ctypes.c_uint64)]
    not_unix = ArgCmp(0, 1, socket.AF_UNIX, 0)  # SCMP_CMP_NE
    for name, condition in [(b"socket", not_unix), (b"socketpair", not_unix),
                            (b"io_uring_setup", None)]:
        nr = sc.seccomp_syscall_resolve_name(name)
        if nr < 0 or sc.seccomp_rule_add_array(ctx, 0x50000 | errno.EPERM, nr,
                int(condition is not None), ctypes.byref(condition) if condition is not None else None):
            raise RuntimeError("seccomp rule unavailable")
    if sc.seccomp_load(ctx) != 0:
        raise RuntimeError("cannot confine CLI; refusing to run")
    for family in (socket.AF_INET, socket.AF_INET6):
        try:
            socket.socket(family).close()
        except PermissionError:
            continue
        raise RuntimeError("network guard ineffective")


def main():
    binary, work, endpoint, mode = sys.argv[1:]
    if not Path(binary).is_absolute() or not Path(endpoint).is_socket():
        raise ValueError("expected an absolute CLI binary and test Unix socket")
    work = Path(work).resolve(strict=True)
    profile = work / "profile"
    profile.mkdir(mode=0o700, exist_ok=True)
    os.chdir(work)
    os.umask(0o077)
    resource.setrlimit(resource.RLIMIT_CORE, (0, 0))
    env = {
        "HOME": str(profile), "CLAUDE_CONFIG_DIR": str(profile / "claude"),
        "XDG_CONFIG_HOME": str(profile / "config"), "XDG_DATA_HOME": str(profile / "data"),
        "XDG_CACHE_HOME": str(profile / "cache"), "XDG_STATE_HOME": str(profile / "state"),
        "TMPDIR": str(profile), "PATH": "/usr/bin:/bin", "LANG": "C.UTF-8", "TERM": "dumb",
        "ANTHROPIC_BASE_URL": "http://127.0.0.1:1", "ANTHROPIC_UNIX_SOCKET": endpoint,
        "ANTHROPIC_API_KEY": "fixture", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1",
        "DISABLE_TELEMETRY": "1", "DISABLE_ERROR_REPORTING": "1",
        "DISABLE_AUTOUPDATER": "1", "CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS": "1",
        "MAX_THINKING_TOKENS": "0", "CLAUDE_CODE_DISABLE_THINKING": "1",
        "DISABLE_INTERLEAVED_THINKING": "1", "CLAUDE_CODE_EFFORT_LEVEL": "unset",
        "CLAUDE_CODE_MAX_OUTPUT_TOKENS": "1024",
    }
    args = ["-p", "--bare", "--strict-mcp-config", "--mcp-config", json.dumps({"mcpServers": {}}),
            "--setting-sources", "", "--disable-slash-commands", "--no-session-persistence",
            "--tools", "Read", "--allowedTools", "Read", "--model", "logical/chat",
            "--system-prompt", "Offline fixture.", "--output-format", "stream-json", "--verbose",
            "Read the supplied local synthetic fixture." if mode == "tools" else "Synthetic cancellation."]
    unix_only()
    os.execve(binary, [binary, *args], env)


if __name__ == "__main__":
    main()
