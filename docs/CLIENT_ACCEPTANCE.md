# 本地编码客户端验收

验收目标是日常编码对话：自定义本地端点、连续文本/工具回合、客户端取消。仅列出模型、SDK 单测或协议样例不足以判定一个 CLI 通过。测试只使用临时工作区、合成凭据和固定无害应答；不加载个人 profile，不接触生产端点，不让模型执行 shell。

Claude Code 的本地网关配置使用 Anthropic Messages、`ANTHROPIC_BASE_URL` 和 Claude scope 的 API Key；其专有功能不在本次验收范围。OpenCode、Cline、Aider 分开记录具体版本、所选适配器和实际覆盖；未安装、未运行、或仅查阅文档的客户端不标为已验证。

Messages 可接受客户端发出的字面查询 `?beta=true`，及普通编码对话携带的三个协商标签：`claude-code-20250219`、`mid-conversation-system-2026-04-07`、`effort-2025-11-24`。这些标记只用于协商，不原样转发上游，也不放宽正文校验；不支持的显式功能（如 thinking、output_config、对话内 system role）、其他 beta 标签、重复标签或其他查询仍应拒绝。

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
