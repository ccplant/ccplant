# Session ManagerとSession PodのWorkload Identityを設定する

このガイドは、Kubernetes上のccplantからAWSやGoogle Cloudに短命の資格情報でアクセスする手順です。対象のCLIとSession Managerチャートには[PR #916](https://github.com/ccplant/ccplant/pull/916)の変更が必要です。親APIへの登録手順は[Session Managerのセットアップ](session-manager.md)を参照してください。

## 設定するPodを選ぶ

| アクセス元 | AWSのvalues | Google Cloudのvalues | この設定を使う処理 |
| --- | --- | --- | --- |
| Session Manager | `awsWebIdentity` | `googleWorkloadIdentity` | Managerが行うS3のWorkspace保存・チェックポイント保存など |
| Session Pod | `session.awsWebIdentity` | `session.googleWorkloadIdentity` | `agentapi`コンテナ内のエージェントやツールが行うクラウドAPI呼び出し |

両方に権限を付ける場合は、別々のKubernetes ServiceAccount（KSA）を使います。クラウド側でもKSAごとに権限を割り当てます。Session Podの権限はrelease単位で共有されます。異なる権限のセッションを同じクラスタで実行する場合は、Managerのreleaseとpoolを分け、それぞれに専用のKSAを設定します。

全パターンで次の `identity-base.yaml` を使います。手順中の `ccplant-session` はインストール先namespaceです。名前を変更する場合はIAM側のsubjectも合わせます。

```yaml
serviceAccount:
  create: true
  name: session-manager
session:
  serviceAccount:
    create: true
    name: session-runner
    automount: false
```

Session PodのWIFには専用KSAの作成が必要です。チャートが指定したクラウド向けのaudienceで短命トークンを投影するので、Kubernetes API用トークンの `automount` は `false` のままにできます。投影トークンはkubeletが更新します。[Kubernetesのprojected volume](https://kubernetes.io/docs/concepts/storage/projected-volumes/#serviceaccounttoken)

## AWSにアクセスする

このパターンでは、チャートが投影したトークンをAWS SDKが `AssumeRoleWithWebIdentity` に使います。EKSでは、まずクラスタのOIDC issuerを取得し、IAMのOIDCプロバイダとして登録します。プロバイダのクライアントIDには `sts.amazonaws.com` を登録します。[EKSのIAM OIDCプロバイダ設定](https://docs.aws.amazon.com/eks/latest/userguide/enable-iam-roles-for-service-accounts.html)

```bash
AWS_ISSUER=$(aws eks describe-cluster --name "$EKS_CLUSTER" \
  --query 'cluster.identity.oidc.issuer' --output text)
AWS_OIDC_HOSTPATH=${AWS_ISSUER#https://}
AWS_ACCOUNT_ID=$(aws sts get-caller-identity --query Account --output text)
```

AWS CLIとeksctlに対象のアカウントとリージョンを設定します。EKSクラスタとIAMロールが同じAWSアカウントにあり、OIDCプロバイダが未登録の場合は、`eksctl utils associate-iam-oidc-provider --cluster "$EKS_CLUSTER" --approve` で登録できます。[AWSのOIDCプロバイダ登録手順](https://docs.aws.amazon.com/eks/latest/userguide/enable-iam-roles-for-service-accounts.html)

Manager用とSession Pod用のIAMロールを用意します。それぞれの信頼ポリシーで、発行元に加えて `aud` と `sub` を一致させます。以下はManager用です。Session Pod用のロールには `KSA=session-runner` で生成したポリシーを使います。各ロールには、そのPodから使うリソースへのIAM権限を個別に付けます。[AWSのロール信頼ポリシー設定](https://docs.aws.amazon.com/eks/latest/userguide/associate-service-account-role.html)

```bash
KSA=session-manager
jq -n \
  --arg provider "arn:aws:iam::$AWS_ACCOUNT_ID:oidc-provider/$AWS_OIDC_HOSTPATH" \
  --arg issuer "$AWS_OIDC_HOSTPATH" \
  --arg subject "system:serviceaccount:ccplant-session:$KSA" \
  '{
    Version: "2012-10-17",
    Statement: [{
      Effect: "Allow",
      Principal: {Federated: $provider},
      Action: "sts:AssumeRoleWithWebIdentity",
      Condition: {StringEquals: {
        ($issuer + ":aud"): "sts.amazonaws.com",
        ($issuer + ":sub"): $subject
      }}
    }]
  }' > "$KSA-aws-trust.json"
```

生成した信頼ポリシーでロールを作成し、対象リソースへの権限を定義したIAMポリシーを関連付けます。`AWS_PERMISSIONS_POLICY_ARN` にそのポリシーのARNを設定してください。Session Pod用も、KSA、ロール名、ポリシーを対応する値に変えて実行します。

```bash
AWS_ROLE_NAME=ccplant-manager
aws iam create-role --role-name "$AWS_ROLE_NAME" \
  --assume-role-policy-document "file://$KSA-aws-trust.json" \
  --query Role.Arn --output text
aws iam attach-role-policy --role-name "$AWS_ROLE_NAME" \
  --policy-arn "$AWS_PERMISSIONS_POLICY_ARN"
```

次の `identity-aws.yaml` のARNを作成したロールに置き換えます。片方だけに権限を付ける場合は、そのPodに対応するブロックだけを入れます。

```yaml
awsWebIdentity:
  roleArn: arn:aws:iam::123456789012:role/ccplant-manager
session:
  awsWebIdentity:
    roleArn: arn:aws:iam::123456789012:role/ccplant-runner
```

この方式では同じKSAへのIRSAアノテーションによる注入は併用しません。既存のIRSAを利用する場合は、対象KSAに `eks.amazonaws.com/role-arn` を設定し、そのPodの `awsWebIdentity` を省略します。ManagerのS3でWIFやIRSAを利用する場合は、共有および機能別S3設定の静的アクセスキー参照を空にします。ManagerのS3バケットと利用機能も設定してください。Session Podに付けたAWS権限は、ManagerによるS3保存には使われません。[S3接続の設定](session-manager.md)

## EKSからGoogle Cloudにアクセスする

Google CloudのWorkload Identity Poolに、EKSクラスタをOIDC Providerとして登録します。前節のEKS issuerを `--issuer-uri` に使い、属性マッピングを `google.subject=assertion.sub` に設定します。AWSのIAMロールはこのGoogle認証に不要です。[Google CloudのEKS向け手順](https://docs.cloud.google.com/iam/docs/workload-identity-federation-with-kubernetes#eks)

以下では、PoolがあるGoogle CloudプロジェクトのIDを `GCP_PROJECT_ID` とします。そのプロジェクトで課金を有効にし、プロジェクト番号を取得して必要なAPIを有効にします。[Google Cloudの事前設定](https://docs.cloud.google.com/iam/docs/workload-identity-federation-with-kubernetes#configure_workload_identity_federation)

```bash
GCP_PROJECT_NUMBER=$(gcloud projects describe "$GCP_PROJECT_ID" \
  --format='value(projectNumber)')
gcloud services enable iam.googleapis.com cloudresourcemanager.googleapis.com \
  iamcredentials.googleapis.com sts.googleapis.com --project="$GCP_PROJECT_ID"
```

別クラスタで同じnamespaceとKSA名を使う場合は、クラスタごとにPoolを分けます。この例では同じPool内で `google.subject` が同じトークンは同一のIAM principalになります。

```bash
POOL_ID=ccplant-eks
PROVIDER_ID=eks-cluster

gcloud iam workload-identity-pools create "$POOL_ID" \
  --project="$GCP_PROJECT_ID" --location=global --display-name="ccplant EKS"

gcloud iam workload-identity-pools providers create-oidc "$PROVIDER_ID" \
  --project="$GCP_PROJECT_ID" --location=global --workload-identity-pool="$POOL_ID" \
  --issuer-uri="$AWS_ISSUER" --attribute-mapping='google.subject=assertion.sub' \
  --attribute-condition="assertion.sub in ['system:serviceaccount:ccplant-session:session-manager','system:serviceaccount:ccplant-session:session-runner']"

POOL="projects/$GCP_PROJECT_NUMBER/locations/global/workloadIdentityPools/$POOL_ID"
PROVIDER="$POOL/providers/$PROVIDER_ID"
```

EKS以外の自己管理Kubernetesでも同じチャート設定を使えます。issuerが外部から参照できない場合は、Google Cloudの手順に沿ってクラスタのJWKSをProviderに登録します。[自己管理Kubernetes向け手順](https://docs.cloud.google.com/iam/docs/workload-identity-federation-with-kubernetes#kubernetes)

### Googleサービスアカウントの権限を使う

Manager用とRunner用のGoogleサービスアカウントに、対象バケットやVertex AIなどへの権限を個別に付けます。次の例を各KSAについて実行し、対応するGoogleサービスアカウント上に `roles/iam.workloadIdentityUser` を付けます。Manager用の例を示します。Runner用は `KSA=session-runner`、Runner用サービスアカウントのメールアドレス、`CONFIG_MAP=runner-google-adc` に変更します。[サービスアカウントのなりすまし設定](https://docs.cloud.google.com/iam/docs/workload-identity-federation-with-kubernetes#use_service_account_impersonation)

```bash
KSA=session-manager
CONFIG_MAP=manager-google-adc
GSA="ccplant-manager@$GCP_PROJECT_ID.iam.gserviceaccount.com"
PRINCIPAL="principal://iam.googleapis.com/$POOL/subject/system:serviceaccount:ccplant-session:$KSA"

# Manager用サービスアカウントが未作成の場合
gcloud iam service-accounts create "${GSA%%@*}" --project="$GCP_PROJECT_ID"

gcloud iam service-accounts add-iam-policy-binding "$GSA" \
  --project="$GCP_PROJECT_ID" --member="$PRINCIPAL" \
  --role=roles/iam.workloadIdentityUser

gcloud iam workload-identity-pools create-cred-config "$PROVIDER" \
  --service-account="$GSA" \
  --credential-source-file=/var/run/secrets/ccplant/google-workload-identity/token \
  --credential-source-type=text \
  --output-file=credential-configuration.json

kubectl -n ccplant-session create configmap "$CONFIG_MAP" \
  --from-file=credential-configuration.json
```

ConfigMapを作る前にインストール先namespaceを用意します。生成されるJSONはトークンの読み取り場所と交換先を指定する設定です。Googleサービスアカウントの秘密鍵は含みません。[Google Cloudの認証設定ファイル](https://docs.cloud.google.com/iam/docs/workload-identity-federation-with-kubernetes#deploy_the_kubernetes_workload)

### KSAにGoogle Cloudリソースの権限を直接付ける

利用するGoogle Cloud APIが直接アクセスに対応している場合は、前節の `PRINCIPAL` に対象リソースのIAMロールを直接付けます。認証設定を生成するときは `--service-account` を省き、同じキー名でConfigMapに登録します。認証設定とConfigMapの参照方法はなりすましの場合と共通です。[直接アクセスの設定](https://docs.cloud.google.com/iam/docs/workload-identity-federation-with-kubernetes#use_workload_identity_federation_to_grant_direct_resource_access)

### チャートに反映する

次の `identity-google.yaml` のaudienceを `https://iam.googleapis.com/$PROVIDER` の展開結果に置き換えます。Providerにカスタムの許可audienceを設定した場合は、その値を使います。片方だけを有効にする場合は、そのPodに対応するブロックだけを入れます。チャートはConfigMapをマウントして `GOOGLE_APPLICATION_CREDENTIALS` を設定します。[Google CloudのPod設定例](https://docs.cloud.google.com/iam/docs/workload-identity-federation-with-kubernetes#deploy_the_kubernetes_workload)

```yaml
googleWorkloadIdentity:
  credentialConfigMap: manager-google-adc
  audience: https://iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/ccplant-eks/providers/eks-cluster
session:
  googleWorkloadIdentity:
    credentialConfigMap: runner-google-adc
    audience: https://iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/ccplant-eks/providers/eks-cluster
```

## 適用する

AWSのみなら `identity-aws.yaml`、Google Cloudのみなら `identity-google.yaml` を基本設定に重ねます。両クラウドを使う場合は両方を渡します。チャートがクラウドごとに異なるaudienceとマウント先でトークンを投影するため、例えば **ManagerはAWS S3、Session PodはGoogle Cloud** という構成なら、AWSファイルにはトップレベルの `awsWebIdentity` だけ、Google Cloudファイルには `session.googleWorkloadIdentity` だけを入れます。

```bash
ccplant session-manager install \
  --type kubernetes \
  --upstream "$CCPLANT_API_URL" \
  --namespace ccplant-session \
  --release session-manager \
  --registration-token-file ./registration-token \
  --values identity-base.yaml \
  --values identity-aws.yaml \
  --values identity-google.yaml
```

既に登録済みの同じManagerを更新する場合は、既存のnamespaceとreleaseを指定し、`--registration-token-file` を省きます。既存の設定用valuesがあれば一緒に渡します。Session Podの設定変更は、新しく作成されるPodに反映されます。

## 確認する

1. Managerと新規Session Podそれぞれの `spec.serviceAccountName` と、投影ボリュームのaudienceを確認します。Session Podには `agentapi` コンテナのWIFマウントがあり、Manager専用の設定はそのPodに含まれません。
2. AWS CLIが入った対象コンテナでは、`aws sts get-caller-identity` でロールを確認します。ManagerのS3接続は実際のWorkspace保存やチェックポイント保存でも確認できます。
3. Google Cloudは、対象コンテナでADCを使って権限を付与したAPIを呼び出します。gcloud CLIが入っている場合は `gcloud auth application-default print-access-token >/dev/null` で交換だけを先に確認できます。トークンの内容は表示しません。
4. トークン交換エラーでは、issuer、audience、namespaceを含むKSAのsubjectを確認します。交換は成功して対象APIが拒否する場合は、AWSロール、Googleサービスアカウント、または直接権限を付けたprincipalのリソース権限を確認します。

## 1 台の Manager でセッションごとに WIF を選ぶ

クラウド側の信頼設定には各プロファイルの `serviceAccountName` を使います。以下の例では、AWSロールの信頼ポリシーの `sub` に `system:serviceaccount:ccplant-session:wif-artifacts` を指定します。Google Cloudでは `system:serviceaccount:ccplant-session:wif-analytics` をProviderの属性条件で許可し、同じsubjectを使ってIAMバインディングとADC用ConfigMapを作成します。

Kubernetes Session Manager の Helm values に `session.workloadIdentityProfiles` を設定します。親 API と Session Manager を、この設定をサポートする同じバージョンで配備します。各プロファイルの Kubernetes ServiceAccount は、`serviceAccount.create: true` または省略時にチャートが作成します。`false` を指定する場合は、同じ namespace にある外部管理の ServiceAccount を `serviceAccountName` に指定してください。クラウド側の信頼条件には該当 ServiceAccount の subject を設定してください。

```yaml
session:
  workloadIdentityProfiles:
    artifacts:
      serviceAccountName: wif-artifacts
      serviceAccount:
        create: true
      allowedUsers: ["<ccplant-user-id>"]
      stock: 2
      awsWebIdentity:
        roleArn: arn:aws:iam::123456789012:role/ccplant-artifacts
    analytics:
      serviceAccountName: wif-analytics
      allowedTeams: ["example/data-platform"]
      googleWorkloadIdentity:
        credentialConfigMap: analytics-google-adc
        audience: https://iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/ccplant/providers/cluster
```

たとえば個人セッションで `artifacts` を指定するには、`/start` に次の JSON を渡します。

```json
{"scope":"user","tags":{"wif":"artifacts"},"params":{"pool":"build"}}
```

チーム向けには `scope: team`、チームの `team_id`、`wif: analytics` を指定します。親 API がそのスコープでのセッション作成を認可し、選択した Manager が `wif` タグと認可対象を照合します。セッションプロファイルの `config.tags` やワークスペースのタグからも `wif` を継承できます。チーム所有のリソースから継承した場合、Manager の `allowedTeams` はそのリソースの所有チームと照合します。個人セッションでも同じです。タグの優先順位はワークスペース、作成リクエスト、セッションプロファイルの順です。リクエストに直接指定したタグはセッションの所有スコープで判定されます。チームセッションを操作できるメンバーは、そのセッションのクラウド権限を利用できるものとして扱います。WIF 付きセッションでは共有とタグによる自動再利用が無効になります。

プロファイルの有効化後、タグなしのセッションには共通の Session Pod 設定が適用されます。プロファイルと共通の `session.awsWebIdentity`・`session.googleWorkloadIdentity` は併用できません。既存の ServiceAccount を参照する場合は、共通 Session Pod 用のアカウントにクラウド権限が付いていないことを確認してください。Manager のストレージ接続用 WIF はトップレベルで設定します。

`stock` は Manager のインストール先 pool に確保する、DinD なしの待機 Pod 数です。省略または 0 の場合も、対象プロファイルの割り当てがあれば必要な Pod を作ります。pool の `max_runners` は共通 Pod と WIF 付き Pod の合計に適用されます。在庫の Pod にも短命トークンが投影されます。

許可リストや WIF の設定変更は、更新後の Manager による新規割り当てとワークロード再作成に反映されます。稼働中のセッションからすでに付与したアクセスを取り消す場合は、対象セッションを停止し、必要に応じてクラウド側の IAM 設定を更新してください。
