import { browserHeaders, purgeLegacyToken } from './browser-session';
// GraphQL client connecting directly to the configured Threadify engine.
import { getConfig } from '../config.client';
import type { RulebookResults } from '../components/rulebooks/results';
import type { RulebookDeprecation, RulebookImport, RulebookImporter, RulebookReach, RulebookSharing, RulebookVersion, RulebookVersionsInfo } from '../components/rulebooks/rulebook';
import type { Decision, DraftResult, PathsResult, ThreadSelectors } from '../components/rulebooks/generate';

const GRAPHQL_ENDPOINT = '/graphql';

const TEAM_REF_FIELDS = 'id name slug isDefault deleted';
const NEXT_FIELDS = 'steps mode reason rule rulebook setAt';
// Rulebook reads, shared with the CLI and the agent. Writes go through the REST API.
const RULEBOOK_DEPRECATION_FIELDS = 'message date deprecatedAt deprecatedBy';
const RULEBOOK_FIELDS = `id name description latestVersion liveVersion isOwner team { ${TEAM_REF_FIELDS} } sharing sharedWith { ${TEAM_REF_FIELDS} } deprecation { ${RULEBOOK_DEPRECATION_FIELDS} } deprecatedImports { name version deprecation { ${RULEBOOK_DEPRECATION_FIELDS} } } unsharedImports { name version } createdAt updatedAt`;
const RULEBOOK_VERSION_FIELDS = `id version name status origin gitCommit source compiled sourceFormat contentHash
  createdAt createdBy publishedAt publishedBy imports { name version }
  rules { name description severity on before after { steps stepStatus wait waitMs } }`;
const RULEBOOK_IMPORTER_FIELDS = `name version status pinnedVersion team { ${TEAM_REF_FIELDS} }`;
const RULEBOOK_REACH_FIELDS = `followingLatest { ${RULEBOOK_IMPORTER_FIELDS} } pinned { ${RULEBOOK_IMPORTER_FIELDS} } hiddenImporters`;

export interface TeamRef {
  id: string;
  name: string;
  slug: string;
  isDefault: boolean;
  deleted: boolean;
}

export interface TeamMember {
  id: string;
  email: string;
  fullName?: string;
  status: string;
  roles: string[];
}

export interface TeamServiceAccount {
  id: string;
  name: string;
  description?: string;
  isActive: boolean;
}

export interface TeamInfo {
  id: string;
  name: string;
  slug: string;
  description?: string;
  isDefault: boolean;
  deleted: boolean;
  deletedAt?: string;
  members?: TeamMember[];
  serviceAccounts?: TeamServiceAccount[];
  rulebooks?: RulebookSummary[];
  profileTypes?: Array<{ id: string; name: string; type: string[]; description?: string }>;
}

/** A rulebook as the rulebook queries return it. */
export type RulebookSummary = {
  id: string;
  name: string;
  description?: string;
  latestVersion: number;
  liveVersion?: number;
  isOwner?: boolean;
  team?: TeamRef;
  sharing?: RulebookSharing;
  sharedWith?: TeamRef[];
  deprecation?: RulebookDeprecation;
  deprecatedImports?: RulebookImport[];
  unsharedImports?: RulebookImport[];
  createdAt?: string;
  updatedAt?: string;
};

/** Which rulebook: by id (the dashboard's links) or by name (imports, the CLI). */
export type RulebookRef = { id?: string; name?: string };

type GraphRulebookVersion = Omit<RulebookVersion, 'rulebookName' | 'content' | 'graph'> & {
  name?: string;
  compiled?: string;
  rules?: NonNullable<RulebookVersion['graph']>['rules'];
};

/** The views read a version's compiled code as `content` and its rules from `graph`. */
export function toRulebookVersion(v: GraphRulebookVersion): RulebookVersion {
  const { name, compiled, rules, ...rest } = v;
  return { ...rest, rulebookName: name, content: compiled, graph: { format: v.sourceFormat, rules: rules ?? [] } };
}

/** GraphQL sends a missing optional field as null; the views treat it as absent. */
export function withoutNulls<T>(value: T): T {
  if (Array.isArray(value)) return value.map(item => withoutNulls(item)) as T;
  if (value && typeof value === 'object') {
    const out: Record<string, unknown> = {};
    for (const [key, item] of Object.entries(value)) if (item !== null) out[key] = withoutNulls(item);
    return out as T;
  }
  return value;
}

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

export interface GraphQLError {
  message: string;
  path?: string[];
  extensions?: Record<string, any>;
}

export interface GraphQLResponse<T> {
  data?: T;
  errors?: GraphQLError[];
}

// GraphQL Types based on schema
export interface StepHistory {
  attempt: number;
  timestamp: string;
  status: string;
  context: string;
  duration: number;
  startedAt?: string;
  finishedAt?: string;
  metadata?: string;
  actor: string;
  actorService: string;
  companyId: string;
  companyName: string;
  hash?: string;
  prevHash?: string;
}

export interface HashChainStatus {
  verified: boolean;
  lastVerifiedAt: string;
  totalEvents: number;
  brokenAt?: string;
  error?: string;
  algorithm?: string | null;
  keyId?: string | null;
  signatureVerified?: boolean;
  sealedAt?: string | null;
  seal?: Record<string, unknown> | null;
}

