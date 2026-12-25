import type { ReactNode } from 'react';
import { makePublishedOutputPreview } from '@/lib/publishedOutput';

const headingPattern = /^ {0,3}(#{1,6})\s+(.+)$/;
const listPattern = /^ {0,3}([-+*]|\d{1,9}\.)\s+(.+)$/;
const fencePattern = /^ {0,3}(\x60{3,}|~{3,})/;

function inlineMarkdown(text: string): ReactNode[] {
  const nodes: ReactNode[] = [];
  let offset = 0;
  for (const match of text.matchAll(/\x60([^\x60\n]+)\x60|\*\*([^*\n]+)\*\*|\*([^*\n]+)\*/g)) {
    if (match.index > offset) nodes.push(text.slice(offset, match.index));
    if (match[1]) {
      nodes.push(<code key={match.index} className="rounded bg-secondary px-1 font-mono">{match[1]}</code>);
    } else if (match[2]) {
      nodes.push(<strong key={match.index} className="font-semibold">{match[2]}</strong>);
    } else {
      nodes.push(<em key={match.index}>{match[3]}</em>);
    }
    offset = match.index + match[0].length;
  }
  nodes.push(text.slice(offset));
  return nodes;
}

function MarkdownPreview({ value }: { value: string }) {
  // Output text can describe markup. Only these React elements are generated.
  const lines = value.split(/\r\n?|\n/);
  const blocks: ReactNode[] = [];
  let index = 0;
  while (index < lines.length) {
    const key = index;
    const line = lines[index++];
    if (!line.trim()) continue;

    const fence = line.match(fencePattern)?.[1];
    if (fence) {
      const content: string[] = [];
      while (index < lines.length) {
        const current = lines[index++];
        const candidate = current.trim();
        if (candidate.length >= fence.length && [...candidate].every((char) => char === fence[0])) break;
        content.push(current);
      }
      blocks.push(<pre key={key} className="overflow-x-auto rounded-md bg-secondary p-3 font-mono text-xs"><code>{content.join('\n')}</code></pre>);
      continue;
    }

    const heading = line.match(headingPattern);
    if (heading) {
      const level = heading[1].length;
      const Heading = level === 1 ? 'h4' : level === 2 ? 'h5' : 'h6';
      blocks.push(<Heading key={key} className={level === 1 ? 'text-base font-semibold' : 'text-sm font-semibold'}>{inlineMarkdown(heading[2])}</Heading>);
      continue;
    }

    const item = line.match(listPattern);
    if (item) {
      const ordered = item[1].endsWith('.');
      const items = [item[2]];
      while (index < lines.length) {
        const next = lines[index].match(listPattern);
        if (!next || next[1].endsWith('.') !== ordered) break;
        items.push(next[2]);
        index++;
      }
      const children = items.map((text, i) => <li key={i}>{inlineMarkdown(text)}</li>);
      blocks.push(ordered
        ? <ol key={key} start={Number.parseInt(item[1], 10)} className="list-decimal space-y-1 pl-5">{children}</ol>
        : <ul key={key} className="list-disc space-y-1 pl-5">{children}</ul>);
      continue;
    }

    const paragraph = [line];
    while (index < lines.length && lines[index].trim() &&
      !headingPattern.test(lines[index]) && !listPattern.test(lines[index]) && !fencePattern.test(lines[index])) {
      paragraph.push(lines[index++]);
    }
    blocks.push(<p key={key} className="whitespace-pre-line">{inlineMarkdown(paragraph.join('\n'))}</p>);
  }

  return <div className="space-y-3 break-words text-sm leading-relaxed text-foreground">{blocks}</div>;
}

export function PublishedOutput({ name, type, data, reportMode }: {
  name: string;
  type: string;
  data: unknown;
  reportMode: boolean;
}) {
  const { text, table, details } = makePublishedOutputPreview(data, type, name, reportMode);
  return (
    <section className="min-w-0 space-y-3 rounded-lg border border-border bg-muted/30 p-3.5">
      <h3 className="break-words text-xs font-semibold text-foreground">{name}</h3>
      {text && (text.format === 'markdown'
        ? <MarkdownPreview value={text.value} />
        : <pre className={`whitespace-pre-wrap break-words text-foreground leading-relaxed ${text.format === 'json' ? 'font-mono text-xs' : 'font-sans text-sm'}`}>{text.value}</pre>)}
      {table && (
        <div role="region" aria-label={name + ' table preview'} tabIndex={0}
          className="overflow-x-auto rounded-md border border-border focus-visible:outline-2 focus-visible:outline-primary">
          <table className="w-full border-collapse text-left text-sm">
            <caption className="sr-only">{name}</caption>
            <thead className="bg-secondary">
              <tr>{table.columns.map((column, i) => <th key={i} scope="col" className="px-3 py-2 font-semibold text-foreground break-words">{column}</th>)}</tr>
            </thead>
            <tbody className="divide-y divide-border bg-card">
              {table.rows.map((row, i) => (
                <tr key={i}>
                  {row.map((cell, j) => <td key={j} className="min-w-24 max-w-xs whitespace-pre-wrap break-words px-3 py-2 align-top text-foreground">{cell}</td>)}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {details && (
        <details>
          <summary className="cursor-pointer text-xs font-medium text-foreground">More output</summary>
          <pre className="mt-2 whitespace-pre-wrap break-words font-mono text-xs leading-relaxed text-foreground">{details.value}</pre>
        </details>
      )}
      {(text?.truncated || table?.truncated || details?.truncated) && <p className="text-xs text-muted-foreground">Preview truncated.</p>}
    </section>
  );
}
