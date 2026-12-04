import htmx from "htmx.org";

declare global {
  var htmx: typeof import("htmx.org");
}

globalThis.htmx = htmx;

const editorSelector = "textarea[data-code-editor]";
const localDateTimeFormat = new Intl.DateTimeFormat(undefined, {
  day: "2-digit",
  month: "2-digit",
  year: "numeric",
  hour: "2-digit",
  minute: "2-digit",
  second: "2-digit",
  hour12: false,
});

function refreshPageMetadata(root: ParentNode = document): void {
  // Tab swaps replace only #dashboard-content; sync shell controls here.
  const content = document.getElementById("dashboard-content");
  const title = content?.dataset.pageTitle;
  if (title) document.title = title;
  const route = content?.dataset.route;
  if (route) {
    const isStats = route === "stats";
    const path = isStats ? "/stats" : "/config";
    document.querySelectorAll<HTMLElement>(".tab-nav .tab-button").forEach(
      (button) => {
        button.classList.toggle(
          "active",
          button.getAttribute("hx-get") === path,
        );
      },
    );
    const refresh = document.getElementById("refresh-all");
    if (refresh) {
      refresh.setAttribute("hx-get", path);
      refresh.setAttribute("href", path);
      refresh.textContent = isStats ? "Refresh stats" : "Reload all";
    }
    const save = document.getElementById("save-all");
    if (save) save.hidden = route !== "configuration";
  }
  root.querySelectorAll<HTMLElement>("time[data-local-time]").forEach(
    (element) => {
      const date = new Date(element.getAttribute("datetime") ?? "");
      if (!Number.isNaN(date.getTime())) {
        element.textContent = localDateTimeFormat.format(date);
      }
    },
  );
}

function hasUnsavedChanges(root: ParentNode = document): boolean {
  return Array.from(root.querySelectorAll<HTMLTextAreaElement>(editorSelector))
    .some((textarea) =>
      textarea.value !== (textarea.dataset.baseline ?? textarea.defaultValue)
    );
}

function discardedEditorScope(element: HTMLElement): ParentNode | null {
  if (element.matches("#refresh-all, .tab-nav .tab-button")) return document;
  if (element.matches(".panel-actions .button-ghost")) {
    return element.closest("[data-editor-panel]");
  }
  return null;
}

type HtmxConfirmDetail = {
  elt: HTMLElement;
  issueRequest: (skipConfirmation?: boolean) => void;
};

document.addEventListener("htmx:confirm", (event) => {
  const detail = (event as CustomEvent<HtmxConfirmDetail>).detail;
  if (!detail?.elt) return;
  const scope = discardedEditorScope(detail.elt);
  if (!scope || !hasUnsavedChanges(scope)) return;
  event.preventDefault();
  if (globalThis.confirm("Discard unsaved changes?")) {
    detail.issueRequest(true);
  }
});

globalThis.addEventListener("beforeunload", (event) => {
  if (!hasUnsavedChanges()) return;
  event.preventDefault();
  event.returnValue = "";
});

let currentHistoryURL = location.href;
let currentHistoryState = history.state;

function rememberHistoryEntry(): void {
  currentHistoryURL = location.href;
  currentHistoryState = history.state;
}

document.addEventListener("htmx:pushedIntoHistory", rememberHistoryEntry);
document.addEventListener("htmx:replacedInHistory", rememberHistoryEntry);
globalThis.addEventListener("popstate", (event) => {
  if (
    !hasUnsavedChanges() || globalThis.confirm("Discard unsaved changes?")
  ) {
    rememberHistoryEntry();
    return;
  }
  event.stopImmediatePropagation();
  history.pushState(currentHistoryState, "", currentHistoryURL);
}, { capture: true });

async function loadEnhancements(root: ParentNode = document): Promise<void> {
  // Lazy-load Chart.js and CodeMirror only when matching elements are present.
  const jobs: Promise<void>[] = [];
  if (root.querySelector("[data-chart-spec]")) {
    jobs.push(
      import("./charts.ts").then((module) => module.registerCharts(root)),
    );
  }
  if (root.querySelector(editorSelector)) {
    jobs.push(
      import("./editor.ts").then((module) => module.registerEditors(root)),
    );
  }
  await Promise.all(jobs);
}

function enhance(root: ParentNode = document): void {
  refreshPageMetadata(root);
  void loadEnhancements(root);
}

const preloadEvents = ["pointerover", "pointerdown", "focusin"] as const;

function preloadEditorForConfiguration(event: Event): void {
  const target = event.target as Element | null;
  if (!target?.closest('.tab-nav [hx-get="/config"]')) return;
  for (const name of preloadEvents) {
    document.removeEventListener(name, preloadEditorForConfiguration);
  }
  void import("./editor.ts");
}

function liveSwapRoot(event: Event): ParentNode {
  const target = (event as CustomEvent).detail?.target;
  if (!(target instanceof HTMLElement)) return document;
  if (target.isConnected) return target;
  // An outerHTML swap reports the removed element; look up its replacement by ID.
  return document.getElementById(target.id) ?? document;
}

let progressTimer: number | undefined;

document.addEventListener("htmx:afterRequest", () => {
  const bar = document.querySelector<HTMLElement>(".htmx-progress-bar");
  if (!bar) return;
  clearTimeout(progressTimer);
  bar.style.transition = "width 0.2s ease, opacity 0.4s ease 0.2s";
  bar.style.width = "100%";
  bar.style.opacity = "0";
  progressTimer = setTimeout(() => {
    bar.style.width = "";
    bar.style.opacity = "";
    bar.style.transition = "";
  }, 600);
});

document.addEventListener("htmx:afterSwap", (event) => {
  enhance(liveSwapRoot(event));
});
document.addEventListener("htmx:historyRestore", () => enhance());
for (const name of preloadEvents) {
  document.addEventListener(name, preloadEditorForConfiguration);
}
document.addEventListener("DOMContentLoaded", () => enhance());

document.addEventListener("toggle", (event) => {
  const details = event.target as HTMLDetailsElement;
  if (!details.matches("details[data-stats-details]")) return;
  const url = new URL(location.href);
  if (details.open) url.searchParams.set("details", "true");
  else url.searchParams.delete("details");
  history.replaceState(history.state, "", url);
}, true);

document.addEventListener("htmx:configRequest", (event) => {
  const details = document.querySelector<HTMLDetailsElement>(
    "details[data-stats-details]",
  );
  if (!details?.open) return;
  (event as CustomEvent).detail.parameters.set("details", "true");
});