export interface SubStep {
  id: string;
  threadId: string;
  stepId: string;
  name: string;
  status: string;
  payload?: string;
  recordedAt: string;
  createdAt: string;
}

// A missing result means JavaScript skipped this branch.
export type DependencyExpression = (
  | { op: 'and' | 'or'; children: DependencyExpression[] }
  | { op: 'has' | 'succeeded'; stepName: string }
) & { result?: boolean };

export interface StepStateInfo {
  threadId: string;
  stepName: string;
  idempotencyKey: string;
  status: string;
  retryCount: number;
  firstSeenAt: string;
  lastUpdatedAt: string;
  startedAt?: string;
  finishedAt?: string;
  latestStepID: string;
  previousStep?: string;
  previousStepKey?: string | null;
  requiredSteps?: { stepName: string; idempotencyKey: string; status: string; condition: 'has' | 'succeeded'; group?: DependencyExpression | null }[];
  actor?: string;
  actorService?: string;
  latestContext?: string;
  hash?: string;
  prevHash?: string;
  verified?: boolean;
  verificationError?: string;
  history?: StepHistory[];
  subSteps?: SubStep[];
}

export interface ValidationIssue {
  type: string;
  message: string;
  field?: string;
  expected?: string;
  actual?: string;
  rule?: string;
}

export interface ValidationResultInfo {
  validationId: string;
  threadId: string;
  stepId: string;
  stepName: string;
  idempotencyKey: string;
  timestamp: string;
  message?: string; // Notification message
  validations: ValidationIssue[];
  overallStatus: string;
  hasCriticalViolation: boolean;
  criticalCount: number;
  warningCount: number;
  minorCount: number;
  infoCount: number;
  totalValidations: number;
}

export interface ThreadNotification {
  notificationId: string;
  threadId: string;
  stepId: string;
  stepName: string;
  idempotencyKey?: string;
  source: string; // 'execution', 'validation', 'thread'
  notificationType: string; // 'step.success', 'rule.violated', etc.
  stepStatus?: string; // 'success', 'failed', 'error'
  validationStatus?: string; // 'passed', 'violated', 'none'
  violationType?: string;
  severity?: string; // 'critical', 'warning', 'info', 'major', 'minor'
  message: string;
  details?: Record<string, any>;
  timestamp: string;
}

export interface NotificationSummary {
  totalNotifications: number;
  criticalCount: number;
  warningCount: number;
  majorCount: number;
  minorCount: number;
  infoCount: number;
  executionCount: number;
  validationCount: number;
  hasCritical: boolean;
  hasWarnings: boolean;
}

export interface ActorInfo {
  id: string;
  name: string;
  type: string; // "user", "service_account", or "connector"
  companyName?: string;
}

export interface StepDenial {
  step: string;
  rule: string;
  message: string;
  actor: string;
  count: number;
  firstAt: string;
  lastAt: string;
}

export interface NextStepExpectation {
  steps: string[];
  mode: string;
  reason?: string;
  rule?: string;
  rulebook?: string;
  setAt?: string;
}

export interface JobRunStepInfo {
  runId: string;
  seq: number;
  stepName: string;
  idempotencyKey: string;
  status: string;
  output?: any;
  context?: any;
  refs?: any;
  error?: string;
  createdAt: string;
}

export interface JobRunAttemptInfo {
  attempt: number;
  service?: string;
  sessionId?: string;
  version?: string;
  startedAt?: string;
}

export interface JobDef {
  id: string;
  name: string;
  kind: 'hosted' | 'app' | string;
  description?: string;
  latestVersion: number;
  liveVersion?: number;
  team?: TeamRef;
  services: string[];
  onlineWorkers: number;
  workerVersion?: string;
  lastSeenAt?: string;
  inputSchema?: Record<string, any>;
  createdBy: string;
  createdAt: string;
  updatedAt: string;
}

export interface JobListResponse {
  items: JobDef[];
  totalCount: number;
}

export interface JobRunInfo {
  id: string;
  kind?: 'hosted' | 'app' | string;
  jobId: string;
  jobName: string;
  jobVersion: number;
  triggerThreadId: string;
  targetThreadId?: string;
  triggerType: string;
  triggerEventId: string;
  triggerPayload?: any;
  causationDepth: number;
  status: string;
  attemptCount: number;
  maxAttempts?: number;
  error?: string;
  output?: any;
  deadlineAt?: string;
  workerService?: string;
  workerVersion?: string;
  versionMismatch?: boolean;
  attemptHistory?: JobRunAttemptInfo[];
  startedAt?: string;
  completedAt?: string;
  createdAt: string;
  steps: JobRunStepInfo[];
}

export interface ComparisonRulebookInfo {
  name: string;
  version: number;
  isRoot: boolean;
  maxDuration?: string;
  stepScope?: {
    allowMode: string;
    allow?: string[];
    ignore?: string[];
    onUnknown?: string;
  };
  ruleCount: number;
}

export interface ComparisonTimer {
  rule: string;
  rulebook: string;
  wait: string;
  triggerStep?: string;
  deadlineAt?: string;
  status: string;
  message?: string;
}

