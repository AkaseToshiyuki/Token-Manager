# TokenManager 请求计量契约

状态：阶段 5 实时代理计量、管理查询与 Web 仪表盘，阶段 7 实时账本/内部账单接线，以及 API Key 基础限额持久化基线已实现，支持分桶预聚合与明细保留期

日期：2026-08-21

## 1. 计量对象

每次通过鉴权、scope、模型 ACL、基础限额且成功解析 LogicalModel 的调用形成一个 `logical_request`。无效凭据、无 scope、越权/不存在模型、限额拒绝以及请求 JSON 正文不进入计量库，避免建立凭据枚举旁路或保存攻击者控制的高基数字符串。

一次实际向后端发送的请求形成一个 `backend_attempt`。未来首 Token 前透明改投会增加 attempt，但仍只对应一个 logical request 和至多一条面向调用方的 usage record。

`usage_record` 是后续限额与计费的输入，必须与 logical request 最终结算在同一个短事务内写入，并以 request id 唯一约束保证不会重复计量。

## 2. 生命周期

1. Catalog 返回授权模型快照后、进入调度队列前创建 logical request，保存 accepted/queued 时间。
2. 取得当前世代租约并再次通过 Catalog 复核后创建 backend attempt，同时把 logical request 标记为 dispatched。
3. 协议层观察实际交付的首末内容、可信 usage、完成或错误；代理结束时单事务完成 attempt、logical request 和可用的 usage record。
4. 终态为 `succeeded`、`failed` 或 `canceled`，不可回到活动状态。重复提交完全相同的终态结果是幂等操作；不同结果冲突必须拒绝。
5. 进程异常退出留下的 `queued`、`dispatched` 或 `streaming` 记录由启动恢复任务在监听前标记为 failed/process_interrupted，不得伪造 usage。

停机先停止新请求并等待优雅退出；超过 shutdown_timeout 后关闭连接，取消在途请求，再给 handler 独立 3 秒收尾窗口（覆盖终态计量的 2 秒预算）。只有所有 handler 退出后才关闭 SQLite。若收尾超时，停机返回错误，数据库保留至剩余 handler 实际退出后再关闭；不能把超时返回说成已全部结算。SIGKILL/宿主强制结束及数据库写入失败不在此保证内，启动时将遗留请求标记为中断；终态 outbox 仍为规划。

## 3. Token 与精确度

Token 来源闭合集合：

- `upstream`：可信后端的 OpenAI-compatible usage；精确度为 `exact`。
- `tokenizer`：与物理模型版本匹配的本地 tokenizer；规划。
- `observed_estimate`：仅依据已发送文本增量的明确估算；规划。
- `none`：没有可信 Token 数；不写 usage record，logical request 的 Token 字段保持 NULL。

输入、输出和总 Token 都是非负整数，总数必须严格等于输入加输出。来源和精确度必须一起保存；计费策略未明确允许前，非 exact 数据不得进入正式账单。

usage_record 额外保存 `cached_input_tokens`：上游在 `prompt_tokens_details.cached_tokens`、`prompt_cache_hit_tokens` 或顶层 `cached_tokens` 中报告的提示词缓存命中读数，取最新观测并钳制到输入 Token 内；上游未报告缓存明细时为 0。缓存写入（cache write）只透传给客户端，不进入计量。该字段仅作为计费输入，不参与 total_tokens 口径。

流在最终 usage 前取消时，本切片不会把 0 伪装成实际用量；attempt 仍记录取消和时间，估算计量为规划。

准入配额与财务 usage 分开：创建 logical request 时持久化不可变 `quota_reserved_tokens`（本次准入预算）；未结算请求计入此预算。有可信 usage 时终态 `quota_charge_tokens` 更正为实际总量；已发起 attempt 但最终没有 usage（取消、失败或上游缺失）时保留准入预算；明确未发起 attempt 的终态请求释放 Token 预算，RPM 请求计数仍保留。配额基线按 accepted_at 窗口汇总该 charge/预算，取消与进程重启不再释放未知用量预算。此值不是 estimated usage，不进入 usage_records、统计 Token 或账本。

迁移 0017 不改写不可变历史记录：此前有实际 total_tokens 的记录继续按实际计入；此前没有 usage 的记录无法重建当时预算，仍为 0。只有升级后准入的请求具备持久预算保证。输入预算是请求字节数/4 的近似，输出为显式上限或默认 512；不是 tokenizer 级硬物理 Token 上限。既有财务账单不变。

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

当前切片实现 SQLite schema、事务仓库、严格输入校验、幂等终态、不可删除约束，OpenAI/Claude JSON/SSE 代理的 request、attempt、终态、可信 usage 和时间精确度接线，以及 Owner 管理统计查询、实时调度压力快照与 Web 仪表盘。计量创建失败时请求在进入上游前失败关闭；终态持久化失败会生成脱敏服务日志，启动时将遗留请求标记为中断；终态 outbox 仍为规划。

