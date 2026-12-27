import type { SessionMessage } from '../types/agentapi';

export interface ACPTerminalOutput {
  id: string;
  command?: string;
  cwd?: string;
  output?: string;
  exitCode?: number;
  signal?: string;
  truncated?: boolean;
}

export function terminalResultText(terminal: ACPTerminalOutput | undefined, fallback: string): string {
  if (!terminal) return fallback;
  return [
    terminal.command,
    terminal.cwd && `Working directory: ${terminal.cwd}`,
    terminal.output || fallback,
    terminal.truncated && 'Terminal output truncated',
    terminal.exitCode != null && `Exit code: ${terminal.exitCode}`,
    terminal.signal && `Signal: ${terminal.signal}`,
  ].filter(Boolean).join('\n');
}

export interface ACPDisplayTerminal extends ACPTerminalOutput {
  exited?: boolean;
  disposed?: boolean;
  data?: string;
  reset?: boolean;
  revision: number;
  size?: { cols: number; rows: number };
}

export function displayTerminalText(terminal: ACPDisplayTerminal): string {
  return terminalResultText(terminal, '') +
    (terminal.size ? `\nSize: ${terminal.size.cols} × ${terminal.size.rows}` : '');
}

export const DISPLAY_TERMINAL_METHOD = '_ccplant/display_terminal';

export function displayTerminalMessage(params: unknown, id: number): SessionMessage | undefined {
  if (!params || typeof params !== 'object') return;
  const { displayTerminal, toolCallId, displayTerminalIds } = params as {
    displayTerminal?: ACPDisplayTerminal;
    toolCallId?: string;
    displayTerminalIds?: string[];
  };
  const base = { id, role: 'agent' as const, content: '', time: '' };
  if (displayTerminal?.id && Number.isSafeInteger(displayTerminal.revision)) {
    return { ...base, displayTerminal };
  }
  if (typeof toolCallId === 'string' && Array.isArray(displayTerminalIds)) {
    return { ...base, displayTerminalRefs: { toolCallId, ids: displayTerminalIds } };
  }
}

export function displayTerminalsByTool(messages: SessionMessage[]) {
  const terminals = new Map<string, ACPDisplayTerminal>();
  const references = new Map<string, string[]>();
  for (const message of messages) {
    const update = message.displayTerminal;
    if (update) {
      const previous = terminals.get(update.id);
      if (!previous || update.revision > previous.revision) {
        terminals.set(update.id, {
          ...update,
          output: (update.reset ? '' : previous?.output ?? '') + (update.data ?? ''),
        });
      }
    }
    if (message.displayTerminalRefs) {
      references.set(message.displayTerminalRefs.toolCallId, message.displayTerminalRefs.ids);
    }
  }

  const byTool = new Map<string, ACPDisplayTerminal[]>();
  for (const [toolCallId, ids] of references) {
    byTool.set(toolCallId, ids.map(id => terminals.get(id) ?? { id, revision: 0 }));
  }
  return byTool;
}
