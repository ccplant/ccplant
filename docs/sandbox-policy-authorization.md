# Sandbox Policy の認可（#1008）

登録元は `internal/app/router.go`。インタラクティブ認証、個人 API キー、名前付き個人・チームトークンを認証した時点で、`attachStoragePrincipal` が権限と所属を固定する。個人は所有者本人、チームは所属者に限定し、チームサービスの個人操作は拒否する。通常の CRUD に管理者の越境例外はない。所属解除とトークン失効は次の認証から反映する。実行中のリクエストは主体を維持し、キャンセル後の許可証を拒否する。

| 入口・主体 | 従来の判定 | 操作別許可証の発行と消費 | テスト |
|---|---|---|---|
| POST /sandbox-policies、本人・所属チーム | session:create と canCreate | PolicyCreate を新規 ID に発行し Create で照合 | TestSandboxPolicyPermissions |
| GET /sandbox-policies、本人・所属チーム | session:read と所有者・チーム検索 | list を要求し、各候補の PolicyList を応答と件数の確定前に照合 | TestSandboxPolicyPermissions |
| GET /sandbox-policies/:id、本人・所属チーム | session:read と canAccess | PolicyRead を発行し URL と保存行を照合 | TestSandboxDomainTeamScope |
| PUT /sandbox-policies/:id、本人・所属チーム | session:create と canModify | PolicyUpdate を編集前に発行し Update で現行行と照合 | TestSandboxPolicyUpdateFencesStaleAndForeignRequests |
| DELETE /sandbox-policies/:id、本人・所属チーム | sandbox_policy:delete | CleanupGrant を DeletePolicy で照合して集計を回収 | TestSandboxDomainPolicyTransferAndDelete |
| POST /resources/transfer と互換パス、dry-run | sandbox_policy:transfer と canModify | RebindGrant で移譲先も検証し、実行時は TransferSandboxPolicy で再照合。チームから個人への移譲は管理者かつ操作権限が必要 | TestSandboxDomainPolicyTransferAndDelete |
| Profile 作成・更新・履歴復元、/start と dry-run、署名付き起動 | Profile とセッションの各操作の認可 | PolicyAssign で直接指定・設定内の ID と保存先を照合。実起動直前に再読込 | TestSandboxPolicyPermissions、TestSandboxPolicyGrant |
| Manager の起動、再開、stock 適用 | サーバー確定済みセッション | resolveSandboxParams は確定済みの版を使い、再解決時は所有先不一致を deny-all にする | TestSandboxPolicyGrant |
| /domains と /domains/ignored、collector、内部 RPC | Domain の独立権限 | [Domain の許可証と公開境界](sandbox-domain-authorization-design.md)を維持 | TestSandboxDomainPermissions、TestSandboxDomainPublicationFencesTransferAndReplacement |

Webhook やスケジュールの実行主体には割当だけを委任する。共有リンク、コールバックに直接 CRUD はない。移譲時に参照元は移さず、異なる所有スコープからの再割当を拒否する。Profile と Policy は独立した保存先なので、割当後も起動時に再検証する。

専用テーブルは `agentapi_sandbox_policies`。旧 ConfigMap の所有者とチームは保存済み annotation を優先し、欠落時は保存 JSON を使う。要求の入力から所有者を補わない。更新の競合は作成日時・更新日時・所有者と ConfigMap の resourceVersion で検出する。

権限版 10 未満の復元でのみ旧 session:read を list/read、session:create を create/update/assign に展開する。削除と移譲には版 5 の境界が残る。TestSandboxPolicyPermissionVersion は保存形式の境界を検証する。公開 API が発行する現行トークンは明示権限だけで操作する。

`verification/sandbox_domain_authorization/verify.sh` の SandboxPolicyAuthorization は旧版復元、所有者・所属判定と許可証消費をモデル化する。operation は型引数、request は認証スナップショット、target と scope は ID と所有先、generation と revision は作成日時・更新日時に対応する。Fence を外すと Binding に違反する。削除・移譲・再作成の順序は同じスクリプトの SandboxDomainPublication で扱う。
