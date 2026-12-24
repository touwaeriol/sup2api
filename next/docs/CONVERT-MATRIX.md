# 协议转换矩阵（第 3 期技术规格）

设计文档：https://claude.ai/artifact/Moff7JVEEQdkcgRAL4KK3k （“sup2api 核心通用协议层设计”，“协议转换矩阵”一节）。本文件是第 3 期的实现规格，实现完成后并入 CONTRACTS §88（§86 为第 1 期，§87 留给第 2 期），本文件保留为转换器开发说明。迁移号 0093（develop 已有 0092_usage_hourly）。代码依据：develop b9b654ac5（含 §86 声明式上游）。

## 0. 定案

设计已定（用户 2026-11-09 确认）：

1. 四种文本协议两两互转：OpenAI chat（`openai.chat`）、OpenAI responses（`openai.responses`）、Anthropic messages（`anthropic.messages`）、Gemini generateContent（当时是 `gemini.generate` / `gemini.stream_generate` 两个协议，2026-12-05 起并为 `gemini.generate` 的两个端点，CONTRACTS §156）。
2. 质量等级（行 = 客户端协议，列 = 上游协议）：

   | 客户端 \ 上游 | chat | responses | anthropic | gemini |
   |---|---|---|---|---|
   | chat | — | good（2026-12-04 #26 P3b 起经 IR） | fair（已有，重写） | fair |
   | responses | good | — | fair（已有，重写） | fair |
   | anthropic | fair | fair | — | fair |
   | gemini | fair | fair | fair | — |

   （2026-12-03，#25 P3a：所有对都经 IR 直连，不再有两跳，见 §4。discouraged 这一档保留，内置转换器不再产生。）

3. 调度：优先级（priority）优先；同一优先级内原生优先，再按等级（good → fair → discouraged）。原生与转换的先后由管理员用优先级控制。等级和实际步骤记入使用记录。
4. 丢失策略（账号或分组上选）：`allow`（默认，丢掉并记录）、`safe`（会丢工具定义或工具调用时拒绝）、`strict`（任何有损都拒绝）。拒绝 = 跳过该账号，不计失败切换次数。优先级：账号 > 分组 > 默认 allow。
5. 每对覆盖：请求、非流式响应、SSE；文本、图片、工具定义与调用、推理内容、结束原因、用量。用量按上游协议规则读，计费不受转换影响。
6. count_tokens：上游没有对应端点时由核心 tokenizer 本地估算，不占限流和额度。（2026-12-05 #26 B3 起：Anthropic 与 Gemini 的计数端点互转，顺序是原生 → 转换计数 → 本地估算，见 §8。）
7. 不做：WebSocket 上游仍只走原生；异步任务端点不转换；Anthropic prompt 缓存标记不与 OpenAI 的缓存参数互转。（2026-12-05 #26 B1 起：Responses WebSocket 客户端可由没有 WebSocket 上游的类型经 HTTP 逐轮服务，§3.5；WebSocket 上游仍只走原生。异步任务端点、缓存标记不变。）
8. relaykit（AGPL）只参考行为，不拷代码；sup2api 保持 LGPL-3.0。
9. 2026-11-09 用户对第 13 节各项的答复（§13“已定决策”）：严格转换改宽松；优先级优先；所有账号类型都接受转换、没有退出机制；chat 客户端输出 `reasoning_content`；D5–D9 参考 new-api。

> **补充（2026-11-19，CONTRACTS §121）**：另有同平台的生图转换 `openai.images → openai.responses`（当时生图、改图是两对，2026-12-05 起改图端点也属 `openai.images`；good，独立实现，不经 IR，过渡单元，只服务自己这一对），把生图接口的请求转成带 `image_generation` 工具的 Responses 请求、把应答转回生图接口的形状（9.9）。
>
> **补充（2026-12-04，#25）**：类型没有声明的协议一律经转换、由账号开放，不再区分同平台与跨平台；清单的同平台适配声明退役，改为 `suggestedProtocols` / `conversionOptions`（5.1，CONTRACTS §83.3、§110、§121.1）。
>
> **补充（2026-12-05，CONTRACTS §156）**：一个协议可以有多个端点。`openai.images_edit` 并入 `openai.images`，`gemini.stream_generate` 并入 `gemini.generate`；转换注册表与矩阵按协议，解析请求、发上游、写回答按端点，上游端点由核心选（§5.1）。

### 0.1 覆盖矩阵与等级（2026-12-05，讨论串 #26，CONTRACTS §154）

内置平台声明的协议共 11 个（2026-12-05 起，CONTRACTS §156；之前 13 个）：openai 5 个（`chat`、`responses`、`responses_ws`、`embeddings`、`images`，`images` 有生图、改图两个端点），anthropic 2 个（`messages`、`count_tokens`），gemini 4 个（`generate`、`count_tokens`、`embed`、`batch_embed`，`generate` 有非流式、流式两个端点，各有 v1 与 v1beta）。行 = 客户端协议，列 = 上游协议；“原生”是类型声明了客户端协议，不经转换。转换只在同一任务类型之内（`Unit.Task`：对话 generate、嵌入 embed、计数 count，§4），所以下面按任务分表，跨表的格子（如 chat → embeddings）一律不适用。第一方插件自己声明的协议（`typesafe.systemone`、`grok_media.*` 的视频任务与语音）没有转换器，只原生直通。

**文本对话**

| 客户端 \ 上游 | openai.chat | openai.responses | anthropic.messages | gemini.generate |
|---|---|---|---|---|
| openai.chat | 原生 | good（#26 P3b 起经 IR） | fair | fair |
| openai.responses | good | 原生 | fair | fair |
| anthropic.messages | fair | fair | 原生 | fair |
| gemini.generate | fair | fair | fair | 原生；只声明非流式、流式其中一个端点的类型由**形式转换**服务另一个（good，无损，不算协议转换，§9.15） |
| openai.responses_ws | good（经 IR） | good（传输直通，不经 IR，§3.5） | fair（经 IR） | fair（经 IR） |

- 12 个 HTTP 方向都经 IR 直连（§4）。`gemini.* → openai.responses` 的 `json_object` 缺口随 P3b 解除。
- `openai.responses_ws` 只做客户端一侧，由没有 WebSocket 上游的类型经 HTTP 逐轮服务（§3.5）。**不做**：任何协议 → `openai.responses_ws` 上游，以及 HTTP 客户端 → WebSocket 上游。声明 WebSocket 的账号类型都同时声明 HTTP 的 `openai.responses`，没有只能走 WebSocket 的上游；WebSocket 客户端 → WebSocket 上游仍是原生直通。

**嵌入**（§9.11）

| 客户端 \ 上游 | openai.embeddings | gemini.batch_embed | gemini.embed |
|---|---|---|---|
| openai.embeddings | 原生 | fair | 不作目标 |
| gemini.embed | fair | 不转换（同一 API） | 原生 |
| gemini.batch_embed | fair | 原生 | 不转换（同一 API） |

- `gemini.embed` 只有入站侧：OpenAI 的 `input` 可以是数组，发往 Gemini 一律用 `batchEmbedContents`，避免多条输入选到单条端点。
- Anthropic 没有嵌入接口：不适用。

**计数**（§8、§9.13）

| 客户端 \ 上游 | anthropic.count_tokens | gemini.count_tokens | 没有可转换的计数端点 |
|---|---|---|---|
| anthropic.count_tokens | 原生 | fair | local（本地估算） |
| gemini.count_tokens | fair | 原生 | local |

- OpenAI 平台没有声明计数端点：OpenAI 账号服务计数请求仍是本地估算。
- 计数协议不单独开放，跟随同族生成协议（`anthropic.messages`、`gemini.generate`，CONTRACTS §110.2）。

**生图**（§9.9 末、§9.12）

| 客户端 \ 上游 | openai.responses | gemini.generate | openai.chat | anthropic.messages |
|---|---|---|---|---|
| openai.images（生图、改图两个端点） | good（过渡转换器，CONTRACTS §121） | fair（经 IR，Gemini 出图模型） | 不适用 | 不适用 |

- 生图入站侧需要 `image_output` 能力，只和提供它的出站侧配对（`gemini.generate`），chat、Anthropic 没有标准的图片输出，不出现在可勾选列表里。
- **不做**：Gemini 出图请求 → `openai.images` 上游（生图接口只有一句提示词和参考图，装不下多轮历史、系统指令和工具；以后要做，目标应是 Responses 的 `image_generation` 工具）；对话协议客户端 → `openai.images` 上游（理由相同）。
- **不适用**：生图与改图端点互不顶替（同一协议，但没有 `formOf` 配对，CONTRACTS §156.2）；Anthropic 没有生图接口。
- 文本客户端经 Gemini 出图模型：Responses 客户端拿到 `image_generation_call` 输出项；chat、Anthropic 客户端丢弃图片并记 image 损失（没有标准写法，不用 Markdown data URL 这类非标准做法）。
- 生图只收 JSON 请求体，multipart 在网关入口回 400；`n` ≠ 1 回 400，不拆成多次上游请求。

> **修订（2026-11-17，用户要求）**：第 9 条里的“所有账号类型都接受转换、没有退出机制”（D3）不再成立。跨平台协议转换默认关闭，要在账号上为具体的模型开启（账号字段 `model_protocols`）；账号还可以用 `protocols` 关掉本平台协议。没开转换的账号在转换之前就被调度过滤，候选账号全部如此时请求返回 404。转换器、等级、调度顺序、丢失策略（第 1–8 条）都不变；同平台转换（chat ↔ Responses）不算协议转换，默认照常。规则见 CONTRACTS §110、[DESIGN-2026-11-17-PROTOCOL-BINDING.md](DESIGN-2026-11-17-PROTOCOL-BINDING.md)。本文以下各节保留当时的决定，受影响处另加修订说明。

本规格定下的实现方式：

- 响应侧统一用一个内部表示（IR）：每个协议一个 reader（上游 → IR）和一个 writer（IR → 客户端），请求侧同样经 IR（canonReq）：每个协议一个 parser 和一个 builder。任意两个协议由各自的四侧自动组装成一对（§4），不逐对登记，也不经第三个协议。
- 转换器不判断策略：只把每个字段归为“映射 / 有损（带类别）/ 不可能”，策略由网关按账号判断。
- 转换留在核心（`server/internal/gateway/convert`），在交给插件之前完成：转发 V2 起平台插件的 `Execute` 拿到的是已经转换成上游协议、改写完的完整请求体，响应的转换也由核心在中继时做（CONTRACTS §112.2）。
- 推理内容跨协议只传文本，签名和加密推理状态不跨协议携带（参考 new-api，§3.2）；例外是 Gemini 签名经 Anthropic 客户端的 gts1 往返（§9.10）。
- 现有两个严格转换（chat/responses → anthropic）重写为宽松转换；`protocol-codec`（含 `strict`）在本期末删除。现状（2026-11-16）：`a853227ff` 已删掉 `protocol-codec/strict` 和 `convert/openai_anthropic.go`，`server/go.mod` 不再引用 `protocol-codec`，`next/` 里也没有别的模块 import 它；模块本身和 `go.work` 里的条目仍保留，因为根目录旧版 `backend/` 经 `replace` import 它的根包和 `modelpolicy`（`backend/internal/pkg/apicompat`、`claude`、`openai`），根目录 `Dockerfile`、`deploy/Dockerfile`、`backend/Dockerfile` 也复制它，`backend-ci.yml` 每次推送都会构建。要删它，得先让旧代码不再依赖它（需要用户决定是否动旧代码）。

## 1. 现状

> 本节是第 3 期开工时（2026-11-09）的现状，存档不改。之后的变化：手写的 chat → responses 已删除（#26 P3b），WebSocket 客户端可经 HTTP 逐轮转换（#26 B1，§3.5），计数端点可互转（#26 B3，§8）。

### 1.1 代码

- `server/internal/gateway/convert`：
  - `convert.go`：`Converter{From, To, Request, Response, NewStream}`、`StreamConverter{Event, Flush}`、`Registry`（按 (from,to) 精确查找，`Lookup` / `CanConvert` / `Pairs`），`builtins` 三项。
  - `prepared.go`：`PreparedConverter.Prepare(body) (Converter, []byte, error)` 返回绑定本请求的转换器；`RequestError`（“无法表达”，网关返回 400 `unsupported_conversion`）；`DropReporter.Dropped() []string`（§83.2，只打 debug 日志）。
  - `openai_anthropic.go`：包一层 `protocol-codec/strict`（chat、responses → anthropic，严格：`reasoning_effort`、`developer` 角色、缺 `max_tokens`、`stop` 以外的大量字段一律拒绝；响应里的 thinking 对 chat 客户端直接失败；对 responses 客户端把 Anthropic thinking 包成 `sup2api-anthropic-thinking-v1:` 信封放进 `encrypted_content`）。
  - `openai_chat_responses.go`：chat → responses，宽松（§83.2），1900 行，手写 SSE 转换。
- `protocol-codec`（包 `apicompat`，2026-10 为 ccgateway 引入）：`AnthropicToResponses`、`AnthropicToChatCompletionsRequest`、`ResponsesToChatCompletionsRequest`、`ChatCompletionsToResponses`、各自的响应与流状态机。除 `strict` 引用 `AnthropicToResponsesResponse` / `ResponsesToChatCompletions` 外**没有任何调用方**。带 codex/DeepSeek 特化（强制 `parallel_tool_calls`、`verbosity: medium`、按模型名丢 `temperature`、namespace/tool_search、推理缓存），并且静默丢字段——§83.2 已因此决定不复用。
- 路由 `gateway/routing.go`：`planRoutes` 先加原生路由，再对每个账号类型 `addConvertedRoute`：按 `b.Type.Platforms` 顺序、平台端点顺序找**第一个**能转换的端点（“first match”），不看质量。转换在 `attempt` 里懒执行（`typeRoute.upstreamBody`），`RequestError` 直接 `attemptReturn`（已计 1 次尝试，不再试别的类型，见 `strict_conversion_admission_test.go`）；其他转换错误 `attemptFailover`，之后 `usable()` 跳过同类型账号。
- 调度 `dispatch.go` `pick`：所有路由类型的账号混在一起按 priority → 加权随机，原生和转换不分先后（§12 写的“原生优先”只体现在列表顺序）。
- 使用记录：`usage_logs.protocol`（客户端）、`upstream_protocol`、`anomalies`（扁平字符串 JSON，含 `failure_policy`、`availability` 两个 trace）。没有转换相关字段。
- count_tokens：`anthropic.count_tokens`、`gemini.count_tokens` 两个端点（billing free）；`tokenCounting()` 时不占并发、RPM/TPM、额度，不写粘性。没有本地估算路径；不支持计数端点的类型不服务它。`internal/tokenizer`（tiktoken o200k/cl100k，`Count(ctx, text, enc)`）已用于预扣估算（`prompt_count.go`、`extractPromptText`）。
- 设置：网关设置行 `gateway`（`gateway/settings.go` `GatewaySettings`，`GET/PUT /settings/gateway`，控制台 `GatewaySettingsCard.vue`）。SSRF 检查在 `internal/netguard`（`gateway/ssrf.go` 调用）。
- 账号/分组：`accounts` 已有 `header_passthrough`（0089）、`param_override`（0091）等列；`groups` 有 `model_filter_mode`、`environment`。调度快照 `core.AccountRef`（`account/directory.go` `groupSnapshot`），分组随 API Key 认证带入 `core.GroupInfo`（`apikey/apikey.go`）。迁移只要求编号唯一。
- 账号类型接口 `account/types.go`：`endpoints[].native=false` 表示经转换，靠 `CanConvert`。`sdk/manifest/check/corefloor.go` 的 `SamePlatformConversions` 只有 `chat → responses`。
- 插件声明（develop）：codex 只声明 openai `responses`/`responses_websocket`（streamOnly）；volcengine 声明 openai+anthropic+volcengine；custom 三类各声明一家全部端点。

### 1.2 每对的复用与改造

| 对 | 现状 | 做法 |
|---|---|---|
| chat → responses | 已接入，宽松 | 保留；`drop(path)` 改成 `drop(category, path)`；流式与 JSON 响应保留现有手写实现，增加 `reasoning_content` 输出（推理摘要文本）；其余以后可迁到 IR，本期不动 |
| responses → chat | codec 里有，未接入 | 新写请求侧；响应走 chat reader + responses writer；codec 的测试用例移植为样例 |
| chat → anthropic、responses → anthropic | strict 已接入 | 重写请求侧为宽松（一个 anthropic 构造器，两个入口）；响应走 anthropic reader + chat/responses writer；strict 的测试输入移植为样例：strict 接受的输入（推理信封相关的除外），新转换在 `strict` 策略下必须零损失、请求语义等价；`sup2api-anthropic-thinking-v1:` 信封不再生成，请求里遇到按普通“别家推理”丢弃 |
| anthropic → chat、anthropic → responses | codec 里有，未接入 | 新写，codec 只作行为参考 |
| chat/responses → gemini、gemini → chat/responses | 无 | 新写，行为参考 relaykit `gemini_chat`、`oai_chat/to_gemini_*`（只看行为） |
| anthropic ↔ gemini | 无 | 两个方向都由各自协议的两侧组成（§4），无专门代码 |

## 2. 转换器接口

### 2.1 类型（`convert/convert.go`；`Loss`、`Event` 等是 `sdk/irconv/canon` 类型的别名）

```go
type Grade int8 // 越小越好
const (
	GradeNative      Grade = 0 // 只用于路由，转换器不返回
	GradeGood        Grade = 1
	GradeFair        Grade = 2
	GradeDiscouraged Grade = 3
	GradeLocal       Grade = 9 // 只用于 count_tokens 本地估算路由
)
func (g Grade) String() string // native | good | fair | discouraged | local

type LossCategory string
const (LossTool = "tool"; LossReasoning = "reasoning"; LossImage = "image"; LossOther = "other")

type Loss struct {
	Category LossCategory
	Path     string // 客户端请求里的路径 "tools[2]"、"messages[3].content[1]"；上游响应里的路径 "response.content[2]"
}

// MediaFetcher 下载 http(s) 媒体，返回 MIME 与 base64；同一请求内按 URL 缓存。只给到 Gemini 的转换用（D6）。
type MediaFetcher func(ctx context.Context, url string) (mime, b64 string, err error)

type Options struct {
	Ctx    context.Context
	Model  string       // 客户端模型（c.model，Gemini 取自路径）
	Stream bool         // 客户端是否流式（c.stream）
	Fetch  MediaFetcher // 网关提供；nil 时遇到需要下载的 URL 返回 RequestError
	ClaudeDefaultMaxTokens func(model string) int // 网关设置（D5）
}

type Converter interface {
	From() string
	To() string
	Grade() Grade
	// Prepare 转换一个请求，返回绑定本请求的转换器（注册表里的实例无状态、可并发）。
	Prepare(body []byte, opt Options) (Converter, []byte, error)
	Response(body []byte) ([]byte, error) // 只在绑定后的转换器上调用
	NewStream() StreamConverter           // 同上；每次调用独立状态
}

// LossReporter：绑定后的转换器实现。Prepare 之后返回请求侧损失；
// Response / 流 Flush 之后再追加响应侧损失（Path 以 "response." 开头）。排序、去重。
type LossReporter interface{ Losses() []Loss }

```

（`HopReporter` 已删除：转换不经第三个协议，`Hops(c)` 恒为 `[From, To]`。）

- 去掉 `Converter.Request` 和 `DropReporter`：`Prepare` 必须实现（`convert.Prepare` 辅助函数删除；测试桩 `fakeConv` 跟着改）。`Losses(c)`、`Hops(c)` 两个辅助函数对未实现接口的转换器返回 nil / `[From, To]`。
- `RequestError` 保留，只表示“不可能”（§2.2 第 3 类），与策略无关。
- `Registry`：按协议登记两侧（§4），过渡转换器的 `Grade()` 须 ∈ {good, fair, discouraged}；`Resolve(from, to) (Converter, bool)`：返回这一对的转换器（过渡转换器，或两侧合成的一个）；`CanConvert` 改用 `Resolve`；`Pairs()` 返回 `[]PairInfo{From, To, Grade, Hops}`。`Lookup` 删除。

### 2.2 字段的三类处理

每个转换器对客户端请求的每个成员只做三件事之一，写进代码注释和本文 §9：

1. **映射**：有确定等价，或映射到对方文档里最接近的取值（`budget_tokens` → effort 档位、角色改名、schema 格式互转、`developer` → `system`、URL 媒体下载后内联）。不算损失。
2. **有损**：丢掉、位置改变、取值被截断或改写，但请求仍然合法、主要意图仍在。照常转换，记一条 `Loss`。
3. **不可能**：丢掉后请求意义全变或上游必然拒绝（`n > 1`、`previous_response_id`、`background: true`、Gemini `cachedContent`、要求图片/音频输出、空对话（含丢掉不能转换的部分之后什么都不剩：`conversation: nothing of the conversation can be converted`，各目标协议在 build 之前统一检查）、JSON 无效、字段类型错误、无效的 data URL）。返回 `RequestError`。

显式写成默认值的字段（`n: 1`、`logprobs: false`、罚分 0、`null`）等于没写，既不转换也不记录（沿用 §83.2 规则 4）。

