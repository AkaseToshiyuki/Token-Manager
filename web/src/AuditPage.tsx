import { usePagePolling } from './pagePolling';
import { useState } from 'react';
import { adminErrorMessage, listAudit, type AuditOutcome } from './adminApi';

const outcomes: Record<AuditOutcome, string> = { success: '成功', failure: '失败', denied: '拒绝' };

export default function AuditPage() {
  const [outcome, setOutcome] = useState<AuditOutcome | ''>('');
  const [pages, setPages] = useState<number[]>([0]);
  const [attempt, setAttempt] = useState(0);
  const [result, setResult] = useState<Awaited<ReturnType<typeof listAudit>> | null>(null);
  const [error, setError] = useState('');
  const cursor = pages[pages.length - 1];
  usePagePolling(
    async (signal, background) => {
      if (!background) {
        setResult(null);
        setError('');
      }
      try {
        const data = await listAudit(cursor, outcome, signal);
        if (!signal.aborted) {
          setResult(data);
          setError('');
        }
      } catch (err) {
        if (!signal.aborted) setError(adminErrorMessage(err));
      }
    },
    JSON.stringify([cursor, outcome, attempt]),
  );
  return (
    <div className="page">
      <section className="panel management-section">
        <div className="panel__heading audit-heading">
          <h2>操作记录</h2>
          <label>
            结果{' '}
            <select
              value={outcome}
              onChange={(event) => {
                setPages([0]);
                setOutcome(event.target.value as AuditOutcome | '');
              }}
            >
              <option value="">全部</option>
              {Object.entries(outcomes).map(([value, label]) => (
                <option key={value} value={value}>
                  {label}
                </option>
              ))}
            </select>
          </label>
        </div>
        {error ? (
          <div role="alert">
            {error}{' '}
            <button className="button button--secondary" onClick={() => setAttempt((n) => n + 1)}>
              重试
            </button>
          </div>
        ) : !result ? (
          <p role="status">正在读取…</p>
        ) : result.items.length === 0 ? (
          <p>暂无记录</p>
        ) : (
          <div className="management-table-wrap">
            <table className="management-table audit-table">
              <thead>
                <tr>
                  {['时间', '操作', '操作人', '结果', '资源'].map((v) => (
                    <th key={v} scope="col">
                      {v}
                    </th>
                  ))}
                </tr>
              </thead>
              <tbody>
                {result.items.map((e) => (
                  <tr key={e.id}>
                    <td data-label="时间">
                      {new Date(e.created_at).toLocaleString('zh-CN', { hour12: false })}
                    </td>
                    <td data-label="操作">{e.event}</td>
                    <td data-label="操作人">{e.actor || '—'}</td>
                    <td data-label="结果">{outcomes[e.outcome]}</td>
                    <td data-label="资源">
                      {[e.resource_type, e.resource_id].filter(Boolean).join(' / ') || '—'}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        {(pages.length > 1 || Boolean(result?.next)) && (
          <nav className="audit-pager" aria-label="日志分页">
            <button
              className="button button--secondary"
              disabled={pages.length === 1}
              onClick={() => setPages((p) => p.slice(0, -1))}
            >
              上一页
            </button>
            <button
              className="button button--secondary"
              disabled={!result?.next}
              onClick={() => {
                if (result?.next) setPages((p) => [...p, result.next]);
              }}
            >
              下一页
            </button>
          </nav>
        )}
      </section>
    </div>
  );
}
