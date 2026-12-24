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
- Session 一覧と同じ gray canvas / surface、blue accent、角丸の rail を使う。resource ごとに別のブランド色を持ち込まない。
- mobile は左右 16px、row 内操作は本文の下、操作 target は 44px 以上を基準にする。
- mobile の TopBar と resource navigation がすでに画面名を示すため、`PageIntro` の重複見出しと説明は表示せず、必要な操作だけを一覧の前に置く。
- resource の先頭に装飾用の箱付きアイコンを並べない。Session row と同様、状態・タイトル・補助情報を最短の走査線で読める構造にする。
- 44px の mobile target、`:focus-visible`、reduced motion、light/dark を primitive 側で保証する。
- プロダクト固有の情報は primitive の children として構成し、resource ごとの巨大な variant は作らない。

## Adoption rule

新しく追加する resource の一覧・詳細・作成画面は、この design system を標準の UI 契約として使います。`cc-page` / `cc-page__content` と `PageIntro` をページの骨格にし、一覧、状態、タグ、通知、空状態、操作には下記の primitive を使ってください。既存 primitive で表現できない共通パターンは、画面内に別の component system を作らず `frontend/src/design-system` 側を先に拡張します。

Addon も同じ情報構造を使いますが、独立 origin のため React primitive は import しません。build 時に framework-free CSS を vendor し、同名の `cc-*` class contract を使用します。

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
const appearanceTokens = new Set([
  '--cc-color-canvas', '--cc-color-surface', '--cc-color-surface-subtle',
  '--cc-color-text', '--cc-color-text-muted', '--cc-color-border',
  '--cc-color-border-strong', '--cc-color-accent', '--cc-color-accent-hover',
  '--cc-color-accent-soft', '--cc-color-on-accent', '--cc-color-info',
  '--cc-color-success', '--cc-color-warning', '--cc-color-danger',
  '--cc-radius-control', '--cc-radius-surface', '--cc-focus-ring',
])

if (message.type === 'ccplant.addon.ready' && message.appearance?.version === 1) {
  document.documentElement.dataset.theme = message.appearance.color_scheme
  for (const [name, value] of Object.entries(message.appearance.tokens)) {
    if (appearanceTokens.has(name) && typeof value === 'string') {
      document.documentElement.style.setProperty(name, value)
    }
  }
}
```

値は見た目だけのスナップショットで、credential やユーザー情報を含みません。Addon は appearance の値から権限を推測せず、操作権限には従来どおり `capabilities` だけを使います。

## Evolution

既存 token の意味を変更せず追加で拡張します。削除や意味変更が必要な場合は design-system version を上げ、addon の vendored CSS と ready payload を同時に移行します。画面固有の Tailwind class を新しい resource へ複製する前に、primitive で表現できない理由を確認します。
