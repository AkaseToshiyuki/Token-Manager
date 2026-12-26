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

export type BackendProvider =
  | 'auto'
  | 'llama_cpp'
  | 'vllm'
  | 'sglang'
  | 'lmstudio'
  | 'ollama'
  | 'generic_openai';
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
  detected_concurrency?: number;
  id: string;
  upstream_model_id: string;
  owned_by: string;
  availability: 'available' | 'unavailable';
  first_seen_at: number;
  last_seen_at: number;
  unavailable_since: number | null;
  metadata: PhysicalModelMetadata;
}

export type CapabilityState = 'supported' | 'unsupported' | 'unknown';
export type CapabilityConfidence = 'high' | 'medium' | 'low';

export interface CapabilityEvidence {
  state: CapabilityState;
  source: 'models_endpoint' | 'provider_contract' | 'not_observed';
  confidence: CapabilityConfidence;
}

export interface PhysicalModelMetadata {
  capabilities: Partial<
    Record<
      'openai_models' | 'chat_completions' | 'streaming' | 'tool_calling' | 'vision' | 'video',
      CapabilityEvidence
    >
  >;
  reported_concurrency?: { value: number; source: string; confidence: 'high' };
  context_window_tokens?: {
    value: number;
    source: 'models_endpoint';
    confidence: CapabilityConfidence;
  };
}

