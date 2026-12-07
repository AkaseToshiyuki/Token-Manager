import { usePagePolling, withSignal } from './pagePolling';
import { useEffect, useRef, useState } from 'react';
import { adjustInvoice, invoiceDetail, adminErrorMessage, type Invoice } from './adminApi';
import { parseMicros, decimalMicros } from './money';

export default function InvoiceAdjustmentEditor({
  id,
  close,
  changed,
}: {
  id: string;
  close: () => void;
  changed: (i: Invoice) => void;
}) {
  const [invoice, setInvoice] = useState<Invoice | null>(null),
    [error, setError] = useState(''),
    [kind, setKind] = useState<'adjust' | 'void'>('adjust'),
    [amount, setAmount] = useState(''),
    [reason, setReason] = useState(''),
    [busy, setBusy] = useState(false);
  const heading = useRef<HTMLHeadingElement>(null);
  useEffect(() => {
    heading.current?.focus();
  }, [id]);
  const op = useRef({ fingerprint: '', id: '' });
  usePagePolling(
    async (signal) => {
      try {
        const next = await invoiceDetail(id, withSignal(signal));
        if (!signal.aborted) setInvoice(next);
      } catch (e) {
        if (!signal.aborted) setError(adminErrorMessage(e));
      }
    },
    id,
    true,
    busy || Boolean(amount || reason),
  );
  return (
    <section className="panel management-section policy-panel" aria-label="账单调整">
      <div className="panel__heading">
        <h2 ref={heading} tabIndex={-1}>
          账单调整
        </h2>
        <button type="button" className="text-button" disabled={busy} onClick={close}>
          关闭
        </button>
      </div>
      {error && <p role="alert">{error}</p>}
      {invoice && (
        <>
          <p>
            {invoice.api_key_name} · 应收{' '}
            {decimalMicros(invoice.net_amount ?? invoice.total_amount)} {invoice.currency}
            {invoice.voided ? ' · 已作废' : ''}
          </p>
          {(invoice.adjustments ?? []).map((a) => (
            <p key={a.operation_id}>
              {a.kind === 'void' ? '作废' : '调整'} · {decimalMicros(a.amount_micros)} · {a.reason}
            </p>
          ))}
          {!invoice.voided && (
            <form
              className="policy-form"
              onSubmit={async (e) => {
                e.preventDefault();
                setBusy(true);
                setError('');
                try {
                  const signed = kind === 'void' ? 0 : parseMicros(amount);
                  if (kind === 'adjust' && !signed) throw new Error('调整金额须非零');
                  const payload = {
                    kind,
                    amount_micros: signed,
                    reason: reason.trim(),
                    expected_count: invoice.adjustment_count ?? 0,
                  };
                  const fingerprint = JSON.stringify(payload);
                  if (op.current.fingerprint !== fingerprint) {
                    const bytes = crypto.getRandomValues(new Uint8Array(16));
                    op.current = {
                      fingerprint,
                      id: Array.from(bytes, (x) => x.toString(16).padStart(2, '0')).join(''),
                    };
                  }
                  const saved = await adjustInvoice(id, {
                    ...payload,
                    operation_id: op.current.id,
                  });
                  setInvoice(saved);
                  changed(saved);
                  setReason('');
                  setAmount('');
                } catch (err) {
                  setError(err instanceof Error ? err.message : adminErrorMessage(err));
                } finally {
                  setBusy(false);
                }
              }}
            >
              <label className="form-field">
                操作
                <select value={kind} onChange={(e) => setKind(e.target.value as 'adjust' | 'void')}>
                  <option value="adjust">调整金额</option>
                  <option value="void">全额冲销作废</option>
                </select>
              </label>
              {kind === 'adjust' && (
                <label className="form-field">
                  调整金额
                  <input
                    value={amount}
                    onChange={(e) => setAmount(e.target.value)}
                    placeholder="补收为正，退款为负"
                    required
                  />
                </label>
              )}
              <label className="form-field">
                原因
                <input
                  value={reason}
                  maxLength={240}
                  onChange={(e) => setReason(e.target.value)}
                  required
                />
              </label>
              <button className="button button--primary" disabled={busy || !reason.trim()}>
                {kind === 'void' ? '确认作废' : '提交调整'}
              </button>
            </form>
          )}
        </>
      )}
    </section>
  );
}
