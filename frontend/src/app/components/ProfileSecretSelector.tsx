import { useState } from 'react'
import type { SettingsSecret } from '@/types/settings'

export function ProfileSecretSelector({ secrets, ids, selections, onChange }: {
  secrets: SettingsSecret[]
  ids: string[]
  selections: Record<string, string[]>
  onChange: (ids: string[], selections: Record<string, string[]>) => void
}) {
  const [query, setQuery] = useState('')
  const search = query.trim().toLowerCase()
  const matches = secrets.map(secret => ({
    secret,
    keys: secret.keys.filter(key => key.toLowerCase().includes(search)),
  })).filter(({ keys }) => !search || keys.length)

  // undefined selects the entire secret, including keys added later.
  function select(id: string, keys?: string[]) {
    const next = { ...selections }
    if (keys?.length) next[id] = keys
    else delete next[id]
    const remaining = ids.filter(value => value !== id)
    onChange(keys?.length === 0 ? remaining : [...remaining, id], next)
  }

  return <div className="space-y-2 text-sm">
    <input type="search" aria-label="キー名で検索" placeholder="キー名で検索" value={query}
      onChange={event => setQuery(event.target.value)}
      onKeyDown={event => { if (event.key === 'Enter') event.preventDefault() }}
      className="w-full rounded-lg border bg-transparent px-3 py-2" />
    {!matches.length && <p role="status">一致するキーがありません。</p>}
    {matches.map(({ secret, keys }) => {
      const { id, name } = secret
      const selected = ids.includes(id)
      const subset = selections[id]
      const active = selected ? subset ?? secret.keys : []
      const activeKeys = new Set(active)
      const available = new Set(secret.keys)
      const missing = active.filter(key => !available.has(key))
      return <div key={id} className="rounded-lg border p-3">
        <label className="flex cursor-pointer items-center gap-3">
          <input type="checkbox" checked={selected && !subset}
            ref={node => { if (node) node.indeterminate = selected && !!subset }}
            onChange={() => select(id, selected && !subset ? [] : undefined)} />
          <span className="min-w-0 flex-1 break-all font-medium">{name}</span>
          <span className="shrink-0 text-xs">{selected && !subset ? '全キー' : active.length + ' / ' + secret.keys.length + ' 選択'}</span>
        </label>
        {subset && <button type="button" className="mt-2 text-xs underline" onClick={() => select(id, [])}>選択を解除</button>}
        <details key={search ? 'search' : 'browse'} open={!!search || secret.keys.length === 1} className="mt-2">
          <summary className="cursor-pointer text-xs">キーを選択（{keys.length}件）</summary>
          <div className="mt-2 max-h-56 overflow-y-auto">
            {keys.map(key => <label key={key} className="flex cursor-pointer items-center gap-3 py-2">
              <input type="checkbox" checked={activeKeys.has(key)} onChange={() => select(id,
                activeKeys.has(key) ? active.filter(value => value !== key) : [...active, key])} />
              <code className="break-all">{key}</code>
            </label>)}
          </div>
        </details>
        {missing.map(key => <button type="button" key={key} className="block break-all underline"
          onClick={() => select(id, active.filter(value => value !== key))}>削除済みのキーを解除（{key}）</button>)}
      </div>
    })}
  </div>
}
