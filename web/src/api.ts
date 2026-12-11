// Types and HTTP/WebSocket helpers for the RouteVolley API.

import { currentLang, Msg } from "./i18n.js";

export interface Block {
  start: string; step: string; count: number;
  as_path?: string; origin?: string; med?: number | null; communities?: string; next_hop?: string;
}

export interface TestConfig {
  port_a: { ipv4: string; ipv6: string };
  port_b: { ipv4: string; ipv6: string; gateway4: string; gateway6: string };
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

export interface Progress {
  state: string; test_id?: string; message?: string; message_msg?: Msg | null; error?: string; error_msg?: Msg | null;
  elapsed_ms: number; timeout_sec: number;
  total: number; total_v4: number; total_v6: number;
  reached: number; reached_v4: number; reached_v6: number;
  tx_probes: number; rx_probes: number; discarded: number; drops: number; late_periods: number;
  sessions: SessionStatus[] | null;
  precheck?: { sent: number; hits: number; samples?: string[] } | null;
  cooldown_left?: number;
}

export interface LivePoint { ms: number; reached: number; v4: number; v6: number }

export interface PortStatus { name: string; ifname: string; exists: boolean; oper: string; speed: string; mac: string }

export interface Summary {
  id: string; started_at: string; end_reason: string; note?: string; metrics: Metrics; v4: number; v6: number;
}

export interface Status {
  version: string; progress: Progress; live: LivePoint[]; ports: PortStatus[]; last_result?: Summary | null; inject: InjectStatus;
}

// ---- route injection ----------------------------------------------------------

export interface InjectRoutes { count: number; method: string; start: string; min_len: number; max_len: number }

export interface InjectConfig {
  family: string;
  port_a: { ipv4: string; ipv6: string };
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
}

export interface InjectValidation {
  ok: boolean; error?: string; error_id?: string; routes?: number; as_path?: string; plans?: FamilyPlan[] | null;
}

export interface SessionResult {
  peer: string; families: string[]; prefixes: number; messages: number; bytes: number; max_msg_len: number;
  four_octet_as: boolean; extended_msg: boolean; hold_time: number; update_done_ms: number | null; rx_updates: number; down?: string; down_msg?: Msg | null;
}

export interface PortInfo { ifname: string; mac: string; driver: string; mode: string; queues: number; nic_queues: number }

export interface Meta {
  id: string; test_id: number; version: string; started_at: string; t0_at?: string; ended_at: string;
  end_reason: string; end_detail?: string; end_detail_msg?: Msg | null; config: TestConfig; port_a: PortInfo; port_b: PortInfo;
  metrics: Metrics; metrics_v4?: Metrics; metrics_v6?: Metrics; sessions: SessionResult[] | null;
  probe: { sent: number; received: number; duplicate: number; stale: number; invalid: number; not_probe: number; drops: number; late_periods: number; max_lag_ms: number };
  precheck?: { sent: number; hits: number; samples?: string[] } | null;
  warnings?: string[] | null; warnings_msg?: Msg[] | null; has_arrivals: boolean;
}

export interface Curve {
  bucket_ms: number; total: number; total_v4: number; total_v6: number;
  points: { ms: number; reached: number; v4: number; v6: number }[];
}

export interface Validation { ok: boolean; error?: string; error_id?: string; routes?: number }

// An entry of a test's event log. Events saved before messages had IDs
// have only line (the text as written then).
export interface Ev { at?: string; t0_ns?: number | null; msg?: Msg | null; line: string }

export interface Done { id: string; end_reason: string; detail?: string; detail_msg?: Msg | null }

// ApiError carries the server's message (already in the display language)
// and its message ID.
export class ApiError extends Error {
  constructor(message: string, readonly id?: string) { super(message); }
}

async function call<T>(method: string, path: string, body?: unknown): Promise<T> {
  const r = await fetch(path, {
    method,
    headers: { "Accept-Language": currentLang(), ...(body === undefined ? {} : { "Content-Type": "application/json" }) },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  if (r.status === 204) return undefined as T;
  const text = await r.text();
  let data: any = null;
  try { data = text ? JSON.parse(text) : null; } catch { data = null; }
  if (!r.ok) throw new ApiError((data && data.error) || `HTTP ${r.status}`, data?.error_id);
  return data as T;
}

export const api = {
  status: () => call<Status>("GET", "/api/status"),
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
  stop: () => call<unknown>("POST", "/api/tests/current/stop"),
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
  injectStop: () => call<InjectStatus>("POST", "/api/inject/stop"),
  injectStatus: () => call<InjectStatus>("GET", "/api/inject/status"),
};

export type WsMessage =
  | { type: "status"; data: Status }
  | { type: "progress"; data: Progress }
  | { type: "event"; data: Ev }
  | { type: "done"; data: Done }
  | { type: "inject"; data: InjectStatus }
  | { type: "inject_event"; data: Ev };

// Live connection with automatic reconnect.
export function connectWS(onMsg: (m: WsMessage) => void, onState: (up: boolean) => void) {
  let delay = 500;
  const open = () => {
    const proto = location.protocol === "https:" ? "wss:" : "ws:";
    const ws = new WebSocket(`${proto}//${location.host}/api/ws`);
    ws.onopen = () => { delay = 500; onState(true); };
    ws.onmessage = (e) => { try { onMsg(JSON.parse(e.data)); } catch { /* ignore */ } };
    ws.onclose = () => { onState(false); setTimeout(open, delay); delay = Math.min(delay * 2, 8000); };
  };
  open();
}
