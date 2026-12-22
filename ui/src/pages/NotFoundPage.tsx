import { Link } from 'react-router-dom';
import { Compass, Home, GitBranch } from 'lucide-react';
import { PageHeader } from '@/components/ui/primitives';

export default function NotFoundPage() {
  return (
    <div className="px-6 sm:px-8 py-10 max-w-3xl w-full mx-auto space-y-6 animate-rise">
      <PageHeader
        eyebrow="NAVIGATION / 404"
        title="Page not found"
        description="The address you opened does not match any operator view in this workspace."
        icon={<Compass size={22} className="text-primary" />}
      />
      <div className="editorial-card-static p-6 space-y-4">
        <p className="text-sm text-muted-foreground leading-relaxed">
          Check the URL for typos, or return to one of the main workspace views below.
        </p>
        <div className="flex flex-wrap items-center gap-3">
          <Link
            to="/"
            className="btn-primary inline-flex items-center gap-1.5 h-9 px-4 rounded-md bg-primary text-primary-foreground text-xs font-medium hover:bg-primary-hover transition-all"
          >
            <Home size={14} /> Go to Dashboard
          </Link>
          <Link
            to="/workflows"
            className="inline-flex items-center gap-1.5 h-9 px-4 rounded-md border border-border-strong bg-card text-xs font-medium text-foreground hover:bg-secondary transition-colors"
          >
            <GitBranch size={14} /> Browse Workflows
          </Link>
        </div>
      </div>
    </div>
  );
}

