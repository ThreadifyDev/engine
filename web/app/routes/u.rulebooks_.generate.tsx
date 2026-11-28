import { useEffect, useMemo, useState } from 'react';
import { Link, useNavigate } from 'react-router';
import { useQuery } from '@tanstack/react-query';
import { ArrowLeft, ArrowRight, Check, Copy, Loader2, Route, TriangleAlert } from 'lucide-react';
import { api } from '~/lib/api';
import AppLayout from '~/components/AppLayout';
import CodeDiff from '~/components/contracts/CodeDiff';
import {
  decisionOverrides, emptyFilters, initialDecisions, privateKeysFromForm, RULEBOOK_NAME, scoreLabel,
  selectorsFromForm, sharePercent, sinceOptions, suggestedName, undecided,
  type Decision, type DraftResult, type FilterForm, type GeneratedPath, type PathsResult, type ThreadSelectors,
} from '~/components/contracts/generate';

const card = 'rounded-2xl border border-stone-200 bg-white p-5 shadow-sm shadow-stone-200/40 sm:p-6';
const focus = 'focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-emerald-700';
const input = `w-full rounded-lg border border-stone-200 bg-white px-3 py-2 text-sm text-stone-900 placeholder:text-stone-400 ${focus}`;
const primary = `inline-flex items-center gap-2 rounded-lg bg-stone-950 px-4 py-2.5 text-sm font-medium text-white shadow-sm hover:bg-stone-800 disabled:cursor-not-allowed disabled:opacity-50 ${focus}`;
const secondary = `inline-flex items-center gap-2 rounded-lg border border-stone-200 bg-white px-3 py-2 text-sm font-medium text-stone-700 hover:bg-stone-50 ${focus}`;

const scoreClass = {
  right: 'bg-emerald-50 text-emerald-800 ring-emerald-100',
  wrong: 'bg-red-50 text-red-700 ring-red-100',
  unsure: 'bg-amber-50 text-amber-900 ring-amber-200',
};

/** Long IDs (UUIDs) are shortened; short ones are shown whole so they stay distinct. */
function shortId(id: string) {
  return id.length > 12 ? id.slice(0, 8) : id;
}

function errorText(cause: unknown, fallback: string) {
  return cause instanceof Error ? cause.message : fallback;
}

function Field({ label, hint, children }: { label: string; hint?: string; children: React.ReactNode }) {
  return (
    <label className="block min-w-0 text-xs font-semibold text-stone-700">
      {label}
      <span className="mt-1.5 block font-normal">{children}</span>
      {hint && <span className="mt-1 block font-normal text-stone-500">{hint}</span>}
    </label>
  );
}

function StepSection({ n, title, children, id }: { n: number; title: string; children: React.ReactNode; id: string }) {
  return (
    <section aria-labelledby={id} className={card}>
      <h2 id={id} className="mb-4 flex items-center gap-3 text-base font-semibold text-stone-950">
        <span className="flex h-7 w-7 items-center justify-center rounded-full bg-stone-950 text-xs font-semibold text-white">{n}</span>
        {title}
      </h2>
      {children}
    </section>
  );
}