### 2.3 损失类别（判定规则）

| 类别 | 何时记 |
|---|---|
| `tool` | 上游看到的**可调用工具集合**、**强制选择**或**工具调用历史**与客户端不同：工具定义（函数、custom、托管工具）被丢；`tool_choice` 的指定工具、`required`、`allowed_tools` 限制被放宽；历史里的工具调用、工具结果、托管工具调用/结果被丢或参数/输出被改写（参数 JSON 无效时被替换为 `{}`） |
| `reasoning` | 推理配置被忽略（例如因 `max_tokens` 太小或工具循环里缺签名而关掉 thinking）；历史里的推理内容（thinking 块、reasoning 项、thought 部件、签名、加密推理）被丢；响应侧上游的签名/加密推理状态无法带给客户端 |
| `image` | 输入图片（含工具结果里的图片）被丢或换成文字；`detail` 被丢 |
| `other` | 其他：采样参数、`stop`、`seed`、元数据、缓存标记、system 消息位置、文件/音频部件、`response_format` 细节、custom 工具的 grammar、`parallel_tool_calls: false` 无法表达等 |

工具定义细节（`strict` 标志、描述里的 `cache_control`、schema 中目标不支持的关键字）属于 `other`，不影响 `safe`。

### 2.4 策略判定点

转换器不知道策略。网关在**挑选账号时**（`pick` / 粘性绑定检查里的 `usable(ref)`，不在 `attempt` 里）：

1. 该账号路由需要转换且本请求还没转换过 → `Prepare(c.body, Options{...})`，结果按账号映射后的上游模型分槽缓存在 `typeRoute`（按 `c.bodyVersion` 失效：同一类型下映射到不同上游模型的账号各占一槽，交替挑选不重复转换，`Options.UpstreamModel` 传映射后的模型，Gemini 按它判断 2.x / 3.x）。只在挑选时真正考察到该账号时才转换（按 §5.2 的排序惰性进行），没被考察到的类型不转换、不下载媒体。
2. `Prepare` 返回错误 → 整个账号类型不可用（`RequestError` 记为“不可能”，其他错误记 warn）。
3. 否则取账号的生效策略 `effective(ref.ConversionLossPolicy, group.ConversionLossPolicy)`，对请求侧损失判定：`allow` 总通过；`safe` 有 `tool` 损失则拒绝；`strict` 有任何损失则拒绝。结果按 (路由, 策略) 缓存（只有 3 种）。
4. 被拒绝的账号不进候选池，不占并发槽、不计 `attempts`、不触发失败切换。拒绝原因记入 `c.convTrace.Rejected`。
5. 所有候选都因转换不可用（不可能或被策略拒绝）时，请求以 400 `unsupported_conversion` 结束（记录类型 `invalid_request`，`attempts = 0`），消息带第一条原因：`request cannot be converted to anthropic.messages: tools[1] would be lost (tool, policy safe)` 或 `RequestError` 的原文。有其他原因（忙、限流）时按现有规则返回那个原因。

与现状不同：`RequestError` 不再直接终止请求，而是跳过该类型继续试其他类型（与 §12“同类型其他账号跳过、不计失败切换次数”一致）；`strict_conversion_admission_test.go` 的期望改为“有原生账号时由原生账号服务，只有转换类型时 400、attempts 0”。

响应侧损失**从不拒绝**（上游已产生用量），只记录。

## 3. 响应侧中间表示（IR）

文件（2026-12-03 #25 T3 起协议单元在 SDK 的 `next/sdk/irconv/canon`，下文没写目录的 `ir.go`、`req_*.go`、`read*.go`、`write*.go`、`normalize.go`、`builtins.go`、`unit.go`、`reply.go` 都指这里；包布局见 §4.1）：`canon/ir.go`（类型）、`canon/read.go`（reader 共用部分）与 `canon/read_{chat,responses,anthropic,gemini}.go`、`canon/write.go`（writer 共用部分）与 `canon/write_{chat,responses,anthropic,gemini}.go`；核心的 `convert/pair.go`（通用对转换器，过渡）。

### 3.1 类型

```go
type Msg struct {
	ID, Model string
	Created   int64
	Blocks    []Block
	Finish    Finish
	Usage     Usage
}
type BlockKind uint8 // Text | Reasoning | ToolCall | Refusal | Image | Opaque（服务端工具等无法表达的块）
type Block struct {
	Kind        BlockKind
	Text        string     // 文本 / 推理摘要 / 拒绝
	Signature   string     // 上游自己的推理签名原文（Gemini thoughtSignature、Anthropic thinking.signature）
	SignedBy    Signer     // 谁签发的：{Family: 上游平台, Binding: 账号的 gts1 binding}；由转换器在 reader 交回后填，reader 不填
	Sealed      json.RawMessage // 只有上游自己能读的推理原文（redacted_thinking、带 encrypted_content 的 reasoning item）
	SealedBy    string     // 封存它的平台（anthropic | openai）
	// 签名与封存推理不跨平台携带：writer 带不走时记 reasoning 损失（Block.hasState）
	ToolID      string
	ToolName    string
	ToolKind    string     // function | custom
	Args        string     // JSON 文本（custom 为原始输入）
	Annotations []Citation // url_citation 统一形状 {url, title, start, end}
	MIME, Data  string     // Image：base64
	Raw         json.RawMessage // Opaque：原样保留，writer 决定丢弃并记损失
	Src         string          // 块在上游回复里的位置（不带 "response." 前缀，如 "output[2]"、"content[1]"），响应侧损失路径用它
}
type FinishReason uint8 // Stop | ToolUse | Length | Filter（四值；上游失败一律走 DeltaError，不借用结束原因）
type Finish struct {
	Reason       FinishReason
	Anthropic    string // Anthropic 上游的 stop_reason 原词（pause_turn 记为 Stop + 原词）；其他上游为空
	Raw          string // 上游原词，只用于日志和损失
	StopSequence string
}
type Usage struct {
	Set                                   bool
	Input                                 int64 // 含缓存（OpenAI/Gemini 口径）
	CacheRead, CacheWrite5m, CacheWrite1h int64
	Output                                int64 // 含推理
	Reasoning                             int64
}

// 流式增量
type Delta struct {
	Op     DeltaOp // Start | BlockStart | Text | Reasoning | ReasoningState | Sealed | Args | Citation | BlockStop | Usage | Finish | Error
	Index  int     // 块序号（按出现顺序从 0 起）
	Block  *Block  // BlockStart：Kind、ToolID、ToolName、ToolKind
	Text   string  // Text / Reasoning / Args 的增量；ReasoningState 的签名
	SignedBy Signer          // ReasoningState：同 Block.SignedBy
	Sealed   json.RawMessage // Sealed：同 Block.Sealed
	SealedBy string
	Cite   *Citation
	Usage  *Usage  // 累计值，后到的覆盖先到的
	Finish *Finish
	Err    *UpstreamError // {Status, Type, Message}
	Start  *Msg    // Start：ID、Model、Created
}

// 事件级接口，包内使用（不导出）：每个内置协议各实现一对
type eventReader interface {
	Event(ev Event) ([]Delta, error) // 上游一条 SSE 事件
	End() ([]Delta, error)           // 上游流结束
	JSON(body []byte) (*Msg, error)  // 非流式
}
type eventWriter interface {
	Write(ds []Delta) ([]Event, error)
	End() ([]Event, error)
	JSON(m *Msg) ([]byte, error)
	Losses() []Loss // 响应侧损失
}
```

`eventReader`、`eventWriter` 是协议实现内部的事件级接口。对外（注册表、网关、插件）用的是字节级的 `Reader`（`Feed(chunk)`、`Close()`）和 `Writer`（`Head()`、`Write(events)`、`Close()`），由 `Outbound.NewReader`、`Inbound.NewWriter` 给出（`canon/unit.go`，§4）：它们自己切 SSE、攒非流式的 JSON，再调事件级的一对。下文说的 reader、writer 指事件级这一对。

规则：reader 在知道用量时就发 `Usage`，只在协议的终止点发 `Finish`（chat：`[DONE]` 或流结束且见过 `finish_reason`；responses：`response.completed/incomplete`；anthropic：`message_delta` 带 `stop_reason`；gemini：带 `finishReason` 的块）。writer 在 `Finish` 时写终止事件，之后的增量丢弃；`End` 时没收到 `Finish` → 报转换失败（客户端看到截断，同 §83.2）。`Error` 立即按客户端协议写错误事件并结束。`ReasoningState` 只表示“这个推理块带了签名/加密状态”，内容不传。

增量顺序（reader 保证，writer 依赖）：`Start` 最先且只有一次；块按出现顺序从 0 编号，同一时刻最多一个打开的块，开始新块前先发上一块的 `BlockStop`；`Usage` 可出现在任何位置（累计值）；`Finish` 或 `Error` 之后不再有增量。reader 也可以实现 `LossReporter`，报告 IR 装不下的内容（无法映射的结束原因、没有 url 的引用）。

**IR 1.1 新增**（2026-12-04，讨论串 #26 A0；线格式与版本见 §3.3，配对见 §4）：IR 不只装对话，还装嵌入、计数和生图。新增的都是只加不改的字段，零值就是原来的含义：

| 位置 | 内部形式（`canon`） | 线格式（`ir/v1`） | 用途 |
|---|---|---|---|
| 请求 | `Request.Task`：`TaskGenerate`（零值）、`TaskEmbed`、`TaskCount` | `Request.task`，`TASK_GENERATE = 0` | 任务类型。普通对话请求线上不带这个字段 |
| 请求 | `Request.Embed *EmbedSpec{Dimensions, TaskType, Titles, EncodingFormat}` | `Request.embed` | 嵌入选项；每条输入是一条 user 消息里的文本部件（§9.11） |
| 请求 | `Request.Output *OutputSpec{Modalities, Image *ImageSpec{N, Size, AspectRatio, Quality, Background, Format, Compression, PartialImages}}` | `Request.output` | 生图选项；提示词是 user 文本（§9.12） |
| 请求部件 | `Part.ImageRole`：`ImageInput`（零值）、`ImageMask` | `Image.role`，`ROLE_INPUT = 0` | 生图编辑的蒙版 |
| 回答块 | `BlockEmbedding`，`Block.Vector []float32` | `BlockStart.TYPE_EMBEDDING`、`BlockStart.embedding` | 一条输入一个块，块序号 = 输入序号 |
| 回答块 | `Block.Revised` | `ImageData.revised_prompt` | 图片块上改写后的提示词 |
| 用量 | `Usage.CountOnly` | `Usage.count_only` | 计数回答：`Input` 是计数结果，不是真实用量，不计费 |

计数请求就是一个 `Task = TaskCount` 的对话请求，没有别的字段（§9.13）。Responses WebSocket 的逐轮转换不需要新字段：每条 `response.create` 就是一个 Responses 请求（§3.5）。

`convert/pair.go`：`pairConverter{from, to, grade, in Inbound, out Outbound}` 把客户端协议的入站侧和上游协议的出站侧合成网关路由持有的 `Converter`。`Prepare` = `in.Parse` → `out.Build`，绑定请求；网关自己驱动回答的两侧（`Replier.Reply` 给出 `out.NewReader`、`in.NewWriter`，§4.3、CONTRACTS §147），`Response`、`NewStream` 是给不自己驱动的调用方的同一条串接。每个协议只写一遍两侧，不按对写状态机。

### 3.2 推理跨协议（参考 new-api，D8）

- **响应侧只传文本**：上游的推理文本按客户端协议输出（chat `reasoning_content`、responses reasoning 项的 `summary`、anthropic thinking 块、gemini `thought: true` 部件）。上游的签名（Anthropic `signature`、`redacted_thinking.data`、Gemini `thoughtSignature`）和 OpenAI `encrypted_content` **不**带给客户端，记一条响应侧 `reasoning` 损失。anthropic writer 写 thinking 块时不带 `signature` 字段（与 new-api 一致）；responses writer 的 reasoning 项不带 `encrypted_content`。例外：Anthropic 客户端经 Gemini 账号时，Gemini 的 `thoughtSignature` 编成 gts1 值带给客户端（§9.10），不记损失。
- **请求侧丢弃别家推理**：客户端历史里的推理（chat `reasoning_content`、responses reasoning 项、anthropic thinking/redacted_thinking、gemini thought 部件与 `thoughtSignature`）到另一家上游时一律丢弃，记 `reasoning` 损失。解析器只负责读：这些都读进请求 IR 的 thinking 部件（文字、签名、封存原文）与部件上的 `signature`；丢弃发生在 build 之前的 `leaveOut`，损失记在客户端原路径。IR 因此保有客户端发来的全部推理历史，供将来能写回的 builder（同平台且签发方相同）和线格式使用。
- **不做信封、不做原生清理**：sup2api 不生成任何 `sup2api-` 推理信封（现有 `sup2api-anthropic-thinking-v1:` 停止生成）；原生路由不扫描、不改写请求。对话从转换路由换到原生账号时，客户端带回的无签名 thinking 等由原生上游自行处理（可能 400），靠粘性会话把对话留在同一账号（new-api 靠渠道亲和）。例外：gts1 值（§9.10）在发往非 Gemini 上游前清洗掉。
- **Anthropic 工具循环**：开了 thinking 且最后一条带 tool_use 的 assistant 消息里没有本家签名的 thinking 块（转换后必然没有）→ 本次不开 thinking，记 `reasoning` 损失（否则上游 400）。
- **Gemini thoughtSignature**：转换得到的每个 model 轮次，第一个 `functionCall` 部件（没有就第一个文本部件）写 `thoughtSignature` 旁路值 `skip_thought_signature_validator`（Google 文档公开的值，AI Studio 与 Vertex 都接受；new-api 用的 `context_engineering_is_the_way_to_go` 只写在 AI Studio 文档里），不记损失。部件已带恢复出的签名（`Part.Signature`，由 gts1 往返恢复，§9.10）时写原签名，不写旁路值。

### 3.3 线格式 `sub2api.ir.v1` 与内部形式的映射（2026-12-03，#25 T1）

IR 有两层。内部形式是 `sdk/irconv/canon` 的 `Request`、`Msg`/`Block`/`Delta`，内置转换器只用它。线格式是 `next/sdk/proto/sub2api/ir/v1/`（`common.proto`、`request.proto`、`event.proto`，生成到 `sdk/gen/irv1`），是插件转换器（`ConverterService`，核心一侧见 §4.3）与核心交换的形式：请求是一个 `Request`，回答是一串 `Event`，流式和非流式相同。

- **内部形式只有一份**，在 `sdk/irconv/canon`（#25 T3 把协议单元连同类型搬了过去，原来 `convert` 里未导出的 `canonReq`、`canonPart` 等现在就是 `canon.Request`、`canon.Part`，`canon_mirror_test.go` 已删）。改 IR 类型后要在 `irwire` 里补映射：`irwire` 的往返测试对每个导出字段要求有夹具值。未导出的字段（`Param.taken`、`Request.customTools`）是一次构造自己的记号，不过线。
- **映射在 `sdk/irconv/irwire`**：`EncodeRequest` / `DecodeRequest`，`Encoder` / `Decoder`（事件，`Encoder.Msg` 把完整回答写成事件）。内部→线→内部无损，但有六条规范形式：客户端回复的选项（`Request.Reply`：chat 的 `stream_options.include_usage`、旧式 functions）线格式没有字段，走 `ext`（键 `reply.include_usage`、`reply.legacy_functions`，值 `true`，排在 ext 最后），解码时放回；类型化参数的数字回来是最短十进制（`0.50`→`0.5`）；线格式字段装不下的值（小数的 `top_k`、非字符串的 `service_tier`）改走 `Request.ext`，键是参数名，builder 的 `take` 仍能取到；枚举没有的 effort 写法（`High`、OpenAI 新加的档位）同样走 `ext`（键 `reasoning_effort`），解码时放回 `Reasoning.Effort`，不留在 ext 里；标量的客户端路径不带，回来是 IR 路径（`sampling.temperature`）或元素路径加成员名；工具的 `details` 回来按固定顺序。
- **线格式比设计附录 A 多的字段**（为了无损）：`Ext.src`、`CacheMark.raw_json`、`Part.signed_by` / `client_token`、`File.text` / `data_url`、`ToolResult.unanswering`、`ToolChoice.src` / `Format.src` / `Reasoning.src`、`BlockStart.signature` / `signed_by` / `raw_json` / `src`、`EventBatch`。工具调用的签名放在 `block_start` 上，因为 Anthropic writer 在块开始时就要用它拼调用 id。
- **线格式有、内部形式还没有位置的**，解码时丢掉：`search`、`facts`、`alive` 事件，`Error.class` / `client_status` 等字段，损失的 `hop`（两跳已删，内部损失没有跳数）；`Start.usage_in` 解成一条用量增量；`TYPE_SEARCH` 和未知类型的块解成 opaque 块（writer 丢弃并记损失）。
- **`Decoder` 只查 `seq` 连续和单个事件是否完整**；块的顺序由读增量的一方查（`builder.apply`）。`DecodeRequest` 拒绝转换器不该产生的请求：没有角色的消息、没有种类的部件、不是 JSON 的成员。
- **版本登记 `irwire/since.go`**：`Version` 现在是 `1.1`，`added` 表登记 1.0 之后加的每个字段和枚举值。1.1（讨论串 #26）加了任务类型 `Request.task`（`TASK_GENERATE` 是零值，普通对话请求线上不带）、嵌入选项 `Request.embed`、生图选项 `Request.output`、图片部件的 `Image.role`（零值 `ROLE_INPUT` 是普通输入图，`ROLE_MASK` 是蒙版）、嵌入块 `BlockStart.TYPE_EMBEDDING` 与 `BlockStart.embedding`、计数应答的 `Usage.count_only`、`ImageData.revised_prompt`。新枚举的默认含义都是零值，所以发给 1.0 插件的对话请求和回答不会多出损失。注册表按任务类型配对（§4）。协商到 1.0 的插件转换器看不到任务类型：嵌入、计数请求发给它的出站侧时，`Build` 在调用插件之前返回 `RequestError`（`convert/remote.go` `remoteOutbound.Build`），否则会被当成对话构造；对话请求照常发。`Negotiate` 取两边较小的小版本，主版本不同报错；`Strip(m, version)` 把更新的内容从消息里去掉并逐项返回损失；`UnknownLosses(m)` 给每个带未知字段的位置返回一条损失。**往 proto 里加字段或枚举值必须在 `added` 里登记**，否则 `TestEveryNameIsRegistered` 失败（1.0 的名字清单在 `irwire/testdata/ir-1.0.names`，不再改动）。
- 重新生成：`cd next/sdk && buf generate`（CONTRACTS §2 的工具版本），只应改动 `gen/irv1`。

### 3.4 normalize 阶段（2026-12-03，#25 t76）

客户端发来的对话比上游肯收的松：没人回答的调用、调用已被裁掉的结果、拆在两条消息里的并行调用、以模型开头或结尾的对话。请求在 parse 之后、build 之前先整形：顺序是 `Inbound.Parse`（parse → `unsign`，§9.10）→ `Outbound.Build`（`leaveOut`，§3.2 → normalize → build）。规则在 `canon/normalize.go`，每条是只看请求的函数 `func(c *Request, l *losses)`；每个协议作为**目标**时跑哪些规则登记在 `builtinProtocols` 的 `normalize` 里。

| 规则 | 做什么 | chat | responses | anthropic | gemini |
|---|---|---|---|---|---|
| `dropEmptyTurns` | 什么都没说的 assistant 消息（没有部件，或只有空文本）删掉，不记损失 | ✓ | ✓ | ✓ | ✓ |
| `pairTools` | 调用与结果配对，见下 | ✓ | ✓ | ✓ | ✓ |
| `joinSplitUser` | 同一条客户端消息被拆成的几段 user 消息（解析器把每个工具结果单独成消息，结果转成文本后两段相邻）合回一条：路径相同，或一个在另一个之下 | ✓ | ✓ | ✓ | ✓ |
| `leadingUser` | 对话以 assistant 开头时前面补一条 user：`[Earlier conversation omitted.]` | — | — | ✓ | ✓ |
| `trailingUser` | 对话以 assistant 结尾（已说完的回合或 prefill）时后面补一条 user：`[Continue.]` | — | — | — | ✓ |
| `shortCallIDs(n)` | 超过上限的调用 id 换成 `call_` 加原 id 的 sha256 前 32 位十六进制，调用和结果一起换 | 40 | 64 | — | — |

`pairTools`：一个 assistant 回合是连续的若干条 assistant 消息；回合里有调用时这几条合成一条（客户端把并行调用拆开的情况）。回合的调用由它后面、下一条 assistant 消息之前的结果回答。整形后回合后面先是每个调用一个结果，按调用顺序，然后是原来跟在后面的其他消息，顺序不变：

- 没有结果的调用补一个合成结果，标为错误：`No result is available for this tool call: the turn was interrupted before it finished.`；
- 夹在别的消息之间的结果提到回合后面；
- 同一个调用的第二个结果丢掉，记 tool 损失；
- 不回答这个回合任何调用的结果（调用被裁掉了、来得太晚、Gemini 的 `unanswering`）转成 user 内容 `Tool result[ for call <id>][ (error)]:` 加原文，图片和文件跟在后面，记 other 损失；
- 没有名字的调用连同它的结果丢掉，各记 tool 损失（内置解析器遇到没有名字的调用直接报请求错误，这条是给插件转换器的 parse 结果准备的）；
- 对话里用过的调用 id 再次出现时，后面的调用和它的结果一起改成 `<id>_<第几次>`（有的客户端每轮都用 `call_0`），不记损失。

