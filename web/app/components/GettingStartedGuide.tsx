import { useId, useState, type ReactNode } from 'react';
import { ChevronDown, ExternalLink, Sparkles, Terminal, type LucideIcon } from 'lucide-react';
import CopyableCommand from '~/components/CopyableCommand';

export const CLI_INSTALL_URL = 'https://docs.threadify.dev/cli#install';
export const DOCS_URL = 'https://docs.threadify.dev';
export const SKILL_INSTALL_COMMAND = 'threadify skills install --agent all';

export function GettingStartedGrid({
  title,
  description,
  children,
  className = 'p-5 sm:p-6',
}: {
  title?: string;
  description?: string;
  children: ReactNode;
  className?: string;
}) {
  return (
    <div className={className}>
      {title && <h3 className="text-xl font-semibold text-ink">{title}</h3>}
      {description && <p className="mt-1.5 text-sm leading-6 text-stone-600">{description}</p>}
      <div className={`${title || description ? 'mt-5 ' : ''}grid items-start gap-4 lg:grid-cols-3`}>
        {children}
      </div>
    </div>
  );
}

export function GettingStartedCard({
  icon: Icon,
  title,
  description,
  highlighted = false,
  action,
  expandLabel,
  collapseLabel,
  expandedContent,
}: {
  icon: LucideIcon;
  title: string;
  description: ReactNode;
  highlighted?: boolean;
  action?: ReactNode;
  expandLabel?: string;
  collapseLabel?: string;
  expandedContent?: ReactNode;
}) {
  const [open, setOpen] = useState(false);
  const panelId = useId();
  const expandable = Boolean(expandedContent && expandLabel && collapseLabel);

  return (
    <section
      className={`flex min-w-0 flex-col items-start rounded-xl border-2 border-ink p-5 ${
        highlighted ? 'bg-cream' : 'bg-white'
      }`}
    >
      <h3 className="flex items-center gap-2 text-base font-semibold text-ink">
        <Icon className="h-5 w-5" />
        {title}
      </h3>
      <p className="mt-2 mb-4 text-sm leading-6 text-stone-600 lg:min-h-12">{description}</p>
      {expandable ? (
        <>
          <button
            type="button"
            onClick={() => setOpen(value => !value)}
            aria-expanded={open}
            aria-controls={panelId}
            className="mt-auto inline-flex items-center gap-2 rounded-lg border-2 border-ink bg-white px-4 py-2.5 text-sm font-extrabold text-ink shadow-sm press focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-cloud-dark"
          >
            <ChevronDown className={`h-4 w-4 transition-transform ${open ? 'rotate-180' : ''}`} />
            {open ? collapseLabel : expandLabel}
          </button>
          <div id={panelId} hidden={!open} className="mt-4 w-full">
            {open && expandedContent}
          </div>
        </>
      ) : (
        action
      )}
    </section>
  );
}

export function GuideStepsPanel({
  ariaLabel,
  title,
  icon: Icon = Terminal,
  headerRight,
  intro,
  steps,
  footerLink,
  embedded = false,
}: {
  ariaLabel: string;
  title: string;
  icon?: LucideIcon;
  headerRight?: ReactNode;
  intro?: ReactNode;
  steps: Array<{ title: string; content: ReactNode }>;
  footerLink?: { href: string; label: string };
  embedded?: boolean;
}) {
  return (
    <section
      aria-label={ariaLabel}
      className={
        embedded
          ? 'min-w-0 border-t border-stone-200 pt-4'
          : 'rounded-xl border-2 border-ink bg-cream p-5 sm:p-6'
      }
    >
      {(!embedded || headerRight) && (
        <div className="flex flex-wrap items-center justify-between gap-3">
          {!embedded && (
            <h3 className="flex items-center gap-2 text-base font-semibold text-ink">
              <Icon className="h-5 w-5" />
              {title}
            </h3>
          )}
          {headerRight}
        </div>
      )}
      {intro && <p className="mt-2 text-sm leading-6 text-stone-600">{intro}</p>}
      <ol className="mt-5 space-y-5 text-sm text-stone-700">
        {steps.map((step, index) => (
          <li key={step.title}>
            <p className="font-bold">
              {index + 1}. {step.title}
            </p>
            {step.content}
          </li>
        ))}
      </ol>
      {footerLink && (
        <a
          href={footerLink.href}
          target="_blank"
          rel="noreferrer"
          className="mt-5 inline-flex items-center gap-1 text-xs font-bold text-stone-700 underline underline-offset-2"
        >
          {footerLink.label} <ExternalLink className="h-3 w-3" />
        </a>
      )}
    </section>
  );
}

export function CliInstallLink() {
  return (
    <a
      href={CLI_INSTALL_URL}
      target="_blank"
      rel="noreferrer"
      className="inline-flex items-center gap-1 text-xs font-bold text-stone-600 underline underline-offset-2"
    >
      Install or update the CLI <ExternalLink className="h-3 w-3" />
    </a>
  );
}

export function GuideDisclosure({
  openLabel,
  closeLabel,
  icon: Icon = Terminal,
  children,
  className = 'mt-5',
}: {
  openLabel: string;
  closeLabel: string;
  icon?: LucideIcon;
  children: ReactNode;
  className?: string;
}) {
  const [open, setOpen] = useState(false);
  const panelId = useId();
  return (
    <div className={className}>
      <button
        type="button"
        onClick={() => setOpen(value => !value)}
        aria-expanded={open}
        aria-controls={panelId}
        className="inline-flex items-center gap-2 rounded-lg text-sm font-bold text-stone-700 underline underline-offset-4 focus-visible:outline focus-visible:outline-2 focus-visible:outline-cloud-dark"
      >
        <Icon className="h-4 w-4" />
        {open ? closeLabel : openLabel}
      </button>
      {open && (
        <div id={panelId} className="mt-4">
          {children}
        </div>
      )}
    </div>
  );
}

export function AgentSkillGuide({
  embedded = false,
  note,
}: {
  embedded?: boolean;
  note?: ReactNode;
}) {
  return (
    <section
      aria-label="Install the Threadify AI coding skill"
      className={
        embedded
          ? 'min-w-0 border-t border-stone-200 pt-4'
          : 'rounded-xl border-2 border-ink bg-cream p-5'
      }
    >
      <div className="flex flex-wrap items-center justify-between gap-3">
        {!embedded && (
          <h3 className="flex items-center gap-2 text-sm font-semibold text-ink">
            <Sparkles className="h-4 w-4 text-emerald-700" />
            Building with an AI coding agent?
          </h3>
        )}
        <CliInstallLink />
      </div>
      <p className="mt-2 text-xs leading-5 text-stone-600">
        Load the Threadify skill into Claude Code, Codex, Cursor, or Copilot:
      </p>
      <CopyableCommand command={SKILL_INSTALL_COMMAND} compact={embedded} />
      {note && <p className="mt-2 text-xs leading-5 text-stone-500">{note}</p>}
    </section>
  );
}
