export interface ACPDiff {
  path: string;
  change?: "added" | "deleted" | "renamed" | "modified";
  renamedFrom?: string;
  hunks?: { header: string; lines: { kind: 'context' | 'added' | 'removed' | 'marker'; text: string }[] }[];
  raw?: string;
  binary?: boolean;
  truncated?: boolean;
}

const maxDiffChars = 64 * 1024;
const maxDiffLines = 1000;

function parseHunks(text: string): ACPDiff['hunks'] {
  const lines = text.split('\n');
  if (!lines[0].startsWith('diff --git ') || lines.length > maxDiffLines) return;
  const hunks: NonNullable<ACPDiff['hunks']> = [];
  let oldRemaining = 0;
  let newRemaining = 0;
  let oldHeader = false;
  let newHeader = false;
  if (lines[lines.length - 1] === '') lines.pop();
  for (const line of lines.slice(1)) {
    if (line.startsWith('@@ ')) {
      const match = /^@@ -\d+(?:,(\d+))? \+\d+(?:,(\d+))? @@/.exec(line);
      if (!match || !oldHeader || !newHeader || oldRemaining || newRemaining) return;
      oldRemaining = Number(match[1] ?? 1);
      newRemaining = Number(match[2] ?? 1);
      hunks.push({ header: line, lines: [] });
      continue;
    }
    const hunk = hunks.at(-1);
    if (!hunk) {
      if (line.startsWith('--- ')) oldHeader = true;
      if (line.startsWith('+++ ')) newHeader = true;
      continue;
    }
    if (line === '\\ No newline at end of file') {
      hunk.lines.push({ kind: 'marker', text: line });
      continue;
    }
    const prefix = line[0];
    if (prefix !== ' ' && prefix !== '+' && prefix !== '-') return;
    if (prefix !== '+') oldRemaining--;
    if (prefix !== '-') newRemaining--;
    if (oldRemaining < 0 || newRemaining < 0) return;
    hunk.lines.push({ kind: prefix === '+' ? 'added' : prefix === '-' ? 'removed' : 'context', text: line });
  }
  if (oldRemaining === 0 && newRemaining === 0 && hunks.length > 0) return hunks;
}

export function acpToolDiffs(content: unknown): ACPDiff[] | undefined {
  if (!Array.isArray(content)) return;
  const diffs: ACPDiff[] = [];
  for (const block of content) {
    if (block?.type !== 'diff' || typeof block.path !== 'string') continue;
    const path = block.path;
    const air = block._meta?.jetbrains?.air;
    const patch = air?.diffPatch;
    const text = air?.version === 1 && patch?.version === 1 && patch.format === 'git_patch' &&
      typeof patch.text === 'string' ? patch.text : undefined;
    const header = text?.startsWith('diff --git ') ? text.slice(0, maxDiffChars).split(/^@@ /m, 1)[0] : undefined;
    const renamedFrom = header && /^rename from (.+)$/m.exec(header)?.[1];
    const change = renamedFrom && /^rename to .+$/m.test(header ?? '') ? 'renamed' :
      header && /^new file mode [0-7]+$/m.test(header) ? 'added' :
      header && /^deleted file mode [0-7]+$/m.test(header) ? 'deleted' :
      header ? 'modified' : undefined;
    const file = { path, change, renamedFrom: change === 'renamed' && renamedFrom || undefined } as const;
    const snapshots = [block.oldText, block.newText].filter(value => typeof value === 'string');
    if (text?.includes('\0') || snapshots.some(value => value.includes('\0')) ||
        text && /^(?:GIT binary patch|Binary files .* differ)\r?$/m.test(text)) {
      diffs.push({ ...file, binary: true });
      continue;
    }
    const hunks = text && text.length <= maxDiffChars ? parseHunks(text) : undefined;
    if (hunks) {
      diffs.push({ ...file, hunks });
      continue;
    }
    const raw = snapshots.some(value => value.length > 0)
      ? snapshots.join('\n────────\n') : text ?? '';
    diffs.push({ ...file, raw: raw.slice(0, maxDiffChars), truncated: raw.length > maxDiffChars });
  }
  if (diffs.length) return diffs;
}
