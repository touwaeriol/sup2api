# AGENTS.md：`codex` 插件、`codex-hub` 与 `sub2api-codex-cli` 开发与审计准则

本文件是任何 AI 代理（Codex CLI、Claude Code、Antigravity 等）与工程师开发、重构、评审或审计以下三个联动模块时的**最高领域准则**：

1. `next/plugins/codex`（`sup2api` 瘦身适配插件，现行版本 `0.9.10`，`hostCompat: ">=0.3.34 <0.4.0"`；依赖 `next/subhub-client` 与 `next/subhub/plugin-ui`）
2. `next/hubs/codex`（`codex-hub`，独立部署的单实例单客户端反代服务，自有 PostgreSQL 16 + Valkey；依赖 `next/subhub`，管理台依赖 `next/subhub/web-kit`；0.9.7 及以前在 `next/plugins/codex/codex-hub`）
3. `next/codex-cli`（Rust 传输桥与独立 CLI `sub2api-codex-cli 0.180.0`，对齐官方 `openai/codex` `codex-rs` `rust-v0.180.0`）

多个 Hub 共用的底座 `next/subhub` 与薄插件客户端 `next/subhub-client` 不含 Codex 专有逻辑，契约见 CONTRACTS §179；Codex 的行为只写在上面三个模块里。`codex-hub` 的名称、密文 AAD、Valkey 键和密钥前缀集中在 `next/hubs/codex/internal/identity`，都已落库或被已部署的插件使用，**不得修改**（`compat_golden_test.go` 强制，黄金数据 `testdata/codex_hub_0.9.7.json` 不得用新代码重新生成）。

本文件补充仓库根目录 [`AGENTS.md`](../../../AGENTS.md) 的通用规则。协议契约与现行架构细节见 [`next/docs/CONTRACTS.md`](../../docs/CONTRACTS.md) §177.3 与 [`next/docs/PLUGIN-CODEX.md`](../../docs/PLUGIN-CODEX.md)。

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

### 1. 核心定位：单账号唯一客户端身份锁死（绝非透明正向代理）

- `codex-hub`（单实例部署，托管 `sub2api-codex-cli 0.180.0`）的核心使命是将外层多节点、多租户 `sup2api` 的异构下游 API 流量，收敛伪装成**每个上游 ChatGPT 订阅账号唯一的单机官方 Codex 客户端实例**。
- **每个上游账号全链路 100% 锁死入库唯一客户端身份，严禁按线程或入站请求头动态切换客户端外壳**：
  - **固定客户端身份与默认预设**：固定账号级 UUIDv4 `installation_id` 与一致的客户端 `Originator` / `User-Agent`。未配置全局覆盖时，新建/授权账号（及无绑定代理探测）默认调用 `persona.DefaultMacOSClientIdentity`，按 `installation_id` SHA-256 确定性分配 **`MacOS · Codex Desktop`（`arm64`，`{"Mac OS 15.7.1", "Mac OS 15.6.1", "Mac OS 15.5.0", "Mac OS 15.4.1"}` 四选一，带 `(Codex Desktop; 26.1215.22330)` 后缀）**；创建时可选 `Linux` / `Windows` 预设；存量已入库账号保持既有身份零跳变（显式锁旧版 `< 0.180.0` 的账号按版本自动门控 `0.180.0` 专属线特征与遥测）。
  - **OS 一致的传输与沙箱栈**：TLS ClientHello（JA3/JA4）、ALPN、HTTP/2 帧（macOS/Windows `rustls + aws-lc-rs + X25519MLKEM768`）或 HTTP/1.1 请求头顺序与大小写（Linux 原生静态 OpenSSL）及沙箱语义（macOS `seatbelt`）与账号 `User-Agent` OS 家族严格匹配。
  - **有界资源池与生命周期**：按账号维护有界会话槽位池（`SessionPoolSize`）、根用户轮次配额池（`TurnPoolSize`）、按 `(account_id, proxy_fp)` 隔离的连接池与 RFC 6265 Cookie 罐；后台活跃驻留受基准 8 小时（`6h..10h` 非滑动上限）窗口与 15 分钟空闲停机归零约束。

### 2. 分层遥测治理与强制生命周期握手常驻红线（`telemetry_enabled` 默认 `false` + `telemetry_mode`）

