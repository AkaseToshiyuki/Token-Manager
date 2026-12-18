import { ArrowDown, ArrowUp } from 'lucide-react';
import { useState } from 'react';
import {
  adminErrorMessage,
  type QueueReorderDirection,
  type RuntimeInflightSnapshot,
} from './adminApi';

const timeFormat = new Intl.DateTimeFormat('zh-CN', {
  hour: '2-digit',
  minute: '2-digit',
  second: '2-digit',
  hour12: false,
});
const format = new Intl.NumberFormat('zh-CN');
const integer = (value: number) => format.format(value);

function waitedText(waitedMs: number) {
  if (waitedMs < 1000) return '刚刚';
  if (waitedMs < 60_000) return `${Math.floor(waitedMs / 1000)} 秒`;
  return `${Math.floor(waitedMs / 60_000)} 分 ${Math.floor((waitedMs % 60_000) / 1000)} 秒`;
}

export default function RuntimeSlotsCard({
  snapshot,
  onReorder,
}: {
  snapshot: RuntimeInflightSnapshot | null;
  onReorder: (requestId: string, direction: QueueReorderDirection) => Promise<unknown>;
}) {
  const [error, setError] = useState('');
  const [pendingId, setPendingId] = useState('');
  const waiting = snapshot?.queue.items ?? [];
  const active = snapshot?.routes.reduce((sum, r) => sum + r.slots_used, 0);
  const [notice, setNotice] = useState('');

  async function reorder(requestId: string, direction: QueueReorderDirection) {
    setPendingId(requestId + direction);
    setError('');
    setNotice('');
    try {
      await onReorder(requestId, direction);
      setNotice('队列已更新');
    } catch (reason) {
      setError(adminErrorMessage(reason));
    } finally {
      setPendingId('');
    }
  }

  return (
    <section className="panel performance-card runtime-slots" aria-label="在途与排队">
      <div className="panel__heading">
        <h2>在途与排队</h2>
        {snapshot && (
          <div className="slot-counts">
            <span>执行中 {active}</span>
            <span className={waiting.length ? 'has-waiters' : ''}>排队 {waiting.length}</span>
          </div>
        )}
      </div>
      {error && (
        <p className="overview-error runtime-slots__error" role="alert">
          {error}
        </p>
      )}
      <div className="management-table-wrap slot-scroll">
        <table className="management-table runtime-slots__table">
          <thead>
            <tr>
              <th>逻辑路由</th>
              <th>来源 API Key</th>
              <th>输入 Token</th>
              <th>输出 Token</th>
              <th>首 Token 延迟</th>
              <th>输出速度</th>
            </tr>
          </thead>
          <tbody>
            {!snapshot && (
              <tr>
                <td colSpan={6} className="slot-unused">
                  等待数据
                </td>
              </tr>
            )}
            {snapshot && snapshot.routes.length === 0 && (
              <tr>
                <td colSpan={6} className="slot-unused">
                  暂无活跃逻辑路由
                </td>
              </tr>
            )}
            {snapshot?.routes.map((route) => {
              const unused = Math.max(0, route.slots_total - route.slots_used);
              const rows = [];
              for (const request of route.requests) {
                rows.push(
                  <tr className="slot-active" key={request.request_id}>
                    <td data-label="逻辑路由">{route.route_name || route.logical_model_id}</td>
                    <td data-label="来源 API Key">{request.api_key_name || request.api_key_id}</td>
                    <td data-label="输入 Token">
                      {request.input_observed ? '' : '~'}
                      {integer(request.input_tokens)}
                    </td>
                    <td data-label="输出 Token">
                      {request.input_observed || request.output_tokens > 0
                        ? integer(request.output_tokens)
                        : '—'}
                    </td>
                    <td data-label="首 Token 延迟">
                      {request.first_token_ms === null
                        ? '—'
                        : `${integer(request.first_token_ms)} ms`}
                    </td>
                    <td data-label="输出速度">
                      {request.output_tps_milli === null
                        ? '—'
                        : `${(request.output_tps_milli / 1000).toFixed(1)} tok/s`}
                    </td>
                  </tr>,
                );
              }
              if (unused > 0) {
                rows.push(
                  <tr className="slot-unused" key={`${route.logical_model_id}-unused`}>
                    <td>{route.route_name || route.logical_model_id}</td>
                    <td colSpan={5}>{unused === 1 ? '未使用' : `未使用 × ${integer(unused)}`}</td>
                  </tr>,
                );
              }
              return rows;
            })}
          </tbody>
        </table>
      </div>
      <h3 id="waiting-queue" tabIndex={-1}>
        等待队列 <small role="status">{notice}</small>
      </h3>
      <div className="management-table-wrap slot-scroll">
        <table className="management-table runtime-slots__queue" aria-label="等待队列">
          <thead>
            <tr>
              <th>逻辑路由</th>
              <th>API 名称</th>
              <th>优先级</th>
              <th>路由位次</th>
              <th>等待原因</th>
              <th>已等待</th>
              <th>预计开始</th>
              <th>顺序调整</th>
            </tr>
          </thead>
          <tbody>
            {waiting.length === 0 ? (
              <tr>
                <td colSpan={8} className="slot-unused">
                  {snapshot ? '无等待队列' : '等待数据'}
                </td>
              </tr>
            ) : (
              waiting.map((item) => (
                <tr key={item.request_id}>
                  <td data-label="逻辑路由">{item.route_name || item.logical_model_id}</td>
                  <td data-label="API 名称">{item.api_key_name || item.api_key_id}</td>
                  <td data-label="优先级">{item.priority}</td>
                  <td data-label="路由位次">{item.position ? `第 ${item.position} 位` : '—'}</td>
                  <td data-label="等待原因">
                    <span className={'queue-reason ' + (item.reason ?? '')}>
                      {item.reason === 'key_concurrency'
                        ? 'Key 并发已满'
                        : item.reason === 'backend_capacity'
                          ? '后端槽位已满'
                          : '—'}
                    </span>
                  </td>
                  <td data-label="已等待">{waitedText(item.waited_ms)}</td>
                  <td data-label="预计开始">
                    {item.estimated_start_at ? timeFormat.format(item.estimated_start_at) : '—'}
                  </td>
                  <td data-label="顺序调整">
                    <button
                      type="button"
                      className="text-button slot-move"
                      aria-label={`上移 ${item.api_key_name || item.api_key_id}`}
                      disabled={!item.can_move_up || pendingId !== ''}
                      onClick={() => reorder(item.request_id, 'up')}
                    >
                      <ArrowUp size={16} />
                    </button>
                    <button
                      type="button"
                      className="text-button slot-move"
                      aria-label={`下移 ${item.api_key_name || item.api_key_id}`}
                      disabled={!item.can_move_down || pendingId !== ''}
                      onClick={() => reorder(item.request_id, 'down')}
                    >
                      <ArrowDown size={16} />
                    </button>
                  </td>
                </tr>
              ))
            )}
          </tbody>
        </table>
      </div>
    </section>
  );
}
