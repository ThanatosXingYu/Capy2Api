export interface UserInfo {
  id: string;
  username: string;
  name?: string;
  email?: string;
  avatar_url?: string;
}

export interface CapyModelLimits {
  context: number;
  output: number;
}

export interface CapyModelPricing {
  input: number;
  output: number;
  cache_read: number;
}

export interface CapyModel {
  id: string;
  name: string;
  provider: string;
  auth?: string;
  byok?: boolean;
  efforts?: string[];
  default_effort?: string;
  limits: CapyModelLimits;
  pricing?: CapyModelPricing;
  ads?: boolean;
  optional_ads?: boolean;
  unavailable?: string;
  family?: string;
  knowledge_cutoff?: string;
}

export interface CapyDevice {
  id: string;
  machine_id?: string;
  name: string;
  hostname?: string;
  os?: string;
  arch?: string;
  connected: boolean;
  access?: string;
  agent_access?: string;
  computer_use_access?: string;
  last_connected_at?: string;
  created_at?: string;
}

export interface CapyPlan {
  plan_id: string;
  name: string;
  status: string;
  canceled_at?: string;
  expires_at?: string;
  current_period_end?: string;
}

export interface CapyBalance {
  granted_credits: number;
  used_credits: number;
  remaining_credits: number;
  plan_remaining_credits?: number;
  purchased_remaining_credits?: number;
  unlimited: boolean;
}

export interface CapyIncludedBalance {
  feature: string;
  granted: number;
  used: number;
  remaining: number;
  resets_at?: string;
}

export interface CapyBilling {
  customer: boolean;
  plans: CapyPlan[];
  balance?: CapyBalance;
  paid_allowed: boolean;
  payment_method: boolean;
  pending_invoice_url?: string;
  default_machine_size?: string;
  included?: CapyIncludedBalance[];
}

export interface CapyUsageRoute {
  route: string;
  credits: number;
}

export interface CapyUsage {
  from?: string;
  to?: string;
  by_route?: CapyUsageRoute[];
}

export interface Account {
  id: string;
  name: string;
  note: string;
  status: 'active' | 'paused' | 'error' | 'syncing' | 'banned';
  enabled: boolean;
  user: UserInfo;
  org_id?: string;
  models: CapyModel[];
  devices: CapyDevice[];
  billing?: CapyBilling;
  usage?: CapyUsage;
  request_count: number;
  input_tokens: number;
  output_tokens: number;
  created_at: string;
  updated_at: string;
  last_sync_at?: string;
  last_used_at?: string;
  last_error?: string;
  active_requests?: number;
  concurrency_limit?: number;
}

export interface APIKeyRecord {
  id: string;
  name: string;
  prefix: string;
  secret?: string;
  enabled: boolean;
  allowed_models?: string[];
  rpm_limit: number;
  concurrency_limit: number;
  created_at: string;
  expires_at?: string;
  last_used_at?: string;
  request_count: number;
  input_tokens: number;
  output_tokens: number;
  route_strategy: 'fill' | 'round_robin';
  route_bindings?: APIKeyRouteBinding[];
}

export interface APIKeyRouteBinding {
  model: string;
  account_id: string;
  account_name: string;
  account_status: string;
  account_enabled: boolean;
  updated_at: string;
}

export interface ModelRecord {
  id: string;
  alias: string;
  upstream: string;
  provider: string;
  name: string;
  context_window: number;
  output_limit: number;
  enabled: boolean;
  account_count: number;
  accounts: string[];
  responses_chat_compat: boolean;
  efforts?: string[];
  default_effort?: string;
  ads?: boolean;
  optional_ads?: boolean;
  free?: boolean;
  unavailable?: string;
  pricing?: CapyModelPricing;
}

export interface DashboardSummary {
  requests: number;
  rpm: number;
  input_tokens: number;
  output_tokens: number;
  cached_tokens: number;
  reasoning_tokens: number;
  total_tokens: number;
  cost_usd: number;
  peak_cost_usd: number;
  off_peak_cost_usd: number;
  cost_cny: number;
  success_rate: number;
  average_latency_ms: number;
  active_accounts: number;
  total_accounts: number;
  active_keys: number;
}

