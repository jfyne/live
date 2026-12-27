import { EventDispatch, EventUploadError, LiveEvent } from "./event.ts";
import { Forms } from "./forms.ts";
import {
    GetParams,
    GetURLParams,
    UpdateURLParams,
    type ParamSender,
    type Params,
} from "./params.ts";
import type { Uploader } from "./upload.ts";

export type EventsTransport = ParamSender;

interface DebounceEntry {
    timer?: ReturnType<typeof setTimeout>;
    pending?: () => void;
    blurBound?: boolean;
}

class Limiter {
    private readonly debounceAttr = "live-debounce";
    private readonly state = new WeakMap<Element, Map<string, DebounceEntry>>();
    private readonly activeTimers = new Set<ReturnType<typeof setTimeout>>();
    private readonly signal: AbortSignal;

    constructor(signal: AbortSignal) {
        this.signal = signal;
    }

    public hasDebounce(element: Element): boolean {
        return element.hasAttribute(this.debounceAttr);
    }

    public debounce(element: Element, attr: string, e: Event, fn: EventListener): void {
        let byAttr = this.state.get(element);
        if (byAttr === undefined) {
            byAttr = new Map();
            this.state.set(element, byAttr);
        }
        let entry = byAttr.get(attr);
        if (entry === undefined) {
            entry = {};
            byAttr.set(attr, entry);
        }
        if (entry.timer !== undefined) {
            clearTimeout(entry.timer);
            this.activeTimers.delete(entry.timer);
            entry.timer = undefined;
        }
        const debounce = element.getAttribute(this.debounceAttr);
        if (debounce === null) {
            fn(e);
            return;
        }
        if (debounce === "blur") {
            entry.pending = () => {
                fn(e);
            };
            if (!entry.blurBound) {
                entry.blurBound = true;
                element.addEventListener(
                    "blur",
                    () => {
                        const pending = entry.pending;
                        if (pending !== undefined) {
                            entry.pending = undefined;
                            pending();
                        }
                    },
                    { signal: this.signal },
                );
            }
            return;
        }
        const ms = Number.parseInt(debounce, 10);
        if (Number.isNaN(ms)) {
            fn(e);
            return;
        }
        const timer = setTimeout(() => {
            this.activeTimers.delete(timer);
            entry.timer = undefined;
            fn(e);
        }, ms);
        entry.timer = timer;
        this.activeTimers.add(timer);
    }

    public clear(): void {
        for (const timer of this.activeTimers) {
            clearTimeout(timer);
        }
        this.activeTimers.clear();
    }
}

/**
 * Event handler manager using WeakMap-tracked element listeners (zero
 * `live-*-wired` DOM mutations) and single AbortSignal-backed window listeners.
 */
export class Events {
    private readonly transport: EventsTransport;
    private readonly dispatch: EventDispatch;
    private readonly signal: AbortSignal;
    private readonly isHydrating: () => boolean;
    private readonly limiter: Limiter;
    private readonly uploader: Uploader | undefined;
    // Forms whose files are being uploaded, so a second submit is ignored.
    // Forms with an ID are also tracked by it, as a patch can replace them.
    private readonly uploading = new WeakSet<HTMLFormElement>();
    private readonly uploadingIDs = new Set<string>();
    private readonly wired = new WeakMap<Element, Set<string>>();
    private readonly pendingAcks = new WeakMap<Element, Set<string>>();

    constructor(
        transport: EventsTransport,
        dispatch: EventDispatch,
        signal: AbortSignal,
        isHydrating: () => boolean = () => false,
        uploader?: Uploader,
    ) {
        this.transport = transport;
        this.dispatch = dispatch;
        this.signal = signal;
        this.isHydrating = isHydrating;
        this.limiter = new Limiter(signal);
        this.uploader = uploader;
    }

