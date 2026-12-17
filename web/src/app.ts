import { api, connectWS, setAuthHandler, Actor, ApiError, AuditRecord, Block, Curve, Ev, FamilyPlan, InjectConfig, InjectRoutes, InjectValidation, Link, LivePoint, Me, Meta, Metrics, PortRecord, PortSettings, PortsStatus, Progress, Status, Summary, TestConfig, TokenInfo, UserInfo, WsMessage } from "./api.js";
import { fmtSec, LineChart, Series } from "./chart.js";
import { currentLang, esc, fmtDate, fmtInt, fmtMs, fmtNum, Lang, Msg, msgText, NBSP, setLang, t, th } from "./i18n.js";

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

// ---- who is logged in ----------------------------------------------------------

// me is the logged-in user (null before login). With auth.disabled the
// server answers auth_disabled and there is no user.
let me: Me | null = null;
const isAdmin = () => !!me && (me.auth_disabled || me.user?.role === "admin");
const myName = () => me?.user?.name ?? "";

// actorName returns the display name of who started or stopped something.
function actorName(a: Actor | null | undefined): string {
  if (!a) return "—";
  if (!a.user) return t("ui.actor.anonymous");
  return a.name && a.name !== a.user ? `${a.name} (${a.user})` : a.user;
}
const VIAS: Record<string, string> = { web: "ui.via.web", api: "ui.via.api", cli: "ui.via.cli" };
const viaLabel = (v?: string) => (v && v in VIAS ? t(VIAS[v]) : v || "—");
// actorShort is the display name alone (for narrow columns).
const actorShort = (a: Actor) => (a.user ? a.name || a.user : t("ui.actor.anonymous"));
// actorHow is how (Web UI, API, CLI) and from where.
const actorHow = (a: Actor) => [viaLabel(a.via), a.ip].filter(Boolean).join(", ");
// actorFull is the name with how and from where.
function actorFull(a: Actor | null | undefined): string {
  return a ? `${actorName(a)} (${actorHow(a)})` : "—";
}
// startedByOther reports whether someone else started what a is about.
const startedByOther = (a: Actor | null | undefined) => !!a && !!me && !me.auth_disabled && (a.user ?? "") !== myName();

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
    const inj = status?.inject?.state ?? "stopped";
    if (st === "idle" && inj !== "stopped") {
      pill.textContent = t("ui.nav.inject_state", { state: injLabel(inj) });
      pill.className = "state-pill busy";
    } else {
      pill.textContent = st ? stateLabel(st) : t("ui.nav.connecting");
      pill.className = "state-pill " + (st === "idle" ? "idle" : st ? "busy" : "");
    }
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
    case "inject":
      if (!status) return;
      status.inject = m.data;
      break;
    case "inject_event":
      injEvents.push(m.data); if (injEvents.length > 500) injEvents.shift();
      break;
    case "done":
      toast(t("ui.toast.test_done", { id: m.data.id, reason: endLabel(m.data.end_reason) }), m.data.end_reason !== "all_reached");
      api.status(true).then((s) => { status = s; notify(); }).catch(() => {});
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
  updateUser();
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
  const navs = ["config", "run", "inject", "ports", "users", "audit", "password", "tokens"];
  const first = path.split("/")[1] ?? "";
  const nav = navs.includes(first) ? first : first === "results" || first === "compare" ? "results" : "dashboard";
  $$("[data-nav]", document).forEach((a) => a.classList.toggle("active", a.dataset.nav === nav));
  // a fresh element per page drops the previous page's event listeners
  const fresh = view.cloneNode(false) as HTMLElement;
  view.replaceWith(fresh);
  view = fresh;
  document.body.classList.toggle("anon", !me);
  document.body.classList.toggle("must-change", !!me?.user?.must_change);
  let m: RegExpMatchArray | null;
  if (!me) cleanup = await loginView();
  else if (me.user?.must_change) cleanup = await passwordView(true);
  else if (path === "/" || path === "") cleanup = await dashboard();
  else if (path === "/password") cleanup = await passwordView(false);
  else if (path === "/tokens") cleanup = await tokensView();
  else if ((path === "/users" || path === "/audit") && !isAdmin()) view.innerHTML = `<div class="panel empty">${esc(t("err.auth.admin_only"))}</div>`;
  else if (path === "/users") cleanup = await usersView();
  else if (path === "/audit") cleanup = await auditView();
  else if (path === "/config") cleanup = await configView();
  else if (path === "/run") cleanup = await runView();
  else if (path === "/inject") cleanup = await injectView();
  else if (path === "/ports") cleanup = await portsView();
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
      ${p.test_id && p.state !== "idle" ? `<p class="small">${th("ui.dash.running", { id: p.test_id }, { link: `<a href="#/run">${esc(t("ui.dash.see_progress"))}</a>` })}${startedLine(p.started_by)}</p>` : ""}
      ${injRunning() ? `<p class="small">${th("ui.dash.inject_running", { state: injLabel(status.inject.state) }, { link: `<a href="#/inject">${esc(t("ui.nav.inject"))}</a>` })}${startedLine(status.inject.started_by)}</p>` : ""}`;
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

// startedLine is " — started by NAME at TIME" for the dashboard.
function startedLine(a: Actor | null | undefined): string {
  return a ? `<br><span class="started-by">${esc(t("ui.started_by", { name: actorName(a), at: dt(a.at) }))}</span>` : "";
}

function sessTag(s: string): string {
  const cls: Record<string, string> = { established: "ok", connecting: "warn", down: "err", closed: "" };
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

function configForm(c: TestConfig, ports: PortsStatus | undefined): string {
  const f = (label: string, name: string, val: unknown, attrs = "", hint = "") =>
    `<label class="f">${esc(label)}<input name="${name}" value="${esc(val)}" ${attrs}>${hint ? `<span class="hint">${esc(hint)}</span>` : ""}</label>`;
  const chk = (label: string, name: string, v: boolean) => `<label class="f check"><input type="checkbox" name="${name}" ${v ? "checked" : ""}>${esc(label)}</label>`;
  const sel = (label: string, name: string, v: string, opts: [string, string][]) =>
    `<label class="f">${esc(label)}<select name="${name}">${opts.map(([o, l]) => `<option value="${o}" ${o === v ? "selected" : ""}>${esc(l)}</option>`).join("")}</select></label>`;
  return `
  <fieldset><legend>${esc(t("ui.cfg.ports"))}</legend><div id="ports-summary">${portsSummary(ports, ["a", "b"])}</div></fieldset>
  <fieldset><legend>${esc(t("ui.cfg.port_b"))}</legend><div class="fields">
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
  const ports = await guard(api.ports());
  const draw = (c: TestConfig) => { form.innerHTML = configForm(c, ports); total(); };
  const total = () => {
    const n = $$("#blocks [name=count]").reduce((a, el) => a + Number((el as HTMLInputElement).value || 0), 0);
    $("#route-total").textContent = t("ui.cfg.total", { n });
    $("#route-total").style.color = n > 2000000 ? "var(--red)" : "";
  };
  const showValidation = (ok: boolean, err?: string, routes?: number, warnings?: Msg[] | null) => {
    $("#cfg-msg").innerHTML = (ok ? `<div class="notice ok">${esc(t("ui.cfg.valid", { n: routes ?? 0 }))}</div>` : `<div class="notice err">${esc(err)}</div>`) +
      (warnings ?? []).map((w) => `<div class="notice">${esc(msgText(w))}</div>`).join("");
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
    if (r) { showValidation(r.ok, r.error, r.routes, r.warnings); toast(r.ok ? t("ui.cfg.saved") : t("ui.cfg.saved_with_errors"), !r.ok); }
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
  if (v && (!v.ok || v.warnings?.length)) showValidation(v.ok, v.error, v.routes, v.warnings);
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
    const by = status?.progress.started_by;
    const other = startedByOther(by);
    const q = other ? t("ui.run.confirm_abort_other", { name: actorName(by), at: dt(by?.at) }) : t("ui.run.confirm_abort");
    if (!confirm(q)) return;
    if (await guard(api.stop(other))) toast(t("ui.toast.abort_requested"));
  };
  const render = () => {
    if (!status) return;
    const p: Progress = status.progress;
    const idle = p.state === "idle";
    ($("#start") as HTMLButtonElement).disabled = !idle || injRunning();
    ($("#stop") as HTMLButtonElement).disabled = idle;
    const cur = STATES.indexOf(p.state);
    $$("#steps li").forEach((li, i) => {
      li.className = idle ? "" : i < cur ? "done" : i === cur ? "now" : "";
    });
    const msgs: string[] = [];
    if (idle && injRunning()) msgs.push(`<div class="notice err">${th("ui.run.inject_running", {}, { link: `<a href="#/inject">${esc(t("ui.nav.inject"))}</a>` })}</div>`);
    const err = msgText(p.error_msg, p.error);
    if (err) msgs.push(`<div class="notice err">${esc(err)}</div>`);
    if (p.precheck && p.precheck.hits > 0) msgs.push(`<div class="notice err">${esc(t("ui.run.precheck_hits", { hits: p.precheck.hits, samples: (p.precheck.samples ?? []).join(", ") }))}</div>`);
    const message = msgText(p.message_msg, p.message);
    if (!idle && p.started_by) msgs.push(`<p class="started-by small">${esc(t("ui.started_by_full", { name: actorName(p.started_by), at: dt(p.started_by.at), how: actorHow(p.started_by) }))}</p>`);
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

// ---- port settings (F-20) -------------------------------------------------------------

const PORT_LABEL: Record<string, string> = { a: "A", b: "B" };

// portsSummary is the read-only table of the port settings shown on the
// test and route injection settings pages, with a link to change them.
function portsSummary(st: PortsStatus | undefined, which: string[]): string {
  if (!st) return `<p class="muted">${esc(t("ui.loading"))}</p>`;
  const none = `<span class="muted">${esc(t("ui.ports.none"))}</span>`;
  const rows = st.ports.filter((p) => which.includes(p.port)).map((p) => `<tr><td>${esc(t("ui.ports.port", { port: PORT_LABEL[p.port] }))}</td><td>${esc(p.ifname)}</td>
    <td>${p.settings.vlan ? esc(String(p.settings.vlan)) : none}</td><td>${p.settings.ipv4 ? esc(p.settings.ipv4) : none}</td><td>${p.settings.ipv6 ? esc(p.settings.ipv6) : none}</td></tr>`).join("");
  const differs = st.ports.some((p) => which.includes(p.port) && p.diff.length > 0);
  return `<div class="scroll-x"><table><tr><th>${esc(t("ui.dash.port"))}</th><th>${esc(t("ui.dash.interface"))}</th><th>VLAN</th><th>IPv4</th><th>IPv6</th></tr>${rows}</table></div>
    ${differs ? `<p class="small" style="color:var(--amber)">${esc(t("ui.ports.summary_differs"))}</p>` : ""}
    <p class="hint">${th("ui.ports.summary_hint", {}, { link: `<a href="#/ports">${esc(t("ui.nav.ports"))}</a>` })}</p>`;
}

// portRecordText describes the port addresses of a result: the recorded
// port settings, or the addresses that older versions kept in the test
// settings.
function portRecordText(r: PortRecord | undefined, ipv4?: string, ipv6?: string): string {
  const addrs = r ? [r.ipv4, r.ipv6] : [ipv4, ipv6];
  let s = esc(addrs.filter(Boolean).join(" / ") || "—");
  if (r?.vlan) s += ` <span class="small muted">${esc(t("ui.det.vlan_v", { vlan: String(r.vlan), ifname: r.l3_ifname ?? "" }))}</span>`;
  if (r?.rx_vlan_offload === "turned_off") s += `<div class="small muted">${esc(t("ui.det.rxvlan_turned_off"))}</div>`;
  if (r?.rx_vlan_offload === "already_off") s += `<div class="small muted">${esc(t("ui.det.rxvlan_already_off"))}</div>`;
  return s;
}

function linkTag(l: Link): string {
  if (!l.up) return `<span class="tag err">${esc(t("ui.ports.admin_down"))}</span>`;
  return l.oper === "up" ? '<span class="tag ok">up</span>' : `<span class="tag warn">${esc(l.oper)}</span>`;
}

// addrList lists the addresses of one family (v6 null: both families).
// "none" is shown when there is nothing but link-local addresses.
function addrList(l: Link | null | undefined, v6: boolean | null): string {
  if (!l) return "—";
  const xs = l.addrs.filter((a) => v6 === null || a.prefix.includes(":") === v6);
  const none = `<div class="muted">${esc(t("ui.ports.none"))}</div>`;
  if (xs.length === 0) return none;
  const lead = xs.every((a) => a.prefix.toLowerCase().startsWith("fe80:")) ? none : "";
  return lead + xs.map((a) => {
    const ll = a.prefix.toLowerCase().startsWith("fe80:");
    return `<div class="${ll ? "small muted" : "nowrap"}">${esc(a.prefix)}${ll ? ` (${esc(t("ui.ports.link_local"))})` : !a.permanent ? ` <span class="small muted">(${esc(t("ui.ports.dynamic"))})</span>` : ""}</div>`;
  }).join("");
}

// settingsChanges lists what the confirmation dialog shows.
function settingsChanges(old: PortSettings, s: PortSettings): string[] {
  const v = (x: string | number) => (x ? String(x) : t("ui.ports.none"));
  const out: string[] = [];
  if (old.vlan !== s.vlan) out.push(t("ui.ports.change_line", { item: "VLAN", old: v(old.vlan), new: v(s.vlan) }));
  if (old.ipv4 !== s.ipv4) out.push(t("ui.ports.change_line", { item: "IPv4", old: v(old.ipv4), new: v(s.ipv4) }));
  if (old.ipv6 !== s.ipv6) out.push(t("ui.ports.change_line", { item: "IPv6", old: v(old.ipv6), new: v(s.ipv6) }));
  return out;
}

// The port settings being edited and the last result, kept across a
// language switch.
let portsDraft: { forms: Record<string, PortSettings>; notes: Record<string, string> } | null = null;

async function portsView(): Promise<Cleanup> {
  let st = await guard(api.ports());
  if (!st) return;
  const kept = portsDraft;
  portsDraft = null;
  const notes: Record<string, string> = kept?.notes ?? {};
  view.innerHTML = `
    <div class="page-head"><div><h1>${esc(t("ui.nav.ports"))}</h1><p class="muted">${esc(t("ui.ports.sub"))}</p></div></div>
    <div id="ports-top"></div>
    <div class="grid two" id="ports-grid"></div>`;
  const busy = () => !!status && (status.progress.state !== "idle" || injRunning());
  const readPort = (port: string): PortSettings => {
    const box = $(`[data-port="${port}"]`);
    const v = (n: string) => ((box.querySelector(`[name=${n}]`) as HTMLInputElement).value ?? "").trim();
    const vlan = v("vlan");
    return { vlan: vlan === "" ? 0 : Number(vlan), ipv4: v("ipv4"), ipv6: v("ipv6") };
  };
  const draw = (forms?: Record<string, PortSettings>) => {
    const s = st!;
    $("#ports-top").innerHTML = [
      !s.supported ? `<div class="notice">${esc(t("ui.ports.unsupported"))}</div>` : "",
      s.error ? `<div class="notice err">${esc(msgText(s.error))}</div>` : "",
      ...s.warnings.map((w) => `<div class="notice">${esc(msgText(w))}</div>`),
      busy() ? `<div class="notice">${esc(t("ui.ports.busy"))}</div>` : "",
    ].join("");
    $("#ports-grid").innerHTML = s.ports.map((p) => {
      const f = forms?.[p.port] ?? p.settings;
      const ph = p.port === "a" ? { v4: "192.0.2.1/30", v6: "2001:db8:a::1/64" } : { v4: "198.51.100.1/30", v6: "2001:db8:b::1/64" };
      const phys = p.physical;
      const l3 = p.settings.vlan ? p.vlan_link : phys;
      const none = `<span class="muted">${esc(t("ui.ports.none"))}</span>`;
      return `<section class="panel" data-port="${p.port}">
        <h2>${esc(t("ui.ports.port_title", { port: PORT_LABEL[p.port], ifname: p.ifname }))}</h2>
        <p class="small muted">${esc(t(p.port === "a" ? "ui.ports.role_a" : "ui.ports.role_b"))}</p>
        ${notes[p.port] ?? ""}
        <form class="fields" novalidate onsubmit="return false">
          <label class="f">VLAN ID<input name="vlan" type="number" min="1" max="4094" value="${f.vlan || ""}" placeholder="${esc(t("ui.ports.none"))}"><span class="hint">${esc(t("ui.ports.vlan_hint"))}</span></label>
          <label class="f">${esc(t("ui.ports.ipv4"))}<input name="ipv4" value="${esc(f.ipv4)}" placeholder="${ph.v4}"><span class="hint">${esc(t("ui.ports.addr_hint"))}</span></label>
          <label class="f">${esc(t("ui.ports.ipv6"))}<input name="ipv6" value="${esc(f.ipv6)}" placeholder="${ph.v6}"><span class="hint">${esc(t("ui.ports.addr_hint"))}</span></label>
        </form>
        <div class="actions" style="margin:.6rem 0 1rem"><button class="primary" data-apply="${p.port}" ${busy() ? "disabled" : ""}>${esc(t("ui.ports.apply"))}</button></div>
        <h3>${esc(t("ui.ports.state"))}</h3>
        <div class="scroll-x"><table class="kv ports-state">
          <tr><th></th><th>${esc(t("ui.ports.saved"))}</th><th>${esc(t("ui.ports.actual"))}</th></tr>
          <tr><th>VLAN</th><td>${p.settings.vlan ? esc(String(p.settings.vlan)) : none}</td>
            <td>${!s.supported ? "—" : p.settings.vlan ? (p.vlan_link ? `${esc(p.vlan_link.name)} ${linkTag(p.vlan_link)}` : `<span class="tag err">${esc(t("ui.dash.missing"))}</span>`) : none}</td></tr>
          <tr><th>IPv4</th><td>${p.settings.ipv4 ? esc(p.settings.ipv4) : none}</td><td>${s.supported ? addrList(l3, false) : "—"}</td></tr>
          <tr><th>IPv6</th><td>${p.settings.ipv6 ? esc(p.settings.ipv6) : none}</td><td>${s.supported ? addrList(l3, true) : "—"}</td></tr>
          ${p.settings.vlan && phys ? `<tr><th>${esc(t("ui.ports.phys_addrs", { ifname: phys.name }))}</th><td>${none}</td><td>${addrList(phys, null)}</td></tr>` : ""}
          <tr><th>${esc(t("ui.dash.link"))}</th><td></td><td>${!s.supported ? "—" : phys ? linkTag(phys) : `<span class="tag err">${esc(t("ui.dash.missing"))}</span>`}</td></tr>
          <tr><th>${esc(t("ui.dash.speed"))}</th><td></td><td>${esc(phys?.speed || "—")}</td></tr>
          <tr><th>MAC</th><td></td><td class="small">${esc(phys?.mac || "—")}</td></tr>
          ${p.rx_vlan_offload != null ? `<tr><th>rx-vlan-offload</th><td></td><td>${esc(p.rx_vlan_offload ? "on" : "off")}</td></tr>` : ""}
        </table></div>
        ${p.networkd ? `<div class="notice">${esc(t("warn.ports.networkd", { ifname: p.ifname }))}</div>` : ""}
        ${s.supported && !s.error ? (p.diff.length === 0 ? `<p class="small" style="color:var(--green)">${esc(t("ui.ports.in_sync"))}</p>` :
          `<div class="notice"><strong>${esc(t("ui.ports.differs"))}</strong><ul>${p.diff.map((d) => `<li>${esc(msgText(d))}</li>`).join("")}</ul></div>`) : ""}
      </section>`;
    }).join("");
  };
  draw(kept?.forms);
  beforeRedraw = () => { portsDraft = { forms: { a: readPort("a"), b: readPort("b") }, notes }; };
  view.addEventListener("click", async (e) => {
    const btn = (e.target as HTMLElement).closest("[data-apply]") as HTMLButtonElement | null;
    if (!btn) return;
    const port = btn.dataset.apply!;
    const cur = st!.ports.find((p) => p.port === port)!;
    const next = readPort(port);
    const lines = settingsChanges(cur.settings, next);
    const msg = t("ui.ports.confirm", { port: PORT_LABEL[port], ifname: cur.ifname }) + "\n\n" +
      (lines.length ? lines.join("\n") : t("ui.ports.confirm_same")) + "\n\n" + t("ui.ports.confirm_outage");
    if (!confirm(msg)) return;
    const forms = { a: readPort("a"), b: readPort("b") };
    btn.disabled = true;
    try {
      const r = await api.setPort(port, next);
      st = r.status;
      notes[port] = !r.status.supported ? `<div class="notice ok">${esc(t("ui.ports.saved_only"))}</div>` : `<div class="notice ok">${esc(t("ui.ports.applied"))}${r.changes.length ? `<ul>${r.changes.map((c) => `<li>${esc(msgText(c))}</li>`).join("")}</ul>` :
        ` ${esc(t("ui.ports.nothing_changed"))}`}</div>`;
      delete forms[port as "a" | "b"];
      toast(t(r.status.supported ? "ui.ports.applied_toast" : "ui.ports.saved_toast", { port: PORT_LABEL[port] }));
    } catch (err) {
      notes[port] = `<div class="notice err">${esc((err as Error).message)}</div>`;
      st = (await api.ports().catch(() => null)) ?? st;
    }
    draw(forms);
  });
  // enable or disable the apply buttons as tests and injections start and end
  let wasBusy = busy();
  listeners.add(() => {
    if (busy() === wasBusy) return;
    wasBusy = busy();
    draw({ a: readPort("a"), b: readPort("b") });
  });
}

// ---- route injection --------------------------------------------------------------

const INJ_STATES = ["bgp_wait", "advertising", "advertised", "stopping", "stopped"];
const INJ_STEPS = INJ_STATES.slice(0, 4); // the running states, shown as steps
const injLabel = (s: string) => (INJ_STATES.includes(s) ? t("state.inject." + s) : s);
const injRunning = () => !!status && status.inject.state !== "stopped";
let injEvents: Ev[] = [];

// lengthSummary formats routes per prefix length as "/16 12,345 · /17 ...".
function lengthSummary(l: Record<string, number>): string {
  return Object.keys(l).map(Number).sort((a, b) => a - b).map((k) => `/${k}${NBSP}${fmtInt(l[String(k)])}`).join(" · ");
}

function plansTable(plans: FamilyPlan[], asPath: string): string {
  if (plans.length === 0) return "";
  return `<div class="scroll-x"><table><tr><th>${esc(t("ui.inj.family"))}</th><th class="num">${esc(t("ui.inj.count"))}</th><th>${esc(t("ui.inj.method"))}</th><th>${esc(t("ui.inj.range"))}</th><th class="num">${esc(t("ui.inj.span"))}</th></tr>
    ${plans.map((p) => `<tr><td>${esc(p.family)}</td><td class="num">${fmtInt(p.count)}</td><td>${esc(t(p.method === "internet" ? "ui.inj.method_internet" : "ui.inj.method_increment"))}</td>
      <td><span class="nowrap">${esc(p.first)}</span> – <span class="nowrap">${esc(p.last)}</span><div class="small muted">${lengthSummary(p.lengths)}</div></td>
      <td class="num nowrap">${p.span_pct < 0.0001 ? "< 0.0001" : fmtNum(p.span_pct, p.span_pct < 0.1 ? 4 : 1)}%</td></tr>`).join("")}</table></div>
    <p class="small" style="margin-top:.6rem">${esc(t("ui.inj.as_path_sent"))} <code>${esc(asPath)}</code></p>`;
}

function injectForm(c: InjectConfig, ports: PortsStatus | undefined): string {
  const f = (label: string, name: string, val: unknown, attrs = "", hint = "") =>
    `<label class="f">${esc(label)}<input name="${name}" value="${esc(val)}" ${attrs}>${hint ? `<span class="hint">${esc(hint)}</span>` : ""}</label>`;
  const sel = (label: string, name: string, v: string, opts: [string, string][]) =>
    `<label class="f">${esc(label)}<select name="${name}">${opts.map(([o, l]) => `<option value="${o}" ${o === v ? "selected" : ""}>${esc(l)}</option>`).join("")}</select></label>`;
  const fam = (key: "ipv4" | "ipv6", name: string, r: InjectRoutes, ph: string, lenHint: string) => `
    <div class="inj-fam ${key}" data-fam="${key}"><h3>${name}</h3><div class="fields">
      ${f(t("ui.inj.count"), key + ".count", r.count, 'type="number" min="1" max="2000000"')}
      ${sel(t("ui.inj.method"), key + ".method", r.method, [["increment", t("ui.inj.method_increment")], ["internet", t("ui.inj.method_internet")]])}
      ${f(t("ui.inj.start"), key + ".start", r.start, `placeholder="${ph}"`)}
      ${f(t("ui.inj.min_len"), key + ".min_len", r.min_len, 'type="number" data-internet')}
      ${f(t("ui.inj.max_len"), key + ".max_len", r.max_len, 'type="number" data-internet')}
    </div><p class="hint" data-hint="increment">${esc(t("ui.inj.increment_hint", { len: key === "ipv4" ? "/24" : "/48" }))}</p>
    <p class="hint" data-hint="internet">${esc(lenHint)}</p></div>`;
  return `
  <fieldset><legend>${esc(t("ui.inj.port_a"))}</legend>${portsSummary(ports, ["a"])}<p class="hint">${esc(t("ui.inj.port_a_hint"))}</p></fieldset>
  <fieldset><legend>BGP</legend><div class="fields">
    ${f(t("ui.cfg.local_as"), "bgp.local_as", c.bgp.local_as, 'type="number" min="1"')}
    ${f(t("ui.cfg.peer_as"), "bgp.peer_as", c.bgp.peer_as, 'type="number" min="1"')}
    ${f(t("ui.cfg.peer4"), "bgp.peer4", c.bgp.peer4, 'placeholder="192.0.2.2" data-fam-field="ipv4"')}
    ${f(t("ui.cfg.peer6"), "bgp.peer6", c.bgp.peer6, 'placeholder="2001:db8:a::2" data-fam-field="ipv6"')}
    ${f(t("ui.cfg.router_id"), "bgp.router_id", c.bgp.router_id, 'placeholder="192.0.2.1"')}
    ${sel(t("ui.cfg.mode"), "bgp.mode", c.bgp.mode, [["active", t("ui.cfg.mode_active")], ["passive", t("ui.cfg.mode_passive")]])}
    ${f(t("ui.cfg.hold_time"), "bgp.hold_time", c.bgp.hold_time, 'type="number" min="0"')}
    ${f(t("ui.cfg.keepalive"), "bgp.keepalive", c.bgp.keepalive, 'type="number" min="1"')}
    ${sel("Extended Message", "bgp.extended_message", c.bgp.extended_message, [["auto", t("ui.cfg.extmsg_auto")], ["on", t("ui.cfg.extmsg_on")], ["off", t("ui.cfg.extmsg_off")]])}
  </div><label class="f check" style="margin-top:.6rem"><input type="checkbox" name="bgp.combined" ${c.bgp.combined ? "checked" : ""}>${esc(t("ui.cfg.combined"))}</label></fieldset>
  <fieldset><legend>${esc(t("ui.inj.routes"))}</legend>
    <div class="fields" style="margin-bottom:1rem">
      ${sel(t("ui.inj.family"), "family", c.family, [["ipv4", t("ui.inj.family_ipv4")], ["ipv6", t("ui.inj.family_ipv6")], ["both", t("ui.inj.family_both")]])}
    </div>
    <div class="grid two">
      ${fam("ipv4", "IPv4", c.ipv4, "1.0.0.0", t("ui.inj.len_hint", { lo: 8, hi: 32 }))}
      ${fam("ipv6", "IPv6", c.ipv6, "2400::", t("ui.inj.len_hint", { lo: 16, hi: 64 }))}
    </div>
    <p class="hint">${esc(t("ui.inj.routes_hint"))}</p>
  </fieldset>
  <fieldset><legend>${esc(t("ui.inj.attrs"))}</legend><div class="fields wide">
    ${f("COMMUNITY", "attrs.communities", c.attrs.communities, 'placeholder="65001:100 no-export"', t("ui.inj.communities_hint"))}
    ${f(t("ui.inj.large_community"), "attrs.large_communities", c.attrs.large_communities, 'placeholder="65001:1:2"', t("ui.inj.large_hint"))}
    ${f(t("ui.inj.as_path"), "attrs.as_path", c.attrs.as_path, 'placeholder="65001 65010"', t("ui.inj.as_path_hint"))}
  </div><p class="hint">${esc(t("ui.inj.fixed_attrs"))}</p></fieldset>
  <fieldset><legend>${esc(t("ui.inj.stop_action"))}</legend><div class="fields wide">
    ${sel(t("ui.inj.stop_action"), "stop", c.stop, [["withdraw", t("ui.inj.stop_withdraw")], ["close", t("ui.inj.stop_close")]])}
  </div></fieldset>`;
}

function readInjectForm(root: HTMLElement, base: InjectConfig): InjectConfig {
  const c: InjectConfig = JSON.parse(JSON.stringify(base));
  for (const el of $$("input[name], select[name]", root)) {
    const inp = el as HTMLInputElement;
    const path = inp.name.split(".");
    let o: any = c;
    for (let i = 0; i < path.length - 1; i++) o = o[path[i]];
    const k = path[path.length - 1];
    if (inp.type === "checkbox") o[k] = inp.checked;
    else if (inp.type === "number") o[k] = inp.value === "" ? 0 : Number(inp.value);
    else o[k] = inp.value.trim();
  }
  return c;
}

// The injection settings being edited, kept across a language switch.
let injDraft: InjectConfig | null = null;

async function injectView(): Promise<Cleanup> {
  let cfg = injDraft ?? (await guard(api.injectConfig()));
  injDraft = null;
  if (!cfg) return;
  view.innerHTML = `
    <div class="page-head"><div><h1>${esc(t("ui.nav.inject"))}</h1><p class="muted">${esc(t("ui.inj.sub"))}</p></div>
      <div class="actions"><button class="primary" id="inj-start">${esc(t("ui.inj.start_btn"))}</button><button class="danger solid" id="inj-stop">${esc(t("ui.inj.stop_btn"))}</button></div></div>
    <div class="notice">${esc(t("ui.inj.caution"))}</div>
    <div id="inj-msg"></div>
    <section class="panel">
      <ol class="steps four" id="inj-steps">${INJ_STEPS.map((s) => `<li data-s="${s}">${esc(injLabel(s))}</li>`).join("")}</ol>
      <div class="figs" id="inj-figs"></div>
      <div class="bar" style="margin:.8rem 0 0" aria-hidden="true"><div id="inj-bar" style="width:0"></div></div>
    </section>
    <section class="panel"><h2>${esc(t("ui.bgp_sessions"))}</h2><div id="inj-sess"></div></section>
    <section class="panel"><h2>${esc(t("ui.inj.preview"))}</h2><div id="inj-plan"></div></section>
    <h2 style="margin-top:1.4rem">${esc(t("ui.inj.settings"))}</h2>
    <form id="inj-form" novalidate></form>
    <div id="inj-check"></div>
    <div class="actions"><button id="inj-save">${esc(t("ui.cfg.save"))}</button><button id="inj-validate">${esc(t("ui.inj.check"))}</button></div>
    <section class="panel" style="margin-top:1rem"><h2>${esc(t("ui.events"))}</h2><pre class="log" id="inj-log"></pre></section>`;
  const form = $("#inj-form") as HTMLFormElement;
  form.innerHTML = injectForm(cfg, await guard(api.ports()));
  let preview: InjectValidation | null = null;

  // Show the fields of the chosen families and methods only.
  const layout = () => {
    const fam = (form.querySelector("[name=family]") as HTMLSelectElement).value;
    const on = { ipv4: fam !== "ipv6", ipv6: fam !== "ipv4" } as Record<string, boolean>;
    $$(".inj-fam", form).forEach((el) => {
      const key = el.dataset.fam!;
      el.hidden = !on[key];
      const internet = (el.querySelector(`[name="${key}.method"]`) as HTMLSelectElement).value === "internet";
      $$("[data-internet]", el).forEach((i) => (i.closest("label")!.hidden = !internet));
      ($("[data-hint=increment]", el)).hidden = internet;
      ($("[data-hint=internet]", el)).hidden = !internet;
    });
    $$("[data-fam-field]", form).forEach((i) => (i.closest("label")!.hidden = !on[i.dataset.famField!]));
  };
  const lockForm = (lock: boolean) => {
    $$("input, select", form).forEach((el) => ((el as HTMLInputElement).disabled = lock));
    ($("#inj-save") as HTMLButtonElement).disabled = lock;
  };
  const showCheck = (v: InjectValidation | undefined) => {
    if (!v) return;
    preview = v;
    $("#inj-check").innerHTML = (v.ok ? `<div class="notice ok">${esc(t("ui.inj.valid", { n: v.routes ?? 0 }))}</div>` : `<div class="notice err">${esc(v.error)}</div>`) +
      (v.warnings ?? []).map((w) => `<div class="notice">${esc(msgText(w))}</div>`).join("");
    render();
  };
  let timer = 0;
  const check = () => { cfg = readInjectForm(form, cfg!); guard(api.validateInject(cfg)).then(showCheck); };
  form.addEventListener("input", () => { layout(); clearTimeout(timer); timer = window.setTimeout(check, 700); });
  form.addEventListener("change", layout);
  beforeRedraw = () => { injDraft = readInjectForm(form, cfg!); };
  layout();

  $("#inj-save").onclick = async () => {
    cfg = readInjectForm(form, cfg!);
    const r = await guard(api.saveInjectConfig(cfg));
    if (r) { showCheck(r); toast(r.ok ? t("ui.cfg.saved") : t("ui.cfg.saved_with_errors"), !r.ok); }
  };
  $("#inj-validate").onclick = check;
  $("#inj-start").onclick = async () => {
    cfg = readInjectForm(form, cfg!);
    injEvents = []; // events of this start arrive before the response
    try {
      const s = await api.injectStart(cfg);
      if (status) status.inject = s;
      toast(t("ui.inj.started"));
      render();
    } catch (e) {
      toast((e as Error).message, true);
      api.status(true).then((s) => { status = s; notify(); }).catch(() => {});
    }
  };
  $("#inj-stop").onclick = async () => {
    const by = status?.inject.started_by;
    const other = startedByOther(by);
    if (other && !confirm(t("ui.inj.confirm_stop_other", { name: actorName(by), at: dt(by?.at) }))) return;
    if (await guard(api.injectStop(other))) toast(t("ui.inj.stop_requested"));
  };

  const render = () => {
    if (!status) return;
    const s = status.inject;
    const running = s.state !== "stopped";
    const testBusy = status.progress.state !== "idle";
    ($("#inj-start") as HTMLButtonElement).disabled = running || testBusy;
    ($("#inj-stop") as HTMLButtonElement).disabled = !running || s.state === "stopping";
    lockForm(running);
    const cur = INJ_STEPS.indexOf(s.state);
    $$("#inj-steps li").forEach((li, i) => { li.className = !running ? "" : i < cur ? "done" : i === cur ? "now" : ""; });
    const msgs: string[] = [];
    if (running && s.started_by) msgs.push(`<p class="started-by small">${esc(t("ui.started_by_full", { name: actorName(s.started_by), at: dt(s.started_by.at), how: actorHow(s.started_by) }))}</p>`);
    if (testBusy) msgs.push(`<div class="notice err">${th("ui.inj.test_running", {}, { link: `<a href="#/run">${esc(t("ui.nav.run"))}</a>` })}</div>`);
    const err = msgText(s.error_msg, s.error);
    if (err) msgs.push(`<div class="notice err">${esc(t("ui.inj.last_error", { at: dt(s.error_at ?? undefined) }))}<br>${esc(err)}</div>`);
    $("#inj-msg").innerHTML = msgs.join("");
    $("#inj-figs").innerHTML = `
      <div class="fig"><div class="v">${esc(injLabel(s.state))}</div><div class="k">${esc(t("ui.inj.state"))}</div></div>
      <div class="fig"><div class="v">${fmtInt(s.advertised)} / ${fmtInt(s.total)}</div><div class="k">${esc(t("ui.inj.advertised"))}</div></div>
      <div class="fig"><div class="v">${ms(s.update_done_ms)}</div><div class="k">${esc(t("ui.inj.update_time"))}</div></div>
      <div class="fig"><div class="v">${running && s.elapsed_ms > 0 ? fmtSec(s.elapsed_ms) : "—"}</div><div class="k">${esc(t("ui.inj.elapsed"))}</div></div>
      <div class="fig"><div class="v">${fmtInt(s.rx_updates)}</div><div class="k">${esc(t("ui.run.rx_updates"))}</div></div>`;
    ($("#inj-bar") as HTMLElement).style.width = s.total ? (100 * s.advertised) / s.total + "%" : "0";
    const ss = s.sessions ?? [];
    $("#inj-sess").innerHTML = ss.length === 0 ? `<p class="muted">${esc(t("ui.inj.sessions_hint"))}</p>` :
      `<div class="scroll-x"><table><tr><th>${esc(t("ui.peer"))}</th><th>${esc(t("ui.state"))}</th><th class="num">${esc(t("ui.inj.advertised_short"))}</th><th class="num">${esc(t("ui.update_done"))}</th><th class="num">${esc(t("ui.inj.rx_short"))}</th></tr>
      ${ss.map((x) => `<tr><td>${esc(x.peer)}<div class="small muted">${esc(x.families.join(", "))}</div></td><td>${sessTag(x.state)}<div class="small muted">${esc(msgText(x.detail_msg, x.detail))}</div></td>
        <td class="num">${fmtInt(x.advertised)} / ${fmtInt(x.routes)}</td><td class="num">${ms(x.update_done_ms)}</td><td class="num">${fmtInt(x.rx_updates)}</td></tr>`).join("")}</table></div>`;
    // While running, show what is being injected; otherwise the check of the form.
    if (running && s.plans) $("#inj-plan").innerHTML = plansTable(s.plans, s.as_path ?? "");
    else if (preview?.ok && preview.plans) $("#inj-plan").innerHTML = plansTable(preview.plans, preview.as_path ?? "");
    else $("#inj-plan").innerHTML = `<p class="muted">${esc(t(preview && !preview.ok ? "ui.inj.preview_error" : "ui.inj.preview_hint"))}</p>`;
    const log = $("#inj-log");
    const atBottom = log.scrollTop + log.clientHeight >= log.scrollHeight - 4;
    log.textContent = injEvents.slice(-200).map(evText).join("\n") || t("ui.run.no_events");
    if (atBottom) log.scrollTop = log.scrollHeight;
  };
  listeners.add(render);
  render();
  check();
}

// ---- results ------------------------------------------------------------------------

async function resultsView(): Promise<Cleanup> {
  const list = (await guard(api.tests())) ?? [];
  view.innerHTML = `
    <div class="page-head"><div><h1>${esc(t("ui.nav.results"))}</h1><p class="muted">${esc(t("ui.res.sub"))}</p></div>
      <div class="actions"><button class="primary" id="cmp" disabled>${esc(t("ui.res.compare"))}</button></div></div>
    <section class="panel">${list.length === 0 ? `<div class="empty">${th("ui.res.empty", {}, { link: `<a href="#/run">${esc(t("ui.res.run_link"))}</a>` })}</div>` :
    `<div class="scroll-x"><table class="results"><thead><tr><th></th><th>${esc(t("ui.res.id"))}</th><th>${esc(t("ui.res.started"))}</th><th>${esc(t("ui.res.end_reason"))}</th><th class="num">${esc(t("ui.res.routes"))}</th><th class="num">${esc(t("ui.res.ratio"))}</th><th class="num">50%</th><th class="num">99%</th><th class="num">${esc(t("ui.res.convergence"))}</th><th>${esc(t("ui.res.started_by"))}</th><th>${esc(t("ui.res.note"))}</th></tr></thead><tbody>
    ${list.map((s: Summary) => `<tr><td><input type="checkbox" data-id="${esc(s.id)}" aria-label="${esc(t("ui.res.include", { id: s.id }))}"></td>
      <td class="nowrap"><a href="#/results/${esc(s.id)}">${esc(s.id)}</a></td><td class="small nowrap">${dt(s.started_at)}</td><td>${endTag(s.end_reason)}</td>
      <td class="num">${fmtInt(s.metrics.total)}</td><td class="num">${pct(s.metrics.reached, s.metrics.total)}</td>
      <td class="num">${ms(s.metrics.p50_ms)}</td><td class="num">${ms(s.metrics.p99_ms)}</td><td class="num">${ms(s.metrics.p100_ms)}</td>
      <td class="small actor" title="${esc(s.started_by ? actorFull(s.started_by) : "")}">${s.started_by ? esc(actorShort(s.started_by)) : "—"}${s.stopped_by ? `<div class="muted">${esc(t("ui.res.aborted_by", { name: actorShort(s.stopped_by) }))}</div>` : ""}</td><td class="small">${esc(s.note ?? "")}</td></tr>`).join("")}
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
    <div class="page-head"><div><h1>${esc(t("ui.det.title", { id: m.id }))}</h1><p class="muted head-meta"><span>${esc(t("ui.det.started", { at: dt(m.started_at) }))}</span>${endTag(m.end_reason)}${m.started_by ? `<span>${esc(t("ui.det.started_by", { name: actorName(m.started_by) }))}</span>` : ""}${m.stopped_by ? `<span>${esc(t("ui.res.aborted_by", { name: actorName(m.stopped_by) }))}</span>` : ""}${c.note ? `<span>${esc(c.note)}</span>` : ""}</p></div>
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
      <tr><th>${esc(t("ui.port_a"))}</th><td>${portRecordText(m.ports?.a, c.port_a?.ipv4, c.port_a?.ipv6)}</td></tr>
      <tr><th>${esc(t("ui.det.port_b_gw"))}</th><td>${portRecordText(m.ports?.b, c.port_b.ipv4, c.port_b.ipv6)} → ${esc([c.port_b.gateway4, c.port_b.gateway6].filter(Boolean).join(" / "))}</td></tr>
      <tr><th>BGP</th><td>${esc(t("ui.det.bgp_v", { local: String(c.bgp.local_as), peer: String(c.bgp.peer_as), peers: [c.bgp.peer4, c.bgp.peer6].filter(Boolean).join(" / "), mode: t(c.bgp.mode === "passive" ? "ui.det.passive" : "ui.det.active"), hold: c.bgp.hold_time }))}</td></tr>
      ${(c.blocks ?? []).map((b, i) => `<tr><th>${esc(t("ui.det.block", { n: i + 1 }))}</th><td>${esc(t("ui.det.block_v", { start: b.start, step: b.step, count: b.count }))}${b.as_path ? `, AS_PATH ${esc(b.as_path)}` : ""}${b.communities ? `, COMMUNITY ${esc(b.communities)}` : ""}${b.med != null ? `, MED ${b.med}` : ""}</td></tr>`).join("")}
      <tr><th>${esc(t("ui.probe"))}</th><td>${esc(t("ui.det.probe_v", { period: c.probe.period_ms, port: String(c.probe.dst_port) }))}</td></tr>
      <tr><th>${esc(t("ui.det.started_by_row"))}</th><td>${m.started_by ? esc(actorFull(m.started_by)) : esc(t("ui.det.no_actor"))}</td></tr>
      ${m.stopped_by ? `<tr><th>${esc(t("ui.det.stopped_by_row"))}</th><td>${esc(actorFull(m.stopped_by))} · ${dt(m.stopped_by.at)}</td></tr>` : ""}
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
    <section class="panel"><h2>${esc(t("ui.det.metrics"))}</h2><div class="scroll-x">${metricsTable(metas.map((m) => ({ name: m.config.note ? `${m.id} (${m.config.note})` : m.id, m: m.metrics })))}</div></section>
    <section class="panel"><h2>${esc(t("ui.cmp.tests"))}</h2><div class="scroll-x"><table><tr><th>${esc(t("ui.res.id"))}</th><th>${esc(t("ui.res.started"))}</th><th>${esc(t("ui.res.end_reason"))}</th><th>${esc(t("ui.res.started_by"))}</th><th>${esc(t("ui.det.stopped_by_row"))}</th></tr>
      ${metas.map((m) => `<tr><td class="nowrap"><a href="#/results/${esc(m.id)}">${esc(m.id)}</a></td><td class="small nowrap">${dt(m.started_at)}</td><td>${endTag(m.end_reason)}</td>
        <td class="small">${m.started_by ? esc(actorFull(m.started_by)) : "—"}</td><td class="small">${m.stopped_by ? esc(actorFull(m.stopped_by)) : "—"}</td></tr>`).join("")}</table></div></section>`;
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

// ---- accounts: login, password, API tokens ----------------------------------------

const pad2 = (n: number) => String(n).padStart(2, "0");
// localDate returns YYYY-MM-DD of a time in local time (for <input type=date>).
function localDate(v: string | Date | null | undefined): string {
  if (!v) return "";
  const d = typeof v === "string" ? new Date(v) : v;
  return isNaN(d.getTime()) ? "" : `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())}`;
}
// endOfDay returns the last second of a local date as RFC 3339: an expiry
// date means "usable through that day".
function endOfDay(date: string): string | null {
  const m = date.match(/^(\d{4})-(\d{2})-(\d{2})$/);
  return m ? new Date(+m[1], +m[2] - 1, +m[3], 23, 59, 59).toISOString() : null;
}
const charCount = (s: string) => [...s].length;
const MIN_PASSWORD = 12;

function langSwitch(): string {
  return `<div class="lang-switch" role="group" aria-label="${esc(t("ui.nav.lang"))}">
    <button type="button" data-lang="en" lang="en" aria-pressed="${currentLang() === "en"}">English</button><button type="button" data-lang="ja" lang="ja" aria-pressed="${currentLang() === "ja"}">日本語</button></div>`;
}
const brandLine = `<div class="brand-line"><svg viewBox="0 0 40 24" aria-hidden="true"><path d="M2 22 C12 22 14 4 38 2" /></svg><span>RouteVolley</span></div>`;

let loginDraft = "";

async function loginView(): Promise<Cleanup> {
  if (anonReason === "no_accounts") {
    view.innerHTML = `<div class="login-wrap"><section class="panel login">${brandLine}
      <h1>${esc(t("ui.login.setup_title"))}</h1>
      <p>${esc(t("ui.login.setup_text"))}</p>
      <pre class="cmd">sudo routevolley user add -admin ${esc(t("ui.login.setup_name"))}</pre>
      <p class="muted small">${esc(t("ui.login.setup_after"))}</p>
      <button class="primary" id="retry">${esc(t("ui.login.retry"))}</button>
      ${langSwitch()}</section></div>`;
    $("#retry").onclick = () => void checkAuth();
  } else {
    view.innerHTML = `<div class="login-wrap"><section class="panel login">${brandLine}
      <h1>${esc(t("ui.login.title"))}</h1>
      <div id="login-msg">${anonReason === "unreachable" ? `<div class="notice err">${esc(t("ui.login.unreachable"))}</div>` : ""}</div>
      <form id="login-form" novalidate>
        <label class="f">${esc(t("ui.login.user"))}<input name="user" autocomplete="username" autocapitalize="none" spellcheck="false" required value="${esc(loginDraft)}"></label>
        <label class="f">${esc(t("ui.login.password"))}<input name="password" type="password" autocomplete="current-password" required></label>
        <button class="primary" type="submit">${esc(t("ui.login.submit"))}</button>
      </form>
      ${langSwitch()}</section></div>`;
    const form = $("#login-form") as HTMLFormElement;
    const user = form.elements.namedItem("user") as HTMLInputElement;
    const pw = form.elements.namedItem("password") as HTMLInputElement;
    beforeRedraw = () => { loginDraft = user.value; };
    form.onsubmit = async (ev) => {
      ev.preventDefault();
      const btn = form.querySelector("button") as HTMLButtonElement;
      btn.disabled = true;
      try {
        me = await api.login(user.value.trim(), pw.value);
        anonReason = "";
        loginDraft = "";
        updateUser();
        if (!me.user?.must_change) await startLive();
        await route();
      } catch (e) {
        $("#login-msg").innerHTML = `<div class="notice err" role="alert">${esc((e as Error).message)}</div>`;
        pw.value = "";
        pw.focus();
        btn.disabled = false;
      }
    };
    (user.value ? pw : user).focus();
  }
  $$("[data-lang]").forEach((b) => (b.onclick = () => switchLang(b.dataset.lang as Lang)));
}

async function passwordView(forced: boolean): Promise<Cleanup> {
  view.innerHTML = `
    <div class="page-head"><div><h1>${esc(t("ui.pw.title"))}</h1><p class="muted">${esc(t("ui.pw.sub", { min: MIN_PASSWORD }))}</p></div></div>
    ${forced ? `<div class="notice">${esc(t("ui.pw.forced"))}</div>` : ""}
    <section class="panel"><form id="pw-form" class="stack" novalidate>
      <input type="text" name="username" autocomplete="username" value="${esc(myName())}" hidden>
      <label class="f">${esc(t("ui.pw.current"))}<input name="current" type="password" autocomplete="current-password" required></label>
      <label class="f">${esc(t("ui.pw.new"))}<input name="new" type="password" autocomplete="new-password" required minlength="${MIN_PASSWORD}"></label>
      <label class="f">${esc(t("ui.pw.confirm"))}<input name="confirm" type="password" autocomplete="new-password" required></label>
      <div id="pw-msg"></div>
      <div class="actions"><button class="primary" type="submit">${esc(t("ui.pw.submit"))}</button>${forced ? `<button type="button" id="pw-logout">${esc(t("ui.nav.logout"))}</button>` : ""}</div>
    </form></section>`;
  const form = $("#pw-form") as HTMLFormElement;
  const val = (n: string) => (form.elements.namedItem(n) as HTMLInputElement).value;
  const fail = (m: string) => { $("#pw-msg").innerHTML = `<div class="notice err" role="alert">${esc(m)}</div>`; };
  if (forced) $("#pw-logout").onclick = () => void logout();
  form.onsubmit = async (ev) => {
    ev.preventDefault();
    if (charCount(val("new")) < MIN_PASSWORD) return fail(t("err.auth.password_short", { min: MIN_PASSWORD }));
    if (val("new") !== val("confirm")) return fail(t("ui.pw.mismatch"));
    try {
      await api.changePassword(val("current"), val("new"));
    } catch (e) {
      if (e instanceof ApiError && e.status === 401) return;
      return fail((e as Error).message);
    }
    toast(t("ui.pw.changed"));
    if (forced) {
      me = await api.me();
      updateUser();
      await startLive();
      if (location.hash !== "#/") location.hash = "#/";
      else await route();
    } else {
      form.reset();
      $("#pw-msg").innerHTML = "";
    }
  };
  (form.elements.namedItem("current") as HTMLInputElement).focus();
}

const expiryText = (v?: string | null) => (v ? dt(v) : t("ui.no_expiry"));

async function tokensView(): Promise<Cleanup> {
  view.innerHTML = `
    <div class="page-head"><div><h1>${esc(t("ui.nav.tokens"))}</h1><p class="muted">${esc(t("ui.tok.sub"))}</p></div></div>
    <section class="panel"><h2>${esc(t("ui.tok.issue"))}</h2>
      <form id="tok-form" novalidate><div class="fields top">
        <label class="f">${esc(t("ui.tok.name"))}<input name="name" maxlength="64" required placeholder="${esc(t("ui.tok.name_ph"))}"></label>
        <label class="f">${esc(t("ui.tok.expires"))}<input name="expires" type="date" min="${localDate(new Date())}"><span class="hint">${esc(t("ui.tok.expires_hint"))}</span></label>
      </div><div class="actions" style="margin-top:.8rem"><button class="primary" type="submit">${esc(t("ui.tok.issue_btn"))}</button></div></form>
      <div id="tok-new"></div>
    </section>
    <section class="panel"><h2>${esc(t("ui.tok.list"))}</h2><div id="tok-list"><p class="muted">${esc(t("ui.loading"))}</p></div></section>`;
  const load = async () => {
    const list = await guard(api.tokens());
    if (!list) return;
    $("#tok-list").innerHTML = list.length === 0 ? `<p class="muted">${esc(t("ui.tok.none"))}</p>` :
      `<div class="scroll-x"><table><tr><th>${esc(t("ui.tok.name"))}</th><th>ID</th><th>${esc(t("ui.tok.created"))}</th><th>${esc(t("ui.tok.expires"))}</th><th></th></tr>
      ${list.map((x: TokenInfo) => `<tr><td>${esc(x.name)}${x.expired ? ` <span class="tag err">${esc(t("ui.tok.expired"))}</span>` : ""}</td><td class="small">${esc(x.id)}</td>
        <td class="small nowrap">${dt(x.created_at)}</td><td class="small nowrap">${esc(expiryText(x.expires_at))}</td>
        <td><button class="danger" data-del="${esc(x.id)}" data-name="${esc(x.name)}">${esc(t("ui.delete"))}</button></td></tr>`).join("")}</table></div>`;
  };
  view.addEventListener("click", async (ev) => {
    const b = (ev.target as HTMLElement).closest("[data-del]") as HTMLElement | null;
    if (b) {
      if (!confirm(t("ui.tok.confirm_delete", { name: b.dataset.name ?? "" }))) return;
      try { await api.deleteToken(b.dataset.del!); } catch (e) { toast((e as Error).message, true); return; }
      toast(t("ui.toast.deleted"));
      await load();
      return;
    }
    if ((ev.target as HTMLElement).id === "tok-copy") {
      const v = $("#tok-secret").textContent ?? "";
      navigator.clipboard?.writeText(v).then(() => toast(t("ui.tok.copied")), () => toast(t("ui.tok.copy_failed"), true));
    }
  });
  const form = $("#tok-form") as HTMLFormElement;
  form.onsubmit = async (ev) => {
    ev.preventDefault();
    const name = (form.elements.namedItem("name") as HTMLInputElement).value.trim();
    const exp = (form.elements.namedItem("expires") as HTMLInputElement).value;
    const r = await guard(api.createToken(name, exp ? endOfDay(exp) : null));
    if (!r || !r.token) return;
    form.reset();
    $("#tok-new").innerHTML = `<div class="notice ok" style="margin-top:1rem"><strong>${esc(t("ui.tok.created_title", { name: r.name }))}</strong>
      <p>${esc(t("ui.tok.copy_now"))}</p><p class="secret" id="tok-secret">${esc(r.token)}</p>
      <div class="actions"><button type="button" id="tok-copy">${esc(t("ui.tok.copy"))}</button></div>
      <p class="small" style="margin-top:.8rem">${esc(t("ui.tok.example"))}</p>
      <pre class="cmd">curl -H "Authorization: Bearer ${esc(r.token)}" ${esc(location.origin)}/api/status</pre></div>`;
    await load();
  };
  await load();
  return () => { $("#tok-new").innerHTML = ""; }; // the secret is shown once
}

// ---- admins: accounts and operation log ----------------------------------------------

function userState(u: UserInfo): string {
  const tags: string[] = [];
  if (u.disabled) tags.push(`<span class="tag err">${esc(t("ui.users.state.disabled"))}</span>`);
  else if (u.expired) tags.push(`<span class="tag err">${esc(t("ui.users.state.expired"))}</span>`);
  else tags.push(`<span class="tag ok">${esc(t("ui.users.state.enabled"))}</span>`);
  if (u.locked_until) tags.push(`<span class="tag warn">${esc(t("ui.users.locked_until", { at: dt(u.locked_until) }))}</span>`);
  if (u.must_change) tags.push(`<span class="tag">${esc(t("ui.users.state.must_change"))}</span>`);
  return tags.join(" ");
}

function roleSelect(v: string): string {
  return `<select name="role">${[["user", t("ui.role.user")], ["admin", t("ui.role.admin")]].map(([o, l]) => `<option value="${o}" ${o === v ? "selected" : ""}>${esc(l)}</option>`).join("")}</select>`;
}

async function usersView(): Promise<Cleanup> {
  const list = (await guard(api.users())) ?? [];
  view.innerHTML = `
    <div class="page-head"><div><h1>${esc(t("ui.nav.users"))}</h1><p class="muted">${esc(t("ui.users.sub"))}</p></div>
      <div class="actions"><button class="primary" id="u-add">${esc(t("ui.users.add"))}</button></div></div>
    <section class="panel" id="u-form" hidden></section>
    <section class="panel"><div class="scroll-x"><table><tr><th>${esc(t("ui.users.name"))}</th><th>${esc(t("ui.users.display_name"))}</th><th>${esc(t("ui.users.role"))}</th>
      <th>${esc(t("ui.users.state"))}</th><th>${esc(t("ui.users.expires"))}</th><th>${esc(t("ui.users.last_login"))}</th><th class="num">${esc(t("ui.users.tokens"))}</th><th></th></tr>
      ${list.map((u) => `<tr><td>${esc(u.name)}</td><td>${esc(u.display_name)}</td><td>${esc(t(u.role === "admin" ? "ui.role.admin" : "ui.role.user"))}</td>
        <td>${userState(u)}</td><td class="small nowrap">${u.expires_at ? `<span class="${u.expired ? "tag err" : ""}">${dt(u.expires_at)}</span>` : esc(t("ui.no_expiry"))}</td>
        <td class="small nowrap">${u.last_login ? dt(u.last_login) : "—"}</td><td class="num">${fmtInt(u.tokens)}</td>
        <td><button data-edit="${esc(u.name)}">${esc(t("ui.users.edit"))}</button></td></tr>`).join("")}</table></div></section>`;
  const panel = $("#u-form");
  const close = () => { panel.hidden = true; panel.innerHTML = ""; };
  const msg = (m: string) => { $("#u-msg", panel).innerHTML = `<div class="notice err" role="alert">${esc(m)}</div>`; };
  const field = (f: HTMLFormElement, n: string) => f.elements.namedItem(n) as HTMLInputElement;
  const pwField = (label: string, hint: string, required: boolean) => `<label class="f">${esc(label)}<input name="password" type="password" autocomplete="new-password" ${required ? "required" : ""}><span class="hint">${esc(hint)}</span></label>`;
  const today = localDate(new Date());
  $("#u-add").onclick = () => {
    panel.hidden = false;
    panel.innerHTML = `<h2>${esc(t("ui.users.add"))}</h2><form novalidate><div class="fields top">
      <label class="f">${esc(t("ui.users.name"))}<input name="name" required maxlength="32" autocapitalize="none" spellcheck="false" autocomplete="off"><span class="hint">${esc(t("ui.users.name_hint"))}</span></label>
      <label class="f">${esc(t("ui.users.display_name"))}<input name="display_name" maxlength="64"></label>
      <label class="f">${esc(t("ui.users.role"))}${roleSelect("user")}</label>
      ${pwField(t("ui.users.initial_password"), t("ui.users.initial_password_hint", { min: MIN_PASSWORD }), true)}
      <label class="f">${esc(t("ui.users.expires"))}<input name="expires" type="date" min="${today}"><span class="hint">${esc(t("ui.users.expires_hint"))}</span></label>
      </div><div id="u-msg" style="margin-top:.8rem"></div>
      <div class="actions"><button class="primary" type="submit">${esc(t("ui.users.create"))}</button><button type="button" data-cancel>${esc(t("ui.cancel"))}</button></div></form>`;
    const f = $("form", panel) as HTMLFormElement;
    field(f, "name").focus();
    f.onsubmit = async (ev) => {
      ev.preventDefault();
      if (charCount(field(f, "password").value) < MIN_PASSWORD) return msg(t("err.auth.password_short", { min: MIN_PASSWORD }));
      try {
        await api.addUser({ name: field(f, "name").value.trim(), display_name: field(f, "display_name").value.trim(), role: (f.elements.namedItem("role") as HTMLSelectElement).value,
          password: field(f, "password").value, expires_at: field(f, "expires").value ? endOfDay(field(f, "expires").value) : null });
      } catch (e) { return msg((e as Error).message); }
      toast(t("ui.users.created", { name: field(f, "name").value.trim() }));
      await route();
    };
  };
  const edit = (u: UserInfo) => {
    panel.hidden = false;
    panel.innerHTML = `<h2>${esc(t("ui.users.edit_title", { name: u.name }))}</h2><form novalidate><div class="fields top">
      <label class="f">${esc(t("ui.users.display_name"))}<input name="display_name" maxlength="64" value="${esc(u.display_name)}"></label>
      <label class="f">${esc(t("ui.users.role"))}${roleSelect(u.role)}</label>
      <label class="f">${esc(t("ui.users.expires"))}<input name="expires" type="date" value="${esc(localDate(u.expires_at))}"><span class="hint">${esc(t("ui.users.expires_hint"))}</span></label>
      ${pwField(t("ui.users.reset_password"), t("ui.users.reset_password_hint", { min: MIN_PASSWORD }), false)}
      </div>
      <label class="f check" style="margin-top:.8rem"><input type="checkbox" name="disabled" ${u.disabled ? "checked" : ""}>${esc(t("ui.users.disable"))}</label>
      <div id="u-msg" style="margin-top:.8rem"></div>
      <div class="actions"><button class="primary" type="submit">${esc(t("ui.users.save"))}</button><button type="button" data-cancel>${esc(t("ui.cancel"))}</button>
        <button type="button" class="danger" id="u-del">${esc(t("ui.users.delete"))}</button></div></form>`;
    const f = $("form", panel) as HTMLFormElement;
    panel.scrollIntoView({ block: "nearest" });
    f.onsubmit = async (ev) => {
      ev.preventDefault();
      const change: Record<string, unknown> = {
        display_name: field(f, "display_name").value.trim(),
        role: (f.elements.namedItem("role") as HTMLSelectElement).value,
        disabled: field(f, "disabled").checked,
      };
      const exp = field(f, "expires").value;
      if (exp !== localDate(u.expires_at)) change.expires_at = exp ? endOfDay(exp) : null;
      const pw = field(f, "password").value;
      if (pw) {
        if (charCount(pw) < MIN_PASSWORD) return msg(t("err.auth.password_short", { min: MIN_PASSWORD }));
        change.password = pw;
      }
      try { await api.updateUser(u.name, change); } catch (e) { return msg((e as Error).message); }
      toast(t("ui.users.saved", { name: u.name }));
      if (u.name === myName()) await checkAuth(); // own role or state changed
      else await route();
    };
    $("#u-del", panel).onclick = async () => {
      if (!confirm(t("ui.users.confirm_delete", { name: u.name }))) return;
      try { await api.deleteUser(u.name); } catch (e) { return msg((e as Error).message); }
      toast(t("ui.toast.deleted"));
      if (u.name === myName()) await checkAuth();
      else await route();
    };
  };
  view.addEventListener("click", (ev) => {
    const el = ev.target as HTMLElement;
    if (el.closest("[data-cancel]")) close();
    const b = el.closest("[data-edit]") as HTMLElement | null;
    const u = b && list.find((x) => x.name === b.dataset.edit);
    if (u) edit(u);
  });
}

let auditFilter: { from: string; to: string; user: string } | null = null;

async function auditView(): Promise<Cleanup> {
  const now = new Date();
  const f = auditFilter ?? { from: localDate(new Date(now.getFullYear(), now.getMonth(), now.getDate() - 6)), to: localDate(now), user: "" };
  const users = (await api.users().catch(() => [] as UserInfo[])).map((u) => u.name);
  view.innerHTML = `
    <div class="page-head"><div><h1>${esc(t("ui.nav.audit"))}</h1><p class="muted">${esc(t("ui.audit.sub"))}</p></div></div>
    <section class="panel"><form id="a-form" novalidate><div class="fields top">
      <label class="f">${esc(t("ui.audit.from"))}<input name="from" type="date" value="${esc(f.from)}" required></label>
      <label class="f">${esc(t("ui.audit.to"))}<input name="to" type="date" value="${esc(f.to)}" required></label>
      <label class="f">${esc(t("ui.audit.user"))}<input name="user" list="a-users" value="${esc(f.user)}" placeholder="${esc(t("ui.audit.all_users"))}" autocapitalize="none" spellcheck="false"></label>
      <datalist id="a-users">${users.map((u) => `<option value="${esc(u)}">`).join("")}</datalist>
    </div><div class="actions" style="margin-top:.8rem"><button class="primary" type="submit">${esc(t("ui.audit.show"))}</button></div></form></section>
    <section class="panel" id="a-res"><p class="muted">${esc(t("ui.loading"))}</p></section>`;
  const form = $("#a-form") as HTMLFormElement;
  const val = (n: string) => (form.elements.namedItem(n) as HTMLInputElement).value;
  const load = async () => {
    auditFilter = { from: val("from"), to: val("to"), user: val("user").trim() };
    const r = await guard(api.audit(auditFilter.from, auditFilter.to, auditFilter.user));
    if (!r) return;
    $("#a-res").innerHTML = `${r.truncated ? `<div class="notice">${esc(t("ui.audit.truncated", { n: r.limit }))}</div>` : ""}
      ${r.records.length === 0 ? `<p class="muted">${esc(t("ui.audit.none"))}</p>` : `<p class="small muted">${esc(t("ui.audit.count", { n: r.records.length }))}</p>
      <div class="scroll-x"><table class="audit"><tr><th>${esc(t("ui.audit.at"))}</th><th>${esc(t("ui.audit.user"))}</th><th>${esc(t("ui.audit.ip"))}</th><th>${esc(t("ui.audit.via"))}</th>
        <th>${esc(t("ui.audit.op"))}</th><th>${esc(t("ui.audit.target"))}</th><th>${esc(t("ui.audit.result"))}</th></tr>
      ${r.records.map((x: AuditRecord) => `<tr><td class="small nowrap">${dt(x.at)}</td><td class="nowrap">${esc(x.user || "—")}</td><td class="small">${esc(x.ip || "—")}</td><td class="small">${esc(viaLabel(x.via))}</td>
        <td>${esc(t(x.op))}</td><td class="small">${esc(x.target || "")}</td>
        <td>${x.ok ? `<span class="tag ok">${esc(t("ui.audit.ok"))}</span>` : `<span class="tag err">${esc(t("ui.audit.failed"))}</span>`}${x.detail ? `<div class="small muted">${esc(msgText(x.detail))}</div>` : ""}</td></tr>`).join("")}
      </table></div>`}`;
  };
  form.onsubmit = (ev) => { ev.preventDefault(); void load(); };
  await load();
}

// ---- login state and live connection ------------------------------------------------

let stopWS: (() => void) | null = null;
// Why there is no session: "no_accounts" (show how to create the first
// admin), "unreachable" or "" (show the login form).
let anonReason = "";

function updateUser() {
  const u = me?.user;
  document.getElementById("nav-user")!.hidden = !u;
  document.getElementById("nav-admin")!.hidden = !isAdmin() || !u;
  if (u) {
    document.getElementById("nav-user-name")!.textContent = u.display_name || u.name;
    document.getElementById("nav-user-role")!.textContent = t(u.role === "admin" ? "ui.role.admin" : "ui.role.user");
  }
}

// startLive loads the status and opens the WebSocket once logged in.
async function startLive() {
  try {
    status = await api.status(true);
    live = status.live ?? [];
  } catch { /* shown as reconnecting */ }
  updateNav();
  if (stopWS) return;
  stopWS = connectWS(onWS, (up) => {
    connected = up;
    updateNav();
    if (!up) api.me(true).catch((e) => { if (e instanceof ApiError && e.status === 401) void checkAuth(); });
  }, () => { stopWS = null; void checkAuth(); });
}

function stopLive() {
  stopWS?.();
  stopWS = null;
  status = null; live = []; events = []; injEvents = [];
}

// checkAuth asks the server who is logged in and shows the matching page:
// the login page, the password change required by an admin, or the
// requested page.
let checking: Promise<void> | null = null;
function checkAuth(): Promise<void> {
  checking ??= doCheckAuth().finally(() => { checking = null; });
  return checking;
}
async function doCheckAuth() {
  try {
    me = await api.me();
    anonReason = "";
  } catch (e) {
    me = null;
    anonReason = e instanceof ApiError ? (e.id === "err.auth.no_accounts" ? "no_accounts" : "") : "unreachable";
  }
  updateUser();
  if (me && !me.user?.must_change) await startLive();
  else stopLive();
  await route();
}

async function logout() {
  await api.logout().catch(() => {});
  me = null;
  anonReason = "";
  stopLive();
  updateUser();
  await route();
}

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
  document.getElementById("logout")!.onclick = () => void logout();
  // A request refused because the session ended (or the password must be
  // changed first) brings back the login or password page.
  setAuthHandler(() => void checkAuth());
  await checkAuth();
}

boot();
