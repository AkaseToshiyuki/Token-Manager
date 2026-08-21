import {
  Activity,
  Clock3,
  Gauge,
  KeyRound,
  RefreshCw,
  Route,
  Server,
  ShieldCheck,
  Zap,
  type LucideIcon,
} from 'lucide-react';
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  type APIKeyResource,
  type BackendResource,
  type LogicalModelResource,
  type RuntimePressure,
  type UsageBucket,
  type UsageDimension,
  type UsageMetrics,
  type UsageReport,
  adminErrorMessage,
  getRuntimePressure,
  getUsageReport,
  listAPIKeys,
  listBackends,
  listLogicalModels,
} from './adminApi';

const windows = {
  hour: { label: '1 小时', duration: 60 * 60_000, bucket: 'minute' as UsageBucket },
  day: { label: '24 小时', duration: 24 * 60 * 60_000, bucket: 'hour' as UsageBucket },
  week: { label: '7 天', duration: 7 * 24 * 60 * 60_000, bucket: 'hour' as UsageBucket },
  month: { label: '30 天', duration: 30 * 24 * 60 * 60_000, bucket: 'day' as UsageBucket },
} as const;

type WindowID = keyof typeof windows;

const numberFormatter = new Intl.NumberFormat('zh-CN', { maximumFractionDigits: 1 });

function formatNumber(value: number): string {
  if (value >= 1_000_000_000) return `${numberFormatter.format(value / 1_000_000_000)}B`;
  if (value >= 1_000_000) return `${numberFormatter.format(value / 1_000_000)}M`;
  if (value >= 1_000) return `${numberFormatter.format(value / 1_000)}K`;
  return numberFormatter.format(value);
}

function formatDuration(value: number | null): string {
  if (value === null) return '—';
  const milliseconds = value / 1000;
  if (milliseconds >= 1000) return `${numberFormatter.format(milliseconds / 1000)} s`;
  return `${numberFormatter.format(milliseconds)} ms`;
}

function formatTPS(value: number | null): string {
  return value === null ? '—' : `${numberFormatter.format(value / 1000)} tok/s`;
}

function successRate(metrics: UsageMetrics): string {
  return metrics.requests === 0
    ? '—'
    : `${numberFormatter.format((metrics.succeeded / metrics.requests) * 100)}%`;
}

function coverage(metrics: UsageMetrics): string {
  return metrics.requests === 0
    ? '—'
    : `${numberFormatter.format((metrics.metered_requests / metrics.requests) * 100)}%`;
}

function mergeFilterOptions(
  resources: Array<{ id: string; name: string }>,
  observed: UsageDimension[] | undefined,
): Array<{ id: string; name: string }> {
  const options = new Map(resources.map((item) => [item.id, { id: item.id, name: item.name }]));
  for (const item of observed ?? []) options.set(item.id, { id: item.id, name: item.name });
  return [...options.values()].sort((left, right) => left.name.localeCompare(right.name, 'zh-CN'));
}

function UsageSummary({ metrics }: { metrics: UsageMetrics }) {
  const cards: Array<{
    label: string;
    value: string;
    detail: string;
    icon: LucideIcon;
    tone: string;
  }> = [
    {
      label: '总 Token',
      value: formatNumber(metrics.total_tokens),
      detail: `${formatNumber(metrics.input_tokens)} 输入 · ${formatNumber(metrics.output_tokens)} 输出`,
      icon: Zap,
      tone: 'violet',
    },
    {
      label: '逻辑请求',
      value: formatNumber(metrics.requests),
      detail: `${formatNumber(metrics.metered_requests)} 条具有 Token 观测`,
      icon: Activity,
      tone: 'blue',
    },
    {
      label: '成功率',
      value: successRate(metrics),
      detail: `${formatNumber(metrics.failed)} 失败 · ${formatNumber(metrics.canceled)} 取消`,
      icon: ShieldCheck,
      tone: 'green',
    },
    {
      label: '平均生成速度',
      value: formatTPS(metrics.average_output_tps_milli),
      detail: `平均 TTFT ${formatDuration(metrics.average_ttft_us)}`,
      icon: Gauge,
      tone: 'amber',
    },
  ];
  return (
    <section className="metric-grid usage-metrics" aria-label="用量关键指标">
      {cards.map(({ label, value, detail, icon: Icon, tone }) => (
        <article className="metric-card" key={label}>
          <div className={`metric-card__icon metric-card__icon--${tone}`}>
            <Icon size={19} strokeWidth={1.8} aria-hidden="true" />
          </div>
          <div className="metric-card__copy">
            <span>{label}</span>
            <strong>{value}</strong>
            <small>{detail}</small>
          </div>
        </article>
      ))}
    </section>
  );
}

