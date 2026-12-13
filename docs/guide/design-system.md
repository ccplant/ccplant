# ccplant design system

ccplant の UI は Session 画面の情報構造を基準にします。主役はカードの装飾ではなく、リソースの状態、文脈、次の操作を同じ走査線上で読める **resource rail** です。

## Layers

```text
semantic tokens (--cc-color-*, radius, focus, spacing)
  ├─ framework-free class contract (.cc-resource-row, .cc-action, ...)
  │    └─ independently deployed addon (vendored CSS)
  └─ React primitives (ResourceRow, StatusPill, Alert, ...)
       └─ Session / Schedule / Webhook / Workspace / Addon screens
```

実装の source of truth は `frontend/src/design-system/ccplant.css` と `frontend/src/design-system/components.tsx` です。React コンポーネントは ccplant 本体向け、CSS class と custom property はフレームワークに依存しない公開面です。

## Principles

- 状態は色だけで伝えず、短いラベルと status dot を併用する。
- 同種リソースは `ResourceList` と `ResourceRow` で並べ、タイトル、状態、補助情報、操作の順序を固定する。
- primary action は各 row に原則 1 個。破壊操作は常時強調しない。
- surface の影は浮遊 UI に限定し、通常の一覧は border で階層を示す。
- 44px の mobile target、`:focus-visible`、reduced motion、light/dark を primitive 側で保証する。
- プロダクト固有の情報は primitive の children として構成し、resource ごとの巨大な variant は作らない。

## Core usage

```tsx
import { ResourceList, ResourceRow, StatusPill, actionClass } from '@/design-system'

<ResourceList aria-label="Schedules">
  <ResourceRow actions={<a className={actionClass('primary')}>開く</a>}>
    <h2>Daily review</h2>
    <StatusPill tone="success">Active</StatusPill>
  </ResourceRow>
</ResourceList>
```

Available primitives are `PageIntro`, `ResourceList`, `ResourceRow`, `StatusPill`, `Tag`, `Alert`, `EmptyState`, and `actionClass`.

## Addon usage

Addon は独立 origin と restrictive CSP を維持し、ccplant の stylesheet を実行時に読み込みません。リリース時に `ccplant.css` を自分の static artifact へ vendor し、trusted shell の `ccplant.addon.ready` に含まれる `appearance.tokens` を allowlist のまま適用します。

```ts
if (message.type === 'ccplant.addon.ready' && message.appearance?.version === 1) {
  document.documentElement.dataset.theme = message.appearance.color_scheme
  for (const [name, value] of Object.entries(message.appearance.tokens)) {
    if (name.startsWith('--cc-') && typeof value === 'string') {
      document.documentElement.style.setProperty(name, value)
    }
  }
}
```

値は見た目だけのスナップショットで、credential やユーザー情報を含みません。Addon は appearance の値から権限を推測せず、操作権限には従来どおり `capabilities` だけを使います。

## Evolution

既存 token の意味を変更せず追加で拡張します。削除や意味変更が必要な場合は design-system version を上げ、addon の vendored CSS と ready payload を同時に移行します。画面固有の Tailwind class を新しい resource へ複製する前に、primitive で表現できない理由を確認します。
