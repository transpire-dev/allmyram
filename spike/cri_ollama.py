#!/usr/bin/env python3
"""Benchmark LLM inference with Ollama in a CRI pod, under runc and gVisor.

Spike code for experiment 20. For each run and each runtime handler (in
alternating order across runs, so neither always goes first), starts a CRI
pod running Ollama with the GPU attached through CDI and the model store
bind-mounted from the host, then for each model:

  1. unloads every model, so the first request loads from disk (page cache);
  2. sends --requests generate requests with a fixed prompt, seed,
     temperature 0 and output length;
  3. records Ollama's own timings (load, prompt eval, eval) and the model's
     size in VRAM from /api/ps. Ollama falls back to the CPU when CUDA
     fails, so size_vram is what shows the GPU was really used.

Prints one JSON line per request, then a summary line per handler and model.

    cri_ollama.py --pull                # once: fetch the models into the store
    cri_ollama.py [--runs 2] [--requests 5]

Run on the Bazzite desktop after install_bazzite_gpu.sh. Needs passwordless
sudo for crictl.
"""

import argparse
import json
import pathlib
import statistics
import subprocess
import tempfile
import time
import urllib.error
import urllib.request

IMAGE = "docker.io/ollama/ollama:0.40.6"
GPU = "nvidia.com/gpu=all"
MODELS_DIR = "/var/tmp/allmyram-ollama"
PORT = 11434
PROMPT = ("Explain, in about two hundred words, how a hash table handles collisions, "
          "and compare chaining with open addressing.")
OPTIONS = {"seed": 42, "temperature": 0, "num_predict": 256}


def crictl(*args: str) -> str:
    r = subprocess.run(["sudo", "-n", "crictl", *args], capture_output=True, text=True)
    if r.returncode != 0:
        raise RuntimeError(f"crictl {' '.join(args)} failed: {r.stderr.strip()[-800:]}")
    return r.stdout.strip()


def api(ip: str, path: str, body: dict | None = None, timeout: float = 600) -> dict:
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(f"http://{ip}:{PORT}{path}", data=data,
                                 headers={"Content-Type": "application/json"})
    try:
        with urllib.request.urlopen(req, timeout=timeout) as r:
            return json.loads(r.read())
    except urllib.error.HTTPError as e:
        raise RuntimeError(f"ollama {path}: HTTP {e.code}: {e.read().decode(errors='replace')[:500]}") from None


def upstream_dns() -> list[str]:
    """The host's upstream IPv4 resolvers, minus Tailscale's.

    containerd copies the host's /etc/resolv.conf into the pod, and on
    Bazzite that names systemd-resolved's stub (127.0.0.53), which the pod's
    network namespace can't reach. The pod network is IPv4 only, and
    Tailscale's resolver (100.100.100.100) would answer for the tailnet.
    """
    servers = []
    for line in pathlib.Path("/run/systemd/resolve/resolv.conf").read_text().splitlines():
        parts = line.split()
        if len(parts) == 2 and parts[0] == "nameserver" and "." in parts[1] and parts[1] != "100.100.100.100":
            servers.append(parts[1])
    if not servers:
        raise RuntimeError("no upstream IPv4 resolver in /run/systemd/resolve/resolv.conf")
    return servers


class OllamaPod:
    def __init__(self, handler: str):
        self.handler = handler
        self.tmp = tempfile.TemporaryDirectory(prefix="allmyram-exp20-")
        self.pod = None

    def __enter__(self) -> "OllamaPod":
        d = pathlib.Path(self.tmp.name)
        uid = f"exp20-{self.handler}-{time.monotonic_ns()}"
        pod_json = d / "pod.json"
        pod_json.write_text(json.dumps({
            "metadata": {"name": uid, "namespace": "allmyram", "uid": uid, "attempt": 1},
            "log_directory": f"/tmp/allmyram-exp20/{uid}",
            "dns_config": {"servers": upstream_dns()},
            "linux": {},
        }))
        ctr_json = d / "ctr.json"
        ctr_json.write_text(json.dumps({
            "metadata": {"name": "ollama"},
            "image": {"image": IMAGE},
            "envs": [{"key": "OLLAMA_HOST", "value": f"0.0.0.0:{PORT}"}],
            "mounts": [{"container_path": "/root/.ollama", "host_path": MODELS_DIR}],
            "log_path": "ollama.log",
            "CDI_devices": [{"name": GPU}],
        }))
        t0 = time.monotonic()
        self.pod = crictl("runp", "--runtime", self.handler, str(pod_json))
        self.cid = crictl("create", self.pod, str(ctr_json), str(pod_json))
        crictl("start", self.cid)
        self.ip = json.loads(crictl("inspectp", self.pod))["status"]["network"]["ip"]
        while True:
            try:
                self.version = api(self.ip, "/api/version", timeout=2)["version"]
                break
            except OSError:
                if time.monotonic() - t0 > 60:
                    raise RuntimeError(f"ollama not answering after 60 s; logs:\n{self.logs()[-1500:]}")
                time.sleep(0.2)
        self.ready_s = round(time.monotonic() - t0, 2)
        return self

    def logs(self) -> str:
        r = subprocess.run(["sudo", "-n", "crictl", "logs", self.cid], capture_output=True, text=True)
        return r.stdout + r.stderr

    def __exit__(self, *exc) -> None:
        if self.pod:
            subprocess.run(["sudo", "-n", "crictl", "stopp", self.pod], capture_output=True)
            subprocess.run(["sudo", "-n", "crictl", "rmp", self.pod], capture_output=True)
        self.tmp.cleanup()


