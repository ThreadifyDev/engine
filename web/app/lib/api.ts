// API client for backend communication
import type { ProfileView } from '~/components/profiles/view/profile-view';

import { getConfig } from '../config.client';

import { browserHeaders, csrfToken, purgeLegacyToken } from './browser-session';
import { graphqlClient, type TeamRef } from './graphql';

// Patterns that indicate internal error details which should not reach users.
const INTERNAL_ERROR_PATTERNS = [
  /SQLSTATE\s+\d+/i,
  /violates\s+foreign\s+key/i,
  /syntax\s+error/i,
  /connection\s+refused/i,
  /at\s+\S+\.go:\d+/i,
  /goroutine\s+\d+/i,
  /internal\/\S+/i,
  /\/threadify-go\/\S+/i,
  /localhost:\d+/i,
  /https?:\/\/\S+/i,
  /tcp:\/\/\S+/i,
];

function sanitizeErrorMessage(raw: string): string {
  if (typeof raw !== 'string') return 'An error occurred';
  for (const pattern of INTERNAL_ERROR_PATTERNS) {
    if (pattern.test(raw)) {
      return 'An internal error occurred. Please try again or contact support.';
    }
  }
  return raw;
}

export interface ProfileViewResponse {
  data: { profile_type_id: string; definition: ProfileView | null; requests: unknown[]; revision: number; updated_at: string | null; updated_by: string };
  can_manage: boolean;
}

import type { RulebookDeprecation, RulebookImporter, RulebookSharing } from '~/components/contracts/rulebook';

export class RulebookHasImportersError extends Error {
  importers: RulebookImporter[];
  constructor(message: string, importers: RulebookImporter[]) {
    super(message);
    this.name = 'RulebookHasImportersError';
    this.importers = importers;
  }
}

export class ValidationError extends Error {
  details?: Array<{ field: string; message: string }>;

  constructor(message: string, details?: Array<{ field: string; message: string }>) {
    super(message);
    this.name = 'ValidationError';
    this.details = details;
  }
}

export interface User {
  id: string;
  company_id: string;
  company_name?: string;
  email: string;
  full_name?: string;
  job_role?: string;
  email_verified: boolean;
  onboarding_completed: boolean;
  first_instrumentation_done: boolean;
  created_at: string;
  updated_at: string;
  last_login_at?: string;
  roles?: string[];
  permissions?: string[];
  principal_type?: 'user' | 'service_account';
  team_id?: string;
  team?: { id: string; name: string; slug: string; is_default: boolean };
}

export interface CreditAccountDTO {
  id?: string;
  company_id?: string;
  billing_cycle_start?: string;
  balance_millicents?: number;
  // Registry wallets expose availability and the prepaid AI balance.
  available?: boolean;
  credit_balance_millicents?: number;
  min_balance_millicents?: number;
  max_monthly_charge_millicents: number;
  auto_topup_millicents?: number;
  monthly_charged_millicents: number;
  created_at?: string;
  updated_at?: string;
}

export interface PlanDTO {
  subscription_tier: string;
  status: string;
  billing_cycle: string;
  billing_end: string;
}

export interface UsageMeterDTO {
  bandwidth_ingress_balance: number;
  max_bandwidth_ingress: number;
  bandwidth_egress_balance: number;
  max_bandwidth_egress: number;
  max_team_seats: number;
  max_contract_limit: number;
  max_rate_limit: number;
  max_payload_bytes: number;
  hot_storage_days: number;
  cold_storage_days: number;
  support: string;
}

export interface GetCurrentPlanResponse {
  billing_source?: 'registry';
  account_id?: string;
  subscription_plan?: string;
  pending_plan?: string | null;
  pending_change?: string | null;
  status?: string;
  access_until?: string | null;
  change_at?: string | null;
  hosted_threadify?: boolean;
  contact_url?: string;
  plans?: Array<{
    id: string;
    name: string;
    monthly_price_cents: number | null;
    currency: string;
    contact_sales: boolean;
    entitlements: {
      revision: string;
      input_bandwidth_bytes: number;
      output_bandwidth_bytes: number;
      input_requests_per_second: number;
      entity_profile_limit: number;
    };
  }>;
  upgrade?: {
    available: boolean;
    target_plan?: string;
    requires_reprovision?: boolean;
    no_self_service_downgrade?: boolean;
    reason?: string;
  };
  cancel?: {
    available: boolean;
    deletion_grace_days?: number;
    reason?: string;
  };
  cancellation?: {
    status?: 'scheduled' | 'canceling' | 'canceled';
    requested_at?: string | null;
    effective_at?: string | null;
    instance_deletion_at?: string | null;
    deletion_grace_days?: number;
  } | null;
  provisioning?: {
    status: 'not_hosted' | 'unsupported' | 'failed' | 'blocked' | 'reprovisioning' | 'pending' | 'ready';
    capacity_class?: string;
    target_capacity_class?: string;
    desired_generation?: number;
    observed_generation?: number;
  };
  entitlements?: {
    revision: string;
    input_bandwidth_bytes: number;
    output_bandwidth_bytes: number;
    input_requests_per_second: number;
    entity_profile_limit: number;
  };
  plan?: PlanDTO | string | null;
  usage_meter?: UsageMeterDTO | null;
  credit_account?: CreditAccountDTO | null;
}

