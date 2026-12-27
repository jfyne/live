import assert from "node:assert/strict";
import { after, beforeEach, test } from "node:test";
import { EventDispatch, LiveEvent } from "./event.ts";
import { Events, type EventsTransport } from "./events.ts";
import { Live } from "./live.ts";
import { setupDOM, teardownDOM } from "./test-dom.ts";

beforeEach(() => {
    setupDOM("http://localhost/");
});

after(teardownDOM);

function makeTransport(): {
    transport: EventsTransport;
    sent: LiveEvent[];
    tracked: Array<{ ev: LiveEvent; el: HTMLElement }>;
} {
    const sent: LiveEvent[] = [];
    const tracked: Array<{ ev: LiveEvent; el: HTMLElement }> = [];
    const transport: EventsTransport = {
        send: (ev) => sent.push(ev),
        sendAndTrack: (ev, el) => tracked.push({ ev, el }),
        url: (protocol) => `${protocol}//localhost/upload`,
    };
    return { transport, sent, tracked };
}

class MockWebSocket {
    static instances: MockWebSocket[] = [];
    public sent: string[] = [];
    private listeners = new Map<string, Array<(ev: unknown) => void>>();

    constructor(_url: string) {
        MockWebSocket.instances.push(this);
    }

    addEventListener(typ: string, fn: (ev: unknown) => void): void {
        const list = this.listeners.get(typ) ?? [];
        list.push(fn);
        this.listeners.set(typ, list);
    }

    send(data: string): void {
        this.sent.push(data);
    }

    close(): void {}

    emit(typ: string, ev: unknown): void {
        for (const fn of this.listeners.get(typ) ?? []) {
            fn(ev);
        }
    }
}

test("Live.init skips non-live pages, initializes live pages, and destroy tears down cleanly", (t) => {
    const prevWS = (globalThis as Record<string, unknown>).WebSocket;
    MockWebSocket.instances = [];
    (globalThis as Record<string, unknown>).WebSocket = MockWebSocket;
    t.after(() => {
        (globalThis as Record<string, unknown>).WebSocket = prevWS;
    });

    const destroyed: string[] = [];
    const live = new Live({
        h: {
            destroyed: () => destroyed.push("h"),
        },
    });

    live.init();
    assert.equal(MockWebSocket.instances.length, 0);

    document.body.setAttribute("live-rendered", "");
    document.body.innerHTML = `<div live-hook="h"></div><button id="b" live-click="go"></button>`;
    live.init();
    assert.equal(MockWebSocket.instances.length, 1);

    const ws = MockWebSocket.instances[0];
    ws.emit("open", {});
    live.send("custom", { n: 1 }, 5);
    assert.equal(ws.sent.length, 1);
    assert.deepEqual(JSON.parse(ws.sent[0]), { t: "custom", i: 5, d: { n: 1 } });

    live.destroy();
    assert.deepEqual(destroyed, ["h"]);

    // After destroy, clicking must not send anything.
    document.getElementById("b")!.click();
    assert.equal(ws.sent.length, 1);
});

