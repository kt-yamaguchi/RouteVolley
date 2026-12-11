import { api, connectWS, Block, Curve, Ev, LivePoint, Meta, Metrics, Progress, Status, Summary, TestConfig, WsMessage } from "./api.js";
import { fmtSec, LineChart, Series } from "./chart.js";
import { currentLang, esc, fmtDate, fmtInt, fmtMs, fmtNum, Lang, msgText, setLang, t, th } from "./i18n.js";

// ---- helpers ---------------------------------------------------------------

let view = document.getElementById("view")!;
const C_ALL = "#1e5aa8", C_V4 = "#1e5aa8", C_V6 = "#0e8173";
const PALETTE = ["#1e5aa8", "#0e8173", "#a86a12", "#7a3e9d", "#b42318", "#3b6e2a", "#5d6b7a", "#c0569a"];

function $(sel: string, root: ParentNode = view): HTMLElement { return root.querySelector(sel) as HTMLElement; }
function $$(sel: string, root: ParentNode = view): HTMLElement[] { return Array.from(root.querySelectorAll(sel)); }

let toastTimer = 0;
function toast(msg: string, err = false) {
  const el = document.getElementById("toast")!;
  el.textContent = msg;
  el.className = "show" + (err ? " err" : "");
  clearTimeout(toastTimer);
  toastTimer = window.setTimeout(() => (el.className = ""), err ? 6000 : 2600);
}
async function guard<T>(p: Promise<T>): Promise<T | undefined> {
  try { return await p; } catch (e) { toast((e as Error).message, true); return undefined; }
}

const STATES = ["idle", "preparing", "bgp_wait", "precheck", "measuring", "finishing"];
const stateLabel = (s: string) => (STATES.includes(s) ? t("state." + s) : s);
const END_CLASS: Record<string, string> = {
  all_reached: "ok", timeout: "warn", aborted: "warn", session_down: "err", precheck_failed: "err", error: "err",
};
const endLabel = (r: string) => (r in END_CLASS ? t("end." + r) : r || "—");
function endTag(r: string): string {
  return `<span class="tag ${END_CLASS[r] ?? ""}">${esc(endLabel(r))}</span>`;
}
const ms = fmtMs;
function pct(a: number, b: number): string { return b > 0 ? fmtNum((100 * a) / b, 2) + "%" : "—"; }
const dt = fmtDate;

// evText returns an event log entry in the display language.
function evText(ev: Ev): string {
  if (!ev.msg) return ev.line;
  const rel = ev.t0_ns != null ? ` [T0${ev.t0_ns >= 0 ? "+" : ""}${(ev.t0_ns / 1e9).toFixed(6)}s]` : "";
  return `${dt(ev.at)}${rel} ${msgText(ev.msg)}`;
}

// ---- live state shared by views ---------------------------------------------

let status: Status | null = null;
let live: LivePoint[] = [];
let events: Ev[] = [];
const listeners = new Set<() => void>();
function notify() { listeners.forEach((f) => f()); }
let connected = true;

function updateNav() {
  const pill = document.getElementById("nav-state")!;
  const st = status?.progress.state ?? "";
  if (!connected) {
    pill.textContent = t("ui.nav.reconnecting");
    pill.className = "state-pill";
  } else {
    pill.textContent = st ? stateLabel(st) : t("ui.nav.connecting");
    pill.className = "state-pill " + (st === "idle" ? "idle" : st ? "busy" : "");
  }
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
    case "done":
      toast(t("ui.toast.test_done", { id: m.data.id, reason: endLabel(m.data.end_reason) }), m.data.end_reason !== "all_reached");
      api.status().then((s) => { status = s; notify(); });
      break;
  }
  updateNav();
  notify();
}

// ---- static texts and language switch ----------------------------------------

// translateStatic fills the elements of index.html marked with data-i18n
// (text) and data-i18n-label (aria-label).
function translateStatic() {
  $$("[data-i18n]", document).forEach((el) => (el.textContent = t(el.dataset.i18n!)));
  $$("[data-i18n-label]", document).forEach((el) => el.setAttribute("aria-label", t(el.dataset.i18nLabel!)));
  $$("[data-lang]", document).forEach((b) => b.setAttribute("aria-pressed", String(b.dataset.lang === currentLang())));
}

// Views may save state (such as an unsaved form) before they are redrawn in
// another language.
let beforeRedraw: (() => void) | undefined;

async function switchLang(l: Lang) {
  if (l === currentLang()) return;
  try {
    await setLang(l);
  } catch (e) {
    toast((e as Error).message, true);
    return;
  }
  translateStatic();
  updateNav();
  beforeRedraw?.();
  const y = window.scrollY;
  await route();
  window.scrollTo(0, y);
}

// ---- router -------------------------------------------------------------------

type Cleanup = (() => void) | void;
let cleanup: Cleanup;

async function route() {
  if (cleanup) cleanup();
  cleanup = undefined;
  beforeRedraw = undefined;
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
  else view.innerHTML = `<div class="panel empty">${th("ui.not_found", {}, { link: `<a href="#/">${esc(t("ui.nav.dashboard"))}</a>` })}</div>`;
  view.focus({ preventScroll: true });
}

// ---- dashboard ------------------------------------------------------------------

