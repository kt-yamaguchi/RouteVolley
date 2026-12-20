# CLAUDE.md — RouteVolley 開発の引き継ぎメモ

ルータ（DUT）のBGP経路学習性能（データプレーン収束時間）を計測するOSSツール。
利用者向けの説明は README.md（英語、主版）と README.ja.md（日本語）。設計書との差分・確認結果・実機で確認する項目・開発版からの移行は docs/development.md（英語、主版）と docs/development.ja.md（日本語）。このファイルは開発を続けるための前提・経緯・注意点。

## 環境固有の情報（CLAUDE.local.md）

内部アドレスや検証機での運用など、GitHub に公開しない情報は CLAUDE.local.md に書く（Git 管理外。CLAUDE.md・README・コミット・PR には書かない）。
原本は iCloud Drive の `RouteVolley/CLAUDE.local.md` で、Mac mini・MacBook のクローンからシンボリックリンクで参照する。無い Mac では次のようにする:

```sh
cd ~/src/RouteVolley
ln -s ~/Library/Mobile\ Documents/com~apple~CloudDocs/RouteVolley/CLAUDE.local.md CLAUDE.local.md
grep -qx CLAUDE.local.md .git/info/exclude || echo CLAUDE.local.md >> .git/info/exclude   # .gitignore ではなくクローンごとの除外
```

## 設計書

設計書は claude.ai の Claude Doc（https://claude.ai/artifact/99uj2khaykiPHhMhTmkz9f）にある。Claude Code からは読めないことが多い（artifacts のツールでは Claude Doc の本文を返さない）ので、必要ならユーザーに Markdown で貼ってもらう。
要点:
- 2ポート構成。ポートA = eBGP＋プローブ受信、ポートB = プローブ送信。プローブは常に B → DUT → A
- 最大200万経路（IPv4+IPv6）、プローブは全プレフィックスに1秒周期で1回ずつ（周期内に均等に散らす）、UDP 7747、28バイトのペイロード（magic "BGPC"）
- 試験は6状態: 待機 → 準備 → BGP確立待ち → 事前チェック → 計測中 → 後処理。事前チェックで既存経路（デフォルトルート等）を検出したら計測しない
- T0 = UPDATE書き込み開始とプローブ送信開始を同時に。結果は10ms刻みの累積曲線、50/90/99/100%到達時間
- 性能目標: 200万パケット/秒を取りこぼしなく送受信（10GbE、AF_XDPゼロコピー）
- 開発フェーズ: 1 AF_XDP性能検証 / 2 BGP / 3 試験エンジン / 4 Web画面とAPI / 5 実機検証と拡張機能（F-13〜F-17）
- 17章: 経路印加（F-18）。ポートAのBGPだけで経路を広報し、停止まで維持する（トラフィック・計測・保存なし、収束試験とは排他）
- 19章: ポート設定（F-20）。ポートA・BのVLAN・IPv4・IPv6 を Web画面・API・CLI からツールが設定する（試験設定・印加設定・プロファイルからテスタ側アドレスを削除）
- 初版の範囲外: 拡張機能 F-13〜F-17（取り消し収束、フルルート模擬、MRT、広報レート制御、自動繰り返し）、Webログイン認証（後に F-19 として実装）、PDF出力
- 動作OSは Ubuntu 24.04。接続は eBGP のみ（iBGP不要）
- 仕様に曖昧な点があれば実装前に質問する。設計書と異なる実装にした場合は理由を docs/development.md「設計書との差分」に記録する

## 現状（2026-12-20 時点）

- ポート設定（F-20）を実装済み（PR #14 で main にマージ、2026-12-17）。
  macOS で `go vet`（Linux 向けも）/ `go test` / `make web`、CLI と Chrome（英語・日本語）での画面を確認した。
  2026-12-17 に2台目の検証機（当時は Ubuntu 22.04.5、カーネル 5.15。接続名などは CLAUDE.local.md）で fakedut と veth だけを使って確認した（docs/development.md「開発環境で確認したこと」）。
  2026-12-20 に同じ検証機の Ubuntu 24.04.5（カーネル 6.8）でも確認し、デフォルトルートのあるポートでの起動拒否も確かめた（専用のネットワーク名前空間）。
  このとき見つけた「拒否された `port set` が ports.json を作ってしまう」不具合を直した（`Manager.Init` で先に `Safety`）。実ポートでの VLAN と、再起動後の反映・netplan 管理下の警告は未確認。
  ユーザーと決めたこと: rx-vlan-offload は試験の後も止めたまま。serve 起動時に ports.json を反映できなければ警告して起動を続ける（安全確認に当たれば止める）。
  CLI の run・inject も起動時に反映する。最初の起動では恒久のアドレスを優先し、それでも複数あれば最初の1つを採って警告する。
  自分で決めたこと（docs/development.md の差分表）: Linux 以外では保存のみ。ports.lock でプロセスをまたいで排他（試験・印加中は共有、変更は排他）。RA で学習したデフォルトルートは警告だけ

