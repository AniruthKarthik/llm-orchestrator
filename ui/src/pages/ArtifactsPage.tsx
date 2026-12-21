import { WorkspaceFiles } from '@/components/WorkspaceFiles';
import { PageHeader, ErrorAlert, EmptyState } from '@/components/ui/primitives';
import { useEffect, useState } from 'react';
import { Database, FileText, Code, Clock, Search, X, Loader2, Copy, Check, Download } from 'lucide-react';
import { useWorkflowStore } from '@/store/useWorkflowStore';
import { downloadArtifact } from '@/lib/downloadArtifact';
import type { Artifact } from '@/types';

function extractMediaFile(
  data: unknown,
  allowed: string[]
): { id: string; version: number; name?: string; mediaType?: string; width?: number; height?: number; durationSec?: number } | null {
  let parsed = data;
  if (typeof parsed === 'string') {
    try { parsed = JSON.parse(parsed); } catch { return null; }
  }
  if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return null;
  const obj = parsed as Record<string, unknown>;
  const file = obj.file;
  const mediaType = typeof obj.mediaType === 'string' ? obj.mediaType : typeof obj.mimeType === 'string' ? obj.mimeType : '';
  if (!file || typeof file !== 'object' || Array.isArray(file)) return null;
  const fh = file as Record<string, unknown>;
  if (typeof fh.id !== 'string' || typeof fh.version !== 'number' || fh.version < 1) return null;
  if (!allowed.includes(mediaType.toLowerCase())) return null;
  return {
    id: fh.id,
    version: fh.version,
    name: typeof obj.name === 'string' ? obj.name : undefined,
    mediaType,
    width: typeof obj.width === 'number' ? obj.width : undefined,
    height: typeof obj.height === 'number' ? obj.height : undefined,
    durationSec: typeof obj.durationSec === 'number' ? obj.durationSec : undefined,
  };
}