export interface AttachedRuleCheck {
  name: string;
  rulebook: string;
  rulebookVersion?: number;
  severity: string;
  description?: string;
  trigger: string;
  status: 'passed' | 'triggered' | 'violated' | 'denied' | 'timer_pending' | 'timer_cancelled' | 'unreached' | string;
  message?: string;
  stepReferences?: string[];
  timerDeadlineAt?: string;
  timerWait?: string;
  violationCount?: number;
  denialCount?: number;
  violations?: Array<{
    rule?: string;
    rulebook?: string;
    severity?: string;
    message: string;
    stepName?: string;
    notificationId?: string;
    timestamp?: string;
    evidence?: any;
  }>;
  denials?: StepDenial[];
}

export interface ComparisonFlowNode {
  id: string;
  kind: 'event' | 'step' | 'rule' | 'job';
  label: string;
  subtitle?: string;
  status: string;
  expected: boolean;
  actual: boolean;
  metadata?: Record<string, any>;
}

export interface ComparisonFlowEdge {
  id: string;
  from: string;
  to: string;
  kind:
    | 'actual_sequence'
    | 'requires_step'
    | 'references_step'
    | 'expected_start'
    | 'expects_next'
    | 'triggers_job'
    | 'records_step'
    | 'evaluates_rule'
    | 'denied_attempt'
    | 'emits_event';
  label?: string;
  status: string;
  animated: boolean;
}

export interface ThreadComparisonFlow {
  threadId: string;
  threadStatus: string;
  rulebookName?: string;
  rulebookVersion?: number;
  hasRulebook: boolean;
  rulebooks: ComparisonRulebookInfo[];
  nodes: ComparisonFlowNode[];
  edges: ComparisonFlowEdge[];
  denials: StepDenial[];
  omittedSteps?: Record<string, number>;
  nextSteps: NextStepExpectation[];
  timers: ComparisonTimer[];
  jobRuns: JobRunInfo[];
}

export interface Thread {
  id: string;
  label?: string;
  rulebookId?: string;
  rulebookVersion?: number;
  rulebookName?: string;
  ownerId: string;
  companyId: string;
  status: string;
  createdBy?: string;
  lastHash?: string;
  hashChainVerified?: boolean | null;
  refs?: Record<string, any>;
  tags?: string[];
  teams?: TeamRef[];
  /** Whether the signed-in person can create an invite token for this thread. */
  viewerCanInvite?: boolean;
  startedAt?: string;
  completedAt?: string;
  error?: string;
  steps?: StepStateInfo[];
  validationResults?: ValidationResultInfo[];
  notificationSummary?: NotificationSummary;
  notifications?: ThreadNotification[];
  denials?: StepDenial[];
  nextSteps?: NextStepExpectation[];
  omittedSteps?: Record<string, number>;
}

class GraphQLClient {
  private getApiUrl(): string {
    return getConfig().engineUrl.replace(/\/+$/, '');
  }

  private async request<T>(query: string, variables?: Record<string, any>): Promise<T> {
    // The engine validates the existing bearer token.
    purgeLegacyToken();
    // Use the engine URL supplied by the server at runtime.
    const apiUrl = this.getApiUrl();

    const response = await fetch(`${apiUrl}${GRAPHQL_ENDPOINT}`, {
      method: 'POST',
      credentials: 'include',
      headers: {
        'Content-Type': 'application/json',
        ...browserHeaders(),
      },
      body: JSON.stringify({ query, variables }),
    });

    // Handle token expiration (401 Unauthorized)
    if (response.status === 401) {
      if (typeof window !== 'undefined') {
        localStorage.removeItem('auth_token');
        localStorage.removeItem('user');
        window.location.href = '/login';
      }
      throw new Error('Token expired. Please log in again.');
    }

    if (!response.ok) {
      throw new Error('GraphQL request failed');
    }

    const result: GraphQLResponse<T> = await response.json();

    if (result.errors) {
      // Check if error is due to authentication
      const errorMessage = sanitizeErrorMessage(result.errors[0]?.message || 'GraphQL request failed');
      if (result.errors[0]?.extensions?.status === 401
        || errorMessage.toLowerCase().includes('unauthorized') || errorMessage.toLowerCase().includes('invalid token')) {
        if (typeof window !== 'undefined') {
          localStorage.removeItem('auth_token');
          localStorage.removeItem('user');
          window.location.href = '/login';
        }
        throw new Error('Token expired. Please log in again.');
      }
      throw new Error(errorMessage);
    }

    if (!result.data) {
      throw new Error('No data returned from GraphQL');
    }

    return result.data;
  }

  /**
   * Settings and account reads. Each query answers with the same JSON document
   * as the REST GET it replaced, so callers keep their types.
   */
  async readDocument<T>(query: string, field: string, variables?: Record<string, unknown>): Promise<T> {
    const data = await this.request<Record<string, T>>(query, variables);
    return data[field];
  }

