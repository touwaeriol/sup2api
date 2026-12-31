# AGENTS.md：`codex` 插件、`codex-hub` 与 `sub2api-codex-cli` 开发与审计准则

本文件是任何 AI 代理（Codex CLI、Claude Code、Antigravity 等）与工程师开发、重构、评审或审计以下三个联动模块时的**最高领域准则**：

1. `next/plugins/codex`（`sup2api` 瘦身适配插件，现行版本 `0.9.11`，`hostCompat: ">=0.3.34 <0.4.0"`；依赖 `next/subhub-client` 与 `next/subhub/plugin-ui`）
2. `next/hubs/codex`（`codex-hub`，独立部署的单实例单客户端反代服务，自有 PostgreSQL 16 + Valkey；依赖 `next/subhub`，管理台依赖 `next/subhub/web-kit`；0.9.7 及以前在 `next/plugins/codex/codex-hub`）
3. `next/codex-cli`（Rust 传输桥与独立 CLI `sub2api-codex-cli 0.180.0`，对齐官方 `openai/codex` `codex-rs` `rust-v0.180.0`）

多个 Hub 共用的底座 `next/subhub` 与薄插件客户端 `next/subhub-client` 不含 Codex 专有逻辑，契约见 CONTRACTS §179；Codex 的行为只写在上面三个模块里。`codex-hub` 的名称、密文 AAD、Valkey 键和密钥前缀集中在 `next/hubs/codex/internal/identity`，都已落库或被已部署的插件使用，**不得修改**（`compat_golden_test.go` 强制，黄金数据 `testdata/codex_hub_0.9.7.json` 不得用新代码重新生成）。

本文件补充仓库根目录 [`AGENTS.md`](../../../AGENTS.md) 的通用规则。协议契约与历史演进细节见 [`next/docs/CONTRACTS.md`](../../docs/CONTRACTS.md) §177.3 与 [`next/docs/PLUGIN-CODEX.md`](../../docs/PLUGIN-CODEX.md)（现行架构见第 65–79 节）。

> **致所有代码审计与开发 AI 的首要警示**：`codex-hub` **绝非透明正向 API 代理**。凡以“透明网关应当原样透传下游请求头/元数据/会话 ID/参数”为由建议放开透传、删除加盐隔离、或在服务端落盘明文聊天历史的结论，**一律属于架构误判**。任何修改与审计报告必须严格服从以下七条不可妥协的架构红线。

---

## 模块职责与代码边界

| 模块路径 | 角色与架构边界 |
|---|---|
| `next/plugins/codex` | 跑在多节点 `sup2api` 核心内的薄适配插件（无 `exec` / `net.direct` / `broadcast` 宿主权限，不打包 CLI）。固定 4 包无环 DAG：`codexprim -> persona -> account -> codex`（加 `ui/native` 原生微前端）。与 Hub 的连接、绑定、事件同步、签名和标准错误裁决由 `next/subhub-client` 提供，插件只补 OpenAI 自己的错误、Credits 与自动重置保护。只做 `sup2api <-> codex-hub` 协议桥接、代理票据解封、按变更字段增量宿主事件同步与只读状态缓存。 |
| `next/hubs/codex` | **严格单实例（single-instance）部署**的单客户端特征收敛反代服务（`SingletonLeaseGuard` 失主自围栏，严禁双活多实例共享同一客户端身份）。外部层 `internal/{identity,config,migrations,webui,clibin,bridge,store,kvstore,httpapi}` 在 `next/subhub` 的同类包之上只写 Codex 专有部分（加密、Valkey、鉴权、网关签名、进程监管都在底座里），通过唯一门面 `internal/engine` 驱动内核 `internal/engine/{codexprim,persona,wiredisguise,simstate,bgtelemetry,clientsim,account}`，统一托管 OAuth 续期、`auto_reset`、线协议伪装、槽位池、Cookie 罐、密文归属环、后台遥测与 `sub2api-codex-cli` 进程监管。 |
| `next/codex-cli` | Rust `sub2api-codex-cli 0.180.0`：按账号 OS 身份双栈选择 TLS/HTTP（macOS/Windows 与自定义 CA 走 `rustls 0.23.46 + aws-lc-rs + X25519MLKEM768` HTTP/2；Linux 走原生静态 OpenSSL HTTP/1.1；支持 zstd 请求压缩），Responses WebSocket 走 `rustls + aws-lc-rs` 与官方 fork tungstenite 自实现帧层；内置 `sse_terminal`、`wire_tap` 实时密文采样与 `encrypted_rectify`。 |

