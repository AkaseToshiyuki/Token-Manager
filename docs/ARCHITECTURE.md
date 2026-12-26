# TokenManager 系统架构

状态：规划基线
日期：2026-08-16

## 1. 架构结论

V1 采用模块化单体，而不是微服务：

- 一个 Go 进程同时承载管理 API、兼容 API、调度器、健康探测、统计聚合和告警任务。
- React + TypeScript 管理前端编译为静态资源并嵌入二进制。
- SQLite WAL 作为单节点默认数据层；运行中的 HTTP/SSE 请求保存在进程内有界队列。
- 后端通过 Provider Adapter 接入 llama.cpp、vLLM 和通用 OpenAI-compatible 服务。
- 外部协议先转换为统一内部对象，再路由到后端；协议层不直接依赖具体后端。
- V1 明确限定为一个 TokenManager 实例。需要多实例时迁移 PostgreSQL，并增加共享限额、调度租约和 leader 选举。

选择该形态的原因是：流式连接本身不能在进程重启后恢复，先引入 Redis 持久队列不会提供真正的请求恢复，却会显著提高本地部署复杂度。

## 2. 推荐技术基线

| 层 | 选择 | 说明 |
|---|---|---|
| 后端 | Go，标准 net/http 加轻量路由 | 适合长连接、SSE、取消传播、低资源单二进制部署 |
| 前端 | React、TypeScript、Vite | 管理型 SPA；构建产物嵌入 Go |
| 数据 | SQLite WAL、显式 SQL migration | 单实例零依赖；关键结算使用短事务，指标批量写入 |
| 密码 | Argon2id | 管理员密码散列 |
| API Key | CSPRNG secret + HMAC-SHA-256 digest + AES-256-GCM envelope | 摘要用于高 QPS 定长校验；加密封存用于 Owner 按需查看，两把派生密钥均不进数据库 |
| 配置 | YAML + 环境变量覆盖 | 静态监听/路径放文件；动态业务配置放数据库 |
| 可观测性 | JSON 日志、Prometheus、可选 OpenTelemetry | 面板使用内置聚合；同时便于接入现有监控 |
| 部署 | 单二进制、install/start/stop 脚本、systemd | 保证 localhost 指向宿主机；容器部署作为附加模式 |

具体依赖版本在工程初始化阶段按当时稳定版本固定到 lockfile/go.mod，不在规划文档里写漂移版本号。

## 3. 系统上下文

    Agent / Chatbot / SDK
       | OpenAI Bearer 或 Claude x-api-key
       v
    +-----------------------------------------------+
    | TokenManager                                  |
    |                                               |
    | Listeners -> Protocol -> Auth -> Router       |
    |                     |          |              |
    |                     v          v              |
    |                 Metering   Scheduler/Queue    |
    |                                  |            |
    | Admin UI/API -> Catalog/Rules    v            |
    | Health/Alerts <- Provider Adapters/Proxy      |
    +--------------------------+--------------------+
                               |
                 +-------------+-------------+
                 |                           |
             llama.cpp                    vLLM
             localhost/内网               localhost/内网

管理面和推理面是两个安全域：

- 管理域使用管理员会话 Cookie，不接受 API Key。
- 推理域使用 API Key，不接受管理员 Cookie。
- 两者即使共享进程，也使用独立 middleware、路由树、CORS 和限速配置。

## 4. 监听器

监听器由配置文件声明，可以独立地址/端口，也可以共享地址后按路径分流。

| Listener | 默认值 | 路由 |
|---|---|---|
| admin | 127.0.0.1:9090 | /、/api/admin/v1、/healthz、/readyz |
| openai | 127.0.0.1:9091 | /v1/models、/v1/chat/completions |
| anthropic | 127.0.0.1:9092 | /v1/messages |
| 后端原生 metrics | 推理端口，API Key 及显式准入的后端 | /metrics |
| 网关自身 metrics（规划） | 与 admin 共用且限制来源 | /metrics |

`GET /api/admin/v1/server-info`（0.2.6 起）是公开探针级别的版本端点：与 healthz/readyz 一样无需管理会话，只返回 `{"version": "…"}` 一个字段。版本号的单一数据源是 `internal/version` 的 `version.Version` 常量，`--version` 输出、server-info 与管理面板角标均引用它；发布新版本只需修改该常量。

