export function retryTime(response: Response): number {
  const seconds = Number(response.headers.get('Retry-After'))
  return Date.now() + (Number.isSafeInteger(seconds) && seconds > 0 && seconds <= 86400 ? seconds : 10) * 1000
}

export function authFailureMessage(status: number, retryAt: number): string {
  if (status === 403) return 'アクセス権限がありません。管理者にお問い合わせください。'
  const reason = status === 429 ? 'GitHub API の利用上限に達しました。' : '現在、認証サービスに接続できません。'
  return reason + new Date(retryAt).toLocaleString('ja-JP', { timeZone: 'Asia/Tokyo' }) + '（日本時間）以降に再試行してください。'
}
