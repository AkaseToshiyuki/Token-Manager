import {
  getUsageReport,
  type UsageMetrics,
  type APIKeyResource,
  type BillingSubject,
  type Invoice,
  type InvoiceLine,
  type LogicalModelResource,
  type PricingAssignment,
  type PricingPlan,
  type PricingVersion,
  type PricingVersionInput,
  adminErrorMessage,
  createPricingPlan,
  createPricingVersion,
  deletePricingPlan,
  generateInvoice,
  invoiceDetail,
  listAPIKeys,
  listBillingSubjects,
  listInvoices,
  listLogicalModels,
  listPricingAssignments,
  listPricingPlans,
  patchPricingPlan,
  setPricingAssignment,
} from './adminApi';
import { decimalMicros, formatNanoRate, parseNanoRate } from './money';
import { type FormEvent, Fragment, useCallback, useMemo, useState } from 'react';
import { usePagePolling, withSignal } from './pagePolling';
import InvoiceAdjustmentEditor from './InvoiceAdjustmentEditor';
import MoneyBudgetEditor from './MoneyBudgetEditor';
import {
  Archive,
  ArchiveRestore,
  CircleDollarSign,
  Download,
  Pencil,
  Plus,
  RefreshCw,
  Save,
  Trash2,
  X,
} from 'lucide-react';

type RateDraft = { input: string; output: string; cached: string };

function formatMoney(microunits: number, currency: string): string {
  return `${currency} ${decimalMicros(microunits)}`;
}

function formatDate(value: number): string {
  return new Intl.DateTimeFormat('zh-CN', {
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
  }).format(new Date(value));
}