三个端口都可以由安装脚本指定，管理员监听只允许回环地址。推理监听默认同样只对网关本机开放；用户可显式设置推理监听地址，已有显式配置不会被迁移。远程调用优先通过同机 TLS 反向代理；原生推理 HTTP 直连需要另行保护传输。管理页只展示原生监听信息，不把远程 TLS 代理地址当作已知事实。

## 5. 模块边界

建议 Go 包保持以下职责：

| 模块 | 职责 |
|---|---|
| bootstrap | 数据库初始化状态、一次性 setup token、首位 Owner |
| admin | 管理 API、会话、配置操作、审计 |
| auth | API Key 凭证、ACL、scope、优先级、限额 |
| catalog | Backend、PhysicalModel、LogicalModel、CapabilitySet |
| provider | llama.cpp、vLLM、通用兼容适配器 |
| protocol | OpenAI/Claude 与内部格式双向转换、SSE 编解码 |
| router | 规则校验、逻辑模型解析、候选后端过滤、路由试算 |
| scheduler | 中央优先队列、公平性、容量租约、压力评分 |
| proxy | 上游 HTTP、流转发、取消、超时、有限重试 |
| health | 主动检查、被动观测、状态机、熔断、能力发现 |
| metering | 逻辑请求、后端尝试、Token、TTFT、TPS、聚合 |
| billing | 价格版本、额度预占、账本、调整和账单 |
| alerts | 规则、incident、SMTP outbox、去重、冷却和恢复 |
| store | SQLite transaction、migration、备份与存储接口 |
| telemetry | 日志、指标、追踪和统一脱敏 |

依赖方向必须保持：

    protocol -> canonical model <- provider
                        |
          router -> scheduler -> proxy
                        |
                metering/billing

核心内部类型：

- CanonicalRequest：协议无关的模型、消息内容块、工具、采样参数、deadline。
- CanonicalChunk：文本增量、工具增量、usage、结束原因或流错误。
- CanonicalUsage：输入、输出、总 Token、来源、精确度。
- CapabilitySet：chat、stream、tools、json、vision、embedding 等能力与证据。
- RouteDecision：匹配规则、候选、排除原因、最终目标和评分快照。
- BackendAttempt：一次物理调用的时序、资源消耗和结果。

## 6. 核心请求流程

    1. Listener 解析协议并生成 request_id
    2. 鉴权 API Key，读取 scope、模型 ACL、优先级和限额
    3. 严格校验请求，转换为 CanonicalRequest
    4. 解析 LogicalModel，评估声明式路由规则
    5. 估算 input tokens 和工作量，预占并发/额度
    6. 进入该逻辑模型池的中央优先队列
    7. 有容量时实时过滤候选并计算预测完成时间
    8. 获取后端容量租约，建立上游请求
    9. CanonicalChunk 边读边转为调用方协议并立刻 flush
    10. 客户端取消时传播 context cancellation
    11. 原子完成 usage、费率快照、ledger 和额度结算
    12. 异步更新聚合、健康信号、告警和审计

不得在完成鉴权和模型 ACL 前读取超大请求体；Listener 应配置请求体上限、header 上限和慢客户端超时。

## 7. 模型目录与能力

### 7.1 数据关系

    Backend 1 --- N PhysicalModel
    LogicalModel N --- N PhysicalModel（通过 RouteTarget）
    ApiKey N --- N LogicalModel（通过 ModelGrant）

- Backend 表示一个 base URL、Provider 类型和凭据。
- PhysicalModel 是该地址发现的上游 model id。
- LogicalModel 是对客户端稳定的公共名称。
- RouteTarget 保存权重、硬并发、标签、手工能力覆盖和启停状态。

### 7.2 发现流程

1. 管理员保存后端前先做 URL 安全校验和连接测试。
2. 自动模式使用响应特征、健康/版本/指标内容判断 provider 类型。
3. 调用 /v1/models 建立物理模型清单。
4. 对可安全检测的端点进行能力探测。
5. 保存每项能力的值、证据来源、置信度和最后验证时间。
6. 管理员手工覆盖优先级最高，并在 UI 中明显标记。

能力值使用 supported、unsupported、unknown 三态。不能只凭模型名称猜测上下文长度、视觉、工具调用或 JSON 能力。

