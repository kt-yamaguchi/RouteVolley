import { api, connectWS, Block, Curve, LivePoint, Meta, Metrics, Progress, Status, Summary, TestConfig, WsMessage } from "./api.js";
import { fmtInt, fmtSec, LineChart, Series } from "./chart.js";

// ---- helpers ---------------------------------------------------------------

let view = document.getElementById("view")!;
const C_ALL = "#1e5aa8", C_V4 = "#1e5aa8", C_V6 = "#0e8173";
const PALETTE = ["#1e5aa8", "#0e8173", "#a86a12", "#7a3e9d", "#b42318", "#3b6e2a", "#5d6b7a", "#c0569a"];

function esc(v: unknown): string {
  return String(v ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]!));
}
function $(sel: string, root: ParentNode = view): HTMLElement { return root.querySelector(sel) as HTMLElement; }
function $$(sel: string, root: ParentNode = view): HTMLElement[] { return Array.from(root.querySelectorAll(sel)); }

let toastTimer = 0;
function toast(msg: string, err = false) {
  const t = document.getElementById("toast")!;
  t.textContent = msg;
  t.className = "show" + (err ? " err" : "");
  clearTimeout(toastTimer);
  toastTimer = window.setTimeout(() => (t.className = ""), err ? 6000 : 2600);
}
async function guard<T>(p: Promise<T>): Promise<T | undefined> {
  try { return await p; } catch (e) { toast((e as Error).message, true); return undefined; }
}

