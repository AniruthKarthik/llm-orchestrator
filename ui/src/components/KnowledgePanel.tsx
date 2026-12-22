import { useState, useEffect, useCallback, type FormEvent } from 'react';
import { BookOpen, Search, Trash2, AlertTriangle } from 'lucide-react';
import { StatusBadge } from '@/components/ui/primitives';
import api from '@/api/client';

interface KnowledgeDoc {
  id: string;
  sourceType: string;
  sourceId: string;
  title: string;
  revision: string;
  status: string;
  connectorId?: string;
  allowedRoles?: string[];
  requiresReindex?: boolean;
  updatedAt: string;
}

interface KnowledgeHit {
  documentId: string;
  title: string;
  citation: string;
  snippet: string;
  score: number;
  stale?: boolean;
}

const field = 'w-full rounded-md border border-input bg-background px-3 py-2 text-sm text-foreground focus:outline-none focus:border-primary focus:ring-2 focus:ring-primary/20';

export function KnowledgePanel({ canManage }: { canManage: boolean }) {
  const [docs, setDocs] = useState<KnowledgeDoc[]>([]);
  const [query, setQuery] = useState('');
  const [hits, setHits] = useState<KnowledgeHit[] | null>(null);
  const [searchMsg, setSearchMsg] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');

  const load = useCallback(async () => {
    try {
      const { data } = await api.get<KnowledgeDoc[]>('/knowledge/documents');
      setDocs(Array.isArray(data) ? data : []);
    } catch (e: unknown) {
      setError(e instanceof Error ? e.message : 'Failed to load knowledge corpus');
    }
  }, []);

  useEffect(() => {
    queueMicrotask(() => void load());
  }, [load]);

  const search = async (e: FormEvent) => {
    e.preventDefault();
    if (!query.trim()) return;
    setBusy(true);
    setError('');
    try {
      const { data } = await api.post<{ evidence: boolean; hits: KnowledgeHit[]; message?: string }>('/knowledge/search', { query });
      setHits(data.hits);
      setSearchMsg(data.message || '');
    } catch (err: unknown) {
      setError(err instanceof Error ? err.message : 'Search failed');
    } finally {
      setBusy(false);
    }
  };

  const indexDoc = async (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault();
    const form = e.currentTarget;
    const fd = new FormData(form);
    setBusy(true);
    setError('');
    try {
      const roles = String(fd.get('allowedRoles') ?? '').split(',').map((s) => s.trim()).filter(Boolean);
      await api.post('/knowledge/documents', {
        sourceType: String(fd.get('sourceType') ?? 'manual'),
        sourceId: String(fd.get('sourceId') ?? '').trim(),
        title: String(fd.get('title') ?? '').trim(),
        revision: String(fd.get('revision') ?? '').trim(),
        connectorId: String(fd.get('connectorId') ?? '').trim(),
        allowedRoles: roles,
        text: String(fd.get('text') ?? ''),
      });
      form.reset();
      await load();
    } catch (err: unknown) {
      setError(err instanceof Error ? err.message : 'Indexing failed');
    } finally {
      setBusy(false);
    }
  };

  const setStatus = async (id: string, status: string) => {
    setBusy(true);
    setError('');
    try {
      await api.post(`/knowledge/documents/${encodeURIComponent(id)}/status`, { status });
      await load();
    } catch (err: unknown) {
      setError(err instanceof Error ? err.message : 'Status update failed');
    } finally {
      setBusy(false);
    }
  };

  const remove = async (id: string) => {
    setBusy(true);
    setError('');
    try {
      await api.delete(`/knowledge/documents/${encodeURIComponent(id)}`);
      await load();
    } catch (err: unknown) {
      setError(err instanceof Error ? err.message : 'Delete failed');
    } finally {
      setBusy(false);
    }
  };

  const reindexCount = docs.filter((d) => d.requiresReindex).length;

  return (
    <section className="editorial-card-static p-4 sm:p-6 space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <BookOpen size={18} />
          <h2 className="text-base font-semibold">Company Knowledge Corpus</h2>
        </div>
        {reindexCount > 0 && (
          <StatusBadge tone="warning">{reindexCount} require re-index</StatusBadge>
        )}
      </div>
      {error && <p className="text-sm text-destructive" role="alert">{error}</p>}

      {reindexCount > 0 && (
        <div role="note" className="rounded-md border border-warning-border bg-warning-bg px-3.5 py-2.5 text-xs text-warning-text flex items-start gap-2">
          <AlertTriangle size={14} className="shrink-0 mt-0.5" />
          <span>
            Legacy documents missing verified source provenance are excluded from current retrieval. Re-index each flagged document from its authorized source below to restore search access.
          </span>
        </div>
      )}

      <form onSubmit={search} className="flex flex-wrap sm:flex-nowrap gap-2">
        <label htmlFor="knowledge-search-input" className="sr-only">Search authorized knowledge</label>
        <input
          id="knowledge-search-input"
          value={query}
          onChange={(e) => setQuery(e.target.value)}
          placeholder="Search authorized knowledge..."
          className={`${field} flex-1 min-w-[180px]`}
        />
        <button type="submit" disabled={busy} className="inline-flex items-center gap-1 rounded-md border border-border px-3 py-2 text-sm hover:bg-secondary shrink-0">
          <Search size={14} /> Search
        </button>
      </form>
      {hits !== null && (
        <div className="rounded-md border border-border p-3 space-y-2 text-xs">
          {hits.length === 0 ? (
            <p className="text-muted-foreground">{searchMsg || 'No authorized evidence found.'}</p>
          ) : hits.map((h) => (
            <div key={h.citation} className="space-y-0.5">
              <div className="font-medium">{h.title || h.documentId} <span className="text-muted-foreground">{h.citation}</span> {h.stale && <span className="text-warning-text">(stale)</span>}</div>
              <p className="text-muted-foreground">{h.snippet}</p>
            </div>
          ))}
        </div>
      )}

      <div className="space-y-2 text-sm">
        {docs.length === 0 ? (
          <p className="text-muted-foreground">No indexed documents yet.</p>
        ) : docs.map((d) => (
          <div
            key={d.id}
            className={`rounded-md border p-3 flex flex-wrap items-center justify-between gap-2 ${d.requiresReindex ? 'border-warning-border bg-warning-bg/35' : 'border-border'}`}
          >
            <div className="space-y-1 min-w-0">
              <div className="flex flex-wrap items-center gap-2">
                <span className="font-medium">{d.title || d.sourceId}</span>
                <span className="text-xs px-2 py-0.5 rounded bg-secondary">{d.sourceType}</span>
                <span className="text-xs text-muted-foreground">rev {d.revision} · {d.status}</span>
                {d.requiresReindex && <StatusBadge tone="warning">Re-index required</StatusBadge>}
              </div>
              {d.requiresReindex && (
                <p className="text-xs text-warning-text">
                  Excluded from search until re-indexed from source <span className="font-mono">{d.sourceType}:{d.sourceId}</span>.
                </p>
              )}
            </div>
            {canManage && (
              <div className="flex items-center gap-2 text-xs">
                <button type="button" disabled={busy} onClick={() => void setStatus(d.id, d.status === 'ACTIVE' ? 'STALE' : 'ACTIVE')} className="rounded border border-border px-2 py-1 hover:bg-secondary">
                  Mark {d.status === 'ACTIVE' ? 'stale' : 'active'}
                </button>
                <button type="button" disabled={busy} onClick={() => void setStatus(d.id, 'REVOKED')} className="rounded border border-border px-2 py-1 hover:bg-secondary">
                  Revoke
                </button>
                <button type="button" aria-label={`Delete knowledge document ${d.title || d.sourceId}`} disabled={busy} onClick={() => void remove(d.id)} className="rounded border border-border px-2 py-1 text-destructive hover:bg-danger-bg">
                  <Trash2 size={12} />
                </button>
              </div>
            )}
          </div>
        ))}
      </div>

      {canManage && (
        <form onSubmit={indexDoc} className="grid grid-cols-1 md:grid-cols-2 gap-3 pt-3 border-t border-border">
          <label className="block space-y-1 text-xs">
            <span className="font-medium text-foreground">Source type</span>
            <select name="sourceType" defaultValue="manual" className={field}>
              <option value="drive">Google Drive</option>
              <option value="docs">Google Docs</option>
              <option value="sheets">Google Sheets</option>
              <option value="artifact">Workflow Artifact</option>
              <option value="file">Uploaded File</option>
              <option value="manual">Manual Note</option>
            </select>
          </label>
          <label className="block space-y-1 text-xs">
            <span className="font-medium text-foreground">Source ID</span>
            <input name="sourceId" required placeholder="e.g. handbook-v2" className={field} />
          </label>
          <label className="block space-y-1 text-xs">
            <span className="font-medium text-foreground">Title</span>
            <input name="title" placeholder="Document title" className={field} />
          </label>
          <label className="block space-y-1 text-xs">
            <span className="font-medium text-foreground">Revision (optional)</span>
            <input name="revision" placeholder="e.g. 2026-12" className={field} />
          </label>
          <label className="block space-y-1 text-xs">
            <span className="font-medium text-foreground">Connector grant ID (optional)</span>
            <input name="connectorId" placeholder="For live revocation checks" className={field} />
          </label>
          <label className="block space-y-1 text-xs">
            <span className="font-medium text-foreground">Allowed roles (optional)</span>
            <input name="allowedRoles" placeholder="Comma separated roles" className={field} />
          </label>
          <label className="block space-y-1 text-xs md:col-span-2">
            <span className="font-medium text-foreground">Document text</span>
            <textarea name="text" required rows={3} placeholder="Document text to index..." className={field} />
          </label>
          <div className="md:col-span-2">
            <button type="submit" disabled={busy} className="rounded-md bg-primary px-4 py-2 text-sm font-medium text-primary-foreground hover:opacity-90">
              Index document
            </button>
          </div>
        </form>
      )}
    </section>
  );
}
