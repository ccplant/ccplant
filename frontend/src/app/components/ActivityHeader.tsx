import type { ReactNode } from 'react';

export default function ActivityHeader({ title, timestamp, isExpanded, onToggle, hasResult, isSuccess, briefInfo, wrapBrief, statusIndicator }: {
  title: string;
  timestamp: string;
  isExpanded: boolean;
  onToggle?: () => void;
  hasResult: boolean;
  isSuccess: boolean;
  briefInfo?: string | null;
  wrapBrief?: boolean;
  statusIndicator?: ReactNode;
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
      {!statusIndicator && hasResult && (
        <span className={`ml-1 text-xs flex-shrink-0 ${
          isSuccess
            ? 'text-green-600 dark:text-green-400'
            : 'text-red-600 dark:text-red-400'
        }`}>
          {isSuccess ? '✓' : '✗'}
        </span>
      )}

      {/* 簡易情報 */}
      {briefInfo && (
        <span className={`ml-2 min-w-0 text-xs text-gray-400 dark:text-gray-500 ${wrapBrief ? '[overflow-wrap:anywhere]' : 'truncate'}`} title={briefInfo}>
          {briefInfo}
        </span>
      )}

      {statusIndicator}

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
