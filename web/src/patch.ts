import { elementHook } from "./element.ts";
import type { EventDispatch, LiveEvent } from "./event.ts";
import type { Forms } from "./forms.ts";
import {
    Append,
    Noop,
    Prepend,
    Replace,
    Sync,
    bodyTextChanged,
    currentPage,
    diffHead,
    diffPages,
    parsePage,
    type PatchEvent,
} from "./sync.ts";

const XHTML_NS = "http://www.w3.org/1999/xhtml";

/**
 * Instance-scoped DOM patcher with parent-context fragment parsing and full
 * subtree hook lifecycle management.
 */
export class Patcher {
    // The page as the server last described it. The DOM is no substitute, as
    // hooks and other scripts change that.
    private page: Document | null = null;
    private readonly dispatch: EventDispatch;
    private readonly forms: Forms;
    private readonly onHydrated: (() => void) | undefined;

    constructor(dispatch: EventDispatch, forms: Forms, onHydrated?: () => void) {
        this.dispatch = dispatch;
        this.forms = forms;
        this.onHydrated = onHydrated;
    }

    /**
     * Clear the tracked server page.
     */
    public reset(): void {
        this.page = null;
    }

    /**
     * Set the page that the next patches start from.
     */
    public setPage(html: string): void {
        this.page = parsePage(html);
    }

    public handle(event: LiveEvent): void {
        if (!Array.isArray(event.data)) {
            return;
        }
        const pendingMounts: Element[] = [];
        this.forms.dehydrate();

        for (const p of event.data as PatchEvent[]) {
            if (p.Action === Sync) {
                this.sync(p.HTML, pendingMounts);
                continue;
            }
            this.applyPatch(p, pendingMounts);
            this.updatePage(p);
        }

        this.forms.hydrate();
        this.onHydrated?.();
        for (const root of pendingMounts) {
            if (root.isConnected) {
                this.dispatch.mountSubtree(root);
            }
        }
    }

    /**
     * Change only what differs between the last known page and this one.
     */
    private sync(html: string, pendingMounts: Element[]): void {
        const from = this.page ?? currentPage();
        const to = parsePage(html);
        if (bodyTextChanged(from, to)) {
            for (const p of diffHead(from, to)) {
                this.applyPatch(p, pendingMounts);
            }
            const oldChildren = Array.from(document.body.children);
            for (const child of oldChildren) {
                this.dispatch.beforeDestroySubtree(child, true);
            }
            document.body.innerHTML = to.body.innerHTML;
            for (const child of oldChildren) {
                this.dispatch.destroyedSubtree(child, true);
            }
            pendingMounts.push(document.body);
        } else {
            for (const p of diffPages(from, to)) {
                this.applyPatch(p, pendingMounts);
            }
        }
        this.page = to;
    }

    private updatePage(e: PatchEvent): void {
        if (e.Action === Noop) {
            return;
        }
        const target = this.page?.querySelector(`[${e.Anchor}]`);
        if (!target) {
            return;
        }
        switch (e.Action) {
            case Replace:
                if (e.HTML === "") {
                    target.remove();
                } else {
                    target.replaceWith(this.html2Node(e.HTML, target.parentElement));
                }
                break;
            case Append:
                target.append(this.html2Node(e.HTML, target));
                break;
            case Prepend:
                target.prepend(this.html2Node(e.HTML, target));
                break;
        }
    }

    private applyPatch(e: PatchEvent, pendingMounts: Element[]): void {
        if (e.Action === Noop) {
            return;
        }
        const target = document.querySelector(`[${e.Anchor}]`);
        if (target === null) {
            return;
        }

        switch (e.Action) {
            case Replace:
                if (e.HTML === "") {
                    this.dispatch.beforeDestroySubtree(target, true);
                    target.remove();
                    this.dispatch.destroyedSubtree(target, true);
                } else {
                    const newNode = this.html2Node(e.HTML, target.parentElement);
                    if (newNode instanceof Element) {
                        const oldHook = elementHook(target);
                        const newHook = elementHook(newNode);
                        const sameHook = oldHook !== null && oldHook === newHook;
                        const toDestroy = this.dispatch.collectHookedSubtree(target, !sameHook);
                        for (const el of toDestroy) {
                            this.dispatch.beforeDestroy(el);
                        }
                        this.dispatch.beforeUpdate(target, newNode);
                        target.replaceWith(newNode);
                        for (const el of toDestroy) {
                            this.dispatch.destroyed(el);
                        }
                        if (sameHook) {
                            this.dispatch.cleanupElement(target);
                        }
                        this.dispatch.updated(newNode);
                        pendingMounts.push(newNode);
                    } else {
                        this.dispatch.beforeDestroySubtree(target, true);
                        target.replaceWith(newNode);
                        this.dispatch.destroyedSubtree(target, true);
                    }
                }
                break;
            case Append: {
                const newNode = this.html2Node(e.HTML, target);
                if (newNode instanceof Element) {
                    this.dispatch.beforeUpdate(target, newNode);
                }
                target.append(newNode);
                this.dispatch.updated(target);
                if (newNode instanceof Element) {
                    pendingMounts.push(newNode);
                }
                break;
            }
            case Prepend: {
                const newNode = this.html2Node(e.HTML, target);
                if (newNode instanceof Element) {
                    this.dispatch.beforeUpdate(target, newNode);
                }
                target.prepend(newNode);
                this.dispatch.updated(target);
                if (newNode instanceof Element) {
                    pendingMounts.push(newNode);
                }
                break;
            }
        }
    }

    private html2Node(html: string, parent: Element | null): Node {
        const trimmed = html.trim();
        const template = document.createElement("template");
        if (parent !== null && parent.namespaceURI !== null && parent.namespaceURI !== XHTML_NS) {
            const box = template.content.ownerDocument.importNode(parent, false) as Element;
            box.innerHTML = trimmed;
            return box.firstChild ?? document.createTextNode(trimmed);
        }
        template.innerHTML = trimmed;
        return template.content.firstChild ?? document.createTextNode(trimmed);
    }
}
