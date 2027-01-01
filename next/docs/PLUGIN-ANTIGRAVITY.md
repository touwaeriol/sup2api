# Antigravity：`antigravity` 插件与独立服务 `antigravity-hub`

`antigravity`（目录 `next/plugins/antigravity`，发布者 `sub2api`，现为 `0.1.2`，`hostCompat: ">=0.3.34 <0.4.0"`）是薄适配插件：声明账号类型、端点和界面，把请求交给独立部署的 `antigravity-hub`。`antigravity-hub`（源码 `next/hubs/antigravity`）负责 Google AI Pro / Ultra 订阅账号的授权、令牌保管、出口检查、配额与转发。**所有发往 Google 的请求都由官方 `agy` 程序完成**，Hub 自己不向外发请求。

仅供账号所有者用自己的订阅自用。本文是部署与运维手册，设计约定见 CONTRACTS §181，共用底座见 §179。

## 1. 结构

```
客户端 → sup2api（选号、计费、协议转换）→ antigravity 插件
       → antigravity-hub（单实例，:18920）→ agy 子进程 → 账号代理 → Google
```

| 归谁管 | 内容 |
|---|---|
| `sup2api` | 账号启用与停用、调度、并发与限速、会话粘性、计费、账号名称和代理（变更时同步给 Hub） |
| `antigravity` 插件 | Hub 的地址和管理密钥；每个账号的单号密钥与 Hub 账号 ID |
| `antigravity-hub` | Google 令牌、`agy` 进程、出口检查、配额与家庭组记录、15 项全局设置 |

Hub 显示的 `active`、`rate_limited`、`auth_expired`、`error` 是最近一次上游结果，不会因此拦截请求。会拦截请求的是第 3 节的防封设置。

### 1.1 数据存在哪里

**PostgreSQL 是唯一的持久存储**，磁盘上只有 `agy` 运行时用的临时副本。

- `antigravity_hub.accounts` 保存账号的全部状态：`credentials_enc`（令牌）和 `proxy_enc`（代理）用 AES-256-GCM 加密，另有 `token_expires_at`、`email`、`project_id`、`plan_type`、`plan_label`。
- **迁移服务器只需要带上 PostgreSQL 数据和 `ANTIGRAVITY_HUB_MASTER_KEY`。** 新机器的 `state/` 目录完全为空也能恢复全部账号，不用重新登录。
- 运行 `agy` 之前，Hub 把凭证写到 `<state_dir>/accounts/<id>/.gemini/antigravity-cli/antigravity-oauth-token`（目录 `0700`，文件 `0600`）；运行之后，把变化的令牌、到期时间、邮箱、项目和套餐写回数据库。只刷新了 `access_token` 和到期时间、没有更换 `refresh_token` 时也会写回。
- 登录、导入 Refresh Token 和测试代理使用一次性目录，成功、失败或超时后都立即删除。
- 删除账号、更换凭证或代理时，立即结束该账号的 `agy` 进程，并清除它的磁盘文件。

## 2. 部署 `antigravity-hub`

### 2.1 构建镜像

构建上下文是 `next/`：

```sh
docker build --build-arg REVISION=$(git rev-parse HEAD) -f next/hubs/antigravity/Dockerfile next/ -t antigravity-hub:latest
```

- **单容器**：镜像里已装官方 `/usr/local/bin/agy`，不需要另起容器，也不用从宿主机挂载程序。
- 安装脚本总是取 `agy` 的当前版本。构建日志会打印版本和 SHA-256；要保证重复构建得到同一个版本，用它锁定，对不上时构建失败：

  ```sh
  docker build --build-arg REVISION=$(git rev-parse HEAD) -f next/hubs/antigravity/Dockerfile next/ -t antigravity-hub:latest \
    --build-arg AGY_SHA256=<构建日志里的 sha256>
  ```

- 构建时要能访问 `antigravity.google`。`agy` 已关闭自动更新，升级方法是重新构建镜像。
- 只导出 Hub 单个二进制用 `--target antigravity-hub-bin --output type=local,dest=out`。它不含 `agy`，要自己在宿主机安装，否则 Hub 不能工作。

### 2.2 环境变量

必填：