class ApiClient {
  // Every dashboard request goes to the connected Engine.
  private getUrl(endpoint: string): string {
    return `${getConfig().engineUrl.replace(/\/+$/, '')}/v1${endpoint}`;
  }

  private async request<T = any>(
    endpoint: string,
    options: RequestInit = {}
  ): Promise<T> {
    const url = this.getUrl(endpoint);
    purgeLegacyToken();

    const headers: Record<string, string> = {
      ...browserHeaders(),
      ...(options.headers as Record<string, string>),
    };

    // Only set default Content-Type if not already specified
    if (!headers['Content-Type']) {
      headers['Content-Type'] = 'application/json';
    }


    const response = await fetch(url, {
      ...options,
      credentials: 'include',
      headers,
    });

    // Check if response is JSON
    const contentType = response.headers.get('content-type');
    const isJson = contentType && contentType.includes('application/json');

    let data;
    try {
      if (isJson) {
        data = await response.json();
      } else {
        const text = await response.text();
        // Try to parse as JSON anyway (some servers don't set content-type correctly)
        try {
          data = JSON.parse(text);
        } catch {
          // If not JSON, wrap the text in an error object
          data = { error: text || 'An error occurred' };
        }
      }
    } catch (error) {
      throw new Error('Failed to parse server response');
    }

    if (!response.ok) {
      // Prefer 'message' field for user-friendly errors, fallback to 'error' field
      let errorMessage = sanitizeErrorMessage(data.message || data.error || 'An error occurred');

      // Cleanup internal billing error prefixes
      if (typeof errorMessage === 'string' && errorMessage.startsWith('payment required: insufficient credits: {')) {
        const jsonPart = errorMessage.split('payment required: insufficient credits: ')[1];
        try {
          const parsed = JSON.parse(jsonPart);
          if (parsed.message) errorMessage = parsed.message;
        } catch (e) {
          // Keep original if parsing fails
        }
      }

      // Handle invalid token by logging out (only for authenticated requests)
      // Don't redirect on login failures (which also return 401)
      const hasAuthHeader = !endpoint.startsWith('/auth/');
      if ((errorMessage === 'Invalid token' || response.status === 401) && hasAuthHeader) {
        if (typeof window !== 'undefined') {
          localStorage.removeItem('auth_token');
          localStorage.removeItem('user');
          window.location.href = '/login';
        }
      }

      if (response.status === 409 && data.error === 'rulebook_has_importers' && Array.isArray(data.importers)) {
        throw new RulebookHasImportersError(errorMessage, data.importers as RulebookImporter[]);
      }

      // If we have validation details, throw ValidationError
      const errorDetails = data.details || data.errors;
      if (errorDetails && Array.isArray(errorDetails)) {
        throw new ValidationError(errorMessage, errorDetails);
      }

      throw new Error(errorMessage);
    }

    return data;
  }

  private async browserAuth<T>(path: string, options: RequestInit = {}): Promise<T> {
    purgeLegacyToken();
    const response = await fetch(`${getConfig().engineUrl.replace(/\/+$/, '')}/auth/${path}`, {
      ...options, credentials: 'include',
      headers: { 'Content-Type': 'application/json', ...browserHeaders(), ...options.headers },
    });
    const body = await response.json();
    if (!response.ok) throw new Error(body.error || 'Sign-in failed');
    return body;
  }

  async session(): Promise<{ authenticated: boolean; subject_kind?: string; user?: User }> {
    const session = await this.browserAuth<{ authenticated: boolean; subject_kind?: string; user?: User }>('session');
    if (session.user) this.setUser(session.user);
    else if (typeof window !== 'undefined') localStorage.removeItem('user');
    return session;
  }

  getOTelOperations(team?: string): Promise<OTelTeamOperationsResponse> {
    return graphqlClient.readDocument(
      'query OTelOperations($team: String) { otelOperations(team: $team) }',
      'otelOperations',
      team ? { team } : {},
    );
  }

  saveOTelOperations(payload: {
    team?: string;
    revision: string;
    rows: OTelOperationRule[];
    advanced: OTelAdvancedPatterns;
  }): Promise<OTelTeamOperationsResponse> {
    return this.request('/engine/otel-operations', {
      method: 'PUT',
      body: JSON.stringify(payload),
    });
  }

  previewOTelOperations(payload: {
    team?: string;
    rows: OTelOperationRule[];
    advanced: OTelAdvancedPatterns;
    sample_spans?: string[];
  }): Promise<OTelPreviewResponse> {
    return this.request('/engine/otel-operations/preview', {
      method: 'POST',
      body: JSON.stringify(payload),
    });
  }

  getEngineSettings(): Promise<EngineSettings> {
    return graphqlClient.readDocument('query EngineSettings { engineSettings }', 'engineSettings');
  }