- フェーズ1〜4を実装済み。フェーズ5（実機検証）は、実機DUT（1GbE）で100万経路までの試験が済んだ（2026-12-11。詳細は docs/development.md「開発環境で確認したこと」の「実機DUTで確認したこと」）
- 経路印加（F-18）を実装済み（2026-12-11、PR #8 で main にマージ）。開発時の確認は docs/development.md「開発環境で確認したこと」。
  ユーザーと決めたこと: インターネット分布の配置は「空いている最も低い境界に置き、隙間を後の経路で埋める」（バディ方式。設計書の「前の次」だと空間が足りない。docs/development.md の差分表）、
  広報中の停止はメッセージ境界で打ち切ってから設定した全経路に停止時の動作、2セッションの片方が切れたら残りにも停止時の動作をして停止中へ。
  IPv4 経路長の分布表は元の仕様の表（APNIC）のままにする（ユーザーが別の表を示したが、2026-12-11 に今のままでよいと決めた）
- ログイン認証（F-19）を実装済み（PR #13 で main にマージ、2026-12-17）。ローカルアカウント（管理者・利用者の2ロール）、サーバ側セッション、
  API トークン、操作ログ、HTTPS（未指定なら自己署名証明書を作る）、試験の開始者・中止者の記録。macOS で `go vet` / `go test` / `make web` と、
  HTTPS の serve・CLI・Chrome（英語・日本語）での画面操作を確認した。2026-12-18 に2台目の検証機で docs/development.md のチェックリスト「Login and accounts (F-19)」を4項目とも確認した
  （fakedut、HTTPS、SSH トンネル越しの Chrome。docs/development.md「開発環境で確認したこと」）。このとき見つけた「中止した試験の詳細が context canceled になる」不具合を直した（engine の `settle`）。このとき2台目の検証機は Ubuntu 24.04.5（カーネル 6.8）に上がっていたので、設計書の動作OSでの確認になっている。bgptester では未確認。
  ユーザーと決めたこと: 初期パスワードは管理者が決め、管理者が作成・リセットしたアカウントは初回ログインで変更を強制する。最後の管理者は無効化・削除・降格できない
  （「有効で期限なしの管理者」を数える）。他人が開始した試験・経路印加も確認のうえ中止できる。経路印加の操作は操作ログに記録しない。
  依存に golang.org/x/crypto（argon2id）と golang.org/x/term（CLI のパスワード入力）を追加した
- 開発環境: macOS（arm64）。Mac mini（Go 1.27、Node.js 26、Google Chrome あり）と MacBook（2026-12-11 に Homebrew で Go 1.27・Node.js 26 を入れた。Google Chrome あり）。goimports は入っていない。Docker・Linux VM は無い
- 検証機: 下の「検証機」の節を参照
- 初版は Go標準ライブラリのみで実装した（当時の環境でモジュール・npmを取得できなかったため）。
  2026-12-05 にユーザーと見直して、次のように決めた（理由は docs/development.md「設計書との差分」）:
  - 差し替えた: XDPプログラムの読み込み → cilium/ebpf（asm、clang不要）、YAML → go.yaml.in/yaml/v3、WebSocket → coder/websocket、グラフ → Apache ECharts（npm＋esbuild）
  - 残した: AF_XDP 本体（slavc/xdp は機能不足）、結果一覧の meta.json 走査（SQLiteはF-17で件数が増えるときに再検討）、Web画面のフレームワークなし（Reactは画面が増えるときに再検討）
