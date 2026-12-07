import { usePagePolling, withSignal } from './pagePolling';
import { useRef, useState } from 'react';
import { statisticsRetention, adminErrorMessage } from './adminApi';

export default function RetentionEditor() {
  const [settings, setSettings] = useState<{ revision: number; days: number } | null>(null),
    [days, setDays] = useState(''),
    [busy, setBusy] = useState(false),
    [message, setMessage] = useState('');
  const [open, setOpen] = useState(false);
  const dirty = useRef(false);
  usePagePolling(
    async (signal) => {
      try {
        const v = await statisticsRetention(undefined, withSignal(signal));
        if (!signal.aborted && !dirty.current) {
          setSettings(v);
          setDays(v.days ? String(v.days) : '');
        }
      } catch (e) {
        if (!signal.aborted) setMessage(adminErrorMessage(e));
      }
    },
    0,
    open,
    busy,
  );
  return (
    <details
      className="panel management-section policy-panel"
      onToggle={(e) => setOpen(e.currentTarget.open)}
    >
      <summary>性能明细保留期</summary>
      {settings && (
        <form
          className="policy-form"
          onChangeCapture={() => {
            dirty.current = true;
          }}
          onSubmit={async (e) => {
            e.preventDefault();
            setBusy(true);
            try {
              const saved = await statisticsRetention({
                days: Number(days) || 0,
                revision: settings.revision,
              });
              setSettings(saved);
              dirty.current = false;
              setMessage('保留期已保存');
            } catch (err) {
              setMessage(adminErrorMessage(err));
            } finally {
              setBusy(false);
            }
          }}
        >
          <label className="form-field">
            逐请求耗时（天）
            <input
              type="number"
              min="1"
              max="3650"
              placeholder="永久"
              value={days}
              onChange={(e) => setDays(e.target.value)}
            />
          </label>
          <button className="button button--primary" disabled={busy}>
            保存保留期
          </button>
        </form>
      )}
      {message && <p role="status">{message}</p>}
    </details>
  );
}