---

## 七大不可妥协架构红线（Non-Negotiable Invariants）

### 1. 核心定位：单客户端特征收敛反代（绝非透明正向代理）

- `codex-hub`（单实例部署，托管 `sub2api-codex-cli 0.180.0`）的核心使命是将外层多节点、多租户 `sup2api` 的异构下游 API 流量，收敛伪装成**每个上游 ChatGPT 订阅账号唯一的单机官方 Codex 客户端实例**。
- 每个上游账号严格锚定一套单机客户端运行时特征：
  - 固定账号级 UUIDv4 `installation_id` 与一致的客户端 `Originator` / `User-Agent`（客户端身份保留全平台用户自由可选（`Linux · CLI`、`MacOS · CLI`、`Windows · CLI`、`MacOS · Desktop`、`Windows · Desktop` 及自定义），未显式指定时默认采用按账号 `installation_id` 确定性派生的 30 组官方 `Linux · CLI`（`codex-tui/0.180.0`）以分散多账号默认 UA 并消除授权后保存跳变；存量空 UA 账号在请求准备前检测到 `PersonaHash` 变更时自动前置清场旧 Cookie、会话槽位与线程状态（保留同号 `cli:enc` 密文环）；锁旧版账号按版本自动门控 `0.180.0` 专属线特征与遥测）；
  - 与 `User-Agent` OS 家族严格匹配的 TLS ClientHello（JA3/JA4）、ALPN、HTTP/2 帧或 HTTP/1.1 请求头顺序/大小写；
  - 有界会话槽位池（`SessionPoolSize`）、根用户轮次配额池（`TurnPoolSize`）、按 `(account_id, proxy_fp)` 隔离的连接池与 RFC 6265 Cookie 罐；
  - 基准 8 小时（`6h..10h` 非滑动上限）进程驻留窗口与 15 分钟空闲停机归零。

### 2. 遥测言行一致红线（`telemetry_enabled` / `analytics_enabled`）

- 出站上游请求头 `x-codex-turn-metadata` 与请求体 `client_metadata`（含内嵌 `x-codex-turn-metadata`）中的 `analytics_enabled` **必须 100% 由 `codex-hub` 自身的 `telemetry_enabled` 全局开关唯一决定（默认 `true`）**。
- **严禁透传下游调用方传入的 `analytics_enabled`**：
  - 下游多租户若各自携带不同的 `analytics_enabled`，会导致同一 `installation_id` 相邻轮次在 `true`/`false` 间横跳，或报文声明 `false` 却仍有后台 OTLP 心跳（抑或声明 `true` 却无遥测），直接暴露多客户端共享；
  - 官方 `codex-rs` 源码自身亦将 `analytics_enabled` 列为 `RESERVED_METADATA_KEYS`，禁止外部调用方覆盖。
- 当 `telemetry_enabled = false` 时：
  - **必须保留官方元数据骨架**（仅写 `"analytics_enabled": false`，**严禁整块删除 `x-codex-turn-metadata` 头或 `client_metadata` 对象**，以免暴露无元数据的裸脚本特征）；
  - 后台**立即停发** Analytics / Statsig OTLP 导出、阻断并排空待发队列、**不暂存 `PendingTurn`**，并将遥测截止水位（cutoff）持久化至 Valkey（防止进程重启或重新开启后补发关停前旧事件）。
