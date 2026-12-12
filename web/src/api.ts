// Types and HTTP/WebSocket helpers for the RouteVolley API.

import { currentLang, Msg } from "./i18n.js";

export interface Block {
  start: string; step: string; count: number;
  as_path?: string; origin?: string; med?: number | null; communities?: string; next_hop?: string;
}

// The port addresses come from the port settings (F-20). Results of older
// versions still carry them in port_a / port_b.ipv4 / ipv6.
export interface TestConfig {
  port_a?: { ipv4?: string; ipv6?: string };
  port_b: { gateway4: string; gateway6: string; ipv4?: string; ipv6?: string };
  bgp: {
    local_as: number; peer_as: number; peer4: string; peer6: string; router_id: string;
    mode: string; hold_time: number; keepalive: number; extended_message: string; combined: boolean;
  };
  blocks: Block[];
  probe: { period_ms: number; dst_port: number; src_port: number };
  test: { timeout_sec: number; precheck: boolean; withdraw: boolean; cooldown_sec: number };
  note?: string;
}

export interface Metrics {
  total: number; reached: number; unreached: number; reach_ratio: number;
  first_ms: number | null; p50_ms: number | null; p90_ms: number | null; p99_ms: number | null; p100_ms: number | null;
}

export interface SessionStatus {
  peer: string; families: string[]; state: string; detail?: string; detail_msg?: Msg | null; update_done_ms?: number | null; rx_updates: number;
}

// Who started or stopped a test (or started route injection). Results saved
// before accounts existed have none.
export interface Actor { user?: string; name?: string; ip?: string; via: string; at?: string }

export interface Identity { name: string; display_name: string; role: string; must_change: boolean; expires_at?: string | null }
export interface Me { auth_disabled: boolean; user?: Identity | null; via: string; idle_minutes?: number }

export interface UserInfo {
  name: string; display_name: string; role: string; disabled: boolean; expired: boolean; expires_at?: string | null;
  must_change: boolean; last_login?: string | null; created_at: string; locked_until?: string | null; tokens: number;
}

export interface TokenInfo { id: string; name: string; created_at: string; expires_at?: string | null; expired: boolean; token?: string }

export interface AuditRecord {
  at: string; user: string; ip?: string; via?: string; op: string; target?: string; ok: boolean; detail?: Msg | null;
}

export interface Progress {
  state: string; test_id?: string; message?: string; message_msg?: Msg | null; error?: string; error_msg?: Msg | null;
  elapsed_ms: number; timeout_sec: number;
  total: number; total_v4: number; total_v6: number;
  reached: number; reached_v4: number; reached_v6: number;
  tx_probes: number; rx_probes: number; discarded: number; drops: number; late_periods: number;
  sessions: SessionStatus[] | null;
  precheck?: { sent: number; hits: number; samples?: string[] } | null;
  cooldown_left?: number;
  started_by?: Actor | null;
}

export interface LivePoint { ms: number; reached: number; v4: number; v6: number }

export interface PortStatus { name: string; ifname: string; exists: boolean; oper: string; speed: string; mac: string }

export interface Summary {
  id: string; started_at: string; end_reason: string; note?: string; metrics: Metrics; v4: number; v6: number;
  started_by?: Actor | null; stopped_by?: Actor | null;
}

export interface Status {
  version: string; progress: Progress; live: LivePoint[]; ports: PortStatus[]; last_result?: Summary | null; inject: InjectStatus;
}

// ---- route injection ----------------------------------------------------------

export interface InjectRoutes { count: number; method: string; start: string; min_len: number; max_len: number }

export interface InjectConfig {
  family: string;
  bgp: TestConfig["bgp"];
  ipv4: InjectRoutes;
  ipv6: InjectRoutes;
  attrs: { communities: string; large_communities: string; as_path: string };
  stop: string;
}

export interface FamilyPlan {
  family: string; count: number; method: string; first: string; last: string; span_pct: number; lengths: Record<string, number>;
}

export interface InjectSession {
  peer: string; families: string[]; state: string; detail?: string; detail_msg?: Msg | null;
  routes: number; advertised: number; update_done_ms?: number | null; rx_updates: number;
}

export interface InjectStatus {
  state: string; started_at?: string | null; elapsed_ms: number; total: number; advertised: number;
  update_done_ms?: number | null; rx_updates: number; as_path?: string; plans?: FamilyPlan[] | null;
  sessions: InjectSession[] | null; error?: string; error_msg?: Msg | null; error_at?: string | null;
  started_by?: Actor | null;
}

export interface InjectValidation {
  ok: boolean; error?: string; error_id?: string; routes?: number; as_path?: string; plans?: FamilyPlan[] | null; warnings?: Msg[] | null;
}

// ---- port settings (F-20) --------------------------------------------------------

export interface PortSettings { vlan: number; ipv4: string; ipv6: string }

