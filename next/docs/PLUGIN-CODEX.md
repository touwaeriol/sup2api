# ChatGPT（Codex）：`codex` 插件、`codex-hub` 与 `sub2api-codex-cli`

本文档是现行 `codex` 薄适配插件（`0.9.10`）、独立单实例单客户端反代服务 `codex-hub`（`next/hubs/codex`）与官方对齐传输桥 `sub2api-codex-cli`（`next/codex-cli`，基线 `openai/codex` `codex-rs` `rust-v0.180.0`）的架构与协议权威参考。
七条不可妥协的开发与审计红线见 [`next/plugins/codex/AGENTS.md`](../plugins/codex/AGENTS.md)，核心契约见 [`CONTRACTS.md`](CONTRACTS.md) §83、§141–§143、§157、§172、§177.3、§179；早期逐版本历史记录（原旧版分节归档）见仓库根目录 [`CHANGELOG.md`](../../CHANGELOG.md)。

## 1. 架构定位与模块边界

`codex` 体系并非透明正向代理，而是把多节点 `sup2api` 网关的异构下游请求收敛为**每个上游 ChatGPT 订阅账号唯一锁定的单机官方 Codex 客户端实例**。仅供账号所有者自用本人 ChatGPT 订阅，严禁将多人账号拼成号池对外转售（授权界面 `UsageNotice` 常驻提示并附官方条款链接）。

| 模块 | 运行位置与职责边界 |
|---|---|
| `next/plugins/codex`（`0.9.10`） | 跑在多节点 `sup2api` 核心内的薄适配插件（`hostCompat: ">=0.3.34 <0.4.0"`，`hostUICompat: "^4.0"`），无 `exec`、`net.direct`、`net`、`broadcast` 宿主权限，不随包分发 CLI。生产代码为 4 包无环 DAG（`codexprim -> persona -> account -> codex`）加 `ui/native` 原生微前端，复用 `next/subhub-client` 与 `next/subhub/plugin-ui`，负责协议桥接、网关双签名、代理票据解封、按变更字段增量同步及只读订阅/重置缓存。 |
| `next/hubs/codex`（`codex-hub`） | 独立部署的**严格单实例（single-instance）**单客户端反代服务（默认监听 `:18900`），自有 PostgreSQL 16（默认 schema `codex_hub`）与 Valkey（默认 DB `1`，前缀 `cxhub:`）。基于 `next/subhub` 与 `@subhub/web-kit`，由 `SingletonLeaseGuard`（租约键 `codex_hub:singleton_lease`）执行失主自围栏退出，作为**唯一权威配置与凭据源（Remote-SSOT）**统一托管加密 OAuth 令牌、单飞续期、`auto_reset`、线协议伪装（`wiredisguise`）、槽位池与密文环（`simstate`）、后台握手与分层遥测（`bgtelemetry`）及 `sub2api-codex-cli` 进程监管。 |
| `next/codex-cli`（`sub2api-codex-cli` `0.180.0`） | Rust 官方传输桥与独立 CLI（依赖 `next/subhub/rust-bridge` 与 `next/subhub/rust-net-policy`）：按账号 OS 身份双栈选择 TLS/HTTP，负责 zstd 请求压缩、Responses WebSocket 官方 fork `tungstenite` 帧层、32 MiB SSE 终态帧门控、`wire_tap` 实时观测与 HTTP 400 `encrypted_rectify` 重流。 |

## 2. 构建与部署 `codex-hub`

### 2.1 单二进制内嵌构建与运行环境

`codex-hub` 出站 100% 经 `sub2api-codex-cli` 传输桥发出，无任何 Go 直连回退路径。生产单二进制通过 `-tags embedcli` 将 `linux/amd64` 的 `sub2api-codex-cli` 嵌入只读段（源码仓库不提交该二进制）：

```sh
cd next/codex-cli && cargo build --release --locked
sh ../.github/next-ci/next-check-static-tls.sh target/release/sub2api-codex-cli   # Linux 构建核验静态 OpenSSL 无宿主 libssl 依赖
install -Dm0755 target/release/sub2api-codex-cli ../hubs/codex/internal/clibin/bin/linux-amd64/sub2api-codex-cli
cd ../hubs/codex && GOWORK=off CGO_ENABLED=0 go build -tags embedcli \
  -ldflags "-X github.com/Sub2API-Devs/sup2api/next/subhub/hubcore.Revision=$(git rev-parse HEAD)" -o codex-hub ./cmd/codex-hub
```

用镜像构建时在仓库根执行，`REVISION` 传当前提交号：

```sh
docker build --build-arg REVISION=$(git rev-parse HEAD) -f next/hubs/codex/Dockerfile next/ -t codex-hub:latest
```

- **构建标识 `revision`**：`REVISION` 写进二进制（`next/subhub/hubcore.Revision`）和镜像标签 `org.opencontainers.image.revision`，启动日志的 `codex-hub listening` 行和 `GET /healthz` 都有 `revision` 字段。没传时这两处为 `unknown`，镜像标签为空字符串。`codex-hub` 没有单独的版本号，更新后用它确认新代码已生效：`curl -s http://127.0.0.1:18900/healthz` 返回的 `revision` 应等于构建时的提交号。

- **glibc 基线**：Rust 二进制动态链接构建机 `glibc`。目标宿主机或容器为 Debian Bookworm（`glibc 2.36`）时，须在 Bookworm 环境或使用 `next/hubs/codex/Dockerfile`（`--target codex-hub-bin`）构建，避免在高版本 `glibc` 机器直编后报 `GLIBC_2.39 not found`。
- **解包与进程监管（`internal/clibin`、`internal/bridge`）**：启动时流式校验并原子解包至 `$CODEX_HUB_STATE_DIR/cli/<version>/`（先写 `.tmp-*`、`chmod 0755`、`fsync` 后 `rename`，目录权限收紧为 `0700`，新子进程就绪后清理旧版本目录与 >10 分钟残留临时文件）。启动遇 `ETXTBSY` 自动重试最多 3 次（间隔 20ms）；不使用 `Pdeathsig`（避免 Go 线程回收误杀子进程），子进程通过 `stdin` EOF 感知父进程退出。未带 `-tags embedcli` 构建时须显式配置 `CODEX_HUB_CLI_BIN`。
- **测试替身**：单测默认通过 `internal/bridge/bridgetest`（及 `bridgetest/fakecli`）运行真实桥接 IPC 协议；内嵌真 Rust 二进制联测执行 `GOWORK=off go test -tags embedcli -race -count=1 -v ./internal/clibin ./internal/bridge -run '^TestEmbedded'`（跑完删掉临时放入的二进制）。

### 2.2 环境变量、单实例约束与数据库迁移

`DATABASE_URL` 与 `REDIS_URL` 不带前缀，其余变量统一以 `CODEX_HUB_` 开头（`internal/identity` 与 `next/subhub/config`）：

| 环境变量 | 必填 / 默认值 | 说明 |
|---|---|---|
| `DATABASE_URL` | **必填** | PostgreSQL 16 连接串（DSN 不写 `pool_*` 参数） |
| `REDIS_URL` | **必填** | Valkey / Redis 7+ 连接串 |
| `CODEX_HUB_MASTER_KEY` | **必填** | 主密钥，用于 PG 凭据/单号密钥行级 AAD AES-256-GCM 加密与 OAuth 临时会话加密 |
| `CODEX_HUB_LISTEN` | `:18900` | HTTP 监听地址（承载管理台、`/api/v1/*` 与数据面 `/v1/*`） |
| `CODEX_HUB_SCHEMA` | `codex_hub` | 独立非 `public` PG schema（迁移锁 `codex_hub_migrate`） |
| `CODEX_HUB_PG_MAX_CONNS` | `15` | PG 连接池最大连接数 |
| `CODEX_HUB_REDIS_DB` / `CODEX_HUB_REDIS_PREFIX` | `1` / `cxhub:` | Valkey 逻辑库（设 `-1` 沿用 `REDIS_URL` 库号）与键前缀 |
| `CODEX_HUB_ADMIN_USERNAME` / `CODEX_HUB_ADMIN_PASSWORD` | `admin` / 空 | 初始管理员账号与密码（会话前缀 `s2h_`，7 天寿命 + Valkey 防爆破锁定） |
| `CODEX_HUB_BOOTSTRAP_ADMIN_API_KEY` | 空 | 引导管理密钥（`cxh_adm_...`，轮换环境变量自动吊销旧引导键） |
| `CODEX_HUB_STATE_DIR` | 系统临时目录子项 | **单实例独占**运行态与 CLI 解包目录（多实例共用会互相清理运行中二进制） |
| `CODEX_HUB_CLI_BIN` | 空（走内嵌 CLI） | 显式指定外部 `sub2api-codex-cli` 可执行文件路径 |
| `CODEX_HUB_TRUSTED_PROXIES` | 空（不信任转发头） | 受信任反代 CIDR 列表（可设 `none`） |
| `CODEX_HUB_MAX_BODY_MB` / `CODEX_HUB_MAX_INFLIGHT_BODY_MB` | `320` / `0`（不限） | 单请求体大小上限与全局在途数据面请求体预算（超预算返 `503 local_capacity`） |
| `CODEX_HUB_ALLOW_PRIVATE` / `CODEX_HUB_ALLOW_PRIVATE_PROXY` | `false` / `false` | 仅测试/内网环境放行私网目标上游或私网代理地址 |
| `CODEX_HUB_AUTH_BASE_URL` / `CODEX_HUB_CHATGPT_BASE_URL` | 官方地址 | 覆盖 `https://auth.openai.com` 与 `https://chatgpt.com`（仅联测/沙箱用） |
| `CODEX_HUB_IGNORE_SINGLETON_LEASE` | `false` | 仅开发调试跳过单实例租约围栏，生产严禁开启 |