def unload_all(p: OllamaPod) -> None:
    for m in api(p.ip, "/api/ps")["models"]:
        api(p.ip, "/api/generate", {"model": m["name"], "keep_alive": 0})


def bench_model(p: OllamaPod, run: int, model: str, requests: int) -> list[dict]:
    unload_all(p)
    rows = []
    for i in range(requests):
        t0 = time.monotonic()
        r = api(p.ip, "/api/generate", {"model": model, "prompt": PROMPT, "stream": False,
                                        "options": OPTIONS, "keep_alive": "5m"})
        wall = time.monotonic() - t0
        loaded = {m["name"]: m for m in api(p.ip, "/api/ps")["models"]}.get(model, {})
        row = {
            "run": run, "handler": p.handler, "model": model, "request": i,
            "wall_s": round(wall, 3),
            "load_s": round(r["load_duration"] / 1e9, 3),
            "prompt_tok_s": round(r["prompt_eval_count"] / (r["prompt_eval_duration"] / 1e9), 1)
            if r.get("prompt_eval_duration") else None,
            "eval_tokens": r["eval_count"],
            "eval_tok_s": round(r["eval_count"] / (r["eval_duration"] / 1e9), 1),
            "size_vram_mib": loaded.get("size_vram", 0) // 2**20,
            "size_mib": loaded.get("size", 0) // 2**20,
            "response_head": r["response"][:60],
        }
        print(json.dumps(row), flush=True)
        rows.append(row)
    return rows


def summarize(rows: list[dict]) -> None:
    keys = sorted({(r["handler"], r["model"]) for r in rows})
    for handler, model in keys:
        rs = [r for r in rows if r["handler"] == handler and r["model"] == model]
        cold = [r["load_s"] for r in rs if r["request"] == 0]
        warm = [r["eval_tok_s"] for r in rs if r["request"] > 0]
        print(json.dumps({
            "summary": True, "handler": handler, "model": model,
            "cold_load_s": cold,
            "eval_tok_s_median": statistics.median(warm) if warm else None,
            "eval_tok_s_range": [min(warm), max(warm)] if warm else None,
            "prompt_tok_s_median": statistics.median([r["prompt_tok_s"] for r in rs if r["request"] > 0 and r["prompt_tok_s"]] or [0]),
            "size_vram_mib": sorted({r["size_vram_mib"] for r in rs}),
            "same_output": len({r["response_head"] for r in rs}) == 1,
        }), flush=True)


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--handlers", default="runc,runsc-gpu-pinned")
    parser.add_argument("--models", default="llama3.2:3b,llama3.1:8b")
    parser.add_argument("--runs", type=int, default=2)
    parser.add_argument("--requests", type=int, default=5)
    parser.add_argument("--pull", action="store_true",
                        help="fetch the models into %s under runc, then exit" % MODELS_DIR)
    args = parser.parse_args()
    handlers = args.handlers.split(",")
    models = args.models.split(",")
    pathlib.Path(MODELS_DIR).mkdir(exist_ok=True)
    crictl("pull", IMAGE)
    if args.pull:
        with OllamaPod("runc") as p:
            for m in models:
                t0 = time.monotonic()
                api(p.ip, "/api/pull", {"model": m, "stream": False}, timeout=3600)
                print(json.dumps({"pulled": m, "seconds": round(time.monotonic() - t0, 1)}), flush=True)
        return
    rows = []
    for run in range(args.runs):
        order = handlers if run % 2 == 0 else handlers[::-1]
        for handler in order:
            with OllamaPod(handler) as p:
                print(json.dumps({"run": run, "handler": handler, "ollama": p.version, "ready_s": p.ready_s}), flush=True)
                for m in models:
                    rows += bench_model(p, run, m, args.requests)
                gpu_lines = [l for l in p.logs().splitlines() if "inference compute" in l or "no compatible GPUs" in l]
                print(json.dumps({"run": run, "handler": handler, "gpu_log": [l[-220:] for l in gpu_lines]}), flush=True)
    summarize(rows)


if __name__ == "__main__":
    main()
