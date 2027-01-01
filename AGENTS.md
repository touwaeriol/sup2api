# AGENTS.md：在 sup2api 仓库工作的 AI 与成员

这是仓库的总规则，开始任何工作前先读完它。子目录可以有自己的 `AGENTS.md`，它只补充本目录特有的规则，本文件在那里同样适用。

本文只写入口、结论和规则。细节以文档为准：`next/docs/CONTRACTS.md`（开发契约，权威）、`next/docs/ARCHITECTURE.md`（整体设计）、`CHANGELOG.md`（发布记录）。文档之间冲突时 CONTRACTS 优先；文档与代码冲突时以代码为准，并把文档改对。

## 沟通

- 始终用中文回复，文档也用中文写。代码、注释、提交说明用英文。
- 用户的错别字和大小写不一致，按上下文和常识理解。
- 不凭记忆回答项目问题，先读文档和代码。报告里要指出上级（用户、主控、设计文档）写错的地方。
- 报告"测试通过"前确认数据库测试真的跑了，没有成片的 SKIP。

## 仓库里有什么，哪部分是现行的

**现行代码全部在 `next/`**（sub2api-next 平台）。它是一个 Go 1.27 多模块工作区（`next/go.work`）加一个 Vue 3 控制台：

| 路径 | 是什么 |
|---|---|
| `next/server` | 核心服务（模块化单体）：控制台 API、网关流水线、计费、插件运行时，二进制 `sub2api` |
| `next/gateway` | 节点外壳 `sub2api-gateway`：公网入口、管理本机核心进程（supervisor）、托管升级；另有发布打包工具 `sub2api-release` |
| `next/runtime-contract` | 外壳与核心的协议，以及核心、网关、SDK 共用的数据库层 `gormpg`（打开连接、组合器、SQL 检查器 `gormpg/sqlcheck`） |
| `next/sdk` | 插件契约与公共库：`proto`/`gen`（gRPC）、`manifest`、`protocol`（go-plugin 握手与 Host API 版本）、`platforms`（内置平台定义）、`irconv`（协议转换 IR 库）、`pluginsdk`（插件开发包）、`pgdb`（插件的 GORM 句柄）、`hierarchy`（表里的树：物化路径，核心的用户上级也用它）、`testpg`（测试用 PostgreSQL） |
| `next/plugins/*` | 官方插件，每个是独立 Go 模块；发布过的版本登记在索引仓库 touwaeriol/sup2api-plugin（CONTRACTS §135）。其中 `codex` 0.9.10、`grok_build` 0.4.2（目录 `grok-build`）与 `antigravity` 0.1.2 是薄适配插件（无 `exec`、`net.direct`），请求分别交给独立服务 `next/hubs/codex`、`next/hubs/grok` 与 `next/hubs/antigravity` |
| `next/hubs/*` | 独立部署的单实例 Hub 服务，每个平台一个独立 Go 模块，各有自己的 PG 与 Valkey 数据。现有 `next/hubs/codex`（`codex-hub`，单客户端反代服务，唯一权威配置源 Remote-SSOT，托管 `sub2api-codex-cli`，CONTRACTS §177.3；开发与审计红线见 `next/plugins/codex/AGENTS.md`）、`next/hubs/grok`（`grok-hub`，默认 `:18910`，Grok Build 订阅账号的授权、续期与转发，内嵌托管 `sub2api-grok-cli`，CONTRACTS §180、`next/docs/PLUGIN-GROK-BUILD.md`）与 `next/hubs/antigravity`（`antigravity-hub`，Google Antigravity 单实例服务，`:18920`，只经官方 `agy` CLI 子进程访问 Google，自身不联网（`archtest.NoEgress`），CONTRACTS §181）。CI 自动发现这里的新模块和它的 `web/` |
| `next/subhub` | 各 Hub 服务端共用的底座（CONTRACTS §179）：Go 包 `hubcore`、`config`、`crypto`、`store`、`valkey`、`authz`、`httpapi`、`bridge`、`clibin`、`webui`、`hubmain`，以及只供测试用的 `archtest`，不含任何平台的名字和协议（`kvstore` 只有 Codex 用，在 `next/hubs/codex/internal/kvstore`）。同目录还有 Rust 传输桥的两个公共库 `rust-bridge`（`subhub-bridge-core`，本地 IPC 服务端）与 `rust-net-policy`（`subhub-net-policy`，出站地址规则），`codex-cli` 与 `grok-cli` 都依赖它们，Hub 管理台共用的 `web-kit`（`@subhub/web-kit`）、薄插件界面共用的 `plugin-ui`（`@subhub/plugin-ui`），后两者按源码引用、不发布 |
| `next/subhub-client` | 薄适配插件共用的 Hub 客户端，只依赖标准库和 `next/sdk`：连接、绑定、事件同步、授权会话、网关签名、按标准 HTTP 错误裁决账号、按模型冷却（CONTRACTS §179） |
| `next/codex-cli` | Codex 官方客户端传输桥与独立 CLI（Rust，`sub2api-codex-cli`，对齐 `codex-rs` rust-v0.180.0：macOS/Windows 身份与自定义 CA 走 `rustls` 0.23.46 + `aws-lc-rs` + `X25519MLKEM768` HTTP/2，Linux 身份走原生静态 OpenSSL HTTP/1.1，支持 zstd；Responses WebSocket 走 `rustls` + `aws-lc-rs` 和官方 fork 的 tungstenite，自实现帧层；由独立服务 `next/hubs/codex` 托管运行，CONTRACTS §143、§157、§162、§172、§177.3） |
| `next/grok-cli` | Grok Build 官方客户端传输桥与独立 CLI（Rust，`sub2api-grok-cli`，对齐 `grok-build` 1.0.45 的纯 `rustls` HTTP2/zstd 传输；由独立服务 `next/hubs/grok` 内嵌托管运行，不再随 `grok_build` 插件包分发，CONTRACTS §144、§180） |
| `next/tools/sub2api-plugin` | 插件 CLI：keygen、build（默认只编本机平台）、pack（一个包只含一个平台：`--platform`；`--shared-only` 先打 `runtimes/` 以外的共享内容，`--shared` 再按平台合包，同一版本各平台包的共享摘要一致；`--all-platforms` 把所有平台打进一个 `<key>-<版本>.s2plugin`，只给内置包和本地市场用；`--require-exec-helpers`）、`compare`（核对同一版本的各平台包）、`platforms`（列出商店平台 linux/amd64、linux/arm64）、sign、verify、index（版本条目带 `artifacts`）、`registry`（含 `add-artifact`：给已发布版本追加平台）、`released-check`、`db diff/check`、`dev`、`manifest`（输出合并 overlay 后的有效清单）、`validate`（不构建就按宿主规则检查清单）、`install`（让核心审查并带批准安装一个包，`--approve`、`--grant`、`--ack-answer-risk`、`--replace-converter`、`--confirm-builtin`、`--verify-code`，CONTRACTS §149） |
| `next/tools/fpcapture` | 指纹抓包与比对工具（只用于测试，不进镜像）：本地终结 TLS（自签 CA）并转发给 mock，记录 ClientHello（JA3/JA4）、HTTP/1.1 请求头的顺序和大小写、请求体编码、WebSocket 帧，`compare` 逐项比对两份结构化特征；`golden/` 是采集官方 Codex CLI 黄金样本的脚本 |
| `next/web` | 控制台（Vue 3 + Vite + TS + Pinia + Tailwind），`packages/` 下是共享给插件的 `@sub2api/ui`、`@sub2api/host`、`@sub2api/vite-preset` |
| `next/deploy` | 镜像构建脚本、网关托管部署（`gateway/`）、单机栈（`single/`）、e2e 栈、计费压测（`loadtest/`：pgbench、k6、toxiproxy，CONTRACTS §165）、单向发布进行中的发布与回退手册（`rollback/`，发布完成、不能再回退后删除） |
| `next/e2e` | 验收测试，需要部署好的栈；CI 只编译不运行 |
| `next/protocol-codec` | 早期为 ccgateway 引入的协议转换库。`next/` 里没有模块 import 它（next CI 仍按普通模块检查它）；但根目录旧版 `backend/` 经 `replace` 依赖它（根目录 `Dockerfile` 也复制它），所以暂不能删（CONVERT-MATRIX.md 开头）。不要在新代码里引用 |
| `next/docs` | 契约、架构、协议转换与操作/插件手册 |

