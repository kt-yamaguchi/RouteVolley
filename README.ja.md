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
- 経路印加: 最大200万経路をDUTに広報し、停止するまで維持する（トラフィックなし、計測なし）
- ローカルアカウント（管理者・利用者）でのログイン、有効期限つきの一時アカウント、API トークン、操作ログ、HTTPS
- ポート設定: ポートA・BのVLANと IPv4/IPv6 アドレスを、Web画面・API・コマンドラインから RouteVolley が設定する
- Web画面とコマンドラインツールは英語（既定）と日本語に対応

> **状態**: Ubuntu 24.04（カーネル 6.8）で動作を確認しています。実機ルータとの試験は、1Gbps 接続（Intel X550、ゼロコピー）で100万経路まで確認しています。
> 各版の内容と既知の制限は [CHANGELOG.md](CHANGELOG.md)（英語）を参照してください。

**目次**

- [クイックスタート](#クイックスタート)
- [必要なもの](#必要なもの)
- [ビルドとインストール](#ビルドとインストール)
- [使い方](#使い方): [テスタ](#1-テスタの準備)、[DUT](#2-dutの準備)、[Web画面](#3-web画面から試験する)、[コマンドライン](#4-コマンドラインで試験する)、[性能検証](#5-性能検証ツール)、[経路印加](#6-経路印加)
- [ポート設定](#ポート設定)
- [アカウントとログイン](#アカウントとログイン)
- [簡易テスト環境](#簡易テスト環境)
- [試験結果](#試験結果)
- [API](#api)
- [リポジトリ構成](#リポジトリ構成)
- [ライセンス](#ライセンス)

## クイックスタート

1. RouteVolley をインストールし（[ビルドとインストール](#ビルドとインストール)）、`/etc/routevolley/config.yaml` にポートA・Bのインターフェース名と使うCPUコアを書きます。
   管理用のインターフェースは使わず、2つのポートは netplan の管理から外してください（[テスタの準備](#1-テスタの準備)）
2. 最初の管理者を作り、テスタ側のアドレスを設定します（アドレスは環境に合わせて変えてください）:

   ```sh
   sudo routevolley user add -admin 名前
   sudo routevolley port set a -ipv4 192.0.2.1/30 -ipv6 2001:db8:a::1/64      # ポートA: BGP とプローブ受信
   sudo routevolley port set b -ipv4 198.51.100.1/30 -ipv6 2001:db8:b::1/64   # ポートB: プローブ送信
   ```

3. DUT にポートAとの eBGP を設定し、試験用プレフィックスを含むデフォルトルートが無いことを確かめます（[DUTの準備](#2-dutの準備)）
4. `sudo systemctl enable --now routevolley` で Web画面を起動し、`https://<テスタ>:8080/` を開いてログインします。証明書は自己署名なので、`sudo journalctl -u routevolley` に出るフィンガープリントと見比べてください
5. 「試験設定」でBGPピア、ゲートウェイ、経路を入力し、「試験実行」で開始します。DUTが転送できるようになったプレフィックスの数がグラフに、収束時間が「結果一覧・比較」に出ます

ルータが手元に無いときは、[ソフトウェアDUT](#fakedutfrr不要のソフトウェアdut) で試せます。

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
sudo ./install.sh
```

`install.sh` は、プログラムを `/usr/local/bin` に、設定例を `/etc/routevolley/config.yaml` に置き、systemd のユニットを入れて、次の手順を表示します。何も起動しません。

- **更新**: 新しい版の `install.sh` を実行します。設定とデータはそのまま残ります。サービスが動いているときは、試験をしていないときに再起動してください（`sudo systemctl restart routevolley`）
- **削除**: `sudo systemctl disable --now routevolley` のあと、`sudo ./install.sh --uninstall` を実行します。設定（`/etc/routevolley`）とデータ（`/var/lib/routevolley`）は残るので、不要なら手で消してください

ソースからビルドする場合:

```sh
make build          # bin/routevolley, bin/probe-bench, bin/fakedut
sudo make install   # install.sh と同じ
```

Web画面はビルド済みのファイル（`web/dist`）をリポジトリに含めているので、Goだけでビルドできます。
`web/src`（TypeScript）や `web/static` を変更したとき、また依存ライブラリ（Go・npm）を変えたときは、`web` で一度 `npm ci` を実行してから `make web` で `web/dist` を作り直してください。
型検査は TypeScript、1ファイルにまとめるのは esbuild です。同時に、バイナリに含まれるサードパーティのライセンスを `web/dist/THIRD_PARTY_LICENSES.txt` に集めます。

開発は macOS でもできます。送受信（AF_XDP / AF_PACKET）と fakedut は Linux 専用なので、macOS では `go vet ./...` と `go test ./...` でそれ以外の部分（BGP、試験設定、結果、API、Web画面）を確認します（`make build` は Linux 用）。
macOS で `routevolley serve` を起動すると、Web画面と結果の閲覧は動きます（試験の実行はできません）。

Web画面をサービスとして動かすには、先に設定を済ませてから（「クイックスタート」を参照）次を実行します:

```sh
sudo systemctl enable --now routevolley   # すぐに起動し、以後は OS の起動時にも起動する
sudo journalctl -u routevolley            # ログ（証明書のフィンガープリントも出る）
```

ユニットを変えるときは `sudo systemctl edit routevolley` を使ってください。更新しても変更が残ります。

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

ポートA・BのVLANとアドレスは RouteVolley が設定します（「ポート設定」を参照）。最初に起動する前に:

- 2つのポートを netplan / systemd-networkd の管理から外します（`/etc/netplan/*.yaml` から該当の記述を消して `sudo netplan apply`）。外さないとポート設定が上書きされることがあります。RouteVolley は netplan を変更せず、systemd-networkd が管理しているポートには警告を出します
- 管理用のインターフェースをポートA・Bにしないでください。デフォルトルートや Web画面の待ち受けアドレスがあるポートでは、RouteVolley は起動しません
- ポートに既にあるアドレス（`ip addr add` で設定したものなど）は、最初の起動時に引き継ぎます。無ければ「ポート設定」画面か `routevolley port set` で設定します

### 2. DUTの準備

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

### 4. コマンドラインで試験する

```sh
sudo routevolley run -c /etc/routevolley/config.yaml -t test.json     # 試験設定ファイルを指定
sudo routevolley run -c /etc/routevolley/config.yaml -profile MX204   # 保存済みプロファイル
sudo routevolley run -c /etc/routevolley/config.yaml                  # Web画面で保存した現在の設定
```

試験設定の例は `testenv/test-frr.json`。全プレフィックスに到達すれば終了コード0、それ以外は1です。

出力は英語です。日本語にするには `-lang ja` を付けます（`routevolley run -lang ja ...`、使い方の表示は `routevolley -lang ja`）。`serve`、`version`、`probe-bench` でも同じです。

### 5. 性能検証ツール

BGPなしで、ポートBからプローブを指定レートで送り、ポートAで受信・集計します。

```sh
# ポート同士を直結して、IPv4を200万パケット/秒で60秒
sudo probe-bench -tx ens1f1 -rx ens1f0 -family 4 -rate 2000000 -duration 60 -tx-cores 2,3 -rx-cores 4,5
# IPv6
sudo probe-bench -tx ens1f1 -rx ens1f0 -family 6 -rate 2000000 -duration 60 -tx-cores 2,3 -rx-cores 4,5
# DUTを経由する場合は -dst-mac にDUTのポートB側MACを指定（DUTに宛先プレフィックスへの経路が必要）
```

毎秒の送受信レートを表示し、最後に「PASS (no drops, no late transmission)」または「FAIL」を判定します。`-lang ja` を付けると日本語（「合格（取りこぼしなし、送信遅延なし）」/「不合格」）で表示します。

### 6. 経路印加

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
| ポートAのアドレス | — | 印加設定には含まない。ポート設定のものを使う（「ポート設定」を参照）。NEXT_HOP に使う（IPv6 はグローバルアドレス） |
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

## ポート設定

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

## アカウントとログイン

Web画面と API を使うにはログインが必要です。アカウントは RouteVolley のローカルアカウントで（`<data_dir>/users.json`、権限 0600。パスワードと API トークンは argon2id のハッシュで保存）、
パスワードの照合はインターフェース（`auth.Authenticator`）で分けてあるので、LDAP や RADIUS などの認証基盤を後から足せます。

| 権限 | できること |
| --- | --- |
| 利用者 | 試験と経路印加の開始・停止、試験設定とプロファイルの変更、結果の閲覧・削除、自分のパスワードの変更、自分の API トークンの管理 |
| 管理者 | 利用者のすべての操作に加えて、アカウント管理（追加・変更・無効化・削除・パスワードの再設定・有効期限）と操作ログの閲覧 |

システム設定（YAML）は検証機上でだけ変更します。閲覧専用の権限はありません。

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

## 簡易テスト環境

実機がなくても動作確認できる環境を2種類用意しています。どちらも veth 上の AF_XDP はコピーモードになるため、**機能の確認用**です（10万経路程度まで）。

### FRRouting を疑似DUTにする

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
インストール速度を指定できるので、収束曲線の形が予想できる条件を作れます。終了すると veth も消えます。

```sh
sudo bin/fakedut -rate 20000                      # 2万経路/秒でFIBにインストール
sudo bin/routevolley serve -c testenv/fakedut/config.yaml
sudo bin/fakedut -default                         # デフォルトルートがある状態（事前チェックNGの確認）
sudo bin/fakedut -reject 1000                     # 1000経路に1つをインストールしない（未到達の確認）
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
WebSocket の `event` メッセージは、文字列ではなくオブジェクト（`at`、`t0_ns`、`msg`、`line`）を送ります。

## リポジトリ構成

```
cmd/routevolley/    メイン（Webサーバ＋試験エンジン、CLI実行）
cmd/probe-bench/    性能検証ツール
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
deploy/             設定例、systemdユニット、インストール用とリリース用のスクリプト
docs/               開発の記録
```

送受信はインターフェース（`probe.TxQueue` / `probe.RxQueue`）で抽象化しているので、DPDKなど別の方式を追加できます。

設計書との差分、これまでに確認したこと、実機で確認してほしい項目、開発版からの移行は [docs/development.ja.md](docs/development.ja.md) にあります。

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