function PathCard({ path, decision, onDecide }: { path: GeneratedPath; decision?: Decision; onDecide: (d: Decision) => void }) {
  const name = `decision-${path.id}`;
  return (
    <li className={`rounded-xl border p-4 ${!decision ? 'border-amber-300 bg-amber-50/40' : 'border-stone-200 bg-white'}`}>
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex flex-wrap items-center gap-2">
          <span className={`rounded-md px-2 py-0.5 text-[11px] font-semibold ring-1 ${scoreClass[path.score]}`}>{scoreLabel[path.score]}</span>
          <span className="text-xs text-stone-600">{path.threads} {path.threads === 1 ? 'thread' : 'threads'} · {sharePercent(path.share)}</span>
        </div>
        <fieldset className="flex items-center gap-1 rounded-lg border border-stone-200 bg-stone-50 p-1 text-xs">
          <legend className="sr-only">Is this path right?</legend>
          {(['right', 'wrong'] as Decision[]).map(option => (
            <label key={option} className={`cursor-pointer rounded-md px-3 py-1.5 font-medium has-[:focus-visible]:outline has-[:focus-visible]:outline-2 has-[:focus-visible]:outline-emerald-700 ${decision === option ? (option === 'right' ? 'bg-emerald-700 text-white' : 'bg-red-600 text-white') : 'text-stone-600 hover:bg-white'}`}>
              <input type="radio" className="sr-only" name={name} value={option} checked={decision === option} onChange={() => onDecide(option)} />
              {option === 'right' ? 'Right' : 'Wrong'}
            </label>
          ))}
        </fieldset>
      </div>
      <div className="mt-3 h-1.5 overflow-hidden rounded-full bg-stone-100" aria-hidden="true">
        <div className="h-full rounded-full bg-stone-400" style={{ width: `${Math.max(2, Math.round(path.share * 100))}%` }} />
      </div>
      <ol className="mt-3 flex flex-wrap items-center gap-1.5 font-mono text-[11px]" aria-label="Steps in order">
        {path.steps.map((step, i) => (
          <li key={i} className="flex items-center gap-1.5">
            {i > 0 && <ArrowRight className="h-3 w-3 text-stone-400" aria-hidden="true" />}
            <span className="rounded-md border border-stone-200 bg-stone-50 px-2 py-1 text-stone-800">{step}</span>
          </li>
        ))}
      </ol>
      <ul className="mt-3 space-y-1 text-xs leading-5 text-stone-600">
        {path.reasons.map(reason => <li key={reason}>{reason}</li>)}
      </ul>
      {path.examples.length > 0 && (
        <p className="mt-2 text-xs text-stone-500">
          Examples:{' '}
          {path.examples.map((id, i) => (
            <span key={id}>{i > 0 && ', '}<Link to={`/u/threads/${encodeURIComponent(id)}`} className="font-mono text-stone-700 underline underline-offset-2">{shortId(id)}</Link></span>
          ))}
        </p>
      )}
    </li>
  );
}

