# Addon application boundary design

## 結論

addon は ccplant 本体の機能ではなく、完全に独立した frontend application とする。ただし、addon は悪意を持つ、または侵害される可能性があるものとして扱う。

ccplant の `/addons/<name>` は認証済みの trusted shell を表示する。addon application 本体は addon ごとの別 origin から sandbox iframe に読み込み、ccplant API credential や本体 DOM に直接触れさせない。addon の画面、resource template、作成手順、タグによる grouping、エラー表示は addon application が所有する。

```text
Browser
  |
  | /addons/repository-review
  v
ccplant trusted shell + capability broker
  |
  | sandbox iframe (別 origin)
  v
https://repository-review.addons.example.net
  |
  | postMessage request (credential なし)
  v
trusted shell capability broker
  |
  | 許可済み操作だけを既存 ccplant API へ変換
  +--> /schedules
  +--> /webhooks
  +--> /session-profiles (選択用fieldのみ)
  +--> /workspaces
```

## 責務境界

| ccplant core | addon application |
| --- | --- |
| caller の認証 | addon の UI/UX |
| `/addons/<name>` の trusted shell | parameter 入力と validation |
| sandbox iframe と capability broker | addon の画面と操作フロー |
| addon catalog の安全な表示情報 | schedule/webhook 等の template |
| schedule/webhook/workspace 等の既存 API | 複数 resource の作成順序と cleanup |
| resource 共通 labels、label filter、予約 label の強制付与 | component label の要求 |
| user/team scope の認可 | labels を使った instance grouping |
| Secret の既存 write-only semantics | incomplete/partial failure の表示 |

ccplant core は次を知らない。

- addon がどの resource を組み合わせるか。
- addon instance という domain model。
- component の必須数や依存関係。
- addon template の parameter schema。
- addon ごとの作成・更新・削除手順。

## ccplant の設定

core config に置く addon 情報は route と catalog 表示に必要なものだけとする。

```yaml
addons:
  repository-review:
    enabled: true
    display_name: Repository review
    description: PR と定期実行から review session を開始する
    icon_url: /assets/addons/repository-review.svg
    ui_origin: https://repository-review.addons.example.net
    access: authenticated
    capabilities:
      - session-profiles.read
      - schedules.read
      - schedules.create
      - schedules.delete
      - webhooks.read
      - webhooks.create
      - webhooks.delete
    artifact:
      image: ghcr.io/example/repository-review@sha256:0123456789abcdef...
      signer: https://github.com/example/repository-review/.github/workflows/release.yml@refs/tags/v*
```

resource template や parameter definition はこの config に置かない。それらは addon application の source/build/config に属する。

`GET /addon-catalog` は認可済み caller に次のような安全な表示情報だけを返せる。

```json
{
  "addons": [
    {
      "name": "repository-review",
      "display_name": "Repository review",
      "description": "PR と定期実行から review session を開始する",
      "entry_url": "/addons/repository-review/"
    }
  ]
}
```

## Route ownership

```text
GET /addons/:addon
```

この route は core が所有する trusted shell であり、addon の JavaScript を同一 origin に reverse proxy しない。URL path は browser の security boundary ではないため、`/addons/:addon/*` に untrusted JavaScript をそのまま配信すると、addon の侵害が ccplant frontend の侵害になる。

- route は既存 `/:sessionId/*` catch-all より前に登録する。
- shell は config 登録済みの完全一致 `ui_origin` だけを iframe に指定する。
- addon ごとに origin を分ける。複数 addon を一つの shared origin に置かない。可能なら ccplant と registrable domain も分け、parent-domain cookie が addon host に送信されないようにする。
- addon app の SPA routing と asset 配信は addon origin 側が所有する。
- addon origin の障害は shell 内のエラーとし、core readiness には影響させない。
- path-based URL を維持したい場合も、`/addons/:addon` は shell の入口に限定する。

## 認証

addon shell へのアクセスは既存 ccplant auth middleware で認証する。addon origin は静的 frontend だけを配信し、caller の認証を実装しない。

- `access: authenticated` または `access: admin` をサポートする。
- `Authorization`、`X-API-Key`、cookie、GitHub/OAuth token を addon origin へ渡さない。
- addon JavaScript へ user identity、resource Secret、API credential を渡さない。
- addon JavaScript は ccplant resource API を直接呼ばず、trusted shell の capability broker に要求する。

つまり、shell の認証は ccplant、静的 frontend の配信は addon origin、データ API の認証・認可は trusted shell と各既存 resource API が担当する。

API key や token を query parameter、iframe URL、`postMessage` payload に入れる設計は禁止する。

## Threat model と capability broker

次の二つを同じ境界で防ぐ。

1. operator を騙して悪意のある addon を登録する supply-chain attack。
2. 正規 addon の image、配信元、依存 package が後から侵害される runtime compromise。

addon は ambient authority を一切持たない。shell と addon の通信は version 付きの狭い message schema に固定する。