CCGateway 插件（Claude Code 托管账号、它的 companions 与 `cli-reverse`、核心里的 `internal/ccgateway` 和只为它服务的 helper history、provider resources、fallback credits）已在 0.1.290 删除，只留在 Git 历史里：最后的源码是 `317b0c331`（`git show 317b0c331:next/plugins/ccgateway/manifest.json`）。迁移 0102 删掉了它的表和插件行（CONTRACTS §101.5）。

**仓库根目录的 `backend/`、`frontend/` 是旧版 Sub2API**（Ent ORM + Gin，前端用 pnpm），连同根目录的 `Dockerfile`、`Makefile`、`deploy/`、`docs/`、`openspec/`、`DEV_GUIDE.md` 以及 `.github/workflows/backend-ci.yml`、`release.yml`。它们只作参考保留（ARCHITECTURE §16.1）：`next/` 不引用它们，`go.work` 不包含它们，2026-11-05 导入以来没有提交改动过它们。除非用户明确要求，不要改动、不要在它们上面开发新功能。`DEV_GUIDE.md` 描述的就是这套旧代码。旧版 CI（`backend-ci.yml`，workflow 名 `CI`）只在这套旧代码的路径变化时触发（`backend/`、`frontend/`、`deploy/`、`next/protocol-codec/`（旧 `backend/` 经 `replace` 依赖它）、根目录 `Dockerfile`、`Dockerfile.goreleaser`、`Makefile`、`.github/release-tools/` 和它自己），只改 `next/` 的提交不跑它。

根目录的 `CHANGELOG.md` 记录的是 `next/` 的发布，属于现行文档。

## 架构

先读 ARCHITECTURE §2（部署、节点内部、多节点协作图）和 §3（核心与插件的划分），再按需读 CONTRACTS 对应章节。下面是现状要点。

### 核心（`next/server`）

- HTTP 用 Gin（`internal/httpapi`）。控制台接口在 `/api/v1`，网关在 `/v1` 等平台声明的端点，插件路由在 `/api/v1/p/:key/*`。路由用 `r.Public` / `r.Self` / `r.Perm` / `r.PermAny` / `r.PermScoped` 注册，启动时 `httpapi.CheckRoutes` 自检路由表（CONTRACTS §3.3）。
- 模块化单体：`internal/` 下每个业务模块（`iam`、`authz`、`apikey`、`group`、`segment`、`account`、`billing`、`payment`、`redeem`、`usage`、`gateway`、`plugin`、`event`、`job`、`task`、`cluster`、`site`、`lookup`、`notify`、`clitransport` 等）只暴露构造函数、实现 `core` 接口的类型和 `RegisterRoutes`。**模块之间只通过 `internal/core` 里的接口依赖**，不 import 别人的包（`core`、`store`、`httpapi`、`config`、`testutil`，以及 Redis 限流工具包 `ratelimit`（`Minute` 窗口、`Lockout` 失败或次数锁定）、请求路径的缓存组件 `snapshot`（`Map`/`Value`：过期先用旧值后台刷新、单飞、失效后同步重读；`Shared`：同节点的请求共用 Redis 实时状态的批量读取，最多旧 200 毫秒，过期必等新值，CONTRACTS §167）除外），组装在 `internal/app`（CONTRACTS §1）。`core` 自己不 import `store`（gormguard `[core-store]`）。
- 改 `CONTRACTS.md`、`sdk/proto`、`sdk/manifest`、`server/internal/core`、核心迁移，属于改契约，要在交付说明里写清楚并同步文档。

