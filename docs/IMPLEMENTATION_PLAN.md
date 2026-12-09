# TokenManager 实施路线

状态：规划基线
日期：2026-08-16

## 1. 交付策略

按可运行的纵向切片推进。每个阶段结束时都应存在可演示路径、自动化验收和 Git 提交，避免先写完所有模块再集成。

建议团队配置：

- 1 名 Go/系统后端工程师。
- 1 名前端/全栈工程师。
- 安全、测试和运维由两人共同承担，关键计费逻辑至少双人复核。

粗略工期：

- 可内部试用的代理 MVP（阶段 0–4）：双人约 5–7 周。
- 覆盖本规划全部 V1（阶段 0–8）：双人约 10–14 周。
- 单人串行完成：约 16–22 周。

这是在后端均为已运行服务、没有新增模型管理和 HA 的前提下的工程估算，不是发布日期承诺。协议边缘行为、前端完成度和真实模型测试资源会显著影响工期。

## 2. 阶段总览

| 阶段 | 目标 | 主要出口 |
|---|---|---|
| 0 | 工程骨架与风险 Spike | 可启动空壳、数据库迁移、三监听器、假后端流式测试 |
| 1 | 首登与管理安全 | 一次性 setup、Owner、登录/退出/恢复、审计 |
| 2 | 后端目录与健康 | 多后端注册、模型发现、能力证据、状态机和熔断 |
| 3 | OpenAI 网关与 API Key | Key/ACL、models、chat completions、流式代理和取消 |
| 4 | 路由、队列和压力均衡 | 优先级、公平老化、规则试算、容量租约和故障改投 |
| 5 | 统计与管理面板 | 请求/attempt 账本、Token/TTFT/TPS、多窗口图表 |
| 6 | Claude 协议 | Messages JSON/SSE、工具/内容块/结束原因映射 |
| 7 | 定价、额度、账单和邮件 | 费率版本、预占/结算、Web/CSV 账单、SMTP incident |
| 8 | 部署、加固和 V1 发布 | install/systemd/manual、备份恢复、压测、故障与安全门禁 |

## 3. 阶段 0：工程骨架与 Spike

预计：3–5 个工程日。

交付：

- Go module、命令入口和模块目录。
- React/TypeScript/Vite 管理端骨架，构建后通过 Go embed 提供。
- 配置加载、环境变量覆盖、配置校验和示例配置。
- SQLite WAL、migration runner、测试数据库。
- admin/openai/anthropic 三个可配置 listener。
- healthz、readyz、结构化日志和统一 request_id。
- 可编程 fake upstream，覆盖 JSON、SSE、延迟、429、5xx 和断流。
- CI：格式、lint、单元测试、前端检查、构建和秘密扫描。

必须完成的 Spike：

- 验证 Go 代理逐 chunk flush，禁用中间缓冲后 TTFT 增量可接受。
- 验证客户端取消能在规定时间内取消上游连接并释放容量。
- 验证 SQLite 最终结算事务与异步指标写入在目标并发下无明显锁争用。
- 用一套真实 llama.cpp 和一套真实 vLLM 验证 health、models、metrics、stream usage 差异。

验收：

- 一个命令启动三监听器，端口冲突和错误配置会清楚失败。
- fake upstream 首 chunk 能实时到达客户端，断开后无 goroutine/连接泄漏。
- migration 从空库和上一个 schema 版本均可重复执行。
- 日志中不出现 Authorization、x-api-key 或请求正文。

## 4. 阶段 1：首次管理员与管理安全

预计：1–1.5 周。

交付：

- UNINITIALIZED、INITIALIZING、ACTIVE 状态机。
- 安装/首次启动生成一次性 setup token。
- Owner 初始化、登录、退出、会话撤销和本机恢复 CLI。
- Argon2id、Cookie、CSRF、登录限速/锁定。
- 管理面基本布局和首次设置页面。
- 追加式审计日志。

