import {
  BarController,
  BarElement,
  CategoryScale,
  Chart,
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
  labels?: string[];
  datasets: { label: string; data: number[]; colors: string[] }[];
  preset?: string;
  times?: string[];
  selected?: number;
  select_urls?: string[];
};

const fallback = "Chart unavailable.";
const charts = new WeakMap<HTMLElement, Chart>();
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
  message.textContent = fallback;
  container.replaceChildren(message);
}

function applyTheme() {
  const style = getComputedStyle(document.documentElement);
  Chart.defaults.color = style.getPropertyValue("--muted");
  Chart.defaults.borderColor = style.getPropertyValue("--border");
}

applyTheme();
matchMedia("(prefers-color-scheme: dark)").addEventListener("change", () => {
  applyTheme();
  for (const chart of Object.values(Chart.instances)) chart.update("none");
});

function initialize(container: HTMLElement): void {
  if (charts.has(container)) return;
  try {
    const spec = JSON.parse(container.dataset.chartSpec ?? "") as ChartSpec;
    const urls = spec.select_urls;
    const labels = spec.times?.map((value) => {
      const date = new Date(value);
      return Number.isNaN(date.getTime())
        ? value
        : chartTimeFormat.format(date);
    }) ?? spec.labels;
    const style = getComputedStyle(container);
    const datasets = spec.datasets.map(({ label, data, colors }) => ({
      label,
      data,
      backgroundColor: ({ dataIndex }: { dataIndex: number }) =>
        style.getPropertyValue("--" + (colors[dataIndex] ?? colors[0])),
      borderColor: () => style.getPropertyValue("--" + colors[0]),
      borderWidth: urls ? 2 : 0,
      pointRadius: urls?.map((_, i) => i === spec.selected ? 6 : 2),
    }));
    const canvas = document.createElement("canvas");
    canvas.setAttribute("role", "img");
    canvas.setAttribute(
      "aria-label",
      spec.datasets.map(({ label, data }) =>
        label + " " +
        data.map((value, i) =>
          (i === spec.selected ? "Viewing " : "") + labels?.[i] + " " +
          (spec.preset === "seconds" ? formatSeconds(value) : value)
        ).join(", ")
      ).join(". "),
    );
    container.replaceChildren(canvas);
    const chart = new Chart(canvas, {
      type: urls ? "line" : "bar",
      data: { labels, datasets },
      options: {
        maintainAspectRatio: false,
        animation: false,
        plugins: {
          legend: {
            display: !!urls,
            labels: { usePointStyle: true, pointStyleWidth: 8, boxHeight: 8 },
          },
        },
        scales: {
          x: {
            grid: { display: false },
            ticks: urls ? { maxRotation: 0 } : { autoSkip: false },
          },
          y: {
            beginAtZero: true,
            ticks: spec.preset === "seconds"
              ? {
                callback: (value) => formatSeconds(Number(value)),
              }
              : { precision: 0 },
          },
        },
        interaction: urls ? { mode: "index", intersect: false } : {},
        onClick: (_event, elements) => {
          const path = elements[0] && urls?.[elements[0].index];
          if (path) {
            void hx.ajax("GET", path, {
              target: "#stats-content",
              swap: "outerHTML show:window:top",
              push: "true",
            });
          }
        },
      },
    });
    charts.set(container, chart);
  } catch (error) {
    fail(container, error);
  }
}

function destroy(container: HTMLElement): void {
  charts.get(container)?.destroy();
  charts.delete(container);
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
