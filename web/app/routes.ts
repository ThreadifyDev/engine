import { lazy, type ComponentType, type LazyExoticComponent } from 'react';

export type Page = {
  path: string;
  title: string | ((params: Readonly<Record<string, string | undefined>>) => string);
  component: LazyExoticComponent<ComponentType>;
};

// Explicit browser routes keep deep links stable without a server-side router.
export const pages: Page[] = [
  { path: '/login', title: 'Sign in', component: lazy(() => import('./routes/login')) },
  { path: '/cli-login', title: 'CLI sign in', component: lazy(() => import('./routes/cli-login')) },
  { path: '/u/dashboard', title: 'Dashboard', component: lazy(() => import('./routes/u.dashboard')) },
  { path: '/u/threads', title: 'Threads', component: lazy(() => import('./routes/u.threads')) },
  { path: '/u/threads/:id', title: 'Thread Details', component: lazy(() => import('./routes/u.threads_.$id')) },
  { path: '/u/rulebooks', title: 'Rulebooks', component: lazy(() => import('./routes/u.contracts')) },
  { path: '/u/rulebooks/generate', title: 'Generate a rulebook', component: lazy(() => import('./routes/u.rulebooks_.generate')) },
  { path: '/u/rulebooks/:id', title: 'Rulebook', component: lazy(() => import('./routes/u.contracts_.$id')) },
  { path: '/u/rulebooks/:id/versions/:version', title: 'Rulebook Version', component: lazy(() => import('./routes/u.contracts_.$id_.versions.$version')) },
  { path: '/u/rulebooks/by-name/:name', title: params => params.name ?? 'Rulebook', component: lazy(() => import('./routes/u.rulebooks_.by-name.$name')) },
  { path: '/u/rulebooks/:id/compare', title: 'Compare versions', component: lazy(() => import('./routes/u.contracts_.$id_.compare')) },
  // Links from before rulebooks were renamed keep working.
  { path: '/u/contracts/:id', title: 'Rulebook', component: lazy(() => import('./routes/u.contracts_.$id')) },
  { path: '/u/contracts/:id/versions/:version', title: 'Rulebook Version', component: lazy(() => import('./routes/u.contracts_.$id_.versions.$version')) },
  { path: '/u/connectors', title: 'Connectors', component: lazy(() => import('./routes/u.connectors')) },
  { path: '/u/connectors/webhooks', title: 'Inbound webhooks', component: lazy(() => import('./routes/u.connectors_.webhooks')) },
  { path: '/u/connectors/providers/:provider', title: params => `${params.provider ? params.provider.charAt(0).toUpperCase() + params.provider.slice(1) : 'Provider'} · Connectors`, component: lazy(() => import('./routes/u.connectors_.providers.$provider')) },
  { path: '/u/profiles', title: 'Entity Profiles', component: lazy(() => import('./routes/u.profiles')) },
  { path: '/u/profiles/:type', title: params => `${params.type} · Entity Profiles`, component: lazy(() => import('./routes/u.profiles_.$type')) },
  { path: '/u/profiles/:type/:refKey', title: params => `Profile ${params.refKey}`, component: lazy(() => import('./routes/u.profiles_.$type_.$refKey')) },
  { path: '/u/settings', title: 'Settings', component: lazy(() => import('./routes/u.settings')) },
  { path: '/u/account', title: 'Your profile', component: lazy(() => import('./routes/u.account')) },
  { path: '/u/onboarding', title: 'Onboarding', component: lazy(() => import('./routes/u.onboarding')) },
  { path: '/u/getting-started', title: 'Getting Started', component: lazy(() => import('./routes/u.getting-started')) },
];

export const redirects: Record<string, string> = {
  '/': '/u/dashboard',
  '/u': '/u/dashboard',
  '/u/assistant': '/u/dashboard',
  // Contracts are now Rulebooks; Team and API keys moved under Settings.
  '/u/contracts': '/u/rulebooks',
  '/u/team': '/u/settings?tab=team',
  '/u/developer': '/u/settings?tab=api-keys',
  '/u/service-accounts': '/u/settings?tab=service-accounts',
  '/signup': '/login',
  '/auth/forgot-password': '/login',
  '/auth/reset-password': '/login',
  '/auth/verify-otp': '/login',
};
