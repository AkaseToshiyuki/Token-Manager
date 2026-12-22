import { memo, useLayoutEffect, useMemo, useRef, useState, type SyntheticEvent } from 'react';
import { createPortal } from 'react-dom';
import {
  adminErrorMessage,
  getBillingInsights,
  type BillingHour,
  type BillingReport,
} from './adminApi';
import { usePagePolling } from './pagePolling';
import './billingInsights.css';

const hour = 3600000,
  day = 24 * hour,
  zone = 8 * hour;
const date = (ms: number) => new Date(ms + zone).toISOString().slice(0, 10);
const clock = (ms: number) => new Date(ms + zone).toISOString().slice(11, 16);
const number = new Intl.NumberFormat('zh-CN');
const count = (v: number) => number.format(v);
function amount(v: bigint) {
  const digits = v.toString().padStart(7, '0');
  return number.format(BigInt(digits.slice(0, -6))) + '.' + digits.slice(-6).replace(/0{1,4}$/, '');
}
type Fee = { input: bigint; output: bigint };
function empty() {
  return { input: 0, output: 0, cached: 0, requests: 0, unpriced: 0, fees: new Map<string, Fee>() };
}
type Totals = ReturnType<typeof empty>;
function add(t: Totals, h: BillingHour) {
  t.input += h.input_tokens;
  t.output += h.output_tokens;
  t.cached += h.cached_input_tokens;
  t.requests += h.requests;
  if (!h.currency) {
    t.unpriced += h.requests;
    return;
  }
  const fee = t.fees.get(h.currency) ?? { input: 0n, output: 0n };
  fee.input += BigInt(h.input_micros);
  fee.output += BigInt(h.output_micros);
  t.fees.set(h.currency, fee);
}
const tokens = (t: Totals) => t.input + t.output;
function aggregate(report: BillingReport, selected: number | null) {
  const recent = empty(),
    month = empty();
  const days = Array.from({ length: Math.ceil((report.to - report.from) / day) }, empty);
  const start = selected ?? Math.floor((report.to - day) / hour) * hour;
  const end = selected === null ? report.to : start + day;
  const hours = Array.from({ length: Math.ceil((end - start) / hour) }, empty);
  const currencies = new Set<string>();
  for (const row of report.hours) {
    if (row.window_days === 1) add(recent, row);
    if (row.window_days <= 30) add(month, row);
    const d = days[Math.floor((row.hour - report.from) / day)];
    if (d) add(d, row);
    const bucket = hours[(row.hour - start) / hour];
    if (bucket && (selected !== null || row.window_days === 1)) {
      add(bucket, row);
      if (row.currency) currencies.add(row.currency);
    }
  }
  return { recent, month, days, hours, start, currencies: [...currencies].sort() };
}

function Summary({ label, t }: { label: string; t: Totals }) {
  return (
    <article className="panel bill-summary" aria-label={label}>
      <h3>{label}</h3>
      <div>
        <strong>{count(tokens(t))}</strong> Token
      </div>
      <div className="bill-split">
        <span>输入 {count(t.input)}</span>
        <span>输出 {count(t.output)}</span>
      </div>
      <div className="bill-fees">
        {[...t.fees].map(([code, fee]) => (
          <b key={code}>
            {code} {amount(fee.input + fee.output)}
          </b>
        ))}
        {t.unpriced > 0 && <small>{count(t.unpriced)} 笔未计价</small>}
        {!t.requests && '暂无用量'}
      </div>
    </article>
  );
}