export interface Link {
  index: number; name: string; kind?: string; vlan?: number; up: boolean; oper: string; mac?: string; speed?: string;
  addrs: { prefix: string; permanent: boolean }[];
}

export interface PortState {
  port: string; ifname: string; settings: PortSettings; l3_ifname: string;
  physical: Link | null; vlan_link?: Link | null; networkd: boolean; rx_vlan_offload?: boolean | null; diff: Msg[];
}

export interface PortsStatus { supported: boolean; ports: PortState[]; warnings: Msg[]; error?: Msg | null }

// The port settings used by a test (absent in results of older versions).
export interface PortRecord { ifname: string; vlan?: number; l3_ifname?: string; ipv4?: string; ipv6?: string; rx_vlan_offload?: string }

export interface SessionResult {
  peer: string; families: string[]; prefixes: number; messages: number; bytes: number; max_msg_len: number;
  four_octet_as: boolean; extended_msg: boolean; hold_time: number; update_done_ms: number | null; rx_updates: number; down?: string; down_msg?: Msg | null;
}

export interface PortInfo { ifname: string; mac: string; driver: string; mode: string; queues: number; nic_queues: number; vlan?: number }

export interface Meta {
  id: string; test_id: number; version: string; started_at: string; t0_at?: string; ended_at: string;
  end_reason: string; end_detail?: string; end_detail_msg?: Msg | null; config: TestConfig; port_a: PortInfo; port_b: PortInfo;
  metrics: Metrics; metrics_v4?: Metrics; metrics_v6?: Metrics; sessions: SessionResult[] | null;
  probe: { sent: number; received: number; duplicate: number; stale: number; invalid: number; not_probe: number; drops: number; late_periods: number; max_lag_ms: number };
  precheck?: { sent: number; hits: number; samples?: string[] } | null;
  warnings?: string[] | null; warnings_msg?: Msg[] | null; has_arrivals: boolean;
  started_by?: Actor | null; stopped_by?: Actor | null;
  ports?: { a: PortRecord; b: PortRecord } | null;
}

export interface Curve {
  bucket_ms: number; total: number; total_v4: number; total_v6: number;
  points: { ms: number; reached: number; v4: number; v6: number }[];
}

export interface Validation { ok: boolean; error?: string; error_id?: string; routes?: number; warnings?: Msg[] | null }

// An entry of a test's event log. Events saved before messages had IDs
// have only line (the text as written then).
export interface Ev { at?: string; t0_ns?: number | null; msg?: Msg | null; line: string }

export interface Done { id: string; end_reason: string; detail?: string; detail_msg?: Msg | null }

// ApiError carries the server's message (already in the display language),
// its message ID and the HTTP status.
export class ApiError extends Error {
  constructor(message: string, readonly id?: string, readonly status = 0, readonly data?: any) { super(message); }
}

// onAuthLost is called when a request is refused because the session has
// ended (401) or the password must be changed first (403).
let onAuthLost: (e: ApiError) => void = () => {};
export function setAuthHandler(f: (e: ApiError) => void) { onAuthLost = f; }

interface CallOpts {
  // background: a request the UI makes on its own (it does not keep the
  // session alive).
  background?: boolean;
  // noAuthHook: the caller handles 401 itself (login, the first /me).
  noAuthHook?: boolean;
}

async function call<T>(method: string, path: string, body?: unknown, opts: CallOpts = {}): Promise<T> {
  const headers: Record<string, string> = { "Accept-Language": currentLang(), "X-RV-Client": "web" };
  if (body !== undefined) headers["Content-Type"] = "application/json";
  if (opts.background) headers["X-RV-Background"] = "1";
  const r = await fetch(path, { method, headers, body: body === undefined ? undefined : JSON.stringify(body), credentials: "same-origin" });
  if (r.status === 204) return undefined as T;
  const text = await r.text();
  let data: any = null;
  try { data = text ? JSON.parse(text) : null; } catch { data = null; }
  if (!r.ok) {
    const e = new ApiError((data && data.error) || `HTTP ${r.status}`, data?.error_id, r.status, data);
    if (!opts.noAuthHook && (r.status === 401 || (r.status === 403 && e.id === "err.auth.must_change"))) onAuthLost(e);
    throw e;
  }
  return data as T;
}

const enc = encodeURIComponent;

