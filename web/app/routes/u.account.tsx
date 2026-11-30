import { useEffect, useState, type FormEvent } from 'react';
import { useNavigate } from 'react-router';
import { api, type User, ValidationError } from '~/lib/api';
import WorkspacePage from '~/components/WorkspacePage';
import Alert from '~/components/Alert';
import { ProfileTab } from '~/components/settings/ProfileTab';

/** The signed-in person's own profile, opened from their avatar in the sidebar. */
export default function Account() {
  const navigate = useNavigate();
  const [user, setUser] = useState<User | null>(null);
  const [profileForm, setProfileForm] = useState({ full_name: '', job_role: '' });
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<{ message: string; details?: Array<{ field: string; message: string }> } | null>(null);
  const [success, setSuccess] = useState('');

  useEffect(() => {
    if (!api.isAuthenticated()) {
      navigate('/login');
      return;
    }
    const stored = api.getStoredUser();
    if (stored) {
      setUser(stored);
      setProfileForm({ full_name: stored.full_name || '', job_role: stored.job_role || '' });
    }
    let mounted = true;
    api.getUserProfile().then(response => {
      if (!mounted || !response?.user) return;
      setUser(current => ({ ...current, ...response.user }));
      setProfileForm({ full_name: response.user.full_name || '', job_role: response.user.job_role || '' });
    }).catch(err => console.error('Failed to load profile:', err));
    return () => { mounted = false; };
  }, [navigate]);

  const save = async (event: FormEvent) => {
    event.preventDefault();
    setLoading(true);
    setError(null);
    setSuccess('');
    try {
      // Company details are edited in Settings → Company; empty values leave them unchanged.
      const response = await api.updateProfile({ ...profileForm, industry: '', company_size: '', use_case: '' });
      const updated = { ...user, ...response.user } as User;
      api.setUser(updated);
      setUser(updated);
      setSuccess('Profile updated successfully!');
    } catch (err) {
      setError(err instanceof ValidationError
        ? { message: err.message, details: err.details }
        : { message: err instanceof Error ? err.message : 'Failed to update profile' });
    } finally {
      setLoading(false);
    }
  };

  return (
    <WorkspacePage eyebrow="Your account" title="Your profile" description="Your name and role, as your team sees them in this workspace.">
      {error && <Alert type="error" message={error.message} details={error.details} className="mb-6" />}
      {success && (
        <div role="status" className="mb-6 rounded-xl border-2 border-ink bg-emerald-50 px-4 py-3 text-sm text-emerald-800">
          {success}
        </div>
      )}
      <ProfileTab user={user} profileForm={profileForm} setProfileForm={setProfileForm} loading={loading} onSubmit={save} />
    </WorkspacePage>
  );
}
