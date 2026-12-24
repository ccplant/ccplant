import Link from 'next/link'

export default function SessionChatHeading({ sessionId }: { sessionId?: string | null }) {
  return (
    <>
      <Link
        href="/chats"
        className="flex items-center space-x-1 sm:space-x-2 px-2 py-1 text-xs sm:text-sm text-gray-600 dark:text-gray-400 hover:text-gray-900 dark:hover:text-white hover:bg-gray-100 dark:hover:bg-gray-800 rounded-md transition-colors"
        title="Go to Conversations"
      >
        <svg className="w-3 h-3 sm:w-4 sm:h-4" fill="none" stroke="currentColor" viewBox="0 0 24 24">
          <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M15 19l-7-7 7-7" />
        </svg>
        <span className="hidden sm:inline">Conversations</span>
      </Link>
      <div>
        <h2 className="text-sm sm:text-base font-semibold text-gray-900 dark:text-white">
          <span className="inline">Chat</span>
          {sessionId && (
            <span className="ml-2 text-xs font-normal text-gray-500 dark:text-gray-400 inline">
              #{sessionId.substring(0, 6)}
            </span>
          )}
        </h2>
      </div>
    </>
  )
}
