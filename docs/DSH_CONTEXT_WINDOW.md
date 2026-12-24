# DSH：发现本地逻辑模型的上下文窗口

DSH 以自定义 OpenAI Chat Completions 提供方连接 TokenManager 时，Base URL 填推理端口并以 `/v1` 结尾。网关在已授权的 `GET /v1/models` 列表项中可返回 `"context_length":8192`；DSH 将它读为模型的 `contextWindow`。它代表单序列输入加输出的窗口，**不是**可额外生成的 Token 数，网关不据此生成 `max_tokens`。

## 从哪里取值

| 后端 | 接受的运行时证据 |
|---|---|
| vLLM | 每个模型在 `/v1/models` 中自己的正整数 `max_model_len`。[vLLM 实现](https://github.com/vllm-project/vllm/blob/main/vllm/entrypoints/openai/models/serving.py) 从运行中的 ModelConfig 取值。 |
| SGLang | 同一模型的 `max_model_len`。例如 [v0.4.9.post6 实现](https://github.com/sgl-project/sglang/blob/v0.4.9.post6/python/sglang/srt/entrypoints/http_server.py#L711-L724) 使用运行时 `model_config.context_len`。未自行公布的条目不能继承别的模型的窗口。 |
| llama.cpp | 单模型列表配合有界 `GET /props`；`default_generation_settings.n_ctx` [已是每槽窗口](https://github.com/ggml-org/llama.cpp/blob/10bf611e533d81f739128304991c5e133c6aebd8/tools/server/server-context.cpp#L4574-L4589)，不能再除以槽数。若同时有 `model_alias`，它必须匹配该模型。多模型路由器的全局属性、缺失/无效属性均不推断。 |
| LM Studio（显式选择） | /api/v1/models 中已加载、能匹配服务模型的实例 config.context_length。[实例目录](https://lmstudio.ai/docs/developer/rest/list) |
| Ollama（显式选择） | /api/ps 中与服务模型同名的活动模型 context_length。[运行目录](https://docs.ollama.com/api/ps) |
| 通用兼容服务、历史记录 | 没有可区分来源的单序列运行时证据。管理面的旧模型卡字段可能来自 `meta.n_ctx_train` 或通用 `context_length`；即使数值很大也不作为运行窗口。 |

发布的是**发现时的配置**，不是对当前空闲显存、排队或任意并发的保证。对同一逻辑模型，只在所有当前可路由目标均有可靠值时发布最小值（例如 8,192 和 32,768 返回 8,192）。任一可路由目标未知即省略字段，不影响模型列表和路由；禁用或不可路由的目标不参与。客户端看不到物理名称、地址、数量或证据来源。路由池或后端限制变更后要重新发现和导入，已保存的客户端配置不会实时同步。

## 已导入过的模型如何更新

1. 升级网关后，在 TokenManager 后端页执行「立即探测」，或等下一次成功的完整模型发现。升级前的数据库值不会直接回填为运行时证据。
2. 在 DSH 设置 → 模型，选择**自定义**提供方，获取模型列表。对新条目，选中并添加，再保存。使用内置提供方名称时，DSH 可能优先读取其自带目录而不访问自定义端点。
3. 对已存在的同 ID 条目，DSH 0.2.1-rc.5 的获取/添加操作保留原配置，并不会覆盖旧窗口。可直接编辑已有条目的「上下文窗口」，填入网关公布的精确整数并保存；或先记下自定义选项、从草稿删除该条目，再获取、重新选中并保存。未报告窗口时请核对所有后端实际配置，不要用训练上限填空。
4. **小窗口还要检查 DSH 的压缩预算。** 该版 `dsh-compaction-basic` 默认 `headroomTokens=65536`。模型窗口减去请求输出预留和压缩余量必须大于零，保留预算也必须低于触发阈值。可在压缩插件的 `modelPolicies` 为该自定义 provider/逻辑模型单独设置余量，并在请求或模型选项设置合理的最大输出；不要把窗口本身当作输出上限。例如窗口 8,192、请求最多输出 1,024、该模型的 `headroomTokens=1024`、`thresholdRatio=0.8` 时，压力阈值为 6,144 Tokens。此数仅是示例，不更改 DSH 的配置或全局默认值。

## 验证范围

`TOKENMANAGER_DSH_MODULES` 指向 DSH 安装目录的 `node_modules` 后，运行 `go test ./internal/server -run '^TestInstalledDSHModelDiscovery$' -count=1 -v`。验收以本机 DSH 0.2.1-rc.5 和 Node 24 实测：回环上游 → 实际后端探测与 SQLite 逻辑模型路由 → 网关 HTTP 响应 → 实际插件的模型发现、采用后的 `resolveModel` → 实际压缩插件计算压力阈值。模拟计数 6,143 不触发、6,144 触发压力处理。测试不读取或修改用户的 DSH 配置，不生成模型摘要；不代表已经验证某台生产服务器或长对话的摘要质量。

DSH 在 Chat 流中请求 include_usage。网关对外公布含完整输入和输出的 usage，保留上游的缓存分项。单字段更新不覆盖已公布的上下文和速度计数；工具及文本增量照常交付。DSH 0.2.1-rc.5 聊天界面按其会话的 decodeTokens/decodeMs 显示速度。

## 网关速度接口

在同一 OpenAI 推理端口使用该 Key 调用 `GET /v1/stats?model=<逻辑模型名>`。返回该模型的 context_length（未知时省略）及本 Key 最近一小时内接受的最多 32 个成功 OpenAI 请求的统计。速度只计首末内容时间和上游计数都明确的样本；平均速度单位为千分之一 Token/s，TTFT 单位为微秒，缺测返回 null。DSH 自带速度显示使用客户端计时；此接口供直接核对网关读数。

## DSH 思考档位

DSH 自定义 OpenAI 提供方将 Low、Medium、High 作为 reasoning_effort 发送。设置中的 Off 不填 API 值时，DSH 0.2.1-rc.5 会省略该字段。对于携带 deepseek-harness 用户代理、派发到 vLLM / SGLang 的 Qwen3 系列请求，网关把这种省略转成 Qwen 模板的 enable_thinking=false；非 Off 档保留原始 effort 并开启模板思考。显式布尔开关可来自 Qwen 线格式或受限 chat_template_kwargs。原生模型和模板决定各档实际计算量。其他客户端省略思考设置时沿用后端默认值。

Qwen3.8-Flash-Next 的当前模板只接受 low、medium、xhigh，DSH 的 High 对应该模板的 xhigh。固定 Thinking、Instruct-2507 和 Coder 变体保留各自模板行为。vLLM 上 DeepSeek-V3.1 系列使用模板的 thinking 布尔开关。llama.cpp 单模型读取 /props 的 chat_template_caps.reasoning_effort_levels；支持的档位发送 reasoning_effort。对于可切换的 Qwen3 模板，缺少原生强度档时沿用 llama.cpp 网页的 thinking_budget_tokens：Low 512、Medium 2048、High 8192。Off 发送 enable_thinking=false。[llama.cpp 网页请求实现](https://github.com/ggml-org/llama.cpp/blob/b12734/ui/apps/chat/src/lib/services/chat.service.ts)

## vLLM DeepSeek V4.1 Flash

TokenManager 0.2.12 按物理模型名匹配 DeepSeek-V4.1-Flash 和带版本后缀的变体。DSH 自定义 Chat Completions 提供方使用逻辑模型名。上下文取已授权模型的 `context_length`，最大输出由客户端设置，两个值合计受实际上下文窗口约束。仅该窗口和输出预算可由 DSH 发现插件解析，输入类型与档位还需在客户端设置。

CoAnyModel 等客户端可使用 Chat 的 `reasoning_effort` 或 `reasoning.effort`、Responses 的 `reasoning.effort`、Messages 的 `output_config.effort`。档位名不区分大小写。开启时网关发送 `chat_template_kwargs.thinking=true`，将下表整数写入 `chat_template_kwargs.reasoning_effort`，省略顶层 `reasoning_effort`。整数代表模板强度，实际思考 Token 数随任务变化。

| 客户端档位 | 模板强度 |
|---|---|
| `minimal` | 1 |
| `low` | 25 |
| `medium`、仅显式开启、DSH 未指定档位 | 50 |
| `high` | 75 |
| `xhigh` | 90 |
| `max` | 100 |

Chat 和 Responses 使用 `none` 或 `off` 关闭，Messages 使用 `thinking.type=disabled`。关闭时只发送顶层 `reasoning_effort=none` 和模板 `thinking=false`，不发送数值强度。

DSH 0.2.1-rc.5 自定义提供方将空白 Off 映射省略，和未指定档位在请求上无法区分。需要强制关闭时将 Off 的 API 值设为 `none`。仅在 DSH 客户端未传任何开关时应用默认中档，其他客户端保留上游默认值。

仅当 DSH Chat 的全部可用目标都是此系列、没有自定义路由规则，且缺少视觉能力时，允许纯文字续问沿用有图片的历史。历史图片在原位置改为缺图标记，保留文字、工具调用和 ID，重新计算输入与配额。当前用户消息仍含图、含视频、其他客户端或其他模型时维持能力筛选。支持图片的目标仍接收原图。使用纯文字部署时，DSH 的输入类型只选文本。
