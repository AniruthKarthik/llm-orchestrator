import React from 'react';
import { AlertTriangle, RefreshCw } from 'lucide-react';

interface Props {
  children: React.ReactNode;
  fallbackTitle?: string;
}

interface State {
  hasError: boolean;
  error: Error | null;
}

export class ErrorBoundary extends React.Component<Props, State> {
  constructor(props: Props) {
    super(props);
    this.state = { hasError: false, error: null };
  }

  static getDerivedStateFromError(error: Error): State {
    return { hasError: true, error };
  }

  componentDidCatch(error: Error, info: React.ErrorInfo) {
    console.error('[ErrorBoundary] Uncaught error:', error, info.componentStack);
  }

  render() {
    if (!this.state.hasError) return this.props.children;

    return (
      <div className="min-h-[60vh] flex items-center justify-center p-8">
        <div className="max-w-lg w-full bg-card border border-danger-border rounded-xl shadow-sm p-8 text-center space-y-4">
          <div className="w-12 h-12 bg-danger-bg border border-danger-border rounded-xl flex items-center justify-center mx-auto">
            <AlertTriangle className="text-danger-text" size={24} />
          </div>
          <div>
            <h2 className="text-lg font-semibold text-foreground mb-1">
              {this.props.fallbackTitle ?? 'Something went wrong'}
            </h2>
            <p className="text-sm text-muted-foreground">
              An unexpected error occurred in this view. Try reloading the page or navigating elsewhere.
            </p>
          </div>
          {this.state.error && (
            <pre className="text-left text-[11px] font-mono bg-console-bg text-console-fg p-3 rounded-lg border border-console-border overflow-auto max-h-32">
              {this.state.error.message}
            </pre>
          )}
          <button
            type="button"
            onClick={() => window.location.reload()}
            className="inline-flex items-center gap-2 px-4 py-2 bg-primary text-primary-foreground rounded-md text-sm font-medium hover:bg-primary-hover transition-colors"
          >
            <RefreshCw size={14} />
            Reload Page
          </button>
        </div>
      </div>
    );
  }
}