  getThreadifySoftware(): Promise<ThreadifySoftwareState> {
    return this.request('/engine/software-update');
  }

  upgradeThreadifySoftware(expectedGeneration: number, targetImage: string, idempotencyKey: string): Promise<ThreadifySoftwareState> {
    return this.request('/engine/software-update', {
      method: 'POST',
      headers: { 'Idempotency-Key': idempotencyKey },
      body: JSON.stringify({ expected_generation: expectedGeneration, target_image: targetImage }),
    });
  }

  saveEnginePublicURL(public_url: string): Promise<EngineSettings> {
    return this.request('/engine/settings', { method: 'PUT', body: JSON.stringify({ public_url }) });
  }

  resetEnginePublicURL(): Promise<EngineSettings> {
    return this.request('/engine/settings', { method: 'DELETE' });
  }

  saveEngineThreadRetention(thread_retention_days: number): Promise<EngineSettings> {
    return this.request('/engine/settings/retention', { method: 'PUT', body: JSON.stringify({ thread_retention_days }) });
  }

  getAISettings(): Promise<AISettings> {
    return graphqlClient.readDocument('query AISettings { aiSettings }', 'aiSettings');
  }

  saveAISettings(update: AISettingsUpdate): Promise<AISettings> {
    return this.request('/engine/settings/ai', { method: 'PUT', body: JSON.stringify(update) });
  }

  resetAISettings(): Promise<AISettings> {
    return this.request('/engine/settings/ai', { method: 'DELETE' });
  }

  testAIConnection(candidate?: AISettingsUpdate): Promise<AITestConnectionResult> {
    return this.request('/engine/settings/ai/test', { method: 'POST', body: JSON.stringify(candidate ?? {}) });
  }

  approveCLILogin(transaction_id: string, browser_token: string): Promise<{ status: string }> {
    return this.browserAuth('cli/approve', { method: 'POST', body: JSON.stringify({ transaction_id, browser_token }) });
  }

  async exchangeAPIKey(apiKey: string): Promise<void> {
    await this.browserAuth('api-key/exchange', { method: 'POST', body: JSON.stringify({ api_key: apiKey }) });
    await this.session();
  }

  startManagedLogin(): Promise<{ transaction_id: string; poll_token: string; verification_url: string; expires_at: string }> {
    return this.browserAuth('managed/start', { method: 'POST', body: '{}' });
  }

  pollManagedLogin(transaction_id: string, poll_token: string, signal: AbortSignal): Promise<{ status: string }> {
    return this.browserAuth('managed/poll', { method: 'POST', body: JSON.stringify({ transaction_id, poll_token }), signal });
  }

  async logout(): Promise<void> {
    const result = await this.browserAuth<{ logout_url?: string }>('logout', { method: 'POST', body: '{}' });
    localStorage.removeItem('user');
    purgeLegacyToken();
    window.location.assign(result.logout_url || '/login');
  }

  getStoredUser(): User | null {
    if (typeof window === 'undefined') return null;
    const userStr = localStorage.getItem('user');
    return userStr ? JSON.parse(userStr) : null;
  }

  isAuthenticated(): boolean {
    // This only controls rendering; the Engine verifies session authority on every request.
    return !!csrfToken();
  }

  setUser(user: User) {
    if (typeof window !== 'undefined') {
      localStorage.setItem('user', JSON.stringify(user));
    }
  }

  async updateProfile(data: {
    full_name: string;
    job_role: string;
    industry: string;
    company_size: string;
    use_case: string;
    company_name?: string;
    thread_retention_days?: number;
  }): Promise<{ message: string; user: User }> {
    return this.request('/user/profile', {
      method: 'POST',
      body: JSON.stringify(data),
    });
  }

  async markInstrumentationDone(): Promise<{ message: string; user: User }> {
    return this.request('/user/mark-instrumentation-done', {
      method: 'POST',
    });
  }

  async getUserProfile(minimal?: boolean): Promise<{ user: User; company: any }> {
    return graphqlClient.readDocument('query UserProfile($minimal: Boolean) { userProfile(minimal: $minimal) }', 'userProfile', { minimal: !!minimal });
  }

  async listEngineUsers(): Promise<{ users: EngineUser[]; can_manage: boolean; login_url: string }> {
    return graphqlClient.readDocument('query EngineUsers { engineUsers }', 'engineUsers');
  }

  async inviteEngineUser(
    data:
      | { email: string; full_name: string; roles: string[]; team_id?: string }
      | { email: string; full_name: string; role: string; team_id?: string },
  ): Promise<{ user: EngineUser; created: boolean; login_url: string }> {
    return this.request('/users', { method: 'POST', body: JSON.stringify(data) });
  }

  async updateEngineUser(
    id: string,
    data: { full_name?: string; roles?: string[]; role?: string; status?: EngineUser['status'] },
  ): Promise<{ user: EngineUser }> {
    return this.request(`/users/${encodeURIComponent(id)}`, { method: 'PATCH', body: JSON.stringify(data) });
  }

  async deleteThreads(body: DeleteThreadsRequest): Promise<DeleteThreadsResponse> {
    return this.post('/threads/delete', body);
  }

