import { cleanup, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import AlertsPage from './AlertsPage';
import type { Incident } from './adminApi';

const now = 1_725_000_000_000;
function response(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}
function urlOf(input: RequestInfo | URL): string {
  return typeof input === 'string' ? input : input instanceof URL ? input.href : input.url;
}

describe('alert and SMTP management page', () => {
  beforeEach(() => {
    document.cookie = 'tm_admin_csrf=test-csrf; Path=/';
    window.localStorage.clear();
    window.sessionStorage.clear();
  });
  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it('keeps incident results when SMTP settings are unavailable', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) =>
        urlOf(input).endsWith('/smtp') ? response({}, 503) : response({ items: [] }),
      ),
    );
    render(<AlertsPage />);
    expect(await screen.findByRole('alert')).toHaveProperty('textContent', 'SMTP 设置加载失败。');
    expect(screen.getByText('暂无后端故障。')).toBeTruthy();
    expect(screen.queryByLabelText('SMTP 主机')).toBeNull();
  });

  it('acknowledges incidents and configures encrypted SMTP without retaining the password', async () => {
    let incidents: Incident[] = [
      {
        id: 'incident-1',
        kind: 'backend_health',
        severity: 'critical',
        resource_type: 'backend',
        resource_id: 'backend-1',
        resource_name: 'Local vLLM',
        status: 'open',
        reason_code: 'timeout',
        revision: 1,
        opened_at: now,
        last_observed_at: now,
        acknowledged_at: null,
        acknowledged_by_admin_id: null,
        resolved_at: null,
      },
    ];
    let settings = {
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
    };
    let deliveries: unknown[] = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = urlOf(input);
      if (url === '/api/admin/v1/incidents') return response({ items: incidents });
      if (url === '/api/admin/v1/notification-settings/smtp' && init?.method === 'GET')
        return response(settings);
      if (url === '/api/admin/v1/notification-deliveries') return response({ items: deliveries });
      if (url === '/api/admin/v1/incidents/incident-1/acknowledge') {
        incidents = [
          {
            ...incidents[0],
            status: 'acknowledged',
            revision: 2,
            acknowledged_at: now,
            acknowledged_by_admin_id: 'owner-1',
          },
        ];
        return response(incidents[0]);
      }
      if (url === '/api/admin/v1/notification-settings/smtp' && init?.method === 'PUT') {
        const body = JSON.parse(String(init.body));
        expect(body.password).toBe('smtp-secret-value');
        expect(body.tls_mode).toBe('starttls');
        settings = {
          ...settings,
          ...body,
          configured: true,
          revision: 1,
          password_configured: true,
          recipients: body.recipients,
          created_at: now,
          updated_at: now,
        };
        delete (settings as Record<string, unknown>).password;
        return response(settings);
      }
      if (url === '/api/admin/v1/notification-settings/smtp/test') {
        deliveries = [
          {
            id: 'notification-1',
            incident_id: null,
            event_type: 'test',
            status: 'pending',
            attempt_count: 0,
            next_attempt_at: now,
            last_error_code: null,
            created_at: now,
            sent_at: null,
          },
        ];
        return response(deliveries[0], 202);
      }
      throw new Error(`unexpected request ${url} ${init?.method}`);
    });
    vi.stubGlobal('fetch', fetchMock);
    const user = userEvent.setup();
    render(<AlertsPage />);
    expect(await screen.findByText('Local vLLM')).toBeTruthy();
    await user.click(screen.getByRole('button', { name: '确认' }));
    expect(await screen.findByText('已确认')).toBeTruthy();
    await user.click(screen.getByLabelText('启用故障与恢复邮件'));
    await user.type(screen.getByLabelText('SMTP 主机'), 'smtp.example.test');
    await user.type(
      screen.getByLabelText('SMTP 用户名（内部 relay 可留空）'),
      'mailer@example.test',
    );
    await user.type(screen.getByLabelText('SMTP 密码'), 'smtp-secret-value');
    await user.type(screen.getByLabelText('发件地址'), 'mailer@example.test');
    await user.type(screen.getByLabelText('收件人（每行一个，最多 20 个）'), 'owner@example.test');
    await user.click(screen.getByRole('button', { name: '保存新版本' }));
    expect(await screen.findByText('SMTP 设置已保存。')).toBeTruthy();
    expect((screen.getByLabelText('SMTP 密码') as HTMLInputElement).value).toBe('');
    expect(document.body.textContent).not.toContain('smtp-secret-value');
    await user.click(screen.getByRole('button', { name: '发送测试' }));
    expect(await screen.findByText('等待投递')).toBeTruthy();
    await waitFor(() => expect(deliveries).toHaveLength(1));
    expect(window.localStorage.length).toBe(0);
    expect(window.sessionStorage.length).toBe(0);
  });
});
