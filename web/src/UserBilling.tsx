import { useState, useRef, useEffect, type FormEvent } from 'react';
import { CircleDollarSign, Download, X } from 'lucide-react';
import {
  adminErrorMessage,
  previewInvoice,
  type BillingSubject,
  type PricingAssignment,
} from './adminApi';
import BillingInsights from './BillingInsights';
import { decimalMicros } from './money';

function formatMoney(microunits: number, currency: string): string {
  return `${currency} ${decimalMicros(microunits)}`;
}

function formatDate(value: number): string {
  return new Intl.DateTimeFormat('zh-CN', {
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
  }).format(new Date(value));
}

function localInput(value: number): string {
  const offset = new Date(value).getTimezoneOffset() * 60_000;
  return new Date(value - offset).toISOString().slice(0, 16);
}

type Result = Awaited<ReturnType<typeof previewInvoice>>;

function Statement({ result, close }: { result: Result; close: () => void }) {
  const { invoice, csv } = result;
  function download() {
    const url = URL.createObjectURL(new Blob(['\uFEFF', csv], { type: 'text/csv;charset=utf-8' }));
    const a = document.createElement('a');
    a.href = url;
    a.download =
      'TokenManager-' +
      localInput(invoice.period_start).slice(0, 10) +
      '-' +
      localInput(invoice.period_end).slice(0, 10) +
      '.csv';
    a.click();
    setTimeout(() => URL.revokeObjectURL(url), 0);
  }
  return (
    <section aria-label="本次账单" className="bill-preview">
      <header>
        <div>
          <strong>{invoice.api_key_name}</strong>
          <small>
            {formatDate(invoice.period_start)} – {formatDate(invoice.period_end)}
          </small>
        </div>
        <div>
          <strong>{formatMoney(invoice.total_amount, invoice.currency)}</strong>
          <small>
            {invoice.request_count.toLocaleString()} 请求 · {invoice.total_tokens.toLocaleString()}{' '}
            Token
          </small>
        </div>
        <div className="management-actions">
          <button type="button" className="button button--secondary" onClick={download}>
            <Download size={15} />
            导出 CSV
          </button>
          <button type="button" className="button button--secondary" onClick={close}>
            <X size={15} />
            关闭账单
          </button>
        </div>
      </header>
      {invoice.lines?.length ? (
        <div className="management-table-wrap">
          {' '}
          <table className="management-table invoice-lines">
            <thead>
              <tr>
                <th>模型 / 价格版本</th>
                <th>请求</th>
                <th>输入 Token</th>
                <th>命中 Token</th>
                <th>输出 Token</th>
                <th>输入金额</th>
                <th>命中金额</th>
                <th>输出金额</th>
                <th>合计</th>
              </tr>
            </thead>
            <tbody>
              {invoice.lines.map((line) => (
                <tr
                  key={`${line.logical_model_id}-${line.pricing_version_id}-${line.usage_accuracy}-${line.cached_input_rate}`}
                >
                  <td>
                    <strong>{line.logical_model_name}</strong>
                    <small>
                      {line.pricing_plan_name} v{line.pricing_plan_version} ·{' '}
                      {line.usage_accuracy === 'exact' ? '精确' : '估算'}
                    </small>
                  </td>
                  <td>{line.request_count.toLocaleString()}</td>
                  <td>{line.input_tokens.toLocaleString()}</td>
                  <td>
                    {line.cached_input_tokens === 0
                      ? '—'
                      : line.cached_input_tokens.toLocaleString()}
                  </td>
                  <td>{line.output_tokens.toLocaleString()}</td>
                  <td>{formatMoney(line.input_amount, invoice.currency)}</td>
                  <td>
                    {line.cached_input_tokens === 0
                      ? '—'
                      : formatMoney(line.cached_input_amount, invoice.currency)}
                  </td>
                  <td>{formatMoney(line.output_amount, invoice.currency)}</td>
                  <td>{formatMoney(line.total_amount, invoice.currency)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : null}
    </section>
  );
}

export default function UserBilling({
  subjects,
  assignments,
  refreshID,
}: {
  subjects: BillingSubject[];
  assignments: Map<string, PricingAssignment>;
  refreshID: number;
}) {
  const billingSubjects = subjects.filter((k) => k.status === 'active' || k.last_usage_at);

  const [selected, setInvoiceKey] = useState(() => {
    const link = new URLSearchParams(window.location.hash.split('?')[1]).get('key');
    if (link) return billingSubjects.some((k) => k.id === link) ? link : '';
    const active = billingSubjects.filter((k) => k.status === 'active');
    return (
      (active.length ? active : billingSubjects).reduce<BillingSubject | undefined>(
        (best, k) => (!best || (k.last_usage_at ?? 0) > (best.last_usage_at ?? 0) ? k : best),
        undefined,
      )?.id ?? ''
    );
  });
  const invoiceKey = billingSubjects.some((k) => k.id === selected) ? selected : '';
  const [currency, setCurrency] = useState<string | null>(null);
  const invoiceCurrency = currency ?? assignments.get(invoiceKey)?.currency ?? 'CNY';
  const [periodStart, setPeriodStart] = useState(() => localInput(Date.now() - 30 * 86400000));
  const [periodEnd, setPeriodEnd] = useState(() => localInput(Date.now()));
  const [result, setResult] = useState<Result | null>(null);
  const [error, setError] = useState('');
  const [generating, setGenerating] = useState(false);
  const pending = useRef<AbortController>();
  useEffect(() => {
    return () => pending.current?.abort();
  }, []);
  useEffect(() => {
    clearPreview();
  }, [refreshID, invoiceCurrency, invoiceKey]);
  function clearPreview() {
    pending.current?.abort();
    setResult(null);
    setError('');
    setGenerating(false);
  }
  async function createInvoice(event: FormEvent) {
    event.preventDefault();
    clearPreview();
    const start = new Date(periodStart).getTime(),
      end = new Date(periodEnd).getTime();
    if (
      !invoiceKey ||
      !/^[A-Z]{3}$/.test(invoiceCurrency) ||
      !Number.isFinite(start) ||
      !Number.isFinite(end) ||
      start >= end ||
      end > Date.now() ||
      end - start > 366 * 86400000
    ) {
      setError('请检查币种和账期');
      return;
    }
    const controller = new AbortController();
    pending.current = controller;
    setGenerating(true);
    try {
      const next = await previewInvoice(
        { api_key_id: invoiceKey, currency: invoiceCurrency, period_start: start, period_end: end },
        controller.signal,
      );
      if (!controller.signal.aborted) setResult(next);
    } catch (cause) {
      if (!controller.signal.aborted) setError(adminErrorMessage(cause));
    } finally {
      if (!controller.signal.aborted) setGenerating(false);
    }
  }
  return (
    <section className="user-billing" aria-label="用户账单">
      <div className="panel management-section">
        <div className="panel__heading">
          <h2>用户账单</h2>
        </div>
        <form
          className="invoice-form"
          onChange={clearPreview}
          onSubmit={(event) => void createInvoice(event)}
        >
          <label className="form-field">
            <span>API Key</span>
            <select
              aria-label="账单筛选"
              value={invoiceKey}
              onChange={(event) => {
                const id = event.target.value;
                setInvoiceKey(id);
                setCurrency(null);
                window.history.replaceState(null, '', '#/billing?key=' + encodeURIComponent(id));
              }}
            >
              {!invoiceKey && <option value="">选择用户</option>}
              {billingSubjects.map((key) => (
                <option key={key.id} value={key.id}>
                  {key.name}
                  {key.status === 'revoked' ? '（已撤销）' : ''}
                </option>
              ))}
            </select>
          </label>
          <label className="form-field">
            <span>币种</span>
            <input
              value={invoiceCurrency}
              maxLength={3}
              onChange={(event) => setCurrency(event.target.value.toUpperCase())}
            />
          </label>
          <label className="form-field">
            <span>账期开始</span>
            <input
              type="datetime-local"
              value={periodStart}
              onChange={(event) => setPeriodStart(event.target.value)}
            />
          </label>
          <label className="form-field">
            <span>账期结束</span>
            <input
              type="datetime-local"
              value={periodEnd}
              onChange={(event) => setPeriodEnd(event.target.value)}
            />
          </label>
          <button
            className="button button--primary"
            type="submit"
            disabled={generating || !invoiceKey}
          >
            <CircleDollarSign size={16} />
            {generating ? '生成中…' : '生成账单'}
          </button>
        </form>

        {error && (
          <div role="alert" className="form-alert">
            {error}
          </div>
        )}
        {result && <Statement result={result} close={clearPreview} />}
      </div>
      {invoiceKey && <BillingInsights key={invoiceKey} keyID={invoiceKey} refreshID={refreshID} />}
    </section>
  );
}
