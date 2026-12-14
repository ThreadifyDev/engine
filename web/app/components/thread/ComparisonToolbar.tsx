import { useId, useState, type ReactNode } from 'react';
import {
  AlertTriangle, Ban, ChevronDown, Clock, EyeOff, GitBranch, HelpCircle,
  SlidersHorizontal, Sparkles, Timer, Workflow, XCircle, type LucideIcon,
} from 'lucide-react';
import type { ThreadComparisonFlow } from '~/lib/graphql';
import type { ComparisonLayoutOptions, ComparisonSummaryStats } from './comparison-layout';

interface ComparisonToolbarProps {
  flow: ThreadComparisonFlow;
  summary: ComparisonSummaryStats;
  options: ComparisonLayoutOptions;
  onChange: (options: ComparisonLayoutOptions) => void;
  onOpenOmitted?: () => void;
  onOpenDenials?: () => void;
}

function Stat({ icon: Icon, color, children, onClick }: {
  icon: LucideIcon;
  color: string;
  children: ReactNode;
  onClick?: () => void;
}) {
  const content = <><Icon aria-hidden="true" className={`h-3.5 w-3.5 shrink-0 ${color}`} />{children}</>;
  const style = 'inline-flex items-center gap-1';
  return onClick ? (
    <button type="button" onClick={onClick} className={`${style} min-h-7 underline decoration-stone-400 underline-offset-4 hover:text-ink`}>
      {content}
    </button>
  ) : <span className={style}>{content}</span>;
}