约定：

- 规则补进去的都是固定文字，没有客户端路径，所以同一段历史每次转出来字节相同（上游的前缀缓存不受影响），也不记损失；只有改写或丢掉客户端原有内容时才在原路径记损失。chat、responses 的 builder 遇到没有路径的 `is_error`（合成结果）不记损失。
- system / developer 消息规则一律不动，位置由 builder 决定（2026-11-19 的 json_object 决定不受影响）。
- 到 Gemini 时，结果和同一回合的文本仍写在同一条 user 内容里（结果在前），没有拆成两个回合：拆开会出现两条相邻的 user 内容。
- 各 builder 不再自己配对：Anthropic builder 的 `pairTools`（丢掉未回答的调用和孤立结果）和首条前插 `.`、chat builder 的"只有调用的 assistant 消息并入前一条"、`shapeGeminiHistory` 都已删除。Anthropic builder 仍合并相邻同角色消息并把结果排在前面，Gemini builder 仍把相邻同角色消息写成一个回合。
- `openai.chat → openai.responses` 原来是手写转换器，2026-12-04（#26 P3b）起也经 IR，这些规则同样适用。
- 按任务（#26）：计数协议作为目标时跑同族生成协议的规则（`anthropic.count_tokens` 同 `anthropic.messages`，`gemini.count_tokens` 同 Gemini），计数结果因此与把同一段对话发给生成端点时一致。嵌入协议没有登记规则；生图请求只有一条 user 消息，到 Gemini 时跑的规则对它不起作用。`openai.responses_ws` 经 IR 时就是 Responses 的入站侧，规则由上游协议决定；直通到 HTTP Responses 时不经 IR，不整形（§3.5）。

### 3.5 Responses WebSocket 逐轮转换：HTTP 桥（2026-12-04，讨论串 #26 B1；`gateway/websocket_bridge.go`、`convert/responses_ws.go`）

`openai.responses_ws`（`/v1/responses` 的 WebSocket 模式，CONTRACTS §35）以前只有原生路由：账号类型的插件要有 `platform.websocket.v1` 能力，自己建上游 WebSocket。现在没有这种上游的类型也能服务它：会话的每条 `response.create` 当成一次流式 HTTP 请求，回答的每个 SSE 事件作为一条 WebSocket 文本消息发回。

**谁算原生**：类型声明了 WebSocket 端点、而插件没有 `platform.websocket.v1` 能力时，对这个端点按“没有声明”处理（`core.ServesNatively`，网关与账号模块共用）：不建原生路由，走桥，在账号上可勾选。以前这类类型（例如声明了 openai 全部端点的 API Key 类型）先被当成原生 WebSocket，随后被过滤掉，也不可勾选。

**会话的模式由第一轮决定**（`decideMode`），之后不变：

- 第一轮规划路由后，有原生 WebSocket 路由的类型、且组内有它们的可用账号（`candidateEligible`）→ 原生，和以前一样，后续轮次都走上游 WebSocket（`websocket.go`）；
- 否则有能经 HTTP 服务这一轮的类型 → 桥；
- 两者都没有 → 原生，这一轮照旧失败（404 等）。

**两条路径**（注册表里 `openai.responses_ws` 的两个单元，`responsesWSUnits`）：

| 上游协议 | 怎么转 | 等级 | 损失 |
|---|---|---|---|
| `openai.responses`（HTTP） | **传输直通，不经 IR**（`wsPassthrough`，过渡单元的位置，优先于两侧组装）。请求是去掉帧字段、展开历史后的这一轮原样；回答的事件原样转发。托管工具（shell、mcp、file_search 等）、`encrypted_content`、IR 没有位置的成员都不丢 | good；`Lossless()`，同一优先级内排在任何同等级转换之前 | 无 |
| `openai.chat`、`anthropic.messages`、`gemini.generate` | **经 IR**：`openai.responses_ws` 的入站侧就是 Responses 的入站侧（parser + writer），先去掉帧字段再解析（`wsInbound`）；上游侧是普通的出站侧 | 同 `openai.responses` 到该协议（chat good，其余 fair） | 同 Responses 客户端（§9） |

- `openai.responses_ws` 的 `API` 保持自身：标成 `openai.responses` 会被当成同一 API 而不配对，只声明 HTTP Responses 的类型（codex、grok-build、azure-openai 等）就没有目标。
- **帧字段**：`response.create` 顶层的 `type`、`generate` 是传输层的（`convert.WSFrameMembers`），桥在交给任何转换之前先去掉，入站侧解析前也再去一次。否则 Responses 解析器会把它们记成 other 损失，`strict` 策略下所有跨协议的轮次都会被拒。
- 每一轮和 HTTP 请求走同一条路（`serveRequest`）：限额、挑选、转换、扣首事件、换号、用量读取、计费、使用记录都相同，只是路由只留走桥的那些（`keepRoute`），而且按流式处理。

**连接内的历史与 `previous_response_id`**：HTTP 上游不保存连接状态，所以由会话保存。

- 会话记住“上一轮完成的回答”：那一轮的完整输入（已展开的历史 + 本轮 `input`），加上回答的输出项，以及回答的 id（`wsBridge.history`、`lastID`）。输出项取自 `response.completed` 或 `response.incomplete` 事件的 `response.output`，去掉各项的 `id`（不保存状态的上游不认识这些 id），加密推理、调用 id 等其余成员保留。直通路径存的是原始 JSON，经 IR 的路径存的是客户端发来的项和 writer 写出的项。
- `input` 是字符串时记成一条 user 消息项；不是字符串、数组或 null 时这一轮回 400 `invalid_argument`。
- 本轮带了 `previous_response_id`：等于本连接上一轮的回答 id 时，去掉这个字段，把保存的历史拼在本轮 `input` 前面；**不相等（包括本连接还没有完成过任何一轮）时，回错误事件 400 `previous_response_not_found`**（`invalid_request_error`），这一轮记为请求错误，连接保持打开。桥只续接本连接的上一轮，不认其他连接或 HTTP 请求的回答 id。
- 回答没有完成（失败、被截断、客户端离开）的轮次不改变历史，下一轮仍可以续接再上一轮。
- **413**：展开历史后的请求体超过请求体上限（网关设置 `max_request_body_mb`，`call.bodyLimit`）时，这一轮回错误事件 413 `request_too_large`，消息提示不带 `previous_response_id` 重新开始；不发上游，连接保持。

**预热轮**：`generate: false` 的一轮在本地应答，不发上游、不计费、不写使用记录。允许没有 `input` 或 `input` 为空。核心生成一个 `resp_` 开头的 id，发 `response.created`、`response.completed` 两个事件（`output` 为空、`usage` 为 null）。这个 id 和本轮的输入**记入历史**，下一轮用它作 `previous_response_id` 能对上。

**截断时补错误**：直通路径的上游流在终止事件（`response.completed`、`response.incomplete`、`response.failed`、`error`）之前结束时，桥自己发一条错误事件 502 `upstream_error`（“upstream stream ended unexpectedly”），客户端不会一直等。这一轮的使用记录改成失败（502）。经 IR 的路径由 writer 写客户端协议的错误事件（CONTRACTS §147.1），结果相同。上游的非流式错误回答（如 4xx JSON）转成一条错误事件，状态、`type`、`code`、`message` 取自上游。

**轮次中的 409**：一轮还没结束（包括桥上的一轮正在等上游）时客户端又发 `response.create`，回错误事件 409 `response_in_progress`，丢掉这条消息，正在进行的一轮不受影响。桥上的一轮在单独的 goroutine 里跑，会话循环照常读客户端消息、回 ping、观察排空。

**账号与换号**：每一轮先试上一轮成功服务它的账号（`preferAccount`，保住上游的提示缓存）：它没被排除、没被限流、路由可用并拿得到并发槽时直接用；否则交给正常的挑选。因为状态在核心，后续轮次可以换到任何能服务的账号，不必断开连接。轮内失败按 HTTP 的故障策略换号。

**结束与排空**：客户端离开时，正在进行的一轮被取消并记录（同 HTTP 的客户端断开）。节点排空时，等正在进行的一轮结束后以 `wsCloseRestart` 关闭连接；超过排空宽限仍未结束的一轮被取消。

**使用记录**：每轮一条，`protocol = openai.responses_ws`、`upstream_protocol` 是实际上游协议，`conversion.hops = ["openai.responses_ws", <上游协议>]`，等级如上表。

**不做**：任何协议 → `openai.responses_ws` 上游；HTTP 客户端 → WebSocket 上游（§0.1）。

## 4. 协议的两侧与注册表（取代多跳组合）

一个协议经它的两侧参与转换（`sdk/irconv/canon/unit.go`，核心的 `convert` 用别名引用）：

- `Inbound`：协议作为客户端协议。`Parse(ctx, ParseInput)` 把客户端请求读成 `Request`（内部 IR）并报告损失；`NewWriter(WriteOpen)` 返回把 IR 事件写成本协议回复字节的 `Writer`。
- `Outbound`：协议作为上游协议。`Build(ctx, req, BuildOptions)` 把 `Request` 写成上游请求（`Built`：请求体与损失）；`NewReader(ReadOpen)` 返回把上游回复字节读成 IR 事件的 `Reader`。
- `Reader`：`Feed(chunk)`、`Close()`，字节可以在任意位置切开。`Writer`：`Head()`、`Write(events)`、`Close()`。流式和非流式是同一套：JSON 回复就是 `Feed` 整个体、`Close` 时给出全部事件，`Writer` 在 `Close` 时写出一个 JSON 体。`Write` 收的是 reader 一次 `Feed` 给出的一批事件，协议可以为一批只写一个块（Gemini）。
- `Build` 不改动传入的 `Request`：内置协议在一份副本上取参数、去掉 builder 写不回的内容、整形对话（`canon/clone.go`），所以一次解析可以为每个尝试的账号各构造一次（`TestBuildLeavesTheRequestWhole`）。
- 回复还原请求时做过的事由各侧自己负责：writer 从 `WriteOpen.Request` 取客户端模型和 `Request.Reply`（是否要用量、旧式 functions）；reader 从 `ReadOpen.Built` 取被包成函数的自定义工具和签发签名的账号（gts1 binding），在交出事件前还原。

内置协议在 `canon/builtins.go` 的 `builtinProtocols` 里各登记一份 `builtinProtocol`（parser、builder、事件 reader、事件 writer，以及任务、能力、API）。共 10 个（CONTRACTS §156 之前 12 个）：四个对话协议（chat、responses、anthropic、gemini）两侧都有；两个计数协议两侧都有；嵌入 `openai.embeddings`、`gemini.batch_embed` 两侧都有，`gemini.embed` 只有入站侧；生图 `openai.images` 只有入站侧（`inboundOnly`）。`openai.responses_ws` 不在 SDK 里，由核心的 `convert/responses_ws.go` 登记（§3.5）。`canon.Builtins()` 把它们交给核心的注册表。Gemini 客户端的模型来自路径参数（`ParamModel`），是否流式由端点决定（`canon.EndpointStream`：解析看 `ParseInput.EndpointID`，构造看 `BuildOptions.EndpointID`）；`openai.images` 在 `images_edits` 端点上按改图解析，流式事件名按客户端端点（`WriteOpen.EndpointID`）取 `image_generation.` 或 `image_edit.`。插件转换器从 `irconv.Context.EndpointID` 读端点（入站侧是客户端的，出站侧是上游的）。

注册表（`convert/registry.go`）由若干 `Unit` 构建，建好后不再变：

- `Unit{Protocol, Inbound, Outbound, API, Task, Needs, Offers, Owner, Plugin, Version, Grade}` 登记一个协议的一侧或两侧；`Provider` 记录每一侧由谁提供（内置为 `core`）。
- `Inbound(p)`、`Outbound(p)` 取生效的一侧；`Providers()` 列出全部。
- 能否转换（#26 A0 起按任务配对）：客户端协议有入站侧、上游协议有出站侧，且
  - 两侧的任务相同（`Unit.Task`：`TaskGenerate` 零值、`TaskEmbed`、`TaskCount`），所以嵌入只配嵌入，计数只配计数，对话协议不会转到嵌入或计数端点；
  - 出站侧提供入站侧需要的全部能力（`Unit.Needs` ⊆ `Unit.Offers`）。能力目前只有 `image_output`（`canon.CapImageOutput`）：生图入站侧需要，`gemini.generate` 的出站侧提供，chat、Anthropic、Responses 的出站侧不提供；
  - 二者不是同一个 API（`gemini.embed` ↔ `gemini.batch_embed` 用 `Unit.API` 标成同一个）。
- 形式转换（2026-12-05，D29，§9.15、CONTRACTS §155、§156.5）不经注册表：同一协议的两个端点由清单 `formOf` 配对，网关按端点走原生路由、自己改回答形式（`formfit.go`）。注册表里没有形式转换的配对，`/protocols/matrix` 也没有形式格。
- 插件转换器的任务和能力（`convert/remote.go`）：任务按协议的 `domain` 推断（`embeddings` → embed，`count_tokens` → count，其余和插件平台的协议 → generate），所以插件替换内置的嵌入、计数侧时配对不变；`domain` 是 `images` 的入站侧需要 `image_output`；清单还不能声明能力，插件的出站侧不提供任何能力。**限制**：插件提供的生图入站侧只能配到核心的 Gemini 出站侧，插件的出站侧永远不会成为生图的目标（要支持得在清单 `converters[]` 加能力声明）。
- 等级：两侧自报等级（夹在 good 与 fair 之间）的较差者；跨平台最好是 fair。`Hops()` 恒为 `[from, to]`。
- 过渡转换器 `Unit{Legacy: c}`：不经 IR、只服务自己那一对的成对转换器，优先于两侧的组装。2026-12-05 有两个（CONTRACTS §156 之前生图分两对，共三个）：
  - `openai.images → openai.responses`（good，CONTRACTS §121）：生图请求转成带 `image_generation` 工具的 Responses 请求，改图看客户端端点（`Options.ClientEndpoint`）。生图到 Gemini 走 IR（§9.12），这一对仍用过渡转换器；
  - `openai.responses_ws → openai.responses`（good，`wsPassthrough`，§3.5）：WebSocket 一轮经 HTTP Responses 的传输直通。它实现 `Lossless()`，在同一优先级内排在任何同等级的转换之前（`Registry.Conversion` 的 `Rank = 0`），不是待迁移的过渡实现。
  - `openai.chat → openai.responses` 的手写 `chatResponses` 已在 #26 P3b 删除，这一对由两侧组装。
  - 过渡转换器替换完成后删掉对应的 `Unit` 即可。
- `Resolve(from, to)` 返回网关驱动的 `Converter`：过渡转换器，或把两侧合成一个的 `pairConverter`（`pair.go`，过渡用，网关改为直接驱动两侧后删除）。
- 两跳组合（`compose.go`、`HopReporter`、`Loss.Hop`、`terminal`）已删除：`gemini.* → anthropic.messages` 原来经 `openai.responses` 两跳（discouraged），现在直连（fair），Responses 没有的成员（`stopSequences`、`topK`）不再丢，回复的 `responseId` 不再带中间协议加的 `resp_` 前缀，损失路径都是客户端请求里的路径。
- chat builder 的输出上限字段按客户端平台选：OpenAI 客户端写 `max_completion_tokens`，其他写 `max_tokens`。

### 4.1 包布局：SDK 的转换库与核心留下的部分（2026-12-03，#25 T3）

| 包 | 内容 | 稳定性 |
|---|---|---|
| `next/sdk/irconv` | 给插件的 API，参数是线格式类型（`irv1`）：四个接口 `Inbound`、`Outbound`、`Reader`、`Writer` 及 `Context`、`WriteOpen`、`BuildOptions`、`Built`、`ReadOpen`、`WriteHead`；`BuiltinInbound(p)`、`BuiltinOutbound(p)`（内置协议的两侧，内部经 `irwire` 换成进程内形式）；`Protocols()`；错误 `*Reject`（请求不合法）、`*UpstreamError`；`LibraryVersion` | 稳定面，只做加法 |
| `next/sdk/irconv/canon` | 内部 IR 与五个内置协议的两侧（上文各文件）、`SignatureCodec` 接口、`Builtins()` | 不稳定，随核心改；插件不要导入 |
| `next/sdk/irconv/irwire` | 内部形式 ↔ 线格式（§3.3） | 稳定面 |
| `server/internal/gateway/convert` | 注册表（`registry.go`、`unit.go`）、过渡用的 `pairConverter`（`pair.go`）、gts1（`gts1/`、`gts1_codec.go`、`gts1_strip.go`）、过渡转换器（`openai_images_responses.go`，及它用的 `legacy.go`） | 核心内部 |

- **依赖白名单**：`sdk/irconv/...` 只依赖标准库、gjson、sjson、protobuf 和本模块的 `sdk/gen/*`，不依赖 `sdk/pluginsdk`、`sdk/awseventstream`。`irconv/deps_test.go` 的 `TestDependencies` 用 `go list -deps` 断言，随 SDK 模块的检查在 CI 里跑；要加依赖先改这张名单。
- **两套接口**：`canon.Inbound` 等在内部形式上（`*canon.Request`、`[]canon.Delta`），核心直接用，不过 proto；`irconv.Inbound` 等在线格式上，是插件转换器实现的接口，名字和方法一一对应。`irconv` 里函数名因此不能再叫 `Inbound`，内置协议的两侧用 `BuiltinInbound`、`BuiltinOutbound` 取。`irconv/builtin_test.go` 对每个录制样例比较两条路径：请求体按 JSON 值相同，回复字节相同。
- **`Writer.Write` 收一批事件**（两套都是）：Gemini writer 为 reader 一次给出的一批事件只写一个块。逐个事件写得到相同内容、不同的分块。
- **签名编码不在 SDK 里**：协议两侧只通过 `canon.SignatureCodec` 接触它（`ParseInput.Signature`、`WriteOpen.Signature`），核心注入 gts1（`convert.Signatures`）；不注入时客户端带回的值原样对待，放不进客户端协议的签名记 reasoning 损失。经 `irconv` 的线格式接口调用内置协议时不注入（插件侧的令牌由核心算好随事件交给插件，§4.3）。三态见 §9.10。
- **测试的归属**：需要协议单元内部的测试（parser、builder、reader、writer、normalize、IR 快照）在 `canon`，用包内的测试驱动 `driver_test.go`（两侧拼成一对）和一个假的签名编码；黄金样例、一致性测试、gts1 往返和注册表测试留在核心，经注册表和真实的 gts1 跑同一套协议单元。录制样例在 `sdk/irconv/canon/testdata/recorded`，核心的黄金样例按相对路径引用。

### 4.2 所有权与选择（2026-12-04，#25 T10、T10b）

同一个协议的一侧可以有多个提供者（核心内置的、各插件带来的）。谁生效只由协议的所有者和管理员的选择决定，与安装顺序、节点加载顺序无关（`convert/choice.go`）：

- 所有者：内置平台的协议归核心（`core`），插件平台的协议归声明该平台的插件。协议按平台前缀（`<平台>.<名>`）归属。所有者从数据库判定（各插件使用中版本清单里的 `platforms[].id`），不取本节点的 generation；已安装的插件无论什么状态都是它平台的所有者。
- 出站侧只用所有者的，不可替换。
- 入站侧默认用所有者的。管理员可以把它交给另一个插件的转换器，选择存在 `protocol_converter_choices`（迁移 0129，主键 `(protocol, side)`，`side` 只能是 `inbound`）。没有记录就是所有者生效。
- 有选择时，被选插件在数据库里的状态是 `enabled`、并且本节点已加载它的转换器，选择才生效。否则由所有者生效（T10b，可用性优先：管理员一选择，不能让全集群的这个协议都转换不了），`SideStatus.Fallback` 说明原因：
  - `chosen_not_enabled`：数据库里状态不是 `enabled`（已安装未启用、启用中、升级中、启用失败）。全集群一致，本节点即使还在运行这个插件也用所有者的。
  - `chosen_not_loaded`：数据库里是 `enabled`，但本节点没有加载它的转换器或进程已退出。只影响本节点，是暂时的；持续 2 分钟后发 `converter_unhealthy` 通知（见下）。
  - `chosen_duplicate_side`：被选插件在本节点把这一侧给了两次，两份都不算。
  - `chosen_rejected`：被选插件在本节点运行着，但它的转换器不能调用（IR 主版本不同，§150.1）。
  - 后三种都是单节点的事，都发同一类通知，正文写明是哪一种。
  - 顶上的只会是所有者，其他插件的转换器不会。所有者也没有提供时这一侧没有人生效。
