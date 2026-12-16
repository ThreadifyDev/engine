import { useEffect, useState } from 'react';
import { Check, Copy, AlertCircle } from 'lucide-react';

type CopyButtonProps = {
  text: string;
  label: string;
  dark?: boolean;
  compact?: boolean;
  disabled?: boolean;
  role?: 'menuitem';
  onCopyResult?: (success: boolean) => void;
};

export default function CopyButton({ text, label, dark, compact, disabled, role, onCopyResult }: CopyButtonProps) {
  const [status, setStatus] = useState<'idle' | 'copied' | 'failed'>('idle');
  const feedback = status === 'copied' ? 'Copied' : status === 'failed' ? 'Copy failed' : '';
  const Icon = status === 'copied' ? Check : status === 'failed' ? AlertCircle : Copy;

  useEffect(() => {
    setStatus('idle');
  }, [text]);

  useEffect(() => {
    if (status === 'idle') return;
    const timer = window.setTimeout(() => setStatus('idle'), 2000);
    return () => window.clearTimeout(timer);
  }, [status]);

  const copy = async () => {
    try {
      await navigator.clipboard.writeText(text);
    } catch {
      setStatus('failed');
      onCopyResult?.(false);
      return;
    }
    setStatus('copied');
    onCopyResult?.(true);
  };

  const color = {
    idle: dark ? 'text-stone-300 hover:text-white' : 'text-stone-600 hover:text-ink',
    copied: dark ? 'text-emerald-400' : 'text-emerald-700',
    failed: dark ? 'text-red-300' : 'text-red-700',
  }[status];

  return (
    <button
      type="button"
      role={role}
      onClick={copy}
      disabled={disabled}
      aria-label={label}
      title={feedback || label}
      className={`inline-flex shrink-0 items-center justify-center rounded-md transition-colors disabled:cursor-not-allowed disabled:opacity-50 focus-visible:outline focus-visible:outline-2 focus-visible:outline-current ${
        compact ? 'h-7 w-7' : 'h-9 w-9'
      } ${dark ? 'hover:bg-white/10' : 'hover:bg-stone-200'} ${color}`}
    >
      <Icon aria-hidden="true" size={compact ? 14 : 16} />
      <span className="sr-only" role="status">{feedback}</span>
    </button>
  );
}
