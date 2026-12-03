import { useEffect, useState } from 'react';
import { adminErrorMessage, moneyBudget, type MoneyBudget } from './adminApi';

export function decimalMicros(value: number) {
  const digits = String(Math.abs(value)).padStart(7, '0');
  return (value < 0 ? '-' : '') + digits.slice(0, -6) + '.' + digits.slice(-6);
}
export function parseMicros(value: string) {
  if (!/^-?\d{1,10}(\.\d{1,6})?$/.test(value)) throw new Error('请输入最多六位小数的金额');
  const [whole, frac = ''] = value.replace(/^-/, '').split('.');
  const n = Number(whole + frac.padEnd(6, '0'));
  if (!Number.isSafeInteger(n) || n > 9e15) throw new Error('金额超出范围');
  return value.startsWith('-') ? -n : n;
}

export default function MoneyBudgetEditor({ keys }: { keys: { id: string; name: string }[] }) {
  const [key, setKey] = useState(''),
    [currency, setCurrency] = useState('CNY'),
    [saved, setSaved] = useState<MoneyBudget | null>(null),
    [amount, setAmount] = useState(''),
    [message, setMessage] = useState(''),
    [saving, setSaving] = useState(false);
  useEffect(() => {
    let current = true;
    setSaved(null);
    setMessage('');
    if (key && /^[A-Z]{3}$/.test(currency))
      moneyBudget(key, currency)
        .then((s) => {
          if (current) {
            setSaved(s);
            setAmount(s.limit_micros === null ? '' : decimalMicros(s.limit_micros));
          }
        })
        .catch((e) => {
          if (current) setMessage(adminErrorMessage(e));
        });
    return () => {
      current = false;
    };
  }, [key, currency]);
  return (
    <details className="panel management-section">
      <summary>月度金额预算</summary>
      <form
        className="invoice-form"
        onSubmit={async (e) => {
          e.preventDefault();
          if (!saved || saved.api_key_id !== key || saved.currency !== currency) return;
          setSaving(true);
          try {
            const limit = amount === '' ? null : parseMicros(amount);
            if (limit !== null && limit < 0) throw new Error('预算金额必须大于或等于零');
            setSaved(
              await moneyBudget(key, currency, { revision: saved.revision, limit_micros: limit }),
            );
            setMessage('预算已保存');
          } catch (err) {
            setMessage(err instanceof Error ? err.message : adminErrorMessage(err));
          } finally {
            setSaving(false);
          }
        }}
      >
        <label>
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
        <label>
          币种
          <input
            value={currency}
            disabled={saving}
            maxLength={3}
            onChange={(e) => setCurrency(e.target.value.toUpperCase())}
          />
        </label>
        <label>
          月度上限
          <input
            placeholder="不限"
            disabled={!saved || saving}
            inputMode="decimal"
            value={amount}
            onChange={(e) => setAmount(e.target.value)}
          />
        </label>
        <button className="button button--primary" disabled={!saved || saving}>
          保存预算
        </button>
      </form>
      {saved && (
        <p>
          本月已用 {decimalMicros(saved.spent_micros)} {currency} · 预占{' '}
          {decimalMicros(saved.held_micros)} {currency}
        </p>
      )}
      {message && <p role="status">{message}</p>}
    </details>
  );
}
