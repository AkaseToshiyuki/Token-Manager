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

export type BackendProvider = 'auto' | 'llama_cpp' | 'vllm' | 'generic_openai';
export type BackendCredentialType = 'none' | 'bearer';
export type BackendHealthState = 'unknown' | 'healthy' | 'degraded' | 'unhealthy' | 'disabled';

export interface BackendCredentialInput {
  type: BackendCredentialType;
  secret?: string;
}

export interface BackendInput {
  name: string;
  base_url: string;
  provider: BackendProvider;
  enabled: boolean;
  credential: BackendCredentialInput;
}

export interface BackendPatch {
  revision: number;
  name?: string;
  base_url?: string;
  provider?: BackendProvider;
  enabled?: boolean;
  credential?: BackendCredentialInput;
}

export interface BackendResource {
  id: string;
  name: string;
  base_url: string;
  configured_provider: BackendProvider;
  effective_provider: BackendProvider | '';
  provider_confidence: 'high' | 'medium' | 'low' | '';
  credential: { type: BackendCredentialType; configured: boolean };
  enabled: boolean;
  revision: number;
  health: {
    state: BackendHealthState;
    circuit: 'closed' | 'open' | 'half_open';
    consecutive_failures: number;
    consecutive_successes: number;
    last_probe_at: number | null;
    last_success_at: number | null;
    last_latency_ms: number | null;
    last_reason_code: string;
    circuit_open_until: number | null;
  };
  model_summary: { available: number; unavailable: number };
  created_at: number;
  updated_at: number;
}

export interface BackendTestResult {
  effective_provider: BackendProvider;
  provider_confidence: 'high' | 'medium' | 'low';
  health_state: BackendHealthState;
  reason_code: string;
  latency_ms: number;
  model_count: number;
  evidence: Array<{
    provider: BackendProvider;
    source: string;
    code: string;
    confidence: 'high' | 'medium' | 'low';
    summary: string;
  }>;
}

export interface PhysicalModelResource {
  id: string;
  upstream_model_id: string;
  owned_by: string;
  availability: 'available' | 'unavailable';
  first_seen_at: number;
  last_seen_at: number;
  unavailable_since: number | null;
}

export interface LogicalModelTarget {
  physical_model_id: string;
  backend_id: string;
  backend_name: string;
  upstream_model_id: string;
  availability: 'available' | 'unavailable';
  enabled: boolean;
  weight: number;
  max_concurrency: number;
  created_at: number;
  updated_at: number;
}

export interface LogicalModelResource {
  id: string;
  name: string;
  description: string;
  enabled: boolean;
  revision: number;
  targets: LogicalModelTarget[];
  created_at: number;
  updated_at: number;
}

export interface LogicalModelTargetInput {
  physical_model_id: string;
  enabled: boolean;
  weight: number;
  max_concurrency: number;
}

export interface LogicalModelInput {
  name: string;
  description: string;
  enabled: boolean;
  targets: LogicalModelTargetInput[];
}

export interface LogicalModelPatch extends Partial<LogicalModelInput> {
  revision: number;
}

export type APIKeyScope = 'openai' | 'claude';

export interface APIKeyLimits {
  max_concurrency: number | null;
  requests_per_minute: number | null;
  tokens_per_minute: number | null;
  daily_token_limit: number | null;
  monthly_token_limit: number | null;
}

export interface APIKeyResource {
  id: string;
  name: string;
  prefix: string;
  priority: number;
  status: 'active';
  scopes: APIKeyScope[];
  model_grants: string[];
  expires_at: number | null;
  limits: APIKeyLimits;
  revision: number;
  created_at: number;
  updated_at: number;
}

export interface APIKeyInput {
  name: string;
  priority: number;
  scopes: APIKeyScope[];
  model_grants: string[];
  expires_at: number | null;
  limits: APIKeyLimits;
}

export interface APIKeyPatch extends Partial<APIKeyInput> {
  revision: number;
}

export interface IssuedAPIKey {
  resource: APIKeyResource;
  api_key: string;
}

export type UsageBucket = 'minute' | 'hour' | 'day';