  async getThread(threadId: string): Promise<Thread> {
    const query = `
      query GetThread($id: ID!) {
        thread(id: $id) {
          id
          label
          rulebookId
          rulebookVersion
          rulebookName
          ownerId
          companyId
          status
          createdBy
          lastHash
          refs
          tags
          teams { ${TEAM_REF_FIELDS} }
          viewerCanInvite
          startedAt
          completedAt
          error
          steps {
            threadId
            stepName
            idempotencyKey
            status
            retryCount
            firstSeenAt
            lastUpdatedAt
            startedAt
            finishedAt
            latestStepID
            previousStep
            previousStepKey
            requiredSteps { stepName idempotencyKey status condition group }
            actor
            actorService
            latestContext
            hash
            prevHash
            history(limit: 1) {
              metadata
            }
            subSteps {
              id
              threadId
              stepId
              name
              status
              payload
              recordedAt
              createdAt
            }
          }
          validationResults {
            validationId
            threadId
            stepId
            stepName
            idempotencyKey
            timestamp
            validations {
              type
              message
              field
              expected
              actual
              rule
            }
            overallStatus
            hasCriticalViolation
            criticalCount
            warningCount
            minorCount
            infoCount
            totalValidations
          }
          notificationSummary {
            totalNotifications
            criticalCount
            warningCount
            majorCount
            minorCount
            infoCount
            executionCount
            validationCount
            hasCritical
            hasWarnings
          }
          denials {
            step
            rule
            message
            actor
            count
            firstAt
            lastAt
          }
          nextSteps { ${NEXT_FIELDS} }
        }
      }
    `;

    const data = await this.request<{ thread: Thread }>(query, { id: threadId });
    return data.thread;
  }

  // Fetch one changed step for the live thread view. Keeping history and
  // substeps inside this filtered query makes the open detail panel current.
  async getThreadStepUpdate(threadId: string, stepName: string, idempotencyKey: string, includeNext: boolean) {
    const query = `
      query GetThreadStep($id: ID!, $stepName: String!, $idempotencyKey: String!) {
        thread(id: $id) {
          ${includeNext ? `nextSteps { ${NEXT_FIELDS} }` : ''}
          steps(stepName: $stepName, idempotencyKey: $idempotencyKey) {
            threadId
            stepName
            idempotencyKey
            status
            retryCount
            firstSeenAt
            lastUpdatedAt
            startedAt
            finishedAt
            latestStepID
            previousStep
            previousStepKey
            requiredSteps { stepName idempotencyKey status condition group }
            actor
            actorService
            latestContext
            hash
            prevHash
            history(limit: 1) { metadata }
            subSteps {
              id
              threadId
              stepId
              name
              status
              payload
              recordedAt
              createdAt
            }
          }
        }
      }
    `;
    const data = await this.request<{ thread: { steps: StepStateInfo[]; nextSteps?: NextStepExpectation[] } }>(query, { id: threadId, stepName, idempotencyKey });
    return { step: data.thread.steps[0], nextSteps: data.thread.nextSteps };
  }

  async getThreadNotifications(
    threadId: string,
    options?: {
      stepId?: string;
      stepName?: string;
      source?: string;
      severity?: string[];
      limit?: number;
      offset?: number;
    }
  ): Promise<ThreadNotification[]> {
    const query = `
      query GetThreadNotifications(
        $threadId: ID!
        $options: ThreadNotificationQueryOptions
      ) {
        thread(id: $threadId) {
          notifications(options: $options) {
            notificationId
            threadId
            stepId
            stepName
            idempotencyKey
            source
            notificationType
            stepStatus
            validationStatus
            violationType
            severity
            message
            details
            timestamp
          }
        }
      }
    `;

    const data = await this.request<{ thread: { notifications: ThreadNotification[] } }>(query, {
      threadId,
      options: options || {},
    });
    return data.thread.notifications;
  }

  async getStepHistory(
    threadId: string,
    stepName: string,
    idempotencyKey: string,
    limit = 10
  ): Promise<StepHistory[]> {
    const query = `
      query GetStepHistory(
        $threadId: String!
        $stepName: String!
        $idempotencyKey: String!
        $limit: Int
      ) {
        stepHistory(
          threadId: $threadId
          stepName: $stepName
          idempotencyKey: $idempotencyKey
          limit: $limit
        ) {
          attempt
          timestamp
          status
          context
          duration
          startedAt
          finishedAt
          metadata
          actor
          actorService
          companyId
          companyName
          hash
          prevHash
        }
      }
    `;

    const data = await this.request<{ stepHistory: StepHistory[] }>(query, {
      threadId,
      stepName,
      idempotencyKey,
      limit,
    });

    return data.stepHistory;
  }

  async resolveActors(ids: string[]): Promise<ActorInfo[]> {
    const query = `
      query ResolveActors($ids: [String!]!) {
        resolveActors(ids: $ids) {
          id
          name
          type
          companyName
        }
      }
    `;

    const data = await this.request<{ resolveActors: ActorInfo[] }>(query, { ids });
    return data.resolveActors;
  }

  /** Teams in the company (includeDeleted is honored for admins). */
  async getTeams(options: { includeDeleted?: boolean; withDetails?: boolean } = {}): Promise<TeamInfo[]> {
    const details = options.withDetails
      ? `
          members { id email fullName status roles }
          serviceAccounts { id name description isActive }
          rulebooks { id name description latestVersion liveVersion }
          profileTypes { id name type description }
        `
      : '';
    const query = `
      query Teams($includeDeleted: Boolean) {
        teams(includeDeleted: $includeDeleted) {
          id
          name
          slug
          description
          isDefault
          deleted
          deletedAt
          ${details}
        }
      }
    `;
    const data = await this.request<{ teams: TeamInfo[] }>(query, { includeDeleted: !!options.includeDeleted });
    return withoutNulls(data.teams ?? []);
  }

