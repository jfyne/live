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

const SVG_NS = "http://www.w3.org/2000/svg";
const MATHML_NS = "http://www.w3.org/1998/Math/MathML";

/**
 * Instance-scoped DOM patcher with namespace-aware fragment parsing and full
 * subtree hook lifecycle management.
 */
export class Patcher {
    // The page as the server last described it. The DOM is no substitute, as
    // hooks and other scripts change that.
    private page: Document | null = null;
    private readonly dispatch: EventDispatch;
    private readonly forms: Forms;

    constructor(dispatch: EventDispatch, forms: Forms) {
        this.dispatch = dispatch;
        this.forms = forms;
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
        this.forms.dehydrate();

        for (const p of event.data as PatchEvent[]) {
            if (p.Action === Sync) {
                this.sync(p.HTML);
                continue;
            }
            this.applyPatch(p);
            this.updatePage(p);
        }

        this.forms.hydrate();
    }

    /**
     * Change only what differs between the last known page and this one.
     */
    private sync(html: string): void {
        const from = this.page ?? currentPage();
        const to = parsePage(html);
        if (bodyTextChanged(from, to)) {
            for (const p of diffHead(from, to)) {
                this.applyPatch(p);
            }
            const oldChildren = Array.from(document.body.children);
            for (const child of oldChildren) {
                this.dispatch.beforeDestroySubtree(child, true);
            }
            document.body.innerHTML = to.body.innerHTML;
            for (const child of oldChildren) {
                this.dispatch.destroyedSubtree(child, true);
            }
            this.dispatch.mountSubtree(document.body);
        } else {
            for (const p of diffPages(from, to)) {
                this.applyPatch(p);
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
                    target.replaceWith(this.html2Node(e.HTML, target.namespaceURI));
                }
                break;
            case Append:
                target.append(this.html2Node(e.HTML, target.namespaceURI));
                break;
            case Prepend:
                target.prepend(this.html2Node(e.HTML, target.namespaceURI));
                break;
        }
    }

    private applyPatch(e: PatchEvent): void {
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
                    const newNode = this.html2Node(e.HTML, target.namespaceURI);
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
                            this.dispatch.migrateHook(target, newNode);
                        }
                        this.dispatch.updated(newNode);
                        this.dispatch.mountSubtree(newNode);
                    } else {
                        this.dispatch.beforeDestroySubtree(target, true);
                        target.replaceWith(newNode);
                        this.dispatch.destroyedSubtree(target, true);
                    }
                }
                break;
            case Append: {
                const newNode = this.html2Node(e.HTML, target.namespaceURI);
                if (newNode instanceof Element) {
                    this.dispatch.beforeUpdate(target, newNode);
                }
                target.append(newNode);
                this.dispatch.updated(target);
                if (newNode instanceof Element) {
                    this.dispatch.mountSubtree(newNode);
                }
                break;
            }
            case Prepend: {
                const newNode = this.html2Node(e.HTML, target.namespaceURI);
                if (newNode instanceof Element) {
                    this.dispatch.beforeUpdate(target, newNode);
                }
                target.prepend(newNode);
                this.dispatch.updated(target);
                if (newNode instanceof Element) {
                    this.dispatch.mountSubtree(newNode);
                }
                break;
            }
        }
    }

    private html2Node(html: string, namespaceURI: string | null): Node {
        const trimmed = html.trim();
        const template = document.createElement("template");
        if (namespaceURI === SVG_NS && !/^<svg[\s>/]/i.test(trimmed)) {
            template.innerHTML = `<svg xmlns="${SVG_NS}">${trimmed}</svg>`;
            return (
                template.content.firstElementChild?.firstChild ?? document.createTextNode(trimmed)
            );
        }
        if (namespaceURI === MATHML_NS && !/^<math[\s>/]/i.test(trimmed)) {
            template.innerHTML = `<math xmlns="${MATHML_NS}">${trimmed}</math>`;
            return (
                template.content.firstElementChild?.firstChild ?? document.createTextNode(trimmed)
            );
        }
        template.innerHTML = trimmed;
        if (template.content.firstChild === null) {
            return document.createTextNode(trimmed);
        }
        return template.content.firstChild;
    }
}
