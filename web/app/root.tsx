import { Component, Suspense, useEffect, type ErrorInfo, type ReactNode } from 'react';
import { Link, Navigate, Route, Routes, useParams } from 'react-router';
import { QueryProvider } from '~/lib/query-client';
import { pages, redirects, type Page } from './routes';
import AgentProvider from '~/components/agent/AgentProvider';
import { SessionProvider } from '~/components/SessionProvider';
import { RefCard, Referee } from '~/components/Mascots';

const CHUNK_RELOAD_WINDOW_MS = 30_000;

function isStaleChunkError(error: unknown): boolean {
  const message = error instanceof Error ? error.message : String(error ?? '');
  const name = error instanceof Error ? error.name : '';
  return (
    name === 'ChunkLoadError' ||
    /Failed to fetch dynamically imported module/i.test(message) ||
    /Importing a module script failed/i.test(message) ||
    /error loading dynamically imported module/i.test(message) ||
    /Loading chunk [\w-]+ failed/i.test(message)
  );
}

/** Reload once after a fresh deploy replaces hashed Vite chunks; guard against reload loops. */
function tryReloadForStaleChunk(): boolean {
  if (typeof window === 'undefined') return false;
  const key = `threadify:chunk-reload:${window.location.pathname}`;
  try {
    const last = Number(window.sessionStorage.getItem(key) ?? '0');
    if (last > 0 && Date.now() - last < CHUNK_RELOAD_WINDOW_MS) {
      return false;
    }
    window.sessionStorage.setItem(key, String(Date.now()));
  } catch {
    // sessionStorage unavailable (e.g. private mode); avoid blind reload loop.
    return false;
  }
  window.location.reload();
  return true;
}

function PageView({ page }: { page: Page }) {
  const params = useParams();
  const title = typeof page.title === 'function' ? page.title(params) : page.title;
  useEffect(() => { document.title = `${title} - Threadify`; }, [title]);
  const Content = page.component;
  return <Content />;
}

function PricingRedirect() {
  useEffect(() => { window.location.replace('https://threadify.dev/pricing'); }, []);
  return <a href="https://threadify.dev/pricing">View Threadify pricing</a>;
}

const actionClass = 'inline-flex items-center rounded-xl border-[2.5px] border-ink bg-pitch px-5 py-2.5 text-sm font-extrabold text-ink shadow-sm press';

/** Full-page notice with the referee holding up a card. */
function OffPitch({ message, action, card, role }: { message: string; action: ReactNode; card: 'yellow' | 'red'; role?: 'alert' }) {
  return (
    <main role={role} className="flex min-h-screen flex-col items-center justify-center gap-5 bg-cream p-8 text-center">
      <div className="flex items-end gap-1">
        <Referee className="h-32 w-auto" />
        <RefCard color={card} className="mb-16 h-12 w-auto origin-bottom animate-wiggle motion-reduce:animate-none" />
      </div>
      <h1 className="text-3xl text-ink">{message}</h1>
      {action}
    </main>
  );
}

class AppErrorBoundary extends Component<{ children: ReactNode }, { failed: boolean }> {
  state = { failed: false };
  static getDerivedStateFromError() { return { failed: true }; }
  componentDidCatch(error: Error, info: ErrorInfo) {
    console.error('Threadify dashboard render error:', error, info);
    if (isStaleChunkError(error)) {
      tryReloadForStaleChunk();
    }
  }
  render() {
    if (this.state.failed) return <OffPitch role="alert" card="red" message="Unable to load this page." action={<a href={window.location.href} className={actionClass}>Reload</a>} />;
    return this.props.children;
  }
}

export default function App() {
  useEffect(() => {
    const onPreloadError = (event: Event) => {
      event.preventDefault();
      tryReloadForStaleChunk();
    };
    window.addEventListener('vite:preloadError', onPreloadError);
    return () => window.removeEventListener('vite:preloadError', onPreloadError);
  }, []);

  return (
    <AppErrorBoundary>
      <QueryProvider>
        <SessionProvider>
          <AgentProvider>
            <Suspense fallback={<div role="status" className="flex min-h-screen items-center justify-center bg-cream p-8 text-sm font-extrabold text-stone-600">Loading Threadify…</div>}>
              <Routes>
                {pages.map(page => <Route key={page.path} path={page.path} element={<PageView page={page} />} />)}
                {Object.entries(redirects).map(([path, to]) => <Route key={path} path={path} element={<Navigate to={to} replace />} />)}
                <Route path="/pricing" element={<PricingRedirect />} />
                <Route path="*" element={<OffPitch card="yellow" message="Page not found." action={<Link to="/u/dashboard" className={actionClass}>Open dashboard</Link>} />} />
              </Routes>
            </Suspense>
          </AgentProvider>
        </SessionProvider>
      </QueryProvider>
    </AppErrorBoundary>
  );
}