  async endThread(
    threadId: string,
    body?: { status?: 'cancelled' | 'completed'; reason?: string },
  ): Promise<{ threadId: string; status: string }> {
    return this.post(`/threads/${encodeURIComponent(threadId)}/end`, body ?? {});
  }

  async deleteContract(id: string): Promise<any> {
    return this.request(`/contracts/${id}`, {
      method: 'DELETE',
    });
  }

  /** Upload a rulebook as a new draft version, the same way `threadify rule sync` does. */
  async syncRulebook(body: { source: string; compiled: string; origin: string; team?: string }): Promise<unknown> {
    return this.request('/rulebooks/sync', { method: 'POST', body: JSON.stringify(body) });
  }

  /** Move a version to testing, live or archived. */
  async setRulebookVersionStatus(name: string, version: number, status: string): Promise<unknown> {
    return this.request(`/rulebooks/${encodeURIComponent(name)}/versions/${version}/status`, {
      method: 'POST',
      body: JSON.stringify({ status }),
    });
  }

  /** Update a rulebook's sharing mode (private, teams, or engine). */
  async updateRulebookSharing(
    name: string,
    body: { sharing: RulebookSharing; teams?: string[] },
  ): Promise<{ sharing: RulebookSharing; sharedTeams: string[]; affectedImporters: RulebookImporter[] }> {
    return this.request(`/rulebooks/${encodeURIComponent(name)}/sharing`, {
      method: 'PUT',
      body: JSON.stringify(body),
    });
  }

  /** Mark a rulebook deprecated with a notice message and optional YYYY-MM-DD date. */
  async setRulebookDeprecation(
    name: string,
    body: { message: string; date?: string },
  ): Promise<{ deprecation: RulebookDeprecation }> {
    return this.request(`/rulebooks/${encodeURIComponent(name)}/deprecation`, {
      method: 'PUT',
      body: JSON.stringify(body),
    });
  }

  /** Remove a rulebook's deprecation notice. */
  async clearRulebookDeprecation(name: string): Promise<{ deprecation: null }> {
    return this.request(`/rulebooks/${encodeURIComponent(name)}/deprecation`, {
      method: 'DELETE',
    });
  }

  // Service Account Management
  async createServiceAccount(data: { name: string; description?: string; role: string; team_id?: string }): Promise<any> {
    return this.request('/service-accounts', {
      method: 'POST',
      body: JSON.stringify(data),
    });
  }

  async listServiceAccounts(): Promise<any> {
    return graphqlClient.readDocument('query ServiceAccounts { serviceAccounts }', 'serviceAccounts');
  }

  async updateServiceAccount(id: string, data: { name?: string; description?: string; is_active?: boolean; team_id?: string }): Promise<any> {
    const {service_accounts: accounts = []} = await this.listServiceAccounts();
    const current = accounts.find((account: { id: string }) => account.id === id);
    if (!current) throw new Error('Service account not found');
    const updated = {
      name: current.name,
      description: current.description || '',
      is_active: current.is_active,
      ...(current.team_id ? { team_id: current.team_id } : {}),
      ...data,
    };

    return this.request(`/service-accounts/${id}`, {
      method: 'PUT',
      body: JSON.stringify(updated),
    });
  }

  async deleteServiceAccount(id: string): Promise<any> {
    return this.request(`/service-accounts/${id}`, {
      method: 'DELETE',
    });
  }

  // Fetch roles by level (app_level or api_level)
  async getRolesByLevel(level: string): Promise<any> {
    return graphqlClient.readDocument('query Roles($level: String!) { roles(level: $level) }', 'roles', { level });
  }

  private async post<T>(endpoint: string, data: unknown): Promise<T> {
    return this.request(endpoint, {
      method: 'POST',
      body: JSON.stringify(data),
    });
  }

  private async delete<T>(endpoint: string): Promise<T> {
    return this.request(endpoint, {
      method: 'DELETE',
    });
  }

  // API Key Management
  async createAPIKey(data: {
    name: string;
    expires_in?: number;
    expires_at?: string;
    service_account_id?: string;
    create_service_account?: boolean;
    service_account_role?: string;
    team_id?: string;
  }): Promise<{
    key: string;
    key_prefix: string;
    api_key: {
      id: string;
      name: string;
      key_prefix: string;
      created_at: string;
      expires_at?: string;
    };
  }> {
    return this.post('/api-keys', data);
  }

  async listAPIKeys(): Promise<{
    api_keys: Array<{
      id: string;
      name: string;
      key_prefix: string;
      last_used_at?: string;
      expires_at?: string;
      created_at: string;
    }>;
  }> {
    return graphqlClient.readDocument('query APIKeys { apiKeys }', 'apiKeys');
  }

  async revokeAPIKey(keyId: string): Promise<{ message: string }> {
    return this.delete(`/api-keys/${keyId}`);
  }

