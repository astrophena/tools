import {
  BarController,
  BarElement,
  CategoryScale,
  Chart,
  ChartConfiguration,
  Legend,
  LinearScale,
  LineController,
  LineElement,
  PointElement,
  Tooltip,
} from "chart.js";

import { defineElementExtension, hx } from "./htmx.ts";

Chart.register(
  BarController,
  BarElement,
  CategoryScale,
  Legend,
  LinearScale,
  LineController,
  LineElement,
  PointElement,
  Tooltip,
);

type ChartSpec = {
  config: ChartConfiguration;
  preset?: string;
  times?: string[];
  select_urls?: string[];
};

const fallback = "This chart can't be rendered.";
const charts = new WeakMap<HTMLElement, Chart>();
const observers = new WeakMap<HTMLElement, ResizeObserver>();
const chartTimeFormat = new Intl.DateTimeFormat(undefined, {
  day: "2-digit",
  month: "2-digit",
  hour: "2-digit",
  minute: "2-digit",
  hour12: false,
});

function fail(container: HTMLElement, error?: unknown): void {
  if (error) console.error("Chart rendering failed", error);
  const message = document.createElement("p");
  message.className = "chart-empty-hint";
  message.textContent = fallback;
  container.replaceChildren(message);
}

function render(container: HTMLElement): void {
  try {
    const raw = container.dataset.chartSpec;
    if (!raw) throw new Error("chart specification is missing");
    const spec = JSON.parse(raw) as ChartSpec;
    if (!spec.config || typeof spec.config.type !== "string") {
      throw new Error("chart specification is invalid");
    }
    if (spec.times?.length) {
      spec.config.data.labels = spec.times.map((value) => {
        const date = new Date(value);
        return Number.isNaN(date.getTime())
          ? value
          : chartTimeFormat.format(date);
      });
    }
    const options = spec.config.options ??= {};
    options.responsive ??= true;
    options.maintainAspectRatio ??= false;
    options.plugins ??= {};
    options.plugins.legend ??= {
      labels: { color: "#dbe8ef", usePointStyle: true, boxWidth: 14 },
    };
    options.scales ??= {};
    options.scales.x ??= {
      ticks: { color: "#9db1be", maxRotation: 0 },
      grid: { color: "rgba(157, 177, 190, 0.08)" },
    };
    const y = options.scales.y ??= {
      beginAtZero: true,
      ticks: { color: "#9db1be" },
      grid: { color: "rgba(157, 177, 190, 0.14)" },
    };
    if (spec.preset === "seconds") {
      y.ticks ??= {};
      y.ticks.callback = (value) => formatSeconds(Number(value));
    }
    if (spec.select_urls?.length) {
      const urls = spec.select_urls;
      options.onClick = (_event, elements) => {
        const path = elements[0] ? urls[elements[0].index] : undefined;
        if (path) {
          void hx.ajax("GET", path, {
            target: "#stats-content",
            swap: "outerHTML",
            push: path,
          });
        }
      };
    }
    const canvas = document.createElement("canvas");
    container.replaceChildren(canvas);
    charts.set(container, new Chart(canvas, spec.config));
  } catch (error) {
    fail(container, error);
  }
}

function initialize(container: HTMLElement): void {
  if (charts.has(container) || observers.has(container)) return;
  if (container.getClientRects().length > 0 && container.clientWidth > 0) {
    render(container);
    return;
  }
  // Defer charts inside a closed <details> until the container has a non-zero width.
  if (!("ResizeObserver" in globalThis)) {
    fail(container, new Error("ResizeObserver is unavailable"));
    return;
  }
  const observer = new ResizeObserver(() => {
    if (
      container.getClientRects().length === 0 || container.clientWidth === 0
    ) return;
    observer.disconnect();
    observers.delete(container);
    render(container);
  });
  observers.set(container, observer);
  observer.observe(container);
}

function destroy(container: HTMLElement): void {
  charts.get(container)?.destroy();
  observers.get(container)?.disconnect();
  charts.delete(container);
  observers.delete(container);
}

export const registerCharts = defineElementExtension<HTMLElement>(
  "chart",
  "[data-chart-spec]",
  initialize,
  destroy,
);

function formatSeconds(seconds: number): string {
  if (seconds < 1) return `${Math.round(seconds * 1000)} ms`;
  if (seconds < 60) return `${seconds.toFixed(1).replace(/\.0$/, "")} s`;
  const minutes = Math.floor(seconds / 60);
  return `${minutes}m ${Math.round(seconds % 60)}s`;
}