### 数据库：PostgreSQL 16 + GORM

- 驱动是 pgx v5 的 `stdlib`，连接池是 `database/sql`，GORM 跑在上面。连接由 `runtime-contract/gormpg` 一处打开，核心、网关、插件 SDK 共用；连接池大小只由环境变量（核心 `SUB2API_PG_MAX_CONNS`、网关 `SUB2API_GATEWAY_POOL_MAX_CONNS`）或默认值决定，DSN 里不写 `pool_*` 参数。PostgreSQL 错误的 SQLSTATE、约束名也只经 `gormpg`（核心经 `store` 的同名函数）读取。
- **表结构只以 SQL 迁移为准**：核心迁移在 `server/internal/migrations/NNNN_*.sql`（目前到 0139），已应用的文件不许再改。核心的 GORM 模型由迁移生成（`store/modelgen`，加或改迁移后在 `next/server` 下跑 `go run ./cmd/gen-models`），生成的 `internal/store/model` 不手改。运行时不跑 AutoMigrate。
- **只用 GORM 的模型和查询构造器写语句**（`Create`、`Updates`、`Where`、`clause.OnConflict`、`clause.Returning`、`store.ForUpdate()` 等；子查询和 `UNION ALL` 用 `(?)` 组合）。整条手写的 SQL 只允许出现在允许列表登记过的地方：账本的 data-modifying CTE（`billing` 的 apply、bill_usage（每个请求一条自动提交的记账语句，CONTRACTS §63.7）；预扣在 #50 删除，CONTRACTS §165，清理旧预扣的 release 与 `request_precharges` 表在 #78 删除，CONTRACTS §170）、`store` 里非数据语句的小助手（事务级 advisory 锁、`SetLocal`、`ClockTimestamp` 等）、`DDL`、迁移执行器、`modelgen`，以及 `gormpg` 的薄组合器（`Exists`、`InsertSelect`、`NextIDs`、`RelationExists`、`TryXactLock`）。
- 交给 GORM 的 SQL 文本必须由常量构成，**值只走 `?` 参数**；运行时选的列名经固定白名单变成 `clause.Column`/`clause.OrderByColumn`。
- 这些规则由源码检查强制执行，检查器是 `runtime-contract/gormpg/sqlcheck`，各模块只保留自己的允许列表：核心是 `server/internal/store/gormguard`（`[raw-sql]`、`[sql-const]`、`[tx-lock]`、`[gorm-tx]`、`[pgx-import]`、`[casbin-api]` 等，说明见 `gormguard/doc.go`，允许列表在 `rawsql_test.go`），网关是 `gateway/internal/sqlguard`，SDK 与插件是 `sdk/pgdb` 的 `TestNoRawSQL`、`TestNoPgxImports`。允许列表里没有命中的条目也算失败。
- 事务只在 `store.DB.Tx` 里开；加锁的函数必须在事务里调用（`store.RequireTx`）；不要用 `Debug()` 或覆盖会话配置的 `Session`。
- 除 `runtime-contract/gormpg` 外没有代码 import pgx（核心 gormguard `[pgx-import]`，其他模块 `sdk/pgdb` 的 `TestNoPgxImports`）。插件通过 `Host.DB(ctx)` 拿 `*gorm.DB`，每次调用重新取，不要缓存（CONTRACTS §2“插件数据库”）。

### 权限：Casbin（CONTRACTS §99）

- 授予和角色指派**只存在 `casbin_rule` 表**（gorm-adapter 的列布局），唯一读写者是 `internal/authz/casbinrule`，写入在业务事务里用 GORM 执行，不经 Casbin 的管理 API 或 adapter 的写入。
- 每个节点一个 `SyncedCachedEnforcer`（`internal/authz/casbinx`），用 Casbin 自带的角色管理器和决策缓存；装入时只读授予，用户的角色在第一次判断时按需读入并有上限。每个权限判断都是 `Enforce`；判断不了时返回 503，不当成拒绝（`core.Can` 返回 `(bool, error)`，调用方把错误原样返回）。
- `authz_meta` 有两个版本：`version` 每次授权写入都升，`policy_version` 只随策略内容升。写入提交后先交给本节点的 enforcer，再广播 `authz:changed`，其他节点按版本原地重载或换 enforcer。绕过服务直接改库（包括测试夹具）要自己升版本（`testutil.BumpAuthz`）。
- 防提权、DataScope、访问密钥收窄仍是自研代码，但“用户是否持有某个 key”一律问 Casbin。
- 插件的用户权限由插件在 manifest 里声明（`userPermissions`，带 `risk`、`defaults`、`scope`），安装时按“权限 × 角色”矩阵分配。前端权限常量 `web/src/generated/permissions.ts` 由核心目录生成（`UPDATE_GOLDEN=1 go test ./internal/authz -run TestGeneratedPermissionsTS`）。

### 控制台会话（CONTRACTS §100）

- 登录只签发不透明的 `s2s_` 令牌，存在 Valkey（键前缀 `s2a:`，只存哈希，`internal/iam/tokenstore`），服务端滑动续期，没有 refresh token。**没有 JWT**，不要再引入。
- Valkey 故障时会话鉴权和登录返回 503，不做本地兜底。访问密钥 `sak_` 和网关 API Key `sk-` 不读会话。

### Valkey、任务、事件