- **Git の状態**: PR #1（ライブラリ差し替え）、PR #2（README 更新・ライセンス同梱・英語版 README）、PR #3（事前チェックで停止したときの終了メッセージ）、
  PR #4（検証機での確認結果）、PR #5（英語・日本語の2言語対応）、PR #7（CLAUDE.md）、PR #8（経路印加 F-18）、PR #10（CLAUDE.local.md）、
  PR #11（ixgbe でのゼロコピー送信の修正）、PR #12（実機DUTでの確認結果）、PR #13（ログイン認証 F-19）、PR #14（ポート設定 F-20）、
  PR #15（CLAUDE.md）、PR #16（中止した試験の詳細の修正と F-19 の確認結果）、PR #17（bgptester の NIC 入れ替え）は main にマージ済み。マージ済みのブランチは 2026-12-20 に削除した
- **bgptester の状態**: 2026-12-18 にユーザーの指示で RouteVolley をすべて削除し（それまでの Web設定、実機DUTの試験設定・ログ・結果も消えた）、同じ日に main（2781c92、PR #16 まで）を入れ直した。
  Webコンソールを HTTPS・ログインありで起動し、管理者はユーザーが作った。起動した時点ではポートのアドレスは未設定（ports.json は空）。設定ファイル・待ち受けアドレス・証明書・起動手順は CLAUDE.local.md
- macOS でも `go vet` / `go test` が通る（probe の Linux 専用部分はビルドタグで分け、他OSでは `probe_other.go` のスタブがエラーを返す。fakedut は Linux 専用）
- 確認済み（2026-12-11、検証機。詳細は docs/development.md「開発環境で確認したこと」）: `go vet` / `go test`、cilium/ebpf 版XDPプログラム（`XDPFilter`）、lo での AF_XDP（`Loopback`）、
  fakedut 相手の IPv4 5万＋IPv6 5万経路の試験と V-05（`-default`）・V-06（`-reject`）、`testenv/setup.sh`（FRR 8.4.4）で V-03（5万＋5万）と取り消し、FRR 相手の10回連続実行（V-07）
- 確認済み（2026-12-11、実機DUT。両ポート 1GbE）: ゼロコピー（両ポート zerocopy/native、ポートA 全32キュー）、IPv4＋IPv6 で 1万＋1万〜50万＋50万（合計100万）経路の試験、
  100万経路で毎秒100万プローブを遅延なく送信、Web画面からの試験（ユーザーが確認）
- それ以前に確認済み: lo / veth 上での AF_XDP 送受信（初版）、Web画面（ECharts版は macOS＋Chrome で確認）
- 未確認: 10GbE での性能（`probe-bench` で毎秒200万パケット、V-01）、200万経路（V-02）、FRR での100万＋100万経路（V-03）、実機ルータでの V-05・V-06、
  受動接続・Extended Message 非対応・1セッションにまとめる設定

## 次にやること（候補）

0. 経路印加: 実機（FRR・実ルータ）での確認（docs/development.md のチェックリスト）
1. 10GbE で接続できるようになったら: `probe-bench` で IPv4/IPv6 200万パケット/秒×60秒（フェーズ1の完了条件、V-01）、200万経路（V-02）、実機ルータで V-05・V-06・V-08。
   2026-12-11 の実機DUTとの接続は 1GbE だった（ユーザーの指示で最大100万経路）。X710 に替わってからの DUT との接続と速度は未確認なので、始める前にユーザーに聞く
2. 見つかった不具合の修正（特にマルチキューRSS、ゼロコピー周り）
3. 拡張機能 F-13〜F-17（優先度はユーザーが決める）
4. ログイン認証（F-19）: bgptester でも docs/development.md のチェックリストを確認（2台目の検証機の Ubuntu 24.04.5 では確認済み）
5. ポート設定（F-20）: fakedut 相手の確認は2台目の検証機で済んだ（22.04.5 と 24.04.5）。bgptester で fakedut を使うときは、実ポートと同じアドレスを fakedut の veth に付けると重なりで拒否されるので、
   `fakedut -net-a 192.0.2.8/30 -net-b 198.51.100.8/30 -net-a6 2001:db8:1a::/64 -net-b6 2001:db8:1b::/64` のように別のサブネットにし、data_dir も実機用と分ける。
   実ポートでの VLAN の確認はユーザーと相談してから。
   bgptester の実機用の ports.json は、最初の起動時にポートにアドレスが無かったので空。実機で試験する前に「ポート設定」画面か `port set` でアドレスを設定する。
   未確認: 再起動後の反映と netplan 管理下のポートの警告（検証機の再起動が要る。ユーザーと相談してから）

## 検証機

