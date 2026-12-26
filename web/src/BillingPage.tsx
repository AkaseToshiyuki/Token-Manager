import {
  type APIKeyResource,
  type BillingSubject,
  type LogicalModelResource,
  type PricingAssignment,
  type PricingPlan,
  type PricingVersion,
  type PricingVersionInput,
  adminErrorMessage,
  createPricingPlan,
  createPricingVersion,
  deletePricingPlan,
  listAPIKeys,
  listBillingSubjects,
  listLogicalModels,
  listPricingAssignments,
  listPricingPlans,
  patchPricingPlan,
  setPricingAssignment,
} from './adminApi';
import { formatNanoRate, parseNanoRate } from './money';
import { type FormEvent, useCallback, useMemo, useState } from 'react';
import { usePagePolling, withSignal } from './pagePolling';
import UserBilling from './UserBilling';
import MoneyBudgetEditor from './MoneyBudgetEditor';
import { Archive, ArchiveRestore, Pencil, Plus, RefreshCw, Save, Trash2, X } from 'lucide-react';

type RateDraft = { input: string; output: string; cached: string };

function PricingEditor({
  plan,
  models,
  onCancel,
  onSaved,
}: {
  plan: PricingPlan | null;
  models: LogicalModelResource[];
  onCancel: () => void;
  onSaved: (plan: PricingPlan) => void;
}) {
  const latest = plan?.versions[0];
  const existingRates = new Map(latest?.model_rates.map((rate) => [rate.logical_model_id, rate]));
  const [name, setName] = useState(plan?.name ?? '');
  const [currency, setCurrency] = useState(plan?.currency ?? 'CNY');
  const [inputRate, setInputRate] = useState(
    latest ? formatNanoRate(latest.default_input_rate) : '0',
  );
  const [outputRate, setOutputRate] = useState(
    latest ? formatNanoRate(latest.default_output_rate) : '0',
  );
  const [cachedRate, setCachedRate] = useState(
    latest?.default_cached_input_rate != null
      ? formatNanoRate(latest.default_cached_input_rate)
      : '',
  );
  const [allowEstimated, setAllowEstimated] = useState(latest?.allow_estimated ?? false);
  const [rates, setRates] = useState<Record<string, RateDraft>>(() =>
    Object.fromEntries(
      models.map((model) => {
        const rate = existingRates.get(model.id);
        return [
          model.id,
          {
            input: rate ? formatNanoRate(rate.input_rate) : '',
            output: rate ? formatNanoRate(rate.output_rate) : '',
            cached: rate?.cached_input_rate != null ? formatNanoRate(rate.cached_input_rate) : '',
          },
        ];
      }),
    ),
  );
  const [error, setError] = useState('');
  const [saving, setSaving] = useState(false);

  const submit = async (event: FormEvent) => {
    event.preventDefault();
    const parsedInput = parseNanoRate(inputRate.trim());
    const parsedOutput = parseNanoRate(outputRate.trim());
    const cachedProvided = cachedRate.trim() !== '';
    const parsedCached = cachedProvided ? parseNanoRate(cachedRate.trim()) : null;
    if (
      (!plan && !name.trim()) ||
      !/^[A-Z]{3}$/.test(currency) ||
      parsedInput === null ||
      parsedOutput === null ||
      (cachedProvided && parsedCached === null) ||
      (parsedCached !== null && parsedCached > (parsedInput ?? 0))
    ) {
      setError(
        '费率必须为非负且最多 3 位小数的「元/百万 Token」，缓存命中输入价不得高于输入费率。',
      );
      return;
    }
    const modelRates: PricingVersionInput['model_rates'] = [];
    for (const model of models) {
      const draft = rates[model.id] ?? { input: '', output: '', cached: '' };
      if (!draft.input.trim() && !draft.output.trim() && !draft.cached.trim()) continue;
      const input = parseNanoRate(draft.input.trim());
      const output = parseNanoRate(draft.output.trim());
      const cachedProvidedModel = draft.cached.trim() !== '';
      const cached = cachedProvidedModel ? parseNanoRate(draft.cached.trim()) : null;
      if (input === null || output === null || (cachedProvidedModel && cached === null)) {
        setError(`模型 ${model.name} 的覆盖费率必须填写为合法的「元/百万 Token」数值。`);
        return;
      }
      if (cached !== null && cached > (input ?? 0)) {
        setError(`模型 ${model.name} 的缓存命中输入价不得高于其输入费率。`);
        return;
      }
      modelRates.push({
        logical_model_id: model.id,
        input_rate: input,
        output_rate: output,
        cached_input_rate: cached,
      });
    }
    setSaving(true);
    setError('');
    try {
      const version: PricingVersionInput = {
        allow_estimated: allowEstimated,
        default_input_rate: parsedInput,
        default_output_rate: parsedOutput,
        default_cached_input_rate: parsedCached,
        model_rates: modelRates,
      };
      const saved = plan
        ? await createPricingVersion(plan.id, plan.revision, version)
        : await createPricingPlan({ name: name.trim(), currency, ...version });
      onSaved(saved);
    } catch (cause) {
      setError(adminErrorMessage(cause));
    } finally {
      setSaving(false);
    }
  };

  return (
    <section
      className="panel management-editor"
      aria-label={plan ? '创建价格版本' : '创建价格方案'}
    >
      <div className="panel__heading">
        <div>
          <h2>{plan ? `${plan.name} · 新版本` : '创建价格方案'}</h2>
        </div>
        <button
          className="icon-button"
          type="button"
          disabled={saving}
          onClick={onCancel}
          aria-label="关闭价格编辑"
        >
          <X size={17} />
        </button>
      </div>
      {error && (
        <div className="form-alert" role="alert">
          {error}
        </div>
      )}
      <form className="management-form" onSubmit={(event) => void submit(event)}>
        {!plan && (
          <div className="form-row">
            <label className="form-field">
              <span>方案名称</span>
              <input value={name} onChange={(event) => setName(event.target.value)} />
            </label>
            <label className="form-field">
              <span>币种</span>
              <input
                value={currency}
                maxLength={3}
                onChange={(event) => setCurrency(event.target.value.toUpperCase())}
              />
            </label>
          </div>
        )}
        <div className="form-row">
          <label className="form-field">
            <span>默认输入费率（元 / 百万 Token）</span>
            <input
              inputMode="decimal"
              step={0.001}
              min={0}
              value={inputRate}
              onChange={(event) => setInputRate(event.target.value)}
            />
          </label>
          <label className="form-field">
            <span>默认输出费率（元 / 百万 Token）</span>
            <input
              inputMode="decimal"
              step={0.001}
              min={0}
              value={outputRate}
              onChange={(event) => setOutputRate(event.target.value)}
            />
          </label>
          <label className="form-field">
            <span>默认缓存命中输入价（元 / 百万 Token）</span>
            <input
              aria-label="默认缓存命中输入价（元 / 百万 Token）"
              inputMode="decimal"
              step={0.001}
              min={0}
              placeholder="留空 = 无折扣"
              value={cachedRate}
              onChange={(event) => setCachedRate(event.target.value)}
            />
            <small className="form-hint">填 0 免费，最多 3 位小数。 </small>
          </label>
        </div>
        <label className="management-check">
          <input
            type="checkbox"
            checked={allowEstimated}
            onChange={(event) => setAllowEstimated(event.target.checked)}
          />
          允许 estimated usage 进入账本
        </label>
        {models.length > 0 && (
          <div className="rate-overrides">
            <strong>按逻辑模型覆盖（单位：元/百万 Token，留空使用默认费率）</strong>
            {models.map((model) => (
              <div className="rate-row" key={model.id}>
                <span>{model.name}</span>
                <input
                  aria-label={`${model.name} 输入覆盖费率`}
                  placeholder="输入"
                  inputMode="decimal"
                  value={rates[model.id]?.input ?? ''}
                  onChange={(event) =>
                    setRates((current) => ({
                      ...current,
                      [model.id]: {
                        input: event.target.value,
                        output: current[model.id]?.output ?? '',
                        cached: current[model.id]?.cached ?? '',
                      },
                    }))
                  }
                />
                <input
                  aria-label={`${model.name} 输出覆盖费率`}
                  placeholder="输出"
                  inputMode="decimal"
                  value={rates[model.id]?.output ?? ''}
                  onChange={(event) =>
                    setRates((current) => ({
                      ...current,
                      [model.id]: {
                        input: current[model.id]?.input ?? '',
                        output: event.target.value,
                        cached: current[model.id]?.cached ?? '',
                      },
                    }))
                  }
                />
                <input
                  aria-label={`${model.name} 缓存命中输入覆盖价`}
                  placeholder="缓存命中（可空）"
                  inputMode="decimal"
                  value={rates[model.id]?.cached ?? ''}
                  onChange={(event) =>
                    setRates((current) => ({
                      ...current,
                      [model.id]: {
                        input: current[model.id]?.input ?? '',
                        output: current[model.id]?.output ?? '',
                        cached: event.target.value,
                      },
                    }))
                  }
                />
              </div>
            ))}
          </div>
        )}
        {plan && (
          <p>新版本发布后，此方案下所有生效的 API Key 将自动改用新价格，历史账单保持不变。</p>
        )}
        <button className="button button--primary" type="submit" disabled={saving}>
          <Save size={16} />
          {saving ? '保存中…' : plan ? '创建新版本' : '创建方案与版本 1'}
        </button>
      </form>
    </section>
  );
}