验收：

- 对空库并发提交 20 次初始化，只能创建一个 Owner。
- setup 成功后 token 立即失效，初始化接口不能再次调用。
- 数据库和日志无明文密码/setup token。
- 密码恢复后所有旧会话失效。
- 最后一个 Owner 不能删除或降级。

## 5. 阶段 2：后端、模型与健康

预计：1.5–2 周。

交付：

- Backend CRUD、凭据加密、URL/CIDR 安全策略、连接测试。
- llama.cpp、vLLM、generic provider adapters。
- /v1/models 自动发现、逻辑模型和 route target。
- capability 三态、证据、置信度、过期和手工覆盖。
- 主动健康/指标轮询、被动信号、状态机、熔断。
- 后端/模型管理页和状态历史。

验收：

- localhost、内网 IP、带认证和 TLS 后端均有测试样例。
- 自动识别失败时可安全回退手工 provider 类型。
- 后端模型消失不会删除历史记录，而是标为 unavailable。
- 3 次失败进入 unhealthy、恢复迟滞和 half-open 行为可用虚拟时钟确定性测试。
- 健康检查不跟随重定向到禁止地址，不访问云元数据地址。

## 6. 阶段 3：OpenAI 网关与 API Key

预计：2–2.5 周。

交付：

- API Key 创建、Owner 按需查看、摘要鉴权、加密封存、轮换、撤销、过期和缓存失效。
- scope、逻辑模型 ACL、优先级 0–10、并发/RPM/TPM 基础限额。
- GET /v1/models 按 Key 权限过滤。
- POST /v1/chat/completions 的 JSON 与 SSE。
- CanonicalRequest/Chunk/Usage 和严格字段校验。
- 上游取消、超时、body/header 上限、错误映射。

验收：

- OpenAI 官方 SDK 的非流式和流式合约测试通过。
- Key 状态/权限矩阵和模型枚举保护通过。
- Key 列表、普通资源响应、日志和审计不含明文；Owner 可通过需要 CSRF 的显式查看操作解密未撤销 Key，响应禁止缓存并产生不含 Key 内容的审计记录。
- 客户端取消在目标时间内传给上游。
- 已发送首 Token 后的断流不进行透明重试。

里程碑：完成后可作为单后端、无智能队列的内部 MVP。

## 7. 阶段 4：路由、优先队列与负载均衡

预计：1.5–2.5 周。

交付：

- 逻辑模型池中央有界队列。
- 11 个优先级通道、等待老化、同级按 Key 的 Deficit Round Robin。
- 估算 Token 工作量、容量租约、per-key/per-pool 限制。
- 声明式路由规则、静态校验、route explain。
- least_predicted_finish、加权轮询、最少 inflight、可选 consistent hash。
- 首 Token 前有限故障改投、429 重新排队、draining。

验收：

- 饱和测试证明 0 比 10 更早获得容量。
- 持续高优先级流量下，低优先级在配置的 aging 上限内仍会执行。
- 同级两个 Key 不会因单个长队列造成永久独占。
- 后端在请求排队期间失败时无需迁移队列，调度到其余健康节点。
- 队列请求数和估算工作量双上限有效，超限返回 Retry-After。
- 10,000 次确定性模拟中无重复容量租约、负计数或请求丢失。

里程碑：完成后达到多后端智能路由 MVP。

## 8. 阶段 5：计量、聚合与管理面板

预计：1.5–2 周。

交付：

- LogicalRequest、BackendAttempt、UsageRecord。
- Token 来源与精确度、input/output/total 一致性。
- queued/dispatched/first_token/completed 时序和 output TPS。
- 1m、1h、1d rollup 与 5m 查询组合、保留策略。
- 总览、后端详情、Key 用量和筛选导出。
- Prometheus 指标，控制标签基数。

验收：