### 7.3 探测适配

| 信号 | llama.cpp | vLLM | 回退 |
|---|---|---|---|
| 健康 | /health 或 /v1/health | /health | TCP/HTTP 与真实请求被动信号 |
| 模型 | /v1/models | /v1/models | 管理员手工填写 |
| 压力 | /metrics、/slots | /metrics、/load | TokenManager inflight、queue、TTFT EWMA |
| 能力 | 模型元数据、端点、受控探测 | 模型元数据、端点、受控探测 | unknown + 手工覆盖 |

探测请求不包含用户数据。可能产生计算开销的合成推理默认低频、最多一个输出 Token，并可被管理员禁用。

## 8. 健康状态与熔断

健康状态按 Backend + PhysicalModel 维护：

- unknown：尚无足够证据。
- healthy：可接收新请求。
- degraded：仍服务，但调度分数受惩罚。
- unhealthy：不接收业务请求。
- draining：管理员主动下线，不接新请求但等待已有请求结束。
- disabled：完全停用。

状态信号包括主动探测、连续连接失败、429/5xx、断流、TTFT、TPS、等待请求、槽位/KV 压力。状态转换使用连续失败阈值、恢复阈值、冷却和随机抖动。

熔断状态为 closed、open、half-open。半开阶段只允许少量探测流量，防止恢复瞬间再次压垮后端。

默认探测周期建议从以下值起步，并在配置中开放：

- 健康：5 秒，带 jitter。
- 压力指标：10 秒。
- 模型发现：60 秒及管理员手工刷新。
- 告警：连续 3 次失败才打开 incident，连续 2 次成功才恢复。

这些值必须经实际后端负载测试校准。

## 9. 路由规则

规则是有顺序、可验证的声明式对象，不允许执行任意脚本。

匹配条件：

- logical_model、模型标签。
- API protocol 和 endpoint。
- API Key id 或 Key 标签。
- 所需 capability。
- 估算输入 Token/上下文范围。

动作：

- 目标 RouteTarget 池和物理 model id。
- 策略：least_predicted_finish、least_inflight、weighted_round_robin、consistent_hash。
- 最大排队时间、上游超时、首 Token 前最大重试次数。
- 标签包含/排除、会话或前缀亲和。

首个匹配规则生效；没有可用默认路由时拒绝请求。保存规则时执行静态校验，并提供 route explain/试算接口，逐项展示候选和排除原因。

## 10. 中央优先队列

请求应留在逻辑模型池队列，直到后端真正有容量；不能入队时就绑定某个后端。

- 建立 11 个优先级通道，0 最高、10 最低。
- 有效优先级由 Key 的入队快照和等待老化计算。
- 同一优先级内按 API Key 使用 Deficit Round Robin，避免一个 Key 独占。
- 已开始推理的请求不抢占。
- 每 Key 设置最大并发、RPM/TPM、日/月 Token 或金额上限。
- 每模型池限制排队请求数、估算 Token 工作量和最长等待时间。
- 队列满返回 429 + Retry-After；所有后端不可用返回 503 + Retry-After。
- 客户端在排队时断开，立即删除请求并释放预占。

工作量初估：

    estimated_work =
      estimated_input_tokens / backend_prefill_tps
      + expected_output_tokens / backend_decode_tps

expected_output_tokens 使用请求上限与该逻辑模型历史输出分位数中的较合理值，避免客户端给出极大 max_tokens 时永久占用容量。估算只用于调度，最终计费使用实际 Token。

## 11. 压力均衡

候选过滤为硬条件：

- 已启用且未熔断。
- 提供请求所需物理模型。
- 支持请求能力。
- 未达硬并发上限。
- 符合路由标签和管理员规则。

默认策略是最小预测完成时间：

    predicted_delay =
      ewma_ttft
      + estimated_remaining_inflight_work / effective_capacity
      + engine_pressure_penalty
      + recent_error_penalty

    score = predicted_delay / configured_weight

选择 score 最低的后端，同分加入轻微随机抖动以避免惊群。历史不足时退化为加权轮询。

有效容量依据硬并发上限、近期 TTFT、错误率、输出 TPS、上游 running/waiting、槽位和 KV cache 变化。动态容量只能低于管理员硬上限，并采用 AIMD：稳定时缓慢增加，异常时快速降低。

