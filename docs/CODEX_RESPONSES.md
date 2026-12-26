# Codex CLI 与无状态 Responses（本地编码子集）

实现契约：OpenAI listener 的 `POST /v1/responses` 用原有 API Key、OpenAI scope 和逻辑模型 grant 鉴权；在同一次配额、调度、复核、计量生命周期内将请求转换成一次固定的 Chat Completions 出站调用。不会转发调用者的请求头、安装/会话标识或缓存键；不把 Prompt、响应正文或工具参数写入账本。账本端点为 `responses`，只对完整、合规的上游用量按既有规则结算。

支持范围限于无状态本地编码：显式全历史、用户文本及图片输入、文本输出、客户端函数声明、并行工具参数与按 call_id 回传的结果、同步或 SSE 文本响应。网关不执行工具。需要服务端状态、远端工具、原生加密思考回放、专有推理配置或 hosted compaction 的操作明确拒绝；不把这些语义伪装成 Chat。协议参照 [Responses 流式事件](https://developers.openai.com/api/docs/guides/streaming-responses/) 和 [无状态会话](https://developers.openai.com/api/docs/guides/conversation-state/)。

## 0.2.14 独立提供商

使用 Codex 本地客户端的 `model_providers` 和 `wire_api = "responses"`。授权 Key 需要 OpenAI 范围和目标模型的访问权。模型目录从网关获取窗口与图片能力。仅用户授权的客户端函数会转发，支持单层 namespace。网关为其生成确定性的 Chat 函数名，回传时恢复原命名空间、函数名和调用 ID，名称冲突或超限时拒绝。工具仍由客户端执行。思考档位按后端适配，不向客户端伪造加密思考记录。

### 生成独立配置

设定下文三个环境变量后，用 `node scripts/codex_profile.mjs /absolute/path/to/new-directory` 创建专用目录。设置 `CODEX_HOME` 指向该目录后启动 Codex 或 app-server。目录包含 config.toml 和 models.json，使用环境变量读取凭据。不要覆盖日常账户配置。图片能力取自 `supports_vision`，默认推理强度为 medium，可选择 none、low、medium、high、xhigh。切换目标模型后重新生成目录。

Codex 的自由格式 apply_patch 使用单字段函数封装。网关只在完整接收并校验 JSON 和补丁边界后发送自定义工具输入，客户端负责进一步解析、审批和执行。历史结果按原 call_id 续轮。

## 使用 Codex CLI

在信任的终端配置 `TOKENMANAGER_BASE_URL`（OpenAI 推理入口，含 `/v1`）、`TOKENMANAGER_MODEL`（已授权的逻辑模型名）和 `TOKENMANAGER_API_KEY`。不要将密钥作为命令行参数或放入仓库。下面的 bash 示例不会回显密钥：

~~~bash
export TOKENMANAGER_BASE_URL='http://127.0.0.1:9091/v1'
export TOKENMANAGER_MODEL='logical/chat'
read -rs -p 'TokenManager API Key: ' TOKENMANAGER_API_KEY
export TOKENMANAGER_API_KEY
node scripts/codex_local.mjs --window
node scripts/codex_local.mjs
~~~

脚本用同一个 Key 查询 `/v1/models`，只采用选中逻辑模型的、全部已知后端配置所支持的 `context_length`；缺失、重复、越界或无授权时拒绝启动，不猜默认值。只接受 HTTPS（必须正常验证证书）或字面回环 IP 的 HTTP，不跟随重定向。远程 HTTP 服务应先用 SSH 转发到回环。脚本仅给当前进程设置 `model_context_window` 和约 80% 的客户端自动压缩阈值，不修改真实配置文件；脚本默认只读沙箱、按需确认，不给工具自动执行权限。`--window` 仅打印窗口，`--exec` 从标准输入读单次任务。

配置参考[官方自定义模型提供商](https://developers.openai.com/codex/config-advanced/)。连接采用 HTTP SSE，不要求 WebSocket。无状态模式由客户端维护历史和本地压缩。网关不提供 OpenAI 托管搜索、远程执行、服务端会话或加密推理回放。

## 传输与验证

同步和流式 Responses 都从上游读取 SSE。vLLM 异常断流时，内容帧中的累计用量仅代表生成进度。未收到独立用量汇总时保留准入预算，实际用量保持未知。

每次派发对 Chat 端点发一次流式调用，含 `stream_options.include_usage`；因此物理后端须支持 OpenAI Chat SSE 和实际所用的工具。同步调用从相同有界分片组装 JSON，流式调用逐事件刷新；窗口、声明、长度终止、工具调用及 usage 分开处理。生成的协议 ID 不使用物理模型名；保留客户端工具原始 call_id、参数字符串与结果关联。文本与图片请求体合计最多 256 MiB；每次回复重组文本和工具参数各最多 1 MiB；既有 SSE 单事件及整条流上限仍适用。中途畸形流不会返回成功，断开客户端会取消上游。输出前的可恢复故障可改投另一个合格后端一次，已转发的内容或工具调用不会重发。

自动化验收仅访问回环合成上游，不使用真实密钥、生产模型或用户 profile：

~~~bash
umask 077
TOKENMANAGER_CODEX_CLI="$(command -v codex)" go test ./internal/inference -run '^Test(InstalledCodexResponses|Responses)' -count=1 -v
go test ./internal/store -run '^TestResponsesMigration' -count=1
node --test scripts/codex_local.test.mjs
~~~

真实 CLI `exec/resume` 完成两轮；实际 app-server 将分片函数参数交给模拟宿主，宿主直接返回固定结果（不执行系统工具），客户端带原调用和结果再次请求并收到终稿。窗口 8,192 从已授权网关目录传到 Codex，客户端报告可用窗口 7,782。客户端在下一轮收到首段后执行 `turn/interrupt`，模拟上游直接观察到 HTTP 请求取消；另覆盖普通 HTTP 断连、交错的并行参数、只计量一次、配额、授权及失败流不报成功。这些不是对五类物理后端逐台实际生成的证明。

迁移 0018 通过重建 `logical_requests` 扩展端点枚举，复建索引和不可变保护；没有改动已发布迁移。生产更新应保留一致数据库备份并预留重建的临时磁盘空间。旧尝试/用量关联、终态摘要、预留/结算和不可变性有合成迁移回归。不应将旧程序对已升级数据库的启动当作回退方案。

上游 finish_reason=length 时，JSON 和 SSE 均返回 incomplete/max_output_tokens，工具项标为 incomplete。普通函数保留已收到的参数片段。自定义 apply_patch 保留调用 ID，input 留空，省略补丁输入事件。客户端只能执行已完整结束的工具调用。