addon は `/.well-known/ccplant-addon.json` で必要な capability と tag policy を宣言する。登録画面はこの endpoint を取得して宣言全体を表示し、承認された正規化 digest だけを登録 API に渡す。backend は登録時に再取得して digest が一致した宣言だけを保存する。trusted shell も iframe をロードする直前に再取得し、宣言が変化していれば broker を開始しない。resource capability と tag policy は同じ承認単位であり、どちらか一方でも変われば再承認が必要になる。

```json
{
  "version": 1,
  "addon": "repository-review",
  "request_id": "0190...",
  "action": "schedules.create",
  "payload": { "name": "daily review", "cron_expr": "0 9 * * *" }
}
```

trusted shell は次をすべて検証してから API を呼ぶ。

- `event.source` が現在の iframe window と一致する。
- `event.origin` が config の `ui_origin` と完全一致する。
- version、request ID、action、payload が schema に適合する。
- action が addon に明示的に付与された capability に含まれる。
- caller の user/team scope で対象 resource を操作できる。
- update/delete 対象が同じ addon の予約 label を持つ。別 addon や通常 resource は操作できない。
- addon shell の request rate と payload size 上限を超えない。resource quota は各 native resource API／運用 policy で別途適用する。
- destructive operation は必要に応じて shell 側の確認 UI を通る。

応答は必要な field だけに sanitize し、`targetOrigin` に完全一致 origin を指定する。任意の HTTP method/path を渡せる汎用 proxy は作らない。capability は default deny とし、addon 単位で read/create/update/delete を分ける。

read capability は、その response data を侵害された addon code に開示する許可でもある。CSP だけで covert exfiltration を完全には防げないため、Secret、credential、不要な user/team metadata は常に除外し、read response も用途別 DTO に限定する。catalog と trusted shell は addon 名、publisher、付与 capability を表示する。

addon iframe の外側には core が所有する trusted chrome を常時表示する。権限追加、destructive action、Secret 入力が将来必要になった場合の UI は必ずこの領域に出し、addon が似た画面を表示しても権限操作として扱わない。

`ccplant.io/addon` と `ccplant.io/addon-instance` は broker が生成・上書きする予約 label とする。instance ID も broker が発行し、addon が指定した値を信頼しない。label は grouping metadata に過ぎず、それ単独を caller の認可根拠には使わない。native resource の作成・削除は既存 API audit の対象になり、addon 名と instance は予約 label に残る。broker 固有の許可・拒否と確認操作を集約監査へ送る機能は v1 の対象外であり、必要なら任意 URL proxy ではなく専用 audit endpoint として追加する。

### Browser isolation

- iframe は別 registrable domain であることを前提に `sandbox="allow-scripts allow-same-origin"` とする。これにより `event.origin` を完全一致検証できる。top navigation、popup、download、form submission は許可しない。
- 同一 origin の frame に `allow-scripts` と `allow-same-origin` を同時付与してはならない。この構成では addon origin と ccplant origin の分離を deployment admission でも検証する。
- main origin の CSP は frame を HTTPS に限定し、shell が config 登録済みの完全一致 origin だけを実際の iframe と `postMessage` target に使う。将来、frontend が catalog から nonce 付き CSP を生成できる構成では `frame-src` も登録 origin のみに狭める。
- addon origin は `default-src 'none'` を基準に、`script-src 'self'`、`style-src 'self'`、`img-src 'self' data:`、`connect-src 'none'`、`form-action 'none'`、`base-uri 'none'`、`object-src 'none'`、`frame-ancestors <ccplant-origin>` を設定する。
- addon に外部通信が必要になった場合は `connect-src` を広げず、個別 capability を broker に追加する。

同一 origin への直接 reverse proxy は trusted first-party addon に限る例外にもできるが、その場合の security boundary は ccplant frontend と同一であり、addon 侵害を core frontend 侵害として扱う。標準方式にはしない。

### Registration と supply chain

- 一般ユーザーによる runtime install は提供しない。system-wide 登録は GitOps/Helm config または管理者専用の `/admin/addons` から行い、team 登録は明示的な team 権限で分離する。
- addon image は tag ではなく digest で pin し、承認済み registry と signer を admission policy で検証する。
- GitOps の catalog/config 変更は code review を通し、Admin 管理の変更は永続 record の作成者・時刻と API 認可境界を監査対象にする。必要なら運用上の二者承認を追加する。
- SBOM、provenance、署名検証を release gate にし、検証できない artifact は deploy しない。
- `enabled: false` を kill switch とし、shell/catalog/capability を即時無効化できるようにする。

### Workload isolation

静的 app を Kubernetes で配信する場合も、侵害後の横展開を前提に隔離する。