type Tip = { anchor: HTMLElement; label: string; t: Totals };
function Details({ tip }: { tip: Tip }) {
  const ref = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const box = ref.current!;
    function place() {
      const r = tip.anchor.getBoundingClientRect();
      const top = r.top - box.offsetHeight - 10;
      box.style.left =
        Math.max(
          8,
          Math.min(
            r.left + r.width / 2 - box.offsetWidth / 2,
            window.innerWidth - box.offsetWidth - 8,
          ),
        ) + 'px';
      box.style.top =
        Math.max(
          8,
          top > 8 ? top : Math.min(r.bottom + 10, window.innerHeight - box.offsetHeight - 8),
        ) + 'px';
    }
    place();
    window.addEventListener('scroll', place, true);
    window.addEventListener('resize', place);
    return () => {
      window.removeEventListener('scroll', place, true);
      window.removeEventListener('resize', place);
    };
  }, [tip]);
  const { label, t } = tip;
  return createPortal(
    <div ref={ref} role="tooltip" id="bill-details" className="bill-tip">
      <strong>{label}</strong>
      <div>
        计量请求 <b>{count(t.requests)}</b>
      </div>
      <div>
        输入 Token <b>{count(t.input)}</b>
      </div>
      <div>
        其中缓存 <b>{count(t.cached)}</b>
      </div>
      <div>
        输出 Token <b>{count(t.output)}</b>
      </div>
      <div>
        合计 Token <b>{count(tokens(t))}</b>
      </div>
      {[...t.fees].map(([code, f]) => (
        <section key={code}>
          <div>
            输入金额 <b>{amount(f.input)}</b>
          </div>
          <div>
            输出金额 <b>{amount(f.output)}</b>
          </div>
          <div>
            合计{' '}
            <b>
              {code} {amount(f.input + f.output)}
            </b>
          </div>
        </section>
      ))}
      {t.unpriced > 0 && (
        <div>
          未计价 <b>{count(t.unpriced)} 笔</b>
        </div>
      )}
    </div>,
    document.body,
  );
}