- **两层可选活动上报开关（默认关闭）**：官方允许关闭的明处可选活动上报——`/backend-api/codex/analytics-events/events`（含 `codex_thread_initialized`、`codex_turn_event`、工具事件）与 `/otlp/v1/metrics`（内置 Statsig OTLP 指标导出）——采用 **`codex-hub` 全局 `telemetry_enabled`（默认 `false`）+ 单账号三态 `telemetry_mode`（默认 `"inherit"`，可选 `"inherit"` / `"on"` / `"off"`，迁移 `0004_account_telemetry_mode.sql`）** 两层控制：
  - 默认关闭语义：`next/hubs/codex/internal/engine/persona` 的 `persona.DefaultSettings().TelemetryEnabled = false`，`(*Settings).EffectiveTelemetryEnabled()` 为 `s != nil && s.TelemetryEnabled`（`nil` 或空 `{}` 均为 `false`，仅显式 `{"telemetry_enabled": true}` 为 `true`），`bgtelemetry.newReportingPolicy` 初始 `globalEnabled = false`，管理台 `DEFAULT_HUB_SETTINGS.telemetry_enabled = false`（注：已发布的薄插件 `next/plugins/codex` `0.9.10` 本地未连接兜底常量在升 `0.9.11` 前暂未改动，连上 `codex-hub` 后一律以 `GET /hub/settings` 远端权威 `false` 为准）；
  - 有效状态裁决：由 `account.ResolveAccountTelemetryEnabled` 与 `bgtelemetry.Service.IsAccountReportingEnabled` 统一裁决（`on -> true`、`off -> false`，其余 `inherit` 跟随全局 `telemetry_enabled`）；开箱默认不发送任何 `analytics-events` 与 Statsig OTLP 指标并写 `"analytics_enabled": false`；**全局 `telemetry_enabled = false` 时，单账号设为 `telemetry_mode = "on"` 仍可独立为该账号开启** `analytics_enabled: true`、Analytics 事件与 OTLP 指标导出；
  - 启动预同步与截止水位（cutoff）：`Engine.Start` 经 `syncAccountTelemetryModes` 调用 `InitAccountTelemetryMode` 预同步已存模式（不误刷 `accountCutoff`、不丢弃重启前未收割 OTLP 分片）；运行期修改单号策略经 `OnAccountPolicyUpdated` -> `SetAccountTelemetryMode` 实时生效，单号由开转关时持久化 `tel:analytics:acct_cutoff_nano:<id>`；`SetGlobalEnabled` 仅在运行期 `true -> false` 推进并持久化 `tel:analytics:inherit_cutoff_nano`（防止重启或重开后补发关停前旧事件）。
- **`analytics_enabled` 线字段言行一致**：出站请求头 `x-codex-turn-metadata` 与请求体 `client_metadata`（含内嵌 `x-codex-turn-metadata`）中的 `analytics_enabled` **必须 100% 由该账号的有效遥测状态唯一决定**，**严禁透传下游调用方传入的 `analytics_enabled`**（官方 `codex-rs` 亦将其列为 `RESERVED_METADATA_KEYS`；透传会导致同一 `installation_id` 相邻轮次在 `true`/`false` 间横跳，或与后台 OTLP 心跳自相矛盾）。
- **有效遥测关闭时的行为**：**必须保留完整官方元数据骨架**（仅写 `"analytics_enabled": false`，**严禁整块删除 `x-codex-turn-metadata` 头或 `client_metadata` 对象**，以免暴露无元数据的裸脚本特征）；后台对该账号立即停发 Analytics 与 Statsig OTLP、阻断并排空待发可选遥测队列、**不暂存 `PendingTurn`**。
- **强制生命周期握手与入站净化常驻解耦**：`bgtelemetry.Service.enabled` 与可选上报策略 `Service.reporting` 完全解耦——即使全局 `telemetry_enabled = false` 且账号为 `inherit` / `off`，官方不可关闭的强制生命周期握手（`wham/accounts/check`、`wham/config/bundle`、`codex/models`、`wham/statsig/bootstrap`、`wham/settings/user`、非 FedRAMP `codex-tui` 账号冷启动 `wham/security-setup`、周期 WS `/v1/initialize` + `initialized` 刷新与 `OwnerSupervisor` 值班收割/心跳）以及本地/Valkey `simstate` 会话与轮次槽位池及 Cookie 罐维护、线级元数据合成与多租户加盐替换**永远无条件常驻自动运行**。非官方动态工具名与私有 MCP 服务名永不上报 `codex_mcp_tool_call_event`；客户端入站请求头与元数据（含 `workspaces`）的永久无条件净化规则见红线 **#5**。