export default function BillingPage() {
  const [plans, setPlans] = useState<PricingPlan[] | null>(null);
  const [assignments, setAssignments] = useState<PricingAssignment[] | null>(null);
  const [keys, setKeys] = useState<APIKeyResource[] | null>(null);
  const [subjects, setSubjects] = useState<BillingSubject[] | null>(null);
  const [models, setModels] = useState<LogicalModelResource[] | null>(null);
  const [refreshID, setRefreshID] = useState(0);
  const [editing, setEditing] = useState<PricingPlan | null | undefined>(undefined);
  const [renamingPlan, setRenamingPlan] = useState('');
  const [renameValue, setRenameValue] = useState('');
  const [planBusy, setPlanBusy] = useState('');
  const [error, setError] = useState('');
  const [loadError, setLoadError] = useState('');
  const [loading, setLoading] = useState(true);
  const [savingKey, setSavingKey] = useState('');
  const refresh = useCallback(async (signal?: AbortSignal, background = false) => {
    const fetcher = signal ? withSignal(signal) : undefined;
    if (!background) {
      setLoading(true);
      setError('');
    }
    const [planList, assignmentList, keyList, modelList, subjectList] = await Promise.allSettled([
      listPricingPlans(fetcher),
      listPricingAssignments(fetcher),
      listAPIKeys(fetcher),
      listLogicalModels(fetcher),
      listBillingSubjects(fetcher),
    ]);
    if (signal?.aborted) return;
    setPlans(planList.status === 'fulfilled' ? planList.value : null);
    setAssignments(assignmentList.status === 'fulfilled' ? assignmentList.value : null);
    setKeys(keyList.status === 'fulfilled' ? keyList.value : null);
    setModels(modelList.status === 'fulfilled' ? modelList.value : null);
    const available = subjectList.status === 'fulfilled' ? subjectList.value : null;
    setSubjects(available);
    const missing = [
      planList.status === 'rejected' && '价格方案',
      assignmentList.status === 'rejected' && '生效价格',
      keyList.status === 'rejected' && 'Key 列表',
      modelList.status === 'rejected' && '模型目录',
      subjectList.status === 'rejected' && '开票对象',
    ].filter(Boolean);
    setLoadError(missing.length ? missing.join('、') + '加载失败。请刷新重试。' : '');
    setLoading(false);
  }, []);
  // Opening the version editor cancels stale reads. Closing it starts a fresh
  // read immediately, even if the next scheduled poll is a minute away.
  const refreshPage = usePagePolling(refresh, 0, !editing, Boolean(savingKey));

  const assignmentByKey = useMemo(
    () => new Map(assignments?.map((item) => [item.api_key_id, item])),
    [assignments],
  );
  const activePlans = useMemo(
    () => (plans ?? []).filter((plan) => plan.status === 'active'),
    [plans],
  );
  const archivedPlans = useMemo(
    () => (plans ?? []).filter((plan) => plan.status === 'archived'),
    [plans],
  );
  // 发布版本会迁移方案下全部活跃指派，新指派只允许绑定最新版本。
  const versions = activePlans.flatMap((plan) => {
    const latest = plan.versions.reduce<PricingVersion | null>(
      (latest, version) => (latest === null || version.version > latest.version ? version : latest),
      null,
    );
    return latest === null ? [] : [{ plan, version: latest }];
  });

  const applySavedPlan = (saved: PricingPlan) => {
    setPlans((current) => (current ?? []).map((item) => (item.id === saved.id ? saved : item)));
  };

  const renamePlan = async (plan: PricingPlan) => {
    const name = renameValue.trim();
    if (!name || name === plan.name) {
      setRenamingPlan('');
      return;
    }
    setPlanBusy(plan.id);
    setError('');
    try {
      applySavedPlan(await patchPricingPlan(plan.id, plan.revision, { name }));
      setRenamingPlan('');
    } catch (cause) {
      setError(adminErrorMessage(cause));
    } finally {
      setPlanBusy('');
    }
  };

  const togglePlanStatus = async (plan: PricingPlan) => {
    const status = plan.status === 'active' ? 'archived' : 'active';
    setPlanBusy(plan.id);
    setError('');
    try {
      applySavedPlan(await patchPricingPlan(plan.id, plan.revision, { status }));
    } catch (cause) {
      setError(adminErrorMessage(cause));
    } finally {
      setPlanBusy('');
    }
  };

  const removePlan = async (plan: PricingPlan) => {
    if (!window.confirm(`确定删除价格方案「${plan.name}」？删除后无法恢复。`)) {
      return;
    }
    setPlanBusy(plan.id);
    setError('');
    try {
      await deletePricingPlan(plan.id);
      setPlans((current) => (current ?? []).filter((item) => item.id !== plan.id));
    } catch (cause) {
      setError(adminErrorMessage(cause));
    } finally {
      setPlanBusy('');
    }
  };

  const assign = async (keyID: string, versionID: string) => {
    const current = assignmentByKey.get(keyID);
    setSavingKey(keyID);
    setError('');
    try {
      await setPricingAssignment(keyID, current?.id ?? null, versionID || null);
      setAssignments(await listPricingAssignments());
    } catch (cause) {
      setError(adminErrorMessage(cause));
    } finally {
      setSavingKey('');
    }
  };

  const planCard = (plan: PricingPlan, archived: boolean) => (
    <article
      className={`management-card${archived ? ' management-card--archived' : ''}`}
      key={plan.id}
    >
      <div>
        {renamingPlan === plan.id ? (
          <form
            className="plan-rename-form"
            onSubmit={(event) => {
              event.preventDefault();
              void renamePlan(plan);
            }}
          >
            <input
              aria-label="方案名称"
              value={renameValue}
              maxLength={128}
              autoFocus
              onChange={(event) => setRenameValue(event.target.value)}
            />
            <button
              className="text-button"
              type="submit"
              disabled={planBusy === plan.id || !renameValue.trim()}
            >
              保存
            </button>
            <button
              className="text-button"
              type="button"
              disabled={planBusy === plan.id}
              onClick={() => setRenamingPlan('')}
            >
              取消
            </button>
          </form>
        ) : (
          <strong>{plan.name}</strong>
        )}
        <span>
          {plan.currency} · revision {plan.revision}
          {archived ? ' · 已归档' : ''}
        </span>
      </div>
      <div className="plan-actions">
        {renamingPlan !== plan.id && (
          <button
            className="text-button"
            type="button"
            disabled={planBusy === plan.id}
            aria-label={`重命名 ${plan.name}`}
            onClick={() => {
              setRenameValue(plan.name);
              setRenamingPlan(plan.id);
            }}
          >
            <Pencil size={13} aria-hidden="true" /> 重命名
          </button>
        )}
        {archived ? (
          <button
            className="text-button"
            type="button"
            disabled={planBusy === plan.id}
            aria-label={`恢复 ${plan.name}`}
            onClick={() => void togglePlanStatus(plan)}
          >
            <ArchiveRestore size={13} aria-hidden="true" /> 恢复
          </button>
        ) : (
          <>
            <button
              className="text-button"
              type="button"
              disabled={
                loading || !models || planBusy === plan.id || Boolean(savingKey) || Boolean(editing)
              }
              onClick={() => setEditing(plan)}
            >
              创建新版本
            </button>
            <button
              className="text-button"
              type="button"
              disabled={planBusy === plan.id}
              aria-label={`归档 ${plan.name}`}
              onClick={() => void togglePlanStatus(plan)}
            >
              <Archive size={13} aria-hidden="true" /> 归档
            </button>
          </>
        )}
        <button
          className="text-button text-button--danger"
          type="button"
          disabled={planBusy === plan.id}
          aria-label={`删除 ${plan.name}`}
          onClick={() => void removePlan(plan)}
        >
          <Trash2 size={13} aria-hidden="true" /> 删除
        </button>
      </div>
      {plan.versions.map((version) => (
        <p key={version.id}>
          v{version.version} · 输入 {formatNanoRate(version.default_input_rate)} / 输出{' '}
          {formatNanoRate(version.default_output_rate)} 元/M · 缓存{' '}
          {version.default_cached_input_rate === null
            ? '无折扣'
            : `${formatNanoRate(version.default_cached_input_rate)} 元/M`}{' '}
          · {version.allow_estimated ? '允许估算' : '仅精确'}
        </p>
      ))}
    </article>
  );

  return (
    <div className="page management-page">
      <section className="management-heading">
        <div>
          <h2>计费与账单</h2>
        </div>
        <div>
          <button
            className="button button--secondary"
            type="button"
            onClick={() => {
              refreshPage();
              setRefreshID((v) => v + 1);
            }}
            disabled={loading || Boolean(editing)}
          >
            <RefreshCw size={16} />
            刷新
          </button>
        </div>
      </section>
      {(error || loadError) && (
        <div className="form-alert" role="alert">
          {error || loadError}
        </div>
      )}
      {subjects && (
        <UserBilling subjects={subjects} assignments={assignmentByKey} refreshID={refreshID} />
      )}
      <MoneyBudgetEditor keys={keys ?? []} />
      {editing !== undefined && models && plans && (
        <PricingEditor
          key={editing?.id ?? 'new'}
          plan={editing}
          models={models}
          onCancel={() => setEditing(undefined)}
          onSaved={(saved) => {
            // The transaction replaces assignment IDs. Never submit a pre-migration ID.
            if (editing) setAssignments(null);
            setPlans((current) =>
              editing
                ? (current ?? []).map((item) => (item.id === saved.id ? saved : item))
                : [...(current ?? []), saved],
            );
            setEditing(undefined);
          }}
        />
      )}

      <section className="panel management-section">
        <div className="panel__heading">
          <div>
            <h2>版本化价格方案</h2>
          </div>
          <button
            className="button button--primary"
            type="button"
            disabled={loading || !models || !plans || Boolean(editing)}
            onClick={() => setEditing(null)}
          >
            <Plus size={16} />
            新建方案
          </button>
        </div>
        {plans === null ? (
          <p className="management-empty">加载中…</p>
        ) : activePlans.length === 0 && archivedPlans.length === 0 ? (
          <p className="management-empty">尚未创建价格方案。</p>
        ) : activePlans.length === 0 ? (
          <p className="management-empty">暂无生效方案</p>
        ) : (
          <div className="management-cards">{activePlans.map((plan) => planCard(plan, false))}</div>
        )}
      </section>
      {archivedPlans.length > 0 && (
        <section className="panel management-section">
          <div className="panel__heading">
            <div>
              <h2>已归档方案</h2>
            </div>
          </div>
          <div className="management-cards">
            {archivedPlans.map((plan) => planCard(plan, true))}
          </div>
        </section>
      )}
      <section className="panel management-section">
        <div className="panel__heading">
          <div>
            <h2>当前生效价格</h2>
          </div>
        </div>
        <div className="management-table-wrap">
          <table className="management-table">
            <thead>
              <tr>
                <th>API Key</th>
                <th>优先级</th>
                <th>价格版本</th>
              </tr>
            </thead>
            <tbody>
              {keys?.map((key) => (
                <tr key={key.id}>
                  <td>
                    <strong>{key.name}</strong>
                    <small>{key.prefix}</small>
                  </td>
                  <td>{key.priority}</td>
                  <td>
                    <select
                      aria-label={`${key.name} 价格版本`}
                      value={assignmentByKey.get(key.id)?.pricing_version_id ?? ''}
                      disabled={
                        loading || !assignments || !plans || Boolean(savingKey) || Boolean(editing)
                      }
                      onChange={(event) => void assign(key.id, event.target.value)}
                    >
                      <option value="">{assignments && plans ? '不计价' : '—'}</option>
                      {versions.map(({ plan, version }) => (
                        <option key={version.id} value={version.id}>
                          {plan.name} · v{version.version} · {plan.currency}
                        </option>
                      ))}
                      {(() => {
                        // 指派不再指向下拉中任何版本时保留一项禁用选项，避免误显示
                        // 为“不计价”。两种情形：方案已归档，或 active 方案的
                        // legacy 旧版本指派（0.2.9 时代遗留，创建新版本后由
                        // 自动迁移消除）。
                        const current = assignmentByKey.get(key.id);
                        if (!current) return null;
                        const stillActive = versions.some(
                          ({ version }) => version.id === current.pricing_version_id,
                        );
                        if (stillActive) return null;
                        const planArchived = (plans ?? []).some(
                          ({ id, status }) => id === current.plan_id && status === 'archived',
                        );
                        const suffix = planArchived ? '已归档（保持计费）' : '旧版本（保持计费）';
                        return (
                          <option value={current.pricing_version_id} disabled>
                            {current.plan_name} · v{current.plan_version} · {suffix}
                          </option>
                        );
                      })()}
                    </select>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </section>
    </div>
  );
}