function Dashboard({ report }: { report: BillingReport }) {
  const [choice, choose] = useState<number | null>(null);
  const selected = choice !== null && choice >= report.from ? choice : null;
  const { recent, month, days, hours, start, currencies } = useMemo(
    () => aggregate(report, selected),
    [report, selected],
  );
  const [tip, setTip] = useState<Tip | null>(null);
  const [unit, setUnit] = useState('');
  const codes = useMemo(() => [...new Set(days.flatMap((t) => [...t.fees.keys()]))].sort(), [days]);
  const currency = codes.includes(unit) ? unit : '';
  function inspect(label: string, t: Totals) {
    const show = (e: SyntheticEvent<HTMLElement>) => setTip({ anchor: e.currentTarget, label, t });
    return {
      'aria-label': label + ' · ' + count(tokens(t)) + ' Token',
      'aria-describedby': tip?.label === label ? 'bill-details' : undefined,
      onFocus: show,
      onMouseEnter: show,
      onMouseLeave: () => setTip(null),
      onBlur: () => setTip(null),
      onKeyDown: (e: React.KeyboardEvent) => {
        if (e.key === 'Escape') setTip(null);
      },
    };
  }
  function weight(t: Totals) {
    if (!currency) return tokens(t);
    const fee = t.fees.get(currency);
    return fee ? Number(fee.input + fee.output) : 0;
  }
  const peak = Math.max(1, ...days.map(weight));
  const level = (t: Totals) => Math.ceil(Math.sqrt(weight(t) / peak) * 4);
  const series = [
    { label: 'Token', values: hours.map((t) => [t.input, t.output]) },
    ...currencies.map((code) => ({
      label: code,
      values: hours.map((t) => {
        const f = t.fees.get(code);
        return [Number(f?.input ?? 0n) / 1e6, Number(f?.output ?? 0n) / 1e6];
      }),
    })),
  ];
  return (
    <section className="bill-insights" aria-label="用户账单分析">
      <div className="bill-top">
        <Summary label="近 24 小时" t={recent} />
        <Summary label="近 30 天" t={month} />
        <article className="panel bill-calendar">
          <header>
            <h3>每日账单</h3>
            {codes.length > 0 && (
              <select
                aria-label="热图指标"
                value={currency}
                onChange={(e) => setUnit(e.target.value)}
              >
                <option value="">Token</option>
                {codes.map((code) => (
                  <option key={code} value={code}>
                    金额 · {code}
                  </option>
                ))}
              </select>
            )}
            <span>近 16 周 · 北京时间</span>
          </header>
          <div className="bill-grid">
            {['一', '三', '五', '日'].map((d, i) => (
              <span key={d} style={{ gridRow: 2 + i * 2, gridColumn: 1 }}>
                {d}
              </span>
            ))}
            {Array.from({ length: 16 }, (_, i) => {
              const ms = report.from + i * 7 * day;
              return date(ms).slice(-2) <= '07' && i < 15 ? (
                <span key={ms} style={{ gridRow: 1, gridColumn: i + 2 }}>
                  {Number(date(ms).slice(5, 7))}月
                </span>
              ) : null;
            })}
            {days.map((t, i) => {
              const ms = report.from + i * day;
              return (
                <button
                  type="button"
                  key={ms}
                  {...inspect(date(ms), t)}
                  data-level={level(t)}
                  aria-pressed={selected === ms}
                  style={{ gridRow: (i % 7) + 2, gridColumn: Math.floor(i / 7) + 2 }}
                  onClick={() => choose(selected === ms ? null : ms)}
                />
              );
            })}
          </div>
          <footer>
            <span>
              {date(report.from)} — {date(report.to - 1)}
            </span>
            <span>
              少{' '}
              {[0, 1, 2, 3, 4].map((v) => (
                <i key={v} data-level={v} />
              ))}{' '}
              多
            </span>
          </footer>
        </article>
      </div>
      <article className="panel bill-charts">
        <header>
          <h3>每小时用量与金额</h3>
          <span className="bill-split">
            <span>输入</span>
            <span>输出</span>
          </span>
          {selected !== null ? (
            <>
              <b>{date(selected)}</b>
              <button className="text-button" onClick={() => choose(null)}>
                返回近 24 小时
              </button>
            </>
          ) : (
            <span>近 24 小时</span>
          )}
        </header>
        {series.map(({ label, values }, index) => {
          const max = Math.max(...values.map(([input, output]) => input + output));
          return (
            <div className="bill-plot" key={index}>
              <div className="bill-scale">
                <strong>{label}</strong>
                <span>
                  {max
                    ? new Intl.NumberFormat('zh-CN', {
                        notation: 'compact',
                        maximumSignificantDigits: 3,
                      }).format(max)
                    : ''}
                </span>
                <span>0</span>
              </div>
              <div className="bill-columns">
                {values.map(([input, output], i) => {
                  const ms = start + i * hour;
                  const from = selected === null ? Math.max(ms, report.to - day) : ms;
                  const to = selected === null ? Math.min(ms + hour, report.to) : ms + hour;
                  const title = date(from) + ' ' + clock(from) + ' – ' + clock(to);
                  return (
                    <div
                      key={ms}
                      role="img"
                      tabIndex={index === 0 ? 0 : -1}
                      {...inspect(title, hours[i])}
                      className={tip?.label === title ? 'active' : ''}
                    >
                      <i style={{ height: (max ? (100 * output) / max : 0) + '%' }} />
                      <i style={{ height: (max ? (100 * input) / max : 0) + '%' }} />
                      {index === series.length - 1 && <small>{clock(ms).slice(0, 2)}</small>}
                    </div>
                  );
                })}
              </div>
            </div>
          );
        })}
        {currencies.length === 0 && <p>{hours.some((h) => h.requests) ? '未计价' : '暂无用量'}</p>}
      </article>
      <div className="bill-counts">
        近 24 小时 · 请求 {count(report.requests_24h)} · 成功 {count(report.succeeded_24h)} · 已计量{' '}
        {count(report.metered_24h)}
      </div>
      {tip && <Details tip={tip} />}
    </section>
  );
}

function BillingInsights({ keyID, refreshID }: { keyID: string; refreshID: number }) {
  const [report, setReport] = useState<BillingReport | null>(null);
  const [error, setError] = useState('');
  const last = useRef(0);
  usePagePolling(async (signal, background) => {
    if (background && Date.now() - last.current < 30000) return;
    try {
      const data = await getBillingInsights(keyID, signal);
      if (!signal.aborted) {
        setReport(data);
        setError('');
        last.current = Date.now();
      }
    } catch (err) {
      if (!signal.aborted) setError(adminErrorMessage(err));
    }
  }, refreshID);
  return (
    <>
      {error && (
        <div className="form-alert" role="alert">
          {error}
        </div>
      )}
      {report ? <Dashboard report={report} /> : !error && <span>读取中…</span>}
    </>
  );
}
export default memo(BillingInsights);
