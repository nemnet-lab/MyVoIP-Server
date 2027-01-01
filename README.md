# MyVoIP-Server

[MikoPBX](https://www.mikopbx.com/) 向け iPhone アプリ「MyVoIP」の着信制御・VoIP Push 送信サービスです。Docker Compose で動きます。

- MikoPBX（Asterisk）の ARI で着信を保持し、APNs の VoIP Push で iPhone を起こしてからつなぐ
- アプリ用の HTTP(S) API（[docs/api.md](docs/api.md)）と管理コマンド（内線登録・登録コード発行・端末管理）
- Discord でログインする Web 管理画面（利用者がそれぞれ自分の PBX を設定し、iPhone を作成して登録コードを発行する・サポート用パスコード）
- リバースプロキシは Caddy か Nginx を選べる

iPhone アプリ本体は別リポジトリ（非公開）です。

## 概要

iPhone アプリ（MyVoIP）が休止中でも着信できるように、着信を受けて VoIP Push を送り、起きた iPhone へつなぐサービスです。MikoPBX とは別の Linux 環境で、Docker Compose で動かします。

**外部に直接公開せず、LAN または VPN（Tailscale など）内だけで使う構成**を前提にしており、HTTP や SIP の UDP（暗号化なし）も選べます。

### 2つの構成

| | 中継モード（推奨） | 直接モード |
|---|---|---|
| MikoPBX から見た内線 | **このサーバーが内線として常時登録**（常に online） | iPhone が直接登録（休止中は offline） |
| MikoPBX の変更 | **なし**（既存の内線と SIP パスワードを使うだけ） | ARI の有効化と、内線への着信を Stasis に渡す設定が必要 |
| iPhone の登録先 | このサーバー内の中継用 Asterisk（パスワードはサーバーが発行） | MikoPBX |
| iPhone からの発信 | 中継用 Asterisk が、その内線からの発信として MikoPBX へ送る | MikoPBX へ直接 |

```
中継モード
                    ┌──────────── このサーバー ────────────┐
iPhone ──SIP/RTP──▶ │ 中継用 Asterisk ──内線として登録──▶ │ ──SIP/RTP──▶ MikoPBX
   │                │   │ ARI                              │
   └──HTTP(S)─────▶ │ Caddy/Nginx ─▶ myvoip（Go）─▶ PostgreSQL │ ──HTTPS──▶ Apple APNs
                    └──────────────────────────────────────┘
```

- 着信：MikoPBX が内線（例 9002）を呼ぶ → 中継用 Asterisk が受けて呼制御（Stasis）に渡す → VoIP Push で iPhone を起こす → iPhone が中継用 Asterisk に登録して ready を送る → その登録先を呼んで発信側とブリッジする。
- 発信：iPhone → 中継用 Asterisk → MikoPBX（From・認証ともにその内線）。

> **外出先での着信について**：VoIP Push は Apple 経由で外出先の iPhone にも届きます。しかし、起こされた iPhone がこのサーバーに届かないと通話がつながりません。携帯回線で着信を受けるには、iPhone で VPN を常時接続（またはオンデマンド接続）にしておく必要があります。

## 1. 前提

| 項目 | 内容 |
|---|---|
| サーバー | Ubuntu Server 24.04 など Docker が動く Linux（1〜2 vCPU・メモリ 2GB 程度）。MikoPBX と同じ物理マシンの別 VM でもよい |
| ディスク | 空き 20GB 以上を推奨（イメージのビルドで約 5GB 使う）。Ubuntu Server の既定の LVM は一部しか割り当てないことがあるので `df -h /` で確かめる |
| ソフトウェア | Docker・Docker Compose v2・buildx（Ubuntu なら `sudo apt install docker.io docker-compose-v2 docker-buildx`）。`sudo` なしで使うなら `sudo usermod -aG docker $USER` のあとログインし直す |
| 到達性 | iPhone（LAN・VPN 内）からこのサーバーの HTTP(S) ポートと MikoPBX の SIP/RTP ポートへ届くこと。このサーバーから MikoPBX の ARI と Apple の APNs（外向き HTTPS 443）へ届くこと |
| APNs 認証キー | Apple Developer の Keys で作成した .p8 と Key ID。環境は「Sandbox & Production」（TestFlight は本番 APNs を使う）、種類は「Team Scoped」。.p8 のダウンロードは1回だけで、作れる数に上限がある。上限に達したら既存の鍵を使う（使用中の鍵を失効させると、その鍵を使うサーバーの Push がすべて止まる）。鍵・Key ID・Team ID がそろわないと myvoip は起動しない |

インターネットからの受信（ポート転送）は不要です。

## 2. MikoPBX の設定

### 中継モード

MikoPBX の設定変更は不要です。

1. iPhone 用の内線（例 `9002`）を用意し、SIP パスワードを控えておく（後でこのサーバーに登録する）。
2. このサーバーから MikoPBX の SIP（例 UDP 5060）と RTP の範囲に届き、MikoPBX からこのサーバーの SIP（UDP 5060）と RTP（10000〜10999）に届くこと。
3. その内線の SIP の登録数（max_contacts）が1以上あること。iPhone を以前 MikoPBX に直接登録していた場合は、古い登録が残っていないこと。

### 直接モード

1. iPhone 用の内線を作り、SIP パスワードを控えておく。
2. SIP のトランスポート（UDP 5060 など）と、必要なら SRTP を設定する。
3. ARI を有効にし、ARI ユーザー（例 `myvoip`）を作る（[MikoPBX 2024.1 での ARI の有効化](#mikopbx-20241-での-ari-の有効化)）。
4. 内線への着信を `Stasis(myvoip,<内線>)` に渡す（[6. 着信ルート](#6-着信ルートmikopbx)。テスト着信だけなら不要）。

## 3. サーバーの起動

**Docker を入れる前に**、LAN のアドレス帯（`ip route`）が Docker の既定（`172.17.0.0/16`・`172.18.0.0/16` など）と重ならないか確かめてください。重なる場合は先に [`/etc/docker/daemon.json` を作ります](#docker-の既定のアドレス帯との衝突)。後からだと、Docker を入れた時点でサーバーへ接続できなくなることがあります。

```bash
git clone https://github.com/nemnet-lab/MyVoIP-Server.git
cd MyVoIP-Server
cp .env.example .env
mkdir -p secrets            # 先に作る（compose に作らせると root の持ち物になる）
vi .env                   # 先に DB_PASSWORD と ARI_PASSWORD を記入（例：openssl rand -hex 32）。空だと docker compose がエラーになる
docker compose run --rm --no-deps myvoip gen-secret   # 出力を .env の MYVOIP_SECRET_KEY に貼る
vi .env                   # プロキシ・アドレス・ARI・SIP・APNs の値を記入
cp ~/AuthKey_XXXXXXXXXX.p8 secrets/apns.p8
sudo chown 65532:65532 secrets/apns.p8 && sudo chmod 400 secrets/apns.p8   # コンテナ内の非 root ユーザー（uid 65532）だけが読めるようにする
sudo install -D -m 644 deploy/journald-myvoip.conf /etc/systemd/journald.conf.d/myvoip.conf && sudo systemctl restart systemd-journald   # ログの保存期間（3か月）と容量（1GB）
docker compose up -d --build
docker compose logs -f myvoip   # "ARI events connected" が出れば MikoPBX とつながっている
```

### 中継モードの設定

`.env` で次のように設定します（[.env.example](.env.example) に既定値があります）。

| 変数 | 例 | 内容 |
|---|---|---|
| `COMPOSE_PROFILES` | `caddy,relay` | `relay` を加えると中継用 Asterisk が起動する |
| `RELAY_ENABLED` | `true` | 中継モードにする |
| `UPSTREAM_SIP_HOST` / `UPSTREAM_SIP_PORT` | `100.64.0.10` / `5060` | 既定の PBX の SIP の接続先（このサーバーから見たアドレス）。管理コマンドで登録した内線の登録先。Web 管理画面で利用者が自分の PBX を設定するなら空でもよい |
| `SIP_DOMAIN` | `100.64.0.20` | **このサーバー**のアドレス（iPhone から届くもの）。iPhone はここに登録する |
| `ARI_URL` | `http://10.211.0.1:8088/ari` | 中継用 Asterisk の ARI（`MYVOIP_DOCKER_GATEWAY` のアドレス） |
| `ARI_USER` / `ARI_PASSWORD` | `myvoip` / 任意の長い文字列 | 中継用 Asterisk の ARI ユーザー（MikoPBX の ARI とは無関係） |
| `MYVOIP_DOCKER_SUBNET` / `MYVOIP_DOCKER_GATEWAY` | `10.211.0.0/24` / `10.211.0.1` | Compose のネットワーク。ARI はこのゲートウェイだけで待ち受ける。LAN と重ならない範囲にする |
| `RELAY_SIP_PORT`、`RELAY_RTP_START`〜`RELAY_RTP_END` | `5060`、`10000`〜`10999` | 中継用 Asterisk の SIP と RTP（host ネットワークで待ち受ける） |

- 中継用 Asterisk は host ネットワークで動き、ホストの UDP 5060 と RTP の範囲を使います。ほかのプロセスが使っていないことを確認してください。
- `MYVOIP_ALLOWED_CLIENT_CIDRS` を設定すると、API に加えて、iPhone 用の SIP の受け口にも同じ制限がかかります。
- 内線を登録（`extension set`）すると、中継用 Asterisk の設定が書き出され、すぐに MikoPBX への登録が始まります。手動で反映し直すときは `docker compose exec myvoip myvoip-server relay sync`。
- 中継モードでは iPhone に MikoPBX のパスワードを渡しません。サーバーが iPhone 用のパスワードを別に発行します。
- iPhone 用のエンドポイントは `rtp_timeout=60` です。アプリが通話中に強制終了されて BYE が届かなかった場合でも、iPhone からの音声が60秒途絶えたら通話を切り、PBX 側に通話を残しません（保留中は対象外）。

### リバースプロキシと HTTPS の選択

`.env` で選びます。

| 変数 | 値 | 内容 |
|---|---|---|
| `COMPOSE_PROFILES` | `caddy` / `nginx` | 起動するリバースプロキシ |
| `MYVOIP_TLS` | `off` | HTTP のみ（`HTTP_PORT`、既定 80）。`MYVOIP_PUBLIC_URL` は `http://…` |
| | `files` | HTTPS（`HTTPS_PORT`、既定 443）。`certs/fullchain.pem` と `certs/privkey.pem` を置く。`MYVOIP_PUBLIC_URL` は `https://…` |

`files` の証明書は、iPhone が信頼できるもの（公的な認証局の証明書、または iPhone に構成プロファイルで信頼させた社内認証局の証明書）にしてください。

### SIP の設定

| 変数 | 既定 | 内容 |
|---|---|---|
| `SIP_DOMAIN` | — | iPhone から届く MikoPBX のアドレス（IP アドレスまたはホスト名） |
| `SIP_TRANSPORT` | `udp` | `udp` / `tcp` / `tls` |
| `SIP_PROXY_PORT` | 5060（tls は 5061） | MikoPBX の SIP ポート |
| `SIP_SRTP` | `optional` | `optional` / `mandatory` / `disabled` |

ARI と内線の確認：

```bash
docker compose exec myvoip myvoip-server check-ari --extension 201
```

`online`（到達可能な登録あり）か `offline`（登録なし。アプリ休止中は正常）が表示されます。エンドポイント名が違うとエラーになります。

### Tailscale（Tailnet）だけで使う構成

iPhone・このサーバー・MikoPBX をすべて同じ tailnet に入れ、Tailnet のアドレス（100.64.0.0/10）だけでやり取りする構成です。社内でも外出先でも同じ設定で使えます。

次の表は直接モードの例です。中継モードでは、`SIP_DOMAIN` は**このサーバー**の Tailnet アドレス、`ARI_URL` は `http://<MYVOIP_DOCKER_GATEWAY>:8088/ari`、`UPSTREAM_SIP_HOST` は PBX の Tailnet アドレスにします。

| 経路 | 設定 |
|---|---|
| iPhone → このサーバー（API） | `MYVOIP_PUBLIC_URL=http://<このサーバーの Tailnet アドレス>` |
| iPhone → MikoPBX（SIP・RTP） | `SIP_DOMAIN=<MikoPBX の Tailnet アドレス>` |
| このサーバー → MikoPBX（ARI） | `ARI_URL=http://<MikoPBX の Tailnet アドレス>:8088/asterisk/ari` |
| Tailnet 以外からの API を拒否 | `MYVOIP_ALLOWED_CLIENT_CIDRS=100.64.0.0/10` |

- このサーバーのホストに Tailscale を入れて tailnet に参加させます（`tailscale up`）。Docker のポートは全インターフェースで待ち受けますが、`MYVOIP_ALLOWED_CLIENT_CIDRS` で Tailnet 以外からの API 要求を拒否します。
- 続けて `sudo tailscale set --snat-subnet-routes=false` を実行します。実行しないと、コンテナへの通信の送信元が Docker のゲートウェイのアドレスに書き換わり、`MYVOIP_ALLOWED_CLIENT_CIDRS` に弾かれて 403 になります。
- iPhone や管理画面を開く端末が別の tailnet にいる場合は、Tailscale の管理画面からこのサーバーを共有（Share）します。共有していないと、403 ではなくタイムアウトになります。
- iPhone に Tailscale を入れ、**VPN オンデマンド**を有効にします。着信 Push でアプリが起きたときに VPN がつながっていないと、通話できません。
- Tailscale の ACL で、iPhone → このサーバーの HTTP（80 または 443）、iPhone → MikoPBX の SIP（5060/UDP など）と RTP の範囲、このサーバー → MikoPBX の 8088/TCP を許可します。
- **MikoPBX 側の注意**：Tailnet のクライアントに対して、MikoPBX が SIP の Contact・Via や SDP の音声アドレス（`c=`）に **Tailnet のアドレス**を使う必要があります。LAN のアドレスを返すと、無音になったり切断できなくなったりします。Asterisk の PJSIP では、トランスポートの `local_net`（LAN のアドレス帯）と `external_signaling_address` / `external_media_address`（MikoPBX の Tailnet アドレス）で調整します。

## 4. 内線と iPhone の登録

> 同じ内線を2台のサーバー（本番と開発など）から PBX に登録しないでください。片方の着信がもう片方に奪われます。開発用には別の内線を用意します。

```bash
# MikoPBX の既存内線を登録する（SIP パスワードを聞かれるので入力。コマンド履歴には残らない）
docker compose exec -it myvoip myvoip-server extension set --number 201 --display-name "受付 iPhone"

# 登録コード（10分・1回限り）と QR を発行する
docker compose exec myvoip myvoip-server enroll-code --extension 201
```

表示された **設定URL と登録コード**をアプリの「はじめに」に入力するか、QR を読み取ります。

`extension set` の主なオプション：

| オプション | 既定 | 内容 |
|---|---|---|
| `--sip-user` | 内線番号 | アプリが REGISTER する SIP ユーザー名 |
| `--auth-user` | SIP ユーザー名 | 認証ユーザー名 |
| `--endpoint` | SIP ユーザー名 | 端末へ発呼する PJSIP エンドポイント名 |
| `--ring-timeout` | 30 | 呼出秒数（15〜60） |

### App Store の審査用の環境

審査員は VPN に入れないため、審査専用のサーバーをインターネットに公開して用意します。**利用者がいる環境とは別のホストに作り、データベース・`.env`・鍵を使い回さないでください。** Tailnet にも参加させません。

| 設定 | 値 | 理由 |
|---|---|---|
| `MYVOIP_REUSABLE_ENROLLMENT_CODES` | `true` | 無期限で何度でも使える登録コードを発行できるようにする |
| `DISCORD_CLIENT_ID` | 空 | Web 管理画面は使わない。設定したままだと、上の設定とあわせて起動エラーになる |
| `MYVOIP_TLS` / `MYVOIP_PUBLIC_URL` | `files` / `https://…` | 公的な認証局の証明書を使う |
| `SIP_DOMAIN` | ホスト名 | IPv4（A）と IPv6（AAAA）の両方を DNS に登録する |
| `RELAY_IPV6` | `true` | App Store の審査では、IPv6 だけのネットワークでも動くことが求められる（Guideline 2.5.5） |
| `MYVOIP_ALLOWED_CLIENT_CIDRS` | 空 | 審査員の接続元は決まっていない |
| `UPSTREAM_SIP_HOST` | 審査専用の PBX | 外線をつながない。公開したサーバーを不正な発信に使われないようにする |

```bash
docker compose exec -it myvoip myvoip-server extension set --number 201 --display-name "Review 1"
docker compose exec myvoip myvoip-server enroll-code --extension 201 --reusable
```

- コードは20文字です。同じ内線で作り直すと、前の無期限のコードは使えなくなります。登録済みの iPhone も止めるときは `revoke-device` を実行します。
- 1つの内線で使える iPhone は1台です。同じコードで別の iPhone を登録すると、前の iPhone は使えなくなります。
- APNs の鍵は、利用者がいる環境とは分けます。アプリの Bundle ID に限定した鍵（Topic Specific）を作り、`net.nemnet-lab.myvoip` と `net.nemnet-lab.myvoip.voip` の両方のトピックを許可します。
- インターネットに公開するのは、HTTPS・SIP（UDP）・RTP だけにします。SIP は暗号化されないので、実在の個人情報を登録しないでください。
- `RELAY_IPV6` を変えたら、`docker compose up -d myvoip` のあとで `docker compose restart asterisk` を実行し、`docker compose exec asterisk asterisk -rx "pjsip show transports"` に `transport-udp6` があることを確かめます。IPv6 だけのネットワークにつないだ iPhone で、発信・着信・音声も確かめてください。

### Web 管理画面（Discord でログイン）

このサーバー（Apple の VoIP Push の証明書を持つサーバー）を複数の人で共用し、**利用者はそれぞれ自分の MikoPBX・Asterisk を持つ**構成のための画面です。利用者は自分で PBX の接続先を設定し、iPhone を作成して登録コードを発行します。中継用 Asterisk は、iPhone ごとの内線として、その利用者の PBX に登録します。

```
利用者 A の iPhone ─┐                     ┌─内線として登録─▶ 利用者 A の PBX（100.x.y.a）
利用者 B の iPhone ─┼─▶ このサーバー（共用）─┼─内線として登録─▶ 利用者 B の PBX（100.x.y.b）
                    └── VoIP Push（Apple） └─ …
```

画面は API と同じアドレス（`MYVOIP_PUBLIC_URL`）で開き、`MYVOIP_ALLOWED_CLIENT_CIDRS` の制限も同じく受けます。

| 利用者ができること | 内容 |
|---|---|
| PBX の設定 | 自分の PBX の SIP の接続先（Tailnet の IP アドレスとポート）。`MYVOIP_ALLOWED_PBX_CIDRS`（既定は Tailnet の `100.64.0.0/10` と `fd7a:115c:a1e0::/48`）の IP アドレスだけを受け付ける |
| iPhone を追加 | 自分の PBX で作った内線の番号と SIP パスワード（必要なら SIP ユーザー名・認証ユーザー名）を入力する。1つの内線で使える iPhone は1台。上限は `MYVOIP_MAX_PHONES_PER_USER`（既定 3） |
| 登録コードを発行 | アプリに入力する設定 URL・登録コード（10分・1回限り）と QR を表示する。機種変更のときも再発行する |
| 内線の設定の変更・削除 | SIP の設定の変更（パスワードは変えるときだけ入力）。削除すると端末・履歴・登録コードも消え、PBX への登録もやめる |
| PBX への接続状態 | 中継用 Asterisk から PBX に届いているか（30秒ごとの OPTIONS）を iPhone ごとに表示する |
| 保留音 | 自分の保留音（WAV・MP3、20MB・`MYVOIP_MOH_MAX_SECONDS` 秒まで、`MYVOIP_MOH_MAX_FILES_PER_USER` 個まで）を登録し、iPhone ごとに割り当てる。iPhone で保留したとき、相手にその保留音が流れる。割り当てていない iPhone は標準の保留音 |
| 電話に出られないとき | 出られなかった着信と、応答不可時間の着信で、発信者に案内音声を流すか、別の番号へ転送する。iPhone（内線）ごとに設定でき、一括設定を使うとすべての iPhone に同じ設定を使う（内線ごとの設定はグレーアウトし、内容は残る）。案内音声（WAV・MP3、20MB・2分まで、5個まで）を登録しなければ、既定の案内音声を流す |
| サポート用パスコード | 数字8桁（`SUPPORT_PASSCODE_MINUTES`、既定30分・1回限り）。管理者に伝えると、管理者が `SUPPORT_SESSION_MINUTES`（既定60分）だけ利用者の画面を開いて、PBX や iPhone の設定を代わりに操作できる。管理者の操作は利用者の画面の「操作の記録」に表示される |

管理者（`MYVOIP_ADMIN_DISCORD_IDS`）は「管理」画面で、サポートの開始、利用者のログイン停止、管理コマンドで登録した内線（例 9002）の利用者への割り当て・解除ができます。

- 別々の PBX に同じ内線番号（例 201）があっても使えます。サーバーは内線ごとに `mv` で始まる識別子を振り、中継用 Asterisk のエンドポイント名と iPhone の SIP ユーザー名に使います。アプリには PBX での内線番号を表示します。
- PBX からの着信は、登録時の `line` パラメーターだけでどの内線かを見分けます（PBX 側のエンドポイントは `identify_by=ip`）。ほかの利用者が SIP のユーザー名をまねて、別の利用者の iPhone に着信させることはできません。
- PBX 側のエンドポイントは、その内線の PBX のアドレスからの SIP だけを受け付けます（`deny`/`permit`）。`line` を言い当てても、ほかのアドレスからは着信を作れません。PBX をホスト名で指定した場合（`UPSTREAM_SIP_HOST`）は、この制限は付きません。IP アドレスで指定してください。
- 1人の利用者の設定に誤りがあっても、ほかの利用者の内線は登録されます（その内線だけを書かずに、ログに `relay: extension not registered to PBX` を出します）。

**保留音**

- iPhone で保留すると、中継用 Asterisk が相手（PBX 側）に保留音を流します。iPhone 用のエンドポイントの `moh_suggest` に、割り当てた保留音のクラス（`myvoip-moh-<保留音の ID>`）を指定します。
- アップロードされた WAV（PCM 8/16/24/32bit・浮動小数点）と MP3 を、サーバー内で 8kHz・モノラル・16bit の WAV に変換し（低域通過フィルターで折り返し雑音を除き、音量を -1dBFS にそろえる）、データベースに保存します。M4A・AAC などは受け付けません。外部のコマンドは使いません。
- 中継用 Asterisk には、共有ボリュームの `moh/<保留音の ID>/hold.wav` と `musiconhold_myvoip.conf` として書き出します。ファイル名・クラス名には ID だけを使い、利用者が付けた名前は使いません。
- **他人の保留音は扱えません**。試聴・削除・割り当てのどの操作も、保留音の持ち主がログイン中の本人であることを確かめ、違えば 404 を返します（存在するかも分からない）。内線への割り当ては、データベースでも「内線の持ち主と保留音の持ち主が同じ」ときだけ行います。管理者がサポートで利用者の画面を開いているときは、一覧・割り当て・追加・削除はできますが、試聴はできません。ログには利用者が付けた名前やファイル名を出しません。
- 内線の割り当てを解除すると、その内線の保留音の割り当ても外します（次の利用者に引き継がない）。

**電話に出られないとき（中継モードのみ）**

初めは「何もしない」になっていて、これまでどおり PBX に不応答・話中を返します。使うには Web 管理画面で設定します。

- **出られなかったとき**：時間切れ（呼び出す秒数は 15〜60 秒で指定）・拒否・通話中・着信の停止中・iPhone に届かないときに、案内音声か転送を行います。発信者が先に切ったときは何もしません。
- **応答不可時間**：曜日と時刻（3つまで、日をまたぐ指定もできる。時刻は `TZ`、既定は日本時間）の着信は、iPhone を鳴らさずに案内音声か転送を行います。履歴には「応答不可時間」として残り、不在着信の通知は送りません。祝日の指定はありません。
- **転送**：その内線から PBX への発信として転送先を最長30秒呼び出し、応答したら発信者とつなぎます。つながらなければ案内音声を流します。転送先に表示される番号は、PBX の設定によって内線の番号になります。外線への転送は PBX の発信ルートと通話料に従い、通話中は中継用 Asterisk と PBX を通り続けます。転送どうしが輪になったときは、途中で案内音声に切り替えて止めます。
- **呼び出しグループに入れている内線では使わないでください**。案内音声を流すと PBX からは電話に出たように見えるため、ほかの人が出る前に電話を取ってしまいます。
- PBX 側の呼び出し時間が「呼び出す秒数」（転送ではさらに30秒）より短いと、案内や転送の前に PBX が呼び出しを終えます。
- 案内音声は、共有ボリュームの `announce/<案内音声の ID>/guide.wav`（既定は `announce/default/guide.wav`）に書き出し、中継用 Asterisk が再生します。他人の案内音声を扱えないこと、サポート中の管理者が試聴できないことは、保留音と同じです。
- 既定の案内音声の文言と、合成に使った音声モデルのライセンス（CC BY 3.0）は [internal/audio/announcement/README.md](internal/audio/announcement/README.md) にあります。

**利用者の PBX に必要な設定**

- このサーバーの Tailnet のアドレスからの SIP（UDP、既定 5060）の登録と、音声（RTP。中継用 Asterisk の `RELAY_RTP_START`〜`RELAY_RTP_END`）を受け付ける。MikoPBX はファイアウォールや「信頼するネットワーク」の設定を確認する。
- コーデックに G.711（alaw・ulaw）を含める。
- PBX が LAN にある場合、Tailnet の相手に対して SIP の Contact や SDP の音声アドレスに Tailnet のアドレスを使うようにする（[Tailscale だけで使う構成](#tailscaletailnetだけで使う構成)の「MikoPBX 側の注意」と同じ）。

**Tailnet の構成**

- このサーバー・利用者の PBX・利用者の iPhone が同じ tailnet にいれば、追加の設定は要りません（ACL で、iPhone → このサーバーの HTTP と SIP・RTP、このサーバー ↔ PBX の SIP・RTP を許可します）。
- 利用者がそれぞれ別の tailnet を使う場合は、Tailscale のマシンの共有（node sharing）で、このサーバーを利用者の tailnet に、利用者の PBX をこのサーバーの tailnet に共有します。共有されたマシンからは通信を始められないため、PBX からこのサーバーへの着信の INVITE は、このサーバーからの登録・OPTIONS（30秒ごと）で開いた経路を使って届きます。共有の構成では、着信と音声を実機で確かめてから使ってください。

**設定手順**

1. [Discord Developer Portal](https://discord.com/developers/applications) でアプリケーションを作成し、「OAuth2」で Client ID と Client Secret を控える。
2. 同じ画面の Redirects に `MYVOIP_PUBLIC_URL` + `/auth/discord/callback`（例 `http://100.x.y.z/auth/discord/callback`）を登録する。認可コードの交換はこのサーバーから Discord へ送るため、Discord からこのサーバーへ届く必要はありません（Tailnet 内だけでも動きます）。
   - http のアドレスを Discord が受け付けない場合は、Tailscale の MagicDNS 名で HTTPS にします（`tailscale cert <名前>.<tailnet>.ts.net` で証明書を作って `certs/` に置き、`MYVOIP_TLS=files`、`MYVOIP_PUBLIC_URL=https://<名前>.<tailnet>.ts.net`）。
3. `.env` に `DISCORD_CLIENT_ID`・`DISCORD_CLIENT_SECRET`・`MYVOIP_ADMIN_DISCORD_IDS`（自分の Discord ユーザー ID。Discord の設定で開発者モードを有効にすると、プロフィールからコピーできる）を設定する。
4. ログインできる人を決める。`DISCORD_GUILD_ID` を指定するとその Discord サーバーのメンバーだけ、さらに `DISCORD_ROLE_IDS` を指定するとそのロールを持つメンバーだけがログインできる。個別に許可する人は `DISCORD_ALLOWED_USER_IDS`。どれも指定しなければ管理者だけがログインできる。
5. `docker compose up -d --build --no-deps myvoip` で反映し、`MYVOIP_PUBLIC_URL` をブラウザで開く。

**ログイン後の権限の確認**：ログインの条件（ギルドのメンバー・ロール）は、ログインのときだけでなく、**画面を開く・操作するたび**に Discord に問い合わせて確かめます。ギルドから外れた・ロールを外された利用者は、次の操作でログアウトになります。

- 確かめた結果は `DISCORD_RECHECK_SECONDS`（既定 10 秒。0 なら要求のたび）の間だけ使い回します。
- Discord に確かめられないとき（Discord の障害・回数制限）は、確かめられるまで操作を受け付けません（503）。
- `DISCORD_BOT_TOKEN` を設定すると、Bot として確かめます（推奨）。Developer Portal の「Bot」でトークンを作り、Bot を `DISCORD_GUILD_ID` のサーバーに参加させます（権限の付与は不要）。利用者の Discord のトークンを保存せずに済み、回数制限にも余裕があります。
- `DISCORD_BOT_TOKEN` が空なら、ログインした利用者の Discord のアクセストークンを暗号化してセッションに保存し、それで確かめます。ログインの有効時間は、このトークンの期限（7日）を超えません。
- 管理者（`MYVOIP_ADMIN_DISCORD_IDS`）と `DISCORD_ALLOWED_USER_IDS` は `.env` の一覧で判断します（外すときは `.env` を変えて myvoip を再起動する）。
- この確認は Web 管理画面のものです。登録済みの iPhone の着信・発信は、利用者がログインできなくなっても止まりません。止めるときは、管理者が内線の割り当てを解除するか `revoke-device` を実行します。

**管理コマンドで登録済みの内線（例 9002）を Web に移す**：管理者が自分も Discord でログインして「PBX の設定」を保存し、管理画面で 9002 を自分に割り当てます。割り当てた内線は、利用者の PBX の設定があればそちらへ、なければ既定の PBX（`UPSTREAM_SIP_HOST`）へ登録します。

> **直接モードでの注意**：直接モード（中継用 Asterisk を使わない構成）では、iPhone が MikoPBX に直接登録するため、利用者ごとの PBX には対応しません。Web 管理画面は中継モードで使ってください。

## 5. テスト着信

アプリの「設定 → 接続を確認」で確認を実行し、「テスト着信を受ける」を押します。

1. サーバーが VoIP Push を送り、iPhone に着信画面が出る（画面ロック中・アプリ終了後でも）
2. 応答すると、ガイダンス音声（`TEST_CALL_SOUND`、既定は `sound:vm-intro`）が流れる。MikoPBX にない音声を指定すると何も流れず、ログに `playback failed` が出る（15秒後に次へ進む）
3. ビープ音の後に4秒間話すと、その声がそのまま再生される（送話・受話の両方向を確認）
4. 自動で終了する

声の折り返し（手順3）には、Asterisk の ARI 録音の保存先 `<astspooldir>/recording` が必要です。ない場合はガイダンスのあと少し待って終了します（受話の確認はできますが、送話は確認できません）。MikoPBX 2024.1 では `astspooldir` が `/storage/usbdisk1/mikopbx/astspool` などになっているので、その下に `recording` ディレクトリを作ってください。テストの録音はサーバーが終了時に削除します。

着信しない・音声が出ないときは [9. トラブルシューティング](#9-トラブルシューティング)へ。

## MikoPBX 2024.1 での ARI の有効化

MikoPBX 2024.1 の画面には ARI を有効にする項目がないため、次のように設定します（2024.1.114 で確認）。

- 「システムファイルのカスタマイズ」で `modules.conf` を **script モード**にし、`res_ari` などの load 行と `ari.conf`（ユーザー `myvoip`）を生成する。設定の再生成や core reload の後も保たれる。
- この項目を画面から保存すると **core restart になり、全通話が切れる**。変更は通話のない時間に行う。
- ARI の URL は `http://<MikoPBX>:8088/asterisk/ari`（WebSocket は `/asterisk/ari/events`）。
- Asterisk の ARI ユーザーはアプリケーション名ごとの制限を持たないため、`ARI_APP=myvoip` のままでよい。

## Docker の既定のアドレス帯との衝突

Docker は既定で `172.17.0.0/16`・`172.18.0.0/16` などをコンテナ用に使います。LAN が同じアドレス帯だと、Docker が動いているホスト（このサーバー・MikoPBX のホスト）からその LAN へ届かなくなります。LAN と重なる場合は、`/etc/docker/daemon.json` の `bip` と `default-address-pools` を、使っていないアドレス帯（例 `10.200.0.0/16`）に変えてください。

```json
{
  "bip": "10.200.0.1/24",
  "default-address-pools": [{"base": "10.200.0.0/16", "size": 24}]
}
```

変更には Docker の再起動が必要です（MikoPBX を Docker で動かしている場合は通話が切れます）。

## 6. 着信ルート（MikoPBX）

ほかの内線・外線から iPhone 用の番号への着信を、SIP の登録状態にかかわらず次のダイヤルプランで渡します。

```
Stasis(myvoip,201)
```

- 第2引数はサーバーに登録した内線番号です。
- サーバーは端末へ発呼するとき、ダイヤルプランを通らず `PJSIP/<endpoint>` を直接呼びます。そのため、iPhone 用 SIP 内線への着信が再びこのルートに入るループは起きません。
- MikoPBX の「ダイヤルプランアプリケーション」などの管理画面で保持できる方法で設定してください。生成済みの設定ファイルを直接書き換える方法は、設定の再生成で消えるため使いません。

利用者がダイヤルする番号を `Stasis` に向ける方法の例（MikoPBX 2024.1）：

- **別の番号から渡す**：ダイヤルプランアプリケーションで、別の番号（例 `7201`）に `Stasis(myvoip,201)` を書く。保存しても dialplan reload だけで済む。内線番号そのものへの着信は iPhone に届かない（アプリは相関ヘッダーのない INVITE を拒否する）。
- **内線番号への着信を渡す**：MikoPBX が生成する `[internal-users]` は、Dial の前に `internal-users-custom` コンテキストに同じ番号があればそちらへ Gosub する。「システムファイルのカスタマイズ」で `/etc/asterisk/extensions.conf` に次を追記する（append モード。保存時は reload だけで通話は切れない）。不在時の転送やボイスメールは Stasis 側で扱うことになる。

  ```
  [internal-users-custom]
  exten => 201,1,Stasis(myvoip,201)
   same => n,Hangup()
  ```

### 内線の登録数の設定

アプリは SIP 接続を張り直すたびに新しい Contact（接続世代 `myvoip-reg=…` 付き）で登録します。サーバーは ARI で PJSIP エンドポイントのイベント（`ContactStatusChange`）を購読して登録先を把握し、ready のときに今回の Contact だけを直接呼ぶ（`PJSIP/<内線>/sip:…`）ため、古い Contact が残っていても誤った宛先には発呼しません。実際の着信では、発信側のチャネル上で `PJSIP_DIAL_CONTACTS` も評価します（ARI のグローバル変数の取得は関数を評価しないため、チャネル経由で読む）。それでも、MyVoIP 専用の内線は `max_contacts=1`・`remove_existing=yes` にしておくと、MikoPBX 側の Contact の一覧が分かりやすくなります。

## 7. 運用

| 作業 | コマンド |
|---|---|
| ログ | `docker compose logs -f myvoip`（呼ごとの `call_id` で追跡できる） |
| 端末一覧 | `docker compose exec myvoip myvoip-server devices` |
| 端末の失効 | `docker compose exec myvoip myvoip-server revoke-device --device d-xxxx` |
| 更新 | `docker compose up -d --build`（すべて）。myvoip だけなら `docker compose up -d --build --no-deps myvoip`（中継用 Asterisk を再起動しない。中継用 Asterisk の再起動は通話が切れるので、通話のない時間に行う） |
| 中継用 Asterisk のイメージの更新が必要な変更（`asterisk/` 以下。例：保留音の設定 `musiconhold.conf` の追加） | `docker compose up -d --build asterisk`（中継用 Asterisk が再起動し、通話が切れる。通話のない時間に行う） |
| 中継用 Asterisk の設定を反映し直す | `docker compose exec myvoip myvoip-server relay sync`（通話は切れない） |
| バックアップ | `docker compose exec -T db pg_dump -U myvoip myvoip \| gzip > backup-$(date +%F).sql.gz`（`.env` と `secrets/` も別途保管） |

- 履歴は180日を過ぎると自動で削除します。
- **ログ**：コンテナのログはホストの journald に送ります（`docker compose logs` はそのまま使える。`journalctl -t myvoip/<コンテナ名>` でも読める）。保存期間と容量は `deploy/journald-myvoip.conf`（3か月・1GB。ホストの journal 全体にかかる）で決めます。リバースプロキシのアクセスログには、登録コードや Discord の認可コード（クエリー文字列）を残しません。中継用 Asterisk は通話記録（CDR）をファイルに残しません。
- 中継用 Asterisk は、使わない機能（AMI・`/httpstatus`・電話機のプロビジョニング・Prometheus・SIP over WebSocket・見本のダイヤルプラン・CDR）を止めています（`asterisk/templates/`）。
- **Asterisk の更新**：中継用 Asterisk は公式のソース（downloads.asterisk.org）からビルドし、版を `asterisk/Dockerfile` の `ASTERISK_VERSION` と `ASTERISK_SHA256` で固定しています。Web 管理画面の「管理」に、使用中の版・入手元・同じ系統（22.x など）の最新版・更新の有無が出ます（最新版は GitHub の公式リリース一覧を6時間ごとに確認。止めるなら `ASTERISK_UPDATE_CHECK=false`）。更新の手順：
  1. `asterisk/Dockerfile` の `ASTERISK_VERSION` を新しい版に、`ASTERISK_SHA256` を `https://downloads.asterisk.org/pub/telephony/asterisk/releases/asterisk-<版>.sha256` の値に書き換える
  2. 通話のない時間に `docker compose up -d --build asterisk`（ビルドに10分ほどかかる。入れ替えのあいだ通話は切れる）
  3. 管理画面で使用中の版が変わり、「最新です」になったことを確かめる
- `MYVOIP_SECRET_KEY` を失うと、登録済みの SIP パスワードを復号できなくなります。その場合は `extension set` をやり直してください。

### GitHub Actions による反映

| 操作 | 反映先 |
|---|---|
| `develop` に push し、CI が通る | 開発用サーバー（runner `myvoip-dev`） |
| `main` への PR をマージし、CI が通る | 本番サーバー（runner `myvoip-prod`。リポジトリの変数 `PRODUCTION_DEPLOY_ENABLED=true` のとき） |

`main` への直接の push はできません。PR のマージを本番への反映の承認とします（GitHub では自分の PR を自分で承認できないため）。

- 反映の流れ：コミットと空き容量（5GB 以上）の検証 → ビルド → 通話がなくなるのを待つ（最長20分。超えたら中止）→ データベースのバックアップ（`/var/lib/myvoip-deploy/backup`、直近5件）→ 入れ替え → ヘルスチェック・ARI・PBX への登録数の確認。失敗したら直前のコミットに戻します（データベースのマイグレーションは戻りません）。
- 列の削除・名前の変更など、戻せない可能性のあるマイグレーションを含む変更は自動では反映せず、失敗にします。サーバーで手動で反映してください。
- 中継用 Asterisk のイメージは `asterisk/` に変更があるときだけ作り直します。
- **開発用の目印**：`develop` を反映したサーバーの Web 管理画面には、紫色の「開発環境」の帯、タブの題名の【開発環境】、色の違うタブのアイコンが出ます。`main` を反映した本番には出ません。反映元のブランチ名（反映処理の `DEPLOY_BRANCH`）から決まるので、サーバーごとの設定は要りません。手で `docker compose up` する開発機では、`.env` に `MYVOIP_ENVIRONMENT=development` を書いてください（書かずに実行すると目印が消えます）。
- `.env` と `secrets/` は反映の対象外です。項目を増やしたときは、各サーバーで先に追記してください。
- 導入：反映先で `deploy/actions/install.sh <myvoip-dev または myvoip-prod> <ブランチ> <ディレクトリ>` を実行します。`deploy/actions/` を変えたときも、もう一度実行してください（自動では更新されません）。
- リポジトリは公開なので、runner は専用のユーザー `gha-runner` で動かし、許すのは反映処理（`myvoip-deploy.service`）の起動だけです。docker は使えず、LAN・Tailnet への通信も止めています。反映処理は、決まったブランチに含まれるコミットだけを受け付けます。フォークからの PR のワークフローは、必ず承認してから実行する設定にしてください。
- **フォークからの PR のワークフローを承認する前に、必ず `.github/workflows/` の差分を見てください。** 書き換えられたワークフローを承認すると、runner 上で `gha-runner` として任意の処理が動き、居座られるおそれがあります（できるのは、決まったブランチのコミットの反映の起動と、外向きの通信まで）。LAN にグローバル IPv6 がある場合、その宛先は遮断されません。
- マージとは別に反映の時間を選びたい場合は、リポジトリの Environments → `production` に Required reviewers を設定します。マージ後、Actions の画面で承認すると反映が始まります。
- 反映先のディレクトリは、ブランチではなく特定のコミットを指す状態（detached HEAD）になります。手で `git pull` しないでください。反映済みのコミットは `git rev-parse HEAD`、直近の結果は `/var/lib/myvoip-deploy/status` で確かめます。
- 失敗したとき：Actions のログには要約だけが出ます。詳しくはサーバーで `journalctl -u myvoip-deploy`。

## 8. 設定値（.env）

[.env.example](.env.example) を参照してください。

## 開発

```bash
gofmt -l .                          # 何も出なければよい
go vet ./...
go test -race ./...                 # Go 1.24 以降。-race には C コンパイラ（gcc）も必要
docker compose build myvoip         # イメージのビルド
```

| 場所 | 内容 |
|---|---|
| `cmd/myvoip-server` | サーバー本体と管理コマンド |
| `asterisk/` | 中継用 Asterisk のイメージと設定のひな形 |
| `internal/relay` | 中継用 Asterisk の内線ごとの設定の生成 |
| `internal/calls` | 呼制御（着信の保持・Push・ready の照合・端末への発呼・ブリッジ・終了処理） |
| `internal/api` | アプリ向け HTTP API と呼状態の WebSocket |
| `internal/ari` | ARI クライアント |
| `internal/apns` | APNs（VoIP Push・一般通知）クライアント |
| `internal/store` | PostgreSQL（試験用のメモリ実装あり） |
| `proxy/` | Caddy・Nginx の設定 |

## 9. トラブルシューティング

| 症状 | 確認すること |
|---|---|
| ログに `ARI events disconnected` | `ARI_URL`・ユーザー・パスワード、MikoPBX の ARI 設定、LAN の到達性 |
| `voip push failed ... InvalidProviderToken` | `APNS_KEY_ID`・`APNS_TEAM_ID`・`secrets/apns.p8` の組み合わせ |
| `voip push failed ... BadDeviceToken` | アプリの APNs 環境とキーの環境の不一致（TestFlight は本番） |
| `registered contact not found` | iPhone が MikoPBX に登録できていない。iPhone が LAN・VPN につながっているか、`SIP_DOMAIN`・`SIP_TRANSPORT`・ポート、内線の SIP パスワード。登録はできているのに出る場合は、ログに `ARI subscribed source=endpoint:PJSIP` と `contact status` が出ているか |
| 応答後に無音・片通話 | MikoPBX の RTP ポートへの到達性（VPN の経路・ファイアウォール）、MikoPBX の NAT 設定 |
| テスト着信でガイダンスのあと声が返らずに終わる | ログに `test recording failed`。MikoPBX の `<astspooldir>/recording` を作る |
| `SIP_SRTP=mandatory` で通話できない | MikoPBX 側で SRTP が有効か。不要なら `optional` にする |
| アプリで登録時に通信できない | iPhone から `MYVOIP_PUBLIC_URL` に届くか（LAN・VPN の接続）。初回は iPhone の「ローカルネットワーク」許可を求められるので許可する |
| API が 403 `client_not_allowed` | `MYVOIP_ALLOWED_CLIENT_CIDRS` の範囲外から接続している（ログの `client` を確認）。Tailnet 経由で接続しているか |
| ARI に接続できない（404） | 直接モードの MikoPBX 2024.1 は `ARI_URL` に接頭辞 `/asterisk` が必要 |
| 中継モードで MikoPBX に登録できない | `docker compose exec asterisk asterisk -rx "pjsip show registrations"`。`UPSTREAM_SIP_HOST`・内線の SIP パスワード・MikoPBX への到達性。`Rejected` でログに `Authentication credentials not accepted` が出るなら、内線がないか SIP パスワードの誤り |
| ログに `ARI subscription failed ... Event source does not exist` が続く | 内線が1つも登録されていないあいだは正常。内線を登録すると `ARI subscribed` になる |
| 管理画面・API がタイムアウトする | 端末の Tailscale が接続中か、端末の一覧にこのサーバーが出ているか（別の tailnet なら共有が必要） |
| 中継モードで ARI に接続できない | `ARI_URL` が `MYVOIP_DOCKER_GATEWAY` のアドレスか。Compose のネットワークを変えたら `docker compose down` してから `up` する |
| アプリで「登録コードが無効」 | 10分の期限切れ・使用済み。コードを再発行する |

## ライセンス

[MIT](LICENSE)