function ArtifactPreviewModal({ artifact, onClose }: { artifact: Artifact; onClose: () => void }) {
  const [copied, setCopied] = useState(false);
  const imageFile = extractMediaFile(artifact.data, ['image/png', 'image/jpeg', 'image/webp']);
  const audioFile = extractMediaFile(artifact.data, ['audio/mpeg', 'audio/wav', 'audio/ogg', 'audio/flac', 'audio/mp4', 'audio/webm']);

  let displayContent = artifact.data;
  let isExtracted = false;
  let parsedData = artifact.data;
  if (typeof artifact.data === 'string') {
    try { parsedData = JSON.parse(artifact.data); } catch { /* keep raw string */ }
  }
  if (typeof parsedData === 'object' && parsedData !== null) {
    const d = parsedData as Record<string, unknown>;
    if (d.response && typeof d.response === 'string') {
      displayContent = d.response;
      isExtracted = true;
    } else if (d.output && typeof d.output === 'string') {
      displayContent = d.output;
      isExtracted = true;
    } else {
      displayContent = parsedData;
    }
  }

  const renderAsJson = !isExtracted && (artifact.type === 'JSON' || typeof displayContent !== 'string');
  const renderAsCode = !isExtracted && artifact.type === 'CODE';
  const textToCopy = typeof displayContent === 'string' ? displayContent : JSON.stringify(displayContent, null, 2);

  const handleCopy = async () => {
    try {
      await navigator.clipboard.writeText(textToCopy);
      setCopied(true);
      setTimeout(() => setCopied(false), 2000);
    } catch (err) {
      console.error('Failed to copy text: ', err);
    }
  };

  return (
    <div className="fixed inset-0 bg-black/50 backdrop-blur-[1px] z-50 flex items-center justify-center p-4" onClick={onClose}>
      <div
        role="dialog"
        aria-modal="true"
        aria-label={artifact.name}
        className="bg-card border border-border rounded-xl shadow-2xl w-full max-w-2xl max-h-[82vh] flex flex-col overflow-hidden"
        onClick={(e) => e.stopPropagation()}
      >
        <div className="flex items-center justify-between gap-3 px-5 py-3.5 border-b border-border bg-muted/30">
          <div className="min-w-0">
            <h2 className="font-semibold text-foreground truncate">{artifact.name}</h2>
            <p className="text-xs text-muted-foreground font-mono truncate mt-0.5">
              {artifact.workflowId} · {artifact.taskId}
            </p>
          </div>
          <div className="flex items-center gap-1.5 shrink-0">
            <button
              type="button"
              onClick={() => downloadArtifact(artifact)}
              className="px-2.5 py-1.5 rounded-md border border-border bg-card hover:bg-secondary text-foreground flex items-center gap-1.5 text-xs font-medium transition-colors"
            >
              <Download size={13} />
              <span>Download</span>
            </button>
            <button
              type="button"
              onClick={() => void handleCopy()}
              className="px-2.5 py-1.5 rounded-md border border-border bg-card hover:bg-secondary text-foreground flex items-center gap-1.5 text-xs font-medium transition-colors"
            >
              {copied ? <Check size={13} className="text-success-text" /> : <Copy size={13} />}
              <span>{copied ? 'Copied' : 'Copy'}</span>
            </button>
            <button
              type="button"
              onClick={onClose}
              aria-label="Close modal"
              className="p-1.5 rounded-md hover:bg-secondary text-muted-foreground hover:text-foreground transition-colors"
            >
              <X size={16} />
            </button>
          </div>
        </div>

        <div className="flex-1 overflow-auto bg-background p-5">
          {audioFile ? (
            <div className="space-y-3 text-center py-4">
              <audio
                controls
                preload="none"
                src={`/api/v1/files/${encodeURIComponent(audioFile.id)}/versions/${audioFile.version}?preview=1`}
                className="w-full max-w-lg mx-auto"
                aria-label={`Play ${audioFile.name || artifact.name}`}
              />
              <div className="text-xs text-muted-foreground flex flex-wrap justify-center gap-3">
                <span>{audioFile.mediaType}</span>
                {audioFile.durationSec !== undefined && audioFile.durationSec > 0 && <span>{audioFile.durationSec.toFixed(1)}s</span>}
                <a className="underline text-primary" href={`/api/v1/files/${encodeURIComponent(audioFile.id)}/versions/${audioFile.version}`}>
                  Download original audio
                </a>
              </div>
            </div>
          ) : imageFile ? (
            <div className="space-y-3 text-center">
              <img
                src={`/api/v1/files/${encodeURIComponent(imageFile.id)}/versions/${imageFile.version}?preview=1`}
                alt={imageFile.name || artifact.name}
                className="max-h-[55vh] mx-auto rounded-lg border border-border bg-card object-contain"
              />
              <div className="text-xs text-muted-foreground flex flex-wrap justify-center gap-3">
                <span>{imageFile.mediaType}</span>
                {imageFile.width && imageFile.height && <span>{imageFile.width} × {imageFile.height}px</span>}
                <a className="underline text-primary" href={`/api/v1/files/${encodeURIComponent(imageFile.id)}/versions/${imageFile.version}`}>
                  Download original image
                </a>
              </div>
            </div>
          ) : renderAsJson ? (
            <pre className="text-xs font-mono bg-console-bg text-console-fg p-4 rounded-lg overflow-auto whitespace-pre-wrap break-all border border-console-border">
              {JSON.stringify(displayContent, null, 2)}
            </pre>
          ) : renderAsCode ? (
            <pre className="text-xs font-mono bg-console-bg text-console-fg p-4 rounded-lg overflow-auto whitespace-pre-wrap break-all border border-console-border">
              {displayContent as string}
            </pre>
          ) : (
            <div className="text-sm leading-relaxed text-foreground whitespace-pre-wrap bg-card border border-border rounded-lg p-4">
              {displayContent as string}
            </div>
          )}
        </div>

        <div className="px-5 py-2.5 bg-muted/30 border-t border-border text-[11px] text-muted-foreground flex justify-between">
          <span className="tabular-nums">Created: {new Date(artifact.createdAt).toLocaleString()}</span>
          <span className="uppercase font-semibold tracking-wider">{artifact.type}</span>
        </div>
      </div>
    </div>
  );
}

