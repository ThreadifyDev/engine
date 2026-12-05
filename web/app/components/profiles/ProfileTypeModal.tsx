import { useState, useEffect, useRef, useId } from 'react';
import { createPortal } from 'react-dom';
import { useNavigate } from 'react-router';
import { useQueryClient } from '@tanstack/react-query';
import { useAgent } from '~/components/agent/agent-context';
import { X, Settings, Plus, FileJson, LayoutTemplate, Edit2, Copy } from 'lucide-react';
import Alert, { isCreditError } from '~/components/Alert';
import { api, ValidationError } from '~/lib/api';
import type { EntityProfileType, EntityProfileTypeDeclaration, MetricsTemplateResponse, EntityTypeMetric, ParameterDefinition, CustomMetricDefinition } from '~/lib/api';
import { formatTeamError } from '~/lib/team-errors';
import { usePermissions } from '~/components/SessionProvider';
import { TeamSelect } from '~/components/TeamSelect';
import { useTeams } from '~/hooks/useTeams';
import { TagInput } from './TagInput';
import SentenceBuilderMetricForm from './SentenceBuilderMetricForm';

interface ProfileTypeModalProps {
  isOpen: boolean;
  onClose: () => void;
  mode: 'create' | 'edit';
  initialData?: EntityProfileType | null;
  metricsTemplates: MetricsTemplateResponse[];
  onRefresh: () => Promise<void>;
  persistedTypes?: string[];
  embedded?: boolean;
  onSaved?: (type: EntityProfileType) => void;
  onDraftChange?: (draft: Partial<EntityProfileType>, dirty: boolean) => void;
  metricOverride?: EntityTypeMetric[] | null;
  readOnly?: boolean;
}

