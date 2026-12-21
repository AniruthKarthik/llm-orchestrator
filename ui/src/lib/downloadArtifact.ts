import type { Artifact } from '@/types';

function extractPayload(artifact: Artifact): { content: string; ext: string; mime: string } {
  let parsed: unknown = artifact.data;
  if (typeof parsed === 'string') {
    try {
      parsed = JSON.parse(parsed);
    } catch {
      // Keep plain string payload as-is.
    }
  }

  if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
    const obj = parsed as Record<string, unknown>;
    if (typeof obj.response === 'string') {
      return { content: obj.response, ext: inferTextExt(artifact.name, artifact.type), mime: 'text/plain;charset=utf-8' };
    }
    if (typeof obj.output === 'string') {
      return { content: obj.output, ext: inferTextExt(artifact.name, artifact.type), mime: 'text/plain;charset=utf-8' };
    }
    return { content: JSON.stringify(parsed, null, 2), ext: '.json', mime: 'application/json;charset=utf-8' };
  }

  if (typeof parsed === 'string') {
    return { content: parsed, ext: inferTextExt(artifact.name, artifact.type), mime: 'text/plain;charset=utf-8' };
  }
  return { content: JSON.stringify(parsed ?? null, null, 2), ext: '.json', mime: 'application/json;charset=utf-8' };
}

function inferTextExt(name: string, type: string): string {
  const lower = (name || '').toLowerCase();
  if (lower.endsWith('.csv') || lower.endsWith('.md') || lower.endsWith('.txt') || lower.endsWith('.json')) {
    return '';
  }
  const upper = (type || '').toUpperCase();
  if (upper === 'CSV') return '.csv';
  if (upper === 'MARKDOWN' || upper === 'MD') return '.md';
  if (upper === 'JSON') return '.json';
  return '.txt';
}

export function artifactFilename(artifact: Artifact): string {
  const { ext } = extractPayload(artifact);
  const base = (artifact.name || artifact.id || 'artifact')
    .replace(/[^a-zA-Z0-9._-]+/g, '-')
    .replace(/^-+|-+$/g, '') || 'artifact';
  if (ext && !base.toLowerCase().endsWith(ext)) {
    return base + ext;
  }
  return base;
}

export function downloadArtifact(artifact: Artifact): string {
  const { content, mime } = extractPayload(artifact);
  const filename = artifactFilename(artifact);
  const blob = new Blob([content], { type: mime });
  const url = URL.createObjectURL(blob);
  const link = document.createElement('a');
  link.href = url;
  link.download = filename;
  document.body.appendChild(link);
  link.click();
  document.body.removeChild(link);
  setTimeout(() => URL.revokeObjectURL(url), 1000);
  return filename;
}

