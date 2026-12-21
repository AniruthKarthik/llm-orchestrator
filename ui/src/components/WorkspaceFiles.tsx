import { useEffect, useState } from 'react';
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

  return <section className="rounded-lg border border-border bg-card p-4 space-y-3">
    <h2 className="font-semibold">Workspace files</h2>
    <p className="text-sm text-muted-foreground">Files retain immutable revisions. Uploaded files expire after 30 days.</p>
    {canWrite && <label className="block text-sm">Upload a file
      <input type="file" className="block mt-2" disabled={busy} onChange={event => {
        const file = event.target.files?.[0];
        if (file) void upload(file);
        event.target.value = '';
      }} />
    </label>}
    {error && <p role="alert" className="text-red-600">{error}</p>}
    {files.map(file => {
      const mt = (file.mediaType || '').toLowerCase();
      const isImage = ['image/png', 'image/jpeg', 'image/webp'].includes(mt);
      const isAudio = ['audio/mpeg', 'audio/wav', 'audio/ogg', 'audio/flac', 'audio/mp4', 'audio/webm'].includes(mt);
      const isVideo = ['video/mp4', 'video/webm'].includes(mt);
      const baseHref = `/api/v1/files/${encodeURIComponent(file.handle.id)}/versions/${file.handle.version}`;
      return (
        <div key={file.handle.id} className="border-t border-border pt-2 flex flex-wrap items-center gap-3 text-sm">
          {isImage && (
            <img
              src={`${baseHref}?preview=1`}
              alt={file.name}
              className="h-12 w-12 rounded border border-border object-cover bg-muted"
            />
          )}
          {isAudio && (
            <audio controls preload="none" src={`${baseHref}?preview=1`} className="h-8 max-w-xs" aria-label={`Play ${file.name}`} />
          )}
          {isVideo && (
            <video controls preload="none" src={`${baseHref}?preview=1`} className="max-h-24 rounded border border-border bg-black" aria-label={`Play ${file.name}`} />
          )}
          <a className="underline break-all" href={baseHref}>{file.name}</a>
          <span className="text-muted-foreground">{file.size.toLocaleString()} bytes · revision {file.handle.version} · {file.createdBy}</span>
        </div>
      );
    })}
  </section>;
}
