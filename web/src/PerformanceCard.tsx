import type { PerformanceSnapshot } from './adminApi';

const states: Record<string, string> = {
  healthy: '健康',
  degraded: '降级',
  unhealthy: '异常',
  unknown: '未知',
  unavailable: '不可用',
  disabled: '停用',
};
export default function PerformanceCard({ snapshot }: { snapshot: PerformanceSnapshot | null }) {
  return (
    <section className="panel performance-card" aria-label="性能监测">
      <div className="panel__heading">
        <h2>性能监测</h2>
        {snapshot && (
          <small>
            排队 {snapshot.waiting} · 执行中 {snapshot.inflight}
          </small>
        )}
      </div>
      {(['route', 'backend'] as const).map((kind) => {
        const rows = snapshot?.resources.filter((item) => item.kind === kind);
        return (
          <div className="performance-group" key={kind}>
            <h3>{kind === 'route' ? '逻辑路由' : '后端服务'}</h3>
            {rows?.length ? (
              <table>
                <thead>
                  <tr>
                    {['名称', '状态', '在途', '请求/分', '首 Token', '输出速度'].map((col) => (
                      <th key={col} scope="col">
                        {col}
                      </th>
                    ))}
                  </tr>
                </thead>
                <tbody>
                  {rows.map((item) => (
                    <tr key={item.id}>
                      <th scope="row">{item.name}</th>
                      <td data-label="状态">
                        <span className={'perf-state perf-state--' + item.state}>
                          {states[item.state] ?? item.state}
                        </span>
                      </td>
                      <td data-label="在途">{item.inflight}</td>
                      <td data-label="请求/分">{item.rpm}</td>
                      <td data-label="首 Token">
                        {item.ttft_ms === null ? '—' : Math.round(item.ttft_ms) + ' ms'}
                      </td>
                      <td data-label="输出速度">
                        {item.output_tps === null ? '—' : item.output_tps.toFixed(1) + ' tok/s'}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            ) : (
              <p className="overview-empty">{snapshot ? '暂无记录' : '等待数据'}</p>
            )}
          </div>
        );
      })}
    </section>
  );
}
