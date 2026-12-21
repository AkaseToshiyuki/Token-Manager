# 本地编码客户端验收

验收目标是日常编码对话：自定义本地端点、连续文本/工具回合、客户端取消。仅列出模型、SDK 单测或协议样例不足以判定一个 CLI 通过。测试只使用临时工作区、合成凭据和固定无害应答；不加载个人 profile，不接触生产端点，不让模型执行 shell。

Claude Code 的本地网关配置使用 Anthropic Messages、`ANTHROPIC_BASE_URL` 和 Claude scope 的 API Key；其专有功能不在本次验收范围。OpenCode、Cline、Aider 分开记录具体版本、所选适配器和实际覆盖；未安装、未运行、或仅查阅文档的客户端不标为已验证。

Messages 接受字面查询 `?beta=true` 和以下协商标记，每个最多一次。网关消费标记，转发前仍校验正文。其他标记、其他查询和混合凭据均拒绝。

- `claude-code-20250219`、`mid-conversation-system-2026-04-07`、`effort-2025-11-24`
- `interleaved-thinking-2025-05-14`、`tool-search-tool-2025-10-19`

Claude Desktop 的 Gateway 使用 Anthropic 入口根地址。模型发现后须在桌面客户端发消息验证，连通性探测和自动标题请求都不含正式对话的完整参数。验收覆盖带 `thinking.type=adaptive`、`output_config.effort=medium`、`defer_loading` 和工具的流式请求。网关直接向模型提供本轮已声明的工具定义，客户端仍掌握工具执行权限。

## Claude Desktop 工具专项（Linux 19.39161.4，内置客户端 2.1.353）

