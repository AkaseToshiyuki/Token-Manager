import { usePagePolling, withSignal } from './pagePolling';
import { useEffect, useRef, useState } from 'react';
import { adminErrorMessage, moneyBudget, type MoneyBudget } from './adminApi';

import { decimalMicros, parseMicros } from './money';

export default function MoneyBudgetEditor({ keys }: { keys: { id: string; name: string }[] }) {
  const [key, setKey] = useState(''),
    [currency, setCurrency] = useState('CNY'),
    [saved, setSaved] = useState<MoneyBudget | null>(null),
    [amount, setAmount] = useState(''),
    [message, setMessage] = useState(''),
    [saving, setSaving] = useState(false);
  const [open, setOpen] = useState(false);
  const draft = useRef<number | null>(null);
  useEffect(() => {
    draft.current = null;
    setSaved(null);
    setAmount('');
    setMessage('');
  }, [key, currency]);
  usePagePolling(
    async (signal) => {
      try {
        const v = await moneyBudget(key, currency, undefined, withSignal(signal));
        if (!signal.aborted) {
          setSaved(v);
          if (draft.current === null)
            setAmount(v.limit_micros === null ? '' : decimalMicros(v.limit_micros));
        }
      } catch (e) {
        if (!signal.aborted) setMessage(adminErrorMessage(e));
      }
    },
    JSON.stringify([key, currency]),
    open && Boolean(key) && /^[A-Z]{3}$/.test(currency),
    saving,
  );
  return (
    <details
      onToggle={(e) => setOpen(e.currentTarget.open)}
      className="panel management-section policy-panel"
    >
      <summary>月度金额预算（UTC 自然月）</summary>
      <form
        className="policy-form"
        onSubmit={async (e) => {
          e.preventDefault();
          if (!saved || saved.api_key_id !== key || saved.currency !== currency) return;
          setSaving(true);
          try {
            const limit = amount === '' ? null : parseMicros(amount);
            if (limit !== null && limit < 0) throw new Error('预算金额必须大于或等于零');
            setSaved(
              await moneyBudget(key, currency, {
                revision: draft.current ?? saved.revision,
                limit_micros: limit,
              }),
            );
            draft.current = null;
            setMessage('预算已保存');
          } catch (err) {
            setMessage(err instanceof Error ? err.message : adminErrorMessage(err));
          } finally {
            setSaving(false);
          }
        }}
      >
        <label className="form-field">
          Key
          <select value={key} disabled={saving} onChange={(e) => setKey(e.target.value)}>
            <option value="">选择 Key</option>
            {keys.map((k) => (
              <option key={k.id} value={k.id}>
                {k.name}
              </option>
            ))}
          </select>
        </label>
        <label className="form-field">
          币种
          <input
            value={currency}
            disabled={saving}
            maxLength={3}
            onChange={(e) => setCurrency(e.target.value.toUpperCase())}
          />
        </label>
        <label className="form-field">
          月度上限
          <input
            placeholder="不限"
            disabled={!saved || saving}
            inputMode="decimal"
            value={amount}
            onChange={(e) => {
              if (draft.current === null && saved) draft.current = saved.revision;
              setAmount(e.target.value);
            }}
          />
        </label>
        <button className="button button--primary" disabled={!saved || saving}>
          保存预算
        </button>
      </form>
      {saved && (
        <dl className="budget-totals">
          <div>
            <dt>本月已用</dt>
            <dd>
              {decimalMicros(saved.spent_micros)} {currency}
            </dd>
          </div>
          <div>
            <dt>预占</dt>
            <dd>
              {decimalMicros(saved.held_micros)} {currency}
            </dd>
          </div>
        </dl>
      )}
      {message && <p role="status">{message}</p>}
    </details>
  );
}
