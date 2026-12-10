-- 计费费率单位切换与提示词缓存计费改造。
--
-- 单位切换：费率从“微单位 / 每百万 Token”（金额分母 1,000,000）切换为
-- “纳单位 / Token”（金额分母 1,000），金额仍以整数 microunits 保存。
-- 换算规则：存量费率数值 ×1000 后即为新口径读数（例如存储值 1 表示
-- ¥1 / 每百万 Token，乘以 1000 后为 1000 纳单位/Token，金额口径一致）。
--
-- 历史账本金额不重算：旧分母下生产实测全部账本金额为 0（逐请求金额恒
-- 取整为 0 的结构缺陷），rescale 后无需补偿。
--
-- 响亮失败是有意设计：若存量费率 > 1,000,000,000（超出旧口径
-- 1000 元/Token 封顶的脏数据），乘以 1000 后将违反 CHECK 上界
-- 1,000,000,000,000（新口径 1000 元/Token），迁移报错回滚；
-- 此时必须先人工核对费率再升级。
--
-- 价格快照表在运行期不可变（update guard 触发器），rescale 需临时
-- 摘除触发器并按原定义重建。

DROP TRIGGER pricing_versions_update_guard;
DROP TRIGGER pricing_model_rates_update_guard;
DROP TRIGGER billing_ledger_update_guard;

ALTER TABLE pricing_versions ADD COLUMN default_cached_input_rate INTEGER
  CHECK (default_cached_input_rate IS NULL OR default_cached_input_rate BETWEEN 0 AND 1000000000000);
-- NULL = 缓存命中部分按 default_input_rate 计价（无缓存折扣）；0 = 命中免费。
UPDATE pricing_versions SET
  default_input_rate = default_input_rate * 1000,
  default_output_rate = default_output_rate * 1000;

ALTER TABLE pricing_model_rates ADD COLUMN cached_input_rate INTEGER
  CHECK (cached_input_rate IS NULL OR cached_input_rate BETWEEN 0 AND 1000000000000);
UPDATE pricing_model_rates SET
  input_rate = input_rate * 1000,
  output_rate = output_rate * 1000;

UPDATE billing_ledger SET
  input_rate = input_rate * 1000,
  output_rate = output_rate * 1000;

ALTER TABLE usage_records ADD COLUMN cached_input_tokens INTEGER NOT NULL DEFAULT 0
  CHECK (cached_input_tokens >= 0);

ALTER TABLE billing_ledger ADD COLUMN cached_input_tokens INTEGER NOT NULL DEFAULT 0
  CHECK (cached_input_tokens >= 0);
ALTER TABLE billing_ledger ADD COLUMN cached_input_rate INTEGER
  CHECK (cached_input_rate IS NULL OR cached_input_rate BETWEEN 0 AND 1000000000000);
ALTER TABLE billing_ledger ADD COLUMN cached_input_amount INTEGER NOT NULL DEFAULT 0
  CHECK (cached_input_amount >= 0);

ALTER TABLE invoices ADD COLUMN cached_input_tokens INTEGER NOT NULL DEFAULT 0
  CHECK (cached_input_tokens >= 0);

ALTER TABLE invoice_items ADD COLUMN cached_input_tokens INTEGER NOT NULL DEFAULT 0
  CHECK (cached_input_tokens >= 0);
ALTER TABLE invoice_items ADD COLUMN cached_input_rate INTEGER
  CHECK (cached_input_rate IS NULL OR cached_input_rate BETWEEN 0 AND 1000000000000);
ALTER TABLE invoice_items ADD COLUMN cached_input_amount INTEGER NOT NULL DEFAULT 0
  CHECK (cached_input_amount >= 0);

CREATE TRIGGER pricing_versions_update_guard
BEFORE UPDATE ON pricing_versions
BEGIN
    SELECT RAISE(ABORT, 'pricing versions are immutable');
END;

CREATE TRIGGER pricing_model_rates_update_guard
BEFORE UPDATE ON pricing_model_rates
BEGIN
    SELECT RAISE(ABORT, 'pricing model rates are immutable');
END;

CREATE TRIGGER billing_ledger_update_guard
BEFORE UPDATE ON billing_ledger
BEGIN
    SELECT RAISE(ABORT, 'billing ledger is immutable');
END;
