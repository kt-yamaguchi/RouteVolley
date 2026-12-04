export class ApiError extends Error {
}
async function call(method, path, body) {
    const r = await fetch(path, {
        method,
        headers: body === undefined ? {} : { "Content-Type": "application/json" },
        body: body === undefined ? undefined : JSON.stringify(body),
    });
    if (r.status === 204)
        return undefined;
    const text = await r.text();
    let data = null;
    try {
        data = text ? JSON.parse(text) : null;
    }
    catch {
        data = null;
    }
    if (!r.ok)
        throw new ApiError((data && data.error) || `HTTP ${r.status}`);
    return data;
}
export const api = {
    status: () => call("GET", "/api/status"),
    system: () => call("GET", "/api/system"),
    config: () => call("GET", "/api/config"),
    defaultConfig: () => call("GET", "/api/config/default"),
    saveConfig: (c) => call("PUT", "/api/config", c),
    validate: (c) => call("POST", "/api/config/validate", c),
    profiles: () => call("GET", "/api/profiles"),
    profile: (n) => call("GET", "/api/profiles/" + encodeURIComponent(n)),
    saveProfile: (name, config) => call("POST", "/api/profiles", { name, config }),
    deleteProfile: (n) => call("DELETE", "/api/profiles/" + encodeURIComponent(n)),
    start: (c) => call("POST", "/api/tests", c),
    stop: () => call("POST", "/api/tests/current/stop"),
    tests: () => call("GET", "/api/tests"),
    test: (id) => call("GET", "/api/tests/" + id),
    deleteTest: (id) => call("DELETE", "/api/tests/" + id),
    curve: (id) => call("GET", `/api/tests/${id}/curve`),
    unreached: (id, limit = 500) => call("GET", `/api/tests/${id}/unreached?limit=${limit}`),
    events: async (id) => { const r = await fetch(`/api/tests/${id}/events`); return r.ok ? r.text() : ""; },
};
export function connectWS(onMsg, onState) {
    let delay = 500;
    const open = () => {
        const proto = location.protocol === "https:" ? "wss:" : "ws:";
        const ws = new WebSocket(`${proto}//${location.host}/api/ws`);
        ws.onopen = () => { delay = 500; onState(true); };
        ws.onmessage = (e) => { try {
            onMsg(JSON.parse(e.data));
        }
        catch { } };
        ws.onclose = () => { onState(false); setTimeout(open, delay); delay = Math.min(delay * 2, 8000); };
    };
    open();
}
