import { useEffect, useState } from 'react';
import { api } from '~/lib/api';
import { getConfig } from '~/config.client';
import { Referee } from '~/components/Mascots';

export default function CLILogin() {
  const [transaction, setTransaction] = useState<{ id: string; token: string } | null>(null);
  const [identity, setIdentity] = useState('');
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [approved, setApproved] = useState(false);

  useEffect(() => {
    let active = true;
    const fragment = new URLSearchParams(window.location.hash.slice(1));
    const id = fragment.get('transaction_id');
    const token = fragment.get('browser_token');
    if (!id || !token) { setError('This login link is incomplete. Run threadify login again.'); return; }
    api.session().then(session => {
      if (!active) return;
      if (!session.authenticated) {
        window.location.replace('/login?next=cli-login' + window.location.hash); return;
      }
      setTransaction({ id, token });
      setIdentity(session.user?.email || session.user?.full_name || 'your current account');
    }).catch(() => { if (active) setError('Could not verify your session. Sign in and try again.'); });
    return () => { active = false; };
  }, []);

  async function approve() {
    if (!transaction) return;
    setBusy(true); setError('');
    try {
      await api.approveCLILogin(transaction.id, transaction.token);
      setApproved(true); setTransaction(null);
      window.history.replaceState(null, '', '/cli-login');
    } catch { setError('Approval failed or expired. Check the Engine address and run threadify login again.'); }
    finally { setBusy(false); }
  }

  return <main className="flex min-h-screen items-center justify-center bg-cream px-4 py-12 text-sm">
    <div className="w-full max-w-md space-y-5 rounded-2xl border-[3px] border-ink bg-white p-7 shadow-md">
      <div className="flex items-start justify-between gap-4">
        <div className="min-w-0 space-y-4">
          <p className="eyebrow">Threadify / CLI access</p>
          <h1 className="text-3xl leading-tight text-ink">{approved ? 'CLI approved' : 'Approve Threadify CLI'}</h1>
        </div>
        <Referee className="h-24 w-auto shrink-0" />
      </div>
      {approved ? <p>Return to your terminal. You can close this tab.</p> : <>
        <p>Allow the CLI to access <strong>{getConfig().engineUrl}</strong> as <strong>{identity || '…'}</strong> with your current permissions for up to 30 days.</p>
        <p className="text-stone-700">Approve only if you just ran <code>threadify login</code>. Your CLI credential stays on that computer. Run <code>threadify logout</code> to revoke it.</p>
        {transaction && <p className="text-gray-500">Request: <code>{transaction.id.slice(0, 12)}</code></p>}
        <div className="flex gap-3">
          <button type="button" onClick={approve} disabled={!transaction || busy} className="rounded-lg bg-pitch px-4 py-2.5 font-extrabold text-ink disabled:opacity-50 border-[2.5px] border-ink shadow-sm press">{busy ? 'Approving…' : 'Approve CLI login'}</button>
          <a href="/u/dashboard" className="rounded-lg border-2 border-ink px-4 py-2.5 font-extrabold text-ink hover:bg-stone-50 shadow-sm press">Cancel</a>
        </div>
      </>}
      {error && <p role="alert" className="rounded-xl border-2 border-ink bg-[#FFE3E3] px-4 py-3 font-bold text-red-800">{error}</p>}
    </div>
  </main>;
}
