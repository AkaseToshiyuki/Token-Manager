# TokenManager V1 交付说明

状态：V1 单实例核心链路可安装、可运行、可验证；本文列出的扩展项仍为规划

日期：2026-08-21

## 1. 已交付能力

| 原始需求 | V1 交付结果 |
|---|---|
| 首次管理员 | 无默认账户；一次性 setup token 创建唯一 Owner，初始化完成后入口永久关闭；提供登录、退出和本机密码恢复。 |
| 多后端与路由 | 可登记多个 llama.cpp、vLLM 或通用 OpenAI-compatible 地址，加密保存凭据，自动发现物理模型并组成稳定 LogicalModel 池；内置路由只选择健康目标，并按硬并发、权重、inflight work、TTFT、TPS 与错误惩罚预测完成时间。 |
| 状态监测与通知 | 主动健康探测、熔断/恢复、持久化 incident、确认流程、加密 SMTP 配置、测试邮件、durable outbox、退避重试与恢复通知均已接线。 |
| 兼容 API | OpenAI `GET /v1/models`、`POST /v1/chat/completions` 和 Claude `POST /v1/messages` 的纯文本 JSON/SSE 子集可用；两种协议可使用不同端口。 |
| API Key | Owner 可在创建后随时对未撤销 Key 执行显式、CSRF 保护且受审计的查看；支持创建、轮换、撤销、过期、协议 scope、LogicalModel ACL、0–10 优先级，以及并发/RPM/TPM/UTC 日月 Token 限额。管理 Cookie 不能调用推理接口。 |
| 用量与计费 | 按 Key、LogicalModel、Backend 和时间窗口统计 input/output/total Token、queue、TTFT、TPS、成功率和错误；支持不可变价格版本、按模型输入/输出费率、Key 时段绑定、append-only ledger、幂等内部账单和 CSV。 |
| 模型与压力识别 | 从 provider/model-list 的可信字段生成三态能力和上下文元数据；实时压力面展示队列、优先级、目标 inflight/work、TTFT/TPS 样本和错误惩罚，不暴露地址、凭据或请求正文。 |
| Web 与部署 | 内嵌 React 管理面默认监听 `127.0.0.1:9090`，安装时可修改管理/OpenAI/Claude 端口；安装脚本可选择 systemd 自动启动或手工 start/stop/status。 |
| Git 工作流 | 仓库使用 `main`，提交身份为 `AkaseToshiyuki`；逻辑改动使用 Conventional Commits，当前任务不遗留未提交文件。 |

## 2. 验收证据

提交前门禁：

```bash
make check
make build
go test -race ./internal/quota ./internal/inference ./internal/metering
```

`make check` 覆盖 Go 格式、依赖一致性、`go vet`、全部 Go 测试、前端 Prettier/ESLint/TypeScript/Vitest，以及安装和服务脚本回归；`make build` 生成包含管理面的单一二进制 `bin/tokenmanager`。CI 另外配置全仓库 race detector、生产构建和 gitleaks 历史扫描。

协议测试使用受控 fake upstream 覆盖 llama.cpp/vLLM 共有的 OpenAI-compatible 模型发现、JSON/SSE、取消、错误映射、模型名隔离、计量和调度行为。发布到具体环境后，部署者仍应使用目标 llama.cpp/vLLM 版本完成真实服务兼容、负载和故障注入验收；本仓库不会下载、启动或管理模型进程。

## 3. 安全与数据边界

- 管理面与推理面独立鉴权；管理端默认只绑定回环地址。
- API Key、后端凭据和 SMTP 密码加密封存，主密钥位于数据库外；API Key 列表和普通响应不含明文。
- 查看 API Key 只允许 Owner 对未撤销 Key 发起显式操作；每次操作写追加式审计。撤销后秘密不再可查看，因为该凭据已经永久失效。
- 默认不保存或记录 Prompt、响应正文、完整凭据或后端 URL 到计量、账单、告警和压力快照。
- V1 限额器与调度器是单进程实现；不能让多个 TokenManager 实例共同执行同一 Key 的实时预占。

## 4. 仍为规划

以下能力不属于当前可用承诺：声明式 route rules/试算、同级 per-Key DRR 和等待老化、首 Token 前透明故障改投、上游 slots/KV/metrics 采集、能力手工覆盖/合成探测、工具/结构化内容块/多模态、金额硬额度、adjustment/作废、预计算 rollup、在线备份恢复、MFA/RBAC、多实例 HA，以及更多 OpenAI/Claude 端点。

完整安装步骤见 [DEPLOYMENT.md](DEPLOYMENT.md)，精确接口和安全语义见 [INFERENCE_ACCESS_CONTRACT.md](INFERENCE_ACCESS_CONTRACT.md)、[SCHEDULER_CONTRACT.md](SCHEDULER_CONTRACT.md)、[METERING_CONTRACT.md](METERING_CONTRACT.md)、[BILLING_CONTRACT.md](BILLING_CONTRACT.md) 和 [ALERTING_CONTRACT.md](ALERTING_CONTRACT.md)。
