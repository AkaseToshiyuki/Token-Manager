# TokenManager 构建清单

目标：交付可本地安装、可运行、可验证的 TokenManager V1。

状态说明：

- [ ] 未开始
- [~] 进行中
- [x] 已完成

## 阶段 0：工程骨架

- [x] Go module、模块化目录和 tokenmanager 入口
- [x] YAML/环境变量配置、校验和示例配置
- [x] admin、OpenAI、Claude 三监听器
- [x] healthz、readyz、request id、结构化日志和优雅关闭
- [x] SQLite WAL、schema migration 和存储测试
- [x] React/TypeScript/Vite 管理端骨架
- [~] fake upstream、流式/取消测试基础
- [x] Makefile、开发脚本和 GitHub Actions
- [x] 阶段 0 全量检查并提交 Git

## 阶段 1：首次管理员

- [x] 一次性 setup token 和初始化状态机
- [x] Owner 创建的并发唯一性
- [x] Argon2id 密码、管理会话、CSRF、限速和锁定
- [x] 登录/退出/本机恢复
- [x] 追加式审计日志
- [x] 首次设置与登录页面

## 阶段 2：后端与健康

- [x] SGLang server 自动/手工接入、新旧指纹与 readiness 兼容、`/v1` 输入规范化（受控服务验收；真实 GPU 服务待部署者验证）

- [x] Backend CRUD、凭据加密和 URL 安全策略
- [x] llama.cpp、vLLM、generic provider adapters
- [x] /v1/models 自动发现和完整快照持久化
- [x] provider 识别证据与置信度
- [x] 主动健康、状态机、熔断和恢复
- [x] 后端管理页：测试、创建、编辑、启停、探测和归档
- [x] 逻辑模型映射：schema、事务仓库、管理 API 与 Web 路由池
- [~] capability 三态、provider/模型列表证据与 Web 展示已完成；手工覆盖和合成探测规划
- [~] 网关 inflight/queue/TTFT/TPS/错误压力采集、负载评分与 Owner API/Web 已完成；上游 slots/KV/metrics 和被动熔断规划

## 阶段 3：OpenAI 与 API Key

- [x] API Key 分组与原子批量并发/RPM/Token 限额；运行中启用限额不漏算已有请求

- [x] API Key schema、严格格式、HMAC 摘要与可查看加密封存
- [x] API Key 创建、按需查看、轮换、撤销、过期和生命周期仓库
- [x] Owner API Key 管理 API，包含显式、受 CSRF 保护并受审计的按需查看
- [x] API Key Web 管理页：创建、修改、LogicalModel ACL、查看/复制、轮换和撤销
- [x] scope、模型 ACL、0–10 优先级与并发/RPM/TPM/日月 Token 限额在推理端执行
- [x] GET /v1/models：独立 Bearer 鉴权、scope、ACL 与实时可路由过滤
- [x] POST /v1/chat/completions 文本子集 JSON/SSE
- [x] 安全流式上游传输、取消/超时、协议错误映射和首 Token 后断流语义

## 阶段 4：调度与路由

- [x] 进程内中央有界队列（最多 4096 waiter、累计工作量上限）
- [~] 0–10 严格优先级与同级 FIFO 已完成；DRR 公平和等待老化规划
- [x] 容量租约、工作量评分、OpenAI/Claude 请求估算与 per-Key 基础限额
- [ ] 声明式规则、静态校验和 route explain
- [~] 预测完成时间负载选择已完成；故障改投规划

## 阶段 5：计量与仪表盘

- [x] LogicalRequest、BackendAttempt、UsageRecord schema、事务仓库与 OpenAI/Claude 代理接线
- [~] 可信上游 input/output/total Token 与精确度已持久化；tokenizer/估算来源规划
- [~] queue、TTFT、TPS 和错误原始指标已持久化；聚合与管理视图规划
- [ ] 1m/1h/1d 聚合与保留策略
- [x] Owner 时间窗口/Key/LogicalModel/Backend 筛选统计 API 与 Web 仪表盘
- [x] 导出已完成加载且与当前筛选一致的用量聚合快照（不含请求明细或聊天正文）

## 阶段 6：Claude Messages

- [x] POST /v1/messages 文本与客户端工具子集 JSON/SSE
- [x] x-api-key、anthropic-version 与统一 principal 门禁
- [~] 文本块、tool_use/tool_result、stop reason 和 usage 映射已完成；多模态与服务端工具规划
- [x] HTTP JSON/SSE 合约测试与可选 DSH 适配器/官方 Claude SDK 多轮 smoke test

## 阶段 7：计费与告警

- [x] 不可变价格版本、LogicalModel 覆盖费率、定点金额与 Owner 管理 API/Web
- [x] Key 时段绑定、CAS 管理 API、accepted-at 实际结算与 Token 额度预占、金额额度（money budgets/holds，软限制语义：结算可越支，越支照记）
- [x] usage 同事务 append-only ledger、幂等 finalized 内部账单、adjustment/作废（expected_count CAS + operation_id 回放）
- [~] 计费费率纳单位化 + 缓存命中输入分价 + 发票缓存拆分已完成（0.2.6）；`/responses`（Codex）路径缓存读数采集规划
- [x] Owner 账单管理 API/Web 与 CSV 对账
- [x] 后端 incident、SMTP 加密配置、durable outbox、TLS 投递、退避/去重/恢复和 Owner API/Web

## 阶段 8：部署与发布

- [x] install.sh 端口/目录选择
- [x] systemd 自动启动和手工 start/stop/status
- [x] 专用用户、权限、主密钥和 setup token 生命周期
- [x] SQLite 与配套主密钥的离线备份、恢复及启动迁移演练（隔离合成库；在线备份与自动回滚仍为规划，见[演练说明](docs/RECOVERY_DRILL.md)）
- [ ] llama.cpp/vLLM 兼容、负载、故障和安全验收
- [x] V1 交付说明与需求覆盖/规划边界

## 持续约束

- 每个逻辑改动都必须有 Git 提交。
- 每个阶段都必须包含测试、文档和可重复验收证据。
- 不提交或记录 Prompt、响应正文、完整 API Key、SMTP/后端凭据。
- 不在首 Token 已发送后透明重试生成请求。
- 一个客户端逻辑请求最多产生一次计费结算。

## 审查遗留（规划，0.2.5 审查未采纳项）

- [ ] Claude 流式：tool call 开始后再收到 content delta 目前断流（非流式却接受两者共存）。取齐需乱序缓冲，属语义决策，待定。
- [ ] chat 流式：客户端声明 `stream_options.include_usage` 时，上游只发部分 usage 帧的帧会被删除；与 Claude 流式"保留并尽力输出"的口径不对称。改动牵连 usage-only 帧的 skip 计量逻辑，需先厘清原意。
- [ ] SSE 单帧上限 1MiB：上游把大段内容放单帧（base64 回显、整份 JSON 转流）会整体判无效；64MiB 总量上限已兜底，可评估放宽单帧计数。
- [ ] 调度器：配置 revision 切换窗口内，逐次 acquire 的过期状态 GC 会反复丢弃 EWMA 历史，预测打分退化为冷启动；可改惰性过期（TTL 或按 revision 代数延迟回收）。
- [ ] 请求体尾随 `null` 可绕过尾随数据校验（仅多接受一个无意义体，影响极小）。