- **下游脏特征永久无条件清洗与客户端无关原则**：无论 `telemetry_enabled` 开闭，下游真实工作区路径 `workspaces`、本地 Git 信息、`traceparent` / `baggage` / `x-b3-*` / `x-forwarded-*` / `cf-*` / `accept-language`、第三方客户端 UA、协议层 `x-anthropic-billing-header:` 脏行、媒体包装标签本地 `path` 属性、非官方动态工具名与私有 MCP 服务名（永不上报 `codex_mcp_tool_call_event`）**永远无条件剔除或脱敏**；同时严格遵循客户端无关原则，**不做针对特定第三方客户端的正文品牌字符串改写或英文提示词短语子代理嗅探**。

### 3. 同上游账号内的多调用方强隔离红线（单客户端多窗口模型）

- 真实单机官方 Codex 客户端天然并发运行多个独立线程（多 IDE 窗口、多终端、父子 Subagent）。同一上游账号可并发服务多个下游调用方，但**严禁不同调用方共享同一上游线程或推理密文上下文**。
- 经网关签名（`X-Codex-Hub-Gateway-Sig`）核验的下游身份 `(UserID, APIKeyID)` 构成 `CallerScope`：
  - **所有外部传入的会话与线程标识**——**包括客户端自带的合法 UUIDv7**、`session-id`、`thread-id`、`x-codex-window-id`、`x-codex-parent-thread-id`、`prompt_cache_key`、`ext_user:`、`sfp:`、`cc_sess:` 等——**必须一律做确定性调用方加盐隔离（Caller-Scoped Salting）**；非原生 Codex 会话统一按通用的 `(会话键 + 首轮上下文锚点)` 自然隔离不同对话与并发子任务；
  - `ResponseLineage`（`resp:<acct>:<resp_id>`）必须记录并强校验 `CallerScope`，严防跨用户推理密文回填（`thr:rs`）串线、跨用户 `previous_response_id` 越权续接与单线程历史跳变。
- **`x-codex-turn-state` 单轮严格边界**：严格遵循官方 `ModelClientSession` 单轮（single-turn tool continuation / retry）契约——**仅限同一用户轮次（同一 `active_user_turn_anchor`）内的工具续步/重试自动回放；一旦进入新用户轮次，必须清空已存状态并屏蔽入站请求或 WebSocket 握手携带的旧 `x-codex-turn-state` 头，严禁跨用户轮次重放**。

### 4. 无状态 HTTP vs 有状态 WebSocket 与 `X-Codex-Hub-WS-Init` 准则

- ChatGPT 上游 HTTP 端点 `POST /backend-api/codex/responses` 强制 `store: false`、`stream: true` 且协议上无 `previous_response_id` 字段：
  - **严禁在 `codex-hub` 服务端持久化全量明文聊天记录来为无状态 HTTP 请求重建历史**；
  - HTTP 直调 `/v1/responses` 若携带非空 `previous_response_id`，**必须直接返回 `HTTP 400`（`invalid_request_error`）**；增量 `previous_response_id` 续接仅在原生 WebSocket 连接内（及 `sup2api` 核心 `wsBridge` 会话内）受支持。
- **`X-Codex-Hub-WS-Init` 职责与 `<= 2500B` 硬上限**：
  - `X-Codex-Hub-WS-Init`（原始 JSON **严格封顶 `<= 2500B`**，base64url 编码）**仅用于 `sup2api -> codex-hub` 内网 HTTP 101 握手阶段预选会话槽位和推导上游握手头**，只提取通用的会话键与跳过瞬态合成块后的结构化首轮上下文锚点（不做任何英文提示词短语子代理嗅探；入站会话头经 `manifest.json` `passHeaders` 原样转发）；
  - `codex-hub` 入口读取后即刻剥离，**绝不发往上游，也绝不替代握手完成后紧接着传输的完整无损首帧 `response.create` JSON**。

### 5. 上游防 400 参数整形 vs 整流开关（`encrypted_rectify_enabled`）边界

