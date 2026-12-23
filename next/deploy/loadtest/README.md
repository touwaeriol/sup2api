# 计费压测（#50）

验证“取消预扣、缓存余额准入、每个请求一条自动提交的记账语句”（CONTRACTS §63.7、§165）在高流量下不出 503、账对得上。方法与通过标准来自讨论串 #50 定稿设计 §6.3。

**不要在生产库上跑任何一步。** 用与线上同规格的 PostgreSQL（Supabase 分支库、同规格实例）或本地库。

| 文件 | 用途 |
|---|---|
| `pgbench/setup.sql` | 在已有核心表结构的库里建压测夹具：用户 900001..900000+N、各自的 API Key 和余额行、一个账号分组 |
| `pgbench/hot_full.sql` | 一个计费请求：先插一行 `pending` 用量（settler 的做法），再执行记账语句 `billUsageStmt`（两条语句各自自动提交，与核心相同） |
| `pgbench/verify.sql` | 压测后的对账：没有 pending 行、每条计费行恰好一条 `usage:` 流水、Σ total_cost == −Σ 流水 delta、`balance_after` 链连续且等于余额 |
| `pgbench/cleanup.sql` | 删除夹具和压测产生的行 |
| `k6/billing.js` | 端到端：单个 API Key 按固定到达率打网关，上游是 `next/deploy/mock-upstream` |
| `toxiproxy/compose.yml` | 在核心和 PostgreSQL 之间加延迟、断开（故障注入） |
| `local/lat.sh`、`local/run-e2e.sh` | 没有 Docker 时在本机设延迟、跑一次端到端并采集、对账（见 2 节“本机跑”） |
| `../../e2e/loadtest_fixture_test.go` | `LT_FIXTURE=1` 时在核心上建压测用的用户、分组、账号和 API Key；`LT_CHAIN_ACCOUNTS=N` 时建全链路压测的账号（第 5 节） |
| `k6/chain.js`、`chain/` | 全链路压测：两个核心、大量账号、会话、用户和 Key，可以换核心构建做对比（第 5 节） |

`hot_full.sql` 里的记账语句抄自设计 §3.2，要与 `server/internal/billing/bill_usage.go` 保持一致，那边改了这里跟着改。

## 1. 单用户上限 X（pgbench）

关键的一步：同一用户的记账语句在 `user_balances` 那一行上串行，单用户上限由提交时的 WAL 刷盘决定（设计 §6.1）。

1. 准备库：核心迁移过的空库（或分支库）。本地可以用 `go run ./cmd/sub2api dev` 起的库，或者把 `server/internal/migrations/*.sql` 依次用 `psql -f` 执行到一个新库（只有 `0097_authz_hardening.sql` 会因为执行器建的临时表报一个错，计费相关的表不受影响）。
2. 先看刷盘：

   ```sql
   SHOW synchronous_commit; SHOW synchronous_standby_names; SHOW fsync;
   ALTER SYSTEM SET track_wal_io_timing = on; SELECT pg_reload_conf();   -- 需要超级用户；托管库在控制台改
   SELECT pg_stat_reset_shared('wal');
   -- 跑完 pgbench 后：
   SELECT wal_sync, wal_sync_time, wal_sync_time / NULLIF(wal_sync, 0) AS avg_sync_ms FROM pg_stat_wal;
   ```

3. 建夹具并跑：

   ```sh
   export PGURL='postgres://...'
   psql "$PGURL" -v users=64 -f pgbench/setup.sql
   # 单个热点用户：TPS 就是单用户上限，X = TPS × 60 × 0.6（留 40% 余量）
   pgbench -n -c 64 -j 8 -T 60 -D ulo=1 -D uhi=1  -f pgbench/hot_full.sql "$PGURL"
   # 64 个不同用户：全局的提交上限
   pgbench -n -c 64 -j 8 -T 60 -D ulo=1 -D uhi=64 -f pgbench/hot_full.sql "$PGURL"
   psql "$PGURL" -f pgbench/verify.sql
   ```

   - `-D ulo/uhi` 选用户范围（1..N，对应 900001..900000+N），每个事务随机挑一个。
   - pgbench 到时间时会停在某个客户端的两条语句之间，所以跑完最多留下 `-c` 行 `pending`，`verify.sql` 第 1 项会显示这个数（端到端压测里这一项必须是 0）。其余三项必须全是 `t`。
   - 客户端到库的 RTT 也会限制 TPS：每个客户端每秒最多 1 /（2 × RTT + 执行）个事务，所以要测锁和刷盘的上限，就在库所在的机器上跑 pgbench。
   - 单用户场景下 `-c` 不是越大越好：同一行上排队的会话越多，PostgreSQL 的行锁交接越慢。本地实测（fsync 开，NVMe）16 个客户端约 3900 TPS，64 个约 2450，128 个约 1700，256 个约 990。核心里同时在跑的记账语句不超过 `SUB2API_BILLING_WORKERS`（建议 16），所以单用户上限 X 用 `-c 16` 的结果，`-c 64` 只是偏保守的下界。
