'use client'

import { SettingsPageHeader } from '@/components/settings'
import StorageManager from '../../../components/StorageManager'
import { useSettingsScope } from '../../SettingsScopeContext'

export default function StorageSettingsPage() {
  const { scopeKind, scopeId } = useSettingsScope()
  return <section>
    <StorageManager
      key={scopeKind === 'team' ? scopeId : 'personal'}
      scope={scopeKind === 'team' ? 'team' : 'user'}
      team_id={scopeKind === 'team' ? scopeId : undefined}
      header={action => <SettingsPageHeader
        title="Storage"
        description="セッションプロファイルで利用する Storage を管理します。"
        action={action}
      />}
    />
  </section>
}
