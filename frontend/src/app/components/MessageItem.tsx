'use client';

import { SessionMessage } from '../../types/agentapi';
import React, { Children, isValidElement, memo, useEffect, useId, useRef, useState } from 'react';
import ReactMarkdown from 'react-markdown';
import remarkGfm from 'remark-gfm';
import { Alert, StatusPill } from '@/design-system';

interface ToolUseContent {
  type: 'tool_use';
  name: string;
  id: string;
  input: Record<string, unknown>;
  /** ACP tool title (e.g. full command text or file path summary). Shown in brief info area. */
  title?: string;
}

interface ToolResultContent {
  result?: string;
  error?: string;
}

function parseToolUseContent(content: string): ToolUseContent | null {
  try {
    const parsed = JSON.parse(content);
    if (parsed.type === 'tool_use' && parsed.name && parsed.id) {
      return parsed as ToolUseContent;
    }
  } catch {
    // Not a valid tool_use JSON
  }
  return null;
}

function parseToolResultContent(content: string): ToolResultContent | null {
  try {
    return JSON.parse(content) as ToolResultContent;
  } catch {
    // Not a valid JSON
  }
  return null;
}

function hasObjectEntries(value: Record<string, unknown> | undefined): boolean {
  return !!value && Object.keys(value).length > 0;
}

function visibleToolInput(input: Record<string, unknown>): Record<string, unknown> {
  return Object.fromEntries(Object.entries(input).filter(([key]) => key !== '_toolName'));
}

function isGenericToolTitle(title: string | undefined, toolName: string): boolean {
  if (!title) return true;
  const normalizedTitle = title.trim().toLowerCase();
  const normalizedName = toolName.trim().toLowerCase();
  if (!normalizedTitle) return true;
  return (
    normalizedTitle === normalizedName ||
    normalizedTitle === `${normalizedName} file` ||
    normalizedTitle === `${normalizedName} tool`
  );
}

function truncateBrief(text: string, maxLength: number): string {
  return text.length > maxLength ? text.substring(0, maxLength) + '...' : text;
}

function firstMeaningfulLine(text: string): string | null {
  const line = text
    .split('\n')
    .map(part => part.trim())
    .find(part => part.length > 0);
  return line || null;
}

function getToolResultBrief(result: ToolResultContent | null, fallbackContent: string | undefined, maxLength: number): string | null {
  const content = result?.error || result?.result || fallbackContent;
  if (!content) return null;

  if (typeof content === 'string') {
    const line = firstMeaningfulLine(content);
    return line ? truncateBrief(line, maxLength) : null;
  }

  return null;
}

