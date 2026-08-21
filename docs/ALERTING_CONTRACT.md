# TokenManager 告警与邮件契约

状态：阶段 7 后端健康 incident、持久化对账与 Owner 管理 API 已实现；SMTP channel、durable outbox 和 Web 仍为规划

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

## 3. 邮件边界（规划）

SMTP 密码必须使用数据库外 master key 加密；投递通过 durable outbox 异步执行，支持测试发送、指数退避、冷却、故障首发和一次恢复通知。SMTP 故障不能阻塞 incident、探测或推理，邮件不得包含 Prompt、响应、完整 API Key、SMTP secret 或带凭据 URL。