    /**
     * Attach window listeners and wire all existing live elements.
     */
    public init(): void {
        const opts = { signal: this.signal };

        for (const [eventName, attr] of [
            ["focus", "live-window-focus"],
            ["blur", "live-window-blur"],
        ] as const) {
            window.addEventListener(
                eventName,
                () => {
                    for (const el of document.querySelectorAll<HTMLElement>(`[${attr}]`)) {
                        this.sendElementEvent(el, attr, GetParams(el));
                    }
                },
                opts,
            );
        }

        for (const [eventName, attr] of [
            ["keydown", "live-window-keydown"],
            ["keyup", "live-window-keyup"],
        ] as const) {
            window.addEventListener(
                eventName,
                (e) => {
                    for (const el of document.querySelectorAll<HTMLElement>(`[${attr}]`)) {
                        this.sendKeyEvent(el, attr, e as KeyboardEvent);
                    }
                },
                opts,
            );
        }

        window.addEventListener(
            "popstate",
            () => {
                this.transport.send(
                    new LiveEvent(
                        "params",
                        GetURLParams(document.location.search),
                        LiveEvent.GetID(),
                    ),
                );
            },
            opts,
        );

        this.wireElements();
    }

    /**
     * Wire any newly added live-* elements without mounting hooks.
     * Order matters: live-click before live-patch, and wireElements before
     * hook mounted() callbacks so live-submit reads form values before hooks
     * clear inputs (as in examples/chat).
     */
    public wireElements(): void {
        const opts = { signal: this.signal };

        for (const [eventName, attr] of [
            ["click", "live-click"],
            ["contextmenu", "live-contextmenu"],
            ["mousedown", "live-mousedown"],
            ["mouseup", "live-mouseup"],
        ] as const) {
            for (const el of document.querySelectorAll<HTMLElement>(`[${attr}]`)) {
                if (this.markWired(el, attr)) {
                    continue;
                }
                el.addEventListener(
                    eventName,
                    (e) => {
                        this.dispatchElementEvent(el, attr, e);
                    },
                    opts,
                );
            }
        }

        for (const [eventName, attr] of [
            ["focus", "live-focus"],
            ["blur", "live-blur"],
        ] as const) {
            for (const el of document.querySelectorAll<HTMLElement>(`[${attr}]`)) {
                if (this.markWired(el, attr)) {
                    continue;
                }
                el.addEventListener(
                    eventName,
                    (e) => {
                        if (this.isHydrating()) {
                            return;
                        }
                        this.dispatchElementEvent(el, attr, e);
                    },
                    opts,
                );
            }
        }

        for (const [eventName, attr] of [
            ["keydown", "live-keydown"],
            ["keyup", "live-keyup"],
        ] as const) {
            for (const el of document.querySelectorAll<HTMLElement>(`[${attr}]`)) {
                if (this.markWired(el, attr)) {
                    continue;
                }
                el.addEventListener(
                    eventName,
                    (e) => {
                        this.dispatchKeyEvent(el, attr, e as KeyboardEvent);
                    },
                    opts,
                );
            }
        }

        for (const form of document.querySelectorAll<HTMLFormElement>("form[live-change]")) {
            for (const control of Array.from(form.elements)) {
                if (
                    !(
                        control instanceof HTMLInputElement ||
                        control instanceof HTMLTextAreaElement ||
                        control instanceof HTMLSelectElement
                    ) ||
                    this.markWired(control, "live-change")
                ) {
                    continue;
                }
                control.addEventListener(
                    "input",
                    (e) => {
                        const owner = control.form;
                        if (owner !== null && owner.hasAttribute("live-change")) {
                            this.dispatchChange(owner, control, e);
                        }
                    },
                    opts,
                );
            }
        }

        for (const form of document.querySelectorAll<HTMLFormElement>("form[live-submit]")) {
            if (this.markWired(form, "live-submit")) {
                continue;
            }
            form.addEventListener(
                "submit",
                (e) => {
                    e.preventDefault();
                    if (this.isUploading(form)) {
                        return;
                    }
                    const params = GetParams(form);
                    if (Forms.hasFiles(form)) {
                        this.uploadFiles(form, params);
                    } else {
                        this.sendSubmit(form, params);
                    }
                },
                opts,
            );
        }

        for (const el of document.querySelectorAll<HTMLElement>("[live-patch]")) {
            if (this.markWired(el, "live-patch")) {
                continue;
            }
            el.addEventListener(
                "click",
                (e) => {
                    e.preventDefault();
                    const fire: EventListener = () => {
                        const path = el.getAttribute("href");
                        if (path === null) {
                            return;
                        }
                        this.trackLoading(el, "live-patch");
                        if (!UpdateURLParams(path, el, this.transport)) {
                            el.dispatchEvent(new Event("ack"));
                        }
                    };
                    if (this.limiter.hasDebounce(el)) {
                        this.limiter.debounce(el, "live-patch", e, fire);
                    } else {
                        fire(e);
                    }
                },
                opts,
            );
        }
    }