/** Generate a rulebook from threads: pick threads, settle which paths are right, draft, save. */
export default function GenerateRulebook() {
  const navigate = useNavigate();
  const [form, setForm] = useState<FilterForm>(emptyFilters);
  const [mapping, setMapping] = useState(false);
  const [mapError, setMapError] = useState('');
  const [paths, setPaths] = useState<PathsResult | null>(null);
  const [mappedWith, setMappedWith] = useState<FilterForm | null>(null);
  // The exact selectors the paths were mapped with, so the draft sees the same threads.
  const [mappedSelectors, setMappedSelectors] = useState<ThreadSelectors | null>(null);
  const [decisions, setDecisions] = useState<Record<string, Decision>>({});
  const [name, setName] = useState('');
  const [drafting, setDrafting] = useState(false);
  const [draftError, setDraftError] = useState('');
  const [draft, setDraft] = useState<DraftResult | null>(null);
  const [saving, setSaving] = useState(false);
  const [saveError, setSaveError] = useState('');
  const [saved, setSaved] = useState<{ id: string; version: number } | null>(null);
  const [copied, setCopied] = useState(false);
  // When the rulebook already exists, the draft is shown as changes to its latest version.
  const { data: existing } = useQuery({
    queryKey: ['rulebook', draft?.name, 'latest'],
    queryFn: async () => {
      const res = await api.getRulebook(draft!.name) as { version?: { version: number; source?: string; content?: string } };
      return { version: res.version?.version ?? 0, source: res.version?.source ?? res.version?.content ?? '' };
    },
    enabled: !!draft?.exists,
  });

  useEffect(() => {
    if (!api.isAuthenticated()) navigate('/login');
  }, [navigate]);

  const set = (key: keyof FilterForm) => (event: React.ChangeEvent<HTMLInputElement | HTMLSelectElement>) =>
    setForm(prev => ({ ...prev, [key]: event.target.value }));
  const stale = mappedWith !== null && JSON.stringify(mappedWith) !== JSON.stringify(form);
  const left = useMemo(() => (paths ? undecided(paths.paths, decisions) : []), [paths, decisions]);
  const nameOk = RULEBOOK_NAME.test(name);

  const mapPaths = async (event: React.FormEvent) => {
    event.preventDefault();
    setMapping(true);
    setMapError('');
    setPaths(null);
    setDraft(null);
    setSaved(null);
    try {
      const selectors = selectorsFromForm(form);
      const result = await api.generateRulebookPaths({ selectors }) as PathsResult;
      setPaths(result);
      setMappedWith(form);
      setMappedSelectors(selectors);
      setDecisions(initialDecisions(result.paths));
      setName(current => current || suggestedName(form, result));
    } catch (cause) {
      setMapError(errorText(cause, 'Could not map these threads.'));
    } finally {
      setMapping(false);
    }
  };

  const decide = (id: string, d: Decision) => {
    setDecisions(prev => ({ ...prev, [id]: d }));
    setDraft(null);
    setSaved(null);
  };

  const makeDraft = async () => {
    if (!paths || !mappedWith || !mappedSelectors) return;
    setDrafting(true);
    setDraftError('');
    setDraft(null);
    setSaved(null);
    try {
      const result = await api.generateRulebookDraft({
        name,
        selectors: mappedSelectors,
        decisions: decisionOverrides(paths.paths, decisions),
        privateKeys: privateKeysFromForm(mappedWith),
      }) as DraftResult;
      setDraft(result);
    } catch (cause) {
      setDraftError(errorText(cause, 'Could not draft the rulebook.'));
    } finally {
      setDrafting(false);
    }
  };

  const save = async () => {
    if (!draft) return;
    setSaving(true);
    setSaveError('');
    try {
      const res = await api.syncRulebook({ source: draft.source, compiled: draft.compiled, origin: 'generated' }) as {
        contract?: { id: string }; version?: { version: number };
      };
      if (!res.contract?.id || !res.version?.version) throw new Error('The Engine saved the draft but did not say where.');
      setSaved({ id: res.contract.id, version: res.version.version });
    } catch (cause) {
      setSaveError(errorText(cause, 'Could not save the draft.'));
    } finally {
      setSaving(false);
    }
  };

  const copy = async () => {
    if (!draft) return;
    try {
      await navigator.clipboard.writeText(draft.source);
      setCopied(true);
      window.setTimeout(() => setCopied(false), 2000);
    } catch {
      setCopied(false);
    }
  };

  return (
    <AppLayout>
      <div className="min-h-screen bg-[#f8f8f6] px-4 py-7 sm:px-7 sm:py-10 lg:px-10">
        <div className="mx-auto max-w-5xl space-y-6">
          <Link to="/u/rulebooks" className={`inline-flex items-center gap-2 text-sm font-medium text-stone-500 hover:text-stone-900 ${focus}`}>
            <ArrowLeft className="h-4 w-4" /> All rulebooks
          </Link>
          <header>
            <p className="mb-2 text-[11px] font-semibold uppercase tracking-[0.18em] text-emerald-700">Rulebooks</p>
            <h1 className="text-3xl font-semibold tracking-tight text-stone-950 sm:text-4xl">Generate a rulebook from threads</h1>
            <p className="mt-3 max-w-2xl text-sm leading-6 text-stone-500">
              Pick threads that ran one process. Threadify maps the paths they took and scores each one; you say which are right,
              and it drafts rules that every right path obeys. Nothing goes live: the draft is saved as a new version you pull into your repo.
            </p>
          </header>

          <StepSection n={1} title="Pick the threads" id="pick-heading">
            <form onSubmit={mapPaths} className="space-y-4">
              <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
                <Field label="Rulebook they follow" hint="Leave empty for any.">
                  <input className={input} value={form.contract} onChange={set('contract')} placeholder="refunds" />
                </Field>
                <Field label="Include step">
                  <input className={input} value={form.step} onChange={set('step')} placeholder="issue_refund" />
                </Field>
                <Field label="Tag">
                  <input className={input} value={form.tag} onChange={set('tag')} placeholder="checkout" />
                </Field>
                <Field label="Ref key">
                  <input className={input} value={form.refKey} onChange={set('refKey')} placeholder="customer_tier" />
                </Field>
                <Field label="Ref value">
                  <input className={input} value={form.refValue} onChange={set('refValue')} placeholder="enterprise" />
                </Field>
                <Field label="Outcome">
                  <select className={input} value={form.status} onChange={set('status')}>
                    <option value="">Any</option>
                    <option value="completed">Completed</option>
                    <option value="failed">Failed</option>
                    <option value="cancelled">Cancelled</option>
                  </select>
                </Field>
                <Field label="Started">
                  <select className={input} value={form.since} onChange={set('since')}>
                    {sinceOptions.map(o => <option key={o.value} value={o.value}>{o.label}</option>)}
                  </select>
                </Field>
                <Field label="Most threads" hint="Up to 500, newest first.">
                  <input className={input} type="number" min={1} max={500} value={form.limit} onChange={set('limit')} />
                </Field>
                <Field label="Private fields" hint="Comma-separated. Their values never go into the draft.">
                  <input className={input} value={form.privateKeys} onChange={set('privateKeys')} placeholder="customer_email, card_last4" />
                </Field>
              </div>
              <div className="flex flex-wrap items-center gap-3">
                <button type="submit" className={primary} disabled={mapping}>
                  {mapping ? <Loader2 className="h-4 w-4 animate-spin" aria-hidden="true" /> : <Route className="h-4 w-4" aria-hidden="true" />}
                  {paths ? 'Map paths again' : 'Map paths'}
                </button>
                {stale && <span className="text-xs text-amber-800">The filters changed since these paths were mapped.</span>}
              </div>
              {mapError && <p role="alert" className="rounded-lg border border-red-100 bg-red-50 px-3 py-2 text-sm text-red-700">{mapError}</p>}
            </form>
          </StepSection>

          {paths && (
            <StepSection n={2} title="Say which paths are right" id="paths-heading">
              <p className="text-sm leading-6 text-stone-600">
                {paths.threadsFinished} finished {paths.threadsFinished === 1 ? 'thread' : 'threads'}
                {paths.threadsActive > 0 && ` (${paths.threadsActive} still running and left out)`} took {paths.paths.length} {paths.paths.length === 1 ? 'path' : 'paths'}.
                {paths.usualEnd && <> Most completed threads end on <code className="rounded bg-stone-100 px-1 font-mono text-xs">{paths.usualEnd}</code>.</>}
                {paths.liveVersion && <> Paths were also checked against the live rulebook (version {paths.liveVersion}).</>}
              </p>
              {paths.warnings?.map(w => (
                <p key={w} role="status" className="mt-3 flex items-start gap-2 rounded-lg border border-amber-200 bg-amber-50 px-3 py-2 text-sm text-amber-900">
                  <TriangleAlert className="mt-0.5 h-4 w-4 shrink-0" aria-hidden="true" /> {w}
                </p>
              ))}
              <p aria-live="polite" className={`mt-3 text-sm font-medium ${left.length ? 'text-amber-800' : 'text-emerald-800'}`}>
                {left.length ? `${left.length} unsure ${left.length === 1 ? 'path' : 'paths'} left to decide.` : 'Every path is decided. You can change any of them.'}
              </p>
              <ul className="mt-4 space-y-3">
                {paths.paths.map(p => <PathCard key={p.id} path={p} decision={decisions[p.id]} onDecide={d => decide(p.id, d)} />)}
              </ul>
            </StepSection>
          )}

          {paths && (
            <StepSection n={3} title="Draft the rulebook" id="draft-heading">
              <div className="flex flex-wrap items-end gap-3">
                <div className="w-full max-w-xs">
                  <Field label="Rulebook name">
                    <input className={input} value={name} onChange={e => { setName(e.target.value); setDraft(null); setSaved(null); }} placeholder="refunds" aria-invalid={name !== '' && !nameOk} aria-describedby="name-hint" />
                  </Field>
                </div>
                <button type="button" className={primary} onClick={makeDraft} disabled={drafting || left.length > 0 || !nameOk || stale}>
                  {drafting && <Loader2 className="h-4 w-4 animate-spin" aria-hidden="true" />} Draft rulebook
                </button>
              </div>
              <p id="name-hint" className="mt-1 text-xs text-stone-500">Lowercase letters, numbers, - or _.</p>
              {left.length > 0 && <p className="mt-2 text-xs text-stone-500">Decide every unsure path first.</p>}
              {stale && <p className="mt-2 text-xs text-stone-500">Map the paths again with the new filters first.</p>}
              {draftError && <p role="alert" className="mt-3 rounded-lg border border-red-100 bg-red-50 px-3 py-2 text-sm text-red-700">{draftError}</p>}

              {draft && (
                <div className="mt-6 space-y-5">
                  <p className="text-sm leading-6 text-stone-600">
                    Built from {draft.basedOn.rightThreads} {draft.basedOn.rightThreads === 1 ? 'thread' : 'threads'} on {draft.basedOn.rightPaths} right {draft.basedOn.rightPaths === 1 ? 'path' : 'paths'}.
                    Every rule in it held on all of them.
                  </p>
                  {draft.exists && (
                    <p role="status" className="rounded-lg border border-amber-200 bg-amber-50 px-3 py-2 text-sm text-amber-900">
                      A rulebook named {draft.name} already exists. Saving adds this as its next version, as a draft.
                    </p>
                  )}
                  {draft.backtest && (
                    <div className="rounded-xl border border-stone-200 bg-stone-50 p-4">
                      <h3 className="text-sm font-semibold text-stone-900">On these threads</h3>
                      <p className="mt-1 text-sm text-stone-600">
                        It would pass {draft.backtest.wouldPass} of {draft.backtest.threadsEvaluated} and flag {draft.backtest.wouldFail}.
                        {draft.backtest.baselineVersion && ` Compared with live version ${draft.backtest.baselineVersion}: ${draft.backtest.newViolations} new violations.`}
                      </p>
                      {draft.backtest.examples.length > 0 && (
                        <ul className="mt-3 space-y-1.5 text-xs text-stone-600">
                          {draft.backtest.examples.slice(0, 6).map(ex => {
                            const first = [...(ex.added ?? []), ...(ex.unchanged ?? [])][0];
                            return (
                              <li key={ex.threadId} className="flex flex-wrap gap-x-2">
                                <Link to={`/u/threads/${encodeURIComponent(ex.threadId)}`} className="font-mono text-stone-800 underline underline-offset-2">{shortId(ex.threadId)}</Link>
                                {first && <span>{first.message}</span>}
                              </li>
                            );
                          })}
                        </ul>
                      )}
                    </div>
                  )}
                  {draft.suggestions.length > 0 && (
                    <ul className="space-y-2">
                      {draft.suggestions.map(s => (
                        <li key={s.text} className="flex items-start gap-2 rounded-lg border border-dashed border-stone-300 px-3 py-2 text-xs leading-5 text-stone-500">
                          {s.soon && <span className="mt-0.5 shrink-0 rounded bg-stone-200 px-1.5 py-0.5 text-[10px] font-semibold tracking-wide text-stone-600">SOON</span>}
                          {s.text}
                        </li>
                      ))}
                    </ul>
                  )}
                  {draft.exists && (
                    <section aria-labelledby="changes-heading">
                      <h3 id="changes-heading" className="mb-2 text-sm font-semibold text-stone-900">
                        {existing ? `Changes from version ${existing.version}` : 'Changes from the current version'}
                      </h3>
                      {existing
                        ? <CodeDiff oldText={existing.source} newText={draft.source} oldLabel={`Version ${existing.version}`} newLabel="This draft" />
                        : <div role="status" className="h-24 animate-pulse rounded-xl bg-stone-100"><span className="sr-only">Loading the current version</span></div>}
                    </section>
                  )}
                  <div className="overflow-hidden rounded-xl border border-stone-200">
                    <div className="flex items-center justify-between gap-2 border-b border-stone-200 bg-white px-4 py-2.5">
                      <span className="font-mono text-xs text-stone-600">{draft.name}.rulebook.ts</span>
                      <button type="button" className={secondary} onClick={copy}>
                        {copied ? <Check className="h-4 w-4" aria-hidden="true" /> : <Copy className="h-4 w-4" aria-hidden="true" />} {copied ? 'Copied' : 'Copy code'}
                      </button>
                    </div>
                    <pre tabIndex={0} className={`max-h-[28rem] overflow-y-auto whitespace-pre-wrap break-words bg-stone-950 p-4 font-mono text-xs leading-5 text-stone-100 ${focus}`}>{draft.source}</pre>
                  </div>
                  {saved ? (
                    <div role="status" className="rounded-xl border border-emerald-200 bg-emerald-50 p-4 text-sm text-emerald-900">
                      <p className="font-medium">Saved as a draft: {draft.name} version {saved.version}.</p>
                      <p className="mt-1">Pull it into your repo with <code className="rounded bg-white px-1 font-mono text-xs">threadify rule pull {draft.name}</code>, then test and publish it from there.</p>
                      <Link to={`/u/rulebooks/${saved.id}/versions/${saved.version}`} className="mt-3 inline-flex items-center gap-1 font-medium underline underline-offset-2">Open the rulebook <ArrowRight className="h-4 w-4" aria-hidden="true" /></Link>
                    </div>
                  ) : (
                    <div className="flex flex-wrap items-center gap-3">
                      <button type="button" className={primary} onClick={save} disabled={saving}>
                        {saving && <Loader2 className="h-4 w-4 animate-spin" aria-hidden="true" />} Save as draft
                      </button>
                      <span className="text-xs text-stone-500">Nothing goes live until someone publishes it.</span>
                    </div>
                  )}
                  {saveError && <p role="alert" className="rounded-lg border border-red-100 bg-red-50 px-3 py-2 text-sm text-red-700">{saveError}</p>}
                </div>
              )}
            </StepSection>
          )}
        </div>
      </div>
    </AppLayout>
  );
}
