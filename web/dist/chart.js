function niceStep(range, target) {
    const raw = range / target;
    const mag = Math.pow(10, Math.floor(Math.log10(raw)));
    const n = raw / mag;
    const step = n < 1.5 ? 1 : n < 3 ? 2 : n < 7 ? 5 : 10;
    return step * mag;
}
export function fmtInt(n) {
    return Math.round(n).toLocaleString("ja-JP");
}
export function fmtSec(ms) {
    const s = ms / 1000;
    return s >= 100 ? s.toFixed(0) + "秒" : s >= 10 ? s.toFixed(1) + "秒" : s.toFixed(2) + "秒";
}
export class LineChart {
    constructor(host) {
        this.host = host;
        this.series = [];
        this.opt = { ratio: false };
        this.plot = { l: 0, t: 0, w: 0, h: 0, xMax: 1, yMax: 1 };
        host.classList.add("curve-wrap");
        this.canvas = document.createElement("canvas");
        this.canvas.setAttribute("role", "img");
        this.tip = document.createElement("div");
        this.tip.className = "chart-tip";
        host.append(this.canvas, this.tip);
        this.ro = new ResizeObserver(() => this.draw());
        this.ro.observe(this.canvas);
        this.canvas.addEventListener("mousemove", (e) => this.hover(e));
        this.canvas.addEventListener("mouseleave", () => { this.tip.style.display = "none"; this.draw(); });
    }
    set(series, opt) {
        this.series = series;
        this.opt = opt;
        const label = series.map((s) => s.name).join("、");
        this.canvas.setAttribute("aria-label", `到達済みプレフィックス数の累積グラフ（${label}）`);
        this.draw();
    }
    destroy() { this.ro.disconnect(); }
    yVal(s, i) {
        return this.opt.ratio ? (s.total > 0 ? (100 * s.ys[i]) / s.total : 0) : s.ys[i];
    }
    draw(cursorX) {
        const c = this.canvas;
        const dpr = window.devicePixelRatio || 1;
        const W = c.clientWidth, H = c.clientHeight;
        if (W === 0)
            return;
        c.width = W * dpr;
        c.height = H * dpr;
        const g = c.getContext("2d");
        g.setTransform(dpr, 0, 0, dpr, 0, 0);
        g.clearRect(0, 0, W, H);
        const css = getComputedStyle(document.documentElement);
        const ink2 = css.getPropertyValue("--ink-2").trim() || "#4a5666";
        const line = css.getPropertyValue("--line-2").trim() || "#e6eaee";
        g.font = "12px " + css.fontFamily;
        let xMax = this.opt.xMaxMs ?? 0, yMax = 0;
        for (const s of this.series) {
            if (s.xs.length)
                xMax = Math.max(xMax, s.xs[s.xs.length - 1]);
            yMax = Math.max(yMax, this.opt.ratio ? 100 : s.total || Math.max(...s.ys, 0));
        }
        if (xMax <= 0)
            xMax = 1000;
        if (yMax <= 0)
            yMax = 1;
        const yLabelW = this.opt.ratio ? 44 : Math.max(44, g.measureText(fmtInt(yMax)).width + 14);
        const p = { l: yLabelW, t: 12, w: W - yLabelW - 16, h: H - 12 - 34, xMax, yMax };
        this.plot = p;
        const xStep = niceStep(xMax, 8), yStep = niceStep(yMax, 5);
        g.strokeStyle = line;
        g.fillStyle = ink2;
        g.lineWidth = 1;
        g.textAlign = "right";
        g.textBaseline = "middle";
        for (let y = 0; y <= yMax + 1e-9; y += yStep) {
            const py = p.t + p.h - (y / yMax) * p.h;
            g.beginPath();
            g.moveTo(p.l, Math.round(py) + .5);
            g.lineTo(p.l + p.w, Math.round(py) + .5);
            g.stroke();
            g.fillText(this.opt.ratio ? y.toFixed(0) + "%" : fmtInt(y), p.l - 6, py);
        }
        g.textAlign = "center";
        g.textBaseline = "top";
        for (let x = 0; x <= xMax + 1e-9; x += xStep) {
            const px = p.l + (x / xMax) * p.w;
            g.beginPath();
            g.moveTo(Math.round(px) + .5, p.t);
            g.lineTo(Math.round(px) + .5, p.t + p.h);
            g.stroke();
            g.fillText(fmtSec(x), px, p.t + p.h + 6);
        }
        g.textAlign = "right";
        g.fillText("T0からの経過時間", p.l + p.w, p.t + p.h + 20);
        if (!this.series.some((s) => s.xs.length > 0)) {
            g.textAlign = "center";
            g.textBaseline = "middle";
            g.fillText(this.opt.emptyText ?? "データがありません", p.l + p.w / 2, p.t + p.h / 2);
            return;
        }
        for (const s of this.series) {
            if (!s.xs.length)
                continue;
            g.strokeStyle = s.color;
            g.lineWidth = 2;
            g.setLineDash(s.dash ?? []);
            g.beginPath();
            let prevY = p.t + p.h;
            g.moveTo(p.l, prevY);
            for (let i = 0; i < s.xs.length; i++) {
                const px = p.l + (s.xs[i] / xMax) * p.w;
                const py = p.t + p.h - (this.yVal(s, i) / yMax) * p.h;
                g.lineTo(px, prevY);
                g.lineTo(px, py);
                prevY = py;
            }
            g.stroke();
            g.setLineDash([]);
        }
        if (cursorX !== undefined) {
            g.strokeStyle = ink2;
            g.lineWidth = 1;
            g.setLineDash([3, 3]);
            g.beginPath();
            g.moveTo(cursorX + .5, p.t);
            g.lineTo(cursorX + .5, p.t + p.h);
            g.stroke();
            g.setLineDash([]);
        }
    }
    hover(e) {
        const r = this.canvas.getBoundingClientRect();
        const x = e.clientX - r.left;
        const p = this.plot;
        if (x < p.l || x > p.l + p.w || !this.series.length) {
            this.tip.style.display = "none";
            this.draw();
            return;
        }
        const ms = ((x - p.l) / p.w) * p.xMax;
        const lines = [`T0+${fmtSec(ms)}`];
        for (const s of this.series) {
            let lo = 0, hi = s.xs.length - 1, idx = -1;
            while (lo <= hi) {
                const m = (lo + hi) >> 1;
                if (s.xs[m] <= ms) {
                    idx = m;
                    lo = m + 1;
                }
                else
                    hi = m - 1;
            }
            const v = idx >= 0 ? s.ys[idx] : 0;
            const pct = s.total ? ` (${((100 * v) / s.total).toFixed(1)}%)` : "";
            lines.push(`${s.name}: ${fmtInt(v)}${pct}`);
        }
        this.tip.textContent = "";
        lines.forEach((l, i) => { const d = document.createElement("div"); d.textContent = l; if (i === 0)
            d.style.opacity = ".75"; this.tip.append(d); });
        this.tip.style.display = "block";
        const left = x + 14 + this.tip.offsetWidth > r.width ? x - this.tip.offsetWidth - 14 : x + 14;
        this.tip.style.left = left + "px";
        this.tip.style.top = (e.clientY - r.top + 10) + "px";
        this.draw(x);
    }
}
