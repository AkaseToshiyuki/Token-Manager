# TokenManager 定价与账单契约

状态：阶段 7 数据、实时结算、内部账单/CSV 与 Owner 管理 API/Web 已实现，支持月度金额预算与追加调整

日期：2026-08-21

## 1. 货币与定点单位

- 币种使用三个 ASCII 大写字母的内部币种码，例如 `CNY`、`USD`。TokenManager 不执行汇率换算。
- 所有金额使用整数 `microunits` 保存，1 个币种单位等于 1,000,000 microunits；数据库和 API 禁止使用浮点金额。
- 输入和输出费率表示“每 Token 的纳单位（nanounits）”，即 1 microunit = 1000 nanounits，范围为 0–1,000,000,000,000（等价 1000 元/Token 封顶）。0 表示免费，不表示缺少价格。0.8 元/每百万 Token 记为 800。迁移 0032 已把存量费率数值 ×1000 换算到新口径。
- Web 表单必须区分空白与显式 0：默认费率不能为空；模型覆盖双空继承默认、双实值覆盖、单边空拒绝，不能把空字符串转换成免费费率。
- 单项金额使用正整数 half-up 舍入：

```text
amount_microunits = floor((tokens * rate_nanounits_per_token + 500) / 1,000)
```

输入、输出金额分别舍入后相加为总额。实现必须使用无溢出的整数运算，不能先转为浮点数。

缓存命中输入分价（0.2.6 起实现）：费率快照在 input/output 之外增加缓存命中输入价，回落链为 `pricing_model_rates.cached_input_rate` → `pricing_versions.default_cached_input_rate` → 该请求的有效 input_rate。可空表示继承下一级，显式 `0` 表示命中部分免费。单次结算口径：

```text
cached_tokens = min(report_cached_input_tokens, input_tokens)
miss_tokens   = input_tokens - cached_tokens
input_amount  = floor((miss_tokens * input_rate + cached_tokens * cached_rate + 500) / 1,000)
output_amount = floor((output_tokens * output_rate + 500) / 1,000)
total_amount  = input_amount + output_amount
```

账本另存参考列 `cached_input_tokens`、`cached_input_rate`（回落后的有效缓存价）与 `cached_input_amount = floor((cached_tokens * cached_rate + 500) / 1,000)`；`cached_input_amount` 只是分项参考值，`input_amount` 始终是合成分子的单次取整结果，两者与未命中分项之和可以相差 ±1 microunit。缓存写入（cache write）只透传客户端，不计费。金额预算预占按 `max(input_rate, output_rate, cached_rate)` 与准入 Token 估算换算。缓存价使用回落后的有效费率，三项均为 0 时才免预占。

## 2. 价格对象

`pricing_plan` 是管理员可识别的方案目录，具有稳定 id、name、currency、active/archived 状态和 revision。

`pricing_version` 是不可变快照：

- 每个 plan 内 version 从 1 严格递增。
- 保存默认 input/output 费率、可空 `default_cached_input_rate` 和 `allow_estimated`。
- 可为某个 LogicalModel 保存覆盖费率（含可空 `cached_input_rate`）；未覆盖的模型使用默认费率。
- 创建后不得更新或删除。调价必须创建新 version。

`price_assignment` 把一个 API Key 与一个明确的 pricing version 绑定到 UTC 半开时段 `[valid_from, valid_until)`：

- 同一 Key 任一时刻最多一个 assignment。
- 绑定变更只允许关闭当前时段并创建新时段，不能改写历史起点或版本。
- **版本修订自动前移（0.2.10 反转 0.2.9 的“不自动迁移”）**：对某方案创建新版本时，该方案全部**活跃** assignment 在同一事务内原子迁移到新版本——旧 assignment 置 `valid_until=now`，新 assignment `valid_from=now` 指向新版本；逐 Key 落 `pricing_assignment.migrate` 审计，`pricing_plan.version` 审计携带受影响 Key 数。不选择、不保留旧版本计费；历史账本/发票/已结算快照一行不动（不可变历史只约束已发生的事实，迁移只影响未来计价）。旧版本仅作为账本历史引用存在，不再接受新指派（`SetAssignment` 指向非最新版本返回 409 `version_superseded`）。
- 请求使用 `logical_request.accepted_at` 时刻生效的 assignment 和模型费率；请求执行期间调价不影响它。
- 没有 assignment 的 usage 保持“未定价”，不自动按后续创建的价格追溯收费。

