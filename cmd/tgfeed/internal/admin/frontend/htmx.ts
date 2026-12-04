import htmx, { HtmxExtension } from "htmx.org";

export const hx = htmx as unknown as {
  ajax: (
    verb: "GET",
    path: string,
    context: Record<string, unknown>,
  ) => Promise<void>;
  defineExtension: (name: string, extension: Partial<HtmxExtension>) => void;
};

function matchingElements<E extends HTMLElement>(
  root: ParentNode,
  selector: string,
): E[] {
  const elements = Array.from(root.querySelectorAll<E>(selector));
  if (root instanceof HTMLElement && root.matches(selector)) {
    elements.unshift(root as E);
  }
  return elements;
}

export function defineElementExtension<E extends HTMLElement>(
  name: string,
  selector: string,
  mount: (element: E) => void,
  unmount: (element: E) => void,
): (root?: ParentNode) => void {
  let registered = false;
  return (root: ParentNode = document) => {
    if (!registered) {
      registered = true;
      hx.defineExtension(name, {
        onEvent(eventName, event) {
          const element = (event as CustomEvent).detail?.elt as
            | HTMLElement
            | undefined;
          if (!element) return true;
          if (eventName === "htmx:afterProcessNode") {
            for (const match of matchingElements<E>(element, selector)) {
              mount(match);
            }
          } else if (eventName === "htmx:beforeCleanupElement") {
            for (const match of matchingElements<E>(element, selector)) {
              unmount(match);
            }
          }
          return true;
        },
      });
    }
    for (const match of matchingElements<E>(root, selector)) {
      mount(match);
    }
  };
}