consistent_hash 仅用于明确需要前缀缓存/会话亲和的模型池；目标故障时必须回退健康节点。

## 12. 协议适配

### 12.1 OpenAI

- Authorization: Bearer 映射为内部 principal。
- /v1/models 只返回该 Key 有权访问的逻辑模型。
- /v1/chat/completions 映射消息、工具、采样、结束原因、usage 和 SSE chunk。
- 未知/不支持字段按严格模式返回 400；不得静默忽略会改变语义的字段。

### 12.2 Claude

- x-api-key 映射为同一内部 principal。
- 校验 anthropic-version；版本支持范围由兼容测试锁定。
- /v1/messages 映射 system、typed content blocks、tools、tool choice、stop reason 和 usage。
- SSE 由 CanonicalChunk 生成 Claude 事件顺序，任何上游错误按是否已发送首事件决定响应方式。

### 12.3 能力保护

reasoning/thinking、logprobs、工具、多模态、JSON schema 等只有 CapabilitySet 明确支持时才能路由。无法无损翻译时应解释不兼容字段，而不是降级为普通文本。

## 13. 失败与重试语义

| 场景 | 行为 |
|---|---|
| 连接失败、首部前断开、连接超时或只有开场标记的流中断 | 执行期限内可改投同一路由的另一健康后端 |
| 上游 429 | 作为饱和信号，有合格备用后端时允许改投一次 |
| 上游 5xx | 首 Token 前最多重试一次其他后端并更新熔断 |
| 普通上游 4xx | 不重试，映射为调用协议错误 |
| 已发送 Token 后断流 | 不透明重试，防止内容重复或拼接；记录 partial |
| 未知逻辑模型 | 404 |
| 无模型权限 | 默认 404 以减少模型枚举，也可配置为 403 |
| 客户端取消 | 取消上游、释放容量、结算已交付 Token |
| 网关关闭 | 停止接单，限时 drain，超时后取消 |
| 计量存储不可用 | 付费模式 fail closed；非计费开发模式可配置 fail open |

Chat、Messages、Responses 共用故障切换策略。双后端场景先暂存最多 8 个空开场事件，共计最多 32 KiB。首个正文、推理、工具片段、终止信号或有效用量到达时按序放行，缓冲达到上限也立即放行。vLLM 空开场事件附带的零输出进度样本随开场暂存。仅开场后断开时丢弃开场事件。客户端取消、写入失败、明确的输入错误或已放行的流均禁止重放。

复用本次请求已解析的历史与媒体，在内存中为备用后端重新编码。失败后释放原租约，排除同一 Backend 的所有目标。备用容量不足时使用原优先队列，最长等待 120 秒，并受配置排队期限和剩余执行期限约束。流式等待每 5 秒或更短间隔发送 SSE 注释。重新校验授权及路由后派发，会话亲和随新实例更新。网关不保存跨请求对话或复制 KV 缓存。

每次透明重试新增 BackendAttempt。只有一个 LogicalRequest 能生成一条客户端计费结算，防止重复收费。

## 14. 鉴权与首登

初始化状态机：

    UNINITIALIZED -> INITIALIZING -> ACTIVE

- 安装生成至少 256 bit setup token，只显示一次或保存到 0600 文件。
- 创建 Owner 时必须同时提供 token；数据库事务和唯一约束保证只能有一个初始 Owner。
- 成功后销毁 token，setup API 返回 404/410。
- 不提供默认用户或密码；密码至少 8 个字符，可使用纯数字并用 Argon2id。
- 管理会话随机令牌只存摘要，Cookie 使用 HttpOnly、SameSite=Strict，TLS 下 Secure，写请求校验 CSRF。
- 登录具有限速、指数退避和短期锁定；最后一个 Owner 不能删除或降级。
- 本机 CLI 提供管理员恢复，恢复后撤销全部旧会话。

API Key 签发格式（0.2.14）

    <prefix>_<public-id>_<random-secret>

- Owner 在系统设置中管理前缀，部署默认值为 `xulabtokenplan`，允许 1 至 32 个 ASCII 字母、数字或下划线。仅新建及轮换使用新前缀。
- 新格式的两段随机材料分别为 12 字节和 32 字节，使用无填充大写 Base32。数据库内部 public id 仍用原有的 16 位编码。前缀与当前凭据同事务保存，历史账单快照不变。已有 `tm_live_` 旧格式按原规则认证和查看，轮换重叠期内两代凭据分别校验。

