import { EventDispatch, LiveEvent } from "./event.ts";
import { Forms } from "./forms.ts";
import {
    GetParams,
    GetURLParams,
    UpdateURLParams,
    type ParamSender,
    type Params,
} from "./params.ts";

export interface EventsTransport extends ParamSender {
    url(protocol: string): string;
}

interface DebounceEntry {
    timer?: ReturnType<typeof setTimeout>;
    pending?: () => void;
    blurBound?: boolean;
}

class Limiter {
    private readonly debounceAttr = "live-debounce";
    private readonly state = new WeakMap<Element, DebounceEntry>();
    private readonly activeTimers = new Set<ReturnType<typeof setTimeout>>();
    private readonly signal: AbortSignal;

    constructor(signal: AbortSignal) {
        this.signal = signal;
    }

    public hasDebounce(element: Element): boolean {
        return element.hasAttribute(this.debounceAttr);
    }

    public debounce(element: Element, e: Event, fn: EventListener): void {
        let entry = this.state.get(element);
        if (entry === undefined) {
            entry = {};
            this.state.set(element, entry);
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
 * Root-delegated event handler manager. Attaches listeners once on document and
 * window using an AbortSignal, with zero `live-*-wired` DOM mutations.
 */
export class Events {
    private readonly transport: EventsTransport;
    private readonly dispatch: EventDispatch;
    private readonly signal: AbortSignal;
    private readonly limiter: Limiter;
    private readonly pendingAcks = new WeakMap<Element, Set<string>>();

    constructor(transport: EventsTransport, dispatch: EventDispatch, signal: AbortSignal) {
        this.transport = transport;
        this.dispatch = dispatch;
        this.signal = signal;
        this.limiter = new Limiter(signal);
    }

    /**
     * Attach all delegated DOM and window listeners.
     */
    public init(): void {
        const opts = { signal: this.signal };
        const captureOpts = { capture: true, signal: this.signal };

        document.addEventListener(
            "click",
            (e) => {
                const target = e.target instanceof Element ? e.target : null;
                if (!target) {
                    return;
                }
                const patchEl = target.closest<HTMLElement>("[live-patch]");
                if (patchEl) {
                    e.preventDefault();
                    const path = patchEl.getAttribute("href");
                    if (path !== null) {
                        this.trackLoading(patchEl, "live-patch");
                        UpdateURLParams(path, patchEl, this.transport);
                    }
                }
                const clickEl = target.closest<HTMLElement>("[live-click]");
                if (clickEl) {
                    this.dispatchElementEvent(clickEl, "live-click", e);
                }
            },
            opts,
        );

        for (const [eventName, attr] of [
            ["contextmenu", "live-contextmenu"],
            ["mousedown", "live-mousedown"],
            ["mouseup", "live-mouseup"],
        ] as const) {
            document.addEventListener(
                eventName,
                (e) => {
                    const target = e.target instanceof Element ? e.target : null;
                    const el = target?.closest<HTMLElement>(`[${attr}]`);
                    if (el) {
                        this.dispatchElementEvent(el, attr, e);
                    }
                },
                opts,
            );
        }

        for (const [eventName, attr] of [
            ["keydown", "live-keydown"],
            ["keyup", "live-keyup"],
        ] as const) {
            document.addEventListener(
                eventName,
                (e) => {
                    const target = e.target instanceof Element ? e.target : null;
                    const el = target?.closest<HTMLElement>(`[${attr}]`);
                    if (el) {
                        this.dispatchKeyEvent(el, attr, e as KeyboardEvent);
                    }
                },
                opts,
            );
        }

        document.addEventListener(
            "input",
            (e) => {
                const target = e.target;
                if (!(
                    target instanceof HTMLInputElement ||
                    target instanceof HTMLTextAreaElement ||
                    target instanceof HTMLSelectElement
                )) {
                    return;
                }
                const formAttr = target.getAttribute("form");
                const owner =
                    target.form ??
                    (formAttr ? document.getElementById(formAttr) : null) ??
                    target.closest("form");
                if (!(owner instanceof HTMLFormElement) || !owner.hasAttribute("live-change")) {
                    return;
                }
                if (this.limiter.hasDebounce(target)) {
                    this.limiter.debounce(target, e, () => {
                        this.sendChange(owner);
                    });
                } else {
                    this.sendChange(owner);
                }
            },
            opts,
        );

        // focus/blur do not bubble, so listen in capture phase.
        for (const [eventName, attr] of [
            ["focus", "live-focus"],
            ["blur", "live-blur"],
        ] as const) {
            document.addEventListener(
                eventName,
                (e) => {
                    const target = e.target;
                    if (target instanceof HTMLElement && target.hasAttribute(attr)) {
                        this.dispatchElementEvent(target, attr, e);
                    }
                },
                captureOpts,
            );
        }

        // Capture phase ensures submit reads form values before target-phase
        // hooks clear inputs (as in examples/chat).
        document.addEventListener(
            "submit",
            (e) => {
                const form = e.target;
                if (!(form instanceof HTMLFormElement) || !form.hasAttribute("live-submit")) {
                    return;
                }
                e.preventDefault();
                const params = GetParams(form);
                if (Forms.hasFiles(form)) {
                    form.classList.add("live-submit-loading");
                    void fetch(this.transport.url(window.location.protocol), {
                        method: "POST",
                        body: new FormData(form),
                        signal: this.signal,
                    })
                        .then((res) => {
                            if (!res.ok) {
                                form.classList.remove("live-submit-loading");
                                console.error("file upload failed", res.status, res.statusText);
                                return;
                            }
                            this.sendSubmit(form, params);
                        })
                        .catch((err) => {
                            form.classList.remove("live-submit-loading");
                            if (this.signal.aborted) {
                                return;
                            }
                            console.error("file upload failed", err);
                        });
                } else {
                    this.sendSubmit(form, params);
                }
            },
            captureOpts,
        );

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
    }

    /**
     * Mount any newly inserted [live-hook] elements after DOM patches.
     */
    public rewire(): void {
        this.dispatch.mountSubtree(document);
    }

    /**
     * Cancel pending debounce timers. Listeners are cleaned up via AbortSignal.
     */
    public destroy(): void {
        this.limiter.clear();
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

    private sendElementEvent(el: HTMLElement, attr: string, params: Params): void {
        const t = el.getAttribute(attr);
        if (t === null) {
            return;
        }
        this.trackLoading(el, attr);
        this.transport.sendAndTrack(new LiveEvent(t, params, LiveEvent.GetID()), el);
    }

    private dispatchElementEvent(el: HTMLElement, attr: string, e: Event): void {
        const fire: EventListener = () => {
            this.sendElementEvent(el, attr, GetParams(el));
        };
        if (this.limiter.hasDebounce(el)) {
            this.limiter.debounce(el, e, fire);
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
        this.trackLoading(el, attr);
        this.transport.sendAndTrack(
            new LiveEvent(t, { ...params, ...keyData }, LiveEvent.GetID()),
            el,
        );
    }

    private dispatchKeyEvent(el: HTMLElement, attr: string, ke: KeyboardEvent): void {
        const fire: EventListener = () => {
            this.sendKeyEvent(el, attr, ke);
        };
        if (this.limiter.hasDebounce(el)) {
            this.limiter.debounce(el, ke, fire);
        } else {
            fire(ke);
        }
    }

    private sendChange(form: HTMLFormElement): void {
        const t = form.getAttribute("live-change");
        if (t === null) {
            return;
        }
        const values = Forms.serialize(form);
        this.trackLoading(form, "live-change");
        this.transport.sendAndTrack(new LiveEvent(t, values, LiveEvent.GetID()), form);
    }

    private sendSubmit(form: HTMLFormElement, params: Params): void {
        const t = form.getAttribute("live-submit");
        if (t === null) {
            return;
        }
        const vals: Params = {
            ...params,
            ...Forms.serialize(form),
        };
        this.trackLoading(form, "live-submit");
        this.transport.sendAndTrack(new LiveEvent(t, vals, LiveEvent.GetID()), form);
    }
}