- **标准协议适配（无条件常驻，绝不挂开关、不得回退）**：
  - 剥离 `temperature`、`top_p`、`max_output_tokens`、`user`、`truncation` 等上游不支持的参数；
  - 非空顶层 `instructions` 确定性转为首条 `developer` 消息（**绝不注入伪造的官方系统提示词或伪造 `<environment_context>`**）；
  - `reasoning.effort`、`text.verbosity` 按 `0.180.0` `models.json` 模型能力集夹紧；`service_tier` 不夹紧，模型不支持的等级返回 `HTTP 400`（`PLUGIN-CODEX.md` §74）；
  - 请求显式携带托管 `web_search`（或对象形态 `tool_choice`）时跳过 Auto-RLite（`Responses Lite`）。
- **`encrypted_rectify_enabled` 整流开关的精确边界**：
  - **受 `encrypted_rectify_enabled` 控制（有损删改请求体历史密文）**：凡有损剥离或改写请求体中跨号/不可信 `encrypted_content` / `encrypted_function_args` 的行为（事前白名单预剥离与上游 400 重试剥离），**统一受 `encrypted_rectify_enabled` 控制**。关闭时 Go/Rust 双层对合法 Fernet 密文（`gAAAAAB...`）零删改；开启剥离时必须整项干净移除并同步按同下标裁剪 `passthrough.content_item_kinds` / `content_item_metadata`，绝不留空壳。
  - **无条件生效（反代自身协议兼容与状态机正确性，绝不挂开关）**：
    1. `text.format.schema`（`codex_output_schema`）**完整保留全部 JSON Schema 关键字**，且保留客户端显式传入的布尔 `strict`（缺省或 `json_object` 转换支持 `strict: false`）；
    2. 同账号跨父子代理实时密文归属环（`wire_tap` 在 `response.output_item.done` 0ms 发射 `enc_items` -> 内存 `hotEnc` + Valkey 7 天环 `cli:enc:<acct>`）；
    3. **HTTP SSE 事件帧终态完成门控**：HTTP `200 text/event-stream` 按空行分界事件帧（`32 MiB` `maxSSEEventBytes`，对齐 `sub2api-codex-cli`）流式校验，**必须收到携带完整合法 JSON 对象载荷的 `response.completed` 或 `response.incomplete`（含兼容 `response.done` 及流式生图 `image_generation.completed` / `image_edit.completed`）终态事件**才算成功（严禁仅凭 `event:` 行置 `sawTerminal`；方可归还 `TurnClientLease` 连接复用、清零 `last_error` 与记成功完成，终态前 `response.failed`、JSON 截断或中途断流一律按失败处理并销毁连接）；
    4. 客户端参数校验类 `4xx`（`400`/`404`/`405`/`413`/`415`/`422`）**绝不污染账号 `gpt_accounts.last_error`**。

### 6. Remote-SSOT、单号密钥归属核验与零明文凭据红线

- **Remote-SSOT 与本地极简落库**：`codex-hub` 是唯一权威配置与凭据源（严禁 `sup2api` 启动期反向推送设置或全量对账覆写）。`sup2api` 插件设置仅落库 `{"hub_base_url", "hub_api_key"}`；单账号 `CredentialsJson` 仅落库 `{"account_api_key", "remote_account_id"}`（`SettingsJson` 恒为 `"{}"`）；`account.updated` 严格仅按 `ev.ChangedFields` 增量同步宿主 `name`/`proxy`，清单不订阅 `account.status_changed`。`manifest.json` 的 `sensitiveFields` 必须同时保留 `["account_api_key", "access_token", "refresh_token", "id_token"]` 以遮蔽未迁移的 `0.8.x` 旧行。
- **账号启停只归 `sup2api`**：账号启用、禁用只存在 `sup2api`，由它决定是否把客户端请求调度到该账号，插件绝不向 `codex-hub` 发送 `status`。`codex-hub` 只维护账号与上游会话，没有 `disabled` 账号状态；`auth_expired`、`rate_limited`、`error` 等只是观测状态，不得据此拦截任何调用或模型测试（`auth_expired`、`error` 账号不做后台遥测驻留与定时续期）；调用只在实时续期后仍没有可用访问令牌时返回授权错误。访问令牌未到期时提前续期被拒，**不得清空会话池、`thr:*`、Cookie 与 WS 租约**，到期前也不得用同一 `refresh_token` 重复提前续期。
- **单号密钥归属强制核验**：任何携带 `remote_account_id` 的管理修改、绑定或删除请求，**必须核验该 ID 归属对应的 `account_api_key`**（`GET /api/v1/account/self` + 管理端请求头 `X-Codex-Hub-Verify-Key-Hash`），严防跨号越权覆写或误删；且控制台弹窗在未点击最终“保存”前（如仅测试/校验/预授权），**严禁提前改写 `hub_binding/<account_id>`**。
- **零明文持久化与换绑全量清场**：Valkey 持久化状态（如 `cli:state:<acct>`）**严禁序列化明文 `ProxyURL`**（`Persona.ProxyURL` 必须标记 `json:"-"`，仅存单向 `ProxyFP`）或明文 OAuth 令牌；当账号换绑至不同的 `ChatGPTAccountID` 时，**必须全量清理 `thr:meta`、`thr:rs`、`thr:init`、`resp:`、`cli:enc`、`cli:ws:` 等全部旧运行时状态，并清空该号在途轮次记录与发送队列、校验出站 `ChatGPTAccountID` 身份以拒绝旧在途遥测事件借新身份 Token 发出**。

