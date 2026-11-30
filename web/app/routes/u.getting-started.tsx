import { useState, useEffect, type KeyboardEvent } from 'react';
import { useNavigate } from 'react-router';
import { Check, Copy, ExternalLink, Sparkles } from 'lucide-react';
import { api } from '~/lib/api';

const SKILL_INSTALL_COMMAND = 'threadify skills install --agent all';
const CLI_DOWNLOAD_URL = 'https://docs.threadify.dev/cli#install';

const LANGUAGE_META: Record<string, { label: string; filename: string; order: number }> = {
  javascript: { label: 'JavaScript', filename: 'index.mjs', order: 0 },
  typescript: { label: 'TypeScript', filename: 'index.ts', order: 1 },
  python: { label: 'Python', filename: 'main.py', order: 2 },
  go: { label: 'Go', filename: 'main.go', order: 3 },
};

function languageLabel(lang: string): string {
  return LANGUAGE_META[lang]?.label ?? lang.charAt(0).toUpperCase() + lang.slice(1);
}

function orderedLanguages(samples: Record<string, string>): string[] {
  return Object.keys(samples).sort((a, b) => {
    const oa = LANGUAGE_META[a]?.order ?? 99;
    const ob = LANGUAGE_META[b]?.order ?? 99;
    return oa !== ob ? oa - ob : a.localeCompare(b);
  });
}