async function dashboard(): Promise<Cleanup> {
  view.innerHTML = `
    <div class="page-head"><div><h1>${esc(t("ui.nav.dashboard"))}</h1><p class="muted">${esc(t("ui.dash.sub"))}</p></div>
      <div class="actions"><a href="#/run"><button class="primary">${esc(t("ui.go_run"))}</button></a></div></div>
    <div class="grid two">
      <section class="panel" id="d-state"></section>
      <section class="panel" id="d-ports"></section>
    </div>
    <section class="panel" id="d-sessions"></section>
    <section class="panel" id="d-last"></section>`;
  const render = () => {
    if (!status) return;
    const p = status.progress;
    $("#d-state").innerHTML = `<h2>${esc(t("ui.dash.state"))}</h2>
      <div class="figs"><div class="fig big"><div class="v">${esc(stateLabel(p.state))}</div><div class="k">${esc(msgText(p.message_msg, p.message))}</div></div></div>
      ${p.test_id && p.state !== "idle" ? `<p class="small">${th("ui.dash.running", { id: p.test_id }, { link: `<a href="#/run">${esc(t("ui.dash.see_progress"))}</a>` })}</p>` : ""}`;
    $("#d-ports").innerHTML = `<h2>${esc(t("ui.dash.ports"))}</h2><div class="scroll-x"><table><tr><th>${esc(t("ui.dash.port"))}</th><th>${esc(t("ui.dash.interface"))}</th><th>${esc(t("ui.dash.link"))}</th><th>${esc(t("ui.dash.speed"))}</th><th>MAC</th></tr>
      ${status.ports.map((x) => `<tr><td>${esc(x.name)}</td><td>${esc(x.ifname)}</td><td>${!x.exists ? `<span class="tag err">${esc(t("ui.dash.missing"))}</span>` : x.oper === "up" ? '<span class="tag ok">up</span>' : `<span class="tag warn">${esc(x.oper)}</span>`}</td><td>${esc(x.speed || "—")}</td><td class="small">${esc(x.mac)}</td></tr>`).join("")}</table></div>`;
    const ss = p.sessions ?? [];
    $("#d-sessions").innerHTML = `<h2>${esc(t("ui.bgp_sessions"))}</h2>${ss.length === 0 ? `<p class="muted">${esc(t("ui.dash.sessions_hint"))}</p>` :
      `<div class="scroll-x"><table><tr><th>${esc(t("ui.peer"))}</th><th>${esc(t("ui.families"))}</th><th>${esc(t("ui.state"))}</th><th>${esc(t("ui.detail"))}</th></tr>${ss.map((s) => `<tr><td>${esc(s.peer)}</td><td>${esc(s.families.join(", "))}</td><td>${sessTag(s.state)}</td><td class="small">${esc(msgText(s.detail_msg, s.detail))}</td></tr>`).join("")}</table></div>`}`;
    const l = status.last_result;
    $("#d-last").innerHTML = `<h2>${esc(t("ui.dash.last"))}</h2>${!l ? `<p class="muted">${th("ui.dash.no_result", {}, { link: `<a href="#/config">${esc(t("ui.nav.config"))}</a>` })}</p>` :
      `<p><a href="#/results/${esc(l.id)}">${esc(l.id)}</a> ${endTag(l.end_reason)} <span class="muted small">${dt(l.started_at)}</span></p>${metricFigs(l.metrics)}`}`;
  };
  listeners.add(render);
  render();
}

function sessTag(s: string): string {
  const cls: Record<string, string> = { established: "ok", connecting: "warn", down: "err" };
  const label = s in cls ? t("ui.sess." + s) : s;
  return `<span class="tag ${cls[s] ?? ""}">${esc(label)}</span>`;
}

function metricFigs(m: Metrics): string {
  return `<div class="figs">
    <div class="fig"><div class="v">${ms(m.p100_ms)}</div><div class="k">${esc(t("ui.m.convergence"))}</div></div>
    <div class="fig"><div class="v">${ms(m.p50_ms)}</div><div class="k">${esc(t("ui.m.p50"))}</div></div>
    <div class="fig"><div class="v">${ms(m.p99_ms)}</div><div class="k">${esc(t("ui.m.p99"))}</div></div>
    <div class="fig"><div class="v">${fmtInt(m.reached)} / ${fmtInt(m.total)}</div><div class="k">${esc(t("ui.m.reached_pct", { pct: pct(m.reached, m.total) }))}</div></div></div>`;
}

// ---- config --------------------------------------------------------------------

function blockRow(b: Block, i: number): string {
  return `<tr data-i="${i}">
    <td><input name="start" value="${esc(b.start)}" aria-label="${esc(t("ui.cfg.start"))}" placeholder="10.100.0.0/24"></td>
    <td><input name="step" value="${esc(b.step)}" aria-label="${esc(t("ui.cfg.step"))}" placeholder="0.0.1.0"></td>
    <td><input name="count" type="number" min="1" max="2000000" value="${b.count}" aria-label="${esc(t("ui.cfg.count"))}"></td>
    <td><input name="as_path" value="${esc(b.as_path ?? "")}" aria-label="AS_PATH" placeholder="${esc(t("ui.cfg.as_path_ph"))}"></td>
    <td><select name="origin" aria-label="ORIGIN">${["igp", "egp", "incomplete"].map((o) => `<option ${(b.origin || "igp") === o ? "selected" : ""}>${o}</option>`).join("")}</select></td>
    <td><input name="med" type="number" min="0" value="${b.med ?? ""}" aria-label="MED" placeholder="${esc(t("ui.cfg.med_ph"))}"></td>
    <td><input name="communities" value="${esc(b.communities ?? "")}" aria-label="COMMUNITY" placeholder="65001:100"></td>
    <td><input name="next_hop" value="${esc(b.next_hop ?? "")}" aria-label="NEXT_HOP" placeholder="${esc(t("ui.cfg.next_hop_ph"))}"></td>
    <td><button type="button" class="danger" data-del="${i}" aria-label="${esc(t("ui.cfg.delete_block", { n: i + 1 }))}">${esc(t("ui.delete"))}</button></td></tr>`;
}

