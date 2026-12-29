# TokenManager 逻辑模型与 API Key 安全契约

状态：阶段 3 实现中；本文中标注“规划”的能力尚不可用

日期：2026-08-21

本文冻结逻辑模型目录、推理 API Key 生命周期以及推理面鉴权边界。后续数据库迁移、管理 API、Web 页面和 OpenAI/Claude 适配必须遵守本契约；改变凭据格式、权限语义、响应秘密或安全边界前必须先更新本文。

当前实现状态：LogicalModel 的 SQLite schema、事务仓库、安全投影、管理 API 与 Web 管理页，以及 API Key schema、严格格式/HMAC 摘要、可查看密文封存、事务生命周期仓库、推理 principal 鉴权、Owner 管理 API、包含 LogicalModel ACL/限额的 Web 管理页、OpenAI `GET /v1/models`、文本和函数子集 `POST /v1/chat/completions` JSON/SSE、Claude 文本和客户端工具 `POST /v1/messages` JSON/SSE、进程内严格优先队列、API Key 并发/RPM/TPM/日月 Token 限额、可信上游 usage/时间/错误计量、计费账单，以及 Owner 用量统计 API/Web 已实现；多模态/服务端工具、队列公平扩展与预计算聚合仍为规划。

## 1. 本切片范围