- Valkey（或任何 Redis 7+ 协议服务，go-redis v9）保存实时状态：会话、节点心跳、并发槽位、冷却、余额缓存、分布式锁（redsync）、集群广播频道（`authz:changed`、`plugin:events`、`account:changed`、`config:changed`、`apikey:changed`、`iam:user:changed`、`task:run`、`task:changed`）。PostgreSQL 是期望状态和账本的唯一依据。
- 定时任务统一走 `core.Tasks`（CONTRACTS §77）：`node` 任务用 gocron，`cluster` 任务用 River（`database/sql` 驱动，只轮询，最多晚 1 秒取走）。业务代码不直接 import gocron 或 River。
- 事件用 outbox 表 `events`，按插件投递（CONTRACTS §6、ARCHITECTURE §8）。

### 插件系统（ARCHITECTURE §5，CONTRACTS §26、§36）

- 插件是独立进程，经 hashicorp/go-plugin + gRPC（本机 unix socket）与核心通信；只有 `plugin/grpcruntime` 直接用 go-plugin。Linux 上有 Landlock（默认开启：插件不申请 `fs.data` 就读写不了文件，CONTRACTS §43.8）、seccomp、rlimit、内存看门狗（只在管理员给插件设了内存上限或节点封顶时生效，默认不限，CONTRACTS §111.5）和出口隧道（插件的对外连接经核心转发）。
- 插件包：`manifest.json`、`migrations/*.sql`、`i18n/`、`assets/`、`ui/`（`ui/iframe/` 沙箱页面或 `ui/native/` 原生微前端）。插件界面只用代码写：没有声明式的 schema 表单与表格页，也没有 `forms/`；账号凭证与插件设置只由插件的 `ValidateCredentials`、`ValidateSettings` 把关，设置的密钥在清单 `ui.settings.secrets` 里声明（CONTRACTS §23、§75.1）。手动上传与内置的包用 Ed25519 签名；市场索引是不签名的静态 JSON（index.json v2）；商店只有官方登记处仓库 touwaeriol/sup2api-plugin，频道是它的分支（管理员可增删改），索引在 `index-<分支>`，包只从 GitHub Release 下载（CONTRACTS §137.6）；从市场安装的包按索引里的 sha256 校验、信任级别取自索引里发布者的 `trust` 并记在版本行上（`plugin_versions.trust_level`，读信任一律用 `pkg.VersionTrust`），不改本地发布者（CONTRACTS §11.1、§136）。
- 插件的表在核心的模式里，表、索引、序列一律以 `plg_<插件 id>__` 开头（`manifest.TablePrefix`；插件 id = 发布者 + key，第一方插件就是 key，其他发布者的是 `_<发布者>__<key>`，CONTRACTS §137）；每个插件有自己的数据库身份 `plg<库OID>_<插件 id>`，表归它所有，迁移和运行时都以它登录，核心的表和别的插件的表它碰不到，要用插件以外的表在清单 `database.access` 里申请（宿主权限 `db.core_read`，CONTRACTS §130）。插件迁移由核心执行一次，脚本必须幂等、对旧版本向后兼容；各节点独立切换版本（CONTRACTS §36）。插件的 GORM 模型放在 `internal/model`，`sub2api-plugin db check` 对照迁移检查，`pack` 会自动执行。
- 一次请求上的超时和大小上限只有管理员配置的（请求体上限、上游超时、钩子和热路径超时等），加上安全、钱算对和防止崩溃的检查；不要在请求路径上加写死的超时、大小或次数上限（所有者决定，完整列表见 CONTRACTS §112.16）。
- 平台插件（声明账号类型的插件）都是有进程的代码插件，没有只有清单的插件。每个网关请求只有一条路径（CONTRACTS §112）：核心做完协议转换和运营方的改写，把完整请求体交给账号类型插件的 `PlatformService.Execute`（上游回答不是声明协议、清单写 `answer: "plugin"` 的类型改走 `ExecuteStream`，由插件把回答写成声明协议，CONTRACTS §112.18、§151）；账号插件只声明自己对外的协议，协议之间的转换由核心一侧的转换器做（内置的，或插件经 `ConverterService` 提供的），是否对账号开放由管理员在账号上决定（CONTRACTS §83.3、§110）；插件构造最终请求，经 `HostService.RelayUpstream` 交给核心的 HTTP 客户端发出（常规插件不开套接字，账号代理、SSRF、超时、运营方的请求头设置由核心强制；插件随 `Account` 收到账号的凭证和代理详情，但代理只是数据，不得用于自行联网，CONTRACTS §124；确需原生 TLS 指纹 / HTTP2 帧行为时，第一方平台交给独立 Hub（CONTRACTS §179–§181），插件自带传输桥的通用机制见 CONTRACTS §143 极高风险 `exec` + `net.direct` 随包传输桥——平台插件不得申请普通 `net`，`net.direct` 放开内核 `seccomp` 外部套接字封锁，由随包辅助 CLI 直接建立外部连接并自动应用核心经 `clitransport` 下发的账号代理）；用量与任务事实只在 `Execute` / `Monitor` 的返回值里。插件写法、`sdk/pluginsdk/standard` 库、`jsonedit`、一致性套件见 `next/docs/PLUGIN-DEVELOPMENT.md`。
- 平台插件必须遵守全部系统设置：每项设置在 HTTP 与 WebSocket 两种传输上由谁生效、插件要配合什么，见 `next/docs/PLUGIN-DEVELOPMENT.md` 第 5 节，改动相关行为时同步它。
- 内置插件随核心升级（CONTRACTS §37）。**插件内容变了必须升版本号**：版本记录只在索引仓库 touwaeriol/sup2api-plugin（CONTRACTS §135），`pack` 把源码摘要写进包里的 `source.json`，登记时记成版本的 `source_digest`；CI 的 `sub2api-plugin released-check` 对照商店正式与测试频道的索引（`index-main`、`index-develop`），某个插件的清单版本已经登记、源码摘要却变了就失败。升了版本的清单一合进 `main`，`plugin-release.yml` 就把它打包发成 GitHub Release（tag `plugin-<key>-v<版本>`，发过的版本不再改），所以内容定了再升版本；之后用 `sub2api-plugin registry add-version` 生成版本文件，向 sup2api-plugin 的 `develop` 提 PR 登记（验证后晋级至 `main`）。商店包按平台各出一个（`.github/plugin-release/package-plugin.sh <tag> <outdir> <os/arch>...`，平台必填，资产名 `<key>-<版本>-<os>-<arch>.s2plugin`；发布工作流拆成两步：`SHARED_ONLY=1` 只出共享包 `<key>-<版本>-shared.tar`，各平台 job 用 `SHARED_TAR=<该 tar>` 合包，共享包也作为 Release 资产保留，供以后追加平台），版本文件和 index 的版本条目用 `artifacts` 按平台键（`linux-amd64`、`linux-arm64`）列出各包的 url、sha256、size；已发布版本只能用 `registry add-artifact` 追加新平台的键，已有的键不能改、不能删。宿主只要求包里有本机平台的主二进制和 exec helper，包里其他平台的目录一律忽略。内置插件包仍是双架构（`build-demo.sh` 用 `pack --all-platforms`）。
- Host API 版本在 `runtime-contract.HostAPIVersion`（现为 11），`sdk/protocol.HostAPIVersion` 就定义为它。插件线协议是 `sdk/protocol.ProtocolVersion`（现为 4，第一个核心 `FirstCoreVersion` 0.3.0，第一方插件 `hostCompat` 均在 `>=0.3.x <0.4.0` 范围内）：改了不兼容的插件契约就升它，旧插件包在握手和清单检查时以同一条信息被拒绝（CONTRACTS §112.10）。