### 3. 同上游账号内的多调用方强隔离红线（单客户端多窗口模型）

- 真实单机官方 Codex 客户端天然并发运行多个独立线程（多 IDE 窗口、多终端、父子 Subagent）。同一上游账号可并发服务多个下游调用方，但**严禁不同调用方共享同一上游线程或推理密文上下文**。
- 经网关签名（`X-Codex-Hub-Gateway-Sig`）核验的下游身份 `(UserID, APIKeyID)` 构成 `CallerScope`：
  - **所有外部传入的会话与线程标识**——**包括客户端自带的合法 UUIDv7**、`session-id`、`thread-id`、`x-codex-window-id`、`x-codex-parent-thread-id`、`prompt_cache_key`、`ext_conv:`、`ext_user:`、`sfp:` 等——**必须一律做确定性调用方加盐隔离（Caller-Scoped Salting）**；
  - `ResponseLineage`（`resp:<acct>:<resp_id>`）必须记录并强校验 `CallerScope`，严防跨用户推理密文回填（`thr:rs`）串线、跨用户 `previous_response_id` 越权续接与单线程历史跳变。
- **`x-codex-turn-state` 单轮严格边界**：严格遵循官方 `ModelClientSession` 单轮（single-turn tool continuation / retry）契约——**仅限同一用户轮次（同一 `active_user_turn_anchor`）内的工具续步/重试自动回放；一旦进入新用户轮次，必须清空已存状态并屏蔽入站请求或 WebSocket 握手携带的旧 `x-codex-turn-state` 头，严禁跨用户轮次重放**。

### 4. 无状态 HTTP vs 有状态 WebSocket 与 `X-Codex-Hub-WS-Init` 准则

- ChatGPT 上游 HTTP 端点 `POST /backend-api/codex/responses` 强制 `store: false`、`stream: true` 且协议上无 `previous_response_id` 字段：
  - **严禁在 `codex-hub` 服务端持久化全量明文聊天记录来为无状态 HTTP 请求重建历史**；
  - HTTP 直调 `/v1/responses` 若携带非空 `previous_response_id`，**必须直接返回 `HTTP 400`（`invalid_request_error`）**；增量 `previous_response_id` 续接仅在原生 WebSocket 连接内（及 `sup2api` 核心 `wsBridge` 会话内）受支持。
- **`X-Codex-Hub-WS-Init` 职责与 `<= 2500B` 硬上限**：
  - `X-Codex-Hub-WS-Init`（原始 JSON **严格封顶 `<= 2500B`**，base64url 编码）**仅用于 `sup2api -> codex-hub` 内网 HTTP 101 握手阶段预选会话槽位和推导上游握手头**；
  - `codex-hub` 入口读取后即刻剥离，**绝不发往上游，也绝不替代握手完成后紧接着传输的完整无损首帧 `response.create` JSON**。

### 5. 出站 `codex-rs 0.180.0` 线协议、入站遥测净化、`isolated_dynamic_tools` 双轨出口与 `encrypted_rectify_enabled` 边界

以下协议整形、入站遥测净化与双轨分流**无条件常驻生效（不受遥测开关影响，绝不挂开关、不得回退）**：

- **出站连接头重建与两阶段入站脏头剥离（HTTP / WS / Images）**：
  - **第一阶段（`httpapi` 数据面入口剥离）**：`httpapi/dataplane.go`（`ownRequestHeaders`）剥离入站 `user-agent`，`httpapi/dataplane_headers.go`（`isDirtyInboundHeader`）100% 剥离 21 个追踪/组织/会话/浏览器精确头（`traceparent`、`tracestate`、`baggage`、`sentry-trace`、`uber-trace-id`、`x-amzn-trace-id`、`x-cloud-trace-context`、`x-client-request-id`、`openai-organization`、`openai-project`、`session_id`、`x-session-id`、`conversation_id`、`conversation-id`、`accept-language`、`origin`、`referer`、`x-real-ip`、`dnt`、`sec-gpc`、`priority`）与 13 类第三方/反代前缀头（`anthropic-*`、`x-anthropic-*`、`x-stainless-*`、`x-claude-*`、`x-oai-*`、`x-b3-*`、`x-datadog-*`、`x-ot-*`、`ot-tracer-*`、`sec-ch-ua*`、`sec-fetch-*`、`x-forwarded-*`、`cf-*`），**但故意保留入站 `Originator`、`Session-Id`、`X-Codex-Turn-Metadata` 等官方 Codex 头传入 `engine`**（由 `dataplane_ws_init_test.go` 守护，**严禁将其塞入 `dirtyInboundExactHeaders`**），供 `wiredisguise.isOfficialCodexSender` 识别 Track 1 客户端并提取调用方加盐血缘；
  - **第二阶段（`wiredisguise` 权威头重建与墓碑清空）**：出站头由 `buildBaseCodexHeaders`（`BuildResponsesHeaders` / `BuildWSHandshakeHeaders` / Images）结合 `wiredisguise.PassHeaders` 空串墓碑基于账号锁死 `Persona` 全新构造并 100% 覆写/清空 `Originator`、`User-Agent`、`x-codex-installation-id`、`x-codex-beta-features`、`x-codex-turn-metadata`、`session-id`、`thread-id` 等头，**绝不遍历透传 `inboundHeaders` 或向 OpenAI 泄露调用方原值**。
