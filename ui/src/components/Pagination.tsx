interface PaginationProps {
  hasPrevious: boolean;
  hasNext: boolean;
  isLoading: boolean;
  previous: () => void;
  next: () => void;
}

export function Pagination({ hasPrevious, hasNext, isLoading, previous, next }: PaginationProps) {
  if (!hasPrevious && !hasNext) return null;
  return (
    <nav aria-label="Pagination" className="flex justify-end gap-2 border-t border-border bg-card px-4 py-2.5 text-xs">
      <button
        type="button"
        className="rounded-md border border-border bg-card px-3 py-1.5 font-medium text-foreground hover:bg-secondary transition-colors disabled:opacity-40"
        disabled={isLoading || !hasPrevious}
        onClick={previous}
      >
        Previous
      </button>
      <button
        type="button"
        className="rounded-md border border-border bg-card px-3 py-1.5 font-medium text-foreground hover:bg-secondary transition-colors disabled:opacity-40"
        disabled={isLoading || !hasNext}
        onClick={next}
      >
        Next
      </button>
    </nav>
  );
}
