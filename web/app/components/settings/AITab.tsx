import { useEffect, useState, type ChangeEvent, type FormEvent } from 'react';
import { ShieldCheck, CheckCircle2, AlertTriangle, Upload, RotateCcw } from 'lucide-react';
import { useNavigate } from 'react-router';
import { api, type AISettings, type AISettingsUpdate, type AITestConnectionResult } from '~/lib/api';
import Alert from '~/components/Alert';
import { usePermissions } from '~/components/SessionProvider';

function formatCertExpiry(iso?: string): string {
  if (!iso) return '';
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return iso;
  return date.toLocaleDateString('en-US', { year: 'numeric', month: 'short', day: 'numeric' });
}

interface PEMFieldProps {
  id: string;
  label: string;
  accept: string;
  rows: number;
  value: string;
  placeholder: string;
  savedNote?: string;
  savedTone?: 'muted' | 'emerald';
  canManage: boolean;
  disabled: boolean;
  clearLabel?: string;
  onChange: (value: string) => void;
  onToggleClear?: () => void;
}

function PEMField({
  id,
  label,
  accept,
  rows,
  value,
  placeholder,
  savedNote,
  savedTone = 'muted',
  canManage,
  disabled,
  clearLabel,
  onChange,
  onToggleClear,
}: PEMFieldProps) {
  async function handleUpload(event: ChangeEvent<HTMLInputElement>) {
    const file = event.target.files?.[0];
    if (!file) return;
    onChange((await file.text()).trim());
    event.target.value = '';
  }

  return (
    <div className="space-y-1.5">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <label htmlFor={id} className="text-xs font-semibold text-stone-800">{label}</label>
        <div className="flex items-center gap-2">
          {canManage && (
            <label className="inline-flex cursor-pointer items-center gap-1 rounded-md border-2 border-ink bg-white px-2.5 py-1 text-xs font-extrabold text-ink hover:bg-stone-50 shadow-sm press">
              <Upload className="h-3 w-3" /> Load file
              <input type="file" accept={accept} className="sr-only" onChange={handleUpload} />
            </label>
          )}
          {clearLabel && onToggleClear && (
            <button
              type="button"
              onClick={onToggleClear}
              className="text-xs font-medium text-stone-600 underline hover:text-stone-900"
            >
              {clearLabel}
            </button>
          )}
        </div>
      </div>
      {savedNote && !value && (
        <p className={`text-xs ${savedTone === 'emerald' ? 'font-medium text-emerald-700' : 'text-stone-600'}`}>
          {savedNote}
        </p>
      )}
      <textarea
        id={id}
        rows={rows}
        placeholder={placeholder}
        value={value}
        disabled={!canManage || disabled}
        onChange={e => onChange(e.target.value)}
        className="w-full rounded-lg border-2 border-ink bg-white p-2.5 font-mono text-xs outline-none focus:border-ink focus:ring-[3px] focus:ring-cloud-dark"
      />
    </div>
  );
}

