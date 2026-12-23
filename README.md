# TokenManager

[MIT + NO CLAUDE（MITNC-1.0）](LICENSE) · © 2026 AkaseToshiyuki

本工作树版本：**0.2.24**。[OpenCode 接入](docs/CLIENT_ACCEPTANCE.md#opencode-与本地-glm-路由) · [ZCode 接入](docs/HARNESS_INTEROP.md#zcode-与本地-glm-路由)。使用 `tokenmanager --version` 检查已安装版本；变更见 [CHANGELOG.md](CHANGELOG.md)。见[七客户端、五后端的验收矩阵与部署门禁](docs/MAINSTREAM_INTEROP.md)及 [DSH 窗口更新步骤](docs/DSH_CONTEXT_WINDOW.md)。

TokenManager 是一个面向 llama.cpp、vLLM、SGLang 和通用 OpenAI-compatible 推理服务的本地模型网关。它负责后端模型发现、健康监测、请求排队、负载路由、协议适配、API Key 鉴权、用量统计、计费与告警。

> 当前状态：工程可构建和本地安装运行，已提供安全的首次 Owner、多个加密后端、provider/模型发现、证据化能力元数据、主动健康监测与熔断、逻辑路由池管理、可按需查看的 API Key、OpenAI/Claude 文本与客户端函数调用 JSON/SSE、0–10 严格优先队列、API Key 并发/RPM/TPM/日月 Token 限额、预测完成时间负载选择与实时压力快照 Web、可信 usage/性能统计 Web、版本化定价与 Key 绑定 Web、实时账本、幂等内部账单/CSV，以及可持久恢复的后端 incident、加密 SMTP 配置、异步重试邮件与告警 Web。[Claude Desktop 联网搜索](docs/DEPLOYMENT.md#将-searxng-作为-claude-desktop-搜索依赖安装)可选安装。其他服务端工具、能力手工覆盖、上游引擎指标、队列公平扩展和预计算聚合仍是规划。

## V1 目标

- 首次启动安全创建唯一的最高权限管理员。
- 接入多个本机或内网模型服务，并把物理模型映射为稳定的逻辑模型名。
- 根据健康状态、能力、实时压力、API Key 优先级和路由规则选择后端。
- 对外提供 OpenAI 与 Claude 兼容接口，支持流式转发。
- 为 API Key 配置模型权限、优先级、限额、独立定价和账单。
- 按 API Key、逻辑模型、后端和时间窗口统计输入、输出、总 Token、TTFT 与生成速度。
- 通过 Web 管理面板管理系统，并对后端故障、性能退化和额度事件发送邮件。
- 通过安装脚本选择 systemd 自动启动或手工启动。

## 规划默认端口

| 用途 | 默认监听 | 说明 |
|---|---|---|
| Web 管理面板与管理 API | 127.0.0.1:9090 | 安装时可修改；远程暴露时要求 TLS 或受信反向代理 |
| OpenAI-compatible API | 127.0.0.1:9091 | 新安装仅监听回环；已有显式监听地址不变 |
| Claude-compatible API | 127.0.0.1:9092 | 远程客户端优先使用部署者配置的 TLS 入口 |

管理监听器和管理员鉴权已实现；OpenAI listener 的 `GET /v1/models` 与`POST /v1/chat/completions` 已可用并要求 API Key Bearer 鉴权。Claude listener 支持 [模型列表和详情](docs/INFERENCE_ACCESS_CONTRACT.md#claude-模型发现)及 `POST /v1/messages` JSON/SSE，使用 `x-api-key` 或 Bearer，均要求 `claude` scope。Messages 和 Bearer 请求须提供 `anthropic-version`（`2023-06-01` 或 `2026-10-21`）。两个协议复用实时模型 ACL、路由世代复核、健康目标解析、物理/逻辑模型名重写、API Key 并发/RPM/TPM/UTC 日月 Token 限额、硬并发容量租约、priority 0–10（数字越小优先级越高、同级 FIFO）的有界等待队列，以及 LogicalRequest/BackendAttempt/UsageRecord 实时计量与账本结算；两个接口均支持文本与客户端工具的流式多轮调用（见[范围与验证](docs/HARNESS_INTEROP.md)）。服务端工具、多模态、等待老化和同级 per-Key DRR 仍明确标为规划。

## 首次启动

准备依赖并启动开发环境：

```bash
make deps
make dev
```

首次启动会在数据库同目录生成权限为 `0600` 的一次性 `setup-token` 文件（示例配置为 `./data/setup-token`）。打开管理面后输入该 token，创建至少 8 个字符的 Owner 密码；成功事务会永久关闭初始化入口、删除 token 文件并自动建立管理会话。数据库只保存 setup token、会话和 CSRF token 的 SHA-256 摘要，管理员密码使用受并发限制的 Argon2id 保存。

忘记 Owner 密码时，通过 TTY 交互输入两次新密码：

```bash
./bin/tokenmanager admin reset-owner-password \
  --config ./configs/tokenmanager.example.yaml \
  --username owner
```

恢复命令不接受命令行或环境变量中的明文密码；成功后会撤销该 Owner 的所有旧会话并清除登录锁定。阶段 1 强制管理监听器绑定回环地址；如需远程管理，应在同一主机使用 HTTPS 反向代理访问回环监听器，并启用 Secure Cookie，不能把管理端口直接暴露到网络。

## 接入推理后端

登录后打开“后端服务”，可登记 `llama.cpp`、`vLLM`、`SGLang` 或通用 OpenAI-compatible 地址。支持根地址（如 `http://localhost:8000`）以及同源 `/v1`、`/v1/` API base，保存时规范化为根地址；不支持反向代理任意路径前缀。建议先执行“测试连接”；选择启用时，服务端仍会重新进行安全探测并以自己的结果提交，客户端测试结果不会被当成可信证明。后端凭据仅在写入表单中出现，提交或测试后立即清空，后续资源响应只显示是否已配置。

停用的后端可作为不访问上游的配置草稿。启用后系统会持续执行健康检查和完整模型发现；“立即探测”可手工刷新状态与模型快照。归档是不可从当前 Web 页恢复的软删除操作，请在确认不再使用该后端后执行。

## API Key 分组

在“API Keys → 管理分组”创建分组，选择已创建的 Key 后保存成员，再批量设置最大并发、RPM、TPM 和 UTC 日/月 Token 限额。每项可选择“保持不变”“设为”或“取消限制”，提交前确认影响的成员数量。成员变更与限额应用是两个独立操作；加入分组不自动继承限额。

一个 Key 最多属于一个组，每个 Key 独立执行限额、权限和计费，不共享组额度。批量修改是原子事务，版本冲突时刷新后重试；删除组不会撤销 Key 或清除现有限额。运行中启用或降低限额会计入已有请求，不重置当前窗口用量。

## 技术方向

- Go 模块化单体负责代理、SSE、路由、调度、监控与管理 API。
- React + TypeScript 管理面板构建后嵌入 Go 二进制。
- V1 使用 SQLite WAL 和单 TokenManager 实例，保持本地部署零外部依赖。
- 进程内有界优先队列承载实时连接；未来多实例版本再引入 PostgreSQL 和分布式协调。
- 单二进制、交互式安装脚本、systemd 与手工启动脚本并存。

## 项目文档

- [当前构建清单](TODO.md)
- [开发与检查指南](docs/DEVELOPMENT.md)
- [产品需求](docs/PRODUCT_REQUIREMENTS.md)
- [系统架构](docs/ARCHITECTURE.md)
- [实施路线](docs/IMPLEMENTATION_PLAN.md)
- [逻辑模型与 API Key 安全契约](docs/INFERENCE_ACCESS_CONTRACT.md)
- [调度与容量租约契约](docs/SCHEDULER_CONTRACT.md)
- [定价与账单契约](docs/BILLING_CONTRACT.md)
- [告警与邮件契约](docs/ALERTING_CONTRACT.md)
- [本地安装与服务管理](docs/DEPLOYMENT.md)
- [V1 交付说明与验收边界](docs/V1_RELEASE_NOTES.md)

## 项目边界

V1 管理已经运行的推理服务，不负责下载模型、训练模型、启动或停止 llama.cpp/vLLM 进程，也不承诺多 TokenManager 实例高可用。V1 账单是内部用量对账单，不包含在线支付、税务发票或催收。

## 许可证

TokenManager 的原创代码和文档采用 [MITNC-1.0](LICENSE)，许可证模板来自 [the-shop/mitnc](https://github.com/the-shop/mitnc)。第三方组件及依赖沿用各自的许可证。
