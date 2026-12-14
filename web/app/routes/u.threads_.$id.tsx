import { TabBar } from '~/components/TabBar';
import OverflowMenu from '~/components/OverflowMenu';
import { Link, useNavigate, useParams, useSearchParams } from 'react-router';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { api, type ThreadInviteResponse } from '~/lib/api';
import {
  graphqlClient,
  type ComparisonFlowNode,
  type Thread,
  type StepStateInfo,
  type ThreadNotification,
} from '~/lib/graphql';
import { formatTeamError } from '~/lib/team-errors';
import { getConfig } from '~/config.client';
import { usePermissions } from '~/components/SessionProvider';
import Alert from '~/components/Alert';
import { RefCard, Referee } from '~/components/Mascots';

import {
  AlertTriangle,
  Check,
  ChevronRight,
  Copy,
  Loader2,
  StopCircle,
  UserPlus,
  Users,
  X,
} from 'lucide-react';
import { useEffect, useMemo, useState, type FormEvent } from 'react';
import AppLayout from '~/components/AppLayout';
import SequenceView from '~/components/thread/SequenceView';
import { executionRules, instant, type StepRules } from '~/components/thread/execution';
import { RuleDetails, RulesToggle, ThreadRules } from '~/components/thread/ExecutionRules';
import RightSidebar from '~/components/RightSidebar';
import { ThreadHeader } from '~/components/thread/ThreadHeader';
import { DeleteThreadsModal } from '~/components/thread/DeleteThreadsModal';
import { StepDetailContent } from '~/components/thread/StepDetailContent';
import { ValidationResultsView } from '~/components/thread/ValidationResultsView';
import { ParticipantsView } from '~/components/thread/ParticipantsView';
import { StepHistoryContent } from '~/components/thread/StepHistoryContent';
import { SubStateSidebar } from '~/components/thread/SubStateSidebar';
import { StepValidationResultsView } from '~/components/thread/StepValidationResultsView';
import { NotificationDetailView } from '~/components/thread/NotificationDetailView';
import ThreadComparisonFlowView from '~/components/thread/ThreadComparisonFlowView';
import {
  ComparisonNodeDetail,
  DenialsListDetail,
  OmittedStepsDetail,
} from '~/components/thread/ComparisonNodeDetail';
import { useDialogDismiss } from '~/hooks/useDialogDismiss';

type TabType = 'sequence' | 'comparison';
type SidebarView =
  | 'step'
  | 'participants'
  | 'validations'
  | 'step-validations'
  | 'step-violations'
  | 'comparison-node'
  | 'comparison-omitted'
  | 'comparison-denials'
  | null;