export default function GettingStarted() {
  const navigate = useNavigate();
  const [apiKey, setApiKey] = useState<string>('');
  const [hasApiKey, setHasApiKey] = useState(false);
  const [creatingKey, setCreatingKey] = useState(false);
  const [copiedApiKey, setCopiedApiKey] = useState(false);
  const [copiedCode, setCopiedCode] = useState(false);
  const [copiedAISkill, setCopiedAISkill] = useState(false);
  const [selectedLanguage, setSelectedLanguage] = useState('javascript');
  const [codeSamples, setCodeSamples] = useState<Record<string, string>>({});
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');
  const [checkingInstrumentation, setCheckingInstrumentation] = useState(false);

  useEffect(() => {
    // Check if user is authenticated
    const token = api.isAuthenticated();
    if (!token) {
      navigate('/login');
      return;
    }

    // Check if user has completed onboarding
    const user = api.getStoredUser();
    if (!user?.onboarding_completed) {
      navigate('/u/onboarding');
      return;
    }

    // If user has already completed first instrumentation, redirect to dashboard
    if (user.first_instrumentation_done) {
      navigate('/u/dashboard');
      return;
    }

    // Fetch code samples
    fetchCodeSamples();
  }, [navigate]);

  const fetchCodeSamples = async () => {
    try {
      setLoading(true);
      const response = await api.getCodeSamples('basic_instrumentation');
      setCodeSamples(response.samples);
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to load code samples');
    } finally {
      setLoading(false);
    }
  };

  const handleCreateAPIKey = async () => {
    setCreatingKey(true);
    setError('');

    try {
      const response = await api.createAPIKey({
        name: 'Getting Started API Key',
      });
      setApiKey(response.key);
      setHasApiKey(true);
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to create API key');
    } finally {
      setCreatingKey(false);
    }
  };

  const copyApiKey = () => {
    navigator.clipboard.writeText(apiKey);
    setCopiedApiKey(true);
    setTimeout(() => setCopiedApiKey(false), 2000);
  };

  const copyCode = () => {
    navigator.clipboard.writeText(codeWithKey);
    setCopiedCode(true);
    setTimeout(() => setCopiedCode(false), 2000);
  };

  const copyAISkill = async () => {
    try {
      await navigator.clipboard.writeText(SKILL_INSTALL_COMMAND);
      setCopiedAISkill(true);
      setTimeout(() => setCopiedAISkill(false), 2000);
    } catch (err) {
      console.error('Failed to copy skill install command:', err);
    }
  };

  const handleCheckInstrumentation = async () => {
    setCheckingInstrumentation(true);
    setError('');

    try {
      // Mark user as having completed first instrumentation
      const response = await api.markInstrumentationDone();
      
      // Update local user state
      api.setUser(response.user);
      
      // Navigate to dashboard
      navigate('/u/dashboard');
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to mark instrumentation as complete');
    } finally {
      setCheckingInstrumentation(false);
    }
  };

  const languages = orderedLanguages(codeSamples);
  const activeLanguage = codeSamples[selectedLanguage] ? selectedLanguage : (languages[0] ?? 'javascript');
  const currentCode = codeSamples[activeLanguage] || '';
  const codeWithKey = hasApiKey
    ? currentCode.replace(/YOUR_API_KEY/g, apiKey)
    : currentCode; // Show placeholder if no key created yet

  const handleLanguageKeyDown = (event: KeyboardEvent<HTMLButtonElement>, index: number) => {
    if (!languages.length) return;
    let next = index;
    if (event.key === 'ArrowRight') next = (index + 1) % languages.length;
    else if (event.key === 'ArrowLeft') next = (index - 1 + languages.length) % languages.length;
    else if (event.key === 'Home') next = 0;
    else if (event.key === 'End') next = languages.length - 1;
    else return;
    event.preventDefault();
    setSelectedLanguage(languages[next]);
    const tabs = event.currentTarget.parentElement?.querySelectorAll<HTMLButtonElement>('[role="tab"]');
    tabs?.[next]?.focus();
  };

  return (
    <div className="min-h-screen bg-cream">
      <div className="border-b border-stone-200 bg-white">
        <div className="mx-auto flex max-w-6xl items-center justify-between px-6 py-4">
          <span className="text-sm font-semibold tracking-tight text-stone-900">Threadify</span>
        </div>
      </div>

      <div className="mx-auto max-w-4xl px-4 py-8 sm:px-6 sm:py-12">
        <header className="mb-8">
          <p className="eyebrow mb-4">Welcome / First connection</p>
          <h1 className="text-4xl leading-[1.05] text-ink sm:text-5xl">Connect your first workflow</h1>
          <p className="mt-3 max-w-2xl text-base font-semibold leading-7 text-stone-700">Create an API key, instrument your application, and send your first thread.</p>
        </header>

        {/* Error Message */}
        {error && (
          <div className="mb-6 rounded-xl border-2 border-ink bg-red-50 p-4 text-sm">
            <p className="text-red-600">{error}</p>
          </div>
        )}

        {/* API Key Section */}
        <section className="mb-8 rounded-2xl border-[3px] border-ink bg-white p-6 shadow-md sm:p-8">
          <h2 className="text-lg font-semibold tracking-tight text-stone-950">Your API Key</h2>
          {!hasApiKey ? (
            <>
              <p className="mt-1.5 text-sm text-stone-500">
                Create your first API key to start instrumenting your application with Threadify.
              </p>
              <button
                type="button"
                onClick={handleCreateAPIKey}
                disabled={creatingKey}
                className="mt-5 rounded-lg bg-pitch px-5 py-2.5 text-sm font-extrabold text-ink disabled:cursor-not-allowed disabled:opacity-50 border-[2.5px] border-ink shadow-sm press"
              >
                {creatingKey ? 'Creating…' : 'Create API Key'}
              </button>
            </>
          ) : (
            <>
              <p className="mt-1.5 text-sm text-stone-500">
                This is the <strong className="font-semibold text-stone-800">only time</strong> you&apos;ll see this key. Copy it now and store it securely.
              </p>
              <div className="mt-4 flex flex-col gap-2.5 sm:flex-row sm:items-stretch">
                <code className="flex min-w-0 flex-1 items-center break-all rounded-lg border-2 border-ink bg-stone-50 px-4 py-3 font-mono text-sm text-stone-900">
                  {apiKey}
                </code>
                <button
                  type="button"
                  onClick={copyApiKey}
                  className="inline-flex shrink-0 items-center justify-center gap-1.5 whitespace-nowrap rounded-lg bg-pitch px-5 py-3 text-sm font-extrabold text-ink border-[2.5px] border-ink shadow-sm press"
                >
                  {copiedApiKey ? (
                    <>
                      <Check className="h-4 w-4 text-emerald-400" /> Copied
                    </>
                  ) : (
                    <>
                      <Copy className="h-4 w-4" /> Copy
                    </>
                  )}
                </button>
              </div>

              {/* AI Agent Skill CLI Command */}
              <div className="mt-6 border-t border-stone-200/80 pt-6">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex items-center gap-2">
                    <Sparkles className="h-4 w-4 shrink-0 text-emerald-700" />
                    <h3 className="text-sm font-semibold text-stone-950">Building with an AI-powered IDE?</h3>
                  </div>
                  <a
                    href={CLI_DOWNLOAD_URL}
                    target="_blank"
                    rel="noopener noreferrer"
                    className="inline-flex items-center gap-1 rounded-md border-2 border-ink bg-sun px-2 py-0.5 text-xs font-extrabold text-ink shadow-sm transition hover:bg-sun/85 press"
                  >
                    Need the CLI? Download it
                    <ExternalLink className="h-3 w-3" />
                  </a>
                </div>
                <p className="mt-1.5 text-sm text-stone-500">
                  Load the Threadify skill into Claude Code, Codex, Cursor, or Copilot:
                </p>
                <div className="mt-3 flex flex-col gap-2.5 sm:flex-row sm:items-stretch">
                  <code className="flex min-w-0 flex-1 items-center break-all rounded-lg border-2 border-ink bg-ink px-4 py-2.5 font-mono text-sm text-stone-100">
                    {SKILL_INSTALL_COMMAND}
                  </code>
                  <button
                    type="button"
                    onClick={copyAISkill}
                    className="inline-flex shrink-0 items-center justify-center gap-1.5 whitespace-nowrap rounded-lg border-2 border-ink bg-white px-4 py-2.5 text-sm font-extrabold text-ink shadow-sm transition hover:bg-stone-50 hover:text-stone-950 press"
                  >
                    {copiedAISkill ? (
                      <>
                        <Check className="h-4 w-4 text-emerald-600" /> Copied
                      </>
                    ) : (
                      <>
                        <Copy className="h-4 w-4 text-stone-500" /> Copy
                      </>
                    )}
                  </button>
                </div>
              </div>
            </>
          )}
        </section>


        {/* Code Sample with Integrated Language Selector */}
        <section aria-label="SDK quickstart code" className="mb-8 overflow-hidden rounded-2xl border-[3px] border-ink bg-white shadow-md">
          <div className="flex flex-wrap items-center justify-between gap-3 border-b border-stone-200 bg-stone-50/80 px-4 py-3 sm:px-5">
            <div className="flex flex-wrap items-center gap-3">
              {loading ? (
                <div className="h-9 w-56 animate-pulse rounded-lg bg-stone-200/80" />
              ) : (
                <div
                  role="tablist"
                  aria-label="SDK language"
                  className="inline-flex items-center gap-1 rounded-lg border-2 border-ink bg-stone-100 p-1"
                >
                  {languages.map((lang, index) => {
                    const selected = activeLanguage === lang;
                    return (
                      <button
                        key={lang}
                        type="button"
                        role="tab"
                        aria-selected={selected}
                        aria-controls="language-panel"
                        tabIndex={selected ? 0 : -1}
                        onClick={() => setSelectedLanguage(lang)}
                        onKeyDown={event => handleLanguageKeyDown(event, index)}
                        className={`rounded-md px-3 py-1.5 text-xs font-medium transition-all focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-cloud-dark focus-visible:ring-offset-1 ${
                          selected
                            ? 'bg-sun text-ink shadow-sm ring-2 ring-ink'
                            : 'text-stone-600 hover:text-stone-950'
                        }`}
                      >
                        {languageLabel(lang)}
                      </button>
                    );
                  })}
                </div>
              )}
              {!loading && LANGUAGE_META[activeLanguage]?.filename && (
                <span className="hidden font-mono text-xs text-stone-400 sm:inline">
                  {LANGUAGE_META[activeLanguage].filename}
                </span>
              )}
            </div>

            <button
              type="button"
              onClick={copyCode}
              disabled={loading || !codeWithKey}
              className="inline-flex items-center gap-1.5 rounded-lg border-2 border-ink bg-white px-3 py-1.5 text-xs font-extrabold text-ink shadow-sm transition hover:bg-stone-50 hover:text-stone-950 disabled:cursor-not-allowed disabled:opacity-50 press"
            >
              {copiedCode ? (
                <>
                  <Check className="h-3.5 w-3.5 text-emerald-600" /> Copied
                </>
              ) : (
                <>
                  <Copy className="h-3.5 w-3.5 text-stone-500" /> Copy code
                </>
              )}
            </button>
          </div>

          <div id="language-panel" role="tabpanel" aria-label={`${languageLabel(activeLanguage)} SDK example`} className="overflow-x-auto bg-ink p-5 sm:p-6">
            {loading ? (
              <div className="space-y-2.5 py-2">
                <div className="h-4 w-2/3 animate-pulse rounded bg-stone-800" />
                <div className="h-4 w-5/6 animate-pulse rounded bg-stone-800" />
                <div className="h-4 w-1/2 animate-pulse rounded bg-stone-800" />
              </div>
            ) : (
              <pre className="font-mono text-[13px] leading-6 text-stone-100">
                <code>{codeWithKey}</code>
              </pre>
            )}
          </div>
        </section>

        {/* Check Instrumentation Button */}
        <div className="text-center">
          <button
            onClick={handleCheckInstrumentation}
            disabled={checkingInstrumentation || !hasApiKey}
            className="rounded-lg bg-pitch px-6 py-3 text-sm font-extrabold text-ink disabled:cursor-not-allowed disabled:opacity-50 border-[2.5px] border-ink shadow-sm press"
          >
            {checkingInstrumentation ? 'Checking...' : 'I\'ve Completed My First Instrumentation'}
          </button>
          <p className="mt-4 text-sm text-gray-500">
            {!hasApiKey 
              ? 'Create an API key above to get started.'
              : 'Run the code above to create your first thread, then click this button to continue.'
            }
          </p>
        </div>
      </div>
    </div>
  );
}