- 没有选择、所有者又没有提供：这一侧没有人生效，其他插件带来的转换器不自动接管，状态是 `inactive` / `owner_gone`，由管理员手动启用。
- `Select(Selection{Units, Owner, Choices})` 返回生效的 `Unit` 和每一侧的 `SideStatus`（所有者、被选者、生效者、全部候选及其 `state` / `reason`）；`Bind` 在它之上建注册表，出错时返回 error 而不是 panic。候选的状态是 `owner`、`replaced`、`inactive`。`Choice.Standby` 表示被选插件在库里不是 `enabled`，由 `plugin/converters` 读库后填写。

码表（T11 接口与前端按此同步）：

| 类别 | 码 | 含义 |
|---|---|---|
| 候选未生效原因（`candidates[].reason`） | `owner_kept` | 协议归别人，所有者的转换器在生效 |
| | `owner_gone` | 所有者没有提供这一侧，也没有人选择它，可手动启用 |
| | `not_chosen` | 管理员选择了另一个提供者 |
| | `chosen_not_enabled` | 管理员选的就是它，但插件在库里不是 `enabled`，启用后生效，此前由所有者提供 |
| | `outbound_not_replaceable` | 出站侧只由所有者提供 |
| | `duplicate` | 同一提供者把同一侧给了两次，两份都不算 |
| | `plugin_disabled` | 插件没有运行（控制面视图，§148.1） |
| | `ir_version_mismatch` | 插件 SDK 的 IR 主版本与核心不同（§150.1） |
| 所有者顶替原因（`SideStatus.Fallback`，不在 `GET /protocols` 里，只进通知正文） | `chosen_not_enabled` | 被选插件在库里不是 `enabled`，全集群一致 |
| | `chosen_not_loaded` | 本节点没有加载它的转换器，或进程已退出 |
| | `chosen_duplicate_side` | 被选插件把这一侧给了两次 |
| | `chosen_rejected` | 被选插件的转换器在本节点不能调用（IR 版本） |
| 自动回退原因（审计与事件的 `reason`） | `plugin_uninstalled` | 被选插件已卸载 |
| | `plugin_disabled` | 被选插件已停用 |
| | `no_longer_declared` | 启用中的版本不再声明这一侧 |
| 协议页告警（`GET /protocols` 的 `warnings[].code`） | `no_inbound_converter` | 协议现在没有生效的入站转换器 |
| | `owner_gone` | 没有生效的入站转换器，所有者没有提供，但有候选可以手动切换过去 |
| | `converter_unhealthy` | 生效的插件转换器在应答节点上持续失败 |
| | `stale_accounts` | 有账号勾选了这个协议，而现在没有转换器能服务它 |
| 安装审查告警（`Review.warnings[].code`） | `converter_duplicate` | 版本声明的这一侧现在由别人提供，装上后不生效，除非选择替换 |
| | `builtin_replace_unconfirmed` | 选择了替换内置协议的转换器但没带确认，按保留处理 |

选择的存取、回退、通知和审计在 `server/internal/plugin/converters`：

- `Choose`：把某协议的入站侧交给某插件，或交还所有者（提供者写所有者即删除记录）。提供者必须存在、没有停用，并且它的清单（`plugin_versions.manifest` 的 `converters`）声明了这个协议的入站侧；替换核心协议要带二次确认，否则 409 `builtin_replace_unconfirmed`。写入后在 `plugin:events` 上广播 `{"type":"converters"}`，各节点重新读取（只读取，不再各自跑一遍 `Reconcile`）。
- `Reconcile`：被选中的插件已卸载（`plugin_uninstalled`）、已停用（`plugin_disabled`），或启用中的版本不再声明这一侧（`no_longer_declared`）时，删除选择记录，入站侧回到所有者。只看数据库里的期望状态，不看本节点正在运行什么，所以任何节点随时可以执行，一条选择只会被回退一次。已安装未启用、正在升级的插件保留选择。触发：`plugin:events` 上除 `converters` 以外的消息（一串消息合并成一轮，收到后等 200ms 再跑），以及全集群任务 `core.converters.reconcile`（每分钟）。
- 节点持有的状态：`Refresh` 从数据库读选择、被选插件的状态和所有者，有变化就重新绑定注册表。`Refresh` 串行执行，后读到的结果不会被先读到的盖掉。启动时先读一次再绑定；`plugin:events` 的每一轮、节点任务 `core.converters.health`（每分钟）都会再读，漏掉总线消息的节点最多晚一分钟。
- `StoreChoices` / `ApplyPending`（#25 T11，CONTRACTS §148.4）：安装、升级时的选择先存在版本记录上（`plugin_versions.converter_choices`，迁移 0131），版本成为启用中插件的 `active_version` 后由 `ApplyPending` 写成选择，只生效一次；触发时机与 `Reconcile` 相同。`Status` 从数据库里各插件声明的转换器和选择算出每一侧的提供者，供控制面接口使用。
- 审计：`converter.choose`（操作人是管理员，`detail.action` 为 `choose` 或 `switch`）与 `converter.revert`（操作人为空即系统，带 `reason`）；`target_type` 是 `protocol_converter`，`target_id` 是 `<协议>/<侧>`，`detail` 是 `{protocol, side, from, to, action, reason}`。
- 通知：三类，`notifications.kind` 分别是 `converter_inactive`（安装后有转换器未生效）、`converter_reverted`（自动回退，一轮回退合成一条）、`converter_unhealthy`（插件转换器近 1 小时失败不少于 20 次且不低于调用数的 5%，同一转换器 24 小时一条；或者被选中且已启用的插件在某个节点上连续 2 分钟没有生效（没加载、重复提供、IR 版本不兼容，正文写明原因码），同一节点、同一协议、同一原因 24 小时一条，原因变了另发一条，去抖键 `converter_unhealthy:absent:<节点>:<协议>:<原因码>`）。收件人是持有 `plugin:manage` 的在用管理员，经每个收件人格式为 email 的渠道发送；没有这样的渠道或没有这样的管理员时只留记录（`status=failed`，`last_error` 说明没有渠道，不进投递队列）；入队失败（例如限速）时同样留一条记录，`last_error` 是失败原因。`GET /notifications` 的记录带 `kind`。

### 4.3 插件转换器（2026-12-04，#25 T8）

插件用 `ConverterService` 提供的转换器由 `convert.Remote` 包成 `Inbound` / `Outbound`，和内置协议一样登记进注册表；映射经 `irwire`，核心内置的两侧不走线格式。细节见 CONTRACTS §150，要点：

- 本节点生效的注册表由 `plugin/converters` 的 `Service.Registry()` 给出，插件 generation 或管理员选择变化时重新绑定；网关和账号模块取同一张。
- 核心对插件交回的事件校验 IR 不变式，覆盖签名的签发方，把出现过工具调用的 STOP 改为 TOOL；gts1 令牌只由核心编码和解码，插件只负责放置（令牌随带来签名的事件到：IR v1 `client_token`；开流时已知的也在 `WriteOpen.client_tokens`）。
- 转换器自身失败（`ConverterError`）回 502，不换号、不冷却账号，并计入该转换器的健康统计。
- 等级取清单 `converters[].grade`（默认 fair），跨平台最好是 fair（§5.2 不变）。

## 5. 路由与调度

### 5.1 选目标端点（`planRoutes` / `addConvertedRoute`）

对每个启用的账号类型 b（客户端端点协议 X）。每个类型最多一条路由；类型是否参与转换没有插件或分组层面的开关，退出机制在账号层（见下）。

1. 原生（2026-12-05 起按端点，CONTRACTS §156.3）：b 声明了客户端端点，或声明了它的 `formOf` 配对端点（形式转换，§9.15）→ grade native（形式转换记 good）。`core.ServesEndpoint` 判断；按协议的 `core.DeclaresProtocol` 只用于管理员配置与列表。同协议的其他端点不算：只声明生图端点的类型对改图端点不是原生。
2. 否则收集候选端点 e：b 各平台子集内的 proxy 端点（WebSocket、任务提交等非 proxy 端点不是目标；计数端点 2026-12-05 #26 B3 起可以是目标，能否配对由注册表按任务判断，§4）。e 与客户端端点是否同平台不影响（2026-12-04，#25：清单 `adapted` 退役，同平台与跨平台是同一条规则，CONTRACTS §83.3）。判断在 `core.BestConvertTarget` 一处，账号模块的可服务端点与协议用同一个函数。
3. 对每个 e：`conv, ok := Resolve(X, e.Protocol)`；转换器要求选项（`convert.OptionRequirer`，目前只有生图转换要 `model`）而 b 没有在 `conversionOptions[X]` 里写齐时，e 不算候选（CONTRACTS §121.3）。要求流式相容：
   - 客户端流式：`e.Response.Stream == "sse"`；
   - 客户端非流式：`e.Request.Stream != true` 且 `e.Response.NonStream == "json"`，或 b 对 `e.Protocol` 声明了 streamOnly（§83.1 照旧）。
   不相容的端点，其 `formOf` 配对端点相容时也可选（协议转换后再改形式，§9.15）。目标协议定下后，`core.UpstreamEndpoint` 在 b 声明的该协议端点里选上游端点：流式形式直接相符 4 分、经配对端点改形式 2 分，与客户端同平台且 API 版本（路径第一段）相同再加 1 分，取最高、同分取平台列在前面的。所以 chat 流式请求到 Gemini 走 `stream_generate_content`，非流式走 `generate_content`，都在 v1beta；Gemini 客户端保持自己的 v1 或 v1beta；Gemini 流式客户端到 chat 上游带 `stream: true`。选定的端点写进 `RequestMeta.upstream_endpoint` 与 `convert.Options.UpstreamEndpoint`。
4. 在候选里取 (grade, 声明顺序) 最小者；声明顺序 = b 的 `platforms` 顺序，其次平台的 `endpoints` 顺序。完全确定，等级相同时就是“first match”。
5. `typeRoute` 记 `grade Grade`、`hops []string`（恒为 `[X, e.Protocol]`）、`cross`（有转换器时按 `core.CrossProtocol`：类型没声明 X，或 X 是它不能原生服务的 WebSocket 端点；类型声明了 X、只是这个端点经转换服务时不算，CONTRACTS §156.3）；`rt.upstream` 是上游协议（使用记录 `upstream_protocol`、用量规则、`meta.protocol` 都按它）。转换路由另取：转换器的 `ModelLocator.ModelPath()`（有就代替上游端点的 `modelPath`，CONTRACTS §121.4）、`ResponseModelLocator.ResponseModelPaths()`（有就把用量规则读 `model` 的路径换成它，读到的模型覆盖账号映射记为 `upstream_model`）、b 的 `conversionOptions[X].model`（`adaptModel`，交给 `Options.AdaptModel`，CONTRACTS §121.3）、两侧转换器的提供者（`inbound`、`outbound`，记入使用记录，CONTRACTS §153.2）。
6. 异步任务提交端点只要原生。WebSocket 客户端端点（`openai.responses_ws`）：插件有 `platform.websocket.v1` 能力、声明了它的类型是原生路由；其他类型按上面的步骤找 HTTP 目标，由桥逐轮服务（§3.5，#26 B1 起）。WebSocket 端点不作为转换目标。
7. count_tokens 端点另见 §8：原生 → 转换计数 → 本地估算，路由的 `cross` 按类型是否声明同族生成协议判断（同样是 `core.CrossProtocol`）。

**账号层的退出机制**（CONTRACTS §110）：`cross` 的路由只对账号开放了协议 X 的模型可用，即 X 在账号的 `extra_protocols` 里（对没有条目的模型），或在 `model_protocols` 覆盖该模型的条目里；原生路由可以被账号的 `protocols`、`model_protocols` 关闭。判断在 `ineligibleReason` 里，早于转换和 §5.2 的挑选。D3（“所有账号类型都接受转换、没有退出机制”）由它修订。

### 5.2 挑选账号（`pick`，D2：优先级优先）

- 粘性绑定优先，规则不变；绑定账号被策略拒绝或类型转换不可能时按“类型不可用”处理（保留绑定，同现状）。
- 其余：`rankOverrides` 之后按 **priority 降序**分层（不变）；同一 priority 内先按路由等级升序（native → good → fair → discouraged → local）分组，每组内照旧加权随机（`weightedOrder`）。按此顺序逐个 `usable(ref)`（惰性转换与策略判定，§2.4）并立即获取并发槽；都拿不到时 `queueTarget` 照旧在整个可用池上选排队目标。
- 被限流（exhausted）、权重 0 的账号照旧排除。
- 失败切换（`excluded`）与故障策略（`policyCandidates`）共用这套排序。
- 结果：等级只影响同一优先级内的先后；管理员要让转换账号先于原生账号，就把它们的优先级设得更高。

### 5.3 其他

- 账号类型接口 `GET /account-types`：`endpoints[]` 新增 `grade`（native/good/fair/discouraged/local）和 `via`（经过的协议，恒为客户端协议与上游协议两项）。
- `sdk/manifest/check/corefloor.go`：`SamePlatformConversions` 加 `{"openai.responses", "openai.chat"}`，新常量 `ConvertMatrixFirstCore`（本期核心版本）用于该项的 hostCompat 下限；`convert` 包测试保证两边一致。
- `forward.go` / `resource_response.go` / `streamonly.go` 只换成调用绑定后的转换器（字段名不变，`rt.conv`）。响应完成后把 `Losses(rt.conv)` 的响应侧部分并入使用记录。

## 6. 丢失策略与转换设置：存储、接口、控制台

### 6.1 存储（迁移 `0093_conversion_loss_policy.sql`）

```sql
ALTER TABLE accounts  ADD COLUMN IF NOT EXISTS conversion_loss_policy varchar(10)
  CHECK (conversion_loss_policy IN ('allow','safe','strict'));
ALTER TABLE groups    ADD COLUMN IF NOT EXISTS conversion_loss_policy varchar(10)
  CHECK (conversion_loss_policy IN ('allow','safe','strict'));
ALTER TABLE usage_logs ADD COLUMN IF NOT EXISTS conversion jsonb;   -- NULL = 原生
```

NULL 表示继承：账号 NULL → 分组；分组 NULL → `allow`。三列都是可空、无默认值，PG 只改元数据，不重写表。合并时若 0093 已被占用，取下一个空号。

- `core.AccountRef.ConversionLossPolicy string`（`groupSnapshot` 查询加列，快照随账号变更失效，现有机制）；`core.GroupInfo.ConversionLossPolicy string`（`apikey` 认证时加载，随分组变更失效，现有机制）。
- 备选（不选）：做成 §74.3 环境变量——环境变量只支持数字，且账号层取 attempt 时重新加载的账号，而策略要在挑选时判定。

网关设置行 `gateway`（`GatewaySettings`，`GET/PUT /settings/gateway`）新增两项（参考 new-api 的全局设置，D5、D6）：

| 字段 | 类型与默认 | 含义 |
|---|---|---|
| `claude_max_tokens`（2026-11-14 取代 `claude_default_max_tokens`） | `{"enabled": false, "models": {"default": 8192}}`，`models` 键为模型名 | 可开关的内置参数覆盖（CONTRACTS §84.1）：开启时给每个发往 Anthropic 且没有 `max_tokens` 的请求补上，按客户端模型精确匹配，否则 `default`；转换请求客户端没给输出上限时用它的值，关闭或没有匹配时用转换器兜底 8192 |
| `media_download_max_mb` | 64，范围 1–1024 | 转换到 Gemini 时下载 http(s) 媒体的单个文件上限 |

### 6.2 接口

| 接口 | 字段 |
|---|---|
| `GET/POST/PATCH /accounts`、`/accounts/:id` | `conversion_loss_policy`: `"allow"\|"safe"\|"strict"\|null`；非法值 400 `invalid_argument`，`details.fields[{field:"conversion_loss_policy", code:"invalid"}]`；权限同账号其他字段（含 own 级） |
| `GET/POST/PATCH /groups`、`/groups/:id` | 同上（`group:update`） |
| `GET/PUT /settings/gateway` | `claude_max_tokens`、`media_download_max_mb`；校验错误 `details.fields`，字段名 `claude_max_tokens`（超范围、非法模型名、超过 100 项、总长度超限） |
| `GET /account-types` | `endpoints[].grade`、`endpoints[].via` |
| 使用记录列表与详情 | `conversion`（§7）；`self` 范围不返回（与 `upstream_protocol` 一致） |
| 使用记录筛选 | `conversion=native\|converted\|good\|fair\|discouraged\|local\|lossy`（`lossy` = 有任何损失） |

第 2 期的 commonControls 以后可以把 `conversionLossPolicy` 列入插件可声明默认/锁定的项，本期不做。

### 6.3 控制台

- 账号编辑器“高级”分区（`AccountEditor.vue`，转发设置组）：下拉“协议转换丢失策略”：继承分组（默认）/ 允许 / 安全 / 严格；提示显示当前生效值和来源。
- 分组表单（`GroupsView.vue`）：同样的下拉（默认 = 允许）；详情弹窗显示。
- 系统设置网关卡片（`GatewaySettingsCard.vue`）：Claude 默认 max_tokens（键值表，`default` 行不可删）、媒体下载上限。
- 使用记录：`UsageTable.vue` 上游协议列在转换时加徽标“转换·fair”（悬停显示步骤），有损时加图标；`UsageDetail.vue` 新增“协议转换”块：等级、步骤链、生效策略、按类别列出损失路径、被拒绝的账号类型；`UsageFilters.vue` 加筛选项。
- 账号类型/新建账号的端点列表：`native=false` 的徽标换成等级徽标。
- i18n zh/en；`web/src/api/types.ts` 加字段。

## 7. 使用记录

`core.UsageRecord.Conversion *ConversionTrace`，settler 写 `usage_logs.conversion`：

```json
{"v":1,"grade":"fair","hops":["anthropic.messages","openai.responses"],"policy":"allow",
 "lost":{"tool":["tools[3]"],"reasoning":["messages[4].content[0]"],"other":["top_k"]},
 "response_lost":{"reasoning":["response.output[0].encrypted_content"]},
 "omitted":0,
 "rejected":[{"type":"anthropic/apikey","policy":"safe","category":"tool","path":"tools[1]"}]}
```

- 写入条件：最终路由是转换或本地估算，或有 `rejected`。原生且无事发生时为 NULL。
- 上限：路径合计 40 条、每条 160 字节，超出计入 `omitted`；`rejected` 最多 5 条。路径都是客户端请求（或上游回复）里的路径，没有跳标记。
- 最终路由是转换时另有 `inbound`、`outbound`：两侧转换器的提供者 `{provider, version, third_party}`（CONTRACTS §153.2）。
- `policy` 是最终服务账号的生效策略；本地估算为 `{"v":1,"grade":"local","hops":["anthropic.count_tokens"]}`。
- 用量与计费：照旧由上游端点的用量规则从声明协议的回答（上游的，或插件写的，CONTRACTS §153.1）读取（`routing.go` `usagerules.For` 按最后一跳），转换后给客户端看的 usage 只是换算展示，不参与计费。生图两对也是：Responses 端点的规则本来就把生图工具的用量加进来（CONTRACTS §118.10、§121.5），只有 `model` 的路径换成转换器 `ResponseModelLocator` 给的（回显的生图模型，§121.4）。
- 生图转换的记录：`hops` 为 `["openai.images", "openai.responses"]`（生图与改图相同；迁移 0132 之前改图记 `openai.images_edit`，已改写），`grade` good；应答里 assistant 的文字等非图片输出项记 `response_lost.other`（`response.output[i]`）。
- 形式转换的记录（§9.15）：`kind: "form"`，`hops` 为 `["gemini.generate", "gemini.generate"]`，`grade` good，两侧提供者 `core`；`kind` 只在这时出现。
- `dispatch.go` 原来的 debug 日志 `request conversion dropped fields` 换成带类别的同名日志。

## 8. count_tokens（参考 new-api，D9）

适用：客户端端点 `anthropic.count_tokens`、`gemini.count_tokens`。

1. **路由**（2026-12-05 #26 B3 改写；`gateway/routing.go`）：每个账号类型最多一条路由，按顺序取第一种能建的：
   1. **原生**：类型声明了客户端的计数协议，转发到它的计数端点（不变）。
   2. **转换计数**：类型声明了另一个计数协议，且注册表能把客户端计数协议转过去（`anthropic.count_tokens` ↔ `gemini.count_tokens`，任务都是 count，§4），建一条转换路由（fair），转发到那个计数端点（§9.13）。
   3. **本地估算**：都没有，但类型能服务同族生成协议（`anthropic.count_tokens` → `anthropic.messages`，`gemini.count_tokens` → `gemini.generate`，原生或经转换）时，加一条 `grade = local` 的路由，不发上游。
   - 计数协议不单独开放，跟随同族生成协议（CONTRACTS §110.2）。例外：账号设置按清单 `protocolSwitches` 关闭了类型声明的计数协议时（CONTRACTS §176），这个账号不服务它：原生路由跳过该账号，也不改走转换计数或本地估算；要转换到这个计数协议的另一种计数请求不发上游，直接本地估算。所以转换计数路由的 `cross` 不按“有没有转换器”判断，而是看类型是否声明了同族生成协议（`call.crossesTo` → `core.CrossProtocol`，与 local 路由、账号模块 `typeProtocols` 一致）：例如声明了 `gemini.generate` 和 `anthropic.count_tokens`、没声明 `gemini.count_tokens` 的类型（如 newapi），Gemini 计数请求经转换发到 Anthropic 计数端点，对所有服务 Gemini 的账号都可用；否则会被判成“没开放”回 404，local 路由也不会再建。
   - 以前计数端点之间不转换，这样的类型直接得到 local 路由。
