import { useEffect, useState } from 'react';
import { Link, useNavigate } from 'react-router';
import { ArrowUpRight, CheckCircle2, Circle, Code2, FileText, GitBranch, Mail, UserRound } from 'lucide-react';
import { api, type User } from '~/lib/api';
import WorkspacePage from '~/components/WorkspacePage';
import { useSession } from '~/components/SessionProvider';
import DashboardSetupGuides from '~/components/dashboard/DashboardSetupGuides';
import ProcessDesignLink from '~/components/processes/ProcessDesignLink';

const steps = [
  { title: 'Create a rulebook', description: 'Define the steps and rules for a workflow.', href: '/u/rulebooks', icon: FileText, permission: 'rulebook.create' },
  { title: 'Explore threads', description: 'See how workflow runs progress over time.', href: '/u/threads', icon: GitBranch, permission: 'query.execution.read' },
  { title: 'Connect your code', description: 'Create credentials and instrument your services.', href: '/u/settings?tab=api-keys', icon: Code2, permission: 'apikey.create' },
];

export default function Dashboard() {
  const navigate = useNavigate();
  const { user: sessionUser, loading: sessionLoading, can } = useSession();
  const [user, setUser] = useState<User | null>(null);

  useEffect(() => {
    if (!api.isAuthenticated()) {
      navigate('/login');
      return;
    }
    if (sessionLoading) return;
    const storedUser = sessionUser ?? api.getStoredUser();
    if (!storedUser) {
      navigate('/login');
      return;
    }
    if (!storedUser.first_instrumentation_done && can('apikey.create')) {
      navigate('/u/getting-started');
      return;
    }
    setUser(storedUser);
  }, [navigate, sessionLoading, sessionUser, can]);

  const visibleSteps = steps.filter(step => can(step.permission));

  if (!user) return <div className="flex min-h-screen items-center justify-center bg-cream text-sm text-stone-500">Loading workspace…</div>;

  const statuses = [
    { label: 'Email', value: user.email_verified ? 'Verified' : 'Not verified', complete: Boolean(user.email_verified), icon: Mail },
    { label: 'Onboarding', value: user.onboarding_completed ? 'Complete' : 'Pending', complete: Boolean(user.onboarding_completed), icon: UserRound },
    { label: 'Instrumentation', value: user.first_instrumentation_done ? 'Connected' : 'Not started', complete: Boolean(user.first_instrumentation_done), icon: Code2 },
  ];

  return (
    <WorkspacePage eyebrow="Workspace overview" title="Dashboard"
      description={'Welcome back' + (user.full_name ? ', ' + user.full_name : '') + '. Pick up where you left off.'}
      actions={<ProcessDesignLink />}>
      <section aria-labelledby="workspace-status-heading" className="mb-8 overflow-hidden rounded-2xl border-[3px] border-ink bg-white shadow-md">
        <div className="flex flex-wrap items-center justify-between gap-3 border-b border-stone-200 px-5 py-4 sm:px-6">
          <div>
            <h2 id="workspace-status-heading" className="text-sm font-semibold text-stone-900">Workspace status</h2>
            <p className="mt-1 text-xs text-stone-500">{user.email}{user.job_role ? ' · ' + user.job_role : ''}</p>
          </div>
          <span className="rounded-full border-2 border-ink bg-mint px-2.5 py-0.5 text-[11px] font-extrabold text-ink">Your setup</span>
        </div>
        <div className="grid gap-px bg-stone-100 sm:grid-cols-3">
          {statuses.map(item => <div key={item.label} className="flex items-center gap-4 bg-white px-5 py-3.5 sm:block sm:px-6 sm:py-5">
            <div className="flex h-10 w-10 shrink-0 items-center justify-center rounded-full border-[2.5px] border-ink bg-sun text-ink sm:mb-5"><item.icon className="h-4 w-4" strokeWidth={2.5} /></div>
            <div className="min-w-0">
              <p className="text-xs text-stone-500">{item.label}</p>
              <p className="mt-1 flex items-center gap-2 text-sm font-semibold text-stone-900">
                {item.complete ? <CheckCircle2 className="h-4 w-4 text-emerald-700" /> : <Circle className="h-4 w-4 text-amber-600" />}
                {item.value}
              </p>
            </div>
          </div>)}
        </div>
      </section>

      <section aria-labelledby="next-steps-heading" className="overflow-hidden rounded-2xl border-[3px] border-ink bg-white shadow-md">
        <div className="border-b border-stone-200 px-5 py-4 sm:px-6">
          <h2 id="next-steps-heading" className="text-sm font-semibold text-stone-900">Work in Threadify</h2>
          <p className="mt-1 text-xs text-stone-500">Go straight to the parts of the workspace you use most.</p>
        </div>
        <div className="grid gap-px bg-stone-100 md:grid-cols-3">
          {visibleSteps.map(step => <Link key={step.href} to={step.href}
            className="group flex flex-col bg-white p-5 md:min-h-44 transition-colors hover:bg-stone-50 focus-visible:outline focus-visible:outline-2 focus-visible:outline-inset focus-visible:outline-cloud-dark sm:p-6">
            <span className="mb-4 flex h-11 w-11 items-center md:mb-6 justify-center rounded-xl border-[2.5px] border-ink bg-cloud-light text-ink shadow-sm transition-transform group-hover:-rotate-6 motion-reduce:transition-none"><step.icon className="h-5 w-5" strokeWidth={2.2} /></span>
            <span className="flex items-center gap-2 text-sm font-semibold text-stone-900">{step.title}<ArrowUpRight className="h-4 w-4 text-stone-400 transition-transform group-hover:-translate-y-0.5 group-hover:translate-x-0.5" /></span>
            <span className="mt-2 text-xs leading-5 text-stone-500">{step.description}</span>
          </Link>)}
        </div>
      </section>

      {/* Setup guides are terminal work, so phones skip them. */}
      <div className="hidden sm:block"><DashboardSetupGuides /></div>
    </WorkspacePage>
  );
}