    /**
     * Wire any newly inserted live elements and mount [live-hook] elements.
     */
    public rewire(): void {
        this.wireElements();
        this.dispatch.mountSubtree(document);
        // A patch may have replaced a form whose files are uploading.
        for (const id of this.uploadingIDs) {
            document.getElementById(id)?.classList.add("live-submit-loading");
        }
    }

    /**
     * Cancel pending debounce timers. Listeners are cleaned up via AbortSignal.
     */
    public destroy(): void {
        this.limiter.clear();
    }

    private markWired(el: Element, key: string): boolean {
        let keys = this.wired.get(el);
        if (keys === undefined) {
            keys = new Set();
            this.wired.set(el, keys);
        }
        if (keys.has(key)) {
            return true;
        }
        keys.add(key);
        return false;
    }

    private trackLoading(el: HTMLElement, attr: string): void {
        const cls = `${attr}-loading`;
        el.classList.add(cls);
        let attrs = this.pendingAcks.get(el);
        if (!attrs) {
            attrs = new Set();
            this.pendingAcks.set(el, attrs);
        }
        if (attrs.has(attr)) {
            return;
        }
        attrs.add(attr);
        el.addEventListener(
            "ack",
            () => {
                el.classList.remove(cls);
                this.pendingAcks.get(el)?.delete(attr);
            },
            { once: true, signal: this.signal },
        );
    }

    private sendTracked(el: HTMLElement, attr: string, ev: LiveEvent): boolean {
        this.trackLoading(el, attr);
        if (!this.transport.sendAndTrack(ev, el)) {
            el.dispatchEvent(new Event("ack"));
            return false;
        }
        return true;
    }

    private sendElementEvent(el: HTMLElement, attr: string, params: Params): void {
        const t = el.getAttribute(attr);
        if (t === null) {
            return;
        }
        this.sendTracked(el, attr, new LiveEvent(t, params, LiveEvent.GetID()));
    }

    private dispatchElementEvent(el: HTMLElement, attr: string, e: Event): void {
        const fire: EventListener = () => {
            this.sendElementEvent(el, attr, GetParams(el));
        };
        if (this.limiter.hasDebounce(el)) {
            this.limiter.debounce(el, attr, e, fire);
        } else {
            fire(e);
        }
    }

    private sendKeyEvent(el: HTMLElement, attr: string, ke: KeyboardEvent): void {
        const t = el.getAttribute(attr);
        if (t === null) {
            return;
        }
        const filter = el.getAttribute("live-key");
        if (filter !== null && ke.key !== filter) {
            return;
        }
        const params = GetParams(el);
        const keyData = {
            key: ke.key,
            altKey: ke.altKey,
            ctrlKey: ke.ctrlKey,
            shiftKey: ke.shiftKey,
            metaKey: ke.metaKey,
        };
        this.sendTracked(el, attr, new LiveEvent(t, { ...params, ...keyData }, LiveEvent.GetID()));
    }

    private dispatchKeyEvent(el: HTMLElement, attr: string, ke: KeyboardEvent): void {
        const fire: EventListener = () => {
            this.sendKeyEvent(el, attr, ke);
        };
        if (this.limiter.hasDebounce(el)) {
            this.limiter.debounce(el, attr, ke, fire);
        } else {
            fire(ke);
        }
    }

