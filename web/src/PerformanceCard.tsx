import type { MetricHistory, PerformanceMetric, PerformanceSnapshot } from './adminApi';

const states: Record<string, string> = {
  healthy: '健康',
  degraded: '降级',
  unhealthy: '异常',
  unknown: '未知',
  unavailable: '不可用',
  disabled: '停用',
};
// 总速率按 10 秒输出增量计算，单流为调度器的历史平滑值。
type CardMetric = PerformanceMetric | 'output_tps_total' | 'sessions' | 'cache_hit_pct';
const metrics: { key: CardMetric; label: string }[] = [
  { key: 'inflight', label: '在途' },
  { key: 'rpm', label: '请求/分' },
  { key: 'input_tokens', label: '输入 Token/分' },
  { key: 'output_tokens', label: '输出 Token/分' },
  { key: 'ttft_ms', label: '首 Token 均值' },
  { key: 'output_tps_total', label: '总速率 · 10 秒均值' },
  { key: 'output_tps', label: '单流历史均值' },
];
const backendMetrics: typeof metrics = [
  { key: 'inflight', label: '并发槽' },
  { key: 'sessions', label: '绑定会话' },
  { key: 'cache_hit_pct', label: '缓存命中率' },
  ...metrics.slice(1),
];
const phases = {
  waiting: '等待备用',
  switching: '切换中',
  succeeded: '已切换',
  failed: '切换失败',
  canceled: '已取消',
};
const integer = new Intl.NumberFormat('zh-CN', { maximumFractionDigits: 0 });
function metricValue(key: CardMetric, value: number | null) {
  if (value === null) return '—';
  if (key === 'cache_hit_pct') return value.toFixed(1) + '%';
  if (key === 'ttft_ms') return integer.format(value) + ' ms';
  if (key === 'output_tps' || key === 'output_tps_total') return value.toFixed(1) + ' tok/s';
  return integer.format(value);
}

function Trend({
  label,
  value,
  times,
  values,
  kind,
}: {
  label: string;
  value: string;
  times: number[];
  values: MetricHistory;
  kind?: CardMetric;
}) {
  const end = times[times.length - 1];
  const samples = values.filter((v): v is number => v !== null);
  const peak = kind === 'cache_hit_pct' ? 100 : Math.max(1, ...samples);
  let line = '',
    previous = -1;
  for (let i = 0; i < values.length; i++) {
    const v = values[i];
    if (v === null) {
      previous = -1;
      continue;
    }
    const x = 2 + 116 * (1 - (end - times[i]) / 60000);
    const y = 24 - (21 * v) / peak;
    const start = previous < 0 || times[i] - previous > 1750;
    const point = `${x.toFixed(2)} ${y.toFixed(2)}`;
    line += start ? `M${point}h0.01 ` : `L${point} `;
    previous = times[i];
  }
  return (
    <div className={'perf-trend perf-trend--' + (kind ?? 'queue')}>
      <span
        title={
          kind === 'sessions'
            ? '近 30 分钟活跃的亲和会话'
            : kind === 'cache_hit_pct'
              ? '缓存读取 Token ÷ 输入 Token'
              : label === '并发槽'
                ? '网关在途请求 / 配置容量'
                : undefined
        }
      >
        {label}
      </span>
      <strong>{value}</strong>
      <svg
        viewBox="0 0 120 27"
        preserveAspectRatio="none"
        role="img"
        aria-label={label + '最近一分钟趋势'}
      >
        <title>
          {samples.length
            ? `${label} · 最低 ${metricValue(kind ?? 'inflight', Math.min(...samples))} · 最高 ${metricValue(kind ?? 'inflight', Math.max(...samples))}`
            : '暂无样本'}
        </title>
        <path className="perf-baseline" d="M2 24H118" />
        {line && <path d={line} className="perf-line" />}
      </svg>
    </div>
  );
}

export default function PerformanceCard({ snapshot }: { snapshot: PerformanceSnapshot | null }) {
  const name = (kind: 'route' | 'backend', id: string) =>
    snapshot?.resources.find((v) => v.kind === kind && v.id === id)?.name ?? id;
  return (
    <section className="panel performance-card" aria-label="性能监测">
      <div className="panel__heading">
        <h2>性能监测</h2>
        <small>最近 1 分钟 · Token 按结算统计</small>
      </div>
      {snapshot && (
        <div className="perf-global">
          <Trend
            label="排队"
            value={integer.format(snapshot.waiting)}
            times={snapshot.times}
            values={snapshot.waiting_history}
          />
          <Trend
            label="执行中"
            value={integer.format(snapshot.inflight)}
            times={snapshot.times}
            values={snapshot.inflight_history}
          />
        </div>
      )}
      {!!snapshot?.failovers?.length && (
        <div className="perf-switches" aria-label="故障切换" role="status">
          <strong>故障切换</strong>
          {snapshot.failovers.map((e, i) => (
            <div key={i}>
              <time>{new Date(e.at).toLocaleTimeString('zh-CN', { hour12: false })}</time>
              <b>{name('route', e.route_id)}</b>
              <span>
                {name('backend', e.from)} → {e.to ? name('backend', e.to) : '待分配'}
              </span>
              <span className={'perf-state perf-state--' + e.state}>{phases[e.state]}</span>
            </div>
          ))}
        </div>
      )}
      {(['route', 'backend'] as const).map((kind) => {
        const rows = snapshot?.resources.filter((v) => v.kind === kind);
        return (
          <div className="performance-group" key={kind}>
            <h3>{kind === 'route' ? '逻辑路由' : '后端服务'}</h3>
            {snapshot && rows?.length ? (
              rows.map((v) => (
                <article className="perf-resource" key={v.id}>
                  <header>
                    <strong>{v.name}</strong>
                    <span className={'perf-state perf-state--' + v.state}>
                      {states[v.state] ?? v.state}
                    </span>
                  </header>
                  <div className={'perf-metrics perf-metrics--' + kind}>
                    {(kind === 'backend' ? backendMetrics : metrics).map((m) => (
                      <Trend
                        key={m.key}
                        kind={m.key}
                        label={m.label}
                        value={
                          kind === 'backend' && m.key === 'inflight'
                            ? `${integer.format(v.inflight)} / ${v.slots === undefined ? '—' : integer.format(v.slots)}`
                            : metricValue(m.key, v[m.key] ?? null)
                        }
                        times={snapshot.times}
                        values={v.history[m.key] ?? []}
                      />
                    ))}
                  </div>
                </article>
              ))
            ) : (
              <p className="overview-empty">{snapshot ? '暂无记录' : '等待数据'}</p>
            )}
          </div>
        );
      })}
    </section>
  );
}
