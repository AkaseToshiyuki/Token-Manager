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

## Cline CLI 3.0.76（Linux x86-64，实测）

选择 [OpenAI Compatible provider](https://docs.cline.bot/provider-config/openai-compatible)，Base URL 为 OpenAI listener 的 `/v1`，使用 OpenAI scope 密钥和授权逻辑模型 ID。这次走官方命令行的 `cline auth --provider openai-compatible` 和 `--baseurl` 配置，而非 VS Code 扩展。日常使用时通过安全的交互流程保存密钥，别把真实密钥写入 shell 历史。

实际 `--plan --auto-approve false` 保留工具审批。通过 PTY 对唯一已知的 `read_files` 和唯一临时文件路径回复一次许可；若出现其他工具、参数或第二次审批，测试终止。真实 CLI 返回文件内容、关联原始工具调用、保留上文、显示最终流式文本；SIGINT 时上游在 5 秒内取消。**纯非交互且未批准时，Cline 返回“需要 TTY 审批”的工具结果**；这不是网关故障。不建议为避免此提示而全局开启自动批准。

复现：指定 `TOKENMANAGER_CLINE_CLI`（固定原生可执行文件）与上节的 `TOKENMANAGER_SOCKET_WRAPPER`，运行 `go test ./internal/inference -run '^TestClineCLI$' -count=1 -v`。

## Aider 0.86.2（Linux x86-64，实测）

按 [Aider 自定义端点说明](https://aider.chat/docs/llms/openai-compat.html)设置 `OPENAI_API_BASE=<OpenAI listener>/v1`、`OPENAI_API_KEY`，并使用 `--model openai/<逻辑模型 ID>`。普通 Aider 编码工作流由客户端解析编辑格式，不以 OpenAI 原生工具回调为必要条件。

真实 CLI 验证四件事：`ask` 模式分片回答，`--restore-chat-history` 重启后下一次上游请求仍包含前轮助手内容和只读文件，`whole` 编辑格式将固定文本实际写入唯一临时文件，SIGINT 中断在 5 秒内传到测试上游。Git、自动提交、lint、测试、shell 建议及遥测均关闭；未测试第三方编辑插件或大上下文压缩。

复现：指定 `TOKENMANAGER_AIDER_CLI`（独立环境内的 `aider` 入口）与 `TOKENMANAGER_SOCKET_WRAPPER`，运行 `go test ./internal/inference -run '^TestAiderCLI$' -count=1 -v`。测试使用自备的合成模型 metadata，使客户端无需联网刷新模型列表。