- SSH の接続名 `bgptester`（`~/.ssh/config` に登録して使う。Mac mini には 2026-12-19 時点で登録が無く、接続できない）。Ubuntu 24.04.5、カーネル 6.8、Xeon Silver 4110 ×2（32コア、NUMA 2ノード）、メモリ 256GB
- 試験用NICは 2026-12-18 から Intel X710（i40e、SFP+、4ポート、NUMA node0 → 偶数コアを使う、各32キュー）。**ポートA = `enp59s0f0np0`、ポートB = `enp59s0f1np1`**
  （ユーザーが指定）。`enp59s0f2np2`・`enp59s0f3np3` は使わない。2026-12-18 時点で4ポートともアドレスなし・ダウン・XDPなし（RouteVolley が変えた設定は残っていない）。
  それまでは Intel X550（ixgbe、`enp59s0f0`/`enp59s0f1`、NUMA node0）で、2026-12-11 に実機DUT（1GbE）で試験した。X550 向けの記述（PR #11 のゼロコピー修正など）は X710 では未確認
- 管理用は `eno1`。**管理用インターフェースにはXDP・設定変更をしない。** Web画面は `0.0.0.0` で待ち受けない（F-19 でログイン・HTTPS が付いても同じ）。
  Webコンソールは内部NW側のインターフェースのアドレスだけで待ち受ける（アドレスは CLAUDE.local.md）。2026-12-18 に起動した。systemd は使っていないので、再起動したら手で起動し直す。
  testenv の設定（`127.0.0.1`）で起動したときは、Mac から `ssh -N -L 8080:127.0.0.1:8080 bgptester` で見る（F-19 以降は HTTP のままだがログインが要る）。
  F-19 のコードにすると、ループバック以外で待ち受ける設定は自動で HTTPS（`<data_dir>/tls/` の自己署名証明書）になり、アカウントが無いうちは画面に作成手順だけが出る。
  先に `sudo bin/routevolley user add -admin -c <設定> <名前>` で管理者を作る
- Go は公式版を `/usr/local/go`（`/etc/profile.d/go.sh` で PATH を追加）。sudo で go test するときは `sudo env PATH=$PATH GOCACHE=$HOME/.cache/go-build GOMODCACHE=$HOME/go/pkg/mod go test ...`
- コードは Mac のクローンから `rsync -az --delete --exclude bin --exclude web/node_modules --exclude CLAUDE.local.md ./ bgptester:RouteVolley/` で `~/RouteVolley` に送る（検証機は git clone していない）
- 試験結果の置き場所は設定の `data_dir`（testenv の設定では `/tmp/routevolley-data`。実機用は `/var/lib/routevolley`。2026-12-18 に一度削除したので、それ以前の結果は無い）。FRR は 2026-12-11 にユーザーの指示でパッケージごと削除した。`testenv/setup.sh` を使うときは `apt install frr` から
- 2台目の検証機（2026-12-17〜。Ubuntu 24.04.5、カーネル 6.8。F-20 の確認の後に 22.04.5（5.15）から上がった。確認結果を書くときは、その場で `uname -r` と `/etc/os-release` を見る）。接続名・アドレス・Go の置き場所などは CLAUDE.local.md。
  物理ポート（Broadcom bnxt_en）は DUT 未接続。管理用インターフェースには触らない。make が無いので go build を直接実行する

## 構成

