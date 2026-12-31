import { redirect } from 'next/navigation'

interface RepositoryChatsPageProps {
  params: Promise<{ repo_fullname: string }>
}

export default async function RepositoryChatsPage({ params }: RepositoryChatsPageProps) {
  // Next.js preserves encoded path delimiters such as %2F in dynamic params.
  const { repo_fullname } = await params
  const query = new URLSearchParams({ tag: `repository:${decodeURIComponent(repo_fullname)}` })
  redirect(`/chats?${query}`)
}