2. **调度**：和普通请求一样挑账号（§5.2：priority 优先，同 priority 内原生 → 转换（fair）→ local），`tokenCounting()` 的现有豁免不变（不占并发、RPM/TPM、额度，不写粘性），转换计数同样豁免。挑中的账号走原生路由 → 照旧转发到它的计数端点（失败处理不变）；走转换路由 → 转换后转发，回答转回客户端的形状（见下条的回退）；走 local 路由 → 不发上游，本地估算并返回。即“选中的账号决定怎么计数”，与 new-api 一致（new-api 由选中渠道的设置决定转发或本地估算）。原生计数账号不可用（冷却、禁用）时自然会选到转换或 local 路由的账号。
   - **转换计数失败时回退到本地估算，不换号、不报错**（`typeRoute.countFallback`、`call.countFallback`）：请求转换不了（`RequestError`）、损失被账号的丢失策略拒绝、或上游计数失败（尝试结果是换号或返回，且客户端还没收到任何字节）时，由同一个账号的本地估算作答。所以“原生 → 转换计数 → 本地估算”对客户端总有结果。日志 `gateway: count_tokens answered by the local estimate` 记原因（`upstream count disabled`、`request conversion refused`、`upstream count failed`）。只有客户端计数协议的同族生成协议有入站侧时才设回退（内置协议都有）。
3. **估算**（`gateway/count_local.go`，CONTRACTS §147.5；行为对照 new-api `service.CountRequestToken`）：
   - 请求由生成协议的入站侧解析成 IR，再对 IR 计数（`convert.Request.Counted()`）。协议有入站侧就有本地估算，插件提供的入站侧也一样；没有入站侧时不规划 local 路由。
   - 文本按顺序收集、以换行拼接后用 `tokenizer.Count(o200k_base)` 计数：system 文本；每条消息的角色（IR 的词：`user`、`assistant`、`tool` 等）和内容，其中工具调用数 name 与参数 JSON，工具结果数它的文本；工具定义的 name、description、schema 的 JSON，web_search 工具数名字（没有名字时数种类）与 user_location 的 JSON。
   - gemini 的请求体可以是 `{contents, systemInstruction, tools}` 或 `{generateContentRequest: {...}}`（camelCase 或 snake_case），后者取内层。
   - 不加消息格式开销（new-api 只对 OpenAI 格式加）。
   - 媒体按固定值（new-api 对非流式请求默认不下载、不测尺寸，按 1024×1024 计）：图片按客户端平台取 anthropic 1373（resize 到 1568 内，28 像素块数 + 4）、gemini 1290（768 切块规则）、openai 765，其他平台按 1373；PDF/文件 4096；音频 256；视频 8192。IR 装不下的媒体（音频、视频、Gemini 文件 URI）在解析时是损失，但仍按类型计数。
4. **响应**：anthropic `{"input_tokens": N}`；gemini `{"totalTokens": N}`。不加任何额外响应头。
5. **使用记录**：本地估算（含转换计数回退的）`account_id` 为挑中的账号、`upstream_protocol = "local"`、`conversion.grade = "local"`、成功、计费 free（端点本来就是 free）；回退前被拒绝的转换仍记在 `conversion.rejected`。转换计数 `upstream_protocol` 是上游的计数协议、`conversion.grade = "fair"`、`hops = [客户端计数协议, 上游计数协议]`，同样计费 free。
6. **回答写法**：本地估算的回答也经客户端计数协议入站侧的 writer 写出（`countReply` → `convert.CountReply(n)`，`Usage{Input: n, CountOnly: true}`），与转换计数的回答走同一条路；协议没有入站侧或写失败时用协议自己的形状。

与 new-api 的差别：new-api 选中非 Anthropic 渠道时回 404、不估算，Gemini `:countTokens` 一律 404；sup2api 按已批准的设计对没有计数端点的类型本地估算，并保留原生 Gemini 计数。new-api 的“Claude 渠道可设为本地估算或转发到指定渠道”（`claude_count_tokens_mode`）本期不做。

## 9. 映射表

约定：→ 表示客户端到上游请求方向；“丢（类别）”= 有损；“不可能”= `RequestError`。Gemini 客户端请求同时接受 camelCase 和 snake_case 成员名（`systemInstruction` / `system_instruction`、`generationConfig` / `generation_config` 等，与 Google proto JSON 一致）。

### 9.1 请求顶层

| 概念 | chat | responses | anthropic | gemini |
|---|---|---|---|---|
| 模型 | `model` | `model` | `model` | 路径 `:model`（`Options.Model`；Gemini 上游请求体不带 model） |
| 系统 | 开头连续 `system`/`developer` 消息 | `instructions`；input 里 `system`/`developer` 消息 | `system`（字符串或文本块） | `systemInstruction.parts[].text` |
| 中途的系统消息 | 原位 | 原位（developer） | 并入 `system` 末尾，丢（other，位置） | 并入 `systemInstruction`，丢（other，位置） |
| 输出上限 | `max_completion_tokens` / `max_tokens`（写出一律 `max_completion_tokens`，推理模型不收 `max_tokens`；#26 t18 D1） | `max_output_tokens`（最小 16） | `max_tokens`（必填；客户端没给时见 9.4 末行与 D5） | `generationConfig.maxOutputTokens` |
| 温度 | `temperature` 0–2 | 同 | 0–1：超出截到 1，丢（other）；开 thinking 时删除，丢（other） | `temperature` |
| top_p / top_k | `top_p` / — | `top_p` / — | `top_p`（开 thinking 时删除，丢 other；与 `temperature` 同时给时只留 temperature，top_p 丢 other，D2）/ `top_k` | `topP` / `topK` |
| 停止序列 | `stop`（≤4） | —（丢 other） | `stop_sequences` | `stopSequences`（≤5，超出丢 other） |
| seed、罚分、logit_bias | 有 | —（丢 other） | —（丢 other） | `seed`、`presencePenalty`、`frequencyPenalty`；logit_bias 丢 other |
| logprobs | `logprobs`/`top_logprobs` | `top_logprobs` | 丢 other | 丢 other（writer 不输出） |
| n | `n` > 1 不可能 | — | — | `candidateCount` > 1 不可能 |
| 结构化输出 | `response_format` | `text.format` | `output_config.format`（只有 json_schema；`json_object` 丢 other；`strict:false`/`description` 丢 other；所有对象补 `additionalProperties: false`，原来允许额外属性的丢 other，D4） | `responseMimeType: application/json` + `responseJsonSchema`；客户端 `responseSchema`（OpenAPI 子集）转 JSON Schema（类型名小写） |
| 冗长度 | `verbosity` | `text.verbosity` | 丢 other | 丢 other |
| 推理 | 见 9.4 | | | |
| 流式 | `stream` + `stream_options.include_usage` | `stream` | `stream` | 端点决定（§5.1） |
| 用户标识 | `user` / `safety_identifier` | 同 | `metadata.user_id` | 丢 other |
| 并行工具 | `parallel_tool_calls` | 同 | `tool_choice.disable_parallel_tool_use` | false 丢 other |
| 服务层级 | `service_tier` | 同 | `service_tier`（`auto`↔`auto`，`default`↔`standard_only`，其他丢 other） | 丢 other |
| 缓存（D7） | `prompt_cache_key`、`prompt_cache_retention`、部件 `prompt_cache_breakpoint` | 同 | 块上 `cache_control` | `cachedContent` 不可能 |
| 存储与状态 | `store` | `store`；`previous_response_id`、`conversation`、`background:true`、`prompt` 不可能；`truncation` 丢 other | — | — |
| 安全 | — | — | — | `safetySettings` 丢 other；转到 Gemini 不加任何 safetySettings |
| 其他未知成员 | 丢 other | 丢 other | 丢 other（`container`、`context_management` 等） | 丢 other；`responseModalities` 含 IMAGE/AUDIO 不可能 |

结构化输出的其他规则（#26 t18）：根不是对象的 schema 到 OpenAI、Anthropic 丢 other，不写格式（D16）；Gemini 的 `text/x.enum` 是裸文本，读入时丢 other；非 OpenAI 客户端的 strict schema（Anthropic 的总是 strict）不满足 OpenAI strict 模式（每个对象 `additionalProperties: false`、`required` 列全所有属性）时写 `strict: false`，丢 other（D3）；`json_object` 到 chat、responses 上游而整个对话没有 "json" 字样时，补一条固定的 system（chat）/ developer（responses）消息 `Respond in JSON.`，不记损失（D5）。

缓存参数（D7，参考 new-api）：`prompt_cache_key` 在 chat ↔ responses 间原样，`prompt_cache_retention` 在 responses → chat 原样；anthropic → chat 时消息文本块的 `cache_control` 原样写到对应 chat 文本部件的 `cache_control` 上（OpenRouter 一类 chat 上游认它，其他上游忽略），`system` 块上的 `cache_control` 丢 other；其余方向（chat/responses → anthropic、anthropic → responses、到/从 gemini）缓存参数与标记丢 other，`prompt_cache_breakpoint` 与 `cache_control` 不互转，也不自动插入断点。客户端没带 `prompt_cache_key` 时，网关把粘性规则取到的会话值放进 IR 的缓存 key，Responses、Chat 写成 `prompt_cache_key`（超过 64 个字符写 SHA-256），其他协议不写也不记损失（CONTRACTS §169）。Anthropic 入站去掉 Claude Code 的 `x-anthropic-billing-header: ` 系统块。

到 chat 上游的流式请求总是写 `stream_options.include_usage: true`（计费需要），chat reader 按客户端是否要求决定是否转出用量。到 responses 上游总是 `store: false`。

### 9.2 内容部件

| 内容 | chat | responses | anthropic | gemini |
|---|---|---|---|---|
| 文本 | `{type:text}` / 字符串 | `input_text` / `output_text` | `{type:text}`（空文本删除，不算损失） | `{text}`；user 文本里的 markdown 内联 data URL 图片 `![…](data:…)` 拆成文本 + `inlineData` 部件（new-api 同样只对 Gemini 这样做） |
| 图片 base64 | `image_url.url` = data URL（OpenAI 只收 png/jpeg/webp/gif，其他丢 image，D15） | `input_image.image_url` = data URL（同左） | `image.source{type:base64, media_type, data}` | `inlineData{mimeType, data}` |
| 图片 URL | `image_url.url` = http(s) | 同 | `source{type:url}` | 核心下载后 `inlineData`；`gs://` 与 Files API URI 写 `fileData`（D6，见下） |
| 图片 file_id | — | `input_image.file_id` | 丢 image | 丢 image |
| detail | `detail` | `detail` | 丢 image（非 auto 时） | 丢 image（非 auto 时） |
| PDF | `file{file_data, filename}` | `input_file{file_data, filename}`；`file_url` | `document.source{base64, application/pdf}`；文本源 → 文本；url 源按 PDF 下载（D6） | `inlineData application/pdf`；`file_url` 下载后内联（D6）；`file_id` 丢 other |
| 音频输入 | `input_audio{data, format}`（IR 里是音频 data URL 的文件部件；写出只收 wav、mp3，其他丢 other） | —（丢 other，在检查空对话之前去掉） | —（丢 other，同左） | `inlineData audio/*`（读写都转，D17） |
| 助手消息里的图片、文件 | 丢 image / other | 丢 image / other（D9） | 丢 image / other（D9） | model 部件 `inlineData` |
| 助手拒绝 | `refusal` | `refusal` 部件 | 文本 | 文本 |
| 引用 | `annotations[url_citation]` | `output_text.annotations` | `text.citations`（web_search_result_location 等，转 url_citation；其他丢 other） | `groundingMetadata` → url_citation（无法定位偏移时只给 url，丢 other） |
| 工具结果里的图片 | 不支持：图片移到紧随其后的 user 消息，加说明文字，丢 other（位置） | `function_call_output.output` 数组里的 `input_image` | `tool_result.content` 里的 image 块 | `functionResponse.parts[].inlineData`（Gemini 3+，按上游模型判断；更早模型丢 image）；URL 同样下载 |