## 3. 原子结算与账本

代理最终结算 usage 时，在同一个 SQLite 事务中查询价格快照并至多插入一条 `billing_ledger`：

- `request_id` 是账本主键并引用唯一 usage record，防止透明 attempt 或重复 Finalize 造成重复收费。
- 账本复制 pricing version、币种、input/output 费率、Token、精确度和分项/总金额；后续调价、改名或归档不能改变历史账本。
- exact usage 可以进入账本；estimated usage 只有价格版本明确 `allow_estimated=true` 才可进入。无 usage 的失败或取消请求不计费。
- 账本创建后不可更新或删除。退款、补差和人工修正必须使用后续 append-only adjustment（规划）。
- usage 写入或适用价格的账本写入任一失败，整个 Finalize 回滚，不能出现有收费无 usage 或有 usage 但适用价格漏记的部分提交。
- 已准入请求在派发前复核时失去图片或视频能力，分别以 `vision_unavailable` 或 `video_unavailable` 记录失败。尚未派发时释放 Token 和金额预占，不产生应收，不阻塞账单定稿。

## 4. 账单

账单按 API Key、币种和 UTC 半开账期从未归属账单的 ledger 生成：

- 相同 Key/币种/账期重复生成必须返回同一账单，不重复吸收 ledger。
- V1 只允许为已经结束且不超过 366 天的账期生成账单，并在单个事务中建立 draft、吸收尚未归属任何账单且 `priced_at` 位于账期内的 ledger、核对汇总，然后立即 finalized；API 不暴露可编辑 draft。
- finalized 的金额和明细不可更新或删除。退款、补差和作废通过独立的追加记录入账。
- 空账期允许生成金额为 0 的幂等账单，用于明确证明该 Key/币种/账期没有已定价用量。
- 已撤销 Key 仍可结算和查看历史账单。Web 的账单选择器使用独立只读计费主体目录（包含 active/revoked）；策略绑定仍只允许 active Key。目录不暴露 scopes、grants、限额或凭据，也不恢复推理或 reveal 权限。
- Web 与 CSV 都显示币种、microunits 换算后的十进制定点金额、费率版本、输入/输出/缓存命中 Token 和金额。发票头 `cached_input_tokens` 为明细之和；行项目按费率（含缓存命中费率）分组，迁移 0032 之前生成的历史明细缓存费率为 `null`。CSV 的费率列为“纳单位/Token”（`*_rate_nanounits_per_token`），金额列为固定 6 位十进制。
- 读取历史定稿明细时，按请求和定价版本核对原账本。仅当明细与账本的缓存费率均为空，且账本输入价和输出价分别为明细对应价格的 1000 倍，才采用账本的纳单位费率展示和分组。历史应收金额和数据库中的原始明细保持不变。
- 不同币种不得合并为一张账单；V1 不提供支付、税务发票、汇率、催收或 PDF。

## 5. 隐私与权限

价格、assignment、ledger、账单管理只接受 Owner 管理会话。推理 API Key 不能读取自身费率或账单。

定价和账本不得保存 raw API Key/public id/digest、Prompt、响应正文、Backend URL/credential 或上游错误。管理列表使用 API Key 内部 id、管理员名称和安全 prefix 投影。

## 6. Owner 管理 API

首个管理切片使用以下 JSON API：