4. 用完 `psql "$PGURL" -f pgbench/cleanup.sql`。

本地冒烟（2026-12-13，testpg：PostgreSQL 16，`fsync=off`、`synchronous_commit=off`，数字只说明脚本能跑，不代表线上）：单用户 16 个客户端 10 秒约 5900 TPS，64 个用户约 1.5 万 TPS，经 toxiproxy 加单向 3ms 后单用户约 1100 TPS（16 个客户端被 RTT 限住）；`verify.sql` 后三项全部为 `t`。

## 2. 端到端（k6）

环境（设计 §6.3 第 2 步）：

- 两台核心，规格与线上一致；独立的 PostgreSQL 16 和 Valkey 8；
- mock 上游：`next/deploy/mock-upstream`（`MOCK_ADDR=0.0.0.0:18080`），建一个指向它的账号（`SUB2API_GATEWAY_ALLOW_PRIVATE_UPSTREAM=true`）。k6 在请求体的 `metadata.mock_delay_ms` / `metadata.mock_status` 里告诉 mock 每个请求的时长和要返回的错误（mock 的规则 4），流式返回 usage；
- 核心到 PostgreSQL 的延迟：`toxiproxy/compose.yml`，核心的 DSN 指向 `<toxiproxy 主机>:15432`：

  ```sh
  PG_UPSTREAM=<pg>:5432 PG_ONE_WAY_MS=3 docker compose -f toxiproxy/compose.yml up -d            # server 场景，R ≈ 6ms
  PG_UPSTREAM=<pg>:5432 PG_UP_MS=15 PG_DOWN_MS=14 docker compose -f toxiproxy/compose.yml up -d  # dmit 场景，R ≈ 29ms
  ```

- 核心：`SUB2API_PG_MAX_CONNS=32`、`SUB2API_BILLING_WORKERS=16`；压测用户的并发上限 ≥ 每秒请求数 × 平均时长（2 万 RPM、2 秒 → 至少 700），余额充足，透支上限按需要设置；
- 对照组：现在的 develop（有预扣），同样的环境。

场景（`k6 run -e BASE_URL=... -e API_KEY=sk-... ... k6/billing.js`）：

| 场景 | 参数 |
|---|---|
| 冒烟 | `-e SCENARIO=smoke`（300 RPM，1 分钟） |
| 阶梯找拐点 | `-e SCENARIO=step`（默认 5k→10k→20k→30k→40k RPM，每级 5 分钟；`STEPS`、`STEP_DURATION` 可改） |
| 2 万 RPM 稳态 30 分钟 | `-e SCENARIO=steady -e RPM=20000 -e DURATION=30m`（阈值：`status_503`、`billing_busy` 为 0，否则 k6 以非零退出） |
| 40% 上游错误 | 稳态加 `-e ERROR_RATE=0.4`（`ERROR_STATUS` 默认 529，可改 429、500） |
| 两个节点各 50% | 两个 k6 分别打两台核心，各 `RPM=10000`；或在前面放负载均衡 |
| 故障注入 | 稳态期间：`kill -9` 一个核心；`curl -X POST <toxiproxy>:8474/proxies/pg -d '{"enabled":false}'` 断开 10 秒再 `{"enabled":true}`；`curl -X POST <toxiproxy>:8474/proxies/pg/toxics/pg_down -d '{"attributes":{"latency":50}}'` 把延迟升到 50ms；重启 Valkey |

其他参数：`ENDPOINT=openai` 改打 `/v1/chat/completions`；`MODEL`；`MEDIAN_MS`（上游时长中位数，默认 2000，对数正态分布）；`MAX_VUS`。k6 输出的 `completed_ok` 是成功完成的请求数，`status_503`、`billing_busy`（503 且正文含 "billing is busy"）、`status_402`、`status_429` 分别计数。

本地冒烟（2026-12-13）：k6 v1.4.2 直接打 mock-upstream（不经核心），300 RPM、15 秒、`ERROR_RATE=0.2`，75 个请求 60 个成功、15 个 529，脚本本身没有问题。

### 本机跑（没有 Docker）

2026-12-13 的本地压测就是这样跑的（结果见讨论串 #50 的 loadtest-report.md）：