- **顶层字段、`client_metadata` 与 `x-codex-turn-metadata` 白名单重建（对齐 `codex-api/src/common.rs` `ResponsesApiRequest` / `ResponseCreateWsRequest`）**：
  - 强制 `store: false`、`stream: true`，将 `prompt_cache_key` 强制覆写为账号 + `CallerScope` 隔离的 `simstate` `session_id`；
  - 剥离顶层 `instructions`、`background`（`0.180.0` 已无顶层 `background` 字段，严禁输出 `"background": false`）、`temperature`、`top_p`、`max_output_tokens`、`truncation`、`user`、`metadata`、`safety_identifier`、`request_country`、`access_programs`、`conversation`、`conversation_id` 及残留 `"cache_control"` / `"prompt_cache_breakpoint"`；
  - `include` 对齐 `core/src/client.rs:1478-1481` 默认固定输出 `["reasoning.encrypted_content"]`（仅入站显式携带 `"output.encrypted_content"` 时追加该第 2 项，与是否启用 RLite 无关），其余未知值一律过滤。**不得改成原样透传**：官方客户端从不发送其他值，每多放行一个就多一处可识别的差异，所以只在客户显式请求时放行确有需要的值。`"web_search_call.results"` 与 `"web_search_call.action.sources"` 只在客户 `include` 显式写了该值、且出站请求顶层 `tools` 仍带托管 `web_search` 工具时逐个放行，HTTP 与 WebSocket 相同；历史回放的 `web_search_call` 一律去掉 `results` 与 `action.sources`（官方 `ResponseItem::WebSearchCall` 没有这两个字段）；
  - `stream_options`：`reasoning.summary` 有值（含 Hub 补的 `auto`）而客户没传该字段（或为 `null`）时，默认补 `{"reasoning_summary_delivery":"sequential_cutoff"}`；客户请求里的 `summary` 是有效值（`auto` / `concise` / `detailed`）且不是官方请求时不补，不区分客户端协议（含从 Chat、Messages、Gemini 转换来的请求）和传输方式。官方请求由 `isOfficialCodexSender` 判断，与双轨分流是同一个判断；完整规则与实测样本见 `PLUGIN-CODEX.md` §5.2；
  - `buildOutboundClientMetaMap` 丢弃调用方未知 `client_metadata` 键；`mergeTurnMetadataMap` 按 `knownTurnMetadataKeys` 白名单重建全部身份/血缘 ID，无加盐父线程（`saltedParentThread == ""`）时 `delete(m, "parent_thread_id")` 清除调用方残留父线程 ID，剥离本地 Git / 工作区路径 `workspaces` 并按 `0.180.0` `non_empty_workspaces` + `skip_serializing_if` **整键省略**（绝不输出 `"workspaces":{}`），强制按账号有效策略覆写 `analytics_enabled`，非 subagent 收敛 `agent_name = "/root"`；
  - `reasoning.effort`、`text.verbosity` 按 `0.180.0` `models.json` 模型能力集夹紧（不篡改合法 `reasoning.effort`）；`service_tier` 不夹紧，模型不支持的等级返回 `HTTP 400`（`PLUGIN-CODEX.md` §5.4）；请求显式携带托管 `web_search`（或对象形态 `tool_choice`）时跳过 Auto-RLite（`Responses Lite`），`PopulateDefaults` 下忽略下游 `responses-lite: false` 关停头。