  /** Rulebooks in the company, a page at a time. */
  async getRulebooks(params: { search?: string; team?: string; limit?: number; offset?: number } = {}): Promise<{ items: RulebookSummary[]; totalCount: number }> {
    const query = `
      query Rulebooks($search: String, $team: String, $limit: Int, $offset: Int) {
        rulebooks(search: $search, team: $team, limit: $limit, offset: $offset) {
          totalCount
          items { ${RULEBOOK_FIELDS} }
        }
      }
    `;
    const data = await this.request<{ rulebooks: { items: RulebookSummary[]; totalCount: number } }>(query, params);
    return withoutNulls(data.rulebooks);
  }

  /** A rulebook's id, from its name. */
  async getRulebookId(name: string): Promise<string> {
    const query = `
      query RulebookId($name: String) {
        rulebook(name: $name) { rulebook { id } }
      }
    `;
    const data = await this.request<{ rulebook: { rulebook: { id: string } } }>(query, { name });
    return data.rulebook.rulebook.id;
  }

  /**
   * Every version of a rulebook, by id or name, with the rulebooks that import it.
   * `light` asks only for each version's number, status and date.
   */
  async getRulebookVersions(ref: RulebookRef, options: { light?: boolean } = {}): Promise<RulebookVersionsInfo> {
    const versionFields = options.light ? 'version status createdAt' : RULEBOOK_VERSION_FIELDS;
    const query = `
      query RulebookVersions($id: ID, $name: String) {
        rulebookVersions(id: $id, name: $name) {
          rulebook { ${RULEBOOK_FIELDS} }
          versions { ${versionFields} }
          reach { ${RULEBOOK_REACH_FIELDS} }
        }
      }
    `;
    const data = await this.request<{ rulebookVersions: { rulebook: RulebookSummary; versions: GraphRulebookVersion[]; reach: RulebookReach } }>(query, ref);
    const res = withoutNulls(data.rulebookVersions);
    return { rulebook: res.rulebook, versions: res.versions.map(toRulebookVersion), reach: res.reach };
  }

  /** One version of a rulebook, by id or name: `version`, or `status: 'live'`, otherwise the latest. */
  async getRulebookVersion(ref: RulebookRef & { version?: number; status?: 'live' }): Promise<{ rulebook: RulebookSummary; version: RulebookVersion; reach: RulebookReach }> {
    const query = `
      query Rulebook($id: ID, $name: String, $version: Int, $status: String) {
        rulebook(id: $id, name: $name, version: $version, status: $status) {
          rulebook { ${RULEBOOK_FIELDS} }
          version { ${RULEBOOK_VERSION_FIELDS} }
          reach { ${RULEBOOK_REACH_FIELDS} }
        }
      }
    `;
    const data = await this.request<{ rulebook: { rulebook: RulebookSummary; version: GraphRulebookVersion; reach: RulebookReach } }>(query, ref);
    const res = withoutNulls(data.rulebook);
    return { rulebook: res.rulebook, version: toRulebookVersion(res.version), reach: res.reach };
  }

  /** Active importers that would lose access under a proposed sharing change (read-only). */
  async getRulebookSharingImpact(name: string, sharing: RulebookSharing, teams?: string[]): Promise<RulebookImporter[]> {
    const query = `
      query RulebookSharingImpact($name: String!, $sharing: String!, $teams: [String!]) {
        rulebookSharingImpact(name: $name, sharing: $sharing, teams: $teams) {
          ${RULEBOOK_IMPORTER_FIELDS}
        }
      }
    `;
    const data = await this.request<{ rulebookSharingImpact: RulebookImporter[] }>(query, {
      name,
      sharing,
      teams: teams ?? null,
    });
    return withoutNulls(data.rulebookSharingImpact ?? []);
  }

  /** What one rulebook version caught on real threads over the last `days` days. */
  async getRulebookResults(name: string, version: number, days: number): Promise<RulebookResults> {
    const query = `
      query RulebookResults($name: String!, $version: Int, $days: Int) {
        rulebookResults(name: $name, version: $version, days: $days) {
          name
          version
          days
          since
          threads { total violated clean running failed }
          rules { rule severity violations threads lastAt }
          recent { threadId threadLabel stepName rule severity message at }
        }
      }
    `;
    const data = await this.request<{ rulebookResults: RulebookResults }>(query, { name, version, days });
    return withoutNulls(data.rulebookResults);
  }

  /** Map and score the paths a set of finished threads took (nothing is saved). */
  async getRulebookPaths(selectors: ThreadSelectors): Promise<PathsResult> {
    const query = `
      query RulebookPaths($selectors: RulebookThreadSelector!) {
        rulebookPaths(selectors: $selectors) {
          threadsMatched
          threadsFinished
          threadsActive
          usualEnd
          steps { name threads share }
          paths { id steps threads share clean failing avgRetries endsOnUsualStep breaksLive score reasons examples }
          rulebooks
          processes
          liveVersion
          warnings
        }
      }
    `;
    const data = await this.request<{ rulebookPaths: PathsResult }>(query, { selectors });
    return withoutNulls(data.rulebookPaths);
  }