### 网关与托管升级（CONTRACTS §33、§34、§39、§82、§102）

- 每个节点由 `sub2api-gateway` 监听公网入口，核心只监听回环地址；外壳的 supervisor 启停本机核心。节点之间用 HTTPS 和 Redis 里每节点一份的密钥鉴权。
- 核心以发布包分发（清单不签名，按摘要校验，CONTRACTS §102.10），升级计划持久化在 PG 的 `updater` schema。改库的版本走 `primary-first-v1`：从节点先转发到主节点并停止，主节点最后停机、迁移、启动，再逐个恢复从节点。不改库的版本可走 `rolling-v1`。
- 网关二进制的变更要单独更新网关，单发核心安装包不会生效。每个节点都运行能自更新的网关（0.1.135 起）后，控制台可以一键更新网关（`gateway-rolling-v1`，CONTRACTS §102）；第一次换上这样的网关仍要手动换镜像。注意 `next/gateway`（外壳）与 `server/internal/gateway`（核心的业务网关流水线）是两回事。

### 前端（`next/web`）

- 控制台构建产物输出到 `server/web/dist`，由核心用 `embed` 嵌入。`server/web/dist/index.html` 是被跟踪的占位文件，本地 `npm run build` 会覆盖它，**提交前 `git checkout` 还原**。各 Hub 的管理台相同：在 `next/hubs/<平台>/web` 跑过 `npm run build` 后，执行 `git checkout -- ../internal/webui/dist/index.html`。
- 插件的原生界面在各插件的 `ui/native/`，依赖 `@sub2api/ui`、`@sub2api/host`。改这三个包的公开接口要同步升级它们的版本（目前 4.6.0，`HOST_UI_VERSION`；带原生界面的插件声明 `hostUICompat: "^4.0"`，用到 4.1–4.6 新增接口的声明 `"^4.1"` 到 `"^4.6"`；4.3 是 `STabs #end`、`SAutoRefresh button`，4.4 是 `useUrlState` 与 `useList(..., { url })`（表格筛选与分页 URL 同步，CONTRACTS §23.8、§173），4.5 是 `ui.accountActions[].component`（§174），4.6 是 `createApiKeyForm` 的 `countTokens` 与 `defaultOn`（§176））和 CONTRACTS §23、`web/packages/ui/README.md`。表单用 `@sub2api/ui` 的 `useForm`/`SForm`、`createApiKeyForm`、`usePluginSettings` 等写成代码，多个标签页一次请求保存的编辑弹窗用 `STabbedForm`/`useTabbedForm`（CONTRACTS §23.6；账号、账号分组、用户分组的编辑器都用它），测试辅助在 `@sub2api/ui/testing`（只能在 spec 里引用）。
- 插件 UI 与控制台的写法约定见 CONTRACTS §23.4：用 `@sub2api/ui` 组件，不用控制台全局类和 Tailwind 工具类，颜色只用契约里的 8 个 CSS 变量，操作按钮写文字，私有样式以插件 key 为前缀，接口走 `host.api` / `host.pluginApi`（原始字节类请求用 `fetchWithSession`）。

## 开发规则

1. 代码要抽象、复用、解耦、低嵌套、简洁、低侵入：先找已有的抽象和辅助函数再写新的；改已有文件尽量小，功能没启用的路径行为不变。
2. **迁移完成后不留兼容或过渡代码**：不保留双写、影子比较、开关、旧字段兼容层。旧路径在同一次改动里删干净。确需跨版本保留的（例如网关仍要启动旧核心）必须写明原因和删除时机。
3. 改动要同步文档，和代码在同一个提交或同一组提交里完成：
   - 接口、表结构、行为约定 → `next/docs/CONTRACTS.md` 对应章节（新约定加新的一节）；
   - 架构变化 → `next/docs/ARCHITECTURE.md`；
   - 用户能看到的变化、版本、迁移 → `CHANGELOG.md` 的“未发布”一节；
   - 发布、回退步骤 → `next/deploy/rollback/`（单向发布完成、不能再回退后删除）和 `next/deploy/gateway/*/README.md` 的手册。