1. PostgreSQL 16：`initdb` 一个新库，`fsync=on`、`synchronous_commit=on`、`shared_preload_libraries=pg_stat_statements`、`max_connections=400`；Valkey：`valkey-server --port <端口> --save ''`。
2. toxiproxy：从 GitHub Release 下 `toxiproxy-server` 单文件，`toxiproxy-cli create -l 127.0.0.1:<代理端口> -u 127.0.0.1:<PG 端口> pg`；`local/lat.sh <单向 ms>` 设两个方向的延迟（`TOXI` 指 API 地址）。
3. mock 上游：`cd next/deploy/mock-upstream && go build && MOCK_ADDR=127.0.0.1:<端口> ./mock-upstream`。
4. 核心：在 `next/plugins/anthropic` 里（先放一个占位的 `ui/native/dist/entry.js`），带 `DATABASE_URL=<经 toxiproxy 的 DSN>`、`REDIS_URL`、`SUB2API_GATEWAY_ALLOW_PRIVATE_UPSTREAM=true`、`SUB2API_PG_MAX_CONNS=32`、`SUB2API_BILLING_WORKERS=16` 执行 `sub2api-plugin dev --core <sub2api> --no-watch --state <目录> --addr 127.0.0.1:<端口>`。对照组用 develop 构建的 `sub2api` 和另一个库。
5. 夹具：`cd next/e2e && LT_FIXTURE=1 E2E_BASE_URL=... E2E_ADMIN_EMAIL=admin@sub2api.localhost E2E_ADMIN_PASSWORD=<state>/secrets.json 的 admin_password E2E_MOCK_URL=<mock> E2E_MOCK_INTERNAL_URL=<mock> E2E_NODE_URLS=<核心> go test -run TestLoadtestFixture -v .`，打印 USER_ID、MODEL、API_KEY。再把并发上限调大（测试库里直接改，然后重启核心）：`UPDATE users SET max_concurrency = 5000 WHERE id = <USER_ID>; UPDATE accounts SET max_concurrency = 100000 WHERE id = <ACCOUNT_ID>;`。
6. 一次运行：`PGURL=<直连 PG> BASE_URL=<核心> API_KEY=... USER_ID=... MODEL=... TOXI=<toxiproxy API> bash local/run-e2e.sh new-15ms 15 5000,10000,20000 2m`。输出在 `out/<标签>/`：k6 结果、每秒的 pending 行数和锁等待、积压清零用时（`drain.txt`）、对账（`recon.txt`：计费总额、`usage:` 流水总额、计费行数、流水行数、重复的幂等键数）、记账延迟（`bill_ms.txt`）、`verify.sql` 输出。
   - develop（有预扣）每个请求写三条流水（预扣、退还、`usage:`），`verify.sql` 第 3 项把预扣也算作 `kind='usage'`，在对照组上会是 `f`，看 `recon.txt` 和余额前后差即可。

## 3. 采集

- k6 的状态码与延迟（上面的计数器、`request_ms` 分位数）；
- `pg_stat_statements` 前后差（开始前 `SELECT pg_stat_statements_reset();`）：缓存命中时准入阶段没有计费语句；记账语句（`WITH billed AS (UPDATE usage_logs ...`）的调用数 ≈ 计费请求数；
- `pg_stat_activity` 里的锁等待：`SELECT wait_event_type, wait_event, count(*) FROM pg_stat_activity GROUP BY 1, 2;`，每秒采一次；
- 核心的计数器（设计 §3.6：`billing_worker_queue_len`、`bill_usage_seconds`、`bill_usage_applied_total`、`usage_pending_oldest_seconds`、`usage_failed_exhausted_rows`、`billing_overdraft_events_total`），在节点状态或日志里；
- 记账延迟（请求结束到 billed）：usage 行没有 billed 时间，`created_at` 是请求开始的时间，所以用流水的 `created_at` 减去 usage 的 `created_at + latency_ms`（直接相减会把上游耗时也算进去）：

  ```sql
  SELECT percentile_cont(ARRAY[0.5, 0.99]) WITHIN GROUP (ORDER BY extract(epoch FROM l.created_at - u.created_at) * 1000 - u.latency_ms) AS bill_ms
  FROM usage_logs u JOIN balance_ledger l ON l.idempotency_key = 'usage:' || u.request_id
  WHERE u.user_id = <压测用户> AND u.created_at >= '<开始时间>';
  ```

- 压测结束 2 分钟后对账：`psql "$PGURL" -v lo=<用户 id> -v hi=<用户 id> -f pgbench/verify.sql`，再核对 k6 的 `completed_ok` 与 `SELECT count(*) FROM usage_logs WHERE user_id = <压测用户> AND created_at >= '<开始时间>' AND success`。

