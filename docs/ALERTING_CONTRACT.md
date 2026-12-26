# TokenManager 告警与邮件契约

状态：阶段 7 后端健康 incident、SMTP channel、durable outbox、异步重试与 Owner 管理 API/Web 已实现

日期：2026-08-21

## 1. Incident 信号与生命周期

后端健康事件是 V1 首个告警信号源。`health_state=unhealthy` 或 `circuit_state=open` 打开 `backend_health` critical incident；后续同资源同类型异常只更新当前 incident，不创建告警风暴。`health_state=healthy AND circuit_state=closed` 或管理员停用后端会把活动 incident 标记为 resolved。

生命周期为 `open -> acknowledged -> resolved`。确认不等于恢复，后续健康恢复仍会自动 resolved；resolved 记录不可重新打开或改写，新一轮故障建立新 incident。每次 open、acknowledge、resolved 都保存 append-only incident event。

健康事件由持久化 cursor 按 id 顺序对账。进程退出、事务失败或重启不会漏过已提交的健康转换；同一批次重复执行不会建立重复 incident。对账错误写脱敏系统日志，但不阻塞健康探测或推理。

## 2. Owner 管理 API

```text
GET  /api/admin/v1/incidents
POST /api/admin/v1/incidents/{id}/acknowledge
```

列表只接受 Owner session，返回内部 Backend id、Backend 名称快照、闭集 reason、状态和时间，不返回 Backend URL/credential。确认还要求 same-origin、CSRF、`revision` CAS 和显式 Owner，并与 `incident.acknowledge` 审计处于同一事务。

## 3. SMTP 配置

Owner 管理 API：

```text
GET  /api/admin/v1/notification-settings/smtp
PUT  /api/admin/v1/notification-settings/smtp
POST /api/admin/v1/notification-settings/smtp/test
GET  /api/admin/v1/notification-deliveries
```

- SMTP 配置包含 enabled、host、port、`starttls|tls`、可选 username/password、from address 和 1–20 个收件人。只允许强制 STARTTLS 或隐式 TLS，不提供明文降级。
- password 在普通响应、日志、审计和邮件中永不返回。请求省略 password 表示保留，`null` 表示清除，字符串表示替换；username 与 password 必须同时存在或同时为空。已有密码时，主机、端口、TLS 模式或用户名发生变化，必须显式替换密码，或清空用户名并显式清除密码；否则返回 HTTP 400 `validation_failed`，不保存新版本。等价的主机拼写及仅修改收件人、发件人或启用状态可保留密码。
- 密码使用数据库外 master key 的 AES-256-GCM 加密，AAD 绑定 channel/version；数据库只保存 ciphertext、nonce、算法和 key id。
- 每次有效修改都创建不可变 channel version。已经进入 outbox 的邮件绑定当时版本，后续修改主机、收件人或凭据不会改变历史待投递消息。

## 4. Durable outbox 与投递

- incident open 与 resolved 在同一个对账事务中各至多创建一个 outbox 项；acknowledge 不发邮件。测试发送也先持久化 outbox，不在管理请求中同步连接 SMTP。
- worker 使用带过期时间的 SQLite lease 领取消息。成功写 sent 和 attempt；临时失败按 1m、5m、15m、1h、3h、6h、12h 退避，最多 8 次后进入 failed。进程在发送中退出时，lease 到期后可重试，因此 SMTP 接收方可能观察到极少量重复，邮件包含稳定 message id 便于去重。
- 邮件正文仅包含 incident id、Backend 内部 id/名称、闭集 reason、状态和 UTC 时间；不包含 Backend URL/credential、Prompt、响应、完整 API Key、SMTP secret 或调用内容。
- SMTP 故障不能回滚 incident、阻塞探测或推理；Owner 始终可从 delivery API 查看 pending/sending/sent/failed、attempt 数和脱敏错误码。

Owner 可在告警中心启用独立的探测告警规则，设置连续异常、连续恢复次数、异常持续秒数与恢复后重开冷却秒数。默认沿用健康状态转换。自定义模式按已提交的主动探测和被动失败逐次计数；停用后端立即恢复事件。规则修订、连续计数和消费位置存入 SQLite，告警阈值不改变后端调度资格。

## 0.3.0 验收要求

每次有效探测完成和每次有效被动失败分别累计一次。续领半开探测租约不得重复计入上一次结果。过载持续期间，即使健康状态未再改变，连续的 429 仍须逐次进入自定义阈值计数，且不增加状态转换记录。告警对账与邮件投递独立运行，等待 SMTP 时也应继续对账。停机须等待两个任务退出。
