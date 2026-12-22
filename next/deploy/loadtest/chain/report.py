#!/usr/bin/env python3
"""Results of the full-chain load test.

  report.py <levels.jsonl> [<levels.jsonl of another build>...]   Markdown table
  report.py --level <dir> <label> <scenario> <build>              one level as JSON (run.sh)"""
import json, os, sys


def level(d, label, scenario, build):
    read = lambda n: open(os.path.join(d, n)).read() if os.path.exists(os.path.join(d, n)) else ""
    k = json.loads(read("k6.json") or "{}")
    cfg = k.get("config", {})
    t0 = k.get("start_epoch_ms", {}).get("value", 0) / 1000
    lo, hi = t0 + cfg.get("ramp", 0), t0 + cfg.get("ramp", 0) + cfg.get("hold", 0)
    rows = [json.loads(l) for l in read("samples.jsonl").splitlines()]
    s = [r for r in rows if lo <= r["t"] <= hi]
    r = {"label": label, "scenario": scenario, "build": build, "rpm": cfg.get("rpm"), "hold_s": cfg.get("hold")}
    first, total = k.get("hold_added_first_byte_ms", {}), k.get("hold_added_total_ms", {})
    pct = lambda m, p: round(m[f"p({p})"], 1) if f"p({p})" in m else None
    r.update(achieved_rpm=round(k.get("hold_complete", 0) / max(cfg.get("hold", 1), 1) * 60), started=k.get("started", 0), complete=k.get("complete", 0),
             dropped=k.get("dropped_iterations", 0), status={n[7:]: v for n, v in sorted(k.items()) if n.startswith("status_")} | ({"truncated": k["truncated"]} if k.get("truncated") else {}),
             added_p50=pct(first, 50), added_p95=pct(first, 95), added_p99=pct(first, 99), added_total_p50=pct(total, 50), added_total_p95=pct(total, 95), added_total_p99=pct(total, 99),
             turn2_p50=pct(k.get("hold_added_first_byte_turn2_ms", {}), 50), turn2_p99=pct(k.get("hold_added_first_byte_turn2_ms", {}), 99),
             unbound_p50=pct(k.get("hold_added_first_byte_unbound_ms", {}), 50), unbound_p99=pct(k.get("hold_added_first_byte_unbound_ms", {}), 99))
    if len(s) > 1:
        a, b = s[0], s[-1]
        dt = b["t"] - a["t"]
        r["cpu"] = {n: round((b["proc"][n][0] - a["proc"][n][0]) / dt, 2) for n in b["proc"] if n in a["proc"]}
        r["rss_mb"] = {n: round(max(x["proc"][n][1] for x in s if n in x["proc"])) for n in b["proc"]}
        r["machine_busy_cores"] = round((b["machine"]["busy"] - a["machine"]["busy"]) / dt, 1)
        r["other_jobs_cores"] = round(sum(x["others"]["total"] for x in s[1:]) / dt, 1)
        r["mem_available_min_mb"] = min(x["machine"]["mem_available_mb"] for x in s)

        def rate(src, key):
            v = [x for x in s if key in x[src]]
            return (v[-1][src][key] - v[0][src][key]) / (v[-1]["t"] - v[0]["t"]) if len(v) > 1 else None
        rnd = lambda v, n=0: None if v is None else round(v, n)
        r["valkey"] = {"cmds_per_s": rnd(rate("valkey", "total_commands_processed")), "out_mb_s": rnd((rate("valkey", "total_net_output_bytes") or 0) / 2**20, 1),
                       "in_mb_s": rnd((rate("valkey", "total_net_input_bytes") or 0) / 2**20, 1), "mem_mb": rnd(max((x["valkey"].get("used_memory", 0) for x in s)) / 2**20)}
        r["pg"] = {"tx_per_s": rnd(rate("pg", "xacts")), "wal_mb_s": rnd((rate("pg", "wal_bytes") or 0) / 2**20, 1), "wal_sync_per_s": rnd(rate("pg", "wal_sync")),
                   "active_avg": rnd(sum(x["pg"].get("active", 0) for x in s) / len(s), 1), "lock_wait_max": max(x["pg"].get("lock_wait", 0) for x in s)}
        r["mock_inflight_avg"] = rnd(sum(x["mock"].get("now", 0) for x in s) / len(s))
        r["at_cap_max"] = max(x["mock"].get("at_cap", 0) for x in s)
        r["sample_errors"] = sum("error" in x[g] for x in s for g in ("valkey", "pg", "mock"))
    inf = json.loads(read("inflight.json") or "{}")
    r["mock"] = {n: inf.get(n) for n in ("requests", "peak", "max_per_key")} | {"accounts_over_cap": len(inf.get("over_cap") or [])}
    if scenario != "mock":
        checks = [l.split("|") for l in read("reconcile.txt").splitlines()]
        r["reconcile"] = {c[0]: c[1] for c in checks if len(c) == 3}
        r["slots_left"] = len(read("slots_left.txt").split())
        r["queue_left"] = len(read("queue_left.txt").split())
        r["waits"] = [l.split("|", 1)[1] if l.startswith("wait|") else l for l in read("waits.txt").splitlines()]
        r["rerouted"] = k.get("rerouted", 0)
        r["drain_s"] = int(read("drain_s.txt") or -1)
        r["checks_ok"] = len(checks) >= 7 and all(len(c) == 3 and c[2] in ("t", "info") for c in checks) and r["slots_left"] == 0 and r["queue_left"] == 0 and r["mock"]["accounts_over_cap"] == 0
    return r


