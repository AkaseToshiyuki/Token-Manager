# Harness 接入与验证

在客户端选择与监听器一致的协议；使用管理页选中 API Key 时显示的调用地址，以及该 Key 获授权的**逻辑模型名**。如果设置项是 OpenAI **Base URL**，填到 `/v1` 为止，不要再拼一次完整的 `/v1/chat/completions`。Anthropic SDK 的 **baseURL** 是 Claude 监听器的根地址，SDK 会拼 `/v1/messages`。管理端口不是推理端口。

新安装的回环地址仅供网关本机或通过隧道使用。显式通配监听时，页面根据当前主机名和监听端口推导的地址不是连通性或 TLS 验证；远程客户端应使用部署者确认的安全推理入口，不能把管理页的 HTTPS 地址当作推理入口。

| 客户端模式 | 已验证范围 | 边界 |
|---|---|---|
| DSH / OpenAI Chat Completions | 文本块、`store:false`、函数声明、流式工具参数、结果回传后继续生成 | 使用普通 Chat Completions 适配器；物理后端必须支持 tool calling |
| Anthropic Messages | 文本、客户端 `tool_use` / `tool_result`、具名 SSE、末尾用量及并行工具索引隔离 | 接口版本 `2023-06-01`；不是对 Claude Code 的 beta、服务端工具或订阅登录的承诺 |
| Codex CLI / 无状态 OpenAI Responses | 0.1.1 候选见[协议与启动配置](CODEX_RESPONSES.md) | 不代理托管工具或持久会话 |
| Gemini CLI | 0.1.1 候选的[客户端回环桥](GEMINI_LOCAL.md) | 不在管理/推理监听器上暴露 Google 原生端口 |
| MCP 服务端 | 未实现，属规划 | 客户端自行运行 MCP 工具并通过函数协议回传结果 |