```text
GET    /api/admin/v1/pricing-plans
POST   /api/admin/v1/pricing-plans
GET    /api/admin/v1/pricing-plans/{id}
PATCH  /api/admin/v1/pricing-plans/{id}
DELETE /api/admin/v1/pricing-plans/{id}
POST   /api/admin/v1/pricing-plans/{id}/versions
GET    /api/admin/v1/pricing-assignments
GET    /api/admin/v1/billing-subjects
POST   /api/admin/v1/api-keys/{id}/pricing
GET    /api/admin/v1/invoices
POST   /api/admin/v1/invoices
GET    /api/admin/v1/invoices/{id}
GET    /api/admin/v1/invoices/{id}/csv
```

- 创建 plan 时同时创建 version 1；后续调价要求 plan `revision` CAS 并追加 version，不能修改已有 version。
- version 请求包含 `allow_estimated`、默认 input/output 费率、可空 `default_cached_input_rate`，以及 0–1000 条按 LogicalModel id 唯一的覆盖费率（每条可带可空 `cached_input_rate`）。

### 价格方案的修改与删除（0.2.6）

**版本费率与币种永久不可变是计费正确性的有意设计**：账本与发票明细通过 `accepted_at` 时刻的 pricing version 快照计价，历史账单必须永远可按当时费率核对。修改价格 = 创建新版本；不存在任何"改费率"的接口。币种在创建后永久固定（数据库触发器兜底），PATCH 请求体中出现 `currency` 一律返回 400 `currency_immutable`（币种不可变更）。

- `PATCH /api/admin/v1/pricing-plans/{id}`：请求体 `{name?, status?, revision}`。`revision` 为 CAS 乐观锁，与服务端不一致返回 409 `revision_conflict`；成功后 revision 严格 +1 并落 `pricing_plan.update` 审计，返回更新后的 plan JSON。
  - 改名需满足 active 方案内名称唯一（归档方案不受此约束，其名称不占用唯一索引）；冲突返回 409 `resource_conflict`。
  - `status='archived'` 归档并置 `archived_at`；`status='active'` 恢复（重新启用）并清空 `archived_at`。恢复时若名称与某个 active 方案重名，返回 409 `resource_conflict`，需先改名再恢复。
  - 请求体没有任何修改字段时返回 400 `validation_failed`；名称与状态均与现状一致时返回 409 `no_changes`。
- `DELETE /api/admin/v1/pricing-plans/{id}`：物理删除。删除条件按计费历史判定——方案的任何 version 被 `billing_ledger`、`invoice_items` 或 `price_assignments` 引用时返回 409 `plan_in_use`（"该方案存在历史版本与账单引用，请改用归档"）；完全未被计费历史引用的方案（含其版本与模型费率）在单事务中级联删除并落 `pricing_plan.delete` 审计。被引用的版本与费率在数据库触发器层仍不可删除（迁移 0033 条件化重建 delete guard，保护不降级）。
- `GET /pricing-plans` 与 `GET /pricing-plans/{id}` 返回全部方案（含 archived），JSON 携带 `status` 与 `archived_at`；前端负责过滤展示。归档方案不能创建新版本，也不能被新指派；已有指派继续按原版本计费直到被改绑。
- Key 定价变更请求包含 `expected_assignment_id` 与 `pricing_version_id`。两者都可为 `null`：expected 表示调用方观察到“当前未绑定”，new version 为 null 表示解绑。服务端比较当前 assignment id，冲突返回 409，避免并发管理员静默覆盖。
- 绑定/解绑采用服务端当前 UTC 时间；若同一毫秒内连续变更，下一边界单调推进至少 1 ms。解绑后重新绑定以此前最后一次解绑为下界，保留至少 1 ms 的未绑定区间；时钟回拨也遵循此规则。
- GET 只要求 Owner session；POST/PATCH/DELETE 同时要求 same-origin、Cookie-CSRF 和显式 Owner。所有成功写入与 `pricing_plan.create`、`pricing_plan.version`、`pricing_plan.update`、`pricing_plan.delete`、`pricing_assignment.set`、`pricing_assignment.migrate` audit 位于同一事务。
- 普通响应设置 `Cache-Control: no-store`，只返回内部资源 id、管理员名称、Key 安全 prefix、币种、整数费率/金额和时间，不返回任何完整凭据。
- 生成账单请求包含 `api_key_id`、`currency`、`period_start` 和 `period_end`（UTC Unix 毫秒）。列表返回汇总，详情和 CSV 按 LogicalModel、价格版本、费率与 usage 精确度聚合行项目；CSV 金额从 microunits 格式化为固定 6 位十进制定点字符串，不使用浮点数。