| 变量 | 说明 |
|---|---|
| `DATABASE_URL` | PostgreSQL 连接串 |
| `REDIS_URL` | Valkey 或 Redis，`redis://`、`rediss://`、`unix://` |
| `ANTIGRAVITY_HUB_MASTER_KEY` | 加密令牌的主密钥。丢失或更换后，已存的令牌无法解密 |
| `ANTIGRAVITY_HUB_ADMIN_PASSWORD` | 管理台首个用户的密码，数据库里还没有用户时必填 |

可选：

| 变量 | 默认值 | 说明 |
|---|---|---|
| `ANTIGRAVITY_HUB_LISTEN` | `:18920` | 监听地址 |
| `ANTIGRAVITY_HUB_SCHEMA` | `antigravity_hub` | PostgreSQL 模式，不能用 `public` |
| `ANTIGRAVITY_HUB_PG_MAX_CONNS` | `15` | 数据库连接数 |
| `ANTIGRAVITY_HUB_REDIS_DB` | `1` | Valkey 库号；`-1` 使用 `REDIS_URL` 里的库 |
| `ANTIGRAVITY_HUB_REDIS_PREFIX` | `aghub:` | Valkey 键前缀 |
| `ANTIGRAVITY_HUB_ADMIN_USERNAME` | `admin` | 管理台首个用户名 |
| `ANTIGRAVITY_HUB_BOOTSTRAP_ADMIN_API_KEY` | 空 | 启动时写入的管理密钥（`agh_adm_...`）；不设就在管理台创建 |
| `ANTIGRAVITY_HUB_CLI_BIN` | `/usr/local/bin/agy` | `agy` 的路径，**只能在这里改**，管理台和插件里只读 |
| `ANTIGRAVITY_HUB_STATE_DIR` | 镜像内 `/app/state` | 每个账号的 `agy` 状态目录，权限 `0700`，里面有明文令牌 |
| `ANTIGRAVITY_HUB_ALLOW_PRIVATE_PROXY` | `false` | 允许账号代理使用内网 IP、`localhost` 和不带域名后缀的主机名；云元数据地址始终拒绝 |
| `ANTIGRAVITY_HUB_ALLOW_PRIVATE` | `false` | 允许内网上游，只用于测试 |
| `ANTIGRAVITY_HUB_TRUSTED_PROXIES` | `127.0.0.1,::1` | 可信反向代理的 IP 或 CIDR；`none` 表示都不信任 |
| `ANTIGRAVITY_HUB_MAX_BODY_MB` | `320` | 请求体上限（MiB） |
| `ANTIGRAVITY_HUB_MAX_INFLIGHT_BODY_MB` | `0` | 全部在途请求体合计的上限（MiB），`0` 不限；超出回 `503`（CONTRACTS §179.1） |
| `ANTIGRAVITY_HUB_LOG_LEVEL` | `info` | `debug`、`info`、`warn`、`error` |
| `ANTIGRAVITY_HUB_IGNORE_SINGLETON_LEASE` | `false` | 跳过单实例检查，正常不要用 |

兼容旧环境变量前缀 `AGY_HUB_*`：当对应的 `ANTIGRAVITY_HUB_<X>` 未设置或为空时自动回退读取 `AGY_HUB_<X>`（已废弃，计划在核心 `0.4.0` 移除）。

### 2.3 运行

```sh
docker run -d --name antigravity-hub --restart unless-stopped \
  -p 127.0.0.1:18920:18920 \
  -v antigravity-hub-state:/app/state \
  --env-file /path/to/antigravity-hub.env \
  antigravity-hub:latest
```

- 只能运行**一个实例**，所有 `sup2api` 节点连接同一个 Hub。
- 像密钥一样保护 `/app/state` 卷：里面有明文令牌。它不需要备份，丢失后会按数据库重新生成（见 1.1）。
- 停止时留出时间（如 `docker stop -t 30`），让 `agy` 刚刷新的令牌写回数据库，否则可能丢失刚轮换的 `refresh_token`。
- `GET /healthz`：数据库或 Valkey 不正常，或 `agy` 不能执行时返回 `503`。`agy_available` 表示 `agy` 能否执行，部署后要看一眼；`revision` 是构建时的提交号，没传时为 `unknown`。
- 浏览器打开服务地址就是管理台。

## 3. 防封参数（15 项全局设置）