export interface LogicalModelTarget {
  policy?: {
    max_images?: number;
    max_videos?: number;
    tags?: string[];
    capabilities?: Record<string, boolean>;
  };
  auto_concurrency?: boolean;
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

export interface RouteRule {
  key_group?: string;
  capabilities?: string[];
  required_capabilities?: string[];
  target_tags?: string[];
  key_id?: string;
  protocol?: string;
  endpoint?: string;
  min_tokens?: number;
  max_tokens?: number;
  target_ids: string[];
}

export interface LogicalModelResource {
  rules?: RouteRule[];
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
  policy?: {
    max_images?: number;
    max_videos?: number;
    tags?: string[];
    capabilities?: Record<string, boolean>;
  };
  auto_concurrency?: boolean;
  physical_model_id: string;
  enabled: boolean;
  weight: number;
  max_concurrency: number;
}

export interface LogicalModelInput {
  rules?: RouteRule[];
  name: string;
  description: string;
  enabled: boolean;
  targets: LogicalModelTargetInput[];
}

export interface LogicalModelPatch extends Partial<LogicalModelInput> {
  revision: number;
}

export type APIKeyScope = 'openai' | 'claude';

export type InferenceListeners = Record<APIKeyScope, { host: string; port: number } | null>;

export async function getInferenceListeners(fetcher?: Fetcher): Promise<InferenceListeners> {
  const body = await request(
    '/api/admin/v1/inference-listeners',
    { method: 'GET', cache: 'no-store' },
    fetcher,
  );
  if (!isRecord(body)) throw new Error('无法读取调用地址');
  for (const k of ['openai', 'claude']) {
    const x = body[k];
    if (
      x !== null &&
      (!isRecord(x) ||
        typeof x.host !== 'string' ||
        !Number.isInteger(x.port) ||
        Number(x.port) < 1 ||
        Number(x.port) > 65535)
    )
      throw new Error('无法读取调用地址');
  }
  return body as InferenceListeners;
}

export interface APIKeyLimits {
  max_concurrency: number | null;
  requests_per_minute: number | null;
  tokens_per_minute: number | null;
  daily_token_limit: number | null;
  monthly_token_limit: number | null;
}

export interface APIKeyResource {
  paused?: boolean;
  id: string;
  name: string;
  prefix: string;
  priority: number;
  status: 'active';
  scopes: APIKeyScope[];
  model_grants: string[];
  expires_at: number | string | null;
  limits: { [K in keyof APIKeyLimits]: number | string | null };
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
  cached_input_tokens?: number;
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

export interface PricingModelRate {
  logical_model_id: string;
  input_rate: number;
  output_rate: number;
  /** 缓存命中输入价（纳单位/token）；null = 命中部分按 input_rate 计价（无折扣），0 = 命中免费。 */
  cached_input_rate: number | null;
}

export interface PricingVersion {
  id: string;
  plan_id: string;
  version: number;
  allow_estimated: boolean;
  default_input_rate: number;
  default_output_rate: number;
  /** 版本级默认缓存命中输入价（纳单位/token）；语义同 model rate 的 cached_input_rate。 */
  default_cached_input_rate: number | null;
  model_rates: PricingModelRate[];
  created_at: number;
}

export type PricingPlanStatus = 'active' | 'archived';

export interface PricingPlan {
  id: string;
  name: string;
  currency: string;
  status: PricingPlanStatus;
  revision: number;
  versions: PricingVersion[];
  created_at: number;
  updated_at: number;
  archived_at: number | null;
}

export interface PricingPlanPatch {
  name?: string;
  status?: PricingPlanStatus;
}

export interface PricingVersionInput {
  allow_estimated: boolean;
  default_input_rate: number;
  default_output_rate: number;
  default_cached_input_rate: number | null;
  model_rates: PricingModelRate[];
}

export interface PricingAssignment {
  id: string;
  api_key_id: string;
  api_key_name: string;
  api_key_prefix: string;
  pricing_version_id: string;
  plan_id: string;
  plan_name: string;
  plan_version: number;
  currency: string;
  valid_from: number;
}

export interface InvoiceLine {
  logical_model_id: string;
  logical_model_name: string;
  pricing_version_id: string;
  pricing_plan_name: string;
  pricing_plan_version: number;
  usage_accuracy: 'exact' | 'estimated';
  request_count: number;
  input_tokens: number;
  output_tokens: number;
  total_tokens: number;
  /** 缓存命中输入 token 数（未命中部分计入 input_tokens）。 */
  cached_input_tokens: number;
  input_rate: number;
  output_rate: number;
  /** item 级缓存命中输入价（纳单位/token）；null = 按 input_rate 计价。 */
  cached_input_rate: number | null;
  /** 未命中输入金额 + 命中输入金额之和（拆分见 cached_input_amount）。 */
  input_amount: number;
  /** 命中输入金额（微单位，默认 0）。 */
  cached_input_amount: number;
  output_amount: number;
  total_amount: number;
}

export interface Invoice {
  net_amount?: number;
  voided?: boolean;
  adjustment_count?: number;
  adjustments?: InvoiceAdjustment[];
  id: string;
  api_key_id: string;
  api_key_name: string;
  api_key_prefix: string;
  currency: string;
  period_start: number;
  period_end: number;
  status: 'finalized';
  request_count: number;
  input_tokens: number;
  output_tokens: number;
  total_tokens: number;
  /** 全发票缓存命中输入 token 合计（默认 0）。 */
  cached_input_tokens: number;
  input_amount: number;
  output_amount: number;
  total_amount: number;
  created_by_admin_id: string;
  created_at: number;
  finalized_at: number;
  lines?: InvoiceLine[];
}

export interface Incident {
  id: string;
  kind: 'backend_health';
  severity: 'critical';
  resource_type: 'backend';
  resource_id: string;
  resource_name: string;
  status: 'open' | 'acknowledged' | 'resolved';
  reason_code: string;
  revision: number;
  opened_at: number;
  last_observed_at: number;
  acknowledged_at: number | null;
  acknowledged_by_admin_id: string | null;
  resolved_at: number | null;
}

export interface SMTPSettings {
  configured: boolean;
  enabled: boolean;
  revision: number;
  host: string;
  port: number;
  tls_mode: 'starttls' | 'tls' | '';
  username: string;
  password_configured: boolean;
  from_address: string;
  recipients: string[] | null;
  created_at: number;
  updated_at: number;
}

export interface SMTPSettingsInput {
  revision: number;
  enabled: boolean;
  host: string;
  port: number;
  tls_mode: 'starttls' | 'tls';
  username: string;
  password?: string | null;
  from_address: string;
  recipients: string[];
}

export interface NotificationDelivery {
  id: string;
  incident_id: string | null;
  event_type: 'incident_opened' | 'incident_resolved' | 'test';
  status: 'pending' | 'sending' | 'sent' | 'failed';
  attempt_count: number;
  next_attempt_at: number;
  last_error_code: string | null;
  created_at: number;
  sent_at: number | null;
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

export interface OverviewReport {
  generated_at: number;
  from: number;
  to: number;
  backends: number;
  healthy_backends: number;
  logical_models: number;
  active_keys: number;
  unresolved_incidents: number;
  usage: UsageMetrics;
}

export async function getOverview(signal?: AbortSignal): Promise<OverviewReport> {
  const body = await request('/api/admin/v1/overview', {
    method: 'GET',
    cache: 'no-store',
    signal,
  });
  if (
    !isRecord(body) ||
    [
      'generated_at',
      'from',
      'to',
      'backends',
      'healthy_backends',
      'logical_models',
      'active_keys',
      'unresolved_incidents',
    ].some((field) => !nonnegativeInteger(body[field]))
  ) {
    return invalidUsageResponse();
  }
  const report = body as unknown as OverviewReport;
  if (report.from >= report.to || report.healthy_backends > report.backends)
    return invalidUsageResponse();
  return { ...report, usage: parseUsageMetrics(body.usage) };
}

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

type SessionEndReason = 'expired' | 'logout' | 'csrf_missing';
let sessionGeneration = 0;
const sessionListeners = new Set<(reason: SessionEndReason) => void>();

export function adminSessionGeneration(): number {
  return sessionGeneration;
}

export function onAdminSessionEnd(listener: (reason: SessionEndReason) => void): () => void {
  sessionListeners.add(listener);
  return () => {
    sessionListeners.delete(listener);
  };
}

export function endAdminSession(reason: SessionEndReason, expected = sessionGeneration): void {
  if (expected !== sessionGeneration) return;
  sessionGeneration += 1;
  for (const listener of sessionListeners) listener(reason);
}

async function request(
  path: string,
  init: RequestInit,
  fetcher: Fetcher = fetch,
): Promise<unknown> {
  const generation = sessionGeneration;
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
  if (generation !== sessionGeneration) {
    throw new AdminApiError('session_changed', '管理会话已改变，旧请求结果已丢弃。', 0);
  }
  if (!response.ok) {
    if (
      response.status === 401 &&
      !path.endsWith('/auth/login') &&
      !path.endsWith('/setup/admin') &&
      !path.endsWith('/setup/status')
    ) {
      endAdminSession('expired', generation);
    }
    throw apiError(response, body);
  }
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
  const providers = new Set([
    'auto',
    'llama_cpp',
    'vllm',
    'sglang',
    'lmstudio',
    'ollama',
    'generic_openai',
    '',
  ]);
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
    (body.detected_concurrency !== undefined &&
      (typeof body.detected_concurrency !== 'number' ||
        !Number.isInteger(body.detected_concurrency) ||
        body.detected_concurrency < 0 ||
        body.detected_concurrency > 1024)) ||
    !Number.isSafeInteger(body.first_seen_at) ||
    !Number.isSafeInteger(body.last_seen_at) ||
    !(body.unavailable_since === null || Number.isSafeInteger(body.unavailable_since))
  ) {
    return invalidBackendResponse();
  }
  const metadata: PhysicalModelMetadata = { capabilities: {} };
  if (body.metadata !== undefined) {
    if (!isRecord(body.metadata)) return invalidBackendResponse();
    if (body.metadata.capabilities !== undefined) {
      if (!isRecord(body.metadata.capabilities)) return invalidBackendResponse();
      for (const [name, evidence] of Object.entries(body.metadata.capabilities)) {
        if (
          ![
            'openai_models',
            'chat_completions',
            'streaming',
            'tool_calling',
            'vision',
            'video',
          ].includes(name) ||
          !isRecord(evidence) ||
          !['supported', 'unsupported', 'unknown'].includes(String(evidence.state)) ||
          !['models_endpoint', 'provider_contract', 'not_observed'].includes(
            String(evidence.source),
          ) ||
          !['high', 'medium', 'low'].includes(String(evidence.confidence))
        ) {
          return invalidBackendResponse();
        }
        metadata.capabilities[name as keyof PhysicalModelMetadata['capabilities']] =
          evidence as unknown as CapabilityEvidence;
      }
    }
    const capacity = body.metadata.reported_concurrency;
    if (
      isRecord(capacity) &&
      typeof capacity.value === 'number' &&
      Number.isInteger(capacity.value) &&
      capacity.value >= 1 &&
      capacity.value <= 1024 &&
      typeof capacity.source === 'string' &&
      capacity.confidence === 'high'
    ) {
      metadata.reported_concurrency = {
        value: capacity.value,
        source: capacity.source,
        confidence: 'high',
      };
    }
    if (body.metadata.context_window_tokens !== undefined) {
      const contextWindow = body.metadata.context_window_tokens;
      if (
        !isRecord(contextWindow) ||
        !Number.isSafeInteger(contextWindow.value) ||
        (contextWindow.value as number) < 1 ||
        contextWindow.source !== 'models_endpoint' ||
        !['high', 'medium', 'low'].includes(String(contextWindow.confidence))
      ) {
        return invalidBackendResponse();
      }
      metadata.context_window_tokens = contextWindow as unknown as NonNullable<
        PhysicalModelMetadata['context_window_tokens']
      >;
    }
  }
  return { ...(body as unknown as PhysicalModelResource), metadata };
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

function parseRouteRule(body: unknown): RouteRule {
  if (!isRecord(body)) return invalidLogicalModelResponse();
  // Older servers serialize a tag-only or capability-only rule's nil slice as null.
  const ids = body.target_ids ?? [];
  if (!Array.isArray(ids) || !ids.every((id) => typeof id === 'string')) {
    return invalidLogicalModelResponse();
  }
  return { ...body, target_ids: ids };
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
    (body.rules != null && !Array.isArray(body.rules)) ||
    !Number.isSafeInteger(body.created_at) ||
    !Number.isSafeInteger(body.updated_at)
  ) {
    return invalidLogicalModelResponse();
  }
  return {
    ...(body as unknown as Omit<LogicalModelResource, 'targets'>),
    targets: body.targets.map(parseLogicalModelTarget),
    rules: body.rules?.map(parseRouteRule),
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
  const nullableExactInteger = (value: unknown) =>
    value === null ||
    (typeof value === 'number' && Number.isSafeInteger(value) && value >= 0) ||
    (typeof value === 'string' &&
      /^[1-9][0-9]{0,18}$/.test(value) &&
      BigInt(value) > BigInt(Number.MAX_SAFE_INTEGER) &&
      BigInt(value) <= 9_223_372_036_854_775_807n);
  const scopes = body.scopes;
  // Older servers encoded an empty grant set as null. Never infer access.
  const grants = body.model_grants === null ? [] : body.model_grants;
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
    !nullableExactInteger(body.expires_at) ||
    !nullableExactInteger(body.limits.max_concurrency) ||
    !nullableExactInteger(body.limits.requests_per_minute) ||
    !nullableExactInteger(body.limits.tokens_per_minute) ||
    !nullableExactInteger(body.limits.daily_token_limit) ||
    !nullableExactInteger(body.limits.monthly_token_limit) ||
    !Number.isSafeInteger(body.revision) ||
    !Number.isSafeInteger(body.created_at) ||
    !Number.isSafeInteger(body.updated_at)
  ) {
    return invalidAPIKeyResponse();
  }
  return { ...body, model_grants: grants } as unknown as APIKeyResource;
}

function parseIssuedAPIKey(body: unknown): IssuedAPIKey {
  if (
    !isRecord(body) ||
    typeof body.api_key !== 'string' ||
    (!/^[A-Za-z0-9_]{1,32}_[A-Z2-7]{20}_[A-Z2-7]{52}$/.test(body.api_key) &&
      !/^tm_live_[A-Za-z0-9_-]{16}\.[A-Za-z0-9_-]{43}$/.test(body.api_key))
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
    body.cached_input_tokens ?? 0,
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
    ((body.cached_input_tokens ?? 0) as number) > (body.input_tokens as number) ||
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

function invalidBillingResponse(): never {
  throw new AdminApiError(
    'invalid_response',
    '管理服务返回了无效的计费数据，请检查服务版本。',
    200,
  );
}

function nonnegativeInteger(value: unknown): value is number {
  return Number.isSafeInteger(value) && (value as number) >= 0;
}

/** 纳单位费率字段：必须是非负整数或 null；后端旧版本缺省时归一为 null。 */
function nanoRateOrNull(value: unknown): number | null {
  if (value === null || value === undefined) return null;
  return nonnegativeInteger(value) ? value : invalidBillingResponse();
}

function countWithDefault(value: unknown): number {
  return nonnegativeInteger(value) ? value : 0;
}

function parsePricingVersion(body: unknown): PricingVersion {
  if (
    !isRecord(body) ||
    typeof body.id !== 'string' ||
    typeof body.plan_id !== 'string' ||
    !nonnegativeInteger(body.version) ||
    typeof body.allow_estimated !== 'boolean' ||
    !nonnegativeInteger(body.default_input_rate) ||
    !nonnegativeInteger(body.default_output_rate) ||
    !Array.isArray(body.model_rates) ||
    !nonnegativeInteger(body.created_at)
  ) {
    return invalidBillingResponse();
  }
  const modelRates = body.model_rates.map((rate) => {
    if (
      !isRecord(rate) ||
      typeof rate.logical_model_id !== 'string' ||
      !nonnegativeInteger(rate.input_rate) ||
      !nonnegativeInteger(rate.output_rate)
    ) {
      return invalidBillingResponse();
    }
    return {
      ...(rate as unknown as PricingModelRate),
      cached_input_rate: nanoRateOrNull(rate.cached_input_rate),
    };
  });
  return {
    ...(body as unknown as PricingVersion),
    default_cached_input_rate: nanoRateOrNull(body.default_cached_input_rate),
    model_rates: modelRates,
  };
}

function parsePricingPlan(body: unknown): PricingPlan {
  if (
    !isRecord(body) ||
    typeof body.id !== 'string' ||
    typeof body.name !== 'string' ||
    typeof body.currency !== 'string' ||
    !nonnegativeInteger(body.revision) ||
    !Array.isArray(body.versions) ||
    !nonnegativeInteger(body.created_at) ||
    !nonnegativeInteger(body.updated_at)
  ) {
    return invalidBillingResponse();
  }
  // status/archived_at 为 0.2.6 新增字段，宽容解析：缺失归一为 active/null，
  // 旧后端返回的 active-only 列表仍可解析。
  const status: PricingPlanStatus = body.status === 'archived' ? 'archived' : 'active';
  const archivedAt =
    status === 'archived' && nonnegativeInteger(body.archived_at) ? body.archived_at : null;
  return {
    ...(body as unknown as PricingPlan),
    status,
    archived_at: archivedAt,
    versions: body.versions.map(parsePricingVersion),
  };
}

function parsePricingAssignment(body: unknown): PricingAssignment {
  if (
    !isRecord(body) ||
    [
      'id',
      'api_key_id',
      'api_key_name',
      'api_key_prefix',
      'pricing_version_id',
      'plan_id',
      'plan_name',
      'currency',
    ].some((field) => typeof body[field] !== 'string') ||
    !nonnegativeInteger(body.plan_version) ||
    !nonnegativeInteger(body.valid_from)
  ) {
    return invalidBillingResponse();
  }
  return body as unknown as PricingAssignment;
}

function parseInvoiceLine(body: unknown): InvoiceLine {
  if (
    !isRecord(body) ||
    typeof body.logical_model_name !== 'string' ||
    !nonnegativeInteger(body.request_count) ||
    !nonnegativeInteger(body.total_tokens) ||
    !nonnegativeInteger(body.total_amount)
  ) {
    return invalidBillingResponse();
  }
  return {
    ...(body as unknown as InvoiceLine),
    cached_input_tokens: countWithDefault(body.cached_input_tokens),
    cached_input_rate: nanoRateOrNull(body.cached_input_rate),
    cached_input_amount: countWithDefault(body.cached_input_amount),
  };
}

type Preview = Omit<Invoice, 'status'> & { status: 'preview' };
function parseInvoice(body: unknown): Invoice;
function parseInvoice(body: unknown, status: 'preview'): Preview;
function parseInvoice(
  body: unknown,
  status: 'preview' | 'finalized' = 'finalized',
): Invoice | Preview {
  if (
    !isRecord(body) ||
    typeof body.id !== 'string' ||
    typeof body.api_key_id !== 'string' ||
    typeof body.api_key_name !== 'string' ||
    typeof body.api_key_prefix !== 'string' ||
    typeof body.currency !== 'string' ||
    body.status !== status ||
    !nonnegativeInteger(body.period_start) ||
    !nonnegativeInteger(body.period_end) ||
    !nonnegativeInteger(body.request_count) ||
    !nonnegativeInteger(body.total_tokens) ||
    !nonnegativeInteger(body.total_amount) ||
    !(body.lines === undefined || Array.isArray(body.lines))
  ) {
    return invalidBillingResponse();
  }
  return {
    ...(body as unknown as Invoice),
    cached_input_tokens: countWithDefault(body.cached_input_tokens),
    lines: body.lines === undefined ? undefined : body.lines.map(parseInvoiceLine),
  };
}

function invalidAlertResponse(): never {
  throw new AdminApiError(
    'invalid_response',
    '管理服务返回了无效的告警数据，请检查服务版本。',
    200,
  );
}

function parseIncident(body: unknown): Incident {
  if (
    !isRecord(body) ||
    typeof body.id !== 'string' ||
    body.kind !== 'backend_health' ||
    body.severity !== 'critical' ||
    body.resource_type !== 'backend' ||
    typeof body.resource_id !== 'string' ||
    typeof body.resource_name !== 'string' ||
    !['open', 'acknowledged', 'resolved'].includes(String(body.status)) ||
    typeof body.reason_code !== 'string' ||
    !nonnegativeInteger(body.revision) ||
    !nonnegativeInteger(body.opened_at) ||
    !nonnegativeInteger(body.last_observed_at)
  ) {
    return invalidAlertResponse();
  }
  return body as unknown as Incident;
}

function parseSMTPSettings(body: unknown): SMTPSettings {
  if (
    !isRecord(body) ||
    typeof body.configured !== 'boolean' ||
    typeof body.enabled !== 'boolean' ||
    !nonnegativeInteger(body.revision) ||
    typeof body.host !== 'string' ||
    !nonnegativeInteger(body.port) ||
    !['', 'starttls', 'tls'].includes(String(body.tls_mode)) ||
    typeof body.username !== 'string' ||
    typeof body.password_configured !== 'boolean' ||
    typeof body.from_address !== 'string' ||
    !(
      body.recipients === null ||
      (Array.isArray(body.recipients) &&
        body.recipients.every((value) => typeof value === 'string'))
    )
  ) {
    return invalidAlertResponse();
  }
  return body as unknown as SMTPSettings;
}

function parseDelivery(body: unknown): NotificationDelivery {
  if (
    !isRecord(body) ||
    typeof body.id !== 'string' ||
    !(body.incident_id === null || typeof body.incident_id === 'string') ||
    !['incident_opened', 'incident_resolved', 'test'].includes(String(body.event_type)) ||
    !['pending', 'sending', 'sent', 'failed'].includes(String(body.status)) ||
    !nonnegativeInteger(body.attempt_count) ||
    !nonnegativeInteger(body.next_attempt_at) ||
    !(body.last_error_code === null || typeof body.last_error_code === 'string') ||
    !nonnegativeInteger(body.created_at) ||
    !(body.sent_at === null || nonnegativeInteger(body.sent_at))
  ) {
    return invalidAlertResponse();
  }
  return body as unknown as NotificationDelivery;
}

function mutationHeaders(): HeadersInit {
  const csrfToken = readCookie('tm_admin_csrf');
  if (!csrfToken) {
    endAdminSession('csrf_missing');
    throw new AdminApiError('missing_csrf', '安全令牌缺失，请重新登录；原会话尚未撤销。', 0);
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
  const session = parseSession(body);
  sessionGeneration += 1;
  return session;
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
  const session = parseSession(body);
  sessionGeneration += 1;
  return session;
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
  const generation = sessionGeneration;
  let csrfToken = readCookie('tm_admin_csrf');
  if (!csrfToken) {
    try {
      await getAdminSession(fetcher);
    } catch (cause) {
      if (cause instanceof AdminApiError && cause.status === 401) return;
      throw cause;
    }
    csrfToken = readCookie('tm_admin_csrf');
    if (!csrfToken) {
      throw new AdminApiError('missing_csrf', '安全令牌缺失，请重新登录；原会话尚未撤销。', 0);
    }
  }

  await request(
    '/api/admin/v1/auth/logout',
    {
      method: 'POST',
      headers: { 'X-CSRF-Token': csrfToken },
    },
    fetcher,
  );
  endAdminSession('logout', generation);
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

export async function explainRouting(
  id: string,
  key: string,
  endpoint: string,
  tokens: number,
  capabilities: string[] = [],
) {
  const body = await request(`/api/admin/v1/logical-models/${encodeURIComponent(id)}/explain`, {
    method: 'POST',
    headers: mutationHeaders(),
    body: JSON.stringify({
      key_id: key,
      protocol: endpoint === 'messages' ? 'claude' : 'openai',
      endpoint,
      estimated_tokens: tokens,
      capabilities: ['chat_completions', ...capabilities],
    }),
  });
  if (
    !isRecord(body) ||
    !Array.isArray(body.targets) ||
    typeof body.reason !== 'string' ||
    !Number.isSafeInteger(body.rule)
  )
    throw new Error('试算结果无效');
  return {
    reason: body.reason,
    rule: Number(body.rule),
    targets: body.targets.map((t: unknown) => {
      if (!isRecord(t) || typeof t.id !== 'string' || !Number.isSafeInteger(t.max_concurrency))
        throw new Error('试算目标无效');
      return { id: t.id, limit: Number(t.max_concurrency) };
    }),
  };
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

/** 已撤销 Key 的精简视图：清除数据端点用（0.2.9）。 */
export interface RevokedAPIKey {
  id: string;
  name: string;
  prefix: string;
  revoked_at: number | null;
  purgeable: boolean;
  blocked_by: string;
}

function parseRevokedAPIKey(value: unknown): RevokedAPIKey {
  if (!isRecord(value) || typeof value.id !== 'string' || typeof value.name !== 'string') {
    throw invalidAPIKeyResponse();
  }
  return {
    id: value.id,
    name: value.name,
    prefix: typeof value.prefix === 'string' ? value.prefix : '',
    revoked_at: typeof value.revoked_at === 'number' ? value.revoked_at : null,
    purgeable: value.purgeable === true,
    blocked_by: typeof value.blocked_by === 'string' ? value.blocked_by : '',
  };
}

export async function listRevokedAPIKeys(fetcher?: Fetcher): Promise<RevokedAPIKey[]> {
  const body = await request(
    '/api/admin/v1/api-keys/revoked',
    { method: 'GET', cache: 'no-store' },
    fetcher,
  );
  if (!isRecord(body) || !Array.isArray(body.items)) return invalidAPIKeyResponse();
  return body.items.map(parseRevokedAPIKey);
}

/**
 * 清除已撤销且无引用 Key 的配置与未计费数据（0.2.9）。
 * 账单历史或按设计保留的请求明细存在时后端返回 409 中文提示；
 * 请求体为空（Content-Length 0），无需 revision CAS。
 */
export async function purgeAPIKey(id: string, fetcher?: Fetcher): Promise<void> {
  await request(
    `/api/admin/v1/api-keys/${encodeURIComponent(id)}/purge`,
    { method: 'DELETE', headers: mutationHeaders() },
    fetcher,
  );
}

export interface BillingSubject {
  last_usage_at?: number;
  id: string;
  name: string;
  prefix: string;
  status: 'active' | 'revoked';
}

export async function listBillingSubjects(fetcher?: Fetcher): Promise<BillingSubject[]> {
  const body = await request(
    '/api/admin/v1/billing-subjects',
    { method: 'GET', cache: 'no-store' },
    fetcher,
  );
  if (!isRecord(body) || !Array.isArray(body.items)) return invalidAPIKeyResponse();
  return body.items.map((item: unknown) => {
    if (
      !isRecord(item) ||
      (item.last_usage_at !== undefined && !nonnegativeInteger(item.last_usage_at)) ||
      typeof item.id !== 'string' ||
      !item.id ||
      typeof item.name !== 'string' ||
      typeof item.prefix !== 'string' ||
      (item.status !== 'active' && item.status !== 'revoked')
    )
      return invalidAPIKeyResponse();
    return item as unknown as BillingSubject;
  });
}

export interface APIKeyGroup {
  id: string;
  name: string;
  revision: number;
  member_ids: string[];
  created_at: number;
  updated_at: number;
}

function parseAPIKeyGroup(body: unknown): APIKeyGroup {
  if (
    !isRecord(body) ||
    typeof body.id !== 'string' ||
    !body.id ||
    typeof body.name !== 'string' ||
    !body.name ||
    !Number.isSafeInteger(body.revision) ||
    Number(body.revision) < 1 ||
    !Array.isArray(body.member_ids) ||
    !body.member_ids.every((id) => typeof id === 'string' && id.length > 0) ||
    new Set(body.member_ids).size !== body.member_ids.length ||
    !Number.isSafeInteger(body.created_at) ||
    !Number.isSafeInteger(body.updated_at)
  )
    return invalidAPIKeyResponse();
  return {
    id: body.id,
    name: body.name,
    revision: Number(body.revision),
    member_ids: body.member_ids as string[],
    created_at: Number(body.created_at),
    updated_at: Number(body.updated_at),
  };
}

export async function listAPIKeyGroups(fetcher?: Fetcher): Promise<APIKeyGroup[]> {
  const body = await request(
    '/api/admin/v1/api-key-groups',
    { method: 'GET', cache: 'no-store' },
    fetcher,
  );
  if (!isRecord(body) || !Array.isArray(body.items)) return invalidAPIKeyResponse();
  return body.items.map(parseAPIKeyGroup);
}

export async function createAPIKeyGroup(name: string, fetcher?: Fetcher): Promise<APIKeyGroup> {
  return parseAPIKeyGroup(
    await request(
      '/api/admin/v1/api-key-groups',
      { method: 'POST', headers: mutationHeaders(), body: JSON.stringify({ name }) },
      fetcher,
    ),
  );
}

export async function updateAPIKeyGroup(
  group: APIKeyGroup,
  change:
    | { name: string }
    | { member_ids: string[] }
    | { limits: Partial<APIKeyLimits> }
    | { delete: true },
  fetcher?: Fetcher,
): Promise<void> {
  const deleting = 'delete' in change;
  const suffix = 'member_ids' in change ? '/members' : 'limits' in change ? '/limits' : '';
  await request(
    `/api/admin/v1/api-key-groups/${encodeURIComponent(group.id)}${suffix}`,
    {
      method: deleting ? 'DELETE' : 'member_ids' in change ? 'PUT' : 'PATCH',
      headers: mutationHeaders(),
      body: JSON.stringify({ revision: group.revision, ...(deleting ? {} : change) }),
    },
    fetcher,
  );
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

export async function setKeyPaused(
  id: string,
  revision: number,
  paused: boolean,
): Promise<APIKeyResource> {
  const body = await request(`/api/admin/v1/api-keys/${encodeURIComponent(id)}/pause`, {
    method: 'POST',
    headers: mutationHeaders(),
    body: JSON.stringify({ revision, paused }),
  });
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
  signal?: AbortSignal,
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
    { method: 'GET', cache: 'no-store', signal },
    fetcher,
  );
  const report = parseUsageReport(body);
  if (
    report.from !== input.from ||
    report.to !== input.to ||
    report.bucket !== input.bucket ||
    report.filters.api_key_id !== (input.api_key_id || undefined) ||
    report.filters.logical_model_id !== (input.logical_model_id || undefined) ||
    report.filters.backend_id !== (input.backend_id || undefined)
  )
    return invalidUsageResponse();
  return report;
}

export async function listPricingPlans(fetcher?: Fetcher): Promise<PricingPlan[]> {
  const body = await request(
    '/api/admin/v1/pricing-plans',
    { method: 'GET', cache: 'no-store' },
    fetcher,
  );
  if (!isRecord(body) || !Array.isArray(body.items)) return invalidBillingResponse();
  return body.items.map(parsePricingPlan);
}

export async function createPricingPlan(
  input: { name: string; currency: string } & PricingVersionInput,
  fetcher?: Fetcher,
): Promise<PricingPlan> {
  return parsePricingPlan(
    await request(
      '/api/admin/v1/pricing-plans',
      {
        method: 'POST',
        headers: mutationHeaders(),
        body: JSON.stringify(input),
      },
      fetcher,
    ),
  );
}

export async function createPricingVersion(
  planID: string,
  revision: number,
  input: PricingVersionInput,
  fetcher?: Fetcher,
): Promise<PricingPlan> {
  return parsePricingPlan(
    await request(
      `/api/admin/v1/pricing-plans/${encodeURIComponent(planID)}/versions`,
      {
        method: 'POST',
        headers: mutationHeaders(),
        body: JSON.stringify({ revision, ...input }),
      },
      fetcher,
    ),
  );
}

export async function patchPricingPlan(
  planID: string,
  revision: number,
  patch: PricingPlanPatch,
  fetcher?: Fetcher,
): Promise<PricingPlan> {
  return parsePricingPlan(
    await request(
      `/api/admin/v1/pricing-plans/${encodeURIComponent(planID)}`,
      {
        method: 'PATCH',
        headers: mutationHeaders(),
        body: JSON.stringify({ revision, ...patch }),
      },
      fetcher,
    ),
  );
}

export async function deletePricingPlan(planID: string, fetcher?: Fetcher): Promise<void> {
  await request(
    `/api/admin/v1/pricing-plans/${encodeURIComponent(planID)}`,
    { method: 'DELETE', headers: mutationHeaders() },
    fetcher,
  );
}

export async function getServerInfo(fetcher?: Fetcher): Promise<{ version: string }> {
  const body = await request(
    '/api/admin/v1/server-info',
    { method: 'GET', cache: 'no-store' },
    fetcher,
  );
  if (!isRecord(body) || typeof body.version !== 'string' || body.version === '') {
    throw new AdminApiError('invalid_response', '管理服务返回了无效的版本信息。', 200);
  }
  return { version: body.version };
}

export async function listPricingAssignments(fetcher?: Fetcher): Promise<PricingAssignment[]> {
  const body = await request(
    '/api/admin/v1/pricing-assignments',
    { method: 'GET', cache: 'no-store' },
    fetcher,
  );
  if (!isRecord(body) || !Array.isArray(body.items)) return invalidBillingResponse();
  return body.items.map(parsePricingAssignment);
}

export async function setPricingAssignment(
  apiKeyID: string,
  expectedAssignmentID: string | null,
  pricingVersionID: string | null,
  fetcher?: Fetcher,
): Promise<PricingAssignment | null> {
  const body = await request(
    `/api/admin/v1/api-keys/${encodeURIComponent(apiKeyID)}/pricing`,
    {
      method: 'POST',
      headers: mutationHeaders(),
      body: JSON.stringify({
        expected_assignment_id: expectedAssignmentID,
        pricing_version_id: pricingVersionID,
      }),
    },
    fetcher,
  );
  if (!isRecord(body) || !(body.assignment === null || isRecord(body.assignment)))
    return invalidBillingResponse();
  return body.assignment === null ? null : parsePricingAssignment(body.assignment);
}

export async function listInvoices(fetcher?: Fetcher): Promise<Invoice[]> {
  const body = await request(
    '/api/admin/v1/invoices',
    { method: 'GET', cache: 'no-store' },
    fetcher,
  );
  if (!isRecord(body) || !Array.isArray(body.items)) return invalidBillingResponse();
  return body.items.map((item) => parseInvoice(item));
}

export async function previewInvoice(
  input: { api_key_id: string; currency: string; period_start: number; period_end: number },
  signal: AbortSignal,
) {
  const data = await request('/api/admin/v1/invoice-preview', {
    method: 'POST',
    headers: mutationHeaders(),
    body: JSON.stringify(input),
    cache: 'no-store',
    signal,
  });
  if (!isRecord(data) || typeof data.csv !== 'string') return invalidBillingResponse();
  const invoice = parseInvoice(data.preview, 'preview');
  if (
    invoice.id !== '' ||
    invoice.api_key_id !== input.api_key_id ||
    invoice.currency !== input.currency ||
    invoice.period_start !== input.period_start ||
    invoice.period_end !== input.period_end
  )
    return invalidBillingResponse();
  return { invoice, csv: data.csv };
}

export async function generateInvoice(
  input: { api_key_id: string; currency: string; period_start: number; period_end: number },
  fetcher?: Fetcher,
): Promise<Invoice> {
  return parseInvoice(
    await request(
      '/api/admin/v1/invoices',
      {
        method: 'POST',
        headers: mutationHeaders(),
        body: JSON.stringify(input),
      },
      fetcher,
    ),
  );
}

export async function listIncidents(fetcher?: Fetcher): Promise<Incident[]> {
  const body = await request(
    '/api/admin/v1/incidents',
    { method: 'GET', cache: 'no-store' },
    fetcher,
  );
  if (!isRecord(body) || !Array.isArray(body.items)) return invalidAlertResponse();
  return body.items.map(parseIncident);
}

export async function acknowledgeIncident(
  id: string,
  revision: number,
  fetcher?: Fetcher,
): Promise<Incident> {
  return parseIncident(
    await request(
      `/api/admin/v1/incidents/${encodeURIComponent(id)}/acknowledge`,
      {
        method: 'POST',
        headers: mutationHeaders(),
        body: JSON.stringify({ revision }),
      },
      fetcher,
    ),
  );
}

export async function getSMTPSettings(fetcher?: Fetcher): Promise<SMTPSettings> {
  return parseSMTPSettings(
    await request(
      '/api/admin/v1/notification-settings/smtp',
      {
        method: 'GET',
        cache: 'no-store',
      },
      fetcher,
    ),
  );
}

export async function updateSMTPSettings(
  input: SMTPSettingsInput,
  fetcher?: Fetcher,
): Promise<SMTPSettings> {
  return parseSMTPSettings(
    await request(
      '/api/admin/v1/notification-settings/smtp',
      {
        method: 'PUT',
        headers: mutationHeaders(),
        body: JSON.stringify(input),
      },
      fetcher,
    ),
  );
}

export async function testSMTPSettings(fetcher?: Fetcher): Promise<NotificationDelivery> {
  return parseDelivery(
    await request(
      '/api/admin/v1/notification-settings/smtp/test',
      {
        method: 'POST',
        headers: mutationHeaders(),
        body: '{}',
      },
      fetcher,
    ),
  );
}

export async function listNotificationDeliveries(
  fetcher?: Fetcher,
): Promise<NotificationDelivery[]> {
  const body = await request(
    '/api/admin/v1/notification-deliveries',
    { method: 'GET', cache: 'no-store' },
    fetcher,
  );
  if (!isRecord(body) || !Array.isArray(body.items)) return invalidAlertResponse();
  return body.items.map(parseDelivery);
}

export function adminErrorMessage(error: unknown): string {
  if (error instanceof AdminApiError) return error.message;
  return '发生未知错误，请重试。';
}

export function finishedSuccessRate(metrics: UsageMetrics): number | null {
  const finished = metrics.succeeded + metrics.failed + metrics.canceled;
  return finished ? (metrics.succeeded * 100) / finished : null;
}

export type AuditOutcome = 'success' | 'failure' | 'denied';
export interface AuditEntry {
  id: number;
  event: string;
  actor: string;
  outcome: AuditOutcome;
  resource_type: string;
  resource_id: string;
  created_at: number;
}

export async function listAudit(before: number, outcome: AuditOutcome | '', signal: AbortSignal) {
  const params = new URLSearchParams();
  if (before) params.set('before', String(before));
  if (outcome) params.set('outcome', outcome);
  const page = await request('/api/admin/v1/audit-logs' + (params.size ? '?' + params : ''), {
    method: 'GET',
    cache: 'no-store',
    signal,
  });
  if (
    !isRecord(page) ||
    !Array.isArray(page.items) ||
    page.items.length > 50 ||
    (page.next_before !== undefined && !Number.isSafeInteger(page.next_before))
  )
    throw new Error('审计日志格式无效');
  const items = page.items.map((item: unknown) => {
    if (
      !isRecord(item) ||
      !Number.isSafeInteger(item.id) ||
      !Number.isSafeInteger(item.created_at) ||
      !['success', 'failure', 'denied'].includes(String(item.outcome)) ||
      [item.event, item.actor, item.resource_type, item.resource_id].some(
        (value) => typeof value !== 'string',
      )
    )
      throw new Error('审计记录格式无效');
    return item as unknown as AuditEntry;
  });
  return { items, next: Number(page.next_before ?? 0) };
}

function positiveInteger(value: unknown) {
  return nonnegativeInteger(value) && value > 0;
}
export interface QueuePolicy {
  queue_on_key_limit: boolean;
  max_per_key: number;
  timeout_seconds: number;
  heartbeat_seconds: number;
  update_seconds: number;
  show_eta: boolean;
}
export interface SchedulerSettings {
  queue_policy: QueuePolicy;
  revision: number;
  max_queued: number;
  max_queue_work: number;
}
export async function schedulerSettings(
  input?: SchedulerSettings,
  fetcher?: Fetcher,
): Promise<SchedulerSettings> {
  const body = await request(
    '/api/admin/v1/settings/scheduler',
    input
      ? { method: 'PUT', headers: mutationHeaders(), body: JSON.stringify(input) }
      : { method: 'GET', cache: 'no-store' },
    fetcher,
  );
  if (
    !isRecord(body) ||
    !Number.isSafeInteger(body.revision) ||
    !Number.isSafeInteger(body.max_queued) ||
    !Number.isSafeInteger(body.max_queue_work) ||
    !isRecord(body.queue_policy) ||
    typeof body.queue_policy.queue_on_key_limit !== 'boolean' ||
    typeof body.queue_policy.show_eta !== 'boolean' ||
    !positiveInteger(body.queue_policy.max_per_key) ||
    !positiveInteger(body.queue_policy.timeout_seconds) ||
    !positiveInteger(body.queue_policy.update_seconds) ||
    !positiveInteger(body.queue_policy.heartbeat_seconds)
  )
    throw new Error('调度设置格式无效');
  return body as unknown as SchedulerSettings;
}

export interface HealthRule {
  revision: number;
  enabled: boolean;
  failures: number;
  successes: number;
  duration_seconds: number;
  cooldown_seconds: number;
}
export async function healthRule(input?: HealthRule, fetcher?: Fetcher): Promise<HealthRule> {
  const body = await request(
    '/api/admin/v1/notification-settings/health',
    input
      ? { method: 'PUT', headers: mutationHeaders(), body: JSON.stringify(input) }
      : { method: 'GET', cache: 'no-store' },
    fetcher,
  );
  if (
    !isRecord(body) ||
    typeof body.enabled !== 'boolean' ||
    !['revision', 'failures', 'successes', 'duration_seconds', 'cooldown_seconds'].every((k) =>
      Number.isSafeInteger(body[k]),
    )
  )
    throw new Error('阈值响应无效');
  return body as unknown as HealthRule;
}

export type MoneyBudget = {
  api_key_id: string;
  currency: string;
  limit_micros: number | null;
  revision: number;
  spent_micros: number;
  held_micros: number;
};
export async function moneyBudget(
  key: string,
  currency: string,
  input?: { revision: number; limit_micros: number | null },
  fetcher?: Fetcher,
): Promise<MoneyBudget> {
  const body = await request(
    `/api/admin/v1/money-budgets/${encodeURIComponent(key)}/${encodeURIComponent(currency)}`,
    input
      ? { method: 'PUT', headers: mutationHeaders(), body: JSON.stringify(input) }
      : { method: 'GET', cache: 'no-store' },
    fetcher,
  );
  if (
    !isRecord(body) ||
    body.api_key_id !== key ||
    body.currency !== currency ||
    !Number.isSafeInteger(body.revision) ||
    (body.limit_micros !== null && !Number.isSafeInteger(body.limit_micros)) ||
    !Number.isSafeInteger(body.spent_micros) ||
    !Number.isSafeInteger(body.held_micros)
  )
    throw new Error('预算响应无效');
  return body as unknown as MoneyBudget;
}

export type InvoiceAdjustment = {
  operation_id: string;
  sequence: number;
  kind: 'adjust' | 'void';
  amount_micros: number;
  reason: string;
  created_at: number;
};
export async function invoiceDetail(id: string, fetcher?: Fetcher) {
  return parseInvoice(
    await request(
      `/api/admin/v1/invoices/${encodeURIComponent(id)}`,
      {
        method: 'GET',
        cache: 'no-store',
      },
      fetcher,
    ),
  );
}
export async function adjustInvoice(
  id: string,
  input: {
    operation_id: string;
    expected_count: number;
    kind: 'adjust' | 'void';
    amount_micros: number;
    reason: string;
  },
) {
  return parseInvoice(
    await request(`/api/admin/v1/invoices/${encodeURIComponent(id)}/adjustments`, {
      method: 'POST',
      headers: mutationHeaders(),
      body: JSON.stringify(input),
    }),
  );
}

export async function statisticsRetention(
  input?: {
    revision: number;
    days: number;
  },
  fetcher?: Fetcher,
): Promise<{ revision: number; days: number }> {
  const body = await request(
    '/api/admin/v1/settings/statistics-retention',
    input
      ? { method: 'PUT', headers: mutationHeaders(), body: JSON.stringify(input) }
      : { method: 'GET', cache: 'no-store' },
    fetcher,
  );
  if (!isRecord(body) || !Number.isSafeInteger(body.days) || !Number.isSafeInteger(body.revision))
    throw new Error('保留期响应无效');
  return body as { revision: number; days: number };
}

export type PerformanceMetric =
  | 'rpm'
  | 'inflight'
  | 'ttft_ms'
  | 'output_tps'
  | 'input_tokens'
  | 'output_tokens';
export type MetricHistory = (number | null)[];
export interface PerformanceSnapshot {
  failovers?: {
    route_id: string;
    from: string;
    to: string;
    state: 'waiting' | 'switching' | 'succeeded' | 'failed' | 'canceled';
    at: number;
  }[];
  generated_at: number;
  waiting: number;
  inflight: number;
  times: number[];
  waiting_history: number[];
  inflight_history: number[];
  resources: {
    kind: 'route' | 'backend';
    id: string;
    name: string;
    state: string;
    rpm: number;
    inflight: number;
    input_tokens: number;
    output_tokens: number;
    sessions?: number;
    slots?: number;
    cache_hit_pct?: number | null;
    history: Record<PerformanceMetric, MetricHistory> &
      Partial<Record<'output_tps_total' | 'sessions' | 'cache_hit_pct', MetricHistory>>;
    output_tps_total?: number | null;
    ttft_ms: number | null;
    output_tps: number | null;
  }[];
}
export async function getPerformance(signal: AbortSignal): Promise<PerformanceSnapshot> {
  const body = await request('/api/admin/v1/runtime/performance', {
    method: 'GET',
    cache: 'no-store',
    signal,
  });
  const times = isRecord(body) && Array.isArray(body.times) ? body.times : [];
  function validSeries(values: unknown, allowNull = true) {
    return (
      Array.isArray(values) &&
      values.length === times.length &&
      values.every(
        (n) => (n === null && allowNull) || (typeof n === 'number' && Number.isFinite(n) && n >= 0),
      )
    );
  }
  if (
    !isRecord(body) ||
    !nonnegativeInteger(body.generated_at) ||
    times.length === 0 ||
    times.length > 60 ||
    !times.every((t, i) => nonnegativeInteger(t) && (!i || t > times[i - 1])) ||
    times[times.length - 1] !== body.generated_at ||
    times[0] <= body.generated_at - 60000 ||
    !validSeries(body.waiting_history, false) ||
    !validSeries(body.inflight_history, false) ||
    !nonnegativeInteger(body.waiting) ||
    !nonnegativeInteger(body.inflight) ||
    (body.failovers !== undefined &&
      (!Array.isArray(body.failovers) ||
        !body.failovers.every(
          (e) =>
            isRecord(e) &&
            typeof e.route_id === 'string' &&
            typeof e.from === 'string' &&
            typeof e.to === 'string' &&
            nonnegativeInteger(e.at) &&
            typeof e.state === 'string' &&
            ['waiting', 'switching', 'succeeded', 'failed', 'canceled'].includes(e.state),
        ))) ||
    !Array.isArray(body.resources) ||
    !body.resources.every(
      (v) =>
        isRecord(v) &&
        (v.kind === 'route' || v.kind === 'backend') &&
        ['id', 'name', 'state'].every((k) => typeof v[k] === 'string') &&
        nonnegativeInteger(v.input_tokens) &&
        nonnegativeInteger(v.output_tokens) &&
        isRecord(v.history) &&
        Object.values({
          rpm: v.history.rpm,
          inflight: v.history.inflight,
          input: v.history.input_tokens,
          output: v.history.output_tokens,
          ttft: v.history.ttft_ms,
          tps: v.history.output_tps,
        }).every((series) => validSeries(series)) &&
        nonnegativeInteger(v.rpm) &&
        nonnegativeInteger(v.inflight) &&
        [v.history.output_tps_total, v.history.cache_hit_pct, v.history.sessions].every(
          (series) => series === undefined || validSeries(series),
        ) &&
        [v.slots, v.sessions].every((n) => n === undefined || nonnegativeInteger(n)) &&
        (v.cache_hit_pct == null ||
          (typeof v.cache_hit_pct === 'number' &&
            v.cache_hit_pct >= 0 &&
            v.cache_hit_pct <= 100)) &&
        [v.ttft_ms, v.output_tps, v.output_tps_total ?? null].every(
          (n) => n === null || (typeof n === 'number' && Number.isFinite(n) && n >= 0),
        ),
    )
  )
    return invalidUsageResponse();
  return body as unknown as PerformanceSnapshot;
}

export interface KeyActivity {
  id: string;
  last_active_at: number | null;
  requests: number;
  tokens: number;
}
export async function getKeyActivity(fetcher?: Fetcher): Promise<Map<string, KeyActivity>> {
  const body = await request(
    '/api/admin/v1/key-activity',
    { method: 'GET', cache: 'no-store' },
    fetcher,
  );
  if (
    !isRecord(body) ||
    !Array.isArray(body.items) ||
    !body.items.every(
      (v) =>
        isRecord(v) &&
        typeof v.id === 'string' &&
        (v.last_active_at === null || nonnegativeInteger(v.last_active_at)) &&
        nonnegativeInteger(v.requests) &&
        nonnegativeInteger(v.tokens),
    )
  )
    return invalidUsageResponse();
  return new Map((body.items as KeyActivity[]).map((v) => [v.id, v]));
}

// ---------- 运行总览「在途与排队」（0.2.7） ----------

export interface RuntimeInflightRequest {
  request_id: string;
  api_key_id: string;
  api_key_name: string;
  backend_id: string;
  started_at: number;
  elapsed_ms: number;
  priority: number;
  /** usage 观测前为派发前估算值（input_observed=false）。 */
  input_tokens: number;
  input_observed: boolean;
  /** 流式累计输出 Token；未结束时为当前读数。 */
  output_tokens: number;
  first_token_ms: number | null;
  /** 在途单流瞬时速率（毫精度）；首 Token 未到或窗口为空时为 null。 */
  output_tps_milli: number | null;
}

export interface RuntimeRouteInflight {
  logical_model_id: string;
  route_name: string;
  slots_total: number;
  slots_used: number;
  requests: RuntimeInflightRequest[];
}

export interface RuntimeQueueItem {
  position?: number;
  reason?: 'key_concurrency' | 'backend_capacity';
  estimated_start_at?: number | null;
  request_id: string;
  api_key_id: string;
  api_key_name: string;
  logical_model_id: string;
  route_name: string;
  priority: number;
  waited_ms: number;
  can_move_up: boolean;
  can_move_down: boolean;
}

export interface RuntimeInflightSnapshot {
  generated_at: number;
  routes: RuntimeRouteInflight[];
  queue: { items: RuntimeQueueItem[] };
}

export type QueueReorderDirection = 'up' | 'down';

function parseRuntimeInflightSnapshot(body: unknown): RuntimeInflightSnapshot | null {
  if (!isRecord(body) || !nonnegativeInteger(body.generated_at)) return null;
  if (!isRecord(body.queue) || !Array.isArray(body.queue.items)) return null;
  const routes: RuntimeRouteInflight[] = [];
  if (Array.isArray(body.routes)) {
    for (const route of body.routes) {
      if (
        !isRecord(route) ||
        typeof route.logical_model_id !== 'string' ||
        typeof route.route_name !== 'string' ||
        !nonnegativeInteger(route.slots_total) ||
        !nonnegativeInteger(route.slots_used) ||
        !Array.isArray(route.requests)
      )
        return null;
      const requests: RuntimeInflightRequest[] = [];
      for (const row of route.requests) {
        if (
          !isRecord(row) ||
          typeof row.request_id !== 'string' ||
          typeof row.api_key_id !== 'string' ||
          typeof row.api_key_name !== 'string' ||
          typeof row.backend_id !== 'string' ||
          !nonnegativeInteger(row.started_at) ||
          !nonnegativeInteger(row.elapsed_ms) ||
          !nonnegativeInteger(row.priority) ||
          !nonnegativeInteger(row.input_tokens) ||
          typeof row.input_observed !== 'boolean' ||
          !nonnegativeInteger(row.output_tokens) ||
          (row.first_token_ms !== null && !nonnegativeInteger(row.first_token_ms)) ||
          (row.output_tps_milli !== null && !nonnegativeInteger(row.output_tps_milli))
        )
          return null;
        requests.push(row as unknown as RuntimeInflightRequest);
      }
      routes.push({ ...(route as object), requests } as unknown as RuntimeRouteInflight);
    }
  }
  const items: RuntimeQueueItem[] = [];
  for (const item of body.queue.items) {
    if (
      !isRecord(item) ||
      typeof item.request_id !== 'string' ||
      typeof item.api_key_id !== 'string' ||
      typeof item.api_key_name !== 'string' ||
      typeof item.logical_model_id !== 'string' ||
      typeof item.route_name !== 'string' ||
      !nonnegativeInteger(item.priority) ||
      !nonnegativeInteger(item.waited_ms) ||
      (item.position !== undefined && !positiveInteger(item.position)) ||
      (item.reason !== undefined &&
        item.reason !== 'key_concurrency' &&
        item.reason !== 'backend_capacity') ||
      (item.estimated_start_at != null && !positiveInteger(item.estimated_start_at)) ||
      typeof item.can_move_up !== 'boolean' ||
      typeof item.can_move_down !== 'boolean'
    )
      return null;
    items.push(item as unknown as RuntimeQueueItem);
  }
  return { generated_at: body.generated_at, routes, queue: { items } };
}

export async function getRuntimeInflight(
  signal?: AbortSignal,
  fetcher?: Fetcher,
): Promise<RuntimeInflightSnapshot> {
  const body = await request(
    '/api/admin/v1/runtime/inflight',
    { method: 'GET', cache: 'no-store', signal },
    fetcher,
  );
  const snapshot = parseRuntimeInflightSnapshot(body);
  if (!snapshot) throw new Error('在途与排队响应无效');
  return snapshot;
}

export async function reorderQueueItem(
  requestId: string,
  direction: QueueReorderDirection,
  fetcher?: Fetcher,
): Promise<RuntimeQueueItem[]> {
  const body = await request(
    '/api/admin/v1/runtime/queue/reorder',
    {
      method: 'POST',
      headers: mutationHeaders(),
      body: JSON.stringify({ request_id: requestId, direction }),
    },
    fetcher,
  );
  const snapshot = parseRuntimeInflightSnapshot(body);
  if (!snapshot) throw new Error('队列重排响应无效');
  return snapshot.queue.items;
}

export interface PrefixSettings {
  prefix: string;
  revision: number;
}
export async function keyPrefixSettings(
  input?: PrefixSettings,
  fetcher?: Fetcher,
): Promise<PrefixSettings> {
  const body = await request(
    '/api/admin/v1/settings/api-key-prefix',
    input
      ? { method: 'PUT', headers: mutationHeaders(), body: JSON.stringify(input) }
      : { method: 'GET', cache: 'no-store' },
    fetcher,
  );
  if (
    !isRecord(body) ||
    typeof body.prefix !== 'string' ||
    !/^[a-zA-Z0-9_]{1,32}$/.test(body.prefix) ||
    !Number.isSafeInteger(body.revision)
  )
    return invalidAPIKeyResponse();
  return body as unknown as PrefixSettings;
}

export interface BillingHour {
  hour: number;
  window_days: 1 | 30 | 112;
  requests: number;
  input_tokens: number;
  output_tokens: number;
  cached_input_tokens: number;
  currency: string;
  cached_input_micros: string;
  input_micros: string;
  output_micros: string;
}

export interface BillingReport {
  from: number;
  to: number;
  requests_24h: number;
  metered_24h: number;
  succeeded_24h: number;
  hours: BillingHour[];
}

export async function getBillingInsights(key: string, signal: AbortSignal): Promise<BillingReport> {
  const body = await request(
    '/api/admin/v1/billing-insights?api_key_id=' + encodeURIComponent(key),
    { method: 'GET', cache: 'no-store', signal },
  );
  if (
    !isRecord(body) ||
    !nonnegativeInteger(body.from) ||
    !nonnegativeInteger(body.to) ||
    body.to <= body.from ||
    body.to - body.from > 112 * 86400000 ||
    ![body.requests_24h, body.succeeded_24h, body.metered_24h].every(nonnegativeInteger) ||
    !Array.isArray(body.hours) ||
    !body.hours.every(
      (row: unknown) =>
        isRecord(row) &&
        nonnegativeInteger(row.hour) &&
        row.hour % 3600000 === 0 &&
        [1, 30, 112].includes(Number(row.window_days)) &&
        typeof row.window_days === 'number' &&
        [row.requests, row.input_tokens, row.output_tokens, row.cached_input_tokens].every(
          nonnegativeInteger,
        ) &&
        typeof row.currency === 'string' &&
        /^(?:[A-Z]{3})?$/.test(row.currency) &&
        Number(row.cached_input_tokens) <= Number(row.input_tokens) &&
        [row.input_micros, row.cached_input_micros, row.output_micros].every(
          (n) => typeof n === 'string' && /^\d{1,19}$/.test(n),
        ) &&
        BigInt(String(row.cached_input_micros)) <= BigInt(String(row.input_micros)),
    )
  )
    return invalidUsageResponse();
  return body as unknown as BillingReport;
}