test("root delegation handles nested click targets, zero *-wired attrs, dynamic live-value-*, keys, patch, and popstate", () => {
    const { transport, sent, tracked } = makeTransport();
    const abort = new AbortController();
    let mountedCount = 0;
    const dispatch = new EventDispatch({
        h1: { mounted: () => mountedCount++ },
    });
    const events = new Events(transport, dispatch, abort.signal);

    document.body.innerHTML = `
        <button id="btn" live-click="inc" live-value-n="1"><span id="inner">+</span></button>
        <input id="key" live-keydown="kd" live-key="Enter" live-value-k="v" />
        <div id="wkey" live-window-keyup="wk" live-key="ArrowUp"></div>
        <div id="hk" live-hook="h1"></div>
        <a id="p" live-patch href="/?page=2">next</a>
        <a id="pnull" live-patch>no href</a>
    `;

    events.init();
    events.rewire();
    events.rewire();

    assert.equal(mountedCount, 1);
    // Zero live-*-wired attributes should ever be added to the DOM.
    for (const el of document.querySelectorAll("*")) {
        for (const name of el.getAttributeNames()) {
            assert.equal(name.endsWith("-wired"), false, `unexpected wired attr ${name}`);
        }
    }

    // Clicking nested child inside button resolves [live-click] ancestor.
    const btn = document.getElementById("btn")!;
    btn.setAttribute("live-value-n", "9");
    document.getElementById("inner")!.click();
    assert.equal(btn.classList.contains("live-click-loading"), true);
    assert.equal(tracked.length, 1);
    assert.equal(tracked[0].ev.typ, "inc");
    assert.deepEqual(tracked[0].ev.data, { n: "9" });
    assert.equal(tracked[0].el, btn);
    btn.dispatchEvent(new Event("ack"));
    assert.equal(btn.classList.contains("live-click-loading"), false);

    // Key filter ignores non-matching keys and sends matching key data.
    tracked.length = 0;
    const keyEl = document.getElementById("key")!;
    keyEl.dispatchEvent(new KeyboardEvent("keydown", { key: "a", bubbles: true }));
    assert.equal(tracked.length, 0);
    keyEl.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Enter", shiftKey: true, bubbles: true }),
    );
    assert.equal(tracked.length, 1);
    assert.equal(tracked[0].ev.typ, "kd");
    assert.deepEqual((tracked[0].ev.data as Record<string, unknown>).k, "v");
    assert.equal((tracked[0].ev.data as Record<string, unknown>).key, "Enter");
    assert.equal((tracked[0].ev.data as Record<string, unknown>).shiftKey, true);

    // Window handler fires while connected and stops immediately once detached.
    tracked.length = 0;
    const wkey = document.getElementById("wkey")!;
    window.dispatchEvent(new KeyboardEvent("keyup", { key: "ArrowUp" }));
    assert.equal(wkey.classList.contains("live-window-keyup-loading"), true);
    assert.equal(tracked.length, 1);
    wkey.dispatchEvent(new Event("ack"));
    assert.equal(wkey.classList.contains("live-window-keyup-loading"), false);

    wkey.remove();
    tracked.length = 0;
    window.dispatchEvent(new KeyboardEvent("keyup", { key: "ArrowUp" }));
    assert.equal(tracked.length, 0);

    // Patch link updates URL and ignores missing href.
    (document.getElementById("p") as HTMLAnchorElement).click();
    assert.equal(window.location.search, "?page=2");
    tracked.length = 0;
    (document.getElementById("pnull") as HTMLAnchorElement).click();
    assert.equal(tracked.length, 0);

    // Popstate sends params event.
    window.dispatchEvent(new PopStateEvent("popstate"));
    assert.equal(sent.length, 1);
    assert.equal(sent[0].typ, "params");
    assert.deepEqual(sent[0].data, { page: "2" });

    events.destroy();
    abort.abort();
});

test("live-debounce keeps per-element timers independent, fires blur once, and destroy cancels timers", (t) => {
    t.mock.timers.enable({ apis: ["setTimeout"] });
    const { transport, tracked } = makeTransport();
    const abort = new AbortController();
    const events = new Events(transport, new EventDispatch(), abort.signal);

    document.body.innerHTML = `
        <button id="d1" live-click="a" live-debounce="50"></button>
        <button id="d2" live-click="b" live-debounce="50"></button>
        <button id="db" live-click="c" live-debounce="blur"></button>
        <button id="di" live-click="d" live-debounce="notanumber"></button>
    `;
    events.init();

    document.getElementById("d1")!.click();
    document.getElementById("d2")!.click();
    t.mock.timers.tick(60);
    assert.deepEqual(tracked.map((x) => x.ev.typ).sort(), ["a", "b"]);

    // Multiple clicks before blur register one listener and fire once.
    tracked.length = 0;
    const db = document.getElementById("db")!;
    db.click();
    db.click();
    assert.equal(tracked.length, 0);
    db.dispatchEvent(new Event("blur"));
    assert.equal(tracked.length, 1);
    assert.equal(tracked[0].ev.typ, "c");
    db.dispatchEvent(new Event("blur"));
    assert.equal(tracked.length, 1);

    // Invalid debounce string fires immediately.
    tracked.length = 0;
    document.getElementById("di")!.click();
    assert.equal(tracked.length, 1);

    // Pending debounce timer is cancelled on destroy().
    tracked.length = 0;
    document.getElementById("d1")!.click();
    events.destroy();
    abort.abort();
    t.mock.timers.tick(100);
    assert.equal(tracked.length, 0);
});