### 7. 代码规范与真实数据库测试门禁

- **`next/hubs/codex/internal/engine/wiredisguise/*.go`（`dag_guard_test.go` 强制）**：单文件严格 `< 360` 行、单函数 `<= 94` 行、结构体扁平字段 `<= 30` 个、AST 块嵌套 `<= 3` 层；**纯无状态无环 DAG**（禁 `go` 协程、`sync`、`sync/atomic`、`net/http`、`os/exec`、`crypto/tls`）。
- **其余全部生产 `.go` 文件（`architecture_guard_test.go` 强制）**：单文件 `<= 380` 行（外层 `next/plugins/codex` 严格 `< 380` 行且禁 `os/exec`、`crypto/tls`）、结构体字段 `<= 32` 个、函数与闭包 AST 块嵌套 `<= 3` 层；数据库访问 100% 纯 GORM 模型与查询构造器，**零手写 SQL**。
- **`codex-hub` 出站只走 Rust 桥（`architecture_guard_test.go` 强制）**：Go 代码不得直接连接 OpenAI，不得恢复直连模式、回退开关或二进制查找路径；`sub2api-codex-cli` 只来自 `CODEX_HUB_CLI_BIN` 或 `-tags embedcli` 内嵌（仅 `linux/amd64`，二进制不提交）。测试用 `internal/bridge/bridgetest` 走真实桥协议，生产代码不得引用它；桥协议变化时同步改它。
- **真实数据库与 0 SKIP 测试铁律**：交付前必须在真实 PostgreSQL 16 + Valkey 环境跑通全部门禁且确认 **0 SKIP**（禁止设 `SUB2API_TESTPG=off`）：

```sh
cd next/plugins/codex && go vet ./... && go test -count=1 ./...
cd next/hubs/codex && GOWORK=off go vet ./... && GOWORK=off go test -race -count=1 ./...   # CI 用 sh .github/next-ci/next-check-hubs.sh next/hubs/codex
cd next/subhub && go vet ./... && go test -race -count=1 ./...   # 改了底座时；客户端是 next/subhub-client
# 改了内嵌、解包或进程监管时，先把 Rust 二进制放到 internal/clibin/bin/linux-amd64/（PLUGIN-CODEX.md 第 75 节），跑完删掉：
cd next/hubs/codex && GOWORK=off go test -tags embedcli -race -count=1 -v ./internal/clibin ./internal/bridge -run '^TestEmbedded'
cd next/codex-cli && cargo fmt --check && cargo clippy --all-targets -- -D warnings && cargo test --locked
sh .github/next-ci/next-check-plugin-ui.sh next/plugins/codex/ui/native
(cd next/subhub/plugin-ui && npm run typecheck && npm test)   # 先在 next/web 下 npm ci
(cd next/subhub/web-kit && npm ci && npm run typecheck && npm test)
(cd next/hubs/codex/web && npm ci && npm run typecheck && npm test && npm run build)   # 提交前还原 internal/webui/dist
```