  async getCodeSamples(codeType: string): Promise<{ code_type: string; samples: Record<string, string> }> {
    const result = await graphqlClient.readDocument<{code_type: string; samples: Record<string,string>}>(
      'query CodeSamples($codeType: String) { codeSamples(codeType: $codeType) }', 'codeSamples', { codeType });
    return {...result, samples: Object.fromEntries(Object.entries(result.samples).map(([language, sample]) => [language, sample.replaceAll('YOUR_ENGINE_URL', getConfig().engineUrl)]))};
  }

  async getBillingInfo(): Promise<GetCurrentPlanResponse> {
    return graphqlClient.readDocument('query BillingPlan { billingPlan }', 'billingPlan');
  }

  async createCheckoutSession(amountMillicents: number): Promise<{ url: string }> {
    return this.post('/billing/checkout', {
      amount_millicents: amountMillicents,
    });
  }

  async createPlanUpgrade(): Promise<{ url: string }> {
    return this.post('/billing/plan/upgrade', {
      plan: 'scale-up',
      acknowledge_reprovision: true,
      acknowledge_no_downgrade: true,
    });
  }

  async cancelPlan(): Promise<{
    status?: string;
    effective_at?: string | null;
    instance_deletion_at?: string | null;
    deletion_grace_days?: number;
  }> {
    return this.post('/billing/plan/cancel', {
      acknowledge_instance_deletion: true,
    });
  }

  async syncPlan(): Promise<{ status: string }> {
    return this.post('/billing/plan/sync', {});
  }

  async syncCredits(): Promise<{ status: string; applied_topups: number; balance_millicents: number }> {
    return this.post('/billing/credits/sync', {});
  }

  async updateMonthlyLimit(maxMonthlyMillicents: number): Promise<{ status: string }> {
    return this.request('/billing/spending-limit', {
      method: 'PUT',
      body: JSON.stringify({
        max_monthly_millicents: maxMonthlyMillicents,
      }),
    });
  }

  getProfileView(typeId: string): Promise<ProfileViewResponse> {
    return graphqlClient.readDocument('query EntityProfileView($typeId: ID!) { entityProfileView(typeId: $typeId) }', 'entityProfileView', { typeId });
  }

  // --- Entity Profile Management ---
  async listEntityProfileTypes(): Promise<any> {
    return graphqlClient.readDocument('query EntityProfileTypeDefinitions { entityProfileTypeDefinitions }', 'entityProfileTypeDefinitions');
  }

  async archiveEntityProfileType(slug: string): Promise<any> {
    return this.delete(`/entity-profile-types/${encodeURIComponent(slug)}`);
  }

  // --- Teams Management ---
  async createTeam(data: { name: string; slug?: string; description?: string }): Promise<TeamRecord> {
    return this.request('/teams', { method: 'POST', body: JSON.stringify(data) });
  }

  async updateTeam(id: string, data: { name: string; slug?: string; description?: string }): Promise<TeamRecord> {
    return this.request(`/teams/${encodeURIComponent(id)}`, { method: 'PUT', body: JSON.stringify(data) });
  }

  async deleteTeam(id: string, moveTo?: string): Promise<{ deleted: boolean }> {
    return this.request(`/teams/${encodeURIComponent(id)}`, {
      method: 'DELETE',
      body: JSON.stringify(moveTo ? { moveTo } : {}),
    });
  }

  async moveUserTeam(userId: string, teamId: string): Promise<{ updated: boolean }> {
    return this.request(`/users/${encodeURIComponent(userId)}/team`, {
      method: 'PUT',
      body: JSON.stringify({ teamId }),
    });
  }

  async moveRulebookTeam(name: string, teamId: string, moveThreads = false): Promise<{ updated: boolean }> {
    return this.request(`/rulebooks/${encodeURIComponent(name)}/team`, {
      method: 'PUT',
      body: JSON.stringify({ teamId, moveThreads }),
    });
  }

  async moveEntityProfileTypeTeam(idOrSlug: string, teamId: string): Promise<{ updated: boolean }> {
    return this.request(`/entity-profile-types/${encodeURIComponent(idOrSlug)}/team`, {
      method: 'PUT',
      body: JSON.stringify({ teamId }),
    });
  }

  async createThreadInvite(
    threadId: string,
    data: { role?: string; accessLevel?: 'participant' | 'observer' | 'external'; expiresIn?: string },
  ): Promise<ThreadInviteResponse> {
    return this.request(`/threads/${encodeURIComponent(threadId)}/invites`, {
      method: 'POST',
      body: JSON.stringify(data),
    });
  }

  // --- Fused Connector ---
  getFusedConnectorStatus(team?: string): Promise<FusedConnectionStatus> {
    return graphqlClient.readDocument(
      'query FusedConnector($team: String) { fusedConnector(team: $team) }',
      'fusedConnector',
      { team: team || null },
    );
  }

  getFusedEventMappings(team?: string): Promise<{ team: FusedTeamRef; items: FusedEventMapping[] }> {
    return graphqlClient.readDocument(
      'query FusedEventMappings($team: String) { fusedEventMappings(team: $team) }',
      'fusedEventMappings',
      { team: team || null },
    );
  }

