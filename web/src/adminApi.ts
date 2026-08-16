export type SetupState = 'uninitialized' | 'active';

export interface SetupStatus {
  required: boolean;
  state: SetupState;
}

export interface AdminUser {
  id: string;
  username: string;
  display_name: string;
  role: string;
}

export interface AuthSession {
  authenticated: true;
  user: AdminUser;
}

export interface SetupAdminInput {
  setup_token: string;
  username: string;
  display_name: string;
  password: string;
}

export interface LoginInput {
  username: string;
  password: string;
}

interface ErrorEnvelope {
  error?: {
    code?: unknown;
    message?: unknown;
  };
}

export class AdminApiError extends Error {
  readonly code: string;
  readonly status: number;

  constructor(code: string, message: string, status: number) {
    super(message);
    this.name = 'AdminApiError';
    this.code = code;
    this.status = status;
  }
}

type Fetcher = typeof fetch;

async function parseBody(response: Response): Promise<unknown> {
  if (response.status === 204) return undefined;

  const contentType = response.headers.get('content-type') ?? '';
  if (!contentType.includes('application/json')) {
    const text = await response.text();
    return text ? { text } : undefined;
  }

  try {
    return await response.json();
  } catch {
    throw new AdminApiError(
      'invalid_response',
      '管理服务返回了无法解析的响应，请检查服务日志。',
      response.status,
    );
  }
}

function apiError(response: Response, body: unknown): AdminApiError {
  const envelope = body as ErrorEnvelope | undefined;
  const code =
    typeof envelope?.error?.code === 'string' ? envelope.error.code : `http_${response.status}`;
  const message =
    typeof envelope?.error?.message === 'string'
      ? envelope.error.message
      : `管理服务请求失败（HTTP ${response.status}）。`;
  return new AdminApiError(code, message, response.status);
}

async function request(
  path: string,
  init: RequestInit,
  fetcher: Fetcher = fetch,
): Promise<unknown> {
  let response: Response;
  try {
    response = await fetcher(path, {
      ...init,
      credentials: 'same-origin',
      headers: {
        Accept: 'application/json',
        ...init.headers,
      },
    });
  } catch (error) {
    if (error instanceof AdminApiError) throw error;
    throw new AdminApiError(
      'network_error',
      '无法连接 TokenManager 管理服务，请确认服务正在运行后重试。',
      0,
    );
  }

  const body = await parseBody(response);
  if (!response.ok) throw apiError(response, body);
  return body;
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null;
}

function parseSetupStatus(body: unknown): SetupStatus {
  if (
    !isRecord(body) ||
    typeof body.required !== 'boolean' ||
    (body.state !== 'uninitialized' && body.state !== 'active')
  ) {
    throw new AdminApiError(
      'invalid_response',
      '管理服务返回了无效的初始化状态，请检查服务版本。',
      200,
    );
  }
  return { required: body.required, state: body.state };
}

function parseSession(body: unknown): AuthSession {
  if (!isRecord(body) || body.authenticated !== true || !isRecord(body.user)) {
    throw new AdminApiError(
      'invalid_response',
      '管理服务返回了无效的会话信息，请检查服务版本。',
      200,
    );
  }

  const { id, username, display_name: displayName, role } = body.user;
  if (
    typeof id !== 'string' ||
    typeof username !== 'string' ||
    typeof displayName !== 'string' ||
    typeof role !== 'string'
  ) {
    throw new AdminApiError(
      'invalid_response',
      '管理服务返回了不完整的管理员信息，请检查服务版本。',
      200,
    );
  }

  return {
    authenticated: true,
    user: { id, username, display_name: displayName, role },
  };
}

export async function getSetupStatus(fetcher?: Fetcher): Promise<SetupStatus> {
  const body = await request(
    '/api/admin/v1/setup/status',
    { method: 'GET', cache: 'no-store' },
    fetcher,
  );
  return parseSetupStatus(body);
}

export async function setupAdmin(input: SetupAdminInput, fetcher?: Fetcher): Promise<AuthSession> {
  const body = await request(
    '/api/admin/v1/setup/admin',
    {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(input),
    },
    fetcher,
  );
  return parseSession(body);
}

export async function loginAdmin(input: LoginInput, fetcher?: Fetcher): Promise<AuthSession> {
  const body = await request(
    '/api/admin/v1/auth/login',
    {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(input),
    },
    fetcher,
  );
  return parseSession(body);
}

export async function getAdminSession(fetcher?: Fetcher): Promise<AuthSession> {
  const body = await request(
    '/api/admin/v1/auth/session',
    { method: 'GET', cache: 'no-store' },
    fetcher,
  );
  return parseSession(body);
}

export function readCookie(name: string, cookieSource?: string): string | null {
  const source = cookieSource ?? (typeof document === 'undefined' ? '' : document.cookie);
  for (const part of source.split(';')) {
    const [rawName, ...rawValue] = part.trim().split('=');
    if (rawName === name) return rawValue.join('=');
  }
  return null;
}

export async function logoutAdmin(fetcher?: Fetcher): Promise<void> {
  const csrfToken = readCookie('tm_admin_csrf');
  if (!csrfToken) {
    throw new AdminApiError('missing_csrf', '管理会话安全令牌缺失，请刷新页面后重试。', 0);
  }

  await request(
    '/api/admin/v1/auth/logout',
    {
      method: 'POST',
      headers: { 'X-CSRF-Token': csrfToken },
    },
    fetcher,
  );
}

export function adminErrorMessage(error: unknown): string {
  if (error instanceof AdminApiError) return error.message;
  return '发生未知错误，请重试。';
}