```
cmd/routevolley/    serve（Web＋エンジン、HTTPS）/ run（CLI試験）/ inject（CLI経路印加）/ user（アカウント管理、user.go）/ port（ポート設定、port.go）/ version
cmd/probe-bench/    フェーズ1の性能検証ツール
internal/bgp/       BGPスピーカー。msg.go（OPEN等）、update.go（UPDATE事前組み立て、COMMUNITY・LARGE_COMMUNITY・AS4_PATH）、session.go（FSM、keepalive、WriteStream / 中断できる WriteStreamContext）
internal/routegen/  経路ブロック → プレフィックス表（ID = 添字）、プローブアドレス、重なり検証。
                    inject.go（経路印加の増分・インターネット分布、バディ方式の配置）、dist.go（経路長の分布表、出典つき）、community.go
internal/probe/     packet.go（フレームテンプレート、チェックサム差分更新）、table.go（到達記録 Arrivals）、
                    engine.go（Sender の送信ペース制御、Receiver）、afxdp.go / ebpf.go（AF_XDP と cilium/ebpf のXDPプログラム）、
                    afpacket.go（フォールバック）、neigh.go（ARP/ND解決）、driver.go（TxQueue/RxQueue の抽象化）
internal/engine/    engine.go（状態・進捗配信・購読）、run.go（6状態の試験シーケンス）、inject.go（経路印加の状態機械。試験とは e.mu で排他）
internal/store/     結果ディレクトリ、Analyze（指標・累積曲線）、CSV出力、プロファイル
internal/api/       REST（Go 1.22 の ServeMux パターン）、WebSocket は coder/websocket（別オリジンは拒否）、
                    auth.go（認証ミドルウェア、ログイン・トークン・アカウント・操作ログの API、他人の試験の中止確認）
internal/auth/      ローカルアカウント（users.json、flock＋一時ファイルの rename）、argon2id（hash.go）、Authenticator インタフェース、
                    Service（ログイン・ロックアウト・最後の管理者の保護）、session.go（メモリ上のセッション、epoch で無効化）、token.go（API トークン）
internal/audit/     操作ログ（<data_dir>/audit/ の月ごとの JSON Lines、保持日数で削除）。操作の種類は ui.audit.op.* のメッセージID
internal/netcfg/    ポート設定（F-20）。settings.go（PortSettings、ports.json の形、アドレスの解釈）、state.go（カーネルの状態の Snapshot）、
                    check.go（Safety・Validate・Plan・Initial・Diff。純粋な関数で macOS でもテストできる）、store.go（ports.json と ports.lock）、
                    manager.go（Startup・Set・Acquire・Status）、nl_linux.go（netlink。fakedut も使う）、kernel_linux.go（sysctl、networkd の判定、ethtool の rx/tx-vlan-offload）
internal/webtls/    HTTPS の証明書（指定ファイル、または <data_dir>/tls/ の自己署名証明書の作成・再利用、フィンガープリント）
internal/config/    システム設定（go.yaml.in/yaml/v3、未知のキーはエラー）、試験設定と検証（Resolve）、inject.go（経路印加設定）
internal/i18n/      メッセージカタログ（locales/en.json・ja.json、go:embed）、Message（ID＋引数）、i18n.New のエラー、Accept-Language・-lang の解釈
web/                src（TypeScript、フレームワークなし、グラフは ECharts）、static（index.html, style.css）、dist（esbuild で1ファイルにまとめたもの、コミット対象、go:embed）
docs/               開発の記録（development.md / development.ja.md。README から分けた。配布アーカイブにも入れる）
testenv/            setup.sh（netns＋FRR、up -vlan N）、fakedut（FRR不要のソフトウェアDUT、veth と netns を自作。-show-attrs で受信した属性を表示、-vlan N）。
                    どちらもテスタ側のアドレスは設定しない（ポート設定で入れる）
```

## コマンド

```sh
sudo ./install.sh [--uninstall]   # 配布アーカイブの中（リポジトリでは deploy/install.sh、make install も同じ）。設定・データは上書き・削除せず、サービスの有効化・起動・再起動もしない
make build              # bin/routevolley, bin/probe-bench, bin/fakedut（CGO不要の静的バイナリ）
go vet ./... && go test ./...
make bench
cd web && npm ci        # 初回のみ（TypeScript, esbuild, ECharts。node_modules はコミットしない）
make web                # web/src や web/static、依存ライブラリを変えたら必須（dist/THIRD_PARTY_LICENSES.txt も作り直す）。web/dist もコミットする
sudo RV_LO_TEST=afxdp go test ./internal/probe -run Loopback -v   # lo で AF_XDP 受信の確認（root）
sudo bin/fakedut -rate 20000 &  sudo bin/routevolley run -c testenv/fakedut/config.yaml -t <試験設定.json>
sudo bin/routevolley user add -admin -c <設定> <名前>   # 最初の管理者（ほかに user passwd / list / disable / enable）
sudo bin/routevolley port show -c <設定>                # ポート設定と実際の状態
sudo bin/routevolley port set -c <設定> a -ipv4 192.0.2.1/30 -ipv6 2001:db8:a::1/64 [-vlan N|none]
```

リリースの手順（タグ付けと公開はユーザーの確認を取ってから）: CHANGELOG.md の日付を入れて main にマージ → main でタグ `vX.Y.Z` を付けて push → そのタグのきれいな状態で `make release`
（`release/` に linux/amd64 の tar.gz と SHA256SUMS ができる）→ `gh release create`。バージョン文字列に `v` は付けない（Makefile がタグから外す。画面が `v` を付ける）。