## 4. 通过标准

1. 2 万 RPM 稳态期间 503 为 0（不再出现 "billing is busy"）；
2. 记账延迟 p99 ≤ 300ms（R=6ms）或 ≤ 1s（R=29ms），记账队列长度 p99 < 200；
3. 对账零偏差：k6 成功完成的请求数 == usage 行数；`Σ billed total_cost == 余额减少量 == −Σ usage: 流水 delta`；压测结束后 2 分钟内没有 pending 行（`verify.sql` 四项全为 `t`）；
4. 故障注入之后第 3 条仍然成立：不重复扣；只丢 kill 那一刻还在插入前队列里的记录，数量与日志（`logLost`）一致；
5. 阶梯场景测出的拐点与第 1 步的 X 偏差在 30% 以内；
6. 对照组（develop）在几百 RPM 就出现 503，证明环境能复现原来的问题。

## 5. 全链路压测（大量账号，`chain/`）

第 1–4 节压的是单个用户的计费；这一节压选号、会话粘滞、并发上限、转发、用量和计费整条链路：k6 → 两个核心（共用一个 PostgreSQL、一个 Valkey）→ anthropic 插件 → mock 上游。全部在本机回环端口上，不需要 Docker。

| 文件 | 用途 |
|---|---|
| `chain/env.sh` | 端口、目录和库名，全部可用环境变量覆盖 |
| `chain/build.sh <名字> [<next 目录>]` | 从任意检出构建核心和签名的插件包，放在 `$LT_HOME/build/<名字>`；用 `go build -overlay` 加一个 pprof 监听，不改产品代码 |
| `chain/stack.sh up\|nodes\|down\|status` | 起停 PostgreSQL（`sdk/testpg` 的二进制，独立数据目录，`fsync=on`）、Valkey、mock、两个核心；每个构建用自己的库 `lt_<名字>`；`nodes` 会清空 Valkey |
| `chain/fixture.sh` | 分组、用户、Key（SQL），账号（控制台 API），场景成员关系；可重复执行 |
| `chain/run.sh <标签> <场景> <RPM>` | 跑一级：爬坡、保持、采样、pprof、等积压清空、对账；`mock` 场景绕过核心直接打 mock |
| `chain/probe.sh <场景>` | 空闲时逐类请求测 Valkey 的 CPU 和命令数（有绑定、无会话、会话首个请求） |
| `chain/compare.sh <构建1> <构建2> <后缀> "a 1000" ...` | 两个构建逐级交替跑同样的步骤，结果在 `$LT_HOME/out-<构建>/` |
| `chain/prefill.sh <空位数>` | 用占位成员填满场景 `a` 的账号槽位，只留几个空位（`run.sh` 的 `PREFILL`）：不用上万个真实请求就能测“5000 个账号几乎全满” |
| `chain/report.py <levels.jsonl>...` | 把一个或几个构建的结果打成一张 Markdown 表 |

场景（账号并发上限默认 4）：

| 场景 | 账号 |
|---|---|
| `a` | 5000 个账号在一个分组 |
| `b` | 同样 5000 个账号分在 50 个分组，每组 100 个 |
| `c` | 饱和：前 `C_ACCOUNTS`（默认 100）个账号一个分组，容量 = 账号数 × 4 ÷ 平均时长（默认约 2.2 秒，100 个账号约 1.07 万 RPM），RPM 给到它以上 |
| `d` | 参照：10 个不限并发的账号，候选几乎没有读取成本，量的是链路其余部分的上限 |

默认负载：80% 请求带会话（`metadata.user_id`，每个会话 6 个请求、间隔 10 秒，各会话错开），20% 不带；80% 流式；首字节中位数 800ms（对数正态）加 20 个增量共 1.3 秒；2000 个用户各一个 Key；请求随机发给两个核心。都是 `k6/chain.js` 开头列出的环境变量，经 `run.sh` 传入。

```sh
export LT_HOME=$HOME/lt-chain            # 放在真实磁盘上，不要放内存盘
# 需要 PATH 里有 go、psql、valkey-server、valkey-cli、jq、python3；k6 在 PATH、$LT_HOME/bin/k6 或 K6=<路径>
# initdb/postgres 默认取 sdk/testpg 下载的那份（没有时先在 next/ 下 go run ./sdk/testpg/cmd/testpg start），或设 PG_BIN
cd next/deploy/loadtest/chain
bash build.sh base && bash stack.sh up && bash fixture.sh
bash run.sh mock-100k mock 100000        # 先确认发生器和 mock 撑得住
for r in 1000 2500 5000; do bash run.sh a-$r a $r; done
for r in 5000 20000 50000; do bash run.sh b-$r b $r; done
TIMEOUT=130 MAX_VUS=8000 bash run.sh c-12000 c 12000    # 排队最长 120 秒，客户端超时要更长
python3 report.py $LT_HOME/out/levels.jsonl
bash stack.sh down
```