以下仍为规划：终态 outbox。单进程 per-Key 并发/RPM/TPM/日月 Token 限额已实现；价格管理/Key 时段绑定 Web 和适用价格 usage 的 append-only ledger 已实现，ledger 可生成幂等 finalized 内部账单并通过 Web 导出账单 CSV，规则见定价与账单契约。

## 7. 管理统计查询

### 2026-10-08 总览与异常响应计量

- Owner 可读取 `GET /api/admin/v1/overview`，无查询参数；返回统计时间、非归档后端数量、已启用且健康/闭合熔断且健康 revision 匹配的后端数量、非归档逻辑模型数量、未撤销且未过期 Key 数量、未解决告警数量，以及最近 24 小时的计量摘要。健康后端数量不等于模型可路由数量。
- 总览仅执行聚合查询，不加载 Key、后端或请求详情；响应 `no-store`，不包含地址、凭据或对话内容。各聚合是读取时的快照，不承诺跨查询事务一致性。
- 总览 Web 使用真实数据及单独的调度压力快照；加载/失败显示未知而非零，刷新失败保留旧值并明确标记过期，隐藏标签页暂停轮询。未实现页面标记为“规划”，不显示虚构上线进度。
- JSON/SSE 中已收到的上游完整 usage 在客户端写入失败时仍保留并交给计量层；请求仍为失败/取消，不能误记成功。输入输出各自必须在 0–1,000,000,000 范围内，与计量库上限一致且相加不溢出；无效 usage 在响应开始前拒绝，流中拒绝时保留此前有效观测。

Owner 管理面使用只读端点：

```text
GET /api/admin/v1/usage?from=<unix-ms>&to=<unix-ms>&bucket=minute|hour|day
    [&api_key_id=<id>][&logical_model_id=<id>][&backend_id=<id>]
```

- 时间区间固定为 UTC 半开区间 `[from, to)`；`from` 必须小于 `to`，时间不能早于 Unix epoch 或晚于查询时刻之后 5 分钟。
- `minute`、`hour`、`day` 分别为 60,000、3,600,000、86,400,000 毫秒的 epoch-aligned 桶，单次查询最多返回 1,000 个桶。响应补齐区间内的空桶。
- 筛选 id 必须是已有内部资源 id；不存在返回 404，不能把任意调用方字符串带入统计标签。
- summary、时间序列、Key 和 LogicalModel 维度以 logical request 计数；Backend 维度以实际 backend attempt 计数。一次未来的首 Token 前改投仍只在 summary 计为一个请求，但在各后端分别形成 attempt。
- Token 只汇总 usage record；`metered_requests` 单独表示有可信 Token 数据的请求数，不能用 Token 为 0 判断是否已计量。响应分别提供 exact 与 estimated Token，正式账单只允许消费策略明确接受的精确度。
- 平均 queue、TTFT 和 output TPS 只对存在该观测值的记录计算并返回可空值；不以 0 填充缺失观测。
- 返回当前资源显示名与内部 id，不返回 API Key raw/public id/digest、Prompt、响应、上游 URL、物理 model id 或 Backend 凭据。
- 端点只接受有效 Owner 管理会话，不接受推理 API Key；响应设置 `Cache-Control: no-store`。

已终结请求使用分桶预聚合。Web 提供 1 小时、24 小时、7 天和 30 天窗口，Token 柱状图、计量覆盖率、成功率、queue/TTFT/TPS，以及 Key/LogicalModel/Backend 维度表；Web 支持导出当前筛选结果的用量 CSV。逐请求性能明细支持配置保留期。

精确流式用量取同一有效上游帧中同时出现的输入和输出计数。后续完整帧可更新该观测；单字段帧仅可用于协议进度显示。

启动恢复逐请求事务收尾，可重入。未派发预算释放，有 attempt 而无可信 usage 时保留准入预算。原始 Token 保持未知，此时不产生应收明细。恢复后的完成时刻只用于终态，不作为最后内容的时间。

新流式记录以首末内容事件计量生成时长；尾部 usage、结束标记和收尾时间不参与生成速度。非流式请求只记录近似响应到达时间，管理端的平均生成速度和 TTFT 汇总只使用标为 exact 的流式计时。

### 统计预聚合与保留
已终结请求按 UTC 分钟、小时、日与 Key、模型、后端汇总。按后端筛选逻辑请求时一次请求在同一后端最多出现一次；后端用量单独按尝试累计。TTFT、TPS 保存样本数量和总和。查询整桶使用汇总，两端不足一分钟与在途请求使用原始记录。默认永久保留逐请求耗时；Owner 设置保留天数后，服务分批清除过期的逐请求性能字段。归档后的查询以完整分钟为最小精度。账务、审计、请求身份、终态与配额核对依据持续保存。

## 0.3.0 故障切换验收要求

第一次派发已失败，若等待备用目标期间超时、取消或复核失败而未开始第二次派发，则首次尝试保存自身的上游状态、失败原因与实际结束时刻。逻辑请求单独记录最终结果和结束时刻。该路径只生成一次终态结算，不创建未派发的第二次尝试。