  startFusedOAuth(data: {
    team?: string;
    engineUrl: string;
    clientId?: string;
    clientSecret?: string;
    redirectUri?: string;
    scopes?: string[];
  }): Promise<{ authorizeUrl: string; state: string; redirectUri: string; team: FusedTeamRef }> {
    return this.request('/connectors/fused/oauth/start', {
      method: 'POST',
      body: JSON.stringify(data),
    });
  }

  exchangeFusedOAuth(data: { code: string; state: string }): Promise<{
    status: FusedConnectionStatus;
    apps: FusedAppFamilyItem[];
  }> {
    return this.request('/connectors/fused/oauth/exchange', {
      method: 'POST',
      body: JSON.stringify(data),
    });
  }

  listFusedApps(team?: string): Promise<{ items: FusedAppFamilyItem[] }> {
    const q = team ? `?team=${encodeURIComponent(team)}` : '';
    return this.request(`/connectors/fused/apps${q}`, { method: 'GET' });
  }

  listFusedAppVersions(appFamilyId: string, team?: string): Promise<{ items: FusedAppVersionItem[] }> {
    const params = new URLSearchParams({ appFamilyId });
    if (team) params.set('team', team);
    return this.request(`/connectors/fused/versions?${params.toString()}`, { method: 'GET' });
  }

  selectFusedApp(data: {
    team?: string;
    appFamilyId: string;
    appName?: string;
    activeVersionId: string;
    activeVersionLabel?: string;
    grpcUrl?: string;
    webhooksEnabled?: boolean;
    mintNewToken?: boolean;
  }): Promise<FusedConnectionStatus> {
    return this.request('/connectors/fused/select-app', {
      method: 'POST',
      body: JSON.stringify(data),
    });
  }

  saveFusedDirectConnection(data: {
    team?: string;
    engineUrl: string;
    grpcUrl?: string;
    appFamilyId?: string;
    appName?: string;
    activeVersionId: string;
    activeVersionLabel?: string;
    executionToken?: string;
    webhooksEnabled?: boolean;
    regenerateWebhookSecret?: boolean;
  }): Promise<FusedConnectionStatus> {
    return this.request('/connectors/fused', {
      method: 'POST',
      body: JSON.stringify(data),
    });
  }

  switchFusedActiveVersion(data: {
    team?: string;
    activeVersionId: string;
    activeVersionLabel?: string;
  }): Promise<FusedConnectionStatus> {
    return this.request('/connectors/fused/switch-version', {
      method: 'POST',
      body: JSON.stringify(data),
    });
  }

  testFusedConnection(team?: string): Promise<{ ok: boolean; error?: string; status: FusedConnectionStatus }> {
    return this.request('/connectors/fused/test', {
      method: 'POST',
      body: JSON.stringify(team ? { team } : {}),
    });
  }

  disconnectFused(team?: string): Promise<{ disconnected: boolean }> {
    return this.request('/connectors/fused', {
      method: 'DELETE',
      body: JSON.stringify(team ? { team } : {}),
    });
  }

  listWebhookHandlers(team?: string): Promise<{ items: FusedWebhookHandlerSummary[]; totalCount: number }> {
    const q = team ? `?team=${encodeURIComponent(team)}` : '';
    return this.request(`/webhooks${q}`, { method: 'GET' });
  }

  getWebhookEventTypes(team?: string): Promise<{
    connected: boolean;
    sources: string[];
    events: string[];
    types: string;
  }> {
    const q = team ? `?team=${encodeURIComponent(team)}` : '';
    return this.request(`/webhooks/types${q}`, { method: 'GET' });
  }

  setWebhookHandlerEnabled(data: {
    name: string;
    enabled: boolean;
    team?: string;
  }): Promise<{ handler: FusedWebhookHandlerSummary }> {
    return this.request(`/webhooks/${encodeURIComponent(data.name)}`, {
      method: 'PATCH',
      body: JSON.stringify({ team: data.team, enabled: data.enabled }),
    });
  }

  upsertFusedEventMappings(data: {
    team?: string;
    mappings: Array<{
      id?: string;
      name?: string;
      service: string;
      event: string;
      contract: string;
      step: string;
      threadRefKey?: string;
      threadKeyPath?: string;
      refs?: Record<string, string>;
      context?: Record<string, string>;
      status?: string;
      enabled?: boolean;
    }>;
  }): Promise<{ team: FusedTeamRef; items: FusedEventMapping[] }> {
    return this.request('/connectors/fused/mappings', {
      method: 'POST',
      body: JSON.stringify({
        team: data.team,
        replaceAll: false,
        mappings: data.mappings,
      }),
    });
  }

  upsertFusedEventMapping(data: {
    team?: string;
    mapping: {
      id?: string;
      name?: string;
      service: string;
      event: string;
      contract: string;
      step: string;
      threadRefKey?: string;
      threadKeyPath?: string;
      refs?: Record<string, string>;
      context?: Record<string, string>;
      status?: string;
      enabled?: boolean;
    };
  }): Promise<{ team: FusedTeamRef; items: FusedEventMapping[] }> {
    return this.upsertFusedEventMappings({ team: data.team, mappings: [data.mapping] });
  }