- **PG 迁移与存量兼容**：`internal/migrations` 包含 `0001_init.sql`、`0002_account_parity_fields.sql`、`0003_remove_disabled_account_status.sql`、`0004_account_telemetry_mode.sql`。`internal/identity.CodexIdentity` 中的表名（`gpt_accounts`）、AAD 命名空间（`codex_hub`）、密钥前缀（`cxh_adm_`、`cxh_ak_`）、请求头前缀（`X-Codex-Hub-`）及签名标签由 `compat_golden_test.go` 对照 `testdata/codex_hub_0.9.7.json` 锁死，严禁修改。
- **`codex-hub` 对外接口与 15 项远端全局设置**：
  - **管理端接口（`Authorization: Bearer cxh_adm_...` 或管理台 `s2h_` 会话）**：
    - `GET / PUT /api/v1/settings`：读取或部分更新 15 项远端运行设置——`user_agent` / `originator`（及回显 `configured_*`、`default_*`）、`session_pool_size`（`0..64`，默认 `4`）、`session_ttl_minutes`（`5..1440`，默认 `240`）、`turn_pool_size`（`0..128`，默认 `5`）、`turn_ttl_minutes`（`1..1440`，默认 `10`）、`native_websocket`（别名 `native_websocket_enabled`，默认 `true`）、`ws_max_connections`（`1..1024`，默认 `8`）、`telemetry_enabled`（默认 `false`）、`encrypted_rectify_enabled`（默认 `true`）、`require_proxy`（默认 `false`）、`auto_reset_enabled`（默认 `false`）、`auto_reset_threshold_dir`（`"gte"|"lte"`，默认 `"gte"`）、`auto_reset_days`（`0..7`，默认 `3`）、`auto_credits_enabled`（默认 `false`）；
    - `POST /api/v1/oauth/codex/{start,exchange}`、`POST /api/v1/oauth/device/{start,poll}`、`POST /api/v1/accounts/import`：PKCE / 设备码授权与凭据导入；
    - `GET /api/v1/overview`、`GET / PATCH / DELETE /api/v1/accounts/:id`、`POST /api/v1/accounts/summaries`、`POST /api/v1/accounts/:id/{test,refresh-usage,rotate-key}`、`POST /api/v1/proxies/test`：账号管理（支持 `X-Codex-Hub-Verify-Key-Hash` 归属校验与单号 `telemetry_mode` 配置）、原生链路模型测试与代理探测。
  - **单账号数据面与自省接口（`Authorization: Bearer cxh_ak_...`）**：
    - 数据面：`POST /v1/responses`（HTTP SSE）、`GET /v1/responses`（原生 WebSocket Upgrade）、`POST /v1/images/{generations,edits}`；
    - 自省与重置：`GET / PATCH /api/v1/account/self`、`GET /api/v1/account/{info,usage,reset-credits}`、`POST /api/v1/account/reset-credits/consume`。

### 2.3 私网连通与住宅代理拓扑

- **`sup2api -> codex-hub` 直连**：当 `codex-hub` 部署在私网 IP、本机回环、Docker 网桥或 Tailscale 地址而 `sup2api` 以生产模式运行时，`sup2api` **必须**配置 `SUB2API_GATEWAY_ALLOW_PRIVATE_UPSTREAM=true`。插件通过 `ui.settings.upstreamFields: ["hub_base_url"]` 与 `pluginsdk.SendPluginRequest` 始终直连 `codex-hub`，即使 `sup2api` 账号绑定了 `ProxyID` 也不会把发往 `codex-hub` 的内网请求绕经住宅代理。
- **`codex-hub -> OpenAI` 代理与 DNS 防泄漏**：账号绑定的住宅代理（支持 `http`、`https`、`socks5`、`socks5h`）同步至 `codex-hub` 由 `sub2api-codex-cli` 访问 OpenAI。经代理发包前只做目标域名静态白名单与 IMDS/非公网字面量检查，**不在宿主机预先发起额外 DNS 查询**；`socks5://` 与 `socks5h://` 严格按配置执行不互改（HTTP 走 `socks5h://` 及 WebSocket 走 `socks5`/`socks5h` 时均由远端代理解析目标域名，防止宿主机 DNS 暴露上游域名）。
- **强制代理与代理实测**：`codex-hub` 全局设置 `require_proxy = true`（默认 `false`）时，无代理账号拒绝发包、清除代理或无代理导入均返回 `400 proxy_required`（不污染账号状态）。`POST /api/v1/proxies/test`（及 `sup2api` 侧 `PlatformService.TestProxy` -> `POST /api/v1/account-types/codex/:type/proxy/test`）经 `sub2api-codex-cli` 无登录态探测官方端点，区分正常 JSON 应答、Cloudflare 拦截与代理不可达。

## 3. 薄适配插件 `codex`（`0.9.10`）控制面与授权同步

### 3.1 账号类型、默认模型与流式契约

- **两种账号类型（同属 `creationGroup: "codex"`，配置完全对称）**：
  1. `codex_oauth`（`ChatGPT（Codex） · OAuth`，排首位，控制台新建账号默认选中）：通过 `codex-hub` 执行 Sign in with Codex 浏览器 PKCE 授权，或直接绑定已有单号密钥 `cxh_ak_...`；
  2. `codex_device`（`ChatGPT（Codex） · 设备码`）：通过 `codex-hub` 执行 Codex 设备码授权，或直接绑定已有 `cxh_ak_...`。
- **默认模型与端点**：内置 10 个默认模型——`gpt-6.3-astra`（默认测试模型 `DefaultTestModel`，测试提示词 `"Reply with OK only."`）、`gpt-6.2-astra`、`gpt-6.2-sol`、`gpt-6.1-sol`、`gpt-6.1-terra`、`gpt-6-astra`、`gpt-6-sol`、`gpt-6-luna`、`gpt-5.6-luna`、`gpt-image-2`（已下线的 `gpt-5.6-sol`、`gpt-5.6-terra`、`gpt-5.5` 已移除）。挂内置 `openai` 平台，`answer: "passthrough"`，开放 `endpoints: ["responses", "responses_websocket", "images_generations", "images_edits"]`；`suggestedProtocols: ["anthropic.messages", "gemini.generate", "openai.chat"]`，`suggestedModelProtocols` 将 `gpt-image-2` 预绑定至 `["openai.images"]`。
- **`streamOnly: ["openai.responses"]` 与原生 WebSocket 动态上报**：ChatGPT Codex 上游仅接受 `stream: true`。当下游发起非流式请求（或转换自非流式 Chat/Messages/Gemini）时，核心自动将上游请求置为流式，按 SSE 读取 `response.completed` / `response.incomplete`（`output` 为空时按 `output_index` 收集沿途 `response.output_item.done`）合成为非流式 JSON 后走计费与响应转换；客户请求到的搜索结果（`results`、`action.sources`）和推理摘要（`summary`）也在这些条目里，随非流式回答一起返回（§5.2），使用记录的 `stream` 仍记客户端视角 `false`（[`CONTRACTS.md`](CONTRACTS.md) §83）。插件实现 `UpstreamWebSocket()`，按远端设置 `native_websocket_enabled`（默认 `true`）实时向核心开关原生 WebSocket（关闭时自动回退核心 HTTP SSE 桥，见 [`OPENAI-RESPONSES-WEBSOCKET.md`](OPENAI-RESPONSES-WEBSOCKET.md)）。
- **跨跳上下文头与网关双签名**：`BuildUpstream` 改写映射后的上游 `model`，附加 `Authorization: Bearer <cxh_ak_...>`、`X-Codex-Hub-Request-Id`、`X-Codex-Hub-Client-Protocol`、`X-Codex-Hub-Session-Fingerprint`、`X-Codex-Hub-Upstream-Model`、`X-Codex-Hub-Endpoint`、WebSocket 握手种子 `X-Codex-Hub-WS-Init`，以及防伪造网关双签名 `X-Codex-Hub-Gateway-Sig`（同时携带覆盖 `account_api_key` + `is_probe` 的 `codex-hub-gw-v1` 与额外绑定 `UserID` + `APIKeyID` 的 `codex-hub-gw-v2`）。清单声明 `accountBoundHeaders: ["x-codex-turn-state"]`，换号重试时由核心自动剥除旧账号粘性令牌。

### 3.2 OpenAI OAuth PKCE、设备码、令牌续期与 JWT 声明

所有与 `auth.openai.com` 的交互均由 `codex-hub` 经 `sub2api-codex-cli`（绑定账号/表单代理）执行，公开客户端 `client_id = app_EMoamEEZ73f0CkXaXp7hrann`：

