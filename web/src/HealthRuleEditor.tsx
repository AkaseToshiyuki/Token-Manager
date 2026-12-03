import { useState } from 'react';
import { healthRule, adminErrorMessage, type HealthRule } from './adminApi';

export default function HealthRuleEditor() {
  const [rule, setRule] = useState<HealthRule | null>(null),
    [busy, setBusy] = useState(false),
    [message, setMessage] = useState('');
  async function load() {
    setBusy(true);
    try {
      setRule(await healthRule());
      setMessage('');
    } catch (e) {
      setMessage(adminErrorMessage(e));
    } finally {
      setBusy(false);
    }
  }
  return (
    <details
      className="panel management-section policy-panel"
      onToggle={(e) => {
        if (e.currentTarget.open && !rule && !busy) void load();
      }}
    >
      <summary>健康告警阈值</summary>
      {message && <p role="status">{message}</p>}
      {rule && (
        <form
          className="policy-form"
          onSubmit={async (e) => {
            e.preventDefault();
            setBusy(true);
            try {
              setRule(await healthRule(rule));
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
