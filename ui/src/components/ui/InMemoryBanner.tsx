import { useState } from 'react';
import { AlertTriangle, X } from 'lucide-react';

const DISMISS_KEY = 'orch:in-memory-banner-dismissed';

export function InMemoryBanner() {
  const [dismissed, setDismissed] = useState(() => {
    try {
      return window.sessionStorage.getItem(DISMISS_KEY) === '1';
    } catch {
      return false;
    }
  });
  if (dismissed) return null;

  const dismiss = () => {
    setDismissed(true);
    try {
      window.sessionStorage.setItem(DISMISS_KEY, '1');
    } catch {
      // ignore storage restrictions
    }
  };

  return (
    <div
      role="alert"
      className="flex items-center gap-2.5 px-5 py-2 border-b border-warning-border text-xs font-medium text-warning-text shrink-0"
      style={{
        background:
          'repeating-linear-gradient(-45deg, var(--warning-bg), var(--warning-bg) 10px, color-mix(in srgb, var(--warning-border) 18%, var(--warning-bg)) 10px, color-mix(in srgb, var(--warning-border) 18%, var(--warning-bg)) 20px)',
      }}
    >
      <span className="w-5 h-5 rounded-sm bg-card/80 border border-warning-border flex items-center justify-center shrink-0">
        <AlertTriangle size={12} />
      </span>
      <span className="flex-1 leading-snug">
        <strong className="font-semibold">In-memory storage mode</strong> — data resets when the server restarts. Set{' '}
        <code className="rounded-sm bg-card/90 border border-warning-border px-1.5 py-0.5 font-mono text-[10.5px] shadow-xs">
          DATABASE_URL
        </code>{' '}
        to persist workflows, runs, and files.
      </span>
      <button
        type="button"
        onClick={dismiss}
        className="opacity-70 hover:opacity-100 p-1 rounded-sm hover:bg-card/60 transition-all"
        aria-label="Dismiss"
      >
        <X size={13} />
      </button>
    </div>
  );
}