  /** Draft a rulebook from the paths that are right, backtested on the same threads (nothing is saved). */
  async getRulebookDraft(input: {
    name: string;
    selectors: ThreadSelectors;
    decisions: Record<string, Decision>;
    privateKeys: string[];
  }): Promise<DraftResult> {
    const query = `
      query RulebookDraft($input: RulebookDraftInput!) {
        rulebookDraft(input: $input) {
          name
          source
          compiled
          rules { name description kind step trigger evidence }
          suggestions { text soon }
          basedOn { threads rightPaths rightThreads wrongPaths }
          exists
          backtest {
            threadsEvaluated
            wouldPass
            wouldFail
            baselineVersion
            newViolations
            examples {
              threadId
              status
              wouldPass
              added { step rule message severity }
              unchanged { step rule message severity }
            }
          }
        }
      }
    `;
    const decisions = Object.entries(input.decisions).map(([pathId, decision]) => ({ pathId, decision }));
    const data = await this.request<{ rulebookDraft: DraftResult }>(query, { input: { ...input, decisions } });
    return withoutNulls(data.rulebookDraft);
  }

  async getThreads(options?: {
    actor?: string;
    rulebookName?: string;
    rulebookVersion?: number;
    status?: string;
    tags?: string[];
    refs?: Record<string, string>;
    refKey?: string;
    refValue?: string;
    limit?: number;
    offset?: number;
    startedAfter?: string;
    startedBefore?: string;
    completedAfter?: string;
    completedBefore?: string;
    team?: string;
  }): Promise<{ threads: Thread[]; totalCount: number }> {
    const query = `
      query GetThreads(
        $actor: String
        $rulebookName: String
        $rulebookVersion: Int
        $status: String
        $tags: [String!]
        $refs: Map
        $refKey: String
        $refValue: String
        $team: String
        $limit: Int
        $offset: Int
        $startedAfter: String
        $startedBefore: String
        $completedAfter: String
        $completedBefore: String
      ) {
        threads(
          actor: $actor
          rulebookName: $rulebookName
          rulebookVersion: $rulebookVersion
          status: $status
          tags: $tags
          refs: $refs
          refKey: $refKey
          refValue: $refValue
          team: $team
          limit: $limit
          offset: $offset
          startedAfter: $startedAfter
          startedBefore: $startedBefore
          completedAfter: $completedAfter
          completedBefore: $completedBefore
        ) {
          threads {
            id
            label
            rulebookName
            rulebookVersion
            status
            lastHash
            hashChainVerified
            tags
            teams { ${TEAM_REF_FIELDS} }
            refs
            startedAt
            completedAt
            error
          }
          totalCount
        }
      }
    `;

    const data = await this.request<{ threads: { threads: Thread[]; totalCount: number } }>(query, options);
    return { threads: data.threads.threads, totalCount: data.threads.totalCount };
  }

  async getEntityProfileHistory(options: {
    profileID: string;
    status?: string;
    limit?: number;
    offset?: number;
    startedAfter?: string;
    startedBefore?: string;
  }): Promise<{ threads: Thread[]; totalCount: number }> {
    const query = `
      query GetEntityProfileHistory(
        $profileID: ID!
        $status: String
        $limit: Int
        $offset: Int
        $startedAfter: String
        $startedBefore: String
      ) {
        entityProfileHistory(
          profileID: $profileID
          status: $status
          limit: $limit
          offset: $offset
          startedAfter: $startedAfter
          startedBefore: $startedBefore
        ) {
          threads {
            id
            label
            rulebookName
            rulebookVersion
            status
            lastHash
            hashChainVerified
            refs
            startedAt
            completedAt
            error
          }
          totalCount
        }
      }
    `;

    const data = await this.request<{ entityProfileHistory: { threads: Thread[]; totalCount: number } }>(query, options);
    return { threads: data.entityProfileHistory.threads, totalCount: data.entityProfileHistory.totalCount };
  }

  async verifyThreadIntegrity(threadId: string): Promise<HashChainStatus> {
    const query = `
      query VerifyThreadIntegrity($threadId: String!) {
        verifyThreadIntegrity(threadId: $threadId) {
          verified
          lastVerifiedAt
          totalEvents
          brokenAt
          error
          algorithm
          keyId
          signatureVerified
          sealedAt
          seal
        }
      }
    `;

    const data = await this.request<{ verifyThreadIntegrity: HashChainStatus }>(query, { threadId });
    return data.verifyThreadIntegrity;
  }

