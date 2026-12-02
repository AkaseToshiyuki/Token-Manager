"""Opt-in Linux-only CLI acceptance, synthetic profile and Landlock confinement."""
import ctypes
import json
import os
import pathlib
import subprocess
import sys
import tempfile


def confine(profile, runtime, cli, port):
    lib = ctypes.CDLL(None, use_errno=True)

    def check(n):
        if n < 0:
            raise OSError(ctypes.get_errno(), "unable to confine CLI")
        return n

    def attr(*values):
        return (ctypes.c_uint64 * len(values))(*values)

    # Linux x86_64/aarch64 Landlock ABI >=4. Fail closed without net rules.
    if check(lib.syscall(444, 0, 0, 1)) < 4:
        raise RuntimeError("Linux Landlock ABI >=4 required")
    fs = (1 << 15) - 1
    rules = attr(fs, 3)
    fd = check(lib.syscall(444, ctypes.byref(rules), 16, 0))
    package = cli.parent.parent
    for path, mask in [(profile, fs), (package, 13), (runtime, 5), ("/usr", 13),
                       ("/etc", 13), ("/proc", 13), ("/sys", 13), ("/dev", 13), ("/dev/null", 6)]:
        handle = os.open(path, os.O_PATH)
        rule = attr(mask, handle)
        check(lib.syscall(445, fd, 1, ctypes.byref(rule), 0))
        os.close(handle)
    net = attr(2, port)
    check(lib.syscall(445, fd, 2, ctypes.byref(net), 0))
    check(lib.prctl(38, 1, 0, 0, 0))
    check(lib.syscall(446, fd, 0))
    os.close(fd)


def main():
    runtime, cli = [pathlib.Path(p).resolve(strict=True) for p in sys.argv[1:3]]
    port = int(sys.argv[3])
    with tempfile.TemporaryDirectory(prefix="tm-gemini-fixture-", dir=sys.argv[4]) as directory:
        profile = pathlib.Path(directory)
        (profile / ".gemini").mkdir()
        (profile / ".gemini/settings.json").write_text(json.dumps({
            "security": {"auth": {"selectedType": "gemini-api-key"}},
            "telemetry": {"enabled": False}, "general": {"enableAutoUpdate": False},
            "model": {"compressionThreshold": 0.1875},
        }))
        cwd = profile / "work"
        cwd.mkdir()
        (cwd / "fixture.txt").write_text("LOCAL_GEMINI_MARKER_303")
        env = {
            "PATH": "/usr/bin:/bin", "GEMINI_CLI_HOME": directory, "XDG_CONFIG_HOME": directory,
            "TMPDIR": directory, "GEMINI_API_KEY": "fixture", "GEMINI_CLI_NO_RELAUNCH": "1",
            "GEMINI_CLI_TRUST_WORKSPACE": "true", "GEMINI_TELEMETRY_ENABLED": "false",
            "GOOGLE_GEMINI_BASE_URL": f"http://127.0.0.1:{port}", "GEMINI_MODEL": "logical/chat",
            "CI": "1", "NO_COLOR": "1", "GEMINI_CLI_SYSTEM_SETTINGS_PATH": str(profile / "absent"),
        }
        args = [runtime, cli, "-p", "Read the synthetic fixture.txt file in this workspace.",
                "--allowed-tools", "read_file", "--model", "logical/chat", "--output-format", "json"]
        if sys.argv[5:] == ["cancel"]:
            os.chdir(cwd)
            confine(profile, runtime, cli, port)
            os.execve(runtime, args, env)
        run = subprocess.run(args,
                             env=env, cwd=cwd, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                             stderr=subprocess.PIPE, timeout=35,
                             preexec_fn=lambda: confine(profile, runtime, cli, port))
        if run.returncode:
            diag=run.stdout+run.stderr
            labels=[s for s in ["400","401","403","404","429","500","501","502","503","permission","retry","model","tool"] if s.encode() in diag]
            sys.exit(f"real Gemini CLI status={run.returncode}, diagnostic classes={labels} (bodies omitted)")
        result = json.loads(run.stdout)
        if "gemini fixture complete" not in result.get("response", ""):
            sys.exit("missing synthetic final response")
        print("real Gemini CLI tool loop passed")


if __name__ == "__main__":
    main()
