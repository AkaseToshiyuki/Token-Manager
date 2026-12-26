import { cleanup, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import BillingPage from './BillingPage';
import { RefreshSeconds } from './pagePolling';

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

const key = {
  id: 'key-1',
  name: 'Agent Team',
  prefix: 'tm_live_AbCd12…',
  priority: 2,
  status: 'active',
  scopes: ['openai'],
  model_grants: ['logical-1'],
  expires_at: null,
  limits: {
    max_concurrency: null,
    requests_per_minute: null,
    tokens_per_minute: null,
    daily_token_limit: null,
    monthly_token_limit: null,
  },
  revision: 1,
  created_at: now,
  updated_at: now,
};

const model = {
  id: 'logical-1',
  name: 'chat/default',
  description: '',
  enabled: true,
  revision: 1,
  targets: [],
  created_at: now,
  updated_at: now,
};

describe('billing management page', () => {
  beforeEach(() => {
    vi.spyOn(Date, 'now').mockReturnValue(now);
    document.cookie = 'tm_admin_csrf=test-csrf; Path=/';
    window.localStorage.clear();
    window.sessionStorage.clear();
  });
  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it('keeps invoice subjects when pricing fails and disables incomplete pricing controls', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = urlOf(input);
        if (url.includes('/billing-insights?'))
          return response({
            from: now - 105 * 86400000,
            to: now,
            hours: [],
            requests_24h: 0,
            metered_24h: 0,
            succeeded_24h: 0,
          });
        if (url.endsWith('/pricing-plans')) return response({}, 503);
        if (url.endsWith('/api-keys')) return response({ items: [key] });
        if (url.endsWith('/billing-subjects'))
          return response({
            items: [{ id: key.id, name: key.name, prefix: key.prefix, status: 'active' }],
          });
        return response({ items: [] });
      }),
    );
    render(<BillingPage />);
    expect((await screen.findByRole('alert')).textContent).toContain('价格方案加载失败');
    expect(screen.getByRole('button', { name: '生成账单' })).toHaveProperty('disabled', false);
    expect(screen.getByLabelText('Agent Team 价格版本')).toHaveProperty('disabled', true);
    expect(screen.queryByText('尚未创建价格方案。')).toBeNull();
  });

  it('offers revoked keys with usage history, hides revoked keys without, and skips pricing mutation', async () => {
    const generated: unknown[] = [];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = urlOf(input);
        if (url.includes('/billing-insights?'))
          return response({
            from: now - 105 * 86400000,
            to: now,
            hours: [],
            requests_24h: 0,
            metered_24h: 0,
            succeeded_24h: 0,
          });
        if (url === '/api/admin/v1/billing-subjects')
          return response({
            items: [
              {
                id: key.id,
                name: key.name,
                prefix: key.prefix,
                status: 'revoked',
                last_usage_at: now,
              },
              { id: 'key-ghost', name: 'Ghost Key', prefix: 'tm_live_GhOsT…', status: 'revoked' },
            ],
          });

        if (url === '/api/admin/v1/invoice-preview' && init?.method === 'POST') {
          generated.push(JSON.parse(String(init.body)));
          return response({ error: { code: 'test_capture', message: 'Synthetic capture' } }, 400);
        }
        return response({ items: [] });
      }),
    );
    render(<BillingPage />);
    // 有用量历史的已撤销 Key 保留在选择器中，便于核对历史账单。
    const option = await screen.findByRole('option', { name: 'Agent Team（已撤销）' });
    expect(option).toBeTruthy();
    // 无用量历史的已撤销 Key 不再出现在选择器中（0.2.9）。
    expect(screen.queryByRole('option', { name: 'Ghost Key（已撤销）' })).toBeNull();
    expect(screen.queryByRole('combobox', { name: 'Agent Team 价格版本' })).toBeNull();
    await userEvent.setup().click(screen.getByRole('button', { name: '生成账单' }));
    await waitFor(() => expect(generated).toHaveLength(1));
    expect(generated[0]).toMatchObject({ api_key_id: key.id });
  });

  it('rejects blank default and one-sided model rates while preserving explicit zero', async () => {
    const posted: Record<string, unknown>[] = [];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = urlOf(input);
        if (url.includes('/billing-insights?'))
          return response({
            from: now - 105 * 86400000,
            to: now,
            hours: [],
            requests_24h: 0,
            metered_24h: 0,
            succeeded_24h: 0,
          });
        if (url === '/api/admin/v1/logical-models') return response({ items: [model] });
        if (url === '/api/admin/v1/pricing-plans' && init?.method === 'POST') {
          posted.push(JSON.parse(String(init.body)));
          return response(
            { error: { code: 'test_capture', message: 'Synthetic validation capture' } },
            400,
          );
        }
        return response({ items: [] });
      }),
    );
    render(<BillingPage />);
    const user = userEvent.setup();
    await screen.findByText('尚未创建价格方案。');
    await user.click(screen.getByRole('button', { name: '新建方案' }));
    await user.type(screen.getByLabelText('方案名称'), 'Synthetic plan');
    const defaultInput = screen.getByLabelText('默认输入费率（元 / 百万 Token）');
    await user.clear(defaultInput);
    await user.click(screen.getByRole('button', { name: '创建方案与版本 1' }));
    expect(screen.getByRole('alert').textContent).toContain('元/百万 Token');
    expect(posted).toHaveLength(0);
    await user.type(defaultInput, '0');
    await user.type(screen.getByLabelText('chat/default 输入覆盖费率'), '0.007');
    await user.click(screen.getByRole('button', { name: '创建方案与版本 1' }));
    expect(screen.getByRole('alert').textContent).toContain('覆盖费率必须填写为合法');
    expect(posted).toHaveLength(0);
    await user.type(screen.getByLabelText('chat/default 输出覆盖费率'), '0');
    await user.click(screen.getByRole('button', { name: '创建方案与版本 1' }));
    await waitFor(() => expect(posted).toHaveLength(1));
    expect(posted[0]).toMatchObject({
      default_input_rate: 0,
      model_rates: [
        { logical_model_id: model.id, input_rate: 7, output_rate: 0, cached_input_rate: null },
      ],
    });
  });

  it('rejects cached input rate above the input rate and submits empty as null', async () => {
    const posted: Record<string, unknown>[] = [];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = urlOf(input);
        if (url.includes('/billing-insights?'))
          return response({
            from: now - 105 * 86400000,
            to: now,
            hours: [],
            requests_24h: 0,
            metered_24h: 0,
            succeeded_24h: 0,
          });
        if (url === '/api/admin/v1/logical-models') return response({ items: [] });
        if (url === '/api/admin/v1/pricing-plans' && init?.method === 'POST') {
          posted.push(JSON.parse(String(init.body)));
          return response(
            { error: { code: 'test_capture', message: 'Synthetic validation capture' } },
            400,
          );
        }
        return response({ items: [] });
      }),
    );
    render(<BillingPage />);
    const user = userEvent.setup();
    await screen.findByText('尚未创建价格方案。');
    await user.click(screen.getByRole('button', { name: '新建方案' }));
    await user.type(screen.getByLabelText('方案名称'), 'Cached plan');
    await user.type(screen.getByLabelText('默认输入费率（元 / 百万 Token）'), '3');
    const cachedInput = screen.getByLabelText('默认缓存命中输入价（元 / 百万 Token）');
    await user.type(cachedInput, '3.001');
    await user.click(screen.getByRole('button', { name: '创建方案与版本 1' }));
    expect(screen.getByRole('alert').textContent).toContain('缓存命中输入价不得高于输入费率');
    expect(posted).toHaveLength(0);
    await user.clear(cachedInput);
    await user.type(screen.getByLabelText('默认输出费率（元 / 百万 Token）'), '15');
    await user.click(screen.getByRole('button', { name: '创建方案与版本 1' }));
    await waitFor(() => expect(posted).toHaveLength(1));
    expect(posted[0]).toMatchObject({
      default_input_rate: 3000,
      default_output_rate: 15000,
      default_cached_input_rate: null,
    });
  });

  it('creates an immutable pricing plan, binds a key, and generates a CSV invoice', async () => {
    let plans: unknown[] = [];
    let assignments: unknown[] = [];

    const requests: Array<{ url: string; init?: RequestInit }> = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = urlOf(input);
      if (url.includes('/billing-insights?'))
        return response({
          from: now - 105 * 86400000,
          to: now,
          hours: [],
          requests_24h: 0,
          metered_24h: 0,
          succeeded_24h: 0,
        });
      requests.push({ url, init });
      if (url === '/api/admin/v1/pricing-plans' && init?.method === 'GET')
        return response({ items: plans });
      if (url === '/api/admin/v1/pricing-assignments') return response({ items: assignments });
      if (url === '/api/admin/v1/api-keys') return response({ items: [key] });
      if (url === '/api/admin/v1/billing-subjects') return response({ items: [key] });
      if (url === '/api/admin/v1/logical-models') return response({ items: [model] });

      if (url === '/api/admin/v1/pricing-plans' && init?.method === 'POST') {
        const body = JSON.parse(String(init.body));
        expect(body).toMatchObject({
          name: 'Standard CNY',
          currency: 'CNY',
          default_input_rate: 100000,
          default_output_rate: 200000,
          default_cached_input_rate: null,
        });
        plans = [
          {
            id: 'plan-1',
            name: 'Standard CNY',
            currency: 'CNY',
            status: 'active',
            revision: 1,
            versions: [
              {
                id: 'version-1',
                plan_id: 'plan-1',
                version: 1,
                allow_estimated: false,
                default_input_rate: 100000,
                default_output_rate: 200000,
                default_cached_input_rate: null,
                model_rates: [],
                created_at: now,
              },
            ],
            created_at: now,
            updated_at: now,
            archived_at: null,
          },
        ];
        return response(plans[0], 201);
      }
      if (url === '/api/admin/v1/api-keys/key-1/pricing') {
        expect(JSON.parse(String(init?.body))).toEqual({
          expected_assignment_id: null,
          pricing_version_id: 'version-1',
        });
        assignments = [
          {
            id: 'assignment-1',
            api_key_id: 'key-1',
            api_key_name: 'Agent Team',
            api_key_prefix: 'tm_live_AbCd12…',
            pricing_version_id: 'version-1',
            plan_id: 'plan-1',
            plan_name: 'Standard CNY',
            plan_version: 1,
            currency: 'CNY',
            valid_from: now,
          },
        ];
        return response({ assignment: assignments[0] });
      }
      if (url === '/api/admin/v1/invoice-preview' && init?.method === 'POST') {
        const body = JSON.parse(String(init.body));
        expect(body.api_key_id).toBe('key-1');
        expect(body.currency).toBe('CNY');
        const preview = {
          id: '',
          api_key_id: 'key-1',
          api_key_name: 'Agent Team',
          api_key_prefix: 'tm_live_AbCd12…',
          currency: 'CNY',
          period_start: body.period_start,
          period_end: body.period_end,
          status: 'preview',
          request_count: 2,
          input_tokens: 10,
          output_tokens: 5,
          total_tokens: 15,
          input_amount: 1,
          output_amount: 2,
          total_amount: 3,
          created_by_admin_id: 'owner-1',
          created_at: now,
          finalized_at: now,
          lines: [],
        };
        return response({ preview, csv: 'csv' });
      }
      throw new Error(`unexpected request ${url} ${init?.method}`);
    });
    vi.stubGlobal('fetch', fetchMock);
    const user = userEvent.setup();
    render(<BillingPage />);
    expect(await screen.findByText('尚未创建价格方案。')).toBeTruthy();
    await user.click(screen.getByRole('button', { name: '新建方案' }));
    await user.type(screen.getByLabelText('方案名称'), 'Standard CNY');
    await user.clear(screen.getByLabelText('默认输入费率（元 / 百万 Token）'));
    await user.type(screen.getByLabelText('默认输入费率（元 / 百万 Token）'), '100');
    await user.clear(screen.getByLabelText('默认输出费率（元 / 百万 Token）'));
    await user.type(screen.getByLabelText('默认输出费率（元 / 百万 Token）'), '200');
    await user.click(screen.getByRole('button', { name: '创建方案与版本 1' }));
    expect(await screen.findByText('Standard CNY')).toBeTruthy();
    await user.selectOptions(screen.getByLabelText('Agent Team 价格版本'), 'version-1');
    await waitFor(() => expect(assignments).toHaveLength(1));
    await user.click(screen.getByRole('button', { name: '生成账单' }));
    expect(await screen.findByText('CNY 0.000003')).toBeTruthy();
    expect(screen.getByRole('button', { name: '导出 CSV' })).toBeTruthy();
    await user.click(screen.getByRole('button', { name: '生成账单' }));
    expect(await screen.findAllByRole('region', { name: '本次账单' })).toHaveLength(1);
    await user.click(screen.getByRole('button', { name: '关闭账单' }));
    expect(screen.queryByText('CNY 0.000003')).toBeNull();
    expect(fetchMock.mock.calls.some(([path]) => urlOf(path).endsWith('/invoices'))).toBe(false);
    expect(
      requests
        .filter(({ init }) => init?.method === 'POST')
        .every(
          ({ init }) => (init?.headers as Record<string, string>)['X-CSRF-Token'] === 'test-csrf',
        ),
    ).toBe(true);
    expect(window.localStorage.length).toBe(0);
    expect(window.sessionStorage.length).toBe(0);
  });

  it('partitions archived plans into a grayed section and keeps assignment options active-only', async () => {
    const plans = [
      {
        id: 'plan-1',
        name: 'Active Plan',
        currency: 'CNY',
        status: 'active',
        revision: 1,
        versions: [
          {
            id: 'version-1',
            plan_id: 'plan-1',
            version: 1,
            allow_estimated: false,
            default_input_rate: 1000,
            default_output_rate: 2000,
            default_cached_input_rate: null,
            model_rates: [],
            created_at: now,
          },
        ],
        created_at: now,
        updated_at: now,
        archived_at: null,
      },
      {
        id: 'plan-2',
        name: 'Old Plan',
        currency: 'CNY',
        status: 'archived',
        revision: 2,
        versions: [
          {
            id: 'version-2',
            plan_id: 'plan-2',
            version: 1,
            allow_estimated: false,
            default_input_rate: 3000,
            default_output_rate: 4000,
            default_cached_input_rate: null,
            model_rates: [],
            created_at: now,
          },
        ],
        created_at: now,
        updated_at: now,
        archived_at: now,
      },
    ];
    const assignments = [
      {
        id: 'assignment-1',
        api_key_id: 'key-1',
        api_key_name: 'Agent Team',
        api_key_prefix: 'tm_live_AbCd12…',
        pricing_version_id: 'version-2',
        plan_id: 'plan-2',
        plan_name: 'Old Plan',
        plan_version: 1,
        currency: 'CNY',
        valid_from: now,
      },
    ];
    const patchBodies: Record<string, unknown>[] = [];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = urlOf(input);
        if (url.includes('/billing-insights?'))
          return response({
            from: now - 105 * 86400000,
            to: now,
            hours: [],
            requests_24h: 0,
            metered_24h: 0,
            succeeded_24h: 0,
          });
        if (url === '/api/admin/v1/pricing-plans' && init?.method === 'GET')
          return response({ items: plans });
        if (url === '/api/admin/v1/pricing-assignments') return response({ items: assignments });
        if (url === '/api/admin/v1/api-keys') return response({ items: [key] });
        if (url === '/api/admin/v1/billing-subjects')
          return response({
            items: [{ id: key.id, name: key.name, prefix: key.prefix, status: 'active' }],
          });
        if (url === '/api/admin/v1/pricing-plans/plan-1' && init?.method === 'PATCH') {
          patchBodies.push(JSON.parse(String(init.body)));
          plans[0] = { ...plans[0], status: 'archived', archived_at: now, revision: 2 };
          return response(plans[0]);
        }
        throw new Error(`unexpected request ${url} ${init?.method}`);
      }),
    );
    const user = userEvent.setup();
    render(<BillingPage />);

    expect(await screen.findByText('Active Plan')).toBeTruthy();
    // 归档方案折叠到独立灰显区域，不与生效方案混排。
    expect(screen.getByText('已归档方案')).toBeTruthy();
    const archivedCard = screen.getByText('Old Plan').closest('article');
    expect(archivedCard?.className).toContain('management-card--archived');
    // 生效方案有「创建新版本」；归档方案改为「恢复」。
    expect(screen.getByRole('button', { name: '创建新版本' })).toBeTruthy();
    expect(archivedCard?.querySelector('button[aria-label="恢复 Old Plan"]')).toBeTruthy();
    expect(archivedCard?.textContent).not.toContain('创建新版本');
    // 指派下拉只列 active 方案的版本；当前指派指向归档版本时保留禁用占位。
    const select = screen.getByLabelText('Agent Team 价格版本') as HTMLSelectElement;
    const options = [...select.options].map((option) => option.textContent);
    expect(options.join('|')).toContain('Active Plan · v1');
    expect(options.join('|')).not.toContain('Old Plan · v1 · CNY');
    expect(select.selectedOptions[0]?.textContent).toContain('已归档（保持计费）');
    expect(select.selectedOptions[0]?.disabled).toBe(true);

    // 归档操作：PATCH 携带 revision CAS 与目标状态，成功后移入归档区。
    await user.click(screen.getByRole('button', { name: '归档 Active Plan' }));
    await waitFor(() => expect(patchBodies).toEqual([{ revision: 1, status: 'archived' }]));
  });

  it('confirms before deleting a plan and surfaces plan_in_use as archive guidance', async () => {
    const plan = {
      id: 'plan-1',
      name: 'Doomed Plan',
      currency: 'CNY',
      status: 'active',
      revision: 1,
      versions: [
        {
          id: 'version-1',
          plan_id: 'plan-1',
          version: 1,
          allow_estimated: false,
          default_input_rate: 1000,
          default_output_rate: 2000,
          default_cached_input_rate: null,
          model_rates: [],
          created_at: now,
        },
      ],
      created_at: now,
      updated_at: now,
      archived_at: null,
    };
    const confirm = vi.spyOn(window, 'confirm');
    const calls: Array<{ url: string; init?: RequestInit }> = [];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = urlOf(input);
        if (url.includes('/billing-insights?'))
          return response({
            from: now - 105 * 86400000,
            to: now,
            hours: [],
            requests_24h: 0,
            metered_24h: 0,
            succeeded_24h: 0,
          });
        calls.push({ url, init });
        if (url === '/api/admin/v1/pricing-plans' && init?.method === 'GET')
          return response({ items: [plan] });
        if (url === '/api/admin/v1/api-keys') return response({ items: [] });
        if (url === '/api/admin/v1/pricing-plans/plan-1' && init?.method === 'DELETE')
          return response(
            { error: { code: 'plan_in_use', message: '该方案存在历史版本与账单引用，请改用归档' } },
            409,
          );
        throw new Error(`unexpected request ${url} ${init?.method}`);
      }),
    );
    const user = userEvent.setup();
    render(<BillingPage />);
    expect(await screen.findByText('Doomed Plan')).toBeTruthy();

    // 取消确认：不发 DELETE。
    confirm.mockReturnValue(false);
    await user.click(screen.getByRole('button', { name: '删除 Doomed Plan' }));
    expect(confirm).toHaveBeenCalledWith(
      expect.stringContaining('确定删除价格方案「Doomed Plan」'),
    );
    expect(confirm).toHaveBeenCalledTimes(1);

    // 确认删除：服务端 409 plan_in_use，中文提示引导改用归档，方案保留。
    confirm.mockReturnValue(true);
    await user.click(screen.getByRole('button', { name: '删除 Doomed Plan' }));
    expect((await screen.findByRole('alert')).textContent).toContain(
      '该方案存在历史版本与账单引用，请改用归档',
    );
    // DELETE 属变更请求，必须携带 double-submit CSRF 头（审查发现：缺失会被 403 拒绝）。
    const deleteCalls = calls.filter(
      ({ url, init }) => init?.method === 'DELETE' && url.includes('pricing-plans/plan-1'),
    );
    expect(deleteCalls).toHaveLength(1);
    expect((deleteCalls[0].init?.headers as Record<string, string>)['X-CSRF-Token']).toBe(
      'test-csrf',
    );
    expect(screen.getByText('Doomed Plan')).toBeTruthy();
    confirm.mockRestore();
  });

  function migratedPricing() {
    const plans = [
      {
        id: 'plan-1',
        name: 'Standard CNY',
        currency: 'CNY',
        status: 'active',
        revision: 1,
        versions: [
          {
            id: 'version-1',
            plan_id: 'plan-1',
            version: 1,
            allow_estimated: false,
            default_input_rate: 1000,
            default_output_rate: 2000,
            default_cached_input_rate: null,
            model_rates: [],
            created_at: now,
          },
          {
            id: 'version-2',
            plan_id: 'plan-1',
            version: 2,
            allow_estimated: false,
            default_input_rate: 3000,
            default_output_rate: 4000,
            default_cached_input_rate: null,
            model_rates: [],
            created_at: now,
          },
        ],
        created_at: now,
        updated_at: now,
        archived_at: null,
      },
    ];
    // 0.2.10 起创建 v2 即自动迁移全部活跃指派，活跃指派只会指向 v2。
    const assignments = [
      {
        id: 'assignment-1',
        api_key_id: 'key-1',
        api_key_name: 'Agent Team',
        api_key_prefix: 'tm_live_AbCd12…',
        pricing_version_id: 'version-2',
        plan_id: 'plan-1',
        plan_name: 'Standard CNY',
        plan_version: 2,
        currency: 'CNY',
        valid_from: now,
      },
    ];
    return { plans, assignments };
  }

  it.each([false, true])(
    'reloads migrated assignment IDs before allowing edits (read fails: %s)',
    async (retry) => {
      const {
        plans: [latest],
        assignments: [migrated],
      } = migratedPricing();
      const original = { ...latest, versions: latest.versions.slice(0, 1) };
      const previous = {
        ...migrated,
        id: 'old-assignment',
        pricing_version_id: 'version-1',
        plan_version: 1,
      };
      let published = false;
      let finish: ((value: Response) => void) | undefined;
      let submitted: unknown;
      vi.stubGlobal('fetch', async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = urlOf(input);
        if (url.endsWith('/api-keys')) return response({ items: [key] });
        if (url.endsWith('/pricing-plans'))
          return response({ items: [published ? latest : original] });
        if (url.endsWith('/pricing-plans/plan-1/versions') && init?.method === 'POST') {
          published = true;
          return response(latest);
        }
        if (url.endsWith('/pricing-assignments')) {
          if (!published) return response({ items: [previous] });
          if (!finish)
            return new Promise<Response>((resolve) => {
              finish = resolve;
            });
          return response({ items: submitted ? [] : [migrated] });
        }
        if (url.endsWith('/api-keys/key-1/pricing') && init?.method === 'POST') {
          submitted = JSON.parse(String(init.body));
          return response({ assignment: null });
        }
        return response({ items: [] });
      });
      const user = userEvent.setup();
      render(
        <RefreshSeconds.Provider value={60}>
          <BillingPage />
        </RefreshSeconds.Provider>,
      );
      const select = (await screen.findByLabelText('Agent Team 价格版本')) as HTMLSelectElement;
      expect(select.value).toBe('version-1');
      await user.click(screen.getByRole('button', { name: '创建新版本' }));
      const editor = within(screen.getByRole('region', { name: '创建价格版本' }));
      expect(editor.getByText(/所有生效的 API Key 将自动改用新价格/)).toBeTruthy();
      const rate = editor.getByLabelText(/默认输入费率/);
      await user.clear(rate);
      await user.type(rate, '3');
      await user.click(editor.getByRole('button', { name: '创建新版本' }));
      await waitFor(() => expect(finish).toBeDefined());
      expect(select.disabled).toBe(true);
      expect(select.value).toBe('');
      expect(screen.queryByText(/旧版本（保持计费）/)).toBeNull();
      finish!(retry ? response({}, 503) : response({ items: [migrated] }));
      if (retry) {
        expect(await screen.findByRole('alert')).toHaveProperty(
          'textContent',
          expect.stringContaining('生效价格加载失败'),
        );
        expect(select.disabled).toBe(true);
        await user.click(screen.getByRole('button', { name: '刷新' }));
      }
      await waitFor(() => expect(select.value).toBe('version-2'));
      expect(select.disabled).toBe(false);
      expect(screen.queryByRole('alert')).toBeNull();
      await user.selectOptions(select, '');
      await waitFor(() =>
        expect(submitted).toEqual({
          expected_assignment_id: migrated.id,
          pricing_version_id: null,
        }),
      );
    },
  );

  it('offers only the latest version per active plan with no stale-version placeholders', async () => {
    const { plans, assignments } = migratedPricing();
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = urlOf(input);
        if (url.includes('/billing-insights?'))
          return response({
            from: now - 105 * 86400000,
            to: now,
            hours: [],
            requests_24h: 0,
            metered_24h: 0,
            succeeded_24h: 0,
          });
        if (url === '/api/admin/v1/pricing-plans' && init?.method === 'GET')
          return response({ items: plans });
        if (url === '/api/admin/v1/pricing-assignments') return response({ items: assignments });
        if (url === '/api/admin/v1/api-keys') return response({ items: [key] });
        if (url === '/api/admin/v1/billing-subjects') return response({ items: [key] });
        if (url === '/api/admin/v1/logical-models') return response({ items: [model] });
        if (url === '/api/admin/v1/invoices' && init?.method === 'GET')
          return response({ items: [] });
        throw new Error(`unexpected request ${url} ${init?.method}`);
      }),
    );
    render(<BillingPage />);

    const select = (await screen.findByLabelText('Agent Team 价格版本')) as HTMLSelectElement;
    // 下拉只含每方案最新版本，v1 不再可选。
    const options = [...select.options].map((option) => ({
      text: option.textContent,
      disabled: option.disabled,
    }));
    expect(options.map(({ text }) => text)).toEqual(['不计价', 'Standard CNY · v2 · CNY']);
    // 指派指向最新版本，无旧版占位、无过时提示。
    expect(String(select.value)).toBe('version-2');
    expect(screen.queryByText(/有新版本/)).toBeNull();
  });
});
