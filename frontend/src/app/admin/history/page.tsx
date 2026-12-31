'use client'

import { useCallback, useEffect, useState } from 'react'
import { createCurrentDeploymentAgentAPIProxyClient } from '@/lib/agentapi-proxy-client'
import { AdminSettingsDocument, AdminSettingsVersion } from '@/types/admin-settings'
import { useToast } from '@/contexts/ToastContext'
import {
  ItemList,
  ItemListEmpty,
  ItemListRow,
  RowAction,
  SettingsPageHeader,
  StatusBadge,
} from '@/components/settings'

export default function AdminHistoryPage() {
  const [current, setCurrent] = useState<AdminSettingsDocument | null>(null)
  const [versions, setVersions] = useState<AdminSettingsVersion[]>([])
  const [busy, setBusy] = useState<number | null>(null)
  const { showToast } = useToast()

  const load = useCallback(async () => {
    const client = createCurrentDeploymentAgentAPIProxyClient()
    const [document, history] = await Promise.all([
      client.getAdminSettings(),
      client.listAdminSettingsVersions(),
    ])
    setCurrent(document)
    setVersions(history.versions)
  }, [])

  useEffect(() => {
    load().catch((error) => console.error('Failed to load admin settings history', error))
  }, [load])

  const restore = async (version: number) => {
    if (!current || !window.confirm(`第${version}版の内容を新しい版として履歴に保存しますか？稼働設定は変わりません。`)) return
    setBusy(version)
    try {
      const client = createCurrentDeploymentAgentAPIProxyClient()
      const old = await client.getAdminSettings(version)
      const saved = await client.updateAdminSettings({ base_version: current.version, sections: old.sections })
      setCurrent(saved)
      try {
        await load()
      } catch {
        showToast(`第${saved.version}版を保存しました。稼働設定は変わりません。履歴を再読み込みしてください。`, 'warning')
        return
      }
      showToast(`第${version}版の内容を第${saved.version}版として保存しました。稼働設定は変わりません。`, 'success')
    } catch {
      showToast('復元に失敗しました', 'error')
    } finally {
      setBusy(null)
    }
  }

  return (
    <>
      <SettingsPageHeader
        title="変更履歴"
        description="復元すると過去の内容を新しい版として履歴に保存します。秘密値は現在の値を維持し、稼働設定は変わりません。"
      />

      <ItemList>
        {versions.length === 0 && <ItemListEmpty>変更履歴がありません</ItemListEmpty>}
        {versions.map((item) => (
          <ItemListRow
            key={item.version}
            name={`第${item.version}版`}
            meta={new Date(item.updated_at).toLocaleString()}
            badges={current?.version === item.version && <StatusBadge tone="green">最新の保存版</StatusBadge>}
            actions={
              <RowAction
                onClick={() => restore(item.version)}
                disabled={current?.version === item.version || busy !== null}
              >
                {busy === item.version ? '復元中...' : 'この内容を復元'}
              </RowAction>
            }
          />
        ))}
      </ItemList>
    </>
  )
}
