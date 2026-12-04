import { usePagePolling, withSignal } from './pagePolling';
import HealthRuleEditor from './HealthRuleEditor';
import { Bell, Check, Mail, RefreshCw, Save, Send } from 'lucide-react';
import { type FormEvent, useCallback, useRef, useState } from 'react';
import {
  type Incident,
  type NotificationDelivery,
  type SMTPSettings,
  type SMTPSettingsInput,
  acknowledgeIncident,
  adminErrorMessage,
  getSMTPSettings,
  listIncidents,
  listNotificationDeliveries,
  testSMTPSettings,
  updateSMTPSettings,
} from './adminApi';

type SMTPForm = {
  enabled: boolean;
  host: string;
  port: string;
  tlsMode: 'starttls' | 'tls';
  username: string;
  password: string;
  clearPassword: boolean;
  fromAddress: string;
  recipients: string;
};

function formFromSettings(settings: SMTPSettings): SMTPForm {
  return {
    enabled: settings.enabled,
    host: settings.host,
    port: String(settings.port || 587),
    tlsMode: settings.tls_mode === 'tls' ? 'tls' : 'starttls',
    username: settings.username,
    password: '',
    clearPassword: false,
    fromAddress: settings.from_address,
    recipients: (settings.recipients ?? []).join('\n'),
  };
}

function formatDate(value: number | null): string {
  if (value === null) return '—';
  return new Intl.DateTimeFormat('zh-CN', {
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
  }).format(new Date(value));
}

const incidentLabels = { open: '待处理', acknowledged: '已确认', resolved: '已恢复' } as const;
const deliveryLabels = {
  pending: '等待投递',
  sending: '投递中',
  sent: '已发送',
  failed: '已失败',
} as const;

