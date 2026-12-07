# Codex CLI 与无状态 Responses（本地编码子集）

实现契约：OpenAI listener 的 `POST /v1/responses` 用原有 API Key、OpenAI scope 和逻辑模型 grant 鉴权；在同一次配额、调度、复核、计量生命周期内将请求转换成一次固定的 Chat Completions 出站调用。不会转发调用者的请求头、安装/会话标识或缓存键；不把 Prompt、响应正文或工具参数写入账本。账本端点为 `responses`，只对完整、合规的上游用量按既有规则结算。

支持范围限于无状态本地编码：显式全历史、用户文本及图片输入、文本输出、客户端函数声明、并行工具参数与按 call_id 回传的结果、同步或 SSE 文本响应。网关不执行工具。需要服务端状态、远端工具、原生加密思考回放、专有推理配置或 hosted compaction 的操作明确拒绝；不把这些语义伪装成 Chat。协议参照 [Responses 流式事件](https://developers.openai.com/api/docs/guides/streaming-responses/) 和 [无状态会话](https://developers.openai.com/api/docs/guides/conversation-state/)。

## 使用 Codex CLI（已验收 0.170.0）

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

在 Codex 0.170.0，脚本选择 `wire_api="responses"`、禁用 web search、多代理命名空间、goals 和原生推理摘要。基本函数式本地工具（含 shell 接口）仍可声明；权限和执行归客户端管理。手工设置时可参考[官方配置字段](https://developers.openai.com/codex/config-reference/)。在其他版本、模型或后端上，额外的 namespace、custom/apply_patch、托管工具、非文本输入、原生 reasoning 或 Responses 状态 ID 可能被拒绝；本次不提供 WebSocket、`/responses/compact`、保存/检索响应或远程执行工具。Codex 首包携带的 `include:["reasoning.encrypted_content"]` 只表示“如有则返回”；本转换不产生或伪造它，遇到非空上游思考内容明确失败。需要关闭本地后端的显式思考输出或使用非思考模型。是否会自动摘要还取决于客户端的路由/策略及模型能力，不应由目录读取成功推断。

## 传输与验证

每个被接纳请求只对 Chat 端点发一次流式调用，含 `stream_options.include_usage`；因此物理后端须支持 OpenAI Chat SSE 和实际所用的工具。同步调用从相同有界分片组装 JSON，流式调用逐事件刷新；窗口、声明、长度终止、工具调用及 usage 分开处理。生成的协议 ID 不使用物理模型名；保留客户端工具原始 call_id、参数字符串与结果关联。文本部分 1 MiB，含图片请求共 16 MiB；每次回复重组文本和工具参数各最多 1 MiB；既有 SSE 单事件及整条流上限仍适用。中途畸形流不会返回成功，断开客户端会取消上游，不做自动重发。

自动化验收仅访问回环合成上游，不使用真实密钥、生产模型或用户 profile：

~~~bash
umask 077
TOKENMANAGER_CODEX_CLI="$(command -v codex)" go test ./internal/inference -run '^Test(InstalledCodexResponses|Responses)' -count=1 -v
go test ./internal/store -run '^TestResponsesMigration' -count=1
node --test scripts/codex_local.test.mjs
~~~

真实 CLI `exec/resume` 完成两轮；实际 app-server 将分片函数参数交给模拟宿主，宿主直接返回固定结果（不执行系统工具），客户端带原调用和结果再次请求并收到终稿。窗口 8,192 从已授权网关目录传到 Codex，客户端报告可用窗口 7,782。客户端在下一轮收到首段后执行 `turn/interrupt`，模拟上游直接观察到 HTTP 请求取消；另覆盖普通 HTTP 断连、交错的并行参数、只计量一次、配额、授权及失败流不报成功。这些不是对五类物理后端逐台实际生成的证明。

迁移 0018 通过重建 `logical_requests` 扩展端点枚举，复建索引和不可变保护；没有改动已发布迁移。生产更新应保留一致数据库备份并预留重建的临时磁盘空间。旧尝试/用量关联、终态摘要、预留/结算和不可变性有合成迁移回归。不应将旧程序对已升级数据库的启动当作回退方案。

上游 finish_reason=length 时，JSON 和 SSE 均返回 incomplete/max_output_tokens。保留已收到的函数参数片段并将工具项标为 incomplete；客户端只能执行已完整结束的函数调用。
