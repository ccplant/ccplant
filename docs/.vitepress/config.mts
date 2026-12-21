import { defineConfig } from 'vitepress'

export default defineConfig({
  lang: 'ja-JP',
  title: 'ccplant',
  description: 'AI coding agentsを、どこからでも安全に動かすためのオープンソース基盤。',
  base: process.env.DOCS_BASE ?? '/ccplant/',
  cleanUrls: true,
  vite: {
    // Reuse the approved runtime brand assets instead of maintaining docs-only copies.
    publicDir: '../frontend/public'
  },
  lastUpdated: true,
  head: [
    ['meta', { name: 'theme-color', content: '#07130d' }],
    ['meta', { property: 'og:type', content: 'website' }],
    ['meta', { property: 'og:title', content: 'ccplant — Your agents, always within reach.' }],
    ['meta', { property: 'og:description', content: 'AI coding agentsを、どこからでも安全に動かすためのオープンソース基盤。' }]
  ],
  themeConfig: {
    logo: {
      light: '/brand/ccplant-logo-light.svg',
      dark: '/brand/ccplant-logo-approved.png',
      alt: 'ccplant'
    },
    siteTitle: 'ccplant',
    nav: [
      { text: 'ガイド', link: '/guide/getting-started' },
      { text: 'アーキテクチャ', link: '/guide/architecture' },
      { text: '運用', link: '/guide/deployment' },
      { text: 'GitHub', link: 'https://github.com/ccplant/ccplant' }
    ],
    sidebar: [
      {
        text: 'はじめる',
        items: [
          { text: 'ccplantとは', link: '/guide/what-is-ccplant' },
          { text: 'クイックスタート', link: '/guide/getting-started' }
        ]
      },
      {
        text: 'ユーザーガイド',
        items: [
          { text: 'エージェント向け操作ガイド', link: '/guide/agent-operations' },
          { text: 'セッションを操作する', link: '/guide/user-sessions' },
          { text: '設定・プロファイル・保存先', link: '/guide/user-settings' },
          { text: 'スケジュール・Webhook・Slack・Addon', link: '/guide/user-automation' },
          { text: 'リソースを移行する', link: '/guide/user-transfer' },
          { text: 'CLI の接続設定', link: '/guide/cli-config' }
        ]
      },
      {
        text: '開発・運用',
        items: [
          { text: 'ローカルで起動・開発', link: '/guide/local-development' },
          { text: 'アーキテクチャ', link: '/guide/architecture' },
          { text: 'デプロイ', link: '/guide/deployment' },
          { text: 'Addon開発', link: '/guide/addons' },
          { text: 'Design system', link: '/guide/design-system' },
          { text: 'Session Manager', link: '/guide/session-manager' },
          { text: 'Workload Identity', link: '/guide/session-manager-workload-identity' }
        ]
      }
    ],
    socialLinks: [{ icon: 'github', link: 'https://github.com/ccplant/ccplant' }],
    search: { provider: 'local' },
    editLink: {
      pattern: 'https://github.com/ccplant/ccplant/edit/main/docs/:path',
      text: 'GitHubでこのページを編集'
    },
    lastUpdated: { text: '最終更新' },
    outline: { label: 'このページの内容', level: [2, 3] },
    docFooter: { prev: '前へ', next: '次へ' },
    returnToTopLabel: '先頭へ戻る',
    sidebarMenuLabel: 'メニュー',
    darkModeSwitchLabel: 'テーマ'
  },
  sitemap: { hostname: 'https://ccplant.github.io/ccplant/' }
})