- addon ごとの namespace と ServiceAccount。service account token は mount しない。
- Restricted Pod Security、non-root、read-only root filesystem、seccomp `RuntimeDefault`、Linux capabilities drop ALL、privilege escalation 禁止。
- default-deny ingress/egress NetworkPolicy。ingress は addon gateway からのみ、egress は原則なし。
- ResourceQuota/LimitRange を設定し、core DB、Secret、metadata service への network path を持たせない。
- addon の health、rollout、release、audit を core から分離する。

## Addon application の resource composition

addon application は既存 resource の create body を template として保持し、capability broker に作成を要求する。

```ts
const { instanceId } = await broker.startInstance()

await broker.request("schedules.create", {
  name: `${name} daily review`,
  cron_expr: cron,
  addon_instance: instanceId,
  component: "daily-review",
})

await broker.request("webhooks.create", {
  name: `${name} pull requests`,
  addon_instance: instanceId,
  component: "pull-request",
})
```

作成された resource は通常の schedule/webhook/workspace であり、addon 専用の親 record は作らない。

## 共通 labels

ccplant core に追加する汎用機能は、既存 resource の `labels` と label filter だけとする。

```text
ccplant.io/addon
ccplant.io/addon-instance
ccplant.io/addon-component
```

これらは addon application 間の convention であり、core が component lifecycle を解釈するための metadata ではない。ただし spoofing 防止のため、予約 prefix の label は broker だけが書き込める。

schedule の `session_config.tags` や webhook が生成する session tags は resource labels と別物であり、addon grouping には使わない。

addon application は labels 付きで既存 resource を検索し、`ccplant.io/addon-instance` ごとに grouping して一つの機能のように表示する。component が個別削除されていれば `incomplete` と表示するだけで、自動修復しない。

## 作成・削除・失敗

bundle operation も addon application の責務とする。

- 作成途中で失敗した場合、addon app がそれまでに作成した resource を best-effort で削除する。
- cleanup に失敗した resource は instance label で再発見して画面に表示する。
- instance 削除は同じ label を持つ resource を列挙し、既存 delete API を順番に呼ぶ。
- background reconciler、自動修復、ownership lock、addon bundle 全体の transaction は持たない。
- resource の個別編集・削除は既存画面/APIから可能とする。

ブラウザだけで複数 API を操作するため、retry が必要な addon は broker が発行した stable instance ID と request ID を再利用し、作成前に同じ labels の resource を broker 経由で検索して二重作成を避ける。

## Secret

addon application は Secret を localStorage、URL、label、log、`postMessage` に保存・送信しない。

- addon v1 から Secret 入力を受け付けない。必要なら core が所有する trusted form と Secret 専用 capability を別途設計する。
- 保存と response redaction は既存 resource の write-only semantics を使う。
- grouping/listing は `has_secret` や Secret key 名だけを利用する。
- addon origin へ Secret や API credential を送らない。

## 実装対象

### ccplant core

1. addon catalog config と read-only catalog API。
2. `/addons/:name` の認証付き trusted shell と sandbox iframe。
3. schema/権限/origin を検証する capability broker。
4. schedule/webhook 等の共通 `labels`、label filter、予約 label の強制付与。
5. addon route と session catch-all の precedence test。

### 各 addon repository/application

1. addon UI。
2. resource template と parameter validation。
3. capability broker client を使った bundle create/delete。
4. labels による instance list/grouping。
5. partial failure と incomplete state の表示。

addon application は ccplant monorepoに同居してもよいが、build artifact、deployment、release、source ownership は別にする。

## 動作検証

core 実装時は `e2e/` に shell、broker、labels の scenario を追加し、`preview` と `qa` skill で検証する。

1. 未認証 caller が addon UI を取得できない。
2. shell が登録済みの完全一致 addon origin だけを frame に読み込む。
3. iframe に API credential、cookie、identity、Secret が届かない。
4. unknown origin/source、schema 不正、未付与 action の message が拒否される。
5. addon が予約 label、任意 path/method、別 team の resource を指定しても拒否される。
6. destructive action の確認と capability revoke が機能する。
7. addon route が session catch-all より優先される。
8. addon origin failure が core health を落とさない。
9. schedule/webhook の labels が保存・filter できる。
10. user/team scope の認可が label filter と broker 経由でも維持される。
11. CSP、iframe sandbox、NetworkPolicy、Pod Security 設定が期待どおりである。

addon application 側では、bundle create、partial cleanup、grouping、incomplete 表示、Secret 非露出をその application の E2E で検証する。

## 決定事項

- `/addons/<name>` は core の trusted shell、addon UI は addon ごとの別 origin に置く。
- ccplant core は auth gateway、capability broker、既存 resource API を担当する。
- addon template/instance/grouping は addon application の責務。
- core に addon 専用 resource model、CRUD、reconciler を追加しない。
- addon app は frontend-only で、既存 API を直接呼ばず broker の明示 capability だけを利用する。
- addon app ごとに build/deploy/release を分離する。
- addon は悪意・侵害を前提に、credential を持たず、別 origin・sandbox・default deny で隔離する。
