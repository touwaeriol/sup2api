# codex 插件：ChatGPT 账号（Codex 设备码 / Sign in with Codex）

日期：2026-11-08（额度窗口 2026-11-09，官方用量重置次数 2026-11-10，官方 CLI 全链路对齐、插件自托管传输桥与反关联加固 2026-11-30，非 Codex 客户端官方双块注入与条目 ID 清洗 2026-12-01，非 Codex 客户端 `Responses Lite` 快车道、模型推理默认值、无状态会话首轮缓存锚点与 `turn_state` 同轮自动回放 2026-12-02）。状态：已实现（插件 0.1.1 已上线；0.1.2 增加 `codex_device` 的 5h / 周额度窗口，见第 9 节，需核心 ≥0.1.257；0.1.3 接入官方用量重置次数，见第 10 节，需核心 ≥0.1.269；0.1.4 随权限加固发布，只改授权相关行为，见第 11 节，需核心 ≥0.1.286；0.1.7 的用量窗口只取自响应头，见第 13 节，同版新增 Sign in with Codex（`codex_oauth`）并删除 Sign in with ChatGPT（`chatgpt_siwc`），见第 14 节，需核心 ≥0.1.297）。0.2.0 同日随核心 0.1.304 发布（需核心 ≥0.1.304、界面包 4.0（`hostUICompat` `^4.0`））：按转发 V2 改写（第 18 节；开发中曾编号 0.1.12，从未发布，因为是不兼容的契约变化，与其他平台插件一样升次版本号），并且授权请求由核心经账号表单选的代理发出，插件不再联网（第 19 节，CONTRACTS §117），以及经核心转换服务 OpenAI 生图接口（第 21 节，CONTRACTS §121）；0.2.1 是迁移一致性审核后的修复（见 CHANGELOG），0.2.2 在授权处加个人使用提示（第 23 节），0.2.3 把 `server_is_overloaded` 回成 529（第 24 节），0.2.4/0.2.5 协议对齐（第 25 节）；0.3.1 于 2026-11-30 随核心 0.1.322 部署 ec2pool（0.3.0 为合入 develop 时 CI 自动发出的首版包，不上线）：随包内置 `sub2api-codex-cli`，经极高风险宿主权限 `exec` + `net.direct` 自托管传输桥，全链路对齐官方 `openai/codex`（`codex-rs` `0.172.0`）的 HTTP/SSE 传输（严格使用操作系统原生静态 OpenSSL TLS 指纹、零 `rustls` 错误回退、zstd 请求压缩、按账号/代理/身份隔离连接池与 Cookie 池）、请求头、请求体格式、OAuth/刷新、新建表单预生成 `Installation ID` 与跨账号零关联加固，并移除 WebSocket 支持（第 26 节，CONTRACTS §143）；0.3.2 增加非 Codex 客户端官方双块注入与 `input[i].id` 规范化清洗（第 27 节）。当前版本为 0.6.0（未发布，清单 `hostCompat: ">=0.3.2 <0.4.0"`，插件协议 4：原生 Responses WebSocket 经随包辅助进程完整对齐官方 Codex 指纹、HTTP 指纹补齐，第 36 节）；它之前的 0.4.0（插件协议 3，第 35 节）；它之前的 0.3.3（未发布，`hostCompat: ">=0.1.321 <0.2.0"`）：为非 Codex 客户端自动接入官方 `Responses Lite`（`RLite`）快车道、按 `models.json` 补齐 `reasoning`（默认 `effort`、`summary: "auto"`，与真实 CLI 一致默认不注入 `stream_options`）与 `text.verbosity`、为不传 `prompt_cache_key` 的 `/v1/chat/completions` 等无状态多轮会话派生首轮会话锚点并稳定同轮工具续接 `turn_id` 及历史 `msg_input_<uuidv7>` / `fco_<uuidv7>` / `ctco_<uuidv7>`、加盐重写 `internal_chat_message_metadata_passthrough.turn_id`、按 `ResponsesApiRequest` 顶层声明顺序输出字段并对齐根轮次 `x-codex-turn-metadata`（`root_turn_id`、`agent_name`、`model`、`reasoning_effort`、`node_repl_auto_review_required`），同时在 `sub2api-codex-cli` 内按 `(account_scope, thread_id, active_user_turn_anchor)` 自动回放同一用户轮次工具续接的 `x-codex-turn-state`（第 28 节）。核心契约见 CONTRACTS §83、§112、§141、§143、§177，额度见 §44、§69。第 4 节按演进主线写；第 6–64 节是 `0.1.x`–`0.8.15` 内置传输桥与客户端模拟时期的历史记录，**现行架构以第 65–79 节（当前版本 `0.9.11`，`hostCompat: ">=0.3.34 <0.4.0"`：外部独立单实例单客户端反代服务 `codex-hub`（源码 `next/hubs/codex`）唯一权威配置源 Remote-SSOT + 瘦身适配插件，开发与审计红线见 [`next/plugins/codex/AGENTS.md`](../plugins/codex/AGENTS.md)）为准**。

## 1. 目标与边界

- 新增内置并默认启用的插件 `codex`，让运营者用**自己的** ChatGPT 订阅为**自己的**应用提供 OpenAI 兼容 HTTP 接口：`/v1/chat/completions`、`/v1/responses`；0.2.0 起另有 `/v1/images/generations`、`/v1/images/edits`（第 21 节；0.3.0 起不再提供 WebSocket `/v1/responses`，0.6.0 起经随包辅助进程重新提供，第 36 节）。
- 两种建号方式（同一 `creationGroup: "codex"` 下的两个账号类型；0.8.15 起 `codex_oauth` 排在首位并显示为 `OAuth`，新建账号时默认选中）：
  1. `codex_oauth`：OAuth（Sign in with Codex，Codex CLI 浏览器登录，授权码 + PKCE，2026-11-17 新增，见第 14 节；0.8.15 起 `authMethodLabel` 改为 `OAuth`、类型标签改为 `ChatGPT（Codex） · OAuth` 并设为默认首选项，见第 64 节）。
  2. `codex_device`：Codex 设备码登录（与 Codex CLI `--device-auth`、OpenCode 等第三方工具相同的公开流程）。
  - ~~`chatgpt_siwc`：OpenAI 官方第三方入口 Sign in with ChatGPT · ChatGPT plan usage~~（2026-11-17 删除，见第 14 节；下文涉及 `chatgpt_siwc` 的内容只作历史记录）。
- 客户端标识与边界：
  - 0.3.0/0.3.1 起默认完全对齐官方 `codex-rs` `0.172.0`（**注：现行 `0.9.11` / `codex-hub` 已升级对齐官方 `codex-rs` `rust-v0.180.0`——客户端身份保留全平台可选，未显式指定时默认按账号 `installation_id` 确定性派生 30 组官方 `Linux · CLI`（`codex-tui/0.180.0`）、按账号 OS 身份自动切换静态 OpenSSL HTTP/1.1 与 `rustls` HTTP/2、保持客户端原生提示词不注入伪造系统提示词、原生直连 `/backend-api/codex/images/{generations,edits}` 提供生图/改图，现行行为以第 65–79 节为准**）：`originator: codex_cli_rs`、`User-Agent: codex_cli_rs/0.172.0 (<OS>; <arch>) <terminal>`（采集宿主机真实操作系统版本、CPU 架构与终端标识，不采集任何硬件序列号/MAC/MachineGuid 指纹）、完整 `x-codex-*` / `session-id` / `thread-id` 头与请求体结构，新建账号打开 `CodexAuthForm` 时前端立即预生成专属 UUID v4 `installation_id`（支持手动修改或点击“重新生成”）并在授权及保存时随凭证存入 `sup2api`；插件声明极高风险宿主权限 `exec` 与 `net.direct`（无 `scope`，两项均由持有 `plugin:grant:critical` 权限的用户批准；平台插件不申请普通 `net`），自行监管随包附带的 Rust 传输辅助进程 `sub2api-codex-cli`（放开内核 `seccomp` 外部套接字封锁以直接建立外部连接并自动应用核心随请求下发的账号代理，经私有 Unix socket 向核心注册 `UpstreamTransport`，核心零厂商专属代码），按账号、代理与身份隔离连接池与 Cookie 池发出（严格固定原生静态 OpenSSL TLS 指纹，零 `rustls` 错误回退，支持 zstd 压缩）；`user_agent` 与 `originator` 仍可在账号凭证或插件设置中自定义覆盖（第 20、26 节）。0.3.2 起，按官方协议把调用方传入的非空顶层 `instructions` 转为 `developer` 消息的同时，对非 Codex 客户端请求自动补入官方首段 `You are Codex...` `developer` 身份句与当日 UTC `<environment_context>` `user` 块（原本就是官方 Codex 客户端的请求或生图请求跳过不注入，第 27 节；`0.3.6+` / `0.8.14` 已取消注入系统提示词与 `<environment_context>`，仅对客户端自带上下文脱敏）。
  - 仅供账号所有者自用；把多人 ChatGPT 账号做成号池对外出售违反 OpenAI 条款（付费/托管应用需先通过 OpenAI 的 Sign in with ChatGPT 候补审批）。
- 不做：连接池/预热、`previous_response_id` 跨连接恢复。

## 2. 官方协议事实

### 2.1 Codex 设备码（`codex_device`）

来源：openai/codex `codex-rs/login/src/device_code_auth.rs`。issuer = `https://auth.openai.com`，client_id = `app_EMoamEEZ73f0CkXaXp7hrann`（Codex 公开客户端）。

1. `POST https://auth.openai.com/api/accounts/deviceauth/usercode`，JSON `{"client_id": "..."}` → `{"device_auth_id", "user_code"（或 "usercode"）, "interval"（字符串秒数）}`；404 = 该账号/工作区未开启设备码登录（ChatGPT 设置 → 安全 → Device code authorization；企业工作区需管理员开启）。
2. 展示验证地址 `https://auth.openai.com/codex/device` 和 `user_code`，15 分钟有效。
3. 轮询 `POST https://auth.openai.com/api/accounts/deviceauth/token`，JSON `{"device_auth_id", "user_code"}`：403/404 = 尚未授权，按 interval 继续；2xx → `{"authorization_code", "code_challenge", "code_verifier"}`；其他状态 = 失败。
4. 换令牌：`POST https://auth.openai.com/oauth/token`，form：`grant_type=authorization_code`、`code`、`redirect_uri=https://auth.openai.com/deviceauth/callback`、`client_id`、`code_verifier` → `{id_token, access_token, refresh_token, expires_in}`。
5. 刷新：`POST https://auth.openai.com/oauth/token`，JSON `{"grant_type":"refresh_token", "client_id", "refresh_token", "refresh_reason"}`，不带 scope（0.2.5 起与 Codex CLI 相同，`codex-rs/login/src/oauth/client.rs`；此前带 `scope:"openid profile email"`）；refresh token 会轮换。
6. 身份：id_token 的 `https://api.openai.com/auth` 声明里有 `chatgpt_account_id`、`chatgpt_plan_type`、`chatgpt_account_is_fedramp`；`email` 在顶层，没有时在 `https://api.openai.com/profile` 声明里（`codex-rs/login/src/token_data.rs`）。
7. 上游：`POST https://chatgpt.com/backend-api/codex/responses`，头 `authorization: Bearer <access_token>`、`chatgpt-account-id`、`originator`、`user-agent`（取值见第 20 节，默认 `sup2api` 与 `sup2api-codex/<版本>`）、`accept: text/event-stream`，FedRAMP 账号加 `x-openai-fedramp: true`，请求体带 `prompt_cache_key` 时另加 `session-id` / `thread-id` / `x-client-request-id`（第 16、25 节），客户端带来的 `x-codex-turn-state` 原样转交；请求体须 `store:false`、`stream:true`、带 `instructions` 字段（缺省时补空串）。WebSocket：`wss://chatgpt.com/backend-api/codex/responses` + `openai-beta: responses_websockets=2026-02-06`。

### 2.2 Sign in with ChatGPT（`chatgpt_siwc`，已删除，见第 14 节）

来源：developers.openai.com/siwc/token-sharing-open-source/*。

1. 宿主 ID：每个账号生成一次 `ext_agent_host_id = urn:uuid:<UUIDv4>`，存进凭证，以后不变（两节点共用同一账号即同一 host）。
2. 授权地址 `https://auth.openai.com/api/accounts/authorize`，参数：`client_id=dynamic_agent_client`（首次；重新授权用已发放的 client_id 且不带 agent_name_hint）、`agent_name_hint=sup2api`、`ext_agent_host_id`、`response_type=code`、`redirect_uri=http://127.0.0.1:1455/auth/callback`、`scope=openid profile email offline_access resource.invoke chatgpt.tokens.use.direct`、`resource=https://api.openai.com/v1`、`state`、`nonce`、`code_challenge_method=S256`、`code_challenge`。
3. 服务器不在本地：浏览器跳到 `127.0.0.1:1455` 会打不开，运营者把地址栏完整网址粘回后台。插件解析 `code`、`state`、`client_id`、`scope`、`error`；校验 state；`error=access_denied` 直接失败；新注册缺 `client_id` 视为未完成；重新授权时返回的 client_id 与已存的不同要拒绝。
4. 换令牌：`POST https://auth.openai.com/api/accounts/oauth/token`，form：`grant_type=authorization_code`、`client_id`（已发放的）、`code`、`code_verifier`、`redirect_uri`（同上）、`resource=https://api.openai.com/v1`。必须确认授予的 scope 含 `chatgpt.tokens.use.direct`。
5. 刷新：同一 token 端点，form：`grant_type=refresh_token`、`client_id`（已发放的）、`refresh_token`、`resource`；不带 scope。终止性错误：`invalid_grant`、`invalid_refresh_token`、`token_expired`、`refresh_token_expired`、`refresh_token_invalidated`、`refresh_token_reused`（需重新授权）；`invalid_client`（配置错误）。其他错误保留凭证、稍后重试。
6. 上游：`POST https://api.openai.com/v1/responses`，`authorization: Bearer <access_token>`；必须 `store:false`、`stream:true`，`input` 必须是数组，不支持 `temperature`、`top_p`、`max_output_tokens`、`metadata`、`user`、`truncation`，HTTP 下不能用 `previous_response_id`，不能有 system 角色的 input 项（改用 `instructions`）。禁止调用 `backend-api`。WebSocket：`wss://api.openai.com/v1/responses`，连接内可续接。
7. 模型：`GET https://api.openai.com/v1/models` → `{"models":[{"slug","display_name","visibility"}]}`，取 `visibility=="list"` 的 `slug`。
8. 错误码（结构化 Responses 错误）：`subscription_sharing_usage_limit_exceeded`（429，冷却账号，不推断重置时间）、`subscription_sharing_usage_unavailable`/`subscription_sharing_user_unavailable`（503，短暂退避）、`subscription_sharing_user_not_eligible`（403，禁用账号）、`subscription_sharing_unsupported_capability`（400，原样返回客户端）、`subscription_sharing_route_not_supported`（403）、`subscription_sharing_invalid_user`（401）、`chatpass_v2_scope_not_authorized`/`chatpass_v2_invalid_authorization_context`（403，禁用）。

## 3. 核心改动：上游只接受流式（`streamOnly`）

两类账号的上游都**只接受 `stream:true`**。核心目前按客户端的 `stream` 原样转发，非流式客户端（以及被转换成 Responses 的非流式 chat 请求）会失败。新增：

- `manifest.AccountPlatform.StreamOnly []string`（JSON `streamOnly`）：列出该账号类型上游只接受流式的上游协议（本插件填 `["openai.responses"]`）。
- 请求选中此类账号、上游协议在列表里、且本次为非流式时，核心：把上游请求体的 `streamPath` 置 `true`；按 SSE 读上游；从 `response.completed`（或 `response.incomplete`）事件取 `response` 对象作为非流式 JSON 响应体；若其 `output` 为空，用沿途 `response.output_item.done` 的 `item` 按 `output_index` 补齐；`response.failed`/`error` 事件按上游错误处理（交给插件 `ClassifyError`，状态码取事件里的值，缺省 502）。之后走原有非流式路径（JSON 用量规则、协议转换成 chat JSON、记录、计费）。
- 使用记录的 `stream` 字段仍记客户端视角（false）。
- 只对声明了 `streamOnly` 的账号类型生效，其他插件行为不变。CONTRACTS 增加一节。

## 4. 插件 `codex`

- 目录 `next/plugins/codex`，key `codex`，runtime grpc，能力 `platform.adapter.v1`、`platform.websocket.v1`、`http.routes.v1`。
- 两个账号类型都挂内置 `openai` 平台，声明 `endpoints: ["responses"]`（`responses_websocket` 在 0.3.0 移除，第 26 节）、`answer: "passthrough"`。chat 和两个生图协议由核心转换成 Responses：类型不声明它们，只在 `suggestedProtocols` 里建议（控制台新建账号时默认勾选），账号开放了才服务；生图转换的驱动模型写在 `conversionOptions`（0.4.0，第 35 节；此前用清单的同平台适配声明，第 21 节），`streamOnly: ["openai.responses"]`，`refresh: {}`，`sensitiveFields: ["access_token","refresh_token","id_token"]`（没有 `settingsFields`：账号的代理是账号的 `proxy_id` 列，原来写的 `settingsFields: ["proxy_id"]` 没有写入方，已删，第 22 节），表单 `mode: "native"`、组件 `CodexAuthForm`。
- 插件只实现 `BuildUpstream`，`Execute` 由 SDK 的 `ExecuteDefault` 提供（不等待地中继，返回 `host_usage`，用量由核心按 `openai.responses` 规则读）；`BuildUpstream` 两种类型完全相同，上游是 `chatgpt.com/backend-api/codex/responses`（§2.1 第 7 条的 URL 与头）；请求体用 `jsonedit` 一次改完：`store=false`；字符串 `input` 转数组（空白字符串转 `[]`，其余包成一条 user 消息）；`role:"system"` 的 input 项改成 `developer`；缺 `instructions` 或为 `null` 时补空串（与旧版后端一致；其他值原样转发）；删除不支持字段；WebSocket 协议换成 `wss` + `GET` + `openai-beta`，每轮 `response.create` 消息同样改写（不碰 stream 相关字段；核心每轮调一次 `Execute`，CONTRACTS §83.6）。插件的头全部是权威头（与转发 V2 之前一样，运营方的透传和覆盖改不了），客户端头只转交 `passHeaders` 里的 `x-codex-turn-state`（默认头，第 25 节）；请求体里有非空字符串 `prompt_cache_key` 时加 `session-id`、`thread-id`、`x-client-request-id`（第 16、25 节）。
- `ClassifyError`：reason 一律纯英文（与 SDK `classify` 一致；403 的 reason 另附中文，方便控制台处理，第 46 节）；401 → 冷却 5 分钟（`authCooldown`）并提示重新授权（刷新由核心按 `refresh` 声明处理）；408、5xx 与传输错误 → 冷却 10 秒（`serverErrorCooldown`）；**只有 429 由插件自动禁用，403 只分类**（第 46 节）：429 且响应头显示某个用量窗口 ≥100% 并给出重置时刻 → 换号并自动禁用到最晚的重置时刻（0.1.7 起，见第 13 节；0.1.2–0.1.6 见第 9 节）；429 `usage_limit_reached` / `spend_limit_reached`（官方客户端不重试）→ 换号并自动禁用到错误体 `resets_at` / `resets_in_seconds` 与响应头满窗口重置中较晚的时刻（都没有时 1 小时 / 24 小时，最长 365 天），见第 46 节；不能禁用时冷却到同一时刻（最长 7 天）；403 只分类、不冷却不禁用（交给核心的自动禁用规则和故障策略）：已知 code 按原因换号或原样返回，未知 code 换号，CDN/WAF 页面换号且不算账号的错，见第 46 节；其他 429 原样返回客户端、不冷却不禁用（0.1.2 起；0.1.1 为冷却）；400 原样返回。错误码 `server_is_overloaded`（ChatGPT 后端过载）另把 `client_status` 设为 529：分类照上游状态（5xx 冷却 10 秒、换号），重试用完时客户端收到 529（0.2.3 起，第 24 节）。
- 刷新：`BuildRefreshRequest` / `ParseRefreshResponse`，两种类型相同（Codex 客户端的 `POST /oauth/token` JSON，§2.1 第 5 条）；轮换后的 refresh token 一并保存。失败分类同 Codex CLI：401、`refresh_token_expired` / `refresh_token_reused` / `refresh_token_invalidated`、400 的 `invalid_grant` 是 `AUTH_REJECTED`，其余 `TRANSIENT`（第 25 节）。
- 管理路由（`scope: admin`，权限 `codex:manage`）。响应按 CONTRACTS §3.1：成功为 `{"data": ...}`（`pluginsdk.DataResponse`，下面写的是 `data` 的内容，控制台 `pluginApi` 自动解包）；请求本身不合法（缺 `session_id`、请求体不是合法 JSON）为 400 `invalid_argument`，`details.fields = [{field, code, message}]`（`pluginsdk.BadRequest`；field 为 `session_id` / `body`，code 为 `required` / `invalid_json`）；授权流程本身的拒绝保留各自的错误码（`device_auth_disabled`、`invalid_callback`、`state_mismatch`、`access_denied`、`authorization_failed` 为 400，`session_expired` 为 404，`upstream_unavailable` / `upstream_error` / `token_exchange_failed` 为 502）。所有 message 为“English / 中文”双语（CONTRACTS §10）。
  - `POST /auth/device/start` `{proxy_ticket}` → `{session_id, verification_url, user_code, interval, expires_in}`；会话存 KV（含 device_auth_id，15 分钟过期）。
  - `POST /auth/device/poll` `{session_id, proxy_ticket}` → `{status: "pending"|"done"|"expired"|"error", credentials?, message?, interval?}`；`interval` 为 pending 时的轮询间隔（秒，OpenAI 返回 429 时加长）；done 时返回完整凭证对象（见下），同时删除会话。同一会话的“读会话 → 问 OpenAI → 写回/删除”在集群锁（`Host.Locks`，锁名为会话 id 的哈希，ttl 50 秒）下进行：两个标签页或两个节点并发轮询时，拿不到锁的一方直接回 `pending`，不会两边都去用一次性授权码换令牌；锁服务不可用时回 503 `unavailable`。
  - `POST /auth/codex/start` `{proxy_ticket}` → `{session_id, authorize_url}`；PKCE verifier、state 存 KV（30 分钟）。2026-11-17 起取代 `/auth/siwc/start`，见第 14 节。
  - 开始、轮询、换令牌路由都要 `proxy_ticket`（账号表单**当前**的代理选择，界面每次调用现取一张，第 19 节）：缺了 400 `invalid_argument`（field `proxy_ticket`）；核心拒绝发送（票据或代理不再可用）时开始、换令牌回 400 `proxy_refused`，轮询回 `pending` 并在 `message` 里带拒绝原因。请求没有到 OpenAI，设备码、授权码都没用掉，所以会话保留：代理改好后，下一次轮询或换令牌带着新票据就能继续。例外是设备码登录批准之后的换令牌：用户批准后插件先删会话（授权码只能用一次）再换令牌，这一步被核心拒绝时轮询回 `error`，`message` 要求检查账号表单里的代理后重新开始（会话已删，再轮询只会得到 `expired`）。
  - `POST /auth/codex/exchange` `{session_id, callback_url, proxy_ticket}` → `{credentials}` 或错误。
  - 四个路由的请求体另带可选的 `user_agent`、`originator`：账号表单此刻填的客户端标识（第 20.2 节），界面每次调用都带上，插件只用于这次调用的请求、不存进会话。校验与 `ValidateCredentials` 对这两个字段的相同（`credMap.savedAgentError`：必须是字符串，去掉首尾空白后不能含控制字符；0.7.9 起非空的 `user_agent` 括号里的系统必须是 Linux，第 47.1 节），不合格时 400 `invalid_argument`（field `user_agent` / `originator`，code `pattern`；系统不是 Linux 为 `linux_only`），什么也不发。
  - `GET /agent/default`（0.7.9 起，权限 `codex:manage`）→ `{user_agent}`：没有自己 User-Agent 的账号此刻实际发送的值（插件设置的，否则本机内置的，已按第 47.3 节换成当前官方版本）。只给 User-Agent 冻结用（第 47.4 节）。
  - 两种会话都绑定发起它的登录用户（`pluginsdk.SaveCallerSession`，2026-11-12）：其他用户拿到 `session_id` 也无法继续，得到的回答与会话不存在时相同（轮询 `expired`，exchange 404 `session_expired`）；没有登录用户时 start 回 401。
- 凭证对象：
  - 共有：`access_token`、`refresh_token`、`id_token`、`expires_at`（Unix 秒）、`email`、`plan_type`（从令牌读出，两种类型都可能有）；除 `access_token` 外缺值时省略。
  - `chatgpt_account_id`（两种类型都有）。
  - `installation_id`（UUID v4，0.3.0 起持久化，0.3.1 起新建表单立即预生成）：新建账号打开 `CodexAuthForm` 时前端立即预生成随机 UUID v4 填入表单（支持手动修改或点击“重新生成”），授权成功（`/auth/device/poll`、`/auth/codex/exchange`）或保存凭证（`ValidateCredentials`）时原样保留合法 UUID v4（仅在 API 直接调用未传时才随机生成）并随凭证存入 `sup2api`（`accounts.credentials_enc`），重新授权与刷新令牌时保留原值。
  - `user_agent`、`originator`：账号自己的客户端标识（第 20、26 节），表单里填（授权时每次调用带上表单此刻的值，非空时一并写入授权返回的凭证对象）；空或没有时用插件设置的值，再缺省用官方默认标识。0.7.9 起保存的 `user_agent` 括号里的系统必须是 Linux，官方形状的版本号发送时换成当前官方版本（第 47 节）。
  - `subscription_active_until`（0.8.4 起，非敏感）：ChatGPT 本期订阅的结束时间（RFC 3339 UTC），与 `plan_type` 取自同一个 `id_token` 的 `https://api.openai.com/auth` claim（`chatgpt_subscription_active_until`），见第 54 节。
  - `frozen_user_agent`：User-Agent 冻结写入的值（只由 `cmd/codex-freeze-agent` 写，用于回退，第 47.4 节）；插件运行时不读它。
  - ~~`chatgpt_siwc`：`client_id`、`ext_agent_host_id`、`scopes`~~（已删除）。
- 网络权限（与 manifest 一致）：0.2.0 起没有 `net`（平台插件不得申请普通 `net`；0.3.0 起声明极高风险宿主权限 `exec` 与无 `scope` 的 `net.direct`，由随包 `sub2api-codex-cli` 直接建立外部连接并自动应用核心下发的账号代理，见第 26 节）。`auth.openai.com`、`chatgpt.com` 列在 `externalServices`：授权请求是带代理票据的取回（第 19 节），上游请求、令牌刷新与重置次数请求都经账号代理发出。（0.2.0 之前 `net` 只有 `auth.openai.com`，授权请求由插件直连。）不访问 `api.openai.com`，没有模型列表（控制台用 manifest 默认模型），也没有用量查询（窗口由核心从响应头采样，第 13 节）。
- 其他宿主权限：`platform.register`、`kv`（授权会话）、`lock`（设备码轮询的会话锁，见上）、`routes.admin`、`ui.native`；0.1.3 起另有 `accounts.auto_state`（`types: own`），见第 10 节。
- 日志：`Init` 取 `Host.Logger()`；授权失败、令牌换取失败、删除会话失败、锁获取/释放失败记 warn，只记状态码、OAuth 错误码、错误文本；绝不记录令牌、授权码、PKCE verifier、state 或会话 id。
- `ValidateCredentials` 会解析调用方提交的 `id_token`（不验签），用来补缺的 `email`、`plan_type` 与 `chatgpt_account_id`，后者会作为上游头 `chatgpt-account-id` 发送。凭证是运营者自己的（只有有账号权限的管理员能提交），上游会用 access token 校验账号 id，填错只会让运营者自己的请求失败，sup2api 也不据此做任何授权判断，所以不验签（`identity.go` `jwtClaims` 注释）。
- 原生表单 `CodexAuthForm`：设备码流程（`codex_device`；开始 → 显示链接与验证码、复制按钮、倒计时、自动轮询 → 成功后填入凭证并显示邮箱/套餐）；Sign in with Codex 流程（`codex_oauth`；2026-11-17 起取代 Sign in with ChatGPT；生成链接 → 新窗口打开 → 粘贴回调网址输入框 → 换取 → 填入凭证）；编辑已有账号时显示当前邮箱与“重新授权”。只显示编辑器传的 `accountType` 对应的那一种（编辑器总会传，CONTRACTS §23.5；0.2.0 起不再有类型未知时两种并列的页签）。中英文文案。回调网址的格式提示与插件 `parseCallback` 一致（完整网址、不带 scheme 的地址、只有查询串 `?code=…` / `code=…`、片段里的参数都接受；只有插件也解析不了的——非法 `%` 转义或分号——才禁用“完成授权”）。失败时优先显示 `details.fields` 里的字段消息，否则显示错误的 message。

## 5. 内置

`deploy/docker/build-go.sh` 的 `BUILTIN_PLUGINS` 加 `codex`（安装即启用）。web mock 加 codex 插件与两个账号类型。

## 6. 实现记录（2026-11-08）

- 核心 §83：`streamOnly`（非流式请求强制上游流式、合成 JSON）；同平台转换 `openai.chat → openai.responses`（2026-11-08 改为宽松：旧式 functions、custom 工具、allowed_tools、web_search_options 等能等价的都转换；`stop`、`seed`、罚分、logprobs、消息 `name`、未知字段等静默丢弃并在网关 debug 日志记下字段路径；只有 `n>1`、音频输出/输入、空 `messages` 等无法保留含义的返回 400 `unsupported_conversion`；对话中间的 system/developer 消息转成 `developer` 角色。详见 CONTRACTS §83.2）；manifest 校验对用到这两项的插件要求 hostCompat ≥ `StreamOnlyFirstCore`（占位 0.1.257，发布时定号）。
- 插件：`codex_device` 也删除 Codex 后端已知不接受的字段（`max_output_tokens`、`max_completion_tokens`、`temperature`、`top_p`、`frequency_penalty`、`presence_penalty`、`user`、`metadata`、`safety_identifier`、`stream_options`、`truncation`、`prompt_cache_retention`、`stop_sequences`；WebSocket 消息保留 `stream_options`，见 `upstream.go` `unsupportedDevice`）；`chatgpt_siwc` 必须有 `client_id`。net 权限只给 `auth.openai.com`（上游与刷新由核心发出）。
- 已知限制：~~WebSocket 消息核心不做 patch，客户端需自带 `store:false`（device 还需 `instructions`）；SIWC 下对话中间的 system/developer 消息会被上游拒绝；~~（0.1.1 已解决，见下）device 账号无在线模型列表；授权请求不走账号代理；路由要求 `codex:manage` 权限。

## 7. 0.1.1（2026-11-08，用户要求 sup2api 兜住客户端差异）

- 核心 CONTRACTS §83.6：WebSocket 每轮消息都调用插件 `BuildUpstreamRequest` 取 body patch（首轮复用握手那次调用，后续轮只取 patch、忽略 URL/头），在钩子与模型映射之后应用；空 patch 时消息逐字节不变；patch 失败回该轮错误事件、不断开。属于同一未发布核心（占位 0.1.257），`hostCompat` 不变。
- 插件：WebSocket 返回与 HTTP 相同的 patch（`store=false`、删除不支持字段、device 补 `instructions`、字符串 input 转数组），不含 stream 相关字段，SIWC 保留 `previous_response_id`。客户端不再需要自带 `store:false`/`instructions`。
- 插件：两种账号类型、HTTP 与 WebSocket 都把 `role:"system"` 的 input 项改成 `role:"developer"`；`requestFields` 新增 `input.#.[role].#(=="system")#`（按项序 `["system"]`/`[]`，每项约 3 字节），据此生成 `input.<i>.role` 的 `OP_SET`，每请求最多 256 个。
- 仍有限制：字符串 input 字段回显整段字符串，超过插件 gRPC 接收上限（4 MiB）会使调用失败；device 账号无在线模型列表；授权请求不走账号代理；路由要求 `codex:manage` 权限。

## 8. 编码规范审核修复（2026-11-08，插件版本仍为 0.1.1）

- 用户可见文案一律“English / 中文”：路由错误、`readToken`、`internalError`、刷新结果（令牌端点状态、响应过大、无法解析、缺 `access_token`、连接失败）。`ClassifyError` 的 reason 改为纯英文。
- 路由：成功统一 `{"data": ...}`；请求参数错误统一 400 `invalid_argument` + `details.fields`（替换原自定义 `invalid_request`、`invalid_client_id`、`invalid_host_id`）；流程业务码不变（见 §4）。web mock（`web/mock/codex.ts`）同步为相同的响应格式与错误码（为便于试用，回调缺 `client_id` 时 mock 仍代发一个，不报 `registration_incomplete`）。
- 设备码轮询加会话锁（新增宿主权限 `lock`），授权失败等记 warn 日志（不含敏感值），见 §4。

## 9. 0.1.2：`codex_device` 的 5 小时 / 周额度窗口（2026-11-09，用户要求）

目标：和 Claude 账号一样在控制台显示 5 小时窗口（key `5h`）和周窗口（key `7d`）的用量与重置时间；窗口真满时按项目规则自动禁用到重置，其他上游 429 原路返回（CONTRACTS §69 末两条，CCGateway 0.1.127 同一规则）。

> **0.7.1 起（第 38 节）`wham/usage` 查询恢复**，但只在手动刷新与用了重置次数后查（`query` 有、`autoRefresh` 无），按窗口时长命名用 `manifest.QuotaWindowKey`（没有容差），发送经 `sub2api-codex-cli` 并对齐官方 TUI 的请求头；9.2 的 `autoRefresh`、9.3 的 `originator: sup2api` 等仍作废。
>
> **0.1.7 起本节 9.2–9.4 已被第 13 节取代**（9.1 里按 ±5% 容差定 key、`reset-after-seconds`、`wham/usage` 的内容和 9.5 的测试清单同样作废）：窗口只来自响应头，`wham/usage` 查询已删除，判满只看 429 的响应头。下面保留的是 0.1.2–0.1.6 的历史设计。

### 9.1 协议事实

- 响应头：`x-codex-primary-used-percent`（百分比）、`x-codex-primary-window-minutes`、`x-codex-primary-reset-at`（Unix 秒，新后端）或 `x-codex-primary-reset-after-seconds`（旧后端），`secondary` 同名三项。
- 用量接口：`GET https://chatgpt.com/backend-api/wham/usage` → `{"plan_type", "rate_limit": {"allowed", "limit_reached", "primary_window": {"used_percent", "limit_window_seconds", "reset_after_seconds", "reset_at"} | null, "secondary_window": … | null} | null, "credits", "additional_rate_limits"}`。未使用的槽位为 `null`。
- **primary / secondary 与 5h / 周的对应关系不固定**（旧版 sub2api 注释写 primary = 周、secondary = 5h，Codex CLI 里 primary 通常是 300 分钟），所以插件一律按窗口时长定 key（`windowKey`）：300 分钟 ±5% → `5h`，10080 分钟 ±5% → `7d`；其他时长按实际长度给 key（整天 `<n>d`、整小时 `<n>h`，否则 `<n>m`，控制台按 key 原样显示）；没有时长或时长不可信（≤0 或超过一年）的窗口忽略。两个窗口时长相同时保留用得多的那个。
- `reset-at` / `reset_at` 优先（大于 1e11 视为毫秒），没有时用 `reset-after-seconds` / `reset_after_seconds` 加当前时间；都没有时重置时间未知（0）。没有用量百分比的窗口记为 `utilization_unknown`。用量 ≥100% 的窗口状态记 `rejected`，其他不写状态（后端不报）。
- `additional_rate_limits`（按功能的额外限额，如 Codex Spark）与 SSE 里的 `codex.rate_limits` 事件不读：前者不是账号级窗口，后者核心不交给插件。

### 9.2 manifest（只给 `codex_device`）（已被第 13 节取代）

```json
"quota": {
  "query": true,
  "autoRefresh": true,
  "windows": [
    { "key": "5h", "label": { "en": "5-hour usage", "zh": "5 小时用量" }, "shortLabel": { "en": "5h", "zh": "5 小时" } },
    { "key": "7d", "label": { "en": "Weekly usage", "zh": "周用量" }, "shortLabel": { "en": "7d", "zh": "7 天" } }
  ]
}
```

- 不声明 `quota.headers`：声明式被动采样把固定的头映射到固定的 key（CONTRACTS §44.2），表达不了“按 window-minutes 选 key”，而核心目前没有让插件在成功响应上解析额度头的钩子（只有 `ClassifyError` 的 `quota`，见 9.4）。所以数据来自主动查询：`autoRefresh` 让核心后台每 30 分钟查一次（新账号录入后立即查一次，升级后已有账号由核心的补建扫描建立查询计划），点击控制台用量单元格强制刷新。窗口重置时间在 30 分钟内时，插件建议在重置后 1 分钟复查（`next_check_at_unix`）。
- `chatgpt_siwc` 不声明额度：Sign in with ChatGPT 官方文档没有额度头，并且禁止调用 `backend-api`，只靠 `subscription_sharing_usage_limit_exceeded` 冷却。`BuildQuotaRequest` 对它回 `Unimplemented`。
- 不声明 `modelAvailability`：额度窗口不参与调度准入（同 CCGateway 0.1.112 起的做法），真满时由下面的自动禁用把账号拿出调度。
- `autoRefresh` 需要 Host API 7（SDK 在旧核心上拒绝初始化）；`hostCompat` 仍为 `>=0.1.257 <0.2.0`，所用能力（`quota.query/autoRefresh/windows`、`automatic_state`、Host API 7）0.1.257 都有。控制台已认识 `5h` / `7d`，前端不用改。

### 9.3 查询（插件描述、核心发送）（已被第 13 节取代，查询已删除）

- `BuildQuotaRequest`：`GET <chatgpt>/backend-api/wham/usage`，头 `authorization: Bearer <access_token>`、`chatgpt-account-id`（凭证里有时）、`originator: sup2api`、`user-agent: sup2api-codex/<版本>`、`accept: application/json`。不发任何伪装 Codex 客户端的头（`openai-beta`、`oai-language`、`sec-fetch-*` 等旧版用过的都不发）。凭证无 `access_token` → `FailedPrecondition`，凭证不是 JSON → `InvalidArgument`。
- 核心经账号代理发送，所以插件 `net` 权限不变（仍只有 `auth.openai.com`），`chatgpt.com` 已在 `externalServices`。
- `ParseQuotaResponse`：401/403 → `auth_rejected`；连接失败、其他非 2xx、响应过大、无法解析 → `transient`（只记录在快照上，不冷却、不禁用账号）；`rate_limit` 为 `null` 或两个窗口都为 `null` → 成功、没有窗口。

### 9.4 `ClassifyError`：窗口用满才禁用（已被第 13 节取代）

- **窗口用满**（`windowFull`）：上游错误 type/code 为 `usage_limit_reached`（任何状态码），或 429 且 `x-codex-*` 头里 `5h` / `7d` 窗口用量 ≥100%。其他时长的窗口满、只有重置时间或 `retry-after`，都不算。
- 用满时：`action = FAILOVER`，`automatic_state = DISABLE`、`until_unix` = 重置时刻，reason `Codex usage limit reached until <时间> (<来源>)`。重置时刻依次取：错误体 `resets_at`（秒或毫秒）/ `resets_in_seconds`（错误对象内或顶层）→ 头里已满的 5h/周窗口中最晚的重置时刻 → `retry-after(-ms)` → 5 分钟；限定在 [现在+1 秒, 现在+7 天]。核心不论是否发布了故障策略都执行这个临时禁用，到点自动恢复（CONTRACTS §69）；账号不允许自动禁用时，核心退回冷却到同一时刻（`cooldown_until_unix`，仅无故障策略时）。
- **其他 429**（包括带窗口头但都没满的）：`action = RETURN_TO_CLIENT`，不冷却、不禁用，reason `upstream 429 without a used-up usage window`，上游错误码照常作为 `client_error_code` 返回。0.1.1 对所有 429 冷却（默认 5 分钟），这是行为变化。
- 错误响应带 `x-codex-*` 窗口头时，`ClassifyErrorResponse.quota` 附上这些窗口（已满的标 `rejected`）。注意：核心只在声明了 `modelAvailability` 的类型上保存这份观测（准入时要有快照 generation，CONTRACTS §44.7），本插件不声明，所以目前不会写入快照，控制台的用量仍以查询为准。
- `subscription_sharing_usage_limit_exceeded`（`chatgpt_siwc`）保持冷却，不推断重置时间、不自动禁用。发布了故障策略时核心不采用插件给的冷却（§69），这类账号的处理由策略决定。

### 9.5 上线

- 只需在线升级插件到 0.1.2；不需要升级核心（线上 0.1.258 ≥ 0.1.257）。
- 测试：`quota_test.go`（时长 → key、两种窗口顺序、reset-at 与 reset-after、毫秒、缺字段、null 窗口、错误映射、查询请求构造、经 SDK 服务端调用）、`classify_test.go`（`usage_limit_reached` 与头部判满的自动禁用和观测、其他 429 原样返回、SIWC 仍为冷却）、`manifest_test.go`（只有 `codex_device` 有额度声明、窗口标签中英文、`net` 不变）。

## 10. 0.1.3：官方用量重置次数（2026-11-10，用户要求）

目标：ChatGPT 套餐会发放少量“用量重置次数”（rate-limit reset credits），每次可把账号已用满的 Codex 用量窗口立即重置一次。控制台上能查看某个 `codex_device` 账号（0.1.7 起两种类型都适用）剩余的重置次数，并由管理员手动对该账号使用一次；成功后账号立即恢复调度。仍只用于账号主人自己的订阅。

### 10.1 官方接口（openai/codex `codex-rs/backend-client` 的 `rate_limit_resets.rs`、`types.rs`）

- 根为 `https://chatgpt.com/backend-api`，鉴权头与 `wham/usage` 完全相同。~~只有 `codex_device` 能用：Sign in with ChatGPT 禁止调用 `backend-api`。~~（0.1.7 起两种类型都适用：`codex_oauth` 与设备码令牌相同。）
- `GET /backend-api/wham/rate-limit-reset-credits` → `{"available_count": int, "credits": [{"id", "reset_type", "status": "available"|"redeeming"|"redeemed"|…, "granted_at": RFC3339, "expires_at": RFC3339|null, "title": str|null, "description": str|null}]}`。
- `POST /backend-api/wham/rate-limit-reset-credits/consume`，body `{"redeem_request_id": "<uuid>", "credit_id"?: "<id>"}`（不带 `credit_id` 时后端挑下一个）→ `{"code": "reset"|"nothing_to_reset"|"no_credit"|"already_redeemed", "windows_reset": int}`。`redeem_request_id` 是幂等键：同一个 id 重复提交只扣一次（第二次答 `already_redeemed`）。
- `wham/usage` 里也有 `rate_limit_reset_credits: {available_count}`（可能缺失或为 `null`）：0.1.3–0.1.6 用它缓存次数；0.1.7 删除了 `wham/usage` 查询，不再读（见 10.6）。

### 10.2 发送方式

- 插件不联网（清单没有 `net`）：两个请求都经 `pluginsdk.SendAccountRequest` 由核心通过账号代理发出（CONTRACTS §91，URL 主机须在 `externalServices`，`chatgpt.com` 已在）。
- 头为 `backendHeaders`（`resetcredits.go`，即账号头 `accountHeaders` 加 `accept`）：`authorization: Bearer <access_token>`、`chatgpt-account-id`（凭证里有时）、`originator`、`user-agent`（账号的客户端标识，取值见第 20.2 节，默认 `sup2api` 与 `sup2api-codex/<版本>`）、`accept: application/json`，consume 另加 `content-type: application/json`。不发 `x-codex-*` 或任何伪装 Codex CLI 的头。
  - **0.7.1 起已改**（第 38.5 节）：头对齐官方 `/wham/*` 请求：`user-agent`、`authorization`、`chatgpt-account-id`（有时）、FedRAMP 时 `x-openai-fedramp: true`、`accept: */*`，consume 另加 `content-type: application/json`；不再发 `originator`。请求经核心的账号出口 → 传输桥由 `sub2api-codex-cli` 发出，辅助进程按官方顺序重排头并补 `accept-encoding: zstd,gzip`。

### 10.3 路由（`scope: admin`，新权限 `codex:reset`）

成功为 `{"data": ...}`，错误为 `{"error": {"code", "message"}}`（message “English / 中文”），请求参数错误为 400 `invalid_argument` + `details.fields`，与授权路由一致（§4）。

- `POST /reset-credits/list`，body `{"account_id": int}` → `{"available_count": n, "credits": [{"id", "title", "description", "status", "granted_at": Unix 秒, "expires_at": Unix 秒|null}]}`。
  - `credits` 按 `expires_at` 升序，`null`（不过期或时间无法解析）排最后；顺序稳定。
  - 解析宽松：未知 `status` / `reset_type` 原样透传（`reset_type` 不输出）；`title` / `description` 为 `null` 时输出空串；`granted_at` 解析失败为 0，`expires_at` 解析失败为 `null`。响应不是 JSON → 502 `upstream_error`。
- `POST /reset-credits/consume`，body `{"account_ids": [int], "credit_id"?: str}`。`account_ids` 是控制台声明式行操作的固定形状，本接口**只接受恰好 1 个**正整数 id，否则 400（field `account_ids`，code `count`）。`credit_id` 去空白，空时不发给后端。
  - `reset` / `already_redeemed` → 200 `{"outcome": "reset"|"already_redeemed", "windows_reset": n, "account_restored": bool}`。随后调用 `SetAccountAutomaticState(CLEAR)` 清除账号的自动停用与冷却（§9.4 窗口用满时设置的，核心本版起 CLEAR 也清冷却）（0.7.1 起改为先查用量、由查询决定，查询失败才发带 `clear_reason_prefix` 的 CLEAR，只清额度用满设置的那一种，其它原因的停用保留，见第 38.5 节）；CLEAR 失败只记 warn，请求仍为 200，`account_restored: false`（状态到窗口重置时刻自然解除）。
  - `nothing_to_reset` → 409 `nothing_to_reset`（未消耗次数）；`no_credit` → 409 `no_credit`。
- `POST /reset-credits/summary`，body `{"account_ids": [int, ...]}` → `{"accounts": {"29": {"available_count": 2, "updated_at": 1793491200}}}`（键为账号 id 字符串，`updated_at` 为写入缓存的 Unix 秒）。只读插件 KV、不访问 ChatGPT、不读凭证；没有缓存的账号不出现在结果里（结果可以是 `{}`）。`account_ids` 先只留正整数并去重，之后超过 `manifest.MaxAccountBatch`（500）→ 400（field `account_ids`，code `max`）。供账号列表的次数装饰器使用（列表每 10 秒刷新）。
- list / consume 共同的错误：账号不存在或不属于本插件 → 404 `account_not_found`；~~账号类型不是 `codex_device` → 400 `unsupported_account_type`~~（0.1.7 起两种类型都适用，不再有这个错误）；凭证无 `access_token` 或不是 JSON → 409 `not_authorized`（提示重新授权）；上游 401/403 → 409 `auth_rejected`（提示重新授权）；连接失败、其他非 2xx、未知 `code` → 502 `upstream_error`（带状态码和截断到 200 字节的响应片段；片段中出现的 access token 替换为 `[redacted]`，绝不回显令牌）；读账号（`Host.Account`）或发请求的宿主调用失败 → 503 `unavailable`，message 带核心给的原因。账号的代理不可用时（`GetAccount` 取不到账号的出口）也是读账号失败：回 503 `unavailable`，consume 不加锁，两个路由都不发请求。

### 10.4 锁与幂等

- consume 在每账号一把集群锁下进行（`Host.Locks`，锁名 `codex-reset:<account_id>`，ttl 90 秒（按两次发送各自的 30 秒上限再加余量；实际上核心对整个路由调用的上限也是 30 秒，两次发送都在其中结束，所以重试进行时锁不会过期），结束即释放，释放失败等 ttl 过期）：双击或两个节点同时提交时，拿不到锁的一方回 409 `busy`，不发请求。锁服务不可用 → 503 `unavailable`。
- 每次 consume 新生成一个 UUIDv4 作 `redeem_request_id`；传输失败（status 0）时用**同一个** id 重试一次，所以即使第一次其实已到达后端也只扣一次（后端答 `already_redeemed`，按成功处理）。再失败回 502，不再重试；非 0 状态码不重试。
- list 只读，不加锁、不重试。

### 10.5 manifest 与守线

- `version` 0.1.3，`hostCompat` `>=0.1.269 <0.2.0`（`SendAccountRequest`）。
- 新增 userPermission `codex:reset`（说明写明会消耗账号由 OpenAI 发放的重置次数、不可撤回），三条路由（list、consume、summary）都用它，与授权用的 `codex:manage` 分开。
- 新增宿主权限 `accounts.auto_state`（`types: own`，用于成功后 CLEAR）；`kv`（次数缓存）、`lock`、`routes.admin` 的 reason 补上本功能。读账号不需要宿主权限（插件收到自己类型的账号，§22、CONTRACTS §124；本功能最初用 `accounts.credentials`，0.2.0 删除）。控制台入口（UI 3.8，CONTRACTS §91b，`hostUICompat` `^3.8`）：`account.list.quota` 次数装饰 `CodexResetBadge`、`account.detail.tabs` 标签页 `CodexResetTab`、行操作 `reset-credit`（`POST /reset-credits/consume`，`danger`、带确认、不设 `bulk`），都要 `codex:reset` 且只对 `codex_device` 显示（0.1.7 起两种类型都适用）。
- 守线：只由管理员对单个账号手动触发，插件从不自动消耗重置次数；请求如实标 sup2api；只用于账号主人自己的订阅。
- 测试：`resetcredits_test.go`（假 chatgpt.com + 包一层 harness 宿主 fake `AccountCredentials` / `SendAccountRequest` / `SetAccountAutomaticState`）：list 解析与排序、各 `code` 与状态码的映射、传输失败重试复用同一 `redeem_request_id` 且最多两次、锁被占回 409 且不发请求、SIWC / 无令牌 / 未知账号、`account_ids` 数量不对、reset 后 CLEAR 及 CLEAR 失败仍 200、请求头含 `originator: sup2api` 且无 `x-codex-*`、错误不回显令牌、旧核心回 503；`manifest_test.go`（新权限、路由与权限对应、`accounts.auto_state` 范围）。

### 10.6 次数缓存（账号列表装饰器）

- 位置：插件 KV，namespace `reset_count`，key 为账号 id，值 `{"available_count", "updated_at"}`（0.8.7 起另带 `"ttl":0`），0.8.7 前 TTL 7 天，0.8.7 起不过期，读写统一经 `internal/account/account_cache.go` 的 `accountCache`（第 57 节）。
- 写入：`/reset-credits/list` 成功时用应答的 `available_count` 写入。0.1.3–0.1.6 还在 `ParseQuotaResponse` 解析 `wham/usage` 时写入，0.1.7 随查询一起删除（第 13 节），所以次数只由 list 刷新、由 consume 删除。0.7.1 恢复查询后（第 38 节），`wham/usage` 应答带 `rate_limit_reset_credits.available_count` 时也写入。
- 失效：consume 得到 `reset` / `already_redeemed` 或未知 `code`（可能已扣）后**删除**该账号的缓存键，而不是写“原数 − 1”（原数可能已过时，`already_redeemed` 也未必是这次扣的），也不为此再调一次 list（多一次上游请求）。装饰器在下次打开明细（list）后恢复显示。`nothing_to_reset` / `no_credit` 不动缓存。
- KV 写失败只记 warn：不让 list / consume 失败。
- summary 一次批量读（`pluginsdk.KVGetMany`，CONTRACTS §93）取全部账号的缓存；一次至多 500 个账号，在批量读 512 个键的上限内。单个值解不开的只略过该账号（记 warn）。批量读失败时 0.8.6 及以前答 200 空结果（控制台据此删掉已显示的次数），0.8.7 起答 503，控制台保留原值（第 57 节）。账号删除或管理员保存凭证时删除该账号的缓存（第 57 节）。
- 测试：`resetcache_test.go`：summary（去重与非正整数过滤、缺失账号不出现、500 个通过、501 个 400、请求体不是 JSON、一次 summary 只有一次批量读、缓存值解不开时只略过该账号、KV 失败 503（0.8.7 前为 200）、不发上游请求）、list 写入与 consume 后删除（拒绝的 consume 不删，KV 失败不影响 consume）。

## 11. 0.1.4：权限加固（2026-11-13，随核心权限加固发布）

功能与上游协议不变，只改授权相关行为；版本在期 4 T84 统一升级（[DESIGN-2026-11-12-AUTHZ-HARDENING.md](DESIGN-2026-11-12-AUTHZ-HARDENING.md)“期 4 T84”）。

- **`hostCompat` `>=0.1.286 <0.2.0`**：`defaultRoles` 显式写出（旧核心把省略与 `[]` 混淆）和路由的 `accounts` 声明都需要权限加固后的核心（0.1.286）。
- **路由的账号范围（T25）**：`POST /reset-credits/list` 声明 `{"action":"update","from":["body:account_id"]}`，`POST /reset-credits/summary` 声明 `{"action":"read","from":["body:account_ids"]}`，核心按调用者对这些账号的范围放行（只有自己创建的账号的角色操作他人账号回 404，CONTRACTS §21）；`/reset-credits/consume` 不声明，由 `ui.accountActions` 推断为 `update` + `body:account_ids`。持有 `codex:reset` 但没有任何范围的 `account:update` 的角色调用 list / consume 由 200 变为 403。
- **默认角色（T58）**：`codex:manage`、`codex:reset` 声明 `defaultRoles: ["admin", "operator"]`。新安装时授给这两个内置角色；已安装的库不回填（D9），升级时若新授予需要同意（敏感权限或授给 user、自定义角色），codex 作为内置插件会暂缓这些授予，由超管在插件页确认（P4C；授给内置角色只有超管能确认）。
- **授权会话绑定发起人（T42）**：设备码与 Sign in with ChatGPT 的会话改用 `pluginsdk.SaveCallerSession` / `LoadCallerSession` / `UpdateCallerSession`，存 `{"uid", "v"}`。他人拿到 `session_id`：设备码轮询回 200 `expired`（与会话不存在相同），SIWC `exchange` 回 404 `session_expired`。升级或回滚时进行中的授权会话（不超过 15 分钟 / SIWC 会话有效期）需重新发起。重置次数缓存不是会话，改名 `loadCached` / `saveCached`，行为不变。
- **账号类型（T26）**：`codex_device`、`chatgpt_siwc` 声明 `upstreamFields: []`（没有可改的上游地址），控制台据 `custom_upstream=false` 不显示上游地址字段。
- **访问密钥（S4）**：`plugin.codex:codex:manage` 与 `plugin.codex:codex:reset` 可以加入访问密钥的权限；`consume` 会花掉 OpenAI 发放的次数，不可撤销，授给密钥前确认用途。
- 回滚：装回 0.1.3（核心回滚时随之回滚）；会话格式不兼容，进行中的授权需重新发起。

## 12. 0.1.6：默认模型换成上游现有模型（2026-11-17，用户要求）

- 用户反映内置模型和上游对不上，`gpt-6-astra` 请求在账号模型里没有它时被调度拒绝（`model_not_served`，503）。在 ec2pool 测试实例上对 Sign in with ChatGPT 账号获取模型（`GET /v1/models`，`visibility=="list"`）得到：`gpt-5.6-luna`、`gpt-5.6-sol`、`gpt-5.6-terra`、`gpt-6-astra`、`gpt-6-luna`、`gpt-6-sol`、`gpt-6.1-sol`、`gpt-6.1-terra`。两种账号类型的 `defaultModels` 都换成这 8 个（新到旧），`DefaultTestModel` 由已不在列表里的 `gpt-5.1-codex-mini` 改为最便宜的 `gpt-6-luna`。`codex_device` 没有在线模型列表，沿用同一份；测试实例上没有设备码账号，未单独核实。
- 生图（2026-11-18 改写）：上面这条 400 是已删除的 Sign in with ChatGPT（`chatgpt_siwc`，经 api.openai.com，第 14.3 节）账号的结果，不适用于现在的两种账号类型。Codex 后端的账号（设备码 `codex_device`、授权码 `codex_oauth`）**可以**经 Responses 的 `image_generation` 工具生图：2026-11-18 在设备码账号上实测流式、非流式都拿到图（授权码账号走同一上游，未实测）。上游的生图模型是 `gpt-image-2-codex`（应答 `tools` 回显里给出，请求没写 `model` 时也有）；Free 套餐不能用；生图消耗订阅额度比普通对话快（官方说法 3–5 倍）。生图工具的 token 计入这条请求自己的用量，按客户请求的模型的价格计（CONTRACTS §17.2、§118.10），插件不用改；`gpt-image-2-codex` 只是上游实际用的模型名，不参与计价，不需要价格。已知限制：官方 Codex 客户端 2026-07 起改为调用 Codex 后端的 `/images/generations` 专用接口生图，网关没有这个端点，用这条路径的客户端生图不经过我们。两种账号类型的 `endpoints` 仍只有 `responses`、`responses_websocket`；0.2.0 起经 `adapted` 由核心转换服务 `/v1/images/*`（第 21 节，CONTRACTS §121）。
- 计费为 0 的根因不在插件：上游 SSE 标成 `application/json`，由核心按正文嗅探修复（CONTRACTS §104.1）。

## 13. 0.1.7：用量窗口以响应头为准（2026-11-17，用户要求）

用户要求“以响应头为准，不要乱加兜底”“429 + 响应头判断”。本节取代 §9.2–9.4（以及 §9.1 中按 ±5% 容差定 key、`reset-after-seconds`、`wham/usage` 的内容）。

> **0.7.1 推翻了本节“删除 `wham/usage` 查询”的部分**（用户 2026-12-07 在讨论串 #32 确认，见第 38 节）：手动刷新与用了重置次数后会查 `wham/usage`。窗口仍以响应头为主要来源，判满与 `ClassifyError` 的规则不变。

- 协议事实（openai/codex `codex-rs/codex-api/src/rate_limits.rs`）：`x-codex-{primary,secondary}-used-percent`（百分比）、`-window-minutes`、`-reset-at`（Unix 秒），没有别的。哪个槽位是 5 小时、哪个是周不固定。
- manifest（两种类型，声明相同，`manifest_test` 断言）：`quota` 改为声明这 6 个头，每个槽位一条，用 `windowMinutes` 按窗口时长命名（CONTRACTS §105：300 → `5h`，10080 → `7d`，其他时长为 `<n>d` / `<n>h` / `<n>m`，没有容差；同一响应两个槽位同名时保留用得多的）；`windows` 保留 5 小时 / 周的标签；删掉 `query`、`autoRefresh`。核心的被动采样（CONTRACTS §44.3）在每个 2xx、429 HTTP 响应、每次 WebSocket 握手（101 或被拒的状态）和每个带 `headers` 对象的 WebSocket 错误事件（CONTRACTS §105）上读这些头，所以窗口随每个响应更新；WebSocket 会话里的 `codex.rate_limits` 事件当时不读（0.2.5 起读，见第 25 节、CONTRACTS §142）。没有了主动查询，控制台点击用量只重新读取快照（用量随账号的下一次请求更新）；核心按旧声明建的查询计划因声明里没有 `query` 而跳过。
- 删除 `wham/usage` 查询：`BuildQuotaRequest`、`ParseQuotaResponse` 及其解析、按时长定 key 的容差、窗口合并、`reset-after-seconds` 处理全部删除，插件不再实现 `pluginsdk.QuotaReader`（SDK 对查询调用回 `Unimplemented`）。`backendHeaders` 只剩重置次数接口在用，移到 `resetcredits.go`。
- 头名只写在 manifest：`main.go` 把嵌入的 manifest 传给 `codex.New(manifestJSON)`，插件读出 `codex_device` 的 `quota.headers`，`ClassifyError` 用这份声明调 `manifest.ReadQuotaHeaders`（与核心采样同一个函数）；manifest 里没有这份声明时插件启动失败。
- `ClassifyError`：
  - 窗口用满：状态 429，且响应头里某个窗口（任何时长都算，不只 5 小时 / 周）用量 ≥100% 并有晚于现在的重置时刻。此时 `FAILOVER`，`automatic_state = DISABLE`、`until_unix` 为这些已满窗口中最晚的重置时刻（限定在 7 天内），冷却到同一时刻作为核心不能自动禁用时的后备，reason `Codex usage limit reached until <时间> (x-codex window reset)`。到点由核心自动恢复（CONTRACTS §69）。第 46 节（2026-12-17）起禁用不再限定在 7 天内，最长 365 天（冷却仍限定在 7 天内），并且错误体为 `usage_limit_reached` / `spend_limit_reached` 的 429 另按错误体的重置时刻处理。
  - 只看响应头：不再读错误体的 `resets_at` / `resets_in_seconds`，不用 `retry-after`，没有 5 分钟默认值。（错误体为 `usage_limit_reached` 的 429 已被第 46 节改回读错误体并有默认时长；其他 429 仍只看响应头。）窗口满但没有重置时刻（或重置时刻已过）→ 当作普通 429，原样返回客户端。
  - 删除“错误 type/code 为 `usage_limit_reached`（任何状态码）即算用满”：只有这个错误体、没有满窗口的头 → 原样返回客户端。上游错误码仍作为 `client_error_code` 返回（type `usage_limit_reached` 照旧当作 code）。
  - 不再在 `ClassifyErrorResponse.quota` 里附窗口：429 的头由核心自己采样。
  - 其他 429 → `RETURN_TO_CLIENT`，不冷却、不禁用；其他状态码从不因窗口头禁用。401、403、5xx、传输错误的规则不变。
  - Sign in with ChatGPT（`chatgpt_siwc`）整体删除（同期另一项改动），它的错误规则（`subscription_sharing_*`、`chatpass_v2_*`）随之从 `ClassifyError` 删除。
- 重置次数缓存（§10.6）不再由用量查询写入，只由 `/reset-credits/list` 成功时写入、consume 后删除。
- 重置页（`CodexResetTab`）使用重置后不再请求 `GET /accounts/:id/quota?force=true`（核心不再查询，只会返回仍是 100% 的快照），只重新读取重置列表；`windows_reset > 0` 时在本页把用量标为待更新（不再显示“已用满”），提示“用量会在账号下一次请求后更新”。
- `version` 0.1.7，`hostCompat` `>=0.1.297 <0.2.0`（`windowMinutes` 随核心 0.1.297 发布，旧核心因缺 `key` 拒绝安装）。宿主权限 `accounts.credentials`、`net` 的说明去掉“用量查询”。
- 测试：`quota_test.go`（manifest 的声明经 `ReadQuotaHeaders` 在两种槽位顺序下都得到 `5h` / `7d`；判满：任一窗口满且有未来重置时刻、取最晚、无重置时刻或已过、未满、没有时长头；manifest 缺声明时启动失败）、`classify_test.go`（429 满窗口 → 禁用到最晚重置并冷却到同一时刻；满但无 `reset-at`、未满、没有头、只有 `usage_limit_reached` 错误体 → 原样返回；200 / 503 / 401 带满窗口头不禁用；不附 `quota`）、`manifest_test.go`（两种类型声明相同的 `windowMinutes` 头、没有查询）；核心 `websocket_test.go`（WebSocket 错误事件的 `headers` 交给分类与采样）。

## 14. Sign in with Codex（2026-11-17，用户要求）

用户要三种 ChatGPT 登录方式，随后改为只保留两种：“Device Code”（`codex_device`）与新增的“Sign in with Codex”（`codex_oauth`）；Sign in with ChatGPT（`chatgpt_siwc`）整体删除。插件版本号不在本改动里升（同期另一项改动统一升到 0.1.7）。

### 14.1 协议（与旧版 Sub2API `backend/internal/pkg/openai/oauth.go` 及其服务代码一致）

- Codex CLI 的浏览器登录：公开客户端 `client_id = app_EMoamEEZ73f0CkXaXp7hrann`（与设备码相同），授权码 + PKCE（S256），没有动态客户端注册。
- 授权地址 `https://auth.openai.com/oauth/authorize`，参数：`client_id`、`response_type=code`、`redirect_uri=http://localhost:1455/auth/callback`（Codex 客户端登记的回调，必须是 `localhost`）、`scope=openid profile email offline_access`、`state`、`code_challenge_method=S256`、`code_challenge`，以及 Codex CLI 同样带的 `id_token_add_organizations=true`（id_token 带上工作区信息）、`codex_cli_simplified_flow=true`（只走 ChatGPT 授权页，不进入 API 组织设置）。旧版还会发的 `originator` 等 Codex 标识不发。
- 服务器不在本地：浏览器最后跳到 `localhost:1455/auth/callback?...` 打不开，运营者把地址栏完整网址粘回表单（解析与原 SIWC 相同：完整网址、无 scheme、只有查询串、片段都接受）。
- 换令牌：`POST https://auth.openai.com/oauth/token`，form：`grant_type=authorization_code`、`code`、`redirect_uri`（同上）、`client_id`、`code_verifier`。与设备码登录的最后一步完全相同（只有 `redirect_uri` 不同），代码共用 `redeemCode`。
- 得到的令牌与设备码登录相同：上游 `chatgpt.com/backend-api/codex/responses`、`chatgpt-account-id` 取自 id_token、刷新用同一个 Codex 客户端（`POST /oauth/token` JSON，scope `openid profile email`，`refresh.go`）、`x-codex-*` 用量头、429 处理、官方重置次数都一样。插件里两种类型没有任何分支，只在 `knownType` 里一起列出。

### 14.2 插件改动

- manifest：新账号类型 `codex_oauth`（`authMethodLabel` “Codex”（0.1.8 起，原 “Sign in with Codex”），表单、敏感字段、设置字段、`refresh`、默认模型、`requestFields`、`streamOnly` 与 `codex_device` 相同）；额度用 `quota.headers` 按 `windowMinutes` 从每次应答的 `x-codex-primary-*` / `x-codex-secondary-*` 头命名窗口（CONTRACTS §105），窗口标签与 `codex_device` 相同；`codex_device` 的 `authMethodLabel` 改为 “Device Code”（中文 0.1.8 起为“设备码”）。路由 `POST /auth/codex/start`、`POST /auth/codex/exchange`（`scope: admin`，`codex:manage`）。重置次数的两个 UI 插槽与行操作的 `accountTypes` 加上 `codex_oauth`。宿主权限说明改为设备码与 Sign in with Codex。
- 会话：KV namespace `codex_session`，`{state, code_verifier}`，30 分钟，绑定发起人（`SaveCallerSession`，他人或过期都回 404 `session_expired`）。exchange 的错误码沿用原 SIWC：`invalid_callback`、`state_mismatch`、`access_denied`（结束会话）、`authorization_failed`（400），`session_expired`（404），`upstream_unavailable`、`token_exchange_failed`（502）。
- 表单：`SiwcFlow.vue` 改为 `OAuthFlow.vue`（生成链接 → 新窗口打开 → 粘贴 `localhost:1455` 回调网址 → 换取），重新授权走同一流程；文案 `oauth.*`。

### 14.3 删除 Sign in with ChatGPT（`chatgpt_siwc`）

- 删掉账号类型、`/auth/siwc/*` 路由、动态客户端注册（`dynamic_agent_client`、`ext_agent_host_id`、`resource`、`nonce`、`chatgpt.tokens.use.direct` scope 检查）、`api.openai.com` 上游与模型列表（`BuildModelsRequest` 不再实现，两种类型都用 manifest 默认模型）、SIWC 的刷新分支、凭证字段 `client_id` / `ext_agent_host_id` / `scopes`、`externalServices` 里的 `api.openai.com`。上文 §2.2、§4 中 SIWC 的路由与凭证、§6–§9 中 SIWC 的行为、§12 中 SIWC 的模型核实都只是历史记录。`classify.go` 里 SIWC 的错误码规则由同期另一项改动删除。
- 不留兼容代码：已有的 `chatgpt_siwc` 账号必须在升级前手动删除；升级后插件不认识该类型（`ValidateCredentials` 回 `account_type unsupported`，上游与刷新回 `FailedPrecondition` / `InvalidArgument`）。

### 14.4 测试

- `oauth_test.go`：start 的授权地址参数与 KV 会话（verifier 对得上 challenge、绑定用户 1）、exchange 成功（换令牌表单、凭证与设备码相同）、会话用后即删、只粘查询串、state 不符 / access_denied / 其他错误 / 无 code / 空、错误后会话保留与拒绝后删除、令牌端点拒绝 / 无 access_token / 连不上；他人会话。`upstream_test.go`、`refresh_test.go`、`resetcredits_test.go`：`codex_oauth` 与 `codex_device` 的上游请求、刷新、重置次数相同；无模型列表。`manifest_test.go`：两个类型、标签、`codex_oauth` 的额度头、路由、插槽与行操作覆盖两种类型、`externalServices`。UI：`CodexAuthForm.spec.ts`（Sign in with Codex 流程、编辑与重新授权）、`flow.spec.ts`、`messages.spec.ts`。

## 15. 0.1.9：设备码授权引导与复制验证页链接（2026-11-17，用户要求）

- 设备码流程（`DeviceFlow.vue`）在说明下方常驻一条提示：设备码要先在 ChatGPT 设置 → 账户安全与登录（Security and login）→ 应用安全（App security）里打开“为 Codex、Excel、PowerPoint 和 Word 启用设备代码登录”（Enable device code sign-in for Codex, Excel, PowerPoint, and Word），企业工作区需管理员允许；链接 `CHATGPT_SECURITY_URL`（`flow.ts`，`https://chatgpt.com/settings/security`）只是页面上的外链，插件不请求它，不进 `externalServices`。原先只在失败时出现的 `device.notEnabled` 提示删除。
- 验证页面链接旁加图标复制按钮（`SCopyButton`，与 Sign in with Codex 的授权链接同样式）。
- 中文账号类型名称在“·”前补空格，与控制台去重插件名前缀的规则（`插件名 + ' · '`）一致。

## 16. 0.1.10：按会话固定上游提示缓存（2026-11-17，用户要求）

- 现象：ec2pool 上 Codex CLI 的同一会话 22 条请求全走同一账号、粘性全部命中，缓存读却只有 0、5632（系统提示与工具）或停在约 15.6 万（早先某轮的长度），账号当日命中率 26.7%。判断是 Codex 后端按会话把提示缓存放在某台机器上，请求不带会话时每轮随机落点。插件原先不转发任何客户端头、也不发会话头；旧 sub2api 对 Codex 账号用 `prompt_cache_key` 按 API Key 隔离后生成 `session_id` / `conversation_id`。这是从数据推断的，上线后以命中率对比确认。
- 做法：manifest 两个账号类型的 `requestFields` 加 `prompt_cache_key`。`BuildUpstreamRequest`（HTTP 与 WebSocket 握手）在它是非空字符串时加头 `session_id` 和 `conversation_id`，值相同：`sha256("<api_key_id>:<prompt_cache_key>")` 取前 16 字节排成 UUID（version 8）。同一 Key 的同一会话每轮相同；不同 Key 即使 `prompt_cache_key` 相同也不同；不回显客户端原值。没有该字段、空串或非字符串时不发。客户端自己的 `session_id` 等头仍不转发。
- 会话键与核心内置粘性规则 `openai-prompt-cache-key` 同源，所以同一会话既固定账号，也固定上游缓存。这两个头只是缓存路由，不是客户端标识：`originator`、`user-agent` 仍如实写 sup2api，不发 `x-codex-*`。
- 测试：`upstream_test.go` 的 `TestBuildUpstreamRequestSession`（HTTP/WS 同值、同 Key 同会话稳定、换 Key 或换会话不同、不含原值、不用客户端头、缺失/空串/非字符串不发）；`manifest_test.go` 的 `requestFields` 与 gjson 查询。

## 17. 0.1.11：默认模型加上 gpt-6.2（2026-11-18，用户要求）

- 两种账号类型的 `defaultModels` 最前面加 `gpt-6.2-astra`、`gpt-6.2-sol`（新到旧，排在 `gpt-6.1-sol` 前），其余不变；openai 0.4.3 的 API Key 账号默认模型同样加在最前。价格不在插件里，未改动。
- 依据：ec2pool 测试实例上两个 `codex_device` 账号（id 2、3）已由管理员手动加上这两个模型；经临时 Key 各发一次流式 `/v1/responses`，上游都正常完成（`response.completed`，`model` 分别为 `gpt-6.2-astra`、`gpt-6.2-sol`）。设备码账号没有在线模型列表，`gpt-6.2` 其他后缀（如 luna、terra）在测试实例与线上都没有价格、也没有账号用到，未加。
- 已有账号的模型列表不变，要用新模型请在账号上手动添加。`DefaultTestModel` 仍为 `gpt-6-luna`。

## 18. 0.2.0：转发 V2（2026-11-18，需核心 ≥0.1.304；开发中编号 0.1.12，未发布）

核心与全部平台插件改成一条请求路径（CONTRACTS §112），codex 随之改写，行为对客户端不变：

- 插件拿到完整请求体，在 `BuildUpstream` 里用 `sdk/pluginsdk/jsonedit` 改写（第 4 节列的几项），交回最终字节；插件不写 `Execute`，SDK 用 `ExecuteDefault` 跑它。原来的“清单声明请求字段 + 补丁”、每请求最多 256 个 system → developer 改写的上限、字符串 input 超过插件 gRPC 接收上限（4 MiB）就失败的限制都没有了。
- 清单删掉 `platform.execute.v1` 和两个账号类型的 `requestFields`；`session_id` / `conversation_id` 改从请求体的 `prompt_cache_key` 算（算法不变）。
- 不再写执行记录：以前每个 codex 请求在 `plugin_executions` 写三次、插件崩溃会切断在途的流；现在核心在 `Execute` 返回后才发请求，插件崩溃或重启不影响在途的流。
- 插件的头全部保持权威头，运营方的请求头透传和覆盖改不了它们（与改写前相同）。
- 两个账号类型在清单里写 `"passHeaders": []`：核心不交给插件任何客户端请求头（插件本来就丢弃它们、自己写出发送的每个头）。以前没写这个字段，核心把 openai 平台的整份列表交给插件；中间版本只列 `user-agent`。上游收到的请求没有变化。
- 测试：`internal/codex/execute_test.go`（两种类型、HTTP 与 WebSocket 的改写，经假宿主的一次中继），`execute_test.go` 的 `TestExecuteSession`（会话头），`TestConformance` 调一致性套件（两种类型的 HTTP 请求、WebSocket 一轮，以及核心对只流式类型发出的非流式形式：`meta.stream` 为假、请求体的 `stream` 为真）。`authorization`、`chatgpt-account-id` 是凭证头，其余头按已发布插件的约定声明为权威头；11 条全部通过，没有例外。

## 19. 0.2.0：授权请求走账号表单选的代理（2026-11-18，所有者要求“账号授权时的第一次换令牌不走代理：修复bug”，需核心 ≥0.1.304、界面包 4.0（`hostUICompat` `^4.0`））

通用机制见 CONTRACTS §117 与 [DESIGN-2026-11-18-ACCOUNT-PROXY-TICKET.md](DESIGN-2026-11-18-ACCOUNT-PROXY-TICKET.md)。

- 现象：账号配了代理（本机 IP 到 OpenAI 不通或会被风控），但设备码申请、轮询和两种登录的换令牌是插件用自己的 `http.Client` 直连 `auth.openai.com`，从服务器本机 IP 出去。账号建好后的上游、刷新（`BuildRefreshRequest`，核心按账号 `proxy_id` 发）、重置次数（`SendAccountRequest`）一直走账号代理，不受影响；vertex 的刷新同样由核心经账号代理发。
- 现在：`CodexAuthForm` 收到编辑器的 `proxyTicket`，两种登录的每次调用（开始、每次轮询、换令牌）之前都调它现取一张票据（表单此刻的代理选择：已有代理、粘贴的代理串、不用代理）放进请求体；插件用这次调用的票据（`pluginsdk.RouteProxyTicket`），授权会话里不存票据。四类请求（`/api/accounts/deviceauth/usercode`、`/api/accounts/deviceauth/token`、两种登录的 `/oauth/token`）都改成 `pluginsdk.Fetch` 带这次调用的票据，核心解开票据、确认是同一个管理员、复查他能用这个代理后从代理发出。授权开始后改了代理，不中断、不用重新授权，下一次轮询或换令牌就走新代理（2026-11-19 所有者：“代理修改了，后面的请求都用新的代理走就行了呀，重新授权干嘛呢？”；最初的做法是开始时取一张存进会话，见 CONTRACTS §117.2）。
- 发给 OpenAI 的内容不变：方法 POST、路径、请求头（`Content-Type`、`Accept: application/json`、`User-Agent: sup2api-codex/<版本>`、`Originator: sup2api`）和请求体逐字节相同（`oauth_proxy_test.go` 钉住），变的只有出口。`User-Agent` 里的版本取自代码常量 `Version`（与清单一致），所以相对线上的 0.1.11，0.2.0 发出的授权、上游、刷新、重置次数请求都带 `User-Agent: sup2api-codex/0.2.0`（原为 `sup2api-codex/0.1.11`），这是版本号本身的变化。
- 错误：传输失败（核心发了但连不上）与以前一样：开始、换令牌回 502 `upstream_unavailable`，轮询回 `pending` 下次再问。核心拒绝发送（票据不是这个管理员的、权限被收回、代理被删）是新的 400 `proxy_refused`（开始、换令牌），轮询回 `pending`，`message` 是拒绝原因（会话照常按 `expires_at` 过期）。请求没有到 OpenAI，设备码、授权码都没用掉，所以**会话保留**：代理改好后，下一次轮询或再提交一次回调就带着新票据发出；只有设备码登录批准之后的换令牌例外（会话已随批准删除），轮询回 `error` 并提示检查代理后重新开始（§4）。界面：换令牌的 `proxy_refused` 显示为普通错误（不提示重新生成链接），再点“完成”即可；设备码界面把 `pending` 带的 `message`（核心拒绝的原因、暂时连不上 OpenAI）显示在等待区的提示里并照常轮询，下一次没有 `message` 的 `pending` 清掉提示；每次轮询前取票据时表单代理不可用（取票据抛错），同样把原因显示为提示、按原节奏继续轮询，不计入连续失败次数（这是表单代理的问题，不是网络抖动），代理改好后同一个设备码继续完成；轮询照旧在设备码到期时停止（2026-11-19 审查）。OpenAI 的回答（设备码过期、授权码无效等）照旧处理。
- 删除：插件自己的 `http.Client`、20 秒 `authTimeout`、1 MiB 读上限；清单的 `net`（沙箱不再让插件联网）。轮询锁的 ttl 原来写成 `2*authTimeout+10s`，改成同值的 50 秒。
- 清单：`hostUICompat` `^3.20`（`proxyTicket`；同一批里界面契约升到 4.0，现为 `^4.0`），`hostCompat` 仍是 `>=0.1.304 <0.2.0`（同批核心），版本是未发布的 0.2.0（与第 18 节同一个版本）。
- 测试：`oauth_proxy_test.go`（四类请求都是带票据的取回、方法 URL 请求头请求体与以前相同、到达 OpenAI 的头没有代理的东西；开始、轮询、换令牌各用不同的票据，每个请求带的是自己那次调用的；缺票据、没有调用者、核心拒绝时开始/换令牌的 `proxy_refused` 与轮询带原因的 `pending`，以及拒绝后会话仍在、改好后同一会话完成）、`oauth_test.go`（原有流程改为经假宿主的取回）、`manifest_test.go`（没有 `net`）；界面 `CodexAuthForm.spec.ts`（开始时要票据并放进请求体、要不到时显示原因且不发请求；开始后换一张票据，轮询和换令牌的请求体带新的；换令牌的 `proxy_refused` 不提示重新生成链接；轮询的 `pending` 带消息时显示提示并继续轮询、之后完成；轮询前取票据抛错时显示提示、不进 `error`、之后成功）。

## 20. 0.2.0：上游会话 id 以账号 id 加盐；User-Agent 与 originator 可自定义（2026-11-18/19，审计结论，所有者决定；无迁移，版本仍是未发布的 0.2.0）

审计发现两点，所有者的决定：会话 id“加上盐进行适配”，盐“直接根据账号的 id 来做”；User-Agent / originator“这个不管，但是账号上可以自定义，然后插件的设置中也可以自定义”。

### 20.1 会话 id 以账号 id 加盐

- 问题：`session_id` / `conversation_id` 原来是 `sha256("<api_key_id>:<prompt_cache_key>")`，而 `prompt_cache_key` 原样在请求体里发给上游；上游枚举小整数就能反推出我们内部的 API Key 编号。
- 所有者决定“直接根据账号的 id 来做盐”（2026-11-19；此前的集群随机盐与以邮箱做盐两种方案都没有采用）。现在：`sha256("<账号 id>:<api_key_id>:<prompt_cache_key>")`，取前 16 字节排成 UUID（version 8）。账号 id 是核心里这个账号的编号（`ExecuteRequest.account.id`，HTTP 与 WebSocket 都由 `BuildUpstream` 从同一处读），不是发给上游的 `chatgpt_account_id`；两个编号都是十进制整数，用 `:` 隔开，各部分不会混淆。账号 id 只作哈希输入，不出现在请求里。没有可用的 `prompt_cache_key` 时照旧不发。
- 结果：同一账号上同一 Key 的同一会话每轮相同；**标识随账号不同**，同一个客户 Key 的同一会话换到另一个 ChatGPT 账号时（换号、粘性失效）标识会变，新账号上的上游提示缓存从头开始；升级后每个会话的标识变一次。
- 局限（照实写）：账号 id 和 API Key 编号都是小整数，上游若知道算法，同时枚举两者仍能对上，盐只是把要枚举的范围扩大到两个编号的组合。

### 20.2 User-Agent 与 originator

- 取值（每个头各自）：账号凭证里的 `user_agent` / `originator` → 插件设置的 `user_agent` / `originator` → 内置 `sup2api-codex/<版本>` / `sup2api`。空字符串（去掉首尾空白后）表示不自定义，沿用上一级。只在 `agent.go` 一处解析（`Plugin.agent`），用在账号建好后发往 OpenAI 的全部请求：转发（HTTP 与 WebSocket 握手）、账号测试（`BuildTestRequest`）、令牌刷新（`BuildRefreshRequest`）、重置次数（`SendAccountRequest`）。
- 授权请求（设备码申请与轮询、两种登录的换令牌）用账号表单此刻填的值（2026-11-19 审查判定必须改，原先只用插件设置的值）：授权时账号还没保存，值只在表单里，所以和代理票据一样，界面每次调用授权路由都把表单当前的 `user_agent`、`originator` 放进请求体（`host.ts`，`flow.ts` 的 `agentOf`），插件在这次调用里按 `Plugin.agent(credentials{UserAgent, Originator})` 解析（`oauth.go` 的 `readCall` / `routeCall`），不存进会话；授权中途改了这两个值，下一次轮询或换令牌就用新值。表单留空时照常落到插件设置和内置值。新建和编辑已有账号时的重新授权相同。路由里的校验复用 `ValidateCredentials` 对这两个字段的检查（`credMap.agentError`），没有另加限制。
- 账号上：凭证的两个普通字段（不在 `sensitiveFields`，编辑时原样显示；不在 `settingsFields`，所以和令牌一起进 `credentials_json`，刷新、测试、重置读到的都是它）。`ValidateCredentials` 只做格式校验：必须是字符串、不能含控制字符（水平制表符除外，与发送前的检查相同）。原生表单 `CodexAuthForm` 多一块“客户端标识”，两个输入框，新建和编辑都有；重新授权保留它们（`mergeCredentials` 只替换令牌字段，`withAgent` 在“重新授权”撤回时保留表单里改过的值）。原生表单的凭证控制台不会自动渲染，所以这两个输入框写在插件的表单里；账号的 `extensionsSchema` 控制台没有渲染（没有组件读它），值存进账号设置、不进 `credentials_json`（`account/creds.go` 把扩展键从凭证里拿掉），所以没有用它。
- 插件设置：清单 `ui.settings`（`mode: "native"`，组件 `CodexSettings`，在插件详情页的“设置”标签里显示；没有密钥，`secrets` 写 `[]`（不写则核心全部遮蔽））；两个字符串，默认空，界面规则只拒绝控制字符（水平制表符除外）。保存前核心调用插件的 `ValidateSettings`，与 `Configure` 共用 `checkSettings`（`agent.go`）：只接受这两个键（其他键报 `unknown`），值必须是字符串，去掉首尾空白后按账号的同名字段检查（`credMap.agentError`）。去掉空白改变了某个值时 `ValidateSettings` 交回裁剪后的设置，核心存的就是它（例如提交 `"UA/1\n"` 存 `"UA/1"`），与 `ValidateCredentials` 交回规范化的凭证一致。`Configure` 同样去掉首尾空白后保存在进程里，各节点各自收到。（2026-11-19 前是 schema 表单 `forms/settings.*.json`。）
- 现有机制查过，不能直接满足：账号请求头覆盖（CONTRACTS §108）和参数覆盖（§84）只作用在转发上，而 codex 的头全部是权威头（§112.4，所有者定的例外），覆盖改不了；刷新、测试、重置次数、授权这些请求核心按插件交回的头原样发送，不套覆盖。
- 内置默认值、请求头黑名单没有改。

### 20.3 测试

`execute_test.go`（会话头按账号 id 计算：同一账号同输入稳定、另一个账号 id 结果不同、与不加盐的旧值不同、请求的头、体、URL 都不含账号 id）、`agent_test.go`（六种组合下转发 HTTP 与 WebSocket、测试、刷新、重置次数的两个头；授权的设备码申请、轮询、两种登录的换令牌用路由调用带的表单值，六种组合同样成立；表单值不是字符串或含控制字符时四个路由都回 400 且不发请求；设置不是对象时拒绝）、`upstream_test.go`（两个字段的格式校验）；界面 `CodexAuthForm.spec.ts`（编辑时显示并写回凭证、新建时就有；两种登录的每次调用都带表单当前的值，中途改了下一次调用带新值；重新授权带账号已有的值）、`flow.spec.ts`（`withAgent`、`agentOf`、重新授权保留）。

## 21. 0.2.0：经核心转换服务 OpenAI 生图接口（2026-11-19，所有者要求“Codex 要兼容 OpenAI 的生图协议去转成 response 生图”；需核心 ≥0.1.304；版本仍是未发布的 0.2.0；设计见 [DESIGN-2026-11-18-CODEX-IMAGES.md](DESIGN-2026-11-18-CODEX-IMAGES.md)，契约见 CONTRACTS §121）

### 21.1 清单

- （当时的写法，0.4.0 起被第 35 节取代）两种类型的 `openai` 平台加同平台适配声明：chat 一项不带选项（chat 适配从核心的隐式规则改为显式声明），两个生图端点各带 `{"model": "gpt-6-luna"}`（驱动 `image_generation` 工具的对话模型，插件常量 `ImageChatModel`，与清单同值，清单测试钉住）。
- `defaultModels` 末尾只加 `gpt-image-2`：Codex 后端只有一个生图模型 `gpt-image-2-codex`，工具里写什么名字都按它出图；不要把 2.5、2.6 等名字加进 codex 账号。
- 描述里写明经核心转换提供 `/v1/images/generations`、`/v1/images/edits`，生图模型写 `gpt-image-2`。

### 21.2 请求与上报的模型

核心把生图请求转成 Responses（顶层 `model` 是驱动模型，客户端模型在 `tools[0].model`，CONTRACTS §121.2）后交给插件，`BuildUpstream` 照常改写（`store: false`、补 `instructions`、删不支持字段）。`meta.client_protocol` 是 `openai.images`（生图与改图）时插件不上报上游模型（`upstreamModel` 返回空串）：请求体顶层的 `model` 是驱动模型，上报了会覆盖核心从应答读到的回显生图模型（`gpt-image-2-codex`）；使用记录的上游模型按所有者“上游返回什么就是什么”记回显（CONTRACTS §121.4）。

### 21.3 账号测试（CONTRACTS §122.3）

`BuildTestRequest` 取 `protocols` 里第一个 `openai.responses`、`openai.chat`、`openai.images`：前两者发原来的流式 `ping`；`openai.images`（核心只在测试带了模型名时才给，排在原生协议之后，CONTRACTS §122.2）发转换后的最小生图请求——顶层 `ImageChatModel`，`tools: [{"type":"image_generation","model":<被测模型>,"output_format":"png","quality":"low"}]`，`tool_choice` 强制工具，一条用户消息“a small white dot”，`store: false`、`stream: true`；`usage_protocol` 报 `openai.responses`，`model` 报被测模型。会真实出一张图、消耗订阅额度。空列表发 `ping`；列表不空而没有这三个协议时回 `FailedPrecondition`（与 `standard` 库相同）。

### 21.4 测试

清单测试（适配声明与唯一的生图默认模型；0.4.0 起钉住的是建议的协议与转换选项，第 35 节）、`execute_test.go` `TestExecuteImagesReportNoModel`（两个生图客户端协议不上报模型、请求体改写照旧）、`upstream_test.go` `TestBuildTestRequestByProtocol`（chat 测 Responses、生图测试的请求体、没有可测协议）。

## 22. 账号的全部信息随调用下发，删掉账号授权（2026-11-19，所有者要求“调度的那个账号 让插件执行，就给哪个账号”“旧的两个权限和旧接口：移除”；需核心 ≥0.1.304；版本仍是未发布的 0.2.0；契约见 CONTRACTS §124）

- 清单删掉 `accounts.credentials`：插件收到自己账号类型的账号（凭证、代理）不需要授权。
- 重置次数的路由读账号改用 `Host.Account`（`HostService.GetAccount`，每次一条审计 `plugin.account.read`），取代 `GetAccountCredentials`；请求照旧经 `SendAccountRequest` 由核心经账号代理发出，插件不联网。
- 删掉两个账号类型的 `settingsFields: ["proxy_id"]`：代理是账号的 `proxy_id` 列，Go 代码和界面都没有写入它；`flow.spec.ts` 的样例改用别的普通键。
- 测试：`resetcredits_test.go` 的假宿主改实现 `Account`；`manifest_test.go` 断言没有 `accounts.credentials`、没有 `settingsFields`。

## 23. 0.2.2：授权处的个人使用提示（2026-11-21，所有者要求“授权那里对用户进行提示，仅限于个人使用，不得用于分发、API 转卖”“提示就行了，然后将相关的官方说明位置给它”；只改界面，无迁移，不改契约）

- 账号表单（`CodexAuthForm.vue`）在授权流程上方显示一条警示色提示（`UsageNotice.vue`；只要显示授权流程就显示，授权完成后随流程收起）：这里接入的是授权人自己的 ChatGPT 订阅，只能本人和自己的应用使用，不得共享、对外分发或包装成 API 转售，否则违反 OpenAI 使用条款、账号可能被限制或封停。两种账号类型（设备码、Codex）都显示；编辑已授权的账号时只在点了“重新授权”后显示。
- 只提示，不拦截：没有勾选确认，不记录，不影响授权步骤（所有者定）。
- 提示下方两条外链，地址在 `flow.ts` 的 `USAGE_POLICY_LINKS`，只是页面上的链接，插件不请求它们，不进 `externalServices`：
  - OpenAI 使用条款 `https://openai.com/policies/row-terms-of-use/`（2026-01-01 生效版：Registration and access 一节“You may not share your account credentials or make your account available to anyone else”，Using our Services 一节不得“Modify, copy, lease, sell or distribute any of our Services”；2026-11-21 核对过原文）。
  - OpenAI 帮助中心的账号共享政策 `https://help.openai.com/en/articles/10471989-openai-account-sharing-policy`（2026-11-21 只确认了页面存在和标题，开发环境读不到正文）。
- 文案在 `messages.ts` 的 `notice.*`（中英文）。
- 测试：`CodexAuthForm.spec.ts`“personal-use notice”（两种类型都在流程上方显示提示和两条链接；已授权账号只在重新授权时显示；授权完成后收起）；`messages.spec.ts`（每条链接都有中英文名称）。

## 24. 0.2.3：`server_is_overloaded` 回给客户端 529（2026-11-25，所有者要求“codex 插件内置添加逻辑：server_is_overloaded 封装成 529 返回，这个是 codex 的内置逻辑，跟 openai 协议无关”；需核心带 CONTRACTS §139 才生效；无迁移）

- 起因：ChatGPT 后端过载时先回 200、开出流，再发 `error` 事件（`{"type":"service_unavailable_error","code":"server_is_overloaded","message":"Our servers are currently overloaded. Please try again later.","param":null,"headers":{"retry-after":"309","retry-after-ms":"309000"}}`，2026-11-25 在 ec2pool 上看到）。核心在回答开始前收到它时按上游 HTTP 500 交给 `ClassifyError`（CONTRACTS §138），只流式上游收集时按 502（§83），body 都是 `{"error": <错误对象>}`。
- `ClassifyError`：`withClientCode` 读出错误码后查 `clientStatuses`（现在只有 `server_is_overloaded` → 529）设 `client_status`；其余分类不变：照上游状态走 5xx 规则（冷却 10 秒、`FAILOVER`），`client_error_code` 仍是 `server_is_overloaded`。别的错误码 `client_status` 是 0（照上游状态）。这是 codex 自己的规则，不进 openai 插件或 SDK 的 openai 预设。
- 效果（核心 §139 起）：故障策略照上游状态（500）匹配，照旧换号；换号用完时客户端收到 HTTP 529，body 仍是上游错误对象原样（`{"error":{…,"code":"server_is_overloaded",…}}`），使用记录状态 529。回答开始后才过载的流不经 `ClassifyError`，照旧在流里收到错误事件；WebSocket 轮次的错误事件也照旧（核心对 WebSocket 不用 `client_status`）。经转换的 Anthropic Messages 入站同样是 529，body 照旧是上游的 OpenAI 形状错误体（CONTRACTS §26.6）。
- 测试：`classify_test.go` 用真实错误对象覆盖 500（开头的流内错误）、502（只流式收集）两种状态都给 529，`server_error` 照旧不改状态。

## 25. 0.2.5：协议与官方 Codex CLI 对齐（2026-11-28，所有者要求“codex 插件跟官方 codex 仓库的代码逻辑保持一致”“转发逻辑 指纹 请求头保持一致”；对照 openai/codex `codex-rs` 提交 065e18b0；无迁移，可滚动）

本节是插件内能改的部分（官方位置都写在各条里）；当时 TLS 指纹、`User-Agent` / `originator` / `version` 这类客户端身份特征和遥测类 `x-codex-*` 头不模仿，默认如实标 sup2api。**0.3.0 起这条守线由第 26 节取代**（默认官方身份、全套 `x-codex-*` 头、Rust 传输桥）；本节其余与身份无关的内容照旧有效（26.5）。

- **会话头**：`session_id` / `conversation_id` 改为 Codex CLI 的 `session-id`、`thread-id`、`x-client-request-id`（`codex-rs/codex-api/src/requests/headers.rs`、`endpoint/responses.rs`；`core/src/client.rs` 注释写明 ChatGPT 按 `session-id` 头做缓存亲和），三个头同值，值仍按第 20.1 节计算。
- **粘性路由令牌**：清单 `passHeaders` 由 `[]` 改为 `["x-codex-turn-state"]`，插件把核心交来的客户端头作默认头转交；核心把 HTTP 上游响应头 `x-codex-turn-state` 回给客户端（`core.ProviderHeaders`），Codex 客户端在同一轮的后续请求里回放它（`core/src/client.rs` `ModelClientSession`）。WebSocket：官方握手不带这个头（`build_websocket_headers`），核心先接受客户端升级再连上游，上游握手响应头回不到客户端；令牌由流内 `response.metadata` 事件带给客户端（`codex-api/src/endpoint/responses_websocket.rs`），客户端放进下一条消息的 `client_metadata`，都随消息原样转发。
- **换号时不交令牌**（核心随同改动，CONTRACTS §141.4）：两个类型另声明 `accountBoundHeaders: ["x-codex-turn-state"]`，请求换到另一个账号后核心交来的头里就没有它，和官方在账号变化时丢弃一样（`turn_state_with_auth_owner`）；同一账号上的重试照常带着。插件不变，每次尝试仍按同样输入构建（一致性套件第 7 条）。
- **刷新**：去掉 `scope`，加 `refresh_reason`：核心随请求告诉插件续期原因（`BuildRefreshRequestRequest.reason`，CONTRACTS §141.3），定时扫描与保存后续期报 `proactive_expiry`（都是临近过期才续；官方的 `scheduled` 是没有过期时间的令牌每 8 天续一次，核心没有对应）、管理员强制 `forced`、401 恢复 `unauthorized_recovery`，核心没给原因时不带这个字段（官方没有原因时也不带；只是诊断字段）；失败分类收窄到 Codex CLI 的（`login/src/auth/manager.rs` `classify_refresh_token_failure`）：`invalid_refresh_token`、`token_expired`、`invalid_client`（非 401）、非 400 的 `invalid_grant` 从“需重新授权”改为暂时失败，下一轮再试。错误码按 `error`、`error.code`、顶层 `code` 的顺序读（`login/src/oauth/error.rs`）。
- **Sign in with Codex**：scope 加 `api.connectors.read api.connectors.invoke`，回调改为 `http://127.0.0.1:1455/auth/callback`，授权地址带 `originator`（账号表单此刻的值，默认 sup2api）（`login/src/server.rs`）。升级时正在进行的授权会话会因 redirect_uri 不一致换不到令牌，重新生成链接即可。
- **身份**：email 缺失时读 profile 声明；id_token 的 `chatgpt_account_is_fedramp` 为真的账号加 `x-openai-fedramp: true`（`model-provider/src/bearer_auth_provider.rs`，只看 id_token，与官方相同），每次请求从令牌读，不存字段。
- **文件拆分**：`oauth.go`（726 行）拆成 `oauth.go`（公共部分与凭证）、`login_device.go`（设备码）、`login_codex.go`（Sign in with Codex），都在 500 行以内；`ParseRefreshResponse` 的补丁构造抽成 `refreshPatch`。
- **401 立即续期并重发**（核心随同改动，CONTRACTS §141.2）：上游回 401 时核心立即对这个账号续期一次（原因 `unauthorized_recovery`；锁被占时等那次续期结束、重读凭证；它在这份凭证上续期失败了就不再重复），成功后用新令牌在同一账号重发这次请求，不冷却、不换号；续期失败或重发仍 401 才按原来的分类（冷却 5 分钟、换号）。每个请求每个账号最多一次。HTTP 请求和 WebSocket 握手都生效。
- **WebSocket 流内用量事件**（随核心，CONTRACTS §142）：两个类型的 `quota` 加 `events`，声明 `codex.rate_limits` 的 primary / secondary（`rate_limits.{primary,secondary}.{window_minutes,used_percent,reset_at}`，官方 `codex-api/src/rate_limits.rs` 的 `RateLimitEventWindow`；`credits`、`plan_type` 不读）。核心在 WebSocket 会话里收到这条事件时按窗口时长命名采样（与 `x-codex-*` 头同一套 `5h` / `7d`），事件照常转给客户端；只记录窗口，不据此禁用（禁用仍按第 13 节只看 429 的头）。插件代码不变。测试：`manifest_test.go`（两个类型声明相同的事件、读官方事件得到 `7d` / `5h`）。
- **WebSocket 上游连接可重连**（只改核心，CONTRACTS §142.3）：上游连接结束（60 分钟上限的 `websocket_connection_limit_reached` 之后上游关闭，或断线）时核心保留客户端连接，这一轮的错误事件照常转给客户端，下一轮重新调度、握手新建上游连接；核心不替客户端重发，`previous_response_not_found` 也只是原样转给客户端（官方客户端据此改发完整请求）。此前上游一断客户端连接就以 1011 关闭。
- **测试**：`execute_test.go`（新会话头、passHeaders 转交为默认头、FedRAMP 用例进一致性套件）、`refresh_test.go`（无 scope、四种续期原因的映射与没有原因时不带字段、新的分类表含大小写与无错误码的 401）、`manifest_test.go`（`accountBoundHeaders`）、`oauth_test.go`（授权地址参数、表单自定义的 originator）、`identity_test.go`；核心 `provider_headers_test.go`。
- **没做**：426 回退 HTTP 是客户端的事，核心不做；429 错误体 `resets_at` 是否作为用满依据（与第 13 节“只看响应头”冲突，待所有者定；第 46 节已改为读取）。

## 26. 0.3.0 / 0.3.1：插件自托管 `sub2api-codex-cli` 传输桥、对齐官方 `codex-rs` 0.172.0 HTTP 协议、移除 WebSocket 与跨账号零关联加固（2026-11-30，用户要求；0.3.0 为合入 develop 时 CI 发出的中间包，正式包为 0.3.1；无迁移，需核心 ≥0.1.321，契约见 CONTRACTS §143）

0.3.0/0.3.1 起本节取代第 1 节旧的“如实标 sup2api、不仿指纹”和第 25 节开头的“不模仿客户端身份”，并移除 Codex WebSocket 支持；第 25 节里与 HTTP 协议对齐相关的行为（401 续期重发、`refresh_reason`、`x-codex-turn-state` 换号剥除、FedRAMP 头等）照旧，合并时保留的内容见 26.5。

目标：作为标准 Codex CLI 客户端通过 HTTP/SSE 访问上游，在操作系统原生 TLS 指纹（零错误回退）、zstd 请求体压缩、请求头、JSON 请求体结构、OAuth 授权/刷新及控制台账号测试上与官方 `openai/codex`（`codex-rs` `0.172.0`）完全一致；由插件自身随包携带并监管 `sub2api-codex-cli`（核心不保留任何 Codex 专属传输代码），移除 WebSocket 支持以保持架构简洁低耦合，按账号、代理与身份严格隔离连接池和 Cookie 池，并在协议层剥离一切可能跨账号串联故障转移请求的客户端特征。

### 26.1 插件自托管 Rust 传输与独立 CLI（`next/codex-cli`，二进制 `sub2api-codex-cli`）

- Go 标准库 `crypto/tls` + `net/http` 的 ClientHello、ALPN 与 HTTP/2 帧设置与官方 Rust 客户端不同，因此独立 Cargo 工程 `next/codex-cli` 编译为 `sub2api-codex-cli`，随 `codex-0.3.1.s2plugin` 的 `runtimes/{os}-{arch}/sub2api-codex-cli` 打包分发：
  - **HTTP 传输（严格原生 TLS 指纹，零错误回退）**：使用与官方相同的 `reqwest 0.12.28`（严格固定操作系统原生 TLS 栈 `TlsBackend::NativeDefault`：Linux 下经 `native-tls-vendored` 从源码编译并静态链接 OpenSSL，二进制无宿主或网关镜像 `libssl` 动态依赖，CI 用 `.github/next-ci/next-check-static-tls.sh` 以 `ldd` 检查；Windows Schannel、macOS SecureTransport；未启用 `native-tls-alpn`，与官方 `codex-rs` 一致默认协商 HTTPS/1.1；**绝不在 TLS 握手或协商报错时自动回退 `rustls`**，仅在显式配置自定义额外根证书 `CODEX_CA_CERTIFICATE` 优先于 `SSL_CERT_FILE` / `SSL_CERT_DIR` 时才启用 `rustls` 并按 `custom_ca_hash` 复用连接池），90 秒空闲连接池，桥接流量请求头 `Accept-Encoding: gzip, zstd`（不带 `br`/`deflate`），缓存的 Cloudflare/`__oailb` Cookie 与现有 `Cookie` 头自动合并，原生支持 `http` / `https` / `socks5` / `socks5h` 代理（原样保留 `socks5://` 与 `socks5h://`，不将 `socks5://` 改写为 `socks5h://`）。
  - **账号、代理与身份多维隔离**：核心通过 `core.Egress.AccountID` 向 `sub2api-codex-cli` 传递 `cookie_scope: "account:<id>"`（未绑定账号走 `ephemeral: true`；独立调用时依次按 `cookie_scope` → `installation_id` → `SHA-256(authorization)` → `chatgpt-account-id` → `"default"` 确定基础域），`resolve_account_scope` 进一步拼合出站代理指纹与稳定上游身份指纹（`installation_id` / `chatgpt-account-id`，故意不含随刷新轮换的 `authorization`）组成 `{base}|proxy:{proxy_fp}|id:{id_fp}` 并按域名分桶。`CodexHttpPool` 与受信任 HTTPS `chatgpt.com` / `*.chatgpt.com` 域的 Cloudflare / `__oailb` Cookie 池严格隔离：同一 ChatGPT Team 工作区下的两个席位不会串用连接或 Cookie，同一账号同代理刷新令牌保留热 Cookie，切换代理或重新授权身份时立即切换干净连接池与 Cookie 桶。
  - **插件监管与核心通用桥接（`clibridge` + `clitransport.Router`）**：插件清单声明极高风险宿主权限 `exec`（`runtimes/{os}-{arch}/sub2api-codex-cli`）与 `net.direct`（无 `scope`，均由持有 `plugin:grant:critical` 权限的用户批准，放开内核 `seccomp` 外部套接字封锁以允许随包 CLI 直接建立外部连接并自动应用账号代理；平台插件不得申请普通 `net`），启动时经 `sdk/pluginsdk/clibridge.MaybeStart` 拉起 `sub2api-codex-cli serve --unix $PLUGIN_UNIX_SOCKET_DIR/codex.sock`（无 Unix socket 目录时回退 `--bind 127.0.0.1:0`），并在 `InitHostResponse.upstream_transport` 中附带 `/backend-api/codex/responses` Zstandard level 3 压缩规则上报核心（CONTRACTS §143.1）。
  - **独立 CLI 授权、配额/重置卡与直连转发**：`sub2api-codex-cli` 支持全层级 `help [subcommand]` / `<subcommand> --help` 以及独立子命令 `version [--verbose]`、`login`（本地浏览器 PKCE 登录：对齐 `codex-rs` 0.172.0 `login/src/server.rs`，只监听 `127.0.0.1:1455`（被占用时回退 `1457`），`redirect_uri` 为 `http://127.0.0.1:<端口>/auth/callback`；以及 `--device-auth` 设备码登录）、`status [--json]`、`logout [--revoke]`、`test [--json]`、`quota`（别名 `usage`，调 `GET /backend-api/wham/usage` 查询 5h/7d 及附加功能窗口、额度余额与可用重置卡数）、`reset-credits [list | use]`（别名 `resets` / `reset-cards`）、`responses [--raw-sse]` 与 `gateway [--bind] [--api-key]`（本地 HTTP `/v1/responses`、`/v1/chat/completions`、`/v1/quota` 与 `/v1/reset-credits` 转发网关）。授权后本地持久化于 `~/.sub2api-codex/auth.json`（兼容读取 `~/.codex/auth.json`），请求期到期前或遇 401 自动续期并原子写回。

### 26.2 请求头、宿主机真实环境标识、预生成 `installation_id` 与反关联加固

- 默认客户端标识：`Originator = "codex_cli_rs"`、`CodexVersion = "0.172.0"`、`UserAgent = "codex_cli_rs/0.172.0 (<OS>; <arch>) <terminal>"`：
  - 对照官方 `os_info` 与 `codex-terminal-detection`，采集宿主机真实操作系统版本（Windows 进程内调用 `RtlGetVersion`、Linux 直接读 `/etc/os-release` 与 `/proc/sys/kernel/osrelease` 不起子进程以兼容 Landlock、macOS 读 `SystemVersion.plist`）、真实 CPU 架构（Apple Silicon 为 `arm64`，其余为 `x86_64` / `aarch64`）与 12 步终端标识（`TERM_PROGRAM`、`WT_SESSION`、`TERM` 等），**不采集任何硬件序列号、MAC 地址或 `MachineGuid` 指纹**。
  - 账号凭证或插件设置自定义了 `user_agent` / `originator` 时仍优先采用自定义值；出站请求根据最终生效 `User-Agent` 中的操作系统标识自动对齐 `x-codex-turn-metadata.sandbox`（`Mac OS` → `"seatbelt"`、`Windows` → `"windows"`、各 Linux 发行版 → `"landlock"`；客户端显式传 `"none"` 时保留 `"none"`）。
  - 原生账号表单（`CodexAuthForm`）与插件设置页（`CodexSettings`）内置常见操作系统、系统版本/CPU 架构与终端/Shell 组合选择器（`UserAgentPresetPicker`）。
- 转发与测试请求头（全部作为插件权威头，对照 `codex-api/src/requests/headers.rs` 与 `core/src/client.rs`）：
  - 发送 `authorization: Bearer <access_token>`、`chatgpt-account-id`（有时）、FedRAMP 账号的 `x-openai-fedramp: true`、`originator`、`user-agent`、`version: 0.172.0`、`accept: text/event-stream`、`content-type: application/json`（压缩后由传输桥置 `content-encoding: zstd`）、`session-id`、`thread-id`、`x-client-request-id: <thread_id>`、`x-codex-window-id: <thread_id>:<window_number>`、`x-codex-turn-metadata`（纯 ASCII JSON，含 `turn_id`、`turn_started_at_unix_ms`、`installation_id`、UUIDv7 形态 `context_window_id` 与 `sandbox`）、`x-codex-beta-features: remote_compaction_v2`、`x-codex-routing-hint: model=<model>[;tier=<tier>]`、`x-codex-exclude: tools,usage.attribution`、`x-codex-exclude-stream-fields: delta.sequence_number,reasoning.added.encrypted_content`。清单 `passHeaders` 声明接收客户端入站 Codex 请求头（**不含** `traceparent` 与 `tracestate`，杜绝 128 位 OTel trace-id 在换号故障转移时把两个账号直接关联；`x-codex-turn-state` 列在 `accountBoundHeaders`，由核心 §141.4 跨轮归属追踪器做 fail-closed 签发者校验），按需附加 `x-openai-subagent`、`x-openai-memgen-request: true`（`request_kind == "memory"` 或 `subagent == "memory_consolidation"` 时设置）、加盐后的 `x-codex-parent-thread-id`、仅取自入站 HTTP 头的 `x-codex-turn-state`、`x-openai-internal-codex-responses-lite: true`（同时支持入站头与 `client_metadata` 提取），未激活的条件头通过 `Upstream.RemoveHeader` 清空，核心 `ProviderHeaders` 同步回传响应头 `x-codex-turn-state`。
- 预生成 `installation_id` 与账号固定盐全量关联 ID 哈希：
  - 新建账号打开 `CodexAuthForm` 时前端立即预生成随机 UUID v4 填入 `installation_id`（附“重新生成 / Regenerate”文字按钮，亦支持手动修改/粘贴指定），设备码轮询（`/auth/device/poll`）、Sign in with Codex 换码（`/auth/codex/exchange`）与 `ValidateCredentials` 原样保留用户表单里的合法 UUID v4（仅在直接 API 调用未传时兜底随机生成），重新授权和刷新令牌保留原值。
  - 每个账号由 `(installation_id, account.id)` 派生永久固定盐，在统一实体命名空间对客户端传入的设备、会话、父子/分叉线程、父子/根回合、窗口及客户端 `input[]` 条目 UUID 一致性哈希替换，保留真实 UUIDv7 48 位毫秒时间戳与全部父子关联不变量。

### 26.3 请求体严格对齐与零指纹泄露（`ResponsesApiRequest`）

- 顶层**不保留** `instructions`：非空字符串 `instructions` 转为 `input[0]` 的 `{"id":"msg_<uuidv5>","type":"message","role":"developer","content":[{"type":"input_text","text":...}]}`，空或空白 `instructions` 直接移除。
- `input` 归一化：字符串 `input` 转为一条 `role: "user"` 消息数组（空白字符串转 `[]`）；数组项里 `role: "system"` 全部改为 `role: "developer"`，客户端自建的条目 `id` 同步重算/加盐。
- `service_tier`：按官方模型目录判断，不支持的等级返回 HTTP 400，不静默删除、不降级，规则见 §74。
- `stream_options`：剥离 Codex 后端拒绝的 `include_usage` 等键，仅保留合法的 `reasoning_summary_delivery`（为空对象时整个删除）。
- 不支持字段剥离：删除 `previous_response_id`、`generate`、`max_output_tokens`、`max_completion_tokens`、`temperature`、`top_p`、`frequency_penalty`、`presence_penalty`、`user`、`metadata`、`safety_identifier`、`truncation`、`prompt_cache_retention`、`stop_sequences`、`modalities`、`audio`、`prediction`、`logprobs`、`top_logprobs`、`n`、`response_format`、`seed`、`web_search_options`、`conversation`、`conversation_id`、`moderation`、`context_management`，并从 `client_metadata` 中剥离 `ws_request_header_*`、`x-codex-turn-state`（且绝不提升为请求头）、`x-openai-internal-codex-responses-lite`、`x-codex-ws-stream-request-start-ms`。
- 固定、补齐与白名单安全的客户端元数据合并：写 `store: false`、`stream: true`、`tool_choice`（缺省 `"auto"`）、`parallel_tool_calls`（缺省 `false`）、`include`（确保包含 `"reasoning.encrypted_content"`）、`prompt_cache_key`（对齐官方 `PromptCacheKey::SessionDerived`）与 `client_metadata`：
  - 客户端未传时填带 `turn_started_at_unix_ms` 的干净默认回合元数据（不采集网关本机 Git 目录）；
  - 客户端已传时，仅保留官方已知白名单字段并按当前账号固定盐完成全量 UUID 哈希替换：**彻底剥离**包含客户端本地文件路径、Git 远端 URL 与提交哈希的 `workspaces`、`tool_namespaces_info` 及一切未知客户端扩展键（与在非 Git 工作区运行的官方 `codex-rs` 行为一致，防止换号故障转移时两个账号被相同工作区指纹关联）；`x-codex-turn-metadata` 请求头保证纯 ASCII `<= 8096` 字节，`request_kind == "memory"` 时不额外注入线程/窗口字段。

### 26.4 授权、刷新、重置次数、默认模型与账号测试

- OAuth 浏览器登录（`codex_oauth`）：`authorize` URL 的 `scope` 同步为 `openid profile email offline_access api.connectors.read api.connectors.invoke`，并附带 `originator=<originator>`；`state` 32 字节、`code_verifier` 64 字节（base64url 后 43、86 个字符，`codex-rs` `login/src/oauth/pkce.rs`）；`redirect_uri` 保持对齐 `codex-rs` 0.172.0 `login/src/server.rs` 的 `http://127.0.0.1:1455/auth/callback`。
- 令牌刷新（`BuildRefreshRequest`）：请求体按官方字段顺序 `{"client_id":"app_EMoamEEZ73f0CkXaXp7hrann","grant_type":"refresh_token","refresh_reason":...,"refresh_token":...}`（不发 `scope`）；`refresh_reason` 照 0.2.5 取核心传来的原因（CONTRACTS §141.3：定时与保存后的续期 `proactive_expiry`、管理员强制 `forced`、上游 401 后 `unauthorized_recovery`），核心没给原因时写 `proactive_expiry`。
- 账号测试（`BuildTestRequest`）：构造与线上真实转发完全一致的 `0.172.0` 请求头与 `ResponsesApiRequest` 请求体（普通模型发 `ping`，显式指定生图模型时走 `ImageChatModel` + `image_generation` 工具），经插件自托管的 `sub2api-codex-cli` 传输桥（含账号级连接/Cookie 隔离与 zstd 压缩）发出。
- 清单与界面：插件版本升至 `0.3.1`（`hostCompat: ">=0.1.321 <0.2.0"`，移除 `platform.websocket.v1`、`responses_websocket` 与仅用于 WebSocket 的 `quota.events`，声明 `exec` 与 `net.direct` 极高风险宿主权限；内置插件升级在滚动计划完成、所有节点都运行新核心后才开始，CONTRACTS §37），两个账号类型的 `defaultModels` 加入 `gpt-5.5`；原生表单新增内置 `User-Agent` 操作系统/版本/终端选择器（`data-testid="codex-ua-picker"`）与新建时即预生成填好、带“重新生成”按钮（`data-testid="codex-installation-id-regenerate"`）及 UUID v4 校验的 `Installation ID` 字段（`data-testid="codex-installation-id"`），插件设置页同步提供内置环境预设选择，占位符和说明同步为 `codex_cli_rs/0.172.0` 与 `codex_cli_rs`。

### 26.5 合并时保留的 0.2.1–0.2.5 HTTP 行为

- `accountBoundHeaders: ["x-codex-turn-state"]`（第 25 节、CONTRACTS §141.4）：核心追踪每个 `x-codex-turn-state` 的签发账号并在跨轮、跨节点或换号时默认剥离非归属令牌；插件只读取经核心校验后的 `inbound_headers["x-codex-turn-state"]`，并无条件剥离请求体 `client_metadata["x-codex-turn-state"]`。
- `refresh_reason` 取核心传入的原因（见 26.4，缺省 `proactive_expiry`）。
- FedRAMP 账号的 `x-openai-fedramp: true`（`baseAuthHeaders`，`/wham/*` 与 `/responses` 都带）。
- `server_is_overloaded` 回给客户端 529（第 24 节）、个人使用提示（第 23 节）、HTTP 请求 401 立即续期重发（核心 §141.2）以及 Sign in with Codex 的 `127.0.0.1:1455` 回调地址。
- 移除/替换项：0.3.0/0.3.1 移除 Codex WebSocket 支持（`platform.websocket.v1`、`responses_websocket` 及 `quota.events` 仅留在核心通用契约 §142）；0.2.4 的会话 id 算法由按账号固定盐重写的 UUIDv7 取代，上线后上游提示缓存亲和会重建一次；顶层 `instructions` 迁入 `input[0]` `developer` 消息。

### 26.6 0.2.5 的账号升级到 0.3.1：直接可用，无迁移

- 账号类型 `codex_device`、`codex_oauth`，凭证字段（`access_token`、`refresh_token`、`id_token`、`expires_at`、`email`、`plan_type`、`chatgpt_account_id`、`user_agent`、`originator`），插件设置（`user_agent`、`originator`），KV 命名空间与登录会话格式，清单的 `sensitiveFields`、`refresh`、`quota.headers`、`accountBoundHeaders` 都与 0.2.5 兼容；只多一个可选凭证字段 `installation_id`，默认模型多了 `gpt-5.5`。凭证仍由核心加密存在 `accounts.credentials_enc`，格式不变。
- 没有 `installation_id` 的账号：`BuildUpstream` 用按账号 id 派生的固定值（`installationID(account.id)`）。第一次续期成功时 `ParseRefreshResponse` 把这个值写进凭证补丁（`legacyInstallationID`），之后与新授权的账号一样。补上前后上游看到的请求完全相同（`TestRefreshSavesLegacyInstallationID`）。注意：如果在第一次续期之前，管理员在表单里重新提交了空 `installation_id` 的凭证，`ValidateCredentials` 会按上游的做法补一个随机 UUID v4，这个账号的会话 id 会再变一次（只影响提示缓存亲和）。
- 续期：令牌端点、Codex 公开客户端 `client_id`、`refresh_token` 都不变，旧的刷新令牌照常能续。“按账号加盐重写”的是客户端带来的会话、线程等 id，与 OAuth 的 `client_id` 无关。
- 客户端标识：没有自定义 `user_agent` / `originator` 的账号改用官方默认标识；账号或插件设置里写过的值照旧优先。上线后会话 id 全部改变，提示缓存亲和要重建一次。
- 回退到 0.2.5 时，多出来的 `installation_id` 会被忽略（0.2.5 的 `parseCredentials` 和 `ValidateCredentials` 都不认这个字段，也不拒绝），所以可以回退。
- 测试：`compat_test.go` 用 0.2.5 格式的凭证，在两种账号类型上分别跑通 `ValidateCredentials`、`Execute`、`BuildRefreshRequest`，并验证续期时补上的 `installation_id`。

## 27. 0.3.2：非 Codex 客户端官方双块注入与 `input[i].id` 规范化清洗（2026-12-01，用户要求；无迁移，可滚动；注：27.1–27.2 的默认提示词注入已在 0.3.6 按用户要求移除，见第 30 节，27.3 的 `input[i].id` 规范化完整保留）

### 27.1 官方 Codex 客户端防重识别（本来是 Codex 客户端绝不注入）

- 清单两个账号类型的 `passHeaders`（及 `upstream.go` `PassHeaders`）新增 `"user-agent"` 与 `"originator"`：核心将客户端原始请求头交入 `ExecuteRequest.InboundHeaders` 仅供插件入站识别，出站请求仍由插件权威 `user-agent` / `originator` 100% 覆盖，绝不透传下游原始头。
- 多层客户端识别（`context_inject.go` `isCodexClientRequest`）：满足以下任一条件即视为官方 Codex 客户端（不依赖换号时会被剥离的 `accountBoundHeaders`，确保故障转移前后构建结果一致），完全跳过合成块注入：
  1. 入站 `Originator` 或 `User-Agent` 命中官方家族（`codex_cli_rs`、`codex-tui`、`codex_vscode`、`codex_vscode_copilot`、`codex_app`、`codex_chatgpt_desktop`、`codex_atlas`、`codex_exec`、`codex_sdk_ts`、`Codex ` 家族前缀如 `Codex Desktop`，以及 `CODEX_INTERNAL_ORIGINATOR_OVERRIDE` 场景下的 UA 尾部括号组 `(name; version)`）；
  2. 请求体带有 `ResponsesApiRequest` 专属对象 `client_metadata`；
  3. 入站带有合法 JSON 对象 `x-codex-turn-metadata`、带 `:<window_number>` 后缀的 `x-codex-window-id`、合法 UUID `x-codex-parent-thread-id`、`x-openai-memgen-request: true` 或 `x-openai-internal-codex-responses-lite: true`。
- 生图端点（`meta.client_protocol` 为 `openai.images`（0.5.0 起生图、改图同一个协议，CONTRACTS §156）或 `tool_choice.type == "image_generation"`）、空白 `input` / 仅含 `compaction_trigger` 的非对话输入，以及控制台账号测试 `BuildTestRequest` 均不注入。
- 代理剥头兜底按块去重：若中间网关剥去了客户端头，但 `instructions` 或 `input` 中已含 `"You are Codex"` / `"running in the Codex CLI"` / `"<permissions instructions>"` 或 `"<environment_context>"`，对应块同样自动跳过不重复添加。

### 27.2 官方首段身份句 + `<environment_context>` 双块注入与前缀缓存稳定性

- 对非 Codex 客户端的有效对话请求，按 `codex-rs` 原始消息层次注入两个轻量原生块（总计约 50 tokens，不含 `apply_patch` / `update_plan` 工具假设和“禁小标题”散文约束）：
  1. **首条 `developer` 身份声明（`msg_<uuidv5>`）**：置于 `input[0]`（在调用方顶层 `instructions` 或开头 `system`/`developer` 消息之前），按模型匹配官方 `models.json` 原文首段（`gpt-6*` 用 GPT-6 首段，含 `codex` 的非 GPT-6 模型用 Codex CLI 首段，其余用 GPT-5 首段），ID 由 `threadContentUUIDv5(ids.ThreadID, text)` 派生。
  2. **当日 UTC `<environment_context>` 块（`role: "user"`，`msg_input_<uuidv7>`）**：置于全部前导 `developer` 消息之后、第一条非 `developer` 消息之前，内容为 `<environment_context>\n  <current_date>YYYY-MM-DD</current_date>\n  <timezone>UTC</timezone>\n</environment_context>`；其 UUIDv7 毫秒前缀与种子锚定当前加盐 `ids.ThreadID` 与当日文本（不随单轮 `turn_id` 变化），确保同一会话多轮请求的 `input` 前缀逐字节不变，100% 命中 `prompt_cache_key` 前缀缓存，同时跨账号严格隔离。

### 27.3 `input[i].id` 账号加盐哈希映射与回放条目非法 ID 剥离（`item_id.go`）

- **客户端自建条目**（无 `encrypted_content` / `encrypted_function_args` 的 `user` / `developer` / `system` 消息、`additional_tools`、`configuration_update`）：
  - 缺失、空串或非字符串 `id` 补齐确定性官方 ID；
  - 已带类型匹配的官方前缀 + 规范 UUID（v4/v5/v7）时按原逻辑重算或加盐；
  - 携带下游网关伪造的非标 `id`（如 `item_fake_ttft_*`、`chatcmpl-*`、类型前缀错配或非 UUID 后缀）时，按当前账号固定盐确定性哈希映射为对应类型的合法官方 ID（`user` → `msg_input_<uuidv7>`【注：`0.8.11` 起修正为官方常规会话前缀 `msg_<uuidv7>`，见第 60.3 节】、`developer`/`system` → `msg_<uuidv5>`、`additional_tools` → `at_<uuidv5>`、`configuration_update` → `cu_<uuidv7>`），彻底消除上游 400 `"Expected an ID that begins with 'msg'"`。
- **服务端回放条目**（`assistant` 消息、`reasoning`、`function_call`、`function_call_output`、`custom_tool_call`、`tool_search_call`、`web_search_call`、`compaction_summary`、`image_generation_call` 等）：
  - 满足上游命名空间前缀（`msg` / `rs` / `fc` / `ctc` / `tsc` / `ws` / `cmp` / `ig`）且长度 `<= 64` 的合法 ID 原样保留（其中 `reasoning` 在 `store: false` 下须同时带非空 `encrypted_content`，否则重放裸 `rs_*` 会触发上游 404）；
  - 前缀不符（如 `item_fake_ttft_*`）、超长（`> 64`）、非字符串或无 `encrypted_content` 的 `rs_*` 一律直接剥离 `id`（保留工具配对所需的 `call_id`），同时剥离 `message` / `reasoning` / `image_generation_call` 上误带的 `call_id`。
- 测试：`context_inject_test.go`（非 Codex 多轮前缀逐字节一致与跨账号隔离、按模型身份句切换、8 种 Codex 客户端头与文本防重跳过、客户端非标 ID 哈希映射及 17 类混合回放条目 ID/call_id 清洗）。

## 28. 0.3.3：非 Codex 客户端 `Responses Lite` 快车道、模型推理与流式摘要默认对齐、无状态会话首轮缓存锚点及 `sub2api-codex-cli` 同轮 `turn_state` 自动回放（2026-12-02，用户要求；无迁移，可滚动）

### 28.1 背景与实证结论

- 对照线上 `ec2pool` 使用记录与官方 `codex-rs` `0.172.0` 源码确认：非 Codex 客户端（如 `/v1/chat/completions`、下游 Go/Python SDK、Claude Code、Cursor、OpenCode）与官方 Codex 客户端在进入生成阶段后的解码吞吐一致（约 50 t/s），所谓“慢、卡顿、降配感”全部集中在首 token 延迟（TTFT）与多轮缓存命中率：
  1. 官方 `models.json` 为 `gpt-5.6*`、`gpt-6*`、`gpt-6.1*`、`gpt-6.2*`、`gpt-daybreak*`、`codex-auto-review` 开启了 `use_responses_lite: true`（`RLite` 快车道），非 Codex 客户端此前走重型标准 Responses 路径；
  2. 非 Codex 客户端省略 `reasoning.effort` 与 `reasoning.summary` 时，上游按更重的隐式推理档位静默思考 20–43 秒才吐出首个可见 token，核心 `streamhead.go` 在回答开始前扣住流导致长时间无响应；
  3. `/v1/chat/completions` 等无状态协议不传 `prompt_cache_key` / `thread_id` / `session_id` 时，`thread_id` 退化为包含 `len(body)` 与 `nowMs` 的单次哈希，且未带 `id` 的客户端 `user` 消息用当轮 `TurnTimestampMs` 生成 `msg_input_<uuidv7>`，导致每轮会话 ID 与历史条目 ID 同步漂移、前缀缓存失效；
  4. 非 Codex 客户端在多步工具调用循环中不回传响应头 `x-codex-turn-state`；
  5. 请求体顶层字段此前可能将数 MB 的 `input` 排在 `model`、`stream`、`service_tier` 之前，且根轮次未自动补齐 `root_turn_id`、`agent_name: "/root"` 与按模型配置的 `node_repl_auto_review_required`。

### 28.2 非 Codex 客户端自动接入 `Responses Lite`（`RLite`）与模型默认参数（`model_profile.go`、`upstream.go`）

- 触发范围：仅对非官方 Codex 客户端的有效对话请求生效（判定条件同 27.1 `shouldEmulateNonCodexClient`：官方 Codex 客户端、生图接口、空白或纯 `compaction_trigger` 输入及 `BuildTestRequest` 均不介入）。
- **自动 `Responses Lite`（`RLite`）**：当目标模型在 `models.json` 中 `use_responses_lite == true`（`gpt-5.6*`、`gpt-6*`、`gpt-6.1*`、`gpt-6.2*`、`gpt-daybreak*`、`codex-auto-review`；`gpt-5.5` 为 `false`），且 `tool_choice` 缺省/`null`/`"auto"`、`tools` 缺省或仅含 `function` / `custom` / `namespace` 工具时：
  1. 出站头设置 `x-openai-internal-codex-responses-lite: true`；
  2. 非空顶层 `tools` 按 `create_tools_json_for_responses_lite` 打包为 `input[0]` 的 `additional_tools` 条目（`id: "at_<uuidv5>"`、`role: "developer"`，顶层 `function`/`custom` 归入 `functions` 命名空间），并删除顶层 `tools`；
  3. 强制 `parallel_tool_calls: false`、`reasoning.context: "all_turns"`。
  - 若请求显式指定强制 `tool_choice`（如 `"required"`、`"none"` 或命名工具对象）或包含 `web_search` 等服务端托管工具，则自动留在标准 Responses 路径以保持语义一致。
- **推理、思考摘要与详略度默认值**：
  1. 客户端未传 `reasoning.effort` 时，按官方 `models.json` `default_reasoning_level` 填入默认值（`gpt-6.2-*`、`gpt-6.1-*`、`gpt-6-astra`、`gpt-5.6-sol`、`gpt-daybreak-blue-latest` 为 `"low"`；`gpt-6-sol`、`gpt-6-luna`、`gpt-5.6-terra/luna`、`gpt-5.5` 为 `"medium"`）；客户端显式传入的 `effort` 原样保留；
  2. 当生效 `effort` 非空且非 `"none"`、且客户端未显式传 `"summary": "none"` 时，自动补齐 `reasoning.summary: "auto"`（对照真实 `codex` CLI 抓包，默认不注入 `stream_options`；经核心既有 `chatResponsesStream` 将 `response.reasoning_summary_text.delta` 自动流式转换为 `/v1/chat/completions` 的 `reasoning_content` 增量，立即释放首包 TTFT）；
  3. 客户端未传 `text.verbosity` 时补齐模型默认详略度（`gpt-daybreak-red-latest` 为 `"high"`，其余推理模型为 `"low"`；已有 `text.format` 等结构化输出配置原样保留）。

### 28.3 无状态会话首轮缓存锚点、同轮工具续接 `turn_id` 连续性、条目 UUIDv7 稳定化与 `ResponsesApiRequest` 字段顺序（`client_shape.go`、`upstream.go`、`item_id.go`）

- **首轮会话锚点与同轮 `turn_id` 连续性（不改核心粘性层）**：当请求未携带 `thread_id`、`session_id` 与 `prompt_cache_key` 时，`deriveConversationAnchorSeed` 从会话不可变前缀（规范化 `model`、非空 `tools` 摘要、顶层 `instructions`、前导 `system`/`developer` 消息及首条非 `<environment_context>` 的 `user` 消息）计算 SHA-256 锚点作为会话种子（`convExplicitTs = 0`），使多轮 `/v1/chat/completions` 请求跨轮保持完全相同的加盐 `thread-id`、`session-id`、`prompt_cache_key`、`x-codex-window-id` 与 `context_window_id`；同时 `deriveActiveUserTurnSeed` 锚定 `input` 中最后一条非 `<environment_context>` 的 `user` 消息，使同一用户轮次的工具调用输出续接保持相同的 `turn_id` 与 `root_turn_id`，进入下一轮用户消息时自动推进至时间戳严格递增的新 `turn_id`（与真实 `codex` CLI 抓包完全一致）。
- **客户端自建条目与工具输出条目 ID 稳定化及加盐**：未携带 `id` 的客户端 `user` 消息、`configuration_update` 及工具调用输出条目（`function_call_output` → `fco_<uuidv7>`、`custom_tool_call_output` → `ctco_<uuidv7>`、`mcp_tool_call_output` → `mtco_<uuidv7>`、`local_shell_call_output` → `lsco_<uuidv7>`、`tool_search_output` → `tso_<uuidv7>`）统一锚定 `extractUUIDv7TimestampMs(ids.ThreadID) + 2 + idx`；真实 Codex 客户端传入的 `fco_<uuidv7>` 等客户端条目 ID 及各条目内嵌的 `internal_chat_message_metadata_passthrough.turn_id` 一并按账号固定盐一致性哈希替换，确保同账号跨轮逐字节不变、跨账号零关联泄露。
- **顶层字段顺序与 `x-codex-turn-metadata` 对齐**：出站 JSON 顶层键按官方 `ResponsesApiRequest` 结构体声明顺序排列（`model`、`stream`、`service_tier` 始终位于 `input` 之前，且通过只读零拷贝切片避免二次拷贝大 `input`）；根轮次自动补齐 `root_turn_id = turn_id` 与 `x-codex-turn-metadata.agent_name = "/root"`，写入生效 `model`、`reasoning_effort` 与按 `models.json` 赋值的 `node_repl_auto_review_required`（`gpt-6.2-*`、`gpt-6.1-*`、`gpt-6-astra`、`gpt-6-sol` 为 `true`，其余为 `false`），并保留官方 `history_initialization` / `thread_source` / `turn_trigger` / `analytics_enabled` 枚举键。

### 28.4 `sub2api-codex-cli` 同轮工具续接 `x-codex-turn-state` 自动回放（`next/codex-cli/src/turn_state.rs`）

- 对齐官方 `codex-rs` `ModelClientSession` 行为：`sub2api-codex-cli` 在进程内存中维护有界 `TurnStateStore`（最多 4096 条，30 分钟 TTL），以 `(account_scope, thread_id)` 为键，通过流式零内容分配扫描 `ResponsesApiRequest.input` 中最后一条非 `<environment_context>` 的 `user` 消息锚点及其后是否存在工具调用输出（`function_call_output` / `custom_tool_call_output` / `mcp_tool_call_output` / `local_shell_call_output` / `tool_search_output`）：
  1. 当上游 `/backend-api/codex/responses` 响应返回 `x-codex-turn-state` 时，按当前 `(account_scope, thread_id, user_turn_anchor)` 缓存；
  2. 同一用户轮次的后续工具结果续接请求若未携带 `x-codex-turn-state`，传输桥自动补齐已缓存的 `x-codex-turn-state` 命中同一热推理后端实例；
  3. 一旦进入新的用户轮次（末尾无待续接工具输出，或最后一条用户消息锚点改变），立即清除旧轮次缓存，绝不跨轮误重放，且不同 `account_scope` 之间严格隔离。
- 测试：`next/codex-cli/src/turn_state.rs`、`next/codex-cli/src/server.rs`（`bridge_auto_replays_turn_state_for_same_turn_tool_continuations_only`），以及 `next/plugins/codex/internal/codex/session_parity_test.go`（覆盖清单全部模型 × 官方 Codex 客户端 / `openai.chat` / `openai.responses` 三阶段连续会话与工具调用续接逐项对齐）、`context_inject_test.go`、`execute_test.go`。

## 29. 0.3.4–0.3.5：对话参数逐项幂等检查补齐、旧版 `minimal` 推理档位兼容与 `reasoning` 回放项外层 `rs_*` 剥离及密文校验（2026-12-02，用户要求；无迁移，可滚动）

### 29.1 对话参数逐项检查补齐，不再因 `originator` / `client_metadata` 一刀切跳过

- 线上排查发现部分下游 Go 转发站（如 `User-Agent: Go-http-client/2.0`）在转发 `/v1/responses` 时会自行塞入 `originator: codex_cli_rs`、`client_metadata` 或旧版 `You are Codex...` 提示词，但未开启 `Responses Lite`（`additional_tools`）、漏传 `<environment_context>`、或在传入高 `reasoning.effort` 时漏传 `reasoning.summary: "auto"`；`0.3.3` 因命中 `originator` / `client_metadata` 将其视为完整官方客户端而跳过了默认参数补齐。
- `0.3.4`–`0.3.5` 改为逐字段真实检查与幂等补齐（仅排除生图请求、空白/`compaction_trigger` 输入及 `memory_consolidation` 记忆提炼请求）：
  1. **`Responses Lite` 与 `additional_tools`**：只要未显式传 `x-openai-internal-codex-responses-lite: false`，若 `input` 已含 `additional_tools` 则直接保持 `RLite` 并清理冗余顶层 `tools`；否则按模型 `use_responses_lite` 与工具兼容性自动打包 `additional_tools` 并开启 `RLite`；
  2. **`reasoning`、`minimal` 档位兼容与 `text.verbosity`**：逐字段检查并仅补齐缺失子字段（保留调用方显式传入的合法 `effort`、`summary`、`verbosity` 与 `text.format`；在 `use_responses_lite == true` 的 `gpt-6*` / `gpt-5.6*` / `gpt-daybreak*` / `codex-auto-review` 模型上将旧版 GPT-5 的 `reasoning.effort: "minimal"` 或顶层 `reasoning_effort: "minimal"` 自动归一化为最低支持档位 `"low"`，避免上游 `400 Unsupported value: 'minimal'`；未显式传 `"summary": "none"` 且生效 `effort != "none"` 时一律补齐 `summary: "auto"`，启用 `RLite` 时补齐 `context: "all_turns"`）；
  3. **身份句与 `<environment_context>` 块**：只要入站 `User-Agent` 非官方 Codex 客户端家族（即使下游中转塞了 `originator` 或 `client_metadata`），均全文扫描 `instructions` 与 `input`（不截断长消息中的 `<environment_context>`），仅补齐实际缺失的 `You are Codex...` 或 `<environment_context>` 块，已有块绝不重复注入。

### 29.2 `reasoning` 回放项外层 `id`（`rs_*`）剥离与外源 `encrypted_content` 清洗（`item_id.go`）

- 实证确认：在 `store: false` 下，OpenAI 的 Fernet `reasoning.encrypted_content`（`gAAAA...`）密文内部已绑定签发时的权威 `item_id`；外层 `reasoning.id` 仅用于做一致性断言，一旦下游转发站在做协议转换或重排时改坏外层 `rs_*` ID，即触发上游 `400 invalid_encrypted_content: Encrypted content item_id did not match the target item id`；而剥离外层 `id`、保留合法 `encrypted_content` 时，上游直接从密文恢复完整推理上下文并返回 `200 OK`，同时完整保留多轮前缀缓存命中。
- `sanitizeReasoningReplayItem` 对 `input` 中的 `reasoning` 条目统一执行：
  1. 始终剥离外层 `id`（消除无密文 `rs_*` 的 404 与下游改坏 `rs_*` 的 400）；
  2. 校验 `encrypted_content` 是否为合法的 OpenAI Fernet Base64/Base64URL 令牌（`gAAAA` 前缀且长度 `>= 64`），自动剥离空值及外源厂商签名（如 Anthropic `Eqgf...`、`sup2api-anthropic-thinking-v1:...` 或火山方舟密文，消除 `400 Encrypted content could not be decrypted or parsed`），并在缺失 `summary` 数组时补齐 `"summary": []`。

## 30. 0.3.6：移除默认提示词注入，完善 `sub2api-codex-cli` 双签名自动补齐（2026-12-02，用户要求；无迁移，可滚动）

### 30.1 移除默认提示词注入（`context_inject.go`、`upstream.go`、`manifest.json`）

- 按用户要求移除 0.3.2 引入的默认 `You are Codex...` `developer` 身份句与当日 UTC `<environment_context>` `user` 块合成注入，同时从清单 `passHeaders` 与 `codex.PassHeaders` 中移除仅服务于该识别逻辑的 `"user-agent"` 与 `"originator"`，完整保留调用方自身的系统/开发者指令与输入消息层次（若真实 Codex 客户端自带 `<environment_context>`，会话锚点计算仍自动跳过它以定位真实用户消息）。
- 28–29 节的 `Responses Lite`（`additional_tools` 打包）、推理档位默认值、`minimal -> low` 归一化、`reasoning.summary: "auto"`、`text.verbosity`、无状态会话首轮缓存锚点与 `input[i].id` 规范化清洗全部保留不变。

### 30.2 修复 `Content-Encoding: zstd` 桥接请求下 `x-codex-turn-state` 自动回放与异常驱逐（`http_client.rs`、`turn_state.rs`）

- 核心 `clitransport` 按 `ZstdCompressionRule` 预先将发往 `/backend-api/codex/responses` 的请求体压缩为 `Content-Encoding: zstd` 后交给 `sub2api-codex-cli`；此前 `http_client.rs` 因 `!has_content_encoding` 条件跳过了预压缩请求体的 JSON 扫描，导致无状态多步工具调用循环未能触发 `TurnStateStore` 回放。
- `0.3.6` 在 `CodexHttpPool::execute_traced` 中透明解压 `zstd`/`gzip` 请求体以执行回合扫描与推理签名补齐（发生修改时按原压缩配置重新流式 Zstandard level 3 压缩，未修改时零拷贝直发原始字节）：
  1. 同轮后续工具输出续接请求未带 `x-codex-turn-state` 时自动回放已缓存令牌；
  2. 多步工具续接返回 `200 OK` 但上游未重复下发 `x-codex-turn-state` 时自动刷新缓存 TTL；
  3. 上游返回非 2xx 状态码或 SSE 流内出现 `"error"` / `"response.failed"` 事件时立即驱逐该令牌，进入下一用户轮次时自动清除。

### 30.3 上游 `reasoning.encrypted_content` 推理签名缓存与无状态自动回填（`reasoning_cache.rs`）

- 核心 `/v1/chat/completions` 适配层（`LossReasoning`）以及部分剥离签名的下游转发站无法在多轮历史或工具调用续接中回传 Responses 专属的 `reasoning.encrypted_content`（`gAAAA...`）。
- `sub2api-codex-cli` 新增 `ReasoningCache`（最多 2048 个活跃线程、单线程最多 256 个签名项、2 小时 TTL，按 `(account_scope, thread_id)` 严格隔离）与零延迟流式旁路观测器 `ReasoningStreamObserver`（支持明文、`gzip`、`zstd` SSE 流及 JSON 响应）：
  1. 实时捕获 `response.output_item.done` 中合法的 `reasoning.encrypted_content`（剥离外层 `id`，保留 `summary` 与 `encrypted_content`），将其关联至紧随其后的 `function_call` / `custom_tool_call`（`call_id`）或 `assistant` 消息（裁剪空白后的文本 SHA-256 前缀），同时保留前置 `assistant` 文本对应的推理项作为工具调用轮客户端丢弃 `assistant.content` 时的 `pre_msg_fallback`；
  2. 后续同账号同线程请求到达时，对每个锚点检查前方连续 `reasoning` 块是否已包含相同 `encrypted_content`（幂等去重），仅将缺失的 `reasoning` 项按原始顺序回填至目标 `assistant` 消息或首个关联工具调用之前。
- 测试：`next/codex-cli/src/reasoning_cache.rs`（`caches_from_sse_and_backfills_tool_calls_and_messages_idempotently`）、`next/codex-cli/src/server.rs`（`bridge_zstd_mode_replays_turn_state_and_backfills_reasoning_signatures`）及 `next/plugins/codex` 全套单测。

## 31. 0.3.7–0.3.9：升级对齐官方 Codex CLI `0.173.0`、`turn_metadata` 全量字段与沙箱系统家族对齐及按系统终端预设（2026-12-02，用户要求；无迁移，可滚动）

- 对照官方 `openai/codex` `rust-v0.172.0..rust-v0.173.0` 完整提交差异及线上双密钥线级抓包对比，将 `codex` 插件（`0.3.7`–`0.3.9`）、原生前端预设（`CodexAuthForm` / `CodexSettings`）与随包 `sub2api-codex-cli`（`Cargo.toml` `0.173.0`）同步升级对齐：
  1. 出站权威头 `version` 升至 `"0.173.0"`，默认 `user-agent` 升至 `codex_cli_rs/0.173.0 (<OS>; <arch>) <terminal>`（覆盖 `/backend-api/codex/responses`、`/wham/*` 与 `auth.openai.com` 登录/刷新令牌请求；无 `TERM` 环境变量的容器/后台进程不再回退 `unknown`，改按宿主系统自动取内置默认终端 `xterm-256color` / `Apple_Terminal/455` / `WindowsTerminal`）；原生表单（`UserAgentPresetPicker` / `uaPresets.ts`）兼容识别已存的旧版 `0.172.0` 预设字符串，按各操作系统提供默认终端项与内置终端/Shell 列表（如 Windows 内置默认 `WindowsTerminal` 及 `powershell`、`pwsh`、`cmd` 等，macOS / Linux 内置 `zsh`、`bash`、`fish` 等，移除 `unknown` 项），并在“终端与 Shell”下拉框中支持选择“自定义终端 / Shell…”直接输入任意自定义终端标识（保持当前操作系统与版本选中不丢失）；
  2. 对齐 `0.173.0` `responses_metadata.rs` 移除 `client_metadata.mcp_attribution`（Go 插件白名单原本即剥离，独立 CLI `wire.rs` 同步列入剥离键）；
  3. `x-codex-turn-metadata` 全量 22 键对齐与跨系统沙箱家族防漏：当下游客户端传入 `codex_version` 时统一覆盖为 `OfficialVersion`（`"0.173.0"`）；将 `windows_elevated`、`bwrap`、`linux_bubblewrap` 与非标代理值 `seccomp` / `linux` 一并纳入按出站 `User-Agent` 操作系统家族对齐（如 Windows 客户端带 `windows_elevated` 经 Linux `User-Agent` 转发时自动重写为 `landlock`，Windows `User-Agent` 下保留 `windows_elevated`，显式 `"none"` 保持跨平台原值）；对未携带 `client_metadata` 的裸外接 `"turn"` 请求自动补齐缺省 `sandbox_mode`（`sandbox == "none"` 时为 `"danger-full-access"`，其余为 `"workspace-write"`）、`history_initialization: "new"`、`thread_source`（子代理 `"subagent"` / 根会话 `"user"`）、`turn_trigger`（`"user"` / `"memory_consolidation"`）与 `analytics_enabled: true`，使外接 API 与官方 Codex 客户端的 `x-codex-turn-metadata` 达到 22 键 100% 集合一致；
  4. 官方 `0.173.0` 的内置 `models.json`、`x-codex-beta-features: remote_compaction_v2`、`ThreadContextIds`（`at_<uuidv5>` / `msg_<uuidv5>`）及 `reqwest 0.12.28` TLS/HTTP2/zstd 传输栈无变化，升级不改变现有会话与前缀缓存亲和。

## 32. 0.3.10：每账号固定 `installation_id` 与随包 Rust CLI 懒过期 4 槽位会话池（2026-12-03，用户要求；无迁移，可滚动）

### 32.1 固定每账号 `installation_id`（`internal/codex/client_shape.go`）

- 此前当下游转发站/多实例客户端传入不同的 `client_metadata.x-codex-installation-id`（或跨 API Key/不同终端）时，插件对入站 `clientInst` 做账号加盐映射，导致同一个上游 ChatGPT 账号对外呈现数十个甚至上百个不同的 `installation_id`，叠加高并发新会话触发 ChatGPT 后端 `429 turn_rate_limit_exceeded`。
- `0.3.10` 起 Go 插件严格对每个账号固定发送其专属的 `installation_id`（即 `acc.InstallationID`；未持久化时确定性派生单账号固定 UUID 并固化），忽略下游客户端传入的 `x-codex-installation-id`，同步统一写入出站 `client_metadata.x-codex-installation-id` 与 `x-codex-turn-metadata.installation_id`。

### 32.2 随包 Rust CLI `mini-moka` 懒过期有界会话池（`next/codex-cli/src/session_pool.rs`）

- **职责边界**：Go 插件仅负责协议转换、凭证注入、固定 `installation_id` 与透传插件设置（内部桥接头 `x-sub2api-codex-pool-size` 与 `x-sub2api-codex-pool-ttl-min`），不做冗余会话池状态；所有会话槽位收敛、UUIDv7 签发与过期淘汰全部在随包 `sub2api-codex-cli`（`CodexHttpPool`）内完成，且上述两个内部配置头在抓包采集与发往上游前被剥离，绝不泄漏到上游。
- **懒过期与滑动续期机制**：使用开源 `mini-moka`（`sync::Cache` + `time_to_idle`，无后台常驻定时器线程，接近 Redis 被动惰性 TTL）按 `(account_scope, slot_idx)` 维护有界槽位：
  1. 默认配置 `session_pool_size = 4`（可配 `0..64`，`0` 为禁用收敛直接透传）、`session_ttl_minutes = 240`（可配 `5..1440` 分钟）；支持通过插件设置页（`CodexSettings.vue`）动态调整并实时下发给 `sub2api-codex-cli`。
  2. 每个已绑定的逻辑会话命中对应槽位时，`Cache::get` 自动重置 `time_to_idle`（滑动延长 `TTL`）。
  3. 当存在空槽位（初始未满 `< pool_size`，或已有槽位因超过 `TTL` 未访问而惰性过期失效）时，自动签发一个全新的 UUIDv7 ID 填入该空槽位，实现会话 ID 随空闲窗口定期自动刷新。
  4. 当全部 `pool_size` 个槽位均在 `TTL` 内活跃时，新会话/溢出逻辑会话按 `last_used_seq` 复用最近最少使用（LRU）的活跃槽位，并发子代理场景下自动规避与 `x-codex-parent-thread-id` 发生同槽冲突（当 `pool_size > 1`）。
- **逻辑轮次状态与签名缓存严格隔离**：`http_client.rs` 在读取入站逻辑 `thread-id` 之后、`SessionPool` 重写出站请求之前捕获逻辑 `thread_key`，使 `TurnStateStore`（`x-codex-turn-state`）与 `ReasoningCache`（`reasoning.encrypted_content`）继续按 `(account_scope, logical_thread_id)` 隔离存储，多路并发对话共享同一个出站槽位 ID 时绝不会串台或互相驱逐；同时槽位 ID 映射同步覆盖出站 HTTP 头（`thread-id`、`session-id`、`x-client-request-id`、`x-codex-window-id`、`x-codex-parent-thread-id`、`x-codex-turn-metadata`）与请求 JSON 体（`prompt_cache_key`、`client_metadata`、`x-codex-turn-metadata` 及历史条目 `internal_chat_message_metadata_passthrough` 关联 ID）。
- 测试：`next/codex-cli/src/session_pool.rs`、`next/codex-cli/src/server.rs`（`bridge_pools_excess_sessions_and_isolates_turn_state_and_reasoning`）、`next/plugins/codex/internal/codex/body_test.go`、`agent_test.go`、`ui/native/src/CodexSettings.spec.ts`。

## 33. 0.3.11：随包 Rust CLI 独立 5 槽位 / 10 分钟 `root_turn_id` 懒过期池，消除单轮并发 `429 turn_rate_limit_exceeded`（2026-12-03，用户要求；无迁移，可滚动）

### 33.1 线级排查实证

- 线上针对 `0.3.10` 同账号在 `429 turn_rate_limit_exceeded`（`600` 秒线性倒计时）窗口内的 `codex-trace` A/B 对照实证确认：当出站单轮请求携带 `root_turn_id == turn_id` 时即使复用已收敛的 `thread-id`/`session-id` 仍直接触发 `429`（因为 ChatGPT 后端按每 10 分钟最多 5 个独立 `root_turn_id == turn_id` 根轮次限流）；而将 `root_turn_id` 复用已有合法 UUIDv7 且保证 `turn_id != root_turn_id` 时，在同一账号 `429` 冷却期间连续发起全新逻辑单轮会话依然直接 `200 OK`。

### 33.2 独立 `SlotPool` 与配置透传（`next/codex-cli/src/session_pool.rs`、`internal/codex/agent.go`）

- **抽象与零重复**：将 `next/codex-cli/src/session_pool.rs` 中的槽位管理提炼为共享 `SlotPool`（`mini-moka` `sync::Cache` + `time_to_idle` 懒过期与 LRU 溢出复用），同一机制同时驱动 per-account 的两个正交有界池：
  1. **会话/线程池**：默认 `session_pool_size = 4`、`session_ttl_minutes = 240`（`0..64`、`5..1440` 分钟）；
  2. **根轮次（`root_turn_id`）池**：默认 `turn_pool_size = 5`、`turn_ttl_minutes = 10`（`0..64`、`1..1440` 分钟，内部桥接头 `x-sub2api-codex-turn-pool-size` / `x-sub2api-codex-turn-ttl-min` 与环境变量 `SUB2API_CODEX_TURN_POOL_SIZE` / `SUB2API_CODEX_TURN_TTL_MINUTES`；发出前一律剥离不外泄）。
- **轮次收敛规则**：每个账号最多活跃 `turn_pool_size`（默认 5）个 `root_turn_id` UUIDv7 槽位；存在空槽位或空闲超过 `turn_ttl_minutes`（默认 10 分钟）懒过期时自动签发新 UUIDv7，超出 5 个并发根轮次时按 LRU 复用活跃槽位并延展其 TTL（子代理请求优先继承并共用其 `parent_turn_id`/`parent_root_turn`），同时强制确保出站 `x-codex-turn-metadata` 与 JSON 体 `client_metadata` 中的 `turn_id != root_turn_id`。即使将 `session_pool_size` 设为 `0` 禁用会话池，独立的 `root_turn_id` 池仍按设置独立生效。
- **测试**：`next/codex-cli/src/session_pool.rs`（`bounds_root_turns_to_five_with_independent_ttl_and_ensures_turn_id_differs`）、`next/codex-cli/src/server.rs`（`bridge_pools_excess_sessions_and_isolates_turn_state_and_reasoning`）、`next/plugins/codex/internal/codex/agent_test.go`、`execute_test.go`、`ui/native/src/CodexSettings.spec.ts`。

## 34. 0.3.12：修复会话 ↔ 根轮次亲和绑定、多级子代理关联、UUIDv7 单调时序与记忆请求豁免（2026-12-03，用户要求；无迁移，可滚动）

- **归属会话亲和与防跨会话漂移（`next/codex-cli/src/session_pool.rs`）**：每个 `root_turns` 槽位记录归属的根出站会话 ID（`owner_session`），溢出复用优先选取属于同一出站 `thread-id` / `parent_thread_id` 的 LRU 活跃槽位，不再在不同会话槽位间横跳。
- **多级子代理与记忆提炼请求精确区分**：`root_turn_id` 优先按 `orig_root_turn_id` 路由并保持 `parent_turn_id` 与父轮次真实出站 `turn_id` 一致（修复多级嵌套 `Root -> Child -> Grandchild` 时 `root_turn_id` 分裂与 `parent_turn_id` 断链）；`patch_turn_metadata_json` 将 `root_turn_id` 与 `turn_id` 拆开按需更新，并对 `request_kind == "memory"`（无 `root_turn_id`）请求跳过 `root_turn_id` 分配与注入。
- **UUIDv7 单调时间序对齐**：按确定性低 80 位保留同轮连续性的前提下，单调校验并对齐 `thread_id <= context_window_id <= root_turn_id < turn_id` 与 `child.parent_turn_id == parent.turn_id`，消除 Go 无状态哈希日期早于池化新槽位的时间序倒挂。
- **测试**：`next/codex-cli/src/session_pool.rs`（`nested_subagents_share_root_turn_preserve_parent_turn_and_skip_memory_requests`、`root_turn_overflow_prefers_same_session_slot_without_cross_session_drift`）。

## 35. 0.4.0：插件协议 3（2026-12-04，讨论串 #25；需核心 ≥0.2.0，`hostCompat: ">=0.2.0 <0.3.0"`；存量账号由核心迁移 0130 处理，插件自己没有迁移；契约见 CONTRACTS §83.3、§110、§112.18、§121）

协议 3 里账号插件只声明自己对外的协议，协议转换由核心一侧的转换器做、由账号决定是否开放。codex 的转发逻辑没有变，变的只有清单：

- **声明协议只有 `openai.responses`**，`answer: "passthrough"`：上游的回答就是 Responses 协议，核心直接中继，不经插件。
- **同平台适配声明删除**，换成账号类型上的两个字段：

  ```json
  "suggestedProtocols": ["openai.chat", "openai.images"],
  "conversionOptions": {
    "openai.images": { "model": "gpt-6-luna" }
  }
  ```

  （0.4.0 还分 `openai.images_edit`；0.5.0 随插件协议 4 并入 `openai.images`，CONTRACTS §156。）`suggestedProtocols` 只是建议：控制台新建 codex 账号时在“额外开放协议”里预先勾选这两项，管理员可以改；经接口创建账号时不带 `extra_protocols` 就一个都不开。`conversionOptions` 的 `model` 是生图转换的驱动模型（与插件常量 `ImageChatModel` 同值）；没写的话这个生图协议在账号上不可勾选，请求到不了 codex 账号（CONTRACTS §121.3）。
- **存量账号不用动**：升级时核心的迁移 0130 把原来默认开放的 `openai.chat`、`openai.images`、`openai.images_edit` 写进每个 codex 账号的 `extra_protocols`（账号原来用“本平台协议”关掉的照样不开），服务的协议与升级前相同（CONTRACTS §110.10）；之后迁移 0132 把 `openai.images_edit` 并入 `openai.images`。
- **不想让某个账号接 chat 或出图**：在账号的“额外开放协议”里取消对应的勾选（此前是在“本平台协议”里取消）。
- 请求与上报的模型（21.2）、账号测试（21.3）不变：`BuildTestRequest` 仍按核心给的 `protocols` 取第一个 `openai.responses`、`openai.chat`、`openai.images`。

## 36. 0.6.0：原生 Responses WebSocket（完整 Codex 指纹）与 HTTP 指纹补齐（2026-12-06，讨论串 #27；需核心 ≥0.3.2，`hostCompat: ">=0.3.2 <0.4.0"`；无迁移，可滚动；设计见 `.project-files` 的 thread27/codex-ws-design.md v5，核心契约见 CONTRACTS §157）

0.3.0 移除的 WebSocket 换一种做法回来：上游 WebSocket 由随包 `sub2api-codex-cli` 拨出并自己实现帧层（握手字节、TLS、permessage-deflate、分片、ping/pong/Close 都按官方 `codex-rs`），核心经传输桥的 `/ws` 升级与它交换消息（CONTRACTS §157），核心没有厂商代码。插件只负责**值**：握手头的值和每轮 `response.create` 消息；握手头的顺序和是否出现、`client_metadata` 的最终键序、`x-codex-turn-state`、`previous_response_id` 的本连接校验、发送时刻盖章都由辅助进程做。

### 36.1 清单

- 能力加 `platform.websocket.v1`；两个账号类型的 `endpoints` 都是 `["responses", "responses_websocket"]`。
- `quota.events` 补回 `codex.rate_limits`（CONTRACTS §142.1 的写法）：WebSocket 流内的额度事件与响应头同一套窗口。
- `passHeaders` 加 `x-client-request-id`、`x-codex-routing-hint`：只读进来以免客户端原值外泄，两者都由插件重新生成（前者是盐化后的 thread id，后者按映射后的模型）。
- 原生 WebSocket 是否生效由核心按运行时判断（CONTRACTS §157.5）：辅助进程报了 `websocket` 位、插件设置“原生 WebSocket”开着才算原生；否则这个协议按以前的方式经 HTTP 桥服务（只有勾选了转换的账号）。插件 `Init` 时用 `clibridge.Config.WithWebSocket()` 声明辅助进程支持 `/ws`（InitHost 上报的初值）；设置开关在 `Configure` 之后才知道：每次 `Configure` 都调 `(*clibridge.Bridge).SetWebSocket(Plugin.UpstreamWebSocket())`（辅助进程支持 && 开关开），SDK 在这次 Configure 的回答里带上 `upstream_websocket`，核心随即刷新判断（CONTRACTS §157.1、§157.5）。切换只影响新会话。

### 36.2 `BuildUpstream` 的 WebSocket 分支（`upstream.go`）

- 协议 `openai.responses_ws`：`GET wss://chatgpt.com/backend-api/codex/responses`。
- **握手头的值**（`wsHandshakeHeaders`，官方 `build_websocket_headers` + `connect_websocket`）：HTTP 请求的头去掉 `accept`、`content-type`（没有请求体）、`x-codex-turn-state`（握手不发，轮内由辅助进程放进 `client_metadata`）、`x-openai-internal-codex-responses-lite`（WebSocket 上是 `client_metadata` 的键），加上 `openai-beta: responses_websockets=2026-02-06`。其余与 HTTP 同一套函数：`authorization`、`chatgpt-account-id`、FedRAMP、`originator`/`user-agent`（账号 > 设置 > 默认）、`version` 与 `x-codex-*` 常量、盐化的 `session-id`/`thread-id`/`x-client-request-id`/`x-codex-window-id`/`x-codex-parent-thread-id`、清洗后的有界 `x-codex-turn-metadata`、`x-openai-subagent`、`x-openai-memgen-request`、`x-codex-routing-hint`，以及 `x-codex-installation-id`（36.4）。会话池的内部头照旧，另加 `x-sub2api-codex-ws-max-conns`（36.5）。核心只在建连的那一轮用这些头。
- **消息**（`codexBodyMode(..., ws=true)`）：和 HTTP 完全相同的规范化、盐化与条目 ID 映射（同盐、同映射，同一个下游会话从 WebSocket 回退到 HTTP 时上游看到的标识连贯）；所有下游（包括官方 CLI）都跑这一套。区别只有：保留 `previous_response_id`（必须是非空字符串）和 `generate`（必须是布尔），补 `"type":"response.create"`，按官方 `ResponseCreateWsRequest` 的字段顺序输出：`type, model, stream, service_tier, previous_response_id, input, tools, tool_choice, parallel_tool_calls, reasoning, store, stream_options, include, prompt_cache_key, prompt_cache_options, text, generate, client_metadata, access_programs, request_country`（`model_profile.go` 的 `wsFieldOrder`）。
- **`client_metadata`**：基础键与 HTTP 相同（盐化标识、账号的 installation id、完整版 turn metadata、`guardian_credits_requested` 等，未知键、`x-codex-turn-state`、`ws_request_header_traceparent/tracestate` 一律丢掉）；WebSocket 另加 `ws_request_header_x_openai_internal_codex_responses_lite: "true"`（判定同 HTTP 的 responses-lite）和 `x-codex-ws-stream-request-start-ms`（插件时钟，辅助进程写上游前重新盖章）。`x-codex-turn-state` 由辅助进程按连接权威处理。
- HTTP 请求体里的 `type` 字段从此删除（`ResponsesApiRequest` 没有它）。

- **轮中控制消息**（辅助进程 `ws_relay.rs` 的 `prepare_interrupt`）：
  - 官方只发一种控制消息：`{"type":"response.interrupt","response_id":…,"mode":"discard_partial_items"}`，按这个键序（官方 `codex-api/src/endpoint/responses_websocket.rs:1120-1135`，用 `serde_json::json!` 生成，codex-tui 开了 `preserve_order`）。
  - 辅助进程只保留这三个字段，按官方顺序重建。
  - `response.cancel` 在官方客户端里没有对应消息，按同样的 interrupt 发出。
  - `response_id` 不是本连接产生过的响应时不发上游，本地回 `{"type":"response.interrupt.failed","response_id":…,"error":{"code":"response_not_found",…}}`。这里不用 `error` 事件，因为核心会把 `error` 当作这一轮结束，而上游这一轮还在输出。
  - 每账号连接上限、全局 1024 条中继上限触发时，回 503，`X-Sub2api-Bridge-Error` 以 `local capacity: ` 开头（CONTRACTS §157.2）。

### 36.3 `ClassifyError`

`previous_response_not_found`、`websocket_connection_limit_reached`（60 分钟连接上限）、`websocket_message_too_large`（辅助进程按握手响应头 `x-codex-websocket-max-message-bytes` 在本地拒绝）不论状态码一律原样回给客户端、不冷却、不换号：这是连接的事，官方 CLI 会新建连接全量重发或回退 HTTP。

这三种还标成 `local_failure`：不命中管理员的状态码停用规则（如 400、413），也不计入健康统计。辅助进程因自己的连接上限拒绝打开上游 WebSocket（传输错误里带 `local capacity: `，CONTRACTS §157.9）时，`ClassifyError` 在走规则之前就回 `ACTION_FAILOVER`、不设账号效果、`local_failure`：只换号，不冷却（带 §157.9 处理的核心根本不会问插件）。

下游显式给的 responses-lite（入站头 `x-openai-internal-codex-responses-lite`、`client_metadata` 里同名的键，或 WebSocket 的 `ws_request_header_x_openai_internal_codex_responses_lite`）一律尊重：`"true"` 打开、`"false"` 关掉（设计 §3.2）。

### 36.4 HTTP 一侧的指纹补齐（设计 D12 中属于插件的部分）

- **不发 `x-codex-installation-id` 头**（2026-12-06 改，基线换成正式版 rust-v0.174.0）：这个头是 0.174.0 之后才加的（`add_responses_installation_id`），0.174.0 只把 installation id 放在 `client_metadata` 里。HTTP 与 WebSocket 握手都不带。
- **`reasoning` 缺省写 `null`**：官方 `reasoning: Option<Reasoning>` 没有 `skip_serializing_if`，HTTP 与 WebSocket 都总是带这个键。
- **turn metadata 的键序**：按官方 `CodexTurnMetadataPayload` 的字段声明顺序输出，其余键（`model`、`reasoning_effort`、`codex_version`，官方在扁平化的 `BTreeMap` 里）排在后面并按字节序；值为 null 的键不写。此前是 Go map 的字母序。
- **`client_metadata` 的键序**：官方是 `HashMap`（每个 map 随机顺序）。插件的构建必须是确定的（一致性套件：同样的输入、固定时钟得到同样的请求），所以插件按官方插入顺序写出（不再是字母序），由辅助进程在发出前用 Rust `HashMap` 重新序列化，HTTP 与 WebSocket 相同。
- **默认身份改为官方交互 TUI**（2026-12-06，用户决定，讨论串 #27）：官方 0.174.0 的 TUI 用客户端名 `codex-tui` 初始化内嵌（或后台）app server，于是 originator 是 `codex-tui`，User-Agent 是 `codex-tui/0.174.0 ({系统}; {架构}) {终端} (codex-tui; 0.174.0)`（`tui/src/app_server_connection.rs`、`app-server` 的 `initialize_processor.rs`）。插件的内置默认值（`Originator`、`UserAgent`）照此生成；授权链接、令牌刷新、用量重置、账号测试、HTTP 与 WebSocket 上游都用同一套（官方 TUI 这几处都在 app server 初始化之后发，用的是同一个身份）。
  - 系统段按 os_info 3.14.0 的规则：Linux 先读 `lsb_release -a`，读不到再读 `/etc/os-release` 和旧式 release 文件，都没有时为 `Linux Unknown`；版本号最多三段数字时统一写成 `主.次.修订`（Debian `13` 写成 `13.0.0`，Ubuntu `24.04` 写成 `24.4.0`，macOS `15.5` 写成 `15.5.0`），否则原样。
  - **旧默认值视为未设置**：账号或插件设置里存的值如果与插件旧默认值逐字相同，读取时当作没设置，跟随新默认。旧默认值是：originator `codex_cli_rs`；User-Agent 是本机按旧算法生成的 `codex_cli_rs/{0.172.0|0.173.0|0.174.0} ({旧系统段}; {架构}) {终端}`。只在读取时判断，不改库。例外：在用的 User-Agent 仍以 `codex_cli_rs/` 开头时（操作员选的预设），originator `codex_cli_rs` 保留，免得两者对不上。
  - 账号检查 `wham/accounts/check` 用的是 app server 初始化之前的身份，见 CONTRACTS §157.10；插件在 `x-sub2api-codex-wham-ua` 里给出（由当前 User-Agent 换成 `codex_cli_rs`、去掉客户端后缀得到）。
- **预热与 turn metadata**（2026-12-06）：WebSocket 上 `generate:false` 的消息是会话预热，`request_kind` 写 `prewarm`，`turn_id` 为空串，不带 `root_turn_id`、`turn_trigger`、`turn_started_at_unix_ms`、`workspace_kind`，`client_metadata` 也不带 `root_turn_id`。正式轮次中，`turn_trigger` 只在 `thread_source` 为 `user` 或 `subagent` 时补 `user`；TUI 输入框发出的轮次（`thread_source=user`、`turn_trigger=user`、非子代理）补 `workspace_kind: projectless`；标题生成这类辅助线程（`thread_source=thread_title` 等）两项都不补。辅助进程这边，由预热打开的连接丢弃 101 里的 `x-codex-turn-state`：预热不带，第一轮带预热的 `response.metadata` 给出的值（golden-0.174.0/codex-tui/ws-direct）。
- 请求头顺序、zstd 编码器、自定义 CA 时的 TLS provider 属于核心与辅助进程（CONTRACTS §157.4：核心给的头列表不表达顺序，codex 的顺序由辅助进程按官方插入顺序决定）。

### 36.5 插件设置

- `native_websocket`（布尔，默认 `true`）：关掉后插件不向核心声明原生 WebSocket，核心回到 HTTP 桥。
- `ws_max_connections`（整数 1–1024，默认 8）：每个账号同时连到上游的 WebSocket 连接数上限，由辅助进程执行；插件在每次握手的内部头 `x-sub2api-codex-ws-max-conns` 里给出（与会话池的 `x-sub2api-codex-pool-*` 一样，辅助进程读取后剥掉，不发上游）。
- 两项都在设置页（`CodexSettings`）里，`ValidateSettings` 同样校验。

### 36.6 测试

`internal/codex/ws_test.go`（握手头的值与 `ws_max_connections`、消息字段顺序与保留字段、WebSocket 的 `client_metadata` 键与键序、与 HTTP 同盐同映射、installation id 头的目标条件、原生开关）、`classify_test.go`（三个 WebSocket 错误码）、`conformance_test.go`（每个输入另作一个 WebSocket 轮，规则 11）、`execute_test.go`（HTTP 的 installation id 头）、`manifest_test.go`、`ui/native/src/CodexSettings.spec.ts`。

## 37. 0.7.0：建议协议调整（2026-12-07，讨论串 #31；需核心 ≥0.3.4，`hostCompat: ">=0.3.4 <0.4.0"`；无迁移，可滚动；核心契约见 CONTRACTS §158）

```json
"suggestedProtocols": ["anthropic.messages", "gemini.generate", "openai.chat"],
"suggestedModelProtocols": [{ "models": ["gpt-image-2"], "protocols": ["openai.images"] }],
"conversionOptions": {
  "openai.images": { "model": "gpt-6-luna" }
}
```

- 仍然只是建议：控制台新建 codex 账号时预先勾选 Messages、Gemini generate、Chat Completions，并在“模型的协议限定”里预填 `gpt-image-2` → `openai.images`（保存后其他模型的生图请求不调度到这个账号，`gpt-image-2` 也只在生图协议下服务）。经 API 创建账号不套用，存量账号不变。
- `openai.images` 不再写在 `suggestedProtocols` 里；`conversionOptions` 的键现在可以只出现在 `suggestedModelProtocols` 里（CONTRACTS §158.2）。
- 要求核心 0.3.4：旧核心不认识 `suggestedModelProtocols`（忽略这个字段），清单检查还会拒绝只出现在模型规则里的 `conversionOptions` 键。

## 38. 0.7.1：手动刷新直接查 `wham/usage`，用了重置次数后自动再查（2026-12-07，讨论串 #32，用户要求“手动刷新时直接查上游，不用缓存”“用重置卡后自动再查一次并更新快照”；需核心 ≥0.3.5，`hostCompat: ">=0.3.5 <0.4.0"`；无迁移，可滚动；核心契约见 CONTRACTS §159）

### 38.1 问题

0.1.7 删除了 `wham/usage` 查询（第 13 节），用量只由响应头被动采样。窗口用满的账号被自动停用后没有新请求，控制台点“刷新用量”只重读快照，一直显示 100%；用了官方重置次数后也要等下一次请求才更新。

### 38.2 改动

- **清单**：两种类型的 `quota` 加 `"query": true`，不加 `autoRefresh`：不定时查，只有控制台强制刷新（`GET /accounts/:id/quota?force=true`）和 38.3 会查。`headers`、`events` 被动采样照旧，仍是主要来源。本节推翻第 13 节“删除 `wham/usage` 查询”的部分，其余（判满只看 429 的头、`ClassifyError`）不变。
- **请求**（`quota.go` `BuildQuotaRequest`）：`GET https://chatgpt.com/backend-api/wham/usage`，头对齐官方交互 TUI 0.174.0 的同一请求（黄金样本 `.project-files/thread27/golden-0.174.0/codex-tui/ws-limit.json`）：`user-agent`（账号的客户端标识，第 20.2 节）、`authorization: Bearer <access_token>`、`chatgpt-account-id`（凭证里有时）、`x-openai-codex-luna-reserve: 1`、`accept: */*`；FedRAMP 账号另加 `x-openai-fedramp: true`。不发 `originator`（官方这条请求没有）。没有 `access_token` → `FailedPrecondition`，凭证不是 JSON → `InvalidArgument`。
- **发送路径**：插件只描述请求，核心的额度查询经账号出口发出；codex 声明了 `exec` + `net.direct`，核心的出口客户端被 `clitransport.Router` 包装成传输桥（CONTRACTS §143.1），所以这条请求和对话请求一样由 `sub2api-codex-cli` 发出（原生 TLS、HTTP/1.1、账号 Cookie 桶、账号代理），不走核心的 Go 直连；桥不可用时 fail-closed。核心交给桥的头是无序的 map，辅助进程对从桥来的 `GET /backend-api/wham/usage` 按官方顺序重排（`http_client.rs` `WHAM_HEADER_ORDER`，0.7.1 起覆盖所有 `/backend-api/wham/*`），并补上 `accept-encoding: zstd,gzip`；线上顺序为 `user-agent`、`authorization`、`chatgpt-account-id`、`x-openai-codex-luna-reserve`、`accept`、`accept-encoding`、`host`，与黄金样本一致。
- **解析**（`ParseQuotaResponse`）：
  - 两个槽位都读，按 `limit_window_seconds / 60` 用 `manifest.QuotaWindowKey` 命名（300 → `5h`，10080 → `7d`，其他时长 `<n>d` / `<n>h` / `<n>m`），与响应头被动采样同一函数，所以 key 一致、哪个槽位是 5 小时都无所谓；同长度两个窗口保留用得多的。
  - `used_percent` 缺失 → `utilization_unknown`；重置时刻取 `reset_at`（大于 1e11 视为毫秒），没有时 `now + reset_after_seconds`，都没有为未知；不写 `status`（和响应头一样，上游不报）。
  - **`null` 窗口**：快照按 key 合并（CONTRACTS §44.1），这次没报的 key 会保留旧值。所以应答里没有出现的 `5h` / `7d`（槽位 `null`、`rate_limit` 为 `null`、时长不可用）回成 `utilization_unknown`（没有用量、没有重置时刻），旧的 100% 不会留下；控制台显示为未知，下一次响应头采样再补上真实值。核心只用这种占位替换快照里已有的 key，计划里没有的窗口（如没有 5 小时窗口的账号）不会新增一个永久的“未知”（CONTRACTS §159.7）。
  - 401/403 → `AUTH_REJECTED`；状态 0（传输错误）、其他非 2xx、不是 JSON → `TRANSIENT`。错误只记在快照上（控制台额度单元格显示“查询失败”和原因，旧窗口保留但不当成新结果），不冷却、不禁用、不改账号状态；消息里出现的令牌替换为 `[redacted]`。
  - 应答带 `rate_limit_reset_credits.available_count`（非 `null`）时顺带写重置次数缓存（第 10.6 节的 KV），账号列表的次数徽标随之更新。
- **自动停用的账号**：核心的手动查询不看账号状态（CONTRACTS §44.7 只约束后台复查），`auto_disabled` 的账号照样能刷新。
- **用了重置次数后**（`resetcredits.go`）：`POST /reset-credits/consume` 得到 `reset` / `already_redeemed`、CLEAR 之后，插件调用 `pluginsdk.RefreshAccountQuota`（CONTRACTS §159）请核心立即查一次，结果写进快照。应答加 `usage_refreshed` 与失败时的 `usage_error`；刷新失败（上游拒绝、旧核心 `UNIMPLEMENTED`、核心错误）不影响 consume 的 200。`nothing_to_reset` / `no_credit` 等没花次数的结果不刷新。
- **重置页**（`CodexResetTab`）：consume 后 `usage_refreshed` 为真时读一次快照（`GET /accounts/:id/quota`，不带 `force`，不再请求上游），显示回落后的用量；刷新失败而有窗口被重置时，把用量标为“会在账号下一次请求后更新”并带上原因。账号列表的“使用官方重置”行操作完成后控制台重新加载列表，读到的就是刷新后的快照。
- **本次不改**：过期窗口的显示方式（用户 2026-12-07 确认保持现状）。自动解除停用和重置次数请求的头原本也列在这里，用户随后决定一并做，见第 38.5、38.6 节。

### 38.3 测试

- `quota_test.go`：请求构造（两种类型、头集合恰为官方那几项、账号自己的 User-Agent、FedRAMP、无 `originator`、三种错误码）；解析（两种槽位顺序、`reset_at` / 毫秒 / `reset_after_seconds` / 都没有 / 负值、`null` 槽位与 `null` `rate_limit` 回未知、其他时长、同长度取大、错误映射与令牌脱敏、重置次数缓存、经 SDK 的 `PlatformService` 调用）。
- `resetcredits_test.go`：consume 后经假核心（调插件的 `BuildQuotaRequest` → 假 chatgpt.com → `ParseQuotaResponse`）刷新并替换快照；刷新失败（上游 401）、旧核心、核心错误时 200 且 `usage_error` 有原因、不含令牌；被拒的 consume 不刷新。
- `manifest_test.go`：`query` 有、`autoRefresh` 无、`hostCompat` `>=0.3.5 <0.4.0`。
- 界面：`CodexResetTab.spec.ts`（刷新后显示新快照且只读不强制、刷新失败的提示、快照读不到时标为待更新）。
- 核心：`TestCodexEndToEndWireAlignment` 覆盖经 CONNECT 代理与 `sub2api-codex-cli` 的强制刷新和 consume 后刷新；`sub2api-codex-cli` 的 `wham_requests_have_the_official_header_order` 断言线上头顺序。
- 自动解除停用与全部请求经桥的测试见第 38.5、38.6 节。

### 38.4 不变的部分

判满只看 429 的响应头与 `ClassifyError`（第 9 节、第 13 节）；用满时停用与冷却的原因以 `Codex usage limit reached` 开头（`usageLimitReason`）。

### 38.5 额度回落后自动解除“用满”停用（用户决定 2026-12-07）

- 手动强制刷新、用了重置次数后的自动查询，只要 `wham/usage` 成功且显示额度已回落，`ParseQuotaResponse` 的结果就带 `automatic_state = {ACTION_CLEAR, clear_reason_prefix: "Codex usage limit reached"}`（CONTRACTS §159.5）。核心写完快照后才应用，只解除原因以这个前缀开头的自动停用和冷却：管理员停用、401/403 等其它原因的停用和冷却不动。
- “已回落”的判断偏保守：`rate_limit.limit_reached` 明确为 `false`，`allowed` 不是 `false`，至少有一个非 `null` 窗口，且每个非 `null` 窗口都有 `used_percent` 并 `< 100`。字段缺失、`rate_limit` 为 `null`、任一窗口 100% 都不解除。查询失败（401/403、传输错误、非 2xx、不是 JSON）不带状态，也就不动账号。
- 不在 `ParseQuotaResponse` 里直接调用 `SetAccountAutomaticState`：账号状态变化会让核心本次查询的租约失效，快照写不进去（CONTRACTS §159.5）。
- consume 成功后（`reset` / `already_redeemed`）**先查一次用量**，由这次查询决定账号是否解除：全部窗口回落时，查询结果带的 CLEAR 解除用满停用；只重置了 5h、周窗口仍 100% 时不解除。只有查询失败（上游拒绝、旧核心、核心错误）时，consume 才自己发带前缀 `Codex usage limit reached` 的 CLEAR（`restoreAccount`）。两条路径都只清额度用满设置的停用与冷却，令牌吊销（401）等其它原因的停用保留（组长决定 2026-12-07）。`account_restored` 表示账号此刻是否为 `active`：查询成功时读账号状态，查询失败时看 CLEAR 应答的状态。为 `false` 时界面提示“重置已生效，但账号仍处于停用（可能还有窗口用满，或因其它原因停用）”。0.7.0 的 CLEAR 不带前缀、在查询之前发出，会清掉任何自动停用。
- 测试：`quota_test.go` `TestParseQuotaResponseLiftsUsageLimit`（各种回落 / 未回落 / 失败情况，以及前缀与 `ClassifyError` 设置的原因一致）；`resetcredits_test.go`（consume 后的自动查询经假核心应用 CLEAR；`TestResetConsumeLiftsOnlyTheUsageLimit`：查询回落 → 解除；401 令牌吊销 → 保留且 `account_restored=false`；周窗口仍满 → 不解除、不发 CLEAR；查询失败时退回前缀 CLEAR，用满停用解除、401 停用保留）；界面 `CodexResetTab.spec.ts`（账号仍停用时提示 `doneNotRestored`；父组件传入新额度后不再显示重置后读到的旧快照）；核心 `TestQuotaResultAutomaticState` 覆盖冷却竞态（查询前的冷却被删，查询中新写或改写的冷却保留）；e2e `TestCodexEndToEndWireAlignment`（真实 429 用满停用 → 100% 时刷新不解除 → 回落后刷新解除且快照更新）。

### 38.6 全部上游请求都经 `sub2api-codex-cli`（用户要求 2026-12-07）

| 接口 | 原来怎么发 | 现在怎么发 | 测试 |
| --- | --- | --- | --- |
| `GET /wham/usage` | 0.7.0 没有这条（0.1.7 删除）；0.7.1 新增 | `BuildQuotaRequest` → 核心 `sendPluginCall`（`rowEgress`）→ 传输桥 → CLI；头按官方顺序 | e2e 强制刷新、`quota_test.go`、CLI `wham_requests_have_the_official_header_order` |
| `GET /wham/rate-limit-reset-credits`、`POST …/consume` | `SendAccountRequest` → 核心 `accountEgress` → 传输桥 → CLI（已经经桥）；头带 `originator`、`accept: application/json`，顺序随 map | 路径不变；头改为官方 `/wham/*` 那几项（无 `originator`、`accept: */*`），CLI 按官方顺序重排 | e2e list / consume 头断言、`resetcredits_test.go`、`agent_test.go`、CLI 头顺序测试 |
| 令牌刷新 `auth.openai.com/oauth/token` | `BuildRefreshRequest` → 核心 `refresh_renew`（`rowEgress`）→ 传输桥 → CLI | 不变（已经经桥） | e2e 第 9 步 refresh-credentials |
| 设备码登录、Sign in with Codex 换令牌 | 路由调用 `pluginsdk.Fetch`（proxy ticket）→ `FetchWithProxyTicket` → `egressClient` → 传输桥 → CLI | 不变（已经经桥） | e2e 登录步骤 |
| `GET /wham/accounts/check` | CLI 自己在对话 / WS 前发出 | 不变；头顺序也由同一张 `WHAM_HEADER_ORDER` 排（与原顺序一致） | CLI 测试、e2e |
| 账号测试 `BuildTestRequest` | 核心 `testrun`（`rowEgress`）→ 传输桥 → CLI | 不变 | e2e 账号测试 |
| 对话 HTTP | 网关 `Accounts.Egress` → 传输桥 → CLI | 不变 | e2e 对话 |
| 对话 WS | 桥 `/ws`（原生 WS）；开关关闭时 HTTP 桥，核心不直拨 | 不变 | 既有 WS 测试 |
| Monitor 探测 | codex 没有 Monitor | — | — |

- 核心加固：账号配置的代理不可用时，`clitransport.Router.WrapEgress` 原来返回未包装的客户端（会由核心 Go 传输发出），现在 fail-closed（`core.ErrUpstreamTransportLocal`），见 CONTRACTS §159.6。
- 证明：e2e 第 10 步断言 mock 上游收到的每一个请求都带 `Accept-Encoding: zstd,gzip`（只有辅助进程会补这个值，核心 Go 传输补的是 `gzip`）。

## 39. 0.7.2：重置后再读用量，用完后控制台关闭详情并刷新这一行（2026-12-09，讨论串 #41；`hostCompat` 仍为 `>=0.3.5 <0.4.0`；无迁移，可滚动；核心契约见 CONTRACTS §160）

- 线上问题：用了重置次数后，账号列表的徽章从 ×2 变成 ×1，但这一行仍显示“自动禁用”和 100%，重置页还弹出“重置已生效，但账号仍处于停用”的警告；刷新整页后才显示启用、0%。两个原因：控制台没有途径让列表重新加载；consume 后立即的用量查询有时还读到用满（上游尚未更新，或核心的查询租约被占用、返回了旧快照）。
- consume 成功、查询成功但账号仍不是 `active` 时，等 1.5 秒、3 秒各再查一次（`usageRetryDelays`），账号变为 `active` 就停；仍由查询决定（第 38.5 节：窗口仍满不解除）；再查失败或路由剩余时间不够（`usageRetryMargin` 8 秒）时停止。第一次查询就失败时仍按 38.5 节由 consume 发带前缀的 CLEAR。
- 重置页在 consume 成功后（含 `account_restored=false`）先 toast、读用量、重读次数，再 emit `changed`；控制台关闭账号详情并重新加载列表（CONTRACTS §160.1）。拒绝和出错不 emit。老控制台忽略这个事件。

## 40. 0.7.3：对齐官方 `codex-rs` 0.175.0、固定窗口 User Turn 配额放行与 529 粘性淘汰（2026-12-10；`hostCompat` 仍为 `>=0.3.5 <0.4.0`；无迁移，可滚动；核心契约见 CONTRACTS §162）

1. **对齐官方 `codex-rs` `rust-v0.175.0` 请求头、版本标识与 `x-codex-turn-metadata`**：
   - `OfficialVersion`、`sub2api-codex-cli` 二进制版本与 `CodexAuthForm` / `CodexSettings` 内置预设版本升级为 `0.175.0`（保留 `0.172.0`、`0.173.0`、`0.174.0` 历史预设识别与默认交互 TUI 身份 `codex-tui/0.175.0 (…) … (codex-tui; 0.175.0)`）。
   - 对齐 `codex-rs/core/src/client.rs` `add_responses_installation_id`（`0.175.0` 正式启用）：HTTP `POST /backend-api/codex/responses` 与原生 WebSocket 握手均权威输出 `x-codex-installation-id: <账号固定 installation_id>`，在 `HTTP_HEADER_ORDER` 与 `WS_HEADER_ORDER` 中精确排在 `x-codex-guardian` 之后、`traceparent` 之前；`/backend-api/wham/*` 与 `auth.openai.com` 保持不带该头。
   - 出站 `x-codex-turn-metadata` 剥离仅用于本地 MCP `_meta`（`build_turn_metadata_mcp_meta`）的 `codex_version` 键，保持与官方 `/responses` 报文集合一致。
2. **修复 `RootTurnPool` 与 `SessionSlotPool` 滑动续期导致的真实 User Turn 不更新与被钉死（`next/codex-cli/src/session_pool.rs`）**：
   - 根因：旧版 `SlotPool` 用 `mini-moka` `time_to_idle` 滑动空闲缓存同时承载会话与 `root_turn_id`（每次命中续期 10 分钟），且强制令所有请求的 `turn_id != root_turn_id`、满槽时优先按 `owner_session` 把同一会话后续用户轮次钉回旧 `root_turn_id`，导致持续流量下 5 个旧根轮次永不轮换，配额内的真实新 User Turn 无法以官方 `root_turn_id == turn_id` 形态放行。
   - 改为确定性双池：
     - **`RootTurnPool`（默认 5 槽 / 10 分钟固定窗口 `expires_at = created_at + turn_ttl`）**：WebSocket 预热帧（`generate: false` / `request_kind: "prewarm"`）与无根 `memory` 请求豁免，不消耗根轮次配额且保留预热帧 `turn_id: ""`；配额有空闲槽位时，真实根用户轮次（`!is_subagent`）直接入槽并在整轮工具续接中输出官方标准 `root_turn_id == turn_id`，同一会话的下一轮真实用户提问继续分配新槽位而非钉回旧槽；仅当固定 10 分钟窗口内真实根轮次超过 `turn_pool_size` 时才借用活跃槽位（优先同 `owner_session`，保持 `turn_id != root_turn_id`）且**绝不延长槽位 `expires_at`**，持续突发流量下仍严格按时轮换释放；通过 `turn_id_map` 与 `root_lineage` 保证 `Root -> Child -> Grandchild` 子代理链的 `parent_turn_id` 与父轮次真实出站 `turn_id` 精确一致。
     - **`SessionSlotPool`（默认 4 槽 / 240 分钟空闲 TTL + `3 × ttl` 硬上限）**：仅槽位绑定的主逻辑会话命中时续期 `idle_deadline`，超额并发会话借用槽位绝不续期，防止槽位被永久锁死。
   - 池化改写 `thread-id` / `turn_id` 时同步重算 `input[]` 中绑定 `thread_id` 的 `at_<uuidv5>`、`msg_<uuidv5>`、早于池化线程时间戳的客户端 UUIDv7 条目（保持低 80 位稳定，满足 `thread_ts < item_ts <= turn_ts`）以及 `internal_chat_message_metadata_passthrough.turn_id`，消除线程头与提示词条目 ID 失配。
3. **修复 `529 server_is_overloaded` 过载副本粘性钉死与合成上下文误判（`http_client.rs`、`ws_upstream.rs`、`ws_relay.rs`、`turn_state.rs`、`cookies.rs`、`reasoning_cache.rs`）**：
   - 新用户轮次（`!scan.is_tool_continuation`）在辅助进程入口主动剥离下游客户端或外层中转残留的旧 `x-codex-turn-state` 请求头；`turn_state.rs` 在任意非 2xx（含 `529`、`5xx`、`429`）响应时立即淘汰缓存的 `x-codex-turn-state`，WebSocket `observe_upstream` 收到 `error` / `response.failed` 时同步清空连接内 `TurnTracker` 状态。
   - `ChatGptCookieStore::evict_routing_affinity` 在 HTTP 非 2xx、WebSocket 握手被拒、以及 HTTP SSE / JSON 或 WebSocket 流内出现 `error` / `response.failed` 时立即清除上游负载均衡粘性 Cookie（`__oailb`、`__cflb`），同时保留 Cloudflare 盾 Cookie（`__cf_bm`、`cf_clearance`、`cf_chl_*`），使重试与下一轮立即切到健康后端副本。
   - Go `isSyntheticUserContextText` 与 Rust `scan_responses_turn` 统一跳过 `<environment_context>`、`<time_reminder>`、`<turn_aborted>` 与独立 `<system-reminder>…</system-reminder>` 合成 `user` 注入块，并将 `compaction` / `compaction_summary` 识别为同轮续接，防止工具轮被误判为新用户轮次。

## 41. 0.7.4：默认模型加上 gpt-6.3-astra（2026-12-12，讨论串 #46，用户要求；`hostCompat` 仍为 `>=0.3.5 <0.4.0`；无迁移，可滚动）

- 两种账号类型的 `defaultModels` 最前面加 `gpt-6.3-astra`（排在 `gpt-6.2-astra` 前），其余不变；openai 0.7.2 的 API Key 账号默认模型同样加在最前。`modelProfileFor` 把它归入 `gpt-6.2-astra` 那一组（Responses Lite、默认 reasoning effort `low`、verbosity `low`、node_repl 自动审查）。价格不在插件里，未改动。
- 依据：OpenAI 官方定价页（developers.openai.com/api/docs/pricing，2026-12-12 查询）已列出 `gpt-6.3-astra`，官方价与 `gpt-6.2-astra` 相同。ec2pool 已于 2026-12-12 手工配好价格（`model_prices` 表达式价），74 个在用 codex 账号的模型列表也已由管理员加上这个模型。
- 已有账号的模型列表不变，要用新模型请在账号上手动添加。`DefaultTestModel` 仍为 `gpt-6-luna`。
- 测试：`session_parity_test.go` 的模型期望表加 `gpt-6.3-astra`。

## 42. 0.7.5：同步升级对齐官方 `codex-rs` `rust-v0.177.3`（2026-12-12，用户要求；`hostCompat` 仍为 `>=0.3.5 <0.4.0`；无迁移，可单独热升级或滚动）

- 对照官方 `openai/codex` `rust-v0.175.0..rust-v0.177.3` 完整提交差异与 `Cargo.lock`，将 `codex` 插件（`0.7.5`）、随包 `sub2api-codex-cli`（`0.177.3`）与原生前端预设统一升级至最新正式版 `rust-v0.177.3`：
  1. 出站权威头 `version` 升为 `"0.177.3"`，默认交互 TUI 身份升为 `codex-tui/0.177.3 (<OS>; <arch>) <terminal> (codex-tui; 0.177.3)`；原生前端预设（`uaPresets.ts`）同步输出 `0.177.3` 并向后兼容识别 `0.172.0`–`0.175.0` 已存预设；
  2. `sub2api-codex-cli` 的 `Cargo.lock` 同步官方 `rust-v0.177.3` 的 `zstd-sys` 版本至 `2.2.0+zstd.1.6.0`（`libzstd 1.6.0`），其余传输指纹依赖（`reqwest 0.12.28`、`rustls 0.23.46`、`aws-lc-rs 1.18.1`、`rustls-webpki 0.103.16`、`tungstenite` / `tokio-tungstenite` 官方 fork commit）与 `ResponsesApiRequest` / `ResponseCreateWsRequest` 报文结构、请求头顺序、`models.json` 保持不变；
  3. 对齐官方 `0.177.3` `login/src/oauth/device.rs`，设备码申请（`POST /auth/device/start` 与独立 CLI `--device-auth`）拒绝含控制字符的 `user_code`。

## 43. 0.7.6：修复原生 WebSocket 多轮会话 `RootTurnPool` 帧级优先级与增量工具续接保轮（2026-12-12，用户要求；`hostCompat` 仍为 `>=0.3.5 <0.4.0`；无迁移，可单独热升级或滚动）

- **问题根因**：原生 WebSocket 建连后 `ConnState.logical_headers` 仍保留握手首帧的 `x-codex-turn-metadata` 请求头，而 `SessionPool::rewrite_outbound_request` 的 `pick_meta_str` 此前优先读取请求头再读帧 JSON 体。这导致：(1) 官方 Codex TUI 以 `prewarm` 帧（`request_kind: "prewarm"`）建连时，后续所有真实 User Turn 都读到握手头的 `"prewarm"` 而被豁免绕过 `RootTurnPool`；(2) 以真实首轮建连时，同一连接后续 User Turn 都读到首轮的 `turn_id` / `root_turn_id` 而被改写回首轮槽位；(3) 不传 `turn_id` 的通用客户端在 WebSocket 上发增量工具续接（`previous_response_id` + 仅 `function_call_output`）时，插件因增量帧无 `user` 消息生成的临时 `turn_id` 会额外占用新根轮次槽位。
- **修复（`next/codex-cli/src/ws_relay.rs`、`next/codex-cli/src/session_pool.rs`）**：
  1. `ConnState::new` 从连接级 `logical_headers` 剥离仅属于握手首帧的 `x-codex-turn-metadata`，并在 `SessionPool::rewrite_outbound_request` 中改为优先读取当前请求/帧 JSON 体的 `x-codex-turn-metadata` 与 `client_metadata`（仅无请求体的握手阶段回退读头）；
  2. `ConnState` 记录本连接 `prewarm` 产生的响应 ID（随 `MAX_TRACKED_RESPONSE_IDS` 有界淘汰）与当前活跃轮次的逻辑 `(turn_id, root_turn_id, parent_turn_id)`：续接 `prewarm` 响应的首个真实轮次（含 `input: []` 恢复历史空增量轮）正常进入 `RootTurnPool` 分配槽位（配额内 `root_turn_id == turn_id`，超出 5 槽 / 10 分钟固定窗口才借用活跃 `root_turn_id` 且 `turn_id != root_turn_id`）；续接非 `prewarm` 响应且无新 `user` 消息的增量工具续接帧自动沿用当前轮次逻辑 ID，零额外占槽。
- **测试**：`ws_relay::tests::ws_prewarm_handshake_admits_real_turns_and_reuses_only_on_overflow`、`ws_relay::tests::ws_direct_turn_handshake_and_incremental_tool_followups_preserve_quota`、`session_pool::tests::rebinds_input_uuidv5_items_client_v7_timestamps_and_passthrough_turn_id`。

## 44. 跨节点共享状态的键布局（codex 0.7.7 起；拆键与 Cookie CAS 随 0.7.8，讨论串 #71；0.8.0 起迁入 Go `internal/telemetry`，见第 50 节）

辅助进程 `sub2api-codex-cli` 的按账号状态存在核心的插件 KV 里（Redis 键 `plugin:kv:codex:hs:<key>`），经插件的本机状态服务 `codex-state.sock`（`internal/codex/statesvc.go`：`/v1/get_many`、`/v1/set`、`/v1/set_many`、`/v1/delete`、`/v1/cas`，键只许以 `pool:`、`ck:`、`ts:`、`ac:`、`ws:` 开头）读写。读→改→写一律用比较后写（`state_backend::update`，冲突时在赢家的值上重算；存储报错时 fail-closed。0.7.10 起读写没有自己的时限，跟随发起它的请求，请求取消就停，见第 48 节、CONTRACTS §157.9）。下表的 `<scope>` 是 `account:<id>|proxy:<指纹>|id:<指纹>`，键里只出现 SHA-256。

| 键 | 内容 | TTL | 写法 |
| --- | --- | --- | --- |
| `pool:<sha(scope)>:t2` | 槽位表：会话池与轮次池的全部槽位（会话槽 `i` id、`b` 所属会话、`d` 空闲到期、`h` 硬到期、`u` 最近使用；轮次槽另有 `o` 所属会话、`e` 固定窗口到期、`k` 准入的根回合、`g` 逻辑根回合）和两池的签发时间下限 `l`。默认 4 + 5 个槽约 1.5 KiB，最大 64 + 64 个槽约 21 KiB | max(12 小时, 3 × 会话 TTL（槽的硬到期上限）, 2 × 轮次 TTL（回合续接路由的寿命）)，每次写入重设（0.7.11 起；此前固定 12 小时） | 只在槽位变化时 CAS：新会话占槽或借槽、新根回合准入或借槽、槽过期、命中时“最近使用”或空闲到期落后超过 `min(TTL/16, 60 秒)` |
| `pool:<sha(scope)>:r2:s:<sha(会话 id)>` | 会话路由 `{x 槽号, i 槽 id}`（thread-id、session-id、parent、prompt_cache_key 的逻辑值各一条） | 到所指槽的硬到期 | 新建或改指向时，和本请求的其他路由一起一次 `set_many`，在槽位表写成之后 |
| `pool:<sha(scope)>:r2:r:<sha(回合键)>` | 回合路由 `{x, r root_turn_id, t turn_id, e}`（根回合键或 `sub:<根>:<回合>`） | `e`（2 × 轮次 TTL） | 同上 |
| `pool:<sha(scope)>:r2:g:<sha(逻辑根回合)>` | 根回合归属 `{x, r, e}` | `e` | 同上 |
| `pool:<sha(scope)>:r2:m:<sha(小写客户端回合 id)>` | 回合 id 映射 `{t, e}` | `e` | 同上 |
| `ck:<sha(scope)>:<host>` | Cloudflare / 负载均衡 Cookie 罐 | 罐里最晚的 Cookie 到期 | CAS：在当前值上改，罐空时删除，没变化不写（44.3） |
| `ts:<sha(scope)>:<sha(thread)>` | HTTP 的 `x-codex-turn-state` | 30 分钟 | 响应后 `set` |
| `ac:<sha(...)>` | accounts/check 下次到期 | 本次间隔 | CAS 抢到期 |
| `ws:<sha(account)>` | WebSocket 连接租约 | 90 秒，每 30 秒续期 | CAS |

### 44.1 会话池与轮次池：槽位表 + 路由小键

- **全集群合计的语义不变**：每号会话槽上限、10 分钟固定窗口的根回合配额、借槽（`turn_id != root_turn_id`，不延长窗口）、会话路由的稳定（同一会话在哪个节点上都是同一个 `thread-id`、`session-id`、`prompt_cache_key`）都由槽位表上的 CAS 保证：两个节点同时给新会话占槽或同时准入根回合，后到的一方在赢家的表上重算，看到会话已占的槽（`b`）或回合已准入的槽（`k`）就用同一个。
- **一个请求的读写**：路由键由请求本身决定（在空池上“演练”一次算法收集读到的键），HTTP 请求和 WebSocket 握手把槽位表和请求头里能算出的路由键放进请求开头的那一次 `get_many`；只出现在请求体里的路由（少见：与 thread-id 不同的 `prompt_cache_key`、请求体里的回合元数据、`input` 里的回合 id）再取一次。WebSocket 连接内每个 `response.create` 帧一次 `get_many`。
- **路由不再裁剪**：每条路由一个带 TTL 的小键，0.7.7 因 64 KiB 上限按最久未用裁掉路由的问题没有了。
- **路由丢失的兜底**：路由写失败或被并发覆盖时，会话回到它占的槽（槽位表的 `b`），已准入的根回合回到它的槽（`k`），子代理的根回合回到 `g`。只有“两个节点在同一毫秒给同一个**全新**会话借槽”时，两边各用一次自己借到的槽，之后以最后写下的路由为准（提示缓存冷一次）。
- **每请求的 KV 调用与搬运量**（默认 4 + 5 槽，估算）：

  | 情形 | 0.7.7 | 拆键后 |
  | --- | --- | --- |
  | 热请求（同一回合的工具续接、同会话的下一个请求） | 预取 1 次（含约 64 KiB 池值）+ CAS 1 次（expect + value 约 2 × 64 KiB），每请求必写 | 预取 1 次（槽位表约 1.5 KiB + 3–5 条路由各约 50–130 B），**不写** |
  | 新的用户回合 | 同上 | 预取 1 次 + 槽位表 CAS 1 次（约 2 × 1.5 KiB）+ 路由 `set_many` 1 次（约 0.5 KiB） |
  | 新会话 | 同上 | 同新回合（会话路由与回合路由一起写） |

  同一账号的并发请求只有在真的改槽位时才在槽位表上排队，热请求互不等待。

### 44.2 从 0.7.7 升级与新旧混跑

- 0.7.8、0.7.9 在账号还没有槽位表时读一次 0.7.7 的单值 `pool:<sha>`，把其中仍有效的槽和路由迁移成槽位表和路由键（懒迁移），旧值不写不删，靠 12 小时 TTL 过期。只有 server 集群跑过 0.7.7，它在 2026-12-17 20:03:37（北京时间）切到 0.7.8，最后写下的旧值在 2026-12-18 08:04（北京时间，即 00:04 UTC）过期。0.7.10 原建议在那之后上线，实际在 2026-12-17 23:50（北京时间）随核心 0.3.17 上线，早了约 8 小时：那时还没有槽位表的账号提示缓存冷一次，不影响正确性；ec2pool 从 0.7.6（没有共享键）直接升级，不会有旧值。所以 0.7.10 删掉了懒迁移（第 48 节）：没有槽位表的账号直接从空表开始，`pool:<sha>` 不再读。
- 两种格式互不读写：新版只读写 `pool:<sha>:t2` 和 `pool:<sha>:r2:*`，把解不开或版本不对的值当成空的（不报错、不 fail-closed）。以后格式再变就换键名（`t3`），不在原键上改格式。
- 回退到 0.7.7：旧版只认 `pool:<sha>`（已过期），回退后从空池重新开始，不会读到新键。

### 44.3 Cookie 罐写入用 CAS

- 0.7.7 的 `set_cookies`、`evict_routing_affinity` 是“读罐 → 改 → 无条件 `set`”：节点 A 因 529 清掉 `__oailb` 的同时，节点 B 用它之前读到的旧罐保存一个成功响应的 `__cf_bm`，`__oailb` 就被写回来；两个响应同时设置不同 Cookie 时也互相覆盖。现在两者都走 `state_backend::update`：在当前值上应用这次的 `Set-Cookie` 或删除，冲突时在赢家的值上重算；罐空时删除键，没变化不写；TTL 仍是罐里最晚的 Cookie 到期。键名和值的格式不变。
- 和 0.7.7 混跑时，旧节点的写仍是无条件 `set`，可能覆盖新节点刚做的修改（包括把 `__oailb` 写回）；新节点的写不会再基于过时的读。全部升级后问题消失。没配代理（`proxy:direct`）的账号 Cookie 只在本进程，不受影响。

### 44.4 `responsesapi.websocket_timing`

官方服务端在回合结束前发 `{"type":"responsesapi.websocket_timing","timing_metrics":{...}}`（openai/codex #66771，官方客户端只记日志，SSE 解析器也忽略它）。辅助进程的 WebSocket 中继把上游文本帧原样交给核心，只对 `response.*`、`error` 做观察，这个事件既不结束回合也不算错误；HTTP SSE 观察器只看 `response.output_item.done`、`error`、`response.failed`。核心的 WebSocket 会话只把 `response.completed`、`response.incomplete`、`response.failed`、`error` 当作回合结束（`gateway/websocket.go` 的 `terminalEvents`），其余事件照常转发给客户端；用量规则按事件名匹配，不读它；插件自己不解析上游事件流。

### 44.5 测试

- `session_pool::tests`：`two_nodes_share_slots_ids_and_the_root_turn_window`、`concurrent_nodes_never_exceed_the_pool`、`concurrent_nodes_share_the_root_turn_window`（两节点并发准入根回合：恰好 5 个、同一回合两边 id 相同）、`routes_are_never_trimmed_and_the_table_stays_small`（400 个会话换节点后 id 不变，槽位表 < 4 KiB）、`a_warm_request_reads_one_batch_and_writes_nothing`（冷请求 3 次调用，热请求 1 次只读，新回合 3 次）、`foreign_or_broken_values_read_as_empty`、`a_lost_route_falls_back_to_the_owned_slot`。
- `cookies::tests`：`an_evicted_affinity_cookie_is_not_written_back`、`concurrent_set_cookies_keep_both`（两者在旧的无条件写法上失败）、`an_empty_jar_is_deleted_and_an_unchanged_one_not_written`。
- `ws_relay::tests::websocket_timing_neither_ends_nor_fails_the_turn`、`reasoning_cache::tests::websocket_timing_is_not_an_error_on_sse`；`state_backend::tests::remote_backend_speaks_the_statesvc_protocol`（含 `set_many` 分批）；插件 `TestStateServiceSetMany`。
- 核心 `server/internal/app` 的 `TestCodexCrossNodeSharedState`（两节点经真实插件与 miniredis）照常通过。

## 45. 0.7.8：同步升级对齐官方 `codex-rs` `rust-v0.178.0`（2026-12-17，讨论串 #71；`hostCompat` 仍为 `>=0.3.14 <0.4.0`；无迁移，可单独热升级或滚动）

- 对照官方 `openai/codex` `rust-v0.177.3` 与 `rust-v0.178.0` 两个 tag 的源码与 `Cargo.lock`（`rust-v0.177.3` 在发布分支上，不是 `rust-v0.178.0` 的祖先，按两棵源码树直接比较），将 `codex` 插件（`0.7.8`）、随包 `sub2api-codex-cli`（`0.178.0`）与原生前端预设统一升级至最新正式版 `rust-v0.178.0`：
  1. 出站权威头 `version` 升为 `"0.178.0"`，默认交互 TUI 身份升为 `codex-tui/0.178.0 (<OS>; <arch>) <terminal> (codex-tui; 0.178.0)`，辅助请求（`wham/accounts/check` 等）为 `codex_cli_rs/0.178.0 …`；原生前端预设（`uaPresets.ts`）同步输出 `0.178.0` 并向后兼容识别 `0.172.0`–`0.177.3` 已存预设；
  2. 传输指纹不变：`login/src/auth/default_client.rs` 无改动；`Cargo.lock` 中 `reqwest 0.12.28`、`hyper 1.11.1`、`native-tls 0.2.14`、`openssl-src 300.6.1+3.6.3`、`rustls 0.23.46`、`aws-lc-rs 1.18.1`、`rustls-webpki 0.103.16`、`zstd-sys 2.2.0+zstd.1.6.0`、`tungstenite` / `tokio-tungstenite` 官方 fork commit 均未变（变化的只有 aws-sdk、gix、rmcp、nix、jiff 等与 Responses 传输无关的依赖）；`ResponsesApiRequest` / `ResponseCreateWsRequest` 结构、请求头顺序、`models.json` 不变；
  3. 跟进官方 PR #67074（turn 先到时跳过预热）：官方启动时的预热 worker 建好 WebSocket 后，turn 如果在空预热（`generate:false`）发出前到达，就直接用这条连接发正式请求（交互 TUI 的标题生成线程总是如此）。这时握手头的 `x-codex-turn-metadata` 是预热形态（`request_kind: "prewarm"`、`turn_id` 为空，没有 `root_turn_id`、`turn_started_at_unix_ms`），首帧带的是 turn 的元数据，且首帧不带 101 响应的 `x-codex-turn-state`。对应改动：
     - 插件 `client_shape.go`：WebSocket 非预热帧在下游握手头的 turn metadata 为 `request_kind: "prewarm"` 时，上游握手头按预热形态生成（`prewarmHandshakeTurnMetadata`）；首帧请求体没有 turn metadata、只能取握手头时，不沿用握手头里的 `prewarm` 类型；
     - helper `ws_relay.rs`：`ConnState::new` 在握手头的 turn metadata 为预热形态时丢弃 101 的 turn state（`opened_by_prewarm`），这条连接上第一个 turn 不带它，之后由该 turn 自己的 `response.metadata` 设置；turn 自己建立的连接（如 ws-limit 重连）照旧带 101 的值。
  4. HTTP 回退的 Cookie：WebSocket 握手被 426 拒绝（官方据此回退 HTTP）时不再剔除粘性 Cookie `__oailb`/`__cflb`，回退的 POST 与官方一样带 `__oailb`；529 等其他拒绝照旧剔除（`ws_upstream.rs` `rejection_evicts_routing_affinity`）。Cookie 名字的先后顺序不对齐：官方 reqwest 的 cookie store（`cookie_store` 0.22.1，未开 `preserve_order`）把 Cookie 存在 std `HashMap` 里，顺序每个进程随机，`fpcapture compare` 按名字集合比较。
  5. 官方本版另有两处客户端行为变化，不需要跟：(a) WebSocket 回退由“整个会话改走 HTTP”改为“冷却 5 分钟后重试，只有 426 才整个会话停用”（PR #67023），由下游官方客户端自己决定协议；(b) app-server 客户端可带 `ws_request_header_oai_client_session`（PR #67125），交互 TUI 不设置。0.179/0.180 alpha 新增的 `client_metadata.originator` 与 turn 内 HTTP 连接复用属于 alpha，本版不跟。
- 黄金样本：官方 Release `rust-v0.178.0` 的 `codex-package-x86_64-unknown-linux-musl.tar.gz`（`bin/codex` 与独立 musl 包里的二进制相同）按 `next/tools/fpcapture/golden/run-all.sh MODE=tui` 采集（项目共享目录 `thread27/golden/codex-0.178.0/`）；11 个场景里 `/backend-api/codex/responses`、`/backend-api/wham/accounts/check` 与官方 0 差异（http-large 第二条连接的握手是否带 Cookie 取决于官方这次是否已收到主请求的响应头，属于回放时序差异，见讨论串 #71 比对报告），TLS 指纹不变。

## 46. 429 由插件自动禁用到重置时刻，403 只分类（2026-12-17，讨论串 #71；插件代码 `classify.go`、`classify_terminal.go`；无迁移；随 0.7.8 发布）

所有者决定：**429 由插件自动禁用；403 之类的交给核心规则**（管理员的自动禁用规则 CONTRACTS §42、故障策略 §69，按状态码、code 和关键词处理），插件对 403 只分类（动作、reason、`client_error_code`），不冷却、不禁用。不在故障策略里替用户加规则。

- 官方错误体字段（`rust-v0.178.0` `codex-api/src/api_bridge.rs`、`error.rs`；PR #66999 在 0.178.0 正式版，PR #67964 只在 `rust-v0.178.0-alpha.7` 起的 main）：
  - `usage_limit_reached`：HTTP 429，`error.type == "usage_limit_reached"`（code 可空）。codex-rs 只读 `error.resets_at`（Unix 秒）、`plan_type`、`limit_window_minutes`；后端同时还发 `error.resets_in_seconds`（官方测试夹具里有，codex-rs 不读）。WebSocket 的错误事件包成 `{"type":"error","status":429,"error":{...}}`。
  - `spend_limit_reached`：HTTP 429，`error.type == "usage_limit_reached"` 且 `error.code == "spend_limit_reached"`（`GatewaySpendLimitExceeded`），codex-rs 不读 `resets_at`。main 另有 `api_key_` / `project_` / `organization_spend_limit_exceeded`（API key 账号的），本插件没有接。
  - 403 的 code 依次从 `detail.code`、`error.code`、响应头 `x-error-json`（base64 的 `{"error":{"code":...}}`）读，与 codex-rs 相同。
- **429 的自动禁用**（`terminalLimit`、`classifyLimit`）：`FAILOVER`，`automatic_state = DISABLE`、`until_unix` = 解禁时刻，同时 `account_effect = COOLDOWN` 冷却到同一时刻（限定在 7 天内，SDK `classify.MaxCooldown`）作为不能禁用时的兜底（没有故障策略且账号或全局不允许自动禁用时，核心退回冷却）。核心不论是否发布了故障策略都执行带解除时间的禁用，到点自动恢复（CONTRACTS §69），所以线上（开着故障策略）也生效；策略照旧决定这次请求是否重试、换号，禁用成功后不会在同一个号上重试（`failureState.blocked`）。
  - `usage_limit_reached`（error type 或 code）：解禁时刻取下面几个中最晚的：错误体 `resets_at`，没有可信的 `resets_at` 时用 `now + resets_in_seconds`，以及响应头里已满窗口的最晚重置（第 13 节）。不晚于现在或晚于 366 天的错误体时间不可信，忽略（例如毫秒值、过期值）。都没有时默认 1 小时（`usageLimitDefault`）：最短的 Codex 用量窗口是 5 小时，1 小时能让已恢复的号尽快回来，仍没恢复的号每小时只多一次换号的尝试。reason `Codex usage limit reached until <解禁时刻> (<来源>) ...`。
  - `spend_limit_reached`（code；error type 不要求）：同上，都没有时默认 24 小时（`spendLimitDefault`）：花费上限是工作区管理员设的预算（按天到按月），只有管理员调高才解除；一天既不让每个请求都先在这个号上失败一次，调高后第二天也会自动回来，管理员也可以在控制台“重置状态”立即恢复。reason `Codex spend limit reached ...`，不以 `Codex usage limit reached` 开头，所以用量恢复和官方重置不会解除它。
  - 只有响应头显示窗口用满（错误体不是上面两种）的 429：同第 13 节判满，解禁时刻为最晚的重置。其他 429（如 `rate_limit_exceeded`）仍原样返回客户端。
  - 上限：禁用最长 365 天（`maxLimitDisable`）。核心接受的解除时间是按数据库时间 366 天内（`account/automatic_state.go` `maxAutomaticDisableDuration`），少一天留出时钟误差。禁用不再像冷却那样截到 7 天：重置在 7 天以后的号（周窗口、花费上限）提前回来只会再让一个请求失败一次。冷却仍截到 7 天（SDK 的上限），所以重置超过 7 天时禁用和冷却的时刻不同，reason 写的是禁用的解除时刻。
  - `liftUsageLimit`（`ACTION_CLEAR`，`clear_reason_prefix = "Codex usage limit reached"`）保留：用量查询显示恢复、用了官方重置次数时提前解除用量的禁用和冷却。
- **403 只分类，不冷却、不禁用**（`forbiddenRules`）：

| code | 含义（来源） | 动作 | reason |
|---|---|---|---|
| `daybreak_red_strong_session_required` | 当前登录不够强，不能使用请求申请的访问计划 `access_programs: {"cyber": "daybreak_red"}`，要用 passkey / SSO 重新登录（PR #67964） | `FAILOVER` | `re-login required (passkey/SSO strong session) / 需要重新登录（passkey/SSO 强会话）: upstream 403 ...` |
| `codex_workspace_access_denied` | 账号所在工作区不能用 Codex（`WorkspaceAccessDenied`） | `FAILOVER` | `workspace has no Codex access / 账号所在工作区无 Codex 权限` |
| `invalid_workspace_selected` | 账号选的工作区无效（`WorkspaceAccessDenied`） | `FAILOVER` | `invalid workspace selected / 账号选择的工作区无效` |
| `unsupported_country_region_territory` | 出口地区不受支持（OpenAI API 的错误码，codex-rs 里没有；账号代理的问题） | `FAILOVER` | `egress region not supported / 出口地区不受支持，请检查账号代理` |
| `access_program_not_enabled` | 账号没开通请求申请的访问计划（别的号可能有） | `FAILOVER` | `access program not enabled for this account / 账号未开通请求的访问计划` |
| `model_not_found` | 账号无权使用请求的模型（codex-rs 对 400/403/404 都认） | `FAILOVER` | `model not available to this account / 账号无权使用该模型` |
| `request_authorization_denied`、`misalignment_policy_violation`、`inference_hook_denied`、`cyber_policy`、`bio_policy`、`content_policy_violation`、`invalid_prompt`、`invalid_access_program`、`unsupported_access_program` | 请求本身被拒（授权、内容策略、工作区推理钩子、访问计划不适用于该模型） | 原样返回客户端 | `upstream refused the request (403), not the account` |
| 其他 code 或没有 code 的 JSON 403 | 原因未知 | `FAILOVER` | `upstream refused the account (403), unknown reason / 上游拒绝了账号，原因未知` |
| CDN / WAF 页面（`cf-mitigated: challenge`、HTML、Cloudflare 拦截标记） | 出口被拦，不是账号的错 | `FAILOVER`，不变（`classify.EdgeBlock`） | `upstream edge blocked the request (403), the account is not at fault` |

  reason 末尾照旧附上 ` [code]: <上游 message>`；`client_error_code` 透传上游 code（包括只在 `x-error-json` 里的），`client_message` 是上游 message，不含账号信息。以前“其他 403 → `ACCOUNT_EFFECT_DISABLE`”删除（它在没有故障策略时只是核心的默认冷却，有故障策略时被忽略）。这些 403 是否停用、冷却账号，由管理员的自动禁用规则或故障策略的账号规则决定（例如 403 + 关键词 `daybreak_red_strong_session_required`）。
  - 发布了故障策略时核心不采用插件的 `action`（CONTRACTS §69）：策略的账号规则默认为空（由旧设置迁来的草稿只有几条登录失效关键词，`loginAccountRules`），默认重试规则也不匹配 403，所以这些 403 直接返回客户端，号不受影响，除非管理员加了对应规则。没有故障策略时插件的 `FAILOVER` 照常生效。
- 重新授权：核心换凭证（`PATCH /accounts/:id`，`server/internal/account/handlers.go` 的 `update`）不改账号状态、不清冷却（CONTRACTS §42 已改成与代码一致）。被禁用、冷却的号，重新授权后要管理员“重置状态”或启用。
- `parseError` 另读 `{"detail":{"code","message"}}` 形式的错误（官方先看 `/detail/code`）。
- 测试：`classify_test.go`（429 都有禁用：解禁时刻 = 冷却时刻（≤7 天）或更晚（≤365 天），reason 写禁用的解除时刻；`resets_at` 只在体里、只在头里、体头都有取较晚、过期、超过 366 天、`resets_in_seconds`、缺失用默认、超过 7 天、截到 365 天；`spend_limit_reached` 的 reason 不会被 `liftUsageLimit` 解除；每个 403 都没有禁用也没有冷却：各已知 code、`x-error-json`、`detail.code`、未知 code、`cf-mitigated`，strong session 的各种写法；普通 429 不变）、`quota_test.go`（`liftUsageLimit` 解除的正是 `ClassifyError` 设的禁用和冷却）。

## 47. 0.7.9：只用 Linux User-Agent，冻结已有账号的客户端标识（2026-12-17，讨论串 #75，用户决定见讨论串 #74 报告第 7 节；`hostCompat` 仍为 `>=0.3.14 <0.4.0`；无迁移，可单独热升级或滚动；冻结是管理员手动执行的一次性操作，升级时不执行）

用户决定：TLS 指纹保持固定（随包 `sub2api-codex-cli` 的静态 OpenSSL + rustls，与官方 Linux 版相同），不按账号变化；账号之间的差异只靠账号凭证里已有的 `user_agent`、`installation_id`。由此：User-Agent 只能是 Linux 的；已有账号的标识固定下来，不再随镜像（宿主系统、终端）变化。

### 47.1 只允许 Linux User-Agent

- 规则（Go `client_shape.go` 的 `isLinuxUserAgent`，前端 `uaPresets.ts` 的同名函数，两边一致，`TestLinuxDistroPrefixesMatchTheConsole` 核对发行版列表）：取 User-Agent 第一个 `/` 之后第一对括号里分号前的部分（没有 `/` 时从头找），转小写；以 `mac os`、`macos`、`darwin`、`windows` 开头的拒绝；含 `linux` 或以已知发行版名（`linuxDistroPrefixes`：ubuntu、debian、arch、fedora、alpine、rocky 等）开头的通过；**解析不出系统（没有括号，如 `my-agent/2.0`）或系统不认识（如 FreeBSD）的也拒绝**。空值表示用默认，允许。与运行时推断沙箱（`explicitSandboxForUserAgent` 的 `landlock`）是同一个解析。
- 拦在保存处：账号凭证（`ValidateCredentials`）、插件设置（`ValidateSettings`），以及授权路由带来的表单值（`readCall`，授权请求本身就用这个值）。错误字段 `user_agent`、code `linux_only`，中英双语说明原因：插件的 TLS 指纹固定为官方 Linux 版，macOS/Windows（或无法识别的）系统会与之矛盾。前端在账号表单与插件设置里用同一规则（`settings.ts` 的 `linuxUserAgentRule`，文案 `agent.notLinux`）提前提示。
- 运行时不变：`Configure` 和请求路径不检查，已存的非 Linux 值照旧发送（线上目前没有），只是再保存时要改掉。
- 预设：`uaPresets.ts` 删除 macOS、Windows 两组，只剩 Ubuntu、Debian、Arch Linux、Fedora；“随机组合”只从这些里选。已存的 macOS/Windows 预设值在选择器里显示为“自定义”。

### 47.2 冻结的是什么

- 未自定义 User-Agent 的账号用插件设置的值，设置也空时用内置默认（`defaultUserAgent`：读宿主 `/etc/os-release`、架构和终端环境，如 `codex-tui/0.178.0 (Debian 13.0.0; x86_64) xterm-256color (codex-tui; 0.178.0)`）。换镜像（基础系统升级）或改插件设置，这些账号对上游呈现的系统、终端就一起变了。冻结把**此刻实际发送的值**写进账号凭证的 `user_agent`，以后不再跟随。凭证里存着旧默认 User-Agent（0.3.x 早期授权时的 `codex_cli_rs/0.172.0`–`0.174.0 (…) <终端>`）的账号同样算“没有自己的”：运行时只有它与本机算出的旧默认值逐字相同才跟随当前默认，换了基础系统或两个节点镜像不同时就会被当成显式值，身份从 `codex-tui` 跳成 `codex_cli_rs`；0.7.11 起冻结也覆盖它们（讨论串 #83 S5）。
- `installation_id`：0.3.0 之前授权、从未刷新过的账号可能没有；运行时它用 `installationID(账号 id)`，刷新时也写回同一个值（`refresh.go` 的 `legacyInstallationID`）。冻结同样写回这个值，上游看到的不变。注意不能靠控制台“保存”补：`ValidateCredentials` 对没有 `installation_id` 的凭证会生成随机新值，那会改变上游所见。

### 47.3 版本号仍随插件升级

- 运行时（`agent.go` 的 `Plugin.agent`，`withOfficialVersion`）：凭证或设置里的 User-Agent 若是官方形状（`{originator}/{version} ({os}; {arch}) {terminal}`，可带 ` ({client}; {version})` 后缀）且 originator 是 `codex-tui` 或 `codex_cli_rs`，前后两处版本号发送时都换成 `OfficialVersion`；其他 User-Agent 原样发送。存的值不改。
- 规则对所有这种形状的值生效，不只对冻结写入的：插件发出的 `version` 请求头、请求体结构和 TLS 指纹永远是 `OfficialVersion` 的，User-Agent 写着旧版本反而与它们矛盾（与 47.1 同理）；控制台预设写入的值同样会随插件升级过时。代价：管理员手工填的带版本号的官方形状 User-Agent 不能再钉住旧版本（例如填 `codex-tui/0.174.0 …` 实际发 `codex-tui/0.178.0 …`）；确实要原样发送就换一个 originator（不是官方形状，不替换）。不用冻结标记区分，规则更简单，结果也一致。

### 47.4 执行与回退（`next/plugins/codex/cmd/codex-freeze-agent`）

凭证在核心里加密存放（`accounts.credentials_enc`，核心主密钥 AES-256-GCM，附加数据 `account:<插件 key>`），插件也没有写凭证的宿主接口，所以不走 SQL，只经控制台 API：`GET /api/v1/accounts/:id` 返回凭证（敏感字段 `access_token`、`refresh_token`、`id_token` 打码为 `******`），`PATCH /api/v1/accounts/:id` 送回时核心用库里的值还原打码字段、再经插件 `ValidateCredentials` 校验后加密保存（不改账号状态，不清冷却）。

- 每个账号的改动（`codex.FreezeAgent`）：`user_agent` 不是账号自己的（为空，或是运行时视为未设置的旧默认值 `codex_cli_rs/0.172.0`–`0.174.0`，即 `explicitUserAgent` 返回空；0.7.11 起，此前旧默认值不冻结）→ 写入 `GET /api/v1/p/codex/agent/default` 返回的值，同时记在 `frozen_user_agent`；`installation_id` 为空 → 写入 `installationID(账号 id)`。账号自己的值一律不动，所以重复执行不再改任何账号。旧默认值的账号回退时删掉 `user_agent`，恢复为跟随默认，与原来的旧默认值效果相同。
- 回退（`codex.UnfreezeAgent`，`-rollback`）：只处理有 `frozen_user_agent` 的账号；`user_agent` 仍等于记录值的删掉（恢复为跟随设置/内置），管理员之后改过的保留；两种情况都删掉记录。`installation_id` 不回退：它就是没有该字段时运行时使用的值，删掉反而会在下次保存时被换成随机值。
- 步骤（在能访问控制台的机器上，`next/plugins/codex` 目录下）：
  1. 确认插件已升到 0.7.11（0.7.9 起有 `/agent/default`，0.7.11 起冻结覆盖旧默认 User-Agent 的账号），各节点是同一镜像（默认 User-Agent 读的是处理该请求的节点）。如设置了插件 User-Agent，冻结写入的就是它。
  2. 用有 `account:read`、`account:update`（范围覆盖全部 codex 账号）和 `codex:manage` 的用户建访问密钥 `sak_…`，`export SUB2API_ACCESS_KEY=sak_…`。
  3. 预演：`go run ./cmd/codex-freeze-agent -url https://<控制台>`，每个将改的账号输出一行 JSON（`id`、`name`、`action`、`fields`、写入后的 `user_agent`、`installation_id`、`applied: false`），stderr 给出数量；可先用 `-ids 1,2` 只看几个。保存输出作改动清单。
  4. 执行：加 `-apply`（输出 `applied: true`）。中途失败（如某账号被拒）就停下并报错，修好后重跑，已改的不会再改。
  5. 核对：再跑一次预演应为 0 个；抽查账号测试的 User-Agent。
  6. 回退：`-rollback`（预演）后 `-rollback -apply`。
- 并发：读与写之间若该账号恰好刷新了令牌，打码的令牌由核心按写入时的库值还原，不会丢；`expires_at` 等非敏感字段会写回读到的旧值（只是让下次刷新提前），风险可忽略。建议在低峰执行。

### 47.5 测试

- Go：`freeze_test.go`（Linux 判定、发行版列表与前端一致、凭证与授权路由拒绝非 Linux 且信息含原因、`withOfficialVersion`、冻结幂等与已有值不动、`installation_id` 等于 `legacyInstallationID`、回退只撤销未被改过的值、`/agent/default`）；`agent_test.go`（设置拒绝非 Linux 但 `Configure` 接受已存值、旧版本号的凭证与设置 User-Agent 发出时为 `OfficialVersion`）；`cmd/codex-freeze-agent/main_test.go`（模拟核心的打码与还原：预演不写、执行、再执行 0 个、回退、`-ids`、其他插件的账号跳过、鉴权失败）。
- 前端：`uaPresets.spec.ts`（只剩 Linux 组、每个预设都是 Linux、macOS/Windows 旧值读成自定义、`isLinuxUserAgent`）、`CodexAuthForm.spec.ts`、`CodexSettings.spec.ts`（系统下拉只有 Linux 发行版；macOS、Windows、解析不出系统的被拒，Linux 预设与自定义 Linux 值通过，空值通过）。

## 48. 0.7.10：共享状态跟随请求，删除 0.7.7 旧键的懒迁移（2026-12-17，讨论串 #78，按讨论串 #77 审查的 P6、S11、S12；`hostCompat` 仍为 `>=0.3.14 <0.4.0`；无迁移，可单独热升级或滚动）

### 48.1 共享状态没有自己的时限

- 原来辅助进程的每次状态调用（`RemoteBackend::call`）、每次读→改→写（`state_backend::update`，CAS 冲突的重试也算在内）、请求开头的预取（`Prefetched::load`）和会话池的一次更新（`update_pools`）各有写死的 3 秒（`STATE_DEADLINE`），到时就以 `local state: ` 拒绝、换号。这违反“请求路径上只有管理员配置的界限”（CONTRACTS §112.16），而且没登记；存储一慢，codex 的请求就全部本机失败。
- 现在这些都去掉了，状态读写跟随发起它的请求：核心放弃请求（客户端断开、管理员配置的上游超时到了）就关掉到传输桥的连接，hyper 丢掉这个请求的 future，进行中的状态调用和 CAS 重试一起停下；`RemoteBackend::call` 每次调用的 unix 连接随之关闭（连接任务在调用结束或被丢掉时 abort），插件 `statesvc.go` 的处理函数本来就用 `r.Context()`，随之取消。插件不向辅助进程传状态时限，Go 侧不用改。
- CAS 冲突说明别的写入者已经成功，所以重试在赢家的值上重算，不设次数上限，间隔是带抖动的指数退避（最多约 128 毫秒）；存储报错（含状态服务不可达、核心 KV 出错）时立刻失败，仍是 `local state: `、换号不冷却（CONTRACTS §157.9）。
- 事实上的上界是核心的 Redis 客户端（讨论串 #83 S3）：go-redis 默认读写超时 5 秒，超时和断连时重发同一条命令，最多重试 3 次，Redis 一直卡着时一次调用约 20 秒后报错、换号。后台写和租约释放的上界都是它（WebSocket 连接内的状态调用 0.7.11 起另外跟随核心连接，见 49.2）；插件状态服务在辅助进程断开后也要等当前那条 Redis 命令结束。可用 Redis URL 的 `read_timeout`、`write_timeout`、`max_retries` 调整；不要打开 `ContextTimeoutEnabled`（命令中途取消时 Redis 端照样执行，会让“CAS 已生效、辅助进程以为没写成”更常见，见第 49 节）。管理员配置的响应头超时不要短于“Redis 超时 × 重试次数”（默认约 20 秒），否则存储慢会被当成上游超时、冷却账号。登记在 CONTRACTS §112.16、§157.9。
- 响应之后的后台写（Cookie、`turn_state`、WebSocket 租约释放，`spawn_background`）不属于任何请求，靠存储自己出错结束。accounts/check 最多等 5 秒（CONTRACTS §157.10）是对齐官方 `exec_bootstrap_get` 的指纹行为，不变。

### 48.2 删除懒迁移

- 删掉 `LegacyPools`、`LegacySession`、`LegacyTurn`、`legacy_last_used`、`migrate`、`migrate_legacy` 和读旧值的分支，键名前缀函数改名 `pool_base`（键名不变：`pool:<sha>:t2`、`pool:<sha>:r2:*`）。没有槽位表的账号（新账号、空闲超过 12 小时的账号）第一次请求少读一次旧键：冷请求的 KV 调用从 4 次变成 3 次。原因与时机见 44.2。

### 48.3 版本

- 插件 0.7.10。随包 `sub2api-codex-cli` 的版本仍是 0.178.0：`Cargo.toml` 的版本编译成 `CODEX_VERSION`，就是发往上游的官方版本号（User-Agent 等），只随对齐官方升级；辅助进程只改了代码时不改它（0.7.6、0.7.7 的辅助进程改动同样如此），由插件版本区分。

### 48.4 测试

- `state_backend::tests::calls_follow_the_request_not_a_fixed_deadline`（暂停时钟：读一个 10 秒才回答的存储照常拿到值；CAS 一直冲突时持续重试到请求被丢掉为止，丢掉后不再有 CAS）；`session_pool::tests::a_warm_request_reads_one_batch_and_writes_nothing`（冷请求 3 次调用）、`foreign_or_broken_values_read_as_empty`（版本不对的表、解不开的表和路由都当成空的）。
- 存储故障的用例改为按 `:t2` 后缀选槽位表键：核心 `server/internal/app/codex_crossnode_test.go`（`TestCodexCrossNodeSharedState` 第 ⑥ 步）与 e2e `ac46_codex_shared_state_test.go`。原来取 `pool:*` 里最后一个新键，拆键后可能选到路由键；读非字符串键的 `MGET` 得到 nil、路由写的 `SET` 会覆盖它，只有槽位表的 CAS 会报错，选到路由键时请求照常成功，用例失败。核心测试过去靠 miniredis 按字典序排列侥幸选对。

## 49. 0.7.11：共享状态的健壮性与可观测性（2026-12-18，讨论串 #85，修复讨论串 #83 审查的 S1–S11；`hostCompat` 仍为 `>=0.3.14 <0.4.0`；无迁移，可单独热升级或滚动；辅助进程版本仍是 0.178.0，出站指纹不变）

### 49.1 CAS 结果不确定时认出自己的写入（S1）

- 一次 CAS 可能已经在 Redis 生效、辅助进程却以为没写成：核心的 go-redis 在读超时或 EOF 时会重发同一条 `EVALSHA`（48.1），第二次执行看到的现值就是自己刚写的，回答“冲突”；请求被取消后，核心侧的脚本也可能照样执行完。0.7.10 及以前，WebSocket 租约会因此留下一条既不续期也不释放的孤儿租约（上限设成 1–2 的账号全集群 90 秒内拒绝新连接），accounts/check 会以为别的节点抢到而 30–60 分钟不发。
- 三层修复，各自独立起作用：
  1. **通用识别**（`state_backend::update_from`）：CAS 返回没换成、但现值正好等于这次要写的值（删除时现值不存在）就算写成功，不再在它上面重跑闭包。
  2. **WebSocket 租约**（`ws_upstream::AccountConns::acquire_via`）：闭包先查自己的 id 是否已在表里，在就算抢到（`renew_loop` 原本就这样）。租约 id 在发 CAS **之前**就登记成“未确认租约”（drop guard `Lease`）：CAS 报错或握手 future 被丢掉时在后台释放（一次 CAS，表里没有就只读不写），不再等 90 秒 TTL；CAS 明确没抢到时不再多读一次。
  3. **accounts/check**（`accounts_check`）：`claim_shared_via` 读到的到期时间等于自己算的 `next_due` 就算自己抢到；`Claim::Send` 分支用 guard（`SendTurn`），不管怎样结束都调用 `done` 并放行等待者，共享到期时间确定之前就结束（出错或被取消）时把本节点这个账号设回到期（`set_due(now)`），下一个请求再抢，不会跳过一个周期（#83 B4）。抢占的 CAS 已经执行、应答却丢了时，本节点记住写过的到期时间（`Entry.unconfirmed`），只要它仍在未来，下一个请求就重写同一个值（`claim_shared_at`），读到 `due == next_due` 即认作自己抢到，不会全集群一个周期都不发检查。
- **所有读→改→写闭包都必须幂等**：冲突时看到的现值可能是自己的重放，闭包要能在它上面重跑而结果不变（`state_backend::update` 的文档、`cookies::modify`、`session_pool::update_pools` 的注释写明了这一点）。以后新增的 CAS 闭包同样遵守。

### 49.2 WebSocket 连接内的状态调用跟随核心连接（S2）

- 连接建立后，每个 `response.create` 帧都要读共享状态（会话池，可能还有 CAS）。原来这些调用在中继任务里直接等待，期间不回上游的 Ping、不读核心一侧，Redis 慢时一轮最多卡二十多秒（go-redis 的上界），上游可能因为没回 Ping 断开。
- 现在 `UpstreamPump::prepare` 把帧的准备（`prepare_outbound`）、核心一侧和上游一侧放在同一个轮询里（相当于 `select!`）：
  - 上游 Ping 照常回 Pong，上游事件照常转给核心；等待期间读到的上游事件在帧准备好之后才交给连接状态观察（`observe_upstream`），语义与原来一致，不会提前改变连接状态；
  - 核心一侧 Close、出错或 EOF 时立即结束中继，丢掉这次状态调用；
  - 核心在这期间发来的数据消息先暂存，处理完当前帧再按顺序处理（核心的 Ping/Pong 照旧忽略）；暂存后仍继续读核心一侧，最多暂存 8 条（`MAX_HELD_MESSAGES`），超过才停读，所以排在数据后面的 Close、错误或 EOF 仍能结束等待（tungstenite 的流不能越过数据只读控制帧，所以按上限缓冲）；
  - 等待期间只缓存连接状态观察关心的上游事件（`observes` 预筛，与 `observe_upstream` 共用），delta 等正文不缓存。
- 所以连接内的状态调用也跟随核心连接，不只受 go-redis 超时约束。

### 49.3 正常退出时归还 WebSocket 租约（S4）

- 升级、重载、滚动发布时辅助进程正常退出（SIGTERM、SIGINT、stdin 关闭），原来只中止任务，本节点占着的 WebSocket 租约要等 90 秒 TTL 过期，接近上限的账号在这期间重连会被 `local capacity` 拒绝。
- 现在 `AccountConns` 记下本节点持有的租约，租约在释放真正落地之后才从记录里移除（`give_back`：先 CAS，再除名）。`run_accept_loop` 在 `abort_all` 之后先等已中止的桥连接收尾（`join_next`），再调用 `return_all(1.5 秒)`：一次取空记录，每个账号一次 CAS 删掉本节点的全部 id（别的节点的租约不动；握手被中止、正在后台释放的租约也再还一次，幂等），所有账号并发，总时限 1.5 秒（`SHUTDOWN_LEASE_RETURN`，关停路径，不在请求路径上；短于 2 秒是因为 clibridge 关掉 stdin 后 2 秒就 SIGKILL）。超时打 `sub2api-codex-cli: warning: websocket leases not returned within 1.5s; they expire on their own`，没归还的靠 90 秒 TTL 过期；崩溃或节点宕机仍只靠 TTL。续期循环不会把已归还的租约续回去，之后中继结束也不再重复释放。
- 插件 `Shutdown` 必须保持先关辅助进程、再关状态服务 `codex-state.sock` 的顺序：归还租约要经状态服务写 KV。

### 49.4 槽位表 TTL 与可观测性（S11、S7）

- 槽位表 `pool:<sha>:t2` 的 TTL 由固定 12 小时改为 **max(12 小时, 3 × 会话 TTL（即槽的硬到期上限）, 2 × 轮次 TTL（回合续接路由的寿命）)**，每次写入时重设（`session_pool::pool_table_ttl`；槽的硬到期与它共用倍数常量 `SLOT_HARD_CAP_TTLS = 3`，`resolve_turn` 的续接到期与它共用 `TURN_CONTINUATION_TTLS = 2`）。默认 240 分钟仍是 12 小时；会话 TTL 最大 1440 分钟时为 72 小时。任何路由（`:r2:s` 等于所指槽的硬到期，`:r2:r/g/m` 等于 2 × 轮次 TTL）都不会比表活得久，所以不再出现“路由还在、表已过期”而重新签发会话 id、冷一次提示缓存。
- 共享状态计数（新模块 `state_stats`）：状态调用次数、失败数、总耗时与最大耗时、≥1 秒的慢调用数；读→改→写的 CAS 次数、冲突次数、认作自己写入的重放次数。被请求丢掉的调用也计时，但不算失败。辅助进程（serve）每 5 分钟取值并清零，这段时间有调用才往 stderr 打一行：
  - 正常：`sub2api-codex-cli: shared state stats: period_s=300 calls=… failed=… avg_ms=… max_ms=… slow=… swaps=… conflicts=… replays=…`
  - 有慢调用（单次 ≥ 1 秒）或争用（冲突 ≥ 20 且 ≥ CAS 总数的 1/4）时：`sub2api-codex-cli: warning: shared state slow or contended: <同样的字段>`
  - 字段：`calls`/`failed` 状态服务调用数和失败数；`avg_ms`/`max_ms` 耗时；`slow` ≥ 1 秒的调用数；`swaps` CAS 次数；`conflicts` 被别的写入者抢先的次数；`replays` 冲突但现值正是自己要写的值、认作自己写入的次数。删除时 key 已不存在（分不清是谁删的还是过期了）不算 `replays` 也不算 `conflicts`，只计入 `swaps`（照旧当作完成）。
- 辅助进程所有告警行的格式都是 `sub2api-codex-cli: warning: ...`（与原有的 `warn_limited`、TLS 告警一致）。核心 `sdk/pluginsdk/clibridge` 转发辅助进程 stderr 时，去掉可选的 `<二进制名>: ` 前缀后以 `warning:` 开头的行按 Warn 级别记录（线上默认 INFO 级别能看到），其余行仍是 Debug：所以正常的计数行只在 Debug 级别可见，慢或争用时的告警行和租约归还超时在线上能看到。这一条改的是 SDK，grok_build 的辅助进程也一样适用。

### 49.5 插件（Go）

- 冻结工具（S5）：`FreezeAgent` 用 `explicitUserAgent` 判断“没有自己的 User-Agent”，存着旧默认值的账号也写入当前默认值并记 `frozen_user_agent`（47.2、47.4）。
- `kv` 授权（S6）：清单 `kv` 权限的说明（中英）补上主要用途：跨节点共享辅助进程按账号的运行时状态，未授予时所有 Codex 请求都会失败。Init 的 CAS 探测遇到 `PERMISSION_DENIED` 时 Init 失败，错误信息写明缺少 `kv` 授权（此前只记一条 WARN，插件显示健康，请求却全部 503 换号）。
- 删除死代码（S9）：`ClassifyError` 里认传输错误中 `local capacity: `、`codex_shared_state_unavailable` 的分支（`localCapacity`、`isSharedStateUnavailable` 的 `status == 0` 分支）走不到：`hostCompat` `>=0.3.14` 的核心都先把这两种本机拒绝包成 `core.ErrUpstreamTransportLocal`，不问插件（CONTRACTS §157.9）。WebSocket 连接内的 503 error 事件仍由插件分类为 `local_failure`。
- 官方版本号一致性（S8）：新测试比对 `OfficialVersion` 与 `next/codex-cli/Cargo.toml`、`ui/native/src/uaPresets.ts` 的 `CODEX_CLI_VERSION`、`messages.ts` 与 `manifest.json` 描述里的 `codex-tui/<版本>`，并检查 `LEGACY_PRESET_VERSIONS` 不含当前版本。下次对齐官方漏改一处就会失败。
- 文档与注释（S9、S10）：44.2 与 CONTRACTS §162 写明 0.7.10 实际在 2026-12-17 23:50 随核心 0.3.17 上线；§44、§46 标题改成实际版本；`statesvc.go` 的引用改指本文第 44 节；`osinfo.go` 注释核对为 0.178.0 的 `os_info` 3.14.0（与 0.174.0 相同，格式化不变）；清单 `routes.admin` 英文说明补逗号；CONTRACTS §169 与控制台粘性规则说明补“取值应为会话粒度”。

### 49.6 测试

- 辅助进程（`cargo test --locked`，145 个通过）：`state_backend::tests::update_takes_a_replayed_answer_as_its_own_write`、`ws_upstream::tests::a_replayed_swap_takes_the_lease_it_wrote`（#83 B3 幽灵租约的反向断言）、`ws_upstream::tests::an_unconfirmed_lease_is_released`（报错与挂住两种）、`accounts_check::tests::a_replayed_claim_is_still_ours`、`accounts_check::tests::a_claim_dropped_midway_leaves_the_check_due`（B4）、`ws_relay::tests::a_frame_waiting_on_the_store_still_serves_both_sides`（会话池卡住时上游 Ping 得到 Pong、上游事件到达核心、核心关闭后 2 秒内结束）、`ws_upstream::tests::shutdown_returns_this_nodes_leases`（只删本节点、跨账号、存储挂住时也在时限内返回）、`session_pool::tests::the_slot_table_outlives_its_longest_slot`（默认 12 小时，会话 TTL 20 小时时 60 小时），这 8 个修复前都失败；按审查补的 `accounts_check::tests::a_claim_whose_answer_was_lost_is_still_ours_next_time`（CAS 已执行但应答丢失）、`ws_upstream::tests::shutdown_returns_a_lease_whose_release_is_pending`（后台释放挂住时退出仍删掉租约）、`ws_relay::tests::a_core_close_after_a_held_message_ends_the_wait`、`state_stats::tests::swap_outcomes_are_classified`，以及 `the_slot_table_outlives_its_longest_slot` 新增的“轮次 TTL 10 小时 → 表 20 小时”，修复前同样失败。另有补覆盖的 `session_pool::tests::a_failed_route_write_after_the_table_swap_finds_the_slot_again`（表 CAS 成功、路由 `set_many` 失败：请求报错，下一次拿回同一个槽，修复前后都通过）、`ws_relay::tests::only_observed_events_are_kept_while_waiting`，和新功能的 `state_stats::tests::a_period_reports_its_counts_and_warns_when_slow_or_contended`、`state_backend::tests::swaps_count_conflicts_and_replays`。测试替身 `ReplayBackend`（重发、执行后报错、执行后挂住、不执行挂住）与 `StalledBackend` 模拟 go-redis 重发和存储卡住。
- 指纹：按 `fpcapture` 黄金样本 `codex-0.178.0/codex-tui` 回放 11 个场景，与 develop 的辅助进程比对输出逐字节相同，指纹不变。
- 插件：`TestFreezeAgentReplacesAFormerDefault`、`TestProbeStateCAS`（缺 `kv` 授权）、`TestClassifyError`（传输错误里的本机拒绝按普通传输错误分类）、`TestOfficialVersionEverywhere`、`TestLegacyPresetVersionsExcludeOfficial`。核心 SDK：`clibridge` 的 `TestStderrWarningsAtWarn`（两种告警格式按 Warn，其余按 Debug）。
- `TestCodexCrossNodeSharedState` 在 #83 审查时冷跑失败过一次（2.85 秒，输出没有留下）：本次清掉测试缓存后连跑 5 次、`-race` 3 次都通过，next CI 历史里失败过的运行也没有它；能在几秒内失败的路径是找不到辅助进程二进制且 PATH 里没有 cargo（`build sub2api-codex-cli: exec: "cargo": executable file not found`，本地复现 0.69 秒失败），属环境问题，测试代码不改。

## 50. 0.8.0：升级对齐官方 `codex-rs` `rust-v0.179.0`、裁剪 `sub2api-codex-cli` 为纯指纹传输层、跨协议会话伪装防限流、多节点状态同步与全量客户端/请求遥测模拟（2026-12-19，用户要求；核心契约见 CONTRACTS §172；`hostCompat` `>=0.3.21 <0.4.0`，`hostUICompat` `"^4.0"`；无数据库迁移，可滚动）

- **官方 `codex-rs` `rust-v0.179.0` 全面对齐与结构化上游身份预设**：
  1. `codex` 插件升至 `0.8.0`，随包 `sub2api-codex-cli` 升至 `0.179.0`，出站权威头 `version` 升为 `"0.179.0"`（含 `GET /backend-api/codex/models?client_version=0.179.0`）；账号编辑页（`CodexAuthForm`，`全局配置 / 独立配置`）与插件设置页（`CodexSettings`，`跟随运行主机 / 指定客户端预设`）统一移除手工 `User-Agent` / `Originator` 原始文本框，补齐 `MacOS · Desktop`、`MacOS · CLI`、`Linux · Desktop`、`Linux · CLI`、`Windows · Desktop`、`Windows · CLI` 六大官方客户端预设【注：`0.8.11` 起为对齐随包 Linux 静态 OpenSSL TLS 指纹，前后端重新锁死 `linux_only`，预设目录移除 macOS、Windows 与 `Linux · Desktop`，仅保留 `Linux · CLI`（30 组预设），见第 60.2 节】、系统/架构下拉与可选终端标识并自动生成 `user_agent` + `originator`（`Desktop` 为 `Codex Desktop/0.179.0 (…) unknown (Codex Desktop; 26.1215.22330)`、遥测 `rpc_transport: "stdio"`、OTLP `originator: "codex_desktop"`；`CLI` 为 `codex-tui/0.179.0 (…) <terminal> (codex-tui; 0.179.0)`、遥测 `rpc_transport: "in_process"`、OTLP `originator: "codex-tui"`；存量第一方预设 UA 读取时默认自动升级内核版本至 `0.179.0`）；
  2. 对齐 `0.179.0` 全字段白名单、缺省补齐与非法值改写：`sandbox` 严格对齐官方 7 值集合 `{"none","external","seatbelt","seccomp","windows_sandbox","windows_elevated","windows_mxc"}`（Linux 默认 `"seccomp"`、Windows 默认 `"windows_sandbox"`、macOS 默认 `"seatbelt"`，自动改写旧版 `"landlock"`/`"windows"` 及跨 OS/非法值）；剥离未知顶层 JSON 字段，校验并修复 `reasoning`（未知 `effort` 回退模型默认值、剥离未知子键）、`text`、`include`、`stream_options`（仅保留 `"sequential_cutoff"`）、`parallel_tool_calls`、非数组 `tools` 及 `x-codex-turn-metadata`（补齐 `subagent_kind`、子代理默认 `/root` `agent_name`、`memory` 与 `guardian` 专属字段，拦截 `> now + 5m` 的未来时间戳 UUIDv7 与 `turn_started_at_unix_ms`）；单遍 `jsonedit` 原位校准或合成 `input[i].internal_chat_message_metadata_passthrough` 四键白名单（历史轮次保留原 `turn_id`，工具输出仅含 `{"turn_id","create_time"}`，非 `Responses Lite` 剥离 `content_item_metadata`，零重复键）。
- **跨协议客户端伪装、`>4` 会话隔离、会话级 `TurnEpochs` 与防 `429 turn_rate_limit_exceeded` 限流**：
  1. **双层外源请求头防漏**：核心网关仅在原生未转换路由透传粘性规则 `pass_headers`（CONTRACTS §112.4），同时 `sub2api-codex-cli` 在 HTTP 与 WebSocket 出站侧兜底剥离 `x-claude-*`、`anthropic-*`、`x-stainless-*`、`x-goog-*` 外源 SDK 头；
  2. **Claude Code / API 会话精确识别与 `>4` 并发会话零串台**：在剥离不支持字段前优先提取 Claude Code `_session_<uuid>`、`x-claude-code-session-id`、`conversation_id` 与网关 `SessionFingerprint`，全文剥离 `<system-reminder>…</system-reminder>` 等合成块后锚定当前用户轮次；`ThreadMeta`（`TurnState`、`PendingTurn`、`TurnEpochs`）与 `ReasoningCache` 统一按 `logical_thread_id` 严格隔离，即使 `>4` 个并发会话共享同一 `SessionSlot` 出站 `thread-id` 也绝不互相覆盖；
  3. **会话级有序 `TurnEpochs`、零冗余 `TurnIDMap` 与 `PreferBorrow` 非自父级保证**：无状态/跨协议客户端的历史用户轮次由各自 `ThreadMeta.TurnEpochs` 按会话轮次顺序还原（自动兼容 `/clear`、回退编辑与前部压缩裁剪，零跨会话 LRU 淘汰），`AccountPoolState.TurnIDMap` 仅记录显式客户端 `turn_id` 发生非恒等改写时的映射，配合 `RootLineage` 保障 `Root -> Child -> Grandchild`（即使省略 `root_turn_id`）完整继承根轮次；`PreferBorrow` 辅助请求（如并发 Haiku 标题/分类）锁定借用槽位的 `OwnerSession` 作为 `parent_thread_id` 并避开同槽分配自身 `thread-id`（含 `SessionPoolSize == 1` 场景，杜绝 `thread-id == x-codex-parent-thread-id`），零额外消耗 5 槽/10 分钟根轮次配额。
- **插件与 `sub2api-codex-cli` 职责解耦及多节点对等同步（`internal/telemetry`）**：
  1. `sub2api-codex-cli`（`serve` 模式，`from_bridge == true`）退化为纯无状态线级指纹与传输桥（静态 OpenSSL TLS 指纹、各端点精确请求头顺序、`/otlp/v1/metrics` Rust `zstd` level-3 压缩、`ab.chatgpt.com/v1/*` `Accept-Encoding: identity`、WebSocket 帧与压缩），经独立 `stdout` 写线程非阻塞上报 `headers` 与 `turn_done` NDJSON 观测行；
  2. Go 插件在单一 `Host.KV` 命名空间 `"telemetry"` + 进程内 L1 缓存 + `Host.Publish` `"state.v1"` 广播上维护跨节点共享的 Cloudflare/LB Cookie 罐（含 `529` 淘汰 `__oailb`/`__cflb`、`426` 回退保留）、`SessionSlotPool`、固定窗口 `RootTurnPool`、HTTP `x-codex-turn-state`、WebSocket `previous_response_id` 续接血缘与无状态多轮 `reasoning.encrypted_content` 自动回填。
- **会话级直发 vs 客户端级单锁心跳分工与 15 分钟空闲彻底停机重激活（`telemetry_enabled` 一键启停）**：
  - **客户端级唯一值班心跳（`telemetry:owner:<acct_id>`，90s TTL）**：所有节点把本节点指标写入分钟分片 `otel:shard:<acct_id>:<min_epoch>:<node_id>`（含官方 41 桶直方图与多代理子线程 `codex.multi_agent.spawned` / `codex.multi_agent.turn.lifecycle`）；唯一持有 `telemetry:owner:<acct_id>` 的节点执行 5 步冷启动序列（`wham/accounts/check`、`wham/statsig/bootstrap`、`codex/models?client_version=0.179.0`、`wham/settings/user` 及 13 类托管计划 `wham/config/bundle`）与活跃期周期心跳（60s OTLP Delta 双 POST、270s 或跨节点 `x-models-etag` 广播即时唤醒刷新 `codex/models`、30–60m 后台 `accounts/check`、10m `statsig/bootstrap` 与 `/v1/rgstr` 真实曝光上报、15m 托管计划 `config/bundle`）；连续 15 分钟无活跃请求时收割末次分片、重置 `cli:state:<acct_id>` 冷启动标记、清零凭据并释放值班锁彻底停机（非 24 小时在线），后续有新请求到达时再次激活完整冷启动；前台或后台收到 401/403 立即跨节点广播 `cli:abort:<acct_id>` 终止全部 active/standby worker 且不复活；
  - **会话/轮次级各节点直发遥测**：每个出站槽位（`thr:init:<acct_id>:<final_thread_id>`）单次发送 `codex_thread_initialized`，跨节点多步工具调用循环在整轮最终回答完成（`!has_pending_tool_calls`）时由处理该请求的节点直接经账号代理聚合发送单条 `codex_turn_event` 及条件事件 `codex_web_search_event`、`codex_image_generation_event`、`codex_compaction_event`（控制台 `BuildTestRequest` 测试请求自动豁免）；全部后台旁路请求走 `SendAccountRequest{Background: true}`，零跨节点 OAuth 令牌存储、零 `audit_logs` 膨胀。
- **测试**：`internal/telemetry` 3 节点集群状态同步、多步工具轮单事件聚合、值班锁故障接管、15 分钟空闲停表、协议头黄金断言与 1.5s 停机零 HTTP 测试；`internal/codex` 20 项 `TestConformance`、`wire_0179_test.go`、`telemetry_adapter_test.go`（3 节点联调 + Claude Code 10 步 `<system-reminder>` 循环、并发 Haiku `PreferBorrow`、12 轮突发防限流与官方 `0.179.0` 基准对比测试）；前端 `CodexSettings.spec.ts` / `uaPresets.spec.ts`；`sub2api-codex-cli` Rust 单测；核心 `gateway` 跨协议粘性头防漏测试、`account` PostgreSQL 审计豁免测试与完整栈 `TestCodexEndToEndWireAlignment`、`TestCodexCrossNodeSharedState`。

## 51. 0.8.1：多节点跨节点 OAuth 令牌刷新实时同步（Redis `cli:auth:<acct_id>`）与 OTLP 分钟分片 CAS 原子合并（2026-12-19，用户要求；核心与 `sub2api-codex-cli` 0.179.0 不变，`hostCompat` 仍为 `>=0.3.21 <0.4.0`；无数据库迁移，支持插件包在线热升级）

- **活跃期账号鉴权快照写入 Redis `cli:auth:<acct_id>` 跨节点实时同步**：
  1. 当流量最初落在节点 A（节点 A 抢到 `telemetry:owner:<acct_id>` 负责客户端周期心跳），后续流量全部切到节点 B 并在节点 B 触发核心刷新 OAuth `access_token`（或管理员修改代理/上游身份预设）时，任一流量节点在 `PrepareRequest` 中检测到凭据变化或到达 20 秒活跃续期步长（含持久 WebSocket `touchClientLastActive`），立即将 `accountAuthSnapshot` 写入插件隔离命名空间 `"telemetry"` 下的 `cli:auth:<acct_id>`（`TTLClientAuth = 30m`）并广播 `BroadcastEventClientStateSync`；
  2. 值班节点收到广播后毫秒级更新本地 L1 与持有租约的 `w.auth`（非值班 standby 节点内存仍保持零凭据），并在每次周期鉴权心跳（`wham/accounts/check`、`codex/models`、`wham/statsig/bootstrap`、`wham/config/bundle`）及 `x-models-etag` 后台刷新前从 `cli:auth:<acct_id>` 拉取最新快照（即使广播丢包也保证使用最新令牌），且全程**零 `Host.Account` 审计日志读取**；
  3. **值班故障接管与并发轮换防误杀**：原值班节点重启/停机释放租约后，备用节点接管 `telemetry:owner:<acct_id>` 时直接从 Redis `cli:auth:<acct_id>` 恢复鉴权快照继续完整周期心跳，无需等待新前台请求；若后台心跳在途期间恰逢另一节点刚完成令牌轮换而收到上游 `401/403`，`checkAuthRejected` 先核对 Redis `cli:auth:<acct_id>`，若已有更新令牌则热切换至新令牌而不误触发全集群熔断；
  4. **生命周期自动清理**：账号连续 15 分钟空闲自动停机、账号停用、真 `401/403` 鉴权熔断以及关闭 `telemetry_enabled`（`StopAllOwners`）时，立即从 Redis KV 删除 `cli:auth:<acct_id>` 并广播清空全集群 L1。
- **OTLP 分钟分片原子排空 + `KVCompareAndSwap` 增量合并与摘取**：
  1. 流量节点刷盘时原子排空进程内 `e.shards[acct_id][min_epoch]` 增量（RPC 异常时自动回滚回本地待刷缓冲，零指标丢失），通过 `pluginsdk.KVCompareAndSwap` 将增量原子合并进 `otel:shard:<acct_id>:<min_epoch>:<node_id>`；
  2. 值班节点收割历史密封分钟（`<= cur_min - 1`）或空闲停机末次收割时，`KVGetMany` 批量发现非空分片后以 `KVCompareAndSwap(..., Delete: true)` 原子摘取并删除（若摘取瞬间有跨分钟/时钟偏移晚到增量写入则自动重读合并后摘取），保证跨节点任意同分钟多次刷盘与跨分钟边界晚到观测均**不多算、不少算（Strictly Exactly-Once）**。
- **测试**：`cluster_test.go` 新增 `TestClusterOwnerPicksUpRefreshedTokenOnTrafficSwitchToNodeBAndCleansUpAuthKV`（流量从节点 1 切至节点 2 并轮换 `tok-v1 -> tok-v2`、旧令牌返回 401 时节点 1 心跳零中断切换新令牌、节点 1 停机后备用节点无流量自动从 Redis `cli:auth` 接管鉴权心跳、15 分钟空闲彻底删除 Redis `cli:auth`）与 `TestClusterCrossNodeMultiFlushAndLateMinuteShardExactCount`（同分钟多次刷盘 CAS 累加 + 业主收割后晚到同分钟分片零重复计数）。

## 52. 0.8.2：多节点鉴权零 L1 明文与长连接退役令牌防护、无锁池 CAS、WS `426` 粘性保全与 `0.179.0` 线级细节终审对齐（2026-12-19，用户要求；核心保持 `0.3.21`，`sub2api-codex-cli` `0.179.0` 随包重编，`hostCompat` 仍为 `>=0.3.21 <0.4.0`；无数据库迁移，可滚动/热升级）

- **多节点令牌轮换、持久 WebSocket 冻结凭据防护与零 L1 明文存储（`internal/telemetry`）**：
  1. **零 L1 明文 `cli:auth:<acct_id>` 与定向值班唤醒**：移除 `PrepareRequest` 对 `cli:auth:<acct_id>` 的常规批量预取，`saveClientAuth` / `touchClientAuthTTL` / `loadFreshClientAuth` 全部走 `writeBackendOnly` / `readBackendOnly` 直接读写 Redis KV，进程内仅用 32 字节 SHA-256 摘要 `authMemo` 做写入节流，并发送 `Value: nil` 的空载荷 `"state.v1"` 广播，仅持有 `telemetry:owner:<acct_id>` 的唯一值班节点异步重读 KV 刷新 `w.auth`，全集群任意非值班节点的进程内存与 L1 缓存保持**零明文 OAuth 令牌**；
  2. **持久 WebSocket 冻结旧令牌防污染（`LastTokenHash` / `RetiredTokenHashes`）**：核心长连接网关在握手时固定会话级账号快照 `s.pacct`（CONTRACTS §123/§124.2），当另一节点在 HTTP/新连接上刷新 OAuth 令牌后，存量长连接后续帧仍携带旧令牌进入 `PrepareRequest`。`ClientState` 跨 15 分钟空闲重置保留 `LastTokenHash` 与最近 8 个 `RetiredTokenHashes`：一旦识别到退役旧令牌或已冷启动长连接的续接帧，仅延长 Redis 中既有新令牌 `cli:auth:<acct_id>` 的 TTL（本机若为值班节点则直接借用活跃 `w.auth` 发会话事件），绝不用旧令牌回写覆盖 Redis `cli:auth` 或值班节点 `w.auth`；
  3. **在途 `401` 重试链防误熔断与 `403` 解耦**：`activeTurnRecord` 记录 `WireAccessToken` 并维护 60 秒窗口内的单步 `prev` 重试链，HTTP 响应仅在 `turn_done` 时消费记录（不在 `headers(401)` 提前销毁）；前台与后台仅在 `401`（忽略前台 `403` 模型/权限拒绝与非对话 `RequestKind` 旁路观测）时调用统一 `checkTokenRejected` 比对本次请求实际使用的令牌与 Redis `cli:auth` 最新令牌，确保后台旧令牌在途 `401` 及前台 `401 -> 核心 Refresh -> 同轮重试 200` 既不误熔断全集群 owner，也不丢失重试轮次的 `codex_turn_event`。
- **分布式状态机、WS `426` 回退与有界停机加固**：
  1. **会话池纯 CAS 无锁化与广播清脏**：`resolveAccountPools` 移除分布式轮询锁与微批盲写，改为进程内互斥 + 纯函数 `KVCompareAndSwap` 原子更新 `cli:pool:<acct_id>`；`handleBroadcast` 收到非空状态广播时调用 `putL1AndClearDirty` 同步清除同键待刷 `dirty`，防止 100ms 微批刷盘用旧快照覆盖对端新广播；
  2. **OTLP 分片 CAS 冲突回滚与停机顺序**：`flushLocalShardsAndDirty` 以 `flushMu` 串行化，先刷 `otel:nodes` 目录（失败重入 `dirty`）再执行分片 `mergeShardDeltaToKV`，连续 8 次 CAS 冲突返回 `errShardCASExhausted` 并经 `restoreUnflushedShardDelta`（带 20 分钟过期护栏）回滚回本地内存；`Plugin.Shutdown` 改为先 `p.bridge.Close()` 排空辅助进程末次 `stdout` 观测行，再按父 `ctx` 预算切分 `e.wg.Wait()` 与末次 KV 落盘/`LockRelease`；值班协程 `runAccountOwnerLoop` 监听 `sdkLock.Keep` 的 `keepCtx.Done()`，租约丢失即刻退位并清零凭据；
  3. **WebSocket `426 Upgrade Required` 无损回退**：`BridgeWireObservation.IsWSUpgradeRequired()` 将 WS 握手 `426` 从 `IsUpstreamFailure()` 豁免并在吸收 `Set-Cookie`、`ETag` 后提前返回，完整保留 L1 `__oailb`/`__cflb` 负载均衡 Cookie、`ThreadMeta.TurnState` 与后续回退 HTTP 请求复用的 `activeTurnRecord`。
- **官方 `rust-v0.179.0` 线级协议与遥测细节对齐**：
  1. **模型画像与请求体规范化**：对齐官方 `0.179.0` `models.json` 全部 15 款模型画像——`gpt-6.3*` 支持 `persistent` 并改写为 `"disabled"`（`effort` 为 `"none"` 或 `"disabled"` 时绝不注入 `"summary": "auto"`），`ultra` 在 `gpt-6.3*`/`6.2*`/`6.1*`/`6-astra`/`5.5` 解析为 `"xhigh"`、在 `gpt-6-sol`/`6-luna`/`5.6`/`daybreak` 解析为 `"max"`，`gpt-5.5` 将不支持的 `"max"` 钳制为 `"xhigh"`；无 `reasoning.summary` 时剥离 `stream_options`；`Responses Lite` 强制 `parallel_tool_calls: false`；`request_country` 大小写归一化并将 `"XX"` 改写为 JSON `null`；`memory_consolidation` 无条件剥离 `x-codex-turn-metadata` 中 6 个线程/窗口标识键；Go 与 Rust 双侧 `os_info` 补齐 `Raspberry Pi OS` 等不含 `"linux"` 子串的 Linux 发行版前缀（自动推断 `sandbox: "seccomp"`）；`DecorateAux` 补齐 `ObsContext.AccountID`；
  2. **遥测枚举与 `auth.openai.com` 鉴权头序**：`managedConfigPlans` 补齐 `"hc"` 与 `"education"` serde 别名；Statsig `window_type` 按 `Persona` 动态映射 `"app-server"` / `"cli"` / `"tui"`；工具事件 `final_approval_outcome` 对齐 `"unknown"`（`web_search` `terminal_status: "completed"`），进程内子代理 `codex_thread_initialized` 的 `app_server_client.rpc_transport` 对齐 `"in_process"`；`sub2api-codex-cli` 新增 `AUTH_HEADER_ORDER` 对齐桥接模式下 `auth.openai.com`（`/oauth/token`、`/oauth/revoke`、`/api/accounts/deviceauth/*`）的官方请求头顺序。
- **测试**：新增编译期 AST 零直连守卫测试 `netguard_test.go`（`TestNoDirectNetworkOrTLS`）；`wire_0179_test.go` 新增 `TestWire0179ModelProfilePersistentUltraRequestCountryAndDistroSandbox`；`cluster_test.go` 新增 `TestClusterStaleToken401Foreground403Retry200AndWSFrozenTokenGuard`、`TestClusterWS426FallbackPreservesCookiesTurnStateAndTurnRecord`、`TestClusterConcurrentPoolCASBroadcastDirtyClearAndShardCASRollback`；`codex-cli` 新增 `Raspberry Pi OS -> seccomp` 与 `auth.openai.com` 头序单测。

## 53. 0.8.3：逐行对齐官方 `codex-rs` `rust-v0.179.0` 线级协议与遥测、多节点单客户端模拟终极闭环、9 包无环 DAG 解耦重构与非自证源码一致性验证（2026-12-21，用户要求；核心、SDK 与网关生产代码零改动，`sub2api-codex-cli` `0.179.0` 随包重编，`hostCompat` 仍为 `>=0.3.21 <0.4.0`；无数据库迁移，可滚动/热升级）

- **清单权限、零审计凭据同步、Outbox 事件驱动清理与 9 包无环 DAG 架构（`manifest.json`、`internal/*`、`architecture_guard_test.go`）**：
  1. 清单新增 `"app.events.v1"` 能力（`events.subscribe: ["account.updated", "account.status_changed", "account.deleted"]`）与带 `scope.subscribe` 的 `"events"` 宿主权限（共 10 项 `hostPermissions`；内置升级自动批准，商店升级提示中风险增项），并声明 `passHeaders`（`x-codex-guardian`、`x-claude-code-session-id`、`x-claude-code-parent-session-id`、`x-claude-code-request-class`，插件提取会话线索后经 `Upstream.RemoveHeader` 彻底剥离）；修正 `net.direct` 描述为 `HTTP/1.1`；`Simulator.Init` 在启动时执行零残留 `KVCompareAndSwap` 权限探测，未授予 `"kv"` 宿主权限时直接返回明确 `PERMISSION_DENIED`；
  2. **0ms 后台刷新同步与零 `audit_logs` 膨胀**：`ParseRefreshResponse` 与 `ParseQuotaResponse` 统一经 `clientsim.Simulator`（`OnRefreshSynced` / `OnQuotaPlanObserved`）调用 `bgtelemetry.Service.SyncRefreshedAccountAuthWithPlan`（同步新令牌、规范化套餐类型、递增 `TokenGeneration` 并退休旧令牌哈希），永久 `AUTH_REJECTED` 与 `401` 熔断同步将失效令牌写入 `RetiredTokenHashes` 防在途请求复活，并守护持久 WebSocket 连接冻结旧令牌续传（`F-09`）不覆盖新刷新令牌；`OnEvents` 收到 `account.deleted`、`account.status_changed`（非 `active`/`cooldown`）及 `account.updated`（触及 `credentials`/`proxy*`/`schedulable`/`settings`/`status` 时先落盘 `PendingFlushPersona` 并重置冷启动状态）时毫秒级跨节点清除 `cli:auth` 并停止值班 worker，全程**零 `Host.Account()` 调用、零 `plugin.account.read` 审计日志刷屏**；
  3. **9 包严格无环 DAG 隔离与单生产文件 `< 380` 行 / 结构体字段预算门禁**：彻底移除旧 `internal/telemetry` 巨石包、14 回调 `TelemetryHooks` 与 6–8 次重复 JSON 解析，将 `next/plugins/codex/internal/` 重构为严格有向无环图（DAG）的 9 个平铺包——`codexprim`（零内部依赖纯标准库原语）、`persona`（统一 UA/Originator、纯文件 OS/终端探测、设置校验与严格 OTLP 标签校验）、`kvstore`（泛型 L1 + 批量 IO + 单调 CAS + 带版本单调广播 + 锁）、`account`（凭证/JWT、原始 `HttpClientBuilder` 设备码与 PKCE OAuth、纯值 `RefreshOutcome`/`QuotaOutcome` 刷新与用量、重置额度、错误分类、身份冻结）、`wiredisguise`（100% 纯函数单遍 `InspectInbound` + `DeriveIdentityWithOptions`/`ApplyResolvedLineage` + 单次 `jsonedit` `ShapeRequest` + HTTP/WS 排头）、`simstate`（纯状态零鉴权/OTel 泄漏：分布式 `CookieJar`、`SessionSlotPool`/`RootTurnPool`、`WSLeaseState`、`ThreadMeta`、`ThreadReasoningCache`）、`bgtelemetry`（8 分片 `IngestPool`、`ShardBuffer`、`AuthSync`、`AsyncSender`、`OwnerSupervisor`、OTLP & Analytics `0.179.0` 构建器及 `(namespace, tool_name)` 精确白名单分类器）、`clientsim`（单遍客户端模拟门面 `Simulator`）与极简宿主适配器 `codex`（5 个 `< 200` 行生产文件）；`architecture_guard_test.go` 遍历模块全部非测试 `.go` 文件强制 `< 380` 行预算、单结构体平铺字段 `<= 32` 与无环 DAG 白名单。
- **`sub2api-codex-cli`（`0.179.0`）桥接/独立 CLI 分离、压缩帧头、防走私与工具分类对称**：
  1. **桥接内核与独立 CLI 隔离、`zstd::bulk` 单段帧头、`fresh_connection` 与自定义 CA 加固**：`next/codex-cli/src/` 将无状态桥接链路（`server/`、`http_client/`、`ws_relay/`、`ws_upstream/`、`wire_tap/`、`custom_ca/` 及字节扫描/头序/压缩模块）与独立本地命令（`standalone/`）清晰拆分为 `< 430` 行低嵌套模块；`/otlp/v1/metrics` 改用 `zstd::bulk::compress(input, 0)`（单段帧头 `Single_Segment_Flag = 1` + `Frame_Content_Size`，对齐 `opentelemetry-otlp 0.31.0`）及 `Accept-Encoding: zstd,gzip`，`/backend-api/codex/responses` 保持 `zstd::stream::encode_all(..., 3)` 流式帧头（全路径剥离陈旧 `Content-Length`）；`/codex/responses`、`/codex/models`、`/codex/analytics-events/events`、桥接 `/wham/accounts/check` 与 `auth.openai.com` 鉴权请求统一启用 `fresh_connection`（未鉴权 OAuth/设备码流强制 `ephemeral`，`CodexHttpPool::new_bridge()` 零分配独立状态）；支持 OpenSSL `-----BEGIN TRUSTED CERTIFICATE-----` 并对显式非空 `CODEX_CA_CERTIFICATE` 严格 fail-closed；
  2. **单遍 `O(N)` 零 DOM 字节扫描器、顶层重复键防走私与 64B SSE `[DONE]` 异步排空**：独立 `json_scan.rs` / `sse_terminal.rs` / `header_order.rs` 模块，对 9 个路由/安全敏感顶层键做位掩码重复键检测（歧义帧自动回退 DOM 去重，杜绝跨租户 `previous_response_id` 走私；空 `client_metadata` 整键省略），拦截入站 WS `Message::Binary`；`sse_terminal.rs` 在流式分块或 HTTP/2 的终态边界（含 `response.done`）0ms 结束下游响应流，并在 `100ms` 后台任务排空最多 64 字节 `data: [DONE]` 尾部确保干净 TCP `FIN`；
  3. **流首帧 `turn_started`、WhatWG 多行 `data:` 拼合、`ttfm_ms`/`ws_pending_key` 与 Go/Rust 工具分类 100% 对称**：WS 握手回传精确 `ws_pending_key`；按响应头到达时刻初始化首帧耗时、拼合多行 `data:` 并记录 `[DONE]`、`web.run`/`image_gen.imagegen` 调用与首条助手消息 `ttfm_ms`；`bgtelemetry/tool_classify.go` 与 `wire_tap/tool_classify.rs` 保持 100% 对称——优先匹配 `mcp__*`（归一化缺省 `"functions"` 命名空间），对齐 Multi-Agent `collab` 与内置 `control` 工具，并将 `request_permissions`、`tool_suggest`（`RequestPermissionsHandler` 未覆写 `is_builtin_control_tool()`）、`"stop_agent"` 以及全部 15 个 `MessageBoardTool` 线级工具名（`get_channels`、`subscribed_channels`、`create_channel`、`upsert_channel`、`append`、`list_threads`、`search_posts`、`read_thread`、`read_post`、`subscribe`、`unsubscribe`、`post`、`get_channel_names`、`read_board`、`list_channels`）严格归类为 `"builtin_harness"`（绝不误归为 `control`、`collab` 或 `dynamic`）。
- **`internal/kvstore` + `internal/simstate` + `internal/bgtelemetry` 多节点单客户端不变式（`F-01`..`F-12`）**：
  1. **带版本单调广播 `kvstore.Store`（`F-03`）与严格 RFC 6265 `CookieJar`（零 `>=400`/`529` 误踢）**：`kvstore.Store` 以 64 分片按键互斥锁 `keyLocks`（0.8.9 起取代全局 `ioMu`，多键操作按分片升序位掩码加锁）+ 单调 `keySeq` 与带版本号单调广播合并器（`AcceptBroadcast`）防止乱序广播、慢 RPC 或冷读回滚最新状态，24 次抖动退避 CAS 重试（支持 `InitialKnown` 复用预取字节省去首轮 `KV.Get`）且绝不对 CAS 聚合键排队 `stageDirty` 盲覆写，并在 `PrepareTurnState` 单次 `KVGetMany` 搭载热键 20s 软重验（`F-04`）；`CookieJar` 完整实现官方共享 `reqwest::cookie::Jar` RFC 6265 语义（限定 `*.chatgpt.com` 与 `(*)chatgpt-staging.com` 并排除 `(*)ab.chatgpt.com`、等长 Path 确定性优先 `HostOnly`、SipHash-2-4 罐序），对 HTTP `>= 400` / `529` 零淘汰共享 `__oailb`/`__cflb`；
  2. **`TurnRoutes` 双索引（`F-01`）、`IsAuxHelper` 全链路隔离（`F-02`）、`IsProbe` 零槽位旁路、不可变 10m `RootTurnSlot.ID`、多键跨账号归属预检与 4 会话槽全在途零碰撞隔离**：`ProbeAccountModel`（`probe-*`）走 100% 确定性 10m `(probeThreadID, probeTurnID)` 旁路（`0` 槽占用、`0` CAS、`0` 遥测、`analytics_enabled: false`）；无状态多步工具续传在入池前由预取 `thr:meta.LastTurnID` 还原同轮 `turn_id` 且 `TurnRoutes` 同时按 `turn:<final_turn_id>` 与逻辑键双索引（`F-01`，5 个根槽占满且含并行子代理时多步工具循环仍 100% 命中原轮次，CAS 耗尽降级只读借槽 `F-11`）；`PrecheckRequestFull` 在单次 `KVGetMany` 中同时预检主会话归属键（支持 36 位 UUID 与非 UUIDv7 会话的 `"ck_<32hex>"` `ClientOwnerKey`）、只读校验 `RawClientParentUUID` 与 `RawClientForkedUUID` 父/分叉跨账号归属以及 `resp:<acct>:<prev_id>`，任一命中异号即触发跨账号盐化隔离；`allocateFreeSessionSlot` 与 `mintUserRootTurnID` 拦截快钟客户端未来时间戳 UUIDv7 防止污染 `SessionLastTs`/`TurnLastTs`；空闲 `SessionSlot` 被新会话淘汰时清理陈旧 `SessionRoutes` 并推进 `SessionSlot.MaxWindowNumber++` 与 `HistoryInit = "cleared"` 开启干净新窗口，而当全部 4 个 `SessionSlots` 均在途（`nowMs < InFlightUntilMs`）到达第 5+ 并发根会话时自动转为借用父槽 `collab_spawn` + 独立 `sub_thr:<logical>` 子线程并复用已有 `RootTurnSlot`，杜绝双在途流共享同一 `thread-id`；统一谓词 `IsAuxHelper`（`F-02`）使 `thread_title`/Haiku/`memory` 辅助调用使用临时非占槽线程 + 共享 10m `HelperTurn` 且全链路绝不预取、创建或污染主对话 `thr:meta`；`RootTurnSlot.ID` 在 10m 窗口内不可变（全集群 10m 不同 `root_turn_id` 严格 `<= 5`），跨轮重复助手文本按步有序 `Occurrences` 精确回填 `reasoning.encrypted_content`；
  3. **零前台热路径锁（`F-06`）、8 分片观测摄取（`F-08`）、精确配对 WS 租约与纯 CAS 差量扣减分片收割**：前台请求热路径彻底移除同步 `TryAcquireLock` 值班锁竞争（`F-06`，0 额外锁 RPC 唤醒后台 `OwnerSupervisor`），`stdout` NDJSON 观测经按 `AccountID` 哈希的 8 路分片有界 worker 池 `IngestPool` 并发保序摄取（`F-08`）；`cli:ws` 采用 45s 短租约 + 15s 续期、同 `NodeID` 重启幽灵租约自清理（`F-10`）与 `ws_pending_key` 精确配对的 15s 握手预留；Persona 轮换在网关热路径零 HTTP 阻塞（`PendingFlushPersona` 异步串行收割），冷启动 30s 自动续租 `LockTTLBoot` 下每步发送前实时拉取 `cli:auth` 最新非退役令牌；OTLP 分片按账号互斥双 POST 导出成功后再经 8 次纯 CAS 条件删除或直方图/计数器差量扣减（零无条件 `DEL`）；`Shutdown` 按 `sim.StopBackground()` → `bridge.Close()` → `sim.Shutdown(ctx)` 顺序在 `1.5s` 内有界释放全部 WS 租约与 90s 值班锁。
- **官方 `rust-v0.179.0` 遥测（`DaemonAutoStart = true`）与线级/伪装逐项对齐**（更新 §50–§52）：
  1. **`DaemonAutoStart = true` 身份映射、严格 `validation.rs` 标签字符集（拒绝逗号 `bundle_shape`）、`catalog_target="unclassified"`、82 键 `codex_turn_event`、反共享工具/私有 MCP 遥测脱敏与 8 小时守护常驻**：彻底移除实验性 `StatsigGates` 模块；`codex-tui` 输出 OTLP `service.name: "codex-app-server"`、`session_source: "vscode"` 与 Analytics `app_server_client.rpc_transport: "websocket"`（保持 TUI `turn_trigger: "user"`、`workspace_kind: "projectless"`），`Codex Desktop` 输出 `"codex-app-server"` + `"stdio"` 并在 `/wham/*` 保留 `"Codex Desktop/<ver> ..."` UA，`codex_exec` 输出 `"codex_exec"` + `"in_process"`，`codex_cli_rs` 输出 `"codex_cli_rs"` + `"in_process"`；根轮次 OTLP `session_source` 严格锁定为账号 `Persona` 自身映射值（忽略入站 `x-codex-turn-metadata.thread_source` 的 `"cli"`/`"exec"`/`"vscode"`/`"mcp"` 覆盖，并将 `maxSeriesPerShard` 提升至 `1024`）；内置默认身份固定为确定性 `linux-cli`（UI 同步 `pin_user_agent_version` 并覆盖全部 26 个官方 `KnownPlan`/`PlanType` SKU）；OTLP 输出 2 空格缩进 JSON、v1/v2 `bucketCounts` 严格编码为整数数组 `[]uint64`、非省略空 `"positive"`/`"negative"` 指数桶、1-ULP Base2 边界、41 桶 `turn.critical_path.*`、`websocket.request*` 无 `reauth` 标签；严格执行 `otel/src/metrics/validation.rs` 标签值字符集校验（**拒绝含 `,` 的标签值**：`app-server` 启动阶段抑制 startup `cloud_config_bundle` 指标，后台刷新在 `bundle_shape` 为 `"enterprise_config,enterprise_requirements"` 时因含逗号丢弃 `fetch_final` 与 `load`，仅保留无标签 `codex.cloud_config_bundle.fetch.duration_ms` 与 `fetch_attempt`）；`codex.remote_models.*` 统一使用 `catalog_target="unclassified"` 并上报 `codex.remote_models.lookup.outcome`；补齐每轮 5 项非禁用 Turn 指标与逐帧 `StreamEvents`；`codex_turn_event` 对齐全部 **82 项字段**（精确区分 `response.incomplete` 与官方 `api_bridge.rs` 错误三元组映射、上报 `web.run`/`image_gen.imagegen` 与 `codex_image_generation_event`），补齐 30 字段 `codex_control_tool_call_event`、`unified_exec`/第一方内置 MCP（仅限 `"codex_tui"` 与 `"codex_apps"`）/`patch`/`collab` 路由（`final_approval_outcome: "unknown"`）与 `73h` 成功响应确认 `thr:init`（当 `thread_id` 为嵌有不晚于当前时刻时间戳的 UUIDv7 时，`codex_thread_initialized.created_at` 对齐该 UUIDv7 秒级时间戳）；**严格抑制第三方客户端工具与用户私有 MCP 外泄**（不对 `/responses` 功能请求体做任何删改，仅在出站遥测侧拦截全部 `ToolCategoryDynamic` 外源工具名如 `Bash`/`Read`/`Edit`/`TodoWrite`/自定义函数以及非 `"codex_tui"`/`"codex_apps"` 的租户私有 MCP 服务器：零 `codex_dynamic_tool_call_event`、零私有 `codex_mcp_tool_call_event`、`dynamic_tool_call_count == 0` 并同步从 `total_tool_call_count` 与 OTLP `codex.turn.tool.call` 扣减以保持 100% 一致，同时完整保留 `HasPendingToolCalls` 跨步聚合为单条 `codex_turn_event`）；`BuildTurnEventsPayload` 严格对齐官方 `reducer.rs` 的 `events[]` 顺序（依次推入 `codex_compaction_event`、工具与 `web_search`/`image_generation` 明细事件，**`codex_turn_event` 恒置末尾**）；**解耦 15 分钟值班协程休眠与 8 小时虚拟守护进程常驻**（`DefaultProcessResidencyTTL = 8h`，`ClientState.ProcessResidentUntilMs` + `PersonaHash`：连续 15 分钟空闲时收割末次分片、删除 `cli:auth` 并释放 `telemetry:owner:<acct_id>` 值班锁休眠 worker，同时在 `cli:state` 中保留 `ProcessStartRecorded`/`BootCompleted`/`SettingsFetched` 等常驻状态，8 小时内同 `Persona` 新请求到达时热恢复而零重复发送 `codex.process.start` 与一次性冷启动握手，仅按 tick 正常续跑 5 分钟 `/codex/models` 与 15 分钟 `/wham/config/bundle`；空闲 `>= 8 小时` 或切换 `Persona` 时自动过期并执行全新冷启动）；
  2. **请求体、ID、Schema 与鉴权/配额对齐**：`gpt-6.3*` `persistent -> "disabled"` 仍补齐 `"summary": "auto"`（无显式 `stream_options` 时补 `sequential_cutoff`）且绝不擦除显式合法 `reasoning.summary`（仅 `"none"` 无显式 summary 时省略，`F-1`）；所有 `ResponseItem` 严格固定 `"type"` 为首字段并按官方结构体键序序列化，`context_compaction` 保留并盐化净化 `internal_chat_message_metadata_passthrough`（而 `additional_tools`/`configuration_update`/`compaction_trigger` 剥离残留 `passthrough`，`F-4`）；WS 非预热帧将核心校验的入站/重放 `x-codex-turn-state` 写入 `client_metadata["x-codex-turn-state"]` 而不在 Upgrade 头发送（`F-3`）；顶层 `instructions` 注入标记 `model.base_instructions`（置于预置 `input[0]=additional_tools` 之后，确定性 `msg_<uuidv5>`），Guardian 保留顶层 `tools`，含 `input_file` 请求禁止自动升 RLite；`local_shell_call` 用 `lsh_` 前缀，`passthrough` 对齐官方 **7 键白名单**，同账号重放保留 `rs_*` ID 并成对盐化非标准 `call_id` 为 `call_<24hex>`；工具 JSON Schema 仅在子模式/组合关键字上递归剥离 `$schema` 与补齐空 object（支持数组 `type`）`"properties": {}`（保护 `default`/`const`/`enum`/`examples` 字面量），并以规范化后工具字节计算预置 `at_<uuidv5>`；显式白名单过滤 `include`（`reasoning.encrypted_content` 置首）/`prompt_cache_options`/`access_programs`、迁移 `response_format` 并补齐缺省名 `"codex_output_schema"`、Stage-1 `memory` 保留 `x-codex-window-id`；`/wham/accounts/check` 解析并持久化工作区 `account_routing_override`（`"us"`/`"us_cr"`，忽略 `"NO_CONSTRAINT"`，跨 15 分钟空闲休眠保留并在热路径零 I/O 读取 L1 注入 `x-openai-account-routing-override`），`codex-tui` 非 FedRAMP 首次冷启动新增 3s 非阻断 `GET /backend-api/wham/security-setup`（`BackendClient` 头、无 `originator`，404/错误忽略不中断启动）；未鉴权设备码/PKCE 登录 POST 走原始 `HttpClientBuilder` 仅发 `Content-Type` 且令牌刷新省略 `Accept: application/json`（`F-5`），OAuth 回调兼容 `.onboarding_entrypoint=life_sciences` 且全链路截断前脱敏密钥；终态 `429`/`404`/`400`/`403` 错误分类保持完整对齐。
- **非自证官方源码一致性测试、架构门禁与全栈多节点真实二进制验证**：
  - `internal/bgtelemetry/official_source_parity_test.go`（`TestOfficialCodexRs01790SourceParity`）与 `internal/wiredisguise/official_wire_source_parity_test.go`（`TestOfficialCodexRSSourceWireParity`）直接解析 `third_party/openai-codex/codex-rs`（`rust-v0.179.0`）Rust 源码核对 `validation.rs` 标签字符集、`STATSIG_DISABLED_METRICS`、34/41 桶边界、`bucketCounts` 整数数组、OTLP Resource、82 项 `CodexTurnEventParams`、30 项 `CodexControlToolCallEventParams`、请求头序、33 项 `x-codex-turn-metadata`、7 项 `passthrough` 与全部 15 款 `models.json` 画像，`architecture_guard_test.go` 守护 9 包无环 DAG 与单文件 `< 380` 行上限；
  - `server/internal/app/{codex_wire_test,codex_crossnode_test}.go` 基于真实 PostgreSQL、Redis、双节点 `sub2api` 核心、`codex 0.8.3` 与 `sub2api-codex-cli` 完整覆盖跨节点 3 步无状态工具循环与推理密文回填（官方 `exec_command` 工具明细排在末尾 `codex_turn_event` 之前、外源工具零 `codex_dynamic_tool_call_event`）、`/otlp/v1/metrics` `zstd::bulk` 单段帧双 POST、跨节点 WS `ws_max_connections=1` 无冷却故障切换与 `426` 回退、持久 WS 下异地 OAuth 刷新零延迟同步与停用事件清理、托管 `business` 冷启动与 `1.1 MiB` 超长密文流、8 路并发 `ProbeAccountModel` 零槽位污染与 `529` Cookie 保持。
- **下游官方 Codex CLI 客户端接入安全清单**：
  - 使用官方 Codex CLI 连接 `sup2api` 网关时，务必在客户端机器做以下两项本机防串号/防双发配置：
    1. 执行 `codex logout` 清除本机残留的 ChatGPT 登录凭据，防止客户端本机凭据在旁路或直连请求中跨账号认领（claim）网关上游账号生成的 `response_id`；
    2. 在客户端 `~/.codex/config.toml` 中关闭客户端本地 Analytics 与 OTel 导出，避免客户端将本机环境或会话直接双发至 OpenAI 遥测端点（统一由网关按上游账号 `Persona` 模拟与脱敏）：
       ```toml
       [analytics]
       enabled = false

       [otel]
       metrics_exporter = "none"
       ```

## 54. 0.8.4：账号列表与详情显示订阅等级和到期时间（2026-12-21，用户要求，讨论串 #97；只改 codex 插件，核心、SDK、proto 与数据库迁移不变，`hostCompat` 仍为 `>=0.3.21 <0.4.0`，`hostUICompat` 仍为 `^4.0`；无迁移，可滚动/热升级）

### 54.1 数据来源与口径

- **不新增任何上游请求**：OpenAI 签发的 `id_token` 的 `https://api.openai.com/auth` claim 里本来就有 `chatgpt_plan_type`、`chatgpt_subscription_active_start`、`chatgpt_subscription_active_until`、`chatgpt_subscription_last_checked`。插件只读其中的 `chatgpt_subscription_active_until`（`account.JWTIdentity.SubscriptionActiveUntil`，按 RFC 3339 解析后统一成 UTC，格式错误或缺失为空；只读 `id_token`，不读 access token）。不照搬旧版 `backend/` 的 `accounts/check/v4`、`/subscriptions` 与 Firefox 指纹；codex 对上游的请求口径不变。是否自动续费、是否试用期令牌里没有，不展示。
- **凭证字段** `subscription_active_until`（非敏感，不在 `sensitiveFields`）：
  - 登录（`credentialsFromToken`，设备码与 Sign in with Codex 相同）写入；
  - 刷新（`ParseRefreshResponse`）：应答带新 `id_token` 时用它覆盖（新 `id_token` 里没有该字段时补丁写 `null` 删除旧值，保证套餐与到期来自同一个 `id_token`）；没有新 `id_token` 时保留旧值（补丁里不出现）；
  - 保存（`ValidateCredentials`）：提交了非掩码的 `id_token`（核心会先把 `******` 还原成库里的值）时按它填写或覆盖；其余情况只校验（必须是字符串、RFC 3339）并规范成 UTC。
- **数据新鲜度**：跟着令牌刷新走（核心定时扫描，access token 将到期时刷新；401 时立即刷新；控制台可手动刷新令牌）。到期日已过、令牌还没刷新时账号可能已经自动续费，所以界面显示“待核验”，不判为“已过期”。

### 54.2 KV 缓存与只读路由

- 插件 KV，namespace `subscription`，key 为账号 id，值 `{"plan", "active_until", "updated_at"}`（`account.Subscription`），读写在 `internal/account/subscription_cache.go`。0.8.4–0.8.6 的 TTL 是 30 天、批量读与重置次数共用 `loadCachedMany`；0.8.7 起两者都经 `accountCache`，不过期（第 57 节）。
- 写入：刷新成功（`Plugin.ParseRefreshResponse`，套餐取新令牌，缺失时取旧凭证；到期见上）；用量查询（`ParseAndCacheQuotaResponse`，即控制台“刷新用量”与重置后的用量重读）：取账号当前凭证（可读的 `id_token` 优先，否则存的 `plan_type`、`subscription_active_until`），`wham/usage` 应答带 `plan_type` 时套餐以它为准（更新，能看出已降为 Free）。两者都不知道时不写。KV 失败只记 warn。0.8.4–0.8.6 不看用量查询的成败都写（401 时会用旧 `id_token` 的套餐盖掉更新的值）；0.8.7 起只有查询成功（结果没有 `error_type`）才写（第 57 节）。
- 路由 `POST /subscription/summary` `{account_ids}` → `{accounts: {"<id>": {plan?, active_until?, updated_at}}}`：`scope: admin`，**新权限 `codex:view`**（低风险，默认 admin、operator，与 `codex:reset` 同样的默认，升级时按 CONTRACTS §5.7 自动沿用，不需要重新同意），`accounts: {action: "read", from: ["body:account_ids"]}`（核心先确认调用者能读这些账号）。插件路由的 `permission` 只能写插件自己的权限 key（核心按 `p:<插件>:<key>` 判定），所以设计稿里写的“复用核心 `accounts:read`”无法直接做到，改为 `codex:view` + 账号读校验。路由不发上游请求。0.8.4–0.8.6 只读 KV、不读账号凭证，KV 读失败时答 200 空结果；0.8.7 起 KV 里没有的账号由插件读一次账号已存的凭证补上（`Host.Account`，每个账号一条审计，之后不再读），KV 读失败答 503（第 57 节）。没有调用者 401，超过 500 个账号 400，宿主未就绪 503，没有套餐信息的账号不出现在应答里。
- **存量账号**：0.8.4 之前的账号没有 KV，也没有 `subscription_active_until` 字段。0.8.4–0.8.6 列表先显示“未知套餐”，要等下一次令牌刷新或“刷新用量”；停用的账号很少走到这两步，会一直显示“未知套餐”。0.8.7 起第一次出现在列表里时自动从已存的凭证补读（第 57 节），不必重新授权。

### 54.3 界面

- 列表：`account.list.quota` 插槽新增 `CodexPlanBadge`（权限 `codex:view`，排在 `CodexResetBadge` 前面，同一行、不换行）。套餐徽章 `SChip xs`：Free 灰（neutral），Go、Plus 天蓝（info），Pro、Pro 5x（`prolite`）、Pro Max 紫（accent），Team、Business、Enterprise、Edu 等工作区套餐 primary；未知套餐虚线灰；名称映射沿用 `plan.<id>` 词条（`prolite` 改为“Pro 5x”，`hc` → Enterprise，`education` → Edu），未收录的值首字母大写，超过 12 个字符截断、悬停看全名。到期文字：>7 天灰色“剩 N 天”；≤7 天琥珀“剩 N 天”；≤24 小时红色“今天到期 / 明天到期”；到期已过且仍是付费套餐琥珀“待核验”（悬停显示原到期日与“可能已自动续费，刷新令牌后确认”）；Free 且有过到期日（已过）红色“订阅已结束”（悬停显示结束日期）；从未付费的 Free 只有徽章；知道套餐不知道到期灰色“到期 —”（悬停“刷新令牌后显示”）；都不知道只显示虚线“未知套餐”。summary 还没回答（首屏请求未返回）或请求失败时什么都不显示，回答后才区分有数据与“未知套餐”（详情卡片同样）。同一 tick 的各行合并成一次 `POST /subscription/summary`（每 500 个账号一批，`summaryCache.ts`，重置次数徽章也改用它）。
- 详情：codex 详情标签页（`CodexResetTab`）顶部加“订阅”卡片（`CodexSubscriptionCard`，没有 `codex:view` 时不显示），只两行：订阅等级、订阅到期（绝对时间 + 状态；待核验时日期加删除线）。编辑表单 `CodexAuthForm` 的“当前授权”面板加一行“订阅到期”，读凭证里的 `subscription_active_until`。
- 不做筛选、排序、到期提醒（会动核心）。Team / Business 等工作区账号的到期时间口径（工作区计费周期还是个人订阅）需要上线后用真实账号核对。

### 54.4 测试

- Go：`internal/account/subscription_test.go`（`id_token` 订阅到期的有 / 无 / 格式错 / 非字符串 / 只在 access token 里；登录写入；`ValidateCredentials` 填写、覆盖旧值、掩码时规范化与格式错误拒绝；刷新时新 `id_token` 覆盖、无 `id_token` 保留、失败不出快照；KV + 路由：无数据为空、用量应答的 `plan_type` 优先、去重与非正整数过滤、不发上游请求、刷新快照覆盖、请求体非法与超过 500 个 400、无调用者 401、无宿主 503），`internal/codex/refresh_test.go`（补丁删除旧到期），`manifest_test.go`（新路由、`codex:view` 默认与风险、插槽顺序）。
- 界面：`CodexPlanBadge.spec.ts`（>7 天、≤7 天、≤24 小时今天 / 明天、待核验、订阅已结束、从未付费的 Free、到期未知、未知套餐、工作区配色与长名截断、阈值边界、一页只发一次请求；详情卡片的待核验与无权限时不请求）。

### 54.5 修复：跨节点 Cookie 罐每个请求回读 Redis

- **现象**：CI 的 `TestCodexCrossNodeSharedState` ③ 自 0.8.0（12-19）起时好时坏，例如 `node 2 request 10: Cookie "__oailb=oailb-0008; ..."，want ... __oailb=oailb-0009`：另一节点的请求带的是落后一轮的 `__oailb`。
- **根因**：0.8.0 把共享状态迁进 Go 后，节点间的一致靠“进程内 L1 + `state.v1` 广播 + 20 秒软重验”（`kvstore.GetManyWithSoftMaxAge`）。节点 A 收到响应后把 Cookie 罐 CAS 进 Redis 再广播；节点 B 的 L1 只在广播送达（核心经 Redis 订阅、再起 goroutine 调插件 `OnBroadcast`）后才更新。B 在这之前处理同一账号的下一个请求时，`PrepareTurnState` 的预取命中 B 自己上一轮留下的 L1（未满 20 秒不回读），于是发出 B 上一轮的 `__oailb`。测试等到 Redis 里有新值就发下一个请求，赶上广播还没送达就失败；在插件 `OnBroadcast` 里人为加 300 毫秒延迟可以稳定复现。
- **修法**：`kvstore.AlwaysRevalidate` 软重验期：键每次都放进同一次 `KVGetMany` 回读 Redis（读到就以 Redis 为准；键已不存在时丢掉 L1 副本；读失败才用 L1 副本，与原来预取失败时一样）。`batchPrefetchTurnKeys` 与 `LoadCookieJar` 的 Cookie 罐键改用它；其他键（槽位表、`thr:meta`、推理缓存、WebSocket 租约等）仍是 20 秒软重验。代价：请求开头那次 `KVGetMany` 不再能整个省掉（之前全部 L1 命中时为零次）。同一节点收到 `Set-Cookie` 时先改 L1（`ApplyCookieUpdatesL1Fast`）、随后在分片里 CAS 进 Redis；在这两步之间到达本节点的请求现在读到的是 Redis 里上一版的罐，与 0.7.x 每请求读 Redis 时的语义相同。
- **测试**：`internal/kvstore` `TestAlwaysRevalidateReadsThroughFreshL1`（L1 新鲜时仍取 Redis 的值、Redis 键已删时丢掉 L1、Redis 出错时退回 L1）；`TestCodexCrossNodeSharedState` 在 `OnBroadcast` 加 300 毫秒延迟时修复前必败、修复后通过。

## 55. 0.8.4 补充：授权地址参数顺序对齐 `codex-rs` `rust-v0.179.0`，以及有意不照搬的两项机制（2026-12-21，讨论串 #98；随 0.8.4 一同发布，`hostCompat` 仍为 `>=0.3.21 <0.4.0`；无数据库迁移，可滚动/热升级）

1. **`AuthorizeURL` 查询参数固定顺序**：Sign in with Codex 的授权地址改用 `EncodeOrderedForm`，按官方 `login/src/oauth/authorization.rs:21-41`、`login/src/server.rs:664-680` 的顺序输出 10 个查询参数（`response_type`、`client_id`、`redirect_uri`、`code_challenge`、`code_challenge_method`、`state`、`scope`、`id_token_add_organizations`、`codex_cli_simplified_flow`、`originator`），不再经 Go `url.Values.Encode()` 按字典序重排。Go 插件（`internal/account/login_codex.go`）与独立 CLI（`next/codex-cli/src/standalone/auth/pkce.rs`）都有顺序回归单测。
2. **设计边界：有意不照搬的两项机制**（防止以后误当成“漏对齐”补回来）：
   - **不发浏览器 OAuth 的二次 `token-exchange`（`obtain_api_key`）**：官方 `login_server_e2e.rs:230-233` 已把它标为待移除的旧遗留流程；ChatGPT 订阅模式（`AuthMode::Chatgpt`）完全不用换回的 API Key，设备码登录（`device_code_auth.rs:226`）也不发。省略它，慢代理就拖不垮授权码已被消费的登录会话，也不会在绑定了 Platform 组织的账号上签发用不到的孤儿 API Key。
   - **保存账号、定时刷额度、测试连接、`modelcheck` 探测都不旁路唤醒后台客户端进程**：官方 `codex login` 子命令（`cli/src/login.rs:201-212`）凭证落盘后直接退出，不发握手。网关只在真实对话流量经 `RecordDispatchedTurn` 进来时拉起 `OwnerSupervisor`，避免批量导入/编辑账号或周期性探测造成“进程启动 + 15 分钟心跳 + 零对话事件”的异常特征，也让空闲账号在 Redis 里不驻留明文令牌。

## 56. 0.8.5 / 0.8.6：回放推理块 `item_id` 精准核验、错配修复、伪造剥离与 `OnEvents` 游标确认修复（2026-12-22；同步更新 `codex` 插件与 `sub2api-codex-cli` 0.179.0，`hostCompat` 仍为 `>=0.3.21 <0.4.0`；无数据库迁移，可滚动/热升级）

1. **上游校验机制与线上报错根因**：
   - OpenAI 在签发 `reasoning.encrypted_content`（Fernet 密文 `gAAAA...`）时将推理块生成时的原始 `item_id`（`rs_...`）封装在密文内部。多轮回放 `input[]` 时，若请求中的 `reasoning` 对象携带外层 `"id"`，上游会校验 `密文内嵌 item_id == 外层 item.id`，不一致即返回 `400 invalid_encrypted_content`（`Encrypted content item_id did not match the target item id`）；在 `store: false` 模式下若省略外层 `"id"`，上游直接从密文内部还原 `item_id`。
   - 部分下游协议转换中转（丢失原 `rs_` ID 后随机伪造 `rs_<50位hex>`）及第三方 Agent 框架（`cowork-runner`、`deerflow` 等在合并/裁剪单轮多段 `reasoning` 历史时将块 B 的 `id` 与块 A 的 `encrypted_content` 错配）会触发该 `400`，而官方 `codex-rs` 原生多轮会话则会回放匹配的原始 `"id": "rs_..."`（`protocol/src/models.rs:1193`、`core/src/client.rs:1533`）。
2. **两层无损核验与兼容兜底（保持官方客户端原生指纹）**：
   - **OpenAI Flake `rs_` 格式校验（`codexprim.IsValidOpenAIReasoningID`）**：服务端签发的真实 `rs_` ID 固定为 `rs_` + 50 位小写十六进制（偏移第 8 字节恒为版本号 `01`，偏移 9..13 字节为大端秒级 Unix 时间戳）。离线/无缓存态直接剥离一切非真实 Flake 结构的伪造或损坏 `rs_` ID。
   - **复用 `ThreadReasoningCache` 记录 `enc_hash -> 真实 rs_id`（零新增每轮 KV RPC）**：`sub2api-codex-cli`（`stream_decode.rs`）在流式观测每个带有效 `encrypted_content` 的 `reasoning` 输出项时同步回传原始 `item_id`（含后接 `web_search_call` 等无文本/函数锚点项的轻量 `id_binding` 记录，不重复携带密文），`simstate.ThreadReasoningCache` 维护有界 `IDBindings`（最多 128 条）并在 `PrepareTurnState` 既有的单次 `KVGetMany` 预取中一并解析（跨节点 L1 未命中当前请求携带的 `enc_hash` 时按需 `GetFresh` 回读一次 Redis）：
     - **官方原生客户端正常回放**：`enc_hash` 命中缓存且 `id` 一致 → 原样保留 `"id": "rs_..."`，字节特征与官方 `codex-rs` 完全一致；无状态协议转换回填（`BackfillReasoningContext`）的推理块同样自动补回真实 `"id": "rs_..."` 且保证 `"type"` 在前、`"id"` 在后；
     - **同会话错配或伪造 `rs_` ID**：`enc_hash` 命中缓存但外层 `id` 不匹配 → 自动原地修复为该密文对应的真实 `rs_id`；
     - **跨渠道切流 / 隔天冷恢复的未知密文或跨账号故障切换（`ForceSalted`）**：无法由当前线程缓存核实归属（或明确跨账号切换）时剥离外层 `"id"`、保留有效 `encrypted_content`，交由上游从密文内部水合，彻底消除 `400` 报错。
3. **修复 `OnEvents` 漏填 `AckedThroughId` 导致账号变更事件重投死信（0.8.6，修复 0.8.3 起问题）**：
   - `internal/codex/routes.go` 的 `OnEvents` 在消费完 `account.updated` / `account.status_changed` / `account.deleted` 批次后返回批次最大事件 ID（`AckedThroughId`），消除核心事件投递器因 `plugin acknowledged through id 0, not past cursor` 重复退避重投并写入 `plugin_event_deadletters` 的问题。

## 57. 0.8.7：套餐与重置次数统一由一个每账号缓存组件读写，不过期、自动补读、失败不清空（2026-12-22，讨论串 #101；只改 codex 插件，核心、SDK、proto 与数据库迁移不变，不新增宿主权限、不新增上游请求，`hostCompat` 仍为 `>=0.3.21 <0.4.0`，`hostUICompat` 仍为 `^4.0`；无迁移，可滚动/热升级）

### 57.1 问题（0.8.4–0.8.6）

1. **KV 读失败当成“没有数据”**：`loadCachedMany` 读 KV 出错时返回空结果，两个 summary 路由仍答 200；控制台 `summaryCache.ts` 据此删掉已显示的值，套餐变成“未知套餐”、次数徽标消失。
2. **用量查询失败也写套餐**：`ParseAndCacheQuotaResponse` 不看查询成败都写缓存，401 时用旧 `id_token` 里的套餐盖掉更新的值（已复现：`free` 被改回 `pro`）。
3. **到期消失**：套餐 30 天、重置次数 7 天没更新就被 KV 删除。
4. **存量账号从未写过套餐**：缓存从 0.8.4 才有，只在刷新令牌或刷新用量时写；停用的账号很少走到这两步，一直显示“未知套餐”。

### 57.2 组件：`accountCache[T]`（`internal/account/account_cache.go`）

套餐（`subscription`）与重置次数（`reset_count`）各是一个 `accountCache` 实例，在 `NewService` 里建好，两个 namespace 的读写只经它：

- **写**（`Store`）：`KV.Set`，TTL 0（不过期）。只有拿到新值时才调用：刷新令牌成功、用量查询成功、`/reset-credits/list` 成功。写失败只记 warn。
- **删**（`Delete`）：consume 之后（重置次数），以及 57.4 的账号事件。
- **批量读**（`LoadMany`）：一次 `KVGetMany`。KV 读失败把错误返回给调用方，两个 summary 路由答 **503**（`pluginsdk.Unavailable`，消息 `read the cache / 读取缓存失败: …`），控制台照旧保留已显示的值（`summaryCache.ts` 的失败分支本来就保留，只补了测试）。单个值解不开时按“没有”处理并记 warn。
- **自动补读**（只有套餐有，`fill`）：KV 里没有的账号，用 `Host.Account` 读账号已存的凭证，经 `Credentials.Subscription()`（可读的 `id_token` 优先，其次存的 `plan_type`、`subscription_active_until`）得出套餐和到期日，写回 KV 并在这次应答里返回。
  - 不请求上游；不唤醒后台遥测进程（第 55 节）；每个账号多一条核心审计（`Host.Account` 每次都审计），写入后不再读。
  - 一次 `LoadMany` 最多 8 个补读并发（`cacheFillConcurrency`）；同一节点同一账号的并发补读合并为一次（进程内 flight 表），各请求共享结果。
  - 凭证里确实没有套餐信息的账号也写一条 `{"updated_at":…}`（“已查过、无数据”），之后刷新列表不再读凭证、不再写审计；路由只返回 `plan` 或 `active_until` 非空的条目，这类账号仍不出现在应答里（界面显示“未知套餐”）。
  - 单个账号补读失败（读账号出错、账号不存在）只记 warn，不进应答、不写 KV，下次再试；其他账号照常返回。
  - 写回用 `KVCompareAndSwap`（CONTRACTS §166）：期望值是读 KV 时看到的内容（不存在，或解不开的原字节），条件不成立说明期间有人写过（例如刷新令牌写了更新的套餐），就不覆盖，应答改用 KV 里的现值。CAS 调用本身失败时应答仍返回补读到的值，不写 KV，下次再试。
- **重置次数不补读**：次数只有 OpenAI 知道，读凭证得不到。

### 57.3 旧值兼容

- 键和值的格式不变，0.8.4–0.8.6 写的 `subscription`、`reset_count` 值直接可读，不写迁移代码。
- 0.8.7 写的值多一个 `"ttl":0` 字段（`encodeCacheEntry`），用来区分“不过期”的新值和带 TTL 的旧值；两个类型的 JSON 解码忽略它，路由应答里也没有它。
- `LoadMany` 读到没有这个字段的旧值时，顺手用 CAS（期望值为读到的原字节）把同样内容改写成不过期，每个旧键只改写一次；与补读共用同一个并发上限。期间被别人改写或删除的键不动。

### 57.4 失效

复用账号事件处理：事件解码移到 `account.AccountEvents`（插件过滤、`account_id`、`status`、`changed_fields`），`clientsim.HandleEvents`（遥测）与 `Service.HandleAccountEvents`（缓存）共用；`codex.OnEvents` 先调后者再调前者，后者不依赖遥测服务是否启动。

- `account.deleted`：删除两个缓存。
- `account.updated` 且 `changed_fields` 含 `credentials`（管理员保存凭证）：删除两个缓存，套餐随后由下一次列表请求自动补读。
- 核心自己续期令牌发出的 `account.updated` 没有 `changed_fields`，不删除；其他字段的修改（名称、代理等）也不删除。
- 事件是异步投递的：删除与同时进行的写入谁先谁后都只影响一次显示，下一次刷新或补读会写回正确的值。
- 核心 0.3.25 起，`changed_fields` 只在凭证内容真的变了时才含 `credentials`（CONTRACTS §175.5），改名等编辑不影响这两个缓存。在更早的核心上，控制台每次保存都带上（掩码的）凭证，任何一次编辑保存都会删除它们：套餐自动补读，重置次数要等下一次“刷新用量”或打开重置明细才再出现。

### 57.5 用量查询

`ParseAndCacheQuotaResponse` 只在 `ParseQuotaResponse` 成功（结果没有 `error_type`）时写重置次数和套餐；401/403、5xx、传输错误、应答不是 JSON 都不改缓存。

### 57.6 测试

- `internal/account/account_cache_test.go`（修复前全部失败）：KV 读失败时两个 summary 路由 503 且不回退读凭证；用量查询 401 / 500 / 传输错误不改已有套餐；所有写入 TTL 为 0；缺失时补读一次、第二次请求不再读凭证且不发上游请求；无套餐信息的账号只读一次且不出现在应答里；部分账号补读失败不影响其他账号、下次重试；补读期间刷新令牌写入的值不被覆盖；三个并发请求只读一次凭证；解不开的值按缺失补读；旧值（带 TTL）各改写一次成不过期且不读凭证。`TestResetCountIsNeverBackfilled` 确认次数不补读。
- `internal/codex/cache_events_test.go`（修复前失败）：删除账号、保存凭证后两个缓存被删；核心续期事件、改名改代理、其他插件的事件不删。
- `internal/codex/resetcache_test.go`：KV 读失败由 200 改为断言 503。
- 界面 `summaryCache.spec.ts`：请求失败保留已显示的值、首次失败不标记为已回答，成功应答才删除缺席的账号（把失败分支改成删除时两条都失败）。

## 58. 0.8.8：自动使用官方重置卡、自动使用积分（Credits）网关护盾、防自动禁用与订阅「生效中」双令牌核验（2026-12-22，讨论串 #102；仅修改 codex 插件，核心、SDK、proto 与数据库迁移零改动，不新增宿主权限或用户权限、不新增额外上游轮询请求，`hostCompat` 仍为 `>=0.3.21 <0.4.0`；无迁移，可滚动/热升级）

### 58.1 4+4 配置模型与零审计内存策略表

1. **插件全局设置（`persona.Settings`，`plugins.config_enc`）**：
   - `auto_reset_enabled`（`bool`，默认 `false`）：是否默认开启周用量（`7d`）满额自动使用官方重置卡；
   - `auto_reset_threshold_dir`（`"gte" | "lte"`，空串规范化为 `"gte"`）：周重置剩余天数比较方向（`剩余 ≥` 或 `剩余 ≤`）；
   - `auto_reset_days`（`float64`，默认 `3`，范围 `0 <= v <= 7`）：周窗口距重置剩余天数阈值；
   - `auto_credits_enabled`（`bool`，默认 `false`）：5h/7d 免费窗口满 `100%` 时是否默认允许继续放行消耗账号积分（Credits）。
2. **账号级覆盖（`manifest.json` 两个 `accountTypes` 声明 `settingsFields`，存入 `accounts.settings` 明文 JSONB）**：
   - `auto_reset_mode`（`"" | "inherit" | "on" | "off"`）、`auto_reset_threshold_dir`（`"" | "gte" | "lte"`）、`auto_reset_days`（`null` 或 `0 <= v <= 7`）、`auto_credits_mode`（`"" | "inherit" | "on" | "off"`）。
   - 编辑账号仅修改上述设置时核心 `secretChanged = false`，不清空已有的 `5h`/`7d` 配额快照或 `subscription`/`reset_count` KV 缓存。
3. **零审计内存同步（`internal/account/auto_routes.go`）**：
   - 插件在 `Init` 启动及收到 `account.updated`（`changed_fields` 为空或含 `settings`）时通过分页 `Host.ListAccounts(..., IncludeInactive: true)` 刷新内存策略字典（**严禁调 `Host.Account` 解密凭证，零 `audit_logs` 写入**），并在 `BuildUpstream`、`ParseQuotaResponse`、`ClassifyError` 热路径顺手 `UpsertAccountSettingsJSON` 实时同步；`ResolvePolicy(accountID)` 0ms 无 I/O 合并生效策略。

### 58.2 只读自动化管理路由（权限 `codex:view`）

- `GET /automation/defaults`（`scope: admin`，权限 `codex:view`，无 `accounts` 约束、`GET` 不写 `audit_logs`）：返回全局生效默认 `{auto_reset_enabled, auto_reset_threshold_dir, auto_reset_days, auto_credits_enabled}`，供新建/编辑账号弹窗展示“跟随插件全局设置”的当前值。
- `POST /automation/summary`（`scope: admin`，权限 `codex:view`，`accounts: {action: "read", from: ["body:account_ids"]}`）：请求体 `{account_ids, include_history}`，一次批量读取账号合并后的生效策略 `policy`、被动缓存的积分快照 `credits`（KV `credits`）、最近一条操作 `last_event` 及可选的最近 10 条历史记录 `history`（KV `auto_history`，最新在前）。

### 58.3 自动使用官方重置卡与两级跨节点防重

- **触发条件**：仅当生效 `effective_auto_reset == true` 且 **`7d` 周窗口 `utilization >= 100`、`resets_at > now`** 并满足 `gte`/`lte` 剩余天数阈值时触发（仅 `5h` 满而 `7d < 100%` 绝不消耗整包重置卡）。支持从 `sub2api-codex-cli` HTTP 200 / WS `codex.rate_limits` 被动观测、`wham/usage` 查询、`CheckModelAvailability` 与 429 `ClassifyError` 触发。
- **两级跨节点防重（`internal/account/auto_reset.go`）**：
  1. KV `auto_reset/<account_id>` `KVCompareAndSwap` 抢占 95s `inflight` 租约（带 `attempt_id` 与 CAS 超时回读校验防假阴性）：同周期 `|cycle_reset_at - reset_7d_unix| <= 240s`（两次观测各自最多偏离周锚点 ±120s，`autoResetCycleJitterSec`）内，`no_credit` / `nothing_to_reset` 直接跳过；`done` 在 `<= 120s` 防重窗内或尚未实测到 `7d < 100%`（`!quota_recovered`）时跳过，一旦实测配额回落（`quota_recovered = true`）且已过 `120s` 防抖窗，同周再次把 `7d` 打满 `100%` 时允许生成新 `redeem_request_id` 自动核销第 2 张重置卡；`failed` 在 30s 退避后允许 `CheckModelAvailability` 与 `MaybeTriggerAutoReset` 对称自动重试 1 次（`fail_count >= 2` 终止）；崩溃租约过期接管时**复用原 `redeem_request_id`** 保证上游 `/wham/rate-limit-reset-credits/consume` 幂等不双扣；
  2. `Host.Locks("codex-reset:<account_id>", 90s)` 与管理员手动点击「使用官方重置」严格互斥。
- **结果联动**：
  - `reset` / `already_redeemed`（手动与自动共享后置清理 `onResetConsumed`）：删除 `reset_count` 缓存并清理内存 `observedWindows` → 刷新 `wham/usage` 并 `LiftUsageLimit()` → 回调 `RotateSessionSlots` 轮换该账号 `simstate` 会话槽位（规避官方 `openai/codex#68592` 旧会话粘滞扣积分问题，同时完整保留 Cookie 罐与后台遥测心跳；手动重置额外清理旧 `auto_reset/<id>` 记录） → 自动重置标记 `done` 并写入 `auto_history` `reset_ok`；
  - `no_credit`：立即将 `reset_count` 置 `0`、标记本周期 `no_credit` 并记 `reset_no_credit`；`nothing_to_reset` 刷新用量标 `nothing_to_reset` 记 `reset_nothing`；上游异常标 `failed`（递增 `fail_count`）记 `reset_failed`。

### 58.4 积分（Credits）网关预检护盾与双重防自动禁用

1. **`CheckModelAvailability` 准入护盾（`manifest.json` 开启 `"modelAvailability": true`）**：
   - 账号处于 `auto_reset` `inflight` 租约内：多候选选号返回 `UNAVAILABLE (reason: "auto_reset_inflight", retry_at_unix: now+5)` 让核心无损分流至同组其他号（`AccountAction: "none"` 且保留粘性会话）；单候选（如 `wsSession.reuse`）最多等待 `<= 500ms`，完成后在 `<= 15s` 短过渡窗内仅绕过重置前采集的陈旧满额核心快照放行 `AVAILABLE`（重置后新刷新的快照与新观测到的 `5h`/`7d` 满额仍严格执行积分护盾）；
   - `5h` 或 `7d` 任一窗口满 `100%` 且无法自动重置时：若 `effective_auto_credits == false`（默认保护积分），返回 `UNAVAILABLE (reason: "credits_disabled", retry_at_unix: maxFullResetUnix)` 在选号阶段跳过避免静默扣积分，并按周期去重记录 `credits_shielded`；若 `effective_auto_credits == true`，返回 `AVAILABLE` 放行使用积分并去重记录 `credits_active`。
2. **`ClassifyError` 双重防自动禁用（`internal/account/classify.go`、`classify_terminal.go`、`quota.go`）**：
   - **积分消耗期防误封**：当 `effective_auto_credits == true` 且响应头 `x-codex-credits-*`（支持 `"true"`/`"1"`、`"false"`/`"0"` 及正数 `balance`，或未带否定头时的缓存 Credits 快照）表明仍有可用积分时，非终止码的瞬时并发/RPM HTTP 429 跳过 `UsedUpUntil` 满额响应头兜底，不下发 `ACTION_DISABLE`；真耗尽命中 `spend_limit_reached` / `credit_balance_exhausted` / `insufficient_quota` 时，若响应头报告满额免费窗口恢复时刻早于 24h 默认值或月度账单重置时刻，解禁时间对齐至最早免费额度恢复时刻，且 `LiftUsageLimit()` 的 `ClearReasonPrefix` 统一为 `"Codex "`（覆盖 usage / spend / quota 三类自动限额，绝不误清管理员停用或 401/403 停用）。
   - **自动重置期防误封**：429 `UsageLimitReason` 仅在成功启动/正处于有效 `inflight` 租约内，或刚完成重置 `<= 15s` 宽限窗内的在途迟到 429 时，返回 `ACTION_FAILOVER` + `15s` 短冷却 + **`AutomaticState = nil`**，数据库状态全程保持 `active`（不丢粘性绑定、不杀后台遥测、不断在用原生 WebSocket）；若处于 `nothing_to_reset`、`no_credit`、`failed` 或已过 `15s` 宽限窗仍持续 429，则正常回退 `ACTION_DISABLE`。

### 58.5 修复在用付费账号一直显示琥珀色「待核验」

- `ParseJWTIdentity(idToken, accessToken)` 同时读取 `id_token` 与 `access_token` 的 `https://api.openai.com/auth.chatgpt_subscription_active_until`（均合法时取**较新时间戳**，FedRAMP 仍严格只读 `id_token`），并提取令牌 `iat`（缺失时按 `exp - 10d` 保守下界推算）为 `IssuedAt`；`ParseRefreshResponse` 在无新 `id_token` 但新 `access_token` 携带更新 `active_until` 时同步写回凭证补丁。
- `Subscription` 新增 `verified_at`（Unix 秒），在四个既有零额外请求时机自动维护：① 存量凭证首次 `fill` 补读取 JWT `IssuedAt`（双掩码时取 `expires_at - 10d`）；② 令牌刷新成功取 `max(IssuedAt, now)`；③ `wham/usage` 2xx 成功合并最新 `plan_type` 与 `now`；④ 后台 `bgtelemetry` `wham/accounts/check` 2xx 成功回调 `RecordVerifiedPlan` 更新实时 `plan`（保留 `active_until`）与 `now`。前端据此在 `verified_at >= active_until` 时展示低调常规「生效中」而非琥珀色警告「待核验」。

## 59. 0.8.9：`kvstore` 64 分片键锁与预取直通 CAS、热态鉴权摘要与值班唤醒收敛、`auto_reset` L1 正/负缓存与广播失效（2026-12-24；仅优化插件热路径并发与 KV 往返，线级报文、伪装头序、宿主权限与 `hostCompat: ">=0.3.21 <0.4.0"` 均不变，无迁移，可热升级）

1. **`kvstore` 64 分片按键互斥锁与预取直通 `CASUpdateJSON`（`internal/kvstore`、`internal/simstate`）**：
   - 将 `kvstore.Store` 串行化全账号/全会话后端写入的单把 `ioMu` 替换为按 64 位 FNV-1a 哈希取模的 `[64]sync.Mutex`（多键写入/删除按 `uint64` 分片位掩码严格升序 `0..63` 加锁，每次加锁只有返回的解锁闭包 1 次堆分配、严格保持 `keyLocks -> mu` 锁层级）；
   - `CASOptions[T]` 新增 `InitialKnown` / `InitialRaw`（及 `ClaimOrUpdateRawCASWithInitial`），`resolveAccountPools`、`prepareThreadMeta`、`ClearPoolSlotInFlight`、`claimThreadOwner` 与 `ingestTurnDone` 直接传入已由 `batchPrefetchTurnKeys` 或单次后端读取拿到的字节，省去 CAS 前冗余的 `KV.Get`（若尝试 0 未修改则不刷新 L1 `cachedAtMs` 软重验年龄；若对端并发修改触发 CAS 不匹配则自动按返回的权威 `Current` 重试）；冷读刚从后端拉取过 `thr:rs` 时不再在 `BackfillReasoningContext` 中重复 `GetFresh`。
2. **修复热态请求每轮重写 `cli:auth` 与唤醒值班协程读 `cli:state`（`internal/bgtelemetry`）**：
   - 热态请求（`needStateCAS == false` 且 `curTokHash == cliState.LastTokenHash`）将 `cliState.TokenGeneration` 同步至 `effAuth.TokenGeneration`，消除因代次为 `0` 与内存 `memo` 摘要失配而在 100% 热请求上重复执行 `SaveClientAuth`（`KV.Get` + `KVCompareAndSwap` + 广播）的缺陷；OAuth 令牌发生轮换时仍 100% 立即同步；
   - `OwnerSupervisor.WakeOrUpdate` 在值班协程已持锁且完成冷启动（`holdingOwner && bootDispatched`）、未跨分钟边界、无待刷写 `PendingFlushPersona` 且未过常驻期时跳过重复唤醒，消除每笔前台请求触发后台 `GetFresh("cli:state:<acct>")` 的额外往返。
3. **`auto_reset` 有界 L1 正/负缓存与跨节点广播失效（`internal/account/auto_reset_cache.go`、`internal/codex/routes.go`）**：
   - 为 `auto_reset/<id>` 增加上限 16,384 条、带单调 `resetSeq` + `resetEpoch` 栅栏的内存 L1 缓存，同时缓存有记录（正缓存）与确认无记录（负缓存），常规 TTL 3 秒（无本机 flight 的远端 `inflight` 条目 250 ms），使稳态 `CheckModelAvailability` 批次从每次 `KVGetMany` 降至 **0 次 KV 调用**；单候选 `waitSingleCandidateInflight` 轮询继续直读 KV（50 ms 粒度）；
   - 所有 `auto_reset` 状态写入/释放/删除广播主题 `"codex.auto_reset.v1"`，对端节点 `OnBroadcast` 立即作废对应账号 L1 条目（清空旧记录并在满容量淘汰时以 `resetEpoch` + `seq` 阻止在途旧 `KVGetMany` 回写）。

### 59.1 0.8.10：接管后的唤醒节流与广播丢失时的重置判断（2026-12-24，讨论串 #108；未发布，无迁移，`hostCompat` 与宿主权限不变）

1. **值班唤醒节流在重启或接管后也生效，且同节点冷启动在途标志在握手结束时复位**：0.8.9 的节流只看本进程是否派发过冷启动（`bootDispatched`）。插件升级、节点重启或换节点接管时，账号的冷启动早已由前一个值班节点做完，本进程不会再派发，于是每个请求仍唤醒一次并读 `cli:state`；反过来在本节点已完成首次冷启动后，`bootDispatched` 之前一直保持为 `true`，若 8 小时常驻期到期或 `accounts/check` 退避到期时由请求线程先推进了 `ProcessResidentUntilMs`，同节点重跑冷启动反而会被挡住。现在“是否还有冷启动步骤没做”统一由 `ClientState.needsColdBoot` 判断（值班协程派发与 `WakeOrUpdate` 唤醒共用），而 `bootDispatched` 只标记当前正在队列/执行中的冷启动并在结束或丢弃时复位：已完成冷启动时 `needsColdBoot` 为假（稳态 0 次唤醒、0 次 `cli:state` 读取），同节点或接管节点后续常驻期过期、`accounts/check` 到期、模型 / 设置 / 托管配置没取过、有待刷写的旧身份、值班协程手里没有令牌、跨分钟这些情况都照旧立即唤醒并重跑；令牌轮换在节流判断之前就写进值班协程，不依赖唤醒。
2. **没抢到重置时按刚读到的记录重新判断**：对端刚完成重置、本节点没收到广播且“无记录”缓存还没过期时，抢占会从 KV 读到 `done`。0.8.9 不用这条记录，仍按重置前的满额快照回答 `credits_disabled`、`retry_at` 指向周重置时间，误拒一次请求。现在 `CheckModelAvailability` 用这条记录重算一次窗口，命中第 58.4 节的 `<= 15s` 过渡窗就放行。不增加 KV 往返（稳态仍为 0 次，抢占仍只有它自己的那次直读）；KV 读失败时没有记录可用，维持原来的 `credits_disabled`，不抢占也不用卡；第 58.4 节的防误停用规则不变。

**重置状态的陈旧上限（0.8.9 起）**：

- 正常情况下对端写入后靠广播立即失效。广播丢失时，本节点最多晚 **3 秒**看到别的节点的 `auto_reset` 状态（对端 `inflight` 条目为 250 ms）。这段时间里可能把请求发给正在重置的账号，收到的 429 由 `ClassifyError` 直读 KV 判定，只换号、不停用。抢占一律直读 KV 加 CAS，不看缓存，所以陈旧缓存不会造成重复用卡。
- **与 0.8.8 混跑**（滚动升级期间）：0.8.8 不发 `"codex.auto_reset.v1"` 广播，收到时也会忽略；它自己每次直读 KV，不受影响。0.8.9 及以上节点看 0.8.8 节点的重置状态，等同于广播一直丢失，按上面的 3 秒上限处理。全部升级后恢复为广播即时失效。

**回退**：没有迁移，`auto_reset`、`cli:state`、`cli:auth` 等 KV 记录格式与 0.8.8、0.8.9 相同，可以直接退回其中任一版本，不需要清理 KV。退回后第 1、2 点的问题会重新出现（0.8.8 没有第 2 点的问题，但每次可用性检查都读一次 KV）。

## 60. 0.8.11：单客户端特征全链路收敛与请求体清洗（2026-12-25，讨论串 #112；server + ec2pool 上线，无迁移，hostCompat 与宿主权限不变）

围绕“每个上游 Codex 账号在传输层、身份层、请求体线级字段、会话槽池与后台遥测上严格呈现单一、自洽、无跨号/跨协议染色的官方 Linux Codex CLI 客户端”目标，完成全链路收敛（`manifest.json` 升至 `0.8.11`，`hostCompat` 仍为 `>=0.3.21 <0.4.0`，`hostUICompat` 仍为 `"^4.0"`，随包 `sub2api-codex-cli` 模拟版本保持 `0.179.0`）。

### 60.1 传输层（`next/codex-cli`）：同 Turn 连接复用与 `<context_note>` 续接锚点

1. **`POST /backend-api/codex/responses` 同 Turn HTTP 连接复用（`src/http_client/mod.rs`）**：
   - `accounts/check`、`models`、`analytics-events`、OAuth 鉴权与 `spec.ephemeral == true` 的一次性请求继续走独立短连接 `reqwest::Client`；
   - 对非 `ephemeral` 且出站头携带非空 `turn_id` 的 `POST /backend-api/codex/responses` 请求，启用 `mini_moka::sync::Cache<(PoolKey, String), reqwest::Client>`（`max_capacity(512)`，`time_to_idle(60s)`），使同一用户轮次（`turn_id`）的多步工具调用续接复用同一条底层 TCP/TLS 连接，不同 `turn_id` 或不同账号/代理（`PoolKey`）严格物理隔离，缺省或空 `turn_id` 自动回退短连接；代理协议严格保持用户配置的 `socks5://` / `socks5h://` 原样不自动改写。
2. **`<context_note>` 合成块续接锚点（`src/turn_anchor.rs`）**：`SYNTHETIC_DELIMITED_PAIRS` 新增 `("<context_note>", "</context_note>")`，确保 `<system-reminder>` 等被替换为 `<context_note>` 后，独立 CLI 与桥接锚点提取仍将尾随提示块识别为同一轮工具续接而非新用户轮次。

### 60.2 身份层：前后端 `linux_only` 强校验、存量老号纵向保护与新号确定性 Linux 预设

1. **前后端统一锁死 `linux_only`（`internal/persona`、`internal/account`、`ui/native`）**：
   - 随包 `sub2api-codex-cli` 在 Linux 节点固定输出 Linux 原生静态 OpenSSL TLS 1.3 指纹；为消除“Linux TLS 指纹 + macOS/Windows User-Agent”矛盾，`ValidateCredentials`、`ParseAndValidateSettings` 及四个登录路由（`/auth/device/{start,poll}`、`/auth/codex/{start,exchange}`）对任何非空非 Linux `user_agent` 统一返回 `field: "user_agent", code: "linux_only"`；
   - 原生前端 `ui/native/src/presets/` 移除 `MacOS · *`、`Windows · *` 与 `Linux · Desktop` 预设，仅保留 `Linux · CLI`（30 组发行版 × 终端预设）；若读取到历史遗留的非 Linux UA，界面将其标记为不支持并拦截保存，提示切换为 Linux 预设。
2. **存量空 UA 老账号纵向不跳变 vs 新授权账号确定性多样化**：
   - 数据库中 `user_agent` 为空的存量老账号在 `ValidateCredentials`、`ParseRefreshResponse`、控制台编辑页“重新授权（Re-authorize）”以及运行时 `ResolveAgent` 中**绝不自动回填改写 `user_agent`**，继续解析为 `DefaultUserAgent`（`Ubuntu 24.4.0; x86_64; xterm-256color`），保证在用老号指纹零纵向跳变；`0.8.0`–`0.8.10` 期间曾保存过 macOS/Windows 预设的账号请在控制台切换为 Linux 预设；
   - 通过设备码（`HandleDevicePoll`）或 PKCE 浏览器登录（`HandleCodexExchange`）**新建授权换码**且表单未显式指定 `user_agent` 时，按账号 `installation_id` 经 `DeterministicLinuxUserAgent(installationID)`（HMAC-SHA256）从 6 种官方常见 Linux 发行版（Ubuntu 24.4.0 / 22.4.0、Debian 12.0.0 / 13.0.0、Fedora 41.0.0、Arch Linux Unknown）× 5 种常见终端（`xterm-256color`、`tmux-256color`、`Alacritty`、`kitty`、`WezTerm/20240203-110809-5046fc22`）共 **30 组官方 Linux `codex-tui` 预设**中确定性绑定一组写入凭证（若在控制台显式选择“全局”模式，则保存空 `user_agent` 继承插件全局设置）。

### 60.3 请求体 7 项共享/异构特征清洗与替换（`internal/wiredisguise`）

1. **常规根轮次 `x-codex-turn-metadata` 对齐账号 Persona（`turn_metadata.go`）**：保留 `thread_title` 辅助请求原语义；其余常规根轮次按账号生效 `Originator` 强制校准 `thread_source="user"`、`turn_trigger`（`codex-tui` → `"user"`，`codex_cli_rs`/`codex_exec` → `"exec"`，其余删除）、`workspace_kind`（仅 `codex-tui` → `"projectless"`，其余删除）、`sandbox`（与账号 Linux UA 对齐为 `"seccomp"`）与 `sandbox_mode`（`sandbox=="none"` 时 `"danger-full-access"`，否则 `"workspace-write"`）、`auto_review_enabled=false`、`node_repl_disabled=false`、`node_repl_auto_review_required=ModelProfileFor(model).NodeReplAutoReviewRequired`，并删除 `history_ingest_requested`。
2. **`tool_namespaces_info` 实时合成防私有 MCP 泄露（`tool_namespaces.go`）**：一律丢弃入站携带的 `tool_namespaces_info`；当 `responsesLite == true` 时由最终出站 `additional_tools` 实时合成，且**仅写入请求体 `client_metadata["x-codex-turn-metadata"]`、出站 HTTP 头省略**（`tool_search` 映射为 `tool_search.functions.tool_search_tool`，`web_search` 省略，无模型可见函数时整键省略；仅官方 `"codex_tui"` / `"codex_apps"` 命名空间保留 `{"kind":"mcp","server_name":...}`，租户私有 `mcp__*` 等其余函数一律归入 `{"kind":"harness"}`，同时保持 `additional_tools` 中的函数定义与调用功能 100% 不变）。
3. **无条件剥离地理位置与内测染色顶层字段（`body_fields.go`）**：出站请求体无条件删除 `request_country`（含 `null`）与 `access_programs`，避免与账号代理出口 IP 或订阅权限冲突。
4. **`<environment_context>` 宿主敏感子标签清洗与 UTC 时间归一化（`env_context_scrub.go`）**：仅在 `user` 文本含 `<environment_context>` 时剥离泄露下游客户端非 Linux/非默认特征的 `<shell_version>`（含自闭合）与重复 `<current_date_utc>`，并将已有的 `<timezone>` 与 `<current_date>` 统一归一化为 `UTC` 与请求时刻对应的 UTC `YYYY-MM-DD` 日期（既消除多租户宿主机横向时区漂移，又对齐官方 `defaults.toml` `include_environment_context_time = true`），完整保留 `<cwd>`、`<shell>`、`<filesystem>`、`<network>`、`<subagents>`。
5. **指令溯源精确分类与常规消息 `msg_` 前缀（`item_fragments.go`、`item_id.go`、`item_passthrough.go`）**：
   - 顶层 `instructions` 迁入 `developer` 消息时，仅以官方基座前缀（`"You are Codex"` 词边界或 `"You are a coding agent running in the Codex"`）开头才标为 `model.base_instructions` + `provenance: {"type":"harness","hook":false}`；其余第三方或用户自定义指令一律标为 `generic.developer_instructions` + `provenance: {"type":"developer_instructions","from_additional_requirements":false}`；
   - 删除将 `<system-reminder>` / `<context_note>` 用户消息错标为 `environments.environment_context` 的旧分支（统一标为 `user.text` + `{"type":"user"}`），且跨号 `ForceSalted` 时对 `user`/`developer`/`system` 历史消息重算覆写 `content_item_kinds` 与 `content_item_metadata`；
   - 合成或重映射常规 `user` 消息 ID 的前缀由旧版误用的语音前缀 `"msg_input_"` 修正为官方常规会话前缀 `"msg_"`（`msg_<uuidv7>`，长 40），同时兼容 `x-claude-code-parent-agent-id` 子代理父会话头关联与剥离。
6. **跨号/未知孤儿 `reasoning.encrypted_content` 安全过滤（`item_replay.go`、`internal/simstate/reasoning_ids.go`）**：在 `ReasoningCacheChecked == true`（或无缓存时的 `ForceSalted == true`）下，对照**当前账号自身** `thr:rs:<account_id>:<logical_thread_id>` 已观测条目与 ID 绑定表校验每条 `reasoning` 回放项：同账号已观测或由 `BackfillReasoningContext` 自动回填的密文原样保留（有 50 位 Flake `rs_*` 绑定时自动修复外层 `id`，无 Flake `id` 时仅剥离外层 `id` 保留密文）；未命中当前账号缓存的跨号/外源孤儿密文置 `encrypted_content: null`，若同时无有效 `summary` 与 `content` 则整条安全过滤删除，杜绝跨号发送他号密文触发上游解密告警。
7. **第三方 CLI 计费头剥离、标签中性化与品牌句替换（`text_scrub.go`）**：
   - 在 `InspectInbound`（锚点提取前）与 `ShapeRequest` 双路径对顶层 `instructions` 及 `developer`/`system` 消息剥离 `x-anthropic-billing-header:...` 行（剥离后为空的 `developer`/`system` 条目或文本分片自动移除，使每轮变化的 `cch=` 绝不破坏会话锚点）；
   - 将 `instructions` 与消息文本中成对的 `<system-reminder>…</system-reminder>`、`<local-command-caveat>…</local-command-caveat>` 替换为中性 `<context_note>…</context_note>`，并将固定品牌首句 `"You are Claude Code, Anthropic's official CLI for Claude."` 替换为 `"You are an interactive CLI coding agent."`；工作区真实文件名（`CLAUDE.md`、`.claude/*`）、代码片段与用户指令 100% 原样保留。

### 60.4 会话池与遥测层（`internal/simstate`、`internal/bgtelemetry`）

1. **严守 4 根会话槽上限，彻底移除非子代理假 `collab_spawn`（`simstate/pool_sessions.go`、`pool_turns.go`）**：
   - 非子代理请求（`!p.IsSubagent`）无论 `SessionSlots`（默认 4 槽）还是 `RootTurnSlots`（默认 5 槽/10m）满载溢出，均不再伪造 `x-openai-subagent: "collab_spawn"` 或 `x-codex-parent-thread-id`：会话槽满载未命中路由时直接通过 `pickEvictableSessionSlot` 复用根槽，轮次槽满载时优先同槽借用 `RootTurnSlot`（跨槽借配额同样保持根会话身份）；真实子代理请求（`p.IsSubagent == true`）照常保留完整 `collab_spawn` 血缘；
   - 根槽换绑新 `logical_thread_id` 时：未完成首轮（`!FirstTurnClaimed`）不递增 `MaxWindowNumber`；已完成首轮则递增 `MaxWindowNumber++` 并按入站 `HistoryInit`（缺省为 `"new"`，不再硬写 `"cleared"`）设置 `history_initialization`。
2. **外源动态工具与私有 MCP 中间步遥测折叠（`bgtelemetry/turn_aggregate.go`）**：`PendingTurnStats` 新增 `LastStepHadReportableWork`；首步置 `sampling_request_count = 1`，后续工具续接步仅当当前步为 `compaction` 或上一步含官方可上报动作（官方内置工具、`codex_apps`/`codex_tui` 第一方 MCP、`web_search`、`image_generation`、`compaction`）时才递增 `sampling_request_count` 与 `tool_blocking_ms`，同时每步照常累加完整 Token `usage`、`sampling_ms` 与 `first_ttft_ms`，消除“`dynamic_tool_call_count == 0` 却上报 `sampling_request_count == 10`”的统计矛盾。
3. **5 分钟窗口 `codex.transport.fallback_to_http`、`/wham/config/bundle` UA 统一、`accounts/check` 周期复查与 `PreferBorrow` 闭环**：
   - 对照官方 `codex-rs 0.179.0`（`core/src/client.rs:3145-3153`）新增 `codex.transport.fallback_to_http` OTLP 计数器（5 个标准会话标签 + 官方必选三标签 `from_wire_api="responses_websocket"`、`reason`、`http_status_code`），仅在真实观测到 WebSocket 握手非 101 失败（如 `426 Upgrade Required`）或流异常中断回退 HTTP 时按账号 5 分钟节流窗口记录 1 次（纯 HTTP 请求不凭空打点）；
   - `/wham/config/bundle` 冷启动（`"startup"`）与 15 分钟刷新（`"refresh"`）统一发送官方 `BackendClient` User-Agent；
   - `/wham/accounts/check` 成功后将 `AccountsCheckDueMs` 设为 `nowMs + jitter(30m..60m)` 周期复查（取代旧版 `1<<60` 永久哨兵）；
   - `PreferBorrow` 辅助请求（非 `memory_consolidation`，如标题生成）在 `TelemetryEnabled` 且正常完成时闭环上报单轮 `codex_turn_event`，同时不发 `codex_thread_initialized`、不触碰主会话 `thr:meta`。

### 60.5 探针与账号测试无痕化（`internal/simstate`、`internal/clientsim`）

1. **废除静态 `DeterministicProbeIDs`，改为单调实时 UUIDv7 + 只读借槽 + 遥测闭环**：
   - 删除按固定哈希生成静态 `thread_id`/`turn_id` 的 `DeterministicProbeIDs`；`IsProbe`（如 `modelcheck` `ProbeAccountModel`）改为走 `resolveReadOnlyProbeLineage`：只读窥探当前账号 `cli:pool`（绝不写入或挤占会话槽），若账号已有活跃会话/根轮次槽位则只读借用其 `thread-id` 与 `root_turn_id` 并按 `probeTurnClock` 派生严格递增的实时 UUIDv7 `turn_id`（冷账号则直接生成单调实时 UUIDv7），同时 `analytics_enabled` 跟随 `EffectiveTelemetryEnabled()` 并闭环上报遥测；
   - 裸单句 `IsProbe` 请求与 `SimulateTest`（`BuildTestRequest`）均自动前置注入与账号生效身份自洽的最小 `<environment_context>` 用户消息（Linux 默认为 `<cwd>/home/user</cwd>` + `<shell>bash</shell>`，`input` 为 2 条 `user` 消息）；未入库临时测试（`AccountID <= 0`）仅发单次请求、不写入任何 `cli:*` KV 键、不拉起后台值班协程。

### 60.6 兼容与回退

- 无数据库迁移，不新增宿主权限或用户权限，`hostCompat`（`>=0.3.21 <0.4.0`）与 `hostUICompat`（`"^4.0"`）不变，可随核心 `rolling-v1` 零中断滚动升级。
- `thr:meta`、`thr:rs`、`cli:pool`、`cli:state` 等 KV 结构对 `0.8.10` / `0.8.9` 向后兼容（新增 JSON `omitempty` 布尔字段 `last_step_reportable` 旧版本解码自动忽略）；如需单退插件，可直接 `POST /api/v1/plugins/codex/upgrade {"version":"0.8.10"}` 回退，无需清理 KV 或恢复数据库备份。

## 61. 0.8.12：加密内容整流（2026-12-25，讨论串 #115；未发布，无迁移，hostCompat 与宿主权限不变）

会话换到另一个 ChatGPT 账号后，新账号解不开历史里由旧账号加密的内容，上游返回 400（`The encrypted content for item … could not be verified`）。第 60.3 节第 6 条只清洗 `reasoning` 的密文，`agent_message` 等条目 `content[]` 里的密文仍会原样发出。0.8.12 起，随包 `sub2api-codex-cli` 遇到这个 400 时去掉解不开的密文，用同一账号重发。对平台来说仍是一次请求、一个账号、一条用量记录，不触发平台的重试或换号。

### 61.1 设置

- `encrypted_rectify_enabled`（布尔，默认 `true`），控制台名称“加密内容整流”，与“客户端遥测”同级。旧设置没有这个键时按打开处理；显式 `false` 保持关闭；非布尔值保存时报 `type` 错误。
- 保存后对新请求生效，不用重启。
- 关闭后不重发，也不提前去除，400 原样返回。`reasoning` 的现有清洗不受这个开关影响。

### 61.2 插件与传输桥的约定

- 内部头 `x-sub2api-codex-rectify-encrypted: 1`（`wiredisguise.RectifyEncryptedHeader`）。值是 `1` 才启用，没有或为其他值都按关闭处理。
- 只有三个条件都满足时插件才加这个头：开关打开、传输桥可用、请求是 HTTP Responses。WebSocket 握手和没有桥时都不加，所以它不会直达上游。
- 头只由插件生成，客户端传入的同名头无效。传输桥在出站前移除它。

### 61.3 处理流程（`next/codex-cli/src/encrypted_rectify/`）

1. 账号有效（`account_id > 0`）且本节点有该账号的失效密文记录时，发送前先去掉命中的密文；若预剥离会让 `input` 变空则不剥离、仍发原请求体。没有该账号记录时不解析请求体；请求体已带 `Content-Encoding` 或不是合法顶层 JSON 对象（或含重复 `input` 键）时不整流。
2. 响应不是 400 时立刻按原流程流式返回，不缓冲。是 400 时有界读取错误体（超限不截断，把已读部分与剩余流拼接原样返回；`gzip`/`zstd` 解压副本同样限制输出大小）：错误码为 `invalid_encrypted_content`，或错误信息同时包含 `encrypted content`（或 `encrypted function output content`）与“无法验证、解密、解码、`hydration failed`”之一才算命中；其他 400 原样返回。
3. 第一次重发：错误点名的条目 id 能在请求里找到且该条确有非空密文可去时，只去掉那一条的密文；找不到或该条没有可去密文时，直接转为去掉全部密文。
4. 第二次重发：点名剥离重发后仍是同类 400，就去掉剩余全部密文。
5. **最多重发 2 次**。重发得到非 400 响应（如 2xx、429、5xx）时直接返回该响应，且仅在重发返回 2xx 时写入失效密文记录；没有可去掉的非空密文、去掉后 `input` 为空、或重发时传输失败，都返回手里最近一次的 400。中间的 400 不进 `wire_tap` 观测，只有最终响应照常上报。

### 61.4 去除规则

| 内容 | 处理 |
|---|---|
| `reasoning` | 去掉顶层非空 `encrypted_content`（置为 `null`）并删 `id`，缺 `summary` 数组时补 `[]`（与 `wiredisguise/item_replay.go` 对不可信密文结果一致）；没有明文摘要和内容时删除整条 |
| `agent_message` | 删顶层 `encrypted_content` 及 `content[]` 里的密文片段，保留明文；除密文外没有剩余内容时删除整条 |
| 工具输出 | 删顶层 `encrypted_content` 及 `output[]`、`content_items[]` 里的密文片段；整条保留，变空时 `output` 置为空字符串 |
| `function_call` | 删顶层 `encrypted_content`；`encrypted_function_args` 列出的非空字符串参数清空并将该列表置为 `[]`，保留 `call_id`、名称和其他参数（`arguments` 无法解析为 JSON 对象时保留 `arguments` 与 `encrypted_function_args` 不改，顶层 `encrypted_content` 仍删） |
| `compaction`、`compaction_summary`、`context_compaction` | 带非空顶层 `encrypted_content` 时删除整条 |
| 其他类型 | 只删非空顶层 `encrypted_content` |

空字符串密文或 `encrypted_function_args` 列出的参数都不是非空字符串时一律视为没有密文，不改动、不重发。不加占位说明；没有涉及的条目与字节逐字节不变。

### 61.5 失效密文记录

- 重发成功（2xx）后，按账号记下去掉的全部密文摘要（走到“去掉全部”时连带删除的密文摘要也会一并记下 1 小时），之后的请求提前去掉。只存摘要，不存也不打印正文或密文。按账号隔离，会话回到原账号时原密文不会被误删。
- 1 小时过期；最多 256 个账号，每个账号最多 2048 条。超过每账号 2048 条上限时，旧摘要会被挤出，后续每轮若仍携带它可能多一次重发。
- **只在本节点内存里**，不跨节点同步。换节点或重启后，最多多一次“失败再重发”，不影响正确性。

### 61.6 限制与代价

- **仅 HTTP**：WebSocket 不处理；HTTP 200 之后在流里才报出的同类错误也不处理。
- **去掉的内容无法恢复**：没有旧账号的密钥，正文找不回来；压缩记录被删时，模型可能忘记部分早期内容。
- 走到“去掉全部”时无法判断哪几段仍有效，可能连带删掉少量有效密文，且重发成功后这些密文摘要也会在本节点被记住 1 小时。
- 触发整流的请求会多等 1 至 2 次上游往返。
- 中间的 400 不进观测，最终响应照常上报，整流成功的请求在使用记录里是一次普通的 200。每次整流由传输桥向 stderr 记一行日志（仅含账号 id、阶段 `remembered`/`targeted`/`full` 和去掉的条数，不含正文、密文或条目 id）；线上宿主按 Debug 级别转发桥日志，默认看不到。

### 61.7 兼容与回退

- 没有数据库迁移，不新增宿主权限或用户权限，`hostCompat`（`>=0.3.21 <0.4.0`）与 `hostUICompat`（`"^4.0"`）不变。
- 需要停用时关闭开关即可，不用回退版本。
- 退回 0.8.11 或更早之前，如果保存过插件设置，要先从设置里去掉 `encrypted_rectify_enabled`：旧版本不认识这个键，会拒绝整份设置（`unknown`）。

## 62. 0.8.13：默认身份切换为 `MacOS · Desktop`、恢复多平台官方预设与传输桥下游穿透头清洗（2026-12-26；未发布，无迁移，hostCompat 与宿主权限不变）

### 62.1 下游反代 IP、语言与分布式追踪头剥离（`next/codex-cli/src/header_order.rs`）

- 随包传输桥 `BLOCKED_TRACE_AND_CORRELATION_HEADERS` 新增拦截 12 个下游穿透头（HTTP 桥接与 WebSocket Upgrade 握手双路径生效）：
  - 反代真实 IP 与边缘头：`cf-connecting-ip`、`x-forwarded-for`、`x-real-ip`、`x-client-ip`、`true-client-ip`、`forwarded`；
  - 浏览器/客户端语言偏好头：`accept-language`；
  - 网关与分布式链路追踪头：`x-request-id`、`x-correlation-id`、`x-b3-traceid`、`x-b3-spanid`、`x-amzn-trace-id`（精确匹配，不影响官方出站头 `x-client-request-id`）。

### 62.2 内置默认身份切换为 `MacOS · Desktop` 并解除 `linux_only` 限制（`internal/persona`、`internal/account`、`internal/wiredisguise`、`ui/native`）

- **内置默认身份改为官方 `MacOS · Desktop`**：
  - `DefaultOriginator` 切换为 `"Codex Desktop"`，`DefaultUserAgent` 切换为 `"Codex Desktop/0.179.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)"`（`/wham/*` 对应 `"Codex Desktop/0.179.0 (Mac OS 15.7.1; arm64) unknown"`，遥测 `rpc_transport: "stdio"`、`sandbox: "seatbelt"`，常规根轮次 `x-codex-turn-metadata` 按官方桌面端省略 `turn_trigger` 与 `workspace_kind`，显式 `codex-tui` 账号仍保持 `turn_trigger: "user"`、`workspace_kind: "projectless"` 与 `codex_cli_rs` `/wham/*` UA）；
  - 设备码与 PKCE OAuth 授权换码（`credentialsFromToken`）在表单处于“全局配置”（未显式传入 `user_agent` / `originator`）时不再强制写入 Linux CLI 预设，保留空值跟随全局默认 `MacOS · Desktop`（或插件全局设置）。
- **解除 `linux_only` 并恢复 5 套官方客户端预设**：
  - `ValidateCredentials`、`ParseAndValidateSettings`、登录路由与前端设置/表单规则移除 `linux_only` 拦截，仅校验 RFC 9110 请求头控制字符安全；
  - 原生前端 `ui/native/src/presets/` 恢复 `MacOS · Desktop`（默认首项）、`MacOS · CLI`、`Linux · CLI`、`Windows · Desktop`、`Windows · CLI` 5 套官方预设（官方 `codex-rs` 无 Linux 桌面端发行版，故不设 `Linux · Desktop`；终端列表严格对齐 `codex-rs/terminal-detection`，剔除 `bash`/`zsh`/`fish`/`pwsh`/`powershell`/`cmd` 等 shell 名称；“随机”按钮按 macOS 60% / Windows 30% / Linux 10% 加权抽取）。
- **注意（`0.8.13` 当时状态，已在 `0.8.14` 第 63.3 节补齐）**：`0.8.13` 中 Linux 节点上的随包 `sub2api-codex-cli` 在未配置自定义 CA 时仍使用静态编译 OpenSSL TLS 1.3（HTTP/1.1）传输栈；`0.8.14` 起已按账号 OS 身份自动切换 `rustls` HTTP/2 与静态 OpenSSL HTTP/1.1。

### 62.3 兼容与回退

- 无数据库迁移，不新增宿主权限或用户权限，`hostCompat`（`>=0.3.21 <0.4.0`）与 `hostUICompat`（`"^4.0"`）不变。
- 退回 `0.8.12` / `0.8.11` 前，若账号凭证或插件设置中保存了非 Linux `user_agent`，旧版本的 `ValidateCredentials` / `Configure` 会按 `linux_only` 拒绝保存或加载该设置，需先切回 Linux 预设或清空为全局默认。

## 63. 0.8.14：升级对齐官方 `codex-rs` `rust-v0.180.0`、原生 Codex 生图/改图端点、按 OS 身份收敛 TLS 指纹与多租户单客户端特征加固（2026-12-27；已上线，无迁移，hostCompat 与宿主权限不变）

### 63.1 `rust-v0.180.0` 线协议、采样关联与请求体清洗收敛（`internal/codexprim`、`internal/persona`、`internal/wiredisguise`、`ui/native`）

- **版本号与模型目录同步**：
  - `codex` 插件升至 `0.8.14`，随包 `sub2api-codex-cli`、出站 `version` 头、默认 `User-Agent`（`Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)`）及前端 `ui/native` 预设目录统一升至 `0.180.0`；修复前端 `RECOGNIZED_KERNEL_VER_RE` 对 `0.170.0+` 及后续 `0.x` 版本号的识别。
  - 模型目录对齐 `0.180.0` `models-manager/models.json`：同步 `codex-auto-review`、`gpt-6.3-astra`（`SupportsEffortNone: true`），未知未来模型默认继承 `gpt-6.3-astra` 能力集（`#68654`），`gpt-4*` / `gpt-3.5*` 保持无 `verbosity` / `Responses Lite`；不支持 `minimal` / `none` 推理强度的模型自动钳制至 `"low"`，`include` 严格白名单收敛为 `["reasoning.encrypted_content"]`（及客户端显式请求的 `"output.encrypted_content"`）。
- **`#68594` 采样链路关联与 `#68884` 自动审查元数据**：
  - `turn` 请求体 `client_metadata["x-codex-turn-metadata"]` 新增每次上游采样独立步级幂等 UUIDv4 `sampling_request_id` 与同轮已校验前置响应列表 `predecessor_response_ids`（Step 1 为 `[]`，同轮第 2+ 步无合法前驱 ID 时省略该键，绝不发 `null`；请求头 `x-codex-turn-metadata`、`prewarm`、`compaction`、`memory` 及生图请求一律省略；超 `8096` 字节上限时优先裁剪 `predecessor_response_ids` 再裁剪 `sampling_request_id`；HTTP 400 加密内容整流重发时自动移除请求体 `predecessor_response_ids` 并保留 `sampling_request_id`）；`tool_namespaces_info` 按 `0.180.0` 默认省略；显式锁定为旧版本（`< 0.180.0`）的账号经 `Supports0180WireFeatures` 自动关闭 `0.180.0` 专属线字段与后台新遥测，杜绝“旧版本号 + 新协议特征”的跨代际撕裂。
  - `x-codex-turn-metadata` 新增 `auto_review_enabled`（`workspace-write` 根用户轮次与 `compaction` 为 `true`，子代理、`memory`、`guardian_review` 为 `false`）；`memory` Stage-1 请求头元数据包含 `sandbox`（7 键）；历史回放条目（`assistant`、`function_call`、`web_search_call`、剥离密文后的 `reasoning`）补齐 `{"turn_id": "..."}` passthrough；提升后的自定义顶层 `instructions` 统一按首轮 `turn_id` 确定性生成 `msg_<uuidv7>` 与 `create_time`，跨多轮字节级稳定、不破坏前缀缓存。
- **工具 Schema 规范化、内容片段白名单与原生提示词/环境上下文策略**：
  - 工具定义对齐 `codex-rs/tools/src/json_schema/types.rs`：强制 `strict: false`、省略 `defer_loading: false`、`const` 折叠为单元素 `enum`、数组缺省补 `items: {"type":"string"}`、元组数组 `items: [...]` 折叠为单对象 Schema `{"anyOf": [...]}`，并严格按官方 15 键 `JsonSchema` 字段集裁剪 `title`/`default`/`format`/`examples`/`maxItems`/`unevaluatedProperties` 等第三方框架键（保持 `enum` 数据字面量原样）；`Responses Lite` 下自动剥离托管 `web_search` 工具（且对象形态 `tool_choice` 自动保留顶层 `tools` 不误升 RLite）；`response_format: {"type": "json_object"}` 规范化为宽松 `codex_output_schema`（`strict: false`）；补齐 `0.180.0` 全部 `ContentItemKind` 枚举白名单与 `<budget_reminder>` / `<rollout_budget>` / `<context_window*>` 标签归因。
  - 严格保持下游客户端原始提示词（**不注入**官方 `model.base_instructions` 系统提示词，也不包裹非官方 `<context_note>` 标签）；对客户端自带的 `<environment_context>` **完整保留** `<cwd>`、`<shell>`、`<filesystem>` 等工作目录与工具环境字段，仅剥离 `<shell_version>`、补齐/归零 `<timezone>UTC</timezone>` 与 `<current_date>`，并剔除 `<image>` / `<audio>` 包装标签中的本地 `path="..."` 路径泄露。

### 63.2 官方原生 Codex 生图与改图端点（`manifest.json`、`internal/clientsim/images*.go`、`next/codex-cli/src/server/proxy.rs`）

- 废弃旧版借道 `gpt-6-luna` `/responses` + `image_generation` 工具转换生图的路径，切换为官方 `0.180.0` 原生生图端点 `POST {ChatGPT}/backend-api/codex/images/generations` 与 `POST {ChatGPT}/backend-api/codex/images/edits`（固定 `model: "gpt-image-2"`）。
- `manifest.json` 保持纯 `answer: "passthrough"`（不引入 `platform.answer.v1` 或 `answerByEndpoint`，能力列表与 `0.8.13` 完全一致），`codex_device` 与 `codex_oauth` 声明 `endpoints: ["responses", "responses_websocket", "images_generations", "images_edits"]` 并移除 `conversionOptions`（存量账号 `extra_protocols` 中的 `"openai.images"` 由核心自动吸收，新建账号经 `suggestedModelProtocols` 默认对 `gpt-image-2` 原生开放 `/v1/images/generations` 与 `/v1/images/edits`；控制台账号测试同时支持聊天模型测 `/responses` 与 `gpt-image-2` 测 `/images/generations`）。
- 出站生图请求不启用 zstd 压缩，缺省补齐官方 `ImageGenerationRequest` 默认值（`background: "opaque"`、`quality: "auto"`、`size: "auto"`），携带 `x-codex-image-turn-id` 与对齐 `current_meta_value_for_extension_request` 的扩展请求头 `x-codex-turn-metadata`（含 `codex_version`、聊天 `model` 缺省 `"gpt-6.3-astra"`、`turn_id == x-codex-image-turn-id`，不带 `installation_id`/`window_id`/`context_window_id`/`request_kind`）并按 `IMAGES_HEADER_ORDER` 排序；非流式直接透传上游 `ImageResponse` JSON 并由核心内置 `openai` 平台按 `usage.input_tokens_details` / `output_tokens_details` 精确拆分文本与图片 token 计费，`stream: true` 且传输桥激活时由插件附加内部头 `x-sub2api-codex-image-stream`（出站前剥离），由 `sub2api-codex-cli` 将上游 2xx JSON 透明封装为标准 OpenAI `image_generation.completed` / `image_edit.completed` SSE 事件（非 2xx 错误原样透传供核心分类与故障切换）。

### 63.3 按账号 OS 身份收敛 TLS 指纹与传输桥连接池加固（`next/codex-cli`）

- **按 OS 家族选择 TLS 栈**：`CodexHttpPool::select_tls_backend` 在自定义 CA、显式 `rustls` 标记、无 `User-Agent` 登录请求或 macOS / Windows `User-Agent`（含默认 `MacOS · Desktop`）下使用 `rustls 0.23.46 + aws-lc-rs + prefer-post-quantum (X25519MLKEM768)`（ALPN `h2, http/1.1`），消除 macOS/Windows UA 与 Linux OpenSSL TLS 指纹的跨层矛盾；Linux `User-Agent`（无自定义 CA）继续使用静态编译 OpenSSL `native-tls`（HTTP/1.1）。所有 `x-sub2api-*` 内部头在桥接出站前无条件剥离。
- **连接池收敛与租约门控**：全局与按轮次 HTTP 客户端池统一采用有界空闲淘汰 `mini_moka::sync::Cache`，池作用域按 `(account_id, proxy_fp)` 收敛；`turn_clients` 引入 `TurnClientLease`，仅在 SSE 流正常收到终态事件后才归还复用，中途错误或断流直接销毁连接；非 Statsig 请求缺省补 `accept: */*`、发包前统一清除 `content-length`，HTTP 请求 `client_metadata` 自动过滤 `ws_request_header_*` / `x-codex-ws-*` WebSocket 专属键。

### 63.4 `0.180.0` Statsig / 分析遥测升级与多租户单客户端收敛加固（`internal/simstate`、`internal/bgtelemetry`）

- **`Feature::StatsigGates` 默认开启**：账号冷启动新增 `POST /backend-api/wham/statsig/bootstrap`（`target_app: "PUBLIC-EVERYTHING-LEAKS-codex-cli"`，对齐 `codex-rs/core/src/statsig.rs:128`），值班节点每 10 分钟（带微抖动）以官方内置客户端密钥轮询 `POST https://ab.chatgpt.com/v1/initialize?k=...&st=rust-client&sv=0.1.1&t=...&sid=...`（对齐 `oai-statsig-rust-client 0.1.1`：`sdkType: "rust-client"`、`sdkVersion: "0.1.1"`、`stableID`、`partialUserMatchSinceTime`，绝不调用 `/v1/rgstr`；出站仅保留 `content-type: application/json` 与 `accept-encoding: identity`，不带任何 `statsig-*`/`Cookie`/`Authorization`/`Originator`/`User-Agent` 头；`StatsigState` 绑定 `(ProxyFP, PersonaHash)` 换代理即时重置），并导出 `codex.statsig.*` 4 项 OTLP 指标；`codex/models` 轮询间隔对齐 `270s`，15 分钟空闲停机完整归零驻留状态，活跃驻留周期受 `6h..10h` 非滑动上限约束自然轮换。
- **`#68884` 84 字段 `codex_turn_event`、新 OTLP 指标与新旧版本共享特征收敛**：`codex_turn_event` 完整对齐 `0.180.0` 全部 84 个字段（13 项 `critical_path_*`、4 项 `codex_error_*` / `usage_limit_window_minutes`、`cache_write_input_tokens`、`between_sampling_overhead_ms`、`approvals_reviewer: "auto_review" | "user"`、Wire 6 值 `history_initialization` 到 3 值 `initialization_mode` 完整映射，以及中断/排空轮次首步 `TurnWireConfig` 持久化）；新增 `codex.tools.registered`（6 类 `ToolExposure` 标签 20 边界直方图，排除全部 hosted 内置工具并联动 RLite `incremental_tools="true"`）、原生改图 `codex.image_gen.edit.call`（带 `reference_source`）、Responses 托管生图 `codex_image_generation_event` 及按 `(kind, success)` 独立采集并精确钳制 `[Min, Max]` 边界的 `codex.sse_event.duration_ms` / `codex.websocket.event.duration_ms` 直方图；`AccountInstallationID` 回退路径采用进程随机盐并在保存/刷新/固化凭证时自动将历史弱确定性 ID 轮换为随机 UUIDv4，合成 UUIDv7 采用加盐非固定毫秒偏移，移除 `:00` 整分 OTLP 齐射并对 `>= 10s` 周期轮询施加 `±5%` 微抖动；`TouchAccountOnRequest` 透传 `pinVersion` 消除生图与对话交替请求的 `PersonaHash` 乒乓翻转，出站 `version` 请求头、未锁版滚动升级 `cli:auth` 快照及后台遥测版本号严格由同一账号 `Persona` 单源派生；全插件 9 个内部包强制执行 `maxBlockNesting <= 3` AST 门禁。
- **多步外部工具耗时守恒与多租户槽位防串号**：多步外部工具循环按真实上游调用次数上报 `sampling_request_count`，并将步骤间隔计入 `tool_blocking_ms` 精确满足 6 分量 `duration_ms` 守恒（仍零外部私有工具名与 `codex_mcp_tool_call_event` 泄露）；`SessionSlotPool` 全槽位在途时走粘性溢出路由不抢占活跃流，空闲槽位跨租户轮换时签发全新 UUIDv7 `thread-id`，系统探测专用复用 `ProbeThreadID`，跨节点 `ReasoningCache` 设 64 条 / 192 KiB 上限并在 400 整流后跨节点即时驱逐失效密文哈希。

### 63.5 兼容与回退

- 无数据库迁移，能力列表、宿主权限与用户权限与 `0.8.13` 完全一致，`hostCompat`（`>=0.3.21 <0.4.0`）与 `hostUICompat`（`"^4.0"`）不变，无需新增 `answer` 风险批准即可零中断热升级。

## 64. 0.8.15：认证方式改名 `OAuth` 并置为新建账号默认首选项（2026-12-27；已上线，无迁移，hostCompat 与宿主权限不变）

- **`codex_oauth` 标签与排序调整**（`manifest.json`、`internal/codex/exports.go`、`manifest_test.go`、`web/mock/codex.ts`）：
  - `codex_oauth` 的 `authMethodLabel` 由 `{ "en": "Codex", "zh": "Codex" }` 改为 `{ "en": "OAuth", "zh": "OAuth" }`，`label` 由 `ChatGPT（Codex） · Codex` / `ChatGPT (Codex) · Codex` 改为 `ChatGPT（Codex） · OAuth` / `ChatGPT (Codex) · OAuth`。
  - `manifest.json` 中 `accountTypes` 顺序改为 `[codex_oauth, codex_device]`（`ui.slots` 与 `ui.accountActions` 的 `accountTypes` 同步对齐声明顺序）：服务端 `GET /api/v1/account-types` 按清单顺序返回，控制台“新建账号 → ChatGPT（Codex）”卡片与编辑弹窗默认选中左侧首项 `OAuth` 授权，`设备码`（`codex_device`）移至第二项。
  - 账号类型 ID（`codex_oauth`、`codex_device`）、授权路由（`/auth/codex/*`、`/auth/device/*`）、凭证结构、随包 `sub2api-codex-cli 0.180.0`、`hostCompat`（`>=0.3.21 <0.4.0`）与宿主权限均不变，存量账号零迁移、零中断热升级。

## 65. 0.9.0：解耦外部单客户端反代服务 codex-hub 与瘦身适配插件（2026-12-28；需核心 ≥0.3.31，`hostCompat: ">=0.3.31 <0.4.0"`）

### 65.1 架构切分与职责边界

- **外部独立单实例服务 `codex-hub`（现在 `next/hubs/codex`，0.9.7 及以前在 `next/plugins/codex/codex-hub`，第 76 节）**：
  - 将原 `0.8.x` 插件内的官方 `codex-rs` `rust-v0.180.0` 线协议伪装（`wiredisguise`）、会话槽与根轮次槽池（`simstate`）、RFC 6265 Cookie 罐、推理密文缓存、Statsig / OTLP / Analytics 后台值班遥测（`bgtelemetry`）、OpenAI OAuth PKCE / 设备码登录与单飞令牌自动续期、周配额 `auto_reset` 自动重置执行，以及 `sub2api-codex-cli 0.180.0` 双栈 TLS/HTTP2/WebSocket 传输桥进程监管整体迁移为独立部署的**单实例（single-instance）**Go 服务 `codex-hub`：`codex-hub` 使用自有 PostgreSQL 16 存储加密上游令牌与账号身份，并使用 Valkey（默认 DB 1）持久化 KV 及刷新/重置分布式锁在进程重启之间保持会话槽位、Cookie 与状态连续性（**严禁多实例双活共享同一客户端身份**）。
  - 对外暴露两类接口：① 管理接口（`Authorization: Bearer cxh_adm_...`）：`/api/v1/oauth/codex/{start,exchange}`、`/api/v1/oauth/device/{start,poll}`、`/api/v1/accounts/summaries` 及账号/设置 CRUD；② 账号接口（`Authorization: Bearer cxh_ak_...`）：OpenAI 兼容转发 `/v1/responses`（HTTP SSE 与原生 WebSocket）、`/v1/images/{generations,edits}` 以及自省端点 `/api/v1/account/{info,usage,reset-credits,reset-credits/consume}`。
- **瘦身适配插件 `codex` 0.9.0（`next/plugins/codex`）**：
  - 移除极高风险宿主权限 `exec`、`net.direct` 以及 `broadcast`、`externalServices`、账号级 `refresh` 声明，不再随 `.s2plugin` 分发 `sub2api-codex-cli`；生产代码精简为 4 包无环 DAG（`codexprim` → `persona` → `account` → `codex`），单文件 `< 380` 行、AST 最大块嵌套 `<= 3`。
  - **单一 Hub 地址模型**：`codex-hub` 服务地址与管理密钥只在插件全局设置配置一次（`ui.settings.upstreamFields: ["hub_base_url"]`，支持完整 URL 与裸 `IP:端口` / `[IPv6]:端口` 自动规范化为 `http://...`；`ui.settings.secrets: ["hub_api_key"]`，两者经清单校验互不重叠且强制 `hostCompat >= 0.3.31`），账号类型 `upstreamFields: []`、`settingsFields` 仅保留单账号自动重置与自动 Credits 策略覆盖（不再设逐账号 `base_url`）；账号凭证只存 `account_api_key`（`cxh_ak_...`）与只读订阅快照字段，上游 ChatGPT OAuth 令牌绝不进入 `sup2api` 数据库。

### 65.2 网关转发、自动重置执行边界、控制台授权安全与部署拓扑

- **网关请求、上下文头与原生 WebSocket 动态开关**：`BuildUpstream` 将 HTTP/WS `/v1/responses` 与 `/v1/images/{generations,edits}` 直接发往 `hub_base_url`（由核心常规 HTTP/WS 客户端发出），完成请求体 `model` 映射改写并附带 `Authorization: Bearer <cxh_ak_...>`、`X-Codex-Hub-Request-Id`（`meta.request_id`）、`X-Codex-Hub-Client-Protocol`、`X-Codex-Hub-Session-Fingerprint`、`X-Codex-Hub-Upstream-Model`、`X-Codex-Hub-Endpoint` 及原生 WebSocket 握手种子 `X-Codex-Hub-WS-Init`（base64url JSON，携带首轮 `model`、`prompt_cache_key`、`previous_response_id`、`generate`、`client_metadata`）。插件实现 `pluginsdk.UpstreamWebSocketReporter`（`UpstreamWebSocket() bool`），通过 `ConfigureResponse.upstream_websocket` 将插件设置 `native_websocket_enabled`（默认开启）实时同步至宿主 `grpcruntime`（关闭时网关自动回退至核心 HTTP SSE 桥，CONTRACTS §157.5、§177.2）。
- **`auto_reset` 唯一执行方与限流护盾头**：`codex-hub` 是周配额满额自动使用官方重置卡（`auto_reset`）的**唯一执行者**（`codex` 0.9.0 仅将全局及单账号策略同步至 `codex-hub`，不在 `sup2api` 插件内重复执行重置）；在自动重置执行在途期间，`codex-hub` 返回响应头 `X-Codex-Hub-Rate-Limit-Shield: auto_reset_inflight`，使 `sup2api` 识别在途重置并避免将账号误判入长周期限流自动停用。
- **私网部署与代理拓扑要求**：
  - 当 `codex-hub` 部署在私网 IP、Docker 网桥、本机回环或 Tailscale 地址而 `sup2api` 以生产模式运行时，`sup2api` **必须**设置环境变量 `SUB2API_GATEWAY_ALLOW_PRIVATE_UPSTREAM=true`，以允许核心直连 SSRF 守卫放行发往 `hub_base_url` 的网关转发、配额/测试请求与无票据管理路由直连取回。
  - **注意（`0.9.0` 初始代理限制，已在 `0.9.1` 第 66 节解除）**：`0.9.0` 首版曾要求影子账号不绑定 `sup2api` 侧 `ProxyID`；**`0.9.1` 起配合核心 `0.3.31` `pluginUsesDirectSettingsEgress`、`SendPluginRequest` 与 `ResolveProxyTicket`，`sup2api` 账号可直接绑定 `ProxyID`——`sup2api -> codex-hub` 始终直连，同时账号代理与授权表单代理自动双向同步至 `codex-hub` 用于访问 OpenAI 上游（以第 66 节为准）**。
- **控制台 `/auth/*` 权限范围与会话绑定**：
  - 凡请求携带 `account_id > 0`（重新授权或绑定已有账号），无论是否同时传入明文 `account_api_key`，均**无条件先执行 `checkAccountUpdateScope`** 校验当前登录用户对该账号的更新权限范围，阻断跨归属 IDOR。
  - `/auth/codex/start` 与 `/auth/device/start` 走核心 0.3.31 无票据直连路由取回（`core.PluginRouteFetcher.FetchDirectPluginRoute`，仅放行 `ui.settings.upstreamFields` 主机并校验登录控制台用户 `core.UserID(ctx) > 0`），将生成的 `session_id` 在插件 KV `auth_session` 命名空间绑定至 `{caller_user_id, account_id}`（OAuth 30 分钟、设备码 15 分钟 TTL），`/auth/codex/exchange` 与 `/auth/device/poll` 在获取轮询锁或发上游请求前强制核对调用者与 `account_id` 匹配，完成后即刻清理会话键。
  - 重新授权已有账号时，若从本地账号自动读取的旧 `account_api_key` 在 `codex-hub` 侧已被轮换或删除导致 `/start` 返回 `404`（`account_not_found`），插件自动不带旧 key 重试一次 `/start` 并在会话绑定中标记跳过旧 key，自动签发新 `cxh_ak_...` 自愈。
  - `POST /auth/key/verify`（支持新建与编辑页直接粘贴已有 `cxh_ak_...` 校验并拉取账号摘要）严格要求输入非空且非掩码 `"******"`（否则立即返回 `400 invalid_argument`），绝不读取 `Host.Account` 或回显已存明文密钥。
- **错误分类、重置次数与配额缓存**：
  - `ClassifyError`：匹配 `HTTP 426` 或错误码 `local_ws_capacity`（`codex-hub` 单账号并发 WebSocket 达上限）时返回 `ACTION_FAILOVER` + `ACCOUNT_EFFECT_NONE`（0 秒冷却，仅将当前 WebSocket 会话切换至其他账号，不冷却该账号的 HTTP 请求）；`429` 用量窗口耗尽、`401`/`403` 与 `5xx`/`server_is_overloaded` 分类保持不变。
  - `/reset-credits/*`：对 `codex-hub` 返回的 `HTTP 409` 原样透传 409 状态码与业务错误码（`auth_rejected`、`busy`、`nothing_to_reset`、`no_credit`），不误包装为 `502`；缓存账号摘要时检查 `reset_credits_updated_at` 非 `null` / 非零才写入 `0` 次重置缓存，避免新账号未查询前被误标为 `0`。

## 66. 0.9.1：恢复 `0.8.15` 全量控制面对等、直连 Hub 出口、代理票据透传与账号双向生命周期同步（2026-12-28；需核心 ≥0.3.31，`hostCompat: ">=0.3.31 <0.4.0"`）

### 66.1 全量 `0.8.15` 全局设置下推与 `GET /agent/default` 恢复（`manifest.json`、`internal/persona`、`internal/account`、`internal/codex`）

- **恢复 `GET /agent/default` 与 `0.8.15` 完整设置模型**：
  - `manifest.json` 版本升至 `0.9.1`（`EnsureBuiltin` 自动平滑滚动覆盖 `0.9.0`），恢复管理路由 `GET /agent/default`（`scope: "admin"`，`permission: "codex:manage"`），按当前插件设置 + `persona.DefaultUserAgent` / `persona.DefaultOriginator`（旧版官方形状 UA 自动升至 `0.180.0`）返回 `{"user_agent": resolvedUA, "originator": resolvedOrig}`。
  - `persona.Settings` 与 `SettingsRules` 在 `hub_base_url`、`hub_api_key` 旁完整恢复 `0.8.15` 全部全局设置字段：`user_agent`、`originator`、`session_pool_size`（`0..64`，默认 `4`）、`session_ttl_minutes`（`5..1440`，默认 `60`）、`turn_pool_size`（`0..128`，默认 `5`）、`turn_ttl_minutes`（`1..1440`，默认 `30`）、`native_websocket_enabled`（默认 `true`，同时兼容旧键 `native_websocket` 自动映射）、`ws_max_connections`（`1..1024`，默认 `8`）、`telemetry_enabled`（默认 `true`）、`encrypted_rectify_enabled`（默认 `true`）及 `auto_reset_enabled`、`auto_reset_threshold_dir`、`auto_reset_days`、`auto_credits_enabled`（不再在 `migrateLegacy08Settings` 中删除 `0.8.15` 槽池/遥测/整流字段）。
  - `Plugin.Configure` 传入合法 `hub_base_url` + `hub_api_key` 时（以及 `POST /hub/test` 连通性探测成功时），经 `pluginsdk.SendPluginRequest` 直连调用 `PUT <hub_base_url>/api/v1/settings` 下推全量设置；启动期若 `codex-hub` 暂时未就绪仅记警告日志并调度后台短时重试（`250ms`、`1s`），绝不使宿主 `Configure` 失败。

### 66.2 授权表单外层代理票据透传、凭证兼容与双向账号生命周期同步（`internal/account`）

- **外层表单 `X-Sub2API-Proxy-Ticket` 解析与身份透传**：
  - 插件所有对 `codex-hub` 的管理与自省请求统一改用 `pluginsdk.SendPluginRequest`（始终直连 `hub_base_url`，不经住宅代理）。
  - `/auth/codex/{start,exchange}` 与 `/auth/device/{start,poll}` 读取请求头 `X-Sub2API-Proxy-Ticket`（大小写无关），非空且请求体未显式传 `proxy_url` 时调用 `pluginsdk.ResolveProxyTicket(ctx, ticket)`，将宿主返回的 `*pluginv1.AccountProxy` 格式化为 `scheme://[user:pass@]host:port` 写入发往 `codex-hub` 的 `proxy_url`，并支持转发 `pin_user_agent_version`、`installation_id`、`user_agent`、`originator`、`clear_client_identity`、`name`；`/auth/codex/exchange`、`/auth/device/poll` 与 `/auth/key/verify` 返回的 `credentials` 完整回填 `installation_id`、`user_agent`、`originator`、`pin_user_agent_version` 与 `expires_at`（Unix 毫秒）。
- **`ValidateCredentials` 历史兼容与客户端身份校验**：
  - 自动将旧键 `hub_api_key` 迁移为 `account_api_key`，并静默剥离 `0.8.x` 遗留的 `access_token`、`refresh_token`、`id_token`、`frozen_user_agent`（不报 400 `unknown`），校验并规范化 `expires_at`（兼容秒/毫秒/RFC3339 字符串并统一存为 Unix 毫秒）、`installation_id`（UUIDv4 小写规范化）、`user_agent` / `originator`（RFC 9110 请求头安全）与 `pin_user_agent_version`。
- **双向 `OnEvents` 与单节点启动期对账（`hub_binding` + `"hub-startup-reconcile"`）**：
  - 清单 `events.subscribe` 与 `hostPermissions`（`events`）扩展为 `["account.created", "account.updated", "account.status_changed", "account.deleted"]`（0.9.7 起不再订阅 `account.status_changed`，也不再同步 `status`，见第 73 节），插件在 KV `hub_binding/<account_id>` 持久化 `{"remote_account_id": int64, "key_hash": sha256(account_api_key)}`（操作人将 `sup2api` 账号换绑至新 `cxh_ak_...` 时比对 `key_hash` 安全切换绑定，不误删原远端账号）。
  - `account.created` / `account.updated`：读取 `Host.Account(ctx, id)`，同步本地策略/订阅缓存，向 `PATCH <hub>/api/v1/accounts/<remote_id>`（未知 `remote_id` 时走 `PATCH <hub>/api/v1/account/self` `Bearer <cxh_ak_...>` 并将返回的 `account_id` 写入 `hub_binding`）推送 `name`、`status`（仅 `active` / `disabled`，临时冷却或自动限流不禁用远端账号）、`proxy_url`（或 `ev.Changed("proxy_id")` 且 `proxy == nil` 时发 `clear_proxy: true`）、客户端身份（`user_agent` 与 `originator` 均为空时发 `clear_client_identity: true`，否则发 `user_agent`/`originator`/`pin_user_agent_version` 及非空 `installation_id`）和 `auto_reset_*`/`auto_credits_mode` 策略。
  - `account.status_changed`：在 `active` / `disabled` 之间转换时即时同步远端 `status`。
  - `account.deleted`：按 `hub_binding` 调用 `DELETE <hub>/api/v1/accounts/<remote_id>` 删除 `codex-hub` 对应账号，并清理本地全部 KV 与内存缓存。
  - 启动期对账：`Configure` 配置有效 Hub 后，后台单飞获取集群锁 `"hub-startup-reconcile"` 遍历 `Host.ListAccounts(IncludeInactive: true)`，回填 `hub_binding` 并向 `codex-hub` 同步 `name`、`status`（`active`/`disabled`）、非空 `proxy`（`proxy == nil` 时在启动对账中**不发** `clear_proxy`，保留迁移账号在 Hub 侧原有的代理）、显式客户端身份与自动化策略。

### 66.3 跨月订阅续期刷新、`auto_history` 合并与数据面/多节点一致性加固

- **跨月订阅与令牌过期时间实时传播**：
  - `ParseAndCacheQuotaResponse` 解析 `/api/v1/account/usage` 返回的 `X-Codex-Hub-Remote-Account-Id`、`X-Codex-Hub-Plan-Type`、`X-Codex-Hub-Subscription-Active-Until`、`X-Codex-Hub-Subscription-Cleared`、`X-Codex-Hub-Token-Expires-At` 头，写入 `KVSubscriptionNamespace`（TTL 由无上限缩短为 **15 分钟**；`plan == "free"` 或 `Subscription-Cleared == "1"` 时清空 `ActiveUntil`）并回填 `hub_binding`。
  - `Subscription` 新增 `expires_at`（Unix 毫秒）；`fillSubscriptionsBatch` 移除 `if creds.Subscription().known() { continue }` 短路，KV 未命中时批量请求 `POST <hub>/api/v1/accounts/summaries`，使跨月自动续期与刷新后的 `token_expires_at` 自动同步至 `CodexPlanBadge` 与 `CodexAuthForm`。
- **`auto_history` 合并去重与手动重置隔离**：
  - `POST /automation/summary` 通过 `POST <hub>/api/v1/accounts/summaries`（`include_auto_history: true`）拉取 `codex-hub` 的自动重置历史并与 `sup2api` 本地 `auto_history` 合并（按 `(kind, ts, detail)` 去重、时间倒序排列、截断保留最新 10 条并取首条为 `last_event`）。
  - 手动执行 `POST /reset-credits/consume` 移除 `AppendAutoHistory(..., Detail: "manual")`，避免手动用卡在控制台显示为“自动重置成功 · manual”。
- **数据面错误分类、满周窗口解封、L1 5s TTL 与无损 `X-Codex-Hub-WS-Init`**：
  - `401` `error.code == "upstream_auth_rejected"`（及 `409 auth_rejected`）在 `ClassifyError` 中返回 `classify.Disable`（`ClearReasonPrefix: "Codex "`，原因 `"Codex OAuth token expired or revoked"`），在 `ParseQuotaResponse` 中返回 `QuotaResult_ERROR_TYPE_AUTH_REJECTED`。
  - `ClassifyError` 同时识别 HTTP 头 `X-Codex-Hub-Rate-Limit-Shield == "auto_reset_inflight"` 与 WebSocket 流内 429 错误帧 JSON `codex_hub_rate_limit_shield == "auto_reset_inflight"`（顶层、`error.` 或 `response.error.`），统一执行 15 秒短冷却换号 + 异步 `RefreshAccountQuota`。
  - `CheckModelAvailability` 在 `7d` 窗口满额且 `EffectiveAutoReset == true`（即使 `EffectiveAutoCredits == false`）时，按每账号 15 秒去抖触发延迟 3 秒的异步 `Host.RefreshAccountQuota`，使 `200 OK` 响应头触发的后台自动重置在数秒内解除 `sup2api` 的 `full7d` 阻断。
  - `Service` 的 `creditsMemo` 与 `policies` 内存 L1 缓存增加 `5s` TTL，多节点集群无需广播即可在 5 秒内收敛最新 KV 与账号设置；`buildImageTestRequest` 增加 `"quality": "low"`；`BuildUpstream` 仅在请求体为 JSON 对象时附带 `X-Codex-Hub-WS-Init`，`wsInitSeed` 无损提取 `leading_anchor_items`、`user_turn_texts`（过滤 7 类合成上下文块并剥离 `<system-reminder>`）、`has_tools`、`metadata` 与 `reasoning_effort`。
  - 真实双节点 `sup2api` + 真实编译 `codex-hub` 四进程集成测试（`server/internal/app/codex_real_hub_e2e_test.go`）覆盖双节点交替 HTTP/WS 多轮 `session-id`、`x-codex-window-id`、`Cookie`、`x-codex-turn-state` 收敛，以及 `proxy_id != NULL` 直连 Hub + 双向设置/账号/代理/状态/删除同步。

## 67. 0.9.2：默认原生探测模型/提示词对齐、`codex-hub` 原生路径模型测试与 `0.180.0` 防共享/防降智深度加固（2026-12-28；需核心 ≥0.3.31，`hostCompat: ">=0.3.31 <0.4.0"`）

- **外层 `codex` 插件（`0.9.2`）**：
  - `DefaultTestModel` 由 `"gpt-6-luna"` 对齐为 `"gpt-6.3-astra"`，`DefaultTestPrompt` 对齐为 `"Reply with OK only."`，与 `codex-hub` 原生客户端探测保持一致。
- **`codex-hub` 与 `sub2api-codex-cli`（`0.180.0`）单客户端模拟与防共享加固**：
  - **原生路径模型与账号可用性测试**：`POST /api/v1/accounts/:id/test` 与管理台“测模型 / 批量测模型”弹窗 100% 走原生客户端链路（`IsProbe: false`，支持 `auto` WS->HTTP 426 回退、ChatGPT `text/plain` SSE 流解析、`gpt-image*` 原生生图端点探测及 200/401/429 状态自动流转）。
  - **防串线降智与全类型跨号密文 Fail-Closed 剥离**：为 `/v1/responses` 的 `ext_user:`、`sfp:` 与非 UUID 静态 `prompt_cache_key`（`pck:`）统一混入首轮锚点 `anchorSeed` 与 `uid:<UserID>`，并在并发合成首轮命中在途槽位时触发 `CollisionForked` 隔离；Rust `wire_tap` 与 Go `simstate`/`wiredisguise` 对 `reasoning`、`compaction`（`remote_compaction_v2`）、`message`、`encrypted_function_args` 全类型 `gAAAA...` 密文执行账号级白名单校验，未经当前账号验证的跨号密文一律剥离；根用户线程满载时淘汰最旧 `RootTurnPool` 槽位，不再跨线程借用 `parent_turn_id`；客户端工具调用间隙保留 45s `InFlightUntilMs` 槽位软租约并在进池前恢复 `LastFinalThreadID`。
  - **`0.180.0` 遥测闭环、单实例围栏与 WS 帧白名单**：`SingletonLeaseGuard` 增加失主自围栏退出与停机独立 `3s` 释放超时；分布式锁 `RenewLock` 改为原子 Lua `PEXPIRE`，401 自中止使用 `context.WithoutCancel` 释放 `telemetry:owner` 锁；`otel:` 分片纳入 Valkey 持久化；`probe` 请求抑制孤儿 `codex_turn_event`；`/wham/settings/user` 按账号令牌代次单飞节流；补齐 WS 观测 `ws_conn_id`、工具事件因果防自环归因、动态 `guardianv2`、Statsig Bootstrap `WhamUserAgent`、`codex-tui` `window_type="app-server"`、`/wham/usage` Cookie Jar 同步，以及 Go/Rust 双层 WS 客户端上行帧默认拒绝白名单（仅放行 `response.create` 与纯净 3 字段 `response.interrupt`/`response.cancel`）和 `cf-*`/`x-forwarded-*` 请求头拦截。

## 68. 0.9.3：`sup2api <-> codex-hub` 跨跳 API 安全与密钥防泄漏纵深加固（2026-12-28；需核心 ≥0.3.31，`hostCompat: ">=0.3.31 <0.4.0"`）

- **跨跳网关鉴权与下游防信息泄漏（`server/internal/{gateway,netguard,account}`、`plugins/codex` `0.9.3`）**：
  - `sup2api -> codex-hub` 数据面与探针请求由 `plugins/codex` 附加 `X-Codex-Hub-Gateway-Sig`（`HMAC-SHA256(sha256(hub_api_key), "codex-hub-gw-v1|"+sha256(account_api_key)+"|<is_probe>")`），防止外部直连 `cxh_ak_...` 调用方伪造 `X-Codex-Hub-Is-Probe` 或 `probe-*` 指纹逃避计次与限流观测。
  - 核心网关 WebSocket 转发前剥离内部 `codex_hub_rate_limit_shield` 字段并对 `response.failed` 执行 `ClassifyError`；HTTP 错误处理对上游非 JSON / HTML 边缘代理错误页（如 502/503 HTML）统一净化为标准 JSON 错误信封，阻断反向代理私有域名与内部 `codex-hub`/`cxh_ak_` 术语外泄。
  - 封堵 `account_id=0` + 任意 `remote_account_id` 越权覆写（IDOR）、真实宿主控制台 JSON 明文 `proxy_url` 绕过 `X-Sub2API-Proxy-Ticket`、以及 `POST /hub/test` 同主机 `https:// -> http://` 密钥降级重放（并移除 `/hub/test` 写入副作用）；`netguard` 永久封锁云厂商 IMDS 地址，`proxyTicket` 增加 30 分钟有效期。
- **`codex-hub` 与 `sub2api-codex-cli` API 安全加固**：
  - PostgreSQL 凭证与单号密钥升级为绑定行主键的 AES-256-GCM AAD（启动迁移自动平滑重加密旧数据），管理密钥 `cxh_adm_...` 清空可逆 `key_enc`，轮换 `CODEX_HUB_BOOTSTRAP_ADMIN_API_KEY` 自动吊销旧键；Valkey OAuth 临时会话采用 AES-256-GCM 加密存储且 PKCE `exchange` 加会话锁单次原子销毁。
  - 管理端登录增加按 `(ip, username)` 与 `ip` 的 Valkey 原子防爆破锁定、恒定耗时 Dummy Bcrypt 与显式 `TrustedProxies`；API Key 吊销写入 30s Valkey 墓碑配合 `SET NX` 与数据面活跃 Key ID 核对（0ms 轮换失效），控制台会话实时复核管理员启用状态与 7 天绝对寿命。
  - 全入口 `proxy_url` 公网 IP / IMDS SSRF 校验、`DirectHTTPClient`（已随直连代码删除，见第 75 节）与私网代理目标域名公网 DNS 守卫、管理员禁用锁防自助越权解封（0.9.7 起随 `disabled` 状态一起移除，见第 73 节）、全站安全响应头（`nosniff`、`DENY`、`no-referrer`、`no-store`、WebUI `CSP`）、直连 WS 101 前并发槽位检查与首帧/写出超时、有界 `gzip`/`zstd` 解压防炸弹及正则兜底日志/错误密钥脱敏。

## 69. 0.9.4：远端 `codex-hub` 唯一权威配置源（Remote-SSOT）、本地精简绑定与按变更字段增量同步（2026-12-28；需核心 ≥0.3.31，`hostCompat: ">=0.3.31 <0.4.0"`）

### 69.1 架构调整：移除启动期反向覆写，确立 `codex-hub` 为唯一权威配置源（SSOT）

- **移除启动期全量反向推送与对账覆写**：
  - 删除 `0.9.1` 引入的启动期 `PushSettingsToHub`（含后台重试）及 `"hub-startup-reconcile"` 单节点遍历全量账号 `PATCH` 对账（`runStartupReconcile`、`reconcileAllAccounts`、`computeHubConfigDigest`）。
  - `Plugin.Init` 与 `Plugin.Configure` 改为**只读拉取**：同步调用 `GET <hub_base_url>/api/v1/settings` 刷新内存 `remoteSettings` 缓存（15 秒 TTL，超期单飞刷新；不派生睡眠重试协程），并标记单账号策略缓存待同步，由 `SyncAccountPolicies` 从 `POST <hub_base_url>/api/v1/accounts/summaries`（`include_auto_history: false`）拉取远端单号自动化策略与积分快照，彻底杜绝 `sup2api` 重启或升级时用本地旧库覆盖在 `codex-hub` 管理台直接修改的全局设置、客户端身份、住宅代理与单号自动化策略。
  - `Plugin.UpstreamWebSocket()`、`GET /agent/default` 与 `GET /automation/defaults` 统一读取 `Service.EffectiveRemoteSettings()`。

### 69.2 新增远端配置管理路由与 `codex-hub` 只读 DTO 增强（100% 向后兼容）

- **`codex-hub` 只读字段补充（`codex-hub/internal/httpapi`）**：
  - `GET /api/v1/settings` 与 `PUT /api/v1/settings`（`formatSettingsResponse`）在保留既有 `originator` / `default_originator` / `user_agent` / `default_user_agent` 等全部字段不变的前提下，新增 `"configured_originator"` 与 `"configured_user_agent"`（未显式自定义、处于宿主默认模式时返回空串 `""`，避免拉取回显时把服务端解析后的默认 UA 误固化为自定义值）。
  - `POST /api/v1/accounts/summaries`（`accountSummaryItemDTO`）新增单号自动化策略字段：`auto_reset_mode`、`auto_reset_threshold_dir`、`auto_reset_days`（`omitempty`）与 `auto_credits_mode`。
- **插件新增 3 条管理路由（`manifest.json` `0.9.4`、`internal/codex/routes.go`、`internal/account`）**：
  - `GET /hub/settings`（`permission: "codex:view"`）：未配置连接信息时返回 `200 {"configured": false, "reachable": false}`；已配置时直连读取 `GET <hub>/api/v1/settings`（优先取 `configured_user_agent` / `configured_originator`）并刷新 `remoteSettings`；远端不可达或鉴权失败时降级返回 `200 {"configured": true, "reachable": false, "warning": "<脱敏错误>"}`，不阻塞设置页加载与连接修复。
  - `PUT /hub/settings`（`permission: "codex:manage"`）：使用 `persona.ParseAndValidateSettings` 校验 14 项远端运行参数并同步推送至 `PUT <hub>/api/v1/settings`，刷新内存 `remoteSettings` 后返回最新 `HubSettingsRouteResponse`。
  - `POST /account/remote`（`permission: "codex:view"`，`accounts: { action: "read", from: ["body:account_id"] }`）：优先用管理密钥请求 `GET <hub>/api/v1/accounts/<remote_id>`，无管理密钥、`remote_id <= 0` 或返回 `404` 时自动回退至单号密钥 `GET <hub>/api/v1/account/info`；成功时返回 `RemoteAccountView` 并同步刷新 `hub_binding`、订阅缓存、重置次数、积分快照与内存自动化策略；远端不可达时降级返回 `200 {"reachable": false, "warning": "<脱敏错误>"}`。

### 69.3 本地数据库精简存储与 `AccountEvents` 按变更字段增量同步

- **插件设置精简存储（`Plugin.ValidateSettings`）**：
  - `sup2api` 本地插件设置仅持久化连接凭证 `{"hub_base_url", "hub_api_key"}`（空键自动省略）。若历史调用方或 CLI 在 `ValidateSettings` 请求体中显式携带了 14 项远端设置字段且连接已配置，插件先同步将其推送至 `PUT <hub>/api/v1/settings`（失败即返回脱敏字段校验错误），随后仍返回仅含连接字段的规范化 JSON 落库。
- **单账号凭证精简绑定与显式远端编辑推送（`Service.ValidateAndPushCredentials`）**：
  - 保存账号时仅提取请求 JSON 中显式提交的远端归属字段（非空 `installation_id`、`user_agent`/`originator`/`pin_user_agent_version`——显式传空串切回全局默认时发送 `clear_client_identity: true`，以及 `auto_reset_*`/`auto_credits_mode`）同步 `PATCH` 至 `codex-hub`（优先 `/api/v1/accounts/<remote_id>`，回退 `/api/v1/account/self`；失败返回 `hub_sync_failed` 脱敏字段错误），并将本地数据库存储收敛为极简绑定：`NormalizedCredentialsJson` 仅保留 `{"account_api_key", "remote_account_id"}`（`remote_account_id <= 0` 时省略），非空 `SettingsJson` 统一归零为 `"{}"`。
- **`AccountEvents` 纯宿主字段增量同步（`hub_sync.go`、`events.go`）**：
  - `account.created`：仅向 `codex-hub` 推送宿主侧非空 `name` 以及非空 `proxy_url`（未选宿主代理时绝不发送 `clear_proxy`），回填 `hub_binding` 并触发远端策略刷新。
  - `account.updated`：**严格仅按 `ev.ChangedFields` 构造增量补丁**——仅处理 `name`、`proxy_id`/`proxy`（`proxy_url` 非空则设新代理，否则发 `clear_proxy: true`）；绝不再从本地 `CredentialsJson` / `SettingsJson` 推送 `installation_id`、客户端身份或自动化策略；当 `changed_fields` 不含上述宿主同步字段（如仅修改 `status`、`priority`、`concurrency`）时发送 **0** 次 `PATCH` 请求。（0.9.4–0.9.6 还同步 `status`，0.9.7 移除，见第 73 节。）

## 70. `codex-hub` 与 `sub2api-codex-cli` HTTP 400 修复与请求体密文整流统一归口（2026-12-28；无需升级核心或 `codex` 插件版本）

- **反代自身 Bug 无条件修复（不受 `encrypted_rectify_enabled` 开关门控）**：
  - **`codex_output_schema` 保留客户端显式 `strict` 布尔值**（`codex-hub/internal/engine/wiredisguise/model_controls.go`）：对齐官方 `codex-rs` `0.180.0`（`codex-api/src/common.rs` 与 Guardian `auto_review`），客户端在 `text.format` / `response_format` 显式传入布尔 `strict`（如 Guardian 审查请求携带 `"strict": false` 且可选属性 `risk_level` / `rationale` 不在 `required` 中）时原样保留，仅在未传布尔 `strict` 时默认回退 `true`。
  - **同账号跨子线程密文归属哈希环与流中 0ms 即时可见性**（`sub2api-codex-cli` `wire_tap` + `codex-hub/internal/engine/{simstate,bgtelemetry,clientsim,codexprim}`）：针对官方 `ResponseProcessMode::Streaming` 在父流 `response.output_item.done`（如 `spawn_agent` / `send_message` 携带 `"encrypted_function_args": ["message"]`）到达瞬间即并发拉起子代理发送 `agent_message.content[1].encrypted_content` 的时序，`sub2api-codex-cli` 在 HTTP SSE 与 WebSocket 的 `response.output_item.done` 即刻增量发射 `"kind": "enc_items"`，`codex-hub` 在 `OnStdoutLine` 同步 0ms 写入进程内热覆盖层 `hotEnc` 并异步 CAS 落盘 7 天账号级哈希环 `cli:enc:<accountID>`（容量 2048，混合明文/紧凑二进制打包 `< 56 KiB`，账号换绑/删除时随 `PurgeAccountRuntimeState` 同步清理），使同一 GPT 账号下主线程、子代理与辅助请求产出的全部合法 Fernet 密文完整保留。
  - **非账号故障客户端 `4xx` 不再污染 `gpt_accounts.last_error`**（`codex-hub/internal/{httpapi,store}`）：仅传输错误、`401`、`403`、未屏蔽 `429`、`>= 500` 或带账号级降级动作的错误才写入 `last_error`；客户端参数校验类 `400/404/405/413/415/422` 不再写入 `"HTTP 400"`，且完整成功的 HTTP `2xx`、WebSocket `response.completed` 与手动测号成功时自动原子清零残留 `last_error`。
- **请求体跨号密文删改统一归口 `encrypted_rectify_enabled` 整流开关**：
  - 开关关闭（`encrypted_rectify_enabled = false`）：Go 层 `wiredisguise`（HTTP + WS）与 Rust 层 `sub2api-codex-cli` 均不剥离、不置空请求体中任何合法 OpenAI Fernet 密文（`gAAAAAB...`）。
  - 开关开启（`encrypted_rectify_enabled = true`，默认开启）：仅对未命中当前账号热环 / `cli:enc:<acct>` / `thr:rs` 的跨号不可信密文执行事前干净剥离（与 Rust `encrypted_rectify/strip.rs` 完全对齐：`content[]`/`output[]`/`content_items[]` 加密分片整项从数组移除，绝不留下 `{"type":"encrypted_content"}` 残缺空壳；同步按相同下标裁剪 `passthrough.content_item_kinds` 与 `content_item_metadata`；被清空的 `agent_message`/`message` 整条移除，被清空的工具输出 `output` 回退 `""`；部分可信的 `encrypted_function_args` 仅清空不可信参数并保留剩余可信参数名列表）。

## 71. 0.9.5：全链路单客户端反关联审计加固、单号密钥归属核验、无状态 HTTP 边界与七大架构红线固化（2026-12-28；需核心 ≥0.3.31，`hostCompat: ">=0.3.31 <0.4.0"`）

### 71.1 外层 `codex` `0.9.5` 单号密钥归属核验、弹窗防提前写绑定与遗留字段遮蔽

- **单号密钥归属强制核验（防跨号越权篡改/误删）**：
  - 任何携带 `remote_account_id` 的管理修改、绑定或删除路径（`ValidateAndPushCredentials`、`OnEvents` `account.updated` / `account.deleted` 等），均强制核验该 `remote_account_id` 确实归属于当前账号的 `account_api_key`（经 `GET <hub>/api/v1/account/self` 比对返回 ID，或在管理接口附带 `X-Codex-Hub-Verify-Key-Hash: <sha256(account_api_key)>` 由 `codex-hub` 服务端原子比对绑定密钥哈希），彻底阻断陈旧或伪造 `remote_account_id` 篡改、删除 `codex-hub` 上其他账号。
  - 控制台新建/编辑弹窗在点击“校验密钥 / 测试连接 / OAuth 预授权”等中间步骤、**尚未点击最终“保存”前，严禁提前改写持久化 KV `hub_binding/<account_id>`**，避免用户取消编辑后留下错位绑定。
- **清单 `sensitiveFields` 历史行遮蔽兜底**：
  - `manifest.json` 版本升至 `0.9.5`；`codex_oauth` 与 `codex_device` 的 `sensitiveFields` 设为 `["account_api_key", "access_token", "refresh_token", "id_token"]`，确保从 `0.8.x` 升级后尚未重新触发保存瘦身的存量数据库凭证行在宿主任何序列化/审计视图中仍被完整脱敏。

### 71.2 `codex-hub` 与 `sub2api-codex-cli` 遥测一致性、多调用方强隔离与传输状态机硬化

- **遥测言行一致（`telemetry_enabled` 唯一决定 `analytics_enabled`）**：
  - 出站请求头 `x-codex-turn-metadata` 与请求体 `client_metadata`（及其内嵌 `x-codex-turn-metadata`）中的 `analytics_enabled` **100% 由 `codex-hub` 自身的 `telemetry_enabled` 决定（默认 `true`）**，严禁透传下游调用方传入的 `analytics_enabled`（对齐官方 `codex-rs` `RESERVED_METADATA_KEYS`，杜绝同一 `installation_id` 相邻轮次 `true/false` 翻转或与后台 OTLP 心跳自相矛盾）。
  - `telemetry_enabled = false` 时：**保留官方元数据骨架**（仅写 `"analytics_enabled": false`，绝不整块删除 `x-codex-turn-metadata` 或 `client_metadata`），后台立即停发 Analytics / Statsig OTLP、阻断并排空待发队列、**不暂存 `PendingTurn`**，并将遥测截止水位（cutoff）持久化至 Valkey（防止进程重启或重新开启开关后补发关停前旧事件）。
  - 下游脏特征（真实工作区路径 `workspaces`、本地 Git 信息、`traceparent` / `baggage`、第三方客户端 UA、非官方动态工具与私有 MCP 服务名）**无论遥测开关开闭，永远无条件剔除/脱敏**。
- **同上游账号内多调用方强隔离（Caller-Scoped Salting）与 `x-codex-turn-state` 单轮边界**：
  - 经网关签名核验的下游调用方 `(UserID, APIKeyID)` `CallerScope` 对**所有外部会话/线程标识**（含客户端自带的合法 UUIDv7、`session-id`、`thread-id`、`x-codex-window-id`、`prompt_cache_key`、`cc_sess:` 等）一律执行确定性调用方加盐隔离，并在 `ResponseLineage`（`resp:<acct>:<resp_id>`）记录和校验 `CallerScope`，严防跨用户推理密文回填（`thr:rs`）串线与单线程历史跳变。
  - `x-codex-turn-state` 严格遵循官方 `ModelClientSession` 单轮（single-turn tool continuation / retry）契约：**仅限同一用户轮次内的工具续步回放；进入新用户轮次时立即清空并屏蔽入站请求或 WebSocket 握手携带的旧头，严禁跨用户轮次重放**。
- **无状态 HTTP `previous_response_id` 400、SSE 终态完成门控与 `X-Codex-Hub-WS-Init` 硬上限**：
  - ChatGPT HTTP `/backend-api/codex/responses` 强制 `store: false` 且无 `previous_response_id`：严禁在 Hub 服务端持久化全量明文聊天记录去为 HTTP 重建历史；HTTP 直调携带非空 `previous_response_id` 直接返回 `HTTP 400 invalid_request_error`（有状态续接仅限原生 WebSocket 连接内与核心 `wsBridge`）。
  - `X-Codex-Hub-WS-Init` 原始 JSON 严格封顶 `<= 2500B`，仅用于 `sup2api -> codex-hub` 内网 HTTP 101 握手选槽与推导上游握手头，入口即剥离，绝不发往上游，亦绝不替代握手后的完整无损首帧 `response.create` JSON。
  - HTTP `200 text/event-stream` 按完整 SSE 事件帧（空行 `\n\n` / `\r\n\r\n` 分界、对齐 `sub2api-codex-cli` `32 MiB` `maxSSEEventBytes` 帧上限）流式检测：**必须实际收到携带完整合法 JSON 对象载荷的 `response.completed` 或 `response.incomplete`（含兼容 `response.done` 及流式生图 `image_generation.completed` / `image_edit.completed`）终态事件**才判定流式响应成功（归还 `TurnClientLease` 连接复用、清零残留 `last_error`、记成功完成；仅收到 `event:` 头无 `data:`、JSON 截断、中途 `response.failed` 或未见终态断流一律按失败处理并销毁连接，同时完整放行百 KB 至数 MB 的单行大载荷终态帧）。核心网关 `wsSession.observe` 同步统一提取 WebSocket `response.failed` 与 `error` 事件的 `status`/`status_code` 别名（含 `error.*` / `response.error.*` 与限流 `code`/`type` 兜底）及 `headers`/`error.headers`/`response.headers` 嵌套响应头。
  - `codex_output_schema` 完整保留 `text.format.schema` 全部 JSON Schema 关键字，且 `strict` 保留显式布尔值 / 缺省 `false` 对齐。
- **Valkey 零明文凭据/代理与换绑全量清场**：
  - `Persona.ProxyURL` 标记 `json:"-"`，Valkey 持久化状态（如 `cli:state:<acct>`）严禁序列化明文 `ProxyURL`（仅存单向不可逆 `ProxyFP`）或明文 OAuth 令牌；同一账号重新授权换绑至不同 `ChatGPTAccountID` 时，全量清理 `thr:meta / thr:rs / thr:init / resp: / cli:enc / cli:ws:` 等全部旧运行时状态，并清空单号在途轮次记录与发送队列、按 `ChatGPTAccountID` 身份核验拒绝旧在途遥测事件借新身份 Token 发出。

### 71.3 权威开发与审计七大架构红线（`next/plugins/codex/AGENTS.md`）

为防止后续任何 AI 代理或工程师将 `codex-hub` 单客户端特征收敛反代误判为透明正向代理，[`next/plugins/codex/AGENTS.md`](../plugins/codex/AGENTS.md) 正式固化了 `next/plugins/codex`、`codex-hub`（现在 `next/hubs/codex`）与 `next/codex-cli` 的七大不可妥协架构红线：① 单实例单客户端特征收敛定位；② `telemetry_enabled` / `analytics_enabled` 遥测言行一致与脏特征无条件清洗；③ 同号多调用方 `CallerScope` 确定性加盐与 `x-codex-turn-state` 单轮边界；④ 无状态 HTTP `previous_response_id` 400 与 `<= 2500B` `X-Codex-Hub-WS-Init` 握手种子准则；⑤ 标准防 400 参数整形与 `encrypted_rectify_enabled` 整流开关精确边界（及 SSE 终态完成门控）；⑥ Remote-SSOT、单号密钥归属核验与零明文持久化/换绑清场；⑦ AST/行数/无状态 DAG/纯 GORM 代码门禁与真实 PostgreSQL 16 + Valkey `0 SKIP` 测试门禁。

## 72. 0.9.6：移除上游 ChatGPT Codex 账号已下线的默认模型 `gpt-5.6-sol`（2026-12-29；需核心 ≥0.3.31，`hostCompat: ">=0.3.31 <0.4.0"`）

- OpenAI 上游在 ChatGPT 订阅账号的 Codex 通道下线 `gpt-5.6-sol`（返回 `HTTP 400: The 'gpt-5.6-sol' model is not supported when using Codex with a ChatGPT account.`）。
- `next/plugins/codex/manifest.json`（升至 `0.9.6`）将 `gpt-5.6-sol` 从 `codex_oauth` 与 `codex_device` 的 `defaultModels` 中移除（保留其余 12 个可用默认模型：`gpt-6.3-astra`、`gpt-6.2-astra`、`gpt-6.2-sol`、`gpt-6.1-sol`、`gpt-6.1-terra`、`gpt-6-astra`、`gpt-6-sol`、`gpt-6-luna`、`gpt-5.6-terra`、`gpt-5.6-luna`、`gpt-5.5`、`gpt-image-2`），避免新建账号或按默认模型路由时将该模型分发至健康账号触发 `codex-model-unsupported` 失败策略；`codex-hub` Web 控制台测模型预设目录（`codex-hub/web/src/utils/models.ts` `OFFICIAL_CHAT_MODELS`）同步移除 `gpt-5.6-sol`。

## 73. 0.9.7：移除已下线默认模型 `gpt-5.6-terra` / `gpt-5.5`，设置页文案改用“会话”表述，`codex-hub` 设置接口的别名规则统一，账号启停状态不再同步到 `codex-hub`（2026-12-29；需核心 ≥0.3.31，`hostCompat: ">=0.3.31 <0.4.0"`）

- **移除上游 ChatGPT Codex 账号已下线的默认模型**：OpenAI 上游在 ChatGPT 订阅账号的 Codex 通道继续下线 `gpt-5.6-terra`、`gpt-5.5`（及旧 `gpt-5.4`，均返回 `HTTP 400: The '<model>' model is not supported when using Codex with a ChatGPT account.`）。`next/plugins/codex/manifest.json`（`0.9.7`）将 `gpt-5.6-terra` 与 `gpt-5.5` 从 `codex_oauth` 与 `codex_device` 的 `defaultModels` 中移除（保留 10 个受支持默认模型：`gpt-6.3-astra`、`gpt-6.2-astra`、`gpt-6.2-sol`、`gpt-6.1-sol`、`gpt-6.1-terra`、`gpt-6-astra`、`gpt-6-sol`、`gpt-6-luna`、`gpt-5.6-luna`、`gpt-image-2`）；`codex-hub` Web 管理台测模型预设目录（`codex-hub/web/src/utils/models.ts` `OFFICIAL_CHAT_MODELS`）同步移除 `gpt-5.6-terra`、`gpt-5.5` 与 `gpt-5.4`。

- **账号启停只由 `sup2api` 管理**：
  - 起因：`sup2api` 里禁用的账号，状态会同步成 `codex-hub` 的 `disabled`，随后连模型测试也在 `codex-hub` 本地被 `403 account_disabled` 拒绝，看不到上游的真实结果。
  - 插件（`events.go`、`hub_sync.go`）：清单不再订阅 `account.status_changed`；`account.created` 只推送 `name` 和非空 `proxy_url`；`account.updated` 只处理 `name`、`proxy_id`/`proxy`，只改 `status` 时发送 0 次 `PATCH`。`account_disabled` 的专门处理（密钥校验、保存时核验、错误分类）一并删除，密钥校验遇到 `401`/`403` 统一返回 `invalid_account_key`。
  - `codex-hub`：删除 `disabled` 账号状态，迁移 `0003_remove_disabled_account_status.sql` 把存量 `disabled` 账号改为 `active` 并清空状态原因；`PATCH` 忽略 `status`、`status_reason`，不报错，所以旧版插件仍可配合使用；`GET /api/v1/overview` 去掉 `disabled` 字段；管理台编辑弹窗去掉账号状态下拉框，概览去掉“已禁用”统计，`active` 显示为“正常”。`auth_expired`、`rate_limited`、`error` 只是观测状态，不拦截请求，也不拦截模型测试；令牌到期时先实时续期，只有没有可用的访问令牌（令牌缺失，或已过期且续期被拒）时才返回授权错误。访问令牌到期前的提前续期被拒时，继续使用该令牌并保留会话状态，到期前不再用同一个 `refresh_token` 提前续期；到期后或上游返回 401 时照常实时续期。`auth_expired`、`error` 账号不做后台遥测驻留与定时续期；调用、用量查询或重置成功后状态恢复为 `active`。
  - 效果：客户端能否使用某个账号由 `sup2api` 的账号状态决定；在 `sup2api` 处于禁用或凭证失效状态的账号仍可测试，请求直达上游。直接使用 `cxh_ak_...` 单号密钥访问 `codex-hub` 的调用方不受 `sup2api` 状态约束，要停用请在 `codex-hub` 轮换密钥或删除账号。

- **界面文案**：插件设置页（`ui/native/src/messages.ts`）和 `manifest.json` 的说明不再出现底层实现用语和请求头、字段名，统一用“会话”表述：分组名“客户端会话与连接”，`telemetry_enabled` 开关显示为“客户端在线会话保持”，说明写明开、关后的效果（包括开启时会在后台向上游上报客户端活动）。`messages.spec.ts` 检查两种语言的全部文案。JSON 字段名、i18n 键名、`data-testid` 和行为都不变。
- **`PUT /api/v1/settings` 的别名规则**：`persona.ParseAndValidateSettings` 是唯一做归一化的地方（引擎与 HTTP 层的同名转发函数已删除，启动、`PUT`、从库里重新加载都直接走它）。`configured_*`、`default_*` 和 `native_websocket_enabled` 只在请求里没有对应的正式字段时才取用，随后一律删除；正式字段显式为空串 `""` 表示恢复内置默认身份，不会被同一请求里回显的值覆盖。因此 `GET` 的响应可以整份 `PUT` 回去。
- **接口说明（直接调用 `/api/v1/settings` 的程序请注意）**：`GET` 返回的 `originator`、`user_agent`（以及 `default_*`）是**生效值**，`configured_originator`、`configured_user_agent` 才是管理员配置的值，没有自定义时是空串 `""`，表示“跟随默认”。要保留“跟随默认”，`PUT` 时应把 `configured_*` 的值填进 `originator`、`user_agent` 提交；把 `GET` 的响应原样 `PUT` 回去会成功，但会把当时的默认身份存成自定义值，以后内置默认变化时不再跟随。外层插件（`parseRemoteSettingsFromHubData`，`GET`/`PUT /hub/settings`）和 `codex-hub` 管理台都按 `configured_*` 读取，不受影响。
- **远程配置未加载时锁定（`CodexSettings.vue`）**：`GET /hub/settings` 失败、返回 `reachable: false` 或响应里没有设置字段时，表单里只有默认值，因此锁定远程两组设置，保存只写 `hub_base_url`、`hub_api_key`，不发 `PUT /hub/settings`；保存后重新读取，成功才解锁。服务地址改动后同样锁定，避免把旧服务的值写到新服务。远程 `PUT` 失败或返回 `reachable: false` 时 `save()` 失败，保留未保存的修改，并提示“连接信息已保存，但远程配置未保存”。
- **双语报错的显示**：插件界面用 `ui/native/src/bilingual.ts` 从 `English / 中文: 细节` 中取当前语言的一侧。该文件是 `codex-hub/web/src/i18n/bilingual.ts` 的副本，`bilingual.spec.ts` 检查两份代码一致，改动时两边一起改。常驻的错误保存原始值，切换语言后随之更新；字段下方的校验错误要重新保存或校验后才更新。
- **授权与代理报错**：`codex-hub` 授权流程（浏览器登录、设备码，含轮询失败的 `message`）、用量重置和代理地址校验的错误都写成 `English / 中文`，中文写明具体原因；上游的状态码和细节接在后面（`English / 中文: status 500: …`），已去除令牌、授权码和代理密码。

## 74. `codex-hub` 服务等级按官方模型目录校验（2026-12-28；改 `codex-hub`，`codex` 插件 0.9.7 只改 `X-Codex-Hub-WS-Init` 种子里 `service_tier` 的写法，核心不变）

**依据**：官方 `rust-v0.180.0` 的 `ModelInfo::supports_service_tier`（`codex-rs/protocol/src/openai_models.rs`）：`flex` 总是支持，其他等级必须出现在该模型的 `service_tiers`（`codex-rs/models-manager/models.json`）。目录里 `gpt-daybreak-blue-latest`、`gpt-daybreak-red-latest` 没有声明任何等级，其余 13 个模型只声明 `priority`。

这份 `models.json` 只是客户端自带的目录；登录后的官方客户端还会使用服务端下发的目录。OpenAI 官方文档（2026-12-28 核对）写明支持 `ultrafast` 的是 4 个模型：`gpt-6.2-sol`、`gpt-6.2-astra`、`gpt-6-astra`、`gpt-6.1-sol`；`gpt-6.3-astra` 明确不支持。来源：[API 指南](https://developers.openai.com/api/docs/guides/ultrafast-mode)、[ChatGPT/Codex 速度说明](https://learn.chatgpt.com/docs/agent-configuration/speed)、[帮助中心](https://help.openai.com/en/articles/20001516-managing-usage-with-gpt-6-astra-in-chatgpt-and-codex)。

**数据与判断函数**：自带目录的等级写在各 profile 的 `ServiceTiers`（`wiredisguise/model_catalog.go`），服务端目录多出的等级只写在 `serverCatalogTiers`（`wiredisguise/service_tier.go`，按归一后的模型名精确匹配），由 `ModelProfileFor` 合并。预检查（`InspectInbound`）和整形（`ShapeRequest`）都调用 `ResolveServiceTier`（`wiredisguise/service_tier.go`）。以后官方再给某个模型开放 `ultrafast`，只改 `serverCatalogTiers`。源码对照测试要求每个模型的等级恰好等于自带目录加 `serverCatalogTiers`。

| 请求里的 `service_tier` | 处理 |
|---|---|
| 缺省、`null`、空串、`default`、`auto` | 不发送 |
| `flex` | 原样发送 |
| `fast`、`priority` | 模型支持时发送 `priority`，否则 400 |
| `ultrafast` | 上述 4 个模型发送 `ultrafast`，其他模型 400 |
| 其他字符串 | 400 |
| 非字符串 | 400 |

- 比较时忽略大小写和首尾空白。发送的等级同时写进请求体和 `x-codex-routing-hint`（`model=<model>;tier=<tier>`）。
- Guardian 审查请求保持官方行为：不带等级，也不报错。
- 目录外的明确旧模型（`gpt-5`、`gpt-5-*`、`gpt-5.1`–`gpt-5.4`、`o1`/`o3`/`o4`、`gpt-4`、`gpt-3.5` 等）：`fast`、`priority`、`ultrafast` 都返回 400。
- 未知的新模型，以及只命中前缀规则的新系列变体（如 `gpt-6.2-xxx`）：放行 `priority`，`ultrafast` 返回 400。
- 套餐限制（例如 Pro $200 只能在 `gpt-6.2-sol` 上用 `ultrafast`）不在本地判断，请求照常发给上游，由上游答复。
- 入站 `x-codex-routing-hint` 里的等级一律忽略。没有首帧可用的 WebSocket 握手只从这个头里取 `model` 段（`engine/ws_handshake_seed.go`）。

**HTTP 400**：错误类型是 `RequestParamError`（gRPC `InvalidArgument`），消息只有英文，不经 `ensureBilingual`：

```json
{"error":{"message":"Model 'gpt-6-sol' does not support service_tier 'ultrafast'. Supported service tiers: priority (fast), flex.","type":"invalid_request_error","param":"service_tier","code":"unsupported_service_tier"}}
```

类型不对时 `code` 是 `invalid_type`；请求体里重复出现 `service_tier` 时是 `duplicate_parameter`。支持与否按映射后的上游模型判断。判断在分配会话槽位和访问 Responses 上游之前完成，不写 `last_error`，不改账号状态。

**WebSocket**：不支持的等级只拒绝这一轮，回一条 `{"type":"error","status":400,"error":{…}}` 事件（`error` 内容同上），连接保持打开，下一条 `response.create` 照常处理。

- 等级由每一条 `response.create` 自己的 `service_tier` 决定，不从握手或上一条继承：没带就按标准速度，再带就恢复。`generate: false` 的预热帧同样保留等级。
- 上游已连接（后续轮次，或种子里看不出问题的首帧）：这一帧不发往上游，上一轮的 `x-codex-turn-state` 不受影响。
- 上游未连接（直连首帧，或 `X-Codex-Hub-WS-Init` 里的等级不支持）：先完成与下游的升级，不连上游，由首个可以执行的轮次再建立上游连接。等待有截止时间：首帧超时（默认 15 秒）内要有首帧，每拒绝一轮重新给一个首帧超时，从升级起总共不超过 4 个首帧超时；取消事件不延长。到时以关闭码 1013 结束，核心在下一轮重新连接，不影响账号。
- 预初始化握手成功后首个真实轮次被拒：握手预留的轮次、`x-codex-turn-state` 和握手头里的模型映射随之作废，后面的帧按普通新轮处理。只有预热帧被拒时，模型映射留给真实首轮。
- 插件的种子保留 `service_tier` 的原始类型；过长的值、对象和数组写成 `0`，hub 照样在连接上游前判为无效。
- `X-Codex-Hub-WS-Init` 的等级不支持时不以 HTTP 400 拒绝握手：核心启用失败策略后，握手被拒只会告诉客户端 `upstream returned HTTP 400`，原因会丢；`error` 事件则原样转给客户端，不换号、不冷却账号。

## 75. `codex-hub` 单二进制内嵌 `sub2api-codex-cli`，删除 Go 直连代码（2026-12-29；只改 `codex-hub`，`codex` 插件与核心不变，无迁移）

契约见 CONTRACTS §177.3“上游传输只走 `sub2api-codex-cli`”，这里写实现和测试。

**删除直连**：`internal/bridge` 的 `direct.go`、`direct_http.go`、`netguard.go` 连同 `Mode`、`BridgeActive`、`ForceDirect`、`AllowDirectFallback` 一起删除。引擎里“桥没启用”的分支（去掉 WebSocket 观测字段、本地记录 Cookie 和 2xx 限额头、不预留 WebSocket 名额等）恒不成立，一并删除：成功响应的限额头和全部 `Set-Cookie` 都来自桥的 `wire_tap`。

**内嵌与解包（`internal/clibin`）**：二进制以 `string` 嵌入，留在只读段，读取时分块流式计算，不整块复制到堆上。解包先写同目录的 `.tmp-*`，`chmod`、`fsync` 后 `rename` 覆盖，正在运行的旧文件不受影响。旧版本目录和超过 10 分钟的残留临时文件只在新子进程就绪后清理，清理失败只记 warn。`cli/` 和版本目录的权限固定为 `0700`，已存在的宽松权限会被收紧。`CODEX_HUB_STATE_DIR` 由单个实例独占，不能多个实例共用：一个实例会清掉另一个实例的版本目录。

**子进程监管（`internal/bridge`）**：
- 启动日志 `sub2api-codex-cli started` 带 `source`（`embedded` / `explicit`）、`path`、`sha256`、`version`。
- 启动遇到 `ETXTBSY` 最多重试 3 次，每次间隔 20 毫秒。文件有执行权限却返回 `EACCES`/`EPERM` 时，错误提示状态目录可能挂载了 `noexec`；文件存在却返回 `ENOENT` 时，提示 ELF 加载器或 glibc 不兼容。
- 不使用 `Pdeathsig`：它在创建子进程的线程退出时触发，Go 回收线程会误杀子进程。`codex-hub` 异常退出时，子进程靠 stdin EOF 退出。

**构建**：先构建 Rust 二进制并放到内嵌路径，再编译。镜像由 `next/hubs/codex/Dockerfile` 完成同样的步骤。

```sh
cd next/codex-cli && cargo build --release --locked
install -Dm0755 target/release/sub2api-codex-cli ../hubs/codex/internal/clibin/bin/linux-amd64/sub2api-codex-cli
cd ../hubs/codex && GOWORK=off CGO_ENABLED=0 go build -tags embedcli -o codex-hub ./cmd/codex-hub
```

Rust 二进制动态链接构建机的 glibc。要在 Debian Bookworm（glibc 2.36）的宿主机或容器上运行，就用 `next/hubs/codex/Dockerfile` 的 `--target codex-hub-bin` 导出，或在 Bookworm 环境里构建。在 glibc 更高的机器（如 Trixie，2.41）上直接编译，放到 Bookworm 上可能启动失败，报 `GLIBC_2.39 not found` 之类的错误。

不带 tag 的构建照常可用，只是运行时必须设置 `CODEX_HUB_CLI_BIN`。

**测试**：
- `internal/bridge/bridgetest` 是桥协议的 Go 替身，只给测试用（守卫禁止生产代码引用）。引擎和 HTTP 层测试都经它走真实的桥协议。它和 Rust 桥一样不保存 Cookie，只经 `wire_tap` 上报；不模拟 TLS 指纹、网络安全策略、请求压缩和逐流的 `turn_started`/`turn_done`。
- `bridgetest/fakecli` 是同一替身的可执行文件。`server` 的 `TestCodexRealHub*` 把它传给 `CODEX_HUB_CLI_BIN`，不装 Rust 也能测到真实的子进程监管和 Unix socket。
- 真 Rust 联测以 `TestEmbedded` 开头，需要先放好内嵌二进制：`GOWORK=off go test -tags embedcli -race -count=1 -v ./internal/clibin ./internal/bridge -run '^TestEmbedded'`。

**修复 `x-codex-turn-state` 跨轮次回放**：测试改走桥协议后暴露出两处以前被直连模式掩盖的问题。
- 没有会话标识的调用方在同一线程上开始新的用户轮次后，该轮的工具续步会带上前一轮的 turn state。现在用户轮次锚点变化时先清空再决定是否回放，续步也不例外（`mutatePreparedThreadMeta`）。
- 预初始化握手的首轮被本地拒绝后，握手返回的 turn state 仍留在线程记录里，会被下一个工具续步带出。现在随被拒的轮次一起清除（`DiscardRefusedTurn`）。

**修复轮次记录的数据竞争**：处理桥观测的 worker 会在锁外读取轮次记录，请求协程同时可能改写或清零它。现在 `TurnRecordStore.Lookup` 在锁内返回一份副本，不再交出内部指针；另一轮次的 `turn_done` 也不会再清掉当前轮次的凭据。

## 76. 0.9.8：`codex-hub` 迁到 `next/hubs/codex`，插件与服务接入共用底座（2026-12-29；未发布；需核心 ≥0.3.31，`hostCompat: ">=0.3.31 <0.4.0"` 与宿主权限不变，无迁移）

共用模块的契约见 CONTRACTS §179，这里写 Codex 一侧的变化。

### 76.1 `codex-hub`

- **位置**：`next/plugins/codex/codex-hub` 整体移到 `next/hubs/codex`，Go 模块名随之改变。镜像和二进制改用 `next/hubs/codex/Dockerfile` 构建，构建上下文仍是 `next/`。
- **接入底座**：加密、数据库基础表、Valkey、鉴权、网关签名、WebSocket 会话登记、进程生命周期、传输桥客户端和二进制解包改用 `next/subhub`；管理台的框架、登录页、密钥页和主题改用 `@subhub/web-kit`。Codex 专有的引擎（`internal/engine`）、账号字段、接口和页面留在本模块。
- **存量数据不变**：表结构、迁移文件、密文 AAD、Valkey 键、密钥前缀、请求头、环境变量和设置接口的响应都与 0.9.7 相同，直接换二进制即可。它们集中写在 `internal/identity` 的 `CodexIdentity`，由 `compat_golden_test.go` 对照 0.9.7 写出的 `testdata/codex_hub_0.9.7.json` 检查。
- **网关签名**：同时接受 v1（0.9.7 及更早的插件）和 v2（0.9.8 起，另外覆盖用户 ID 与 API Key ID）。
- **代理返回的 HTML 403**：上游以 403 返回 HTML 页面，说明是代理或边缘网关拦截，不是 OpenAI 对账号的结论。各入口的处理：
  - `/v1/responses`、预初始化的 WebSocket 握手、单号用量查询和管理端 `refresh-usage` 返回 `502`，`error.code` 为 `proxy_error`，不带原页面和它的响应头；
  - 直连 WebSocket 返回 `status: 502`、`error.code: "proxy_error"` 的 `error` 事件；
  - `POST /api/v1/accounts/:id/test` 仍返回 HTTP 200，结果为 `ok: false`、`status_code: 502`、`error_code: "proxy_error"`，HTTP、WebSocket 和生图三种测试相同；
  - 账号状态不变，不会改成 `auth_expired`。JSON 格式的 403 照旧原样返回。

- **断流**：上游没有发完就断开流式回答时，补一个 `event: error`（`upstream_bad_gateway`）并中断连接。
- **部分设置**：`PUT /api/v1/settings` 只改提交的字段，其余保持原值。
- **出站地址规则**：`net_policy.rs` 移到两个传输桥共用的 `next/subhub/rust-net-policy`，规则不变。
- **`kvstore`** 仍在本模块（`internal/kvstore`），不属于共用底座。

### 76.2 插件 `codex` 0.9.8

- **共用客户端**：连接、账号绑定、事件同步、授权会话、连接测试、缓存和签名改用 `next/subhub-client`；界面的双语文案与列表缓存改用 `next/subhub/plugin-ui`。请求同时带 v1、v2 签名，用户、API Key 和探针请求头由插件写定，客户端和运营方的请求头覆盖改不了它们。远端设置的缓存由 15 秒改为 5 秒。
- **错误裁决**：先由 `classifyCodexError` 处理 OpenAI 自己的错误（WebSocket 会话错误、模型不存在、用量窗口用满、Credits、自动重置护盾等），其余标准错误交给共用的 `Classifier`（对照表见 CONTRACTS §179.3）：
  - 授权被拒、账号密钥无效、封禁、待验证会真正自动禁用账号，并带解除时间；
  - 单个模型的额度用尽只停用这个账号的这个模型，其他模型继续使用；
  - 代理故障冷却 1 分钟，连续发生时逐次延长到 30 分钟，不计为账号的失败；5xx 最多冷却 10 分钟，普通限流最多 1 小时；
  - 流式回答中途的错误事件（`error`、`response.failed`）同样会停用或冷却账号；错误体或错误帧被截断时，仍能识别已完整出现的错误码和重置时间。
- **自动恢复**：禁用原因以 `Codex ` 开头的（授权失效、密钥被拒、额度用尽），`codex-hub` 重新查到正常用量后恢复；封禁和待验证不会因查到用量而恢复。换了新凭证后，因旧凭证被禁用的账号自动恢复，额度用尽的除外。
- **唯一保留的专用信号**：`codex-hub` 正在执行自动重置时，429 仍带 `X-Codex-Hub-Rate-Limit-Shield: auto_reset_inflight`（流内为 `codex_hub_rate_limit_shield`），插件据此只冷却 15 秒并刷新用量。这是第 65 节的既有行为，不属于共用契约，新的 Hub 不使用。
- **待处理事项徽标**：封禁、待验证和代理被拒由 `POST /issue/summary`（`codex:view`）提供，账号列表用 `CodexIssueBadge` 显示，附验证或申诉链接。
- **代理被拒**：`codex-hub` 不接受账号的代理时，账号停止转发，换成可用的代理后自动恢复（CONTRACTS §179.4）。
- **只改部分设置**：调用设置接口只提交部分字段时，其余字段保持原值，不再变回默认值；旧版 `codex-hub` 由插件先读取现值再补全。

### 76.3 升级与回退

插件和 `codex-hub` 可以按任意顺序升级或回退：0.9.8 插件同时发两种签名，旧 `codex-hub` 只读 v1；新 `codex-hub` 两种都认。更早版本升级时仍按第 73 节先升 `codex-hub`（迁移 `0003`）。

### 76.4 测试

- `next/hubs/codex`：`compat_golden_test.go`（存量兼容）、`internal/httpapi/proxy_html403_test.go`（HTML 403 的全部入口）、`broken_stream_test.go`（断流）、`settings_partial_test.go`（部分设置）。
- 核心：`TestCodexRealHubTwoNodeConvergenceAndLifecycleSyncE2E` 从 `next/hubs/codex` 编译真实的 `codex-hub`，与两个核心节点联测；`TestCodexEndToEndHubAdapter` 检查内置插件版本为 0.9.8；`TestCodexRealHubFaultsTwoNodeE2E` 测代理被拒、断流和线上请求头。`CODEX_E2E_EMBEDDED_HUB_BIN` 指向 `-tags embedcli` 构建的 `codex-hub` 时，改用内嵌的真实 `sub2api-codex-cli`。
- CI 用 `.github/next-ci/next-check-hubs.sh` 检查全部 `next/hubs/*`，`internal/store`、`internal/httpapi` 不允许 SKIP。

## 77. 0.9.9：代理实测、去掉连接代理前的额外 DNS 查询、新账号默认 Linux CLI 身份（未发布；需核心 ≥0.3.34，`hostCompat: ">=0.3.34 <0.4.0"`，宿主权限不变，无迁移）

共用约定见 CONTRACTS §179.7，这里写 Codex 一侧的变化。

### 77.1 `sub2api-codex-cli` 与 `codex-hub`

- **去掉连接代理前的额外 DNS 查询**：以前经代理发 HTTP 或建 WebSocket 之前，会先在宿主机查一次目标域名；现在这一步只按域名做静态检查。`socks5://` 与 `socks5h://` 严格按用户配置使用，不互相改写：HTTP 走 `socks5h://` 时由代理解析目标域名，走 `socks5://` 时由 `reqwest` 在本机解析并检查地址；WebSocket 用的官方 `tokio-tungstenite` 对两种协议都把域名交给代理。希望宿主机 DNS 看不到上游域名时，请把代理配置成 `socks5h://`。没有代理的账号仍在本机解析，并检查解析结果。
- **新账号默认 Linux CLI**：新授权或导入的账号没有选择客户端身份、全局设置也没有指定 `user_agent` 或 `originator` 时，写入官方 Linux CLI（`codex-tui`）的 User-Agent，发行版由 `installation_id` 确定，同一账号始终相同；传输走静态 OpenSSL HTTP/1.1。已有账号不变，没有单独设置的继续使用 `MacOS · Desktop`。
- **后台遥测核对代理**：排队期间账号换了代理时，不带旧代理下得到的 Cookie。
- **`require_proxy`**（全局设置，默认关闭）：开启后，没有代理的账号不发出任何请求，返回 `400 proxy_required`，不影响账号状态；清除账号代理和导入没有代理的账号也返回这个错误。
- **`POST /api/v1/proxies/test`**：由 `sub2api-codex-cli` 经待测代理访问 OpenAI 官方端点，不带登录信息，区分官方 JSON 回答、Cloudflare 拦截和代理不可用。管理台的账号弹窗有“测试代理”按钮。

### 77.2 插件 `codex` 0.9.9

- 两种账号类型在清单里声明 `proxyTest: true`，插件实现 `PlatformService.TestProxy`：`sup2api` 账号弹窗里已选和新粘贴的代理，经核心接口 `POST /api/v1/account-types/codex/:type/proxy/test` 交给插件，再由 `codex-hub` 实测。插件没有自己的测试路由，也不需要 `codex:manage` 权限。
- 账号的代理被 `codex-hub` 拒绝期间，账号测试和刷新额度直接报错，不再经旧代理得到成功结果。
- 新建或编辑账号时先经代理授权、保存前改为不用代理的，`codex-hub` 上授权用的代理会一并清除；只绑定密钥的账号保留 `codex-hub` 上已有的代理。

### 77.3 升级与回退

- **先升级核心到 0.3.34，再升级插件**；核心要回退到更低版本时，先把插件降回 0.9.8。
- 插件和 `codex-hub` 可以按任意顺序升级或回退。旧 `codex-hub` 没有代理测试接口，点“测试代理”会提示先升级。

## 78. 0.9.10：`local_capacity` 的状态码对齐为 503（未发布；`hostCompat: ">=0.3.34 <0.4.0"`，宿主权限不变，无迁移）

- `codex-hub` 的在途请求体预算不足时回 `503 local_capacity`，但共用客户端 `next/subhub-client` 与核心的错误码表把 `local_capacity` 登记成 426，流内没有状态码的错误帧因此被回成 426。现在两处都是 503；`local_ws_capacity`、`websocket_disabled` 仍是 426。
- 对账号的处理不变：换号，不冷却、不停用，不计为账号失败。
- 插件自身逻辑没有改动，只因共用客户端变化而升版本。插件、核心和 `codex-hub` 可以按任意顺序升级或回退。

## 79. 0.9.11：单客户端全场景特征收敛与遥测对账加固（未发布；`hostCompat: ">=0.3.34 <0.4.0"`，宿主权限不变，无迁移）

围绕单账号单客户端运行时自洽性，完成以下 4 项架构定稿与跨跳修复（无核心、插件或 Hub 数据库迁移）：

### 79.1 客户端身份全平台可选与默认 30 组 `Linux · CLI` 确定性派生

- **保留全平台自由可选**：`sup2api` `codex` 插件原生界面与 `codex-hub` 管理台完整保留 `Linux · CLI`、`MacOS · CLI`、`Windows · CLI`、`MacOS · Desktop`、`Windows · Desktop` 及自定义 `User-Agent` 选项；管理员在全局或单账号显式配置的任何身份原样生效，并由 `sub2api-codex-cli` 按 OS 家族双栈联动（Linux 走静态 OpenSSL HTTP/1.1，macOS/Windows 走 `rustls 0.23.46` HTTP/2）。
- **未显式指定时默认走 `Linux · CLI`**：全局与单账号均未手动指定客户端身份时，`Credentials.ResolveAgent` 按账号 `installation_id` 从 30 组官方真实 `Linux · CLI`（`codex-tui/0.180.0`，6 发行版 × 5 终端）确定性派生稳定的专属身份，分散多账号默认 UA（30 组确定性派生）并消除授权后保存跳变；存量空 UA 账号在请求准备前检测到 `PersonaHash` 变更时自动前置清场旧 Cookie、会话槽位与线程状态（保留同号 `cli:enc` 密文环）；同时修复保存未改动身份的账号表单时误发身份清场覆盖，并在薄插件 `persona.ResolveAgent` 仅显式指定 `originator` 时保证 `Originator` 与 `User-Agent` 成套自洽。

### 79.2 网关内置粘性规则 `openai-prompt-cache-key` 与 `claude-code-session` 4 小时会话粒度收敛

- **`openai-prompt-cache-key`**（核心 `0.3.36`，`next/sdk/platforms/openai.json`）：
  - `match.protocols` 扩展为 `["openai.chat", "openai.responses", "openai.responses_ws", "openai.images"]`；
  - `ttlSeconds` 由 `3600`（1 小时）提升至 `14400`（4 小时），与 `codex-hub` 会话存活窗口对齐；
  - 严守 CONTRACTS §169 会话粒度契约，`keySources` 严格保留 9 项会话/父线程级键源：置顶父线程键 `header:x-codex-parent-thread-id`、`body:client_metadata.x-codex-parent-thread-id`（保证原生 `collab_spawn` 子代理与 `Guardian` 审查请求命中父线程所在账号），其后依次为 `body:prompt_cache_key`、连字符 `header:session-id` / `header:thread-id`（覆盖裸 `generate: false` prewarm WebSocket 重连）、`header:session_id`、`header:conversation_id`、`header:x-session-id` 与 `header:x-codex-image-turn-id`（不含低基数用户级 `body:metadata.user_id` 与 `body:user`，避免同一用户不同对话串线到同一会话槽与 `prompt_cache_key`）。
- **`claude-code-session`**（`next/sdk/platforms/anthropic.json`）：`ttlSeconds` 同步提升至 `14400`，键源依次为 `body:metadata.user_id`、`header:x-claude-code-session-id`、`header:x-session-id`、`header:session_id`。未手工定制的内置规则由核心启动时 `SyncBuiltinDefaults` 自动同步生效。

### 79.3 `IsProbe` 跨薄插件传递、只读探针槽位与 `TestProxy` 免鉴权探测

- **薄插件 `IsProbe` 签名透传**：`codex 0.9.11` 识别 `modelcheck` 等探针请求元数据并在 `ApplyGatewayHeaders` 签发 `X-Codex-Hub-Is-Probe: 1`，`codex-hub` 数据面入口在回填 `APIKeyID` 前完整保留探针标志。
- **非驱逐只读探针槽位**：`IsProbe` 与管理台 `TestAccount` 请求只读借用专用探测槽位（绝不驱逐真实用户的 4 个 `SessionSlots`），自动补齐与当前账号 Persona 匹配的最小合法上下文骨架（`<environment_context>`），并在开启遥测时闭环发出自洽的单步线程初始化与轮次事件。
- **`TestProxy` 免鉴权公共探测**：代理连通性测试停止无令牌请求受保护的 `/backend-api/wham/usage`，改为经 `sub2api-codex-cli` 免鉴权请求 `https://chatgpt.com/cdn-cgi/trace` 验证代理链路与 Cloudflare 边缘可达性（不携带登录凭证或私有业务头，不写账号 Cookie 罐）。

### 79.4 `simstate` 会话池保号、防洗槽、父子谱系与生图会话复用

- **4 槽 LRU 驱逐保留 4h `SessionRoutes`**：空闲 `SessionSlot` 被 LRU 驱逐时不再连带删除 `SessionRoutes` 路由映射，会话在 4 小时有效期内回归续聊时沿用同一个出站 `thread-id`，根治连续对话中途 `thread_id` 二次重铸。
- **单轮散射防洗槽与并发边界**：无外部会话标识且无历史的单轮请求复用带短冷却保护的共享瞬态槽，防止高频洗槽；`resolveUserRootTurn` 尊重 5 槽根轮次池复用；单号超过 4 个并发会话时不强制触发网关换号。
- **废除跨号幽灵父线程与伪造 `collab_spawn`**：子代理或 Guardian 因故障转移落到不存在父线程的目标账号时，`assignSubagentSession` 不再凭空铸造早 1ms 的假父线程，而是剥离孤儿父引用降级为普通独立会话；非原生 Codex 会话统一按通用的 `(会话键 + 首轮上下文锚点)` 自然隔离不同对话与并发子任务（作为独立普通用户窗口会话 `thread_source: "user"`），不做英文提示词短语子代理嗅探，亦不再伪造 `x-openai-subagent: collab_spawn` 与 `x-codex-parent-thread-id`，避免冲撞父槽挂起的 `PendingTurn`。
- **生图端点主会话谱系复用**：清单 `passHeaders` 透传 `x-codex-image-turn-id`，`/v1/images/{generations,edits}` 读取入站 `x-codex-image-turn-id` 与 `x-codex-turn-metadata`，在相同 `CallerScope` 下还原复用主会话出站 `thread-id` 与 `turn-id`，并闭合生图/改图遥测。

### 79.5 `wiredisguise` 客户端无关保守清洗、头体自洽与历史恢复状态机

- **客户端无关保守清洗边界**：保持入站/出站原传输映射（不做入站 HTTP 到上游 WebSocket 的跨协议升维），不向普通 API 或第三方 Agent 请求注入伪造的官方 `model.base_instructions` 系统提示词，不篡改下游用户本机 `<cwd>` / `<shell>`；严格遵循客户端无关原则，**不做针对特定第三方客户端的正文品牌字符串改写或英文提示词短语子代理嗅探**（仅清理协议层 `x-anthropic-billing-header:` 脏行与媒体标签本地 `path` 属性）；薄插件 `X-Codex-Hub-WS-Init` 与 Hub 统一按通用会话键与跳过瞬态合成上下文块后的结构化首轮锚点提取有界会话种子（`<= 2500B`）。
- **头体工作区与沙箱策略自洽**：`turn_metadata` 根据 `input[]` 是否携带项目工作区线索动态输出 `workspace_kind`（`"project"` / `"projectless"`）并跨模块同步至后台 `codex_turn_event`，同时在下游 `<permissions>` / `<filesystem>` 明确声明 `danger-full-access` 或 `read-only` 时同步对齐 `x-codex-turn-metadata.sandbox_mode` 与遥测策略字段。
- **历史恢复模式与单调 UUIDv7 时间戳**：携带历史消息（`HasHistory`）进入新槽位时自动升格为 `cold_resume` / `supplied_history`（Analytics 统一映射为 `"resumed"`，且允许存活槽接受原生 `cold_resume` 演进并补发初始化事件）；恢复态下历史消息按 `create_time` 或相对单调序列生成历史 UUIDv7，不再把多轮历史时间戳拍扁到同一毫秒。

### 79.6 `bgtelemetry` 与 `sub2api-codex-cli` 遥测闭环加固

- **辅助请求、动态工具与压缩轮次修正**：`ingest_complete` 将 `(isAux && failed)` 修正为 `isAux`（根除 `thread_title` 与借用辅助请求发出无 `thread_initialized` 的孤儿 `codex_turn_event`，`thread_title` 保持单键 `{"thread_source":"thread_title"}`）；外源动态工具多步循环按单步折叠闭合或同步过滤非官方工具暴露，消解 `sampling_request_count > 1`、`tool_blocking_ms > 0` 与 `total_tool_call_count == 0` 的计数悖论；修正独立 `/compact` 的 `isStandaloneCompact` 反转条件与压缩后活跃上下文 token 口径；补齐首帧前断流、单会话挂起超时 `interrupted` 回收与停机排空的终态事件，以及当轮模型切换时的 `MultiAgentVersion` 跟随。
- **进程驻留休眠与到期轮换对称**：15 分钟空闲休眠仅休眠后台协程，不再重置 `ProcessStartRecorded`（避免每 15 分钟重报 `codex.process.start`）；满 `6h..10h` 进程驻留期轮换时先 flush 残余 OTLP 分片，再将存活会话转为 `cold_resume`。
- **WebSocket 握手失败 `wire_tap` 观测与真实降级门控**：`sub2api-codex-cli` 在携带合法观测头（`x-sub2api-codex-obs-ctx` / `x-sub2api-codex-obs`）的上游 WebSocket 非 `101` HTTP 握手拒绝（如 `426 Upgrade Required`、`403`、`502` 等）时发射 `headers("ws", status)` + 唯一 1 条携带真实状态码、`duration_ms`、`connect_ms` 与错误摘要 `error_code` 的 `transport: "ws"` `turn_done` 失败观测（纯 TCP/TLS 建连失败发射单条 `turn_done("ws", 0)`，与 `101` 正常会话严格互斥），使 `codex-hub` 按 `ws_pending_key` / `turn_id` 关联去重准确记录单次 `codex.websocket.connect{success="false"}` 与 `connect.duration_ms`（并跳过未完成 `101` 握手的 `websocket.request` / `websocket.event`）；`codex.websocket.continuation` 移至 WS 实际建连/帧发送确认后记录；`codex.transport.fallback_to_http` 仅在真实传输降级（`426`、消息超限或流传输错误重试耗尽）时上报，WS 中途意外断连支持短窗口同 `turn_id` 重连合并防双终态。
- **冷启动有界预热与配对请求/指标补齐**：冷账号首次唤醒时首笔 `/codex/responses` 有界微等 `accounts/check` 预热 Cookie（超时平滑放行）；补齐 `codex.startup.phase.duration_ms`、`codex.mcp.startup_readiness`、`codex.startup_prewarm.*`、剥离失效推理项时的 `codex.responses.reasoning_items_removed` 与 Linux 沙箱门控评估计数；刷新 `/wham/usage` 时并发配对请求 `/wham/rate-limit-reset-credits`，`codex-tui` 冷启动补发 `/wham/workspace-messages`，`guardian_review` 子线程完成时在父线程补发 `codex_guardian_review` 事件并放行 `memory_consolidation` 子线程初始化遥测。