网关不执行工具，不将提示词、参数、工具结果或响应写入账本。有新一轮结果时仍要携带完整历史并通过原有 ACL、配额和优先级调度。支持的字段、大小限制和并行流行为见[推理契约 §8.3](INFERENCE_ACCESS_CONTRACT.md#83-harness-工具互操作实现验收契约)。能列出模型并不能证明物理后端能生成工具调用。

## GLM-5.3-Flash 与 DSH

vLLM 上的 GLM-5.3-Flash 使用 `low`、`high`、`max` 三档思考预算。DSH 请求省略思考强度时按 Medium 处理，与显式 `medium` 一样发送原生 `high`。`low` 和 `minimal` 使用 `low`，`high` 使用 `high`，`xhigh` 和 `max` 使用 `max`。显式 `off`、`none` 或 `enable_thinking=false` 使用 `low` 和零思考预算。DSH 0.2.1-rc.5 的默认 Off 映射会省略强度字段，因此也会使用 Medium。显式设置的数值预算继续生效。普通客户端省略档位时沿用后端默认值。

工具续轮保留助手的思考和工具调用 ID。DSH 的字符串思考历史按该后端的 `reasoning` 字段回传。调用方可显式设置 `chat_template_kwargs.clear_thinking` 控制模板是否清除过去用户轮次的思考。[官方模型卡](https://huggingface.co/zai-org/GLM-5.3-Flash)

## 验证方法

推理入口在把数组展开为消息或工具对象前检查长度：每请求最多 1024 条消息、128 个工具、4 个停止串；每消息最多 128 个工具调用、128 个思考细节，文本或工具结果内容数组最多 1024 个块。工具的 JSON Schema 和用户传给工具的 JSON 对象不套用这些协议字段的计数规则，仍受整包大小、深度和重复键限制。

- DSH 的普通追问与工具回传分开验收。设置下述 `TOKENMANAGER_DSH_MODULES` 后运行 `go test ./internal/inference -run '^TestDSHConversationReplay$' -count=1 -v`：覆盖无思考、三个字符串思考字段和结构化思考字段，用实际 pi-ai 适配器连续发起三轮对话，并检查发往模拟上游的历史。0.0.6 曾只支持其中的 `reasoning_content` 字符串；另三种回放格式可能导致首轮成功、次轮 400。

- 常规回归：`umask 077; go test ./...`。测试只用 loopback 和合成数据，覆盖两轮完整 HTTP 调用、非流工具响应、并行参数交错、缺失终止符、非法结果 ID、阻塞上游时的首段刷新，以及已有的取消/用量契约。
- 可选真实适配器：把 `TOKENMANAGER_DSH_MODULES` 指向已安装 DSH 的 `node_modules`，运行 `go test ./internal/inference -run '^TestInstalledHarnessSDKs$' -count=1 -v`。不启动 DSH profile，不需要真实 Key。已用 DSH 0.2.1-rc.5 的 pi-ai 1.4.0 和 Anthropic SDK 0.129.0 验证：客户端实际接收分片、解出参数、执行合成加倍函数、回传结果并接收下一轮文本。
- 转发基准：`go test ./internal/inference -run '^$' -bench '^BenchmarkHarnessRelay$' -benchmem -cpu=1 -count=5 -benchtime=350ms`。Go 1.25.8、同机同输入、每条流 64 个文本增量再加结束和 usage；输出端丢弃内容但每个事件执行 Flush。下表是五次中位数，基线为 v0.0.5 加同一个 benchmark。

| 协议 | 每流耗时（前 → 后） | 每流分配字节（前 → 后） | 每流分配次数（前 → 后） |
|---|---:|---:|---:|
| OpenAI Chat | 810 → 398 µs | 396,307 → 163,356 | 8,476 → 2,718 |
| Claude Messages | 697 → 321 µs | 364,486 → 133,153 | 7,878 → 2,120 |

这里测的是**网关流解析和编码开销**，不含排队、数据库、网络写阻塞或模型生成；不是生产 TTFT、应用 RSS 或模型 tokens/s。未以生产流量压测。

DSH 并行工具验收覆盖两个交错传输的调用、分片参数、逆序工具结果，以及包含缓存命中和推理 Token 的完整 usage。按调用 ID 关联工具结果。

### 0.2.2 客户端请求

自定义 OpenAI Chat Completions 客户端使用带 `/v1` 的推理地址、逻辑模型名及获准访问该模型的 OpenAI Key。ZCode 可在个人提供商中选择 `openai-chat-completions`。GLM-5.3-Flash 的显式关闭和档位转换按所选物理目标执行；省略档位时仅 DSH 应用约定的中档默认值。

Messages 支持用户消息中的 base64 图片块；Responses 支持用户消息中的 data URL 图片和显式 effort。工具结果中的图片随对应调用 ID 投影到后续用户消息，并行结果保持相邻。两者保留媒体顺序，复用 Chat 的内容检查、目标能力与数量限制。Gemini 桥可转换用户 inlineData 图片和 MP4。

ZCode 4.0.0 的 Chat 请求会同时提供 `thinking.type`、`enable_thinking`、`reasoning_effort` 和 `reasoning.effort`。网关将含义一致的字段合并后按物理目标转换；相互冲突的开关或档位返回 400。

### ZCode 与本地 GLM 路由

0.2.3 在已授权的 OpenAI 模型目录中提供可选字段 `supports_vision` 与 `supports_video`。当该逻辑模型所有当前可路由目标都支持相应媒体时，该字段返回 true。目标的显式覆盖优先于物理模型的探测结果。客户端使用 `context_length` 获取这些目标中最小的已验证窗口。

ZCode 4.0.0 的自定义逻辑模型名默认使用通用配置（100 万上下文、128000 输出、纯文本）。GLM-5.3-Flash 可通过以下命令生成独立的个人提供商配置。使用有模型授权的 OpenAI Key 和 HTTPS 推理地址，也可以通过 SSH 转发至回环 HTTP。已有同名文件时命令会报错。

~~~bash
export TOKENMANAGER_BASE_URL='http://127.0.0.1:19091/v1'
export TOKENMANAGER_MODEL='glmlocal'
read -rs -p 'TokenManager API Key: ' TOKENMANAGER_API_KEY; echo
export TOKENMANAGER_API_KEY
mkdir -p "$HOME/.config/tokenmanager"
node scripts/zcode_glm_profile.mjs "$HOME/.config/tokenmanager/zcode-glm.json"
unset TOKENMANAGER_API_KEY
export ZCODE_PERSONAL_PROVIDER_CONFIG_FILE="$HOME/.config/tokenmanager/zcode-glm.json"
zcode
~~~

如使用示例回环地址，先用 `ssh -N -L 127.0.0.1:19091:127.0.0.1:9091 xulab@192.168.50.54` 建立隧道。生成文件包含推理 Key，保存在工作区与版本库之外。配置使用 OpenAI Chat Completions，提供关闭、低、中、高和最大档，默认高档；输出上限取 32768 与窗口一半中的较小值。模型窗口或能力变更后，生成新文件并切换配置路径。ZCode CLI 的 Read 工具读取图片和 MP4 后通过用户消息中的 image_url、video_url 分别回传附件。

本地自动回归可设置 `TOKENMANAGER_ZCODE_BUNDLE` 为官方构建的 `zcode.cjs` 绝对路径，再运行 `go test ./internal/inference -run '^TestInstalledZCodeToolRoundTrip$' -count=1 -v`。测试为客户端创建独立配置，检查文件读取工具的流式分片、调用 ID 和续轮答案。

### 前缀缓存读取量

Chat Completions 的逐请求命中数使用 `usage.prompt_tokens_details.cached_tokens`。对报告 `usage.prompt_cache_hit_tokens` 或顶层 `usage.cached_tokens` 的后端，网关同时补充标准字段。Responses 将命中数放在 `usage.input_tokens_details.cached_tokens`；Messages 以 `cache_read_input_tokens` 报告命中，并从普通 `input_tokens` 中扣除已单列的缓存读写量。流式客户端应读取结束事件的 usage。计量和账单仍使用上游总输入量。

缺少逐请求明细时，网关省略对应字段。数值 0 表示上游明确报告零命中；TTFT 和实例级累计指标均不能用来填补单次请求。vLLM 提供 `--enable-prompt-tokens-details` 启动选项；开关生效后可用两次相同前缀的请求核对 SSE usage。DSH 的 pi-ai 适配器和 ZCode 的 OpenAI-compatible 适配器均读取 Chat 的标准字段，客户端统计页可能将缺失计为零。

### 推理入口的 Prometheus 指标

管理员在 YAML 的 `upstream.metrics_backend_ids` 中列出允许共享实例级指标的 vLLM 后端 ID。两个推理端口的 `GET /metrics` 使用对应协议权限和模型授权；9091 接受 Bearer，9092 接受 Bearer 或单个 x-api-key。Key 只能抓取其已启用逻辑路由所关联、已验证并获准共享的后端。指标包含整个实例的计数及配置标签。可见后端唯一时直接抓取；多个时使用 `?backend=<后端 ID>` 选择实例。每次成功抓取保留原始 Prometheus 文本与 Content-Type，上限 2 MiB。

Chat Completions 同时提供 vLLM 的 `created_cache_tokens` 和 pi-ai 读取的 `cache_write_tokens`，二者表示同一份输入，计费只计一次。对于会省略零值的 DSH pi-ai 客户端，可在客户端运行 `node scripts/dsh_cache_usage.mjs` 后重启 DSH。脚本针对已验证的安装版本保留上游明确报告的零值，缺报仍保持缺失。
