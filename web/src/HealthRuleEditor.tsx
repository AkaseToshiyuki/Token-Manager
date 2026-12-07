import { usePagePolling, withSignal } from './pagePolling';
import { useRef, useState } from 'react';
import { healthRule, adminErrorMessage, type HealthRule } from './adminApi';

export default function HealthRuleEditor() {
  const [rule, setRule] = useState<HealthRule | null>(null),
    [busy, setBusy] = useState(false),
    [message, setMessage] = useState('');
  const [open, setOpen] = useState(false);
  const dirty = useRef(false);
  usePagePolling(
    async (signal) => {
      try {
        const v = await healthRule(undefined, withSignal(signal));
        if (!signal.aborted && !dirty.current) {
          setRule(v);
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
      <summary>健康告警阈值</summary>
      {message && <p role="status">{message}</p>}
      {rule && (
        <form
          className="policy-form"
          onChangeCapture={() => {
            dirty.current = true;
          }}
          onSubmit={async (e) => {
            e.preventDefault();
            setBusy(true);
            try {
              setRule(await healthRule(rule));
              dirty.current = false;
              setMessage('已保存');
            } catch (err) {
              setMessage(adminErrorMessage(err));
            } finally {
              setBusy(false);
            }
          }}
        >
          <label className="management-check policy-toggle">
            <input
              type="checkbox"
              checked={rule.enabled}
              onChange={(e) => setRule({ ...rule, enabled: e.target.checked })}
            />
            自定义阈值
          </label>
          {(
            [
              ['failures', '连续异常次数', 1, 100],
              ['successes', '连续恢复次数', 1, 100],
              ['duration_seconds', '异常持续（秒）', 0, 86400],
              ['cooldown_seconds', '重开冷却（秒）', 0, 86400],
            ] as const
          ).map(([key, label, min, max]) => (
            <label className="form-field" key={key}>
              {label}
              <input
                type="number"
                min={min}
                max={max}
                required
                disabled={!rule.enabled}
                value={rule[key]}
                onChange={(e) => setRule({ ...rule, [key]: Number(e.target.value) })}
              />
            </label>
          ))}
          <button className="button button--primary" disabled={busy}>
            保存阈值
          </button>
        </form>
      )}
    </details>
  );
}
