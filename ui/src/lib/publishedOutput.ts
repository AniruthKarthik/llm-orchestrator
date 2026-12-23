const textLimit = 16_000;
const rowLimit = 50;
const columnLimit = 12;
const cellLimit = 240;

interface TextPreview {
  value: string;
  format: 'text' | 'markdown' | 'json';
  truncated: boolean;
}

interface TablePreview {
  columns: string[];
  rows: string[][];
  truncated: boolean;
}

type RecordValue = Record<string, unknown>;

function asRecord(value: unknown): RecordValue | undefined {
  return value !== null && typeof value === 'object' && !Array.isArray(value)
    ? value as RecordValue
    : undefined;
}

function ownValue(record: RecordValue | undefined, key: string): unknown {
  return record && Object.hasOwn(record, key) ? record[key] : undefined;
}

function limitString(value: string, limit: number): string {
  return value.length > limit ? value.slice(0, limit - 1) + '…' : value;
}

function jsonPreview(value: unknown, limit: number, skip?: Set<string>): TextPreview {
  let remaining = 160;
  let truncated = false;

  function snapshot(data: unknown, depth: number): unknown {
    remaining--;
    if (typeof data === 'string') {
      const text = limitString(data, Math.min(limit, 1_000));
      truncated ||= text !== data;
      return text;
    }
    if (data === null || typeof data !== 'object') return data;
    if (depth >= 5) {
      truncated = true;
      return '…';
    }
    if (Array.isArray(data)) {
      const items: unknown[] = [];
      for (const item of data) {
        if (remaining <= 0) {
          truncated = true;
          break;
        }
        items.push(snapshot(item, depth + 1));
      }
      return items;
    }
    const original = data as RecordValue;
    const result: RecordValue = Object.create(null);
    for (const key in original) {
      if (!Object.hasOwn(original, key) || (depth === 0 && skip?.has(key))) continue;
      if (remaining <= 0) {
        truncated = true;
        break;
      }
      const label = limitString(key, Math.min(limit, 240));
      truncated ||= label !== key;
      result[label] = snapshot(original[key], depth + 1);
    }
    return result;
  }

  const json = JSON.stringify(snapshot(value, 0) ?? null, null, 2);
  return { value: limitString(json, limit), format: 'json', truncated: truncated || json.length > limit };
}

function tablePreview(value: unknown): TablePreview | undefined {
  if (!Array.isArray(value) || value.length === 0) return;
  const records = value.slice(0, rowLimit).map(asRecord);
  if (!records.every((row) => row !== undefined)) return;

  const columnSet = new Set<string>();
  let truncated = value.length > rowLimit;
  for (const row of records) {
    for (const key in row) {
      if (!Object.hasOwn(row, key) || columnSet.has(key)) continue;
      if (columnSet.size === columnLimit) {
        truncated = true;
        break;
      }
      columnSet.add(key);
    }
  }
  if (columnSet.size === 0) return;
  const keys = [...columnSet];
  const columns = keys.map((key) => limitString(key, cellLimit));
  truncated ||= columns.some((column, i) => column !== keys[i]);
  const rows = records.map((row) => keys.map((key) => {
    const value = ownValue(row, key);
    if (value === undefined) return '';
    if (value !== null && typeof value === 'object') {
      const cell = jsonPreview(value, cellLimit);
      truncated ||= cell.truncated;
      return cell.value;
    }
    const text = String(value);
    const cell = limitString(text, cellLimit);
    truncated ||= text !== cell;
    return cell;
  }));
  return { columns, rows, truncated };
}

export function makePublishedOutputPreview(
  data: unknown,
  type: string,
  name: string,
  reportMode: boolean,
): { text?: TextPreview; table?: TablePreview; details?: TextPreview } {
  const record = asRecord(data);
  const consumed = new Set<string>();
  let table: TablePreview | undefined;
  if (Array.isArray(data)) {
    table = tablePreview(data);
  } else if (record) {
    for (const key of ['rows', 'table', 'report', 'output', 'response']) {
      table = tablePreview(ownValue(record, key));
      if (table) {
        consumed.add(key);
        break;
      }
    }
  }

  let text: TextPreview | undefined;
  const textKey = ['report', 'markdown', 'response', 'output'].find((key) => typeof ownValue(record, key) === 'string');
  const value = textKey ? ownValue(record, textKey) : data;
  if (typeof value === 'string') {
    if (textKey) consumed.add(textKey);
    for (const alias of ['response', 'output']) {
      if (ownValue(record, alias) === value) consumed.add(alias);
    }
    const markdownType = /^(md|markdown|text\/markdown)$/i.test(type) || /\.md$/i.test(name);
    const format = textKey === 'report' || textKey === 'markdown' || reportMode || markdownType ? 'markdown' : 'text';
    text = { value: limitString(value, textLimit), format, truncated: value.length > textLimit };
  }
  if (!table && !text) return { text: jsonPreview(data, textLimit) };

  const remainder = record ? jsonPreview(record, textLimit, consumed) : undefined;
  const details = remainder?.value === '{}' ? undefined : remainder;
  return { text, table, details };
}

type PublishedDownload = { kind: 'artifact'; id: string } | { kind: 'file'; id: string; version: number };

export function publishedDownloadPath(slug: string, runId: string, item: PublishedDownload): string | null {
  const segments = [slug, runId, item.id];
  if (segments.some((part) => !part || part === '.' || part === '..' || part.includes('/') || part.includes('\\'))) {
    return null;
  }

  const [app, run, id] = segments.map(encodeURIComponent);
  const base = '/api/v1/apps/' + app + '/runs/' + run;
  if (item.kind === 'artifact') return base + '/artifacts/' + id;
  if (!Number.isSafeInteger(item.version) || item.version < 1) return null;
  return base + '/files/' + id + '/versions/' + item.version;
}