const STATE_LABEL: Record<string, string> = {
  idle: "待機", preparing: "準備", bgp_wait: "BGP確立待ち", precheck: "事前チェック", measuring: "計測中", finishing: "後処理",
};
const STATES = ["idle", "preparing", "bgp_wait", "precheck", "measuring", "finishing"];
const END_LABEL: Record<string, [string, string]> = {
  all_reached: ["全到達", "ok"], timeout: ["タイムアウト", "warn"], aborted: ["中止", "warn"],
  session_down: ["セッション断", "err"], precheck_failed: ["事前チェックNG", "err"], error: ["エラー", "err"],
};
function endTag(r: string): string {
  const [l, c] = END_LABEL[r] ?? [r || "—", ""];
  return `<span class="tag ${c}">${esc(l)}</span>`;
}
function ms(v: number | null | undefined): string {
  if (v === null || v === undefined) return "—";
  return v >= 1000 ? (v / 1000).toFixed(3) + " 秒" : v.toFixed(1) + " ms";
}
function pct(a: number, b: number): string { return b > 0 ? ((100 * a) / b).toFixed(2) + "%" : "—"; }
function dt(s?: string): string {
  if (!s) return "—";
  const d = new Date(s);
  return d.toLocaleString("ja-JP", { year: "numeric", month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit", second: "2-digit" });
}

// ---- live state shared by views ---------------------------------------------

let status: Status | null = null;
let live: LivePoint[] = [];
let events: string[] = [];
const listeners = new Set<() => void>();
function notify() { listeners.forEach((f) => f()); }

function updateNav() {
  const pill = document.getElementById("nav-state")!;
  const st = status?.progress.state ?? "";
  pill.textContent = STATE_LABEL[st] ?? "接続中…";
  pill.className = "state-pill " + (st === "idle" ? "idle" : st ? "busy" : "");
  document.getElementById("nav-version")!.textContent = status ? `v${status.version}` : "";
}

function onWS(m: WsMessage) {
  switch (m.type) {
    case "status":
      status = m.data; live = m.data.live ?? [];
      break;
    case "progress": {
      if (!status) return;
      const prev = status.progress;
      if (m.data.test_id && m.data.test_id !== prev.test_id) { live = []; events = []; }
      status.progress = m.data;
      if (m.data.state === "measuring" && m.data.elapsed_ms > 0) {
        const last = live[live.length - 1];
        if (!last || last.ms !== m.data.elapsed_ms) live.push({ ms: m.data.elapsed_ms, reached: m.data.reached, v4: m.data.reached_v4, v6: m.data.reached_v6 });
      }
      break;
    }
    case "event":
      events.push(m.data); if (events.length > 500) events.shift();
      break;
    case "done": {
      const [l] = END_LABEL[m.data.end_reason] ?? [m.data.end_reason];
      toast(`試験 ${m.data.id} が終了しました（${l}）`, m.data.end_reason !== "all_reached");
      api.status().then((s) => { status = s; notify(); });
      break;
    }
  }
  updateNav();
  notify();
}

// ---- router -------------------------------------------------------------------

type Cleanup = (() => void) | void;
let cleanup: Cleanup;

async function route() {
  if (cleanup) cleanup();
  cleanup = undefined;
  listeners.clear();
  const h = location.hash.replace(/^#/, "") || "/";
  const [path, query] = h.split("?");
  const params = new URLSearchParams(query ?? "");
  const nav = path.startsWith("/config") ? "config" : path.startsWith("/run") ? "run" : path.startsWith("/results") || path.startsWith("/compare") ? "results" : "dashboard";
  $$("[data-nav]", document).forEach((a) => a.classList.toggle("active", a.dataset.nav === nav));
  // a fresh element per page drops the previous page's event listeners
  const fresh = view.cloneNode(false) as HTMLElement;
  view.replaceWith(fresh);
  view = fresh;
  let m: RegExpMatchArray | null;
  if (path === "/" || path === "") cleanup = await dashboard();
  else if (path === "/config") cleanup = await configView();
  else if (path === "/run") cleanup = await runView();
  else if (path === "/results") cleanup = await resultsView();
  else if ((m = path.match(/^\/results\/([\d-]+)$/))) cleanup = await detailView(m[1]);
  else if (path === "/compare") cleanup = await compareView((params.get("ids") ?? "").split(",").filter(Boolean));
  else view.innerHTML = `<div class="panel empty">ページが見つかりません。<a href="#/">ダッシュボードへ</a></div>`;
  view.focus();
}

// ---- dashboard ------------------------------------------------------------------

async function dashboard(): Promise<Cleanup> {
  view.innerHTML = `
    <div class="page-head"><div><h1>ダッシュボード</h1><p class="muted">テスタの状態と直近の試験結果</p></div>
      <div class="actions"><a href="#/run"><button class="primary">試験実行へ</button></a></div></div>
    <div class="grid two">
      <section class="panel" id="d-state"></section>
      <section class="panel" id="d-ports"></section>
    </div>
    <section class="panel" id="d-sessions"></section>
    <section class="panel" id="d-last"></section>`;
  const render = () => {
    if (!status) return;
    const p = status.progress;
    $("#d-state").innerHTML = `<h2>現在の状態</h2>
      <div class="figs"><div class="fig big"><div class="v">${esc(STATE_LABEL[p.state] ?? p.state)}</div><div class="k">${esc(p.message ?? "")}</div></div></div>
      ${p.test_id && p.state !== "idle" ? `<p class="small">試験 ${esc(p.test_id)} を実行中。<a href="#/run">進捗を見る</a></p>` : ""}`;
    $("#d-ports").innerHTML = `<h2>ポート</h2><table><tr><th>ポート</th><th>インターフェース</th><th>リンク</th><th>速度</th><th>MAC</th></tr>
      ${status.ports.map((x) => `<tr><td>${x.name}</td><td>${esc(x.ifname)}</td><td>${!x.exists ? '<span class="tag err">存在しない</span>' : x.oper === "up" ? '<span class="tag ok">up</span>' : `<span class="tag warn">${esc(x.oper)}</span>`}</td><td>${esc(x.speed || "—")}</td><td class="small">${esc(x.mac)}</td></tr>`).join("")}</table>`;
    const ss = p.sessions ?? [];
    $("#d-sessions").innerHTML = `<h2>BGPセッション</h2>${ss.length === 0 ? `<p class="muted">セッションは試験の開始時に確立し、終了時に閉じます。</p>` :
      `<table><tr><th>ピア</th><th>アドレスファミリ</th><th>状態</th><th>詳細</th></tr>${ss.map((s) => `<tr><td>${esc(s.peer)}</td><td>${esc(s.families.join(", "))}</td><td>${sessTag(s.state)}</td><td class="small">${esc(s.detail ?? "")}</td></tr>`).join("")}</table>`}`;
    const l = status.last_result;
    $("#d-last").innerHTML = `<h2>直近の試験結果</h2>${!l ? `<p class="muted">まだ試験結果がありません。<a href="#/config">試験設定</a>を確認して、試験を実行してください。</p>` :
      `<p><a href="#/results/${esc(l.id)}">${esc(l.id)}</a> ${endTag(l.end_reason)} <span class="muted small">${dt(l.started_at)}</span></p>${metricFigs(l.metrics)}`}`;
  };
  listeners.add(render);
  render();
}

function sessTag(s: string): string {
  const m: Record<string, string> = { established: "ok", connecting: "warn", down: "err" };
  const l: Record<string, string> = { established: "Established", connecting: "接続中", down: "切断" };
  return `<span class="tag ${m[s] ?? ""}">${esc(l[s] ?? s)}</span>`;
}

function metricFigs(m: Metrics): string {
  return `<div class="figs">
    <div class="fig"><div class="v">${ms(m.p100_ms)}</div><div class="k">収束時間（100%到達）</div></div>
    <div class="fig"><div class="v">${ms(m.p50_ms)}</div><div class="k">50%到達</div></div>
    <div class="fig"><div class="v">${ms(m.p99_ms)}</div><div class="k">99%到達</div></div>
    <div class="fig"><div class="v">${fmtInt(m.reached)} / ${fmtInt(m.total)}</div><div class="k">到達済み（${pct(m.reached, m.total)}）</div></div></div>`;
}

// ---- config --------------------------------------------------------------------

function blockRow(b: Block, i: number): string {
  return `<tr data-i="${i}">
    <td><input name="start" value="${esc(b.start)}" aria-label="開始プレフィックス" placeholder="10.100.0.0/24"></td>
    <td><input name="step" value="${esc(b.step)}" aria-label="増分" placeholder="0.0.1.0"></td>
    <td><input name="count" type="number" min="1" max="2000000" value="${b.count}" aria-label="経路数"></td>
    <td><input name="as_path" value="${esc(b.as_path ?? "")}" aria-label="AS_PATH" placeholder="自AS"></td>
    <td><select name="origin" aria-label="ORIGIN">${["igp", "egp", "incomplete"].map((o) => `<option ${(b.origin || "igp") === o ? "selected" : ""}>${o}</option>`).join("")}</select></td>
    <td><input name="med" type="number" min="0" value="${b.med ?? ""}" aria-label="MED" placeholder="なし"></td>
    <td><input name="communities" value="${esc(b.communities ?? "")}" aria-label="COMMUNITY" placeholder="65001:100"></td>
    <td><input name="next_hop" value="${esc(b.next_hop ?? "")}" aria-label="NEXT_HOP" placeholder="ポートA"></td>
    <td><button type="button" class="danger" data-del="${i}" aria-label="経路ブロック${i + 1}を削除">削除</button></td></tr>`;
}

function configForm(c: TestConfig): string {
  const f = (label: string, name: string, val: unknown, attrs = "", hint = "") =>
    `<label class="f">${label}<input name="${name}" value="${esc(val)}" ${attrs}>${hint ? `<span class="hint">${hint}</span>` : ""}</label>`;
  const chk = (label: string, name: string, v: boolean) => `<label class="f check"><input type="checkbox" name="${name}" ${v ? "checked" : ""}>${label}</label>`;
  const sel = (label: string, name: string, v: string, opts: [string, string][]) =>
    `<label class="f">${label}<select name="${name}">${opts.map(([o, l]) => `<option value="${o}" ${o === v ? "selected" : ""}>${l}</option>`).join("")}</select></label>`;
  return `
  <fieldset><legend>ポートA（BGPと受信）</legend><div class="fields">
    ${f("IPv4アドレス/長", "port_a.ipv4", c.port_a.ipv4, 'placeholder="192.0.2.1/30"')}
    ${f("IPv6アドレス/長", "port_a.ipv6", c.port_a.ipv6, 'placeholder="2001:db8:a::1/64"')}
  </div><p class="hint">インターフェースへのアドレス設定は事前に行ってください（ツールは設定済みかを確認します）。</p></fieldset>
  <fieldset><legend>ポートB（送信）</legend><div class="fields">
    ${f("IPv4アドレス/長", "port_b.ipv4", c.port_b.ipv4, 'placeholder="198.51.100.1/30"')}
    ${f("IPv6アドレス/長", "port_b.ipv6", c.port_b.ipv6, 'placeholder="2001:db8:b::1/64"')}
    ${f("DUT側ゲートウェイ（IPv4）", "port_b.gateway4", c.port_b.gateway4, 'placeholder="198.51.100.2"')}
    ${f("DUT側ゲートウェイ（IPv6）", "port_b.gateway6", c.port_b.gateway6, 'placeholder="2001:db8:b::2"')}
  </div></fieldset>
  <fieldset><legend>BGP</legend><div class="fields">
    ${f("自AS番号", "bgp.local_as", c.bgp.local_as, 'type="number" min="1"')}
    ${f("DUTのAS番号", "bgp.peer_as", c.bgp.peer_as, 'type="number" min="1"')}
    ${f("ピアアドレス（IPv4）", "bgp.peer4", c.bgp.peer4, 'placeholder="192.0.2.2"')}
    ${f("ピアアドレス（IPv6）", "bgp.peer6", c.bgp.peer6, 'placeholder="2001:db8:a::2"')}
    ${f("ルータID", "bgp.router_id", c.bgp.router_id, 'placeholder="192.0.2.1"')}
    ${sel("接続方式", "bgp.mode", c.bgp.mode, [["active", "能動（テスタから接続）"], ["passive", "受動（DUTからの接続を待つ）"]])}
    ${f("Hold Time（秒）", "bgp.hold_time", c.bgp.hold_time, 'type="number" min="0"')}
    ${f("Keepalive（秒）", "bgp.keepalive", c.bgp.keepalive, 'type="number" min="1"')}
    ${sel("Extended Message", "bgp.extended_message", c.bgp.extended_message, [["auto", "自動（DUTが対応していれば使う）"], ["on", "必須"], ["off", "使わない"]])}
  </div>${chk("IPv4とIPv6を1つのセッションで送る", "bgp.combined", c.bgp.combined)}</fieldset>
  <fieldset><legend>経路ブロック</legend>
    <div style="overflow-x:auto"><table class="blocks"><thead><tr><th>開始プレフィックス</th><th>増分</th><th>経路数</th><th>AS_PATH</th><th>ORIGIN</th><th>MED</th><th>COMMUNITY</th><th>NEXT_HOP</th><th></th></tr></thead>
    <tbody id="blocks">${(c.blocks ?? []).map(blockRow).join("")}</tbody></table></div>
    <div class="actions" style="margin-top:.6rem"><button type="button" id="add-v4">IPv4ブロックを追加</button><button type="button" id="add-v6">IPv6ブロックを追加</button>
    <span class="hint" id="route-total"></span></div>
    <p class="hint">増分はプレフィックス長に合わせます（/24なら 0.0.1.0、/48なら 0:0:1::）。合計は最大200万経路です。AS_PATHは空白区切り、COMMUNITYは「AS:値」を空白区切りで指定します。</p>
  </fieldset>
  <fieldset><legend>プローブと試験</legend><div class="fields">
    ${f("送信周期（ms）", "probe.period_ms", c.probe.period_ms, 'type="number" disabled', "初版は1000msのみ")}
    ${f("UDP宛先ポート", "probe.dst_port", c.probe.dst_port, 'type="number" min="1" max="65535"')}
    ${f("UDP送信元ポート", "probe.src_port", c.probe.src_port, 'type="number" min="1" max="65535"')}
    ${f("タイムアウト（秒）", "test.timeout_sec", c.test.timeout_sec, 'type="number" min="1"')}
    ${f("取り消し後の待ち時間（秒）", "test.cooldown_sec", c.test.cooldown_sec, 'type="number" min="0"')}
  </div>
  <div class="actions" style="margin-top:.6rem">${chk("事前チェックを行う", "test.precheck", c.test.precheck)}${chk("終了後に経路を取り消す", "test.withdraw", c.test.withdraw)}</div>
  <label class="f" style="margin-top:.6rem">メモ（結果一覧に表示）<input name="note" value="${esc(c.note ?? "")}" placeholder="例: MX204 / Junos 23.4 / フルルート"></label>
  </fieldset>`;
}

function readForm(root: HTMLElement, base: TestConfig): TestConfig {
  const c: TestConfig = JSON.parse(JSON.stringify(base));
  for (const el of $$("input[name], select[name]", root)) {
    const inp = el as HTMLInputElement;
    if (inp.closest("#blocks")) continue;
    const path = inp.name.split(".");
    let o: any = c;
    for (let i = 0; i < path.length - 1; i++) o = o[path[i]];
    const k = path[path.length - 1];
    if (inp.type === "checkbox") o[k] = inp.checked;
    else if (inp.type === "number") o[k] = inp.value === "" ? 0 : Number(inp.value);
    else o[k] = inp.value.trim();
  }
  c.blocks = $$("#blocks tr", root).map((tr) => {
    const v = (n: string) => (tr.querySelector(`[name=${n}]`) as HTMLInputElement).value.trim();
    const b: Block = { start: v("start"), step: v("step"), count: Number(v("count") || 0) };
    if (v("as_path")) b.as_path = v("as_path");
    if (v("origin") && v("origin") !== "igp") b.origin = v("origin");
    if (v("med") !== "") b.med = Number(v("med"));
    if (v("communities")) b.communities = v("communities");
    if (v("next_hop")) b.next_hop = v("next_hop");
    return b;
  });
  return c;
}

async function configView(): Promise<Cleanup> {
  let cfg = await guard(api.config());
  if (!cfg) return;
  const profiles = (await guard(api.profiles())) ?? [];
  view.innerHTML = `
    <div class="page-head"><div><h1>試験設定</h1><p class="muted">保存した設定は「試験実行」でそのまま使われます。</p></div>
      <div class="actions">
        <select id="prof" aria-label="プロファイル"><option value="">プロファイルを選択…</option>${profiles.map((p) => `<option>${esc(p)}</option>`).join("")}</select>
        <button id="prof-load">読み込む</button><button id="prof-save">名前を付けて保存</button><button id="prof-del" class="danger">プロファイルを削除</button>
      </div></div>
    <div id="cfg-msg"></div>
    <form id="cfg" novalidate></form>
    <div class="actions"><button class="primary" id="save">設定を保存</button><button id="reset">初期値に戻す</button><a href="#/run"><button type="button">試験実行へ</button></a></div>`;
  cfg.blocks = cfg.blocks ?? [];
  const form = $("#cfg") as HTMLFormElement;
  const draw = (c: TestConfig) => { form.innerHTML = configForm(c); total(); };
  const total = () => {
    const n = $$("#blocks [name=count]").reduce((a, el) => a + Number((el as HTMLInputElement).value || 0), 0);
    $("#route-total").textContent = `合計 ${fmtInt(n)} 経路`;
    $("#route-total").style.color = n > 2000000 ? "var(--red)" : "";
  };
  const showValidation = (ok: boolean, err?: string, routes?: number) => {
    $("#cfg-msg").innerHTML = ok ? `<div class="notice ok">設定は有効です（${fmtInt(routes ?? 0)} 経路）。</div>` : `<div class="notice err">${esc(err)}</div>`;
  };
  draw(cfg);
  form.addEventListener("input", (e) => { if ((e.target as HTMLElement).closest("#blocks")) total(); });
  form.addEventListener("click", (e) => {
    const t = e.target as HTMLElement;
    if (t.dataset.del !== undefined) {
      cfg = readForm(form, cfg!);
      cfg.blocks.splice(Number(t.dataset.del), 1);
      draw(cfg);
    } else if (t.id === "add-v4" || t.id === "add-v6") {
      cfg = readForm(form, cfg!);
      cfg.blocks.push(t.id === "add-v4" ? { start: "10.200.0.0/24", step: "0.0.1.0", count: 10000 } : { start: "2001:db8:200::/48", step: "0:0:1::", count: 10000 });
      draw(cfg);
    }
  });
  $("#save").onclick = async () => {
    cfg = readForm(form, cfg!);
    const r = await guard(api.saveConfig(cfg));
    if (r) { showValidation(r.ok, r.error, r.routes); toast(r.ok ? "設定を保存しました" : "保存しました（未解決のエラーがあります）", !r.ok); }
  };
  $("#reset").onclick = async () => {
    const d = await guard(api.defaultConfig());
    if (d) { cfg = d; draw(cfg); $("#cfg-msg").innerHTML = `<div class="notice">初期値を表示しています。「設定を保存」で確定します。</div>`; }
  };
  $("#prof-load").onclick = async () => {
    const n = ($("#prof") as HTMLSelectElement).value;
    if (!n) return toast("読み込むプロファイルを選んでください", true);
    const p = await guard(api.profile(n));
    if (p) { cfg = p; draw(cfg); toast(`プロファイル「${n}」を読み込みました。「設定を保存」で確定します`); }
  };
  $("#prof-save").onclick = async () => {
    const n = prompt("プロファイル名", ($("#prof") as HTMLSelectElement).value || "");
    if (!n) return;
    cfg = readForm(form, cfg!);
    if (await guard(api.saveProfile(n, cfg))) { toast(`プロファイル「${n}」を保存しました`); route(); }
  };
  $("#prof-del").onclick = async () => {
    const n = ($("#prof") as HTMLSelectElement).value;
    if (!n) return toast("削除するプロファイルを選んでください", true);
    if (!confirm(`プロファイル「${n}」を削除します。よろしいですか？`)) return;
    try { await api.deleteProfile(n); toast(`プロファイル「${n}」を削除しました`); route(); } catch (e) { toast((e as Error).message, true); }
  };
  const v = await guard(api.validate(cfg));
  if (v && !v.ok) showValidation(false, v.error);
}

// ---- run -------------------------------------------------------------------------

async function runView(): Promise<Cleanup> {
  const cfg = await guard(api.config());
  view.innerHTML = `
    <div class="page-head"><div><h1>試験実行</h1><p class="muted" id="run-sub"></p></div>
      <div class="actions"><button class="primary" id="start">試験を開始</button><button class="danger solid" id="stop">中止</button></div></div>
    <ol class="steps" id="steps">${STATES.map((s) => `<li data-s="${s}">${STATE_LABEL[s]}</li>`).join("")}</ol>
    <div id="run-msg"></div>
    <section class="panel">
      <div class="figs" id="run-figs"></div>
      <div class="bar" style="margin:.8rem 0 1rem" aria-hidden="true"><div id="run-bar" style="width:0"></div></div>
      <div id="run-chart"></div>
      <div class="legend" id="run-legend"></div>
    </section>
    <div class="grid two">
      <section class="panel"><h2>BGPセッション</h2><div id="run-sess"></div></section>
      <section class="panel"><h2>プローブ</h2><div id="run-probe"></div></section>
    </div>
    <section class="panel"><h2>イベント</h2><pre class="log" id="run-log"></pre></section>`;
  if (cfg) {
    const n = (cfg.blocks ?? []).reduce((a, b) => a + (b.count || 0), 0);
    $("#run-sub").textContent = `現在の設定: ${fmtInt(n)} 経路、ピア ${[cfg.bgp.peer4, cfg.bgp.peer6].filter(Boolean).join(" / ")}（AS${cfg.bgp.peer_as}）、タイムアウト ${cfg.test.timeout_sec} 秒`;
  }
  const chart = new LineChart($("#run-chart"));
  if (status?.progress.test_id) {
    const t = await api.events(status.progress.test_id).catch(() => "");
    if (t && events.length === 0) events = t.trim().split("\n");
  }
  $("#start").onclick = async () => {
    const r = await guard(api.start());
    if (r) { live = []; events = []; toast(`試験 ${r.id} を開始しました`); }
  };
  $("#stop").onclick = async () => {
    if (!confirm("実行中の試験を中止します。よろしいですか？")) return;
    if (await guard(api.stop())) toast("中止を要求しました");
  };
  const render = () => {
    if (!status) return;
    const p: Progress = status.progress;
    const idle = p.state === "idle";
    ($("#start") as HTMLButtonElement).disabled = !idle;
    ($("#stop") as HTMLButtonElement).disabled = idle;
    const cur = STATES.indexOf(p.state);
    $$("#steps li").forEach((li, i) => {
      li.className = idle ? "" : i < cur ? "done" : i === cur ? "now" : "";
    });
    const msgs: string[] = [];
    if (p.error) msgs.push(`<div class="notice err">${esc(p.error)}</div>`);
    if (p.precheck && p.precheck.hits > 0) msgs.push(`<div class="notice err">事前チェックで ${fmtInt(p.precheck.hits)} 件のプレフィックスにプローブが届きました（例: ${esc((p.precheck.samples ?? []).join(", "))}）。</div>`);
    if (!idle && p.message) msgs.push(`<div class="notice">${esc(p.message)}</div>`);
    if (idle && p.test_id) msgs.push(`<div class="notice ok">直前の試験: <a href="#/results/${esc(p.test_id)}">${esc(p.test_id)} の結果を見る</a></div>`);
    $("#run-msg").innerHTML = msgs.join("");
    const el = p.elapsed_ms;
    $("#run-figs").innerHTML = `
      <div class="fig big"><div class="v">${pct(p.reached, p.total)}</div><div class="k">到達済み ${fmtInt(p.reached)} / ${fmtInt(p.total)}</div></div>
      <div class="fig"><div class="v">${el > 0 ? fmtSec(el) : "—"}</div><div class="k">T0からの経過（タイムアウト ${p.timeout_sec || "—"} 秒）</div></div>
      ${p.total_v4 ? `<div class="fig"><div class="v">${pct(p.reached_v4, p.total_v4)}</div><div class="k">IPv4 ${fmtInt(p.reached_v4)} / ${fmtInt(p.total_v4)}</div></div>` : ""}
      ${p.total_v6 ? `<div class="fig"><div class="v">${pct(p.reached_v6, p.total_v6)}</div><div class="k">IPv6 ${fmtInt(p.reached_v6)} / ${fmtInt(p.total_v6)}</div></div>` : ""}
      ${p.cooldown_left ? `<div class="fig"><div class="v">${p.cooldown_left} 秒</div><div class="k">次の試験までの待ち時間</div></div>` : ""}`;
    ($("#run-bar") as HTMLElement).style.width = p.total ? (100 * p.reached) / p.total + "%" : "0";
    const xs = [0, ...live.map((l) => l.ms)];
    const series: Series[] = [];
    if (p.total_v4 && p.total_v6) {
      series.push({ name: "IPv4", color: C_V4, xs, ys: [0, ...live.map((l) => l.v4)], total: p.total_v4 });
      series.push({ name: "IPv6", color: C_V6, xs, ys: [0, ...live.map((l) => l.v6)], total: p.total_v6 });
    } else {
      series.push({ name: "全体", color: C_ALL, xs, ys: [0, ...live.map((l) => l.reached)], total: p.total });
    }
    chart.set(live.length ? series : [], { ratio: true, emptyText: idle ? "試験を開始すると、到達状況がここに1秒ごとに描かれます" : "T0を待っています" });
    $("#run-legend").innerHTML = series.map((s) => `<span style="--c:${s.color}">${s.name}</span>`).join("");
    const ss = p.sessions ?? [];
    $("#run-sess").innerHTML = ss.length === 0 ? `<p class="muted">試験開始後に表示します。</p>` :
      `<table><tr><th>ピア</th><th>状態</th><th class="num">UPDATE送信完了</th><th class="num">DUTからのUPDATE</th></tr>${ss.map((s) => `<tr><td>${esc(s.peer)}<div class="small muted">${esc(s.families.join(", "))}</div></td><td>${sessTag(s.state)}<div class="small muted">${esc(s.detail ?? "")}</div></td><td class="num">${ms(s.update_done_ms)}</td><td class="num">${fmtInt(s.rx_updates)}</td></tr>`).join("")}</table>`;
    $("#run-probe").innerHTML = `<table class="kv">
      <tr><th>送信</th><td class="num">${fmtInt(p.tx_probes)}</td></tr>
      <tr><th>受信</th><td class="num">${fmtInt(p.rx_probes)}</td></tr>
      <tr><th>破棄（他の試験・不正）</th><td class="num">${fmtInt(p.discarded)}</td></tr>
      <tr><th>受信側の取りこぼし</th><td class="num">${p.drops ? `<span class="tag err">${fmtInt(p.drops)}</span>` : "0"}</td></tr>
      <tr><th>送信が遅れた周期</th><td class="num">${p.late_periods ? `<span class="tag warn">${fmtInt(p.late_periods)}</span>` : "0"}</td></tr></table>`;
    const log = $("#run-log");
    const atBottom = log.scrollTop + log.clientHeight >= log.scrollHeight - 4;
    log.textContent = events.slice(-200).join("\n") || "（イベントはまだありません）";
    if (atBottom) log.scrollTop = log.scrollHeight;
  };
  listeners.add(render);
  render();
  return () => chart.destroy();
}

// ---- results ------------------------------------------------------------------------

async function resultsView(): Promise<Cleanup> {
  const list = (await guard(api.tests())) ?? [];
  view.innerHTML = `
    <div class="page-head"><div><h1>結果一覧・比較</h1><p class="muted">比較する試験にチェックを入れて「重ねて比較」を押します（最大8件）。</p></div>
      <div class="actions"><button class="primary" id="cmp" disabled>重ねて比較</button></div></div>
    <section class="panel">${list.length === 0 ? `<div class="empty">まだ試験結果がありません。<a href="#/run">試験を実行</a>すると、ここに一覧が表示されます。</div>` :
    `<div style="overflow-x:auto"><table><thead><tr><th></th><th>試験ID</th><th>開始日時</th><th>終了理由</th><th class="num">経路数</th><th class="num">到達率</th><th class="num">50%</th><th class="num">99%</th><th class="num">収束時間</th><th>メモ</th></tr></thead><tbody>
    ${list.map((s: Summary) => `<tr><td><input type="checkbox" data-id="${esc(s.id)}" aria-label="${esc(s.id)}を比較に含める"></td>
      <td><a href="#/results/${esc(s.id)}">${esc(s.id)}</a></td><td class="small">${dt(s.started_at)}</td><td>${endTag(s.end_reason)}</td>
      <td class="num">${fmtInt(s.metrics.total)}</td><td class="num">${pct(s.metrics.reached, s.metrics.total)}</td>
      <td class="num">${ms(s.metrics.p50_ms)}</td><td class="num">${ms(s.metrics.p99_ms)}</td><td class="num">${ms(s.metrics.p100_ms)}</td><td class="small">${esc(s.note ?? "")}</td></tr>`).join("")}
    </tbody></table></div>`}</section>`;
  const sel = () => $$("input[data-id]:checked").map((e) => e.dataset.id!);
  view.addEventListener("change", () => {
    const n = sel().length;
    ($("#cmp") as HTMLButtonElement).disabled = n < 1 || n > 8;
    $$("input[data-id]").forEach((e) => e.closest("tr")!.classList.toggle("sel", (e as HTMLInputElement).checked));
  });
  $("#cmp").onclick = () => { location.hash = "#/compare?ids=" + sel().join(","); };
}

function metricsTable(cols: { name: string; m: Metrics | undefined }[]): string {
  const rows: [string, (m: Metrics) => string][] = [
    ["計測対象", (m) => fmtInt(m.total)],
    ["到達済み", (m) => `${fmtInt(m.reached)}（${pct(m.reached, m.total)}）`],
    ["未到達", (m) => fmtInt(m.unreached)],
    ["最初の到達", (m) => ms(m.first_ms)],
    ["50%到達", (m) => ms(m.p50_ms)],
    ["90%到達", (m) => ms(m.p90_ms)],
    ["99%到達", (m) => ms(m.p99_ms)],
    ["100%到達（収束時間）", (m) => ms(m.p100_ms)],
  ];
  const cs = cols.filter((c) => c.m);
  return `<table><tr><th></th>${cs.map((c) => `<th class="num">${esc(c.name)}</th>`).join("")}</tr>
    ${rows.map(([l, f]) => `<tr><th>${l}</th>${cs.map((c) => `<td class="num">${f(c.m!)}</td>`).join("")}</tr>`).join("")}</table>`;
}

function curveSeries(c: Curve, label: string, color: string, split: boolean): Series[] {
  const xs = c.points.map((p) => p.ms);
  if (split && c.total_v4 && c.total_v6) {
    return [
      { name: `${label}IPv4`, color: C_V4, xs, ys: c.points.map((p) => p.v4), total: c.total_v4 },
      { name: `${label}IPv6`, color: C_V6, xs, ys: c.points.map((p) => p.v6), total: c.total_v6 },
    ];
  }
  return [{ name: label || "全体", color, xs, ys: c.points.map((p) => p.reached), total: c.total }];
}

async function detailView(id: string): Promise<Cleanup> {
  const m = await guard(api.test(id));
  if (!m) { view.innerHTML = `<div class="panel empty">試験 ${esc(id)} が見つかりません。<a href="#/results">結果一覧へ</a></div>`; return; }
  const curve = await api.curve(id).catch(() => null);
  const hasBoth = !!(m.metrics_v4 && m.metrics_v6);
  const c = m.config;
  view.innerHTML = `
    <div class="page-head"><div><h1>試験 ${esc(m.id)}</h1><p class="muted">${dt(m.started_at)} 開始　${endTag(m.end_reason)}${c.note ? `　${esc(c.note)}` : ""}</p></div>
      <div class="actions">
        <a href="/api/tests/${esc(id)}/export?format=csv"><button>累積曲線CSV</button></a>
        <a href="/api/tests/${esc(id)}/export?format=prefix_csv"><button ${m.has_arrivals ? "" : "disabled"}>プレフィックス別CSV</button></a>
        <a href="/api/tests/${esc(id)}/export?format=json"><button>JSON</button></a>
        <button class="danger" id="del">削除</button></div></div>
    ${m.end_detail ? `<div class="notice ${m.end_reason === "all_reached" ? "ok" : m.end_reason === "timeout" || m.end_reason === "aborted" ? "" : "err"}">${esc(m.end_detail)}</div>` : ""}
    ${(m.warnings ?? []).map((w) => `<div class="notice">${esc(w)}</div>`).join("")}
    <section class="panel">${metricFigs(m.metrics)}
      ${curve ? `<div style="margin-top:1rem" class="actions"><label class="f check"><input type="checkbox" id="ratio">縦軸を割合（%）で表示</label>
        ${hasBoth ? `<label class="f check"><input type="checkbox" id="split" checked>IPv4とIPv6を分けて表示</label>` : ""}</div>
        <div id="d-chart" class="tall"></div><div class="legend" id="d-legend"></div>` : `<p class="muted">この試験には累積曲線のデータがありません（計測前に終了しました）。</p>`}
    </section>
    <div class="grid two">
      <section class="panel"><h2>主要指標</h2>${metricsTable([{ name: "全体", m: m.metrics }, { name: "IPv4", m: m.metrics_v4 }, { name: "IPv6", m: m.metrics_v6 }])}</section>
      <section class="panel"><h2>BGP</h2>${(m.sessions ?? []).map((s) => `<table class="kv">
        <tr><th>ピア</th><td>${esc(s.peer)}（${esc(s.families.join(", "))}）</td></tr>
        <tr><th>UPDATE送信完了</th><td>${ms(s.update_done_ms)}</td></tr>
        <tr><th>広報経路・メッセージ</th><td>${fmtInt(s.prefixes)} 経路 / ${fmtInt(s.messages)} メッセージ / ${fmtInt(s.bytes)} バイト</td></tr>
        <tr><th>最大メッセージ長</th><td>${fmtInt(s.max_msg_len)}${s.extended_msg ? "（Extended Message）" : ""}</td></tr>
        <tr><th>DUTから受信したUPDATE</th><td>${fmtInt(s.rx_updates)}</td></tr>
        ${s.down ? `<tr><th>セッション断</th><td>${esc(s.down)}</td></tr>` : ""}</table>`).join("") || `<p class="muted">セッションは確立していません。</p>`}</section>
    </div>
    <div class="grid two">
      <section class="panel"><h2>プローブ</h2><table class="kv">
        <tr><th>送信</th><td>${fmtInt(m.probe.sent)}</td></tr><tr><th>受信</th><td>${fmtInt(m.probe.received)}</td></tr>
        <tr><th>破棄（他の試験 / 不正 / 非プローブ）</th><td>${fmtInt(m.probe.stale)} / ${fmtInt(m.probe.invalid)} / ${fmtInt(m.probe.not_probe)}</td></tr>
        <tr><th>受信側の取りこぼし</th><td>${fmtInt(m.probe.drops)}</td></tr>
        <tr><th>送信が遅れた周期</th><td>${fmtInt(m.probe.late_periods)}（最大 ${m.probe.max_lag_ms} ms）</td></tr>
        ${m.precheck ? `<tr><th>事前チェック</th><td>送信 ${fmtInt(m.precheck.sent)}、到達 ${fmtInt(m.precheck.hits)}</td></tr>` : ""}
        <tr><th>ポートA</th><td>${esc(m.port_a.ifname)} ${esc(m.port_a.driver)} ${esc(m.port_a.mode)}（キュー ${m.port_a.queues}/${m.port_a.nic_queues}）</td></tr>
        <tr><th>ポートB</th><td>${esc(m.port_b.ifname)} ${esc(m.port_b.driver)} ${esc(m.port_b.mode)}（キュー ${m.port_b.queues}/${m.port_b.nic_queues}）</td></tr>
      </table></section>
      <section class="panel"><h2>未到達プレフィックス</h2><div id="d-unreached"><p class="muted">${m.metrics.unreached > 0 ? "読み込み中…" : "すべて到達しました。"}</p></div></section>
    </div>
    <section class="panel"><h2>試験条件</h2><table class="kv">
      <tr><th>ポートA</th><td>${esc([c.port_a.ipv4, c.port_a.ipv6].filter(Boolean).join(" / "))}</td></tr>
      <tr><th>ポートB / ゲートウェイ</th><td>${esc([c.port_b.ipv4, c.port_b.ipv6].filter(Boolean).join(" / "))} → ${esc([c.port_b.gateway4, c.port_b.gateway6].filter(Boolean).join(" / "))}</td></tr>
      <tr><th>BGP</th><td>AS${c.bgp.local_as} → AS${c.bgp.peer_as}、${esc([c.bgp.peer4, c.bgp.peer6].filter(Boolean).join(" / "))}、${c.bgp.mode === "passive" ? "受動" : "能動"}、Hold ${c.bgp.hold_time}秒</td></tr>
      ${(c.blocks ?? []).map((b, i) => `<tr><th>経路ブロック${i + 1}</th><td>${esc(b.start)} から ${esc(b.step)} ずつ ${fmtInt(b.count)} 経路${b.as_path ? `、AS_PATH ${esc(b.as_path)}` : ""}${b.communities ? `、COMMUNITY ${esc(b.communities)}` : ""}${b.med != null ? `、MED ${b.med}` : ""}</td></tr>`).join("")}
      <tr><th>プローブ</th><td>${c.probe.period_ms} ms周期、UDP ${c.probe.dst_port}</td></tr>
      <tr><th>ツール</th><td>RouteVolley ${esc(m.version)}、test_id ${m.test_id}</td></tr>
    </table></section>
    <section class="panel"><h2>イベントログ</h2><pre class="log" id="d-log">読み込み中…</pre></section>`;
  let chart: LineChart | null = null;
  if (curve) {
    chart = new LineChart($("#d-chart"));
    const draw = () => {
      const split = hasBoth && ($("#split") as HTMLInputElement).checked;
      const s = curveSeries(curve, "", C_ALL, split);
      chart!.set(s, { ratio: ($("#ratio") as HTMLInputElement).checked, explore: true, fileName: `routevolley-${id}` });
      $("#d-legend").innerHTML = s.map((x) => `<span style="--c:${x.color}">${esc(x.name)}</span>`).join("");
    };
    view.addEventListener("change", draw);
    draw();
  }
  $("#del").onclick = async () => {
    if (!confirm(`試験 ${id} の結果を削除します。元に戻せません。よろしいですか？`)) return;
    try { await api.deleteTest(id); toast("削除しました"); location.hash = "#/results"; } catch (e) { toast((e as Error).message, true); }
  };
  if (m.metrics.unreached > 0 && m.has_arrivals) {
    api.unreached(id, 500).then((u) => {
      $("#d-unreached").innerHTML = `<p class="small muted">${fmtInt(u.total)} 件${u.total > u.prefixes.length ? `（先頭 ${u.prefixes.length} 件を表示。全件はプレフィックス別CSVで確認できます）` : ""}</p><pre class="log">${esc(u.prefixes.join("\n"))}</pre>`;
    }).catch(() => ($("#d-unreached").textContent = "未到達一覧を読み込めませんでした。"));
  }
  api.events(id).then((t) => ($("#d-log").textContent = t || "（イベントログがありません）"));
  return () => chart?.destroy();
}

async function compareView(ids: string[]): Promise<Cleanup> {
  if (ids.length === 0) { view.innerHTML = `<div class="panel empty">比較する試験が選ばれていません。<a href="#/results">結果一覧</a>で選んでください。</div>`; return; }
  const metas = (await Promise.all(ids.map((i) => api.test(i).catch(() => null)))).filter(Boolean) as Meta[];
  const curves = await Promise.all(metas.map((m) => api.curve(m.id).catch(() => null)));
  view.innerHTML = `
    <div class="page-head"><div><h1>結果の比較</h1><p class="muted">${metas.length} 件の累積曲線を重ねて表示します。</p></div>
      <div class="actions"><label class="f check"><input type="checkbox" id="ratio" checked>縦軸を割合（%）で表示</label><a href="#/results"><button>結果一覧へ</button></a></div></div>
    <section class="panel"><div id="c-chart" class="tall"></div><div class="legend" id="c-legend"></div></section>
    <section class="panel"><h2>主要指標</h2><div style="overflow-x:auto">${metricsTable(metas.map((m) => ({ name: m.config.note ? `${m.id}（${m.config.note}）` : m.id, m: m.metrics })))}</div></section>`;
  const chart = new LineChart($("#c-chart"));
  const series: Series[] = [];
  metas.forEach((m, i) => {
    const c = curves[i];
    if (c) series.push(...curveSeries(c, m.id + (m.config.note ? ` ${m.config.note}` : ""), PALETTE[i % PALETTE.length], false));
  });
  const draw = () => chart.set(series, { ratio: ($("#ratio") as HTMLInputElement).checked, explore: true, fileName: "routevolley-compare" });
  view.addEventListener("change", draw);
  draw();
  $("#c-legend").innerHTML = series.map((s) => `<span style="--c:${s.color}">${esc(s.name)}</span>`).join("");
  return () => chart.destroy();
}

// ---- boot -------------------------------------------------------------------------

window.addEventListener("hashchange", route);
api.status().then((s) => { status = s; live = s.live ?? []; updateNav(); route(); }).catch(() => route());
connectWS(onWS, (up) => { if (!up) { const p = document.getElementById("nav-state")!; p.textContent = "サーバに再接続中…"; p.className = "state-pill"; } });