export function ProfileTypeModal({
  isOpen,
  onClose,
  mode,
  initialData,
  metricsTemplates,
  onRefresh,
  persistedTypes = [],
  embedded = false, onSaved, onDraftChange, metricOverride, readOnly = false,
}: ProfileTypeModalProps) {
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const { isEnabled: agentEnabled } = useAgent();
  const { can } = usePermissions();
  const canAssignTeam = mode === 'create' && can('team.assign');
  const { activeTeams, defaultTeam, isLoading: teamsLoading } = useTeams({
    includeDeleted: false,
    enabled: isOpen && canAssignTeam,
  });

  const defaultData = { name: '', type: [], description: '', metrics: [] };
  const [formData, setFormData] = useState<Partial<EntityProfileType>>(defaultData);
  const [teamId, setTeamId] = useState('');
  const [designAfterSave, setDesignAfterSave] = useState<'none' | 'manual' | 'ai'>('none');
  const [isSubmitting, setIsSubmitting] = useState(false);
  const [error, setError] = useState<{ message: string; details?: Array<{ field: string; message: string }> } | null>(null);
  const [addingMode, setAddingMode] = useState<'none' | 'custom' | 'template'>('none');
  const [customFormKey, setCustomFormKey] = useState(0);
  const [editingMetricIndex, setEditingMetricIndex] = useState<number | null>(null);
  const dialogRef = useRef<HTMLDialogElement>(null);
  const titleId = useId();

  useEffect(() => {
    if (!isOpen || embedded) return;
    const dialog = dialogRef.current;
    dialog?.showModal();
    const previousOverflow = document.body.style.overflow;
    document.body.style.overflow = 'hidden';
    return () => {
      dialog?.close();
      document.body.style.overflow = previousOverflow;
    };
  }, [isOpen, embedded]);

  // Reset form when modal opens/closes or initialData changes
  useEffect(() => {
    if (isOpen) {
      setFormData(initialData ? { ...initialData } : { ...defaultData });
      setTeamId(canAssignTeam ? (initialData?.team_id || defaultTeam?.id || '') : '');
      setError(null);
      setDesignAfterSave('none');
      setAddingMode('none');
      setEditingMetricIndex(null);
    }
  }, [isOpen, initialData, canAssignTeam]);

  useEffect(() => {
    if (isOpen && canAssignTeam && !teamId && defaultTeam?.id) {
      setTeamId(defaultTeam.id);
    }
  }, [isOpen, canAssignTeam, teamId, defaultTeam?.id]);

  useEffect(() => {
    if (metricOverride) setFormData(current => ({ ...current, metrics: metricOverride }));
  }, [metricOverride]);
  useEffect(() => {
    onDraftChange?.(formData, JSON.stringify(formData) !== JSON.stringify(initialData ?? defaultData));
  }, [formData, initialData, onDraftChange]);

  if (!isOpen) return null;

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (canAssignTeam && teamsLoading) return;
    if (formData.type?.length === 0) {
      setError({ message: 'At least one Type Key is required.' });
      return;
    }

    setError(null);
    try {
      setIsSubmitting(true);

      const resolvedTeamId = canAssignTeam ? (teamId || defaultTeam?.id || undefined) : undefined;
      const payload: EntityProfileTypeDeclaration = {
        name: formData.name || '',
        type: formData.type || [],
        description: formData.description || '',
        ...(resolvedTeamId ? { team_id: resolvedTeamId } : {}),
        metrics: (formData.metrics || []).map(({ id: _id, ...metric }) => metric),
      };

      let profileSlug = payload.name.toLowerCase().replace(/[^a-z0-9]+/g, '_').replace(/^_+|_+$/g, '');
      if (mode === 'edit' && initialData) {
        // GraphQL profile summaries do not include the management API identity.
        profileSlug = initialData.slug;
        if (!profileSlug) {
          const types = await api.listEntityProfileTypes();
          profileSlug = types.data?.find((item: EntityProfileType) => item.id === initialData.id)?.slug ?? '';
          if (!profileSlug) throw new Error('Could not find the saved profile definition. Reload and try again.');
        }
      }
      const result = await api.applyEntityProfileType(profileSlug, payload);
      if (onSaved) {
        // Apply returns the declaration; hydrate database-assigned metric IDs for presentation bindings.
        const persisted = await api.listEntityProfileTypes();
        const updated = persisted.data?.find((item: EntityProfileType) => item.id === result.data.id);
        if (!updated) throw new Error('The configuration was saved, but could not be reloaded. Reload before configuring its presentation.');
        onSaved(updated);
      }
      if (!embedded) onClose();
      await Promise.all([
        onRefresh(),
        queryClient.invalidateQueries({ queryKey: ['teams'] }),
      ]);
      if (!embedded && designAfterSave !== 'none') navigate(`/u/profile-views/${encodeURIComponent(payload.name)}${agentEnabled && designAfterSave === 'ai' ? '?ai=1' : ''}`);
    } catch (err: any) {
      if (err instanceof ValidationError) {
        setError({
          message: err.message,
          details: err.details,
        });
      } else {
        setError({
          message: formatTeamError(err, `Failed to ${mode} profile type`),
        });
      }
    } finally {
      setIsSubmitting(false);
    }
  };

  const addTemplateMetric = (templateId: string) => {
    setFormData({
      ...formData,
      metrics: [...(formData.metrics || []), { template_id: templateId, parameters: {} }]
    });
  };

  const addCustomMetric = (definition: CustomMetricDefinition) => {
    if (editingMetricIndex !== null) {
      // Update existing metric
      const metrics = formData.metrics || [];
      const newMetrics = [...metrics];
      newMetrics[editingMetricIndex] = { ...newMetrics[editingMetricIndex], custom_definition: definition };
      setFormData({ ...formData, metrics: newMetrics });
      
      setEditingMetricIndex(null);
      setAddingMode('none');
    } else {
      // Add new metric
      setFormData({
        ...formData,
        metrics: [...(formData.metrics || []), { custom_definition: definition }]
      });
      setAddingMode('none');
    }
    setCustomFormKey(k => k + 1);
  };

  const removeMetric = (idx: number) => {
    const metrics = formData.metrics || [];
    const newMetrics = [...metrics];
    newMetrics.splice(idx, 1);
    setFormData({ ...formData, metrics: newMetrics });
  };

  const updateMetric = (idx: number, updated: EntityTypeMetric) => {
    const metrics = formData.metrics || [];
    const newMetrics = [...metrics];
    newMetrics[idx] = updated;
    setFormData({ ...formData, metrics: newMetrics });
  };

  const duplicateMetric = (idx: number) => {
    const metrics = formData.metrics || [];
    const source = metrics[idx];
    if (!source) return;

    // Create a clone without the ID
    const clone: EntityTypeMetric = JSON.parse(JSON.stringify(source));
    delete clone.id;

    if (clone.custom_definition) {
      clone.custom_definition.name = `${clone.custom_definition.name} (Copy)`;
    }

    const newMetrics = [...metrics];
    // Insert after the original
    newMetrics.splice(idx + 1, 0, clone);
    setFormData({ ...formData, metrics: newMetrics });
  };

  const content = (
      <div className={embedded ? "min-w-0 overflow-hidden rounded-2xl border-[3px] border-ink bg-white shadow-md" : "flex max-h-[calc(100dvh_-_2rem)] min-h-0 flex-col"}>
        <div className="flex shrink-0 items-center justify-between border-b border-stone-100 bg-stone-50/60 px-6 py-5">
          <h2 id={titleId} className="text-lg font-semibold tracking-tight text-stone-900">
            {embedded ? 'Data & metrics' : mode === 'edit' ? 'Edit Profile Type' : 'Create Profile Type'}
          </h2>
          {!embedded && <button
            type="button"
            aria-label="Close profile definition"
            disabled={isSubmitting}
            onClick={onClose}
            className="text-gray-400 hover:text-gray-600"
          >
            <X className="w-5 h-5" />
          </button>}
        </div>
        <form onSubmit={handleSubmit} className={embedded ? "flex flex-col" : "flex min-h-0 flex-1 flex-col overflow-hidden"}>
          {/* The embedded editor scrolls with the page. Only the bounded dialog
              needs its own scroll container and scroll containment. */}
          <div className={embedded ? undefined : "min-h-0 flex-1 overflow-y-auto overscroll-contain"}>
            <div className="grid grid-cols-1 md:grid-cols-2 gap-0">
              {/* Left column — Profile Info */}
              <div className="space-y-5 border-b border-stone-100 p-6 md:border-b-0 md:border-r">
                {error && (
                  <Alert
                    type="error"
                    message={error.message}
                    details={error.details}
                    className="mb-4"
                    action={
                      isCreditError(error.message)
                        ? { label: 'Go to Billing', onClick: () => navigate('/u/settings?tab=billing'), variant: 'primary' }
                        : undefined
                    }
                  />
                )}
                <div>
                  <label className="block text-sm font-medium text-gray-700 mb-1">Name</label>
                  <input
                    type="text"
                    required
                    disabled={mode === 'edit'}
                    value={formData.name || ''}
                    onChange={e => setFormData({...formData, name: e.target.value})}
                    placeholder="e.g. Courier Profile"
                    className="w-full rounded-lg border-2 border-ink px-3 py-2.5 text-sm outline-none focus:border-ink focus:ring-[3px] focus:ring-cloud-dark disabled:bg-gray-100 disabled:text-gray-500"
                  />
                  {mode === 'edit' && <p className="text-xs text-gray-500 mt-1">The name is the profile identity. Rename it with an explicit rename operation.</p>}
                </div>
                {canAssignTeam && (
                  <div>
                    <label htmlFor="profile-type-team" className="block text-sm font-medium text-gray-700 mb-1">Team</label>
                    <TeamSelect
                      id="profile-type-team"
                      teams={activeTeams}
                      value={teamId || defaultTeam?.id || ''}
                      onChange={setTeamId}
                      loading={teamsLoading}
                      disabled={isSubmitting}
                      className="w-full rounded-lg border-2 border-ink bg-white px-3 py-2.5 text-sm outline-none focus:border-ink focus:ring-[3px] focus:ring-cloud-dark disabled:bg-gray-100 disabled:text-gray-500"
                    />
                    <p className="text-xs text-gray-500 mt-1">
                      Profiles and metrics for this type are scoped to the selected team.
                    </p>
                  </div>
                )}
                <div>
                  <label className="block text-sm font-medium text-gray-700 mb-1">Type Key(s)</label>
                  <TagInput
                    tags={formData.type || []}
                    persistedTags={mode === 'edit' ? persistedTypes : []}
                    onChange={tags => setFormData({...formData, type: tags})}
                    placeholder={mode === 'create' ? "e.g. courier_id" : "Add more keys..."}
                  />
                  <p className="text-xs text-gray-500 mt-1">
                    {mode === 'edit'
                      ? "Already persisted keys cannot be removed. You can add new keys."
                      : "Press Enter, comma, or space to add a key. Keys must match how entities are referenced in thread steps."}
                  </p>
                </div>
                <div>
                  <label className="block text-sm font-medium text-gray-700 mb-1">Description</label>
                  <textarea
                    rows={4}
                    maxLength={255}
                    value={formData.description || ''}
                    onChange={e => setFormData({...formData, description: e.target.value})}
                    placeholder="Optional description (max 255 chars)..."
                    className="w-full rounded-lg border-2 border-ink px-3 py-2.5 text-sm outline-none focus:border-ink focus:ring-[3px] focus:ring-cloud-dark resize-none"
                  />
                  <div className="text-right text-[10px] text-gray-400 mt-1">
                    {(formData.description || '').length}/255
                  </div>
                </div>
              </div>

              {/* Right column — Metrics */}
              <div className="p-6 flex flex-col">
                <h3 className="text-sm font-semibold text-gray-900 mb-3">Metrics Configuration</h3>

                <div className="flex-1 space-y-3 min-h-[120px]">
                  {formData.metrics && formData.metrics.length > 0 ? (
                    formData.metrics.map((m, idx) => {
                      if (m.custom_definition) {
                        return (
                          <CustomMetricCard
                            key={`custom-${idx}`}
                            metric={m}
                            onRemove={() => removeMetric(idx)}
                            onDuplicate={() => duplicateMetric(idx)}
                            onEdit={() => {
                              setAddingMode('custom');
                              setCustomFormKey(k => k + 1);
                              setEditingMetricIndex(idx);
                            }}
                          />
                        );
                      }
                      const template = metricsTemplates.find(t => t.id === m.template_id);
                      if (!template) return null;
                      return (
                        <MetricSelectionCard
                          key={`${m.template_id}-${idx}`}
                          template={template}
                          metric={m}
                          onChange={(updatedMetric) => updateMetric(idx, updatedMetric)}
                          onRemove={() => removeMetric(idx)}
                          onDuplicate={() => duplicateMetric(idx)}
                        />
                      );
                    })
                  ) : (
                    <div className="rounded-xl border-2 border-dashed border-ink/40 bg-stone-50 p-6 text-center">
                      <p className="text-sm text-gray-500">No metrics configured yet.</p>
                      <p className="text-xs text-gray-400 mt-1">Add custom metrics or choose from templates.</p>
                    </div>
                  )}
                </div>

                {/* Inline metric addition controls */}
                <div className="mt-4 pt-4 border-t border-gray-100">
                  {addingMode === 'none' && (
                    <div className="flex gap-2">
                      <button
                        type="button"
                        onClick={() => setAddingMode('custom')}
                        className="flex flex-1 items-center justify-center gap-2 rounded-lg bg-pitch px-4 py-2.5 text-sm font-extrabold text-ink border-[2.5px] border-ink shadow-sm press"
                      >
                        <Plus className="w-4 h-4" />
                        Custom Metric
                      </button>
                      <button
                        type="button"
                        onClick={() => setAddingMode('template')}
                        className="flex flex-1 items-center justify-center gap-2 rounded-lg border-2 border-ink bg-white px-4 py-2.5 text-sm font-extrabold text-ink transition-colors hover:bg-stone-50 shadow-sm press"
                      >
                        <LayoutTemplate className="w-4 h-4" />
                        From Template
                      </button>
                    </div>
                  )}

                  {addingMode === 'custom' && (
                    <div className="rounded-xl border-2 border-ink bg-stone-50 p-4">
                      <div className="flex items-center justify-between mb-3">
                        <h4 className="text-sm font-semibold text-gray-900">
                          {editingMetricIndex !== null ? 'Edit Custom Metric' : 'New Custom Metric'}
                        </h4>
                        <button
                          type="button"
                          onClick={() => {
                            setAddingMode('none');
                            setEditingMetricIndex(null);
                          }}
                          className="text-gray-400 hover:text-gray-600"
                        >
                          <X className="w-4 h-4" />
                        </button>
                      </div>
                      <SentenceBuilderMetricForm
                        key={customFormKey}
                        initialData={editingMetricIndex !== null ? formData.metrics?.[editingMetricIndex]?.custom_definition : undefined}
                        onSubmit={addCustomMetric}
                        onCancel={() => {
                          setAddingMode('none');
                          setEditingMetricIndex(null);
                        }}
                      />
                    </div>
                  )}

                  {addingMode === 'template' && (
                    <div className="rounded-xl border-2 border-ink bg-stone-50 p-4">
                      <div className="flex items-center justify-between mb-3">
                        <h4 className="text-sm font-semibold text-gray-900">Choose a Template</h4>
                        <button
                          type="button"
                          onClick={() => setAddingMode('none')}
                          className="text-gray-400 hover:text-gray-600"
                        >
                          <X className="w-4 h-4" />
                        </button>
                      </div>
                      {metricsTemplates.length === 0 ? (
                        <p className="text-sm text-gray-500 italic">No templates available.</p>
                      ) : (
                        <div className="grid grid-cols-1 sm:grid-cols-2 gap-2">
                          {metricsTemplates.map((t) => (
                            <button
                              key={t.id}
                              type="button"
                              onClick={() => addTemplateMetric(t.id)}
                              className="press text-left px-3 py-2.5 text-sm font-bold text-ink bg-white border-2 border-ink rounded-lg shadow-sm hover:bg-sun-light"
                            >
                              <span className="font-medium">{t.metrics_name}</span>
                              {(t.parameter_definitions || []).length > 0 && (
                                <span className="block text-xs text-gray-400 mt-0.5">
                                  {(t.parameter_definitions || []).length} parameter{(t.parameter_definitions || []).length !== 1 ? 's' : ''}
                                </span>
                              )}
                            </button>
                          ))}
                        </div>
                      )}
                    </div>
                  )}
                </div>
              </div>
            </div>
          {!embedded && <div className="border-t border-gray-200 bg-stone-50 px-6 py-4">
            <label className="block text-sm font-medium text-stone-700">After saving</label>
            <select aria-label="After saving profile type" value={!agentEnabled && designAfterSave === 'ai' ? 'manual' : designAfterSave} onChange={event => setDesignAfterSave(event.target.value as 'none' | 'manual' | 'ai')} className="mt-2 w-full rounded-lg border-2 border-ink bg-white px-3 py-2 text-sm">
              <option value="none">{mode === 'edit' ? 'Stay on this page' : 'Use the standard profile view'}</option>
              <option value="manual">Design profile view manually</option>
              {agentEnabled && <option value="ai">Design profile with AI</option>}
            </select>
            <p className="mt-2 text-xs text-stone-500">Optional. Customize the overview now or later from the profile type definition.</p>
          </div>}
          </div>
          {!readOnly && (
          <div className="flex shrink-0 justify-end gap-3 border-t border-stone-100 bg-stone-50/70 px-6 py-4">
            <button
              type="button"
              onClick={embedded ? () => setFormData(initialData ?? defaultData) : onClose}
              disabled={isSubmitting}
              className="px-4 py-2 text-sm font-medium text-gray-700 hover:text-gray-900 transition-colors"
            >
              {embedded ? 'Discard data changes' : 'Cancel'}
            </button>
            <button
              type="submit"
              disabled={isSubmitting || (canAssignTeam && teamsLoading)}
              className="rounded-lg bg-pitch px-5 py-2.5 text-sm font-extrabold text-ink disabled:opacity-50 flex items-center border-[2.5px] border-ink shadow-sm press"
            >
              {isSubmitting ? (
                <>
                  <svg className="animate-spin -ml-1 mr-2 h-4 w-4 text-white" fill="none" viewBox="0 0 24 24">
                    <circle className="opacity-25" cx="12" cy="12" r="10" stroke="currentColor" strokeWidth="4" />
                    <path className="opacity-75" fill="currentColor" d="M4 12a8 8 0 018-8V0C5.373 0 0 5.373 0 12h4zm2 5.291A7.962 7.962 0 014 12H0c0 3.042 1.135 5.824 3 7.938l3-2.647z" />
                  </svg>
                  Saving...
                </>
              ) : embedded ? 'Save data & metrics' : mode === 'edit' ? 'Save Changes' : 'Create Profile Type'}
            </button>
          </div>
          )}
        </form>
      </div>
  );
  if (embedded) return content;
  return createPortal(<dialog ref={dialogRef} aria-labelledby={titleId} onCancel={event => { event.preventDefault(); if (!isSubmitting) onClose(); }} className="fixed inset-0 m-auto w-[calc(100%_-_2rem)] max-w-5xl max-h-[calc(100dvh_-_2rem)] overflow-hidden rounded-2xl border-[3px] border-ink bg-white p-0 shadow-xl backdrop:bg-black/50 backdrop:backdrop-blur-sm">{content}</dialog>, document.body);
}