- 工具发现：新建对话，先用 `ToolSearch` 加载工具，再调用它。验收要在下一轮看到对应 ID 的 `tool_result`，且客户端未重试后撤去工具。检查 `Glob` 时用临时目录中的已知文件，检查技能时只列出名称。
- 联网搜索：按[网关搜索配置](INFERENCE_ACCESS_CONTRACT.md#claude-desktop-联网搜索)启用本地 SearXNG 并重启网关。在 Claude 标签页要求搜索一次并返回首条来源。检查单独的 `web_search_20250305` 请求、结果块与最终回答。没有搜索服务时应返回 `web_search_unavailable`。也可在设备上按[官方指引](https://claude.com/docs/third-party/claude-desktop/web-tools)配置独立的搜索 MCP 服务。
- 网页抓取：Claude 标签页由桌面端访问网页。按需在桌面端托管设置加入 `"coworkEgressAllowedHosts": ["go.dev"]`，重启后测试该域名和未放行域名。重定向目标也须获准。Code 标签页使用独立策略。
- 上下文：模型详情的 `max_input_tokens` 来自逻辑模型的上下文长度。对于未识别的别名，按[官方窗口规则](https://claude.com/docs/third-party/claude-desktop/gateway-context-window)核对客户端实际窗口。不能仅依据模型发现结果推断自动压缩阈值。

本地专项测试用受控模型应答验证了工具发现、技能列表、文件查找及网页抓取。

0.2.20 部署验收另用隔离的官方桌面客户端，通过公网 HTTPS 入口访问 DeepSeek-Flash 和[集成安装的 SearXNG](DEPLOYMENT.md#将-searxng-作为-claude-desktop-搜索依赖安装)。WebSearch 返回了真实网页来源，同一会话用 WebFetch 读取首条结果，返回的版本和日期与来源一致。含客户端辅助调用在内，8 次 Claude 请求均为 HTTP 200，均只派发一次。测试设备单独放行了目标域名，其他设备的网页抓取仍受各自策略约束。

## Claude Code 2.1.258（Linux x86-64，实测）

按 [Claude Code 网关说明](https://code.claude.com/docs/en/llm-gateway)将 `ANTHROPIC_BASE_URL` 设为 TokenManager **Claude listener 的根 URL**（不追加 `/v1`），`ANTHROPIC_API_KEY` 使用有逻辑模型授权的 Claude API Key；不要用管理面 Cookie。CLI 的 `--model` 选择该逻辑模型。该版本在普通 Messages 模式下仍发送协商标签；以 `CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS=1`、`CLAUDE_CODE_DISABLE_THINKING=1`、`DISABLE_INTERLEAVED_THINKING=1`、`MAX_THINKING_TOKENS=0`、`CLAUDE_CODE_EFFORT_LEVEL=unset` 关闭未实现的扩展功能。测试仅开启 Read，生产端的工具权限由客户端/管理员自己指定。

可在 Linux 安装 `python3`、`libseccomp.so.2` 并设置 `TOKENMANAGER_CLAUDE_CLI=/绝对路径/claude`，运行 `go test ./internal/inference -run '^TestClaudeCodeCLI$' -count=1 -v`。无此变量时测试跳过。实测通过：

- 真 CLI 发起流式工具调用，读取临时目录固定文本；下一次上游请求同时保留原始 user、assistant 调用和同 ID 的 tool 结果，客户端正确拼合后续两个文本增量。
- 生成中的 CLI 收到 SIGINT 后，测试上游在 5 秒内收到 context 取消。此处验证断开传播，不证明某个真实模型服务会立刻停止 GPU 计算。

客户端进程不继承现有环境与 profile，仅经测试 Unix socket 接入真实鉴权/翻译/调度代码；上游是固定 HTTP fixture。以上不是五个真实模型后端的交叉测试，也不涵盖订阅登录、联网工具、`/count_tokens` 或 Claude 特有的思考协议。

## OpenCode 1.19.6（Linux x86-64，实测）

使用 V1 自定义 provider（见 [OpenCode 版本配置差异](https://opencode.ai/docs/migrate-v1)）。provider 的 `npm` 选 `@ai-sdk/openai-compatible`，`options.baseURL` 指向 OpenAI listener 的 `/v1`，`options.apiKey` 使用 OpenAI scope 密钥，`options.includeUsage=true`。在 `models` 中声明实际逻辑模型 ID 以及与后端一致的 `limit.context`、`limit.output`；`--model <provider>/<逻辑模型 ID>` 选择它。V2 的配置字段不同，不将 V1 实测结果外推到 V2。

真实 `opencode run --pure` 在空白临时目录内只允许 `read`，通过 Chat Completions 流式工具调用、工具结果关联、原始对话保留、两个文本增量拼合；SIGINT 中断在 5 秒内传播到合成上游。未模拟靠近上下文上限时的自动压缩，亦未测试 GUI/TUI 手势。

复现：设置 `TOKENMANAGER_OPENCODE_CLI` 为固定 CLI 绝对路径，`TOKENMANAGER_SOCKET_WRAPPER` 为发行版 `libsocket_wrapper.so`（实测 Ubuntu 1.4.2；另需 Python 3 和 libseccomp），运行 `go test ./internal/inference -run '^TestOpenCodeCLI$' -count=1 -v`。虚拟回环在临时目录内映射为 Unix socket；同时用 seccomp 禁用真实 IP socket，不需要 root 或修改主机防火墙。此测试不会自行下载客户端。

## Cline CLI 3.0.76（Linux x86-64，实测）

选择 [OpenAI Compatible provider](https://docs.cline.bot/provider-config/openai-compatible)，Base URL 为 OpenAI listener 的 `/v1`，使用 OpenAI scope 密钥和授权逻辑模型 ID。这次走官方命令行的 `cline auth --provider openai-compatible` 和 `--baseurl` 配置，而非 VS Code 扩展。日常使用时通过安全的交互流程保存密钥，别把真实密钥写入 shell 历史。

实际 `--plan --auto-approve false` 保留工具审批。通过 PTY 对唯一已知的 `read_files` 和唯一临时文件路径回复一次许可；若出现其他工具、参数或第二次审批，测试终止。真实 CLI 返回文件内容、关联原始工具调用、保留上文、显示最终流式文本；SIGINT 时上游在 5 秒内取消。**纯非交互且未批准时，Cline 返回“需要 TTY 审批”的工具结果**；这不是网关故障。不建议为避免此提示而全局开启自动批准。

复现：指定 `TOKENMANAGER_CLINE_CLI`（固定原生可执行文件）与上节的 `TOKENMANAGER_SOCKET_WRAPPER`，运行 `go test ./internal/inference -run '^TestClineCLI$' -count=1 -v`。

## Aider 0.86.2（Linux x86-64，实测）

按 [Aider 自定义端点说明](https://aider.chat/docs/llms/openai-compat.html)设置 `OPENAI_API_BASE=<OpenAI listener>/v1`、`OPENAI_API_KEY`，并使用 `--model openai/<逻辑模型 ID>`。普通 Aider 编码工作流由客户端解析编辑格式，不以 OpenAI 原生工具回调为必要条件。

真实 CLI 验证四件事：`ask` 模式分片回答，`--restore-chat-history` 重启后下一次上游请求仍包含前轮助手内容和只读文件，`whole` 编辑格式将固定文本实际写入唯一临时文件，SIGINT 中断在 5 秒内传到测试上游。Git、自动提交、lint、测试、shell 建议及遥测均关闭；未测试第三方编辑插件或大上下文压缩。

复现：指定 `TOKENMANAGER_AIDER_CLI`（独立环境内的 `aider` 入口）与 `TOKENMANAGER_SOCKET_WRAPPER`，运行 `go test ./internal/inference -run '^TestAiderCLI$' -count=1 -v`。测试使用自备的合成模型 metadata，使客户端无需联网刷新模型列表。

## OpenCode 与本地 GLM 路由

从 0.2.4 起，OpenCode 1.19.6 可使用本地 GLM-5.3-Flash 配置生成器。准备 Node 22+ 与 OpenAI scope 推理 Key。生成器从授权模型目录读取 `context_length` 和 `supports_vision`。输出上限取 32768 与窗口一半中的较小值；主模型与小模型均指向所选逻辑模型。普通请求默认 high，`--variant` 可选 off、low、medium、high、max。生成的配置使用环境变量引用 Key，可供 CLI 和读取同一配置的客户端使用。

~~~bash
export TOKENMANAGER_BASE_URL='http://127.0.0.1:19091/v1'
export TOKENMANAGER_MODEL='glmlocal'
read -rs -p 'TokenManager API Key: ' TOKENMANAGER_API_KEY; echo
export TOKENMANAGER_API_KEY
mkdir -p "$HOME/.config/tokenmanager"
export OPENCODE_CONFIG="$HOME/.config/tokenmanager/opencode-glm.json"
node scripts/opencode_glm_profile.mjs "$OPENCODE_CONFIG"
opencode run --variant off '你好'
~~~

示例回环地址可通过 `ssh -N -L 127.0.0.1:19091:127.0.0.1:9091 xulab@192.168.50.54` 连接。也可以使用 HTTPS 推理入口。运行 OpenCode 时保留 Key 环境变量。生成器只创建新文件；路由窗口或能力变化后，可生成新配置并切换路径。OpenCode 1.19.6 的 `run --file` 能发送 PNG 等图片；选用 MP4 会在客户端读文件阶段报错。配置只声明该入口已支持的媒体类型。

OpenCode 的标准会话头和专用 `X-OpenCode-Session-Id` 均可保持多轮路由亲和性。多个会话头同时存在时，沿用网关的标准会话头优先级。

GLM-5.3-Flash 当前映射为 off → low 加零思考预算，low → low，medium 和 high → high，max → max。