- 创建和轮换响应返回新 Key；Owner 可对未撤销 Key 执行显式、受审计的查看操作。
- public id 定位，secret 通过数据库外 pepper 做 HMAC-SHA-256 常量时间校验。可查看的 raw key 用独立域派生密钥和 AES-256-GCM 封存，AAD 绑定 Key、credential 和 public id。
- 列表和普通 GET 仅返回显示前缀；查看必须使用受 CSRF 保护的 POST，响应 `no-store`，且撤销后不允许查看。
- 支持凭证轮换短暂重叠、即时撤销、过期、scope、模型 ACL、优先级和限额。
- 撤销缓存传播目标不超过 1 秒，V1 单实例可直接失效内存缓存。

## 15. 数据与计费

### 15.1 主要实体

| 领域 | 实体 |
|---|---|
| 管理 | admins、admin_sessions、audit_logs、system_state |
| 模型 | backends、physical_models、logical_models、route_targets、route_rules |
| Key | api_keys、api_key_credentials、model_grants、api_key_limits |
| 请求 | logical_requests、backend_attempts、usage_records |
| 聚合 | metric_samples、usage_rollups_1m、usage_rollups_1h、usage_rollups_1d |
| 计费 | pricing_plans、pricing_versions、pricing_rates、price_assignments、billing_ledger、adjustments、invoices、invoice_items |
| 告警 | alert_rules、incidents、notification_channels、notification_outbox、notification_attempts |

### 15.2 写入策略

- LogicalRequest、usage 和 ledger 的最终结算在一个短事务内完成，并以 request_id 唯一约束保证幂等。
- BackendAttempt 记录所有实际资源消耗，包括失败和重试。
- 终态写入同步更新 1m/1h/1d 统计桶，查询组合整桶和边界明细。
- 原始统计保留期可配置；账本、账单和审计默认不自动删除。
- 所有时间使用 UTC，管理面按设置时区显示。
- SQLite 启用 WAL、busy timeout、外键和定期 checkpoint；写操作集中管理，避免任意 goroutine 长事务。

### 15.3 金额

- 费率以每 Token 纳单位表示（1000 纳单位 = 1 微单位），输入与输出分开定价。
- 数据库使用整数微单位或定点十进制，明确舍入规则。
- 请求接收时绑定价格版本；结算时保存费率快照。
- 调价创建新版本，绝不 UPDATE 历史价格。
- 正式账单仅能追加 adjustment 或作废。

定价整数单位、Key 时段绑定、LogicalModel 覆盖费率、half-up 舍入和账本原子性详见 [定价与账单契约](BILLING_CONTRACT.md)。
- 额度在入队前按最大可能费用预占，完成后按实际释放差额，避免并发超额。

## 16. 指标与面板

每个请求记录：

- Key、协议、端点、逻辑模型、后端、物理模型。
- accepted、queued、dispatched、first_token、completed 时间。
- input/output/total Token 及来源。
- 排队时间、TTFT、总时长、output TPS。
- attempt 数、状态、HTTP 结果和标准化错误。

后端面板至少展示：

- 当前健康、熔断、running、waiting、容量和队列。
- 选定范围内 input/output Token、请求数、成功率、429、5xx、断流。
- 平均与 P50/P95 TTFT、output TPS。
- healthy/degraded/unhealthy 时间占比。
- 指标更新时间和来源，防止把过期值当实时值。

TokenManager 自身暴露存活、就绪和 Prometheus 指标；Prometheus 端点不得暴露 Key 标签等高基数或敏感字段。

## 17. 告警与邮件

告警生命周期：

    signal -> pending -> open -> acknowledged -> resolved
                       |
                       v
                 durable outbox -> SMTP attempts

- 阈值带持续时间、恢复阈值、冷却和去重。
- 同资源同类型只维护一个活动 incident，发送首发、受控提醒和恢复通知。
- SMTP 通过持久化 outbox 异步发送，失败指数退避，不阻塞代理或探测。
- SMTP secret 加密保存，主密钥位于数据库外。
- 邮件不含 Prompt、响应、完整 API Key、SMTP secret 或带凭据 URL。
- 面板始终显示 incident 与投递失败，避免邮件系统故障掩盖原故障。

