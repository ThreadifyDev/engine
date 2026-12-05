import { User } from '~/lib/api';
import { TeamChip } from '~/components/TeamChip';

interface ProfileTabProps {
  user: User | null;
  profileForm: {
    full_name: string;
    job_role: string;
  };
  setProfileForm: (form: { full_name: string; job_role: string }) => void;
  loading: boolean;
  onSubmit: (e: React.FormEvent) => void;
}

export function ProfileTab({ user, profileForm, setProfileForm, loading, onSubmit }: ProfileTabProps) {
  return (
    <form key="profile-tab" onSubmit={onSubmit} className="space-y-5">
      <div className="rounded-2xl border-[3px] border-ink bg-white p-6 shadow-md sm:p-8">
        <h3 className="font-display mb-6 border-b border-stone-100 pb-5 text-xl text-ink">Personal Information</h3>

        <div className="grid gap-5 md:grid-cols-2">
          <div>
            <label className="mb-2 block text-sm font-medium text-stone-700">
              Email
            </label>
            <input
              type="email"
              value={user?.email || ''}
              disabled
              className="w-full cursor-not-allowed rounded-lg border-2 border-ink bg-stone-50 px-4 py-3 text-sm text-stone-500"
            />
            <p className="text-sm text-gray-600 mt-1">
              Email cannot be changed
            </p>
          </div>

          <div>
            <span className="mb-2 block text-sm font-medium text-stone-700">Team</span>
            <div className="flex min-h-[46px] items-center">
              {user?.team ? (
                <TeamChip
                  team={{ id: user.team.id, name: user.team.name, slug: user.team.slug, isDefault: user.team.is_default, deleted: false }}
                />
              ) : (
                <span className="text-sm text-stone-500">Not assigned</span>
              )}
            </div>
            <p className="text-sm text-gray-600 mt-1">
              Threads, rulebooks and profiles are shared within your team. Only an admin can move you to another team.
            </p>
          </div>

          <div>
            <label className="mb-2 block text-sm font-medium text-stone-700">
              Full Name <span className="text-red-600">*</span>
            </label>
            <input
              type="text"
              required
              value={profileForm.full_name}
              onChange={(e) => setProfileForm({ ...profileForm, full_name: e.target.value })}
              className="w-full rounded-lg border-2 border-ink bg-white px-4 py-3 text-sm outline-none focus:border-ink focus:ring-[3px] focus:ring-cloud-dark"
            />
          </div>

          <div>
            <label className="mb-2 block text-sm font-medium text-stone-700">
              Job Role <span className="text-red-600">*</span>
            </label>
            <input
              type="text"
              required
              value={profileForm.job_role}
              onChange={(e) => setProfileForm({ ...profileForm, job_role: e.target.value })}
              className="w-full rounded-lg border-2 border-ink bg-white px-4 py-3 text-sm outline-none focus:border-ink focus:ring-[3px] focus:ring-cloud-dark"
            />
          </div>
        </div>
      </div>

      <button
        type="submit"
        disabled={loading}
        className="rounded-lg bg-pitch px-5 py-2.5 text-sm font-extrabold text-ink disabled:cursor-not-allowed disabled:opacity-50 border-[2.5px] border-ink shadow-sm press"
      >
        {loading ? 'Saving...' : 'Save changes'}
      </button>
    </form>
  );
}
