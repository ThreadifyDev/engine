import { useEffect, useRef, useState, type FormEvent } from 'react';
import { api } from '~/lib/api';
import { purgeLegacyToken } from '~/lib/browser-session';
import { MANAGED_SIGN_IN_ERROR, managedLoginURL, waitForManagedLogin } from '~/lib/managed-login';

/** Both login methods exchange authority for an Engine-owned HttpOnly session. */
function afterLogin() {
  const current = new URL(window.location.href);
  return current.searchParams.get('next') === 'cli-login' ? '/cli-login' + current.hash : '/u/dashboard';
}

export default function Login() {
  const [key, setKey] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [managedRetry, setManagedRetry] = useState(false);
  const controller = useRef<AbortController | null>(null);
  const popup = useRef<Window | null>(null);

  useEffect(() => {
    purgeLegacyToken();
    let mounted = true;
    api.session().then(s => { if (mounted && s.authenticated) window.location.replace(afterLogin()); }).catch(() => {});
    return () => { mounted = false; controller.current?.abort(); popup.current?.close(); };
  }, []);

  async function exchange(event: FormEvent) {
    event.preventDefault(); setBusy(true); setError('');
    try { await api.exchangeAPIKey(key.trim()); setKey(''); window.location.replace(afterLogin()); }
    catch { setError('The API key was not accepted for this Engine.'); }
    finally { setBusy(false); }
  }

  function failManagedLogin() {
    setError(MANAGED_SIGN_IN_ERROR);
    setManagedRetry(true);
  }

  async function managed() {
    const tab = window.open('about:blank', '_blank');
    if (!tab) { failManagedLogin(); return; }
    try { tab.opener = null; }
    catch { tab.close(); failManagedLogin(); return; }
    popup.current = tab;
    const abort = new AbortController(); controller.current?.abort(); controller.current = abort;
    setBusy(true); setError('');
    try {
      const transaction = await api.startManagedLogin();
      if (abort.signal.aborted) return;
      tab.location.replace(managedLoginURL(transaction.verification_url, managedRetry));
      await waitForManagedLogin(transaction, abort.signal, api.pollManagedLogin.bind(api));
      const session = await api.session();
      if (!session.authenticated) throw new Error('managed_login_internal_error');
      if (!abort.signal.aborted) window.location.replace(afterLogin());
    } catch { if (!abort.signal.aborted) failManagedLogin(); }
    finally { tab.close(); popup.current = null; setBusy(false); }
  }

  return <main className="flex min-h-screen items-center justify-center bg-cream px-4 py-12">
    <div className="w-full max-w-md">
      <header className="mb-8 flex flex-col items-center text-center">
        <div className="mb-5 flex h-16 w-16 items-center justify-center rounded-2xl border-[3px] border-ink bg-white shadow-md">
          <img src="/favicon-black.svg" alt="Threadify" className="h-9 w-9" />
        </div>
        <h1 className="text-4xl leading-[1.05] text-ink sm:text-5xl">Welcome to Threadify</h1>
        <p className="mt-3 text-base font-semibold leading-7 text-stone-700">Sign in to referee your business processes.</p>
      </header>
      <section className="overflow-hidden rounded-2xl border-[3px] border-ink bg-white shadow-md">
        <div className="border-b-[3px] border-ink bg-pitch bg-[repeating-linear-gradient(90deg,rgba(255,255,255,.14)_0_10%,rgba(255,255,255,0)_10%_20%)] px-6 py-5 sm:px-8"><h2 className="text-2xl text-ink">Sign in to your Engine</h2><p className="mt-1 text-sm font-bold text-ink/80">Use your Fused account with email or SSO.</p></div>
        <div className="space-y-5 px-6 py-6 sm:px-8">
          {error && <p role="alert" className="rounded-xl border-2 border-ink bg-[#FFE3E3] px-4 py-3 text-sm font-bold text-red-800 shadow-sm">{error}</p>}
          <button type="button" disabled={busy} onClick={() => managed()} className="w-full rounded-xl bg-pitch px-4 py-3 text-base font-extrabold text-ink disabled:opacity-50 border-[3px] border-ink shadow-md press">
            {busy ? 'Waiting for sign-in…' : managedRetry ? 'Revalidate sign-in' : 'Continue with email or SSO'}
          </button>
          {busy && popup.current && <button type="button" onClick={() => controller.current?.abort()} className="text-sm font-extrabold text-ink underline decoration-2 underline-offset-4 hover:text-pitch-dark">Cancel sign-in</button>}
          <div className="border-t-2 border-dashed border-ink/25 pt-5">
            <form onSubmit={exchange} className="space-y-3">
              <label htmlFor="api-key" className="block text-sm font-extrabold text-ink">Or sign in with an API key</label>
              <input id="api-key" type="password" autoComplete="off" required value={key} onChange={e => setKey(e.target.value)} className="w-full rounded-lg border-2 border-ink bg-white px-4 py-3 text-sm outline-none focus:border-ink focus:ring-[3px] focus:ring-cloud-dark" placeholder="Enter API key" />
              <button disabled={busy || !key.trim()} className="w-full rounded-lg border-2 border-ink bg-white px-4 py-3 text-sm font-extrabold text-ink transition hover:bg-stone-50 disabled:opacity-50 shadow-sm press">Sign in with API key</button>
            </form>
          </div>
        </div>
      </section>
    </div>
  </main>;
}
