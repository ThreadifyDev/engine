import { useEffect } from 'react';
import { useNavigate } from 'react-router';
import { api } from '~/lib/api';
import WorkspacePage from '~/components/WorkspacePage';
import ProfileTypesTab from '~/components/profiles/ProfileTypesTab';

export default function EntityProfiles() {
  const navigate = useNavigate();

  useEffect(() => {
    if (!api.isAuthenticated()) {
      navigate('/login');
    }
  }, [navigate]);

  return (
    <WorkspacePage
      eyebrow="Entity library"
      title="Entity profiles"
      description="Define the entities you track and choose how their data appears across workflows."
    >
      <ProfileTypesTab />
    </WorkspacePage>
  );
}
