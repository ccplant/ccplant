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
