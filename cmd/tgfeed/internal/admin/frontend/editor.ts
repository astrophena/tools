import {
  autocompletion,
  closeBrackets,
  closeBracketsKeymap,
  CompletionContext,
  completionKeymap,
} from "@codemirror/autocomplete";
import { defaultKeymap, history, historyKeymap } from "@codemirror/commands";
import { python } from "@codemirror/lang-python";
import {
  bracketMatching,
  defaultHighlightStyle,
  indentOnInput,
  syntaxHighlighting,
} from "@codemirror/language";
import {
  Compartment,
  EditorState,
  RangeSetBuilder,
  StateEffect,
  StateField,
} from "@codemirror/state";
import {
  Decoration,
  DecorationSet,
  drawSelection,
  dropCursor,
  EditorView,
  highlightActiveLine,
  highlightActiveLineGutter,
  highlightSpecialChars,
  keymap,
  lineNumbers,
  WidgetType,
} from "@codemirror/view";
import { oneDark } from "@codemirror/theme-one-dark";

import { defineElementExtension } from "./htmx.ts";

const editors = new WeakMap<HTMLTextAreaElement, EditorView>();

const dark = matchMedia("(prefers-color-scheme: dark)");
const theme = new Compartment();
dark.addEventListener("change", () => {
  for (
    const textarea of document.querySelectorAll<HTMLTextAreaElement>(
      "textarea[data-code-editor]",
    )
  ) {
    editors.get(textarea)?.dispatch({
      effects: theme.reconfigure(dark.matches ? oneDark : []),
    });
  }
});

const completionOptions = [
  "feed",
  "url=",
  "title=",
  "message_thread_id=",
  "block_rule=",
  "keep_rule=",
  "digest=",
  "format=",
  "always_send_new_items=",
  "True",
  "False",
].map((label) => ({
  label,
  type: label === "feed" ? "function" : "keyword",
}));

class ErrorWidget extends WidgetType {
  constructor(readonly message: string) {
    super();
  }

  override eq(other: ErrorWidget): boolean {
    return other.message === this.message;
  }

  override toDOM(): HTMLElement {
    const element = document.createElement("div");
    element.className = "cm-error-widget";
    element.textContent = this.message;
    return element;
  }
}

type InlineError = { line: number; message: string } | null;

const setInlineError = StateEffect.define<InlineError>();

const inlineErrorField = StateField.define<DecorationSet>({
  create: () => Decoration.none,
  update(decorations, transaction) {
    decorations = transaction.docChanged
      ? Decoration.none
      : decorations.map(transaction.changes);
    for (const effect of transaction.effects) {
      if (!effect.is(setInlineError)) continue;
      const error = effect.value;
      if (
        !error || error.line <= 0 || error.line > transaction.state.doc.lines
      ) {
        decorations = Decoration.none;
        continue;
      }
      const line = transaction.state.doc.line(error.line);
      const builder = new RangeSetBuilder<Decoration>();
      builder.add(
        line.from,
        line.from,
        Decoration.widget({
          widget: new ErrorWidget(error.message),
          side: -1,
          block: true,
        }),
      );
      if (line.to > line.from) {
        builder.add(
          line.from,
          line.to,
          Decoration.mark({ class: "cm-error-line" }),
        );
      }
      decorations = builder.finish();
    }
    return decorations;
  },
  provide: (field) => EditorView.decorations.from(field),
});

function completions(context: CompletionContext) {
  const word = context.matchBefore(/\w*/);
  if (!word || (word.from === word.to && !context.explicit)) return null;
  return { from: word.from, options: completionOptions };
}

function updateDirtyState(
  textarea: HTMLTextAreaElement,
  panel: HTMLElement | null,
  status: HTMLElement | null,
  save: HTMLButtonElement | null,
  baseline: string,
): void {
  const dirty = textarea.value !== baseline;
  if (panel) panel.dataset.dirty = String(dirty);
  if (status) {
    status.textContent = dirty ? "Unsaved" : "Saved";
  }
  if (save) save.disabled = !dirty;
}

function showInlineError(view: EditorView, value: string | undefined): void {
  const match = value?.match(/:(\d+):(\d+): (.*)/);
  if (!match) return;
  const lineNumber = Number.parseInt(match[1], 10);
  const column = Number.parseInt(match[2], 10);
  if (lineNumber <= 0 || lineNumber > view.state.doc.lines) return;
  const line = view.state.doc.line(lineNumber);
  const position = column > 0 && column <= line.length + 1
    ? line.from + column - 1
    : line.from;
  view.dispatch({
    selection: { anchor: position },
    effects: [
      setInlineError.of({ line: lineNumber, message: match[3] }),
      EditorView.scrollIntoView(position, { y: "center" }),
    ],
  });
  view.focus();
}

function initialize(textarea: HTMLTextAreaElement): void {
  if (editors.has(textarea)) return;
  const panel = textarea.closest("section");
  const status = panel?.querySelector<HTMLElement>("[data-editor-status]") ??
    null;
  const save = panel?.querySelector<HTMLButtonElement>("[data-editor-save]") ??
    null;
  // Keep the textarea as the form control; CodeMirror mirrors changes into it.
  const baseline = textarea.dataset.baseline ?? textarea.value;
  updateDirtyState(textarea, panel, status, save, baseline);
  const parent = document.createElement("div");
  textarea.insertAdjacentElement("afterend", parent);
  textarea.hidden = true;
  const view = new EditorView({
    parent,
    state: EditorState.create({
      doc: textarea.value,
      extensions: [
        lineNumbers(),
        highlightActiveLineGutter(),
        highlightSpecialChars(),
        history(),
        drawSelection(),
        dropCursor(),
        indentOnInput(),
        syntaxHighlighting(defaultHighlightStyle, { fallback: true }),
        bracketMatching(),
        closeBrackets(),
        python(),
        theme.of(dark.matches ? oneDark : []),
        EditorView.contentAttributes.of({
          "aria-label": textarea.labels?.[0]?.textContent ?? textarea.name,
        }),
        EditorView.lineWrapping,
        EditorState.tabSize.of(4),
        autocompletion({ override: [completions] }),
        highlightActiveLine(),
        inlineErrorField,
        keymap.of([
          ...closeBracketsKeymap,
          ...defaultKeymap,
          ...historyKeymap,
          ...completionKeymap,
        ]),
        EditorView.editorAttributes.of({ class: "editor" }),
        EditorView.updateListener.of((update) => {
          if (!update.docChanged) return;
          textarea.value = update.state.doc.toString();
          updateDirtyState(textarea, panel, status, save, baseline);
        }),
      ],
    }),
  });
  editors.set(textarea, view);
  showInlineError(view, textarea.dataset.error);
}

function destroy(textarea: HTMLTextAreaElement): void {
  editors.get(textarea)?.destroy();
  editors.delete(textarea);
}

export const registerEditors = defineElementExtension<HTMLTextAreaElement>(
  "code-editor",
  "textarea[data-code-editor]",
  initialize,
  destroy,
);
