// Cumulative arrival curves drawn with Apache ECharts (only the parts used
// are bundled: line series, grid, tooltip, zoom, toolbox, aria).

import * as echarts from "echarts/core";
import { LineChart as ELine } from "echarts/charts";
import { AriaComponent, DataZoomComponent, GraphicComponent, GridComponent, ToolboxComponent, TooltipComponent } from "echarts/components";
import { CanvasRenderer } from "echarts/renderers";
import { fmtInt, fmtNum, NBSP, t } from "./i18n.js";

echarts.use([ELine, AriaComponent, DataZoomComponent, GraphicComponent, GridComponent, ToolboxComponent, TooltipComponent, CanvasRenderer]);

export interface Series {
  name: string;
  color: string;
  xs: number[]; // ms
  ys: number[]; // reached count
  total: number;
  dash?: number[];
}

export interface ChartOptions {
  ratio: boolean; // y axis as % of total
  xMaxMs?: number;
  emptyText?: string;
  // Zoom (wheel / drag on the plot), reset and PNG export. For finished
  // results; the live chart redraws every second and stays plain.
  explore?: boolean;
  fileName?: string; // PNG file name without extension
}

export function fmtSec(ms: number): string {
  const s = ms / 1000;
  return fmtNum(s, s >= 100 ? 0 : s >= 10 ? 1 : 2) + NBSP + "s";
}

// Value of a cumulative series at time ms (last point at or before ms).
function valueAt(s: Series, ms: number): number {
  let lo = 0, hi = s.xs.length - 1, idx = -1;
  while (lo <= hi) { const m = (lo + hi) >> 1; if (s.xs[m] <= ms) { idx = m; lo = m + 1; } else hi = m - 1; }
  return idx >= 0 ? s.ys[idx] : 0;
}

export class LineChart {
  private ec: echarts.ECharts;
  private ro: ResizeObserver;
  private series: Series[] = [];
  private zoomKey = "";

  constructor(host: HTMLElement) {
    host.classList.add("curve-wrap");
    host.setAttribute("role", "img");
    this.ec = echarts.init(host, undefined, { renderer: "canvas" });
    this.ro = new ResizeObserver(() => this.ec.resize());
    this.ro.observe(host);
  }

  set(series: Series[], opt: ChartOptions) {
    this.series = series;
    const css = getComputedStyle(document.documentElement);
    const v = (name: string, fb: string) => css.getPropertyValue(name).trim() || fb;
    const ink = v("--ink", "#1c2633"), ink2 = v("--ink-2", "#4a5666"), line2 = v("--line-2", "#e6eaee");
    const font = css.fontFamily;
    const label = series.map((s) => s.name).join(", ");
    const hasData = series.some((s) => s.xs.length > 0);
    const yOf = (s: Series, y: number) => (opt.ratio ? (s.total > 0 ? (100 * y) / s.total : 0) : y);
    let yMax = 0;
    for (const s of series) yMax = Math.max(yMax, opt.ratio ? 100 : s.total || Math.max(...s.ys, 0));

    const option: echarts.EChartsCoreOption = {
      animation: false,
      textStyle: { fontFamily: font, color: ink2 },
      aria: { enabled: true, label: { description: t("ui.chart.aria", { series: label || t("ui.chart.no_series") }) } },
      grid: { left: 12, right: 20, top: opt.explore ? 36 : 14, bottom: opt.explore ? 64 : 30, containLabel: true },
      xAxis: {
        type: "value", min: 0, max: hasData ? (opt.xMaxMs ?? "dataMax") : (opt.xMaxMs ?? 1000),
        name: t("ui.chart.x_axis"), nameLocation: "end", nameGap: 8,
        nameTextStyle: { color: ink2, align: "right", verticalAlign: "top", padding: [22, 0, 0, 0] },
        axisLabel: { color: ink2, formatter: (x: number) => fmtSec(x), hideOverlap: true },
        axisLine: { lineStyle: { color: line2 } }, axisTick: { show: false },
        splitLine: { show: true, lineStyle: { color: line2 } },
      },
      yAxis: {
        type: "value", min: 0, max: opt.ratio ? 100 : Math.max(yMax, 1),
        axisLabel: { color: ink2, formatter: (y: number) => (opt.ratio ? y.toFixed(0) + "%" : fmtInt(y)) },
        axisLine: { show: false }, axisTick: { show: false },
        splitLine: { lineStyle: { color: line2 } },
      },
      tooltip: {
        show: hasData, trigger: "axis",
        axisPointer: { type: "line", snap: false, lineStyle: { color: ink2, type: [3, 3] } },
        backgroundColor: ink, borderWidth: 0, padding: [6, 9],
        textStyle: { color: "#fff", fontSize: 12, fontFamily: font },
        formatter: (ps: unknown) => {
          const p = (Array.isArray(ps) ? ps[0] : ps) as { axisValue?: number } | undefined;
          const ms = p?.axisValue ?? 0;
          const rows = [`<div style="opacity:.75">T0+${fmtSec(ms)}</div>`];
          for (const s of this.series) {
            const y = valueAt(s, ms);
            const pct = s.total ? ` (${fmtNum((100 * y) / s.total, 1)}%)` : "";
            rows.push(`<div><span style="display:inline-block;width:8px;height:8px;border-radius:2px;margin-right:6px;background:${s.color}"></span>${escapeHTML(s.name)}: ${fmtInt(y)}${pct}</div>`);
          }
          return rows.join("");
        },
      },
      toolbox: opt.explore ? {
        right: 8, top: 0, itemSize: 15,
        iconStyle: { borderColor: ink2 },
        feature: {
          dataZoom: { yAxisIndex: "none", title: { zoom: t("ui.chart.zoom"), back: t("ui.chart.zoom_back") } },
          restore: { title: t("ui.chart.restore") },
          saveAsImage: { title: t("ui.chart.save_png"), name: opt.fileName ?? "routevolley-curve", pixelRatio: 2, backgroundColor: "#fff" },
        },
      } : { show: false },
      dataZoom: opt.explore ? [
        { type: "inside", xAxisIndex: 0, filterMode: "none" },
        { type: "slider", xAxisIndex: 0, filterMode: "none", height: 18, bottom: 8, borderColor: line2,
          labelFormatter: (x: number) => fmtSec(x), textStyle: { color: ink2 } },
      ] : [],
      graphic: hasData ? [] : [{
        type: "text", left: "center", top: "middle",
        style: { text: opt.emptyText ?? t("ui.chart.no_data"), fill: ink2, font: `14px ${font}` },
      }],
      series: series.map((s) => ({
        type: "line", name: s.name, step: "end", showSymbol: false, silent: true,
        color: s.color, lineStyle: { width: 2, color: s.color, type: s.dash && s.dash.length ? s.dash : "solid" },
        data: s.xs.map((x, i) => [x, yOf(s, s.ys[i])]),
      })),
    };
    // Keep the user's zoom when only the y scale (ratio/count) changes;
    // a different set of series starts unzoomed.
    const key = series.map((s) => s.name).join("\n");
    const keepZoom = opt.explore && key === this.zoomKey;
    this.zoomKey = key;
    this.ec.setOption(option, { notMerge: !keepZoom, replaceMerge: keepZoom ? ["series", "graphic"] : undefined });
  }

  destroy() {
    this.ro.disconnect();
    this.ec.dispose();
  }
}

function escapeHTML(s: string): string {
  return s.replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]!));
}