export interface DashboardTrend {
  start: string;
  label: string;
  requests: number;
  errors: number;
  input_tokens: number;
  output_tokens: number;
}

export interface DashboardResponse {
  range: string;
  summary: DashboardSummary;
  trend: DashboardTrend[];
  model_distribution: Array<{ model: string; requests: number; input_tokens: number; output_tokens: number }> | null;
  recent_requests: Array<{
    id: string;
    timestamp: string;
    model: string;
    account_name: string;
    key_name: string;
    status: number;
    latency_ms: number;
    first_token_latency_ms?: number;
    completion_latency_ms?: number;
    input_tokens: number;
    output_tokens: number;
    cached_tokens?: number;
    reasoning_tokens?: number;
    cost_usd?: number;
    streaming: boolean;
  }> | null;
}

export interface AccountCredentialImportResponse {
  data: Account[];
  imported: number;
  errors?: Array<{ name?: string; user_id?: string; error: string }>;
}

export interface AccountJobItem {
  email: string;
  password?: string;
  name?: string;
  note?: string;
  proxy?: string;
  status: 'pending' | 'running' | 'completed' | 'failed';
  error?: string;
  account_id?: string;
  user?: UserInfo;
  org_id?: string;
  models?: number;
  devices?: number;
}

export interface AccountJob {
  id: string;
  type: 'register' | 'import_credentials';
  status: 'running' | 'completed' | 'partial' | 'failed';
  total: number;
  completed: number;
  succeeded: number;
  failed: number;
  created_at: string;
  finished_at?: string;
  items: AccountJobItem[];
  error?: string;
}

export interface AuditRecordSummary {
  id: string;
  timestamp: string;
  method: string;
  path: string;
  model: string;
  upstream_model: string;
  account_name: string;
  key_name: string;
  status: number;
  latency_ms: number;
  first_token_latency_ms?: number;
  completion_latency_ms?: number;
  input_tokens: number;
  output_tokens: number;
  tokens_per_second?: number;
  cached_tokens?: number;
  reasoning_tokens?: number;
  outcome?: string;
  streaming: boolean;
  has_request_body: boolean;
  has_response_body: boolean;
  retry_count: number;
}

export interface AuditRequestAttempt {
  attempt: number;
  status?: number;
  latency_ms: number;
  error?: string;
  response_body?: string;
  response_headers?: Record<string, string[]>;
}

export type AuditRecordDetail = Omit<AuditRecordSummary, 'has_request_body' | 'has_response_body'> & {
  account_id?: string;
  api_key_id?: string;
  error?: string;
  request_body?: string;
  response_body?: string;
  request_headers?: Record<string, string[]>;
  response_headers?: Record<string, string[]>;
  attempts?: AuditRequestAttempt[];
};

export interface AuditListResponse {
  items: AuditRecordSummary[];
  total: number;
  page: number;
  page_size: number;
  pages: number;
}

export interface AuditCleanupResponse {
  affected: number;
  cutoff: string;
}

export interface SettingsResponse {
  listen_address: string;
  data_path: string;
  capy_api_base_url: string;
  clerk_api_base_url: string;
  capy_client_id: string;
  capy_client_surface: string;
  capy_client_features: string;
  capy_timezone: string;
  proxy_url: string;
  cloud_only: boolean;
  capy_device_id: string;
  mail_api_base_url: string;
  mail_api_key_configured: boolean;
  browser_path: string;
  browser_remote_url: string;
  device_pool_enabled: boolean;
  device_pool_size: number;
  device_image: string;
  audit_debug_enabled: boolean;
  system_prompt_enabled: boolean;
  system_prompt: string;
  default_system_prompt: string;
  request_timeout_seconds: number;
  audit_retention_days: number;
  audit_detail_retention_days: number;
  password_configured: boolean;
  loaded_at: string;
}

export interface DevicePoolContainer {
  account_id: string;
  account_name?: string;
  email?: string;
  container_id: string;
  name: string;
  image: string;
  state: string;
  status: string;
  running: boolean;
}

export interface DevicePoolStatus {
  enabled: boolean;
  size: number;
  image: string;
  docker_available: boolean;
  error?: string;
  containers: DevicePoolContainer[];
  eligible_accounts: number;
  updated_at: string;
}