export default function ArtifactsPage() {
  const { artifacts, fetchArtifacts } = useWorkflowStore();
  const [search, setSearch] = useState('');
  const [preview, setPreview] = useState<Artifact | null>(null);

  useEffect(() => {
    fetchArtifacts();
  }, [fetchArtifacts]);

  const filtered = artifacts.data.filter(
    (a) =>
      a.name?.toLowerCase().includes(search.toLowerCase()) ||
      a.workflowId?.toLowerCase().includes(search.toLowerCase()) ||
      a.type?.toLowerCase().includes(search.toLowerCase())
  );

  if (artifacts.isLoading) {
    return (
      <div className="p-6 max-w-[1440px] mx-auto flex justify-center items-center h-[50vh]">
        <Loader2 className="animate-spin h-6 w-6 text-primary" />
      </div>
    );
  }

  if (artifacts.error) {
    return (
      <div className="p-6 max-w-[1440px] mx-auto">
        <ErrorAlert title="Failed to Load Artifacts" message={artifacts.error} onRetry={fetchArtifacts} />
      </div>
    );
  }

  return (
    <>
      {preview && <ArtifactPreviewModal artifact={preview} onClose={() => setPreview(null)} />}

      <div className="px-6 sm:px-8 py-7 max-w-[1440px] w-full mx-auto space-y-6">
        <PageHeader
          eyebrow="STORAGE / FILES & OUTPUTS"
          title="Artifacts & Memory Explorer"
          description="Inspect immutable workspace files, generated media, and workflow outputs."
        />

        <WorkspaceFiles />

        <div className="grid grid-cols-1 lg:grid-cols-4 gap-5">
          <div className="space-y-4">
            <div className="bg-card border border-border rounded-xl p-4 space-y-3">
              <label className="text-[11px] font-semibold text-muted-foreground uppercase tracking-wider block">
                Search Store
              </label>
              <div className="relative">
                <Search className="absolute left-2.5 top-2 text-muted-foreground" size={13} />
                <input
                  className="w-full h-8 bg-background border border-input rounded-md pl-8 pr-2.5 text-xs text-foreground placeholder:text-muted-foreground outline-none focus:border-primary focus:ring-2 focus:ring-primary/20"
                  placeholder="Name, workflow, or type..."
                  value={search}
                  onChange={(e) => setSearch(e.target.value)}
                />
              </div>
            </div>

            <div className="bg-card border border-border rounded-md p-4">
              <div className="flex items-center gap-2 text-primary mb-1.5">
                <Database size={14} />
                <span className="font-mono text-[10px] font-semibold uppercase tracking-[0.12em]">Stored Artifacts</span>
              </div>
              <div className="font-display text-3xl font-medium text-foreground tabular-nums">{artifacts.data.length}</div>
              <div className="text-[11px] text-muted-foreground mt-0.5">
                {filtered.length !== artifacts.data.length
                  ? `${filtered.length} matching filter`
                  : 'Total artifacts recorded'}
              </div>
            </div>
          </div>

          <div className="lg:col-span-3">
            <div className="bg-card border border-border rounded-md overflow-hidden">
              <div className="px-5 py-3 border-b border-border bg-secondary/45 flex items-center justify-between">
                <span className="font-mono text-[10px] uppercase tracking-[0.12em] font-semibold text-foreground tabular-nums">
                  Artifacts ({filtered.length})
                </span>
              </div>
              {filtered.length === 0 ? (
                <EmptyState
                  icon={<FileText size={20} />}
                  title={search ? 'No artifacts match your search' : 'No artifacts generated yet'}
                  description={search ? 'Try clearing or modifying your filter.' : 'Run a workflow to inspect and download outputs here.'}
                />
              ) : (
                <div className="divide-y divide-border">
                  {filtered.map((art) => (
                    <div
                      key={art.id}
                      className="px-4 py-3.5 flex flex-wrap items-center justify-between gap-3 hover:bg-secondary/45 transition-colors"
                    >
                      <div className="flex items-center gap-3.5 min-w-0">
                        <div className="w-9 h-9 bg-accent border border-border rounded-lg flex items-center justify-center text-primary shrink-0">
                          {art.type === 'TEXT' || art.type === 'JSON' ? (
                            <FileText size={16} />
                          ) : (
                            <Code size={16} />
                          )}
                        </div>
                        <div className="min-w-0">
                          <div className="text-sm font-semibold text-foreground flex flex-wrap items-center gap-2">
                            <span className="truncate">{art.name}</span>
                            <span className="text-[10px] bg-secondary border border-border px-1.5 py-0.5 rounded font-semibold text-muted-foreground uppercase">
                              {art.type}
                            </span>
                          </div>
                          <div className="text-xs text-muted-foreground flex flex-wrap items-center gap-2 mt-0.5">
                            <span className="inline-flex items-center gap-1 tabular-nums">
                              <Clock size={11} />
                              {new Date(art.createdAt).toLocaleString()}
                            </span>
                            <span>·</span>
                            <span className="font-mono text-[11px]">{art.workflowId}</span>
                          </div>
                        </div>
                      </div>
                      <div className="flex items-center gap-2 shrink-0">
                        <button
                          type="button"
                          onClick={() => downloadArtifact(art)}
                          className="inline-flex items-center gap-1.5 px-3 py-1.5 border border-border bg-card text-foreground text-xs font-medium rounded-md hover:bg-secondary transition-colors"
                          aria-label={`Download ${art.name}`}
                        >
                          <Download size={13} />
                          Download
                        </button>
                        <button
                          type="button"
                          onClick={() => setPreview(art)}
                          className="px-3 py-1.5 bg-primary text-primary-foreground text-xs font-medium rounded-md hover:bg-primary-hover transition-colors"
                        >
                          Preview
                        </button>
                      </div>
                    </div>
                  ))}
                </div>
              )}
            </div>
          </div>
        </div>
      </div>
    </>
  );
}