4. 插件改了内容就升版本（见上文 `released-check`）；manifest 用到新核心能力时同时提高 `hostCompat` 下限。
5. 新增 Go 模块要加进 `next/go.work`，并在 `go.mod` 里按相对路径 `replace` `next/sdk` 和 `next/runtime-contract`（CONTRACTS §2）。整理依赖用 `GOWORK=off go mod tidy`，然后 `cd next && go work sync`，提交 `go.sum`/`go.work.sum` 的变化（CI 检查它们没有未提交的改动）。
6. Linux 专有代码用 `//go:build linux`，并提供非 Linux 的空实现。
7. 测试不假设某个端口空闲：要证明“连不上”就 `net.Listen(":0")` 拿端口再立刻关掉。
8. 本文件不写主机名、IP、密钥和个人信息；这些只放在部署手册或本机环境里。

## 构建与测试

以下命令在 `next/` 下执行（单个模块进入该模块目录）。CI（`.github/workflows/next-ci.yml`）对每个模块跑的门禁就是 `.github/next-ci/next-check-module.sh`，本地也可以直接用：`sh .github/next-ci/next-check-module.sh next/server`（在仓库根执行）。

### 每个 Go 模块

```sh
gofmt -l .          # 有输出即失败
go vet ./...
go build ./...      # 核心另外确认 GOOS=linux go build ./...
go test -count=1 -timeout 30m ./...
```

模块在工作区模式下检查（不设 `GOWORK`）。需要单独验证 `go.mod` 的 `replace` 时用 `GOWORK=off go build ./...`。

### 核心（`next/server`）

```sh
cd next/server
go test -race -count=1 -timeout 30m ./...
# 只跑一个包：go test -race -count=1 ./internal/authz/...
```

- 数据库测试用 `testutil.DB(t)`（插件用 `pluginsdktest.NewSchema`），库来自 `sdk/testpg`：设了 `TEST_DATABASE_URL`（超级用户 DSN，CI 的 `server`、`plugins`、`sdk-tools` 任务都用 `postgres:16` 服务这样做）就用它；没设时由 Go 在本机启动 PostgreSQL 16（首次从 Maven Central 下载约 25 MB，之后常驻共用；取不到时测试失败，不会跳过）。停掉用 `go run ./sdk/testpg/cmd/testpg stop`（在 `next/` 下）。有代理变量时加 `NO_PROXY=127.0.0.1,localhost`。`SUB2API_TESTPG=off` 会跳过数据库测试，正常不要用。
- Redis 单测用 miniredis；集成测试可设 `TEST_REDIS_URL`。
- CI 另跑：`go test -race -count=1 -timeout=10m ./gateway/... ./runtime-contract/... ./server/internal/app/... ./server/internal/background/...`（在 `next/` 下）。
- 热路径基准与基线：`server/internal/store/gormtest/BASELINE.md`（命令、机器、各批次的 allocs/op 对照）。改热路径的语句时按那里的命令前后各跑一次，比较 allocs/op。`casbinx` 的基准在 `internal/authz/casbinx/bench_test.go`。
- 本机起一个完整核心：`go run ./cmd/sub2api dev`（内嵌 PG 和 miniredis，CONTRACTS §47）。

### 网关、SDK、runtime-contract、工具、插件

```sh
cd next/gateway && go test -race -count=1 ./...          # 控制器测试需要 PG，同样走 testpg
cd next/runtime-contract && go test -race -count=1 ./...
cd next/sdk && go test -count=1 ./...                    # 含 pgdb 的 TestNoRawSQL、TestNoPgxImports
cd next/tools/sub2api-plugin && go test -count=1 ./...   # 含 TestDBCheck、TestReleasedCheck
cd next/tools/sub2api-plugin && go run . released-check --plugins ../../plugins --index https://raw.githubusercontent.com/touwaeriol/sup2api-plugin/index-main/index.json   # 读不到索引只警告，CI 加 --strict（同时核对 index-main 与 index-develop）
cd next/plugins/<name> && go test -count=1 ./...         # 仓库根 sh .github/next-ci/next-check-plugins.sh 并行检查全部插件模块
cd next/subhub && go test -race -count=1 ./...           # 需要 PG；next/subhub-client 同样 go test ./...
sh .github/next-ci/next-check-hubs.sh                    # 在仓库根：检查全部 next/hubs/*，也可以只传一个目录
sh .github/next-ci/next-check-hub-docker.sh              # 在仓库根，需要 Docker：构建并启动每个 Hub 的镜像做冒烟检查，也可以只传一个目录
```

### Rust 传输桥（`next/codex-cli`、`next/grok-cli`）

```sh
cd next/codex-cli && cargo fmt --check && cargo clippy --all-targets --locked -- -D warnings && cargo test --locked && cargo build --release --locked
cd next/grok-cli && cargo fmt --check && cargo clippy --all-targets --locked -- -D warnings && cargo test --locked && cargo build --release --locked
cd next/subhub/rust-bridge && cargo fmt --check && cargo clippy --all-targets --locked -- -D warnings && cargo test --locked   # 两个传输桥共用的本地 IPC 服务端
cd next/subhub/rust-net-policy && cargo fmt --check && cargo clippy --all-targets --locked -- -D warnings && cargo test --locked   # 两个传输桥共用的出站地址规则；除 url 外不加依赖
sh .github/next-ci/next-check-static-tls.sh next/codex-cli/target/release/sub2api-codex-cli   # 在仓库根；不许动态链接 libssl/libcrypto
```

