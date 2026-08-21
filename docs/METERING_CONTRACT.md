# TokenManager 请求计量契约

状态：阶段 5 实时代理计量；聚合、管理查询、限额和计费接线仍为规划

日期：2026-08-21

## 1. 计量对象

每次通过鉴权、scope、模型 ACL 且成功解析 LogicalModel 的调用形成一个 `logical_request`。无效凭据、无 scope、越权/不存在模型以及请求 JSON 正文不进入计量库，避免建立凭据枚举旁路或保存攻击者控制的高基数字符串。

一次实际向后端发送的请求形成一个 `backend_attempt`。未来首 Token 前透明改投会增加 attempt，但仍只对应一个 logical request 和至多一条面向调用方的 usage record。

`usage_record` 是后续限额与计费的输入，必须与 logical request 最终结算在同一个短事务内写入，并以 request id 唯一约束保证不会重复计量。

## 2. 生命周期

1. Catalog 返回授权模型快照后、进入调度队列前创建 logical request，保存 accepted/queued 时间。
2. 取得当前世代租约并再次通过 Catalog 复核后创建 backend attempt，同时把 logical request 标记为 dispatched。
3. 协议层观察首个客户端字节、最终 usage、完成或错误；代理结束时单事务完成 attempt、logical request 和可用的 usage record。
4. 终态为 `succeeded`、`failed` 或 `canceled`，不可回到活动状态。重复提交完全相同的终态结果是幂等操作；不同结果冲突必须拒绝。
5. 进程异常退出留下的 `queued`、`dispatched` 或 `streaming` 记录由启动恢复任务标记为 failed（规划），不得伪造 usage。

## 3. Token 与精确度

Token 来源闭合集合：

- `upstream`：可信后端的 OpenAI-compatible usage；精确度为 `exact`。
- `tokenizer`：与物理模型版本匹配的本地 tokenizer；规划。
- `observed_estimate`：仅依据已发送文本增量的明确估算；规划。
- `none`：没有可信 Token 数；不写 usage record，logical request 的 Token 字段保持 NULL。

输入、输出和总 Token 都是非负整数，总数必须严格等于输入加输出。来源和精确度必须一起保存；计费策略未明确允许前，非 exact 数据不得进入正式账单。

流在最终 usage 前取消时，本切片不会把 0 伪装成实际用量；attempt 仍记录取消和时间，估算计量为规划。

OpenAI 流式代理会在发往可信后端的请求中强制启用 `stream_options.include_usage`，以取得精确 usage。若调用方原请求没有启用该选项，TokenManager 仅内部计量并从返回流中移除 usage 字段或纯 usage chunk，保持调用方所请求的响应形状；Claude 流式翻译始终消费该内部 usage 并映射为 Claude usage 事件。

## 4. 时间与指标

持久化 UTC Unix 毫秒时间点：accepted、queued、dispatched、first token、completed。完成事务同时保存从这些时间点计算出的非负微秒时长：queue、TTFT、总时长、生成时长。

`output_tps_milli` 使用整数保存每秒 Token 数乘 1000：

```text
output_tps_milli = round_half_up(output_tokens * 1_000_000_000 / generation_duration_us)
```

无法可靠观察首/末 Token 的非流式请求可保存近似 generation duration，但必须把 timing accuracy 标记为 `approximate`；流式首末事件完整时为 `exact`，其余为 `unknown`。

## 5. 隐私与安全

三个表禁止保存 Prompt、system 指令、响应正文、SSE chunk、API Key public id/raw/digest、Backend credential、URL、任意请求 header、原始上游错误或调用方提供的 `user`/metadata。

错误只保存闭集标准码；协议 model 使用内部 LogicalModel 外键，Backend/PhysicalModel 使用内部外键。管理查询必须通过 Owner session，不允许推理 API Key 读取统计。

记录默认不可删除；后续原始指标保留任务只能在明确配置和审计下清理非账本数据。usage 与未来 ledger/invoice 的引用建立后不得自动删除。

## 6. 当前与规划

当前切片实现 SQLite schema、事务仓库、严格输入校验、幂等终态、不可删除约束，以及 OpenAI/Claude JSON/SSE 代理的 request、attempt、终态、可信 usage 和时间精确度接线。计量创建失败时请求在进入上游前失败关闭；终态持久化失败会生成脱敏服务日志，恢复/outbox 仍为规划。

以下仍为规划：崩溃恢复、终态 outbox、1m/1h/1d rollup、管理 API/Web 图表、CSV、per-Key 限额、版本价格、ledger、账单与告警。