首个有效内容（文本或工具调用）成功写到下游前最终失败或取消时，应收为零。仍保存完整上游 usage 和配额消耗。角色、usage、终止和协议控制事件不证明内容已交付。成功请求沿用定价策略。

定稿检查与吸收明细同属一个 SQLite 写事务。若此 Key 在账期结束前接收、按接收时刻绑定本币种价格的请求仍待结算，首次生成返回 409 invoice_settlement_pending。收尾后重试。已定稿账单按原 ID 重读，历史账单与账本可按 priced_at、Key、币种和未归属 invoice_items 的 request_id 核对。

### 自然月金额预算
Owner 按 Key、ISO 币种配置 UTC 自然月的推理准入预算，金额单位为整数微单位。请求按接受时刻归月，以准入 Token 估算和三项有效费率的最高单价预占，余额不足返回 429。终态与重启恢复释放金额预占，费用采用原始计费流水。改投后进程中断时，即使系统时间回拨，恢复记录的完成时间也不得早于最后一次派发。估算偏小时实际费用可能超过预算，后续计费请求随即受限。预算针对推理消费，发票层的人工调整独立记录。

### 定稿账单的调整与作废
Owner 提交操作标识、当前调整条数、原因和整数微单位金额。补收为正，退款为负，调整后的应收不得为负。作废以一条冲销记录抵消当前应收，之后关闭调整。相同操作重试返回已有结果；复用标识改变内容或使用旧版本会发生冲突。账单明细、原金额与原流水保持可核对，定稿账单的 CSV 另列调整。

## 用户账单分析

管理员选择一个计费主体（API Key）后，GET /api/admin/v1/billing-insights?api_key_id=... 返回近 16 周稀疏小时汇总。按结算时间分桶，24 小时和 30 天滚动边界额外拆分，按北京时间展示日历与小时。未入账用量参与 Token 统计，金额按币种分别累计历史账本的输入和输出微单位，输入金额已含缓存折扣，不再加缓存费用，不含发票调整。热图按日用量或选定币种的账单金额着色，支持查看每天的明细与小时分布。

## 管理页临时账单

- 页面顶部展示用户账单、热图和小时图，后半页集中设置预算、价格方案和计费绑定。用户选择器与热图、小时图、临时账单共用。计费主体返回最近计量时间 last_usage_at（毫秒，无记录时为 0），优先选择最近有用量的活跃 Key。已撤销且有历史用量的 Key 仍可查询。
- 点击生成账单使用 POST /api/admin/v1/invoice-preview，要求 Owner 会话与 CSRF。沿用账期和币种校验，从历史计费账本读取区间内所有已结算记录，包括以往已经开票的用量。按价格版本、模型、费率和计量精度分组，未结算请求不计入，定稿后的手工调整另属原发票。
- 只读返回一份 preview 和同一快照的 CSV，不写入发票表，不占用流水。禁止缓存响应。页面仅在内存保留当前结果，更改查询、重新生成、关闭或离开页面时清除。历史发票不再在此页面加载或展示，原定稿、调整与审计接口保留。

### 0.2.24 分项与默认计价

小时明细增加 cached_input_micros 十进制整数字符串，金额来自账本已结算的缓存金额，包含在 input_micros 内。按币种分别计算未命中输入金额与输出金额，未落账的请求只计入用量，不展示未计价笔数。
新建 API Key 与默认价格绑定同事务提交。按方案列表顺序（名称、ID 二进制升序）取首个有效方案的最新版本，没有有效方案时不绑定。存量 Key 和历史费用不变。