function configForm(c: TestConfig): string {
  const f = (label: string, name: string, val: unknown, attrs = "", hint = "") =>
    `<label class="f">${esc(label)}<input name="${name}" value="${esc(val)}" ${attrs}>${hint ? `<span class="hint">${esc(hint)}</span>` : ""}</label>`;
  const chk = (label: string, name: string, v: boolean) => `<label class="f check"><input type="checkbox" name="${name}" ${v ? "checked" : ""}>${esc(label)}</label>`;
  const sel = (label: string, name: string, v: string, opts: [string, string][]) =>
    `<label class="f">${esc(label)}<select name="${name}">${opts.map(([o, l]) => `<option value="${o}" ${o === v ? "selected" : ""}>${esc(l)}</option>`).join("")}</select></label>`;
  return `
  <fieldset><legend>${esc(t("ui.cfg.port_a"))}</legend><div class="fields">
    ${f(t("ui.cfg.ipv4_addr"), "port_a.ipv4", c.port_a.ipv4, 'placeholder="192.0.2.1/30"')}
    ${f(t("ui.cfg.ipv6_addr"), "port_a.ipv6", c.port_a.ipv6, 'placeholder="2001:db8:a::1/64"')}
  </div><p class="hint">${esc(t("ui.cfg.addr_hint"))}</p></fieldset>
  <fieldset><legend>${esc(t("ui.cfg.port_b"))}</legend><div class="fields">
    ${f(t("ui.cfg.ipv4_addr"), "port_b.ipv4", c.port_b.ipv4, 'placeholder="198.51.100.1/30"')}
    ${f(t("ui.cfg.ipv6_addr"), "port_b.ipv6", c.port_b.ipv6, 'placeholder="2001:db8:b::1/64"')}
    ${f(t("ui.cfg.gw4"), "port_b.gateway4", c.port_b.gateway4, 'placeholder="198.51.100.2"')}
    ${f(t("ui.cfg.gw6"), "port_b.gateway6", c.port_b.gateway6, 'placeholder="2001:db8:b::2"')}
  </div></fieldset>
  <fieldset><legend>BGP</legend><div class="fields">
    ${f(t("ui.cfg.local_as"), "bgp.local_as", c.bgp.local_as, 'type="number" min="1"')}
    ${f(t("ui.cfg.peer_as"), "bgp.peer_as", c.bgp.peer_as, 'type="number" min="1"')}
    ${f(t("ui.cfg.peer4"), "bgp.peer4", c.bgp.peer4, 'placeholder="192.0.2.2"')}
    ${f(t("ui.cfg.peer6"), "bgp.peer6", c.bgp.peer6, 'placeholder="2001:db8:a::2"')}
    ${f(t("ui.cfg.router_id"), "bgp.router_id", c.bgp.router_id, 'placeholder="192.0.2.1"')}
    ${sel(t("ui.cfg.mode"), "bgp.mode", c.bgp.mode, [["active", t("ui.cfg.mode_active")], ["passive", t("ui.cfg.mode_passive")]])}
    ${f(t("ui.cfg.hold_time"), "bgp.hold_time", c.bgp.hold_time, 'type="number" min="0"')}
    ${f(t("ui.cfg.keepalive"), "bgp.keepalive", c.bgp.keepalive, 'type="number" min="1"')}
    ${sel("Extended Message", "bgp.extended_message", c.bgp.extended_message, [["auto", t("ui.cfg.extmsg_auto")], ["on", t("ui.cfg.extmsg_on")], ["off", t("ui.cfg.extmsg_off")]])}
  </div>${chk(t("ui.cfg.combined"), "bgp.combined", c.bgp.combined)}</fieldset>
  <fieldset><legend>${esc(t("ui.cfg.blocks"))}</legend>
    <div class="scroll-x"><table class="blocks"><thead><tr><th>${esc(t("ui.cfg.start"))}</th><th>${esc(t("ui.cfg.step"))}</th><th>${esc(t("ui.cfg.count"))}</th><th>AS_PATH</th><th>ORIGIN</th><th>MED</th><th>COMMUNITY</th><th>NEXT_HOP</th><th></th></tr></thead>
    <tbody id="blocks">${(c.blocks ?? []).map(blockRow).join("")}</tbody></table></div>
    <div class="actions" style="margin-top:.6rem"><button type="button" id="add-v4">${esc(t("ui.cfg.add_v4"))}</button><button type="button" id="add-v6">${esc(t("ui.cfg.add_v6"))}</button>
    <span class="hint" id="route-total"></span></div>
    <p class="hint">${esc(t("ui.cfg.blocks_hint"))}</p>
  </fieldset>
  <fieldset><legend>${esc(t("ui.cfg.probe_test"))}</legend><div class="fields">
    ${f(t("ui.cfg.period"), "probe.period_ms", c.probe.period_ms, 'type="number" disabled', t("ui.cfg.period_hint"))}
    ${f(t("ui.cfg.dst_port"), "probe.dst_port", c.probe.dst_port, 'type="number" min="1" max="65535"')}
    ${f(t("ui.cfg.src_port"), "probe.src_port", c.probe.src_port, 'type="number" min="1" max="65535"')}
    ${f(t("ui.cfg.timeout"), "test.timeout_sec", c.test.timeout_sec, 'type="number" min="1"')}
    ${f(t("ui.cfg.cooldown"), "test.cooldown_sec", c.test.cooldown_sec, 'type="number" min="0"')}
  </div>
  <div class="actions" style="margin-top:.6rem">${chk(t("ui.cfg.precheck"), "test.precheck", c.test.precheck)}${chk(t("ui.cfg.withdraw"), "test.withdraw", c.test.withdraw)}</div>
  <label class="f" style="margin-top:.6rem">${esc(t("ui.cfg.note"))}<input name="note" value="${esc(c.note ?? "")}" placeholder="${esc(t("ui.cfg.note_ph"))}"></label>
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

// The test settings being edited, kept across a language switch.
let draft: { cfg: TestConfig; profile: string } | null = null;

async function configView(): Promise<Cleanup> {
  let cfg = draft?.cfg ?? (await guard(api.config()));
  const keptProfile = draft?.profile ?? "";
  const fromDraft = draft !== null;
  draft = null;
  if (!cfg) return;
  const profiles = (await guard(api.profiles())) ?? [];
  view.innerHTML = `
    <div class="page-head"><div><h1>${esc(t("ui.nav.config"))}</h1><p class="muted">${esc(t("ui.cfg.sub"))}</p></div>
      <div class="actions">
        <select id="prof" aria-label="${esc(t("ui.cfg.profile"))}"><option value="">${esc(t("ui.cfg.profile_choose"))}</option>${profiles.map((p) => `<option ${p === keptProfile ? "selected" : ""}>${esc(p)}</option>`).join("")}</select>
        <button id="prof-load">${esc(t("ui.cfg.profile_load"))}</button><button id="prof-save">${esc(t("ui.cfg.profile_save"))}</button><button id="prof-del" class="danger">${esc(t("ui.cfg.profile_delete"))}</button>
      </div></div>
    <div id="cfg-msg"></div>
    <form id="cfg" novalidate></form>
    <div class="actions"><button class="primary" id="save">${esc(t("ui.cfg.save"))}</button><button id="reset">${esc(t("ui.cfg.reset"))}</button><a href="#/run"><button type="button">${esc(t("ui.go_run"))}</button></a></div>`;
  cfg.blocks = cfg.blocks ?? [];
  const form = $("#cfg") as HTMLFormElement;
  const draw = (c: TestConfig) => { form.innerHTML = configForm(c); total(); };
  const total = () => {
    const n = $$("#blocks [name=count]").reduce((a, el) => a + Number((el as HTMLInputElement).value || 0), 0);
    $("#route-total").textContent = t("ui.cfg.total", { n });
    $("#route-total").style.color = n > 2000000 ? "var(--red)" : "";
  };
  const showValidation = (ok: boolean, err?: string, routes?: number) => {
    $("#cfg-msg").innerHTML = ok ? `<div class="notice ok">${esc(t("ui.cfg.valid", { n: routes ?? 0 }))}</div>` : `<div class="notice err">${esc(err)}</div>`;
  };
  draw(cfg);
  beforeRedraw = () => { draft = { cfg: readForm(form, cfg!), profile: ($("#prof") as HTMLSelectElement).value }; };
  form.addEventListener("input", (e) => { if ((e.target as HTMLElement).closest("#blocks")) total(); });
  form.addEventListener("click", (e) => {
    const el = e.target as HTMLElement;
    if (el.dataset.del !== undefined) {
      cfg = readForm(form, cfg!);
      cfg.blocks.splice(Number(el.dataset.del), 1);
      draw(cfg);
    } else if (el.id === "add-v4" || el.id === "add-v6") {
      cfg = readForm(form, cfg!);
      cfg.blocks.push(el.id === "add-v4" ? { start: "10.200.0.0/24", step: "0.0.1.0", count: 10000 } : { start: "2001:db8:200::/48", step: "0:0:1::", count: 10000 });
      draw(cfg);
    }
  });
  $("#save").onclick = async () => {
    cfg = readForm(form, cfg!);
    const r = await guard(api.saveConfig(cfg));
    if (r) { showValidation(r.ok, r.error, r.routes); toast(r.ok ? t("ui.cfg.saved") : t("ui.cfg.saved_with_errors"), !r.ok); }
  };
  $("#reset").onclick = async () => {
    const d = await guard(api.defaultConfig());
    if (d) { cfg = d; draw(cfg); $("#cfg-msg").innerHTML = `<div class="notice">${esc(t("ui.cfg.defaults_shown"))}</div>`; }
  };
  $("#prof-load").onclick = async () => {
    const n = ($("#prof") as HTMLSelectElement).value;
    if (!n) return toast(t("ui.cfg.choose_to_load"), true);
    const p = await guard(api.profile(n));
    if (p) { cfg = p; draw(cfg); toast(t("ui.cfg.profile_loaded", { name: n })); }
  };
  $("#prof-save").onclick = async () => {
    const n = prompt(t("ui.cfg.profile_name"), ($("#prof") as HTMLSelectElement).value || "");
    if (!n) return;
    cfg = readForm(form, cfg!);
    if (await guard(api.saveProfile(n, cfg))) {
      toast(t("ui.cfg.profile_saved", { name: n }));
      draft = { cfg, profile: n.trim() };
      route();
    }
  };
  $("#prof-del").onclick = async () => {
    const n = ($("#prof") as HTMLSelectElement).value;
    if (!n) return toast(t("ui.cfg.choose_to_delete"), true);
    if (!confirm(t("ui.cfg.confirm_delete", { name: n }))) return;
    try {
      await api.deleteProfile(n);
      toast(t("ui.cfg.profile_deleted", { name: n }));
      draft = { cfg: readForm(form, cfg!), profile: "" };
      route();
    } catch (e) { toast((e as Error).message, true); }
  };
  if (fromDraft) $("#cfg-msg").innerHTML = "";
  const v = await guard(api.validate(cfg));
  if (v && !v.ok) showValidation(false, v.error);
}

// ---- run -------------------------------------------------------------------------

async function runView(): Promise<Cleanup> {
  const cfg = await guard(api.config());
  view.innerHTML = `
    <div class="page-head"><div><h1>${esc(t("ui.nav.run"))}</h1><p class="muted" id="run-sub"></p></div>
      <div class="actions"><button class="primary" id="start">${esc(t("ui.run.start"))}</button><button class="danger solid" id="stop">${esc(t("ui.run.abort"))}</button></div></div>
    <ol class="steps" id="steps">${STATES.map((s) => `<li data-s="${s}">${esc(stateLabel(s))}</li>`).join("")}</ol>
    <div id="run-msg"></div>
    <section class="panel">
      <div class="figs" id="run-figs"></div>
      <div class="bar" style="margin:.8rem 0 1rem" aria-hidden="true"><div id="run-bar" style="width:0"></div></div>
      <div id="run-chart"></div>
      <div class="legend" id="run-legend"></div>
    </section>
    <div class="grid two">
      <section class="panel"><h2>${esc(t("ui.bgp_sessions"))}</h2><div id="run-sess"></div></section>
      <section class="panel"><h2>${esc(t("ui.probe"))}</h2><div id="run-probe"></div></section>
    </div>
    <section class="panel"><h2>${esc(t("ui.events"))}</h2><pre class="log" id="run-log"></pre></section>`;
  if (cfg) {
    const n = (cfg.blocks ?? []).reduce((a, b) => a + (b.count || 0), 0);
    $("#run-sub").textContent = t("ui.run.current", { n, peers: [cfg.bgp.peer4, cfg.bgp.peer6].filter(Boolean).join(" / "), as: String(cfg.bgp.peer_as), timeout: cfg.test.timeout_sec });
  }
  const chart = new LineChart($("#run-chart"));
  if (status?.progress.test_id && events.length === 0) {
    const evs = await api.events(status.progress.test_id).catch(() => [] as Ev[]);
    if (events.length === 0) events = evs;
  }
  $("#start").onclick = async () => {
    const r = await guard(api.start());
    if (r) { live = []; events = []; toast(t("ui.toast.test_started", { id: r.id })); }
  };
  $("#stop").onclick = async () => {
    if (!confirm(t("ui.run.confirm_abort"))) return;
    if (await guard(api.stop())) toast(t("ui.toast.abort_requested"));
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
    const err = msgText(p.error_msg, p.error);
    if (err) msgs.push(`<div class="notice err">${esc(err)}</div>`);
    if (p.precheck && p.precheck.hits > 0) msgs.push(`<div class="notice err">${esc(t("ui.run.precheck_hits", { hits: p.precheck.hits, samples: (p.precheck.samples ?? []).join(", ") }))}</div>`);
    const message = msgText(p.message_msg, p.message);
    if (!idle && message) msgs.push(`<div class="notice">${esc(message)}</div>`);
    if (idle && p.test_id) msgs.push(`<div class="notice ok">${th("ui.run.last", {}, { link: `<a href="#/results/${esc(p.test_id)}">${esc(t("ui.run.see_result", { id: p.test_id }))}</a>` })}</div>`);
    $("#run-msg").innerHTML = msgs.join("");
    const el = p.elapsed_ms;
    $("#run-figs").innerHTML = `
      <div class="fig big"><div class="v">${pct(p.reached, p.total)}</div><div class="k">${esc(t("ui.run.reached", { reached: p.reached, total: p.total }))}</div></div>
      <div class="fig"><div class="v">${el > 0 ? fmtSec(el) : "—"}</div><div class="k">${esc(t("ui.run.elapsed", { timeout: p.timeout_sec ? fmtInt(p.timeout_sec) : "—" }))}</div></div>
      ${p.total_v4 ? `<div class="fig"><div class="v">${pct(p.reached_v4, p.total_v4)}</div><div class="k">IPv4 ${fmtInt(p.reached_v4)} / ${fmtInt(p.total_v4)}</div></div>` : ""}
      ${p.total_v6 ? `<div class="fig"><div class="v">${pct(p.reached_v6, p.total_v6)}</div><div class="k">IPv6 ${fmtInt(p.reached_v6)} / ${fmtInt(p.total_v6)}</div></div>` : ""}
      ${p.cooldown_left ? `<div class="fig"><div class="v">${fmtInt(p.cooldown_left)} s</div><div class="k">${esc(t("ui.run.cooldown"))}</div></div>` : ""}`;
    ($("#run-bar") as HTMLElement).style.width = p.total ? (100 * p.reached) / p.total + "%" : "0";
    const xs = [0, ...live.map((l) => l.ms)];
    const series: Series[] = [];
    if (p.total_v4 && p.total_v6) {
      series.push({ name: "IPv4", color: C_V4, xs, ys: [0, ...live.map((l) => l.v4)], total: p.total_v4 });
      series.push({ name: "IPv6", color: C_V6, xs, ys: [0, ...live.map((l) => l.v6)], total: p.total_v6 });
    } else {
      series.push({ name: t("ui.all"), color: C_ALL, xs, ys: [0, ...live.map((l) => l.reached)], total: p.total });
    }
    chart.set(live.length ? series : [], { ratio: true, emptyText: idle ? t("ui.run.chart_idle") : t("ui.run.chart_wait") });
    $("#run-legend").innerHTML = series.map((s) => `<span style="--c:${s.color}">${esc(s.name)}</span>`).join("");
    const ss = p.sessions ?? [];
    $("#run-sess").innerHTML = ss.length === 0 ? `<p class="muted">${esc(t("ui.run.sessions_hint"))}</p>` :
      `<div class="scroll-x"><table><tr><th>${esc(t("ui.peer"))}</th><th>${esc(t("ui.state"))}</th><th class="num">${esc(t("ui.update_done"))}</th><th class="num">${esc(t("ui.run.rx_updates"))}</th></tr>${ss.map((s) => `<tr><td>${esc(s.peer)}<div class="small muted">${esc(s.families.join(", "))}</div></td><td>${sessTag(s.state)}<div class="small muted">${esc(msgText(s.detail_msg, s.detail))}</div></td><td class="num">${ms(s.update_done_ms)}</td><td class="num">${fmtInt(s.rx_updates)}</td></tr>`).join("")}</table></div>`;
    $("#run-probe").innerHTML = `<table class="kv">
      <tr><th>${esc(t("ui.p.sent"))}</th><td class="num">${fmtInt(p.tx_probes)}</td></tr>
      <tr><th>${esc(t("ui.p.received"))}</th><td class="num">${fmtInt(p.rx_probes)}</td></tr>
      <tr><th>${esc(t("ui.p.discarded"))}</th><td class="num">${fmtInt(p.discarded)}</td></tr>
      <tr><th>${esc(t("ui.p.drops"))}</th><td class="num">${p.drops ? `<span class="tag err">${fmtInt(p.drops)}</span>` : "0"}</td></tr>
      <tr><th>${esc(t("ui.p.late"))}</th><td class="num">${p.late_periods ? `<span class="tag warn">${fmtInt(p.late_periods)}</span>` : "0"}</td></tr></table>`;
    const log = $("#run-log");
    const atBottom = log.scrollTop + log.clientHeight >= log.scrollHeight - 4;
    log.textContent = events.slice(-200).map(evText).join("\n") || t("ui.run.no_events");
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
    <div class="page-head"><div><h1>${esc(t("ui.nav.results"))}</h1><p class="muted">${esc(t("ui.res.sub"))}</p></div>
      <div class="actions"><button class="primary" id="cmp" disabled>${esc(t("ui.res.compare"))}</button></div></div>
    <section class="panel">${list.length === 0 ? `<div class="empty">${th("ui.res.empty", {}, { link: `<a href="#/run">${esc(t("ui.res.run_link"))}</a>` })}</div>` :
    `<div class="scroll-x"><table class="results"><thead><tr><th></th><th>${esc(t("ui.res.id"))}</th><th>${esc(t("ui.res.started"))}</th><th>${esc(t("ui.res.end_reason"))}</th><th class="num">${esc(t("ui.res.routes"))}</th><th class="num">${esc(t("ui.res.ratio"))}</th><th class="num">50%</th><th class="num">99%</th><th class="num">${esc(t("ui.res.convergence"))}</th><th>${esc(t("ui.res.note"))}</th></tr></thead><tbody>
    ${list.map((s: Summary) => `<tr><td><input type="checkbox" data-id="${esc(s.id)}" aria-label="${esc(t("ui.res.include", { id: s.id }))}"></td>
      <td class="nowrap"><a href="#/results/${esc(s.id)}">${esc(s.id)}</a></td><td class="small nowrap">${dt(s.started_at)}</td><td>${endTag(s.end_reason)}</td>
      <td class="num">${fmtInt(s.metrics.total)}</td><td class="num">${pct(s.metrics.reached, s.metrics.total)}</td>
      <td class="num">${ms(s.metrics.p50_ms)}</td><td class="num">${ms(s.metrics.p99_ms)}</td><td class="num">${ms(s.metrics.p100_ms)}</td><td class="small">${esc(s.note ?? "")}</td></tr>`).join("")}
    </tbody></table></div>`}</section>`;
  const sel = () => $$("input[data-id]:checked").map((e) => e.dataset.id!);
  const sync = () => {
    const n = sel().length;
    ($("#cmp") as HTMLButtonElement).disabled = n < 1 || n > 8;
    $$("input[data-id]").forEach((e) => e.closest("tr")!.classList.toggle("sel", (e as HTMLInputElement).checked));
  };
  view.addEventListener("change", sync);
  $("#cmp").onclick = () => { location.hash = "#/compare?ids=" + sel().join(","); };
  // keep the selection when redrawn in another language
  const keep = new Set(compareSel);
  compareSel = [];
  $$("input[data-id]").forEach((e) => ((e as HTMLInputElement).checked = keep.has(e.dataset.id!)));
  sync();
  beforeRedraw = () => { compareSel = sel(); };
}
let compareSel: string[] = [];