## 18. Web 管理面板

| 页面 | 核心内容 |
|---|---|
| 首次设置 | setup token、Owner 用户名/密码、成功后建立管理会话并进入总览 |
| 总览 | 后端健康、容量、队列、请求/Token、TPS、告警 |
| 后端 | 地址、Provider、凭据、连接测试、模型发现、状态历史 |
| 模型与路由 | 逻辑模型、能力、target、权重、规则、route explain |
| API Key | 创建/显式按需查看、轮换、撤销、ACL、优先级、限额 |
| 用量 | 按 Key/模型/后端/时间筛选，精确度与导出 |
| 定价与账单 | 价格版本、Key 绑定、额度、账本、Web/CSV 账单 |
| 告警 | 规则、incident、确认、SMTP 测试与投递记录 |
| 系统 | 监听提示、保留期、备份、审计、版本 |

总览的性能监测按卡片可用宽度排列七项指标，区分总输出速度（10 秒均值）与单流均值。窄卡片缩写大数时保留精确值。旧网关可省略总速率字段，已返回的速率与历史序列必须通过校验，异常快照保留上次有效值。队列调整成功后，早先发出的轮询不得覆盖新顺序。

在途与排队按快照中的 ID 批量读取名称，只显示有效 Key 和未归档逻辑模型的名称。路由槽位按已观测到的目标统计，同一目标跨修订只计算最新一代容量，在途数累加所有未结束的租约。

API Key 页按协议展示并允许复制 Base URL。OpenAI 带 `/v1`，Claude 使用监听根地址。复制仅涉及地址，不附加凭据，不探测推理端口。

所有危险操作要求明确确认；删除能禁用/归档时优先使用可恢复方式。

## 19. 部署设计

规划脚本：

- scripts/install.sh：检查架构和依赖、选择安装目录/数据目录/管理端口/绑定地址，生成主密钥和 setup token。
- scripts/start.sh、stop.sh、status.sh：手工运行模式。
- deploy/systemd/tokenmanager.service：安装器根据选择复制并启用。
- scripts/backup.sh、restore.sh：一致性备份与显式恢复。

交互流程：

1. 显示将写入的明确路径和端口。
2. 检查端口、目录权限和现有安装，不静默覆盖。
3. 询问是否安装 systemd 自动启动。
4. 若选择是，确认 sudo、安装 unit、daemon-reload、enable、start。
5. 若选择否，保留手工脚本并打印启动命令。
6. 打印管理地址和一次性 setup token；不写 shell history。

默认优先单二进制宿主机部署，因为用户登记 localhost:8000 时应自然指向宿主机。如果提供容器模式，文档必须解释容器内 localhost 不等于宿主机，并要求 host network 或显式 host gateway。

systemd unit 应使用专用低权限用户、明确 WorkingDirectory、0600 密钥、Restart=on-failure、合理文件描述符上限和基础沙箱加固。

## 20. 数据库升级边界

SQLite 版本只支持单 TokenManager 进程。满足以下任一条件时进入 PostgreSQL 迁移里程碑：

- 需要两个及以上网关实例。
- 压测证明指标写入影响代理 SLO。
- 需要跨实例全局 Key 限额、调度或告警唯一执行。
- 内部账单升级为有外部财务约束的正式结算系统。

迁移时保留 repository/store 接口，但不为了理论可移植性牺牲 V1 的事务正确性。实时 HTTP 请求仍不进入普通持久消息队列；多实例调度需要容量租约和一致的全局限额设计。

## 21. 上游依据

规划已按 2026-08-16 可访问的官方资料核对：

- llama.cpp server 文档：https://github.com/ggml-org/llama.cpp/blob/master/tools/server/README.md
- vLLM Online Serving：https://docs.vllm.ai/en/latest/serving/openai_compatible_server/
- vLLM Per-Request Metrics：https://docs.vllm.ai/en/latest/features/per_request_metrics/
- Claude Messages API：https://platform.claude.com/docs/en/api/messages
- Claude Streaming：https://platform.claude.com/docs/en/build-with-claude/streaming
- OpenAI Chat API：https://developers.openai.com/api/reference/resources/chat