设置保存在 Hub，在 Hub 管理台或 `sup2api` 的插件设置页修改，两边是同一份。插件设置页只提交改过的项。

“建议”是切流时的取值，空白表示用默认值。

### 3.1 客户端程序

| 设置 | 默认 | 说明 |
|---|---|---|
| `agy_bin` | `/usr/local/bin/agy` | 只读，由 `ANTIGRAVITY_HUB_CLI_BIN` 决定 |

客户端版本、请求头和 TLS 都由 `agy` 自己决定，没有可调的项。Hub 关闭 `agy` 的自动更新和遥测（`telemetryEnabled: false`）。

### 3.2 会话与请求

| 设置 | 默认 | 说明 |
|---|---|---|
| `session_idle_timeout_sec` | `900` | `agy` 进程空闲多久后回收：`0`（不回收）或 60–86400 秒 |
| `max_active_sessions` | `0` | 最多同时保留的 `agy` 进程数，0–10000，`0` 不限 |
| `session_recycle_turns` | `250` | 进程处理多少轮后更换：`0`（不更换）或 20–100000 |
| `normalize_requests` | `true` | 整理请求结构与工具定义 |
| `strip_billing_headers` | `true` | 去掉下游带来的计费与客户端标识 |

附件只支持图片和文本。`fileData` 链接、PDF、音频、视频返回 `400 invalid_request`。

### 3.3 出口

**没配代理的账号直连，配了代理的账号所有请求都走代理。** 代理不通就报错，不会改为直连；配置的 `proxy_url` 原样写入 `agy` 的 `HTTP_PROXY`/`HTTPS_PROXY`/`ALL_PROXY`，Hub 不改写协议头：填 `socks5://` 就传 `socks5://`，填 `socks5h://` 就传 `socks5h://`。更换或清除代理、打开 `require_proxy` 时，受影响账号正在运行的 `agy` 立即结束。

| 设置 | 默认 | 建议 | 说明 |
|---|---|---|---|
| `require_proxy` | `false` | `true` | 没有代理的账号不能登录、转发、探活和查询用量 |
| `block_datacenter_asn` | `false` | `true` | 阻断机房 ASN 的出口 |
| `block_same_subnet24` | `false` | `true` | 阻断与其他账号同 `/24` 网段的出口 |
| `block_shared_egress` | `false` | `true` | 阻断多个账号共用的出口 IP 或代理；同一 Google 账号用自己的代理重新授权或导入不受影响 |
| `block_tainted_ip` | `false` | `true` | 阻断被封账号用过的出口。记录在 `tainted_egress` 表，删号、换代理后仍有效 |
| `high_risk_proxy_hosts` | `isp.decodo.com`、`accel.ipflygates.com` | | 给出警告的代理域名（匹配域名本身及其子域名） |

四个 `block_*` 对正常流量同样生效，打开之前先在账号列表里确认哪些会被阻断，否则现有账号可能一下子都不能用。

Hub 不再联网查询出口 IP。`block_shared_egress` 和 `block_tainted_ip` 按代理本身就能判断；代理主机本身写成 IPv4 字面量时，绑号与数据面都会直接按该 IPv4 地址提取 `/24` 网段执行 `block_same_subnet24`（无需先手动点检查出口）；而域名形式的代理以及 `block_datacenter_asn` **只对已存有实测出口报告的账号有效**，新账号和换过域名代理的账号没有实测出口 IP 与 ASN 报告，不会被它们拦下。代理是不是住宅线路、域名代理的网段是否重复，要在购买和分配代理时自己确认。

换代理前可以测试，不影响现有账号，也不保存任何内容。`sup2api` 的账号弹窗和 Hub 管理台的新建、重新授权、编辑弹窗都有“测试代理”按钮：填了新地址就测新地址，没填就测账号已保存的代理。两处都由 `agy` 经该代理访问 Google（Hub 接口 `POST /api/v1/proxies/test`，约定见 CONTRACTS §179.7、§181.2）：

| 结果 | 含义与处理 |
|---|---|
| `reachable` | 可用。Google 回答 401 也算，测试本来就不带账号信息 |
| `edge_blocked` | 代理通，但出口被拦截（`proxy_challenge_403`）或地区不受支持（`unsupported_location`），换出口 |
| `proxy_error` | 连不上（`proxy_connect_failed`）、超时（`proxy_timeout`）或代理要求认证（`proxy_auth_required`），检查地址和账号密码 |
| `invalid_proxy` | 地址不合规或账号没有代理，没有发出请求 |