  deleteFusedEventMapping(id: string, team?: string): Promise<{ team: FusedTeamRef; items: FusedEventMapping[] }> {
    const q = team ? `?team=${encodeURIComponent(team)}` : '';
    return this.request(`/connectors/fused/mappings/${encodeURIComponent(id)}${q}`, {
      method: 'DELETE',
    });
  }
}

export interface CustomMetricFilter {
  key: string;
  value: string;
}

export interface CustomMetricDefinition {
  name: string;
  target?: 'thread' | 'step';
  step_name?: string;
  operation: 'COUNT' | 'RATE' | 'AVG' | 'SUM' | 'MIN' | 'MAX';
  field: string;
  filters?: CustomMetricFilter[];
  group_by?: string;
  granularity?: string;
  visualisation?: string;
}

export interface EntityTypeMetric {
  id?: string;
  template_id?: string;
  name?: string;
  parameters?: Record<string, any>;
  custom_definition?: CustomMetricDefinition;
}

export interface TeamRecord {
  id: string;
  company_id: string;
  name: string;
  slug: string;
  description?: string;
  is_default: boolean;
  deleted_at?: string | null;
}

export interface ThreadInviteResponse {
  action: string;
  status: string;
  threadToken: string;
  role: string;
  accessLevel: string;
  expiresAt: number;
  message: string;
}

export interface EntityProfileType {
  id: string;
  company_id: string;
  name: string;
  slug: string;
  type: string[];
  description: string;
  team_id?: string;
  team?: TeamRef;
  created_at: string;
  updated_at: string;
  metrics?: EntityTypeMetric[];
}

export interface EntityProfileMetrics {
  entityProfileId: string;
  totalDeliveries: number;
  completedSuccessfully: number;
  validationViolations: number;
  deliveryHealthScore: number | null;
  prevDeliveryHealthScore: number | null;
  healthTrendSlope: number | null;
  averageDeliveryTimeMs: number;
  lastCalculatedAt: string;
}

export interface EntityProfile {
  id: string;
  refKey: string;
  companyId: string;
  profileTypeId: string;
  profileType?: { name: string; type: string[]; description?: string; metricsConfig?: Array<{ id?: string; name?: string; templateId?: string; parameters?: Record<string, unknown>; customDefinition?: { name: string; operation: CustomMetricDefinition['operation']; field: string; groupBy?: string } }> };
  name: string;
  createdAt: string;
  lastActiveAt: string;
  metrics: EntityProfileMetrics;
}

export const api = new ApiClient();

export interface EngineSettings {
  public_url: string;
  config_public_url: string;
  source: 'config' | 'ui' | 'unset';
  can_manage: boolean;
  thread_retention_days: number;
  endpoints: Record<string, string>;
}

export interface ThreadifySoftwareState {
  available: boolean;
  hosted: boolean;
  current_image?: string;
  desired_image?: string;
  target_image?: string;
  desired_generation?: number;
  observed_generation?: number;
  status?: string;
  message?: string;
  update_available: boolean;
  reason: string;
}

export interface AITLSCertSummary {
  subject?: string;
  issuer?: string;
  not_after?: string;
  sha256?: string;
}

export interface AISettings {
  enabled: boolean;
  source: 'ui' | 'config' | 'unset';
  agent_mode: 'local' | 'external' | 'none';
  auth: 'custom' | 'threadify_license';
  base_url: string;
  model: string;
  has_api_key: boolean;
  api_key_env?: string;
  tls: {
    has_ca_cert: boolean;
    has_client_cert: boolean;
    has_client_key: boolean;
    mtls_configured: boolean;
    using_files?: boolean;
    ca_cert?: AITLSCertSummary;
    client_cert?: AITLSCertSummary;
  };
  config_default: {
    configured: boolean;
    auth: 'custom' | 'threadify_license';
    base_url?: string;
    model?: string;
    has_api_key: boolean;
    mtls_configured: boolean;
  };
  can_manage: boolean;
  updated_at?: string;
}

export interface AISettingsUpdate {
  enabled?: boolean;
  auth?: 'custom' | 'threadify_license';
  base_url?: string;
  model?: string;
  api_key?: string;
  clear_api_key?: boolean;
  ca_cert_pem?: string;
  clear_ca_cert?: boolean;
  client_cert_pem?: string;
  client_key_pem?: string;
  clear_client_tls?: boolean;
}

export interface AITestConnectionResult {
  ok: boolean;
  code?: string;
  status_code?: number;
  latency_ms: number;
  auth: string;
  mtls: boolean;
  model?: string;
  model_found?: boolean;
  message: string;
}

export interface EngineUser {
  id: string;
  email: string;
  full_name: string;
  status: 'invited' | 'active' | 'suspended' | 'archived';
  roles: string[];
  team_id?: string;
}

export interface DeleteThreadsFilter {
  actor?: string;
  contractName?: string;
  contractVersion?: number;
  status?: string;
  tags?: string[];
  refs?: Record<string, string>;
  refKey?: string;
  refValue?: string;
  startedAfter?: string;
  startedBefore?: string;
  completedAfter?: string;
  completedBefore?: string;
  team?: string;
}