Claude 文本 SSE：上游只在末尾提供输入 usage 时，终态 `message_delta.usage` 同时发送累计 `input_tokens` 与 `output_tokens`，覆盖 `message_start` 中尚未知的零值；不是增量相加。兼容目标为支持该字段覆盖语义的 Anthropic 官方 SDK，依据 [MessageDeltaUsage 类型](https://github.com/anthropics/anthropic-sdk-typescript/blob/main/src/resources/messages/messages.ts) 与 [MessageStream 合并逻辑](https://github.com/anthropics/anthropic-sdk-typescript/blob/main/src/lib/MessageStream.ts)。旧客户端若只更新 output_tokens，仍会把后到输入用量显示为零，须升级客户端；不承诺旧版或任意第三方 SDK 全兼容。

本切片交付：

1. 管理员把已发现的 PhysicalModel 映射为对调用方稳定的 LogicalModel。
2. 管理员创建、查看、修改、轮换和撤销 API Key，并配置 0–10 优先级、协议 scope、逻辑模型 ACL 与基础限额。
3. API Key 用独立派生密钥加密封存；Owner 可通过显式、受 CSRF 保护且受审计的操作查看未撤销 Key，列表、普通资源响应、日志和审计均不含明文。
4. OpenAI 与 Claude listener 使用独立于管理会话的推理鉴权器。
5. `GET /v1/models` 只枚举当前 Key 可访问且存在可用目标的 LogicalModel。

以下能力仍为规划，不能因为本切片保存了配置就宣称已经执行：

- Claude/OpenAI 的服务端工具、多模态块、推理模式控制等扩展能力；已实现的客户端工具子集见 §8.3。
- 等待老化、同级 per-Key DRR、上游引擎压力端点采集；Key 基础限额执行已实现。
- Token 预计算聚合/用量 CSV、金额额度和 adjustment；价格、实时账本、内部账单 API/Web/CSV 与邮件告警已实现。
- 基于 capability 条件的路由；证据化能力元数据发现已实现。

## 2. 逻辑模型

### 2.1 标识与生命周期

- `name` 是调用方看到的模型 id，区分大小写，UTF-8 长度为 1–128 bytes。
- 首个字符必须是 ASCII 字母或数字；其余字符只允许 ASCII 字母、数字、`.`、`_`、`-`、`:`、`/`；禁止空白、控制字符、反斜线和 `..` 路径段。
- active LogicalModel 的 name 唯一；归档后名称可重新使用，但历史记录仍以不可变 id 关联。
- 创建 revision 为 1。名称、描述、enabled、目标集合或目标参数每次成功修改均使 revision 精确加 1。
- DELETE 是归档：同时禁用模型和目标，不物理删除；首个版本不提供恢复 API。

### 2.2 RouteTarget

每个 LogicalModel 至少有一个 RouteTarget 才能启用。目标引用一个现存 PhysicalModel，并通过该模型所属 Backend 间接确定上游地址和真实 model id。

目标字段：

- `physical_model_id`：不可变引用。
- `enabled`：是否参与候选集合。
- `weight`：整数 1–1000，默认 100；供规划中的负载策略使用。
- 新目标省略 `max_concurrency` 或指定 `auto_concurrency: true` 时使用后端上报容量，缺少有效上报时取 1。显式手动上限范围为 1–1024。读取目标时 `max_concurrency` 为当前生效值，`auto_concurrency` 标识其模式。
- `labels`：规划；首个 schema 不接受未定义标签。

管理员提交目标集合即明确确认这些物理模型对调用方语义等价。保存时必须验证 PhysicalModel 对应的 Backend 尚未归档；暂时探测失败或禁用后端时保留绑定。确认下线后删除目标，显式指定目标的规则保持原有范围，缺少目标时需重新选择，但 LogicalModel 只有在至少一个目标的 Backend enabled、健康未熔断且 PhysicalModel available 时才可向推理面枚举。

PATCH 对目标使用完整集合替换，并与 LogicalModel revision 在同一事务中 CAS。禁止用多次独立写入形成调用方可观察到的半配置。

## 3. API Key 格式与摘要

### 管理整数范围与历史数据

- 新建/更新 Key 和分组批量设置的非空限额必须是 1–9,007,199,254,740,991 的整数（JavaScript 安全整数）；越界返回 validation_failed，不允许静默舍入。
- 已有数据库中超出该范围的 int64 限额保留原值，不自动截断或迁移；管理只读投影将此类值编码为十进制字符串，Web 可读取并精确显示。编辑此类 Key 时必须先将该限额改为支持的整数或不限，不能直接把历史大值按浮点数写回。
- 新的过期时间必须在 Unix 毫秒 0–253402300799999（公元 9999 年末）范围内，并仍满足不早于创建时间。历史超范围日期显示为不可编辑的原始值，修正后才能提交；不修改历史数据库值。
- 已发起上游但未知 usage 的请求保留本次准入 Token 预算，且持久化后重启继续计入；不把预算伪装成实际用量或收费。未发起 attempt 的已结算请求释放 Token 预算；RPM 不回退。详见计量契约。

### 3.1 明文格式

0.2.14 起，新建和轮换使用 `<prefix>_<public-id>_<secret>`。

- Owner 可以通过 `GET /api/admin/v1/settings/api-key-prefix` 查询 `prefix` 和 `revision`，用相同字段 PUT 更新。写入校验 CSRF 和版本，版本冲突返回 409。
- 前缀默认值为 `xulabtokenplan`，必须匹配 `[A-Za-z0-9_]{1,32}`，允许内部下划线。按固定长度从尾部划分，不裁剪或折叠大小写。
- public-id 和 secret 分别是 12 和 32 个随机字节的无填充大写 Base32，共 20 和 52 个字符。解码必须检查规范形式。列表只显示签发前缀和 public-id 开头 6 位。
- 已签发的 `tm_live_<public-id>.<secret>` 仍按原来的 16 位和 43 位 Base64URL 严格解析，保留轮换重叠期。修改设置不会重写历史凭据。

随机数必须来自 `crypto/rand`。测试可以注入确定性 reader，生产代码不得降级到时间戳、UUID 或伪随机数。

### 3.2 数据库外 pepper

secret 摘要使用 HMAC-SHA-256。HMAC key 由已有数据库外 256-bit master key 通过带域分离字符串 `tokenmanager/api-key-pepper/v1` 的 HMAC-SHA-256 派生；数据库不保存该派生 key。

摘要输入使用无歧义的版本化编码：

```text
v1: tokenmanager/api-key-digest/v1 || 0x00 || public-id || 0x00 || secret
v2: tokenmanager/api-key-digest/v2 || 0x00 || complete-raw-key
```

数据库保存 32-byte digest 供推理鉴权，鉴权热路径不解密封存。验证使用 `crypto/subtle.ConstantTimeCompare`；相同 public-id 下的轮换凭据必须全部完成摘要比较后再决定结果，不能通过提前返回暴露命中位置。

### 3.3 可查看凭据封存

新格式的封存明文为 16 字节内部 public id 和 52 字节 Base32 secret，继续使用 68 字节定长明文，签发前缀加入 AAD。仅解封当前凭据时按保存的前缀恢复完整密钥，校验后才返回。旧格式保留原 AAD 和密文。

为满足 Owner 随时查看需求，创建和轮换时同时封存完整 raw key：

- 封存密钥由同一个数据库外 master key 通过独立域 `tokenmanager/api-key-encryption/v1` 派生，与 digest pepper 不复用。
- 算法固定为 AES-256-GCM，每个 credential 使用新的 96-bit CSPRNG nonce。
- AAD 用无歧义编码绑定 envelope 版本、API Key id、credential id 和 public-id，防止数据库行之间交换密文。
- SQLite 只保存派生密钥 id、版本、算法、nonce 和 ciphertext；不保存 master key、派生密钥或 raw key。
- 解密后必须重新严格解析 raw key，并校验 public-id 与 digest 均和当前行匹配；任一 metadata、AAD、密文或摘要不匹配都拒绝查看。

master key 不可用或 metadata 不匹配时，进程必须像后端凭据解密失败一样拒绝 ready，不能生成临时 pepper 导致所有 Key 失效。

## 4. API Key 资源与生命周期

### 2026-10-08 分组批量管理契约

- 分组是管理维度，不是共享配额池。每个 Key 最多属于一个组，独立计数和计费；入组/离组不改变已有权限、优先级、限额或凭据。新建 Key 后可在成员管理中加入组。
- Owner 可创建/重命名/删除分组及编辑成员；删除分组仅解除成员关系，不撤销 Key。组名大小写不敏感唯一，成员变更、重命名和批量操作需要组 revision 乐观锁。跨组移动需先移出原组。
- `GET/POST /api/admin/v1/api-key-groups`、`PATCH/DELETE /api/admin/v1/api-key-groups/{id}`、`PUT /api/admin/v1/api-key-groups/{id}/members`、`PATCH /api/admin/v1/api-key-groups/{id}/limits`；仅 Owner 会话，所有写操作检查 CSRF/Origin，响应 no-store。
- 批量限额支持并发、RPM、TPM、日/月 Token；省略字段保持原值，显式 null 表示取消该限额，正整数设置新值。必须至少提交一项。组限额操作是对当前未撤销成员的一次原子更新，不自动影响以后入组的 Key。不修改模型权限、协议、优先级或账单。
- 组更新和所有受影响 Key revision/audit 在一个事务中提交；失败全部回滚。旧 Key 编辑请求因 revision 过期返回冲突。审计仅保存资源 ID、字段名和计数，不保存凭据。
- 新请求使用更新后的限额；已受理请求不强制中断。当前进程中已运行请求、已缓存窗口和预占必须在限额切换后继续计数，不能通过批量调额重置用量；运行中不设限的 Key 后续设限也受此约束。

API Key 资源包含：

- 稳定 id、管理员可读 name、显示 prefix。
- `priority`：整数 0–10，0 最高；客户端请求不能覆盖。
- `scopes`：闭合集合 `openai`、`claude`；至少一个。
- `model_grants`：LogicalModel id 集合；空集合表示无模型权限，不表示全部权限。
- 管理接口输出的 Key 资源始终以 JSON 数组返回 `model_grants`，零授权为 `[]`。管理页面读取旧版本的显式 `null` 时仅视作零授权；缺失或其他错误类型不得作为有效授权。模型目录的加载错误不应隐藏已成功取得的 Key。
- 可空 `expires_at`（UTC Unix 毫秒）。到期条件为 `now >= expires_at`。
- 可空基础限额：`max_concurrency`、`requests_per_minute`、`tokens_per_minute`、`daily_token_limit`、`monthly_token_limit`；非空值必须为正整数。
- `status`：`active` 或 `revoked`；revoke 是终态。
- revision、created/updated/revoked 时间。

创建 Key 时同时创建首个 credential。轮换在同一事务中创建新 credential，并把现有 credential 的 `valid_until` 设置为 `now + overlap_seconds`；overlap 范围 0–86400 秒。每个 Key 同时最多两个未过期 credential，重复轮换必须先使更旧 credential 失效。查看始终返回最新的未撤销 credential；Key 已撤销时必须拒绝查看，不恢复废弃凭据。

Web 轮换表单要求显式填写重叠秒数，空白不得解释为 0；显式 0 仍表示立即使旧凭据失效。

轮换提交后禁用全部取消入口和并发生命周期动作，失败后重新读取状态并显示结果；晚到响应不能关闭其他操作或重新展示已卸载页面的秘密。秘密显示期限从第一次显示起固定为 60 秒，父组件重渲染不能延长。

修改 name、priority、scope、grant、expiry 或限额需要 revision CAS。撤销 Key 在同一事务中将资源标为 revoked、使全部 credential 失效并使 revision 加 1。没有正向鉴权缓存的首个实现必须保证撤销事务提交后的新请求立即失败；未来若加入缓存，必须在提交前定义并测试跨请求失效上限。

优先级、权限和限额在请求通过鉴权并入队时形成不可变快照；之后的管理修改只影响新请求，不抢占或改变已经开始的请求。

## 5. 数据模型不变量

新增表的最低约束：

```text
logical_models 1 --- N route_targets N --- 1 physical_models
api_keys       1 --- N api_key_credentials
api_keys       N --- N logical_models（api_key_model_grants）
api_keys       1 --- N api_key_scopes
```

- active LogicalModel name 与 active API Key name 分别唯一。
- `route_targets(logical_model_id, physical_model_id)` 唯一。
- `api_key_credentials` 的 digest 长度固定 32 bytes，nonce 长度固定 12 bytes，密文长度与固定 raw key 及 GCM tag 一致；credential 不允许物理更新 digest 或封存，只能单调缩短失效时间或设置 revoked 时间。每个 API Key 最多一个 `valid_until IS NULL AND revoked_at IS NULL` 的 current credential，由部分唯一索引保护。
- grant 只能引用未归档 LogicalModel；模型归档不删除 grant，鉴权查询通过模型 active/enabled 状态自动排除。
- 所有时间使用 UTC Unix 毫秒并由服务端生成。
- 所有配置写入与成功 audit 位于同一个 SQLite 事务；audit 只记录 id、revision、变更字段和稳定 reason，不记录名称、模型名、raw key、digest、完整 public-id、请求 body 或 Prompt。

## 6. 管理 API

管理路由继续要求管理 session；GET 校验 session，POST/PATCH/DELETE 同时执行 same-origin 与 Cookie-CSRF。V1 的 API Key 管理路由全部要求 Owner，后续 RBAC 可单独下放非明文管理权；reveal 必须始终保留显式的秘密查看权限。推理 API Key 不能调用管理路由。

```text
GET    /api/admin/v1/logical-models
POST   /api/admin/v1/logical-models
GET    /api/admin/v1/logical-models/{id}
PATCH  /api/admin/v1/logical-models/{id}
DELETE /api/admin/v1/logical-models/{id}

GET    /api/admin/v1/api-keys
POST   /api/admin/v1/api-keys
GET    /api/admin/v1/api-keys/{id}
PATCH  /api/admin/v1/api-keys/{id}
DELETE /api/admin/v1/api-keys/{id}
POST   /api/admin/v1/api-keys/{id}/rotate
POST   /api/admin/v1/api-keys/{id}/reveal
GET    /api/admin/v1/usage
GET    /api/admin/v1/pricing-plans
POST   /api/admin/v1/pricing-plans
GET    /api/admin/v1/pricing-plans/{id}
POST   /api/admin/v1/pricing-plans/{id}/versions
GET    /api/admin/v1/pricing-assignments
POST   /api/admin/v1/api-keys/{id}/pricing
```

请求必须是 strict JSON 并遵守管理 body 上限。列表响应不分页的首个实现最多允许 1000 个 active 资源；达到上限后创建返回 409，后续扩展分页前不得静默截断。

### 6.1 LogicalModel 请求

创建和 PATCH 使用目标完整集合：

```json
{
  "name": "chat-default",
  "description": "默认内部聊天模型",
  "enabled": true,
  "targets": [
    {
      "physical_model_id": "physical-model-id",
      "enabled": true,
      "weight": 100,
      "max_concurrency": 2
    }
  ]
}
```

PATCH 额外要求 `revision`；其他字段可以省略，但 `targets` 一旦出现就是完整替换。响应可以显示 Backend 名称、上游 model id 和当前 availability 的安全投影，但不得显示 Backend URL、凭据或 provider 原始响应。

### 6.2 API Key 创建与按需查看

Owner 在 API Keys 页及创建、查看、轮换后的凭据弹窗中可查看两个协议的 SDK Base URL 和完整 POST 地址。只读接口 `GET /api/admin/v1/inference-listeners` 只返回推理监听的主机与端口，停用协议为 null。通配监听在界面中使用管理页面的主机名，不沿用管理端口或 HTTPS 协议；这些是网关原生 HTTP 直连地址，不是反向代理的外部 URL，也不是上游模型地址。显示地址不代表授予权限，页面不得向推理端发送管理凭据或自动发起推理。

```json
{
  "name": "team-agent",
  "priority": 3,
  "scopes": ["openai"],
  "model_grants": ["logical-model-id"],
  "expires_at": null,
  "limits": {
    "max_concurrency": 4,
    "requests_per_minute": 60,
    "tokens_per_minute": 100000,
    "daily_token_limit": null,
    "monthly_token_limit": null
  }
}
```

创建成功返回 HTTP 201：

```json
{
  "resource": {
    "id": "api-key-id",
    "name": "team-agent",
    "prefix": "xulabtokenplan_ABCDEF…",
    "priority": 3,
    "status": "active",
    "revision": 1
  },
  "api_key": "xulabtokenplan_<public-id>_<secret>"
}
```

创建、rotate 和 reveal 成功响应可以包含 `api_key`，并必须设置 `Cache-Control: no-store`、`Pragma: no-cache` 和 `Referrer-Policy: no-referrer`。任何失败响应、列表、GET、PATCH、DELETE、审计和日志都不能包含 raw key。服务端在 JSON 编码和写出完成后清零可清零的 secret byte slice；Go string 的不可清零副本必须限制在响应组装的最短作用域。

reveal 是 POST 而不是可缓存/预取的 GET；它要求有效 Owner session、same-origin 和 Cookie-CSRF，不接受推理 API Key。成功的解密与 `api_key.reveal` audit 写入在同一个读写事务中；audit 只包含管理员 id、API Key id、credential id、request id 和结果，不含名称、prefix、public-id、digest、密文或 raw key。Web 默认隐藏 Key，仅在管理员点击查看后短暂放入内存和 DOM；关闭、Esc、离开页面或 60 秒超时都移除该值，不持久化到 localStorage、sessionStorage 或 URL。只有管理员显式点击复制时才写入系统剪贴板。

reveal 的请求体严格固定为空 JSON 对象 `{}`，未知字段、query 参数、缺少 JSON Content-Type 或空 body 都必须拒绝。

rotate 要求 `{ "revision": 2, "overlap_seconds": 300 }`，返回新 resource 与新 `api_key`；新 Key 之后仍可通过 reveal 显式查看。DELETE 要求 `{ "revision": 3 }`，成功返回 204。

## 7. 推理面鉴权

### 7.1 OpenAI listener

- 只接受一个 `Authorization` header，格式为 `Bearer <api-key>`；scheme 不区分大小写，token byte 精确匹配。
- 缺失、重复、格式错误、未知、过期或 revoked Key 均返回相同 401 envelope，并带 `WWW-Authenticate: Bearer`，避免提供枚举信号。
- 凭据本身有效但 Key 处于暂停态时返回 403 `key_paused`（0.2.9）：仅向已证明持有有效凭据的调用方区分暂停态，不计入用量、不进入排队；无效凭据不泄露暂停状态。
- 禁止 query 参数、Cookie、管理员 session 或 CSRF token 作为推理凭据。
- 在鉴权和 scope 检查完成前不得读取请求 body。

### 7.2 Claude listener

- 接受单个非空 `x-api-key` 或单个 `Authorization: Bearer <api-key>`，复用相同 principal 与 credential verifier；缺失、重复、格式错误、未知、过期或 revoked Key 统一返回 401 `authentication_error`；凭据有效但 Key 暂停返回 403 `permission_error`（与 OpenAI listener 的 `key_paused` 同义）。
- 仅使用 `x-api-key` 的模型发现请求可省略 `anthropic-version`。提供时只接受一个值 `2023-06-01` 或 [`2026-10-21`](https://platform.claude.com/docs/en/api/migration-2026-10-21)，两个版本均限本文定义的公共子集，不符合要求返回 400 `invalid_request_error`。仅接受[客户端验收](CLIENT_ACCEPTANCE.md)列出的协商标记；不接受任意 beta 扩展。
- 必须在 Key 鉴权、`claude` scope 和版本检查完成后才允许 Messages 适配器读取 body；scope 不符返回 403 `permission_error`。
- 拒绝同时使用两种凭据或在查询参数中传入凭据。仅接受下述模型查询参数和已支持的 `beta=true` 协商标记。
- 两种凭据格式均要求 `claude` scope。管理 Cookie 或只有 `openai` scope 的密钥均不能用于 Claude 接口。

### 7.3 Principal

成功鉴权生成内部只读 principal：API Key id/revision、priority、scope、model grants、limits 和 authenticated_at。上下文中不得放 raw key、secret 或 digest。每个请求只允许验证一次；协议、路由、调度和计量读取同一 principal 快照。

### 7.4 API Key 限额执行

Chat Completions 与 Messages 在完成鉴权、严格解析请求和 LogicalModel ACL 解析后、创建计量记录和进入调度队列前执行同一个进程内限额器：

- `max_concurrency` 对已接纳且尚未完成的该 Key 请求计数；完成、失败、取消和计量创建失败都必须幂等释放。
- `requests_per_minute` 使用 UTC 固定分钟半开窗口，所有已接纳请求都计数，后续失败不返还请求次数。
- `tokens_per_minute`、`daily_token_limit` 和 `monthly_token_limit` 分别使用 UTC 固定分钟、自然日和自然月半开窗口。接纳时按请求 body 估算输入 Token，并使用调用方声明的输出上限（未声明时 512）原子预占；可信上游 input+output usage 更正预算；已发起 attempt 但没有可信 usage 的终态请求保留准入预算，未发起 attempt 的终态请求释放 Token 预算。预算不是实际计量，也不进入财务账本。
- 首次访问当前窗口时从持久化 `logical_requests` 读取该 Key 的请求计数与配额 charge/预算基线，之后由单进程内存原子维护；因此进程重启不会把当前 UTC 窗口的已持久化预算清零。读取失败必须 fail closed，不能绕过限额。
- 同时配置多个限制时全部必须通过；任一预占超过上限都不创建 LogicalRequest、不进入队列、不联系上游，并返回 429 和到相应固定窗口边界的 `Retry-After`（并发限制返回短暂重试）。OpenAI 返回稳定 quota code，Claude 映射为 `rate_limit_error`。

V1 只支持单 TokenManager 进程；多个网关实例不会共享内存预占，不能以此模式共同服务同一 Key。金额额度、分布式限额、滑动窗口和管理员强制中断既有请求仍为规划。

## 8. `GET /v1/models` 与 `GET /v1/models/{name}`

OpenAI listener 的首个可用推理端点为 `GET /v1/models`：

- 要求 active、未过期且具有 `openai` scope 的 API Key。
- 只返回 grant 中 active/enabled 且至少有一个当前可用 RouteTarget 的 LogicalModel。
- 顶层 `object` 固定为 `list`；每项的 `id` 为 LogicalModel name、`object` 为 `model`、`created` 为 LogicalModel 创建时间的 Unix 秒、`owned_by` 固定为 `tokenmanager`。不暴露逻辑模型内部 id、物理 model id、Backend 名称/地址或健康细节。
- 可选扩展 `data[].context_length` 是每序列输入和生成合计的 Token 窗口，不是输出预算。只在同一快照中**所有当前可路由目标**均有已采集的运行时证据时返回其最小值；历史数据、证据缺失或无效时省略，不猜默认值。已授权模型仍可正常枚举。发现证据与 DSH 导入步骤见 [运行时上下文窗口](DSH_CONTEXT_WINDOW.md)。
- 无 grant 或目标不可用返回 200 与空 `data`，防止越权模型枚举。
- 排序按 LogicalModel name 的 byte 升序，响应 `Cache-Control: no-store`。

单模型查询沿用列表的鉴权、可路由快照和公开字段，按逻辑模型名精确匹配。名称中的斜杠可直接传入或编码为 `%2F`。未授权、目标不可用或名称不存在均返回 404 `model_not_found`。

### Claude 模型发现

Claude listener 提供 Anthropic [模型列表](https://platform.claude.com/docs/en/api/models/list)与[详情](https://platform.claude.com/docs/en/api/models/retrieve)，路径同上。使用 `x-api-key`、`claude` scope 和当前 Key 的模型授权，复用可路由快照。查询只读取目录，不调度、不访问上游、不扣推理用量。

- `data` 按逻辑模型创建时间倒序、同时间名称升序排列。支持 `limit`（默认 20，范围 1–1000）、互斥的 `after_id` 与 `before_id`，以及 `lifecycle[]` 过滤。当前目录只发布 `active` 模型。游标使用列表中的公开 ID。无效查询或不可见游标统一返回 400。
- 列表含 `first_id`、`last_id` 与 `has_more`。空页为 `data: []`，两端 ID 为 null。详情对不可见和不存在的模型统一返回 404 `not_found_error`。
- 每项 `display_name` 使用真实逻辑模型名，`id` 优先使用 Claude 专属映射，未配置时沿用原名，`created_at` 为逻辑模型创建时间。可信运行窗口映射为 `max_input_tokens`，窗口未知时为 null。未确认的输出上限与原生 Claude 能力为 null。
- [Claude Desktop 的 Gateway 模式](https://claude.com/docs/third-party/claude-desktop/gateway#models)还会筛选 Claude 模型 ID。接口返回的 DeepSeek 等非 Claude 模型可能被客户端过滤。兼容别名只表示协议入口，不声明原生 Claude 能力。

`listeners.anthropic.model_aliases` 仅影响 Claude 协议。默认将 `DeepSeek-Flash` 映射到 `claude-compat@xulab-flash`，`@` 不属于逻辑模型名字符集，确保别名和真实名称不冲突。列表仅列出授权可用模型，每个模型一项。详情与 Messages 同时接受原名和别名。Messages 先将别名还原为逻辑名，再进行授权、会话亲和、调度、计量和计费。JSON 和流式回复回显请求中的模型名。OpenAI API 不解析这些别名。

同名无权限与不存在模型在后续生成端点统一返回 404。模型在鉴权后、调度前被禁用时，运行时必须再次读取可路由快照并返回可重试的 503，而不是使用过期目标。

### 推理请求体限制

0.3.1 验收要求：Chat Completions、Responses 和 Messages 不按历史消息、输入项、内容块、工具定义、并行调用或推理历史条数拒绝请求。此规则也适用于命名空间展开、系统指令、工具结果转换、同步及流式工具输出。不得截断旧消息或丢弃工具结果来适应上游。模型的上下文窗口和能力仍取决于实际后端。工具 ID 配对、流式索引连续性、必填字段、重复键、JSON 深度、停止序列、字节预算、超时、授权和配额规则保持不变。

Chat Completions、Responses 和 Messages 在鉴权后统一检查请求体。完整 JSON 请求体上限为 256 MiB，包含历史消息和 Base64 编码后的媒体。声明长度或实读超过上限时返回 HTTP 413 与 `request_too_large`。声明超限时不读取正文，未声明长度也按相同上限截断。格式不合法仍返回 400。错误不回显正文，入口检查在入队和计费前完成。

上游 JSON 编码保留文本中的 <、>、&，重写后最多 257 MiB。重写超限返回 413 和 `request_too_large`，若已发送排队保活则在 SSE 中发送同码错误。请求不派发、不扣 Token。超限日志只记请求标识、阶段、字节数与上限。未知长度请求记录截至超限时的实读字节数。

## 8.1 `POST /v1/chat/completions` 首版兼容范围（工具扩展见 §8.3）

首个生成切片支持 llama.cpp、vLLM 和通用 OpenAI-compatible 上游共同具备的文本 Chat Completions 子集：

- strict JSON，最大 256 MiB；顶层必需 `model` 和非空 `messages`。
- message 只接受 `system`、`user`、`assistant` 的字符串 `content`，以及可选、受限长度的 `name`；工具角色、文本块及图片扩展见 §8.3，音频仍为规划。
- 支持 `stream`、`temperature`、`top_p`、`max_tokens`、`max_completion_tokens`、`stop`、`presence_penalty`、`frequency_penalty`、`seed`、`user` 和 `stream_options.include_usage`；`n` 只允许 1。
- `max_tokens` 与 `max_completion_tokens` 不能同时出现；未给输出上限时调度估算使用 512，调度估算上限为 4096，但不会私自向上游添加或缩小调用方输出限制。
- tools/tool_choice、response_format、logprobs、top_logprobs、reasoning/thinking 以及任何未知字段在 capability 系统实现前返回 400，不得静默忽略或透传。
- 入队前按稳定 model name 与 principal grants 读取 Catalog；取得容量租约后、借用凭据前再次读取。租约世代或目标已经失效时立即释放并以新快照重新排队；无权限与不存在统一 404，有授权但无实时目标返回 503。
- 当前容量租约饱和后进入最多 4096 个 waiter、累计 estimated work 不超过 1,048,576 的进程内中央队列，使用 API Key priority 0–10（数字越小越优先，同级按 Key 轮次，同 Key FIFO）；任一队列上限触发时返回 429 和 `Retry-After: 1`，排队超时且尚未发送流头时返回 504。
- 选定目标后以精确 Backend revision 借用凭据并重写请求 `model` 为真实上游 id；响应 JSON/SSE 中的 `model` 必须重写回稳定 LogicalModel name。
- JSON 响应最大 16 MiB；SSE 单事件最大 1 MiB、总流最大 64 MiB，派发后执行限时 10 分钟，排队单独计时。
- 上游错误正文和 header 不透传。首个客户端字节前返回稳定 OpenAI error envelope；已发送模型事件后不透明重试。仅收到空开场标记时可以切换一次合格后端，排队保活不影响切换。详见架构文档第 13 节。
- Messages 和 Responses 过滤掉的推理片段仍可通过上游累计用量更新进度。只有成功写出的可见文本或工具调用才计入流式首末 Token。交付前失败或取消时保留可信用量，应收为零。
- 三种协议统一按输入 Token 数限制计量中的缓存命中数。上游报告的非负命中数超过输入时，计量取输入总数，客户端字段仍按协议单独校验。若后续分片更正了输入总数，旧的命中数随之失效。
- 三种协议读取上游 Chat SSE 时，以首个完整的 `[DONE]` 事件为边界，立即停止读取并按协议校验、结算，不等待 HTTP 响应体关闭。结束标记之后的字节不参与解析。仅收到结束标记时按空响应处理，有合格备用后端时允许一次改投，否则返回上游错误。带有合法结束帧的空文本仍可成功。
- 当前切片不保存 Prompt 或响应正文。可信上游精确 usage 和请求/attempt 时间已经落库；per-Key 基础限额已在入队前执行，tokenizer/估算来源、透明故障改投、等待老化和同级 per-Key DRR 仍为规划。

## 8.2 `POST /v1/messages` 首版兼容范围（工具扩展见 §8.3）

Claude listener 的生成请求按 §7.2 核验版本和凭据，并把支持的 Messages 内容翻译到后端 OpenAI-compatible Chat Completions：

- strict JSON 最大 256 MiB；必需 `model`、1–1,000,000 的 `max_tokens` 和非空 `messages`。
- `system` 支持字符串或文本块。消息支持 `user`、`assistant`，支持文本、图片、工具调用和结果，详见 §8.3。桌面端可在普通消息之后插入纯文本 `system` 消息（包括末尾），保留原始顺序。首条系统指令仍使用顶层 `system`。工具调用与对应结果之间不能插入系统消息。
- Messages 的 `thinking.type` 支持 adaptive、enabled、disabled，`output_config.effort` 支持 low、medium、high、xhigh、max，网关额外接受 minimal。按实际目标的推理规则转换，显式关闭与正档位冲突返回 400。不会伪造 Claude 思考块、签名或精确的推理预算。
- 客户端函数工具可省略 `type` 或使用 `type: "custom"`。`defer_loading` 作为加载提示，Chat Completions 直接携带当前请求声明的函数定义。Claude 客户端的延迟加载占位符 `DeferredToolPlaceholder` 不可执行，仅在 `defer_loading:true` 时移除该占位符。工具结果里的 `tool_reference` 转为工具名称文本，不增加任何工具授权。其他未支持的扩展字段返回 400。
- 支持 `stream`、`temperature`、`top_p`、最多四项非空 `stop_sequences` 和受限 `metadata.user_id`；`top_k`、service_tier、container、mcp_servers 等未知或不可可靠翻译的字段返回 400。
- 请求翻译为上游 `/v1/chat/completions`：system 成为首条 system message，`max_tokens`、采样参数、stop 与 user id 做等义字段映射；真实物理 model id 只存在于受限上游请求。
- 非流式响应映射为 `type: message`、`role: assistant`、单个 text content block、逻辑 model name、stop reason/sequence 与 input/output usage；只接受一个文本 choice。对外 `id` 使用上游 id 的单向摘要派生为 `msg_…`，不原样暴露上游标识。
- 流式请求强制向兼容上游请求 usage，响应使用命名 SSE，顺序为 `message_start`、`content_block_start`、零或多个 `content_block_delta`、`content_block_stop`、`message_delta`、`message_stop`；上游 `[DONE]` 不暴露。OpenAI usage 通常只在末尾可得，因此首个 `message_start.usage.input_tokens` 暂为 0，末尾累计 output tokens 会进入 `message_delta`，完整 input/output usage 同时进入内部精确计量。
- 与 OpenAI 代理复用实时双重 Catalog 检查、API Key priority 队列、容量租约、精确 Backend revision 凭据借用、SSRF/DNS rebinding 防护以及 派发后 10 分钟执行限时。
- 错误使用 Claude `type: error` envelope；上游正文、header、物理模型、Backend 拓扑、Prompt 与响应正文不进入错误、普通日志或持久化。

### Claude Desktop 联网搜索

桌面端内置 WebSearch 另发仅声明 `web_search_20250305` 的子请求。网关只对这种单独请求提供适配，普通同名函数仍由客户端执行。模型决定是否搜索，单个子请求至多执行一次。只接受 auto、any 或点名 web_search，混用其他工具、域名限制、位置和其他不支持的选项直接拒绝。保留模型授权、调度、模型用量与计费。搜索服务自身费用不计入模型用量。

在网关同一网络命名空间运行 [SearXNG](https://docs.searxng.org/dev/search_api.html)，在 SearXNG 的 `search.formats` 中启用 `json`，将其回环端口填入 `listeners.anthropic.web_search_port`（1024–65535）。默认 0 表示关闭，返回 400 `web_search_unavailable`。仅向固定回环服务 `http://127.0.0.1:<port>/search` POST 表单 `q=搜索词&format=json`，不带凭据、消息历史或客户端请求头，不使用代理、不跟随重定向。搜索词由模型生成，可能包含用户数据，启用前应确认服务的数据处理范围。最长 10 秒，最大响应 1 MiB。读取 results 中的 title、url 和 content，最多取 10 条。结果是外部数据，网关不会访问返回的链接。

JSON 和 SSE 使用 `server_tool_use`、`web_search_tool_result` 和来源摘要，供桌面端的上层会话继续回答。服务不可用时在结果块返回 `unavailable`，不伪造搜索结果。此模式不支持 Anthropic 加密搜索历史回放、动态筛选或多次自主搜索。

### 8.3 Harness 工具互操作（实现验收契约）

除上节单独启用的 Claude Desktop 联网搜索外，工具由客户端执行。网关不访问工具提供的 URL 或代存会话。每一轮携带完整消息历史并重新走同一个鉴权、配额、模型授权与调度入口。

- OpenAI Chat：接受字符串和纯文本块、developer 消息、`store:false`、函数定义、选择策略和并行选项。assistant 的 `tool_calls` 与 tool 消息中的 `tool_call_id` 保持关联；SSE 原样保留调用索引、ID 和参数分片，只重写逻辑模型及按客户端偏好隐藏 usage。拒绝 `store:true`。
- Claude Messages：把字符串/文本块、客户端工具定义、`tool_use` 与紧随其后的 `tool_result` 翻译为同一 Chat 上游的原生字段；返回工具名、调用 ID 和对象参数。流式输出按 Messages 顺序发送块，用 `input_json_delta.partial_json` 输出参数，正常完结才发送 `message_stop`。上游并行分片必须按调用索引隔离，翻译时保证下游块依次关闭。
- 常规请求受 256 MiB、深度和重复键检查限制。图片扩展见下节。音频、其他服务端工具、存储会话、扩展 thinking 及无法可靠映射的选项不冒充支持。上游需要自身支持函数调用；仅能枚举模型不等于能调用工具。
- Chat 允许在 assistant 历史中回送兼容后端已有的字符串 `reasoning_content`（如 Qwen 工具轮）；它与消息同样只在请求内存中使用，不开启推理模式。Claude 客户端工具/块的有效 ephemeral cache hint 仅作为提示接受，不承诺缓存或缓存计费；错误工具结果映射为带 `Tool error: ` 前缀的文本。Claude 工具流累计参数不超过 1 MiB；第一路分片即时发出，其余交错调用在第一路闭合后依次发出。
- 参考：[OpenAI 函数调用](https://developers.openai.com/api/docs/guides/function-calling)、[Claude 工具定义](https://platform.claude.com/docs/en/agents-and-tools/tool-use/define-tools)、[Claude 流事件](https://platform.claude.com/docs/en/build-with-claude/streaming)。

#### OpenAI Chat 图片输入

Chat Completions 的 user 消息可混排文本、内联 `image_url`（PNG、JPEG、WebP、GIF）和 `video_url`（base64 MP4）。保持原顺序。整包最多 256 MiB；仅接受内联媒体。按每条请求的全部历史统计图像和视频数。目标须明确支持所需的每种能力（`vision`、`video`），路由目标的显式声明优先于模型发现。图片数量上限由后端决定，路由器不按张数筛选或删图。旧策略字段 `max_images` 仅保留读写兼容。视频仍按目标策略 `max_videos` 检查，省略时为 1。Chat、Responses 和 Messages 收到可识别的图片数量超限错误时，保留上游 400 或 422，返回 `image_limit_exceeded`、实际发送的图片数及后端明确给出的上限，不推测上限或回显原始错误。已开始排队推流的请求使用现有流内错误事件。媒体正文不入日志或账本，最终 Token 用量使用上游计量。

上游结构化的上下文超限、输出预算超限、媒体参数错误等可识别输入错误返回 4xx 和固定的脱敏原因。凭据错误、目标配置错误与无法归因的拒绝保留网关错误语义。

调度只将带图请求交给启用视觉的目标。目标沿用「标签与能力」中的视觉设置以及后端模型目录明确上报的输入模态。vLLM 实例未上报时，在确认实例可接收图片后对该路由目标启用视觉。无可用视觉目标时返回 `vision_unavailable`。纯文本会话仍可使用其他目标。

#### DSH 普通追问的思考历史回传

Chat 请求仅在 assistant 消息上支持 DSH/pi-ai 回放的三个字符串字段 `reasoning_content`、`reasoning`、`reasoning_text`，以及 `reasoning_details` 数组。保留上游原有字段名和 JSON 值，不依赖回合中是否有工具，不将思考拼入可见回答，不开启服务端推理模式。
数组中的每一项只接受 `reasoning.text`（字符串 text，可选 signature）、`reasoning.summary`（字符串 summary）、`reasoning.encrypted`（字符串 data）；共用可选元数据为 id、format、非负整数 index。其余未知字段、角色门禁、总量/深度约束和不记录正文的约定不变。不支持的顶层 reasoning 设置仍返回 400。

## 9. 错误与安全响应

管理 API 使用稳定 envelope：

```json
{"error":{"code":"revision_conflict","message":"资源已被其他操作修改"}}
```

最低状态映射：

| HTTP | code | 场景 |
|---|---|---|
| 400 | `validation_failed` | 名称、priority、scope、grant、limit 或目标非法 |
| 401 | `invalid_api_key` | 推理凭据缺失或无效 |
| 403 | `scope_denied` | 有效 Key 没有所需协议 scope |
| 403 | `key_paused` | 凭据有效但 Key 已暂停（0.2.9） |
| 404 | `logical_model_not_found` / `api_key_not_found` | 管理资源不存在或已归档 |
| 409 | `resource_conflict` | 名称重复或达到资源上限 |
| 409 | `revision_conflict` | CAS 失败 |
| 503 | `model_unavailable` | 已授权模型当前没有可路由目标（规划中的生成端点） |

访问日志只能包含 request id、listener、method、路由模板、status、duration 和经过授权的 API Key 显示 prefix。禁止记录 Authorization、x-api-key、Cookie、query、body、Prompt、响应正文、digest 或完整 public-id。

## 10. 必须通过的测试

运行中调整限额：所有正式 API Key（包括当前不限额的 Key）持续维护并发与 UTC 分钟/日/月窗口，请求进入时载入持久化基线并预留估算 Token，完成时校正实际 Token。新启用或降低限额不得漏算已有请求；基线读取失败时拒绝准入。窗口内仅首次载入基线，不因分组修改重置计数；无 API Key ID 的开发 principal 保持不限额旁路。

- 格式解析拒绝所有长度、分隔符、字符集和重复 header 变体；不存在的 public-id 也执行固定形状摘要工作。
- 10,000 次生成无 public-id/secret 重复；故障 reader 不产生部分资源。
- 数据库、WAL、日志、审计、错误和普通资源响应均不含 raw key。
- 创建/rotate/reveal 密钥响应禁止缓存；普通资源响应不含明文；reveal 有 CSRF、Owner、完整性和审计测试，撤销后不可查看。
- overlap 为 0 和正数的边界、第三次轮换和 revoke 立即生效。
- priority 只接受 0–10；空 grant 无权限；scope 与模型 ACL 矩阵完整覆盖。
- LogicalModel 目标完整替换原子提交；stale revision 不丢失并发修改。
- 被禁用、归档、unavailable、unhealthy 或熔断的目标不会出现在 `GET /v1/models`。
- 管理 Cookie 不能访问推理端点，API Key 不能访问管理端点。
- 并发 authenticate/revoke/rotate 在 race detector 下通过，无数据竞争或认证窗口超出事务提交点。

### 0.2.15 等待通知

OpenAI 和 Claude 监听器各自的 GET /v1/queue 使用与推理相同的鉴权和 scope，只返回当前 Key 在该协议的等待项 items。每项含随机 ticket、position、reason（key_concurrency 或 backend_capacity）、waited_ms 和 estimated_start_at。ticket 独立于管理面重排 ID，不可用于鉴权。离队后移除，空列表不表示请求已经成功。客户端可用脚本 scripts/queue_watch.mjs 监视。

Chat、Responses 和 Messages 流式请求等待时发送 SSE 注释保活。请求头 X-TokenManager-Queue: status 可订阅即时及周期性注释，格式为冒号、空格、tm_queue、空格、单行 JSON。注释不得进入模型历史、首 Token 或用量。普通 SDK 可跳过注释。发送首个注释后 HTTP 200 已提交，后续异常用协议内错误帧结束。非流式请求不提前发送任何字节。客户端自身的读取或总超时仍然有效。

设置 TOKENMANAGER_BASE_URL（HTTPS 或回环 HTTP，含 /v1）、TOKENMANAGER_API_KEY，在另一个终端运行 `node scripts/queue_watch.mjs`。默认每 2 秒检查一次，变更时才打印。Claude 入口另设 TOKENMANAGER_PROTOCOL=claude。加 --once 单次读取。原生客户端是否在界面显示等待详情取决于客户端适配，不向流里插入助手消息。

### CoAnyModel 推理档位发现

OpenAI 的模型列表和详情仅在所有当前可路由目标均使用 vLLM DeepSeek-V4.1-Flash 映射时公开 `reasoning_efforts`，依次为 `none`、`minimal`、`low`、`medium`、`high`、`xhigh`、`max`。混合能力的路由省略该字段。模型发现沿用已有的 Key 授权，不返回物理目标名称。CoAnyModel 重新检测模型后可选择 Max；选择模型默认时不传档位。