macOS で Web画面を確認する方法: `go build -o <一時ディレクトリ>/routevolley ./cmd/routevolley` して、ポートを `lo0` / `en0`、`data_dir` を一時ディレクトリにした
システム設定で `serve` する（試験は実行できないが、画面・API・WebSocket・結果の閲覧は動く。先に同じ設定で `user add -admin` して、ログインする）。結果画面を見るには、`store.Analyze` / `SaveMeta` / `SaveCurve` で
サンプル結果を書く使い捨てのプログラムを作る（リポジトリには置いていない）。スクリーンショットや操作の確認は、一時ディレクトリに `playwright-core` を入れて
`/Applications/Google Chrome.app` を `executablePath` に指定して使う（ブラウザのダウンロードは不要）。

## 方針・約束事

- 表示言語は英語が既定で、日本語に切り替えられる（Web画面はサイドメニュー、API は Accept-Language、CLI は `-lang ja`）。ブラウザの言語設定では自動で切り替えない。コードのコメントは英語
- 画面・エラー・警告・イベントの文字は、すべて `internal/i18n/locales/en.json`・`ja.json` のメッセージカタログで管理する。コードに表示用の文字列を直接書かない。
  サーバは「メッセージID＋引数」（`i18n.M`、エラーは `i18n.New`）で記録・送信し、表示するときに組み立てる。既存の JSON の文字列フィールドは英語のまま残し、`*_msg` を並べて付ける。
  `events.log` は英語、`events.jsonl` に ID＋引数。数値の引数は3桁区切りで出るので、AS番号・ポート番号・ID などは文字列で渡す
- メッセージを追加・変更するとき: en.json と ja.json の両方に同じIDで追加し、プレースホルダ（`{name}`、小数桁は `{name:N}`）を揃える。
  `go test ./internal/i18n` で、両言語のID・プレースホルダの一致、コード（Go と web/src、web/static/index.html）で使うIDがカタログにあること、引数名がプレースホルダと一致すること、使われていないIDがないことを確認する。
  画面の文字を変えたら英語・日本語の両方で表示を確かめる（英語は長くなりやすいので折り返し・はみ出しに注意）
- 送受信のホットパス（Template.Write、Arrivals.Handle、TxQueue.Send、RxQueue.Poll）ではメモリ確保とロックを避け、ベンチマークで確認する
- パケットの組み立て・解析、UPDATE組み立て、経路生成、累積曲線には単体テストを付ける。UPDATEは既知バイト列と照合する
- フェーズの終わりに、動作確認手順と「実機で確認してほしい項目」を docs/development.md・development.ja.md に書く（README には使う人向けの説明だけを書き、F-xx・V-xx・フェーズなど設計書の番号は出さない）
- README は英語版（README.md、主版）と日本語版（README.ja.md）を同じ内容に保つ（docs/development.md と development.ja.md も同じ）。変えるときは、両方を同じコミットで直し、章立て・コマンド例・設定例・表・API一覧・チェックリストを揃える。
  英語版は逐語訳にせず自然な技術英文で書き、画面の表示名は画面の英語表記に合わせる
- 依存ライブラリの追加・差し替えはユーザーと相談して決める。バイナリは CGO なしの静的バイナリを保つ（SQLite を入れるなら modernc.org/sqlite のような純Go実装）。
  依存を変えたら `make web` で `web/dist/THIRD_PARTY_LICENSES.txt` を作り直し、README のライセンス表も更新する
- コミット・push・PR作成はユーザーに頼まれたときだけ。main に直接コミットせずブランチを切る。PR のマージはユーザーが行う
- 認証の判定は `internal/api/auth.go` の `authenticate` ミドルウェア1か所で行う。ログイン不要は `/api/` 以外（画面・静的ファイル）、`/api/i18n/{lang}`、`POST /api/auth/login` だけ（`isPublic`）。管理者専用（`adminOnly`）と初回のパスワード変更前に許す API（`allowedBeforeChange`）も同じ場所で判定する。
  ハンドラごとに認証を書かない。新しい API を足したら auth_test.go の未ログイン 401 の確認に入れる
