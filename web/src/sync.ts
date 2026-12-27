/**
 * A change to the DOM, as sent by the server.
 */
export interface PatchEvent {
    Anchor: string;
    Action: number;
    HTML: string;
}

export const Noop = 0;
export const Replace = 1;
export const Append = 2;
export const Prepend = 3;
export const Sync = 4;

export type PatchAction =
    | typeof Noop
    | typeof Replace
    | typeof Append
    | typeof Prepend
    | typeof Sync;

const anchorPrefix = "_l";

/**
 * Read a page into a document of its own, where no script runs and
 * nothing loads.
 */
export function parsePage(html: string): Document {
    return new DOMParser().parseFromString(html, "text/html");
}

/**
 * The page the browser shows, without what this library and other
 * scripts are known to have added to it.
 */
export function currentPage(): Document {
    const page = parsePage(document.documentElement.outerHTML);
    for (const el of page.querySelectorAll("head *, body *")) {
        // Every element from the server has an anchor.
        if (anchor(el) === null) {
            el.remove();
            continue;
        }
        for (const name of el.getAttributeNames()) {
            if (name.startsWith("live-") && name.endsWith("-wired")) {
                el.removeAttribute(name);
            }
        }
    }
    return page;
}

/**
 * The patches that turn one document's head into another's.
 */
export function diffHead(from: Document, to: Document): PatchEvent[] {
    return diffChildren(from.head, to.head);
}

/**
 * The patches that turn one page from the server into another.
 */
export function diffPages(from: Document, to: Document): PatchEvent[] {
    // The html, head and body elements themselves can't be patched.
    return [...diffHead(from, to), ...diffChildren(from.body, to.body)];
}

/**
 * Whether text directly in the body differs, which no patch can change.
 */
export function bodyTextChanged(from: Document, to: Document): boolean {
    return !sameText(from.body, to.body);
}

function diffElement(from: Element, to: Element): PatchEvent[] {
    // What is in these is not the server's, or not all of it.
    const update = to.getAttribute("live-update");
    if (
        update !== null &&
        update !== "replace" &&
        from.tagName === to.tagName &&
        from.getAttribute("live-update") === update
    ) {
        return [];
    }
    if (from.isEqualNode(to)) {
        return [];
    }
    if (!from.cloneNode(false).isEqualNode(to.cloneNode(false)) || !sameText(from, to)) {
        return patch(from, Replace, to.outerHTML);
    }
    return diffChildren(from, to);
}

function diffChildren(from: Element, to: Element): PatchEvent[] {
    const output: PatchEvent[] = [];
    const length = Math.max(from.children.length, to.children.length);
    for (let i = 0; i < length; i++) {
        if (i >= to.children.length) {
            output.push(...patch(from.children[i], Replace, ""));
        } else if (i >= from.children.length) {
            output.push(...patch(from, Append, to.children[i].outerHTML));
        } else {
            output.push(...diffElement(from.children[i], to.children[i]));
        }
    }
    return output;
}

function isElement(n?: Node): boolean {
    return n === undefined || n.nodeType === Node.ELEMENT_NODE;
}

/**
 * Text has no anchor, so it can only change along with its parent. It is
 * the same if the same text is at the same place between the elements.
 */
function sameText(from: Element, to: Element): boolean {
    const a = Array.from(from.childNodes);
    const b = Array.from(to.childNodes);
    for (let i = 0; i < Math.max(a.length, b.length); i++) {
        if (isElement(a[i]) && isElement(b[i])) {
            continue;
        }
        if (!a[i] || !b[i] || !a[i].isEqualNode(b[i])) {
            return false;
        }
    }
    return true;
}

function patch(target: Element, action: PatchAction, html: string): PatchEvent[] {
    const name = anchor(target);
    return name === null ? [] : [{ Anchor: name, Action: action, HTML: html }];
}

function anchor(el: Element): string | null {
    return el.getAttributeNames().find((n) => n.startsWith(anchorPrefix)) ?? null;
}
