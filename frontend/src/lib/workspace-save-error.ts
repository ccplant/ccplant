export function workspaceSaveError(error: unknown): string {
  if (!(error instanceof Error)) return 'ワークスペースの保存に失敗しました'
  switch (error.message) {
    case 'session context templates are unavailable':
      return 'この環境ではワークスペースの保存が有効になっていません。'
    case 'template_unsupported':
      return 'このセッションの実行先ではワークスペースの保存に対応していません。'
    case 'template_not_portable':
      return 'このセッションのスナップショットを読み込めませんでした。'
    case 'snapshot_unavailable':
      return '保存に必要なスナップショットがありません。'
    case 'session is busy':
      return 'セッションの処理が完了してから再試行してください。'
    case 'failed to checkpoint session':
      return 'セッションの状態を記録できませんでした。'
    case 'failed to preserve template snapshot':
      return 'スナップショットを保存できませんでした。時間をおいて再試行してください。'
    default:
      return error.message
  }
}