**到 Gemini 的媒体**（D6，参考 new-api `service/file_service.go` `loadFromURL`）：http(s) URL 由核心下载后写 `inlineData`。`gateway/convert_media.go` 实现 `MediaFetcher`：只允许 http(s)，经 `internal/netguard` 的 SSRF 检查下载：不走账号代理，核心进程环境配了 `HTTP_PROXY` / `HTTPS_PROXY`（`NO_PROXY` 除外）时经该代理，否则直连（规则见 CONTRACTS §88.5）；`SUB2API_GATEWAY_ALLOW_PRIVATE_UPSTREAM` 同样放行私有地址，单个文件不超过 `media_download_max_mb`（默认 64），单个文件 60 秒超时且受请求 ctx 约束；同一请求内按 URL 缓存（多个类型、多次重试只下载一次）。只有 `gs://` 与 Gemini Files API URI（解析 URL 后 host 恰为 `generativelanguage.googleapis.com` 且路径含 `/files/`，不按字符串前缀判断）写 `fileData{fileUri, mimeType}`，由 Gemini 自己取。MIME：下载报告的类型为空或是通用类型（`application/octet-stream`、`binary/octet-stream`、`application/binary`、`application/unknown`）时，才依次取声明的类型（Anthropic URL document 声明为 `application/pdf`）、扩展名（固定表 `convert.MediaTypeByExtension`，不用系统 MIME 库）；明确的其他类型照用。下载失败、超限、MIME 不在 Gemini 支持的列表（图片 png/jpeg/webp/heic/heif、`application/pdf`、`text/plain`、audio/*、video/*；例如 `.png` 地址返回 `text/html` 或 `image/gif`）、`gs://` 推不出类型时，只丢该块，记 image 损失（文件记 other），请求照常转换；一个 user 回合的部件全被丢掉时补固定文本 `[unsupported media omitted]`。无效的 data URL 仍是 `RequestError`。到 Anthropic 的 URL 图片保持 `source{type:url}`（Anthropic 原生支持，不下载）。

### 9.3 工具

| 概念 | chat | responses | anthropic | gemini |
|---|---|---|---|---|
| 函数定义 | `tools[{type:function, function:{name, description, parameters, strict}}]` | `{type:function, name, description, parameters, strict}` | `{name, description, input_schema}`（无 parameters 时 `{type:object}`；`strict` 丢 other） | `functionDeclarations[{name, description, parametersJsonSchema}]`（直接放完整 JSON Schema；客户端 `parameters` 为 OpenAPI 子集时转 JSON Schema） |
| custom（自由文本） | `{type:custom}` | `{type:custom}` | 函数 `{input_schema:{type:object, properties:{input:{type:string}}, required:[input]}}`，调用的 `input.input` 还原为 custom 输入；grammar 丢 other | 同 anthropic 的包装 |
| 网页搜索 | `web_search_options`（只在上游模型名含 `search` 时写，否则丢 tool，D12） | `{type:web_search}` | `web_search_20250305`（`user_location` 映射，`search_context_size` 丢 other） | `{googleSearch:{}}`（参数丢 other） |
| 其他托管工具 | — | file_search、code_interpreter、computer、mcp、image_generation、shell 等：丢 tool | bash、text_editor、code_execution、computer、web_fetch、memory、`mcp_servers`：丢 tool | codeExecution、urlContext、fileSearch：丢 tool |
| `tool_choice` auto/none/required | `auto`/`none`/`required`（没有工具时不写：auto/none 不记损失，其他丢 tool，D13） | 同 | `{type:auto}`/`{type:none}`/`{type:any}` | `functionCallingConfig.mode` AUTO/NONE/ANY |
| 指定工具 | `{type:function, function:{name}}` | `{type:function, name}` | `{type:tool, name}` | ANY + `allowedFunctionNames:[name]` |
| allowed_tools | `{type:allowed_tools, allowed_tools:{mode, tools}}` | `{type:allowed_tools, mode, tools}` | 丢 tool（限制被放宽） | VALIDATED（auto）/ANY（required）+ `allowedFunctionNames`（Gemini 只在这两种模式下收名字，D6）；Gemini 客户端 ANY 且多个名字 → chat/responses 的 allowed_tools(required)；VALIDATED 带名字 → allowed_tools(auto)，不带名字 → auto，丢 other |
| 调用 | assistant `tool_calls[{id, type:function, function:{name, arguments(字符串)}}]` | `function_call{call_id, name, arguments}` / `custom_tool_call{call_id, name, input}` | `tool_use{id, name, input(对象)}`；arguments 不是合法 JSON 对象 → `{}`，丢 tool | model 部件 `functionCall{id?, name, args}`；没有 id 时合成 `call_<sha1(轮次,序号)[:16]>` |
| 结果 | `tool{tool_call_id, content}` | `function_call_output{call_id, output}` | user 消息里的 `tool_result{tool_use_id, content, is_error}`，紧跟对应调用；`is_error` 到 chat/responses 丢 other | user 部件 `functionResponse{id?, name, response}`：name 按 id 回查调用；输出是 JSON 对象时原样，否则 `{"output": 文本}`；`is_error` → `{"error": 文本}` |
| 旧式 functions | `functions` / `function_call` | — | 同 tools | 同 tools |

工具名（#26 t18 D8）：各协议收的名字不同：OpenAI `^[A-Za-z0-9_-]{1,64}$`，Anthropic 同样的字符、最长 128，Gemini 首字符是字母或 `_`、其后字母数字和 `_ . : -`、最长 64。不符的名字在 normalize 之后按目标协议改名（`canon/tool_names.go`）：非法字符换 `_`，改过字符或超长的名字截短后加 `_` 与原名 sha256 的前 8 位十六进制；定义、历史调用、`tool_choice` 一致，只取决于原名，字节稳定；应答里调用的名字换回客户端的（`Built` 带映射给 Reader），不记损失。

工具 id：anthropic 要求 `^[A-Za-z0-9_-]+$`，不符的 id 确定性改写（非法字符换 `_`，后缀 8 位 sha1），同一请求内调用与结果一致；响应里的 id 原样。chat 的调用 id 最长 40 个字符、responses 最长 64 个，超过的由 normalize 的 `shortCallIDs` 换成短 id（§3.4）；重复的 id 由 `pairTools` 改名。Gemini model 轮次的 `thoughtSignature` 见 §3.2。

### 9.4 推理

| 方向 | 映射 |
|---|---|
| chat `reasoning_effort` ↔ responses `reasoning.effort` | 同值 |
| effort → anthropic | `thinking:{type:enabled, budget_tokens}`：minimal/low 2048、medium 8192、high 24576、xhigh 32768；客户端给了输出上限时截到它的 3/4，给回答留余量（#26 t18 D18），结果 < 1024 则不开 thinking，丢 reasoning；`none` 不开 |
| anthropic → effort | `output_config.effort` 原值（`max` → `xhigh`）；否则 `budget_tokens` ≤ 2048 low、≤ 8192 medium、其余 high；`type:adaptive` → medium；`disabled` → 不写 |
| effort → gemini | 按上游模型（账号映射后）的 `gemini-<主>.<次>` 版本：1.x、2.0 不支持 thinking，不写 `thinkingConfig`（要了推理记 reasoning 损失；effort `none` 是无操作，不记损失；disabled 也不写）；解析不出版本时，`gemini-pro-latest`、`gemini-flash-latest`、`gemini-flash-lite-latest` 按 3.x，Gemma 与自定义名按 2.5。2.5：`thinkingBudget` minimal 0（pro 128）、low 1024、medium 8192、high 24576、xhigh -1（动态）；客户端给了 Anthropic `budget_tokens` 时直接透传，夹到模型范围（Pro 128–32768、flash-lite 512–24576、其余 1–24576）；Anthropic `thinking.type: disabled` → 2.x `thinkingBudget` 0（Pro 128），3.x 按 `none` 取最低档，不设 `includeThoughts`；其他：`thinkingLevel` 同名（Gemini 不支持的档位就近取）；客户端要推理时 `includeThoughts: true` |
| gemini → effort | `thinkingLevel` 原值；`thinkingBudget` 0 → 不写、-1 → medium、≤1024 low、≤8192 medium、其余 high |
| responses `reasoning.summary` | 到 anthropic/gemini：有值即 thinking 可见 / `includeThoughts`；到 chat 丢 other |
| 历史里的推理 | 跨协议一律丢弃，记 reasoning（§3.2） |
| anthropic 工具循环 | 开 thinking 且最后一条带 tool_use 的 assistant 消息没有本家签名 thinking 块 → 本次不开 thinking，丢 reasoning（§3.2） |
| 到 anthropic 的 `max_tokens` 缺省（D5） | 客户端没给输出上限：网关设置 `claude_max_tokens` 开启时取 `models[客户端模型]`，没有该键用 `default`；关闭或都没有时用转换器兜底 8192（Anthropic 必填）；开了 thinking 时再取 `max(该值, budget_tokens + 1)`，且不低于 1280（new-api 规则）。客户端给了就原样，不改。转换器只管转换请求；原生 Anthropic 请求由 `claude_max_tokens` 开启后的内置参数覆盖补（CONTRACTS §84.1） |

### 9.5 结束原因

| IR | chat | responses | anthropic | gemini |
|---|---|---|---|---|
| Stop | `stop` | `completed` | `end_turn`、`stop_sequence`（带 `stop_sequence`） | `STOP` |
| ToolUse | `tool_calls`（旧式 `function_call`） | `completed` 且有调用项 | `tool_use` | `STOP` 且有 functionCall 部件 |
| Length | `length` | `incomplete` / `max_output_tokens` | `max_tokens`、`model_context_window_exceeded` | `MAX_TOKENS` |
| Filter | `content_filter` | `incomplete` / `content_filter` | `refusal` | `SAFETY`、`RECITATION`、`BLOCKLIST`、`PROHIBITED_CONTENT`、`SPII`、`IMAGE_SAFETY`、`LANGUAGE`；`promptFeedback.blockReason`（无候选） |
| Pause | `stop` | `completed` | `pause_turn` | — |
| Stop（其他） | `stop` | `completed` | `end_turn` | `OTHER`、`FINISH_REASON_UNSPECIFIED` |
| 可重试失败（`UpstreamError.Retryable`） | 错误 | 错误 | 错误事件 / 502 | `MALFORMED_FUNCTION_CALL`、`UNEXPECTED_TOOL_CALL`、`TOO_MANY_TOOL_CALLS`、`MISSING_THOUGHT_SIGNATURE`、`MALFORMED_RESPONSE`；`STOP`、`OTHER` 却没有文本、工具调用或图片（只有推理也算空回复） |

写出时：IR Stop 但有调用块 → ToolUse；anthropic writer 的 Filter 写 `refusal`（无内容时补一句说明拦截原因的文字）；`stop_sequence` 在 chat/responses 客户端没有对应字段，不记。

**可重试失败与换号**（所有经 IR 转换的路由，CONTRACTS §147.3；下文以 Gemini 上游为例）：网关把经转换的回答扣到 Reader 给出第一个内容（任意块的开始或回复结束；推理算内容）为止，见 CONTRACTS §138.5。这之前出现的可重试失败、流内错误或空流按上游 HTTP 错误交给插件分类，故障策略换号重试；都失败时 Anthropic 客户端得到 502 `overloaded_error`（HTTP 错误回答，不是 SSE）。非流式回答先整体转换，`*RetryableError` 同样换号。已写出内容后失败：流式发错误事件（内容块之前 `overloaded_error`、之后 `api_error`），不发 `message_stop`，记失败，不换号。

### 9.6 用量

| IR | chat | responses | anthropic | gemini |
|---|---|---|---|---|
| Input（含缓存） | `prompt_tokens` | `input_tokens` | `input_tokens + cache_read_input_tokens + cache_creation_input_tokens` | `promptTokenCount`（+`toolUsePromptTokenCount`） |
| CacheRead | `prompt_tokens_details.cached_tokens` | `input_tokens_details.cached_tokens` | `cache_read_input_tokens` | `cachedContentTokenCount` |
| CacheWrite | — | — | `cache_creation_input_tokens`、`cache_creation.ephemeral_{5m,1h}_input_tokens` | — |
| Output（含推理） | `completion_tokens` | `output_tokens` | `output_tokens` | `candidatesTokenCount + thoughtsTokenCount` |
| Reasoning | `completion_tokens_details.reasoning_tokens` | `output_tokens_details.reasoning_tokens` | — | `thoughtsTokenCount` |

写出：anthropic `input_tokens = Input − CacheRead − CacheWrite`；gemini `candidatesTokenCount = Output − Reasoning`；`total` = Input + Output。

### 9.7 SSE：reader（上游 → IR）

| 上游 | 事件 → Delta |
|---|---|
| chat | 首块 → Start；`delta.content` → Text（首次先 BlockStart text）；`delta.reasoning_content`/`delta.reasoning` → Reasoning；`delta.refusal` → 拒绝块；`delta.tool_calls[i]` 带 id/name → BlockStart tool，`function.arguments` → Args（块不带 `index` 时：新的 id 是新调用，不带 id 的块接着上一个，D19）；`finish_reason` 记下；`choices:[]`+`usage` → Usage；`[DONE]`/流结束 → 关块 + Finish；`{"error":...}` → Error |
| responses | `response.created` → Start；`output_item.added` reasoning/function_call/custom_tool_call → BlockStart；`content_part.added` output_text/refusal → BlockStart；`output_text.delta` → Text；`refusal.delta` → Text（拒绝块）；`reasoning_summary_text.delta`、`reasoning_text.delta` → Reasoning；`output_item.done`（reasoning，带 `encrypted_content`）→ ReasoningState + BlockStop；`function_call_arguments.delta`、`custom_tool_call_input.delta` → Args（done 只补后缀，同 §83.2）；`output_text.annotation.added` → Citation；`response.completed`/`incomplete` → Usage + Finish；`response.failed`/`error` → Error；服务端工具项 → Opaque；其余忽略 |
| anthropic | `message_start` → Start + Usage；`content_block_start` text/thinking/tool_use → BlockStart（redacted_thinking → Reasoning 块 + ReasoningState，无文本；server_tool_use、*_tool_result → Opaque）；`text_delta` → Text；`thinking_delta` → Reasoning；`signature_delta` → ReasoningState；`input_json_delta` → Args；`citations_delta` → Citation；`content_block_stop` → BlockStop；`message_delta` → Usage + Finish；`error` → Error；`ping` 忽略 |
| gemini | 每个 `data:` 是一个完整 GenerateContentResponse：首块 → Start（`responseId`、`modelVersion`）；`parts[]` 中 `thought:true` → Reasoning，`text` → Text，`functionCall` → BlockStart + 整段 Args + BlockStop（一次给全），`inlineData` image → Image 块，`executableCode`/`codeExecutionResult` → Opaque；部件上的 `thoughtSignature` → ReasoningState；`usageMetadata` → Usage（累计，取最后）；`finishReason` → Finish；`promptFeedback.blockReason` → Finish(Filter)；`{"error":...}` → Error |

### 9.8 SSE：writer（IR → 客户端）

| 客户端 | 输出 |
|---|---|
| chat | 首个内容前一块 `delta:{role:"assistant", content:""}`；Text → `delta.content`；Reasoning → `delta.reasoning_content`（D4；非流式为 `message.reasoning_content`）；拒绝 → `delta.refusal`；tool BlockStart → `tool_calls[{index, id, type:function, function:{name, arguments:""}}]`（custom → `type:custom`）；Args → `tool_calls[{index, function:{arguments}}]`；Citation → `delta.annotations`；Finish → `delta:{}` + `finish_reason`；`include_usage` 时再发 `choices:[]` + `usage`（之前每块 `usage:null`）；`data: [DONE]`；Error → 一块 `{"error":{...}}` 后结束，不发 `[DONE]`；Image/Opaque/ReasoningState 丢（image/tool/reasoning） |
| responses | Start → `response.created` + `response.in_progress`；文本块 → `output_item.added`(message) + `content_part.added`(output_text) + `output_text.delta`… + `output_text.done` + `content_part.done` + `output_item.done`；推理块 → `output_item.added`(reasoning) + `reasoning_summary_part.added` + `reasoning_summary_text.delta`… + done 系列（不带 `encrypted_content`；没有文本的推理块，如只有封存内容的 `redacted_thinking`，不写项，等第一段文本才发 `output_item.added`，D21）；工具块 → `output_item.added`(function_call/custom_tool_call, arguments "") + `function_call_arguments.delta`… + `.done` + `output_item.done`；拒绝 → `refusal.delta/done`；Citation → `output_text.annotation.added`；Finish → `response.completed`（Length/Filter 为 `response.incomplete` + `incomplete_details`），带完整 `output` 与 `usage`；Error → `response.failed`；每个事件带递增 `sequence_number`、`output_index`、`item_id`、`content_index`；图片块（Gemini 出图模型的回答）→ `output_item.added`(image_generation_call, in_progress) + `image_generation_call.in_progress` + `.generating` + `.completed` + `output_item.done`（`result` 为 base64，`output_format` 取自 MIME，#26 B4）；Opaque/ReasoningState 丢 |
| anthropic | Start → `message_start`（`id` 为上游 id，没有 `msg_` 前缀则加；usage 只有已知部分，未知为 0；上游开流时还没报用量（chat、Gemini 到流末才给）且网关给了预估值时，`input_tokens` 填请求的本地预估（与 count_tokens 本地估算同一套，`WriteOpen.InputEstimate`，D23），只给客户端看，计费仍按上游最终用量）；文本 → `content_block_start{type:text, text:""}` + `text_delta` + `content_block_stop`；推理 → `{type:thinking, thinking:""}` + `thinking_delta`（不发 `signature_delta`）；工具 → `{type:tool_use, id, name, input:{}}` + `input_json_delta{partial_json}`；custom 工具 Args 包成 `{"input": "..."}`；Citation 丢 other（`web_search_result_location` 要 Anthropic 自己搜索给的 `encrypted_index`，客户端下一轮会原样带回，D22）；Finish → `message_delta{delta:{stop_reason, stop_sequence}, usage:{全部}}` + `message_stop`；Error → `event: error {type:error, error:{type, message}}`；Image/Opaque/ReasoningState 丢 |
| gemini | 每批增量 → 一块 `{candidates:[{content:{role:"model", parts}, index:0}], modelVersion, responseId}`；Text → `{text}`；Reasoning → `{text, thought:true}`；工具调用缓冲到 BlockStop 再发 `{functionCall:{id, name, args(对象)}}`；Finish → 最后一块带 `finishReason` 与 `usageMetadata`；Error → `data: {"error":{code, message, status}}`；JSON 数组流（无 `alt=sse`）由网关现有逻辑处理；Image 原样 `inlineData`；Opaque/ReasoningState 丢 |

非流式：reader.JSON / writer.JSON 用同一套块与映射；chat writer 只出一个 choice。

错误事件与错误体的类型用客户端协议的词（#26 t18 D28），与 HTTP 错误一样以 `canon.ErrorStatus` 为准（无状态码的 `invalid_request_error` 是 400，类型或 code 都不认识时 500）：OpenAI 客户端 `type` 是 OpenAI 的类型（别家的词按状态换算：400 `invalid_request_error`、401 `authentication_error`、402 `insufficient_quota`、403 `permission_error`、404 `not_found_error`、429 `rate_limit_error`、其余 `server_error`），`code` 只放上游的 code 词，不放数字状态；Responses 的 `response.failed` 的 `error.code` 是上游 code 词，否则 429 为 `rate_limit_exceeded`、其余同上；Anthropic 客户端别家的词按状态换算；Gemini 客户端 `code` 是错误类型代表的状态（过载为 503 `UNAVAILABLE`），可重试失败（切断、空回复）仍是 500 `INTERNAL`。

上游 200 却不是回答时按上游错误处理（D26）：chat 空正文或没有 `choices`、Anthropic `{"type":"error"}`、Responses 既没有 `status` 也没有 `output`。

应答形式跟客户端走（网关 `formfit.go`，D27）：客户端要非流式而上游回了 SSE，按上游协议收集成 JSON（同 streamOnly 的收集）；客户端要流式而上游回了 JSON，按上游协议展开成事件流（带用量），再走后续的扣留、转换和用量规则。注册表不认识的协议原样转发。

### 9.9 逐对要点

- **chat → responses（good，2026-12-04 #26 P3b 起经 IR）**：手写转换器（原 CONTRACTS §83.2）删除，这一对由 chat 的入站侧和 responses 的出站侧组装，映射即各节的表；与手写实现的差异见 CONTRACTS §83.2。responses builder 的系统提示：客户端的系统提示（`instructions`、`system`、`systemInstruction`）和对话开头只含文本的 system / developer 消息进 `instructions`（空行拼接，缓存标记丢 other）；对话中间的 system 消息写成 `role: developer` 的 input 消息；`text.format` 是 `json_object` 时一律留在 input（developer 角色），因为上游只在 input 消息里找 "json"（2026-11-19 决定，对所有客户端协议生效）。chat 客户端的 `store: true` 原样带给上游（其余情况仍写 `false`，§9.1）。旧式 functions（没有 `tools`）没写 `parallel_tool_calls` 时写 `false`。`stream_options.include_obfuscation: false` 在 chat ↔ responses 之间原样带（只在流式时写），`moderation`、`prompt_cache_options` 两边同名透传。到 chat、responses 上游时，历史里调用的空 `arguments` 写成 `{}`，不是合法 JSON 的写成 `{}` 并记 tool 损失。
- **responses → chat（good）**：`instructions` → 第一条 system 消息；input 项：message → 同角色消息；连续的 `function_call`/`custom_tool_call` 合入前一条 assistant 消息的 `tool_calls`（没有就新建）；`function_call_output`/`custom_tool_call_output` → tool 消息（数组输出：文本拼接，图片按 9.2 移到 user 消息）；`reasoning` → 丢 reasoning；托管工具调用项 → 丢 tool；`item_reference` 不可能；`include` 丢 other。`text.format` → `response_format`，`reasoning.effort` → `reasoning_effort`。
- **chat / responses → anthropic（fair，重写）**：消息必须 user/assistant 交替：同角色合并；第一条不是 user 时前面补一条 user（normalize `leadingUser`，§3.4，不记损失）；tool 结果合入同一 user 消息且排在其他内容前；调用与结果的配对、空 assistant 消息的删除见 §3.4。refusal → 文本。`max_tokens` 缺省按 9.4 末行。
- **anthropic → chat（fair）**：`system` 文本块拼接为一条 system 消息（`cache_control` 丢 other）；消息文本块的 `cache_control` 原样带到 chat 部件（D7）；thinking/redacted_thinking → 丢 reasoning；`tool_result` → tool 消息；`search_result` 块 → 文本，丢 other；`server_tool_use`/`*_tool_result` 历史 → 丢 tool；`top_k` 丢 other。
- **anthropic → responses（fair）**：`system` → `instructions`；thinking → 丢 reasoning；`tool_result` → `function_call_output`（含图片时输出为 `input_text`/`input_image` 数组）；`stop_sequences`、`top_k`、`cache_control` 丢 other。上游是 codex 时 streamOnly 照旧由 §83.1 处理。
- **chat / responses → gemini（fair）**：assistant → role `model`；连续 tool 结果合并为一条 user 内容的多个 `functionResponse`；所有系统消息进 `systemInstruction`；`response_format.json_object` → `responseMimeType` 无 schema；不加 safetySettings；URL 媒体下载内联（9.2）；model 轮次写 thoughtSignature 旁路值（§3.2）。
- **gemini → chat / responses（fair）**：`contents[].role` `model` → assistant、`user`/`function` → user；`thought:true` 历史部件与 `thoughtSignature` → 丢 reasoning；`fileData` http(s) 图片 → URL 图片，`files/…` URI → 丢 image（非图片丢 other）；`functionResponse` → tool 消息 / `function_call_output`（`tool_call_id` 按 id，没有 id 按同名调用的出现顺序配对）；`toolConfig` 见 9.3。
- **anthropic ↔ gemini**：请求侧 `parseAnthropicRequest` → `buildGeminiRequest` 直连，不经 `openai.responses`。`is_error` → `functionResponse.response.error`，`top_k`、`stop_sequences` 直达 `generationConfig`，`budget_tokens` 透传（9.4）。
- **历史整形**（所有目标协议）：调用与结果配对、补合成结果、孤立结果转文本、首尾补 user 回合，见 §3.4 的 normalize 规则。补的文本固定，字节稳定。
- **images → responses（good，2026-11-19；生图、改图两个端点）**：请求、应答、流式事件与错误的映射表见 CONTRACTS §121.2、§121.7、§121.8。要点：顶层 `model` 是账号类型 `conversionOptions[协议].model` 的驱动模型（`Options.AdaptModel`；类型没写时这个协议不可勾选、不建路由，`convert.OptionRequirer`），客户端模型与其余参数原样进 `tools[0]`（`ModelLocator` 指向 `tools.0.model`），`size`、`quality`、`background` 另写进一句 `instructions`；`n` ≠ 1、`response_format` 不是 `b64_json` 为 `RequestError`；`user`、`safety_identifier`、`style` 丢 other。应答以上游的结果为准：有几张图给几张，没有图时 `data` 为空、流里没有 `completed` 事件，失败的生图项与文字只记应答损失；只有上游自己的 `response.failed`、`error` 事件转成客户端的 `error` 事件。`ResponseModelLocator` 把用量规则读 `model` 的路径换成回显的生图模型（`tools.0.model`），记进 `upstream_model`。

### 9.10 Gemini 签名经 Anthropic 客户端往返（gts1，2026-12-02，讨论串 #21 / #14 t76）

Gemini 3 校验历史里函数调用的 `thoughtSignature`，Claude 客户端却没有地方存它。做法与 new-api 完全一致（`relaykit/relayconvert/gts1`），无状态：签名藏在客户端下一轮会原样带回的值里。格式（`convert/gts1`）：

- `P = base64url_nopad(0x01 + 签名字节)`（0x02、0x03 保留）；`binding = HMAC-SHA256(部署密钥, "gts1:" + 账号 id)` 的十六进制前 8 位。sup2api 的部署密钥是 `SUB2API_MASTER_KEY`（`Gateway.gts1Secret`），各节点共用；换密钥后旧签名不再回放，Gemini 3 拿到旁路值。
- 工具调用 id：`<原 id>__gts1_<binding>_<len(P)>_<P>`；解析时从左到右逐个尝试 `__gts1_` 出现的位置，binding、长度、载荷都对上才算，截断的 id 原样保留。编码后超过 2048 字节不编码（id 不变，记 reasoning 损失）。
- thinking 块签名：`gts1.<binding>.<P>`。

**响应侧**（`anthropicWriter`，只在网关给了 binding 时，即 Anthropic Messages 客户端经 Gemini 账号）：函数调用的签名编进 `tool_use.id`（流式在 `content_block_start` 就有，reader 的 `emitBlock` 让工具块的开始就带签名）；thought 部件的签名写在 thinking 块的 `signature`（流式为块结束前的 `signature_delta`）；text 部件的签名放进紧跟在该文本块后面的空 thinking 块（`{"type":"thinking","thinking":"","signature":"gts1..."}`）。这些签名不再记 reasoning 损失。图片等 Anthropic 写不出的块上的签名照旧丢弃。

**请求侧**（`parseAnthropicRequest` → `buildGeminiRequest`）：空 thinking 块的 gts1 签名紧跟在文本块后面时放回那个文本部件；否则放到下一个部件，下一个已有签名或后面没有部件时放到前一个部件（`gts1Placer`，同 new-api）；这样的空块不记损失。有文字的 thinking 块是推理历史：解析器读成 thinking 部件（文字、签名、封存原文都保留在请求 IR 里），内置的 builder 都写不回去，由 `leaveOut` 在 build 之前按原路径记 reasoning 损失后去掉（§3.2），签名随之丢弃。parse 之后的 `unsign`（`req_canon.go`，所有目标协议都跑）还原工具调用与结果的 id，并把 gts1 值里的签名放回部件，同时记下签发方 `canonPart.signedBy = {gemini, binding}`（IR v1 的 signed_by）；客户端原样带回的本家签名记为 `{客户端平台, ""}`。解不出来的 gts1 值（被截断、别的部署的格式）什么都不还原。到非 Gemini 上游时 id 也是还原后的，不会把带后缀的长 id 发上去。`buildGeminiRequest` 只留下签发方等于 `{gemini, 这次账号的 binding}` 的签名，其余（换了账号、密钥变了、别家签的）丢弃，由旁路值兜底。

**签发方带家族**：事件侧 `Block.SignedBy` / `Delta.SignedBy` 也是 `Signer{Family, Binding}`，由转换器填上游平台和账号 binding。gts1 只装 Gemini 签名，`anthropicWriter` 只在 `Family` 是 gemini 且有 binding 时才编码，别家签的签名不会被当成 Gemini 签名包进去。

**编码在接口后面**（2026-12-03，#25 T3）：协议两侧不认识 gts1 格式，只调 `canon.SignatureCodec`：`WrapThinking`、`WrapToolID`（writer 用）、`UnwrapThinking`、`UnwrapToolID`（parse 之后的 `unsign` 用）。核心的实现是 `convert.Signatures`（`gts1_codec.go`）：只装家族是 gemini 且有 binding 的签名。客户端带回的值有三种状态：

| 状态 | 含义 | 处理 |
|---|---|---|
| `SigNone` | 不是本编码的值：客户端协议原生的签名或 id | 原样；签名的 `SignedBy` 是 `{客户端平台, ""}` |
| `SigOwn` | 本编码、读得出 | 还原 id，签名放回部件，`SignedBy` 是 `{gemini, binding}`；是否回放由 builder 比较 binding 决定（binding 不同时不回放、不记损失，同上） |
| `SigForeign` | 带本编码的标记但读不出（被截断、损坏；工具 id 含 `__gts1_`、签名以 `gts1.` 开头而解码失败） | 不回放，值原样留在 id 里（调用与结果仍然配对），在该部件的路径记 reasoning 损失 |

和设计附录 IR.5 的差别：设计把"binding 不匹配"也算 `SigForeign`，但 binding 要到选定账号时才知道，而解析只做一次、要给每个尝试的账号各构造一次，所以编码器不绑定账号，binding 的比较留在 builder（沿用 t76 的做法）。

**被拒重试**：Gemini 回 400 且错误信息说签名无效（`Corrupted thought signature.`、`Thought signature is not valid`、`...thought_signature` 字段无效；“缺少签名”不算）时，网关在同一账号上不回放任何签名重发一次（`gateway/gts1.go` `retryRejectedSignature`，走 §141.2 的 `recovering`，CONTRACTS §141.6），不分类、不冷却、不换号；第二次的结果就是这次尝试的结果。

**原生路由清洗**（`convert.StripGTS1`，客户端协议 `anthropic.messages` / `anthropic.count_tokens`、上游不是 Gemini，原生或转换都算；请求里没有 `gts1` 时不解析）：`tool_use.id` 与 `tool_result.tool_use_id` 还原；签名以 `gts1.` 开头的 thinking 块删除，删空的消息一并删除；有改动、`thinking.type` 是 `enabled`、请求停在工具结果上而最后一个 assistant 回合不以 thinking 块开头时，本次去掉 `thinking`（Anthropic 手动 thinking 在工具循环里要求回合以 thinking 块开头；Gemini 回合往往只签调用、没有 thinking 块）。已知限制：一点 gts1 值都没留下的 Gemini 回合认不出来，`thinking` 保留，Anthropic 可能拒绝。

**转换缓存**：请求带 gts1 值时，转换结果按“上游模型 + binding（+ 不回放）”缓存；不带时仍按模型缓存，所有账号共用一份，回答侧的 binding 在每次尝试时换上（`convert.BindSignatures`）。

### 9.11 嵌入（2026-12-04，#26 B2；`canon/req_embed.go`、`canon/reply_embed.go`）

三个协议，任务 `TaskEmbed`，只和嵌入协议配对：`openai.embeddings`（两侧）、`gemini.embed`（只有入站侧）、`gemini.batch_embed`（两侧）。两个 Gemini 协议同属一个 API，彼此不配对。三对都是 fair：openai.embeddings→gemini.batch_embed、gemini.embed→openai.embeddings、gemini.batch_embed→openai.embeddings。

- **IR**：每条输入对应一条 user 消息，消息里是这条输入的文本部件。选项放在 `Request.Embed`：`Dimensions`、`EncodingFormat`、`TaskType`、`Titles[i]`。回答里每条输入一个 `BlockEmbedding` 块，按输入顺序排列，向量在 `Block.Vector`（float32）。
- **请求**：
  - OpenAI 的 `input` 可以是字符串或字符串数组；token id 数组是 RequestError。
  - `dimensions` ↔ `outputDimensionality`。
  - `encoding_format` 只交给客户端写出器，取值 float 或 base64。
  - `user` 发往 Gemini 时记 other 损失。
  - 发往 Gemini 一律用 `batchEmbedContents`，每条请求写 `model: models/<上游模型>`。
  - Gemini content 只接受 text 部件，否则是 RequestError。一条 content 有多段 text 时，发往 OpenAI 用 `\n` 连成一条输入。
  - `taskType`、`title` 发往 OpenAI 时记 other 损失。
  - 批量里各条的 `taskType` 以第一条为准，其他值记 other 损失；与路径模型不同的 `model` 也记 other 损失。
  - 批量里各条的 `outputDimensionality` 必须相同（都不写也算相同）。只要有一条不同或缺省，就是 RequestError：OpenAI 一次请求只能有一个 `dimensions`。
- **回答**：只有一个 JSON 体，不支持流式。
  - OpenAI 的 `data[]` 按 `index` 排序；向量是数字数组，或小端 float32 的 base64。
  - 写出的向量按 float32 最短十进制（`FormatFloat(v,'g',-1,32)`），NaN、Inf 写成 0。
  - 向量条数必须等于客户端的输入条数（`gemini.embed` 恰好一条），否则是可重试的上游错误。
  - 上游一条向量也没给，或者向量是 `null` 或格式不对，同样是可重试的上游错误。
- **用量**：OpenAI 读 `usage.prompt_tokens`，Gemini 读 `usageMetadata.promptTokenCount`。
  - 写给 OpenAI 客户端时，`prompt_tokens` 和 `total_tokens` 都填这个数；上游没给时为 0，不做本地估算。
  - 写给 Gemini 客户端时，只在上游给了用量时才写 `usageMetadata`。

### 9.12 生图转 Gemini（2026-12-04，#26 B4；`canon/req_images.go`、`canon/req_gemini_image.go`、`canon/write_images.go`）

`openai.images`（生图、改图两个端点）有内置入站侧（没有出站侧），需要 `image_output` 能力，只和提供它的出站侧配对，即 `gemini.generate`（fair，经 IR；上游端点按流式形式选，§5.1）。到 `openai.responses` 仍由 §9.9 的过渡转换器负责（good）；chat、anthropic 不提供这个能力，不会配对。插件转换器的协议 `domain` 是 `images` 时，入站侧同样默认需要 `image_output`（`convert/remote.go`）。清单还不能声明能力，插件的出站侧不提供 `image_output`，所以插件提供的生图入站侧只能配到核心的 Gemini 出站侧，插件的出站侧不会成为生图目标（§4）。

- **请求**（只收 JSON 请求体，multipart 仍在网关入口 400，CONTRACTS §121）：
  - 一条 user 消息：先是 `prompt` 文本，edits 再接 `images[]` 的图片部件（`image_url` 或 `file_id`），`mask` 是 `ImageRole = mask` 的图片部件。`Request.Output = {Modalities: ["image"], Image: ImageSpec}`。
  - `n` ≠ 1、`response_format` 不是 `b64_json` → RequestError（400，不请求上游）。
  - Gemini builder：`generationConfig.responseModalities: ["IMAGE"]`；`imageConfig` 只写 Google 文档列出的两个字段（ai.google.dev/api/generate-content `ImageConfig`）：`aspectRatio` 取 `1:1、1:4、4:1、1:8、8:1、2:3、3:2、3:4、4:3、4:5、5:4、9:16、16:9、21:9`，`imageSize` 取 `2K`、`4K`（还有 `512`、`1K`，1K 是默认值）。
  - `size` 映射：`auto` 不写；`<宽>x<高>` 约分后在上表里才写 `aspectRatio`，否则记 image 损失、按 Gemini 默认出图；最长边 ≤ 1536 不写 `imageSize`（用默认 1K，OpenAI 自己的尺寸都在这一档，所有 Gemini 出图模型都接受），≤ 2560 写 `2K`，更大写 `4K`。Gemini 每档的实际像素与请求不完全一致，不记损失。
  - 记 image 损失：`quality`（`auto` 除外）、`background`（`auto`、`opaque` 除外）、`output_format`（`png` 除外）、`output_compression`（1–99）、`partial_images` > 0、`mask`（Gemini 编辑不收遮罩）、`file_id` 图片（Gemini 读不到 OpenAI 文件）。
  - 记 other 损失：`user`、`moderation`、`style` 等 IR 没有字段的成员（作为参数交给 builder，没被取走就记损失）。
  - 模型：客户端模型经账号模型映射换成 Gemini 出图模型，进路径参数。
- **回答**：
  - Gemini reader 丢掉 `thought: true` 的 `inlineData` 部件：出图模型思考时的草图，不是答案，也不算“有回答”。
  - 写出器：`{created, data:[{b64_json, revised_prompt?}], output_format?, usage?}`，图片块按顺序进 `data`；`output_format` 取第一张图的 MIME（`image/png` → `png`）；`usage` 是 `{input_tokens, output_tokens, total_tokens}`，上游没给时不写。
  - 文字等其他块记 other 应答损失；推理块记 reasoning 损失（与签名丢失是同一条，不重复记）。没有图时 `data` 为空（同 §9.9）。Gemini 因安全原因拒绝且没有内容时，reader 补的说明文字记在 `response.candidates[0].finishReason`（提示词被拦时是 `response.promptFeedback.blockReason`）。
  - 流式：Gemini 没有中间图，回答结束时每张图一个完成事件，最后一个带 `usage`。事件名按客户端端点：生图端点是 `image_generation.completed`，改图端点 `images_edits` 是 `image_edit.completed`。上游错误写成 `event: error`、`{"type":"error","error":{message, type, code}}`；流被切断同样以错误事件结束（可重试）。上游正常结束却没有图（被安全策略拦下、只回了文字）时也写一个错误事件，不留下 200 的空流：`invalid_request_error`、按 400 计、不可重试，内容过滤时 `code` 为 `moderation_blocked`，`message` 带上游的结束原因。
- **文本客户端经 Gemini 出图模型**：Responses 客户端拿到标准的 `image_generation_call` 输出项（§9.8）；chat、anthropic 客户端仍丢弃图片并记 image 损失。
- **计费**（#26 C1，CONTRACTS §154.6）：用量照旧按上游 Gemini 端点的规则读（§7）。`gemini.json` 顶层 `usage` 新增 `image_input_tokens`、`image_output_tokens`，读 `usageMetadata.promptTokensDetails` / `candidatesTokensDetails` 里 `modality` 为 `IMAGE` 的 `tokenCount` 之和（用量路径的筛选求和写法），所以图片按图片 token 单价计价；原生 Gemini 出图请求、带图片输入的 Gemini 请求也一样（计费口径变化）。

### 9.13 计数（2026-12-04，#26 B3；`canon/req_count.go`、`canon/reply_count.go`）

两个协议，任务 `TaskCount`，只和计数协议配对：`anthropic.count_tokens` ↔ `gemini.count_tokens`（两个方向都是 fair）。计数请求就是同族生成协议的请求，只问它要占多少输入 token，所以两侧用生成协议的 parser 和 builder，normalize 规则和工具名规则也与生成协议相同（§3.4）；回答是一个 JSON 体，读成 `Usage{Input, CountOnly: true}`。

- **请求**：
  - 解析：Anthropic 计数请求按 `anthropic.messages` 解析。Gemini 计数请求体可以是顶层的 `{contents, ...}`，也可以把生成请求包在 `generateContentRequest`（或 `generate_content_request`）里，后者取内层（`canon.GeminiCountedRequest`，本地估算也用它）。
  - 构造前先去掉不影响计数的内容（`countOnly`，不算损失）：输出上限、流式、采样参数、服务选项、输出格式、推理摘要和平台自己的扩展成员。
  - 到 Anthropic：按 `anthropic.messages` 构造，只留计数端点接受的成员 `model`、`messages`、`system`、`tools`、`tool_choice`、`thinking`（`max_tokens`、`stream` 等端点会拒绝）。
  - 到 Gemini：一律写成 `{"generateContentRequest": {..., "model": "models/<上游模型>"}}`。只有这个外壳能带系统指令、工具和生成配置，内层的 `model` 是必填的，取映射后的上游模型（没有时取客户端模型），已带 `models/` 前缀的不重复加。
  - Vertex 的 `:countTokens` 不收这个外壳，只收顶层的 `contents`、`systemInstruction`、`tools`、`generationConfig`。vertex 插件 0.2.1 对 `gemini.count_tokens` 解包（`countTokensBody`）：取内层的这几个成员（camelCase 或 snake_case，原样），其余（`model`、`toolConfig`、`safetySettings`、`cachedContent`、`labels`）丢掉；不带外壳的请求体原样转发。
  - 其余映射（消息、系统提示、工具、图片）与 §9.1–§9.4 相同，有损的照常记损失、由丢失策略判断，被拒时回退本地估算（§8）。
- **回答**：
  - 读：Anthropic 读 `input_tokens`，Gemini 读 `totalTokens`（Gemini 省略零值，没有这个成员按 0）。不是 JSON 对象、成员不是数字是上游错误；带 `error` 对象的按上游错误回答处理。
  - 写：Anthropic `{"input_tokens": N}`，Gemini `{"totalTokens": N}`，负数写 0；不写其他成员（Gemini 的 `cachedContentTokenCount`、`promptTokensDetails` 等不带过去）。
  - 不支持流式：计数协议的 reader、writer 收到流式事件报错。
- **计费**：计数端点 `billing: free`；`Usage.CountOnly` 标明这个 `Input` 是计数结果，不是真实用量。

### 9.14 Responses WebSocket 的一轮（2026-12-04，#26 B1；行为见 §3.5）

| WebSocket 客户端发的 | 发往 HTTP 上游的 | 说明 |
|---|---|---|
| 消息 `{"type": "response.create", ...}` 的顶层 `type` | 去掉 | 传输层成员（`convert.WSFrameMembers`），不记损失 |
| `generate` | 去掉；`false` 时这一轮在本地应答（预热轮） | 同上 |
| `previous_response_id` 等于本连接上一轮的回答 id | 去掉；`input` = 保存的历史 + 本轮 `input` | 历史项去掉 `id`，其余成员原样 |
| `previous_response_id` 是别的 id | 不发上游 | 错误事件 400 `previous_response_not_found` |
| `input` 是字符串 | 发出时原样；历史里记成 `{"type":"message","role":"user","content":[{"type":"input_text","text":...}]}` | |
| 其余成员 | 直通路径原样；经 IR 时同 Responses 客户端（§9） | |
| — | `stream: true` | 每一轮都按流式请求 |

| HTTP 上游回的 | WebSocket 客户端收到的 |
|---|---|
| 流式回答的每个 SSE 事件 | 事件 `data` 一条文本消息（直通路径是上游的原事件；经 IR 是 Responses writer 写出的事件）；`[DONE]` 和空事件不发 |
| 流在终止事件之前结束 | 补一条错误事件 502 `upstream_error` |
| 错误回答（非 2xx 的 JSON） | 一条错误事件，状态、`type`、`code`、`message` 取自上游 |

### 9.15 Gemini 流式与非流式的形式转换（2026-12-05，D29；`core.ServesEndpoint`、`gateway/formfit.go`、CONTRACTS §155、§156.5）

`generateContent` 和 `streamGenerateContent` 是 `gemini.generate` 的两个端点（清单 `formOf` 配对，CONTRACTS §156.2）：请求体相同，回答是同一份回复，一个整块返回、一个分块流式返回，每块形状和整块相同，用量（`usageMetadata`）在最后带用量的那块。只声明其中一个端点的账号类型，经形式转换服务另一个端点的客户端。形式转换在同一协议内，不是协议转换，不经转换注册表（原来的 `convert/form.go` 已删除）。

| 客户端 | 上游（类型只声明） | 请求 | 回答 |
|---|---|---|---|
| `generateContent`（非流式） | `streamGenerateContent`（上游按 `?alt=sse` 回 SSE） | 请求体原样，发到流式端点 | 网关用上游协议的收集器（与 streamOnly 同一个 `replyCollector`，经 IR）收成一份 JSON；`usageMetadata` 换成流里最后一份的原文，按模态分项的图片 token 不丢 |
| `streamGenerateContent`（`?alt=sse` 或默认的 JSON 数组分帧） | `generateContent` | 请求体原样，发到非流式端点 | 整块 JSON 压成一行，作为流里唯一的一个事件（不经 IR，原样）；数组分帧照旧由转发层把事件改成数组元素 |

- 路由：原生路由按端点判断（`core.ServesEndpoint`）：类型没声明客户端端点、声明了它的 `formOf` 配对端点时，路由发到配对端点并记 `form`，等级 good，不算 cross。客户端与上游是同一个协议，账号开了 `gemini.generate` 就两个端点都服务，关了就一起关。
- 协议转换之后也可以再改形式：转换目标里只有另一形式的端点时（`core.UpstreamEndpoint` 的打分，§5.1），回答同样由 `fitAnswerForm` 改成客户端的形式。
- 加了 `streamOnly` 的流式端点：Gemini 流式端点没有 `streamPath`（流式由路径决定），`rt.streamOnly` 不生效，行为与不加相同——非流式客户端经形式转换到流式端点，回答被收集；流式客户端仍是原生。
- 用量与计费：按上游端点的规则（gemini 顶层 `usage` 的 json 与 sse 两份规则相同）读改过形式的回答；记录 `stream` 跟客户端，`protocol`、`upstream_protocol` 都是 `gemini.generate`，`conversion` 带 `kind: "form"`、`hops` 为 `["gemini.generate", "gemini.generate"]`、等级 good、两侧提供者都是 `core`（不是第三方），没有丢失；`answer_source` 不受影响。上游回答形式本身不符声明时，`response_mismatch` 按上游原来的形式判断（`answer.upstreamSSE`）。
- D27 的形式改写也受益：上游端点有 `formOf` 配对（`typeRoute.chunked`）时，收集保留原 `usageMetadata`，展开改为单事件原样输出。
- 测试：`gateway/form_conversion_test.go`（两个方向各跑 SSE、数组分帧与非流式，含图片 token 计费、只配对 `formOf` 端点、按协议判断、streamOnly、协议转换后再改形式），`account/form_protocols_test.go`。

## 10. 测试

### 10.1 黄金样例（`server/internal/gateway/convert/testdata`；录制样例在 `sdk/irconv/canon/testdata/recorded`）

```
<sdk/irconv/canon>/testdata/recorded/<protocol>/<case>.{request.json,response.json,stream.sse}   真实上游录制（原生），脱敏
testdata/golden/<from>~<to>/<case>[_edit][_stream]/
    case.json            {client_endpoint, upstream_endpoint, options:{model, stream}, upstream:"recorded/gemini.generate/tools.stream.sse" 或路径列表（相对本目录或 testdata）,
                          media:{"<url>":"fixtures/x.png"}, claude_default_max_tokens:{"default":8192,"<model>":n}（夹具键沿用旧名，代表 claude_max_tokens 的 models）, note}
    in.request.json      客户端请求
    want.request.json    期望的上游请求；转换应失败时改为 want.request_error.txt（RequestError 原文）
    want.losses.json     {"tool":[...],"reasoning":[...],"image":[...],"other":[...]}（请求侧）
    upstream.response.json / upstream.stream.sse   （不引用录制时；本目录的上游文件总是使用）
    want.response.json / want.stream.sse           客户端看到的输出；响应转换应失败时为 want.response_error.txt / want.stream_error.txt
    want.response_losses.json                      非流式与流式两边的响应侧损失合并
testdata/ir/<upstream protocol>/<case>.{json,sse}.txt   reader 输出的 IR 快照（read_test.go），-update 重写
```

- 目录按协议对（`<from>~<to>`），用例按端点（2026-12-05 起，CONTRACTS §156）：有几个端点的协议每个端点都要采样（`golden_variants_test.go` 的 `sampledEndpoints`：`gemini.generate` 的 `generate_content` 无后缀、`stream_generate_content` 后缀 `_stream`；`openai.images` 的 `images_generations` 无后缀、`images_edits` 后缀 `_edit`），一对的每种组合是一个变体，客户端后缀在前（`<用例>_edit_stream`）；其他协议只采第一个内置端点。`case.json` 的 `client_endpoint`、`upstream_endpoint` 写这个变体的两个端点，驱动按它们填 `Options.ClientEndpoint`、`UpstreamEndpoint`，`TestGoldenEndpoints` 检查每个用例写的与名字的后缀一致、`options.stream` 与客户端端点相符（Gemini 流式端点的用例流式）。`sampledEndpoints` 的端点 id 取自 `canon.FirstEndpoint`（Gemini 每种流式形式的第一个内置端点）和 `platforms.EndpointImagesGenerations`、`platforms.EndpointImagesEdits`。原来 `*~gemini.stream_generate/<用例>`、`gemini.stream_generate~*`、`openai.images_edit~*` 的目录并进新协议的目录，用例名加后缀（合并前后都是 441 个用例）。
- 驱动 `golden_test.go`：遍历目录，跑 `Prepare` / `Response` / `NewStream`（逐事件喂），比对；`-update` 重写 `want.*`（人工审阅后提交）。规范化：32 位以上十六进制 id、`created`/`created_at` 等时间戳。媒体下载用 `case.json` 的 `media` 映射到本地文件的假 `MediaFetcher`，不联网。
- 生图各对的必备样例是另一张表（`goldenImagesRequired`，每个端点变体都要有；到 Gemini 的各变体没有 `partial_image`，§9.12）：`text_basic`、`no_instructions`、`two_images`、`partial_image`、`no_image`、`image_failed`、`image_and_failed`、`no_usage`、`error_midstream`、`error_event`、`lossy`（只要求 other）、`impossible`；`case.json` 的 `options.adapt_model` 给驱动模型。
- 经 IR 的对话转换对（生图各对除外）还必须有 normalize 规则的三个请求样例（§3.4，`goldenNormalized`）：`req_orphan_result`、`req_unanswered_call`、`req_prefill`，输入取自一致性测试的同名场景。
- 每对每个端点变体的必备样例（缺一项测试失败，由 `golden_coverage_test.go` 按清单检查）：`text_basic`、`image_input`（到 gemini 的对含 URL 图片下载）、`tools_call`（两个并行调用、参数分 ≥3 个增量）、`tool_roundtrip`（历史里有调用和结果）、`reasoning`（请求推理 + 响应推理文本 + 响应侧签名丢失记录 + 历史推理丢弃）、`finish_length`、`usage_cache`、`error_midstream`、`lossy`（每个类别至少一条）、`impossible`。到 anthropic 的对另有 `max_tokens_default`（含 thinking 时抬高）与 `thinking_tool_loop`；组合对另有 `compose_equals_chain`。
- 录制工具 `next/server/cmd/convert-record`（Go；放在 server 模块里才能引用 `internal/` 包）：按 `recorded/<protocol>/<case>.request.json` 用测试环境账号（环境变量给 base_url/key）从协议每种流式形式的内置端点请求真实上游，写 `response.json`/`stream.sse`；`-live` 按用例的 `upstream_endpoint` 发请求；脱敏 id、签名换成固定假值。手动运行，不进 CI。`-live <from>~<to>` 模式把转换后的请求发给真实上游，只断言 2xx 与流完整：发布前在测试环境跑一遍（尤其 anthropic 工具循环 + thinking、Gemini 3 functionCall 的旁路签名）。
- strict 等价：`protocol-codec/strict/*_test.go` 里 strict 接受的输入（推理信封相关的除外）全部移植，新 chat/responses → anthropic 在 `strict` 策略下零损失、`want.request.json` 与 strict 输出语义等价（差异逐条写进样例的 `note`）。
- 模糊测试：每个 reader `FuzzRead<P>`（任意事件序列不 panic、不死循环）。

### 10.2 网关测试

- 路由（`gateway/convert_routing_test.go`）：等级选择与确定性（同类型多个可转端点）、流式相容（chat 流式选 `stream_generate_content` 端点）、§83.3 同平台规则不变、任务不转换、所有类型都参与转换。
- 调度（同上）：priority 优先、同 priority 内原生先于转换先于 local、同 (priority, 等级) 内权重不变、粘性不变。
- 策略（`gateway/convert_policy_test.go`）：allow/safe/strict × 有无 tool/other 损失；账号 > 分组 > 默认；被拒绝不占槽、`attempts` 不增、不切换计数；全部被拒绝 400 `unsupported_conversion` 且 attempts 0；`RequestError` 跳过类型后原生账号成功；只考察到的类型才转换。
- 媒体（`gateway/convert_media_test.go`）：下载成功内联、超限、超时、SSRF 拒绝、同请求缓存；到 Gemini 的转换下载失败或 MIME 不支持时丢块补占位文本（D6）。
- 使用记录：`conversion` 字段各情形（原生 NULL、转换、rejected、截断）。
- count_tokens（`gateway/count_local_test.go`）：挑中原生账号转发、挑中 local 账号估算（不占限流额度、记录形状、无额外响应头）、priority 决定、gemini 两种请求体、估算数值（文本、工具、各类媒体常数）。
- count_tokens 转换（#26 B3，`count_local_test.go`、`convert_routing_test.go`、`protocol_binding_test.go`）：原生 / 转换 / local 的先后；newapi 形状的类型（有 `gemini.generate`、无 `gemini.count_tokens`）不回 404；转换被拒或上游失败时回退本地估算；黄金样例 `anthropic.count_tokens~gemini.count_tokens`、`gemini.count_tokens~anthropic.count_tokens`；vertex 解包（`plugins/vertex/internal/vertex/upstream_test.go`）。
- Responses WebSocket 桥（#26 B1，`gateway/websocket_bridge_test.go`）：四种上游逐轮服务、`previous_response_id` 命中与不命中、预热轮（无 `input`、id 入历史）、直通路径托管工具与 `encrypted_content` 不丢、`strict` 策略下跨协议不因帧字段被拒、无 WebSocket 能力的 openai 类型走桥、原生优先、轮内失败、换号、流被截断补错误事件、409 `response_in_progress`、历史超限 413、客户端离开。
- 嵌入与生图（#26 B2、B4）：`gateway/gemini_embed_test.go` 等的两个方向，`gateway/gemini_images_test.go`（Gemini 出图模型的使用记录图片 token）；注册表配对 `convert/sides_test.go`（`TestBuiltinPairsAreAssembled`）。
- 设置：`claude_max_tokens`（2026-11-14 前为 `claude_default_max_tokens`）、`media_download_max_mb` 读写与校验；账号/分组字段读写与校验、`/account-types` 的 grade/via、使用记录筛选；迁移测试。
- `go test -race` 全量（容器内）；web 单测与截图（账号编辑器、分组表单、网关设置、使用记录详情）。

## 11. 分工（4 个可并行子任务）

**第 0 步（T1 负责人，半天，单独提交）**：只放类型与签名，其余子任务以它为基准并行：`convert/convert.go`（Grade、Loss、Options、MediaFetcher、Converter、LossReporter、HopReporter、Registry.Resolve 签名与 PairInfo）、`convert/ir.go`（§3.1 全部类型与 Reader/Writer 接口）、`convert/pair.go`（pairConverter 骨架）。T2 在第 0 步之后独占 `ir.go`、`pair.go`。

| 子任务 | 内容 | 拥有的文件（只有拥有者改；别人需要时提给拥有者） |
|---|---|---|
| **T1 框架、调度、存储、设置、控制台、文档** | 接口与注册表实现、组合、路由等级与流式相容、priority 内按等级排序、惰性转换与策略判定、拒绝错误、使用记录、迁移、账号/分组/账号类型接口、网关设置两项、corefloor、控制台、CONTRACTS §88、ARCHITECTURE 6.6；最后把注册表切到新转换器并删除 `openai_anthropic.go` 的接入 | `server/internal/gateway/convert/{convert,prepared,compose,registry_test,compose_test}.go`；`server/internal/gateway/{routing,dispatch,forward,resource_response,streamonly,settings,sticky_api}.go`、新文件 `gateway/{convert_policy,convert_routing_test,convert_policy_test}.go`、`gateway/accounttypes_test.go`（fakeConv）、`gateway/strict_conversion_admission_test.go`；`server/internal/core/{ports_identity,ports_billing}.go`；`server/internal/account/{directory,handlers,types}.go`；`server/internal/group/group.go`；`server/internal/apikey/apikey.go`；`server/internal/usage/{settler,api,reconcile}.go`；`server/internal/migrations/0093_conversion_loss_policy.sql`；`sdk/manifest/check/corefloor.go`；`web/src/views/accounts/AccountEditor.vue`、`web/src/views/groups/GroupsView.vue`、`web/src/views/settings/GatewaySettingsCard.vue`、`web/src/views/usage/{UsageTable,UsageDetail,UsageFilters,usageFilters,usage}.*`、`web/src/api/types.ts`、`web/src/i18n/locales/{zh,en}/{accounts,groups,settings,usage}.ts`；`next/docs/{CONTRACTS,ARCHITECTURE}.md` |
| **T2 响应侧 IR 与测试框架** | 4 个 reader、4 个 writer（JSON + SSE）、通用对转换器、黄金样例驱动与覆盖检查、fuzz、录制工具 | `convert/{ir,pair,read,write}.go`（第 0 步之后）、`convert/read_{chat,responses,anthropic,gemini}.go`、`convert/write_{chat,responses,anthropic,gemini}.go` 及其 `_test.go`、`convert/{pair_test,read_test,write_test,golden_test,golden_coverage_test,fuzz_test}.go`、`convert/testdata/{recorded,fixtures,ir}/`、`next/server/cmd/convert-record/` |
| **T3 OpenAI/Anthropic 请求侧** | chat/responses → anthropic 重写（含 max_tokens 缺省、thinking 规则）、anthropic → chat、anthropic → responses、responses → chat、chat → responses 的损失类别与 `reasoning_content` 输出；内置注册表清单；对应黄金样例；本期末删除 `convert/openai_anthropic.go` 与 `next/protocol-codec`（含 `go.work`、`server/go.mod` 引用；先把 strict 用例移植成样例） | `convert/req_openai_anthropic.go`、`convert/req_anthropic_chat.go`、`convert/req_anthropic_responses.go`、`convert/req_responses_chat.go`、`convert/openai_chat_responses.go`、`convert/openai_chat_responses_test.go`、`convert/builtins.go`（内置清单，T4 往里加 gemini 项时提给 T3）、`convert/testdata/golden/{openai.chat~anthropic.messages,openai.responses~anthropic.messages,anthropic.messages~openai.chat,anthropic.messages~openai.responses,openai.responses~openai.chat,openai.chat~openai.responses}/`；删除 `convert/openai_anthropic.go`、`next/protocol-codec/`、`next/go.work` 与 `server/go.mod` 中的引用 |
| **T4 Gemini 请求侧、媒体下载、count_tokens** | chat/responses → gemini（两个上游协议）、gemini（两个客户端协议）→ chat/responses、推理档位、schema 互转、thoughtSignature 旁路值、markdown 内联图片拆分；`MediaFetcher` 实现；count_tokens local 路由的估算与响应（T1 留的接缝：`gateway/routing.go` 的包变量 `localCount func(c *call, ctx context.Context, rt *typeRoute) attemptResult`，为 nil 时不规划 local 路由；`gateway/convert_policy.go` 的 `mediaFetcher func(c *call) convert.MediaFetcher`，每个请求调用一次、结果供该请求所有转换共用，为 nil 时 `Options.Fetch` 为 nil；下载上限取 `c.gw.mediaDownloadMaxBytes()`；两个包变量由 T4 的文件在 `init()` 里赋值，或日后改为直接调用）；Gemini 与组合对黄金样例 | `convert/req_chat_gemini.go`、`convert/req_responses_gemini.go`、`convert/req_gemini_chat.go`、`convert/req_gemini_responses.go`、`convert/gemini_{thinking,schema}.go` 及测试、`gateway/convert_media.go`、`gateway/convert_media_test.go`、`gateway/count_local.go`、`gateway/count_local_test.go`、`convert/testdata/golden/` 下所有含 `gemini.` 的目录与 `anthropic.messages~gemini.*`、`gemini.*~anthropic.messages` |

依赖与顺序：第 0 步后四路并行。T3/T4 的请求侧与请求样例不依赖 T2；响应样例在 T2 的 reader/writer 合入后补。T1 的“注册表切换”在 T3 完成 anthropic 重写后做；count_tokens 的端到端在 T1 路由钩子与 T4 估算都合入后测。每个子任务末尾按编码规范自审，合入前 `go test -race` 全量与 web 单测。

## 12. 风险

1. **端点暴露面扩大（已定，D3）**：几乎每个分组都会服务四家协议的全部文本端点（只有 codex 账号的分组开始回答 `/v1/messages` 和 Gemini 端点，Claude 账号开始回答 Gemini 端点），没有退出机制；费用与上游风控（当时的 ccgateway 等订阅类上游，后来都已删除）都要观察。**修订（2026-11-17）**：这条风险由协议绑定收回，跨平台转换默认关闭，分组只回答成员账号开放的协议，转换要在账号上按模型开启（CONTRACTS §110、[DESIGN-2026-11-17-PROTOCOL-BINDING.md](DESIGN-2026-11-17-PROTOCOL-BINDING.md)）。升级到带协议绑定的版本后，存量的转换流量在配置之前返回 404。
2. **同 priority 下的分布变化**：同一优先级内原生账号先被用满，转换账号才接流量；需要转换账号分担时管理员要调优先级或权重（D2）。
3. **推理与签名**：推理状态不跨协议（§3.2），推理模型跨轮次会丢失上下文、质量下降；Anthropic 工具循环靠关 thinking 兜住；对话从转换路由换到原生账号时，客户端带回的无签名 thinking 可能被原生上游 400，只能靠粘性会话避免（与 new-api 相同）。必须用 `-live` 实测 Gemini 3 旁路签名。
4. **严格转为宽松（已定，D1）**：原来 400 的 chat → anthropic 请求会以有损方式成功；需要原行为的账号/分组设成 strict。
5. **max_tokens 缺省 8192**：没给上限的 OpenAI 客户端长输出会被截断（`length`），由管理员在网关设置按模型调大（D5）。
6. **媒体下载**：核心对外发起下载，有带宽、延迟与 SSRF 面；下载在挑选阶段进行，大文件会推迟首个上游请求（D6）。
7. **推理模型参数**：OpenAI 推理模型拒绝 `temperature`/`top_p`；本规格按原样透传，由上游报错（codec 曾按模型名丢弃，不沿用）。若线上常见，可在 responses 上游方向按 `reasoning` 存在时丢弃并记 other。
8. **Gemini schema**：直接用 `parametersJsonSchema`/`responseJsonSchema`，Gemini 1.5/2.0 等旧模型可能不支持（备选：清洗为 OpenAPI 子集 `parameters`，有损 other）。
9. **性能**：转换提前到挑选阶段，按顺序惰性进行；组合对做两次。大请求（多 MB base64 图片）在多次回退时 CPU 增加。
10. **缓存与费用（D7）**：OpenAI 客户端走 Anthropic 上游没有提示缓存，输入成本明显上升。
11. **只有 chat 的 OpenAI 兼容站点**：openai 的 API Key 类型声明全部 openai 端点为原生，responses 请求不会走 responses → chat（设计已知，账号级关协议不在本期）。**修订（2026-11-17）**：账号级关协议已实现。这类账号把“本平台协议”（2026-12-04 起称“声明协议”）设成只开放 `openai.chat`（`protocols: ["openai.chat"]`），responses 请求就不会再调度到它（跳过原因 `protocol_closed`），由组内其他账号服务，都不提供时返回 404；它不会因此改走 responses → chat，要这种转换仍得用子集不含 responses 的账号类型（CONTRACTS §110、[DESIGN-2026-11-17-PROTOCOL-BINDING.md](DESIGN-2026-11-17-PROTOCOL-BINDING.md)）。
12. **第 2 期并行**：`AccountEditor.vue`、`GroupsView.vue`、`GatewaySettingsCard.vue` 可能与第 2 期冲突，合并时手工合并；迁移号与节号按 0093、§88。

## 13. 已定决策（用户 2026-11-09）

| # | 事项 | 决定 | new-api 的做法（只读行为，文件为 /home/erio/rc/new-api 内路径） | sup2api 的实现 |
|---|---|---|---|---|
| D1 | 现有严格转换（chat/responses → anthropic） | 改为宽松，默认 allow；账号/分组可选 safe、strict | — | §1.2、§9.9 重写；strict 用例移植为等价样例 |
| D2 | 调度顺序 | priority 优先，等级只在同一 priority 内排序；粘性不变 | — | §5.2 |
| D3 | 账号类型能否拒绝转换 | 全部自然接受转换，没有任何退出机制（同 new-api）。**2026-11-17 修订，见表后** | 渠道按格式自动转换 | §5.1 |
| D4 | chat 客户端的推理输出 | 输出 `reasoning_content` | 同（`relaykit/relayconvert/internal/claude_messages/to_oai_chat_resp.go` 等） | §9.8 chat writer；现有 chat → responses 一并输出 |
| D5 | 到 Anthropic 的 `max_tokens` 缺省 | 参考 new-api | 全局设置 `claude.default_max_tokens`：模型名 → 值的映射，必须有 `default`，默认 `{"default": 8192}`（`setting/model_setting/claude.go`）；转换时客户端没给就按模型取值（`relaykit/relayconvert/internal/oai_chat/to_claude_messages_req.go` 108–113、`oai_responses/to_claude_messages_req.go` 71）；有推理时至少 1280、手动 thinking 抬到 `budget + 1`（`internal/shared/claude/reasoning.go` 92–115）；原生 Claude 请求也补（`relay/channel/claude/adaptor.go` 50–53） | 网关设置 `claude_max_tokens`（2026-11-14 起：可开关的内置参数覆盖，默认关闭，`default` 不必填，CONTRACTS §84.1）：开启时原生请求也补（同 new-api），转换请求客户端没给时用它的值，关闭时转换器兜底 8192；thinking 时抬高规则同 new-api（§6.1、§9.4） |
| D6 | 到 Gemini 的 http(s) 图片 URL | 参考 new-api | 转 Gemini 时所有媒体都解析为 base64 `inlineData`（`internal/oai_chat/to_gemini_chat_req.go` 330–345、`internal/oai_responses/to_gemini_chat_req.go` 236、365）；URL 由 `service/file_service.go` `loadFromURL` 下载：SSRF 防护客户端（`service/download.go` 52–68），单文件上限 `MAX_FILE_DOWNLOAD_MB` 默认 64（`common/init.go` 193），失败或 MIME 不受 Gemini 支持时整个请求报错；user 文本里的 markdown data URL 图片拆成 `inlineData`（同文件 280–320） | http(s) URL 下载后 `inlineData`；`gs://` 与 Files API URI → `fileData`；data URL → `inlineData`；下载失败或 MIME 不受支持只丢该块并记损失，不让请求失败；markdown 内联图片同样拆分；到 Anthropic 的 URL 保持 url 源（§9.2） |
| D7 | 提示缓存参数与标记 | 参考 new-api | 不做 OpenAI `prompt_cache_*` 与 Anthropic `cache_control` 的互转；`prompt_cache_key` chat ↔ responses 原样（`internal/oai_chat/to_oai_responses_req.go` 405、`internal/oai_responses/to_oai_chat_req.go` 81、112），Claude → chat 把消息文本块的 `cache_control` 原样带到 chat 文本部件（`internal/claude_messages/to_oai_chat_req.go` 184–189；system 块只对 OpenRouter 的 Claude 带，133–144）；chat → Claude 不带缓存标记 | 同 new-api：§9.1“缓存”行与说明；sup2api 没有 OpenRouter 方言，system 块的 `cache_control` 一律丢 other |
| D8 | 推理签名跨协议、换到原生上游 | 参考 new-api | 不做任何信封或清理：OpenAI 推理 → Claude thinking 块不带 signature（`internal/oai_chat/to_claude_messages_resp.go` 342–363、461–466）；Claude signature 不传给 OpenAI 客户端（`internal/claude_messages/to_oai_chat_resp.go` 88–90），`redacted_thinking` 记“continuation_state_lost”诊断（`internal/toolconv/response.go` 214–220）；请求转换不搬运别家推理历史；原生 Claude 渠道不清理请求；对话靠渠道亲和留在同一渠道（`service/channel_affinity.go`）；Gemini 转换的 model 轮次第一个 functionCall（或文本）部件写旁路签名 `context_engineering_is_the_way_to_go`，默认开启（`internal/shared/gemini/request.go` 64–95、`setting/model_setting/gemini.go` 53） | §3.2：推理只传文本；签名与加密推理记响应侧 reasoning 损失；请求侧丢弃别家推理；不生成信封（现有 `sup2api-anthropic-thinking-v1:` 停用）；原生路由不清理，靠粘性；Gemini 旁路签名改用 `skip_thought_signature_validator`（Vertex 文档只写这个值）；另加 Anthropic 工具循环关 thinking 规则防 400 |
| D9 | count_tokens 兜底与响应头 | 参考 new-api；不加任意响应头 | `/v1/messages/count_tokens` 照常选渠道（`router/relay-router.go` 106）；选中非 Anthropic 渠道回 404 不估算，Anthropic 渠道按 `claude_count_tokens_mode` 转发上游 / 转发指定渠道 / 本地估算，不占速率、不记用量、失败不重试（`relay/claude_count_tokens.go` 35–60）；本地估算 `service.CountRequestToken`（`service/token_counter.go` 59–170）：tokenizer 计 system、role、文本、tool_use 名与入参、tool_result 文本、工具定义（`relaykit/dto/claude.go` 288–418），图片按 `tokenkit/image.go` 规则（非流式默认不下载，按 1024×1024），文件 4096、音频 256、视频 8192；响应只有 `{"input_tokens": N}`，无额外头；Gemini `:countTokens` 一律 404（`router/relay-router.go` 222–229） | §8：照常挑账号，选中账号的路由决定转发还是本地估算（原生计数账号不可用时自然落到 local 路由的账号）；估算口径与媒体常数照 new-api；响应只有 `input_tokens` / `totalTokens`，不加响应头；与 new-api 的差别：按已批准的设计对没有计数端点的类型估算而不是 404，保留原生 Gemini 计数，不做按账号的计数模式 |

**D3 的修订（2026-11-17，用户要求“协议转换默认不支持，需要显式开启”）**：跨平台协议转换改为默认关闭、在账号上按模型显式开启；“同 new-api”不再适用（new-api 仍是隐式转换）。同平台转换（chat ↔ Responses）不算协议转换，默认照常，可以在账号上关闭。账号类型、插件、分组层面仍然没有开关。存量账号不回填，升级后依赖转换的请求返回 404，直到在账号上配置。规则见 CONTRACTS §110、[DESIGN-2026-11-17-PROTOCOL-BINDING.md](DESIGN-2026-11-17-PROTOCOL-BINDING.md)；D1、D2、D4–D9 不变。

**再修订（2026-12-04，讨论串 #25）**：不再区分同平台与跨平台。账号类型没有声明的协议一律是转换，默认关闭，在账号上开放：对全部模型用 `extra_protocols`，按模型用 `model_protocols`；同平台转换（chat ↔ Responses）不再默认照常。存量账号由迁移 0130 保持原样（CONTRACTS §83.3、§110）。

与现有代码行为不同、发布说明里要写明的：转换“不可能”（`RequestError`）时不再立即 400，而是跳过该类型试其他类型，都不行才 400 且 attempts 为 0；`/account-types` 多出 Gemini/Anthropic/Responses 端点的转换项与等级；chat → anthropic 等原来被拒的请求改为有损成功；codex 的 chat 路径响应多出 `reasoning_content`；responses 客户端经 Anthropic 上游不再收到 `sup2api-anthropic-thinking-v1:` 推理信封。