export function ComparisonToolbar({
  flow, summary, options, onChange, onOpenOmitted, onOpenDenials,
}: ComparisonToolbarProps) {
  const [panel, setPanel] = useState<'display' | 'legend' | null>(null);
  const id = useId();
  const hasJobs = summary.jobsExpected > 0 || summary.jobsTriggered > 0;
  const maxDuration = flow.rulebooks[0]?.maxDuration;
  const layers = [
    { key: 'showRuleChecks', label: 'Rule checks', available: flow.hasRulebook },
    { key: 'showUnreached', label: 'Unreached steps', available: flow.hasRulebook },
    { key: 'showJobs', label: 'Jobs', available: hasJobs },
    { key: 'showActualPath', label: 'Actual path', available: true },
  ] as const;

  // React Flow's global space-to-pan shortcut must skip these buttons.
  return (
    <div className="comparison-toolbar nokey border-b border-stone-300 bg-cream/70 px-3 py-2 text-xs sm:px-4">
      <div className="flex flex-wrap items-center gap-x-1 gap-y-1 sm:gap-x-5">
        <div className="font-semibold text-stone-600">
          {flow.hasRulebook ? (
            <><strong className="text-base font-extrabold tabular-nums text-ink">{summary.matchedSteps}/{summary.expectedSteps}</strong> expected steps ran</>
          ) : 'No rulebook attached'}
        </div>

        <div className="comparison-stats flex min-w-0 flex-wrap items-center gap-y-1 font-semibold tabular-nums text-stone-700 empty:hidden">
          {summary.missingSteps > 0 && (
            <Stat icon={AlertTriangle} color="text-red-700">
              {summary.missingSteps} missing {summary.missingSteps === 1 ? 'prerequisite' : 'prerequisites'}
            </Stat>
          )}
          {summary.rulesViolated > 0 && (
            <Stat icon={AlertTriangle} color="text-orange-700">
              {summary.rulesViolated} {summary.rulesViolated === 1 ? 'violation' : 'violations'}
            </Stat>
          )}
          {summary.failedSteps > 0 && <Stat icon={XCircle} color="text-red-700">{summary.failedSteps} failed</Stat>}
          {summary.unexpectedSteps > 0 && <Stat icon={GitBranch} color="text-violet-700">{summary.unexpectedSteps} unexpected</Stat>}
          {summary.denialsCount > 0 && <Stat icon={Ban} color="text-red-700" onClick={onOpenDenials}>{summary.denialsCount} denied</Stat>}
          {summary.pendingNextCount > 0 && <Stat icon={Sparkles} color="text-amber-700">{summary.pendingNextCount} pending next</Stat>}
          {summary.pendingTimersCount > 0 && (
            <Stat icon={Timer} color="text-blue-700">
              {summary.pendingTimersCount} active {summary.pendingTimersCount === 1 ? 'timer' : 'timers'}
            </Stat>
          )}
          {hasJobs && (
            <Stat icon={Workflow} color="text-violet-700">
              {summary.jobsTriggered}/{Math.max(summary.jobsExpected, summary.jobsTriggered)} jobs
              {summary.jobsFailed > 0 ? ` (${summary.jobsFailed} failed)` : ''}
            </Stat>
          )}
          {summary.omittedCount > 0 && <Stat icon={EyeOff} color="text-stone-500" onClick={onOpenOmitted}>{summary.omittedCount} omitted</Stat>}
          {flow.rulebooks.length > 1 && <span>+{flow.rulebooks.length - 1} imported</span>}
          {maxDuration && <Stat icon={Clock} color="text-stone-500">max {maxDuration}</Stat>}
        </div>

        <div className="ml-auto flex items-center gap-1">
          <button type="button" aria-label="Toggle comparison legend" title="Legend"
            aria-expanded={panel === 'legend'} aria-controls={`${id}-legend`}
            onClick={() => setPanel(panel === 'legend' ? null : 'legend')}
            className="rounded-lg p-2 text-stone-600 hover:bg-stone-100 aria-expanded:bg-stone-200">
            <HelpCircle className="h-4 w-4" />
          </button>
          <button type="button" aria-expanded={panel === 'display'} aria-controls={`${id}-display`}
            onClick={() => setPanel(panel === 'display' ? null : 'display')}
            className="group flex h-8 items-center gap-1.5 rounded-lg border border-ink/20 bg-white px-2 font-bold hover:border-ink/50 aria-expanded:bg-stone-100">
            <SlidersHorizontal className="comparison-display-icon h-3.5 w-3.5" /> Display
            <ChevronDown className="h-3.5 w-3.5 group-aria-expanded:rotate-180" />
          </button>
        </div>
      </div>

      <div id={`${id}-display`} hidden={panel !== 'display'}>
        <div className="mt-2 flex flex-wrap items-center gap-x-4 gap-y-1 border-t pt-2 font-semibold">
          {layers.map(({ key, label, available }) => available && (
            <label key={key} className="flex min-h-8 cursor-pointer items-center gap-1.5">
              <input type="checkbox" checked={options[key]} className="h-4 w-4"
                onChange={e => onChange({ ...options, [key]: e.target.checked })} />
              {label}
            </label>
          ))}
          <label className="flex items-center gap-2">
            Layout
            <select value={options.direction} className="h-8 rounded-md border border-ink/20 bg-white px-2"
              onChange={e => onChange({ ...options, direction: e.target.value === 'TB' ? 'TB' : 'LR' })}>
              <option value="LR">Horizontal</option>
              <option value="TB">Vertical</option>
            </select>
          </label>
        </div>
      </div>

      <div id={`${id}-legend`} hidden={panel !== 'legend'}>
        <div className="flex flex-wrap items-center gap-x-4 gap-y-1.5 mt-2 border-t pt-2 font-semibold text-stone-700">
          {[
            ['#EEFAF2', 'border-ink', 'Matched / Passed'],
            ['#FFF1F2', 'border-dashed border-red-600', 'Missing prerequisite'],
            ['#FFF2EB', 'border-ink', 'Violated / Failed'],
            ['#FFF0F0', 'border-dashed border-ink', 'Denied'],
            ['#F6F2FF', 'border-dashed border-ink', 'Unexpected'],
            ['#FFF9E5', 'border-dashed border-ink', 'Pending next'],
            ['#EEF6FF', 'border-ink', 'Timer / Running'],
            ['#FFFBF3', 'border-dashed border-stone-400', 'Unreached'],
          ].map(([bg, border, label]) => (
            <span key={label} className="inline-flex items-center gap-1.5">
              <span style={{ background: bg }} className={`h-3 w-3 rounded border-2 ${border}`} /> {label}
            </span>
          ))}
          <span className="inline-flex items-center gap-1.5"><span className="inline-block h-0.5 w-5 bg-ink" /> Actual path</span>
          <span className="inline-flex items-center gap-1.5"><span className="inline-block w-5 border-t-2 border-dashed border-red-600" /> Expected / missing</span>
        </div>
      </div>
    </div>
  );
}
