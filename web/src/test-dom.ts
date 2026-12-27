import { Window } from "happy-dom";

let currentWindow: Window | null = null;

const GLOBAL_KEYS = [
    "window",
    "document",
    "location",
    "history",
    "navigator",
    "DOMParser",
    "Node",
    "Element",
    "HTMLElement",
    "HTMLInputElement",
    "HTMLTextAreaElement",
    "HTMLSelectElement",
    "HTMLFormElement",
    "Event",
    "CustomEvent",
    "KeyboardEvent",
    "PopStateEvent",
    "FormData",
    "File",
] as const;

/**
 * Create a fresh happy-dom Window and bind its DOM globals onto globalThis
 * without overwriting setTimeout/clearTimeout so node:test mock timers work.
 */
export function setupDOM(url = "http://localhost/"): Window {
    if (currentWindow !== null) {
        void currentWindow.happyDOM.close();
        currentWindow = null;
    }
    const win = new Window({ url });
    currentWindow = win;
    const g = globalThis as Record<string, unknown>;
    const w = win as unknown as Record<string, unknown>;
    for (const key of GLOBAL_KEYS) {
        Object.defineProperty(g, key, {
            configurable: true,
            writable: true,
            value: key === "window" ? win : w[key],
        });
    }
    return win;
}

export async function teardownDOM(): Promise<void> {
    if (currentWindow !== null) {
        const win = currentWindow;
        currentWindow = null;
        await win.happyDOM.close();
    }
}