test("live-change handles internal inputs, external form attr, and debounce", (t) => {
    t.mock.timers.enable({ apis: ["setTimeout"] });
    const { transport, tracked } = makeTransport();
    const abort = new AbortController();
    const events = new Events(transport, new EventDispatch(), abort.signal);

    document.body.innerHTML = `
        <form id="f1" live-change="val">
            <input name="a" value="1" />
            <input id="deb" name="b" live-debounce="20" value="2" />
        </form>
        <input id="ext" form="f1" name="c" value="3" />
    `;
    events.init();

    const f1 = document.getElementById("f1")!;
    document.getElementById("ext")!.dispatchEvent(new Event("input", { bubbles: true }));
    assert.equal(tracked.length, 1);
    assert.equal(tracked[0].ev.typ, "val");
    assert.deepEqual(tracked[0].ev.data, { a: "1", b: "2", c: "3" });
    assert.equal(f1.classList.contains("live-change-loading"), true);
    f1.dispatchEvent(new Event("ack"));
    assert.equal(f1.classList.contains("live-change-loading"), false);

    tracked.length = 0;
    document.getElementById("deb")!.dispatchEvent(new Event("input", { bubbles: true }));
    assert.equal(tracked.length, 0);
    t.mock.timers.tick(25);
    assert.equal(tracked.length, 1);

    events.destroy();
    abort.abort();
});

test("live-submit runs in capture phase before hook clears input and uploads files via fetch with loading state", async (t) => {
    const errSpy = t.mock.method(console, "error", () => {});
    const { transport, tracked } = makeTransport();
    const abort = new AbortController();
    const dispatch = new EventDispatch();
    const events = new Events(transport, dispatch, abort.signal);

    document.body.innerHTML = `
        <form id="sform" live-submit="save" live-value-extra="1">
            <input id="msg" name="title" value="hello" />
        </form>
    `;
    events.init();

    // Simulate chat example hook clearing input in bubble-phase submit listener.
    const form = document.getElementById("sform") as HTMLFormElement;
    const msg = document.getElementById("msg") as HTMLInputElement;
    form.addEventListener("submit", () => {
        msg.value = "";
    });
    form.dispatchEvent(new Event("submit", { cancelable: true, bubbles: true }));
    assert.equal(tracked.length, 1);
    assert.equal(tracked[0].ev.typ, "save");
    assert.deepEqual(tracked[0].ev.data, { extra: "1", title: "hello" });
    assert.equal(msg.value, "");
    form.dispatchEvent(new Event("ack"));

    // File upload success via fetch sets loading class immediately and sends event after resolve.
    tracked.length = 0;
    const origFetch = globalThis.fetch;
    const origFD = globalThis.FormData;
    let resolveFetch!: (res: Response) => void;
    const file = new File(["data"], "pic.png", { type: "image/png" });
    (globalThis as Record<string, unknown>).FormData = class {
        forEach(cb: (v: FormDataEntryValue, k: string) => void): void {
            cb(file, "photos");
        }
        *values(): IterableIterator<FormDataEntryValue> {
            yield file;
        }
    };
    const fetchMock = t.mock.fn(
        () =>
            new Promise<Response>((resolve) => {
                resolveFetch = resolve;
            }),
    );
    (globalThis as Record<string, unknown>).fetch = fetchMock;

    try {
        form.dispatchEvent(new Event("submit", { cancelable: true, bubbles: true }));
        assert.equal(fetchMock.mock.calls.length, 1);
        assert.equal(form.classList.contains("live-submit-loading"), true);
        assert.equal(tracked.length, 0);
        resolveFetch({ ok: true, status: 200, statusText: "OK" } as Response);
        await new Promise((r) => setTimeout(r, 0));
        assert.equal(tracked.length, 1);

        // Non-OK fetch clears loading class and logs without sending submit event.
        tracked.length = 0;
        form.dispatchEvent(new Event("ack"));
        form.dispatchEvent(new Event("submit", { cancelable: true, bubbles: true }));
        resolveFetch({ ok: false, status: 500, statusText: "Boom" } as Response);
        await new Promise((r) => setTimeout(r, 0));
        assert.equal(tracked.length, 0);
        assert.equal(form.classList.contains("live-submit-loading"), false);
        const uploadErrs = errSpy.mock.calls.filter((c) => c.arguments[0] === "file upload failed");
        assert.equal(uploadErrs.length, 1);
        assert.equal(uploadErrs[0].arguments[1], 500);
    } finally {
        globalThis.fetch = origFetch;
        globalThis.FormData = origFD;
    }

    events.destroy();
    abort.abort();
});