export interface UsageMetrics {
  requests: number;
  succeeded: number;
  failed: number;
  canceled: number;
  metered_requests: number;
  input_tokens: number;
  output_tokens: number;
  total_tokens: number;
  exact_tokens: number;
  estimated_tokens: number;
  average_queue_us: number | null;
  average_ttft_us: number | null;
  average_output_tps_milli: number | null;
}

export interface UsageTimeBucket extends UsageMetrics {
  start_at: number;
}

export interface UsageDimension extends UsageMetrics {
  id: string;
  name: string;
}

export interface UsageReport {
  generated_at: number;
  from: number;
  to: number;
  bucket: UsageBucket;
  bucket_ms: number;
  filters: {
    api_key_id?: string;
    logical_model_id?: string;
    backend_id?: string;
  };
  summary: UsageMetrics;
  series: UsageTimeBucket[];
  by_api_key: UsageDimension[];
  by_logical_model: UsageDimension[];
  by_backend: UsageDimension[];
}

export interface UsageQueryInput {
  from: number;
  to: number;
  bucket: UsageBucket;
  api_key_id?: string;
  logical_model_id?: string;
  backend_id?: string;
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

function invalidBackendResponse(): never {
  throw new AdminApiError(
    'invalid_response',
    '管理服务返回了无效的后端数据，请检查服务版本。',
    200,
  );
}

function parseBackend(body: unknown): BackendResource {
  if (
    !isRecord(body) ||
    !isRecord(body.credential) ||
    !isRecord(body.health) ||
    !isRecord(body.model_summary)
  ) {
    return invalidBackendResponse();
  }
  const providers = new Set(['auto', 'llama_cpp', 'vllm', 'generic_openai', '']);
  const healthStates = new Set(['unknown', 'healthy', 'degraded', 'unhealthy', 'disabled']);
  const circuits = new Set(['closed', 'open', 'half_open']);
  const nullableNumber = (value: unknown) => value === null || typeof value === 'number';
  if (
    typeof body.id !== 'string' ||
    typeof body.name !== 'string' ||
    typeof body.base_url !== 'string' ||
    typeof body.configured_provider !== 'string' ||
    !providers.has(body.configured_provider) ||
    typeof body.effective_provider !== 'string' ||
    !providers.has(body.effective_provider) ||
    typeof body.provider_confidence !== 'string' ||
    !new Set(['high', 'medium', 'low', '']).has(body.provider_confidence) ||
    (body.credential.type !== 'none' && body.credential.type !== 'bearer') ||
    typeof body.credential.configured !== 'boolean' ||
    typeof body.enabled !== 'boolean' ||
    typeof body.revision !== 'number' ||
    typeof body.health.state !== 'string' ||
    !healthStates.has(body.health.state) ||
    typeof body.health.circuit !== 'string' ||
    !circuits.has(body.health.circuit) ||
    typeof body.health.consecutive_failures !== 'number' ||
    typeof body.health.consecutive_successes !== 'number' ||
    !nullableNumber(body.health.last_probe_at) ||
    !nullableNumber(body.health.last_success_at) ||
    !nullableNumber(body.health.last_latency_ms) ||
    typeof body.health.last_reason_code !== 'string' ||
    !nullableNumber(body.health.circuit_open_until) ||
    typeof body.model_summary.available !== 'number' ||
    typeof body.model_summary.unavailable !== 'number' ||
    typeof body.created_at !== 'number' ||
    typeof body.updated_at !== 'number'
  ) {
    return invalidBackendResponse();
  }
  return body as unknown as BackendResource;
}

function parseBackendTest(body: unknown): BackendTestResult {
  if (
    !isRecord(body) ||
    typeof body.effective_provider !== 'string' ||
    typeof body.provider_confidence !== 'string' ||
    typeof body.health_state !== 'string' ||
    typeof body.reason_code !== 'string' ||
    typeof body.latency_ms !== 'number' ||
    typeof body.model_count !== 'number' ||
    !Array.isArray(body.evidence)
  ) {
    return invalidBackendResponse();
  }
  return body as unknown as BackendTestResult;
}

function parsePhysicalModel(body: unknown): PhysicalModelResource {
  if (
    !isRecord(body) ||
    typeof body.id !== 'string' ||
    typeof body.upstream_model_id !== 'string' ||
    typeof body.owned_by !== 'string' ||
    (body.availability !== 'available' && body.availability !== 'unavailable') ||
    !Number.isSafeInteger(body.first_seen_at) ||
    !Number.isSafeInteger(body.last_seen_at) ||
    !(body.unavailable_since === null || Number.isSafeInteger(body.unavailable_since))
  ) {
    return invalidBackendResponse();
  }
  return body as unknown as PhysicalModelResource;
}

function invalidLogicalModelResponse(): never {
  throw new AdminApiError(
    'invalid_response',
    '管理服务返回了无效的逻辑模型数据，请检查服务版本。',
    200,
  );
}

function parseLogicalModelTarget(body: unknown): LogicalModelTarget {
  if (
    !isRecord(body) ||
    typeof body.physical_model_id !== 'string' ||
    typeof body.backend_id !== 'string' ||
    typeof body.backend_name !== 'string' ||
    typeof body.upstream_model_id !== 'string' ||
    (body.availability !== 'available' && body.availability !== 'unavailable') ||
    typeof body.enabled !== 'boolean' ||
    !Number.isSafeInteger(body.weight) ||
    !Number.isSafeInteger(body.max_concurrency) ||
    !Number.isSafeInteger(body.created_at) ||
    !Number.isSafeInteger(body.updated_at)
  ) {
    return invalidLogicalModelResponse();
  }
  return body as unknown as LogicalModelTarget;
}

function parseLogicalModel(body: unknown): LogicalModelResource {
  if (
    !isRecord(body) ||
    typeof body.id !== 'string' ||
    typeof body.name !== 'string' ||
    typeof body.description !== 'string' ||
    typeof body.enabled !== 'boolean' ||
    !Number.isSafeInteger(body.revision) ||
    !Array.isArray(body.targets) ||
    !Number.isSafeInteger(body.created_at) ||
    !Number.isSafeInteger(body.updated_at)
  ) {
    return invalidLogicalModelResponse();
  }
  return {
    ...(body as unknown as Omit<LogicalModelResource, 'targets'>),
    targets: body.targets.map(parseLogicalModelTarget),
  };
}

function invalidAPIKeyResponse(): never {
  throw new AdminApiError(
    'invalid_response',
    '管理服务返回了无效的 API Key 数据，请检查服务版本。',
    200,
  );
}

function parseAPIKey(body: unknown): APIKeyResource {
  if (!isRecord(body) || !isRecord(body.limits)) return invalidAPIKeyResponse();
  const nullableSafeInteger = (value: unknown) =>
    value === null || (typeof value === 'number' && Number.isSafeInteger(value));
  const scopes = body.scopes;
  const grants = body.model_grants;
  if (
    typeof body.id !== 'string' ||
    typeof body.name !== 'string' ||
    typeof body.prefix !== 'string' ||
    !Number.isSafeInteger(body.priority) ||
    (body.priority as number) < 0 ||
    (body.priority as number) > 10 ||
    body.status !== 'active' ||
    !Array.isArray(scopes) ||
    scopes.length < 1 ||
    scopes.some((scope) => scope !== 'openai' && scope !== 'claude') ||
    !Array.isArray(grants) ||
    grants.some((grant) => typeof grant !== 'string') ||
    !nullableSafeInteger(body.expires_at) ||
    !nullableSafeInteger(body.limits.max_concurrency) ||
    !nullableSafeInteger(body.limits.requests_per_minute) ||
    !nullableSafeInteger(body.limits.tokens_per_minute) ||
    !nullableSafeInteger(body.limits.daily_token_limit) ||
    !nullableSafeInteger(body.limits.monthly_token_limit) ||
    !Number.isSafeInteger(body.revision) ||
    !Number.isSafeInteger(body.created_at) ||
    !Number.isSafeInteger(body.updated_at)
  ) {
    return invalidAPIKeyResponse();
  }
  return body as unknown as APIKeyResource;
}

function parseIssuedAPIKey(body: unknown): IssuedAPIKey {
  if (
    !isRecord(body) ||
    typeof body.api_key !== 'string' ||
    !/^tm_live_[A-Za-z0-9_-]{16}\.[A-Za-z0-9_-]{43}$/.test(body.api_key)
  ) {
    return invalidAPIKeyResponse();
  }
  return { resource: parseAPIKey(body.resource), api_key: body.api_key };
}

function invalidUsageResponse(): never {
  throw new AdminApiError(
    'invalid_response',
    '管理服务返回了无效的用量统计，请检查服务版本。',
    200,
  );
}

function parseUsageMetrics(body: unknown): UsageMetrics {
  if (!isRecord(body)) return invalidUsageResponse();
  const integers = [
    body.requests,
    body.succeeded,
    body.failed,
    body.canceled,
    body.metered_requests,
    body.input_tokens,
    body.output_tokens,
    body.total_tokens,
    body.exact_tokens,
    body.estimated_tokens,
  ];
  const nullableInteger = (value: unknown) =>
    value === null || (Number.isSafeInteger(value) && (value as number) >= 0);
  if (
    integers.some((value) => !Number.isSafeInteger(value) || (value as number) < 0) ||
    (body.succeeded as number) + (body.failed as number) + (body.canceled as number) >
      (body.requests as number) ||
    (body.metered_requests as number) > (body.requests as number) ||
    (body.input_tokens as number) + (body.output_tokens as number) !==
      (body.total_tokens as number) ||
    (body.exact_tokens as number) + (body.estimated_tokens as number) !==
      (body.total_tokens as number) ||
    !nullableInteger(body.average_queue_us) ||
    !nullableInteger(body.average_ttft_us) ||
    !nullableInteger(body.average_output_tps_milli)
  ) {
    return invalidUsageResponse();
  }
  return body as unknown as UsageMetrics;
}

function parseUsageDimension(body: unknown): UsageDimension {
  if (!isRecord(body) || typeof body.id !== 'string' || typeof body.name !== 'string') {
    return invalidUsageResponse();
  }
  return { id: body.id, name: body.name, ...parseUsageMetrics(body) };
}

function parseUsageTimeBucket(body: unknown): UsageTimeBucket {
  if (!isRecord(body) || !Number.isSafeInteger(body.start_at)) return invalidUsageResponse();
  return { start_at: body.start_at as number, ...parseUsageMetrics(body) };
}

function parseUsageReport(body: unknown): UsageReport {
  if (
    !isRecord(body) ||
    !isRecord(body.filters) ||
    !Number.isSafeInteger(body.generated_at) ||
    !Number.isSafeInteger(body.from) ||
    !Number.isSafeInteger(body.to) ||
    (body.bucket !== 'minute' && body.bucket !== 'hour' && body.bucket !== 'day') ||
    !Number.isSafeInteger(body.bucket_ms) ||
    (body.bucket_ms as number) <= 0 ||
    !Array.isArray(body.series) ||
    !Array.isArray(body.by_api_key) ||
    !Array.isArray(body.by_logical_model) ||
    !Array.isArray(body.by_backend)
  ) {
    return invalidUsageResponse();
  }
  for (const value of [
    body.filters.api_key_id,
    body.filters.logical_model_id,
    body.filters.backend_id,
  ]) {
    if (value !== undefined && typeof value !== 'string') return invalidUsageResponse();
  }
  return {
    generated_at: body.generated_at as number,
    from: body.from as number,
    to: body.to as number,
    bucket: body.bucket,
    bucket_ms: body.bucket_ms as number,
    filters: body.filters,
    summary: parseUsageMetrics(body.summary),
    series: body.series.map(parseUsageTimeBucket),
    by_api_key: body.by_api_key.map(parseUsageDimension),
    by_logical_model: body.by_logical_model.map(parseUsageDimension),
    by_backend: body.by_backend.map(parseUsageDimension),
  };
}

function mutationHeaders(): HeadersInit {
  const csrfToken = readCookie('tm_admin_csrf');
  if (!csrfToken) {
    throw new AdminApiError('missing_csrf', '管理会话安全令牌缺失，请刷新页面后重试。', 0);
  }
  return { 'Content-Type': 'application/json', 'X-CSRF-Token': csrfToken };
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

export async function listBackends(fetcher?: Fetcher): Promise<BackendResource[]> {
  const body = await request(
    '/api/admin/v1/backends',
    { method: 'GET', cache: 'no-store' },
    fetcher,
  );
  if (!isRecord(body) || !Array.isArray(body.items)) return invalidBackendResponse();
  return body.items.map(parseBackend);
}

export async function testBackend(
  input: Omit<BackendInput, 'enabled'>,
  fetcher?: Fetcher,
): Promise<BackendTestResult> {
  const body = await request(
    '/api/admin/v1/backends/test',
    { method: 'POST', headers: mutationHeaders(), body: JSON.stringify(input) },
    fetcher,
  );
  return parseBackendTest(body);
}

export async function createBackend(
  input: BackendInput,
  fetcher?: Fetcher,
): Promise<BackendResource> {
  const body = await request(
    '/api/admin/v1/backends',
    { method: 'POST', headers: mutationHeaders(), body: JSON.stringify(input) },
    fetcher,
  );
  return parseBackend(body);
}

export async function patchBackend(
  id: string,
  input: BackendPatch,
  fetcher?: Fetcher,
): Promise<BackendResource> {
  const body = await request(
    `/api/admin/v1/backends/${encodeURIComponent(id)}`,
    { method: 'PATCH', headers: mutationHeaders(), body: JSON.stringify(input) },
    fetcher,
  );
  return parseBackend(body);
}

export async function archiveBackend(
  id: string,
  revision: number,
  fetcher?: Fetcher,
): Promise<void> {
  await request(
    `/api/admin/v1/backends/${encodeURIComponent(id)}`,
    { method: 'DELETE', headers: mutationHeaders(), body: JSON.stringify({ revision }) },
    fetcher,
  );
}

export async function probeBackend(
  id: string,
  revision: number,
  fetcher?: Fetcher,
): Promise<BackendResource> {
  const body = await request(
    `/api/admin/v1/backends/${encodeURIComponent(id)}/probe`,
    { method: 'POST', headers: mutationHeaders(), body: JSON.stringify({ revision }) },
    fetcher,
  );
  return parseBackend(body);
}

export async function listBackendModels(
  backendID: string,
  fetcher?: Fetcher,
): Promise<PhysicalModelResource[]> {
  const result: PhysicalModelResource[] = [];
  let cursor: string | null = null;
  do {
    const query = new URLSearchParams({ limit: '200' });
    if (cursor) query.set('cursor', cursor);
    const body = await request(
      `/api/admin/v1/backends/${encodeURIComponent(backendID)}/models?${query.toString()}`,
      { method: 'GET', cache: 'no-store' },
      fetcher,
    );
    if (
      !isRecord(body) ||
      !Array.isArray(body.items) ||
      !(body.next_cursor === null || typeof body.next_cursor === 'string')
    ) {
      return invalidBackendResponse();
    }
    result.push(...body.items.map(parsePhysicalModel));
    cursor = body.next_cursor;
    if (result.length > 10_000) return invalidBackendResponse();
  } while (cursor);
  return result;
}

export async function listLogicalModels(fetcher?: Fetcher): Promise<LogicalModelResource[]> {
  const body = await request(
    '/api/admin/v1/logical-models',
    { method: 'GET', cache: 'no-store' },
    fetcher,
  );
  if (!isRecord(body) || !Array.isArray(body.items)) return invalidLogicalModelResponse();
  return body.items.map(parseLogicalModel);
}

export async function createLogicalModel(
  input: LogicalModelInput,
  fetcher?: Fetcher,
): Promise<LogicalModelResource> {
  const body = await request(
    '/api/admin/v1/logical-models',
    { method: 'POST', headers: mutationHeaders(), body: JSON.stringify(input) },
    fetcher,
  );
  return parseLogicalModel(body);
}

export async function patchLogicalModel(
  id: string,
  input: LogicalModelPatch,
  fetcher?: Fetcher,
): Promise<LogicalModelResource> {
  const body = await request(
    `/api/admin/v1/logical-models/${encodeURIComponent(id)}`,
    { method: 'PATCH', headers: mutationHeaders(), body: JSON.stringify(input) },
    fetcher,
  );
  return parseLogicalModel(body);
}

export async function archiveLogicalModel(
  id: string,
  revision: number,
  fetcher?: Fetcher,
): Promise<void> {
  await request(
    `/api/admin/v1/logical-models/${encodeURIComponent(id)}`,
    { method: 'DELETE', headers: mutationHeaders(), body: JSON.stringify({ revision }) },
    fetcher,
  );
}

export async function listAPIKeys(fetcher?: Fetcher): Promise<APIKeyResource[]> {
  const body = await request(
    '/api/admin/v1/api-keys',
    { method: 'GET', cache: 'no-store' },
    fetcher,
  );
  if (!isRecord(body) || !Array.isArray(body.items)) return invalidAPIKeyResponse();
  return body.items.map(parseAPIKey);
}

export async function createAPIKey(input: APIKeyInput, fetcher?: Fetcher): Promise<IssuedAPIKey> {
  const body = await request(
    '/api/admin/v1/api-keys',
    { method: 'POST', headers: mutationHeaders(), body: JSON.stringify(input) },
    fetcher,
  );
  return parseIssuedAPIKey(body);
}

export async function patchAPIKey(
  id: string,
  input: APIKeyPatch,
  fetcher?: Fetcher,
): Promise<APIKeyResource> {
  const body = await request(
    `/api/admin/v1/api-keys/${encodeURIComponent(id)}`,
    { method: 'PATCH', headers: mutationHeaders(), body: JSON.stringify(input) },
    fetcher,
  );
  return parseAPIKey(body);
}

export async function revokeAPIKey(id: string, revision: number, fetcher?: Fetcher): Promise<void> {
  await request(
    `/api/admin/v1/api-keys/${encodeURIComponent(id)}`,
    { method: 'DELETE', headers: mutationHeaders(), body: JSON.stringify({ revision }) },
    fetcher,
  );
}

export async function rotateAPIKey(
  id: string,
  revision: number,
  overlapSeconds: number,
  fetcher?: Fetcher,
): Promise<IssuedAPIKey> {
  const body = await request(
    `/api/admin/v1/api-keys/${encodeURIComponent(id)}/rotate`,
    {
      method: 'POST',
      headers: mutationHeaders(),
      body: JSON.stringify({ revision, overlap_seconds: overlapSeconds }),
    },
    fetcher,
  );
  return parseIssuedAPIKey(body);
}

export async function revealAPIKey(id: string, fetcher?: Fetcher): Promise<IssuedAPIKey> {
  const body = await request(
    `/api/admin/v1/api-keys/${encodeURIComponent(id)}/reveal`,
    { method: 'POST', headers: mutationHeaders(), body: '{}' },
    fetcher,
  );
  return parseIssuedAPIKey(body);
}

export async function getUsageReport(
  input: UsageQueryInput,
  fetcher?: Fetcher,
): Promise<UsageReport> {
  const query = new URLSearchParams({
    from: String(input.from),
    to: String(input.to),
    bucket: input.bucket,
  });
  if (input.api_key_id) query.set('api_key_id', input.api_key_id);
  if (input.logical_model_id) query.set('logical_model_id', input.logical_model_id);
  if (input.backend_id) query.set('backend_id', input.backend_id);
  const body = await request(
    `/api/admin/v1/usage?${query.toString()}`,
    { method: 'GET', cache: 'no-store' },
    fetcher,
  );
  return parseUsageReport(body);
}

export function adminErrorMessage(error: unknown): string {
  if (error instanceof AdminApiError) return error.message;
  return '发生未知错误，请重试。';
}