1. **浏览器 OAuth PKCE（`codex_oauth`）**：授权地址 `https://auth.openai.com/oauth/authorize` 使用 `EncodeOrderedForm` 严格按官方 `codex-rs` 10 参数顺序输出：`response_type=code`、`client_id`、`redirect_uri=http://127.0.0.1:1455/auth/callback`、`code_challenge`、`code_challenge_method=S256`、`state`、`scope=openid profile email offline_access api.connectors.read api.connectors.invoke`、`id_token_add_organizations=true`、`codex_cli_simplified_flow=true`、`originator`（独立 CLI 本地监听 `127.0.0.1:1455`，占用时回退 `1457`；管理台粘贴回调 URL/查询串/片段完成 `POST /oauth/token` 换码，Valkey 加密会话单次原子销毁，**有意不发**已废弃的二次 `obtain_api_key` `token-exchange`）。
2. **设备码授权（`codex_device`）**：`POST /api/accounts/deviceauth/usercode` 获取 `device_auth_id` 与 `user_code`（拒绝含控制字符的 `user_code`，404 提示需在 ChatGPT 安全设置开启设备码登录；验证页 `https://auth.openai.com/codex/device`，有效期 15 分钟）→ 集群锁保护下轮询 `POST /api/accounts/deviceauth/token` → `POST /oauth/token`（`redirect_uri=https://auth.openai.com/deviceauth/callback`）换取令牌。
3. **单飞令牌刷新与失败分类**：`POST https://auth.openai.com/oauth/token` 发送 JSON `{"grant_type":"refresh_token","client_id","refresh_token","refresh_reason"}`（不带 `scope`；`refresh_reason` 按触发源取 `proactive_expiry`、`forced` 或 `unauthorized_recovery`），保存轮换后的 `refresh_token`。仅 `401`、`refresh_token_expired`、`refresh_token_reused`、`refresh_token_invalidated` 与 `400 invalid_grant` 判为终止性 `AUTH_REJECTED`，其余归为瞬时错误稍后重试；**访问令牌未过期时若提前续期被拒，保留现行有效令牌与全部会话槽、`thr:*`、Cookie 及 WS 租约继续服务，到期前不再对同一 `refresh_token` 重复提前续期**。
4. **双 JWT 声明提取（不验签）**：`ParseJWTIdentity(idToken, accessToken)` 从 `https://api.openai.com/auth` 提取 `chatgpt_account_id`、`chatgpt_plan_type`、`chatgpt_subscription_active_until`（双令牌均合法时取较新时间戳，规范化为 RFC3339 UTC）与令牌 `iat`（缺失按 `exp - 10d` 推算，维护 `verified_at`）；`chatgpt_account_is_fedramp` 严格仅读 `id_token`（为真时出站加 `x-openai-fedramp: true`）；`email` 优先读顶层，缺失时回退 `https://api.openai.com/profile`。

### 3.3 管理路由、用户权限与归属同步边界

插件声明 3 项用户权限（默认均授予 `admin`、`operator`，其中 `codex:manage` 为 `sensitive`）与 17 条管理路由（`/api/v1/p/codex/*`）：

| 权限 | 管理路由 | 用途与安全边界 |
|---|---|---|
| `codex:manage` | `POST /hub/test`、`PUT /hub/settings`、`GET /agent/default`、`POST /auth/codex/{start,exchange}`、`POST /auth/device/{start,poll}`、`POST /auth/key/verify` | Hub 连通性探测（禁同主机 `https->http` 降级重放且无写副作用）、推送 15 项远端运行设置、读取生效默认 UA/Originator、发起/完成 OAuth 与设备码会话（支持 `X-Sub2API-Proxy-Ticket` 经 `ResolveProxyTicket` 解封表单代理；会话绑定发起者 `UserID` 与 `account_id`，`account_id > 0` 强制 `checkAccountUpdateScope` 防 IDOR；旧单号密钥在 Hub 侧 `404` 时自动签发新键自愈）、校验粘贴的明文 `cxh_ak_...`（拒绝掩码 `"******"`） |
| `codex:reset` | `POST /reset-credits/list`、`POST /reset-credits/consume`、`POST /reset-credits/summary` | 查询可用官方重置卡明细、单账号手动消耗 1 次重置卡（行操作 `reset-credit`，90s 锁互斥，原样透传 `409` `auth_rejected`/`busy`/`nothing_to_reset`/`no_credit`）、批量读取本地 KV 重置次数缓存（`<= 500` 个账号） |
| `codex:view` | `GET /hub/settings`、`POST /account/remote`、`POST /subscription/summary`、`POST /issue/summary`、`GET /automation/defaults`、`POST /automation/summary` | 只读拉取远端设置（不可达时降级 `200 {"configured":true,"reachable":false,"warning":...}` 锁定远程表单防误覆写）、读取单账号远端视图（管理密钥优先，回退单号密钥 `/api/v1/account/info`）、批量读取套餐到期/异常徽标/自动化生效策略与合并去重后的最近 10 条 `auto_history` |

- **Remote-SSOT、单号密钥归属核验与账号启停边界**：
  - `sup2api` 启动与 `Configure` **只读拉取** `GET /api/v1/settings`（5 秒缓存）与 `POST /api/v1/accounts/summaries`，绝不反向推送覆写 `codex-hub`。`/api/v1/settings` 支持部分字段 `PUT`；`GET` 返回的 `configured_originator` / `configured_user_agent` 为管理员显式配置值（空串表示跟随默认），插件与管理台统一按 `configured_*` 回显。
  - `sup2api` 本地插件设置仅存 `{"hub_base_url", "hub_api_key"}`；单账号 `CredentialsJson` 仅存 `{"account_api_key", "remote_account_id"}`（`SettingsJson` 恒为 `"{}"`；`sensitiveFields` 仍保留 `["account_api_key", "access_token", "refresh_token", "id_token"]` 遮蔽未重新保存的 `0.8.x` 存量行）。
  - 凡携带 `remote_account_id` 的修改、绑定或删除，必须经 `GET /api/v1/account/self` 或请求头 `X-Codex-Hub-Verify-Key-Hash: <sha256(account_api_key)>` 强制核验归属；新建/编辑弹窗在最终点击“保存”前**绝不提前改写 `hub_binding/<account_id>`**（先经代理预授权、保存前改为无代理的自动清除临时授权代理）。
  - 清单仅订阅 `account.created`、`account.updated`、`account.deleted`：`account.updated` **严格仅按 `ev.ChangedFields` 增量同步宿主 `name` 与 `proxy`**（只改 `status`/`priority`/`concurrency` 时发 **0** 次 `PATCH`）。**账号启停只归 `sup2api` 调度决定**：`codex-hub` 无 `disabled` 状态（迁移 `0003`），`auth_expired`、`rate_limited`、`error` 仅为观测状态，不拦截请求或模型测试。

## 4. 单账号唯一客户端身份与 `sub2api-codex-cli 0.180.0` 传输栈

### 4.1 唯一固定客户端身份与默认预设

- **全链路单号单客户端锁死**：每个上游账号在入库时固化专属随机 UUIDv4 `installation_id`（自动淘汰历史弱确定性回退值）及唯一客户端 `Originator` / `User-Agent`，全生命周期（OAuth 刷新、`/wham/*`、HTTP/WS `/responses`、生图、后台遥测）严格由同一 `Persona` 单源派生，**严禁按线程或入站请求头动态切换客户端外壳**。
- **新建默认 `MacOS · Codex Desktop`（`arm64`）**：未配置全局 `user_agent` / `originator` 覆盖且新建/授权账号（及无绑定代理探测）未显式指定预设时，`persona.DefaultMacOSClientIdentity(installationID)` 按 `installation_id` SHA-256 在 `{"Mac OS 15.7.1", "Mac OS 15.6.1", "Mac OS 15.5.0", "Mac OS 15.4.1"}`（`arm64`）4 个官方桌面预设中确定性分配，固定 `Originator = "Codex Desktop"`、带 `(Codex Desktop; 26.1215.22330)` 后缀（`/wham/*` 对应无客户端后缀的桌面 UA，沙箱语义为 `seatbelt`）。
- **多平台预设与旧版门控**：管理台与插件表单提供 `MacOS · Desktop`、`MacOS · CLI`、`Linux · CLI`、`Windows · Desktop`、`Windows · CLI` 5 套官方预设（终端列表严格对齐 `codex-rs/terminal-detection`）。存量已入库账号保持既有身份零跳变；显式锁定旧版本号（`pin_user_agent_version` 且 `< 0.180.0`）的账号经 `Supports0180WireFeatures` 自动关闭 `0.180.0` 专属线字段与新遥测事件，防止跨代际特征撕裂。

### 4.2 双栈 TLS、`TurnClientLease` 与 SSE 终态完成门控

- **按 OS 家族选择 TLS 与 HTTP 协议栈**：
  - **macOS / Windows 身份（含默认 `MacOS · Codex Desktop`）、无 UA 登录请求及自定义 CA（`CODEX_CA_CERTIFICATE` / `SSL_CERT_FILE`）**：使用 `rustls 0.23.46 + aws-lc-rs + prefer-post-quantum (X25519MLKEM768)`，ALPN 协商 `h2, http/1.1`（HTTP/2）；
  - **Linux CLI 身份（无自定义 CA）**：使用从源码静态编译链接的原生 OpenSSL（`native-tls-vendored`，无 `native-tls-alpn`），严格保持官方 Linux CLI 的 TLS 1.3 + HTTP/1.1 指纹，绝不在握手报错时回退 `rustls`；
  - **Responses WebSocket**：统一走 `rustls 0.23.46 + aws-lc-rs` 与官方相同 commit 的 `openai-oss-forks/{tokio-tungstenite,tungstenite-rs}`（`permessage-deflate` 协商与分片压缩完全对齐），出站 `/responses` HTTP 请求体由 `sub2api-codex-cli` 执行 Zstandard（level 3）压缩，所有 `x-sub2api-*` 内部桥接头在发包前无条件剥离。