- 普通、流式、取消、失败和透明重试固定样例均满足 total=input+output。
- 一个 logical request 最多一条客户端结算记录，可关联多个 attempts。
- Key/模型/后端/小时/日聚合能回算到保留期内原始记录。
- 页面明确区分精确和估算 Token，图表显示更新时间/时区。
- 指标写入压力下代理 P95 TTFT 增量在 Spike 冻结的预算内。

## 9. 阶段 6：Claude Messages

预计：1.5–2 周。

交付：

- POST /v1/messages JSON 和 SSE。
- x-api-key 与 OpenAI Bearer 统一 principal。
- anthropic-version 支持矩阵。
- system、typed content blocks、tools/tool_use、stop、usage 映射。
- Claude 错误和流事件序列。
- 管理面展示协议维度。

验收：

- Claude 官方 SDK 的非流式和流式 contract tests 通过。
- 同一个 Key 在两种协议下拥有完全一致的 ACL、限额、优先级和账本归属。
- OpenAI tool_calls 与 Claude tool_use golden tests 可双向映射。
- 无法无损表达的请求明确返回 400，不静默丢字段。
- 流事件顺序、partial usage 和客户端取消覆盖故障测试。

## 10. 阶段 7：定价、账单与告警

预计：2–2.5 周。

交付：

- PricingPlan、不可变版本、按模型 input/output/缓存命中输入的每 Token 纳单位价格。
- Key 与价格版本的时段绑定。
- Token/金额额度预占、实际结算和阈值策略。
- append-only billing ledger、adjustment、幂等 invoice。
- Web/CSV 账单和对账视图。
- SMTP 加密配置、测试发送、incident、durable outbox、退避/去重/恢复。

验收：

- 固定 Token/费率样例逐项验证金额和舍入。
- 调价不改变任何历史 ledger 或 invoice。
- 同账期重复生成不会重复收费，账单等于 ledger + adjustments。
- 并发请求不能绕过金额上限；预占失败不会进入模型队列。
- 估算 Token 是否可计费严格遵循价格策略。
- 后端抖动只产生一个 incident、受控提醒和一次恢复邮件。
- SMTP 故障不阻塞推理，并在面板留下完整投递状态。

## 11. 阶段 8：安装、加固与 V1

预计：1.5–2 周。

交付：

- install.sh 交互与非交互参数，管理端口选择。
- systemd 自动启动选项及 start/stop/status 手工脚本。
- 专用系统用户、目录权限、主密钥和 setup token 生命周期。
- backup/restore、升级前备份、migration 回滚策略。
- 运维手册、兼容矩阵、故障排查和升级文档。
- 真实 llama.cpp/vLLM 的 soak、load、chaos 和安全测试。

验收：

- 干净支持系统上完成安装；选择 systemd 与手工模式都能启动。
- localhost 后端在宿主机部署模式正确访问。
- 修改管理端口后所有生成配置、健康检查和文档一致。
- 重启/升级后 Key、路由、用量、账本、账单和 incident 保持一致。
- 完成一次备份删除测试库再恢复的演练，并对账。
- SIGTERM drain、后端宕机、SMTP 宕机、磁盘满和数据库锁争用有明确行为。
- 管理登录暴力破解、CSRF、越权、Key ACL 绕过、SSRF、秘密泄露测试通过。

## 12. 测试矩阵

| 类型 | 重点 |
|---|---|
| 单元 | 协议映射、金额、优先级、DRR、老化、评分、状态机、脱敏 |
| Property/Fuzz | SSE parser、请求字段、队列不变量、金额边界、时间区间 |
| Golden | OpenAI/Claude JSON、SSE 事件、错误和 usage |
| Integration | fake upstream、SQLite transaction、SMTP fake、安装临时目录 |
| Contract | 固定版本 llama.cpp/vLLM、OpenAI SDK、Claude SDK |
| E2E | 首登、后端接入、Key、调用、图表、定价、账单、告警 |
| Load | TTFT 增量、队列公平、SQLite 写压力、长流和慢客户端 |
| Chaos | 后端断连/429/5xx/断流、DNS/TLS、磁盘满、进程重启 |
| Security | 登录/CSRF、ACL、Key 撤销、SSRF、日志/邮件秘密扫描 |

