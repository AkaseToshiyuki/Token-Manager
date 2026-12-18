import PerformanceCard from './PerformanceCard';
import RuntimeSlotsCard from './RuntimeSlotsCard';
import {
  Activity,
  ArrowDownLeft,
  ArrowRight,
  ArrowUpRight,
  Bell,
  KeyRound,
  RefreshCw,
} from 'lucide-react';
import { useCallback, useRef, useState } from 'react';
import { usePagePolling } from './pagePolling';
import {
  adminErrorMessage,
  finishedSuccessRate,
  getOverview,
  getPerformance,
  getRuntimeInflight,
  reorderQueueItem,
  type OverviewReport,
  type PerformanceSnapshot,
  type QueueReorderDirection,
  type RuntimeInflightSnapshot,
} from './adminApi';
import { pageHref } from './navigation';

const format = new Intl.NumberFormat('zh-CN');
const compact = new Intl.NumberFormat('zh-CN', { notation: 'compact', maximumFractionDigits: 2 });
const number = (value: number | undefined) => (value === undefined ? '—' : format.format(value));

export default function OverviewPage() {
  const [report, setReport] = useState<OverviewReport | null>(null);
  const [pressure, setPressure] = useState<PerformanceSnapshot | null>(null);
  const [runtime, setRuntime] = useState<RuntimeInflightSnapshot | null>(null);
  const [pending, setPending] = useState(true);
  const [error, setError] = useState('');
  const [refresh, setRefresh] = useState(0);

  const queueRevision = useRef(0);
  usePagePolling(async (signal, background) => {
    const revision = queueRevision.current;
    if (!background) setPending(true);
    const results = await Promise.allSettled([
      getOverview(signal),
      getPerformance(signal),
      getRuntimeInflight(signal),
    ]);
    if (signal.aborted) return;
    if (results[0].status === 'fulfilled') setReport(results[0].value);
    if (results[1].status === 'fulfilled') setPressure(results[1].value);
    if (results[2].status === 'fulfilled' && revision === queueRevision.current)
      setRuntime(results[2].value);
    const failure = results.find((r) => r.status === 'rejected');
    setError(failure?.status === 'rejected' ? adminErrorMessage(failure.reason) : '');
    setPending(false);
  }, refresh);

  const handleReorder = useCallback(async (requestId: string, direction: QueueReorderDirection) => {
    const items = await reorderQueueItem(requestId, direction);
    queueRevision.current++;
    setRuntime((current) => (current ? { ...current, queue: { items } } : current));
  }, []);

  const usage = report?.usage;
  const inflight = pressure?.inflight;
  const rate = usage ? finishedSuccessRate(usage) : null;
  const success = rate === null ? '—' : rate.toFixed(1) + '%';
  const coverage =
    usage && usage.requests > 0
      ? `${((usage.metered_requests / usage.requests) * 100).toFixed(1)}%`
      : '—';
  const metrics = [
    {
      label: '健康后端',
      value: number(report?.healthy_backends),
      detail: report ? `共 ${report.backends} 个 · 已启用且健康` : '尚未获取',
    },
    {
      label: '逻辑模型',
      value: number(report?.logical_models),
      detail: report ? `${report.active_keys} 个有效 Key` : '尚未获取',
    },
    {
      label: '正在排队',
      queue: true,
      value: number(pressure?.waiting),
      detail: inflight === undefined ? '尚未获取' : `${inflight} 个执行中`,
    },
    {
      label: '24 小时 Token',
      value: number(usage?.total_tokens),
      short:
        usage && usage.total_tokens >= 1_000_000 ? compact.format(usage.total_tokens) : undefined,
      detail: usage ? `${number(usage.requests)} 次请求` : '尚未获取',
    },
  ];

  return (
    <div className="page page--overview">
      <div className="overview-toolbar">
        <div>最近 24 小时</div>
        <button
          className="button button--secondary"
          disabled={pending}
          onClick={() => setRefresh((value) => value + 1)}
        >
          <RefreshCw size={15} className={pending ? 'spin' : ''} />
          {pending ? '读取中…' : '刷新总览'}
        </button>
      </div>
      {error && (
        <div className="overview-error" role="alert">
          <Bell size={18} />
          <div>
            <strong>部分数据暂不可用</strong>
            <p>
              {error} {report || pressure ? '显示上次数据。' : '请稍后刷新。'}
            </p>
          </div>
        </div>
      )}
      <section className="metric-grid overview-metrics" aria-label="关键指标" aria-busy={pending}>
        {metrics.map(({ label, value, short, detail, queue }) => (
          <article className={queue ? 'metric-card queue-link-card' : 'metric-card'} key={label}>
            {queue && (
              <button
                className="queue-link"
                type="button"
                aria-label="查看等待队列"
                onClick={() => {
                  const target = document.getElementById('waiting-queue');
                  target?.focus({ preventScroll: true });
                  target?.scrollIntoView({ block: 'center' });
                }}
              >
                <ArrowRight size={16} />
              </button>
            )}
            <div className="metric-card__copy">
              <span>{label}</span>
              <strong title={short ? value : undefined} aria-label={short ? value : undefined}>
                {short ? (
                  <>
                    <span className="metric-exact">{value}</span>
                    <span className="metric-compact">{short}</span>
                  </>
                ) : (
                  value
                )}
              </strong>
              <small>{detail}</small>
            </div>
          </article>
        ))}
      </section>

      <PerformanceCard snapshot={pressure} />
      <RuntimeSlotsCard snapshot={runtime} onReorder={handleReorder} />
      <div className="overview-columns">
        <section className="panel overview-usage">
          <div className="panel__heading">
            <div>
              <h2>Token 用量</h2>
            </div>
            <a className="text-button" href={pageHref('usage')}>
              用量分析 <ArrowRight size={15} />
            </a>
          </div>
          <div className="overview-token-split">
            <div>
              <ArrowDownLeft size={18} />
              <span>输入 Token</span>
              <strong>{number(usage?.input_tokens)}</strong>
            </div>
            <div>
              <ArrowUpRight size={18} />
              <span>输出 Token</span>
              <strong>{number(usage?.output_tokens)}</strong>
            </div>
          </div>
          {usage?.requests === 0 && <p className="overview-empty">最近 24 小时还没有推理请求。</p>}
          <dl className="overview-quality">
            <div>
              <dt>已结束请求成功率</dt>
              <dd>{success}</dd>
            </div>
            <div>
              <dt>用量计量覆盖率</dt>
              <dd>{coverage}</dd>
            </div>
            <div>
              <dt>平均首 Token 延迟</dt>
              <dd>
                {usage?.average_ttft_us == null
                  ? '—'
                  : `${(usage.average_ttft_us / 1000).toFixed(0)} ms`}
              </dd>
            </div>
          </dl>
        </section>

        <section className="panel overview-links" aria-label="运营快捷入口">
          <div className="panel__heading">
            <h2>管理</h2>
          </div>
          <div className="overview-actions">
            <a href={pageHref('alerts')}>
              <span className="overview-action-icon">
                <Bell size={21} />
              </span>
              <div>
                <strong>
                  {report
                    ? report.unresolved_incidents
                      ? `${report.unresolved_incidents} 个待处理告警`
                      : '当前没有未解决告警'
                    : '告警状态待确认'}
                </strong>
              </div>
              <ArrowUpRight size={18} />
            </a>
            <a href={pageHref('keys')}>
              <span className="overview-action-icon">
                <KeyRound size={21} />
              </span>
              <div>
                <strong>API Keys</strong>
              </div>
              <ArrowUpRight size={18} />
            </a>
            <a href={pageHref('billing')}>
              <span className="overview-action-icon">
                <Activity size={21} />
              </span>
              <div>
                <strong>计费与账单</strong>
              </div>
              <ArrowUpRight size={18} />
            </a>
          </div>
        </section>
      </div>
      <div className="overview-snapshot-times">
        <span>
          资源与用量更新：
          {report ? new Date(report.generated_at).toLocaleTimeString('zh-CN') : '尚未获取'}
        </span>
        <span>
          队列更新：
          {pressure ? new Date(pressure.generated_at).toLocaleTimeString('zh-CN') : '尚未获取'}
        </span>
      </div>
    </div>
  );
}
