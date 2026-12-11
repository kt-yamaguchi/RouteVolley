// Display language of the Web UI. The message catalogs are the same files the
// server uses (internal/i18n/locales/*.json), served by GET /api/i18n/{lang}.
// English is the default; the choice is kept in localStorage. The browser's
// language setting is not used.

export type Lang = "en" | "ja";
export const LANGS: Lang[] = ["en", "ja"];

// A message ID with named arguments, as sent by the server (i18n.Message).
export interface Msg { id: string; args?: Record<string, unknown> }

const STORAGE_KEY = "routevolley.lang";
const catalogs: Partial<Record<Lang, Record<string, string>>> = {};
let lang: Lang = readStored();

function readStored(): Lang {
  try {
    const v = localStorage.getItem(STORAGE_KEY);
    return v === "ja" ? "ja" : "en";
  } catch {
    return "en";
  }
}

export function currentLang(): Lang { return lang; }

async function load(l: Lang): Promise<void> {
  if (catalogs[l]) return;
  const r = await fetch(`/api/i18n/${l}`);
  if (!r.ok) throw new Error(`HTTP ${r.status}`);
  catalogs[l] = await r.json();
}

// setLang loads the catalog of l (and English, the fallback), makes l the
// display language and remembers it.
export async function setLang(l: Lang): Promise<void> {
  await Promise.all([load("en"), load(l)]);
  lang = l;
  try { localStorage.setItem(STORAGE_KEY, l); } catch { /* private mode */ }
  document.documentElement.lang = l;
}

// ---- formatting (same rules as the Go side: internal/i18n) --------------------

// group inserts thousands separators into the integer part of a decimal number.
function group(s: string): string {
  let sign = "";
  if (s.startsWith("-")) { sign = "-"; s = s.slice(1); }
  const [ip, frac] = s.split(".");
  const g = ip.replace(/\B(?=(\d{3})+(?!\d))/g, ",");
  return sign + g + (frac !== undefined ? "." + frac : "");
}

// fmtNum prints a number with thousands separators and, if decimals is
// given, exactly that many decimals.
export function fmtNum(v: number, decimals?: number): string {
  if (!Number.isFinite(v)) return String(v);
  return group(decimals === undefined ? String(v) : v.toFixed(decimals));
}

export function fmtInt(n: number): string { return fmtNum(Math.round(n)); }

// NBSP keeps a number and its unit on one line.
export const NBSP = "\u00a0";

// fmtMs prints a duration given in ms: "850.0 ms" below one second, else "1.234 s".
export function fmtMs(v: number | null | undefined): string {
  if (v === null || v === undefined) return "—";
  return v >= 1000 ? fmtNum(v / 1000, 3) + NBSP + "s" : fmtNum(v, 1) + NBSP + "ms";
}

const pad = (n: number, w = 2) => String(n).padStart(w, "0");

// fmtDate prints a time as YYYY-MM-DD HH:mm:ss (local time) in both languages.
export function fmtDate(s?: string | Date): string {
  if (!s) return "—";
  const d = typeof s === "string" ? new Date(s) : s;
  if (isNaN(d.getTime())) return "—";
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}

function isMsg(v: unknown): v is Msg {
  return typeof v === "object" && v !== null && typeof (v as Msg).id === "string";
}

function formatValue(v: unknown, spec: string): string {
  if (isMsg(v)) return render(v.id, v.args);
  if (typeof v === "number") return fmtNum(v, spec !== "" && /^\d+$/.test(spec) ? Number(spec) : undefined);
  if (v === null || v === undefined) return "";
  return String(v);
}

function template(id: string): string | undefined {
  return catalogs[lang]?.[id] ?? catalogs.en?.[id];
}

// fill replaces the {name} / {name:N} placeholders of tpl; piece() turns the
// text between placeholders and each argument into output.
function fill(tpl: string, arg: (name: string, spec: string) => string | undefined, text: (s: string) => string): string {
  let out = "";
  let rest = tpl;
  for (;;) {
    const i = rest.indexOf("{");
    const j = i < 0 ? -1 : rest.indexOf("}", i);
    if (i < 0 || j < 0) return out + text(rest);
    out += text(rest.slice(0, i));
    const [name, spec = ""] = rest.slice(i + 1, j).split(":");
    out += arg(name, spec) ?? text(rest.slice(i, j + 1));
    rest = rest.slice(j + 1);
  }
}

function render(id: string, args?: Record<string, unknown>): string {
  const tpl = template(id);
  if (tpl === undefined) return id;
  return fill(tpl, (n, spec) => (args && n in args ? formatValue(args[n], spec) : undefined), (s) => s);
}

// t returns the text of a message in the display language.
export function t(id: string, args?: Record<string, unknown>): string { return render(id, args); }

// msgText returns the text of a server message, or the plain text sent with
// it (results saved before messages had IDs).
export function msgText(m: Msg | null | undefined, fallback?: string): string {
  return m && m.id ? render(m.id, m.args) : fallback ?? "";
}

const escMap: Record<string, string> = { "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" };
export function esc(v: unknown): string { return String(v ?? "").replace(/[&<>"']/g, (c) => escMap[c]); }

// th returns a message as HTML: the text and arguments are escaped, except
// the arguments given in html, which are inserted as they are (links).
export function th(id: string, args: Record<string, unknown> = {}, html: Record<string, string> = {}): string {
  const tpl = template(id);
  if (tpl === undefined) return esc(id);
  return fill(tpl, (n, spec) => (n in html ? html[n] : n in args ? esc(formatValue(args[n], spec)) : undefined), esc);
}
