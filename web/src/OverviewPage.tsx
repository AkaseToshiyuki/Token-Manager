import {
  Activity,
  ArrowDownLeft,
  ArrowRight,
  ArrowUpRight,
  Bell,
  KeyRound,
  RefreshCw,
} from 'lucide-react';
import { useEffect, useState } from 'react';
import {
  adminErrorMessage,
  getOverview,
  getRuntimePressure,
  type OverviewReport,
  type RuntimePressure,
} from './adminApi';
import { pageHref } from './navigation';

const format = new Intl.NumberFormat('zh-CN');
const number = (value: number | undefined) => (value === undefined ? '—' : format.format(value));

export default function OverviewPage() {
  const [report, setReport] = useState<OverviewReport | null>(null);
  const [pressure, setPressure] = useState<RuntimePressure | null>(null);
  const [pending, setPending] = useState(true);
  const [error, setError] = useState('');
  const [refresh, setRefresh] = useState(0);

  useEffect(() => {
    let active = true;
    let controller: AbortController | null = null;
    const load = async () => {
      if (document.hidden || controller) return;
      controller = new AbortController();
      const current = controller;
      const timeout = window.setTimeout(() => current.abort(), 10000);
      setPending(true);
      const results = await Promise.allSettled([
        getOverview(current.signal),
        getRuntimePressure(undefined, current.signal),
      ]);
      window.clearTimeout(timeout);
      controller = null;
      if (!active) return;
      if (results[0].status === 'fulfilled') setReport(results[0].value);
      if (results[1].status === 'fulfilled') setPressure(results[1].value);
      const failure = results.find((result) => result.status === 'rejected');
      setError(failure?.status === 'rejected' ? adminErrorMessage(failure.reason) : '');
      setPending(false);
    };
    void load();
    const interval = window.setInterval(() => void load(), 30000);
    const onVisible = () => {
      if (!document.hidden) void load();
    };
    document.addEventListener('visibilitychange', onVisible);
    return () => {
      active = false;
      controller?.abort();
      window.clearInterval(interval);
      document.removeEventListener('visibilitychange', onVisible);
    };
  }, [refresh]);

  const usage = report?.usage;
  const inflight = pressure?.targets.reduce((sum, target) => sum + target.inflight, 0);
  const finalized = usage ? usage.succeeded + usage.failed + usage.canceled : 0;
  const success =
    usage && finalized > 0 ? `${((usage.succeeded / finalized) * 100).toFixed(1)}%` : '—';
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
      value: number(pressure?.queue.waiting),
      detail: inflight === undefined ? '尚未获取' : `${inflight} 个执行中`,
    },
    {
      label: '24 小时 Token',
      value: number(usage?.total_tokens),
      detail: usage ? `${number(usage.requests)} 次请求` : '尚未获取',
    },
  ];

  return (
    <div className="page page--overview">
      <div className="overview-toolbar">
        <div>
          最近 24 小时 <small>每 30 秒刷新</small>
        </div>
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
              {error}{' '}
              {report || pressure
                ? '已保留上次数据；这些数值可能已过期。'
                : '未知指标以 — 显示，请稍后刷新。'}
            </p>
          </div>
        </div>
      )}
      <section className="metric-grid overview-metrics" aria-label="关键指标" aria-busy={pending}>
        {metrics.map(({ label, value, detail }) => (
          <article className="metric-card" key={label}>
            <div className="metric-card__copy">
              <span>{label}</span>
              <strong>{value}</strong>
              <small>{detail}</small>
            </div>
          </article>
        ))}
      </section>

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
          <p className="overview-footnote">仅统计已收到的完整 usage；— 表示暂无数据。</p>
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