function localInput(value: number): string {
  const offset = new Date(value).getTimezoneOffset() * 60_000;
  return new Date(value - offset).toISOString().slice(0, 16);
}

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
        <button className="icon-button" type="button" onClick={onCancel} aria-label="关闭价格编辑">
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
            <small className="form-hint">
              缓存命中输入价的折扣范围：留空表示命中部分按输入价计价（无折扣）；填 0
              表示缓存命中免费；最多 3 位小数。
            </small>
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
  const [adjusting, setAdjusting] = useState('');
  const [detailKey, setDetailKey] = useState(
    () => new URLSearchParams(window.location.hash.split('?')[1]).get('key') ?? '',
  );
  const [detail, setDetail] = useState<UsageMetrics | null>(null),
    [detailError, setDetailError] = useState('');
  usePagePolling(
    async (signal) => {
      const to = Date.now();
      try {
        const report = await getUsageReport(
          { from: to - 86400000, to, bucket: 'hour', api_key_id: detailKey },
          undefined,
          signal,
        );
        if (!signal.aborted) {
          setDetail(report.summary);
          setDetailError('');
        }
      } catch (err) {
        if (!signal.aborted) setDetailError(adminErrorMessage(err));
      }
    },
    detailKey,
    Boolean(detailKey),
  );
  const [invoices, setInvoices] = useState<Invoice[] | null>(null);
  const [editing, setEditing] = useState<PricingPlan | null | undefined>(undefined);
  const [renamingPlan, setRenamingPlan] = useState('');
  const [renameValue, setRenameValue] = useState('');
  const [planBusy, setPlanBusy] = useState('');
  const [error, setError] = useState('');
  const [loading, setLoading] = useState(true);
  const [savingKey, setSavingKey] = useState('');
  const now = Date.now();
  const [invoiceKey, setInvoiceKey] = useState('');
  const [invoiceCurrency, setInvoiceCurrency] = useState('CNY');
  const [periodStart, setPeriodStart] = useState(localInput(now - 30 * 24 * 60 * 60_000));
  const [periodEnd, setPeriodEnd] = useState(localInput(now - 60_000));
  const [generating, setGenerating] = useState(false);
  const [expandedInvoice, setExpandedInvoice] = useState('');
  const [invoiceLines, setInvoiceLines] = useState<InvoiceLine[] | null>(null);
  const [linesError, setLinesError] = useState('');

  const refresh = useCallback(async (signal?: AbortSignal, background = false) => {
    const fetcher = signal ? withSignal(signal) : undefined;
    if (!background) {
      setLoading(true);
      setError('');
    }
    const [planList, assignmentList, keyList, modelList, invoiceList, subjectList] =
      await Promise.allSettled([
        listPricingPlans(fetcher),
        listPricingAssignments(fetcher),
        listAPIKeys(fetcher),
        listLogicalModels(fetcher),
        listInvoices(fetcher),
        listBillingSubjects(fetcher),
      ]);
    if (signal?.aborted) return;
    setPlans(planList.status === 'fulfilled' ? planList.value : null);
    setAssignments(assignmentList.status === 'fulfilled' ? assignmentList.value : null);
    setKeys(keyList.status === 'fulfilled' ? keyList.value : null);
    setModels(modelList.status === 'fulfilled' ? modelList.value : null);
    setInvoices(invoiceList.status === 'fulfilled' ? invoiceList.value : null);
    const available = subjectList.status === 'fulfilled' ? subjectList.value : null;
    setSubjects(available);
    setInvoiceKey((current) =>
      available?.some((key) => key.id === current) ? current : (available?.[0]?.id ?? ''),
    );
    const missing = [
      planList.status === 'rejected' && '价格方案',
      assignmentList.status === 'rejected' && '生效价格',
      keyList.status === 'rejected' && 'Key 列表',
      modelList.status === 'rejected' && '模型目录',
      invoiceList.status === 'rejected' && '账单',
      subjectList.status === 'rejected' && '开票对象',
    ].filter(Boolean);
    if (missing.length) setError(missing.join('、') + '加载失败。');
    setLoading(false);
  }, []);
  const refreshPage = usePagePolling(
    refresh,
    0,
    true,
    generating || Boolean(savingKey || adjusting),
  );

  const assignmentByKey = useMemo(
    () => new Map(assignments?.map((item) => [item.api_key_id, item])),
    [assignments],
  );
  // 「生成账单」选择器过滤无账单历史的已撤销 Key（0.2.9）：已撤销且从未
  // 产生发票的 Key 不能再产生新用量，无需出现在选择器中；有账单历史的
  // 已撤销 Key 保留，便于核对其历史账单。
  const billingSubjects = useMemo(
    () =>
      subjects
        ? subjects.filter(
            (subject) =>
              subject.status !== 'revoked' ||
              (invoices ?? []).some((invoice) => invoice.api_key_id === subject.id),
          )
        : subjects,
    [subjects, invoices],
  );
  const activePlans = useMemo(
    () => (plans ?? []).filter((plan) => plan.status === 'active'),
    [plans],
  );
  const archivedPlans = useMemo(
    () => (plans ?? []).filter((plan) => plan.status === 'archived'),
    [plans],
  );
  // 「当前生效价格」只允许绑定 active 方案的最新版本；旧版本不再出现在
  // 新指派下拉中。既有指派按原版本快照继续计费（快照不可变，不自动迁移）。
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
    if (
      !window.confirm(
        `确定删除价格方案「${plan.name}」？该操作不可恢复；若存在历史版本与账单引用，服务端会拒绝并提示改用归档。`,
      )
    ) {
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

  const createInvoice = async (event: FormEvent) => {
    event.preventDefault();
    const start = new Date(periodStart).getTime();
    const end = new Date(periodEnd).getTime();
    if (
      !invoiceKey ||
      !/^[A-Z]{3}$/.test(invoiceCurrency) ||
      !Number.isSafeInteger(start) ||
      !Number.isSafeInteger(end) ||
      start >= end
    ) {
      setError('请选择 Key、币种和有效的已结束账期。');
      return;
    }
    const assignment = assignmentByKey.get(invoiceKey);
    if (assignment && assignment.currency !== invoiceCurrency) {
      const proceed = window.confirm(
        `Key「${assignment.api_key_name}」当前生效价格方案币种为 ${assignment.currency}，` +
          `与账单币种 ${invoiceCurrency} 不一致；币种不匹配会生成 0 请求 / 0 金额的空账单。是否仍要继续？`,
      );
      if (!proceed) return;
    }
    setGenerating(true);
    setError('');
    try {
      await generateInvoice({
        api_key_id: invoiceKey,
        currency: invoiceCurrency,
        period_start: start,
        period_end: end,
      });
      setInvoices(await listInvoices());
    } catch (cause) {
      setError(adminErrorMessage(cause));
    } finally {
      setGenerating(false);
    }
  };

  const toggleInvoiceDetail = async (invoiceID: string) => {
    if (expandedInvoice === invoiceID) {
      setExpandedInvoice('');
      return;
    }
    setExpandedInvoice(invoiceID);
    setInvoiceLines(null);
    setLinesError('');
    try {
      const detail = await invoiceDetail(invoiceID);
      setInvoiceLines(detail.lines ?? []);
    } catch (cause) {
      setLinesError(adminErrorMessage(cause));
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
              disabled={loading || !models || planBusy === plan.id}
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
            onClick={refreshPage}
            disabled={loading}
          >
            <RefreshCw size={16} />
            刷新
          </button>
          <button
            className="button button--primary"
            type="button"
            disabled={loading || !models || !plans}
            onClick={() => setEditing(null)}
          >
            <Plus size={16} />
            新建方案
          </button>
        </div>
      </section>
      {error && (
        <div className="form-alert" role="alert">
          {error}
        </div>
      )}
      {editing !== undefined && models && plans && (
        <PricingEditor
          key={editing?.id ?? 'new'}
          plan={editing}
          models={models}
          onCancel={() => setEditing(undefined)}
          onSaved={(saved) => {
            setPlans((current) =>
              editing
                ? (current ?? []).map((item) => (item.id === saved.id ? saved : item))
                : [...(current ?? []), saved],
            );
            setEditing(undefined);
          }}
        />
      )}
      <MoneyBudgetEditor keys={keys ?? []} />
      <section className="panel management-section">
        <div className="panel__heading">
          <div>
            <h2>版本化价格方案</h2>
          </div>
        </div>
        {plans === null ? (
          <p className="management-empty">加载中…</p>
        ) : activePlans.length === 0 && archivedPlans.length === 0 ? (
          <p className="management-empty">尚未创建价格方案。</p>
        ) : activePlans.length === 0 ? (
          <p className="management-empty">没有生效中的价格方案；已归档方案见下方。</p>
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
          <p className="management-empty">
            归档方案保留历史版本与账单可核对性，不能创建新版本或被新指派；恢复时如与生效方案重名会被拒绝。
          </p>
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
                    {(() => {
                      // 指派指向 active 方案的旧版本时给出醒目提示：
                      // 快照计费不变，是否升级由管理员决定。
                      const current = assignmentByKey.get(key.id);
                      if (!current) return null;
                      const owningPlan = activePlans.find((plan) =>
                        plan.versions.some((version) => version.id === current.pricing_version_id),
                      );
                      if (!owningPlan) return null;
                      const latest = owningPlan.versions.reduce((latest, version) =>
                        version.version > latest.version ? version : latest,
                      );
                      if (latest.id === current.pricing_version_id) return null;
                      return (
                        <small className="price-version-stale" role="note">
                          有新版本 v{latest.version} 可用
                        </small>
                      );
                    })()}
                    <select
                      aria-label={`${key.name} 价格版本`}
                      value={assignmentByKey.get(key.id)?.pricing_version_id ?? ''}
                      disabled={loading || !assignments || !plans || savingKey === key.id}
                      onChange={(event) => void assign(key.id, event.target.value)}
                    >
                      <option value="">{assignments && plans ? '不计价' : '—'}</option>
                      {versions.map(({ plan, version }) => (
                        <option key={version.id} value={version.id}>
                          {plan.name} · v{version.version} · {plan.currency}
                        </option>
                      ))}
                      {(() => {
                        // 当前指派不在可选范围时保留一项禁用选项，避免误显示
                        // 为“不计价”：active 方案的旧版本提示有新版本，归档
                        // 方案明确保持计费。
                        const current = assignmentByKey.get(key.id);
                        if (!current) return null;
                        const owningPlan = activePlans.find((plan) =>
                          plan.versions.some(
                            (version) => version.id === current.pricing_version_id,
                          ),
                        );
                        if (owningPlan) {
                          const latest = owningPlan.versions.reduce((latest, version) =>
                            version.version > latest.version ? version : latest,
                          );
                          return (
                            <option value={current.pricing_version_id} disabled>
                              {current.plan_name} · v{current.plan_version} · 有新版本 v
                              {latest.version} 可用（保持计费）
                            </option>
                          );
                        }
                        return (
                          <option value={current.pricing_version_id} disabled>
                            {current.plan_name} · v{current.plan_version} · 已归档（保持计费）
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
      <section className="panel management-section">
        <div className="panel__heading">
          <div>
            <h2>生成账单</h2>
          </div>
        </div>
        <form className="invoice-form" onSubmit={(event) => void createInvoice(event)}>
          <label className="form-field">
            <span>API Key</span>
            <select value={invoiceKey} onChange={(event) => setInvoiceKey(event.target.value)}>
              {billingSubjects?.map((key) => (
                <option key={key.id} value={key.id}>
                  {key.name}
                  {key.status === 'revoked' ? '（已撤销）' : ''}
                </option>
              ))}
            </select>
          </label>
          <label className="form-field">
            <span>币种</span>
            <input
              value={invoiceCurrency}
              maxLength={3}
              onChange={(event) => setInvoiceCurrency(event.target.value.toUpperCase())}
            />
          </label>
          <label className="form-field">
            <span>账期开始</span>
            <input
              type="datetime-local"
              value={periodStart}
              onChange={(event) => setPeriodStart(event.target.value)}
            />
          </label>
          <label className="form-field">
            <span>账期结束</span>
            <input
              type="datetime-local"
              value={periodEnd}
              onChange={(event) => setPeriodEnd(event.target.value)}
            />
          </label>
          <button
            className="button button--primary"
            type="submit"
            disabled={loading || generating || !invoiceKey}
          >
            <CircleDollarSign size={16} />
            {generating ? '生成中…' : '生成账单'}
          </button>
        </form>
        <label className="billing-key-filter">
          账单筛选{' '}
          <select
            aria-label="账单筛选"
            value={detailKey}
            onChange={(e) => {
              setDetail(null);
              setDetailError('');
              setDetailKey(e.target.value);
            }}
          >
            <option value="">全部 Key</option>
            {billingSubjects?.map((k) => (
              <option key={k.id} value={k.id}>
                {k.name}
              </option>
            ))}
          </select>
        </label>
        {detailKey && (
          <div className="billing-key-summary" aria-label="Key 近 24 小时用量">
            <strong>近 24 小时</strong>
            {detailError ? (
              <span role="alert">{detailError}</span>
            ) : detail ? (
              <>
                <span>
                  计量 {detail.metered_requests.toLocaleString()} / 总{' '}
                  {detail.requests.toLocaleString()} 请求
                </span>
                <span>成功 {detail.succeeded.toLocaleString()}</span>
                <span>输入 {detail.input_tokens.toLocaleString()} Token</span>
                <span>输出 {detail.output_tokens.toLocaleString()} Token</span>
              </>
            ) : (
              <span>读取中…</span>
            )}
          </div>
        )}
        <div className="management-table-wrap">
          <table className="management-table">
            <thead>
              <tr>
                <th>Key / 账期</th>
                <th>请求 / Token</th>
                <th>金额</th>
                <th>操作</th>
              </tr>
            </thead>
            <tbody>
              {invoices
                ?.filter((i) => !detailKey || i.api_key_id === detailKey)
                .map((invoice) => {
                  const emptyBill = invoice.request_count === 0 && invoice.total_amount === 0;
                  return (
                    <Fragment key={invoice.id}>
                      <tr className={emptyBill ? 'invoice-row--empty' : undefined}>
                        <td>
                          <strong>{invoice.api_key_name}</strong>
                          <small>
                            {formatDate(invoice.period_start)} – {formatDate(invoice.period_end)}
                          </small>
                        </td>
                        <td>
                          {invoice.request_count.toLocaleString()} /{' '}
                          {invoice.total_tokens.toLocaleString()}
                          {invoice.cached_input_tokens > 0 && (
                            <small>命中 {invoice.cached_input_tokens.toLocaleString()} Token</small>
                          )}
                        </td>
                        <td>
                          {formatMoney(
                            invoice.net_amount ?? invoice.total_amount,
                            invoice.currency,
                          )}
                          {emptyBill && (
                            <small className="invoice-empty-flag">
                              空账单（0 请求 / 0 金额，常见原因：币种与 Key 生效价格方案不一致）
                            </small>
                          )}
                          {Boolean(invoice.adjustment_count) && (
                            <small>
                              {invoice.voided ? '已作废' : '已调整'} · 原额{' '}
                              {formatMoney(invoice.total_amount, invoice.currency)}
                            </small>
                          )}
                        </td>
                        <td>
                          <a
                            className="text-button"
                            href={`/api/admin/v1/invoices/${encodeURIComponent(invoice.id)}/csv`}
                          >
                            <Download size={14} />
                            CSV
                          </a>
                          <button
                            className="text-button"
                            type="button"
                            onClick={() => setAdjusting(invoice.id)}
                          >
                            调整记录
                          </button>
                          <button
                            className="text-button"
                            type="button"
                            aria-expanded={expandedInvoice === invoice.id}
                            onClick={() => void toggleInvoiceDetail(invoice.id)}
                          >
                            {expandedInvoice === invoice.id ? '收起明细' : '明细'}
                          </button>
                        </td>
                      </tr>
                      {expandedInvoice === invoice.id && (
                        <tr className="invoice-lines-row">
                          <td colSpan={4}>
                            {linesError ? (
                              <span role="alert">{linesError}</span>
                            ) : invoiceLines === null ? (
                              <span>明细读取中…</span>
                            ) : invoiceLines.length === 0 ? (
                              <span className="management-empty">该账单无明细行。</span>
                            ) : (
                              <table className="management-table invoice-lines">
                                <thead>
                                  <tr>
                                    <th>模型 / 价格版本</th>
                                    <th>请求</th>
                                    <th>输入 Token</th>
                                    <th>命中 Token</th>
                                    <th>输出 Token</th>
                                    <th>输入金额</th>
                                    <th>命中金额</th>
                                    <th>输出金额</th>
                                    <th>合计</th>
                                  </tr>
                                </thead>
                                <tbody>
                                  {invoiceLines.map((line) => (
                                    <tr key={`${line.logical_model_id}-${line.usage_accuracy}`}>
                                      <td>
                                        <strong>{line.logical_model_name}</strong>
                                        <small>
                                          {line.pricing_plan_name} v{line.pricing_plan_version} ·{' '}
                                          {line.usage_accuracy === 'exact' ? '精确' : '估算'}
                                        </small>
                                      </td>
                                      <td>{line.request_count.toLocaleString()}</td>
                                      <td>{line.input_tokens.toLocaleString()}</td>
                                      <td>
                                        {line.cached_input_tokens === 0
                                          ? '—'
                                          : line.cached_input_tokens.toLocaleString()}
                                      </td>
                                      <td>{line.output_tokens.toLocaleString()}</td>
                                      <td>{formatMoney(line.input_amount, invoice.currency)}</td>
                                      <td>
                                        {line.cached_input_tokens === 0
                                          ? '—'
                                          : formatMoney(line.cached_input_amount, invoice.currency)}
                                      </td>
                                      <td>{formatMoney(line.output_amount, invoice.currency)}</td>
                                      <td>{formatMoney(line.total_amount, invoice.currency)}</td>
                                    </tr>
                                  ))}
                                </tbody>
                              </table>
                            )}
                          </td>
                        </tr>
                      )}
                    </Fragment>
                  );
                })}
            </tbody>
          </table>
          {invoices && !invoices.some((i) => !detailKey || i.api_key_id === detailKey) && (
            <p className="management-empty">尚无账单。</p>
          )}
          {invoices && invoices.length === 500 && (
            <p className="management-empty">仅显示最近 500 条账单。</p>
          )}
        </div>
      </section>
      {adjusting && (
        <InvoiceAdjustmentEditor
          key={adjusting}
          id={adjusting}
          close={() => setAdjusting('')}
          changed={(saved) =>
            setInvoices((old) => old?.map((i) => (i.id === saved.id ? saved : i)) ?? null)
          }
        />
      )}
    </div>
  );
}