在 `sup2api` 里粘贴不带协议头的地址时，依次按 `socks5`、`http`、`https` 测试。提示“没能执行”时，先检查插件设置里的 Hub 地址和密钥，以及 Hub 里的 `agy` 是否可用。

出口类型：`isp` 住宅宽带、`commercial` 商业网络、`idc` 数据中心、`rotating` 动态轮换代理网关（没有固定国家和会话，每次请求可能换 IP）、`unknown` 未知。`rotating` 不是机房，但同样不适合长期使用，应在代理用户名里固定国家和会话。

### 3.4 配额与家庭组

| 设置 | 默认 | 说明 |
|---|---|---|
| `quota_gate_enabled` | `true` | 配额用完的账号不再向上游发请求 |
| `min_remaining_fraction` | `0` | 剩余比例低于它就停止，0–1 |
| `block_banned_family_group` | `true` | 同一 Google One 家庭组有账号被封时，停用其余账号的流量到周配额重置 |

家庭组按“周配额重置时间精确到秒相同”识别，所以要先有配额数据。账号有真实流量后，Hub 每 2 小时最多刷新一次；没有流量的账号不会自动刷新，**切流前手动刷新一次全部账号的用量**。

## 4. `antigravity` 插件

### 4.1 连接

在插件设置里填写 Hub 的服务地址和管理密钥（`agh_adm_...`），保存后点“测试连通性”。Hub 在内网或本机时，每个 `sup2api` 节点都要设 `SUB2API_GATEWAY_ALLOW_PRIVATE_UPSTREAM=true`。

### 4.2 添加账号

| 方式 | 做法 |
|---|---|
| Google OAuth | 生成链接，在浏览器登录，把跳转后的 `localhost` 地址**完整**粘贴回来，必须带 `code` 和 `state`，只贴授权码会被拒绝 |
| Refresh Token 导入 | 粘贴 `1//...` 或含 `refresh_token` 的 JSON |
| 绑定单号密钥 | 填 Hub 上已有账号的 `agh_ak_...` |

登录和导入都由 `agy` 完成：Hub 启动 `agy acp --login` 取得授权链接，导入的 Refresh Token 由 `agy` 刷新校验。授权时使用表单里选的代理。换绑到另一个 Hub 账号，**保存后才生效**；取消编辑不会改动原来的绑定。

在 `sup2api` 删除账号，会一并删除 Hub 上绑定的账号。

### 4.3 停用与恢复

| 停用原因 | 时长 | 恢复方法 |
|---|---|---|
| 需要二次验证 | 30 天 | 账号所有者打开验证链接完成验证，再点“已完成验证，立即探活并恢复上线” |
| 账号被封 | 365 天 | 申诉成功后，点同一个按钮 |
| 授权失效、单号密钥被拒 | 30 天 | 重新授权同一账号立即恢复；换成别的凭证则保存后恢复 |
| 额度用完 | 到重置时间 | 自动到期，或刷新用量后各窗口都低于 100% 时自动恢复 |
| 代理被 Hub 拒绝 | 直到换成可用的代理 | 修正或更换账号的代理，Hub 接受后自动恢复 |

- 流式回答中途才出现的封禁、验证或额度错误，也会立即停用账号，不等下一次请求。
- 探活只解除“需要二次验证”和“账号被封”。它会绕过 Hub 的配额闸门，探活成功不说明额度已恢复。
- 重新授权不解除额度停用，因为可能仍是同一个上游账号。
- 家庭组保护期间，用量低于 100% 也不会自动恢复，否则下一个请求又会被停用。
- 代理被 Hub 拒绝期间，“测试账号”和刷新用量也会直接报错，不会经旧代理发出去；这两个操作本身不改变账号状态。
- 核心自带的“测试账号”不解除任何停用。管理员手动停用的账号，上述操作都不会启用它。
- 上游没给验证链接时，列表仍显示“待二次验证”，请直接登录该 Google 账号查看。
- 恢复入口需要 `antigravity:manage` 权限和该账号的更新权限；只有核心的 `plugin:manage` 不够。

