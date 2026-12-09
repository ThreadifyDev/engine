import { useEffect, useMemo, useState, type FormEvent } from 'react';
import Alert from '~/components/Alert';
import { api, type EngineUser } from '~/lib/api';
import { Copy, Lock, Mail, Pencil, Users, X } from 'lucide-react';
import { useSession } from '~/components/SessionProvider';
import { MoveToTeamModal } from '~/components/MoveToTeamModal';
import { TeamChip } from '~/components/TeamChip';
import { TeamSelect } from '~/components/TeamSelect';
import { useDialogDismiss } from '~/hooks/useDialogDismiss';
import { useRoles } from '~/hooks/useRoles';
import { resolveTeamRef, useTeams } from '~/hooks/useTeams';
import { formatTeamError } from '~/lib/team-errors';

const userErrorMessages: Record<string, string> = {
  last_active_admin_required: 'Keep at least one active administrator.',
  user_state_conflict: 'This user already exists or cannot make that state change. Manage the existing user below.',
  user_management_denied: 'You do not have permission to manage users.',
  invalid_user: 'Enter a valid email address and select at least one role.',
};

interface RoleOption {
  key: string;
  name: string;
  description: string;
}

function RoleMultiSelect({
  roles,
  selected,
  onChange,
  disabled = false,
  loading = false,
  ariaLabel = 'Select roles',
}: {
  roles: RoleOption[];
  selected: string[];
  onChange: (next: string[]) => void;
  disabled?: boolean;
  loading?: boolean;
  ariaLabel?: string;
}) {
  const toggleRole = (roleKey: string) => {
    if (disabled) return;
    const isSelected = selected.includes(roleKey);
    if (isSelected) {
      if (selected.length <= 1) return;
      onChange(selected.filter(r => r !== roleKey));
    } else {
      onChange([...selected, roleKey]);
    }
  };

  if (loading && roles.length === 0) {
    return <p className="text-xs text-stone-500">Loading available roles…</p>;
  }

  if (roles.length === 0) {
    return <p className="text-xs text-stone-500">No roles available.</p>;
  }

  return (
    <div role="group" aria-label={ariaLabel} className="grid gap-2 sm:grid-cols-2">
      {roles.map(role => {
        const checked = selected.includes(role.key);
        const isLastSelected = checked && selected.length <= 1;
        return (
          <label
            key={role.key}
            title={isLastSelected ? 'At least one role is required' : undefined}
            className={`flex cursor-pointer items-start gap-2.5 rounded-xl border-2 px-3 py-2.5 transition ${
              checked
                ? 'border-ink bg-mint shadow-sm'
                : 'border-ink/25 bg-white hover:border-ink'
            } ${disabled || isLastSelected ? 'cursor-not-allowed' : ''} ${disabled ? 'opacity-60' : ''}`}
          >
            <input
              type="checkbox"
              checked={checked}
              disabled={disabled || isLastSelected}
              onChange={() => toggleRole(role.key)}
              className="mt-0.5 h-4 w-4 shrink-0 rounded border-2 border-ink"
            />
            <span className="min-w-0">
              <span className="block text-sm font-semibold text-stone-900">{role.name}</span>
              {role.description && (
                <span className="mt-0.5 block text-xs text-stone-600">{role.description}</span>
              )}
            </span>
          </label>
        );
      })}
    </div>
  );
}

