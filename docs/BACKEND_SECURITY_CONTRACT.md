# TokenManager 后端目录与安全探测契约

状态：阶段 2 后端目录、探测、健康状态机与安全模型能力元数据已实现；手工能力覆盖和引擎压力端点采集仍为规划

日期：2026-08-16

本文冻结 TokenManager 阶段 2 首个垂直切片的外部行为、安全边界和验收口径。实现、测试、管理 API 和后续 Web 页面必须遵守本契约；若需要改变本文中的行为，应先更新本文并单独评审，再修改代码。

## 1. 范围与完成定义

首个垂直切片必须形成以下完整路径：

1. 已登录 Owner 创建或测试一个 Backend。
2. TokenManager 校验并规范化 URL，通过防 SSRF 的专用客户端连接目标。
3. 系统按管理员选择或自动证据确定 provider。
4. 系统检查健康并通过 `/v1/models` 建立 PhysicalModel 清单。
5. 后台 monitor 持续检查启用 Backend，记录当前状态和状态转换历史。
6. 管理员可读取、修改、禁用和归档 Backend；重启后目录和历史保持一致。

本切片支持 `llama_cpp`、`vllm` 和 `generic_openai`，以及无认证和 Bearer 认证的 HTTP/HTTPS 后端。

以下内容不在本切片内：

- LogicalModel、RouteTarget 和路由规则。
- 能力合成推理、CapabilitySet 和手工能力覆盖。
- `/slots`、`/load`、`/metrics` 压力采集和负载评分。
- OpenAI/Claude 推理代理、API Key 和业务流量熔断。

## 2. Backend URL 契约

### 2.1 输入格式

管理 API 只接受绝对 URL，必须满足：

- scheme 只能是 `http` 或 `https`，大小写规范化为小写。
- 必须有 hostname；hostname 规范化为小写。
- DNS 名只能使用 ASCII。国际化域名必须由调用方先转换为显式 punycode。
- DNS 名总长不超过 253 bytes；每个 label 不超过 63 bytes，只允许字母、数字和中划线，且 label 不能以中划线开头或结尾。
- 允许 IPv4、无 zone 的 IPv6、`localhost` 和合法 DNS 名。
- 非标准整数、八进制或十六进制 IPv4 表示法必须拒绝，例如 `2130706433` 和 `0177.0.0.1`。
- port 必须为 1–65535；省略时分别使用 HTTP 80 或 HTTPS 443。
- path 只能为空或 `/`。
- 禁止 userinfo、query、fragment、反斜线、控制字符、authority 中的 percent encoding 和 URL 中的凭据。
- 禁止 IPv6 zone，例如 `[fe80::1%eth0]`。

管理 Web 页面可以把用户明确输入的 `localhost:8000` 补全为 `http://localhost:8000`，但必须在提交前展示补全结果。管理 API 本身不得猜测 scheme。

### 2.2 规范化

校验成功后只保存 canonical URL：

- scheme 和 DNS hostname 使用小写。
- 移除 DNS hostname 最末尾的一个根标签点。
- 移除空 path 和末尾 `/`。
- 移除默认端口 `:80` 或 `:443`。
- IPv6 使用标准方括号表示；IPv4-mapped IPv6 先规范化为 IPv4。

例如：

| 输入 | canonical URL |
|---|---|
| `HTTP://LOCALHOST:8000/` | `http://localhost:8000` |
| `https://model.internal.:443` | `https://model.internal` |
| `http://[::1]:8080/` | `http://[::1]:8080` |

同一 canonical URL 在未归档 Backend 中只能出现一次。反向代理 path prefix 不属于本切片，不得用字符串拼接变相支持。

## 3. 出站网络与 SSRF 防护

### 3.1 默认允许范围

默认静态 allowlist 为：

- `127.0.0.0/8`
- `::1/128`
- `10.0.0.0/8`
- `172.16.0.0/12`
- `192.168.0.0/16`
- `fc00::/7`

管理员可通过静态配置额外加入 CIDR。动态 Backend 数据不能扩大 allowlist；修改 allowlist 必须修改进程配置并重启。显式 allowlist 也不能覆盖永久拒绝范围。

### 3.2 永久拒绝范围

以下目标无条件拒绝：

- IPv4 unspecified/reserved：`0.0.0.0/8`、`192.0.0.0/24`、`240.0.0.0/4`。
- IPv4 link-local：`169.254.0.0/16`。
- IPv4 multicast：`224.0.0.0/4`。
- IPv6 unspecified：`::/128`。
- IPv6 link-local：`fe80::/10`。
- IPv6 multicast：`ff00::/8`。
- AWS IPv6 metadata：`fd00:ec2::254/128`。
- Alibaba metadata：`100.100.100.200/32`。

`0.0.0.0` 是监听地址，不是合法 Backend 目标。用户应改用 `localhost`、`127.0.0.1` 或实际网卡地址。

### 3.3 DNS 与 DNS rebinding

DNS 解析和连接必须同时执行策略，不能只在保存时检查：

1. 保存、测试或修改 URL 时解析一次，验证当前全部地址。
2. 每次建立新 TCP 连接时重新解析。
3. 将 IPv4-mapped IPv6 规范化后，逐个应用永久 denylist 和静态 allowlist。
4. 只要一个 DNS 结果被拒绝，本次连接整体失败；不得从混合结果中挑选一个地址继续。
5. Dial 必须使用已经验证的 IP 字面量，不得再次以 hostname 交给系统 dialer。
6. HTTP `Host` 和 HTTPS SNI/证书校验仍使用原始 canonical hostname。