- **连接池隔离与 `TurnClientLease` 32 MiB SSE 终态门控**：HTTP 连接池采用有界空闲淘汰 `mini_moka::sync::Cache`，按 `(account_id, proxy_fp)` 严格隔离。对话流借用 `TurnClientLease`，按空行分界流式校验 SSE 事件帧（单帧上限 `32 MiB` `maxSSEEventBytes`）：**必须收到携带完整合法 JSON 对象的 `response.completed` 或 `response.incomplete`（含兼容 `response.done` 及流式生图 `image_generation.completed` / `image_edit.completed`）终态帧**才算完成，方可归还连接复用、清零残留 `last_error` 并记成功；若仅见 `event:` 无合法 JSON、收到 `response.failed` 或中途断流，立即销毁该连接并向未闭合下游流补发 `event: error`（`upstream_bad_gateway`）。

### 4.3 独立 CLI 子命令与下游官方 Codex CLI 接入清单

- **`sub2api-codex-cli` 独立用法**：除 `codex-hub` 托管调用的 `serve [--unix <sock> | --bind <addr>]` 外，支持独立子命令 `login`（本地 `127.0.0.1:1455` PKCE 或 `--device-auth`，凭据存 `~/.sub2api-codex/auth.json` 并兼容读取 `~/.codex/auth.json`）、`status`、`logout [--revoke]`、`test [--model gpt-6.3-astra] [--json]`、`quota`（别名 `usage`）、`reset-credits [list|use]`（别名 `resets`/`reset-cards`）、`responses [--raw-sse]`、`request`、`gateway [--bind] [--api-key]`、`version`、`help`。
- **下游官方 Codex CLI 接入本机防双发清单**：使用官方 Codex CLI 连接 `sup2api` 网关时，客户端机器须执行两项配置：① 运行 `codex logout` 清除本机残留 ChatGPT 登录态，防止旁路请求跨号认领网关响应 ID；② 在 `~/.codex/config.toml` 中关闭本机直连遥测双发：
  ```toml
  [analytics]
  enabled = false

  [otel]
  metrics_exporter = "none"
  ```

## 5. 出站 `codex-rs 0.180.0` 线协议、双轨出口与核心粘性规则

### 5.1 两阶段请求头净化与权威出站头重建

请求头净化分两阶段协作，**无条件常驻生效（不受遥测开关影响）**：

1. **`httpapi` 入口脏头剥离（第一阶段）**：`ownRequestHeaders` 剥离入站 `user-agent`；`isDirtyInboundHeader` 剥离 21 个追踪/组织/会话/浏览器精确头（`traceparent`、`tracestate`、`baggage`、`sentry-trace`、`uber-trace-id`、`x-amzn-trace-id`、`x-cloud-trace-context`、`x-client-request-id`、`openai-organization`、`openai-project`、`session_id`、`x-session-id`、`conversation_id`、`conversation-id`、`accept-language`、`origin`、`referer`、`x-real-ip`、`dnt`、`sec-gpc`、`priority`）与 13 类第三方/边缘前缀头（`anthropic-*`、`x-anthropic-*`、`x-stainless-*`、`x-claude-*`、`x-oai-*`、`x-b3-*`、`x-datadog-*`、`x-ot-*`、`ot-tracer-*`、`sec-ch-ua*`、`sec-fetch-*`、`x-forwarded-*`、`cf-*`），**同时保留入站 `Originator`、`Session-Id`、`X-Codex-Turn-Metadata` 等官方 Codex 头进入 `engine`** 供 Track 1 识别与加盐血缘提取。
2. **`wiredisguise` 权威头重建与传输桥排序（第二阶段）**：`buildBaseCodexHeaders`（HTTP `/responses`、WebSocket 握手、`/images/*`）配合 `PassHeaders` 空串墓碑，基于账号锁死 `Persona` 全新写出 `authorization`、`chatgpt-account-id`、可选 `x-openai-fedramp: true`、`originator`、`user-agent`、`version: 0.180.0`、`session-id`、`thread-id`、`x-client-request-id`、`x-codex-window-id`、`x-codex-installation-id`、`x-codex-turn-metadata`（纯 ASCII JSON）、`x-codex-beta-features: remote_compaction_v2`、`x-codex-routing-hint`、`x-codex-exclude`、`x-codex-exclude-stream-fields` 及受控条件头（`x-openai-subagent`、`x-openai-memgen-request`、加盐 `x-codex-parent-thread-id`、同轮 `x-codex-turn-state`、`x-openai-internal-codex-responses-lite`），100% 覆写/清空调用方原值，最后由 `sub2api-codex-cli` `header_order.rs` 按官方插入顺序精确排列。

### 5.2 请求体顶层字段、元数据白名单与工具 Schema 15 键结构归一化

- **顶层字段白名单与顺序**：按 `codex-api/src/common.rs` `ResponsesApiRequest` / `ResponseCreateWsRequest` 字段声明顺序输出；强制 `store: false`、`stream: true`，`prompt_cache_key` 覆写为加盐 `simstate` `session_id`；无条件剥离顶层 `instructions`、`background`（绝不输出 `"background": false`）、`temperature`、`top_p`、`max_output_tokens`、`truncation`、`user`、`metadata`、`safety_identifier`、`access_programs`、`request_country`、`conversation`、`conversation_id` 及 `"cache_control"` / `"prompt_cache_breakpoint"`。`include` 默认固定 `["reasoning.encrypted_content"]`（仅入站显式请求 `"output.encrypted_content"` 时保留该第 2 项），除下一条的两个搜索结果值外，其余值一律过滤。
- **`include` 里的搜索结果**：
  - `"web_search_call.results"` 与 `"web_search_call.action.sources"` 只在客户 `include` 显式写了该值、且出站请求顶层 `tools` 仍带托管 `web_search` 工具时逐个放行，HTTP 与 WebSocket 相同。`Responses Lite` 请求会去掉托管 `web_search`，因此不放行。
  - `web_search_<日期>`（如 `web_search_2025_08_26`）有意原样转发，不算托管搜索，也不放行搜索 `include`；客户要拿搜索结果请用 `web_search`。
  - 历史回放的 `web_search_call` 一律去掉 `results` 与 `action.sources`（官方 `ResponseItem::WebSearchCall` 没有这两个字段）。
  - **不得改成原样透传**：官方客户端从不发送其他值，每多放行一个就多一处可识别的差异，所以只在客户显式请求时放行确有需要的值。
- **推理摘要与 `stream_options`**：
  - 默认：`reasoning.summary` 有值（含 Hub 补的 `auto`）而客户没传 `stream_options`（或为 `null`）时，补 `{"reasoning_summary_delivery":"sequential_cutoff"}`。
  - 例外：客户请求里的 `reasoning.summary` 是有效值（`auto` / `concise` / `detailed`），且不是官方请求时，不补。这与官方关闭 `features.concurrent_reasoning_summaries` 后的形态一致。例外不区分客户端协议，HTTP 与 WebSocket 相同；从 Chat、Messages、Gemini 转换来的请求同样适用：`summary: "auto"` 由核心的协议转换器按客户的思考或 effort 参数写入（`next/sdk/irconv/canon/req_responses.go`）。只更新了 `codex-hub`、核心还没到 0.3.37 时，客户端关了思考、没要求返回思考或要求不返回，但带了思考或 effort 类参数，转换器也会写，所以可能收到思考内容（四种情况见 `CHANGELOG.md`）；核心 0.3.37 起由协议转换器修正。
  - “官方请求”的判断（`isOfficialCodexSender`）见 §5.3。第三方把官方基座指令照抄进顶层 `instructions` 时按官方处理，显式要摘要需要自己传 `"stream_options": {}`。
  - 实测依据（2027-01-01，HTTP，`effort: medium`、`summary: detailed`、不带工具）：带 `sequential_cutoff` 的 3 条（`gpt-6.2-astra` 2 条、`gpt-6.2-sol` 1 条）有 `reasoning` 项但 `summary` 为空；不带的 3 条（模型分布相同）都返回了摘要。样本少，不能当成上游的固定规则。
  - 实测执行了网页搜索的那一轮没有返回 `reasoning` 项，也就没有摘要：同日 15 条全部如此（`gpt-6.2-astra` 11 条、`gpt-6.2-sol` 3 条、`gpt-6.3-astra` 1 条，含不带 `sequential_cutoff` 的）；带搜索工具但没有触发搜索的 1 条正常返回摘要。
