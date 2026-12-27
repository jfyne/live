import { elementHook } from "./element.ts";
import type { DOM, Hook, HookContext, Hooks, PushEventPayload } from "./interop.ts";

export const EventMounted = "live:mounted";
export const EventBeforeUpdate = "live:beforeupdate";
export const EventUpdated = "live:updated";
export const EventBeforeDestroy = "live:beforedestroy";
export const EventDestroyed = "live:destroyed";
export const EventDisconnected = "live:disconnected";
export const EventReconnected = "live:reconnected";
/** Dispatched on a form, bubbling, when its files could not be uploaded. */
export const EventUploadError = "live:uploaderror";

export const ClassConnected = "live-connected";
export const ClassDisconnected = "live-disconnected";
export const ClassError = "live-error";

export interface EventSender {
    send(e: LiveEvent): void;
}

/**
 * LiveEvent is an event passed back and forth between the frontend and server.
 */
export class LiveEvent {
    public typ: string;
    public id: number;
    public data: unknown;
    /** Refs of the uploaded files a submit expects the server to hold. */
    public uploads: number[] | undefined;
    private static sequence = 1;

    constructor(typ: string, data: unknown, id = 0) {
        this.typ = typ;
        this.data = data;
        this.id = id;
    }

    /**
     * Get the next monotonically increasing event ID.
     */
    public static GetID(): number {
        return this.sequence++;
    }

    /**
     * Convert the event into its wire format.
     */
    public serialize(): string {
        const wire: { t: string; i: number; d: unknown; u?: number[] } = {
            t: this.typ,
            i: this.id,
            d: this.data,
        };
        if (this.uploads !== undefined && this.uploads.length > 0) {
            wire.u = this.uploads;
        }
        return JSON.stringify(wire);
    }

    /**
     * Parse an incoming wire message into a LiveEvent.
     */
    public static fromMessage(raw: string): LiveEvent {
        const parsed: unknown = JSON.parse(raw);
        if (
            typeof parsed !== "object" ||
            parsed === null ||
            typeof (parsed as { t?: unknown }).t !== "string"
        ) {
            throw new TypeError("invalid live event message");
        }
        const { t, d, i } = parsed as { t: string; d?: unknown; i?: number };
        return new LiveEvent(t, d, i);
    }
}

interface EventSubscription {
    callback: (data: unknown) => void;
}

/**
 * EventDispatch sends lifecycle events to hooked elements and dispatches
 * events pushed from the server. Subscriptions registered via handleEvent are
 * automatically removed when their owning element is destroyed.
 */
export class EventDispatch {
    private readonly hooks: Hooks;
    private readonly dom: DOM | undefined;
    private readonly sender: EventSender | undefined;
    private readonly eventHandlers = new Map<string, Set<EventSubscription>>();
    private readonly elementCleanups = new WeakMap<Element, Array<() => void>>();
    private readonly mountedHooks = new WeakSet<Element>();

    constructor(hooks: Hooks = {}, dom?: DOM, sender?: EventSender) {
        this.hooks = hooks;
        this.dom = dom;
        this.sender = sender;
    }

    /**
     * Handle an event pushed from the server.
     */
    public handleEvent(ev: LiveEvent): void {
        const handlers = this.eventHandlers.get(ev.typ);
        if (!handlers) {
            return;
        }
        for (const entry of Array.from(handlers)) {
            entry.callback(ev.data);
        }
    }

    /**
     * Mount any unmounted [live-hook] elements within root (including root itself).
     */
    public mountSubtree(root: ParentNode = document): void {
        if (
            root instanceof Element &&
            root.hasAttribute("live-hook") &&
            !this.mountedHooks.has(root)
        ) {
            this.mountedHooks.add(root);
            this.mounted(root);
        }
        for (const el of root.querySelectorAll("[live-hook]")) {
            if (!this.mountedHooks.has(el)) {
                this.mountedHooks.add(el);
                this.mounted(el);
            }
        }
    }

    /**
     * Collect hooked elements in a subtree in reverse DOM order (children before
     * parent), optionally including root itself last.
     */
    public collectHookedSubtree(root: Element, includeRoot: boolean): Element[] {
        const els = Array.from(root.querySelectorAll("[live-hook]")).reverse();
        if (includeRoot && elementHook(root) !== null) {
            els.push(root);
        }
        return els;
    }

    public beforeDestroySubtree(root: Element, includeRoot = true): void {
        for (const el of this.collectHookedSubtree(root, includeRoot)) {
            this.beforeDestroy(el);
        }
    }

    public destroyedSubtree(root: Element, includeRoot = true): void {
        for (const el of this.collectHookedSubtree(root, includeRoot)) {
            this.destroyed(el);
        }
    }