- 两个传输桥都由各自的独立 Hub 内嵌托管，插件包里不带 CLI：`codex`（0.9.0 起，现为 0.9.10）与 `grok_build`（0.4.0 起，现为 0.4.2）是薄适配插件，不申请 `exec` / `net.direct`；`next/hubs/codex` 托管 `sub2api-codex-cli`（CONTRACTS §177.3，`next/plugins/codex/AGENTS.md`），`next/hubs/grok` 托管 `sub2api-grok-cli`（CONTRACTS §180）。插件随包带传输桥的通用机制（`exec` + `net.direct`、`sdk/pluginsdk/clibridge`、核心 `clitransport.Router`，CONTRACTS §143）仍在，但第一方插件都不再使用。CI 中 `plugins` 任务在 PostgreSQL 16 上检查 `next/subhub` 和每个 `next/hubs/*`（`.github/next-ci/next-check-hubs.sh`，工作区模式与 `GOWORK=off` 都编译）；`rust-check` 对 `next/subhub/rust-net-policy`、`next/subhub/rust-bridge` 和两个传输桥跑格式、clippy 与测试；`hub-docker` 构建并启动每个 Hub 的镜像（`next-check-hub-docker.sh`）；`rust-release` 构建两个传输桥的 release 二进制、校验静态 TLS 链接，再分别内嵌进 `codex-hub` 与 `grok-hub`（`-tags embedcli`）构建单二进制，并跑 `./internal/clibin ./internal/bridge` 的 `^TestEmbedded` 真实子进程测试和双节点 Hub 端到端测试。`server` 与 `server-race` 直接并行启动、无需等待 `rust-release`。
- codex-cli 的 OpenSSL 是 vendored 静态链接（reqwest `native-tls-vendored`），构建要 C 编译器、`perl`、`make`，不要 `libssl-dev`；改依赖后提交 `Cargo.lock`（`--locked`）。

- 平台插件的测试里调一致性套件 `sdk/pluginsdk/pluginsdktest/conformance`（`conformance.Run`）；它在运行期间替换进程的默认传输和解析器，不要和用网络的测试并行。用 `standard` 库写的插件另跑黄金样例（`sdk/pluginsdk/standard/goldentest`）。

- 插件打包：`sub2api-plugin pack` 默认先跑 `db check`（需要 PostgreSQL，规则同上）。
- 重新生成 proto：`cd next/sdk && buf generate`（buf 1.47.2、protoc-gen-go v1.31.0、protoc-gen-go-grpc v1.2.0）。
- e2e 不在 CI 里运行，需要专用的 e2e 栈，见 `next/deploy/e2e/README.md`（建 `.env`、构建镜像、`up -d --wait` 之后在仓库根执行 `sh next/deploy/e2e/test.sh`；只跑几个用例时加 `-run '^TestAC(30|36)'`）。整套约 27 分钟，脚本默认 `-timeout=150m`（直接 `go test` 时自己带上）。仓库现有十三个平台插件；AC30–AC36 是转发 V2 的用例（AC30 覆盖十一个平台插件经 `Execute`、运营方设置、换号与未上报、旧契约被拒、Responses WebSocket、请求体上限、官方 OpenAI / Anthropic Go SDK 作客户端），AC37 是插件联网，AC38 是 codex 授权经账号表单的代理（代理票据），AC39 是账号余额，AC40 是 OpenAI 生图，AC41 是 Responses 生图工具的 token 计入请求模型，AC42 是 Codex 账号经核心转换服务 OpenAI 生图，AC43 是插件账号上下文（`GetAccount` 的审计、账号请求经账号代理、带旧账号授权的包被拒），AC44 是插件回答（`answer: "plugin"`）与插件转换器（`ConverterService`），AC45 是 Codex 原生 WebSocket 与 WS 切换，AC46 是 Codex 跨节点共享状态，AC47 是协议转换会话缓存键（`prompt_cache_key`）。mock 按客户端请求的主机名（SNI）用自建 CA 现签证书，厂商主机名只写在 e2e `compose.yml` 的网络别名里。

### 控制台（`next/web`，Node 24，npm）

```sh
cd next/web
npm ci
npm run typecheck   # vue-tsc -b
npm test            # vitest run
npm run lint        # eslint .
npm run build       # 产物写到 server/web/dist，提交前还原 index.html
```

CI 只跑 `npm ci`、`typecheck`、`test`；`lint` 本地也要跑。

插件的原生界面（`plugins/<name>/ui/native`，每个是独立的 npm 工程，脚本统一为 `typecheck`、`test`、`build`，三个都用控制台 `next/web/node_modules` 里的 vite、vue-tsc、vitest，配置继承 `web/packages/vite-preset` 的 `tsconfig.plugin.json`、`vite.plugin.config.js`；本仓库的工程没有自己的依赖和 lockfile）：先在 `next/web` 下 `npm ci`，再在仓库根执行 `sh .github/next-ci/next-check-plugin-ui.sh`（不带参数检查全部工程，也可以只传一个目录），它对每个工程跑 `typecheck`、`test`、`build`（工程有自己的 `package-lock.json` 时先 `npm ci`），任何一个工程的任何一步失败都以非零退出，CI 的 `plugin UIs` 任务就是它。镜像构建和发布打包要求每个声明了 native 界面的插件都有 `ui/native/dist/entry.js`，缺了直接失败，先跑 `deploy/docker/build-ui.sh`。

## Git 流程

- 开发分支是 `develop`（主仓库 `touwaeriol/sup2api`）。新工作从 `develop` 开分支，在 `git worktree` 里做，PR 目标是 `develop`；不要在主工作区里切来切去。`main` 只用于晋升发版：把 `develop` 晋升到 `main` 会发布不可修改的插件 Release，必须经用户明确同意并列出版本。
- 提交时写明路径（`git add next/server/internal/authz/...`），不要用 `git add -A`。工作区里有别人的改动时不要一起提交；生成物、构建产物、`server/web/dist` 的改动不要提交。
- 提交说明用英文，格式是 `<范围>: <小写开头的短句>`，范围写模块或包名，多个用逗号分开，例如 `authz: lazy enforcer users, in-place reloads`、`store, billing: ...`、`web(session): ...`、`docs: ...`；发布用 `release 0.1.290: ...`。说清楚改了什么、为什么，不写空泛的 `fix bug`。
- 推送前先问用户。
- `Sub2API-Devs/sup2api` 只在用户明确要求时同步。
- 发布（核心、网关、插件三条版本线）按 `next/deploy/` 下的手册做：`deploy/gateway/README.md`（发布包与托管升级）、`deploy/gateway/*/README.md`（各环境的部署记录）、`deploy/rollback/<版本>-*.md`（单向迁移的发布与回退）。发布后更新 `CHANGELOG.md`；插件版本变了的，用 `sub2api-plugin registry add-version` 向 touwaeriol/sup2api-plugin 的 `develop` 提 PR 登记（测试通过后由 `develop` 合进 `main` 进入正式频道）。