- **`client_metadata` 与 `x-codex-turn-metadata` 重建**：丢弃未知 `client_metadata` 键（HTTP 自动过滤 `ws_request_header_*` / `x-codex-ws-*`），由 `sub2api-codex-cli` 在出站前按 Rust `HashMap` 随机键序序列化；`mergeTurnMetadataMap` 按 `knownTurnMetadataKeys` 重建加盐身份与血缘 ID，无加盐父线程时 `delete(m, "parent_thread_id")`，无 `forked_from_thread_id` 时将 `fork` 类 `history_initialization` 回退为 `"new"`，剥离本地路径后**整键省略 `workspaces`**（不输出 `"workspaces":{}`），按账号 OS 对齐 `sandbox` / `sandbox_mode`，单调钳制 `turn_started_at_unix_ms >= UUIDv7(turn_id/thread_id)`，非 subagent 收敛 `agent_name = "/root"`，按账号有效遥测状态强制写 `analytics_enabled`。`turn` 请求体（非请求头/预热/压缩/记忆/生图）写入 `CallerScope` 隔离的步级 `sampling_request_id` 与同轮已校验 `predecessor_response_ids`（超 `8096` 字节上限时依次先裁 `predecessor_response_ids` 再裁 `sampling_request_id`）。
- **模型推理/详略度与 `codex_output_schema`**：`reasoning.effort`（`gpt-6.3*` 支持 `"none"` 且 `"persistent" -> "disabled"`；不支持 `"minimal"`/`"none"` 的 RLite 模型钳制为 `"low"`，缺省按 `models.json` 默认档位并补 `"summary": "auto"`）与 `text.verbosity` 按模型能力表归一化，未知新模型默认继承 `gpt-6.3-astra` 能力集。结构化输出 `text.format.schema`（`codex_output_schema`）完整保留全部 JSON Schema 关键字与客户端显式布尔 `strict`（`json_object` 转换置 `strict: false`）。
- **工具 `JsonSchema` 15 键结构归一化 vs 零正文篡改**：**严禁篡改工具 `name`、工具与属性 `description` 原文、`enum` 字面量及 Track 2 `function_call.arguments` / `function_call_output.output` 正文**；同时无条件按 `codex-rs/tools/src/json_schema/types.rs` 15 键白名单做结构归一化（强制 `strict: false`、省略 `defer_loading: false`、`const` 折叠为单元素 `enum`、推断缺失 `type`、空 `object` 补 `"properties": {}`、空 `array` 补 `"items": {"type":"string"}`、元组 `items: [...]` 折叠为 `{"anyOf": [...]}`、裁剪 `$schema`/`title`/`default`/`format`/`examples`/`maxItems`/`unevaluatedProperties` 等扩展键与不可达 `$defs`/`definitions`），并将非 OpenAI 格式 `call_id`（如 `toolu_*`）按 `CallerScope` 确定性映射为 `call_<24hex>`、为工具输出稳定生成加盐 `fco_<uuidv7>` / `ctco_<uuidv7>` 等线级 ID。显式携带托管 `web_search` 或对象形态 `tool_choice` 时跳过 Auto-RLite 保留顶层 `tools`。

### 5.3 双轨出口（Track 1 官方客户端 vs Track 2 `isolated_dynamic_tools`）

**原则：真官方请求用官方形式（Track 1），其余一律按第三方处理（Track 2）。** 布局、环境信息处理、是否补 `sequential_cutoff`（§5.2）用同一个判断 `isOfficialCodexSender`，满足任一条即为官方请求：

- 带 `x-codex-turn-metadata`（请求头或 `client_metadata`）；
- 带官方 `originator`，或请求头、`client_metadata` 里有其他官方标记（`x-codex-window-id`、`x-codex-installation-id`、`x-codex-guardian`、`x-openai-subagent`、`x-openai-memgen-request`）；
- 顶层 `instructions` 以官方基座指令开头（`isOfficialCodexBaseInstructions`），用来认出只靠 `originator` 表明身份的旧版官方客户端，因为插件不把 `originator` 传给 Hub。只认四种开头：`You are Codex`、`You are a coding agent running in the Codex`，以及 GPT-5.1、GPT-5.2 的 `You are GPT-5.x running in the Codex CLI, a terminal-based coding assistant.`；新增开头须有官方仓库原文依据；
- 探测请求。guardian、记忆请求不另设条件，它们总带上面的标记。

说明：

- **不算官方标记的内容**：`x-codex-turn-state`（请求头和 `client_metadata` 里都一样，客户可能把它传回来，上游握手返回时 Hub 也会把它写进首帧的 `client_metadata`）、`previous_response_id`、WebSocket 预热，以及 `input` 里的任何内容（压缩项、`encrypted_content`、照抄的官方提示词）。第三方请求带这些时仍走 Track 2。
- **第三方系统提示词的位置**：没有顶层 `instructions` 时，`system` 消息是 `input` 第一条才提升为 `model.base_instructions`；带完整历史的请求满足这个条件时，与首轮形式一致。前面还有其他条目（包括 `additional_tools`）时，它留在原位，只把角色改为 `developer`。
- **第三方 `input` 开头的 `developer` 消息一律不提升**，即使内容像官方指令。客户自己已标 `model.base_instructions`、内容又以官方基座指令开头的，标记保留。
- **官方请求同时有两处官方基座指令时**：顶层 `instructions` 作为基座指令发送；`input` 里那条如果客户端已标 `model.base_instructions`，标记保留。
- **续接帧例外**：带 `previous_response_id` 的 WebSocket 续接帧只含增量，第一条是 `system` 消息时不提升为 `model.base_instructions`，只把角色改为 `developer`。
- **已知差别**：客户在续接帧里重复传 `tools` 或 `instructions` 时，Hub 会再加一条 `additional_tools` 或基座指令，官方客户端不会重发。这是原有行为，没有改。
- **旧版官方客户端**：没有头和元数据标识、顶层 `instructions` 又不是官方基座指令的（例如用了自定义指令），按第三方处理。官方 0.180.0 每个请求都带标识，不受影响。
- **第三方照抄官方基座指令**：放进顶层 `instructions` 时按官方处理，走 Track 1 的布局，环境信息里的日期、时区等会被统一；路径和其他文字不动。
- **本地路径原样发给上游，官方请求也一样**（2027-01-01 用户决定）：消息和工具输出里 `<image>`、`<audio>` 标签的 `path`，以及 `<permissions instructions>` 里的 `The writable root(s)...` 句子都不删除。理由是与官方客户端发出的内容一致，模型也需要知道文件位置和可写目录。代价是多人共用一个账号时，上游会看到各人的真实路径。元数据里的 `workspaces` 仍整键省略（§5.2）。

| 维度 | Track 1：官方请求（CLI / Desktop / App-Server） | Track 2：其余全部请求（`isolated_dynamic_tools`） |
|---|---|---|
| 识别条件（`isOfficialCodexSender`） | 满足上面任一条（已运行 `isolated_dynamic_tools` 的官方 App-Server 请求归入本轨，绝不二次包裹） | 其余全部入站请求（对齐官方 App-Server `isolated_dynamic_tools: true`：`SessionIsolation::Explicit` + `ExplicitSessionInstructions` + `ToolPolicy { dynamic_tools_only: true }`，`BaseInstructionsProvenance::Custom`） |
| 工具布局 | 保留官方 `input` 消息结构；`input` 已带 `additional_tools` 时原样保留其位置，仍用顶层 `tools` 的旧版请求按右栏同样的 Auto-RLite 条件处理（工具 Schema 仍按 `0.180.0` 15 键规范校验） | 携带外部工具且满足 Auto-RLite 条件时剥离顶层 `tools`，在 `input[0]` 生成 `additional_tools`（`at_<UUIDv5(thread,tools)>`，`functions` 命名空间，`parallel_tool_calls: false`）；无工具时两者一并省略 |
| 基座指令（`model.base_instructions`） | 非空顶层 `instructions`；没有时，为 `input` 最前（或紧随 `additional_tools`）以官方基座指令开头的 `developer`/`system` 消息。归一化为无 `turn_id` / 无 `create_time` 的 `msg_<UUIDv5(thread,text)>` `model.base_instructions` | 紧随 `additional_tools` 之后（无工具时位于 `input[0]`）：将非空顶层 `instructions`（或缺省/为空时的首条纯文本 `role: "system"` 首段，续接帧除外；同条剩余非空段转为 `"generic.developer_instructions"` `developer`）100% 原文零改动封装为 `msg_<UUIDv5(thread,text)>` `model.base_instructions`（RLite 带 `provenance: {"type":"harness","hook":false}`，无 `turn_id`/`create_time`）；均为空或缺失时**直接省略该条目** |
| 上下文与正文处理 | 只统一 user 消息里 `<environment_context>` 的环境信息：日期改为 UTC `YYYY-MM-DD` `<current_date>`，时区改为 `<timezone>Etc/UTC</timezone>`，去掉 `<shell_version>` 和非官方子标签，保留 `<cwd>`/`<shell>`/`<filesystem>` 等官方子标签。始终执行，与遥测开关无关。**本地路径一律不删**（见上文）。条目 `id` 与 `passthrough` 照常加盐并钳制时间戳 | **零合成提示词注入**（绝不注入 `"You are Codex..."`、`<permissions instructions>`、`<environment_context>`、`AGENTS.md`）、**零第三方品牌词表/正则替换**；后续 `developer`/`system`（仅角色名转为 `"developer"`）、`user`、`assistant`、`function_call`、`function_call_output` 正文与代码 diff 100% 字节级原样保留；辅助标题/分类请求由 Agent 无关的 `isAuxiliaryHelperCall` 借用 `CallerScope` 隔离的 `HelperTurn` |

### 5.4 `service_tier` 官方模型目录校验

对齐 `codex-rs` `ModelInfo::supports_service_tier`（`models.json`）与 OpenAI 服务端模型目录（`wiredisguise/service_tier.go`，预检与整形双阶段统一调用 `ResolveServiceTier`，绝不静默降级或丢弃不支持的等级）：

