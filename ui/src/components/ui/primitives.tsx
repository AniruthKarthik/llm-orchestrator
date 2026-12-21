import type { ReactNode } from 'react';
import { AlertCircle } from 'lucide-react';
import { cn } from '@/lib/utils';
import { statusTone, toneClasses, type StatusTone } from '@/lib/status';

export function StatusBadge({
  status,
  tone,
  children,
  className,
}: {
  status?: string;
  tone?: StatusTone;
  children?: ReactNode;
  className?: string;
}) {
  const resolved = tone ?? statusTone(status);
  const s = (status || '').toUpperCase();
  const isLive = ['RUNNING', 'IN_PROGRESS'].includes(s);
  const dotClass =
    resolved === 'success' ? 'bg-success-text'
    : resolved === 'info' ? 'bg-info-text'
    : resolved === 'warning' ? 'bg-warning-text'
    : resolved === 'danger' ? 'bg-danger-text'
    : 'bg-neutral-text';

  return (
    <span
      className={cn(
        'inline-flex items-center gap-1.5 rounded-sm border px-2 py-0.5 font-mono text-[10px] font-medium uppercase tracking-[0.07em] whitespace-nowrap shadow-[inset_0_1px_0_rgba(255,255,255,0.28)]',
        toneClasses[resolved],
        className
      )}
    >
      <span
        aria-hidden="true"
        className={cn('w-1.5 h-1.5 rounded-full shrink-0', dotClass, isLive && 'animate-pulse')}
      />
      {children ?? (status || 'UNKNOWN')}
    </span>
  );
}

export function PageHeader({
  eyebrow,
  title,
  description,
  icon,
  actions,
}: {
  eyebrow?: string;
  title: string;
  description?: string;
  icon?: ReactNode;
  actions?: ReactNode;
}) {
  return (
    <div className="relative flex flex-col sm:flex-row sm:items-end justify-between gap-4 pb-5 border-b border-border">
      <span
        aria-hidden="true"
        className="absolute bottom-[-1px] left-0 h-[2px] w-24 bg-gradient-to-r from-primary via-primary to-gold"
      />
      <div className="min-w-0 space-y-1.5">
        {eyebrow && (
          <div className="inline-flex items-center gap-2 font-mono text-[10px] font-medium uppercase tracking-[0.16em] text-muted-foreground">
            <span aria-hidden="true" className="w-3.5 h-px bg-gold inline-block" />
            {eyebrow}
          </div>
        )}
        <h1 className="font-display text-[30px] sm:text-[34px] font-medium leading-[1.08] tracking-[-0.025em] text-foreground flex items-center gap-2.5">
          {icon}
          <span>{title}</span>
        </h1>
        {description && (
          <p className="text-[13px] text-muted-foreground max-w-2xl leading-relaxed pt-0.5">
            {description}
          </p>
        )}
      </div>
      {actions && (
        <div className="flex flex-wrap items-center gap-2 shrink-0 pb-0.5">{actions}</div>
      )}
    </div>
  );
}

export function ErrorAlert({
  title,
  message,
  onRetry,
}: {
  title?: string;
  message: string;
  onRetry?: () => void;
}) {
  return (
    <div
      role="alert"
      className="rounded-md border border-danger-border bg-danger-bg px-4 py-3 text-danger-text text-xs flex items-start gap-2.5"
    >
      <AlertCircle size={15} className="shrink-0 mt-0.5" />
      <div className="flex-1 min-w-0">
        {title && <div className="font-semibold text-sm mb-0.5">{title}</div>}
        <p className="break-words">{message}</p>
        {onRetry && (
          <button
            type="button"
            onClick={onRetry}
            className="mt-2 font-mono text-[11px] uppercase tracking-wider font-semibold underline hover:opacity-80"
          >
            Retry →
          </button>
        )}
      </div>
    </div>
  );
}

export function EmptyState({
  icon,
  title,
  description,
  action,
}: {
  icon: ReactNode;
  title: string;
  description?: string;
  action?: ReactNode;
}) {
  return (
    <div className="py-16 px-6 text-center flex flex-col items-center justify-center gap-2.5">
      <div className="w-11 h-11 rounded-md border border-border-strong bg-secondary flex items-center justify-center text-muted-foreground mb-1">
        {icon}
      </div>
      <h3 className="font-display text-lg font-medium text-foreground">{title}</h3>
      {description && (
        <p className="text-xs text-muted-foreground max-w-sm leading-relaxed">{description}</p>
      )}
      {action && <div className="mt-2">{action}</div>}
    </div>
  );
}