export const api = {
  me: (background = false) => call<Me>("GET", "/api/auth/me", undefined, { background, noAuthHook: true }),
  login: (user: string, password: string) => call<Me>("POST", "/api/auth/login", { user, password }, { noAuthHook: true }),
  logout: () => call<void>("POST", "/api/auth/logout", undefined, { noAuthHook: true }),
  changePassword: (current: string, next: string) => call<void>("PUT", "/api/auth/password", { current, new: next }),
  tokens: () => call<TokenInfo[]>("GET", "/api/auth/tokens"),
  createToken: (name: string, expires_at: string | null) => call<TokenInfo>("POST", "/api/auth/tokens", { name, expires_at }),
  deleteToken: (id: string) => call<void>("DELETE", "/api/auth/tokens/" + enc(id)),
  users: () => call<UserInfo[]>("GET", "/api/users"),
  addUser: (u: { name: string; display_name: string; role: string; password: string; expires_at: string | null }) => call<void>("POST", "/api/users", u),
  updateUser: (name: string, change: Record<string, unknown>) => call<void>("PUT", "/api/users/" + enc(name), change),
  deleteUser: (name: string) => call<void>("DELETE", "/api/users/" + enc(name)),
  audit: (from: string, to: string, user: string) =>
    call<{ records: AuditRecord[]; truncated: boolean; limit: number }>("GET", `/api/audit?from=${enc(from)}&to=${enc(to)}&user=${enc(user)}`),
  status: (background = false) => call<Status>("GET", "/api/status", undefined, { background }),
  system: () => call<any>("GET", "/api/system"),
  config: () => call<TestConfig>("GET", "/api/config"),
  defaultConfig: () => call<TestConfig>("GET", "/api/config/default"),
  saveConfig: (c: TestConfig) => call<Validation>("PUT", "/api/config", c),
  validate: (c: TestConfig) => call<Validation>("POST", "/api/config/validate", c),
  profiles: () => call<string[]>("GET", "/api/profiles"),
  profile: (n: string) => call<TestConfig>("GET", "/api/profiles/" + encodeURIComponent(n)),
  saveProfile: (name: string, config: TestConfig) => call<{ name: string }>("POST", "/api/profiles", { name, config }),
  deleteProfile: (n: string) => call<void>("DELETE", "/api/profiles/" + encodeURIComponent(n)),
  start: (c?: TestConfig) => call<{ id: string }>("POST", "/api/tests", c),
  stop: (force = false) => call<unknown>("POST", "/api/tests/current/stop" + (force ? "?force=1" : "")),
  tests: () => call<Summary[]>("GET", "/api/tests"),
  test: (id: string) => call<Meta>("GET", "/api/tests/" + id),
  deleteTest: (id: string) => call<void>("DELETE", "/api/tests/" + id),
  curve: (id: string) => call<Curve>("GET", `/api/tests/${id}/curve`),
  unreached: (id: string, limit = 500) => call<{ total: number; prefixes: string[] }>("GET", `/api/tests/${id}/unreached?limit=${limit}`),
  events: (id: string) => call<Ev[]>("GET", `/api/tests/${id}/events?format=json`),
  injectConfig: () => call<InjectConfig>("GET", "/api/inject/config"),
  saveInjectConfig: (c: InjectConfig) => call<InjectValidation>("PUT", "/api/inject/config", c),
  validateInject: (c: InjectConfig) => call<InjectValidation>("POST", "/api/inject/validate", c),
  injectStart: (c?: InjectConfig) => call<InjectStatus>("POST", "/api/inject/start", c),
  injectStop: (force = false) => call<InjectStatus>("POST", "/api/inject/stop" + (force ? "?force=1" : "")),
  injectStatus: () => call<InjectStatus>("GET", "/api/inject/status"),
  ports: () => call<PortsStatus>("GET", "/api/ports"),
  setPort: (port: string, s: PortSettings) => call<{ changes: Msg[]; status: PortsStatus }>("PUT", "/api/ports/" + enc(port), s),
};

export type WsMessage =
  | { type: "status"; data: Status }
  | { type: "progress"; data: Progress }
  | { type: "event"; data: Ev }
  | { type: "done"; data: Done }
  | { type: "inject"; data: InjectStatus }
  | { type: "inject_event"; data: Ev };

// Live connection with automatic reconnect. The server closes it with code
// 4001 when the session ends; then onEnded is called and it stays closed.
// The returned function closes it for good (logout).
export function connectWS(onMsg: (m: WsMessage) => void, onState: (up: boolean) => void, onEnded: () => void): () => void {
  let delay = 500;
  let stopped = false;
  let ws: WebSocket | null = null;
  let timer = 0;
  const open = () => {
    const proto = location.protocol === "https:" ? "wss:" : "ws:";
    ws = new WebSocket(`${proto}//${location.host}/api/ws`);
    ws.onopen = () => { delay = 500; onState(true); };
    ws.onmessage = (e) => { try { onMsg(JSON.parse(e.data)); } catch { /* ignore */ } };
    ws.onclose = (e) => {
      if (stopped) return;
      if (e.code === 4001) { stopped = true; onEnded(); return; }
      onState(false);
      timer = window.setTimeout(open, delay);
      delay = Math.min(delay * 2, 8000);
    };
  };
  open();
  return () => { stopped = true; clearTimeout(timer); ws?.close(); };
}