上游兼容行为会演进，因此实现阶段必须通过 provider contract tests 固定已验证版本与字段，不能只依赖文档描述。

### 路由目标的自动并发

新目标默认自动并发，模型发现定期刷新容量，推理请求使用目录快照。vLLM 读取同一服务 /metrics 的 cache_config_info 标签 kv_cache_max_concurrency（每个 DP 引擎的满长 KV 估算），采用最小引擎值向下取整。管理页注明 KV 估算。生产环境无需开放配置接口。并发框填入整数时使用手动值，清空后恢复自动估算。物理目录返回 detected_concurrency，使用与调度相同的服务端时钟和来源校验，0 表示无有效样本。llama.cpp 使用单模型 /props 的 total_slots。SGLang 读取单模型服务的运行容量。显式选择 LM Studio 时读取 /api/v1/models 已加载实例的 config.parallel 和 context_length；显式选择 Ollama 时读取 /api/ps 已加载模型的 context_length。通用 OpenAI 目录仍只需 /v1/models。
容量缺失、过期或模型身份含混时，自动路由取 1；单目标上限 1024。升级时将自动并发功能引入前最后保存、上限为 1 的未归档逻辑模型目标切换为自动。同一逻辑模型只递增一次修订号。较高的旧上限及自动并发引入后保存的手动值继续有效。管理员可清空单个并发输入，或在编辑模型池时将所有已选目标切到自动。手动目标保持原限制。别名共享同一物理模型时，自动调度计入该物理模型已经在途的请求。API Key 自身的并发配额独立执行。

模型与路由页按健康或降级、熔断关闭的已启用后端统计当前可用模型实例，以后端和上游模型 ID 的组合计数，并按上游 ID 汇总模型种类。完整发现快照中消失的实例和归档后端的实例直接删除，同时清理目标，历史请求和计费引用独立于活动目录。探测失败不改变目录。编辑器仅列出可用实例和已绑定的临时离线目标。

### 审计查询

Owner 可在审计日志按结果筛选，按递增记录 ID 倒序翻页，每页 50 条。读取只返回时间、操作、结果、操作人和资源标识。筛选及翻页不改写原始日志。

### 推理失败与后端熔断

已派发的连接失败或 HTTP 5xx 向同一后端修订的健康状态机提交硬失败，429 提交过载。失败累积和主动探测共用阈值、冷却和恢复流程。转发中的客户端断开或写入失败不产生后端健康事件。被动信号仅作用于关闭状态的熔断器，保留主动探测时间。

### API Key 暂停与恢复

Owner 可暂停或恢复一把尚未撤销的 Key。暂停从事务提交后拒绝新的认证；此前已接收的请求按原用量结算。暂停与恢复都保留凭据、有效期、授权和账务历史，使用管理会话、CSRF 和修订号写入审计。恢复后仍执行到期及轮换有效期检查。

### 系统设置

系统设置展示实际监听的推理端口。Owner 可以修改进程共享等待队列的请求上限及估算工作量上限。每次保存按修订号比较，先落库并写审计再通知调度器；重启加载最新设置，缩小上限仅限制新入队请求。

### 逻辑模型规则与试算

逻辑模型的 rules 数组按顺序匹配 Key ID、协议、端点和请求估算 Token 范围。首条匹配规则把已授权、健康的候选限制在 target_ids，未匹配时沿用原池，命中后池内无可用目标则返回模型不可用。候选内继续使用现有加权调度和并发限制。模型 PATCH 与规则一同受修订号保护。Owner 可用指定 Key、端点和估算 Token 试算资格，试算仅读取目录。规则还可匹配 Key 分组与请求能力，并按目标标签、目标能力和物理 ID 的交集选择候选。

### 0.2.0 的配置和账务行为

- 路由沿用 Key 分组的稳定 ID 作为 Key 标签。规则可匹配请求所需的流式或工具能力，可按目标标签和目标能力限制候选。管理员可以覆盖单个目标的能力证据。试算读取同一 Key 分组并使用同一筛选器。
- 健康告警允许 Owner 配置连续异常、恢复次数、持续时间和重开冷却。规则与观察进度持久化；停用后端直接关闭活动事件。
- 每个 Key 可按币种设置自然月金额上限。推理准入、结算及重启恢复保留整数微单位账务。已定稿账单可追加幂等调整、冲销作废，并保留原始流水和调整记录。
- 统计按时间桶汇总，保留期由 Owner 管理。服务应能增量恢复汇总，账本、账单、审计和原有金额核对依据持续保留。