function UsageChart({ report }: { report: UsageReport }) {
  const maximum = Math.max(1, ...report.series.map((item) => item.total_tokens));
  const dateFormatter = useMemo(
    () =>
      new Intl.DateTimeFormat('zh-CN', {
        month: report.bucket === 'day' ? '2-digit' : undefined,
        day: report.bucket === 'day' ? '2-digit' : undefined,
        hour: report.bucket === 'day' ? undefined : '2-digit',
        minute: report.bucket === 'minute' ? '2-digit' : undefined,
      }),
    [report.bucket],
  );
  const labelEvery = Math.max(1, Math.ceil(report.series.length / 8));
  return (
    <section className="panel usage-chart-panel" aria-labelledby="usage-chart-title">
      <div className="panel__heading">
        <div>
          <span className="eyebrow">时间序列</span>
          <h2 id="usage-chart-title">输入与输出 Token</h2>
        </div>
        <div className="usage-legend" aria-label="图例">
          <span>
            <i className="usage-legend__input" />
            输入
          </span>
          <span>
            <i className="usage-legend__output" />
            输出
          </span>
        </div>
      </div>
      <div className="usage-chart" role="img" aria-label="所选时间窗口的 Token 用量柱状图">
        {report.series.map((item, index) => {
          const inputHeight = (item.input_tokens / maximum) * 100;
          const outputHeight = (item.output_tokens / maximum) * 100;
          return (
            <div className="usage-chart__column" key={item.start_at}>
              <div
                className="usage-chart__bar"
                title={`${dateFormatter.format(new Date(item.start_at))}：${item.input_tokens} 输入，${item.output_tokens} 输出，${item.requests} 请求`}
              >
                <span className="usage-chart__input" style={{ height: `${inputHeight}%` }} />
                <span className="usage-chart__output" style={{ height: `${outputHeight}%` }} />
              </div>
              <small>
                {index % labelEvery === 0 ? dateFormatter.format(new Date(item.start_at)) : ''}
              </small>
            </div>
          );
        })}
      </div>
    </section>
  );
}