export interface VersionInfo {
  current_version: string;
  latest_version?: string;
  update_available: boolean;
  repository_url?: string;
  release_url?: string;
  release_notes?: string;
  published_at?: string;
  checked_at: string;
  check_error?: string;
}

export class APIError extends Error {
  status: number;

  constructor(message: string, status: number) {
    super(message);
    this.status = status;
  }
}

export async function apiFetch<T>(path: string, init: RequestInit = {}): Promise<T> {
  const headers = new Headers(init.headers);
  headers.set('Accept', 'application/json');
  const response = await fetch(path, { ...init, headers, credentials: 'same-origin' });
  if (!response.ok) {
    let message = `请求失败 (${response.status})`;
    try {
      const body = (await response.json()) as { error?: string; message?: string };
      message = body.error || body.message || message;
    } catch {
      // Keep the status-based fallback.
    }
    if (response.status === 401 && !path.startsWith('/api/auth/')) {
      window.dispatchEvent(new Event('capy2api:unauthorized'));
    }
    throw new APIError(message, response.status);
  }
  if (response.status === 204) return undefined as T;
  return (await response.json()) as T;
}

export async function apiStream<T>(
  path: string,
  init: RequestInit,
  onEvent: (event: string, data: T) => void,
): Promise<void> {
  const headers = new Headers(init.headers);
  headers.set('Accept', 'text/event-stream');
  const response = await fetch(path, { ...init, headers, credentials: 'same-origin' });
  if (!response.ok) {
    let message = `请求失败 (${response.status})`;
    try {
      const body = (await response.json()) as { error?: string; message?: string };
      message = body.error || body.message || message;
    } catch {
      // Keep the status-based fallback.
    }
    if (response.status === 401 && !path.startsWith('/api/auth/')) {
      window.dispatchEvent(new Event('capy2api:unauthorized'));
    }
    throw new APIError(message, response.status);
  }
  if (!response.body) {
    throw new APIError('浏览器不支持流式响应', 0);
  }
  const contentType = response.headers.get('Content-Type') || '';
  if (contentType.includes('application/json')) {
    onEvent('done', (await response.json()) as T);
    return;
  }
  const reader = response.body.getReader();
  const decoder = new TextDecoder();
  let buffer = '';
  const dispatch = (block: string) => {
    let event = 'message';
    const dataLines: string[] = [];
    for (const line of block.split('\n')) {
      if (line.startsWith('event:')) event = line.slice(6).trim();
      else if (line.startsWith('data:')) dataLines.push(line.slice(5).trimStart());
    }
    if (dataLines.length === 0) return;
    let data: T;
    try {
      data = JSON.parse(dataLines.join('\n')) as T;
    } catch {
      return;
    }
    onEvent(event, data);
  };
  while (true) {
    const { value, done } = await reader.read();
    if (done) break;
    buffer += decoder.decode(value, { stream: true });
    let boundary = buffer.indexOf('\n\n');
    while (boundary !== -1) {
      const block = buffer.slice(0, boundary);
      buffer = buffer.slice(boundary + 2);
      if (block.trim()) dispatch(block);
      boundary = buffer.indexOf('\n\n');
    }
  }
  buffer += decoder.decode();
  if (buffer.trim()) dispatch(buffer);
}

export function jsonRequest(method: string, body?: unknown): RequestInit {
  return {
    method,
    headers: { 'Content-Type': 'application/json' },
    body: body === undefined ? undefined : JSON.stringify(body),
  };
}

export function errorMessage(error: unknown, fallback: string): string {
  return error instanceof Error ? error.message : fallback;
}

export function formatTokens(value: number): string {
  return new Intl.NumberFormat('zh-CN', { notation: value >= 10000 ? 'compact' : 'standard', maximumFractionDigits: 1 }).format(value || 0);
}

export function formatCredits(value?: number): string {
  if (value === undefined || value === null) return '—';
  return new Intl.NumberFormat('zh-CN', { maximumFractionDigits: 2 }).format(value);
}

export function formatDateTime(value?: string): string {
  if (!value) return '尚无记录';
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return value;
  return new Intl.DateTimeFormat('zh-CN', {
    month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit',
  }).format(date);
}
