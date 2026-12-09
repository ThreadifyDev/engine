import { useState, useEffect } from 'react';
import { Key, Check, GitBranch, BookOpen, Fingerprint, ArrowRight } from 'lucide-react';
import { useQueryClient } from '@tanstack/react-query';
import { api } from '~/lib/api';
import { apiKeyExpiryParams, availableServiceAccounts, defaultServiceAccountSelection, localToday } from '~/lib/api-key-creation';
import { useServiceAccountRoles } from '~/hooks/useRoles';
import { resolveTeamRef, useTeams } from '~/hooks/useTeams';
import Alert, { isCreditError } from '~/components/Alert';
import { TeamChip } from '~/components/TeamChip';
import { TeamSelect } from '~/components/TeamSelect';
import ThreadsSdkGuide from '~/components/thread/ThreadsSdkGuide';
import { useNavigate } from 'react-router';
import { useSession } from '~/components/SessionProvider';
import { formatTeamError } from '~/lib/team-errors';

export function APIKeysTab() {
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const { user, can } = useSession();
  const canCreateKey = can('apikey.create');
  const canDeleteKey = can('apikey.delete');
  const canReadServiceAccounts = can('serviceaccount.read');
  const canCreateServiceAccount = can('serviceaccount.create');
  const canAssignTeam = can('team.assign');
  const { roles, isLoading: rolesLoading } = useServiceAccountRoles();
  const { activeTeams, defaultTeam, isLoading: teamsLoading, invalidate: invalidateTeams } = useTeams({
    enabled: canAssignTeam,
  });
  const [apiKeys, setApiKeys] = useState<any[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');
  const [showCreateModal, setShowCreateModal] = useState(false);
  const [newKeyName, setNewKeyName] = useState('');
  const [expiresIn, setExpiresIn] = useState<string>('never');
  const [customExpiryDate, setCustomExpiryDate] = useState('');
  const [createdKey, setCreatedKey] = useState<string | null>(null);
  const [creating, setCreating] = useState(false);
  const [copySuccess, setCopySuccess] = useState(false);
  const [createServiceAccount, setCreateServiceAccount] = useState(false);
  const [serviceAccountRole, setServiceAccountRole] = useState('standard_service');
  const [serviceAccountTeamId, setServiceAccountTeamId] = useState('');
  const [serviceAccounts, setServiceAccounts] = useState<any[]>([]);
  const [serviceAccountsLoading, setServiceAccountsLoading] = useState(true);
  const [serviceAccountsError, setServiceAccountsError] = useState('');
  const [selectedServiceAccountId, setSelectedServiceAccountId] = useState<string>('');
  const activeServiceAccounts = availableServiceAccounts(serviceAccounts);
  const currentUserTeam = resolveTeamRef(user?.team_id ?? user?.team?.id, {}, user);
  const preferredTeamId = canAssignTeam ? (user?.team_id || defaultTeam?.id || '') : '';
  const effectiveServiceAccountTeamId = canAssignTeam
    ? (serviceAccountTeamId || preferredTeamId)
    : '';

  // Set default role when roles are loaded
  useEffect(() => {
    if (roles.length > 0 && serviceAccountRole === 'standard_service') {
      const defaultRole = roles.find(r => r.value === 'standard_service')?.value || roles[0].value;
      setServiceAccountRole(defaultRole);
    }
  }, [roles, serviceAccountRole]);

  useEffect(() => {
    fetchAPIKeys();
    if (canReadServiceAccounts) {
      fetchServiceAccounts();
    } else {
      setServiceAccountsLoading(false);
    }

    // Listen for create button click from parent
    const handleCreate = () => {
      if (canCreateKey) openCreateModal();
    };
    window.addEventListener('create-api-key', handleCreate);
    return () => window.removeEventListener('create-api-key', handleCreate);
  }, [canCreateKey, canReadServiceAccounts]);

  const fetchServiceAccounts = async () => {
    setServiceAccountsLoading(true);
    setServiceAccountsError('');
    try {
      const response = await api.listServiceAccounts();
      const accounts = response.service_accounts || [];
      const defaultSelection = defaultServiceAccountSelection(accounts);
      setServiceAccounts(accounts);
      setCreateServiceAccount(canCreateServiceAccount && defaultSelection.createNew);
      setSelectedServiceAccountId(defaultSelection.selectedId);
    } catch (err) {
      console.error('Failed to load service accounts:', err);
      setServiceAccountsError('Could not load service accounts. Try again before creating a key.');
    } finally {
      setServiceAccountsLoading(false);
    }
  };

  const openCreateModal = () => {
    setError('');
    setServiceAccountTeamId('');
    setShowCreateModal(true);
    void fetchServiceAccounts();
  };

  const fetchAPIKeys = async () => {
    try {
      setLoading(true);
      const response = await api.listAPIKeys();
      setApiKeys(response.api_keys || []);
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to load API keys');
    } finally {
      setLoading(false);
    }
  };

  const handleCreateKey = async (e: React.FormEvent) => {
    e.preventDefault();
    if (createServiceAccount && canAssignTeam && teamsLoading) return;
    setError('');
    setCreating(true);

    try {
      const response = await api.createAPIKey({
        name: newKeyName,
        ...apiKeyExpiryParams(expiresIn, customExpiryDate),
        service_account_id: !createServiceAccount && selectedServiceAccountId ? selectedServiceAccountId : undefined,
        create_service_account: createServiceAccount,
        service_account_role: createServiceAccount ? serviceAccountRole : undefined,
        team_id:
          createServiceAccount && canAssignTeam && effectiveServiceAccountTeamId
            ? effectiveServiceAccountTeamId
            : undefined,
      });

      setCreatedKey(response.key);
      setNewKeyName('');
      setExpiresIn('never');
      setCustomExpiryDate('');
      setServiceAccountRole('standard_service');
      setServiceAccountTeamId('');
      await Promise.all([
        fetchAPIKeys(),
        fetchServiceAccounts(),
        ...(createServiceAccount
          ? [invalidateTeams(), queryClient.invalidateQueries({ queryKey: ['serviceAccounts'] })]
          : []),
      ]);
    } catch (err) {
      setError(formatTeamError(err, 'Failed to create API key'));
    } finally {
      setCreating(false);
    }
  };

  const handleRevokeKey = async (keyId: string, keyName: string) => {
    if (!confirm(`Are you sure you want to revoke "${keyName}"? This action cannot be undone.`)) {
      return;
    }

    try {
      await api.revokeAPIKey(keyId);
      await fetchAPIKeys();
    } catch (err) {
      setError(formatTeamError(err, 'Failed to revoke API key'));
    }
  };

  const copyToClipboard = async (text: string) => {
    try {
      if (!navigator.clipboard?.writeText) {
        throw new Error('Clipboard API unavailable');
      }
      await navigator.clipboard.writeText(text);
      setCopySuccess(true);
      setTimeout(() => setCopySuccess(false), 2000);
    } catch {
      setError('Could not copy automatically. Select the key and copy it manually.');
    }
  };

  const formatDate = (dateString?: string) => {
    if (!dateString) return 'Never';
    return new Date(dateString).toLocaleDateString('en-US', {
      year: 'numeric',
      month: 'short',
      day: 'numeric',
    });
  };

  const getServiceAccountName = (serviceAccountId?: string) => {
    if (!serviceAccountId) return 'N/A';
    const account = serviceAccounts.find(sa => sa.id === serviceAccountId);
    return account ? account.name : 'Unknown';
  };

  return (
    <div>
      {/* Copy Success Notification */}
      {copySuccess && (
        <div role="status" className="fixed right-4 top-4 z-50 flex items-center gap-2 rounded-xl border-[3px] border-ink bg-mint px-4 py-3 text-sm font-bold text-ink shadow-md">
          <Check className="w-4 h-4" /> Copied to clipboard!
        </div>
      )}

      {/* Error Message */}
      {error && !showCreateModal && (
        <Alert
          type="error"
          message={error}
          className="mb-6"
          action={
            isCreditError(error)
              ? { label: 'Go to Billing', onClick: () => navigate('/u/settings?tab=billing'), variant: 'primary' }
              : undefined
          }
        />
      )}

      {/* API Keys List */}
      {loading ? (
        <div role="status" className="space-y-3 rounded-2xl border-[3px] border-ink bg-white p-6">
          {[0, 1, 2].map(item => <div key={item} className="h-14 animate-pulse rounded-lg bg-stone-100" />)}
          <span className="sr-only">Loading API keys</span>
        </div>
      ) : apiKeys.length === 0 ? (
        <div className="rounded-2xl border-[3px] border-ink bg-white px-6 py-16 text-center shadow-md">
          <div className="flex justify-center mb-4">
            <div className="rounded-2xl border-[2.5px] border-ink bg-sun p-4 shadow-sm">
              <Key className="h-6 w-6 text-ink" strokeWidth={2.4} />
            </div>
          </div>
          <h3 className="mb-2 font-display text-xl text-ink">No API keys yet</h3>
          <p className="mb-6 text-sm text-stone-500">
            Create your first API key to start using the Threadify API
          </p>
          {canCreateKey && (
            <button
              onClick={openCreateModal}
              className="rounded-lg bg-pitch px-4 py-2.5 text-sm font-extrabold text-ink border-[2.5px] border-ink shadow-sm press"
            >
              Create Your First API Key
            </button>
          )}
        </div>
      ) : (
        <div className="max-w-full overflow-x-auto rounded-2xl border-[3px] border-ink bg-white shadow-md">
          <table className="stack-table w-full">
            <thead className="border-b-2 border-ink bg-cream">
              <tr>
                <th className="px-6 py-3 text-left text-xs font-semibold uppercase tracking-wide text-stone-500">Name</th>
                <th className="px-6 py-3 text-left text-xs font-semibold uppercase tracking-wide text-stone-500">Key</th>
                <th className="px-6 py-3 text-left text-xs font-semibold uppercase tracking-wide text-stone-500">Service Account</th>
                <th className="px-6 py-3 text-left text-xs font-semibold uppercase tracking-wide text-stone-500">Last Used</th>
                <th className="px-6 py-3 text-left text-xs font-semibold uppercase tracking-wide text-stone-500">Expires</th>
                <th className="px-6 py-3 text-left text-xs font-semibold uppercase tracking-wide text-stone-500">Created</th>
                {canDeleteKey && <th className="px-6 py-3 text-right text-xs font-semibold uppercase tracking-wide text-stone-500">Actions</th>}
              </tr>
            </thead>
            <tbody>
              {apiKeys.map((key, index) => (
                <tr
                  key={key.id}
                  className={`hover:bg-stone-50 transition-colors ${
                    index !== apiKeys.length - 1 ? 'border-b border-stone-100' : ''
                  }`}
                >
                  <td className="px-6 py-4 font-medium text-gray-900">{key.name}</td>
                  <td data-label="Key" className="px-6 py-4">
                    <code className="text-sm rounded-md bg-stone-100 px-2 py-1 font-mono text-gray-700">
                      {key.key_prefix}...
                    </code>
                  </td>
                  <td data-label="Service account" className="px-6 py-4 text-sm text-gray-600">
                    {getServiceAccountName(key.service_account_id)}
                  </td>
                  <td data-label="Last used" className="px-6 py-4 text-sm text-gray-600">
                    {formatDate(key.last_used_at)}
                  </td>
                  <td data-label="Expires" className="px-6 py-4 text-sm text-gray-600">
                    {formatDate(key.expires_at)}
                  </td>
                  <td data-label="Created" className="px-6 py-4 text-sm text-gray-600">
                    {formatDate(key.created_at)}
                  </td>
                  {canDeleteKey && (
                    <td data-label="Actions" className="px-6 py-4 text-right">
                      <button
                        onClick={() => handleRevokeKey(key.id, key.name)}
                        className="text-red-700 hover:text-red-800 font-medium transition-colors text-sm"
                      >
                        Revoke
                      </button>
                    </td>
                  )}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}

      {/* Create Modal */}
      {showCreateModal && canCreateKey && (
        <div role="dialog" aria-modal="true" aria-label="Create API key" className="fixed inset-0 z-[100] flex items-center justify-center bg-stone-950/50 p-4">
          <div className={`max-h-[90vh] w-full overflow-y-auto rounded-2xl border-[3px] border-ink bg-white p-6 shadow-2xl sm:p-8 ${createdKey ? 'max-w-2xl' : 'max-w-lg'}`}>
            <h2 className="mb-6 text-xl font-semibold tracking-tight text-stone-900">
              Create API Key
            </h2>

            {createdKey ? (
              <div className="space-y-5">
                <div className="rounded-xl border-2 border-ink bg-emerald-50 p-4">
                  <p className="text-green-800 font-semibold mb-2 flex items-center gap-1">
                    <Check className="w-4 h-4" /> API Key Created!
                  </p>
                  <p className="text-sm text-green-700 mb-4">
                    Copy this key now. You won&apos;t be able to see it again.
                  </p>
                  <div className="flex gap-2">
                    <code className="flex-1 bg-white border-2 border-ink px-3 py-2 text-sm break-all rounded font-mono">
                      {createdKey}
                    </code>
                    <button
                      type="button"
                      onClick={() => void copyToClipboard(createdKey)}
                      className="whitespace-nowrap rounded-lg bg-pitch px-4 py-2 text-sm font-extrabold text-ink border-[2.5px] border-ink shadow-sm press"
                    >
                      Copy
                    </button>
                  </div>
                </div>

                <ThreadsSdkGuide apiKey={createdKey} showApiKeyStep={false} />

                {(() => {
                  const nextLinks = [
                    {
                      allowed: can('query.execution.read'),
                      path: '/u/threads',
                      label: 'Threads',
                      description: 'Inspect recorded runs',
                      icon: GitBranch,
                      highlighted: true,
                    },
                    {
                      allowed: can('contract.read.*'),
                      path: '/u/rulebooks',
                      label: 'Rulebooks',
                      description: 'Validate workflow rules',
                      icon: BookOpen,
                      highlighted: false,
                    },
                    {
                      allowed: can('entity_profile_type.read'),
                      path: '/u/profiles',
                      label: 'Entity Profiles',
                      description: 'Track entity metrics',
                      icon: Fingerprint,
                      highlighted: false,
                    },
                  ].filter(item => item.allowed);
                  if (nextLinks.length === 0) return null;
                  return (
                    <div className="rounded-xl border-2 border-ink bg-white p-4 sm:p-5">
                      <h3 className="text-sm font-semibold text-ink">Where to go next</h3>
                      <div className="mt-3 grid gap-2.5 sm:grid-cols-3">
                        {nextLinks.map(item => (
                          <button
                            key={item.path}
                            type="button"
                            onClick={() => {
                              setCreatedKey(null);
                              setShowCreateModal(false);
                              navigate(item.path);
                            }}
                            className={`group flex flex-col items-start rounded-lg border-2 border-ink px-3 py-2.5 text-left transition press ${
                              item.highlighted ? 'bg-cream hover:bg-sun-light' : 'bg-white hover:bg-cream'
                            }`}
                          >
                            <span className="flex items-center gap-1.5 text-xs font-extrabold text-ink">
                              <item.icon className="h-3.5 w-3.5" /> {item.label}{' '}
                              <ArrowRight className="h-3 w-3 opacity-60 transition-transform group-hover:translate-x-0.5" />
                            </span>
                            <span className="mt-1 text-[11px] leading-4 text-stone-600">{item.description}</span>
                          </button>
                        ))}
                      </div>
                    </div>
                  );
                })()}

                <button
                  type="button"
                  onClick={() => {
                    setCreatedKey(null);
                    setShowCreateModal(false);
                  }}
                  className="w-full rounded-lg bg-pitch px-6 py-3 text-sm font-extrabold text-ink border-[2.5px] border-ink shadow-sm press"
                >
                  Done
                </button>
              </div>
            ) : (
              <form onSubmit={handleCreateKey}>
                {error && <Alert type="error" message={error} className="mb-4" />}
                <div className="mb-4">
                  <label htmlFor="name" className="block text-sm font-medium text-gray-700 mb-2">
                    Key Name <span className="text-red-600">*</span>
                  </label>
                  <input
                    id="name"
                    type="text"
                    required
                    value={newKeyName}
                    onChange={(e) => setNewKeyName(e.target.value)}
                    className="w-full rounded-lg border-2 border-ink bg-white px-4 py-3 text-sm outline-none focus:border-ink focus:ring-[3px] focus:ring-cloud-dark"
                    placeholder="Production API Key"
                  />
                </div>

                <div className="mb-4">
                  <label htmlFor="expires" className="block text-sm font-medium text-gray-700 mb-2">
                    Expires In
                  </label>
                  <select
                    id="expires"
                    value={expiresIn}
                    onChange={(e) => setExpiresIn(e.target.value)}
                    className="w-full rounded-lg border-2 border-ink bg-white px-4 py-3 text-sm outline-none focus:border-ink focus:ring-[3px] focus:ring-cloud-dark bg-white"
                  >
                    <option value="never">Never</option>
                    <option value="30">30 days</option>
                    <option value="90">90 days</option>
                    <option value="180">180 days</option>
                    <option value="365">1 year</option>
                    <option value="custom">Custom date</option>
                  </select>
                </div>

                {expiresIn === 'custom' && (
                  <div className="mb-4">
                    <label htmlFor="customExpiryDate" className="mb-2 block text-sm font-medium text-gray-700">Expiry date</label>
                    <input id="customExpiryDate" type="date" required min={localToday()} value={customExpiryDate}
                      onChange={e => setCustomExpiryDate(e.target.value)}
                      className="w-full rounded-lg border-2 border-ink bg-white px-4 py-3 text-sm outline-none focus:border-ink focus:ring-[3px] focus:ring-cloud-dark" />
                    <p className="mt-1 text-xs text-gray-600">The key expires at the end of this day in your time zone.</p>
                  </div>
                )}

                <div className="mb-4 p-4 border-2 border-ink rounded bg-gray-50">
                  {serviceAccountsLoading && <p className="mb-3 text-sm text-gray-600">Loading service accounts...</p>}
                  {serviceAccountsError && <div className="mb-3 text-sm text-red-700">{serviceAccountsError} <button type="button" className="underline" onClick={fetchServiceAccounts}>Retry</button></div>}
                  {canCreateServiceAccount && (
                    <div className="flex items-center mb-3">
                      <input
                        type="checkbox"
                        id="createServiceAccount"
                        checked={createServiceAccount}
                        onChange={(e) => setCreateServiceAccount(e.target.checked)}
                        disabled={serviceAccountsLoading || !!serviceAccountsError || activeServiceAccounts.length === 0}
                        className="w-4 h-4 text-black border-gray-300 rounded focus:ring-cloud-dark"
                      />
                      <label htmlFor="createServiceAccount" className="ml-2 text-sm font-medium text-gray-700">
                        Create new service account
                      </label>
                    </div>
                  )}
                  <p className="text-xs text-gray-600 mb-3">
                    Service accounts provide role-based access control for your API keys
                  </p>
                  
                  {!createServiceAccount && (
                    <div className="mb-3">
                      <label htmlFor="existingServiceAccount" className="block text-sm font-medium text-gray-700 mb-2">
                        Select Existing Service Account
                      </label>
                      <select
                        id="existingServiceAccount"
                        value={selectedServiceAccountId}
                        onChange={(e) => setSelectedServiceAccountId(e.target.value)}
                        className="w-full px-4 py-2 border-2 border-ink rounded focus:outline-none focus:ring-[3px] focus:ring-cloud-dark focus:border-ink bg-white text-sm"
                        required={!createServiceAccount}
                      >
                        <option value="">Select a service account...</option>
                        {activeServiceAccounts.map((sa) => (
                          <option key={sa.id} value={sa.id}>
                            {sa.name} {!sa.is_active ? '(Inactive)' : ''}
                          </option>
                        ))}
                      </select>
                    </div>
                  )}
                  
                  {createServiceAccount && (
                    <div className="space-y-3">
                      <div>
                        <label htmlFor="role" className="block text-sm font-medium text-gray-700 mb-2">
                          Service Account Role
                        </label>
                        <select
                          id="role"
                          value={serviceAccountRole}
                          onChange={(e) => setServiceAccountRole(e.target.value)}
                          className="w-full px-4 py-2 border-2 border-ink rounded focus:outline-none focus:ring-[3px] focus:ring-cloud-dark focus:border-ink bg-white text-sm"
                          disabled={rolesLoading}
                        >
                          {rolesLoading ? (
                            <option>Loading roles...</option>
                          ) : roles.length > 0 ? (
                            roles.map((role) => (
                              <option key={role.value} value={role.value}>
                                {role.label} - {role.description}
                              </option>
                            ))
                          ) : (
                            <option value="standard_service">Standard Service - Default role</option>
                          )}
                        </select>
                      </div>
                      <div>
                        {canAssignTeam ? (
                          <>
                            <label htmlFor="serviceAccountTeam" className="block text-sm font-medium text-gray-700 mb-2">
                              Team
                            </label>
                            <TeamSelect
                              id="serviceAccountTeam"
                              teams={activeTeams}
                              value={effectiveServiceAccountTeamId}
                              onChange={setServiceAccountTeamId}
                              loading={teamsLoading}
                              disabled={creating}
                              className="w-full px-4 py-2 border-2 border-ink rounded focus:outline-none focus:ring-[3px] focus:ring-cloud-dark focus:border-ink bg-white text-sm disabled:bg-stone-100 disabled:text-stone-600"
                            />
                          </>
                        ) : (
                          <>
                            <span className="block text-sm font-medium text-gray-700 mb-2">Team</span>
                            <div className="flex items-center gap-2 rounded border-2 border-ink/30 bg-stone-100 px-3 py-2 text-sm text-stone-700">
                              {currentUserTeam ? (
                                <TeamChip team={currentUserTeam} compact />
                              ) : (
                                <span>Your team</span>
                              )}
                            </div>
                            <p className="mt-1 text-xs text-stone-500">
                              New service accounts belong to your team.
                            </p>
                          </>
                        )}
                      </div>
                    </div>
                  )}
                </div>

                <div className="flex justify-end items-center gap-6 mt-2">
                  <button
                    type="button"
                    onClick={() => {
                      setShowCreateModal(false);
                      setNewKeyName('');
                      setExpiresIn('never');
                      setCustomExpiryDate('');
                      setServiceAccountTeamId('');
                    }}
                    className="text-red-500 hover:text-red-700 font-medium transition-colors text-sm"
                  >
                    Cancel
                  </button>
                  <button
                    type="submit"
                    disabled={
                      creating ||
                      serviceAccountsLoading ||
                      !!serviceAccountsError ||
                      (createServiceAccount &&
                        canAssignTeam &&
                        (teamsLoading || (activeTeams.length > 0 && !effectiveServiceAccountTeamId)))
                    }
                    className="px-8 py-3 bg-pitch rounded-xl text-ink font-extrabold disabled:opacity-50 border-[2.5px] border-ink shadow-sm press"
                  >
                    {creating ? 'Creating...' : 'Create Key'}
                  </button>
                </div>
              </form>
            )}
          </div>
        </div>
      )}
    </div>
  );
}