### 0.2.1 管理页刷新与性能监测

管理页右上角展示管理会话返回的登录用户名，保留账号大小写。当前标签页按浏览器本地保存的间隔刷新，默认 2 秒、最短 1 秒。切换页面取消旧页轮询，隐藏标签页暂停更新。后台只读刷新保留筛选条件、分页和未提交的表单。

运行总览在 Token 用量与管理入口上方展示所有未归档逻辑路由与后端，包括空闲、停用或没有目标的资源。状态取自当前目录和健康记录，在途请求取自网关调度器。首 Token 延迟和输出速度基于网关实测，缺少样本时显示空值。排队数是网关全局值。启用管理监听时，网关每秒采集一份共享快照，在内存中保留最近 60 秒。每条逻辑路由和后端服务展示在途、每分钟请求数、首 Token 延迟、每秒输出速度，以及滚动 60 秒入账的输入和输出 Token。请求数按接纳或后端尝试开始时间统计，Token 按 usage_records.recorded_at 计入所属逻辑模型和实际计量后端各一次。全局排队和执行数使用相同时间轴；缺失样本留空。浏览器只在总览可见时按刷新间隔获取整段历史。读取性能快照不触发上游探测或推理。

API Key 管理支持卡片与列表，按浏览器保存视图偏好。最近活跃取该 Key 最后一次受理推理请求的时间。24 小时请求量按逻辑请求计数，重试不重复计数，Token 数累计已记录的总用量。计费页可按 Key 查看账单。管理页品牌下显示发行版本号。

### 监听器启动回滚

任一监听地址绑定失败时，启动过程在返回错误前释放已绑定的监听套接字，包含后台 HTTP 服务尚未接管的套接字。优雅关闭也保证随后可以重新绑定已释放的地址。

### 总览槽位展示

「在途与排队」按逻辑路由逐行展示在途请求。每条路由用一行汇总空闲槽位，数量取调度器总容量减去已占用租约数。首次快照到达前，两张表均显示等待数据。

### 0.2.13 图片路由与运行统计

- vLLM 的模型列表可能缺少模态声明。仅对已验证的 DeepSeek-V4.1-Flash-1214 在未报告视觉能力时补充图片能力，显式上游声明和目标策略优先。1017 和未知版本仍按原能力筛选。当前及历史图片在可用视觉路径上完整保留。
- 对已验证支持连续计量的 vLLM 流请求获取累计 usage。管理端用累计计数更新在途输入和输出，不能用 SSE 帧数替代 Token。只向请求用量的 Chat 客户端返回末次汇总，避免重复累加。用量落库、账单与配额继续按单次请求结算。
- 性能卡的近一分钟输入、输出按已结算记录统计。总速率按最近 10 秒实际观测到的输出增量计算，包含采样间隔内已结束的流。单流均值为调度器历史平滑值。在途没有用量数据时区分未知与零。

### 0.2.15 排队与客户端状态

调度器在执行时同时占用 Key 和目标并发。调度设置随数据库迁移保存。总览的排队指标定位到等待列表，展示同路由位次、等待原因和可用的预计开始时间。移动端使用带标签的分组行。编辑期间暂停调度表单的轮询，冲突保留草稿，允许取消并重新载入。协议与算法见调度和推理访问契约。

### 按物理目标转换推理强度

Chat Completions、Responses 和 Messages 先统一推理档位的大小写，保留档位名直到选定物理目标。故障切换时使用原始档位重新转换。仅 vLLM 的 DeepSeek-V4.1-Flash 系列使用 1–100 的模板整数。该模板会将字符串 low 与中档合并、xhigh 与 high 合并，因此启用思考时只发送模板数值，避免顶层字段覆盖。具体档位见 [DeepSeek 转发表](DSH_CONTEXT_WINDOW.md#vllm-deepseek-v41-flash)。

### 0.3.0 管理接口兼容要求

逻辑模型管理接口中，每条规则的 `target_ids` 都须返回数组。仅指定标签或能力的规则若未设置目标 ID，返回空数组。保留历史规则存储格式和路由语义。
