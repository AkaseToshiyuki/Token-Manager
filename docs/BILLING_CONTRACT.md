# TokenManager 定价与账单契约

状态：阶段 7 数据与结算基线；管理 API/Web、额度、账单和调整仍为规划

日期：2026-08-21

## 1. 货币与定点单位

- 币种使用三个 ASCII 大写字母的内部币种码，例如 `CNY`、`USD`。TokenManager 不执行汇率换算。
- 所有金额使用整数 `microunits` 保存，1 个币种单位等于 1,000,000 microunits；数据库和 API 禁止使用浮点金额。
- 输入和输出费率分别表示“每 1,000,000 Token 的 microunits”，范围为 0–1,000,000,000,000。0 表示免费，不表示缺少价格。
- 单项金额使用正整数 half-up 舍入：

```text
amount_microunits = floor((tokens * rate_microunits_per_million + 500,000) / 1,000,000)
```

输入、输出金额分别舍入后相加为总额。实现必须使用无溢出的整数运算，不能先转为浮点数。

## 2. 价格对象

`pricing_plan` 是管理员可识别的方案目录，具有稳定 id、name、currency、active/archived 状态和 revision。

`pricing_version` 是不可变快照：

- 每个 plan 内 version 从 1 严格递增。
- 保存默认 input/output 费率和 `allow_estimated`。
- 可为某个 LogicalModel 保存覆盖费率；未覆盖的模型使用默认费率。
- 创建后不得更新或删除。调价必须创建新 version。

`price_assignment` 把一个 API Key 与一个明确的 pricing version 绑定到 UTC 半开时段 `[valid_from, valid_until)`：

- 同一 Key 任一时刻最多一个 assignment。
- 绑定变更只允许关闭当前时段并创建新时段，不能改写历史起点或版本。
- 请求使用 `logical_request.accepted_at` 时刻生效的 assignment 和模型费率；请求执行期间调价不影响它。
- 没有 assignment 的 usage 保持“未定价”，不自动按后续创建的价格追溯收费。

## 3. 原子结算与账本

代理最终结算 usage 时，在同一个 SQLite 事务中查询价格快照并至多插入一条 `billing_ledger`：

- `request_id` 是账本主键并引用唯一 usage record，防止透明 attempt 或重复 Finalize 造成重复收费。
- 账本复制 pricing version、币种、input/output 费率、Token、精确度和分项/总金额；后续调价、改名或归档不能改变历史账本。
- exact usage 可以进入账本；estimated usage 只有价格版本明确 `allow_estimated=true` 才可进入。无 usage 的失败或取消请求不计费。
- 账本创建后不可更新或删除。退款、补差和人工修正必须使用后续 append-only adjustment（规划）。
- usage 写入或适用价格的账本写入任一失败，整个 Finalize 回滚，不能出现有收费无 usage 或有 usage 但适用价格漏记的部分提交。

## 4. 账单

账单按 API Key、币种和 UTC 半开账期从未归属账单的 ledger 与 adjustment 生成。以下规则先冻结，实现在后续切片：

- 相同 Key/币种/账期重复生成必须返回同一账单，不重复吸收 ledger。
- draft 可重新计算；finalized 的金额和明细不可编辑，只能追加 adjustment 或作废。
- Web 与 CSV 都显示币种、microunits 换算后的十进制定点金额、费率版本、输入/输出 Token 和金额。
- 不同币种不得合并为一张账单；V1 不提供支付、税务发票、汇率、催收或 PDF。

## 5. 隐私与权限

价格、assignment、ledger、账单管理只接受 Owner 管理会话。推理 API Key 不能读取自身费率或账单。

定价和账本不得保存 raw API Key/public id/digest、Prompt、响应正文、Backend URL/credential 或上游错误。管理列表使用 API Key 内部 id、管理员名称和安全 prefix 投影。