- 操作ログに残す操作は仕様の一覧どおり。**経路印加の操作は記録しない**（`TestInjectNotAudited`）。操作の種類は `ui.audit.op.*`、失敗理由は `ui.audit.why.*` のメッセージID
- 開始者・中止者（`store.Actor`: user・name・ip・via）は meta.json に omitempty で持つ。無い古い結果も表示できるようにしておく
- Web画面のデザイン: 落ち着いた業務ツール。ページ #edf0f3、文字 #1c2633、IPv4/全体 #1e5aa8、IPv6 #0e8173、警告 #a86a12、エラー #b42318。フォントは `<html lang>` に合わせる（英語は欧文優先、日本語は日本語システムフォント。`:lang()` で切り替え）、数字は等幅。目立たせるのは実行画面の累積グラフだけ

## ハマりどころ

- 設計書の例のアドレス 192.0.2.0/30 は、環境によっては既存ネットワークと衝突する（開発環境の上流がそうだった）。fakedut は `-net-a` で変えられる
- 単一キューのインターフェース（lo など）で、同じキューに AF_XDP の送信と受信を両方結び付けると EBUSY になる（実運用はポートA・Bが別NICなので問題ない）
- F-20 からツールがポートのアドレス・VLAN を設定する（以前は設定せず確認だけ）。ポートの他のアドレスは IPv6 リンクローカル以外すべて外す。ルーティングテーブルは触らない。
  デフォルトルート・Web の待ち受けアドレスがあるポート、ループバック、bond/bridge のメンバー、自分が作っていない VLAN の親は起動時にエラー（管理用ポートを守るため。テストで緩めない）。
  この拒否を実際に確かめるときは、検証機の経路表に触れないように `ip netns add` した名前空間の中の veth で行う。networkd の判定はインターフェース番号で見るので、名前空間の中では「systemd-networkd が管理」の警告が誤って出ることがある
- fakedut・setup.sh の veth は起動のたびに作り直されるので、テスタ側のアドレスは試験・印加の開始時（Acquire）に ports.json から設定し直される
- veth で VLAN を使うとき、送信側の tx-vlan-offload が有効だとタグはフレームではなく skb のメタデータで相手に渡り、相手の XDP からタグが見えない。
  fakedut は DUT 側の veth の tx-vlan-offload を止め（`netcfg.DisableTxVLANOffload`）、プローブはタグをフレームに書いて dutA から送る。setup.sh は `ethtool -K dutA txvlan off`
- VLAN のプローブは AF_XDP では物理インターフェースでタグ付きのフレーム、AF_PACKET では VLAN サブインターフェース（`probe.Options.VLANIfname`）。ポートAの rx-vlan-offload は止めたまま戻さない
- 試験設定の JSON にある古い `port_a.ipv4` などは `DropLegacy` で読み捨てる（`port_a` は `LegacyAddrs`、`port_b` の ipv4/ipv6 は `LegacyIPv4/6`）。結果の詳細画面は `meta.ports` が無ければ古い試験設定のアドレスを表示する
- 検証機で `sudo pkill -f "<パターン>"` を ssh 越しに実行すると、パターンが ssh で実行中の bash のコマンド行にも一致してその接続ごと殺す。`[r]outevolley` のように括弧で一致を避ける
- `TestInjectEstablishTimeout` は並列で重いときにまれに落ちる（以前からのタイミングの問題。単独で再実行すると通る）
- 起動時に既に別のXDPプログラムが付いていると装着に失敗する（`ip link set dev X xdp off`）。RouteVolley のXDPは BPF link なのでプロセス終了で自動的に外れる
- `POST /api/tests` は本文が空・`{}`・`null` なら現在の設定で開始。検証を通った設定だけを「現在の設定」として保存する
- 送信遅延の判定は周期の1%（最低1ms）の許容あり（docs/development.md の差分表参照）
- cilium/ebpf の asm は macOS 上では Linux のヘルパー呼び出し（FnRedirectMap など）を Marshal できない。XDPプログラムのテストは Linux（root）でしか動かない
- XDPプログラムの「ソケットが無いときの動作」は引数。本番は XDP_PASS、テストは XDP_DROP にして、振り分けに到達したかを見分ける
- go.mod は go 1.25（cilium/ebpf v0.22 の要件）。Ubuntu 24.04 の apt の Go は古い
- Web のビルド: TypeScript 7（ネイティブ版）は型検査のみ（`noEmit`、`moduleResolution: bundler`）、出力は esbuild。`web/dist/app.js` は minify されているので差分は読めない（変更の確認は `web/src` で）
- `npm ci` で esbuild の postinstall が allowScripts 未承認と警告されるが、プラットフォーム別のバイナリは optionalDependencies で入るのでビルドはできる
- **fakedut・testenv の veth は設計書の例と同じアドレス（192.0.2.1/30 など）を使う。** 実機ポートにも同じアドレスがあると、ARP・ping・BGP が veth 側に行き、実機に届いたように見えてしまう（2026-12-11 に実際に起きた）。
  実機で確認するときは veth が無いこと（`ip -br link | grep rv`）を先に確かめる。応答時間が 0.01ms 台なら veth
