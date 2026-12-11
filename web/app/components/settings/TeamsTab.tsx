import { useState, type FormEvent } from 'react';
import { Link } from 'react-router';
import { useQueryClient } from '@tanstack/react-query';
import {
  BookOpen,
  Bot,
  ChevronDown,
  ChevronRight,
  Fingerprint,
  Pencil,
  Plus,
  Trash2,
  Users,
  X,
} from 'lucide-react';
import Alert from '~/components/Alert';
import { usePermissions } from '~/components/SessionProvider';
import { TeamSelect } from '~/components/TeamSelect';
import { useDialogDismiss } from '~/hooks/useDialogDismiss';
import { useTeams } from '~/hooks/useTeams';
import { api } from '~/lib/api';
import type { TeamInfo } from '~/lib/graphql';
import { formatTeamError } from '~/lib/team-errors';

const fieldClass =
  'mt-2 block w-full rounded-lg border-2 border-ink bg-white px-3 py-2.5 text-sm text-stone-900 outline-none transition focus:border-ink focus:ring-[3px] focus:ring-cloud-dark';

export function TeamsTab() {
  const { can } = usePermissions();
  const canCreate = can('team.create');
  const canUpdate = can('team.update');
  const canDelete = can('team.delete');

  const queryClient = useQueryClient();
  const { activeTeams, defaultTeam, isLoading, error: loadError, invalidate } = useTeams({ withDetails: true });

  const [expandedId, setExpandedId] = useState<string | null>(null);
  const [notice, setNotice] = useState('');
  const [pageError, setPageError] = useState('');

  // Create modal
  const [showCreateModal, setShowCreateModal] = useState(false);
  const [createForm, setCreateForm] = useState({ name: '', description: '' });
  const [createError, setCreateError] = useState('');
  const [creating, setCreating] = useState(false);

  // Edit modal
  const [editingTeam, setEditingTeam] = useState<TeamInfo | null>(null);
  const [editForm, setEditForm] = useState({ name: '', description: '' });
  const [editError, setEditError] = useState('');
  const [savingEdit, setSavingEdit] = useState(false);

  // Delete modal
  const [deletingTeam, setDeletingTeam] = useState<TeamInfo | null>(null);
  const [moveTo, setMoveTo] = useState('');
  const [deleteConfirmText, setDeleteConfirmText] = useState('');
  const [deleteError, setDeleteError] = useState('');
  const [deleting, setDeleting] = useState(false);

  const openCreateModal = () => {
    setCreateForm({ name: '', description: '' });
    setCreateError('');
    setShowCreateModal(true);
  };

  const openEditModal = (team: TeamInfo) => {
    setEditingTeam(team);
    setEditForm({ name: team.name, description: team.description ?? '' });
    setEditError('');
  };

  const openDeleteModal = (team: TeamInfo) => {
    const targets = activeTeams.filter(t => t.id !== team.id);
    const preferred = defaultTeam && defaultTeam.id !== team.id ? defaultTeam.id : (targets[0]?.id ?? '');
    setDeletingTeam(team);
    setMoveTo(preferred);
    setDeleteError('');
    setDeleteConfirmText('');
  };

  useDialogDismiss(showCreateModal, () => setShowCreateModal(false), creating);
  useDialogDismiss(Boolean(editingTeam), () => setEditingTeam(null), savingEdit);
  useDialogDismiss(Boolean(deletingTeam), () => setDeletingTeam(null), deleting);
  const deleteConfirmed = Boolean(deletingTeam) && deleteConfirmText.trim() === deletingTeam?.name.trim();

  async function handleCreate(event: FormEvent) {
    event.preventDefault();
    const trimmedName = createForm.name.trim();
    if (!trimmedName) {
      setCreateError('Enter a team name.');
      return;
    }
    setCreating(true);
    setCreateError('');
    setNotice('');
    setPageError('');
    try {
      const created = await api.createTeam({
        name: trimmedName,
        description: createForm.description.trim() || undefined,
      });
      await invalidate();
      setShowCreateModal(false);
      setCreateForm({ name: '', description: '' });
      setNotice(`Team "${created.name}" created.`);
    } catch (err) {
      setCreateError(formatTeamError(err, 'Could not create team.'));
    } finally {
      setCreating(false);
    }
  }

  async function handleEdit(event: FormEvent) {
    event.preventDefault();
    if (!editingTeam) return;
    const trimmedName = editForm.name.trim();
    if (!trimmedName) {
      setEditError('Enter a team name.');
      return;
    }
    setSavingEdit(true);
    setEditError('');
    setNotice('');
    setPageError('');
    try {
      const updated = await api.updateTeam(editingTeam.id, {
        name: trimmedName,
        description: editForm.description.trim(),
      });
      await Promise.all([
        invalidate(),
        queryClient.invalidateQueries({ queryKey: ['auth-session'] }),
      ]);
      setEditingTeam(null);
      setNotice(`Team "${updated.name}" updated.`);
    } catch (err) {
      setEditError(formatTeamError(err, 'Could not update team.'));
    } finally {
      setSavingEdit(false);
    }
  }

  async function handleDelete(event: FormEvent) {
    event.preventDefault();
    if (!deletingTeam || !moveTo || !deleteConfirmed) return;
    setDeleting(true);
    setDeleteError('');
    setNotice('');
    setPageError('');
    try {
      const deletedName = deletingTeam.name;
      const deletedId = deletingTeam.id;
      await api.deleteTeam(deletedId, moveTo);
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['teams'] }),
        queryClient.invalidateQueries({ queryKey: ['serviceAccounts'] }),
        queryClient.invalidateQueries({ queryKey: ['rulebook'] }),
        queryClient.invalidateQueries({ queryKey: ['rulebooks'] }),
        queryClient.invalidateQueries({ queryKey: ['rulebook'] }),
        queryClient.invalidateQueries({ queryKey: ['auth-session'] }),
      ]);
      if (expandedId === deletedId) setExpandedId(null);
      setDeletingTeam(null);
      setMoveTo('');
      setNotice(`Team "${deletedName}" deleted.`);
    } catch (err) {
      setDeleteError(formatTeamError(err, 'Could not delete team.'));
    } finally {
      setDeleting(false);
    }
  }

  return (
    <>
      <div className="space-y-5">
        {(pageError || loadError) && (
          <div role="alert">
            <Alert type="error" message={pageError || formatTeamError(loadError, 'Could not load teams.')} />
          </div>
        )}
        {notice && (
          <div role="status">
            <Alert type="success" message={notice} />
          </div>
        )}

        <div className="flex flex-wrap items-center justify-between gap-4">
          <div>
            <h2 className="flex items-center gap-2 text-lg font-semibold tracking-tight text-stone-900">
              <Users className="h-4 w-4 text-emerald-700" />
              Teams
              <span className="rounded-full bg-cream px-2.5 py-0.5 text-xs font-extrabold text-ink ring-2 ring-inset ring-ink">
                {activeTeams.length}
              </span>
            </h2>
            <p className="mt-1 text-sm text-stone-500">
              Group members, service accounts, rulebooks, and profile types by team.
            </p>
          </div>
          {canCreate && (
            <button
              type="button"
              onClick={openCreateModal}
              className="inline-flex items-center gap-2 rounded-lg border-[2.5px] border-ink bg-pitch px-4 py-2.5 text-sm font-extrabold text-ink shadow-sm press"
            >
              <Plus className="h-4 w-4" />
              New team
            </button>
          )}
        </div>

        {isLoading ? (
          <div role="status" className="space-y-3 rounded-2xl border-[3px] border-ink bg-white p-6">
            {[0, 1].map(item => (
              <div key={item} className="h-20 animate-pulse rounded-xl bg-stone-100" />
            ))}
            <span className="sr-only">Loading teams</span>
          </div>
        ) : activeTeams.length === 0 ? (
          <div className="rounded-2xl border-[3px] border-ink bg-white px-6 py-14 text-center shadow-md">
            <div className="mx-auto mb-4 flex h-12 w-12 items-center justify-center rounded-2xl border-[2.5px] border-ink bg-mint shadow-sm">
              <Users className="h-6 w-6 text-emerald-700" />
            </div>
            <p className="font-medium text-stone-900">No teams found</p>
            <p className="mt-1 text-sm text-stone-500">Create a team to scope access across your workspace.</p>
          </div>
        ) : (
          <div className="space-y-4">
            {activeTeams.map(team => {
              const members = team.members ?? [];
              const serviceAccounts = team.serviceAccounts ?? [];
              const rulebooks = team.rulebooks ?? [];
              const profileTypes = team.profileTypes ?? [];
              const isExpanded = expandedId === team.id;

              return (
                <section
                  key={team.id}
                  className="overflow-hidden rounded-2xl border-[3px] border-ink bg-white shadow-md"
                >
                  <div className="flex flex-wrap items-start justify-between gap-4 px-5 py-4 sm:px-6">
                    <button
                      type="button"
                      aria-expanded={isExpanded}
                      onClick={() => setExpandedId(isExpanded ? null : team.id)}
                      className="flex min-w-0 flex-1 items-start gap-3 text-left focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-cloud-dark rounded-lg"
                    >
                      <span className="mt-0.5 flex h-6 w-6 shrink-0 items-center justify-center rounded-lg border-2 border-ink bg-cream text-ink">
                        {isExpanded ? <ChevronDown className="h-4 w-4" /> : <ChevronRight className="h-4 w-4" />}
                      </span>
                      <span className="min-w-0 flex-1">
                        <span className="flex flex-wrap items-center gap-2">
                          <span className="text-base font-semibold text-stone-900">{team.name}</span>
                          <code className="rounded-md bg-stone-100 px-2 py-0.5 font-mono text-xs text-stone-600">
                            {team.slug}
                          </code>
                          {team.isDefault && (
                            <span className="inline-flex items-center rounded-full bg-sun px-2.5 py-0.5 text-xs font-extrabold text-ink ring-2 ring-inset ring-ink">
                              Default
                            </span>
                          )}
                        </span>
                        {team.description && (
                          <span className="mt-1 block text-sm text-stone-600">{team.description}</span>
                        )}
                        <span className="mt-2.5 flex flex-wrap items-center gap-2 text-xs font-medium text-stone-600">
                          <span className="inline-flex items-center gap-1.5 rounded-full bg-cream px-2.5 py-0.5 ring-2 ring-inset ring-ink">
                            <Users className="h-3.5 w-3.5 text-stone-500" />
                            {members.length} {members.length === 1 ? 'member' : 'members'}
                          </span>
                          <span className="inline-flex items-center gap-1.5 rounded-full bg-cream px-2.5 py-0.5 ring-2 ring-inset ring-ink">
                            <Bot className="h-3.5 w-3.5 text-stone-500" />
                            {serviceAccounts.length} {serviceAccounts.length === 1 ? 'service account' : 'service accounts'}
                          </span>
                          <span className="inline-flex items-center gap-1.5 rounded-full bg-cream px-2.5 py-0.5 ring-2 ring-inset ring-ink">
                            <BookOpen className="h-3.5 w-3.5 text-stone-500" />
                            {rulebooks.length} {rulebooks.length === 1 ? 'rulebook' : 'rulebooks'}
                          </span>
                          <span className="inline-flex items-center gap-1.5 rounded-full bg-cream px-2.5 py-0.5 ring-2 ring-inset ring-ink">
                            <Fingerprint className="h-3.5 w-3.5 text-stone-500" />
                            {profileTypes.length} {profileTypes.length === 1 ? 'profile type' : 'profile types'}
                          </span>
                        </span>
                      </span>
                    </button>

                    {(canUpdate || (canDelete && !team.isDefault)) && (
                      <div className="flex shrink-0 items-center gap-2">
                        {canUpdate && (
                          <button
                            type="button"
                            onClick={() => openEditModal(team)}
                            className="inline-flex items-center gap-1.5 rounded-lg border-2 border-ink bg-white px-3 py-1.5 text-xs font-extrabold text-ink transition hover:bg-stone-100 shadow-sm press"
                          >
                            <Pencil className="h-3.5 w-3.5" />
                            Edit
                          </button>
                        )}
                        {canDelete && !team.isDefault && (
                          <button
                            type="button"
                            onClick={() => openDeleteModal(team)}
                            className="inline-flex items-center gap-1.5 rounded-lg border-2 border-ink bg-white px-3 py-1.5 text-xs font-extrabold text-ink transition hover:bg-stone-50 shadow-sm press"
                          >
                            <Trash2 className="h-3.5 w-3.5" />
                            Delete
                          </button>
                        )}
                      </div>
                    )}
                  </div>

                  {isExpanded && (
                    <div className="border-t-2 border-ink/15 bg-stone-50/70 px-5 py-5 sm:px-6">
                      <div className="grid gap-4 md:grid-cols-2">
                        {/* Members */}
                        <div className="rounded-xl border-2 border-ink bg-white p-4">
                          <h3 className="flex items-center gap-2 text-xs font-extrabold uppercase tracking-wide text-stone-600">
                            <Users className="h-3.5 w-3.5 text-emerald-700" />
                            Members ({members.length})
                          </h3>
                          {members.length === 0 ? (
                            <p className="mt-2.5 text-xs text-stone-500">No members in this team.</p>
                          ) : (
                            <ul className="mt-2.5 divide-y divide-stone-100 text-sm">
                              {members.map(member => (
                                <li key={member.id} className="flex items-center justify-between gap-2 py-2 first:pt-0 last:pb-0">
                                  <div className="min-w-0">
                                    <div className="truncate font-medium text-stone-900">
                                      {member.fullName || member.email}
                                    </div>
                                    {member.fullName && (
                                      <div className="truncate text-xs text-stone-500">{member.email}</div>
                                    )}
                                  </div>
                                  <div className="flex shrink-0 flex-wrap items-center gap-1">
                                    {member.roles.map(role => (
                                      <span
                                        key={role}
                                        className="rounded-full bg-cream px-2 py-0.5 text-[11px] font-bold text-ink ring-1 ring-inset ring-ink/40"
                                      >
                                        {role}
                                      </span>
                                    ))}
                                    {member.status !== 'active' && (
                                      <span className="rounded-full bg-stone-100 px-2 py-0.5 text-[11px] font-medium capitalize text-stone-600">
                                        {member.status}
                                      </span>
                                    )}
                                  </div>
                                </li>
                              ))}
                            </ul>
                          )}
                        </div>

                        {/* Service accounts */}
                        <div className="rounded-xl border-2 border-ink bg-white p-4">
                          <h3 className="flex items-center gap-2 text-xs font-extrabold uppercase tracking-wide text-stone-600">
                            <Bot className="h-3.5 w-3.5 text-emerald-700" />
                            Service accounts ({serviceAccounts.length})
                          </h3>
                          {serviceAccounts.length === 0 ? (
                            <p className="mt-2.5 text-xs text-stone-500">No service accounts in this team.</p>
                          ) : (
                            <ul className="mt-2.5 divide-y divide-stone-100 text-sm">
                              {serviceAccounts.map(sa => (
                                <li key={sa.id} className="flex items-center justify-between gap-2 py-2 first:pt-0 last:pb-0">
                                  <div className="min-w-0">
                                    <div className="truncate font-medium text-stone-900">{sa.name}</div>
                                    {sa.description && (
                                      <div className="truncate text-xs text-stone-500">{sa.description}</div>
                                    )}
                                  </div>
                                  {!sa.isActive && (
                                    <span className="shrink-0 rounded-full bg-stone-100 px-2 py-0.5 text-[11px] font-semibold text-stone-600 ring-1 ring-inset ring-ink/30">
                                      Inactive
                                    </span>
                                  )}
                                </li>
                              ))}
                            </ul>
                          )}
                        </div>

                        {/* Rulebooks */}
                        <div className="rounded-xl border-2 border-ink bg-white p-4">
                          <h3 className="flex items-center gap-2 text-xs font-extrabold uppercase tracking-wide text-stone-600">
                            <BookOpen className="h-3.5 w-3.5 text-emerald-700" />
                            Rulebooks ({rulebooks.length})
                          </h3>
                          {rulebooks.length === 0 ? (
                            <p className="mt-2.5 text-xs text-stone-500">No rulebooks in this team.</p>
                          ) : (
                            <ul className="mt-2.5 divide-y divide-stone-100 text-sm">
                              {rulebooks.map(rb => (
                                <li key={rb.id} className="flex items-center justify-between gap-2 py-2 first:pt-0 last:pb-0">
                                  <Link
                                    to={`/u/rulebooks/${rb.id}`}
                                    className="truncate font-medium text-stone-900 hover:underline"
                                  >
                                    {rb.name}
                                  </Link>
                                  <span className="shrink-0 font-mono text-xs text-stone-500">
                                    {rb.liveVersion ? `live v${rb.liveVersion}` : `v${rb.latestVersion}`}
                                  </span>
                                </li>
                              ))}
                            </ul>
                          )}
                        </div>

                        {/* Profile types */}
                        <div className="rounded-xl border-2 border-ink bg-white p-4">
                          <h3 className="flex items-center gap-2 text-xs font-extrabold uppercase tracking-wide text-stone-600">
                            <Fingerprint className="h-3.5 w-3.5 text-emerald-700" />
                            Profile types ({profileTypes.length})
                          </h3>
                          {profileTypes.length === 0 ? (
                            <p className="mt-2.5 text-xs text-stone-500">No profile types in this team.</p>
                          ) : (
                            <ul className="mt-2.5 divide-y divide-stone-100 text-sm">
                              {profileTypes.map(pt => (
                                <li key={pt.id} className="flex items-center justify-between gap-2 py-2 first:pt-0 last:pb-0">
                                  <span className="truncate font-medium text-stone-900">{pt.name}</span>
                                  {pt.type.length > 0 && (
                                    <code className="shrink-0 rounded bg-stone-100 px-1.5 py-0.5 font-mono text-[11px] text-stone-600">
                                      {pt.type.join(', ')}
                                    </code>
                                  )}
                                </li>
                              ))}
                            </ul>
                          )}
                        </div>
                      </div>
                    </div>
                  )}
                </section>
              );
            })}
          </div>
        )}
      </div>

      {/* Create Team Modal */}
      {showCreateModal && canCreate && (
        <div
          role="dialog"
          aria-modal="true"
          aria-label="Create team"
          className="fixed inset-0 z-[100] flex items-center justify-center bg-stone-950/50 p-4"
          onClick={event => { if (event.target === event.currentTarget && !creating) setShowCreateModal(false); }}
        >
          <div className="max-h-[90vh] w-full max-w-lg overflow-y-auto rounded-2xl border-[3px] border-ink bg-white p-6 shadow-2xl">
            <div className="mb-4 flex items-start justify-between gap-4">
              <div>
                <h3 className="text-lg font-semibold tracking-tight text-stone-900">New team</h3>
                <p className="mt-0.5 text-sm text-stone-500">Create a team for members, keys, rulebooks, and profile types.</p>
              </div>
              <button
                type="button"
                disabled={creating}
                onClick={() => setShowCreateModal(false)}
                aria-label="Close create team modal"
                className="rounded-lg p-1 text-stone-400 hover:bg-stone-100 hover:text-stone-700 disabled:opacity-50"
              >
                <X className="h-5 w-5" />
              </button>
            </div>
            <form onSubmit={handleCreate} className="space-y-4">
              {createError && (
                <div role="alert">
                  <Alert type="error" message={createError} />
                </div>
              )}
              <label className="block text-xs font-semibold uppercase tracking-wide text-stone-600">
                Name <span className="text-red-600">*</span>
                <input
                  type="text"
                  required
                  maxLength={120}
                  value={createForm.name}
                  onChange={e => setCreateForm({ ...createForm, name: e.target.value })}
                  disabled={creating}
                  placeholder="Payments"
                  className={fieldClass}
                />
              </label>
              <label className="block text-xs font-semibold uppercase tracking-wide text-stone-600">
                Description
                <textarea
                  rows={3}
                  maxLength={500}
                  value={createForm.description}
                  onChange={e => setCreateForm({ ...createForm, description: e.target.value })}
                  disabled={creating}
                  placeholder="Optional description"
                  className={fieldClass}
                />
              </label>
              <div className="flex justify-end gap-3 border-t border-stone-100 pt-4">
                <button
                  type="button"
                  disabled={creating}
                  onClick={() => setShowCreateModal(false)}
                  className="rounded-lg border-2 border-ink bg-white px-4 py-2 text-sm font-extrabold text-ink hover:bg-stone-100 disabled:opacity-50 press"
                >
                  Cancel
                </button>
                <button
                  type="submit"
                  disabled={creating || !createForm.name.trim()}
                  className="rounded-lg border-[2.5px] border-ink bg-pitch px-4 py-2 text-sm font-extrabold text-ink shadow-sm disabled:opacity-50 press"
                >
                  {creating ? 'Creating…' : 'Create team'}
                </button>
              </div>
            </form>
          </div>
        </div>
      )}

      {/* Edit Team Modal */}
      {editingTeam && canUpdate && (
        <div
          role="dialog"
          aria-modal="true"
          aria-label={`Edit team ${editingTeam.name}`}
          className="fixed inset-0 z-[100] flex items-center justify-center bg-stone-950/50 p-4"
          onClick={event => { if (event.target === event.currentTarget && !savingEdit) setEditingTeam(null); }}
        >
          <div className="max-h-[90vh] w-full max-w-lg overflow-y-auto rounded-2xl border-[3px] border-ink bg-white p-6 shadow-2xl">
            <div className="mb-4 flex items-start justify-between gap-4">
              <div>
                <h3 className="text-lg font-semibold tracking-tight text-stone-900">Edit team</h3>
                <p className="mt-0.5 text-sm text-stone-500">
                  Update the name or description for <span className="font-medium text-stone-800">{editingTeam.name}</span>.
                </p>
              </div>
              <button
                type="button"
                disabled={savingEdit}
                onClick={() => setEditingTeam(null)}
                aria-label="Close edit team modal"
                className="rounded-lg p-1 text-stone-400 hover:bg-stone-100 hover:text-stone-700 disabled:opacity-50"
              >
                <X className="h-5 w-5" />
              </button>
            </div>
            <form onSubmit={handleEdit} className="space-y-4">
              {editError && (
                <div role="alert">
                  <Alert type="error" message={editError} />
                </div>
              )}
              <label className="block text-xs font-semibold uppercase tracking-wide text-stone-600">
                Name <span className="text-red-600">*</span>
                <input
                  type="text"
                  required
                  maxLength={120}
                  value={editForm.name}
                  onChange={e => setEditForm({ ...editForm, name: e.target.value })}
                  disabled={savingEdit}
                  className={fieldClass}
                />
              </label>
              <label className="block text-xs font-semibold uppercase tracking-wide text-stone-600">
                Description
                <textarea
                  rows={3}
                  maxLength={500}
                  value={editForm.description}
                  onChange={e => setEditForm({ ...editForm, description: e.target.value })}
                  disabled={savingEdit}
                  placeholder="Optional description"
                  className={fieldClass}
                />
              </label>
              <div className="flex justify-end gap-3 border-t border-stone-100 pt-4">
                <button
                  type="button"
                  disabled={savingEdit}
                  onClick={() => setEditingTeam(null)}
                  className="rounded-lg border-2 border-ink bg-white px-4 py-2 text-sm font-extrabold text-ink hover:bg-stone-100 disabled:opacity-50 press"
                >
                  Cancel
                </button>
                <button
                  type="submit"
                  disabled={savingEdit || !editForm.name.trim()}
                  className="rounded-lg border-[2.5px] border-ink bg-pitch px-4 py-2 text-sm font-extrabold text-ink shadow-sm disabled:opacity-50 press"
                >
                  {savingEdit ? 'Saving…' : 'Save changes'}
                </button>
              </div>
            </form>
          </div>
        </div>
      )}

      {/* Delete Team Confirmation Modal */}
      {deletingTeam && canDelete && (
        <div
          role="dialog"
          aria-modal="true"
          aria-label={`Delete team ${deletingTeam.name}`}
          className="fixed inset-0 z-[100] flex items-center justify-center bg-stone-950/50 p-4"
          onClick={event => { if (event.target === event.currentTarget && !deleting) setDeletingTeam(null); }}
        >
          <div className="max-h-[90vh] w-full max-w-lg overflow-y-auto rounded-2xl border-[3px] border-ink bg-white p-6 shadow-2xl">
            <div className="mb-4 flex items-start justify-between gap-4">
              <div>
                <h3 className="text-lg font-semibold tracking-tight text-stone-900">
                  Delete {deletingTeam.name}
                </h3>
                <p className="mt-0.5 text-sm text-stone-500">
                  Reassign this team&apos;s resources before deleting it.
                </p>
              </div>
              <button
                type="button"
                disabled={deleting}
                onClick={() => setDeletingTeam(null)}
                aria-label="Close delete team modal"
                className="rounded-lg p-1 text-stone-400 hover:bg-stone-100 hover:text-stone-700 disabled:opacity-50"
              >
                <X className="h-5 w-5" />
              </button>
            </div>
            <form onSubmit={handleDelete} className="space-y-4">
              {deleteError && (
                <div role="alert">
                  <Alert type="error" message={deleteError} />
                </div>
              )}

              <Alert
                type="warning"
                message="This team's threads will stay with the deleted team and become visible to admins only. Threads shared with other teams stay visible to those teams."
              />

              <div>
                <label
                  htmlFor="delete-team-move-to"
                  className="block text-xs font-semibold uppercase tracking-wide text-stone-600"
                >
                  Move people, service accounts, rulebooks &amp; profile types to <span className="text-red-600">*</span>
                </label>
                <TeamSelect
                  id="delete-team-move-to"
                  required
                  teams={activeTeams}
                  excludeId={deletingTeam.id}
                  value={moveTo}
                  onChange={setMoveTo}
                  disabled={deleting}
                  emptyLabel="No other active teams available"
                  className={fieldClass}
                />
              </div>

              {(() => {
                const plural = (n: number, one: string, many: string) => `${n} ${n === 1 ? one : many}`;
                const moving = [
                  plural(deletingTeam.members?.length ?? 0, 'person', 'people'),
                  plural(deletingTeam.serviceAccounts?.length ?? 0, 'service account', 'service accounts'),
                  plural(deletingTeam.rulebooks?.length ?? 0, 'rulebook', 'rulebooks'),
                  plural(deletingTeam.profileTypes?.length ?? 0, 'profile type', 'profile types'),
                ];
                const targetName = activeTeams.find(t => t.id === moveTo)?.name ?? 'the selected team';
                return (
                  <p className="text-sm text-stone-700">
                    Moving to <span className="font-semibold text-ink">{targetName}</span>: {moving.join(', ')}.
                  </p>
                );
              })()}

              <div>
                <label htmlFor="delete-team-confirm" className="block text-xs font-semibold uppercase tracking-wide text-stone-600">
                  Type <span className="font-mono normal-case text-ink">{deletingTeam.name}</span> to confirm
                </label>
                <input
                  id="delete-team-confirm"
                  type="text"
                  autoComplete="off"
                  value={deleteConfirmText}
                  onChange={event => setDeleteConfirmText(event.target.value)}
                  disabled={deleting}
                  className={fieldClass}
                />
                <p className="mt-1.5 text-xs text-stone-500">Deleting a team can&apos;t be undone.</p>
              </div>

              <div className="flex justify-end gap-3 border-t border-stone-100 pt-4">
                <button
                  type="button"
                  disabled={deleting}
                  onClick={() => setDeletingTeam(null)}
                  className="rounded-lg border-2 border-ink bg-white px-4 py-2 text-sm font-extrabold text-ink hover:bg-stone-100 disabled:opacity-50 press"
                >
                  Cancel
                </button>
                <button
                  type="submit"
                  disabled={deleting || !moveTo || moveTo === deletingTeam.id || !deleteConfirmed}
                  className="rounded-lg border-[2.5px] border-ink bg-coral px-4 py-2 text-sm font-extrabold text-ink shadow-sm disabled:opacity-50 press"
                >
                  {deleting ? 'Deleting…' : 'Delete team'}
                </button>
              </div>
            </form>
          </div>
        </div>
      )}
    </>
  );
}