export default function AlertsPage() {
  const [incidents, setIncidents] = useState<Incident[] | null>(null);
  const [deliveries, setDeliveries] = useState<NotificationDelivery[] | null>(null);
  const [settings, setSettings] = useState<SMTPSettings | null>(null);
  const [form, setForm] = useState<SMTPForm>(() =>
    formFromSettings({
      configured: false,
      enabled: false,
      revision: 0,
      host: '',
      port: 0,
      tls_mode: '',
      username: '',
      password_configured: false,
      from_address: '',
      recipients: null,
      created_at: 0,
      updated_at: 0,
    }),
  );
  const [error, setError] = useState('');
  const [notice, setNotice] = useState('');
  const [loading, setLoading] = useState(true);
  const [saving, setSaving] = useState(false);
  const [testing, setTesting] = useState(false);
  const [acknowledging, setAcknowledging] = useState('');

  const dirty = useRef(false);
  const refresh = useCallback(async (signal?: AbortSignal, background = false) => {
    const fetcher = signal ? withSignal(signal) : undefined;
    if (!background) {
      setLoading(true);
      setError('');
    }
    const [events, smtp, mail] = await Promise.allSettled([
      listIncidents(fetcher),
      getSMTPSettings(fetcher),
      listNotificationDeliveries(fetcher),
    ]);
    if (signal?.aborted) return;
    setIncidents(events.status === 'fulfilled' ? events.value : null);
    setDeliveries(mail.status === 'fulfilled' ? mail.value : null);
    if (!dirty.current) {
      setSettings(smtp.status === 'fulfilled' ? smtp.value : null);
      if (smtp.status === 'fulfilled') setForm(formFromSettings(smtp.value));
    }
    const missing = [
      events.status === 'rejected' && '健康事件',
      smtp.status === 'rejected' && 'SMTP 设置',
      mail.status === 'rejected' && '投递记录',
    ].filter(Boolean);
    if (missing.length) setError(missing.join('、') + '加载失败。');
    setLoading(false);
  }, []);
  const refreshPage = usePagePolling(refresh, 0, true, saving || testing || Boolean(acknowledging));

  const save = async (event: FormEvent) => {
    event.preventDefault();
    const port = Number(form.port);
    const recipients = form.recipients
      .split(/[\n,]/)
      .map((value) => value.trim())
      .filter(Boolean);
    if (
      !form.host.trim() ||
      !Number.isInteger(port) ||
      port < 1 ||
      port > 65535 ||
      !form.fromAddress.trim() ||
      recipients.length === 0
    ) {
      setError('请填写有效的 SMTP 主机、端口、发件人和至少一个收件人。');
      return;
    }
    if (form.username && !form.password && !settings?.password_configured && !form.clearPassword) {
      setError('首次配置 SMTP 用户名时必须输入密码。');
      return;
    }
    const input: SMTPSettingsInput = {
      revision: settings?.revision ?? 0,
      enabled: form.enabled,
      host: form.host.trim(),
      port,
      tls_mode: form.tlsMode,
      username: form.username,
      from_address: form.fromAddress.trim(),
      recipients,
    };
    if (form.clearPassword || (!form.username && settings?.password_configured))
      input.password = null;
    else if (form.password) input.password = form.password;
    setSaving(true);
    setError('');
    setNotice('');
    try {
      const saved = await updateSMTPSettings(input);
      dirty.current = false;
      setSettings(saved);
      setForm(formFromSettings(saved));
      setNotice('SMTP 设置已保存。');
    } catch (cause) {
      setError(adminErrorMessage(cause));
    } finally {
      setSaving(false);
    }
  };

  const enqueueTest = async () => {
    setTesting(true);
    setError('');
    setNotice('');
    try {
      await testSMTPSettings();
      setDeliveries(await listNotificationDeliveries());
      setNotice('测试邮件已进入持久化投递队列。');
    } catch (cause) {
      setError(adminErrorMessage(cause));
    } finally {
      setTesting(false);
    }
  };

  const acknowledge = async (incident: Incident) => {
    setAcknowledging(incident.id);
    setError('');
    try {
      const updated = await acknowledgeIncident(incident.id, incident.revision);
      setIncidents(
        (current) => current?.map((item) => (item.id === updated.id ? updated : item)) ?? null,
      );
    } catch (cause) {
      setError(adminErrorMessage(cause));
    } finally {
      setAcknowledging('');
    }
  };

  return (
    <div className="page management-page">
      <section className="management-heading">
        <div>
          <h2>告警中心</h2>
        </div>
        <button
          className="button button--secondary"
          type="button"
          onClick={refreshPage}
          disabled={loading}
        >
          <RefreshCw size={16} />
          刷新
        </button>
      </section>
      <HealthRuleEditor />
      {error && (
        <div className="form-alert" role="alert">
          {error}
        </div>
      )}
      {notice && (
        <div className="form-notice" role="status">
          <Check size={16} />
          {notice}
        </div>
      )}
      <section className="alert-layout">
        <div className="panel management-section">
          <div className="panel__heading">
            <div>
              <h2>后端健康事件</h2>
            </div>
            <span className="stage-badge">
              {incidents?.filter((item) => item.status !== 'resolved').length ?? '—'} 活动
            </span>
          </div>
          <div className="incident-list">
            {incidents?.map((incident) => (
              <article
                className={`incident-card incident-card--${incident.status}`}
                key={incident.id}
              >
                <span className="incident-card__icon">
                  <Bell size={17} />
                </span>
                <div>
                  <div>
                    <strong>{incident.resource_name}</strong>
                    <span>{incidentLabels[incident.status]}</span>
                  </div>
                  <p>
                    {incident.reason_code} · {incident.id}
                  </p>
                  <small>
                    打开 {formatDate(incident.opened_at)} · 最近观测{' '}
                    {formatDate(incident.last_observed_at)}
                  </small>
                </div>
                {incident.status === 'open' && (
                  <button
                    className="button button--secondary"
                    type="button"
                    disabled={acknowledging === incident.id}
                    onClick={() => void acknowledge(incident)}
                  >
                    确认
                  </button>
                )}
              </article>
            ))}
            {incidents?.length === 0 && <p className="management-empty">暂无后端故障。</p>}
          </div>
        </div>
        <div className="panel management-section">
          <div className="panel__heading">
            <div>
              <h2>SMTP 设置</h2>
            </div>
            {settings?.configured && (
              <span className={`stage-badge ${settings.enabled ? 'stage-badge--accent' : ''}`}>
                v{settings.revision} · {settings.enabled ? '已启用' : '已停用'}
              </span>
            )}
          </div>
          {settings && (
            <form
              onChangeCapture={() => {
                dirty.current = true;
              }}
              className="management-form"
              onSubmit={(event) => void save(event)}
            >
              <label className="management-check">
                <input
                  type="checkbox"
                  checked={form.enabled}
                  onChange={(event) =>
                    setForm((current) => ({ ...current, enabled: event.target.checked }))
                  }
                />
                启用故障与恢复邮件
              </label>
              <div className="form-row">
                <label className="form-field">
                  <span>SMTP 主机</span>
                  <input
                    value={form.host}
                    onChange={(event) =>
                      setForm((current) => ({ ...current, host: event.target.value }))
                    }
                    placeholder="smtp.example.com"
                  />
                </label>
                <label className="form-field">
                  <span>端口</span>
                  <input
                    inputMode="numeric"
                    value={form.port}
                    onChange={(event) =>
                      setForm((current) => ({ ...current, port: event.target.value }))
                    }
                  />
                </label>
              </div>
              <div className="form-row">
                <label className="form-field">
                  <span>TLS 模式</span>
                  <select
                    value={form.tlsMode}
                    onChange={(event) =>
                      setForm((current) => ({
                        ...current,
                        tlsMode: event.target.value as SMTPForm['tlsMode'],
                      }))
                    }
                  >
                    <option value="starttls">强制 STARTTLS</option>
                    <option value="tls">隐式 TLS</option>
                  </select>
                </label>
                <label className="form-field">
                  <span>SMTP 用户名（内部 relay 可留空）</span>
                  <input
                    value={form.username}
                    onChange={(event) =>
                      setForm((current) => ({ ...current, username: event.target.value }))
                    }
                  />
                </label>
              </div>
              <label className="form-field">
                <span>SMTP 密码</span>
                <input
                  type="password"
                  autoComplete="new-password"
                  value={form.password}
                  disabled={form.clearPassword}
                  placeholder={
                    settings?.password_configured ? '原服务及账号不变时可留空' : '未配置'
                  }
                  onChange={(event) =>
                    setForm((current) => ({ ...current, password: event.target.value }))
                  }
                />
              </label>
              {settings?.password_configured && (
                <label className="management-check">
                  <input
                    type="checkbox"
                    checked={form.clearPassword}
                    onChange={(event) =>
                      setForm((current) => ({
                        ...current,
                        clearPassword: event.target.checked,
                        password: '',
                        username: event.target.checked ? '' : current.username,
                      }))
                    }
                  />
                  清除已保存密码（同时清空用户名）
                </label>
              )}
              <label className="form-field">
                <span>发件地址</span>
                <input
                  type="email"
                  value={form.fromAddress}
                  onChange={(event) =>
                    setForm((current) => ({ ...current, fromAddress: event.target.value }))
                  }
                />
              </label>
              <label className="form-field">
                <span>收件人（每行一个，最多 20 个）</span>
                <textarea
                  rows={4}
                  value={form.recipients}
                  onChange={(event) =>
                    setForm((current) => ({ ...current, recipients: event.target.value }))
                  }
                />
              </label>
              <div className="management-actions">
                <button className="button button--primary" type="submit" disabled={saving}>
                  <Save size={16} />
                  {saving ? '保存中…' : '保存新版本'}
                </button>
                <button
                  className="button button--secondary"
                  type="button"
                  onClick={() => void enqueueTest()}
                  disabled={testing || !settings?.configured}
                >
                  <Send size={16} />
                  {testing ? '入队中…' : '发送测试'}
                </button>
              </div>
            </form>
          )}
        </div>
      </section>
      <section className="panel management-section">
        <div className="panel__heading">
          <div>
            <h2>邮件投递记录</h2>
          </div>
          <Mail size={18} />
        </div>
        <div className="management-table-wrap">
          <table className="management-table">
            <thead>
              <tr>
                <th>事件</th>
                <th>状态</th>
                <th>尝试</th>
                <th>时间 / 错误</th>
              </tr>
            </thead>
            <tbody>
              {deliveries?.map((delivery) => (
                <tr key={delivery.id}>
                  <td>
                    <strong>{delivery.event_type}</strong>
                    <small>{delivery.incident_id ?? 'SMTP 配置测试'}</small>
                  </td>
                  <td>
                    <span className={`delivery-status delivery-status--${delivery.status}`}>
                      {deliveryLabels[delivery.status]}
                    </span>
                  </td>
                  <td>{delivery.attempt_count} / 8</td>
                  <td>
                    {delivery.sent_at
                      ? formatDate(delivery.sent_at)
                      : `下次 ${formatDate(delivery.next_attempt_at)}`}
                    <small>{delivery.last_error_code ?? '—'}</small>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
          {deliveries?.length === 0 && <p className="management-empty">尚无邮件投递记录。</p>}
        </div>
      </section>
    </div>
  );
}