每个 Backend 使用独立 `http.Transport`。配置 revision 变化、禁用或归档时必须关闭该 Transport 的 idle connections。已建立连接可以使用至响应完成，但不得转移到新配置。

不得通过 DNS 缓存绕过上述重新校验。测试必须可注入 resolver、clock 和 dialer，不能依赖真实公网 DNS。

### 3.4 HTTP 客户端限制

所有 provider adapter 只能使用 TokenManager 提供的受限 ProbeClient：

- 禁用 `HTTP_PROXY`、`HTTPS_PROXY` 和 `NO_PROXY` 环境代理。
- 不跟随任何 3xx；返回 `upstream_redirect_forbidden`。
- adapter 只能提交代码内定义的相对 path，不得提交任意 origin 或使用用户输入拼接 path。
- 禁止把 Backend 响应 header、body 或完整 URL 写入日志和审计。
- 认证只能发往 canonical origin；由于重定向被禁用，不存在跨 origin 转发。
- 使用系统 CA 和标准 hostname 校验；不得提供 `insecure_skip_verify`。
- 首切片不支持自定义 CA、客户端证书或代理。

冻结超时与大小上限：

| 项目 | 上限 |
|---|---:|
| DNS | 2 秒 |
| TCP connect | 2 秒 |
| TLS handshake | 3 秒 |
| response header | 5 秒 |
| 单个 HTTP probe | 8 秒 |
| 一次复合 test/probe | 20 秒 |
| health/fingerprint body | 64 KiB |
| `/v1/models` body | 2 MiB |
| 单次发现模型数 | 10,000 |

调用方 context 更早取消时必须立即取消 DNS、连接和读取。响应超过上限时停止读取并关闭响应体。

### 3.5 推理流式 HTTP 通道

推理代理复用 3.1–3.4 节的 canonical origin、逐连接 DNS/IP 校验、禁用环境代理、系统 CA、禁止重定向和凭据边界，但与短时 ProbeClient 使用独立 Transport/连接池：

- 首个实现只允许代码内固定的 `POST /v1/chat/completions`，不接受 query、fragment 或调用方提供的任意 header/path。
- 客户端 JSON 请求体为 1 字节至 256 MiB，上游重写后最多 257 MiB；协议层先完成 strict JSON 校验和 model 重写，再把 byte slice 借给传输层。
- 调用方 context 必须带未来 deadline，且剩余时间不超过 10 分钟；取消或 deadline 必须关闭上游请求与响应体。
- DNS、connect、TLS 上限继续分别为 2/2/3 秒；推理专用 response header 上限为 10 分钟，实际仍受调用方更早 deadline 限制。
- 响应体不在传输层缓存，只在回调生命周期内借用 `io.Reader`；协议层负责 JSON/SSE 单事件边界、总响应上限和脱敏 model 重写。
- 回调错误、上游正文、响应 header 和完整 URL不得进入返回 error；传输层只返回稳定错误分类。
- 推理 Transport 在单次调用结束时关闭 idle connections。Backend revision、enabled 和凭据必须在网络调用前通过 `WithEnabledCredentialAtRevision` 再校验，借用凭据覆盖整个网络回调并在返回后清零。

此安全流式传输通道已实现并通过取消、重定向、deadline、大小边界和错误脱敏测试；Chat Completions handler 接线完成前仍不得写成对外已可用。

## 4. Backend 凭据 envelope

### 4.1 支持类型

首切片只支持：

- `none`
- `bearer`

Bearer secret 必须为 1–4096 bytes，不能包含 ASCII 控制字符或空白。发送格式固定为：

```text
Authorization: Bearer <secret>
```

不得允许管理员提供任意 header 名，也不得在 base URL 中嵌入凭据。

### 4.2 主密钥生命周期

静态配置增加 `security.master_key_path`。主密钥为 CSPRNG 生成的 32 raw bytes，父目录权限不得宽于 0700，文件权限必须为 0600。

启动行为：

1. key 文件与数据库 key id 均不存在：以 `O_CREATE|O_EXCL` 原子创建 key 文件，并记录 key id。
2. key 文件存在、数据库 key id 不存在：校验文件权限和长度后采用该 key，并记录 key id。
3. 数据库 key id 存在、key 文件不存在、长度错误或 key id 不匹配：启动失败关闭。

key id 为主密钥 SHA-256 的前 16 bytes 十六进制编码，不是秘密。生成或加载失败不得回退到伪随机值。Stage 8 的备份必须同时包含数据库与主密钥文件。

### 4.3 加密格式

凭据使用 AES-256-GCM：

- envelope version：`1`
- algorithm：`aes-256-gcm`
- nonce：每次加密由 CSPRNG 新生成 12 bytes
- AAD：`tokenmanager/backend-credential/v1\x00<backend_id>\x00<credential_type>`

数据库保存 `key_id`、`envelope_version`、`algorithm`、`nonce` 和包含认证 tag 的 ciphertext。明文只在解密和构造单次请求期间存在；使用后应尽力清零临时 byte slice。

首切片不实现 key rotation，但 schema 必须保留 key id 和 envelope version，禁止日后覆盖历史格式含义。

### 4.4 API 读写语义

创建 Bearer 凭据：

```json
{"credential":{"type":"bearer","secret":"example"}}
```

响应只返回：

```json
{"credential":{"type":"bearer","configured":true}}
```

PATCH 行为：

- 省略 `credential`：仅当目的端不变或没有已保存凭据时，保留当前配置。已有 Bearer 时，更改规范化后的协议、主机或端口必须显式替换或清除凭据；否则返回 HTTP 400 `validation_failed`，不探测、不保存，也不推进 revision。此规则包括禁用草稿。仅变更名称、provider 或将等价的 `/v1` 地址规范化不要求重新输入凭据。
- `{"credential":{"type":"none"}}`：删除凭据。
- 提交新的 Bearer：使用新 nonce 重新加密并替换。