  async getEntityProfilesByType(options: {
    type: string;
    search?: string;
    limit?: number;
    offset?: number;
  }): Promise<{ items: EntityProfileListItem[]; totalCount: number; profileType?: any }> {
    const query = `
      query EntityProfilesByType($type: String!, $search: String, $limit: Int, $offset: Int) {
        entityProfilesByType(type: $type, search: $search, limit: $limit, offset: $offset) {
          totalCount
          profileType {
            id
            companyId
            slug
            name
            type
            description
            team { ${TEAM_REF_FIELDS} }
          }
          items {
            id
            refKey
            name
            lastActiveAt
          }
        }
      }
    `;
    const data = await this.request<{
      entityProfilesByType: {
        items: EntityProfileListItem[];
        totalCount: number;
        profileType?: { id?: string; slug?: string | null; name: string; type: string[]; description?: string; team?: TeamRef };
      };
    }>(query, {
      type: options.type,
      search: options.search ?? null,
      limit: options.limit ?? 20,
      offset: options.offset ?? 0,
    });
    return data.entityProfilesByType;
  }

  async getProfileDefinitions(options?: {
    search?: string;
    team?: string;
    limit?: number;
    offset?: number;
  }): Promise<{ items: ProfileDefinitionSummary[]; totalCount: number }> {
    const query = `
      query ProfileDefinitions($search: String, $team: String, $limit: Int, $offset: Int) {
        profileDefinitions(search: $search, team: $team, limit: $limit, offset: $offset) {
          totalCount
          items {
            id
            slug
            name
            description
            refs
            status
            latestVersion
            liveVersion
            team { ${TEAM_REF_FIELDS} }
            createdAt
            updatedAt
          }
        }
      }
    `;
    const data = await this.request<{
      profileDefinitions: { items: ProfileDefinitionSummary[]; totalCount: number };
    }>(query, {
      search: options?.search || null,
      team: options?.team || null,
      limit: options?.limit ?? 20,
      offset: options?.offset ?? 0,
    });
    return data.profileDefinitions ?? { items: [], totalCount: 0 };
  }

  async getProfileVersions(slug: string): Promise<ProfileDefinitionVersionsResponse | null> {
    const query = `
      query ProfileVersions($slug: String!) {
        profileVersions(slug: $slug) {
          profile {
            id
            slug
            name
            description
            refs
            status
            latestVersion
            liveVersion
            team { ${TEAM_REF_FIELDS} }
          }
          versions {
            id
            slug
            version
            status
            origin
            gitCommit
            source
            refs
            sections {
              key
              label
              description
              fields { key section label description unit }
            }
            metrics { key section label description unit }
            overview
            createdAt
            createdBy
            publishedAt
            publishedBy
          }
        }
      }
    `;
    const fetchBySlug = async (candidate: string): Promise<ProfileDefinitionVersionsResponse | null> => {
      try {
        const data = await this.request<{ profileVersions: ProfileDefinitionVersionsResponse }>(query, {
          slug: candidate,
        });
        return data.profileVersions ?? null;
      } catch {
        return null;
      }
    };

    const direct = await fetchBySlug(slug);
    if (direct) return direct;

    // Route :type may be a display name (e.g. "Teams" or "Background check vendors")
    // or mixed-case slug. Resolve the canonical slug from profileDefinitions.
    try {
      const list = await this.request<{
        profileDefinitions: { items: Array<{ slug: string; name: string }> };
      }>(`query ResolveProfileSlug { profileDefinitions { items { slug name } } }`);
      const needle = slug.trim().toLowerCase();
      const match = (list.profileDefinitions?.items ?? []).find(
        (item) => item.slug.toLowerCase() === needle || item.name.trim().toLowerCase() === needle,
      );
      if (match && match.slug !== slug) {
        return await fetchBySlug(match.slug);
      }
    } catch {
      // Ignore fallback failures and let the page show its graceful unavailable state.
    }
    return null;
  }

  async getEntityProfile(options: { id?: string; refKey?: string; type?: string }): Promise<any> {
    const query = `
      query EntityProfile($id: String, $refKey: String, $type: String) {
        entityProfile(id: $id, refKey: $refKey, type: $type) {
          id
          refKey
          companyId
          profileTypeId
          profileType {
            id
            slug
            name
            type
            team { ${TEAM_REF_FIELDS} }
          }
          name
          createdAt
          lastActiveAt
        }
      }
    `;

    const data = await this.request<{ entityProfile: any }>(query, options);
    return data.entityProfile;
  }

  async getEntityProfileData(options: {
    id?: string;
    refKey?: string;
    type?: string;
    sections?: string[];
    range?: string;
  }): Promise<ProfileDataPayload | null> {
    const query = `
      query GetEntityProfileData($id: String, $refKey: String, $type: String, $sections: [String!], $range: String) {
        entityProfile(id: $id, refKey: $refKey, type: $type) {
          data(sections: $sections, range: $range) {
            slug
            name
            version
            refs
            refValue
            entityId
            entityName
            createdAt
            lastActiveAt
            range
            evaluatedAt
            sections {
              key
              label
              description
              data
            }
            data
          }
        }
      }
    `;
    const res = await this.request<{ entityProfile?: { data?: ProfileDataPayload | null } | null }>(query, options);
    return res.entityProfile?.data ?? null;
  }

