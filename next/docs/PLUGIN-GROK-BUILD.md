# Grok Build：`grok_build` 插件与独立服务 `grok-hub`

`grok_build`（目录 `next/plugins/grok-build`，发布者 `sub2api`，现为 `0.4.2`，`hostCompat: ">=0.3.34 <0.4.0"`）是薄适配插件：声明账号类型、端点和界面，把请求交给独立部署的 `grok-hub`。`grok-hub`（源码 `next/hubs/grok`）负责 xAI Grok Build 订阅账号的授权、令牌保管与续期、会话、转发和额度查询，并内嵌托管传输 CLI `sub2api-grok-cli`（`next/grok-cli`，对齐 [`xai-org/grok-build`](https://github.com/xai-org/grok-build) `1.0.45`）。

第 1–4 节是现行部署与运维手册，第 5 节是独立 CLI（`sub2api-grok-cli`）用法；设计约定见 [CONTRACTS.md](CONTRACTS.md) §180（共用底座见 §179；0.3.x 插件内嵌传输桥与额度暂停的历史设计见 CONTRACTS §144、§159.8）。

## 1. 结构

```
客户端 → sup2api（选号、计费、协议转换）→ grok_build 插件
       → grok-hub（单实例，:18910）→ sub2api-grok-cli → xAI
```

| 归谁管 | 内容 |
|---|---|
| `sup2api` | 账号启用与禁用、调度、计费、账号名称和代理（变更时同步给 `grok-hub`） |
| `grok_build` 插件 | `grok-hub` 的地址和管理密钥；每个账号的单号密钥与 `grok-hub` 账号 ID |
| `grok-hub` | 令牌与续期、`agent_id`、客户端身份、对话槽位、额度记录、全局设置 |

`grok-hub` 没有“禁用”状态。它显示的 `active`、`rate_limited`、`auth_expired`、`error` 是最近一次上游结果，不会拦截请求或模型测试。

## 2. 部署 `grok-hub`

### 2.1 构建

构建上下文是 `next/`，只支持 linux/amd64：

```sh
# 镜像
docker build --build-arg REVISION=$(git rev-parse HEAD) -f next/hubs/grok/Dockerfile next/ -t grok-hub:latest
# 只导出单个二进制（宿主机直接运行，要求 glibc 不低于 2.36）
docker build --build-arg REVISION=$(git rev-parse HEAD) -f next/hubs/grok/Dockerfile next/ --target grok-hub-bin --output type=local,dest=out
```

### 2.2 环境变量

必填：

| 变量 | 说明 |
|---|---|
| `DATABASE_URL` | PostgreSQL 连接串 |
| `REDIS_URL` | Valkey 或 Redis，`redis://`、`rediss://`、`unix://` |
| `GROK_HUB_MASTER_KEY` | 加密令牌的主密钥：64 位十六进制、32 字节的 base64，或至少 16 个字符的口令。丢失或更换后已存的令牌无法解密 |
| `GROK_HUB_ADMIN_PASSWORD` | 管理台首个用户的密码，数据库里还没有用户时必填 |

可选：

| 变量 | 默认值 | 说明 |
|---|---|---|
| `GROK_HUB_LISTEN` | `:18910` | 监听地址 |
| `GROK_HUB_SCHEMA` | `grok_hub` | PostgreSQL 模式，不能用 `public` |
| `GROK_HUB_PG_MAX_CONNS` | `15` | 数据库连接数 |
| `GROK_HUB_REDIS_DB` | `1` | Valkey 库号；`-1` 使用 `REDIS_URL` 里的库 |
| `GROK_HUB_REDIS_PREFIX` | `gkhub:` | Valkey 键前缀 |
| `GROK_HUB_ADMIN_USERNAME` | `admin` | 管理台首个用户名 |
| `GROK_HUB_BOOTSTRAP_ADMIN_API_KEY` | 空 | 启动时写入的管理密钥（`gkh_adm_...`）；不设就在管理台创建 |
| `GROK_HUB_STATE_DIR` | 镜像内 `/app/state` | CLI 的解包目录，要能写、能执行；镜像以外的默认位置见 CONTRACTS §180.2 |
| `GROK_HUB_CLI_BIN` | 空 | 改用指定的 `sub2api-grok-cli`；空则用内嵌的 |
| `GROK_HUB_ALLOW_PRIVATE_PROXY` | `false` | 允许账号代理使用内网地址 |
| `GROK_HUB_ALLOW_PRIVATE` | `false` | 允许内网上游并放开 `base_url` 白名单，只用于测试或私有镜像 |
| `GROK_HUB_TRUSTED_PROXIES` | `127.0.0.1,::1` | 可信反向代理的 IP 或 CIDR；`none` 表示都不信任 |
| `GROK_HUB_MAX_BODY_MB` | `320` | 请求体上限（MiB） |
| `GROK_HUB_MAX_INFLIGHT_BODY_MB` | `0` | 全部在途请求体合计的上限（MiB），`0` 不限；超出回 `503`（CONTRACTS §179.1） |
| `GROK_HUB_LOG_LEVEL` | `info` | `debug`、`info`、`warn`、`error` |
| `GROK_HUB_IGNORE_SINGLETON_LEASE` | `false` | 跳过单实例检查，正常不要用 |
| `GROK_EXTRA_CA_BUNDLE` | 空 | 额外的根证书文件，由 `sub2api-grok-cli` 读取 |

`GROK_HUB_AUTH_BASE_URL`、`GROK_HUB_ACCOUNTS_BASE_URL`、`GROK_HUB_CLI_BASE_URL` 可以替换 xAI 的授权、网页登录和 API 地址，只用于测试或私有镜像。

### 2.3 运行

- 只能运行**一个实例**，不要做多副本。所有 `sup2api` 节点连接同一个 `grok-hub`。
- 启动时自动建模式并执行迁移 `0001_init.sql`。
- 健康检查是 `GET /healthz`，数据库、Valkey 或传输 CLI 不正常时返回 503；`revision` 是构建时的提交号，没传时为 `unknown`。
- 浏览器打开服务地址就是管理台，可以添加、编辑、测试账号，管理密钥和全局设置，支持中英文与亮暗主题。
- 对话用主密钥加密后保存在 Valkey，重启后保留。每个响应属于谁的记录保留 7 天，请求量大时要给 Valkey 和进程内存留出余量。

## 3. `grok_build` 0.4.x

### 3.1 连接配置

在插件设置里填写：

- **服务地址** `hub_base_url`，如 `http://127.0.0.1:18910`。地址在内网、局域网或本机时，每个 `sup2api` 节点都要设 `SUB2API_GATEWAY_ALLOW_PRIVATE_UPSTREAM=true`。
- **管理密钥** `hub_api_key`，即 `gkh_adm_...`，不能填单号密钥。

保存后点“测试连接”。连接成功后，同一页可以修改 `grok-hub` 的全局设置：默认 Base URL、客户端版本号、客户端标识、User-Agent、每账号对话槽位数（默认 4，0–64）、对话空闲时间（默认 240 分钟，5–1440）、提前续期令牌，以及 0.4.1 起的强制账号代理和允许 Web SSO 转换（都默认关闭）。这些设置保存在 `grok-hub`，插件不留副本。

“压缩对话请求”（`request_compression_enabled`，默认开）只在 `grok-hub` 管理台的全局设置里。它只影响不小于 64 KiB 的对话请求；怀疑压缩引起上游报错时可以关闭，立即生效。

### 3.2 添加账号

| 方式 | 账号类型 | 做法 |
|---|---|---|
| OAuth | `grok_oauth` | 打开 xAI 登录页，把回调地址 `http://127.0.0.1:<端口>/callback?...` 粘贴回来，端口每次随机，以浏览器地址栏为准；会话 30 分钟有效 |
| 设备码 | `grok_device` | 在浏览器输入验证码确认，页面自动检查结果；会话最长 15 分钟 |
| Web SSO（默认关闭） | `grok_sso` | 先在 `grok-hub` 设置里开启“允许 Web SSO 转换”，再粘贴 Grok 网页的 `sso` Cookie，`grok-hub` 用它完成一次授权，不保存 |
| 导入令牌 | `import`（仅 `grok-hub` 内） | 在 `grok-hub` 管理台粘贴已有令牌 |
| 直接绑定密钥 | 以上三种类型都可以 | `grok-hub` 上已有的账号，填它的 `gkh_ak_...` 即可 |

前四种都会在 `grok-hub` 上得到一个账号和一个单号密钥 `gkh_ak_...`。前三种和直接绑定可以在 `sup2api` 的账号表单里完成；用“导入令牌”建的账号，再到 `sup2api` 绑定它的密钥。

Web SSO 不是官方客户端的登录方式，没有开启时返回 `403 sso_disabled`，`grok-hub` 管理台也不显示这个标签页；建议使用 OAuth 或设备码。已有的 Web SSO 账号不受影响。

在 `sup2api` 授权时使用表单里选的代理。OAuth 和设备码可以选择授权 Team 团队工作区。`agent_id` 每个账号唯一，留空由 `grok-hub` 生成 UUID v5，已有的 UUID v4 继续可用；`base_url` 和客户端身份留空则跟随 `grok-hub` 的全局设置。

在 `sup2api` 删除账号会一并删除 `grok-hub` 上绑定的账号。

### 3.3 端点

| 平台 | `sup2api` 端点 | `grok-hub` 端点 |
|---|---|---|
| `openai` | `POST /v1/responses` | `/v1/responses` |
| | `POST /v1/chat/completions` | `/v1/chat/completions` |
| | `POST /v1/images/generations` | `/v1/images/generations` |
| | `POST /v1/images/edits` | `/v1/images/edits` |
| `grok_media` | `POST /grok/v1/videos/generations`、`/edits`、`/extensions` | `/v1/videos/generations`、`/edits`、`/extensions` |
| | `GET /grok/v1/videos/:id`（免费） | `/v1/videos/:id` |
| | `POST /grok/v1/tts`、`/grok/v1/stt` | `/v1/tts`、`/v1/stt` |

- `/grok/v1/stt` 除 JSON 外也接受 `multipart/form-data` 上传音频文件（核心 0.3.33 起），表单原样送到 xAI。其他端点只收 JSON。
- 语音端点不要求请求体带 `model`，默认按 `grok-voice` 计费。
- 建议开放的协议是 `anthropic.messages` 与 `gemini.generate`，由核心转换。
- `grok-hub` 的视频与语音端点也可以用 `/grok/v1/*` 访问；另有 `GET /v1/models`，供控制台拉取模型列表。
- 没有 WebSocket。

`grok-hub` 发给 xAI 的请求与官方客户端 `1.0.45` 一致，因此会改动请求（细节见 CONTRACTS §180.3、§180.4）：

- `/responses`：缺 `store` 时补 `false`；`prompt_cache_key` 改为该对话的 ID；`include` 补 `reasoning.encrypted_content`，`grok-4.6` 系列另补 `no_inline_citations`。
- 流式 `/chat/completions`：补 `stream_options.include_usage: true`。
- 发往 `cli-chat-proxy.grok.com` 的对话请求去掉官方客户端没有的字段：`user`、`service_tier`、`metadata`、`safety_identifier`、`prompt_cache_retention`、`prompt_cache_options`、`moderation`。
- 每个对话有一个 UUID v7，同时作为 `x-grok-conv-id` 和 `x-grok-session-id`，并派生出 `x-grok-conv-group-id`；模型测试每次用新的 ID。
- 图片、视频和语音默认发往 `https://api.x.ai/v1`，其余发往 `cli-chat-proxy.grok.com`。账号填了 `api.x.ai` 的地址时全部发往该地址。
- 不保存也不发送 Cookie。

### 3.4 管理路由

都在 `/api/v1/p/grok_build` 下。`GET /hub/settings` 与 `POST /issue/summary` 需要 `grok_build:view`，其余需要 `grok_build:manage`。

| 路由 | 用途 |
|---|---|
| `POST /hub/test` | 测试连接 |
| `GET`、`PUT /hub/settings` | 读写 `grok-hub` 的全局设置 |
| `POST /auth/oauth/start`、`/auth/oauth/exchange` | OAuth 授权 |
| `POST /auth/device/start`、`/auth/device/poll` | 设备码授权 |
| `POST /auth/sso/convert` | Web SSO 转换 |
| `POST /auth/key/verify` | 核验要绑定的单号密钥 |
| `POST /account/remote` | 读取账号在 `grok-hub` 上的参数 |
| `POST /account/import-legacy` | 导入一个 0.3.x 账号，返回要保存的新凭证 |
| `POST /issue/summary` | 账号列表的待处理事项徽标：封禁、待验证、代理被拒 |
| `POST /billing/probe` | 账号详情“额度与套餐”页的查询，包括月账单 |

### 3.5 错误与账号处理

`grok-hub` 只用标准 HTTP 错误说明原因，插件据此决定账号怎么处理。完整归类见 CONTRACTS §180.6，常见情况：

| 看到的错误 | 含义 | 账号 | 怎么办 |
|---|---|---|---|
| `502 proxy_error` | 代理连不上，或代理返回拦截页 | 冷却 1 分钟，连续发生逐次延长，最长 30 分钟 | 检查代理 |
| `400 proxy_required` | `grok-hub` 开启了强制账号代理，而账号没有代理，或要清除代理 | 不受影响 | 给账号设置代理，或关闭该设置 |
| 徽标显示“代理未同步” | `grok-hub` 不接受账号绑定的代理（如内网地址） | 停止转发，测试、刷新额度和拉取模型也会被拒绝，直到换成可用的代理 | 修正或更换代理，保存后自动恢复 |
| `400 content_policy_violation` | 内容被 xAI 拒绝 | 不受影响 | 调整请求内容 |
| `401 upstream_auth_rejected` | 登录已失效 | 停用 30 天 | 重新授权，保存后手动启用 |
| `403 account_banned` | 账号被 xAI 封禁 | 停用 365 天 | 向 xAI 申诉或更换账号 |
| `403 verification_required` | xAI 要求验证账号 | 停用 30 天 | 完成验证后手动启用 |
| `429 account_quota_exhausted` | 账号额度用尽 | 停用到额度重置 | 见 3.6 |
| `429 model_quota_exhausted` | 某个模型的额度用尽 | 只停该模型，到时恢复 | 换用其他模型 |
| `429 rate_limited` | 触发速率限制 | 冷却到 `Retry-After`，最长 1 小时；没给时间时 15 秒起，最长 5 分钟 | 无需处理 |

封禁、待验证和代理被拒会在账号列表显示徽标，点开可以看到原因和验证、申诉链接。流式回答中途才出现的错误，同样会立即停用或冷却账号。

重新授权同一个账号时单号密钥不变，插件看不出凭证已更新，所以停用要在账号列表手动启用。换绑到另一个单号密钥时，插件会自动解除旧凭证造成的停用。

### 3.6 额度

- 在账号列表点“刷新用量”查询当前周期的用量，不定时自动查询。每次只请求官方 CLI 也用的 `/v1/billing?format=credits`，月度金额保留上次查到的值。窗口按 xAI 的周期类型显示为周、月、日或本期额度。
- 额度用尽时，账号停用到额度重置，到时自动恢复。
- **中途充值**：刷新用量，查到低于 100% 就解除额度用尽的停用（`ACTION_CLEAR`）。管理员手动停用、封禁和授权失效不受影响。
- 账号详情的“额度与套餐”页显示套餐、月度用量和预付余额，不改变账号状态。只有在这一页点查询，或在 `grok-hub` 管理台点“更多 → 查询月账单”，才会另外请求月账单 `/v1/billing`。

### 3.7 代理

- 账号没有代理就直连；有代理时全部请求都走它，连不上就报错，不会改为直连。
- **代理协议按配置原样使用**：`socks5://` 与 `socks5h://` 不互相改写。`socks5h://` 由代理解析 xAI 域名，`socks5://` 由 `sub2api-grok-cli` 在本机解析并检查地址；0.4.0 及以前会把 `socks5://` 当成 `socks5h://`，希望继续由代理解析时，请把代理改成 `socks5h://`。
- **测试代理**：`sup2api` 的账号弹窗和 `grok-hub` 管理台的账号弹窗都有“测试代理”，由 `sub2api-grok-cli` 经该代理访问 xAI，不发送任何令牌。结果分为：可达（`reachable`）、边缘或网段被拒（`edge_blocked`：出口 IP 被 Cloudflare/WAF 质询拦截 `proxy_challenge_403`，或 xAI 拒绝该出口所在的网络 `restricted_network`）、代理不可用（`proxy_error`）、上游异常（`upstream_error`）、地址无效（`invalid_proxy`）。“代理”管理页的测试只检查当前网关节点的通用出网能力。
- **强制账号代理** `require_proxy`（默认关闭）：开启后没有代理的账号不能授权、转发或查询额度，也不能清除账号代理或导入没有代理的账号。
- 测试内网代理需要 `GROK_HUB_ALLOW_PRIVATE_PROXY=true`。

## 4. 从 0.3.x 升级

1. 部署 `grok-hub`（第 2 节），确认 `/healthz` 返回 200，取得管理密钥。
2. 把**所有** `sup2api` 节点先升级到核心 0.3.34（`grok_build` 0.4.0 只要 0.3.33），再升级到 `grok_build` 0.4.2。升级后，0.3.x 的账号在导入前不转发请求，建议安排在低峰。
3. 在插件设置里填写服务地址和管理密钥，测试连接。0.3.x 的客户端身份、槽位数等旧设置不会自动带过去，需要时在同一页重新填写。
4. 在设置页点“**一键同步至 Grok Hub**”。它逐个导入旧账号，保存新的单号密钥，并列出失败的账号和原因。也可以编辑单个账号，点“一键导入至 Grok Hub”后保存；不导入直接保存会被拒绝，并提示先一键导入或重新授权。
5. 对账号做一次模型测试。

注意：

- 同步可以重复执行：已导入的账号会跳过，失败的可以再试，不会重复建号，也不会用旧令牌覆盖 `grok-hub` 已续期的令牌。
- 提示 `409`、`agent_id` 已被占用，说明另一个 xAI 用户的账号在用同一个 `agent_id`。编辑没导入的那个账号，换一个 `agent_id`，再重新授权并保存。
- `agent_id`、名称和代理都会带到 `grok-hub`。
- 同一个 xAI 登录有多个本地账号时，只要 `agent_id` 不同，每个都会得到自己的 Hub 账号和单号密钥，删掉一个不影响另一个。
- 不要在还有节点运行 0.3.x 时导入：旧节点会继续续期同一个令牌，两边可能互相作废。
- 导入后回退到 0.3.x 时，账号里已没有旧令牌，需要重新授权。
- 导入失败并提示代理信息不完整时，先修正账号绑定的代理。
- **内网代理**：账号绑定的代理在内网、局域网或本机时，先给 `grok-hub` 设置 `GROK_HUB_ALLOW_PRIVATE_PROXY=true` 再导入。没有设置时 `grok-hub` 以 400 拒绝该代理；导入后才改绑内网代理的，账号会停止转发并显示“代理未同步”，换成 `grok-hub` 接受的代理后自动恢复。
- **默认值不再固定**：旧账号保存的 Base URL、客户端版本号、客户端标识等于官方默认值时，按未设置导入，以后跟随 `grok-hub` 的全局设置；自定义的值照常保留。
- **停用状态**：导入并保存后，0.3.x 因额度用尽（`Grok usage limit reached`）造成的停用自动解除，由下一次请求重新判断。0.3.x 因封禁或 401 造成的停用保留，确认账号可用（例如模型测试通过）后手动启用。管理员手动停用的账号不受影响。
- 令牌已失效的账号也能导入，但要重新授权才能使用。

与 0.3.x 不同的行为：

- **账号的 `header_override` 不再生效**：`grok-hub` 自己生成发往 xAI 的全部请求头，插件和客户端带来的头不会透传。`param_override`（请求体）和 `model_mapping` 照常有效。需要改客户端身份时，用账号的客户端版本号、标识和 User-Agent。
- **上游状态码经过归一化**：按 xAI 原状态码写的故障策略要改成右侧的状态码和错误码。

  | xAI 返回 | `grok-hub` 返回 |
  |---|---|
  | 402，或消费上限的 403、429 | `429 account_quota_exhausted` |
  | 403：HTML 或其他非 JSON | `502 proxy_error` |
  | 403：授权失效 | `401 upstream_auth_rejected`（先续期重发一次） |
  | 403：封禁、待验证 | `403 account_banned`、`403 verification_required` |
  | 403：其他 JSON | `400 content_policy_violation`，消息里带 xAI 的原始错误码 |
  | 407 | `502 proxy_error` |
  | 426 | `502 upstream_bad_gateway`，`Retry-After: 300` |
  | 429：单个模型额度、其他 | `429 model_quota_exhausted`、`429 rate_limited` |
  | 500、502 等 | `502 upstream_bad_gateway` |
  | 503、504 | `503 upstream_unavailable` |
  | 529 | `529 server_is_overloaded` |
  | 其他 4xx | 原状态码，`invalid_request` |

- **语音识别 `/grok/v1/stt`** 可以用 `multipart/form-data` 直接上传音频文件，也可以继续发 JSON（如 `{"url": "..."}`）。0.3.x 只能发 JSON。

## 5. 独立 CLI 用法（`sub2api-grok-cli`）

`sub2api-grok-cli`（源码 `next/grok-cli`）除由 `grok-hub` 以 `serve` 子命令托管作为回环传输桥外，也可在终端单独运行：

```sh
sub2api-grok-cli help [subcommand]         # 查看总帮助或单个子命令参数
sub2api-grok-cli version [--verbose]       # 打印版本号及检测到的宿主机 OS / User-Agent
sub2api-grok-cli login                     # 浏览器 OAuth PKCE（默认监听 127.0.0.1:56121/callback）
sub2api-grok-cli login --device-auth       # RFC 8628 设备码登录
sub2api-grok-cli login --sso-token <sso>   # Web SSO Cookie 一次性转 OAuth
sub2api-grok-cli login --api-key <key>     # 保存直接 API Key（支持 --team、--port、--no-browser、--base-url、--proxy、--profile、--auth-file）
sub2api-grok-cli status [--json] [--profile <name>] [--auth-file <path>]
sub2api-grok-cli logout [--profile <name>] [--auth-file <path>]
sub2api-grok-cli billing [--json] [--base-url <url>] [--proxy <url>] [--profile <name>]
sub2api-grok-cli test [--model <id>] [--json] [--base-url <url>] [--proxy <url>]
sub2api-grok-cli responses [--model <id>] [--prompt <text>] [--raw-sse] [--compress-zstd]
sub2api-grok-cli gateway [--bind <addr>] [--api-key <key>] [--base-url <url>] [--compress-zstd]
sub2api-grok-cli request [-X <method>] [-H <Name: Value>] [-d <body>] [-x <proxy>] [--compress-zstd] [--allow-private] <url>
```

本地凭证默认保存在 `~/.sub2api-grok/auth.json`（本地浏览器回调内置 `accounts.x.ai` CORS 与 `Access-Control-Allow-Private-Network: true` 预检支持）；未创建自有文件时兼容回退读取官方 `~/.grok/auth.json`（自动刷新写入 `~/.sub2api-grok/auth.json`；若显式通过 `--auth-file` 指定官方多 scope `auth.json` 路径则原地保留多 scope 结构与其余条目，绝不扁平覆盖）。
