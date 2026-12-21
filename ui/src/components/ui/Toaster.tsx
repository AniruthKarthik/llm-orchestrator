import React, { useEffect, useState } from 'react';
import { Link } from 'react-router-dom';
import { useToastStore, type ToastType } from '@/store/useToastStore';
import { CheckCircle2, XCircle, Info, AlertTriangle, X, ArrowRight } from 'lucide-react';
import { cn } from '@/lib/utils';

const icons: Record<ToastType, React.ReactNode> = {
  success: <CheckCircle2 size={16} />,
  error: <XCircle size={16} />,
  info: <Info size={16} />,
  warning: <AlertTriangle size={16} />,
};

const toastClasses: Record<ToastType, string> = {
  success: 'bg-success-bg border-success-border text-success-text',
  error: 'bg-danger-bg border-danger-border text-danger-text',
  info: 'bg-info-bg border-info-border text-info-text',
  warning: 'bg-warning-bg border-warning-border text-warning-text',
};

function ToastItem({ toast }: { toast: ReturnType<typeof useToastStore.getState>['toasts'][number] }) {
  const { remove } = useToastStore();
  const [visible, setVisible] = useState(false);

  useEffect(() => {
    const t = requestAnimationFrame(() => setVisible(true));
    return () => cancelAnimationFrame(t);
  }, []);

  return (
    <div
      role="alert"
      aria-live="assertive"
      className={cn(
        'pointer-events-auto flex items-start gap-2.5 px-3.5 py-2.5 rounded-lg border shadow-lg min-w-[280px] max-w-[380px] transition-all duration-200 backdrop-blur-sm',
        toastClasses[toast.type],
        visible ? 'opacity-100 translate-x-0' : 'opacity-0 translate-x-4'
      )}
    >
      <span className="shrink-0 mt-0.5">{icons[toast.type]}</span>
      <div className="flex-1 min-w-0 space-y-1">
        <span className="block text-[13px] font-medium leading-snug break-words">
          {toast.message}
        </span>
        {toast.action && (
          <Link
            to={toast.action.to}
            onClick={() => remove(toast.id)}
            className="inline-flex items-center gap-1 font-mono text-[10px] uppercase tracking-wider font-semibold underline hover:opacity-80"
          >
            {toast.action.label} <ArrowRight size={10} />
          </Link>
        )}
      </div>
      <button
        type="button"
        onClick={() => remove(toast.id)}
        className="opacity-70 hover:opacity-100 p-0.5 rounded shrink-0 transition-opacity"
        aria-label="Dismiss"
      >
        <X size={14} />
      </button>
    </div>
  );
}

export function Toaster() {
  const { toasts } = useToastStore();

  if (toasts.length === 0) return null;

  return (
    <div className="fixed bottom-5 right-5 z-[9999] flex flex-col gap-2 pointer-events-none">
      {toasts.map((toast) => (
        <ToastItem key={toast.id} toast={toast} />
      ))}
    </div>
  );
}
