import type { LiveEvent } from "./event.ts";

/**
 * Plain event payload accepted by HookContext.pushEvent.
 */
export interface PushEventPayload {
    t: string;
    d?: unknown;
    i?: number;
}

/**
 * Execution context bound to `this` when invoking a hook lifecycle callback.
 */
export interface HookContext {
    readonly el: Element;
    pushEvent: (e: LiveEvent | PushEventPayload) => void;
    handleEvent: (event: string, callback: (data: unknown) => void) => () => void;
}

/**
 * Hooks supplied for interop.
 */
export interface Hooks {
    [id: string]: Hook;
}

/**
 * A hook for running external JS.
 */
export interface Hook {
    /**
     * The element has been added to the DOM and its server
     * LiveHandler has finished mounting.
     */
    mounted?: (this: HookContext) => void;

    /**
     * The element is about to be updated in the DOM.
     * Note: any call here must be synchronous as the operation
     * cannot be deferred or cancelled.
     */
    beforeUpdate?: (this: HookContext) => void;

    /**
     * The element has been updated in the DOM by the server.
     */
    updated?: (this: HookContext) => void;

    /**
     * The element is about to be removed from the DOM.
     * Note: any call here must be synchronous as the operation
     * cannot be deferred or cancelled.
     */
    beforeDestroy?: (this: HookContext) => void;

    /**
     * The element has been removed from the page, either by
     * a parent update, or by the parent being removed entirely.
     */
    destroyed?: (this: HookContext) => void;

    /**
     * The element's parent LiveHandler has disconnected from
     * the server.
     */
    disconnected?: (this: HookContext) => void;

    /**
     * The element's parent LiveHandler has reconnected to the
     * server.
     */
    reconnected?: (this: HookContext) => void;
}

/**
 * The DOM management interface. This allows external JS libraries to
 * interop with Live.
 */
export interface DOM {
    /**
     * The fromEl and toEl DOM nodes are passed to the function
     * just before the DOM patch operation occurs in Live. This
     * allows external libraries to (re)initialize DOM elements
     * or copy attributes as necessary as Live performs its own
     * patch operations. The update operation cannot be cancelled
     * or deferred, and the return value is ignored.
     */
    onBeforeElUpdated?: (fromEl: Element, toEl: Element) => void;
}