secret 不得出现在读取响应、错误、日志、指标、审计、provider evidence 或测试快照中。

## 5. 数据模型

所有时间保存为 UTC Unix 毫秒整数，与现有管理员表保持一致。建议迁移包含以下表：

### 5.1 `backends`

核心字段：

- `id TEXT PRIMARY KEY`
- `name TEXT NOT NULL COLLATE NOCASE`
- `base_url TEXT NOT NULL`
- `configured_provider TEXT NOT NULL`
- `effective_provider TEXT`
- `provider_confidence TEXT`
- `enabled INTEGER NOT NULL`
- `revision INTEGER NOT NULL DEFAULT 1`
- `created_at`、`updated_at`、`archived_at`

provider 枚举为 `auto`、`llama_cpp`、`vllm`、`generic_openai`；confidence 枚举为 `high`、`medium`、`low`。active name 和 active canonical URL 分别使用 partial unique index，条件为 `archived_at IS NULL`。

启用状态还必须保存当前 revision 的持久化验证证明：

- `verified_revision` 只允许等于已启用 Backend 的当前 `revision`。
- 启用采用同一短事务内的“禁用暂存 -> 写入健康、完整模型快照和 provider evidence -> 最终启用”两阶段写入；单条直接 INSERT/UPDATE 不能制造已验证的启用记录。
- probe 模式的最终启用要求同 revision 的 `healthy`/`degraded`、`closed`、成功探测时间、模型发现水位，以及 `auto` 模式下与 effective provider/confidence 相符的类型化证据。
- 已验证 Backend 只修改名称时允许 carry 模式：配置、凭据、健康与模型水位保持不变，旧 revision 的有效 provider evidence 在事务内复制到新 revision；其他字段不得借 carry 绕过新探测。
- 从旧版本升级时，所有缺少上述证明的启用记录一律隔离为 disabled、revision 加一，并追加稳定 reason 的健康事件和审计记录；不能根据旧 provider 字段猜测其已验证。

### 5.2 `backend_credentials`

以 `backend_id` 为主键并外键关联 Backend，包含 4.3 节定义的 credential type 和 envelope 字段。归档不删除密文；只有显式清除或未来物理清理流程才能删除。

### 5.3 `physical_models`

核心字段：

- `id TEXT PRIMARY KEY`
- `backend_id TEXT NOT NULL`
- `upstream_model_id TEXT NOT NULL`
- `owned_by TEXT NOT NULL DEFAULT ''`
- `availability TEXT NOT NULL`
- `first_seen_at`、`last_seen_at`、`unavailable_since`
- 有界且脱敏的 `metadata_json`

唯一键为 `(backend_id, upstream_model_id)`，模型 id 区分大小写。availability 只允许 `available` 和 `unavailable`。

### 5.4 `backend_health`

每个 Backend 一行，包含：

- health state 和 circuit state
- `consecutive_failures`、`consecutive_successes`
- `last_probe_at`、`last_success_at`、`last_latency_ms`
- `last_reason_code`、`circuit_open_until`
- probe 开始时捕获的 `backend_revision`
- 单调递增的 `state_version`，初值为 1

配置 revision 与 probe 捕获值不一致时不得更新当前状态。`state_version` 是健康状态自己的乐观锁：每次被接受的健康写入（包括状态未变化的成功探测、配置 revision 推进和禁用重置）都必须恰好加 1；只更新模型发现水位不得改变它。

`last_discovery_at` 是单调不减的完整模型快照水位。配置、凭据、禁用或归档不会清除或回退该水位；新连接边界可以接受与旧水位相同毫秒的完整快照，但不能接受更早快照。从旧 schema 升级时，以该 Backend 已有 PhysicalModel 的最大 `last_seen_at` 回填水位。

### 5.5 `backend_health_events`

只在 health 或 circuit 状态变化时追加，包含旧/新状态、旧/新 circuit、稳定 reason code 和 observed time。不得保存响应正文或异常原文。

### 5.6 `provider_evidence`

保存 provider、证据 source/code、confidence、observed/expiry time 和最大 256 bytes 的脱敏 summary。不得保存 `/props`、`/version` 或 `/v1/models` 原始 body。

source/code 使用闭合集合，summary 由受信 adapter 生成并限制为 256 bytes。时间必须为 UTC Unix 毫秒，expiry 若存在必须晚于 observed time。自动识别至少需要一条与 effective provider、confidence 和当前 Backend revision 相符的 canonical evidence；手工 provider 可以保存 mismatch evidence 供展示，但证据不得覆盖管理员选择。

## 6. CRUD 与并发契约

### 6.1 Revision

Backend 创建时 revision 为 1。每次配置变更，包括 name、URL、provider、credential、enabled 和 archive，必须在同一事务中使 revision 加 1。

PATCH 必须携带调用方最后读取的 revision。数据库 UPDATE 使用 `WHERE id = ? AND revision = ? AND archived_at IS NULL`；影响行数不是 1 时返回 `revision_conflict`，不得覆盖较新配置。

后台 probe 捕获 revision 后再执行网络 I/O。持久化结果时必须重新比较 revision；若已变化，丢弃结果并返回/记录 `stale_probe_result`，不能将其计为健康失败。

读取探测凭据也必须绑定捕获的 revision。管理面的“测试修改并启用”可以读取同 revision 的 disabled Backend；后台 monitor 和业务转发只能读取同 revision 且仍为 enabled 的 Backend。数据库读取完成后才调用借用凭据的 callback，callback 返回后立即清零明文；callback 错误必须折叠为稳定错误，不能把 secret 带入日志或响应。

