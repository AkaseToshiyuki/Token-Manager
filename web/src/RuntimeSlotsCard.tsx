import { ArrowDown, ArrowUp } from 'lucide-react';
import { useState } from 'react';
import {
  adminErrorMessage,
  type QueueReorderDirection,
  type RuntimeInflightSnapshot,
} from './adminApi';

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

  async function reorder(requestId: string, direction: QueueReorderDirection) {
    setPendingId(requestId + direction);
    setError('');
    try {
      await onReorder(requestId, direction);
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
        <small>实时槽位 · 未使用槽以灰字显示</small>
      </div>
      {error && (
        <p className="overview-error runtime-slots__error" role="alert">
          {error}
        </p>
      )}
      <div className="management-table-wrap">
        <table className="management-table runtime-slots__table">
          <thead>
            <tr>
              <th>逻辑路由</th>
              <th>来源 API Key</th>
              <th>
                输入 Token
                <small>（未结束时为估算）</small>
              </th>
              <th>输出 Token</th>
              <th>
                首 Token 延迟
                <small>（进行中）</small>
              </th>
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
              const unused = Math.max(0, route.slots_total - route.requests.length);
              const rows = [];
              for (const request of route.requests) {
                rows.push(
                  <tr key={request.request_id}>
                    <td>{route.route_name || route.logical_model_id}</td>
                    <td>{request.api_key_name || request.api_key_id}</td>
                    <td>
                      {request.input_observed ? '' : '~'}
                      {integer(request.input_tokens)}
                    </td>
                    <td>{integer(request.output_tokens)}</td>
                    <td>
                      {request.first_token_ms === null
                        ? '—'
                        : `${integer(request.first_token_ms)} ms`}
                    </td>
                    <td>
                      {request.output_tps_milli === null
                        ? '—'
                        : `${(request.output_tps_milli / 1000).toFixed(1)} tok/s`}
                    </td>
                  </tr>,
                );
              }
              for (let slot = 0; slot < unused; slot++) {
                rows.push(
                  <tr className="slot-unused" key={`${route.logical_model_id}-unused-${slot}`}>
                    <td>{route.route_name || route.logical_model_id}</td>
                    <td>未使用</td>
                    <td>—</td>
                    <td>—</td>
                    <td>—</td>
                    <td>—</td>
                  </tr>,
                );
              }
              return rows;
            })}
          </tbody>
        </table>
      </div>
      <h3>
        等待队列 <small>目标容量等待，与在途表相互独立</small>
      </h3>
      <div className="management-table-wrap">
        <table className="management-table runtime-slots__queue" aria-label="等待队列">
          <thead>
            <tr>
              <th>逻辑路由</th>
              <th>API 名称</th>
              <th>优先级</th>
              <th>已等待</th>
              <th>顺序调整</th>
            </tr>
          </thead>
          <tbody>
            {waiting.length === 0 ? (
              <tr>
                <td colSpan={5} className="slot-unused">
                  无等待队列
                </td>
              </tr>
            ) : (
              waiting.map((item) => (
                <tr key={item.request_id}>
                  <td>{item.route_name || item.logical_model_id}</td>
                  <td>{item.api_key_name || item.api_key_id}</td>
                  <td>{item.priority}</td>
                  <td>{waitedText(item.waited_ms)}</td>
                  <td>
                    <button
                      type="button"
                      className="text-button slot-move"
                      aria-label={`上移 ${item.api_key_name || item.api_key_id}`}
                      disabled={!item.can_move_up || pendingId !== ''}
                      onClick={() => reorder(item.request_id, 'up')}
                    >
                      <ArrowUp size={13} />
                    </button>
                    <button
                      type="button"
                      className="text-button slot-move"
                      aria-label={`下移 ${item.api_key_name || item.api_key_id}`}
                      disabled={!item.can_move_down || pendingId !== ''}
                      onClick={() => reorder(item.request_id, 'down')}
                    >
                      <ArrowDown size={13} />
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
