import { useEffect, useState } from 'react';
import { Upload, File as FileIcon } from 'lucide-react';
import { ErrorAlert } from '@/components/ui/primitives';
import api from '@/api/client';

interface WorkspaceFile {
  handle: { id: string; version: number; workspaceId: string };
  name: string;
  mediaType: string;
  size: number;
  createdBy: string;
  expiresAt: string;
}

export function WorkspaceFiles() {
  const [files, setFiles] = useState<WorkspaceFile[]>([]);
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [canWrite, setCanWrite] = useState(false);

  useEffect(() => {
    const controller = new AbortController();
    api.get<WorkspaceFile[]>('/files', { signal: controller.signal })
      .then(({ data }) => setFiles(data))
      .catch(err => { if (!controller.signal.aborted) setError(err.message); });
    api.get<{ role: string }>('/session', { signal: controller.signal })
      .then(({ data }) => setCanWrite(['owner', 'builder'].includes(data.role)))
      .catch(() => {});
    return () => controller.abort();
  }, []);

  async function upload(file: File) {
    setError('');
    if (file.size > 8 * 1024 * 1024) { setError('Choose a file up to 8 MiB.'); return; }
    setBusy(true);
    try {
      const { data } = await api.post<WorkspaceFile>('/files', file, {
        headers: { 'Content-Type': file.type || 'application/octet-stream', 'X-File-Name': encodeURIComponent(file.name) },
      });
      setFiles(current => [data, ...current]);
    } catch (err) {
      setError(err instanceof Error ? err.message : 'File upload failed');
    } finally { setBusy(false); }
  }

  return (
    <section className="rounded-xl border border-border bg-card overflow-hidden">
      <div className="px-5 py-3.5 border-b border-border bg-muted/30 flex flex-wrap items-center justify-between gap-3">
        <div>
          <h2 className="text-sm font-semibold text-foreground flex items-center gap-2">
            <FileIcon size={15} className="text-primary" /> Workspace files
          </h2>
          <p className="text-xs text-muted-foreground mt-0.5">
            Immutable versioned files (up to 8 MiB). Uploaded files expire after 30 days.
          </p>
        </div>
        {canWrite && (
          <label className="inline-flex items-center gap-1.5 h-8 px-3 rounded-md border border-border bg-card text-xs font-medium text-foreground hover:bg-secondary cursor-pointer transition-colors">
            <Upload size={13} />
            <span>{busy ? 'Uploading…' : 'Upload a file'}</span>
            <input
              type="file"
              aria-label="Upload a file"
              className="sr-only"
              disabled={busy}
              onChange={event => {
                const file = event.target.files?.[0];
                if (file) void upload(file);
                event.target.value = '';
              }}
            />
          </label>
        )}
      </div>

      <div className="p-4 space-y-2.5">
        {error && <ErrorAlert message={error} />}
        {files.length === 0 ? (
          <p className="text-xs text-muted-foreground py-2">No workspace files uploaded yet.</p>
        ) : (
          <div className="divide-y divide-border -mx-4 px-4">
            {files.map(file => {
              const mt = (file.mediaType || '').toLowerCase();
              const isImage = ['image/png', 'image/jpeg', 'image/webp'].includes(mt);
              const isAudio = ['audio/mpeg', 'audio/wav', 'audio/ogg', 'audio/flac', 'audio/mp4', 'audio/webm'].includes(mt);
              const isVideo = ['video/mp4', 'video/webm'].includes(mt);
              const baseHref = `/api/v1/files/${encodeURIComponent(file.handle.id)}/versions/${file.handle.version}`;
              return (
                <div key={file.handle.id} className="py-2.5 flex flex-wrap items-center gap-3 text-sm">
                  {isImage && (
                    <img
                      src={`${baseHref}?preview=1`}
                      alt={file.name}
                      className="h-11 w-11 rounded-md border border-border object-cover bg-muted shrink-0"
                    />
                  )}
                  {isAudio && (
                    <audio controls preload="none" src={`${baseHref}?preview=1`} className="h-8 max-w-xs" aria-label={`Play ${file.name}`} />
                  )}
                  {isVideo && (
                    <video controls preload="none" src={`${baseHref}?preview=1`} className="max-h-24 rounded-md border border-border bg-console-bg" aria-label={`Play ${file.name}`} />
                  )}
                  <a className="font-medium text-primary hover:underline break-all" href={baseHref}>{file.name}</a>
                  <span className="text-xs text-muted-foreground tabular-nums ml-auto">
                    {file.size.toLocaleString()} bytes · rev {file.handle.version} · {file.createdBy}
                  </span>
                </div>
              );
            })}
          </div>
        )}
      </div>
    </section>
  );
}
