import { create } from 'zustand';

export type ToastType = 'success' | 'error' | 'info' | 'warning';

export interface ToastAction {
  label: string;
  to: string;
}

export interface Toast {
  id: string;
  type: ToastType;
  message: string;
  duration?: number; // ms, default 4000
  action?: ToastAction;
}

interface ToastState {
  toasts: Toast[];
  add: (toast: Omit<Toast, 'id'>) => void;
  remove: (id: string) => void;
}

export const useToastStore = create<ToastState>((set) => ({
  toasts: [],
  add: (toast) => {
    const id = `toast-${Date.now()}-${Math.random().toString(36).slice(2, 7)}`;
    set((s) => ({ toasts: [...s.toasts, { ...toast, id }] }));
    // Auto-dismiss
    setTimeout(() => {
      set((s) => ({ toasts: s.toasts.filter((t) => t.id !== id) }));
    }, toast.duration ?? 4000);
  },
  remove: (id) => set((s) => ({ toasts: s.toasts.filter((t) => t.id !== id) })),
}));

// Convenience helpers
export const toast = {
  success: (message: string, action?: ToastAction) => useToastStore.getState().add({ type: 'success', message, action }),
  error: (message: string, action?: ToastAction) => useToastStore.getState().add({ type: 'error', message, duration: 7000, action }),
  info: (message: string, action?: ToastAction) => useToastStore.getState().add({ type: 'info', message, action }),
  warning: (message: string, action?: ToastAction) => useToastStore.getState().add({ type: 'warning', message, duration: 6000, action }),
};
