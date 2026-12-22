#!/usr/bin/env python3
"""Samples the stack of the full-chain load test every second until a stop file
appears: CPU and memory per process, Valkey, PostgreSQL, the mock's in-flight
requests and the machine. One JSON object per line.

  sample.py <out.jsonl> <stop file> <account cap> name=pid ...

The environment is that of env.sh (exported by run.sh): PGURL, VALKEY_PORT, MOCK_URL."""
import json, os, socket, subprocess, sys, time, urllib.request

out, stop, cap = sys.argv[1:4]
roots = {k: int(v) for k, v in (a.split("=") for a in sys.argv[4:])}
TICK = os.sysconf("SC_CLK_TCK")
PAGE = os.sysconf("SC_PAGE_SIZE")
opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))


def procs():
    """pid -> (ppid, name, cpu seconds, rss MB)"""
    t = {}
    for p in os.listdir("/proc"):
        if p.isdigit():
            try:
                s = open(f"/proc/{p}/stat").read()
            except OSError:
                continue
            name, f = s[s.index("(") + 1:s.rindex(")")], s[s.rindex(")") + 2:].split()
            t[int(p)] = (int(f[1]), name, (int(f[11]) + int(f[12])) / TICK, int(f[21]) * PAGE / 2**20)
    return t


def groups(t):
    """CPU and memory per root; the children of a node are its plugins. PostgreSQL's
    exited backends drop out of the sum (the pools keep theirs)."""
    kids = {}
    for pid, (ppid, *_ ) in t.items():
        kids.setdefault(ppid, []).append(pid)
    g = {}
    for name, root in roots.items():
        if root not in t:
            continue
        g[name] = [t[root][2], t[root][3]]
        for k in kids.get(root, []):
            into = g[name] if name == "pg" else g.setdefault("plugin" + name[-1], [0, 0])
            into[0] += t[k][2]
            into[1] = max(into[1], t[k][3]) if name == "pg" else into[1] + t[k][3]
    return g


seen = {}


def others(t):
    """CPU seconds since the last sample of what is not the stack, the three
    busiest by name: other jobs on the machine take part in every result."""
    ours = set(roots.values())
    d = {}
    for pid, (ppid, name, cpu, _) in t.items():
        if pid not in ours and ppid not in ours and pid != os.getpid():
            d[name] = d.get(name, 0) + max(0, cpu - seen.get(pid, 0 if seen else cpu))
    seen.clear()
    seen.update({pid: v[2] for pid, v in t.items()})
    return {"total": round(sum(d.values()), 2)} | {n: round(c, 2) for n, c in sorted(d.items(), key=lambda x: -x[1])[:3] if c >= 0.1}


def valkey_info():
    s = socket.create_connection(("127.0.0.1", int(os.environ["VALKEY_PORT"])), 5)
    s.settimeout(5)
    s.sendall(b"INFO\r\n")
    buf = b""
    while b"\r\n" not in buf:
        buf += s.recv(65536)
    n = int(buf[1:buf.index(b"\r\n")])
    while len(buf) < n + buf.index(b"\r\n") + 4:
        buf += s.recv(65536)
    s.close()
    d = dict(l.split(":", 1) for l in buf.decode().split("\r\n") if ":" in l)
    return {k: float(d[k]) for k in ("total_commands_processed", "used_cpu_user_main_thread", "used_cpu_sys_main_thread", "used_memory",
                                     "connected_clients", "total_net_input_bytes", "total_net_output_bytes") if k in d}


SQL = """select json_build_object('xacts', (select xact_commit + xact_rollback from pg_stat_database where datname = current_database()),
 'active', (select count(*) from pg_stat_activity where state = 'active' and pid <> pg_backend_pid() and datname = current_database()),
 'lock_wait', (select count(*) from pg_stat_activity where wait_event_type = 'Lock'),
 'wal_bytes', (select wal_bytes from pg_stat_wal), 'wal_sync', (select wal_sync from pg_stat_wal),
 'usage_rows', (select last_value from usage_logs_id_seq))"""


def attempt(f):
    try:
        return f()
    except Exception as e:  # a sample may fail while the stack is overloaded: say so and go on
        return {"error": str(e)[:200]}


def machine():
    c = [int(x) for x in open("/proc/stat").readline().split()[1:9]]
    m = {l.split(":")[0]: int(l.split()[1]) for l in open("/proc/meminfo")}
    return {"busy": (sum(c) - c[3] - c[4]) / TICK, "mem_available_mb": m["MemAvailable"] // 1024, "load1": os.getloadavg()[0]}


with open(out, "w") as f:
    while not os.path.exists(stop):
        t0 = time.time()
        t = procs()
        f.write(json.dumps({
            "t": t0, "proc": groups(t), "others": others(t), "machine": machine(), "valkey": attempt(valkey_info),
            "pg": attempt(lambda: json.loads(subprocess.run(["psql", os.environ["PGURL"], "-qAtc", SQL], capture_output=True, timeout=10, check=True).stdout)),
            "mock": attempt(lambda: json.load(opener.open(f"{os.environ['MOCK_URL']}/__inflight?cap={cap}", timeout=5))),
        }) + "\n")
        f.flush()
        time.sleep(max(0, 1 - (time.time() - t0)))