    /**
     * Destroy all mounted hooks in the document and clear all event handlers.
     */
    public destroyAll(): void {
        const els = Array.from(document.querySelectorAll("[live-hook]")).reverse();
        for (const el of els) {
            this.beforeDestroy(el);
        }
        for (const el of els) {
            this.destroyed(el);
        }
        this.eventHandlers.clear();
    }

    /**
     * Handle an element being mounted.
     */
    public mounted(element: Element): void {
        this.mountedHooks.add(element);
        const event = new CustomEvent(EventMounted);
        const h = this.getElementHooks(element);
        if (h === null) {
            return;
        }
        this.callHook(event, element, h.mounted);
    }

    /**
     * Before an element is updated.
     */
    public beforeUpdate(fromEl: Element, toEl: Element): void {
        const event = new CustomEvent(EventBeforeUpdate);
        const h = this.getElementHooks(fromEl);
        if (h !== null) {
            this.callHook(event, fromEl, h.beforeUpdate);
        }
        this.dom?.onBeforeElUpdated?.(fromEl, toEl);
    }

    /**
     * After an element has been updated.
     */
    public updated(element: Element): void {
        const event = new CustomEvent(EventUpdated);
        const h = this.getElementHooks(element);
        if (h === null) {
            return;
        }
        this.callHook(event, element, h.updated);
    }

    /**
     * Before an element is destroyed.
     */
    public beforeDestroy(element: Element): void {
        const event = new CustomEvent(EventBeforeDestroy);
        const h = this.getElementHooks(element);
        if (h === null) {
            return;
        }
        this.callHook(event, element, h.beforeDestroy);
    }

    /**
     * After an element has been destroyed. Always cleans up subscriptions
     * registered by this element.
     */
    public destroyed(element: Element): void {
        const event = new CustomEvent(EventDestroyed);
        const h = this.getElementHooks(element);
        if (h !== null) {
            this.callHook(event, element, h.destroyed);
        }
        this.cleanupElement(element);
    }

    /**
     * Handle a disconnection event.
     */
    public disconnected(): void {
        const event = new CustomEvent(EventDisconnected);
        for (const element of document.querySelectorAll("[live-hook]")) {
            const h = this.getElementHooks(element);
            if (h === null) {
                continue;
            }
            this.callHook(event, element, h.disconnected);
        }
        document.body.classList.add(ClassDisconnected);
        document.body.classList.remove(ClassConnected);
    }

    /**
     * Handle a reconnection event.
     */
    public reconnected(): void {
        const event = new CustomEvent(EventReconnected);
        for (const element of document.querySelectorAll("[live-hook]")) {
            const h = this.getElementHooks(element);
            if (h === null) {
                continue;
            }
            this.callHook(event, element, h.reconnected);
        }
        document.body.classList.remove(ClassDisconnected);
        document.body.classList.add(ClassConnected);
    }

    /**
     * Handle an error event.
     */
    public error(): void {
        document.body.classList.add(ClassError);
    }

    /**
     * Remove mount tracking and run handleEvent cleanups for an element without
     * firing beforeDestroy/destroyed lifecycle hooks.
     */
    public cleanupElement(el: Element): void {
        const cleanups = this.elementCleanups.get(el);
        this.elementCleanups.delete(el);
        this.mountedHooks.delete(el);
        if (!cleanups) {
            return;
        }
        for (const cleanup of cleanups) {
            cleanup();
        }
    }

    private getElementHooks(element: Element): Hook | null {
        const val = elementHook(element);
        if (val === null || !Object.hasOwn(this.hooks, val)) {
            return null;
        }
        return this.hooks[val];
    }

    private callHook(
        event: CustomEvent,
        el: Element,
        f: ((this: HookContext) => void) | undefined,
    ): void {
        if (f === undefined) {
            return;
        }
        const pushEvent = (e: LiveEvent | PushEventPayload): void => {
            if (!this.sender) {
                return;
            }
            if (e instanceof LiveEvent) {
                this.sender.send(e);
                return;
            }
            this.sender.send(new LiveEvent(e.t, e.d, e.i));
        };
        const handleEvent = (e: string, cb: (d: unknown) => void): (() => void) => {
            let set = this.eventHandlers.get(e);
            if (!set) {
                set = new Set();
                this.eventHandlers.set(e, set);
            }
            const entry: EventSubscription = { callback: cb };
            set.add(entry);
            const unsubscribe = (): void => {
                const cur = this.eventHandlers.get(e);
                if (!cur) {
                    return;
                }
                cur.delete(entry);
                if (cur.size === 0) {
                    this.eventHandlers.delete(e);
                }
            };
            let cleanups = this.elementCleanups.get(el);
            if (!cleanups) {
                cleanups = [];
                this.elementCleanups.set(el, cleanups);
            }
            cleanups.push(unsubscribe);
            return unsubscribe;
        };
        const ctx: HookContext = { el, pushEvent, handleEvent };
        f.call(ctx);
        el.dispatchEvent(event);
    }
}
