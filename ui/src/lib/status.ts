export type StatusTone = 'success' | 'info' | 'warning' | 'danger' | 'neutral';

export function statusTone(status?: string): StatusTone {
  const s = (status || '').toUpperCase();
  if (['COMPLETED', 'CONNECTED', 'VERIFIED', 'PUBLISHED', 'ACTIVE', 'APPROVED', 'OK', 'DECIDED'].includes(s)) {
    return 'success';
  }
  if (['RUNNING', 'QUEUED', 'IN_PROGRESS', 'INFO'].includes(s)) {
    return 'info';
  }
  if (['WAITING_FOR_APPROVAL', 'PENDING', 'INSUFFICIENT_SCOPES', 'STALE', 'WARNING', 'PINNED', 'ABSTAIN', 'REVIEW'].includes(s)) {
    return 'warning';
  }
  if (['FAILED', 'ERROR', 'REVOKED', 'EXPIRED', 'DENIED', 'UNCERTAIN', 'CRITICAL', 'INVALIDATED', 'REJECTED', 'INTERRUPTED'].includes(s)) {
    return 'danger';
  }
  return 'neutral';
}

export const toneClasses: Record<StatusTone, string> = {
  success: 'bg-success-bg text-success-text border-success-border',
  info: 'bg-info-bg text-info-text border-info-border',
  warning: 'bg-warning-bg text-warning-text border-warning-border',
  danger: 'bg-danger-bg text-danger-text border-danger-border',
  neutral: 'bg-neutral-bg text-neutral-text border-neutral-border',
};
