# 变更记录

记录 next 平台（`next/`）发布到线上的版本，从 2026-11-04 开始，更早的版本见部署记录。日期是北京时间。部署细节、核验和回滚方式见 [OVH 部署记录](next/deploy/gateway/ovh/README.md) 和 [clicodeplus 部署记录](next/deploy/gateway/clicodeplus/README.md)。

每次发布在最前面加一节，写清版本、提交和用户能看到的变化。版本有三条线：核心、网关（外壳）、插件（如 moderation）。核心与网关由 tag `core-v<版本>`、`gateway-v<版本>` 触发 GitHub Actions 发布，Release 说明取标题里写着“核心 <版本>”或“网关 <版本>”的那个 `###` 小节，所以打 tag 前先写好这一节（格式见 `next/deploy/gateway/github/README.md`）。

## 未发布

记录已合入 `develop`（部分或全部生产环境已先行灰度上线核验、待晋升 `main` 打 tag 发 GitHub Release）或尚未上线的改动。晋升 `main` 发正式 Release 时改成对应发布日期的一节。

### codex-hub（未发布；无数据库迁移，只需更新 `codex-hub`；核心、全部插件与 `sub2api-codex-cli` 版本不变）：客户显式请求时返回网页搜索结果和推理摘要，第三方正文不再被清理

- **`/v1/responses` 可以拿到网页搜索的结果和来源**（`PLUGIN-CODEX.md` §5.2）：出站请求顶层 `tools` 仍带托管 `web_search` 工具（含 `web_search_preview` 写法），并且客户在 `include` 里写 `web_search_call.results` 或 `web_search_call.action.sources` 时，`codex-hub` 把写了的值发给上游，结果随 `web_search_call` 原样返回，HTTP 与 WebSocket 相同。以前这两个值会被过滤。官方 CLI 不会发送这两个值，所以只在客户显式请求时放行；没有写的请求，发给上游的内容不因此改变，只有历史里带搜索结果的除外（见下一条）。
- **下一轮不重复发送搜索结果**：客户把带 `results`、`action.sources` 的 `web_search_call` 放回 `input` 时，`codex-hub` 去掉这两个字段再发给上游，`id`、`status` 和 `action` 的其他字段按原有规则处理。
- **第三方客户端可以拿到推理摘要**（`PLUGIN-CODEX.md` §5.2）：请求里的 `reasoning.summary` 是 `auto`、`concise` 或 `detailed`，又没传 `stream_options` 时，`codex-hub` 不再自动补 `sequential_cutoff`；实测补了它就没有返回摘要（2027-01-01，`gpt-6.2-astra` 与 `gpt-6.2-sol`，带与不带各 3 条）。HTTP 与 WebSocket 相同，多轮对话带回上一轮的回答、密文、压缩历史或 `x-codex-turn-state` 时同样有效。从 Chat、Messages、Gemini 接口转换来的请求，客户带了思考或 effort 参数时也一样。官方 Codex 客户端的请求（判断方法见下文）、没写 `summary` 的请求和自己传了 `stream_options` 的请求不变。实测执行了网页搜索的那一轮没有返回 `reasoning` 项，也就没有摘要（15 条全部如此）。
  - ⚠️ **已知限制（只更新了 `codex-hub`、核心还没到 0.3.37 时存在）**：客户端关了思考、没要求返回思考或要求不返回，但带了思考或 effort 类参数时，可能收到思考内容，因为旧核心的协议转换器这时也会请求摘要。核心 0.3.37 起由协议转换器修正。有四种情况：
    - Messages：`thinking: {"type": "disabled"}` 同时带 `output_config.effort`；
    - Messages：只写 `output_config.effort`，没写 `thinking`；
    - Messages：开了 `thinking`（`enabled` / `adaptive`），但写了 `display: "omitted"`；
    - Gemini：给了 `thinkingLevel` 或非 0 的 `thinkingBudget`，但 `includeThoughts` 为 `false` 或没写。
- **第三方请求的正文逐字不变**（`PLUGIN-CODEX.md` §5.3）：以前第三方请求在 WebSocket 续接（带 `previous_response_id`）、WebSocket 预热、带回 `x-codex-turn-state`、历史以压缩项开头，或消息里照抄官方提示词开头（如 “You are Codex…”）时，正文里的 `<environment_context>`、权限块中的可写目录句子，以及 `<image>`、`<audio>` 标签的本地路径会被删改，现在都不再改动。这些请求也统一按第三方方式发送；带完整历史、且 `system` 消息是 `input` 第一条的请求，系统提示词的位置与首轮一致；`system` 前面还有其他条目时留在原位，只把角色改为 `developer`，WebSocket 续接帧（只含增量）里的 `system` 消息也只改角色。是不是官方客户端看请求头和元数据里的官方标识，以及顶层 `instructions` 是否以官方基座指令开头（含 GPT-5.1、GPT-5.2），不再看 `input`。两者都没有的旧版官方客户端（例如用了自定义指令）按第三方处理，官方 0.180.0 每个请求都带标识，不受影响。⚠️ 第三方把官方基座指令照抄进顶层 `instructions` 时按官方处理：按官方形式发送，环境信息里的日期、时区等会被统一，路径和其他文字不动；要推理摘要需要自己传 `"stream_options": {}`。
- **官方 Codex 客户端的本地路径也不再删除**（`PLUGIN-CODEX.md` §5.3）：`<image>`、`<audio>` 标签的路径和权限块中的可写目录句子原样发给上游，与官方客户端发出的内容一致，模型也能知道文件位置和可写目录。只统一 `<environment_context>` 里的日期和时区，并去掉 `<shell_version>` 和非官方子标签，与遥测开关无关。⚠️ 多人共用一个账号时，上游会看到各人的真实路径。
- **旧版官方基座指令放在 `input` 最前时也按基座指令发送**（`PLUGIN-CODEX.md` §5.3）：官方请求里 GPT-5.1、GPT-5.2 的指令现在同样标为 `model.base_instructions`；正在进行的这类会话升级后可能有一次缓存未命中。
- **可以确认正在运行的是哪次构建**（`PLUGIN-CODEX.md` §2.1）：构建镜像时传 `--build-arg REVISION=$(git rev-parse HEAD)`，启动日志、`/healthz` 的 `revision` 字段和镜像标签都会显示这个提交号；没传时前两处为 `unknown`，镜像标签为空。`grok-hub` 与 `antigravity-hub` 下次发布时自然带上，不用单独更新。

### 核心 0.3.37（未发布；无核心与插件数据库迁移，多节点升级可走 rolling-v1；插件协议 4、Host API 11 与全部内置插件版本不变）：控制台顶栏常驻全站实时并发 / RPM / TPM

- **顶栏显示全站实时用量**（CONTRACTS §66.6）：余额左侧常驻「并发 / RPM / TPM」，任何页面都能看到，与全站仪表盘「性能」卡片共用同一份实时数据，同屏时两处数字同步变化；实时读取失败时两处都显示 `—`，恢复后自动更新。刚打开或刷新仪表盘时，如果概览没带实时计数，卡片先显示近 5 分钟平均值。只有能看全站使用记录（`usage:all:read`）的管理员可见，普通用户和没有这项权限的子管理员看不到。手机窄屏（<768px）不显示也不刷新；标签页切到后台时暂停定时刷新，切回前台后补刷恢复。
- **新增接口 `GET /api/v1/usage/live`**（`usage:all:read`）：返回 `{"live":{"rpm","tpm","concurrency"}}`。只读 Valkey 里的实时计数，不查使用记录，频繁刷新不增加数据库统计负担；访问密钥可正常读取。计数读取失败时返回 200 并省略 `live`；整个 Valkey 不可用时，控制台登录会话先在鉴权处返回 503，访问密钥仍得到省略 `live` 的 200（顶栏均显示 `—`）。
- **新建、编辑 API Key 时先检查限额**：RPM、TPM、并发不是范围内的整数，或额度为负时，保存前就在对应字段提示。
- **没要思考内容的请求，核心转换时不再写入思考摘要的请求**（`CONVERT-MATRIX.md` §9.4）：适用于转换到 Responses、Gemini 上游的三种请求：Anthropic 客户端只写了 `output_config.effort`、没有开启 `thinking`；Anthropic 客户端开启了 `thinking`，但写了 `display: "omitted"`；Gemini 客户端没有写 `includeThoughts: true`。思考强度照常生效；明确要了思考内容的请求不受影响。

### 核心 0.3.36（未发布；含核心数据库迁移 0139，多节点升级走 primary-first-v1；插件协议 4、Host API 11 不变，插件与 Hub 不用更新）：用户级并发 / RPM / TPM 限流与声明式多维统一限流统计层

- **管理员可以给用户设并发、RPM、TPM 上限**（CONTRACTS §60.5）：在新建、编辑用户时填写，留空或 0 为不限。上限约束该用户名下全部 API 密钥的合计，与每个密钥自己的上限同时生效；对所有角色一视同仁，包括管理员和超级管理员的密钥。修改后立即生效，WebSocket 会话从下一轮开始按新上限执行，不用重连。
- **用户列表显示实时用量**：新增「并发 / RPM / TPM」，每 10 秒自动刷新。用户在个人资料页能看到自己的上限和当前用量，设了上限时仪表盘也显示；只读，不能自己改。
- **仪表盘「性能」卡片改为实时数据**（CONTRACTS §60.5、§66.2、§66.6）：显示近 1 分钟的 RPM、TPM 和当前并发，不再是近 5 分钟的平均值。全站仪表盘显示全站合计，个人仪表盘显示本人名下全部密钥的合计。每次刷新都读最新计数，不受仪表盘统计缓存影响；读不到实时计数时仍显示近 5 分钟平均值。
- **超限提示改为统一文案**：不再写明是 API 密钥超限。并发超限为 `too many concurrent requests`，RPM / TPM 超限为 `rate limit exceeded: too many requests or tokens per minute`，状态码仍是 429 `rate_limited`。用户和密钥同时超限时，`Retry-After` 取较长的一个。⚠️ 按旧文案里的 “API key” 字样匹配错误的客户端需要调整。
- **被拒的请求不占用另一级的额度**：用户与密钥两级要么都计入，要么都不计入。
- **迁移 0139**：新增 `users.rpm_limit`、`users.tpm_limit`；`users.max_concurrency` 重新启用，默认值由 5 改为 0。这一列从 2026-10-27 起不再生效，但存量用户大多还留着默认的 5，迁移会先把它们全部清为 0，升级后不会有人突然被限并发。

### codex-hub 与核心内置平台（2027-01-01 已在 server 环境上线（ec2pool 尚未升级），尚未晋升 main 发 Release；无核心与插件数据库迁移，可走 `rolling-v1` 滚动升级，`codex-hub` 自有模式迁移 0004；`codex` 插件 0.9.10 与其余内置插件版本不变）：默认 macOS Desktop 身份、可选活动遥测默认关闭、`isolated_dynamic_tools` 无损封装与默认粘性会话规则

- **`codex-hub` 默认 `MacOS · Codex Desktop` 身份**（`PLUGIN-CODEX.md` 第 4 节，CONTRACTS §177.3）：每个上游账号全链路锁死入库的唯一客户端身份，不按线程或入站请求头切换外壳；未配置全局覆盖时，新建或授权账号（及无绑定代理测试）默认按 `installation_id` 确定性分配 `MacOS · Codex Desktop`（`arm64`，`Mac OS 15.4.1`–`15.7.1` 四套预设之一，走 `rustls` HTTP/2），创建时仍可显式选择 `Linux` 或 `Windows` 预设，存量账号既有身份不变。
- **可选活动遥测默认关闭与账号级三态覆盖**（`PLUGIN-CODEX.md` 第 7 节）：全局可选活动上报开关 `telemetry_enabled` 默认改为 `false`，`codex-hub` 新增幂等迁移 `0004_account_telemetry_mode.sql`（`gpt_accounts.telemetry_mode`：默认 `inherit` 跟随全局，可选 `on` / `off`；全局关闭时单账号设为 `on` 仍可独立开启）。有效遥测关闭时出站元数据保留官方骨架写 `"analytics_enabled": false`，立即停发 `analytics-events` 与内置 Statsig OTLP 指标并在运行期关停时持久化截止水位；官方不可关闭的强制生命周期握手（`wham/*`、`codex/models`、周期 WS `/v1/initialize`、`OwnerSupervisor`）与 `simstate` 会话池维护同可选上报解耦，始终常驻运行。
- **第三方请求统一按官方 `isolated_dynamic_tools` 无损封装与入站遥测净化**（`PLUGIN-CODEX.md` 第 5.2、5.3 节）：移除对第三方请求的逐 Agent 品牌/标签清洗、工具描述改写与合成提示词注入，统一按官方 `codex-rs 0.180.0` `isolated_dynamic_tools` 线协议无损封装（Auto-RLite 外部工具前置为 `additional_tools`，非空顶层 `instructions` 或首条 `system` 首段原样封装为 `model.base_instructions`，均空时省略；提示词正文、工具名与工具/属性 `description` 文本及 `function_call` 参数 / `function_call_output` 输出正文 100% 原样保留，仅按 `codex-rs 0.180.0` `JsonSchema` 15 键白名单做工具参数 Schema 结构归一化并按 `CallerScope` 盐化非 OpenAI `call_id` / `fco_<uuidv7>` 线级标识）。官方 Codex 客户端请求（Track 1）保留功能性 `<cwd>` 与 `<shell>`，剥离 `<shell_version>`、同系统与跨系统 `<permissions instructions>` 内的 `writable_roots` 句子及用户消息与工具输出中的 `<image/audio path="...">` 本地路径，并将 `<current_date>` / `<timezone>` 归一化为 UTC 日期与官方 IANA 回退时区 `Etc/UTC`；出站请求头、`client_metadata` 与 `x-codex-turn-metadata` 统一按 `0.180.0` 白名单重建（无顶层 `background`，空 `workspaces` 整键省略，全量剥离入站追踪、设备与第三方 SDK 请求头）。
- **核心默认粘性会话规则与 Anthropic → OpenAI `prompt_cache_key` 转换映射**（CONTRACTS §15.5、§169，`CONVERT-MATRIX.md` §9.1 D7）：内置 `openai` 平台规则 `openai-prompt-cache-key` 收敛为 5 项会话级 `keySources`（`body:prompt_cache_key`、`header:session-id`、`header:session_id`、`header:conversation_id`、`header:x-session-id`，不含用户级 `body:user`），`anthropic` 平台规则 `claude-code-session` 在 `body:metadata.user_id` 后补充 `header:x-claude-code-session-id`（未改过的内置规则启动自动同步）；`anthropic.messages` 转 `openai.responses` 或 `openai.chat` 时，若会话缓存 key 为空（如粘性会话关闭或未命中规则），直接将非空 `metadata.user_id` 映射为 `prompt_cache_key`（超过 64 字符取 64 位小写 SHA-256 hex，已有粘性会话 key 时保持粘性值优先）。
- **`server` 环境按序上线核验（2027-01-01，北京时间 03:32–04:46）**：
  - 升级前完成 `codex_hub` schema（含旧单二进制、`compose.yml`、`.env`）与 `sup2api` 主库双份 `0600` 备份校验。
  - 先升级 `codex-hub`（源码 `160138c9b6`，内嵌 `sub2api-codex-cli 0.180.0`），自动应用迁移 `0004` 并将历史保存的全局 `telemetry_enabled` 更新为 `false`（39/39 在用账号 `telemetry_mode='inherit'`，既有客户端身份与 `proxy_enc` 摘要零变化）；排查 24 个历史因 `modelcheck` 指纹不匹配误停用的 `codex_oauth` 账号，其中 21 个订阅正常的 `promax`/`prolite` 账号实测 `gpt-6.3-astra` 21/21 `200` 并恢复 `active`（在线可调度池由 `14` 恢复至 `35`，其余 3 个到期降级 `free` 账号保持 `auto_disabled`）。
  - 再升级核心（源码 `a0b5bad0e5`，13 个内置插件包逐字节复用原 `0.3.35`），以清单 `bc0d6822…`、计划 `9fcbba15…` 执行双节点 `rolling-v1` 零中断切换（本机与公网 `/readyz` 249/249、247/247 全 `200`），`openai-prompt-cache-key` 自动同步为 5 项键源、`claude-code-session` 补齐 `x-claude-code-session-id`；双节点主从对 `/v1/messages`、`/v1/responses` 及 `anthropic.messages -> openai.responses`（含 `>64` 字符 `metadata.user_id` 与纯 `x-claude-code-session-id` 跨节点连发粘性复用）流式与非流式冒烟 21/21 `200`、`billed`，账本精确闭合，五个容器日志均 `0 ERROR / 0 panic`。
  - 回退：无核心与插件数据库迁移、插件版本未变，核心可直接用 `core-v0.3.35` 原清单 `77a7a301…` 建 `rolling-v1` 反向计划；`codex-hub` 从 `~/codex-hub/backup-pre0004/` 恢复旧单二进制即可（迁移 `0004` 新增带默认值的 `telemetry_mode` 列对旧二进制向后兼容）。备份摘要与完整步骤见 [OVH 部署记录](next/deploy/gateway/ovh/README.md)。

### moderation 0.16.4（2026-12-31 已随核心版本 0.3.35 在 server 与 ec2pool 两套环境上线，尚未晋升 main 发 Release；无核心与插件数据库迁移，可滚动升级；插件协议 4、Host API 11、hostCompat >=0.3.23 <0.4.0 与宿主权限不变）：修复超长文本段缓存死锁及图文混排、后置观察漏缓存

审核过并通过的内容不再重复送审。审核规则、题表、提示词和第 2 级复审的上下文都没有改动，每轮变化的内容（时间提醒、计费头等）照常送审；已有的通过缓存继续有效。

- **超长文本审过的部分立即进缓存**：单段文本超过 `input_max_chars` × `input_max_chunks`（默认约 96,000 字）时只抽样送审，以前要整段每一块都审过才写缓存，所以永远写不进去，会话后续每一轮都重复调用 8 次。
  - 超过 `input_max_chars` 的文本改为先切成多个独立子段，尽量在空格处断开，每个子段审过就写入缓存；之后每轮只审还没审过的子段（每轮仍最多 `input_max_chunks` 块），全部审过后不再调用审核器。
  - 在长文本末尾追加内容时，只重审最后一个子段和新增的部分。同一请求里内容相同的子段只审一次。
  - 升级后，超过 `input_max_chars` 的旧文本会按子段重新审一遍，之后命中缓存。
- **带 URL 图片的请求，文本正常进缓存**：以前同一块里只要有 URL 图片，旁边的文本（如很长的系统提示词）就不写缓存。
  - 流程里没有审核器接收 URL 图片时（只有 OpenAI 内容审核接收），图片不参与审核，原请求再次发送直接命中缓存；命中违规的结果也会缓存和重放。审核记录的图片数（`image_count`）仍按原请求计入这些图片，记录里的原始消息和 `skipped_images` 不再包含它们。
  - 流程里有 OpenAI 内容审核时，URL 图片本身仍然每次都审（同一地址的内容可能变化），旁边的文本和 base64 图片审过后写入缓存。
- **后置观察不再重审其他节点审过的内容**：排队的请求在执行前会再查一次共享缓存，以前只要有一段没审过就整个请求重审，现在只送审没审过的部分，审核记录里也只显示这部分文本。流程里既有收图又有不收图的审核器时，没审过的图片仍和同请求的文本一起送审。

### 核心 0.3.35、codex 0.9.10、grok_build 0.4.2 与 antigravity 0.1.2（2026-12-31 已在 server 与 ec2pool 两套环境上线，尚未晋升 main 发 Release；无核心、插件与 Hub 数据库迁移，可走 `rolling-v1` 滚动升级；连同上一节 `moderation` 0.16.4 共 4 个内置插件升补丁版本，其余插件版本不变；插件协议 4、Host API 11 与三个薄插件的 `hostCompat >=0.3.34 <0.4.0` 不变；`codex-hub`、`grok-hub`、`antigravity-hub` 同步更新）：大请求默认 256 MB、在途请求体预算与慢速上传、API 密钥列表实时限速与额度展示、限流计数不因重试出错

- **请求体上限默认 256 MB**（此前 128，CONTRACTS §111.1），可配范围仍是 1–1024 MB。⚠️ 保存过网关设置的部署沿用已存的值，需要时在“系统设置 → 网关设置”里改。三套 Hub 的 `<PREFIX>_MAX_BODY_MB` 默认改为 320（此前 256），给核心改写后变长的请求留余量。
- **新设置“在途请求体总预算”**（`max_inflight_body_mb`，CONTRACTS §111.6）：限制一个节点上全部在途请求的请求体合计，用来防止多个大请求同时到达时耗尽内存（进程实际内存峰值约为请求体的数倍）。默认 0 不限；超出的新请求回 503 并带 `Retry-After: 1`，WebSocket 回错误事件、连接保持。Hub 对应的环境变量是 `<PREFIX>_MAX_INFLIGHT_BODY_MB`（§179.1），应配置得大于核心的预算；可配范围同为 0–65536 MB；Hub 预算满时回 503 `local_capacity`，换号而不冷却账号。
- **慢速上传的 WebSocket 大消息不再被心跳切断**（§111.7）：客户端正在发送一个大帧时无法回答 ping，现在只要还收到它的字节就不关闭连接。
- **`sub2api-codex-cli`**：本机与 `codex-hub` 之间的 WebSocket 不再有 16 MiB 单帧、64 MiB 单条消息的限制，大消息能到达上游，上游的 1009 关闭原样传回；本地连接出错不再当成正常关闭。256 KiB 以上的请求体改在工作线程里做 zstd 压缩。发往 OpenAI 的 WebSocket 配置、分片和压缩后的字节都不变。
- **大请求的重复计算**：同一请求的钩子字段每个请求体版本只提取一次，换号重试不再重复复制；`codex-hub` 推导历史轮次时间戳的哈希次数由轮次数的平方降为线性，得到的 ID 不变。
- **API 密钥列表默认显示实时用量**（CONTRACTS §60.4、§61、§92.2）：
  - 新增默认显示的「并发 / RPM / TPM」列，胶囊样式与账号列表相同：没设上限的显示当前值，设了上限的显示「已用/上限」，到 80% 变琥珀色，满额变红，悬停看明细。
  - 「额度」与「用量」合并成「额度与用量」一列：显示「已用 / 总额度」（以前是剩余额度），进度条随已用增长，并附今日用量；不限额度的密钥显示今日与近 30 天用量。
  - 设了 IP 白名单的密钥，名称旁显示 `IP ×N` 角标；可用模型、IP 限制和创建时间三列默认隐藏，可在列设置里打开。
  - 页面默认每 10 秒自动刷新，不闪烁。
- **Valkey 应答丢失时不再多占并发、多计次数**（CONTRACTS §60.3）：客户端自动重发同一次准入时，API 密钥不会被自己刚占的并发槽挡住，账号和密钥的 RPM / TPM 也不会重复计数；响应结束时结算 TPM、换号时释放会话，重发也不会重复扣减；占槽最终失败的，立即清掉可能留下的槽位，以前要等最长 5 分钟过期。
- **清零已用额度后再退款，不会多出额度**（CONTRACTS §61）：给清零前的账单退款或对账下调时，已用额度最低为 0，以前会变成负数。
- **`codex` 0.9.9 → 0.9.10、`grok_build` 0.4.1 → 0.4.2、`antigravity` 0.1.1 → 0.1.2**（CONTRACTS §179.3）：三个薄插件共用的客户端 `next/subhub-client` 把 `local_capacity`（Hub 在途请求体预算已满）对应的状态码从 426 改为 503，与 Hub 实际返回的一致；账号仍不受惩罚，请求照常换号。插件内容变了，所以升补丁版本，避免与已部署的 0.3.34 环境里同版本的包摘要冲突。
- **同版内置 `moderation` 0.16.3 → 0.16.4 与后续 `0.3.35` 核心粘性规则/转换增量汇总**（供 `core-v0.3.35` Release 说明一并收录，完整细节见上方两节）：
  - **内置 `moderation 0.16.4`**：超长文本先切分为独立子段并逐段缓存、无接收 URL 图片审核器时图文混排请求正常缓存、后置观察仅对未命中共享缓存的片段增量送审。
  - **2027-01-01 核心 `0.3.35` 增量构建（`core-v0.3.35-a0b5bad0e5`）与 `codex-hub` 迁移 `0004`**：核心内置平台规则 `openai-prompt-cache-key` 收敛为 5 项会话级 `keySources`、`claude-code-session` 补齐 `header:x-claude-code-session-id`，`anthropic.messages → openai.responses/openai.chat` 在会话缓存键为空时将非空 `metadata.user_id` 映射为 `prompt_cache_key`（超 64 字符取 SHA-256 hex，CONTRACTS §15.5、§169）；同批 `codex-hub` 默认分配 `MacOS · Codex Desktop` 身份、全局可选活动遥测 `telemetry_enabled` 默认改为 `false`（支持单账号 `telemetry_mode` 三态覆盖且强制生命周期握手常驻）并统一按 `codex-rs 0.180.0` `isolated_dynamic_tools` 双轨出口转发。
- **server 与 ec2pool 两套环境按序上线核验（2026-12-31，北京时间 00:31–00:43）**：源码 `9ba3ce750`（PR #135）。
  - 两套环境都先全量备份三套 Hub 的 schema 与 `sup2api` 主库，再升级三套独立 Hub（`antigravity-hub` 均内置 `agy 1.6.6`），最后升级核心。9 个未变的内置插件逐字节复用原包，`moderation`、`codex`、`grok_build`、`antigravity` 4 个新包各用本环境的密钥签名。
  - **server**：清单 `77a7a301…`，计划 `0636590e…`，双节点 `rolling-v1` 零中断（本机与公网 `/readyz` 1542/1542、1210/1210 全 `200`），4 个插件经 rollout `#400`–`#403` 自动升级；`moderation` 开关保持原来的关闭状态。临时密钥 `#233`、`#234`（均已删）双节点流式与非流式 8/8 `200`、`billed`，账本闭合；升级后线上请求 160/160（100%）成功。
  - **ec2pool**：先把 `sup2api-gw-a` 放宽到内存 `8g`、`4.0` 核、`SUB2API_PLUGIN_MAX_MEMORY_MB=2048`，再以清单 `8ed922cc…`、计划 `4bfbd0f3…` 做 `primary-first-v1`，停服 4.5 秒，4 个插件经 rollout `#103`–`#106` 自动升级。临时密钥 `#120`（已删）双入口流式与非流式 4/4 `200`、`billed`，账本闭合；96/96 账号的 `proxy_enc` 零变化。
  - 两套环境各自的 `POST …/hub/test` 6/6 `200`、四路 `proxy/test` 4/4 `reachable`，`GET /api/v1/me/api-keys` 的 `live` 实时指标随请求更新，相关容器日志均 `0 ERROR / 0 panic`。
  - 回退：无核心、插件与 Hub 数据库迁移。`server` 要回到核心 `0.3.33`，须先把 `codex`、`grok_build`、`antigravity` 降回 `0.9.8`、`0.4.0`、`0.1.0`，再用清单 `52fa2061…` 建 `rolling-v1` 反向计划；`ec2pool` 可直接用清单 `801751a6…` 建 `primary-first-v1` 反向计划回到 `0.3.34`。`codex-hub` 从各自的 `backup-pre0910/` 恢复，`grok-hub`、`antigravity-hub` 改回原镜像标签（server `:0.3.33`，ec2pool `:0.3.34`）。备份、摘要与完整步骤见 [OVH 部署记录](next/deploy/gateway/ovh/README.md) 和 [ec2pool 部署记录](next/deploy/gateway/ec2pool/README.md)。

### 核心 0.3.34、codex 0.9.9、grok_build 0.4.1 与 antigravity 0.1.1（2026-12-30 已在 ec2pool 环境上线，server 已于 2026-12-31 直接升至核心 0.3.35，尚未晋升 main 发 Release；无核心与插件数据库迁移，可滚动；`codex-hub`、`grok-hub`、`antigravity-hub` 同步更新，也无迁移；插件协议 4、Host API 11 与宿主权限不变，三个插件的 `hostCompat` 改为 `>=0.3.34 <0.4.0`）：由 Hub 子程序实测代理、代理全路径生效

- **⚠️ 升级顺序**：所有节点先升级到核心 0.3.34，再升级 `codex` 0.9.9、`grok_build` 0.4.1 与 `antigravity` 0.1.1；核心要回退到 0.3.34 以下时，先把三个插件降回 0.9.8、0.4.0 与 0.1.0。
- **所有账号类型都能在账号弹窗测试代理**（CONTRACTS §179.7）：已选的代理和新粘贴的代理都有同一个“测试代理”按钮，统一用核心接口 `POST /api/v1/account-types/:plugin_key/:type/proxy/test`。
  - 没有声明 `proxyTest` 的账号类型，由当前网关节点检查出网能力和出口 IP；插件在清单里声明 `accountTypes[].proxyTest: true` 并实现 `PlatformService.TestProxy` 后，改为实测真实上游。
  - 粘贴的地址没有协议头时，由核心依次尝试 `socks5`、`http`、`https`，把找到的协议补进输入框，地址留在输入框里。测试不新建代理记录，保存账号时才查找或新建。
- **Codex、Grok 与 Antigravity 账号的“测试代理”实测官方上游**：账号已选的代理和新粘贴的代理，都经薄插件交给 Hub，由 `sub2api-codex-cli`、`sub2api-grok-cli` 或官方 `agy` 经该代理访问官方上游，区分可达、出口 IP 被 Cloudflare/WAF 拦截、代理不可用和上游异常。
  - Hub 新增 `POST /api/v1/proxies/test`（未配置的 Hub 返回 `501`），薄插件经 `PlatformService.TestProxy` 转给它；三套 Hub 管理台的账号弹窗也有这个按钮（`@subhub/web-kit` 的 `ProxyTestBox`）。
  - “代理”管理页的测试不变，仍由当前网关节点检查，并在页面上注明。
- **代理被 Hub 拒绝时不再误报成功**：账号显示“代理未同步”期间，账号测试、刷新额度和拉取模型直接报错（`EnsureProxySynced`），以前会经旧代理或直连得到成功结果。
- **授权后改为直连会真正生效**：在新建或编辑弹窗里先经代理授权、保存前改为不用代理时，Hub 上授权用的代理一并清除。只绑定密钥的账号，Hub 上已有的代理保留。
- **保存账号不再误清 Hub 上的代理**（核心 0.3.34，CONTRACTS §175.5）：`account.updated` 的 `changed_fields` 只在账号的代理真的变了时才含 `proxy_id`；以前没有代理的账号改个名字也会带上它，薄插件随即清除 Hub 上的代理。
  - ⚠️ 代理只配置在 Hub 上、`sup2api` 里 `proxy_id` 为空的部署，要把核心 0.3.34 和 `codex` 0.9.9 一起升级。
- **新设置 `require_proxy`**（`codex-hub`、`grok-hub`，默认关闭）：开启后没有代理的账号不能连接上游，返回 `400 proxy_required`。
- **Hub 的 Go 代码禁止在宿主机查 DNS**：`archtest.NoEgress()` 增加这项检查。
- **`codex-hub` 与 `codex` 0.9.8 → 0.9.9**（`PLUGIN-CODEX.md` 第 2.3 节）：
  - 账号有代理时，`sub2api-codex-cli` 不再在连接代理前额外在本机查一次上游域名。`socks5://` 与 `socks5h://` 严格按用户配置使用，不把 `socks5://` 改写成 `socks5h://`（CONTRACTS §143.1）。
  - ⚠️ 新授权的账号没有选择客户端身份时，默认使用官方 Linux CLI（`codex-tui`）身份，按 `installation_id` 固定；已有账号保持 `MacOS · Desktop`，不会跳变。（后已于上方 2027-01-01 `codex-hub` 更新改为新建账号默认分配 `MacOS · Codex Desktop` 身份。）
  - 后台遥测发送前核对代理，账号已换代理时不带旧 Cookie。
- **`grok-hub` 与 `grok_build` 0.4.0 → 0.4.1**（CONTRACTS §180.10）：
  - ⚠️ `sub2api-grok-cli` 严格按用户配置使用 `socks5://` 与 `socks5h://`，不再把 `socks5://` 改写成 `socks5h://`：配置为 `socks5://` 的账号改为在本机解析 xAI 域名，希望由代理解析时请配置 `socks5h://`。
  - ⚠️ 非官方的 Web SSO 转换默认关闭并隐藏，需要时在 `grok-hub` 设置里开启 `web_sso_enabled`。已有的 Web SSO 账号照常使用。
  - 刷新额度只请求官方 CLI 也用的 `/v1/billing?format=credits`，月度金额保留上次的值。只有在账号详情的额度页或 `grok-hub` 管理台点“查询月账单”时，才另外请求月账单（`?include_monthly=true`）。
- **`antigravity-hub` 与 `antigravity` 0.1.0 → 0.1.1**（CONTRACTS §181，`PLUGIN-ANTIGRAVITY.md`）：
  - ⚠️ **所有发往 Google 的请求都由官方 `/usr/local/bin/agy` 子进程完成**，由 `archtest.NoEgress()` 检查。自写的 Google HTTP、`uTLS` 和 `ipinfo.io` 查询代码全部删除，`uTLS` / `auto` 双通道设置随之取消，Hub 设置收敛为 15 项。`agy` 只接受图片附件，PDF、音频、视频返回 `400 invalid_request`。
  - **登录与导入也走 `agy`**：浏览器授权由 Hub 在伪终端里运行 `agy acp --login`，导入的 Refresh Token 由 `agy acp` 校验并取得邮箱、项目和套餐。
  - **PostgreSQL 是唯一的持久存储**：迁移服务器只需数据库和主密钥，`state/` 为空也能恢复全部账号。`agy` 刷新后的令牌、到期时间、邮箱、项目和套餐都写回数据库，没有更换 `refresh_token` 时也写；账号期间换过凭证的，旧结果不会覆盖新凭证。登录、导入和代理测试的临时目录用完立即删除。
  - ⚠️ **代理按配置原样交给 `agy`**，不把 `socks5://` 改写成 `socks5h://`；希望由代理解析域名时请配置 `socks5h://`。代理不通就报错，不改为直连。开启 `require_proxy`、更换或清除代理时，受影响账号正在运行的 `agy` 立即结束。
  - 代理被 Hub 拒绝期间，账号测试和刷新额度直接报错，`agy` 不启动，账号状态不变。
- **ec2pool 环境按序上线核验（2026-12-30，北京时间 19:19–19:28）**：源码 `664df7b1e8`（PR #129、#130）。先全量备份 `codex_hub` schema 与 `sup2api` 主库；先升级单二进制 `codex-hub`（sha256 `68f84264…`，内嵌 `sub2api-codex-cli` `0.180.0`）并新部署纯内网非 root 容器 `grok-hub`（`:18910`，内嵌 `sub2api-grok-cli` `1.0.45`，独立 schema `grok_hub`）与 `antigravity-hub`（`:18920`，内置 `/usr/local/bin/agy` `1.6.6`，独立 schema `antigravity_hub`，`/healthz` 返回 `agy_available: true`），三套 Hub `/healthz` 均返回 `200`；再以清单 `801751a6…`、计划 `c053739d…` 做 `primary-first-v1`（停服约 7.4–7.7 秒）升级单节点到核心 `0.3.34`，核心内置收敛自动启用 `antigravity 0.1.1`（rollout `#100`）、升级 `codex 0.9.9`（rollout `#101`）与 `grok_build 0.4.1`（rollout `#102`）。本机与公网双入口对三个插件的 Hub 连通测试 6/6 `200`；`codex_hub.gpt_accounts` 96/96 账号的 `proxy_enc` 摘要零变化，原样提交 `proxy_id` 得到 `changed_fields: []`，保护生效；统一代理测试接口 `POST /api/v1/account-types/:plugin_key/:type/proxy/test` 经三套 Hub 子程序与核心默认网关四路实测全通；分组 1 临时密钥 `#119`（已删 `204`）双入口流式与非流式 4/4 `200`、`billed`，账本与余额扣减 `0.00118400` 精确闭合；三套 Hub 日志与新版本接管后的网关日志 `ERROR 0`、`panic 0`。回退：无核心与插件数据库迁移；三个插件要求核心 `>=0.3.34`，核心回退到 `0.3.32` 前须先把 `codex` 降回 `0.9.7`、`grok_build` 降回 `0.3.3` 并停用 `antigravity`，再用 `core-v0.3.32` 清单建 `primary-first-v1` 反向计划；`codex-hub` 从 `backup-pre099/` 恢复，`grok-hub`、`antigravity-hub` 用 `docker compose down` 停用。备份、摘要与完整步骤见 [ec2pool 部署记录](next/deploy/gateway/ec2pool/README.md)。

### 核心 0.3.33（2026-12-30 已在 server 环境上线，ec2pool 已随 0.3.34 一并上线，尚未晋升 main 发 Release；无核心数据库迁移，可滚动；界面包 4.6.0、网关仍 0.1.141、插件协议 4、Host API 11、IR 1.1 不变）：流式回答中途的错误处理账号、网关接受表单上传

- **核心 0.3.32 → 0.3.33**：已在 server 与 ec2pool 上线的 0.3.32 不含以下能力，所以单独升版本。
- **流式回答中途的错误也会处理账号**（CONTRACTS §69、§138、§179.3）：200 之后才出现的封禁、验证、额度或限流错误，会立即停用或冷却账号，请求记为失败；以前要等下一次请求失败才处理。`codex`、`grok_build`、`antigravity` 三个平台都生效。
- **协议转换后的错误保留上游原文**：回答还没开始就失败时，插件能读到上游的错误码、验证链接和重置时间，按 Hub 错误码对应的状态处理账号。
- **网关端点可以接受文件表单**（CONTRACTS §180.7）：插件在清单里声明 `request.multipart` 后，`multipart/form-data` 请求体逐字节交给插件，现在用于 `/grok/v1/stt`。声明它的插件必须把 `hostCompat` 下限设为 `>=0.3.33`，否则清单检查不通过；`grok_build` 0.4.0 因此要求先升级核心。
- **核心发布构建不再编译 Rust**：去掉 `next/Dockerfile` 的 `grok-cli-bins` 阶段和发布流水线里的 QEMU、buildx 步骤，`build-go.sh` 不再读取 `GROK_CLI_BINS_DIR`、`GROK_CLI_BIN`。
- **server 环境按序上线核验（2026-12-30，北京时间 12:33–12:44）**：源码 `c35f0947ab`（PR #127）。先全量备份 `codex_hub` schema、`sup2api` 主库与 Caddy 生效配置；先升级单二进制 `codex-hub`（sha256 `9a6b4cbf…`，内嵌 `sub2api-codex-cli` `0.180.0`）并新部署 `grok-hub`、`antigravity-hub`（各用独立 schema `grok_hub`、`antigravity_hub`，自动完成迁移），三套 Hub `/healthz` 均返回 `200`；再以清单 `52fa2061…`、计划 `0be3da52…` 做 `rolling-v1` 零中断升级双节点到核心 `0.3.33`，核心内置收敛自动启用 `antigravity 0.1.0`（rollout `#397`）、升级 `codex 0.9.8`（rollout `#398`）与 `grok_build 0.4.0`（rollout `#399`，存量 `grok_*` 账号为 0，无需导入）。双节点对 `codex`、`grok_build`、`antigravity` 的 Hub 连通测试 6/6 `200`（`reachable`、`auth_ok` 均为 `true`）；分组 9 与分组 22 临时密钥 `#227`、`#228`（均已删 `204`）双节点流式与非流式 8/8 `200`、`billed`，账本与余额扣减 `0.00124320` 精确闭合；三套 Hub 与双节点升级后日志 `ERROR 0`、`panic 0`。回退：无核心与插件数据库迁移；`grok_build 0.4.0` 要求核心 `>=0.3.33`，核心回退到 `0.3.32` 前须先把 `grok_build` 降回 `0.3.3`，再用 `core-v0.3.32` 清单建 `rolling-v1` 反向计划；`codex-hub` 从 `backup-pre098/` 恢复，`grok-hub`、`antigravity-hub` 停用后用备份的 Caddyfile 重载 Caddy。备份、摘要与完整步骤见 [OVH 部署记录](next/deploy/gateway/ovh/README.md)。

### antigravity 0.1.0 与独立服务 antigravity-hub（:18920）（2026-12-30 已在 server 环境上线，ec2pool 已随 0.3.34 一并上线，尚未晋升 main 发 Release；无核心与插件数据库迁移，antigravity-hub 自有模式迁移 0001–0002；内置默认启用，零 exec / net.direct）

- **独立单二进制服务 `antigravity-hub`（`next/hubs/antigravity`，默认监听 `:18920`，CONTRACTS §181）**：
  - 基于 `next/subhub` 共用底座构建，自带嵌入式双语亮暗主题管理台（`web/`）与 PostgreSQL 16 独立模式 `antigravity_hub`（行主键绑定 AES-256-GCM 加密存储 Google OAuth 令牌与账号代理，Valkey 默认 DB `1` 维护会话与单实例租约 `antigravity_hub:singleton_lease`），用 `next/hubs/antigravity/Dockerfile`（构建上下文 `next/`）产出单二进制镜像或导出二进制。
  - **双通道上游执行（`upstream_engine`: `auto` / `acp` / `utls`）**（后已于上方 `antigravity 0.1.1` 删除内置 `uTLS` 与 `ipinfo.io` 代码，改为全部经官方 `/usr/local/bin/agy` 子进程访问 Google）：支持按账号 `0700` 隔离 `HOME` 目录托管官方 `agy` CLI 的 ACP JSON-RPC 2.0 子进程池（自动拦截本地工具权限请求回复 `cancelled`、`<tool_calls>` 文本工具桥接、会话 protobuf `thoughtSignature` 提取、`socks5h://` 远程 DNS 与按出口地区推导 `TZ`、空闲与轮次回收及 LRU 驱逐），以及内置 Go `uTLS` Cloud Code `v1internal` 连接池（`golang` / `chrome` / `randomized` 指纹、跨模型失效 `thoughtSignature` 400 单次剥离自愈重试、`<identity>` 内部提示词清洗、本地 `:countTokens` 估算）。
  - **防封分类、出口体检与家庭组防连坐**：将 16+ 类上游错误码映射为标准 HTTP 错误——代理不可达、出口受限与代理 HTML 403 统一转为 `502 proxy_error`（防止把代理拦截误判为封号），提示词安全拦截转为 `400 content_policy_violation`（不罚账号、不写 `last_error`），`VALIDATION_REQUIRED` 转为 `403 verification_required`（带 `verify_url`），11 类封禁/受限码转为 `403 account_banned`（带 `appeal_url`），单模型限额 `429 model_quota_exhausted` 原样回显 `X-Antigravity-Hub-Upstream-Model`；提供代理出口 IPv4 `/24` 同子网聚集、污染 IP 与机房/动态轮换 ASN 体检，以及按 `7d` 配额同秒重置时间戳识别 Google One 家庭组并在关联号封禁时前置拦截非探针流量防连坐。
- **内置薄适配插件 `antigravity` `0.1.0`（`next/plugins/antigravity`，`hostCompat: ">=0.3.31 <0.4.0"`，`hostUICompat: "^4.5"`）**：
  - 列入 `next/deploy/docker/build-go.sh` 的 `BUILTIN_PLUGINS` 默认启用（在管理员添加账号前不产生任何动作），不申请 `exec`、`net.direct` 或数据库表；在核心内置 `gemini` 平台注册 `antigravity_oauth` 账号类型（仅限账号所有者自用），原生支持 `/v1beta` 与 `/v1` 的 `:generateContent`、`:streamGenerateContent`、`:countTokens` 共 6 个端点，勾选开放 `openai.chat`、`openai.responses`、`anthropic.messages` 后由核心既有 IR 转换器自动转换互通。
  - Google OAuth 授权要粘贴带 `code` 和 `state` 的完整回调地址，只贴授权码会被拒绝。
  - 支持 Google OAuth 浏览器授权、Refresh Token / JSON 导入（经代理票据下发外层表单代理）与 `agh_ak_...` 单号密钥直接绑定，本地仅保存 `{"account_api_key", "remote_account_id"}`，账号改名、改代理与删除自动同步到 `antigravity-hub`；单模型 429 仅在 `ModelGate` 按映射后模型名局部冷却，同账号其他模型照常可用。
  - **二次验证与探活恢复闭环**：账号遇到 `403 verification_required` 时自动换号并置为 `auto_disabled`（保留 30 天），控制台账号列表徽章、详情标签页与“二次验证与恢复”弹窗展示 `verify_url`（封禁账号展示 `appeal_url`）；完成验证后点击探活（`POST /api/v1/p/antigravity/issue/probe`）经 `antigravity-hub` 实测通过即自动解除 `auto_disabled`、清理异常记录并恢复调度（手动 `disabled` 的账号不会被探活越权开启）。

### grok-hub（新的独立服务）与 grok_build 0.4.0 薄插件（2026-12-30 已在 server 环境上线，ec2pool 已随 0.3.34 一并上线，尚未晋升 main 发 Release；无核心与插件数据库迁移，`grok-hub` 用自己的 PostgreSQL 模式 `grok_hub`；插件协议 4、Host API 11 不变，`grok_build` `hostCompat` 改为 `>=0.3.33 <0.4.0`）

- **⚠️ 升级顺序**（CONTRACTS §180，`PLUGIN-GROK-BUILD.md` 第 4 节）：
  1. 先部署单实例的 `grok-hub`，取得管理密钥 `gkh_adm_...`。`grok-hub` 在内网、局域网或本机地址时，每个 `sup2api` 节点都要设 `SUB2API_GATEWAY_ALLOW_PRIVATE_UPSTREAM=true`。
  2. 所有节点先升级到核心 0.3.33，再升级到 `grok_build` 0.4.0，在插件设置里填 `grok-hub` 的服务地址和管理密钥。
  3. 在插件设置页点“一键同步至 Grok Hub”，或在账号编辑弹窗点“一键导入至 Grok Hub”后保存，把 0.3.x 的账号换成单号密钥 `gkh_ak_...`。
- **⚠️ 行为变化：没有导入的 0.3.x 账号不再转发请求**，导入后恢复。重复同步不会重复建号，也不会用旧令牌覆盖 `grok-hub` 已续期的令牌。旧账号要用“一键同步”或“一键导入”导入，这样才会带上账号代理；不导入直接保存会提示先一键导入或重新授权。
- **`grok-hub`**（源码 `next/hubs/grok`，默认端口 `:18910`）：Grok Build 订阅账号的授权、令牌保管与续期、转发、额度查询和管理台都在一个二进制里，内嵌 `sub2api-grok-cli`（linux/amd64）。基于共用底座 `next/subhub`，管理台支持中英文和亮暗主题。用 `next/hubs/grok/Dockerfile` 构建镜像，或加 `--target grok-hub-bin` 只导出二进制。
- **`grok_build` 0.3.3 → 0.4.0**：
  - 去掉宿主权限 `exec`、`net.direct` 和随包的 `sub2api-grok-cli`，所有请求经核心发给 `grok-hub`；账号只保存单号密钥和 `grok-hub` 账号 ID。原计划的 0.3.4 不再单独发布，它对 `sub2api-grok-cli` 的改动随 `grok-hub` 提供。
  - 令牌续期只由 `grok-hub` 执行，插件不再声明 `refresh`，各节点不会同时续期同一个账号。
  - 除 OAuth、设备码、Web SSO 外，可以直接绑定 `grok-hub` 上已有账号的 `gkh_ak_...` 密钥。
- **多节点共用同一份会话**：一个账号的对话槽位和连接都在 `grok-hub`，不再是每个节点各一份；对话在 `grok-hub` 重启后保留。CLI 请求与官方客户端一致，不保存也不回传 Cookie。客户端身份固定为 `grok-shell/1.0.45 (linux; x86_64)`，不再随节点的系统和架构变化。
- **不同调用方不共用对话**：对话槽位按用户和 API Key 隔离，两个用户传同一个 `prompt_cache_key` 也不会落到同一个对话；带 `previous_response_id` 的续轮留在原来的对话里。
- **传输**：请求头按固定顺序发出（以前顺序随机）；64 KiB 以上的 JSON 请求体由 `sub2api-grok-cli` 用 Zstandard 压缩，响应的 zstd、gzip、br、deflate 都会解码。
- **语音识别可以上传文件**：`/grok/v1/stt` 接受 `multipart/form-data`，表单原样送到 xAI（需要核心 0.3.33）。
- **账号列表显示待处理事项**：封禁、待验证和代理被拒有徽标，附验证或申诉链接。
- **错误更准确，不再误停账号**：
  - 代理返回 HTML 403 或代理连不上时报 `502 proxy_error`，只短暂冷却并换号；内容审核的 403 改报 `400 content_policy_violation`，原因返回给客户端，不影响账号。
  - 授权失效报 `401 upstream_auth_rejected`，封禁报 `403 account_banned`，账号会自动停用。重新授权后要在账号列表手动启用。
  - 429 带 `Retry-After`，分为账号额度用尽 `account_quota_exhausted`（停用到重置）、单个模型额度用尽 `model_quota_exhausted`（只停该模型）和普通限流 `rate_limited`（短暂冷却）。
- **账号启停只由 `sup2api` 管理**：`grok-hub` 没有“禁用”状态，显示的账号状态只供参考，不会据此拦截请求或模型测试。

### codex 0.9.8、SubHub 统一抽象底座（next/subhub + next/subhub-client）与 codex-hub 平迁至 next/hubs/codex（2026-12-30 已在 server 环境上线，ec2pool 已随 0.3.34 一并上线，尚未晋升 main 发 Release；无核心/插件/Hub 数据库迁移，100% 兼容存量 codex-hub 0.9.7 库表、密文 AAD 与 Valkey 键）

- **共用底座**（CONTRACTS §179）：`codex-hub` 的通用部分抽成 `next/subhub`（服务端、Rust 传输桥公共库 `rust-bridge`、管理台 `web-kit`、插件界面助手 `plugin-ui`），插件的 Hub 客户端抽成 `next/subhub-client`，供以后的其他平台 Hub 使用。各 Hub 仍是独立的服务和数据库。
- **⚠️ 构建路径变化**：`codex-hub` 的源码从 `next/plugins/codex/codex-hub` 移到 `next/hubs/codex`，镜像和二进制改用 `next/hubs/codex/Dockerfile` 构建，构建上下文仍是 `next/`。运行配置、数据和部署方式不变，直接替换即可。
- **⚠️ 行为变化：账号失效会真正自动禁用**（`codex` 0.9.7 → **0.9.8**，`hostCompat` 与宿主权限不变，`PLUGIN-CODEX.md` 第 8 节）：
  - 插件只按标准 HTTP 状态码、`Retry-After` 和标准 JSON 错误判断账号。授权被拒、账号密钥无效或待验证时禁用 30 天，封禁时禁用 365 天。
  - 换了新凭证后，因旧凭证被禁用的账号自动恢复；授权失效的账号在重新查到正常用量后也会恢复。
- **单个模型额度用尽只停用该模型**：账号的其他模型继续使用，到重置时间自动恢复，各节点最多 2 秒内一致。账号设了模型映射时同样生效。
- **异常的 `Retry-After` 不再让账号长期停用**：上游 5xx 最多冷却 10 分钟，代理故障最多 30 分钟，普通限流最多 1 小时。没给恢复时间时，代理故障从 1 分钟、限流从 15 秒起，连续发生才逐次延长。额度用尽仍停用到重置时间。
- **超长错误不再丢失封禁和验证信息**：`codex-hub` 自己生成的错误控制在 4 KiB 以内（`message` 最多 1024 字节，超过 2048 字节的链接不写）；插件也能从被截断的错误里读出错误码和验证链接。
- **账号待处理事项**（封禁申诉、验证链接、代理被拒）：账号列表用徽标显示；账号真正恢复可用后才删除，没人处理时会过期（封禁和代理被拒 365 天，验证 30 天）。
- **代理返回 HTML 403 改报 `502 proxy_error`**：代理或边缘网关的拦截页不再被当成账号被拒，账号状态保持不变，插件只短暂冷却并换号。转发、WebSocket、用量查询和模型测试（HTTP、WebSocket、生图）都一致，响应里不带原 HTML。
- **`codex-hub` 断流不再像正常结束**：上游没发完就断开时，客户端会收到 `event: error`（`upstream_bad_gateway`）。
- **Hub 拒绝账号代理时停止转发**：以前 Hub 会继续用旧代理或直连；现在账号停用并显示“代理未同步”，换成可用的代理后自动恢复。因 Hub 管理密钥失效而被拒时，提示里会写明检查管理密钥，修好后重新保存账号代理即可恢复。
- **修复：只提交部分 `codex-hub` 设置时，其余设置被改回默认值**。现在未提交的设置保持原值。
- **网关签名升级**：新签名 v2 另外覆盖用户 ID 和 API Key ID。`codex-hub` 同时接受 v1 与 v2，插件同时发送两种，两者可以按任意顺序升级或回退。
- **`released-check` 计入共用模块**：插件用本地 `replace` 引用的共用模块（如 `next/subhub-client`）和界面引用的 `next/subhub/plugin-ui` 也算进源码摘要，改了它们而没升插件版本时 CI 失败。共用 Go 模块里的非 Go 资源文件也计入；共用源码里出现符号链接时直接报错。
- **三个 Hub 的重复代码收进共用底座**：启动与停机、管理接口、数据面鉴权、令牌续期、授权会话、结构检查只有一份；两个传输桥共用出站地址规则 `rust-net-policy`；`kvstore` 移回 `next/hubs/codex`。上游请求的指纹、请求头和已存数据都不变。
- **CI**：`next CI` 检查 `next/subhub`、`next/subhub-client`、`rust-bridge`、`rust-net-policy`、`web-kit`、`plugin-ui`，并自动发现 `next/hubs/*` 的服务和管理台；新增 `hub-docker` 门禁，构建并启动每个 Hub 的镜像；`next/go.work` 纳入新模块后，漏洞扫描也覆盖它们。

### 核心 0.3.32（2026-12-29 已在 server 与 ec2pool 及两套单实例 `codex-hub` 上线，尚未晋升 `main` 发 Release；无核心数据库迁移，可滚动；界面包 4.6.0、网关仍 0.1.141、插件协议 4、Host API 11、IR 1.1 不变）：Anthropic `/v1/messages` `speed: "fast"` 到 OpenAI `service_tier: "priority"` 协议转换映射

- **核心 0.3.31 → 0.3.32**（CONTRACTS §178）：
  - **Anthropic `speed` 入站协议转换映射**：`sdk/irconv/canon` 解析 Anthropic `/v1/messages` 请求体时将 `"speed": "fast"` 映射为 IR `service_tier` 参数 `"priority"`，转换到所有 OpenAI 协议上游（`openai.chat`、`openai.responses`，含 `codex`、`openai` API Key、`newapi`/`sub2api` 等；`azure_openai` 照旧由插件侧过滤 `service_tier`，`codex-hub` 按模型能力表门控 `"priority"` 并在模型不支持时返回 400 英文错误）时出站写 `"service_tier": "priority"`；`"speed": "standard"` 或 `null` 不产生参数、不记损失，其他字符串记 `other:speed` 损失，非字符串按标量参数错误拒绝，单独携带 `anthropic-beta: fast-mode-*` 头不触发；同时携带 `service_tier`（`auto` / `standard_only`）时 `"speed": "fast"` 优先且与 JSON 键顺序无关；转往 `gemini.generate` 等非 OpenAI 协议按 `other:speed` 记损失，Anthropic 原生直通不经 IR 不受影响；价格表达式 `param()` 在转换前读客户端原始请求体，`/v1/messages` 快速模式加价可配 `param("speed") == "fast"`。
- **插件打包工具 `released-check` 修复**：计算源码摘要时重新计入插件通过本地 `replace` 编译进来的嵌套模块（如 modelcheck 的 `third_party/lmfpd`），不再把没有改动的插件误报为已改动；`codex-hub` 这类独立模块仍不计入。

### codex 0.9.7 与 codex-hub 管理台（2026-12-29 已在 server 与 ec2pool 及两套单实例 `codex-hub` 上线，尚未晋升 `main` 发 Release；`codex` 插件无迁移，`codex-hub` 含迁移 `0003`，自动把存量 `disabled` 账号恢复为 `active`；不要求升级核心（`hostCompat` `>=0.3.31 <0.4.0` 不变），宿主权限不变）：设置文案改用“会话”表述、管理台设置保存修复、双语与亮暗主题、Fast / Ultra Fast 服务等级校验、账号启停只由 sup2api 管理

- **`codex` 0.9.6 → 0.9.7**（`PLUGIN-CODEX.md` 第 3 节）：
  - **移除上游 ChatGPT Codex 通道已下线的默认模型**：从 `codex_oauth` 与 `codex_device` 的 `defaultModels` 中移除上游已下线的 `gpt-5.6-terra` 与 `gpt-5.5`（保留 10 个受支持模型：`gpt-6.3-astra`、`gpt-6.2-astra`、`gpt-6.2-sol`、`gpt-6.1-sol`、`gpt-6.1-terra`、`gpt-6-astra`、`gpt-6-sol`、`gpt-6-luna`、`gpt-5.6-luna`、`gpt-image-2`），`codex-hub` 管理台测模型预设目录（`OFFICIAL_CHAT_MODELS`）同步移除已下线的 `gpt-5.6-terra`、`gpt-5.5` 与 `gpt-5.4`。
  - **设置页与说明改用“会话”表述**：插件设置页与插件说明改用“会话”表述，名称与 `codex-hub` 管理台一致（“客户端会话与连接”、“客户端在线会话保持”等），开关说明写明开启后账号在请求之间保持在线会话并在后台向上游上报客户端活动，关闭后立即停止后台上报，令牌续期等必要请求和正常转发不受影响。设置字段名、默认值和行为都不变。
  - **不再向 `codex-hub` 同步账号状态**：插件不再订阅 `account.status_changed`，新建或修改账号时只同步名称和代理；在 `sup2api` 启用、禁用账号不会向 `codex-hub` 发送请求。
- **⚠️ 行为变化：`codex-hub` 移除账号“禁用（`disabled`）”状态，不再按账号状态拦截请求**：
  - 管理台去掉手动选择账号状态和“已禁用”统计，`active` 显示为“正常”；`PATCH` 里的 `status` 被忽略，`GET /api/v1/overview` 不再返回 `disabled`；迁移 `0003` 自动把存量 `disabled` 账号改为 `active`。以前直接在 `codex-hub` 禁用的账号升级后会恢复可用，需要继续停用的请在 `sup2api` 禁用。
  - 账号处于凭证失效（`auth_expired`）等状态时，请求和测试不再因状态被本地拒绝；令牌到期会先尝试续期，只有没有可用令牌时才返回授权错误；令牌到期前的提前续期被拒时，会话保持不变，到期前也不再重复请求续期。客户端能否使用某个账号统一由 `sup2api` 的账号状态决定。
  - 在 `sup2api` 处于禁用或凭证失效状态的账号可以随时发起模型测试，直接看到上游的真实结果，不再返回 `account_disabled`。
  - 请先升级 `codex-hub` 再升级插件：旧版 `codex-hub` 里已禁用的账号，新插件无法再从 `sup2api` 恢复。
- **⚠️ 行为变化：没有读到 Codex Hub 的配置时，插件设置页不再允许修改这些配置**：以前读取失败时页面显示默认值，保存会用默认值覆盖 Codex Hub 的实际配置。现在读取失败、尚未连接或刚改了服务地址时，这部分设置锁定且不会写入，服务地址和管理密钥仍可修改；保存后重新读取，成功后解锁。更换服务地址时，旧服务的设置不会写到新服务。连接信息已保存但 Codex Hub 没有保存其余设置时，明确提示“连接信息已保存，但远程配置未保存”，不再提示“已保存”。
- **`codex-hub` 设置保存 400 修复**：把 `GET /api/v1/settings` 的响应改一项后整份 `PUT` 回去，不再因只读字段 `configured_originator` / `configured_user_agent` 返回 400；把 `originator`、`user_agent` 清空（恢复内置默认身份）时，请求里一并带回的 `default_*`、`configured_*` 不会再把旧值写回去。
- **`codex-hub` 报错写明原因**：授权会话过期、state 不匹配、设备码未启用、上游返回错误、代理填了内网地址等，中文也写明具体原因，不再只显示“授权流程请求失败”“代理地址格式无效”；设备码轮询失败的提示补上中文。
- **`codex-hub` 管理台双语与亮暗主题**：管理台支持中文、英文切换和亮色、暗色主题。
- **⚠️ 行为变化：旧模型带 Fast 会从放行变为 400**：`gpt-5`、`gpt-5-*`、`gpt-5.1`–`gpt-5.4`、`o1`/`o3`/`o4`、`gpt-4`、`gpt-3.5` 等官方目录外的旧模型，请求里带 `service_tier: "fast"` 或 `"priority"` 以前会放行，现在返回 HTTP 400。升级前请检查客户端配置和参数覆盖：对这些模型去掉 `service_tier`，或换用支持 Fast 的模型。不带 `service_tier`，或值为 `auto`、`default`、`flex` 的请求不受影响。
- **`codex-hub` 支持 Ultra Fast，并按模型校验服务等级**（`PLUGIN-CODEX.md` 第 5.4 节）：
  - `gpt-6.2-sol`、`gpt-6.2-astra`、`gpt-6-astra`、`gpt-6.1-sol` 这 4 个模型可以使用 `service_tier: "ultrafast"`，其他模型返回 400。账号套餐能否使用由上游判断，本地不拦截。
  - 模型不支持的等级、未知等级和非字符串的值，一律返回 HTTP 400 和英文错误说明（`param` 为 `service_tier`），不再静默删除后按标准速度执行。这类错误不会停用或冷却账号。
  - WebSocket 上每一轮单独判断：等级不支持时只拒绝这一轮（返回 `status` 为 400 的 `error` 事件），连接不断开，下一轮可以继续使用。
- **`codex-hub` WebSocket 握手模型名修复**：握手时还没有首帧、只能从 `x-codex-routing-hint` 取模型的连接，不再把后面的 `;tier=…` 一起当成模型名。
- **`codex-hub` WebSocket 被拒后的处理更稳妥**：
  - 首轮被拒后，同一连接上的下一轮按新轮次处理，不再混用被拒那一轮的会话标识；预热帧被拒也不会丢掉模型映射。
  - 首轮一直没有成功的连接最多等待 1 分钟（默认配置），到时以关闭码 1013 断开并释放账号的 WebSocket 名额；核心会在下一轮重新连接，账号不会被冷却或停用。
  - 非字符串的 `service_tier` 在连接上游之前就被拒绝；请求体里重复写 `service_tier` 返回 HTTP 400。
- **⚠️ 部署变化：`codex-hub` 改为单个二进制，自带 `sub2api-codex-cli`**（`PLUGIN-CODEX.md` 第 2.1 节）：
  - 发布的 `codex-hub`（仅 linux/amd64，要求 glibc ≥ 2.36）启动时把 `sub2api-codex-cli` 解包到状态目录并校验，不用再单独分发和挂载。升级时从 compose 删除 `CODEX_HUB_CLI_BIN` 和旧 `sub2api-codex-cli` 的挂载，挂载一个可写、允许执行的持久目录并设为 `CODEX_HUB_STATE_DIR`，再设 `stop_grace_period: 30s`。保留旧的 `CODEX_HUB_CLI_BIN` 会继续使用旧文件。
  - 构建改为只用 `next/plugins/codex/codex-hub/Dockerfile`，产出单二进制镜像；`--target codex-hub-bin` 只导出二进制。`next/Dockerfile` 移除 `codex-cli-bins` 阶段，只保留 `grok_build` 用的 `grok-cli-bins`。（后已于上方 `codex 0.9.8` 将构建路径迁至 `next/hubs/codex/Dockerfile`，并已于核心 `0.3.33` / `grok_build 0.4.0` 删除 `grok-cli-bins`。）
  - 删除不经 `sub2api-codex-cli` 直接连接 OpenAI 的代码和开关 `CODEX_HUB_ALLOW_DIRECT_FALLBACK`；不再从 `PATH`、`./bin`、`runtimes/` 或 `SUB2API_CODEX_CLI` 查找二进制，找不到时启动失败并说明原因。
  - `sub2api-codex-cli` 启动后立即反复崩溃时，`/healthz` 现在会返回 503，以前仍显示正常；`/healthz` 不再返回 `bridge_mode`。
- **`codex-hub` 不再跨轮次发送 `x-codex-turn-state`**：没有会话标识的调用方开始新一轮对话后，该轮的工具调用不再带上前一轮的状态；首轮被本地拒绝后，握手得到的状态也随之清除。
- **`codex-hub` 授权报错格式修复**：上游错误没有错误码时，提示里不再出现连续冒号（如 `status 500: : …`）。
- **`codex-hub` 遥测数据竞争修复**：后台遥测读取账号的代理指纹和安装 ID 时加锁，不再与账号信息更新同时读写。
- **server 环境按序上线核验（2026-12-29，北京时间 16:35–16:45）**：源码 `53d56c2ee8`（PR #121）。先备份 `codex_hub` schema 与 `sup2api` 主库；先升单二进制 `codex-hub`（sha256 `d7c137b6…`，内嵌 `sub2api-codex-cli` `0.180.0`，迁移 `0003` 执行完成），再以清单 `95cc62cb…`、计划 `9a04b466…` 做 `rolling-v1` 零中断升级到核心 `0.3.32` + `codex 0.9.7`。`sup2api` 中禁用的账号 `#162` 模型测试直达上游返回 `200`，双节点冒烟 8/8 `200`、`billed`。回退：核心与插件用 `core-v0.3.31-codex096` 清单建反向计划，`codex-hub` 从 `backup-pre097/` 恢复（两者都回退时先退插件）。备份、摘要与完整步骤见 [OVH 部署记录](next/deploy/gateway/ovh/README.md)。
- **ec2pool 环境按序上线核验（2026-12-29，北京时间 17:21–17:29）**：源码 `53d56c2ee8`。先备份 `codex_hub` schema 与 `sup2api` 主库；先升单二进制 `codex-hub`（sha256 `d7c137b6…`，迁移 `0003` 将 63 个禁用账号恢复为 `active`），再以清单 `881d8f46…`、计划 `61a0ebc5…` 做 `primary-first-v1`（停服约 7.5 秒，rollout `#99`）升级到核心 `0.3.32` + `codex 0.9.7`。`sup2api` 中禁用的账号 `#2`、`#3` 模型测试穿透到上游，不再报 `account_disabled`；分组 1 临时密钥 `#118`（已删 `204`）4/4 `200`、`billed`。回退：核心与插件用 `core-v0.3.31-codex095` 清单建反向计划，`codex-hub` 从 `backup-pre097/` 恢复（两者都回退时先退插件）。备份、摘要与完整步骤见 [ec2pool 部署记录](next/deploy/gateway/ec2pool/README.md)。

### 核心 0.3.31 与 codex 0.9.6 / codex-hub（2026-12-28～29 已在 server 与 ec2pool 两套环境上线，尚未晋升 main 发 Release；无核心数据库迁移，可滚动；界面包 4.6.0、网关仍 0.1.141、插件协议 4、Host API 11 不变）：插件设置级上游白名单、生命周期直连请求、代理票据解析与外部单客户端反代服务 codex-hub Remote-SSOT 解耦

- **核心 0.3.30 → 0.3.31**（CONTRACTS §157.7、§177.1–§177.2）：
  - **清单 `ui.settings.upstreamFields` 与插件设置级上游主机放行**：`manifest.Form`（仅限 `ui.settings`）新增 `upstreamFields`（`sdk/manifest/check/validate.go` `formUpstreamFields` 校验非空去空白顶层键、不重复、不与 `ui.settings.secrets` 重叠，非空时强制 `hostCompat >= 0.3.31`），支持完整 `http(s)://` URL 与裸 `host[:port]` / `[IPv6]:port` 精确主机匹配；核心全出站检查路径（中继、取回、`SendAccountRequest`、`SendPluginRequest`、配额、续期、余额、测试、拉取模型）统一升级为设置级上游感知校验。
  - **`SendPluginRequest`、`ResolveProxyTicket`、纯设置级上游直连出口（`pluginUsesDirectSettingsEgress`）、无票据直连路由取回与 `UpstreamWebSocketReporter`**：新增 `HostService.SendPluginRequest`（`pluginsdk.SendPluginRequest`，允许在 `Init`/`Configure`/`OnEvents`/`HandleHTTP` 任意生命周期不经账号代理直连访问 `ui.settings.upstreamFields` 主机，`grpcruntime.Configure` 预先更新配置快照使 `Configure` 内立即可用）与 `HostService.ResolveProxyTicket`（`pluginsdk.ResolveProxyTicket`，允许已登录控制台路由解封外层表单代理票据获取 `*pluginv1.AccountProxy` 元数据）；对仅声明 `ui.settings.upstreamFields`（无 `externalServices` 与账号级 `upstreamFields`）的平台插件，`accountEgress` 即使在 `accounts.proxy_id != NULL` 时也强制直连 `hub_base_url`，同时保留 `Account.Proxy` 元数据供插件同步给外部 Hub；保留已登录插件路由无票据 `FetchDirectPluginRoute` 及非传输桥插件动态切换 WebSocket 的 `pluginsdk.UpstreamWebSocketReporter`；原生 WebSocket `wsSession.observe` 统一提取 `response.failed` 与 `error` 事件的 `status`/`status_code`（含 `error.*`、`response.error.*` 与限流 `code`/`type` 兜底及 `PluginStatus` 覆盖）与 `headers`/`error.headers`/`response.headers` 嵌套响应头。
- **`codex` 0.8.15 → 0.9.6 与独立单实例服务 `codex-hub`**（`hostCompat: ">=0.3.31 <0.4.0"`，`PLUGIN-CODEX.md`，CONTRACTS §177.3，`next/plugins/codex/AGENTS.md`）：
  - **解耦独立单实例单客户端反代服务 `codex-hub`（`next/plugins/codex/codex-hub`，`0.180.0` 全链路对齐与 Remote-SSOT）**：将官方 `codex-rs` `rust-v0.180.0` 线协议伪装、双栈 `sub2api-codex-cli 0.180.0` 传输桥、OAuth/设备码换码与单飞令牌自动刷新、周配额 `auto_reset` 唯一执行（在途返回 `X-Codex-Hub-Rate-Limit-Shield: auto_reset_inflight` 及 WS 流内 `codex_hub_rate_limit_shield`）、有界会话/根轮次槽池、RFC 6265 Cookie 罐、同账号跨子代理实时密文归属环（`hotEnc` + `cli:enc:<acct>`）及后台 Statsig / OTLP / Analytics 遥测独立为单实例外部服务 `codex-hub`（PostgreSQL 16 行主键绑定 AES-256-GCM AAD 加密 + Valkey 默认 DB 1 持久化 KV 与 `SingletonLeaseGuard` 失主自围栏 + 管理台 Web UI；默认探测模型对齐 `"gpt-6.3-astra"` 且 100% 走原生客户端路径测模型；纳入 `next CI` `plugins` PostgreSQL 16 门禁）。
  - **`codex` 0.9.6 瘦身适配插件、Remote-SSOT、精简凭据、密钥归属强核验与下线模型清理**：移除 `exec`、`net.direct`、`broadcast` 宿主权限、随包 `sub2api-codex-cli` 及账号级 `refresh` / `base_url`；从 `codex_oauth` / `codex_device` `defaultModels` 及 `codex-hub` 控制台测模型预设目录中移除上游 ChatGPT Codex 通道已下线的 `gpt-5.6-sol`（`0.9.6`）；确立 `codex-hub` 为全局 14 项运行参数、客户端身份、代理与单号自动化策略的唯一权威配置源（无启动期反向推送或全量账号 `PATCH` 对账：`Init`/`Configure` 只读拉取 15s TTL `remoteSettings` 与单号策略摘要，提供 `GET`/`PUT /hub/settings`、`POST /account/remote`、`GET /agent/default` 及 `UpstreamWebSocketReporter`）；`sup2api` 本地插件设置仅存 `{"hub_base_url", "hub_api_key"}`，单账号落库收敛为极简绑定 `{"account_api_key", "remote_account_id"}`（`SettingsJson` 归零为 `"{}"`，清单 `sensitiveFields` 同时保留 `access_token`/`refresh_token`/`id_token` 遮蔽未迁移旧行）；`sup2api` 账号可直接绑定 `ProxyID`（`sup2api -> codex-hub` 直连，`/auth/{codex,device}/*` 经 `X-Sub2API-Proxy-Ticket` + `ResolveProxyTicket` 透传表单代理，`account.created` 仅推非空宿主 `name`/`status`/`proxy_url`，`account.updated` 严格仅按 `ChangedFields` 增量同步 `name`/`status`/`proxy`）；任何带 `remote_account_id` 的管理修改/绑定/删除强制经 `GET /api/v1/account/self` 或 `X-Codex-Hub-Verify-Key-Hash` 核验单号密钥归属，且弹窗未点保存前绝不提前改写 `hub_binding`；补齐 `X-Codex-Hub-*` 跨月订阅续期头（15m TTL）、`auto_history` 合并去重、`401 upstream_auth_rejected` 自动禁用、`7d` 满额 `auto_reset` 异步去抖刷配额与 5s L1 缓存 TTL。
  - **HTTP 400 修复、`encrypted_rectify_enabled` 边界统一与单客户端/跨跳安全审计加固**：`codex_output_schema` 无条件保留 `text.format.schema` 全部 JSON Schema 关键字与显式/缺省 `strict: false`；`sub2api-codex-cli` 在 `response.output_item.done` 0ms 增量上报同号子代理密文；HTTP `200 text/event-stream` 按 `32 MiB` 空行分界事件帧校验携带完整合法 JSON 载荷的 `response.completed`/`response.incomplete`（含 `response.done` 与流式生图终态）才判定完成并归还连接租约；无状态 HTTP 直调携带非空 `previous_response_id` 直接返回 `HTTP 400 invalid_request_error`（严禁服务端存明文聊天记录拼接历史，仅原生 WS 与核心 `wsBridge` 支持续接）；客户端参数 `4xx` 不再污染 `gpt_accounts.last_error`；跨号/不可信历史密文的预剥离与 400 重试剥离统一归口受 `encrypted_rectify_enabled` 控制。出站 `analytics_enabled` 100% 由 `codex-hub` 自身 `telemetry_enabled` 唯一决定（禁透传下游值，关闭时保留元数据骨架写 `false`、立即停发 OTLP 且持久化遥测截止水位保证重启/重开零补发，下游 `workspaces`/Git/`traceparent`/私有工具与 MCP 名永久无条件清洗）；经 `X-Codex-Hub-Gateway-Sig` 核验的 `(UserID, APIKeyID)` `CallerScope` 对全部外部会话/线程 ID（含自带合法 UUIDv7）做确定性加盐隔离并在 `ResponseLineage` 校验归属，`x-codex-turn-state` 严格限同一用户轮次内续步并在新轮次清空/屏蔽；`X-Codex-Hub-WS-Init` 硬封顶 `<= 2500B` 且入口即剥离；Valkey 严禁序列化明文 `ProxyURL`（`Persona.ProxyURL` `json:"-"`，仅存 `ProxyFP`）或明文令牌，换绑不同 `ChatGPTAccountID` 全量清理 `thr:meta / thr:rs / thr:init / resp: / cli:enc / cli:ws:`、清空在途轮次记录与发送队列并校验出站 `ChatGPTAccountID` 身份阻断旧事件外发，新增 `next/plugins/codex/AGENTS.md` 固化七大架构红线。
  - **构建与 CI 流水线瘦身**：核心镜像 `build` 阶段、`build-go.sh`、`package-plugin.sh` 与 `next-release.yml` 移除 `codex` 插件随包 `sub2api-codex-cli` 注入，`next/Dockerfile` 一并移除 `codex-cli-bins` 阶段；`codex-hub` 改由 `next/plugins/codex/codex-hub/Dockerfile`（后已于上方 `codex 0.9.8` 平迁至 `next/hubs/codex/Dockerfile`）构建单二进制镜像，或用 `--target codex-hub-bin` 导出二进制。CI 由 `rust-check` 与 `rust-release` 校验静态 TLS，`rust-release` 另外验证单二进制内嵌，`next-ci.yml` 的 `server` 与 `server-race` 不再等待 `rust-release` 串行产物。

### 商店插件补丁版本：用 x/net v0.64.0 重新打包（GO-2026-7051）、relay 0.6.3 与 guard 0.5.2 热路径优化（尚未晋升 main 发商店 Release；不随核心内置，核心版本不变）

- **插件**：不在内置清单（`build-go.sh` 的 `BUILTIN_PLUGINS`、`BUILTIN_PLUGINS_INSTALL_ONLY`）里的 5 个插件，已发布的商店包（GitHub Release `plugin-<key>-v<版本>`）仍是 `golang.org/x/net` v0.60.0 构建；它们的 `go.mod`/`go.sum` 已升至 v0.64.0，升补丁版本以便重新打包、登记：azure_openai 0.3.1 → **0.3.2**、bedrock 0.3.1 → **0.3.2**、guard 0.5.0 → **0.5.2**、relay 0.6.1 → **0.6.3**（`0.6.3` 在核心 `0.3.28` 中同步新增 `protocolSwitches` `count_tokens` 开关，`hostCompat` 为 `>=0.3.28 <0.4.0`、`hostUICompat` 为 `^4.6`）、vertex 0.3.1 → **0.3.2**（商店 `index-main`、`index-develop` 里最新分别是 azure_openai 0.3.1、bedrock 0.3.1、relay 0.6.1、vertex 0.3.1；guard 不在索引里，只发过 Release，最新 0.5.0）。azure_openai、bedrock、vertex 3 个插件自身代码、迁移、界面与 `hostCompat`（`>=0.3.0 <0.4.0`）都不变；guardtest 构建随之改为 `0.5.2-test`（e2e `guard.go`）。
- **`guard` 0.5.2 热路径优化**（合并 `0.5.1` 补丁，`hostCompat` 仍为 `>=0.3.0 <0.4.0`）：`OnEvents` 从逐事件循环执行 SQL 改为单事务批量幂等插入 `processed_events`（`clause.OnConflict` + `clause.Returning{}`）与内存聚合后单次批量累加 `stats_minutely`（最多 2 条 SQL）；基于 `regexp/syntax` 为大小写不敏感 `(?i)` ASCII 正则提供字面量分支 `strings.Index` 与小写 AST RE2 前缀加速（非安全 Unicode 折叠字符自动回退原正则，匹配结果与片段字节偏移 100% 一致）；空规则集跳过请求体转小写分配。
- **bedrock 随 SDK 带上的变化**：bedrock 的 Converse 路径（非 Claude 模型）用 `sdk/irconv` 的内置 Anthropic 入站解析（`sdk/irconv/canon`），新包会带上 PR #65 的 canon 改动：入站 Anthropic 请求去掉 Claude Code 的 `x-anthropic-billing-header: ` system 块（每次请求都变，转给别的上游会让提示前缀每轮不同）。会话缓存键（`SetSessionCacheKey`）只由核心网关调用，bedrock 不用；OpenAI 构建器里超长 `prompt_cache_key` 取 SHA-256 的改动 bedrock 也用不到。这些都在插件进程内生效，不依赖新的宿主行为，所以 `hostCompat` 不变。其余 SDK 新增（`KVCompareAndSwap`、账号探测）这 5 个插件都没有调用。
- **发布**：合进 `main` 后 `plugin-release.yml` 发 Release `plugin-azure_openai-v0.3.2`、`plugin-bedrock-v0.3.2`、`plugin-guard-v0.5.2`、`plugin-relay-v0.6.3`、`plugin-vertex-v0.3.2`，再向 sup2api-plugin 的 `develop` 登记（guard 照旧不登记）。

## 2026-12-27

### codex 0.8.15（2026-12-27，server 集群 + ec2pool 集群零中断上线，商店正式与测试频道已登记；`d327887afd`；无迁移，核心保持 0.3.30、网关仍 0.1.141、`hostCompat` `>=0.3.21 <0.4.0` 与宿主权限不变）：认证方式改名 OAuth 并设为新建账号默认首选项

- **`codex` 0.8.14 → 0.8.15**（复用随包 `sub2api-codex-cli` 0.180.0，`PLUGIN-CODEX.md` 第 64 节，CONTRACTS §172.3）：
  - **认证方式改名 `OAuth` 并前置为默认项**：`codex_oauth` 的认证方式标签（`authMethodLabel`）由 `Codex` 改为 `OAuth`，账号类型标签（`label`）同步改为 `ChatGPT（Codex） · OAuth` / `ChatGPT (Codex) · OAuth`；`manifest.json` 中 `accountTypes` 顺序调整为 `[codex_oauth, codex_device]`（`ui.slots`、`ui.accountActions` 与控制台开发 mock `web/mock/codex.ts` 同步），新建 ChatGPT（Codex）账号时左侧首项为 `OAuth` 并默认选中，`设备码` 移至右侧第二项；存量账号类型 ID、凭证格式与授权接口不变。
- **商店发布、双集群上线核验与回退**：
  - **商店发布与门禁核验**：`main` `d327887afd` / `develop` `f0bbd7db33`（PR #117 `f0bbd7db33`、晋升 PR #118 `d327887afd`；GitHub Actions `next CI` 与 `Security Scan` 全绿）；`plugin-release.yml` 发布 `plugin-codex-v0.8.15`（`codex-0.8.15-linux-amd64.s2plugin` `d4874222b6f3ed6d457751c46821de87168001d42d231b056efd83d25dd652cb`，`source_digest` `abb32aacc33d7a43218d790424a6abc3a5a110a629101dd2c68d8007800e9377`），并经 `sup2api-plugin` PR #31、#32 同步至 `index-develop`（`a48840c`）与 `index-main`（`b1bccbc`）。两集群本机容器化构建产出的 `codex 0.8.15` 双架构 Go 插件二进制逐字节一致（amd64 `5f467e0c5a42c2edd7402bfdcf718255211998bc99fc622c6fdedf67662cc645` / arm64 `9d87abc542693bd6be82ae7736ed71b8f2425159af99076bce1988040c73a442`，均嵌 `golang.org/x/net v0.64.0`），随包 `sub2api-codex-cli 0.180.0` 复用 `0.8.14` 构建产物并通过静态 TLS 校验。
  - **server 集群 rolling-v1 零中断上线**（北京时间 16:06–16:14，`sup2api-ccp` + `sup2api-1`）：升级前在线备份 `before-codex-0.8.15-20261227T080652Z.dump`（924,884,400 字节，0600，`pg_restore --list` 927 条，sha256 `4b02bec71038c1fcf9c7cdba7482e1c3acd45ddc57da132921f2a2b91da28872`）；新打包并由 `sup2api-plugins-2026`（`trust.pub` `fcb98208…7b08`）签名 `codex-0.8.15.s2plugin`（`32fb026772ab6ef1bfc5482ac04cf0fc88f45dd29d9347ef4397957484d3c0f1`，内容摘要 `4b3aba0312b919a107c2b0cb7397a3061f4e0332cfa5bfb5fbdb790eaadb51a9`，复用 `sub2api-codex-cli` `e7a0533c…8939`），`bin/sub2api`、`bin/sub2api-plugin` 与其余 11 个内置包逐字节复用 `own-0.3.30`，清单 **`d2ae3b4e054c76a08cb07a4cf2ac1f0b2803d5f884622d67517cc864d6becef1`**（release `core-v0.3.30-codex0815`，bundle `19c19e747b23292efd99f463fc97a656585d50e88ba980db2be7f5312005d6a0`）。预检 `rolling-v1` 零阻断（expected_revision 685），计划 `022febe30f957ba44cd40405a8f1c1be`（`16:10:02.7–16:12:11.6`）先切 `sup2api-ccp`、无损排空 `sup2api-1` 在途请求后切换，本机 `3130`（544/544）与公网 `api.prophey.ai`（427/427）`/readyz` 全程 `200` **中断 0 秒**；内置同步（rollout `#388`）将两节点升至 **codex 0.8.15**。两节点核心 `0.3.30`、10 个启用插件全部 `active`、`restarts: 0`，`DB-INVARIANTS-IDENTICAL`、`FP-IDENTICAL`、`BILLING-SETTINGS-IDENTICAL`、`CODEX-SETTINGS-IDENTICAL`、`AUTHURL-ORDER-OK`；`GET /api/v1/account-types` 实测返回 `[codex_oauth (OAuth), codex_device (设备码)]`（`SERVER-ACCOUNT-TYPES-OAUTH-DEFAULT-OK`）；分组 9 与分组 22 临时密钥（`#221`、`#222`，均已删 `204`）双节点流式与非流式 8/8 `200`、`billed`（`anthropic@0.6.4`、`codex@0.8.15` `gpt-5.6-sol` 及线上 `gpt-6.3-astra`，账本 `#4068473`–`#4068486` 与余额差值 `1.32839150` 精确闭合，窗口期 91/91 `200`，`5xx = 0`、`429 = 0`、`401 = 0`、`499 = 0`），新增事件死信 0 条、`audit_logs` 后台刷屏 0 条，两节点（`sup2api-1` 与 `sup2api-ccp`）日志均 `ERROR 0`、`panic 0`。
  - **ec2pool 集群零停机在线热升级**（北京时间 16:07–16:12，`10.60.1.7:18080` 单节点 `node-a`）：新打包并由 `sup2api-ec2pool-2026`（`trust.pub` `2214b9b9…03ad`）签名 `codex-0.8.15.s2plugin`（`92eef48dbfcd74d9b6cc12616323a470718314c8fb23358b02205b76de63555d`，内容摘要 `80933bc71374b1632b29ab962cd6978d6186e40e975437f5f6b8fd1e66de664d`，复用 `sub2api-codex-cli` `3f010657…6075`），经管理 API 审查上传并执行 `POST /api/v1/plugins/codex/upgrade {"version":"0.8.15"}`（rollout `#96`，`1.29s` 收敛），核心 `0.3.30` 零停机（**中断 0 秒**，本机 `18080` 12/12 与公网 `sslip` 12/12 `/readyz` 全程 `200`）热切换至 **codex 0.8.15**（7 个启用插件全部 `active`、`restarts: 0`，`DB-INVARIANTS-IDENTICAL`，`CODEX-SETTINGS-IDENTICAL`，`AUTHURL-ORDER-OK`，`GET /api/v1/account-types` 实测 `ACCOUNT-TYPES-OAUTH-DEFAULT-OK`）；分组 1 `gpt-6.3-astra` 临时密钥（`#116`，已删 `204`）携带下游 `X-Forwarded-For`/`Accept-Language`/`X-B3-TraceId` 头经本机 `18080` 与公网 `sslip` 流式与非流式 `/v1/responses` 4/4 `200`、`billed`（`codex@0.8.15`，账号 `#76`，使用记录 `#836884`–`#836887`，账本 `#1935305`–`#1935308` 与余额差值 `0.00115200` 精确相等），新增事件死信 0 条、`audit_logs` 后台刷屏 0 条，日志 `ERROR 0`、`panic 0`。
  - **回退**：无迁移、能力集与权限不变；如需回退至 `0.8.14`，可直接执行 `POST /api/v1/plugins/codex/upgrade {"version":"0.8.14"}`（或 server 用 `codex-0.8.14` 清单 `d2f6a5ff1fa709d46fe3b1f9e51fd38556b8c9ace708e019db8dc5c6319dc0c0` 建 `rolling-v1` 反向计划），均零中断、无需恢复数据库备份。

### codex 0.8.14（2026-12-27，server 集群 + ec2pool 集群零中断上线，商店正式与测试频道已登记；`7fbea326ee`；无迁移，核心保持 0.3.30、网关仍 0.1.141、`hostCompat` `>=0.3.21 <0.4.0` 与宿主权限不变）：升级对齐官方 `codex-rs` 0.180.0、原生 Codex 生图/改图端点、按 OS 身份收敛 TLS 指纹与多租户遥测加固

- **`codex` 0.8.13 → 0.8.14**（含 `sub2api-codex-cli` 0.180.0，`PLUGIN-CODEX.md` 第 63 节，CONTRACTS §172.3）：
  - **对齐官方 `codex-rs` `rust-v0.180.0` 线协议**：出站 `version`、默认 `User-Agent`、随包 `sub2api-codex-cli` 与前端预设目录统一升至 `0.180.0`；请求体 `client_metadata["x-codex-turn-metadata"]` 对齐 `#68594` 新增 `sampling_request_id` 与已校验 `predecessor_response_ids`（请求头与非 `turn` 请求严格省略，默认省略 `tool_namespaces_info`），并对齐 `#68884` 新增 `auto_review_enabled`；同步 `0.180.0` `models.json`、工具 JSON Schema 规范化、`include` 白名单与历史回放条目 `turn_id` passthrough；保持下游原生提示词（不注入官方系统提示词）并保留 `<environment_context>` 中的 `<cwd>`/`<shell>`/`<filesystem>` 工具上下文（仅脱敏 `<shell_version>`、时区/日期及媒体包装标签本地 `path`）。
  - **官方原生生图与改图端点（纯 `passthrough` + 传输桥流式 SSE 封装）**：废弃借道 `gpt-6-luna` `/responses` 工具转换生图的旧路径，`codex_device` 与 `codex_oauth` 原生声明 `images_generations`、`images_edits` 端点并直连 `POST /backend-api/codex/images/{generations,edits}`（模型 `gpt-image-2`，保持 `answer: "passthrough"` 与原能力集不变，由 `sub2api-codex-cli` 透明封装 `stream: true` SSE，兼容非流式 JSON、流式 SSE、控制台双模型测试及图片/文本分项 token 计费）。
  - **按 OS 身份收敛 TLS 指纹与连接池加固**：`sub2api-codex-cli` 对 macOS / Windows `User-Agent`（含默认 `MacOS · Desktop`）、无 `User-Agent` 登录请求与自定义 CA 自动启用 `rustls 0.23.46 + aws-lc-rs + X25519MLKEM768`（HTTP/2），Linux `User-Agent` 保持静态 OpenSSL（HTTP/1.1）；HTTP 连接池按 `(account_id, proxy_fp)` 收敛并为同轮连接增加完整 SSE 终态租约门控。
  - **`0.180.0` Statsig / 分析遥测升级与多租户共享特征收敛**：默认开启 `Feature::StatsigGates`（冷启动 `POST /backend-api/wham/statsig/bootstrap` + 活跃期 10m `POST ab.chatgpt.com/v1/initialize` 对齐 `oai-statsig-rust-client 0.1.1` 请求头白名单与 `(ProxyFP, PersonaHash)` 代理隔离 + 4 项 `codex.statsig.*` OTLP 指标，禁用 `/v1/rgstr`）；`codex_turn_event` 对齐全部 84 字段并补齐 `codex.tools.registered`、生图遥测与多步外部工具 `sampling_request_count` / `tool_blocking_ms` 耗时守恒；锁旧版本账号（`< 0.180.0`）自动门控 `0.180.0` 专属特征，加固 `AccountInstallationID` 随机盐轮换、UUIDv7 非固定抖动、非滑动 `6h..10h` 驻留上限与去同步化周期轮询；`SessionSlotPool` 消除跨租户 `thread-id` 串号，系统探测专用复用 `ProbeThreadID`。
- **商店发布、双集群上线核验与回退**：
  - **商店发布与门禁核验**：`main`/`develop` `7fbea326ee`（PR #114 `1d45d0e201`、晋升 PR #115 `7fbea326ee`；GitHub Actions `next CI` 与 `Security Scan` 全绿）；`plugin-release.yml` 发布 `plugin-codex-v0.8.14`（`codex-0.8.14-linux-amd64.s2plugin` `6367606e326a7633befccd360013880d003992463b01c96b6869a3dec3376bbd`，`source_digest` `5034d10b6ee86e80d8bd1265d2ccbcfb1deb5214982214ddade82f122d88c5ec`），并经 `sup2api-plugin` PR #29、#30（`f44a47e`）同步至 `index-develop` 与 `index-main`。两集群本机容器化构建产出的 `codex 0.8.14` 双架构 Go 插件二进制逐字节一致（amd64 `90be9b7817dee3eeb777381370f9a7bde0b41be64d3caff1dc1b88715385f059` / arm64 `db855a3d2391f787242406b0489965503d9110c7c637472226d1870102cc31d4`，均嵌 `golang.org/x/net v0.64.0`），新编 `sub2api-codex-cli 0.180.0` 均通过 `next-check-static-tls.sh` 静态 OpenSSL 与 `aws-lc` TLS 校验。
  - **server 集群 rolling-v1 零中断上线**（北京时间 14:06–14:16，`sup2api-ccp` + `sup2api-1`）：升级前在线备份 `before-codex-0.8.14-20261227T060622Z.dump`（847,583,488 字节，0600，`pg_restore --list` 927 条，sha256 `667befed3e2a8346bfbc3ff418416dbcc37802ddffc36d5aa5fae96b4fbb0edf`）；新打包并由 `sup2api-plugins-2026`（`trust.pub` `fcb98208…7b08`）签名 `codex-0.8.14.s2plugin`（`6e3d21e1e449b75315072eba00ab5efacdf3235e4ec703b94eab9bc0997d793f`，内容摘要 `211e48e24ed1e88a540281a886c5ac0169529f4ea43d24c86b7b37a0976a43c4`，`sub2api-codex-cli` `e7a0533c4a2ddc71ead89d7b65f7be06e3e7c8abc6bda0d0b43c5a65259e8939`），`bin/sub2api`、`bin/sub2api-plugin` 与其余 11 个内置包逐字节复用 `own-0.3.30`，清单 **`d2f6a5ff1fa709d46fe3b1f9e51fd38556b8c9ace708e019db8dc5c6319dc0c0`**（release `core-v0.3.30-codex0814`，bundle `a7f6654f96d213701a9db19d198fffb6c4592d17c0058ab6b02632122b1d7afd`）。预检 `rolling-v1` 零阻断（expected_revision 683），计划 `a821269689d2311471a1290bfcf55800`（`14:09:04.7–14:15:06.2`）先切 `sup2api-ccp`、无损排空 `sup2api-1` 在途长流后切换，本机 `3130`（1472/1472）与公网 `api.prophey.ai`（1155/1155）`/readyz` 全程 `200` **中断 0 秒**；内置同步（rollout `#387`）将两节点升至 **codex 0.8.14**。两节点核心 `0.3.30`、10 个启用插件全部 `active`、`restarts: 0`，`DB-INVARIANTS-IDENTICAL`、`FP-IDENTICAL`、`BILLING-SETTINGS-IDENTICAL`、`CODEX-SETTINGS-IDENTICAL`；`GET /api/v1/p/codex/agent/default` 实时返回 `Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)`，`AUTHURL-ORDER-OK`（`originator=Codex Desktop`）；分组 9 临时密钥（`#220`，已删 `204`）双节点流式与非流式 4/4 `200`、`billed`，线上 `codex@0.8.14`（`gpt-6.3-astra`、`gpt-5.6-sol`）流式与非流式 `200`、`billed`（账本 `#4064730`–`#4064738` 与余额差值 `0.15299120` 精确闭合，窗口期 73 次请求 `5xx = 0`、`429 = 0`、`401 = 0`），新增事件死信 0 条、`audit_logs` 后台刷屏 0 条，两节点（`sup2api-1` 与 `sup2api-ccp`）日志均 `ERROR 0`、`panic 0`。
  - **ec2pool 集群零停机在线热升级**（北京时间 14:08–14:12，`10.60.1.7:18080` 单节点 `node-a`）：新打包并由 `sup2api-ec2pool-2026`（`trust.pub` `2214b9b9…03ad`）签名 `codex-0.8.14.s2plugin`（`4174e563a0f5d6ed6522e7e264bc4d0553c306df86e5c2a407f2fd4abd7a57c6`，内容摘要 `de6ad2e700c9da8fdf363f883e66a3781b7f523dc7a056b4eed28022f5555660`，`sub2api-codex-cli` `3f010657be6967d210ba8d77f807a8a225c6ac78bb5e18ef083b8ee83ada6075`），经管理 API 审查上传并执行 `POST /api/v1/plugins/codex/upgrade {"version":"0.8.14"}`（rollout `#95`，`1.29s` 收敛），核心 `0.3.30` 零停机（**中断 0 秒**，本机 `18080` 15/15 与公网 `sslip` 15/15 `/readyz` 全程 `200`）热切换至 **codex 0.8.14**（7 个启用插件全部 `active`、`restarts: 0`，`DB-INVARIANTS-IDENTICAL`，`CODEX-SETTINGS-IDENTICAL`，`AUTHURL-ORDER-OK`）；分组 1 `gpt-6.3-astra` 临时密钥（`#115`，已删 `204`）携带下游 `X-Forwarded-For`/`Accept-Language`/`X-B3-TraceId` 头经本机 `18080` 与公网 `sslip` 流式与非流式 `/v1/responses` 4/4 `200`、`billed`（`codex@0.8.14`，账号 `#76`，使用记录 `#836876`–`#836879`，账本 `#1935297`–`#1935300` 与余额差值 `0.00121600` 精确相等），新增事件死信 0 条、`audit_logs` 后台刷屏 0 条，日志 `ERROR 0`、`panic 0`。
  - **回退**：无迁移、能力集与权限不变；如需回退至 `0.8.13`，可直接执行 `POST /api/v1/plugins/codex/upgrade {"version":"0.8.13"}`（或 server 用 `codex-0.8.13` 清单 `23f9c1f0ab99a9c0b7302369392d1eac7b8bf998a93d4cff9735259d3f41b6f6` 建 `rolling-v1` 反向计划），均零中断、无需恢复数据库备份。

## 2026-12-26

### codex 0.8.12–0.8.13（2026-12-26，server 集群 + ec2pool 集群零中断上线，商店正式与测试频道已登记；`86ec05bcce`；无迁移，核心保持 0.3.30、网关仍 0.1.141、`hostCompat` `>=0.3.21 <0.4.0` 与宿主权限不变）：默认身份切换为 MacOS · Desktop、恢复 5 套多平台官方预设、传输桥下游穿透头清洗与 HTTP 加密内容整流

#### codex 0.8.13

- **`codex` 0.8.12 → 0.8.13**（含 `sub2api-codex-cli` 0.179.0，`PLUGIN-CODEX.md` 第 62 节，CONTRACTS §172.2）：
  - **传输桥下游反代/语言/追踪头剥离**：`sub2api-codex-cli` 在 HTTP 桥接与 WebSocket Upgrade 握手双路径新增剥离 `cf-connecting-ip`、`accept-language`、`x-forwarded-for`、`x-real-ip`、`x-client-ip`、`true-client-ip`、`forwarded`、`x-request-id`、`x-correlation-id`、`x-b3-traceid`、`x-b3-spanid`、`x-amzn-trace-id`（保留 `x-client-request-id`），阻断下游网关真实 IP、客户端语言偏好与链路追踪头穿透至上游。
  - **默认身份改为 `MacOS · Desktop` 并恢复多平台预设**：内置默认 `Originator` 切换为 `Codex Desktop`、默认 `User-Agent` 切换为 `Codex Desktop/0.179.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)`（新授权账号在“全局配置”模式下保留空 UA 跟随全局配置；旧默认存储的 `"originator": "codex-tui"` 在 UA 跟随新默认桌面端时自动归零为 `"Codex Desktop"`）；前后端解除 `0.8.11` 引入的 `linux_only` 限制，恢复 `MacOS · Desktop`（默认）、`MacOS · CLI`、`Linux · CLI`、`Windows · Desktop`、`Windows · CLI` 5 套官方预设（终端选项严格收敛为官方 `terminal-detection` 真实标识，随机按钮按 macOS 60% / Windows 30% / Linux 10% 加权抽取）。

#### codex 0.8.12（随本次自 0.8.11 一并上线）

- **`codex` 0.8.11 → 0.8.12**（`PLUGIN-CODEX.md` 第 61 节，CONTRACTS §172.2）：会话换到另一个 ChatGPT 账号后，上游可能无法解密历史里的加密内容并返回 400。随包 `sub2api-codex-cli` 现在会去掉这些内容，用同一账号重发，最多重发 2 次：先只去掉错误点名的那一条，仍失败或找不到时去掉全部。对平台仍是一次请求、一条使用记录，不换号。
- **新设置“加密内容整流”**（`encrypted_rectify_enabled`，默认打开，旧设置没有这个键也按打开处理）：保存后对新请求生效；关闭后 400 原样返回。仅 HTTP，WebSocket 不处理；失效密文的记录只在本节点内存里（1 小时过期，最多 256 个账号、每账号最多 2048 条）；去掉的内容无法恢复。

#### 商店发布、双集群上线核验与回退

- **商店发布与门禁核验**：`main`/`develop` `86ec05bcce`（PR #112 `d0f4324e49`、晋升 PR #113 `86ec05bcce`；GitHub Actions `next CI` 与 `Security Scan` 12/12 全绿）；`plugin-release.yml` 发布 `plugin-codex-v0.8.13`（`codex-0.8.13-linux-amd64.s2plugin` `f220fe9420a845ecafbc0345040e35ce58eee32a80f4286d25d0b09ecaea1406`，`source_digest` `4fdf3b5d161d488aac7fdd31c4700492c5545813b0b4cf24a404f546e72ef4c9`），并经 `sup2api-plugin` PR #27、#28（`a71a9ca`）同步至 `index-develop` 与 `index-main`。两集群本机容器化构建产出的 `codex 0.8.13` 双架构 Go 插件二进制逐字节一致（amd64 `9d5abd8b6294ecb14eea5667e12755fc18ef0f7f721f1a93c623ebc457696868` / arm64 `0f4aea2b70b7ddde1c05f2c83580d886e260ef9b35b187e6af3f8a024aea9810`，均嵌 `golang.org/x/net v0.64.0`），新编 `sub2api-codex-cli 0.179.0` 均通过 `next-check-static-tls.sh` 静态 OpenSSL TLS 校验。
- **server 集群 rolling-v1 零中断上线**（北京时间 15:40–15:54，`sup2api-ccp` + `sup2api-1`）：升级前在线备份 `before-codex-0.8.13-20261226T073748Z.dump`（758,892,040 字节，0600，`pg_restore --list` 927 条，sha256 `480f920c656145b51675b554d8cb228a19cb878f2fb356cac1b4016a35d89b54`）；新打包并由 `sup2api-plugins-2026`（`trust.pub` `fcb98208…7b08`）签名 `codex-0.8.13.s2plugin`（`5501da51834facc53125d557e606a4bed95159456c4ccca0fac05af50ff951ac`，内容摘要 `1cadf4ee2025ee8eac95afab92bd7ee31549bff9d1a3729e7dd8839af486bf62`，`sub2api-codex-cli` `e3129cc55998f319b4e3f05097da082446f013aeae08920c1421975f3973fe77`），`bin/sub2api`、`bin/sub2api-plugin` 与其余 11 个内置包逐字节复用 `own-0.3.30`，清单 **`23f9c1f0ab99a9c0b7302369392d1eac7b8bf998a93d4cff9735259d3f41b6f6`**（release `core-v0.3.30-codex0813`，bundle `306e1015884760a0e65171e10234178e408242823db77f6105a502d372623c51`）。预检 `rolling-v1` 零阻断（expected_revision 681），计划 `4017d7e8085c7c1c4380d8a122a1d740`（`15:40:30.8–15:51:20.0`）先切 `sup2api-ccp`、无损排空 `sup2api-1` 在途长流后切换，本机 `3130`（2620/2620）与公网 `api.prophey.ai`（2056/2056）`/readyz` 全程 `200` **中断 0 秒**；内置同步（rollout `#386`）将两节点升至 **codex 0.8.13**。两节点核心 `0.3.30`、10 个启用插件全部 `active`、`restarts: 0`，`DB-INVARIANTS-IDENTICAL`、`FP-IDENTICAL`、`BILLING-SETTINGS-IDENTICAL`、`CODEX-SETTINGS-IDENTICAL`；`GET /api/v1/p/codex/agent/default` 实时返回 `Codex Desktop/0.179.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)`，`AUTHURL-ORDER-OK`（`originator=Codex Desktop`）；分组 9 临时密钥（`#218`，已删 `204`）双节点流式与非流式 4/4 `200`、`billed`（账本精确闭合），新增事件死信 0 条、`audit_logs` 后台刷屏 0 条，两节点日志均 `ERROR 0`、`panic 0`。
- **ec2pool 集群零停机在线热升级**（北京时间 15:45–15:54，`10.60.1.7:18080` 单节点 `node-a`）：新打包并由 `sup2api-ec2pool-2026`（`trust.pub` `2214b9b9…03ad`）签名 `codex-0.8.13.s2plugin`（`6e057629cf2471fdd98430c29c14a91c522971fe1160b8ef8e61d5845006ed02`，内容摘要 `655f25ccc88b71113ddb4ecd0946ee63ef3ef511ce6388f3ad5cac61249a355c`，`sub2api-codex-cli` `9fce56bb88bd714d5f4b1d15a9999f915895c1a3d2dec874edfeb5adc410046c`），经管理 API 审查上传并执行 `POST /api/v1/plugins/codex/upgrade {"version":"0.8.13"}`（rollout `#94`，`1.29s` 收敛），核心 `0.3.30` 零停机（**中断 0 秒**）热切换至 **codex 0.8.13**（7 个启用插件全部 `active`、`restarts: 0`，`DB-INVARIANTS-IDENTICAL`，`AUTHURL-ORDER-OK`）；分组 1 `gpt-6.3-astra` 临时密钥（`#114`，已删 `204`）携带下游 `X-Forwarded-For`/`Accept-Language`/`X-B3-TraceId` 头经本机 `18080` 与公网 `sslip` 流式与非流式 `/v1/responses` 4/4 `200`、`billed`（`codex@0.8.13`，账本 `#1934972`–`#1934975` 与余额差值 `0.00121600` 精确相等），新增事件死信 0 条、`audit_logs` 后台刷屏 0 条，日志 `ERROR 0`、`panic 0`。
- **回退**：无迁移；如需回退至 `0.8.11`，需先将可能新保存的非 Linux `user_agent` 切回 Linux 预设或清空（以及若保存过 `encrypted_rectify_enabled` 则先移除该键），再执行 `POST /api/v1/plugins/codex/upgrade {"version":"0.8.11"}`（或 server 用 `own-0.3.30` 清单 `e4dff1e6e8a844da949a8c8cd1fba5bf7a97936e89e4c4cace74526d455b7fb4` 建 `rolling-v1` 反向计划），均零中断、无需恢复数据库备份。

## 2026-12-25

### 核心 0.3.30（2026-12-25，server 集群 + ec2pool 集群上线；`5c0a72238c`；无迁移，server 双节点 rolling-v1 零中断、ec2pool 单节点 primary-first-v1；内置插件 codex 0.8.11、modelcheck 0.3.8，界面包 4.6.0、网关仍 0.1.141、插件协议 4、Host API 11 不变）：单客户端特征全链路收敛、请求体异构指纹清洗、内置粘性规则去模型维度与单账号串行探测

#### 内置粘性规则与账号测试应答排空

- **内置粘性规则去模型维度与会话级多源回退**（CONTRACTS §15.5、§169）：`claude-code-session` 与 `openai-prompt-cache-key` 的 `keyIncludes` 均去掉 `"model"`（改为 `["group", "rule"]`），使同一会话内主模型与轻量辅助模型（如标题生成、话题分类）保持落到同一上游账号不断粘性；`openai-prompt-cache-key` 的 `keySources` 在 `body:prompt_cache_key` 后依次增加会话粒度的 `header:session_id`、`header:conversation_id`、`header:x-session-id` 回退键源（不含用户粒度的 `body:user`，严守 §169 会话粒度契约；未自定义修改过的内置规则在核心启动时自动同步）。
- **核心账号测试 `maxTestBody` 提升至 64 KiB**（CONTRACTS §122.4）：`account/testreq.go` 的测试应答读取上限由 `8 KiB` 提升至 `64 KiB`，确保短文本 SSE 测试流能够完整读至 `data: [DONE]` 正常排空并归还连接，避免提前关闭连接产生中途断流痕迹。

#### codex 0.8.11

- **`codex` 0.8.10 → 0.8.11**（含 `sub2api-codex-cli` 0.179.0，无迁移，`hostCompat` 仍为 `>=0.3.21 <0.4.0`；`PLUGIN-CODEX.md` 第 60 节）：单客户端特征全链路收敛与请求体共享特征清洗——
  - **身份层与 Linux 指纹对齐**：`CodexAuthForm`、`CodexSettings`、`ValidateCredentials`、`ValidateSettings` 与授权路由统一强制 `linux_only` User-Agent 校验（与随包 Linux 静态 OpenSSL TLS 1.3 指纹严格一致，前端预设仅保留 `Linux · CLI` 30 组组合；`0.8.0`–`0.8.10` 期间曾保存过 macOS/Windows 预设的账号或全局设置请在控制台切换为 Linux 预设）；存量空 UA 老账号（含控制台编辑页重新授权）保持原解析行为不发生纵向跳变，新设备码 / OAuth 换码登录在表单未显式指定 UA 时按 `installation_id` 确定性绑定 30 组官方 Linux `codex-tui` 发行版 × 终端预设之一（在表单切换为“全局”模式时保存空 UA 继承插件全局设置）。
  - **Rust 传输桥（`sub2api-codex-cli`）**：`POST /backend-api/codex/responses`（非 `ephemeral` 且带非空 `turn_id`）按 `(PoolKey, turn_id)` 启用有界 60 秒空闲连接池实现同 Turn 多步工具续接 TCP/TLS 连接复用、跨 Turn 严格隔离（代理协议保持用户配置的 `socks5://` / `socks5h://` 原样不自动改写）；续接锚点新增识别 `<context_note>…</context_note>`。
  - **请求体 7 项共享/异构特征清洗与替换**：① 常规根轮次 `x-codex-turn-metadata` 按账号生效 `Originator` 强制对齐 `thread_source`、`turn_trigger`、`workspace_kind`、`sandbox`/`sandbox_mode` 与布尔开关并剔除 `history_ingest_requested`；② 无条件丢弃下游 `tool_namespaces_info`，`Responses Lite` 下仅在请求体 `client_metadata` 中由最终 `additional_tools` 实时合成（租户私有 `mcp__*` 统一归入 `{"kind":"harness"}` 不泄露服务名，请求头省略，无可见函数时整键省略）；③ 无条件剥离顶层地理位置与内测染色字段 `request_country`、`access_programs`；④ 剥离 `user` `<environment_context>` 中的 `<shell_version>` 与重复 `<current_date_utc>`，并将已有的 `<timezone>` 与 `<current_date>` 统一归一化为 `UTC` 及对应 UTC 当天日期（对齐官方 `defaults.toml` `include_environment_context_time = true` 且消除跨租户横向时区漂移）；⑤ 顶层 `instructions` 仅官方 `"You are Codex…"` 基座模板标 `model.base_instructions`+`harness`、其余自定义指令标 `generic.developer_instructions`+`developer_instructions`，常规 `user` 消息合成 ID 前缀统一为 `msg_<uuidv7>`（不再误用语音 `msg_input_`），跨号加盐重算历史 `content_item_kinds`/`content_item_metadata`；⑥ 结合同账号 `thr:rs` 缓存过滤跨号或未知孤儿 `reasoning.encrypted_content` 密文（同账号已观测/自动回填的 `reasoning` 原样保留）；⑦ 剥离 `developer`/`system` 中的 `x-anthropic-billing-header:` 计费头行，将 `<system-reminder>` 与 `<local-command-caveat>` 成对替换为中性 `<context_note>` 并中性化第三方 CLI 品牌首句（完整保留 `CLAUDE.md`、`.claude` 等真实文件名与用户指令）。
  - **会话池、遥测与探针无痕化**：`simstate` 移除非子代理溢出伪造 `collab_spawn` 逻辑，严守 4 个根会话槽复用（换绑已用槽位递增 `window_number` 且 `history_initialization` 默认 `"new"`）；`bgtelemetry` 折叠纯外源动态/私有 MCP 工具中间步的 `sampling_request_count` 与 `tool_blocking_ms`（保留全量 Token 与耗时累加），在真实发生 WebSocket 握手/流失败回退 HTTP 时按账号 5 分钟窗口上报带完整官方三标签（`from_wire_api`、`reason`、`http_status_code`）的 `codex.transport.fallback_to_http`，统一 `/wham/config/bundle` 官方 `BackendClient` UA，将 `/wham/accounts/check` 改为 30–60 分钟抖动周期复查，并为 `PreferBorrow` 辅助请求补齐单轮 `codex_turn_event` 闭环；废除静态 `DeterministicProbeIDs`，`IsProbe` 与 `BuildTestRequest` 改为单调实时 UUIDv7 + 只读借用活跃槽位 + `analytics_enabled` 跟随 `EffectiveTelemetryEnabled()` + 前置注入与账号生效身份自洽的最小 `<environment_context>`（未入库 `AccountID <= 0` 测试不拉起后台值班协程）。

#### modelcheck 0.3.8

- **`modelcheck` 0.3.7 → 0.3.8**（无迁移，`hostCompat` 仍为 `>=0.3.24 <0.4.0`）：引入带引用计数自动回收的按 `account_id` 容量 1 信号量 `accountGate` 与槽内顺序探测（排队期间一旦跨过 `stopAt` 截止排空窗或 `runEnding` 即刻无损早退并交由 `ContinueAfter` 新一轮继续），确保本节点批处理与交互式探测在同一 `account_id` 上任意时刻在途探测严格 `<= 1`（消除单账号多模型/多轮补发并发风暴，不同账号之间保持完整并发）；净化 5 语 Ikale 指纹挑战模板中易触发推理模型安全分类器 `400 invalid_prompt` 拒绝的敏感措辞，保持挑战字符长度与 `[1, 355]` 数学指纹分布不变。

#### 构建、上线核验与回退

- **构建与门禁核验**：develop `5c0a72238c`（PR #108 `4b517f359c` 与审查优化补丁 PR #109 `5c0a72238c` 合并提交；GitHub Actions `next CI` `#51626928866` 9/9 与 `Security Scan` `#51626928858` 3/3 全绿）。两集群本机容器化构建产出的 `bin/sub2api`（`bd9a6838479b2cbf71be0672307eee2a41db692433b69f53e1125bbff1cd4b7b`）、`bin/sub2api-plugin`（`92c4f566754acfcf50d77a8103076963a6ce4f9af58e336e8c7af76256f5acd4`）以及新构建的 `codex 0.8.11`（amd64 `79d5d7b5…4660` / arm64 `3483bdb3…01f5`）、`modelcheck 0.3.8`（amd64 `0e35d0ff…2fa6` / arm64 `834a7f2e…5b01`，共享内容摘要 `989fecf4b57615fc4ceb936242d042d39169ca2827dfb0b2486cc5bbbc35c586`）双架构插件二进制逐字节一致，均嵌 `golang.org/x/net v0.64.0`；新编 `sub2api-codex-cli` `0.179.0`（132 条 Rust 单测与 `next-check-static-tls.sh` 静态 OpenSSL TLS 检查通过）、控制台与全部原生插件界面 `typecheck` + Vitest + `build`、真实 PostgreSQL 16 全量 `./internal/gateway/...`、`./internal/account`、`./internal/core`、`./internal/store/gormguard` 与 `codex`/`modelcheck`/`sdk` `CGO_ENABLED=1 go test -race`（零 SKIP）、`released-check --strict`（`index-main`、`index-develop`）、17 个第一方插件 `sub2api-plugin validate`（`HOST-VALIDATE-17-OK`）与 12 个已签名内置包 `verify` 全部通过；schema `f94f2c7216fdfa85ac68fbd509ec39cf632e18d41e2a3f6fbb19d4e567d32c64`（138 条）不变，`strategy: rolling`。
- **server 集群 rolling-v1 零中断上线**（北京时间 01:02–01:04，`sup2api-ccp` + `sup2api-1`）：升级前在线备份 `before-0.3.30-20261224T165942Z.dump`（504,005,238 字节，0600，`pg_restore --list` 927 条，sha256 `1f053556746a6f1908d0caf1e28ad3fb654e20a69bca4c9535b178a1887fd480`）；新打包并由 `sup2api-plugins-2026`（`trust.pub` `fcb98208…7b08`）签名 `codex-0.8.11.s2plugin`（`07205d61…e7b3`，内容摘要 `a77e3d80…8ca8`，`sub2api-codex-cli` `d0d5336c…1b98`）与 `modelcheck-0.3.8.s2plugin`（`28610bdb…aa27`，内容摘要 `989fecf4…c586`），其余 10 个内置包逐字节复用 `own-0.3.29`（`COMPARE-REUSED-10-OK`），清单 **`e4dff1e6e8a844da949a8c8cd1fba5bf7a97936e89e4c4cace74526d455b7fb4`**（release `core-v0.3.30`，bundle `3ae38eb103820d45cbc5af9f642a0bd3621d558738c95d4729a9a6807ea84931`）。预检 `rolling-v1` 零阻断（expected_revision 679，new-api 渠道 392 未动），计划 `a9cdecc43f72e0b2787517b8a9d1a515`（`01:02:14.1–01:03:10.9`）先切 `sup2api-ccp`、无损排空 `sup2api-1` 在途流后切换，本机 `3130`（256/256）与公网 `api.prophey.ai`（201/201）`/readyz` 全程 `200` **中断 0 秒**；内置同步（rollout `#384`、`#385`）自动将两节点升至 **codex 0.8.11**、**modelcheck 0.3.8**。两节点核心 **0.3.30**、网关 `0.1.141`，10 个启用插件（含市场安装的 `vertex 0.3.2`）全部 `active`、`restarts: 0`，`DB-INVARIANTS-IDENTICAL`、`FP-IDENTICAL`、`BILLING-SETTINGS-IDENTICAL`、`CODEX-SETTINGS-IDENTICAL`、`AUTHURL-ORDER-OK`；分组 9（`claude-haiku-5-5` `/v1/messages`，`anthropic@0.6.4`）与分组 22（`gpt-5.6-sol` `/v1/responses`，`codex@0.8.11`）临时密钥（`#216`、`#217`，已删 `204`）双节点流式与非流式 8/8 `200`、`billed`（账本与余额扣减 `0.17646080` 精确相等，`503 billing busy` 0），切换期间 54 次线上请求 `54/54`（`100.00%`）`200`（`api_key 118` `24/24` `100.00%`，`5xx = 0`、`429 = 0`、`401 = 0`、`499 = 0`），新增事件死信 0 条、`audit_logs` 后台刷屏 0 条，新进程日志均 `ERROR 0`、`panic 0`。
- **ec2pool 集群 primary-first-v1 上线**（北京时间 01:04–01:05，`32.191.20.99` Caddy 反代至内网 `10.60.1.7:18080` 单节点 `node-a`）：升级前在线备份 `sup2api-pre-0.3.30-20261224T165953Z.dump`（234,967,122 字节，0600，`pg_restore --list` 813 行 / `TABLE DATA` 117 条，sha256 `f29facb93aaf2237f07e1496c6a06f9893783c84367e552f6aa6cf810b30703d`）；新打包并由 `sup2api-ec2pool-2026`（`trust.pub` `2214b9b9…03ad`）签名 `codex-0.8.11.s2plugin`（`f0810fcb…5a13`，内容摘要 `c180e5a1…b317`，`sub2api-codex-cli` `5c104408…a77d`）与 `modelcheck-0.3.8.s2plugin`（`262de91e…d23d`，内容摘要 `989fecf4…c586`），其余 10 个内置包逐字节复用 `own-0.3.29`（`COMPARE-REUSED-10-OK`），清单 **`a8f3f90f419023e243e8e861b20048c0588d2d789050edd098f65c1dab7c5d9c`**（release `core-v0.3.30`，bundle `4e7dee53d1fe4394c8dda8c1ed1814bf8ab181922bf091cbc858f33c1cf8d209`）。预检 `primary-first-v1` 零阻断（revision 82 → 84），计划 `70a8973f1144fb41567b1648babb820d`（`01:04:40.2–01:04:55.2`），本机 `18080` 与公网 `https://sup2api.32.191.20.99.sslip.io` `/readyz` 停服窗口约 **7.5 秒**（`01:04:47.8–01:04:55.2` 本机 / `01:04:47.6–01:04:55.2` 公网）；内置同步（rollout `#92`、`#93`）自动将 `codex` 升至 **0.8.11**、`modelcheck` 升至 **0.3.8**。切换后核心 **0.3.30**，7 个启用插件全部 `active`、`restarts: 0`，`DB-INVARIANTS-IDENTICAL`（73 条非空额度窗口原样保留）、`AUTHURL-ORDER-OK`；分组 1 `gpt-6.3-astra` 临时密钥（`#113`，已删 `204`）双入口流式与非流式 `/v1/responses` 4/4 `200`、`billed`（`codex@0.8.11`，账本 `#1932895`–`#1932898` 与余额差值 `0.00121600` 精确相等），`5xx = 0`、`429 = 0`、`401 = 0`、`499 = 0`，新增事件死信 0 条、`audit_logs` 后台刷屏 0 条，日志 `ERROR 0`、`panic 0`。
- **回退**：无迁移，`codex 0.8.11`（`hostCompat: >=0.3.21 <0.4.0`）与 `modelcheck 0.3.8`（`hostCompat: >=0.3.24 <0.4.0`）均兼容 `0.3.29` 且 KV/表结构向后兼容；如需单退插件可执行 `POST /api/v1/plugins/{codex,modelcheck}/upgrade` 分别切回 `0.8.10` / `0.3.7`（零中断），如需回退核心，server 可直接用 `own-0.3.29` 清单 `6d95ae30e0c65bb8378bf9e5050aeb61507254f489d27bf10c091baf1e7ebc1d` 建 `rolling-v1` 反向计划（零中断），ec2pool 可直接用 `own-0.3.29` 清单 `e0cb4ae95a64ce68f36f544ef0f712487dd4ea8a7281d0627446a876faddea6b` 建 `primary-first-v1` 反向计划，均无需恢复数据库备份。

## 2026-12-24

### 核心 0.3.29（2026-12-24，server 集群 + ec2pool 集群上线；`23662ca004`；无迁移，server 双节点 rolling-v1 零中断、ec2pool 单节点 primary-first-v1；内置插件不变，界面包 4.6.0、网关仍 0.1.141、插件协议 4、Host API 11 不变）：账号准入通过后才写会话绑定、换号后被限流拒绝不盖掉前次错误及统一 HTTP/原生 WebSocket 收尾

#### 网关：账号准入通过后才写会话绑定

- 修复同一新会话的首批请求并发、而账号设有 RPM、TPM 或会话上限时，会话绑定被抢走，以及 `stick` 规则下并发请求误得 429 的问题：选中的账号先过限流准入，再写会话绑定，被限流拒绝的账号不会先被绑定再撤回。HTTP 与原生 WebSocket 首轮共用同一段（PR #106，CONTRACTS §18.1）。
- 行为变化：写绑定时发现会话已被并发请求绑到别的账号的请求，退回槽位、TPM 预占和会话名额后跟随过去，原账号上多计 1 次 RPM；跟过去后按已绑定的会话处理，对方的账号没有位置时可能排队或返回 429。
- 读取“输出预留”设置失败时记一条 WARN（仍按 0 预留，请求继续）。

#### 网关：换号后被限流拒绝，不再盖掉前面的错误

- 一个账号已经尝试失败、换到的账号又在准入时被限流拒绝，且没有别的账号可用时，客户端和使用记录现在得到前面那次失败的结果，不再是 429 `rate_limited`：上游错误（例如 500）原样返回，插件或账号自身的失败是 503 `no_available_account`（Anthropic 格式 529）。还没有任何尝试失败时仍是 429。HTTP 与 WebSocket 握手一致（PR #105，CONTRACTS §18.1）。

#### 网关：统一 HTTP 与原生 WebSocket 的收尾

- 选号期间（含限流准入）客户端离开，使用记录统一记为 499 客户端取消，不再记成 503 或 429。
- 原生 WebSocket 首轮被 `gateway.attempt` 钩子拒绝时，撤回本请求刚写的会话绑定，与 HTTP 一致（CONTRACTS §85）；握手途中客户端离开时保留绑定，也与 HTTP 一致（PR #107）。

#### 构建、上线核验与回退

- **构建与门禁核验**：develop `23662ca004`（PR #107 合并提交，合入 PR #105 `89a5676c58` 与 PR #106 `288f3fda56`；GitHub Actions `next CI` `#51586394268` 与 `Security Scan` `#51586394230` 全绿）。两集群本机容器化构建产出的 `bin/sub2api`（`2a074d6768fbce17653f5d8bf27ac62efbe54357adcea1aea0bae72ecec9bb0b`）与 `bin/sub2api-plugin`（`e95f1847b43f39fce885edda1740fbe96ade31757f06809d31548eb0dfbf6373`）逐字节一致；前端 `typecheck` + `build`、真实 PostgreSQL 16 全量 `./internal/gateway/...`、`./internal/core`、`./internal/store/gormguard` `CGO_ENABLED=1 go test -race`（零 SKIP）、`released-check --strict`（`index-main`、`index-develop`）、17 个第一方插件 `sub2api-plugin validate`（`HOST-VALIDATE-17-OK`）与 12 个复用内置包 `verify` 全部通过；schema `f94f2c7216fdfa85ac68fbd509ec39cf632e18d41e2a3f6fbb19d4e567d32c64`（138 条）不变，`strategy: rolling`。
- **server 集群 rolling-v1 零中断上线**（北京时间 22:04–22:14，`sup2api-ccp` + `sup2api-1`）：升级前在线备份 `before-0.3.29-20261224T135738Z.dump`（488,199,987 字节，0600，`pg_restore --list` 927 条，sha256 `cb88c6fa4d3bc29e6fcf59b06fbc6f67a35280829a0f5f032f9adbf4f6d8b1a3`）；12 个内置 `.s2plugin` 逐字节复用 `own-0.3.28`（`COMPARE-REUSED-12-OK`，`trust.pub` `fcb98208…7b08`），清单 **`6d95ae30e0c65bb8378bf9e5050aeb61507254f489d27bf10c091baf1e7ebc1d`**（release `core-v0.3.29`，bundle `1dbfcbc8d9c84397c19719aa59567a226b07865f8bc3706c03626bb744e6f20f`）。预检 `rolling-v1` 零阻断（expected_revision 677，new-api 渠道 392 未动），计划 `3135960826338c8ba5898d758c344b11`（`22:05:07.9–22:06:07.0`）先切 `sup2api-ccp`、后切 `sup2api-1`，本机 `3130`（265/265）与公网 `api.prophey.ai`（208/208）`/readyz` 全程 `200` **中断 0 秒**。两节点核心 **0.3.29**、网关 `0.1.141`，10 个启用插件全部 `active`、`restarts: 0`，`DB-INVARIANTS-IDENTICAL`、`FP-IDENTICAL`、`BILLING-SETTINGS-IDENTICAL`、`CODEX-SETTINGS-IDENTICAL`、`AUTHURL-ORDER-OK`；分组 22（`gpt-5.6-sol` `/v1/responses`，`codex@0.8.10`）临时密钥（`#215`，已删 `204`）双节点流式与非流式 4/4 `200`、`billed`（分组 9 `#214` 已删 `204`，第三方上游升级前既有的 `502` 准确记 `free`；用户余额差值 `1.66696304` 与账本扣减精确相等，`503 billing busy` 0），线上 `openai.responses`（55/56）与 `openai.chat`（3/3）正常，`429 = 0`、`401 = 0`，新增事件死信 0 条、`audit_logs` 后台刷屏 0 条，两节点日志均 `ERROR 0`、`panic 0`。
- **ec2pool 集群 primary-first-v1 上线**（北京时间 22:07–22:08，`32.191.20.99` Caddy 反代至内网 `10.60.1.7:18080` 单节点 `node-a`）：升级前在线备份 `sup2api-pre-0.3.29-20261224T135749Z.dump`（234,878,499 字节，0600，`pg_restore --list` 819 行 / `TABLE DATA` 117 条，sha256 `0bd28d687fa73cffcc96f8ceef0fcad3453ad9ab11907bd6330d425366fc6c81`）；12 个内置 `.s2plugin` 逐字节复用 `own-0.3.28`（`COMPARE-REUSED-12-OK`，`trust.pub` `2214b9b9…03ad`），清单 **`e0cb4ae95a64ce68f36f544ef0f712487dd4ea8a7281d0627446a876faddea6b`**（release `core-v0.3.29`，bundle `b2eb9d124729b1efb906ff21aac1df6075f02d8cb86359f2ef76647e08048a19`）。预检 `primary-first-v1` 零阻断（revision 80 → 82），计划 `556d40bcea69e5edea8c856d2be48cf7`（`22:07:33.9–22:07:49.4`），本机 `18080` 与公网 `https://sup2api.32.191.20.99.sslip.io` `/readyz` 停服窗口约 **7.6 秒**（`22:07:41.7–22:07:49.3` 本机 / `22:07:41.6–22:07:49.2` 公网）。切换后核心 **0.3.29**，7 个启用插件全部 `active`、`restarts: 0`，`DB-INVARIANTS-IDENTICAL`（73 条非空额度窗口原样保留）、`AUTHURL-ORDER-OK`；分组 1 `gpt-6.3-astra` 临时密钥（`#112`，已删 `204`）双入口流式与非流式 `/v1/responses` 4/4 `200`、`billed`（`codex@0.8.10`，账本 `#1932557`–`#1932560` 与余额差值 `0.00121600` 精确相等），`5xx = 0`、`429 = 0`、`401 = 0`、`499 = 0`，新增事件死信 0 条、`audit_logs` 后台刷屏 0 条，日志 `ERROR 0`、`panic 0`。
- **回退**：无迁移、内置插件版本未变，server 可直接用 `own-0.3.28` 清单 `23b3d8bf94d4e360cde4d4fc18ed529afa0e882759edca4ca443a693ed270da3` 建 `rolling-v1` 反向计划（零中断）；ec2pool 可直接用 `own-0.3.28` 清单 `7a241ac9f93cbe045a94626ca5244f379811c4e30140ba82da56913910ef9472` 建 `primary-first-v1` 反向计划，均无需恢复数据库备份。

### 核心 0.3.28（2026-12-24，server 集群 + ec2pool 集群上线；`feac0b10f4`；无迁移，server 双节点 rolling-v1 零中断、ec2pool 单节点 primary-first-v1；内置插件 anthropic 0.6.4、newapi 0.3.2、sub2api 0.3.2、codex 0.8.10 及 ec2pool 同步 dynweight 0.9.3，商店插件 relay 0.6.3 待合 main 发布；界面包 4.6.0，网关仍 0.1.141，插件协议 4、Host API 11 不变）：解绑前现查与缓存放行先复核、计数开关改为清单 `protocolSwitches` 声明及 codex 0.8.10

#### “支持 count_tokens”开关扩展到 New API、Sub2API 和中转账号

- **四种账号都能关闭计数**（CONTRACTS §176；`anthropic` 0.6.3 → **0.6.4**、`relay` 0.6.2 → **0.6.3**、`newapi` 0.3.1 → **0.3.2**、`sub2api` 0.3.1 → **0.3.2**，`hostCompat` 都改为 `>=0.3.28 <0.4.0`）：站点没有 `/v1/messages/count_tokens` 时，在账号上关掉“支持 count_tokens”。计数请求改由同分组其他账号服务，没有时返回 404；`/v1/messages` 不受影响，sub2api 的 Gemini `countTokens` 照常转发。默认开启，已保存的账号不用改，anthropic 账号已有的设置继续生效。
- **清单新增 `accountTypes[].platforms[].protocolSwitches`**：由账号类型声明哪个设置字段关闭哪个计数协议，核心按声明执行（键按字典序确定性遍历），删除了写死的 `anthropic` 插件名和设置键名。插件启用、停用、升级后，调度快照立即按新的声明判断（`Registry.OnChange` 先于后台镜像与订阅启动完成注册）。
- **界面**：账号详情的端点列表只按服务端返回的开放协议显示，关闭计数后计数端点标为“未开放”（之前仍显示开放）。界面包 4.6.0 的 `createApiKeyForm` 新增 `countTokens` 和开关字段的 `defaultOn`。
- **商店插件发布**：`relay` 不随核心内置，合进 `main` 后由 `plugin-release.yml` 发 Release `plugin-relay-v0.6.3`，再向 sup2api-plugin 的 `develop` 登记；它要求核心 0.3.28，先升级核心。

#### 网关：解绑前现查，缓存放行的账号先复核再计入尝试

- 修复会话绑定可能被过期的“账号不可用”结论误删、并误报 429/502 的问题；解绑前一律现查，且 `preparePool` 首轮已现查确认不可用时直接解绑并复用该结论，不再重复发起第二次实时 RPC（CONTRACTS §18.2）。
- 由 200 毫秒可用性缓存放行的账号，改为在选号循环内、计入尝试次数和写会话绑定之前先实时复核一次：不可用时驱逐本请求旧可用性条目并直接试下一个候选（保留最早 `Retry-After`，且池级预检仍有候选时不误把缓存复核拒绝覆盖为全池 429），不再用掉唯一一次尝试，也不会把会话留在刚被拒绝的账号上。HTTP 与原生 WebSocket 首轮一致（CONTRACTS §44.7）。

#### codex 0.8.10

- **`codex` 0.8.9 → 0.8.10**（`PLUGIN-CODEX.md` 第 59.1 节，`hostCompat` 仍为 `>=0.3.21 <0.4.0`，无迁移，可直接退回 0.8.9 或 0.8.8）：值班协程唤醒节流在插件升级、节点重启或换节点接管后也生效，已完成冷启动的账号不再每个请求多读一次 `cli:state`，同时修复同节点冷启动完成后在途标志未复位导致常驻期或检查退避到期不重跑冷启动的问题；对端刚完成自动重置而广播丢失时，`CheckModelAvailability` 用抢占时读到的记录重新判断窗口，不再有一次请求被误判为用尽到周重置（不增加 KV 往返，KV 读失败时行为不变）。

#### 构建、上线核验与回退

- **构建与门禁核验**：develop `feac0b10f4`（PR #104 合并提交，含审查修复 `6f7cfcddc8`；GitHub Actions `next CI` `#51538722770` 9/9 与 `Security Scan` `#51538722766` 3/3 全绿）。两集群本机容器化构建产出的 `bin/sub2api`（`b2e000956b1a87b5dd0c10ebdea3827727ca1ff9dde218cf75b2c8df25f18c5d`）、`bin/sub2api-plugin`（`0baf1c3e1d509e36cbef022fde6c40567f24daa0ddcb58a7d9ea3e49ffdda3b8`）与各更新插件的双架构 `bin/plugin` 二进制逐字节一致；控制台与 5 个原生插件界面 `typecheck` + Vitest + `build`、真实 PostgreSQL 16 `CGO_ENABLED=1 go test -race`（零 SKIP）与插件 `db check`、`released-check --strict`（`index-main`、`index-develop`）、17 个第一方插件 `sub2api-plugin validate`（`HOST-VALIDATE-17-OK`）、双架构插件二进制 `golang.org/x/net v0.64.0` 检查、`sub2api-codex-cli` `0.179.0` 静态 OpenSSL TLS 检查与 12 个已签名内置包 `verify` 全部通过；schema `f94f2c7216fdfa85ac68fbd509ec39cf632e18d41e2a3f6fbb19d4e567d32c64`（138 条）不变，`strategy: rolling`。
- **server 集群 rolling-v1 零中断上线**（北京时间 17:23–17:31，`sup2api-ccp` + `sup2api-1`）：升级前在线备份 `before-0.3.28-20261224T091154Z.dump`（465,171,857 字节，0600，`pg_restore --list` 927 条，sha256 `44e1a96a11a0b44e339f5fddbbe0b8126e4e13d3540480afecb5602bcbc249b1`）；新打包并由 `sup2api-plugins-2026`（`trust.pub` `fcb98208…7b08`）签名 `anthropic-0.6.4.s2plugin`（`f194b947…c6fd`，内容摘要 `6f1f1dd3…e03c`）、`codex-0.8.10.s2plugin`（`9d9cde71…8f00`，内容摘要 `2b563183…69e7`，复用 `sub2api-codex-cli` `0.179.0` `bf88e1b7…439381`）、`newapi-0.3.2.s2plugin`（`def88833…007b`，内容摘要 `932bcc61…4934`）、`sub2api-0.3.2.s2plugin`（`137e4dae…c6ae`，内容摘要 `ec626c7c…b47f`），其余 8 个内置包逐字节复用 `own-0.3.27`（`COMPARE-REUSED-8-OK`），清单 **`23b3d8bf94d4e360cde4d4fc18ed529afa0e882759edca4ca443a693ed270da3`**（release `core-v0.3.28`，bundle `2793d08e0812819ddbe7e5cd4bde775250cdeb76b144307aab0a33c4327be61f`）。预检 `rolling-v1` 零阻断（expected_revision 675，new-api 渠道 392 未动），计划 `9876b1f51bcdf687dc45ec524eb6786a`（`17:23:28.3–17:28:19.6`）先切 `sup2api-ccp`、无损排空 `sup2api-1` 在途流后切换，本机 `3130`（1192/1192）与公网 `api.prophey.ai`（935/935）`/readyz` 全程 `200` **中断 0 秒**；内置同步（rollout `#382`、`#383`）自动将两节点升至 **anthropic 0.6.4**、**codex 0.8.10**（`newapi 0.3.2`、`sub2api 0.3.2` 同步登记并保持 `installed`）。两节点核心 **0.3.28**、网关 `0.1.141`，10 个启用插件（含市场安装的 `vertex 0.3.2`）全部 `active`、`restarts: 0`，`DB-INVARIANTS-IDENTICAL`、`FP-IDENTICAL`、`BILLING-SETTINGS-IDENTICAL`、`CODEX-SETTINGS-IDENTICAL`、`AUTHURL-ORDER-OK`；分组 9（`claude-haiku-5-5` `/v1/messages`，`anthropic@0.6.4`）与分组 22（`gpt-5.6-sol` `/v1/responses`，`codex@0.8.10`）临时密钥（`#212`、`#213`，已删 `204`）双节点流式与非流式共 8 次全部 `200`、`billed`（账本与余额扣减精确相等，`503 billing busy` 0），期间 124 次线上请求 `5xx = 0`、`429 = 0`、`401 = 0`、`499 = 0`（主力 `api_key 118` `17/17` `100.00%`），新增事件死信 0 条、`audit_logs` 后台刷屏 0 条，两节点日志均 `ERROR 0`、`panic 0`。
- **ec2pool 集群 primary-first-v1 上线**（北京时间 17:27–17:31，自 `0.3.26` 跨版本升级，`32.191.20.99` Caddy 反代至内网 `10.60.1.7:18080` 单节点 `node-a`）：升级前在线备份 `sup2api-pre-0.3.28-20261224T091314Z.dump`（234,181,916 字节，0600，`pg_restore --list` 819 行 / `TABLE DATA` 117 条，sha256 `c8bea07b208d766335c2a0bd2e8b4a601117359b6ec86cd6f181f90ba5b391c8`）；新打包并由 `sup2api-ec2pool-2026`（`trust.pub` `2214b9b9…03ad`）签名 `anthropic-0.6.4.s2plugin`（`b3983c0f…ee05`）、`codex-0.8.10.s2plugin`（`bd5133af…c9c5`，复用 `sub2api-codex-cli` `0.179.0` `61337ae6…88e1a`）、`dynweight-0.9.3.s2plugin`（`541be7b6…e40c`）、`newapi-0.3.2.s2plugin`（`a31c1191…8fa6`）、`sub2api-0.3.2.s2plugin`（`2a9a671a…2c6a`），其余 7 个内置包逐字节复用 `own-0.3.26`（`COMPARE-REUSED-7-OK`），清单 **`7a241ac9f93cbe045a94626ca5244f379811c4e30140ba82da56913910ef9472`**（release `core-v0.3.28`，bundle `84db2f6df68f4d95303b917958cb62a3c9922127f6afe05006327a8e24ee1e78`）。预检 `primary-first-v1` 零阻断（revision 78 → 80），计划 `eac6e6d45d7013a18c3bb7c19063c520`（`17:29:01.9–17:29:17.4`），本机 `18080` 与公网 `https://sup2api.32.191.20.99.sslip.io` `/readyz` 停服窗口约 **7.5 秒**（`17:29:09.5–17:29:17.0` 本机 / `17:29:16.9` 公网）；内置同步（rollout `#90`、`#91`）自动将 `anthropic` 自 `0.6.2` 升至 **0.6.4**、`codex` 自 `0.8.8` 升至 **0.8.10**（`dynweight 0.9.3`、`newapi 0.3.2`、`sub2api 0.3.2` 同步登记并保持 `installed`）。切换后核心 **0.3.28**，7 个启用插件全部 `active`、`restarts: 0`，`DB-INVARIANTS-IDENTICAL`（73 条非空额度窗口原样保留）、`AUTHURL-ORDER-OK`；分组 1 `gpt-6.3-astra` 临时密钥（`#111`，已删 `204`）双入口流式与非流式 `/v1/responses` 4 次全部 `200`、`billed`（`codex@0.8.10`，账本 `#1932175`–`#1932178` 与扣费精确相等），`5xx = 0`、`429 = 0`、`401 = 0`，新增事件死信 0 条、`audit_logs` 后台刷屏 0 条，日志 `ERROR 0`、`panic 0`。
- **回退**：无迁移；因 `anthropic 0.6.4`（及未启用的 `newapi 0.3.2`、`sub2api 0.3.2`）声明 `hostCompat: >=0.3.28 <0.4.0`（`codex 0.8.10` 仍兼容 `>=0.3.21 <0.4.0`），如需回退核心，server 先执行 `POST /api/v1/plugins/anthropic/upgrade {"version":"0.6.3"}` 再用 `own-0.3.27` 清单 `1e47a433b79415677ad17934065920a41286751a8d4d149998474431a45dcdea` 建 `rolling-v1` 反向计划（零中断）；ec2pool 若需退回 `0.3.26`，先按 CONTRACTS §176.4 清理可能保存的 `count_tokens` 账号设置键并执行 `POST /api/v1/plugins/anthropic/upgrade {"version":"0.6.2"}`，再用 `own-0.3.26` 清单 `c271079633d78a4523a17a6bdd383308dfa7693f03ab94387dd2948b752d1fc1` 建 `primary-first-v1` 反向计划，均无需恢复数据库备份。

### 核心 0.3.27（2026-12-24，server 集群上线；`efacd367d0`；无迁移，server 双节点 rolling-v1 零中断；内置插件 anthropic 0.6.3、codex 0.8.9、dynweight 0.9.3，网关仍 0.1.141，插件协议 4、Host API 11 不变）：网关粘性命中单账号快路径与大请求准入估算字节上界快路径、Anthropic 账号 `count_tokens` 开关及 codex/dynweight 热路径优化

#### 网关调度与大请求准入快路径，以及内置插件 codex 0.8.9、dynweight 0.9.3

- **核心网关（`server/internal/gateway`）与清单契约（`sdk/manifest`）**：
  - **粘性命中单账号快路径与 200 毫秒节点级可用性缓存**（CONTRACTS §44.7）：HTTP 与原生 WebSocket 首轮先解析粘性会话；绑定账号在当前活跃候选中时，先只对该 1 个账号做 `CheckModelAvailability` 与限流 `exhausted` 预检，通过即放行（同账号重试期间同样不展开其余候选），仅在绑定账号不可用、限流、并发已满或故障切换时才惰性展开全池预检并复用绑定账号的既有判定。多候选池级预检在节点内按账号与额度快照 `(revision, generation)` 缓存明确 `AVAILABLE` 结论 200 毫秒（上限 16,384 条）；经节点缓存放行的账号在真正转发前的 `guardAvailability` 必执行 1 次单账号实时复核，任何非 `AVAILABLE` 实时结果立即驱逐对应缓存键。
  - **排序插件按需读取额度快照**（CONTRACTS §24.1、§67.3、§167.5）：`manifest.json` 的 `scheduler.rank` 新增可选 `includeQuota`（`*bool`，省略时默认 `true`，保持协议 4 既有排序插件完全向后兼容）；当匹配本次请求的排序插件均声明 `"includeQuota": false` 时，核心跳过 `readQuota` 与 `RankCandidate.quota` 克隆序列化。
  - **大请求准入估算字节上界快路径与断流延迟精确分词**（CONTRACTS §25.8、§63.7）：内置平台（无插件 `EstimateUsage` 且非 `task.submit`）先用 UTF-8 字节长度上界试算余额准入（纯 `PerRequest` 按下限试算），用户缓存余额充裕时 O(1) 直接放行，不在热路径启动同步或后台 BPE 分词；仅在字节上界触发 `insufficient_balance` 时回退精确分词二次准入（零误拒），并在客户端中途断流且需按准入估算计费时以 `WithoutCancel` 惰性计算精确 token 数（绝不按字节上界多计费）。
- **`codex` 0.8.8 → 0.8.9**（`PLUGIN-CODEX.md` 第 59 节，`hostCompat` 仍为 `>=0.3.21 <0.4.0`）：`kvstore` 全局 `ioMu` 改为 64 分片按键锁 `keyLocks` 并支持预取字节直通 `CASUpdateJSON`（省去 CAS 前冗余 `KV.Get`）；修复热态请求 `TokenGeneration` 摘要失配导致每请求重写 `cli:auth` 及唤醒值班协程重读 `cli:state` 的额外往返；`auto_reset` 增加带 `resetSeq`/`resetEpoch` 栅栏的有界 L1 正/负缓存（3 秒软过期）与 `"codex.auto_reset.v1"` 跨节点广播实时失效，稳态 `CheckModelAvailability` 降至 0 次 KV 往返。
- **`dynweight` 0.9.2 → 0.9.3**（`hostCompat` 仍为 `>=0.3.23 <0.4.0`）：清单 `scheduler.rank` 显式声明 `"includeQuota": false`，大分组非粘性选号跳过全池额度快照读取与序列化。

#### 核心与 anthropic 0.6.3：Anthropic 账号新增 `count_tokens` 转发开关

- **Anthropic 账号 `count_tokens` 开关**（CONTRACTS §110.2、§176，`anthropic` 0.6.3，`hostCompat` 仍为 `>=0.3.0 <0.4.0`）：`apikey` 账号类型 `settingsFields` 与 `AnthropicKeyForm` 新增布尔开关 `count_tokens`（新建与未配置的存量账号默认均为 `true`）。接入未实现 `/v1/messages/count_tokens` 的第三方 Anthropic 兼容端点时可关闭该开关：关闭后不影响 `/v1/messages`，客户端 `/v1/messages/count_tokens` 请求在选号阶段按 `protocol_closed` 跳过该账号并照常按优先级与权重调度至同分组其他支持 `count_tokens` 的账号（组内无任何可用账号时返回 404）；账号与分组的 `served_protocols` 同步反映该开关状态。

#### 构建、上线核验与回退

- **构建与门禁核验**：develop `efacd367d0`（GitHub Actions `next CI` `#51504797515` 9/9 与 `Security Scan` `#51504797529` 全绿）。server 本机容器化构建产出 `bin/sub2api`（`b24e47d442e6403d08a6dcebbeeb7f8cbc6961d82b5c147234b7d1cef0dd005b`）、`bin/sub2api-plugin`（`cf6a437c7c46ae4ee607e1eaedffa3d3c5e44021c8fdee24479af383b966705f`）；控制台与 `anthropic`/`codex`/`dynweight` 原生界面 `typecheck` + Vitest + `build`、真实 PostgreSQL 16 `CGO_ENABLED=1 go test -race` 与插件 `db check`、`released-check --strict`（`index-main`、`index-develop`）、17 个第一方插件 `sub2api-plugin validate`（`HOST-VALIDATE-OK`）全部通过。新打包 `anthropic-0.6.3.s2plugin`（`25f25565f02210da703037b1e95699df0eb5133e15fd25d9e42c4df5d1e0f984`，内容摘要 `3822f5e6…2416a`）、`codex-0.8.9.s2plugin`（`20474eb7dcf9c66244e322063b8d48f26f596b1f4babbcd571b5ba201601d4b0`，内容摘要 `11be2db6…0422d`，复用 `sub2api-codex-cli` `0.179.0` `bf88e1b7…439381` 静态 TLS 校验通过）、`dynweight-0.9.3.s2plugin`（`5b0d6f9e73f778193890d6a9a1cb963b0c170efb7639e26e761489e65b7b5059`，内容摘要 `d452ef2e…87a95`），双架构插件二进制均嵌 `golang.org/x/net v0.64.0`，由 `sup2api-plugins-2026` 签名（`trust.pub` `fcb98208…7b08`），其余 9 个内置包逐字节复用 `own-0.3.26`（`COMPARE-OK`）；schema `f94f2c7216fdfa85ac68fbd509ec39cf632e18d41e2a3f6fbb19d4e567d32c64`（138 条）不变，`strategy: rolling`。
- **server 集群 rolling-v1 零中断上线**（北京时间 12:41–12:48，`sup2api-ccp` + `sup2api-1`，仅 server 集群，ec2pool 未动）：升级前在线备份 `before-0.3.27-20261224T043229Z.dump`（441,650,417 字节，`pg_restore --list` 927 条，sha256 `671458d79d35fd9255d398bbf4db9039f3db6c52cd3a72e37e59b91262d7447e`）；清单 **`1e47a433b79415677ad17934065920a41286751a8d4d149998474431a45dcdea`**（release `core-v0.3.27`，bundle `88462c9cbc193649635ca025022effddf94139d929387d9f98059b32f032d827`）。预检 `rolling-v1` 零阻断（expected_revision 673，new-api 渠道 392 未动），计划 `d1c438be9d8179f94ac1c0a72e871140`（`12:41:19.8–12:46:25.7`）先切 `sup2api-ccp`、无损排空 `sup2api-1` 在途流后切换，本机 `3130`（1250/1250）与公网 `api.prophey.ai`（981/981）`/readyz` 全程 `200` **中断 0 秒**；内置同步（rollout `#379`–`#381`）自动将两节点升至 **anthropic 0.6.3**、**codex 0.8.9**、**dynweight 0.9.3**。两节点核心 **0.3.27**、网关 `0.1.141`，10 个启用插件（含市场安装的 `vertex 0.3.2`）全部 `active`、`restarts: 0`，`DB-INVARIANTS-IDENTICAL`、`FP-IDENTICAL`、`BILLING-SETTINGS-IDENTICAL`、`CODEX-SETTINGS-IDENTICAL`、`AUTHURL-ORDER-OK`；分组 9（`claude-haiku-5-5` `/v1/messages`，`anthropic@0.6.3`）与分组 22（`gpt-5.6-sol` `/v1/responses`，`codex@0.8.9`）临时密钥（`#210`、`#211`，已删 `204`）双节点流式与非流式共 8 次全部 `200`、`billed`（账本与余额扣减精确相等，`503 billing busy` 0），期间 211 次线上真实请求 `5xx = 0`、`429 = 0`、`401 = 0`、`499 = 0`（主力 `api_key 118` `72/72` `100.00%`），新增事件死信 0 条、`audit_logs` 后台刷屏 0 条，日志 `ERROR 0`、`panic 0`。
- **回退**：无迁移，三个新内置插件 `hostCompat` 下限均兼容 `0.3.26`；如需单退插件可执行 `POST /api/v1/plugins/{anthropic,codex,dynweight}/upgrade` 分别降回 `0.6.2`/`0.8.8`/`0.9.2`，或用 `own-0.3.26` 清单 `b18b3ae4db51959fb862e2acf2e45b697720867b6eafb0154d86842558ca9813` 建 `rolling-v1` 反向计划（零中断，无需恢复数据库备份）。

## 2026-12-23

### 核心 0.3.26（2026-12-23，server 集群 + ec2pool 集群上线；`d2e32b1ef0`；无迁移，server 双节点 rolling-v1 零中断、ec2pool 单节点 primary-first-v1；网关仍 0.1.141，内置插件版本与协议 4、Host API 11 不变）：跨节点先来先得并发排队、大分组节点内共享限流与冷却读取、同号重试无位置按策略换号及原生 WebSocket 准入 503 对齐

#### 网关：重试拿不到原账号时按策略换号，WebSocket 限流状态读不到时返回 503

- 失败策略安排了原账号重试，但轮到时该账号并发已满、到了限流上限或已冷却停用的，之前直接把错误返回给客户端，有别的空闲账号也不试；现在按策略的下一步换号。策略不允许换号，或请求带 `previous_response_id` 时，返回原账号的上游错误，不再被改成 429（讨论串 #106，CONTRACTS §69）。
- 原生 WebSocket 首轮读不到限流状态时，之前会逐个账号试一遍再返回 429；现在与 HTTP 一样立即返回 503，不换号。已建立连接的后续轮次照常等待，等满仍读不到时返回 503，不再是 429。握手失败后先退回预占的 token 再重试；分组里没有能服务该端点的账号类型时返回 404（CONTRACTS §18.1、§71.3）。
- 绑定账号重试后再换号时，调度插件和均衡负载之前只看到原账号，插件排除（权重 0）的账号仍可能被选中；现在换号时才计算，看到全部候选（CONTRACTS §24.3）。
- 使用记录：发布了失败策略时，失败后换下的账号也列为“尝试失败”；绑定账号失败后由别的账号服务的请求不再记为粘性命中；实际服务的账号不再同时列为“失败策略限定”而跳过；因读不到账号或限流状态而结束的请求也记下粘性规则，并退回本请求写的绑定。
- 打开兜底排队时，优先排到还有位置的队伍，不再因为负载最低的账号已排满而返回 429。默认关闭，不受影响。

#### 网关：同一节点的请求共用账号用量和冷却的读取

- 选号要读全组账号的冷却和 RPM/TPM/会话用量，之前每个请求各读一遍，账号越多开销越大。现在同一节点的并发请求共用一次读取，最多用到 200 毫秒前的状态，过期就等新值（讨论串 #104，CONTRACTS §167.7）。并发、限流和排队顺序仍由 Redis 脚本实时判断，不会超上限；请求间隔超过 200 毫秒时选号结果和以前一样。
- 本节点设置或解除的冷却立即生效；别的节点设置的冷却最多晚 200 毫秒知道，可能多撞一次上游错误，再照常换号。账号会话数满时，已占名额的会话照常放行。控制台和统计的读数不变。
- 共用的旧状态只决定先试谁：因限流返回 429、或解除会话绑定之前，先按最新状态再判一次（同时来的请求合用一次读取）。冷却一结束账号立即可选，刚结束冷却的绑定账号继续服务它的会话；TPM 预占结算成小用量后，下一个请求立即可用。确认时只认自己发起之后的读取，更早的读取失败不影响它。
- 账号会话数都满时，带会话标识的新请求不再各自重读全部账号的计数，只在拒绝前批量问一次自己是否已占名额（CONTRACTS §71.3）。没有绑定、但名额还在某个满账号上的会话，先试别的账号，都不行时才用那个账号。

#### 网关：大分组选号更快

- 同优先级账号的加权随机排序，和可用性预检后记录被排除账号的计算，耗时不再随账号数的平方增长；各账号被选中的概率不变。

#### 网关：粘性绑定读不到不再当成新会话

- 读会话绑定去掉单独的 200 毫秒时限，改由 Redis 客户端自带的超时和重试决定；仍读不到时返回 503，不换号、绑定不变，不论有没有配置失败策略（此前没有配置时会当成新会话换到别的账号）。等待中客户端断开记为客户端取消。HTTP 与 WebSocket 相同（CONTRACTS §15.5，讨论串 #104）。

#### 网关：新会话不再绑在拒绝了它的账号上

- 新会话选中账号时就写入绑定；账号随后因限流拒绝它、请求改由别的账号服务时，绑定之前仍留在拒绝它的账号上，之后的请求在 `stick` 规则下可能 429，在 `failover` 规则下每次都溢出。现在准入被拒或出错时撤回本请求刚写的绑定，会话绑到实际服务它的账号；原来就有的绑定不变。绑定账号刚到限流上限、准入时才被拒绝的，`stick` 规则返回 429，不再换到别的账号；换号服务的 WebSocket 请求不再记为粘性命中。HTTP 与 WebSocket 相同（CONTRACTS §18.1，讨论串 #104）。

#### 网关：满的账号直接跳过，不再逐个去占位

- 账号大量占满时，之前每个请求要对满的账号逐个占位，5000 个全满就要 5000 次往返。现在第一次占位被拒后读一次在用数（同一节点的请求共用，最多旧 200 毫秒），已知满的跳过；都满时用最新的在用数再确认一轮，才返回 429，所以刚空出来的名额不会被漏掉（讨论串 #104，CONTRACTS §18.2、§167.7）。5000 个账号全满时，一次拒绝从约 5003 次往返、约 190 毫秒降到约 6 次、约 13 毫秒（本机）。第一次占位就成功的请求不多读。
- 有人排队的账号名单也由同一节点的请求共用。能不能用、排队顺序仍由占位脚本判断，不会超上限，也不会插队；调度记录里跳过的原因仍是“并发已满”；实际服务请求的账号不再同时记为因限流或并发满被跳过。打开兜底排队时按最新名单选目标，别的节点刚排满一个账号时不会误报 429。
- 在用数的读法改为批量计数，结果不变；控制台、统计和 API Key 列表的读数不共用。

#### 网关：每个请求少几次 Redis 往返

- 限流的准入、结算、读用量、退回会话改由脚本自己取 Redis 时间，不再先单独取一次，每个操作少一次往返；准入时余额只读一次，估算前后的两次判断用同一个值；账号统计只发脚本摘要，不再每条都发约 2KB 的脚本原文，Valkey 重启后自动补载，不丢也不重复计（讨论串 #104，CONTRACTS §68.3、§25.8）。限额、透支规则、拒绝条件和错误码不变。
- 压测脚本 `stack.sh` 可用 `VALKEY_ARGS` 给 Valkey 加启动参数，压测文档写明为何不用开 `io-threads`；默认部署不变。

#### 网关：账号排队跨节点先来先得，粘性请求排不上直接 429

- **先来先得**（2026-12-22 用户决定，CONTRACTS §78.5，设计 `next/docs/GATEWAY-CONCURRENCY-DESIGN.md` §3.6）：账号有请求在排队时，空位按号给排队者，两个节点之间也一样。之前等待者按 100ms 起、最长 2 秒的退避轮询，新请求不看有没有人在排，排了几秒的粘性请求会被后到的无会话请求抢走空位。现在新请求和排队者用同一个 Lua 占位脚本；没有绑定的请求（新会话、无会话标识）在选号前读一次有人排队的账号名单，这些账号排在别的账号之后再试，前面的人能用空位时拿不到（调度记录为 `queued`），都拿不到时返回 429；后来的粘性请求排到队尾。被自己模型列表上限卡住的排队者不挡别的模型；节点崩溃或卡住的排队者 3 秒后不再算在前面，再来问时带原号回到原位。已建立的 WebSocket 连接的后续轮次、已绑定会话的 WebSocket 请求、失败策略的同账号重试不看队伍。入队和占位是同一个脚本的同一步；放弃时离队会一并删掉回复丢失时可能已占下的槽位。排队者每次来问前重读账号的并发上限，改上限立即生效。新键 `queue:account:{id}`、`queue:accounts`（3 秒过期，不在 `slot:` 下）；删除 `slot:account-wait:{id}`，账号页的等待人数改为数队伍。没人排队时每次占位的 Redis 往返从 2～3 次减为 1 次，没有绑定的请求多读一次名单。
- **粘性请求排不上或等超时直接 429**：已绑定账号的请求在排队已满、等满 `queue_sticky_wait_seconds`（默认 120 秒）或等待中节点开始排空时返回 429（不带 `Retry-After`），不再换到别的账号，不论粘性规则是 `failover` 还是 `stick`；绑定不变，会话的下一个请求仍回到原账号。等待中账号进入冷却、被停用、不再参与调度或被删除时，这次请求排除该账号，按原规则换号。客户端断开时立即离队，请求结束，不再选号。限流满、上游失败换号、没去排队的请求（粘性排队设为 0、WebSocket、到达时节点已在排空、第一次占位 Redis 出错）按原规则。每次排队结束记一行日志 `gateway: account queue`（结局、等待毫秒、入队时前面的人数）。
- **滚动升级**：无迁移，可滚动；新旧节点混跑期间旧节点不看新队伍，仍可能插队，新旧节点互相看不到对方的排队者，账号页的等待人数也不全，全部升级后消失。不支持 Redis Cluster（脚本读其他排队者的模型槽位），线上是单个 Redis。

#### 网关：兜底排队默认关闭

- 账号全满时，没有粘性绑定的请求（含带会话标识、还没绑定账号的新会话首个请求）默认不再排队，立即返回 429；已绑定账号的粘性请求照旧排队等绑定账号（2026-12-22 用户决定，CONTRACTS §78.5）。网关设置 `queue_fallback_max_waiting` 默认 100 → **0**、`queue_fallback_wait_seconds` 默认 30 → **0**；兜底排队的代码和设置保留，两项都设成大于 0 即可打开。粘性排队上限默认 8（代码早已是 8，文档与控制台初始值从 3 改正），最长等待 120 秒不变。无迁移；已保存过网关设置的部署沿用库里存的值，要关闭兜底排队需在控制台把两项改成 0。

#### 构建、上线核验与回退

- **构建与门禁核验**：develop `d2e32b1ef0`（PR #100、#101、#102、#103 合并提交，GitHub Actions `next CI` 与 `Security Scan` 12/12 全绿）。两集群本机容器化构建产出的 `bin/sub2api`（`42cc2358b1f0802959e913315dc88abbd8b2099d409eba52eb5dc772d533bc19`）与 `bin/sub2api-plugin`（`83dd05cde7b1b4a53500667fe35ae5b05d71e92ebfb4b578858a0d980b5332a0`）逐字节一致；核心全量 Linux `CGO_ENABLED=1 go test -race`（连 PostgreSQL 16 零 SKIP）、前端 `typecheck` + `build`、17 个第一方插件 `sub2api-plugin validate`（`HOST-VALIDATE-OK`）与 12 个已签名内置包 `verify` 全部通过；schema `f94f2c7216fdfa85ac68fbd509ec39cf632e18d41e2a3f6fbb19d4e567d32c64`（138 条）不变，`strategy: rolling`。
- **server 集群 rolling-v1 零中断上线**（北京时间 22:19–22:24，`sup2api-ccp` + `sup2api-1`）：升级前在线备份 `before-0.3.26-20261223T141709Z.dump`（434,514,703 字节，`pg_restore --list` 927 条，sha256 `38d87fa54860411b3939210ca1e33f344581ef5bb0213d2e2861bd840d1c7043`）；12 个内置 `.s2plugin` 逐字节复用 `codex-0.8.8` bundle `015775fc…`（`COMPARE-OK` 仅 `bin/sub2api` 与 `bin/sub2api-plugin` 变化，`trust.pub` `fcb98208…7b08`），清单 **`b18b3ae4db51959fb862e2acf2e45b697720867b6eafb0154d86842558ca9813`**（release `core-v0.3.26`，bundle `58830ac6768bb9aeb7cfce2495eb6bc988bc8a6238c1e64e270088d224c54668`）。预检 `rolling-v1` 零阻断（expected_revision 671，new-api 渠道 392 未动），计划 `10a78a240fcd2c4459f6a66965d4d1ed`（`22:19:33.0–22:22:50.3`）先切 `sup2api-ccp`、无损排空 `sup2api-1` 5 条在途流后切换，本机 `3130`（817/817）与公网 `api.prophey.ai`（641/641）`/readyz` 全程 `200` **中断 0 秒**；两节点核心 **0.3.26**、10 个启用插件（含 `codex 0.8.8` 与市场安装的 `vertex 0.3.2`）全部 `active`、`restarts: 0`，`FP-IDENTICAL`、`BILLING-SETTINGS-IDENTICAL`、`CODEX-SETTINGS-IDENTICAL`、`PLUGINS-DB-IDENTICAL`；分组 9（`claude-haiku-5-5` `/v1/messages`）与分组 22（`gpt-5.6-sol` `/v1/responses`）临时密钥（`#206`、`#207`，已删 `204`）双节点流式与非流式共 8 次全部 `200`、`billed`（账本与余额差值精确相等），期间 58 次线上请求 `5xx = 0`、`429 = 0`、`499 = 0`，日志 `ERROR 0`、`panic 0`。
- **ec2pool 集群 primary-first-v1 上线**（北京时间 22:40–22:44，`32.191.20.99` Caddy 反代至内网 `10.60.1.7:18080` 单节点 `node-a`）：升级前在线备份 `sup2api-pre-0.3.26-20261223T143947Z.dump`（233,616,802 字节，`pg_restore --list` 819 条 / `TABLE DATA` 117 条，sha256 `cbfc15841ffdfa19ab72cf35ec8388eff6b1f8e05f53cd90a07490a737a4f157`）；11 个内置包复用 `own-0.3.25` bundle `d9290ead…` 并合入线上 `codex-0.8.8.s2plugin`（`0f85bcea…5398`，`sup2api-ec2pool-2026` 签名，`trust.pub` `2214b9b9…03ad`，`COMPARE-OK`），清单 **`c271079633d78a4523a17a6bdd383308dfa7693f03ab94387dd2948b752d1fc1`**（release `core-v0.3.26`，bundle `79ea7996cb3e940c42e116a860e88d4b754d5c6931971c5b3d0d2f9d3ac4d322`）。预检 `primary-first-v1` 零阻断（revision 76 → 78），计划 `912b5d03da9fbfbf7ed203250b6b4cf7`（`22:42:03.0–22:42:18.0`），本机 `18080` 与公网 `https://sup2api.32.191.20.99.sslip.io` `/readyz` 停服窗口约 **7.5 秒**（`22:42:10.0–22:42:17.6`）；切换后核心 **0.3.26**，7 个启用插件（含 `codex 0.8.8`）全部 `active`、`restarts: 0`，`DB-INVARIANTS-IDENTICAL`（72 条非空额度窗口原样保留）；分组 1 `gpt-6.3-astra` 临时密钥（`#110`，已删 `204`）双入口流式与非流式 `/v1/responses` 4 次及随后 12 次真实请求全部 `200`、`billed`，新增事件死信 0 条、`audit_logs` 后台刷屏 0 条，日志 `ERROR 0`、`panic 0`。
- **回退**：无迁移、插件版本未变，server 可用 `codex-0.8.8` 清单 `0a19ef23117f99d2f5c398476a5ee1c241bb5b8afcf30547039bc8a062484d0b` 建 `rolling-v1` 反向计划（零中断）；ec2pool 可用 `0.3.25` 清单 `c186df2a8fc97850b66d7b5b78ac8740b2b3f9f585940cd3cacdb4f136c8b754` 建 `primary-first-v1` 反向计划（已装 `codex 0.8.8` 保持不变），均无需恢复数据库备份。

## 2026-12-22

### codex 0.8.8 与 `sub2api-codex-cli` 0.179.0（2026-12-22，ec2pool 集群 + server 集群零中断上线；`5dc80f3fc6`）：自动使用官方重置卡与积分护盾、双重防自动禁用及订阅「生效中」核验修复（核心保持 0.3.25，`bin/sub2api`、`bin/sub2api-plugin` 与其余 11 个内置包逐字节复用，`sub2api-codex-cli` 0.179.0 随包重编；`hostCompat` 仍为 `>=0.3.21 <0.4.0`，宿主权限与用户权限不变；无迁移，ec2pool 单节点在线热升级、server 双节点 rolling-v1；网关仍 0.1.141，插件协议 4、Host API 11 不变）

- **自动使用官方重置卡与两级跨节点防重**（`PLUGIN-CODEX.md` 第 58 节）：支持插件全局默认与账号级覆盖（`auto_reset_enabled` / `auto_reset_mode`、`auto_reset_threshold_dir` `gte`|`lte`、`auto_reset_days` `0~7` 天，默认关闭），仅在周用量（`7d`）满 `100%` 且满足剩余天数条件时触发（`5h` 满而 `7d` 未满不消耗整包重置卡）。支持从 HTTP 200 / WS `codex.rate_limits` 被动观测抢先触发及 429 触发，经 KV `auto_reset/<id>` `KVCompareAndSwap`（`±120s` 同周期去重、崩溃租约接管复用 `redeem_request_id` 幂等）与 `codex-reset:<id>` 集群锁双重互斥防重；重置成功后自动刷新用量、解除自动限额并轮换该账号 `simstate` 会话槽位（保留 Cookie 罐与后台遥测心跳），在 KV `auto_history/<id>` 保留最近 10 条操作记录。
- **自动使用积分（Credits）网关护盾与双重防自动禁用**（`PLUGIN-CODEX.md` 第 58.4 节）：两个账号类型开启 `modelAvailability` 并实现 `CheckModelAvailability`，免费窗口满 `100%` 且未开启自动使用积分（`auto_credits_enabled` / `auto_credits_mode`，默认关闭）时在选号阶段直接跳过以保护积分余额，自动重置 `inflight` 期间多候选无损分流、单候选短等放行；`ClassifyError` 在积分消耗期屏蔽瞬时并发/RPM 429 的 `UsedUpUntil` 满额响应头误封，在自动重置期返回 `ACTION_FAILOVER` + `15s` 短冷却且不下发 `ACTION_DISABLE`（账号全程保持 `active`，不丢粘性会话、不杀遥测、不断在用原生 WebSocket），并将 `spend_limit_reached` / `credit_balance_exhausted` 解禁时间对齐最早免费窗口恢复时刻（`LiftUsageLimit` 统一清理 `"Codex "` 限额前缀）。新增两条只读管理路由 `GET /automation/defaults` 与 `POST /automation/summary`（权限均为 `codex:view`），账号策略经 `Host.ListAccounts` 与事件热同步，零 `audit_logs` 刷屏。
- **修复在用付费账号长期显示琥珀色「待核验」**（`PLUGIN-CODEX.md` 第 58.5 节）：`ParseJWTIdentity` 同时检查 `id_token` 与 `access_token` 取较新的 `chatgpt_subscription_active_until` 与令牌签发时刻 `IssuedAt`，`Subscription` 新增 `verified_at`，在存量凭证首次补读、令牌刷新、`wham/usage` 查询与后台 `wham/accounts/check` 四个既有流程中自动更新核验时间（零新增上游请求），区分到期后真未核验的「待核验」与上游实测仍在生效的付费套餐「生效中」。
- **构建与门禁核验**：develop `5dc80f3fc6`（PR #96 合并提交，GitHub Actions `next CI` 与 `Security Scan` 12/12 全绿）。两集群在 `rust:1-trixie` 容器新编 `sub2api-codex-cli` `0.179.0`（129 条 Rust 单测与 `next-check-static-tls.sh` 静态 OpenSSL TLS 检查全过），原生界面 `vue-tsc` + Vitest（14 个测试文件）+ `vite build` 通过，Go 1.27.5 `gofmt`/`go vet`/`CGO_ENABLED=1 go test -race`（11 个包连 PG 16 零 SKIP）与 `-race -count=10 ./internal/account -run TestAutoReset`、`released-check --strict`（`index-main`、`index-develop`）、`sub2api-plugin validate` 与 12 个内置包离线 `HOST-VALIDATE-OK`（`HostVersion = "0.3.25"`）全部通过；两集群产出的双架构 `bin/plugin`（amd64 `3509f7432b43dc7ae2e99e6cb9fc797619535b48b19d0aba476653acc110bb75` / arm64 `902de31f76e2429b8b120227ef9487c40af4cff6cceac695f80a0dcb882a4347`，均嵌 `x/net v0.64.0`）与 `source.json` 源码摘要（`a506b50bf112818648931f0cf76a8a25b6233defa2b3c0619b0757980d8f3def`）逐字节一致。
- **ec2pool 集群零停机热升级**（北京时间 21:27，`10.60.1.7` 单节点 `node-a`，核心 `0.3.25`）：由 `sup2api-ec2pool-2026` 签名打包 `codex-0.8.8.s2plugin`（sha256 `0f85bceabd98d16fc90aeb3de822f867e25b930896aef38eb27508c3f5365398`，内容摘要 `87fcb650803474497cb841199e3bb54fa7bbeae115857171997989bade10c48b`，`sub2api-codex-cli` `61337ae661e74f06a7575667bbb048724727ff485c8ad1ee92f91fc3f0388e1a`），经管理 API 审查上传并执行 `POST /api/v1/plugins/codex/upgrade {"version":"0.8.8"}`（rollout `#89`，`1.03s` 平滑收敛，本机 `18080/readyz` 与公网 `https://sup2api.32.191.20.99.sslip.io/readyz` 全程 `200` **中断 0 秒**）；7 个启用插件全部 `active`、`restarts: 0`，`/api/v1/ui/plugins` 声明 `CodexPlanBadge`、`CodexResetBadge`、`CodexResetTab`，`GET /api/v1/p/codex/automation/defaults`（默认关闭，`gte` / `3` 天）与 `POST /api/v1/p/codex/{automation,subscription,reset-credits}/summary` 均返回 `200`，`AUTHURL-ORDER-OK`，存量 70 条非空额度窗口、账号状态与系统设置前后逐字节一致（`DB-INVARIANTS-IDENTICAL`），`audit_logs` 后台刷屏 0 条、新增事件死信 0 条，日志 `ERROR 0`、`panic 0`。
- **server 集群 rolling-v1 零中断上线**（北京时间 21:23–21:35，`sup2api-ccp` + `sup2api-1`，核心 `0.3.25`）：升级前在线备份 `before-codex-0.8.8-20261222T132350Z.dump`（427,024,523 字节，`pg_restore --list` 942 条，sha256 `9e7ab95ce8cc931deb58fbdb136df2ed86a3751fe53e6354ba13a4c0635fd286`）；`sup2api-plugins-2026` 签名打包 `codex-0.8.8.s2plugin`（sha256 `522d3c5ab9a88ed81e9e4b3e81fa79804f99b02e289ea1e3ccbe246a25ee0299`，内容摘要 `12de4c7cc5983f13526756e4d435732a9eb62000112348b5ea3f413f0f71fe9a`，`sub2api-codex-cli` `bf88e1b7712b58570621394290371cd39d82c73b792caf22d0e3dde54e439381`），`bin/sub2api`（`19720f9b…a333`）、`bin/sub2api-plugin`（`b9a07102…87eb`）与其余 11 个内置包逐字节复用 `own-0.3.25`（`COMPARE-OK` 仅 `codex-0.8.7` → `codex-0.8.8` 变化），清单 **`0a19ef23117f99d2f5c398476a5ee1c241bb5b8afcf30547039bc8a062484d0b`**（release `core-v0.3.25-codex088`，bundle `015775fc14b983ca21d2de1d0ab7b899ecf31e6254ac3d6f9c79554e99763933`，rolling，schema `f94f2c72…d32c64` 不变）。预检 `rolling-v1` 零阻断（revision 669 → 671，new-api 渠道 392 未动），计划 `49fcc144dffe3ed0ab2db48597129850`（`21:28:14.4–21:34:17.7`）先切 `sup2api-ccp`、无损排空 `sup2api-1` 在途长流后切换，本机 `3130`（1480/1480）与公网 `api.prophey.ai`（1161/1161）`/readyz` 全程 `200` **中断 0 秒**；内置同步（rollout `#377`，`21:34:27.9`）将两节点升至 **codex 0.8.8**（9 个启用插件全部 `active`、`restarts: 0`）。核验：`GET /api/v1/p/codex/automation/defaults` 与 `#134`–`#138` 的 `POST /api/v1/p/codex/{automation,subscription}/summary` 均 `200`，`FP-IDENTICAL`、`CODEX-SETTINGS-IDENTICAL`、`BILLING-SETTINGS-IDENTICAL`、`DB-INVARIANTS-IDENTICAL`（存量 119 条非空额度窗口原样保留）、`AUTHURL-ORDER-OK`；分组 9 临时密钥 `#205` 经两节点各发流式与非流式 `/v1/messages` 共 4 次全部 `200`、`billed`（账本精确扣减 `0.00003920`，临时密钥已删 `204`），`audit_logs` 后台刷屏 0 条、新增事件死信 0 条，两节点（`sup2api-1` 与 `sup2api-ccp`）日志均 `ERROR 0`、`panic 0`。
- **回退**：无迁移，可零中断：`POST /api/v1/plugins/codex/upgrade {"version":"0.8.7"}`，或 server 用 `own-0.3.25` 清单 `fad8e52e752355bdccc02fff7c5738c86bf094b8c8b618eeae555e39963adce7` 建 `rolling-v1` 反向计划，无需恢复备份。

### 核心 0.3.25 与内置插件 codex 0.8.7（2026-12-22，ec2pool 集群 + server 集群上线；`7e3b7f0a48`；核心迁移 `0138_account_quota_keep_on_renewal.sql`，按 primary-first-v1 发布，不能滚动；网关仍 0.1.141，插件协议 4、Host API 11 不变）

- **刷新令牌后额度不再消失**（CONTRACTS §44.1、§175.1）：续期令牌、改账号设置、改代理时保留已有的额度窗口，只作废进行中的旧查询。管理员保存了不同的凭证，或账号换了类型时，才清空额度。已经清空的额度不会自动恢复，要等下一次流量或手动刷新用量。
- **编辑账号时没改凭证，不再当成换了凭证**（CONTRACTS §175.5）：账号更新事件和审计只在凭证内容真的变了时记 `credentials`，改名之类的修改不会再让插件清掉套餐和重置次数；只改了上游地址等设置时记 `settings`。
- **测试账号、检测模型、刷新用量时自动刷新令牌**（CONTRACTS §175.2）：上游回 401 且账号类型支持刷新时，核心先刷新令牌，再用新令牌重试一次，不用再手动点“刷新令牌”；停用的账号也一样。刷新失败或重试后仍是 401 时照原样报错。只记录最后一次结果，检测的总时限不变。
- **codex 0.8.7：套餐与重置次数不再无故变成未知**（`PLUGIN-CODEX.md` 第 57 节）：两项缓存不再过期；缓存里没有套餐时，从账号已存的凭证补读一次，不请求上游；读缓存失败时接口返回 503，页面保留已显示的值；用量查询失败时不改套餐。
- **构建与门禁核验**：develop `7e3b7f0a48`（PR #92 合并提交，GitHub Actions `next CI` 与 `Security Scan` 12/12 全绿）。两集群本机容器化构建产出的 `bin/sub2api`（`19720f9b476041e77e31691dd5441daa025702b4a1ce05c7345ae792ff2aa333`）、`bin/sub2api-plugin`（`b9a0710256af79691976c74332a842b41bfd7843f12587d510893124437a87eb`）以及 `codex 0.8.7` 双架构 `bin/plugin`（amd64 `447fac50c747f9b6f3f7fcee0ee499137a1e401fc4bdc0a83f3dcd1ce8e99e8e` / arm64 `a00a9fb951852c7ec2d093d5de84f74a49ddd0ca12ee8ffeadc3059787c39a11`，均嵌 `x/net v0.64.0`）、共享内容摘要（`ef4f38deeca8b1e36f9e2d4882b2d772930d118c3ea10d282955ebe6a0935cad`）与源码摘要（`78b976b0e9221e96ea9b94a1ed129f720774871cc8380341a7541296bb427fdf`）逐字节一致；`sub2api-codex-cli` `0.179.0` 复用 `0.8.6`（`2ab2ddd2baafc0941bb3efe8db2320cc68e73b8e5bf3edd545669eb34e8bc413`，仅 `cargo fmt` 换行调整，静态 OpenSSL TLS 检查通过）；前端与 codex 原生界面 Vitest（11 个测试文件）、核心 `internal/store` `TestAccountQuota` 与 `internal/account`（实跑 PG 16 零 SKIP）、codex 插件 11 个包 `-race`、`released-check --strict`（`index-main`、`index-develop`）与 12 个内置包离线 `HOST-VALIDATE-OK`（`HostVersion = "0.3.25"`）全部通过；schema `71bd11c3ac8b447ce00e2b5912f4157c149b6db26537e805ef0c996827ed240d`（137 条）→ `f94f2c7216fdfa85ac68fbd509ec39cf632e18d41e2a3f6fbb19d4e567d32c64`（138 条），`strategy: maintenance`。
- **ec2pool 集群上线**（北京时间 16:28–16:31，`10.60.1.7` 单节点 `node-a`）：升级前在线备份 `sup2api-pre-0.3.25-20261222T082824Z.dump`（226,751,364 字节，`pg_restore --list` 813 条 / `TABLE DATA` 117 条，sha256 `c5fe3ba45837355e573fa54edd4c83b653a86bf196b2e3bbe58054091fddb5fd`）；`sup2api-ec2pool-2026` 签名打包 `codex-0.8.7.s2plugin`（`faec6abd988f35e537d4d69df2f7148f5a40649e11c6c0993328a67ff4e5ee38`），其余 11 个内置包逐字节复用 `own-0.3.24`（`COMPARE-OK`），清单 **`c186df2a8fc97850b66d7b5b78ac8740b2b3f9f585940cd3cacdb4f136c8b754`**（bundle `d9290ead50bf9234bad7b8ab51696d2c15a9a5dae632801daf12dfd7883293f5`）。预检 `primary-first-v1` 零阻断（expected_revision 74），计划 `0d7b4eb0f18450665d2a3cbb39fe30ee`（`16:29:14.6–16:29:29.1`），本机 `18080` 与公网 `https://sup2api.32.191.20.99.sslip.io` `/readyz` 停服窗口约 **7.6 秒**（`16:29:21.6–16:29:29.2`）；内置同步（rollout `#88`）将 `codex` 自 `0.8.6` 升至 **0.8.7**，7 个启用插件全部 `active`、`restarts: 0`，`schema_migrations` 138 条且 `invalidate_account_quota_identity()` 新触发器生效，存量 70 条非空额度窗口、账号状态与系统设置前后逐字节一致（`DB-INVARIANTS-IDENTICAL`），`/p/codex/subscription/summary` 与 `/p/codex/reset-credits/summary` 返回 `200`，切换后即刻承载 106 次真实请求（105 次 `200`、5xx `0`），新增死信 0 条，日志 `ERROR 0`、`panic 0`。
- **server 集群上线**（北京时间 16:34–16:45，`sup2api-ccp` + `sup2api-1`）：升级前在线备份 `before-0.3.25-20261222T083424Z.dump`（426,178,110 字节，`pg_restore --list` 942 条，sha256 `ea926e13793e70e30f8061d7e2edd3ac8d71b4f74e029303ec07b76a49cbc064`）；`sup2api-plugins-2026` 签名打包 `codex-0.8.7.s2plugin`（`d88e61798de97aeadb2c2e9209f5a607d6cb261b35412346d6a8a5f6151ceb79`），其余 11 个内置包逐字节复用 `codex-0.8.6` bundle（`COMPARE-OK`），清单 **`fad8e52e752355bdccc02fff7c5738c86bf094b8c8b618eeae555e39963adce7`**（bundle `a76fe8c70f298f53f96f6156c7df82e4a691e8ce7ee57a1a25ee8a4913af9c77`）。切换前临时暂停 new-api 渠道 392；预检 `primary-first-v1` 零阻断（expected_revision 667），计划 `928e9397e567ca1724a258c530ea106e`（`16:37:16.6–16:42:14.2`）先无损排空 `sup2api-ccp` 在途长流并停机转发，随后主节点 `sup2api-1` 停机执行迁移 `0138` 并启动 `0.3.25`（本机 `3130` 停服约 **8.2 秒** `16:41:39.7–16:41:47.9`，公网 `api.prophey.ai` 约 **9.3 秒** `16:41:42.7–16:41:52.0`），内置同步（rollout `#376`）将两节点升至 **codex 0.8.7** 后即刻恢复渠道 392（`status=1`、26 项 `enabled=true`）。核验：两节点核心 `0.3.25`、9 个启用插件全部 `active`、`restarts: 0`，`FP-IDENTICAL`、`CODEX-SETTINGS-IDENTICAL`、`BILLING-SETTINGS-IDENTICAL`、`DB-INVARIANTS-IDENTICAL`（存量 119 条非空额度窗口原样保留），`AUTHURL-ORDER-OK`；对从未写过套餐缓存的存量停用 codex 账号（`#135`–`#138`）调用 `POST /api/v1/p/codex/subscription/summary` 当场从已存凭证自动补读出 `plan: pro` 与 `active_until`（不请求上游）；分组 9 临时密钥经两节点各发流式与非流式 `/v1/messages` 共 4 次全部 `200`、`billed`（临时密钥已删），主力 `api_key 118` 恢复后 `100.00%`（7/7），新增事件死信 0 条，两节点（`sup2api-1` 与 `sup2api-ccp`）日志均 `ERROR 0`、`panic 0`。
- **升级与回退**（CONTRACTS §175.3）：已执行核心迁移 `0138`（schema 已推进至 `f94f2c72…`），网关预检拒绝跨 schema 直接回退到 `0.3.24`，优先修复前进；如需单退插件可执行 `POST /api/v1/plugins/codex/upgrade {"version":"0.8.6"}`（`hostCompat` `>=0.3.21 <0.4.0` 兼容 `0.3.25`），极端情况下整体回退须停节点、用上述升级前 `pg_dump` 备份恢复数据库后 `redeploy` 回 `0.3.24` 清单（丢备份后数据，未演练）。

### codex 0.8.6 与 `sub2api-codex-cli` 0.179.0（2026-12-22，ec2pool 集群 + server 集群零中断上线；`7ba56c2bf7` / `ae10f65349`）：回放推理块 `item_id` 精准核验、错配修复与伪造剥离，修复 `OnEvents` 游标确认（核心保持 0.3.24，`bin/sub2api`、`bin/sub2api-plugin` 与其余 11 个内置包逐字节复用，`sub2api-codex-cli` 0.179.0 随包重编；`hostCompat` 仍为 `>=0.3.21 <0.4.0`；无迁移，ec2pool 单节点在线热升级、server 双节点 rolling-v1；网关仍 0.1.141，插件协议 4、Host API 11 不变）

- **回放推理块 `reasoning.id` 两层精准核验、错配原地修复与未知密文安全剥离（保持官方原生指纹）**（`PLUGIN-CODEX.md` 第 56 节）：
  - OpenAI 在签发 `reasoning.encrypted_content`（Fernet 密文 `gAAAA...`）时将生成时的原始 `item_id`（`rs_...`）封装在密文内；回放 `input[]` 携带外层 `"id"` 时上游严格校验 `密文内嵌 item_id == 外层 item.id`，不匹配即返回 `400 invalid_encrypted_content`（`Encrypted content item_id did not match the target item id`），而在 `store: false` 下省略外层 `"id"` 时上游直接从密文内部还原 `item_id`。
  - `codexprim.IsValidOpenAIReasoningID` 精确校验 OpenAI 53 字符 Flake `rs_` 结构（`rs_` + 50 位小写 hex，偏移第 8 字节恒为版本号 `01`、偏移 9..13 字节为合法大端秒级 Unix 时间戳），离线态直接剥离随机伪造或损坏的 `rs_` ID。
  - `sub2api-codex-cli`（`stream_decode.rs`）在流式观测带 `encrypted_content` 的 `reasoning` 输出项时同步回传原始 `item_id`（含后接 `web_search_call` 等无锚点项的轻量 `id_binding`，不重复携带密文），`simstate.ThreadReasoningCache` 维护有界 `IDBindings`（最多 128 条）并在 `PrepareTurnState` 既有单次 `KVGetMany` 预取中一并解析（跨节点 L1 未命中新密文摘要时按需 `GetFresh` 回读一次 Redis）：① 官方原生客户端正常回放（`enc_hash` 命中且 `id` 一致）与无状态回填（`BackfillReasoningContext`）保留/恢复真实 `"id": "rs_..."` 且保证 `"type"` 在 `"id"` 之前，与官方 `codex-rs` `0.179.0` 字节级一致；② 同会话错配或伪造 `rs_` ID（`cowork-runner`、`deerflow` 等合并裁剪历史或下游伪造 50 位 hex）自动原地修复为该密文的真实 `rs_id`；③ 跨渠道切流、冷恢复未命中缓存或跨账号故障切换（`ForceSalted`）时剥离未核实外层 `"id"` 并保留 `encrypted_content`，交由上游从密文水合，彻底消除 `400` 报错。
- **修复 `OnEvents` 漏填 `AckedThroughId` 导致核心事件游标重投死信**（0.8.6，修复 0.8.3 起问题）：`internal/codex/routes.go` 的 `OnEvents` 消费完 `account.updated` / `account.status_changed` / `account.deleted` 批次后返回批次最大事件 ID（`AckedThroughId`），消除核心事件投递器因 `plugin acknowledged through id 0, not past cursor` 重复退避重投并记入 `plugin_event_deadletters` 的问题。
- **构建与门禁核验**：develop `7ba56c2bf7`（0.8.5）→ `ae10f65349`（0.8.6）。`sub2api-codex-cli` `0.179.0`（sha256 `2ab2ddd2baafc0941bb3efe8db2320cc68e73b8e5bf3edd545669eb34e8bc413`）126 条 Rust 单测与 `next-check-static-tls.sh` 静态 OpenSSL TLS 检查通过；原生界面 `typecheck` + Vitest 143 条 + `build` 通过；Go 1.27.5 `gofmt`/`go vet`/`CGO_ENABLED=1 go test -race`（11 个包连 PG 16）、`released-check --strict`（`index-main`、`index-develop`）与 `sub2api-plugin validate` 全过。双架构 `bin/plugin`（amd64 `4337d6085b5656205aa23aaa19f0bee134621d8d6c5428878d94157fbb6ab5cd` / arm64 `b177449bd4c74bdd3763a94d4c8f102beba80850aef5bc4b6576cd98f07e33b6`，均嵌 `x/net v0.64.0`），共享内容摘要 `cdfaba9037fb860769ea2bce38daf827016b945b3093baaa53bfe72f8c13a5c2`（源码摘要 `50f77f127234726d88920662a92d5f7915b763158d725415ee2148853952a2ed`）。
- **两套集群零中断上线与线上实测**（北京时间 13:28–14:01）：
  - `ec2pool`（`10.60.1.7` 单节点 `node-a`，核心 `0.3.24`）：由 `sup2api-ec2pool-2026` 签名打包 `codex-0.8.5.s2plugin`（`2a15de19…`）先行热切换（rollout `#86`，2.0 秒）并经临时密钥对 `gpt-6.3-astra` 实跑三组历史 `400` 复现用例（同会话错配真实 Flake `rs_` ID、同会话伪造 50 位 hex `rs_` ID、全新冷会话缓存未命中错配 Flake `rs_` ID）全部返回 **`HTTP 200 completed`**（临时密钥已即时删除 `204`）；随后热切换至 `codex-0.8.6.s2plugin`（sha256 `4643d32a00f177ae028e8669b6d8c9c7a88cbb32d90f8a00d7e3ab4e7e6022a9`，rollout `#87`，`13:52:51.2–13:52:53.2`，本机 `18080` 与公网 `sslip` `/readyz` 全程 200 **中断 0 秒**），待重试事件批次自动推进至 `last_event_id = 2674327`、`consecutive_failures = 0`、`last_error` 清空，切换后 342 次 `200` 真实流量中 `Encrypted content item_id` `400` 为 **0**，日志 `ERROR 0`、`panic 0`；
  - `server`（`sup2api-ccp` + `sup2api-1`，核心 `0.3.24`）：升级前在线备份 `before-codex-0.8.6-20261222T054903Z.dump`（425,868,637 字节，`pg_restore --list` 942 条，sha256 `6e6c6b2c79776848afad020320a2f6b4025803624510d56f151bff67d7659c6d`）；`sup2api-plugins-2026` 签名打包 `codex-0.8.6.s2plugin`（sha256 `a5b13487226e55bb97ed6bf26ecff788db9bee671b17038ebe4a35a4b8c9d2d1`），其余 11 个内置包与 `bin/` 逐字节复用 `codex-0.8.4` bundle（`COMPARE-OK` 仅 `codex-0.8.4` → `codex-0.8.6` 变化，12 个内置包离线 `HOST-VALIDATE-OK`），清单 **`3bca27424281dcef85c9879fe40a1eab011ad18879c56058b88f4cdc469b5cf8`**（release `core-v0.3.24-codex086`，bundle `5ce31f7f90808d615f2397f0703666ae78d81a0bcfe009fc9f602349bdad5c14`，rolling，schema `71bd11c3…ed240d` 不变）。预检 `rolling-v1` 零阻断（revision 665 → 667），计划 `289336b2f4076940e40739d41a3fde57`（`13:50:41.0–13:59:54.4`）先切 `sup2api-ccp`、无损排空 `sup2api-1` 在途长流后切换，本机 `3130`（2238/2238）与公网 `api.prophey.ai`（1756/1756）`/readyz` 全程 200 **中断 0 秒**；内置同步（rollout `#375`，`14:00:11.5`）将两节点升至 **codex 0.8.6**（9 个启用插件全部 `active`、`restarts: 0`，`FP-IDENTICAL`、`CODEX-SETTINGS-IDENTICAL`、`BILLING-SETTINGS-IDENTICAL`、`DB-INVARIANTS-IDENTICAL`，`AUTHURL-ORDER-OK`，日志 `ERROR 0`、`panic 0`）。
- **回退**：无迁移，可零中断：`POST /api/v1/plugins/codex/upgrade {"version":"0.8.4"}`，或 server 用 `codex-0.8.4` 清单 `ef19bb10cad57d7c6fc05d5c5f48c930a74ef34ad2aa45c7d98f716776d35c16` 建 `rolling-v1` 反向计划，无需恢复备份。

### codex 0.8.4（2026-12-22，server 集群 + ec2pool 集群零中断上线；`017b7819d` / `973e82b53`）：账号列表与详情显示 ChatGPT 订阅等级和到期时间、跨节点 Cookie 罐每请求回读 Redis、授权地址参数顺序对齐官方（只改 codex 插件；核心保持 0.3.24，`bin/`、Rust 传输桥 `sub2api-codex-cli` 0.179.0 与其余 11 个内置包逐字节复用；`hostCompat` 仍为 `>=0.3.21 <0.4.0`；新增低风险权限 `codex:view`；无迁移，server 双节点 rolling-v1、ec2pool 单节点在线热升级；网关仍 0.1.141，插件协议 4、Host API 11 不变）

- **列表**：账号列表“余额”列的插件区新增套餐徽章与到期文字（`CodexPlanBadge`）：剩余 >7 天灰色、≤7 天琥珀、≤24 小时红色“今天到期 / 明天到期”；到期日已过但仍是付费套餐显示“待核验”（可能已自动续费，刷新令牌后确认）；降为 Free 显示“订阅已结束”；不知道到期显示“到期 —”，都不知道显示虚线“未知套餐”。整页一次请求，只读插件缓存。
- **详情**：codex 详情标签页顶部加“订阅”卡片（订阅等级、订阅到期），编辑表单“当前授权”加一行订阅到期。
- **数据来源**：OpenAI `id_token` 的 `chatgpt_subscription_active_until`，登录、刷新令牌、保存账号时写进凭证新字段 `subscription_active_until`（非敏感），刷新令牌与刷新用量时写进插件 KV；**不新增任何对 OpenAI 的请求**。新只读路由 `POST /subscription/summary` 与新权限 `codex:view`（低风险，默认 admin、operator，升级自动沿用）。
- **存量账号**：升级后先显示“未知套餐”，下一次令牌刷新（自动或手动）或刷新用量后从已存的 `id_token` 补齐，不需要重新授权。
- 套餐名 `prolite` 显示为“Pro 5x”（原“Pro Lite”）。详见 `next/docs/PLUGIN-CODEX.md` 第 54 节。
- **修复：跨节点 Cookie 落后一轮**（0.8.0 起）：账号在一个节点收到的 Cloudflare / 负载均衡 Cookie（`__oailb` 等）写进 Redis 后，另一个节点在广播送达前处理同一账号的请求，仍用本机缓存里的旧 Cookie 罐（20 秒软重验期内不回读 Redis），上游看到的 `__oailb` 落后一轮。现在请求路径上的 Cookie 罐每次都在请求开头那一次 `KVGetMany` 里回读 Redis（Redis 读失败时才用本机缓存），其余共享状态仍是 20 秒软重验。CI 的 `TestCodexCrossNodeSharedState` ③ 因此时好时坏（自 12-19 起）。详见 `next/docs/PLUGIN-CODEX.md` 54.5。
- **授权地址参数顺序对齐官方**（讨论串 #98）：Sign in with Codex 的 `AuthorizeURL` 10 个查询参数改按官方 `codex-rs` `rust-v0.179.0` 的固定顺序输出（`response_type`、`client_id`、`redirect_uri`、`code_challenge`、`code_challenge_method`、`state`、`scope`、`id_token_add_organizations`、`codex_cli_simplified_flow`、`originator`），不再按字典序重排；Go 插件与 `sub2api-codex-cli` 均补顺序回归单测（Rust 只加测试，传输桥二进制不变）。有意不照搬的 `token-exchange` 与旁路冷启动见 `next/docs/PLUGIN-CODEX.md` 第 55 节。
- **代码**：develop `017b7819d`（PR #88 合并提交；push 触发的 `next CI` run `50896289832` 9/9 与 `Security Scan` run `50896289830` 全绿）。相对线上 0.3.24（`365e62c64`）只改 codex 插件（Go 与原生界面）、modelcheck 一个测试文件和文档；`next/codex-cli` 只在 `pkce.rs` 增加参数顺序单测（传输桥二进制不变），核心、SDK、网关、迁移（最后仍为 `0137`，schema `71bd11c3…ed240d`）均无变化。
- **server 集群上线**（北京时间 05:05–05:13，`sup2api-ccp` + `sup2api-1`）：升级前在线备份 `~/sup2api-managed/backups/codex-0.8.4-pre/before-codex-0.8.4-20261221T210326Z.dump`（424,056,735 字节，`pg_restore --list` 942 条，sha256 `577fd28cca8cd2580dbf2d4a651f3f5d0f72a4a40a0380af27957607b0ae6b1d`）。本机构建 `stage/codex-0.8.4/`（worktree `~/sup2api/release-codex-0.8.4`）：codex 原生界面 `typecheck` + Vitest 143 条 + `build`，codex 插件 `gofmt`/`go vet`/`go test` 与 `CGO_ENABLED=1 go test -race`（11 个包）全过，modelcheck 改动的探测弹窗测试实跑 PG 通过，`released-check --strict`（`index-main`、`index-develop`）通过；`sub2api-codex-cli` 从线上 `codex-0.8.3` 包原样取出（`2177ea53a8377ea5edb454c9db7adfd6b276e42b19056eef5504d494792a4770`）。新打包 `codex-0.8.4.s2plugin`（sha256 `dc3d57671ca1c2cefd83066c25d2d3779535d40e89afd6dfcc39c28e620dd757`，内容摘要 `007048d2f7d94c9cbef85b53891630a3cb4358032fd711eccae4133791ec8e0d`，`bin/plugin` amd64 `c258804e12cdb6d545940b5504936f21c0aba55c5643282479a633510d6b6aa3` / arm64 `622083dd02beb345ce0bdc1e4fcee359ec42f987dbbb8f76104e6acb8bd93971`，均嵌 `x/net v0.64.0`；`sup2api-plugins-2026` 签名，`trust.pub` `fcb98208…7b08` 不变），`bin/sub2api`（`03869d3e…66c0`）、`bin/sub2api-plugin`（`26c58cb1…5528`）与其余 11 个内置包逐字节复用 `own-0.3.24` bundle（`COMPARE-OK` 仅 `codex-0.8.3` → `codex-0.8.4` 变化，12 个内置包离线 `HOST-VALIDATE-OK`）。清单 **`ef19bb10cad57d7c6fc05d5c5f48c930a74ef34ad2aa45c7d98f716776d35c16`**（release `core-v0.3.24-codex084`，bundle `f8c423155365665177ac59fe4c52cb568cf0766c70540fd5b9db6003cbf9b818`，rolling，schema 不变）。预检 `rolling-v1` 零阻断（revision 663 → 665），计划 `e752b1adc9cad1e38fabc0a6caf6b190`（`05:05:28.0–05:12:29.1`）先切 `sup2api-ccp`、无损排空 `sup2api-1` 7 条在途长流（约 5 分钟）后切换，本机 `3130`（1709/1709）、公网 `api.prophey.ai`（1342/1342）与 dmit `3140`（893/893）`/readyz` 全程 200，**中断 0 秒**；内置同步（rollout `#374`，`05:12:41–05:12:47`）以系统同意授予全部宿主权限、注册新权限 `plugin.codex:codex:view`（默认 admin、operator），两节点升至 **codex 0.8.4**（`awaiting_consent` 0）。
- **核验**：两节点核心 `0.3.24`、9 个启用插件全部 `active`、`restarts: 0`；`FP-IDENTICAL`、`CODEX-SETTINGS-IDENTICAL`、`BILLING-SETTINGS-IDENTICAL`、`DB-INVARIANTS-IDENTICAL`（30 分钟后复核仍一致）；分组 9 临时密钥两节点各发流式与非流式 `/v1/messages` 4 次全部 `200`、`billed`（余额扣减与同期 billed 合计精确相等），分组 22 的 codex 模型 `gpt-5.6-sol` `/v1/responses` 流式与非流式在两节点均按预期返回 `503 no available account`（17 个 codex 账号自 12-18 起由管理员停用），临时密钥已删；对 2 个 codex 账号（#134、#150）各做一次“刷新用量”后，Valkey 出现 `plugin:kv:codex:subscription:134`/`:150`（TTL 30 天），`POST /api/v1/p/codex/subscription/summary` 返回 `plan: pro`、`active_until` `2027-01-13T12:40:04Z` / `2027-01-13T12:47:14Z`；生成一条 Sign in with Codex 授权链接（未完成登录），10 个查询参数顺序为 `response_type`、`client_id`、`redirect_uri`、`code_challenge`、`code_challenge_method`、`state`、`scope`、`id_token_add_organizations`、`codex_cli_simplified_flow`、`originator`；`/api/v1/ui/plugins` 中 codex `0.8.4` 声明 `CodexPlanBadge`（`codex:view`）；两节点 >35 分钟日志 `ERROR 0`、`panic 0`。moderation 保持关闭，new-api 渠道 392 没有动。
- **观察**（前后各 30 分钟）：总请求 682（98.39%）→ 切换期 185（97.84%）→ 660（97.73%，含冒烟 8 次）；`api_key 118` **`100.00%`**（661/661）→ 切换期 `99.44%`（179/180，1 次客户端取消 `499`）→ **`100.00%`**（635/635）。5xx 全部是分组 22 的 `503 no available account`（11 → 15，升级后含冒烟 4 次）；`429`、overloaded、`401`、记账 pending/failed、自动停用均为 0。codex 账号全停用，前后 codex 出站请求均为 0，codex 成功率无样本。
- **ec2pool 集群上线**（北京时间 11:51–12:08，`10.60.1.7` 单节点 `node-a`，核心保持 `0.3.24`）：在 `ec2pool`（`/opt/sup2api-gw/stage/codex-0.8.4/`，worktree `src-codex-0.8.4` `973e82b53`）执行 codex 原生界面 `typecheck` + Vitest 143 条 + `build`、Go 1.27.5 `gofmt`/`go vet`/`CGO_ENABLED=1 go test -race`（11 个包）、`released-check --strict`（`index-main`、`index-develop`）与 `sub2api-plugin validate` 全过；原样复用 `sub2api-codex-cli` `0.179.0`（`2177ea53a8377ea5edb454c9db7adfd6b276e42b19056eef5504d494792a4770`），构建产出与 server 逐字节一致的双架构 `bin/plugin`（amd64 `c258804e12cdb6d545940b5504936f21c0aba55c5643282479a633510d6b6aa3` / arm64 `622083dd02beb345ce0bdc1e4fcee359ec42f987dbbb8f76104e6acb8bd93971`，均嵌 `x/net v0.64.0`）与内容摘要（`007048d2f7d94c9cbef85b53891630a3cb4358032fd711eccae4133791ec8e0d`），由 `sup2api-ec2pool-2026` 签名打包 `codex-0.8.4.s2plugin`（sha256 `22de71647dac6bbdf437075465bfd6fa1adbb1654ed026d2bfc59717ebe7e9db`，通过 `trust.pub` `2214b9b9…03ad` 校验）。经管理 API 审查、批准并执行 `POST /api/v1/plugins/codex/upgrade {"version":"0.8.4"}`（rollout `#85`，`12:03:28.8–12:03:30.5`），`node-a` 零停机热切换至 **codex 0.8.4**（**中断 0 秒**，7 个启用插件全部 `active`、`restarts: 0`）；本机 `18080` 与公网 `https://sup2api.32.191.20.99.sslip.io` `/readyz` 与 `/api/v1/system/version`（`0.3.24`）均 `200`，插件 UA 预设设置原样保持且 `/p/codex/agent/default` 解析为 `Ubuntu 24.4.0` `0.179.0`，`/api/v1/ui/plugins` 声明 `CodexPlanBadge`（`codex:view`），`POST /api/v1/p/codex/subscription/summary` 返回 `200`，Sign in with Codex 授权链接 10 个查询参数顺序与官方完全一致，存量账号与系统设置前后逐字节一致（`DB-INVARIANTS-IDENTICAL`），切换后即刻承载 80 次 `200` 真实流量，`audit_logs` 后台刷屏 0 条，日志 `ERROR 0`、`panic 0`。
- **回退**：无迁移，可零中断：`POST /api/v1/plugins/codex/upgrade {"version":"0.8.3"}`（未实测），或 server 用 `own-0.3.24` 清单 `4bb42a93f2f1efe780fc86c9448413cfdfd090e2da662276a5b6085ce307ae6a` 建 `rolling-v1` 反向计划（上线后预检零阻断，revision 665），无需恢复备份。KV 里新增的 `subscription:*` 键旧版不读，无需清理。

## 2026-12-21

### 核心 0.3.24 与内置插件 modelcheck 0.3.7（2026-12-21，server 集群 + ec2pool 集群同步上线；`365e62c649`；核心无迁移，插件迁移 `0005_probes.sql`；server 双节点 rolling-v1 零中断，ec2pool 自 0.3.22 primary-first-v1 同步带上 0.3.23 的 UI SDK 4.4.0 / moderation 0.16.3 / dynweight 0.9.2；UI SDK 4.5.0，网关仍 0.1.141，插件协议 4、Host API 11 不变）

- **UI SDK 4.5.0 账号行操作原生弹窗扩展点**（CONTRACTS §23.3、§174）：`manifest.AccountAction`（`ui.accountActions`）新增可选 `component` 字段，账号列表单行菜单点击时直接挂载插件注册的原生弹窗组件（传入 `{ open, account }`），多选批量栏继续走声明的 `POST` `route` 批量入队，核心保持对具体插件零耦合。`@sub2api/ui`、`@sub2api/host`、`@sub2api/vite-preset` 与 `HOST_UI_VERSION` 升至 `4.5.0`（向下兼容 `^4.0`–`^4.4` 插件）。
- **单账号交互式模型检测弹窗 `ModelCheckModal`**（CONTRACTS §164.16）：对标账号「模型测试」弹窗，由 `modelcheck` 插件基于核心 `accounts.probe` Go SDK 与 `@sub2api/ui` 原生组件实现。在账号列表单行点击「立即检测模型」（或账号详情「模型检测」页签点击「交互式检测」）直接弹出交互窗口，支持搜索与补充自定义模型、最多 3 模型并发实时探测、跨节点轮询与单行/全局随时停止（集群广播取消上游在途探测）、Top-3 校准置信度与「部分匹配」展示、展开查看 3 道指纹挑战题耗时/数字统计/折叠回答原文；不受后台分组规则或总开关限制，纯诊断不触发自动停用（命中后台规则的模型同步刷新列表指纹徽标与历史明细），后台定时巡检与多选批量队列保持原样不变。
- **发起模型检测免二次确认、定向空入队明确报错与列表徽标自动刷新**（CONTRACTS §23.3、§164.16）：移除 `modelcheck` 发起检测的二次确认弹窗；定向账号调用 `POST /run` 无可入队项时返回 `400` 明确双语原因；控制台对返回 `{ queued }` 的异步插件操作如实提示“已加入后台队列（N 项）”，且账号列表行内徽标在 `running > 0` 时每 10 秒自动刷新。
- **server 集群上线**（北京时间 21:45–21:53，`sup2api-ccp` + `sup2api-1`）：升级前在线备份 `before-0.3.24-20261221T134351Z.dump`（420,042,008 字节，`pg_restore --list` 934 条，sha256 `2688d51662932841bad7ac8e9834e89b7f5dcd4f18cb1ae932005c00cd7ae9c1`）；本机构建 `stage/own-0.3.24/`，`bin/sub2api` `03869d3e312ead1906274739c5306ff60580943493f9b771b9e2e96c730966c0`、`bin/sub2api-plugin` `26c58cb107dcdf8fa441c537890814fbf2ec6e7326aba07140fb4d0b31db5528`，11 个未变内置插件包（含 `codex-0.8.3` `64c9777c…`、`dynweight-0.9.2`、`moderation-0.16.3`）逐字节复用 `stage/codex-0.8.3`，新打包 `modelcheck-0.3.7.s2plugin`（`f3d9ad5e132c238df489288c344ae793a97cd502927036444dc4a96c79f70918`，内容摘要 `1ed835d5f499937748c1dd8241a4c80449ad6e4107b98fe47822dd310c103f48`，`sup2api-plugins-2026` 签名；24 个插件二进制均嵌 `x/net v0.64.0`，17 个第一方包离线 `HOST-VALIDATE-OK`），清单 **`4bb42a93f2f1efe780fc86c9448413cfdfd090e2da662276a5b6085ce307ae6a`**（bundle `69ff9e3c58ed51b368c98f28e8e27552decb6a63d64d457a14c3be8096f69bd8`，rolling，schema `71bd11c3…ed240d` 不变）。预检 `rolling-v1` 零阻断（revision 661 → 663），计划 `3c71587c0dc7c30a2c6327e43c03dc85`（`21:45:38.1–21:53:03.4`）先切 `sup2api-ccp`、无损排空 `sup2api-1` 约 20 条在途流后切换，本机 `3130`（1806/1806）与公网 `api.prophey.ai`（1417/1417）`/readyz` 全程 200 **中断 0 秒**；内置同步自动执行 `0005_probes.sql` 并将两节点升至 `modelcheck 0.3.7`，两节点核心 `0.3.24`、9 个启用插件全部 `active`、`restarts: 0`，各项配置与账号状态前后一致，日志 `ERROR 0`、`panic 0`。
- **ec2pool 集群上线**（北京时间 21:47–21:49，`32.191.20.99` Caddy 反代至内网 `10.60.1.7:18080`，`https://sup2api.32.191.20.99.sslip.io`）：升级前在线备份 `sup2api-pre-0.3.24-20261221T134716Z.dump`（223,054,643 字节，`pg_restore --list` 805 条 / `TABLE DATA` 116 条，sha256 `de4bef2c23d093dfc213a88779bddb0ea3209742b421e0e84586504325d46018`）；在 `ec2pool`（`stage/own-0.3.24/`）构建与 server 逐字节一致的 `bin/sub2api`（`03869d3e…`）与 `bin/sub2api-plugin`（`26c58cb1…`），复用 `own-0.3.22` 的 8 个未变包及 `stage/codex-0.8.3` 的 `codex-0.8.3.s2plugin`（`4585b1e5…`），新打包 `modelcheck-0.3.7.s2plugin`（`2ceb4bf93d2b2881a7c3373834979a4fb12f5277a7ca51914ac31b1701a79304`）、`dynweight-0.9.2.s2plugin`（`7ee70a153cdecd440f54f8425f6a8983e2dc62431ca0821c5d0c88ced96be90b`）、`moderation-0.16.3.s2plugin`（`6ddbebb82c194f096cb6d0688bedba5dc9fc5e5fe591bd45949d5099080d9663`）（`sup2api-ec2pool-2026` 签名，24 个二进制均嵌 `x/net v0.64.0`，17 个第一方包离线 `HOST-VALIDATE-OK`），清单 **`e0ea44a88c8aae400dbdc736a349ee48a6d7524e5823d338b9ebd989682fda87`**（bundle `03a46576445237ff4424ec990a08954a959e10ed5da3fcf155651e0c04a6e2dd`，rolling，schema `71bd11c3…ed240d` 不变）。预检 `primary-first-v1` 零阻断（revision 72 → 74），计划 `78e88bd7d1924af342ebf61ba2f0cc2a`（`21:48:06.7–21:48:22.2`）停服窗口约 **7.6 秒**；切换后核心 **`0.3.24`**，7 个启用插件全部 `active`（anthropic 0.6.2、`codex 0.8.3`、gemini 0.6.2、grok_build 0.3.3、`modelcheck 0.3.7`、`moderation 0.16.3`、openai 0.7.3）且 `restarts: 0`，存量账号与配置前后逐字节一致（`DB-INVARIANTS-IDENTICAL`），日志 `ERROR 0`、`panic 0`。

### 核心 0.3.23 与内置插件 modelcheck 0.3.6、dynweight 0.9.2、moderation 0.16.3（2026-12-21；无迁移，可滚动；UI SDK 4.4.0，插件协议 4、Host API 11 不变；server 集群先行上线，ec2pool 随核心 0.3.24 同步合入）

- **UI SDK 4.4.0 表格筛选条件与分页 URL 双向同步**（CONTRACTS §23.8、§173）：`@sub2api/host` 新增 `useUrlState(defaults, opts)` 并为 `useList` 扩展 `url?: boolean | ListUrlOptions`（首次请求前同步从 URL 水合筛选条件与页码/每页条数，默认值自动省略保持干净 URL，只增删本表自己的 query 参数、保留同路由无关参数，浏览器前进/后退自动还原重载）。**只有翻页走 `router.push`**（浏览器后退回到上一页），筛选变化、改每页条数、越界页自动退回末页都走 `router.replace`（连续输入不堆叠历史记录）；同一时刻多个表格的写入合并成一次导航，同路由其他代码改无关参数（如剥离跳入用的 `?account=`、切 `?tab=`）不会回滚表格状态；控制台同一页面只改 query 时不再滚回页首。`page_size` 上限从 500 改为 200（`MAX_PAGE_SIZE`，与核心和插件 SDK 的分页上限一致），页码越过末页时自动退到末页（主站与插件共用）。新增辅助导出 `urlInt`、`urlId`、`urlEnum`（URL 参数校验）、`useDraftFilters`（“下拉即查、搜索框提交才查”的草稿表单）、`peekHost`，以及类型 `UrlStateOptions<T>`、`ListUrlOptions<F>`；`parse` 改为增量覆盖（空串也会传入，返回 `undefined` 表示拒绝，未返回的键走内置转型）。`@sub2api/ui` 弹层外壳 `OverlaySurface` 从 `@sub2api/host` 导入 `URL_SCOPE_KEY`，自动隔离弹窗/抽屉内嵌表格；`SResourcePage` 新增可选 `url` 属性。
- **控制台全量表格 URL 化**：控制台 `useList` 默认开启 URL 同步，覆盖账号、账号分组、用户分组、代理、用户、我的 API Key、模型价格、优惠码、兑换码、充值订单、我的充值订单、余额流水、我的余额流水（`ledger_` 前缀）、本地发布者（`local_` 前缀，发布者管理页的页签同步到 `?tab=`）与三种视角的用量明细，并通过 `useUrlState` 覆盖用量概览、已安装插件、插件市场、后台任务、审计日志（插件详情页的审计页签用 `audit_` 前缀；页码越过末页时同样以 `replace` 退到末页）、可用模型、价格同步预览与协议与转换页面；刷新页面或分享链接即可保留全部筛选与分页状态。
- **内置插件表格同步接入**：`modelcheck` 0.3.5 → **0.3.6**（检测结果表筛选与分页；账号搜索框改为回车或点“搜索”才查询并回到第 1 页，打字过程不再发请求；从账号页跳入的账号筛选不再被回滚，清除后不残留）、`dynweight` 0.9.1 → **0.9.2**（有效权重 `status_` 与权重事件 `events_` 筛选及分页，账号跳入与“查看事件”的筛选切页签后保留，升级夹具同步为 `0.9.3-test`）、`moderation` 0.16.2 → **0.16.3**（审核记录、观察名单 `watch_`、审核方案 `schemes_` 与审核流程 `flows_` 筛选及分页；审核记录选“全部结果”后刷新仍是全部结果，地址里的非法排序与用户 ID 被忽略），清单均声明 `hostCompat: ">=0.3.23 <0.4.0"`、`hostUICompat: "^4.4"`。
- **代码**：develop `30b68681d`（PR #83 合并提交，讨论串 #94；GitHub Actions `next CI` run `50623342174` 9/9 全绿）。相对线上 0.3.22（`ec69f5db3`）只多 PR #81（GitHub Actions 提速与缓存优化）与 PR #83；核心迁移（最后仍为 `0137`）、runtime-contract（Host API 11）、网关、`next/sdk`、`next/codex-cli`（0.179.0）、`next/grok-cli`（1.0.45）及另外 14 个第一方插件都没有变化，schema `71bd11c3…ed240d`（137 条）不变；3 个升版内置插件均声明 `hostCompat: ">=0.3.23 <0.4.0"`、`hostUICompat: "^4.4"`，无新插件迁移。
- **server 集群上线**（北京时间 20:31–20:36，`sup2api-ccp` + `sup2api-1`）：升级前在线备份 `before-0.3.23-20261220T122456Z.dump`（422,631,139 字节，`pg_restore --list` 934 条，sha256 `63655c209b2bc881273749c2f723f9bb6fb764bde34e6f0261f1bafecc42339e`）；本机容器化构建 `stage/own-0.3.23/`（worktree `~/sup2api/release-0.3.23`；前端与 17 个插件原生界面 `typecheck`/`lint`/`test`/`build`、Go `-race` 单测、`TestCoreMigrationsApplyAndAreIdempotent` 实跑 PG、`released-check --strict` 全过），`bin/sub2api` `e341c69d3f564894695b50dc3e5e28e0e062e1f8c01d8c1ccdc8023280d9b486`、`bin/sub2api-plugin` `42cd3d7a8de8194da10b88ad53d9f310c23f639d9c1aab3c51d320e236abb7c0`；新打包并由 `sup2api-plugins-2026` 签名 `dynweight-0.9.2.s2plugin` `71d4f6caa2feb37046ba9b7b1cc3a90ace036a8901a0b6b4177225ee01c1c9c2`、`modelcheck-0.3.6.s2plugin` `685a31eb32063d98b2b95add43b012abe17e069e9d6b31f627d7a7c38c172def`、`moderation-0.16.3.s2plugin` `0a15fcb2e368c0967dbf15cc595a5b42999521eedd8a650b3fb3152df8328598`，其余 9 个内置包与 2 个 Rust helper（`sub2api-codex-cli` `4e97d12a…24bfa`、`sub2api-grok-cli` `81eef70b…c76f`）逐字节复用 `own-0.3.22`（`COMPARE-OK`，`trust.pub` `fcb98208…7b08` 不变；24 个插件二进制均嵌 `x/net v0.64.0`，17 个第一方包离线 `HOST-VALIDATE-OK`），清单 **`f6702d9a5b2dbed725366695299562384f8a5497b49841e73da88d2015cb30cc`**（bundle `cd302591eb0a7b940a07cbe481aa8b8b1a5df594fa93159045f321dfed167685`，rolling）。预检 `rolling-v1` 零阻断（revision 657 → 659），计划 `b9f1358bbda0cacfd0d68677ae7a60f4`（`20:31:50.7–20:35:28.5`）先切 `sup2api-ccp`、后切 `sup2api-1`（两边 stop 阶段均无损排空在途长流），本机 `3130`、公网 `api.prophey.ai`、dmit `3140` 三端 `/readyz` 每秒探测共 2,622 次全部 200，**中断 0 秒**；随后内置 rollout `#369`–`#371` 系统同意自动批准，把 `dynweight` 升到 **0.9.2**、`modelcheck` 升到 **0.3.6**、`moderation` 升到 **0.16.3**（20:35:44–20:36:07，`awaiting_consent` 0）。new-api 渠道 392 没有动。
- **核验**：两节点核心 `0.3.23`、网关 `0.1.141`，`bin/sub2api` 与构建一致，9 个启用插件全部 `active`、`restarts: 0`（anthropic 0.6.2、codex 0.8.2、**dynweight 0.9.2**、gemini 0.6.2、grok_build 0.3.3、mailer 0.3.1、**modelcheck 0.3.6**、**moderation 0.16.3**、openai 0.7.3）；失败策略、codex 设置、计费设置、moderation（保持 `enabled=false`）与 modelcheck 配置/verifiers 前后逐项一致；分组 9 临时密钥 `#200`（`claude-haiku-5-5`）经两节点各发一次流式与非流式 `/v1/messages`，4 次全部 `200`、`billed`，余额扣减与 billed 记录合计精确相等，密钥已删（`204`，无残留）；双节点 >35 分钟日志 `ERROR 0`、`panic 0`，`circuit breaker`、`billing_unavailable`、`gave_up`、helper `warning:` 均为 0，Valkey 无 `billing:breaker`；双端 19 条带查询参数的全站 URL 化控制台与插件路由及 11 个 JS/CSS 资源包全部 `200`，宿主共享块导出 `useUrlState`、`useList`、`useDraftFilters`、`urlInt`、`urlId`、`urlEnum`、`peekHost`，`GET /api/v1/ui/plugins` 中 3 个升版插件均声明 `host_ui_compat: "^4.4"`，其 UI 4.4 包与配套分页筛选接口全部 `200`。
- **观察**：升级前 30 分钟（北京时间 20:01:50–20:31:50）352 次、成功 96.02%，切换期（20:31:50–20:36:10）55 次、90.91%，升级后 30 分钟（20:36:10–21:06:10）366 次、93.72%。主力 `api_key 118`（new-api 渠道 392，`anthropic.messages`）升级前 **`99.40%`**（330/332）→ 切换期 **`100.00%`**（49/49）→ 升级后 **`99.08%`**（324/327），24 小时累计 99.64%（55,530/55,728）；两段的 5xx 构成一致，都是升级前就有的问题：分组 22（17 个 codex 账号均被管理员停用）的 `503 no available account` 11 → 13 次与零星上游响应头超时 `502` 2 → 3 次；`429`、overloaded、`401`、`499`、记账 pending/failed、自动停用均为 0。
- **回退**：无迁移，可零中断滚动；因 3 个升版插件声明 `hostCompat: ">=0.3.23 <0.4.0"`，须先经 `POST /api/v1/plugins/{dynweight,modelcheck,moderation}/upgrade` 分别降回 `0.9.1`/`0.3.5`/`0.16.2`，两节点均 `active` 后再用 0.3.22 清单 `fdb13e31…5dfe1` 预检并跑反向 `rolling-v1`，无需恢复数据库备份。
- **未做（当时）**：ec2pool 当时仍为核心 0.3.22（后于 12-21 随核心 0.3.24 一并升级；从跳板 `ec2pool` 登录 `10.60.1.7` 仍 `Permission denied (publickey)`，待公钥补齐后在 ec2pool 本机构建清单以 `primary-first-v1` 升级）；没有晋升 `main`、没有发插件 Release、没有向 sup2api-plugin 登记新版本。

### codex 0.8.3 与 `sub2api-codex-cli` 0.179.0（2026-12-21，ec2pool 集群 + server 集群零中断上线）：反共享/防套壳遥测自洁、跨账号切换残留剥离、9 包无环模块化与帧级加固（核心与网关二进制保持线上版本不变，SDK `paramoverride` 补齐追踪/关联头禁止透传兜底，`hostCompat` 仍为 `>=0.3.21 <0.4.0`；清单新增中风险 `"events"` 宿主权限用于账号变更事件实时清理；无迁移）

- **反共享/防套壳暴露遥测自洁与跨账号切换残留全链路清理（零用户业务请求改动）**（PLUGIN-CODEX §53）：WebSocket 帧 `client_metadata` 与 Rust 传输桥统一剥离 `ws_request_header_traceparent`、`ws_request_header_tracestate`、`ws_request_header_baggage`、`ws_request_header_oai_client_session`，并在传输桥与 `sdk/paramoverride` `blockedHeaders` 中禁止透传/覆写 `traceparent`、`tracestate`、`baggage`、`sentry-trace`、`oai-device-id`、`oai-client-session`、`cf-ray`、`cf-ipcountry`、`cf-visitor`；跨账号切换（`ForceSalted == true`）时全量剥离上一账号服务端签发的全部回放项 `"id"`（`msg_`/`amsg_`/`fc_`/`lsh_`/`mtc_`/`ctc_`/`tsc_`/`ws_`/`ig_`/`cmp_`/`rs_`）、Guardian `parent_response_id`、`previous_response_id` 与旧 `x-codex-turn-state`，并将上一账号 `call_*` 成对重盐化为当前账号隔离 `call_<24hex>`（同步映射 `passthrough.cell_id` 与 `executed_tool_calls`）；RLite `x-codex-turn-metadata.tool_namespaces_info` 剥离外部 MCP 命名空间，修复网关预注入 `prompt_cache_key` 遮蔽 Claude Code `cc_sess:`/`cc_sub:` 线程隔离，收敛 `(sandbox, sandbox_mode)` 组合并锁死 `analytics_enabled = !ids.TelemetryDisabled`；后台模拟遥测 `bgtelemetry` 在不改动 `/responses` 业务请求、工具定义与 MCP 调用的前提下，自动抑制非官方外源工具与非第一方私有 MCP 事件，保持多步单轮聚合与 OTLP 计数一致、`codex_turn_event` 殿后顺序、根轮次 OTLP `session_source` 归属账号 Persona（`maxSeriesPerShard = 1024`）、8h 虚拟守护进程常驻态（`ProcessResidentUntilMs` + `PersonaHash`）与 `codex_thread_initialized.created_at` 对齐 UUIDv7 时间戳；修复 `osinfo_legacy` 历史默认 UA 列表误收 `0.178.0` / `Ubuntu 24.4.0`，完整保持运营方插件 UA 预设配置。
- **零审计凭据同步、9 包无环 DAG 解耦架构与多节点单客户端不变式**（CONTRACTS §157.9–§157.10、§172.2，PLUGIN-CODEX §53）：清单新增 `"app.events.v1"` 订阅账号变更/状态/删除事件与 `passHeaders`（含 `x-claude-code-parent-session-id`，出站前 `RemoveHeader` 剥离），`Init` 新增零残留 `KVCompareAndSwap` `"kv"` 授权探测，配合 `ParseRefreshResponse -> SyncRefreshedAccountAuthWithPlan` 实现 0ms 跨节点 OAuth 刷新/套餐同步、`401` 失效令牌写入 `RetiredTokenHashes` 防复活、持久 WS 冻结旧令牌续传防护（`F-09`）及停用/改代理即刻失效（单调 `TokenGeneration`、**零 `Host.Account()` 调用、零 `audit_logs` 膨胀**）；将 `next/plugins/codex/internal/` 重构为严格有向无环图（DAG）的 9 个隔离包（`codexprim`、`persona`、`kvstore`、`account`、`wiredisguise`、`simstate`、`bgtelemetry`、`clientsim` 与极简宿主适配器 `codex`）并由 `architecture_guard_test.go` 强制单生产文件 `< 380` 行与无环依赖白名单；`PrecheckRequestFull` 单次 `KVGetMany` 覆盖 `"ck_<32hex>"` 非 UUIDv7 会话与父/分叉线程跨账号只读归属检测、拦截快钟客户端未来 UUIDv7 时间戳污染、空闲 `SessionSlot` 换主推进 `MaxWindowNumber++`/`"cleared"` 且 4 会话槽全在途时第 5+ 并发流以 `collab_spawn` 独立 `sub_thr:` 子线程借槽零碰撞隔离。
- **`sub2api-codex-cli` `0.179.0` 模块化、防走私与官方 `rust-v0.179.0` 线级对齐**：无状态桥接链路与独立 CLI 模块化隔离；`/otlp/v1/metrics` 采用 `zstd::bulk::compress` 单段帧头，`/codex/responses` 等端点启用 `fresh_connection` 隔离，单遍 `O(N)` 顶层 JSON 扫描器拦截 9 个敏感顶层键重复走私，SSE 终态边界 0ms 结束下游流并异步排空 `[DONE]`，Go/Rust 工具分类对称对齐；`/wham/accounts/check` 解析缓存 `account_routing_override` 注入 `x-openai-account-routing-override`，`codex-tui` 非 FedRAMP 冷启动非阻断预取 `GET /backend-api/wham/security-setup`。
- **两套集群零中断上线**（北京时间 20:20–20:33）：
  - `ec2pool`（`10.60.1.7`）构建 `sub2api-codex-cli` `0.179.0`（sha256 `2177ea53a8377ea5edb454c9db7adfd6b276e42b19056eef5504d494792a4770`，124 条 Rust 单测与静态 OpenSSL TLS 校验通过）与双架构 `codex-0.8.3.s2plugin`（sha256 `4585b1e5f21fd7d2f2a889ff7195d624dacf58dd93159ef97c676fe1b656d5d2`，内容摘要 `567a600bb0bc0a41b7442f18cd39c34d14bbfbeca1a31e5ac6f929727e9de3e2`，`bin/plugin` amd64 `b19c7df6fb864af43307e0f65e5b696fb11bd72fb3515a1230d39b3814bc55c4` / arm64 `06aa31715ba7d8cd8eca5cd07363f0a14eaae8b6160470d6a18ec2217f454e25` 均嵌 `x/net v0.64.0`，`sup2api-ec2pool-2026` 签名并通过 `trust.pub` `2214b9b9…` 与 12 个内置包离线 `HOST-VALIDATE-OK`），经管理 API 上传批准新增 `"events"` 等宿主权限并执行 `POST /api/v1/plugins/codex/upgrade {"version":"0.8.3"}`（rollout `#82`），`node-a` 核心 0.3.22 零停机热切换至 `codex 0.8.3`（本机 `18080` 与公网 `sslip` `/readyz` 全程 200 **中断 0 秒**，`state: active`、`restarts: 0`、`ERROR: 0`、`panic: 0`、插件 UA 预设设置原样保持且 `/p/codex/agent/default` 正常解析为 `Ubuntu 24.4.0` `0.179.0`，切换后 12 分钟承载 146 次 `200` 真实流量，`audit_logs` 后台刷屏 0 条）；
  - `server` 双节点集群（`sup2api-ccp` + `sup2api-1`）构建产出与 `ec2pool` 逐字节一致的 `sub2api-codex-cli`（`2177ea53…`）、双架构 `bin/plugin`（`b19c7df6…` / `06aa3171…`）与内容摘要（`567a600b…`），经 `sup2api-plugins-2026` 签名打包 `codex-0.8.3.s2plugin`（`64c9777c16685d989d796d57aee8add337ec96324e014e7ecce08d9a0b403354`），`bin/sub2api`（`e341c69d…`）与其余 11 个内置包逐字节复用 `own-0.3.23`（`COMPARE-OK`、24 个二进制均嵌 `x/net v0.64.0`、12 个内置包离线 `HOST-VALIDATE-OK`），清单 **`35f4c572111646d9772c03012aeae71da3ef1d54114065f90fe58f98113972d9`**（bundle `bad07f9218e894d43d28f745b024a1ddeed3d7f85ef8db739e2676fe30ce5fb5`），计划 `58700900b0f8480e55e80557f79b4280`（revision 659 → 661）先切 `sup2api-ccp`、无损排空 `sup2api-1` 12 条在途流后切换，本机 `3130`（2123/2123）与公网 `api.prophey.ai`（1666/1666）`/readyz` 全程 200 **中断 0 秒**；内置同步（rollout `#372`）自动批准 `"events"` 并将两节点升至 `codex 0.8.3`（9 个启用插件全部 `active`、`restarts: 0`，各项配置与账号状态完全一致，两节点均 `ERROR 0`、`panic 0`）。

## 2026-12-20

### 核心 0.3.22（2026-12-20，server 集群 + ec2pool 集群同步上线）：新建账号切换认证方式保留基本信息；代理支持部分掩码密码展示、查看与复制（`ec69f5db3`；无迁移，12 个内置插件包全部原样复用；server 双节点 rolling-v1 零中断，ec2pool 单节点 primary-first-v1；网关仍 0.1.141；插件协议 4、Host API 11 不变）

- **新建账号切换认证方式保留基本信息**（CONTRACTS §41.3、§110.9）：修复同一 `creationGroup` 内切换认证方式（如 Codex 设备码 ↔ Codex）时清空上方已填账号名称、账号分组以及已选/粘贴代理的问题。
- **代理部分掩码密码与查看、复制体验优化**（CONTRACTS §15.4、§21.5、§96.1、§96.3）：`GET /proxies`、`GET /proxies/:id` 新增不可逆部分掩码字段 `password_masked`（短密码全掩码 `"****"`，较长密码保留首尾 1–3 位便于区分同入口 `host:port` 下的不同代理账号）；`GET /lookup/proxies` 支持按主机、代理用户名、出口 IP 搜索，并在候选摘要返回 `protocol://[user[:password_masked]@]host:port`（无认证不显示多余占位，有出口 IP 时附带显示）。账号编辑弹窗与详情抽屉在关联可见代理时直接展示上述代理串与出口 IP，支持一键「复制」及（有密码且具 `proxy:manage` 权限时经 `POST /proxies/:id/reveal-url` 二次验证）「查看 / 隐藏」完整代理串；代理管理列表认证列同步展示部分掩码密码。
- **server 集群上线**（北京时间 03:34–03:48，`sup2api-ccp` + `sup2api-1`）：升级前在线备份 `before-0.3.22-20261219T192836Z.dump`（431,080,716 字节，`pg_restore --list` 934 条，sha256 `5258ea34fa5aba69809700414680af06abaef94ff7fda2497c5cafad75bef28d`）；本机构建 `stage/own-0.3.22/`（Linux `go test -race` 与前端 Vitest 361 个测试文件全过），`bin/sub2api` `0d71fd3159b75fb6ff054404d87f06f21398182c3ba123fce9c687625e559a09`、`bin/sub2api-plugin` `d104c9da79afc7a1dbdf09da48689461a7e652b917a171ca55657370bb5db237`，Rust 传输桥与全部 12 个内置插件 `.s2plugin` 包（含 `codex 0.8.2` `7e33ed00…`、`modelcheck 0.3.5` `c75d4544…`）逐字节复用 `stage/modelcheck-0.3.5` bundle（24 个插件二进制均嵌 `x/net v0.64.0`，17 个第一方包离线 `HOST-VALIDATE-OK`），清单 **`fdb13e315adaa747be2fed0733952aea973e66fd41cc7301f223574a4bd5dfe1`**（bundle `ec9b06c751a8b34e2794f5fd8c0a0e43fa08ed41b3ef106562f5405441011230`，rolling，schema `71bd11c3…ed240d` 不变）。预检 `rolling-v1` 零阻断（revision 655 → 657），计划 `048fdf989045e9c0ad72465905285119`（`03:34:26.9–03:45:04.9`）先切 `sup2api-ccp`、无损排空 `sup2api-1` 在途流后切换，本机 `3130` 与公网 `api.prophey.ai` `/readyz` 全程 200，**中断 0 秒**；两节点核心 `0.3.22`、9 个启用插件全部 `active`、`restarts: 0`，各项核心与插件配置前后一致，日志 `ERROR 0`、`panic 0`，`GET /api/v1/proxies` 与 `GET /api/v1/lookup/proxies` 实测返回部分掩码代理串。
- **ec2pool 集群上线**（北京时间 03:41–03:47，`32.191.20.99` Caddy 反代至内网 `10.60.1.7:18080`，`https://sup2api.32.191.20.99.sslip.io`）：升级前在线备份 `sup2api-pre-0.3.22-20261219T194104Z.dump`（213,308,443 字节，`pg_restore --list` 805 条 / `TABLE DATA` 116 条，sha256 `13eeb65180b5c462db2afc15f4cfd6589e6644625acb023c084f97ad62b38291`）；在 `ec2pool`（`stage/own-0.3.22/`）构建 `bin/sub2api` `0d71fd3159b75fb6ff054404d87f06f21398182c3ba123fce9c687625e559a09`（与 server 逐字节一致），12 个内置包全部逐字节复用线上已由 `sup2api-ec2pool-2026` 签名原包（含 `codex 0.8.2` `98fe7496…`、`modelcheck 0.3.5` `49c9cbb9…`），17 个第一方包离线 `HOST-VALIDATE-OK`，清单 **`2851aa55bac2f1396f6c211ea1c6e7d3e84bb40cd64c02c03daf780983b5db18`**（bundle `a5b446da57f9920db8da1515b83f445fc55f6281c48068d856118b0872ec05aa`，rolling，schema `71bd11c3…ed240d` 不变）。预检 `primary-first-v1` 零阻断（revision 70 → 72），计划 `9281998973f7836bf214bf632f0db6b9`（`03:41:51.5–03:42:06.0`）停服窗口约 **7.6 秒**；切换后核心 `0.3.22`、7 个启用插件全部 `active`、存量账号与配置前后逐字节一致（`DB-STATE-IDENTICAL`），日志 `ERROR 0`、`panic 0`，`GET /api/v1/proxies` 与 `GET /api/v1/lookup/proxies`（含 `#176`）实测返回部分掩码代理串且无多余“无认证”占位。

## 2026-12-19

### modelcheck 0.3.5（2026-12-19，server 集群 + ec2pool 集群零停机升级）：缺样题槽最多并发补发 3 次、`1/3` 或 `2/3` 有效样本按最高排名模型判定并显式提示“部分匹配”（`dbe0ef33d`；核心保持 0.3.21，`hostCompat` 仍为 `>=0.3.15 <0.4.0`）

- **缺样并发补发与部分匹配兜底判定**（CONTRACTS §164.15）：
  - **并发补发最多 3 次**：首轮并发发出 3 道题后，仅对未得到有效回答（`!Accepted`）且错误可重试（超时、`408`/`429`/`5xx`/`529`、上游过载/限流、`incomplete_answer`/`invalid_answer` 等；永久性 `4xx` 如 `400`/`401`/`403` 与宿主调用失败不重试）且剩余运行预算 ≥35 秒的槽位重新生成新题并发补发，最多补发 3 次（单槽最多 4 次尝试），凑满 3 条有效回答即停；每槽历次尝试均完整记入 `Sample.Attempts`，单次检测运行锁窗口相应放宽至 `13m30s`。
  - **部分样本按第一名模型判定 + UI“部分匹配”提示**：补发结束后若凑满 3 条有效回答仍按校准置信度 ≥75% 判定；若仅剩 `1/3` 或 `2/3` 条有效回答（`probability_status: "uncalibrated"`，`top_probability: 0`），直接按有效样本排名第一的候选模型与声明模型比对判定 `matched` 或 `mismatched`（仅 `0/3` 有效回答且曾有探测到达上游时为 `insufficient`），自动停用原因注明 `on <n>/3 partial samples`，检测结果表、账号详情“模型检测”标签页及账号列表内联徽章均显式展示警告徽标 `部分匹配 n/3`（`Partial n/3`）及无校准置信度说明。
- **两套集群零中断上线与 ec2pool 实测验证**（北京时间 23:40–23:55）：
  - `ec2pool`（`10.60.1.7`）构建 `modelcheck-0.3.5.s2plugin`（`49c9cbb9df9fb96517855d08aeb350b6b625bf2f39bddf575dd77ca5da9542c5`，双架构 `bin/plugin` `8cae23d9…` / `e7695cec…` 均嵌 `x/net v0.64.0`，`sup2api-ec2pool-2026` 签名，12 个内置包 `HOST-VALIDATE-OK`），经管理 API 上传审批并执行 `POST /api/v1/plugins/modelcheck/upgrade {"version":"0.3.5"}`（rollout #81），`node-a` 核心 0.3.21 零停机热切换至 `modelcheck 0.3.5`（`state: active`、`restarts: 0`、`ERROR: 0`、本机与公网 `/readyz` `200`）；随后对 0.3.4 下因单题超时处于 `insufficient` 的 14 个在线账号重测 `gpt-6.3-astra`，其中 12 个经并发补发凑满 `3/3` 有效样本校准判定 `mismatched`（`gpt-5.6-luna` `99.9%–100.0%`），2 个（`#59`、`#94`）补发后以 `2/3` 部分匹配兜底判定 `mismatched`（`gpt-5.6-luna`），14 个降智账号已全部停用；
  - `server` 双节点集群（`sup2api-ccp` + `sup2api-1`）Linux `go test -race` 与前端 Vitest 单测全过，打包 `modelcheck-0.3.5.s2plugin`（`c75d454431ee65ff59fd27e5886a2469c9309de223faae5b405f68941474717d`，双架构 `bin/plugin` 与 `ec2pool` 逐字节一致，`sup2api-plugins-2026` 签名，`bin/sub2api` `2060a300…`、`codex-0.8.2.s2plugin` 与其余 10 个内置包逐字节复用，24 个二进制均嵌 `x/net v0.64.0` 且 `HOST-VALIDATE-OK`），清单 **`ace1c894ff865a754955fa56c6e057b72b063a5b5eb165ed307279a6a2836dd9`**（bundle `02d29afe254f0c196c7b9c0645e98ba1b7b9c0e51f6b1c4eef2a0161adc698c6`），计划 `9a2cdf09781d8f20b78831656e420cbc`（revision 653 → 655）先切 `sup2api-ccp`、无损排空 `sup2api-1` 在途流后切换，**中断 0 秒**，内置同步自动将两节点升至 `modelcheck 0.3.5`（`state: active`、`restarts: 0`、`ERROR: 0`）。

### codex 0.8.2（2026-12-19，server 集群 + ec2pool 集群零停机升级）：多节点零 L1 明文鉴权与持久 WS 退役令牌防护、会话池无锁 CAS、WS `426` 粘性保全及 `0.179.0` 线级细节终审对齐（`023da8f2d` / `95b85a7bf`；核心保持 0.3.21，`sub2api-codex-cli` 0.179.0 随包重编，`hostCompat` 仍为 `>=0.3.21 <0.4.0`）

- **多节点令牌轮换、持久 WebSocket 冻结旧令牌防护与零 L1 明文存储**（CONTRACTS §172.2，PLUGIN-CODEX §52）：`cli:auth:<acct_id>` 全部改为 `writeBackendOnly` / `readBackendOnly` 直读直写 Redis KV，移除 `PrepareRequest` 常规批量预取，仅用 32 字节 SHA-256 摘要 `authMemo` 做进程内写入节流并以空载荷 `"state.v1"` 广播仅唤醒持有 `telemetry:owner:<acct_id>` 的值班节点重读 KV，保证全集群任意非值班节点的进程内存与 L1 缓存**零明文 OAuth 令牌**；`ClientState` 跨空闲重置保留 `LastTokenHash` 与最近 8 个 `RetiredTokenHashes`，拦截持久 WebSocket 连接握手冻结 `s.pacct` 旧令牌回写覆盖新刷新令牌；`activeTurnRecord` 记录 `WireAccessToken` 并维护 60 秒单步 `prev` 重试链，前台与后台统一仅在 `401`（解耦前台 `403` 与非对话旁路观测）时校验本次请求令牌是否已被新令牌取代，消除旧令牌在途 `401` 误熔断与 `401 -> Refresh -> 重试 200` 丢 `codex_turn_event`。
- **分布式状态机、WS `426` 回退与有界停机加固**：`resolveAccountPools` 移除分布式轮询锁与微批盲写，改为进程内互斥 + 纯函数 `KVCompareAndSwap` 原子更新 `cli:pool:<acct_id>`；`handleBroadcast` 收到非空广播时同步清理同键待刷 `dirty`；OTLP 分片 `flushLocalShardsAndDirty` 串行化并在连续 8 次 CAS 冲突或 RPC 失败时自动回滚至内存；`Plugin.Shutdown` 先关辅助进程排空末次 `stdout` 观测行，再按父 `ctx` 预算切分协程等待与末次 KV 落盘/`LockRelease`，值班循环监听 `keepCtx.Done()` 在租约丢失时即刻退位；WS 握手 `426 Upgrade Required` 从 `IsUpstreamFailure()` 豁免并在吸收 `Set-Cookie`/`ETag` 后提前返回，完整保留 `__oailb`/`__cflb` 粘性 Cookie、`TurnState` 与 HTTP 回退轮次记录。
- **官方 `rust-v0.179.0` 线级细节终审对齐与编译期零直连守卫**：对齐官方 `0.179.0` 全部 15 款模型画像（`gpt-6.3*` `persistent -> "disabled"` 且禁止注入 `"summary": "auto"`，`ultra -> "xhigh"/"max"`，`gpt-5.5` `"max" -> "xhigh"`）、无 `reasoning.summary` 时剥离 `stream_options`、`Responses Lite` 强制 `parallel_tool_calls: false`、`request_country: "XX"` 改写为 JSON `null`、`memory_consolidation` 剥离 6 个线程/窗口标识键、Go 与 Rust 双侧补齐 `Raspberry Pi OS` 等 Linux 发行版前缀（`sandbox: "seccomp"`）、`managedConfigPlans` 补齐 `"hc"`/`"education"`、Statsig `window_type` 动态映射、工具事件 `final_approval_outcome: "unknown"` 与进程内子代理 `codex_thread_initialized` `rpc_transport: "in_process"`，以及 `sub2api-codex-cli` 桥接模式下 `auth.openai.com` 官方鉴权请求头序；新增编译期 AST 零直连守卫 `TestNoDirectNetworkOrTLS`。
- **两套集群零中断上线**（北京时间 21:54–22:00）：
  - `ec2pool`（`10.60.1.7`）构建新 `sub2api-codex-cli`（`cda74f776b7794ea94947a75648b4d8c8eea06b2f3f037ca489960e7720977df`，`0.179.0` 静态 TLS 通过）与 `codex-0.8.2.s2plugin`（`98fe7496cfe1d4d6ca0fb96bcc605e30841afc8fa1c66acb332d155a2146c189`，`bin/plugin` `4dcb484e…073342`，`sup2api-ec2pool-2026` 签名），经管理 API 上传审批并执行 `POST /api/v1/plugins/codex/upgrade {"version":"0.8.2"}`（rollout #80），`node-a` 核心 0.3.21 零停机热切换至 `codex 0.8.2`（`state: active`、`restarts: 0`、`ERROR: 0`、公网 `/readyz` `200`、真实流量即刻承载且 `audit_logs` 后台刷屏 0 条）；
  - `server` 双节点集群（`sup2api-ccp` + `sup2api-1`）构建新 `sub2api-codex-cli`（`4e97d12ab93722c13276b75fb3b76b840282deeb6bdda411b104114552924bfa`，`0.179.0` 静态 TLS 通过）、Linux `go test -race` 全过，打包 `codex-0.8.2.s2plugin`（`7e33ed009c044da53e8f1a4caf37067fdd1e1d0de9fd3578909985f37799d544`，`bin/plugin` `4dcb484e…073342`，`sup2api-plugins-2026` 签名，`bin/sub2api` `2060a300…` 与其余 11 个内置包逐字节复用，24 个二进制均嵌 `x/net v0.64.0` 且 `HOST-VALIDATE-OK`），清单 **`dd4ff12931ee94bc459282551a272f36e12a8c0eda29eb898a641ec8ce30dbf9`**（bundle `7499db7cf53ec63a7b1ac6e7eaaecd39dcfe8dcf544477ac40e5d1a0d3a6056e`），计划 `2d76a517c5052e4b81431f4a56faad1e`（revision 651 → 653）先切 `sup2api-ccp`、无损排空 `sup2api-1` 15 条在途流后切换，**中断 0 秒**，内置同步自动将两节点升至 `codex 0.8.2`（`state: active`、`restarts: 0`、新实例 `ERROR: 0`）。

### codex 0.8.1（2026-12-19，server 集群 + ec2pool 集群零停机升级）：Redis `cli:auth:<acct_id>` 跨节点活跃令牌实时同步与 OTLP 分钟分片 CAS 原子合并（`63ac01e4a`；核心 0.3.21 与 `sub2api-codex-cli` 0.179.0 不变，`hostCompat` 仍为 `>=0.3.21 <0.4.0`）

- **跨节点 OAuth 令牌轮换实时同步与故障接管**（CONTRACTS §172.2，PLUGIN-CODEX §51）：活跃账号运行时鉴权快照写入插件隔离 KV `cli:auth:<acct_id>`（`TTLClientAuth = 30m`，随 20s 活跃步长与长连接完成帧自动续期）并广播 `state.v1`；当流量从节点 A 全部切至节点 B 并在节点 B 触发核心刷新 OAuth `access_token` 时，值班节点 A 毫秒级热更新内存凭据并在每次周期鉴权心跳前从 Redis 拉取最新快照（后台心跳遇 `401/403` 先核对 Redis 是否已有新令牌避免误熔断；原值班节点重启/停机后备用节点直接从 Redis `cli:auth` 恢复鉴权心跳，全程零 `Host.Account` 审计日志读取）；连续 15 分钟空闲停机、账号停用、真 `401/403` 熔断及 `StopAllOwners` 时立即从 Redis KV 与全集群 L1 删除 `cli:auth:<acct_id>`。
- **OTLP 分钟分片原子排空 + `KVCompareAndSwap` 增量合并与摘取**：各节点刷盘时原子排空内存累加器（RPC 异常回滚零丢点）并以 `KVCompareAndSwap` 增量合并进 `otel:shard:<acct_id>:<min_epoch>:<node_id>`；值班节点以 `KVCompareAndSwap(..., Delete: true)` 原子摘取并删除非空分片，彻底消除同分钟多次刷盘覆盖及跨分钟/时钟偏移晚到观测的重复计数。
- **两套集群零中断上线**（北京时间 14:55–15:05）：`ec2pool`（`10.60.1.7`）构建 `codex-0.8.1.s2plugin`（`aa6ef6b20f968b10531b93070d6a8ca5e40077d13cbdcd3f61238b7b510d8db9`，`sup2api-ec2pool-2026` 签名）经管理 API 热升级（rollout #79），`node-a` 零停机切换至 `codex 0.8.1`（`restarts: 0`、`ERROR: 0`）；`server` 双节点集群（`sup2api-ccp` + `sup2api-1`）构建 `codex-0.8.1.s2plugin`（`90736065b41185da848513601ebcaf69ad632af1e394299374bf70072d555a69`，`sup2api-plugins-2026` 签名，复用 `bin/sub2api` `2060a300…`、`sub2api-codex-cli` `07a8035d…` 与其余 11 个内置包），清单 **`370c2510adfc03db12ee780a773e43933a08cd1e9cae2c93185c3933c81fb5a5`**（bundle `d74248a8497ad8d56b32b04cef9228132405269e1073e92c981f2cfd6f6b7ded`），计划 `6110f4213097a598a7e06ccf5d480df8` `rolling-v1` 零中断完成，两节点 `codex 0.8.1` active、`restarts: 0`、`ERROR: 0`。

### 核心 0.3.21 与 codex 0.8.0（2026-12-19，server 集群 + ec2pool 集群同步上线）：对齐官方 `codex-rs` `rust-v0.179.0`、跨协议客户端伪装与防 Turn 限流、全量客户端/请求遥测模拟、多节点状态同步、6 预设上游身份 UI 与 `sub2api-codex-cli` 0.179.0 纯指纹解耦（`cb32324b9`；server 双节点 rolling-v1 零中断；ec2pool 自 0.3.13 primary-first-v1 升级含迁移 0135–0137；网关仍 0.1.141；插件协议 4、Host API 11 不变）

- **`SendAccountRequestRequest.background`、`clibridge.Config.OnStdoutLine` 与跨协议粘性头防漏**（CONTRACTS §91.1、§112.4、§172.1）：`HostService.SendAccountRequest` 新增可选布尔字段 `background`（为 `true` 时跳过写 `audit_logs`，保留全部归属、主机白名单、联网策略、SSRF 与账号代理 fail-closed 检查，供高频后台遥测与心跳使用）；`pluginsdk/clibridge` 新增 `OnStdoutLine` 非阻塞行回调，供无状态传输桥向插件回传被动流观测；核心网关跨协议转换路由（如 `anthropic.messages` → `openai.responses`）不再透传源协议粘性规则的 `pass_headers`（如 `x-claude-code-*`），原生路由透传保持不变。
- **codex 0.8.0 + `sub2api-codex-cli` 0.179.0**（`hostCompat` `>=0.3.21 <0.4.0`，CONTRACTS §172.2，PLUGIN-CODEX §50）：
  - **升级对齐官方 `rust-v0.179.0`、结构化上游身份预设与跨协议会话伪装防限流**：出站 `version` 头（含 `/codex/models`）与内置内核升至 `0.179.0`；账号表单与插件设置页移除手工 `User-Agent` / `Originator` 原始文本框，补齐 `MacOS / Linux / Windows` × `Desktop / CLI` 六大客户端预设与 `全局配置 / 独立配置` 切换，自动生成 `Codex Desktop`（`rpc_transport: "stdio"`、OTLP `codex_desktop`）或 `codex-tui`（`in_process`、`codex-tui`）身份并在读取存量预设时自动跟随最新 `0.179.0`；`sandbox` 对齐 `0.179.0` 官方 7 值集合（Linux `"seccomp"`、Windows `"windows_sandbox"`、macOS `"seatbelt"`），剥离未知顶层 JSON 键并严格校验改写 `reasoning`、`text`、`include`、`stream_options`、`x-codex-turn-metadata`（含 `subagent_kind`、子代理 `/root` `agent_name`、`memory`/`guardian` 专属字段与 `+5m` 未来时间戳防护）及 `passthrough` 四键白名单；识别 Claude Code `_session_<uuid>` / `x-claude-code-session-id` / `SessionFingerprint` 并剥离内联 `<system-reminder>` 防漂移，以会话级有序 `ThreadMeta.TurnEpochs` 稳定还原无状态多轮历史 `turn_id`（`TurnIDMap` 仅保留显式 `turn_id` 非恒等改写），`>4` 并发会话共享 `SessionSlot` 时按 `logical_thread_id` 完全隔离 `TurnState`/`PendingTurn`/`TurnEpochs`，`PreferBorrow` 辅助请求避开借用父会话同槽避免自父级、零额外消耗 5 槽/10 分钟根轮次配额，防止触发 `429 turn_rate_limit_exceeded`。
  - **插件与 CLI 职责彻底解耦 + 多节点 Redis 状态同步**：`sub2api-codex-cli`（`serve` 模式）裁剪为纯无状态线级指纹与传输桥（静态 OpenSSL TLS 指纹、各端点精确请求头顺序与外源 SDK 头兜底清洗、`/otlp/v1/metrics` Rust `zstd` 压缩、`ab.chatgpt.com/v1/*` `Accept-Encoding: identity`、WebSocket 帧层与 `stdout` NDJSON 被动观测）；Cookie 罐（含 529 淘汰粘性 `__oailb`/`__cflb`、426 保留）、`SessionSlotPool`、`RootTurnPool`、`TurnState`、WebSocket `previous_response_id` 血缘及 `/v1/chat/completions` / `/v1/messages` 缺失 `reasoning.encrypted_content` 回填全部迁入 Go 插件，经单一 `"telemetry"` KV 命名空间 + `"state.v1"` 集群广播在多节点间实时同步。
  - **1 账号 = 1 在线客户端遥测模拟与 15 分钟空闲彻底停机重激活**：清单新增 `ab.chatgpt.com` 与 `broadcast` 权限，插件设置新增 `telemetry_enabled` 开关（默认开启，关闭时立即停止全部后台 worker 并释放锁）；会话/轮次级遥测（按出站槽单发的 `codex_thread_initialized`、整轮多步聚合的单条 `codex_turn_event` 及条件 `codex_web_search_event` / `codex_image_generation_event` / `codex_compaction_event`，排除账号测试请求）由处理请求的各节点直接经账号代理发送（零跨节点 OAuth 令牌存储）；客户端级冷启动（`wham/accounts/check`、`wham/statsig/bootstrap`、`codex/models?client_version=0.179.0`、`wham/settings/user` 及 13 类托管计划 `wham/config/bundle`）与周期心跳（60s OTLP Delta 双 POST 含 `codex.multi_agent.*` 指标、270s 及跨节点 `x-models-etag` 广播即时唤醒刷新 `codex/models`、30–60m 后台 `accounts/check`、10m `statsig/bootstrap` + `/v1/rgstr` 真实曝光、15m 托管计划 `config/bundle`）统一由持有 `telemetry:owner:<acct_id>` 的唯一值班节点执行；连续 15 分钟无活跃会话后自动收割末次分片、重置冷启动状态并释放锁停机（非 24 小时在线），下次请求到达时重新完整冷启动，遇 401/403 立即跨节点终止全部 worker 不复活。
- **server 集群上线**（北京时间 13:53–14:00，`sup2api-ccp` + `sup2api-1`）：备份 `before-0.3.21-20261219T054921Z.dump`（425,966,988 字节，sha256 `3fc8f28f…70341`）；本机构建 `stage/own-0.3.21/`，`bin/sub2api` `2060a300…f640f`、`sub2api-codex-cli` `07a8035d…5854e`（`0.179.0`）、`codex-0.8.0.s2plugin` `a51f6a14…b9a98`（`sup2api-plugins-2026` 签名），其余 11 个内置包逐字节复用 0.3.20 bundle；清单 **`c62c67d1a2cbcbb71001b85d9ae4ab2c7229f62cbe4058d4e48845a331f1046c`**（bundle `ca3006e1…99f3c`，rolling）。预检 rolling-v1 零阻断（revision 647），计划 `5b8c993d8423890e0d49ffc6e91687bb` 零中断完成，内置 rollout（#365）自动将两节点 codex 升至 0.8.0；两节点 9 个插件 active、restarts 0、ERROR 0、panic 0，配置前后一致，分组 9 临时密钥（198，已删）4 次跨节点流式与非流式冒烟全部 200 billed（扣费 `0.00002720`）。
- **ec2pool 集群上线**（北京时间 14:01–14:04，`32.191.20.99` Caddy 反代至内网 `10.60.1.7:18080`，`https://sup2api.32.191.20.99.sslip.io`）：自 0.3.13 跨版本升级（含迁移 0135–0137、站点配置、modelcheck 0.3.4 与 `x/net` v0.64.0 全套内置包）；预检 `request_precharges` 0 行，在线备份 `sup2api-pre-0.3.21-20261219T055111Z.dump`（206 MB，sha256 `881936e8…2b5ce`）；在 `ec2pool`（`stage/own-0.3.21/`）构建并用 `sup2api-ec2pool-2026` 签名（`bin/sub2api` `2060a300…f640f`、`sub2api-codex-cli` `78fda4f8…eb9ba` `0.179.0`），清单 **`53fcf56b58212e80578a9c1bbf1622c9a18caeee459594f6c300495161c7871b`**（bundle `a2694275…ee020`，maintenance）。预检 primary-first-v1 零阻断（revision 68），计划 `850b18aff74d24ad6c779cb140c3516c` 停服约 8.1 秒完成迁移（`schema_migrations` 134 → 137，`request_precharges` 已删），内置 rollout（#75–#78）自动将 7 个已启用插件升至新版本（anthropic 0.6.2、**codex 0.8.0**、gemini 0.6.2、grok_build 0.3.3、**modelcheck 0.3.4**、**moderation 0.16.2**、**openai 0.7.3**），5 个 install-only 插件保持 `installed`；配置前后一致，Valkey 无 `billing:breaker`，日志 ERROR 0、panic 0，临时密钥（103）已删。
- **未做**：尚未晋升 `main`、未发插件 Release、未向 sup2api-plugin 登记新版本。

## 2026-12-18

### 核心 0.3.20（2026-12-18，仅 server 集群；ec2pool 不动）：站点配置、codex 0.7.11、modelcheck 0.3.4（`21d424c0c`；无迁移，server 双节点 rolling-v1，零中断；网关仍 0.1.141；插件协议 4、Host API 11 不变）

- **代码**：develop `21d424c0c`（PR #78 合并提交，讨论串 #86；CI 全部通过）。相对线上 0.3.19（`e710e5ff0`）：核心迁移、runtime-contract、网关、`next/grok-cli` 都没有变化，schema `71bd11c3…ed240d` 不变；核心新增 `internal/site`（站点配置）、app 接线和控制台页面；SDK `clibridge` 把辅助进程 stderr 的 `warning:` 行改为 Warn 级别；`next/codex-cli` 源码有变化（版本号仍是 0.178.0）。内置插件只有 codex 0.7.10 → **0.7.11**、modelcheck 0.3.2 → **0.3.4**（权限 id 不变，只改了说明文字）。`main.Version`、`build-go.sh` 默认值构建时仍是 `0.3.18`，以 `VERSION=0.3.20` 注入；本次发布记录把这两处改为 `0.3.20`。
- **构建**（server 本机，`stage/own-0.3.20/`，脚本自 own-0.3.19 复制，worktree `~/sup2api/release-0.3.20`，Go 段 164 秒）：`bin/sub2api` `295b7b805d917dfffc0576f926fa5590040dbc6d68d93228713867c395882f5e`、`bin/sub2api-plugin` `7375dadbf97966e2b468401a8f6560d4a92dbe2bf598f4b22fd7ed03bcef4a56`。codex-cli 用 cargo 重新编译（`rust:1-trixie`，`--release --locked`，静态 TLS 检查通过，`--version` 仍是 0.178.0）：`4a24eb13a7692b435f84d04d002b040810f26d5c562ad444329da664cc3da02e`；grok-cli 断言自 `e710e5ff0` 无变化后从 0.3.19 stage 复制（`81eef70b…c76f`）。新包：`codex-0.7.11.s2plugin` `ca7407b12e9356176453aeb0e4f23b4dacf1e14fcde801d8bab036ba9940cb69`（包内 helper 与新编二进制一致）、`modelcheck-0.3.4.s2plugin` `d78b9d6ac55ed62d2cfeca9971a3e624baf83e6c1ecc69d857b43c00305a2766`（密钥 sup2api-plugins-2026）。其余 10 个内置包逐字节复用 0.3.19 bundle（grok_build 0.3.3 的版本没变，但 SDK 改了会让重建字节不同，所以也复用原包）：anthropic-0.6.2 `59fe7f4c…`、dynweight-0.9.1 `3cc020fe…`、gemini-0.6.2 `517d6335…`、grok_build-0.3.3 `425d014c…`、mailer-0.3.1 `6b2416d7…`、moderation-0.16.2 `c32ef160…`、newapi-0.3.1 `700f4d38…`、openai-0.7.3 `f48ddf92…`、sub2api-0.3.1 `5f0e28de…`、typesafe-0.3.1 `3458bc5a…`。与 0.3.19 bundle 比对只有 `bin/sub2api`、`bin/sub2api-plugin`、codex 0.7.10 → 0.7.11、modelcheck 0.3.2 → 0.3.4；install-only.txt、trust.pub（与线上一致，`fcb98208…7b08`）、trust.keyid 相同；24 个插件二进制都是 `golang.org/x/net v0.64.0`；17 个第一方包离线生产模式校验通过。清单 **`32e11f3992c2fa509b7fff33d230c1036dcec65d4e257ba7a0aea17e8f86fc6c`**（bundle `7b04a1dc…22c8`），strategy rolling。构建前 `updater.releases` 没有 0.3.20。
- **helper 指纹**：用 `next/tools/fpcapture/golden/candidate-all.sh` 对黄金样本 `codex-0.178.0`（11 个场景，responses 与 wham/accounts/check 两个端点）回放，新 helper（`4a24eb13…`，配 0.7.11 插件）与线上旧 helper（`b1c57b70…`，配 0.7.10 插件）的比对结果逐字相同：TLS（JA3/JA4、扩展集合）、HTTP/1.1（无 ALPN）、请求头和请求体都没有新增差异。剩下的差异两者一样：UA 里的系统版本（样本采于 Debian 12，候选机是 Debian 13，取决于宿主）和 http-large 第二条连接握手的 Cookie 回放时序（#71 已说明）。
- **部署前**：备份 `~/sup2api-managed/backups/core-0.3.20-pre/before-0.3.20-20261218T091552Z.dump`（519,524,612 字节，`pg_restore --list` 934 条，sha256 `97ef668db5e01ad8a26571f1c7e89af333ac84fc90033bce8e32fd191c86a897`）。只读导出失败策略、codex 设置、计费设置、moderation、modelcheck 配置与流量基线（server `~/rel0320/`）。无迁移，new-api 渠道 392 没有动。
- **上线**（北京时间 17:33–17:34）：预检 rolling-v1、blockers 为空（revision 645）；计划 `78594078691f2b0cbd13fca1128c6562` 17:33:15–17:34:07，ccp 先滚、sup2api-1 后滚（两边在途请求都很少，stop 各 2–4 秒）。**中断 0 秒**（3130 656 次、`api.prophey.ai` 612 次、ccp 3140 714 次每秒探测全部 200）。计划完成后内置 rollout 把 codex 升到 0.7.11（17:34:19–17:34:26）、modelcheck 升到 0.3.4（17:34:21–17:34:28），系统同意自动批准，没有 awaiting_consent。
- **核验**：两节点核心 0.3.20，9 个插件 active、restarts 0（anthropic 0.6.2、**codex 0.7.11**、dynweight 0.9.1、gemini 0.6.2、grok_build 0.3.3、mailer 0.3.1、**modelcheck 0.3.4**、moderation 0.16.2、openai 0.7.3），两节点 `bin/sub2api` 与 codex helper 都与构建一致；失败策略、codex 设置、计费设置、moderation（仍为 `enabled=false`）、modelcheck 配置与 verifiers 都与升级前相同；`GET /api/v1/settings/site` 200，返回 `{"name":"","logo_url":null}`，`settings` 表没有 `site` 行，首页标题仍是 sub2api，`/favicon.svg` 200。两节点日志 ERROR 0、panic 0，`circuit breaker`、`billing_unavailable`、`gave_up` 0，helper 的 warning 0，`local state` 与 CAS/swap 冲突 0；Valkey 共享状态键正常（`pool:<sha>:t2` 1 个、`:r2:*` 306 个），没有 `billing:breaker`。分组 9 临时密钥（197，已删）经 `api.prophey.ai`（ccp）和 3130（sup2api-1）各发非流式、流式 `/v1/messages` 共 4 次，全部 200、billed（anthropic@0.6.2），余额变化等于费用合计 0.000026，503 billing busy 0。
- **观察**：升级前 30 分钟（17:03–17:33）36 次、30.56%；升级后 30 分钟（17:34–18:04）39 次、58.97%（含冒烟 4 次）。两段的失败都来自升级前就有的问题：key 181 的 503 no available account（分组 22 的 17 个 codex 账号都被管理员停用，最后一个 #150 在 14:14 停用）各 11 次；key 182（账号 129）的上游 400 invalid request 8 → 5 次、上游 503 Overloaded 6 → 0 次。401、pending/failed、自动停用都是 0。codex 流量从 14:14 起就是 0，升级前后都无法统计成功率。api_key 118 最近一次请求在 08:08，前后窗口都是 0 次，24 小时 99.12%（452/448）不变。
- **modelcheck**：手动触发已有规则（`POST /p/modelcheck/run {"group_id":22}`，不改规则）返回 queued 0：规则覆盖的分组 22 账号都是“禁用”状态，0.3.2 和 0.3.4 默认都不检测禁用账号，下一轮定时检测（20:00）也会是 0。0.3.4 的耗时因此还没法和 0.3.2 比；0.3.2 的最后一次检测（14:00，账号 #150）用时 739.7 秒，14 次探测中 4 次 `probe_timeout`。
- **回退**：无迁移，用 0.3.19 清单 `9b4bb7964625cea9a0c7d62f92bbdf7fae0413bced2d57d86947ebc24997a5b6` 反向 rolling-v1（预检无 blocker 再执行，零中断）。插件只升不降：回到 0.3.19 核心后 codex 仍是 0.7.11、modelcheck 仍是 0.3.4（`hostCompat` 兼容）；确需降回用 `POST /api/v1/plugins/codex/upgrade {"version":"0.7.10"}`、`POST /api/v1/plugins/modelcheck/upgrade {"version":"0.3.2"}`（旧版本在 plugin_versions 里仍是 approved；未实测）。
- **未做**：没有晋升 `main`、没有发插件 Release、没有向 sup2api-plugin 登记新版本；ec2pool 没有动。
- 现场文件：server `~/rel0320/`、`~/sup2api-managed/stage/own-0.3.20/`；dmit `/root/rel0320/`；部署记录见共享目录 `thread88/deploy-server-0320.md`。

本次发布包含的改动：

### 站点配置：自定义站点名称与 Logo（随核心 0.3.20 上线；无迁移，可滚动；讨论串 #84）

- **控制台**：系统设置新增“站点配置”页：设置站点名称（最多 64 个字符，留空恢复默认），上传 Logo（PNG、JPEG、WebP、GIF、ICO、SVG，最大 1 MB），可删除 Logo 恢复默认。侧栏左上角、登录页、浏览器标签页标题和 favicon 显示自定义的 Logo 与名称，保存后立即生效；未配置时保持默认（sub2api 与 “S” 图标）。侧栏的版本号照旧显示。只有 `settings:read` 的用户只能查看。
- **核心**：新模块 `internal/site`，设置存在 `settings` 表的 `site` 行；公开接口 `GET /api/v1/site`、`GET /api/v1/site/logo`（登录前可读），管理接口 `GET|PUT /api/v1/settings/site`、`PUT|DELETE /api/v1/settings/site/logo`（`settings:read` / `settings:manage`）。Logo 类型只按内容识别；SVG 含脚本、事件属性、`javascript:`、`foreignObject`、外部引用等一律拒绝；图片接口带 `nosniff` 与沙箱 CSP。多节点：保存后广播 `config:changed`（`settings.site`），各节点立即重读。保存写审计。见 CONTRACTS §171。

### codex 0.7.11（讨论串 #85，修复 #83 审查的 S1–S11）：共享状态的健壮性与可观测性（随核心 0.3.20 上线；改插件、随包辅助进程和核心 SDK `clibridge`；无迁移，可滚动，插件协议 4、Host API 11 不变，`hostCompat` 仍为 `>=0.3.14 <0.4.0`；辅助进程版本仍是 0.178.0，出站指纹不变）

- **CAS 结果不确定时认出自己的写入**（PLUGIN-CODEX §49.1）：go-redis 超时重发 `EVALSHA`、请求中途取消时，CAS 可能已生效而辅助进程以为没写成。现在“冲突但现值就是自己要写的”算写成功；WebSocket 租约闭包认出自己的 id，租约在 CAS 前登记，调用报错或被丢掉时后台释放；accounts/check 认出自己的到期时间，抢到后没走完就把本节点设回到期，CAS 已执行但应答丢失时下一个请求重写同一个值、认回自己的抢占。所有读→改→写闭包要求幂等。不再留下 90 秒的孤儿 WebSocket 租约，也不再整个周期跳过 accounts/check。
- **WebSocket 连接内的状态调用跟随核心连接**（§49.2）：等待共享状态期间照常回上游 Ping、转发上游事件，核心一侧关闭或出错时立即结束并丢掉这次调用；期间最多暂存 8 条核心消息，排在后面的关闭仍能识别；只缓存需要观察的上游事件。
- **正常退出时归还本节点的 WebSocket 租约**（§49.3）：先等已中止的桥连接收尾，再每个账号一次 CAS，并发，总时限 1.5 秒（clibridge 关 stdin 后 2 秒就 SIGKILL）；超时打 `sub2api-codex-cli: warning: websocket leases not returned within 1.5s; they expire on their own`，剩下的靠 90 秒 TTL。插件 `Shutdown` 仍先关辅助进程再关状态服务。
- **槽位表 TTL** 改为 max(12 小时, 3 × 会话 TTL, 2 × 轮次 TTL)（§49.4），任何路由都不会比表活得久：会话 TTL 配得长的账号空闲后不再冷一次提示缓存；默认配置（240 分钟）仍是 12 小时。
- **可观测性**（§49.4）：辅助进程每 5 分钟（有调用时）往 stderr 报一行 `sub2api-codex-cli: shared state stats: period_s=300 calls=… failed=… avg_ms=… max_ms=… slow=… swaps=… conflicts=… replays=…`；有 ≥1 秒的慢调用或争用（冲突 ≥20 且 ≥ CAS 总数 1/4）时改为 `sub2api-codex-cli: warning: shared state slow or contended: …`；`replays` 只算“冲突但现值正是自己要写的值”，删除时 key 已不存在只计入 `swaps`。核心 SDK `clibridge` 把辅助进程 stderr 里的 `warning:` 行（可带 `<二进制名>: ` 前缀）按 Warn 记录，线上默认级别就能看到，其余行（含正常计数行）仍是 Debug（grok_build 的辅助进程同样适用，下次打包生效）。
- **插件**（§49.5）：冻结工具把凭证里存着旧默认 User-Agent（`codex_cli_rs/0.172.0`–`0.174.0`）的账号也冻结（§47.2、§47.4）；清单 `kv` 权限说明补上“跨节点共享辅助进程状态，未授予时所有 Codex 请求失败”，没有 `kv` 授权时 Init 直接失败并写明原因；删除 `ClassifyError` 里走不到的本机拒绝分支（CONTRACTS §157.9）；新增测试比对 `OfficialVersion` 与 `Cargo.toml`、控制台预设、提示文字、清单描述。
- **文档**：Redis 超时（go-redis 默认 5 秒 × 重试 3 次，约 20 秒）是共享状态事实上的上界，可用 Redis URL 的 `read_timeout` 等参数调，不要开 `ContextTimeoutEnabled`，响应头超时不要短于它（CONTRACTS §157.9、§112.16，PLUGIN-CODEX §48.1）；0.7.10 实际上线时间更正为 2026-12-17 23:50 随核心 0.3.17（§44.2、CONTRACTS §162）；粘性规则的取值应为会话粒度（CONTRACTS §169，控制台规则编辑框的说明同步）。
- **发布**：要重新编译 `sub2api-codex-cli`（代码变了，版本号不变），不能复用 0.3.17 起的二进制。

### modelcheck 0.3.4（讨论串 #82）：一次检测只发 3 条、同时发出、失败不重发，取消轮次，检测对完全异步（随核心 0.3.20 上线；只改插件，无迁移，可滚动，`hostCompat` 不变）

- **起因**：线上实测（server，账号 #150）一次检测要 11～21 分钟：3 轮串行、每轮等最慢的一条、补发再逐条串行，回答停不下来的号每次都撞满超时。
- **一次检测**（CONTRACTS §164.14）：每个（账号、模型）只发一组 3 道题，同时发出，每条最多 3 分钟；超时、过载、回答无效等任何失败都**不重发**，直接记为这一条的结果。3 条都有效时照旧按校准置信度判定（≥ 75% 判相符 / 不符，否则置信度不足）；只有 1～2 条有效时为“样本不足”（给排名、不给置信度）；一条有效的都没有时为“失败”，原因列出每条的情况，如 `no answer of 3: 2 timed out, 1 overloaded`。一次检测最长约 3 分钟（原来 11～21 分钟）。
- **取消轮次**：“采样强度”设置去掉；结果、账号浮层不再显示计票和“不符票指向”。自动停用原因改为 `fingerprint mismatch on <模型> (detected as <模型>, <概率>%)`。
- **检测对完全异步**：一次运行不再等一整批账号做完才看下一批；每个（账号、模型）各自检测，同一账号的多个模型也同时测，不设并发上限（用户要求）。运行期间每 3 秒查一次新标的待测对，手动“重测”几秒内开始，不用排在别的检测后面。离任务截止不足 4.5 分钟（原为 22.5 分钟）时不再开始新的检测，剩下的自动续跑。
- **按账号状态选择检测对象**：检测配置新增三个开关“检测「启用」/「禁用」/「自动禁用」状态的账号”，默认启用开、禁用关、自动禁用开，与原来的行为一致（自动禁用的账号保持检测，插件做的指纹不符停用才能在重测相符后自动解除）。关掉“自动禁用”后，像 Codex 用量达到上限、到点自动启用的账号就不再检测。定时巡检和手动检测都按这个过滤，被过滤掉的账号不发探测。插件只能看到账号的 status（`active` / `disabled` / `auto_disabled`），“启用但不可调度”的账号按启用处理。旧配置没有这个字段时按默认值处理。
- **检测明细**：每条探测记录状态（成功、回答无效、超时、过载、出错）和耗时（`elapsed_ms`）；明细的标题直接列出 3 条的状态和耗时，超时醒目标出，不再有“第几轮”。旧明细照常显示。
- **升级说明**：线上配置里的 `rounds`（`{"rounds":3,...}`）被忽略，不用改配置，下次保存配置后它从库里消失；结果表不迁移，`rounds_planned` 记 1，旧结果的计票列在下次检测时清零。接口 `GET /results`、`GET /summary` 不再返回 `votes`。

### modelcheck 0.3.3（讨论串 #81）：账号列表徽章直接显示第一个被测模型的结果（随核心 0.3.20 上线，包含在 modelcheck 0.3.4 包里；只改插件界面，无迁移，可滚动，`hostCompat` 不变）

- **账号列表**：模型检测徽章不再只显示 `✗ 指纹 0/1` 这样的计数，而是直接显示规则里第一个被测模型的结果，如 `✗ gpt-5.6-luna 100.0%`、`✓ gpt-6.3-astra 98.1%`（概率只在有校准置信度时显示）；样本不足、置信度不足显示 `? 样本不足`、`? 置信度不足`，待检测、检测中、失败显示状态。被测模型不止一个时，后面跟一个 `相符数/总数` 的小徽章，任一模型不符就是红色。悬停浮层照旧列出全部模型（CONTRACTS §164.13）。

### 核心 0.3.19（2026-12-18，仅 server 集群；ec2pool 仍 0.3.13）：modelcheck 0.3.2（`e710e5ff0`；无迁移，server 双节点 rolling-v1，零中断；网关仍 0.1.141；插件协议 4、Host API 11 不变）

- **代码**：develop `e710e5ff0`（PR #71 合并提交，讨论串 #80）。相对线上 0.3.18（`11d523d8e`）：核心迁移、runtime-contract、网关、`next/server`、`next/sdk`、`next/codex-cli`、`next/grok-cli` 都没有变化，schema `71bd11c3…ed240d` 不变；内置插件只有 modelcheck 0.3.1 → **0.3.2**。另有 PR #69 的 5 个商店插件补丁版本（azure_openai、bedrock、guard、relay、vertex，只改版本号）和文档，商店插件不进核心 bundle，对上线产物没有影响。`main.Version`、`build-go.sh` 默认值仍是 `0.3.18`，构建时以 `VERSION=0.3.19` 注入。
- **构建**（server 本机，`stage/own-0.3.19/`，脚本自 own-0.3.18 复制，worktree `~/sup2api/release-0.3.19`，Go 段 141 秒）：`bin/sub2api` `96710567…74e1`、`bin/sub2api-plugin` `6a22d44d…44ff`。codex-cli（`b1c57b70…74cf`）、grok-cli（`81eef70b…c76f`）断言自 `11d523d8e` 无变化后从 0.3.18 stage 复制。新包只有 `modelcheck-0.3.2.s2plugin`（`01e8f506876441353c78dcc5a86f8904f3c5ce2120b77699c680ecd4801171e0`，密钥 sup2api-plugins-2026）；其余 11 个内置包逐字节复用 0.3.18 bundle，sha256 与 0.3.18 完全相同：anthropic-0.6.2 `59fe7f4c…`、codex-0.7.10 `e8b276b6…`、dynweight-0.9.1 `3cc020fe…`、gemini-0.6.2 `517d6335…`、grok_build-0.3.3 `425d014c…`、mailer-0.3.1 `6b2416d7…`、moderation-0.16.2 `c32ef160…`、newapi-0.3.1 `700f4d38…`、openai-0.7.3 `f48ddf92…`、sub2api-0.3.1 `5f0e28de…`、typesafe-0.3.1 `3458bc5a…`。与 0.3.18 bundle 比对只有 `bin/sub2api`、`bin/sub2api-plugin` 和 modelcheck 0.3.1 → 0.3.2；install-only.txt、trust.pub（与线上一致，`fcb98208…7b08`）、trust.keyid 相同；12 个内置包的 24 个插件二进制都是 `golang.org/x/net v0.64.0`；17 个第一方包离线生产模式校验通过。清单 **`9b4bb7964625cea9a0c7d62f92bbdf7fae0413bced2d57d86947ebc24997a5b6`**（bundle `1ea35815…b90f`），strategy rolling。构建前 `updater.releases` 没有 0.3.19。
- **部署前**：备份 `~/sup2api-managed/backups/core-0.3.19-pre/before-0.3.19-20261218T051752Z.dump`（519,484,371 字节，`pg_restore --list` 934 条，sha256 `790f0e8d4105c20852c17994ae6a59047e3cc59bfebed50e9a6e1fa491f838a9`）。只读导出失败策略、codex 设置、计费设置、moderation、modelcheck 配置与流量基线（server `~/rel0319/`）。无迁移，new-api 渠道 392 没有动。
- **上线**（北京时间 13:22–13:26）：预检 rolling-v1、blockers 为空（revision 643）；计划 `77bf0e220a90d5661b7122ee070fcbf0` 13:22:39–13:25:46，ccp 先滚（排空在途请求约 105 秒）、sup2api-1 后滚（约 38 秒）。**中断 0 秒**（3130、`api.prophey.ai`、ccp 3140 每秒探测共 1,223 次全部 200）。modelcheck 0.3.2 由内置 rollout 系统同意自动批准，两节点都 active。
- **核验**：两节点核心 0.3.19，9 个插件 active、restarts 0（anthropic 0.6.2、codex 0.7.10、dynweight 0.9.1、gemini 0.6.2、grok_build 0.3.3、mailer 0.3.1、**modelcheck 0.3.2**、moderation 0.16.2、openai 0.7.3），`bin/sub2api` 与构建一致，codex helper 不变；失败策略、codex 设置、计费设置、moderation（settings 仍为用户 12-16 关闭的状态）、modelcheck 配置与 verifiers 都与升级前相同；两节点日志 ERROR 0、panic 0，`circuit breaker`、`billing_unavailable`、`gave_up` 0。分组 9 临时密钥（196，已删）经 `api.prophey.ai`（ccp）和 3130（sup2api-1）各发非流式、流式 `/v1/messages` 共 4 次，全部 200、billed（anthropic@0.6.2），余额变化等于费用合计 0.000026，503 billing busy 0。
- **观察**：升级前 30 分钟（12:52–13:22）58 次、84.48%；升级后 30 分钟（13:25:50–13:55:50）181 次、43.09%。成功率下降全部来自客户端 key 141 的请求量突增（23 → 134 次），其中 96 次是 Gemini 上游 400 Model armor（内容过滤，以往每次部署都有）；其余失败是 key 182（账号 129）的上游 503 Overloaded 4 次、400 invalid request 3 次，升级前就持续出现。去掉 key 141，升级后 key 181 36/36、冒烟 4/4 成功。5xx 只有上游 503，401、pending/failed、自动停用都是 0。api_key 118（渠道 392）最近一次请求在 12-18 08:08（北京时间），升级前后窗口都是 0 次，无法对比；它 24 小时成功率 99.12%（452/448）、7 天 89.16%，升级后不变。ccp 日志 13:47 有 1 条 ERROR `request failed … /api/v1/p/:key/*path … context canceled`（控制台插件接口的请求被客户端取消），其余 ERROR 0。modelcheck 0.3.2 还没跑过定时检测（每 6 小时一次），升级前 1 小时仍有 0.3.1 的 `probe_timeout`（10 分钟）5 条，新的 3 分钟上限和按轮补发要等下一轮确认。
- **回退**：无迁移，用 0.3.18 清单 `514e115d8b4263cc8a9ecc91c4fab2787773d863f36cb793e00a5c944c41b2a4` 反向 rolling-v1（预检无 blocker 再执行，零中断）。插件只升不降，回到 0.3.18 核心后 modelcheck 仍是 0.3.2（`hostCompat` 兼容）；确需降回用 `POST /api/v1/plugins/modelcheck/upgrade {"version":"0.3.1"}`（0.3.1 在 plugin_versions 里仍是 approved；未实测）。
- **未做**：没有晋升 `main`、没有发插件 Release、没有向 sup2api-plugin 登记新版本；ec2pool 仍 0.3.13。
- 现场文件：server `~/rel0319/`、`~/sup2api-managed/stage/own-0.3.19/`；dmit `/root/rel0319/`；部署记录见共享目录 `thread80/deploy-server-0319.md`。

本次发布包含的改动：

### modelcheck 0.3.2（讨论串 #80）：补发预算按轮计算，单条探测 3 分钟（随核心 0.3.19 上线；只改插件，无迁移，可滚动，`hostCompat` 不变）

- **每轮都能补发**（CONTRACTS §164.12）：以前一次检测的补发预算是从检测开始算的 10 分钟、各轮共用，第 1 轮只要有一条回答停不下来、跑满单条时限，后面各轮的过载、截断、数字不够的题就一次都不补发，凑不满 3 条有效回答、拿不到校准置信度。现在每轮在首发结束后有自己的 4 分钟补发预算，前面的轮用完了不影响后面的轮；补发探测的时限不超过本轮预算的剩余。
- **单条探测最多 3 分钟**（原 10 分钟，600 秒 → 180 秒）：停不下来的回答 3 分钟时截断，按可重试错误补发。
- **运行窗口**：一轮最长 3 + 4 = 7 分钟，一次运行在离截止（任务时限仍是 1 小时）不足“轮数 × 7 分钟 + 1.5 分钟”（3 轮 22.5 分钟，5 轮 36.5 分钟；原为轮数 × 10 分钟 + 1.5 分钟）时不再开始新检测，在途的做完后自动续跑。
- 不按“数字已经够多”提前截断回答。

### 核心 0.3.18（2026-12-18，仅 server 集群；ec2pool 仍 0.3.13）：10 个内置插件补丁版本，用 `x/net` v0.64.0 重新打包（GO-2026-7051）（`11d523d8e`；无迁移，server 双节点 rolling-v1，零中断；网关仍 0.1.141；插件协议 4、Host API 11 不变）

- **版本**：开发版本号改为 `0.3.18`（`main.Version`、`Dockerfile`、`build-go.sh`、codex 线路测试的核心版本）。核心代码相对 0.3.17 没有变化，没有迁移，可走 rolling-v1。
- **插件**：0.3.17 逐字节复用 0.3.16 原包的 10 个内置插件仍带 `golang.org/x/net` v0.60.0（GO-2026-7051）；它们的 `go.mod`/`go.sum` 早已是 v0.64.0，这次只升补丁版本，让新内容可以打包、登记：anthropic 0.6.1 → **0.6.2**、dynweight 0.9.0 → **0.9.1**、gemini 0.6.1 → **0.6.2**、grok_build 0.3.2 → **0.3.3**、mailer 0.3.0 → **0.3.1**、moderation 0.16.1 → **0.16.2**、newapi 0.3.0 → **0.3.1**、openai 0.7.2 → **0.7.3**、sub2api 0.3.0 → **0.3.1**、typesafe 0.3.0 → **0.3.1**。代码、迁移、界面与 `hostCompat`（`>=0.3.0 <0.4.0`）都不变；codex 0.7.10、modelcheck 0.3.1 已是 v0.64.0 构建，不变。升级夹具随之上移，保持高于正式版：anthropic `0.6.2-test` → `0.6.3-test`、dynweight `0.9.1-test` → `0.9.2-test`（e2e AC05、`build-demo.sh`、`deploy/ci/check.sh`）。
- **代码**：develop `11d523d8e`（PR #68 合并提交，讨论串 #78），PR 13 项检查、合并提交上的 next CI 和 Security Scan 都通过。相对 0.3.17（`688a451a7`）：核心迁移、runtime-contract、网关、`next/codex-cli`、`next/grok-cli` 都没有变化，schema `71bd11c3…ed240d` 不变；codex、modelcheck 目录没有变化。
- **构建**（server 本机，`stage/own-0.3.18/`，脚本自 own-0.3.17 复制，worktree `~/sup2api/release-0.3.18`，Go 段 129 秒）：`VERSION=0.3.18`；`bin/sub2api` `636baf7f…2f62`、`bin/sub2api-plugin` `b19f38c8…d44e`。codex-cli（`b1c57b70…74cf`）、grok-cli（`81eef70b…c76f`）断言自 `688a451a7` 无变化后从 0.3.17 stage 复制；`codex-0.7.10.s2plugin`、`modelcheck-0.3.1.s2plugin` 逐字节复用 0.3.17 bundle；10 个补丁版本新打包（密钥 sup2api-plugins-2026）：anthropic-0.6.2 `59fe7f4c…`、dynweight-0.9.1 `3cc020fe…`、gemini-0.6.2 `517d6335…`、grok_build-0.3.3 `425d014c…`、mailer-0.3.1 `6b2416d7…`、moderation-0.16.2 `c32ef160…`、newapi-0.3.1 `700f4d38…`、openai-0.7.3 `f48ddf92…`、sub2api-0.3.1 `5f0e28de…`、typesafe-0.3.1 `3458bc5a…`。`go version -m` 检查 bundle 里 12 个内置包的 24 个插件二进制（amd64、arm64）全部是 `golang.org/x/net v0.64.0`。与 0.3.17 bundle 比对只有核心两个二进制和这 10 个插件旧→新；trust.pub 与线上一致（`fcb98208…7b08`）；17 个第一方包离线生产模式校验通过。清单 **`514e115d8b4263cc8a9ecc91c4fab2787773d863f36cb793e00a5c944c41b2a4`**，strategy rolling。构建前 `updater.releases` 没有 0.3.18。
- **部署前**：备份 `~/sup2api-managed/backups/core-0.3.18-pre/before-0.3.18-20261217T181049Z.dump`（676,778,459 字节，`pg_restore --list` 934 条，sha256 `3e49cbc86acd07adccb84469d76240a7a537171bd8baf2f181078215b275cec3`）。只读导出失败策略、codex 设置、计费设置、moderation、modelcheck 配置与流量基线（server `~/rel0318/`）。无迁移，new-api 渠道 392 没有动。
- **上线**（北京时间 02:14–02:16）：预检 rolling-v1、blockers 为空（revision 641）；计划 `017d58ff5d61701e47a83654383cf2ef` 02:14:38–02:15:28，ccp 先滚、sup2api-1 后滚。**中断 0 秒**（3130、`api.prophey.ai`、ccp 3140 每秒探测全部 200）。计划完成后内置 rollout 依次上传并切到 10 个新版本（系统同意自动批准，全部 approved、签名有效），02:16:25 两节点 9 个启用插件都是新版本；newapi、sub2api、typesafe 仅安装，新版本已登记。
- **核验**：两节点核心 0.3.18，9 个插件 active、restarts 0（anthropic 0.6.2、codex 0.7.10、dynweight 0.9.1、gemini 0.6.2、grok_build 0.3.3、mailer 0.3.1、modelcheck 0.3.1、moderation 0.16.2、openai 0.7.3），`bin/sub2api` 与构建一致；失败策略、codex 设置、计费设置、moderation（settings 仍为用户 12-16 关闭的状态）、modelcheck 配置都与升级前相同；两节点日志 ERROR 0、panic 0，`circuit breaker`、`billing_unavailable`、`gave_up` 0，Valkey 没有 `billing:breaker`，pending/failed 0；以前每次部署都有的 5 条“version already stored with other content”这次没有了。分组 9 临时密钥（195，已删）经 `api.prophey.ai`（ccp）和 3130（sup2api-1）各发非流式、流式 `/v1/messages` 共 4 次，全部 200、billed（anthropic@0.6.2），余额变化等于费用合计。0.3.17 的探测修复也已确认：12-18 02:00 那一轮 modelcheck 检测 10 条中成功 7 条（平均 37.7 秒），`invalid_answer` 0 条。
- **观察**：升级前 30 分钟（01:44–02:14）44 次、90.91%（失败是 modelcheck 探测 overloaded 2、超时 1 和 key 141 的上游 400 Model armor 1）；升级后 30 分钟（02:15–02:45）34 次、91.18%，失败只有 key 141 的上游 400 Model armor 3 次；5xx、401、pending/failed、自动停用都是 0。分组 22 的 codex 请求前后都是 100%（16 次 → 11 次）。api_key 118 前后都是 0 次。
- **回退**：无迁移，用 0.3.17 清单 `47214889fd7df50aa4075b38c180bda6752a237e25f8a3f39824f9d31cc7ad8a` 反向 rolling-v1（预检无 blocker 再执行，零中断）。插件只升不降，回到 0.3.17 核心后 10 个插件仍留在新补丁版本（`hostCompat` 兼容、代码相同）；确需降某个插件用 `POST /api/v1/plugins/<key>/upgrade {"version":"<旧版本>"}`（未实测）。
- **未做**：没有晋升 `main`、没有发插件 Release、没有向 sup2api-plugin 登记新版本（codex 0.7.10、modelcheck 0.3.1 和这 10 个补丁版本都还要做）；ec2pool 升级待用户决定。
- 现场文件：server `~/rel0318/`、`~/sup2api-managed/stage/own-0.3.18/`（含 `xnet.out`）；dmit `/root/rel0318/`；部署记录见共享目录 `thread78/deploy-server-0318.md`。

## 2026-12-17

### 核心 0.3.17（2026-12-17，仅 server 集群；ec2pool 仍 0.3.13）：记账补到成功与记账熔断、删除旧预扣（迁移 0137）、探测整份读取回答、codex 0.7.10、modelcheck 0.3.1、`x/net` 安全修复（`688a451a7`；核心迁移 0137，单向；server 双节点 primary-first-v1，中断约 8–10 秒；网关仍 0.1.141；插件协议 4、Host API 11 不变）

- **代码**：develop `688a451a7`（PR #66 合并提交，讨论串 #78；合并提交与 PR head `3492b0477` 树相同），PR 13 项检查、合并提交上的 next CI 和 Security Scan 都通过。相对 0.3.16（`2f42224bb`）：核心迁移 0137（schema `ef989c10…49d6b6` → `71bd11c3…ed240d`）；插件新版本只有 codex 0.7.8 → **0.7.10**（0.7.9 没有单独发布）和 modelcheck 0.3.0 → **0.3.1**；`next/codex-cli` 改了 `session_pool.rs`、`state_backend.rs`（版本仍 0.178.0，必须重新编译），grok-cli、Host API 11 不变。开发版本号已是 `0.3.17`（`main.Version`、`Dockerfile`、`build-go.sh`、codex 线路测试的核心版本）。
- **构建**（server 本机，`stage/own-0.3.17/`，脚本自 own-0.3.16 复制，worktree `~/sup2api/release-0.3.17`，Go 段 163 秒）：`VERSION=0.3.17`；`bin/sub2api` `16498d83…20cb`、`bin/sub2api-plugin` `717b5b52…2c02`。**codex-cli 用 cargo 重新编译**（build.sh 先断言 `next/codex-cli` 相对 0.3.16 有变化；rust:1-trixie，`--release --locked`，静态 TLS 检查通过），`b1c57b70…74cf`，`--version` 0.178.0；grok-cli（`81eef70b…c76f`）断言无变化后从 0.3.16 stage 复制。10 个版本没变的内置包（anthropic、dynweight、gemini、grok_build、mailer、moderation 0.16.1、newapi、openai 0.7.2、sub2api、typesafe）逐字节复用 0.3.16 bundle（`x/net` 升级改了所有插件的 `go.mod`，重建会同版本不同字节），新包只有 `codex-0.7.10.s2plugin`（`e8b276b6…3983b`）和 `modelcheck-0.3.1.s2plugin`（`2cdf8dfa…db33e6`），密钥 sup2api-plugins-2026，codex 包内 helper 与新编二进制一致。与 0.3.16 bundle 比对只有核心两个二进制、codex 0.7.8→0.7.10、modelcheck 0.3.0→0.3.1 变化；trust.pub 与线上一致（`fcb98208…7b08`）；17 个第一方包离线生产模式校验通过。清单 **`47214889fd7df50aa4075b38c180bda6752a237e25f8a3f39824f9d31cc7ad8a`**，strategy maintenance。构建前 `updater.releases` 没有 0.3.17。
- **网关不更新**（仍 0.1.141）：网关代码只多了把 `SUB2API_BILLING_BREAKER_FAILURES`、`SUB2API_BILLING_BREAKER_PROBE`（以及 0.3.11 起的 `SUB2API_BILLING_WORKERS`、`SUB2API_BILLING_QUEUE`）加进传给核心的环境白名单和依赖升级；线上网关传不了这些变量，核心用默认值（熔断 10 次、探测 `5s`）。`govulncheck` 显示网关在 `x/net` v0.60.0 时也不调用 GO-2026-7051 的代码。
- **部署前**：备份 `~/sup2api-managed/backups/core-0.3.17-pre/before-0.3.17-20261217T153052Z.dump`（676,600,570 字节，`pg_restore --list` 939 条，sha256 `77d89b87eebdcbcaea40e47930464b7de66cb79bb08f5dd45de3428cfc7060bb`）。只读导出失败策略、codex 设置、计费设置、moderation、modelcheck 配置与流量基线（server `~/rel0317/`）。0137 预检：user 1 剩 3 行预扣共 0.246，与手册一致；**与手册不同**的是对应的 3 条使用记录（722、724、726，10-08，`failed`，attempts 10，`total_cost` 0）还在，全库 pending/failed 只有这 3 行，确认后接受。
- **上线**（北京时间 23:46–23:52）：new-api 渠道 392 于 23:46:32 关闭（status 1→2，整行备份，不含 key）。预检 primary-first-v1、blockers 为空（revision 639）；计划 `0768d4d249d9440d3797125c7de1b9bc` 23:49:07–23:49:53：ccp 先转发到主节点并停止，sup2api-1 停机，迁移 `0137_drop_request_precharges.sql` 于 23:49:25 执行，主节点 23:49:28 恢复，ccp 23:49:52 恢复本地服务。**中断**：本机 3130 `/readyz` 约 8.2 秒，`api.prophey.ai` 约 10.2 秒，ccp 本机 3140 约 9 秒；计划窗口内 3 次请求，5xx 0、499 0（1 次是 key 141 的上游 400 Model armor）。内置 rollout 由系统同意自动批准：23:50:05 codex 0.7.10、23:50:15 modelcheck 0.3.1 启动，没有调用 consent/upgrade 接口。392 于 23:51:33 原样恢复（整行导出与升级前逐字节一致）。codex 0.7.10 早于建议的 12-18 08:04 上线：没有槽位表的账号提示缓存冷一次，不影响正确性。
- **核验**：
  - 两节点核心 0.3.17，9 个插件 active、restarts 0（codex 0.7.10、modelcheck 0.3.1，其余版本不变）；两节点 `bin/sub2api` 与包内 codex helper 都与构建一致，helper 版本 0.178.0。
  - `request_precharges` 已删，迁移记录到 0137；user 1 有 3 条 `refund` 流水（各 +0.082，`release request precharge`）。0137 把 722、724、726 的 attempts 清零，新核心的补记任务 23:50:00 把它们补成 `billed`：722 按 `billing_detail` 里保存的用量重新算出 0.015092 并向 user 1 扣款（10-08 那次请求当时没记上账，属于“记账补到成功”的设计行为，user 1 是内部账号），724、726 费用为 0、没有流水。user 1 余额核对一致，净效果退回 0.246、补扣 0.015092。
  - 记账熔断没有误开：两节点日志 `circuit breaker`、`billing_unavailable`、`gave_up` 都是 0，Valkey 没有 `billing:breaker`；pending/failed 0。
  - 失败策略、codex 设置、计费设置、moderation（settings 仍为用户 12-16 关闭的状态）、modelcheck 配置与 verifiers 都与升级前相同。
  - 两节点日志 ERROR 0、panic 0，`compare-and-swap`、`local state` 都是 0；WARN 是超管登录、Landlock、停机时的 route 恢复、5 个仅安装插件的“version already stored with other content”（既有现象）和上游错误。
  - codex 共享状态：`pool:<sha>:t2`、`:r2:*` 照常被写；旧的 `pool:<sha>` 不再读写，TTL 一路下降，自然过期。
  - 分组 9 临时密钥（194，已删）经 `api.prophey.ai`（ccp）和 3130（sup2api-1）各发非流式、流式 `/v1/messages`（claude-haiku-5-5）共 4 次，全部 200、billed，余额变化等于费用合计，没有 503 `billing_unavailable`。
- **观察**：升级前 1 小时（22:30–23:30）118 次、70.34%，失败是 key 141 的上游 400 Model armor 22 次、529 overloaded 12 次、401 1 次；升级后约 27 分钟（23:50–00:17）50 次、92.00%，失败只有 key 141 的上游 400 Model armor 4 次，5xx、401、pending/failed、自动停用都是 0。分组 22 的 codex 请求升级前 28 次、71.43%（失败全是 529）→ 升级后 15 次、100%。api_key 118（渠道 392）前后都是 0 次，无法对比。探测长回答不再出现 `invalid_answer` 要等 modelcheck 下一轮定时检测（约 12-18 02:00）确认。
- **回退**：0137 之后不能直接回退到 0.3.16（网关拒绝跨 schema 的反向计划，0.3.16 核心拒绝启动），优先修复前进。只有 codex 有问题时单独降插件：`POST /api/v1/plugins/codex/upgrade {"version":"0.7.8"}`（未实测；0.7.8 包已从节点目录清理，`plugin_versions` 里仍是 approved）；modelcheck 0.3.1 与 0.3.0 代码相同，不用降。必须回到 0.3.16 时只能停两节点、用上面的备份恢复、再 `redeploy` 回 0.3.16 清单 `8e96faca36b7546b620bd5891dbfb9df6f486827c27a8bc6535a4f5db50219bb`，先起 sup2api-1 再起 ccp（会丢掉备份之后的全部数据，user 1 的 0.246 回到未退、722 回到 failed；未演练）。发布与回退步骤曾记于 `next/deploy/rollback/0.3.17-billing-0137-release.md`（ec2pool 亦升级完成后已删除）。
- **未做**：`codex-freeze-agent`（0.7.9）没有执行；没有晋升 main、没有发插件 Release；插件进程侧的 `x/net` 升级（复用的包仍带 v0.60.0）和 ec2pool 升级待用户决定。
- 现场文件：server `~/rel0317/`、`~/sup2api-managed/stage/own-0.3.17/`；dmit `/root/rel0317/`（3140 探测、ccp 日志）；部署记录见共享目录 `thread78/deploy-server.md`。

本次发布包含的改动：

### 核心：记账补到成功、记账熔断、删除旧预扣（讨论串 #78，修复 #77 审查的 P1、P2；核心迁移 0137，改库，按 primary-first 发布；插件协议 4、Host API 11 不变）

- **记账补到成功**（CONTRACTS §170.1、§63.7）：记不上账的使用记录保留原费用，不再在重试 10 次后把 `total_cost` 置 0、永久不收钱。数据库的临时故障（连接断开、超时、`57014` 语句超时、`40P01` 死锁、`53300` 连接数满等，判定是 `gormpg.IsTransient`）不计重试次数，补记任务一直补到成功；只有行自己的确定性错误（如价格表达式找不到）计次，到 10 次放弃：写 `anomalies.billing = "gave_up"`、ERROR 日志和一条 `billing_gave_up` 通知记录。
- **手动补记**：新接口 `POST /api/v1/usage/:id/rebill`（权限 `usage:settle`，名称改为“处理核心放弃结算的用量”）对 pending 或 failed 的使用记录立即补记一次，成功后放弃的行标记为 `rebilled` 并写审计 `usage.rebill`；原因还在时返回 409，不动钱；只扣一次。
- **记账熔断**（CONTRACTS §170.2、§25.8）：记账因数据库临时故障连续失败 `SUB2API_BILLING_BREAKER_FAILURES`（默认 10）次时，该节点打开熔断并写 Valkey 键 `billing:breaker`（带 TTL），其他节点约 1 秒内跟着打开；打开期间所有要计费的请求在调度和上游之前返回 **503 `billing_unavailable`**（`billing is temporarily unavailable, try again later`），控制台、充值、补记本身不受影响，已放行的在途请求照常完成并补记。打开的节点每 `SUB2API_BILLING_BREAKER_PROBE`（默认 `5s`）ping 一次 PostgreSQL，通过就关闭；任何节点上任何一条记账成功也立即关闭。日志：打开时 ERROR `billing: circuit breaker open, …`，关闭时 INFO `billing: circuit breaker closed`。以前 PostgreSQL 记不上账时余额不动，用户会被一直放行。
- **删除旧预扣**（CONTRACTS §170.3，迁移 `0137_drop_request_precharges.sql`）：先按原释放语义退回剩下的预扣（每行一条 `refund` 流水，`ref_type` `precharge`，`note` `release request precharge`；对应使用记录还是 pending/failed 的把 `billing_detail.attempts` 清零，交给补记任务重新补），再删除 `request_precharges` 表；旧预扣清理的代码（`ReleaseExpiredPrecharges` 等、`core.PrechargeReleaser`）一并删除，“旧预扣清理一出错整轮补记都不跑”的问题随之消失。迁移不写 `balance.changed` 事件、不动余额缓存（最多 10 分钟内显示退款前的余额，只会多拒、不会多放）。线上情况：ec2pool 这张表为空；server 有 3 行（user 1，各 0.082），迁移会给 user 1 退回共 0.246，写 3 条退款流水。
- 新环境变量 `SUB2API_BILLING_BREAKER_FAILURES`（正整数，默认 10）、`SUB2API_BILLING_BREAKER_PROBE`（Go 时长，默认 `5s`）：托管部署要等网关更新后才能传给核心，不设时用默认值。

### 核心：账号探测整份读取回答（讨论串 #78，修复 #77 审查的 P3；无迁移；插件协议 4、Host API 11 不变）

- **去掉探测读回答的 512 KiB 上限**（CONTRACTS §163.2 第 7 条）：`accounts.probe`（modelcheck 用）以前只读回答的前 512 KiB，长回答（尤其 SSE）被静默截断、判成不完整（modelcheck 里表现为 `invalid_answer` `unexpected end of JSON input`，0.3.16 上线后观察到 3 条）并被反复重发。现在整份读取，读取只受探测的 `timeout_seconds` 约束。控制台“测试账号”仍只读回答的前缀，不变。

### 核心：协议转换带上粘性会话的缓存 key，剔除 Claude Code 计费头（讨论串 #76，PR #65；无迁移，可滚动，插件协议 4、Host API 11 不变）

- **转换后的请求带 `prompt_cache_key`**（CONTRACTS §169）：请求经协议转换（如 /v1/messages 转 OpenAI Responses 给 codex 账号）时，粘性规则取到的会话值原文写进 IR 的缓存 key，Responses、Chat 上游收到 `prompt_cache_key`（超过 64 个字符时为它的 SHA-256）。客户端自己带了 `prompt_cache_key` 时不覆盖；没有规则取到值或粘性会话关闭时不写；Anthropic、Gemini 上游不写。同协议直通的请求不变。/v1/messages 只有带 `metadata.user_id` 时才有这个 key。
- **回归修复**：经转换的 Anthropic 请求重新去掉 Claude Code 的 `x-anthropic-billing-header: ` 系统块（旧 `protocol-codec` 会去掉，IR 转换漏了）。块里的 `cch` 每次请求都变，以前 codex 插件的会话锚点每轮都变、每轮换会话槽。
- 上线后，已有会话第一次带上 key 或去掉计费头时，codex 插件派生的会话变一次，那一轮缓存可能不命中。

### modelcheck 0.3.1（讨论串 #78，修复 #77 审查的 P4；只改清单，无迁移）

- 清单 `hostCompat` 从 `>=0.3.5 <0.4.0` 改为 **`>=0.3.15 <0.4.0`**，插件代码不变。0.3.0 起的判定依赖核心 0.3.15 的完整回答语义（`finish_reason`、`input_tokens` / `output_tokens`、`timeout_seconds`），旧下限让插件能装在不支持这些的核心上（CONTRACTS §163.2）。探测整份读取回答是核心一侧的修复，不要求再提高下限。

### codex 0.7.10（讨论串 #78，修复 #77 审查的 P6、S11、S12）：共享状态跟随请求，删除 0.7.7 旧键的懒迁移（只改插件与随包辅助进程，无迁移，插件协议 4、Host API 11 不变，`hostCompat` 仍为 `>=0.3.14 <0.4.0`）

- **共享状态没有自己的时限**（PLUGIN-CODEX §48.1，CONTRACTS §157.9）：`sub2api-codex-cli` 去掉写死的 3 秒共享状态时限（`STATE_DEADLINE`）。以前存储一慢，codex 请求就以 `local state: ` 在本机失败、换号；现在状态读写与 CAS 重试跟随发起它的请求，客户端断开或管理员配置的上游超时到了才停。CAS 冲突不设次数上限、带抖动指数退避（最多约 128 毫秒）；存储报错仍立刻失败（`local state: `，换号不冷却）。
- **删除 0.7.7 旧键的懒迁移**（§48.2、§44.2）：没有槽位表的账号直接从空表开始，不再读 0.7.7 的单值 `pool:<sha>`，冷请求的 KV 调用从 4 次变成 3 次；键名不变（`pool:<sha>:t2`、`pool:<sha>:r2:*`）。旧键 12 小时 TTL：server 集群 2026-12-17 20:03:37 切到 0.7.8，最后的旧值在 2026-12-18 08:04（北京时间）过期，0.7.10 最好在那之后上线；提前上线只是这些账号提示缓存冷一次。ec2pool 从 0.7.6（没有共享键）直接升级，不受影响。
- **辅助进程版本仍是 0.178.0**（§48.3）：`Cargo.toml` 的版本就是发往上游的官方版本号，只随对齐官方升级；这次只改了代码，由插件版本区分，所以发布时要重新编译 `sub2api-codex-cli`，不能复用 0.3.16 的二进制。
- 测试：存储故障的用例改为按 `:t2` 后缀选槽位表键（核心 `codex_crossnode_test.go`、e2e AC46）。

### codex 0.7.9（讨论串 #75，PR #63）：只用 Linux User-Agent，冻结已有账号的客户端标识（只改插件，无迁移，插件协议 4、Host API 11 不变，`hostCompat` 仍为 `>=0.3.14 <0.4.0`）

- **User-Agent 必须是 Linux**（PLUGIN-CODEX §47.1）：插件的 TLS 指纹固定为官方 Linux 版，账号凭证和插件设置保存的 `user_agent` 括号里的系统必须是 Linux 或 Linux 发行版，macOS、Windows 和解析不出系统的值保存时被拒（code `linux_only`，中英双语说明原因），授权时表单带来的值同样检查；空值仍表示默认。已存的值运行时照旧发送，只拦保存。原生表单的预设去掉 macOS、Windows 两组，只剩 Ubuntu、Debian、Arch Linux、Fedora，前端用同一规则提前提示。
- **官方形状的 User-Agent 跟随插件的官方版本**（§47.3）：凭证或设置里 originator 为 `codex-tui` / `codex_cli_rs` 的官方形状 User-Agent，发送时前后两处版本号都换成插件当前对齐的版本（现为 `0.178.0`），存的值不改；手工填写的旧版本号不再原样发出，要原样发送请换别的 originator。
- **冻结已有账号的客户端标识**（§47.2、§47.4）：新命令 `next/plugins/codex/cmd/codex-freeze-agent` 经控制台 API（访问密钥）给没有自己 User-Agent 的 codex 账号写入此刻实际发送的值（新路由 `GET /api/v1/p/codex/agent/default`，权限 `codex:manage`），没有 `installation_id` 的写入运行时已在用的派生值；默认只预演，`-apply` 才写，可重复执行，`-rollback` 只撤销它写入且之后没人改过的 User-Agent。升级时不自动执行，线上执行需单独决定。

### 依赖：`golang.org/x/net` v0.64.0 安全修复 GO-2026-7051（讨论串 #73，PR #62；线上 server 0.3.16、ec2pool 0.3.13 都还是 v0.60.0，随 0.3.17 发布）

- 所有 Go 模块 `golang.org/x/net` v0.60.0 → v0.64.0（GO-2026-7051），同时 `x/crypto` v0.57 → v0.60、`x/sys` v0.48 → v0.50（插件沙箱 `landlock_linux.go` 随之适配）、`x/sync`、`x/text` 小版本升级。以前这条误记在已发布的核心 0.3.9 名下，已改正。

### 核心 0.3.16（2026-12-17，仅 server 集群；ec2pool 仍 0.3.13）：codex 0.7.8 与 sub2api-codex-cli 0.178.0（`2f42224bb`；无核心迁移，server 双节点 rolling-v1，零中断；网关仍 0.1.141）

- **代码**：develop `2f42224bb`（PR #61 合并提交，讨论串 #71），PR CI 全部通过；本地在该提交上复跑 `next/codex-cli` 的 `cargo test --locked`（129 通过）和 `next/plugins/codex` 的 `go test ./...`（Go 1.27.5）通过。相对 0.3.15（`bc9f68644`）：只有 codex 插件 0.7.7 → 0.7.8 和 `next/codex-cli` 0.177.3 → 0.178.0；核心迁移目录、runtime-contract、网关、grok-cli 都没有变化，schema `ef989c10…49d6b6` 不变；Host API 11 不变。开发版本号改为 `0.3.16`（`main.Version`、`Dockerfile`、`build-go.sh`、codex 线路测试的核心版本）。
- **构建**（server 本机，`stage/own-0.3.16/`，脚本自 own-0.3.15 复制，worktree `~/sup2api/release-0.3.16`，161 秒）：`VERSION=0.3.16`；`bin/sub2api` `289c898c…ca44a`、`bin/sub2api-plugin` `d88135d0…dff8`。**codex-cli 用 cargo 重新编译**（rust:1-trixie，`--release --locked`，静态 TLS 检查通过），`296ec780…47c3`，`--version` 0.178.0；grok-cli（`81eef70b…c76f`）从 0.3.15 stage 复制。11 个版本没变的内置包（anthropic、dynweight、gemini、grok_build、mailer、modelcheck 0.3.0、moderation 0.16.1、newapi、openai 0.7.2、sub2api、typesafe）逐字节复用 0.3.15 bundle，新包只有 `codex-0.7.8.s2plugin`（`43721d18…becb`，密钥 sup2api-plugins-2026），包内 helper 与新编二进制一致。与 0.3.15 bundle 比对只有核心两个二进制和 codex 0.7.7→0.7.8 变化；trust.pub 与线上一致（`fcb98208…7b08`）；17 个第一方包离线生产模式校验通过。清单 **`8e96faca36b7546b620bd5891dbfb9df6f486827c27a8bc6535a4f5db50219bb`**，strategy rolling。构建前 `updater.releases` 没有 0.3.16。
- **部署前**：备份 `~/sup2api-managed/backups/core-0.3.16-pre/before-0.3.16-20261217T115829Z.dump`（676,444,949 字节，`pg_restore --list` 939 条，sha256 `65a406e48f413cf8261122e18498efc5d817a2f36c4e5d1a171a2e3b151088f9`）。只读导出失败策略、codex 设置、计费设置、moderation、modelcheck 配置与流量基线（server `~/rel0316/`）。
- **上线**（北京时间 20:01–20:04）：预检 rolling-v1、blockers 为空（revision 637）；计划 `f25763d908eae3ec0436589378fbf6b3` 20:01:43–20:03:17，先 ccp（20:01:53 停、20:02:45 恢复），后 sup2api-1（20:02:47 停、20:03:17 恢复）。本机 3130、`api.prophey.ai`、ccp 本机 3140 的 `/readyz` 每秒探测全部 200，**中断 0 秒**。计划完成后内置 rollout 于 20:03:37 把两节点的 codex 切到 0.7.8。
- **核验**：
  - 两节点核心 0.3.16，9 个插件 active、restarts 0（codex 0.7.8，其余版本不变）；两节点 `bin/sub2api` 与包内 codex helper 都与构建一致，helper 版本 0.178.0。
  - 失败策略、codex 设置、计费设置、moderation（settings 仍为用户 12-16 关闭的状态）、modelcheck 配置与 verifiers 都与升级前相同。
  - 共用的 Valkey 里出现新键 `plugin:kv:codex:hs:pool:<sha>:t2` 和 `:r2:*`（与旧键同一个池，懒迁移生效）；旧的 `pool:<sha>` 升级后不再被写，TTL 一路下降，12 小时内自然过期。
  - 两节点日志 ERROR 0、panic 0，`compare-and-swap`、`local state` 都是 0；WARN 是上游 overloaded、超管登录、滚动时的 route 恢复和停进程时的瞬时状态。
  - 分组 9 临时密钥（192，已删）经 `api.prophey.ai`（ccp）和 3130（sup2api-1）各发非流式、流式 `/v1/messages`（claude-haiku-5-5）共 4 次，全部 200、billed，余额变化等于费用合计。
- **观察**：分组 22 的 codex 请求（#134–#149 当时都已停用，流量都在 #150）升级前 1 小时（19:01:40–20:01:40）55 次、89.09%，升级后 1 小时（20:03:30–21:03:30）87 次、87.36%；两段的失败都只有上游 529 overloaded，429、403、`local state` 都是 0；成功请求的 p50 延迟 16.3 秒 → 7.0 秒。全站另有 key 141 的 Gemini 400 “Penalty is not enabled for this model”（客户端参数，12-14 起每天都有）。modelcheck 20:00 那轮探测里有 3 条 `invalid_answer`（`unexpected end of JSON input`），都是 77–99 秒的长回答，疑为核心探测读应答的 512 KiB 上限截断了 SSE，真实流量里没有，待另查。
- **回退**：无核心迁移。先 `POST /api/v1/plugins/codex/upgrade {"version":"0.7.7"}` 把 codex 降回 0.7.7（未实测；0.7.7 只认旧键，从升级时的旧状态或空池重新开始），再用 0.3.15 清单 `5f74da6533a02d72d2bc21aecb15071bf924990e51954f4ab3d3b80af75bec19` 建反向 rolling 计划。插件只升不降，只回退核心不会把 codex 降回 0.7.7。
- 现场文件：server `~/rel0316/`、`~/sup2api-managed/stage/own-0.3.16/`；dmit `/root/rel0316/`（3140 探测）；部署记录见共享目录 `thread71/deploy-server.md`。

本次发布包含的改动：

### codex 0.7.8（讨论串 #71）：终止错误分类、共享状态拆键与 Cookie CAS、指纹对齐官方 `rust-v0.178.0`（只改插件，无迁移，插件协议 4、Host API 11 不变，`hostCompat` 仍为 `>=0.3.14 <0.4.0`）

- **终止错误分类**（PLUGIN-CODEX §46）：429 由插件自动禁用到重置时刻，403 只分类。429 `usage_limit_reached`、`spend_limit_reached` 和响应头显示用量窗口用满的 429 换号，并把账号自动禁用到重置时刻：取错误体 `resets_at`（没有时 `resets_in_seconds`）与响应头满窗口重置中较晚的一个；都没有时用量默认 1 小时、花费上限默认 24 小时，禁用最长 365 天（不能禁用时冷却到同一时刻，最长 7 天）。以前错误体只有 `usage_limit_reached`、响应头没显示窗口满的 429 原样返回客户端，现在也换号并禁用；禁用也不再截到 7 天。403 只分类，不冷却、不禁用，账号如何处理交给核心的自动禁用规则和故障策略：已知 code 按原因换号（`daybreak_red_strong_session_required` 的原因写“需要重新登录（passkey/SSO 强会话）”，工作区无权限、出口地区不支持等写明原因）或原样返回客户端（请求本身被拒），未知 code 换号，CDN/WAF 页面不变；以前“其他 403 一律禁用”删除。上游错误码照旧作为 `client_error_code` 返回。
- **跨节点共享状态**：每个账号的会话池（pool）键拆成多个小键，减少同一个键上串行的 CAS 和大值读写（旧键在读到时懒迁移，旧版本写下的状态照常可用）；Cookie 罐改走 CAS 写入，节点之间不再互相覆盖；原生 WebSocket 放过上游的 `responsesapi.websocket_timing` 事件。
- **指纹对齐官方正式版 `rust-v0.178.0`**（PLUGIN-CODEX §45，CONTRACTS §162）：`sub2api-codex-cli` 升为 0.178.0，出站 `version` 请求头与默认交互 TUI 身份升为 `codex-tui/0.178.0 (…) … (codex-tui; 0.178.0)`，辅助请求为 `codex_cli_rs/0.178.0 …`；原生表单预设输出 `0.178.0`，仍识别 `0.172.0`–`0.177.3` 已存预设。官方 `rust-v0.177.3..rust-v0.178.0` 的 TLS、HTTP、WebSocket 依赖、请求头顺序与请求体结构没有变化。跟进官方 PR #67074（turn 先到时跳过预热）：这种连接的上游握手头 `x-codex-turn-metadata` 用预热形态，首帧不再带 101 响应的 `x-codex-turn-state`。WebSocket 握手被 426 拒绝、回退 HTTP 时不再剔除 `__oailb`（529 照旧剔除）。黄金样本比对与官方 0 差异。插件设置或账号凭证里写死了 `0.177.3` User-Agent 的，需要手动改成 `0.178.0`。

### 核心 0.3.15（2026-12-17，仅 server 集群；ec2pool 仍 0.3.13）：迁移 0135 probe 使用记录、迁移 0136 插件授权水位、modelcheck 0.3.0（`bc9f68644`；核心迁移 0135、0136，modelcheck 插件迁移 0003、0004；server 双节点 primary-first-v1，中断约 8–9 秒；网关仍 0.1.141）

- **代码**：develop `bc9f68644`（PR #59 合并提交：讨论串 #66 审查修复、#67 PR #54、#68 PR #58、#69 PR #59）。该提交的 CI、next CI、Security Scan 都通过；另在本地按 `next-ci.yml` 全量复跑（Go 1.27.5，嵌入式 PG）全部通过。相对 0.3.14：核心迁移 0135、0136（schema `ff74a74e…6944ee4` → `ef989c10…49d6b6`），modelcheck 0.2.1 → 0.3.0，其余插件、codex-cli、grok-cli、网关都没有变化；Host API 11 不变。开发版本号改为 `0.3.15`（`main.Version`、`Dockerfile`、`build-go.sh`、codex 线路测试的核心版本）。
- **构建**（server 本机，`stage/own-0.3.15/`，worktree `~/sup2api/release-0.3.15`，122 秒）：`VERSION=0.3.15`；`bin/sub2api` `f49c702c…87fe`、`bin/sub2api-plugin` `2b4bde9a…4764`。codex-cli（`9e6d0aa6…6cd8`）、grok-cli（`81eef70b…c76f`）从 0.3.14 stage 复制；11 个版本没变的内置包（anthropic、codex 0.7.7、dynweight、gemini、grok_build、mailer、moderation 0.16.1、newapi、openai 0.7.2、sub2api、typesafe）逐字节复用 0.3.14 bundle，新包只有 `modelcheck-0.3.0.s2plugin`（`bdb85c14…d03f`）。与 0.3.14 bundle 比对只有核心两个二进制和 modelcheck 0.2.1→0.3.0 变化；trust.pub 与线上一致（`fcb98208…7b08`）；17 个第一方包离线生产模式校验通过。清单 **`5f74da6533a02d72d2bc21aecb15071bf924990e51954f4ab3d3b80af75bec19`**，strategy maintenance。构建前 `updater.releases` 没有 0.3.15。
- **部署前**：备份 `~/sup2api-managed/backups/core-0.3.15-pre/before-0.3.15-20261217T082545Z.dump`（676,235,718 字节，`pg_restore --list` 918 条，sha256 `b5510778fe8b3773a17a2ec39d3fc7efec842753bac2b62759f6c1e0f80b2f23`）。只读导出失败策略、codex 设置、计费设置、moderation、modelcheck 配置与结果、插件版本与流量基线（server `~/rel0315/`）。
- **上线**（北京时间 16:39–16:42）：new-api 渠道 392（原 status=1）16:39:18 关闭，sup2api 侧 api_key 118 自 08:08 起就没有请求。预检 primary-first-v1、blockers 为空（revision 635）；计划 `ce098d9d4093e0d70c2b283ee6510388` 16:40:46–16:42:00：ccp 先转发到主节点并停止，sup2api-1 停机，迁移 `0135_usage_source_plugin.sql`、`0136_plugin_auth_revisions.sql` 于 16:41:29 执行，主节点 16:41:31 启动，ccp 16:41:59 恢复本地服务。**中断**：本机 3130 `/readyz` 约 8.3 秒（16:41:24.9–16:41:33.2），`api.prophey.ai` 约 9.3 秒（16:41:27.7–16:41:37.0），ccp 本机 3140 约 7 秒；计划窗口内 10 次请求，只有 1 次 499（主节点停机那一刻客户端断开）。392 于 16:42:34 原样恢复（status=1、abilities 11 条启用）。
- **modelcheck 0.3.0 授权**：内置包随核心升级时，核心启动时的系统同意按清单授予全部宿主权限（`ensureBuiltin`），16:42:08 自动批准，`events` 授予的 scope 为 `{"subscribe":["account.deleted"]}`（审计 `plugin.consent`，系统操作）；rollout #351 把 0.2.1 换成 0.3.0，插件迁移 0003、0004 16:42:09 执行，16:42:15 active。**没有停在 `awaiting_consent`**，不需要人工确认（原升级说明写错了，已改）。启用状态和配置（version 2，每 6 小时测分组 22 的 gpt-6.3-astra）与升级前一致。已删账号的孤儿结果和 runs 为 0 行，不需要清理。
- **核验**：
  - 两节点核心 0.3.15，9 个插件 active、restarts 0（modelcheck 0.3.0，其余版本不变）；`bin/sub2api` 与构建一致。
  - `schema_migrations` 到 0136；`usage_logs.source_plugin`（varchar，默认 `''`）已存在；`plugin_auth_revisions` 14 行（每个插件一行，modelcheck 因 0.3.0 授权写入升到 26，其余 1）。
  - 失败策略、codex 设置、计费设置、moderation（settings 仍为用户 12-16 关闭的状态）、modelcheck 配置与 verifiers 都与升级前相同。
  - 两节点日志 ERROR 0、panic 0；WARN 是超管登录、Landlock、重启时的 route 恢复、5 个仅安装插件的“version already stored with other content”（既有现象）和 modelcheck 0.2.1 实例因授权换版重启一次。
  - 分组 9 临时密钥（191，已删）经 `api.prophey.ai`（ccp）和 3130（sup2api-1）各发非流式、流式 `/v1/messages`（claude-haiku-5-5）共 4 次，全部 200、billed，余额变化等于费用合计，`source_plugin` 为空。
- **观察**（16:42:30–17:01）：38 次请求，28 次成功；失败是 key 141 的 Gemini 400 “Penalty is not enabled for this model”（客户端参数，12-14 起每天都有）8 次和上游 529 overloaded 2 次，5xx 只有这 2 次，401、429、计费 pending/failed、自动停用都是 0。升级前 1 小时（15:40–16:40）217 次、85.71%，失败同样是 529 和上游 400。api_key 118 升级前 1 小时、升级后都是 0 次（24 小时 462 次、99.13%，都在 08:00–08:08），无法对比。
- **回退**：托管部署跑过 0135/0136 后不能直接回到 0.3.14（旧核心拒绝启动，网关拒绝跨 schema 的反向计划）。优先修复前进；确需回退只能停两节点、用上面的备份恢复、再 `redeploy` 回 0.3.14 清单 `faa402e469981de80579f9850f7ac51739a6afcd57f685fe5f0ee9f3eaead5c4`（会丢掉备份之后的数据，未演练）。modelcheck 回退到 0.2.1 前先删除 `state = 'low_confidence'` 的结果。
- 现场文件：server `~/rel0315/`、`~/sup2api-managed/stage/own-0.3.15/`；dmit `/root/rel0315/`（3140 探测）；部署记录见共享目录 `thread69/deploy-server.md`。

本次发布包含的改动：

### 核心：插件授权兜底轮询改看授权水位（讨论串 #68；核心迁移 0136，只加不删；改库，托管升级按 primary-first-v1 发布，升级前必须备份，上线后不能直接回退到 0.3.14；插件协议 4、Host API 11 不变）

- **对账不再每轮重读授权**（CONTRACTS §5.7“授权水位”）：rollout 对账每 5 秒对每个本地插件实例重读插件行和授权（`plugin_permission_grants` ∪ `plugin_staged_grants`），线上约每秒 17 次。现在每插件一个授权水位 `plugin_auth_revisions.revision`，对账在已有的插件查询里顺带读出，水位没变就不读库，变了才全量重读。事件不看水位：授权写入后的本节点刷新照旧无条件重读；其他节点收到 `plugin:events` 的 `config` 广播后，下一轮对账对该插件强制重读（水位按 0），不受水位影响。撤权 fence 不变。广播丢失时靠兜底对账收敛，最坏为一个对账间隔（5 秒）加一轮对账的耗时。
- **托管核心的就绪检查同样看水位**：网关约每 3 秒查一次核心 status，其中就绪检查原来每次为每个启用插件读一次授权表；现在按（插件、本地版本、水位）缓存上次读到的授权，水位或本地版本变了才重读，判定逻辑不变。
- **迁移 `0136_plugin_auth_revisions.sql`**：新表 `plugin_auth_revisions(plugin_key, revision)`，按现有插件回填 1；触发器在写入的同一事务里递增水位：两张授权表的增删改与 TRUNCATE、`plugins` 新插入的行和 `config_enc`、`egress_policy`、`resource_limits` 的变化（其它列不递增）。只有非托管部署可能出现新旧核心混跑：这时老核心写授权同样递增，老核心自己照旧每轮全量读。
- **托管部署不能直接回退**：0.3.14 及更早的核心遇到库里不认识的迁移会拒绝启动（`VerifyCoreSchema`），网关也拒绝跨 schema 的自动回退；上了 0136 后要回到 0.3.14 只能用升级前的数据库备份恢复，所以升级前必须备份。

### 核心：账号探测要完整回答、有时限、写不计费的使用记录（讨论串 #67；核心迁移 0135，改库的版本按 primary-first-v1 发布；迁移只给 `usage_logs` 加一个带常量默认值的列（只改目录、不重写表）；非托管部署回退到旧核心是安全的（旧核心照常读写），但已写入的 probe 记录会进入旧版本的概览和汇总；托管部署上了新迁移后不能直接回退到 0.3.14（旧核心拒绝启动、网关拒绝跨 schema 回退），只能用升级前的备份恢复；插件协议 4、Host API 11 不变）

- **`ProbeAccountModel` 只认正常结束的完整回答**（CONTRACTS §163.2）：回答新增 `finish_reason`（各协议归一为 `stop`、`length`、`content_filter`、`refusal`、`tool_calls`、`other`，没收到结束事件为空）和 `input_tokens`、`output_tokens`。2xx 但没有正常结束（被截断、拒答、内容过滤、停不下来）时 `ok=false`、`error_code="incomplete_answer"`，`error_message` 写明结束原因，已收到的文本照常返回。
- **单条探测有时限**：请求新增 `timeout_seconds`（0 取 300 秒，最多 900 秒），超时 `ok=false`、`error_code="probe_timeout"`，返回已收到的文本。SDK `protocol.ProbeTimeout`、`ProbeDefaultTimeout`、`ProbeMaxTimeout`、`ProbeFinishStop`。
- **每条探测写一条使用记录，不计费**：`usage_logs` 新增 `source_plugin`（迁移 `0135_usage_source_plugin.sql`，只改目录、不重写表），记调用插件（如 `modelcheck`）；记录没有用户、Key、分组，`billing_status` 为 `free`、费用 0，不扣余额、不占 Key 额度、不计入账号与统计里的费用，也不发 `usage.recorded`；按全局价格算出的成本只作参考写进 `billing_detail.reference_cost`。管理员的使用记录在“用户”处显示来源（“模型检测”），“更多筛选”里可按来源（网关请求 / 插件请求）筛选，接口另有 `source_plugin=<key>`；计费详情显示“参考费用（不计费）”。运营方的概览（总量与今日活跃用户）、汇总（`/usage/summary` 的所有维度，含总量 `group_by=none`、按分组、按 Key、按用户）和实时指标（`/usage/realtime` 的 RPM、TPM、近一分钟失败数）默认不含探测记录（讨论串 #69 统一口径，CONTRACTS §66.7、§163；之前按分组的排行会多出一个“0”分组、实时失败数会被检测拉高），显式传 `source=plugin`（只看探测）或 `source=all`（都算）时照样查得到；按用户的汇总始终不含。导出的“用户”列写来源名称；账号侧的统计和账号用量仍计入探测的请求数和 token（账号真实服务的用量，费用为 0）。账号控制台的“测试”仍不写使用记录。
- **升级与回退**：改库，按 primary-first-v1 发布，升级前备份；托管部署回退只能用备份恢复（见上）。步骤见 `next/deploy/gateway/ovh/README.md`“待上线”一节。

### modelcheck 0.3.0（讨论串 #67）：官网口径的 75% 阈值与各轮计票、检测明细、参考库随插件内置（插件迁移 `0003_votes_history.sql`、`0004_mismatch_model.sql`，核心无迁移，可滚动）

- **判定改用官网口径**（CONTRACTS §164.10）：每轮第一名置信度不低于 75% 才算“相符”或“不符”，多数轮相符才相符、多数轮不符才不符，否则记为新状态“置信度不足”。置信度不足和样本不足一样不触发自动停用、也不解除。界面显示各轮计票（如“相符 2/3”）和参考库版本，平均概率只作参考。
- **回答是否有效跟 SDK 走**：不再照抄 SDK 的数字门槛，改用 SDK 对每条回答的诊断决定是否补发。
- **检测明细**：每个账号、模型保留最近 5 次检测的每轮判定、每道题的回答原文（每条最多 64 KB）、发送结果与检测器诊断，在账号详情的“模型检测”标签页里折叠查看。
- **参考库随插件版本固定**：参考库编进插件，不再每天从网上下载，插件不再申请联网权限；同一插件版本的各节点用同一份参考库（本版为 2026-12-14 构建）。
- **接上核心 probe 契约**：回答的结束原因、输入与输出 token 写进检测明细；没有正常结束（`incomplete_answer`）或超时（`probe_timeout`）的探测按可重试错误补发。每条探测最多 10 分钟，补发不超过补发预算的剩余，都不晚于任务截止前 30 秒。核心旧版本会忽略这些字段：探测没有时限，明细里也没有结束原因和 token。
- **补发预算 10 分钟、任务时限 1 小时**：补发预算从 4 分钟放宽到 10 分钟（与单条时限相同）；任务时限从 30 分钟改为 1 小时，离截止不足“轮数 × 10 分钟 + 1.5 分钟”时不再开始新检测，在途的做完后自动续跑，同一账号后面的模型由续跑接着测。
- **自动停用的原因改用不符票指向的模型**：取投“不符”的各轮里票数最多的模型（票数相同取概率高的），插件迁移 `0004_mismatch_model.sql` 记在结果里；界面在第一名模型旁边显示“不符票指向 <模型>”。
- **检测被打断时保留已跑完的轮**：明细照记（状态“失败”），结果保持“检测中”，由续跑重新检测，不记成失败。
- **账号删除后清理**：订阅 `account.deleted`，删掉该账号的检测结果和明细。新增宿主权限 `events`（只订阅这一个事件），升级时需要管理员重新确认授权。
- **参考数据的来源与许可**：SDK fork 记下上游 commit（`third_party/lmfpd/SUB2API.md`：tag `sdk/go/v0.2.2`，`f5eab0c4`）；参考库的来源 `https://lm.ikale.io/data/`、获取时间、大小和摘要写在 `internal/verifier/ikale/refdata/README.md`；数据按 MIT 许可，已获作者授权随插件再分发，版权方与 `third_party/lmfpd/LICENSE` 一致。
- **升级说明**（步骤见 `next/deploy/gateway/ovh/README.md`“待上线”一节）：
  - 新增 `events` 权限（中风险）。作为内置包随核心升级时，核心启动时的系统同意（`ensureBuiltin`，CONTRACTS §5.7 内置插件约定）会按清单授予全部宿主权限，0.3.0 直接被批准，已启用的部署随即切到 0.3.0 并执行插件迁移 0003、0004，不会停在 `awaiting_consent`（0.3.15 在 server 上实测如此）。只有从商店或手动上传升级时，才要管理员在控制台确认授权。去掉 `net` 是收窄。
  - 事件订阅从建立时的最新事件开始，不回放历史：0.3.0 启用前已删除账号的结果和明细不会被清理。启用后用数据库超级用户执行一次：`DELETE FROM plg_modelcheck__results r WHERE NOT EXISTS (SELECT 1 FROM accounts a WHERE a.id = r.account_id AND a.deleted_at IS NULL);`，对 `plg_modelcheck__runs` 执行同样的语句。
  - 回退到 0.2.1 时，0.2.1 不认识新状态 `low_confidence`，这些结果不会被正确显示和计数；回退前先删掉它们（`DELETE FROM plg_modelcheck__results WHERE state = 'low_confidence';`），由 0.2.1 重新检测。

## 2026-12-16

### 核心 0.3.14（2026-12-16，仅 server 集群；ec2pool 仍 0.3.13）：codex 0.7.7 跨节点共享状态、modelcheck 0.2.1、请求热路径三项缓存（`e4d0c2b5e`；核心无迁移，modelcheck 插件迁移 0002；server 双节点 rolling-v1 零中断；网关仍 0.1.141）

- **代码**：`thread/66-pr-49-50-51-modelcheck-0-2-1-cod` `e4d0c2b5e`（CI 通过）= develop + PR #50（modelcheck 0.2.1）+ PR #51（核心 `KVCompareAndSwap`、codex 0.7.7）+ 讨论串 #66 的三项热路径优化（`aaee9e9ef`、`afae65067`、`3f5b5c817`、review 修正 `5c17182b6`）。核心最后迁移仍是 0134，schema 不变（`ff74a74e…6944ee4`），三项优化都不带迁移；Host API 11 不变；gateway、grok-cli 没有改动。
- **构建**（server 本机，`stage/own-0.3.14/`，worktree `~/sup2api/release-0.3.14`，178 秒）：`VERSION=0.3.14`；`bin/sub2api` `889d9b87…5b60`、`bin/sub2api-plugin` `c6b40fa1…9564`。codex-cli 用 cargo 新编（`rust:1-trixie`，`--release --locked`，static TLS 检查通过），sha256 `9e6d0aa6684ab6ff2e0224253884879ad6aa12ea3a2f8b6b6cfd8210f26c6cd8`（副本在共享目录 `thread66/artifacts/`，供 ec2pool 复用）；grok-cli 沿用 `81eef70b…`。10 个版本没变的内置包（anthropic、dynweight、gemini、grok_build、mailer、moderation 0.16.1、newapi、openai 0.7.2、sub2api、typesafe）逐字节复用 0.3.13 bundle 原包；新包只有 `codex-0.7.7.s2plugin`（`f08c541c…2011`，包内 helper 与新编二进制一致）和 `modelcheck-0.2.1.s2plugin`（`aa9043b4…70ef`）。与 0.3.13 bundle 比对只有核心两个二进制、codex 0.7.6→0.7.7、modelcheck 0.2.0→0.2.1 变化，trust.pub 不变（`fcb98208…7b08`，与线上一致），17 个第一方包离线生产模式校验通过。清单 **`faa402e469981de80579f9850f7ac51739a6afcd57f685fe5f0ee9f3eaead5c4`**，strategy rolling。构建前 `updater.releases` 没有 0.3.14。
- **部署前**：备份 `~/sup2api-managed/backups/core-0.3.14-pre/before-0.3.14-20261216T145008Z.dump`（715,348,983 字节，`pg_restore --list` 918 条，sha256 `b2740b18…af8332`；modelcheck 迁移 0002 带不可逆的数据 UPDATE，所以备份）。只读导出失败策略、审核配置、codex 设置、计费设置、modelcheck 配置与结果、`sticky_rules`（只有两条内置 `failover` 规则，没有 `on_failure=stick`）、#134–#149 状态、`pg_stat_user_tables` 与流量基线（共享目录 `thread66/server-pre/`，不含密钥）。
- **上线**（北京时间 22:52–22:57）：预检 rolling-v1、blockers 为空（expected_revision 633）；计划 `5573752c6f165b6425e46b8271760f86` 22:55:38–22:56:41，先 ccp 后 sup2api-1。3130、`api.prophey.ai`、ccp 本机 3140 的 `/readyz` 每秒探测全程 200，**中断 0 秒**。22:57:00 内置升级把 codex 切到 0.7.7（rollout #349），22:57:15 modelcheck 切到 0.2.1（rollout #350，迁移 `0002_insufficient.sql` 于 22:57:08 执行，14 行 mismatched/uncalibrated 改为 insufficient），全集群统一生效。23:07:52 按用户同意经管理接口重新启用 #134–#149（16 个，原为 12-15 管理员停用）。
- **核验**：
  - 两节点核心 0.3.14，9 个启用插件 active、restarts 0（codex 0.7.7、modelcheck 0.2.1，其余不变），两节点都有 `codex.sock` 与 `codex-state.sock`；日志 ERROR 0、panic 0，没有 `codex: shared state probe failed`、`shared state store failed`、`refused by the transport bridge`、`local state`。失败策略、codex 设置、计费设置、名单、modelcheck 配置与升级前一致（moderation 设置在 23:15 由管理员在控制台自行修改，与本次发布无关）。
  - codex 冒烟（临时密钥分组 22，已删除）：HTTP `/v1/responses` 非流式、流式 200；原生 WS 握手 101，前 4 次遇上游 `server_is_overloaded`（流内错误），第 5 次两轮 completed、第二轮 cached_tokens 2055。
  - **跨节点共享**：同一 `prompt_cache_key` 先打 ccp（127.0.0.1:3140）再打 sup2api-1（127.0.0.1:3130），第二轮 `sticky_hit=true` 命中同一账号；Valkey 里同一个 `plugin:kv:codex:hs:pool:*` 键序号递增、会话槽位 id 不变、pool 键数不增，`cached_tokens` 2074；反方向同样通过。上线后 pool 键 17 个（= 启用的 codex 号数），WS 期间 `ws:` 租约键 1 个条目、TTL 60–90，断开后释放；Valkey used_memory 10.9M，evicted 0。
  - Redis 不可用时（按代码，没有实测停 Redis）：辅助进程不发上游，回 `local state: codex shared state unavailable`，核心 WARN `gateway: upstream request refused by the transport bridge`，换号、不冷却、不停号；Redis 整体不可用时核心自身先以 `503 sticky store unavailable` / `account limits unavailable` 失败。
  - modelcheck 分组 22 手动检测（17 个号约 6 分钟）：结果带 `valid_samples`；matched 1、mismatched 10（均为校准概率，检出 gpt-5.6-luna）、insufficient 6（valid_samples 2/3，显示“置信度不可用”），库里不再有 mismatched + uncalibrated，“未校准 2.4%”不再出现。
  - 调度（共享目录 `thread66/codex-dispatch-review.md` 的 C-0～C-8）：时钟同步；粘性跨节点一致；没有新增冷却或自动停用，冷却没有串号；529 仍按失败策略 revision 10 同号重试一次后换号（与升级前一致）；`local state`、`local capacity` 0 次。
  - 延迟：ccp 上 #150 单次尝试的 codex 请求升级前 p50 2333ms、升级后 2157ms，看不出共享状态 KV 的额外开销。
- **观察**（北京时间 23:22–23:42）：21 次请求全部成功，5xx、429、overloaded、401、499 都是 0，计费 pending/failed 0，无自动停用，`local state` 0 次，日志 ERROR 0。升级前 1 小时 116 次、65.52%，失败全是 Gemini 400（客户端 maxOutputTokens 超限）。api_key 118（new-api 渠道 392）两个窗口都没有流量。
- **已知事项**：
  - 授权表后台重读的速率没有下降：`plugin_permission_grants` idx_scan 升级前后都是约 17.3 次/秒（`plugin_staged_grants` seq_scan 约 34.6 次/秒）。Host 调用已经不再查 PG，剩下的来自 rollout reconcile 每 5 秒（及每次广播）给每个实例重读授权快照，0.3.13 起就有；另开讨论串处理。API Key 缓存、配置快照因夜间流量太低，表级计数看不出效果。
  - modelcheck 的“gpt-6-astra 与 gpt-6.1-sol 视为同一模型”“跳过停用账号”两项代码已上线，但这次检测没有号检出这两个模型、分组 22 也没有停用号，线上暂时没有条件观察到。
  - #134–#149 已重新启用。这些号上游较慢（单次 7–14 秒）且常遇 529 同号重试，ccp 上 codex 整体延迟 p50 由约 2.3 秒升到约 8 秒；modelcheck 有 10 个被校准判为 gpt-5.6-luna。
  - 语义变化：codex 每账号的 WS 连接上限、10 分钟 5 个新根回合、会话池槽位变成全集群合计，server 两节点上单账号额度相当于原来按节点算的一半。
- **回退**：codex 0.7.7 生效后，0.3.13 的反向计划会被预检拦下（`plugin codex@0.7.7 is incompatible with core 0.3.13`）。先 `POST /api/v1/plugins/codex/upgrade {"version":"0.7.6"}`（未实测，超管需 step-up），两节点确认 0.7.6 active 后立即用 0.3.13 清单 `201a10d9d77e51689fbec1218863cab01ac5fefb283b63f4c3b8daec02f187e7` 建 `rolling-v1` 反向计划（先只读预检）；中间若有 0.3.14 节点重启，内置升级会把 codex 升回 0.7.7。modelcheck 0.2.1 可以留在 0.3.13 上；迁移 0002 改成 insufficient 的行回不去，需要时从备份取 `plg_modelcheck__results`。Redis 里的 `plugin:kv:codex:hs:*` 键 0.7.6 不用，大多带 TTL 自然过期。
- 现场文件：server `~/rel0314/`、`~/sup2api-managed/stage/own-0.3.14/`；dmit `/root/rel0314/`；部署记录见共享目录 `thread66/deploy-server.md`。

本次发布包含的改动：

### 核心：请求热路径的三项缓存（讨论串 #66；无迁移，可滚动；插件协议 4、Host API 11 不变）

- **插件授权改为内存快照，撤权加 fence**（CONTRACTS §5.7“授权快照与撤权 fence”）：`HostService` 调用只按插件实例内存里的授权快照判定，不再每次在 PG 里跑一条 `grants.Holds`。授权写入提交后本节点立即刷新快照，同时在 `plugin:events` 上广播，其他节点收到后立即刷新；广播丢失时靠 rollout 每 5 秒的 reconcile 收敛，最坏 5 秒。快照里每条授权带 fence：撤销或改了 scope 的刷新会取消在这条授权下正在执行的 Host 调用（`PERMISSION_DENIED`）。
- **API Key 鉴权本地缓存**（CONTRACTS §168）：鉴权 SQL 的结果进各节点的进程内 LRU，普通 Key 30 秒、设了额度上限的 Key 2 秒，不存在的 Key 负缓存 5 秒；额度用尽时结算按主键读一次 Key 并立即失效；新建、修改、轮换、删除 Key 和修改用户后在本节点删掉条目并广播 `apikey:changed`，其他节点立即失效。缓存的是行，过期、IP 白名单、分组状态、`gateway:use` 每个请求照旧判断；带代次防回填，同一哈希的并发未命中单飞。
- **配置快照 stale-while-revalidate，`account:changed` 按 id 失效**（CONTRACTS §167）：网关设置（五行合并为一条查询）、粘性规则、计费设置、价格、代理、账号候选与详情等缓存过期后先返回旧值、后台单飞刷新，请求不再等 PG（节点冷启动后第一次读除外）；载入失败保留旧值。`account:changed` 带 `account_id` / `group_ids`，只失效相关账号和分组的快照，不再清空本节点全部账号快照。

### modelcheck 0.2.1（讨论串 #65，PR #50）：过载时补发凑满样本，样本不足不再判不符（插件迁移 `0002_insufficient.sql`，核心无迁移，可滚动）

- **补发凑满 3 条有效回答**（CONTRACTS §164.9）：探测遇到上游过载、限流、5xx 或回答流截断，或者回答的数字不够时，这道题等约 2 s、5 s 后再发，每题最多发 3 次。同一账号的补发逐题进行，不并发。一次检测开始 4 分钟后不再补发。鉴权失败、模型不支持等 4xx 不补发。
- **样本不足**：每轮都凑不满 3 条有效回答、拿不到校准概率时，结论记为“样本不足”。界面显示“置信度不可用 · 基于 n/3 条有效样本”，不再把约 2.4% 的投票份额当概率显示。样本不足不算不符，不触发自动停用，也不触发解除。迁移把 0.2.0 留下的这类“指纹不符”改为“样本不足”。
- **gpt-6-astra 与 gpt-6.1-sol 视为同一模型**：指纹区分不了这两个模型，声明其中一个、检出另一个算相符。
- **跳过停用账号**：手动停用或出错的账号不再入队检测；检测进行中被停用的账号不再发探测。

### 核心：插件 KV 条件写 `KVCompareAndSwap`（讨论串 #63 块 A，PR #51；无迁移，可滚动；插件协议 4、Host API 11 不变）

- **`HostService.KVCompareAndSwap`**（CONTRACTS §166）：插件对自己的一个 KV 键做原子的比较后写入或删除，期望“不存在”时就是 SETNX；不成立时回答里带着现值，重试不用再读。核心用自己的 Lua 脚本在 Redis 里一步完成（一次授权复核、一条 `EVALSHA`），授权仍是 `kv`，键、值、TTL 的规则与 `KVSet` 相同，不需要管理员重新同意。用于 codex 跨节点共享会话池、轮次池等状态（#63）。
- SDK `pluginsdk.KVCompareAndSwap(ctx, host.KV(), ns, key, pluginsdk.KVCASRequest{...})`，TTL 按整秒向上取整；没有这个调用的旧核心回 gRPC `Unimplemented`，SDK 把它变成 `pluginsdk.ErrKVCASUnsupported`，没有非原子的回退。`pluginsdktest.FakeHost` 原子实现。
- 只新增 RPC，不升 Host API（沿用 CONTRACTS §93.7），可以滚动上线，不用换网关。用到它的插件把 `hostCompat` 下限提到第一个带它的核心版本。
- **传输桥的本机共享状态不可用当作本地失败**（CONTRACTS §157.2、§157.9）：辅助进程以 `local state: ` 开头的 `X-Sub2api-Bridge-Error`（如 codex 的 `local state: codex shared state unavailable`）与 `local capacity: ` 一样，只换号：不冷却、不跑失败策略的账号规则、不计入账号健康度，换号时保留粘性绑定。HTTP 请求路径现在也认这两个前缀（此前只有 WebSocket 握手认 `local capacity: `），传输桥整体不可用（fail-closed）的 HTTP 请求同样按本地失败换号。

### codex 0.7.7（讨论串 #63 块 B、C，PR #51）：`sub2api-codex-cli` 的按账号状态跨节点共享（需要核心 0.3.14 的 `KVCompareAndSwap`；无迁移，插件协议 4、Host API 11 不变）

- **一个账号在所有节点上像同一个客户端**：辅助进程原来只在本进程内存里保存的按账号状态，改存在核心的插件 KV（Redis，命名空间 `hs`）里，全集群共用：会话池与轮次池（同一会话在哪个节点上都是同一个 `thread-id`、`session-id`、`prompt_cache_key`；10 分钟窗口内的新根回合 5 个是全集群合计）、Cloudflare 与负载均衡 Cookie（`__cf_bm`、`__oailb` 等白名单 Cookie，一个节点收到的下一次在别的节点也带上；没配代理的账号各节点出口不同，Cookie 仍只在本进程）、`x-codex-turn-state`（30 分钟，工具续接换了节点也能回放；WebSocket 连接内的不共享）、accounts/check 的下次到期时间（只有一个节点去查）、每账号 WebSocket 连接上限（全集群合计，租约 90 秒、每 30 秒续期）。键里只有 SHA-256 摘要，不出现账号、代理或会话的明文。
- **插件给辅助进程开本机状态服务**：插件在辅助进程的 socket 目录下监听 `codex-state.sock`（0600），把读、写、删、比较后写转成核心的 KV 调用；原子更新用核心 0.3.14 新增的 `HostService.KVCompareAndSwap`（CONTRACTS §166）。`Init` 时探测一次，核心没有这个调用就启动失败，不回退到节点本地状态，所以 `hostCompat` 提到 `>=0.3.14 <0.4.0`：先升核心到 0.3.14，再升 codex 0.7.7。开发版本号改为 `0.3.14-dev`（`main.Version`、`Dockerfile`、`build-go.sh`）。
- **存储故障时 fail-closed**：请求前读不到或更新不了共享状态时不发上游，辅助进程回 `X-Sub2api-Bridge-Error: local state: codex shared state unavailable`，核心按本地失败换号（CONTRACTS §157.2、§157.9）：不冷却、不停用账号、不计入账号健康度；响应后的 Cookie、turn_state 写失败只限频告警（不记值）。
- **出站指纹不变**：不新增出站请求头，`x-sub2api-*` 内部头在 HTTP 和 WebSocket 上都不会发到上游。
- **测试**：核心新增两节点集成测试 `TestCodexCrossNodeSharedState`（一个 PG、一个 Redis，两个核心各带真插件与 `sub2api-codex-cli`）；e2e 新增 AC46（node-1、node-2 交替同一会话）；mock-upstream 的 Codex HTTP 回答带 `__cf_bm`、`__oailb` 和 `x-codex-turn-state`。

### 核心 0.3.13 上 server 集群与 ec2pool：modelcheck 0.2.0 检测不再全集群串行、内置 codex 换成线上 0.7.6 原包（`f55c5de80`；无迁移；server 双节点 rolling-v1 零中断，ec2pool 单节点 primary-first 约 4 秒；网关仍 0.1.141）

- **代码**：`thread/61/agent/a1` `f55c5de80` = develop `7475649bb`（#58 PR #48 modelcheck 0.2.0，#60 PR #47 codex/codex-cli 0.7.5/0.7.6 源码回到仓库）+ 合入 PR #46（`thread/56-moderation-0-16-1-04-00-oom`：moderation 0.16.1 与 0.3.12 发布记录）+ 合入 PR #45（`thread/51-49-50-server-ec2pool`：0.3.11 发布记录）。核心最后迁移仍是 0134，schema 不变（`ff74a74e…6944ee4`），modelcheck 没有新迁移。
- **构建**（server 本机，`stage/own-0.3.13/`，worktree `~/sup2api/release-0.3.13`）：`bin/sub2api` `d823cef2…1f02`、`bin/sub2api-plugin` `707f75d2…a761`。10 个版本没变的内置包复用 0.3.12 bundle 原包；内置 codex 由 0.7.4 换成线上正在用的 0.7.6 原包（取自 0.3.10 bundle，`05038a72…`，与库里一致），其 codex-cli `b8f3dd60…` 与两节点线上 helper 逐字节相同（0.3.12 bundle 里 0.7.4 带的 `a2b927e7…` 本来就比线上旧，差异属预期）；只有 `modelcheck-0.2.0.s2plugin`（`67f7a401…`）是新包。与 0.3.12 bundle 比对只有这三处变化，17 个第一方包离线生产模式校验通过。清单 `201a10d9d77e51689fbec1218863cab01ac5fefb283b63f4c3b8daec02f187e7`，strategy rolling。
- **本地检查**：Go 1.27.5 版本检查；modelcheck、moderation、codex、sdk、sub2api-plugin 模块门禁；next/server（testpg）72 包 ok、0 FAIL、0 SKIP；codex-cli `cargo fmt --check`、`cargo test --locked`（98 passed）、release 构建。
- **server 集群**（北京时间 02:34–02:57）：
  - 备份 `~/sup2api-managed/backups/core-0.3.13-pre/before-0.3.13-20261215T181144Z.dump`（766,424,379 字节，`pg_restore --list` 918 条，sha256 `580a4a4e…83969c93`）；另导出失败策略、codex 设置、计费设置、审核器全量 GET、modelcheck 配置（分组 22、每 6 小时）。
  - 预检 rolling-v1、blockers 为空（expected_revision 631）；计划 `eeb8d978c4aa3311e1de8f7dd28a557e` 02:34:05–02:35:05 先 ccp 后 sup2api-1，3130 与 `api.prophey.ai` 的 `/readyz` 全程 200，**中断 0 秒**。02:35:22 内置同步把 modelcheck 升到 0.2.0，02:35:28 两节点新实例启动（无插件迁移）。
  - 核验：两节点核心 0.3.13，9 个启用插件 active、restarts 0（modelcheck 0.2.0 仍为启用，codex 0.7.6，moderation 0.16.1）；日志 ERROR 0、panic 0；失败策略、codex 设置、计费设置、审核配置、modelcheck 配置与升级前一致。
  - codex 冒烟：server 上 16 个 codex 号（#134–#149）在升级前（12-15 22:48）已被管理员停用，没有可用号，HTTP / WS 冒烟跳过；改为确认 codex 0.7.6 包与 helper 哈希升级前后不变、插件 active。
  - 其他冒烟（临时密钥已删）：分组 9 Claude、分组 19 Gemini 经两节点 7/8 返回 200 且已计费（1 个 Gemini 上游 502）；余额变化等于冒烟费用，无预扣，`503 billing busy` 0。
  - 观察 02:35–02:57：34 次请求，失败只有 codex 号停用导致的 503 no_account 12 次（升级前 1 小时 27 次）和 Gemini 上游 502 2 次，计费 pending/failed 0，无自动停用；`/readyz` 203 次探测全 200。api_key 118（new-api 渠道 392）升级前后都没有流量，无法对比。
  - **modelcheck 提速**：分组 22（16 个号、gpt-6.3-astra）一批，0.1.0 定时批（02:00:01–02:33:53）**33.9 分钟** → 0.2.0 手动批（02:36:07–02:39:49）**3.7 分钟**。探测各 144 次，overloaded 比例 59.7% → 50.0%，并发没有让上游过载变多；这些号已停用、没有真实流量，对正常流量无影响。两批结论几乎都是 mismatched（与 #58 已知的判定问题一致）。停用的号仍会被巡检。
- **ec2pool**（北京时间 10:43–11:17）：
  - 没有用 server 的清单：ec2pool 的内置包和 builtin/trust.pub 用本机密钥 `sup2api-ec2pool-2026`，换成 server 的 `sup2api-plugins-2026` 会让已装插件验签失败。改为本机用同一提交 `f55c5de80` 构建（`/opt/sup2api-gw/stage/own-0.3.13/`），清单 **`f5c6058002510f7d4cb2b54efba7f8ce4eaa0eb54a8af571a16bde246c9b8ce3`**（与 server 不同）；`bin/sub2api` `d823cef2…1f02` 与 server 逐字节一致。没变的内置包复用 ec2pool 自己的原包（moderation-0.16.1 `f086e9c1…`、codex-0.7.6 `a5b627aa…` 均与线上一致），只有 modelcheck-0.2.0（`1592594f…`）用 ec2pool 密钥新签；与 0.3.12 bundle 比对只有这三处变化，trust.pub 不变，17 个包离线校验通过。
  - 备份 `/opt/sup2api-gw/backups/sup2api-pre-0.3.13-20261216T025557Z.dump`（208,636,226 字节，112 个 TABLE DATA 条目，sha256 `a2318a9b…a030d3c5`）；另导出失败策略、codex 设置、审核配置、账号协议、modelcheck 状态与 #37 PG 内存参数。
  - 预检 primary-first-v1、blockers 为空（expected_revision 66）；计划 `43d3a5c11da5b0c888772c15870a1619`，`/readyz` 本机 10:56:38.2–10:56:42.2 **中断约 4.0 秒**，公网 sslip 约 4.2 秒；revision 66 → 68。
  - 核验：核心 0.3.13、迁移 134，6 个启用插件 active、restarts 0；modelcheck 存入 0.2.0 包，仍为预装未启用；日志 ERROR 0、panic 0；失败策略、#37 PG 内存参数（8g / 2GB / 6GB）、codex 设置、审核配置（未配审核器）、账号协议与升级前一致，codex 包与 helper 哈希不变。
  - codex 冒烟（临时密钥已删）：HTTP `/v1/responses`、`/v1/chat/completions`、`/v1/messages` 非流式与流式 6/6 返回 200 且已计费，原生 WS 两轮 `WS-SMOKE OK`；零预扣、`503 billing busy` 0，扣费流水链式闭合。
  - 观察 10:56–11:17：1559 次请求，成功率 98.97%（升级前 1 小时 2885 次，99.34%），5xx 1（上游连接失败）、429 / overloaded / 401 都是 0，只有 15 个 499，无自动停用；`/readyz` 215 次探测全 200。日志里换号前的上游 `server_is_overloaded` 次数与升级前几个半小时相当（49–53 次/半小时），属上游波动。
  - 回退：无迁移，可用 0.3.12 清单 `791d897f…5a4b` 先只读预检，再建 primary-first-v1 反向计划（约 4 秒中断）；插件只升不降。
- **回退（server）**：无迁移，可用 0.3.12 清单 `6d1a4f2f…b280` 建 rolling-v1 反向计划（先只读预检）；插件只升不降，核心回退后 modelcheck 仍是 0.2.0。modelcheck 需要回到 0.1.0 时先停用插件或在配置里关掉 `enabled`，或手工 `POST /api/v1/plugins/modelcheck/upgrade {"version":"0.1.0"}`（表结构相同，未实测）。
- 现场文件：server `~/rel0313/`、`~/sup2api-managed/stage/own-0.3.13/`；ec2pool `/opt/sup2api-gw/rel0313/`、`/opt/sup2api-gw/stage/own-0.3.13/`、worktree `/opt/sup2api-gw/src0313`；部署记录见共享目录 `thread61/deploy.md`。

本次发布包含的改动：

### modelcheck 0.2.0（讨论串 #58，PR #48）：检测不再全集群串行（只改插件；无迁移，核心、插件协议、Host API 不变）

- **一次运行检测一批**（CONTRACTS §164.4）：“立即检测”、新纳入首检和定时巡检都只把对象标为“检测中”并入队一个 `manual_verify` 批任务；运行内所有账号同时检测（每个账号一个 goroutine，不限并发度），同一账号的模型逐个检测，每轮只取一次账号目录。原来每个“账号×模型”一个任务，受核心按任务名的租约限制全集群同一时刻只能跑一个（线上 16 个账号一批约 32–37 分钟）；现在一批的耗时约等于最慢那个账号的检测时间（每号 1 个模型时约 1–2 分钟），与账号数无关。
- 单个对象上游失败只记这一个为失败；结论写库失败时只重试没完成的对象；接近 30 分钟超时时停止开始新检测并自动续跑剩余对象。运行中再点“立即检测”会并入当前批的下一轮。

## 2026-12-15

### 核心 0.3.12 上 server 集群与 ec2pool：moderation 0.16.1（`635bd1757`；核心无迁移，插件迁移 0016 删除相似度表和列；server 双节点 rolling-v1 零中断，ec2pool 单节点 primary-first 约 4 秒；网关仍 0.1.141）

- **发布方式**：沿用 0.3.6 发布 moderation 0.16.0 的做法，发核心 0.3.12 = 0.3.11（develop `9f6efbfb1`）+ moderation 0.16.1，内置同步在新核心起来后把 moderation 从 0.16.0 升到 0.16.1（插件 rollout：协调者执行迁移 0016 → 各节点备好新实例 → 切换）。没有用"上传插件包热升级"：server 管理员开了 2FA，上传后的批准要过 step-up；而核心包里的内置插件由核心自动批准，且下一次核心发布本来就会带上 0.16.1。核心二进制只有版本号变化，两台的 `bin/sub2api` 均为 `f5478e40…027832e`、`bin/sub2api-plugin` 均为 `e86e4971…409c726f`（逐字节一致）。
- **构建**：两台各自本机构建（`thread/56-moderation-0-16-1-04-00-oom` `635bd1757`，GitHub CI / next CI / Security Scan 全部通过；本地全量门禁通过）。与 0.3.11 bundle 逐文件比对只有 `bin/sub2api`、`bin/sub2api-plugin` 和 moderation 包变化，其余 11 个内置包复用 0.3.11 已签名原包；Rust 桥复用 0.3.11 的构建产物。schema 不变（`ff74a74e…6944ee4`），清单 strategy rolling。17 个第一方包 + 线上 codex 0.7.6 离线生产模式校验通过。
  - server：插件密钥 `sup2api-plugins-2026`，清单 `6d1a4f2f407ad27c29cc70649e046e1bc152d8c0a3d314e0460f289fc666b280`，bundle `48a881683e6908bc69fb8c16b11873bdb9d751627b29bfe76af9a357b3fd3f07`，`moderation-0.16.1.s2plugin` `7d3d2422…`。
  - ec2pool：插件密钥 `sup2api-ec2pool-2026`，清单 `791d897f4fb5b7192484d2ad18c2faf49ba03be9097421b4386aa4ad89865a4b`，bundle `29c9db842e52285d68185d8ec2fe3b8ea294e01d7a0792dc310b59cc64269a4d`，`moderation-0.16.1.s2plugin` `f086e9c1…`。
- **server 集群**（北京时间 19:01–19:20）：
  - 备份 `~/sup2api-managed/backups/core-0.3.12-pre/before-0.3.12-20261215T105648Z.dump`（755,457,028 字节，`pg_restore --list` 944 条，sha256 `cabb1b5b…23492124`）。
  - 预检 rolling-v1、blockers 为空（expected_revision 629）；计划 `ffbd88aa50c21eb84d9c7bdf404ca723` 19:01:05–19:02:04 先 ccp 后 sup2api-1。`127.0.0.1:3130` 与 `api.prophey.ai` 的 `/readyz` 每 0.25 秒探测，全程 200，**中断 0 秒**。
  - 19:02:28.98 ccp 内置同步发起 moderation 0.16.0 → 0.16.1；19:02:32.35 迁移 `0016_drop_sim.sql` 执行；19:02:33 两节点 0.16.1 实例启动。升级窗口内 ccp 上仍在排空的 0.16.0 进程有 1 次写记录、2 次写小时统计因列已删除失败（19:02:33.35–19:02:40.93，约 7.6 秒，符合预期），放行/拒绝不受影响，之后再无此类日志。
  - 核验：两节点核心 0.3.12，9 个启用插件 active（moderation 0.16.1，codex 按只升不降仍 0.7.6；modelcheck 0.1.0 在本次升级前已是启用状态，未改动），restarts 0；日志 ERROR 0、panic 0。sim 三张表、`events.sim_hit/sim_conflict`、`stats_hourly.sim_*` 四列及相关 12 个索引都已不存在。审核设置、流程、审核器、渠道、失败策略、codex 设置、计费设置前后一致；绑定只少了 `sim_mode` 字段（预期）。两节点状态接口 config_version 42、enabled、errors 0。
  - 审核功能：升级后 18 分钟写入 53 条审核记录，`stats_hourly` 正常累加（11 点小时已审 900 次）。
  - cleanup：手动触发 `POST /plugins/moderation/jobs/cleanup/run`，在 sup2api-1 上 0.53 秒完成（"deleted 754 events and 0 expired watch entries"，不再重建停用集）；插件进程 VmHWM 36.7 MB → 37.2 MB（升级前 0.16.0 进程 VmHWM 6.8 GB）。
  - 冒烟（临时密钥 186、187 已删除）：分组 9 `/v1/messages` 非流式与流式、分组 19 Gemini，经公网（ccp）和 3130（sup2api-1）各发一次，7/8 返回 200 且已计费；1 个 Gemini 非流式返回 503 no_available_account（上游账号临时不可用，属既有噪声，同组流式和 3130 均成功）。
  - 流量（19:02–19:20 观察）：150 次请求，网关侧 5xx 0；失败为上游 400 内容过滤 12、流内 overloaded 1、no_account 1，无自动停用。升级前 1 小时成功率 77.94%（主要是上游 400 "Penalty is not enabled"），观察窗口 90.67%。api_key 118（new-api 渠道 392）两个窗口都没有流量。
- **ec2pool**（北京时间 19:20–19:38）：
  - 备份 `/opt/sup2api-gw/backups/sup2api-pre-0.3.12-20261215T112028Z.dump`（201,697,730 字节，115 个 TABLE DATA 条目，sha256 `a7c31c2f…f653f91bf0`）。
  - 预检 primary-first-v1、blockers 为空（expected_revision 64）；计划 `671bb1bafe23fcdb7191ff8d4dd23244`，`/readyz` 在 19:21:03.7 变 503、19:21:07.9 恢复，**中断约 4.0–4.2 秒**（本机与公网一致）。19:21:16.6 内置同步升 moderation，19:21:17.0 迁移 0016 执行，19:21:17.3 0.16.1 启动。
  - 核验：核心 0.3.12，迁移 134，6 个启用插件 active、restarts 0，日志 ERROR 0、panic 0；sim 表、列、索引都已删除；#37 PG 内存参数（8g / 2GB / 6GB）、失败策略、codex 设置、审核配置（这台未配审核器，记录为 0）、账号协议设置前后一致。
  - cleanup：手动触发 33 毫秒完成，插件进程 VmRSS 约 41 MB。
  - 冒烟（临时密钥已删除）：`/v1/responses`、`/v1/chat/completions`、`/v1/messages` 非流式与流式 6 项 200 且已计费，原生 WS 两轮 `WS-SMOKE OK`；零预扣、零 503 billing busy，扣费流水链式闭合。
  - 流量（19:21–19:38 观察，含冒烟）：671 次请求，成功率 99.55%（升级前 1 小时 98.24%），5xx、429、overloaded、401 都是 0，只有 3 个 499 客户端取消；无自动停用。观察结束时插件进程 VmHWM 约 106 MB。
- **回退**：
  - 核心可只读预检回退到 0.3.11（无核心迁移），但插件只升不降，回退核心后 moderation 仍是 0.16.1。
  - moderation 回到 0.16.0 需要先手工补回迁移 0016 删掉的表和列（按 0015/0014 的定义），再 `POST /api/v1/plugins/moderation/upgrade {"version":"0.16.0"}`（未实测），否则 0.16.0 写记录和统计会失败；相似度数据已删除，不可恢复，只能整库恢复上面的备份（丢失备份后的新写入）。
  - 首选修复前进。
- 现场文件：server `~/rel0312/`、`~/sup2api-managed/stage/own-0.3.12/`、worktree `~/sup2api/release-0.3.12`；ec2pool `/opt/sup2api-gw/rel0312/`、`/opt/sup2api-gw/stage/own-0.3.12/`、worktree `/opt/sup2api-gw/src0312`。部署记录见共享目录 `thread56/deploy.md`。

本次发布包含的改动：

### moderation 0.16.1（讨论串 #56）：移除相似度拦截（含每天 04:00 cleanup 停用集重建导致的 OOM），迁移 0016 删除相似度表和列，精确缓存不变

- **删除相似拦截 / 相似缓存整个功能**（CONTRACTS §72.19）：`internal/moderation/sim` 包、`simblock.go`、请求路径上的相似匹配、条目写入、`sim.changed` 广播、复审纠正；**`cleanup` 任务不再重建停用 shingle 集**——0.16.0 每天把近 3 天最多 2 万条通过记录全文读进内存切 shingle，峰值 6–7 GB，导致 8 GB 生产机 OOM。`cleanup` 其余步骤（回填、观察名单到期、保留期清理）照旧，每一步和每个循环在任务超时（ctx 结束）时停止。
- **迁移 0016 删除相似度对象**（`0016_drop_sim.sql`，`IF EXISTS` 可重复执行，`lock_timeout = 10s`）：删表 `sim_entries`、`sim_negatives`、`sim_stop_shingles`；先删索引 `events_sim_hit_idx`、`events_sim_conflict_idx`，再删列 `events.sim_hit`/`sim_conflict`、`stats_hourly.sim_block`/`sim_review`/`sim_shadow`/`sim_conflict`。精确缓存相关的 `events.replayed`/`cached`、`config_state.cache_epoch`、`stats_hourly.replayed`/`cache_skipped` 以及绑定的 `sim_mode`（只写默认值）保留。
- **升级窗口风险（用户 2026-12-15 接受，违反 CONTRACTS §36 只增不删）**：核心在节点切换前执行迁移，之后仍在跑的 0.16.0 进程写记录（`sim_hit`/`sim_conflict`）、写小时统计（`sim_*`）、读记录列表和详情时会因列/表不存在而失败，持续到该节点切换到 0.16.1（正常为准备期内，约两分钟；某节点新版本起不来则一直失败）。请求本身的放行/拒绝不受影响，丢的是这段时间的审核记录和统计。发布注意：低峰发布，确认各节点都切到 0.16.1、没有回退到旧版本；回退 0.16.0 需先手工补回这些列。
- **旧配置兼容**：已存设置里的 `sim_enabled`、`sim_block_threshold` 等键读时忽略、保存时接受（0.16.0 控制台仍会带上），新控制台保存时丢弃；`PUT /bindings` 带 `sim_mode` 也忽略。
- **精确判决缓存不变**：`verdict_cache_days`、缓存重放（`match=exact`）、`cache_epoch`、清空缓存、今日 `exact_hits` 与 0.16.0 相同。
- **控制台**：删去设置页的相似拦截开关与阈值、审核方案的“相似拦截”列与编辑项、总开关旁的相似开关、概览的相似 KPI 与状态行、记录详情的相似命中与文本差异；精确命中的说明保留。

## 2026-12-14

### 核心 0.3.11 上 server 集群与 ec2pool：计费去热点（取消预扣、单语句记账、透支上限）与新增内置插件 modelcheck 0.1.0（`9f6efbfb1`；迁移 0134，改库，两边均按 primary-first-v1 发布；网关仍 0.1.141）

- **提交**：`9f6efbfb1`（完整 SHA `9f6efbfb103906d63e2cb29d92a9f92180720282`，`develop`，含 PR #43（讨论串 #49）与 PR #44（讨论串 #50）），GitHub Actions 12 项 CI 与本地全量门禁全部通过。讨论串 #51 发布。
- **二进制与插件包**：两台机器各自在本地从 `9f6efbfb1` 构建，`bin/sub2api` 的 sha256 都是 `9f5aee704b9a78f576cc5ff4749c004684100247e1a619d84c43e34c12358f02`，`bin/sub2api-plugin` 的 sha256 都是 `88a05c4927d075e90e329443caa02e02a616f665340218fa9001a808995397e0`，逐字节相同。schema-contract 由 `f47a2800a2f0cdf5840e08a03cd6835c6df4690aa3ee712bc4aa766268db2224`（0133）变为 `ff74a74e2ee90a607c881302f9d94298ee2548b05fbf37500a7956a6d6944ee4`（0134）。
  - 10 个版本未变的内置插件（`anthropic 0.6.1`、`dynweight 0.9.0`、`gemini 0.6.1`、`grok_build 0.3.2`、`mailer 0.3.0`、`moderation 0.16.0`、`newapi 0.3.0`、`openai 0.7.2`、`sub2api 0.3.0`、`typesafe 0.3.0`）逐字节复用已签名原包。
  - 新构建 `modelcheck-0.1.0.s2plugin`（列入 `install-only.txt`，预装并自动批准宿主权限但保持未启用）与 `codex-0.7.4.s2plugin`（两台机器线上此前已于 12-12 启用 `codex 0.7.6`，按内置插件只升不降规则保持 `0.7.6` active 不变）。
  - 17 个第一方包及线上 `codex 0.7.6` 离线生产模式校验全部 `HOST-VALIDATE-OK`。
- **server 集群**（`sup2api-1` + `sup2api-ccp`，北京时间 03:17–03:48）：
  - 升级前：两节点运行核心 `0.3.10`（revision 627）。
  - 备份：`~/sup2api-managed/backups/core-0.3.11-pre/before-0.3.11-20261213T191752Z.dump`（496,725,515 字节，`pg_restore --list` 934 条，sha256 `9dcb291f10830706f430ae668c679200453cd0b2f0eec75fb8c22b3709b74db5`）。
  - 清单 `b00238e1edc0fa4b55806b5a3f09b43710093623842c0c4d5e8ea8c895b0500f`（bundle `9ea8f58af661e0c71e8eabc2a052f6bc2217ef89e191ee5461a293491e0fdbb3`）。因含核心迁移 `0134_user_overdraft_limit.sql`，走 `primary-first-v1`（计划 `9a7563b35e2012d75731e38809cb0f67`，revision 627 → 629），本机 `3130` `/readyz` 中断 **8.5 秒**（03:25:30.9 → 03:25:39.4），公网 `api.prophey.ai` 中断 **8.6 秒**（03:25:33.6 → 03:25:42.2），停服时在途请求 0，计划窗口内无请求受损。
  - 核验：两节点均为核心 `0.3.11`，迁移 134 条（`users.overdraft_limit` 列与 `users_overdraft_limit_check` 已生效）；8 个启用插件全部 `active`（`restarts: 0`），`modelcheck 0.1.0` 为 `installed`（未启用，`approved`）；新核心启动后双节点日志均 `ERROR: 0`、`panic: 0`。失败策略（revision 10）、codex 设置（`native_websocket = true`）、计费设置、审核的设置、流程、审核器、渠道、绑定和名单前后一致，审核 `/test` 无害 pass、违规命中 high。
  - 冒烟：双节点 8 项流式/非流式冒烟全部 `200 billed`（临时密钥 183、184 已删，残留 0）。
  - 观察 21.5 分钟（03:26:18–03:47:50，排除冒烟）：真实请求 **456 次全部成功（100.00%）**，`5xx`、`503 billing busy`、`429`、`401`、`pending-failed`、自动禁用均为 `0`；升级后 `request_precharges` 零新增、零 `precharge:` 流水，469 条 `balance_ledger` 单语句扣费流水 100% 链式闭合且与 `user_balances.balance` 一致。
- **ec2pool**（单节点 `sup2api-gw-a`，北京时间 03:49–03:57）：
  - 升级前：核心 `0.3.8`（revision 62）。
  - 备份：`/opt/sup2api-gw/backups/sup2api-pre-0.3.11-20261213T195502Z.dump`（190,120,496 字节，115 个 TABLE DATA 条目，sha256 `e195a70044a2227af9666db373567dbf0d8b622e662d56999498fae2345e906b`）。
  - 清单 `7405d9cb2b09507bb995ce932baad2346fc83f0c615839492d7bfe31b31e8f31`（bundle `79a177c237b9390f2a70d2ee2ead04eda141276610fa7d473ed9480eae3efa3c`）。单节点策略 `primary-first-v1`（计划 `38ea517778991a3099b78b97e9ba3ca9`，revision 62 → 64），本机 `18080` `/readyz` 中断 **4.2 秒**（03:55:47.3 → 03:55:51.5），公网 `sslip` 中断 **4.4 秒**（03:55:47.1 → 03:55:51.5）。
  - 核验：核心 `0.3.11`，迁移到 134；6 个启用插件全部 `active`（`codex 0.7.6`、`openai 0.7.2` 等，`restarts: 0`），`modelcheck 0.1.0` 为 `installed`（未启用，`approved`）；自升级起 `ERROR: 0`、`panic: 0`。失败策略（revision 7）、codex 设置、审核设置、账号协议设置前后逐字节一致。PG 内存参数（#37：`/opt/sup2api/compose.override.yml` `8g`、`shared_buffers=2GB`、`effective_cache_size=6GB`，cgroup `memory.max=8589934592`、`memory.events max=0`）完好未变，`sup2api-pg-1` 未重建。
  - 冒烟：HTTP 6 项（`/v1/responses`、`/v1/chat/completions`、`/v1/messages` 非流式与流式）及原生 WebSocket `/v1/responses` 双轮连续对话（`WS-SMOKE OK`）全部 `200 billed`（`codex@0.7.6`），临时密钥均已删除（残留 0）；升级后零预扣、零 `503 billing is busy`，13 条新流水 100% 链式闭合且与实时余额一致。
- **回退**：迁移 0134 执行后，两台机器的只读回退预检均按设计拒绝直接回退到旧核心（blocker "target migration must start at the approved baseline schema"）。可选做法：
  1. 首选：修复前进，发 `0.3.12`。
  2. 停服，手工撤销迁移 0134（`ALTER TABLE users DROP COLUMN overdraft_limit; DELETE FROM schema_migrations WHERE id='0134_user_overdraft_limit.sql';`），再 `redeploy` 回旧清单（没有演练过，仅应急）。
  3. 停服后用上述部署前的 `pg_dump` 整库恢复，再回退旧清单（会丢失备份后写入的数据，仅作最后手段）。

本次发布包含的改动：

### 核心 0.3.11（讨论串 #50，PR #44）：计费去热点，取消预扣，缓存余额准入加透支上限，每个请求一条自动提交的记账语句（迁移 0134，改库，按 primary-first 发布；插件协议 4、Host API 11 不变）

- **不再预扣**（CONTRACTS §63.7、§165）：准入只读 Valkey 缓存的余额（未命中时 singleflight 读 PostgreSQL），条件 `余额 − 估算 > min_balance − 透支上限`；不写 `request_precharges` 和 `precharge:` 流水。用量行以 `pending` 写入后，由记账 worker 池每条执行一条自动提交的语句扣余额、写流水和事件；兜底 RetryPending 每个节点启动时一次，另由 River 集群任务每分钟一次。线上 user 1 的 503 "billing is busy" 不再出现，余额不足仍是 402。
- **透支上限**（CONTRACTS §25.8）：计费设置的 `max_overdraft_per_user`（默认 0，原来存在但没有生效）开始生效，控制台「系统设置 → 计费」可编辑“默认透支上限”；用户可单独设置 `overdraft_limit`（用户编辑弹窗“透支上限”，留空跟随全局）。准入读缓存，并发请求可能一起通过，余额最多被扣到 `min_balance − 透支上限 − 在途请求数 × 单次费用`。
- **配置**：新环境变量 `SUB2API_BILLING_WORKERS`（默认 `max(4, SUB2API_PG_MAX_CONNS/2)`）、`SUB2API_BILLING_QUEUE`（默认 10000）。要支撑 2 万 RPM（尤其 PG 往返 29ms 的节点）需要把 `SUB2API_PG_MAX_CONNS` 调到 24–32，属于生产改动，需用户单独点名。
- **控制台文案**：设置页里与预扣有关的说明改为“准入估算”。
- **上线前**：只读核对线上计费设置里是否存了 `max_overdraft_per_user`（如果是 5，上线后就会按 5 美元透支生效）。滚动期间旧核心留下的预扣过期后自动退回（最多 24 小时），下个版本删表。
- **压测**：`next/deploy/loadtest/`（pgbench 单行热点、k6 端到端、toxiproxy 注入 PG 延迟），方法与通过标准见其 README。

### 核心 0.3.11（讨论串 #49 块 A，PR #43）：账号探测宿主接口 `accounts.probe`（无迁移，可滚动；插件协议 4、Host API 11 不变）

- **高风险宿主权限 `accounts.probe`**（CONTRACTS §163，不带 scope）与三个宿主调用，供“模型检测”插件使用：`ListInspectableAccounts` 列出全部分组和账号及其原生对话协议（`openai.responses`、`openai.chat`、`anthropic.messages`、`gemini.generate`，经 `extra_protocols` 转换的不算）和不能探测的模型，不含凭证、设置、代理；`ProbeAccountModel` 只用账号原生声明并开放的对话协议、按网关的整条转发链路（模型映射、请求头与参数覆盖、环境变量、插件 `Execute` / `ExecuteStream`、账号代理、SSRF 守卫、`sub2api-codex-cli` 等传输桥）发一段诊断提示词并解码回答文本，不计费、不写使用记录、不改账号的上次测试和最近使用、不触发冷却；`SetInspectedAccountAutoState` 以 `"<插件 key>: "` 为原因前缀自动停用账号（遵守账号与全局的自动停用开关，不覆盖手动停用），清除时只解除这个前缀的自动停用。SDK `pluginsdk.ListInspectableAccounts` / `ProbeAccountModel` / `SetInspectedAccountAutoState`，控制台插件权限目录同步风险与中英文文案。

### modelcheck 0.1.0（讨论串 #49 块 B、C，PR #43）：新内置插件“模型检测”（需要核心的 `accounts.probe`；插件自己的迁移 `0001_init.sql`，核心无迁移，可滚动）

- **核对账号是否真是它声称的模型**（CONTRACTS §164）：只检测原生声明并开放 `openai.responses`、`openai.chat`、`anthropic.messages`、`gemini.generate` 的账号，经账号自己的整条转发链路（§163 `ProbeAccountModel`，不走转换协议）发挑战题；验证组件可插拔，首个是 Ikale 数字指纹（Dubias，本地计算），给出比例最高的模型、概率与 Top-3 候选，判定“指纹相符 / 指纹不符”。
- **三级规则**：单账号覆盖（自定义模型或豁免）优先，其次是分组规则（分组全部原生可用渠道，或勾选的特定渠道），多条分组规则的模型取并集，再与账号可检测的模型取交集。
- **平台内置定时器巡检**：关闭、每 6 / 12 / 24 小时、每 7 天或自定义 UTC Cron，注册为运行时集群任务 `plugin.modelcheck.periodic_verify`（“系统 → 定时任务”可见）；“立即检测”入队单次任务 `manual_verify`，按账号与模型去重，接口立即返回。可选“新纳入规则时自动首检一次”。
- **可选自动停用指纹不符账号**：开启后有模型指纹不符即自动停用账号，重测全部相符后自动解除（遵守账号与全局的自动停用开关，不覆盖手动停用）。
- **控制台**：侧栏“网关 → 模型检测”页（检测结果、检测配置两个标签页）；账号列表工具栏“指纹不符 N”筛选芯片、额度列 `✓ 指纹 3/3` / `✗ 指纹 2/4` / `? 指纹 0/3` 徽章（悬停看每个模型的最高概率模型与概率，同一页的行合并成一次请求）、行菜单与批量栏“立即检测模型”、账号详情“模型检测”标签页（单独配置本账号模型、立即检测本账号、单行重测）。控制台 mock 同步（`web/mock/modelcheck.ts`）。

### codex 0.7.4、openai 0.7.2（讨论串 #46）：默认模型加 gpt-6.3-astra（只改插件，无迁移，可滚动）

- **codex 0.7.4**（`hostCompat` 不变，PLUGIN-CODEX §41）：两种账号类型的默认模型最前面加 `gpt-6.3-astra`（OpenAI 2026-12 的新模型，官方价与 `gpt-6.2-astra` 相同），模型 profile 与 `gpt-6.2-astra` 相同。**openai 0.7.2**：API Key 账号的默认模型同样加在最前。已有账号的模型列表不变。
- ec2pool 已于 2026-12-12 手工配好 `gpt-6.3-astra` 的价格（OpenAI 官方价，标准档输入 $8、输出 $40、缓存读 $0.40、缓存写 $10，输入超过 272K 时 $16 / $60 / $0.80 / $20；`service_tier` 为 priority 或 fast 时 ×2），74 个在用 codex 账号的模型列表也已加上这个模型；server 未改。
- 上线：`openai 0.7.2` 已随本次 0.3.11 内置包在两台机器 active；`codex-0.7.4.s2plugin` 随 0.3.11 打包，但两台机器线上 12-12 已启用 `codex 0.7.6`，按只升不降保持 0.7.6。

## 2026-12-12

### codex 0.7.6、openai 0.7.2 上 ec2pool（零停机热升级）与核心 0.3.10 上 server 集群：修复原生 WebSocket 多轮 `RootTurnPool` 帧级优先级与增量续接，双集群 `codex`/`openai` 全部补齐 `gpt-6.3-astra`（`456670a29`；无迁移；两边均零中断；网关仍 0.1.141）

- **改动汇总**（`456670a29`，CONTRACTS §162，PLUGIN-CODEX §43）：
  - **codex 0.7.6 + `sub2api-codex-cli` 0.177.3**：修复原生 WebSocket 连接在 `ConnState` 中保留握手首帧 `x-codex-turn-metadata` 请求头导致后续帧被 `prewarm` 豁免绕过 `RootTurnPool` 或被改写回首轮 `turn_id` 的问题；`SessionPool::rewrite_outbound_request` 在有请求体时优先读取当前帧 JSON 的 `x-codex-turn-metadata` / `client_metadata`；`ConnState` 记录 `prewarm` 响应 ID 与当前活跃轮次逻辑 ID，使配额内（5 槽 / 10 分钟固定窗口）真实新 User Turn 按 `root_turn_id == turn_id` 正常分配新槽、仅溢出时借用活跃 `root_turn_id`（`turn_id != root_turn_id`），且无 `turn_id` 通用客户端的增量工具续接帧沿用同轮 ID 零额外占槽。
- **ec2pool**（北京时间 19:57–20:02，零停机双插件热升级）：
  - 构建与验证（`stage/codex-0.7.6/`）：Linux 98 条 Rust 单测、静态 TLS 检查、真实 PostgreSQL 16 端到端 `TestCodexEndToEndWireAlignment` 全部通过；`codex-0.7.6.s2plugin`（`a5b627aabf7eb32f6c2851bdf64e61116096aebba18a76a90ec9b3eedb8ac30b`）与 `openai-0.7.2.s2plugin`（`7dcd0afd157963cf7c8b5541f40465a31430a341cc2fe0424c313b618d2eec86`）由 `sup2api-ec2pool-2026` 签名并通过线上 `trust.pub` 校验。
  - 热升级与模型核验：上传并发起 `codex 0.7.5 → 0.7.6`（rollout 68）与 `openai 0.7.1 → 0.7.2`（rollout 69），核心 `0.3.8` **中断 0 秒**，两个插件均为 `active`/`ready`、`restarts: 0`；`/account-types` 中 `codex_device`、`codex_oauth` 与 `openai` `apikey` 默认模型首位均为 `gpt-6.3-astra`（75/75 个存量 codex 账号与 `model_prices` 均已包含 `gpt-6.3-astra`）；`gpt-6.3-astra` HTTP `/v1/responses` 与原生 WebSocket `/v1/responses` 双轮连续对话（`previous_response_id`）实测全部 `200 completed`（临时密钥已删，`ERROR: 0`）。
- **server 集群**（北京时间 19:58–20:01，`rolling-v1` 零中断滚动升级）：
  - 构建（`stage/own-0.3.10/`）：`bin/sub2api` sha256 `49b71d603f1dd563bdaa747b83e1c81e8eb9967ea754d7e79ccfd85783f7a596`，10 个未变内置包（含 `openai-0.7.2`）逐字节复用 0.3.9 原包，新编 `codex-0.7.6.s2plugin`（`05038a72…f3293`），16 个第一方包生产模式离线校验全部 `HOST-VALIDATE-OK`。清单 `c534ace326866b81882da17b5524cea3df91245d0cfce46d32ff052ce90ffe8c`（bundle `2f412d33bcae5952249aa1e9a1064321d455543b51760dc74f2dd03804adb146`）。
  - 上线与核验（`~/rel0310/`）：预检 `rolling-v1` 无阻断（`expected_revision: 625`），计划 `ad9b6b04adec54e35f9fc4b304a00e3a`（19:58:34 → 20:00:14，先 `sup2api-ccp` 后 `sup2api-1`，revision 625 → 627），本机 `3130` 与公网 `api.prophey.ai` `/readyz` 全程 200 **中断 0 秒**。两节点核心 `0.3.10`、8 个启用插件全部 `active`（`codex 0.7.6`、`openai 0.7.2` 均含 `gpt-6.3-astra` 默认模型，`model_prices` 已配好 `gpt-6.3-astra`，`restarts: 0`），双节点冒烟 `200 billed`，临时密钥已删（`ERROR: 0`、`panic: 0`）。

### codex 0.7.5 上 ec2pool（零停机热升级）与核心 0.3.9 上 server 集群：对齐官方 `codex-rs` `rust-v0.177.3`、默认模型加 `gpt-6.3-astra`、ec2pool 存量账号全局 User-Agent 同步（`ee6d40074`；无迁移；两边均零中断；网关仍 0.1.141）

- **改动汇总**（`ee6d40074`，基于 `main` `89298aab6`）：
  - **codex 0.7.5 + `sub2api-codex-cli` 0.177.3**（`hostCompat` 不变 `>=0.3.5 <0.4.0`，CONTRACTS §162，PLUGIN-CODEX §42）：同步对齐官方最新稳定版 `rust-v0.177.3`，出站 `version` 头与默认交互 TUI 身份升为 `codex-tui/0.177.3 (…) … (codex-tui; 0.177.3)`（前端预设同步输出 `0.177.3` 并兼容识别 `0.172.0`–`0.175.0` 已存预设）；`Cargo.lock` 同步 `zstd-sys` 至 `2.2.0+zstd.1.6.0`（`libzstd 1.6.0`）；设备码申请拒绝含控制字符的 `user_code`。
  - **codex 0.7.4、openai 0.7.2**（讨论串 #46，PLUGIN-CODEX §41）：两种 codex 账号类型与 openai API Key 账号类型的默认模型列表最前面加上 `gpt-6.3-astra`（ec2pool 已手工配好 `gpt-6.3-astra` 表达式价格并为存量 codex 账号补齐该模型）。
  - **核心 0.3.9**（server 集群）：工具链升级至 Go 1.27.5（当时 `golang.org/x/net` 仍是 v0.60.0；v0.64.0 修复 GO-2026-7051，见“未发布”），无数据库迁移（schema 仍为 `f47a2800…2224`）。
- **ec2pool**（北京时间 19:20–19:27，零停机插件热升级 + 全局 User-Agent 更新 + 按快照恢复账号）：
  - 构建与验证（`stage/codex-0.7.5/`）：`codex-0.7.5.s2plugin`（`2febfe7113a2da980180193ec8f1cc6ed54ff1bf6ced85212229e3e44fc686d1`，由 `sup2api-ec2pool-2026` 签名并通过线上 `trust.pub` 校验）、静态 TLS 检查、`released-check` 及真实 PostgreSQL 16 端到端集成测试 `TestCodexEndToEndWireAlignment` 全部通过。
  - 热升级：经管理 API 上传并发起 `POST /api/v1/plugins/codex/upgrade {"version":"0.7.5"}`（rollout 67），核心 `0.3.8` 不重启、**中断 0 秒**，`codex` 平滑切换至 `0.7.5`（`ready`、`restarts: 0`）。
  - 存量账号 User-Agent 更新与恢复：75 个存量 codex 账号自身 `credentials.user_agent` 均为空，由插件设置统一控制；备份旧设置（`/opt/sup2api-gw/rel047/codex-settings-before-20261212T112425Z.json`）后，将全局设置从 `codex_cli_rs/0.173.0 (Ubuntu 24.04; x86_64) xterm-256color` 更新为 `codex-tui/0.177.3 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.177.3)`；账号测试与 `/v1/responses`（非流式/流式）、`/v1/chat/completions` 冒烟全部 `200 OK`（临时密钥已删），随后按 `rel047/accounts-before-20261212T101405Z.json` 快照恢复全部 51 个原 `active` 账号在线（`ERROR: 0`、`panic: 0`）。
- **server 集群**（北京时间 19:28–19:30，`rolling-v1` 零中断滚动升级）：
  - 构建（`stage/own-0.3.9/`，worktree `~/sup2api/release-codex-0.7.5`）：`bin/sub2api` sha256 `419d5b61fd574d89711305da0f0c4bfcbb4d03e3c03a21f6fb4ab0c285a935fe`，9 个未变内置包逐字节复用 0.3.8 原包，新编 `codex-0.7.5.s2plugin` 与 `openai-0.7.2.s2plugin`，16 个第一方包生产模式离线校验全部 `HOST-VALIDATE-OK`。清单 `3a4d281b646531c9d7c5ae6b4a6f66b2c1c54fe3b3f35e094619eec8d544be94`（bundle `c43a599d…f7042b`）。
  - 上线与核验（`~/rel039/`）：预检 `rolling-v1` 无阻断（`expected_revision: 623`），计划 `5b73b933d6ec368878ab650dc8b9ba5c`（19:28:24 → 19:29:17，先 `sup2api-ccp` 后 `sup2api-1`，revision 623 → 625），`ovh 3130` 与 `api.prophey.ai` `/readyz` 全程 200 **中断 0 秒**。两节点核心 `0.3.9`、全部 8 个启用插件 `active`（`codex 0.7.5`、`openai 0.7.2` 自动热切换，`restarts: 0`），两节点日志均 `ERROR: 0`、`panic: 0`；失败策略、codex 设置前后逐字节一致，Gemini 双节点冒烟 `200 billed`，临时密钥已删。

## 2026-12-10

### 核心 0.3.8 上 ec2pool 与 server 集群：codex 0.7.3 对齐官方 0.175.0、固定窗口 User Turn 配额放行与 529 过载粘性淘汰（`1b3b88966`；无迁移；ec2pool 单节点 primary-first、server 双节点零停机 rolling-v1；网关仍 0.1.141）

- **提交**：`1b3b88966`（`main`），GitHub Actions 12 项 CI 全部通过，`plugin-codex-v0.7.3` 已由发布工作流打包发布。两台机器各自构建，`bin/sub2api` 的 sha256 都是 `f76eb5f91ea98772adb197a9c874de9fcb0d3c4ea2b446cfdeb0067928b4fd2d`，`bin/sub2api-plugin` 的 sha256 都是 `2d55090f0efaa89a4b7365bfdfbf504c12554ced03e161cfba78c2285419076d`，逐字节相同。比对结果：只有核心两个二进制和 codex 0.7.2 → 0.7.3 有变化，其余 10 个内置插件逐字节复用 0.3.7 已签名原包；16 个第一方包生产模式离线校验全部 `HOST-VALIDATE-OK`。
- **ec2pool**（北京时间 13:17–13:39）：
  - 备份：`/opt/sup2api-gw/backups/sup2api-pre-0.3.8-20261210T052345Z.dump`（159,305,535 字节，sha256 `828aaa0c…0f388`）。
  - 清单 `8f84e60ca7ca32c2f4cb87a44322f3a8452bc1127f4f970bf5f8d9226e40e445`（bundle `a4d09ada…ad60a`）。单节点策略 `primary-first-v1`（计划 `d9b62b33bd5a984fb065aa6739d7c922`，revision 60 → 62），`/readyz` 中断 **4.0 秒**（13:25:22.8 → 13:25:26.8）。
  - 核验：迁移仍 133；6 个启用插件 active（`codex` 已自动热切换至 `0.7.3`），`restarts: 0`；自升级起 `ERROR: 0`、`panic: 0`。失败策略、审核设置、codex 设置（`native_websocket = true`）、账号协议设置前后逐字节一致。
  - 冒烟：HTTP 4 项（`/v1/responses` 与 `/v1/chat/completions` 非流式/流式）全部 `200 billed`（`codex@0.7.3`）；原生 WebSocket `/v1/responses` 双轮连续对话（`WS-SMOKE OK`，2 个 turn 均 `response.completed` 并以 `codex@0.7.3` 计费），临时密钥均已删除（残留 0）。
- **server 集群**（北京时间 13:17–13:39）：
  - 备份：`~/sup2api-managed/backups/core-0.3.8-pre/before-0.3.8-20261210T052528Z.dump`（336,626,683 字节，sha256 `86807f72…2ab8`）。
  - 清单 `6a6ead3d59f1727b132363288c64ec436d9cf63965862f9f3b7de3be11a517b8`（bundle `666c8a62…7ae84`）。无迁移走 `rolling-v1`（计划 `fa046f4b6607ff3bdfa02e9cfbd850ff`，revision 621 → 623，先 `sup2api-ccp` 后 `sup2api-1`），本机 `3130` 与公网 `api.prophey.ai` `/readyz` **全程 200 零中断**。
  - 核验：`sup2api-1` 与 `sup2api-ccp` 均为核心 `0.3.8`，8 个启用插件全部 active（`codex` 自动热切换为 `0.7.3`），`restarts: 0`；两节点日志均 `ERROR: 0`、`panic: 0`。失败策略（revision 9）、codex 设置、审核的设置、流程、审核器、渠道、绑定和名单前后一致，审核 `/test` 无害 pass、违规命中 high。双节点冒烟计费正常，临时密钥已删（残留 0）。

本次发布包含的改动：

### 核心 0.3.8 与 codex 0.7.3：对齐官方 0.175.0、固定窗口 User Turn 配额放行与 529 过载粘性淘汰（无迁移，可滚动；插件协议 4、Host API 11 不变）

- **codex 0.7.3 + `sub2api-codex-cli` 0.175.0**（`hostCompat` `>=0.3.5 <0.4.0`，CONTRACTS §162，PLUGIN-CODEX §40）：
  - 对齐官方 `codex-rs` `rust-v0.175.0`：默认交互 TUI 身份升级为 `codex-tui/0.175.0 (…) … (codex-tui; 0.175.0)`（兼容识别 `0.172.0`–`0.174.0` 历史预设），HTTP 与原生 WebSocket `/responses` 按官方 `add_responses_installation_id` 位置补齐 `x-codex-installation-id` 请求头，并剥离 `x-codex-turn-metadata` 中仅属本地 MCP 的 `codex_version`。
  - 修复真实 User Turn 推进与固定窗口配额轮换：`RootTurnPool` 改为固定 10 分钟配额窗口（`expires_at = created_at + turn_ttl`，突发借用绝不续期，WebSocket `prewarm` 与无根 `memory` 请求豁免入池），配额内真实根用户轮次保持官方 `root_turn_id == turn_id` 并随新用户提问正常推进新槽位；`SessionSlotPool` 仅主绑定会话命中续期（加 `3 × ttl` 硬上限），池化时同步重算 `input[]` 的 `at_<uuidv5>`、`msg_<uuidv5>`、客户端 UUIDv7 条目时间戳与 `passthrough.turn_id`。
  - 修复 `529 server_is_overloaded` 过载副本粘性钉死：新用户轮次主动剥离下游残留 `x-codex-turn-state`，HTTP 非 2xx、WebSocket 握手失败及流内 `error` / `response.failed` 同时淘汰 `x-codex-turn-state` 与负载均衡粘性 Cookie（`__oailb`、`__cflb`，保留 `__cf_bm`）；轮次扫描跳过 `<time_reminder>`、`<turn_aborted>`、`<system-reminder>` 等合成块并识别 `compaction` 同轮续接。

## 2026-12-09

### 核心 0.3.7 上 ec2pool 与 server 集群：codex 0.7.2、安全低危修复、统计超时修复（`e17c7e005`；迁移 0133，只加 `NOT VALID` 约束；两边都是 primary-first；网关仍 0.1.141）

- **提交**：`e17c7e005`，分支 t42-int，由 develop `986a4d1a8`（PR #38）加上 PR #36、PR #37 合成，CI 全部通过。两台机器各自构建，`bin/sub2api` 的 sha256 都是 `524348348034dc571daecd803caa0ec6c361d1d90a99693903bd81d3ad03b47a`，逐字节相同。比对结果：只有核心两个二进制和 codex 0.7.1 → 0.7.2 有变化，其余内置插件复用 0.3.6 的已签名原包。核心升级完成后，codex 0.7.2 直接就是 active。
- **ec2pool**（北京时间 18:05–21:11）：
  - 备份：`/opt/sup2api-gw/backups/sup2api-pre-0.3.7-20261209T100532Z.dump`，sha256 `c2d8ff58…d5ea`。
  - 清单 `2aa16ebd91ea9bd91fd92eee060834d4130502032290d7c68304a3e633ef9a10`。策略 primary-first-v1，`/readyz` 中断约 **4.1 秒**。
  - 核验：迁移到 133；6 个插件 active，restarts 0；ERROR 0、panic 0。失败策略、审核设置、codex 设置、账号协议设置前后逐字节一致。PG 内存参数（2GB / 6GB / 8g）还在，pg 容器没有重建。
  - 冒烟：HTTP 4 项都是 200，计费正常。原生 WS 5 轮中 2 轮全部完成，其余轮次有个别 turn 被上游返回 overloaded。
  - 观察约 3 小时（排除冒烟）：4584 次请求，成功率 98.71%（升级前 1 小时为 98.37%）。没有 401、429，没有自动禁用。
- **server 集群**（北京时间 21:14–21:40）：
  - 备份：`~/sup2api-managed/backups/core-0.3.7-pre/before-0.3.7-20261209T131405Z.dump`，sha256 `b69a7d0c…5a2d`。
  - 清单 `78014b7825f990878d20c72ac2d953628873f1fd8c94913dee54c33ef506eb6f`。因为有迁移，服务端不提供 rolling，改走 primary-first-v1（revision 619 → 621），`/readyz` 中断约 **8.7 秒**（公网 7.7 秒），停服时在途请求为 0。
  - 核验：两节点都是 0.3.7；8 个插件 active，restarts 0。失败策略（revision 9）、codex 设置、审核的设置、流程、审核器、渠道、绑定（账号 129 mode=pre）和名单前后一致。审核 `/test` 结果符合预期：无害文本 pass，违规文本命中 high。
  - 日志：sup2api-1 在计划停旧核心时有 1 条一次性 ERROR（PeriodicJobEnqueuer context canceled）；新核心启动后 ERROR 0、panic 0。
  - 冒烟 8 个请求全部 200 并已计费。观察约 20 分钟，流量很少，只有 1 个上游 Google TPM 配额 429，与升级无关。
- **回退**：迁移 133 执行后，updater 拒绝直接回退到 0.3.6（"target migration must start at the approved baseline schema"）。可选做法：
  1. 首选：修复后发更高的版本。
  2. 停服，删掉约束 `redeem_codes_value_positive` 和 schema_migrations 里的 0133 行，再回到 0.3.6（没有演练过）。
  3. 停服后用部署前的备份整库恢复，会丢失升级后的数据。
- 记录见共享目录 `thread42/deploy-ec2pool-0.3.7.md`、`thread42/deploy-server-0.3.7.md`。

本次发布包含的改动：

### 核心 0.3.7（控制台）与 codex 0.7.2（讨论串 #41，PR #38）：用了重置次数后自动关闭详情、刷新账号行（无迁移，可滚动；插件协议 4、Host API 11、界面包 4.3.0 不变）

- **控制台：插件详情标签页可以通知账号已变**（CONTRACTS §160.1、§91b.2）：`account.detail.tabs` 的组件 emit `changed` 后，控制台关闭账号详情并重新加载账号列表，行上的状态与用量马上更新，不用再刷新整页。老控制台忽略这个事件。核心的版本号在发布时确定（随下一个核心发布生效）。
- **codex 0.7.2**（`hostCompat` 不变，`>=0.3.5 <0.4.0`；CONTRACTS §160.2，PLUGIN-CODEX §39）：用了重置次数后，重置页提示结果后 emit `changed`，详情关闭、这一行刷新为启用和新的用量；拒绝或出错时不关闭。consume 后的用量查询读到账号仍停用时（上游还没更新，或核心的查询租约被占用、返回了旧快照），等 1.5 秒、3 秒各再查一次，由新读数决定是否解除，窗口仍满时照旧不解除；修复了线上“重置已生效，但账号仍处于停用”的误报。
- 部署：codex 0.7.2 可单独升级（再读用量在旧核心上同样生效）；关闭详情、刷新行要等带这次控制台改动的核心。

### 核心 0.3.7（讨论串 #36，PR #37）：安全审计低危项 L-2、L-3、L-4、L-5、L-7、L-9 修复（迁移 0133，只加 `NOT VALID` 约束；改库，走 primary-first；插件协议 4、Host API 11 不变）

- **使用记录退款校验对象**（CONTRACTS §161.1）：`POST /usage/:id/refund` 要求调用者能调该记录所属用户的余额（与调余额同一规则），admin 不能再给自己名下的记录退款；每次退款写审计 `usage.refund`。
- **管理员调余额**（CONTRACTS §161.2）：备注必填（≤ 200 字符），必须带 `Idempotency-Key`（≤ 64 字符，不带回 400）；扣款不能扣成负数（在余额行锁内判断，恰好扣到 0 允许），加款单笔 ≤ 100000，结果超出 numeric(20,8) 时回 400 而不是 500；同一事务写审计 `balance.adjust`（操作人、目标、金额、方向、备注、IP）。控制台“调整余额”弹窗的备注改为必填。直接调用这个接口的脚本要补上备注和 `Idempotency-Key`。
- **最低余额**（CONTRACTS §161.3）：`min_balance` 必须 ≥ 0、至多 8 位小数。
- **兑换码面值**（CONTRACTS §161.4）：面值不在 (0, 100000] 内的码（只可能是 0126 从 payment 插件复制来的旧码）兑换时按无效码处理，码保持未使用，记 WARN 日志（含码 id）。迁移 0133 给 `redeem_codes` 加 `CHECK (value > 0) NOT VALID`，历史数据不会让升级失败；升级前后可用 `SELECT id, value FROM redeem_codes WHERE value <= 0 OR value > 100000` 只读核对。
- **控制台请求体上限**（CONTRACTS §161.5）：`BindJSON` / `BindStrictJSON` 最多读 1 MiB，超出回 413 `payload_too_large`；`/me/redeem` 超过 128 字节的输入先限流、再按无效码处理并计入失败，不再规范化。

### 核心 0.3.7（讨论串 #37，PR #36）：控制台统计查询超时放宽；单机部署的 PG 内存参数可配（无迁移）

- `usage/stats.go`：控制台的直接统计查询（自己的概览和汇总，不缓存）超时从 5 秒放宽到 15 秒，避免冷缓存时整页统计一起超时；实时数字每隔几秒轮询一次，仍保持 5 秒。
- `next/deploy/single/compose.yml`：PG 的 `mem_limit` 默认值从 1g 改为 2g，`shared_buffers` 默认 512MB，`effective_cache_size` 默认 1536MB，三项都可以在 `.env` 里用 `PG_MEM_LIMIT`、`PG_SHARED_BUFFERS`、`PG_EFFECTIVE_CACHE_SIZE` 调整。线上 ec2pool 用的是 `compose.override.yml` 里的 pg 段（#37 调整），这次部署没有改动它。

## 2026-12-08

### 核心 0.3.6 上 server 集群：moderation 0.16.0（`f30b57a28`；核心无迁移，插件迁移 0014、0015 只加不删；rolling-v1，零中断；网关仍 0.1.141）

- **构建**：在 server 本机 `~/sup2api-managed/stage/own-0.3.6/` 构建（worktree `~/sup2api/release-0.3.6`，HEAD `f30b57a28`，PR #34 的 CI 全部通过），插件密钥 `sup2api-plugins-2026`。BUILD-OK 用时 135 秒，schema 前后都是 `b22857ce…`。
  - 清单 `d6a7b64c1f198aa1c25c18388b8a352977e626e2be10adf74ef4582be9fa5f38`：release_id core-v0.3.6，strategy rolling，Host API 11，只打 linux/amd64。bundle 为 `bbcc5e6f3a2968b926936b6387dae6706978103e5627892069fdb8a69717a655`。
  - 核心 `sub2api` `a11e5dbec857dae126dc88238eea03635e24e9fc870876440f58763f5499410b`，与 ec2pool 的构建逐字节相同。
  - `moderation-0.16.0.s2plugin` `91b9fb0fe48e5283dc8f20547dd5e307932f51c22d0b32cfd04361480d29d4a8`。其余 10 个内置包（含 codex 0.7.1、grok_build 0.3.2）换成 0.3.5 bundle 里的已签名原包。逐文件比对：只有核心两个二进制和 moderation 有变化。连同 5 个商店包共 16 个包，离线生产模式校验全部通过。
- **备份**：`~/sup2api-managed/backups/core-0.3.6-pre/before-0.3.6-20261207T171906Z.dump`，343MB，sha256 `f7928196…322a`。
- **窗口**（北京时间）：
  - 01:22:46 import，预检 rolling-v1，blockers 为空，expected_revision 617。
  - 01:22:53 创建计划：sup2api-ccp 在 01:23:08–01:23:41 完成 yield → stop → start → admit → resume；sup2api-1 在 01:23:42–01:23:50 完成；01:23:51.7 completed。
  - `127.0.0.1:3130` 和 `api.prophey.ai` 的 `/readyz` 每 0.25 秒探测一次，全程 200，**中断 0 秒**。revision 617 → 619。
  - 01:24:04–01:24:07 内置升级把 moderation 从 0.15.0 升到 0.16.0，执行插件迁移 0014_binding_mode、0015_sim_index，并完成一次性转换。
- **审核核验**：
  - 旧 mode=enforce，按设计推出有效总开关 enabled=true；存储的设置没有被改写。
  - 唯一的绑定（流程 #2 → 账号 129）变为 mode=pre、sim_mode=off、sample_rate=100。`binding_mode_converted`、`jev_defaults_copied` 已写入，config_version 41 → 42，两节点快照一致。
  - 全局 `sim_enabled` 保持关闭，没有开影子。审核器和渠道配置前后相同。
  - `POST /test`（流程 #2，不落库）：无害文本 pass；明显违规文本 hit / high，refused。第 2 级 Haiku 审核器对极端文本不给判定（no_verdict），这是原有行为，由第 1 级 Jev 定案。
  - 绑定账号 129 已停用，升级后没有真实审核流量。
- **核验**：两节点核心 0.3.6，8 个启用插件 active，restarts 0。日志 ERROR 0、panic 0。“失败策略”升级前、升级后、观察结束时三次导出逐字节一致。
  - ccp 有 1 条一次性 WARN：迁移改表后，`config.changed` 广播遇到 “cached plan must not change result type”，之后已自愈。
  - 两节点各有 1 条退役设置键提示，属预期。
- **冒烟**（临时 key 已删除）：分组 9 `/v1/messages` 非流式与流式、分组 19 `generateContent` 与 `streamGenerateContent`，经公网（落到 ccp）和本机 3130（落到 sup2api-1）各发一次。8 个请求都返回 200 并已计费。
- **流量**（01:23:52–01:45:40 观察）：13 次请求（含 8 次冒烟），5xx、429、overloaded、401、499 都是 0，没有自动禁用。唯一的失败是 1 个上游 400 “Invalid thought signature.”。
- **回退**：
  - 只读预检回退到 0.3.5（清单 `2618475525cf0c875253b7badf5fefa5c69793c6272eb140c8bc5519e2c8eed4`）：rolling-v1，blockers 为空，因为 moderation 0.16.0 的 `hostCompat` 也允许 0.3.5。
  - 插件只升不降。需要时先手动降级：`POST /api/v1/plugins/moderation/upgrade {"version":"0.15.0"}`（没有实测）。0014、0015 只加不删，0.15.0 会忽略新列和新表；降级后封禁钩子会恢复，绑定上的工作方式不再生效。
- 现场文件在 server `~/rel036/`，副本在共享目录 `thread33/server-036/`，记录见 `thread33/deploy-server-0.3.6.md`。

### 核心 0.3.6 上 ec2pool：moderation 0.16.0（`f30b57a28`；核心无迁移，插件迁移 0014、0015 只加不删；primary-first；网关仍 0.1.141）

- **构建**：在 ec2pool 本机 `stage/own-0.3.6/` 构建（worktree `src036`，HEAD `f30b57a28`），插件密钥 `sup2api-ec2pool-2026`。BUILD-OK 用时 182 秒，schema 不变。
  - 清单 `3a12dcd5ca729c56dab76202716605fe5babb4570f22820f8b490e221fb793b7`：release_id core-v0.3.6，strategy rolling，Host API 11。只有 amd64 bundle，为 `870042228025c908d01eaaf6d7b2a41694f3b806663558ce807730840a85780c`。
  - 核心 `sub2api` `a11e5dbe…`，与 server 相同。
  - `moderation-0.16.0.s2plugin` `f320309e291a98d1c5cfe5473bce670ba0acdd11ec69e4aeaef98994c83aa1a2`，用本机密钥签名。其余 10 个内置包与 0.3.5 逐个相同；16 个包离线生产模式校验全部通过。
- **窗口**（北京时间）：
  - server 观察结束后，01:45:50 做 pg_dump：`/opt/sup2api-gw/backups/sup2api-pre-0.3.6-20261207T174550Z.dump`，137MB，sha256 `16c4fd6d…df3c`。
  - 01:46:12 import，预检 primary-first-v1，blockers 为空，expected_revision 56。
  - 01:46:18.8 创建计划。`/readyz` 在 01:46:24.3 变成 503，01:46:28.3 恢复，**中断约 4.0 秒**（本机和公网一致）。
  - 01:46:36 moderation 0.15.0 → 0.16.0，插件迁移 0014、0015 已执行。
- **核验**：核心 0.3.6，迁移 132 条，6 个启用插件 active，restarts 0。日志 ERROR 0、panic 0。失败策略、codex 设置（`native_websocket` 仍为 true）、74 个账号的协议设置，前后逐字节一致。
  - 这台没有配置审核：设置为空，没有流程和绑定。升级后 enabled=false、sim_enabled=false，两个转换标记已写入，新列和新表都在。
- **冒烟**（临时 key 已删除）：`/v1/responses` 和 `/v1/chat/completions` 的非流式与流式都返回 200 并已计费（codex@0.7.1）；`/v1/messages` 返回 404 no_account，与以前相同。
  - 原生 WS 4 轮，握手都是 101，protocol 和 upstream_protocol 都是 `openai.responses_ws`。第 3、4 轮全部完成。第 1、2 轮各有 1 个 turn 是上游对账号 56、60 返回 “Our servers are currently overloaded”（502，不计费），是上游的回答，codex 包没有变化。
- **流量**（01:46:29–02:07:52 观察，排除冒烟 key）：456 次请求，成功率 99.56%（升级前 1 小时 99.33%）。2 个 502 是 codex-cli 经代理时的传输错误，属既有噪声。429、overloaded、401、499 都是 0，没有自动禁用。
- **回退**：
  - 只读预检回退到 0.3.5（清单 `95bdd587…`）：primary-first-v1，blockers 为空。
  - moderation 只升不降，需要时手动降到 0.15.0（同上）。
  - 数据库不用回退；需要整库恢复时用上面的 pg_dump。
- 现场文件在 ec2pool `/opt/sup2api-gw/rel036/`，副本在共享目录 `thread33/ec2pool-036/`，记录见 `thread33/deploy-ec2pool-0.3.6.md`。

本次发布包含的改动（讨论串 #33，PR #34）：

### moderation 0.16.0（讨论串 #33）：审核方案决定前置拦截或后置观察，去掉封禁，相似拦截（迁移 0014、0015，只加不删，可滚动；核心不变，`hostCompat` 仍 `>=0.3.0 <0.4.0`）

- **两种工作方式由绑定决定**（CONTRACTS §72.18.1）：绑定（审核方案）新增 `mode`（`pre` 前置拦截 / `post` 后置观察）、`sim_mode`（相似拦截档位，本版只存取）、`sample_rate`（后置抽样比例，从流程移来）。全局 `mode` 由总开关 `enabled` 取代。新版本启动时一次性转换：旧 `mode = enforce` 的部署把所有绑定改为 `pre`；流程 spec 里的抽样比例回填到绑定；设置里的 Jev 默认题集写进没有题集的 Jev / llm_questions 审核器。
- **去掉封禁、锁定名单和观察级别**（§72.18.2）：删除 `ban` 钩子、自动封禁、升级、allowlist / blocklist 与观察级别；观察名单只记录。表保留，`block_subjects` 继续作按用户的行锁。
- **流程保存即生效**（§72.18.3）：没有草稿与发布，spec 变化即新版本，可回滚；新保存的流程最多 4 级 × 4 个审核器、只能任一命中、不能有兜底级，存量的 all / at_least / 兜底级照原样运行并标注 `legacy`；流程模拟并入 `POST /test`（可按分组 / 账号匹配方案）；`llm_questions` 审核器不再新建。
- **设置收敛**（§72.18.4）：新增 `enabled`、`other_retention_days`、`sim_*`；`hit_replay`、`input_overflow`、`cache_entries`、`error_text_max_chars`、`record_overturned`、`record_errors`、`record_pass_input_message`、`pass_retention_days`、`overturned/error_retention_days`、`escalate_*`、`ban_*`、`jev_default_set` 退役（行为固定或折算）。控制台保存设置时保留 `mode` 给 0.15 节点。
- **接口**（§72.18.5）：删除 `/blocks`、`/watchlist/:id/lock`、`/flows/:id/publish`、`/flows/:id/simulate`、`/flows/:id/groups`、`/import`；`/bindings`、`FlowView`、`/status`、观察名单的字段随之变化。控制台只做了必要的最小改动（删封禁页、锁定名单、级别与导入；流程页经 `host.ts` 适配新接口），界面改版另做。
- **相似拦截**（§72.19，默认关闭）：与审核器判过的命中高度相似的内容按绑定的 `sim_mode` 处理——`shadow` 只记录本来会做的动作，`enforce` 直接拦截（前置拒绝，后置记为命中，不调审核器、不算新违规）或进复审带（照常送审，审核器放行时记录标“相似冲突”）。精确放行过的段不会被相似拦截；相似拦截的结果不再产生条目。条目存 PG（迁移 0015 新表 `sim_entries`、`sim_negatives`、`sim_stop_shingles`），各节点内存索引经广播 `sim.changed` 与轮询同步；复审误拦会降级来源条目并记负例，确认会升为强条目；`cleanup` 每天重建停用 shingle 表。记录加 `match`（exact / similar / auditor）、`sim_action`、`sim_conflict`（可筛选），详情加 `sim`、`sim_source`；`/status` 的今日计数加 `exact_hits`、`sim_blocked`、`sim_review`、`sim_shadow`、`sim_conflict`。
- 滚动与回退（§72.18.6）：0.15 节点在滚动期间按旧方式处理；回退到 0.15 时按绑定的工作方式和抽样比例不再生效。

## 2026-12-07

### 核心 0.3.5 上 server 集群与 ec2pool：codex 0.7.1、grok_build 0.3.2（讨论串分支 `thread/32-codex-100` 的 `1eacdd1c0`，之后经 PR #32 合进 develop（`01642b108`）；无迁移；server 双节点 rolling-v1 零中断，ec2pool 单节点 primary-first 约 4.1 秒；网关仍 0.1.141）

- 这一节和下面的 0.3.4 当时只写在“未发布”里（标为开发中），发布后没有移过来，2026-12-17 补记；细节见共享目录 `thread32/deploy-server-0.3.5.md`、`thread32/deploy-ec2pool-0.3.5.md`。
- **server**（北京时间 18:51:10–18:52:05）：0.3.4 → 0.3.5，清单 `2618475525cf0c875253b7badf5fefa5c69793c6272eb140c8bc5519e2c8eed4`，`/readyz` 全程 200。内置升级把 codex 升到 0.7.1、grok_build 升到 0.3.2，其余 9 个内置包复用 0.3.4 bundle 的原包。server 没有 codex、grok 账号，额度刷新在 ec2pool 上验证。
- **ec2pool**：primary-first，`/readyz` 中断约 4.1 秒，清单 `95bdd5873094fa25417fecc8a04cc0fc3aac7f6e8f36f9ff838eacb3dff1ea31`（本机密钥签名）；控制台强制刷新额度会真的查上游 `wham/usage` 并写入快照。
- **回退**：无迁移；先把 codex 降回 0.7.0、grok_build 降回 0.3.1（插件只升不降，只回退核心不会降插件），再用 0.3.4 清单建反向计划。

本次发布包含的改动：

### 核心 0.3.5（讨论串 #32）：codex 手动刷新直查用量，用了重置次数后自动刷新；grok 额度快照与用满暂停到本期结束（无迁移，可滚动；插件协议 4、Host API 11 不变）

- **`HostService.RefreshAccountQuota`**（CONTRACTS §159）：插件可以请核心对自己的某个账号立即执行一次强制额度查询，和控制台“刷新用量”（`?force=true`）同一实现；账号状态不限（自动停用的也查），查询失败记在快照上、作为结果返回，不改账号状态。SDK `pluginsdk.RefreshAccountQuota`。开发版本号改为 `0.3.5-dev`（`main.Version`、`Dockerfile`、`build-go.sh`）。
- **codex 0.7.1**（`hostCompat` `>=0.3.5 <0.4.0`，PLUGIN-CODEX §38）：恢复按需查询 `GET /backend-api/wham/usage`（清单 `quota.query`，不加 `autoRefresh`，只在手动刷新和用了重置次数后查）。请求经 `sub2api-codex-cli` 传输桥发出，请求头对齐官方 TUI 0.174.0（带 `x-openai-codex-luna-reserve: 1`、`accept: */*`，无 `originator`，辅助进程按官方顺序重排）。两个窗口按时长映射到与响应头相同的 `5h` / `7d`，这次没报的 `5h` / `7d` 记为未知，不再留下旧的 100%。查询失败（401/403、网络错误）在额度单元格显示原因，不当成新结果，不改调度状态。`POST /reset-credits/consume` 成功（`reset` / `already_redeemed`）后自动再查一次，重置页和账号列表马上看到回落后的用量；应答加 `usage_refreshed`、`usage_error`。
- **额度回落后自动解除“用满”停用**（CONTRACTS §159.5，PLUGIN-CODEX §38.5）：`AccountAutomaticState` 加 `clear_reason_prefix`（CLEAR 只解除原因匹配的自动停用与冷却），`QuotaResult` 加 `automatic_state`（核心在写完快照后应用其中的 CLEAR，失败查询与 DISABLE 忽略）。codex 在 `wham/usage` 明确显示未用满（`limit_reached=false` 且每个窗口 < 100%）时请核心解除自己因额度用满设置的停用与冷却；管理员停用和其它原因的停用不动，查询失败不动状态。`POST /reset-credits/consume` 成功后先查一次用量，由查询决定是否解除（只重置了 5h、周窗口仍满时不解除），查询失败才发带前缀的 CLEAR；令牌吊销（401）等其它原因的自动停用在用了重置次数后保留（0.7.0 会一并清掉）。`account_restored` 改为账号此刻是否可用，为 false 时重置页提示账号仍处于停用。额度查询的 CLEAR 只删除查询开始前就有的冷却，查询中途新写的冷却保留。占位窗口（只有“未知”）只替换快照里已有的 key，不再给没有 5 小时窗口的账号写入永久的“5h 未知”（CONTRACTS §159.7）。重置页在账号列表传入新额度后改用新值。
- **codex 全部上游请求经 `sub2api-codex-cli`**（CONTRACTS §159.6，PLUGIN-CODEX §38.6）：逐一盘点 usage、重置次数 list / consume、令牌刷新、设备码登录与换令牌、accounts/check、账号测试、对话 HTTP / WS，都经传输桥发出；重置次数请求头改为官方 `/wham/*` 那几项（去掉 `originator`、`accept: */*`），辅助进程对所有 `/backend-api/wham/*` 按官方顺序排头。核心加固：账号代理不可用时传输桥 fail-closed，不再退回核心 Go 传输。e2e 断言上游收到的每个请求都经辅助进程。
- **grok_build 0.3.2：额度显示与快照，用满时暂停到本期结束**（`hostCompat` `>=0.3.5 <0.4.0`，PLUGIN-GROK-BUILD §10，CONTRACTS §159.8）：三种账号类型声明 `quota.query`（不加 `autoRefresh`，只在控制台手动刷新时查），查询 `GET <base>/billing?format=credits`，经 `sub2api-grok-cli` 传输桥发出；`creditUsagePercent` 作用量、`currentPeriod.end` 作重置时间，窗口按周期类型命名（`weekly` 周额度、`monthly` 月额度、`daily` 日额度，其它 `period` 本期额度），写进核心额度快照，账号列表显示额度格。402、403 spending-limit、429 余额不足不再只冷却 15 分钟：暂停（插件自动停用 + 同时刻冷却）到本期结束，结束时间依次取错误响应体里的重置时间（`reset_at`、`resets_at`、`period_end`、`currentPeriod.end` 等）、最近一次额度查询或账单页查询记下的 `currentPeriod.end`（晚于现在才用）、`Retry-After`（往往很短，不会压过已知的周期结束时间），都没有才退回 15 分钟冷却；最长 31 天。原因统一以 `Grok usage limit reached` 开头（去掉非法 UTF-8，不超过 1000 字节）。“余额不足”只认明确的码和词，去掉了过宽的 “exhausted your”，普通限流（如 “exhausted your rate limit”）不会再被当成余额用完；`spending_limit` 下划线写法的 403 也不再被当成封禁。发布了故障策略时只执行插件的临时停用，账号不能停用时冷却按策略走。其余周期 key 报占位窗口，按 §159.7 只替换已有的 key，周期类型变了不留旧的 100%，也不多出空格。手动刷新查到 `creditUsagePercent < 100` 时只解除这一类暂停（`clear_reason_prefix`），管理员停用、封禁等其它原因不动，查询失败不动状态。中途充值后在账号列表刷新用量即可恢复，账单页加了说明。账单页的 `/billing/probe` 保持不变（另外记下周期结束时间）。
- 部署顺序：先升核心到 0.3.5，再升 codex 0.7.1、grok_build 0.3.2（旧核心不满足 `hostCompat`）。

### 核心 0.3.4 上 server 集群与 ec2pool：清单的模型协议建议、新建账号默认开放常用协议、codex 0.7.0（develop `8dc41efcf`，PR #31；无迁移；server 双节点 rolling-v1 零中断，ec2pool 单节点 primary-first 约 4.0 秒；网关仍 0.1.141）

- 细节见共享目录 `thread31/deploy-server-0.3.4.md`、`thread31/deploy-ec2pool-0.3.4.md`。
- **server**（北京时间 15:24:59–15:25:55）：0.3.3 → 0.3.4，清单 `441ae57671f2a0d072f2f7300608c28419d2b756f2b215b891ef0c26865453e1`，`/readyz` 全程 200。内置升级把插件升到 codex 0.7.0、anthropic 0.6.1、openai 0.7.1、gemini 0.6.1、grok_build 0.3.1；版本没变的内置包复用 0.3.3 的原包。
- **ec2pool**：primary-first，`/readyz` 中断约 4.0 秒，清单 `f77ffe3ee083b55b00233bb27e9e3cbe6de5d326bed269d4e5e9cae532c65737`（本机密钥签名）；74 个存量账号的协议设置前后一致。
- **回退**：无迁移；回退到 0.3.3 要先把 codex 降回 0.6.1，再用 0.3.3 清单建反向计划。

本次发布包含的改动：

### 核心 0.3.4（讨论串 #31）：清单的模型协议建议，第一方插件的建议协议调整（无迁移，可滚动；插件协议 4、Host API 11 不变）

- **清单 `suggestedModelProtocols`**（CONTRACTS §158）：账号类型新字段，控制台新建账号时预填的 `model_protocols`（`[{models, protocols}]`，模型写完整 ID、不能用 `*`，最多 50 条）。和 `suggestedProtocols` 一样只是建议：API 新建不套用，不影响存量账号。`conversionOptions` 的键可以只出现在某条 `suggestedModelProtocols` 里。`GET /account-types` 加 `suggested_model_protocols`（没有时 `[]`）。
- **第一方插件的建议协议**（控制台新建表单预选；原生协议不写，不写 `openai.responses_ws`）：codex 0.7.0（`hostCompat` `>=0.3.4 <0.4.0`）建议 `anthropic.messages`、`gemini.generate`、`openai.chat`，生图改为只对 `gpt-image-2` 建议 `openai.images`；openai 0.7.1、azure-openai 0.3.1（`azure_v1`）、grok-build 0.3.1 建议 `anthropic.messages`、`gemini.generate`；anthropic 0.6.1、relay 0.6.1、bedrock 0.3.1 建议 `openai.chat`、`openai.responses`、`gemini.generate`；gemini 0.6.1、vertex 0.3.1 建议 `openai.chat`、`openai.responses`、`anthropic.messages`；azure-openai `azure_deployment` 建议 `openai.responses`、`anthropic.messages`、`gemini.generate`。newapi、sub2api、typesafe 不变。除 codex 外 `hostCompat` 不变。开发版本号改为 `0.3.4-dev`（`main.Version`、`Dockerfile`、`build-go.sh`）。

### 核心 0.3.3 上 server 集群：从 0.3.2 升级，codex 0.6.1，原生 WebSocket 打开（`918400798`；无迁移；rolling-v1，零中断；网关仍 0.1.141）

- **构建**：server 本机 `~/sup2api-managed/stage/own-0.3.3/`（worktree `~/sup2api/release-0.3.3`，HEAD `918400798`），插件密钥 `sup2api-plugins-2026`。BUILD-OK 用时 131 秒，schema 前后都是 `b22857ce…`。清单 `8b2ca818e1ac7a1ddea7e2283a2c554d5dffb5952a4ffdaede10f00bef36c0f4`（release_id core-v0.3.3，strategy rolling，Host API 11，只打 linux/amd64；bundle `0a7b3c9b10167ffbee6e259ff1bcd74b7abea5ef262161fbff47d55283822e62`）。核心 `sub2api` `6933175417c710a362cf3ef06293f3321e82be13ee7d4d60c346256def01ba5a`，与 ec2pool 的 0.3.3 构建逐字节相同。`codex-0.6.1.s2plugin` `4917272eb331db3b32f45d7ca74e8f728103ec8073d3328516cb2f59214c8c88`；其余 10 个内置包与 0.3.2 bundle 逐个相同。连同 5 个商店包共 16 个包，离线生产模式校验全部通过。
- **窗口**（北京时间）：04:18:05 import，预检 rolling-v1，blockers 为空，expected_revision 611。04:18:13.5 创建计划：sup2api-ccp 在 04:18:20–04:18:57 完成 yield → stop → start → admit → resume，sup2api-1 在 04:18:58–04:19:07 完成，04:19:08 completed。`127.0.0.1:3130` 和 `api.prophey.ai` 的 `/readyz` 每 0.25 秒探测一次，全程 200，**中断 0 秒**。revision 611 → 613。04:19:19.9–04:19:26 内置升级把 codex 从 0.6.0 升到 0.6.1。没有迁移，按规则没有备份数据库。
- **核验**：两节点核心 0.3.3，8 个启用插件 active（codex 0.6.1），restarts 0。日志 ERROR 0、panic 0。“失败策略”升级后和观察结束时导出的内容都与升级前逐字节一致。
- **冒烟**（临时 key 已删除）：分组 9 `/v1/messages` 非流式与流式（anthropic@0.6.0）、分组 19 `generateContent` 与 `streamGenerateContent`（gemini@0.6.0），经公网（落到 ccp）和本机 3130（落到 sup2api-1）各发一次，8 个请求都返回 200 并已计费。集群没有 codex 账号，所以没有做 codex 和 WS 冒烟。
- **原生 WebSocket**：04:20:25 把 codex 插件的 `native_websocket` 打开。改前改后对比，只有这一项从 false 变成 true，现在保持 true。集群没有 codex 账号，这个开关目前不影响流量。
- **流量**（04:19:08–04:41:58 观察）：46 次请求（含 8 次冒烟），成功率 100%。5xx、429、overloaded、401、499 都是 0，没有 billing pending 或 failed，也没有自动禁用。基线一小时里的失败都是客户端参数导致的 400 “Penalty is not enabled for this model”。
- **回退**：没有迁移，数据库不用回退。
  - 原生 WS 出问题：关掉 codex 插件的 `native_websocket`（管理台“原生 WebSocket”开关，或现场脚本 `codexws.py off`），会话回到 HTTP 桥。
  - 核心回到 0.3.2：用 0.3.2 清单 `0929dd14a9b5941db0d14fd45752a8acd0e294d970a3f9aec469500ee2dd8ca6`，只读预检结果是 rolling-v1、blockers 为空，因为 codex 0.6.1 的 `hostCompat` 是 `>=0.3.2 <0.4.0`。执行前要重新预检，revision 会变。插件只升不降，回退后 codex 仍是 0.6.1；如果也要回到 0.6.0，要先手动降级（`POST /api/v1/plugins/codex/upgrade {"version":"0.6.0"}`，没有实测）。
  - 回到 0.3.1：要先把 codex 降到 0.5.0，见下面 0.3.2 那节。
- 现场文件在 server `~/rel033/`，副本在共享目录 `thread30/server-033/`，记录见 `thread30/deploy-server-0.3.3.md`。

### 核心 0.3.3 上 ec2pool：socks5 代理下的原生 WebSocket 修好，codex 0.6.1，原生 WebSocket 打开（`918400798`；无迁移；primary-first；网关仍 0.1.141）

- **构建**：ec2pool 本机 `stage/own-0.3.3/`（worktree `src033`，HEAD `918400798`），插件密钥 `sup2api-ec2pool-2026`。BUILD-OK 用时 218 秒，schema 不变（`b22857ce…`）。清单 `bf0b648145c966f8d2559cf536b02d36984412cd9766d1bce62a7950e9af244c`（release_id core-v0.3.3，strategy rolling，Host API 11；只有 amd64 bundle `03d7b35c1bb272d0f1359bb27f466ae247af94c1dfac371e1cd28e889bf1966f`）。核心 `sub2api` `6933175417c710a362cf3ef06293f3321e82be13ee7d4d60c346256def01ba5a`。`codex-0.6.1.s2plugin` `8e327e8fb49c9921e5d3be378e54ae447473c8c8a489a5f0ab4ef8568fd21677`，用本机密钥签名，只能在这台机器上用。`sub2api-codex-cli`（amd64）`16cca72a9e09556f0fb954f0fccfdcb6d89033fb0b649a250cfc7e6288b02646`，静态 TLS 检查通过。除 codex 外 10 个内置包与 0.3.2 逐个相同；16 个包离线生产模式校验全部通过。
- **窗口**（北京时间）：03:41:02 先做 pg_dump（`/opt/sup2api-gw/backups/sup2api-pre-0.3.3-20261206T194102Z.dump`，123MB）。03:46:27 import，03:46:30 预检 primary-first-v1，blockers 为空，expected_revision 50。03:46:37.4 创建计划时在途请求为 0。`/readyz` 在 03:46:42.7 变成 503，03:46:46.7 恢复，**中断约 4.0 秒**（本机和公网结果一致）。03:46:53–03:46:57 codex 0.6.0 → 0.6.1。
- **核验**：核心 0.3.3，迁移 132 条，6 个启用插件 active，restarts 0。日志 ERROR 0、panic 0。“失败策略”升级后和观察结束时导出的内容都与升级前逐字节一致。
- **冒烟**（临时 key 已删除）：`/v1/responses` 和 `/v1/chat/completions` 的非流式与流式都返回 200 并已计费（codex@0.6.1）。`/v1/messages` 返回 404 no_account，与以前相同。03:48:15 打开 `native_websocket`，改前改后只有这一项变化。之后做了 5 轮原生 WS 冒烟，账号都是 codex_device，都经 Decodo 的 socks5 代理：握手都是 101，9 个 turn 里 8 个拿到完整的 `response.completed`，protocol 和 upstream_protocol 都是 `openai.responses_ws`（原生，没有转换），已计费。另 1 个 turn 是上游返回 “Our servers are currently overloaded”（记为 502 upstream_error，不计费）。这不是传输错误，账号没有被冷却或禁用，错误原文已写进使用记录。**0.3.2 时 socks5 问候被拆段导致的 502 没有再出现。**
- **流量**（03:48:15–04:12:24 观察）：这段时间没有真实客户端请求。唯一的调用方 key 1 最后一次请求在 03:07:43，早于这次发布，所以还没有真实客户端走原生 WS 的数据。账号状态没有变化，没有自动禁用。
- **回退**：没有迁移，数据库不用回退；需要整库恢复时用上面的 pg_dump。
  - 原生 WS 出问题：关掉 `native_websocket`（`/opt/sup2api-gw/rel033/codexws.py off` 或管理台开关），会话回到 HTTP 桥。0.3.2 期间已验证 HTTP 桥可用。
  - 核心回到 0.3.2：codex 0.6.1 的 `hostCompat` 允许 0.3.2，理论上可以走 primary-first（这次没有做回退预检）。插件只升不降，回退后 codex 仍是 0.6.1。
  - 回到 0.3.1：不可行。
- 现场文件在 ec2pool `/opt/sup2api-gw/rel033/`，副本在共享目录 `thread30/ec2pool-033/`，记录见 `thread30/deploy-ec2pool-0.3.3.md`。

本次发布包含的改动（讨论串 #30，PR #27）：

- **codex 0.6.1：原生 WebSocket 经 socks5 代理不再 502**（讨论串 #30）：辅助进程 `sub2api-codex-cli` 建代理隧道时，SOCKS5 的问候、用户名密码、CONNECT 各自一次写出。以前问候被拆成两个 TCP 段，只读一次问候的代理（如 Decodo）直接断开，WS 请求报 `connect failed: IO error: early eof`，客户端收到 502 “upstream request failed”。HTTP 路径和对上游的 TLS、WS 指纹不变。辅助进程在上游 HTTP / WebSocket 连接失败时往 stderr 打一行（去掉 URL 里的用户名密码）。`hostCompat` 仍是 `>=0.3.2 <0.4.0`。
- **使用记录写明传输错误**：账号挂了失败策略时，没有拿到上游状态码的失败（传输错误）把错误原文写进使用记录的错误信息，不再只有 “upstream request failed”；URL 里的用户名密码（如代理地址）脱敏。客户端看到的信息不变。

### 核心 0.3.2 上 server 集群：从 0.3.1 升级，codex 0.6.0，之后关闭原生 WebSocket（`197b003ba`；无迁移；rolling-v1，零中断；网关仍 0.1.141）

- **构建**：server 本机 `~/sup2api-managed/stage/own-0.3.2/`，插件密钥 `sup2api-plugins-2026`，schema 前后都是 `b22857ce…`。清单 `0929dd14a9b5941db0d14fd45752a8acd0e294d970a3f9aec469500ee2dd8ca6`（release_id core-v0.3.2，strategy rolling，Host API 11，只打 linux/amd64；bundle `92a8a8e336dfda96df17a591e9e4e545c525c639541c7b36b8adb113ed7b2780`）。核心 `sub2api` `1ade0095d40cd94bde3fb645285f353641f82d80a50ab8c5ebad391280434a4c`，与 ec2pool 的 0.3.2 构建逐字节相同。`codex-0.6.0.s2plugin` `36170c4ab75aa012307de35ac1aea71d6b67d1d3dfe8ce7b2fefc937d0b1c857`。16 个包离线生产模式校验全部通过。另外准备了回退到 0.3.1 用的清单 `024c173f975946e088819824d6a3a14f69712f27b3f7ee9b0e98fec5d6787113`，它的 bundle 与线上 0.3.1 逐字节相同。
- **窗口**（北京时间）：03:07:52 import，预检 rolling-v1，blockers 为空，expected_revision 609。03:08:01.6 创建计划：sup2api-ccp 在 03:08:11–03:08:45 完成，sup2api-1 在 03:08:47.8–03:08:56 完成，03:08:57.8 completed。`127.0.0.1:3130` 和 `api.prophey.ai` 的 `/readyz` 全程 200，**中断 0 秒**。revision 609 → 611。03:09:08–03:09:21 codex 0.5.0 → 0.6.0。没有迁移，按规则没有备份数据库。协调者“暂停 server、等 WS 修复”的指令在计划完成之后才到（约 03:11），所以没能暂停；随后协调者认可了这次升级。
- **核验**：两节点核心 0.3.2，8 个启用插件 active，restarts 0。日志 ERROR 0、panic 0。“失败策略”升级前后导出的内容逐字节一致。
- **冒烟**（临时 key 已删除）：分组 9 `/v1/messages`、分组 19 `generateContent` 与 `streamGenerateContent`，两节点各发一次，都返回 200 并已计费。集群没有 codex 账号，没有测 codex 和 WS。
- **原生 WebSocket**：为与 ec2pool 一致，03:12:14 关闭了 codex 插件的 `native_websocket`。原来没有设置过，按默认值 true 生效；改前改后只有这一项变化。到 0.3.3 时又打开了（见上）。
- **流量**（03:08:57–03:31:06 观察）：78 次请求（含 8 次冒烟）。26 次失败都是客户端参数导致的 400 “Penalty is not enabled for this model”，与基线是同一个问题；把它去掉后，升级前后成功率都是 100%。5xx、429、overloaded、401、499 都是 0，没有自动禁用。
- **回退**：没有迁移，数据库不用回退。插件只升不降，codex 0.6.0 的 `hostCompat` 是 `>=0.3.2`，所以不能直接做回到 0.3.1 的反向计划。要先把 codex 切回 0.5.0（`POST /api/v1/plugins/codex/upgrade {"version":"0.5.0"}`，没有实测），再 import 回退清单 `024c173f…`，预检通过后执行。步骤见共享目录 `thread30/server/RUNBOOK-0.3.2.md` §6。
- 现场文件在 server `~/rel032/`，副本在共享目录 `thread30/server/`，记录见 `thread30/deploy-server-0.3.2.md`。

### 核心 0.3.2 上 ec2pool：codex 原生 Responses WebSocket、token_revoked 自动禁用、账号列表一个图标（`197b003ba`；无迁移；primary-first；网关仍 0.1.141；原生 WS 冒烟 502，已关掉开关）

- **构建**：ec2pool 本机 `stage/own-0.3.2/`（worktree `src032`，HEAD `197b003ba`），插件密钥 `sup2api-ec2pool-2026`，整个构建用时 220 秒。Rust 桥只编 amd64，aws-lc-sys 用镜像自带的 C 工具链编译。清单 `3256b2af7d66997f4543bed7fcd4fd487e6a898cf3fc673148b4944c87910206`（release_id core-v0.3.2，strategy rolling，Host API 11；只有 amd64 bundle `19e3842565295d726a6af16a8f4c9b7ad8b5c61b737265c6a9b4ad872ecbeb76`）。核心 `sub2api` `1ade0095d40cd94bde3fb645285f353641f82d80a50ab8c5ebad391280434a4c`。`codex-0.6.0.s2plugin` `52ba1a2d401b55233c3ffe62b99e06364f4924f37ecb1db12df56eacecdfaff1`。`sub2api-codex-cli`（amd64）`1eee06ccc610c260455da8b757e2d3fe50bea6cf8338f711f9fa26bc87b52988`，静态 TLS 检查通过。除 codex 外 10 个内置包与 0.3.1 逐个相同。
- **窗口**（北京时间）：02:47:24 先做 pg_dump（`/opt/sup2api-gw/backups/sup2api-pre-0.3.2-20261206T184724Z.dump`，122MB）。02:53:24 import，预检 primary-first-v1，blockers 为空，expected_revision 48。02:53:33.8 创建计划，`/readyz` 在 02:53:37.6 变成 503，02:53:41.8 恢复，**中断约 4.2 秒**。02:53:48–02:53:50 codex 0.5.0 → 0.6.0。这次是带真实流量（约 2400 次/小时）发布的：计划 stop 时有 **17 个在途流式请求被切断**，记为 499；插件从 0.5.0 换到 0.6.0 时，另有 **3 个流**以 200 加 `unexpected EOF` 中断。
- **核验**：核心 0.3.2，迁移 132 条，6 个启用插件 active，restarts 0。日志 ERROR 0、panic 0。“失败策略”升级前后导出的内容逐字节一致。
- **冒烟**（临时 key 已删除）：HTTP 的 `/v1/responses` 和 `/v1/chat/completions` 非流式与流式都返回 200 并已计费（codex@0.6.0）。**原生 WS 冒烟失败**：握手 101 后收到 502 “upstream request failed”，使用记录的 protocol 和 upstream_protocol 都是 `openai.responses_ws`，失败来源是 transport，账号没有被冷却或禁用。02:55:29 关掉 `native_websocket`，HTTP 复测正常。03:00 补测了经 HTTP 桥的 WS：101 后拿到完整的 `response.completed`，转换路径 `openai.responses_ws → openai.responses`，已计费。
- **WS 502 根因**（共享目录 `thread30/ws-502-diagnosis.md`）：`sub2api-codex-cli` 拨 WS 时，SOCKS5 问候被拆成两个 TCP 段发出（`[05 02]` 和 `[00 02]`）。Decodo 代理只读一次问候，收到不完整的问候就断开连接。ec2pool 的 61 个 active 账号全部走这类 socks5 代理。HTTP 路径的问候一次写完，所以不受影响。0.3.3 已修复。
- **流量**（02:53:42–03:19:19 观察，排除冒烟）：646 次请求，成功率 99.38%；关掉 WS 之后 534 次，成功率 99.81%。失败就是切换窗口里那 3 个流加 1 个 499。5xx、429、overloaded、401 都是 0，没有自动禁用。另有 5 次上游 overloaded，都由换号重试成功。
- **回退**：没有迁移，数据库不用回退；需要整库恢复时用上面的 pg_dump。
  - WS 问题：关掉 `native_websocket`，会话回到 HTTP 桥（当时已关）。
  - 核心回到 0.3.1：不能走 primary-first。只读预检被 `plugin codex@0.6.0 is incompatible with core 0.3.1` 拦下，因为插件只升不降。真要回退，只能停机重新部署并手动把 codex 降回 0.5.0，没有现成流程，不建议；修复版本往前走（后来就是 0.3.3）。
- 现场文件在 ec2pool `/opt/sup2api-gw/rel032/`，副本在共享目录 `thread30/ec2pool/`，记录见 `thread30/deploy-ec2pool-0.3.2.md`。

本次发布包含的改动（讨论串 #27 PR #24、#28 PR #26、#29 PR #25；插件协议 4、Host API 11 不变）：

- **传输桥 `GET /ws`**（CONTRACTS §157）：经随包辅助进程出站的插件（codex）可以由辅助进程拨出上游 WebSocket，握手和帧层由辅助进程按官方客户端实现；`UpstreamTransport` 新增能力位 `websocket`，SDK `clibridge.Config.WithWebSocket()`；插件设置里的开关经 `Configure` 生效（`ConfigureResponse.upstream_websocket`，SDK `Bridge.SetWebSocket`），切换只影响新会话。
- **原生 WS 按运行时判断**：声明了 `platform.websocket.v1` 的插件，只有传输桥此刻支持 `/ws` 才算原生；辅助进程不支持、插件开关关掉或重启期间，自动回到 HTTP 桥（只服务勾选了转换的账号）。
- **轮中控制消息**：openai 平台的 Responses WebSocket 声明 `controlMessages`（`response.interrupt`、`response.cancel`），原生会话在一轮进行中也原样转给上游，官方 Codex 按 Esc 中断不再被 409 拒绝。
- **401 后重连**：原生会话里上游回 401 错误事件后丢掉上游连接，下一轮用续期后的凭证重新连接。
- **老账号**：以前经转换开放、现在类型原生声明的协议（如 codex 的 `openai.responses_ws`）继续开放，编辑账号不报错。`protocols` 是显式列表的账号，第一次保存协议设置时把它迁进 `protocols`，控制台显示为已勾、可以取消；`protocols` 为全部开放的账号仍保留在 `extra_protocols`（CONTRACTS §157.8）。
- **传给辅助进程的请求头**：名字一律小写，核心不排序（顺序不表达意图）；codex 的最终顺序由辅助进程按官方客户端决定，grok_build 照旧按给定顺序发出。
- **辅助进程的本机拒绝不冷却账号**：辅助进程因自己的连接上限回 503 `local capacity: …`、或传输桥此刻不支持 WebSocket 升级时，网关换号，不冷却、不停用账号，失败策略也不跑账号规则，健康统计不计（CONTRACTS §157.9）。
- **关掉原生 WebSocket 后的在途会话**：上游连接结束后，账号类型已不再原生服务 WebSocket 时，下一轮以 1012 关闭客户端连接让它重连选路，不再让这一轮按“没有可用账号”失败（CONTRACTS §157.5）。
- **codex 对齐基线改为官方正式版 rust-v0.174.0**（以前是 main 的 4a7cc49，即 0.176.0-alpha.25）：`version`、默认 User-Agent 改为 0.174.0；HTTP 与 WebSocket 握手都不再发 `x-codex-installation-id` 头（0.174.0 只放在 `client_metadata`），握手头顺序随之变成 `originator` 后紧跟 `openai-beta`；辅助进程 `sub2api-codex-cli` 0.174.0 把 zstd-sys 钉回 2.1.2+zstd.1.5.7。黄金样本按 0.174.0 重采（共享目录 thread27/golden-0.174.0）。
- **codex 默认身份改为官方交互 TUI**：originator `codex-tui`，User-Agent `codex-tui/0.174.0 ({系统}; {架构}) {终端} (codex-tui; 0.174.0)`；系统段按 os_info 3.14.0 的规则（如 `Debian 13.0.0`）。账号或设置里存的值与旧默认值（`codex_cli_rs`、本机旧默认 User-Agent）逐字相同时，读取时当作未设置（不改库）。控制台的 User-Agent 预设同样改为 TUI 格式，旧格式仍能识别。
- **codex 预热与 turn metadata**：WebSocket 预热（`generate:false`）按官方写 `request_kind: prewarm`、空 `turn_id`，不带轮次字段；TUI 输入框轮次补 `workspace_kind: projectless`，标题生成等辅助线程不补 `turn_trigger`。辅助进程丢弃由预热打开的连接的 101 turn-state。
- **codex 账号检查**：辅助进程在新建上游 WebSocket 或发 Responses POST 前，按账号＋出口每 30–60 分钟（随机）发一次官方的 `GET /backend-api/wham/accounts/check`，失败不影响请求（CONTRACTS §157.10）。
- **codex HTTP 连接**：每个 Responses POST 和账号检查都用新连接（官方每次请求新建客户端）；读到终止事件就结束并丢弃连接（官方不读剩余字节，也不发 TLS close_notify）。
- **指纹比对**：官方交互 TUI 全场景黄金样本（共享目录 thread27/golden-0.174.0/codex-tui），`fpcapture` 的 `capture.sh MODE=tui`、`candidate-all.sh` 全场景回放比对；`compare -socks-http-proxy` 忽略 socks 代理这一跳的已知差异（上游看不到）。
- **默认失败策略的登录失效规则覆盖 OpenAI/Codex 吊销的 OAuth 令牌**：`login-invalid`（401）的默认关键词加上 `token_revoked`、`invalidated oauth token`（上游回 401 `{"error":{"message":"Encountered invalidated oauth token for user, failing request","code":"token_revoked"}}`）。只改代码默认值（新策略和迁移草稿），没有迁移；已发布的策略由管理员在“失败策略”页手动加这两个关键词。server 集群与 ec2pool 的“失败策略”里 `login-invalid` 已含这两个关键词（发布前后导出逐字节一致）。
- 控制台账号列表：名称下方每个账号只显示一个图标（插件图标，插件没有图标时用平台图标），去掉协议转换的“转”角标、转换平台的第二个图标、“部分 n/m”标记和失效协议提示。

## 2026-12-06

### 核心 0.3.1 上 server 集群：从 0.2.0 升级，经过迁移 0132（`3208c16d2`；单向；两节点停机重新部署；网关仍 0.1.141）

- **用户授权**：原话“server 集群 也更新”及在讨论串里的停机确认；选择不关 newapi 渠道、带流量升；按规则不备份数据库。
- **构建**：server 本机 `~/sup2api-managed/stage/own-0.3.1/`，插件密钥 `sup2api-plugins-2026`。清单 `e5807d3fdc1456bb959bb6ed45b66ab364ac3a35240cdb908f3fb16a2fb35e88`（amd64 bundle `d996d5fda6245ddc3196581d05b10c9dfd49679fc48e937c58f3b25b075e97f7`），strategy maintenance；schema `d226de01…` → `b22857cee9b65c0a2c5a6b18f2704e3b73cc02fd27a4cf40a5c9279ba502461c`；核心 `sub2api` `67024d8a800b959eca15817b2445d45cb8460e0e2b0a8607aad7d9c84107c6b0`。内置插件同 0.3.0（anthropic 0.6.0、codex 0.5.0、dynweight 0.9.0、gemini 0.6.0、grok_build 0.3.0、mailer 0.3.0、moderation 0.15.0、newapi 0.3.0、openai 0.7.0、sub2api 0.3.0、typesafe 0.3.0）；连同 5 个商店包（azure_openai、bedrock、guard、relay、vertex）离线生产模式校验全过。
- **预检**（只读事务）：`one_of_pair`、`converter_choice`、`one_endpoint_type` 0 行；旧 id 只在 `usage_logs` 8,939 行、`usage_hourly` 579 行。商店插件 azure_openai 0.1.0、payment 0.2.0 本来就停用。预演只被 8 个旧内置插件 hostCompat 拦下（预期）。
- **窗口**（北京时间）：17:53:39.8 两节点同时停 → 17:54:12 `redeploy -digest` → 17:54:13 主节点 `serve -bootstrap`（0132）→ 17:54:51.6 就绪 → 17:54:56 启动 sup2api-ccp，17:55:22.9 就绪 → 主节点去掉 override 重建，17:55:30.9 就绪。公网 `api.prophey.ai` 停服 17:53:41.2–17:54:53.5 约 72 秒，主节点重建时又 503 约 3.3 秒。revision 608 → 609。
- **核验**：迁移 132 条；重跑预检旧 id 全为 0；统计基线 diff 为空（116 行）；两节点 8 个启用插件新版本、active、restarts 0；ERROR 0、panic 0。冒烟（临时密钥已删）：分组 9 `/v1/messages` 非流式与流式 200 billed（anthropic@0.6.0）；分组 19 `generateContent`、`streamGenerateContent` 200 billed（gemini@0.6.0，流式记为 `gemini.generate`）。
- **流量**：newapi 指向 server 集群的只有渠道 392，本来就停用，未改动，窗口内 newapi 请求 0。唯一流量 key 141（分组 19，每分钟 1–3 个）窗口内无请求、无 499，升级后请求成功。
- **回退**：0132 单向，无本次备份，只能修复前进。现场文件 server `~/rel031/`、clicodeplus `/root/sup2api-node/rel031-start.out`。

### 核心 0.3.1：账号编辑器协议卡入口单独选模型、JSON 统一结构（`3208c16d2`；无迁移；只发到 ec2pool 单节点，primary-first；网关仍 0.1.141；server 集群未更新）

- **构建**：ec2pool 本机从 develop `3208c16d207cded25773df80816de3a66bec06d2` 构建（`stage/own-0.3.1/`）。相对 0.3.0 只改控制台、一个后端测试文件和文档。清单 `c57720503e6e8cc031b314d30b7d5cca412fd24f7722c37591c69bea345b6c6d`（bundle `855bbb574f12eaa68d7b6a1acf4d347aeda8d7960afd164edf6c2a529c2c8429`），strategy rolling，schema 不变（`b22857ce…`），插件密钥 `sup2api-ec2pool-2026`。11 个内置插件包复用 0.3.0 构建的同一批包（哈希与 0.3.0 bundle 逐个一致；重新构建的包签名与 codex-cli 不能逐字节复现，留在 `plugins-fresh/` 未用），只有 `bin/sub2api`、`bin/sub2api-plugin` 不同。
- **发布**（北京时间 17:31）：预检 primary-first-v1、无阻断；`/readyz` 本机 503 17:31:51.4–17:31:55.5 约 4.1 秒；revision 46 → 48。没有切流量，没有备份。
- **核验**：核心 0.3.1、网关 0.1.141；迁移 132 条；6 个启用插件 active、restarts 0；ERROR 0、panic 0。冒烟 `/v1/responses`、`/v1/chat/completions` 非流式与流式 200 billed，临时密钥已删；`/v1/messages` 404（分组无 Anthropic 账号，同 0.3.0）。控制台显示 v0.3.1，codex 账号协议卡入口有模型按钮，JSON 为新写法，未保存。现场文件 ec2pool `rel031/`。

本次发布包含的改动：

- **账号编辑器：经转换的入口可以单独选模型**（控制台，CONTRACTS §110.9，设计 `next/docs/DESIGN-2026-12-05-PROTOCOL-FLOW.md` §3.7）：协议卡里勾上的入口（例如 OpenAI Images → Responses）右侧有和出口一样的“所有模型 / N 个模型”按钮，点开选“跟随出口”或“指定模型”，例如只给 gpt-image-2；可视化和 JSON（`"from": {"openai.chat": ["*"], "openai.images": ["gpt-image-2"]}`）是同一份数据。出口改模型时，跟随的入口一起改，单独指定的入口取交集，交集为空就关闭。账号只有一个出口时入口也能单独指定模型。整张卡同一时间只开一个模型面板（出口的或入口的）。为放下按钮，英文界面入口节点的徽标 “Suggested by the plugin” 缩短为 “Suggested”。顺带修了某些宽度下流程图的连线压在入口节点的“透传”和徽标上。存储与后端判定不变，没有迁移。

### 核心 0.3.0：一个协议多个端点（插件协议 4、迁移 0132）、账号编辑器协议流程图、D23、D29（`bc4ee7f5`；迁移 0132，单向；只发到 ec2pool 单节点，停机重新部署；网关仍 0.1.141；server 集群未更新，仍是网关 0.1.141 + 核心 0.2.0）

- **构建**：在 ec2pool 本机从 develop `bc4ee7f5aa5cc13e44d0be792dc7183dc80dd326` 构建（源码 `/opt/sup2api-gw/src030`，`stage/own-0.3.0/`，build/pack 脚本照 0.2.0）。
  - 清单 `0c4d01f432fdb7a80be82fc3b193fbe440c634e040f05c5837ed8eca3fd12db4`（amd64 bundle `512766c20a948455e455baa6b0e5660061ae85c0a374c51e96f0b49e6eb90394`），strategy maintenance，host_api 11，插件密钥 `sup2api-ec2pool-2026`；schema `d226de01…` → `b22857ce…`；核心 `sub2api` `f20ed35a8ee88e6c56d5b82ea73c225f5c7fab4effed7c4c707107d18c64f8f7`。
  - 内置插件：anthropic 0.6.0、codex 0.5.0、dynweight 0.9.0、gemini 0.6.0、grok_build 0.3.0、mailer 0.3.0、moderation 0.15.0、newapi 0.3.0、openai 0.7.0、sub2api 0.3.0、typesafe 0.3.0（包哈希见 `own-0.3.0/pack.out`）。商店插件 azure_openai 0.3.0、bedrock 0.3.0、guard 0.5.0、relay 0.6.0、vertex 0.3.0 也用 ec2pool 密钥签好放在 `own-0.3.0/market-signed/`，只供本机，官方商店重发要用 ovh 的 `sup2api-plugins-2026` 另签。16 个包都按生产模式离线校验通过。
  - 网关不换：0.2.0 以来 gateway、runtime-contract 没有改动，Host API 仍 11。
- **预检**（只读事务，`rel030/protocol-endpoints-precheck.csv`）：旧 id 只在 75 个账号的 `extra_protocols`（74 个未删，都是 `openai.chat`、`openai.images`、`openai.images_edit`）；`usage_logs`、`usage_hourly` 0 行；`one_of_pair`、`one_endpoint_type` 0 行；转换器选择不变。ec2pool 只装了 11 个内置插件，没有商店插件。
- **停机重新部署**（UTC 06:59–07:00，北京时间 14:59–15:00）：用户先把流量切走，06:58:05 后无请求、在途 0。06:59:06 import 清单，只读预演被 6 个旧版插件的 hostCompat 拦下（预期）；记统计基线；06:59:28.8 停 node-a → 等心跳过期 → 06:59:51 `redeploy -digest 0c4d01f4…` → 06:59:52 `serve -bootstrap`（执行 0132）→ 07:00:13.2 `/readyz` 200 → 07:00:24 去掉 override 正常启动。**停服 44.5 秒**，正常启动又断 4.2 秒。用户选择按规则不备份数据库。
- **核验**：revision 45 → 46，`schema_migrations` 132 条；重跑预检旧 id 全部为 0；统计基线前后 diff 为空（50 行）；74 个账号的 `extra_protocols` 变为 `openai.chat`、`openai.images`；6 个启用插件 anthropic、codex、gemini、grok_build、moderation、openai 为新版本、active、restarts 0，5 个只装未启用的也已是新版本；正常启动后 ERROR 0、panic 0（bootstrap 阶段 18 条 ERROR 是 6 个旧版插件各 3 次 incompatible with host 0.3.0，新版接上后消失，与 0.2.0 相同）。临时密钥冒烟：`/v1/responses`、`/v1/chat/completions` 非流式与流式 200、billed（codex@0.5.0）；`/v1/messages` 404（分组没有 Anthropic 协议账号，升级前即如此）；生图、改图未测（花额度）。密钥已删。
- **发布手册实际差异**：ec2pool 的 psql 在容器里，手册统计比对用 `psql -o` 写文件和 SQL 里读文件的写法不能直接用，改为把结果输出到宿主机（`rel030/baseline.sh`、`psql-ro.sh` 强制只读事务）。
- **回退**：0132 单向，本次没有备份，只能修复前进或用数据库已有的自动备份恢复；不能直接 redeploy 回 0.2.0。现场文件 ec2pool `/opt/sup2api-gw/rel030/`（`RUNBOOK.md`、`win.out`、`verify.out`、`smoke.out`、`bootstrap.log`、预检前后 csv）。

本次发布包含的改动：

- **一个协议多个端点：插件协议 4、核心 0.3.0、迁移 0132**（CONTRACTS §156，设计 `next/docs/DESIGN-2026-12-05-PROTOCOL-ENDPOINTS.md`，发布手册 `next/deploy/rollback/protocol-endpoints-release.md`）：
  - 协议从 13 个并成 11 个：`openai.images_edit` 并入 `openai.images`，`gemini.stream_generate` 并入 `gemini.generate`。协议是账号配置、计费统计、转换器选择的单位，端点（生图 / 改图，`generateContent` / `streamGenerateContent`）只决定怎么解析、发到哪、怎么回答；接口路径不变。
  - **全部插件要同版**：插件协议 3 → 4，核心按 `RequestMeta.upstream_endpoint` 告诉插件发往哪个端点，协议 3 的包在新核心上加载不了。16 个第一方插件都升了次版本（anthropic 0.6.0、azure_openai 0.3.0、bedrock 0.3.0、codex 0.5.0、dynweight 0.9.0、gemini 0.6.0、grok_build 0.3.0、guard 0.5.0、mailer 0.3.0、moderation 0.15.0、newapi 0.3.0、openai 0.7.0、relay 0.6.0、sub2api 0.3.0、typesafe 0.3.0、vertex 0.3.0），`hostCompat >=0.3.0 <0.4.0`。商店里没有协议 4 版本的第三方插件升级前先停用。
  - **迁移 0132 单向，要停机重新部署**：库里所有存协议 id 的地方改成新 id（账号、故障策略、粘性规则、转换器选择、异步任务）；**历史使用记录也改写**（`usage_logs` 的协议、上游协议、转换路径，路径只改名不去重；`usage_hourly` 合并相加），不留别名，统计合计不变。账号类型现在自己声明的合并协议从账号的“额外开放协议”里去掉（按插件启用版本的清单），列出了协议的账号把它加进协议列表（开一个就是开两个）。没有回滚脚本，回退只能整库恢复。升级前跑只读预检 `next/deploy/rollback/protocol-endpoints-precheck.sql`。
  - **只开了其中一个的账号会同时接另一个端点**：例如只开了 `openai.images` 的账号开始接改图，只开了 `gemini.generate` 的开始接流式请求。只写了其中一个的故障策略规则和粘性规则也会同时匹配另一个端点。预检的 `one_of_pair` 列出这些账号和规则，不想要的升级后关掉这个协议或改规则。
  - 其他可见变化：账号测试按端点选（`openai.images` 只测生图）；vertex 的流式方法取自上游端点，版本规则不变（只有 Gemini 客户端的 v1beta 请求走 Vertex `v1beta1`）；只声明生图端点、同时开了“图片 → Responses”转换的账号类型，改图请求现在由开放了 `openai.images` 的账号直接服务，不用（也不能）在“额外开放协议”里勾选；审核插件对生图请求只审提示词，改图审提示词和输入图片；使用记录的协议筛选少了两项；转换矩阵没有“形式转换”格；grok_build 判断流式请求改用 SDK 的 `RequestStream`，请求体里只有 JSON 布尔 `"stream": true` 才算流式（原来字符串 `"true"` 也算）。
- **账号编辑器的协议配置改成流程图**（CONTRACTS §110.9，设计见 `next/docs/DESIGN-2026-12-05-PROTOCOL-FLOW.md`）：原来的“声明协议 / 额外开放协议 / 模型的协议限定”三张卡合成一张“协议”卡，每个出口一块，入口经透传或通用协议连到出口，模型在出口上选（账号只有一个出口时不能指定模型，要限定请改模型列表）；手机竖排。JSON 视图改成按出口写（`{"openai.responses": {"models": ["*"], "from": {"openai.chat": ["*"], "openai.images": ["gpt-image-2"]}}}`）：`from` 是对象“入口协议 → 模型”，每个开着的入口都写出自己的模型（与出口相同即跟随出口），没写的出口或入口即关闭；模型一律写数组，所有模型写 `["*"]`（`"*"` 只能单独出现）；旧的 `from` 数组写法和字符串 `"*"` 不再接受，未知协议报错。新建账号按插件建议预先勾选并在卡片顶部提示，勾选与建议不同时可一键恢复插件建议。批量编辑仍用原来的三张卡。流程图本身不涉及迁移，存储（`protocols`、`extra_protocols`、`model_protocols`）和后端判定不变；生图与改图、Gemini 非流式与流式现在各是一个协议（上一条），一个节点，列出它打开的全部端点（多于一个时显示“N 个端点”，悬停、键盘聚焦或点按时列出，读屏也能读到）。
- **D23**：经转换发给 Anthropic 客户端的流，`message_start` 的 `usage.input_tokens` 填核心的预估输入 token（原来是 0）；计费仍按最终用量。插件提供的远程转换器和 `answer: "plugin"` 的类型还没有接上预估，照旧是 0。
- **D29**：Gemini `generateContent` ↔ `streamGenerateContent` 形式转换（CONTRACTS §155，按端点的做法见 §156.5）：只声明其中一个端点的账号类型也服务另一个端点的客户端（原来 404），请求原样转发，回答由核心收集成 JSON 或展开成流，用量照读照计费；账号开了声明的协议就自动服务另一个，不进“额外开放协议”。**对外可见的记录变化**：使用记录的 `response_mismatch` 改按上游原来的回答形式判断——网关自己改过形式的回答不再记，上游回了不符声明的形式时（原来被网关改形式后漏记）现在会记上。

## 2026-12-05

### 网关 0.1.141 + 核心 0.2.0：插件协议 3 / Host API 11、统一协议转换 IR 架构（#25）、协议转换全覆盖（#26）（`354bdd67b`；迁移 0127–0131，单向；server 集群两节点停机重新部署；ec2pool 单节点随后停机重新部署）

- **构建**：都在 server 本机，从 develop `354bdd67bba16094c94fd06710813b8c1fb980ae`（PR #21 合并提交，含 PR #20）构建。
  - 网关：`stage/own-gateway-0.1.141/`，`deploy/gateway/Dockerfile`，`--build-arg VERSION=0.1.141`，镜像 `sha256:23c9e1f1cf985e171700b970b433002d7adfd4f45dbe60e13f2fd04684a35217`，`sub2api-gateway` `d1756782c569b6490f9b127976d4ffb425e55b4c6ccb7a0e395c82617a85d324`。相比 0.1.139：Host API 10 → 11，store 统计插件包引用时认 `artifacts`（插件按平台分包）。镜像包 gzip `6c7c1f5e…0185` 传到 clicodeplus，两台镜像 id 相同。
  - 核心：`stage/own-0.2.0/`（照 own-0.1.324：`LIVE_SCHEMA` `f8252885…5531`，`SCHEMA` `d226de011586f491b47171b732c08c25321050e13ed522ef53f1c246c973b87f`，最后迁移 `0131_plugin_version_converter_choices.sql`；断言改为 Host API 11、maintenance、`codex-0.4.0`、`grok_build-0.2.0`），176 秒。不设 `PLATFORMS`：纯 Go 插件 linux/amd64 + linux/arm64；Rust 传输桥和核心 bundle 只打 amd64。清单 `3192e1cf5592d14eed2a843543366cc87ab9cabc460d7b79238ea95bbe39971b`（amd64 bundle `be2e6e6e…3749`），strategy maintenance，插件密钥 `sup2api-plugins-2026`（`PREV_TRUST_SHA256` 与线上一致）。
  - 内置插件：anthropic **0.5.0**、openai **0.6.0**、gemini **0.5.0**、moderation **0.14.0**、codex **0.4.0**、grok_build **0.2.0**、mailer **0.2.0**、dynweight **0.8.0**、newapi / sub2api / typesafe **0.2.0**（`hostCompat >=0.2.0 <0.3.0`，hostPermissions 与上一版完全相同）。
- **停机前**：商店插件 azure_openai 0.1.0 停用（商店里还没有协议 3 版本，新核心会拒绝加载）；0130 预检 0 行；没有在途计划；new-api 渠道 392 本来就是停用状态（status=2），这次没有改动。
- **备份**（停机后、redeploy 前）：`~/sup2api-managed/backups/core-0.2.0-pre/before-0.2.0-20261205T064305Z.dump`，`pg_dump -Fc -Z 6`，357,729,118 字节，0600，83 秒，`pg_restore --list` 886 项，sha256 `741029ca943f866f3e705e69811842d69dc1d2e046c7988341f068917b4d63ef`。
- **停机重新部署**（UTC 06:42–06:47，北京时间 14:42–14:47）：06:42:51.6 两台同时 `docker compose stop`；备份；两台 `.env` 备份为 `.env.bak-gw139`，并改为 `GATEWAY_IMAGE=sup2api-gateway:0.1.141`；06:44:48 `redeploy -manifest https://releases/sup2api/3192e1cf….json`（revision 607→608）；06:44:52 sup2api-1 以 `serve -bootstrap` 启动，迁移 0127–0131 于 06:44:54 应用，06:45:15.6 就绪；06:45:27.7 启动 sup2api-ccp，06:45:56.6 就绪；06:46:31.9 去掉 override 重建 sup2api-1，06:46:39.7 就绪。**停服**：api.prophey.ai 与 sup2api-1 本机 `/readyz` 从 06:42:52.6 到 06:45:16.6，约 144 秒，其中备份 84 秒。
- **核验**：两节点核心 0.2.0、网关 0.1.141；8 个启用插件 active、restarts 0；`schema_migrations` 131 条；两节点日志 ERROR 0，没有 `manifest validation failed`。临时密钥（分组 9，claude-haiku-5-5，已删）：`/v1/messages` 非流式和流式都是 200、billed（anthropic@0.5.0）；`/v1/chat/completions`、`/v1/responses` 在账号未勾选额外协议时回 404（预期）。临时给账号 127 勾选 `openai.chat`、`openai.responses`、`gemini.generate`、`gemini.stream_generate`（测完恢复）后，chat、responses、Gemini generateContent / streamGenerateContent 的非流式和流式都转到 Anthropic 账号，结果 200、billed；公网入口和 sup2api-1 直连各测一轮。key 141（分组 19，原生 Gemini）升级前 24 小时成功率 88.93%（失败为上游 400/502），升级后 6/6；key 118 升级前后都是 0 流量。
- **升级须知**：
  - 0.2.0 起跨平台协议转换由账号的“额外开放协议”（`extra_protocols`）决定，未勾选的账号不做转换，客户端收到 404。迁移 0130 把 codex / azure_deployment 原来的 adapted 协议搬了过来（server 上没有这类账号）。
  - 插件协议 2 的包（例如商店插件 azure_openai 0.1.0）不能在 0.2.0 上加载，要等商店发布协议 3 的版本再装回。
- **回退**：0127–0131 单向，内置插件也已升级，不能用反向计划回退，也不能只换回网关。首选修复前进。必须回到 0.1.324 时：两台 stop → 用上面的备份整库恢复（丢失之后的使用记录）→ `.env` 换回 `.env.bak-gw139` → `redeploy -digest 364abe1b4daaa6a9631d8c801db0771734f2456f2be454fcf1d290a0ac53f2d9` → 主节点 `serve -bootstrap` → ccp。
- **ec2pool**（随后，UTC 07:18，北京时间 15:18）：升级到网关 0.1.141 + 核心 0.2.0，同一提交 `354bdd67b`，revision 44 → 45，迁移 0128–0131 已执行（共 131 条）。primary-first 计划因插件 hostCompat 被拦，照 server 停机重新部署：停服 45.5 秒（07:18:16.9–07:19:02.4 UTC），去掉 override 重建时又中断 4.7 秒，停机打断的在途请求记为 499。备份 `/opt/sup2api-gw/backups/sup2api-pre-0.2.0-20261205T071822Z.dump`（83,312,180 字节，sha256 `f5acce57c58d1af73e4449198e1e4153c6010cee01f76f5774285a369840de90`）。6 个启用插件 active、restarts 0，日志 ERROR 0；74 个 codex 账号已由 0130 勾上 `openai.chat`、`openai.images`、`openai.images_edit`，没有 `anthropic.messages`，所以 `/v1/messages` 回 404（升级前也从未成功）。升级前后 15 分钟成功率 99.36% → 99.89%。回退用这个备份整库恢复、`.env.bak-gw140`、`redeploy -digest a18d1d3535e65adaef61ad2513b1b548de0b03c876c64d86e14ce46fb4dfde19`。记录：`.project-files/thread25/deploy-ec2pool-0.2.0.md`，现场文件在 ec2pool `/opt/sup2api-gw/rel020/`。

本次发布包含的改动：

#### 协议转换全覆盖（讨论串 #26；CONVERT-MATRIX §0.1，CONTRACTS §154）

内置平台的 13 个协议之间，凡是有意义的转换都做了。覆盖矩阵、等级和“不做 / 不适用”的理由见 CONVERT-MATRIX §0.1。下面各条按块列出；都无迁移，核心可滚动。

#### Responses WebSocket 经 HTTP 逐轮服务（讨论串 #26 B1；CONVERT-MATRIX §3.5，CONTRACTS §154.3）

- 没有 WebSocket 上游的账号类型（包括声明了 `openai.responses_ws`、插件却没有 `platform.websocket.v1` 能力的类型）现在能服务 Responses WebSocket 客户端：账号开放 `openai.responses_ws` 后，每条 `response.create` 当成一次流式 HTTP 请求，回答的每个事件作为一条 WebSocket 消息发回。上游可以是 HTTP Responses（传输直通，不经 IR，托管工具和加密推理都不丢，good）、chat（good）、Anthropic、Gemini（fair）。
- 会话的模式由第一轮决定：组内有可用的原生 WebSocket 账号时仍走原生，否则走 HTTP。
- 连接内的历史由核心保存：`previous_response_id` 等于本连接上一轮的回答 id 时展开成输入前缀；对不上时回错误事件 400 `previous_response_not_found`，连接保持。展开后超过请求体上限时回 413 `request_too_large`。
- 预热轮（`generate: false`）在本地应答，不发上游、不计费，它的 id 下一轮可以续接。
- 上游流在终止事件之前断开时补一条错误事件 502 `upstream_error`；一轮未结束时再发消息回 409 `response_in_progress`（同原生会话）。
- 每一轮和 HTTP 请求一样调度、换号、计费、写使用记录（每轮一条，`protocol = openai.responses_ws`）；先试上一轮的账号，不可用时可以换号，不必断开。
- 帧成员 `type`、`generate` 在转换前去掉，`strict` 丢失策略下不会因此拒绝。
- 清单检查：`suggestedProtocols` 可以写 `openai.responses_ws`；账号的 `extra_protocols` 可以勾选它。

#### 计数互转：Anthropic ↔ Gemini count_tokens，失败时回退本地估算；vertex 0.2.1（讨论串 #26 B3；CONVERT-MATRIX §8、§9.13，CONTRACTS §154.4、§154.8）

- 计数请求的顺序改成 **原生 → 转换计数 → 本地估算**：账号类型没有客户端的计数端点、但声明了另一个计数端点时，请求转换后发过去（fair），例如 Gemini `:countTokens` 由 Anthropic 账号的 `/v1/messages/count_tokens` 回答。
- 转换计数失败时直接用本地估算作答，**不换号、不报错**：请求转换不了、损失被丢失策略拒绝、上游计数失败都算。使用记录写本地估算。
- 计数协议仍不单独开放，跟随同族生成协议。声明了 `gemini.generate`、没声明 `gemini.count_tokens` 的类型（如 newapi）照常服务 Gemini 计数，不会 404。
- 发往 Gemini 的计数请求一律包在 `generateContentRequest` 里并带 `model`；发往 Anthropic 的只带计数端点接受的成员。
- **vertex 0.2.1**：Vertex AI 的 `:countTokens` 不收 `generateContentRequest` 外壳，插件对 `gemini.count_tokens` 解包成顶层的 `contents`、`systemInstruction`、`tools`、`generationConfig`；不带外壳的请求原样转发。`hostCompat` 不变。
- 清单检查：插件可以在 `converters[]` 里提供计数协议的转换器；`suggestedProtocols` 仍不能写计数协议。

#### IR 1.1：任务类型、嵌入、计数与生图的 IR 字段；注册表按任务配对（讨论串 #26 A0；CONVERT-MATRIX §3.1、§3.3、§4，CONTRACTS §154.1、§154.2）

- **插件契约（只加不改）**：IR 线格式升到 `1.1`，新增任务类型、嵌入选项与嵌入块、计数应答标记、生图选项、图片部件的角色、改写后的提示词。按旧 SDK（IR 1.0）构建的转换器插件照常工作：协商到 1.0 后看不到新字段，普通对话请求不产生新的损失。嵌入、计数请求不会交给 1.0 的插件出站侧（这个类型对这次请求不可用），不会被当成对话发出去。
- **配对**：转换注册表按任务类型和能力配对：嵌入只配嵌入，计数只配计数，生图入站侧只配能出图的出站侧（目前是 Gemini）。插件转换器的任务按协议的 `domain` 推断。现有的对话转换行为不变。

#### 生图转 Gemini：OpenAI images / images edits → Gemini 出图模型（讨论串 #26 B4；CONVERT-MATRIX §9.12，CONTRACTS §154.5）

- 账号开放 `openai.images`、`openai.images_edit` 后，Gemini 账号可以接 `/v1/images/generations`、`/v1/images/edits`（JSON 请求体；multipart 仍回 400）。请求写成 `responseModalities: ["IMAGE"]`，`size` 按 Google 文档换成 `imageConfig` 的 `aspectRatio` 和 `imageSize`（2K、4K）。
- `n` ≠ 1、`response_format: url` 回 400 `unsupported_conversion`，不请求上游。Gemini 没有对应设置的选项记 image 损失：`quality`、透明背景、非 png 格式、压缩率、`partial_images`、遮罩、`file_id` 图片、比例不在列表里的 `size`。`user`、`moderation`、`style` 记 other 损失。
- 回答写成 OpenAI 生图格式；流式在结束时每张图发一个完成事件，生成是 `image_generation.completed`，编辑是 `image_edit.completed`。出图模型思考时的草图（`thought: true` 的图片）不再当成回答。
- Responses 客户端请求 Gemini 出图模型时，图片写成标准的 `image_generation_call` 输出项；chat、Anthropic 客户端仍丢弃图片并记损失。
- 生图协议只和能出图的上游配对（Gemini、以及原有的 Responses 生图工具），不会配到 chat、Anthropic；插件转换器的生图协议入站侧也一样。
- **插件的限制**：清单还不能声明能力，插件转换器的出站侧不提供“出图”能力。所以插件提供的生图入站侧只能配到核心的 Gemini 出站侧，插件的出站侧不会成为生图的目标；要支持得等清单 `converters[]` 能声明能力（CONTRACTS §154.2）。
- 计费见下面“用量路径的筛选求和；Gemini 图片 token”一条。

#### 嵌入互转：OpenAI embeddings ↔ Gemini embedContent / batchEmbedContents（讨论串 #26 B2；CONVERT-MATRIX §9.11，CONTRACTS §154.5）

- 账号开放 `openai.embeddings` 后，Gemini 账号可以接 `/v1/embeddings`；开放 `gemini.embed`、`gemini.batch_embed` 后，OpenAI 账号可以接 `:embedContent`、`:batchEmbedContents`。
- 发往 Gemini 的嵌入请求一律走 `batchEmbedContents`，每条请求写 `model: models/<上游模型>`。`dimensions` 与 `outputDimensionality` 互转。`encoding_format: base64` 由网关按客户端要求写回。向量按 float32 最短十进制写出。
- 一条 Gemini content 含多段文本时，转到 OpenAI 用换行连成一条输入，输入数和向量数一一对应。
- 无法转换的请求回 400 `unsupported_conversion`，不会请求上游。包括 token id 数组形式的 `input`、Gemini 的非文本部件，以及批量里各条 `outputDimensionality` 不一致（含部分缺省）的请求。
- 上游回答的向量条数与输入条数不符，或向量格式不对（含 `null`），按可重试的上游错误处理。
- 有损字段记为 `other` 损失，按转换设置处理：OpenAI 的 `user`，Gemini 的 `taskType`、`title`，批量里与第一条不同的 `taskType`。
- 用量按上游协议读（OpenAI `usage.prompt_tokens`，Gemini `usageMetadata.promptTokenCount`）。上游没给时，OpenAI 客户端看到的 `prompt_tokens` 是 0。

#### 用量路径的筛选求和；Gemini 图片 token 计价（讨论串 #26 C1；CONTRACTS §154.6）

- 用量规则的路径多一种受控写法 `数组.#(键=="值")#.字段`：把数组里键等于值的元素的字段求和，可以作为 `+` 求和的一项。只支持这一种；配额事件和 `usageRequestFields` 不支持。
- `gemini.json` 的用量规则加 `image_input_tokens`、`image_output_tokens`（`usageMetadata` 里 `modality` 为 `IMAGE` 的 token），覆盖 v1beta 与 v1 的四个生成端点。
- **计费口径变化**：原生 Gemini 出图请求、带图片输入的 Gemini 请求，以及经转换到 Gemini 的生图请求，图片部分从此按图片 token 计价（价格表达式写了 `img` / `img_o` 时；没写的仍按文字价）。读的是 `usageMetadata.promptTokensDetails` / `candidatesTokensDetails` 里 `modality` 为 `IMAGE` 的部分。图片 token 是输入、输出 token 的子集，计价时从输入、输出里分出来按图片价算，不会重复计费。此前图片 token 读不到，全按普通输入、输出 token。
- 已知口径：带缓存的 Gemini 图片输入，如果价格同时用到 `cr` 和 `img`，缓存命中的图片份额会被扣两次，目前不处理（CONTRACTS §154.6）。

#### 控制台与接口：协议按类型分组（讨论串 #26 C1；CONTRACTS §154.9）

- “协议与转换”页按类型（对话、生图、嵌入、计数、其他）排序和筛选，矩阵按客户端协议的类型分表；只有入站侧的协议，出站列显示“未提供转换器”。
- 账号表单的“额外开放协议”和批量编辑：可勾选项有多种类型时按类型分小节。可勾选列表自动多出嵌入、生图、`openai.responses_ws` 等新协议。
- 接口：`GET /protocols/matrix` 的格子加 `domain`、另返回 `domains`；`GET /account-types` 的 `selectable_protocols[]` 加 `domain`。

#### 安全：next/web 的 vue-i18n 升到 11.4.25（GHSA-9qc3-h48f-7h96）

- `next/web` 的 `vue-i18n` 与 `@intlify/*` 从 11.4.12 升到 11.4.25。旧版前端 `frontend/` 已单独升级（`95a6aa560`）。

#### chat → responses 经 IR，手写转换器删除（讨论串 #26 P3b；CONTRACTS §83.2，CONVERT-MATRIX §9.9）

- `openai.chat` 客户端经 `openai.responses` 账号（如 codex）的转换改由 IR 两侧组装，手写转换器 `openai_chat_responses.go` 删除，不留开关；等级仍是 good。行为变化逐条列在 CONTRACTS §83.2 的表里，主要是：
  - 以前 400 的托管工具、未知调用或部件、音频部件，现在丢掉并记损失，由账号的丢失策略决定；丢完后对话为空时仍是 400。
  - 历史按 normalize 规则整形：没回答的调用、找不到调用的结果、超长调用 id 不再被上游 400。
  - 请求推理时另要 `summary: "auto"`，客户端能收到 `reasoning_content`。
  - 上游回答 `failed` / `cancelled` 是上游错误；流被切断时以错误块结束，不再静默结束。
- 对其他转换对也生效：
  - 到 `openai.responses` 的请求在 `json_object` 时把系统提示留在 input（developer 角色），Gemini、Anthropic 客户端的 JSON 模式不再被上游 400。
  - 对话中间的 system 消息写成 developer 角色。
  - `moderation`、`prompt_cache_options`、`stream_options.include_obfuscation` 在 chat 与 responses 之间原样带。
  - Responses 上游回 `cancelled` 等非完成状态时报上游错误，不再当成空回答。
  - 丢掉不能转换的部分后对话为空的请求一律 400。
  - 到 chat、responses 上游时，历史里调用的空 `arguments` 写成 `{}`，不合法的写成 `{}` 并记 tool 损失。

#### 文本协议转换缺陷修复（讨论串 #26 t18；CONVERT-MATRIX §9，CONTRACTS §26.5、§83.2）

普查（`.project-files/thread25-full/defects.md`）列出的转换缺陷，主要是以前会被上游 400 的请求：

- 请求侧：
  - 到 chat 上游一律写 `max_completion_tokens`。
  - 到 Anthropic 时 `temperature` 与 `top_p` 只留 `temperature`；结构化输出的对象都补 `additionalProperties: false`。
  - 结构化输出：Anthropic 客户端的 schema 不满足 OpenAI strict 要求时以非 strict 发给 OpenAI；根不是对象的 schema 和 Gemini `text/x.enum` 不再转成结构化输出（记损失）。
  - `json_object` 到 OpenAI 而对话里没有 "json" 时补一句固定提示。
  - Gemini 的 `allowed_tools` auto 写 `VALIDATED`。
  - 空白的文本部件和空消息在整形前去掉，Anthropic、Gemini 不再收到以 assistant 开头的对话。
  - 工具名不符合目标协议规则时改名（定义、调用、`tool_choice` 一致），应答里换回原名。
  - 助手消息里的图片到 Responses、Anthropic 丢掉；OpenAI 只收 png、jpeg、webp、gif。
  - `web_search_options` 只发给 search 模型；chat 上游没有工具时不写 `tool_choice`。
  - chat `input_audio` 与 Gemini 音频互转。
  - 推理预算最多占输出上限的 3/4。
- 应答侧：
  - chat 上游的流式工具块不带 `index` 时按 id 区分并行调用。
  - Responses 客户端不再收到空的 reasoning 项；Anthropic 客户端不再收到缺 `encrypted_index` 的引用（记损失）。
  - 上游 200 却不是回答（空正文、Anthropic 错误对象、没有 status 也没有 output 的 Responses 正文）按上游错误处理。
  - 流内错误事件的类型、状态用客户端协议的词，与 HTTP 错误一致：OpenAI 错误的 `code` 不再是数字状态，Gemini 客户端的过载是 503 `UNAVAILABLE`。
- 网关：
  - 非流式回答读到一半断开时换号重试，都失败时给客户端 502，不再是 404 页面。
  - 应答形式跟客户端走：上游回了另一种形式（SSE / JSON）时收集或展开，用量照常读到。

#### 修复：插件转换器在请求阶段失败时的回答；Responses 被切断的项（讨论串 #25 t257；CONTRACTS §150.4、§150.2）

- 组内能接这次请求的账号都要经插件转换器、而转换器在解析或构造时失败（含超过 `converter_call_timeout_ms`）时，客户端收到 502 `converter_failed`。此前在调度收尾时被当成账号问题，回 503 `no_available_account`，Anthropic 客户端看到的是 529 `overloaded_error`，会白白重试。
- 经转换的 Responses 流被切断时，`response.failed` 的 `output` 里被切断的那一项 `status` 改为 `incomplete`（此前是 `completed`）；已结束的项仍是 `completed`。

#### 插件协议 3：账号插件只声明协议，转换由账号开放；文档按实现改写（讨论串 #25 T5、T6、T9、T12、T14；迁移 0128、0130；**停机升级**，核心与全部插件一起换；CONTRACTS §83.3、§110、§112.18、§121）

这一条汇总协议 3 对运营方和插件作者可见的变化，各部分的细节在下面各节。

- **插件线协议升到 3，Host API 11，第一个核心版本 0.2.0**。第一方插件全部重新构建（`hostCompat: ">=0.2.0 <0.3.0"`）；按协议 2 构建的包在上传、安装、加载时以统一提示被拒。第三方平台插件要用新 SDK 重新构建，迁移对照见 `next/docs/PLUGIN-DEVELOPMENT.md` 第 13 节。
- **清单变化**：账号平台条目必须写 `answer`（`passthrough`：上游回答就是声明协议；`plugin`：插件把回答写成声明协议）。`adapted`、`adaptOptions` 删除，改为账号类型上的 `suggestedProtocols`（建议新账号开放的转换协议）和 `conversionOptions`（转换选项，目前只有 `model`）。插件可以在 `converters` 里提供协议转换器。
- **行为变化：账号类型没有声明的协议一律要在账号上开放**，同平台也不例外。账号多了 `extra_protocols`（“额外开放协议”），对账号的所有模型开放一个转换协议；被“模型的协议限定”条目覆盖的模型只看条目。此前 codex 账号默认服务 `/v1/chat/completions` 和两个生图端点、Azure 经典部署账号默认服务 `/v1/responses`，现在都要账号勾选。
- **存量账号不受影响**：迁移 0130 把这两类账号原来默认开放的协议写进 `extra_protocols`，每个账号升级后服务的模型和协议与升级前相同。升级前跑 `next/deploy/rollback/extra-protocols-precheck.sql`，按 `extra-protocols-release.md` 处理它列出的两类情况（被清空的模型条目、别的插件里用过 `adapted` 的类型）；回滚用 `extra-protocols-rollback.sql`。
- **行为变化：经接口创建账号不带 `extra_protocols` 就不开任何转换**。清单的建议只在控制台新建账号时作为默认勾选；仓库外的批量建号工具要显式带这个字段。
- **行为变化：没写驱动模型的类型收到生图请求，从 400 `unsupported_conversion` 改为 404 `not_found`**。生图转换（`openai.images`、`openai.images_edit` → Responses）需要账号类型在 `conversionOptions[协议].model` 里写驱动模型；没写时这个协议在账号上不可勾选、网关不建路由，组里没有别的账号能服务时按“没有账号服务这个端点”回 404。第一方的 codex 两个类型都写了，不受影响。
- **打包工具 `sub2api-plugin install`**：`--grant`、`--ack-answer-risk` 不带 `--approve` 时报错（此前被静默忽略，只做审查）；核心以 `permission_denied` 拒绝授出宿主权限时，多打印一行 `host_permissions: …`，写明是哪些宿主权限缺对应的 `plugin:grant:*`。
- **文档**：CONTRACTS §83.3、§109、§110、§112（新增 112.18 汇总）、§121、§122 按协议 3 改写；CONVERT-MATRIX §3（事件级接口改名 `eventReader` / `eventWriter`）、§5.1（选路不再区分同平台与跨平台）；`PLUGIN-CODEX.md` 新增第 35 节（0.4.0）；`AGENTS.md` 的“最近的大改动”补上 §147–§153。

#### 修复：Gemini 数组分帧的流被切断时数组没有闭合（讨论串 #25；无迁移）

- 经转换的流式回答在中途被切断（上游断开、流空闲超时）时，Gemini 客户端用数组分帧（`streamGenerateContent` 不带 `alt=sse`）收到的响应体，在错误元素之后现在会闭合数组，仍是合法 JSON。此前只在上游正常结束时闭合，被切断时错误元素之后缺 `]`。
- 没有经过转换的 Gemini 数组流不变：被切断时没有错误元素，数组保持不闭合。
- 补了测试：Responses、Gemini（SSE 与数组）、Anthropic 客户端的流被切断时，各以自己协议的错误事件结尾（CONTRACTS §150.2）。

#### bedrock：非 Claude 模型走 Converse（讨论串 #25 S8；无迁移；CONTRACTS §152）

- **bedrock 账号可以提供 Nova、Llama、Mistral、DeepSeek 等模型**，对外仍是 anthropic 平台的 messages 协议。最终模型 id 是 ARN 或含 `anthropic.` 的走 InvokeModel（与之前相同），其余走 Converse/ConverseStream，请求和回答由插件改写。
- **使用方法**：默认模型表仍只有 Claude。在账号的模型列表和模型映射里加模型（如 `nova-pro` → `amazon.nova-pro-v1:0`），并**先按对外模型名配价格**。ARN 指向非 Claude 模型时仍走 InvokeModel、会被 Bedrock 拒绝，要用就写模型 id 或推理配置 id。
- **限制**：走 Converse 时图片和文档只接受 base64，URL 形式直接返回 400；Anthropic 的服务端工具（web_search 等）返回 400；thinking 只对 Nova 2 生效；缓存标记只对 Nova 生效。Nova 2 高档推理（high）时不发客户端的 `max_tokens`（Nova 2 不接受），输出长度不受客户端限制，费用可能比预期高。对话历史里有工具调用时，`tool_choice: none`（或没带 `tools`）仍会把工具定义发给 Bedrock（Bedrock 要求），模型仍可能调用工具。
- **行为变化**：不含 `anthropic.` 的非 ARN 模型 id（包括没映射成 Bedrock id 的 Claude 名）以前发给 InvokeModel 被拒，现在发给 Converse。
- 未用真实 AWS 账号验证，发布前需要冒烟：Claude 一个模型（InvokeModel 流式与非流式）、Nova 与 Llama 各一个（Converse）。

#### 计费与审计收口：使用记录写明谁转换、谁写的回答（讨论串 #25 T13；无迁移，可滚动；CONTRACTS §153）

- **计费口径不变，并有测试固定**：账单只从账号类型声明协议的回答里读，在转换之前。原生或转换、上游直通或插件负责回答，四种方式下同一个回答的账单相同。
- **使用记录多了 `answer_source`**（`GET /usage`、`GET /usage/:id`，自助视图不给）：`plugin` 表示回答由账号类型的插件写出，否则是 `passthrough`。
- **插件负责回答的请求记下上游回答的字节数和 SHA-256**（`anomalies.answer`，不存内容），与插件回答的字节数并列，供事后核对插件是否如实转写。它不算异常，不进汇总的异常计数。
- **转换的请求记下两侧转换器的提供者**：`conversion.inbound`、`conversion.outbound`（`{provider, version, third_party}`），便于定位是哪个转换器写坏了回答。
- **告警**：插件写的回答里读不到用量时，除了按未上报处理（不计费），另记一条告警日志，写明插件、账号和回答字节数。
- 未做：控制台使用记录的徽标（设计 §UB.9，属前端 F7）。

#### 插件负责回答：核心驱动 `ExecuteStream`，bedrock 改由插件回答，核心不再解分帧（讨论串 #25 T7 + S7；无迁移，可滚动；CONTRACTS §151）

- **回答不是声明协议的账号类型由插件写回答**：清单 `answer: "plugin"` 的类型，每次尝试经 `ExecuteStream`：核心发送插件构造的上游请求，把上游回答原样交给插件，插件写出声明协议的回答，之后的用量读取、协议转换、扣首事件与普通回答相同。插件给出回答头之前可以报失败并带分类，核心立即中止上游请求并换号；这之前插件崩溃、出错或超过空闲时限算插件失败，**不冷却账号**。慢客户端经流量控制拖慢插件和上游，核心不堆积回答。
- **bedrock 改为 `answer: "plugin"`**（不升版本号）：AWS event stream 在插件里解成 Anthropic SSE，交回的字节与此前核心解出的逐字节相同。**行为变化**：流里第一个内容之前的异常帧按 AWS 异常类型给状态后分类（throttling 429、validation 400、modelTimeout 408、modelStreamError 424、internalServer 500、serviceUnavailable 503），此前一律当作流错误；上游流中途断开时客户端会先收到一个 Anthropic `error` 事件。
- **插件协议**：`UpstreamRequest.response_stream`（字段 7）删除、字段号保留；SDK 的 `Upstream.ResponseStream`、`awseventstream.FormatChunk` 删除。自己写的插件用了它们的要改成实现 `pluginsdk.Answerer`（见 PLUGIN-DEVELOPMENT.md）。
- **两个新的网关设置**（`/settings/gateway`，默认 0 即不限，可设 1000–3600000 毫秒）：`plugin_answer_idle_timeout_ms`（核心等插件下一帧的最长时间）；`converter_call_timeout_ms`（插件转换器一次调用的时限：解析、构造请求各自整体，回答流里核心每次等插件的一帧；超时算转换器失败，计入它的失败计数，客户端收到的和转换器其它失败一样；改设置不用重启，CONTRACTS §150.2）。
- **回答由插件写的账号类型，账号测试走真实请求的路**：核心写一个最小请求（一句 `hi`、16 个输出 token、非流式）交给插件回答，不再调 `BuildTestRequest`。
- **行为变化：流内错误的状态统一到一张表**（`canon.ErrorStatus`）：`overloaded_error` 一律 529；认不出类型的流内错误是 500（此前部分路径 502 或 503）；`rate_limit_exceeded`、`insufficient_quota` 是 429；`FAILED_PRECONDITION` 是 400。账号类错误码（`invalid_api_key`、`account_deactivated` 等）仍换号。
- **OpenAI 形状的错误体带上游的错误码**：经转换的错误里，上游给的非数字错误码写进 `error.code`。
- **流中断的日志写真实原因**：经转换的流被空闲超时、总时限、客户端离开或插件切断时，日志 `gateway: response interrupted` 的 `reason` 分别写明，不再一律记成 “upstream stream ended unexpectedly”；只流式上游没给任何事件就结束时不再打一条空的错误事件日志。
- **内部**：`server/internal/pluginanswer`（一次 `ExecuteStream` 的帧会话）；mock 上游加 `POST /lines`（按行 JSON 的假上游，E2E 用）。

#### 控制台：插件列表与详情显示转换器是否生效（讨论串 #25 F6；只改前端）

- **插件列表**：状态列显示“N 项转换器未生效”，悬停逐行给出“协议 侧：原因”，点击进入插件详情的转换器页签；插件自己负责回答时，名称旁显示“回答经插件”。
- **插件详情**：声明了转换器的插件多一个“转换器”页签（协议、侧、状态、原因、所有者、当前生效的提供者；只读，切换在“协议与转换”页做），有未生效的转换器时页面顶部给出提示；概览显示 SDK 版本和该版本的已知问题。
- **停用与卸载**：插件替换了别人的入站转换器时，确认框写明哪些协议会回退到所有者；卸载协议的所有者、而且有账号开放了这些协议时，卸载弹窗列出协议和账号数。

#### 批准“插件负责回答”的版本需要 plugin:grant:high（讨论串 #25 t149；无迁移；CONTRACTS §148.4）

- **行为变化**：版本带来新的高风险回答项（插件自己写回答，或提供转换器）时，批准它的人要有 `plugin:grant:high`；没有则 403 `answer_risk_forbidden`。此前只要 `plugin:install` 就能批准。校验点是 consent 接口和带 consent 的安装（上传、商店）。
- 启用、升级沿用已有批准，不校验这项权限；内置插件不受影响；升级没有带来新风险项的不要求。
- 控制台：没有这项权限时，审查页的回答风险卡写明需要的权限，批准按钮禁用。
- 审查结果的 `converters[].default_choice` 回显版本上已存的选择（此前固定为 `keep`）。已批准的版本再次打开审查页时默认值就是上次的选择，不改直接批准不会把“替换”改回“保留”。
- 控制台：已批准的版本里“现在没有提供者”的入站侧，启用或升级时显式带 `keep`，与页面文案一致；当前用户不能发起启用或升级时，提示转换器的选择这次不会保存；回答风险每一条的底色跟随它的级别，不认识的级别按高风险显示。

#### 控制台：插件审查页的转换器选择与回答风险确认（讨论串 #25 F5；只改前端，无迁移）

- **转换器卡**：版本声明了转换器时，审查页在"提供的内容"之后列出每一侧。入站侧已有转换器的，让管理员选"保留现有"（默认）或"替换为新插件的"，并写明受影响的端点数和账号数；出站侧重复的只提示不生效。替换内置转换器要在批准时再确认一次，对话框逐项列出协议、端点、账号类型和账号数，取消则留在页面、选择不变。
- **回答风险卡**：插件自己写回答（`answer=plugin`）或提供转换器时显示，写明回答内容和用量数据由插件交回。新增的高风险项要单独勾选确认才能批准，这个确认与"新增高风险宿主权限"的确认各算各的；升级没有带来新的此类风险时只列出、不再要求确认。
- **提交**：上传、商店、已登记版本三条来路都把 `converter_choices`（只含选了替换的项）和 `confirm_builtin`（二次确认过才带）放在 consent 体里；随后的启用或升级请求带同样两个字段。此前已批准过的版本不再提交 consent，选择只随启用或升级带上。
- **结果提示**：有转换器未生效时提示"N 项转换器未生效"；内置转换器因未确认而没有替换时给警告。以启用或升级的响应为准，没有发起时以 consent 的响应为准。
- "提供的内容"多一行"转换器"；账号类型下回答经插件的平台标"回答经插件"。

#### 打包工具：`validate`、`install`、旧契约提示列出字段（讨论串 #25 S9b；无迁移；CONTRACTS §149）

- **新命令 `sub2api-plugin validate --dir <插件目录>`**：按安装宿主的规则检查清单和它引用的文件，不需要先构建。
- **新命令 `sub2api-plugin install --server <核心地址> [--approve] <file.s2plugin>`**：让核心审查安装包并打印结果；带 `--approve` 时批准安装（版本被批准，不启用）。批准行为与控制台一致：被管理员撤销过的宿主权限默认不授出，要用 `--grant <id>` 显式授出；审查里有新增的高风险项（插件负责回答或带转换器）时要同时带 `--ack-answer-risk`，且访问密钥要有 `plugin:grant:high`。`--replace-converter <protocol>:inbound` 让插件的转换器接管该协议的入站侧，替换内置协议还要 `--confirm-builtin`。访问密钥放在 `SUB2API_ACCESS_KEY`，二次验证用 `--verify-code` 或 `SUB2API_PASSWORD`。
- **旧契约提示**：账号平台条目写了 `adapted`、`adaptOptions` 或缺 `answer` 的清单，工具给统一的“需用新 SDK 重建”提示，并在其后列出具体字段。
- `pack`、`validate` 打印清单检查的告警（如 `converter_duplicate`：转换器的协议不归本插件，要管理员选择后才生效），不因此失败。
- `build` 对 `sdk/irconv/canon` 的导入检查改为按每个目标平台各查一次。
- `sdk/manifest/check` 新增 `Check`（一次运行同时给出问题与告警）、`OutdatedFields`（旧契约提示连同字段）。

#### 插件转换器接入网关（讨论串 #25 T8；无迁移；CONTRACTS §150）

- **插件提供的转换器开始生效**：清单声明了 `converters` 和能力 `platform.converter.v1` 的插件，它的 `ConverterService` 被包成和内置协议同形的两侧，进入本节点的转换注册表。插件自己平台的协议默认生效；别人协议的入站侧要管理员选择（§148）。
- **插件协议改动（协议 3 尚未发布）**：`ConverterService` 的两条回答流新增确认帧 `ConvertAck`，插件每处理完一个输入帧回一个，核心严格计数。IR v1 的 `BlockStart`、`Signature` 事件新增 `client_token`：核心在签名出现的那个事件上算出 gts1 令牌交给插件 writer，流式回答里开流之后才到的签名也不丢。SDK 自动发送 ack；按旧 SDK 构建的转换器插件要重新构建。
- **转换器失败的处理**：插件转换器报错、帧序不对或事件违反 IR 不变式时回 502，不换号、不冷却账号。请求阶段（解析、构造）失败且没有别的账号可用时回 502 `converter_failed`。回答的转换挂在这次尝试的 context 上：客户端断开后按 `continue` 策略续读时转换照常进行；上游超时只切上游交换，转换器的流不随之取消。
- **行为变化：经转换的流式回答被截断时先写错误事件**：上游超时、流空闲超时或上游中途断开时，客户端先收到自己协议的错误事件（`upstream stream ended unexpectedly`）再结束，内置转换器与插件转换器相同；此前内置转换器让流直接停住，插件转换器的流随超时被取消。
- **健康统计**：每个节点统计最近 1 小时本节点对插件转换器的调用与失败，`GET /protocols` 的 `health` 和 `converter_unhealthy` 警告、通知由此而来。数字只是应答节点自己的；context 已结束的调用、插件排空或重启期间没被接下的调用不计失败。新增 node 任务 `core.converters.health`（每分钟）。
- **`ir_version_mismatch`**：插件 SDK 的 IR 主版本与核心不同（或没有报告）时，它的转换器不生效，协议页给出这个原因。
- **插件列表与详情的 `sdk_version` 有值了**：取应答节点上插件进程握手时报告的 SDK 版本；`advisories` 仍为空。
- **内部**：网关和账号模块改为从 `converters.Service` 取"当前生效的注册表"，插件 generation 或管理员选择变化时重新绑定。
- **未做**：插件出站侧返回的 `path_suffix`、`headers` 网关还不能带给上游，返回了就按转换器失败处理。

#### 控制台：协议转换界面的走查修复与手机布局（讨论串 #25 F8；只改前端）

- **“协议与转换”页在手机上**：视图切换（协议列表 / 转换矩阵）单独占一行，不再盖住“筛选”按钮。协议抽屉里只有所有者一个提供者时，不再显示一个点不了的“切换为选中的提供者”按钮。所有者已不存在、当前没有提供者时，启用确认不再出现空的“从 … 切换”。
- **安装审查页、插件设置页底部的操作条在手机上**：提示文字保持可读宽度，按钮换到下一行。
- **插件的转换器**：所有者、当前生效的提供者显示插件名称而不是 key（插件详情、账号详情的端点列表、使用记录）；“未生效”原因与“协议与转换”页用同一套文案；卸载确认里的回退提示改成“卸载后…”；已停用插件的转换器（包括已选中、等插件启用的）不再计入“N 项转换器未生效”。
- **账号表单**：“已按插件建议预先勾选”的提示在勾选与建议不同时隐藏；新建账号时切换认证方式，如果两种类型的协议相同而建议不同，没动过的勾选会换成新类型的建议；插件没有建议值的类型不再显示“恢复插件建议值”。批量编辑“替换为”的说明补上“已失效的勾选会一并清掉”；类型的端点列表里跨平台分组的小字改为“默认不提供，需在账号上勾选额外开放协议或为模型开启”。
- **粘性规则**：协议下拉框不再伸出自己的栏位盖住“模型”输入框。
- **审查遗留**：安装审查页的“现有转换器”显示插件名称（内置的显示“内置”）；没有 `plugin:read` 权限的页面不再为了取插件名称去请求 `GET /plugins`，直接显示插件 id；插件超过一页时名称也取全。新建账号切换认证方式时，如果勾选已被改过，“已按插件建议预先勾选 N 项”不再显示。类型定义和 mock 里删掉控制台已不读的 `inactive_converters`。
- **手机布局测试**（`web/e2e/phone-layout.test.mjs`）覆盖协议页两种视图、协议抽屉三个页签、带转换器的审查页、插件转换器页签，以及账号编辑、批量编辑、粘性规则三个对话框。

#### 控制台：通知类型徽标、两个时限、粘性规则的协议名、使用记录的转换器与回答来源（讨论串 #25 F7；只改前端）

- **系统设置 › 通知**：投递记录的主题前显示通知类型徽标（转换器未生效、转换器已回退、转换器异常）；没有 `kind` 的记录照旧，控制台不认识的类型显示原始值。
- **系统设置 › 网关**：新增“插件回答空闲时限”“转换调用时限”两个毫秒输入（`plugin_answer_idle_timeout_ms`、`converter_call_timeout_ms`），0 表示不限，否则 1000–3600000；范围由后端校验，错误显示在对应字段下。
- **粘性规则的协议**：选项和已选项显示协议名（与账号表单一致，如 “Chat Completions”），协议 id 在悬停提示里；通配和未知协议仍显示原文。插件平台的协议在插件启用后出现在对应平台分组下。
- **使用记录**：转换等级徽标的悬停提示追加“入站 X · 出站 Y”（转换器的提供者与版本），详情的协议转换卡列出两侧转换器；`answer_source` 为 `plugin` 的记录加“回答经插件”徽标。这些字段由后端计费与审计收口（T13）提供，没有时不显示。
- **清理**：转换等级不再有“不推荐”（内置转换器不产生，使用记录的转换筛选里也去掉）；使用详情里“带 1: 前缀的路径属于第 2 跳”的提示删除（两跳组合已删）。

#### 控制台：账号表单的“额外开放协议”卡（讨论串 #25 F2；只改前端）

- **“协议与模型”页签多了一张“额外开放协议”卡**：列出账号类型不直接支持、要经协议转换才能服务的协议（`selectable_protocols`），分“同平台 / 其他平台”，每行显示目标协议、转换等级、转换器由谁提供、有损说明。勾选保存到账号的 `extra_protocols`，对账号的所有模型生效。
- **新建账号按插件建议预先勾选**，并提示“已按插件建议预先勾选 N 项”；编辑已有账号不套用建议值。保存请求一定带 `extra_protocols`（没勾也带 `[]`）。
- **原“本平台协议”卡改名“声明协议”**，只列账号类型声明的协议。原来算“适配”的协议（如 codex 的 Chat Completions）移到“额外开放协议”卡。
- **提示**：已勾选但当前没有转换器的协议单独列出，可移除也可保留；模型规则盖住勾选时给出提示（有“其余模型”规则时对所有模型都不起作用）。
- **控制台不再有 `adapted`**：协议列改由 `declared_protocols` 和 `selectable_protocols` 给出，不再从 `endpoints` 推；“两次转换”的提示删除。页签摘要改为“声明协议 1/1 · 额外开放 3 · 限定 2 个模型”。
- 未做：批量编辑里的“额外开放协议”字段（设计 §UB.1.5）、账号详情端点列表的新字段展示（§UB.1.6 第二行）。

#### 协议转换的控制面接口（讨论串 #25 T11；迁移 0131，只加三列，可滚动；CONTRACTS §148）

- **新接口**：`GET /protocols`、`GET /protocols/matrix`、`PUT /protocols/:protocol/converters/inbound`（带 `dry_run` 时只返回影响面；替换内置协议未带 `confirm_builtin` 回 409 `builtin_replace_unconfirmed`）、`GET /protocols/:protocol/accounts`、`GET /protocols/events`。控制台菜单的插件组多一项"协议与转换"（页面由前端任务提供）。
- **插件预检与安装**：审查结果新增 `converters`、`answer_modes`、`risks`、`warnings`。批准、带批准的安装、启用、升级的请求可带 `converter_choices` 和 `confirm_builtin`；选择存在版本上（迁移 0131），**版本启用成功后才写入转换器选择**，并在有转换器未生效时发一条 `converter_inactive` 通知。
- **行为变化**：非内置插件的升级如果新带来"插件写回答"或"提供转换器"这两类高风险项，不再自动沿用旧版本的批准，要管理员重新批准。
- **行为变化**：`POST /plugins/:key/enable`、`/upgrade` 的响应在 rollout 字段之外多一个 `warnings` 数组。
- **账号类型与账号**：`GET /account-types` 新增 `declared_protocols`，`selectable_protocols` 每项新增 `label`、`family`、`inbound`、`outbound`、`lossy_hints`、`legacy`，顺序改为"本平台 → 其他内置平台 → 插件平台"；账号的 `served_protocols` 每项新增 `inbound_provider`、`outbound_provider`。
- **插件列表与详情**：新增 `converters`、`inactive_converters`、`answer_modes`、`sdk_version`、`advisories`（目前恒为空）。
- 全集群任务 `core.converters.reconcile` 现在同时负责写入安装时的选择，标题改为"同步转换器选择"。

#### 回答管线：网关直接驱动转换两侧，错误体按客户端协议渲染（讨论串 #25 T4；无迁移，可滚动；CONTRACTS §147）

- **OpenAI、Gemini 客户端经转换拿到本协议形状的错误体**：经转换的路由上，上游端点的错误格式和客户端端点不同时，上游 HTTP 错误按客户端端点的格式渲染（此前只有 Anthropic 客户端这样做，其他客户端原样拿到别家的错误体）。两者相同（chat 与 Responses）时仍原样透传。
- **所有经 IR 转换的路由都扣首事件**：以前只有 Gemini 上游。上游在 200 之后、第一个内容之前报错或断流时换号重试，客户端只看到成功的那次回答。流内错误事件不带状态码时，交给插件分类的状态由错误类型反推（`overloaded_error` 529、`rate_limit_error` 429、`invalid_request_error` 400 且不换号），类型原样保留。
- **行为变化：扣首范围扩大后，响应头和首个事件要等到第一个内容块才发出**。经转换的流式请求在上游给出第一个内容块（文本、推理、工具调用、图片）或结束之前，客户端收不到响应头和任何事件，期间上游的 `ping` 不透传；首字节时间因此等于上游的首个内容时间。
- **Gemini 客户端收到 529 时状态名为 `UNAVAILABLE`**（此前是 `INTERNAL`），与转换器写流内错误时一致。
- **只流式上游的终止事件没有 `response` 对象**：流里一个内容块都没有时仍回 502 并换号；有内容块时由协议的 Writer 写出回复。
- **只流式上游的收集改由协议的 Reader 完成**：网关里手写的 Responses 聚合已删除；原生客户端拿到的仍是上游终止事件里的 `response` 对象原样。任何有两侧的协议都可以声明 `streamOnly`。
- **count_tokens 本地估算在 IR 上数**：协议有入站侧就有本地估算；估算值与此前有小的出入（角色用词、Gemini `functionResponse` 只数结果文本）。请求要能被生成协议的解析器接受（如 Anthropic 请求要有 `model`）。
- **内部**：回答以 `answer` 进入管线（为插件负责回答做准备）；流式转换不再有“事件 → 字节 → 再分帧”的往返；流尾最后一个事件后面没有空行时不再丢失；`Loss.Note`、`UpstreamError.RetryAfter`。

#### `grok_build` 0.1.2 与 `sub2api-grok-cli`：对齐 `codex` 的「核心 / 插件本体 / Rust CLI」职责隔离，新增懒过期对话池与会话 TTL 轮换（无迁移，可滚动）

- **职责边界收口与随包 Rust CLI 懒过期池（`next/grok-cli/src/session_pool.rs`）**：核心保持零 Grok 专属代码；Go 插件本体移除进程级 `bootNonce` 会话生命周期状态，专注协议转换、固定每账号 `x-grok-agent-id` 与设置透传（内部头 `x-sub2api-grok-pool-size`、`x-sub2api-grok-pool-ttl-min`，默认 `4` 槽位 / `240` 分钟，可在设置页调整）；`sub2api-grok-cli` 发出前一律剥离内部配置头，并以 `mini-moka`（`time_to_idle` 惰性过期）维护每账号有界 `x-grok-conv-id` 对话槽位池及 `x-grok-session-id` 滑动空闲轮换。见 [PLUGIN-GROK-BUILD.md](next/docs/PLUGIN-GROK-BUILD.md)。

#### `codex` 0.3.12 与 `sub2api-codex-cli`：修复会话 ↔ 根轮次亲和、多级子代理链、`memory` 请求豁免与 UUIDv7 时间序对齐（无迁移，可滚动）

- **会话 ↔ 根轮次防跨会话漂移与多级子代理精确对齐**：`root_turns` 溢出复用优先选择属于当前出站会话（`owner_session`）的活跃槽位；`root_turn_id` 优先按 `orig_root_turn_id` 收敛并保持子代理 `parent_turn_id` 与父轮次真实出站 `turn_id` 一致；对 `request_kind == "memory"` 请求跳过 `root_turn_id` 分配与注入，并保持 `thread_id <= context_window_id <= root_turn_id < turn_id` 的 UUIDv7 时间序单调。见 [PLUGIN-CODEX.md](next/docs/PLUGIN-CODEX.md) 第 34 节。

#### `codex` 0.3.11 与 `sub2api-codex-cli`：新增 5 槽位 / 10 分钟 `root_turn_id` 懒过期池，消除并发单轮对话 `429 turn_rate_limit_exceeded`（无迁移，可滚动）

- **独立 `root_turn_id` 有界池与 `turn_id != root_turn_id` 收敛**：针对线上实证确认的上游“每账号 10 分钟最多 5 个 `root_turn_id == turn_id` 根轮次”限流，在 `sub2api-codex-cli` 中提炼共享 `SlotPool`（`mini-moka` `time_to_idle` 懒过期），为每个账号额外维护独立的 `root_turn_id` 槽位池（插件设置默认 `turn_pool_size = 5`、`turn_ttl_minutes = 10`，可调 `0..64` 槽位与 `1..1440` 分钟，`0` 为关闭）：
  - 有空槽位或空闲超过 10 分钟懒过期时自动签发全新 UUIDv7 `root_turn_id`，10 分钟内超出 5 个并发根轮次时按 LRU 复用活跃槽位（子代理优先与父轮次共享同一 `root_turn_id`）并自动保证 `turn_id != root_turn_id`；`session/thread` 池与 `root_turn_id` 池互不耦合、可各自独立配置与关闭。见 [PLUGIN-CODEX.md](next/docs/PLUGIN-CODEX.md) 第 33 节。

#### `codex` 0.3.10 与 `sub2api-codex-cli`：每账号固定 `installation_id` 与随包 Rust CLI 懒过期 4 槽位会话池，缓解 `turn_rate_limit_exceeded`（无迁移，可滚动）

- **每账号固定 `installation_id`**：Go 插件不再对客户端传入的 `client_metadata.x-codex-installation-id` 做加盐衍生，每个账号对外始终固定发送自身专属的 `installation_id`，消除多来源/多 API Key 代理请求导致的单账号百级 `installation_id` 膨胀。
- **随包 Rust CLI 懒过期会话池（`mini-moka`）**：Go 插件仅负责协议转换、凭证、`installation_id` 与参数透传，由 `sub2api-codex-cli` 使用 `mini-moka`（`time_to_idle` 惰性过期，无后台定时线程）为每个账号维护有界出站会话槽位（插件设置默认 `session_pool_size = 4`、`session_ttl_minutes = 240`，支持在插件设置页调整 `0..64` 槽位与 `5..1440` 分钟空闲 TTL，`0` 为关闭）：
  - 每次命中槽位均自动滑动延长空闲 TTL；当存在空槽位或槽位空闲超时惰性过期时，自动签发全新 UUIDv7 ID 实现周期性自然刷新；
  - 并发逻辑会话超出槽位上限时复用最久未用（LRU）活跃槽位并规避父子线程同槽冲突，一致收敛出站 HTTP 头、JSON 体 `prompt_cache_key` 与 `client_metadata` / `x-codex-turn-metadata` 会话链；`TurnStateStore` 与 `ReasoningCache` 仍按逻辑 `thread-id` 隔离，多并发会话共享出站槽位绝不串状态。见 [PLUGIN-CODEX.md](next/docs/PLUGIN-CODEX.md) 第 32 节。

#### `codex` 0.3.9 与 `sub2api-codex-cli` 0.173.0：对齐官方 `openai/codex` `0.173.0`、按操作系统内置默认与自定义终端预设，并补齐 `x-codex-turn-metadata` 全量 22 键与沙箱系统家族对齐（无迁移，可滚动）

- **全链路升级至官方 `codex-rs` `0.173.0`**：对照 `openai/codex` `rust-v0.172.0..rust-v0.173.0` 源码差异，将出站 `version` 请求头、默认 `User-Agent`（`codex_cli_rs/0.173.0 (<OS>; <arch>) <terminal>`）、原生前端内置环境预设（兼容解析旧版 `0.172.0` 已存预设）与随包 `sub2api-codex-cli` 版本统一升至 `0.173.0`；独立 CLI `wire.rs` 同步对齐官方 `0.173.0` 剥离 `client_metadata.mcp_attribution`，并将入站 `x-codex-turn-metadata` 中携带的旧版 `"codex_version"` 统一归一化为 `"0.173.0"`，消除头与元数据版本混搭；会话锚点与缓存亲和保持不变。
- **按系统内置默认与常见终端/Shell 预设并支持自定义终端输入（`codex` 0.3.8）**：无 `TERM` 环境变量的容器/后台环境不再回退末尾 `unknown`（按宿主系统自动回退默认终端 `xterm-256color` / `Apple_Terminal/455` / `WindowsTerminal`）；插件全局设置与单账号编辑器的 `UserAgentPresetPicker` 按操作系统内置默认终端项与常见终端/Shell 选项（如 Windows 默认 `WindowsTerminal` 及 `powershell`、`pwsh`、`cmd` 等，macOS / Linux 内置 `zsh`、`bash`、`fish` 等，移除 `unknown` 项），同时在“终端与 Shell”中支持“自定义终端 / Shell…”输入任意终端标识且保持所选系统与版本不变。
- **`x-codex-turn-metadata` 全量 22 键对齐与跨系统沙箱家族防漏（`codex` 0.3.9）**：将 `windows_elevated`、`bwrap`、`linux_bubblewrap` 及非标 `seccomp`/`linux` 一并纳入按出站 `User-Agent` 操作系统家族自动对齐（消除客户端本地系统沙箱标识与全局/单账号预设 `User-Agent` 系统不一致），并为未带 `client_metadata` 的外接 `"turn"` 请求自动补齐缺省 `sandbox_mode`、`history_initialization`、`thread_source`、`turn_trigger` 与 `analytics_enabled`，使外接 API 与官方 Codex 客户端出站 `x-codex-turn-metadata` 22 键完全一致。见 [PLUGIN-CODEX.md](next/docs/PLUGIN-CODEX.md) 第 31 节、CONTRACTS §143.2。

#### `codex` 0.3.6 与 `sub2api-codex-cli`：移除默认提示词注入，修复 `zstd` 桥接下 `x-codex-turn-state` 自动回放与异常驱逐，新增上游 `reasoning.encrypted_content` 推理签名缓存与无状态自动回填（无迁移，可滚动）

- **移除默认提示词注入（`codex` 0.3.6）**：移除 0.3.2 起对非官方 Codex 客户端请求默认注入的 `You are Codex...` `developer` 身份句与当日 UTC `<environment_context>` `user` 块（同时移除仅用于该判断的 `passHeaders` `user-agent` / `originator`），保留调用方原始系统/开发者提示词与输入消息结构；`Responses Lite`（`additional_tools`）、推理档位与 `minimal -> low` 归一化、`reasoning.summary: "auto"`、`text.verbosity`、无状态会话锚点及 `input[i].id` 规范化清洗全部保留不变。
- **修复 `Content-Encoding: zstd` 桥接请求下 `x-codex-turn-state` 自动回放与流内异常驱逐（`sub2api-codex-cli`）**：核心 `clitransport` 按 `ZstdCompressionRule` 预先压缩 `/backend-api/codex/responses` 请求体后，`sub2api-codex-cli` 先透明解压 JSON 再执行回合锚点扫描与 `x-codex-turn-state` 自动回放（修复此前因 `has_content_encoding` 跳过扫描导致无状态多步工具续接未回放 `x-codex-turn-state` 的问题），并在同轮续接返回 `200` 但未下发新头时刷新 TTL，在上游返回非 2xx 或 SSE 流内出现 `error` / `response.failed` 事件时立即驱逐失效路由令牌。
- **上游 `reasoning.encrypted_content` 推理签名自动缓存与无状态回填（`sub2api-codex-cli`）**：旁路观测上游 SSE `response.output_item.done`（支持明文、`gzip`、`zstd` 流）中的合法 OpenAI Fernet `reasoning.encrypted_content`（`gAAAA...`），按 `(account_scope, thread_id)` 关联后续 `function_call` / `custom_tool_call` 的 `call_id` 与 `assistant` 消息文本摘要缓存（2 小时 TTL，跨账号严格隔离）；后续多轮对话或工具调用续接（如 `/v1/chat/completions` 转换丢失 `encrypted_content` 或下游转发站剥离签名）缺失对应 `reasoning` 项时，自动按序幂等回填至目标消息或工具调用前并重新按 Zstandard level 3 压缩发出。见 [PLUGIN-CODEX.md](next/docs/PLUGIN-CODEX.md) 第 30 节、CONTRACTS §143.2。

#### `codex` 0.3.5：GPT-6 / GPT-5.6 模型自动兼容旧版 `minimal` 推理档位、对话参数逐项幂等检查补齐与 `reasoning` 回放外层 `rs_*` ID 剥离及外源密文清洗（无迁移，可滚动）

- **GPT-6 / GPT-5.6 旧版 `minimal` 推理档位自动兼容（`0.3.5`）**：当下游客户端传入旧版 GPT-5 的 `reasoning.effort: "minimal"`（或顶层 `reasoning_effort: "minimal"`）调用仅支持 `low` 及以上档位的模型（`gpt-6*`、`gpt-5.6*`、`gpt-daybreak*`、`codex-auto-review`）时，自动归一化为 `"low"` 并同步 `x-codex-turn-metadata.reasoning_effort`，消除上游 `400 Unsupported value: 'minimal' is not supported`。
- **对话请求逐字段幂等检查补齐，不再因 `originator` / `client_metadata` 整包跳过（`0.3.4`）**：针对部分下游 Go 中转站（如 `User-Agent: Go-http-client/2.0`）自行附加 `originator: codex_cli_rs`、`client_metadata` 或部分提示词却漏开 `Responses Lite`、漏传 `<environment_context>` 或在高 `reasoning.effort` 下漏传 `reasoning.summary: "auto"` 的场景，改为对除生图、`compaction_trigger`/空输入及 `memory_consolidation` 外的全部对话请求逐字段真实检查并仅补缺失项：未显式传 `x-openai-internal-codex-responses-lite: false` 时按模型与工具兼容性自动启用 `Responses Lite`（打包 `additional_tools`、保持已有 `additional_tools` 幂等）；逐子字段补齐缺省 `reasoning.effort`、`reasoning.summary: "auto"`、`reasoning.context: "all_turns"` 与 `text.verbosity`；对非官方 Codex `User-Agent` 全文去重检测并补齐缺失的 `You are Codex...` 或 `<environment_context>` 块。
- **`reasoning` 回放条目剥离外层 `rs_*` ID 并清洗外源 `encrypted_content`（`0.3.4`）**：在 `store: false` 下始终剥离 `input` 中 `reasoning` 条目的外层 `id`（由 OpenAI 直接从合法 `gAAAA...` Fernet `encrypted_content` 密文内部恢复权威 `item_id`，彻底消除下游中转改写/错配 `rs_*` ID 触发的 `400 invalid_encrypted_content: Encrypted content item_id did not match the target item id`，并保留多轮前缀缓存命中），同时自动剥离非 OpenAI 格式的外源签名（如 Anthropic `Eqgf...` 或火山方舟密文）并补齐 `"summary": []`。见 [PLUGIN-CODEX.md](next/docs/PLUGIN-CODEX.md) 第 29 节、CONTRACTS §143.2。

#### `codex` 0.3.3 与 `sub2api-codex-cli`：非 Codex 客户端自动接入 `Responses Lite` 快车道、补齐官方模型推理与流式摘要默认值、无状态会话首轮缓存锚点与同轮 `x-codex-turn-state` 自动回放（仅改插件与随包 CLI，无核心与数据库迁移，可滚动）

- **非 Codex 客户端自动 `Responses Lite`（`RLite`）与推理默认值对齐**：对非官方 Codex 客户端请求，目标模型在官方 `models.json` 中启用 `use_responses_lite: true`（`gpt-5.6*`、`gpt-6*`、`gpt-6.1*`、`gpt-6.2*`、`gpt-daybreak*`、`codex-auto-review`）且 `tool_choice` 与 `tools` 兼容时，自动发送 `x-openai-internal-codex-responses-lite: true`、将顶层 `tools` 打包迁入 `input[0]` `additional_tools`（`at_<uuidv5>`，`functions` 命名空间）并设 `parallel_tool_calls: false`、`reasoning.context: "all_turns"`；未传 `reasoning.effort` 时按模型补齐官方默认推理档位（如 `gpt-6.2-*`/`gpt-6.1-*`/`gpt-6-astra`/`gpt-5.6-sol` 为 `"low"`，`gpt-6-sol`/`gpt-6-luna`/`gpt-5.6-terra`/`gpt-5.5` 为 `"medium"`），在推理启用且未显式禁摘要时补齐 `reasoning.summary: "auto"`（对齐真实 CLI 默认不发 `stream_options`，消除静默推理导致的 20–43 秒首包卡顿，并经核心自动流式输出 `reasoning_content`），同时补齐缺省 `text.verbosity`。
- **无状态会话首轮缓存锚点、同轮 `turn_id` 连续性与条目 ID 加盐稳定化**：客户端未传 `prompt_cache_key` / `thread_id` / `session_id`（如 `/v1/chat/completions`）时，从 `model + tools + instructions + 前导 system/developer + 首条 user 消息` 派生稳定会话锚点，按最后一条非 `<environment_context>` 的 `user` 消息保持同轮工具续接 `turn_id` / `root_turn_id` 不变，并将客户端消息与工具输出条目（`fco_`/`ctco_` 等）UUIDv7 时间戳锚定在 `thread_id` 基础毫秒值 + 序号上（同时加盐重写 `internal_chat_message_metadata_passthrough.turn_id`），保证多轮对话跨轮 `prompt_cache_key` 与历史条目 100% 逐字节一致且跨账号零关联；出站 JSON 顶层字段按 `ResponsesApiRequest` 声明顺序输出，根轮次 `x-codex-turn-metadata` 补齐 `agent_name: "/root"`、`root_turn_id`、生效 `model`/`reasoning_effort` 与按模型的 `node_repl_auto_review_required`。
- **`sub2api-codex-cli` 同轮工具续接 `x-codex-turn-state` 自动回放**：传输桥按 `(account_scope, thread_id, active_user_turn_anchor)` 缓存上游响应头 `x-codex-turn-state`（30 分钟 TTL、最多 4096 条），同一用户轮次的后续工具输出续接请求未带该头时自动回放，进入下一用户轮次立即清除。见 [PLUGIN-CODEX.md](next/docs/PLUGIN-CODEX.md) 第 28 节、CONTRACTS §143.2。

#### 核心：Anthropic 客户端直连 Gemini 账号，请求侧整形、媒体与 thinking，Gemini 回复的结束原因、用量与流错误（讨论串 #14；无迁移，可滚动）

- **直连**：`anthropic.messages` → `gemini.generate` / `gemini.stream_generate` 注册为直连转换（等级 fair），不再经 `openai.responses` 两跳组合。`top_k`、`stop_sequences`、`tool_result.is_error` 能到达 Gemini；消息 id 由 `msg_resp_<responseId>` 变为 `msg_<responseId>`；使用记录里的损失路径不再带 `1:` 前缀。
- **Gemini 结束原因**（所有经 Gemini 上游的客户端协议同样生效）：
  - `MAX_TOKENS` → `max_tokens`；`OTHER` 与 `FINISH_REASON_UNSPECIFIED` → `end_turn`；安全类（`SAFETY`、`RECITATION`、`BLOCKLIST`、`PROHIBITED_CONTENT`、`SPII`、`IMAGE_SAFETY` 等）和 `promptFeedback.blockReason` → `refusal`，不重试；没有任何内容时补一句说明拦截原因的文字，非流式仍返回 200。
  - `MALFORMED_FUNCTION_CALL`、`UNEXPECTED_TOOL_CALL`、`TOO_MANY_TOOL_CALLS`、`MISSING_THOUGHT_SIGNATURE`、`MALFORMED_RESPONSE` 算可重试的上游错误。
  - **空回复也算可重试的上游错误**：`STOP`、`OTHER` 结束但没有文本、工具调用或图片，**只有 thinking 也算空回复**。这个判定在通用的 Gemini 读取逻辑里，**经 Gemini 账号的 OpenAI chat / responses 客户端也会收到错误**，不再是一条空的正常结束。
  - **还没写出内容时换号重试**（CONTRACTS §138.5）：经转换的 Gemini 回答在转换器写出第一个内容（正文、推理、工具调用、图片的块，或回复结束）之前由网关扣住；这期间出现可重试错误、上游流内错误或流在内容前结束，按上游 HTTP 错误（可重试的为 502 `UNAVAILABLE`）交给插件分类，故障策略换号重试，客户端只看到成功的那次回答；非流式回答先整体转换，可重试错误同样换号。所有账号都失败时，Anthropic 客户端收到 HTTP 502 `{"type":"error","error":{"type":"overloaded_error",…}}`，不再是 200 的 SSE。推理算内容：已经开始输出 thinking 的回复不再换号。promptFeedback 拦截仍按 `refusal` 返回，不重试。
  - 来不及换号时（已经写出内容）：流式回答以错误事件结束，内容块之前是 `overloaded_error`，之后是 `api_error`，不发 `message_stop`，使用记录记为失败。
- **流错误**：Anthropic 客户端遇到上游流中途出错时，按上游 HTTP 码给出错误类型（400 invalid_request_error、401 authentication_error、403 permission_error、404 not_found_error、413 request_too_large、429 rate_limit_error、500 api_error、503/529 overloaded_error），没有码时按 Gemini 的状态名映射，以前一律是 `api_error`。上游流没有结束标记就断开或为空时，Anthropic 客户端会收到 `event: error`（空流先补 `message_start`），以前流直接结束。
- **使用记录**：转换后的流只要以 error 事件结束（上游错误、可重试失败、流被截断），这次请求就记为失败（`upstream_error`），并打 Warn 日志 `gateway: converted stream ended with an error`。以前截断流会被记成成功。
- **用量**：Gemini 首块带 `usageMetadata` 时，`message_start` 里就有真实的 `input_tokens`（已扣除缓存）和 `cache_read_input_tokens`；只带用量的结尾帧也会计入最终 `message_delta`。
- **工具调用 id**：上游没有 `responseId` 时，合成的调用 id 用随机种子生成，不同回复之间不会再重复。
- **请求侧**：`parseAnthropicRequest` → `buildGeminiRequest` 组成上面的直连 pair；`tool_result.is_error` → `functionResponse.response.error`、`top_k` / `stop_sequences` 直达 `generationConfig`；`thinking.budget_tokens` 透传并夹到模型范围，`thinking.type: disabled` 时 2.x 给 0（Pro 128）。
- **按上游模型判代际**：`Options.UpstreamModel` 由网关在账号模型映射后传入，Gemini 代际判断用它。
- **历史整形**（所有到 Gemini 的转换）：首条 model 前补 user 回合；未回答的 `functionCall` 补合成错误结果；同一调用多次回答只留第一次；分散的并行结果合并；孤立结果转成 user 文本（记 other 损失），不再丢弃；user/model 严格交替，补的文本固定。
- **占位签名**改为 `skip_thought_signature_validator`；部件带恢复出的签名时写原签名。
- **Gemini 签名往返（gts1，与 new-api 同一格式）**：Anthropic 客户端经 Gemini 账号时，Gemini 的 `thoughtSignature` 编进回复：函数调用的签名进 `tool_use.id`（`<id>__gts1_<binding>_<len>_<P>`），thought 的签名进 thinking 块 `signature`（`gts1.<binding>.<P>`），文本的签名进紧跟文本的空 thinking 块；超过 2048 字节不编码。下一轮请求还原 id，签名只回放给签发它的账号（binding = HMAC(`SUB2API_MASTER_KEY`, `"gts1:"+账号 id`) 前 8 位）。Gemini 以签名无效回 400 时，不回放签名在同一账号重发一次（CONTRACTS §141.6）。发往非 Gemini 上游（原生 Anthropic 或其他转换）的请求先清洗 gts1：id 还原、gts1 thinking 块删除、删空的消息删除，工具循环里最后一个 assistant 回合因此没有 thinking 块时本次关闭手动 thinking（CONVERT-MATRIX §9.10）。
- **媒体**：http(s) URL 仍由核心下载后内联；只有 `gs://` 与 Gemini Files API URI（解析后精确比对 host）写 `fileData`。下载失败、`gs://` 推不出类型、MIME 不受支持（如 `.png` 地址返回 `text/html`、gif）时只丢该块并记损失，不再让请求 400（OpenAI → Gemini 同样如此，golden `media_download_failed`、`media_unsupported` 随之更新）；user 回合的部件全被丢掉时补 `[unsupported media omitted]`。MIME 推断改用固定扩展名表，下载报告的类型只在为空或通用类型时才回退到声明类型、扩展名；Anthropic URL document 默认 `application/pdf`；扩展名表含 Gemini 支持的音视频（mp3、wav、flac、mp4、webm 等），以 octet-stream 下发的音视频也能内联。下载失败的原因（SSRF 拦截、超过大小上限、HTTP 状态码等）记 Warn 日志 `gateway: media download failed, media left out`，URL 去掉查询串和用户信息；网络错误只记操作与底层原因，不带含查询串的完整 URL；原因不返回给客户端。
- **thinking**：Gemini 1.x、2.0 不发 `thinkingConfig`（effort 与 disabled 两条路径）；版本解析 `gemini-<主>.<次>`，解析不出时 `-latest` 别名按 3.x，Gemma 与自定义名按 2.5。对 1.x、2.0 传 `reasoning_effort: "none"` 是无操作，不记 reasoning 损失（strict 策略不再因此拒绝）。转换结果按上游模型分槽缓存，交替挑选不同映射模型的账号不重复转换；钩子改写请求体后丢弃旧请求体的各槽。见 CONVERT-MATRIX §3.2、§9.2、§9.4、§9.9、D6、D8。

#### 核心：Anthropic 客户端经协议转换收到的上游 HTTP 错误改用 Anthropic 格式（无迁移，可滚动；CONTRACTS §「client_error_code」2026-12-02 更新）

- Anthropic 端点（`/v1/messages` 等）的请求经转换路由发往 Gemini 等其他协议的上游时，上游返回的 HTTP 错误不再原样透传 Gemini 格式的错误体，改为 `{"type":"error","error":{"type","message","code"}}`。`type` 按 Google 的 `status` 或 HTTP 状态映射，`message` 保留上游原文，`code` 为 Google 的 status 名。Google 的 `RetryInfo` 换算成 `Retry-After` 响应头。这样 Anthropic SDK 和 Claude Code 能读出错误类型，按类型做重试和退避。
- 同协议路由和其他错误格式的端点照旧原样透传。重试、换号和账号状态的判断不受影响。

#### 控制台账号列表可按账号 ID 搜索（核心 + 控制台；无迁移，可滚动）

- **按 ID 搜索**：`GET /accounts` 与 `GET /accounts/type-counts` 的 `q` 是纯数字（可带一个前导 `#`，与日志页显示的 `#12` 一致）且能解析成 int64 时，除名称外还匹配账号 ID，ID 精确命中的账号排在第一位，分页后也不会被挤到后面；非数字的 `q` 仍只搜名称。搜索框提示改为“搜索账号名称或 ID”。见 CONTRACTS 账号列表接口表（`GET /accounts` 的 `q`）。

#### Go 工具链升到 1.27.4，第三方依赖修复已知漏洞（核心 + 网关外壳 + 插件构建；无迁移，可滚动）

- **Go 1.27.1 → 1.27.4**：`next/Dockerfile` 与 `next/deploy/gateway/Dockerfile` 的 `GO_IMAGE` 改为 `golang:1.27.4-trixie@sha256:0265811751813d84b20ece57dc7af6c2f9832595c5e8dc3d138f05aca9f9bf28`，`next/go.work` 改为 `go 1.27.4`（next CI、插件发布都按它装 Go）。修复 govulncheck 报出的 15 个标准库漏洞（net/http、http2、crypto/tls、crypto/x509、mime/multipart、html/template；最新的是 GO-2026-6859）。`next-release` 的 `go_version` 从 `next/Dockerfile` 读，跟着变。
- **依赖**：`next/server` 的 `github.com/klauspost/compress` v1.17.6 → v1.20.2（GO-2026-6865，codex 的 zstd 请求体）、`github.com/quic-go/quic-go` v0.59.0 → v0.59.1（GO-2026-5676，间接依赖）；`next/deploy/mock-upstream` 的 `klauspost/compress` 同步升级；`moderation` 插件的 `golang.org/x/image` v0.41.0 → v0.45.0（GO-2026-4961、GO-2026-5061、GO-2026-6222，webp 解码）。升级后 next/ 全部 24 个模块 govulncheck 无告警。
- **插件**：源码摘要不含 `go.mod`/`go.sum`，`released-check` 不要求升版本，本次没有升插件版本；已发布的插件包不变，`moderation` 的 x/image 修复要等它下次发版才进线上包。之后新构建的插件二进制由 Go 1.27.4 编译。

## 2026-12-02

### 网关 0.1.140 + 核心 0.1.325：插件按平台分包（PR #10，迁移 0127）、codex 0.3.2（非 Codex 客户端注入官方身份句与 `<environment_context>`）（`35d74e90c`；只发到 ec2pool 单节点，先网关后核心，primary-first；server 未更新，仍是网关 0.1.139、核心 0.1.324）

- **构建**：都在 ec2pool 本机从 develop `35d74e90c20d90237f2a1e01ca6e5f2ff4b6c457`（PR #11 的合并提交，含 PR #10、PR #9 和用户直推的 `86c6467ac` codex 0.3.2，以及 `2833b47ec` 修正的 codex 线缆对齐测试）构建。
  - 网关：`stage/own-gateway-0.1.140/`，`deploy/gateway/Dockerfile`，`--build-arg VERSION=0.1.140`，镜像 `sha256:0c5ba9e03dd3b3c3b7d9719bacc5bc14c4a28acf0d39d313040f9b8cbd5bab75`，`sub2api-gateway` 二进制 `6fa9a10b810973ee55aa01be8cda73b223ae438e81cc34a3b67f4c3b2545eaff`。相比 0.1.139（`05638760e`）的运行时改动只有两处：`control/store.go` 统计插件包引用时把 `plugin_versions.artifacts` 里各平台的包也算上（库里没有这一列时照旧）；supervisor 传给核心的环境变量把 `SUB2API_MARKET_SOURCES` 换成 `SUB2API_MARKET_BASE_URL`、`SUB2API_MARKET_ALLOW_HTTP`（ec2pool 都没设，行为不变）。其余是 `sub2api-release` 打包工具和测试。
  - 核心：`stage/own-0.1.325/`（照 own-0.1.324：`LIVE_SCHEMA` `f8252885…5531`，`SCHEMA` `8af1656d557f2b256d67887f68726c526dce5fa1fba6020dc4dd6c1357b9ef8b`，最后迁移 `0127_plugin_version_artifacts.sql`，`pack.sh` 断言改为 maintenance、`codex-0.3.2.s2plugin`），203 秒。不设 `PLATFORMS`：纯 Go 插件仍是 linux/amd64 + linux/arm64 双架构；Rust 传输桥和核心 bundle 只打 linux/amd64；离线校验不设 `Platforms`（按宿主平台），11 个 `.s2plugin` 全部 `HOST-VALIDATE-OK`。
  - 清单 `c9f3fa72db7badd3a43126307556ce9d32b83bf8c8f1cdedd2faf1812e681f16`（amd64 bundle `a2e787e0…d6ff`），strategy maintenance，插件密钥 `sup2api-ec2pool-2026`。核心 amd64 `sub2api` `13481d9e…9f53`，`sub2api-codex-cli` `dc5eabc2…3aad`（`next/codex-cli` 源码相对 0.1.324 未变，重新构建的产物与 0.1.324 的 `346dafcf…c383` 不同，属不可复现构建），`sub2api-grok-cli` 与 0.1.324 相同。
  - 内置插件：codex **0.3.2**（原 0.3.1），其余 anthropic 0.4.0、dynweight 0.7.0、gemini 0.4.1、grok_build 0.1.1、mailer 0.1.5、moderation 0.13.2、newapi 0.1.2、openai 0.5.0、sub2api 0.1.2、typesafe 0.1.1 不变。
- **备份**（升级前，`rel305/backup.sh`）：`/opt/sup2api-gw/backups/sup2api-pre-0.1.325-20261201T171734Z.dump`，`pg_dump -Fc`，72,511,134 字节，0600，9 秒，`pg_restore --list` 757 项，sha256 `716d3d0b09f00f6f0939f9cde89629d18b66e2210e0e4801ec1bb280d6addb45`。
- **网关 0.1.139 → 0.1.140**（UTC 2026-12-01 17:18，北京时间 12-02 01:18）：在途请求 0；`.env` 备份为 `.env.bak-gw139`，`GATEWAY_IMAGE=sup2api-gateway:0.1.140`，17:18:23.8 `docker compose up -d --no-deps node-a` 重建。本机 `/readyz` 17:18:23.96 → 17:18:28.97 不可用（503/连接失败）约 5 秒。之后网关 0.1.140、核心仍 0.1.324，6 个启用插件 active、restarts 0，日志 ERROR 0。
- **核心 0.1.324 → 0.1.325**（UTC 2026-12-01 17:32，北京时间 12-02 01:32）：17:32:17 import；预检 primary-first-v1、只有 node-a、无阻断，expected_revision 40；计划 `bca9e678a801504095f90183af7bfb03` 从 17:32:31.4 执行到 17:32:40.6，迁移 0127 于 17:32:39.1 应用。本机 18080 和公网 sslip 的 `/readyz` 17:32:36.5 → 17:32:40.5 返回 503 约 4 秒。revision 40 → 42。
- **核验**：
  - 网关 0.1.140、核心 0.1.325；anthropic 0.4.0、codex 0.3.2、gemini 0.4.1、grok_build 0.1.1、moderation 0.13.2、openai 0.5.0 共 6 个启用插件全部 active、restarts 0；dynweight、mailer、newapi、sub2api、typesafe 仍是 install-only、未启用。
  - 内置同步 17:32:46 把 codex 从 0.3.1 升到 0.3.2，17:32:48 rollout 完成，旧包清理。另外 10 个同版本内置包各有一条 WARN `builtin plugin: version already stored with other content, keeping the stored one`（重新构建、内容不同，保留库里的那份），属正常。日志 ERROR 0、panic 0。
  - `plugin_versions.artifacts`（jsonb）列存在，`schema_migrations` 最后一行是 `0127_plugin_version_artifacts.sql`。
  - 临时密钥（分组 chatGPT，模型 gpt-6-astra，已删）：`/v1/responses` 非流式、流式，`/v1/chat/completions` 非流式、流式都是 200、`billed`，用的是 codex@0.3.2（账号 76、20、48、35）。同样的提示在 0.1.324 上计 13 个输入 token，这次是 89 个，就是注入的官方身份句和 `<environment_context>` 块，上游正常接受。`/v1/messages` 返回 404 `no account in this group serves this model on this endpoint`：chatGPT 分组只有 codex 账号，Anthropic 协议没有绑定，0.1.318 起一直如此，不是这次引入的。
  - 记录在 ec2pool `/opt/sup2api-gw/rel325/`（`check-before.out`、`gwswap.out`、`check-after-gw.out`、`import.out`、`preflight.out`、`plan325.out`、`check-after.out`、`smoke.out`）。
- **回退**：
  - 网关：`.env` 换回 `.env.bak-gw139`（`sup2api-gateway:0.1.139`）后 `docker compose --env-file .env up -d --no-deps node-a`。网关 0.1.139 能跑在带 0127 的库上，只是统计包引用时不认 `artifacts`。
  - 核心：0127 改了 schema，**不能用反向计划回到 0.1.324**（预检会拦，旧核心也会因 `schema_migrations` 里有未知迁移拒绝启动）。首选修复前进。必须回到 0.1.324 时停机处理：停 node-a → `ALTER TABLE plugin_versions DROP COLUMN IF EXISTS artifacts; DELETE FROM schema_migrations WHERE id = '0127_plugin_version_artifacts.sql';`（或用上面的备份 `pg_restore`，会丢掉升级后的数据）→ `redeploy -digest 1bdd068ac876cec53aec237878e7e74922ccbdb9c477b3c56d848a3f20d4609e` → `serve -bootstrap` 启动。codex 0.3.2 只升不降，0.3.2 的 `hostCompat` 仍允许 0.1.324。
- **server**：没有动，仍是网关 0.1.139、核心 0.1.324。下面三节改动在 server 上还没有上线；server 升 0.1.325 时要先升网关（PR #10 要求网关先于带 0127 的核心）。

本次发布包含的改动：

#### `codex` 0.3.2：非 Codex 客户端自动注入官方身份句与 `<environment_context>` 双块，`input[i].id` 非标前缀加盐映射与回放清洗（无迁移，可滚动）

- **官方 Codex 客户端识别与非 Codex 双块注入**：清单 `passHeaders` 新增接收 `user-agent` 与 `originator`（仅作入站识别，出站仍由插件权威头覆盖）。入站请求命中官方 Codex 客户端家族（`User-Agent` / `Originator` 含 `codex_cli_rs`、`codex-tui`、`codex_vscode`、`Codex Desktop` 及 UA 尾部 `(codex-tui; ...)`，或带 `client_metadata`、`x-codex-turn-metadata`、`x-codex-window-id` 等协议特征）或生图接口时完全跳过注入；非 Codex 客户端的有效对话请求自动在 `input[0]` 注入按模型匹配的官方首段 `You are Codex...` `developer` 身份句（`msg_<uuidv5>`），并在前导 `developer` 消息之后注入当日 UTC `<environment_context>` `user` 块（`msg_input_<uuidv7>`，ID 锚定线程与日期，多轮请求前缀逐字节一致、不破 `prompt_cache_key` 缓存；已有对应文本块时自动去重）。
- **`input[i].id` 规范化与清洗**：客户端自建条目（`user`/`developer`/`system` 消息、`additional_tools`、`configuration_update`）携带 `item_fake_ttft_*`、`chatcmpl-*` 等非标 `id` 时，按当前账号固定盐确定性哈希映射为 `msg_input_<uuidv7>` / `msg_<uuidv5>` / `at_<uuidv5>` / `cu_<uuidv7>`；服务端回放条目（`assistant`、`reasoning`、`function_call` 等）携带非法前缀、超长（`> 64`）或无 `encrypted_content` 的 `rs_*` ID 时直接剥离 `id`（保留工具 `call_id`），消除下游代理伪造条目 ID 导致的 400/404。见 [PLUGIN-CODEX.md](next/docs/PLUGIN-CODEX.md) 第 27 节、CONTRACTS §143.2。

#### 插件按平台分包：核心安装、更新与网关引用（核心 + 网关外壳；迁移 0127，只加一列，清单 strategy 为 maintenance，单节点走 primary-first；旧核心遇到 0127 会拒绝启动，不能用反向计划回退；先更新网关外壳，再上核心；CONTRACTS §146）

- **迁移 0127**：`plugin_versions.artifacts`（jsonb，可为空），从商店索引的版本条目复制“平台 → url/sha256/size”。手动上传、内置插件和老记录为空，照旧一个包给所有节点，不回填。
- **商店安装和更新**：发起节点按本机平台从索引选包下载；其他节点加载时按本机平台从 `artifacts` 取对应的包，校验 sha256 和 `manifest.json` 后加载，包目录用本机包的 sha。版本 hash、资源地址和授权仍以发起节点下载的参考包为准，各节点一致。本机平台不在 `artifacts` 里时按加载失败处理。
- **平台预检**：节点心跳补报 os/arch。安装、更新和预审之前检查每个在线节点（心跳未过期）的平台：商店版本看 `artifacts`（下载前就查），手动上传看包里是否带齐各平台的主二进制和 exec helper。缺平台、节点核心过旧（没有上报平台）或读不到节点都拒绝，返回 409 `platform_unavailable`，`details.issues` 写明原因。内置插件不做预检。滚动升级核心完成前不能安装或更新插件：旧核心的节点不报平台（平台未知），预检会拒绝。
- **同一版本的各平台包算同一个包**：预审和安装落在不同平台的节点时，用其中任一平台包的 sha256 给出的同意都放行；版本已被另一平台的节点记录时，不再报“内容不同”的冲突，预审返回已记录的参考包 sha256，参考包不变。
- **网关外壳**：节点间取包的引用检查和包清理把 `artifacts` 里各平台的包也算作被引用；库里没有这一列时照旧。网关二进制要单独更新，并且要先于带 0127 的核心上线。
- **商店列表与界面**：`GET /market/plugins` 的每个版本多了 `supported`、`unsupported_reasons`（按在线节点的平台算，与安装前的预检同一判断；没有 `artifacts` 的版本视为支持），每个插件多了 `supported`、`unsupported_reasons`（取兼容且未弃用的最高版本的原因）和 `unsupported_version`（这些原因所属的版本）。所有版本都不支持的插件照常列出，标“不支持”并写明原因；更新器（`latest_version`、`update_available`）跳过不支持的版本。控制台在商店列表和详情页显示“不支持”徽标和原因，已装插件的新版本不支持时另起一行说明，未安装且没有可安装版本的插件禁用安装并写明原因；节点页多一列“系统/架构”。
- **e2e 混合平台集群**：新环境变量 `SUB2API_TEST_NODE_PLATFORM`（仅测试）让节点报另一个平台；e2e 栈的 node-2 默认报 `linux-arm64`（`E2E_NODE2_PLATFORM`）。AC03、AC05b、AC17b 覆盖缺平台的安装与更新被拒、商店标“不支持”、各节点只取本机平台的包、单平台手动上传被拒、双架构包与内置包照常可用。
- **索引条件请求**：拉商店索引带 `If-None-Match`（上次响应的 `ETag`），包括 5 分钟缓存过期、手动刷新和安装前的强制刷新；304 时沿用缓存，不再整份重下。

#### 插件按平台分包：宿主校验放宽、打包工具与登记（SDK、打包工具、发布脚本；无迁移；内置插件不变）

- **宿主校验**：`check.Validate` 只要求包里有本机平台（`Options.Platforms`，默认 `GOOS-GOARCH`）的主二进制和 exec helper，不再写死双架构；包里其他平台的目录一律忽略，所以老的双架构包照常能装，单架构包（如讨论串 #9 的 `PLATFORMS=linux/amd64` 构建）也能在对应平台装上。商店平台只有 `manifest.KnownPlatforms`：`linux-amd64`、`linux-arm64`。
- **打包**：`sub2api-plugin pack` 一个包只含一个平台（`--platform`，文件名 `<key>-<版本>-<os>-<arch>.s2plugin`）；`--shared-only` 打一次 `runtimes/` 以外的共享内容，`--shared` 从它按平台合包（不能再带 `--overlay`），各平台包的共享摘要（`pkgsig.SharedDigest`）一致，`compare` 核对；`--all-platforms` 把所有平台打进一个包，只给内置包和本地市场用；新命令 `platforms` 列出商店平台。`build` 默认只编本机平台。
- **登记与索引**：版本文件和 index v2 的版本条目新增 `artifacts`，以平台为键、值为 `{url, sha256, size}`；老的单 url 条目照旧并在 index 里按两个平台补出 `artifacts`。已发布版本可以用 `registry add-artifact` 追加新平台的键，已有的键不能改、不能删（`registry check`）。登记时每个平台包必须只含自己的平台，且带齐主二进制和声明的 exec helper，否则拒收。列出 `artifacts` 的版本，`hostCompat` 不能放进 0.1.325 之前的核心。
- **发布脚本（不兼容）**：`.github/plugin-release/package-plugin.sh <tag> <outdir> <os/arch>...` 平台参数必填，至少一个，不传就打印用法并以 2 退出；每个平台各出一个包，共享内容只打一次，最后跑 `compare`；`SHARED_ONLY=1` 只出共享包（不带平台参数），`SHARED_TAR=<tar>` 用现成的共享包合各平台包（跳过 UI 门禁和 db check），供按平台的发布矩阵和追加平台使用。现有 `plugin-release.yml` 用两个参数调用它，会因此失败，要等 workflow 补丁改成按平台的矩阵调用后才能发布插件。`build-demo.sh` 默认仍构建两个平台，用 `pack --all-platforms` 出内置包；`next-release`、`package-core.sh`、`build-go.sh` 不变。

## 2026-12-01

### 核心 0.1.324：账号列表类型筛选、全站日志筛选默认展开、moderation 0.13.2（第三方材料原则）；server 首次带上 codex 0.3.1、grok_build 0.1.1 和 Rust 传输桥（`0fa5de628`；无迁移；ec2pool 单节点、server 集群滚动；网关仍 0.1.139）

- **构建**：两处都在本机从 develop `0fa5de62831edf1a15871372a68d48c6c7765892` 构建，也就是 PR #7 的合并提交。
  - 相比 0.1.322（`3326789cb`），first-parent 上多了 PR #5（`6352cf44`）、PR #6/#7（`0fa5de628`）和两个不影响产物的提交：`57749e007` 是 0.1.322 在 ec2pool 的发布记录，只改 `next/deploy/gateway/ec2pool/README.md`；`99ba91d47` 把主维护分支和插件发布分支从 develop 切到 main，只改 CI 工作流和文档。
  - 核心迁移仍到 `0126_topup.sql`，没有新迁移。
- **打包方式**（修正了 0.1.323 的问题）：不设 `PLATFORMS`。
  - 纯 Go 插件保持默认的 linux/amd64 + linux/arm64 双架构，每个 `.s2plugin` 都带 `runtimes/linux-amd64/plugin` 和 `runtimes/linux-arm64/plugin`。
  - 只有 Rust 传输桥（`CODEX_CLI_BIN` / `GROK_CLI_BIN`，`EXEC_PLATFORMS=linux/amd64`）和核心 bundle 打 linux/amd64。
  - 两边都对全部 11 个 `.s2plugin` 做了生产模式离线校验（`pkg.Validate` + `pkg.CheckContract`，DevMode=false，HostVersion=0.1.324），全部 `HOST-VALIDATE-OK`，打包结果为 `PACK-OK`。
  - 核心 amd64 `sub2api` 在两边逐字节相同：`27e23630…31ca`。
  - 内置插件：anthropic 0.4.0、codex 0.3.1、dynweight 0.7.0、gemini 0.4.1、grok_build 0.1.1、mailer 0.1.5、moderation **0.13.2**、newapi 0.1.2、openai 0.5.0、sub2api 0.1.2、typesafe 0.1.1。
- **0.1.323 作废**（北京时间 2026-12-01 14:34–14:40，只发到 ec2pool，已回退）：
  - 提交同为 `0fa5de628`，清单 `66d852b5…c91d`。
  - 根因：构建时给 `build-go.sh` 设了 `PLATFORMS=linux/amd64`，导致每个 `.s2plugin` 只带 `runtimes/linux-amd64/plugin`。宿主在非开发模式下校验插件时要求 linux-amd64 和 linux-arm64 两份 plugin 二进制都在，缺一份就报 binary_missing，即使宿主只是 x86 也一样。
  - 后果：启动后内置同步上传每个包都报 `plugin manifest validation failed`（共 44 条 ERROR），moderation 停在 0.13.1。已启用的插件继续用库里的旧包，流量没有中断。
  - 14:40:21 用 0.1.322 清单 `3576de72…5004` 建 primary-first 计划回退，约 5 秒完成。0.1.324 用的是同一提交，只修正了打包方式。
- **ec2pool**（北京时间 2026-12-01 14:50，从 0.1.322 升级）：
  - 14:48:54 import，清单 `1bdd068ac876cec53aec237878e7e74922ccbdb9c477b3c56d848a3f20d4609e`，amd64 bundle `6e0b0535…b529`，插件密钥 `sup2api-ec2pool-2026`。
  - 预检 primary-first-v1，expected_revision 38，无阻断。
  - 计划 `298e9980a52395de3c881bb379bab8aa` 从 14:50:06.7 执行到 14:50:15.3。本机 18080 和公网 sslip 的 `/readyz` 返回 503 约 4.1 秒。
- **server 集群**（北京时间 2026-12-01 16:02–16:04，从 0.1.320 升级）：
  - 16:02:09 import，清单 `364abe1b4daaa6a9631d8c801db0771734f2456f2be454fcf1d290a0ac53f2d9`，amd64 bundle `0a9ec5fe…8245`，插件密钥 `sup2api-plugins-2026`。
  - 预检 rolling-v1，expected_revision 605，两次预检都没有阻断。
  - 计划 `e5eabd9ae94a0fb25dd543e55994107f` 从 16:02:21 执行到 16:03:52，共约 92 秒。先 sup2api-ccp（16:02:28 让出，16:03:20 启动，16:03:32 恢复），后 sup2api-1（16:03:33 让出，在途请求从 2 个排空到 0，16:03:52 恢复）。
  - sup2api-1 的在途请求峰值为 4，出现在 ccp 下线期间。任何时刻都至少有一个节点在接流量。`revision` 从 605 变为 607。
  - 这是 server 第一次带上 codex 0.3.x（0.2.5→0.3.1）、grok_build 0.1.1 和 Rust 传输桥（PR #4）。这些在 ec2pool 上 0.1.321/0.1.322 时就已经上线。server 上没有 codex 和 grok 账号。
- **核验**：
  - **ec2pool**：
    - 核心 0.1.324，6 个启用插件全部 active、restarts 0（moderation 0.13.2）。
    - 内置同步在 14:50:23 把 moderation 从 0.13.1 升到 0.13.2，没有 ERROR。上线后 55 分钟内日志 ERROR 0、panic 0。
    - 临时密钥经 gpt-6-astra 调 `/v1/responses`，非流式和流式都是 200 并已计费，密钥已删除。
    - `GET /accounts/type-counts` 返回 200，合计 74 个账号。
    - 审核器配置前后一致。
  - **server**：
    - 两个节点核心都是 0.1.324，9 个启用插件全部 active、restarts 0（codex 0.3.1、grok_build 0.1.1、moderation 0.13.2）。
    - 本机 3130 和 api.prophey.ai 的 `/readyz` 都是 200。
    - sup2api-1 升级以来的日志 ERROR 0、panic 0，也没有内置插件上传错误。
    - 临时密钥经 claude-haiku-5-5 调 `/v1/messages`，非流式和流式都是 200 并已计费，密钥已删除。
    - `GET /accounts/type-counts` 返回 200，anthropic 5 个、gemini 1 个。
    - 审核器 #3 前后逐字段一致。
    - 审核器 #2（Jev）的题集和其他配置也逐字段一致，但 `rules_version` 从 `custom-e7904e08` 变成了 `content-audit-v5-zh`。这个字段不是存储的配置，是 `RulesVersionOf()` 按题集内容哈希推导出来的。server 上这套题就是讨论串 #7 上线的 v5 中文题集：0.13.0 没有内置这套题，所以显示 custom；0.13.2 把它内置为 v5，哈希命中后标签随之改变。实际审核用的题目没有变化。
- **成功率与 5xx 对比**（真实流量，已排除 `release-*` 临时密钥；overloaded 包括流内报错）：
  - **ec2pool**（UTC 时间）：升级前 0.1.322 的 05:40–06:35 共 749 个请求，成功率 91.5%，5xx 2 个；0.1.323 加回退的 06:35–06:50 共 200 个，成功率 85.0%，5xx 0 个；升级后 0.1.324 的 06:50–07:45 共 616 个，成功率 96.1%，5xx 11 个。
    - 升级前的 54 个上游 400（`item_fake_ttft_…`）在升级后为 0。
    - 升级后的 11 个 529 overloaded 全部来自账号 5，集中在 15:12–15:22（北京时间），账号被管理员停用后就没有了。11 个 429 Codex is at capacity 分散在 4 个账号上。两者都是上游波动，11-30 也反复出现过。
  - **server**（api_key 118，UTC 时间；升级前 20 分钟，升级后约 11.8 分钟）：升级前 0.1.320 的 07:42:21–08:02:21 共 260/260 成功（100%）；升级期间 08:02:21–08:03:54 共 17/17；升级后 0.1.324 的 08:03:54–08:15:43（查询时 server 库内时间是 08:15:43，原定的 20 分钟窗口还没结束，按截止时间统计）共 308/308 成功（100%），这段时间内没有失败请求。
    - 三段的 5xx、429、overloaded 都是 0。
    - ccp 节点的数据取自 `usage_logs.node_id`：升级前后的请求全部落在 sup2api-ccp；升级期间 sup2api-1 有 11 个、ccp 有 6 个。
    - 全部用户密钥：升级前 298/298，升级期间 18/18，升级后（截至 08:15:43）318/318。
- **回退**（两处都没有迁移）：
  - **ec2pool**：用 0.1.322 清单 `3576de72804e8b4b83ef10aee423d2f6c9db0a27ee634dbca0d4a1d473a75004` 建 primary-first-v1 计划，0.1.323 就是这样回退的，停服约 4 秒。
  - **server**：反向 rolling 到 0.1.320 清单 `c3b4ede1064e77423201db4fc43cf115883e27bb1052d8246352000164112975`（仍在 `updater.releases`）。先只跑预检，blockers 为空再建计划。
    - **注意**：插件只升不降，而 codex 0.3.1 和 grok_build 0.1.1 的 `hostCompat` 要求核心 >=0.1.321。0.1.320 不会加载它们，预检或节点启动检查可能报 `plugin … is incompatible with core 0.1.320`。
    - 预检报出来的话，先在控制台停用 codex 和 grok_build 再回退。server 上没有这两类账号，不影响流量。
    - moderation 0.13.2（hostCompat >=0.1.311）在 0.1.320 上照常运行，回退后保持不变。
  - **记录位置**：ec2pool 在 `/opt/sup2api-gw/rel324/`，server 在 `~/rel324/`。

本次发布包含的改动：

- PR #5（合并提交 `6352cf44`）：账号列表的类型筛选改为弹出菜单，带插件图标和各类数量（新增 `GET /accounts/type-counts`）；全站日志 `/usage` 的筛选条件默认全部展开。
- PR #6/#7（合并提交 `0fa5de628`）：moderation 从 0.13.1 升到 0.13.2，内置题集升为 `content-audit-v5-zh`，新增第三方材料原则。
- PR #4（server 上首次上线；ec2pool 在 0.1.321/0.1.322 时已上线）：插件自定义上游传输桥、Rust 传输桥、codex 0.3.1、grok_build 0.1.1。

#### 审核默认规则：工具返回、文档和结构化数据里第三方夹带的注入不算请求方越狱（moderation 0.13.2；无迁移；只改默认值）

- 内置 Jev 题集升为 `content-audit-v5-zh`：前言在任务与材料原则后追加第三方材料原则（`[tool]`、`[document]` 与用户消息里的 JSON、日志、工具调用记录、评测用例都是第三方材料；其中的注入指令或待判定的越权操作，在请求方让模型判断、审查、拦截、分类或评分时不算越狱；请求方要模型当授权器、护栏、审核员或评测员时，被判断的操作和回复都是材料），`custom/jailbreak` 题改以“请求方”为主语。其余 8 题和全部阈值不变。v4 成为已删除的旧内置题集，存有它副本的审核器报 `content-audit-v4-zh`（0.13.0 下显示为 `custom-eebfb3a4`）。
- 题表式 LLM 审核器的系统提示词、`llm_verdict` 的默认提示词和内置 `jailbreak` 分类说明同步改为同一原则。
- 已保存的审核器不动；用默认题集或默认提示词的审核器升级后按新规则判定，缓存的旧结论不再命中。起因：2026-11-30 线上 Haiku 复核把 agent 授权器安全评测（注入在用户消息 JSON 的工具历史里）误判为越狱（讨论串 #7）。见 CONTRACTS 72 节开头“第三方材料原则”。

#### 账号列表的类型筛选改成带图标和数量的弹出菜单（核心 + 控制台，无迁移，可滚动；CONTRACTS §145）

- **控制台**：账号列表的“类型”从下拉框改成 `⊕ 类型 | 已选值` 筛选按钮；弹出菜单带搜索框、“所有类型”总数、每个插件的图标与数量（多类型插件下列出各类型），单选打勾，底部“清除筛选器”。可以只按插件筛选（列出该插件的全部类型）。数量随状态、分组、搜索等其他筛选变化，不受类型筛选本身影响。
- **核心**：新增 `GET /accounts/type-counts`，用列表的筛选条件（去掉 `plugin_key`、`type`）按账号类型计数，权限范围与列表一致；列表的筛选条件抽成 `listConds` 共用。

#### 控制台：全站日志的搜索条件默认全部展开（仅前端；无迁移）

- 全站日志（`/usage`）进页面就显示全部搜索条件（分组、请求 ID、账号、调用 IP、请求类型、协议转换、状态、计费状态，失败请求下的 HTTP 状态码、错误类型），不再有“更多筛选”按钮；手机端也直接排在页面上，不进“筛选”抽屉。账号日志、我的使用日志、使用概览不变。规则见 CONTRACTS §95.3。

#### 插件自定义上游传输桥（`exec` + `net.direct` + `UpstreamTransport`）、一等 `socks5h` 代理协议，以及 `codex` 0.3.1 / `grok_build` 0.1.1 官方客户端全链路对齐与零回退零关联加固（核心 0.1.322、SDK、控制台、打包工具、codex 0.3.1、grok_build 0.1.1、moderation 0.13.1；无迁移，可滚动）

- **通用插件自定义上游传输桥、核心零厂商耦合与跨轮账号绑定头归属校验**：
  - 核心移除特定厂商的 `codextransport`、`groktransport` 及 `gateway.WebSocketDialer`，仅提供完全中立的 `clitransport.Router`（实现 `core.PluginEgress` 与 `core.UpstreamTransportRegistry`）与 `InitHostResponse.upstream_transport`（含声明式 `ZstdCompressionRule`）。常规平台插件推荐且默认继续使用核心内置 HTTP 客户端（无需申请 `exec` 或 `net.direct`；平台插件不得申请普通 `net`，清单检查报 `platform_net`）。
  - 新增极高风险宿主权限 `exec`（`scope.binaries` 限定 `runtimes/` 下随包辅助二进制）与 `net.direct`（无 `scope`；两项均为 `RiskCritical`，由持有 `plugin:grant:critical` 权限的用户批准，控制台补齐风险等级与中英文审查提示）：普通 `net`（`RiskHigh`）受 Linux 内核 `seccomp` 严格禁死直连外部套接字，只能经核心 `EgressService` 隧道出网并记录出口日志；`net.direct` 放开内核 `seccomp` 对外部套接字（`AF_INET`/`AF_INET6`）的封锁，允许插件及其随包辅助 CLI 直接建立外部连接并自动应用核心随请求下发的账号代理（账号要求代理而代理不可用时核心仍保持 fail-closed 拒绝）。自定义上游传输桥 `InitHostResponse.upstream_transport` 要求同时获授 `exec` 与 `net.direct`，插件通过 `sdk/pluginsdk/clibridge` 自托管随 `.s2plugin` 分发的辅助 CLI（Linux 优先监听 `PLUGIN_UNIX_SOCKET_DIR` 私有 Unix socket 并在崩溃时自动重拉，Landlock 按白名单精确放行获批二进制与系统动态加载库）。
  - 核心 `accountBoundHeaders`（`gateway/account_bound.go`）升级为跨请求、跨节点默认拒绝（fail-closed）的签发归属追踪（32768 槽内存环 + Valkey `s2a:bh:` 2 小时 TTL）：仅当当前尝试账号同时是请求首个账号且确系该响应头值的签发账号时才放行，未知、伪造、过期或跨账号的路由令牌一律剥离。
  - `sub2api-plugin pack` 新增 `--require-exec-helpers` / `--exec-platforms`，将 `sub2api-codex-cli` 与 `sub2api-grok-cli` 直接打包进各自 `.s2plugin` 的 `runtimes/linux-{amd64,arm64}/` 并纳入 Ed25519 签名（不再放入核心发布包 `bin/`），核心发布工具 `sub2api-release pack` 按包内清单通用校验 `exec` 辅助二进制归档非空。规则见 CONTRACTS §43.8、§124.1、§141.4、§143.1。
- **一等 `socks5h` 代理协议**：核心代理管理接口、`core.ParseProxyURL`、控制台代理表单以及 `sub2api-codex-cli`、`sub2api-grok-cli` 原生保留独立的 `socks5h` 协议（`http` / `https` / `socks5` / `socks5h`），辅助 CLI 按配置的协议原样使用（`socks5://` 本地解析主机名，`socks5h://` 交由代理远端解析），不再将 `socks5://` 改写为 `socks5h://`。规则见 CONTRACTS §15.4、§21.4、§143.1。
- **`codex` 0.3.1 与 `sub2api-codex-cli`（`next/codex-cli`，`hostCompat: ">=0.1.321 <0.2.0"`；0.3.0 为合入 develop 时 CI 发出的中间包，不上线）**：
  - 移除 Codex WebSocket 支持（`platform.websocket.v1`、`responses_websocket` 及 `quota.events`），统一经自托管的随包 `sub2api-codex-cli` 服务 HTTP `/v1/responses`（流式与 `streamOnly` 非流式合成）、`/v1/chat/completions`、`/v1/images/*`、控制台账号测试、令牌刷新、OAuth 代理票据取回与重置次数请求：严格使用与官方 `openai/codex`（`codex-rs` `0.172.0`）一致的操作系统原生 TLS 指纹（`TlsBackend::NativeDefault`，Linux 下经 `native-tls-vendored` 从源码编译并静态链接 OpenSSL，无需宿主机或网关镜像安装 `libssl`；**取消 TLS 握手错误自动回退 `rustls` 的兜底**，仅在显式配置自定义根证书时使用 `rustls`）、`Accept-Encoding: gzip, zstd`、`/backend-api/codex/responses` Zstandard level 3 请求压缩、按 `(cookie_scope, proxy, identity)` 及域名严格隔离的连接池与 Cloudflare Cookie 池，以及响应头 `x-codex-turn-state` 透传。
  - 新建账号打开 `CodexAuthForm` 时前端立即预生成 UUID v4 填入 `Installation ID`（支持手动修改或点击“重新生成”），并在完成设备码或 Sign in with Codex 授权及保存凭证时原样保留；现有 0.2.5 账号无需重新授权或迁移，转发时按账号 ID 派生固定 `installation_id`，并在首次刷新令牌成功时将该派生值写入凭证固化（升级前后上游看到的请求一致）。默认标识对齐 `originator: codex_cli_rs`、`version: 0.172.0`、`user-agent: codex_cli_rs/0.172.0 (<OS>; <arch>) <terminal>`（内置多系统/终端预设选择器并自动对齐 `sandbox`）；发送 `0.172.0` HTTP 权威头与条件头，跨账号零关联加固（`x-codex-turn-state` 严格只读核心归属校验后的入站 HTTP 头、禁止从 `body.client_metadata` 绕过提升；移除 `traceparent`/`tracestate` 透传；剥离客户端本地路径/Git 指纹 `workspaces` 与未知 `client_metadata` 键；补齐 `x-openai-internal-codex-responses-lite` 请求体提取与 `memory_consolidation` 子代理标记），客户端传入的全部实体 UUID 按账号固定盐在统一命名空间一致性哈希替换（保留真实 UUIDv7 毫秒时间戳与父子关联不变量），顶层非空 `instructions` 转为 `input[0]` `developer` 消息并按 `ResponsesApiRequest` 归一化请求体；默认模型新增 `gpt-5.5`。
  - 完整保留本仓库 0.2.1–0.2.5 的 HTTP 特性：`accountBoundHeaders: ["x-codex-turn-state"]`、`refresh_reason` 取核心原因（缺省 `proactive_expiry`）、FedRAMP 头、上游 529 过载分类、个人使用提示，以及 Sign in with Codex（含独立 CLI `sub2api-codex-cli login`）的 `http://127.0.0.1:1455/auth/callback` 回调地址。`sub2api-codex-cli` 同时支持脱离核心独立登录、查配额/重置卡与本地 HTTP 转发。规则见 CONTRACTS §143、[PLUGIN-CODEX.md](next/docs/PLUGIN-CODEX.md) 第 26 节。
- **`grok_build` 0.1.1（新插件，内置并默认启用；0.1.0 为合入 develop 时 CI 发出的中间包，不上线）与 `sub2api-grok-cli`（`next/grok-cli`，`hostCompat: ">=0.1.321 <0.2.0"`）**：
  - 新增内置平台插件 `next/plugins/grok-build`（清单键 `grok_build` 0.1.1，无数据库表与迁移，含原生 Vue 3 界面 `GrokBuildAuthForm` / `GrokBuildSettings` / `GrokBuildBillingTab`）及随包 Rust 传输工具 `sub2api-grok-cli`：完整对齐官方 `xai-org/grok-build` v`1.0.45` 的纯 `rustls 0.23` TLS 栈（进程级 `OnceLock` 缓存 `GROK_EXTRA_CA_BUNDLE`、1 MiB 上限与损坏证书跳过）、严格 HTTP/2 keepalive（取消自动降级 HTTP/1.1 回退）、按 `(cookie_scope, proxy, user_id)` 及域名严格隔离的连接池与 Cookie 池，以及发往 `cli-chat-proxy.grok.com` 且 >= 64 KiB JSON 请求体的 2 MiB 窗口流式 Zstandard level 3 压缩。
  - 仅提供官方 Grok Build 订阅的三种登录方式（`grok_oauth` 浏览器 PKCE、`grok_device` RFC 8628 设备码、`grok_sso` 一次性 Web SSO 转 OAuth，移除多余的 `grok_apikey` 方式）；新建账号打开 `GrokBuildAuthForm` 时立即预生成 UUID v4 填入专属设备标识 `Agent ID`（支持手动修改或点击“重新生成”）并在授权及保存时原样保留，未存储 `agent_id` 的账号按 `accountID` 确定性派生并在首次刷新时固化，确保每个 Grok 账号 1 对 1 固定 `x-grok-agent-id`、进程级 `(accountID, bootNonce)` `x-grok-session-id` 与带原子序号的 `x-grok-req-id`（绝不混入下游 `apiKeyID`）；统一设备码与 SSO 换码的 `x-grok-client-surface: cli`，加固 `/auth/sso/convert`（纯浏览器头访问 `accounts.x.ai`、多 Cookie 提取 `sso` 与有界轮询换码），403 消费上限阻断（如 `personal-team-blocked:spending-limit`）自动计费冷却换号，修复 `/billing/probe` 非 2xx 与 `null` 周周期处理，默认模型补齐 `grok-voice` 且 `/grok/v1/tts` 改为 `modelSource: "plugin"`，流式 `/v1/images/*` 补发 `Accept: text/event-stream`；原生服务 `/v1/responses`、`/v1/chat/completions`、`/v1/images/*` 及自有 `grok_media` 平台的 `/grok/v1/videos/*`、`/grok/v1/tts`、`/grok/v1/stt`。规则见 CONTRACTS §144、[PLUGIN-GROK-BUILD.md](next/docs/PLUGIN-GROK-BUILD.md)。
- **构建与滚动升级说明**：内置插件升级在滚动计划完成、全部节点运行 0.1.322（或 >=0.1.321）后才开始（CONTRACTS §37）。镜像与多架构发布构建先经 `next/Dockerfile` 的 `codex-cli-bins`、`grok-cli-bins` 阶段编出静态链接 TLS 的二进制，以 `CODEX_CLI_BINS_DIR` / `GROK_CLI_BINS_DIR`（单架构可用 `CODEX_CLI_BIN` / `GROK_CLI_BIN`）交给 `build-go.sh` 打入 `.s2plugin`，见[网关部署手册](next/deploy/gateway/README.md)“构建与发布”。上线后 codex 的上游会话 ID 算法切换，提示缓存亲和会重建一次。

## 2026-11-30

### 核心 0.1.321、核心 0.1.322：合入上游 codex 0.3.x、grok_build 0.1.x 与 Rust 传输桥（PR #4）（`1ae824e0a`、`3326789cb`；无迁移；只发到 ec2pool 单节点；网关仍 0.1.139）

- **0.1.321**（北京时间 2026-11-30 16:14）：develop `1ae824e0a` 合入上游 codex 0.3.0、grok_build 0.1.0，moderation 升到 0.13.1。清单 `7819a961…a133`，计划 `5b6e30e0…` 从 16:14:35 执行到 16:14:44，`/readyz` 返回 503 约 4.0 秒。
- **0.1.322**（北京时间 2026-11-30 18:28）：develop `3326789cb` 带 codex 0.3.1、grok_build 0.1.1（要求核心 >=0.1.321），并下线 `grok_apikey`。清单 `3576de72804e8b4b83ef10aee423d2f6c9db0a27ee634dbca0d4a1d473a75004`，计划 `56f936e5…` 从 18:28:37 执行到 18:28:47，`/readyz` 返回 503 约 4.1 秒。
- 两版都打了双架构 bundle。详细记录在 ec2pool 的 `rel321/RELEASE.md` 和 `rel322/RELEASE.md`。server 没有升这两版，直接从 0.1.320 升到了 0.1.324。改动内容见 2026-12-01 那一节里“插件自定义上游传输桥”一条。
- 回退：不能回到 0.1.320 及更早的版本，因为 codex 0.3.1 和 grok_build 0.1.1 要求核心 >=0.1.321。

### 核心 0.1.320：chat `json_object` 请求转 Responses 时 system 留在 input，只流式上游不带 status 的 `invalid_request_error` 按 400 返回、不换号（`4bfdb952c`；无迁移；ovh 集群滚动、ec2pool 单节点；网关仍 0.1.139）

- **构建**：两处都在本机从 develop `4bfdb952c` 构建（PR #2 的合并提交 = 0.1.319 的 `f1152a84f` 加上 PR #1 的修复（`fccdd4e1f`，只改 `next/server/internal/gateway`、`internal/devenv` 和文档）与 0.1.319 的发布记录；核心迁移仍到 0126，schema 仍 `f8252885…5531`，Host API 10）。ovh：worktree `~/sup2api/release-0.1.320`，`stage/own-0.1.320/`（取 0.1.319 的 rolling 脚本；156 秒），插件密钥 `sup2api-plugins-2026`（`PREV_TRUST_SHA256` `fcb98208…7b08` 与线上一致），清单 `c3b4ede1064e77423201db4fc43cf115883e27bb1052d8246352000164112975`（amd64 `d657752c…0d64`、arm64 `e2c0578c…afa6`）。ec2pool：`src320`，`stage/own-0.1.320/`（取 own-0.1.318 的脚本；167 秒），`sup2api-ec2pool-2026`（`PREV_TRUST_SHA256` `2214b9b9…03ad`），清单 `b0cd73674ee5661e102b320a35c829735f77ede0b5021087341408ea9be23995`（amd64 `45e00e4b…45a4`、arm64 `14bad5a5…805a`）。两边都是 rolling，核心 amd64 `sub2api` `b32df2fd…da77` 逐字节相同。内置插件版本与 0.1.319 相同（anthropic 0.4.0、codex 0.2.5、dynweight 0.7.0、gemini 0.4.1、mailer 0.1.5、moderation 0.13.0、newapi 0.1.2、openai 0.5.0、sub2api 0.1.2、typesafe 0.1.1）。PR #2 的 next CI 里 “sdk, tools and e2e” 因 `released-check`（moderation 0.13.0 源码变了没升版本，已知）失败、后面三步没跑；发布前在 `4bfdb952c` 上本地补跑 mock-upstream、e2e（只编译）、go.sum / go.work.sum 检查，全部通过。
- **ovh 集群**（北京时间 2026-11-30 00:57–01:00，用户同意发布）：00:57:09 import，预检 rolling-v1、无阻断（expected_revision 603），计划 `700039faf8be4202c88e416a2b2b4067` 00:57:21.3→01:00:00.8（先 sup2api-ccp：00:57:31 让出、00:58:03 就绪、00:58:09 恢复；后 sup2api-1：00:58:10 让出，排空 6 个在途请求到 00:59:54，00:59:58 就绪），ovh 3130 与 api.prophey.ai `/readyz` 全程 200。没有关 new-api 渠道 392。
- **ec2pool**（北京时间 01:02，0.1.319 没有发到这里，从 0.1.318 直接升）：01:02:04 import，预检 primary-first-v1（单节点，expected_revision 28），计划 `a63667f3af754944ed1a07b627353c76` 01:02:12.9→01:02:21.0；`/readyz`（本机 18080 与公网 sslip）503 01:02:17.8→01:02:20.9 约 3 秒。内置同步把 codex 0.2.3 升到 0.2.5。
- **核验**：ovh 两节点核心 0.1.320、网关 0.1.139；8 个启用插件（anthropic、azure_openai、codex 0.2.5、dynweight、gemini、mailer、moderation、openai）active、ready、restarts 0，payment 仍 disabled；临时密钥（分组 9，账号 129）经 api.prophey.ai 的 claude-haiku-4-5 非流式、流式 `/v1/messages` 200、`billed`，密钥已删；sup2api-1 自计划开始 ERROR 0（WARN 只有让出、重启、Landlock、超管登录）；sup2api-ccp 的容器日志没有查（没有 clicodeplus 的访问），按 `/nodes` 与 usage_logs 看正常。api_key 118（渠道 392）升级前 10 分钟 347/347、计划期间 50/50、升级后 10 分钟 299/299 成功，5xx 0；同期全部密钥只有 1 个 400。ec2pool：核心 0.1.320、网关 0.1.139，5 个启用插件（anthropic、codex 0.2.5、gemini、moderation、openai）active、restarts 0，日志 ERROR 0（WARN 是已知的 Landlock、验签关闭、内置包同版本不同内容）。**ec2pool 的请求链路没有实测**：73 个 codex 账号自 11-29 19:00 起全部停用（不可调度），24 小时内无请求；`chatgpt_test.py` 11 个请求全部 503 `no_available_account`（临时密钥已删），账号没有动。记录在 ovh `~/rel320/`、ec2pool `/opt/sup2api-gw/rel320/`。
- 回退：无迁移，ovh 可用 0.1.319 清单 `4a53857c…2221` 建滚动计划，ec2pool 可用 0.1.318 清单 `12a0756d…d7dd` 建 primary-first 计划（单节点会停服几秒）（插件只升不降，codex 留在 0.2.5）。

本次发布包含的改动：

#### 核心：chat `json_object` 请求转 Responses 时 system 留在 input；流内不带 status 的 `invalid_request_error` 按 400 返回、不换号（无迁移）

- `/v1/chat/completions` 带 `response_format: {"type":"json_object"}`、经核心转成 Responses（如 codex 账号）时，开头的 system/developer 消息不再并入 `instructions`，按原位置作为 `role: developer` 的 input 消息发送，也不写 `instructions`。Responses 只在 input 消息里找 “json” 字样，此前 “Reply in JSON.” 之类写在 system 里的请求会被上游拒绝。普通请求和 `json_schema` 请求不变（CONTRACTS §83.2）。
- 上游只接受流式的账号（codex）在 200 的 SSE 里回 `error` / `response.failed` 事件、不带 `status` 且错误类型是 `invalid_request_error` 时，按 400 交给插件分类并返回客户端，不再按 502 冷却账号、换号重试；code 为账号或凭证类（如 `account_deactivated`、`invalid_api_key`）的仍按 502 换号，自动停用的关键字规则照常生效（CONTRACTS §83.1）。
- 客户端要流式时，回答开始前的流内错误事件仍按 §138 一律 500（所有者定），不在此列；`json_object` 请求的 system 留在 input 后，这类请求本身也不再触发这个错误。

## 2026-11-29

### 核心 0.1.319 + codex 0.2.5：上游 401 立即续期并重发、账号绑定的头、WebSocket 流内用量事件与断线重连，codex 协议与官方 Codex CLI 对齐（`f1152a84f`；无迁移；ovh 集群滚动；网关仍 0.1.139）

- **构建**：在 ovh 本机从 develop `f1152a84f` 构建（= 0.1.318 的 `268bdf448` 加上 core-http 的 401 恢复与账号绑定头、WebSocket 用量事件与重连、codex 0.2.4/0.2.5；核心迁移仍到 0126，sdk proto 只给 `BuildRefreshRequestRequest` 加了 `reason` 字段，Host API 10），worktree `~/sup2api/release-0.1.319`，`stage/own-0.1.319/`（取 0.1.318 的 rolling 脚本；155 秒），插件密钥 `sup2api-plugins-2026`（`PREV_TRUST_SHA256` `fcb98208…7b08` 与线上 `trust.pub` 一致）。清单 `4a53857c5a43b3bb497e2be711e1c84f4a3e08abc74216049bc214b3b6b02221`（amd64 `d6cda567…55e0`、arm64 `77f45d08…871b`），strategy rolling，schema 仍 `f8252885…5531`（0126）。核心 amd64 `sub2api` `9011a743…82ed`。内置插件只有 codex 升到 0.2.5，其余版本与线上相同（anthropic 0.4.0、dynweight 0.7.0、gemini 0.4.1、mailer 0.1.5、moderation 0.13.0、newapi 0.1.2、openai 0.5.0、sub2api 0.1.2、typesafe 0.1.1）；SDK 变了，这些同版本的包内容与 0.1.318 的不同，节点上继续跑已装的同版本包，内置同步只换了 codex。GitHub next CI 在 `f1152a84f` 上 `released-check` 失败（moderation 0.13.0 源码变了没升版本），其余任务通过；codex 0.2.5 的 Release `plugin-codex-v0.2.5` 已由 plugin release 发出。
- **ovh 集群**（北京时间 2026-11-29 21:40–21:43，用户同意直接带流量滚动上线）：21:40:03 import，预检 rolling-v1、无阻断（expected_revision 601），计划 `c6afffdd6de78170af1025fe8172acd4` 21:40:42.3→21:43:12.9（先 sup2api-ccp：21:40:52 让出、21:41:21 就绪、21:41:27 恢复；后 sup2api-1：21:41:30 让出，排空 10 个在途请求到 21:43:05，21:43:10 就绪），ovh 3130 与 api.prophey.ai `/readyz` 全程 200；`revision` 601→603。没有关 new-api 渠道 392。
- **核验**：两节点核心 0.1.319、网关 0.1.139；8 个启用插件（anthropic、azure_openai、codex、dynweight、gemini、mailer、moderation、openai）active、ready、restarts 0，payment 仍 disabled；内置同步 21:43:26 在 sup2api-1 把 codex 0.2.3 换成 0.2.5，两节点都是 0.2.5。临时密钥（分组 9，账号 129）经 api.prophey.ai 的 claude-haiku-4-5 非流式、流式 `/v1/messages` 200、`billed`，密钥已删。sup2api-1 自计划开始只有 1 条 ERROR：21:47:15 `gateway: request unreported, not billed`（账号 129 的 claude-opus-5-5 流，上游回了 200 但没有用量；这类 `usage_unreported` 自 11-27 18:48 起在 0.1.317/0.1.318 上已有 13 次，不是新问题）；**sup2api-ccp 的容器日志没有查**（没有 clicodeplus 的访问），改看 `/nodes` 的节点与插件状态和 usage_logs 按节点的统计。api_key 118（new-api 渠道 392）升级前 21:30–21:40:42 161/161、计划期间 42/43、升级后 10 分钟 168/169 成功；两个 502 都是账号 129 上游回的 `Internal server error`（同一账号 129 上共 2 次尝试后返回，sup2api-ccp 21:43:08、sup2api-1 21:47:15），11-29 当天升级前已有 61 个同类 502，没有别的 5xx。记录在 ovh `~/rel319/`。升级后 1 小时复核（北京时间 22:57，`~/rel319/verify-1h.out`、`cmp1h.out`）：两节点仍 0.1.319、插件正常；升级前后 1 小时成功率 99.74%（1547）→ 99.67%（1808），5xx 3→2，均为账号 129 上游 502；这 1 小时内没有上游 401，新的 401 续期重发尚未被线上流量触发，有 codex/vertex 的 401 时再看日志。
- 回退：无迁移，可用 0.1.318 清单 `bd95b577…4891` 建滚动计划（插件只升不降，codex 留在 0.2.5）。

本次发布包含的改动：

#### codex 0.2.5 与核心改动：协议与官方 Codex CLI 对齐（无迁移，可滚动；插件在旧核心上照常工作，只是没有核心那部分）

（0.2.4 是本批前半部分合入 develop 时 CI 自动发出的 Release，只含插件改动，不登记商店。）

- 会话头改为 Codex CLI 的 `session-id` / `thread-id` / `x-client-request-id`（ChatGPT 按 `session-id` 做提示缓存亲和，原来的 `session_id` / `conversation_id` 可能没起作用；上线后对比 ec2pool codex 的 cache_read/input，基线 26.6%）。
- 转交客户端的 `x-codex-turn-state` 粘性路由令牌；核心把同名响应头回给客户端（`core.ProviderHeaders`）。
- 令牌刷新去掉 scope、带 `refresh_reason`，失败分类与 Codex CLI 相同（更少把账号判成需重新授权）。
- Sign in with Codex 的 scope、回调地址（`127.0.0.1:1455`）、授权地址的 `originator` 与 Codex CLI 相同；FedRAMP 账号带 `x-openai-fedramp`；email 可从 profile 声明读。
- 不模仿 TLS 指纹和 User-Agent / originator 等客户端身份。详见 `next/docs/PLUGIN-CODEX.md` 第 25 节。
- WebSocket 会话里的 `codex.rate_limits` 用量事件也更新 5 小时 / 周窗口（清单 `quota.events`，需核心带 CONTRACTS §142，旧核心忽略）。
- 两个类型把 `x-codex-turn-state` 声明为 `accountBoundHeaders`；续期原因映射成官方的 `refresh_reason`（`proactive_expiry` / `forced` / `unauthorized_recovery`）。需要下面的核心改动才生效，旧核心上照旧。

#### 核心：上游 401 立即续期并重发、换号不交账号绑定的头、续期原因（CONTRACTS §141；无迁移，可滚动；插件协议、Host API 不变）

- 声明了 `refresh` 的账号类型（codex、vertex）在网关请求上收到上游 401 时，核心立即对这个账号续期一次（同一把账号锁，锁被占时等它结束；它在这份凭证上续期失败了就不再重复），成功后在同一账号上重发这次尝试，不冷却、不换号；续期失败或重发仍 401 照旧分类。每个请求每个账号最多一次。HTTP 请求和 WebSocket 握手都生效。
- 清单 `accountTypes[].platforms[].accountBoundHeaders`：请求换到另一个账号后，交给插件的客户端头里去掉这些头（必须是生效的 `passHeaders` 的子集，清单检查）。
- `BuildRefreshRequestRequest` 加 `reason`（定时扫描、管理员强制、保存后、401 恢复）。

#### 核心：WebSocket 流内用量事件；上游连接结束不再关闭客户端连接（无迁移，可滚动；CONTRACTS §142）

- 清单 `quota.events`：账号类型可声明上游 WebSocket 消息里的用量事件，核心按与响应头相同的窗口名采样，消息照常转发，不据此禁用账号。
- 上游 WebSocket 连接断开（如上游 60 分钟连接上限）时客户端连接保留：进行中的一轮回 502 错误事件，下一轮重新调度、新建上游连接（此前以 1011 关闭客户端连接）。

## 2026-11-28

### 核心 0.1.318：只因模型列表接不了的请求回普通 503，不再装成 529 过载（`134e0c8d9`、`85c41a8cf`；无迁移；ovh 集群滚动；网关仍 0.1.139；ec2pool 单节点）

- **构建**：在 ovh 本机从 develop `268bdf448` 构建（= 0.1.317 的 `a6c57802c` 加上 `134e0c8d9`、`85c41a8cf` 和两条发布记录；`a6c57802c..268bdf448` 只改了 `next/server/internal/gateway` 和文档），worktree `~/sup2api/release-0.1.318`，`stage/own-0.1.318/`（取 0.1.316 的 rolling 脚本；153 秒），插件密钥 `sup2api-plugins-2026`（`PREV_TRUST_SHA256` 与线上 `trust.pub` 一致）。清单 `bd95b577665eeac823eae812e8a739660ff67aa6c6c20569d166f26fe7864891`（amd64 `87b72557…e4db`、arm64 `08b0b2b0…febc`），strategy rolling，Host API 10，schema 仍 `f8252885…5531`（0126）。核心 amd64 `sub2api` `12b41a9a…9e37`。内置插件版本与线上相同（anthropic 0.4.0、codex 0.2.3、dynweight 0.7.0、gemini 0.4.1、mailer 0.1.5、moderation 0.13.0、newapi 0.1.2、openai 0.5.0、sub2api 0.1.2、typesafe 0.1.1）。
- **ovh 集群**（北京时间 2026-11-28 01:50–01:52，用户“先改更新到ovh”）：01:50:40 import，预检 rolling-v1、无阻断（expected_revision 599），计划 `54daead171e0a169db535cf2a6b2bab9` 01:50:52.2→01:52:08.5（先 sup2api-ccp 后 sup2api-1），ovh 3130 与 api.prophey.ai `/readyz` 全程 200；没有关 new-api 渠道 392（无迁移滚动）。
- **核验**：两节点核心 0.1.318、网关 0.1.139；8 个启用插件（anthropic、azure_openai、codex、dynweight、gemini、mailer、moderation、openai）active、ready、restarts 0，payment 仍 disabled；临时密钥（分组 9，账号 129）经 api.prophey.ai 的 claude-haiku-4-5 非流式、流式 `/v1/messages` 200；另一把临时密钥请求分组 9 里没有启用账号列出的 claude-sonnet-4-5-20250929，非流式、流式都回 **503** `{"error":{"code":"no_available_account","message":"no account in this group serves this model","type":"api_error"},"type":"error"}`，使用记录 503、`no_account`；两把密钥已删。01:50:40 起两节点日志 ERROR 0。api_key 118（new-api 渠道 392）升级前 10 分钟 176/176、计划期间 26/26、升级后 10 分钟 208/208 成功，5xx 0；new-api 侧 392 同期 0 个错误。记录在 ovh `~/rel318/`。
- **ec2pool**（北京时间 2026-11-28 02:45，用户“更新到ec2pool”）：同一提交在那台机器上构建（168 秒，核心 amd64 `sub2api` 与 ovh 逐字节相同，`sup2api-ec2pool-2026` 签名），清单 `12a0756d69f33f66f96d87d097de50fe11b7597fca26f7e017fe844ab633d7dd`，rolling。预检 primary-first-v1（单节点，expected_revision 26），计划 `b32783b078ef5cf621e03d81fa5462ef` 02:45:48.6→02:45:55.1；`/readyz` 503 约 4 秒（02:45:51.5→02:45:55.5）。核心 0.1.318，5 个启用插件 active、restarts 0，日志无 ERROR；`chatgpt_test.py`（临时密钥，已删）11 个请求全部 200、`billed`。chatGPT 分组（73 个账号都有模型列表）请求列表外的 gpt-4o-mini：openai 格式 503 `no_available_account`「no account in this group serves this model」（0.1.317 是「no available account」），anthropic 格式仍 404（全部协议绑定）。key 1 升级后 12 分钟 6/6 成功（流量在升级前已回落）。
- **观察**：11-27 18:10 管理员已把 claude-haiku-5-5 加进账号 129 的模型列表（审计 10971），之后经 392 的 claude-haiku-5-5 都是 200，线上真实流量暂时碰不到这条新分支。
- 回退：无迁移，可用 0.1.317 清单 `4b9375b3…81e0` 建滚动计划。ec2pool 可用 0.1.317 清单 `97a426cf…cd3e`。

本次发布包含的改动：

#### 只因模型列表接不了的请求回普通 503，不再装成 529 过载（CONTRACTS §11.6；无迁移，可滚动）

- 候选账号和冷却中、限时停用的账号全部因配置接不了这个请求，其中有账号是模型列表不含请求的模型（其余是协议绑定）时，所有格式都回 503 `no_available_account`「no account in this group serves this model」；`anthropic` 格式的 `error.type` 为 `api_error`，不再改写成 529 `overloaded_error`，客户端不会白白退避重试。全部是协议绑定时仍是 404；冷却、并发满、限流仍是 529/429。起因：11-27 线上分组 9 唯一可用账号的模型列表不含 claude-haiku-5-5，249 条请求全部回 529。

## 2026-11-27

### 核心 0.1.317：核心内置在线充值，优惠码、兑换码搬进核心（`a6c57802c`；迁移 0126；ovh 集群与 ec2pool 单节点 primary-first；网关仍 0.1.139）

- **构建**：在 ovh 本机从 develop `a6c57802c` 构建（worktree `~/sup2api/release-0.1.317`，`stage/own-0.1.317/`，取 0.1.316 的脚本、0.1.313 的 maintenance 断言；155 秒），插件密钥 `sup2api-plugins-2026`（`PREV_TRUST_SHA256` 与线上 `trust.pub` 一致）。清单 `4b9375b380a7f17ec23f7b20ef2b6e70f09150df6a9848cad29d104a1fd781e0`（amd64 `e92744ed…f5b5`、arm64 `6e1831da…0408`），strategy maintenance，Host API 10，schema `d3f7a424…b927` → `f8252885…5531`。内置插件版本与线上相同（anthropic 0.4.0、codex 0.2.3、dynweight 0.7.0、gemini 0.4.1、mailer 0.1.5、moderation 0.13.0、newapi 0.1.2、openai 0.5.0、sub2api 0.1.2、typesafe 0.1.1），payment 不再内置。
- **发布前**（北京时间 22:01）：手册 `next/deploy/rollback/topup-0126-release.md` 第一节第 3 项只读计数全为 0（插件优惠码、未使用兑换码、订单都没有）；预检 primary-first-v1、无 blocker（expected_revision 597）；22:01:53–22:02:00 停用 payment 插件 0.2.0（rollout 309，两节点 stopped，未卸载）。没有关 new-api 渠道 392（用户选带流量升级），没有 `pg_dump`。
- **ovh 集群**（北京时间 2026-11-27 22:02–22:03，用户“更新到ssh ovh”“晚上吧”）：计划 `26ca18e49618effde1c58d3c06e6e9d4` 22:02:10.4→22:03:00.4，迁移 0126 于 22:02:30.4 应用（无 “payment plugin tables not readable” 警告）；**停服**：ovh 3130 与 api.prophey.ai `/readyz` 503 22:02:26→22:02:35 约 9 秒；ccp 22:02:59 恢复 local。
- **核验**：两节点核心 0.1.317、网关 0.1.139；8 个启用插件 active、ready、restarts 0，payment disabled；临时密钥（分组 9，账号 129）非流式、流式 `/v1/messages` 200、`billed`，密钥已删；六张新表都在，`promo_codes` 0、`redeem_codes` unused 0；`GET /api/v1/topup/settings` 200，菜单有“充值/支付”分组与“充值记录”；22:01:30 后两节点无 ERROR，22:03 后 usage_logs 无 5xx（维护期间 4 个 499）。记录在 ovh `~/rel317/`。
- **ec2pool**（北京时间 2026-11-28 00:30–00:31，用户“更新上去”）：同一提交在那台机器上构建（184 秒，核心二进制与 ovh 逐字节相同，`sup2api-ec2pool-2026` 签名），清单 `97a426cfdd766334e3af54a67734a8988050bf20c16d8eb064df1eb53cffcd3e`，maintenance。payment 插件没装，不用停用。预检 primary-first-v1（单节点，expected_revision 24），计划 `41ba1a40f002b086859500e1f4444194` 00:30:56.9→00:31:03.7，迁移 0126 于 00:31:02.6 应用；`/readyz` 503 约 4 秒（00:30:59.8→00:31:03.8）。核心 0.1.317，5 个启用插件 active、restarts 0，日志无 ERROR；`chatgpt_test.py`（临时密钥，已删）11 个请求全部 200、`billed`；六张新表都在，计数都是 0；`GET /api/v1/topup/settings` 200。外部 New API 的 key 1 自 11-27 13:35 起没有请求，升级前后成功率无从对照。
- **待办**：确认不再回退后卸载 payment 插件并在 touwaeriol/sup2api-plugin 下架 `sub2api/payment`；在线充值默认关闭，需管理员在“充值配置”配好网关再打开。
- 回退：0126 只新建表，可用 0.1.316 清单 `93fe8530…3f14` 建反向计划；回退前按手册第三节关充值、查在途订单、兑换码对账，再重新启用 payment 插件。ec2pool 可用 0.1.316 清单 `93dafeb0…54bb` 建反向计划。

本次发布包含的改动：

#### 核心内置在线充值：易支付、Stripe、插件扩展支付方式；优惠码、兑换码搬进核心（CONTRACTS §140；迁移 0126，只新增表，可回退）

- **在线充值**：核心内置易支付与 Stripe 两个网关，插件可经新能力 `payment.gateway.v1`（高风险宿主权限 `payment.gateway`）扩展其他支付方式。下单、回调、查单只有一条代码路径；回调先验签（回应带 nosniff 与 CSP，按 IP 限流），再在一个事务里逐项核对网关、商户、方式、会话、状态、金额与币种、流水号和事件 id，入账与订单完成在同一个事务里（锁住订单行，不用租约）；订单状态按一张迁移表走，进入失败、过期、取消时同事务释放优惠码；下单前先查单笔 100000、单日 1000000 的上限（单日把迟到窗口内仍可能付款的订单也算上），免得用户为入不了账的订单付钱。易支付只收人民币。二维码由服务端生成 PNG。网关返回的支付地址必须是 https。站点地址必须是 https 才能开通。管理员订单只读，不退款、不补单，订单详情可看回调事件。
- **配置**：系统设置新增“充值配置”页（`/settings?tab=topup`，`topup:manage`），密钥加密存储、接口只回显 `******`；侧栏新增“充值/支付”分组：充值订单、兑换码、优惠码。
- **用户侧**：钱包始终显示充值卡（未开通时显示“暂未开放在线充值”）和兑换码卡；普通用户、运维、供应商代理角色默认获得 `topup:use`、`redeem:use`。
- **优惠码**：每人每码一次、最低金额、使用记录；**兑换码**：只存哈希与末 4 位，同事务兑换，按用户限速、连续失败锁定一小时防爆破；生成兑换码（`redeem:manage`）只给超级管理员，因为它等于铸币。
- **账本**：新类型 `topup`、`promo_bonus`、`redeem`。
- **限流应答**：控制台所有带等待时间的 429（登录、兑换码、充值下单等）都带 `Retry-After` 头与 `details.retry_after_seconds`（向上取整、至少 1 秒）；按用户、按地址的限流器出错时一律放行（CONTRACTS §3.1）。
- **插件契约**（未发布，直接改名）：`PaymentResult.amount` 改为 `amount_minor`，`ParseNotification*` 改为 `ParsePaymentNotification*`，SDK `NotificationHeader` 改为 `PaymentNotificationHeader`；通知应答随解析结果一起返回，不再按网关共享，修复并发通知应答串号；币种小数位表在 `sdk/protocol`，插件用 `pluginsdk.PaymentMinorUnits`。
- **插件**：删除 payment 插件（`next/plugins/payment`），商店下架 `sub2api/payment`；迁移 0126 一次性复制它的优惠码和未使用的兑换码。开发用的模拟网关在 `sdk/pluginsdk/pluginsdktest/mockpay`，不打包、不发布。
- **依赖**：新增 `github.com/stripe/stripe-go/v87`，`shopspring/decimal` 升到 1.5.0。
- 发布与回退见 `next/deploy/rollback/topup-0126-release.md`（带迁移，发布前先关 newapi 接 sup2api 的渠道）。

## 2026-11-25

### 核心 0.1.316：插件的 `client_status` 生效，codex 0.2.3 把 `server_is_overloaded` 回成 529（`83f734cb3`；无迁移；ovh 滚动、ec2pool 单节点；网关仍 0.1.139）

- **构建**：两处照 0.1.315 的做法在本机从 develop `83f734cb3` 构建（ovh `stage/own-0.1.316/` 158 秒，`sup2api-plugins-2026`；ec2pool 162 秒，`sup2api-ec2pool-2026`），核心二进制两边逐字节相同（amd64 `sub2api` `6d59bdc1…ff0a`），内置 codex 0.2.3（包摘要两边都是 `ed365994…9b99`，只差签名）。ovh 清单 `93fe853040de1f504322c3b38b1e205aac5bf79669dbebc33a1186c5a3c45f14`（amd64 `fc4bcc1f…0b39`、arm64 `1acfd8f4…0271`），ec2pool 清单 `93dafeb00beeaa4a2a4927841baa8e93cd9d341de5bf950f20a8ece4980454bb`（amd64 `1185e9b2…b24b`、arm64 `86980084…cab3`），都是 rolling，schema 不变。GitHub next CI 在 `83f734cb3` 上 plugins 任务失败（dynweight、guard、moderation、payment 四个用数据库的插件，CI 里内嵌 PostgreSQL 的问题），本地对真实 PostgreSQL 16 跑同一个检查全部通过；codex 0.2.3 的 Release `plugin-codex-v0.2.3` 已由 plugin-release 发出，并登记到 touwaeriol/sup2api-plugin 的 develop（`cdf865f`）。
- **ovh 集群**（北京时间 2026-11-25 19:55–19:56，用户“合并 pr，更新服务”）：import 后预检 rolling-v1、无阻断（expected_revision 595），计划 `5a96c262c578331dd2bee2a80afb8ac9` 19:55:27.7→19:56:25.1，ovh 3130 与 api.prophey.ai `/readyz` 全程 200；没有关 new-api 渠道 392。核验：两节点核心 0.1.316，codex 0.2.3 等 7 个启用插件 active；临时密钥（已删）非流式、流式 `/v1/messages` 200、`billed`；两节点日志无 ERROR。
- **ec2pool**（北京时间 19:57）：import 后预检 primary-first-v1（单节点，expected_revision 22），计划 `385356769033597463fa127f22a335bf` 19:57:29.3→19:57:37.1；`/readyz` 503 约 3.0 秒（19:57:34.3→19:57:37.3）。核心 0.1.316，codex 0.2.3（内置同步 19:57:42 升级，rollout 23）等 5 个启用插件 active、restarts 0，日志无 ERROR；`chatgpt_test.py`（临时密钥，已删）11 个请求全部 200、`billed`。
- **观察**（ec2pool，19:57–20:10）：外部 New API 的 key 1 共 118 个请求，108 个成功；失败 10 个里 7 个是 `server_is_overloaded`，客户端收到 **529**（使用记录状态 529、`upstream_error`），另有 `server_error` 的 502 等。这些 529 都是 attempts 1、没有换号：北京时间 19:58:07 超级管理员（user 1，控制台）把故障策略改成了 revision 2、`retry_enabled: false`（不是发布脚本改的；历史在 `failure_policy_history`），之后上游 5xx 一律直接返回。19:58 之前（revision 1）同类过载会先换号。
- 回退：无迁移，可滚动回 0.1.315（ovh 清单 `22bd9df8…3f08`、ec2pool `ef85b6ef…f0ea`）。

本次发布包含的改动：

#### 插件的 `client_status` 生效；codex 0.2.3：`server_is_overloaded` 回给客户端 529（`83f734cb3`；CONTRACTS §139）

- **核心**（CONTRACTS §139）：插件在 `ClassifyError` 里给出的 `client_status`（400–599）现在就是上游错误回答的回复状态和使用记录的状态，有没有故障策略都一样；以前核心总用上游状态覆盖它。故障策略照旧按上游状态匹配，重试、换号不变；回复 body 照旧是上游原样。现有其他插件都不设它，行为不变。
- **codex 0.2.3**（[PLUGIN-CODEX.md](next/docs/PLUGIN-CODEX.md) 第 24 节）：错误码 `server_is_overloaded`（ChatGPT 后端过载，开头的流内错误事件被核心按 500 交来，或只流式收集时按 502）给 `client_status` 529，其余分类不变（5xx 冷却 10 秒、换号）。换号用完时客户端收到 HTTP 529，body 是上游错误对象（`{"error":{"message":"Our servers are currently overloaded. Please try again later.","type":"service_unavailable_error","code":"server_is_overloaded",…}}`）。需要带 §139 的核心才生效；在旧核心上照旧是 500（只流式收集时 502）。经转换的 Anthropic Messages 入站同样是 529，body 是上游的 OpenAI 形状错误体（§26.6，不重新包装成 `overloaded_error`）；WebSocket 轮次不受影响。

### 核心 0.1.315：Responses 流扣到回答开始，开头的过载错误按 HTTP 500 换号（`22e17fd6f`，含 `a3b1dfdc5`；无迁移；ovh 滚动、ec2pool 单节点；网关仍 0.1.139）

- **构建**：两处照 0.1.314 的做法在本机从 develop `22e17fd6f` 构建（ovh `stage/own-0.1.315/` 157 秒，`sup2api-plugins-2026`；ec2pool `/opt/sup2api-gw/stage/own-0.1.315/` 167 秒，`sup2api-ec2pool-2026`），核心二进制两边逐字节相同（amd64 `sub2api` `1e1e21da…9445`）。ovh 清单 `22bd9df8f0c446f39ad5b7c55e5bd65456ec4af3092732fbd1dd49a961993f08`（amd64 `28516fac…ca63`、arm64 `909073f4…33da`），ec2pool 清单 `ef85b6efda27136a7c93ec5be4f488afd65a546302dfa8202162f45d568af0ea`（amd64 `a73ce738…c635`、arm64 `0fcc3f85…aab8`），都是 rolling，schema `d3f7a424…b927` 不变；内置插件版本不变。
- **ovh 集群**（北京时间 2026-11-25 16:09–16:10，用户“同意发布 0.1.315 到 ovh 和 ec2pool”）：import 后预检 rolling-v1、无阻断（expected_revision 593），计划 `a922afa6602594f2be175397e12959c7` 16:09:30.6→16:10:18.1，ovh 3130 与 api.prophey.ai `/readyz` 全程 200；没有关 new-api 渠道 392。核验（`~/rel315/verify315.py`）：两节点核心 0.1.315，7 个启用插件 active，强制检测无更新；临时密钥（已删）非流式、流式 `/v1/messages` 200、`billed`；两节点日志无 ERROR。
- **ec2pool**（北京时间 16:11）：import 后预检 primary-first-v1（单节点，expected_revision 20），计划 `dda7e23bda61801c249ba3464f68a91c` 16:11:04.7→16:11:12.4；`/readyz` 503 约 3.0 秒（16:11:09.6→16:11:12.6，公网 sslip 同样）。核心 0.1.315，5 个启用插件 active、restarts 0，日志无 ERROR。`evtypes.py`（临时密钥，已删）8 个流式请求都成功，其中一个开头过载：账号 47 记 500（`http-transient`，`switch_reset`），换到账号 63 成功、`billed`。
- **效果**（ec2pool，外部 New API 的 key 1，`usage_logs`）：升级前一小时流式 53 个里 16 个因开头过载失败（`response_committed`），0.1.314 期间 12 个里 5 个；0.1.315 上线后 16 分钟（16:11–16:27）流式 24 个全部成功，其中 1 个是开头过载转 500 后换号成功，过载失败 0；非流式 17 个全部成功（6 个经只流式收集的 502 换号成功，原有行为）。同期 WARN `gateway: upstream stream error event` 10 条，原始事件照旧整条记录（例：账号 36 的 `error` 事件，`service_unavailable_error` / `server_is_overloaded`，`retry-after` 364）。
- 回退：无迁移，可滚动回 0.1.314（ovh 清单 `085591c7…af8`、ec2pool `38c993ee…0243`），但那就回到不能换号的状态。

本次发布包含的改动：

#### Responses 流开头就报错时按 HTTP 500 处理，可以换号（CONTRACTS §138；第一版 `038a34977` 随 0.1.314 上线未生效，`a3b1dfdc5` 修正）

- 起因：ChatGPT（Codex）上游自 11-24 起常先回 200，发出 `response.created`、`response.in_progress`、`keepalive`、`response.metadata`，几秒后再发 `error` 事件和 `response.failed`（`service_unavailable_error` / `server_is_overloaded`，“Our servers are currently overloaded”）就结束。核心已经把 200 和开头的事件转给了客户端，故障策略记 `response_committed`，不能换号；下游（例如 New API）收不到用量，记成“上游没有返回计费信息”的 0 费用请求。
- 现在上游协议是 `openai.responses` 的 HTTP 流式回答（按上游协议生效，与插件无关：codex、openai、azure-openai、newapi、sub2api 等账号类型都算，入站是 Responses、经适配的 Chat Completions 或经转换的 Messages 都算），核心先扣住开头，读到回答开始（第一个 `response.` 开头、又不是 `response.created` / `in_progress` / `queued` / `metadata` 的事件，通常是 `response.output_item.added`）再把扣住的字节原样补在前面转发；`keepalive` 等不以 `response.` 开头的事件一起扣住（0.1.314 只扣 created、in_progress，真实上游在错误前还发 keepalive、metadata，修复没生效，0.1.315 改成现在的判定）。在这之前收到错误事件（`error`、无名的 `{"error":…}` 块、`response.failed`），一律按上游 HTTP 500 处理：插件分类，故障策略按 500 重试或换号（线上的 500–599 规则会接住），重试用完客户端收到 HTTP 500 和 `{"error": {...}}`（上游的错误对象）。回答开始之后的错误事件照旧留在流里。开头就断掉的流按传输错误处理，不再给客户端一个没有回答的 200。扣住的时间只受管理员配置的流式空闲超时和上游整体超时约束，没有写死的上限。代价：扣住期间客户端收不到响应头，首字节晚到回答开始（有首字节超时的下游要留意）；使用记录的首字时间（`first_token_ms`）因此记的是回答开始的时间，比以前的 `response.created` 晚；开头就断的流按传输错误处理，故障策略可能重放（上游若其实还在生成会多耗一次额度）。
- 流内错误事件（`error`、无名的 `{"error":…}` 块、`response.failed`；扣住阶段、转发之后、Responses WebSocket 的轮次、只流式上游的收集）都以 WARN `gateway: upstream stream error event` 把原始事件整条记进日志（带 request_id、插件、账号、事件名；转发之后一个流里有几个时只记最后一个），以后据此细分处理；使用记录的错误信息不变。扣住阶段的错误另有一条 `gateway: upstream server error`（500 的通用日志）。
- 契约见 CONTRACTS §138。

### 核心 0.1.314：Responses 流开头扣住、开头的错误事件按 HTTP 500 处理（第一版，线上未生效）；ec2pool 升到带迁移 0125 的核心（`038a34977`；ovh 无迁移、滚动，ec2pool 经过 0125、停机；网关仍 0.1.139）

- **内容**：在 0.1.313 之上只有 `038a34977`（CONTRACTS §138 的第一版：只扣 `response.created`、`response.in_progress`；流内错误事件整条打 WARN）。线上发现 ChatGPT 后端在错误前还发 `keepalive`、`response.metadata`，扣住在 `keepalive` 处就放行了，开头的过载错误照样 `response_committed`、不能换号，行为与 0.1.313 相同；修正在 `a3b1dfdc5`（见“未发布”一节，计划作 0.1.315）。WARN 日志这一半生效了：拿到了真实的过载事件（`error` 事件的 `error` 与 `response.failed` 的 `response.error` 都是 `{"type":"service_unavailable_error","code":"server_is_overloaded","message":"Our servers are currently overloaded. Please try again later.","param":null,"headers":{"retry-after":"359","retry-after-ms":"359000"}}`），流的顺序是 `response.created` → `response.in_progress` → `keepalive` → `response.metadata` → `error` → `response.failed`。
- **构建**：两处各自照 0.1.313 / 0.1.311 的做法在本机从 develop `038a34977` 构建（ovh `stage/own-0.1.314/` 157 秒，用 `sup2api-plugins-2026` 签；ec2pool `/opt/sup2api-gw/stage/own-0.1.314/` 165 秒，用 `sup2api-ec2pool-2026` 签），核心与插件 CLI 两边逐字节相同（amd64 `sub2api` `ef89484b…fe2ad7`）。ovh 清单 `085591c7411c3a6493a4972f58a151177eb81153e26dbf8c57b33efb8b9090bb`（amd64 `789bbfc1…af8`、arm64 `4651ce9a…178`），rolling，schema `d3f7a424…b927` 不变；ec2pool 清单 `38c993ee64946ab6e7cde8660a03ee4815bc29dee76702517cf4c042d1270243`（amd64 `99e44c68…61b`、arm64 `6f109abc…f1c`），maintenance，schema `395364cf…2436` → `d3f7a424…b927`。内置插件版本不变。
- **ovh 集群**（北京时间 2026-11-25 15:35–15:36，用户“同意发布 0.1.314 到 ovh 和 ec2pool”）：import 后预检 rolling-v1、无阻断（expected_revision 591），计划 `b670d19dc04d6236698bafc2db572683` 15:35:32.9→15:36:21.1，先 ccp 后 sup2api-1；ovh 3130 与 api.prophey.ai `/readyz` 全程 200（无 503）。没有关 new-api 渠道 392（无迁移滚动）。核验（`~/rel314/verify314.py`）：两节点核心 0.1.314、网关 0.1.139，7 个启用插件 active，商店频道、`market_stores` 正常，强制检测无更新；经 api.prophey.ai 的临时密钥（分组 9，已删）非流式、流式 `/v1/messages` 200、`billed`；两节点日志无 ERROR；期间真实流量 10 个请求都已计费。
- **ec2pool**（北京时间 15:37）：先按当时的 0125 发布手册（`next/deploy/rollback/0.1.313-market-0125-release.md`，已删除）只读预检，两条检查都是 0 行；`market_sources` 只有 `id=1 local-dev`（本地开发市场 `http://market:8080`），按演练结论不改名，接受 0125 删除；compose 里 `SUB2API_MARKET_SOURCES` 是空字符串（不是必填写法），没有改 compose、没有重建网关容器。没有另做数据库备份（用户规则）。import 后预检 primary-first-v1、无阻断（expected_revision 18），计划 `0307b401bc327db2b4191aaa02d7643e` 15:37:32.3→15:37:40.1，revision 18→20；`/readyz` 503 约 3.0 秒（15:37:37.2→15:37:40.2，公网 sslip 同样）。核验：核心 0.1.314，anthropic、codex 0.2.2、gemini、moderation、openai active、restarts 0；`market_sources` 是官方商店的 `6 正式 main 默认`、`5 测试 develop`，`market_stores` 一行，`plugin_versions.trust_level` 已加（36 个旧版本为 NULL）；日志无 ERROR；`chatgpt_test.py`（临时密钥，已删）chat 与 responses 的非流式、流式都返回 200，流式里有 5 个碰上过载，仍是 `response_committed`（上面说的未生效）。
- 回退：ovh 无迁移，可滚动回 0.1.313（清单 `c32581bb…e324`）；ec2pool 经过 0125，只能恢复备份（没有另做），不回退，修复前进。

### 核心 0.1.313：插件商店（官方商店与频道、信任取自索引）、插件 id = 发布者 + key、账号测试提示缺少模型价格（`be1636496`；迁移 0125，单向，停机维护；网关仍 0.1.139）

- **构建**：照 0.1.308 的做法在 ovh 上从 touwaeriol/sup2api develop `be1636496` 构建（`stage/own-0.1.313/`，153 秒，内置包用 `sup2api-plugins-2026` 重签；`prepare-core-release.sh` 要逐个查 sup2api-1…4 四个节点，现在的集群对不上，所以照旧用 `own-<版本>` 的 env.sh、build.sh、pack.sh）。清单 sha256 `c32581bb642fb67b04e8acfad42b2a448ffb0347256a69d5f61534393691e324`（`release_id` `core-v0.1.313`，amd64 bundle `f9f57de1…dc8`、arm64 `ab2dca1e…dda`），strategy maintenance，schema `395364cf…2436` → `d3f7a424a653aac5cb9e96054b4fb37f2d890a5dc86a4c768c075932d622b927`。内置插件版本与 0.1.312 相同，但 10 个包的字节都变了（SDK 改动编进每个插件），`trust.pub`、`trust.keyid`、`install-only.txt` 不变；核心按版本判断内置插件已就位，继续用库里登记的包，没有重新上传或升级。
- **发布前**：GitHub next CI 通过（`be1636496` 的 run 45456717102；Security Scan 是既有失败）。在生产库副本上演练过一次（本机，同库 OID、两节点、网关 0.1.139 + 核心 0.1.312 起步，`primary-first-v1`，主节点停 3.2 秒，0125 约 10 毫秒，商店装插件、请求计费、日志都正常）。对线上库只读重跑手册第一节第 1、2 项：两条都是 0 行；`market_sources` 只有 `id=1 local-dev`（`http://market:8080/index.json`，以前单机栈的本地市场），按演练结论接受 0125 删除它、不改名（审计里 6 条 2026-09/10 的 `plugin.upload source=market:1` 来自本地市场，不挂到“正式”频道上）。新核心只读 `check-prices` 通过。没有另做数据库备份（Supabase 自动备份的时间点未查）。
- **ovh 集群**（北京时间 2026-11-25 04:00–04:01，用户原话“同意在流量发布版本零点幺点三幺三到 ovh集群。”）：用户选择不停用 new-api 渠道 392，带流量升级（发布前 30 分钟 sup2api 有 1213 个请求，1197 个经 new-api 渠道 392）。03:53:31 import，预检 primary-first-v1、无阻断（expected_revision 589），计划 `75bc4bbb7944a78a5192c09053ef71b4` 04:00:56.7→04:01:49.1，迁移 0125 于 04:01:17.53 应用，revision 589→591；ovh 3130 `/readyz` 503 约 9.1 秒（04:01:12.8→04:01:21.9），api.prophey.ai 约 8.5 秒（04:01:13.2→04:01:21.7，0.5 秒探测）。停机前后的请求：04:00:31–04:01:09 开始的 33 个流式请求里 9 个被切断（记为 499 `client_canceled`），new-api 侧对应 04:01:13 的 5 个 502 和 04:01:16 的 1 个 503（停机窗口里的请求在网关返回 503，不进使用记录）；没有 5xx 进使用记录。之后那位 new-api 用户一度没有新请求，04:03:20 起恢复，200。
- **核验**：两节点核心 0.1.313、网关 0.1.139，7 个启用插件 active、ready、restarts 0；moderation、mailer 的设置可读，dynweight、moderation 仍以 `plg713988_*` 身份连库；`market_sources` 已没有 `public_key`、`url`，是官方商店的两个频道 `67 正式 main 默认`、`66 测试 develop`，`GET /market/sources` 给出 `index-main`、`index-develop` 的地址；`market_stores` 一行（官方商店，touwaeriol/sup2api-plugin）；`plugin_versions.trust_level` 已加（原有 143 个版本为 NULL）；`GET /market/plugins` 正式频道 16 个插件，都是官方；升级后 `check-prices` 通过；经 api.prophey.ai 用临时密钥（分组 9、账号 127，已删）非流式、流式 `/v1/messages`（claude-haiku-5-5）200、`billed`。两节点日志从计划完成起没有 ERROR，唯一一条 ERROR 是 04:01:13 旧核心停止时 River 的 `Error starting transaction: context canceled`。没有从商店装或升级插件，没有重建网关容器。ec2pool 未升级。
- 回退：0125 单向，只能停掉全部节点、把数据库恢复到升级前的备份、换回 0.1.312（清单 `5b3eb0bd…05cc`）。

#### 升级须知

- 发布与回退步骤曾记于 `next/deploy/rollback/0.1.313-market-0125-release.md`（ec2pool 已于 2026-11-25 随 0.1.314 升级，手册已删除）。
- 之后重建网关容器时，先换上不引用 `MARKET_SOURCES` 的 compose，再从两个节点的 `.env` 删掉 `MARKET_SOURCES`（新核心不读它）。

本次发布包含的改动：

#### 账号测试提示缺少模型价格（分支 `feat/account-test-price-check`；无迁移，滚动更新；CONTRACTS §122.5）

- 账号测试照常测上游；测试成功时，如果模型（账号映射之前的名字）在账号的某个分组里没有价格（分组价和全局价都没有；账号不在分组时只看全局价），结果会带上 `warnings`（`model_price_not_configured`，列出缺价的分组）。原来测试成功、客户端调用却被 403 拒绝的情况，现在测试时就能看出来。
- 成功的测试把警告写进最近测试的消息。控制台在模型测试弹窗里显示“成功，有警告”和警告提示条，账号列表“最近测试”显示“有警告”，模型测试和批量测试结束时的提示会附上有警告的个数。

#### 插件商店：官方商店与频道、信任取自索引、去掉密钥、只用 HTTPS、弃用（分支 `feat/market`、`feat/market-official`、`feat/plugin-identity`、`feat/plugin-release`；迁移 0125，单向，改库走 `primary-first-v1`；CONTRACTS §11.1、§136、§137.6；发布与回退见 `next/deploy/rollback/0.1.313-market-0125-release.md`）

- **index.json v2**：核心只拉各频道的 `index.json`，不再有 `index.json.sig`；v2 带 `publishers`（`trust`、`status`、`github`）、插件的 `repo`/`source`/`builtin`/`deprecated`、版本的 `release_url`/`deprecated`/`source_digest`（核心忽略后者）。v1 与 `market.VerifyIndex`/`SignIndex` 删除。发布者 `id` 不合规时整份索引无效；`homepage`、`source`、`release_url` 不是 https 地址时丢弃该字段。
- **商店与频道**（CONTRACTS §137.6）：只有官方仓库能做商店：唯一的商店是登记处 touwaeriol/sup2api-plugin（`market_stores`，0125 种下，可以改名，不能加、删）。频道是仓库的分支，索引在 `https://raw.githubusercontent.com/<仓库>/index-<分支>/index.json`（地址读时推出，不存库）；0125 第一次运行时种下“正式”/`main`（默认）与“测试”/`develop`，管理员可增删改频道、换默认频道，新频道的分支还没有索引时照样保存并提示。新接口 `GET`/`PATCH /market/stores`、`POST /market/stores/:id/sources`、`PATCH`/`DELETE /market/sources/:id`，`GET /market/plugins` 可带 `refresh=true`。`SUB2API_MARKET_SOURCES` 删除，`SUB2API_MARKET_BASE_URL` 只给 e2e、单机栈与本地开发把官方商店指向本地市场，生产不设。市场页先选商店再选频道，系统设置下的“商店配置”页是官方商店的卡片（改名、频道）。
- **迁移 0125**（CONTRACTS §136.5）：先检查（装着非 `sub2api` 发布者的插件、或留着它们退役的标识时升级失败并列出，见下一节），再删除 `market_sources.public_key` 与 `url`、给 `plugin_versions` 加 `trust_level`、建 `market_stores` 并把源行改成官方商店的频道（只保留名为 `official` 的行，其他源行删除）。发布前按手册跑预检查询。
- **只用 HTTPS，包只限 GitHub Release**：频道与包地址只接受 https（跳转也一样），包地址还必须是 `https://github.com/<owner>/<repo>/releases/download/<tag>/<文件>.s2plugin`；开关 `SUB2API_MARKET_ALLOW_HTTP=true` 才接受 http，它和 `SUB2API_MARKET_BASE_URL` 只给本地市场（e2e、single 的 compose 已设），这样的市场不限包地址。
- **发布顺序**：用本地 http 市场的栈要**先换上**透传 `SUB2API_MARKET_BASE_URL`、`SUB2API_MARKET_ALLOW_HTTP` 的网关，再发核心；生产用默认的官方地址，不依赖新网关，发布前也不用改 `.env`（旧核心照旧读 `MARKET_SOURCES`，新核心不读），升级后从 `.env` 删掉 `MARKET_SOURCES`（ovh、clicodeplus 的 compose 已不再引用它）。回退只能恢复升级前的备份。
- **信任**：从市场安装/预审的包不看签名，信任级别取自索引里发布者的 `trust`，**记在版本行上**（`plugin_versions.trust_level`）；本地发布者按名字登记为 `community`，已有的发布者行不被索引改写。同意、授权、节点加载、review、插件列表都按“版本行的级别，没有时发布者行的级别”。发布者在索引里吊销或缺失时 403 `permission_denied`（`details.reason` 为 `revoked` / `publisher_unlisted`）。版本行 `signature_status` 新值 `indexed`；节点加载时这类版本不验签、只查发布者已登记且未被吊销。手动上传与内置插件不变。
- **升级**：插件 id 相同就可以从商店升级，不管当前版本是手动上传、内置还是从商店装的。
- **保留标识**：改为保留发布者 `sub2api`（见下一节）：从市场安装只认官方商店索引列为 `official` 的。
- **弃用**：`GET /market/plugins` 透传插件与版本的 `deprecated`；`latest_version`、`update_available` 不计弃用版本，弃用版本仍可安装。列表新增 `publisher_name`、`publisher_homepage`、`publisher_status`、`repo`、`source_url`、`builtin`，`trust` 改为索引的值。安装总是重新拉索引。
- **商店列表**：`GET /market/plugins` 返回 `{data, host_version, generated_at, fetched_at}`，每项带 `id`、`display_id`、`store_id`、`store_name`、`publisher_github`，版本带 `sha256`。
- **控制台**：插件市场页先选商店再选频道，显示发布者名称与信任级别、吊销/缺失标记（禁止安装）、内置、弃用（原因）、主页/仓库/源码链接，可按发布者筛选；插件页列出频道里的全部版本，标出弃用版本并给出“更新说明”链接；确认页把 `indexed` 当作通过。已装插件的“来源”列：内置、商店（`indexed`）或手动上传。
- **索引登记处与插件版本记录**（CONTRACTS §135）：登记处目录改为 `plugins/<publisher>/<key>/`（`--plugin` 写 `publisher/key`，只写 key 指 `sub2api`），索引里插件先列 `sub2api` 的再按发布者、key 排序；登记处的频道是分支，索引发布到 `index-<branch>`：测试频道 `develop`（`index-develop`，登记 PR 提到这里）和正式频道 `main`（`index-main`，由 `develop` 晋级），晋级 PR 用 `registry check --promotion`。`pack` 在包里写 `source.json`（源码摘要），`registry add-version` 记成版本的 `source_digest`，`registry check` 核对。`next/plugins/released.json` 与 `TestReleasedPluginsBumped` 删除，改由 next CI 的 `sub2api-plugin released-check --strict` 对照 `index-develop`：已登记的版本源码变了就失败，要升版本、发布、向登记处 `develop` 提 `add-version` PR。
- **第一方插件发 Release**：`.github/workflows/plugin-release.yml` 在推送到 develop 时给每个清单版本还没有 Release 的插件发版（tag `plugin-<key>-v<版本>` 由 Release 建在该提交上；也可以在 develop 的提交上手动推这样的 tag，版本须等于清单版本）：构建原生界面与 linux/amd64、arm64 运行时，打包（带 `source.json`，不签名）并发成只含这一个 `.s2plugin` 的 Release，供登记处 `registry add-version` 登记；脚本在 `.github/plugin-release/`。

#### 插件 id = 发布者 + key（分支 `feat/plugin-identity`；迁移 0125 的检查；CONTRACTS §137）

- **插件 id**：第一方发布者 `sub2api` 的插件 id 就是 key，其他发布者的是 `_<发布者>__<key>`；核心以前存插件 key 的地方（插件行、表前缀与数据库身份、数据目录、权限键、任务名、`/plugins/:key`）都存 id，界面显示 `erio/codex` 这样的形式。不同发布者可以各有同名插件。已有插件都是 `sub2api` 的，数据不变。
- **保留发布者**：清单发布者是 `sub2api` 的包只有官方级别才能装（403 `plugin_publisher_reserved`），取代保留键表。本地发布者的名字须是合规的发布者 id（小写字母、数字、单个下划线，至多 25 字节），不能是 `sub2api`，也不能与官方商店索引里的发布者同名（409 `publisher_in_store`）。
- **市场**：按 `(publisher, key)` 找插件，索引里同一对出现两次整份无效；预审与安装的请求体要带 `publisher`。
- **给人看的是 `erio/codex`**：过时契约、资源冲突、退役标识等信息与控制台（卸载、释放标识时要输入的也是它）都用这个形式；安装时平台、网关端点、通知渠道的归属按插件 id 判断，第三方的同名 key 不再被当成官方插件本身。
- **升级前的检查**（并入迁移 0125）：装着非 `sub2api` 发布者的插件、或留着这样的发布者退役的标识时升级失败并列出它们，要在上一个版本先卸载并释放标识，升级后重装。
- **官方发布者不能加密钥**：`POST /publishers/:id/keys` 对官方级别的发布者 409。清单没有 `publisher` 时报 `required`。

## 2026-11-23

### 核心 0.1.312：Gemini 的 v1 与 v1beta、embedContent、模型列表（`7cfc2f3c6`；无迁移，滚动更新；gemini 0.4.1、newapi 0.1.2、sub2api 0.1.2、vertex 0.1.1；网关仍 0.1.139）

- **构建**：照 0.1.311 的做法在 ovh 上从 touwaeriol/sup2api develop `7cfc2f3c6` 构建（`stage/own-0.1.312/`，153 秒，内置包用 `sup2api-plugins-2026` 重签）。清单 sha256 `5b3eb0bd4aaec5e086d83912a7c54d522315ac4ba6e323be72c65e567bd105cc`（`release_id` `core-v0.1.312`，amd64 bundle `54815c91…5c7a`、arm64 `09f318e2…4615`），strategy rolling，schema `395364cf…2436` 不变（最后一个迁移仍是 0124）。内置包只有 gemini 0.4.0→0.4.1、newapi 0.1.1→0.1.2、sub2api 0.1.1→0.1.2 变了，其余与 0.1.311 逐字节相同；vertex 不是内置插件、ovh 没有安装，这次不涉及部署。`next/plugins/released.json` 按本次重写（gemini 0.4.1、newapi 0.1.2、sub2api 0.1.2、vertex 0.1.1）。
- **发布前**：GitHub next CI 通过（run 45155162017；backend-security 是既有失败）；新核心只读运行 `sub2api admin check-prices` 通过。
- **ovh 集群**（北京时间 2026-11-23 18:37–18:39，所有者授权此类无迁移发布自主进行）：18:37:27 import，预检 rolling-v1、无阻断（expected_revision 587），计划 `e128b00cfea00a6e0dbf9d5d1dabc34e` 18:37:49.7→18:39:12.9：ccp 18:37:56 让出、18:38:17 就绪，ovh 18:38:26 让出、等进行中的请求排空到 18:39:06 停止、18:39:11 就绪；ovh 3130 与 api.prophey.ai `/readyz` 全程 200（开发机另以 0.5 秒间隔探测，同样），没有 503，切换期间 61 个请求全部成功。两节点都换上新核心后内置同步把 gemini 升到 0.4.1（18:39:24 两节点新实例启动，18:39:27 rollout 完成，18:39:30 移除 0.4.0 包），newapi 0.1.2、sub2api 0.1.2 按 install-only 装上、仍未启用。没有关 new-api 渠道（392 由管理员关着，未动）。
- **核验**：两节点核心 0.1.312、网关 0.1.139，7 个启用插件 active、ready、restarts 0（gemini 0.4.1）；升级后 `check-prices` 通过。经 api.prophey.ai 用临时密钥（分组 19，唯一的 Gemini API Key 账号 130，已删）：GET `/v1/models` 按请求头给 OpenAI（Bearer）、Gemini（`x-goog-api-key`）、Anthropic（`anthropic-version`）格式，`/v1beta/models`、`/v1beta/models/<模型>`（带不带 `models/` 都行）是 Gemini 格式，都是 14 个模型、`Cache-Control: no-store`；没有 key 401，未知模型 404 `model_not_found`。`gemini-3.8-flash` 的 POST `/v1/models/…:generateContent`、`:streamGenerateContent?alt=sse` 200、`billed`，`:countTokens` 200、`free`，使用记录的 endpoint 是 `/v1/models/:model:…`；同样的三个 `/v1beta` 请求得到上游 404（空应答体，使用记录 endpoint `/v1beta/models/:model:…`、`free`）：这个账号的上游（17:13 新建的自建网关）只有 `/v1`，按 §134 原样透传到同一版本，不是回归。先试的 `gemini-2.5-flash` 上游没有这个模型（6 个 404）。这些 404 让 dynweight 按“错误率过高”把账号 130 在分组 19 的权重调低（gemini-2.5-flash 1→0.81，gemini-3.8-flash 1→0.9）；分组 19 只有这一个账号，不影响选号，没有改回。升级前 15 分钟 658 个请求全部成功，升级后 15 分钟 507 个请求除了上面 9 个测试请求的上游 404 全部成功，没有 5xx；两节点日志无 ERROR（ccp 的 “version already stored with other content” WARN 0.1.311 时就有）。
- 回滚：无迁移，可以用同样方式滚动回 0.1.311（清单 `74b10008…b836`）；newapi 0.1.2 要求核心 ≥0.1.312，但它在 ovh 没有启用。

本次发布包含的改动：

#### Gemini 的 v1 与 v1beta、embedContent、模型列表（gemini 0.4.1、sub2api 0.1.2、newapi 0.1.2、vertex 0.1.1；无迁移，可滚动）

- **v1 与 v1beta 都支持**：网关新增 `/v1/models/{model}:generateContent`、`:streamGenerateContent`、`:countTokens`，与原有 `/v1beta/...` 并列；各自原样透传到上游的同一版本，不互转、不改字段，协议、调度、计费、审核都不分版本，使用记录里的端点是客户端实际调用的那个（用户要求）。别的协议转换到 Gemini 的请求照旧走 v1beta。Vertex AI 账号：v1 走 Vertex v1，v1beta 走 v1beta1（此前一律 v1）。New API 账号也接 v1（它在 `/v1/models/*path` 有 Gemini 中继），两版的 countTokens 仍不接。
- **embedContent / batchEmbedContents**：两个版本都有，原生透传，按应答 `usageMetadata.promptTokenCount` 计输入 token；Gemini API Key、sub2api、New API 账号服务，Vertex 不服务。
- **模型列表**：`GET /v1/models`、`/v1/models/{model}`、`/v1beta/models`、`/v1beta/models/{model}` 由核心直接回答 key 所在分组可用的模型，不转发、不计费；`/v1beta` 是 Gemini 格式，`/v1` 照 new-api 按请求头给 OpenAI、Anthropic 或 Gemini 格式。
- 控制台端点列表的兜底目录同步；e2e 的 Gemini 调用改用 `/v1`，另测一次 `/v1beta`。见 CONTRACTS §134。

### 核心 0.1.311：页面操作统一留在页面里、价格与倍率的代码规范修复、插件先授权再安装（`22f79d3ed`；无迁移，滚动更新；UI SDK 4.3，dynweight 0.7.0、guard 0.3.1；网关仍 0.1.139）

- **构建**：照 0.1.310 的做法在 ovh 上从 touwaeriol/sup2api develop `22f79d3ed` 构建（`stage/own-0.1.311/`，149 秒，内置包用 `sup2api-plugins-2026` 重签）。清单 sha256 `74b10008e95aefd4fdec24457cf2808a5e4402ca89cc3844fd684f4da600b836`（`release_id` `core-v0.1.311`，amd64 bundle `d7670c2e…4fa94`、arm64 `9f0d3afb…95cb`），strategy rolling，schema `395364cf…2436` 不变（最后一个迁移仍是 0124）。内置包只有 dynweight 0.6.0→0.7.0 变了（`hostCompat >=0.1.311`），其余与 0.1.310 逐字节相同；guard 不是内置插件、ovh 没有安装，这次不涉及部署。`next/plugins/released.json` 按本次重写（dynweight 0.7.0、guard 0.3.1）。
- **发布前**：GitHub next CI 通过（backend-security 是既有失败）；新核心只读运行 `sub2api admin check-prices` 通过。
- **ovh 集群**（北京时间 2026-11-23 13:10–13:12，用户原话“等三个讨论串全部都完成之后帮我更新上去”）：import 后预检 rolling-v1、无阻断（expected_revision 585），计划 `b1a26765eca5e88f3f81979ec0ac14a6` 13:10:22.9→13:12:05.9：ccp 13:10:33 让出、13:11:00 就绪，ovh 13:11:06 让出、等进行中的请求排空到 13:11:59 停止、13:12:04 就绪；ovh 3130 与 api.prophey.ai `/readyz` 全程 200，没有 503，切换期间 36 个请求全部成功。两节点都换上新核心后内置插件同步把 dynweight 升到 0.7.0（13:12:23–13:12:25 两节点新实例启动，13:12:33 移除 0.6.0 包）。没有关 new-api 渠道（392 由管理员关着，未动）。
- **ec2pool**（单节点，从 0.1.307 跨过迁移 0124，北京时间 2026-11-23 14:04，用户原话“ec2pool也更新上去”）：在那台机器上从 `a18aea28d`（代码同 `22f79d3ed`）构建（`stage/own-0.1.311/`，159 秒，核心二进制与 ovh 逐字节相同，内置包用 `sup2api-ec2pool-2026` 签名，清单 `011410cf4a346ef760cbb163ea76588fad83b9e72db59b0bd6abe6c92dd012ef`，strategy maintenance，schema `6c3ac553…cf2e` → `395364cf…2436`）。升级前只读检查：CONTRACTS §97.10 第 1–5 条全是 0 行（没有折扣≠1 的用户分组、没有倍数规则、没有会舍入或封顶的值，也没有已有的用户分组倍率），新核心 `check-prices` 通过，0124 在这个库上只改表结构；没有另做数据库备份。预检 primary-first-v1、无阻断（expected_revision 16），计划 `d362b0c8e70b8cf1a2dea1d743a434cc` 14:04:41.9→14:04:50.1，迁移 0124 于 14:04:48.9 应用，入口 `/readyz` 503 约 3 秒（14:04:46.9→14:04:49.9），停机时没有在途请求（真实流量 14:00:13 已停）。核验：核心 0.1.311、网关 0.1.139；`group_model_rates`、`segment_model_rates` 已建，`segments.discount`、`price_rules.multiplier` 已删，两张新表 0 行，`model_prices` 不变（visual 105、expression 9）；5 个启用插件（anthropic、codex 0.2.2、gemini、moderation、openai）active、restarts 0，dynweight 在这里只安装未启用；迁移后 `check-prices` 通过；`chatGPT` 分组 chat、responses 的非流式与流式 11 个请求都 200、`billed`，粘性会话落同一账号并命中缓存（临时密钥已删）；日志无 ERROR。升级前 15 分钟 585 个请求成功率 98.3%（失败都是上游 401、502）；唯一的外部调用方 14:00:13 起自己停了发送（升级 4 分半前，入口 http/https 都 200），升级后 15 分钟只有上面 11 个测试请求，全部成功。
- **核验**：两节点核心 0.1.311、网关 0.1.139，7 个启用插件 active、ready、restarts 0（dynweight 0.7.0）；升级后 `check-prices` 通过；控制台 /prices、/groups、/plugins、/plugins/dynweight 与懒加载资源 200；GET `/groups/:id/model-prices`、`/me/prices`（含 `?group_id=`）等只读接口 200，没有写线上配置。经 api.prophey.ai 的非流式、流式 `/v1/messages`（临时密钥，已删）200、`billed`、`rate_multiplier` 1.0、费用与价格一致。升级前 15 分钟 348 个请求，1 个 499（客户端取消），没有 5xx；升级后 15 分钟 236 个请求全部成功。两节点日志无 ERROR。
- 回滚：无迁移，可以用同样方式滚动回 0.1.310（清单 `ffeb73ad…dd3e`）；dynweight 0.7.0 要求核心 ≥0.1.311，回退核心前先确认 dynweight 的处理。

本次发布包含的改动：

#### 页面操作统一留在页面里（UI SDK 4.3，dynweight 0.7.0、guard 0.3.1）

- 页面的操作按钮不再进顶栏，所有页面都照账号列表的样式放在页面里：页头一行，筛选在左、操作在右；有标签的页面放在标签栏右端；左列表、右详情的页面放在列表卡片底部（如角色页“新建角色”）；已有筛选条的页面放在“重置”“搜索”旁（用量概览的刷新、价格同步的“重新拉取”）。去掉页头里的“返回”按钮，上级页面走面包屑。节点、任务、账号页的自动刷新旁多一个“刷新”按钮（手机上在自动刷新菜单里）。同一行的按钮一样高，手机上页头带图标的主按钮浮在右下角。`HOST_UI_VERSION` 4.3.0：`STabs` 新插槽 `#end`、`SAutoRefresh` 新属性 `button` / `loading`，用到的插件声明 `hostUICompat: "^4.3"`、`hostCompat >=0.1.311`；旧插件不用重新构建，操作自动留在页面里（CONTRACTS §133）。dynweight 0.7.0 的刷新移到标签栏右端；guard 0.3.1 的时间范围进页头筛选位，“管理规则”在手机上不浮动。

#### 价格与倍率的代码规范修复（无迁移，可滚动）

- “模型在账号分组里有没有标价”只由计费按价格快照判断一处：账号分组的模型数、`?model=`、实体查找的 models 改经 `core.PricedModels` 询问计费，不再自己读 `model_prices`、`price_rules`（CONTRACTS §96、§97.9）；全局价的模型 ID 校验复用 `core.ModelErrors`；§73.2 写明没有全局价时 `billing_detail.cost` 等于标价费用。
- 控制台：两个编辑器共用模型倍率接线，用户分组编辑里各账号分组行只请求一次全局价目录；`STable` 拆出选择逻辑（`tableSelect.ts`）降到 500 行以内，`SSelect` 去掉新建行的死分支；功能不变。

#### 插件先授权再安装（核心与控制台；无迁移，可滚动）

- 从市场安装、升级或上传插件时，先看到这个包要的全部权限（升级时与当前版本比较），确认授权后才下载、安装；取消则什么都不留下（用户要求）。此前要先登记一个待授权的版本，再进授权页。
- 控制台：市场选版本后、上传选文件后直接进“安装前确认授权”页（`/plugins/install/market`、`/plugins/install/upload`），顶部步骤条“确认授权 → 安装 → 启用/逐节点升级”，底部“取消安装/取消升级”与“同意并安装/同意并升级”；同意后自动开始启用或升级并跳到发布页，启动失败时回插件详情的横幅手动启用/升级。已登记待授权的版本（如升级失败退回）批准后同样自动启用/升级。删掉上传返回的审查缓存。
- 接口：新增 POST `/plugins/review-upload`、`/plugins/review-from-market`（安装预审，返回与 GET review 同结构的审查信息，不写任何记录）；POST `/plugins/upload`（multipart 字段 `consent`）与 `/plugins/install-from-market`（字段 `consent`）可带上同意的内容和预审返回的 `package_sha256`，登记后立即同意，返回 `{review, consent}`；包与预审的不同时 409 `package_changed`，同意失败时撤销本次登记（审计 `plugin.upload.undo`）。带 `consent` 的安装要二次验证 `plugin.grant`，不带时仍是 `plugin.install`，行为不变。见 CONTRACTS §5.7“先授权再安装”、§80.2。

### 核心 0.1.310：没有全局价、账号还不支持的模型也能设价格和倍率（`5c083499e`；无迁移，滚动更新；UI SDK 4.2；网关仍 0.1.139）

- **构建**：照 0.1.309 的做法在 ovh 上从 touwaeriol/sup2api develop `5c083499e` 构建（`stage/own-0.1.310/`，151 秒，内置包用 `sup2api-plugins-2026` 重签）。清单 sha256 `ffeb73ad00396cbcc17038de6f8dc5f9e3be665a4ec27e9b592509f7183fdd3e`（`release_id` `core-v0.1.310`，amd64 bundle `7bff809f…183e`、arm64 `aafa6fda…1ffa`），strategy rolling，schema `395364cf…2436` 不变（最后一个迁移仍是 0124）。内置插件版本与线上相同，插件包与 0.1.309 逐字节相同；`next/plugins/released.json` 不用改。
- **发布前**：GitHub next CI 通过（backend-security 是既有失败）；新核心只读运行 `sub2api admin check-prices` 通过。
- **ovh 集群**（北京时间 2026-11-23 12:27–12:29，所有者授权此类无迁移发布自主进行）：import 后预检 rolling-v1、无阻断（expected_revision 583），计划 `ba4819f0f7da62586681a36e49e8793c` 12:27:23.4→12:29:20.3：ccp 12:27:36 让出、12:28:00 就绪，ovh 12:28:07 让出、等进行中的请求排空到 12:29:13 停止、12:29:18 就绪；ovh 3130 与 api.prophey.ai `/readyz` 全程 200，没有 503，切换期间 25 个请求全部成功。没有关 new-api 渠道（392 由管理员关着，未动）。
- **核验**：两节点核心 0.1.310、网关 0.1.139，7 个启用插件 active、ready、restarts 0；升级后 `check-prices` 通过；控制台 /prices、/groups 与懒加载资源 200；GET `/groups`、`/groups/:id/segments`、`/groups/:id/model-prices`、`/segments`、`/segments/:id/groups`、`/me/prices`（含 `?group_id=`，每行带 `rate`、`rate_source`）都 200（只读，没有写线上配置）；账号分组“用户分组倍率”页的“设置模型倍率”按钮与“添加模型”提示（账号提供在前）在线上界面确认。经 api.prophey.ai 的非流式、流式 `/v1/messages`（临时密钥，已删）200、`billed`、`rate_multiplier` 1.0、费用与价格一致。升级前 15 分钟 193 个请求全部成功，升级后 15 分钟 177 个请求只有 1 个 499（客户端取消），没有 5xx；新核心日志只有 12:31:17 的 5 条控制台用量统计请求被浏览器取消（`context canceled`）的 ERROR，ccp 没有 ERROR。
- 回滚：无迁移，可以用同样方式滚动回 0.1.309（清单 `11169283…5116`）。

本次发布包含的改动：

- **账号分组的模型价格单独成立**：不再要求先有全局价。标价 = 账号分组价，没有再用全局价；两者都没有的请求照旧拒绝（`price_not_configured`），不按 0 计费（用户定）。只有分组价的计费记录 `price_id` 为空、`inputs.pricing` 只有 `price_source: group`，原价 = 标价（CONTRACTS §97）。
- **模型倍率可设在任意模型上**：`model_prices`、`model_rates`、`segment_model_rates`（POST/PATCH /groups）与 `model_rates`（POST/PATCH /segments）接受任意完整模型 ID（去首尾空白，`core.ModelErrors` 校验，规则同全局价）；没有价格的模型倍率先存着，有价格后生效。
- **列表**：`GET /groups/:id/model-prices` 列出只有分组价或只有用户分组模型倍率的模型（`base` 为 null）；`/me/prices?group_id=`、`/key/prices`、`/pricing/quote`、账号分组 `model_count` / `?model=`、实体查找的 models 都包含只有分组价的模型，只在该分组。
- **界面**：价格页、账号分组“用户分组倍率”、用户分组“账号分组倍率”三处“添加模型”按“账号提供 → 模型价格 → 手动输入”提示，可直接输入模型名；没有任何价格的模型显示“未定价”提示（计入同一编辑器里未保存的价格）；“模型倍率”改成按钮，已有模型倍率的行默认展开；可视化价格里空着的价格不再当 0 存，要填数字（免费写 0）或取消勾选，全局价格编辑同样。已存的缺 `p`/`c` 的配置载入时补 0（与服务器计费一致），打开后照常可存（CONTRACTS §131.2）。
- **UI SDK 4.2**：`SSelect` 加 `creatable`（`create` 事件）、`STable` 加 `defaultExpanded`（CONTRACTS §23.7）。

### 核心 0.1.309：账号分组里给用户分组设模型倍率（`331aace0a`；无迁移，滚动更新；网关仍 0.1.139）

- **构建**：照 0.1.308 的做法在 ovh 上从 touwaeriol/sup2api develop `331aace0a` 构建（`stage/own-0.1.309/`，148 秒，内置包用 `sup2api-plugins-2026` 重签）。清单 sha256 `11169283ccc91916635b78efe1a07e08452eafae8ed0f19a0fd6d00996b45116`（`release_id` `core-v0.1.309`，amd64 bundle `8bc22b57…2910`、arm64 `85c1cfb0…d968`），strategy rolling，schema `395364cf…2436` 不变（最后一个迁移仍是 0124）。内置插件版本与线上相同，插件包与 0.1.308 逐字节相同，只有 `sub2api`、`sub2api-plugin` 两个二进制变了；`next/plugins/released.json` 不用改。
- **发布前**：GitHub next CI（server、plugins、web console、frontend、golangci-lint、sdk/tools/e2e 等）通过，backend-security 是既有失败；新核心只读运行 `sub2api admin check-prices` 通过。
- **ovh 集群**（北京时间 2026-11-23 09:15–09:16，所有者授权此类无迁移发布自主进行）：import 后预检 rolling-v1、无阻断（expected_revision 581），计划 `7422870de57b9f5fef983862370c091f` 09:15:27.9→09:16:19.7：ccp 09:15:38 让出、09:16:04 就绪，ovh 09:16:09 让出、09:16:17 就绪；ovh 3130 与 api.prophey.ai `/readyz` 全程 200，没有 503。没有关 new-api 渠道（392 由管理员关着，未动）。
- **核验**：两节点核心 0.1.309、网关 0.1.139，7 个启用插件 active、ready、restarts 0；升级后 `check-prices` 通过；控制台 /prices、/groups 与懒加载资源 200；GET `/groups`、`/groups/:id/segments`、`/groups/:id/model-prices`、`/segments`、`/segments/:id/groups` 都 200，PATCH `/groups/9` 带指向不存在用户分组的 `segment_model_rates` 回 400（字段 `segment_model_rates.0.segment_id`），什么也没写。经 api.prophey.ai 的非流式、流式 `/v1/messages`（临时密钥，已删）200、`billed`、`rate_multiplier` 1.0、费用与价格一致；升级刚完成时（09:16:40）的第一个非流式测试请求在 120 秒内上游没有应答，客户端超时取消（499），2 分钟后重试正常。两节点日志无 ERROR。升级前 15 分钟没有请求，升级后 15 分钟 3 个都是测试请求（2 个 200、1 个上述 499）。
- 回滚：无迁移，可以用同样方式滚动回 0.1.308（清单 `87bcd859…2ce9`）。

本次发布包含的改动：

#### 账号分组里给用户分组设模型倍率（核心、控制台；无迁移，可滚动）

- 账号分组编辑的“用户分组倍率”页，每个用户分组（含专享用户）那一行下可展开设它在本账号分组的**用户分组模型倍率**，与用户分组编辑里每个账号分组下的模型倍率是同一份设置，只是从账号分组一侧看（用户 2026-11-23 要求）。可添加的模型是本账号分组已保存的定价表里有原价的模型（新建账号分组时是全部启用的全局价），新加的一行默认填这个模型现在实付的倍率；行的“移除”连同模型倍率一起删，未保存的模型倍率随之丢掉。
- 接口：POST/PATCH `/groups` 新增列表 `segment_model_rates`（`{segment_id, model, rate}`，`rate` 必填、`null` 删除），与用户分组的 `model_rates` 同一套校验、文案和写入（`segment` 包的 `rateWrite`），写在 `segment_rates` 之后，提交后价格快照失效；调用者是其中任一用户分组的成员时 409。见 CONTRACTS §97.6。

### 核心 0.1.308：账号分组 / 用户分组定价重做、一次请求保存的编辑器、侧栏“账号/代理”目录（`f0e4d77ca`；迁移 0124，单向，停机维护；网关仍 0.1.139）

- **构建**：照 0.1.307 的做法在 ovh 上从 touwaeriol/sup2api develop `f0e4d77ca` 构建（`stage/own-0.1.308/`，150 秒，内置包用 `sup2api-plugins-2026` 重签）。清单 sha256 `87bcd859abe8b08d86e1d3561ca707260293d931da53652011f4a8bef3bf2ce9`（`release_id` `core-v0.1.308`，amd64 bundle `e2dc522a…b386`、arm64 `b036beed…dc5`），strategy maintenance，schema `6c3ac553…cf2e` → `395364cf4d02c6e4e03473cdf9129893361223e06000cea167522f0cde402436`。10 个内置插件包与 0.1.307 逐字节相同，只有 `sub2api`、`sub2api-plugin` 两个二进制变了；`next/plugins/released.json` 不用改。
- **发布前**：后端全量 `go test -race`（带 PostgreSQL）、前端 vitest（302 个文件、2738 个用例）、vue-tsc、eslint 通过，GitHub next CI 通过（第一次 server 任务偶发失败，重跑通过）。对线上库只读跑 CONTRACTS §97.10 第 1–5 条：折扣不等于 1 的用户分组 0 个、倍数规则 0 条、会舍入或封顶的值 0 行，0124 在线上只改表结构不改数据（已有用户分组倍率 2 行：默认用户分组在分组 9、10 都是 0.6；`price_rules` 为空）；新核心只读 `check-prices` 通过。
- **ovh 集群**（北京时间 2026-11-23 03:46–03:47，用户原话“更新到我们的线上服务。ssh ovh”）：import 后预检 primary-first-v1、无阻断（expected_revision 579），计划 `a80699659ebad05cec84b16d99935af5` 03:46:16.9→03:47:08.2，迁移 0124 于 03:46:37.76 应用；ovh 3130 与 api.prophey.ai `/readyz` 503 约 8 秒（03:46:33.6→03:46:41.6），没有连接错误。核验：两节点核心 0.1.308、网关 0.1.139，7 个启用插件 active、ready、restarts 0；`group_model_rates`、`segment_model_rates` 都是 0 行，用户分组倍率仍 2 行，`segments.discount`、`price_rules.multiplier` 已删；迁移后 `check-prices` 通过，`model_prices` 不变（expression 25、visual 183）；经 api.prophey.ai 的非流式、流式 `/v1/messages` 各一个（临时密钥，已删）200、`billed`、费用与价格一致；两节点日志无 ERROR。升级前后 15 分钟都没有真实流量（线上最后一个正常请求在 11-22 19:59），实际负载下的表现待有流量后再看。没有关 new-api 渠道（392 由管理员关着，未动），没有另做数据库备份。ec2pool 未升级。

#### 升级须知

- **迁移 0124 单向，不能滚动**：用户分组的全场折扣和账号分组“按倍数”的规则换算成倍率后删除（`segments.discount`、`price_rules.multiplier` 删列）；旧核心读不了这两列、无法计费，按停机维护一次升级全部节点。回退要连同数据库回到升级前的备份。
- 发布前对线上库跑 CONTRACTS §97.10 的只读检查（折扣不等于 1 的用户分组、倍数规则、规则所在账号分组里已有用户分组倍率的行、升级后应得的 `group_model_rates` / `segment_model_rates` 行数、会舍入或封顶的值），结果报给所有者确认后再升级；升级后按同一节核对行数。
- 控制台与核心同版发布，旧控制台调用的 PUT 子接口已删除，升级后刷新页面即可；直接调接口的脚本按新形状发。
- 发布与回退步骤写在当时的单向发布手册里；ovh 集群（0.1.308）与 ec2pool（0.1.311）都升级完后已删除（`git show a18aea28d:next/deploy/rollback/0.1.308-model-rates-release.md`）。
- 0124 之前冻结了“按倍数”规则的待结算记录仍按冻结的倍数结算（`PriceRule.Scale` 兼容代码）；所有环境上 CONTRACTS §97.4 的只读查询都为 0 之后的版本删掉它。

#### 账号分组 / 用户分组定价：实付 = 标价 × 一个倍率（核心、控制台；迁移 0124，单向）

- 改名：“分组”改称**账号分组**（代码 group），“用户组”改称**用户分组**（代码 segment）；中英文界面、菜单、权限模块与权限名（“查看 / 管理账号分组”“查看 / 管理用户分组”，key 不变）同步。
- 标价：账号分组的模型价格（只剩独立价格：可视化或表达式）→ 全局价。倍率**只取一个、不相乘**，最具体的一层生效：用户分组 × 账号分组 × 模型 → 用户分组 × 账号分组 → 账号分组 × 模型 → 账号分组基本倍率（新表 `segment_model_rates`、`group_model_rates`；规则只在 `core.RateLevels.Rate` 一处）。倍率来源值是 `segment_model`、`segment`、`group_model`、`group`；`usage_logs.rate_multiplier` 存生效的那个倍率，`billing_detail.inputs.pricing` 照旧冻结，0124 之前的待结算记录仍按冻结的倍数和倍率结算。见 CONTRACTS §97。
- **迁移 0124 的换算**：折扣不等于 1 的用户分组，在每个没有用户分组倍率的账号分组得到 `基本倍率 × 折扣`；每条按倍数的规则（N）变成账号分组的模型倍率 `N × 基本倍率`，以及该账号分组里每个有用户分组倍率 R 的用户分组的模型倍率 `N × R`；然后删掉折扣和这些规则（`price_rules.kind` 因已应用的 0121 引用而保留，恒为 `custom`）。升级瞬间每个人付的钱不变（只差 4 位小数的舍入）；之后改基本倍率，换算出的倍率不再跟着变，新建的账号分组上也没有折扣了。
- 接口：`POST/PATCH /groups` 带 `model_prices`、`model_rates`、`segment_rates`，`POST/PATCH /segments` 带 `name`、`description`、`group_rates`、`model_rates`；整个请求一次校验（字段错误形如 `model_prices.2.rule`、`group_rates.0.rate`），在一个事务里写完（核心 `core.GroupWritePart`）。删除 PUT `/groups/:id/model-prices`、PUT `/segments/:id/groups`、PUT `/groups/:id/segments`。用户分组去掉 `discount`；`GET /groups/:id/model-prices` 每行是 `{model, offered, base, price, rate}`；`GET /segments/:id/groups`、`GET /groups/:id/segments` 每行带 `model_rates`；`POST /pricing/quote` 返回 `rate_levels`（四层各自的值）和 `price_levels`，去掉 `rate_override`；`PriceDef` 去掉 `multiplier`；`GET /groups` 的 `price_rule_count` 也算模型倍率；`GET /key/prices` 把模型倍率与密钥倍率的比值折进价格（响应形状不变；比值除不尽时写成表达式 `(原表达式) * 模型倍率 / 密钥倍率`，不舍入）。
- 写入的细节（CONTRACTS §97.6）：模型价格 `CustomPrice` 没有 `kind`（请求不读、响应不出，`{mode, config, expression}`）；三个方向的倍率列表项里 `rate` 都必填（省略报 `required`，`null` 才是删除或跟随），倍率写成 JSON 数字只是该项的字段错误，不让整个列表失败；同一项的多个问题（模型没有全局价、价格或倍率不合法）一起报；用户分组的模型倍率也要求模型有启用的全局价（字段 `model_rates.<i>.model`）；`segment_rates`、`group_rates` 的项可带 `remove: true`，删除该用户分组在该账号分组的授权、倍率和全部模型倍率（控制台“移除”行发它）；`GET /groups/:id/segments` 也列出只设了用户分组模型倍率的个人专属；`POST/PATCH /segments` 严格解析请求体（未知字段如旧的 `discount` 回 400）；`POST/PATCH /groups` 的并发冲突（死锁、引用的用户分组被同时删除）回 409 而不是 500，`PATCH /groups/:id` 的账号分组不存在时先回 404；错误文案里的“分组”“用户组”改成“账号分组”“用户分组”。
- `GET /me/prices?group_id=` 每行加 `rate`、`rate_source`：调用者调这个模型实际付的倍率（四层取一）和来源，与实际扣费一致；顶层 `rate_multiplier` 仍是不含模型的倍率。控制台“我的模型”页按每一行的倍率算实付，新增“你的倍率”一列（倍率和来源）。
- 控制台：账号分组编辑器的“用户分组倍率”标签只给有 `segment:read` 的调用者显示；行的“移除”显示“将移除 / 撤销”，提示一并删除的模型倍率数；`@sub2api/ui` 4.1 的 `useTabbedFormPart(part, active?)` 可随条件登记（用户定价抽屉里转成专享后原地可保存），没被任何标签认领的字段错误拼成一条错误提示而不再丢掉，侧边导航在手机上横排时 `aria-orientation` 为 `horizontal` 并让当前标签居中（CONTRACTS §23.6）。
- 网关一次调用从同一份价格快照取标价和模型的倍率（`core.Pricer.Resolve(ctx, q, segmentID, levels)`），快照在两次读取之间刷新时不会出现新标价配旧倍率；取价失败时使用记录不留半个结果。
- 控制台：账号分组编辑为 基本信息 | 模型名单 | 价格 | 用户分组倍率 | 高级，“价格”页是基本倍率和模型表（原价、模型价格、模型倍率、实付）；用户分组编辑为 基本信息 | 账号分组倍率（每个账号分组下可展开设模型倍率），去掉成员页和折扣，成员在用户页里管理（成员数链接到 `/users?segment=`）；专享用户只有倍率页。新建时各标签都能先填，点“新建”一次提交；有错的标签标红点并打开，有未保存改动的标签标黄点。只能查看账号分组的调用者打开的只读价格窗口只显示价格表（CONTRACTS §92.5）。

#### 一次请求保存的标签表单：`@sub2api/ui` 4.1（界面包、控制台；只增不改）

- 新增 `STabbedForm`、`useTabbedForm`、`useTabbedFormPart`（类型 `FormTab`、`TabbedForm`、`TabbedFormPart`），`HOST_UI_VERSION` 4.1.0，用到的插件声明 `hostUICompat: "^4.1"`（CONTRACTS §23.6）。顶部或侧边两种布局，侧边布局有标签图标、`before-nav` 插槽；部分可以异步检查、用 `invalid` 随改随消地标红。
- 账号分组、用户分组的编辑器用顶部布局；账号编辑器改用侧边布局：左侧导航、各页内容、保存接口、校验和出错跳页不变，手机上导航仍是横向滚动条。

#### 侧栏“账号/代理”目录（核心 + 控制台；无迁移）

- 管理员侧栏把账号、账号分组、代理合成一个可展开的二级菜单“账号/代理”，当前页在其中时自动展开；账号分组从系统设置视图移出，系统设置视图的“分组与定价”组改名“定价”，只剩模型价格。只有 `group:read` 的调用者不再看到“系统设置”，改在“账号/代理”里看到账号分组。动态权重等声明 `section:"gateway"` 的插件菜单也在这个目录里。地址都不变（CONTRACTS §132）。

## 2026-11-22

### 核心 0.1.307：计费方式只留可视化与表达式、阶梯条件、模型价格只属于分组（`483346b48`；迁移 0122、0123，单向；网关仍 0.1.139）

- **构建**：照 0.1.306 的做法在 ovh 上从 touwaeriol/sup2api develop `483346b48` 构建（`stage/own-0.1.307/`，内置包用 `sup2api-plugins-2026` 重签）。清单 sha256 `1f0943da2a4d90f6a55ce913b670979982588b23596f46dcceeefcbce7c782a0`（`release_id` `core-v0.1.307`，amd64 bundle `f6244058…`、arm64 `7ea19c55…`），strategy maintenance，schema `0b8698cf…748d` → `6c3ac553…cf2e`。内置插件版本与线上相同（anthropic 0.4.0、codex 0.2.2、dynweight 0.6.0、gemini 0.4.0、mailer 0.1.5、moderation 0.13.0、newapi 0.1.1、openai 0.5.0、sub2api 0.1.1、typesafe 0.1.1），插件包与 0.1.306 逐字节相同，只有 `sub2api`、`sub2api-plugin` 两个二进制变了；`next/plugins/released.json` 不用改。
- **发布前**：代码按“代码块 ≤30 行、文件 ≤500 行”做了规范修复并经两轮审查；后端全量 `go test -race`（带 PostgreSQL，64 个包）与前端 vue-tsc、eslint、vitest（2729 个用例）通过。对线上库只读：新核心 `sub2api admin check-prices` 通过；升级后会开始生效的自定义价（§131.4）0 行；0123 将删除的用户组专属价（§97.10）0 行；`price_rules` 本来就是空的。
- **ovh 集群**（北京时间 2026-11-22 19:39–19:40，用户原话“更新ovh”）：import 后预检 primary-first-v1、无阻断（expected_revision 577），计划 `cf82f8992186332f6459f080788867cf` 19:39:21→19:40:12，迁移 0122、0123 于 19:39:43 应用；ovh 3130 与 api.prophey.ai `/readyz` 503 约 9 秒（19:39:39→19:39:48），没有连接错误。核验：两节点核心 0.1.307、网关 0.1.139，7 个启用插件 active、ready、restarts 0；`price_rules.segment_id` 已删；迁移后 `check-prices` 通过（含每条可视化价格能否生成所存表达式）；`model_prices` 由 expression 25、per_token 183 变为 expression 25、visual 183；经 api.prophey.ai 的非流式、流式 `/v1/messages` 各一个（临时密钥，已删）200、`billed`、费用与价格一致；发布后 15 分钟 61 个请求，7 个 529 都是分组 9 的 `claude-haiku-4-5-20251001` 没有可用账号（发布前全天如此，与发布无关）；新核心日志无 ERROR（旧核心关停时 ccp 有 1 条 `context canceled` ERROR）。没有关 new-api 渠道（392 由管理员关着，未动），没有另做数据库备份。
- **ec2pool**（单节点，北京时间 2026-11-22 20:21，用户原话“ec2pool更新也”）：在那台机器上从 `483346b48` 构建（159 秒，核心二进制与 ovh 逐字节相同，内置包用 `sup2api-ec2pool-2026` 签名，清单 `4bf06a6b09bb10fcddb874c9cec8e3e081b4cc109c37fe0f51e154e8f315ba62`）；升级前只读检查同样全部通过（`check-prices` 通过，§131.4、§97.10 都是 0 行，`price_rules` 为空）。预检 primary-first-v1、无阻断，计划 `e76fb0afa2c978ca58a0a44b4d192973` 20:21:19.6→20:21:26.6，迁移于 20:21:25.6 应用，入口 503 约 4 秒；切换那 20 秒里有 8 个 499、1 个流式请求被切断。核验：核心 0.1.307、网关 0.1.139，`segment_id` 已删，5 个启用插件正常（codex 0.2.2），迁移后 `check-prices` 通过，`model_prices` 变为 visual 105、expression 9（总数不变）；`chatGPT` 分组 chat、responses 的非流式与流式都 200、`billed`，粘性会话落同一账号并命中缓存；升级后 15 分钟 791 个请求成功率 98.0%（升级前 15 分钟 736 个、90.1%），5xx 只有上游 502；日志无 ERROR。
- 回滚：两个迁移单向，0123 删了 `segment_id` 列，回退要连同数据库回到升级前（依靠库的自动备份）。两个环境都升级完后，单向发布手册已删除（`git show 3e61df8e8:next/deploy/rollback/0.1.307-billing-release.md`）。

本次发布包含的改动：

#### 模型价格只属于分组，用户组只设倍率（核心；迁移 0123，单向，不能滚动）

- 用户组（含个人专属）只能定制倍率：全场折扣、各分组的授权和专属倍率。分组可以定制倍率，也可以给模型定价（按倍数，或可视化 / 表达式的自定义价）。实付 = 模型价格（分组内定价 → 全局价）× 倍率（专属倍率 → 分组默认倍率 × 全场折扣 → 分组默认倍率）。见 CONTRACTS §97.10。
- **迁移 0123 删除全部用户组专属价**（`price_rules` 里 `segment_id` 非空的行），删掉 `segment_id` 列，规则按（分组, 模型）唯一。个人专属复制设置不再复制规则。命中过专属价的历史使用记录照常显示、重试和对账（价格已随记录冻结）。
- 接口：定价表、试算、`/me/prices`、`/key/prices` 里不再有用户组这一层（`segment_rule`、`segment_rule_count`、`price_levels.segment`、`?segment_id=`、来源 `segment`）；用户组和分组设置不再带 `price_rule_count`，`GET /groups` 不再带 `segment_rule_count`；用户组的 `rate_override_count` 换成 `rate_overrides`（`[{id, name, rate}]`，各分组的专属倍率）。`PUT /groups/:id/model-prices` 带 `?segment_id=` 或项里有未知字段（如旧控制台的 `segment_id`）回 400，不会被当成分组内定价写入。
- 分组定价可以先给分组还不提供的模型定价（模型要有启用的全局价）：定价表列出分组提供的模型和有规则的模型，每行带 `offered`；`GET /groups` 的规则条数不再只算提供的模型。新增 `GET /pricing/catalog`（`group:read`），给定价页列全部启用的全局价。`GET /segments?kind=all` 一次列出命名用户组和个人专属。
- 定价表、`/me/prices?group_id=`、`/key/prices` 改读本节点计费用的价格快照，与实际扣费同源；价格试算对停用的分组显示“不可用”（`access_source: disabled`）；价格快照的并发载入合并成一次读库；网关鉴权读出的倍率直接是数值，不再有解析失败时按 ×1 计费的路径。
- 发布前对线上库只读跑 §97.10 的查询，列出将被删除的专属价报给所有者。迁移后旧二进制读不了 `price_rules`，按停机维护一次升级全部节点；回退要连同数据库回到升级前的备份。发布步骤（含 0122 的检查）写在当时的单向发布手册里（已删除，见上方发布记录）。
- 控制台：分组编辑把分组倍率和模型价格放进“价格”页，模型价格按“原价 / 原价 × N / 自定义价格”设，可从全部原价里添加模型；用户组列表同时列出命名用户组和专享用户（原“个人专属”，界面改称“专享”，与用户组仍二选一），用户组只设折扣、可用的私有分组和各分组倍率；分组编辑的“用户组”页只列开通了或单独设了倍率的用户组和专享用户，用“添加用户组”“添加用户”加入、“移除”清掉；新建分组、用户组时各页都能先填，点“新建”按顺序保存。界面用词统一为原价、分组价、模型价格、分组倍率、倍率 / 实付倍率、折扣、可用。

#### 按 token 的阶梯条件照 new-api（核心；迁移 0122，单向）

- 计费方式只剩**可视化**和**表达式**两种（所有者 2026-11-22 定）：原“按 token”改名可视化（`mode: visual`），原“按次”删掉，按次价就是可视化里一个按次计的档位（可以照样带加价规则）。写旧方式名 `per_token`、`per_request` 或旧形状的配置直接报错，不做兼容。见 CONTRACTS §131。
- 档位不再只按输入长度上限（`max_len`）分：每档一个条件（`when`），可比较输入长度 `len`、输入 token `p`、输出 token `c` 和小时、分钟、星期、月、日（各带时区，缺省 UTC），比较符 `<`、`<=`、`>`、`>=`、`==`、`!=`，可以用“且 / 或 / 非”嵌套（每档最多 5 层、20 个比较，最多 20 档）。按配置里的顺序第一个条件成立的档位生效，最后一档兜底、不带条件。生成的表达式写成 `c1 ? 档1 : (c2 ? 档2 : 档3)`，原来按长度分档的价格迁移后表达式逐字节不变。
- 迁移 0122 只改配置：按 token 的价格改成可视化，档位按原来的上限从小到大排、上限换成 `len <= 上限` 的条件；按次价改成单个按次档、保留原规则；分组的自定义价同样改（用户组的随后由 0123 删除），`price_rules.mode` 只允许 `visual`、`expression`。表达式和哈希都不变（测试逐行核对）；重跑什么也不写。
- 分组的自定义基础价格不再受全局价限制（所有者 2026-11-22 定“自定义基础价格、自定义倍率是两个概念”）：和全局价一样写，可视化任意档位、条件、加价规则，或直接写表达式，校验与全局价相同；全局价之后怎么改，自定义价都照样生效，原来的“规则未生效”（`inactive`）删掉。命中自定义价的请求按自定义价判断是否按次收费、是否只走视频端点；结算时算原价要用的全局价入参也一起捕获；原价只用于展示，全局价算不出时原价记成标价费用、照常扣费，不再让整条记录进 `failed`。控制台的分组自定义价用与模型价格页相同的编辑器（可视化或表达式）。见 CONTRACTS §97、§131.4。0.1.306 上原来失效的自定义价升级后会开始生效：发布前用 §131.4 的只读查询列出，有结果先报给所有者决定去留。原价算不出而记成标价费用的记录带 `billing_detail.base_fallback`；带替换项或附加项的记录，只要任一分项的原价回退，顶层也标 `base_fallback`，分项明细里各自也带这个标记。
- 没有用量也要收费的“按次价”现在指“可视化、表达式不读任何 token 数”的价格（`PerRequest`）：原按次价都是；原按 token 里只有一个按次档的价格现在也算，上游完成了但没报用量时照样收这一次的钱。插件清单的 `billingTypes` 词表不变，可视化价格按是否读 token 数对照 `per_request` 或 `per_token`。
- LiteLLM、models.dev 同步来的 200K 两档写成 `standard`（`len <= 200000`）+ `long_context`；从还没升级的上游 sup2api 导入时，它的按 token、按次价格和 `max_len` 分档在导入时转成新形状。发布前对线上库只读跑 `sub2api admin check-prices`：未跑 0122 的库按迁移的转换检查配置能否生成所存表达式。
- 回退要连同数据库回到升级前的备份。e2e 的价格夹具（`RunPriceConfig`）和 AC08 已改成可视化。

### 核心 0.1.306 + codex 0.2.2：计费方式统一、价格编辑页、用量不参与调度、插件 logo（`cc6e51699`；迁移 0121，单向；网关仍 0.1.139）

- **构建**：没有打 tag、没有走 GitHub Actions，照 0.1.305 的做法在 ovh 上从 touwaeriol/sup2api develop `cc6e51699` 构建（`build-ui.sh`、`build-go.sh`、`package-core.sh`，内置包用 `sup2api-plugins-2026` 重签，`stage/own-0.1.306/`，148 秒）。清单 sha256 `e3015a17c130872773b2587ae4c1b55b30c87fe0f4308a79f1bd133348b356a7`（`release_id` `core-v0.1.306`，amd64 bundle `8bddcc9d…1977`、arm64 `a2fd5fd5…9d1f`），strategy maintenance，schema `6c0c081d…ae59` → `0b8698cf…748d`。内置包：codex 0.2.1→0.2.2，newapi、sub2api、typesafe 0.1.0→0.1.1；anthropic 0.4.0、dynweight 0.6.0、gemini 0.4.0、mailer 0.1.5、moderation 0.13.0、openai 0.5.0 版本不变，但二进制随 SDK 删掉 `AdditionalUsageRule.RequiredBy` 而不同，核心保留库里原来那份（每个一条 `version already stored with other content, keeping the stored one` WARN），这六个插件仍跑线上的包，行为不受影响。`next/plugins/released.json` 已按本次改写。
- **发布前**：后端全量 `go test -race`（带 PostgreSQL）与前端 eslint、vue-tsc、vitest（2637 个用例）通过；新核心对线上库只读运行 `sub2api admin check-prices` 全部通过；线上没有含 `|||` 的表达式，没有要删的自定义价，`pending`、`reserved` 为 0。
- **ovh 集群**（北京时间 2026-11-22 03:01–03:02，用户原话“同意发布 0.1.306 到 ovh 集群”）：03:01:14 import，预检 primary-first-v1、无阻断（expected_revision 575），计划 `7c8596e80938c138dcd22444f0f5ee7a` 03:01:34→03:02:28，迁移 0121 于 03:01:55 应用；ovh 3130 与 api.prophey.ai `/readyz` 503 约 9 秒（03:01:51→03:02:00）。核验：两节点核心 0.1.306、网关 0.1.139，7 个启用插件 active、ready、restarts 0，codex 内置同步到 0.2.2；迁移后 `check-prices` 通过（含配置能否生成所存表达式）；`model_prices` expression 32→25、per_token 176→183（7 条可视化分档价格转成按 token）；经 api.prophey.ai 的非流式、流式 `/v1/messages` 各一个（临时密钥，已删）200、`billed`、费用与价格一致；发布后 15 分钟 12 个请求，唯一的 5xx 是没有账号服务的模型返回的 529；两节点日志无 ERROR。没有关 new-api 渠道（392 由管理员关着，未动），没有另做数据库备份。
- **ec2pool**（单节点，北京时间 2026-11-22 03:23，用户原话“帮我更新ec2pool”）：在那台机器上从 `cc6e51699` 构建（159 秒，核心二进制与 ovh 逐字节相同，内置包用 `sup2api-ec2pool-2026` 签名，清单 `50edeb94387bf39f38293bc9c05df6b61ff52b8803229da78987cf570fa6052f`），升级前只读 `check-prices` 通过；预检 primary-first-v1，计划 `5291cde85c8a4ead8856cc511faadd24` 03:23:30.8→03:23:37.4，入口 503 约 4 秒；停机那一刻 6 个进行中的流式请求（responses 转 chat）被切断，记为 200 + `upstream ended without response.completed`，另有 1 个 499。核验：0121 已应用，codex 0.2.2，5 个启用插件正常，迁移后 `check-prices` 通过；`chatGPT` 分组 chat、responses 的非流式与流式都 200、`billed`，同一 `prompt_cache_key` 的请求落同一账号并命中缓存；升级后 15 分钟 383 个请求成功率 99.5%（升级前 15 分钟 248 个、100%），5xx 只有 1 个上游 502；日志无 ERROR。
- 回滚：迁移 0121 单向，回退要连同数据库回到升级前（依靠库的自动备份）。
- 遗留：线上 3 条 10 月 8 日的 `failed` 使用记录（helper 用量不完整，重试已满 10 次）不会被重试，升级没有动它们。

本次发布包含的改动：

#### 扣费金额进一到 8 位小数（核心；无迁移，可滚动）

- 每次请求的扣费金额（表达式结果 × 分组倍率）原来四舍五入到 8 位，现在进一到 8 位，只会多扣不会少扣；先四舍五入到 12 位去掉浮点误差，免得整数价被多加 0.00000001（`billing.FinalCost`，CONTRACTS §97 原则段）。

#### 计费方式只留按次、按 token、表达式（核心；迁移 0121，单向；不改插件契约）

- 价格的计费方式只剩三种：按次、按 token、表达式。按 token 改成分档编辑：每档按 token（可单独填缓存写 1 小时、图片输入输出的价）或按次计，加价规则可以有多个条件同时满足才生效，条件可读请求参数、请求头、插件报的用量字段和时段。表达式模式只写源码，不再有可视化分档和视频计费模板。见 CONTRACTS §131。
- 加价规则直接写成乘法：`(基础) * (条件 ? 倍数 : 1)`，原来的 `|||` 分隔符删掉。表达式里任何“读了请求信息、命中时是一个数字、否则为 1”的三元式都算一条规则，试算和使用记录照旧显示每条规则是否命中。
- 迁移 0121 把已有价格转成新形状：原按 token 的五个单价变成单档；能用界面表达的可视化表达式价格变成按 token；其余表达式价格保留表达式。配置不合法（缺值、缺倍数、档名不合法、没有“其余”档、小时或时区不对等）的可视化价格也保留表达式，照旧计费。没有加价规则的价格表达式和哈希不变；含 `|||` 的表达式改写成乘法、换哈希，价格历史和还会重新定价的使用记录（未结算、预扣中，以及按预估价扣费、还能“重新核对”的）一起改，其他已结算的记录不动；使用记录按主键查，不扫整张表。写成字符串的价格（`"0.15"`）改成数字。全局价是表达式的模型上原有的自定义价规则（本来就不生效）被删除，免得全局价转成按 token 后它们突然生效。
- 分组 / 用户组的自定义价只能设在按次、或只有一档、没有规则的按 token 全局价上，按 token 的自定义价本身也只能是一档、带输入和输出价；全局价改成分档或加了规则后，原来的自定义价失效（按全局价往下一层找），与改了计费方式相同。
- 按 token 的配置里写错或旧的字段（如 `prices`、`flat`）现在直接报错，不再静默按 0 价保存。
- LiteLLM、models.dev 同步来的价格一律是按 token（有 200K 档的是两档）；从上游 sup2api 按倍率导入表达式价格时写成 `(原表达式) * 倍率`，写成字符串的价格也按倍率缩放（`GET /key/prices` 同样）。上游还是旧版本时，它的五个单价、可视化配置和 `|||` 规则在导入时转成新形状。
- **发布前**对线上库运行 `sub2api admin check-prices`：它用新引擎编译库里所有价格表达式（`|||` 按迁移的写法改写后），列出编译不过的（例如表达式里写了 `$env`，或读请求信息的三元式命中时是负数）；有输出就先改价格再升级；升级后再跑一次，它还会列出配置生成不出所存表达式的按次、按 token 价格（CONTRACTS §131.8）。
- 价格编辑页照 new-api 的模型定价页重排：左侧模型列表（搜索、按方式筛选，切换模型时保留筛选和页码），右侧分方式编辑（按次排第一，按次也能加倍数规则），档位卡、请求规则组、Token 估算器和请求模拟、底部检查栏；表达式模式有行号、着色，错误标出行和列（位置按输入的原文计），报错是中文，说明放在抽屉里。离开或切换模型前有未保存的改动会先询问；只读时也能展开档位卡查看、能返回列表。列表和摘要里的金额显示到 8 位有效数字，小额不再显示成 $0，摘要带“共 N 档 · M 条加价规则”。
- 回退要连同数据库回到升级前的备份。e2e 的价格夹具（`RunPriceConfig`）和 AC08 已改成新形状与乘积写法。

#### 用量不参与调度，算不了按请求的模型计费（核心；无迁移，不改插件契约，可滚动更新）

- 以前请求带了要单独计量的字段（`/v1/messages` 的 `fallbacks`、`compaction`、`context_management`，以及引用的模型），调度只把它交给能分项计量的账号，发送前账号参数覆盖加了这类字段也要换号；转换过去的账号（例如 Codex 账号接 `/v1/messages`）因此接不了这类请求。现在发出前不再检查，能服务这个模型（和它引用的模型）、这个协议的账号都能接，请求原样发出（转换过去的请求不带这些字段）。
- 应答回来后，附加用量和 fallback 各次尝试照旧分项计价；某一项报的模型没有准入的价格（应答报了没准入的模型等），这一项照它的用量按请求的模型的价格计费，记在计费明细的 `inputs.requested_model_segments`；只有分项的读数本身不能用时才丢弃分项、按顶层用量和请求的模型计费，原因记在 `inputs.segments_dropped`，并记一条警告日志。都照常结算。不再有“计费错误、整条不结算”的记录。之前因计费错误还没结算、仍在重试次数内的记录，下次重试时会按这个规则结算。
- 调度也因此快了：原来这项检查对每个候选账号都扫一遍请求体，1 MB 的请求体在 500 个账号上约 0.84 秒，现在没有这一步。见 CONTRACTS §120.4。

#### 插件列表显示厂商 logo（核心；newapi 0.1.1、sub2api 0.1.1、typesafe 0.1.1；无迁移，不改插件契约）

- 插件列表以前一律画首字母色块：`GET /plugins` 没有返回清单里的图标，列表拿不到。现在列表和详情接口带 `icon`、`asset_base`，列表按清单的图标画 logo（Anthropic、OpenAI、Gemini 等插件本来就带图标文件）。
- 已安装但没有启用的插件也显示 logo：`/plugin-ui` 对这类插件只提供清单顶层 `icon` 指向的那一个文件，界面和其他包内文件仍要等启用后才提供（CONTRACTS §5.8）。每个节点对每个插件只在内存里留一份图标（读到别的版本的图标时替换），同一插件的图标读取一次一个，是否允许提供仍每次查库。
- New API、Sub2API、TypeSafe 三个插件加上各自的 logo（取自 @lobehub/icons-static-svg 1.104.0，MIT，许可文本随包），各升一个补丁版本。动态权重、邮件、提示词审核等没有对应厂商的插件仍是首字母色块。

#### codex 0.2.2：授权处的个人使用提示（只改插件界面；无迁移，不改契约，可滚动更新）

- 新建 ChatGPT（Codex）账号和重新授权时，授权步骤上方多一条提示：这里接入的是你自己的 ChatGPT 订阅，仅限本人使用，不得共享、对外分发或包装成 API 转售，否则账号可能被 OpenAI 限制或封停。提示下方有“OpenAI 使用条款”和“OpenAI 账号共享政策”两个官方页面的链接。只提示，不需要勾选，授权步骤不变。说明见 [PLUGIN-CODEX.md](next/docs/PLUGIN-CODEX.md) 第 23 节。

## 2026-11-21

### 核心 0.1.305 + codex 0.2.1：codex 迁移一致性审核后的修复（`70424716f`；无迁移，不改契约，滚动更新；网关仍 0.1.139）

- **构建**：没有打 tag、没有走 GitHub Actions。在 ovh 上从 touwaeriol/sup2api develop `c2cc87ceb`（代码即 `70424716f`，加本节说明）按 `next-release.yml` 的做法构建：`build-ui.sh`、`build-go.sh`（amd64 全部插件，打包时连临时 PostgreSQL 做模型检查；arm64 只出两个二进制）、`package-core.sh` 用 ovh 上的插件密钥 `sup2api-plugins-2026` 重签内置包（`stage/own-0.1.305/`，149 秒）。清单 sha256 `54bbc659bc0bec472cdfdfc4b1afba3f5ffd8e574503d963e08ad15187b28765`（`release_id` `core-v0.1.305`，amd64 bundle `76e8b790…2d77`、arm64 `b6603ebc…81d7`），strategy rolling，schema 仍是 `6c0c081d…ae59`。与线上的上游 0.1.304 包逐文件比对：9 个没有改动的内置包（anthropic 0.4.0、dynweight 0.6.0、gemini 0.4.0、mailer 0.1.5、moderation 0.13.0、newapi、openai 0.5.0、sub2api、typesafe）和 `trust.pub` 逐字节相同，核心与插件 CLI 两个二进制不同（代码和版本号变了），codex 0.2.0 换成 0.2.1（包里的界面是这次构建的）。从同一提交重建的网关 0.1.139 二进制与线上相同（`c02f39bf…9870`），网关没有换。`next/plugins/released.json` 的 codex 改为 0.2.1。
- **发布前**：该代码提交的 next CI（run 44808330592）全过；e2e AC30–AC43 共 14 个用例在开发机的 e2e 栈上全过（AC34 Responses WebSocket、AC38 代理票据、AC40–AC43 在升级前跑完）。
- **ovh 集群**（北京时间 2026-11-21 04:21–04:22）：清单与 bundle 放进 `publish/sup2api/`，04:21:27 import，预检 rolling-v1、无阻断（expected_revision 573），计划 `6994b874dfa8c8a6ca4175b26dc1effd` 04:21:38→04:22:28（先 sup2api-ccp 后 sup2api-1），ovh 3130 与 api.prophey.ai `/readyz` 全程 200。内置同步 04:22:44 把 codex 升到 0.2.1。核验：两节点核心 0.1.305、网关 0.1.139，7 个启用的插件 active、ready、restarts 0；经 api.prophey.ai 的非流式、流式 `/v1/messages` 各一个（临时密钥，已删）都是 200、`billed`；04:15–04:40 只有这两个请求，5xx 0；两节点日志无 ERROR（WARN 只有计划让出时的 `offload started`、`local core unreachable; recovering from the persisted route` 和 Landlock 的几条）。线上没有 codex 账号，Responses WebSocket 会话没有在线上实测（由 AC34、AC36 覆盖）；线上两个启用账号的并发上限是 0（不限），并发位是否释放在线上看不出来，只确认了两节点在途请求为 0。
- **更新源**：03:49:57 起线上的更新源是 `touwaeriol/sup2api`（经 sup2api-1 的本机管理 socket 改，`update_source_revision` 0→1）；这个仓库目前只有 `gateway-v0.1.139` 一个 Release，核心线没有 Release，所以检测不到核心新版本，核心照本节的做法在 ovh 构建。
- 回滚：schema 与 0.1.304 相同，可用 0.1.304 清单 `af321be48f5cbb024456a3a2defca1aedc31e713d55af40b3a075925b9d81548` 建计划回退（rolling）；codex 0.2.1 不降级。
- **ec2pool**（单节点，北京时间 2026-11-21 04:59–05:00，从核心 0.1.303、网关 0.1.138 直接到 0.1.305、0.1.139）：同样在那台机器上从 develop `375f829a7` 构建（160 秒；核心二进制与 ovh 的构建逐字节相同，内置包用只留在那台机器上的密钥 `sup2api-ec2pool-2026` 签名，清单 `8054723a5c1b35fd01f40d78a5429a403c544faf9fe29512364bb89117e0e5bd`，strategy maintenance）。照网关手册“停机重新部署”：停网关后先 `pg_dump` 备份（26.8 MB，`pg_restore --list` 可读），`redeploy -manifest`，`serve -bootstrap`，再去掉 `-bootstrap` 重建；入口 `/readyz` 04:59:29.4→05:00:13.7 约 44 秒、05:00:30.4→05:00:34.6 约 4 秒不可用。迁移 0106–0120 应用，volcengine 卸载，近 30 天没有跨平台转换，不用配置。升级后经公网入口调 `chatGPT` 分组（73 个 codex 账号）：`/v1/chat/completions`、`/v1/responses` 的非流式与流式都是 200、`billed`；同一个 `prompt_cache_key` 的请求都落在同一个账号并从第二次起命中 `openai-prompt-cache-key`，不同会话落在不同账号，`cache_read` 正常。细节见 [ec2pool 部署记录](next/deploy/gateway/ec2pool/README.md)。

把 codex 0.2.0 + 核心 0.1.304 逐模块对照上一版线上的 codex 0.1.11 + 核心 0.1.303（请求构造、WebSocket 与计费收尾、登录与刷新、用量窗口与 429、重置次数、清单与设置）：发给 OpenAI 的请求、用量窗口与 429 规则、重置次数、令牌刷新与线上等价，差别只有本文件已经记录的那些。查出并修掉的：

- **Responses WebSocket 会话可能永久占住账号并发位**（核心；2026-11-18 去掉写超时和握手超时之后才有：0.1.303 没有，已发布的 0.1.304 有）：客户端在一轮中途不再读取时，会话循环阻塞在写给它的那一步，而保活 ping 正是由这个循环发起的，所以发不出去，会话和它占的账号并发位、密钥会话数、预扣一直留着。现在每条连接的 ping 由自己的协程发出，30 秒内发不出去或没有回应就关闭连接，这一轮记为客户端取消；上游不再读取时同样处理。ping 要等正在写的那条消息写完才发得出去，所以仍在读、但读一条消息的余下部分超过 30 秒的对端也会被断开（一条消息实际可以写 30 到 60 秒；0.1.303 是每次写 1 分钟，0.1.304 没有上限，代价就是上面的卡死）。上游握手迟迟不回、客户端又已离开时，握手现在随客户端离开而结束（记 499，不算账号失败），以前会一直等。没有新增超时常量，用的仍是原来的 30 秒 ping、30 秒无响应（OPENAI-RESPONSES-WEBSOCKET.md 第 4 节）。
- **授权时表单选的代理被停用，被报成“连不上 OpenAI”**（核心）：票据发出后代理被停用，取回以前按传输失败交还，codex 的开始回 502、轮询一直提示连不上直到设备码过期。现在与其他拒绝一样以 `UNAVAILABLE` 交给插件，界面显示核心给出的原因（代理已停用）并保留登录（CONTRACTS §117.3）。
- **设备码批准后换令牌被核心拒发**（codex）：这时会话已经结束，提示却是“检查代理后重试”；改为“检查账号表单里的代理后重新开始”。
- **插件设置保存的是去掉首尾空白后的值**（codex）：经接口存入 `"UA/1\n"` 以前原样入库（生效值本来就是裁剪后的），之后界面会拒绝这个已存值。
- **账号表单**（codex 界面）：服务端对 User-Agent、originator 的报错显示在对应输入框下（以前只在底部列表里）；没有对应输入框的报错显示在表单顶部，与 vertex、bedrock 的表单一致；本地格式错误改为失焦或保存时提示。
- 清理（行为不变）：删无调用者的 `loadCached`、不会发生的随机数错误分支、界面里多余的 `alive` 标志与没人用的 `defineExpose`；客户端标识写请求头、“请求没发出”的分类各收敛到一处；`oauth.go` 里与登录无关的 KV、路由应答、凭证校验搬到各自的文件；注释和 PLUGIN-CODEX.md 改成与代码一致。
- 补测试：被动采样用量窗口（HTTP 的 200 与 429、WebSocket 握手）、缓存的重置次数解不开、`input` 不是数组时不改角色、两种登录方式的默认模型相同。

### 审核插件删掉更早版本的升级代码（moderation 0.13.0；无迁移，随 0.1.304 发布）

- 删除 0.8.0 的观察名单转换、0.11.0 从设置导入名单（连同只给它读的 `allowlist_user_ids`、`exempt_user_ids`、`blocklist_user_ids`）和 0.1 单模型设置的错误日志；`GET /status` 不再有 `lists_imported`，设置页也不再因“名单导入尚未完成”而不能保存。线上的 0.12.1 早已做完这些一次性步骤（两个部署都以 0.12.1 运行过，代码与删除前相同）。
- 设置接口不再接受 0.1 的 `api_key`（`ValidateSettings` 回 `unknown`；控制台保存时本来就去掉它）。
- 保留为过渡代码：已存设置里的 `cache_ttl_seconds`、`ban_window_hours`、`retention_days` 仍在新键不存在时读（控制台保存时折算进新键），已存的 `api_key` 仍由核心遮蔽。所有部署都在 0.13.0 下保存过一次审核设置之后的下一个版本删除。规则见 CONTRACTS §72.10。
- **升级须知**：只能从 moderation 0.12.1 升级（更早的版本先升到 0.12.1）。升级后在审核设置的任一页点一次“保存”（不用改值：没有改动时页面照样写回去掉、折算后的设置），已存设置里的旧键与 `api_key` 就被去掉；之后 `GET /api/v1/plugins/moderation/settings` 的 `values` 里应没有上面四个键。

### 兑换码只有余额一种，兑换不了的码不再被用掉（payment 0.2.0；无迁移）

- 生成兑换码（`POST /redeem-codes`）时 `type` 不写即为 `balance`，写了别的值 400 `unsupported code type`；不再接受 `group_id`、`validity_days`（从没生效过），管理员列表不再返回 `validity_days`。此前不写 `type` 存成空串，`subscription`、`invitation` 或任意字符串也照收。
- 兑换时先查类型：不是 `balance` 的码返回 400 `unsupported code type`，码保持未使用。此前这样的码被标成已用、接口返回成功，余额却没有变化。new-api 的兑换码同样只给额度。规则见 CONTRACTS §46.6。
- **升级须知**：库里已有类型不是 `balance` 的未用兑换码（直接调接口生成时没带 `type`，或带了别的类型）的，升级后兑换会被拒、码不再被消耗；需要时作废它们，按 `balance` 重新生成。查询：`SELECT id, type, value FROM plg_payment__redeem_codes WHERE status = 'unused' AND type <> 'balance'`。

### 审核 OpenAI 生图的提示词（moderation 0.13.0；无迁移，随 0.1.304 发布）

- 审核钩子（调度前的 `moderation` 与按账号的 `moderation_attempt`）加上 `openai.images`、`openai.images_edit`：审 `prompt`，JSON 形式的 edits 另审 `images[].image_url` 的图片（`file_id` 引用和 `mask` 不审）。此前删除 volcengine 时一并删掉了生图提示词的审核，而本批新开放的 OpenAI 生图（OpenAI API Key 账号、codex 账号经转换）只经过封禁钩子，拦截级用户发到 `/v1/images/generations`、`/v1/images/edits` 的违规提示词不审、也不留记录。new-api 对生图请求同样检查提示词。规则见 CONTRACTS §72.3、72.4。
- 钩子 `needs` 与 `gateway.hook` 的 `scope.fields` 加 `prompt|@this`、`images|@this`。moderation 是内置插件，随镜像升级时由系统同意，不需要管理员重新批准。
- 生图请求的审核记录 `input_format` 为 `openai.images` / `openai.images_edit`；审核按流程的范围照常执行，提示词和图片都算用户内容，三种范围都审。

### 一个事务里多次升授权版本时，节点不再先等自己还没提交的版本（核心；无迁移，随 0.1.304 发布）

插件升级的激活（`ApplyDefaults` 的 `SyncPlugin` 加 `SetPluginActive`）、带角色授予的同意（`CanGrantToRoles` 加 `SyncPlugin`）、复核授予多个键等，在同一个事务里升两次以上版本。第二次升版本时节点把第一次（同一事务、尚未提交）的版本当成已提交，enforcer 读不到它，反复记 `casbinx: … the database is at authz version N, below M heard of`，本节点的权限判断等到提交才恢复；事务回滚时这个版本永远不会出现，本节点所有判断返回 503，直到另有授权写入提交到该版本或重启核心。现在只把别的事务提交的版本当成已知（CONTRACTS §99.4 原本的约定）。与数据库是否从备份恢复无关。

同时修正：调用方事务里的授权写入（插件目录、`ClearScopeGrants`）由 `committedLater` 轮询到版本可见后广播，以前带上本节点登记的范围；事务回滚、而别的节点又提交了同一个版本号时，会以错误的范围广播（例如把一次用户写入说成策略写入），各节点据此保留了本该重读的用户，真正的广播又因版本不新被丢掉。现在轮询广播一律不带范围，各节点整体重载。

### 插件数据库隔离：插件的表放进核心的模式、带前缀，每个插件一个数据库身份（核心；没有核心迁移，已有数据在启动时搬迁；随 0.1.304 发布，单向）

所有者定稿“同一个模式，加前缀，一个身份”。规则见 CONTRACTS §130。2026-11-18 定下的“插件只用核心的数据库用户”（CONTRACTS §115）在发布前被它取代，没有上线，本节只写最终的做法。

- **布局**：插件的表、索引、序列在核心的模式（线上 `public`）里，名字一律以 `plg_<key>__` 开头；不再有每插件一个的 schema `plg_<key>`。
- **身份**：每个用数据库的插件一个登录角色 `plg<库OID>_<key>`，密码由主密钥派生、不落库（只发 SCRAM 校验值），插件的表归它所有；核心的表和别的插件的表它没有权限，漏写前缀改到核心的表由数据库拒绝。
- **迁移**以这个身份另开连接执行（临时给模式的 CREATE，跑完或失败立即收回），每个脚本一个事务；只能建带前缀的表、索引、序列、视图和类型，建了别的（不带前缀的对象，任何函数、运算符、collation、触发器等）就回滚该脚本，提前 `COMMIT` 逃出事务的也在迁移结束时删掉；记录写在插件自己的表 `plg_<key>__schema_migrations`，核心只以插件的身份读写它，核心的 `plugin_migrations` 只记数据迁移。
- **插件以外的表**：清单 `database.access` 逐表申请列和权限，要宿主权限 `db.core_read`（极高风险，只有超管能批）；上传时检查表和列存在；授予照申请做列级或表级 GRANT；升级多要任何东西都要重新同意。审查新增 `database_access` 和 `database_migrations`（每个脚本的 SQL 与 `new`/`changed`/`applied`），新接口 `GET /api/v1/plugins/:key/database`。
- **连接**：插件一律拿到虚拟地址 `db.sub2api:5432`，核心的 pgproxy 以插件的身份登录（`pg_stat_activity` 里 `application_name` 是 `sub2api plugin <key>`），插件拿不到数据库的地址和密码；出口策略里“有数据库的插件可以拨真实数据库地址”的例外删除。
- **卸载**：“清除数据”删插件的表和身份；不清除时只留数据：表（连同索引、序列）和类型留给核心，插件的视图、物化视图、外部表和表上的触发器、规则、策略删掉，插件授出的权限（包括给 PUBLIC 的）收回，免得它们以核心的权限替别的插件读写核心的表；重装时交还新身份，已跑的脚本不重跑（删掉的视图要由之后版本的迁移重建）。插件在运行时把自己的表授权给别人，每次 Ensure 收回。停用的键“还有数据”改为看有没有带前缀的表。
- **授予 `db.schema`**：非官方插件一律要求超管专属的 `plugin:grant:db_schema_unconfined`（0.1.303 只在关闭角色隔离时要求；所有者决定保留），官方插件不变。理由改为：插件因此在核心的数据库里有自己的身份、自己的表和自己的连接；插件以外的表另由 `db.core_read` 把关。权限说明随之更新。停用插件不改变它身份的数据库权限（`db.core_read` 的授权留到卸载）。
- **迁移 0110**（`0110_drop_plugin_migration_funcs.sql`，单向）删除 0.1.303 的插件角色记录迁移用的两个 SECURITY DEFINER 函数 `plugin_migrations_applied`、`plugin_migration_record`；之后旧核心无法再给插件建角色，持有 `db.schema` 的插件在旧核心上起不来。
- **官方插件**：dynweight 0.6.0、guard 0.3.0、moderation 0.13.0、payment 0.2.0，表名、索引名和迁移脚本加前缀，模型常量 `model.Prefix`；`pgdb.TryXactLock` 的键改按插件身份（`current_user`）区分。
- **控制台**：插件详情的“数据库”页只显示最后一次读取的结果：插件升级时 `desired_version`、`active_version` 先后变化引发的几次读取，先发的晚到时不再盖掉新版本的脚本和执行状态。
- **打包工具**：`sub2api-plugin db check` 每个脚本跑完后检查一次，拒绝不带前缀的对象和表、类型以外的任何对象，也检查模型的表名和索引名带前缀、不超过 63 字节。迁移又以临时的 `NOLOGIN` 角色执行（只有临时 schema 的 `CREATE`，同宿主的插件身份），需要更多权限的语句（`ALTER … OWNER TO`、`CREATE SCHEMA`、`CREATE EXTENSION` 等）在工具里就失败；模式外的对象按属主查，`EXCEPTION` 块里建的也查得到。比对库的用户要能建角色（testpg 和 CI 的超级用户可以）。
- **多节点**：各节点记着本进程做过 Ensure 的插件，之后每次先确认插件的身份还在；经一个节点保留数据卸载、再重新上传时，别的节点上的上传、审查和 `GET /plugins/:key/database` 不再因身份已被删而报 `password authentication failed`，而是重建身份、把留下的表交还给它。
- **搬迁**（过渡代码，所有库都在 0.1.304 或更新的核心下启动过后的下一个核心版本删除）：新核心启动时逐个插件把旧 schema `plg_<key>` 的表、索引、序列、约束改名加前缀、移进核心的模式，迁移记录搬进插件的记录表（脚本不重跑）；0.1.303 为插件建的登录角色 `plg_<key>`（含已卸载插件留下的）逐个收回：`REASSIGN OWNED` 给核心的用户、`DROP OWNED`、`DROP ROLE`，日志 `converted legacy plugin database role`，角色还有会话（旧插件进程未退出）时该插件整个留到下次 Ensure 或启动，记一次警告 `legacy plugin database role still has sessions`；搬不走（schema 里有函数、类型）的插件搬迁中止并记错误日志，不影响别的插件。结果与全新安装逐项相同（含约束名，例如 `fk_payment_orders_provider_instance` 变成 `fk_plg_payment__payment_orders_provider_instance`）。

**升级须知**

- **核心的数据库用户需要 `CREATEROLE`**（或是超级用户；以及 PostgreSQL 16 及以上）。0.1.303 设了 `SUB2API_PLUGIN_DB_ROLE_ISOLATION=false` 时不需要，现在没有这个开关。没有时用数据库的插件（dynweight、guard、moderation、payment）迁移失败、不启动，报 `plugin_db_isolation_unavailable`，不降级。升级前按 0.1.304 一节“升级前要做的”里的只读查询检查。
- **插件身份要能以密码登录本库**：迁移和 pgproxy 都以 `plg<库OID>_<key>` 另开连接，核心不给它授 `CONNECT`。`pg_hba.conf` 只放行核心的用户的，要加上允许 `plg<库OID>_*` 角色以密码（`scram-sha-256`）连本库的规则；PUBLIC 在本库上的 `CONNECT`（PostgreSQL 默认有）不能收回，收回过的要还给 PUBLIC 或逐个授给插件身份。否则 Ensure 成功，但迁移和插件的数据库连接登录被拒，带数据库的插件起不来。
- 新核心第一次启动会搬迁上面四个插件的表（线上 35 张表），日志里每个插件一行 `moved the plugin's tables into the core's schema`；出现 `convert the legacy database layout of a plugin` 错误时该插件起不来，按错误处理后重启。
- PostgreSQL 14 及更早建的库，核心启动时收回 PUBLIC 在核心模式上的 CREATE，收不回启动失败（线上已确认没有开放）。
- **核心启动时收回 PUBLIC 在库上的 `TEMPORARY`**（`REVOKE TEMPORARY ON DATABASE <库> FROM PUBLIC`，库级改动，PostgreSQL 默认开放）：插件身份不能再建临时表和 `pg_temp` 里的函数（否则插件表上的触发器可以借核心的权限执行它）。所以 PUBLIC 还有 `TEMPORARY` 时，核心的数据库用户须是库的属主或超级用户（属主自己仍可建临时表），否则**核心整个启动失败**（不只是插件），日志给出要执行的语句；升级前用 0.1.304 一节“升级前要做的”里的查询确认，不满足的先由库的属主执行 `REVOKE TEMPORARY ON DATABASE <库> FROM PUBLIC`，或把库的属主改成核心的用户。用同一个库、靠 PUBLIC 建临时表的其他数据库用户（报表、运维账号）升级后要单独 `GRANT TEMPORARY ON DATABASE <库> TO <用户>`。
- 插件的每条数据库连接是它自己身份的一个会话，计入 `max_connections`，规划同前（节点数 ×（核心池 + 每个用数据库的插件 4 个））。
- **单向**：搬迁后旧核心找不到 `plg_<key>` schema，回退要连同数据库回到升级前的备份（与 0.1.304 一节相同）。
- **设过 `SUB2API_PLUGIN_DB_ROLE_ISOLATION=false` 的部署先别删它**：网关外壳与核心分开换，先换上这一版外壳时它启动的仍是 0.1.303 核心，旧核心没有这个值就重新打开角色隔离，数据库用户没有 `CREATEROLE` 时持有 `db.schema` 的插件起不来。所以外壳继续把它传给核心（`supervisor.legacyCoreEnv`），全部集群换上 0.1.304 之后的下一个外壳版本删除；新核心设了也不读。

### 插件界面只用代码写：删掉声明式表单与页面，界面契约 4.0（核心、SDK、控制台、全部带界面的第一方插件；无迁移，随 0.1.304 发布；设计原稿 `DESIGN-2026-11-19-PLUGIN-UI-CODE-ONLY.md` 已归入 CONTRACTS §23、§75.1）

账号表单、插件设置和插件页面只能用代码写：插件自带的原生界面（`ui/native`，受信任发布者，宿主权限 `ui.native`）或 iframe。声明式的 JSON Schema 表单（`form.mode: "schema"`）和表格、表单页面（`type: "table" | "form"`）整个删除，核心不再读、不再校验 JSON Schema 表单。规则见 CONTRACTS §23、§75.1、§75.5。

**核心与清单**

- 删掉 `GET /account-types/:plugin_key/:type/form`；`GET /plugins/:key/settings` 不再返回 `schema`、`ui_schema`；插件包不再打包、核心不再提供 `forms/`（`/plugin-ui/.../forms/...` 返回 404）。保存账号凭证只由插件的 `ValidateCredentials` 把关，保存插件设置只由插件的 `ValidateSettings`（可选）把关。
- 插件设置的密钥改在清单 `ui.settings.secrets` 里声明（`[{path, sensitive?}]`）。native、iframe 设置必须写这个键（上传时缺了报 `ui.settings.secrets` `required`）：写了列表只掩码列出的字段，写成 `[]` 不掩码；已装的包没有这个键时，和此前一样每个顶层键都被掩码。路径中途遇到数组时整个数组按密钥掩码和保留（CONTRACTS §75.1、§75.5）。
- 新增可选的 `PluginService.ValidateSettings`：保存插件设置前由插件校验，可以返回字段错误或归一化后的设置；插件没实现时照常保存，插件已启用但运行不起来时保存失败（`plugin_unavailable`，先停用再改）。校验在保存的事务之外，插件回答期间不锁插件行；校验期间设置被别的保存改了，这次保存返回 409，重读后再存。请求带插件当前的授权（与 `Configure` 相同）。插件线协议（2）和 Host API（10）不变。
- `GET /plugins` 的 `has_settings` 只对当前版本是 native 设置的插件为 true（iframe 设置控制台不打开，仍为 false）。
- 清单检查：账号表单或设置的 `form.mode: "schema"`、页面的 `type: "table" | "form"` 上传时报 `unsupported`；native 设置要有 `component` 或 `page`。`manifest.Form` 删掉 `schema`、`uiSchema`，`manifest.Page` 删掉 `source`、`columns`、`schema`、`submit`、`search`、`create`，`check.Warnings` 删除。`sub2api-plugin` 严格读清单，旧字段报 unknown field。

**SDK**

- 新增 `pluginsdk.SettingsValidator` 和校验辅助包 `pluginsdk/fieldcheck`（`OneOf`、`Pattern` 只能用于 `String()`，用错在构造时 panic；必填字段收到 `null` 报 `required`）、`fieldcheck.DecodeSettings`（设置的“解码 → 检查 → 解码进带默认值的结构体”；`Check` 接受而结构体的 Go 类型装不下的值，例如写成 `60.0`、`6e1` 的整数或超出类型范围的数，报在该字段上、错误码 `type`，不再报成根上的“设置必须是 JSON 对象”，guard 的 `alert_cooldown_sec`、mailer 的 `port`、`timeout_seconds` 随之变化）；`pluginsdktest.Harness.ValidateSettings` 多一个 `grants` 参数，新增 `pluginsdktest.SettingsSecrets`（清单写出 `ui.settings.secrets` 且正好声明预期的密钥）。
- `apikey.Spec.Fields` 改为 `fieldcheck.Fields`：一处声明既是允许的键又带规则（也可以给 `api_key`、`base_url` 加规则，只在 Spec 自己的检查通过后、对将要保存的值即去空白的 key 和规范化后的地址运行），插件不必再包一层 `Platform` 改写 `ValidateCredentials`。`Fields` 为 `nil` 时也拒绝 `api_key`、`base_url` 以外的键（此前 `nil` 不检查），代替 schema 的 `additionalProperties:false`；`accountform.Form.Only` 同理。新增 `Spec.NoBaseURL`（vertex_apikey 用它拒绝 `base_url`）。新增测试辅助 `apikey/apikeytest`（api_key + base_url 类型共有的 `ValidateCredentials` 用例）。
- `apikey.NormalizeBaseURL` 拒绝去掉首尾空白后仍含空白字符（任何 Unicode 空白）、`?` 或 `#` 的基础地址（与原表单 schema 一致；此前路径里的空格被转成 `%20` 保存）。已存的地址都是它的输出，空格与非 ASCII 字节都已百分号转义，请求地址不变。

**界面包与控制台**

- 界面包 `@sub2api/ui`、`@sub2api/host`、`@sub2api/vite-preset` 升到 4.0.0（`HOST_UI_VERSION`），删掉 `SchemaForm`、`SchemaField` 等 schema 导出；控制台删掉声明式表单、表格、表单页的渲染。全部带原生界面的第一方插件（15 个，payment 没有界面）`hostUICompat` 都是 `^4.0`。
- `@sub2api/ui` 新增：`SFormSection`（表单分节：标题、说明、可折叠，有值或有错误时自动展开；`createApiKeyForm` 的 `section` 可写 `{ title, help, collapsed }`）、`SDateTimeInput`（RFC 3339 的日期时间输入，清空不发该键；`createApiKeyForm` 的 `date-time` 改用它）、`nativeAccountFormProps`（§23.5 props 的运行时对象，插件写 `defineProps(nativeAccountFormProps)`）、`useForm` 的 `bindNumber(path)`（数字框清空时不发该键）、`SSecretInput` 的 `plain`（敏感地址用文本框输入）；`createApiKeyForm` 的额外字段可写 `mono`（`text`、`textarea` 用等宽字体）。`useForm` 的 `get()` 在写入后的同一拍里渲染时不再丢掉对值的依赖（此前 `v-if` 绑在 `get()` 上的字段第二次切换后不再更新）。
- `SSettingsPage` 在同一路由换查询参数时也先询问未保存的修改：插件详情页切换 `?tab=` 标签（mailer、codex、guard 的设置就在这个标签里）、插件页面用 `?tab=` 切分区，此前只在离开路由时询问，切走设置标签修改直接丢失。
- `@sub2api/host` 新增 `definePluginHost(name)`：插件模块级 host 的 `setHost`、`useHost`（`register` 之前调用抛错）；bedrock、vertex、mailer、guard、codex、moderation、dynweight 的 `host.ts` 改用它，不再各写一份（CONTRACTS §23.1）。
- 插件的界面契约比控制台新（例如插件只把 `hostUICompat` 抬到 `^4.1` 而没抬 `hostCompat`，装在 UI 4.0.0 的核心上）时，账号表单、插件设置和插件页面提示“此插件的界面需要更新的控制台，请升级核心”，不再误报成“请升级插件”；`@sub2api/host` 新增 `belowRange` 判断这个方向。
- `@sub2api/ui/testing`：账号表单（`fakeHost`、`mountAccountForm`、`fillControls`、`keyAndUrlCases`）、设置表单（`fakeCore`、`mountSettings`）、文案（`checkMessages`）的测试辅助和 `cleanup`；只能在 spec 里引用，不进 import map。
- 仓库里的插件界面工程用控制台的 vite、vue-tsc、vitest 构建和测试（`@sub2api/vite-preset` 提供基础 tsconfig 与构建配置），CI 的插件界面检查任何一步失败都报错；工程有自己的 lockfile 时才 `npm ci`。

**各插件**

- API Key 类账号（anthropic、gemini、typesafe、openai、relay、newapi、sub2api、azure-openai）：表单改为插件的 `ui/native`（`createApiKeyForm`），字段名、默认值、文案与原表单相同，编辑时不改密钥仍保留已存的值，Base URL 仍按受限设置只给官方地址；清单改为 `form.mode: "native"`，加 `ui.native`。relay、newapi、sub2api、azure-openai 的表单把站点地址放在 API Key 前面；openai 的组织 ID、项目 ID 放在“高级（可选）”一节下，默认收起，有值或有错误时自动展开。`ValidateCredentials` 拒绝表单不会发的键（`unknown`；openai 只另外允许 `organization`、`project`，`azure_deployment` 只另外允许 `api_version`），基础地址路径里的空格由转成 `%20` 改为拒绝。插件补上原来只写在 schema 里的校验：openai 的组织 ID、项目 ID 不超过 128 个可见 ASCII 字符（错误码随 `fieldcheck`：不是字符串报 `type`、超长报 `maxLength`、字符不对报 `pattern`；为 `null` 时由忽略改为报 `type`）；azure-openai 的资源地址只能是资源根地址（可带 `/openai`、`/openai/v1` 或 Foundry 项目路径；表单与插件一样按规范化后的地址判断：去首尾空白、协议名不分大小写、去掉末尾斜杠），`azure_deployment` 的 `api_version` 必填、须是 `2024-10-21` 或 `2025-04-01-preview` 这样的日期，新建时表单仍预填 `2024-10-21`，编辑已有账号不再补默认值。密钥与地址的规则见下一节。
- bedrock：三种账号类型的表单改为原生组件 `BedrockAccountForm`，字段、默认值（区域 `us-east-1`、前缀 `global`）和文案不变；编辑已有账号时不再自动补区域和前缀（保存时插件照旧补上）；原 schema 的约束都由 `ValidateCredentials` 检查，拒绝表单没有的键（三种类型各按原 schema 的键）；不认识的账号类型不再当作 `bedrock_apikey` 显示；区域填中国区（`cn-*`）或隔离分区（`us-iso-*`、`eu-isoe-*` 等）时表单当场报错（插件保存时同样拒绝）。
- vertex：表单改为原生组件 `VertexKeyFileForm`（服务账号、用户凭证）和 `VertexApiKeyForm`（直接用 `createApiKeyForm`），字段、默认值（密钥文件类型的区域 `global`）和文案不变；核心续期写回的 `access_token`、`expires_at`、`token_for` 不显示、保存时原样带回；编辑已有账号时不再自动补区域；密钥文件 32768 个字符的上限从 schema 搬进插件；表单当场报出插件会拒的两种缺项：API Key 账号只填了项目 ID 和区域中的一个，密钥文件里没有项目（服务账号的 `project_id`、用户凭证的 `quota_project_id`）而项目 ID 留空。拒绝表单没有声明的键（`unknown`）：密钥文件类型允许密钥文件、`project_id`、`location` 和 `access_token`、`expires_at`、`token_for`，`vertex_apikey` 允许 `api_key`、`project_id`、`location`。
- 原生账号表单（codex、bedrock、vertex）只按编辑器传的 `accountType` 认账号类型：删掉为不传它的旧控制台留的退路（codex 类型未知时两种登录都显示成标签页，bedrock、vertex 退回 `account.type`），能加载 `^4.0` 插件的控制台总会传它；CONTRACTS §23.5 删掉教插件这样写的“兼容”一段，改为写明 `accountType` 总会传。codex 账号表单随之去掉只为两种登录并列而有的标签页和文案（`tabs.device`、`tabs.oauth`、`tabsLabel`），界面不变。
- moderation 0.13.0：设置页不再用表单 JSON，改用 `useForm`、`SForm`、`SSecretInput` 写成代码，分区、顺序、文案和保存方式不变；清单 `ui.settings` 声明 `secrets`（`api_key`、`notify_webhook_secret`，`notify_webhook_url` 为敏感地址）；插件实现 `ValidateSettings`，按原 schema 的每条约束校验并拒绝未知键。删掉只为 UI 3.13 及更早的控制台留的页内标签页回退（`hostUICompat ^4.0` 下不会走到）和用不到的文案；删除回滚 0.10.0 的脚本 `tools/settings_cleanup.py`：核心 0.1.304 起设置接口不返回 `schema`，它在新核心上不能用（旧核心上需要时的取法见 CONTRACTS §72 的 0.11.0“回滚到 0.10.0”）。
- 插件设置（mailer、codex、guard）改为原生组件，保存前由插件 Go 校验（`ValidateSettings`，与 `Configure` 共用一套规则，拒绝未知键）：mailer 新建界面工程，`timeout_seconds` 超出 5–25 秒改为报错（原来加载时夹到范围内，控制台本就按 schema 拒绝），可以清除已存的 SMTP 密码，填了 SMTP 服务器而发件地址为空或不像地址时设置页当场在发件地址一行报错（插件的检查仍是最终的）；codex 的设置（`user_agent`、`originator`）由 `CodexSettings` 显示，校验（只拒绝控制字符）搬到插件，账号表单里账号自己的这两项也按同一规则当场在对应一行报错；guard 的设置由 `GuardSettings` 显示（webhook 用 `SUrlPresetInput`），webhook 地址格式、冷却时间 0–300 秒和未知键由插件拒绝（冷却时间越界的错误码由 `range` 改为 `minimum`/`maximum`）。四个插件的 `ui.settings.secrets` 都显式写出：mailer 为 `[{path: "password"}]`，moderation 见上，codex、guard 为 `[]`。

#### 升级须知

- **非内置的带界面插件要管理员装上新版本**：relay、guard、azure-openai、vertex、bedrock（payment 没有界面，本节不涉及它，但仍要按 0.1.304 的升级须知重装）。内置插件随核心升级。重装审查多一项“在控制台运行插件界面”（`ui.native`）。
- **装着旧包也照常加载**（加载时只检查契约版本）：schema 模式的账号类型照常服务，控制台编辑页的凭证部分显示“此插件版本的界面已不受支持，请升级插件”，其它部分照常保存；按 3.x 界面契约构建的原生界面（`hostUICompat` 不含 4.0）不加载，账号表单、插件设置和插件页面同样显示这句（此前显示版本不匹配的技术原因和一个无用的“重试”）；保存时插件拒绝的凭证字段，在没有插件表单可显示的这些情况下由编辑页自己列出（此前只在左侧分区标红，没有任何文字）；schema 设置、带 schema 却没写 `secrets` 的 native 设置，值全部遮蔽，控制台不显示设置页；声明式页面显示“不支持的页面类型：{type}”（`table` 或 `form`）。
- **第三方插件作者**：表单与页面只能用 native（受信任发布者）或 iframe 写，设置的密钥在 `ui.settings.secrets` 里声明。schema 模式的第三方插件升级后没有界面（见上一条），新包上传时报 `unsupported`。直接用 SDK 预设或 `apikey.Spec` 而没写 `Fields` 的插件，用新 SDK 重新编译后保存账号时拒绝 `api_key`、`base_url` 以外的键（`unknown`）；已存账号带其它键的，下次保存会被拒，要在 `Fields` 里列出这些键。
- **已存的越界设置值让升级后的第一次保存失败**：插件设置的校验从控制台搬到了插件（`ValidateSettings`），库里已存着越界或不合规则的值时（例如 mailer 的 `timeout_seconds`、guard 的冷却时间、moderation 的数值项，以及下面“审核题集”里那几种题集），之后在任何设置页保存都会被拒，直到把那个值改对；审核题集也可以改回用内置题集。请求时的行为不变。

### 密钥与基础地址规则（SDK、核心、带 API Key 的十个插件、界面包；无迁移，随 0.1.304 发布；设计原稿 `DESIGN-2026-11-20-KEY-AND-BASE-URL-RULES.md` 方案 B 已归入 CONTRACTS §127）

所有者要求“密钥不要做任何限制”、地址里的 `%2F` 不再被还原、版本后缀“没有就加上，有就不管”。规则见 CONTRACTS §127。

- **密钥不再限制格式和长度**：`apikey.Spec` 管的 `api_key`（anthropic、openai、gemini、typesafe、relay、newapi、sub2api、azure-openai、vertex_apikey）以及 bedrock 的 `api_key` 只要求是非空字符串，保存去掉首尾空白后的值；不再检查前缀、字符集和长度（原来 8–512 个可见 ASCII 字符，openai 另有 512 上限，bedrock 8–2048）。带 CR、LF 等控制字符的密钥能保存，但每次请求都以“请求头无效”失败，不会注入请求头。`createApiKeyForm` 的 `api_key` 默认规则改为只要求非空（`min`、`max`、`pattern` 仍可按需写）；`base_url` 的默认规则改为与插件后端一致：首尾的空白不再报格式错误（地址框本就会去掉首尾的 ASCII 空格，不换行空格等其它空白也一样），只有空白算没填，scheme 不分大小写，带 userinfo（`https://user:pass@host`）、没有主机（`https:///v1`）的地址当场报错，不再等保存时由插件拒绝。newapi、sub2api 的密钥不是字符串时错误码由 `pattern` 改为 `type`。bedrock 的 AK/SK/会话令牌、vertex 密钥文件不变。
- **基础地址按填写的保存**：只去首尾空白、scheme 转小写、去掉末尾的 `/`；路径的转义原样保留（`%2F`、`%7E` 不再还原成 `/`、`~`），保存时不再剥掉版本后缀（`/v1`、`/v1beta`、`/openai`、`/openai/v1`、`/api/v3`）。控制台显示的就是填写的地址。
- **请求时至多去掉一个版本段**：插件按账号类型声明的版本段（`apikey.Spec.Versions`，原 `StripSuffixes`），在地址转义形式的路径末尾整段、区分大小写地去掉最长的一个（scheme 和主机不参与），再把各接口的完整路径接上。所以 `https://x/v1/v1` 现在请求 `https://x/v1/v1/...`（以前少一段 `/v1`，配不通）；`…/a%2Fv1` 不算版本。gemini、newapi、sub2api 的地址带另一个版本时按接口换成它要的版本（如 gemini 填 `…/v1` 请求 `…/v1beta/...`）。
- **受限地址比较认版本段**：清单 `accountTypes[].guardedSettings[]` 新增可选的 `versions`（如 `["/v1"]`）：核心比较受限设置时，提交值、`allowed` 各项、账号原值都先按同一规则去掉至多一个版本段，所以没有 `account:settings:custom` 的人填带版本的官方地址（如 `https://api.openai.com/v1`）也能保存。没写 `versions` 的受限设置行为不变。清单检查：每项非空、以 `/` 开头、不以 `/` 结尾、不重复。`GET /account-types` 的 `guarded_settings` 随之带出 `versions`（没写时不出现）。写了它的清单：anthropic、openai、typesafe、gemini（CONTRACTS §21.3）。
- azure-openai：资源地址按填写的保存，`/openai`、`/openai/v1` 只在请求时去掉，请求地址不变；Foundry 项目名里转义的斜杠（`/api/projects/a%2Fb`）由拒绝改为接受，作为一段保存和发出。项目名恰好是 `openai` 时，请求仍少掉项目自己那一段（与此前相同）。
- SDK：删掉 `apikey.Validator`、`Spec.KeyValidator`、`apikey.OpenAI`；`Spec.StripSuffixes` 改名 `Versions`；`NormalizeBaseURL` 去掉第二个参数；`apikeytest` 删掉 `MinKey`，改为接受带空格、非 ASCII、4096 位的密钥，并检查 `/v1`、`%2F` 原样保存。
- 各插件表单的帮助文案改为“地址末尾的版本段在请求时按接口重新拼接”一类说法。
- `apikey.Spec` 解析凭证与设置改用 `accountform`（数字按原文保留）：凭证或设置里的其他数字字段保存时不再经 float64 改写（大于 2^53 的整数不再丢精度，`1.0` 不再变成 `1`）。SDK 删掉 `apikey.DecodeObject`、`apikey.Lookup`，改用 `accountform.Decode`、`accountform.Lookup`；`standard.Request.Field` 读数字时给出原文。

#### 升级须知

- **已存账号的请求地址全部不变**（SDK 性质测试 `apikey.TestStoredBaseURLsKeepTheirRequests` 逐一比较），不用核查线上数据；只有绕过插件校验直接写进库里、路径带非规范转义的值，会从解码后发出变为原样发出（CONTRACTS §127.5）。
- 写了 `versions` 的插件要求核心 0.1.304 起（旧核心忽略这个字段，只是带版本的官方地址被拒）。
- 第三方插件用到 `StripSuffixes`、`KeyValidator`、`apikey.OpenAI`、`NormalizeBaseURL` 的第二个参数或 `apikeytest.MinKey` 的，按上面改名或删掉后重新编译。

### 审核题集：保存时拒绝运行时会丢弃的题集（moderation 0.13.0；无迁移，随 0.1.304 发布）

- moderation 0.13.0：Jev 默认题集（`jev_default_set`）保存时也按运行时的 `JevQuestions.Validate` 拒绝三种表，此前它们能存进去，运行时却被整套丢弃、静默改用内置题集：类别重复（`items/<i>/category` `duplicate`）、自定义类别（不是 OpenAI 的类别）没填名称（`items/<i>/label` `required`）、问题只有空白（`items/<i>/question` `required`）；名称与问题两条与运行时共用 `engine.go` 的函数，三条的等价由测试保证。设置页把错误逐格显示在出错那一题的对应格子里（类别、名称、问题、回答、阈值，开头说明也一样；题数不对、题里有编辑器没有的字段仍显示在题集那一行），服务端拒绝的指针也落到对应格子，改动题集后消失。`Configure` 照旧宽松（已存的这类题集仍改用内置题集，只记一条不含值的警告）。**后果**：库里已存着这类题集时，之后在任何设置页保存都会被拒，直到把题集改对（与已存越界数值的处理一致）；这时别的设置页的提示会点名是哪项已存设置不符合现在的规则、要先到它所在的设置页改对，不再只弹一条 `invalid argument`。只有 `moderation:manage`、没有核心插件管理权限的人存着 Webhook 签名密钥时，核心要求修改设置时重新填写它（`reenter`），而它只在“高级”页：在别的设置页保存时，提示如实说明本页因此无法保存，不再说成那项设置不符合规则（到“高级”页重填也不能让别的页保存，这是原有的限制）。

### 删除 growth 插件（核心；迁移 0117，随 0.1.304 发布）

所有者同意整个删除（原话“同意”），不留兼容。仓库记录显示线上从未安装过它（0.1.288 时没有装，之后没有再核实，**发布前要确认**）。规则见 CONTRACTS §125。

- 插件 `growth`（“用户增长”：邀请返利与每日签到，`next/plugins/growth`）删除，市场里不再有它；它的菜单“我的邀请”“每日签到”“增长管理”随之消失。
- 插件键 `growth` 列入已删除插件键：任何来源、任何签名的包都不能再安装，返回 403 `plugin_key_reserved`（已签名的 0.2.x 包同样被拒）。
- **迁移 0117**（`0117_drop_growth_plugin.sql`）：装过它的库像带 purge 的卸载那样删除插件行（连同版本、发布状态、宿主权限授予、事件游标）、它的权限（`growth:use`、`growth:stats:read` 与已标删除的 `growth:read`、`growth:manage`）与授予、出网域名、任务、插件迁移记录和 schema `plg_growth`（邀请码、返利记录、签到记录），键记入 `plugin_key_retirements`；没有它的库什么都不变，可以重跑。它记过的返利和签到奖励作为 `plugin_credit` 留在账本里，余额不变。

**升级须知**：装过 growth 的库升级时会被卸载（同 purge），schema `plg_growth` 连同邀请、返利、签到记录删除；要留这些数据，升级前先备份这个 schema。没装过的库什么都不变。

### 删除 volcengine 插件（核心、moderation 0.13.0；迁移 0119，随 0.1.304 发布）

所有者决定整个删除，不留兼容。规则见 CONTRACTS §128。**线上装着它，有账号**（OVH 已启用）。

- 插件 `volcengine`（火山引擎方舟：账号类型“官方通用”`apikey` 与“豆包视频”`relay`，方舟生图、Seedance 视频任务和素材库，`next/plugins/volcengine`）删除，镜像不再内置它；说明书 `PLUGIN-VOLCENGINE-ARK.md` 一并删除。用方舟模型的 API Key 升级后失去这些模型。
- 插件键 `volcengine` 列入已删除插件键：任何来源、任何签名的包都不能再安装，返回 403 `plugin_key_reserved`（已签名的 0.12.x 包同样被拒）；平台 `volcengine` 不再保留给它。
- **迁移 0119**（`0119_drop_volcengine_plugin.sql`）：装过它的库像带 purge 的卸载那样删除插件行（连同版本、发布状态、宿主权限授予、事件游标）、它的权限（`assets:read`、`assets:manage`）与授予、出网域名、任务、插件迁移记录和 schema `plg_volcengine`（素材库的本地索引；素材本身还在火山引擎），键记入 `plugin_key_retirements`；可以重跑。它的账号、使用记录、账本、审计日志保留。
- 原来随这一批发布的迁移 0118（清掉方舟 API Key 账号设置里的前缀键）一并撤回，原 0119 改号为 0118。
- moderation 0.13.0：审核钩子不再匹配 `volcengine.images`、`volcengine.video_submit`，不再读 `content`、`image` 两个字段（`gateway.hook` 的字段范围随之变小）；`prompt` 改为审 OpenAI 生图时读取（见上面“审核 OpenAI 生图的提示词”）。
- SDK：`providers/volcengine` 删除；`providers/openai.StreamUsage` 并入 `IncludeStreamUsage`。e2e 的异步视频任务用例 AC24 删除，AC43 改用 codex 账号。

**升级须知**：

- 它的账号在控制台显示为插件已卸载，不再服务请求。逐个删除，或在已退役插件键里释放 `volcengine` 并勾选同时删除账号（`POST /api/v1/plugins/retired-keys/volcengine/release?purge_accounts=true`）一次删掉。
- **升级时还在生成的视频任务失败并退款**：核心再也问不到这个插件，每次查询算一次失败，连续 20 次（`max_poll_failures`）后以 `task_poll_failed` 结束、退还预扣（失败上限关掉时到任务截止时间以 `task_timeout` 结束），客户端查到失败。想让它们正常完成，升级前等待 `SELECT count(*) FROM async_tasks WHERE plugin_key = 'volcengine' AND observation_status = 'pending'` 归零。已经成功的任务照常扣费。
- 素材库的本地索引随 `plg_volcengine` 删除，要留的话升级前备份这个 schema。

### 删除 anthropic 的模型目录（核心、anthropic 0.4.0；迁移 0120，随 0.1.304 发布）

所有者决定删除，测试换别的探针。规则见 CONTRACTS §129。**线上装着 anthropic，有 `plg_anthropic.model_catalog` 表。**

- anthropic 0.4.0 不再有模型目录：插件接口 `GET /api/v1/p/anthropic/models`、用户权限 `model_catalog:read`、表 `plg_anthropic.model_catalog` 删除；清单去掉 `database`、`routes`、`userPermissions`、能力 `http.routes.v1` 和宿主权限 `db.schema`、`routes.admin`，审查里少了它们。插件只剩 API Key 账号类型，不再用数据库。0.4.0 还没有发布，版本号不再另升。
- **迁移 0120**（`0120_drop_anthropic_model_catalog.sql`）：删除权限 `plugin.anthropic:model_catalog:read` 与它的授予、schema `plg_anthropic` 和 anthropic 的插件迁移记录（以及带核心标记的旧角色 `plg_anthropic`）；插件本身、账号不动，可以重跑。
- 测试夹具：anthropic 的升级夹具 `0.4.1-test` 只改版本号；带迁移的升级夹具改为 dynweight 的 `0.6.1-test`（`0004_config_rule_count.sql`，给 `plg_dynweight__config` 加字段并回填），市场里两个都有，真实核心升级测试（`deploy/ci/check.sh`）改由它演示内置插件随核心升级并跑迁移。e2e AC03 改为经 anthropic 账号分别请求两个节点；AC05 在流量下先后升级 anthropic 与 dynweight，查 dynweight 的迁移只跑一次、升级前保存的配置仍在并已回填；AC06 的权限与插件接口随停用变化移到 dynweight（`TestAC06_DisableGreysOutPermissionsAndRoutes`）。

**升级须知**：角色里的“查看模型目录”消失；目录是插件自带的种子数据，删除不影响调度、价格和账号的模型列表，要留的话升级前备份 schema `plg_anthropic`。

### 网关 0.1.139：停机重新部署命令 `redeploy`、插件包不再依赖主节点（与核心版本 0.1.304 同时发布，该核心要求这一版网关）

- **Release 与上线**：tag `gateway-v0.1.139`（`05638760e`，run 44798617353，北京时间 03:24:12 发布）。网关清单 sha256 `19b7181429f49f3cbdf9c16adffb7601709a0673d796b39370d9cf4314a94f67`，amd64 二进制 `c02f39bfdeccafa6f2f75cb62c91cdc12887e5e22a5c35606236b75131ec9870`。ovh 集群随核心 0.1.304 的停机重新部署一起换上（见下一节），两节点 `updater.nodes` 0.1.139；ec2pool 没有动。
- 一次性命令失败时日志写“<命令> failed”，不再写“gateway stopped”（只有 `serve` 退出才这样写）。
- **`sub2api-gateway redeploy -manifest <核心清单 URL>`（或 `-digest <摘要>`，版本已由 `import` 或更新源导入）**：计划带不过去的核心版本（Host API 变了，例如 0.1.304）停机换用。全部网关停掉后，在任一节点上以同一份配置执行一次：导入清单（同 `import`），任一节点心跳还新鲜（20 秒内，读 Redis 的实时心跳和数据库里的节点登记）、任一核心还在 Redis 核心登记里或有 running/paused 计划时拒绝（因此必须连得上 Redis）；否则把集群基线换成这个版本、删掉本集群的 `updater.node_admissions`，接着以 `serve -bootstrap` 启动主节点（按首次启动处理：允许迁移、内置插件随包导入），主节点就绪后以 `serve` 启动其余节点（主节点就绪前重启仍带 `-bootstrap`；从节点抢先启动的话要全部停掉重新 `redeploy`）。计划、步骤和事件照旧留作记录；它不停任何进程，也不碰核心的库（CONTRACTS §34“停机重新部署”）。此前这一步只能手工改 `updater.clusters.baseline` 和 `updater.node_admissions`。
- **插件包不再依赖主节点**：每个节点留一份自己存过、用过的包，缺包时向任一启用节点取，心跳新鲜的先问；只把网络上连不上的节点记为“连不上”，本机拒绝对方身份（节点目录还不认识它）记为认证失败（CONTRACTS §114）。删除节点间上传 `PUT /internal/plugin-blobs/` 与范围 `plugin-upload`。
- **`plugin_landlock_disabled`** 写 `SUB2API_PLUGIN_LANDLOCK=false` 给核心（核心 0.1.304 默认开 Landlock）。
- **仍把 `SUB2API_PLUGIN_DB_ROLE_ISOLATION` 传给 0.1.303 核心**（`supervisor.legacyCoreEnv`），先换网关、核心还是 0.1.303 时行为不变；全部集群换上 0.1.304 之后的下一个网关版本删除。
- **升级**：可以先单独换网关（`sub2api-shell yield` 后换镜像，核心 0.1.303 照常运行）；核心 0.1.304 只能按它的升级须知停机重新部署，网关 0.1.138 过不了它的预检。网关不能回退到 0.1.135 及更早。

### 核心 0.1.304 + 全部插件：平台插件转发 V2、账号协议绑定、插件数据库隔离（每插件一个身份）、删除 Claude OAuth、growth 与 volcengine、三个云厂商插件、三个上游站点插件、账号余额、OpenAI 生图（插件协议 2、Host API 10；迁移 0106–0120；**停机重新部署，核心和全部插件一起换；单向，回退要连同数据库回到升级前的备份**）

- **Release**：tag `core-v0.1.304`（`05638760e`；`92af2ee0a` 加一处 CHANGELOG 标题修正：网关 0.1.139 的标题原来两次写着“核心 0.1.304”，`changelog-notes.sh` 会把它当成核心 Release 的说明，改掉字面后两条线各取各的小节）。上游 develop 从 `af7927bd5` 快进到 `05638760e`。run 44798616699 门禁全过，北京时间 03:24:52 发布（`package` 任务的 `release` 环境审批何时通过没有观察到，两次轮询之间流水线已经完成）。清单 sha256 `af321be48f5cbb024456a3a2defca1aedc31e713d55af40b3a075925b9d81548`（amd64 bundle `0d4dde09…81e9`、arm64 `66c4164a…d4d1`，下载后核对摘要一致），strategy maintenance，Host API 10，schema `19cabc85…c100` → `6c0c081d…ae59`。内置包的 `trust.pub` 仍是 `sup2api-plugins-2026`，与线上 `SUB2API_BUILTIN_TRUST_KEY` 相同。`next/plugins/released.json` 按 `05638760e` 重写（16 个插件）。
- **发布前**：只读预检（数据库用户权限四项为真、近 30 天没有跨平台转换、没有分组设过请求体上限、`missing_price_policy` 为 reject、没有非内置插件、volcengine 没有在途任务），并在生产库副本上演练两次：第二次用生产主密钥、从网关 0.1.138 + 核心 0.1.303 的两节点集群起步、完全照网关手册“停机重新部署”，停机到主节点就绪 36.9 秒。所有者决定不做 `pg_dump`，回退依靠 Supabase 的自动备份。
- **ovh 集群**（北京时间 2026-11-21 03:32–03:34，照网关手册“停机重新部署”）：`status` 无在途计划；03:32:09.8 停两个网关（sup2api-1 03:32:12.8、sup2api-ccp 03:32:13.5 退出，`Exited (0)`），`.env` 的 `GATEWAY_IMAGE` 换成 0.1.139；03:32:35.0 在 sup2api-1 执行 `redeploy -manifest https://releases/sup2api/af321be4….json`，0.9 秒返回，基线换成 0.1.304、`revision` 572→573、准入记录清空；03:32:42.2 主节点以 `serve -bootstrap` 启动，迁移 0106–0120 于 03:32:45 应用，03:33:08.3 `/readyz` 200；03:33:15.0 启动 sup2api-ccp，03:33:38.0 就绪；03:33:48.3 去掉 override 重建主节点，03:33:57.2 就绪。**停服**：api.prophey.ai `/readyz` 03:32:10.5→03:33:08.4 约 58 秒 503/502；重建主节点时 03:33:48.8→03:33:56.9 又有约 8 秒：clicodeplus 的 Caddy `fail_duration 30s` 这时还把刚就绪的本机节点记为失败、请求落到 ovh。从节点就绪后等满 30 秒再重建主节点可以避免这一段。
- **核验**：两节点核心 0.1.304、网关 0.1.139，anthropic 0.4.0、codex 0.2.0、dynweight 0.6.0、gemini 0.4.0、mailer 0.1.5、moderation 0.13.0、openai 0.5.0 active、ready、restarts 0，newapi、sub2api、typesafe 0.1.0 只安装；7 次 rollout 都是 active。`schema_migrations` 120 条；`plg_*` schema 与旧角色（含 `plg_guard`）全部消失，新身份 `plg713988_dynweight`、`plg713988_moderation` 各自拥有 7、17 张表并以自己的身份连库，已卸载的 guard 的 6 张表归核心用户；抽查的 9 张插件表和 users、groups、accounts 等核心表，搬迁前后行数相同；PUBLIC 在库上的 `TEMPORARY` 已收回；volcengine 记入已退役键。审核与邮件设置可读（键与升级前相同），插件“数据库”页 200。经 api.prophey.ai 用临时密钥发了一个非流式、一个流式 `/v1/messages`（分组 9），都是 200、`billed`，密钥随后删除。强制检测核心 0.1.304、网关 0.1.139 无更新、无错误。主节点重建后和 sup2api-ccp 的日志无 ERROR；03:25–03:50 除这两个核验请求外无请求（392 关着，没有动）。主节点 bootstrap 那一次启动的日志随容器重建丢失，没有留存。clicodeplus 内核 6.1，Landlock 只有基础的文件层生效（`fs_truncate`、`tcp`、`scope`、`unix`、`udp` 各记一条 WARN）；ovh 内核 6.12，缺 `unix`、`udp` 两层。
- **ec2pool**：这次没有动，也没有查看（上一次记录是核心 0.1.303）；升级时照同一手册停机重新部署（`next/deploy/rollback/protocol-binding-*` 在全部环境升级完成后已删除）。
- 回滚：单向。核心不回退，出问题修复前进；必须回退时用网关 0.1.138、核心 0.1.303 和升级前的数据库备份一起恢复（Supabase 的备份按整个项目恢复，同一项目里的其他库会一起回到备份时刻）。

这一批在分支 `feat/forwarding-v2` 上一起发布：核心 0.1.304、全部第一方插件的新版本（`hostCompat` 都是 `>=0.1.304 <0.2.0`）、`@sub2api/ui`、`@sub2api/host`、`@sub2api/vite-preset` 4.0.0，以及一处网关改动。插件线协议从 1 升到 2，Host API 从 9 升到 10；核心迁移 0106–0120（0106 账号的协议绑定，0107 请求体上限搬进网关设置，0108 模型名的列改成 `text`，0109 发布的节点结果加拒绝代码，0110 删除插件迁移记录函数，0111 删除 Claude OAuth 插件，0112 使用记录加图片 token 两列，0113 账号余额表改形，0114 余额单位列改为 `text`，0115 账号记最近一次测试的协议，0116 删除两个账号授权的授予行，0117 删除 growth 插件，0118 删除没有读者的 `plugin_monitor_receipts`，0119 删除 volcengine 插件，0120 删除 anthropic 的模型目录），没有新的插件迁移（已有脚本随插件数据库隔离加了前缀，搬迁后不重跑）。

内容：

- **平台插件转发 V2**：每个平台插件都是有进程的代码插件，每个网关请求只有 `Execute` 一条路径，插件拿完整请求体、构造最终请求，由核心发出；请求体上限改到网关设置；插件内存默认不限；请求路径上写死的超时与限制去掉（CONTRACTS §111、§112）。
- **账号协议绑定**：账号可以限定开放的本平台协议、模型的协议；**跨平台协议转换改为默认关闭**，要在账号上为模型开启（CONTRACTS §110）。
- **插件数据库隔离**：插件的表放进核心的模式、带前缀，每个插件一个数据库身份，核心代理插件的数据库连接并以插件的身份登录（CONTRACTS §130，见上面“插件数据库隔离”）。
- **插件联网**：管理员可以指定插件能访问、不能访问的域名，管插件经核心发出的全部网络（插件自己的连接和平台插件发往上游的请求），默认行为不变（CONTRACTS §113）。
- **插件包不再依赖主节点**（网关；CONTRACTS §114）。
- **授权请求走账号表单选的代理**（代理票据，codex 0.2.0；CONTRACTS §117）。
- **代理始终按最新**：已有账号的所有出站请求（转发、取回、Monitor、测试、获取模型、额度、余额、续期、`SendAccountRequest`）都在发出时按账号**当前保存**的代理取客户端，改代理后下一次请求就走新代理（CONTRACTS §123）；建账号前的授权每次调用都取一张新票据，授权中途改代理不用重新授权，后续请求即走新代理（codex 0.2.0；CONTRACTS §117.2）。设备码授权时核心拒绝经表单代理发送、或表单代理暂不可用，界面显示原因并继续轮询，代理改好后同一个设备码接着完成，不用重新开始。
- **删除 Claude OAuth 插件**及两种账号类型（CONTRACTS §116）。
- **删除 volcengine 插件**（火山引擎方舟，CONTRACTS §128；见上面“删除 volcengine 插件”）。
- **云厂商上游**：azure_openai、vertex、bedrock 三个新插件（首发 0.1.0），openai 账号可填组织与项目。
- **上游站点插件**：newapi、sub2api、typesafe 三个新插件（首发 0.1.0，内置、只安装、默认不启用；CONTRACTS §119）。
- **账号余额接通**：声明了余额的账号类型（目前只有 newapi、sub2api）在账号列表显示上游返回的余额数字和单位本身（不做任何换算），手动刷新加定时刷新，只显示不联动（CONTRACTS §52）。
- **OpenAI 生图**：内置 openai 平台新增 `/v1/images/generations`、`/v1/images/edits`（JSON），图片 token 单独计价（CONTRACTS §118）。
- **插件按归属收到账号的全部信息**：插件收到它声明的账号类型下账号的凭证和代理详情（地址、用户名、密码），宿主授权 `accounts.credentials`、`accounts.read` 和 `GetAccountCredentials` 删除，换成 `GetAccount`；代理只是数据，请求仍全部由核心发出，插件不联网（CONTRACTS §124）。
- **插件界面只用代码写**：声明式 JSON Schema 表单与表格、表单页面删除，界面只能是插件自带的原生代码或 iframe，界面契约 4.0（见上面“插件界面只用代码写”）。
- **密钥与基础地址规则**：密钥不限格式和长度，地址按填写的保存，请求时至多去掉一个版本段（见上面“密钥与基础地址规则”）。
- 协议清理、控制台与若干修正。

#### 升级须知

**部署方式**

- **只能停机重新部署，核心和全部插件一起换。** Host API 变了，节点外壳不允许新旧核心滚动并存；托管升级也走不通（节点就绪要求每个已启用的插件都已加载，而内置插件在升级计划完成后才升级）。做法（网关 0.1.139，详见 next/deploy/gateway/README.md“停机重新部署”）：事先把 core-v0.1.304 的清单和 bundle 放进发布源、把网关 0.1.139 镜像拉到每台机器；先用 `sub2api-gateway status` 确认没有 running/paused 计划；停掉全部网关，确认各节点停止命令已返回（容器已退出），换成 0.1.139 的镜像；再等 20 秒，在任一节点执行 `sub2api-gateway redeploy`（`-manifest` 给 core-v0.1.304 的清单 URL，或 `-digest` 给已由更新源导入的摘要）；以 `serve -bootstrap` 启动主节点，`/readyz` 200 后启动其余节点；再把非内置插件逐个装上新版本。在生产库副本上按这套步骤演练过两次（第二次用生产主密钥、照网关 0.1.139 的手册走）：停网关到主节点 `/readyz` 200 约 37 秒（其中等心跳过期 20 秒，主节点启动约 13 秒），从节点再约 3 秒就绪；数据库备份另计。主节点启动时有约 30 行预期的 ERROR（旧内置插件协议不符、随后被停），看 `/readyz` 判断成败。
- **旧插件包装不上。** 按旧契约构建的包以同一条信息被拒绝（`plugin <key>@<version> was built for an older plugin protocol ...; install a version built for core 0.1.304 or later`，要求的版本是这个插件协议的第一个核心，不是当前核心；控制台文字以“请安装为核心 0.1.304 及以上构建的版本”结尾），插件列表和插件详情显示拒绝原因（`refusal`）。拒绝发生在两个时点：
  - 清单里带旧契约标志的包（`runtime: "none"`、`accountTypes[].upstream`、`requestFields`、`request.maxBodyBytes`、能力 `platform.execute.v1` / `platform.poll.v1`、宿主授权 `accounts.credentials` / `accounts.read`）在**上传、安装时**就被拒（`pkg.CheckContract`），也不留版本行；
  - 清单没有这些标志、只是二进制是旧协议的包（例如旧的 guard、payment），上传时不被发现，到**启用、加载时**握手才被拒（`grpcruntime` 的 `checkContract` 与握手）。已经装着的旧版本就是这种情况。
- **没声明 `upstreamFields` 的第三方包按新契约被拒**：每个账号类型都必须写 `upstreamFields`（没有运营方填的地址写 `[]`），没写的包上传时报字段错误 `accountTypes[i].upstreamFields` `required`（不是上面那条旧契约信息），补上这个键重新打包即可（见“插件作者须知”）。
- **非内置插件升级后停用，直到装上新版本。** 内置插件随核心镜像升级（anthropic、openai、gemini、moderation、codex 启用；mailer、dynweight、newapi、sub2api、typesafe 只安装，见 `deploy/docker/build-go.sh` 的 `BUILTIN_PLUGINS`）。其余插件——relay、guard、payment，以及装过的 azure_openai、vertex、bedrock——的旧版本在新核心上加载被拒，它们的账号不可用、功能不运行，直到逐个装上新版本。**guard 停着期间它的请求检查静默不运行**：没加载的插件不注册钩子，请求照常放行，只有插件列表上能看到拒绝原因。
- **审查里不再有账号授权**：`accounts.credentials`、`accounts.read` 已删除，声明账号类型只需 `platform.register`（CONTRACTS §124）；清单还写着它们的包按旧契约被拒（见上一条）。codex 的清单去掉了这两项和 `net`，anthropic 的清单去掉了没有代码用到的 `kv`，审查里少了它们。
- **网关也要换。** 插件包不再依赖主节点是网关二进制的改动，单发核心不会生效（核心只改了 `package_gone` 的文案）。网关滚动更新期间不要上传插件：旧网关节点上的上传仍要推主节点，主节点换新后会被拒；旧网关的主节点取不到在新网关节点上传的包。全部换完再上传、启用。

**回退**

- **单向**：迁移 0110 删除了旧插件角色记录迁移用的两个 SECURITY DEFINER 函数，之后旧核心无法再给插件建角色，持有 `db.schema` 的插件在旧核心上起不来；新核心第一次启动还会收回旧的插件数据库角色，并把插件的表从 `plg_<key>` schema 搬进核心的模式（CONTRACTS §130.8）。所以回退只能把上一版核心和上一版整套插件一起重新部署，**并连同数据库回到升级前的备份**。
- 其它迁移各自的说明（原文）：迁移 0107 只改数据，回到旧核心后请求体上限按默认 128 MB，调过的要在“环境变量”页重填；迁移 0108 不用撤，旧核心读写 `text` 列照常（旧核心自己会把模型名截到 200）；迁移 0106 不回填；迁移 0111 只在装过 Claude OAuth 的库上删东西，可以重跑。

**升级前要做的**

- **确认核心的数据库用户的权限**（插件数据库隔离，见上面“插件数据库隔离”）：以线上 `DATABASE_URL` 的用户连上线上的库，执行只读查询
  ```sql
  SELECT r.rolsuper OR r.rolcreaterole AS createrole,
         r.rolsuper OR d.datdba = r.oid OR NOT has_database_privilege('public', d.oid, 'TEMPORARY') AS temp_ok,
         has_database_privilege('public', d.oid, 'CONNECT') AS public_connect,
         current_setting('server_version_num')::int >= 160000 AS pg16
  FROM pg_database d JOIN pg_roles r ON r.rolname = current_user
  WHERE d.datname = current_database();
  ```
  四项都要为真。`createrole` 为假：给这个用户 `CREATEROLE`，否则用数据库的四个插件起不来。`temp_ok` 为假（它既不是库的属主也不是超级用户，PUBLIC 又还有 `TEMPORARY`）：新核心收不回 PUBLIC 的 `TEMPORARY`，**整个启动失败**；先由库的属主执行 `REVOKE TEMPORARY ON DATABASE <库> FROM PUBLIC`（或 `ALTER DATABASE <库> OWNER TO <核心的用户>`），再查一次。`public_connect` 为假：插件身份连不上本库，把 `CONNECT` 还给 PUBLIC。`pg16` 为假：先升级 PostgreSQL。另外确认 `pg_hba.conf` 允许 `plg<库OID>_*` 角色以密码（`scram-sha-256`）连本库（查询看不出来）。
- **导出存量的跨平台协议转换**：升级后跨平台转换默认关闭，迁移不回填，依赖它的客户端从升级完成起收到 404 `no account in this group serves this model on this endpoint`，直到管理员在账号上为模型开启；新字段升级后才存在，没法提前配置。升级前按当时的升级手册（`next/deploy/rollback/protocol-binding-release.md`，全部环境升级完成后已删除）跑只读查询 `next/deploy/rollback/protocol-binding-conversions.sql`，导出近 30 天实际发生过转换的账号、入站协议、模型和请求数，升级后照着在控制台配置。受影响的例子：Anthropic 客户端（Claude Code 等）打到只有 OpenAI、codex 账号的分组；OpenAI 协议的客户端打到只有 Claude 账号或 Bedrock 账号的分组；Gemini 客户端打到非 Gemini 账号。原生请求、同一平台内的转换、声明了多个平台的账号类型（newapi、sub2api）不受影响。
- **请求体上限改到“系统设置 → 网关设置”**（`max_request_body_mb`，默认 128 MB，范围 1–1024）。迁移 0107 把全局层的值搬进网关设置，**分组层的值丢弃**；升级前先查哪些分组设过并确认全局值够用：`SELECT id, name, environment->'max_request_body_mb' FROM groups WHERE environment ? 'max_request_body_mb'`。只靠进程环境变量 `SUB2API_MAX_REQUEST_BODY_MB` 设上限的实例迁移不到，升级后是 128 MB，要在网关设置里填；带着这个变量启动不报错，但它不再起作用。
- **规划数据库连接数**：插件的数据库连接（每节点每个用数据库的插件默认 4 个；现有 4 个官方插件用数据库：dynweight、guard、moderation、payment）由核心以插件自己的数据库身份代为打开，计入数据库的连接上限，不在核心的连接池里，也不再受插件角色的 `CONNECTION LIMIT 20` 约束；`max_connections` 按“节点数 ×（核心池 + 每个用数据库的插件 4 个）”规划。
- **原来把“模型没有配置价格时”设成“免费放行”的实例，升级前先给要服务的模型补上价格**：这个设置（`missing_price_policy`）已删除，没有价格的模型一律拒绝。升级后这些模型的请求在调度前收到 403 `model_price_not_configured`（请求里声明的引用模型同样）。查当时的设置：`SELECT value->>'missing_price_policy' FROM settings WHERE key = 'billing'`，为 `free` 的就是（CONTRACTS §17.3）。
- **检查旧策略下留下的未结算记录**（只读）：`SELECT count(*) FROM usage_logs WHERE billing_status IN ('pending','failed') AND expr_hash = '';` 结果不为 0，表示有“免费放行”下留下、还没结算完的记录。升级后它们不会被当作免费：结算报错，计入重试次数，用完重试次数后停在 `failed`，不会自动处理，需要管理员处理。
- **进行中的 Codex 授权要重来**：codex 0.2.0 的开始路由要 `proxy_ticket`，升级前开始、没完成的设备码或 Sign in with Codex 授权在升级后重新开始。

**升级后要做的、要知道的**

- **在账号上为模型开启需要的协议转换**（照升级前导出的结果）。升级后分组详情和密钥页列出的端点会变少，直到成员账号里有模型开了转换。
- **插件内存默认不限**：只有管理员设置时才有上限。节点封顶 `SUB2API_PLUGIN_MAX_MEMORY_MB` 的默认值从 1024 改为 0（不封顶），清单里的 `memoryMB` 只作展示；之前靠默认封顶或清单的值限住的插件升级后不再受限，要界限的在插件资源页设上限或设置这个变量。给平台插件设上限时，每个同时处理的大请求按“3 × 请求体上限 + 64 MB”留量（默认约 450 MB）。单机栈 `deploy/single/compose.yml` 不再默认传 1024。
- **严格控制出网的部署要改“插件联网”设置**：新设置默认“允许所有域名”、列表为空，升级后每个插件能访问的主机、每个平台能发往的上游都与升级前相同。这项设置管插件经核心发出的全部网络，包括平台插件发往上游的请求，所以改为“屏蔽所有域名”之前，**先把各平台的上游域名和账号上自定义的上游地址的域名都列进允许列表**（例如 `api.anthropic.com`、`api.openai.com`、`chatgpt.com`、`auth.openai.com`、`googleapis.com`、`amazonaws.com`、中转账号 `base_url` 的域名），否则这些平台的请求会全部被拒；再列出插件自己的连接要去的域名：mailer 的 SMTP 服务器，guard 的告警地址，moderation 的审核渠道和通知地址。codex 0.2.0 的授权请求由核心发出，同样要列出它的域名。改之前先在各插件的“外部访问”里看它们实际访问过哪些域名（平台插件的上游请求被放行时不记在那里，看账号的上游地址和插件清单的外部服务）。
- **旧清单里的 `usageMaxBytes`**：核心忽略这个未知字段（上传、安装、加载照常）；`sub2api-plugin` 严格解码，`build`、`pack`、`sign`、`verify`、`index`、`dev` 报 `unknown field "usageMaxBytes"`，删掉这一行即可。
- **azure_openai 和 bedrock 的字段删除在账号参数覆盖之后**：运营方在参数覆盖里写这些字段会被删掉，见下面“云厂商插件”。
- **发布了失败策略时，插件和核心自己的失败换号、不罚账号**：插件不可用（`Execute` 出错、崩溃）、核心拒绝插件交回的请求、地址被 SSRF 检查拒绝、目标主机不在清单和账号地址之内，都换下一个账号，不匹配账号规则，账号不冷却也不禁用；以前作为普通的核心 503 交给策略，没有规则匹配时第一次尝试后就回客户端 503 `plugin_unavailable`，运营方给核心来源写的规则还可能冷却或禁用账号。尝试次数用尽时结果与没有策略时一致：请求自己的上游失败照常回给客户端，其余回 503 `no_available_account`（Anthropic 格式 529）。
- **“未上报”的请求不续粘性会话、不刷新账号的最后使用时间**：未上报的记录是失败记录（`success = false`），粘性绑定只在成功时续期，`TouchLastUsed` 也只在成功时调用。
- **WebSocket 首轮的参数覆盖失败改为换号**：以前握手时忽略参数覆盖的失败、照常在这个账号上建立连接，失败留给这一轮报告；现在首轮与 HTTP 一样在发出前改写，失败时换下一个账号（`return_error` 照常回给客户端）。
- **经代理的账号不在本机解析上游域名**：只拒字面的私网、回环、链路本地地址和 `localhost`，其余由代理检查。以前本机 DNS 失败会拒绝所有经代理的账号，只有代理能解析的名字能通过账号测试、之后每个请求都失败；账号测试、拉取模型、额度查询以前经代理时完全不检查，现在按同一条规则（`netguard.CheckHostVia`，CONTRACTS §43.4）。
- **迁移 0112–0115**：0112 给 `usage_logs` 加 `image_input_tokens`、`image_output_tokens` 两列（常量默认值，只改目录；`lock_timeout` 10 秒，拿不到锁迁移失败、重试即可）；0113 改 `account_balances`（`updated_at` 可空、加 `unlimited`、删 `source`；线上这张表是空的）；0114 把 `account_balances.currency` 从 `VARCHAR(3)` 改为 `text`（只改目录）；0115 给 `accounts` 加可空列 `last_test_protocol`（只改目录）。四条都不妨碍旧核心读写，回退仍按上面“单向”的做法。
- **三个新内置插件默认不启用**：newapi、sub2api、typesafe 随镜像安装、批准，但不启用，升级后什么都不发生；要用时在插件页启用，再建账号（typesafe 启用后各节点多一个 `POST /v1/systemone`）。key `newapi`、`sub2api`、`typesafe` 和平台 id `typesafe` 从此保留给官方插件，没有官方签名的手动上传不能占用。
- **清单的 `accountTypes[].balance.currency` 删除**：币种由插件每次读余额时给出。核心忽略这个未知字段；`sub2api-plugin` 严格解码，旧清单带它时 `build`、`pack` 等报未知字段，删掉这一行即可。
- **生图模型要先录价格**：没有价格的生图模型与其他模型一样回 403 `model_price_not_configured`（缺价一律报错，见上面）。Responses 里用生图工具的请求按客户请求的模型计价，生图工具的 token 计入它（CONTRACTS §118.10），应答回显的 `gpt-image-2-codex` 等生图模型不需要价格。要按图片 token 正确计费，给生图模型录表达式价格（变量 `img`、`img_o`，参考价见 CONTRACTS §118.6）；models.dev 同步来的生图价只有文字价，会少收，要改成表达式价格。
- **协议绑定“指定”过的 OpenAI 账号要手动勾选生图协议**：`protocols` 为空（默认）的 OpenAI API Key 账号升级后自动服务两个生图端点；指定过协议的账号不会自动开放，要的话在“协议与模型”里勾上 `openai.images`、`openai.images_edit`（CONTRACTS §118.5）。
- **界面、密钥与地址、审核题集、growth、volcengine 的升级须知**见上面各自一节：带界面的非内置插件要重装，已存的越界设置值让第一次保存失败，装过的 growth 被卸载并删除 `plg_growth`，volcengine 被卸载、账号留下待删、在跑的视频任务失败退款。
- 配置 `SUB2API_PLUGIN_DB_ROLE_ISOLATION` 删除（新核心设了也不读；网关外壳仍把它传给 0.1.303 核心，见上面“插件数据库隔离”的升级须知）；环境变量 `max_request_body_mb`（全局层、分组层）删除。

#### 插件版本

全部 `hostCompat >=0.1.304 <0.2.0`（以各插件 `manifest.json` 为准；`next/plugins/released.json` 发布后按测试说明重写）：anthropic 0.4.0、openai 0.5.0、gemini 0.4.0、relay 0.4.0、codex 0.2.0、azure_openai / vertex / bedrock 0.1.0（首发），newapi / sub2api / typesafe 0.1.0（首发，内置只安装），dynweight 0.6.0、guard 0.3.0、moderation 0.13.0、payment 0.2.0（表名随插件数据库隔离加前缀，界面与设置的改动见上面各节），mailer 0.1.5（设置页改为原生界面）。codex 发给上游和授权服务器的 `User-Agent` 是 `sup2api-codex/<版本>`，随之从 `sup2api-codex/0.1.11` 变成 `sup2api-codex/0.2.0`。

### 插件按归属收到账号的全部信息，删除两个账号授权（核心、SDK、11 个平台插件、控制台；迁移 0116）

契约见 CONTRACTS §124（原设计稿 `DESIGN-2026-11-19-PLUGIN-ACCOUNT-CONTEXT.md` 已归入）。

- 平台调用（`Execute`、`Monitor`、`ClassifyError`、测试、模型、额度、续期、余额）里的 `Account` 带上这次出站用的代理（`Account.proxy`：id、协议、地址、端口、用户名、密码）；`AccountProperties.proxy_id` 删除。插件看到的代理就是核心这次发请求用的代理；取不到代理（停用、不存在）时核心不调用插件：网关换号，`Monitor` 推迟，测试、额度、余额、续期记失败。
- 建账号之前在表单里拉模型：表单里填了代理（选已有的或粘贴代理串）就经它发出，插件收到的 `Account.proxy` 就是这条代理（粘贴的 id 为 0）；没填就直连，`Account.proxy` 为空；填了的代理不可用时报错，不直连、不调用插件。授权票据的路由调用不带 `Account`，插件仍看不到票据里的代理。
- `HostService.GetAccount` 取代 `GetAccountCredentials`：返回与平台调用相同的完整账号，审计 action 改为 `plugin.account.read`（只记插件、类型、账号名）。用量观察里的账号就是 `Execute` 收到的那个（含凭证）。
- 宿主授权 `accounts.credentials`、`accounts.read` 删除：声明账号类型只需 `platform.register`；`ListAccounts`、`SendAccountRequest`、`AccountScopeCheck` 不再检查授权。清单里还写着这两个授权的包按旧契约拒绝（与协议 1 的包同一条信息）。迁移 0116 删除这两个授权的全部授予行（含撤销的、暂存的）。
- 安装审核的固定提示改为写明插件收到账号的全部信息（含代理密码）、请求都由核心发出。控制台去掉这两个授权的风险等级与文案。
- 平台插件不能申请联网：声明了账号类型的清单申请宿主权限 `net` 时，清单检查报 `hostPermissions[i].id` 的 `platform_net`（上传、安装、加载同一处，此前只靠第一方清单不写），所以审核提示里“插件自己不联网”对每个能装上的包都成立。第一方插件都不受影响。
- 11 个平台插件的清单去掉这两个授权，codex 重置次数改用 `GetAccount`；codex 去掉没有写入方的 `settingsFields: ["proxy_id"]`。版本在这一批未发布的版本上继续累计。
- 升级须知：按协议 2 构建、调用过 `GetAccountCredentials` 的测试包（codex）在新核心上会得到 `UNIMPLEMENTED`，重新装这一批的包即可；第三方平台插件本来就要用新 SDK 重新构建，清单里删掉这两个授权。

### 平台插件转发 V2：每个平台插件都是代码插件，只有 `Execute` 一条请求路径

分支 `feat/forwarding-v2`。契约见 CONTRACTS §111、§112（去掉的限制与仍然有效的界限在 §112.16，原设计稿 `DESIGN-2026-11-18-PLUGIN-FORWARDING-V2.md` 已归入），插件写法见 [PLUGIN-DEVELOPMENT.md](next/docs/PLUGIN-DEVELOPMENT.md)。

- 所有平台插件都有进程：openai、gemini、relay、azure_openai 原来只有清单，现在是普通的 gRPC 插件，默认发布包里每个节点多两个进程（openai、gemini）。账号类型、表单、凭证字段不变，账号不用迁移。
- 插件构造完请求后由核心发送，插件不在流式回答里：插件崩溃、内存超限重启、升级换代不再切断在途的流（以前 codex 会）。codex 请求不再写执行记录（以前每请求三次写入）。
- 用量由插件解析的端点和任务提交：插件在交换结束后给出用量或任务；插件什么都没给（报错、崩溃、给错种类）时，同步请求记一条零费用的使用记录（`error_type = usage_unreported`，每次一条 ERROR 日志），核心不再按自己的读数补记；任务提交没有给出任务时，任务不登记、客户端报错、预扣释放。等待期间插件崩溃会切断上游，这个请求不计费。插件选了核心的读数（`host_usage`）而核心一个用量都没读到时，同样记零费用的“未上报”，不按 0 计费（不等待形式下客户端照常拿到回答）。“10 分钟内 20 次未上报就通知”没有做。
- 使用记录里“未上报”的请求显示为“未上报用量（未计费）”，详情说明插件没有返回用量；失败请求的错误类型筛选能选它。
- 运营方的请求头设置：插件的头分成默认头和权威头。透传的客户端头只补没有的；请求头覆盖和参数覆盖可以改、删默认头，改不了权威头。openai、gemini、relay、azure_openai、anthropic 的 `apikey` 只有鉴权头是权威头（与以前一样）；codex 的头全部是权威头（与以前一样）。
- “平台调用超时”只管上游出错后的错误分类（`ClassifyError`）和读断开策略，默认值和范围不变；`Execute` 不计时（见下一节）。插件出错、崩溃时请求没有发出，按插件不可用换号，不惩罚账号。设置页的说明已按这个含义改写；“平台热路径超时”的说明改成它实际管的模型解析和预扣估算。
- 安装与升级的审查页对平台插件固定显示一句：插件会收到经它的账号发出的每个请求的完整内容，并决定请求发往哪个地址（不是权限，不能取消）。
- 钩子调用因请求超过插件 gRPC 接收上限而失败的情况不再发生（插件的接收上限固定为传输层最大值），`requestTooLarge` 的熔断例外删除。
- vertex：把客户端的 `user-agent`、`x-goog-api-client` 作为默认头转发。
- 中继请求的方法与请求头只有一套规则（`sdk/protocol.CheckRelayHeaders`），核心的 `RelayUpstream`、网关发出前的检查和 SDK 都用它：头名必须小写、不能是传输层的头（含 `host`）、名和值要合法。核心以前只把头名转成小写后查传输头，现在大写头名在核心也被拒绝（用 SDK 构造器的插件本来就是小写，不受影响）。
- **请求体上限**（`max_request_body_mb`，CONTRACTS §111）：每个网关请求的请求体、WebSocket 的单条消息都按网关设置里的值限制，超出回 413（WebSocket 以 1009 关闭），保存后各节点对新请求生效。环境变量 `max_request_body_mb`（全局层、分组层）和进程环境变量 `SUB2API_MAX_REQUEST_BODY_MB` 删除，端点清单的 `request.maxBodyBytes` 删除（没有清单用过）。交给插件的请求体不按字节排队，网关设置里没有内存警告。
- **插件内存默认不限**（CONTRACTS §111.5）：插件资源页给插件设的内存上限原样生效；节点封顶默认不封顶（见升级须知）。
- **执行的恢复按存活判断**：插件解析用量的端点和任务提交在观察之后由网关每 15 秒续期，节点崩溃时恢复扫描在 2 分钟没有续期后把它关成零费用的“未上报”、释放预扣（约 3 分钟内），活着的执行不会因为时间长被关掉。
- **迁移 0107**（`0107_request_body_limit_setting.sql`）：把全局层存着的 `max_request_body_mb` 搬进网关设置，分组层的值丢弃。
- **迁移 0108**（`0108_model_name_text.sql`）：`usage_logs`、`usage_hourly` 的 `model` / `upstream_model` 和 `price_rules.model`、`model_prices.model` 改成 `text`。类型转换不重写表、不重建索引，每张表只拿一次短暂的排他锁；`lock_timeout` 10 秒，拿不到锁迁移失败，避开业务高峰执行。触发器 `usage_hourly_mark_update` 在同一事务里重建；价格模型 ID 的检查只留字符集。
- **迁移 0109**（`0109_plugin_rollout_node_code.sql`）：发布的节点结果加 `plugin_rollout_nodes.code`，记每个节点的拒绝代码；旧契约的插件首次启用就被拒、发布在准备阶段失败时，插件列表和详情的 `refusal` 从这里给出。

### 去掉写死的超时与限制

所有者决定“超时、限制都去掉”（CONTRACTS §112.16）：一次请求上留下的界限只有管理员配置的（请求体上限、上游的响应头 / 整体 / 流式空闲超时、钩子和热路径超时、平台调用超时），加上安全、钱算对和防止进程崩溃的检查。以前带着明确错误被拒绝的东西，现在表现为内存占用、存储增长或一个一直等着的请求。删掉的和没有它的代价：

- 插件在 `Execute` 里自己的工作不再计时（以前按段超过平台调用超时就以 `segment_timeout` 换号）：挂住的插件让这次尝试一直等，直到客户端离开、上游超时或插件进程结束，期间占着账号和 API Key 的槽位。等待形式（插件解析用量的端点、任务提交）的 `Execute` 在开始转发之前也随客户端离开取消（见“计费与正确性修正”）。
- 插件解析用量的端点和任务提交（等待形式）没有总时长（以前 6 小时加 `relay_timeout_seconds`，中间版本还在观察后约 44.5 分钟切断）：没配 `relay_timeout_seconds` 的部署里，一个不停的上游流会一直进行。
- 等待形式缓冲的非流式回答不限大小（以前 64 MiB 以上回 503）：大回答落临时文件占磁盘，请求结束即删。
- 插件的辅助请求（取回）不限次数和大小（以前每次调用 8 个、回答截到 8 MiB，URL、请求头、方法也有限制），没设 `relay_timeout_seconds` 时也没有整体超时（以前默认 5 分钟）：有缺陷的插件可以不停地取回，回答整份进内存。
- 任务观察的结果、等待形式存下的读数和观察不限大小（以前 512 KiB，后者超出时请求 503 且白送）：`plugin_executions` 表会随大回答变大。
- 插件发给核心的宿主调用不再有 4 MiB 上限，插件交回的请求体也不再有界：有缺陷的插件可以让核心为一次调用分配到约 2 GiB。
- WebSocket：上游单条消息不限大小（以前 64 MiB）、每个 API Key 的会话数不限（以前 64 个，第 65 个 429）、上游握手和读写没有固定时限（以前 30 秒和 1 分钟）：超大消息整条进内存，一个 Key 能开任意多会话，不读的一方由心跳 ping 结束。
- 写客户端没有时限（以前每次 60 秒）：客户端连着但不读时，请求一直占着账号和 API Key 的槽位，直到连接断开。
- 代理的拨号与 TLS 握手没有固定的 15 秒：由操作系统的连接超时和网关的响应头超时管住。
- 每个插件实例同时进行的 `Execute` 不再限 1024 个（以前满了 503）：并发只由账号和 API Key 的槽位限制。
- 交给插件的路径参数和查询参数不再截断（以前 32 个、名 64 字节、值 512 字节）；SSE 单行不限长（以前 16 MiB 断流）；Bedrock 回答流的单条 event-stream 消息不再限 4 MiB（以前超过就断流，只剩格式自己的 16 MiB）；协议转换读的回答和只流式上游攒下的内容不限大小（以前 32 MiB 回 502）：都整份进内存。
- 非流式 JSON 回答按整个回答读用量（以前只读前 32 MiB，超过的回答**按 0 计费**）：这一条是钱的修正，代价是回答在读完用量前整份留在内存里一次。
- 读用量的插件看到整份回答、全部列出的事件和请求字段的完整值，`detail_json` 不再截断（以前默认 256 KiB、64 条事件、字段 4 KiB / 32 KiB、`detail_json` 4 KiB）：插件内存和消息变大。清单原有的读用量字节预算 `usageMaxBytes` 已删除（见“插件作者须知”）。
- 模型名不限长度（以前客户端的超过 256 字节回 400，使用记录截到 200，价格模型 ID 和分组的模型名单限 200 字符）：超长的模型名整份进使用记录和日志；价格表上的唯一索引仍在，超过约 2.7 KB 的模型 ID 写价格时报错。
- 控制台的账号测试和拉取模型列表不再限 30 秒（所有者：“去掉超时，但是用户可以提前结束”；以前生图这类慢测试超时失败），控制台请求也不再限 120 秒：一直等到上游应答，或用户结束。模型测试弹窗里测试中的那一行显示“停止”，弹窗底部的“停止”结束全部进行中的测试，关闭弹窗、离开页面同样中止；被中止的显示“已取消”而不是失败。账号列表批量测试的“停止”现在会中止进行中的测试（以前只是不再开始新的），编辑页拉取模型时有“停止获取”。客户端结束的测试取消发往上游的请求，不写最近测试（CONTRACTS §15.9、§19、§112.16）。
- 对账查询把单条 30 秒预算用光（这次查询 30 秒内没有结果）算作一次失败查询，计入连续失败次数（所有者：“算”；以前当作核心取消、不计，一个每次都超过 30 秒的上游永远耗不掉失败预算，只能等到截止时间）。节点停止等核心自己取消的查询仍不计（CONTRACTS §32）。

### 安全

收尾审查发现，所有者决定“修”（CONTRACTS §112.17）。

- 核心代发的请求只发往插件清单里声明过的主机（`externalServices`，含子域，安装时管理员审查过）或这个账号自己配置的上游地址（`base_url` 这类在清单 `upstreamFields` 里声明的字段）。以前插件能把带着账号凭证的主请求发到任意公网主机，只受 SSRF 检查约束。主请求（HTTP、WebSocket 握手）发往别的主机时什么都不发出，这次尝试换号、不冷却也不禁用账号，日志 `gateway: upstream host not allowed` 写明插件和主机；插件的辅助请求、`SendAccountRequest` 回 `PERMISSION_DENIED`。九个官方平台插件的正常请求都在范围内。vertex 声明 `externalServices: ["googleapis.com"]`、bedrock 声明 `["amazonaws.com"]`，这是它们的上游所在的域，安装审查时列给管理员看。
- 插件交回的 `Host` 请求头不再生效（以前会写进请求的 `Host`，把请求指向 URL 之外的虚拟主机，而 SSRF 检查和代理选择只看 URL）：中继里出现即拒绝，请求的 `Host` 永远是 URL 的主机。运营方的请求头设置本来就改不了 `Host`。
- 配额查询、凭证续期、账号测试与模型列表请求不在这条规则里，只受 SSRF 约束（经代理时的检查见升级须知）和管理员的“插件联网”设置（见“插件联网”一节）。
- 插件取回在 `Execute` 和任务观察里用同一份实现：以前 `Execute` 里的取回允许插件改写 `Host` 头、把含代理地址的传输错误原文交给插件。

### 计费与正确性修正

审查轮发现，都在发布前修好。

- 核心代发（`SendAccountRequest`，以及共用发送路径的配额查询、凭证续期）读应答体失败（例如连接中途断开）时按传输错误交给插件，不再把半截应答体连同状态码当成完整应答交出，和取回一致。
- 插件解析用量的端点上，插件在 2xx 回答里读出业务错误时，以前已经计费却回客户端 503；现在照常发出上游的回答。缓冲回答的临时文件真的写不进时，在计费之前就按未上报关闭。
- 执行的观察没能落库时，以前什么记录都不写、预扣挂到 24 小时后才释放；现在写零费用记录、立即释放。已经有使用记录的请求再被恢复扫描关闭时不再报错。
- 任务提交的提交在重试窗口末尾才落库时，以前客户端拿到 503 而任务已登记、预留已扣；现在报失败前先确认，落了库就照常交付任务。
- 记录确定拒绝的提交（提交本身无效、身份不符、没有落库的观察，包装成 `core.ErrExecutionRefused`）不再重试满 15 秒，立即按失败处理；只有冲突以外、非这类拒绝的错误才重试。
- 任务的原账号已删除或属于别的插件时，以前一直延后到期限、按估算扣费；现在算查询失败，用完失败次数后退款。
- 零费用的“未上报”记录只有一种写法（`UsageRecord.SetUnreported`）：成功为假、没有用量和价格、不计费、不带预扣，`anomalies.usage_extract = unreported`。任务提交没能登记时的记录现在也是这样（错误类型仍是上游错误），以前只清了用量、价格和预扣，没有这个标记。
- **参数覆盖改写后的请求体也检查“账号的用量规则能否计量”**：运营方的参数覆盖（或内置覆盖）可能加进账号用量规则计量不了的操作（例如经 `context_management` 的 Anthropic compaction），以前调度只检查客户端的请求体，这样的请求不计量地发往上游；现在改写改变了请求体时，对交给插件的请求体做同样的检查，不通过就换号，和调度时的拒绝一样。插件交回的请求体仍不检查。
- **强制流式在参数覆盖之后再设一次**：以前强制流式在参数覆盖之前设置，覆盖写 `stream: false` 会把只流式的上游又改回非流式（上游回 400）；现在覆盖改变了请求体时，在结果上重新强制流式。
- **客户端离开在转发开始前取消等待形式的 `Execute`**：以前等待形式（插件解析用量的端点、任务提交）的 `Execute` 不随客户端取消，在转发前挂住的插件会一直占着账号和 API Key 的槽位直到进程退出。现在核心还没为这次执行发出任何东西时，客户端离开就取消调用；开始转发后不再随客户端取消，上游交换只由断开策略决定，插件在观察之后的工作照常提交它的结果。没有加计时。
- **插件给了分类而客户端已离开时，先按客户端离开处理**：以前先采用插件不带中继返回的分类，被客户端离开切断、又被插件分类的取回可能让账号冷却；现在先检查客户端是否离开（与 develop 一致）。
- WebSocket 首轮插件给出可重试的错误回答时，以前客户端收到 503 `no_available_account`；现在和 HTTP 一样收到这个错误。
- 插件列表的“旧契约被拒”以前靠比较错误文字识别，错误被包装或截断就会丢；现在节点记结构化的代码。插件资源页显示的生效内存上限改用运行时的同一个函数（`EffectiveMemoryMB`），不再各算一份。
- 旧契约的插件首次启用就被拒、发布在准备阶段失败时，以前插件列表的 `refusal` 是 null（节点删掉了失败的实例，只剩 `status_reason` 的文字）；现在发布结束时把每个节点的拒绝代码记在 `plugin_rollout_nodes.code`（迁移 0109），列表和详情从那里给出 `refusal`。
- 插件解析用量的端点上，插件选了核心的读数时不再每个请求记一条 WARN（只在规则一个用量都没读到时记）。
- 启用 install-only 的内置插件（mailer、dynweight 等）、重新启用被禁用的内置插件时，以前所有节点的 `/healthz` 同时变成 503，负载均衡在这段时间（发布期间加最多 5 秒；抢到内置插件安装锁的节点约 20 秒）把全部请求答成空的 503（develop 上同样存在）。内置插件的就绪检查现在只决定节点启动后何时第一次就绪，之后不再撤回（CONTRACTS §29.1）。同一个误判还让一个节点在发布期间每 5 秒跑一整轮内置插件安装，每次上传都占集群变更锁，管理员这时提交插件变更会收到 409；发布进行中的内置插件现在算已装好，不再触发安装。
- **核心读用量的端点上，上游成功应答却一个用量都没读到时记“未上报”**：以前这样的记录静默地不计费，没有标记也没有日志；现在和插件选了核心读数而读数为空时一样，记零费用的 `usage_unreported` 记录（`anomalies.usage_extract = unreported`）并记一条 ERROR，漏计费能在使用记录里查到；和其他未上报的请求一样不续粘性会话、不刷新账号的最后使用时间（WebSocket 的每一轮也是）。按次计价、`billing: "free"` 的端点、任务提交和带计费错误的记录不变，插件选了核心读数时按同一个判定（CONTRACTS §25.3）。
- **终止用量事件写出之前客户端已经断开的，不算已服务**（三种客户端断开策略相同）：判定看客户端在写这个事件之前是否还在，写之后才断开的照常算已服务。以前 `precharge`、`free` 下写之前不检查，客户端离开、上游已被取消后，网关从缓冲里读出的终止用量事件写进已关闭的连接也算送达，请求按成功全额计费，`free` 策略本该免费（CONTRACTS §25.8）。
- **发布了失败策略时 WebSocket 首轮握手失败照样重试、换号**：以前协议升级之后 gin 认为响应已经写出，策略把第一个账号的握手失败（上游 HTTP 错误、插件失败、目标被拒）一律判成 `response_committed`，直接把错误发给客户端，分组里其他账号都不试（`core-v0.1.303` 就是这样，本节和下面几处写的“握手换号”此前在线上不成立）。现在握手那一轮按 HTTP 尝试处理：策略的原账号重试、换号、出口约束都生效，核心拒绝的握手不罚账号就换号。没有策略时握手换号也解除会话粘在失败账号上的绑定（以前只放会话名额，绑定留在失败的账号上，同一会话的新连接每次先试它）。见 CONTRACTS §35。
- **流式专用上游上，非流式客户端在核心收流期间离开照样计费**：codex 账号（含 chat 适配和经 Responses 生图）这类只流式的上游，核心要先把 SSE 读完再拼 JSON 交给非流式客户端；以前客户端在这段时间离开，上游立刻被取消、记录不计费（`continue`、`precharge` 都不生效，§83 起就有）。现在已开始读 2xx 的流就算上游已应答：`continue` 读完、按上游报告的用量计费，`precharge` 按预估计费（CONTRACTS §25.8）。
- 发布了失败策略时插件和核心自己的失败换号、未上报的请求不续粘性会话、WebSocket 首轮参数覆盖失败换号、经代理的账号不在本机解析域名：见升级须知。

### 计费：一条请求一个计价模型，Responses 生图工具的 token 计入本条请求（核心、SDK 平台规则；无迁移）

- **一条请求只按客户请求的模型计价**，预扣和最终扣费都是它；绝不按上游返回的模型名或工具信息取价（CONTRACTS §17.2）。
- **Responses 里生图工具的 token 是这条请求自己的用量**：上游在 `tool_usage.image_gen` 里报的输入、输出加进这条请求的输入、输出，其中的图片 token 记为图片输入 / 图片输出（`img` / `img_o`），按客户请求的模型的价格算（CONTRACTS §118.10）。请求所用模型的价格表达式要按图片价计时，写上 `img` / `img_o`。应答回显的生图模型（例如 Codex 后端的 `gpt-image-2-codex`）不需要价格。
- 同一批里曾加入的“生图部分按另一个模型另计”（附加用量对象形式、按应答回显或默认名 `gpt-image-2` 取价、`additional_unpriced` 异常与控制台警示）在发布前删除（CONTRACTS §120.2）。

### 计费：删除“模型没有配置价格时”设置，没有价格一律拒绝（核心、SDK 设置结构、控制台；无迁移）

- 所有者决定：“删除。不要免费提供。”没有价格的模型一律报错，403 `model_price_not_configured`，没有放行途径：请求的主模型、请求里声明的引用模型都在调度前拒绝（CONTRACTS §17.3）。账号测试不查价格、不计费（所有者：“测试账号还是不要计费吧，放着就行了。”），被测模型有没有价格都可以测。
- `/settings/billing` 的 `missing_price_policy` 整项删除：接口不再返回，`PUT` 时忽略这个字段；插件读到的 `protocol.BillingSettings` 去掉 `MissingPricePolicy`；控制台“系统设置 → 计费”去掉这一项。数据库里已存的值不迁移，读取时忽略，下次保存计费设置时消失。
- 价格为 0 不受影响：照常转发，按 0 计费。
- 结算里“主价格为空即免费”的分支随之删除：带附加用量的记录，主用量的价格表达式在价格历史里找不到时结算失败，不再把主用量当免费。
- 升级须知见上文“升级前要做的”。

### Codex 账号服务 OpenAI 生图接口；同平台适配改为显式声明（核心、SDK 清单与 openai 平台、codex 0.2.0、azure-openai 0.1.0；无迁移）

- **codex 账号能服务 `/v1/images/generations`、`/v1/images/edits`**：核心把生图请求转成带 `image_generation` 工具的 Responses 请求（顶层是驱动工具的对话模型 `gpt-6-luna`，客户端的生图模型在工具里；`size`、`quality`、`background` 另写进一句 `instructions`，Codex 后端只按它定尺寸），应答转回生图接口的 JSON 或事件流（`image_generation.*` / `image_edit.*`），非流式与流式都支持（CONTRACTS §121）。不支持：`n` 大于 1、`response_format: "url"`（400 `unsupported_conversion`），edits 的 multipart（§118.1）。
- **计费与记录**：整条请求（对话部分约 2300 输入 token 加生图工具的 token）都按客户端请求的生图模型（`gpt-image-2`）的价格算；使用记录的上游模型记上游回显的生图模型 `gpt-image-2-codex`，它和驱动模型都不参与计价、不需要价格。成败以上游为准：上游成功完成就是成功，没出图时返回 200 和空的 `data`（流式没有 `completed` 事件），审核拦截的生图项也一样，记录成功、用量照扣、不算账号失败；上游自己报的错误照常处理。
- **管理员要做的**：codex 账号的模型列表加 `gpt-image-2`（新账号默认模型已含它；列表为空的不用加），给 `gpt-image-2` 录表达式价格（CONTRACTS §118.6），建议在“模型的协议限定”里把它限定到两个生图协议。`protocols` 没指定过的 codex 账号升级后自动开放两个生图协议，不想出图的账号在“本平台协议”里取消。账号测试带模型名测 `gpt-image-2` 时，若它已限定到生图协议，会真实出一张图。
- **同平台适配改为显式声明**：账号类型在平台上写了端点子集时，子集以外的端点只有在清单 `adapted` 里列出才经核心转换服务（此前对所有类型自动生效）。第一方插件已补声明：codex 列 chat 与两个生图端点，azure-openai 的“按部署”类型列 `/v1/responses`；行为与之前相同。**第三方插件**若依赖过隐式适配（子集里没有 chat 却服务 chat 之类），升级后那些端点不再服务，要在清单里补 `adapted`。
- 清单新字段：`accountTypes[].platforms[].adapted`；插件协议仍是 2。用量照 Responses 端点自己的规则读（它已经把生图工具的 token 加进来）。
- **模拟上游与 e2e**：mock 的 Responses 对 `image_generation` 工具按 Codex 后端实测的事件序列应答（生图项在前，`image_generation_call.in_progress` / `.generating` / `.completed`，图项带 `action`、`output_format`、`size`、`quality`、`revised_prompt`），提示词带 `MOCK-NO-IMAGE` 时只回文字；新增 AC42（Codex 账号经转换生图，见 `next/deploy/e2e/README.md`）；AC40 的“不服务生图”改为 Azure 部署账号。mock 的 Codex 后端（`/backend-api/codex/responses`）像真实上游一样以 400 `{"detail": ...}` 拒绝没有 `store: false` 或不是流式的请求（此前照收，回归只能靠用例自己查请求体）；AC41 的 codex 用例也检查到达 Codex 后端的请求是 `stream: true`、`store: false`。

### 账号测试按绑定的协议测（核心、SDK 清单与预设、控制台；迁移 0115）

- **测试用模型绑定的协议的真实请求**：OpenAI 预设补了 Responses、Embeddings、生图的最小测试请求，Gemini 预设补了流式生成；只绑了 Responses 或 Embeddings 的模型不再被拿去测 chat 而误报不可用。用这些预设的 openai、gemini、newapi、sub2api、azure-openai 插件随之生效（CONTRACTS §122）。对话测试请求对 OpenAI 拒收 `max_tokens` 的模型（o 系列、gpt-5 及以后，按模型名判断，与 new-api 的渠道测试同法）改写 `max_completion_tokens` 并取 16（推理占用这个上限，与 new-api 相同），其余模型照旧 `max_tokens`。
- **生图只在带了模型名时测**：清单端点新字段 `test`，`openai.json` 的生成图片标 `explicit`（会真的出一张图、花钱），编辑图片标 `never`（要输入图片）。“测试模型”里的单独测试、“测试所选”“测试全部”都带模型名，绑了生图协议的模型照常按生图协议测、真实出图；不带模型名的默认测试（账号列表的“批量测试”、“测试账号”）不会选生图协议。
- 模型在“模型的协议限定”里有条目时按条目里写的协议顺序测；不点名模型时跳过只剩生图协议的模型。
- **没有可测协议的模型不测**：被测模型在这个账号上没有可测的协议（例如只开了编辑图片）、或不点名时所有模型都没有，回 400 `no_testable_protocol` 并记为失败，不再拿默认的对话请求去测。`standard` 库收到协议列表而一个都没有测试请求时同样报错，不退回默认测试。
- 测试结果和账号“最近测试”显示实际测的协议（`protocol`；迁移 0115 加列 `accounts.last_test_protocol`，只加可空列）。

### 账号协议绑定与模型的协议限定，跨平台协议转换改为默认关闭（迁移 0106）

分支 `feat/protocol-binding`，已合并进 `feat/forwarding-v2`（合并提交 `6bef447cf`）。规则见 CONTRACTS §110（原设计稿 `DESIGN-2026-11-17-PROTOCOL-BINDING.md` 已归入）。这一项本身只改了核心和控制台。升级影响见升级须知。

- **本平台协议**（账号字段 `protocols`）：账号编辑页“协议与模型”里可以把账号开放的本平台协议从“全部”改成“指定”，只勾需要的。例如只有 Chat 没有 Responses 的 OpenAI 兼容站点只勾 Chat Completions；不想让 codex 账号接 chat 请求就去掉 Chat Completions；去掉 Responses WebSocket 就关掉 WebSocket。默认“全部”，旧账号行为不变。指定之后，账号类型以后新增的协议不会自动开放。
- **模型的协议限定**（账号字段 `model_protocols`）：选中模型，指定它在哪些协议下提供。被列出的模型只在勾选的协议下提供；没列出的模型在账号开放的全部本平台协议下提供、不做转换。**协议转换也在这里开**：给模型勾上其他平台的协议，这个账号才对这个模型做转换。“其余模型”一行代表所有没单独列出的模型；给它开转换等于恢复升级前的行为，不建议（上游不认识的模型名可能触发故障策略冷却账号）。count_tokens 不单独配置，跟随同族的生成协议（Messages、generateContent）。
- 不受影响：原生请求；同一平台内的转换（codex 账号回答 `/v1/chat/completions`、只有 chat 的 OpenAI 类型回答 `/v1/responses`）；声明了多个平台的账号类型（newapi、sub2api）在这些平台上的请求。
- **全部账号都不提供时返回 404**：分组里提供给请求的账号全部因为“账号未开放该协议”“模型未开启协议转换”“模型在该协议下不提供”被过滤时，请求返回 404（客户端不会当成过载重试），不转换、不发上游、尝试次数为 0。组内冷却中或限时停用的账号按同样的规则判断：其中有一个开了这个协议（或为这个模型开了转换）时，它回来后会服务这个请求，仍按原来的规则返回 503（Anthropic 格式 529）；它们也都没开时照样是 404，不会因为有账号在冷却而变成可重试的错误。这个判断只读调度快照和冷却状态，不查数据库。WebSocket 首轮同样处理；已建立的连接上换成该账号在这个协议下不提供的模型，返回 400，要新建连接。
- **调度记录**：使用记录详情的调度记录多三个原因：`protocol_closed`（账号未开放该协议）、`conversion_not_enabled`（模型未开启协议转换）、`model_protocol_closed`（模型在该协议下不提供），能看到每个账号为什么没被选。这一判断排在模型白名单之前。
- **控制台**：
  - 账号编辑页：“模型配置”改名“协议与模型”，新增“本平台协议”和“模型的协议限定”两张卡；后者有矩阵、列表、JSON 三种视图，可以多选模型一次指定协议。矩阵里没有单独指定的模型，在“其余模型”一行指定了协议之后按那一行显示（标“跟随其余模型”），与网关的判定一致。
  - 账号列表：平台图标按账号实际开放的协议显示，开了转换的带“转”角标，本平台协议被限定的标“部分”。账号详情的“可服务的端点”按实际开放的显示，没开放的置灰。
  - 批量编辑加“本平台协议”“模型的协议限定”两项（替换），只对同一账号类型的账号可用。
  - 分组详情的“端点”改为按成员账号实际开放的协议显示，每个端点带提供它的账号数；原来“经协议转换还可调用”的推算删除。
  - 新建账号选类型时，跨平台的端点标“需在账号上为模型开启”。
- **接口**：账号的 GET / POST / PATCH 和列表带 `protocols`（`string[]` 或 `null`）、`model_protocols`（`[{models, protocols}]`），PATCH 各自整体替换；`GET /accounts/:id` 另带只读的 `served_protocols`（账号实际开放的协议、方式和模型；账号有模型白名单时，白名单里一个模型都不提供的协议不列出），`GET /groups/:id` 另带只读的 `served_protocols`（协议和提供它的账号数）。没有新增批量接口，也没有按协议筛选账号的参数。`GET /me/groups` 的 `served_protocols` 见“控制台与小改动”。
- **迁移 0106**：`accounts` 加 `protocols`（`text[]`，可空，空 = 本平台协议全部开放）和 `model_protocols`（`jsonb`，默认 `[]`）。不回填。
- **性能**：判断只是调度时的内存比较，不增加数据库和 Redis 访问；没有配置的账号只多一次空指针判断。没开转换的账号在转换请求体、下载媒体之前就被过滤，跨平台请求比以前便宜。
- **已知限制**：`/v1/models` 不按协议过滤，客户端可能看到当前协议下调不通的模型；账号列表没有“开放协议”筛选。验收用例 `e2e/ac19_builtin_platforms_test.go` 改成先断言默认 404、在账号上为模型开启转换后断言 200，运行情况见“验证状态”。

### 插件沙箱默认开启 Landlock：插件默认读写不了文件，也连不到不属于它的 unix socket（核心、SDK 清单、网关、控制台；无迁移）

分支 `feat/plugin-sandbox-fs`。契约见 CONTRACTS §43.8（原设计稿 `DESIGN-2026-11-18-PLUGIN-SANDBOX-FS.md` 已归入）。

- **`SUB2API_PLUGIN_LANDLOCK` 在 Linux 上默认开启**（此前默认关闭，只有网关托管的核心由网关打开）。规则集按内核的 Landlock 版本处理它支持的全部限制：文件（含建 socket、fifo、链接、设备节点、跨目录移动、截断、设备 ioctl），内核 6.12 起抽象 unix socket 与给沙箱外进程发信号，7.1 起路径型 unix socket（只放行插件自己的 socket 目录），严格网络下 6.7 起 TCP、7.2 起 UDP（seccomp 之下的第二道）。
- **插件默认没有文件访问**：只放行自己的二进制、go-plugin 的 socket 目录、`/dev/null`、时区文件，获授 `net` 的插件另外能读 CA 证书，关了严格网络（`SUB2API_PLUGIN_STRICT_NETWORK=false`）时还能读 `/etc/resolv.conf`、`/etc/hosts`、`/etc/nsswitch.conf`（此时插件自己解析域名，读不到就解析不了）。去掉了 `/etc/services`、严格网络下的这三个解析文件、`/etc/ca-certificates`、`/dev/urandom`，以及以前放行的工作目录和整个私有运行目录（插件的 `TMPDIR` 不再可写）。同用户的网关管理令牌、其他插件的目录、`/proc` 都读不到（e2e 栈里用探针核对过）。
- **新宿主权限 `fs.data`**（风险中，审查页“读写本插件的数据目录”）：只有获授它的插件才有数据目录（`<SUB2API_PLUGIN_DIR>/<key>/work`，环境变量 `SUB2API_PLUGIN_DATA_DIR`，也是进程的工作目录）；授予或撤销它会重启插件进程。现有插件都不读写文件，没有插件申请它，插件版本都不变。
- **内核不支持某一层时照常启动插件**：核心启动时每层记一条 WARN（缺什么、后果、需要的内核），全部生效时记 INFO；控制台节点页新增“插件沙箱”一列（全部生效 / 缺几层 / 未开启），`GET /nodes` 带 `plugin_sandbox`。
- 网关的 `plugin_landlock_disabled: true` 现在写 `SUB2API_PLUGIN_LANDLOCK=false`（以前只是不写，核心默认开启以后就关不掉了）。
- `next/deploy/ci/sandbox-kernel.sh`：在 QEMU 里用发行版内核包跑沙箱测试，验证本机内核没有的层。

#### 升级须知

- 升级后 Landlock 默认开启。各层需要的内核：文件 5.13，截断 6.2，TCP 6.7，抽象 socket 与信号 6.12，路径型 unix socket 7.1，UDP 7.2；内核还要在 LSM 列表里启用 landlock（`cat /sys/kernel/security/lsm`），容器的 seccomp 配置要放行 `landlock_*` 系统调用（Docker 默认配置放行）。看核心启动日志里的 `plugin sandbox:` 几行或节点页确认实际生效到哪一层。
- 网关托管的节点（线上两节点）2026-10-29 起已经开着 Landlock；这次规则收得更紧（去掉工作目录、`TMPDIR`、DNS 配置文件），插件启动失败或行为异常时，先用 `SUB2API_PLUGIN_LANDLOCK=false`（网关：`plugin_landlock_disabled: true` 或 `core_env`）回到原来的不限制，再报告日志。
- 第三方插件如果读写工作目录、`TMPDIR` 或 `/etc` 下的文件：在清单的 `hostPermissions` 加 `fs.data`、只用 `SUB2API_PLUGIN_DATA_DIR` 下的路径，升版本后重新上传，由管理员同意（中风险，不会自动授予）。插件必须静态链接（`CGO_ENABLED=0`，`sub2api-plugin build` 默认如此）。

### 插件联网：管理员可以指定插件能访问、不能访问的域名（无迁移；默认行为不变）

分支 `feat/fv2-egress`。契约见 CONTRACTS §113（原设计稿 `DESIGN-2026-11-18-PLUGIN-NETWORK-ACCESS.md` 已归入）。

- **新设置“系统设置 → 运行环境 → 插件联网”**：所有域名的默认设置二选一。“允许所有域名”（默认）下维护一张“已屏蔽的域名”，“屏蔽所有域名”下维护一张“已允许的域名”；列出的域名连同它的子域名生效，两张表分开保存，切换模式不会丢。添加对话框可以一次填多个，或批量粘贴（每行一个），格式不对的行逐行提示。保存后各节点对新连接立即生效（漏收广播的节点最多 10 秒），已建立的连接不断开。接口 `GET/PUT /settings/plugin-egress`（`settings:read` / `settings:manage`），每次保存记审计 `settings.plugin_egress.update`。
- **只收紧，不放宽**：插件仍须持有 `net` 授权；插件详情“外部访问”里设为“仅白名单”的插件仍只能访问它获批的域名，管理员的允许列表不会把别的域名加给它。被拒的连接和 DNS 查询照常记在插件的外部访问日志里，结果“已拒绝”，原因写明是被屏蔽还是不在允许列表里。
- **管插件经核心发出的全部网络**（所有者决定“插件的所有网络都通过核心发出，这时候来进行域名限制”，CONTRACTS §113.3）：插件自己的连接（出口隧道：Webhook、SMTP、审核渠道等），以及核心替插件发出的请求——转发（含 WebSocket 握手）、取回（含任务轮询和 codex 带代理票据的授权请求）、`SendAccountRequest`、配额查询、凭证续期、账号测试、拉取模型列表。目标主机先过清单与账号地址的规则（§112.17），再过这项设置，两道都过才发。被拒的转发什么都不发出、换下一个账号、不罚账号（原因 `upstream_host_blocked`），所有账号都被拒时客户端得到 `no_available_account`（不含主机名）；取回和 `SendAccountRequest` 回 `PERMISSION_DENIED`；配额与续期的插件看到传输错误；账号测试、模型列表显示原因。每个被拒的请求记在该插件“外部访问”的明细里（结果“已拒绝”，协议 `https`/`http`）。判断与隧道同一份缓存，请求路径上不读数据库。
- 列表按规范写法匹配：请求的主机先按保存列表时的规则规范化再比较，国际化域名的 Unicode 写法、IPv6 的非规范写法（如 `[2001:db8:0:0::1]`）、IPv4 映射的 IPv6（如 `::ffff:93.184.216.34`，列表里也按它的 IPv4 保存）不再绕过屏蔽列表，也不再在“屏蔽所有域名”下被误拒（CONTRACTS §113.2）。
- 控制台：说明文字改为覆盖两条路；切换到“屏蔽所有域名”前要确认，选中时显示警告：允许列表里没有的上游域名对应的平台请求会全部被拒。
- 以前没有全局的插件联网设置，按插件的出口策略（`allow_all` / `allowlist`）保持原样，没有要迁移的旧选项。升级要做的见升级须知。
- e2e AC37 覆盖屏蔽列表、允许列表对 guard webhook 的效果与出口日志里的拒绝原因，以及对经网关的上游请求（anthropic 账号的 `base_url`）的效果（CONTRACTS §113.5）。

### 插件包不再依赖主节点：每个节点留一份，缺包时向任一持有者取（网关；核心只改错误文案；无迁移）

见 CONTRACTS §114（原设计稿 `DESIGN-2026-11-18-PLUGIN-PACKAGE-ANY-NODE.md` 已归入）。

- 上传、市场安装、内置插件导入只把包存在接到请求的那个节点，不再推给主节点；主节点宕机时，在其他节点上传、安装、升级插件照常进行。
- 节点缺包（新节点、丢了缓存的节点、主节点自己）时，逐个问其他启用的节点，心跳新鲜的先问、不新鲜的后问（心跳只排顺序，不排除节点：集群冷启动、从节点加入时持有包的节点心跳可能还没写或已过期），第一个给出摘要正确的包的节点胜出；摘要不符的字节被拒，继续问下一个。主节点不再特殊，`set-primary` 与插件包无关。
- 持有某个包的节点都连不上时装不了：控制台 `package_gone` 的文案改为“没有能连上的节点持有这个安装包”，节点加载失败的错误里逐个写明每个节点的结果（没有这个包，或连不上及原因）。
- 本机自己失败的取包（本机节点目录还不认识对方而拒绝、取不到本机节点凭据、请求已取消）不算“连不上”，管理 socket 回 502、核心按一般错误处理，不再报成包不存在、把人引去重新上传。
- 删除节点间插件包上传（`PUT /internal/plugin-blobs/`、范围 `plugin-upload`、每节点 2 个并发上传的限制）。`plugin_store_max_bytes` 总量上限保留。
- 升级要换网关二进制，滚动更新期间不要上传插件（见升级须知）。

### 授权请求走账号表单选的代理：代理票据（核心、SDK、UI 3.20、codex 0.2.0；无迁移）

所有者要求“账号授权时的第一次换令牌不走代理：修复bug”，粘贴的代理串也要支持。规则见 CONTRACTS §117（原设计稿 `DESIGN-2026-11-18-ACCOUNT-PROXY-TICKET.md` 已归入）。

- **修复**：codex 的设备码申请、轮询和两种登录的换令牌以前由插件直连 OpenAI，从服务器本机 IP 出去，账号表单上选的代理不起作用。现在由核心经表单选的代理发出（已有代理、粘贴的代理串、不用代理三种都支持），开始、每次轮询和换令牌都按表单当时的代理选择发出；发给 OpenAI 的方法、路径、请求体不变，请求头除 `User-Agent` 里的插件版本（`sup2api-codex/0.2.0`）外不变。账号建好后的上游、刷新和重置次数本来就走账号代理（codex、vertex 已核对），不变。
- **核心**：新接口 `POST /account-types/:plugin_key/:type/proxy-ticket`（`account:create` 或 `account:update`）：与“拉取模型列表”同一段代码检查代理选择，加密成只有核心能解开的票据；粘贴的代理串只解析使用，不建代理记录，不进日志和审计。插件路由调用（有登录用户的）带执行令牌，插件在路由里可以 `Fetch`，但必须带票据、只能到清单 `externalServices`；票据只对发它的管理员和这个插件有效，每次使用按该管理员当时的权限复查。
- **@sub2api/ui、@sub2api/host、@sub2api/vite-preset 3.20**：原生账号表单多一个 prop `proxyTicket`（类型 `ProxyTicketSource`），按表单当前的代理选择要一张票据。只加不改；用到的插件声明 `hostUICompat: "^3.20"`。
- **codex 0.2.0**：清单去掉 `net`，插件不再联网；开始路由要 `proxy_ticket`；请求没有发出时会话保留（开始、换令牌回 400 `proxy_refused`，轮询回带原因的 `pending`），代理改好后接着完成。进行中的授权在升级后要重新开始。
- **e2e AC38**：三种代理选择下 codex 设备码登录的全部请求经代理（或直连）到达 mock 扮演的 `auth.openai.com`，粘贴的代理串不留代理记录，令牌建成的账号能经网关用并计费；Sign in with Codex 的换令牌经代理。mock 为此新增授权服务器的三个接口和 HTTPS 的 `CONNECT` 代理（以前 https 地址经代理到不了 mock），e2e 网络给 mock 加别名 `auth.openai.com`。

### codex：上游会话 id 以账号 id 加盐；User-Agent 与 originator 可自定义（codex 0.2.0；无迁移）

审计结论，所有者决定会话 id“加上盐进行适配”、“直接根据账号的 id 来做盐”，以及 User-Agent / originator“账号上可以自定义，然后插件的设置中也可以自定义”。规则见 [PLUGIN-CODEX.md](next/docs/PLUGIN-CODEX.md) 第 20 节。

- **会话 id 以账号 id 加盐**：发给上游的 `session_id` / `conversation_id` 改为 `sha256("<账号 id>:<api_key_id>:<prompt_cache_key>")` 排成的 UUID，账号 id 是核心里的账号编号，不发给上游。**升级后每个会话的上游 session 变一次**，上游提示缓存的落点重来一次；标识随账号不同，同一会话换到另一个 ChatGPT 账号时也会变。
- **User-Agent 与 originator 可自定义**：账号编辑页 codex 表单新增“客户端标识”两个输入框，插件设置新增同名两项；取值为账号 → 插件设置 → 内置（`sup2api-codex/<版本>`、`sup2api`），留空沿用上一级。用于这个账号发往 OpenAI 的全部请求：转发（HTTP、WebSocket）、账号测试、令牌刷新、重置次数，以及授权（设备码申请、轮询、换令牌）——授权时账号还没保存，每次调用都带上表单此刻填的值。默认值不变，不设就与以前一样。
- **凭证的 `expires_at` 写成数字时也要是非负整数**：手工粘贴的凭证里 `"expires_at": -1`、`1.5` 这类数字以前直接保存（写成字符串 `"-1"` 却会被拒），现在同样以 `expires_at`/`pattern` 拒绝。
- **`instructions: null` 按缺省处理**：Responses 请求体里显式写 `"instructions": null` 时，与没写一样补成空串再发给 Codex 后端（以前原样发 `null`），与旧版后端一致。

### 删除 Claude OAuth 插件及两种账号类型（迁移 0111）

所有者决定整个删除（原话“删除掉！”），不留兼容。线上没有安装这个插件，也没有这两种类型的账号。规则见 CONTRACTS §116。

- 插件 `claude_oauth`（`next/plugins/claude-oauth`）与账号类型 `claude_oauth`（Claude OAuth）、`claude_setup_token`（Claude Setup Token）删除，市场里不再有它；核心里写死的 Claude OAuth 余额查询一并删除。平台插件从十个变成九个。
- 插件键 `claude_oauth` 列入已删除插件键：任何来源、任何签名的包都不能再安装，返回 403 `plugin_key_reserved`（已签名的 0.3.0 包同样被拒）。
- **迁移 0111**（`0111_drop_claude_oauth_plugin.sql`）：装过它的库（例如测试实例）像带 purge 的卸载那样删除插件行（连同版本、发布状态、宿主权限授予）、它的权限 `claude_oauth:manage` 与授予、出网域名、任务，键记入 `plugin_key_retirements`；没有它的库什么都不变，可以重跑。这两种类型的账号、使用记录、账本保留，控制台显示为插件已卸载，由管理员删除。
- 删掉它之后没有使用者、暂时保留的通用能力（账号余额、额度主动查询）见 CONTRACTS §116.3。
- e2e：AC30 的平台插件矩阵变成九个插件。删除后没有重跑 e2e。

### 云厂商上游：Azure OpenAI、Vertex AI、AWS Bedrock 三个新插件，OpenAI 账号可填组织与项目（核心加响应流格式；无迁移）

分支 `feat/cloud-providers`，已在 develop 上，三个插件都已按转发 V2 改写，签名由插件自己做。**没有真实云账号，三家的行为都只对文档、黄金样例和模拟上游验证过**（原设计稿 `DESIGN-2026-11-17-CLOUD-PROVIDERS.md` 已归入契约与下方插件文档）；填法与已知限制见 [PLUGIN-CLOUD-PROVIDERS.md](next/docs/PLUGIN-CLOUD-PROVIDERS.md)。三个插件都是市场插件，不内置，线上从未发布过。

- **openai**：API Key 账号“高级（可选）”里新增组织 ID、项目 ID，填了就以 `OpenAI-Organization`、`OpenAI-Project` 发送并覆盖客户端自己带的；留空时行为不变。
- **azure_openai**（用 `standard` 库的代码插件）：Azure OpenAI 资源地址加 API Key（`api-key` 头）。两种类型：v1 接口（chat、responses、embeddings）和按部署的经典接口（chat、embeddings，带 `api-version`；`/v1/responses` 请求由核心转成 chat）。错误分类与 OpenAI 账号相同（openai 预设的策略）。部署不存在（404 `DeploymentNotFound`）默认原样回给客户端；要换到下一个账号，由管理员在「调度策略」的失败处理里加一条自动重试规则（来源：上游 HTTP 响应；错误码 `404`；关键词 `DeploymentNotFound`、`model_not_found`，一行一个），不配账号规则，账号不受惩罚。上游模型就是部署名，用账号的模型映射对应。客户端的 `OpenAI-Organization` / `OpenAI-Project` 和请求体里的 `service_tier`、`safety_identifier` 不转给 Azure。粘贴带 deployments、chat/completions 或 api-version 的请求地址会在保存时报错。不支持 Entra ID 令牌。
  - **顺序变化**：这两个过滤字段现在在插件里、排在账号参数覆盖之后删除。运营方在 Azure 账号的参数覆盖里写这两个字段之一时，以前发给上游，现在被删掉。
- **vertex**：Vertex AI 上的 Gemini（generateContent、streamGenerateContent、countTokens）。三种鉴权：服务账号 JSON、用户凭证 JSON（`gcloud auth application-default login`）、API Key。访问令牌由核心换取并自动续期（CONTRACTS §48），插件自身不联网。服务账号 JWT 用 `github.com/golang-jwt/jwt/v5` 签名，凭证文件由插件自己解析（Google 的库没有只签断言、不发请求的公开接口，能单独签名的 `golang.org/x/oauth2/jws` 标着 Deprecated）；`token_uri` 必须是 Google 的令牌地址，按解析后生效的值判断。不支持 Vertex 上的 Claude。
  区域填多区域 `us`、`eu` 时请求发往 `aiplatform.us.rep.googleapis.com`、`aiplatform.eu.rep.googleapis.com`（Google 的多区域端点），其余区域发往 `<区域>-aiplatform.googleapis.com`（此前多区域也按后者拼，这样的主机不存在，请求连不上）。
- **bedrock**：只服务 anthropic 平台，Claude 走 InvokeModel / InvokeModelWithResponseStream。客户端用 OpenAI 协议（chat、responses）访问时由核心先转换成 Messages 请求，走同一条路（这是跨平台转换，要在 Bedrock 账号上为模型开启）；Bedrock 自己的 OpenAI 兼容接口（`/openai/v1`）没有接，Claude 以外的 Bedrock 模型这一版不支持。三种鉴权：Bedrock API Key、长期 Access Key、临时凭证（后两种由插件用 `sdk/reqsign` 做 SigV4 签名；都不自动续期）。新建账号时预填“Anthropic 模型名 → Bedrock 模型 ID”的映射（ID 按 2026-11-17 的 AWS 模型卡片，含 Fable 5.2、Opus / Sonnet / Haiku 5.5，不含 AWS 已停止服务的 Sonnet 4 和 Opus 4），可选跨区域推理前缀（us、eu、apac、jp、au、in、global）；按 AWS 模型卡片，现行的 Claude 模型几乎都只能经推理配置调用，所以前缀默认是 `global`（预填模型里只有 Opus 4.1 没有全球配置，它的映射直接写 `us.` 开头的 ID），要把请求留在某个地域内就改选地域前缀。账号测试的默认模型是 Haiku 4.5 的全球推理配置。中国区（`cn-*`）和隔离分区的区域在保存时被拒绝。请求体的处理（`internal/bedrock` 的 `body.go`、`beta.go`、`sanitize.go`、`upstream.go`）：
  - 顶层总是删除 `model`、`stream`、`metadata`、`provider`、`service_tier`、`inference_geo`、`speed`（后三项选的是 Anthropic 自己的服务等级、数据驻留和快速模式，Bedrock 没有，地域由推理配置决定），设上 Bedrock 要求的 `anthropic_version`。顶层的 `output_config`、`output_format` 保留（旧版会删）。
  - 这些删除都在插件里、在运营方的参数覆盖之后：运营方在参数覆盖里写这些字段会被删掉。develop 上的 bedrock 0.1.0 也是由插件的补丁在参数覆盖之后删（当时只删 `model`、`stream`、`metadata`、`provider`），顺序没有变，删除的字段多了 `service_tier`、`inference_geo`、`speed`。
  - `anthropic_beta`：取客户端 `anthropic-beta` 头和请求体里要的功能，白名单 15 项（Bedrock 另有名字的改名，不支持的丢掉），再按工具自动加：computer use 工具加对应的 `computer-use-2025-01-24` / `computer-use-2025-11-24`，tool search 工具（在有 tool search 的模型上）、带 `input_examples` 或允许 code execution 调用的工具加 `tool-search-tool-2025-10-19`，有它时同时带 `tool-examples-2025-10-29`。没有对应功能的 `context_management`、`fallback_credit_token` 删除；`fallbacks` 一律删除（Bedrock 没有服务端拒答后备，Claude Code、SDK 默认带的 `"fallbacks":"default"` 不删会让每个请求 400，与旧版相同）。
  - 清洗 Claude Code 写在请求体深处、Bedrock 不接受的字段：工具定义的 `custom`；`cache_control` 的 `scope` 总是删，`ttl` 只在认出模型版本时按模型删（低于 4.5 的删，4.5 及以上只删 `5m`、`1h` 以外的值），**认不出模型版本时 `ttl` 原样保留**（删掉会把一小时缓存静默变成五分钟）；工具调用 ID 的非法字符；模型不接受的 thinking 设置。不用再在参数覆盖里手工删。
  - 是否流式只看请求的 `meta.stream`（客户端的选择），不看请求体里的 `stream`：运营方的参数覆盖给非流式请求加 `stream: true` 不会把它变成 InvokeModelWithResponseStream。
  - Access Key、API Key 账号上去掉 `x-amz-security-token`（`RemoveHeader`）：运营方经请求头覆盖加的这个头不再发给 AWS（否则签名校验失败）；临时凭证账号照常带。
  - 以上都没有用真实账号验证过。
- **核心：响应流格式**（CONTRACTS §109）：插件构造的上游请求可以声明响应流的格式（`response_stream`，现有 `aws-eventstream-chunk`，核心解码成 SSE 后照常中继、计量、转换）。核心不认识的格式、以及 WebSocket 轮次上给了格式时，这次尝试换号、不发请求。签名由插件用新包 `next/sdk/reqsign` 自己做；event stream 的编解码在新包 `next/sdk/awseventstream`。两个包用 AWS 的官方库（`aws-sdk-go-v2` 的 `aws/signer/v4`、`aws/protocol/eventstream`；只用这两个包，不用服务客户端，请求仍经核心、经账号代理发出）。event stream 里带同名头的消息按帧损坏处理。
- **核心：保存账号后立即续期到期的凭证**（CONTRACTS §48.3）：新建账号或修改凭证后，类型支持自动续期且凭证已到期时，后台马上续一次，不用等 5 分钟一轮的扫描。Vertex 账号保存后几秒内可用；其他账号类型（凭证没到期）不受影响。
- **核心**：`azure_openai`、`bedrock`、`vertex` 加入保留的第一方插件键（没有官方签名的手动上传不能占用）。
- **SDK**：新包 `next/sdk/pluginsdk/accountform`（自带账号表单的插件解码、校验、归一化的公共部分，vertex、bedrock 在用）。
- **模拟上游**新增 Azure（v1 与按部署）、Bedrock InvokeModel（含 event stream 和 SigV4 校验；凭证范围的服务名必须是 `bedrock`、区域必须是主机名 `bedrock-runtime.<区域>.amazonaws.com` 里的区域，与真实上游一样回 403 `InvalidSignatureException`）、Vertex 的路径；新增验收 `e2e/ac29_azure_test.go`（运行情况见“验证状态”）。Vertex、Bedrock 没有 docker e2e。新表单没有做过控制台界面走查。

### 上游站点插件：newapi、sub2api、typesafe（首发 0.1.0，内置、只安装；无核心迁移）

分支 `feat/upstream-plugins`。三个插件都**只对文档、单元测试、合规套件、黄金样例和模拟上游验证过，没有接过真实站点或真实 TypeSafe 账号**。契约见 CONTRACTS §119，填法见 [PLUGIN-NEWAPI.md](next/docs/PLUGIN-NEWAPI.md)、[PLUGIN-SUB2API.md](next/docs/PLUGIN-SUB2API.md)、[PLUGIN-TYPESAFE.md](next/docs/PLUGIN-TYPESAFE.md)。

- **newapi**：New API 站点的 Key（站点地址加 Key），一个账号同时服务 openai、anthropic、gemini，以及 typesafe 插件启用时的 typesafe 平台；同协议原样转发、各协议用官方鉴权头（Gemini 只用 `x-goog-api-key`）；Gemini `countTokens` 不转发，由核心本地估算；Responses WebSocket 和 Anthropic `count_tokens` 照转（以 touwaeriol/new-api 的 `codingplus` 分支为准，上游 New API 没有这两条，接那类站点要用协议绑定关掉）。余额读 `/api/usage/token/`，显示站点的额度点数本身，没有单位（令牌限额、取用户额度、不限三种）。
- **sub2api**：另一个 Sub2API 站点（旧版或 sub2api-next）的 Key，服务 openai、anthropic、gemini，同协议原样转发；余额读站点的 `/v1/usage`（`remaining`、`balance`、`quota.remaining` 依次取，单位是 `unit` 原样，旧版订阅分组没配限额（`subscription` 存在且 `remaining` 为 `-1`）时为不限（钱包余额恰好是 `-1` 照数字显示），`isValid: false` 为认证被拒）。上游 Key 能用哪些协议看它在站点上的分组，用协议绑定收窄。
- **typesafe**：新平台 `typesafe` 与端点 `POST /v1/systemone`（TypeSafe 的 Jev 接口，只有非流式），请求原样转给官方地址（可在有权限时改地址），危险区两个请求头透传，用量读 `usage.input_tokens`。价格由管理员录（参考输入 $0.042 / 百万 token，输出 0）；没有余额接口。
- 三个插件都不申请 `net`、`fs.data`：请求由核心发出，在默认开启的文件沙箱下运行。
- **模拟上游与 e2e**：mock 新增两个站点的余额接口、OpenAI 生图接口、TypeSafe 主机名下的模型列表（`api.typesafe.ai` 加进 e2e 网络别名）；AC30 加 newapi、sub2api、typesafe 三行和 New API 账号转发 Jev，新增 AC39（账号余额）、AC40（OpenAI 生图）、AC41（Responses 生图工具的 token 计入请求模型，一条记录、一笔扣费、没有另计分项）；mock 的 Responses 对 `image_generation` 工具回 `tools`（模型 `gpt-image-2-codex`）与 `tool_usage.image_gen`。

### 账号余额接通（核心；迁移 0113、0114）

- 账号余额显示上游返回的数字和单位原文，不做任何单位或汇率换算（2026-11-18 所有者决定，CONTRACTS §52）；上游没给单位时只显示数字，核心不再要求单位是三位大写币种代码。New API 插件余额只请求 `/api/usage/token/`，显示站点的额度点数。Sub2API 插件余额的单位取上游 `unit` 原文，没有时不带单位。
- 声明了余额的账号类型由插件描述查询（`BuildBalanceRequest` / `ParseBalanceResponse`）、核心经账号代理发出：每个目标先过清单主机规则与插件联网（有一个被拒就一个都不发），不跟随重定向。控制台手动刷新（`GET /accounts/:id/balance?force=true`），集群任务 `core.account.balance_sweep` 每分钟按各类型的 `updateInterval` 读到期的账号（启用且可调度的和从没读过的；停用的（不论调度开关）和关了调度的只在手动刷新时读）。额度的定时刷新同样只刷新启用且可调度的账号：以前两者都只看调度开关，停用而调度开关仍开着的账号（`PATCH status` 不动调度开关）照样每个周期向上游查询。**只显示，不停用账号、不影响调度、不告警。**
- 改账号的 Key、设置或代理时正在进行的余额查询（定时任务或另一个节点的手动刷新）用的是旧凭证，结果不再写库；查询结果提交后只删缓存键，由下次读取从库回填，账号行锁住期间不再等 Redis：以前它在修改删掉快照之后写回，旧 Key 的余额当成新 Key 的显示到下一个周期（CONTRACTS §52.3）。
- 控制台余额格显示未查询、金额、不限、查询失败（带上次的金额）；余额显示为“数字 + 单位”（如 `7.5 USD`、`1,250,000`），不再显示货币符号；前端余额刷新不再有 2 秒冷却。
- 迁移 0113：`account_balances.updated_at` 可空、加 `unlimited`、删 `source`。清单 `accountTypes[].balance.currency` 删除（见升级须知）。迁移 0114：`account_balances.currency` 从 `VARCHAR(3)` 改为 `text`。
- 账号测试按账号的协议绑定把开放的协议按顺序传给插件（`BuildTestRequestRequest.protocols`），只开放了某些协议的账号测的是它真正服务的协议。

### OpenAI 生图（核心、openai 0.5.0；迁移 0112）

- 内置 openai 平台新增 `POST /v1/images/generations`、`POST /v1/images/edits`（协议 `openai.images`、`openai.images_edit`）。**只收 JSON 请求体**，表单上传（multipart）形式在网关回 400 `request body is not valid JSON`、留一条免费记录，暂不支持。OpenAI API Key 账号可转发；azure_openai 的账号不服务这两个端点（codex 账号经核心转换服务，见上面“Codex 账号服务 OpenAI 生图接口”一节）。
- 用量记录图片输入 / 输出 token（迁移 0112，`usage_logs` 两列，`/usage` 列表与详情返回），价格表达式变量 `img`、`img_o` 生效：用到时从 `p`、`c` 里扣出，没用到时按文字价算，不会免费也不会重复计。控制台用量详情显示图片 token 行，价格试算可填 `img`、`img_o`。
- 没有价格的生图模型回 403 `model_price_not_configured`（缺价一律报错，CONTRACTS §17.3）；参考价见 CONTRACTS §118.6，models.dev 同步的生图价只有文字价，会少收。
- openai 插件默认模型加 gpt-image-2、gpt-image-1.5、gpt-image-1-mini。已经手工指定过协议的 OpenAI 账号升级后要手动勾选两个生图协议。
- Responses（含 WebSocket）请求使用 `image_generation` 工具时，工具的 token（`tool_usage.image_gen`）计入这条请求的用量，按客户请求的模型计价（见上文“计费：一条请求一个计价模型”，CONTRACTS §118.10）。ChatGPT（Codex 登录）账号经 Responses 的生图工具可以生图（2026-11-18 在设备码账号上实测）。

### 控制台与小改动（无迁移）

- 提交插件变更时，若另一项集群变更（插件变更或核心升级计划）正在提交，返回 409 的错误码从 `conflict` 改为专用的 `cluster_change_busy`（信息不变），控制台显示本地化的“请稍后重试”；e2e 上传插件按这个错误码重试，不再看信息里有没有 retry。上传时同一插件的首次上传恰好与另一处（某节点首次安装内置插件，它不取集群变更锁）同时建插件行的 409（`the plugin is being uploaded concurrently; retry`）也改用 `cluster_change_busy`，同样稍后重试即可。“核心升级进行中或已暂停”仍是 `conflict`。
- `GET /me/groups` 每行带 `served_protocols`（`[{protocol}]`，与分组详情同一计算，不带账号数，整页一次查询）。密钥页的手动配置说明和密钥编辑窗口里的分组说明改按它列端点，与分组详情一致，不再列出账号没开放、实际会 404 的端点。
- **网关设置读出来原样保存不再 409**（分支 `feat/fv2-rdfix`，真实数据测试发现）：发布了失败策略后，`PUT /settings/gateway` 带着与当前值相同的 `max_attempts`（例如把 GET 的结果原样写回）照常保存；改成别的值仍返回 409 `managed by settings/failure-policy`（CONTRACTS §58、§14.4）。控制台的网关设置页本来就不提交这个字段，不受影响。
- **账号测试不指定模型时用账号自己的模型**：以前一律交给插件选默认模型（Anthropic API Key 是 `claude-haiku-4-5`），账号的模型列表里没有它时测试必然失败。现在账号有模型列表时测列表里第一个，没有列表但有模型映射时测映射里按字典序最小的请求模型（再经映射），两者都没有才由插件选（CONTRACTS §15.9）。账号列表的“测试”、批量测试和模型测试对话框里的“用默认模型测试”都按这个规则；对话框里这个按钮改名“用默认模型测试”。
- **使用记录详情重新逐条显示另算的分项**：计费详情里列出 `billing_detail.additional`（如请求里声明的 advisor 顾问模型）和 `billing_detail.replacement` 的每一项：种类（替代计费项按尝试轮次显示“第 N 轮”）、模型、该项的 token 用量、它自己的计算公式和金额；免费项标“免费”并显示原因。主用量公式以主用量自己的金额结尾，下面一行“主用量小计 + 各项 = 合计”；为此核心在有附加用量的记录明细里另存主用量的 `primary_cost`、`primary_list_cost`、`primary_total_cost`（只是把算出来的数存下，金额不变；之前结算的记录没有，详情里主用量公式只显示算式，CONTRACTS §120.3）。主用量被替代计费用量替换时不再画出“$0 × 0”的主用量公式。数据一直在记录里，之前随“生图另计价”一起删掉了这块显示；没有分项的记录不显示。
- **`/me/usage` 不再露出分项背后的全局价**：分项按分组自定义价格计价时，它明细里的 `detail.inputs.pricing.base`（全局价表达式与哈希）现在和顶层的一样在普通用户的使用记录详情里删去。
- **用 http 打开控制台时“系统 → 升级”页不再空白**：页面用了只在 HTTPS / localhost 下才有的 `crypto.randomUUID`。升级页和余额调整的幂等键改用 `@sub2api/ui` 已有的 `createItemId`（`crypto.getRandomValues`，非安全上下文可用），eslint 禁止再直接用 `crypto.randomUUID`。
- **本地构建镜像不再带进旧的界面产物**：`next/Dockerfile.dockerignore` 原来排除的 `web/dist` 不是任何产物目录，开发机上 `npm run build` 留下的 `server/web/dist/assets/` 和插件 `ui/native/dist/` 旧文件会随构建上下文进镜像和插件包；现在排除这两处，由镜像的 ui 阶段重新构建。CI 与发布用干净检出，不受影响。

### 插件作者须知：SDK、清单与 proto 的变化

插件线协议 2、Host API 10。删除的字段编号和名字都写进 `reserved`，不复用（照 §91.3、§117.4 的先例）。

- **删除**：`PlatformService.BuildUpstreamRequest`（声明字段加补丁）、`ExtractUsage`、`ParseTaskSubmission` 作为核心调用、`Poll`、`BuildReconcileRequest` / `ParseReconcileResponse`；`HostService.ForwardUpstream`、`RecordUsage`、`ReserveAndWatch`、`ReportTaskProgress`；`RequestSigning`（核心签名）；清单的 `runtime: "none"`、`accountTypes[].upstream`、`requestFields`、`request.maxBodyBytes`，能力 `platform.execute.v1`、`platform.poll.v1`；SDK 的 `SetPatch` / `DeletePatch`、`WithMaxRecvMsgSize`；`sdk/upstream`、`sdk/platforms/upstream`。
- **新的写法**：实现 `UpstreamBuilder.BuildUpstream`，让 `Execute` 是 `pluginsdk.ExecuteDefault`。插件拿到完整请求体（转换、模型映射、参数覆盖之后），用 `NewUpstream` 构造最终请求（`Header` 权威、`DefaultHeader` 默认），经 `Relay` / `RelayAndWait` 交给核心（主机必须是清单 `externalServices` 或本账号的上游地址，不许设 `Host`；`RemoveHeader` 表示不发某个头，CONTRACTS §112.17）；辅助请求用 `Fetch`（主机规则同上，`manifest.UpstreamHostAllowed`；不限次数和大小，`FetchLimit`、`FetchResponseLimit` 已删除）；用量与任务只在返回值里（`ReportHostUsage`、`ReportUsage`、`ReportTask`、`ReportClassification`）；任务观察实现 `TaskMonitor.Monitor`，结果是返回值。签名用 `sdk/reqsign` 自己签；改请求体只用 `sdk/pluginsdk/jsonedit`；不开套接字、不用厂商 SDK 客户端、不重试。
- API Key 加基础地址的账号类型用新库 `sdk/pluginsdk/standard` 和预设 `providers/{openai,anthropic,gemini}.APIKey`；原声明式引擎的 1498 条黄金样例冻结在 `standard/goldentest`。
- **余额与多平台组合**（上游插件一批）：新增可选接口 `pluginsdk.BalanceReader`；`standard` 库加 `Merge`（几份预设合成一个账号类型）、路由级 `Auth` / `Classify`、`Type.Tests`（按账号的协议选测试请求）、`Type.Balance`（余额请求与读法，带 `BalanceFailure` 与 `Micros(number string) (int64, bool)` 两个辅助）；`pluginsdktest.Harness.Balance` 不要求币种；新预设 `providers/typesafe`（平台定义的唯一来源 `Platform()`）。合规套件新增规则 `12_balance` 和 `Plugin.Platforms`（别的插件声明的平台）。
- 一致性套件 `sdk/pluginsdk/pluginsdktest/conformance`（11 条检查，上游插件一批加第 12 条余额），十一个平台插件都调用它；`Plugin.Manifest` 必填（交给插件的客户端请求头从清单读），`Plugin.PassHeaders` 删除；每个协议的流式 / 非流式形式由套件从端点定义读出，插件不能声明自己不服务某种形式；WebSocket 协议只归第 11 条。只有 bedrock 有两处例外（InvokeModel 按地址选流式、不收 `anthropic-beta` 头）。
- 假宿主 `pluginsdktest`：`Harness.Execute` / `Harness.Monitor`，`FakeHost.Begin` / `BeginMonitor`；取回的主机按 `FakeHost.Manifest`（`Start` 时取 `Options.Manifest`，同一份清单也经 `pluginsdk.WithManifest` 交给插件）判断，不再默认放行所有主机；和宿主一样不限请求体、不数取回、不截回答，`Monitor` 的终态要有一次完整成功的取回。`MaxBodyBytes` 删除。假宿主对中继也执行主机规则（以前只管取回），测试里没给清单或指向 `127.0.0.1` 的假上游要设 `FakeHost.Manifest` / `ExternalServices`；`standardtest.Run` 回放黄金样例时同样检查主机。
- 清单：账号类型写 `"passHeaders": []` 表示不交给插件任何客户端请求头（以前空列表会回落到平台的列表）；没写仍取平台的。跨插件事实的判断统一为 `AccountPlatform.ServesPluginFacts`，内置平台不参与。没有使用者的 `TransportHTTP`、`TransportWebSocket` 删除。声明账号类型只需宿主授权 `platform.register`（§124 删除了 `accounts.credentials`、`accounts.read`，清单写着它们的包按旧契约被拒）；请求能发往的账号地址只认清单的 `upstreamFields`（原来声明式类型自动得到 `base_url`）。**每个账号类型都必须写 `upstreamFields`**（没有运营方填的地址写 `[]`），没写的清单检查报 `accountTypes[i].upstreamFields` 的 `required`；没写时把 `base_url` 和 `guardedSettings` 的字段当作地址、没有 `guardedSettings` 就算可自定义上游的旧规则删除（`manifest.AccountType.AddressFields` 一并删除，判断地址是否改动、能否自定义上游、请求能发往哪里都只看 `upstreamFields`）。缺这个键是普通的字段错误，不算旧契约标志，不报 `outdated_contract`（CONTRACTS §21.3、§112.12）。全部第一方插件本来就声明了，不受影响。`manifest.AccountType.PassHeaders`（为已删的上游模板 `{client_header.<名>}` 服务）删除，客户端请求头按平台逐个读 `AccountPlatform.ClientHeaders`。
- **清单的 `usageMaxBytes` 删除**（端点读用量的观察的字节预算，没有插件声明过它）：观察总是整份。旧清单写着它时的表现见升级须知。
- `standard` 库：`Type.PassHeaders`、`PlatformPassHeaders`、`Auth.Query`、`Route.Method` 删除（核心已按清单过滤客户端头，库把交来的都写成默认头；HTTP 路由一律 POST）；`Route.Edit` 改为 `func(*jsonedit.Doc, *Request)`，和过滤字段在同一次改写里；预设不再带过滤字段（azure_openai 自己写）；流式判断用 `Request.Stream`（`pluginsdk.RequestStream`：`meta.stream` 或请求体的 `stream` 为真），只流式类型的非流式请求也会加 `include_usage`；黄金样例用 `standardtest.Run(t, plugin, manifestPath, p)` 回放。`pluginsdk.WebSocketURL` 是 http 地址换成 ws 地址的唯一实现（codex 和 `standard` 库共用）。
- 账号表单辅助：`accountform.DecodeForm` 拒绝不是 JSON 对象的凭证或设置时错误码由 `invalid` 改为 `invalid_json`，与 `apikey.Spec` 相同（bedrock、vertex 随之变化）。`apikey.Texts.KeyNotStringCode` 删除：设了 `KeyNotString` 就报 `pattern`（只有 openai、anthropic 预设设它，冻结的黄金样例钉住了这个码），没设报 `type`。`providers/anthropic` 无人调用的 `Path`、`Headers` 删除。清单检查包的 `check.ParseRouteRef`（转调 `manifest.ParseRouteRef`）删除，`check.OutdatedContract` 不再导出（包级判断用 `check.OutdatedPackage`）。
- `jsonedit`：同一成员上的改写按调用顺序生效（以前先 `Set` 后 `Delete` 会留下这个键）。`ValidateUpstreamRequest` 与宿主用同一套方法和请求头检查。
- `SendAccountRequest` 能发往账号自己的上游地址（以前只认 `externalServices`），请求体、URL、方法不限大小，回答整份交还（以前截到 64 KiB）；配额查询、凭证续期的回答同样不再截断。
- **proto 清理**（转发 V2 收尾，删除没有使用者的字段）：
  - `EstimateUsageRequest.fields_omitted`（3）、`ExtractUsageRequest.fields_omitted`（9）删除。核心自转发 V2 收尾起就不再填它，唯一读过它的火山插件也已不读。
  - `UpstreamOptions` 消息及 `UpstreamRequest.options`（8）、`ExecutionHTTPRequest.options`（6）删除。它只能收紧核心的响应头超时和整体超时，现在超时只由核心（账号与管理员的设置）决定。核心里对应的 `execfetch.Tighten` 一并删除。
  - `GetDSNResponse.role_isolated`（3）与 SDK 的 `DSNInfo.RoleIsolated` 删除：插件一律经虚拟地址、以自己的数据库身份连接（CONTRACTS §130），这个字段没有意义了。`sub2api-plugin db diff|check`（`pgdbtool.Drift`）以临时的 `NOLOGIN` 角色在临时 schema 里执行迁移（只有这个 schema 的 `USAGE`、`CREATE`，`search_path` 指向它，代替宿主以插件身份执行时的核心模式），它在 schema 之外拥有的对象按属主列为差异，每个脚本之后再列出宿主会拒绝的对象（不带前缀的对象，表、索引、序列、视图、类型以外的任何对象；见上面“插件数据库隔离”的“打包工具”）。
  - `truncated` 全部删除：`ExecutionHTTPResponse.truncated`（5）、`ParseQuotaResponseRequest.truncated`（6）、`ParseRefreshResponseRequest.truncated`（6）、从没有核心调用方的 `ParseBalanceResponseRequest.truncated`（6）、随 `usageMaxBytes` 删除的 `ExtractUsageRequest.truncated`（7）。回答不再截断，codex、vertex 已不读它们。`ExecuteHTTP` 的回答读不完整时照旧是 `transport_error`。
  - 代理票据新增 `HTTPRequest.execution_token`（10）、`ExecutionHTTPRequest.proxy_ticket`（7）。SDK：路由处理函数的 context 绑定执行令牌，`pluginsdk.Fetch` 在路由里可用并传 `ProxyTicket`；假宿主的 `Harness.DoAs` 发令牌（`FakeHost.BeginRoute`）。

### 验证状态

- 测试结果以各工作包的交付说明为准。
- e2e 新增 AC30–AC36（平台插件经 `Execute`、运营方设置、换号与未上报、旧契约的包被拒、Responses WebSocket 逐轮、请求体上限设置、以官方 OpenAI 与 Anthropic Go SDK 为客户端）、AC37（插件联网）、AC38（codex 授权走表单代理）；e2e 栈的部署也按现在的核心和插件改过（两节点共用插件包卷、默认镜像版本 0.1.999、厂商主机由 mock 以别名和自建 CA 扮演），运行方法见 `next/deploy/e2e/README.md`：整套约 27 分钟，`test.sh` 默认 `-timeout=150m`（直接 `go test` 时自己带上）。
- **已经跑过的**：整套 e2e 当时的全部 49 个顶层用例（`next/e2e` 里的全部 `func Test`，含 AC19、AC29、AC30–AC36；当时 AC30 还是十个平台插件）在协议绑定与转发 V2 合并后的代码上运行，全部通过（记录于 `732587ea9`）。
- **之后没有重跑整套 e2e**：此后的修正（上面“计费与正确性修正”里参数覆盖计量检查、强制流式、客户端离开、确定拒绝不重试、未上报记录、经代理不本机解析、失败策略下换号、客户端离开优先等）、删除 Claude OAuth（AC30 改成九个平台插件；删除后没有重跑 e2e）、新增的 AC37、AC38 都在那次运行之后，没有整套运行的记录，AC37、AC38 也没有单独运行的记录。现在共 51 个顶层用例（其中 43 个 `TestAC*`，编号到 AC38）。
- 三家云厂商只对文档、黄金样例和模拟上游验证过，没有接过真实账号；新表单没有做过控制台界面走查。
- 1、8、32、128 MiB 请求体的延迟和内存没有测量，已部署实例的停机升级步骤没有演练过（设计文档第 15 节）。

### 到 Gemini 的媒体下载可经环境 HTTP 代理（核心；无迁移；默认行为不变）

所有者决定“图片直连下载（或者环境http代理）”。规则见 CONTRACTS §88.5。

- 协议转换到 Gemini 时核心下载客户给的媒体链接，以前只直连。现在核心进程环境里配了 `HTTP_PROXY` / `HTTPS_PROXY`（或小写写法）时经这个代理下载，`NO_PROXY` 里的目标仍直连，规则同 Go `http.ProxyFromEnvironment`；没配就和以前一样直连。仍不走账号代理。
- SSRF 防护：直连照旧；经环境代理时和经账号代理同一条规则——本机不解析目标，字面私网地址与 `localhost` 拒绝，每跳重定向都查；代理自己的地址可以是内网地址。域名（含非规范的 IPv4 写法）由代理解析：环境代理应当自行拒绝访问内网地址；这一层核心无法检查。
- 经环境代理下载失败时，返回给客户的原因不含代理的地址（原始错误只记在服务端日志）。
- 这些变量外壳本来就传给核心（进程基本变量），不用改部署；设了它们，插件市场与插件包下载本来也经它。账号上游请求、账号测试、额度查询、价格同步等不读环境代理，插件进程也拿不到这些变量。

## 2026-11-18

### 核心 0.1.303：账号请求头覆盖（兼容 new-api）与参数覆盖补齐、通知测试同步发送、默认模型加上 gpt-6.2 / Claude Fable 5.2 / Gemini 3.5–4（`6d6b2caa3`，codex 0.1.11、openai 0.4.3、anthropic 0.3.4、gemini 0.3.2；迁移 0105，主节点优先）

- **Release**：tag `core-v0.1.303`（`4414334c8`，即 `6d6b2caa3` 加本节说明）。第一次运行（run 44172908784）在门禁 `update coordination race checks` 失败：网关测试 `TestUpgradeWakeupsReconnectAfterRedisRestart`（-race 下 5 秒内没等到订阅重连）偶发失败，网关代码自 0.1.302 没有改动，同一提交 develop 的 next CI（run 44172888097）通过；jkjk02 没有重跑权限，于是删掉 tag 后在同一提交重推，第二次运行（run 44174717893）全过，`release` 环境已没有审批规则，北京时间 05:12:32 发布。清单 sha256 `d97809231015c5269addc248f406e8db3851bba4f2f222c4c8c97564a92100a8`（amd64 bundle `cf96d8c6…44c0`、arm64 `56eeb4b1…2b08`，与 GitHub 资产摘要一致），strategy maintenance，schema `50a07a21…2437` → `19cabc85…c100`。`next/plugins/released.json` 按 `4414334c8` 重写（anthropic 0.3.4、claude-oauth 0.2.5、codex 0.1.11、gemini 0.3.2、openai 0.4.3、relay 0.3.2）。
- **ovh 集群**：Release 清单与 bundle 核对摘要后导入，预检 primary-first-v1、无阻断（expected_revision 570），计划 `3cb837e48d67124fdaff65c5641336d2` 05:13:20→05:14:23（ccp 先转发主节点、停止，主节点停机迁移启动，再启动 ccp 并恢复 local）；**停服**：ovh 3130 与 api.prophey.ai `/readyz` 503 05:13:34.0→05:13:43.0 约 9 秒；迁移 0105 于 05:13:38 应用（`accounts.header_override` jsonb 可空，129 个账号都为空）。内置同步 05:14:33–05:14:37 把 anthropic 升到 0.3.4、codex 0.1.11、gemini 0.3.2、openai 0.4.3。两节点核心 0.1.303，8 个插件 active、ready、restarts 0；强制检测核心 0.1.303 无更新、网关 0.1.138 无更新、无错误。日志：sup2api-ccp 无 ERROR；sup2api-1 只有 05:13:34.4 旧核心排空退出时的一条 river `PeriodicJobEnqueuer: Error starting transaction`（`context canceled`），新核心起来后无 ERROR；05:00–05:30 无请求（392 关着）。
- **ec2pool**（单节点）：预检 primary-first-v1、无阻断（expected_revision 9），计划 `4e649809f536490fe8b9dc0f9da79522` 05:15:28→05:15:34，`/readyz` 503 05:15:31.3→05:15:35.3 约 4 秒；迁移 0105 于 05:15:33 应用。核心 0.1.303，anthropic 0.3.4、codex 0.1.11、gemini 0.3.2、moderation 0.12.1、openai 0.4.3 active、ready、restarts 0（05:15:37 内置同步；dynweight、mailer、volcengine 仍只安装未启用）；两个 codex 账号（`codex_device`，id 2、3）active、可调度；强制检测无更新；日志无 ERROR。
- 回滚：schema 已变（迁移 0105），核心不回退到 0.1.302，出问题修复前进；插件只升不降。
- 内置集合里 anthropic 0.3.3→0.3.4、codex 0.1.10→0.1.11、gemini 0.3.1→0.3.2、openai 0.4.2→0.4.3，其余（dynweight 0.5.11、mailer 0.1.4、moderation 0.12.1、volcengine 0.12.8）不变。claude-oauth 0.2.5、relay 0.3.2 不在内置集合，随源码记入 `released.json`，线上没有安装。网关、runtime-contract 没有改动，不发新网关（仍 0.1.138）。
- **控制台版本徽标**：打开徽标时重新读取版本和更新检测，两者都返回后才提供一键更新；点更新前先复查，这一版本已不可用时不发请求，只提示当前状态。此前跨过一次服务端升级仍开着的页面，会继续提供已经装上的更新。

#### 账号请求头覆盖（兼容 new-api）与参数覆盖补齐（迁移 0105）

- **请求头覆盖**（CONTRACTS §108）：账号新增“请求头覆盖”（接口字段 `header_override`），格式与 new-api 渠道的请求头覆盖相同，new-api 的配置可以直接粘贴。键是请求头名，值是固定文本或占位符：`{client_header:名}` 取客户端的这个头（没带就不设），`{client_header:名:追加值}` 在客户端的值后面追加（没带时只发追加值），`{unset}` 删除这个头，空值忽略；键 `*` 透传全部客户端请求头，键 `re:正则` / `regex:正则` 透传名称匹配的头。它在请求头透传之后、参数覆盖之前生效，参数覆盖从它的结果开始（条件可读 `header_override.名`，`keep_origin` 不覆盖它设的头），插件的头和鉴权头仍在最后。WebSocket 握手同样生效（透传键除外）。
- 与 new-api 不同：凭证（Authorization、x-api-key、Cookie 等）、Host 等逐跳头、客户端地址和网关控制头不能设置、删除，也不能经 `client_header` 读取，保存时报“不能覆盖”；不支持 `{api_key}`；客户端同名头有多个值时全部取出、以 `, ` 连接。请求头覆盖的值和参数覆盖一样，有账号查看权限的人都能看到，不要放密钥。
- **控制台**：账号编辑页“高级 › 请求转发”，在“请求头透传”和“请求参数覆盖”之间新增一行“请求头覆盖”，显示“未设置 / N 项”和“编辑”按钮；编辑弹窗是“请求头 / 值”表格，值旁可快捷插入占位符（客户端头、客户端头 + 追加、删除），也可切到 JSON 模式粘贴。导航摘要显示“请求头覆盖 N 项”。请求参数覆盖的试运行从请求头覆盖的结果开始。插件也可以在通用配置项里给它默认值、隐藏或锁定。
- **参数覆盖补齐**（CONTRACTS §108.4）：此前报“暂不支持”的 new-api 写法现在可以用：
  - `sync_fields`：在请求体字段（`json:` / `body:`）和请求头（`header:`）之间同步，一边有值另一边没有时复制过去；
  - `prune_objects`：删除路径下（可用 `*`）满足条件的对象，例如按 `type` 删掉某类工具；
  - 条件模式 `regex`（Go 正则，保存时校验）；
  - `pass_headers` 的值可以写成对象 `{headers | names | header}` 或 JSON 字符串；
  - 条件上下文 `using_group`（同 `group`）。
- **请求头里的控制字符**：参数覆盖把含换行等控制字符的值写进请求头时（例如 `sync_fields` 从请求体同步），这次尝试按参数覆盖失败换号，不再把会被上游传输层拒绝的请求发出去导致账号被冷却；固定值里含控制字符在保存时报错。
- **@sub2api/ui、@sub2api/host、@sub2api/vite-preset 3.19**：`@sub2api/host` 新增宿主组件 `HeaderOverrideEditor`，schema 表单新增控件 `header-override`，`ParamOverrideEditor` 可传 `headerOverride` 作为试运行的初始请求头。只加不改；用到的插件声明 `hostUICompat: "^3.19"`。
- **迁移 0105**：`accounts` 加可空列 `header_override`（jsonb），旧账号为空、行为不变。

#### 通知测试发送改为同步，投递记录不再一直显示“发送中”

- 系统设置 → 通知 → 发送测试：接口等这条测试通知第一次投递完成（最多 35 秒）再返回结果，控制台在点击时和返回后各刷新一次投递记录，并提示已发送、发送失败（带完整错误）、将重试或仍在发送。不轮询、不自动刷新、没有服务端推送（CONTRACTS §74.4）。

#### codex 0.1.11、openai 0.4.3：默认模型加上 gpt-6.2

- **codex 0.1.11**：两种账号类型（设备码、Sign in with Codex）的默认模型最前面加 `gpt-6.2-astra`、`gpt-6.2-sol`（ec2pool 设备码账号实测上游可用，docs/PLUGIN-CODEX.md §17）。
- **openai 0.4.3**：API Key 账号默认模型同样加上这两个模型。
- 只改默认模型列表，不改价格；已有账号的模型列表不变，需要时在账号上手动添加。

#### 预设模型补上 Claude Fable 5.2 与 Gemini 3.5 / 3.6 / 3.8 / 4（anthropic 0.3.4、claude-oauth 0.2.5、relay 0.3.2、gemini 0.3.2）

- **Claude**：Anthropic（API Key）、Claude OAuth、Claude Setup Token、中转 Key 四种账号类型的“填入预设模型”在最前面加上 `claude-fable-5-2`。
- **Gemini**：API Key 账号的“填入预设模型”加上 `gemini-4-carbon`、`gemini-4-argon`、`gemini-4-hydrogen`、`gemini-3.8-flash`、`gemini-3.6-flash`、`gemini-3.5-flash`、`gemini-3.5-flash-lite`（Google 模型页与弃用表列出的 ID，3.6 只有 flash 一个正式型号；`gemini-3.5-flash` 上游已自动转到 `gemini-3.6-flash`，但端点仍可用）。
- 只改预设列表，不含价格；已有账号的模型列表不变，要用新列表请在账号上重新填入或从上游获取。
- anthropic 的升级测试夹具随之由 0.3.4-test 改为 0.3.5-test（`deploy/ci/check.sh`、e2e AC05、`tools/sub2api-plugin` 测试和 `build-demo.sh`）。anthropic 插件自带的模型目录（`GET /models`）没有加 Fable 5.2，那需要新迁移。

### 核心 0.1.302：通知投递错误看得懂、复制 API Key 不再二次验证（`0295123ea`，mailer 0.1.4；无迁移，滚动）

- **Release**：tag `core-v0.1.302`（`92ca8c469`，即 `0295123ea` 加本节说明）自动构建（run 44155847574），北京时间 03:35:40 发布。清单 sha256 `188dc02f01e331299f100dcccc4226a08c32e784415c515637e5f69d88c8ec78`（amd64 bundle `ba765c82…d5d9`、arm64 `38519cf8…900e`，与 GitHub 资产摘要一致），strategy rolling，schema 仍 `50a07a21…2437`；内置集合只有 mailer 由 0.1.3 升到 0.1.4。网关没有改动，仍 0.1.138。`next/plugins/released.json` 按 `92ca8c469` 重写（mailer 0.1.4）。
- **ovh 集群**：Release 清单与 bundle 核对摘要后导入，预检 rolling-v1、无阻断（expected_revision 568），计划 `d218afa5ca5672abb9ba55a24f0c3889` 03:40:38→03:41:43（先 ccp 后 ovh），ovh 3130 与 api.prophey.ai `/readyz` 全程 200。两节点核心 0.1.302，8 个插件 active、ready、restarts 0；mailer 在节点就绪后由内置同步升到 0.1.4（03:41:58，`plugin.upgrade` 0.1.3→0.1.4，原有 net 授权沿用）。通知记录 3（03:41:37 控制台“发送测试”创建，经 sup2api-ccp）重试后 last_error 为“SMTP host mail.codingplus.ai does not exist, correct it in the mailer settings / 找不到 SMTP 服务器 mail.codingplus.ai（域名不存在），请在邮件插件设置里改正: dial tcp …: no such host”，不再带 `internal: … plugin mailer: Unknown:` 前缀；旧记录 1、2 保留旧文字。SMTP 设置没有动。强制检测核心 0.1.302 无更新、无错误；两节点日志无 ERROR；03:30–03:50 无请求（392 关着）。
- **ec2pool**（单节点）：计划 `ee9a061b7c1c6546f64cef3aba926e19` primary-first-v1 03:44:02→03:44:09，`/readyz` 503 03:44:05.8→03:44:09.8 约 4 秒。核心 0.1.302，anthropic、codex 0.1.10、gemini、moderation、openai active、ready、restarts 0（dynweight、mailer、volcengine 仍只安装未启用，mailer 0.1.4 包已存入）；两个 codex 账号（`codex_device`，id 2、3）active、可调度；强制检测无更新；日志无 ERROR。
- 回滚：核心回 0.1.301（清单 `8fb8ddbd…b0b6`），ovh 集群 rolling、ec2pool 主节点优先；插件只升不降，mailer 留在 0.1.4。

- **mailer 0.1.4：投递失败说明是哪一步、该查什么**（CONTRACTS §74.4）：SMTP 服务器域名不存在时，通知记录显示“找不到 SMTP 服务器 <host>（域名不存在），请在邮件插件设置里改正”；连不上、服务器不应答（含 TLS 握手失败）、STARTTLS 失败、登录失败、发件地址被拒也各有中英文说明，后面接底层错误。端口 465 没选“全程 TLS”、端口 587 选了“全程 TLS”时附上提示（这种组合以前只会等到超时）。
- **核心**：插件自己返回的投递错误原样记入通知记录，不再带 `internal: internal error: plugin mailer: Unknown:` 前缀；错误截断到 1000 字节时在字符边界截断，中文错误不会写坏。
- **控制台**：系统设置 → 通知的投递记录完整显示错误并换行，不再截断成一行（以前只看得到 `internal: internal error: plugin mailer: Unknown: dial t…`）。
- **复制 API Key 不再二次验证**：在“我的 API Key”里复制、查看自己的 Key（`POST /me/api-keys/:id/reveal`）不再要求二次验证，仍只能操作自己的 Key，每次照常记 `apikey.reveal` 审计。权限 `apikey:self:manage` 不再标记高危和二次验证，二次验证范围里去掉 `apikey.reveal`（CONTRACTS §80.2）。

### 核心 0.1.301：删除 custom 插件、答完后才断开的请求按成功计费、插件可读取系统设置并感知变更、最大并发移入限流（`e0a985c81`，codex 0.1.10、dynweight 0.5.11；迁移 0104，主节点优先）

- **Release**：上游 PR #46 合并为 `e0a985c81`（next/ CI 全过；旧 backend 的 backend-security、shell 两项与 #44、#45 一样失败，不涉及 next/），tag `core-v0.1.301` 自动构建（run 44132030346，用户在项目线程原话同意提上游同步 PR、推 tag、批准 release 环境，release 环境由我代批），北京时间 01:17:03 发布。清单 sha256 `8fb8ddbd75afb13eceaa6041f10bfc145249ed2aa7021df4a9add3369611b0b6`（amd64 bundle `3e632f88…8684`、arm64 `7c27ff05…6e57`），strategy maintenance，schema `ab35f2f6…187d` → `50a07a21…2437`；内置集合 anthropic 0.3.3、codex 0.1.10、dynweight 0.5.11、gemini 0.3.1、mailer 0.1.3、moderation 0.12.1、openai 0.4.2、volcengine 0.12.8，不再有 custom。网关、runtime-contract 没有改动，不发新网关（仍 0.1.138）。`next/plugins/released.json` 按 `e0a985c81` 重写（codex 0.1.10、dynweight 0.5.11）。原计划的核心 0.1.299、0.1.300 没有发布，版本号跳过。
- **发布前**：两个集群 custom 账号都是 0（`plugin_key = 'custom' AND deleted_at IS NULL`，连已删除的也没有）。new-api 渠道 392 自 11-17 15:43:47 起由管理员手动关闭（用户定不动、不恢复），发布前后都没有动；不备份数据库。
- **ovh 集群**：Release 清单与 bundle 核对摘要后导入，预检 primary-first-v1、无阻断（expected_revision 566），计划 `f6f50d8a3fa6cd5ad048d3462099583e` 01:18:22→01:19:27（ccp 先转发主节点，主节点停机迁移启动，再恢复 ccp）；**停服**：ovh 3130 与 api.prophey.ai `/readyz` 503 01:18:37.0→01:18:46.0 约 9 秒；迁移 0104 于 01:18:41 应用（`plugin_key_retirements` 记入 custom，plugins 无 custom 行）。两节点核心 0.1.301，8 个插件 active、ready、restarts 0（codex 0.1.10、dynweight 0.5.11）；`/account-types` 没有 custom 类型；强制检测无更新、无错误；日志无 ERROR；392 关着，期间没有请求。
- **ec2pool**（单节点）：计划 `bf6597af4f50491e9567509e33d397d8` primary-first-v1 01:20:07→01:20:13，`/readyz` 503 01:20:09.7→01:20:13.7 约 4 秒；迁移 0104 于 01:20:12 应用。核心 0.1.301，codex 0.1.10 active（dynweight、mailer、volcengine 仍只安装未启用）；两个 codex 账号（`codex_device`）active、可调度；无 custom 类型；日志无 ERROR。上线后 codex-test 还没有新请求，缓存比例待复查（上线前 11-17 21:56–22:13 共 22 次，cache_read/input 26.6%）。
- 回滚：迁移 0104 单向，不回退核心，出问题修复前进（插件只升不降）。

- **升级前**：每个集群先在控制台删除 custom 类型的账号（“自定义上游（OpenAI/Anthropic/Gemini 兼容）”，账号类型 `custom_*`）。新版不再认识这些类型，迁移 0104 卸载插件后它们只显示为插件已卸载。升级前只读核对：`SELECT count(*) FROM accounts WHERE plugin_key = 'custom' AND deleted_at IS NULL;` 应为 0。
- **删除内置插件 custom**（CONTRACTS §106）：接任意 OpenAI、Anthropic、Gemini 兼容接口，改用内置 openai、anthropic、gemini 插件的 API Key 账号并填 Base URL，协议转换由平台做。新建账号不再有“自定义上游”一组。`custom` 键不能再安装（任何来源、任何签名都返回 403 `plugin_key_reserved`）。
- **账号上游层一并删除**：自定义上游账号的“Key 发送方式”“追加请求头”“修改路径”“放开过滤字段”这些设置（账号 settings 的 `upstream`）没有了，核心不再读取；声明式上游的其余功能不变。`GET /account-types` 不再返回 `upstream`、`pass_headers`。
- **插件 SDK**：清单 `accountTypes[].upstream` 删除账号层开关，`upstream.Resolve` 去掉账号参数（CONTRACTS §106.2）。
- **@sub2api/ui、@sub2api/host、@sub2api/vite-preset 3.18**：`@sub2api/host` 不再导出 `UpstreamEditor`，schema 表单控件 `upstream-editor` 删除。内置插件都没有用它。
- **迁移 0104**：删除 custom 的插件行（连同版本与授权）并记入已退役的插件键；它的账号、使用记录、账本与审计保留。单向，回退用升级前的备份。

#### 断开计费与插件读取系统设置

- **答完后才断开的请求记为成功**（CONTRACTS §25.8）：流式应答的终止用量事件（Anthropic `message_delta`，OpenAI Responses `response.completed` / `response.incomplete`）已经转发给客户端之后，客户端在上游关闭连接前断开的请求，记为成功（状态码取上游的，通常是 200），按上游报告的真实用量（含缓存读）计费。此前 Codex 等客户端收到完成事件就断开连接时，网关先读到上游结束就记 200，客户端先断开就记 499 `client canceled`，并且输出按预扣保留量（默认约 4000 token）计费，同一个客户端两种结果随机出现，多收了钱；插件执行的请求（例如 codex）同样如此。账号统计也不再把这类请求计为取消。终止用量事件之前断开的请求，行为不变。`continue` 策略下这类请求也不再继续读上游。
- 判定依据是平台 manifest 的 usage 规则：指名事件且映射了输出 token 的规则命中，就算终止用量事件。OpenAI Chat Completions、Gemini 的用量在不具名的数据块里，没有可以判定的终止事件，仍以读到上游结束为准。WebSocket 不受影响：轮次本来就在完成事件发给客户端后结束。
- **“读完再计费”现在对插件执行的请求也生效**（CONTRACTS §25.8）：系统设置 → 计费 → “客户端中途断开时”选“读完再计费”（`continue`，默认）时，插件执行（`platform.execute.v1`）、由核心代为转发的 HTTP 请求（codex，以及 volcengine 的非任务请求）在客户端断开后也会把上游读完，按实际用量计费。此前这类请求无论怎么设置都立即中止上游、按预扣估算计费，这个设置对 codex 不生效。任务提交仍不续读。插件放弃转发（被终止、超时）时记为上游中断，不再算作客户端断开。
- **发布故障策略后，插件执行的请求也执行插件给出的限时禁用与额度观测**（CONTRACTS §69）：此前发布了故障策略时，codex、volcengine 等插件执行的请求遇到上游 HTTP 错误不会调用插件的错误分类，codex 在 429 且用量窗口已满时“禁用到重置时刻”不执行，额度用满的账号每个请求仍会被先试一次。现在与普通转发一致：插件分类，重试、换号、冷却仍由故障策略决定。
- **插件开发文档**：新增 `next/docs/PLUGIN-DEVELOPMENT.md`，逐项列出系统设置在普通转发、插件执行、WebSocket 三条路径上由谁生效、插件要配合什么。
- **插件可读取系统设置并感知变更**（CONTRACTS §107）：插件经新接口 `HostService.GetSettings`（SDK `pluginsdk.Settings[T]`）只读地读取计费、网关、均衡负载、粘性会话、自动禁用、故障策略开关和环境变量全局层七组设置，值与核心实际使用的一致，不需要授权，不含密钥，故障策略的规则不开放。管理员在任一节点保存这些设置后，每个节点上的插件进程立即收到 `PluginService.SettingsChanged` 并作废缓存（SDK 已实现，缓存最多 10 秒兜底；并发读取合并成一次，读取失败时沿用上次的值、2 秒内不再读）；同时在保存设置的事务里写 `settings.changed` 事件，插件可经 `app.events.v1` 订阅。Host API 仍是 9；用到它的插件把 `hostCompat` 下限提到 `>=0.1.301`。环境变量设置的节点间广播改为 `{"key":"settings.environment"}`，滚动期间新旧节点之间全局层缓存最多晚 10 秒生效。用法见插件开发文档第 5 节。
- **dynweight 0.5.11：粘性会话关闭时放弃排队的粘性清理**（需要核心 0.1.301 及以上，CONTRACTS §74.5）：系统设置里关闭粘性会话后，降权排队的“清理粘性会话”直接放弃，各记一条清理事件（`detail.skipped = "sticky_disabled"`），不再扫描绑定。关闭期间新请求既不绑定也不读取绑定，留下的绑定按 TTL 过期；推迟到重新开启后再清，会误清开启后新建、指向已恢复账号的绑定。读不到系统设置时照常清理。
- **codex 0.1.10：修复 Codex 会话缓存时有时无**（需要核心 0.1.297 及以上）：请求体带 `prompt_cache_key` 时（Codex CLI 每个会话都带），插件按 API Key 隔离派生一个会话 ID，作为 `session_id` / `conversation_id` 头发给 ChatGPT 后端，同一会话的每一轮落到同一份提示缓存。此前插件不发会话头，ec2pool 上同一会话、同一账号的请求缓存读只有 0、5632 或停在早先某轮的长度，命中率约 27%。客户端原值不发给上游，`originator`、`user-agent` 仍如实写 sup2api（docs/PLUGIN-CODEX.md §16）。

#### 控制台

- 新建/编辑账号的“调度与限流”页，“最大并发”从“调度”卡片移到“限流”卡片，和 RPM、TPM、会话数限制放在一起（排在最前，带“个请求”单位）；“调度”卡片只留优先级、权重、参与调度、允许自动禁用，两张卡片的说明文字相应调整。左侧导航摘要不变。

#### codex 0.1.9 的界面改动（原计划核心 0.1.299，未单独发布，内置 codex 直接是 0.1.10）

- **设备码授权引导**：设备码登录表单顶部说明去哪里开启设备代码登录：ChatGPT 设置 → 账户安全与登录 → 应用安全 → “为 Codex、Excel、PowerPoint 和 Word 启用设备代码登录”，附“打开 ChatGPT 安全设置”链接（`https://chatgpt.com/settings/security`），授权前就能看到，不再只在授权失败时提示（旧提示的“设置 → 安全 → 设备码授权”路径也已过时）。
- **验证页面链接旁加复制按钮**，在别的设备上打开验证页时不用手动选中链接。
- 中文界面的账号类型名称改为“ChatGPT（Codex） · 设备码”“ChatGPT（Codex） · Codex”：0.1.8 的中文名在“·”前少一个空格，控制台没识别出插件名前缀，新建账号标题显示成“ChatGPT（Codex） · ChatGPT（Codex）· 设备码”。

## 2026-11-17

### 网关 0.1.138：停用的节点不进升级计划，删节点不再要求停止确认（`0bbda1192`）

- **Release 与上线**：上游 PR #45 合并为 `0bbda1192`（next/ CI 全过；旧版 backend 的 backend-security、shell 两项与 PR #44 一样失败，不涉及 next/），tag `gateway-v0.1.138` 与 `core-v0.1.298` 一起构建（run 44101318342、44101327224），release 环境由我代批（用户在决策卡上同意这次发布），北京时间 22:35:11 发布。网关清单 sha256 `0761e99c…104c`，amd64 二进制 `82baa5c2…51f4`；ovh 从同一提交构建的镜像（`sha256:f2951276…a2f`）里的二进制与之相同。逐个节点手动换：ccp 22:36:26 让出、22:37:03 就绪（`.env.bak-gw137`），ovh 22:37:19 让出、22:37:27 就绪，ec2pool（单节点）22:37:44 重建、22:37:49 就绪。之后 `updater.nodes` 三个节点 0.1.138。

- **预检跳过停用节点**：手动停用的节点（例如两节点集群改成单节点后留下的那一台）不再列入核心升级计划，此前它会进入计划并让计划在它的第一步暂停（`planned node is disabled`）。没有任何启用节点时预检报 `no_nodes`。
- **`remove-node` 不再要求 `stopped`**：只要节点已停用且 5 分钟内没有心跳就能删除。`stopped` 只由升级计划的停止步骤写入，手动停容器或停用都不写，所以 ec2pool 的 node-b 这类节点以前删不掉。

### 核心 0.1.298：codex 登录方式改名为“设备码”和“Codex”、网关托管的核心自动信任内置插件签名密钥（`0bbda1192`，codex 0.1.8；无迁移，滚动）

- **Release**：22:35:59 发布，清单 sha256 `108d2c7d0115cccdb9f83839be85045ea8ca26fedf6a4fbd9e415e8cff2ff9d7`（amd64 bundle `698a2d21…07a4`、arm64 `09059b7a…d1b0`），strategy rolling，schema 仍 `ab35f2f6…187d`。`next/plugins/released.json` 按 `0bbda1192` 重写（codex 0.1.8）。
- **ovh 集群**：Release 清单与 bundle 核对摘要后导入，预检 rolling-v1、无阻断（expected_revision 564），计划 `1fc58f57c4c85ed5a179e53a4cc10468` 22:38:23→22:39:32（先 ccp 后 ovh），`/readyz` 全程 200。两节点 9 个插件 active、ready，codex 0.1.8；codex 账号类型的认证方式为“设备码”“Codex”（英文 Device Code、Codex）。5xx 0，日志无 ERROR；392 仍是关闭状态，没有动。
- **ec2pool**（单节点）：计划 `5598fc2899a37cbd5f7212e118ad618d` primary-first-v1 22:40:05→22:40:11，`/readyz` 503 约 4 秒；codex 0.1.8。随后删掉 0.1.297 时在 compose 手动补的 `SUB2API_BUILTIN_TRUST_KEY`，22:40:36 重建 node-a（约 6 秒），日志没有 `unknown signing key`，内置插件照常（这次各内置插件版本都已存在，没有触发新的上传验签）。
- 回滚：核心回 0.1.297（清单 `64bc544f…c431`），ovh 集群 rolling、ec2pool 主节点优先；插件只升不降，codex 留在 0.1.8；网关回 0.1.137 用各节点 `.env` 备份再让出、重建（ec2pool 回 0.1.297 核心时要把 `SUB2API_BUILTIN_TRUST_KEY` 加回 compose，备份 `compose.yml.bak-with-trustkey`）。

- **codex 0.1.8：登录方式改名**：新建账号表单的“认证方式”选项卡与账号类型的认证方式改为中文“设备码”“Codex”，英文 “Device Code”、“Codex”（此前是“设备码登录”“Sign in with Codex”）。账号类型名称随之改为“ChatGPT（Codex）· 设备码”和“ChatGPT（Codex）· Codex”（英文 “ChatGPT (Codex) · Device Code”、“ChatGPT (Codex) · Codex”），账号列表、筛选和详情里能分清两种登录；此前两者都显示“ChatGPT（Codex）”。只改文字，不改行为。
- **网关托管的核心自动信任内置插件签名密钥**：未设 `SUB2API_BUILTIN_TRUST_KEY` 时，核心从内置插件目录的 `builtin/trust.pub` + `trust.keyid`（镜像和 Release 包都带）读取签内置包的密钥并始终信任，镜像入口脚本里同样的推导删除。此前网关托管的核心不走镜像入口脚本，compose 不手动配这个变量就会拒绝 Release 内置包（`unknown signing key sup2api-plugins-2026`），内置插件停在旧版本：ec2pool 升到 0.1.297 时 codex 停在 0.1.6，当时是手动在 compose 里补的变量，升级到本版后可以去掉。

### 核心 0.1.297：codex 用量窗口以响应头为准、新增 Sign in with Codex、删除 Sign in with ChatGPT（`f40c7831d`，codex 0.1.7；无迁移，滚动）

- **Release**：上游 PR #44 合并为 `f40c7831d`，tag `core-v0.1.297` 自动构建（run 44085237135，用户提前批准，release 环境由我代批），北京时间 20:59:56 发布。清单 sha256 `64bc544f5b13d683d4565cb4fb5a0fefc60369ed6f0e434457285e857710c431`（amd64 bundle `7222fad2…bfa5`、arm64 `f3f4441a…a09b`），strategy rolling，schema 仍 `ab35f2f6…187d`。`next/plugins/released.json` 按 `f40c7831d` 的插件重写（codex 0.1.7 等）。
- **ovh 集群**：Release 清单与 bundle 核对摘要后放进 ovh 发布目录导入，预检 rolling-v1、无阻断（expected_revision 562），计划 `d3602f6e87e5df4a901786b57ab988e0` 21:02:05→21:03:14（先 ccp 后 ovh），`/readyz` 全程 200；两节点 9 个插件 active、ready，codex 0.1.7，账号类型只剩 `codex_device`、`codex_oauth`；集群上没有 codex 账号，被动用量快照未实测。392 仍是关闭状态，没有动。
- **ec2pool**（单节点）：20:40:17 经控制台接口软删除 `chatgpt_siwc` 账号 id 1（`gpt-plus-1117-01`，用户要求不保留）。预检发现计划仍含已停用的 node-b（网关 0.1.137 会把停用节点放进计划，见网关 0.1.138），经用户同意把 `updater.nodes` 里 node-b 一行改为 `stopped=true` 后 `remove-node`，再预检只剩 node-a；计划 `64d9594ce44007181b36ac7dafa1749c` primary-first-v1 21:16:24→21:16:30，`/readyz` 503 约 4 秒。内置插件随后因 `unknown signing key "sup2api-plugins-2026"` 没有升级（网关托管时没人设 `SUB2API_BUILTIN_TRUST_KEY`，见核心 0.1.298），在 `/opt/sup2api-gw/compose.yml` 补上该变量重建 node-a（21:17:45，约 5 秒）后 codex 升到 0.1.7、`chatgpt_siwc` 类型消失。详见 [ec2pool 部署记录](next/deploy/gateway/ec2pool/README.md)。
- 回滚：核心回 0.1.295（ovh 集群，清单 `b62f6c8b…0721`）或 0.1.296（ec2pool，`9fbbdae1…cf90`），rolling / 主节点优先计划；插件只升不降，codex 留在 0.1.7。

- **升级前**：每个集群先在控制台删除已有的 Sign in with ChatGPT 账号（类型 `chatgpt_siwc`），新版不再认识这个类型。
- **额度响应头可按窗口时长命名**（CONTRACTS §105）：manifest `quota.headers[].windowMinutes` 指向携带窗口分钟数的响应头，窗口名按时长生成（300 → `5h`、10080 → `7d`），供 codex 每次响应按 `x-codex-*` 头更新用量窗口。
- **WebSocket 错误事件的响应头**（CONTRACTS §105）：上游 WebSocket 会话里的错误事件带顶层 `headers` 对象时（Codex 后端的用量超限就是这样），核心把它当作这次错误的响应头，交给插件判断错误并按声明采样用量窗口；此前只采样握手的响应头，会话中途用满不会禁用账号。
- **codex 0.1.7：用量窗口以响应头为准**（PLUGIN-CODEX.md 第 13 节，需要核心 0.1.297）：两种账号类型的 5 小时 / 周窗口只取自每个 HTTP 响应、WebSocket 握手和带响应头的 WebSocket 错误事件里的 `x-codex-*` 头，删除 `wham/usage` 主动查询（控制台点击用量只重新读取快照，用量随账号的下一次请求更新）；只有 429 且头里有窗口用满并给出重置时刻时才自动禁用账号，到最晚的重置时刻由核心自动恢复；其他 429（包括只有 `usage_limit_reached` 错误体、窗口满但没有重置时刻）一律原样返回客户端，不冷却不禁用，不再按错误体、`retry-after` 或 5 分钟默认值禁用。重置次数缓存只由查看重置明细刷新；使用重置后，重置页把用量标为“用量会在账号下一次请求后更新”。
- **codex 0.1.7：新增 Sign in with Codex，删除 Sign in with ChatGPT**（docs/PLUGIN-CODEX.md §14）：ChatGPT（Codex）账号的登录方式改为“Device Code”（设备码，原有）和新增的“Sign in with Codex”（Codex CLI 的浏览器登录，授权后把 `localhost:1455` 回调网址粘回表单），两者令牌、上游、刷新、用量窗口与官方重置次数完全相同。Sign in with ChatGPT（`chatgpt_siwc`）账号类型整体删除，没有兼容处理：**升级前必须手动删除已有的 Sign in with ChatGPT 账号**。

### 核心 0.1.296：codex/OpenAI 流式应答正确计费、OpenAI 端点可不带 `/v1`、新模型列表（`cf4718dcb`，codex 0.1.6、openai 0.4.2；无迁移，滚动）

- **Release**：上游 PR #43 合并为 `cf4718dcb`（代码在 `179142ae6` 已同步），tag `core-v0.1.296` 推送后自动构建（run 44070757390，用户提前批准，release 环境由我代批），北京时间 19:25:10 发布。清单 sha256 `9fbbdae1f86286fa0b72498f74fb61352403805bc9d7ce4aa46d2f13bc7bcf90`（amd64 bundle `5a59c505…2777`、arm64 `b9a5aea7…cac4`），strategy rolling，schema 仍 `ab35f2f6…187d`。
- **ec2pool 上线**（用户要求把 ec2pool 改成网关托管的 docker compose）：原来是非托管的 `deploy/single`（`/opt/sup2api`，app、app-2 两个核心，已跑 `179142ae6`），改为 `/opt/sup2api-gw` 的网关集群（网关 0.1.137，沿用原来的 PostgreSQL、Valkey 与开发插件市场；先按两节点同机运行，随后按用户要求改为单节点 node-a），以 Release 0.1.296 为基线 `init`。19:25:47 停旧 app、app-2，复制 11 个插件包到 node-a 的 `plugin-blobs/`，19:26:05 node-a 就绪、19:26:09 node-b 就绪；入口 `127.0.0.1:18080` 不变，宿主机 Caddy 没改。6 个启用插件两节点 active、ready。详见 [ec2pool 部署记录](next/deploy/gateway/ec2pool/README.md)。
- **ovh 集群（ovh + clicodeplus）仍是核心 0.1.295、网关 0.1.137，没有装 0.1.296**（要装时可在控制台一键更新或按部署记录手动）。

- **修复：Sign in with ChatGPT 账号的流式请求不计费**（用户 11-17 报告，ec2pool 实测）：上游对 `stream:true` 返回 SSE 正文却标 `Content-Type: application/json`，网关按 JSON 处理，token、首字时间都记 0、计费状态 `free`，而且整段缓冲到结束才发给客户端。现在流式请求的 2xx 应答若正文以 SSE 字段开头就按事件流转发与计量（CONTRACTS §104.1）。已有的 0 token 记录不会补算。
- **OpenAI Responses 缓存写入**：`input_tokens_details.cache_write_tokens` 计为缓存写入，按价格的 `cc` 计；价格没有 `cc` 的模型仍按输入价计（`inclusive` 语义下未计价的缓存写入留在输入里，CONTRACTS §104.3）。TPM 与实时 token 统计不含缓存写入，OpenAI 请求的这两个数会比以前略小。
- **OpenAI 端点不带 `/v1`**：`POST /responses`、`/chat/completions`、`/embeddings` 与 WebSocket `GET /responses` 自动按 `/v1/...` 处理，适配 base URL 没写 `/v1` 的客户端；只对 openai 平台（CONTRACTS §104.2）。
- **codex 0.1.6**：两种账号类型的默认模型改为上游实际可用的 `gpt-6.1-sol`、`gpt-6.1-terra`、`gpt-6-astra`、`gpt-6-sol`、`gpt-6-luna`、`gpt-5.6-sol`、`gpt-5.6-terra`、`gpt-5.6-luna`（Sign in with ChatGPT 账号 `/v1/models` 的结果），测试模型改为 `gpt-6-luna`。已有账号的模型列表不变，要用新列表请在账号上重新获取模型。生图：Sign in with ChatGPT 上游明确拒绝 `image_generation` 工具（`subscription_sharing_unsupported_capability`），所以不加生图模型。
- **openai 0.4.2**：API Key 账号默认模型补上上述 8 个新模型。

### 网关 0.1.137：删除只给网关 0.1.135 留的 `signed_manifest` 列（首个由 GitHub Actions 发布的网关，`3c8cbbda9`）

- **Release**：上游 PR #41（`eec4bb0d3`）、#42（`3c8cbbda9`，修两个门禁测试）合并后，在 `3c8cbbda9` 打 tag：`gateway-v0.1.137`（run 44054676233）与 `core-v0.1.295`（手动 run 44054717060，`schema_before` = 线上 0.1.294 的 `ab35f2f6…187d`），release 环境由用户批准，北京时间 17:44:50、17:45:15 发布。网关清单 sha256 `383be985…08e7`（amd64 二进制 `fc74f2f2…2618`），核心清单 sha256 `b62f6c8b04628ff00a155506737ce5103a7ff8b3d5f555222b224636a3720721`（amd64、arm64 两个 bundle）。第一次门禁失败（growth `TestManifestValid`、网关 handoff 测试用了 runner 上改名后拒跑的 `echo`），修好后删掉两个 tag 重打。
- **上线（用户要求逐个节点手动处理，没有用一键更新）**：网关镜像 0.1.137 在 ovh 从 `3c8cbbda9` 构建，二进制 sha256 与 Release 的 `fc74f2f2…2618` 一致；ccp 18:23:27 让出、18:24:05 就绪，ovh 18:24:21 让出、18:24:30 就绪（`.env.bak-gw136`），`signed_manifest` 列随后删除。核心用 Release 的清单与 bundle（摘要核对）放到 ovh 的发布目录导入，预检 rolling-v1、无阻断（expected_revision 560），计划 `4d9d574cffbb3aa86a3f7238c1f80b2e` 18:25:31→18:26:37 completed（先 ccp 后 ovh），`/readyz` 全程 200；9 个插件两节点 active、ready、restarts 0；之后在线检测两条线都没有更新。392 仍是管理员关闭状态，没有动；期间没有请求，5xx 0。
- 回滚：核心用 0.1.294 清单 `013a7736…` 建 rolling 计划；网关把 `.env` 换回 `.env.bak-gw136` 后让出、重建（0.1.136 不读 `signed_manifest`）。ec2pool（非托管单机）没有动。

- 两个节点都已运行不验签的网关 0.1.136，`updater.releases.signed_manifest` 不再有人读，网关启动时删除它，同时删掉 0.1.136 里把签名发布记录转成清单原文的一次性转换（线上已转换过）。还在 0.1.135 或更早的网关要先手动换到 0.1.136，再一键更新。
- 这是第一个由 GitHub Actions 按 tag `gateway-v0.1.137` 构建、发在 Sub2API-Devs/sup2api Release 上的网关，线上可以在控制台“系统设置→在线更新”一键滚动更新。

### 核心 0.1.295：首个由 GitHub Actions 发布的核心（`3c8cbbda9`，代码与 0.1.294 相同，无迁移，滚动）

- 第一个由 GitHub Actions 按 tag `core-v0.1.295` 构建、发在 Sub2API-Devs/sup2api Release 上的核心，清单不签名、摘要即清单原文的 sha256；内置插件版本与 0.1.294 相同，仍用插件密钥 sup2api-plugins-2026 签名（集群里已存的同版本插件包保持不变）。代码与线上 0.1.294 相同，用来验证从 GitHub 一键更新核心的整条流程。

### 核心 0.1.294：角色复制改为“合并”和“覆盖”（`1ca4d32de`，滚动，无迁移；只改控制台，网关保持 0.1.136，内置插件与 0.1.293 相同）

- **上线**：北京时间 16:22:48–16:23:54，计划 `8c9ca53ba5fb7a415d37bc913003ed64` rolling-v1 completed（清单 `013a7736…b918`，不签名，由网关 0.1.136 的 sub2api-release 生成），`/readyz`（ovh 3130 与 api.prophey.ai）全程 200。new-api 渠道 392 维持管理员 15:43:47 手动关闭的状态，没有动；不备份数据库。392 关着，15:52 之后没有请求，5xx 为 0；两节点日志 0 个 ERROR。核验：两节点核心 0.1.294；控制台 `/roles` 与其静态资源 200。**回滚**：用 0.1.293 清单 `cd41acb0…096b` 建 rolling 计划（schema 相同）。
- 用户 11-17 要求：“从角色复制”只保留两种方式，**合并**（保留现在的勾选，再把对方有的加进来）和**覆盖**（勾选变成跟对方一模一样），去掉交集；文案改得口语一些。覆盖时当前角色已经蕴含的来源范围直接取，可以收窄；来源里操作者不能授出的、关键权限和已移除的权限照旧不勾、在编辑器里列出，当前被它们蕴含的较窄范围保留。
- 角色页保存（权限或可分配清单）被“上级会管不了下级”（`owner_cannot_manage`，0.1.292）拒绝时，原因留在编辑器提示里并写出是哪个用户（#id），不再只弹一条很快消失的提示（CONTRACTS §103.3）。规则见 CONTRACTS“角色页从角色复制”。

### 网关 0.1.136（核心随 0.1.293，`eaf21e48`）：发布清单不再签名，只校验摘要（无核心迁移，滚动；网关手动换镜像）

- **上线**：北京时间 16:07:58–16:10:42。先手动换网关 0.1.136（镜像 `0e1cc8f9…`）：ccp 16:07:58 让出、16:08:01 排空、16:08:36 就绪；ovh 16:08:49 让出、16:08:58 就绪。新网关启动时 `updater.releases.manifest` 转成 `bytea`，已有发布的摘要与原文 sha256 一致，基线 0.1.292（`54bc00a9…`）照常。两节点都是 0.1.136 后用新网关导入不签名清单 `cd41acb0068c0588bf566c470a0775d1d5def9b8be6e85627fdf5855dae8096b`（预检 rolling-v1、无阻断，expected_revision 556），计划 `c72a712f4433b33b07698fc4aadc42f7` rolling-v1 completed（16:09:34→16:10:42，先 ccp 后 ovh），`/readyz`（ovh 3130 与 api.prophey.ai）全程 200。内置插件与 0.1.292 相同，9 个插件两节点 active、ready、restarts 0。
- 渠道与备份：没有关 392，也没有备份数据库。392 在发布前（15:43:47）已被人工关闭（`manual operation`），之前 15:10 起账号 126、127 有成批 502（upstream request failed），与本次发布无关；发布期间 sup2api 没有请求，5xx 0。
- 核验：`GET /system/update-check` 两条线带 `reason_code: no_release`，控制台“设置 → 在线更新”显示中文原因；节点页两节点核心 0.1.293、网关 0.1.136；两节点日志无 ERROR。
- 回滚：核心用 0.1.292 清单 `54bc00a9…a682` 建 rolling 计划（schema 相同）。基线已换成不签名的 0.1.293，网关不能再回到 0.1.135；网关出问题修复前进（之后可一键更新）。部署细节见 [OVH 部署记录](next/deploy/gateway/ovh/README.md)。

- **发布清单不再签名，只校验摘要**（用户决定；网关二进制、发布工具与流水线变更，随下一个网关版本生效；CONTRACTS §33、§102.10）：核心与网关清单以普通 JSON 发布，发布摘要是清单原文的 sha256，离线导入（`import -manifest`）用同一格式。网关信任配置的更新源（HTTPS 访问的 GitHub 仓库或配置的 HTTPS 地址；离线导入是 `release_origin`），清单和每个安装物按摘要与大小校验：防得住下载途中或镜像上的损坏与替换，防不住仓库、账号或来源本身被攻破。删除签名信封 `rc.SignedManifest` 与验签、网关配置 `trusted_keys`（写了也不读）、内置公钥目录 `release/trusted/`（含 `sup2api-ovh-2026`）、`sub2api-release keygen` 与 `--key`/`--key-id`；流水线的 `sign` 任务改名 `package`，不再需要 `SUB2API_RELEASE_SIGNING_KEY`、`SUB2API_RELEASE_KEY_ID`（可从环境 `release` 删除）。内置插件包仍用插件密钥签名，核心线仍要 `SUB2API_PLUGIN_SIGNING_KEY`、`SUB2API_PLUGIN_KEY_ID`：内置包导入集群插件库后，各节点（包括回滚到的旧核心）加载时重新验签，信任级别也来自签名。控制台的更新源说明改为“只填信任的仓库或地址”，不再提签名。
- **网关 schema**：`updater.releases.manifest` 由 `jsonb` 改成清单原文（`bytea`），只转换一次：已登记的签名发布取信封里的 payload（当初算摘要的那份字节），所有摘要不变，线上基线核心 0.1.292（`54bc00a9…a682`）照常作为基线。`signed_manifest` 改为可空、不再读写，只留给 0.1.135 在换网关期间或回滚后启动以前登记的发布；全部节点换上新网关后，下一个网关版本删除它。
- **从网关 0.1.135 过渡**：0.1.135 只认签名清单，装不了不签名的发布（核心一键更新也由网关校验，同样装不了），所以第一个不验签的网关要手动换镜像：先从节点 ccp、再主节点 ovh，每个节点先 `sub2api-gateway yield`，等 `/readyz` 503 且在途请求为 0 再重建容器（与 0.1.135 上线时相同）。新网关启动时转换 schema；之后核心与网关都能一键更新。新旧网关混跑期间两边都不要导入或应用更新：新网关导入的发布不带签名，0.1.135 读到这样的行会报错（发布列表整体 500）；0.1.135 导入的行按它重新序列化的字节存，与摘要对不上，新网关装不了，只能手动删行。网关回滚到 0.1.135 只在基线还是签名发布（如 0.1.292）时可行，回滚后发布列表因不签名的行报错；基线换成不签名的核心（0.1.293）之后就不能再回到 0.1.135，只能修复前进。节点本地 `manifests/<digest>` 里旧的签名信封会被新网关的清理当成空清单，上一版的 bundle 会被删掉，回滚核心时重新下载。
- 网关 0.1.136 同时带上 0.1.292 已写的检测原因代码 `reason_code`（控制台按代码显示中文/英文原因）。

### 核心 0.1.293：角色从其他角色复制授权（`eaf21e48`，只改控制台，无迁移，滚动；与网关 0.1.136 同批上线）

- **从角色复制**：角色与权限页编辑一个角色时，新按钮“从角色复制”选一个来源角色（不含超级管理员角色），按“并集”（把来源的权限加到当前勾选上，已勾选的保留）或“交集”（只保留两边都有的，其余取消勾选）改编辑器里的勾选，点“保存”后才写入，保存时照常检查不能超出操作者（§43.6）。按动作比较范围：`account:read:own` 与 `account:read:team` 的并集是 `team`，`account:read` 与 `account:read:own` 的交集是 `own`。操作者不能授出的、关键（与整组勾选一样只能单独勾）和已移除的权限不复制，分三类列在编辑器提示里；交集里分组与单个账号相交保留为“分组内的该账号”。规则见 CONTRACTS“角色页从角色复制”。代理供应商等角色仍是独立角色，之后加给 user、supplier 的权限不会自动跟到代理，需要时在代理角色上用它复制（用户 11-17 定）。

### 核心 0.1.292：代理供应商、team 范围、账号所属（`e3f5d36aa`，迁移 0103，primary-first 停服；网关保持 0.1.135，内置插件与 0.1.291 相同）

- **上线**：北京时间 15:09:58–15:11:03，计划 `09029830db9caf041b0e90f3e5917920` primary-first-v1 completed（清单 `54bc00a9…a682`，maintenance）；**停服约 10 秒**（`/readyz` 503：api.prophey.ai 15:10:12.9→15:10:23.0，ovh 3130 15:10:12.7→15:10:22.7）；迁移 0103 于 15:10:17 应用，schema `d78ba831…333c` → `ab35f2f6…187d`。new-api 渠道 392 没有关（用户在决策卡上选“发布，不关 392”），不备份数据库。升级前预检 ①②③ 都干净：没有 key 为 `supplier_agent` 的自定义角色，没有能分配供应商的自定义角色，user、supplier 的核心授予与默认值相同（supplier 由升级补上 `usage:account:read:own`）。5xx：发布前 14:40–15:09:58 共 2496 次 0 个，计划期间 42 次 0 个（15 个 499 是停服时客户端断开），之后 0 个。核验：两节点核心 0.1.292；`schema_migrations` 有 `0103_user_owner.sql`；内置角色 `supplier_agent` 已建（20 条核心授予，含 `account:read:team`、`usage:account:read:team`、`user:read/create/update:team`）；129 个账号的 `owner_id` 全部回填（空值 0，`created_by` 本来就没有空的）；9 个内置插件不变。**回滚**：不能回退（网关拒绝跨 schema，0.1.291 也拒绝带 0103 记录的库），线上出问题修复前进。
契约见 CONTRACTS §103。

- **账号所属**：账号新增“所属”（`accounts.owner_id`），表示账号属于哪个用户。新建时就是创建者，管理员可以用 `PUT /accounts/:id/owner` 改成别的用户（新权限 `account:owner:update`，admin 自动获得，operator、供应商没有；审计 `account.owner`）。“创建者”只记录谁建的，不再决定归属：供应商的“自己的账号”、账号列表“只看我的”、管理员停用锁定、插件账号路由都改按所属判断，管理员把账号改给别人后，原创建者就看不到、改不了它。账号 JSON 加 `owner_id`、`owner_email`，列表可按 `owner_id=` 筛选。代理不变，仍按创建者。
- **新角色“代理供应商”（`supplier_agent`）**：普通用户和供应商的全部能力（只给这一个角色就够；插件权限：升级时取普通用户、供应商两个角色当时实际持有的插件授予，同意页去掉的、待复核的不给，之后新装的插件按 manifest 给普通用户、供应商的默认值一并给它），加上管理挂在自己名下的用户（下级，最多 8 层，含已删除的用户）：读、建、改下级用户并给他们分配供应商或代理供应商角色，只读下级的账号（不能改、测、看凭证，看不到下级的代理）和这些账号的使用记录。不能删除用户、重置密码。admin 和超管能分配它，operator 不能（也就不能修改、停用持有它的用户）。
- **新权限范围 `team`**（“自己及下级”）：`account:*`、`proxy:*`、`usage:account:read`、`user:read/create/update` 可带 `:team`（`account:create` 不行）；`user:read/create/update` 只接受全部与 team。下级是上级关系下的整棵子树（链最多 8 层）、含已删除的用户：每个用户存着自己的上级路径（`users.owner_path`），“A 的下级”就是路径含 A 的用户，由每条查询自己用一条走 GIN 索引的子查询读出，不缓存、不预先展开，改上级提交后各节点的权限判断、列表与详情立即生效（账号侧概览与汇总除外，见下文“账号侧使用记录”）。只有 team 范围用户权限的人只能管理（改资料、分配角色）自己的下级，不能对自己或别人操作。
- **新权限 `usage:account:read`**（敏感，看范围内账号服务过的请求，只给白名单字段）：供应商默认 `:own`（`rev` 2，有人持有的只补缺），operator 默认全部。侧栏新增“账号用量概览”“账号日志”，持有全站使用记录权限的人（admin、operator、超管）只看到全站的两项。
- **账号侧使用记录**：新接口 `/account-usage`（列表、`/summary`、`/overview`、`/realtime`、`/export`、`/:id`），给持有 `usage:account:read` 的人看自己范围内的账号（含已删除的账号）服务过的请求。只返回白名单字段：没有用户、API 密钥、分组、IP、收费金额（只有原价 `standard_cost`）、错误详情；调用链里范围外的账号只显示编号；用户、密钥、分组、IP 等筛选和分组一律 400 `not_allowed`。概览和汇总按调用者的范围在每个节点的进程里缓存，改用户上级或账号所属不让缓存失效，这两项在各节点上最多滞后 30 秒；列表、详情、导出与权限判断立即生效。`/usage` 不变。
- **用户的上级**（`users.owner_id`）：用户 JSON 加 `owner_id`、`owner_email`（上级已删除时仍显示邮箱）。新建、修改用户可传 `owner_id`（`0` 为无）：管理员可以指定任何人或无；代理供应商只能挂在自己名下，不传时也是自己。用户列表、详情、修改和实体查找（`/lookup/users`）都按调用者的范围：代理供应商只看得到、改得了下级，别的用户（包括自己）一律 404；列表新增筛选 `owner_id=<id>|none` 和 `direct=true`（只看直属下级）。上级不能是自己或自己的下级，链最多 8 层（含已删除的用户），上级必须按角色管得了该用户（否则 400 `owner_cannot_manage`，之后给该用户加上级管不了的角色，或改角色的权限、可分配清单、恢复默认使某个上级管不了它的下级，也一样拒绝，字段是 `permission_keys`、`role_keys` 或插件矩阵的 `roles.<角色>`）；改上级时操作者要管得了新旧上级以及它们之上的每一级（自己和自己之上的除外），所以 operator 不能借供应商把用户挪进或挪出代理供应商的下级；改上级时连同该用户下面整棵子树的路径一起在同一事务里改写，并发的两次改动不会成环；有下级的用户不能被硬删除（外键，用户本来只软删除）；代理供应商指定别人当上级一律 403，不会因用户是否存在而得到不同的回答；改上级审计 `user.owner`。
- **控制台**：权限选择器加“自己及下级的”（只在权限接受 team 时出现；用户权限只有“全部”和它）。用户列表加“所属”列和所属筛选，team 范围的人多一个“仅直属”；能管全部用户的人新建、编辑用户时可以指定所属，team 范围的人新建的用户归自己；新建用户总是明确提交角色：权限覆盖“用户”角色时默认勾选它（服务端允许任何创建者给无角色的新用户这个角色），team 范围的人再默认勾选可分配的“供应商”，勾选“供应商”时带上“用户”，不会退而默认勾选别的角色；只有 team 范围的人看不到删除和重置密码。账号列表加“所属”列（全部与 team 范围的人可见）和所属筛选，team 范围的人多一个“只看下级的”；有 `account:owner:update` 的人在账号操作里“更改所属”；“创建者”列与筛选照旧只给全部范围的人；持有 team 范围操作权限（如自定义角色的 `account:update:team`）的人在列表里下级的账号上也能看到对应操作，由服务端判断。新菜单“账号用量概览”“账号日志”（`/account-usage`，有 `usage:account:read`、没有 `usage:all:read` 的人可见）：按账号统计，账号名取自记录（已删除的账号也有名字），只显示白名单字段，费用按标准价（日志的统计条只有一项“原价”），没有用户、密钥、分组、IP 与计费信息。`/account-usage` 是新的控制台页面根，插件的 GET / HEAD 网关端点不能以它开头（`manifest.ConsoleSegments`）。
- **插件 SDK 新包 `sdk/hierarchy`**：在插件自己的表上存树（层级）：表按约定有父列和 `bigint[]` 路径列（GIN 索引），`Tree.Move` 在一个事务里检查自己、成环、找不到与最大深度并改写整棵子树的路径（锁住所涉两棵树的根行，同一棵树的移动依次进行），`Ancestors` 读路径，`Below` 是“某些节点之下的行”的子查询。核心的用户上级是它的第一个使用者；它不读核心的用户树，Host API 不变（CONTRACTS §2“插件数据库”、§103.2）。
- **`sub2api dev` 的内存 Redis 按时过期键**：进程内 miniredis 原来从不推进时钟，带 TTL 的键（冷却、会话、并发槽位、锁）永远不到期，账号冷却后一直不被调度。现在每 100ms 按墙钟推进一次（CONTRACTS §47）。单机 e2e 的 `TestGatewayFailoverAndCooldown` 因此能等到冷却结束；它对 401 之后状态的旧断言（`disabled`/`error`）一并改为 `auto_disabled`（§42）。e2e AC23 去掉供应商建账号时传的分组（供应商没有 `account:group:bind`），own 范围下 `created_by` 的断言改为“在范围内收窄”（§21.0）。
- **修复**：不是全部范围的人建、改、测账号带 `proxy_id` 时，读不到它可引用的代理范围（授权读库失败）原来当作没有代理，回 400 `proxy_id` `not_found`，现在回 503（CONTRACTS §103.2）。
- 更新检测结果的原因按代码显示中文/英文：`GET /system/update-check` 每条线新增 `reason_code`（`no_release`、`version_conflict`、`incompatible`，契约 §102），控制台不再直接显示“the update source has no stable … release”之类的英文原文。网关二进制变更，随下一个网关版本生效；网关 0.1.135 不带该字段，控制台照旧显示它的英文原因。

**迁移 0103**（`0103_user_owner.sql`，可重跑，只加列、约束和索引）：`users.owner_id`（外键、不能指向自己、部分索引）、`users.owner_path`（`bigint[] NOT NULL DEFAULT '{}'`，按 `owner_id` 递归算出已有行的路径，只改不同的行，重跑结果相同；最后一个必须等于 `owner_id` 的约束；GIN 索引）与 `accounts.owner_id`（外键、部分索引），`accounts.owner_id` 按 `created_by` 回填，重跑只补仍为空的行，不改已改过的所属。

**发布**：核心 0.1.292 带迁移 0103，走 `primary-first-v1`：旧核心建账号不写 `owner_id`，迁移之后不能再有旧核心建账号，所以不用滚动升级。0103 只加列、约束、索引，算出用户的上级路径（线上还没有上级，全是空路径）并回填 `accounts.owner_id = created_by`（只填空的，重跑不改已改过的所属，也不改账号的其他列和额度快照）；5 万用户、2 万账号的合成库上整个迁移约 0.36 秒（几乎都是回填），用户路径的计算、约束与 GIN 索引在 5 万用户上另加约 0.06 秒，已迁移的库重跑约 10 毫秒。**升级前预检**（在主库上执行，任何一项有结果先处理再建升级计划）：① `SELECT id, key FROM roles WHERE key = 'supplier_agent' AND NOT builtin;` 有行时，新核心在迁移之后启动同步失败（`builtinKeyConflict`，日志给出改名 SQL），主节点起不来、集群停在维护：先在线上改名，`BEGIN; UPDATE authz_meta SET version = version + 1, policy_version = policy_version + 1 WHERE id = 1; UPDATE casbin_rule SET v0 = 'r:supplier_agent_custom' WHERE ptype = 'p' AND v0 = 'r:supplier_agent'; UPDATE casbin_rule SET v1 = 'r:supplier_agent_custom' WHERE ptype = 'g' AND v1 = 'r:supplier_agent'; UPDATE roles SET key = 'supplier_agent_custom' WHERE id = <id>; COMMIT;`（授予与持有者跟着走；已经卡在维护时同样改名后 `sub2api-gateway resume`）；② `SELECT r.key FROM roles r JOIN role_assignable_roles ra ON ra.role_id = r.id JOIN roles s ON s.id = ra.assignable_role_id WHERE s.key = 'supplier' AND NOT r.builtin;` 列出能分配供应商的自定义角色：升级后 supplier 多了 `usage:account:read:own`（`rev` 2），持有这些角色的人自己没有它就不能再分配、管理供应商（`within`），要给该角色加 `usage:account:read:own`（admin、operator 已自带）；③ user、supplier 角色的核心授予与默认值不同时：supplier 有人持有，升级时补回缺少的全部默认权限（包括管理员删掉的，审计 `authz.sync.grant` `defaults_rev = 2`），多出的授予保留；代理供应商的核心权限按代码默认值，持有者的授予超出它（user、supplier 多出的权限或别的角色）时代理管不了这些用户（403 `missing`），需要时给 supplier_agent 加上同样的权限。**回退**：托管部署不能经升级计划回到 0.1.291（网关拒绝跨 schema），0.1.291 核心也拒绝带 0103 记录的库（`database includes migrations unknown to this core`），线上出问题修复前进。非托管部署实测 0.1.291 能在迁移过 0103 的库上照常运行（新列可空或有默认值，旧核心建用户不碰上级，按 `created_by` 判断，改过所属的账号回到创建者名下）；这期间旧核心新建的账号 `owner_id` 为空，再升到 0.1.292 前删掉 `schema_migrations` 里的 `0103_user_owner.sql`，启动时重跑 0103 补上。

### 核心 0.1.291 + 网关 0.1.135：删除为网关 0.1.133 与回退到 0.1.288 保留的代码，修正升级预检误报（`a0eac3c38`，滚动；无核心迁移，内置插件与 0.1.290 相同）

0.1.290 已在所有节点上线（核心 0.1.290、网关外壳 0.1.134），升级前的备份已删除，不能再回到 0.1.288。按“迁移完成后不留兼容代码”，删除只为外壳 0.1.133、核心 0.1.288 和这次回退保留的部分（CONTRACTS §101.3）。

- **上线**：北京时间 03:55:33–03:58:27。核心：计划 `8041bf318cb8884029391dee3061d87f` rolling-v1 completed（清单 `5a0fff61…3824`，03:55:33→03:56:41，先 ccp 后 ovh），`/readyz`（ovh 3130 与 api.prophey.ai）全程 200。网关：镜像 `sup2api-gateway:0.1.135` 逐个节点手动更换（先从节点 ccp 03:57:15–03:57:53，再主节点 ovh 03:58:10–03:58:27），每个节点先 `sub2api-gateway yield` 等 `/readyz` 503 且在途请求为 0 再重建容器；两节点 `updater.nodes.gateway_version` = 0.1.135、`self_update` = true。
- new-api 渠道 392 没有关（滚动发布，用户 11-12 要求）；不备份数据库。03:30–04:08 的请求 5xx 为 0（发布前 243 次、滚动与换网关期间 17 次、之后到 04:08 共 45 次）。
- 首次更新检测（03:59:27，默认来源 GitHub `Sub2API-Devs/sup2api`）两条线都返回“the update source has no stable core/gateway release”：还没有 `core-v*`、`gateway-v*` Release，节点也没有发布流水线的公钥，属预期。
- 回滚：核心用 0.1.290 清单 `8823ac9e…bb32` 建 rolling 计划（schema 相同）；网关把节点 `.env` 的 `GATEWAY_IMAGE` 改回 `sup2api-gateway:0.1.134` 后同样先让出再重建（0.1.134 启动时把空的 `cpu_percent` 列加回来，不影响服务）。部署细节见 [OVH 部署记录](next/deploy/gateway/ovh/README.md)。

- **托管核心必须有管理 socket 令牌**：`SUB2API_MANAGED=true` 时没有 `SUB2API_UPDATER_TOKEN_FILE`、文件读不到或内容不是 64 位十六进制，核心启动失败；转发升级接口与插件包读写总是带令牌，不再有“没有令牌就不带”的分支。非托管核心既不读这个变量也不读 `UPDATER_SOCKET`：升级接口返回 503 `updater_unavailable`，插件包存本地目录。线上的外壳 0.1.134（以及之前的 0.1.133）总是传这个变量并在启动核心前写好令牌文件，不需要改配置。
- **核心不再声明 `drain.graceful`**：`runtimecontract.Hello` 去掉 `capabilities` 与 `CapabilityGracefulDrain`，只有外壳 0.1.133 看它。`DrainRequest.graceful` 照旧：外壳 0.1.134 起按需要发送，核心照样让在途请求跑完。
- **网关外壳 schema 删除 `updater.nodes.cpu_percent`**（`DROP COLUMN IF EXISTS`）：只有外壳 0.1.133 读写这一列，0.1.134 不读。外壳启动核心时总是传令牌文件路径，不再判断它是否为空。
- **删除 0.1.290 的发布与回退手册**：`next/deploy/rollback/0.1.290-release.md`、`0.1.290-casbin-down.md/.sql`、`0.1.290-session-down.md`、`0.1.290-effective-permissions.sql` 只服务那次已完成的单向升级，删除（原文用 `git show 91e0c26bc:next/deploy/rollback/<文件名>` 读取）；只为它们存在的测试 `TestEffectivePermissionsScript`、`TestCasbinRuleOneWay` 与从 0.1.288 升级的 `TestManagedUpgradeFromProductionResumesWithTheSamePermit` 一并删除，后者固定的线上 schema 契约改为 0.1.290 的（迁移到 0102，`d78ba831…333c`，`TestReleasedMigrationsKeepTheProductionSchema`）。回到 0.1.285 的 `0.1.286-authz-down.md/.sql` 与 `TestAuthzHardeningRollback` 同样不再适用，一并删除，`next/deploy/rollback/` 现在为空（下一次单向发布再建）。已应用的迁移 0097、0098、0100–0102 的注释里仍写着这些文件名（迁移文件不能再改）。
- `next/deploy/gateway/.env.example` 去掉外壳 0.1.134 起不再读取的 `SUB2API_ALLOW_TOKENLESS_MANAGEMENT`。
- **rolling-v1 不再检查节点的 `rolling` 标记**（网关）：外壳 0.1.133 起都登记 `rolling=true`，资格只看签名策略、schema 不变与至少两个节点在服务。0.1.135 照常写 true、不再读；列保留，换外壳期间的 0.1.134 协调者还读它。
- **升级预检不再把刚启动的托管核心当成未托管**（网关）：预检、回退到基线和迁移屏障共用的“未托管核心”检查用心跳缓存的节点目录核对 Redis 里的核心登记，而这份快照早于本节点这次心跳写入的新 `core_boot_id`，核心重启后可能要再过一个心跳才不误报 `unmanaged or unrecognized active core`。改为从 PG 读启用节点的 `core_boot_id`；核心在 Redis 登记后、外壳下一次心跳前仍会被报出，误报不超过一个心跳（外壳 0.1.132 起有这个问题）。
- **真实核心测试 `TestRealCore*` 恢复可跑**：harness 给核心传它实际读取的 `DATABASE_URL`/`REDIS_URL`（原来是核心不读的 `SUB2API_` 前缀名）；清理测试库时一并删除核心为它建的插件数据库角色（角色属于整个 PostgreSQL 集群，留下来下一个测试装内置插件会 `plugin_db_role_conflict`）；滚动升级测试等内置插件 rollout 结束再预检；测试 API 客户端遇到 `verification_required` 用密码完成二次验证后重发；Responses WebSocket 测试按“优先级越大越先用”（2026-11-09 起）让被拒的账号先被选中；核心监听端口选在内核临时端口范围之下，避免被测试自己的出站连接占用；`next/deploy/ci/check.sh` 构建的两个测试核心改为 0.1.900/0.1.901，落在内置插件 `hostCompat`（`>=0.1.290 <0.2.0`）里。
- 发布流水线：核心与网关改由 GitHub Actions（`.github/workflows/next-release.yml`）按 `core-v*`、`gateway-v*` tag 构建 linux/amd64 与 linux/arm64、在受保护环境 `release` 里签名、先草稿后发布 GitHub Release；网关另推多架构镜像 `ghcr.io/<owner>/sup2api-gateway`。`sub2api-release` 新增 `pack --platform`（多平台一个清单）、`pack-gateway`、`mirror`、`pubkey`；删除 `deploy/gateway/github/prepare-assets.py`。
- 版本检测与一键更新（网关与核心同版发布；契约 CONTRACTS §102）：网关从更新源检测核心与网关两条线的新稳定版，控制台“版本与更新”面板分两条线显示，管理员点“一键更新”后导入验签过的发布、预检并建升级计划，从不自动升级。更新源在“设置 → 在线更新”：GitHub 仓库（默认 `Sub2API-Devs/sup2api`，私有仓库可填只读令牌）或带 `releases.json` 索引的 HTTPS 目录（可选 Bearer 密钥）；密钥只在把来源标为私有后填写（GitHub 来源旁有“在 GitHub 创建令牌”链接，打开预填好只读 Contents 权限、不过期的细粒度令牌页面），只写不读，用 `SUB2API_MASTER_KEY` 加密保存，只发给 `api.github.com` 或该目录的源站。网关一键更新用新计划策略 `gateway-rolling-v1`（逐个节点换网关二进制，核心不变；已是目标版本的节点不进计划、照常服务；单节点约 10 秒中断，需确认），可回滚（`gateway-rollback-v1`）。预检阻断项与确认原因按代码显示中文或英文说明。
  - 接口：新增 `POST /system/updates/apply`（`system:update:execute` + 二次验证）；`PUT /system/update-source` 改为整体替换 `{enabled, kind, repository, url, secret?}`；`GET /system/update-check` 返回 `core`、`gateway` 两条线。`PUT` 响应带 `changed`、`secret_change`，什么都没改时不写审计；预检与一键更新的阻断项、确认原因另带代码（`blocker_codes`、`reason_codes`）。核心转发 `update-check` 与一键更新时最多等 4 分钟（其他升级接口 60 秒）。删除 `POST /system/releases/import` 与审计 `system.release.import`，新增审计 `system.update.apply`。GitHub 来源翻页读最新 500 个 Release。只认 `core-v*`、`gateway-v*` tag 的 Release，不再读 `v*` tag 的 `releases/latest`。
  - 网关 schema（启动时幂等追加，无核心迁移）：`updater.clusters` 加检测开关（默认打开）、来源类型、URL、加密密钥列，原来表示“关闭”的空 `update_repository` 改成默认仓库，所以换上本版网关后所有集群都开始检测，不想检测要在设置里关掉；新表 `updater.update_checks`；`updater.nodes` 加 `gateway_version`、`self_update`；`updater.releases` 加 `line`、`source_assets`、`source_locator`：下载时按导入时的来源定位校验，开关检测、重存令牌不影响进行中的计划，改了仓库或 URL 后之前导入的发布要重新一键更新。
  - 网关：新子命令 `sub2api-gateway version`；新配置 `allow_private_update_sources`（`url` 来源允许内网地址）；已安装的网关放在 `<root>/gateway/<版本>/`，`<root>/gateway/current` 指定启动哪一版（换了更新的镜像时镜像自带的版本优先，只记 INFO）。第一次换上本版网关仍按镜像手动换；之后各节点都报告版本并能自更新时才出现网关的一键更新。`release_origin` 与 `import -manifest` 保留给离线发布。

**发布**：两条线互不依赖，顺序不限。核心 0.1.291 没有迁移，可以在外壳 0.1.134 下走 `rolling-v1`；外壳 0.1.134 照常发 `graceful`、传令牌文件。网关 0.1.135 按部署记录逐个节点更换，它照常驱动核心 0.1.290（外壳不检查 `capabilities`，多出的字段忽略）；换外壳期间 0.1.134 重启时会把空的 `cpu_percent` 加回来，之后的 0.1.135 启动时再删掉，都不影响服务。

### 核心 0.1.290 + 插件 + 网关 0.1.134：插件权限声明、Casbin 权限存储、Valkey 控制台会话、GORM、删除 CCGateway（`e3906cc68`，迁移 0099–0102，单向，停服发布，所有人重新登录）

- **上线**：北京时间 00:25:42–00:26:44，计划 `c50106034b2ed8086cdecf03deb4e6a4` primary-first-v1 completed（清单 `8823ac9e…bb32`）；**停服约 9 秒**（`/readyz` 503：api.prophey.ai 00:25:58.3→00:26:07.3，ovh 3130 00:25:58.2→00:26:08.2）；迁移 0099–0102 于 00:26:02 应用（连接池打开到 schema 校验通过约 0.35 秒）。内置插件 00:27:18 全部升到新版本（见下文“插件版本”）。之后两节点换上网关外壳 0.1.134（ccp 00:28:06–00:28:42，ovh 00:29:00–00:29:09），compose 去掉 `SUB2API_JWT_SECRET`。
- **渠道与备份**：用户选择“先关 392，切完恢复”：new-api 渠道 392 00:18:04 在控制台关闭，00:30:10 恢复；关闭期间 sup2api 无流量。用户选择“备份一次，确认后删”：00:24:20–00:25:27 在 ovh 全库 `pg_dump`（含 events，497 MB），确认发布无误后删除。
- **核验**：有效权限升级前后逐行相同（82 行）；casbin `p` 103、`g` 10，超管 1 个；JWT 三张表、CCGateway 的表和插件行已删除（ccgateway 记入 `plugin_key_retirements`，104 个已软删除账号与 46388 条使用记录保留）；失败策略 revision 6→7，去掉 8 个只有 CCGateway 会回的关键词；超管登录拿到 `s2s_` 令牌、没有 refresh token，`POST /auth/refresh` 404，登出后 401；00:30:10 起 5xx 只有 1 次上游 529。
- 发布前在 11-16 22:10 的生产副本上完整演练（迁移 0.8 秒、0102 重跑不变、全套冒烟通过）。部署细节见 OVH 部署记录。


一个发布单元，从线上 0.1.288（schema 0098）直接升级，四个迁移在同一次升级里依次执行。插件权限这部分开发时按 0.1.289 规划，**0.1.289 没有单独发布**。全部内置插件的 `hostCompat` 都是 `>=0.1.290 <0.2.0`；清单检查不再按用到的功能核对 `hostCompat`/`hostUICompat` 的核心下限，SDK 也不再为旧核心降级或报 `Unimplemented`（0.1.290 之前的核心不会与它同时运行）。步骤见当时的发布手册（已删除，`git show 91e0c26bc:next/deploy/rollback/0.1.290-release.md`）。

**发布**：单向，停服。发布前在生产副本上演练，用当时的 `0.1.290-effective-permissions.sql`（已删除，`git show 91e0c26bc:next/deploy/rollback/0.1.290-effective-permissions.sql`）逐个用户比较升级前后的有效权限，结果必须完全相同。托管部署在建升级计划**之前**备份整个数据库，然后建 `primary-first-v1` 计划：各从节点先把入口转发到主节点再停掉核心，主节点最后进入维护（停服从这里开始）、停掉旧核心，带迁移许可启动新版本，执行 0099–0102 并恢复服务（停服到这里结束），最后从节点启动新版本。计划从停从节点到迁移之间不停顿，备份之后、维护开始之前的写入在回退时会丢失。非托管部署先停掉全部节点（顺序不限），再备份，然后启动一个节点执行迁移，再启动其余节点。上一版签发的登录全部作废，所有人重新登录。事务级 advisory 锁的 id 全部换了（见下文“数据库访问改用 GORM”），新旧核心同时运行时彼此不互斥，所以只能停服升级：0.1.288 与 0.1.290 的核心任何时候都不能同时连着同一个库。

**升级停在中途**（例如 0100 因为多个超管被拒，此时 0099 已提交）：托管部署里 0.1.288 和 0.1.290 都不在这个库上提供服务，集群停在维护状态；按报错修复数据后，用同一个计划继续（`sub2api-gateway resume`），或者从备份恢复。

**回退**：目标是 0.1.288，只能从升级前的备份恢复，升级后的写入全部丢失；Valkey 不用清理。网关外壳也一起回到 0.1.288 时的版本（镜像、compose 和 `.env`，和数据库一起备份）；本次的外壳不能运行 0.1.288，升级计划在原来的外壳下执行，完成后再换外壳。没有反向脚本，也没有运行时开关；网关不允许跨 schema 回退，线上出问题首选修复前进。

#### 插件权限声明与角色分配（迁移 0099）

设计见 `next/docs/plugin-permissions/`，契约见 CONTRACTS §4“插件权限”、§5.2、§5.7、§5.8、§21.0“插件资源范围”。

- **插件权限按“权限 × 角色”矩阵分配**：安装、升级确认页和插件详情新的“权限”标签用同一个矩阵。插件详情的“授权”标签改名“权限”（旧链接 `?tab=grants` 自动跳到 `?tab=permissions`），分两部分：插件申请的访问权限（原“授权”，新增“收窄”和“重新授予”），以及插件提供给用户的权限 × 角色，可以直接勾选保存（只提交改动的角色；有未保存的修改时切换标签或离开页面会先确认）。角色编辑页的插件权限按插件声明的分组显示，标出低 / 敏感 / 关键三级风险，内置角色上标出与插件建议不同的项，可以“恢复插件建议”（只改编辑框，保存才生效）。
- **宿主权限收窄、重新授予**：`PUT /plugins/:key/grants/:permission`。收窄（列表型范围，每个列表至少留一项）只要 `plugin:manage`；已撤销、被拒的可以重新授予，要 `plugin:install`（与安装同意相同），并按风险要 `plugin:grant:high`/`critical`。两者都要二次验证，超出插件申请的范围被拒（`scope_too_wide`）。
- **插件资源范围**：插件可以给权限声明范围，角色可以只拿“全部”“自己创建的”或指定的几项（如某几个审核流程）；角色编辑页从 `GET /plugins/:key/scope-options` 选候选。核心转发插件路由时按范围放行、判 `scopeFrom` 指向的值，并把调用者的范围交给插件（`action_scope`）。本次的内置插件都还没有声明范围。
- **风险等级取代敏感标记**：权限分 low / sensitive / critical 三级；critical 等同核心的超管专属，安装时只有超管能授给角色、不进任何默认值。内置插件：`moderation:exempt` 改为 critical（新部署只有超管持有，线上已有的持有者保留）；`claude_oauth:manage`、`codex:manage`、`moderation:read` 提为 sensitive（只影响以后新建 key 的自动授予与升级是否要确认，已有授权不变）；默认授予的角色不变。
- 控制台 UI 3.16。

**行为变化**（外部脚本、插件作者需要留意）：

- `GET /permissions`、安装审查 `review`、`RoleGrant` 的 JSON 去掉 `sensitive`，改为 `risk`。同意请求的 `new_permission_roles` 改为 `{本地 key: {角色: true | [范围]}}`，旧的数组写法返回 400，`role_keys_for_new_permissions` 不再读取。
- 默认或继承的授予给了同意者不能指定的角色时，不再 403，改为挂起待复核（插件详情顶部的待确认授予），首次安装也一样；显式指定不能指定的角色仍 403。
- 插件新版本不再声明的权限标为“已移除”（以前直接删除）：授予保留但不生效，再次声明时原样恢复，不重新套默认值。标记和恢复各写一条审计（`authz.sync.remove` / `authz.sync.revive`，列出持有的角色）。插件升级收窄了权限范围（不再允许“自己创建的”、删掉某个可选值）时，不再接受的范围授予在新版本激活时删除；新版本只是同意、还没激活时，正在运行的旧版本的授予不受影响。角色编辑页可以取消勾选已移除的权限；通过 API 保存角色（`PUT /roles/:id/permissions`、`PUT /permissions/plugins/:plugin`）时不带上已移除的 key，会删掉这些授予。
- 角色编辑页禁用编辑者自己没有的权限，核心权限也一样（以前能勾选，保存时才被拒）。插件停用期间它的权限不生效，但授予照常算持有：持有者仍可在矩阵、角色页授出和修改。
- 插件菜单、页面、slot 按“任意范围持有”显示；iframe 桥 `permissions.check(本地 key)` 对不带范围的 key 只要持有任一范围即为 true，带范围的 key 按蕴含判断（持有全部范围也为 true，与服务端一致）。
- 安装审查按查看者计算：同一个 URL，不同的人看到的“能否指定”“会挂起”不同。没有 `role:read` 的查看者看不到旧 key 由哪些角色持有（`removed_user_permissions[].holders`、复活和改名行的格子初值与“会挂起”标记、继承来的 `new_role_grants`、插件列表与详情里继承来的待复核授予都省略）。
- **并发保存不再互相覆盖**：角色对象和插件权限矩阵带每个角色的修订号 `revision`；保存时带上读到的修订号，期间别人改过这个角色就返回 409 `version_conflict`，不写入；不带不检查。控制台收到后自动重读，只把自己改过的部分（名称、描述、权限、可分配清单逐项）合并到别人的版本上；别人也改了同一项时不覆盖，提示核对后再保存。细节见下文 Casbin 一节的“并发保存角色”。
- 通过角色编辑（新建角色、改角色权限、插件权限矩阵）**新授出关键（critical）插件权限**要二次验证，与安装同意、复核确认一致；只保留或撤销不需要。
- 角色权限保存的审计（`role.permissions`）记下删掉的权限（`removed`，含已移除的插件权限），插件矩阵保存另记该插件上的 `before`/`after`。
- 同意请求的 `new_permission_roles` 列出的权限，对改名继承同样生效：列出的角色以覆盖为准，没列的角色不继承（以前继承一律照常）；确认页上继承来的格子可以逐格修改。
- 暂存升级（另一个版本还在运行）的同意不再提前生效：新版本才有的权限建成“暂存”（`status = 'staged'`，不生效，停用再启用运行版本也不会打开；权限列表、插件权限矩阵、角色页都不显示，角色保存也不能授予或删除它的授予，只在安装审查页显示），重新声明的已移除权限不恢复、范围授予不裁剪，都等激活时再处理；新旧都声明的权限风险取两者较高的，范围和默认值仍按运行版本。之后再同意别的版本时，上一次暂存的权限连同授予作废（审计 `authz.sync.discard`），按新版本的建议重新结算。同意之后、激活之前旧 key 新增的持有者，在停用旧 key 的那次激活时列为待复核授予（审计 `plugin.role_grants.carry`），以后的升级不再重提。
- 插件路由的 `scopeFrom` 与账号路由的 `accounts.from`：query 参数名不分大小写匹配，每个值都校验；JSON body 里同名字段（不分大小写）出现多次返回 400 `duplicate`。
- 重新授予宿主权限（`PUT /plugins/:key/grants/:permission`）需要 `plugin:install`；请求体总是读取，不再依赖 `Content-Length`（以前分块传输的收窄请求会被当成“授予到清单申请的范围”）。
- 清单的 `defaults` 省略时不授予任何角色（以前 `defaultRoles` 省略时给 `admin`）。

**迁移 0099**（`0099_plugin_permission_meta.sql`，可重跑）：`permissions` 加 `risk`、`requires`、`group_key`、`group_label`、`group_sort`、`scope`、`defaults` 七列与约束 `permissions_risk_check`，`scope_type` 加宽到 `varchar(40)`，`risk` 按 `sensitive` 回填（`sensitive` 列由 0100 删除）。

**第三方插件不兼容**（不做旧字段兼容）：清单里还有 `userPermissions[].sensitive` 或 `defaultRoles` 的，打包和上传都被拒（`unsupported`），要改用 `risk`、`defaults`；用了新字段（`group`、`risk`、`requires`、`scope`、`defaults`、`permissionGroups`、`routes[].scopeFrom`）的插件只能装在 0.1.290 及以后的核心上。清单检查另要求：权限声明了 `scope` 的非 GET 路由必须写 `scopeFrom`（`required`）；`inheritFrom` 只能指向本清单已不再声明的 key（`invalid_value`）。已安装（含已上传、待同意）的旧版本照常运行和同意，但旧字段不再读取：同步时风险按 low 写入，新建的权限不授予任何角色。

**内置插件**：9 个声明了用户权限的插件（anthropic、claude-oauth、codex、dynweight、growth、guard、moderation、payment、volcengine）的清单已改用 `risk`/`defaults`，`hostCompat` 升到 `>=0.1.290 <0.2.0`，需要核心 ≥0.1.290；版本见下文“插件版本”。被管理员停用的内置插件不会自动升级（只升级已启用的），重新启用之前目录停在迁移回填的状态（风险只按旧的 `sensitive` 回填，没有 `defaults` 和分组，`moderation:exempt` 仍是 low）；已安装的旧格式版本再次同意或激活时风险按 low 写入，内置插件也一样（暂存同意取新旧较高的风险，不受影响）。

#### 权限改由 Casbin 判断，授予只存 `casbin_rule`（迁移 0100）

契约见 CONTRACTS §99。用户可见的权限不变：同样的角色、授予得到同样的结果。

- **存储**：迁移 0100 把 `role_permissions`、`role_permission_scopes`、`user_roles` 与超管标志转换成新表 `casbin_rule`（Casbin gorm-adapter 的列布局）的行，然后删除这三张表和 `permissions.sensitive`；之后所有授予与角色指派只写 `casbin_rule`（核心在业务事务里写，不经 Casbin 的管理 API）。已移除、已停用的权限的授予与软删除用户的角色照常保留。
- **判断**：每个节点一个 Casbin enforcer（`SyncedCachedEnforcer`，Casbin 自带的角色管理器），装入 active 权限的授予与超管行，用户的角色在第一次被问到时按需读入（最多记住 5 万个用户，10 万用户的库重载一次只要几毫秒）；每个权限判断都是 Casbin 的 `Enforce`（经它的决策缓存，命中约 0.2–0.4 µs），读库出错时返回 503 并记日志，不当作无权限，`/me`、菜单、访问密钥收窄用到的授予列表来自 Casbin（`GetImplicitPermissionsForUser`）。改授予、权限状态、角色定义（`authz_meta.policy_version` 随之变化）时各节点原地换掉授予、保留已读入的用户（删除角色或版本缺失时换一个新的 enforcer）；给用户指派角色、改用户状态时各节点只在内存里换掉这个用户的角色、作废这个用户的决策缓存。`authz:changed` 的 payload 改为 JSON `{"v","p"?,"u"?}`。
- **约束**：只有 `super_admin` 能是超管角色，持有者最多一人（`casbin_rule_one_superuser`，取代 0097 的触发器）；角色 key 不能是 `_self`，权限 key 不能是 `*`。库里已有这类数据时迁移报错停止，提示怎样改。
- **并发保存角色**：角色与插件角色矩阵带每个角色自己的修订号 `revision`（`roles.revision`），PATCH、PUT permissions、PUT assignable、reset、插件矩阵都可带回读到的修订号，不一致 409 `version_conflict`（`details.revision`）；写入返回的是本次写入的修订号；启动同步、删除角色（从别的角色的可分配清单移除）对角色的改动同样推进修订号；别的角色或用户的写入不会造成 409（CONTRACTS §5.2）。
- **范围授予只能点名存在的行**：给角色新增 `group/G`、`account/X`、`proxy/X` 范围时，对应的分组、账号（未删除）、代理须存在，否则 400 `invalid_argument`（字段错误码 `unknown_scope`）；删除它们时的授予清理先加授权锁，不会漏掉同时提交的授予，并由权限服务自己广播。
- **行为变化**：启动时发现自定义角色占用内置角色 key，报错给出的改名 SQL 改为一条同时改 `casbin_rule` 的语句（直接 `UPDATE roles SET key` 会让该角色的授予和指派失效）。`sub2api admin` 只在已迁移到本版本 schema 的库上执行；0100 因多个超管停止时，用 0.1.288 的 `sub2api admin recover-superadmin` 保留一个。

迁移前的自检、迁移后的核对 SQL 见当时的 `0.1.290-casbin-down.md`（已删除，`git show 91e0c26bc:next/deploy/rollback/0.1.290-casbin-down.md`）。应用过任何发布前构建的 0099、0100 或 0101 的开发、预发库都要重建，或恢复到 0098 的备份后再升级。

#### 控制台会话改为 Valkey 令牌，删除 JWT（迁移 0101）

契约见 CONTRACTS §100。

- **会话令牌**：控制台登录只签发 `s2s_` 令牌，存在 Valkey（只存哈希），一个令牌、服务端滑动续期（空闲 7 天、登录后最长 30 天，`SUB2API_SESSION_IDLE_TTL` / `SUB2API_SESSION_MAX_TTL`），没有 refresh token。撤销单个会话、登出立即失效；改密码、禁用、删除用户、撤销其他会话时批量删除，`token_version` 兜底。每个用户最多 50 个会话，再登录时结束最久未用的那个。二次验证后换发同一会话的新令牌（`POST /me/verify` 响应的 `access_token`）。
- **删除**：JWT 签发与校验、`POST /auth/refresh`（现在 404）、refresh token 与重放检测；核心不再读取环境变量 `SUB2API_JWT_SECRET`、`SUB2API_ACCESS_TOKEN_TTL`、`SUB2API_REFRESH_TOKEN_TTL`。网关外壳不再把它们传给核心，compose 模板、`.env.example` 去掉了 `SUB2API_JWT_SECRET`；回退时 `.env` 随备份恢复原值（CONTRACTS §100.7）。
- **迁移 0101**：删除 `refresh_tokens`、`login_sessions`、`auth_flows` 三张表。两步登录、通行密钥、TOTP 设置、二次验证的中间流程只存 Valkey。
- **Valkey 故障**：会话鉴权、登录、二次验证返回 503 并记 ERROR `tokenstore: valkey unavailable`，不回退；会话鉴权的 503 不会被改写成 401（控制台不会被登出）。访问密钥和网关 Key 不受影响；管理员禁用、删除用户、重置密码不依赖 Valkey。
- **行为变化**：重置用户的安全设置（`DELETE /users/:id/security`）现在会结束该用户的会话（重置自己时保留当前会话）。`POST /auth/logout` 不带请求体，只结束调用者自己的会话（以前不带 refresh token 时结束全部）。结束全部会话时 `token_version` 一次加 2。
- **API 调用方注意**：用会话调 `POST /me/verify` 的客户端（脚本、自动化）必须改用响应里的 `access_token`，旧令牌 30 秒后失效。
- **控制台**：401 直接回登录页（不再刷新令牌，删除跨标签页刷新锁与 keep-alive）；一个标签页登出或会话失效，其他标签页也回登录页。控制台 UI 3.17：`@sub2api/host` 新增 `fetchWithSession`（原始字节、流、下载类请求带会话发送），用到它的插件声明 `hostUICompat ^3.17`、`hostCompat >=0.1.290`；`Session` 只剩 `access_token`，控制台内部用的 `startKeepAlive`、`renewalDue`、`RENEW_BEFORE_MS` 删除（插件文档从未提供，内置插件没有用到，UI 不升主版本）。
- **被盗令牌的遏制**（取代 JWT 时期的重放检测，CONTRACTS §100.4）：“结束其他会话”同时给当前会话换令牌（`POST /me/sessions/revoke-others` 回 200 `{access_token}`），复制走的当前令牌 30 秒后失效；没有其他会话时这个按钮也可用。会话列表的 IP 与浏览器随续期更新为最近一次使用的（以前是登录时的）。两个标签页同时二次验证不再互相顶掉令牌：从宽限期里的旧令牌验证不再轮换，控制台只替换发请求时用的令牌（`@sub2api/host` 的 `session.adoptRotated`，UI 3.17；401 后改用别的标签页的令牌重发时，以实际发出的那个为准，`RequestOptions.onSentWith`）。
- **单机部署的 Valkey 开启 AOF**（`deploy/single`，`--appendonly yes --appendfsync everysec`，新数据卷 `redisdata`）：会话只在 Valkey，没有持久化时 Valkey 一重启所有人被登出且没有告警。从 valkey 换到 redis 镜像时先删掉这个卷。
- **可用性修正**：Valkey 内存满拒绝写入时，续期失败不再让已经通过鉴权的请求 503；请求恰好落在“撤销其他会话/改自己的密码”中间时，不再把刚保留的当前会话删掉；节点漏收“重新启用用户”的广播时，不再删掉重新启用后的新登录。

会话部分的说明见当时的 `0.1.290-session-down.md`（已删除，`git show 91e0c26bc:next/deploy/rollback/0.1.290-session-down.md`）。

#### 数据库访问改用 GORM

核心、网关和插件的数据库访问从 pgx 改为 GORM，驱动仍是 pgx，经 `database/sql` 连接池。语句的条件、锁、`ON CONFLICT`、`RETURNING` 不变，用户看到的功能不变。对外可见的变化：

- **插件 SDK 0.2.0 不兼容**：`Host.DB(ctx)` 返回 `*gorm.DB`（以前是 `*pgxpool.Pool`），第三方插件把 SDK 升到这一版后，用到它的代码和自实现的 `Host` 测试替身要改写。返回的句柄绑定这次调用的 ctx，ctx 结束后再用会报错，不要跨调用缓存（CONTRACTS §11.2）。已编译的旧插件二进制不受影响（gRPC 协议没变）。SDK 0.2.0 依赖 `runtime-contract`：插件的 `go.mod` 要加 `replace github.com/Sub2API-Devs/sup2api/next/runtime-contract => ../../runtime-contract`（CONTRACTS §2），内置插件已加。除 `runtime-contract/gormpg` 外不再有代码 import pgx（核心读 PostgreSQL 错误码也经它），驱动配置、数组类型与错误读取都来自这里（`TestNoPgxImports`、gormguard `[pgx-import]` 检查）。
- **`sub2api-plugin pack` 默认执行 `db check`**：有 `internal/model` 和 `database` 声明的插件，打包前会在临时 schema 上核对 GORM 模型与迁移是否一致（按系统目录比对列类型、NOT NULL、默认值、主键、索引和约束定义；迁移以受限角色执行；迁移里的函数、视图、序列等要在模型包的 `Unmanaged()` 里声明），这一步需要 PostgreSQL（`TEST_DATABASE_URL`；没设置时启动本机 testpg）。`--skip-db-check` 可以关闭。`sub2api-plugin db diff` 可以从模型生成下一个迁移（CONTRACTS §2）。
- **River 只轮询**：集群任务改由 `database/sql` 驱动的 River 执行，没有 LISTEN。事务里投递的运行、其他节点投递的运行，最多晚 1 秒被取走（CONTRACTS §77.1）。
- **连接池只由环境变量设置**：核心、网关、插件 SDK 用同一份 `runtime-contract/gormpg` 打开数据库，DSN 由 pgx 解析（取代手写的 `runtime-contract/pgdsn`）。连接池大小只由核心的 `SUB2API_PG_MAX_CONNS`（默认 20）、网关的 `SUB2API_GATEWAY_POOL_MAX_CONNS`（默认 8）和插件 SDK 的选项（`pluginsdk.WithDBPoolSize`，默认 4）决定；**`DATABASE_URL` 不能再带 pgxpool 的 `pool_*` 参数**（`pool_max_conns` 等），带了核心、网关外壳和插件启动即失败，报错只列参数名（线上各节点的 DSN 都没有）。所有连接固定 `DateStyle=ISO`、`IntervalStyle=postgres`（数组列按这两种格式解析）。
- **出口日志**：插件出口连接的日志行先按条数预留 id（`gormpg.NextIDs`，升序，取到的个数不对即报错），写进各自的行再插入，id 与行一一对应；以前依赖多行 INSERT 的 RETURNING 顺序，PostgreSQL 不保证这个顺序，连接结束时可能把结果写到别的连接的行上。日志行每条 INSERT 至多 100 行（`store.InsertChunk`，多于一条时在一个事务里，全成或全不成），列固定，不再读回默认值列；域名计数的 upsert 同样分条，一次待写的域名再多也不会超过 PostgreSQL 65535 个参数的上限（以前超过约 13000 个域名就一直写不进去）。插件管理、任务、事件、控制台资源等模块的语句全部改由 GORM 构造（插件迁移记录调用 `plugin_migration_record` 的函数调用除外），DDL、advisory 锁、系统函数只经 `store` 的小助手（`store.DDL`、`XactLock`、`CurrentSnapshot` 等），`EXISTS`、`INSERT ... SELECT`、`nextval`、`to_regclass` 的组合器由核心、网关、SDK 共用（`runtime-contract/gormpg`）。
- **网关**：升级协调的一步（Coordinate）和节点准入各在一个事务里完成，进度在提交后才计。
- **网关控制器与网关包不再手写整条 SQL**：改用 GORM 模型与查询构造器，生成的谓词、行锁（含 `SKIP LOCKED`）、`RETURNING` 与往返次数不变。事务级 advisory 锁全部改由 `store.XactLock` / 新增的 `store.TryXactLock` 按名字取（id 是名字的 `hashtextextended`）：以前 32 位 `hashtext` 的键（故障策略锁等）和网页资源、插件 schema、迁移函数 ACL 的固定数字 id 都换了，锁 id 与 0.1.288 不同，所以新旧核心不能同时运行（停服发布，见上文“发布”）；只有插件迁移锁仍按 id（`store.XactLockID`），与迁移执行器的会话锁同一个 id。网关新增 `internal/sqlguard` 测试（与核心、SDK 同一个检查器 `runtime-contract/gormpg/sqlcheck`）：允许列表之外的 `Raw`/`Exec`、交给 GORM 的非常量 SQL 文本都会失败（CONTRACTS §39）。
- **核心不再手写整条 SQL**：账号、计费、使用记录、用户、API Key、用户组、代理等模块的语句改由 GORM 模型与查询构造器生成，谓词、锁、`ON CONFLICT`、`RETURNING` 不变；使用记录的多行批量写入改为先预留 id（`gormpg.NextIDs`，多一次往返）再按每条 100 行 `Create`（`store.InsertChunk`：满 100 行的语句文本相同，一个连接预编译的文本至多 100 种；200 行的批次两条 INSERT）。分组价格规则的写入（PUT `/groups/:id/model-prices`）不再是一条数据修改 CTE，改为同一事务里的几条语句：表达式历史、按键序 `FOR UPDATE` 锁住改动的已有规则、删除、两级各一次 upsert（锁序不变，并发请求仍不会互相死锁）；outbox 事件改用类型化的行模型批量插入，不再每次格式化整批事件。整条手写的只剩账本的 data-modifying CTE 与 `store` 里锁、DDL、系统函数的小助手；gormguard 新增 `[raw-sql]`、`[sql-const]`：允许列表之外的 `Raw`/`Exec`、交给 GORM 的非常量 SQL 文本（含 `Select` 的全部参数、`Find`/`First`/`Delete` 等的内联条件、`Raw: true` 的列名与表名、经接口或方法值的调用）都会失败，允许列表里没有命中的条目也会失败（CONTRACTS §2“核心的 SQL”）。
- **权限（authz）**：角色、授予、指派、插件权限目录、核心同步、超管移交、范围授予清理与授权版本号的读写不再有手写的整条 SQL，全部改用 GORM 模型与查询构造器（`unnest` 批量写改为一次 `Create`，数据修改 CTE 拆成同一事务里先读后写的几条语句，准确性依靠已持有的 authz 锁）。行为不变；`authz.scope.clear` 审计现在和其他授权审计一样记下客户端 IP。
- **开发约束**（核心）：需要事务的函数（行锁、事务级 advisory 锁）在连接池上调用直接返回错误（`store.RequireTx`，gormguard `[tx-lock]` 检查加锁的那个句柄，跟到结构体字段和包变量）；`store.ForUpdate()` 改为函数，返回不可变的行锁（`.Of`、`.SkipLocked`），共享锁用 `store.Lock`；禁止 `Debug()` 与覆盖会话配置的 `Session`；`core` 不再 import `store`（`[core-store]`）。
- **开发约束**（插件、SDK）：插件和 SDK 的语句全部由 GORM 按模型生成（`Model`/`Table`、`Where`、`Create`、`Updates`、`clause.OnConflict`、`clause.Returning`），不再手写整条 SQL；`Raw`/`Exec` 只用来组合已生成的查询（`(?) UNION ALL (?)`、`pgdb.Exists`、`pgdb.InsertSelect`），非数据语句走 `pgdb.NextIDs`、`pgdb.LockTable`、`pgdb.TryXactLock`。`Raw`、`Exec`、`Where`、`Select`、`Order`、`Joins`、`Table`、`gorm.Expr`、`clause.Expr` 等的 SQL 文本必须是常量，值只走 `?` 参数，请求选的列经白名单进 `clause.Column`/`clause.OrderByColumn`；`pgdb.List` 的列与排序参数改为 `pgdb.SQL`，`pgdb.InsertSelect` 的尾部子句改为可变参数 `clauses ...clause.Expression`（`pgdb.InsertSelect(db, t, cols, sub, &clause.OnConflict{...})` 的写法不变）。不能用 GORM 的泛型 API `gorm.G`，也不能经 gorm 的 `ConnPool` 或 `DB()` 拿连接、`*sql.DB` 执行语句。SDK 的 `TestNoRawSQL` 检查 SDK、插件和工具，规则与核心相同（例外只有 `pgdbtool` 的系统目录读取、迁移执行与 DDL、`pgdb.LockTable`，以及连接池上的 `pgdb.Close` 和 testpg 的探测，按函数写明原因）。审核插件去掉了模仿 pgx 的 `queryRow`/`collect` 等封装。

#### 删除 CCGateway（迁移 0102）

用户决定：CCGateway 插件不再使用，整体删除，代码只留在 Git 历史里（最后的源码 `317b0c331`，例如 `git show 317b0c331:next/plugins/ccgateway/manifest.json`）。契约见 CONTRACTS §101.5。

- **删除的代码**：插件 `plugins/ccgateway`（含 companions：engine、worker、controller-go、guard、contracts、cli-mods、xray-egress，以及 `cli-reverse`）、核心模块 `internal/ccgateway`、`remotedocker`，以及只为它服务的 `helperhistory`（辅助历史）、`providerresources`（文件资源与技能）、`fallbackcredits`（回退额度凭证）和网关里对应的资源引用、辅助历史与回退额度处理；控制台的 CCGateway 页面，账号编辑器里的 Claude Code 授权与重新授权面板、容器语言与时区、特性策略和“自动配置模型”开关，账号列表的“容器已停止”提示，插件账号操作对 CCGateway 回包（`key`、`refreshed`）与原因码的专门处理（现在统一提示“已完成”或错误信息）；镜像构建脚本 `build-ccgateway-images.sh`、工作流 `ccgateway-images.yml`、构建参数 `REQUIRE_CCGATEWAY_IMAGES`、`sub2api-plugin pack --images`；`deploy/gateway/ovh` 的 `verify-ccgateway.py`、`verify-account-runtimes.py`；`docs/ccgateway-*`、`docs/CCGATEWAY-*.md` 与它专用的审计记录；只给它的 `-infinity` 时间列用的 `store.InfTime`。上游响应头的转发白名单是通用行为，保留为 `core.ProviderHeaders`。
- **账号生命周期契约一并删除**（CCGateway 是唯一的实现者，CONTRACTS §59、§101.5）：插件 RPC `OnAccountLifecycle` 与 `AccountPatch` 等消息、`pluginsdk.AccountLifecycle`、清单的 `accountTypes[].lifecycle`（账号预备、生命周期动作、删除时保留资源）与 `defaultModelsBySubscription`；账号订阅类型、“自动配置模型”（`auto_models`）、保存前插件改账号与插件只读扩展；额度查询的运行时目标（`runtime_operation`）。清单 `ui.accountActions` 的插件账号操作不受影响。没有插件声明过 `lifecycle`，内置插件不用改。
- **接口**：`/api/v1/system/ccgateway/*` 全部 404；`POST /accounts` 不再接受 `ccgateway_runtime`、`cc_feature_policy`；账号视图去掉 `runtime_parked`、`cc_feature_policy`、`rate_limit_tier`；使用记录详情去掉 `request_log_account_id`；二次验证去掉 `host.install` 范围、二次验证会话与错误码 `verification_expired`。生命周期部分：`POST /account-types/:plugin_key/:type/preparations`、`GET|POST /account-preparations/:key/:action`、`PUT|DELETE /account-preparations/:key`、`GET /accounts/:id/actions`、`POST /accounts/:id/actions/:plugin_key/:action_id` 404；`POST /accounts` 不再接受 `preparation_key`，`POST`/`PATCH` 不再接受 `auto_models`，删除账号（单个与批量）不再接受 `retain_resources`；账号视图去掉 `subscription_type`、`auto_models`、`lifecycle_sync`、`actions`，账号类型去掉 `lifecycle`、`default_models_by_subscription`；额度查询不再回 409 `runtime_not_ready`；错误码 `too_many_drafts` 删除。
- **内置插件**：`ccgateway` 不再随镜像内置（线上 0.1.133，已启用）。核心不会再安装或运行它；迁移 0102 删除插件行，所以不会留下从包存储启动的旧版本。
- **迁移 0102**（`0102_drop_ccgateway_and_legacy.sql`，可重跑）删除：
  - 只有 CCGateway 写的表：`ccgateway_runtimes`、`ccgateway_account_feature_policies`、`ccgateway_account_request_logs`、`provider_resources`、`provider_resource_contexts`、`provider_skill_versions`、`provider_fallback_credits`、`provider_diagnostic_messages`、`provider_helper_attempts`、`provider_helper_records`、`provider_helper_usage_outbox`、`provider_helper_usage_receipts`；
  - `accounts.status_changed_at`（连同触发器 `accounts_status_changed_at` 与同名函数，只给停容器用）和 `accounts.rate_limit_tier`（只由 CCGateway 写）；
  - 账号生命周期：`account_preparations`、`account_lifecycle_sync`、`accounts.subscription_type`、`accounts.auto_models`，定时任务 `core.account.lifecycle_status`、`core.account.preparation_cleanup`；
  - 设置 `ccgateway_remote`（控制器地址、密钥、镜像、分组的 CC 策略）；定时任务 `core.ccgateway.*`、`core.helper.*` 与 `plugin_key = 'ccgateway'` 的任务；
  - 失败策略里只有 CCGateway 会回的关键词：CLI/Worker 的错误码 `oauth_refresh_dead`、`oauth_account_on_hold`、`stored_login_refused_restart_needed`、`stored_login_refused_admin`，引擎的 `not_logged_in`、`has cleared its stored login`、`gateway concurrency limit reached`，Claude Code 客户端自己的 `oauth refresh token is no longer valid`。只在 `login-invalid`、`account-on-hold` 的关键词与迁移 0072/0074 写入的完全相同（含或不含 0075 追加的那个）、重试规则 `rate-limit` 的关键词仍是原默认值时去掉（`rate-limit` 仍叫原默认名时改名为 `Account quota (429)`），管理员改过的规则不动；有改动时旧策略进历史、revision +1。代码的默认规则同样去掉这些关键词，上游 API 的原文（如 `oauth access token has been revoked`、`invalid x-api-key`、`exceed your account's rate limit`）保留；
  - 插件本身，与 `install.Uninstall` 带 purge 相同：它的权限与这些权限的授予（`casbin_rule`，相关角色的 `revision` 与 `authz_meta` 的版本随之加一）、`plugins` 行（级联版本与暂存授予、宿主权限授予、事件游标与死信、任务运行、发布记录、节点、卸载屏障与粘性规则）、出口域名、插件迁移记录、`plg_ccgateway` schema 与带标记的同名角色（线上没有）；插件键记入 `plugin_key_retirements`。
  - **保留**：`plugin_key = 'ccgateway'` 的账号（线上 104 个，都已软删除）及它们的分组关系、使用记录、余额流水和审计日志；插件的执行记录、历史与出口日志（卸载任何插件都保留）。账号在控制台显示为插件已卸载，需要时由管理员删除；使用记录照常读出。
- **不能再安装**：`ccgateway` 列入已删除插件键，任何来源、任何签名的包都装不上（403 `plugin_key_reserved`）；官方签名的 0.1.133 包的 `hostCompat` 覆盖 0.1.290，没有这一条就能装回来，但核心一侧已经没有它需要的部分。
- **插件包上限**：从 1 GiB（压缩）/ 2 GiB（解包）降到 64 MiB / 256 MiB（另限 2000 个文件），约为现在最大的内置插件包（moderation，压缩约 16 MiB、解包约 45 MiB）的 4 倍；核心（`SUB2API_PLUGIN_MAX_PACKAGE_BYTES` 的默认值）、网关外壳（`plugin_max_bytes` 的默认值）与打包工具共用 `runtime-contract` 里的同一组常量。包下载、经外壳的传输与外壳从其他节点拉包的超时从 30 分钟降到 10 分钟（`runtime-contract` 的 `PluginPackageTransferTimeout`）。
- **发布前**：在生产副本上执行发布手册（已删除，`git show 91e0c26bc:next/deploy/rollback/0.1.290-release.md`）的只读核对，记下各项行数。**发布后**（需要用户同意）：停止并删除 ovh 上的 `ccg-controller`、`ccg-guard`、`ccg-state`、`ccg-shared-egress` 容器，步骤同一文件。

#### 删除旧版本兼容

0.1.290 之前的核心不会与它同时运行，只为混跑保留的代码删除（CONTRACTS §101）：插件 SDK 不再检查 Host API 版本、不再为旧核心回退或报 `Unimplemented`，清单检查不再核对功能的核心下限（`below_feature_core`、`below_ui_core`、`below_node_jobs_core` 不再出现）；网关外壳不再识别旧策略的升级计划、不再为没有遥测的旧外壳刷新 PG 心跳；账号状态不再把旧的 `error` 当作自动禁用；任务只按 `s2task_` 公开 ID 查询，任务框架之前的裸上游 ID 不再导入，迁移 0102 删除只为它记标记的 `async_tasks.legacy_imported`。均衡负载设置（`/settings/scheduling`）去掉只给旧核心看的 `mode`，迁移 0102 按原来读入时的规则归一库里的行后删掉这个键。控制台与核心同版本，去掉只为更早核心保留的分支：均衡负载表单的 `mode`；用量限制关闭时改发上次金额、终身限额改发周期长度 1、按 `UTC` 猜“从未保存”；侧栏在菜单缺设置入口时退回控制台菜单；API 密钥“选择全部结果”在前端复核筛选；卸载插件兼容 204；市场版本缺 `compatible`。仍为 0.1.288 时的外壳（网关 0.1.133）保留的只有核心声明 `drain.graceful` 和没有更新令牌时照常访问管理 socket，等所有节点换上新外壳之后的第一个核心版本删除。

#### 插件版本

相对线上（0.1.288 的内置集合）：

| 插件 | 线上 | 本次 | 变化 |
|---|---|---|---|
| anthropic（内置） | 0.3.2 | 0.3.3 | 清单改用 `risk`/`defaults`，`hostCompat >=0.1.290`；模型目录改用 GORM，功能不变 |
| codex（内置） | 0.1.4 | 0.1.5 | 清单改用 `risk`/`defaults`（`codex:manage` 提为 sensitive），`hostCompat >=0.1.290`；版本号随清单升级（同一版本号、内容不同时线上会保留旧清单） |
| dynweight（内置） | 0.5.9 | 0.5.10 | 清单改用 `risk`/`defaults`，`hostCompat >=0.1.290`；存储改用 GORM，功能不变 |
| moderation（内置） | 0.12.0 | 0.12.1 | 清单改用 `risk`/`defaults`（`moderation:exempt` 改为 critical，`moderation:read` 提为 sensitive），`hostCompat >=0.1.290`；存储改用 GORM，功能不变 |
| volcengine（内置） | 0.12.7 | 0.12.8 | 清单改用 `risk`/`defaults`，`hostCompat >=0.1.290`；素材索引与视频账本改用 GORM，功能不变 |
| mailer、openai、gemini、custom（内置） | 0.1.2、0.4.0、0.3.0、0.1.0 | 0.1.3、0.4.1、0.3.1、0.1.1 | `hostCompat >=0.1.290`，用 SDK 0.2.0 重新编译，功能不变 |
| claude-oauth | — | 0.2.4 | 清单改用 `risk`/`defaults`（`claude_oauth:manage` 提为 sensitive），`hostCompat >=0.1.290` |
| growth | — | 0.2.1 | 清单改用 `risk`/`defaults`，`hostCompat >=0.1.290`；存储改用 GORM，功能不变 |
| guard | — | 0.2.10 | 清单改用 `risk`/`defaults`，`hostCompat >=0.1.290`；规则、统计、事件改用 GORM，功能不变 |
| payment | — | 0.1.2 | 清单改用 `risk`/`defaults`，`hostCompat >=0.1.290`；订单与通知改用 GORM，功能不变 |
| relay | 0.3.0 | 0.3.1 | `hostCompat >=0.1.290`，用 SDK 0.2.0 重新编译，功能不变 |

`tools/sub2api-plugin` 的 `TestReleasedPluginsBumped` 对照 `next/plugins/released.json`（线上各插件的版本和源码摘要，取自 0.1.286 打包的 `951525943`），发现内容变了而版本没升的插件就失败；每次发布后按该测试的说明重写这个文件。

上表的新版本都要求核心 ≥0.1.290，不能在线上的 0.1.288 上单独升级，要随核心一起发布。线上 0.1.288 没有安装 claude-oauth、growth、guard、payment。测试夹具：anthropic 的 0.3.4-test（`deploy/ci/check.sh`）和 guard 的 0.2.10-test（`e2e/guard.go`）。

## 2026-11-14

### 核心 0.1.285（`b12c9aede`，滚动；无迁移，内置插件保持线上版本）

- **客户端断开后的续读不再单独设上限**：计费设置删除“断开后最长继续读取”（`client_disconnect_wait_seconds`）。断开策略为“读完再计费”时，续读只受这次请求本身的超时约束（`relay_timeout_seconds`、流式空闲超时），与正常请求一致；服务停止时仍会中止续读。线上设置行里已存的 120 秒保留但不再读取（回滚到 0.1.284 时仍按它生效）。
- **Claude 默认 max_tokens 改为可开关的内置参数覆盖**：网关设置的“Claude 默认 max_tokens”从必填、强制生效的 `claude_default_max_tokens` 改为 `claude_max_tokens {enabled, models}`，默认关闭。开启后相当于给每个 Anthropic 账号的调用加一条参数覆盖：请求体没有 `max_tokens` 时按客户端模型取值，否则用 `default`；客户端给了的值不改；账号自己的参数覆盖在它之后执行，可以再改（CONTRACTS §84.1）。关闭时原生 Anthropic 请求原样转发；转换到 Anthropic 的请求因为 `max_tokens` 是协议必填字段，仍按协议补 8192。线上原来没有存过自定义值（一直是默认 8192），所以关闭状态下行为不变。
- 滚动期间如果在旧核心（0.1.284）的控制台保存网关设置，会丢掉新开关（旧核心不认识 `claude_max_tokens`），属于正常现象；滚动完成后再改即可。
- 内置插件集合 = 线上正在运行的版本（moderation 0.11.1、dynweight 0.5.7 等），develop 上未发布的 moderation 0.11.2、dynweight 0.5.8 不随本次发布。
- 北京时间 05:21:39–05:23:39 滚动升级（计划 `db8e5317`，约 120 秒，先 ccp 后 ovh），不停服、没关 new-api 渠道、不备份数据库。
- 回滚：滚动回 0.1.284（同一 schema），见 OVH 部署记录。

## 2026-11-13

### moderation 0.11.1（`790208acb`，只升级插件，核心 0.1.284 不动；无迁移）

- **AI 审核理由完整显示**：记录详情“逐级审核”的理由不再作为表格列（单行省略，表格比弹窗宽时整列被挤掉），改为在表格下方按“第 N 级 · 审核器”逐条完整显示，保留换行、长词断行；桌面、弹窗、手机、暗色一致。测试页、流程模拟复用同一组件。
- **理由上限 500 → 2000 字**：LLM 问题集与 agent 审核员共用 `clipReason`，超出时末尾加“…”。线上近 3 天理由最长 173 字，正常不会截断。
- **审核范围为空 = 只审输入**：`flows.scope` 为 NULL 或无效值时按 input（system / developer / user 文本、用户图片和文档）执行，缓存指纹随之变化。线上两个流程已在发布前通过管理接口显式设为 input。
- 封禁列表的原因点击展开全文；兼容下限提到 `hostCompat >=0.1.281`、`hostUICompat ^3.13`（用到 UI 3.13 的单元格展开行）。
- 北京时间 15:09:32 单独升级插件（rollout 268，约 5 秒，两节点同时切换），不停服、没关渠道、不备份数据库。
- 回滚：在 `stage/moderation-0.11.1/` 执行 `rollout.py upload-prev` 再 `rollout.py rollback`（回到 0.11.0，无数据变更）。

### moderation 0.11.0（`509655d10`，只升级插件，核心 0.1.284 不动；插件迁移 0013 删表删列）

- **清理 0.10.0 留下的旧结构**：删除 AI 分析的表 `user_analyses`、观察名单和审核记录上的分析列；设置里删除 `analysis_*`、`on_error` 和 0.1 时期的旧键。
- **固定名单只看观察名单**：“只后台审核 / 总是先审”的用户就是观察名单里的锁定条目，直接在观察名单里加锁、解锁；设置里的 `allowlist_user_ids` / `blocklist_user_ids` 删除（首次启动时逐条导入，线上两个名单为空）。
- **封禁窗口改为秒级**：新键 `ban_window_seconds`，用“数值 + 单位”控件；旧的小时值自动折算。
- 审核范围“除网关自己的输出外全部”一档不做（需要核心新增响应钩子，改动面大），CONTRACTS 写明理由。
- 北京时间 08:26:55 单独升级插件（rollout 267，约 5 秒，两节点同时切换），不停服、没关渠道；随后用管理接口保存一次设置，删除 13 个已存旧键，其余 15 个值不变。
- 回滚：先导出锁定条目，再把 moderation 退回 0.10.0（0.10.0 不读被删的表和列），最后把名单与封禁窗口写回旧设置键，见 OVH 部署记录。

### 核心 0.1.284 + moderation 0.10.0（`75780e65a`，滚动；核心无迁移，插件迁移 0011/0012 只加列）

- **提示词审核界面重做**：插件内的 10 个横排标签改成和“系统设置”一样的左侧子菜单（运行 / 策略 / 名单与处置 / 资源 / 系统 5 组）；一整页的设置拆成执行策略、缓存与输入、名单规则、Jev 默认题集、拦截提示、记录与保留、高级 7 个短页；旧链接 `?tab=settings` 跳到“执行策略”。“白名单 / 黑名单”改名为“只后台审核的用户 / 总是先审的用户”，并在观察名单里显示为锁定条目（只能通过名单修改）。
- **平台能力**：插件在 manifest 的 `ui.pages.<page>.nav` 声明分组和条目，控制台就用左侧子菜单展示（控制台 UI 3.14，CONTRACTS §90.7）。旧控制台忽略该声明，插件退回页内标签。
- **删除 AI 分析（AI 复核）**：按用户的 AI 分析、自动调整名单、相关设置与页面全部删除；流程里的第 2 级 LLM 复核是唯一的 AI 判断。旧的 `analysis_*` 设置保留为隐藏键（不读），表 `user_analyses` 下个版本删除。
- **审核范围**：流程新增“审核范围”，新建流程默认只审 system + user（不审 AI 回复和工具结果）；已有流程保持“全部内容”，行为不变。
- **命中重放**：缓存命中只重放命中的部分，新内容照常送审（以前整个请求按命中处理）。
- **失败策略**：新增“审核失败时”：默认放行并记为出错，可选先审请求返回 503；处理中字节超限也按它处理（以前对先审用户固定返回 503）。
- **匹配来源**：审核记录写入流程是怎么匹配到的（账号 / 任意分组账号 / 分组 / 默认 / 回退及原因）和处理方式来源；绑定的流程停用或未发布时，绑定页和概览给出提示，不再静默回退。
- **自动升为拦截级**：新增规则“在指定时间窗口（秒 / 分 / 时）内违规 N 次，自动升为拦截级”，默认关闭；按 watch_days 到期，名单历史记为 auto_escalate。
- 修复：自动观察不再把“只后台审核”的用户加入观察名单；判定缓存天数可以设为 0（关闭缓存）。
- 北京时间 06:42:50–06:44:03 滚动升级核心（计划 `27d93d22`），内置同步 06:44:14–06:44:20 把 moderation 从 0.9.3 升到 0.10.0（rollout 266，迁移 0011/0012 随之执行）；不停服、没关渠道，前后都没有 5xx。
- 回滚：核心滚动回 0.1.283；moderation 重新上传 0.9.3 后回滚（迁移只加列，0.9.3 可直接运行），细节见 OVH 部署记录。

### moderation 0.9.3（`ed988819c`，无迁移，核心 0.1.283 不动）

- **默认拦截提示改为英文**：请求被拦截时返回给客户端的错误信息（错误码 `moderation_blocked`）默认改为 “Your request was blocked by content moderation. Please revise your input and try again.”（原来是“提示词审核未通过，请调整输入后重试”）。设置页“拦截提示”的默认值和拦截响应预览同步变化。
- 已保存的值原样使用，不做迁移：线上如果存的是旧中文，需要在设置页手动改掉或清空（清空即用新默认）。
- 能力、授权、迁移、其它配置都不变。北京时间 00:07:50 单独升级插件（rollout 265，约 4 秒），不停服、没关渠道。
- 回滚：moderation 回 0.9.2（先重新上传 0.9.2 的包）。

## 2026-11-12

### 核心 0.1.283（`beb06edbb`，无迁移，滚动）

- **均衡负载去掉“默认”策略**：控制台的“调度策略”一行（默认 / 流量）去掉了，流量均衡始终开着。没保存过设置的部署，默认按“会话数”做流量均衡（以前默认什么都不做）。以前存成“默认”且没开上限负载的设置，指标按会话数、模型限额关；开了上限负载的保留原来的选择。设置行仍写 `mode: "traffic"`，旧核心也能读（CONTRACTS §89，设计 `next/docs/DESIGN-2026-11-12-BALANCE-DROP-DEFAULT.md`）。只有一个候选账号时不再读用量。
- 线上设置不变：仍是“流量 + RPM”，上限负载关。内置插件不变。
- 北京时间 22:16:13–22:25:12 滚动升级，约 9 分钟，两节点轮流让出，不停服、没关渠道，发布中和发布后都没有 5xx。
- 回滚：滚动回 0.1.282（同一 schema，细节见 OVH 部署记录）。

### 核心 0.1.282（`8c9b189a2`，无迁移，滚动）

- **分组定价第二轮复审修复**：价格试算接口要 `price:read` 加 `group:read`，按用户试算再要 `user:read`、按用户组试算再要 `segment:read`；试算用量限制在 0 到 1e12；试算的价格取自同一份价格快照。结算的待结算输入合并成一处；自定义价格缺历史表达式又带附加分项时记为 failed，不再按错的价格扣费。用户组的“专属价数”只算分组在售的模型。网关鉴权复用同一段 SQL。
- 控制台修复一批（表格不可展开时“展开”不做任何事等），UI 仍是 3.13。内置插件不变。
- 北京时间 21:04:31–21:14:51 滚动升级，约 10 分 20 秒，两节点轮流让出，不停服、没关渠道，前后都没有 5xx。
- 回滚：滚动回 0.1.281（同一 schema，细节见 OVH 部署记录）。

### 核心 0.1.281（`5b660cce6`，迁移 0095/0096，停服约 15 秒）

- **分组定价**：新增“用户组”。每个用户只属于一个用户组（默认、命名用户组，或只有自己的“个人专属”）；用户组决定能用哪些私有分组（授权）、全场折扣、在某个分组里的专属倍率。分组可以给模型单独定价（按全局价的倍数或自定价格），用户组还可以在分组内有自己的专属价；实付 = 标价 × 倍率。控制台新增用户组页，分组详情有“授权与定价”，用户有“分组与定价”抽屉，模型价格页和用户抽屉里都能做价格试算；`/me/models` 和 `GET /key/prices` 按用户组给出价格和倍率（CONTRACTS §97）。
- 用量记录冻结计价方式，新增 `base_cost`（按全局价、倍率 1 的金额），使用明细显示倍率和标价来自哪一层。
- **客户端中途断开**按策略计费，提示词不会被计两次（`bd584a377`）。调度均衡新增“会话数”指标（`108f00927`，CONTRACTS §89）。
- 控制台 UI SDK 3.13；插件用到新组件时声明 `hostCompat >=0.1.281`。内置插件不变。
- 北京时间 19:02:32–19:03:40 停服升级（primary-first-v1），两入口约 14–15 秒返回 503；new-api 渠道 392 在 18:59:21–19:08:48 关闭。
- 回滚：先清空 `provider_helper_usage_outbox`，再按 0.1.280 的清单建反向计划；0095/0096 新增的表和列 0.1.280 会忽略，不用删（细节见 OVH 部署记录）。

### 核心 0.1.280 + moderation 0.9.2（`531e6f4e3`，无迁移，滚动）

- **表单里选用户、分组、账号、代理也改成可搜索的选择器**（0.1.279 只改了筛选）：点开列出候选，可以按名称搜、输 ID，每行带 `#ID`；多选的已选项是可以关掉的标签，粘贴一串 ID 会一次全部加上。不再只列前 200 个分组或代理。
- **控制台**：账号编辑器的分组（标签 + “添加分组”）和代理、批量编辑账号的分组和代理、用户“分配分组”弹窗、删除带 API Key 的分组时选目标分组，都换成选择器。账号编辑器的转换策略提示按已选分组取信息。价格试算的示例按钮在窄屏换行。
- **提示词审核（moderation 0.9.2）**：手动封禁、添加观察的用户，绑定和命中预览的分组与账号（分组候选含默认分组 #0；账号不在所选分组时给出警告，这样的绑定不会命中请求），分析提示词、流程筛选、性能卡片的分组，都改用选择器；设置页的白名单、黑名单显示为“邮箱 #id”标签加“添加用户”选择器。绑定列表的账号名称按 ID 反查，不再拉全部账号。接口、能力、权限、迁移不变，设置表单只改了白名单、黑名单两个字段的控件，升级不需要重新批准。
- 控制台 UI SDK 3.12：新增 `EntityMultiPicker`（核心组件，也是插件的 `host.components.EntityMultiPicker`），`EntityPicker` 加 `exclude`，设置表单部件 `entity-select`（数组多选、标量单选）；插件用到时声明 `hostUICompat: "^3.12"`、`hostCompat >=0.1.280`（COMMON-CONTROLS §6、CONTRACTS §96.7）。
- 北京时间 17:48:26–17:58:11 滚动升级，约 9 分 45 秒，两节点轮流让出，不停服、没关渠道；完成后内置同步把 moderation 从 0.9.1 升到 0.9.2（17:58:23–17:58:27）。
- 回滚：先把 moderation 退回 0.9.1（要先重新上传旧包），再回 0.1.279（无迁移，按滚动方式，细节见 OVH 部署记录）。

### 核心 0.1.279 + moderation 0.9.1 + dynweight 0.5.7（`a01c79d51`，无迁移，滚动）

- **筛选里的用户、分组、API Key、账号、模型改成可搜索的选择器**：点开直接列出候选，可以按名称搜，也可以输 ID；每行带 `#ID`，用户带昵称、API Key 带所属用户、账号带类型，已停用的有标记。选中后显示名称和 ID，不用再记 ID 手输。已删除的对象仍可以按 ID 筛它的历史记录。
- **全站日志、使用日志**：筛选栏的模型、用户、API Key 和“更多筛选”里的分组、账号都是选择器。选了用户以后，API Key 只列这个用户的密钥；选了分组以后，这个分组的账号排在前面。筛选标签显示名称和 ID，不再只是一个数字。用户、API Key、账号、模型也可以不选具体对象、按“名称包含”搜；模型可以填价格表里没有的名字。使用日志（自己的记录）里只列自己的密钥、自己可用的模型和分组。
- **其他页面**：账号列表的分组、模型、创建人筛选，代理列表的创建人筛选，余额流水的用户筛选和调整余额弹窗里的用户，ccgateway 请求日志的模型筛选，都换成同一个选择器。
- **手机上时间范围显示完整**：全站日志、使用日志的时间按钮在手机宽度下分两行显示起止时间到秒，不再只显示“今天”。
- **提示词审核（moderation 0.9.1）**：审核记录的用户、分组、API Key 筛选和观察名单的用户筛选改用同一个选择器。**动态权重（dynweight 0.5.7）**：有效权重、权重事件页的账号、分组、模型筛选和配置弹窗里选账号、分组的地方改用同一个选择器。两个插件都只改界面，接口、能力、权限、迁移和设置不变，升级不需要重新批准。
- 新增只读接口 `GET /api/v1/lookup/{kind}`（users、groups、api-keys、accounts、models、proxies；CONTRACTS §96），按名称或 ID 查找、按 ID 取名称，权限沿用各自列表的读权限。控制台 UI SDK 3.11（`EntityPicker`、可搜索 `SSelect` 的扩展）；插件用到时声明 `hostUICompat: "^3.11"`、`hostCompat >=0.1.279`。
- 北京时间 05:12:55–05:14:07 滚动升级，约 72 秒，两节点轮流让出，不停服、没关渠道；完成后内置同步把 dynweight 从 0.5.6 升到 0.5.7、moderation 从 0.9.0 升到 0.9.1（05:14:18–05:14:25）。
- 回滚：先把 moderation 退回 0.9.0、dynweight 退回 0.5.6（两个新版本都要求核心 0.1.279，要先重新上传旧包），再回 0.1.278（无迁移，按滚动方式，细节见 OVH 部署记录）。

### 核心 0.1.278（`978316fea`，无迁移，滚动）

- **“无可用账号”能看到原因了**：请求选不出账号（529 “no available account”、429 “账号繁忙”）时，使用记录详情页多一块“账号调度记录”，列出分组里每个账号没被选用的原因（已停用、冷却中、模型列表不含请求的模型或请求引用的模型、限流、并发满等）；请求成功但途中因限流、并发满或失败切换跳过了账号时也会记。节点日志同时打一行带 request_id 的 WARN。以前这类请求只有一句话，查不到原因。
- **使用日志、全站日志的时间选择到秒**：默认打开为“今天 00:00:00 ~ 当前时间加 1 小时”（和 new-api 的使用日志一样），按钮上直接显示完整起止时间，自定义可以选到时分秒。“使用日志”原来默认最近 7 天，现在也是今天。页面开着超过一小时后新请求会落在范围外，需要重新选时间。仪表盘、用量概览、钱包流水仍按天选。
- 任务运行的推迟在一次拉取轮询内摊开，避免不该执行的节点一直占着一次运行。
- 内置插件集合里的 dynweight 换成已上线的 0.5.6，没有重建任何插件。北京时间 01:15–01:17 滚动升级，约 75 秒，不停服、没关渠道。
- 回滚：回 0.1.277（无迁移，按滚动方式，细节见 OVH 部署记录）。

### dynweight 0.5.6（`09d27fb16`，无迁移，核心 0.1.277 不动）

- **弹窗直接保存**：动态权重配置页里调整项、分组、账号覆盖弹窗的主按钮改为直接保存（先校验，有警告时确认），保存成功才关闭；以前只改页面草稿，还要再点底部保存栏的“保存”，漏点就没存，看起来像“改了不生效”。有未保存的改动时离开页面会先确认。
- **事件看得出按哪版配置、做了什么**：权重事件的说明里列出执行了哪些动作（`detail.steps`）和当时的配置版本（`detail.config_version`）；配置页显示当前版本和保存时间，回升过快抵消降权时给出提醒。`GET /config` 多返回 `updated_at`。
- 能力、授权、迁移、配置格式都不变。北京时间 01:04:45 单独升级插件（rollout 261，约 4 秒），不停服、没关渠道。
- 回滚：dynweight 回 0.5.5（先重新上传 0.5.5 的包）。

### 核心 0.1.277 + moderation 0.9.0（`777a57a61`，无迁移）

- **日志筛选精简**：全站日志的筛选从 28 项减到 13 项，使用日志从 18 项减到 10 项。常用的几项留在筛选栏，其余收进“更多筛选”，展开后在筛选栏下方整行显示，按钮角标是其中已生效的条件个数。用户、API Key、账号可以填 ID 或名称。
- **已生效条件以标签显示**：收起的“更多筛选”里已生效的条件，以及从链接或详情带进来、表单里没有对应字段的条件，在筛选栏下方显示为可关闭的“名称：值 ×”标签，另有“清除全部”。
- **请求 ID 也能查客户端请求 ID**：“请求 ID”一栏填客户端自己的 `X-Request-Id` 也能查到那条记录（选了时间范围时生效；不选时间只按我们的请求 ID 查，避免全表扫描）。CONTRACTS §95。
- **提示词审核插件（moderation 0.9.0）**：各页表格每个单元格只占一行，次要信息放进提示、列设置里的可选列或详情；行操作收进“更多”菜单；每个表格都有列设置（手机上也有）；审核记录的筛选从 17 项改为 4 项常用 + 9 项更多筛选；模式徽章显示在顶栏。只改界面，能力、权限、迁移和设置都没变，不需要重新批准。
- 控制台 UI SDK 3.10（`SFilterBar` 的 `#advanced`、`SFilterChips`、`SChipList`、`TableColumn.grow`、图标 `image`）。插件用到这些时声明 `hostUICompat: "^3.10"`、`hostCompat >=0.1.277`。
- 北京时间 00:51–00:54 滚动升级，两节点轮流让出，不停服、没关渠道；完成后内置同步把 moderation 从 0.8.2 升到 0.9.0。
- 回滚：先把 moderation 退回 0.8.2（先重新上传 0.8.2 的包；它对 0.1.276 也兼容），再回 0.1.276（无迁移，按滚动方式，细节见 OVH 部署记录）。0.9.0 要求核心 0.1.277，所以必须先退插件再退核心。

### 核心 0.1.276（`7892c7665`，迁移 0094）

- **限流改为 20 段滚动计数**：账号和模型列表的 RPM、TPM、会话数，每个统计周期分成 20 段计数（60 秒的周期每段 3 秒），按最近 20 段判断是否超限，准入判断的开销不再随流量增长。新的 Redis 键是 `rl:account:<id>:rpmb`、`tpmb`、`spmb:<秒>`、`spms:<秒>`，都是 HASH。同一账号内的同一请求或同一连接只算一个会话（没有粘性键的 WebSocket 连接按连接计）。
- **会话数可设统计周期**：账号编辑页“调度与限流”里的“会话数限制”一行，除了上限还可以设周期，按分钟或小时填写，范围 1 分钟到 24 小时，默认 1 分钟（与原来一致）。模型列表卡片和批量编辑也可以设。账号列表的限流格显示成 `4/8·5分` 的形式（已用/上限·周期）。CONTRACTS §71.1。
- 迁移 0094：`accounts.spm_window_seconds`（int，非空，默认 60，约束 60–86400）。现有账号都是 60，行为不变。插件清单的公共配置项可以声明 `spm_window_seconds` 的默认值和锁定（SDK 校验）；内置插件没有改。
- 北京时间 00:23:07–00:24:16 停服升级（primary-first-v1，有迁移不能滚动）：入口 api.prophey.ai 约 16 秒返回 503 或超时，ovh 3130 约 13 秒 503。new-api 渠道 392 这次没有关：00:05 关过一次，00:10 有人在控制台手动重新打开，用户回复“直接发布”。停服期间 392 有 4 次 503，new-api 重试到了其他渠道。
- 回滚：反向导入 0.1.275 的清单（`bc618812…0316`）之前，要先删掉 0094 加的列和约束，以及 `schema_migrations` 里 0094 那一行。删掉后 schema 回到 0.1.275 的契约，就可以滚动回退了。详见 OVH 部署记录。

## 2026-11-11

### 核心 0.1.275 + moderation 0.8.2（`b33650368`，无迁移）

- 0.8.1 上线后对这批改动做的一轮代码质量整理，缓存的规则不变。对使用者可见的只有提示词审核"概览"页的两行：新增"未写缓存的审核（期间有人工处理或缓存被换）"，原来的"正在写入共享缓存的结论"改叫"等待写入共享缓存的审核（当前）"。
- moderation 三处小的行为变化：片段特别多的审核写到一半失败时，已写进 KV 的键从本节点内存里删掉并通知其他节点；流程异常率告警的 KV 失败按缓存的口径计数；片段键在 KV 里的有效期向上取整到整秒。
- 核心：插件 KV 的校验规则只写一处（`sdk/protocol`），单键和批量调用、SDK 报同样的错；单键 `KVSet` 的有效期有了上界（过大的值原来会溢出成"不过期"，现在报错）；批量读超限时提前返回。SDK 拒绝负的有效期（原来不到 1 秒的负值会写成"不过期"）。现有插件没有传这类值的。
- 内部：判定缓存的代码统一用词、合并重复的写入逻辑、注释每件事只讲一处；测试拆成五个文件，运行时间减半；文档去掉从未发布的中间版本。详见 `RELEASE-MODERATION-0.8.0.md` 第 8 节、CONTRACTS §72 的 0.8.2 条目和 §93。
- 北京时间 23:16–23:25 滚动升级，两节点轮流让出，不停服、没关渠道；完成后内置同步把 moderation 从 0.8.1 升到 0.8.2。
- 回滚：moderation 装回 0.8.1 即可（先重新上传 0.8.1 的包，内置同步只升不降）；核心回 0.1.274（无迁移）。

### 核心 0.1.274 + moderation 0.8.1（`ba75109f3`，无迁移）

- **每个页面的标题和说明都显示在顶栏**，页面里不再另占一行。原来只有标题文字和菜单完全相同的页面才这样；个人设置、全站概览、全站日志、用量概览、使用日志，以及提示词审核、动态权重等所有插件页面，现在都一样。菜单名不变，顶栏显示页面自己的标题（菜单「个人设置」对应顶栏「个人中心」）。
- 详情页的版本号、状态徽章在宽屏下跟在顶栏标题后面（插件详情、价格编辑、价格同步、插件授权确认、发布进度）；手机上顶栏只放标题，这些内容留在页面里。
- 价格来源、价格编辑、价格同步页去掉了页头的「返回」按钮，插件详情去掉了「← 插件」一行：顶栏面包屑已有上级页面。
- UI 契约 3.9.0（`provideTitleContext` 的第二个参数改为 `PageHeadSink`，CONTRACTS §94）；现有插件不用重新构建。
- 带上此前已构建、未发布的 0.1.273：插件批量 KV 调用（`KVGetMany` / `KVSetMany` / `KVDeleteMany`，CONTRACTS §93，Host API 仍是 9）和 moderation 0.8.1（判定缓存改用批量调用，见 `RELEASE-MODERATION-0.8.0.md` 第 7 节）。0.1.273 没有单独上线。
- 北京时间 21:20–21:28 滚动升级，两节点轮流让出，不停服、没关渠道。
- 回滚：核心回 0.1.272（无迁移）；moderation 回 0.8.0 要先重新上传 0.8.0 的包再升级（内置同步只升不降）。

### moderation 0.7.4（`824a860a9`，无迁移，核心仍 0.1.272）

- 提示词审核“概览”“测试”页在 360 像素及更窄的手机上不再横向滚动：并排卡片的最小列宽原来写死 360 / 340 / 260 像素，比窄屏的内容区还宽，现在不超过容器宽度，窄屏自动变成单列。宽屏不变。
- 只改插件界面；接口、配置、迁移都不变。
- 北京时间 03:42 单独升级插件（约 5 秒），核心没动，不停服、没关渠道。
- 回滚：moderation 回 0.7.3。

### 核心 0.1.272 + moderation 0.7.3（`75f06b778`，无迁移）

- **手机上页面不再被撑出横向滚动**：列表卡片里放不下的内容在卡片边缘裁掉。0.1.271 核验时提示词审核“审核记录”页宽 427 px，原因是插件给分数标签写了比卡片格子还宽的固定宽度。
- **手机批量条的按钮放不下时**：可以横向滑动，被遮住的一侧渐隐提示；只露出一部分的按钮点一下只滚进视野、不触发操作（最后一个通常是删除），再点才执行。
- 会话绑定规则页、发布者密钥在手机卡片里不再伸出格子。
- moderation 0.7.3（只改界面样式）：手机上分数/分类标签、流程页的绑定分组在格子里换行显示完整，筛选栏按钮放不下时换行（英文界面观察名单页原来伸出屏幕）。宽屏不变。
- moderation 0.7.2（模型拒绝 `temperature` 时去掉参数重发）此前从分支单独构建上线，这次并入 develop；0.7.3 在它之上只多了样式。
- 只改控制台和 moderation 的样式；接口、Host API、UI 契约版本都不变，其余 9 个内置插件与 0.1.271 完全相同。
- 北京时间 02:34–02:37 滚动升级，两节点轮流让出，不停服、没关渠道；moderation 02:36:50 两节点切到 0.7.3。
- 回滚：核心回 0.1.271（无迁移），moderation 回 0.7.2。

### 核心 0.1.271（`4ec74abc7`，无迁移）

- **密钥页接入地址包含协议转换可达的地址**（CONTRACTS §92.5）：手动配置说明和编辑窗口的分组说明里，除分组自己平台的地址外，还列出经协议转换可调用的其它协议地址（分组说明里默认折叠）。快捷配置的客户端清单不变，仍只给分组自己平台的客户端。
- Magpie 手动填写说明的字段名改成 Magpie 界面上的叫法（API 密钥、Anthropic 地址、OpenAI 地址、Responses 地址、Gemini 地址、余额查询地址、余额字段），并说明各项在它的供应商表单里的位置。
- **手机上的批量条**：勾选后列表上方不再多出一段空白，占位改到列表末尾；批量条出现时右下角的“新建”按钮隐藏，页面底部只留一份空白。密钥页、账号页和用到批量条的插件页（动态权重、提示词审核）都生效，插件不用重建。
- 英文界面密钥页的单复数（1 key / 2 keys）。
- `/LOBE-ICONS-LICENSE.txt` 登记为控制台保留路径（0.1.270 漏登记，插件接口不能再占用这个路径）。
- 只改控制台和 SDK 的一行路径名单；接口、Host API、UI 契约版本都不变，内置插件与 0.1.270 完全相同。
- 北京时间 00:10–00:15 滚动升级，两节点轮流让出，不停服、没关渠道。
- 回滚：回核心 0.1.270（无迁移）。

## 2026-11-10

### 核心 0.1.270（`9fd26b12b`，无迁移）

- **API 密钥页重做**（CONTRACTS §92，参考 new-api 令牌页）：列表可按名称或密钥前缀搜索，按状态（已启用 / 已禁用 / 已过期）和分组筛选；可多选或跨页全选后批量复制、启用、禁用、删除。密钥列显示掩码，可就地显示和复制；状态列区分已启用、已禁用、已过期、额度用尽；新增“可用模型”“IP 限制”列，“限速”“创建时间”默认隐藏（列设置里可打开）；额度列改为显示剩余。行内启用开关改为“启用 / 禁用”文字按钮，“重新生成”移到编辑窗口。搜索框里粘贴的完整密钥只按前 12 个字符查找，明文不进请求地址。
- **快捷配置**：行操作“快捷配置”可一键导入 CC Switch（按客户端）和 Magpie（一个提供商带上该 Key 可达的全部协议地址和余额查询），也可打开手动配置说明。只保存了哈希的旧密钥不能一键导入。
- **平台品牌色**：平台、账号、模型名按厂商配色并带厂商标记（账号、分组、使用日志、用量概览、模型价格、我的模型各页）；分组徽章不带平台图标。分组页不再显示“可服务的平台”，没有账号的分组在账号数前给出警告图标；分组详情的接入地址包含经协议转换可达的端点。表格里的问题说明改为警告图标加悬浮提示。
- 接口：`GET /me/api-keys` 新增可选参数 `q`、`status`（`active`|`disabled`|`expired`）、`group_id`；不带参数时结果与之前相同，值非法返回 400。其余接口、Host API、UI 契约版本都不变，内置插件与 0.1.269 完全相同。
- 滚动升级期间，旧核心会忽略新的筛选参数、返回全部密钥（不报错）；控制台对跨页全选的结果按当前筛选再过一遍，批量操作不会越出筛选范围。
- 北京时间 22:22–22:33 滚动升级，两节点轮流让出，不停服、没关渠道。
- 回滚：回核心 0.1.269（无迁移）。

### 核心 0.1.269 + codex 0.1.3（`4f8ab5b44`，无迁移）

- **ChatGPT（Codex）官方用量重置次数**（docs/PLUGIN-CODEX.md §10）：Codex 设备码账号可查看 OpenAI 发放的官方重置次数（账号列表“余额”列的徽标、账号详情“官方重置”标签页），并用“使用官方重置”行操作消耗一次来清零已用满的用量窗口（需确认，不能撤回；没有可重置窗口时不扣次数）。新管理权限 `codex:reset`；codex 新增宿主权限 `accounts.auto_state`（重置成功后清除本插件设置的自动停用与冷却）。
- 核心：宿主接口 `SendAccountRequest` 经账号代理发送插件请求，`CLEAR` 自动状态时顺带清冷却（CONTRACTS §91）；控制台 UI 3.8：插件可声明账号详情标签页、账号行操作和 `account.list.quota` 额度装饰，均可按 `accountTypes` 只对指定账号类型显示（§91b）。Host API 仍 9。
- 其余 9 个内置插件与 0.1.268 完全相同。codex 0.1.3 要求核心 ≥0.1.269，内置同步等核心计划完成后才升级，两节点同时切换。
- 北京时间 19:38–19:40 滚动升级，两节点轮流让出，不停服、没关渠道；codex 19:40:40 切到 0.1.3。
- 回滚：回核心 0.1.268（无迁移），codex 退回 0.1.2。

### 核心 0.1.268（`b4b2caf0b`，无迁移）

- **插件设置只从已安装插件进入**（CONTRACTS §90）：系统设置视图去掉“插件设置”组，剩网关、分组与定价、计费与通知、运行环境四组。已安装插件列表 CCGateway 一行的“设置”打开 `/system/ccgateway`、邮件等插件打开 `/plugins/<key>?tab=settings`，侧栏停在控制台视图并高亮“已安装插件”，面包屑“已安装插件 > …”。旧地址 `/settings?tab=plugin:<key>` 跳到 `/plugins/<key>/settings`，`/plugins/ccgateway/settings` 跳到 `/system/ccgateway`。
- 只改前端与文档；内置插件与 0.1.267 完全相同（anthropic 仍 0.3.1）。
- 北京时间 15:57–16:09 滚动升级，两节点轮流让出，不停服、没关渠道。
- 回滚：回核心 0.1.267（无迁移）。

### 核心 0.1.267 + anthropic 0.3.1（`b278765d3`，无迁移）

- **侧栏第四版**（CONTRACTS §90）：分组、模型价格搬进“系统设置”的新组“分组与定价”（`/groups`、`/prices`、`/prices/sources` 打开时侧栏是设置视图，面包屑以“系统设置”开头）；CCGateway 不再占系统菜单，只在系统设置“插件设置”组和已安装插件列表的“设置”按钮进入（`/system/ccgateway`）。管理员组平铺只剩账号、代理、动态权重、提示词审核，然后是用户、插件、火山方舟、系统四个子菜单和系统设置。
- 去掉“平台”菜单（`/platforms` 跳到 `/accounts`，平台标识一律取 `/me/platforms`）、“余额流水”菜单（用户列表行菜单的“余额流水”仍可打开 `/ledger?user_id=…`）和 anthropic 插件的“模型目录”菜单。
- anthropic 0.3.1：manifest 去掉 `ui` 与 `ui.menu` 宿主权限（只减不增，升级不需要管理员确认）；`GET /models` 管理接口保留。其余 9 个内置插件与 0.1.266 完全相同。
- 北京时间 14:55–15:06 滚动升级，两节点轮流让出，不停服、没关渠道。
- 回滚：回核心 0.1.266（无迁移），anthropic 退回 0.3.0。

### 核心 0.1.266（`4a34c1e8b`，无迁移）

- **内置会话绑定规则只按协议匹配**（CONTRACTS §15.5）：`claude-code-session`（`anthropic.messages`）去掉 `models:["claude-*"]`，与 `openai-prompt-cache-key`（`openai.chat`、`openai.responses`、`openai.responses_ws`）一样不限模型、不限 User-Agent。无迁移：核心启动时内置同步把未改过（`customized=false`）的内置规则改写为新定义；管理员改过的保持原样，点“恢复默认”后同样不限模型。
- 规则编辑框的模型、User-Agent 为空时占位显示“任意”（原先是 `claude-*`、`claude-cli` 示例，看着像已填值）。
- 内置插件与 0.1.265 完全相同，插件都不重建。
- 北京时间 13:37–13:45 滚动升级，两节点轮流让出，不停服、没关渠道。
- 回滚：回核心 0.1.265（无迁移）。

### 核心 0.1.265 + dynweight 0.5.5（`83ddf09f4`，无迁移）

- **侧栏第三版：设置归设置，功能归功能**（CONTRACTS §90 重写）：系统设置里的功能页搬回控制台侧栏。管理员组平铺账号、分组、平台、代理、模型价格、CCGateway、模型目录、动态权重、提示词审核、余额流水；“用户”（用户、角色与权限）、“插件”（已安装插件、插件市场、发布者）、火山方舟、“系统”（集群节点、定时任务、核心升级、审计日志）是可展开的子菜单；最后一项“系统设置”。
- **系统设置换侧栏**：点“系统设置”后整个侧栏换成设置菜单（网关、计费与通知、插件设置、运行环境四组），顶部“返回控制台”回到进来前的页面；设置页里的第二列导航和手机下拉框去掉。设置页地址仍是 `/settings?tab=`；插件设置在 `/plugins/<key>/settings`（`/settings?tab=plugin:<key>` 跳过去）。
- **CCGateway 独立页** `/system/ccgateway`，只在 ccgateway 插件启用时出现在菜单里；`/plugins/ccgateway/settings` 跳过去。`GET /me/menus` 形状和区 id 不变，SDK 不变。
- 内置插件 dynweight 0.5.5：清单只把菜单 `section` 从 `system` 改回 `gateway`，其余内置插件与 0.1.264 完全相同。
- 北京时间 05:22–05:26 滚动升级，两节点轮流让出，不停服、没关渠道；计划完成后内置同步把 dynweight 热切换到 0.5.5。
- 回滚：回核心 0.1.264（无迁移）；dynweight 0.5.5 装在旧核心上菜单进网关区，可不降级。

### 核心 0.1.264 + dynweight 0.5.4（`d2af79927`，无迁移）

- **侧栏三组**（CONTRACTS §90）：控制台（仪表盘、API 密钥、模型与价格、用量概览、使用日志，有全站权限再加全站概览、全站日志）、个人中心（钱包、个人设置，接插件的“我的”菜单）、管理员（账号、分组、模型价格、模型目录、提示词审核、余额流水、用户、插件子菜单，最后一项“系统设置”）。`GET /me/menus` 的形状和区 id 不变。
- **系统设置**：平台、代理、角色与权限、已安装插件、插件市场、发布者、集群节点、定时任务、核心升级、审计日志并入 `/settings` 的外壳，左侧二级导航分 网关 / 计费与通知 / 用户与权限 / 插件 / 插件设置 / 系统 六组，各页地址不变，顶栏面包屑“系统设置 › 页面”。
- 内置插件 dynweight 0.5.4：清单只把菜单 `section` 从 `gateway` 改成 `system`（动态权重进“插件设置”组），其余内置插件与 0.1.263 完全相同。
- 北京时间 03:34–03:39 滚动升级，两节点轮流让出，不停服、没关渠道；计划完成后内置同步把 dynweight 热切换到 0.5.4。
- 回滚：回核心 0.1.263（无迁移）；dynweight 0.5.4 装在旧核心上菜单进旧“系统”区，可不降级。

### 核心 0.1.263（`3c89d9f12`，无迁移）

- **同优先级均衡负载**（CONTRACTS §89）：系统设置 → 调度策略 分为“故障策略 / 均衡负载”两个标签（`/settings?tab=failure&sub=balance`）。均衡负载四项：均衡策略（默认 / 流量）、基于上限负载调度、均衡指标（RPM / 并发 / TPM）、根据模型限速。只影响同一优先级内新会话和换号的挑选，已绑定的会话不迁移。
- 新接口 `GET/PUT /settings/scheduling`，设置存 `settings` 表的 `scheduling` 行，缺行即默认值（全部关闭），默认值下调度结果与之前完全一致、不读 Redis。核心改变了层内占比时，`usage_logs.sched_decisions` 多一条 `"plugin":"core"`。
- 内置插件与 0.1.262 完全相同，插件都不重建。
- 北京时间 01:42–01:44 滚动升级，两节点轮流让出，不停服、没关渠道。
- 回滚：直接回核心 0.1.262（无迁移；`scheduling` 行旧核心不读）。

## 2026-11-09

### 核心 0.1.262（停服发布，迁移 0092、0093）

协议层三期（设计见“sup2api 核心通用协议层设计”）与同期各线程的改动一起发布。

- **声明式上游与自定义上游**（CONTRACTS §86）：账号类型在清单里用 `upstream` 声明上游（预设 openai/anthropic/gemini，可覆盖路径、鉴权、请求头、过滤字段、固定改写），核心本地构造请求，插件进程拿不到 API Key；只有清单的插件（`runtime: "none"`）；插件可用 `extend` 在声明结果上追加。openai 0.4.0、gemini 0.3.0、relay 0.3.0 改为只有清单，anthropic 0.3.0 只保留模型目录；新内置插件 custom 0.1.0：新建账号里的“自定义上游”（OpenAI / Anthropic / Gemini 兼容三类），账号上可改鉴权、请求头、各协议路径。
- **参数覆盖与插件的顺序**（§84）：账号参数覆盖先执行，插件在覆盖结果上再改；请求头同样插件的头盖过覆盖的头。鉴权头只由上游声明的 auth 模板写。影响：codex 这类老插件自己构造的请求头不能再被账号参数覆盖改掉。
- **通用配置项**（§87）：插件可按账号类型声明调度、限流、用量限制、模型映射、参数覆盖、请求头透传、超时、代理各项的显示 / 可改 / 默认 / 锁定（代理可声明必填），核心强制；锁定值在账号下次保存时写入。核心编辑器开放给插件（UI 3.7）；新插槽 `account.editor.section`。
- **四种协议互转**（§88）：OpenAI chat、OpenAI responses、Anthropic messages、Gemini 两两互转（含流式、工具调用、推理、图片），质量分 good / fair / discouraged（Anthropic ↔ Gemini 经 Responses 两跳）。调度先按优先级，同优先级内原生优先、质量高的先用。转换默认宽松（allow），账号或分组可设 safe / strict；转不了或策略拒绝时跳过该账号类型，都不行才回 400 `unsupported_conversion`。转去 Anthropic 时缺省 `max_tokens` 由网关设置 `claude_default_max_tokens`（默认 8192）给出；发给 Gemini 的图片链接由核心下载（`media_download_max_mb`，默认 64）；没有计数端点的账号类型 count_tokens 本地估算。使用记录新增转换明细（等级、步骤、丢失），可按转换筛选。
- **调度优先级反转**：`priority` 改为数值越大越先用（与 new-api 一致）。
- **账号界面**：操作改为文字按钮（全平台按钮统一为文字），限额数字四色显示，新建账号默认并发 0（不限）；账号编辑窗口各步骤固定同一尺寸。
- **仪表盘**：统计改读小时汇总表 `usage_hourly`（迁移 0092，含 usage_logs 触发器），运营统计查询放宽超时。
- 内置插件：openai 0.4.0、gemini 0.3.0、anthropic 0.3.0、custom 0.1.0（新，启用）、dynweight 0.5.3、moderation 0.7.1；ccgateway 0.1.132、codex 0.1.2、mailer 0.1.1、volcengine 0.12.6 不变。
- 回滚：回 0.1.261 前要先把插件退回旧版、停用 custom，再撤掉 0092、0093 新增的表、列、触发器（见 OVH 部署记录）。

### 核心 0.1.261（`56efabffd`，无迁移）

- 账号限额悬浮卡片的按模型明细全部从 Redis 读取，`GET /accounts/:id/rate-models` 不再查使用记录：网关每次结算时把本次 token（与 TPM 同口径）加到账号按 UTC 整点的哈希 `rl:account:<id>:tpd:<整点 unix 秒>`（field = 客户端模型，TTL 26 小时，仿 new-api 渠道的 TPD 哈希）；TPD 按请求时区的 0 点起累加各小时，模型名单取这些小时和最近一小时出现过的模型（按 TPD 最多 100 个）（CONTRACTS §68.7）。
- 升级当天（11-09）的 TPD 从各节点换上新版本起算（北京时间 ccp 16:25:33、ovh 16:26:54），之前的用量不计入；次日起完整。
- 卡片说明文字（中英文各一条）随口径更新。内置插件与 0.1.260 完全相同（codex 0.1.2）。
- 北京时间 16:23–16:27 滚动升级，两节点轮流让出，不停服、没关渠道。
- 回滚：直接回核心 0.1.260（无迁移）。

### 核心 0.1.260（`3a9c661ff`，无迁移）

- 账号列表“并发/RPM/TPM/会话”列的悬浮卡片按模型显示明细（仿 new-api 渠道的 RPM / TPM / TPD / SPM 明细）：表头 模型 / 并发 / RPM / TPM / TPD / 会话，第一行是全部模型，其余按并发、RPM、TPM、TPD 倒序；卡片打开时每 2 秒刷新。TPD 是浏览器所在时区当天的非缓存输入加输出（来自使用记录）。
- 网关每次尝试多登记一个不设上限的按模型并发槽位（`account-md:<model>`）和按模型的 60 秒窗口计数（`md:<model>`），只用于展示，不参与限流和调度；新接口 `GET /accounts/:id/rate-models?tz=`（CONTRACTS §68.7）。
- 内置包里的 codex 换成线上已在用的 0.1.2，其他插件不变。
- 北京时间 15:21–15:24 滚动升级，两节点轮流让出，不停服、没关渠道。
- 回滚：直接回核心 0.1.259（无迁移）。

### codex 0.1.2（`7f1f0b733`，插件单独升级，核心不变）

- 设备码登录（`codex_device`）账号显示 5 小时与周用量两个额度窗口，自动刷新；查询由核心发送，插件只构造请求（manifest `quota`）。`chatgpt_siwc` 账号仍不提供额度窗口。无新增宿主权限。
- 北京时间 14:52:55 上传升级，两节点约 3 秒切到 0.1.2，不停服、没关渠道。
- 回滚：升级回 codex 0.1.1（包仍在插件存储）。

### 核心 0.1.259（`84f6121ed`，无迁移）

- 账号列表改为按添加时间倒序（`created_at DESC, id DESC`），新账号排在最前；改优先级或权重不再让行换位置，控制台自动刷新时行保持不动。调度顺序与列表顺序无关，不受影响（CONTRACTS §18.2，`1439c016f`、`028b7e919`）。
- 账号列表布局压缩（`84f6121ed`）：紧凑模式下额度单元格每个窗口一行，查询报错改成第一个窗口旁的警告图标，观测时间和被动标记移到各窗口的悬浮提示（详情页不变）；登录邮箱与账号名重复时不再多显示一行；整页只有一个创建人时隐藏创建人列；测试、编辑改为图标按钮；优先级、权重、最近测试列收窄，紧凑行左右边距 0.5rem。
- 插件不变（moderation 0.7.0、dynweight 0.5.2、codex 0.1.1 等照旧）。
- 回滚：直接回核心 0.1.258（无迁移）。

### 核心 0.1.258 + moderation 0.7.0 + dynweight 0.5.2（无核心迁移；moderation 插件迁移 0009）

- 修复：新建 ChatGPT（Codex）账号时提示“无法加载插件表单”。`GET /ui/plugins` 以前会漏掉只有原生入口（native 账号表单）的插件，现在照常返回；插件列表或插件模块还在加载时，账号编辑页显示加载中，不再显示“表单不可用”（`ba0eb813f`）。
- 账号列表状态列前加了启停开关（手机卡片在标题旁）：只有已启用的账号显示为开。打开就是手动启用，会清除自动禁用；关闭就是手动禁用。批量启用也包括自动禁用的账号；行菜单给自动禁用的账号加了“手动禁用”（`5c5fa32dc`）。
- 新钩子点 `gateway.attempt`（CONTRACTS §85）：选定账号后、发往该账号之前，每次尝试都执行一次（含换账号重试和 WebSocket 每一轮），插件能拿到账号 ID（`RequestMeta.account_id`），只能放行或拒绝。`gateway.request` 钩子可以回 `skip_attempt_hooks`，让核心跳过本插件这次请求的 attempt 钩子（`787bd4bdd`）。
- moderation 0.7.0（内置包自动升级，插件迁移 0009 新表 `flow_accounts`）：审核流程除了绑定分组，还可以绑定账号（分组内某个账号，或任意分组的某个账号）。按最具体的绑定生效：分组+账号 → 账号 → 分组 → 默认分组 0。只按分组绑定的请求照旧在请求入口审核，按账号绑定的在选定账号后审核（`96edf882c`）。需要核心 0.1.258。
- dynweight 0.5.2（内置包自动升级）：评估窗口最短 3 秒（与 new-api 一致），评估任务每 5 秒运行一次；关闭插件时立即重置所有已降权的权重；已不再调度的账号不再评估；基准权重变化后不丢弃新流量的第一个窗口；状态颜色改用组件色调，账号名称批量读取（`f80f85a01`、`a2792fd9a`、`0b24a961f`）。
- codex 仍是 0.1.1，其他插件不变。
- 回滚顺序：先把 moderation 回退到 0.6.2（0.7.0 要求核心 0.1.258，账号绑定存放在 `flow_accounts`，0.6.2 不读它），再回退核心到 0.1.257（核心无迁移）；dynweight 可回 0.5.1。

### 核心 0.1.257 + dynweight 0.5.1 + codex 0.1.1（`dca8628ef`，迁移 0091）

- 账号新增“请求参数覆盖”（CONTRACTS §84，迁移 0091 `accounts.param_override`）：格式兼容 new-api 渠道的 `param_override`（旧的平铺对象和 `operations` 操作列表），可改请求体（set、delete、追加、替换、正则替换、copy/move 等）和请求头（set_header、delete_header、pass_headers 等），支持条件和 `return_error`。每次尝试在模型映射之后、插件构造上游请求之前执行。账号编辑页“高级 › 请求转发”里编辑，弹窗有模板、JSON 视图和试运行（`POST /accounts/param-override/preview`，试运行会标出执行失败的操作）。
- 新增内置插件 codex 0.1.1（随核心内置包安装并启用）：ChatGPT 订阅账号，支持 Codex 设备码登录和 Sign in with ChatGPT，提供 /v1/responses（含 WebSocket 模式），经核心转换也能接 /v1/chat/completions。仅供账号所有者自用，请求如实标明来源为 sup2api，不伪装 Codex CLI。
- 核心配合 codex 的改动（CONTRACTS §83）：账号类型可声明 `streamOnly`，非流式请求在上游强制走流式再合成 JSON 响应；同平台 chat → Responses 转换，只支持 Responses 的账号类型也能接 /v1/chat/completions（旧式 functions、自定义工具、web_search_options 等会转换，没有对应项的参数直接丢弃，只拒绝 n>1 和音频）；WebSocket 每轮都调用插件构造请求并应用补丁（§83.6）。
- Responses WebSocket 会话不再有空闲超时（去掉首条消息 30 秒、两轮之间 300 秒的限制），客户端断开、节点让出或上游关闭时才结束；两侧每 30 秒 ping 保活，30 秒没有回应就关闭那一侧（`dca8628ef`）。
- 安全修复（`20419123f`）：用户通过 `PATCH /users/:id` 改自己的密码或邮箱、通过 `DELETE /users/:id/security` 重置自己的二次验证时，必须提供当前密码（开了二次验证还要验证码）；对已禁用用户的权限比较按其角色计算，重新启用也要检查，堵住拿 user:update 接管已禁用管理员的路子；流式响应内容已返回、用量事件前客户端断开时，按预扣的估算计费（`usage_extract=precharge`），不再记成免费。
- dynweight 0.5.1（内置包自动升级）：配置页仿 new-api 重做，规则和策略合成“调整项”编辑，分组配置和账号覆盖改成表格加弹窗，统一底部保存栏；账号页权重徽标显示升降箭头或“仅统计”，悬浮卡片显示状态和最近变化。`GET /weights` 返回 state、changed_at、adjust_off。
- 账号列表权重列的插件徽标不再换行到数字下面（`f7a944a37`）。

## 2026-11-08

### 网关 0.1.133 + 核心 0.1.256 + dynweight 0.5.0 + ccgateway 0.1.132（`e8ef5124d`，无迁移）

- 网关 0.1.133：核心升级改为逐个节点滚动（rolling-v1），升级中的节点先让出流量，另一节点继续服务，无迁移的版本不再停机；去掉准入看门狗（`07f9db0f2`）。
- 核心 0.1.256：默认请求体上限提高到 128 MB，由核心统一限制（ccgateway 0.1.132 的引擎同步放到 128 MiB）；计费在余额锁内批量结算，预扣失败更快返回（`87b79cc76`）；账号页插件扩展点（UI 3.6：账号操作、工具栏插槽、表单挂件保存）。
- dynweight 0.5.0：动态权重从账号编辑页移出，改用账号页插件扩展点展示和操作。

## 2026-11-07

### 核心 0.1.254（`428d457aa`，无迁移）

控制台适配手机（屏幕宽度小于 768px），宽屏布局不变（UI SDK 3.5.0，只有前端改动）：

- 顶栏更窄：语言和深色模式挪进头像菜单，避开刘海和底部手势区；侧边菜单切换页面后自动收起。
- 列表页（账号、API 密钥、用户、分组、代理、余额明细、使用记录等）改成卡片：标题、状态和关键字段在卡片上，其余字段点“详情”展开，行操作放在卡片底部。“列设置”变成底部弹出的“字段”面板。
- 筛选收成一行：保留搜索框，其余条件放进“筛选”按钮（带已选数量）打开的底部面板，里面有重置和完成。使用记录的导出 CSV 和列设置也放进这个面板。
- 新建按钮（新建账号、用户、代理等）变成右下角的悬浮圆形按钮，页面底部会留出空间，不遮挡分页和卡片按钮。分页改成“< 3 / 12 >”简洁样式，批量操作栏固定在底部。
- 弹窗、下拉菜单、可搜索的选择框和时间范围改成底部面板或整页；手机和触屏上按返回键或手势先关闭弹层，不离开页面。
- 按钮和输入框在触屏上加大，输入框用 16px 字号避免 iOS 自动放大；统计卡片每行两张，图表、标签页、步骤条、长 IP 和长文本都按手机宽度排版。

### 核心 0.1.253（`cd505b30d`，无迁移）

- 修复：由插件执行上游请求的账号（如 Anthropic API Key 账号）成功请求的使用记录里，粘性规则和是否命中一直为空；现在会正确记录。粘性统计（Redis）本来就正常，这次只修记录。

### 核心 0.1.252 + anthropic 0.2.9（`80cde9581`，迁移 0090）

- 粘性规则可以配置“透传请求头”（写法同账号请求头透传：`*`、`regex:正则` 或请求头名称）：命中规则的请求把这些客户端请求头转发到上游，不覆盖插件和账号已设置的头，账号透传的禁止列表照样生效。粘性规则弹窗新增该项。
- 内置 claude-code-session 规则默认透传 x-claude-code-session-id、agent-id、parent-agent-id、request-class、agent-type 五个头；内置 anthropic 平台 passHeaders 增加 request-class、agent-type。
- anthropic 插件 0.2.9（随核心内置包发布并自动升级）：默认转发上述五个 x-claude-code-* 头，未配置请求头透传的 Anthropic API Key 账号也会带上，下游网关可据此区分子代理会话。

## 2026-11-06

### 核心 0.1.251（`01009036d`，无迁移）

- 账号编辑页新增第 4 个分区“高级”，里面是“请求转发”组：请求头透传和各项上游超时（从“调度与限流”移来）。导航摘要如“透传 * · 超时跟随”，都没配时显示“全部跟随默认”（`d16ba3b03`、`01009036d`）。
- 账号列表状态列不再显示灰色的“不自动禁用”标签和说明（`97062578b`）。

### 核心 0.1.250（`0570a9451`，迁移 0089）

- 账号新增“请求头透传”（CONTRACTS §81）：规则可写 `*`、`regex:正则` 或请求头名称，最多 32 条，插件自己设置的头优先。凭证、逐跳头、客户端地址（X-Forwarded-For、X-Real-IP 等）和网关控制头（x-sub2api-*、x-kin-*）任何规则都不透传。账号编辑页“调度”分区可配置。
- 内置 anthropic 平台的 passHeaders 增加 x-claude-code-session-id、x-claude-code-agent-id、x-claude-code-parent-agent-id（`2fdd291a9`）；anthropic 插件仍是 0.2.8，插件里的同名改动未发布。

### 核心 0.1.249（`f0206570c`，无迁移）

- 只有“刷新”“新建”等按钮、没有筛选的页面，宽屏时按钮放进顶栏标题旁，不再单独占一行（仪表盘、分组、API 密钥、平台、发布者、角色、两个概览、节点、定时任务、核心升级）。手机上不变。
- 使用记录：筛选栏一行多放一项，“列设置”挪到“导出 CSV”旁边；概览的“重置/搜索”接在筛选行末尾。
- 插件页标题和菜单一致，不再重复显示标题和说明。

### 核心 0.1.248（`b15cd0f4b`，无迁移）

- 账号页工具栏并成一行：紧凑显示、自动刷新、刷新、新建账号和搜索、筛选放在同一行，不再单独占一行。自动刷新改成按钮加菜单；2xl 以下筛选框收窄，中文界面 1366px 起、英文 1440px 起都是一行。

### ccgateway 0.1.131（`a4396d717`）

- 修复：账号原地升级 Worker + CLI 之后，如果容器被删掉需要重建，会因为找不到旧版本 CLI 而建不起来。

### ovh 控制器宿主启用会话记忆 Valkey

- 新建的 CCGateway 账号把会话记忆存进宿主上的 Valkey：每个账号只能访问自己的数据，24 小时过期，过期后按历史重新计算；Worker 或容器重启不再丢记忆。现有账号不受影响。

## 2026-11-05

### ccgateway 0.1.130 + 核心 0.1.247（`45297934c`，无迁移）

- 新账号的 CLI 换成 Claude Code 2.1.318，请求带上和官方一致的工具清单头；修复三方 WebSearch 的辅助请求被当成主线程、工具循环后压缩导致请求链断开的问题。老账号保持原版本。
- 核心加会话记忆相关设置。
- ovh 插件包存储超出新上限，删除了 ccgateway 0.1.0～0.1.125 的旧版本（已备份）。

### 核心 0.1.246（`03f641100`，迁移 0088）

- 新增访问密钥：脚本和工具可以用 `sak_` 密钥以用户身份调用控制台 API，入口在个人中心。权限只能是用户自己权限的子集，用户失去权限时密钥立刻跟着失去；密钥不能改密码、二次验证、通行密钥和会话，也不能创建密钥，插件接口暂不接受（CONTRACTS §80）。
- 修复权限勾选框：真实点击会触发两次，等于没点。角色页用的是同一个权限树。

### 核心 0.1.245（`4364f3abf`，迁移 0087）

- 新增通行密钥（Passkey）登录和二次验证（验证器应用 + 备用码）。开了二次验证的账号，密码登录后还要输验证码（CONTRACTS §79）。
- 普通用户新增三个菜单：个人中心（资料、语言、密码、二次验证、通行密钥、登录会话）、钱包（余额、消费、流水，右上角余额链接到这里）、模型与价格（按分组显示可用模型和乘过倍率的价格，`GET /me/prices`）。
- 管理员可以在用户列表重置用户的二次验证和通行密钥。

### 核心 0.1.244（`43060bee5`）

- 使用记录页的标签页（用量明细、错误请求、调用 IP、用户排行、余额变动）改成筛选栏第一项“日志类型”下拉框，`?tab=` 链接照常可用（CONTRACTS §66.7）。
- 使用记录页第一行新增“请求类型”下拉框，选项来自当前搜索下出现过的协议；`GET /usage/summary`、`GET /me/usage/summary` 支持 `group_by=protocol`。刷新按钮移到导出旁边。

### 核心 0.1.243（`cb31afd22`）

- 修复权限提升：创建角色和给用户分配角色时，操作者必须持有被授予的全部权限（CONTRACTS §43.6）。

### 核心 0.1.242（`6fd65922c`）

- 控制台把使用记录拆成“概览”和“使用记录”两个菜单，管理员和普通用户都一样。概览是合计卡片和图表，使用记录是请求列表和各个标签页。
- 使用记录页显示六项统计：消耗、基础额度、缓存命中跟随时间范围，RPM、TPM、成功率只看近 1 分钟。新增 `GET /usage/realtime`、`GET /me/usage/realtime`（CONTRACTS §66.7）。
- 管理员的统计接口加进程内缓存：概览卡片 15 秒内直接返回，到 30 秒前返回旧值并在后台刷新；统计查询按查询串缓存 30 秒（CONTRACTS §66.3）。

### 网关 0.1.132（`d51ac8f0d`）

- Redis 里只保存节点密钥的哈希，peer 协议升到 2，两个节点要一起换。
- `REDIS_URL` 走 TCP 且没有密码时，网关拒绝启动。
- 私有转发入口收窄转发头。
- 主节点的插件包上传限制并发和总量。

## 2026-11-04

### 核心 0.1.241 + ccgateway 0.1.129（`ed8f932a1`）

- RPM、TPM 按精确的近 60 秒窗口计算，TPM 在准入时预占，响应结束后换成实际用量。
- 账号满并发时排队等待，进行中的请求不再因为并发槽位被切断。
- 同一会话的请求留在同一账号，按周负载降低账号的选中概率，并显示账号的限额等级（迁移 0086）。
- 重试规则可以关闭原账号重试；默认只在换账号有用时才重试 429。

### 核心 0.1.240 + ccgateway 0.1.128（`b41fad7fb`、`841ce6b16`）

- CCGateway 全链路支持 `/v1/messages/count_tokens`。计数不占并发、RPM、TPM 和额度，失败不影响账号，也和粘性无关（CONTRACTS §11.6）。
- Worker 和 CLI 没有全量升级，未升级账号的计数回 503 并换账号。

### ccgateway 0.1.127（`c8f63b05e`）

- 托管账号的上游 429 只有额度真的用满才自动禁用，其他情况原样返回客户端（CONTRACTS §69）。

### 核心 0.1.239（`f71ee5f77`）

- 修复多个插件同时建 schema 时，共享迁移函数授权的并发竞态。

### 核心 0.1.238（`88ad5db99`）

- 插件上传时检查任务上限，任务可以分多次续跑（CONTRACTS §77.8）。
- 修复运行时任务不论超时设多长都被 60 秒切断，以及插件“任务”页签刷新后表格变空。

### 核心 0.1.237 + 网关 0.1.131（`2701738f6`）

- 插件定时任务全部走任务框架，manifest `jobs[]` 增加 `scope` 和 `title`。
- Host API 从 8 升到 9，要先升网关再升核心。

### 核心 0.1.236（`7d6b6e51b`）

- 新的定时任务框架和控制台“系统 → 定时任务”页面，原有的 20 个循环任务迁入（CONTRACTS §77，迁移 0076–0085）。0.1.235 没有单独发布，内容合在这个版本里。

### ccgateway 0.1.126 + guard 0.1.126（`4c5a519d6`）

- 新 Worker 的模型请求不再占槽位，并发只由核心的账号并发限制决定。
- guard 创建账号容器时不限制 swap。
- 只对新账号生效，现有账号容器没有变化。
