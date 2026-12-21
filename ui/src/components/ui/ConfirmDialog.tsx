import * as Dialog from '@radix-ui/react-dialog';
import { AlertTriangle, X } from 'lucide-react';
import { cn } from '@/lib/utils';

export function ConfirmDialog({
  open,
  title,
  description,
  confirmLabel = 'Confirm',
  cancelLabel = 'Cancel',
  tone = 'danger',
  onConfirm,
  onOpenChange,
}: {
  open: boolean;
  title: string;
  description: string;
  confirmLabel?: string;
  cancelLabel?: string;
  tone?: 'danger' | 'primary';
  onConfirm: () => void;
  onOpenChange: (open: boolean) => void;
}) {
  return (
    <Dialog.Root open={open} onOpenChange={onOpenChange}>
      <Dialog.Portal>
        <Dialog.Overlay className="fixed inset-0 z-[120] bg-black/45 backdrop-blur-[2px]" />
        <Dialog.Content className="fixed left-1/2 top-1/2 z-[121] w-[calc(100%-2rem)] max-w-md -translate-x-1/2 -translate-y-1/2 rounded-md border border-border-strong bg-popover shadow-[var(--shadow-elevated)] overflow-hidden focus:outline-none">
          <div
            className={cn(
              'h-[3px] w-full',
              tone === 'danger'
                ? 'bg-danger-text'
                : 'bg-gradient-to-r from-primary via-gold to-primary'
            )}
          />
          <div className="p-6 space-y-4">
            <div className="flex items-start justify-between gap-3">
              <div className="flex items-start gap-3">
                <span
                  className={cn(
                    'w-8 h-8 rounded-sm border flex items-center justify-center shrink-0 mt-0.5',
                    tone === 'danger'
                      ? 'bg-danger-bg border-danger-border text-danger-text'
                      : 'bg-accent border-primary/25 text-primary'
                  )}
                >
                  <AlertTriangle size={15} />
                </span>
                <div className="space-y-1">
                  <Dialog.Title className="font-display text-xl font-medium text-foreground leading-tight">
                    {title}
                  </Dialog.Title>
                  <Dialog.Description className="text-xs text-muted-foreground leading-relaxed">
                    {description}
                  </Dialog.Description>
                </div>
              </div>
              <Dialog.Close
                aria-label="Close dialog"
                className="p-1 rounded-sm text-muted-foreground hover:text-foreground hover:bg-secondary transition-colors"
              >
                <X size={15} />
              </Dialog.Close>
            </div>
            <div className="flex justify-end gap-2 pt-3 border-t border-border">
              <Dialog.Close className="h-8 px-3.5 rounded-md border border-border-strong bg-card text-xs font-medium text-foreground hover:bg-secondary transition-colors">
                {cancelLabel}
              </Dialog.Close>
              <button
                type="button"
                onClick={() => {
                  onOpenChange(false);
                  onConfirm();
                }}
                className={cn(
                  'h-8 px-3.5 rounded-md text-xs font-medium transition-all',
                  tone === 'danger'
                    ? 'bg-destructive text-destructive-foreground hover:opacity-90'
                    : 'btn-primary bg-primary text-primary-foreground hover:bg-primary-hover'
                )}
              >
                {confirmLabel}
              </button>
            </div>
          </div>
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  );
}