## 读代码从哪里开始

- 契约与构建规则：`next/docs/CONTRACTS.md` §1–§3；最近的大改动：§181（独立服务 `antigravity-hub` 与 `antigravity` 0.1.2 薄插件：纯官方 `agy` CLI 子进程（`NoEgress`）、错误分类、出口体检与家庭组防连坐、二次验证探活恢复）、§180（独立服务 `grok-hub` 与 `grok_build` 0.4.2 薄插件：会话槽位、请求头顺序、错误契约、0.3.x 账号导入）、§179（SubHub：各 Hub 共用的底座 `next/subhub`、薄插件客户端 `next/subhub-client`、标准错误契约、新增一个 Hub 的步骤）、§177（`codex-hub` 单客户端反代 Remote-SSOT、插件级上游设置 `ui.settings.upstreamFields`、`SendPluginRequest`、`ResolveProxyTicket`）、§170 与 §165（删除同步预扣与 `request_precharges` 表、每请求一条自动提交 `bill_usage` 记账语句与记账熔断器；迁移 0137）、§168（API Key 节点内存缓存与 `apikey:changed` 广播）、§156（一个协议多个端点，插件协议 4：`openai.images_edit` 并入 `openai.images`、`gemini.stream_generate` 并入 `gemini.generate`，端点的 `formOf`，核心选上游端点写进 `RequestMeta.upstream_endpoint`，账号测试与用量规则按端点，形式转换改按端点、不经注册表；迁移 0132）；讨论串 #25 的协议转换架构（插件协议 3）：§147（回答管线：一个入口，网关直接驱动转换两侧）、§148（协议转换的控制面接口：“协议与转换”页、安装时的转换器选择；迁移 0131）、§149（打包工具的 `validate`、`install`、旧契约提示列出字段）、§150（插件转换器 `ConverterService` 的核心一侧、调用时限）、§151（插件负责回答：`answer: "plugin"` 与 `ExecuteStream`，核心不解分帧）、§152（bedrock 非 Claude 模型走 Converse）、§153（计费只读声明协议的回答，使用记录写明谁转换、谁写的回答）、§154（协议转换全覆盖）、§155（Gemini 生成的形式转换，已按 §156 改写），以及随之改写的 §83.3、§110（账号的 `extra_protocols`，迁移 0128、0130）、§112.18（协议 3 的转发契约汇总）、§121（`suggestedProtocols` / `conversionOptions`）；§146 与 §135“按平台发布”、§136.6（插件按平台出包、index 版本条目带 `artifacts`、安装前检查在线节点的平台、已发布版本只能追加平台；迁移 0127）、§143、§144（插件自定义上游传输桥 `exec` + `net.direct` + `UpstreamTransport`、`clibridge` 与 `clitransport.Router`、一等 `socks5h` 代理协议，以及 codex 0.3.0（仅 HTTP）与 grok_build 0.1.0 官方客户端全链路对齐）、§140（核心内置充值：易支付、Stripe、插件网关 `payment.gateway.v1`、优惠码与兑换码；迁移 0126）、§137（插件 id = 发布者 + key，`_<发布者>__<key>`；只有官方商店，频道是它的分支；迁移 0125 并入原 0126 的检查）、§136（插件商店：信任取自索引并记在版本行，去掉密钥，只用 HTTPS，包只限 GitHub Release，弃用）、§135（索引登记处 touwaeriol/sup2api-plugin、`sub2api-plugin index`/`registry`/`released-check`）、§97（账号分组与用户分组定价：实付 = 标价 × 四层里取一个的倍率，账号分组、用户分组连同价格和倍率一次请求写入；迁移 0124）、§133（页面操作留在页面里：页头工具栏、`STabs #end`、列表卡片底部、筛选条四个位置，UI 4.3）、§132（侧栏“账号/代理”目录）、§112（平台插件转发 V2）、§113（插件联网）、§114（插件包不依赖主节点）、§130（插件数据库隔离，取代 §115）、§131（计费方式只留可视化与表达式）、§116（删除 Claude OAuth）、§117（代理票据）、§118（OpenAI 生图）、§119（上游插件 newapi、sub2api、typesafe）、§124（插件按归属收到账号的全部信息）、§125（删除 growth）、§127（密钥与基础地址）、§128（删除 volcengine）、§129（删除 anthropic 的模型目录）、§23 与 §75（插件界面只用代码写、界面包 4.0）、§52（账号余额）、§111（请求体上限、插件内存）、§110（协议绑定）、§99（Casbin）、§100（会话）、§60.5（用户级限速与声明式多维限流）、§66.6（全站概览、`GET /usage/live` 与顶栏实时用量）、§2 的“核心的 SQL”“插件数据库”。
- 架构与数据模型：`next/docs/ARCHITECTURE.md` §2–§5、§13、§16。
- 最近发生了什么：`CHANGELOG.md` 的“未发布”与最新几节。
- 组装入口：`next/server/cmd/sub2api/main.go`、`next/server/internal/app`。
- 插件开发：`next/docs/PLUGIN-DEVELOPMENT.md`（平台插件）、`next/sdk/pluginsdk/doc.go`、`next/sdk/pluginsdk/standard/README.md`、`next/plugins/guard`（演示插件）、CONTRACTS §26、§47.2、§112。
- 多节点与升级：`next/docs/MULTINODE-SYNC-PROTOCOL.md`、`next/deploy/gateway/README.md`。
