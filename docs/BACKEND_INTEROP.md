# 本地推理后端接入与验证边界

下表区分**可登记、可发现、可选作路由目标**和**特定模型能完成编码对话／流／工具调用**。后者需要在目标模型的模板、解析器、启动参数和具体版本上单独验证；成功读取目录不等于成功生成。所有后端都通过 OpenAI Chat Completions 协议接受网关转发；不转发供应商原生模型管理、拉取、加载或卸载 API。

| 后端与官方契约 | 在管理页选择／探测 | 可对客户端声明的运行上下文 | 实际验证 |
|---|---|---|---|
| [vLLM](https://docs.vllm.ai/en/latest/serving/online_serving/) | vLLM 或自动；`/version`、`/health`、`/v1/models` | 每个模型的有效 `max_model_len` | S331 四个已配置可路由上游的模型目录均为 262144；其中一个空闲目标另已实测[流式工具、结果回传、断连](MAINSTREAM_INTEROP.md)，不是生产压测 |
| [SGLang](https://docs.sglang.io/docs/basic_usage/openai_api) | SGLang 或自动；`/model_info`（旧版回退 `/get_model_info`）、`/ready`（旧版回退 `/health`）、`/v1/models` | 模型卡明确提供 `max_model_len` 才采用 | SGLang 0.5.21，Qwen3-0.6B，报告并发 2、窗口 2048 |
| [llama.cpp](https://github.com/ggml-org/llama.cpp/blob/58728bdbf042/tools/server/server-models.cpp) | llama.cpp 或自动；`/props` 区分单模型和 router，`/health`、`/v1/models` | 仅无歧义单模型的 `default_generation_settings.n_ctx`（单 slot），绝不采用训练窗、router 模板或总 slot 数 | 真实 b9675、commit 58728bdbf042：离线空 router（健康 200、目录 200/0 项）及单模型 CPU 网关工作流，见下 |
| [Ollama](https://docs.ollama.com/api/ps) | 选择 Ollama；读取 /v1/models 和 /api/ps | 已加载模型的 context_length；公开进程目录无逐模型并发字段 | Ollama 0.40.19，Qwen3-0.6B，报告窗口 4096；自动路由回退至 1 |
| [LM Studio](https://lmstudio.ai/docs/developer/rest/list) | 选择 LM Studio；读取 /v1/models 和 /api/v1/models | 已加载实例 config.context_length；config.parallel 为并发槽位 | llmster 0.1.2-1，llama.cpp CPU 2.83.0，Qwen3-0.6B，报告并发 4、窗口 4096 |

Ollama 本地原生服务通常不要求上游 Key；网关给客户端签发的推理 Key **始终需要**，不可填成上游凭据。在受信网卡和 TLS 边界内使用；客户端调用网关地址，管理页填写网关进程可达的后端地址。LM Studio 的[可见模型目录](https://lmstudio.ai/docs/developer/openai-compat/models)在启用即时加载时可包含仅已下载、未驻留的模型；Ollama 也区分[已安装](https://docs.ollama.com/api/tags)与[正在运行](https://docs.ollama.com/api/ps)。不要为探测发起生成或自动拉取。通用适配器不依据端口、`owned_by`、模型名或服务器自报的私有字段猜测产品、聊天能力或上下文。缺少上下文不妨碍一个健康且已授权的模型被列出和选路。

**llama.cpp 单模型实测。** 使用本机已有 Qwen3-0.6B 权重（revision `c1899de289a04d12100db370d81485cdf75e47ca`）离线转换为 Q8_0；仅两个 CPU 线程、1 slot、2048 上下文，不使用 GPU。通过临时回环网关的正式管理 API 创建测试 Owner、自动识别后端、路由和受限推理 Key，客户端使用逻辑模型名。实测 `/v1/models` 返回 2048；非流文本成功（37 个总 Token），文本 SSE 正常完成（3 个分片、20 Token）；自动选择指定函数并输出匹配的参数（8 个分片、193 Token）；客户端回传合成工具结果后，第二轮回复包含约定标记（18 个分片、234 Token）。流中关闭客户端连接也已执行，不据此推断引擎何时释放资源。结束后关闭两进程；不记录提示词、正文或 Key。本项验证协议往返，**不评价模型编码能力，也不是某个编码助手客户端的实测**。

**0.2.0 实机回归。** SGLang、Ollama 和 LM Studio 分别在隔离的 CPU 实例上运行真实模型。每个实例通过网关发现、自动并发路由和受限推理 Key 完成三次请求：流式生成工具调用并拼合参数、回传工具结果并核对第二轮回复、流中断开并核对网关最终记录为 canceled。

## 重现与发布判断

自动并发随发现刷新，五分钟内有效。vLLM 读取 [KV 缓存的满长并发估算](https://docs.vllm.ai/en/stable/api/vllm/config/cache/)，向下取整。llama.cpp 读取[单模型服务的 total_slots](https://github.com/ggml-org/llama.cpp/blob/master/tools/server/README.md)。SGLang 优先采用 [/v1/loads](https://github.com/sgl-project/sglang/blob/main/python/sglang/srt/entrypoints/v1_loads.py) 各 DP 的 max_running_requests 最小值，旧接口使用单 DP 的 /server_info 或 /get_server_info 配置值。LM Studio 逐实例读取 parallel。Ollama 的 OLLAMA_NUM_PARALLEL 是进程配置，未从公开 API 获取时自动路由取 1。自动目标允许改填手动上限。

1. 后端层：`go test ./internal/provider ./internal/backendservice ./internal/catalog`。包含原生指纹、拒绝歧义运行窗、受限凭据、实际 TCP/临时 SQLite 上的通用模型目录（含仅有 ID）→ 健康 → 建路由 → 授权列出和分发；此处上游是合成服务而非五套引擎实机。
2. 协议层：`go test ./internal/inference` 使用合成 OpenAI 上游验证文本 JSON、SSE 完结、工具增量与回传、计量及错误路径。这是网关共同协议的回归，不是证明某个模型会正确选用工具。Ollama 的工具能力取决于具体模型；LM Studio 在[工具文档](https://lmstudio.ai/docs/developer/openai-compat/tools)中区分具体模型与解析方式。
3. 实际编码工作流：在**获准的实验实例**上用已安装、已加载的聊天/编码模型建立独立测试路由和受限测试 Key；检查非流文本、多轮 SSE、单/并行工具参数分段及工具结果回传、逻辑模型名和实际用量（缺失保持未知）。记录引擎版本与模型/模板/参数、客户端版本及逐项结果。当前矩阵不把未执行的五引擎编码验收标为通过。