测试不得依赖真实 Prompt 数据。仓库提供确定性的 fake model server 和匿名固定样例。

## 13. 发布门禁

### MVP 门禁

- 阶段 0–4 验收完成。
- 至少一个 llama.cpp 和一个 vLLM 后端通过真实流式调用。
- API Key、模型 ACL、取消传播和首 Token 后不重试有自动化证明。
- 明确标注尚无账单/邮件的内部试用限制。

### V1 门禁

- 阶段 0–8 全部验收。
- 高风险安全项无未解决问题。
- 用量与账单固定样例 100% 对账。
- 24 小时混合流式 soak 无请求/容量泄漏。
- 备份恢复和版本升级演练通过。
- 管理、OpenAI、Claude 端口和 TLS/代理部署文档完成。

## 14. Git 提交计划

每个编号是一个建议的逻辑提交或小型提交序列：

1. chore: bootstrap Go、web、CI、配置和 migration。
2. feat: add secure first-run owner setup。
3. feat: add backend catalog and provider discovery。
4. feat: add health state machine and circuit breaker。
5. feat: add API key credentials and model ACL。
6. feat: add OpenAI chat proxy and streaming。
7. feat: add central priority scheduler and route explain。
8. feat: add adaptive backend load balancing。
9. feat: add request and backend-attempt metering。
10. feat: add usage dashboard and rollups。
11. feat: add Claude Messages adapter。
12. feat: add versioned pricing and quotas。
13. feat: add billing ledger and invoice export。
14. feat: add SMTP incident delivery。
15. feat: add installer, systemd and backup tooling。
16. test: add compatibility, load, chaos and security gates。

每次提交前运行与改动对应的最小完整测试集；阶段结束再运行全量测试。禁止以“先提交以后再补测试”的方式跨越发布门禁。

## 15. 主要风险与决策点

| 风险/决策 | 当前选择 | 触发复审 |
|---|---|---|
| SQLite 写并发 | 单实例 WAL，结算短事务、指标批写 | TTFT 或锁等待超预算；需要多实例/正式外部结算 |
| 兼容范围膨胀 | 逐端点 contract matrix | 核心 Chat/Messages 稳定后再加 Responses/Embeddings |
| Token 不一致 | 保存来源与精确度，估算不冒充精确 | 账单出现不可解释差异 |
| 低优先级饥饿 | DRR + aging + per-key limit | 饱和负载验收未达界限 |
| 双重排队 | 中央队列到容量可用再绑定后端 | 上游排队指标不可获得时调低 TokenManager 并发 |
| localhost 容器语义 | V1 默认宿主机单二进制 | 正式增加容器安装模式时提供 host gateway 检查 |
| 流式故障续传 | 首 Token 后不重试 | 未来设计显式、非透明的客户端续传协议 |
| 能力误判 | 三态、证据、置信度、手工覆盖 | provider 版本升级或 contract test 失败 |
| 管理面公开 | 默认回环；远程要求 TLS/受信代理 | 互联网部署前启用 MFA |

## 16. 立即下一步

规划评审通过后从阶段 0 开始，只建立工程骨架和 Spike，不同时铺开计费与完整前端。阶段 0 应先冻结以下可测结论：

1. 目标 Linux 发行版和 CPU 架构。
2. 首批用于 contract test 的 llama.cpp/vLLM 版本与地址。
3. 管理面是否只在内网/回环，还是需要互联网访问。
4. 内部账单币种、舍入规则和估算 Token 是否允许计费。
5. 目标并发、典型上下文、可接受排队时长和 TTFT 增量预算。

这些信息不会阻塞工程骨架，但必须在相应功能进入实现前确定。