export default function ThreadDetailPage() {
  const { id } = useParams<{ id: string }>();
  const [searchParams, setSearchParams] = useSearchParams();
  const navigate = useNavigate();
  const { can } = usePermissions();
  const queryClient = useQueryClient();
  const [liveConnected, setLiveConnected] = useState(false);
  const [threadDeleted, setThreadDeleted] = useState(false);
  const [showEndModal, setShowEndModal] = useState(false);
  const [endStatus, setEndStatus] = useState<'cancelled' | 'completed'>('cancelled');
  const [endReason, setEndReason] = useState('');
  const [ending, setEnding] = useState(false);
  const [endError, setEndError] = useState<string | null>(null);
  const [showDeleteModal, setShowDeleteModal] = useState(false);
  const [showInviteModal, setShowInviteModal] = useState(false);
  const [inviteRole, setInviteRole] = useState('');
  const [inviteAccessLevel, setInviteAccessLevel] = useState<'participant' | 'observer' | 'external'>('participant');
  const [inviteExpiresIn, setInviteExpiresIn] = useState<'1h' | '24h' | '72h' | '7d'>('24h');
  const [inviting, setInviting] = useState(false);
  const [inviteError, setInviteError] = useState<string | null>(null);
  const [inviteResult, setInviteResult] = useState<ThreadInviteResponse | null>(null);
  const [inviteCopied, setInviteCopied] = useState(false);
  const [inviteCopyError, setInviteCopyError] = useState(false);
  useDialogDismiss(showEndModal, () => setShowEndModal(false), ending);
  useDialogDismiss(showInviteModal, () => setShowInviteModal(false), inviting);
  const activeTab: TabType = searchParams.get('view') === 'comparison' ? 'comparison' : 'sequence';
  const setActiveTab = (next: TabType) => {
    const params = new URLSearchParams(searchParams);
    if (next === 'sequence') params.delete('view');
    else params.set('view', next);
    setSearchParams(params, { replace: true });
  };
  const [sidebarView, setSidebarView] = useState<SidebarView>(null);
  const [selectedStep, setSelectedStep] = useState<StepStateInfo | null>(null);
  const [selectedComparisonNode, setSelectedComparisonNode] = useState<ComparisonFlowNode | null>(null);
  const [showContext, setShowContext] = useState(false);
  const [previousView, setPreviousView] = useState<SidebarView>(null);
  const [severityFilter, setSeverityFilter] = useState<Set<string>>(new Set(['critical', 'major', 'warning', 'minor', 'info', 'unclassified']));
  const [selectedNotification, setSelectedNotification] = useState<ThreadNotification | null>(null);
  const [selectedStepForHistory, setSelectedStepForHistory] = useState<StepStateInfo | null>(null);
  const [selectedStepForViolations, setSelectedStepForViolations] = useState<StepStateInfo | null>(null);
  const [selectedSubSteps, setSelectedSubSteps] = useState<{subSteps: any[], stepName: string, stepStartedAt?: string} | null>(null);
  const [selectedService, setSelectedService] = useState<string | null>(null);

  useEffect(() => {
    setThreadDeleted(false);
    setSelectedService(null);
    setSelectedStep(null);
    setSidebarView(null);
    setShowEndModal(false);
    setShowDeleteModal(false);
    setShowInviteModal(false);
    setSelectedComparisonNode(null);
  }, [id]);

  const { data: thread, isLoading, error, isRefetching } = useQuery({
    queryKey: ['thread', id],
    queryFn: () => graphqlClient.getThread(id!),
    enabled: !!id && !threadDeleted,
    staleTime: 0,
    refetchOnMount: true,
    refetchOnWindowFocus: false,
  });

  const hasRulebook = !!(thread?.rulebookName || thread?.rulebookId);
  const showRules = hasRulebook && searchParams.get('rules') !== 'off';
  const isLive = thread?.status === 'active' && !threadDeleted;
  useEffect(() => {
    if (!id || !isLive) return;
    let source: EventSource | null = null;
    let refreshTimer: number | undefined;
    let reconcileTimer: number | undefined;
    let fullRefresh = false;
    let refreshNotifications = false;
    let refreshHistory = false;
    const changedSteps = new Map<string, { stepName: string; idempotencyKey: string }>();
    const reconcileSteps = new Map<string, { stepName: string; idempotencyKey: string }>();
    let nextRevision = 0;
    const loadChangedSteps = async (steps: { stepName: string; idempotencyKey: string }[]) => {
      const revision = ++nextRevision;
      try {
        // One changed-step query per batch also refreshes the thread-wide gate.
        const updates = await Promise.all(steps.map((step, i) =>
          graphqlClient.getThreadStepUpdate(id, step.stepName, step.idempotencyKey, hasRulebook && i === 0)
        ));
        if (updates.some(update => !update.step)) {
          void queryClient.invalidateQueries({ queryKey: ['thread', id] });
          return;
        }
        queryClient.setQueryData<Thread>(['thread', id], previous => {
          if (!previous) return previous;
          const recorded = [...(previous.steps ?? [])];
          for (const { step } of updates) {
            const index = recorded.findIndex(existing =>
              existing.stepName === step.stepName && existing.idempotencyKey === step.idempotencyKey
            );
            if (index < 0) recorded.push(step);
            else if ((instant(step.lastUpdatedAt) ?? 0n) >= (instant(recorded[index].lastUpdatedAt) ?? 0n)) recorded[index] = step;
          }
          return {
            ...previous,
            steps: recorded,
            nextSteps: revision === nextRevision ? updates[0].nextSteps ?? previous.nextSteps : previous.nextSteps,
          };
        });
      } catch {
        void queryClient.invalidateQueries({ queryKey: ['thread', id] });
      }
    };
    const refresh = async () => {
      refreshTimer = undefined;
      const steps = [...changedSteps.values()];
      changedSteps.clear();
      const notificationsChanged = refreshNotifications;
      const historyChanged = refreshHistory;
      refreshNotifications = false;
      refreshHistory = false;
      if (fullRefresh || steps.length > 3) {
        nextRevision++;
        fullRefresh = false;
        void queryClient.invalidateQueries({ queryKey: ['thread', id] });
        void queryClient.invalidateQueries({ queryKey: ['threadComparisonFlow', id] });
      } else if (steps.length > 0) {
        await loadChangedSteps(steps);
        void queryClient.invalidateQueries({ queryKey: ['threadComparisonFlow', id] });
      }
      if (notificationsChanged) {
        void queryClient.invalidateQueries({ queryKey: ['threadNotifications', id] });
        void queryClient.invalidateQueries({ queryKey: ['stepViolations', id] });
        void queryClient.invalidateQueries({ queryKey: ['threadComparisonFlow', id] });
      }
      if (historyChanged) void queryClient.invalidateQueries({ queryKey: ['stepHistory', id] });
    };
    const scheduleRefresh = () => {
      if (refreshTimer === undefined) refreshTimer = window.setTimeout(() => { void refresh(); }, 2000);
    };
    const onReady = () => {
      setLiveConnected(true);
      fullRefresh = true;
      scheduleRefresh(); // catch changes between the initial query and subscription
    };
    const onUpdate = (event: Event) => {
      try {
        const update = JSON.parse((event as MessageEvent).data) as { type?: string; stepName?: string; idempotencyKey?: string };
        if (update.type === 'thread.deleted') {
          setThreadDeleted(true);
          setShowEndModal(false);
          setShowDeleteModal(false);
          setShowInviteModal(false);
          disconnect();
          return;
        }
        if (update.type === 'state.step' && update.stepName && update.idempotencyKey !== undefined) {
          refreshHistory = true;
          if (reconcileTimer === undefined) {
            // The archiver writes richer step details asynchronously. Recheck
            // changed steps once after its batch window.
            reconcileTimer = window.setTimeout(() => {
              reconcileTimer = undefined;
              const steps = [...reconcileSteps.values()];
              reconcileSteps.clear();
              if (steps.length > 3) {
                nextRevision++;
                void queryClient.invalidateQueries({ queryKey: ['thread', id] });
              } else if (steps.length > 0) void loadChangedSteps(steps);
              if (hasRulebook) void queryClient.invalidateQueries({ queryKey: ['threadComparisonFlow', id] });
            }, 10000);
          }
          const key = JSON.stringify([update.stepName, update.idempotencyKey]);
          const step = {
            stepName: update.stepName,
            idempotencyKey: update.idempotencyKey,
          };
          changedSteps.set(key, step);
          reconcileSteps.set(key, step);
        } else {
          fullRefresh = true;
          refreshNotifications ||= update.type === 'notifications.thread' || update.type === 'validations.thread' || update.type === 'resync';
          refreshHistory ||= update.type === 'resync';
        }
      } catch {
        fullRefresh = true;
        refreshNotifications = true;
        refreshHistory = true;
      }
      scheduleRefresh();
    };
    const disconnect = () => {
      nextRevision++;
      source?.close();
      source = null;
      if (refreshTimer !== undefined) window.clearTimeout(refreshTimer);
      if (reconcileTimer !== undefined) window.clearTimeout(reconcileTimer);
      refreshTimer = undefined;
      reconcileTimer = undefined;
      changedSteps.clear();
      reconcileSteps.clear();
      fullRefresh = false;
      refreshNotifications = false;
      refreshHistory = false;
      setLiveConnected(false);
    };
    const connect = () => {
      if (document.hidden || source) return;
      source = new EventSource(`${getConfig().engineUrl.replace(/\/+$/, '')}/v1/threads/${encodeURIComponent(id)}/events`, { withCredentials: true });
      source.addEventListener('ready', onReady);
      source.addEventListener('update', onUpdate);
      source.onerror = () => setLiveConnected(false);
    };
    const onVisibilityChange = () => {
      if (document.hidden) disconnect();
      else connect();
    };
    document.addEventListener('visibilitychange', onVisibilityChange);
    connect();
    return () => {
      document.removeEventListener('visibilitychange', onVisibilityChange);
      disconnect();
    };
  }, [id, isLive, hasRulebook, queryClient]);
  const currentStep = thread?.steps?.find(step =>
    step.stepName === selectedStep?.stepName && step.idempotencyKey === selectedStep?.idempotencyKey
  ) ?? selectedStep;
  const currentStepForHistory = thread?.steps?.find(step =>
    step.stepName === selectedStepForHistory?.stepName && step.idempotencyKey === selectedStepForHistory?.idempotencyKey
  ) ?? selectedStepForHistory;
  const currentStepForViolations = thread?.steps?.find(step =>
    step.stepName === selectedStepForViolations?.stepName && step.idempotencyKey === selectedStepForViolations?.idempotencyKey
  ) ?? selectedStepForViolations;


  // Share the comparison query between the full graph and the inline checks.
  const {
    data: comparisonFlow,
    isLoading: comparisonLoading,
    error: comparisonError,
  } = useQuery({
    queryKey: ['threadComparisonFlow', id],
    queryFn: () => graphqlClient.getThreadComparisonFlow(id!),
    enabled: !!id && !threadDeleted && (activeTab === 'comparison' || showRules),
    staleTime: 0,
    refetchOnWindowFocus: false,
  });

  const rules = useMemo(() => thread ? executionRules(thread, comparisonFlow) : new Map<StepStateInfo, StepRules>(), [thread, comparisonFlow]);
  const currentComparisonNode =
    comparisonFlow?.nodes.find(n => n.id === selectedComparisonNode?.id) ?? selectedComparisonNode;

  // Fetch step history only when participants view is opened
  const { data: allStepHistory } = useQuery({
    queryKey: ['allStepHistoryLatest', id],
    queryFn: async () => {
      if (!thread?.steps || thread.steps.length === 0) return [];
      const historyPromises = thread.steps.map(step =>
        graphqlClient.getStepHistory(id!, step.stepName, step.idempotencyKey, 1)
      );
      const results = await Promise.all(historyPromises);
      return results.flat();
    },
    enabled: !!thread?.steps && thread.steps.length > 0 && sidebarView === 'participants',
  });

  // Fetch full notifications only when validations view is opened
  const { data: notifications, isLoading: notificationsLoading } = useQuery({
    queryKey: ['threadNotifications', id],
    queryFn: () => graphqlClient.getThreadNotifications(id!, {
      limit: 100,
    }),
    enabled: !!id && sidebarView === 'validations',
    refetchOnWindowFocus: true,
  });

  // Fetch step-specific violations when violation history view is opened
  const { data: stepViolations, isLoading: stepViolationsLoading } = useQuery({
    queryKey: ['stepViolations', id, selectedStepForViolations?.stepName, selectedStepForViolations?.idempotencyKey],
    queryFn: async () => {
      const result = await graphqlClient.getThreadNotifications(id!, {
        stepName: selectedStepForViolations!.stepName,
        // Don't filter by source - get all notifications for this step
        limit: 100,
      });
      return result;
    },
    enabled: !!id && !!selectedStepForViolations && sidebarView === 'step-violations',
    refetchOnWindowFocus: true,
  });

  if (threadDeleted) {
    return (
      <AppLayout>
        <div className="min-h-screen w-full bg-gray-50 p-4 sm:p-6 lg:p-8">
          <div className="mx-auto mt-12 max-w-lg rounded-2xl border-[3px] border-ink bg-white p-8 text-center shadow-md">
            <div className="mb-4 flex items-end justify-center gap-1"><Referee className="h-24 w-auto" /><RefCard color="yellow" className="mb-12 h-10 w-auto" /></div>
            <h1 className="font-display text-2xl text-ink">This thread was deleted</h1>
            <p className="mt-2 text-sm text-stone-600">
              This thread has been permanently deleted and is no longer available.
            </p>
            <Link
              to="/u/threads"
              className="mt-6 inline-flex items-center justify-center rounded-lg border-[2.5px] border-ink bg-pitch px-5 py-2.5 text-sm font-extrabold text-ink shadow-sm press"
            >
              Back to Threads
            </Link>
          </div>
        </div>
      </AppLayout>
    );
  }

  if (isLoading) {
    return (
      <div role="status" className="flex items-center justify-center min-h-screen bg-cream">
        <div className="animate-spin rounded-full h-12 w-12 border-4 border-ink/15 border-t-ink"><span className="sr-only">Loading thread</span></div>
      </div>
    );
  }

  if (error && !thread) {
    return (
      <div className="flex items-center justify-center min-h-screen">
        <div className="bg-red-50 border-2 border-ink rounded-lg p-6 max-w-md">
          <h2 className="text-red-800 font-semibold mb-2">Error loading thread</h2>
          <p className="text-red-600">{(error as Error).message}</p>
        </div>
      </div>
    );
  }

  if (!thread) {
    return (
      <div className="flex items-center justify-center min-h-screen">
        <div className="text-gray-500">Thread not found</div>
      </div>
    );
  }

  const handleOpenEndModal = () => {
    setEndStatus('cancelled');
    setEndReason('');
    setEndError(null);
    setShowEndModal(true);
  };

  const handleEndThread = async (event: FormEvent) => {
    event.preventDefault();
    if (!thread) return;
    setEnding(true);
    setEndError(null);
    try {
      await api.endThread(thread.id, {
        status: endStatus,
        ...(endReason.trim() ? { reason: endReason.trim() } : {}),
      });
      setShowEndModal(false);
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['thread', id] }),
        queryClient.invalidateQueries({ queryKey: ['threadComparisonFlow', id] }),
      ]);
    } catch (err) {
      setEndError(err instanceof Error ? err.message : 'Failed to end thread');
    } finally {
      setEnding(false);
    }
  };

  const handleOpenInviteModal = () => {
    setInviteRole('');
    setInviteAccessLevel('participant');
    setInviteExpiresIn('24h');
    setInviteError(null);
    setInviteResult(null);
    setInviteCopied(false);
    setInviteCopyError(false);
    setShowInviteModal(true);
  };

  const handleCreateInvite = async (event: FormEvent) => {
    event.preventDefault();
    if (!thread || !inviteRole.trim()) return;
    setInviting(true);
    setInviteError(null);
    try {
      const res = await api.createThreadInvite(thread.id, {
        role: inviteRole.trim(),
        accessLevel: inviteAccessLevel,
        expiresIn: inviteExpiresIn,
      });
      setInviteResult(res);
      setInviteCopied(false);
      setInviteCopyError(false);
    } catch (err) {
      setInviteError(formatTeamError(err, 'Failed to create invite token'));
    } finally {
      setInviting(false);
    }
  };

  const handleCopyInviteToken = async () => {
    if (!inviteResult?.threadToken) return;
    try {
      if (!navigator.clipboard?.writeText) {
        throw new Error('Clipboard API unavailable');
      }
      await navigator.clipboard.writeText(inviteResult.threadToken);
      setInviteCopyError(false);
      setInviteCopied(true);
      window.setTimeout(() => setInviteCopied(false), 2000);
    } catch {
      setInviteCopied(false);
      setInviteCopyError(true);
    }
  };

  const toggleValidations = () => {
    setSidebarView(sidebarView === 'validations' ? null : 'validations');
    setSelectedStep(null);
    setPreviousView(null);
  };

  const showParticipants = () => {
    setSidebarView('participants');
    setSelectedStep(null);
    setPreviousView(null);
  };

  const summary = thread.notificationSummary;
  const openDenials = () => {
    setSelectedComparisonNode(null);
    setSelectedStep(null);
    setSidebarView('comparison-denials');
  };
  const validationCount = summary
    ? (summary.criticalCount ?? 0) + (summary.majorCount ?? 0) +
      (summary.warningCount ?? 0) + (summary.minorCount ?? 0) || summary.validationCount || 0
    : 0;

  return (
    <AppLayout>
      <div className="min-h-screen min-w-0 w-full overflow-x-hidden bg-gray-50 p-4 sm:p-6 lg:p-8">
        <div className="max-w-7xl mx-auto">
          <ThreadHeader
            thread={thread}
            rules={rules}
            liveConnected={liveConnected}
            isRefetching={isRefetching}
            onEndThread={handleOpenEndModal}
            onDeleteThread={() => setShowDeleteModal(true)}
          />
          
          {/* Tabs */}
          <div className="thread-toolbar relative mt-2 flex min-w-0 flex-wrap items-center gap-1 sm:gap-2">
            <TabBar
              label="Thread view"
              value={activeTab}
              onChange={setActiveTab}
              panelId="thread-panel"
              className="relative !w-auto min-w-0"
              items={[
                {
                  value: 'sequence',
                  label: 'Sequence',
                },
                {
                  value: 'comparison',
                  label: (
                    <span className="inline-flex items-center gap-1.5">
                      Compare
                      {((thread.denials?.length ?? 0) > 0 || (thread.nextSteps?.length ?? 0) > 0) && (
                        <span className="compare-count rounded-full border border-ink bg-coral/40 px-1.5 py-0.5 text-[10px] font-extrabold leading-none text-ink">
                          {(thread.denials?.reduce((sum, d) => sum + (d.count || 1), 0) ?? 0) +
                            (thread.nextSteps?.length ?? 0)}
                        </span>
                      )}
                    </span>
                  ),
                  text: 'Comparison Flow',
                },
              ]}
            />

            {hasRulebook && activeTab === 'sequence' && (
              <RulesToggle enabled={showRules} onChange={() => {
                const params = new URLSearchParams(searchParams);
                if (showRules) params.set('rules', 'off');
                else params.delete('rules');
                setSearchParams(params, { replace: true, preventScrollReset: true });
              }} />
            )}
            <OverflowMenu
              className="thread-toolbar-overflow ml-auto shrink-0"
              label="Thread tools"
              variant="plain"
              items={[
                {
                  label: thread.rulebookName
                    ? `Validations${validationCount ? ` (${validationCount})` : ''}`
                    : <span>Validations<span className="block text-xs font-normal">No rulebook attached</span></span>,
                  icon: <AlertTriangle className="h-4 w-4 shrink-0" />,
                  onClick: toggleValidations,
                  disabled: !thread.rulebookName,
                },
                { label: 'Participants', icon: <Users className="h-4 w-4 shrink-0" />, onClick: showParticipants },
                ...(thread.status === 'active' && thread.viewerCanInvite ? [{
                  label: 'Invite a team or party',
                  icon: <UserPlus className="h-4 w-4 shrink-0" />,
                  onClick: handleOpenInviteModal,
                }] : []),
              ]}
            />

            {/* Action Buttons */}
            <div className="thread-toolbar-actions relative ml-auto shrink-0 items-center gap-1">
              <div className="relative group flex-1 sm:flex-none">
                <button
                  onClick={toggleValidations}
                  disabled={!thread.rulebookName}
                  aria-label="Rulebook validations"
                  className={`flex min-h-11 w-full min-w-0 items-center justify-center gap-2 whitespace-nowrap rounded-lg px-2 py-2 text-xs font-medium transition-colors sm:min-h-0 sm:w-auto sm:px-4 sm:text-sm ${
                    thread.rulebookName
                      ? 'text-gray-700 hover:text-gray-900 hover:bg-gray-100'
                      : 'text-gray-400 cursor-not-allowed'
                  }`}
                  title={!thread.rulebookName ? 'Thread is not attached to a rulebook' : ''}
                >
                  <AlertTriangle className="hidden h-4 w-4 shrink-0 sm:block" />
                  <span className="sm:hidden">Checks</span>
                  <span className="hidden sm:inline">Rulebook Validations</span>
                  {validationCount > 0 && (
                    <span className="ml-1 px-2 py-0.5 text-xs font-semibold rounded-full bg-red-200 text-ink ring-2 ring-inset ring-ink">
                      {validationCount}
                    </span>
                  )}
                </button>
                {!thread.rulebookName && (
                  <div className="absolute bottom-full left-1/2 -translate-x-1/2 mb-2 px-3 py-2 bg-ink text-cream text-xs font-bold rounded-lg border-2 border-ink shadow-[3px_3px_0_0_#FFC83D] opacity-0 group-hover:opacity-100 transition-opacity pointer-events-none whitespace-nowrap">
                    Thread is not attached to a rulebook
                    <div className="absolute top-full left-1/2 -translate-x-1/2 -mt-1 border-4 border-transparent border-t-gray-900"></div>
                  </div>
                )}
              </div>
              <button
                onClick={showParticipants}
                className="flex min-h-11 min-w-0 flex-1 items-center justify-center gap-2 whitespace-nowrap rounded-lg px-2 py-2 text-xs font-medium text-gray-700 transition-colors hover:bg-gray-100 hover:text-gray-900 sm:min-h-0 sm:flex-none sm:px-4 sm:text-sm"
              >
                <Users className="hidden h-4 w-4 shrink-0 sm:block" />
                Participants
              </button>
              {thread.status === 'active' && thread.viewerCanInvite && (
                <button
                  type="button"
                  onClick={handleOpenInviteModal}
                  aria-label="Invite a team or party"
                  className="flex min-h-11 min-w-0 flex-1 items-center justify-center gap-2 whitespace-nowrap rounded-lg px-2 py-2 text-xs font-medium text-gray-700 transition-colors hover:bg-gray-100 hover:text-gray-900 sm:min-h-0 sm:flex-none sm:px-4 sm:text-sm"
                >
                  <UserPlus className="hidden h-4 w-4 shrink-0 sm:block" />
                  <span className="sm:hidden">Invite</span>
                  <span className="hidden sm:inline">Invite a team / party</span>
                </button>
              )}
            </div>
          </div>
          
          {/* Tab Content */}
          <div id="thread-panel" role="tabpanel" aria-label="Thread content" className="mt-3">
            {activeTab === 'sequence' ? (
              <>
                <SequenceView
                  key={thread.id}
                  thread={thread}
                  rules={rules}
                  showRules={showRules}
                  selectedService={selectedService}
                  onServiceSelect={setSelectedService}
                  onStepClick={step => {
                    setSelectedStep(step);
                    setSidebarView('step');
                  }}
                />
                {hasRulebook && (
                  <ThreadRules thread={thread} show={showRules} timers={comparisonFlow?.timers}
                    loading={comparisonLoading} error={!!comparisonError} onDenials={openDenials} />
                )}
              </>
            ) : (
              <ThreadComparisonFlowView
                flow={comparisonFlow}
                isLoading={comparisonLoading}
                error={comparisonError instanceof Error ? comparisonError : null}
                selectedService={selectedService}
                onNodeSelect={(node) => {
                  const meta = node.metadata ?? {};
                  const hasAttachedRules = Array.isArray(meta.rules) && meta.rules.length > 0;
                  if (
                    node.kind === 'step' &&
                    node.actual &&
                    !hasAttachedRules &&
                    Number(meta.violationCount ?? 0) === 0 &&
                    Number(meta.denialCount ?? 0) === 0 &&
                    !meta.nextMode &&
                    node.expected
                  ) {
                    const matched = (thread.steps ?? []).find(
                      s =>
                        s.stepName === (meta.stepName ?? node.label) &&
                        (!meta.idempotencyKey || s.idempotencyKey === meta.idempotencyKey),
                    );
                    if (matched) {
                      setSelectedStep(matched);
                      setSelectedComparisonNode(null);
                      setSidebarView('step');
                      return;
                    }
                  }
                  setSelectedComparisonNode(node);
                  setSelectedStep(null);
                  setPreviousView(null);
                  setSidebarView('comparison-node');
                }}
                onOpenOmitted={() => {
                  setSelectedComparisonNode(null);
                  setSelectedStep(null);
                  setSidebarView('comparison-omitted');
                }}
                onOpenDenials={openDenials}
              />
            )}
          </div>
        </div>

        {/* Right Sidebar */}
        {sidebarView === 'step' && currentStep && (
          <RightSidebar
            isOpen={true}
            onClose={() => {
              setSidebarView(null);
              setSelectedStep(null);
              setPreviousView(null);
            }}
            title="Step Details"
            width="lg"
          >
            {showRules && <RuleDetails rules={rules.get(currentStep)} />}
            <StepDetailContent
              step={currentStep}
              threadId={id!}
              showContext={showContext}
              onToggleContext={() => setShowContext(!showContext)}
              validations={rules.get(currentStep)?.validations ?? []}
              onShowHistory={(step) => setSelectedStepForHistory(step)}
              onShowSubState={(subSteps, stepName, stepStartedAt) => {
                setSelectedSubSteps({subSteps, stepName, stepStartedAt});
              }}
              onShowViolations={(step) => {
                setSelectedStepForViolations(step);
                setPreviousView('step');
                setSidebarView('step-violations');
              }}
            />
          </RightSidebar>
        )}

        {sidebarView === 'validations' && (
          <RightSidebar
            isOpen={true}
            onClose={() => {
              setSidebarView(null);
              setPreviousView(null);
            }}
            title="Validation Results"
            width="lg"
          >
            <ValidationResultsView 
              notifications={notifications || []}
              notificationsLoading={notificationsLoading}
              notificationSummary={thread.notificationSummary}
              severityFilter={severityFilter}
              onSeverityFilterChange={setSeverityFilter}
              onNotificationClick={(notif) => setSelectedNotification(notif)}
            />
          </RightSidebar>
        )}

        {/* Notification Detail Sidebar */}
        {selectedNotification && (
          <RightSidebar
            isOpen={true}
            onClose={() => {
              setSelectedNotification(null);
              // Restore violation history if we came from there
              if (previousView === 'step-violations' && selectedStepForViolations) {
                setSidebarView('step-violations');
                setPreviousView(null);
              }
            }}
            title={
              <div className="flex items-center gap-3">
                <button
                  onClick={() => {
                    setSelectedNotification(null);
                    // Restore violation history if we came from there
                    if (previousView === 'step-violations' && selectedStepForViolations) {
                      setSidebarView('step-violations');
                      setPreviousView(null);
                    }
                  }}
                  className="flex items-center gap-1 text-sm text-gray-600 hover:text-gray-900 transition-colors"
                >
                  <ChevronRight className="w-4 h-4 rotate-180" />
                  Back
                </button>
                <span className="text-gray-300">|</span>
                <span>Notification Details</span>
              </div>
            }
            width="lg"
          >
            <NotificationDetailView notification={selectedNotification} />
          </RightSidebar>
        )}

        {/* Step History Layered Sidebar */}
        {currentStepForHistory && (
          <RightSidebar
            isOpen={true}
            onClose={() => setSelectedStepForHistory(null)}
            title={
              <div className="flex items-center gap-3">
                <button
                  onClick={() => setSelectedStepForHistory(null)}
                  className="flex items-center gap-1 text-sm text-gray-600 hover:text-gray-900 transition-colors"
                >
                  <ChevronRight className="w-4 h-4 rotate-180" />
                  Back
                </button>
                <span className="text-gray-300">|</span>
                <span>Step History</span>
              </div>
            }
            width="lg"
          >
            <StepHistoryContent 
              step={currentStepForHistory}
              threadId={id!}
            />
          </RightSidebar>
        )}

        {sidebarView === 'step-validations' && currentStep && (
          <RightSidebar
            isOpen={true}
            onClose={() => {
              setSidebarView(null);
              setPreviousView(null);
              setSelectedStep(null);
            }}
            title={
              <div className="flex items-center gap-2">
                <button
                  onClick={() => {
                    setSelectedStep(currentStep);
                    setSidebarView(previousView);
                    setPreviousView(null);
                  }}
                  className="flex items-center gap-1 text-sm text-gray-600 hover:text-gray-900 transition-colors"
                >
                  <ChevronRight className="w-4 h-4 rotate-180" />
                  Back
                </button>
                <span className="text-gray-300">|</span>
                <span>Validations: {currentStep.stepName}</span>
              </div>
            }
            width="lg"
          >
            <StepValidationResultsView 
              step={currentStep}
              validations={thread.validationResults || []}
            />
          </RightSidebar>
        )}

        {sidebarView === 'step-violations' && currentStepForViolations && (
          <RightSidebar
            isOpen={true}
            onClose={() => {
              setSidebarView(null);
              setPreviousView(null);
              setSelectedStepForViolations(null);
            }}
            title={
              <div className="flex items-center gap-2 min-w-0">
                <button
                  onClick={() => {
                    setSidebarView('step');
                    setPreviousView(null);
                    setSelectedStepForViolations(null);
                  }}
                  className="flex items-center gap-1 text-sm text-gray-600 hover:text-gray-900 transition-colors flex-shrink-0"
                >
                  <ChevronRight className="w-4 h-4 rotate-180" />
                  Back
                </button>
                <span className="text-gray-300 flex-shrink-0">|</span>
                <span className="truncate" title={`Violation History: ${currentStepForViolations.stepName}`}>
                  Violation History: {currentStepForViolations.stepName}
                </span>
              </div>
            }
            width="lg"
          >
            <ValidationResultsView 
              notifications={stepViolations || []}
              notificationsLoading={stepViolationsLoading}
              notificationSummary={undefined}
              severityFilter={new Set(['critical', 'major', 'warning', 'minor', 'info', 'unclassified'])}
              onSeverityFilterChange={() => {}}
              onNotificationClick={(notif) => {
                setSelectedNotification(notif);
                // Close violation history sidebar to prevent z-index stacking
                setPreviousView('step-violations');
                setSidebarView(null);
              }}
            />
          </RightSidebar>
        )}

        {sidebarView === 'participants' && (
          <RightSidebar
            isOpen={true}
            onClose={() => {
              setSidebarView(null);
              setPreviousView(null);
            }}
            title="Thread Participants"
            width="md"
          >
            <ParticipantsView
              threadId={id!}
              steps={thread.steps || []}
              stepHistory={allStepHistory}
              selectedService={selectedService}
              onServiceSelect={(service) => {
                setSelectedService(service);
                setSidebarView(null);
              }}
            />
          </RightSidebar>
        )}

        {sidebarView === 'comparison-node' && currentComparisonNode && comparisonFlow && (
          <RightSidebar
            isOpen={true}
            onClose={() => {
              setSidebarView(null);
              setSelectedComparisonNode(null);
              setPreviousView(null);
            }}
            title={
              currentComparisonNode.kind === 'rule'
                ? 'Rule Comparison'
                : currentComparisonNode.kind === 'job'
                  ? 'Job Comparison'
                  : currentComparisonNode.kind === 'event'
                    ? 'Lifecycle Event'
                    : 'Step Comparison'
            }
            width="lg"
          >
            <ComparisonNodeDetail
              node={currentComparisonNode}
              jobRuns={comparisonFlow.jobRuns}
              timers={comparisonFlow.timers}
              onOpenActualStep={(stepName, idempotencyKey) => {
                const matched = (thread.steps ?? []).find(
                  s => s.stepName === stepName && (!idempotencyKey || s.idempotencyKey === idempotencyKey),
                );
                if (matched) {
                  setSelectedStep(matched);
                  setSidebarView('step');
                }
              }}
            />
          </RightSidebar>
        )}

        {sidebarView === 'comparison-omitted' && comparisonFlow && (
          <RightSidebar
            isOpen={true}
            onClose={() => setSidebarView(null)}
            title="Omitted Steps"
            width="md"
          >
            <OmittedStepsDetail
              omittedSteps={comparisonFlow.omittedSteps}
              rulebooks={comparisonFlow.rulebooks}
            />
          </RightSidebar>
        )}

        {sidebarView === 'comparison-denials' && (
          <RightSidebar
            isOpen={true}
            onClose={() => setSidebarView(null)}
            title="Denied Step Attempts"
            width="md"
          >
            <DenialsListDetail denials={(activeTab === 'comparison' ? comparisonFlow?.denials : thread.denials) ?? []} />
          </RightSidebar>
        )}

        {/* Sub State Sidebar - Nested overlay */}
        {selectedSubSteps && (
          <SubStateSidebar
            subSteps={selectedSubSteps.subSteps}
            stepName={selectedSubSteps.stepName}
            stepStartedAt={selectedSubSteps.stepStartedAt}
            onClose={() => setSelectedSubSteps(null)}
            onBack={() => setSelectedSubSteps(null)}
          />
        )}

        {/* End Thread Confirmation Dialog */}
        {showEndModal && thread.status === 'active' && can('thread.end') && (
          <div
            role="dialog"
            aria-modal="true"
            aria-label="End active thread"
            className="fixed inset-0 z-[100] flex items-center justify-center bg-stone-950/50 p-4"
            onClick={(e) => {
              if (e.target === e.currentTarget && !ending) setShowEndModal(false);
            }}
          >
            <div className="max-h-[90vh] w-full max-w-md overflow-y-auto rounded-2xl border-[3px] border-ink bg-white p-6 shadow-2xl">
              <div className="mb-4 flex items-start justify-between gap-4">
                <div className="flex items-center gap-2.5">
                  <div className="flex h-10 w-10 shrink-0 items-center justify-center rounded-xl border-2 border-ink bg-sun text-ink shadow-sm">
                    <StopCircle className="h-5 w-5" />
                  </div>
                  <div>
                    <h2 className="text-lg font-semibold tracking-tight text-stone-900">End thread</h2>
                    <p className="text-xs text-stone-500">
                      Mark this active thread as finished.
                    </p>
                  </div>
                </div>
                <button
                  type="button"
                  disabled={ending}
                  onClick={() => setShowEndModal(false)}
                  aria-label="Close end thread dialog"
                  className="rounded-lg p-1 text-stone-400 hover:bg-stone-100 hover:text-stone-700 disabled:opacity-50"
                >
                  <X className="h-5 w-5" />
                </button>
              </div>

              <form onSubmit={handleEndThread} className="space-y-4">
                <div>
                  <span className="mb-2 block text-xs font-semibold uppercase tracking-wide text-stone-600">
                    Final status
                  </span>
                  <div className="grid grid-cols-2 gap-2">
                    {(['cancelled', 'completed'] as const).map((statusOption) => (
                      <label
                        key={statusOption}
                        className={`flex cursor-pointer items-center gap-2 rounded-xl border-2 px-3 py-2.5 text-sm font-semibold capitalize transition ${
                          endStatus === statusOption
                            ? 'border-ink bg-sun-light text-ink shadow-sm'
                            : 'border-ink/25 bg-white text-stone-700 hover:border-ink'
                        }`}
                      >
                        <input
                          type="radio"
                          name="endThreadStatus"
                          value={statusOption}
                          checked={endStatus === statusOption}
                          disabled={ending}
                          onChange={() => setEndStatus(statusOption)}
                          className="h-4 w-4"
                        />
                        {statusOption}
                      </label>
                    ))}
                  </div>
                </div>

                <div>
                  <label htmlFor="end-thread-reason" className="block text-xs font-semibold uppercase tracking-wide text-stone-600">
                    Reason (optional)
                  </label>
                  <textarea
                    id="end-thread-reason"
                    rows={3}
                    maxLength={500}
                    value={endReason}
                    disabled={ending}
                    onChange={(e) => setEndReason(e.target.value)}
                    placeholder="Optional reason for ending this thread..."
                    className="mt-2 block w-full resize-none rounded-lg border-2 border-ink bg-white px-3 py-2 text-sm text-stone-900 outline-none focus:border-ink focus:ring-[3px] focus:ring-cloud-dark disabled:bg-stone-100"
                  />
                </div>

                {endError && (
                  <div role="alert">
                    <Alert type="error" message={endError} />
                  </div>
                )}

                <div className="flex flex-wrap justify-end gap-3 border-t border-stone-100 pt-4">
                  <button
                    type="button"
                    disabled={ending}
                    onClick={() => setShowEndModal(false)}
                    className="rounded-lg border-2 border-ink bg-white px-4 py-2 text-sm font-extrabold text-ink shadow-sm hover:bg-stone-50 disabled:opacity-50 press"
                  >
                    Cancel
                  </button>
                  <button
                    type="submit"
                    disabled={ending}
                    className="inline-flex items-center gap-2 rounded-lg border-[2.5px] border-ink bg-sun px-4 py-2 text-sm font-extrabold text-ink shadow-sm disabled:opacity-50 press"
                  >
                    {ending ? (
                      <>
                        <Loader2 className="h-4 w-4 animate-spin" />
                        Ending…
                      </>
                    ) : (
                      'End thread'
                    )}
                  </button>
                </div>
              </form>
            </div>
          </div>
        )}

        {/* Invite a team / party Modal */}
        {showInviteModal && thread.status === 'active' && thread.viewerCanInvite && (
          <div
            role="dialog"
            aria-modal="true"
            aria-label="Invite a team or party"
            className="fixed inset-0 z-[100] flex items-center justify-center bg-stone-950/50 p-4"
            onClick={(e) => {
              if (e.target === e.currentTarget && !inviting) setShowInviteModal(false);
            }}
          >
            <div className="max-h-[90vh] w-full max-w-lg overflow-y-auto rounded-2xl border-[3px] border-ink bg-white p-6 shadow-2xl">
              <div className="mb-4 flex items-start justify-between gap-4">
                <div className="flex items-center gap-2.5">
                  <div className="flex h-10 w-10 shrink-0 items-center justify-center rounded-xl border-2 border-ink bg-mint text-ink shadow-sm">
                    <UserPlus className="h-5 w-5" />
                  </div>
                  <div>
                    <h2 className="text-lg font-semibold tracking-tight text-stone-900">Invite a team / party</h2>
                    <p className="text-xs text-stone-500">
                      Generate a signed token for another team or service to join this thread.
                    </p>
                  </div>
                </div>
                <button
                  type="button"
                  disabled={inviting}
                  onClick={() => setShowInviteModal(false)}
                  aria-label="Close invite dialog"
                  className="rounded-lg p-1 text-stone-400 hover:bg-stone-100 hover:text-stone-700 disabled:opacity-50"
                >
                  <X className="h-5 w-5" />
                </button>
              </div>

              {inviteResult ? (
                <div className="space-y-4">
                  <div className="rounded-xl border-2 border-ink bg-cream p-4">
                    <div className="mb-2 flex items-center justify-between gap-2">
                      <span className="text-xs font-semibold uppercase tracking-wide text-stone-700">
                        Thread invite token
                      </span>
                      <button
                        type="button"
                        onClick={() => void handleCopyInviteToken()}
                        className="inline-flex items-center gap-1.5 rounded-lg border-2 border-ink bg-white px-2.5 py-1 text-xs font-extrabold text-ink shadow-sm hover:bg-stone-50 press"
                      >
                        {inviteCopied ? <Check className="h-3.5 w-3.5 text-emerald-700" /> : <Copy className="h-3.5 w-3.5" />}
                        {inviteCopied ? 'Copied' : 'Copy'}
                      </button>
                    </div>
                    <code className="block max-h-28 overflow-y-auto break-all rounded-lg border-2 border-ink bg-white px-3 py-2 font-mono text-xs text-stone-900 select-all">
                      {inviteResult.threadToken}
                    </code>
                    {inviteCopyError && (
                      <div role="alert" className="mt-2">
                        <Alert type="error" message="Could not copy automatically. Select the token above and copy it manually." />
                      </div>
                    )}
                    {inviteResult.expiresAt > 0 && (
                      <p className="mt-2 text-xs text-stone-600">
                        Expires {new Date(inviteResult.expiresAt * 1000).toLocaleString()}
                      </p>
                    )}
                  </div>

                  <div className="rounded-xl border-2 border-ink bg-stone-50 p-3 text-xs leading-5 text-stone-700 space-y-1.5">
                    <p className="font-semibold text-stone-900">How to join with this token</p>
                    <p>
                      <span className="font-semibold text-stone-900">JS / TS:</span>{' '}
                      <code className="rounded bg-white px-1.5 py-0.5 font-mono text-stone-900">
                        await connection.join(token)
                      </code>
                    </p>
                    <p>
                      <span className="font-semibold text-stone-900">Python:</span>{' '}
                      <code className="rounded bg-white px-1.5 py-0.5 font-mono text-stone-900">
                        await connection.join(token=token)
                      </code>
                    </p>
                    <p>
                      <span className="font-semibold text-stone-900">Go:</span>{' '}
                      <code className="rounded bg-white px-1.5 py-0.5 font-mono text-stone-900">
                        conn.Join(ctx, threadify.WithJoinToken(token))
                      </code>
                    </p>
                    <p>
                      <span className="font-semibold text-stone-900">OpenTelemetry:</span> set span attribute{' '}
                      <code className="rounded bg-white px-1.5 py-0.5 font-mono text-stone-900">
                        threadify.thread_token
                      </code>
                    </p>
                  </div>

                  <div className="flex flex-wrap justify-end gap-3 border-t border-stone-100 pt-4">
                    <button
                      type="button"
                      onClick={() => {
                        setInviteResult(null);
                        setInviteError(null);
                        setInviteCopied(false);
                        setInviteCopyError(false);
                      }}
                      className="rounded-lg border-2 border-ink bg-white px-4 py-2 text-sm font-extrabold text-ink hover:bg-stone-100 press"
                    >
                      Create another
                    </button>
                    <button
                      type="button"
                      onClick={() => setShowInviteModal(false)}
                      className="rounded-lg border-[2.5px] border-ink bg-pitch px-4 py-2 text-sm font-extrabold text-ink shadow-sm press"
                    >
                      Done
                    </button>
                  </div>
                </div>
              ) : (
                <form onSubmit={handleCreateInvite} className="space-y-4">
                  <div>
                    <label htmlFor="invite-role" className="block text-xs font-semibold uppercase tracking-wide text-stone-600">
                      Role <span className="text-red-600">*</span>
                    </label>
                    <input
                      id="invite-role"
                      type="text"
                      required
                      aria-describedby="invite-role-hint"
                      maxLength={100}
                      value={inviteRole}
                      disabled={inviting}
                      onChange={(e) => setInviteRole(e.target.value)}
                      placeholder="e.g. reviewer, support"
                      className="mt-2 block w-full rounded-lg border-2 border-ink bg-white px-3 py-2 text-sm text-stone-900 outline-none focus:border-ink focus:ring-[3px] focus:ring-cloud-dark disabled:bg-stone-100"
                    />
                    <p id="invite-role-hint" className="mt-1.5 text-xs text-stone-500">
                      The role the invited party plays on this thread. Each role can be held by one party.
                    </p>
                  </div>

                  <div>
                    <label htmlFor="invite-access-level" className="block text-xs font-semibold uppercase tracking-wide text-stone-600">
                      Access level
                    </label>
                    <select
                      id="invite-access-level"
                      value={inviteAccessLevel}
                      disabled={inviting}
                      onChange={(e) => setInviteAccessLevel(e.target.value as 'participant' | 'observer' | 'external')}
                      className="mt-2 block w-full rounded-lg border-2 border-ink bg-white px-3 py-2 text-sm text-stone-900 outline-none focus:border-ink focus:ring-[3px] focus:ring-cloud-dark disabled:bg-stone-100"
                    >
                      <option value="participant">Participant</option>
                      <option value="observer">Observer</option>
                      <option value="external">External</option>
                    </select>
                  </div>

                  <div>
                    <label htmlFor="invite-expires-in" className="block text-xs font-semibold uppercase tracking-wide text-stone-600">
                      Expires in
                    </label>
                    <select
                      id="invite-expires-in"
                      value={inviteExpiresIn}
                      disabled={inviting}
                      onChange={(e) => setInviteExpiresIn(e.target.value as '1h' | '24h' | '72h' | '7d')}
                      className="mt-2 block w-full rounded-lg border-2 border-ink bg-white px-3 py-2 text-sm text-stone-900 outline-none focus:border-ink focus:ring-[3px] focus:ring-cloud-dark disabled:bg-stone-100"
                    >
                      <option value="1h">1h</option>
                      <option value="24h">24h</option>
                      <option value="72h">72h</option>
                      <option value="7d">7d</option>
                    </select>
                  </div>

                  {inviteError && (
                    <div role="alert">
                      <Alert type="error" message={inviteError} />
                    </div>
                  )}

                  <div className="flex flex-wrap justify-end gap-3 border-t border-stone-100 pt-4">
                    <button
                      type="button"
                      disabled={inviting}
                      onClick={() => setShowInviteModal(false)}
                      className="rounded-lg border-2 border-ink bg-white px-4 py-2 text-sm font-extrabold text-ink hover:bg-stone-100 disabled:opacity-50 press"
                    >
                      Cancel
                    </button>
                    <button
                      type="submit"
                      disabled={inviting || !inviteRole.trim()}
                      className="inline-flex items-center gap-2 rounded-lg border-[2.5px] border-ink bg-pitch px-4 py-2 text-sm font-extrabold text-ink shadow-sm disabled:opacity-50 press"
                    >
                      {inviting ? (
                        <>
                          <Loader2 className="h-4 w-4 animate-spin" />
                          Creating…
                        </>
                      ) : (
                        'Create invite token'
                      )}
                    </button>
                  </div>
                </form>
              )}
            </div>
          </div>
        )}

        <DeleteThreadsModal
          open={showDeleteModal}
          onClose={() => setShowDeleteModal(false)}
          mode="ids"
          ids={[thread.id]}
          defaultIncludeRunning={thread.status === 'active'}
          onDeleted={() => {
            setShowDeleteModal(false);
            queryClient.removeQueries({ queryKey: ['thread', id] });
            navigate('/u/threads');
          }}
        />
      </div>
    </AppLayout>
  );
}
