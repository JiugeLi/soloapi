# SoloAPI

[English](README.md) · **简体中文**

**把你的 Agent 做成可以收费的 SaaS 产品。下一个产品，复用同一套基础设施。**

SoloAPI 是面向 AI 应用与 Agent Harness 的源码可用的 SaaS 底座，支持自托管。开发者可以保留已有的 Agent、工作流和产品界面，通过 SoloAPI 统一管理模型网关、智能路由、能力调用、订单、计费与运营分析。推出新产品时，团队可以直接复用这些能力。

无论是用 LangGraph 编排工作流，还是围绕 Pi、DeepSeek 或 OpenCode 构建 Agent，都可以在应用侧通过网关 API 或外部 Agent 接口对接 SoloAPI。具体运行时的适配由应用负责，开发者可以独立调整业务逻辑，保留已有的用户与计费体系。

借助 **SoloAPI CLI**，你可以在终端检查服务、试用模型、管理应用和查看用量。核心服务可通过 Go 与 PostgreSQL 或 Docker Compose 部署到自己的服务器。工作区支持绑定自定义域名，应用也可选择发布到 Cloudflare Workers。

[本地开发](#本地开发) · [Docker Compose 部署](#docker-compose-部署) · [完整验证](#完整验证) · [贡献者与编程智能体指南](AGENTS.md) · [安全策略](SECURITY.md)

> **使用 AI 编程工具开发本项目时**，请先阅读 [AGENTS.md](AGENTS.md)，了解架构约束、开发优先级、验收标准与交接要求。如果工具不会自动加载项目规则，请将这两份文件一起提供给它。

## 系统架构

应用决定如何完成任务。SoloAPI 负责接入、路由和记账，多个应用可以共享同一套服务。

[![SoloAPI 架构图：多个应用共用网关、身份、账本和运营服务，任务按多次调用合并结算](docs/architecture.zh-CN.svg)](docs/architecture.zh-CN.svg)

## 一份 PPT 如何交付与对账

以一次成功任务为例。应用验证文件质量，SoloAPI 将多次模型调用归入同一笔任务结算。

```mermaid
sequenceDiagram
    participant U as 用户
    participant A as PPT 应用
    participant S as SoloAPI
    participant M as 模型服务
    U->>A: 提交主题
    A->>S: 创建任务并预留预算
    S-->>A: 返回任务 ID
    loop 先生成大纲，再生成各页内容
        A->>S: 携带同一任务 ID 调用
        S->>M: 路由请求
        M-->>S: 返回内容与用量
        S-->>A: 返回内容
    end
    A->>A: 生成并校验 PPT 文件
    A->>S: 完成任务
    S->>S: 结算任务并释放剩余预留
    A-->>U: 提供下载
```

对账时，用任务 ID 核对各次调用的用量和最终扣款，另行确认用户能够下载有效文件。

## 应用与底座如何分工

| 应用负责 | SoloAPI 提供 |
| --- | --- |
| 品牌、界面和用户体验 | 工作区、应用、SoloMux 门户、用户和 API 密钥 |
| Agent 框架、提示词、工具选择和工作流编排 | 模型、工具、MCP 和外部 Agent 的统一网关 |
| 判断结果是否合格、何时交付 | 按请求结算、任务预算预留、通过 `X-SoloAPI-Task-Id` 归集用量 |
| 产品定价与客户服务 | 订单、余额、账本与运营日志 |

例如，PPT 应用先生成大纲，再生成幻灯片。应用负责验证文件能否打开，并交付给正确的用户。SoloAPI 将两次调用归入同一个任务预算。同一套系统还可以运行按请求计费的文本应用，两个应用都能复用钱包功能。

## 产品目标与验收

以下是开发验收目标。完成快速开始只能确认服务连通；`scripts/acceptance-smoke.sh` 使用测试额度和模拟供应商验证计费与对账。[示例应用](examples/reference-journeys/README.md#download-and-open-the-example) 还会验证登录用户能下载 HTML 演示文稿，并核对任务是否只扣款一次。新开发者的实际接入耗时需单独测量。

1. **30 分钟内完成首次测试交付。** 准备好可运行的 Agent 和沙箱凭据，从安装前开始计时，记录新开发者完成初始化、获取测试权益、提交任务、取回有效结果和对账的全过程。记录失败和人工干预，区分开发者实测与脚本测试。
2. **每一笔扣费都能解释。** 从测试订单或权益追溯到任务、各次调用、用量和最终账目。重放失败场景，验证重试不会重复扣费。缺失的上游成本标为未知。
3. **第二个产品无需修改核心代码。** 通过公开接口配置独立应用，验证不同应用中使用同一邮箱的用户无法越权访问其他客户的结果或消费额度。接入过程无需直接修改数据库或依赖私有示例代码。

自主迭代时，首先保护用户数据与资金，再解决首次交付中最早出现且有证据的障碍。随后验证跨产品复用、改善运营体验，最后扩展发布和搜索发现能力。详见[验收场景](AGENTS.md#reference-journeys-and-acceptance)。

## 核心架构

1. **一个核心服务**。Go 模块化单体，入口为 `cmd/server`。
2. **一个权威数据库**。PostgreSQL 保存业务与账本数据。
3. **一个网关**。`/v1/*` 统一接入模型、工具、MCP 和外部 Agent，通过 `solo-auto` 实现智能路由。
4. **一套账本**。以整数纳美元记账，1 美元等于 1,000,000,000 纳美元。通过数据库事务保障请求级和任务级结算的一致性。
5. **自主部署**。核心服务可用 Docker Compose 或独立二进制配合 PostgreSQL 运行。`internal/deploy` 可将应用发布到 Cloudflare Workers，核心服务运行无需依赖 Cloudflare。
6. **统一用户与门户**。每个工作区内置 SoloMux 门户应用，提供用量、订单、余额和 API 密钥管理，也支持自定义应用。默认工作区使用主域名，其他工作区通过 `custom_domain` 关联域名。门户和应用用户共用 `users` 表，通过 `owner` 和 `admin` 等角色管理权限。

## 本地开发

准备 Go 1.24 或更高版本、运行中的 PostgreSQL、Node.js 22、npm 和 OpenSSL。以下命令在仓库根目录的 POSIX Shell 中执行。默认开发连接使用本地数据库 `soloapi`，用户名与密码均为 `soloapi`。请先创建对应数据库和角色，或改用自己的开发库。服务启动时自动执行迁移。

### 1. 启动 Go 核心服务

首次初始化时生成并妥善保存开发密钥。已有实例须沿用原密钥。加载前检查环境文件，含特殊字符的值须按 Shell 规则加引号。

```bash
if [ ! -e .env ]; then
  (umask 077 && key=$(openssl rand -hex 32) &&
    sed "s/^MASTER_ENCRYPTION_KEY=.*/MASTER_ENCRYPTION_KEY=$key/" .env.example > .env)
fi
# 按需修改 .env 中的 DATABASE_URL，再导出环境变量。
set -a
. ./.env
set +a
go run ./cmd/server
```

### 2. 启动 Nuxt UI 控制台与 SoloMux 门户

在仓库根目录打开第二个终端。

```bash
cd web
npm ci
npm run dev
```

访问 [初始化页面](http://127.0.0.1:3000/setup)，创建所有者账号和默认工作区。

### 3. 用 CLI 验证连通性

保持前两个服务运行，在仓库根目录打开第三个终端。CLI 默认连接 `http://127.0.0.1:8080`。先检查服务健康状态和初始化状态。

```bash
go build -o soloapi ./cmd/cli
./soloapi doctor
```

调用受保护的接口前，请配置供应商和模型路由，授予应用相应权限，按需准备测试额度，并在终端中安全设置 `SOLOAPI_API_KEY`。建议使用测试供应商，真实调用可能产生费用。多媒体示例需要上游支持相应能力。

```bash
./soloapi models
./soloapi chat --model solo-auto --stream "Hello SoloAPI"
./soloapi image generate --prompt "Isometric server rack"
./soloapi audio speech --model tts-1 --input "Hello" --output out.mp3
./soloapi video create --model sora-2 --prompt "Dawn skyline"
```

CLI 还提供以下命令组。

- 账号与密钥管理 `auth {login,me,keys}`
- 产品与应用管理 `product|app {list,create,rotate-token,runtime-config}`
- 运营查询 `ops {overview,wallet,logs,providers,capabilities,workspaces,users,orders,packages,plans,subscriptions}`

## Docker Compose 部署

```bash
# 从密钥管理工具导出持久保存的 64 位十六进制密钥。
# 新实例可用 openssl rand -hex 32 生成一次。
: "${MASTER_ENCRYPTION_KEY:?Export the original or newly generated key first}"
docker compose -f deploy/docker-compose.yml up -d --build
```

默认访问 [初始化页面](http://localhost/setup)。使用 CLI 时，在对应终端执行 `export SOLOAPI_URL=http://localhost`。Compose 默认通过 80 端口提供 Web 代理。请在受控环境中完成初始化，替换开发凭据后再对外开放。

如需启用 Redis 加速，叠加 Redis override 文件并启用同名的 profile：

```bash
docker compose -f deploy/docker-compose.yml -f deploy/docker-compose.redis.yml --profile redis up -d --build
```

`soloapi-core` 只有在 `/healthz` 返回成功（该接口会探测 PostgreSQL）后才标记为健康，`soloapi-web` 等待其健康后再启动。Redis override 为 Core 设置 `REDIS_URL=redis://redis:6379/0` 并等待 `redis-cli ping`，因此仅启用 profile 不会拉起一个未被使用的 Redis。使用外部 Redis 时不要叠加 override 文件，直接设置 `REDIS_URL` 即可。

## Redis 可选加速与故障处理

单实例可以不设置 `REDIS_URL`。配置后，Redis 为多实例提供协调，相关操作的超时上限为 500 毫秒。认证与资金数据仍以 PostgreSQL 为准。

| 子系统 | 启用 Redis 后 | Redis 不可用或超时 |
| --- | --- | --- |
| 网关每分钟请求限制（`internal/gateway/ratelimit.go`） | 通过 Lua 原子执行 `INCR` 与 `EXPIRE`，在实例间共享 `soloapi:rl:v1:*` 计数 | 退回各实例本地固定窗口，数据库仍执行每日金额限制 |
| 路由与定价缓存（`internal/capability`） | 通过 `soloapi:cap:v1:epoch` 同步缓存失效 | 使用有效期 10 秒的本地缓存并查询 PostgreSQL |
| 供应商冷却（`internal/capability`） | 通过 `soloapi:cap:v1:cooldown:<id>` 同步冷却与手动重置 | 结合本地记录和 `providers.cooldown_until` |
| API 密钥、会话与撤销（`internal/auth`） | 直接查询 PostgreSQL，不缓存到 Redis | 不受影响，撤销或禁用的密钥立即失效 |
| 钱包、预留与每日限额（`internal/billing`） | 在 PostgreSQL 事务中操作 `wallets`、`wallet_holds` 与 `ledger_entries` | 仍执行 `daily_limit_nano_usd` 和可用余额限制 |

## 模型与能力

在「后台 → 供应商 → 添加供应商」选择供应商，输入一次密钥，点击「保存并探测」。已有连接点击名称即可重新探测。「关联」显示路由。停用开关会保留调用 ID 和定价。

| 连接 | 可发现的服务 |
| --- | --- |
| 模型 | 兼容接口的模型列表。Google 还会读取原生目录。百炼填写北京业务空间 ID 后可查询原生模型目录和 MCP 工具。 |
| HTTP API | 从根地址或其下的 `/openapi.json` 读取固定路径。动态路径和 Agent 使用手动配置。 |
| MCP | 填写完整服务器 URL。按 `tools/list` 逐项启用，调用时只传工具参数。 |

目录和预设不保证账号已开通服务。DeepSeek OCR 和语音合成为预设。图像、视频、语音、API 和单个 MCP 工具通过 `POST /v1/tools/{slug}/invoke` 调用。OCR 使用 multipart 文件和 purpose，其他服务按上游格式提交 JSON。异步任务返回上游任务信息。新工具默认用户价为零，上游仍可能收费，请在开放前检查定价和 App 权限。

后台和用户门户都将「模型」与「能力」分开。模型用于推理，能力包括 Tool、MCP 和 Agent。在「能力 → 添加能力」中直接填写 Tool、MCP 服务器或 Agent 的完整地址和可选 Bearer 密钥，也可选择已有供应商并填写路径。保存时在同一事务中绑定首条路由。

调用 `POST /api/v1/capabilities` 时，传入 `"upstream":{"url":"https://example.org/custom/mcp"}` 或 `"upstream":{"provider_id":"<uuid>","path":"/custom/mcp"}`。直填地址使用 HTTP(S)，不包含凭据、查询参数或片段。直填地址会创建可复用的供应商。MCP 供应商保留完整服务器地址。HTTP 供应商保存站点地址，Tool 和 Agent 的路径保存在各自路由上。可选密钥通过 `upstream.api_key` 提交并加密存储。省略 `upstream` 时可稍后绑定路由。

管理端 `/api/v1/capabilities` 和用户端 `/api/v1/portal/capabilities` 支持 `?kind=model` 和 `?kind=non_model`，省略参数时仍返回完整列表。

| 调用入口 | 上游请求 |
| --- | --- |
| `POST /v1/tools/{slug}/invoke` | 默认 POST，管理员可选 GET、PUT、PATCH 或 DELETE。GET 将扁平 JSON 对象转为查询参数，值支持字符串、数字和布尔值。 |
| `POST /v1/mcp/{slug}` | 通过 POST 发送单个 JSON-RPC 2.0 方法，转发会话和协议版本请求头，支持 JSON 和 SSE 响应。 |
| `POST /v1/agents/{slug}/invoke` | 使用应用自定义的请求体发送签名 POST。可用 `Accept: text/event-stream` 请求事件流。 |

创建 Tool 时设置 `metadata.http_method`，修改时通过 PATCH 设置 `http_method`。GET 签名使用编码后的查询字符串代替请求体，不包含开头的 `?`。原有 `/v1/capabilities/{slug}/invoke` 入口继续可用。MCP 和 Agent 事件流在 HTTP 尾部字段中返回计费信息。

## 请求结算

文本生成仅支持 `POST /v1/responses` 和 `POST /v1/chat/completions`。迁移 0018 会停用旧版 Messages 供应商和路由，保留历史记录。切换客户端前请先配置支持上述协议的上游。

同协议路由保留原生思考参数和附件。Chat 与 Responses 可转换思考强度、图片精度和文件输入。网关跳过无法表达输入的协议，所有路由均不兼容时返回 HTTP 422（`unsupported_input`）。上传文件的 ID 需要对实际处理请求的上游账号可见。可通过 `MODEL_REQUEST_MAX_BYTES` 调整 JSON 请求体上限，默认 8 MiB，包含 Base64 编码开销。

按 Token 计价的请求根据上游返回的用量结算。实际费用超过预留金额时，可使用钱包中未预留的余额补足。请求日志会记录实扣金额及限额情况。任务预算是硬上限，成功的子调用累计计入任务，完成任务时从钱包扣款。

流式响应中断时，按中断前收到的 Token 用量结算。若缺少用量，系统报错并释放预留，不扣 Token 费用。按次定价的模型流未完整结束时也会释放预留。若已发送响应头，结算错误会记录在请求日志和 HTTP 尾字段 `X-SoloAPI-Stream-Error` 中。

使用 `soloapi chat --stream` 或 `soloapi text --stream` 时，请先检查退出码，再使用输出结果。即使 HTTP 状态为 200，只要读取失败或 CLI 收到错误尾字段，命令就会返回非零退出码，并将错误写到标准错误流。已打印的内容仍保留在标准输出中。部分用量可能已经结算，请先核对请求日志再重试。

缓冲响应通过 `X-SoloAPI-Charge-Nano-USD`（整数 nano-USD）返回本次实扣金额，客户端无需查询请求日志即可展示本次请求费用。钱包无法覆盖全部应付金额时，同一响应通过 `X-SoloAPI-Undercollected-Nano-USD` 返回未收差额，请求日志同时记录两项金额。图片生成、语音合成与转写的缓冲响应返回同样的响应头。流式响应在响应头发出后才结算，因此只在请求日志中记录费用。视频任务通过任务对象的 `charge_nano_usd` 字段展示收费金额，仅在任务完成后扣款；任务完成后下载 `GET /v1/videos/{id}/content` 时，同一实扣金额通过响应头 `X-SoloAPI-Charge-Nano-USD` 返回。

任务预算的过期时间随活动顺延。每次携带 `X-SoloAPI-Task-Id` 的子调用会把预留过期时间向后推 30 分钟，不改变预留金额，因此长时间运行的智能体在持续调用期间不会丢失预算。停止调用的任务通过预留回收释放未使用预算。

已支付的会员订阅发票在同一个 PostgreSQL 事务中激活订阅、计入包含的钱包额度并创建请求配额。任一步骤失败时这些变更都不会保留，支付渠道重试同一发票的 webhook 会且只会补发一次额度与配额。已结算发票的重复投递不会再次计入额度或创建配额。

工作区通过 `billing:manage` 权限配置支付账户。能配置支付账户的工作区也会自行提供支付凭据与 webhook 密钥，因此可以为自己工作区的订单签署 webhook 事件并给钱包充值。请把 `billing:manage` 视为该工作区余额的控制权，只授予可信人员；若由平台方统一承担上游模型成本，请先将钱包充值记录与支付渠道核对，再计入收入。漏洞报告方式见 [SECURITY.md](SECURITY.md)。

## 工作空间与应用边界

生产环境按主机名或自定义域名定位工作空间，忽略开发用的 `X-SoloAPI-Workspace-Slug`。公开注册、登录和密码找回只接受当前空间的 `app_id`。控制台通过会话认证后，用 `X-SoloAPI-Admin-Workspace` 指定空间短名。空间不存在或无权访问时返回 403。具体操作仍需单独授权。

公开登录与应用运行时登录共用密码尝试次数。按工作空间、应用和规范化邮箱计数，固定 15 分钟内可尝试 5 次。成功后清零，超限后返回 HTTP 429，直到窗口到期。

持有 `billing:manage` 权限的人可以配置支付回调密钥并为本空间钱包入账。仅向可信人员授权，确认收入前应与支付机构对账。参见[安全说明](SECURITY.md)和[双应用交付与对账示例](examples/reference-journeys/README.md)。

停用非默认 App（`PATCH /api/v1/workspaces/{workspaceId}/apps/{appId}`，请求体 `{"status":"disabled"}`）会立即拒绝该 App 的网关 API 密钥与 Runtime Token（`401`），以及已有门户会话、注册、登录与密码找回（`403 app_disabled`）。已有用户、钱包、会话、请求日志与账本记录全部保留，重新启用后即可恢复访问；内置 SoloMux App 不可停用。

工作区所有者角色同时受成员修改与邀请接受保护：接受邀请不能移除最后一个所有者；授予所有者权限或修改现有所有者角色需要由当前仍具备所有者转移权限的人创建邀请。

## 退款

部分退款时，调用 `POST /api/v1/payment/orders/{orderId}/refund`，将 `amount_minor` 设为正整数，单位为订单币种的最小货币单位。例如美元订单传 `200` 表示退 2 美元。**新申请省略金额或传 0 会退还全部剩余可退金额。** 负数返回 HTTP 400。重试时请沿用原 `Idempotency-Key` 和金额。同一键改传不同的正数金额会返回 HTTP 409，请先核对原退款记录再决定是否发起新退款。

如果 Stripe 返回退款成功，但金额或币种与申请不符，SoloAPI 会保留待确认状态（HTTP 202），钱包余额不变。请先在 Stripe 核对原退款，再用 SoloAPI 退款 ID 调用 `POST /api/v1/payment/refunds/{refundId}/reconcile`。金额或币种不符的单笔退款回调也无法完成结算。差异未查清前，请勿另发退款。


## 为一个模型供应商配置多把密钥

进入 **Admin → Providers**，编辑供应商，添加带名称的上游密钥并保存。更换时可在同一次编辑中添加新密钥，并为旧密钥选择 **Remove on save**。模型和路由继续使用原供应商配置。

SoloAPI 加密保存密钥，并在可用密钥间轮换。遇到凭据拒绝或上游限流时，先尝试同一供应商的其他密钥，再切换供应商路由。如果上游返回 `Retry-After`，受限密钥会按其指示冷却。切换发生在向客户端发送响应之前，成功请求只计费一次。

供应商 API 创建时接受 `credentials`，更新时接受 `add_credentials` 和 `remove_credential_ids`。响应只返回有效凭据的名称与 ID。旧版单密钥配置仍可使用。

## 多个供应商共用一个公开模型 ID

在 **Admin → Providers** 中，将不同供应商的模型导入同一模型池。每条路由可以使用各自的上游模型 ID，客户端始终以模型池的公开 ID 作为 `model`。在 **Admin → Router** 中，可按供应商优先级、配置的最低采购成本、较低实测延迟或权重分配请求。

系统跳过仍在冷却的密钥。若供应商明确拒绝某把密钥访问指定模型，网关会先尝试当前路由的其他可用密钥，再切换路由。该拒绝仅暂时影响对应密钥与路由组合。所有切换均发生在响应开始前。

## 每日限额、升级与恢复

API 密钥每日限额按预留发生时的 UTC 日期计算，包括进行中的预留和实际扣款。无法预留时返回 HTTP 402 和 `daily_limit_exceeded`。上报用量超出预留时，实扣金额受该密钥剩余额度约束，并保留其他预留。创建任务的密钥会预留完整任务预算。受限密钥只能使用由自己创建的任务。

### 数据库升级

从 `migrations/0001_init.sql` 到 `0017_deployment_runtime_tokens.sql` 的迁移采用增量、幂等设计。`cmd/server` 启动时通过 `db.Migrate` 自动执行。升级生产环境前，先使用 `deploy/backup.sh` 备份 PostgreSQL。

### 后台恢复与分析对账

1. **过期预留**。`internal/billing` 在启动时及此后每分钟检查一次，结算已记录的请求或任务费用，或释放过期预留和额度。
2. **异步视频与订单过期**。`internal/gateway` 和 `internal/payment` 在重启后核对未完成的 `/v1/videos` 任务，并自动关闭过期的 `pending` 结账订单。
3. **请求日志与采集保留**。`internal/analytics` 在队列饱和时同步写入 `request_logs`，或回退到 `request_log_outbox`。后台每 2 秒及正常关闭时处理待写记录。脱敏会话采集默认关闭（`session_capture_enabled = false`），开启后记录到期会定期清理。
4. **按小时重建汇总**。手动或定时调用 `POST /api/v1/analytics/rollups/rebuild`，可按 `workspace_id`、`from`、`to` 限定范围。系统从 `request_logs` 幂等重建 `usage_hourly_rollups`，并与 `ledger_entries` 核对总额。
5. **缺失上游成本（`cost_known`）**。计费请求未配置采购价时，`request_logs.cost_known`（及 `video_jobs.cost_known`）为 `false`，此时记录的 0 成本表示「未知」而非免费。`GET /api/v1/request-logs` 汇总与 `/api/v1/analytics/overview` 返回 `unknown_cost_requests` 与 `cost_complete`，小时汇总按分桶累计 `unknown_cost_requests`；管理台将这些请求的成本与毛利显示为「未知」，不再呈现 100% 毛利。
6. **部署运行时令牌（`internal/deploy`）**。每次 Cloudflare Workers 部署都会保存其所上传版本绑定令牌的哈希（`app_deployments.runtime_token_hash`）。只有新版本验证为线上版本后，应用接受的 Runtime Token 才会切换，因此进行中、失败或冲突的部署不会影响线上应用；验证通过的回滚会恢复被重新激活版本的令牌。激活发生在验证之前：如果验证读取失败，系统会重试读取；仍然失败时重新激活此前线上版本，使远端 Worker 与仍在使用的令牌保持一致，再以可重试的提示结束本次部署或回滚。在写入进行中的部署记录后，部署或回滚会在不受客户端请求取消影响的有界上下文中继续执行，因此客户端在激活阶段断开也会完成并记录最终状态，不会留下阻塞后续操作的记录。`0017` 之前创建的部署没有保存哈希，回滚时保持当前令牌不变，重新部署即可轮换。因进程崩溃或最终状态写入失败而停留在 `running` 或 `rolling_back` 的部署/回滚记录，在其最后更新时间超过有界操作窗口（5 分钟加 1 分钟余量）后会被回收：服务器启动时以及该应用下一次部署或回滚前，过期的 `running` 记录转为 `failed`，过期的 `rolling_back` 记录恢复为 `rolled_back`，并更新错误信息提示重试。窗口内更新过的记录不会被改动，因此并发操作仍会返回 `409 deployment_in_progress`。如果被中断的操作已经记录了某个 Worker 版本，回收前会先读取远端当前激活版本：若 Cloudflare 已经在提供该版本，Core 会重新激活此前记录的活跃版本，使远端 Worker 继续与仍被接受的 Runtime Token 保持一致，并在记录中写明恢复结果（若没有此前的活跃版本或恢复失败，则注明远端版本未经验证）；若远端提供的是其他版本或读取失败，则只完成本地记录的状态收敛。

## 完整验证

验收脚本会删除整个 `public` 模式。请使用名为 `soloapi_smoke` 的独立一次性数据库。如需使用其他一次性数据库，请在设置 `SMOKE_DATABASE_URL` 的同时，将 `SMOKE_EXPECTED_DATABASE` 设为准确的库名。脚本在删除前核对实际连接的库名，请另行确认主机地址。重置失败或任一验收项未通过时，脚本返回非零退出码。

**仅使用可清空的独立测试数据库。** [浏览器测试](scripts/test-browser-e2e.mjs) 会级联清空数据表。请为以下示例单独创建空库 `soloapi_test`，安装 `psql` 和 Chrome 或 Chromium，必要时设置 `PLAYWRIGHT_CHROME_PATH`。确认集成测试实际执行并记录跳过项。浏览器测试覆盖初始化、导航和部分隔离场景。下面的验收脚本使用测试额度检查结算。

```bash
go version
gofmt -l .
go vet ./...
go install honnef.co/go/tools/cmd/staticcheck@2025.1.1
$(go env GOPATH)/bin/staticcheck ./...
TEST_DATABASE_URL="postgres://soloapi:soloapi@127.0.0.1:5432/soloapi_test?sslmode=disable" go test -race -p 1 -count=1 ./...
SMOKE_DATABASE_URL="postgres://soloapi:soloapi@127.0.0.1:5432/soloapi_smoke?sslmode=disable" ./scripts/acceptance-smoke.sh
cd web
npm ci
npm run typecheck
npm run generate
TEST_DATABASE_URL="postgres://soloapi:soloapi@127.0.0.1:5432/soloapi_test?sslmode=disable" npm run test:e2e
```

`scripts/acceptance-smoke.sh` 会重置 `SMOKE_DATABASE_URL` 的 `public` schema，启动 mock 上游，走完首次交付链路：初始化、供应商、模型计价、路由、网关 Key、充值、一次缓冲调用，再建一个 TTL 为 2 秒的任务并发出两次子调用。以下任一项不成立即失败：响应头 `X-SoloAPI-Charge-Nano-USD` 与实际结算一致、每一步只扣款一次、2 秒 TTL 过后第二次子调用仍成功、`ENV=prod` 下忽略 `X-SoloAPI-Workspace-Slug`、注册时拒绝其他工作区的 `app_id`、钱包余额等于账本求和且 `reserved` 等于活跃 hold 之和。依赖 `go`、`psql`、`python3`、`curl`、`openssl`，约 20 秒，成功时输出 `RESULT: all acceptance checks passed`，并作为 CI 的 `smoke` job 运行。

## 许可协议

本版本采用 [MITNC-1.0](LICENSE)（`LicenseRef-MITNC-1.0`），适用第 2 条的排除限制。此前已按 [Apache 2.0](LICENSES/Apache-2.0.txt) 发布的版本及贡献保留原许可。第三方依赖沿用各自的许可证。
