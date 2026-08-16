# TokenManager

TokenManager 规划为一个面向 llama.cpp、vLLM 和通用 OpenAI-compatible 推理服务的本地模型网关。它负责后端模型发现、健康监测、请求排队、负载路由、协议适配、API Key 鉴权、用量统计、计费与告警。

> 当前状态：阶段 0 工程骨架已经可构建运行；管理员、后端接入、代理、调度、计量和计费仍在后续阶段实现。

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
| OpenAI-compatible API | 0.0.0.0:9091 | 可修改、禁用或与其他协议共用监听器 |
| Claude-compatible API | 0.0.0.0:9092 | 可修改、禁用或与其他协议共用监听器 |

这些是规划默认值，不代表接口已经实现。

## 技术方向

- Go 模块化单体负责代理、SSE、路由、调度、监控与管理 API。
- React + TypeScript 管理面板构建后嵌入 Go 二进制。
- V1 使用 SQLite WAL 和单 TokenManager 实例，保持本地部署零外部依赖。
- 进程内有界优先队列承载实时连接；未来多实例版本再引入 PostgreSQL 和分布式协调。
- 单二进制、交互式安装脚本、systemd 与手工启动脚本并存。

## 规划文档

- [当前构建清单](TODO.md)
- [开发与检查指南](docs/DEVELOPMENT.md)
- [产品需求](docs/PRODUCT_REQUIREMENTS.md)
- [系统架构](docs/ARCHITECTURE.md)
- [实施路线](docs/IMPLEMENTATION_PLAN.md)

## 项目边界

V1 管理已经运行的推理服务，不负责下载模型、训练模型、启动或停止 llama.cpp/vLLM 进程，也不承诺多 TokenManager 实例高可用。V1 账单是内部用量对账单，不包含在线支付、税务发票或催收。