/** Settings → Members. The Engine owns invitations and user states; verified Registry sign-in activates an invitation. */
export function TeamTab() {
  const { user: currentUser, can } = useSession();
  const canInvite = can('member.invite');
  const canUpdate = can('member.update');
  const canDelete = can('member.delete');
  const canAssignTeam = can('team.assign');
  const canReadTeams = can('team.read');
  const hasRowActions = canUpdate || canDelete;

  const {
    activeTeams,
    defaultTeam,
    teamById,
    isLoading: teamsLoading,
    invalidate: invalidateTeams,
  } = useTeams({ enabled: canReadTeams || canAssignTeam });
  const { data: rolesData, isLoading: rolesLoading } = useRoles('app_level');
  const roleOptions = useMemo<RoleOption[]>(() => {
    if (!rolesData?.roles) return [];
    return Object.entries(rolesData.roles).map(([key, role]) => ({
      key,
      name: role.name,
      description: role.description,
    }));
  }, [rolesData]);
  const roleNameByKey = useMemo<Record<string, string>>(() => {
    const map: Record<string, string> = {};
    for (const role of roleOptions) {
      map[role.key] = role.name;
    }
    return map;
  }, [roleOptions]);

  const [users, setUsers] = useState<EngineUser[]>([]);
  const [canManage, setCanManage] = useState(false);
  const [loginUrl, setLoginUrl] = useState('');
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [notice, setNotice] = useState('');
  const [filter, setFilter] = useState('all');
  const [movingUserId, setMovingUserId] = useState<string | null>(null);
  // A team picked in a row's select; the move only happens once confirmed.
  const [pendingMove, setPendingMove] = useState<{ user: EngineUser; teamId: string } | null>(null);
  const [form, setForm] = useState<{ email: string; full_name: string; roles: string[]; team_id: string }>({
    email: '',
    full_name: '',
    roles: ['member'],
    team_id: '',
  });
  const [editingUser, setEditingUser] = useState<EngineUser | null>(null);
  // Phones show the invite form only on request so the member list stays in view.
  const [inviteOpen, setInviteOpen] = useState(false);
  const [editingRoles, setEditingRoles] = useState<string[]>([]);

  const inviteHasAdmin = form.roles.includes('admin');
  const inviteTeamId = canAssignTeam
    ? inviteHasAdmin
      ? (defaultTeam?.id ?? '')
      : (form.team_id || defaultTeam?.id || '')
    : '';
  const inviteSubmitDisabled =
    busy ||
    form.roles.length === 0 ||
    (canAssignTeam && (teamsLoading || (activeTeams.length > 0 && !inviteTeamId)));

  useEffect(() => {
    if (canAssignTeam && defaultTeam?.id && !form.team_id) {
      setForm(prev => (prev.team_id ? prev : { ...prev, team_id: defaultTeam.id }));
    }
  }, [canAssignTeam, defaultTeam?.id, form.team_id]);

  function showError(e: unknown) {
    const raw = e instanceof Error ? e.message : '';
    setError(userErrorMessages[raw] || formatTeamError(e, 'The request failed.'));
  }
  async function refresh() {
    const result = await api.listEngineUsers();
    setUsers(result.users); setCanManage(result.can_manage); setLoginUrl(result.login_url);
  }
  useEffect(() => {
    let mounted = true;
    api.listEngineUsers().then(result => {
      if (mounted) { setUsers(result.users); setCanManage(result.can_manage); setLoginUrl(result.login_url); }
    }).catch(e => { if (mounted) showError(e); }).finally(() => { if (mounted) setLoading(false); });
    return () => { mounted = false; };
  }, []);

  async function invite(event: FormEvent) {
    event.preventDefault();
    if (form.roles.length === 0) {
      setError('Select at least one role for the invitation.');
      return;
    }
    if (canAssignTeam && teamsLoading) return;
    if (canAssignTeam && activeTeams.length > 0 && !inviteTeamId) {
      setError('Select a team for the invitation.');
      return;
    }
    setBusy(true); setError(''); setNotice('');
    try {
      const result = await api.inviteEngineUser({
        email: form.email,
        full_name: form.full_name,
        roles: form.roles,
        ...(canAssignTeam && inviteTeamId ? { team_id: inviteTeamId } : {}),
      });
      setLoginUrl(result.login_url);
      setNotice(`${result.user.email} is invited. Share the sign-in link below; they must sign in with that email.`);
      setForm({ email: '', full_name: '', roles: ['member'], team_id: canAssignTeam ? (defaultTeam?.id ?? '') : '' });
      await Promise.all([refresh(), invalidateTeams()]);
    } catch (e) { showError(e); } finally { setBusy(false); }
  }
  // Errors are rethrown so the confirmation dialog can show them in place.
  async function moveTeam(user: EngineUser, newTeamId: string) {
    if (!newTeamId || newTeamId === user.team_id) return;
    setMovingUserId(user.id); setBusy(true); setError(''); setNotice('');
    try {
      await api.moveUserTeam(user.id, newTeamId);
      await Promise.all([refresh(), invalidateTeams()]);
      const targetName = teamById[newTeamId]?.name ?? 'selected team';
      setNotice(`${user.email} moved to ${targetName}.`);
    } finally { setMovingUserId(null); setBusy(false); }
  }
  async function change(user: EngineUser, data: { roles?: string[]; status?: EngineUser['status'] }) {
    setBusy(true); setError(''); setNotice('');
    try {
      await api.updateEngineUser(user.id, data);
      await Promise.all([refresh(), invalidateTeams()]);
      setNotice(`${user.email} updated.`);
      return true;
    }
    catch (e) { showError(e); return false; } finally { setBusy(false); }
  }
  async function saveEditingRoles(event: FormEvent) {
    event.preventDefault();
    if (!editingUser || editingRoles.length === 0) return;
    const ok = await change(editingUser, { roles: editingRoles });
    if (ok) {
      setEditingUser(null);
      setEditingRoles([]);
    }
  }
  async function copyLink() {
    try { await navigator.clipboard.writeText(loginUrl); setNotice('Sign-in link copied.'); }
    catch { setError('Copy the sign-in link from the field below.'); }
  }
  const closeRoleEditor = () => { setEditingUser(null); setEditingRoles([]); };
  useDialogDismiss(Boolean(editingUser), closeRoleEditor, busy);
  const shown = users.filter(user => filter === 'all' || user.status === filter);
  const fieldClass = 'mt-2 block w-full rounded-lg border-2 border-ink bg-white px-3 py-2.5 text-sm text-stone-900 outline-none transition focus:border-ink focus:ring-[3px] focus:ring-cloud-dark';
  const statusClass: Record<string, string> = {
    active: 'bg-emerald-200 text-ink ring-ink ring-2 ring-inset',
    invited: 'bg-amber-200 text-ink ring-ink ring-2 ring-inset',
    suspended: 'bg-red-200 text-ink ring-ink ring-2 ring-inset',
    archived: 'bg-stone-100 text-stone-600 ring-2 ring-inset ring-ink/30',
  };

  return (
    <>
      <div className="space-y-5">
        {error && <p role="alert" className="rounded-xl border-2 border-ink bg-red-50 px-4 py-3 text-sm text-red-800">{error}</p>}
        {notice && <p role="status" className="rounded-xl border-2 border-ink bg-emerald-50 px-4 py-3 text-sm text-emerald-800">{notice}</p>}

        {canInvite && canManage && (
          <section className="overflow-hidden rounded-2xl border-[3px] border-ink bg-white shadow-md">
            <div className={`px-5 py-4 sm:border-b sm:border-stone-100 sm:px-6 sm:py-5 ${inviteOpen ? 'border-b border-stone-100' : ''}`}>
              <div className="flex items-center justify-between gap-3">
                <div className="flex items-center gap-2"><Mail className="h-4 w-4 text-emerald-700" /><h2 className="text-lg font-semibold tracking-tight text-stone-900">Invite a teammate</h2></div>
                <button type="button" onClick={() => setInviteOpen(open => !open)} aria-expanded={inviteOpen} aria-controls="invite-teammate-panel" className="rounded-lg border-2 border-ink bg-white px-3 py-1.5 text-xs font-extrabold text-ink shadow-sm press sm:hidden">{inviteOpen ? 'Close' : 'Invite'}</button>
              </div>
              <p className="mt-1 hidden text-sm text-stone-500 sm:block">They can activate their invitation by signing in with the email you enter.</p>
            </div>
            <div id="invite-teammate-panel" className={`space-y-5 p-5 sm:block sm:p-6 ${inviteOpen ? '' : 'hidden'}`}>
              <form onSubmit={invite} className="space-y-4">
                <div className={`grid gap-4 ${canAssignTeam ? 'sm:grid-cols-3' : 'sm:grid-cols-2'}`}>
                  <label className="text-xs font-semibold uppercase tracking-wide text-stone-500">Email address<input aria-label="Email" type="email" required maxLength={255} value={form.email} onChange={e => setForm({ ...form, email: e.target.value })} className={fieldClass} placeholder="teammate@example.com" /></label>
                  <label className="text-xs font-semibold uppercase tracking-wide text-stone-500">Full name<input aria-label="Name" maxLength={255} value={form.full_name} onChange={e => setForm({ ...form, full_name: e.target.value })} className={fieldClass} placeholder="Optional" /></label>
                  {canAssignTeam && (
                    <label className="text-xs font-semibold uppercase tracking-wide text-stone-500">
                      Team
                      <TeamSelect
                        aria-label="Team"
                        required
                        teams={activeTeams}
                        value={inviteTeamId}
                        loading={teamsLoading}
                        disabled={busy || inviteHasAdmin}
                        title={inviteHasAdmin ? 'Admins always belong to the default team' : undefined}
                        onChange={value => setForm(prev => ({ ...prev, team_id: value }))}
                        className={`${fieldClass} disabled:bg-stone-100 disabled:text-stone-600`}
                      />
                      {inviteHasAdmin && (
                        <span className="mt-1 block text-[11px] font-normal normal-case tracking-normal text-stone-500">
                          Admins always belong to the default team.
                        </span>
                      )}
                    </label>
                  )}
                </div>
                <div>
                  <span className="mb-2 block text-xs font-semibold uppercase tracking-wide text-stone-500">Roles (select at least one)</span>
                  <RoleMultiSelect
                    roles={roleOptions}
                    selected={form.roles}
                    onChange={roles => setForm(prev => ({ ...prev, roles }))}
                    disabled={busy}
                    loading={rolesLoading}
                    ariaLabel="Invitation roles"
                  />
                </div>
                <div className="flex justify-end">
                  <button disabled={inviteSubmitDisabled} className="inline-flex h-[42px] items-center justify-center rounded-lg bg-pitch px-4 text-sm font-extrabold text-ink disabled:opacity-50 border-[2.5px] border-ink shadow-sm press">Create invitation</button>
                </div>
              </form>
              <div className="rounded-xl border-2 border-ink bg-stone-50 p-4">
                <label htmlFor="team-sign-in-link" className="text-xs font-semibold uppercase tracking-wide text-stone-500">Sign-in link</label>
                <div className="mt-2 flex flex-col gap-2 sm:flex-row">
                  <input id="team-sign-in-link" aria-label="Sign-in link" readOnly value={loginUrl} className="min-w-0 flex-1 rounded-lg border-2 border-ink bg-white px-3 py-2.5 font-mono text-xs text-stone-600" />
                  <button type="button" onClick={copyLink} disabled={!loginUrl} className="inline-flex items-center justify-center gap-2 rounded-lg border-2 border-ink bg-white px-4 py-2 text-sm font-extrabold text-ink transition hover:bg-stone-100 disabled:opacity-50 shadow-sm press"><Copy className="h-4 w-4" />Copy link</button>
                </div>
              </div>
            </div>
          </section>
        )}

        <section className="overflow-hidden rounded-2xl border-[3px] border-ink bg-white shadow-md">
          <div className="flex flex-wrap items-center justify-between gap-4 border-b border-stone-100 px-6 py-5">
            <div><h2 className="flex items-center gap-2 text-lg font-semibold tracking-tight text-stone-900"><Users className="h-4 w-4 text-emerald-700" /> Members <span className="rounded-full bg-cream px-2.5 py-1 text-xs font-extrabold text-ink ring-2 ring-inset ring-ink">{users.length}</span></h2><p className="mt-1 text-sm text-stone-500">Review roles and account status.</p></div>
            <label className="flex items-center gap-3 text-xs font-semibold uppercase tracking-wide text-stone-500">Status<select aria-label="User status filter" value={filter} onChange={e => setFilter(e.target.value)} className="rounded-lg border-2 border-ink bg-white px-3 py-2 text-sm font-normal capitalize text-stone-700 outline-none focus:border-ink">{['all', 'invited', 'active', 'suspended', 'archived'].map(status => <option key={status} value={status}>{status === 'all' ? 'All statuses' : status}</option>)}</select></label>
          </div>
          {loading ? <p role="status" className="px-6 py-12 text-center text-sm text-stone-500">Loading members…</p> : error && users.length === 0 ? <p className="px-6 py-10 text-center text-sm text-stone-500">Members could not be loaded.</p> : shown.length === 0 ? <div className="px-6 py-14 text-center"><div className="mx-auto mb-4 flex h-12 w-12 items-center justify-center rounded-2xl border-[2.5px] border-ink bg-mint shadow-sm"><Users className="h-6 w-6 text-emerald-700" /></div><p className="font-medium text-stone-900">No members in this view</p><p className="mt-1 text-sm text-stone-500">Try another status or invite a teammate.</p></div> : (
            <div className="overflow-x-auto"><table className="stack-table w-full text-left text-sm sm:min-w-[780px]"><thead className="border-b-2 border-ink bg-cream text-xs font-extrabold uppercase tracking-wide text-stone-600"><tr>{(hasRowActions && canManage ? ['Member', 'Team', 'Roles', 'Status', 'Actions'] : ['Member', 'Team', 'Roles', 'Status']).map(title => <th key={title} className="px-6 py-3">{title}</th>)}</tr></thead><tbody className="divide-y divide-stone-100">{shown.map(user => {
              const userRoles = user.roles ?? [];
              const isUserAdmin = userRoles.includes('admin');
              const userTeam = resolveTeamRef(user.team_id, teamById, currentUser);
              const adminTeam = userTeam ?? defaultTeam;
              const canEditUserTeam = Boolean(
                canAssignTeam &&
                user.status !== 'archived' &&
                user.team_id &&
                activeTeams.some(team => team.id === user.team_id),
              );
              return (
                <tr key={user.id} className="hover:bg-stone-50/70">
                  <td className="px-6 py-4"><div className="font-medium text-stone-900">{user.full_name || user.email}</div><div className="mt-0.5 text-xs text-stone-500">{user.email}</div></td>
                  <td data-label="Team" className="px-6 py-4">
                    {isUserAdmin ? (
                      <span
                        title="Admins always belong to the default team"
                        className="inline-flex items-center gap-1.5"
                      >
                        {adminTeam ? (
                          <TeamChip team={adminTeam} compact />
                        ) : (
                          <span className="inline-flex items-center rounded-full bg-mint px-2 py-0.5 text-[11px] font-semibold text-ink ring-2 ring-inset ring-ink">
                            Default
                          </span>
                        )}
                        <Lock className="h-3.5 w-3.5 text-stone-400" aria-hidden="true" />
                      </span>
                    ) : canEditUserTeam ? (
                      <TeamSelect
                        aria-label={`Team for ${user.email}`}
                        teams={activeTeams}
                        value={user.team_id!}
                        disabled={busy || movingUserId === user.id}
                        onChange={teamId => { if (teamId && teamId !== user.team_id) setPendingMove({ user, teamId }); }}
                        className="rounded-lg border-2 border-ink bg-white px-2.5 py-1 text-xs font-semibold text-stone-900 outline-none transition focus:border-ink focus:ring-2 focus:ring-cloud-dark disabled:opacity-50"
                      />
                    ) : userTeam ? (
                      <TeamChip team={userTeam} compact />
                    ) : (
                      <span className="text-xs text-stone-400">—</span>
                    )}
                  </td>
                  <td data-label="Roles" className="px-6 py-4">
                    <div className="flex flex-wrap items-center gap-1.5">
                      {userRoles.map(roleKey => (
                        <span
                          key={roleKey}
                          className="inline-flex items-center whitespace-nowrap rounded-full bg-cream px-2.5 py-0.5 text-xs font-extrabold text-ink ring-2 ring-inset ring-ink"
                        >
                          {roleNameByKey[roleKey] ?? roleKey}
                        </span>
                      ))}
                      {canUpdate && canManage && user.status !== 'archived' && (
                        <button
                          type="button"
                          disabled={busy}
                          onClick={() => {
                            setEditingUser(user);
                            setEditingRoles(userRoles.length > 0 ? [...userRoles] : ['member']);
                          }}
                          className="inline-flex items-center gap-1 rounded-lg border-2 border-ink bg-white px-2 py-0.5 text-xs font-bold text-ink transition hover:bg-stone-100 disabled:opacity-50"
                          aria-label={`Edit roles for ${user.email}`}
                        >
                          <Pencil className="h-3 w-3" />
                          Edit
                        </button>
                      )}
                    </div>
                  </td>
                  <td data-label="Status" className="px-6 py-4"><span className={`inline-flex items-center whitespace-nowrap rounded-full px-2.5 py-1 text-xs font-extrabold capitalize ${statusClass[user.status] || statusClass.archived}`}>{user.status}</span></td>
                  {hasRowActions && canManage && <td data-label="Actions" className="px-6 py-4">{user.status !== 'archived' && <div className="flex flex-wrap gap-3 text-xs font-medium">{canUpdate && user.status === 'active' && <button disabled={busy} onClick={() => change(user, { status: 'suspended' })} className="text-stone-700 hover:text-stone-900 disabled:opacity-50">Suspend</button>}{canUpdate && user.status === 'suspended' && <button disabled={busy} onClick={() => change(user, { status: 'active' })} className="text-emerald-700 hover:text-emerald-900 disabled:opacity-50">Reactivate</button>}{canDelete && <button disabled={busy} onClick={() => { if (window.confirm(`Archive ${user.email}? This ends their access and cannot be undone.`)) void change(user, { status: 'archived' }); }} className="text-red-700 hover:text-red-900 disabled:opacity-50">{user.status === 'invited' ? 'Cancel invitation' : 'Archive'}</button>}</div>}</td>}
                </tr>
              );
            })}</tbody></table></div>
          )}
        </section>
      </div>

      {editingUser && (() => {
        const editingUserTeam = resolveTeamRef(editingUser.team_id, teamById, currentUser);
        const alreadyOnDefault = Boolean(
          editingUserTeam?.isDefault || (defaultTeam && editingUser.team_id === defaultTeam.id),
        );
        const promotingNonDefaultToAdmin =
          !(editingUser.roles ?? []).includes('admin') &&
          editingRoles.includes('admin') &&
          !alreadyOnDefault;

        return (
          <div
            role="dialog"
            aria-modal="true"
            aria-label={`Edit roles for ${editingUser.email}`}
            className="fixed inset-0 z-[100] flex items-center justify-center bg-stone-950/50 p-4"
            onClick={event => { if (event.target === event.currentTarget && !busy) closeRoleEditor(); }}
          >
            <div className="max-h-[90vh] w-full max-w-xl overflow-y-auto rounded-2xl border-[3px] border-ink bg-white p-6 shadow-2xl">
              <div className="mb-4 flex items-start justify-between gap-4">
                <div>
                  <h3 className="text-lg font-semibold tracking-tight text-stone-900">Edit member roles</h3>
                  <p className="mt-0.5 text-sm text-stone-500">
                    {editingUser.full_name ? `${editingUser.full_name} (${editingUser.email})` : editingUser.email}
                  </p>
                </div>
                <button
                  type="button"
                  disabled={busy}
                  onClick={() => { setEditingUser(null); setEditingRoles([]); }}
                  aria-label="Close role editor"
                  className="rounded-lg p-1 text-stone-400 hover:bg-stone-100 hover:text-stone-700 disabled:opacity-50"
                >
                  <X className="h-5 w-5" />
                </button>
              </div>
              <form onSubmit={saveEditingRoles} className="space-y-5">
                <RoleMultiSelect
                  roles={roleOptions}
                  selected={editingRoles}
                  onChange={setEditingRoles}
                  disabled={busy}
                  loading={rolesLoading}
                  ariaLabel={`Roles for ${editingUser.email}`}
                />
                {promotingNonDefaultToAdmin && (
                  <div role="note">
                    <Alert
                      type="warning"
                      message={
                        <>
                          Promoting this member to Administrator will move them{' '}
                          {editingUserTeam ? (
                            <>
                              from <span className="font-semibold">{editingUserTeam.name}</span>{' '}
                            </>
                          ) : null}
                          to the <span className="font-semibold">{defaultTeam?.name ?? 'Default'}</span> team.
                        </>
                      }
                    />
                  </div>
                )}
                <div className="flex flex-wrap justify-end gap-3 border-t border-stone-100 pt-4">
                  <button
                    type="button"
                    disabled={busy}
                    onClick={() => { setEditingUser(null); setEditingRoles([]); }}
                    className="rounded-lg border-2 border-ink bg-white px-4 py-2 text-sm font-extrabold text-ink hover:bg-stone-100 disabled:opacity-50 press"
                  >
                    Cancel
                  </button>
                  <button
                    type="submit"
                    disabled={busy || editingRoles.length === 0}
                    className="rounded-lg border-[2.5px] border-ink bg-pitch px-4 py-2 text-sm font-extrabold text-ink shadow-sm disabled:opacity-50 press"
                  >
                    {busy ? 'Saving…' : 'Save roles'}
                  </button>
                </div>
              </form>
            </div>
          </div>
        );
      })()}

      <MoveToTeamModal
        open={pendingMove !== null}
        onClose={() => setPendingMove(null)}
        title="Move member to another team"
        resourceName={pendingMove?.user.email ?? ''}
        resourceLabel="member"
        submitLabel="Move member"
        currentTeamId={pendingMove?.user.team_id}
        initialTargetTeamId={pendingMove?.teamId}
        teams={activeTeams}
        teamsLoading={teamsLoading}
        consequences={({ target, current }) => [
          <>They lose access to {current}&apos;s threads straight away and see {target}&apos;s threads instead.</>,
          <>Threads they started stay with {current}. Threads belong to teams, not people.</>,
          <>Threads started with their own API keys from now on belong to {target}.</>,
        ]}
        onConfirm={async targetTeamId => {
          if (pendingMove) await moveTeam(pendingMove.user, targetTeamId);
        }}
      />
    </>
  );
}