export function AITab() {
  const navigate = useNavigate();
  const { can, canAny, isServiceAccount } = usePermissions();
  const [settings, setSettings] = useState<AISettings | null>(null);
  const [enabled, setEnabled] = useState(true);
  const [baseURL, setBaseURL] = useState('');
  const [model, setModel] = useState('');
  const [apiKey, setApiKey] = useState('');
  const [clearAPIKey, setClearAPIKey] = useState(false);

  const [caCertPEM, setCACertPEM] = useState('');
  const [clearCACert, setClearCACert] = useState(false);
  const [clientCertPEM, setClientCertPEM] = useState('');
  const [clientKeyPEM, setClientKeyPEM] = useState('');
  const [clearClientTLS, setClearClientTLS] = useState(false);
  const [showTLS, setShowTLS] = useState(false);

  const [busy, setBusy] = useState(false);
  const [testing, setTesting] = useState(false);
  const [error, setError] = useState('');
  const [notice, setNotice] = useState('');
  const [testResult, setTestResult] = useState<AITestConnectionResult | null>(null);

  function hydrate(next: AISettings) {
    setSettings(next);
    setEnabled(next.enabled);
    setBaseURL(next.base_url || '');
    setModel(next.model || '');
    setApiKey('');
    setClearAPIKey(false);
    setCACertPEM('');
    setClearCACert(false);
    setClientCertPEM('');
    setClientKeyPEM('');
    setClearClientTLS(false);
    if (next.tls.has_ca_cert || next.tls.mtls_configured) {
      setShowTLS(true);
    }
  }

  useEffect(() => {
    let mounted = true;
    api.getAISettings()
      .then(result => { if (mounted) hydrate(result); })
      .catch(() => { if (mounted) setError('Could not load AI gateway settings.'); });
    return () => { mounted = false; };
  }, []);

  const isCloudGateway = settings?.auth === 'threadify_license';
  // A model change keeps the existing license. A different URL always starts in custom mode.
  const usesThreadifyGateway = isCloudGateway && baseURL.trim() === settings.base_url.trim();

  function buildPayload(): AISettingsUpdate {
    const payload: AISettingsUpdate = {
      enabled,
      auth: usesThreadifyGateway ? 'threadify_license' : 'custom',
      base_url: baseURL.trim(),
      model: model.trim(),
    };
    if (usesThreadifyGateway) return payload;
    if (clearAPIKey) payload.clear_api_key = true;
    else if (apiKey.trim()) payload.api_key = apiKey.trim();

    if (clearCACert) payload.clear_ca_cert = true;
    else if (caCertPEM.trim()) payload.ca_cert_pem = caCertPEM.trim();

    if (clearClientTLS) {
      payload.clear_client_tls = true;
    } else {
      if (clientCertPEM.trim()) payload.client_cert_pem = clientCertPEM.trim();
      if (clientKeyPEM.trim()) payload.client_key_pem = clientKeyPEM.trim();
    }
    return payload;
  }

  function hasUnsavedFormEdits(): boolean {
    if (!settings) return false;
    return (
      enabled !== settings.enabled ||
      baseURL.trim() !== (settings.base_url || '') ||
      model.trim() !== (settings.model || '') ||
      apiKey.trim() !== '' ||
      clearAPIKey ||
      caCertPEM.trim() !== '' ||
      clearCACert ||
      clientCertPEM.trim() !== '' ||
      clientKeyPEM.trim() !== '' ||
      clearClientTLS
    );
  }

  async function runMutation(action: () => Promise<AISettings>, successMsg: (updated: AISettings) => string, fallbackErr: string) {
    setBusy(true);
    setError('');
    setNotice('');
    setTestResult(null);
    try {
      const updated = await action();
      hydrate(updated);
      setNotice(successMsg(updated));
    } catch (e) {
      setError(e instanceof Error ? e.message : fallbackErr);
    } finally {
      setBusy(false);
    }
  }

  function handleSave(event: FormEvent) {
    event.preventDefault();
    void runMutation(
      () => api.saveAISettings(buildPayload()),
      updated => updated.agent_mode === 'local'
        ? 'AI gateway settings saved. The local agent is reloading with the new configuration.'
        : 'AI gateway settings saved.',
      'Could not save AI gateway settings. Administrator access is required.'
    );
  }

  function handleReset() {
    void runMutation(
      () => api.resetAISettings(),
      updated => updated.config_default.auth === 'threadify_license'
        ? 'Restored Threadify Cloud gateway default.'
        : 'Restored AI gateway default from deployment configuration.',
      'Could not restore the deployment default.'
    );
  }

  async function handleTestConnection() {
    setTesting(true);
    setError('');
    setNotice('');
    setTestResult(null);
    try {
      const result = await api.testAIConnection(hasUnsavedFormEdits() ? buildPayload() : {});
      setTestResult(result);
    } catch (e) {
      setError(e instanceof Error ? e.message : 'Connection test failed.');
    } finally {
      setTesting(false);
    }
  }

  const hasCloudDefault = settings?.config_default.configured && settings.config_default.auth === 'threadify_license';
  const sourceBadge = isCloudGateway
    ? { label: 'Threadify Cloud gateway', cls: 'bg-emerald-200 text-ink ring-2 ring-ink' }
    : settings?.source === 'ui'
      ? { label: 'Custom gateway (saved)', cls: 'bg-stone-100 text-stone-800 ring-1 ring-stone-200' }
      : settings?.source === 'config'
        ? { label: 'Custom gateway (config.yaml)', cls: 'bg-stone-100 text-stone-700 ring-1 ring-stone-200' }
        : { label: 'Not configured', cls: 'bg-amber-200 text-ink ring-2 ring-ink' };

  const caSavedNote = settings?.tls.ca_cert && !clearCACert
    ? `Saved CA: ${settings.tls.ca_cert.subject}${settings.tls.ca_cert.not_after ? ` (expires ${formatCertExpiry(settings.tls.ca_cert.not_after)})` : ''}`
    : undefined;
  const clientSavedNote = settings?.tls.client_cert && !clearClientTLS
    ? `Saved cert: ${settings.tls.client_cert.subject}${settings.tls.client_cert.not_after ? ` (expires ${formatCertExpiry(settings.tls.client_cert.not_after)})` : ''}`
    : undefined;

  return (
    <div className="w-full space-y-5">
      <section className="space-y-5 rounded-2xl border-[3px] border-ink bg-white p-6 text-sm leading-6 shadow-md sm:p-8">
        <div className="flex flex-wrap items-start justify-between gap-3 border-b border-stone-100 pb-4">
          <div>
            <h3 className="font-display text-xl text-ink">AI model gateway</h3>
            <p className="mt-1 text-gray-600">
              Connect an OpenAI-compatible model gateway (self-hosted or cloud) with optional API key and mutual TLS (mTLS).
              Rulebook verdicts and <code className="rounded bg-stone-100 px-1 py-0.5 text-xs">waitFor</code> decisions stay deterministic.
            </p>
          </div>
          {settings && (
            <span className={`inline-flex items-center gap-1.5 rounded-full px-3 py-1 text-xs font-medium ${sourceBadge.cls}`}>
              {sourceBadge.label}
            </span>
          )}
        </div>

        {error && <p role="alert" className="rounded-xl border-2 border-ink bg-red-50 p-3 text-red-800">{error}</p>}
        {notice && <p role="status" className="rounded-xl border-2 border-ink bg-emerald-50 p-3 text-emerald-800">{notice}</p>}

        {testResult && (
          <div
            role="status"
            className={`flex items-start gap-3 rounded-xl border p-4 ${
              testResult.ok
                ? 'border-ink bg-emerald-200 text-ink'
                : 'border-ink bg-red-200 text-ink'
            }`}
          >
            {testResult.ok
              ? <CheckCircle2 className="mt-0.5 h-4 w-4 shrink-0 text-emerald-700" />
              : <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0 text-red-700" />}
            <div className="min-w-0 space-y-1">
              <p className="font-medium">{testResult.message}</p>
              <p className="text-xs opacity-80">
                Latency: {testResult.latency_ms} ms
                {testResult.mtls ? ' · mTLS verified' : ''}
                {testResult.status_code ? ` · HTTP ${testResult.status_code}` : ''}
                {testResult.code ? ` · ${testResult.code}` : ''}
              </p>
            </div>
          </div>
        )}

        {!settings ? (
          <p className="text-stone-500">Loading AI gateway settings…</p>
        ) : (
          <>
            {settings.agent_mode === 'external' && (
              <div className="rounded-xl border-2 border-ink bg-amber-50 p-4 text-xs text-amber-900">
                This Engine connects to an external agent service (<code className="font-mono">ai.agent.url</code>). Gateway changes made here are saved on the Engine, while the external agent uses its own model configuration.
              </div>
            )}
            {settings.agent_mode === 'none' && (
              <div className="rounded-xl border-2 border-ink bg-stone-50 p-4 text-xs text-stone-700">
                Start the Engine with <code className="font-mono">--with-agent</code> (or <code className="font-mono">THREADIFY_WITH_AGENT=true</code>) to enable the bundled Threadify agent. You can still configure and test your model gateway here.
              </div>
            )}

            {usesThreadifyGateway && (
              <Alert type="info" message={
                <>
                  <p className="font-semibold">Using Threadify Cloud gateway</p>
                  <p className="mt-1">AI uses prepaid credits linked to your Threadify license.</p>
                  {!can('company.update') && <p className="mt-1">Ask a workspace administrator to add AI credits.</p>}
                </>
              } action={!isServiceAccount || canAny(['engine_settings.read', 'company.update']) ? {
                label: can('company.update') ? 'Top up AI credits' : 'View AI credits',
                onClick: () => navigate('/u/settings?tab=billing'),
              } : undefined} />
            )}

            <form onSubmit={handleSave} className="space-y-5">
              <label className="flex items-center gap-3">
                <input
                  type="checkbox"
                  checked={enabled}
                  disabled={!settings.can_manage || busy}
                  onChange={e => setEnabled(e.target.checked)}
                  className="h-4 w-4 rounded border-stone-300 text-stone-900 focus:ring-cloud-dark"
                />
                <span className="font-medium text-stone-900">Enable AI features on this Engine</span>
              </label>

              <div className="grid gap-4 md:grid-cols-2">
                <div>
                  <label htmlFor="ai-gateway-url" className="mb-1.5 block text-sm font-medium text-stone-800">
                    Gateway base URL
                  </label>
                  <input
                    id="ai-gateway-url"
                    type="url"
                    required={enabled}
                    placeholder="https://ai-gateway.internal/v1"
                    value={baseURL}
                    disabled={!settings.can_manage || busy}
                    onChange={e => setBaseURL(e.target.value)}
                    className="w-full rounded-lg border-2 border-ink px-3 py-2.5 text-sm outline-none focus:border-ink focus:ring-[3px] focus:ring-cloud-dark"
                  />
                  <p className="mt-1 text-xs text-stone-500">
                    Include the API prefix (usually <code className="font-mono">/v1</code>), without <code className="font-mono">/chat/completions</code>.
                  </p>
                </div>

                <div>
                  <label htmlFor="ai-gateway-model" className="mb-1.5 block text-sm font-medium text-stone-800">
                    Model ID
                  </label>
                  <input
                    id="ai-gateway-model"
                    type="text"
                    required={enabled}
                    placeholder="org/tool-capable-model"
                    value={model}
                    disabled={!settings.can_manage || busy}
                    onChange={e => setModel(e.target.value)}
                    className="w-full rounded-lg border-2 border-ink px-3 py-2.5 text-sm outline-none focus:border-ink focus:ring-[3px] focus:ring-cloud-dark"
                  />
                  <p className="mt-1 text-xs text-stone-500">
                    {usesThreadifyGateway
                      ? <>Use <code>threadify-agent</code> for the Registry default or enter a hosted model ID. Credit rates vary by model.</>
                      : 'Enter the exact ID of a model that supports function calling.'}
                  </p>
                </div>
              </div>

              {/* The Threadify Cloud gateway authenticates with your license: no key or certificates to set. */}
              {!usesThreadifyGateway && (<>
              <div>
                <div className="mb-1.5 flex items-center justify-between gap-2">
                  <label htmlFor="ai-gateway-key" className="text-sm font-medium text-stone-800">
                    Bearer API key <span className="font-normal text-stone-500">(optional)</span>
                  </label>
                  {settings.has_api_key && !clearAPIKey && (
                    <span className="text-xs font-medium text-emerald-700">
                      {settings.api_key_env ? `From env ${settings.api_key_env}` : 'Saved (encrypted)'}
                    </span>
                  )}
                </div>
                <div className="flex flex-wrap gap-2">
                  <input
                    id="ai-gateway-key"
                    type="password"
                    autoComplete="new-password"
                    placeholder={settings.has_api_key && !clearAPIKey ? 'Leave blank to keep saved key' : 'Optional bearer token (omit for mTLS-only or local Ollama)'}
                    value={apiKey}
                    disabled={!settings.can_manage || busy}
                    onChange={e => { setApiKey(e.target.value); setClearAPIKey(false); }}
                    className="min-w-0 flex-1 rounded-lg border-2 border-ink px-3 py-2.5 text-sm outline-none focus:border-ink focus:ring-[3px] focus:ring-cloud-dark"
                  />
                  {settings.can_manage && settings.source === 'ui' && settings.has_api_key && (
                    <button
                      type="button"
                      disabled={busy}
                      onClick={() => { setApiKey(''); setClearAPIKey(!clearAPIKey); }}
                      className="rounded-lg border-2 border-ink px-3 py-2 text-xs font-extrabold text-ink hover:bg-stone-50 shadow-sm press"
                    >
                      {clearAPIKey ? 'Keep saved key' : 'Remove key'}
                    </button>
                  )}
                </div>
              </div>

              <div className="rounded-xl border-2 border-ink bg-stone-50/70 p-4">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <button
                    type="button"
                    onClick={() => setShowTLS(!showTLS)}
                    className="inline-flex items-center gap-2 text-sm font-semibold text-stone-900"
                  >
                    <ShieldCheck className="h-4 w-4 text-emerald-700" />
                    mTLS &amp; private CA certificates
                    <span className="text-xs font-normal text-stone-500">{showTLS ? '(hide)' : '(configure)'}</span>
                  </button>
                  <div className="flex flex-wrap items-center gap-2 text-xs">
                    {settings.tls.mtls_configured && !clearClientTLS && (
                      <span className="rounded-full bg-emerald-200 px-2.5 py-0.5 font-medium text-ink ring-2 ring-inset ring-ink">mTLS active</span>
                    )}
                    {settings.tls.has_ca_cert && !clearCACert && (
                      <span className="rounded-full bg-stone-200 px-2.5 py-0.5 font-medium text-stone-700">Custom CA</span>
                    )}
                    {settings.tls.using_files && <span className="text-stone-500">from config.yaml files</span>}
                  </div>
                </div>

                {showTLS && (
                  <div className="mt-4 space-y-4 border-t border-stone-200 pt-4">
                    <p className="text-xs text-stone-600">
                      Requires an <code className="font-mono">https://</code> gateway URL. Server certificate and hostname verification always stay enabled.
                      Provide a PEM CA certificate for private CAs, and pair a client certificate with its unencrypted PEM private key for mTLS.
                      Private keys are encrypted at rest and never returned by the API.
                    </p>

                    <PEMField
                      id="ai-ca-cert"
                      label="Private CA certificate (PEM)"
                      accept=".pem,.crt,.cer"
                      rows={3}
                      value={caCertPEM}
                      placeholder={settings.tls.has_ca_cert && !clearCACert ? 'Leave blank to keep saved CA certificate' : '-----BEGIN CERTIFICATE-----\n...\n-----END CERTIFICATE-----'}
                      savedNote={caSavedNote}
                      canManage={settings.can_manage}
                      disabled={busy}
                      clearLabel={settings.can_manage && settings.source === 'ui' && settings.tls.has_ca_cert ? (clearCACert ? 'Keep saved CA' : 'Clear CA') : undefined}
                      onChange={v => { setCACertPEM(v); setClearCACert(false); }}
                      onToggleClear={() => { setCACertPEM(''); setClearCACert(!clearCACert); }}
                    />

                    <div className="grid gap-4 md:grid-cols-2">
                      <PEMField
                        id="ai-client-cert"
                        label="Client certificate (PEM)"
                        accept=".pem,.crt,.cer"
                        rows={4}
                        value={clientCertPEM}
                        placeholder={settings.tls.has_client_cert && !clearClientTLS ? 'Leave blank to keep saved client certificate' : '-----BEGIN CERTIFICATE-----\n...\n-----END CERTIFICATE-----'}
                        savedNote={clientSavedNote}
                        canManage={settings.can_manage}
                        disabled={busy}
                        onChange={v => { setClientCertPEM(v); setClearClientTLS(false); }}
                      />
                      <PEMField
                        id="ai-client-key"
                        label="Client private key (PEM)"
                        accept=".pem,.key"
                        rows={4}
                        value={clientKeyPEM}
                        placeholder={settings.tls.has_client_key && !clearClientTLS ? 'Leave blank to keep saved private key' : '-----BEGIN PRIVATE KEY-----\n...\n-----END PRIVATE KEY-----'}
                        savedNote={settings.tls.has_client_key && !clearClientTLS ? 'Private key saved (encrypted; write-only)' : undefined}
                        savedTone="emerald"
                        canManage={settings.can_manage}
                        disabled={busy}
                        clearLabel={settings.can_manage && settings.source === 'ui' && settings.tls.mtls_configured ? (clearClientTLS ? 'Keep mTLS pair' : 'Clear mTLS') : undefined}
                        onChange={v => { setClientKeyPEM(v); setClearClientTLS(false); }}
                        onToggleClear={() => { setClientCertPEM(''); setClientKeyPEM(''); setClearClientTLS(!clearClientTLS); }}
                      />
                    </div>
                  </div>
                )}
              </div>
              </>)}

              {settings.can_manage && (
                <div className="flex flex-wrap items-center gap-3 pt-1">
                  <button
                    type="submit"
                    disabled={busy || testing}
                    className="rounded-lg bg-pitch px-4 py-2.5 font-extrabold text-ink disabled:opacity-50 border-[2.5px] border-ink shadow-sm press"
                  >
                    {busy ? 'Saving…' : 'Save AI settings'}
                  </button>
                  <button
                    type="button"
                    disabled={busy || testing || (!baseURL.trim() && !settings.base_url)}
                    onClick={handleTestConnection}
                    className="rounded-lg border-2 border-ink bg-white px-4 py-2.5 font-extrabold text-ink hover:bg-stone-50 disabled:opacity-50 shadow-sm press"
                  >
                    {testing ? 'Testing…' : 'Test connection'}
                  </button>
                  {settings.source === 'ui' && (
                    <button
                      type="button"
                      disabled={busy || testing}
                      onClick={handleReset}
                      className="inline-flex items-center gap-1.5 rounded-lg border-2 border-ink px-4 py-2.5 font-extrabold text-ink hover:bg-stone-50 disabled:opacity-50 shadow-sm press"
                    >
                      <RotateCcw className="h-3.5 w-3.5" />
                      {hasCloudDefault ? 'Use Threadify Cloud default' : 'Use config default'}
                    </button>
                  )}
                </div>
              )}
            </form>

            <div className="border-t border-stone-100 pt-4 text-xs text-stone-500">
              Deployment default:{' '}
              {settings.config_default.configured ? (
                <span>
                  <code className="font-mono text-stone-700">{settings.config_default.base_url}</code>
                  {' '}({settings.config_default.model || 'no model'} ·{' '}
                  {settings.config_default.auth === 'threadify_license' ? 'Threadify Cloud' : 'custom'}
                  {settings.config_default.mtls_configured ? ' · mTLS' : ''})
                </span>
              ) : (
                <span>Not set (custom BYOM required)</span>
              )}
            </div>
          </>
        )}
      </section>
    </div>
  );
}