- **双轨出口分流（`isOfficialCodexSender`）**：真官方请求用官方形式（Track 1），其余一律按第三方处理（Track 2）；布局、环境信息处理和是否补 `sequential_cutoff` 不得各用一套判断。条件见 `PLUGIN-CODEX.md` §5.3：
  - **Track 1 — 官方 Codex 客户端请求（CLI / Desktop / App-Server）**：带 `x-codex-turn-metadata`、官方 `originator` 或其他官方标记（请求头或 `client_metadata`），顶层 `instructions` 以官方基座指令开头（只认四种开头，见 `PLUGIN-CODEX.md` §5.3；新增须有官方仓库原文依据），或属于探测请求时走 Track 1（含本身已运行 `isolated_dynamic_tools` 的官方 App-Server 流量，绝不二次包裹）；guardian、记忆请求总带上述标记，不另设条件。`x-codex-turn-state`、`previous_response_id`、WebSocket 预热和 `input` 里的任何内容都不算：
    1. 保留 `input` 消息结构与已有的 `additional_tools`；非空顶层 `instructions`，或没有时 `input` 最前（或紧随 `additional_tools`）以官方基座指令开头的 `developer`/`system` 消息，归一化为无 `turn_id` / 无 `create_time` 的 `msg_<UUIDv5(thread,text)>` `model.base_instructions`；
    2. 统一 user 消息里的环境信息：`scrubEnvironmentContextBlocks` 保留 `<cwd>`、`<shell>` 等官方子标签、剥离 `<shell_version>` 和非官方子标签，并将 `<current_date>` / `<timezone>` 归一化为 UTC `YYYY-MM-DD` 日期与官方 IANA 回退时区 `<timezone>Etc/UTC</timezone>`（对齐 `codex-rs/core/src/session/turn_context.rs:1079` `local_time_context()`），始终执行，与遥测开关无关。**不得删除任何本地路径**（2027-01-01 用户决定）：`<image>` / `<audio>` 标签的 `path`（消息和工具输出）与 `<permissions instructions>` 里的 `The writable root(s)...` 句子原样发给上游，与官方客户端发出的内容一致，模型也需要知道文件位置和可写目录；代价是多人共用一个账号时，上游会看到各人的真实路径；条目 `id` 与 `internal_chat_message_metadata_passthrough`（`turn_id`、`cell_id`、`executed_tool_calls`、`create_time`）按 `CallerScope` 加盐映射并钳制时间戳。
  - **Track 2 — 其余非官方 / 第三方 API 请求（统一封装为官方 `codex-rs 0.180.0` `isolated_dynamic_tools` 线格式）**：严格对齐官方 App-Server `isolated_dynamic_tools: true`（`SessionIsolation::Explicit` + `ExplicitSessionInstructions` + `ToolPolicy { dynamic_tools_only: true }`，`BaseInstructionsProvenance::Custom`，官方自身关闭权限块、环境块、技能与 `AGENTS.md` 注入）：
    1. **零合成提示词注入与零逐 Agent 文本篡改**：**严禁向第三方请求注入**任何合成 `"You are Codex..."` 基座指令、`<permissions instructions>`、`<environment_context>`、`<collaboration_mode>` 或 `AGENTS.md`；**严禁维护**任何逐 Agent 品牌识别、词表/正则替换或 XML 标签剥离器，第三方提示词正文与代码 diff **100% 字节级原样保留**；辅助标题/分类请求由 Agent 无关的 `extractExternalClientSessionKey` / `isAuxiliaryHelperCall` 识别并借用按 `CallerScope` 隔离的 `HelperTurn`；
    2. **零工具/描述正文篡改 + `JsonSchema` 15 键结构归一化 + `additional_tools` 前置**：**严禁篡改工具名、工具/属性 `description` 文本、`enum` 字面量及 Track 2 `function_call` 参数 / `function_call_output` 输出正文**；无条件按官方 `codex-rs 0.180.0` `JsonSchema` 15 键白名单（`tool_schema.go` / `rlite_tools.go`）归一化工具 Schema 结构（强制 `strict: false`、省略 `defer_loading: false`、`const` 折叠为单元素 `enum`、推断缺失 `type`、为空 `object` 补 `"properties": {}`、为空 `array` 补 `"items": {"type":"string"}`、元组 `items: [...]` 折叠为 `{"anyOf": [...]}`、裁剪 `$schema`/`title`/`default`/`format`/`examples`/`maxItems`/`unevaluatedProperties`/`cache_control`/`prompt_cache_breakpoint` 等非标扩展键与不可达 `$defs`/`definitions`），并按 `CallerScope` 确定性盐化非 OpenAI 格式 `call_id`（`call_<24hex>`）与工具输出 `fco_<uuidv7>` 线级标识；携带外部工具且满足 Auto-RLite 条件时，剥离顶层 `tools` 并在 `input[0]` 生成 `{"type":"additional_tools","id":"at_<UUIDv5(thread,tools)>","role":"developer","tools":[{"type":"namespace","name":"functions","description":"","tools":[...]}]}`（`parallel_tool_calls: false`；无工具时 `additional_tools` 与顶层 `tools` 一并省略）；
    3. **`BaseInstructionsFragment` 无损前置**：在 `additional_tools` 之后（无 `additional_tools` 时位于 `input[0]`），将调用方非空顶层 `instructions`（或顶层 `instructions` 缺省/为空时的 `input[]` 首条纯文本 `role: "system"` 首段，带 `previous_response_id` 的 WebSocket 续接帧除外，那里只把角色改为 `developer`；同条剩余非空文本段按原样转为 `"generic.developer_instructions"` `developer` 消息）100% 原文零改动封装为 `id: "msg_<UUIDv5(thread,text)>"`、`role: "developer"`、`content_item_kinds: ["model.base_instructions"]`（RLite 下带 `content_item_metadata: [{"provenance":{"type":"harness","hook":false}}]`，无 `turn_id` / `create_time`）；当顶层 `instructions` 与前导 `role: "system"` 均为空或缺失时，按 `core/src/client.rs:1435` **直接省略 `model.base_instructions` 条目**（绝不发空串条目或回退 `"You are Codex..."`）；后续 `developer` / `system`（仅角色名按 Responses 协议转为 `"developer"`，正文零改动）/ `user` / `assistant` / `function_call` / `function_call_output` 内容 100% 原样保留。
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
- **其余全部生产 `.go` 文件（`architecture_guard_test.go` 与 `internal/store/sqlguard_test.go` 强制）**：单文件 `<= 380` 行（外层 `next/plugins/codex` 严格 `< 380` 行且禁 `os/exec`、`crypto/tls`、`net`），结构体字段 `<= 32` 个，函数与闭包 AST 块嵌套 `<= 3` 层；数据库访问 100% 纯 GORM 模型与查询构造器，**零手写 SQL、零直接引用 `pgx`**（`gormpg/sqlcheck` 强制）。
- **`codex-hub` 出站只走 Rust 桥（`architecture_guard_test.go` 强制）**：Go 代码不得直接连接 OpenAI，不得恢复直连模式、回退开关或二进制查找路径；`sub2api-codex-cli` 只来自 `CODEX_HUB_CLI_BIN` 或 `-tags embedcli` 内嵌（仅 `linux/amd64`，二进制不提交）。测试用 `internal/bridge/bridgetest` 走真实桥协议，生产代码不得引用它；桥协议变化时同步改它。
- **真实数据库与 0 SKIP 测试铁律**：交付前必须在真实 PostgreSQL 16 + Valkey 环境跑通全部门禁且确认 **0 SKIP**（禁止设 `SUB2API_TESTPG=off`）：