// Sub-component for Metric Configuration
function MetricSelectionCard({
  template,
  metric,
  onChange,
  onRemove,
  onDuplicate
}: {
  template: MetricsTemplateResponse;
  metric: EntityTypeMetric;
  onChange: (m: EntityTypeMetric) => void;
  onRemove: () => void;
  onDuplicate: () => void;
}) {
  const handleParamChange = (param: string, value: any) => {
    onChange({
      ...metric,
      parameters: { ...metric.parameters, [param]: value }
    });
  };

  const renderParamInput = (def: ParameterDefinition) => {
    const val = metric.parameters?.[def.name];

    switch (def.type) {
      case 'enum':
        return (
          <select
            value={val || ''}
            onChange={(e) => handleParamChange(def.name, e.target.value)}
            className="w-full px-2 py-1.5 text-sm border-2 border-ink rounded focus:border-ink focus:ring-[3px] focus:ring-cloud-dark outline-none bg-white"
          >
            <option value="" disabled>Select {def.name}...</option>
            {(def.values || []).map((v: string) => (
              <option key={v} value={v}>{v}</option>
            ))}
          </select>
        );

      case 'number':
        return (
          <input
            type="number"
            value={val || ''}
            onChange={(e) => handleParamChange(def.name, e.target.value)}
            className="w-full px-2 py-1.5 text-sm border-2 border-ink rounded focus:border-ink focus:ring-[3px] focus:ring-cloud-dark outline-none bg-white"
            placeholder={def.description || `Enter ${def.name}...`}
          />
        );

      case 'boolean':
        return (
          <label className="flex items-center gap-2 cursor-pointer select-none">
            <div className="relative">
              <input
                type="checkbox"
                checked={val === true || val === 'true'}
                onChange={(e) => handleParamChange(def.name, e.target.checked)}
                className="sr-only peer"
              />
              <div className="w-10 h-6 bg-stone-200 border-2 border-ink peer-focus-visible:outline-none peer-focus-visible:ring-[3px] peer-focus-visible:ring-cloud-dark rounded-full peer peer-checked:after:translate-x-4 after:content-[''] after:absolute after:top-[4px] after:left-[4px] after:bg-white after:border-2 after:border-ink after:rounded-full after:h-4 after:w-4 after:transition-all peer-checked:bg-pitch" />
            </div>
            <span className="text-sm text-gray-700">{def.description || def.name}</span>
          </label>
        );

      case 'string':
      default:
        return (
          <input
            type="text"
            value={val || ''}
            onChange={(e) => handleParamChange(def.name, e.target.value)}
            className="w-full px-2 py-1.5 text-sm border-2 border-ink rounded focus:border-ink focus:ring-[3px] focus:ring-cloud-dark outline-none bg-white"
            placeholder={def.description || `Enter ${def.name}...`}
          />
        );
    }
  };

  return (
    <div className="rounded-xl border-2 border-ink bg-stone-50 p-4 relative group">
      <div className="absolute right-3 top-3 flex gap-1">
        <button
          type="button"
          onClick={onDuplicate}
          className="p-1 text-gray-400 hover:text-black hover:bg-gray-100 rounded transition-colors"
          title="Duplicate metric"
        >
          <Copy className="w-3.5 h-3.5" />
        </button>
        <button
          type="button"
          onClick={onRemove}
          className="p-1 text-gray-400 hover:text-red-500 hover:bg-red-50 rounded transition-colors"
          title="Remove metric"
        >
          <X className="w-4 h-4" />
        </button>
      </div>

      <div className="flex items-center gap-2 mb-3">
        <Settings className="w-4 h-4 text-gray-500" />
        <h4 className="text-sm font-semibold text-gray-900">{template.metrics_name}</h4>
      </div>

      {(template.parameter_definitions || []).length === 0 ? (
        <p className="text-xs text-gray-500 italic">No configuration required for this metric.</p>
      ) : (
        <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
          {(template.parameter_definitions || []).map((def) => (
            <div key={def.name} className="flex flex-col gap-1">
              <label className="text-xs font-mono text-gray-600">@{def.name}</label>
              {renderParamInput(def)}
            </div>
          ))}
        </div>
      )}
    </div>
  );
}