### 6.2 创建和连接测试

- `POST /backends/test` 对未保存配置执行 URL、SSRF、provider、health 和 discovery 检查，不持久化 Backend 或凭据。
- 创建 `enabled:true` Backend 必须先在事务外完成同样 probe；成功后在一个短事务中写 Backend、加密凭据、模型清单、初始健康和 audit。
- 创建 `enabled:false` Backend 可跳过网络 probe，保存为 disabled 草稿；effective provider 可以为空。
- URL、configured provider 或 credential 发生变化时，如果结果仍为 enabled，PATCH 必须先 probe 再提交。
- 从 disabled 变为 enabled 时必须先 probe。
- 只修改 name 不需要网络请求。
- 将目标状态改为 disabled 时，name、URL、provider 和 credential 的组合修改必须在一次 revision 和一个事务内完成，不得先修改启用记录再另行禁用。
- 对已经启用且配置、凭据和 enabled 均无变化的 verified update 返回 `no_changes`；周期健康/发现刷新走独立的 revision/state CAS，不借配置更新接口伪造变更。

如果 probe 成功但数据库事务失败，只能留下无状态的远端读取，不能留下部分 Backend。任何 DNS、TLS 或 HTTP 操作都不能位于 SQLite 事务内。

### 6.3 禁用与归档

- `enabled:false` 立即把当前 health 设为 `disabled`、停止新 probe 并关闭 idle connections。
- 再次启用从 `unknown/closed` 开始，不沿用禁用前连续计数。
- DELETE 是可恢复的 archive，不物理删除 Backend、凭据、PhysicalModel、health 或历史。
- 归档同时禁用 Backend、增加 revision、设置 `archived_at`、停止 monitor 并关闭 idle connections。
- 默认列表不返回归档 Backend；首切片不提供恢复 API。

配置写入和对应成功 audit 必须位于同一事务。目录仓库自身始终追加内置 audit；可选扩展 hook 只能在其后追加，不能替换或关闭内置 audit。任一 audit 写入失败必须回滚整个配置事务。audit 只记录 actor、Backend id、revision、变更字段名、结果和 reason code，不记录 secret 或完整 URL。

## 7. Provider 与模型发现

### 2026-10-08 Server 兼容扩展契约

