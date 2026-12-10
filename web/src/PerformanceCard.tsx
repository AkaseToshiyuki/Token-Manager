import type { MetricHistory, PerformanceMetric, PerformanceSnapshot } from './adminApi';

const states: Record<string, string> = {
  healthy: '健康',
  degraded: '降级',
  unhealthy: '异常',
  unknown: '未知',
  unavailable: '不可用',
  disabled: '停用',
};
// output_tps_total 是所有在途流瞬时速率之和（总体口径），后端为 0.2.7 新增
// 字段；旧后端缺失时按 null 处理。output_tps 是调度器单流速率的 EWMA 均值，
// 两者口径不同，展示位不得混用。
type CardMetric = PerformanceMetric | 'output_tps_total';
const metrics: { key: CardMetric; label: string }[] = [
  { key: 'inflight', label: '在途' },
  { key: 'rpm', label: '请求/分' },
  { key: 'input_tokens', label: '输入 Token/分' },
  { key: 'output_tokens', label: '输出 Token/分' },
  { key: 'ttft_ms', label: '首 Token 均值' },
  { key: 'output_tps_total', label: '总输出速度·10 秒均值' },
  { key: 'output_tps', label: '单流均值' },
];
const integer = new Intl.NumberFormat('zh-CN', { maximumFractionDigits: 0 });
function metricValue(key: CardMetric, value: number | null) {
  if (value === null) return '—';
  if (key === 'ttft_ms') return integer.format(value) + ' ms';
  if (key === 'output_tps' || key === 'output_tps_total') return value.toFixed(1) + ' tok/s';
  return integer.format(value);
}

function metricHistory(
  resource: { history: Record<PerformanceMetric, MetricHistory> },
  key: CardMetric,
): MetricHistory {
  if (key !== 'output_tps_total') return resource.history[key];
  const total = (resource.history as Record<string, MetricHistory | undefined>)['output_tps_total'];
  return total ?? [];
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
  const peak = Math.max(1, ...samples);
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
      <span>{label}</span>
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
  return (
    <section className="panel performance-card" aria-label="性能监测">
      <div className="panel__heading">
        <h2>性能监测</h2>
        <small>最近 1 分钟</small>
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
                  <div className="perf-metrics">
                    {metrics.map((m) => (
                      <Trend
                        key={m.key}
                        kind={m.key}
                        label={m.label}
                        value={metricValue(
                          m.key,
                          m.key === 'output_tps_total'
                            ? ((v as { output_tps_total?: number | null }).output_tps_total ?? null)
                            : v[m.key],
                        )}
                        times={snapshot.times}
                        values={metricHistory(v, m.key)}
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