function DimensionTable({
  title,
  eyebrow,
  icon: Icon,
  items,
  requestLabel = '请求',
}: {
  title: string;
  eyebrow: string;
  icon: LucideIcon;
  items: UsageDimension[];
  requestLabel?: string;
}) {
  return (
    <section className="panel usage-dimension">
      <div className="panel__heading">
        <div>
          <span className="eyebrow">{eyebrow}</span>
          <h2>
            <Icon size={16} />
            {title}
          </h2>
        </div>
      </div>
      {items.length === 0 ? (
        <p className="usage-dimension__empty">当前窗口没有匹配记录。</p>
      ) : (
        <div className="usage-table-wrap">
          <table className="usage-table">
            <thead>
              <tr>
                <th>名称</th>
                <th>{requestLabel}</th>
                <th>Token</th>
                <th>成功率</th>
                <th>TTFT</th>
                <th>TPS</th>
              </tr>
            </thead>
            <tbody>
              {items.map((item) => (
                <tr key={item.id}>
                  <td>
                    <strong>{item.name}</strong>
                    <small>{item.id}</small>
                  </td>
                  <td>{formatNumber(item.requests)}</td>
                  <td>{formatNumber(item.total_tokens)}</td>
                  <td>{successRate(item)}</td>
                  <td>{formatDuration(item.average_ttft_us)}</td>
                  <td>{formatTPS(item.average_output_tps_milli)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </section>
  );
}

function RuntimePressurePanel({
  pressure,
  backends,
  models,
}: {
  pressure: RuntimePressure;
  backends: BackendResource[];
  models: LogicalModelResource[];
}) {
  const backendNames = new Map(backends.map((backend) => [backend.id, backend.name]));
  const modelNames = new Map(models.map((model) => [model.id, model.name]));
  const physicalNames = new Map(
    models.flatMap((model) =>
      model.targets.map((target) => [target.physical_model_id, target.upstream_model_id] as const),
    ),
  );
  const waitingPriorities = pressure.queue.by_priority
    .map((count, priority) => ({ count, priority }))
    .filter((item) => item.count > 0);
  return (
    <section className="panel runtime-pressure" aria-label="实时路由压力">
      <div className="panel__heading">
        <div>
          <span className="eyebrow">进程内即时快照</span>
          <h2>
            <Gauge size={16} />
            实时路由压力
          </h2>
        </div>
        <div className="runtime-pressure__queue">
          <strong>{pressure.queue.waiting}</strong>
          <span>等待请求</span>
          <small>估算工作量 {formatNumber(pressure.queue.estimated_work_milli / 1000)}</small>
        </div>
      </div>
      {waitingPriorities.length > 0 && (
        <div className="runtime-pressure__priorities">
          {waitingPriorities.map((item) => (
            <span key={item.priority}>
              P{item.priority} · {item.count}
            </span>
          ))}
        </div>
      )}
      {pressure.targets.length === 0 ? (
        <p className="usage-dimension__empty">进程启动后尚未产生调度目标状态。</p>
      ) : (
        <div className="usage-table-wrap">
          <table className="usage-table runtime-pressure__table">
            <thead>
              <tr>
                <th>后端 / 目标</th>
                <th>并发</th>
                <th>工作量</th>
                <th>TTFT EWMA</th>
                <th>TPS EWMA</th>
                <th>样本 / 惩罚</th>
              </tr>
            </thead>
            <tbody>
              {pressure.targets.map((target) => (
                <tr
                  key={`${target.logical_model_id}:${target.physical_model_id}:${target.backend_revision}`}
                >
                  <td>
                    <strong>{backendNames.get(target.backend_id) ?? target.backend_id}</strong>
                    <small>
                      {modelNames.get(target.logical_model_id) ?? target.logical_model_id} →{' '}
                      {physicalNames.get(target.physical_model_id) ?? target.physical_model_id}
                    </small>
                  </td>
                  <td>
                    {target.inflight} / {target.max_concurrency}
                  </td>
                  <td>{formatNumber(target.inflight_work_milli / 1000)}</td>
                  <td>{formatDuration(target.samples > 0 ? target.ewma_ttft_us : null)}</td>
                  <td>
                    {formatTPS(
                      target.samples > 0 && target.ewma_output_tps_milli > 0
                        ? target.ewma_output_tps_milli
                        : null,
                    )}
                  </td>
                  <td>
                    {target.samples} / {formatDuration(target.error_penalty_us)}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      <small className="runtime-pressure__updated">
        快照时间 {new Date(pressure.generated_at).toLocaleString('zh-CN')} ·
        刷新页面数据可获取新状态
      </small>
    </section>
  );
}

export default function UsagePage() {
  const [windowID, setWindowID] = useState<WindowID>('day');
  const [apiKeyID, setAPIKeyID] = useState('');
  const [logicalModelID, setLogicalModelID] = useState('');
  const [backendID, setBackendID] = useState('');
  const [apiKeys, setAPIKeys] = useState<APIKeyResource[]>([]);
  const [models, setModels] = useState<LogicalModelResource[]>([]);
  const [backends, setBackends] = useState<BackendResource[]>([]);
  const [report, setReport] = useState<UsageReport | null>(null);
  const [pressure, setPressure] = useState<RuntimePressure | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');
  const loadSequence = useRef(0);

  useEffect(() => {
    let current = true;
    void Promise.all([listAPIKeys(), listLogicalModels(), listBackends()])
      .then(([keys, logicalModels, backendItems]) => {
        if (!current) return;
        setAPIKeys(keys);
        setModels(logicalModels);
        setBackends(backendItems);
      })
      .catch((cause) => {
        if (current) setError(adminErrorMessage(cause));
      });
    return () => {
      current = false;
    };
  }, []);

  const load = useCallback(async () => {
    const sequence = loadSequence.current + 1;
    loadSequence.current = sequence;
    setLoading(true);
    setError('');
    const selected = windows[windowID];
    const to = Date.now();
    try {
      const [next, nextPressure] = await Promise.all([
        getUsageReport({
          from: to - selected.duration,
          to,
          bucket: selected.bucket,
          api_key_id: apiKeyID || undefined,
          logical_model_id: logicalModelID || undefined,
          backend_id: backendID || undefined,
        }),
        getRuntimePressure(),
      ]);
      if (loadSequence.current === sequence) {
        setReport(next);
        setPressure(nextPressure);
      }
    } catch (cause) {
      if (loadSequence.current === sequence) setError(adminErrorMessage(cause));
    } finally {
      if (loadSequence.current === sequence) setLoading(false);
    }
  }, [apiKeyID, backendID, logicalModelID, windowID]);

  useEffect(() => {
    void load();
  }, [load]);

  useEffect(
    () => () => {
      loadSequence.current += 1;
    },
    [],
  );

  const keyOptions = useMemo(
    () => mergeFilterOptions(apiKeys, report?.by_api_key),
    [apiKeys, report?.by_api_key],
  );
  const modelOptions = useMemo(
    () => mergeFilterOptions(models, report?.by_logical_model),
    [models, report?.by_logical_model],
  );
  const backendOptions = useMemo(
    () => mergeFilterOptions(backends, report?.by_backend),
    [backends, report?.by_backend],
  );

  return (
    <div className="page page--usage">
      <section className="usage-heading">
        <div>
          <span className="eyebrow">可观测性</span>
          <h2>用量分析</h2>
          <p>按 Key、逻辑模型与实际后端观察 Token、延迟和生成速度。</p>
        </div>
        <button
          className="button button--secondary"
          type="button"
          onClick={() => void load()}
          disabled={loading}
        >
          <RefreshCw size={16} className={loading ? 'spin' : undefined} />
          刷新
        </button>
      </section>

      <section className="panel usage-controls" aria-label="用量筛选">
        <div className="usage-window-tabs">
          {(Object.entries(windows) as Array<[WindowID, (typeof windows)[WindowID]]>).map(
            ([id, option]) => (
              <button
                key={id}
                type="button"
                className={windowID === id ? 'is-active' : ''}
                onClick={() => setWindowID(id)}
              >
                {option.label}
              </button>
            ),
          )}
        </div>
        <div className="usage-filters">
          <label>
            API Key
            <select
              aria-label="API Key 筛选"
              value={apiKeyID}
              onChange={(event) => setAPIKeyID(event.target.value)}
            >
              <option value="">全部 Key</option>
              {keyOptions.map((item) => (
                <option value={item.id} key={item.id}>
                  {item.name}
                </option>
              ))}
            </select>
          </label>
          <label>
            逻辑模型
            <select
              aria-label="逻辑模型筛选"
              value={logicalModelID}
              onChange={(event) => setLogicalModelID(event.target.value)}
            >
              <option value="">全部模型</option>
              {modelOptions.map((item) => (
                <option value={item.id} key={item.id}>
                  {item.name}
                </option>
              ))}
            </select>
          </label>
          <label>
            后端
            <select
              aria-label="后端筛选"
              value={backendID}
              onChange={(event) => setBackendID(event.target.value)}
            >
              <option value="">全部后端</option>
              {backendOptions.map((item) => (
                <option value={item.id} key={item.id}>
                  {item.name}
                </option>
              ))}
            </select>
          </label>
        </div>
      </section>

      {error && (
        <div className="form-alert usage-alert" role="alert">
          <Activity size={18} />
          <span>{error}</span>
        </div>
      )}
      {loading && !report ? (
        <div className="backend-loading usage-loading" role="status">
          <RefreshCw size={20} className="spin" />
          <span>正在聚合用量记录…</span>
        </div>
      ) : report ? (
        <>
          {pressure && (
            <RuntimePressurePanel pressure={pressure} backends={backends} models={models} />
          )}
          <UsageSummary metrics={report.summary} />
          <section className="usage-secondary" aria-label="计量质量与延迟">
            <span>
              <Clock3 size={15} />
              平均排队 <strong>{formatDuration(report.summary.average_queue_us)}</strong>
            </span>
            <span>
              <Gauge size={15} />
              Token 覆盖率 <strong>{coverage(report.summary)}</strong>
            </span>
            <span>
              <ShieldCheck size={15} />
              精确 Token <strong>{formatNumber(report.summary.exact_tokens)}</strong>
            </span>
            <small>
              更新于 {new Date(report.generated_at).toLocaleString('zh-CN')} · 当前浏览器时区
            </small>
          </section>
          <UsageChart report={report} />
          <div className="usage-dimensions">
            <DimensionTable
              title="API Key 用量"
              eyebrow="调用方"
              icon={KeyRound}
              items={report.by_api_key}
            />
            <DimensionTable
              title="逻辑模型用量"
              eyebrow="路由入口"
              icon={Route}
              items={report.by_logical_model}
            />
            <DimensionTable
              title="后端推理压力"
              eyebrow="实际 Attempt"
              icon={Server}
              items={report.by_backend}
              requestLabel="Attempt"
            />
          </div>
        </>
      ) : null}
    </div>
  );
}
