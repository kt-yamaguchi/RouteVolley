# RouteVolley

English: [README.md](README.md)

RouteVolley は、ルータ（DUT）の **BGP経路学習性能（データプレーン収束時間）** を計測する試験ツールです。
DUTに最大200万経路をeBGPで一気に広報し、全プレフィックス宛てのプローブ（UDP）を1秒周期で送り続けて、
各プレフィックスに初めてプローブが届いた時刻から「実際に転送できるようになるまでの時間」を求めます。
計測手法は [RFC 7747](https://www.rfc-editor.org/rfc/rfc7747) の考え方に沿っています。

```
            ポートB（送信）                       ポートA（BGP＋受信）
 テスタ ──── プローブ ────▶  DUT  ──── プローブ ────▶ テスタ
                              ▲
                              └──── BGP UPDATE（最大200万経路）──── テスタ
```

- Linux（Ubuntu 24.04）上で動く Go の単一バイナリ（Web画面を埋め込み）
- IPv4 / IPv6 ユニキャスト、eBGP、4オクテットAS、MP-BGP、Extended Message（RFC 8654）
- プローブ送受信は AF_XDP（ゼロコピー／コピー）。使えない環境では AF_PACKET で動作
- Web画面で設定・開始・停止・進捗（1秒ごと）・結果閲覧・過去結果の比較（グラフは Apache ECharts）
- 結果は CSV / JSON で出力
- 経路印加（F-18）: 最大200万経路をDUTに広報し、停止するまで維持する（トラフィックなし、計測なし）
- ローカルアカウント（管理者・利用者）でのログイン、有効期限つきの一時アカウント、API トークン、操作ログ、HTTPS（F-19）
- ポート設定（F-20）: ポートA・BのVLANと IPv4/IPv6 アドレスを、Web画面・API・コマンドラインから RouteVolley が設定する
- Web画面とコマンドラインツールは英語（既定）と日本語に対応

> **状態**: 設計書のフェーズ1〜4、経路印加（F-18）、アカウントとログイン（F-19）、ポート設定（F-20）を実装済み。初版の後、自前で実装していた部分の一部（XDPプログラムの読み込み、YAML、WebSocket、グラフ）を
> 設計書どおりのライブラリに差し替えました。機能は Ubuntu 24.04（カーネル 6.8）で、実機ルータとの試験は 1Gbps 接続（Intel X550、ゼロコピー）で100万経路まで確認しています。
> 拡張機能 F-13〜F-17 は今後の予定です。既知の制限は [CHANGELOG.md](CHANGELOG.md)（英語）を参照してください。

## 必要なもの

| 項目 | 内容 |
| --- | --- |
| OS | Ubuntu 24.04 LTS（Linuxカーネル 6.8） |
| 権限 | root（または CAP_NET_ADMIN・CAP_NET_RAW・CAP_BPF・CAP_SYS_ADMIN・CAP_NET_BIND_SERVICE） |
| NIC | AF_XDPゼロコピー対応NIC（Intel E810/X710、NVIDIA ConnectX-5以降など）を推奨。ポートA・Bは別の物理ポート、10G以上 |
| ハードウェア目安 | CPU 8コア以上、メモリ16GB以上 |
| ビルド | Go 1.25 以上（Ubuntu 24.04 の apt の Go は古いので https://go.dev/dl/ から入れる。Goモジュールは自動で取得）。Web画面を変更する場合のみ Node.js（npm） |

## ビルドとインストール

リリース版（Linux、x86-64）を使う場合は、[Releases](https://github.com/kt-yamaguchi/RouteVolley/releases) からアーカイブと `SHA256SUMS` をダウンロードします。ビルドは不要です:

```sh
sha256sum -c SHA256SUMS
tar xzf routevolley-0.1.0-linux-amd64.tar.gz && cd routevolley-0.1.0-linux-amd64
sudo install -m 0755 bin/routevolley bin/probe-bench /usr/local/bin/
sudo install -d /etc/routevolley /var/lib/routevolley
sudo install -m 0644 deploy/config.example.yaml /etc/routevolley/config.yaml   # 初回だけ（既存のファイルを上書きする）
```

ソースからビルドする場合:

```sh
make build          # bin/routevolley, bin/probe-bench, bin/fakedut
sudo make install   # /usr/local/bin と /etc/routevolley/config.yaml（例）を配置
```

Web画面はビルド済みのファイル（`web/dist`）をリポジトリに含めているので、Goだけでビルドできます。
`web/src`（TypeScript）や `web/static` を変更したとき、また依存ライブラリ（Go・npm）を変えたときは、`web` で一度 `npm ci` を実行してから `make web` で `web/dist` を作り直してください。
型検査は TypeScript、1ファイルにまとめるのは esbuild です。同時に、バイナリに含まれるサードパーティのライセンスを `web/dist/THIRD_PARTY_LICENSES.txt` に集めます。

開発は macOS でもできます。送受信（AF_XDP / AF_PACKET）と fakedut は Linux 専用なので、macOS では `go vet ./...` と `go test ./...` でそれ以外の部分（BGP、試験設定、結果、API、Web画面）を確認します（`make build` は Linux 用）。
macOS で `routevolley serve` を起動すると、Web画面と結果の閲覧は動きます（試験の実行はできません）。

systemd で動かす場合は `deploy/routevolley.service` を使います。

## 使い方

### 1. テスタの準備

システム設定（`/etc/routevolley/config.yaml`）でポートA・Bのインターフェース名と使うCPUを指定します。例は `deploy/config.example.yaml`。

```yaml
web:
  listen: "0.0.0.0:8080"   # HTTPS（「アカウントとログイン」を参照）
data_dir: "/var/lib/routevolley"
ports:
  a: { ifname: "ens1f0", xdp_mode: "auto", queues: 0 }   # 0 = 全キュー
  b: { ifname: "ens1f1", xdp_mode: "auto", queues: 0 }
cpu:
  tx_cores: [2, 3]
  rx_cores: [4, 5]
```

ポートA・BのVLANとアドレスは RouteVolley が設定します（「ポート設定（F-20）」を参照）。最初に起動する前に:

- 2つのポートを netplan / systemd-networkd の管理から外します（`/etc/netplan/*.yaml` から該当の記述を消して `sudo netplan apply`）。外さないとポート設定が上書きされることがあります。RouteVolley は netplan を変更せず、systemd-networkd が管理しているポートには警告を出します
- 管理用のインターフェースをポートA・Bにしないでください。デフォルトルートや Web画面の待ち受けアドレスがあるポートでは、RouteVolley は起動しません
- ポートに既にあるアドレス（以前の版のために `ip addr add` で設定したものなど）は、最初の起動時に引き継ぎます。無ければ「ポート設定」画面か `routevolley port set` で設定します

### 2. DUTの準備（設計書2章の前提条件）

- 試験用プレフィックスを含む**デフォルトルートや集約経路がない**こと（あると事前チェックで検出して試験を始めません）
- ポートA側のeBGPピアから学習した経路をそのままFIBに入れること（フィルタや maximum-prefix で弾かない）
- ポートB側のインターフェースでプローブを受け取ってルーティングできること
- **DUT自身のアドレス**（インターフェースやループバックのアドレス）が試験用プレフィックスの範囲に入っていないこと。そのアドレス宛てのプローブはDUTで終端されてポートAに戻らないため、そのプレフィックスは未到達のままになります。経路の広報前にも戻ってこないので、事前チェックでは検出できません

### 3. Web画面から試験する

```sh
sudo routevolley serve -c /etc/routevolley/config.yaml
```

ブラウザで `https://<テスタ>:8080/` を開いてログインし（最初の管理者は「アカウントとログイン」を参照）、「試験設定」で設定を保存し、「試験実行」で開始します。
試験は 待機 → 準備 → BGP確立待ち → 事前チェック → 計測中 → 後処理 の順に進み、
計測中は到達状況が1秒ごとにグラフ表示されます。終了後は「結果一覧・比較」で結果の詳細、CSV/JSONの出力、「重ねて比較」で複数結果の重ね合わせができます。
結果詳細と比較のグラフは、マウスホイールや下のスライダーで時間軸を拡大でき、右上のボタンで範囲を選んで拡大・元に戻す・PNGで保存ができます。

Web画面は最初は英語で表示されます。サイドメニュー下の「English / 日本語」で日本語に切り替えられます。再読み込みなしですぐに切り替わり、選んだ言語はブラウザに保存されます（localStorage）。ブラウザの言語設定による自動切り替えはしません。
日時は `YYYY-MM-DD HH:mm:ss`（ローカル時刻）、数値は3桁区切り、時間の単位は ms / s で表示します。

### 4. コマンドラインで試験する（フェーズ3）

```sh
sudo routevolley run -c /etc/routevolley/config.yaml -t test.json     # 試験設定ファイルを指定
sudo routevolley run -c /etc/routevolley/config.yaml -profile MX204   # 保存済みプロファイル
sudo routevolley run -c /etc/routevolley/config.yaml                  # Web画面で保存した現在の設定
```

試験設定の例は `testenv/test-frr.json`。全プレフィックスに到達すれば終了コード0、それ以外は1です。

出力は英語です。日本語にするには `-lang ja` を付けます（`routevolley run -lang ja ...`、使い方の表示は `routevolley -lang ja`）。`serve`、`version`、`probe-bench` でも同じです。

### 5. 性能検証ツール（フェーズ1）

BGPなしで、ポートBからプローブを指定レートで送り、ポートAで受信・集計します。

```sh
# ポート同士を直結して、IPv4を200万パケット/秒で60秒
sudo probe-bench -tx ens1f1 -rx ens1f0 -family 4 -rate 2000000 -duration 60 -tx-cores 2,3 -rx-cores 4,5
# IPv6
sudo probe-bench -tx ens1f1 -rx ens1f0 -family 6 -rate 2000000 -duration 60 -tx-cores 2,3 -rx-cores 4,5
# DUTを経由する場合は -dst-mac にDUTのポートB側MACを指定（DUTに宛先プレフィックスへの経路が必要）
```

毎秒の送受信レートを表示し、最後に「PASS (no drops, no late transmission)」または「FAIL」を判定します。`-lang ja` を付けると日本語（「合格（取りこぼしなし、送信遅延なし）」/「不合格」）で表示します。

### 6. 経路印加（F-18）

経路印加は、ポートAのBGPセッションでDUTに経路を広報し、停止ボタンを押すまでそのまま維持する機能です。
DUTにインターネット規模の経路表を載せておきたいときや、DUTが経路・属性をどう扱うかを見たいときに使います。
トラフィックは流さず、計測もしません。結果やログも保存しません。ポートB・プローブ・XDPは使いません。
経路印加と収束試験は同時に実行できません。どちらかの実行中にもう一方を開始しようとすると、理由を示して拒否します。

> **注意**: 印加する経路は実在するインターネットのアドレス（1.0.0.0、2400:: など）です。
> DUTからインターネットや他のルータへ経路が漏れない構成で使ってください。

Web画面では、サイドメニューの「経路印加」を開きます。設定、開始・停止、状態（1秒ごとに更新）が1画面にまとまっています。
状態は、全体の状態、BGPセッションごとの状態、広報した経路数 / 設定した経路数、UPDATE送信完了までの時間、経過時間、DUTから受信したUPDATE数、直近のエラーです。
「印加する経路」には、開始前に、ファミリごとのアドレス範囲・アドレス空間に占める割合・経路長と、送信する AS_PATH が表示されます。
「設定を保存」で現在の印加設定（`<data_dir>/inject.json`。プロファイルはありません）として保存し、「確認」は検証だけを行います。

状態: 停止中 → BGP確立待ち → 広報中 → 広報完了（維持中）→ 停止処理中 → 停止中。
UPDATE はあらかじめ全部組み立てておき、DUTが受け取れる限りの速さで送ります。維持中は KEEPALIVE でセッションを保ちます。
3分以内にセッションが確立しないとき、設定に誤りがあるとき、セッションが切れたときは、理由を表示して停止中に戻ります（自動では再接続しません）。
2本のセッション（IPv4 と IPv6）のうち1本が切れたときは、残りのセッションに停止時の動作を行います。
広報中に停止すると、UPDATE の送信をメッセージの区切りで打ち切ってから、設定したすべての経路に停止時の動作を行います。

| 設定項目 | 既定値 | 説明 |
| --- | --- | --- |
| アドレスファミリ | IPv4 と IPv6 | `ipv4` / `ipv6` / `both` |
| BGP | 自AS 65001、DUTのAS 65000、能動接続、ホールド90秒、キープアライブ30秒、Extended Message 自動、セッションは別々 | 試験設定と同じ項目。ルータIDは必須 |
| ポートAのアドレス | — | 印加設定には含まない。ポート設定のものを使う（「ポート設定（F-20）」を参照）。NEXT_HOP に使う（IPv6 はグローバルアドレス） |
| 経路（ファミリごと） | 各10万、増分、開始 1.0.0.0 / 2400:: | 合計200万まで |
| 生成方法 | 増分 | **増分**: 開始アドレスから /24（IPv4）または /48（IPv6）を連続で並べる。開始アドレスはその境界に揃っている必要がある。**インターネット分布**: インターネットの経路表の比率で経路長を決める |
| 最小・最大プレフィックス長 | /16〜/24（IPv4）、/29〜/48（IPv6） | インターネット分布のときだけ。指定できる範囲は /8〜/32、/16〜/64 |
| コミュニティ | — | `AS:値` または `no-export` / `no-advertise` / `no-export-subconfed`。32個まで |
| ラージコミュニティ | — | `global:local1:local2`（RFC 8092）。32個まで |
| 追加AS_PATH | — | 自AS（常に先頭）の後ろに付けるAS番号。254個まで。4オクテットASも使える（DUTが対応していなければ AS4_PATH を付ける）。同じ番号を繰り返すとプリペンドになる |
| 停止時の動作 | 取り消してから切断 | `withdraw`: すべての経路を取り消してから Cease。`close`: そのまま Cease |

ORIGIN は常に IGP です。すべての経路に同じ属性を付けます。

インターネット分布: 経路長ごとの経路数は、インターネットの経路表の分布表（`internal/routegen/dist.go`、出典と日付つき）から最大剰余法で配分し、
最小・最大の範囲外の経路長は最小・最大に寄せます。経路の順番は固定のシードでシャッフルし（同じ設定からは常に同じ経路ができる）、
各プレフィックスを開始アドレス以降で空いている最も低い境界に置きます（境界合わせで空いた隙間は、後から来る長いプレフィックスで埋めます）。
IPv4 は 0.0.0.0/8、127.0.0.0/8、224.0.0.0/3 を避けます。IPv6 の経路は 2000::/3 の中に収まる必要があります。
経路が収まらないときは、送信前に、何経路まで収まるか・空間をどれだけ使うかを示してエラーにします。

設定の例（`inject.json`。`GET /api/inject/config` と同じ形式）:

```json
{
  "family": "both",
  "bgp": {"local_as": 65001, "peer_as": 65000, "peer4": "192.0.2.2", "peer6": "2001:db8:a::2", "router_id": "192.0.2.1"},
  "ipv4": {"count": 900000, "method": "internet", "start": "1.0.0.0", "min_len": 16, "max_len": 24},
  "ipv6": {"count": 200000, "method": "internet", "start": "2400::", "min_len": 29, "max_len": 48},
  "attrs": {"communities": "65001:100 no-export", "large_communities": "65001:1:2", "as_path": "65010 4200000000"},
  "stop": "withdraw"
}
```

コマンドラインから:

```sh
sudo routevolley inject -c /etc/routevolley/config.yaml                 # Web画面で保存した現在の印加設定
sudo routevolley inject -c /etc/routevolley/config.yaml -f inject.json  # 設定ファイル
```

アドレス範囲と AS_PATH を表示し、その後イベント（セッション確立、広報完了など）を表示します。Ctrl-C で停止時の動作を行います
（もう一度押すと、停止時の動作を終えずに終了します）。エラーで停止したときの終了コードは1です。`-lang ja` で日本語表示になります。
ポートAのインターフェースはシステム設定（`-c`）、そのアドレスはポート設定、BGPの設定は印加設定のものを使います。

## ポート設定（F-20）

RouteVolley はポートA・BのVLANとアドレスを管理します。試験と経路印加は、テスタ側のアドレスをこのポート設定から取ります。
試験設定に残るのはDUT側（ゲートウェイとBGPピア）だけです。ポート設定は管理者も利用者も変更でき、変更はすべて操作ログに記録します。

| 項目 | 値 |
| --- | --- |
| VLAN | なし（タグなし）または 1〜4094。VLAN を指定すると、アドレスは RouteVolley が作る VLAN サブインターフェース `<インターフェース>.<VLAN ID>`（例: `ens1f0.100`）に付ける |
| IPv4 | アドレス/プレフィックス長を1つ、またはなし |
| IPv6 | グローバルアドレス/プレフィックス長を1つ、またはなし。IPv6 のリンクローカルアドレスはそのまま残す |

インターフェース名はシステム設定のもので、表示するだけです。

### ポート設定の変更

サイドメニューの「ポート設定」に、ポートごとの設定とインターフェースの実際の状態（アドレス、リンク、速度、MAC、rx-vlan-offload）を並べて表示し、違いがあれば一覧にします。
「適用」は確認（ポートの通信が一時的に途切れることがあります）のあと、すぐに設定を反映して、変更した内容を表示します。
Web画面に接続できないときなどは、コマンドラインからも変更できます:

```sh
sudo routevolley port show -c /etc/routevolley/config.yaml
sudo routevolley port set -c /etc/routevolley/config.yaml a -ipv4 192.0.2.1/30 -ipv6 2001:db8:a::1/64
sudo routevolley port set -c /etc/routevolley/config.yaml b -vlan 200 -ipv6 none
```

指定しなかったオプションは今の値のままで、`none` で VLAN やアドレスを外します。
試験・経路印加の実行中はポート設定を変更できません（「適用」ボタンが押せず、API は 409、CLI はエラー）。

ポートの設定を反映するときは:

- ほかの IPv4・IPv6 アドレス（IPv6 のリンクローカルアドレスを除く）をすべて外し、設定したアドレスを付ける（IPv6 は重複アドレス検出なし）
- VLAN サブインターフェースを作る・消す。RouteVolley は自分が作ったサブインターフェースを `ports.json` に記録し、それだけを消す
- インターフェースを up にし、IPv6 のルータ広告の受け入れと自動設定を止める（`accept_ra=0`、`autoconf=0`）
- ルーティングテーブルは変更しない

設定は `<data_dir>/ports.json`（権限 0600）に保存します。`serve`・`run`・`inject` は起動時に、試験と経路印加は開始するたびに設定を反映し直すので、
再起動の後や、fakedut・`testenv/setup.sh` が veth を作り直した後でもポートは元に戻ります。`serve` の起動時に反映できなかったときは、そのまま起動して「ポート設定」画面に警告を出します。

### 確認すること

次のポートがあると RouteVolley は起動せず、そのポートには触りません:

- デフォルトルートがある（ルータ広告で学習した IPv6 のデフォルトルートは警告だけ）
- Web画面の待ち受けアドレスがある
- ループバックインターフェース
- bond やブリッジのメンバー
- RouteVolley が作っていない VLAN サブインターフェースがある

次のアドレスは設定できません: ホスト上のほかのサブネットやもう一方のポートのサブネットと重なるもの、ループバック・マルチキャスト・リンクローカル・未指定のアドレス、サブネットのネットワークアドレスとブロードキャストアドレス。

試験と経路印加は、設定をポート設定と照らし合わせます。使うアドレスファミリのアドレスがポートにあること（プローブはポートB、BGP と NEXT_HOP はポートA）、
ゲートウェイがポートBのサブネットにあることが必要です。BGPピアがポートAのサブネットに無いときは警告だけです。結果（`meta.json`）には使ったポート設定（`ports`）を記録します。

### VLAN とプローブ

AF_XDP では、プローブを物理インターフェースで、802.1Q タグをフレームに入れて送受信します（FCS 込みで IPv4 / IPv6 が 74 / 94 バイトから 78 / 98 バイトになる）。
XDPプログラムはポートの VLAN ID のプローブだけを AF_XDP に渡し、それ以外のフレームはカーネルに渡します（カーネルが VLAN サブインターフェースに届ける。BGP、ARP、ND）。
NIC が外したタグは XDP から見えないので、VLAN のある試験を始めるときに RouteVolley はポートAの **rx-vlan-offload** を止め（ethtool）、イベントログと結果に記録し、
試験の後も**止めたまま**にします。NIC が止められないときは試験をエラーで止めます。その場合はポートAのドライバを `afpacket` にしてください。
AF_PACKET では、プローブは VLAN サブインターフェースを通り、タグはカーネルが付け外しします。QinQ には対応していません。

### 以前の版からの移行

以前の版は、テスタ側のアドレスを試験設定・経路印加の設定・プロファイル（`port_a.ipv4`、`port_b.ipv6` など）に持っていました。これらは読み込むときに無視します。
最初の起動時に、そのときポートにあるアドレスから `ports.json` を作ります。恒久のアドレスを優先し、それでも同じファミリが複数あれば最初の1つを使って、
残りを警告で示します（残りは次に設定を反映するとき、つまり試験・経路印加の開始時にも外れます）。
「テスタの準備」のとおり、ポートを netplan の管理から外してください。

## アカウントとログイン（F-19）

Web画面と API を使うにはログインが必要です。アカウントは RouteVolley のローカルアカウントで（`<data_dir>/users.json`、権限 0600。パスワードと API トークンは argon2id のハッシュで保存）、
パスワードの照合はインターフェース（`auth.Authenticator`）で分けてあるので、LDAP や RADIUS などの認証基盤を後から足せます。

| 権限 | できること |
| --- | --- |
| 利用者 | 試験と経路印加の開始・停止、試験設定とプロファイルの変更、結果の閲覧・削除、自分のパスワードの変更、自分の API トークンの管理 |
| 管理者 | 利用者のすべての操作に加えて、アカウント管理（追加・変更・無効化・削除・パスワードの再設定・有効期限）と操作ログの閲覧 |

システム設定（YAML）は今までどおり検証機上でだけ変更します。閲覧専用の権限はありません。

### 初期設定: HTTPS と最初の管理者

Web画面は **HTTPS** で提供します。`web.tls_cert` / `web.tls_key` を指定しなければ、最初の起動時に自己署名の証明書を `<data_dir>/tls/` に作り、以後はそれを使います。
起動のたびに SHA-256 のフィンガープリントをログに出すので、最初にページを開いたときにブラウザが表示するものと見比べてください。

```
Created a self-signed HTTPS certificate /var/lib/routevolley/tls/cert.pem (valid until 2029-03-16). SHA-256 fingerprint: 7E:27:BD:...
RouteVolley 0.1.0: https://0.0.0.0:8080/ (port A=ens1f0, port B=ens1f1, data=/var/lib/routevolley)
There are no accounts yet. Create the first admin with: routevolley user add -admin NAME
```

自己署名の証明書は、ホスト名、`localhost`、ループバックアドレス、待ち受けアドレス（`0.0.0.0` で待ち受けるときはホストのすべてのアドレス）を含みます。有効期間は825日で、起動時に残りが30日を切っているか、待ち受けアドレスが変わっていれば作り直します。
自社の CA の証明書を使うときは、両方のパスを指定します。

```yaml
web:
  listen: "0.0.0.0:8443"
  tls_cert: "/etc/routevolley/tls/cert.pem"
  tls_key: "/etc/routevolley/tls/key.pem"
auth:
  session_idle_minutes: 480    # 操作が無いまま8時間でログアウト
  audit_retention_days: 90     # 操作ログを90日保持
```

HTTP で待ち受けられるのは、ループバックアドレス（`127.0.0.1`、`::1`）で待ち受けるときだけです。その場合は、証明書か `tls: true` を指定しなければ HTTP になります。
それ以外のアドレスで `tls: false` を指定すると起動時にエラーになります。`auth.disabled: true`（ログインなし。開発・簡易テスト用）も、ループバックで待ち受けるときだけ使えます。

最初の管理者は**検証機上で**作ります。パスワード（12文字以上）は端末から入力し、画面には表示されません。

```sh
sudo routevolley user add -admin -name "山田 太郎" taro
```

アカウントが1つも無いとき、Web画面にはこの手順の案内だけが出ます。作ったら `https://<テスタ>:8080/` を開いてログインします。

### アカウント管理

管理者は Web画面の「アカウント管理」（または `/api/users`）でアカウントを管理します。

- **追加**: ユーザー名（a-z、0-9、`.`、`_`、`-`。後から変えられない）、表示名、権限、初期パスワード、有効期限（任意）。初期パスワードは本人に伝えてください。初回ログイン時に変更を求めます
- **一時アカウント**（VPN 経由の外部ベンダーなど）: 有効期限を入れます。その日の終わりまで使え、過ぎるとログインできず、セッションと API トークンもすぐに使えなくなります。一覧に有効期限が出て、期限切れのものは分かるように表示します
- **無効化・有効化**: 無効なアカウントはログインできず、セッションと API トークンもすぐに使えなくなります
- **パスワードの再設定**: 次回ログイン時に変更を求めます。ロックも解除します
- 最後の管理者（有効で、有効期限の無いもの）は、無効化・削除・降格・有効期限の設定ができません

ログインの規則: 同じアカウントで5回続けて失敗すると15分ロックします。ログインのエラーでは、ユーザーが存在するか、無効か、期限切れかを区別しません（操作ログには理由が残ります）。
ログイン状態は Cookie（HttpOnly、SameSite=Strict、HTTPS では Secure）で保ち、操作が無いまま `auth.session_idle_minutes` 経つか、ログアウトするか、パスワードを変更したとき（その人のほかのセッション）、アカウントが無効・期限切れになったときに、すぐ無効になります。
Web画面が自動で行うリクエスト（状態の再読み込み）は操作に数えません。`serve` を再起動すると全員がログアウトします（セッションはメモリ上で管理）。

検証機上ではログインなしで次の操作ができます（最初の管理者、管理者がパスワードを忘れたとき）。

```sh
sudo routevolley user add [-admin] [-name 表示名] [-expires YYYY-MM-DD] 名前
sudo routevolley user passwd 名前          # 新しいパスワードを設定（ロックも解除）
sudo routevolley user list
sudo routevolley user disable 名前
sudo routevolley user enable 名前
```

既定では、CLI は管理者のアカウントには次回ログイン時のパスワード変更を求めず（管理者が検証機で入力したため）、利用者のアカウントには求めます（管理者が決めたため）。`-must-change` / `-no-must-change` で変えられます。
CLI での変更は、動いている `serve` にもすぐ反映されます（たとえば無効にすると、その人のセッションが切れます）。

### 試験を開始・中止した人

試験を開始した人と中止した人のユーザー名、表示名、接続元IP、経路（`web`、`api`、`cli`）を meta.json（`started_by`、`stopped_by`）に記録し、結果一覧・結果詳細・比較に表示します。
ダッシュボードと「試験実行」には、実行中の試験を誰がいつ開始したかを、「経路印加」には実行中の経路印加を誰が開始したかを表示します（経路印加は記録しません）。

他の人が開始した試験や経路印加も止められます。Web画面では止める前に「Alice さんが 2026-12-12 09:30:05 に開始した試験を中止します。よろしいですか？」のように確認します。
API で他の人が開始したものを止めるときは `?force=1` が必要です（付けないと `started_by` を含む 409 を返します）。
検証機上の `routevolley run` はログインを求めず、OS のユーザー（`SUDO_USER`、無ければ現在のユーザー）を `cli` として記録します。
この版より前の結果には実行者の記録がありませんが、今までどおり表示できます。

### API トークン

各利用者が「API トークン」の画面で自分で発行します（名前と有効期限。有効期限は任意）。トークンの値は**一度だけ**表示し、サーバにはハッシュだけを保存します。
トークンの権限は発行者と同じで、期限切れ・削除のとき、または発行者が無効・期限切れになると使えなくなります。パスワードを変更してもトークンはそのまま使えます。

```sh
TOKEN=rv_0123456789abcdef_...
curl --cacert cert.pem -H "Authorization: Bearer $TOKEN" https://tester:8080/api/status
curl --cacert cert.pem -H "Authorization: Bearer $TOKEN" -X PUT --data @test.json https://tester:8080/api/config
curl --cacert cert.pem -H "Authorization: Bearer $TOKEN" -X POST https://tester:8080/api/tests
curl --cacert cert.pem -H "Authorization: Bearer $TOKEN" -X POST 'https://tester:8080/api/tests/current/stop?force=1'
```

`cert.pem` は検証機の `<data_dir>/tls/cert.pem` をコピーしたものです（フィンガープリントを確かめたうえで `-k` を使ってもかまいません）。
セッション Cookie を使うリクエストは Web画面と同じオリジンからでなければならない（POST/PUT/DELETE とログインでは `Origin` ヘッダを確認する）ので、スクリプトからはトークンを使ってください。

### 操作ログ

ログインの成功・失敗、ログアウト、アカウントの変更、パスワードの変更・再設定、API トークンの発行・削除、試験の開始・中止、試験設定とプロファイルの保存・削除、試験結果の削除、ポート設定の変更を、
`<data_dir>/audit/YYYY-MM.jsonl`（1行1JSON。日時、ユーザー名、接続元IP、経路、操作の種類（メッセージID）、試験IDなどの対象、成功・失敗）に記録します。
**経路印加の操作（開始・停止・設定の保存）は記録しません。** `auth.audit_retention_days` を過ぎた記録は1日1回削除します。
管理者は「操作ログ」の画面で、期間とユーザーを指定して見られます（`GET /api/audit?from=YYYY-MM-DD&to=YYYY-MM-DD&user=名前`）。

### 以前の版からの移行

以前の版はログインが無く、HTTP で待ち受けていました。更新後は次のようにします。

1. ループバック以外のアドレスでは **HTTPS** で待ち受けます（`web.listen` は同じまま）。ブックマークを `http://` から `https://` に変え、起動時に出る証明書のフィンガープリントを確かめるか、`web.tls_cert` / `web.tls_key` を指定してください
2. 検証機で最初の管理者を作り（`sudo routevolley user add -admin 名前`）、ログインして、「アカウント管理」でほかの人のアカウントを作ります
3. API を呼ぶスクリプトには API トークン（`Authorization: Bearer`）と `https://` が必要です
4. `127.0.0.1` で待ち受ける設定は HTTP のままで、ログインを求めます。ログインなしにしたいときだけ `auth.disabled: true` を追加します（ループバックのみ）

## 簡易テスト環境

実機がなくても動作確認できる環境を2種類用意しています。どちらも veth 上の AF_XDP はコピーモードになるため、**機能の確認用**です（10万経路程度まで）。

### FRRouting を疑似DUTにする（設計書の構成）

```sh
sudo apt install frr iproute2
sudo testenv/setup.sh up        # netns rv-dut に FRR（AS65000）、テスタ側に rvA / rvB を作る
sudo routevolley port set -c testenv/config.yaml a -ipv4 192.0.2.1/30 -ipv6 2001:db8:a::1/64     # テスタ側のアドレス（最初の1回）
sudo routevolley port set -c testenv/config.yaml b -ipv4 198.51.100.1/30 -ipv6 2001:db8:b::1/64
sudo routevolley run -c testenv/config.yaml -t testenv/test-frr.json
sudo testenv/setup.sh status    # BGPの状態とDUTのFIB経路数
sudo testenv/setup.sh down
```

`setup.sh up -vlan 100` でDUT側を VLAN 100（`dutA.100`、`dutB.100`）にします。2つの `port set` にも `-vlan 100` を付けてください。
このスクリプトはテスタ側のアドレスを設定しません。veth は `up` のたびに作り直されますが、試験の開始時に RouteVolley がアドレスを設定し直します。

### fakedut（FRR不要のソフトウェアDUT）

veth と network namespace を自分で作り、受動eBGPで経路を受け取り、「FIBにインストール済み」の経路宛てのプローブだけを転送します。
インストール速度を指定できるので、収束曲線の形が予想できる条件（設計書 V-04）を作れます。終了すると veth も消えます。

```sh
sudo bin/fakedut -rate 20000                      # 2万経路/秒でFIBにインストール
sudo bin/routevolley serve -c testenv/fakedut/config.yaml
sudo bin/fakedut -default                         # デフォルトルートがある状態（事前チェックNGの確認 V-05）
sudo bin/fakedut -reject 1000                     # 1000経路に1つをインストールしない（未到達の確認 V-06）
sudo bin/fakedut -net-a 203.0.113.0/30            # 192.0.2.0/30 が既に使われているホストで
sudo bin/fakedut -show-attrs                      # 受信した経路属性と、経路長ごとの経路数を表示（経路印加の確認用）
sudo bin/fakedut -vlan 100                        # DUT側を VLAN 100 にする（テスタ側の両ポートも VLAN 100 に）
sudo bin/fakedut -net-a6 2001:db8:1a::/64 -net-b6 2001:db8:1b::/64   # IPv6 のサブネットを変える
```

fakedut はテスタ側のアドレスを設定しません。ポート設定で設定してください（fakedut が自分のサブネットに合わせた `routevolley port set` のコマンドをログに出します）。
fakedut は起動のたびに veth を作り直しますが、試験・経路印加の開始時に RouteVolley がアドレスを設定し直します。

## 試験結果

`<data_dir>/results/<試験ID>/`（試験IDは `20261204-153000-001` 形式）に保存します。

| ファイル | 内容 |
| --- | --- |
| meta.json | 試験条件、使ったポート設定（`ports`: VLAN、アドレス、rx-vlan-offload）、ツールのバージョン、NIC・AF_XDPモード、開始・終了時刻、終了理由、主要指標、BGP・プローブの統計、試験を開始した人と中止した人（`started_by`、`stopped_by`） |
| arrivals.bin | プレフィックスIDごとの初回到達・最終到達（T0からのナノ秒、未到達は -1）と受信数。`RVA1` + 件数(uint32) + 20バイト固定長レコード（リトルエンディアン） |
| curve.csv | 10ms刻みの累積曲線 `elapsed_ms, reached, reached_ratio, reached_v4, reached_ratio_v4, reached_v6, reached_ratio_v6` |
| events.log | BGPイベント・状態遷移・警告。英語（T0以降は `[T0+秒]` 付き） |
| events.jsonl | 同じイベントを「メッセージID＋パラメータ」で記録したもの。1行に1つのJSON（`at`、`t0_ns`、`msg`、`line`）。Web画面はこれを使って表示言語で組み立てる |

出力形式（`GET /api/tests/{id}/export?format=...`）:
`csv`（累積曲線）、`prefix_csv`（`prefix_id, prefix, probe_addr, first_arrival_us, last_arrival_us, rx_count`、未到達は空欄）、`json`（主要指標と試験条件）。
経過時間はすべて T0（最初のUPDATEを書き込み始め、プローブ送信を始めた時刻）を0とした値です。

主要指標: 最初の到達、50%・90%・99%・100%到達時間（100% = 収束時間）、UPDATE送信完了時間、到達率・未到達数、送信・受信・破棄・取りこぼし数、送信が遅れた周期。IPv4とIPv6を同時に試験した場合はアドレスファミリごとにも出します。

## API

画面からできることはすべてAPIでもできます。ログインと `/api/i18n/{lang}` 以外の API には、セッション Cookie か API トークン（`Authorization: Bearer`）が必要で、無ければ 401 を返します。
管理者専用の API は利用者には 403 を返します。管理者が設定したパスワードを変更するまでの間も、パスワード変更以外の API は 403 になります。

| メソッド | パス | 内容 |
| --- | --- | --- |
| GET | /api/status | 現在の状態、進捗、BGPセッション、ポート、直近の結果 |
| GET / PUT | /api/config | 現在の試験設定の取得・更新（PUTは検証結果も返す） |
| GET | /api/config/default | 試験設定の初期値 |
| POST | /api/config/validate | 試験設定の検証のみ |
| GET / POST / DELETE | /api/profiles, /api/profiles/{name} | 設定プロファイルの一覧・取得・保存（`{"name","config"}`）・削除 |
| POST | /api/tests | 試験開始（本文が空なら現在の設定）。試験IDを返す |
| POST | /api/tests/{id}/stop | 試験の中止（`current` で実行中の試験）。他の人が開始した試験は `?force=1` が必要（無ければ `started_by` を含む 409） |
| GET | /api/tests | 試験結果の一覧 |
| GET / DELETE | /api/tests/{id} | 試験結果の詳細（meta.json）・削除 |
| GET | /api/tests/{id}/curve | 累積曲線（10ms刻み） |
| GET | /api/tests/{id}/unreached?limit=N | 未到達プレフィックス |
| GET | /api/tests/{id}/events | イベントログ（テキスト）。`?format=json` で「メッセージID＋パラメータ」の形で返す |
| GET | /api/tests/{id}/export?format=csv\|prefix_csv\|json | CSV / JSON 出力 |
| WS | /api/ws | 進捗（1秒ごと）・状態変化・イベントの配信 |
| GET | /api/i18n/{lang} | Web画面用のメッセージカタログ（`en` / `ja`） |
| GET / PUT | /api/inject/config | 現在の経路印加設定の取得・保存（PUT は検証結果も返す） |
| POST | /api/inject/validate | 経路印加設定の検証のみ。ファミリごとのアドレス範囲・経路長と AS_PATH を返す |
| POST | /api/inject/start | 経路印加の開始（本文が空なら現在の設定）。試験の実行中は 409 |
| POST | /api/inject/stop | 経路印加の停止（設定の「停止時の動作」を行う。他の人が開始したものは `?force=1`） |
| GET | /api/inject/status | 経路印加の状態・カウンタ・BGPセッション（WebSocket でも `inject` として1秒ごとに配信） |
| GET | /api/ports | ポート設定とインターフェースの実際の状態（`supported`、`ports`: 設定、物理・VLAN インターフェース、違い。`warnings`） |
| PUT | /api/ports/{port} | ポート `a` / `b` の設定を変更して反映（`{"vlan": 0, "ipv4": "192.0.2.1/30", "ipv6": ""}`。0 と "" はなし）。変更内容と新しい状態を返す。試験・経路印加の実行中は 409 |
| POST | /api/auth/login | ログイン（`{"user","password"}`。セッション Cookie を設定）。自サイトの `Origin` ヘッダが必要 |
| POST | /api/auth/logout | ログアウト |
| GET | /api/auth/me | ログイン中のユーザー（ログインが無効なら `auth_disabled`） |
| PUT | /api/auth/password | 自分のパスワードの変更（`{"current","new"}`） |
| GET / POST | /api/auth/tokens | 自分の API トークンの一覧・発行（`{"name","expires_at"}`。トークンの値は一度だけ返す） |
| DELETE | /api/auth/tokens/{id} | 自分の API トークンの削除 |
| GET / POST | /api/users | アカウントの一覧・追加（`{"name","display_name","role","password","expires_at"}`）（管理者） |
| PUT / DELETE | /api/users/{name} | アカウントの変更（`display_name`、`role`、`disabled`、`expires_at`（null で無期限）、`password`（再設定））・削除（管理者） |
| GET | /api/audit?from=&to=&user= | 操作ログ（日付は YYYY-MM-DD、両端の日を含む。既定は直近7日）（管理者） |

```sh
AUTH="Authorization: Bearer $TOKEN"     # API トークン（「API トークン」を参照）
curl --cacert cert.pem -H "$AUTH" -X PUT --data @test.json https://tester:8080/api/config
curl --cacert cert.pem -H "$AUTH" -X POST https://tester:8080/api/tests
curl --cacert cert.pem -H "$AUTH" -X POST https://tester:8080/api/inject/start      # 現在の設定で経路印加
curl --cacert cert.pem -H "$AUTH" https://tester:8080/api/tests/20261204-153000-001
curl --cacert cert.pem -H "$AUTH" -H 'Accept-Language: ja' -X POST https://tester:8080/api/config/validate --data @test.json   # メッセージを日本語で
```

エラー・検証メッセージは `Accept-Language` ヘッダに合わせます（指定がなければ英語）。エラーは `{"error": "<メッセージ>", "error_id": "<メッセージID>"}` の形で返します。
状態・イベント・警告・終了理由には、英語のテキストと並べて「メッセージID＋パラメータ」（`{"id": "...", "args": {...}}`）を付けます:
`detail_msg`（BGPセッション）、`message_msg` と `error_msg`（進捗）、`end_detail_msg` と `warnings_msg`（meta.json）、`down_msg`（セッションの結果）。
WebSocket の `event` メッセージは、文字列ではなくオブジェクト（`at`、`t0_ns`、`msg`、`line`）を送ります。CSV の列名と、以前からある JSON のキーは変えていません。

## リポジトリ構成

```
cmd/routevolley/    メイン（Webサーバ＋試験エンジン、CLI実行）
cmd/probe-bench/    フェーズ1の性能検証ツール
internal/bgp/       BGPスピーカー（自作）、UPDATE事前組み立て
internal/routegen/  経路生成、プローブアドレス決定、重なり検証、経路印加のプレフィックス（増分、インターネット分布）
internal/probe/     プローブの形式、AF_XDP / AF_PACKET 送受信、XDPプログラム（cilium/ebpf）、送信ペース制御、到達記録
internal/engine/    試験シーケンス（6状態）、経路印加（別の状態機械）
internal/store/     結果保存、指標・累積曲線の計算、CSV出力
internal/api/       REST API、WebSocket（coder/websocket）、認証のミドルウェア
internal/auth/      ローカルアカウント、パスワードとトークンのハッシュ（argon2id）、ログインのロック、セッション、API トークン
internal/audit/     操作ログ（月ごとの JSON Lines、保持期間）
internal/webtls/    HTTPS の証明書（指定したもの、またはデータディレクトリに保存する自己署名の証明書）
internal/config/    システム設定（YAML、go.yaml.in/yaml/v3）・試験設定
internal/i18n/      メッセージカタログ（locales/en.json、locales/ja.json）とメッセージの組み立て
internal/netcfg/    ポート設定（ports.json、確認、netlink での反映、VLAN サブインターフェース、ethtool）
web/                Web画面（src: TypeScript、static: HTML/CSS、dist: ビルド済み）。グラフは Apache ECharts
testenv/            簡易テスト環境（netns＋FRR、fakedut）
deploy/             設定例、systemdユニット
```

送受信はインターフェース（`probe.TxQueue` / `probe.RxQueue`）で抽象化しているので、DPDKなど別の方式を追加できます。

## 設計書との差分

設計書（14章「本書と異なる実装にした場合は理由を記録する」）に従い、異なる点を記録します。
初版は、開発環境でGoモジュールとnpmパッケージを取得できなかったため、すべて標準ライブラリで実装しました。
その後、ライブラリを使える環境で見直し、XDPプログラムの読み込み、YAML、WebSocket、グラフは設計書どおりライブラリに差し替えました。
次の表は、差し替えずに残した部分と、その他の差分です。

| 項目 | 設計書 | 実装 | 理由・補足 |
| --- | --- | --- | --- |
| AF_XDP | go-afxdp | `internal/probe/afxdp.go` でカーネルABI（if_xdp.h）を直接使用 | 見直しの結果、自前の実装を残した。候補の slavc/xdp（asavie/xdp の後継）は need_wakeup に対応しておらず、bind フラグをパッケージ全体の変数で切り替えるため、ゼロコピー→コピーの段階的なフォールバックやキューごとの設定ができない。依存する cilium/ebpf も古い（v0.4.0） |
| XDPプログラム | cilium/ebpf で読み込み | cilium/ebpf（`asm` パッケージで命令を組み立て、clang不要）。BPF link で装着 | 設計書どおり。命令列は初版の手組みと同一であることを確認済み。`BPF_PROG_TEST_RUN` による単体テスト（root）あり |
| 結果一覧 | SQLite（results.db） | 各試験の meta.json を走査して一覧を作る | 見直しの結果、残した。数百件程度なら十分速く、DBとファイルの二重管理を避けられる。自動繰り返し（F-17）で件数が大きく増えるときに再検討する |
| Web画面 | TypeScript＋React＋Apache ECharts | TypeScript（フレームワークなし）＋Apache ECharts | ECharts は設計書どおり（拡大・ツールチップ・比較の重ね描き・PNG保存）。React は現在の画面規模では利点が小さいため見送り。拡張機能で画面が増えるときに再検討する |
| 送受信方式 | AF_XDP | AF_XDP に加え、AF_PACKET（フォールバック）を追加 | AF_XDPが使えない環境でも機能確認できるように。性能目標は満たさない（警告を記録） |
| 時刻源 | CLOCK_MONOTONIC | Goのモノトニック時計（CLOCK_MONOTONIC）のプロセス起動時からの経過ns | 全イベントを同じ時刻源で記録する点は同じ。tx_time_ns もこの値 |
| 宛先からの逆引き | ペイロード破損時の照合用 | prefix_id が指すプレフィックスのプローブアドレスと宛先が一致するかを照合し、不一致は「不正」として数える | 200万件の逆引き表を持たずに同じ目的を果たす |
| BGPセッション | — | 試験ごとに確立し、後処理（取り消し・待ち時間）の後に Cease で閉じる | 状態遷移図（BGP確立待ち→…→後処理→待機）に合わせた |
| 送信の遅延判定 | 周期内に送り切れなければ遅延 | 周期終了から周期の1%（最低1ms）を超えて遅れたら遅延 | スケジューリングの微小な揺れ（0.1ms程度）を遅延と数えないため |
| API | 11章の表 | 追加: `DELETE /api/tests/{id}`、`POST /api/config/validate`、`GET /api/tests/{id}/unreached`、`/events`、`/api/system` | 画面の機能に必要なため |
| ポートBのXDP | ポートAにXDPフィルタを装着（ポートBは送信のみ） | ポートBにも、すべてのフレームをカーネルに渡すXDPプログラム（XDP_PASS）を装着する（`xdp_mode` が copy / generic のときは装着しない）。送信用ソケットにも受信用のフレームを渡す | ixgbe は XDP プログラムが無いと AF_XDP のゼロコピー送信を開始しない（送信の起動が EINVAL）。ゼロコピーではそのキューの受信バッファも AF_XDP の UMEM から取るため、受信用のフレームが無いと ARP/ND の応答が捨てられる。装着時にリンクがリセットされる NIC があるので、リンクが戻るまで最大15秒待つ |
| 試験ツール | netns＋FRRの簡易テスト環境 | 加えて fakedut（FRR不要のソフトウェアDUT） | FIBインストール速度を制御でき、V-04〜V-06を手軽に確認できる |
| ログイン: メッセージ | — | パスワードの誤り、存在しないユーザー、無効・期限切れのアカウントは、すべて「ユーザー名またはパスワードが違います」。ロックだけはそう表示する | どのユーザー名が存在するか、その状態を知られないため。本当の理由は操作ログに残る。ユーザーと相談して決めた |
| ログイン: セッション Cookie | HttpOnly、Secure、SameSite=Strict | Secure は HTTPS のときだけ付ける | Safari は `http://127.0.0.1` からの Secure 付き Cookie を保存しないため、ループバックの HTTP 構成でログインできなくなる。HTTPS（ループバック以外は必ず HTTPS）では常に Secure |
| ログイン: ループバックの HTTP | HTTP はループバックのときだけ許可 | `web.tls` を追加。ループバックでは HTTP が既定で、`tls: true` で自己署名の HTTPS。それ以外で `tls: false` はエラー | testenv の構成を SSH トンネル越しの HTTP のまま使えるようにするため。ユーザーと相談して決めた |
| ログイン: CSRF 対策 | POST/PUT/DELETE は Origin が自サイトか確認 | セッション Cookie を使うリクエスト（とログイン）で確認し、Origin が無いものも拒否する。API トークンのリクエストは確認しない | トークンはブラウザが自動で送らないので CSRF の対象外。Origin を必須にすると curl から使えない |
| ログイン: 無操作の期限 | 操作が無いまま `session_idle_minutes` でログアウト | WebSocket の配信と、Web画面が自動で行う状態の再読み込み（`X-RV-Background`）は操作に数えない | 数えると、画面を開いたままにすると期限が来なくなる |
| ログイン: セッションとロック | サーバ側で管理 | メモリ上で管理。`serve` を再起動すると全員がログアウトし、ロックも解除される | 簡単で、サーバの再起動はまれなため。CLI でのパスワード再設定（新しいパスワード）でもロックは解除される |
| 最後の管理者 | 無効化・削除・降格できない | 有効期限も設定できない（守る対象は「有効で有効期限の無い管理者」） | 最後の管理者に期限があると、後で誰も管理できなくなる |
| 他の人が開始したものの停止 | 画面で警告する | API では `?force=1` を付けないと `started_by` を含む 409 を返す | スクリプトが気づかずに他の人の試験を止めないため。ユーザーと相談して決めた |
| 自分のパスワードの変更 | その人のセッションを無効にする | 変更したセッションは残し、ほかのセッションを無効にする。API トークンはそのまま | ユーザーと相談して決めた |
| 有効期限 | 任意 | 日付で指定し、その日の終わり（ローカル時刻）まで使える。トークンは無期限も可 | ユーザーと相談して決めた（トークンの有効期限は任意） |
| `routevolley user` の変更要求 | 管理者が作成・再設定したアカウントは初回ログイン時に変更を求める | CLI では管理者のアカウントには求めず（管理者が検証機で入力したため）、利用者のアカウントには求める。`-must-change` / `-no-must-change` で変えられる | ユーザーと相談して決めた |
| ユーザー名 | — | a-z、0-9、`.`、`_`、`-` の1〜32文字で、英小文字か数字で始まる。変更できない | URL と操作ログに使うため。名前が変わらないので記録の意味が変わらない |
| 自己署名の証明書 | 作ってデータディレクトリに保存する | 有効期間825日。期限まで30日を切るか、待ち受けアドレスを含まなければ作り直す | 825日は、利用者が信頼する証明書として macOS/iOS が受け付ける最長の期間 |
| ポート設定: ポートのデフォルトルート | デフォルトルートがあるポートは拒否 | ルータ広告で学習した IPv6 のデフォルトルート（`proto ra`）は警告だけ。設定を反映するとルータ広告の受け入れを止める | ルータ広告が流れるリンクのポートには必ず現れ、時間が経てば消えるため。設定したデフォルトルートがあれば起動しない |
| ポート設定: 起動時の反映 | 起動時に反映し直す | 反映できなくても `serve` は警告を出して起動する（上の確認に当たれば起動しない）。`run`・`inject` も起動時に反映する | ユーザーと相談して決めた |
| ポート設定: 最初の起動 | 今のアドレスを引き継ぐ | 恒久のアドレスを優先し、それでも複数あれば最初の1つを使い、残りを警告で示す | ユーザーと相談して決めた |
| rx-vlan-offload | VLAN のプローブのために止めて記録する | 試験の後も止めたままにする | ユーザーと相談して決めた |
| 実行中のポート設定の変更 | 試験・経路印加の実行中は 409 | プロセスをまたいでも排他する。ロックファイル `<data_dir>/ports.lock` を、実行中の試験・経路印加（CLI も）は共有で、変更は排他で取る | `serve` で始めた試験中に `routevolley port set` でポートを変えたり、その逆が起きたりしないため |
| ほかのOSでのポート設定 | — | Linux 以外（開発用の macOS）では設定を保存するだけで反映しない | macOS で Web画面を確認できるようにするため |
| 経路印加: プレフィックスの配置（インターネット分布） | シャッフルした順に、前のプレフィックスの次の境界に置く | 空いている最も低い境界に置き、境界合わせで空いた隙間を後のプレフィックスで埋める | 前の次に置くと隙間が無駄になり、IPv4 /16〜/24 の100万経路で使える空間の55%で済むところを83%使い、最小 /8 では収まらない。ユーザーと相談して決めた |

## 開発環境で確認したこと

初版（2026-12-04）の開発環境: Linux 6.18（仮想マシン、2 vCPU、**IPv6なし**、FRR・iproute2なし）

- 単体テスト（`go test ./...`）: BGPメッセージの既知バイト列照合、20万経路のUPDATE往復、セッション確立と広報、経路生成と重なり検証、プローブのチェックサム、到達記録、YAML、結果保存・指標・累積曲線
- ベンチマーク: 200万経路の生成 約55ms、200万経路のUPDATE組み立て 約53ms（約11MB）、プローブ1件の組み立て 約20ns、受信1件の判定 約45ns（いずれもメモリ確保なし）
- XDPプログラム（初版の手組み）がカーネルの検証器を通り、AF_XDPの受信・送信が動作すること（loopback、veth ネイティブXDP＋コピーモード）
- fakedut を相手に IPv4 4万経路で試験が最後まで通ること（全到達、事前チェックNG、未到達の検出、経路の取り消し、Cease）
- Web画面（ダッシュボード、試験設定、試験実行のリアルタイム表示、結果詳細、比較）とREST API・WebSocket

ライブラリ差し替え（2026-12-05、macOS。Linux機なし）で確認したこと:

- `go vet ./...` が Linux（amd64・arm64）と macOS で通ること。macOS で `go test ./...` が通ること
- XDPプログラム: cilium/ebpf で組み立てた命令列が、初版の手組み（カーネルの検証器を通過済み）とバイト単位で同一であること（UDPポート 7747・1・65535）
- YAML: 同梱の設定例2つが読めること。未知のキー、重複キー、型の誤り（行番号付き）、タブのインデントがエラーになること
- WebSocket: 最初に状態が届くこと、別オリジンのページからの接続が拒否されること（403）、ブラウザから接続できること
- ECharts: 結果詳細・比較・試験実行の各グラフ、ツールチップ、ホイールでの拡大、件数/割合の切り替えで拡大範囲が保たれること（Chrome）

検証機で確認したこと（2026-12-11）: Ubuntu 24.04.5、カーネル 6.8、Xeon Silver 4110 ×2（32コア）、メモリ 256GB、Intel X550（ixgbe）。
物理ポートは未接続のため、veth＋netns の簡易テスト環境で**機能のみ**確認（AF_XDP は copy/native）:

- `go vet ./...`、`go test ./...`
- cilium/ebpf 版のXDPプログラムがカーネルの検証器を通り、プローブだけが AF_XDP に振り分けられること（`XDPFilter`）。lo での AF_XDP 送受信（`Loopback`）
- fakedut を相手に IPv4 5万＋**IPv6 5万**経路の試験が最後まで通ること（全到達、取りこぼし0）。インストール速度 2万経路/秒に対して100%到達 5.5秒で、予想と一致（V-04 の考え方）
- fakedut で事前チェックNG（`-default`、V-05）と未到達の検出（`-reject 1000` で未到達ちょうど100件、V-06）
- `testenv/setup.sh`（FRR 8.4.4）で IPv4 5万＋IPv6 5万経路を広報し、FRR の学習経路数が一致すること、取り消しで0に戻ること。試験は全到達
- FRR 相手に同じ条件で10回連続実行し、すべて正常終了すること（V-07。100%到達 3.0〜4.0秒）
- `serve` が起動し、`/api/status` が応答すること

英語・日本語の表示について確認したこと（2026-12-11）:

- `go vet ./...`、`go test ./...`（英語と日本語のカタログでメッセージIDとプレースホルダが一致すること、コードとWeb画面で使うメッセージIDがすべてカタログにあることのテストを含む）、`make web`
- 検証機で fakedut を相手に、SSH トンネル経由の Chrome で 試験設定（検証エラーを含む）→ 試験実行 → 結果詳細 → 比較 を英語・日本語それぞれで操作。`routevolley run -lang ja`、`probe-bench -lang ja`
- macOS でサンプル結果を使い、全画面を両言語・幅 1280px と 820px で表示して、横はみ出しと未翻訳の文字がないこと。言語を切り替えても編集中の設定が残り、イベントログが描き直されること。以前の版で保存した結果（日本語のテキストのみ）がそのまま表示されること

経路印加で確認したこと（2026-12-11）:

- `go vet ./...`、`go test ./...`、`make web`。単体テストで AS_PATH（255個ごとのセグメント、2オクテットのセッションでの AS4_PATH、拡張長）、well-known 値を含む COMMUNITY、LARGE_COMMUNITY を既知のバイト列と照合し、経路長の分布、配置、予約範囲、収まらないときのエラーを確認
- ループバックでのエンジンのテスト（`-race` 付き）: 両方の停止時の動作での開始・停止、両ファミリを1セッションにまとめる設定、セッション切断、試験中の拒否、3分のタイムアウト、BGP確立待ちでの停止
- 検証機で fakedut（`-show-attrs`）相手に: 増分で IPv4 10万経路を広報し、Cease の前に10万経路すべてを取り消すこと。インターネット分布で IPv4 30万＋IPv6 10万経路を、コミュニティ4個（no-export / no-advertise / no-export-subconfed を含む）、ラージコミュニティ3個、AS_PATH `65001 65001 65010 4200000000` を付けて広報し、その属性で届き、同じ数が取り消されること
- `serve` 経由で: 試験の実行中は経路印加を拒否し（409）、経路印加の実行中は試験を拒否すること（409）。Web画面を英語・日本語で（SSHトンネル越しに Chrome で）

実機DUTで確認したこと（2026-12-11）: 上の検証機をルータ（eBGP、DUT AS65000、テスタ AS65002）と両ポートとも **1Gbps** で接続（この構成では1Gbpsのみのため、最大100万経路で試験）。
アドレスは設計書の例のとおり。

- AF_XDP が両ポートとも `zerocopy/native` で動作し、ポートAは全32受信キューにソケットが結び付くこと
- ixgbe でのゼロコピー送信には修正が必要だった（ポートBへのXDPプログラム装着、送信用ソケットへの受信用フレーム、装着後のリンク待ち。差分表の「ポートBのXDP」）。修正前は事前チェックが終わらなかった
- IPv4＋IPv6 の各規模で試験が最後まで通ること。いずれも受信の取りこぼしなし（プローブ周期1秒、`tx_cores` 2コア、`rx_cores` 4コア）:

| 経路数（IPv4＋IPv6） | 最初 | 50% | 90% | 99% | UPDATE書き込み完了（IPv4 / IPv6） |
| --- | --- | --- | --- | --- | --- |
| 1万＋1万 | 0.52秒 | 1.28秒 | 2.01秒 | 2.11秒 | 0.3ms / 0.2ms |
| 10万＋10万（コピーモード） | 2.01秒 | 6.45秒 | 9.84秒 | 10.98秒 | 0.5ms / 313ms |
| 50万＋50万（100万） | 3.04秒 | 25.5秒 | 42.9秒 | 48.0秒 | 5.9秒 / 6.1秒 |

- 100万経路で、ゼロコピーではプローブを毎秒100万件ちょうど送信でき、送信が遅れた周期は0。コピーモードでは毎秒約75万件にとどまった（遅れた周期89回、最大476ms）
- 100万経路のUPDATE書き込みは約6秒。DUTのTCP受信窓で律速された（V-02 で除外している場合）
- どの試験でも1プレフィックスだけ未到達だった。DUT自身がその範囲のアドレスを使っていたためで（「DUTの準備」参照）、ツールの問題ではない
- 同じ試験を Web画面から実行できること（ユーザーが確認）

アカウントとログインで確認したこと（2026-12-12、macOS）:

- `go vet ./...`、`go test ./...`、`make web`。単体テスト: argon2id のハッシュ、アカウントのファイル（権限、別プロセスからの変更）、ロック（5回、15分、存在しない名前、再設定での解除）、有効期限、無効化、最後の管理者、セッションの無操作の期限と無効化（パスワード変更で今のセッションは残る）、トークン、ミドルウェア（ログイン不要の範囲、401/403、Origin）、HTTP と HTTPS での Cookie の属性、セッションが無効になったときの WebSocket の切断、自動のリクエストでセッションが延びないこと、HTTP と `auth.disabled` を許可する条件、自己署名の証明書、操作ログと保持期間、経路印加が操作ログに記録されないこと
- `routevolley user add/list/disable`、自己署名の証明書での HTTPS の `serve`、curl でのログイン・トークン・操作ログ
- Chrome とサンプル結果で、英語・日本語それぞれ: ログイン画面とそのエラー、アカウントが無いときの案内、アカウントの追加、初回ログイン時のパスワード変更、API トークン、操作ログ、結果一覧・詳細・比較での開始者と中止者

ポート設定で確認したこと（2026-12-12、macOS。Linux ではまだ）:

- Linux 向けと macOS の `go vet ./...`、`go test ./...`、`make web`。単体テスト: 設定の解釈と確認（アドレスの種類、ネットワーク・ブロードキャストアドレス、重なり）、起動時の安全確認、変更の手順（消してから追加、RouteVolley が作った VLAN サブインターフェースだけ）、今のアドレスの引き継ぎ、`ports.json` とロック、模擬カーネルでの管理部分、VLAN タグ付きのプローブ、API（実行中の 409、操作ログを含む）、テスタ側アドレスの無い試験・印加設定（古い項目は無視）
- ベンチマーク: VLAN タグ付きのプローブの組み立てと受信処理はメモリを確保せず、タグなしと同じ速さ
- `routevolley port show` / `port set`（macOS なので保存のみ）。Chrome で英語・日本語それぞれ: 「ポート設定」画面（確認、保存、重なりのエラー）、「試験設定」「経路印加」のポートの要約、ポート設定の記録がある結果と無い結果の詳細

ポート設定を Linux で確認したこと（2026-12-17）: 2台目の検証機（当時は Ubuntu 22.04.5、カーネル 5.15。設計書の Ubuntu 24.04 ではない）で、fakedut と veth だけを使った。
物理ポートは DUT につながっていないので使っていない。状態の読み取り（`port show`: netlink、ethtool での rx-vlan-offload、systemd-networkd の判定）は動く。

- `go vet ./...`、`go test ./...`。root で `XDPFilter` と `XDPFilterVLAN`（ポートの VLAN ID のプローブだけが AF_XDP に渡る）、lo での AF_XDP（`Loopback`）
- 最初の起動: アドレスが無ければ空の `ports.json`（0600）を作り、試験は「ポートAに IPv4 アドレスがありません」で止まる。`ip addr add` で付けたアドレス（と余分な IPv4 アドレス）があれば `ports.json` に引き継ぎ、余分なアドレスを警告に出し、試験の開始時に外す
- タグなしで IPv4 2万＋IPv6 2万経路: AF_XDP（copy/native）で全到達、受信の取りこぼしなし。結果にポート設定が記録される
- `port set`: アドレスの変更。ポートBとの重なり、管理用ネットワークとの重なり、VLAN 5000 を拒否（日本語表示も）。どれも操作ログに残る
- `fakedut -vlan 100` と両ポートの VLAN 100: `rvA.100` / `rvB.100` を作って記録する。AF_XDP（rvA の rx-vlan-offload を止めて記録し、次の試験では「既にオフ」）と `afpacket` ドライバ（VLAN サブインターフェース経由）の両方で全到達。VLAN を外すとサブインターフェースが消える
- 試験（CLI と Web画面から開始）・経路印加の実行中は `routevolley port set` が拒否され、「適用」ボタンが押せない
- RouteVolley が作っていない VLAN サブインターフェースがあると `run` も `serve` も起動せず、そのサブインターフェースには触らない
- fakedut が veth を作り直した後（アドレスなし）でも、`run` が起動時に設定を反映し直して全到達する
- CLI の経路印加はポートAのアドレスを使う（IPv4 1,000＋IPv6 1,000経路を広報して取り消し）
- SSH トンネル越しの Web画面を英語・日本語で: VLAN サブインターフェースと rx-vlan-offload を含む実際の状態、画面からの VLAN の削除、VLAN と rx-vlan-offload が出る結果詳細

ポート設定を Ubuntu 24.04 で確認したこと（2026-12-20）: 同じ2台目の検証機（Ubuntu 24.04.5、カーネル 6.8）で、fakedut と veth を使った。起動の拒否は専用のネットワーク名前空間の中で確認した。物理ポートと Web画面は使っていない。

- `go vet ./...`、`go test ./...`。root で `XDPFilter`、`XDPFilterVLAN`、lo での AF_XDP（`Loopback`）
- ポートにアドレス（と余分な IPv4 アドレス）がある状態での最初の起動: `ports.json`（0600）に引き継ぎ、余分なアドレスを警告に出し、試験の開始時に外す
- `port set`: アドレスの変更。ポートBとの重なり、VLAN 5000、試験の実行中の変更を拒否。どれも操作ログに残る
- IPv4 2万＋IPv6 2万経路で、どれも全到達、受信の取りこぼしなし: タグなしの AF_XDP（copy/native）、両ポート VLAN 100 の AF_XDP で2回（rvA の rx-vlan-offload を止め、次は「既にオフ」）、`afpacket` ドライバで1回。VLAN を外すとサブインターフェースが消える
- fakedut が veth を作り直した後（アドレスなし）でも、`run` が起動時に設定を反映し直して全到達する
- ポートA・Bの IPv4 デフォルトルート、ポートAの静的な IPv6 デフォルトルート、RouteVolley が作っていない VLAN サブインターフェースのどれかがあると、`serve`・`run`・`port set` はエラーで止まり、リンク・アドレス・経路は変わらない
- この確認で、`ports.json` がまだ無いときに拒否された `port set` が、拒否したインターフェースの今のアドレスで `ports.json` を作ってしまう不具合が見つかった。インターフェース名を直して `serve` を起動すると、重なりの警告が出て設定が反映されなかった。`serve`・`run` と同じく、`ports.json` を作る前に安全確認をするように直した

アカウントとログインを Linux で確認したこと（2026-12-18）: 同じ2台目の検証機（このときは Ubuntu 24.04.5、カーネル 6.8 に上げた後）で、fakedut と、自己署名の証明書の HTTPS で動かした `serve` を使い、SSH トンネル越しに Chrome で操作した。

- 英語・日本語それぞれで: `routevolley user add -admin` で管理者を作成し、ログインし、「アカウント管理」で利用者と一時アカウントを追加（初回ログインでのパスワード変更の強制）。一方の利用者が試験を開始し、もう一方が開始者を確認して、開始者の名前が出る確認のうえ中止。結果一覧と詳細に開始者と中止者が出る
- 期限切れ: 一時アカウントの期限を API で約1分後にすると、期限を過ぎたところで開いていた画面がログインに戻る。再ログインは「ユーザー名またはパスワードが違います」になり、操作ログには理由「期限切れのアカウント」が残り、「アカウント管理」では期限切れと表示される
- 操作ログに、以上の操作（CLI でのアカウント追加、ポート設定、ログイン、パスワード変更、試験の開始と中止、アカウントの変更、ログインの失敗）が記録されている
- HTTPS: `serve` のログの SHA-256 フィンガープリントが、`openssl s_client` と、Chrome が受け取った証明書のものと一致する。再起動しても同じ証明書を使い（フィンガープリントが同じで、ファイルも変わらない）、全員がログアウトする
- `serve` の動作中の `routevolley user disable`: その利用者の開いていた画面が約2秒でログインに戻り、操作ログに CLI からの操作として残る
- `started_by`・`stopped_by`・`ports` の無い結果（以前の版で保存したもの）も結果一覧と詳細に表示される
- この確認で、中止した試験の終了の詳細（結果詳細・イベント）が「試験を中止しました」ではなく Go のエラー文「context canceled」になる不具合が見つかった。計測の中止時に記録した詳細を残すように直した。修正前に保存した結果は元の文のまま

## 実機で確認してほしい項目

### フェーズ1（AF_XDP性能）

- [x] `sudo go test ./internal/probe -run XDPFilter -v` が通るか（XDPプログラムをカーネル内で実行し、プローブだけが AF_XDP に振り分けられることを確認する。2026-12-11 に検証機で確認）
- [ ] `probe-bench` で IPv4・IPv6 それぞれ 200万パケット/秒を60秒間、取りこぼしなく送受信できるか（V-01）
- [x] 表示される受信・送信のモードが `zerocopy/native` になっているか（なっていなければ NIC ドライバと `xdp_mode` を確認）（Intel X550 / ixgbe）
- [x] `-tx-cores` / `-rx-cores` とワーカー数の組み合わせで、送信が遅れた周期が0になるか（`routevolley run` で毎秒100万件・送信2コアで確認。毎秒200万件は未確認）
- [x] NICの全受信キューにAF_XDPソケットが結び付くか（結果の「キュー n/m」の表示）（32/32）

### フェーズ2（BGP）

- [ ] FRRouting（`testenv/setup.sh`）で IPv4 100万＋IPv6 100万経路を広報し、FRR側の学習経路数が一致するか（V-03）。取り消しで0に戻るか（IPv4 5万＋IPv6 5万では確認済み）
- [x] **IPv6の経路広報と試験**（簡易テスト環境の FRR・fakedut で MP_REACH/MP_UNREACH を確認。実機ルータでも IPv6 50万経路まで確認）
- [ ] 200万経路のUPDATE書き込み完了時間が1秒以内か（V-02。DUTの受信窓で律速される場合を除く）
- [ ] 受動接続（DUTから接続）、Extended Message 非対応のDUT、IPv4/IPv6を1セッションにまとめる設定

### フェーズ3（試験エンジン）

- [x] 簡易テスト環境で試験が最後まで通り、全プレフィックス到達と累積曲線が出力されるか
- [x] DUTにデフォルトルートを入れて事前チェックで止まるか（V-05）、一部の経路をフィルタして未到達が正しく出るか（V-06）（fakedut の `-default` / `-reject` で確認。実機ルータでは未確認）
- [x] 同じ条件で10回連続実行して、すべて正常終了するか（V-07。簡易テスト環境の FRR で確認）

### フェーズ4（Web画面）

- [x] ブラウザだけで設定から結果比較まで完結するか（検証機の fakedut で確認。実機DUTでもユーザーが確認）
- [ ] 英語・日本語の両方で表示崩れや未翻訳の文字がないこと
- [ ] 200万経路・長いタイムアウトの結果で、ECharts のグラフ（拡大・ツールチップ・PNG保存）が滑らかに動くか
- [ ] 200万経路の試験で、結果詳細の表示とプレフィックス別CSV出力が実用的な時間で終わるか

### 経路印加（F-18）

- [ ] FRRouting または実機ルータで、ファミリごとに設定した数の経路をDUTが受け取る（IPv4 100万＋IPv6 100万経路でも）
- [ ] インターネット分布で、DUTの経路表の経路長ごとの数が想定どおり（「印加する経路」と比べる）
- [ ] AS_PATH（4オクテットASを含む）、COMMUNITY（well-known 値を含む）、LARGE_COMMUNITY がDUTで設定どおりに見える
- [ ] 停止後、どちらの停止時の動作（取り消してから切断、そのまま切断）でもDUTから経路が消える
- [ ] 長時間（数時間）維持してもセッションが切れない

### アカウントとログイン（F-19）

- [x] 検証機の fakedut で、英語・日本語それぞれ: CLI で管理者を作成 → ログイン → 一時アカウントを作成して期限切れにする → 別のユーザーで試験を開始し、もう一人が警告を見て中止 → 結果に開始者と中止者が出る → 操作ログに記録されている（Ubuntu 24.04.5、カーネル 6.8）
- [x] 自己署名の証明書での HTTPS: 起動時のフィンガープリントがブラウザの表示と一致し、再起動後も同じ証明書を使う
- [x] `serve` の動作中に `routevolley user disable` で無効にすると、その人の Web画面がすぐログアウトする
- [x] 古い結果（`started_by` が無いもの）も今までどおり表示できる

### ポート設定（F-20）

- [x] `sudo go test ./internal/probe -run XDPFilter -v` が `XDPFilterVLAN` も含めて通る（ポートの VLAN ID のプローブだけが AF_XDP に渡る）（カーネル 5.15 と 6.8）
- [x] 検証機で fakedut 相手に: 最初の起動で今のアドレスから `ports.json` ができる。`port set` と「ポート設定」画面でアドレスが変わる（`ip addr` で確認）。試験が最後まで動く
- [x] `fakedut -vlan 100` と両ポートの VLAN 100 で、AF_XDP（rx-vlan-offload を止めたことがイベントログに出る）と `afpacket` ドライバの両方で試験が最後まで動く。VLAN を外すとサブインターフェースが消える
- [x] 試験・経路印加の実行中は「適用」ボタンが押せず、`PUT /api/ports/a` と `routevolley port set` が拒否される（API は単体テストで）
- [x] デフォルトルートのあるポートで起動するとエラーで止まり、ポートは変わらない（veth で確認する。管理用インターフェースでは試さない）（専用のネットワーク名前空間で確認）
- [ ] 再起動の後、`serve` の起動時に設定が反映される。netplan の管理下に残っているポートには警告が出る
- [ ] 実機のNICとDUTで: AF_XDP ゼロコピー（ixgbe）での VLAN のプローブ、ポートAの rx-vlan-offload の停止、DUT 側の VLAN サブインターフェース

## ライセンス

MIT License（[LICENSE](LICENSE)）

バイナリには次のサードパーティのソフトウェアが含まれます。ライセンス全文と NOTICE は `web/dist/THIRD_PARTY_LICENSES.txt`（Web画面の `/THIRD_PARTY_LICENSES.txt`）にあります。

| ソフトウェア | ライセンス | 用途 |
| --- | --- | --- |
| [cilium/ebpf](https://github.com/cilium/ebpf) | MIT | XDPプログラムの読み込み・装着 |
| [coder/websocket](https://github.com/coder/websocket) | ISC | 進捗配信（WebSocket） |
| [go.yaml.in/yaml/v3](https://github.com/yaml/go-yaml) | MIT / Apache-2.0 | システム設定の読み込み |
| [golang.org/x/crypto](https://pkg.go.dev/golang.org/x/crypto) | BSD-3-Clause | パスワードと API トークンの argon2id ハッシュ |
| [golang.org/x/term](https://pkg.go.dev/golang.org/x/term) | BSD-3-Clause | 端末からのパスワード入力（`routevolley user`） |
| [golang.org/x/sys](https://pkg.go.dev/golang.org/x/sys) | BSD-3-Clause | cilium/ebpf と golang.org/x/term が使用 |
| [Apache ECharts](https://echarts.apache.org/) | Apache-2.0 | Web画面のグラフ |
| [ZRender](https://github.com/ecomfe/zrender) | BSD-3-Clause | ECharts が使用 |
| [tslib](https://github.com/microsoft/tslib) | 0BSD | ECharts が使用 |
