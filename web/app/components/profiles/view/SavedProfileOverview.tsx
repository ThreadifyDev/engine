import { useEffect, useState } from 'react';
import type { EntityProfile } from '~/lib/api';
import { graphqlClient, type ProfileMetricDefInfo } from '~/lib/graphql';
import ProfileViewRenderer from './ProfileViewRenderer';
import { defaultView, validateProfileView, withMetricPresentations, type ProfileView } from './profile-view';

export default function SavedProfileOverview({ profile, type }: { profile: EntityProfile; type: string }) {
  const slug = profile.profileType?.slug || type;
  const [state, setState] = useState<{ definition: ProfileView | null; fields: ProfileMetricDefInfo[]; loading: boolean }>({
    definition: null,
    fields: [],
    loading: true,
  });

  useEffect(() => {
    let active = true;
    setState({ definition: null, fields: [], loading: true });
    graphqlClient
      .getProfileVersions(slug)
      .then(res => {
        if (!active) return;
        const liveVer = res?.profile.liveVersion;
        const ver = (liveVer ? res?.versions.find(v => v.version === liveVer) : null) ?? res?.versions[0];
        let definition: ProfileView | null = null;
        if (ver?.overview) {
          try {
            definition = validateProfileView(ver.overview);
          } catch {
            definition = null;
          }
        }
        setState({ definition, fields: ver?.metrics ?? [], loading: false });
      })
      .catch(() => {
        if (active) setState({ definition: null, fields: [], loading: false });
      });
    return () => { active = false; };
  }, [slug]);

  if (state.loading) return <p role="status" className="py-8 text-sm text-stone-500">Loading profile view…</p>;
  const definition = state.definition ?? withMetricPresentations(defaultView(), state.fields);
  return <ProfileViewRenderer definition={definition} profile={profile} type={type} fields={state.fields} />;
}