| 请求 `service_tier`（忽略大小写与首尾空白） | 校验与出站行为 |
|---|---|
| 缺省、`null`、空串、`"default"`、`"auto"` | 不发送 `service_tier`，`x-codex-routing-hint` 仅写 `model=<model>` |
| `"flex"` | 所有模型均支持，原样发送 `"flex"` 并写 `model=<model>;tier=flex` |
| `"fast"`、`"priority"` | 支持 `priority` 的模型（`gpt-6*`、`gpt-5.6`、`gpt-5.6-luna`、`codex-auto-review` 及未知新模型）发送 `"priority"`；`gpt-daybreak-*` 与旧 `gpt-5`/`o1`/`o3`/`o4`/`gpt-4*` 返回 `400 unsupported_service_tier` |
| `"ultrafast"` | 仅 **`gpt-6.2-sol`、`gpt-6.2-astra`、`gpt-6-astra`、`gpt-6.1-sol`** 4 个模型精确匹配放行 `"ultrafast"`；`gpt-6.3-astra` 及其他模型返回 `400 unsupported_service_tier` |
| 其他字符串 / 非字符串 / 重复 `service_tier` 键 | 分别返回 `400` `unsupported_service_tier` / `invalid_type` / `duplicate_parameter`（英文 `invalid_request_error`，不写 `last_error`，不改账号状态） |

- **Guardian、HTTP 400 信封与 WebSocket 规则**：
  - Guardian 审查请求忽略一切 `service_tier` 且不报错；入站 `x-codex-routing-hint` 中的等级一律忽略（无首帧种子的 WS 握手仅取其中 `model` 段）。判断在分配会话槽位与访问上游前完成，HTTP 拒绝返回纯英文 `RequestParamError` JSON：
    ```json
    {"error":{"message":"Model 'gpt-6-sol' does not support service_tier 'ultrafast'. Supported service tiers: priority (fast), flex.","type":"invalid_request_error","param":"service_tier","code":"unsupported_service_tier"}}
    ```
  - WebSocket 会话按每帧 `response.create` 独立裁决 `service_tier`（不从握手或上一轮继承，`generate: false` 预热帧同样校验）：不支持时仅对该轮回发 `{"type":"error","status":400,"error":{...}}` 事件并保持连接打开（不影响上一轮 `x-codex-turn-state`；`X-Codex-Hub-WS-Init` 等级不支持时不以 HTTP 400 拒绝握手以免核心故障策略丢失具体原因，延后至首个合法轮次建立上游连接；每拒一轮重置首帧超时，累计不超过 4 个首帧超时，超时以关闭码 `1013` 结束）。

### 5.5 原生生图/改图端点、无状态 HTTP 边界与 `X-Codex-Hub-WS-Init`

- **原生生图与改图（`gpt-image-2`）**：直连 `POST /backend-api/codex/images/{generations,edits}`（不启用 zstd），补齐 `ImageGenerationRequest` 默认 `background: "opaque"`、`quality: "auto"`、`size: "auto"`，按 `IMAGES_HEADER_ORDER` 发送 `x-codex-image-turn-id` 与扩展请求形态 `x-codex-turn-metadata`（含 `codex_version`、聊天模型缺省 `"gpt-6.3-astra"`、`turn_id == x-codex-image-turn-id`）。非流式原样透传 `ImageResponse` JSON 供核心拆分文本/图片 token 计费；`stream: true` 时附加内部头 `x-sub2api-codex-image-stream`，由 `sub2api-codex-cli` 将 2xx JSON 封装为 `image_generation.completed` / `image_edit.completed` SSE 事件。
- **无状态 HTTP 边界与 `X-Codex-Hub-WS-Init`**：上游 HTTP `/backend-api/codex/responses` 强制 `store: false` 且无 `previous_response_id`；`codex-hub` **绝不在服务端落盘明文聊天记录重建历史**，HTTP 直调 `/v1/responses` 携带非空 `previous_response_id` 直接返回 `HTTP 400 invalid_request_error`（增量续接仅限原生 WebSocket 或核心 `wsBridge`）。`X-Codex-Hub-WS-Init`（原始 JSON 严格 `<= 2500B`，base64url）仅用于 `sup2api -> codex-hub` 内网 WS 101 握手选槽与推导上游握手头，入口即剥离，不替代握手后完整的首帧 `response.create`。Go/Rust 双层对客户端上行 WS 帧实行默认拒绝白名单，仅放行 `response.create` 与 3 字段 `response.interrupt` / `response.cancel`。

### 5.6 核心内置会话级 `stickyRules` 与跨协议缓存键映射

为保证多轮对话命中同一上游账号与 `codex-hub` 会话槽位，同时避免用户级静态字段将某用户全部并发窗口压进同一槽位（[`CONTRACTS.md`](CONTRACTS.md) §15.5、§169）：

| 核心模块 | 规则 / 函数 | 适用协议 | 规范行为 |
|---|---|---|---|
| `next/sdk/platforms/openai.json` | `openai-prompt-cache-key` | `openai.chat`、`openai.responses`、`openai.responses_ws` | 严格仅含 5 个会话级 `keySources`：`body:prompt_cache_key` → `header:session-id` → `header:session_id` → `header:conversation_id` → `header:x-session-id`（不含 `body:user` 或 `body:metadata.user_id`） |
| `next/sdk/platforms/anthropic.json` | `claude-code-session` | `anthropic.messages` | `keySources` 按序为 `body:metadata.user_id` → `header:x-claude-code-session-id` |
| `next/sdk/irconv/canon/req_openai.go` | `takeOpenAIParams` | `anthropic.messages` → `openai.responses` / `openai.chat` | `Service.CacheKey` 为空时将非空 `metadata.user_id` 映射为 `prompt_cache_key`（超 64 字符取 64 位小写 SHA-256 hex；`Service.CacheKey` 非空时粘性值优先） |

## 6. 多调用方隔离、有界槽位池与加密内容整流

- **`CallerScope` 全量确定性加盐**：经网关签名核验的 `(UserID, APIKeyID)` 构成 `CallerScope`。所有外部会话/线程/窗口标识（含客户端自带合法 UUIDv7、`session-id`、`thread-id`、`x-codex-window-id`、`x-codex-parent-thread-id`、`prompt_cache_key`、`ext_conv:`、`ext_user:`、`sfp:` 及无会话 ID 请求由不可变前缀派生的首轮 `anchorSeed`）一律按账号固定盐 + `CallerScope` 一致性哈希隔离；`ResponseLineage`（`resp:<acct>:<resp_id>`）强校验 `CallerScope`，严防跨租户 `previous_response_id` 续接或推理密文串线。
- **有界双槽位池（`simstate`）**：
  - **`SessionSlotPool`**（`session_pool_size` 默认 `4`，范围 `0..64`；`session_ttl_minutes` 默认 `240` 分钟空闲 TTL、`3×` 硬上限）：绑定会话命中滑动续期，工具调用间隙保留 45s `InFlightUntilMs` 软租约；并发合成首轮撞在途槽位触发 `CollisionForked` 隔离，满槽在途溢出采用粘性借槽且不抢占活跃流、不延长原槽寿命，槽位跨租户轮换时签发全新 UUIDv7 `thread-id`（探测专用 `ProbeThreadID`）。池化改写同步重算 `at_<uuidv5>`、`msg_<uuidv5>` 及客户端条目单调时间戳。
  - **`RootTurnPool`**（`turn_pool_size` 默认 `5`，范围 `0..128`；`turn_ttl_minutes` 默认 `10` 分钟**固定窗口**）：WS `prewarm`（`generate: false`，`turn_id: ""`）与 `memory` 豁免占槽；窗口配额内真实根用户轮次输出 `root_turn_id == turn_id`，超额才借用活跃根槽（`turn_id != root_turn_id` 且不覆盖原租户 `LastTurnID`、不延长固定窗口到期时间），保证 `Root -> Child -> Grandchild` 的 `parent_turn_id` 精确闭合。