function metricsTable(cols: { name: string; m: Metrics | undefined }[]): string {
  const rows: [string, (m: Metrics) => string][] = [
    [t("ui.m.total"), (m) => fmtInt(m.total)],
    [t("ui.m.reached"), (m) => `${fmtInt(m.reached)} (${pct(m.reached, m.total)})`],
    [t("ui.m.unreached"), (m) => fmtInt(m.unreached)],
    [t("ui.m.first"), (m) => ms(m.first_ms)],
    [t("ui.m.p50"), (m) => ms(m.p50_ms)],
    [t("ui.m.p90"), (m) => ms(m.p90_ms)],
    [t("ui.m.p99"), (m) => ms(m.p99_ms)],
    [t("ui.m.convergence"), (m) => ms(m.p100_ms)],
  ];
  const cs = cols.filter((c) => c.m);
  return `<table><tr><th></th>${cs.map((c) => `<th class="num">${esc(c.name)}</th>`).join("")}</tr>
    ${rows.map(([l, f]) => `<tr><th>${esc(l)}</th>${cs.map((c) => `<td class="num">${f(c.m!)}</td>`).join("")}</tr>`).join("")}</table>`;
}

function curveSeries(c: Curve, label: string, color: string, split: boolean): Series[] {
  const xs = c.points.map((p) => p.ms);
  if (split && c.total_v4 && c.total_v6) {
    return [
      { name: `${label}IPv4`, color: C_V4, xs, ys: c.points.map((p) => p.v4), total: c.total_v4 },
      { name: `${label}IPv6`, color: C_V6, xs, ys: c.points.map((p) => p.v6), total: c.total_v6 },
    ];
  }
  return [{ name: label || t("ui.all"), color, xs, ys: c.points.map((p) => p.reached), total: c.total }];
}

