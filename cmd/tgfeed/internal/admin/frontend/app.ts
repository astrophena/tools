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
  const title = document.getElementById("dashboard-content")?.dataset.pageTitle;
  if (title) document.title = title;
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

document.addEventListener("htmx:confirm", (event) => {
  const { verb, target } = (event as CustomEvent).detail;
  if (
    verb === "get" && hasUnsavedChanges(target) &&
    !globalThis.confirm("Discard unsaved changes?")
  ) {
    event.preventDefault();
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
  if (!target?.closest('nav [hx-get="/config"]')) return;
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

document.addEventListener("htmx:afterSwap", (event) => {
  enhance(liveSwapRoot(event));
});
document.addEventListener("htmx:historyRestore", () => enhance());
for (const name of preloadEvents) {
  document.addEventListener(name, preloadEditorForConfiguration);
}
document.addEventListener("DOMContentLoaded", () => enhance());