def table(paths):
    rows = [json.loads(l) for p in paths for l in open(p)]
    print("| 步骤 | 构建 | 目标 RPM | 达成 RPM | 状态码 | 首字节附加 p50/p95/p99 ms | 总耗时附加 p50/p95/p99 ms | CPU 核：核心1/核心2/插件/PG/Valkey/k6/mock | 整机忙核（其中别的任务） | 内存 MB：核心1/核心2/PG 最大后端/Valkey | Valkey 命令/s | PG 事务/s、WAL 刷盘/s、锁等待峰值 | 单账号在途峰值 | 对账 |")
    print("|" + "---|" * 14)
    for r in rows:
        c, m, v, p = (r.get(x) or {} for x in ("cpu", "rss_mb", "valkey", "pg"))
        g = lambda d, *n: "/".join(str(d.get(x, "-")) for x in n)
        c["plugin"] = round(c.get("plugin1", 0) + c.get("plugin2", 0), 2)
        st = "，".join(f"{a}×{b}" for a, b in r["status"].items()) + (f"，未发出×{r['dropped']}" if r["dropped"] else "")
        print("|", " | ".join(map(str, (r["label"], r["build"], r["rpm"], r["achieved_rpm"], st, g(r, "added_p50", "added_p95", "added_p99"), g(r, "added_total_p50", "added_total_p95", "added_total_p99"),
              g(c, "node1", "node2", "plugin", "pg", "valkey", "k6", "mock"), f"{r.get('machine_busy_cores', '-')}（{r.get('other_jobs_cores', '-')}）", g(m, "node1", "node2", "pg", "valkey"), v.get("cmds_per_s", "-"),
              f"{p.get('tx_per_s', '-')}、{p.get('wal_sync_per_s', '-')}、{p.get('lock_wait_max', '-')}", r["mock"]["max_per_key"],
              "-" if r["scenario"] == "mock" else "通过" if r.get("checks_ok") else "有差异"))), "|")


if __name__ == "__main__":
    if len(sys.argv) == 6 and sys.argv[1] == "--level":
        print(json.dumps(level(*sys.argv[2:])))
    elif len(sys.argv) > 1:
        table(sys.argv[1:])
    else:
        sys.exit(__doc__)