  async getProfileData(options: {
    slug: string;
    refValue: string;
    sections?: string[];
    range?: string;
    version?: number;
  }): Promise<ProfileDataPayload> {
    const query = `
      query ProfileData($slug: String!, $refValue: String!, $sections: [String!], $range: String, $version: Int) {
        profileData(slug: $slug, refValue: $refValue, sections: $sections, range: $range, version: $version) {
          slug
          name
          version
          refs
          refValue
          entityId
          entityName
          createdAt
          lastActiveAt
          range
          evaluatedAt
          sections {
            key
            label
            description
            data
          }
          data
        }
      }
    `;
    const res = await this.request<{ profileData: ProfileDataPayload }>(query, options);
    return res.profileData;
  }

  async getThreadComparisonFlow(threadId: string): Promise<ThreadComparisonFlow> {
    const query = `
      query GetThreadComparisonFlow($threadId: ID!) {
        threadComparisonFlow(threadId: $threadId) {
          threadId
          threadStatus
          rulebookName
          rulebookVersion
          hasRulebook
          rulebooks { name version isRoot maxDuration stepScope ruleCount }
          nodes { id kind label subtitle status expected actual metadata }
          edges { id from to kind label status animated }
          denials { step rule message actor count firstAt lastAt }
          omittedSteps
          nextSteps { ${NEXT_FIELDS} }
          timers { rule rulebook wait triggerStep deadlineAt status message }
          jobRuns {
            id kind jobId jobName jobVersion triggerThreadId targetThreadId
            triggerType triggerEventId causationDepth status attemptCount maxAttempts error
            output deadlineAt workerService workerVersion versionMismatch attemptHistory
            startedAt completedAt createdAt
            steps { runId seq stepName idempotencyKey status error createdAt }
          }
        }
      }
    `;
    const data = await this.request<{ threadComparisonFlow: ThreadComparisonFlow }>(query, { threadId });
    return withoutNulls(data.threadComparisonFlow);
  }

  async getJobs(options: { search?: string; team?: string; limit?: number; offset?: number } = {}): Promise<JobListResponse> {
    const query = `
      query Jobs($search: String, $team: String, $limit: Int, $offset: Int) {
        jobs(search: $search, team: $team, limit: $limit, offset: $offset) {
          totalCount
          items {
            id name kind description latestVersion liveVersion
            services onlineWorkers workerVersion lastSeenAt inputSchema
            createdBy createdAt updatedAt
            team { id name slug }
          }
        }
      }
    `;
    const data = await this.request<{ jobs: JobListResponse }>(query, options);
    return withoutNulls(data.jobs);
  }

  async getJobRuns(options: { job?: string; threadId?: string; status?: string; limit?: number } = {}): Promise<JobRunInfo[]> {
    const query = `
      query JobRuns($job: String, $threadId: String, $status: String, $limit: Int) {
        jobRuns(job: $job, threadId: $threadId, status: $status, limit: $limit) {
          id kind jobId jobName jobVersion triggerThreadId targetThreadId
          triggerType triggerEventId triggerPayload causationDepth status attemptCount maxAttempts
          error output deadlineAt workerService workerVersion versionMismatch attemptHistory
          startedAt completedAt createdAt
          steps { runId seq stepName idempotencyKey status output context refs error createdAt }
        }
      }
    `;
    const data = await this.request<{ jobRuns: JobRunInfo[] }>(query, options);
    return withoutNulls(data.jobRuns);
  }
}

export interface ProfileDefinitionSummary {
  id: string;
  slug: string;
  name: string;
  description?: string | null;
  refs: string[];
  status: string;
  latestVersion: number;
  liveVersion?: number | null;
  team: TeamRef;
  createdAt?: string;
  updatedAt?: string;
}

export interface ProfileMetricDefInfo {
  key: string;
  section?: string | null;
  label: string;
  description?: string | null;
  unit?: string | null;
}

export interface ProfileSectionDefInfo {
  key: string;
  label: string;
  description?: string | null;
  fields: ProfileMetricDefInfo[];
}

export interface ProfileSectionData {
  key: string;
  label: string;
  description?: string | null;
  data: Record<string, unknown>;
}

export interface ProfileDataPayload {
  slug: string;
  name: string;
  version: number;
  refs: string[];
  refValue: string;
  entityId?: string | null;
  entityName?: string | null;
  createdAt?: string | null;
  lastActiveAt?: string | null;
  range: string;
  evaluatedAt: string;
  sections: ProfileSectionData[];
  data: Record<string, Record<string, unknown>>;
}

export interface ProfileDefinitionVersionInfo {
  id: string;
  slug: string;
  version: number;
  status: string;
  origin?: string | null;
  gitCommit?: string | null;
  source: string;
  refs: string[];
  sections?: ProfileSectionDefInfo[];
  metrics: ProfileMetricDefInfo[];
  overview?: unknown;
  createdAt: string;
  createdBy?: string | null;
  publishedAt?: string | null;
  publishedBy?: string | null;
}

export interface ProfileDefinitionVersionsResponse {
  profile: {
    id: string;
    slug: string;
    name: string;
    description?: string | null;
    refs: string[];
    status: string;
    latestVersion: number;
    liveVersion?: number | null;
    team: { id: string; name: string; slug?: string | null; isDefault?: boolean; deleted?: boolean };
  };
  versions: ProfileDefinitionVersionInfo[];
}

export interface EntityProfileListItem {
  id: string;
  refKey: string;
  name: string | null;
  lastActiveAt: string;
}

export const graphqlClient = new GraphQLClient();
