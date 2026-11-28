import { useEffect, useState } from 'react';
import { Link, useNavigate, useParams, useSearchParams } from 'react-router';
import { api } from '~/lib/api';
import AppLayout from '~/components/AppLayout';

type RulebookDetail = { contract?: { id?: string }; version?: { version?: number } };

/** Imports and reach name rulebooks rather than ids, so this finds the rulebook
 * by name and opens it, at ?version= when given. */
export default function RulebookByName() {
  const navigate = useNavigate();
  const { name = '' } = useParams();
  const [params] = useSearchParams();
  const version = Number(params.get('version')) || undefined;
  const [error, setError] = useState('');

  useEffect(() => {
    if (!api.isAuthenticated()) {
      navigate('/login');
      return;
    }
    let cancelled = false;
    (api.getRulebook(name) as Promise<RulebookDetail>)
      .then(detail => {
        if (cancelled) return;
        const id = detail.contract?.id;
        if (!id) throw new Error(`Rulebook "${name}" wasn't found.`);
        navigate(version ? `/u/rulebooks/${id}/versions/${version}` : `/u/rulebooks/${id}`, { replace: true });
      })
      .catch(cause => { if (!cancelled) setError(cause instanceof Error ? cause.message : `Rulebook "${name}" wasn't found.`); });
    return () => { cancelled = true; };
  }, [name, version, navigate]);

  return (
    <AppLayout>
      <div className="min-h-screen bg-[#f8f8f6] px-4 py-7 sm:px-7 sm:py-10 lg:px-10">
        <div className="mx-auto max-w-6xl">
          {error ? (
            <div role="alert" className="rounded-xl border border-red-200 bg-white p-6 text-sm text-red-700">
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
