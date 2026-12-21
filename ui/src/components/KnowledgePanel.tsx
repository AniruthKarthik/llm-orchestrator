import { useState, useEffect, useCallback, type FormEvent } from 'react';
import { BookOpen, Search, Trash2 } from 'lucide-react';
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

const field = 'rounded-md border border-border bg-background px-3 py-2 text-sm';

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
      setDocs(data);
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

  return (
    <section className="rounded-lg border border-border bg-card p-5 space-y-4">
      <div className="flex items-center gap-2">
        <BookOpen size={18} />
        <h2 className="text-base font-semibold">Company Knowledge Corpus</h2>
      </div>
      {error && <p className="text-sm text-destructive" role="alert">{error}</p>}

      <form onSubmit={search} className="flex gap-2">
        <input value={query} onChange={(e) => setQuery(e.target.value)} placeholder="Search authorized knowledge..." className={`${field} flex-1`} />
        <button type="submit" disabled={busy} className="inline-flex items-center gap-1 rounded-md border border-border px-3 py-2 text-sm">
          <Search size={14} /> Search
        </button>
      </form>
      {hits !== null && (
        <div className="rounded-md border border-border p-3 space-y-2 text-xs">
          {hits.length === 0 ? (
            <p className="text-muted-foreground">{searchMsg || 'No authorized evidence found.'}</p>
          ) : hits.map((h) => (
            <div key={h.citation} className="space-y-0.5">
              <div className="font-medium">{h.title || h.documentId} <span className="text-muted-foreground">{h.citation}</span> {h.stale && <span className="text-amber-600">(stale)</span>}</div>
              <p className="text-muted-foreground">{h.snippet}</p>
            </div>
          ))}
        </div>
      )}

      <div className="space-y-2 text-sm">
        {docs.length === 0 ? (
          <p className="text-muted-foreground">No indexed documents yet.</p>
        ) : docs.map((d) => (
          <div key={d.id} className="rounded-md border border-border p-3 flex flex-wrap items-center justify-between gap-2">
            <div>
              <span className="font-medium">{d.title || d.sourceId}</span>{' '}
              <span className="text-xs px-2 py-0.5 rounded bg-secondary">{d.sourceType}</span>{' '}
              <span className="text-xs text-muted-foreground">rev {d.revision} · {d.status}</span>
            </div>
            {canManage && (
              <div className="flex items-center gap-2 text-xs">
                <button type="button" disabled={busy} onClick={() => void setStatus(d.id, d.status === 'ACTIVE' ? 'STALE' : 'ACTIVE')} className="rounded border border-border px-2 py-1">
                  Mark {d.status === 'ACTIVE' ? 'stale' : 'active'}
                </button>
                <button type="button" disabled={busy} onClick={() => void setStatus(d.id, 'REVOKED')} className="rounded border border-border px-2 py-1">
                  Revoke
                </button>
                <button type="button" disabled={busy} onClick={() => void remove(d.id)} className="rounded border border-border px-2 py-1 text-destructive">
                  <Trash2 size={12} />
                </button>
              </div>
            )}
          </div>
        ))}
      </div>

      {canManage && (
        <form onSubmit={indexDoc} className="grid grid-cols-1 md:grid-cols-2 gap-3 pt-3 border-t border-border">
          <select name="sourceType" defaultValue="manual" className={field}>
            <option value="drive">Google Drive</option>
            <option value="docs">Google Docs</option>
            <option value="sheets">Google Sheets</option>
            <option value="artifact">Workflow Artifact</option>
            <option value="file">Uploaded File</option>
            <option value="manual">Manual Note</option>
          </select>
          <input name="sourceId" required placeholder="Source ID" className={field} />
          <input name="title" placeholder="Title" className={field} />
          <input name="revision" placeholder="Revision (optional)" className={field} />
          <input name="connectorId" placeholder="Connector grant ID (optional, for live revocation)" className={field} />
          <input name="allowedRoles" placeholder="Allowed roles (comma separated, optional)" className={field} />
          <textarea name="text" required rows={3} placeholder="Document text to index..." className={`${field} md:col-span-2`} />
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