- 新增 `sglang` provider，支持手工选择及自动识别。探测顺序为 SGLang、vLLM、llama.cpp、通用 OpenAI-compatible，防止通用 `/version` 响应抢先误判。
- SGLang 指纹读取 `/model_info`，仅在 404/405 时回退 `/get_model_info`；验证 `model_path`、`tokenizer_path`、`is_generation`、`preferred_sampling_params` 的类型，不保存其原始内容。仅凭路径名称或模型名称不得匹配。
- SGLang 健康优先 `/ready`（200），旧版 404/405 回退 `/health`（200）。新版本 `/health` 可能触发上游内部健康生成，因此优先使用 readiness；健康和模型目录不是模型级生成能力的实测证明。
- 三类服务使用 `/v1/models` 发现和 `/v1/chat/completions` JSON/SSE 转发；对外 Claude 仍是现有纯文本转换子集，不承诺工具、多模态或所有扩展端点。
- 规范根地址和带 `/v1` 的 API base 地址均应避免重复拼接 `/v1`，不得放宽固定 origin、重定向和内网地址校验。
- 扩充 provider 枚举采用增量迁移，不修改历史迁移；重建表仅在启动迁移专用连接中暂时关闭外键并启用 legacy rename，保留索引/触发器/数据，提交前检查全部外键，结束后恢复连接 pragma；失败整体回滚。
- 官方基线：[SGLang v0.4.9.post6 HTTP server](https://github.com/sgl-project/sglang/blob/v0.4.9.post6/python/sglang/srt/entrypoints/http_server.py)、[SGLang OpenAI API](https://docs.sglang.io/docs/basic_usage/openai_api)、[llama.cpp server](https://github.com/ggml-org/llama.cpp/blob/master/tools/server/README.md)、[vLLM OpenAI-compatible server](https://docs.vllm.ai/en/latest/serving/openai_compatible_server/)。测试使用冻结字段的合成响应；真实 GPU 服务验收另行标注。

### 7.1 Provider 接口边界

adapter 不得直接获得任意 `http.Client` 或 base URL。接口语义为：

```go
type ProbeClient interface {
    Get(ctx context.Context, path string, maxBodyBytes int64) (HTTPResponse, error)
}

type Adapter interface {
    Kind() Kind
    Fingerprint(context.Context, ProbeClient) (Detection, error)
    CheckHealth(context.Context, ProbeClient) (HealthObservation, error)
    DiscoverModels(context.Context, ProbeClient) (Discovery, error)
}
```

ProbeClient 固定 origin、认证、安全 dial、TLS、redirect、timeout 和 body limit。adapter 提供的 path 是受信代码常量。

### 7.2 自动识别

`configured_provider` 非 `auto` 时，管理员选择始终为 effective provider；自动证据只用于显示 mismatch warning，不能自动覆盖。

`auto` 按以下顺序检测：

1. SGLang：`GET /model_info`（404/405 回退 `/get_model_info`）符合上述字段契约，记录 high confidence。
2. vLLM：`GET /version` 返回已验证的 vLLM version JSON，记录 high confidence。
3. llama.cpp：`GET /props` 返回 contract fixture 验证过的单模型 slot 属性，或 router 特有的 `role=router`、布尔 `models_autoload`、非负 `max_instances` 与零上下文模板形状，记录 high confidence。router 全局属性绝不产生模型运行窗证据；探测不调用加载接口。见[后端互操作验收](BACKEND_INTEROP.md)。
4. generic：`GET /v1/models` 满足 7.4 节最小结构，记录 low confidence。
5. 均不满足时返回 `provider_detection_inconclusive`，不凭模型名称猜测。

adapter contract fixture 必须记录测试目标的精确 release/tag/commit；CI 禁止使用 `latest` 镜像或漂移的主分支作为唯一证据。未知额外 JSON 字段可以忽略，但已冻结必需字段和类型不能静默变化。

### 7.3 健康端点

| provider | 请求 | 成功条件 |
|---|---|---|
| llama.cpp | `GET /health` | 200，且 bounded JSON 表示 `status=ok` |
| vLLM | `GET /health` | 任意 2xx；body 可以为空 |
| SGLang | `GET /ready`，404/405 回退 `/health` | 200；body 可以为空 |
| generic | `GET /v1/models` | 2xx 且满足最小模型列表结构 |

llama.cpp 的 503 loading、传输/TLS/timeout、5xx 和无效必需结构为 hard failure。401/403 为认证/配置 hard failure。429 表示 `overloaded`，进入 degraded，但不增加 circuit hard-failure streak。

不支持的可选 `/slots`、`/load` 或 `/metrics` 不影响本切片健康结论。

### 7.4 模型能力元数据

每次完整 `/v1/models` 发现都会为物理模型生成一份有界、allowlist 的 `metadata`，普通管理响应可以读取，推理响应不会暴露。当前自动识别范围为：

- `openai_models`：完整解析 OpenAI-compatible 模型列表后标记为 `supported`；
- `chat_completions` 与 `streaming`：仅对已识别为 llama.cpp、vLLM 或 SGLang 的服务按 provider contract 标记为 `supported/medium`，通用 OpenAI-compatible（含以此模式接入的 Ollama、LM Studio）保持 `unknown`；
- `tool_calling` 与 `vision`：没有受控模型级证据时必须保持 `unknown`，禁止根据模型名称猜测；
- `context_window_tokens`：只接受 `/v1/models` 中 allowlist 的正整数 `max_model_len`、`context_length` 或 `meta.n_ctx_train`，范围为 1–2,147,483,647；不存在或格式无效时省略。
- 上述旧字段是管理面的模型卡信息，不能证明运行时限额。独立的 `runtime_context_window` 仅存有来源的有效运行窗口（同一整数范围）：vLLM / SGLang 每个模型的 `max_model_len`，或单模型 llama.cpp 已有许可端点 `/props` 的 `default_generation_settings.n_ctx`（已是每槽值）。不保存配置原文，不为通用兼容后端推测运行时证据。

每项能力保存 `state`、`source` 和 `confidence`。元数据不得复制未知上游字段、响应正文、URL 或凭据；同一份完整发现快照原子更新模型可用性和能力元数据。手工覆盖、合成推理探测以及基于 capability 的路由仍为规划。

### 7.5 `/v1/models` 最小结构

发现成功必须满足：

- 顶层是 JSON object。
- `data` 是 array。
- 每项是 object，且含 1–512 bytes 的非空 string `id`。
- `owned_by` 若存在必须是最大 256 bytes 的 string。
- 同一响应不能包含重复 id。
- 模型数和 body 不超过 3.4 节上限。

可以忽略未知字段，但不能持久化未筛选的原始 item。`id` 不得作为文件路径或 URL 使用。

### 7.5 对账

只有成功解析完整快照后才开始事务：

1. 新 id 插入为 available，并设置 first/last seen。
2. 已存在 id 更新 last seen 并恢复 available。
3. 成功完整快照中缺失的模型以及归档后端的实例在事务内删除，同时移除路由目标并更新逻辑模型修订号。计量外键只保留历史所需的内部 ID。
4. 失败、超时、取消、过大、重复 id 或畸形响应不改变旧模型 availability。

周期发现默认每 60 秒执行并带 ±20% jitter；管理员 probe 立即执行。首切片不从模型名称推断 tools、vision、context length 或其他能力。

## 8. 健康与熔断状态机

### 8.1 枚举

health state：

- `unknown`
- `healthy`
- `degraded`
- `unhealthy`
- `disabled`

circuit state：

- `closed`
- `open`
- `half_open`

`draining` 要求业务 inflight 语义，留到调度阶段，不在本切片伪实现。

### 8.2 信号分类

hard failure：

- DNS、CIDR policy、connect、TLS、timeout 和断连。
- 健康端点 5xx 或 provider 明确定义的 not-ready。
- 401/403、404 和其他不符合 provider contract 的响应。
- 必需响应超过大小或 JSON/字段类型无效。

soft overload：

- 429；设置 degraded reason `overloaded`，清零 success 和 hard-failure streak，不单独打开 circuit。

success 必须满足 7.3 节对应条件。discovery 失败不改变 llama.cpp/vLLM health；generic 因使用模型列表作为健康端点而共享结果。

### 8.3 转换

初始或重新启用：

```text
health=unknown, circuit=closed, failures=0, successes=0
```

确定性转换：

- 每个 hard failure 把 success streak 清零，并把 hard-failure streak 加 1。
- 每个 success 把 hard-failure streak 清零，并把 success streak 加 1；进入 healthy 后两个计数均清零。
- soft overload 把两个 streak 清零。下表未列出的同类信号保持当前 health/circuit 状态。

| 当前状态 | 信号 | 新状态 |
|---|---|---|
| unknown | success | healthy/closed，计数清零 |
| unknown | 第 1–2 次连续 hard failure | unknown/closed |
| healthy | 第 1 次连续 hard failure | degraded/closed |
| degraded | 第 1–2 次连续 hard failure | degraded/closed |
| 任意非 disabled | 第 3 次连续 hard failure | unhealthy/open |
| degraded | 第 1 次连续 success | degraded/closed |
| degraded | 第 2 次连续 success | healthy/closed，计数清零 |
| healthy | success | healthy/closed，计数清零 |
| unknown/healthy | soft overload | degraded/closed |
| open cooldown 到期 | 获取 probe permit | unhealthy/half_open |
| half_open | 第 1 次 success | degraded/half_open |
| half_open | 第 2 次 success | healthy/closed，计数清零 |
| half_open | hard failure | unhealthy/open，重置 cooldown |
| 任意 | disable/archive | disabled/closed，计数清零 |

open cooldown 初始为 15 秒。half-open 同一 Backend 同时只允许一个 probe；其他请求不得并发试探。Stage 3 接入业务流量前必须另行冻结业务请求是否取得 half-open permit，本切片的 permit 只用于主动探测。

### 8.4 调度与持久化

- healthy Backend 默认每 5 秒探测，±20% jitter。
- degraded 仍按 5 秒探测。
- open 在 cooldown 到期前不发健康请求。
- monitor 全局最多 8 个并发 probe；每个 Backend 最多 1 个。
- 管理测试、创建/更新验证和周期 monitor 共用同一个进程级协调器。获取顺序固定为 per-Backend permit（无持久化 id 的测试跳过）再获取全局 permit；未取得 permit 时不得开始状态事务或网络请求。
- jitter source 和 clock 必须可注入，测试使用固定 seed/虚拟时钟。
- monitor 启动失败影响进程 readiness；单个或全部 Backend unhealthy 不影响 `/readyz`。
- 只在状态/circuit 转换时追加 event；当前 health 行可在每次 probe 后短事务更新。
- last reason 只能保存稳定枚举，不保存 `error.Error()`、目标 URL 或响应内容。

主动健康探测采用两段短事务，网络 I/O 永远位于事务之外：

1. 协调器取得 permit 后，`BeginProbe` 读取仍 active、enabled 且 `verified_revision=revision` 的 Backend 和健康行，捕获 `backend_revision`、`state_version`、完整状态及精确的 `circuit_open_until`。
2. open 且 cooldown 未到时不发 HTTP；cooldown 到期后，`BeginProbe` 以完整 compare-and-swap（CAS）将 circuit 改为 half-open 并写入 30 秒租约。已经存在且未过期的 half-open 租约拒绝第二个 probe；过期租约可由下一次 `BeginProbe` 原子续领。
3. 网络结束后，`CompleteProbe` 必须同时比较 Backend 仍 active/enabled/verified、`backend_revision`、`state_version`、health/circuit/counters 以及精确租约截止时间。任一字段不符均返回 `stale_probe_result`，不计为失败，也不覆盖新结果。
4. half-open 完成结果只有在租约截止时间之前才可提交；即使期间没有其他 probe 续领，过期结果也必须拒绝。
5. 每次接受的完成结果将 `state_version` 恰好加 1，并更新 probe time、latency、稳定 reason 和状态机字段；只有 health 或 circuit 实际转换才追加事件。

`BeginProbe` 返回的 probe attempt 是不透明能力对象，其内部绑定 Backend id、revision、state version、捕获状态和租约；调用方不得自行构造或修改。所有持久化时间先截断为 UTC Unix 毫秒，CAS 必须比较数据库中保存的精确毫秒值。读取凭据使用 attempt 捕获的 revision，并且只能通过“仍启用且仍验证”的借用接口完成。

monitor 使用最小堆安排下一次任务：健康探测默认 5 秒 ±20%，完整模型发现默认 60 秒 ±20%。进程重启后从数据库中的 open/half-open 截止时间恢复，不通过内存状态跳过既有 cooldown；open 未到期时仅重新排期，不发网络请求。shutdown 会先取消调度和在途 HTTP，因 context 取消的结果不写健康状态，全部 worker 退出后才允许关闭数据库。

## 9. 管理 API

### 9.1 路由

```text
GET    /api/admin/v1/backends
POST   /api/admin/v1/backends/test
POST   /api/admin/v1/backends
GET    /api/admin/v1/backends/{id}
PATCH  /api/admin/v1/backends/{id}
DELETE /api/admin/v1/backends/{id}
POST   /api/admin/v1/backends/{id}/probe
GET    /api/admin/v1/backends/{id}/models
GET    /api/admin/v1/backends/{id}/health-events
```

所有路由要求有效管理员 session。GET 只校验 session；POST、PATCH、DELETE 必须复用阶段 1 的 same-origin 与 Cookie-CSRF 校验。管理 Cookie 不能在推理 listener 使用。

JSON 请求必须为 `application/json`、拒绝未知字段并遵守管理请求体上限。探测入口全局最多 8 个并发；无 permit 时返回 429 和 `Retry-After`。

### 9.2 创建请求

```json
{
  "name": "local-vllm",
  "base_url": "http://localhost:8000",
  "provider": "auto",
  "enabled": true,
  "credential": {"type": "none"}
}
```

成功返回 201 和 Backend resource。测试返回 200，但不包含 secret、不建立 Backend，也不返回上游原始 body。

测试响应只包含可提交验证快照的安全投影：effective provider、confidence、health state/reason/latency、模型数量以及类型化 evidence；不返回模型端点原始字段、响应 header/body 或 Bearer。管理员确认创建时服务端必须重新探测，不能把客户端回传的 test 响应当作可信证明。

### 9.3 PATCH 请求

PATCH 至少包含 revision 和一个变更字段：

```json
{
  "revision": 3,
  "enabled": false
}
```

成功返回 200 和新 revision。空 PATCH、未知字段或试图修改 id/timestamp/effective provider/health 均返回 validation error。

PATCH 是字段级部分更新：省略字段保持原值；`credential` 省略表示 preserve，`{"type":"none"}` 表示 clear，`{"type":"bearer","secret":"..."}` 表示 replace。目标为 disabled 时配置和凭据在一个 revision 内提交且不发网络请求；连接边界改变后清除旧 effective provider/confidence。目标为 enabled 时，只有单独改名可 carry 已有证明，其他连接、provider、credential 或 disabled→enabled 变化必须先重新探测再以 CAS 提交。

`POST /backends/{id}/probe` 不增加配置 revision：它按当前 revision 先执行一次持久化健康探测；仅当健康结果可用时再执行完整模型发现。hard failure 会保存健康结果并返回对应 502/504，取消和 stale 结果不伪造失败。该入口和后台 monitor 共用 per-Backend/global permit。

### 9.4 管理 Web 页面

“后端服务”页面通过本节管理 API 提供列表、连接测试、创建、编辑、启停、立即探测和归档。页面必须继续使用阶段 1 的管理员 session 与 Cookie-CSRF，不能把管理员 Cookie 用于推理接口，也不能把 Bearer 明文写入 localStorage、日志或页面资源状态。

Bearer 输入在每次测试或提交完成后清空。编辑时资源只显示凭据是否已配置；默认选择 preserve，只有管理员明确选择无鉴权或重新输入 Bearer 时才执行 clear/replace。页面提交 revision，并在 `revision_conflict` 后重新读取目录，避免以旧页面状态覆盖新配置。

### 9.5 Resource 最小响应

```json
{
  "id": "backend-id",
  "name": "local-vllm",
  "base_url": "http://localhost:8000",
  "configured_provider": "auto",
  "effective_provider": "vllm",
  "provider_confidence": "high",
  "credential": {"type": "none", "configured": false},
  "enabled": true,
  "revision": 1,
  "health": {
    "state": "healthy",
    "circuit": "closed",
    "last_probe_at": 1786867200000,
    "last_reason_code": "probe_ok"
  },
  "model_summary": {"available": 1, "unavailable": 0},
  "created_at": 1786867200000,
  "updated_at": 1786867200000
}
```

归档成功返回 204。列表默认排除归档项，首切片不接受 `include_archived`。

模型和健康事件读取使用有界游标分页：`limit` 默认 100、范围 1–200；模型以 `(upstream_model_id,id)` 升序并使用不透明 cursor，健康事件以 id 倒序并使用 `before_id`。非法、重复或未知 query 参数返回 `validation_failed`。响应分别为 `{"items":[],"next_cursor":null}` 与 `{"items":[],"next_before_id":null}`。

### 9.6 错误 envelope 与状态码

沿用阶段 1：

```json
{"error":{"code":"destination_not_allowed","message":"后端地址不在允许的网络范围内"}}
```

冻结错误码：

| HTTP | code | 场景 |
|---:|---|---|
| 400 | `invalid_json` | JSON 非法、重复文档或未知字段 |
| 400 | `validation_failed` | 名称、provider、credential 或 revision 无效 |
| 400 | `invalid_backend_url` | URL 语法或 canonical 规则不满足 |
| 401 | `unauthorized` | 无有效管理员 session |
| 403 | `csrf_invalid` | origin/CSRF 校验失败 |
| 404 | `backend_not_found` | Backend 不存在或已归档 |
| 409 | `backend_conflict` | active name 或 URL 重复 |
| 409 | `revision_conflict` | 乐观锁失败 |
| 409 | `stale_probe_result` | probe 期间配置已改变 |
| 409 | `no_changes` | PATCH 或 verified update 没有产生配置变化 |
| 413 | `body_too_large` | 管理请求体超过限制 |
| 422 | `destination_not_allowed` | DNS/IP 不符合出站策略 |
| 422 | `provider_detection_inconclusive` | auto 无法确定兼容 provider |
| 429 | `probe_busy` | probe 并发上限 |
| 502 | `upstream_unreachable` | DNS 后的连接失败或断连 |
| 502 | `upstream_tls_error` | TLS/SNI/证书错误 |
| 502 | `upstream_redirect_forbidden` | 上游返回重定向 |
| 502 | `upstream_invalid_response` | 状态、大小或响应结构无效 |
| 504 | `upstream_timeout` | probe 超时 |
| 500 | `internal_error` | 存储、加密或未分类内部错误 |

对外 message 使用稳定中文，不拼接底层错误、解析内容、IP 列表、credential 或 URL。详细内部错误只允许以脱敏 reason code 和 request id 关联。

## 10. Provider 官方基线

实现与 fixture 应依据固定版本的官方接口，不依据模型名称或非官方兼容实现猜测：

- llama.cpp server：<https://github.com/ggml-org/llama.cpp/blob/master/tools/server/README.md>
- vLLM OpenAI-compatible server：<https://docs.vllm.ai/en/latest/serving/openai_compatible_server/>
- vLLM metrics：<https://docs.vllm.ai/en/latest/usage/metrics/>

`master` 和 `latest` 链接只用于人工阅读。仓库 contract manifest 必须记录实际测试所用 tag/commit、镜像 digest、冻结字段和采集日期。

## 11. 自动化测试矩阵

### 11.1 URL 与 SSRF 单元测试

必须接受：

- `http://localhost:8000`
- `http://127.0.0.1:8000`
- `http://10.0.0.2:8000`
- `https://192.168.1.20`
- `http://[::1]:8080`
- 解析结果全部位于 allowlist 的内部 DNS 名

必须拒绝：

- 缺失 scheme、`file:`、`gopher:`、`ftp:`。
- userinfo、query、fragment、path prefix、控制字符、反斜线。
- `0.0.0.0`、link-local、multicast、metadata 地址。
- 未显式放行的公网或 CGNAT 地址。
- IPv6 zone、畸形括号、无效/越界 port。
- 同时解析为允许和拒绝 IP 的 DNS 名。

### 11.2 DNS rebinding 与 HTTP 安全测试

- 保存时允许、dial 时变成拒绝 IP，必须在 dial 前失败。
- resolver 返回允许 IP，验证实际 dial 参数为该 IP 字面量。
- HTTPS dial IP 时 SNI 和证书 hostname 仍为原始 hostname。
- 环境设置恶意 `HTTP_PROXY` 时仍直连已验证 IP。
- 301/302/307/308 指向允许或 metadata 地址均不跟随。
- redirect、Host 变化和错误响应不会泄露 Authorization。
- DNS、connect、TLS、header、body 和总 deadline 分别可确定性触发。
- 超限 body 会停止读取并关闭连接。
- revision 变化会关闭 idle connections，旧 probe 结果被丢弃。

### 11.3 凭据测试

- AES-GCM round-trip；同一明文两次产生不同 nonce/ciphertext。
- 修改 backend id、credential type、nonce、ciphertext 或 AAD 后解密失败。
- 错误 key、缺 key、错误权限和错误长度均失败关闭。
- create/update/clear/omitted-preserve 语义准确。
- DB dump、API、日志、audit、错误和 test fixture 中均无 secret。
- Bearer 只发往固定 canonical origin。

### 11.4 Catalog 与事务测试

- CRUD、revision 单调递增、stale PATCH 冲突。
- active name/URL 唯一，archive 后可复用。
- archive 保留 credential、模型和事件，默认查询不可见。
- probe 成功而 DB/audit 写失败时没有部分资源。
- 并发 PATCH 只有一个 revision 成功。
- 归档或修改发生在 probe 中途时，结果不能复活/覆盖资源。

### 11.5 Provider contract tests

每类 provider 使用 bounded golden fixture 和可编程 fake upstream 覆盖：

- llama.cpp `/props`、200 health、503 loading、models。
- vLLM `/version`、空 body 200 health、models。
- generic valid models 和无标准 health 的回退。
- none/Bearer、HTTP/受信 CA 的 HTTPS。
- auto high/low confidence、检测不确定、手工 override mismatch。
- 可选端点 404/501 不误判核心健康。
- 畸形 JSON、错误字段类型、重复 id、模型过多和 oversized body。

### 11.6 Discovery 对账测试

- 首次插入、重复快照幂等、last seen 更新。
- 完整快照缺失的模型从目录删除，保留账单和请求历史。
- 重新发现同名模型时分配新 ID，需重新绑定路由。
- timeout、取消、5xx、invalid/partial JSON 不改变旧 availability。
- 模型 id 大小写不同视为不同模型。
- 一次事务中的模型更新或 audit 失败全部回滚。

### 11.7 健康状态机与 monitor 测试

使用虚拟时钟和固定 jitter 覆盖：

- unknown 首次成功。
- 连续 1/2/3 次 hard failure。
- degraded 连续 1/2 次恢复。
- open cooldown、单一 half-open permit、成功恢复和失败重开。
- 429 soft overload 不打开 circuit。
- disable/enable、archive、revision 变化。
- 全局 8 个和 per-Backend 1 个并发上限。
- monitor shutdown 取消在途请求且不在 DB 关闭后写入。
- 全部 Backend unhealthy 时管理面仍 ready。

### 11.8 管理 API 与安全测试

- 所有 endpoint 的 session/CSRF/origin 矩阵。
- strict JSON、Content-Type、body 上限和稳定错误 envelope。
- test 不持久化，create/probe 正确持久化。
- secret 永不回显；响应仅显示 configured 状态。
- 201/200/204、404、409、422、429、502、504 映射。
- access log 不包含 query、body、Authorization、Backend credential 或上游正文。
- `go test -race ./...` 下无 monitor、Transport 或状态机数据竞争。

## 12. 首切片发布门禁

只有同时满足以下条件，才能把该垂直切片标记为完成：

- URL/SSRF、envelope、provider、discovery、状态机和管理 API 测试全部通过。
- 至少一个冻结版本 llama.cpp 和一个冻结版本 vLLM contract fixture 通过。
- HTTP、Bearer、受信 CA 的 HTTPS 样例通过。
- 3 次失败、2 次恢复和 half-open 使用虚拟时钟确定性验证。
- 重启后 Backend、模型、当前健康和历史保持一致。
- DB、日志、audit、API 和测试输出秘密扫描无明文 credential。
- `go test ./...`、`go test -race ./...`、`go vet ./...` 和完整工程检查通过。

### 会话负载采样

启用的 vLLM 后端通过主动健康检查后，可在同一探测许可和凭据借用范围内追加一次固定路径 GET /metrics。此操作使用独立的 750 毫秒上限和既有 2 MiB 响应体上限。健康延迟只计健康检查，采样错误不计入熔断。健康结果通过修订校验后，仅向调度器发布运行数、等待数及对应的后端标识和修订。运行数和等待数按引擎配对累加，缺项、重复或歧义样本丢弃。采样正文和标签不持久化。对外指标读取仍受独立的共享配置和推理鉴权约束。
