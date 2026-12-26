import { LiveEvent, EventDispatch } from "./event";
import { Forms } from "./forms";
import {
    PatchEvent,
    Append,
    Prepend,
    Replace,
    Sync,
    bodyTextChanged,
    currentPage,
    diffHead,
    diffPages,
    parsePage,
} from "./sync";

/**
 * Handle patches from the backend.
 */
export class Patch {
    // The page as the server last described it. The DOM is no substitute, as
    // hooks and other scripts change that.
    private static page: Document | null = null;

    /**
     * Set the page that the next patches start from.
     */
    static setPage(html: string) {
        this.page = parsePage(html);
    }

    static handle(event: LiveEvent) {
        Forms.dehydrate();

        const patches = event.data;
        patches.forEach((p: PatchEvent) => {
            if (p.Action === Sync) {
                Patch.sync(p.HTML);
                return;
            }
            Patch.applyPatch(p);
            Patch.updatePage(p);
        });

        Forms.hydrate();
    }

    /**
     * Change only what differs between the last known page and this one.
     */
    private static sync(html: string) {
        const from = this.page ?? currentPage();
        const to = parsePage(html);
        if (bodyTextChanged(from, to)) {
            diffHead(from, to).forEach(Patch.applyPatch);
            document.body.innerHTML = to.body.innerHTML;
        } else {
            diffPages(from, to).forEach(Patch.applyPatch);
        }
        this.page = to;
    }

    private static updatePage(e: PatchEvent) {
        const target = this.page?.querySelector(`*[${e.Anchor}]`);
        if (!target) {
            return;
        }
        const node = Patch.html2Node(e.HTML);
        switch (e.Action) {
            case Replace:
                e.HTML === "" ? target.remove() : target.replaceWith(node);
                break;
            case Append:
                target.append(node);
                break;
            case Prepend:
                target.prepend(node);
                break;
        }
    }

    private static applyPatch(e: PatchEvent) {
        const target = document.querySelector(`*[${e.Anchor}]`);
        if (target === null) {
            return;
        }

        const newElement = Patch.html2Node(e.HTML);
        switch (e.Action) {
            case 0: // NOOP
                return;
            case 1: // REPLACE
                if (e.HTML === "") {
                    EventDispatch.beforeDestroy(target);
                    target.remove();
                    EventDispatch.destroyed(target);
                } else {
                    EventDispatch.beforeUpdate(target, newElement as Element);
                    target.replaceWith(newElement);
                    EventDispatch.updated(newElement as Element);
                }
                break;
            case 2: // APPEND
                EventDispatch.beforeUpdate(target, newElement as Element);
                target.append(newElement);
                EventDispatch.updated(target);
                break;
            case 3: // PREPEND
                EventDispatch.beforeUpdate(target, newElement as Element);
                target.prepend(newElement);
                EventDispatch.updated(target);
                break;
        }
    }

    private static html2Node(html: string): Node {
        const template = document.createElement("template");
        html = html.trim();
        template.innerHTML = html;
        if (template.content.firstChild === null) {
            return document.createTextNode(html);
        }
        return template.content.firstChild;
    }
}