export interface DeleteThreadsRequest {
  ids?: string[];
  filter?: DeleteThreadsFilter;
  includeRunning?: boolean;
  dryRun?: boolean;
}

export interface DeleteThreadsResponse {
  matched: number;
  running?: number;
  deleted: number;
  deletedRunning: number;
  skippedRunning: number;
  remaining: number;
}

export interface OTelOperationRule {
  service: string;
  operation: string;
  ticked: boolean;
  step_name?: string;
  thread_key_attribute?: string;
}

export interface OTelAdvancedPatterns {
  include: string[];
  exclude: string[];
}

export interface OTelAttributeStat {
  name: string;
  count: number;
  percent: number;
}

export interface OTelRulebookRef {
  id: string;
  name: string;
}

export interface OTelUnproducedStep {
  step_name: string;
  rulebooks: OTelRulebookRef[];
}

export interface OTelOperationView {
  service: string;
  operation: string;
  ticked: boolean;
  explicit: boolean;
  marked: boolean;
  default_step_name: string;
  step_name?: string;
  thread_key_attribute?: string;
  span_count: number;
  trace_count: number;
  last_seen_at?: string;
  first_seen_at?: string;
  attributes: OTelAttributeStat[];
  used_by_rulebooks: OTelRulebookRef[];
  matched_by_advanced?: string;
}

export interface OTelTeamOperationsResponse {
  team_id: string;
  team_name?: string;
  team_slug?: string;
  revision: string;
  updated_at?: string;
  can_manage: boolean;
  window_hours: number;
  operations: OTelOperationView[];
  advanced: OTelAdvancedPatterns;
  unproduced_rulebook_steps: OTelUnproducedStep[];
  estimated_threads_per_day: number;
  estimated_spans_per_day: number;
}

export interface OTelPreviewSpan {
  name: string;
  drop: boolean;
  pattern?: string;
  drop_pattern?: string;
}

export interface OTelPreviewResponse {
  estimated_threads_per_day: number;
  estimated_spans_per_day: number;
  ticked_operations: number;
  total_operations: number;
  unproduced_rulebook_steps: OTelUnproducedStep[];
  sample_results?: OTelPreviewSpan[];
}
export interface FusedTeamRef {
  id: string;
  name: string;
  slug: string;
  isDefault: boolean;
}

export interface FusedOperationSummary {
  name: string;
  kind: 'physical' | 'unified' | string;
  summary?: string;
  description?: string;
  inputFields?: string[];
}

export interface FusedAppServiceSummary {
  serviceId?: string;
  service: string;
  serviceName?: string;
  endpointCount: number;
  webhookCount: number;
  webhookSelectAll?: boolean;
  webhooks: string[];
}

export interface FusedDiscoveredWebhook {
  serviceId?: string;
  service: string;
  serviceName?: string;
  event: string;
  selectAll?: boolean;
}

export interface FusedWebhookHandlerSummary {
  id: string;
  name: string;
  description?: string;
  teamSlug?: string;
  enabled: boolean;
  latestVersion: number;
  liveVersion?: number | null;
  events: string[];
  declaredSteps?: string[];
}

export interface FusedConnectionStatus {
  connected: boolean;
  can_manage: boolean;
  team: FusedTeamRef;
  id?: string;
  engineUrl?: string;
  grpcUrl?: string;
  appFamilyId?: string;
  appName?: string;
  activeVersionId?: string;
  activeVersionLabel?: string;
  hasExecutionToken: boolean;
  executionTokenPreview?: string;
  oauthLinked: boolean;
  oauthClientId?: string;
  webhooksEnabled: boolean;
  hasWebhookSecret: boolean;
  webhookEndpointUrl?: string;
  operations: FusedOperationSummary[];
  operationCount: number;
  services?: FusedAppServiceSummary[];
  webhooks?: FusedDiscoveredWebhook[];
  webhookCount?: number;
  webhookHandlers?: FusedWebhookHandlerSummary[];
  webhookHandlersCount?: number;
  eventMappingsCount: number;
  lastHealthStatus?: string;
  lastHealthError?: string;
  lastHealthCheckedAt?: string;
  updatedAt?: string;
  generatedWebhookSecret?: string;
}

export interface FusedAppFamilyItem {
  app_family_id: string;
  name: string;
  kind: string;
  delivery_mode?: string;
  target_language?: string;
  version_count: number;
  latest_version?: string;
  latest_version_id?: string;
  latest_status?: string;
}

export interface FusedAppVersionItem {
  app_family_id: string;
  app_id: string;
  name: string;
  version: string;
  kind: string;
  delivery_mode?: string;
  status: string;
  created_at: string;
}

export interface FusedEventMapping {
  id: string;
  name: string;
  service: string;
  event: string;
  contract: string;
  step: string;
  threadRefKey?: string;
  threadKeyPath?: string;
  refs?: Record<string, string>;
  context?: Record<string, string>;
  status: string;
  enabled: boolean;
}
