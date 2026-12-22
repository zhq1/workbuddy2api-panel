#!/usr/bin/env python3
"""跨平台原生二进制冒烟：启动真实进程，验证面板与鉴权接口。

Windows/Linux/macOS 通用。CI 在 windows-latest / ubuntu-latest 标准 runner 上
原生构建后调用本脚本；本地双击二进制前亦可手动跑。

用法: python3 scripts/smoke_native.py <binary> <config.example.json>
退出码: 0=全部通过；非 0=任一断言失败（并打印脱敏日志尾部）。
凭据只来自 example 配置的测试 key（test_key），不读取真实 config.json。
"""
import json
import os
import shutil
import socket
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request


def free_port():
    s = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    s.bind(("127.0.0.1", 0))
    port = s.getsockname()[1]
    s.close()
    return port


def http_status(url, key=None):
    req = urllib.request.Request(url)
    if key:
        req.add_header("Authorization", "Bearer " + key)
    try:
        with urllib.request.urlopen(req, timeout=3) as r:
            return r.status
    except urllib.error.HTTPError as e:
        return e.code
    except Exception:
        return 0


def wait_panel(base, proc, log_path, timeout=30):
    deadline = time.time() + timeout
    last = 0
    while time.time() < deadline:
        if proc.poll() is not None:
            return last, "进程提前退出 rc=%s" % proc.returncode
        last = http_status(base + "/panel/")
        if last == 200:
            return last, None
        time.sleep(0.5)
    return last, "面板 30s 未就绪，最后状态=%s" % last


def read_log(log_path, limit=40):
    try:
        with open(log_path, "rb") as f:
            data = f.read().decode("utf-8", "replace")
        lines = data.splitlines()
        return "\n".join(lines[-limit:])
    except Exception:
        return ""


def main():
    if len(sys.argv) != 3:
        print("用法: smoke_native.py <binary> <config.example.json>", file=sys.stderr)
        return 2
    binary = os.path.abspath(sys.argv[1])
    example = os.path.abspath(sys.argv[2])
    if not os.path.isfile(binary):
        print("二进制不存在: %s" % binary, file=sys.stderr)
        return 2
    if not os.path.isfile(example):
        print("示例配置不存在: %s" % example, file=sys.stderr)
        return 2

    tmp = tempfile.mkdtemp(prefix="wb2api-smoke-")
    cfg = os.path.join(tmp, "config.json")
    log = os.path.join(tmp, "server.log")
    proc = None
    results = {}
    try:
        with open(example, "r", encoding="utf-8") as f:
            conf = json.load(f)
        api_key = conf.get("api_key", "")
        port = free_port()
        conf["listen"] = "127.0.0.1:%d" % port
        with open(cfg, "w", encoding="utf-8") as f:
            json.dump(conf, f)

        with open(log, "wb") as logf:
            proc = subprocess.Popen(
                [binary, "-config", cfg],
                cwd=tmp,
                stdout=logf,
                stderr=subprocess.STDOUT,
            )
        base = "http://127.0.0.1:%d" % port
        panel, err = wait_panel(base, proc, log)
        results["panel"] = panel
        if err:
            print("SMOKE FAIL: %s" % err, file=sys.stderr)
            print(read_log(log), file=sys.stderr)
            return 1

        results["models_nokey"] = http_status(base + "/v1/models")
        results["models_withkey"] = http_status(base + "/v1/models", api_key)
        tail = read_log(log)
        bad = [line for line in tail.splitlines()
               if "panic:" in line or "fatal error:" in line]
        results["log_panic"] = len(bad)

        checks = [
            ("panel=200", results["panel"] == 200),
            ("models_nokey=401", results["models_nokey"] == 401),
            ("models_withkey=200", results["models_withkey"] == 200),
            ("no panic/fatal", not bad),
            ("api_key present", bool(api_key)),
        ]
        for name, ok in checks:
            print("  %-24s %s" % (name, "PASS" if ok else "FAIL"))
        failed = [n for n, ok in checks if not ok]
        if failed:
            print("SMOKE FAIL: " + ", ".join(failed), file=sys.stderr)
            print(tail, file=sys.stderr)
            return 1
        print("SMOKE PASS os=%s port=%d" % (sys.platform, port))
        return 0
    finally:
        if proc is not None and proc.poll() is None:
            proc.terminate()
            try:
                proc.wait(timeout=5)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait(timeout=5)
        shutil.rmtree(tmp, ignore_errors=True)


if __name__ == "__main__":
    sys.exit(main())
