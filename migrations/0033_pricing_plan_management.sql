-- 迁移 0033：价格方案修改与删除支持。
--
-- 0011 的 pricing_plans_update_guard 含 `OLD.status = 'archived'` 条件，
-- 归档后的方案永久不可 UPDATE，导致无法恢复（重新启用）；本迁移按原定义
-- 重建该触发器，仅移除此条件，其余不可变边界（id、currency、created_at
-- 不可变，revision 必须严格 +1，archived_at 与 status 配对）全部保留。
--
-- 删除语义：CreatePlan 总是同时创建 version 1，因此"方案没有任何版本"
-- 的状态在正常生命周期中不存在。可删除性按计费历史判定——方案的版本
-- 未被 billing_ledger / invoice_items / price_assignments 任何一行引用时，
-- 允许物理删除（连带其版本与模型费率）；一旦被计费历史引用，accepted_at
-- 快照必须永久可核对，只能归档。三个 delete guard 按此条件化重建，被
-- 引用的版本与费率在数据库层仍然不可删除，外键 RESTRICT 继续兜底。

DROP TRIGGER pricing_plans_update_guard;
CREATE TRIGGER pricing_plans_update_guard
BEFORE UPDATE ON pricing_plans
WHEN NEW.id IS NOT OLD.id
  OR NEW.currency IS NOT OLD.currency
  OR NEW.created_at IS NOT OLD.created_at
  OR NEW.revision <> OLD.revision + 1
  OR NEW.updated_at < OLD.updated_at
  OR (NEW.status = 'active' AND NEW.archived_at IS NOT NULL)
  OR (NEW.status = 'archived' AND NEW.archived_at IS NULL)
BEGIN
    SELECT RAISE(ABORT, 'pricing plan identity and history are immutable');
END;

DROP TRIGGER pricing_plans_delete_guard;
CREATE TRIGGER pricing_plans_delete_guard
BEFORE DELETE ON pricing_plans
WHEN EXISTS (
    SELECT 1 FROM pricing_versions pv
    WHERE pv.plan_id = OLD.id
      AND (
        EXISTS (SELECT 1 FROM billing_ledger bl WHERE bl.pricing_version_id = pv.id)
        OR EXISTS (SELECT 1 FROM invoice_items ii WHERE ii.pricing_version_id = pv.id)
        OR EXISTS (SELECT 1 FROM price_assignments pa WHERE pa.pricing_version_id = pv.id)
      )
)
BEGIN
    SELECT RAISE(ABORT, 'pricing plans with billing history are retained');
END;

DROP TRIGGER pricing_versions_delete_guard;
CREATE TRIGGER pricing_versions_delete_guard
BEFORE DELETE ON pricing_versions
WHEN EXISTS (SELECT 1 FROM billing_ledger bl WHERE bl.pricing_version_id = OLD.id)
  OR EXISTS (SELECT 1 FROM invoice_items ii WHERE ii.pricing_version_id = OLD.id)
  OR EXISTS (SELECT 1 FROM price_assignments pa WHERE pa.pricing_version_id = OLD.id)
BEGIN
    SELECT RAISE(ABORT, 'pricing versions referenced by billing history are retained');
END;

DROP TRIGGER pricing_model_rates_delete_guard;
CREATE TRIGGER pricing_model_rates_delete_guard
BEFORE DELETE ON pricing_model_rates
WHEN EXISTS (
    SELECT 1 FROM billing_ledger bl WHERE bl.pricing_version_id = OLD.pricing_version_id
) OR EXISTS (
    SELECT 1 FROM invoice_items ii WHERE ii.pricing_version_id = OLD.pricing_version_id
) OR EXISTS (
    SELECT 1 FROM price_assignments pa WHERE pa.pricing_version_id = OLD.pricing_version_id
)
BEGIN
    SELECT RAISE(ABORT, 'pricing model rates referenced by billing history are retained');
END;
