import { ChartTooltip, TokenLegend, TokenStack } from './TokenStack';
import { useTokenStack } from './useTokenStack';
import { usePagePolling, withSignal } from './pagePolling';
import {
  Activity,
  Clock3,
  Download,
  Gauge,
  KeyRound,
  RefreshCw,
  Route,
  ShieldCheck,
  Zap,
  type LucideIcon,
} from 'lucide-react';
import { useEffect, useMemo, useState } from 'react';
import {
  type APIKeyResource,
  type BackendResource,
  type LogicalModelResource,
  type UsageBucket,
  type UsageDimension,
  type UsageMetrics,
  type UsageReport,
  adminErrorMessage,
  finishedSuccessRate,
  getUsageReport,
  listAPIKeys,
  listBackends,
  listLogicalModels,
} from './adminApi';
import { downloadUsageCSV } from './usageCsv';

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
  const rate = finishedSuccessRate(metrics);
  return rate === null ? '—' : numberFormatter.format(rate) + '%';
}

function coverage(metrics: UsageMetrics): string {
  return metrics.requests === 0
    ? '—'
    : `${numberFormatter.format((metrics.metered_requests / metrics.requests) * 100)}%`;
}

function mergeFilterOptions(
  resources: Array<{ id: string; name: string }>,
  observed: UsageDimension[] | undefined,
  selected: string,
): Array<{ id: string; name: string }> {
  const options = new Map(resources.map((item) => [item.id, { id: item.id, name: item.name }]));
  for (const item of observed ?? []) options.set(item.id, { id: item.id, name: item.name });
  if (selected && !options.has(selected)) options.set(selected, { id: selected, name: selected });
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
      label: '已结束请求成功率',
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
  const { visible, change, peak } = useTokenStack();
  const rows = report.series.map((item) => [
    item.cached_input_tokens ?? 0,
    item.input_tokens - (item.cached_input_tokens ?? 0),
    item.output_tokens,
  ]);
  const maximum = peak(rows);
  const [tip, setTip] = useState<{ at: number; anchor: HTMLElement } | null>(null);
  const hovered = tip && report.series.find((row) => row.start_at === tip.at);
  const showDate = report.bucket === 'day' || report.to - report.from > 24 * 60 * 60_000;
  const dateFormatter = useMemo(
    () =>
      new Intl.DateTimeFormat('zh-CN', {
        month: showDate ? '2-digit' : undefined,
        day: showDate ? '2-digit' : undefined,
        hour: report.bucket === 'day' ? undefined : '2-digit',
        minute: report.bucket === 'minute' ? '2-digit' : undefined,
      }),
    [report.bucket, showDate],
  );
  const labelEvery = Math.max(1, Math.ceil(report.series.length / 5));
  return (
    <section className="panel usage-chart-panel" aria-labelledby="usage-chart-title">
      <div className="panel__heading">
        <div>
          <h2 id="usage-chart-title">输入与输出 Token</h2>
        </div>
        <TokenLegend visible={visible} change={change} />
      </div>
      <div className="usage-chart-scroll" tabIndex={0} role="region" aria-label="用量趋势">
        <div
          className="usage-chart"
          style={{
            minWidth: Math.max(
              report.series.length * 8,
              Math.ceil(report.series.length / labelEvery) * (showDate ? 92 : 64),
            ),
          }}
          role="group"
          aria-label="所选时间窗口的 Token 用量柱状图"
        >
          {report.series.map((item, index) => {
            const label = dateFormatter.format(new Date(item.start_at));
            const show = (event: React.SyntheticEvent<HTMLElement>) =>
              setTip({ at: item.start_at, anchor: event.currentTarget });
            return (
              <div className="usage-chart__column" key={item.start_at}>
                <div
                  className="usage-chart__bar"
                  role="img"
                  tabIndex={0}
                  aria-label={label + ' · ' + item.total_tokens + ' Token'}
                  aria-describedby={hovered === item ? 'usage-details' : undefined}
                  onMouseEnter={show}
                  onFocus={show}
                  onMouseLeave={() => setTip(null)}
                  onBlur={() => setTip(null)}
                  onKeyDown={(e) => {
                    if (e.key === 'Escape') setTip(null);
                  }}
                >
                  <TokenStack values={rows[index]} visible={visible} max={maximum} />
                </div>{' '}
                <small>
                  {index % labelEvery === 0 ? dateFormatter.format(new Date(item.start_at)) : ''}
                </small>
              </div>
            );
          })}
        </div>
      </div>
      {tip && hovered && (
        <ChartTooltip anchor={tip.anchor} id="usage-details">
          <strong>{new Date(tip.at).toLocaleString('zh-CN')}</strong>
          <div>
            输入命中 <b>{(hovered.cached_input_tokens ?? 0).toLocaleString()}</b>
          </div>
          <div>
            输入未命中{' '}
            <b>{(hovered.input_tokens - (hovered.cached_input_tokens ?? 0)).toLocaleString()}</b>
          </div>
          <div>
            输出 <b>{hovered.output_tokens.toLocaleString()}</b>
          </div>
          <div>
            合计 Token <b>{hovered.total_tokens.toLocaleString()}</b>
          </div>
          <div>
            请求 <b>{hovered.requests.toLocaleString()}</b>
          </div>
        </ChartTooltip>
      )}
      <details className="usage-bucket-details">
        <summary>查看时间桶数据</summary>
        <div className="usage-table-wrap">
          <table className="usage-table" aria-label="各时间桶精确用量">
            <thead>
              <tr>
                <th scope="col">桶起点（本地时间）</th>
                <th scope="col">输入命中</th>
                <th scope="col">输入未命中</th>
                <th scope="col">输出 Token</th>
                <th scope="col">请求</th>
              </tr>
            </thead>
            <tbody>
              {report.series.map((item) => (
                <tr key={item.start_at}>
                  <th scope="row">{new Date(item.start_at).toLocaleString('zh-CN')}</th>
                  <td>{item.cached_input_tokens ?? 0}</td>
                  <td>{item.input_tokens - (item.cached_input_tokens ?? 0)}</td>
                  <td>{item.output_tokens}</td>
                  <td>{item.requests}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </details>
    </section>
  );
}

function DimensionTable({
  title,
  icon: Icon,
  items,
}: {
  title: string;
  icon: LucideIcon;
  items: UsageDimension[];
}) {
  return (
    <section className="panel usage-dimension">
      <div className="panel__heading">
        <div>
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
          <table className="usage-table" aria-label={title}>
            <thead>
              <tr>
                <th>名称</th>
                <th>请求</th>
                <th>Token</th>
                <th>已结束请求成功率</th>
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

export default function UsagePage() {
  const [windowID, setWindowID] = useState<WindowID>('day');
  const [apiKeyID, setAPIKeyID] = useState('');
  const [logicalModelID, setLogicalModelID] = useState('');
  const [backendID, setBackendID] = useState('');
  const [apiKeys, setAPIKeys] = useState<APIKeyResource[]>([]);
  const [models, setModels] = useState<LogicalModelResource[]>([]);
  const [backends, setBackends] = useState<BackendResource[]>([]);
  const [refresh, setRefresh] = useState(0);
  const selection = useMemo(
    () => ({ windowID, apiKeyID, logicalModelID, backendID, refresh }),
    [windowID, apiKeyID, logicalModelID, backendID, refresh],
  );
  const [snapshot, setSnapshot] = useState<{
    selection: typeof selection;
    report?: UsageReport;
    error?: string;
  } | null>(null);
  const [catalogErrors, setCatalogErrors] = useState<string[]>([]);
  const [exportError, setExportError] = useState<{
    selection: typeof selection;
    message: string;
  } | null>(null);
  const current = snapshot?.selection === selection ? snapshot : null;
  const report = current?.report;
  const loading = !current;
  const hasRecords =
    report && (report.summary.requests > 0 || report.by_backend.some((item) => item.requests > 0));

  useEffect(() => {
    let current = true;
    const controller = new AbortController();
    const fetcher = withSignal(controller.signal);
    setCatalogErrors([]);
    const catalog = <T,>(name: string, request: Promise<T>, save: (value: T) => void) => {
      void request
        .then((value) => {
          if (current) save(value);
        })
        .catch(() => {
          if (current) setCatalogErrors((previous) => [...previous, name]);
        });
    };
    catalog('API Key', listAPIKeys(fetcher), setAPIKeys);
    catalog('逻辑模型', listLogicalModels(fetcher), setModels);
    catalog('后端', listBackends(fetcher), setBackends);
    return () => {
      current = false;
      controller.abort();
    };
  }, [refresh]);

  usePagePolling(async (signal, background) => {
    const selected = windows[selection.windowID],
      to = Date.now();
    try {
      const next = await getUsageReport(
        {
          from: Math.floor((to - selected.duration) / 60000) * 60000,
          to,
          bucket: selected.bucket,
          api_key_id: selection.apiKeyID || undefined,
          logical_model_id: selection.logicalModelID || undefined,
          backend_id: selection.backendID || undefined,
        },
        undefined,
        signal,
      );
      if (!signal.aborted) setSnapshot({ selection, report: next });
    } catch (err) {
      if (!signal.aborted)
        setSnapshot((old) => ({
          selection,
          report: background && old?.selection === selection ? old.report : undefined,
          error: adminErrorMessage(err),
        }));
    }
  }, selection);
  const keyOptions = useMemo(
    () => mergeFilterOptions(apiKeys, report?.by_api_key, apiKeyID),
    [apiKeys, report?.by_api_key, apiKeyID],
  );
  const modelOptions = useMemo(
    () => mergeFilterOptions(models, report?.by_logical_model, logicalModelID),
    [models, report?.by_logical_model, logicalModelID],
  );
  const backendOptions = useMemo(
    () => mergeFilterOptions(backends, report?.by_backend, backendID),
    [backends, report?.by_backend, backendID],
  );

  return (
    <div className="page page--usage">
      <section className="usage-heading">
        <div>
          <h2>用量分析</h2>
        </div>
        <div className="usage-actions">
          <button
            type="button"
            className="button button--secondary"
            disabled={!hasRecords}
            onClick={() => {
              if (!report || !hasRecords) return;
              try {
                downloadUsageCSV(report);
                setExportError(null);
              } catch (cause) {
                setExportError({
                  selection,
                  message:
                    cause instanceof RangeError
                      ? cause.message
                      : '无法生成用量 CSV，请检查浏览器的下载设置并重试。',
                });
              }
            }}
          >
            <Download size={16} aria-hidden="true" />
            导出用量 CSV
          </button>
          <button
            className="button button--secondary"
            type="button"
            onClick={() => setRefresh((value) => value + 1)}
            disabled={loading}
          >
            <RefreshCw size={16} className={loading ? 'spin' : undefined} />
            刷新
          </button>
        </div>
      </section>

      <section className="panel usage-controls" aria-label="用量筛选">
        <div className="usage-window-tabs" role="group" aria-label="时间窗口">
          {(Object.entries(windows) as Array<[WindowID, (typeof windows)[WindowID]]>).map(
            ([id, option]) => (
              <button
                key={id}
                type="button"
                className={windowID === id ? 'is-active' : ''}
                aria-pressed={windowID === id}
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

      {catalogErrors.length > 0 && (
        <div className="form-alert usage-alert" role="alert">
          {catalogErrors.join('、')}筛选目录加载失败，可使用已有选项或刷新重试。
        </div>
      )}
      {current?.error && (
        <div className="form-alert usage-alert" role="alert">
          <Activity size={18} />
          <span>用量查询失败：{current.error} 可点击刷新重试。</span>
        </div>
      )}
      {exportError && exportError.selection === selection && (
        <div className="form-alert usage-alert" role="alert">
          {exportError.message}
        </div>
      )}
      {loading ? (
        <div className="backend-loading usage-loading" role="status">
          <RefreshCw size={20} className="spin" />
          <span>正在聚合用量记录…</span>
        </div>
      ) : report && !hasRecords ? (
        <section className="panel usage-controls" role="status">
          没有匹配的用量记录
        </section>
      ) : report ? (
        <>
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
            <DimensionTable title="API Key 用量" icon={KeyRound} items={report.by_api_key} />
            <DimensionTable title="逻辑模型用量" icon={Route} items={report.by_logical_model} />
          </div>
        </>
      ) : null}
    </div>
  );
}