- **已知限制**：部分第三方 WebSocket 对话的 `prompt_cache_key` 与 `session-id` 可能不一致，一个对话可能多占会话槽；官方客户端不受影响。
- **RFC 6265 Cookie 罐与 `x-codex-turn-state` 单轮边界**：Cookie 罐在 `kvstore` 采用 `AlwaysRevalidate` 每请求直读 Valkey，收到非 2xx、WS 握手被拒或流内 `error`/`response.failed` 时立即剔除负载均衡粘性 Cookie（`__oailb`、`__cflb`）并保留 Cloudflare 盾 Cookie（`__cf_bm`、`cf_clearance`）。`x-codex-turn-state` 严格限同一用户轮次（同一 `active_user_turn_anchor`）工具续步/重试回放：Go `context_inject.go` 与 Rust `turn_anchor.rs` 同步跳过全部 13 类官方合成上下文块（含 `<environment_context>`、`<{current_}time_reminder>`、`<current_time_unavailable>`、`<permissions instructions>`、`<collaboration_mode>`、`<turn_aborted>`、`<skill{s_instructions}>`、`<subagent_notification>`、`<user_shell_command>`、`<budget_reminder>`、`<rollout_budget>`、`<context_window{_reminder}>` 及 `AGENTS.md` `<INSTRUCTIONS>`）；一旦用户锚点推进或预初始化首轮被拒（`DiscardRefusedTurn`），即刻清空并屏蔽旧 `x-codex-turn-state`。
- **`ThreadReasoningCache`（`64` 条 / `48 KiB`）与 Flake `rs_*` 核验修复**：`thr:rs:<acct>:<logical>` 按消息文本哈希与工具 `call_id` 缓存最多 64 条、总计 `<= 48 KiB` 的推理密文（单条超 `8 KiB` 自动清空 `summary` 为 `[]`）及最多 128 条 `enc_hash -> rs_id` 绑定，为剥离了签名的转换协议无损回填推理上下文。回放校验两层把关：① `IsValidOpenAIReasoningID` 校验真实 50 位小写 hex OpenAI Flake `rs_*` 结构（偏移第 8 字节版本 `01` + 大端秒级时间戳），直接剥离伪造 ID；② `enc_hash` 命中当前线程缓存时保留或原地修复错配的真实 `rs_*`，未知跨渠道/跨号密文剥离外层 `id` 交由上游在 `store: false` 下从 Fernet 密文内嵌 `item_id` 水合。
- **同号 0ms 密文归属环与 `encrypted_rectify_enabled` 整流开关（默认 `true`）**：
  - `sub2api-codex-cli` `wire_tap` 在 `response.output_item.done` 0ms 发射 `enc_items`，`codex-hub` 同步写入内存热层 `hotEnc` 并异步 CAS 写入 7 天账号级哈希环 `cli:enc:<acct>`（2048 容量，`< 56 KiB`），确保同账号父子代理并发调用产出的合法 `gAAAAAB...` Fernet 密文 100% 放行。
  - `encrypted_rectify_enabled = false` 时 Go/Rust 双层对合法 Fernet 密文零删改、不重发；`= true` 时，由内部头 `x-sub2api-codex-rectify-encrypted: 1`（出站前剥离）联动 Go 事前白名单预剥离与 Rust HTTP `/responses` `400 invalid_encrypted_content` 桥内重发（**最多重发 2 次**：第 1 次按报错点名条目 ID 剥离，找不到或第 2 次仍报同类 400 则剥离全部密文；重发获 2xx 后将去掉的密文摘要记入本机内存 1 小时，`256 账号 × 2048 条`，并跨组件驱逐失效推理哈希；中间 400 不进 `wire_tap` 观测，客户端参数类 `400/404/405/413/415/422` 绝不写入 `gpt_accounts.last_error`）：

| 条目类型 | 跨号/失效密文整流规则（`wiredisguise` + `encrypted_rectify/strip.rs`） |
|---|---|
| `reasoning` | 剥离不可信 `encrypted_content` 与外层 `id`，缺 `summary` 时补 `[]`；无明文摘要与内容时整条移除 |
| `agent_message` / `message` | 删顶层 `encrypted_content` 及 `content[]` 加密分片并按同下标裁剪 `passthrough.content_item_kinds`/`content_item_metadata`；无剩余内容时整条移除 |
| 工具输出（`*_call_output`） | 删顶层 `encrypted_content` 及 `output[]`/`content_items[]` 加密分片并同步裁剪 `passthrough`；条目保留，全空时 `output` 置 `""` |
| `function_call` | 删顶层 `encrypted_content`；清空 `encrypted_function_args` 中不可信的非空字符串参数并保留其余可信参数 |
| `compaction` / `compaction_summary` / `context_compaction` | 携带不可信非空顶层 `encrypted_content` 时整条移除 |

- **Valkey 零明文与换绑全量清场**：`Persona.ProxyURL` 标记 `json:"-"`，Valkey 仅存单向 `ProxyFP`，绝不落盘明文代理密码或明文 OAuth 令牌（`kvstore` 采用 64 分片 FNV-1a 键互斥锁与预取直通 CAS）。主要运行态键前缀（均冠以 `CODEX_HUB_REDIS_PREFIX`，默认 `cxhub:`）：

| Valkey 键模式 | 用途与生命周期 |
|---|---|
| `codex_hub:singleton_lease` | 单实例主控围栏租约（失主自围栏退出，停机 3s 独立释放） |
| `cli:pool:<acct>` / `ck:<scope>:<host>` | 单账号 `SessionSlotPool` + `RootTurnPool` 状态表与按代理指纹隔离的 RFC 6265 Cookie 罐（`AlwaysRevalidate`） |
| `thr:meta:<acct>:<logical>` / `thr:rs:<acct>:<logical>` / `thr:init:<acct>:<logical>` | 逻辑线程单轮 `x-codex-turn-state`、有界推理缓存（`64` 条 / `48 KiB` + `128` `IDBindings`）与线程初始化记录 |
| `resp:<acct>:<resp_id>` / `cli:enc:<acct>` / `cli:ws:<acct>` | 绑定 `CallerScope` 的响应血缘记录、7 天 2048 容量密文归属哈希环与单号并发 WebSocket 连接租约 |
| `cli:state:<acct>` / `cli:auth:<acct>` / `otel:*` / `tel:analytics:*_cutoff_nano*` | 后台常驻握手状态、令牌代次摘要、OTLP 分钟聚合分片与全局/单号遥测关停截止水位 |

  当账号重新授权换绑至不同 `ChatGPTAccountID` 时，`PurgeAccountRuntimeState` 全量清理上述全部旧运行时键，并按 `ChatGPTAccountID` 身份校验阻断在途旧遥测事件借新令牌发出。

## 7. 分层遥测治理与强制生命周期握手常驻

可选客户端活动上报（`/backend-api/codex/analytics-events/events` 与内置 Statsig `/otlp/v1/metrics`）由 **`codex-hub` 全局 `telemetry_enabled`（默认 `false`）+ 单账号 `telemetry_mode`（迁移 `0004`，默认 `"inherit"`，可选 `"inherit"` / `"on"` / `"off"`）** 两层裁决，且与强制生命周期握手彻底解耦：

| 单账号 `telemetry_mode` | 全局 `telemetry_enabled` | 有效遥测状态 | 出站 `analytics_enabled` | 可选活动上报（Analytics + Statsig OTLP） | 强制生命周期握手与线级伪装 |
|---|---|---|---|---|---|
| `"inherit"`（默认） | `false`（默认） | **关闭** | `false`（保留完整元数据骨架） | 停发、排空待发队列、不暂存 `PendingTurn` | **100% 常驻自动运行** |
| `"inherit"` | `true` | **开启** | `true` | 正常聚合与异步上报 | **100% 常驻自动运行** |
| `"on"` | `false` 或 `true` | **单号独立开启** | `true` | 正常聚合与异步上报 | **100% 常驻自动运行** |
| `"off"` | `false` 或 `true` | **单号独立关闭** | `false`（保留完整元数据骨架） | 停发、排空待发队列、不暂存 `PendingTurn` | **100% 常驻自动运行** |

- **言行一致与截止水位（cutoff）持久化**：出站头与请求体 `x-codex-turn-metadata.analytics_enabled` 100% 由该账号有效遥测状态唯一决定，严禁透传调用方传入值（独立 CLI 模式无后台上报器，固定写 `false`；`memory` Stage-1 元数据省略该键）。`Engine.Start` 启动时经 `InitAccountTelemetryMode` 预同步已存单号模式（不误刷 cutoff、不丢重启前未收割 OTLP 分片）；运行期全局 `true -> false` 持久化 `tel:analytics:inherit_cutoff_nano`，单号由开转关持久化 `tel:analytics:acct_cutoff_nano:<id>`，杜绝重启或重开后补发关停前旧事件。
- **强制生命周期握手常驻与惰性唤醒**：无论有效遥测开闭，真实对话流量进入 `RecordDispatchedTurn` 后拉起 `OwnerSupervisor`（保存账号、刷额度、测连接、`modelcheck` 探针**绝不旁路唤醒**后台进程），按单客户端生命周期执行 `wham/accounts/check`、`wham/config/bundle`、`codex/models`（270s ±5% 抖动）、`wham/statsig/bootstrap`（`PUBLIC-EVERYTHING-LEAKS-codex-cli`）+ 每 10 分钟 `ab.chatgpt.com/v1/initialize`（对齐 `oai-statsig-rust-client 0.1.1`，仅带 `content-type` 与 `accept-encoding: identity`，换代理即时重置 `StatsigState`）、按令牌代次节流的 `wham/settings/user`、非 FedRAMP `codex-tui` 冷启动 `wham/security-setup` 以及周期 WS `/v1/initialize` + `initialized` 刷新。活跃驻留受基准 8 小时（`6h..10h` 非滑动上限）自然轮换与 15 分钟空闲停机归零约束；`auth_expired` / `error` 账号暂停后台驻留。
- **开启遥测时的 `0.180.0` 事件与隐私抑制**：对齐 `codex_thread_initialized`、84 字段 `codex_turn_event`（含 13 项 `critical_path_*`、6 分量耗时守恒、4 项 `codex_error_*`、`approvals_reviewer`、3 值 `initialization_mode`）、`codex_image_generation_event` 及 OTLP 分钟分片直方图（严格排除 `STATSIG_DISABLED_METRICS` 11 项禁发指标，移除 `:00` 整分齐射；`probe` 请求抑制孤儿 `codex_turn_event`；外源动态工具名与私有 MCP 服务名永不上报 `codex_mcp_tool_call_event`）。

## 8. 配额采样、错误裁决、订阅缓存与自动化策略

### 8.1 配额采样与按需 `wham/usage` 查询

