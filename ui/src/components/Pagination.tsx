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
    <nav aria-label="Pagination" className="flex justify-end gap-2 border-t border-border p-3 text-xs">
      <button className="rounded border px-3 py-1 disabled:opacity-50" disabled={isLoading || !hasPrevious} onClick={previous}>Previous</button>
      <button className="rounded border px-3 py-1 disabled:opacity-50" disabled={isLoading || !hasNext} onClick={next}>Next</button>
    </nav>
  );
}