- ixgbe は XDP プログラムを装着するとリンクをリセットする（1GbE で約4秒）。ゼロコピー送信には送信専用ポートにも XDP プログラムが要り、
  そのキューの受信バッファも UMEM から取られる（PR #11。docs/development.md の差分表「ポートBのXDP」）
- 試験用プレフィックスの範囲に DUT 自身のアドレスがあると、そのプレフィックスは毎回未到達になり、事前チェックでも検出できない（2026-12-11 の実機DUT。ツールの問題ではない）
- FRR（8.4.4）相手の試験では、最初の到達がほぼ 500ms か 1000ms ちょうどに揃う（fakedut ではそうならない）。FRR が経路をまとめて FIB に入れるためと思われるが原因は未確認。ツールの不具合と決めつけない
- `routevolley run` の終了メッセージは終了理由ごとに出し分ける（`endError`、PR #3）。終了コードは全到達で0、それ以外は1
- 多言語対応より前の結果（meta.json・events.log が日本語のテキストのみで `*_msg` や events.jsonl が無い）は、画面ではそのまま表示する。`*_msg` が無いときにテキストへ戻る処理を消さない
- WebSocket の `event` は文字列ではなくオブジェクト（`engine.Event`: `at`、`t0_ns`、`msg`、`line`）。CLI の表示は `Event.Text(lang)`
- WebSocket は `websocket.Accept` の既定で別オリジンを拒否する。リバースプロキシ等でホスト名が変わる構成を足すときは `OriginPatterns` が必要になる
- i18n のテストは、既知の接頭辞（`state.`、`err.`、`ui.` など）で始まる `a.b` 形の文字列リテラルをメッセージIDとみなす。新しい接頭辞（例: `inject.`）を作ると `inject.json` のようなファイル名までIDと誤認されるので、既存の接頭辞の下に置く（経路印加は `state.inject.*`、`ui.inj.*`、`cli.inject.*`）
- BGPのハンドシェイク（OPEN待ち）は context.AfterFunc で接続の期限を切って中断する。これが無いと、TCPは受け付けるが OPEN を返さない相手で停止が最長60秒待たされる
- macOS では一般ユーザーが179番ポートで待ち受けできない。経路印加の running 状態を画面で確かめるには検証機（fakedut）を使う。エンジンのテストは `injectHooks` で相手のポートを差し替えている
- golang.org/x/crypto は v0.55.0 に固定（以降は go 1.26 を要求する。go.mod の go 1.25 を保つため）。x/term は v0.45.0
- argon2id は重い（パスワード m=64MiB, t=3, p=4）。同時計算は2つまで。テストは各パッケージの TestMain でパラメータを下げている（消すとテストが極端に遅くなる）
- セッションの Cookie の Secure は HTTPS のときだけ付ける（ループバックの HTTP で Secure を付けると Safari が Cookie を送らない）
- Cookie で認証した POST/PUT/DELETE は Origin ヘッダがこのサイトと一致しないと（無い場合も）403。スクリプトからは Cookie ではなく API トークン（`Authorization: Bearer`）を使う。
  Bearer のときは Origin を見ない
- セッションはメモリ上だけ（serve を再起動すると全員ログアウト）。無効化はアカウントの epoch で行い、WebSocket はセッションが切れると close コード 4001 で閉じる（画面はログインへ戻る）
- Web画面の定期取得（状態の確認など）は `X-RV-Background` を付け、無操作タイムアウトを延ばさない。`X-RV-Client: web` は認証なし（`auth.disabled`）のときの web/api の区別用
- users.json と操作ログは CLI（`user`・`run`）と serve が同時に書くので flock で排他する。serve は users.json の mtime・サイズが変わったら読み直す
- i18n のテストのため、メッセージIDは文字列リテラルで書く（`"ui.role." + role` のような組み立ては不可。`roleMsg()`、`VIAS` のようなリテラルの対応表にする）