## 5. 切流必配清单

**`sup2api` 核心默认不限 RPM，也没有 Gemini 的粘性规则。** 不配置就切流，账号会以不受限的速度请求上游。

1. **Hub 设置**：按第 3 节的“建议”配置，确认 `/healthz` 的 `agy_available` 为真。
2. **单号并发 `5`**：账号的 `max_concurrency`。
3. **账号 × 模型 RPM `6`**：账号的 `model_limits`，给每个模型单独建一条，`rpm_limit` 为 `6`。写在同一条里的模型共用一个上限。`model_limits` 按映射前的模型名匹配，客户端会用到的别名也要列出。
4. **Gemini 会话粘性规则**，TTL `3600` 秒：在“粘性会话”新建规则，`match.protocols` 为 `gemini.generate`，`key_includes` 为 `group`、`rule`。`key_sources` 填客户端实际携带的会话标识（请求头或请求体字段）。不要在没有会话标识时直接用 `api_key`，除非能接受一个 API Key 的全部流量固定在一个账号上。开放了 Chat、Responses、Messages 协议的，确认对应的内置规则已启用。
5. **裸模型名映射**：在账号的 `model_mapping` 里，把不带档位的模型名映射到上游实际提供的带档位名称（以 `agy` 的可用模型列表为准）。
6. **`moderation` 插件**：为相应分组启用内容审核。Hub 不会因为内容违规而冷却账号，反复发送的违规请求要在这里拦下。
7. **代理**：每个账号使用各自的住宅代理，出口、网段都不与其他账号共用。
8. 全部账号刷新一次用量，再逐步放量。

原 `gemini-pool` 的封号潮全池降频、新号预热、请求间隔抖动和昼夜降权没有移植。新账号先放在低权重、低 RPM 的分组里观察。

### 5.1 与核心失败策略的关系

核心发布了自动重试与禁用策略（`FailurePolicy`）后，插件的判断只有一部分仍然有效（CONTRACTS §69）：

| 插件的判断 | 没有策略 | 有策略 |
|---|---|---|
| 带解除时间的停用（验证、封禁、授权失效、额度用完） | 执行 | 执行，但受策略的 `account_enabled` 和账号的 `auto_disable` 约束 |
| 单模型额度用完（`ModelGate`） | 执行 | 执行 |
| 短冷却（限流 15 秒起、代理故障 1 分钟起，连续发生时延长；上游过载 10 秒） | 执行 | **不执行**，由策略的规则决定 |
| 是否重试、换号 | 插件决定 | 策略决定 |

因此启用策略时：

- 保持 `account_enabled` 和账号的 `auto_disable` 打开，否则被封或待验证的账号会继续接收请求。
- 为 429 `rate_limited`、502 `proxy_error`、503 配上重试和冷却规则。
- **不要**写“403 一律永久禁用”之类的规则：它没有解除时间，原因也不带插件的前缀，验证后的探活无法恢复。

## 6. 排障

| 现象 | 先看什么 |
|---|---|
| 所有请求 `503 local_bridge_unavailable` | `agy` 不能执行；看 `/healthz` 的 `agy_available` 与 `ANTIGRAVITY_HUB_CLI_BIN` |
| 带 PDF、音视频或 `fileData` 的请求返回 `400` | `agy` 不支持这类附件，改用图片或文本 |
| `502 proxy_error` | 账号代理不通、代理返回 HTML 403，或出口地区不受支持。不会停用账号 |
| 配好的代理被拒绝，账号显示“代理未同步”，测试账号和刷新用量也报错 | 代理地址的协议或格式不对，或主机写的是 `localhost`、不带域名后缀的名字，或回环、内网、链路本地 IP。Hub 只检查地址本身：主进程不联网（`NoEgress`），有意不在本机解析代理域名，所以解析到内网的域名不会被拦下。确实要用内网代理时设 `ANTIGRAVITY_HUB_ALLOW_PRIVATE_PROXY=true` |
| 打开 `block_*` 后账号不能用 | 账号详情里的出口结论与警告 |
| 用量没满，却返回 `429 account_quota_exhausted` | 家庭组里有账号被封，或同组的周配额已用完；看账号详情的“家庭组关联情况” |
