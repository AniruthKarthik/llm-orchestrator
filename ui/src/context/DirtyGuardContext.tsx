import { createContext, useCallback, useContext, useRef, useState, type ReactNode } from 'react';
import { useBlocker } from 'react-router-dom';
import * as Dialog from '@radix-ui/react-dialog';
import { AlertTriangle, Loader2, X } from 'lucide-react';

export interface DirtyGuardRegistration {
  isDirty: () => boolean;
  save: () => Promise<boolean>;
  discard?: () => void;
  title?: string;
  description?: string;
}

interface DirtyGuardContextValue {
  registerGuard: (guard: DirtyGuardRegistration | null) => void;
  confirmLeave: (onProceed: () => void) => void;
}

const DirtyGuardContext = createContext<DirtyGuardContextValue>({
  registerGuard: () => {},
  confirmLeave: (onProceed) => onProceed(),
});

export function DirtyGuardProvider({ children }: { children: ReactNode }) {
  const guardRef = useRef<DirtyGuardRegistration | null>(null);
  const [pendingPrompt, setPendingPrompt] = useState<{
    action: () => void;
    title: string;
    description: string;
  } | null>(null);
  const [saving, setSaving] = useState(false);
  const [saveError, setSaveError] = useState('');

  // Block ALL router navigation (including browser Back/Forward & inline <Link>s) when dirty (UI-01)
  const blocker = useBlocker(({ currentLocation, nextLocation }) => {
    const guard = guardRef.current;
    if (!guard || !guard.isDirty()) return false;
    return currentLocation.pathname !== nextLocation.pathname || currentLocation.search !== nextLocation.search;
  });

  const registerGuard = useCallback((guard: DirtyGuardRegistration | null) => {
    guardRef.current = guard;
  }, []);

  const confirmLeave = useCallback((onProceed: () => void) => {
    const guard = guardRef.current;
    if (!guard || !guard.isDirty()) {
      onProceed();
      return;
    }
    setSaveError('');
    setPendingPrompt({
      action: onProceed,
      title: guard.title ?? 'Unsaved changes',
      description: guard.description ?? 'You have unsaved edits to this workflow. Save before leaving, discard them, or stay on this page.',
    });
  }, []);

  const isRouterBlocked = blocker.state === 'blocked';
  const open = pendingPrompt !== null || isRouterBlocked;
  const dialogTitle = pendingPrompt?.title ?? 'Unsaved changes';
  const dialogDescription = pendingPrompt?.description ?? 'You have unsaved edits to this workflow. Save before leaving, discard them, or stay on this page.';

  const handleStay = () => {
    if (saving) return;
    setSaveError('');
    setPendingPrompt(null);
    if (blocker.state === 'blocked') blocker.reset();
  };

  const handleDiscard = () => {
    if (saving) return;
    const action = pendingPrompt?.action;
    guardRef.current?.discard?.();
    setSaveError('');
    setPendingPrompt(null);
    if (blocker.state === 'blocked') {
      blocker.proceed();
    } else {
      action?.();
    }
  };

  const handleSaveAndLeave = async () => {
    const guard = guardRef.current;
    if (!guard) return;
    const action = pendingPrompt?.action;
    setSaving(true);
    setSaveError('');
    try {
      const ok = await guard.save();
      if (ok) {
        setPendingPrompt(null);
        if (blocker.state === 'blocked') {
          blocker.proceed();
        } else {
          action?.();
        }
      } else {
        setSaveError('Could not save changes. Fix the error and try again, or discard your edits.');
      }
    } catch (err) {
      setSaveError(err instanceof Error ? err.message : 'Could not save changes.');
    } finally {
      setSaving(false);
    }
  };

  return (
    <DirtyGuardContext.Provider value={{ registerGuard, confirmLeave }}>
      {children}
      <Dialog.Root open={open} onOpenChange={(next) => { if (!next) handleStay(); }}>
        <Dialog.Portal>
          <Dialog.Overlay className="fixed inset-0 z-[130] bg-black/45 backdrop-blur-[2px]" />
          <Dialog.Content className="fixed left-1/2 top-1/2 z-[131] w-[calc(100%-2rem)] max-w-md -translate-x-1/2 -translate-y-1/2 rounded-md border border-border-strong bg-popover shadow-[var(--shadow-elevated)] overflow-hidden focus:outline-none">
            <div className="h-[3px] w-full bg-gold" />
            <div className="p-6 space-y-4">
              <div className="flex items-start justify-between gap-3">
                <div className="flex items-start gap-3">
                  <span className="w-8 h-8 rounded-sm border bg-warning-bg border-warning-border text-warning-text flex items-center justify-center shrink-0 mt-0.5">
                    <AlertTriangle size={15} />
                  </span>
                  <div className="space-y-1">
                    <Dialog.Title className="font-display text-xl font-medium text-foreground leading-tight">
                      {dialogTitle}
                    </Dialog.Title>
                    <Dialog.Description className="text-xs text-muted-foreground leading-relaxed">
                      {dialogDescription}
                    </Dialog.Description>
                  </div>
                </div>
                <Dialog.Close
                  aria-label="Stay on page"
                  disabled={saving}
                  className="p-1 rounded-sm text-muted-foreground hover:text-foreground hover:bg-secondary transition-colors"
                >
                  <X size={15} />
                </Dialog.Close>
              </div>
              {saveError && (
                <div role="alert" className="rounded-md border border-danger-border bg-danger-bg px-3 py-2 text-xs text-danger-text">
                  {saveError}
                </div>
              )}
              <div className="flex flex-wrap justify-end gap-2 pt-3 border-t border-border">
                <button
                  type="button"
                  onClick={handleStay}
                  disabled={saving}
                  className="h-8 px-3 rounded-md border border-border-strong bg-card text-xs font-medium text-foreground hover:bg-secondary transition-colors disabled:opacity-50"
                >
                  Stay
                </button>
                <button
                  type="button"
                  onClick={handleDiscard}
                  disabled={saving}
                  className="h-8 px-3 rounded-md border border-danger-border bg-danger-bg text-xs font-medium text-danger-text hover:opacity-90 transition-opacity disabled:opacity-50"
                >
                  Discard
                </button>
                <button
                  type="button"
                  onClick={() => void handleSaveAndLeave()}
                  disabled={saving}
                  className="btn-primary inline-flex items-center gap-1.5 h-8 px-3.5 rounded-md bg-primary text-primary-foreground text-xs font-medium hover:bg-primary-hover transition-all disabled:opacity-50"
                >
                  {saving && <Loader2 size={12} className="animate-spin" />}
                  Save and leave
                </button>
              </div>
            </div>
          </Dialog.Content>
        </Dialog.Portal>
      </Dialog.Root>
    </DirtyGuardContext.Provider>
  );
}

// eslint-disable-next-line react-refresh/only-export-components
export function useDirtyGuard() {
  return useContext(DirtyGuardContext);
}