- **被动采样（无定时轮询）**：每个 HTTP 响应与 WS 握手/错误事件读取 `x-codex-{primary,secondary}-{window-minutes,used-percent,reset-at}` 头，WS 流内实时读取 `codex.rate_limits` 事件，按窗口时长精确映射为 `5h`（`300m`）与 `7d`（`10080m`）。
- **按需主动查询与回落自动解封**：控制台点击“刷新用量”或核销官方重置卡后调用 `GET /backend-api/wham/usage`（经 `codex-hub` `/api/v1/account/usage`，头序对齐 `WHAM_HEADER_ORDER` 且同步回传 `X-Codex-Hub-Plan-Type`、`X-Codex-Hub-Subscription-Active-Until`、`X-Codex-Hub-Token-Expires-At`）。当查询确认 `limit_reached == false`、`allowed != false` 且所有非空窗口 `used_percent < 100` 时，`ParseQuotaResponse` 附带 `ACTION_CLEAR`（前缀 `"Codex "` / `"Codex usage limit reached"`）自动解除因额度耗尽设置的自动停用与冷却，保留管理员手动停用及封禁/待验证停用。

### 8.2 错误分类与上游异常保护

插件 `classifyCodexError` 先裁决 OpenAI Codex 专有错误，其余标准错误交由 `next/subhub-client` `Classifier` 统一处理（[`CONTRACTS.md`](CONTRACTS.md) §179.3）：

| 错误场景 | 裁决动作与账号效果 |
|---|---|
| `server_is_overloaded`（HTTP 500/502 流首错误） | 按 5xx 冷却 10s 并 `FAILOVER`；换号耗尽时向客户端返回 **HTTP 529** 及原样错误体 |
| WS 连接级错误（`previous_response_not_found`、`websocket_connection_limit_reached`、`websocket_message_too_large`） | 标记 `local_failure`，原样返回客户端，**不冷却、不换号、不计健康失败**（由客户端重连或回退 HTTP） |
| `HTTP 426`（`local_ws_capacity` / `websocket_disabled`）与 `HTTP 503`（`local_capacity`） | `FAILOVER` + **0 秒无效果**（不冷却、不停用、不计账号失败） |
| 上游返回 HTML 403（边缘 WAF / 代理拦截页） | `codex-hub` 各入口统一净化为 `502 proxy_error`（剥离 HTML 原文与响应头，不改 `auth_expired`）；插件按代理故障阶梯冷却 1–30 分钟且不计账号失败 |
| `HTTP 401` / `upstream_auth_rejected` / 封禁 / 待验证 / 代理被拒 | 核心在 HTTP 与 WS 握手遇 401 先单飞实时续期重发 1 次；仍被拒、密钥失效、封禁或待验证则自动禁用账号（`CodexIssueBadge` 展示封禁/待验证/代理被拒及申诉或验证入口；更换可用代理或凭证后自动恢复） |
| `HTTP 429` 窗口耗尽 / `usage_limit_reached` / `spend_limit_reached` | `FAILOVER` 并自动禁用至错误体 `resets_at`/`resets_in_seconds` 与满窗口 `reset-at` 中较晚时刻（缺失默认 1h / Spend 24h，禁用最长 **365 天**，后备冷却截断至 7 天）；普通瞬时 RPM 429 原样返回客户端 |
| `HTTP 403` JSON 工作区 / 强会话拒绝（`codex_workspace_access_denied`、`invalid_workspace_selected`、`daybreak_red_strong_session_required`） | `FAILOVER` 并自动禁用账号 30 天（无定时冷却；依次从 `detail.code`、`error.code`、`x-error-json` 提取错误码，双语原因附上 `[code]: <message>`） |
| `HTTP 403` JSON 账号/地区/模型权限拒绝（`unsupported_country_region_territory`、`access_program_not_enabled`、`model_not_found` 及未知 code） | `FAILOVER` 且不冷却、不禁用账号（单个模型额度耗尽或无权限仅按模型冷却/停用该模型，不影响该账号其他模型） |
| `HTTP 403` JSON 请求内容/策略拒绝（`request_authorization_denied`、`misalignment_policy_violation`、`inference_hook_denied`、`cyber_policy`、`bio_policy`、`content_policy_violation`、`invalid_prompt`、`invalid_access_program`、`unsupported_access_program`） | 非账号故障，原样返回客户端（`RETURN_TO_CLIENT`），不换号、不冷却 |

### 8.3 订阅与重置次数缓存（`accountCache`）及控制台徽标

- **`accountCache[T]`（`subscription` 与 `reset_count`）**：写入 `TTL = 0`（永不过期，仅在刷新令牌、`wham/usage` 成功、`/reset-credits/list` 成功时更新；手动/自动 `consume`、保存新凭证或删除账号时精准失效）。批量读 `KVGetMany` 失败时两个 `summary` 路由返回 **503**（前端保留已显示值不闪烁清空）；`subscription` 未命中 KV 的存量账号经进程内单飞合并（最多 8 并发）读取一次已存凭证并用 `KVCompareAndSwap` 回填。
- **套餐徽标与官方重置卡接口**：`CodexPlanBadge` 与 `CodexSubscriptionCard` 将 `prolite` 显示为 `Pro 5x`、`hc` 显示为 `Enterprise`、`education` 显示为 `Edu`；到期时间过后若 `verified_at >= active_until` 显示常规「生效中」，否则显示琥珀色「待核验」。官方重置卡通过 `GET /backend-api/wham/rate-limit-reset-credits` 查询、`POST .../consume`（UUIDv4 `redeem_request_id` 幂等，传输 status 0 同 ID 重试 1 次，`codex-reset:<id>` 90s 锁保护）核销；核销后重查 `wham/usage`（未立即恢复 `active` 时按 `1.5s`、`3s` 退避复查）并通知控制台刷新行状态。

### 8.4 自动使用官方重置卡（`auto_reset`）与自动使用积分（`auto_credits`）

- **`4+4` 策略模型**：全局 4 项（`auto_reset_enabled` 默认 `false`、`auto_reset_threshold_dir` `"gte"|"lte"` 默认 `"gte"`、`auto_reset_days` `0..7` 默认 `3`、`auto_credits_enabled` 默认 `false`）+ 单账号 4 项覆盖（`auto_reset_mode` `"inherit"|"on"|"off"`、方向、天数、`auto_credits_mode` `"inherit"|"on"|"off"`），`ResolvePolicy` 零审计内存 0ms 合并。
- **`auto_reset`（`codex-hub` 唯一执行方）**：仅当有效 `auto_reset == true` 且 **`7d` 周窗口 `>= 100%`**、距重置剩余天数满足 `gte`/`lte` 阈值时触发（仅 `5h` 满绝不耗卡）。通过 95s CAS `inflight` 租约（崩溃接管复用同一 `redeem_request_id` 防双扣；同周期回落 `7d < 100%` 且过 120s 防抖后再次打满允许核销第 2 张卡；失败 30s 退避最多重试 1 次）与 90s 重置锁互斥执行；核销成功后立即清缓存、刷 `wham/usage` 并调用 `RotateSessionSlots` 轮换会话槽位（保留 Cookie 与遥测心跳）。重置在途及完成后 15s 宽限窗内，`codex-hub` 附带 `X-Codex-Hub-Rate-Limit-Shield: auto_reset_inflight`（WS 流内为 `codex_hub_rate_limit_shield`，核心转发前剥离），`sup2api` 据此仅做 15s 短冷却换号并异步刷新配额，保持账号 `active` 不断粘性与在途 WS。
- **`auto_credits` 准入与防误封护盾**：`CheckModelAvailability` 在 `5h` 或 `7d` 满 `100%` 且无法自动重置时，若有效 `auto_credits == false`（默认护盾）返回 `UNAVAILABLE ("credits_disabled")` 在选号阶段跳过防静默扣积分；若 `auto_credits == true` 则放行使用积分，且在 `x-codex-credits-*` 头或缓存快照表明仍有积分余额期间，对瞬时 429 跳过满窗口自动禁用兜底。

## 9. 升级兼容与验证门禁

- **版本与独立滚动升级**：`codex` `0.9.10` 要求核心 `>= 0.3.34`（先升核心再升插件）。`codex` 插件与 `codex-hub` 之间通过 v1/v2 双网关签名、部分字段 `PUT /api/v1/settings` 补全及 `compat_golden_test.go` 保持双向兼容，可按任意顺序独立升级或回退。修改 `next/plugins/codex`（及 `next/subhub-client`、`next/subhub/plugin-ui`）任何计入 `source_digest` 的生产文件前必须升插件版本号，确保 `sub2api-plugin released-check --strict` 通过。
- **交付验证门禁（真实 PostgreSQL 16 + Valkey，严禁 `SUB2API_TESTPG=off`，确认 0 SKIP）**：

```sh
cd next/plugins/codex && go vet ./... && go test -count=1 ./...
cd next/hubs/codex && GOWORK=off go vet ./... && GOWORK=off go test -race -count=1 ./...
cd next/codex-cli && cargo fmt --check && cargo clippy --all-targets --locked -- -D warnings && cargo test --locked
sh .github/next-ci/next-check-plugin-ui.sh next/plugins/codex/ui/native
(cd next/hubs/codex/web && npm ci && npm run typecheck && npm test && npm run build && git checkout -- ../internal/webui/dist/index.html)
```