// Chart options of the detail view, kept across a language switch.
let detailOpts: { id: string; ratio: boolean; split: boolean } | null = null;

async function detailView(id: string): Promise<Cleanup> {
  const m = await api.test(id).catch(() => null);
  if (!m) { view.innerHTML = `<div class="panel empty">${th("ui.det.not_found", { id }, { link: `<a href="#/results">${esc(t("ui.go_results"))}</a>` })}</div>`; return; }
  const curve = await api.curve(id).catch(() => null);
  const hasBoth = !!(m.metrics_v4 && m.metrics_v6);
  const c = m.config;
  const kept = detailOpts?.id === id ? detailOpts : null;
  detailOpts = null;
  const detail = msgText(m.end_detail_msg, m.end_detail);
  const warnings = (m.warnings ?? []).map((w, i) => msgText(m.warnings_msg?.[i], w));
  view.innerHTML = `
    <div class="page-head"><div><h1>${esc(t("ui.det.title", { id: m.id }))}</h1><p class="muted head-meta"><span>${esc(t("ui.det.started", { at: dt(m.started_at) }))}</span>${endTag(m.end_reason)}${c.note ? `<span>${esc(c.note)}</span>` : ""}</p></div>
      <div class="actions">
        <a href="/api/tests/${esc(id)}/export?format=csv"><button>${esc(t("ui.det.curve_csv"))}</button></a>
        <a href="/api/tests/${esc(id)}/export?format=prefix_csv"><button ${m.has_arrivals ? "" : "disabled"}>${esc(t("ui.det.prefix_csv"))}</button></a>
        <a href="/api/tests/${esc(id)}/export?format=json"><button>JSON</button></a>
        <button class="danger" id="del">${esc(t("ui.delete"))}</button></div></div>
    ${detail ? `<div class="notice ${m.end_reason === "all_reached" ? "ok" : m.end_reason === "timeout" || m.end_reason === "aborted" ? "" : "err"}">${esc(detail)}</div>` : ""}
    ${warnings.map((w) => `<div class="notice">${esc(w)}</div>`).join("")}
    <section class="panel">${metricFigs(m.metrics)}
      ${curve ? `<div style="margin-top:1rem" class="actions"><label class="f check"><input type="checkbox" id="ratio" ${kept?.ratio ? "checked" : ""}>${esc(t("ui.chart.ratio"))}</label>
        ${hasBoth ? `<label class="f check"><input type="checkbox" id="split" ${kept && !kept.split ? "" : "checked"}>${esc(t("ui.chart.split"))}</label>` : ""}</div>
        <div id="d-chart" class="tall"></div><div class="legend" id="d-legend"></div>` : `<p class="muted">${esc(t("ui.det.no_curve"))}</p>`}
    </section>
    <div class="grid two">
      <section class="panel"><h2>${esc(t("ui.det.metrics"))}</h2><div class="scroll-x">${metricsTable([{ name: t("ui.all"), m: m.metrics }, { name: "IPv4", m: m.metrics_v4 }, { name: "IPv6", m: m.metrics_v6 }])}</div></section>
      <section class="panel"><h2>BGP</h2>${(m.sessions ?? []).map((s) => `<table class="kv">
        <tr><th>${esc(t("ui.peer"))}</th><td>${esc(s.peer)} (${esc(s.families.join(", "))})</td></tr>
        <tr><th>${esc(t("ui.update_done"))}</th><td>${ms(s.update_done_ms)}</td></tr>
        <tr><th>${esc(t("ui.det.advertised"))}</th><td>${esc(t("ui.det.advertised_v", { prefixes: s.prefixes, messages: s.messages, bytes: s.bytes }))}</td></tr>
        <tr><th>${esc(t("ui.det.max_msg_len"))}</th><td>${fmtInt(s.max_msg_len)}${s.extended_msg ? " (Extended Message)" : ""}</td></tr>
        <tr><th>${esc(t("ui.det.rx_updates"))}</th><td>${fmtInt(s.rx_updates)}</td></tr>
        ${s.down || s.down_msg ? `<tr><th>${esc(t("ui.det.down"))}</th><td>${esc(msgText(s.down_msg, s.down))}</td></tr>` : ""}</table>`).join("") || `<p class="muted">${esc(t("ui.det.no_sessions"))}</p>`}</section>
    </div>
    <div class="grid two">
      <section class="panel"><h2>${esc(t("ui.probe"))}</h2><table class="kv">
        <tr><th>${esc(t("ui.p.sent"))}</th><td>${fmtInt(m.probe.sent)}</td></tr><tr><th>${esc(t("ui.p.received"))}</th><td>${fmtInt(m.probe.received)}</td></tr>
        <tr><th>${esc(t("ui.det.discarded"))}</th><td>${fmtInt(m.probe.stale)} / ${fmtInt(m.probe.invalid)} / ${fmtInt(m.probe.not_probe)}</td></tr>
        <tr><th>${esc(t("ui.p.drops"))}</th><td>${fmtInt(m.probe.drops)}</td></tr>
        <tr><th>${esc(t("ui.p.late"))}</th><td>${esc(t("ui.det.late_v", { late: m.probe.late_periods, lag: m.probe.max_lag_ms }))}</td></tr>
        ${m.precheck ? `<tr><th>${esc(t("state.precheck"))}</th><td>${esc(t("ui.det.precheck_v", { sent: m.precheck.sent, hits: m.precheck.hits }))}</td></tr>` : ""}
        <tr><th>${esc(t("ui.port_a"))}</th><td>${esc(t("ui.det.port_v", { ifname: m.port_a.ifname, driver: m.port_a.driver, mode: m.port_a.mode, queues: m.port_a.queues, nic_queues: m.port_a.nic_queues }))}</td></tr>
        <tr><th>${esc(t("ui.port_b"))}</th><td>${esc(t("ui.det.port_v", { ifname: m.port_b.ifname, driver: m.port_b.driver, mode: m.port_b.mode, queues: m.port_b.queues, nic_queues: m.port_b.nic_queues }))}</td></tr>
      </table></section>
      <section class="panel"><h2>${esc(t("ui.det.unreached"))}</h2><div id="d-unreached"><p class="muted">${esc(m.metrics.unreached > 0 ? t("ui.loading") : t("ui.det.all_reached"))}</p></div></section>
    </div>
    <section class="panel"><h2>${esc(t("ui.det.conditions"))}</h2><table class="kv">
      <tr><th>${esc(t("ui.port_a"))}</th><td>${esc([c.port_a.ipv4, c.port_a.ipv6].filter(Boolean).join(" / "))}</td></tr>
      <tr><th>${esc(t("ui.det.port_b_gw"))}</th><td>${esc([c.port_b.ipv4, c.port_b.ipv6].filter(Boolean).join(" / "))} → ${esc([c.port_b.gateway4, c.port_b.gateway6].filter(Boolean).join(" / "))}</td></tr>
      <tr><th>BGP</th><td>${esc(t("ui.det.bgp_v", { local: String(c.bgp.local_as), peer: String(c.bgp.peer_as), peers: [c.bgp.peer4, c.bgp.peer6].filter(Boolean).join(" / "), mode: t(c.bgp.mode === "passive" ? "ui.det.passive" : "ui.det.active"), hold: c.bgp.hold_time }))}</td></tr>
      ${(c.blocks ?? []).map((b, i) => `<tr><th>${esc(t("ui.det.block", { n: i + 1 }))}</th><td>${esc(t("ui.det.block_v", { start: b.start, step: b.step, count: b.count }))}${b.as_path ? `, AS_PATH ${esc(b.as_path)}` : ""}${b.communities ? `, COMMUNITY ${esc(b.communities)}` : ""}${b.med != null ? `, MED ${b.med}` : ""}</td></tr>`).join("")}
      <tr><th>${esc(t("ui.probe"))}</th><td>${esc(t("ui.det.probe_v", { period: c.probe.period_ms, port: String(c.probe.dst_port) }))}</td></tr>
      <tr><th>${esc(t("ui.det.tool"))}</th><td>RouteVolley ${esc(m.version)}, test_id ${m.test_id}</td></tr>
    </table></section>
    <section class="panel"><h2>${esc(t("ui.det.event_log"))}</h2><pre class="log" id="d-log">${esc(t("ui.loading"))}</pre></section>`;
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
    beforeRedraw = () => {
      detailOpts = { id, ratio: ($("#ratio") as HTMLInputElement).checked, split: hasBoth && ($("#split") as HTMLInputElement).checked };
    };
  }
  $("#del").onclick = async () => {
    if (!confirm(t("ui.det.confirm_delete", { id }))) return;
    try { await api.deleteTest(id); toast(t("ui.toast.deleted")); location.hash = "#/results"; } catch (e) { toast((e as Error).message, true); }
  };
  if (m.metrics.unreached > 0 && m.has_arrivals) {
    api.unreached(id, 500).then((u) => {
      const more = u.total > u.prefixes.length ? " " + t("ui.det.unreached_more", { shown: u.prefixes.length }) : "";
      $("#d-unreached").innerHTML = `<p class="small muted">${esc(t("ui.det.unreached_count", { n: u.total }) + more)}</p><pre class="log">${esc(u.prefixes.join("\n"))}</pre>`;
    }).catch(() => ($("#d-unreached").textContent = t("ui.det.unreached_error")));
  } else if (m.metrics.unreached > 0) {
    $("#d-unreached").innerHTML = `<p class="muted">${esc(t("ui.det.no_arrivals"))}</p>`;
  }
  api.events(id)
    .then((evs) => ($("#d-log").textContent = evs.map(evText).join("\n") || t("ui.det.no_events")))
    .catch(() => ($("#d-log").textContent = t("ui.det.no_events")));
  return () => chart?.destroy();
}