```sh
cd next/plugins/codex && go vet ./... && go test -count=1 ./...
cd next/hubs/codex && GOWORK=off go vet ./... && GOWORK=off go test -race -count=1 ./...   # CI 用 sh .github/next-ci/next-check-hubs.sh next/hubs/codex
cd next/subhub && go vet ./... && go test -race -count=1 ./...   # 改了底座时；客户端是 next/subhub-client
# 改了内嵌、解包或进程监管时，先把 Rust 二进制放到 internal/clibin/bin/linux-amd64/（PLUGIN-CODEX.md 第 2.1 节），跑完删掉：
cd next/hubs/codex && GOWORK=off go test -tags embedcli -race -count=1 -v ./internal/clibin ./internal/bridge -run '^TestEmbedded'
cd next/codex-cli && cargo fmt --check && cargo clippy --all-targets --locked -- -D warnings && cargo test --locked   # Linux 发布构建另跑 sh .github/next-ci/next-check-static-tls.sh next/codex-cli/target/release/sub2api-codex-cli
sh .github/next-ci/next-check-plugin-ui.sh next/plugins/codex/ui/native
(cd next/subhub/plugin-ui && npm run typecheck && npm test)   # 先在 next/web 下 npm ci
(cd next/subhub/web-kit && npm ci && npm run typecheck && npm test)
(cd next/hubs/codex/web && npm ci && npm run typecheck && npm test && npm run build && git checkout -- ../internal/webui/dist/index.html)
```