// Card displaying a custom metric definition
function CustomMetricCard({
  metric,
  onRemove,
  onDuplicate,
  onEdit,
}: {
  metric: EntityTypeMetric;
  onRemove: () => void;
  onDuplicate: () => void;
  onEdit: () => void;
}) {
  const def = metric.custom_definition!;
  const targetLabel = def.target === 'step' ? `Step${def.step_name ? ` (${def.step_name})` : ''}` : 'Thread';

  return (
    <div className="rounded-xl border-2 border-ink bg-stone-50 p-4 relative group">
      <div className="absolute right-3 top-3 flex gap-1">
        <button
          type="button"
          onClick={onDuplicate}
          className="p-1 text-gray-400 hover:text-black hover:bg-gray-100 rounded transition-colors"
          title="Duplicate metric"
        >
          <Copy className="w-3.5 h-3.5" />
        </button>
        <button
          type="button"
          onClick={onEdit}
          className="p-1 text-gray-400 hover:text-black hover:bg-gray-100 rounded transition-colors"
          title="Edit metric"
        >
          <Edit2 className="w-3.5 h-3.5" />
        </button>
        <button
          type="button"
          onClick={onRemove}
          className="p-1 text-gray-400 hover:text-red-500 hover:bg-red-50 rounded transition-colors"
          title="Remove metric"
        >
          <X className="w-4 h-4" />
        </button>
      </div>

      <div className="flex items-center gap-2 mb-2">
        <FileJson className="w-4 h-4 text-gray-500" />
        <h4 className="text-sm font-semibold text-gray-900">{def.name}</h4>
        <span className="text-[10px] font-mono text-gray-500 bg-gray-200 px-1.5 py-0.5 rounded">
          Custom
        </span>
      </div>

      <div className="flex flex-wrap gap-2 text-xs text-gray-600">
        <span className="bg-white border-2 border-ink px-2 py-0.5 rounded">
          Target: {targetLabel}
        </span>
        {def.operation && (
          <span className="bg-white border-2 border-ink px-2 py-0.5 rounded">
            {def.operation}({def.field})
          </span>
        )}
        {def.group_by && def.group_by !== 'none' && (
          <span className="bg-white border-2 border-ink px-2 py-0.5 rounded">
            Group: {def.group_by}
          </span>
        )}
        {/* visualisation badge — commented out for now */}
        {false && def.visualisation && (
          <span className="bg-white border-2 border-ink px-2 py-0.5 rounded">
            {def.visualisation}
          </span>
        )}
      </div>
    </div>
  );
}