async function compareView(ids: string[]): Promise<Cleanup> {
  if (ids.length === 0) { view.innerHTML = `<div class="panel empty">${th("ui.cmp.none", {}, { link: `<a href="#/results">${esc(t("ui.nav.results"))}</a>` })}</div>`; return; }
  const metas = (await Promise.all(ids.map((i) => api.test(i).catch(() => null)))).filter(Boolean) as Meta[];
  const curves = await Promise.all(metas.map((m) => api.curve(m.id).catch(() => null)));
  const keptRatio = compareRatio;
  view.innerHTML = `
    <div class="page-head"><div><h1>${esc(t("ui.cmp.title"))}</h1><p class="muted">${esc(t("ui.cmp.sub", { n: metas.length }))}</p></div>
      <div class="actions"><label class="f check"><input type="checkbox" id="ratio" ${keptRatio ? "checked" : ""}>${esc(t("ui.chart.ratio"))}</label><a href="#/results"><button>${esc(t("ui.go_results"))}</button></a></div></div>
    <section class="panel"><div id="c-chart" class="tall"></div><div class="legend" id="c-legend"></div></section>
    <section class="panel"><h2>${esc(t("ui.det.metrics"))}</h2><div class="scroll-x">${metricsTable(metas.map((m) => ({ name: m.config.note ? `${m.id} (${m.config.note})` : m.id, m: m.metrics })))}</div></section>`;
  const chart = new LineChart($("#c-chart"));
  const series: Series[] = [];
  metas.forEach((m, i) => {
    const c = curves[i];
    if (c) series.push(...curveSeries(c, m.id + (m.config.note ? ` ${m.config.note}` : ""), PALETTE[i % PALETTE.length], false));
  });
  const draw = () => {
    compareRatio = ($("#ratio") as HTMLInputElement).checked;
    chart.set(series, { ratio: compareRatio, explore: true, fileName: "routevolley-compare" });
  };
  view.addEventListener("change", draw);
  draw();
  $("#c-legend").innerHTML = series.map((s) => `<span style="--c:${s.color}">${esc(s.name)}</span>`).join("");
  return () => chart.destroy();
}
let compareRatio = true;

// ---- boot -------------------------------------------------------------------------

async function boot() {
  try {
    await setLang(currentLang());
  } catch {
    /* the server is unreachable: show message IDs until it is back */
  }
  translateStatic();
  $$("[data-lang]", document).forEach((b) => (b.onclick = () => switchLang(b.dataset.lang as Lang)));
  window.addEventListener("hashchange", route);
  try {
    status = await api.status();
    live = status.live ?? [];
  } catch { /* shown as reconnecting */ }
  updateNav();
  await route();
  connectWS(onWS, (up) => { connected = up; updateNav(); });
}

boot();
