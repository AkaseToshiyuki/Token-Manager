# Gemini CLI 本地协议桥

Gemini CLI 的自定义服务使用 Gemini 的 `streamGenerateContent`，不是 OpenAI Chat。客户端侧协议桥只监听 IPv4 回环，把 Gemini 文本、inlineData 图片与 MP4、客户端函数和 SSE 翻译成原网关的 Chat 请求。它不在服务器新增监听器、协议授权或数据库字段；每轮实际请求仍以已有 OpenAI scope、模型 ACL、调度、计量和账本执行。地址来自启动参数，不来自请求；只允许 HTTPS 或 HTTP 回环访问网关。客户端使用自有 Key，桥不持久化凭据、提示或响应，不执行工具，不透明重试。

验收要求：严格限制请求大小、数组和流片段；不放行托管工具、任意 URL、安全策略或不可翻译参数；取消连接应中断上游；工具结果失配不能发起生成。模型信息只采用网关已验证的窗口，不能编造精确 token 计数。Gemini CLI 0.72.0 对普通自定义模型在客户端使用固定的 1,048,576 token 基准，不能仅靠 models.get 更新压缩策略。

Gemini CLI 默认生成参数含 `topK:64`；桥将其映射至本地 Chat 后端的可选 `top_k` 扩展。只接受 1–65536 的整数，保持原值透传。不支持此扩展的后端可能拒绝，不静默删除或改成另一种采样策略。

需要 Node 22 或更新版本，并使用包含这个脚本及同目录 `gemini_wire.mjs` 的源码。先启动本地桥：

```bash
node scripts/gemini_bridge.mjs --upstream http://127.0.0.1:9091/v1 --port 8765
```

这里的上游是网关 OpenAI Base URL，不是管理面；远程使用受信任的 HTTPS 入口或 SSH 回环转发。将 `GOOGLE_GEMINI_BASE_URL=http://127.0.0.1:8765`、`GEMINI_MODEL=<获授权逻辑模型名>` 提供给 Gemini CLI，选择 API key 模式，用安全凭据来源设置 `GEMINI_API_KEY`。不要把 Key 放入 Base URL 或命令行。上游故障不会透明重试，客户端自行重试是不同请求。

在这版 Gemini CLI 中，模型信息接口正确不代表压缩阈值就已生效。对使用默认 1,048,576 基准的自定义名称，应按网关返回的**可信总窗口**设置独立 profile 的 `model.compressionThreshold`，并为输出与工具结果留空间。例如总窗口 262,144、希望在占用 75% 时尝试压缩，则为 `196608 / 1048576 = 0.1875`。若窗口未知或路由池改变，先核实，不能从模型名假设。此配置控制尝试压缩，不是精确 tokenizer、保证达到的最大上下文或真实长会话质量测量。`countTokens` 显式返回 501，客户端可能使用本地估计。Google 账号 OAuth、Vertex、托管搜索、远端附件及真实加密签名回放不在支持范围。
## 实测

Linux 下，固定版本 Gemini CLI 0.72.0 在临时工作区经桥和真实网关 handler 连接合成上游，完成 Read 工具调用、文件结果回传、第二轮文本分片；另行中断真实 CLI，模拟上游在 5 秒门限内收到取消。真实客户端会为原本无签名的函数历史补一个占位标志；只接受这个明确定义的标志，不伪造或吞掉真实签名。未使用生产模型。设置 `TOKENMANAGER_GEMINI_CLI` 指向该安装的 `bundle/gemini.js` 后运行 `umask 077; go test -race ./internal/inference -run '^TestInstalledGeminiCLI$' -count=1 -v`。需要当前 Node、Python 3、Linux Landlock ABI ≥4。