对比另一个构建（改动所在的检出在 `/path/to/other`，脚本和 mock 仍用这一份）：

```sh
bash build.sh fix /path/to/other/next
for b in base fix; do CORE_BUILD=$b bash stack.sh up; CORE_BUILD=$b bash stack.sh nodes; CORE_BUILD=$b bash fixture.sh; done
bash compare.sh base fix r1 "a 2500" "b 50000" "c 16000"
python3 report.py $LT_HOME/out-base/levels.jsonl $LT_HOME/out-fix/levels.jsonl
```

给 Valkey 加启动参数用 `VALKEY_ARGS`（按空格拆开），只在 `up` 启动 Valkey 时生效，已经在跑的要先 `down`：

```sh
bash stack.sh down && VALKEY_ARGS="--io-threads 4" bash stack.sh up
valkey-cli -p 21379 config get io-threads    # 确认生效；端口是 VALKEY_PORT
```

**`io-threads` 不用开**：它只把网络收发分给别的线程，脚本和命令仍在一个线程里执行。同节点的请求共用读取之后，Valkey 忙的是执行命令，不是收发。本机（16 线程）实测，目标都是 10 万 RPM：

| | 达成 RPM | 首字节附加 p99 |
|---|---|---|
| `d`（10 个账号），单线程（默认） | 99756 | 104–123ms |
| `d`，`--io-threads 4` | 99753 | 125ms |
| `b`（5000 个账号分 50 组），单线程 | 72508 | 1.8 秒 |
| `b`，`--io-threads 4` | 73955 | 2.1 秒 |

怎么读结果：

- “首字节附加”= 客户端看到的首字节时间 − 要求 mock 等待的时间；“总耗时附加”同理，其中约 10–20ms 是 mock 自己 26 次定时器的误差（看 `mock` 场景的同一列）。只统计保持阶段开始的请求。
- 一级的对账通过指：客户端完整收到的回答数 = 成功的用量行数（客户端超时放弃的请求，核心会读完上游并照常计费，允许多出这么多行）；没有 pending；每条计费行恰好一条流水，总额相等；每个用户余额 = 初始余额 + 流水；Valkey 里没有剩下的 `slot:*`；mock 看到的单账号在途峰值不超过并发上限（`GET /__inflight`）。
- “未发出”是 k6 没有空闲 VU 而放弃的请求（`MAX_VUS`，默认 8 秒的量；预分配的不够、正在补时也会少量出现），说明目标到达率没有达到。
- “别的任务”是同机其他进程占的核数，不为零时这一级的结果要重跑确认。
- 每级的原始数据在 `$LT_HOME/out/<标签>/`：`k6.json`、`samples.jsonl`（每秒各进程 CPU/内存、Valkey、PostgreSQL、mock 在途）、`cpu1.pb.gz`（`go tool pprof $LT_HOME/build/<名字>/sub2api <文件>`）、`valkey_commandstats.txt`、`valkey_slowlog.txt`、`pg_statements.txt`、`reconcile.txt`、`node_warnings.txt`。

排队与故障（都是 `run.sh` 的环境变量）：

- `CHAOS=term|kill`：保持阶段第 `CHAOS_AT`（默认 20）秒对核心 2 发信号，`chaos.txt` 每秒记下两个节点各占多少槽位、超限的账号数、排队人数。连接被拒或“node is draining”的请求由 k6 改发另一个核心（`rerouted`）；`kill` 后多等 45 秒让死节点的槽位被回收。`kill -9` 时已答复客户端、但还没写入数据库的用量（批量间隔 200ms）会丢，对账会显示“有差异”。
- `PREFILL=<空位数>`：先填满场景 `a`。`probe.sh full` 测全部占满时拒绝一个请求的成本。
- `waits.txt`：每次排队的结局、等待时间分布、没排队就被 429 的请求耗时、被多个账号服务过的会话数（请求的 `X-Request-Id` 带会话号，记在 `usage_logs.client_request_id`）。对账还要求没有剩下的 `queue:*`。

没有覆盖：网关外壳（`sub2api-gateway`）、插件沙箱、核心到 PostgreSQL/Valkey 的网络延迟（要加时见第 2 节的 toxiproxy，把 `PGURL` 指过去）、上游错误与换号、大请求体、WebSocket。
