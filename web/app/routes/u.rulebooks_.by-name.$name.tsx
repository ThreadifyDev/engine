import { useEffect, useState } from 'react';
import { Link, useNavigate, useParams, useSearchParams } from 'react-router';
import { api } from '~/lib/api';
import { graphqlClient } from '~/lib/graphql';
import AppLayout from '~/components/AppLayout';

/** Imports and reach name rulebooks rather than ids, so this finds the rulebook
 * by name and opens it, at ?version= when given. */
export default function RulebookByName() {
  const navigate = useNavigate();
  const { name = '' } = useParams();
  const [params] = useSearchParams();
  const version = Number(params.get('version')) || undefined;
  const tab = params.get('tab');
  const rule = params.get('rule');
  const [error, setError] = useState('');

  useEffect(() => {
    if (!api.isAuthenticated()) {
      navigate('/login');
      return;
    }
    let cancelled = false;
    graphqlClient.getRulebookId(name)
      .then(id => {
        if (cancelled) return;
        if (!id) throw new Error(`Rulebook "${name}" wasn't found.`);
        const next = new URLSearchParams();
        if (tab) next.set('tab', tab);
        if (rule) next.set('rule', rule);
        const query = next.toString();
        const base = version ? `/u/rulebooks/${id}/versions/${version}` : `/u/rulebooks/${id}`;
        navigate(query ? `${base}?${query}` : base, { replace: true });
      })
      .catch(cause => { if (!cancelled) setError(cause instanceof Error ? cause.message : `Rulebook "${name}" wasn't found.`); });
    return () => { cancelled = true; };
  }, [name, version, tab, rule, navigate]);

  return (
    <AppLayout>
      <div className="min-h-screen bg-cream px-4 py-7 sm:px-7 sm:py-10 lg:px-10">
        <div className="mx-auto max-w-6xl">
          {error ? (
            <div role="alert" className="rounded-xl border-2 border-ink bg-white p-6 text-sm text-red-700">
              {error} <Link to="/u/rulebooks" className="font-medium underline">All rulebooks</Link>
            </div>
          ) : (
            <div role="status" className="h-28 animate-pulse rounded-2xl bg-stone-200"><span className="sr-only">Opening {name}</span></div>
          )}
        </div>
      </div>
    </AppLayout>
  );
}
