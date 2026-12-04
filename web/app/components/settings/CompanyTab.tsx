import { User } from '~/lib/api';

interface CompanyTabProps {
  user: User | null;
  companyForm: {
    company_name: string;
    industry: string;
    company_size: string;
    use_case: string;
  };
  setCompanyForm: (form: { company_name: string; industry: string; company_size: string; use_case: string }) => void;
  loading: boolean;
  onSubmit: (e: React.FormEvent) => void;
}

export function CompanyTab({ companyForm, setCompanyForm, loading, onSubmit }: CompanyTabProps) {
  return (
    <form key="company-tab" onSubmit={onSubmit} className="space-y-5">
      <div className="rounded-2xl border-[3px] border-ink bg-white p-6 shadow-md sm:p-8">
        <h3 className="font-display mb-6 border-b border-stone-100 pb-5 text-xl text-ink">Company Information</h3>

        <div className="grid gap-5 md:grid-cols-2">
          <div>
            <label htmlFor="company_name" className="mb-2 block text-sm font-medium text-stone-700">
              Company Name
            </label>
            <input
              id="company_name"
              type="text"
              required
              maxLength={100}
              value={companyForm.company_name}
              onChange={(e) => setCompanyForm({ ...companyForm, company_name: e.target.value })}
              className="w-full rounded-lg border-2 border-ink bg-white px-4 py-3 text-sm outline-none focus:border-ink focus:ring-[3px] focus:ring-cloud-dark"
            />
          </div>

          <div>
            <label className="mb-2 block text-sm font-medium text-stone-700">
              Industry
            </label>
            <select
              value={companyForm.industry}
              onChange={(e) => setCompanyForm({ ...companyForm, industry: e.target.value })}
              className="w-full rounded-lg border-2 border-ink bg-white px-4 py-3 text-sm outline-none focus:border-ink focus:ring-[3px] focus:ring-cloud-dark"
            >
              <option value="">Select industry</option>
              <option value="E-commerce">E-commerce</option>
              <option value="SaaS">SaaS</option>
              <option value="FinTech">FinTech</option>
              <option value="Healthcare">Healthcare</option>
              <option value="Logistics">Logistics & Supply Chain</option>
              <option value="Manufacturing">Manufacturing</option>
              <option value="Retail">Retail</option>
              <option value="Other">Other</option>
            </select>
          </div>

          <div>
            <label className="mb-2 block text-sm font-medium text-stone-700">
              Company Size
            </label>
            <select
              value={companyForm.company_size}
              onChange={(e) => setCompanyForm({ ...companyForm, company_size: e.target.value })}
              className="w-full rounded-lg border-2 border-ink bg-white px-4 py-3 text-sm outline-none focus:border-ink focus:ring-[3px] focus:ring-cloud-dark"
            >
              <option value="">Select size</option>
              <option value="small">Small (1-10 employees)</option>
              <option value="medium">Medium (11-50 employees)</option>
              <option value="large">Large (51-200 employees)</option>
              <option value="enterprise">Enterprise (200+ employees)</option>
            </select>
          </div>

          <div>
            <label className="mb-2 block text-sm font-medium text-stone-700">
              Primary Use Case
            </label>
            <select
              value={companyForm.use_case}
              onChange={(e) => setCompanyForm({ ...companyForm, use_case: e.target.value })}
              className="w-full rounded-lg border-2 border-ink bg-white px-4 py-3 text-sm outline-none focus:border-ink focus:ring-[3px] focus:ring-cloud-dark"
            >
              <option value="">Select use case</option>
              <option value="Order Processing">Order Processing</option>
              <option value="Approval Workflows">Approval Workflows</option>
              <option value="Payment Processing">Payment Processing</option>
              <option value="Customer Onboarding">Customer Onboarding</option>
              <option value="Logistics Tracking">Logistics Tracking</option>
              <option value="Other">Other</option>
            </select>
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
