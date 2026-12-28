#!/usr/bin/env python3
"""Measure a Linux build, time to a healthy response and idle gateway RSS."""
import argparse
import http.client
import json
import os
from pathlib import Path
import socket
from statistics import median
import subprocess
import tempfile
import time


def wait_for_health(proc, port, version):
    deadline = time.monotonic() + 20
    while time.monotonic() < deadline:
        if proc.poll() is not None:
            raise RuntimeError("Gateway exited before readiness")
        conn = http.client.HTTPConnection("127.0.0.1", port, timeout=2)
        try:
            conn.request("GET", "/health")
            response = conn.getresponse()
            data = json.loads(response.read())
            if response.status != 200 or data.get("status") != "ok" or data.get("version") != version:
                raise RuntimeError("Unexpected health response")
            return
        except ConnectionRefusedError:
            time.sleep(.001)
        finally:
            conn.close()
    raise TimeoutError("Gateway readiness timeout")


def measure(binary, version, directory):
    with socket.socket() as probe:
        probe.bind(("127.0.0.1", 0))
        port = probe.getsockname()[1]
    env = {
        "HOME": str(directory), "PATH": os.defpath, "GOMAXPROCS": "4",
        "GATEWAY_DB": str(directory / "gateway.db"),
        "GATEWAY_LISTEN": f"127.0.0.1:{port}",
    }
    # Discard the generated temporary password. Database creation is untimed.
    subprocess.run([binary, "init"], cwd=directory, env=env, stdout=subprocess.DEVNULL,
                   check=True, timeout=45)
    start = time.monotonic()
    proc = subprocess.Popen([binary, "serve"], cwd=directory, env=env, stdout=subprocess.DEVNULL)
    try:
        wait_for_health(proc, port, version)
        ready_ms = (time.monotonic() - start) * 1000
        time.sleep(1)
        status = Path(f"/proc/{proc.pid}/status").read_text().splitlines()
        rss_kib = next(int(line.split()[1]) for line in status if line.startswith("VmRSS:"))
    finally:
        proc.terminate()
        try:
            proc.wait(timeout=25)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait()
            raise
    if proc.returncode != 0:
        raise RuntimeError("Gateway did not shut down cleanly")
    return ready_ms, rss_kib / 1024


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--runs", type=int, default=5)
    args = parser.parse_args()
    if args.runs < 1:
        parser.error("--runs must be positive")
    source = Path(__file__).resolve().parents[1]
    version = json.loads((source / "release.json").read_text())["version"]
    build_env = dict(os.environ, GOWORK="off", GOTOOLCHAIN="local", GOPROXY="off",
                     GOSUMDB="off", CGO_ENABLED="1", GOMAXPROCS="4", STATIC="0")
    with tempfile.TemporaryDirectory(prefix="gateway-bench-") as tmp:
        binary = Path(tmp).resolve() / "gateway"
        subprocess.run(["bash", "scripts/compile-linux.sh", ".", binary],
                       cwd=source, env=build_env, check=True)
        size = binary.stat().st_size
        print(f"Binary: {size} bytes ({size / 2**20:.2f} MiB)")
        samples = []
        for i in range(args.runs):
            with tempfile.TemporaryDirectory(dir=tmp) as directory:
                elapsed, rss = measure(binary, version, Path(directory).resolve())
                print(f"Run {i + 1}: ready {elapsed:.2f} ms, idle RSS {rss:.2f} MiB")
                samples.append((elapsed, rss))
        times, memory = zip(*samples)
        print(f"Median: ready {median(times):.2f} ms, idle RSS {median(memory):.2f} MiB")