    private dispatchChange(form: HTMLFormElement, target: Element, e: Event): void {
        if (this.limiter.hasDebounce(target)) {
            this.limiter.debounce(target, "live-change", e, () => {
                this.sendChange(form);
            });
        } else {
            this.sendChange(form);
        }
    }

    private sendChange(form: HTMLFormElement): void {
        const t = form.getAttribute("live-change");
        if (t === null) {
            return;
        }
        const values = Forms.serialize(form);
        this.sendTracked(form, "live-change", new LiveEvent(t, values, LiveEvent.GetID()));
    }

    private isUploading(form: HTMLFormElement): boolean {
        return this.uploading.has(form) || (form.id !== "" && this.uploadingIDs.has(form.id));
    }

    /**
     * Upload the files of a form over the websocket, then send its submit
     * event with the values the form had when it was submitted. The submit is
     * not sent when an upload fails: the form gets a live:uploaderror event,
     * and the server renders the reason for a refused file into its uploads.
     */
    private uploadFiles(form: HTMLFormElement, params: Params): void {
        // The action and values the form had when it was submitted: a patch
        // may change the form while its files upload.
        const action = form.getAttribute("live-submit");
        const vals: Params = { ...params, ...Forms.serialize(form) };
        const files = Forms.files(form);
        const status = this.uploader?.status() ?? "unsupported";
        if (action === null) {
            return;
        }
        if (this.uploader === undefined || status !== "ready") {
            this.uploadFailed(
                form,
                new Error(
                    status === "connecting"
                        ? "connection not ready for upload"
                        : "server does not accept uploads over the websocket",
                ),
            );
            return;
        }
        const id = form.id;
        // The form in the page now: a patch may have replaced it.
        const current = (): HTMLFormElement => {
            const el = id === "" ? null : document.getElementById(id);
            return el instanceof HTMLFormElement ? el : form;
        };
        const finish = (): void => {
            this.uploading.delete(form);
            if (id !== "") {
                this.uploadingIDs.delete(id);
            }
        };
        this.uploading.add(form);
        if (id !== "") {
            this.uploadingIDs.add(id);
        }
        const uploader = this.uploader;
        form.classList.add("live-submit-loading");
        uploader
            .upload(files, this.signal)
            .then(
                (refs) => {
                    finish();
                    const target = current();
                    if (target !== form) {
                        form.classList.remove("live-submit-loading");
                    }
                    const ev = new LiveEvent(action, vals, LiveEvent.GetID());
                    ev.uploads = refs;
                    // The server refuses the submit, before acking it, when
                    // a file it was sent with is no longer staged.
                    uploader.watchSubmit(ev.id, (err) => {
                        this.uploadFailed(target, err);
                    });
                    if (!this.sendTracked(target, "live-submit", ev)) {
                        uploader.submitAcked(ev.id);
                    }
                },
                (err: unknown) => {
                    finish();
                    const target = current();
                    form.classList.remove("live-submit-loading");
                    target.classList.remove("live-submit-loading");
                    if (this.signal.aborted) {
                        return;
                    }
                    this.uploadFailed(target, err);
                },
            )
            .catch((err: unknown) => {
                console.error("file upload submit failed", err);
            });
    }

    private uploadFailed(form: HTMLFormElement, err: unknown): void {
        console.error("file upload failed", err);
        form.dispatchEvent(
            new CustomEvent(EventUploadError, {
                bubbles: true,
                detail: { error: err instanceof Error ? err.message : String(err) },
            }),
        );
    }

    private sendSubmit(form: HTMLFormElement, params: Params): void {
        this.sendSubmitValues(form, { ...params, ...Forms.serialize(form) });
    }

    private sendSubmitValues(form: HTMLFormElement, vals: Params): void {
        const t = form.getAttribute("live-submit");
        if (t === null) {
            return;
        }
        this.sendTracked(form, "live-submit", new LiveEvent(t, vals, LiveEvent.GetID()));
    }
}