// Markdown の特徴的な記法をチェックする関数
function hasMarkdownSyntax(text: string): boolean {
  if (!text || typeof text !== 'string') return false;

  // よくある Markdown の記法をチェック
  const markdownPatterns = [
    /^#{1,6}\s/m,                    // 見出し (# ## ### など)
    /\*\*[^*]+\*\*/,                // 太字 (**text**)
    /\*[^*]+\*/,                    // イタリック (*text*)
    /`[^`]+`/,                      // インラインコード (`code`)
    /```[\s\S]*?```/,               // コードブロック (```code```)
    /^\s*[-*+]\s/m,                 // リスト (- * +)
    /^\s*\d+\.\s/m,                 // 番号付きリスト (1. 2. など)
    /\[[^\]]+\]\([^)]+\)/,          // リンク [text](url)
    /!\[[^\]]*\]\([^)]+\)/,         // 画像 ![alt](url)
    /^\s*>\s/m,                     // 引用 (>)
    /^\s*---+\s*$/m,                // 水平線 (---)
    /\|.*\|/,                       // テーブル (| col |)
  ];

  return markdownPatterns.some(pattern => pattern.test(text));
}

function MermaidDiagram({ chart }: { chart: string }): React.ReactElement {
  const id = useId().replace(/:/g, '');
  const containerRef = useRef<HTMLDivElement>(null);
  const [error, setError] = useState(false);
  const [theme, setTheme] = useState<'default' | 'dark'>(() =>
    typeof document !== 'undefined' && document.documentElement.classList.contains('dark') ? 'dark' : 'default',
  );

  useEffect(() => {
    const observer = new MutationObserver(() => {
      setTheme(document.documentElement.classList.contains('dark') ? 'dark' : 'default');
    });
    observer.observe(document.documentElement, { attributes: true, attributeFilter: ['class'] });
    return () => observer.disconnect();
  }, []);

  useEffect(() => {
    let cancelled = false;

    async function renderDiagram() {
      try {
        const { default: mermaid } = await import('mermaid');
        mermaid.initialize({
          startOnLoad: false,
          securityLevel: 'strict',
          theme,
        });
        const { svg, bindFunctions } = await mermaid.render(`mermaid-${id}`, chart);
        if (cancelled || !containerRef.current) return;
        containerRef.current.innerHTML = svg;
        bindFunctions?.(containerRef.current);
        setError(false);
      } catch (renderError) {
        console.error('Failed to render Mermaid diagram:', renderError);
        if (!cancelled) setError(true);
      }
    }

    void renderDiagram();
    return () => {
      cancelled = true;
    };
  }, [chart, id, theme]);

  if (error) {
    return (
      <div className="my-4 overflow-hidden rounded-md border border-red-200 dark:border-red-900">
        <div className="bg-red-50 px-3 py-2 text-xs text-red-700 dark:bg-red-950/40 dark:text-red-300">
          Mermaid ダイアグラムを描画できませんでした
        </div>
        <pre className="overflow-x-auto bg-gray-100 p-3 text-sm dark:bg-gray-800">
          <code className="language-mermaid">{chart}</code>
        </pre>
      </div>
    );
  }

  return (
    <div
      ref={containerRef}
      role="img"
      aria-label="Mermaid diagram"
      className="mermaid-diagram my-4 flex min-h-12 max-w-full justify-center overflow-x-auto rounded-md bg-white p-3 dark:bg-gray-900 [&_svg]:h-auto [&_svg]:max-w-full"
    />
  );
}

// Markdown をレンダリングするコンポーネント
function MarkdownContent({ content }: { content: string }): React.ReactElement {
  return (
    <div className="prose prose-sm dark:prose-invert max-w-none min-w-0 break-words [overflow-wrap:anywhere]">
      <ReactMarkdown
        remarkPlugins={[remarkGfm]}
        components={{
          // 見出しのスタイリング - 既存UIのパターンに合わせる
          // eslint-disable-next-line @typescript-eslint/no-unused-vars
          h1: ({ node, ...props }) => (
            <h1
              className="text-2xl font-bold text-gray-900 dark:text-white mt-6 mb-4 pb-2 border-b-2 border-gray-200 dark:border-gray-700"
              {...props}
            />
          ),
          // eslint-disable-next-line @typescript-eslint/no-unused-vars
          h2: ({ node, ...props }) => (
            <h2
              className="text-xl font-bold text-gray-900 dark:text-white mt-5 mb-3 pb-2 border-b border-gray-200 dark:border-gray-700"
              {...props}
            />
          ),
          // eslint-disable-next-line @typescript-eslint/no-unused-vars
          h3: ({ node, ...props }) => (
            <h3
              className="text-lg font-semibold text-gray-900 dark:text-white mt-4 mb-2"
              {...props}
            />
          ),
          // eslint-disable-next-line @typescript-eslint/no-unused-vars
          h4: ({ node, ...props }) => (
            <h4
              className="text-base font-semibold text-gray-800 dark:text-gray-100 mt-3 mb-2"
              {...props}
            />
          ),
          // eslint-disable-next-line @typescript-eslint/no-unused-vars
          h5: ({ node, ...props }) => (
            <h5
              className="text-sm font-semibold text-gray-700 dark:text-gray-200 mt-3 mb-2"
              {...props}
            />
          ),
          // eslint-disable-next-line @typescript-eslint/no-unused-vars
          h6: ({ node, ...props }) => (
            <h6
              className="text-sm font-medium text-gray-600 dark:text-gray-300 mt-2 mb-1"
              {...props}
            />
          ),
          // リンクに適切なスタイルを追加
          // eslint-disable-next-line @typescript-eslint/no-unused-vars
          a: ({ node, ...props }) => (
            <a
              {...props}
              target="_blank"
              rel="noopener noreferrer"
              className="break-words [overflow-wrap:anywhere] text-blue-600 dark:text-blue-400 hover:text-blue-800 dark:hover:text-blue-300 underline"
            />
          ),
          // コードブロックのスタイリング
          // eslint-disable-next-line @typescript-eslint/no-unused-vars
          code: ({ node, className, children, ...props }) => {
            const isInline = !className;
            return isInline ? (
              <code
                className="bg-gray-100 dark:bg-gray-800 px-1 py-0.5 rounded text-sm font-mono"
                {...props}
              >
                {children}
              </code>
            ) : (
              <code className={className} {...props}>
                {children}
              </code>
            );
          },
          // プリフォーマット済みテキストのスタイリング
          // eslint-disable-next-line @typescript-eslint/no-unused-vars
          pre: ({ node, children, ...props }) => {
            const child = Children.toArray(children)[0];
            if (isValidElement<{ className?: string; children?: React.ReactNode }>(child)) {
              const language = child.props.className?.split(/\s+/).find(value => value.startsWith('language-'));
              if (language?.toLowerCase() === 'language-mermaid') {
                return <MermaidDiagram chart={String(child.props.children).replace(/\n$/, '')} />;
              }
            }
            return (
              <pre className="bg-gray-100 dark:bg-gray-800 p-3 rounded-md overflow-x-auto" {...props}>
                {children}
              </pre>
            );
          },
          // 水平線のスタイリング - より目立つように
          // eslint-disable-next-line @typescript-eslint/no-unused-vars
          hr: ({ node, ...props }) => (
            <hr className="my-8 border-t-2 border-gray-200 dark:border-gray-700" {...props} />
          ),
          // テーブルのスタイリング - 既存UIのカードスタイルに合わせる
          // eslint-disable-next-line @typescript-eslint/no-unused-vars
          table: ({ node, ...props }) => (
            <div className="overflow-x-auto my-4 -mx-2 px-2">
              <table className="min-w-full divide-y divide-gray-200 dark:divide-gray-700 border border-gray-200 dark:border-gray-700 rounded-lg" {...props} />
            </div>
          ),
          // eslint-disable-next-line @typescript-eslint/no-unused-vars
          thead: ({ node, ...props }) => (
            <thead className="bg-gray-50 dark:bg-gray-800" {...props} />
          ),
          // eslint-disable-next-line @typescript-eslint/no-unused-vars
          tbody: ({ node, ...props }) => (
            <tbody className="divide-y divide-gray-200 dark:divide-gray-700 bg-white dark:bg-gray-900" {...props} />
          ),
          // eslint-disable-next-line @typescript-eslint/no-unused-vars
          tr: ({ node, ...props }) => (
            <tr className="hover:bg-gray-50 dark:hover:bg-gray-800/50 transition-colors" {...props} />
          ),
          // eslint-disable-next-line @typescript-eslint/no-unused-vars
          th: ({ node, ...props }) => (
            <th className="px-3 py-2 text-left text-xs sm:text-sm font-semibold text-gray-900 dark:text-white whitespace-nowrap" {...props} />
          ),
          // eslint-disable-next-line @typescript-eslint/no-unused-vars
          td: ({ node, ...props }) => (
            <td className="px-3 py-2 text-xs sm:text-sm text-gray-700 dark:text-gray-300 border-t border-gray-100 dark:border-gray-800 whitespace-nowrap" {...props} />
          ),
          // リストのスタイリング
          // eslint-disable-next-line @typescript-eslint/no-unused-vars
          ul: ({ node, ...props }) => (
            <ul className="list-disc list-inside my-3 space-y-1.5 text-gray-700 dark:text-gray-300" {...props} />
          ),
          // eslint-disable-next-line @typescript-eslint/no-unused-vars
          ol: ({ node, ...props }) => (
            <ol className="list-decimal list-inside my-3 space-y-1.5 text-gray-700 dark:text-gray-300" {...props} />
          ),
          // eslint-disable-next-line @typescript-eslint/no-unused-vars
          li: ({ node, ...props }) => (
            <li className="text-gray-700 dark:text-gray-300 leading-relaxed" {...props} />
          ),
          // 引用のスタイリング - 既存の通知カードスタイルに合わせる
          // eslint-disable-next-line @typescript-eslint/no-unused-vars
          blockquote: ({ node, ...props }) => (
            <blockquote className="border-l-4 border-gray-200 dark:border-gray-700 pl-4 py-2 my-4 italic text-gray-700 dark:text-gray-300 bg-gray-50 dark:bg-gray-800/50 rounded-r" {...props} />
          ),
          // 段落のスタイリング
          // eslint-disable-next-line @typescript-eslint/no-unused-vars
          p: ({ node, ...props }) => (
            <p className="my-3 text-gray-700 dark:text-gray-300 leading-relaxed" {...props} />
          ),
        }}
      >
        {content}
      </ReactMarkdown>
    </div>
  );
}

// テキストコンテンツをレンダリングする関数
function formatTextWithLinks(text: string): React.ReactElement {
  if (!text || typeof text !== 'string') {
    return <>{text || ''}</>;
  }

  const urlRegex = /(https?:\/\/[^\s<>"'()[\]{}]+)/g;
  const parts = text.split(urlRegex);

  return (
    <>
      {parts.map((part, index) => {
        if (/^https?:\/\//.test(part)) {
          const cleanUrl = part.replace(/[.,;!?]+$/, '');
          return (
            <a
              key={index}
              href={cleanUrl}
              target="_blank"
              rel="noopener noreferrer"
              className="break-words [overflow-wrap:anywhere] text-blue-600 dark:text-blue-400 hover:text-blue-800 dark:hover:text-blue-300 underline"
            >
              {cleanUrl}
            </a>
          );
        }
        return part;
      })}
    </>
  );
}

// コンテンツをレンダリングする関数（enableMarkdown が true のときのみ Markdown 変換を行う）
function renderContent(content: string, enableMarkdown: boolean = false): React.ReactElement {
  if (!enableMarkdown || !hasMarkdownSyntax(content)) {
    return <div className="whitespace-pre-wrap break-words overflow-wrap-anywhere max-w-full">{formatTextWithLinks(content)}</div>;
  }
  return <MarkdownContent content={content} />;
}

interface CopyableMessageImageProps {
  mimeType: string;
  data: string;
  alt: string;
}

function CopyableMessageImage({ mimeType, data, alt }: CopyableMessageImageProps) {
  const [copyStatus, setCopyStatus] = useState<'idle' | 'copied' | 'error'>('idle');
  const src = `data:${mimeType};base64,${data}`;

  const handleCopy = async () => {
    try {
      if (!navigator.clipboard?.write || typeof ClipboardItem === 'undefined') {
        throw new Error('Image clipboard is not supported');
      }
      const binary = atob(data);
      const bytes = Uint8Array.from(binary, character => character.charCodeAt(0));
      const blob = new Blob([bytes], { type: mimeType });
      await navigator.clipboard.write([new ClipboardItem({ [blob.type]: blob })]);
      setCopyStatus('copied');
    } catch (error) {
      console.error('Failed to copy image:', error);
      setCopyStatus('error');
    }
    window.setTimeout(() => setCopyStatus('idle'), 2000);
  };

  return (
    <div className="group relative w-fit max-w-full">
      {/* eslint-disable-next-line @next/next/no-img-element */}
      <img
        src={src}
        alt={alt}
        className="max-h-96 w-auto max-w-full rounded-lg border border-gray-200 object-contain dark:border-gray-700"
      />
      <button
        type="button"
        onClick={() => void handleCopy()}
        aria-label={`${alt}をコピー`}
        title={copyStatus === 'copied' ? 'コピーしました' : copyStatus === 'error' ? 'コピーに失敗しました' : '画像をコピー'}
        className={`absolute right-2 top-2 flex h-8 w-8 items-center justify-center rounded-md text-white shadow-md transition-colors ${
          copyStatus === 'copied'
            ? 'bg-green-600'
            : copyStatus === 'error'
              ? 'bg-red-600'
              : 'bg-gray-900/70 hover:bg-gray-900'
        }`}
      >
        {copyStatus === 'copied' ? (
          <span aria-hidden="true">✓</span>
        ) : (
          <svg className="h-4 w-4" fill="none" stroke="currentColor" viewBox="0 0 24 24" aria-hidden="true">
            <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M8 7V5a2 2 0 012-2h8a2 2 0 012 2v10a2 2 0 01-2 2h-2" />
            <rect x="4" y="7" width="12" height="14" rx="2" strokeWidth={2} />
          </svg>
        )}
      </button>
    </div>
  );
}

function ActivityHeader({ title, timestamp, isExpanded, onToggle, hasResult, isSuccess, briefInfo, statusIndicator }: {
  title: string;
  timestamp: string;
  isExpanded: boolean;
  onToggle?: () => void;
  hasResult: boolean;
  isSuccess: boolean;
  briefInfo?: string | null;
  statusIndicator?: React.ReactNode;
}) {
  const Header = onToggle ? 'button' : 'div';
  return (
    <Header
      type={onToggle ? "button" : undefined}
      onClick={onToggle}
      aria-expanded={onToggle ? isExpanded : undefined}
      className="w-full flex items-center py-1 hover:opacity-80 transition-opacity group text-left"
    >
      {/* 細い縦線 */}
      <div className={`w-px h-4 mr-2 flex-shrink-0 ${
        hasResult
          ? isSuccess
            ? 'bg-green-400 dark:bg-green-500'
            : 'bg-red-400 dark:bg-red-500'
          : 'bg-gray-300 dark:bg-gray-600'
      }`}></div>

      {/* ツール名 */}
      <span
        className={`text-xs flex-shrink-0 max-w-[160px] truncate ${
          hasResult
            ? isSuccess
              ? 'text-green-600 dark:text-green-400'
              : 'text-red-600 dark:text-red-400'
            : 'text-gray-500 dark:text-gray-400'
        }`}
        title={title}
      >
        {title}
      </span>

      {/* 結果インジケーター */}
      {statusIndicator ?? (hasResult && (
        <span className={`ml-1 text-xs flex-shrink-0 ${
          isSuccess
            ? 'text-green-600 dark:text-green-400'
            : 'text-red-600 dark:text-red-400'
        }`}>
          {isSuccess ? '✓' : '✗'}
        </span>
      ))}

      {/* 簡易情報 */}
      {briefInfo && (
        <span className="ml-2 text-xs text-gray-400 dark:text-gray-500 truncate">
          {briefInfo}
        </span>
      )}

      {/* タイムスタンプ */}
      <span className="ml-auto text-xs text-gray-400 dark:text-gray-500 flex-shrink-0">
        {timestamp}
      </span>

      {/* 展開アイコン */}
      {onToggle && (
        <span aria-hidden="true" className="ml-2 text-xs text-gray-400 flex-shrink-0">
          {isExpanded ? '−' : '+'}
        </span>
      )}
    </Header>
  );
}

interface MessageItemProps {
  message: SessionMessage;
  toolResult?: SessionMessage; // 対応するツール結果（オプショナル）
  formatTimestamp: (timestamp: string) => string;
  fontSettings: {
    fontSize: number;
    fontFamily: string;
  };
  isClaudeAgent?: boolean;
  onStopAsyncTask?: (taskId: string) => Promise<void>;
}

function MessageItem({
  message,
  toolResult,
  formatTimestamp,
  fontSettings,
  isClaudeAgent,
  onStopAsyncTask,
}: MessageItemProps) {
  const [isExpanded, setIsExpanded] = useState(false);
  const [isThoughtExpanded, setIsThoughtExpanded] = useState(false);

  const [taskStopState, setTaskStopState] = useState<'idle' | 'stopping' | 'failed'>('idle');

  if (message.fileChanges) {
    return null;
  }

  if (message.sessionFailure) {
    const { severity, title, code, retryable } = message.sessionFailure;
    const tone = severity === 'error' ? 'danger' : 'warning';
    return (
      <div className="px-4 py-3">
        <Alert tone={tone}>
          <div className="flex flex-wrap items-center gap-2">
            <StatusPill tone={tone}>{severity === 'error' ? 'エラー' : '警告'}</StatusPill>
            <span className="font-semibold">{title}</span>
          </div>
          {message.content && <p className="whitespace-pre-wrap break-words">{message.content}</p>}
          <div className="flex flex-wrap items-center gap-2 text-xs">
            <code className="break-all">{code}</code>
            {retryable && <span>再試行できます</span>}
          </div>
        </Alert>
      </div>
    );
  }

  if (message.notice) {
    const { title, severity, action } = message.notice;
    const severityLabel = severity === 'error' ? 'エラー' : severity === 'warning' ? '警告' :
      severity === 'info' ? '情報' : '通知';
    const tone = severity === 'error' ? 'danger' : severity === 'warning' ? 'warning' : 'info';
    return (
      <div className="px-4 py-3">
        <Alert tone={tone}>
          <div className="flex flex-wrap items-center gap-2">
            <StatusPill tone={tone}>{severityLabel}</StatusPill>
            <span className="font-semibold">{title}</span>
          </div>
          {message.content && <p className="whitespace-pre-wrap">{message.content}</p>}
          {action && <a className="underline" href={action.url} target="_blank" rel="noopener noreferrer">{action.label}</a>}
        </Alert>
      </div>
    );
  }

  if (message.asyncTask) {
    const { id, name, description, summary, state, canStop } = message.asyncTask;
    const active = state === 'queued' || state === 'running' || state === 'paused';
    const labels: Record<string, string> = {
      queued: '待機中', running: '実行中', paused: '一時停止', completed: '完了',
      failed: '失敗', stopped: '停止', cancelled: 'キャンセル',
    };
    const tone = state === 'failed' ? 'danger' : state === 'completed' ? 'success' : 'neutral';
    return (
      <div className="px-4 py-3">
        <div className="flex flex-wrap items-center gap-2">
          <span className="font-semibold">{name || description || id}</span>
          {state && <StatusPill tone={tone}>{labels[state] ?? state}</StatusPill>}
          {active && canStop && onStopAsyncTask && (
            <button
              type="button"
              className="text-sm underline disabled:opacity-60"
              disabled={taskStopState === 'stopping'}
              onClick={() => {
                setTaskStopState('stopping');
                void onStopAsyncTask(id).catch(() => setTaskStopState('failed'));
              }}
            >
              {taskStopState === 'stopping' ? '停止を要求しました' : 'タスクを停止'}
            </button>
          )}
        </div>
        {description && name && <p className="whitespace-pre-wrap">{description}</p>}
        {summary && <p className="whitespace-pre-wrap">{summary}</p>}
        {active && taskStopState === 'failed' && <p role="alert">タスクを停止できませんでした</p>}
      </div>
    );
  }

  if (message.compaction) {
    const { status, summary, error } = message.compaction;
    const state = status === 'completed' ? { label: '完了', tone: 'success' } as const :
      status === 'failed' ? { label: '失敗', tone: 'danger' } as const :
      status === 'cancelled' ? { label: 'キャンセル', tone: 'neutral' } as const :
      status === 'in_progress' ? { label: '進行中', tone: 'info' } as const :
      { label: status, tone: 'neutral' } as const;
    return (
      <section aria-label="コンテキストの圧縮" className="px-4 py-0.5 sm:px-6">
        <ActivityHeader
          title="コンテキストの圧縮"
          timestamp={formatTimestamp(message.timestamp || message.time || '')}
          isExpanded={isExpanded}
          onToggle={error || summary?.length ? () => setIsExpanded(value => !value) : undefined}
          hasResult={status === 'completed' || status === 'failed'}
          isSuccess={status === 'completed'}
          statusIndicator={
            <span className="ml-2 shrink-0">
              <StatusPill tone={state.tone} progress={status === 'in_progress'}>{state.label}</StatusPill>
            </span>
          }
        />
        {isExpanded && (error || summary?.length) ? (
          <div className="ml-3 mt-1 mb-2 space-y-2 break-words text-xs">
            {error && <p className="whitespace-pre-wrap">{error}</p>}
            {!!summary?.length && <p className="whitespace-pre-wrap">{summary.join('')}</p>}
          </div>
        ) : null}
      </section>
    );
  }

  // ツール実行の場合（ツール結果も含めて表示）
  if (message.role === 'agent' && message.toolUseId) {
    const toolUse = parseToolUseContent(message.content);
    const result = toolResult ? parseToolResultContent(toolResult.content) : null;
    const isSuccess = toolResult?.status === 'success';
    const hasResult = !!toolResult;

    if (toolUse) {
      // ツールの簡易情報を抽出（具体的な input を優先し、汎用 title は表示しない）
      const getBriefInfo = (): string | null => {
        const input = toolUse.input;
        const maxLength = 40;

        // description があれば優先
        if (input.description && typeof input.description === 'string') {
          return truncateBrief(input.description, maxLength);
        }

        // ファイル系のツール
        if (input.file_path && typeof input.file_path === 'string') {
          const path = input.file_path;
          return path.length > maxLength ? '...' + path.substring(path.length - maxLength) : path;
        }

        // パターン検索系
        if (input.pattern && typeof input.pattern === 'string') {
          return truncateBrief(input.pattern, maxLength);
        }

        // コマンド系
        if (input.command && typeof input.command === 'string') {
          return truncateBrief(input.command, maxLength);
        }

        // ACP title は補助情報として使うが、"Read File" のような汎用 title は抑制する
        if (toolUse.title && typeof toolUse.title === 'string' && !isGenericToolTitle(toolUse.title, toolUse.name)) {
          return truncateBrief(toolUse.title, maxLength);
        }

        return getToolResultBrief(result, toolResult?.content, maxLength);
      };

      const briefInfo = getBriefInfo();
      const inputForDisplay = visibleToolInput(toolUse.input);
      const hasInput = hasObjectEntries(inputForDisplay);

      return (
        <div className="px-4 sm:px-6 py-0.5">
          <ActivityHeader
            title={toolUse.name}
            timestamp={formatTimestamp(message.timestamp || message.time || '')}
            isExpanded={isExpanded}
            onToggle={() => setIsExpanded(value => !value)}
            hasResult={hasResult}
            isSuccess={isSuccess}
            briefInfo={briefInfo}
          />

          {/* 展開された詳細 */}
          {isExpanded && (
            <div className="ml-3 mt-1 mb-2 text-xs">
              {/* ツール入力 */}
              {hasInput && (
                <div className="mb-2">
                  <div className="font-semibold text-gray-700 dark:text-gray-300 mb-1">Input:</div>
                  <pre className="bg-gray-50 dark:bg-gray-800 p-2 rounded text-gray-600 dark:text-gray-400 overflow-x-auto">
                    {JSON.stringify(inputForDisplay, null, 2)}
                  </pre>
                </div>
              )}

              {/* ツール結果 */}
              {hasResult && (
                <div>
                  <div className={`font-semibold mb-1 ${
                    isSuccess
                      ? 'text-green-700 dark:text-green-300'
                      : 'text-red-700 dark:text-red-300'
                  }`}>
                    {isSuccess ? 'Result:' : 'Error:'}
                  </div>
                  <pre className={`p-2 rounded overflow-x-auto ${
                    isSuccess
                      ? 'bg-green-50 dark:bg-green-900/20 text-green-700 dark:text-green-300'
                      : 'bg-red-50 dark:bg-red-900/20 text-red-700 dark:text-red-300'
                  }`}>
                    {result?.error || result?.result || toolResult.content}
                  </pre>
                </div>
              )}
              {message.diffs?.map((diff, fileIndex) => (
                <section key={fileIndex} aria-label={diff.path} className="my-2 rounded border border-gray-200 dark:border-gray-700">
                  <div className="break-all px-2 py-1 font-mono">
                    {diff.renamedFrom && <>{diff.renamedFrom} → </>}{diff.path}
                    {diff.change && <span className="ml-2 font-sans">
                      {{ added: '追加', deleted: '削除', renamed: '名前変更', modified: '変更' }[diff.change]}
                    </span>}
                  </div>
                  {diff.binary && <p className="px-2 py-1">バイナリファイル</p>}
                  {diff.raw && <pre className="max-h-80 overflow-auto px-2 py-1">{diff.raw}</pre>}
                  {diff.truncated && <p className="px-2 py-1">差分の一部を表示しています</p>}
                  {diff.hunks && (
                    <div className="max-h-80 overflow-auto font-mono">
                      {diff.hunks.map((hunk, hunkIndex) => (
                        <div key={hunkIndex}>
                          <div className="whitespace-pre bg-gray-100 px-2 py-1 dark:bg-gray-800">{hunk.header}</div>
                          {hunk.lines.map((line, lineIndex) => (
                            <div key={lineIndex} data-change={line.kind} className={`min-w-max whitespace-pre px-2 ${
                              line.kind === 'added' ? 'bg-green-50 dark:bg-green-950' :
                              line.kind === 'removed' ? 'bg-red-50 dark:bg-red-950' : ''
                            }`}>{line.text}</div>
                          ))}
                        </div>
                      ))}
                    </div>
                  )}
                </section>
              ))}
            </div>
          )}
          {toolResult?.images && toolResult.images.length > 0 && (
            <div className="ml-3 mt-2 mb-2 grid grid-cols-1 gap-2 sm:grid-cols-2">
              {toolResult.images.map((image, index) => (
                <CopyableMessageImage
                  key={`${image.mimeType}:${index}`}
                  mimeType={image.mimeType}
                  data={image.data}
                  alt={`Agent output image ${index + 1}`}
                />
              ))}
            </div>
          )}
        </div>
      );
    }
  }

  // スタンドアロンの tool_result（parentToolUseId なし）
  if (message.role === 'tool_result') {
    const isSuccess = message.status === 'success';
    const contentPreview =
      message.content.length > 60
        ? message.content.substring(0, 60) + '...'
        : message.content;

    return (
      <div className="px-4 sm:px-6 py-0.5">
        <button
          onClick={() => setIsExpanded(!isExpanded)}
          className="w-full flex items-center py-1 hover:opacity-80 transition-opacity group text-left"
        >
          {/* 細い縦線 */}
          <div className={`w-px h-4 mr-2 flex-shrink-0 ${
            isSuccess
              ? 'bg-green-400 dark:bg-green-500'
              : 'bg-red-400 dark:bg-red-500'
          }`}></div>

          {/* ステータスアイコン */}
          <span className={`text-xs flex-shrink-0 ${
            isSuccess
              ? 'text-green-600 dark:text-green-400'
              : 'text-red-600 dark:text-red-400'
          }`}>
            {isSuccess ? '✓' : '✗'}
          </span>

          {/* 内容プレビュー */}
          <span className="ml-2 text-xs text-gray-400 dark:text-gray-500 truncate">
            {contentPreview}
          </span>

          {/* タイムスタンプ */}
          <span className="ml-auto text-xs text-gray-400 dark:text-gray-500 flex-shrink-0">
            {formatTimestamp(message.timestamp || message.time || '')}
          </span>

          {/* 展開アイコン */}
          <span className="ml-2 text-xs text-gray-400 flex-shrink-0">
            {isExpanded ? '−' : '+'}
          </span>
        </button>

        {/* 展開された詳細 */}
        {isExpanded && (
          <div className="ml-3 mt-1 mb-2 text-xs">
            <pre className={`p-2 rounded overflow-x-auto whitespace-pre-wrap break-words ${
              isSuccess
                ? 'bg-green-50 dark:bg-green-900/20 text-green-700 dark:text-green-300'
                : 'bg-red-50 dark:bg-red-900/20 text-red-700 dark:text-red-300'
            }`}>
              {message.content}
            </pre>
          </div>
        )}
      </div>
    );
  }

  // 質問メッセージの場合（将来の拡張用）
  if (message.type === 'question') {
    return (
      <div className="px-4 sm:px-6 py-4 bg-blue-50 dark:bg-blue-900/20 border-l-4 border-blue-500">
        <div className="flex items-start space-x-2">
          <div className="flex-shrink-0">
            <svg className="w-6 h-6 text-blue-600 dark:text-blue-400" fill="currentColor" viewBox="0 0 24 24">
              <path d="M12 2C6.48 2 2 6.48 2 12s4.48 10 10 10 10-4.48 10-10S17.52 2 12 2zm1 15h-2v-2h2v2zm0-4h-2V7h2v6z"/>
            </svg>
          </div>
          <div className="flex-1 min-w-0">
            <div className="flex items-center space-x-2 mb-2">
              <span className="text-sm font-medium text-blue-700 dark:text-blue-300">
                ❓ Question
              </span>
              <span className="text-xs text-gray-500 dark:text-gray-400">
                {formatTimestamp(message.timestamp || message.time || '')}
              </span>
            </div>
            <div className="text-gray-700 dark:text-gray-300">
              {renderContent(message.content, isClaudeAgent)}
            </div>
          </div>
        </div>
      </div>
    );
  }

  // 通常のメッセージ (ユーザー or アシスタント)
  const role = message.role === 'assistant' || message.role === 'agent' ? 'agent' : message.role;

  return (
    <div className="px-4 sm:px-6 py-4">
      <div className="flex items-start space-x-2 sm:space-x-3">
        <div className="flex-shrink-0">
          <div className={`w-7 h-7 sm:w-8 sm:h-8 rounded-full flex items-center justify-center ${
            role === 'user'
              ? 'bg-blue-500 text-white'
              : 'bg-purple-500 text-white'
          }`}>
            {role === 'user' ? (
              <svg className="w-3 h-3 sm:w-4 sm:h-4" fill="currentColor" viewBox="0 0 24 24">
                <path d="M12 12c2.21 0 4-1.79 4-4s-1.79-4-4-4-4 1.79-4 4 1.79 4 4 4zm0 2c-2.67 0-8 1.34-8 4v2h16v-2c0-2.66-5.33-4-8-4z"/>
              </svg>
            ) : (
              <svg className="w-3 h-3 sm:w-4 sm:h-4" fill="currentColor" viewBox="0 0 24 24">
                <path d="M12 2C6.48 2 2 6.48 2 12s4.48 10 10 10 10-4.48 10-10S17.52 2 12 2zm-2 15l-5-5 1.41-1.41L10 14.17l7.59-7.59L19 8l-9 9z"/>
              </svg>
            )}
          </div>
        </div>
        <div className="flex-1 min-w-0">
          <div className="flex items-center space-x-1 sm:space-x-2 mb-2">
            <span className="text-sm font-medium text-gray-900 dark:text-white">
              {role === 'user' ? 'You' : 'AgentAPI'}
            </span>
            <span className="text-xs text-gray-500 dark:text-gray-400">
              {formatTimestamp(message.timestamp || message.time || '')}
            </span>
          </div>

          {/* ACP agent thought — subtle collapsible link before the main content */}
          {message.thought && role !== 'user' && (
            <div className="mb-1">
              <button
                onClick={() => setIsThoughtExpanded(!isThoughtExpanded)}
                className="text-[11px] text-gray-400 dark:text-gray-600 hover:text-gray-500 dark:hover:text-gray-500 transition-colors"
              >
                💭 {isThoughtExpanded ? '思考を隠す' : '思考を表示'}
              </button>
              {isThoughtExpanded && (
                <div className="mt-1 pl-2 border-l border-gray-200 dark:border-gray-700 text-xs text-gray-400 dark:text-gray-500 italic leading-relaxed">
                  <div className="whitespace-pre-wrap break-words">{message.thought}</div>
                </div>
              )}
            </div>
          )}

          <div
            className={`text-gray-700 dark:text-gray-300 ${
              fontSettings.fontFamily === 'monospace' ? 'font-mono' : ''
            }`}
            style={{ fontSize: `${fontSettings.fontSize}px` }}
          >
            {renderContent(message.content, isClaudeAgent)}
          </div>
          {message.images && message.images.length > 0 && (
            <div className="mt-3 grid grid-cols-1 gap-2 sm:grid-cols-2">
              {message.images.map((image, index) => (
                <CopyableMessageImage
                  key={`${image.mimeType}:${index}`}
                  mimeType={image.mimeType}
                  data={image.data}
                  alt={`Message image ${index + 1}`}
                />
              ))}
            </div>
          )}
        </div>
      </div>
    </div>
  );
}

// Custom comparison function for React.memo
function areEqual(prevProps: MessageItemProps, nextProps: MessageItemProps): boolean {
  // Compare message object - only the fields that affect rendering
  const messageEqual =
    prevProps.message.id === nextProps.message.id &&
    prevProps.message.role === nextProps.message.role &&
    prevProps.message.content === nextProps.message.content &&
    prevProps.message.thought === nextProps.message.thought &&
    JSON.stringify(prevProps.message.images) === JSON.stringify(nextProps.message.images) &&
    prevProps.onStopAsyncTask === nextProps.onStopAsyncTask &&
    JSON.stringify(prevProps.message.asyncTask) === JSON.stringify(nextProps.message.asyncTask) &&
    JSON.stringify(prevProps.message.compaction) === JSON.stringify(nextProps.message.compaction) &&
    JSON.stringify(prevProps.message.fileChanges) === JSON.stringify(nextProps.message.fileChanges) &&
    JSON.stringify(prevProps.message.sessionFailure) === JSON.stringify(nextProps.message.sessionFailure) &&
    prevProps.message.diffs === nextProps.message.diffs &&
    JSON.stringify(prevProps.message.notice) === JSON.stringify(nextProps.message.notice) &&
    prevProps.message.type === nextProps.message.type &&
    prevProps.message.toolUseId === nextProps.message.toolUseId &&
    prevProps.message.parentToolUseId === nextProps.message.parentToolUseId &&
    prevProps.message.timestamp === nextProps.message.timestamp &&
    prevProps.message.time === nextProps.message.time &&
    prevProps.message.status === nextProps.message.status;

  // Compare toolResult if present
  const toolResultEqual =
    prevProps.toolResult?.id === nextProps.toolResult?.id &&
    prevProps.toolResult?.content === nextProps.toolResult?.content &&
    prevProps.toolResult?.status === nextProps.toolResult?.status &&
    JSON.stringify(prevProps.toolResult?.images) === JSON.stringify(nextProps.toolResult?.images);

  // Compare fontSettings
  const fontSettingsEqual =
    prevProps.fontSettings.fontSize === nextProps.fontSettings.fontSize &&
    prevProps.fontSettings.fontFamily === nextProps.fontSettings.fontFamily;

  // Compare other props
  const otherPropsEqual =
    prevProps.isClaudeAgent === nextProps.isClaudeAgent;

  // formatTimestamp is a function - we assume it's stable
  // (they should be wrapped with useCallback in the parent component)

  return messageEqual && toolResultEqual && fontSettingsEqual && otherPropsEqual;
}

// Export memoized component
export default memo(MessageItem, areEqual);
