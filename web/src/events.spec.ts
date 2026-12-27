import assert from "node:assert/strict";
import { after, beforeEach, test } from "node:test";
import { EventDispatch, LiveEvent } from "./event.ts";
import { Events, type EventsTransport } from "./events.ts";
import { Live } from "./live.ts";
import type { Uploader } from "./upload.ts";
import { setupDOM, teardownDOM } from "./test-dom.ts";

beforeEach(() => {
    setupDOM("http://localhost/");
});

after(teardownDOM);

function makeTransport(connected = true): {
    transport: EventsTransport;
    sent: LiveEvent[];
    tracked: Array<{ ev: LiveEvent; el: HTMLElement }>;
} {
    const sent: LiveEvent[] = [];
    const tracked: Array<{ ev: LiveEvent; el: HTMLElement }> = [];
    const transport: EventsTransport = {
        send: (ev) => sent.push(ev),
        sendAndTrack: (ev, el) => {
            if (!connected) {
                return false;
            }
            tracked.push({ ev, el });
            return true;
        },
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

test("element wiring handles nested click targets, zero *-wired attrs, dynamic live-value-*, keys, patch, and popstate", () => {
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

test("live-submit runs before hook clears input", () => {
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

    // Simulate chat example hook clearing input in bubble-phase submit listener registered after wireElements.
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

    events.destroy();
    abort.abort();
});

test("debounce keys by (element, attribute), nested live-* bubble properly, stopPropagation ancestors do not block, and live-click precedes live-patch", (t) => {
    t.mock.timers.enable({ apis: ["setTimeout"] });
    const { transport, tracked } = makeTransport();
    const abort = new AbortController();
    const events = new Events(transport, new EventDispatch(), abort.signal);

    document.body.innerHTML = `
        <form id="df" live-change="chg">
            <input id="dk" name="q" live-keydown="down" live-keyup="up" live-debounce="50" />
        </form>
        <div id="outer" live-click="outer"><button id="inner" live-click="inner">x</button></div>
        <div id="kouter" live-keydown="close" live-key="Escape">
            <input id="kinner" live-keydown="save" live-key="Enter" />
        </div>
        <div id="sp"><button id="spbtn" live-click="inside">x</button></div>
        <a id="pc" href="?p=2" live-patch live-click="clk">x</a>
    `;
    document.getElementById("sp")!.addEventListener("click", (e) => e.stopPropagation());
    events.init();

    // Debounce state is independent per attribute on the same element.
    const dk = document.getElementById("dk")!;
    dk.dispatchEvent(new KeyboardEvent("keydown", { key: "a", bubbles: true }));
    dk.dispatchEvent(new KeyboardEvent("keyup", { key: "a", bubbles: true }));
    dk.dispatchEvent(new Event("input", { bubbles: true }));
    t.mock.timers.tick(60);
    assert.deepEqual(tracked.map((x) => x.ev.typ).sort(), ["chg", "down", "up"]);

    // Nested live-click fires inner then outer.
    tracked.length = 0;
    document.getElementById("inner")!.click();
    assert.deepEqual(
        tracked.map((x) => x.ev.typ),
        ["inner", "outer"],
    );

    // Non-matching live-key bubbles to ancestor live-keydown.
    tracked.length = 0;
    document
        .getElementById("kinner")!
        .dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    assert.deepEqual(
        tracked.map((x) => x.ev.typ),
        ["close"],
    );

    // Ancestor stopPropagation does not block inner live-click.
    tracked.length = 0;
    document.getElementById("spbtn")!.click();
    assert.deepEqual(
        tracked.map((x) => x.ev.typ),
        ["inside"],
    );

    // Child stopPropagation still stops outer live-click.
    tracked.length = 0;
    const inner = document.getElementById("inner")!;
    inner.addEventListener("click", (e) => e.stopPropagation());
    inner.click();
    assert.deepEqual(
        tracked.map((x) => x.ev.typ),
        ["inner"],
    );

    // live-click fires before live-patch on the same element.
    tracked.length = 0;
    (document.getElementById("pc") as HTMLAnchorElement).click();
    assert.deepEqual(
        tracked.map((x) => x.ev.typ),
        ["clk", "params"],
    );

    events.destroy();
    abort.abort();
});

test("suppresses focus/blur while hydrating and clears loading class when offline", () => {
    let hydrating = true;
    const { transport, tracked } = makeTransport(true);
    const abort = new AbortController();
    const events = new Events(transport, new EventDispatch(), abort.signal, () => hydrating);
    document.body.innerHTML = `<input id="f" live-focus="foc" live-blur="blr" />`;
    events.init();

    const input = document.getElementById("f")!;
    input.dispatchEvent(new Event("focus"));
    input.dispatchEvent(new Event("blur"));
    assert.equal(tracked.length, 0);

    hydrating = false;
    input.dispatchEvent(new Event("focus"));
    assert.equal(tracked.length, 1);
    assert.equal(tracked[0].ev.typ, "foc");
    events.destroy();
    abort.abort();

    // Offline click clears loading class immediately when sendAndTrack returns false.
    const offline = makeTransport(false);
    const abort2 = new AbortController();
    const events2 = new Events(offline.transport, new EventDispatch(), abort2.signal);
    document.body.innerHTML = `
        <button id="b" live-click="x">x</button>
        <a id="p" href="?x=1" live-patch>p</a>
    `;
    events2.init();
    const btn = document.getElementById("b")!;
    btn.click();
    assert.equal(btn.classList.contains("live-click-loading"), false);
    const patchEl = document.getElementById("p")!;
    patchEl.click();
    assert.equal(patchEl.classList.contains("live-patch-loading"), false);
    events2.destroy();
    abort2.abort();
});

test("live-change fires even when an ancestor wrapper stops input propagation", () => {
    const { transport, tracked } = makeTransport();
    const abort = new AbortController();
    const events = new Events(transport, new EventDispatch(), abort.signal);

    document.body.innerHTML = `
        <form id="f" live-change="chg">
            <span id="w"><input id="i" name="q" value="hi" /></span>
        </form>
    `;
    document.getElementById("w")!.addEventListener("input", (e) => e.stopPropagation());
    events.init();

    document.getElementById("i")!.dispatchEvent(new Event("input", { bubbles: true }));
    assert.equal(tracked.length, 1);
    assert.equal(tracked[0].ev.typ, "chg");
    assert.deepEqual(tracked[0].ev.data, { q: "hi" });

    events.destroy();
    abort.abort();
});

// fakeFormData makes every form hold the given entries, as happy-dom cannot
// select files in an input.
function fakeFormData(
    t: { after(fn: () => void): void },
    entries: Array<[string, FormDataEntryValue]>,
): void {
    const origFD = globalThis.FormData;
    (globalThis as Record<string, unknown>).FormData = class {
        forEach(cb: (v: FormDataEntryValue, k: string) => void): void {
            for (const [k, v] of entries) {
                cb(v, k);
            }
        }
        *values(): IterableIterator<FormDataEntryValue> {
            for (const [, v] of entries) {
                yield v;
            }
        }
    };
    t.after(() => {
        globalThis.FormData = origFD;
    });
}

async function flush(): Promise<void> {
    for (let i = 0; i < 20; i++) {
        await new Promise((r) => setTimeout(r, 0));
    }
}

function mockUploader(status: string): {
    uploader: Uploader;
    calls: Array<Array<{ field: string; file: File }>>;
    settle: { resolve: (refs?: number[]) => void; reject: (err: Error) => void };
    watched: Map<number, (err: Error) => void>;
} {
    const calls: Array<Array<{ field: string; file: File }>> = [];
    const watched = new Map<number, (err: Error) => void>();
    const out = {
        calls,
        watched,
        settle: {
            resolve: (_refs?: number[]) => {},
            reject: (_err: Error) => {},
        },
        uploader: undefined as unknown as Uploader,
    };
    out.uploader = {
        status: () => status,
        upload: (files: Array<{ field: string; file: File }>, signal?: AbortSignal) => {
            assert.ok(signal instanceof AbortSignal);
            calls.push(files);
            return new Promise<number[]>((resolve, reject) => {
                out.settle = { resolve: (refs) => resolve(refs ?? [1]), reject };
            });
        },
        watchSubmit: (id: number, onRefused: (err: Error) => void) => {
            watched.set(id, onRefused);
        },
        submitAcked: (id: number) => {
            watched.delete(id);
        },
    } as unknown as Uploader;
    return out;
}

test("live-submit uploads files before sending submit with the values from submit time, and ignores a second submit", async (t) => {
    const errSpy = t.mock.method(console, "error", () => {});
    const { transport, tracked } = makeTransport();
    const abort = new AbortController();
    t.after(() => abort.abort());
    const file = new File(["data"], "pic.png", { type: "image/png" });
    const m = mockUploader("ready");
    const fetchMock = t.mock.fn();
    const origFetch = globalThis.fetch;
    (globalThis as Record<string, unknown>).fetch = fetchMock;
    t.after(() => {
        globalThis.fetch = origFetch;
    });
    const entries: Array<[string, FormDataEntryValue]> = [
        ["title", "hello"],
        ["photos", file],
    ];
    fakeFormData(t, entries);
    const events = new Events(
        transport,
        new EventDispatch(),
        abort.signal,
        () => false,
        m.uploader,
    );
    t.after(() => events.destroy());
    document.body.innerHTML = `<form id="f" live-submit="save"><input name="title"><input type="file" name="photos"></form>`;
    events.init();
    const form = document.getElementById("f") as HTMLFormElement;

    form.dispatchEvent(new Event("submit", { cancelable: true, bubbles: true }));
    assert.equal(m.calls.length, 1);
    assert.deepEqual(m.calls[0], [{ field: "photos", file }]);
    assert.equal(form.classList.contains("live-submit-loading"), true);
    assert.equal(tracked.length, 0);
    // A hook clears the form after submit; the values sent are those of submit time.
    entries[0] = ["title", ""];

    // A second submit while the files upload is ignored.
    form.dispatchEvent(new Event("submit", { cancelable: true, bubbles: true }));
    assert.equal(m.calls.length, 1);

    m.settle.resolve();
    await flush();
    assert.equal(tracked.length, 1);
    assert.equal(tracked[0].ev.typ, "save");
    assert.equal((tracked[0].ev.data as { title: string }).title, "hello");
    assert.equal(fetchMock.mock.calls.length, 0);
    form.dispatchEvent(new Event("ack"));
    assert.equal(form.classList.contains("live-submit-loading"), false);

    // A failed upload clears the loading class, sends no submit and tells the page.
    tracked.length = 0;
    const failures: string[] = [];
    document.addEventListener("live:uploaderror", (e) => {
        failures.push((e as CustomEvent<{ error: string }>).detail.error);
    });
    form.dispatchEvent(new Event("submit", { cancelable: true, bubbles: true }));
    assert.equal(m.calls.length, 2);
    m.settle.reject(new Error("upload not accepted"));
    await flush();
    assert.equal(tracked.length, 0);
    assert.equal(form.classList.contains("live-submit-loading"), false);
    assert.deepEqual(failures, ["upload not accepted"]);
    assert.equal(
        errSpy.mock.calls.filter((c) => c.arguments[0] === "file upload failed").length,
        1,
    );

    // It can be submitted again afterwards.
    form.dispatchEvent(new Event("submit", { cancelable: true, bubbles: true }));
    assert.equal(m.calls.length, 3);
});

test("a form replaced by a patch while its files upload stays guarded and gets the submit it was submitted with", async (t) => {
    const { transport, tracked } = makeTransport();
    const abort = new AbortController();
    t.after(() => abort.abort());
    const file = new File(["data"], "pic.png", { type: "image/png" });
    const m = mockUploader("ready");
    fakeFormData(t, [["photos", file]]);
    const events = new Events(
        transport,
        new EventDispatch(),
        abort.signal,
        () => false,
        m.uploader,
    );
    t.after(() => events.destroy());
    document.body.innerHTML = `<form id="f" live-submit="save"><input type="file" name="photos"></form>`;
    events.init();
    const old = document.getElementById("f") as HTMLFormElement;
    old.dispatchEvent(new Event("submit", { cancelable: true, bubbles: true }));
    assert.equal(m.calls.length, 1);

    // A render replaces the form, with another action.
    document.body.innerHTML = `<form id="f" live-submit="publish"><input type="file" name="photos"></form>`;
    events.rewire();
    const replaced = document.getElementById("f") as HTMLFormElement;
    assert.notEqual(replaced, old);
    assert.equal(replaced.classList.contains("live-submit-loading"), true);
    replaced.dispatchEvent(new Event("submit", { cancelable: true, bubbles: true }));
    assert.equal(m.calls.length, 1);
    assert.equal(tracked.length, 0);

    m.settle.resolve([7, 8]);
    await flush();
    assert.equal(tracked.length, 1);
    assert.equal(tracked[0].el, replaced);
    assert.equal(tracked[0].ev.typ, "save");
    assert.deepEqual(tracked[0].ev.uploads, [7, 8]);
    assert.ok(m.watched.has(tracked[0].ev.id));
    assert.equal(old.classList.contains("live-submit-loading"), false);
    replaced.dispatchEvent(new Event("ack"));
    assert.equal(replaced.classList.contains("live-submit-loading"), false);

    // A form whose live-submit binding is gone by then still gets the
    // submit it was submitted with, and its loading state clears on the ack.
    tracked.length = 0;
    replaced.dispatchEvent(new Event("submit", { cancelable: true, bubbles: true }));
    document.body.innerHTML = `<form id="f"><input type="file" name="photos"></form>`;
    events.rewire();
    const unbound = document.getElementById("f") as HTMLFormElement;
    m.settle.resolve([9]);
    await flush();
    assert.equal(tracked.length, 1);
    assert.equal(tracked[0].ev.typ, "publish");
    assert.equal(tracked[0].el, unbound);
    unbound.dispatchEvent(new Event("ack"));
    assert.equal(unbound.classList.contains("live-submit-loading"), false);
});

test("live-submit does not send files when the server cannot take them yet or at all", (t) => {
    const errSpy = t.mock.method(console, "error", () => {});
    const { transport, tracked } = makeTransport();
    const file = new File(["data"], "pic.png", { type: "image/png" });
    const fetchMock = t.mock.fn();
    const origFetch = globalThis.fetch;
    (globalThis as Record<string, unknown>).fetch = fetchMock;
    t.after(() => {
        globalThis.fetch = origFetch;
    });
    fakeFormData(t, [["photos", file]]);
    document.body.innerHTML = `<form id="f" live-submit="save"><input type="file" name="photos"></form>`;
    const failures: string[] = [];
    document.addEventListener("live:uploaderror", (e) => {
        failures.push((e as CustomEvent<{ error: string }>).detail.error);
    });
    const unsupported = mockUploader("unsupported");
    const connecting = mockUploader("connecting");
    for (const uploader of [unsupported.uploader, connecting.uploader, undefined]) {
        const abort = new AbortController();
        const events = new Events(
            transport,
            new EventDispatch(),
            abort.signal,
            () => false,
            uploader,
        );
        events.init();
        const form = document.getElementById("f") as HTMLFormElement;
        form.dispatchEvent(new Event("submit", { cancelable: true, bubbles: true }));
        assert.equal(form.classList.contains("live-submit-loading"), false);
        events.destroy();
        abort.abort();
    }
    assert.equal(unsupported.calls.length + connecting.calls.length, 0);
    assert.equal(fetchMock.mock.calls.length, 0);
    assert.equal(tracked.length, 0);
    assert.deepEqual(failures, [
        "server does not accept uploads over the websocket",
        "connection not ready for upload",
        "server does not accept uploads over the websocket",
    ]);
    assert.equal(
        errSpy.mock.calls.filter((c) => c.arguments[0] === "file upload failed").length,
        3,
    );
});

test("Live uploads a form's files over its websocket, then submits; a lost connection clears the form", async (t) => {
    t.mock.method(console, "error", () => {});
    t.mock.method(console, "warn", () => {});
    t.mock.method(console, "debug", () => {});
    const prevWS = (globalThis as Record<string, unknown>).WebSocket;
    MockWebSocket.instances = [];
    (globalThis as Record<string, unknown>).WebSocket = MockWebSocket;
    t.after(() => {
        (globalThis as Record<string, unknown>).WebSocket = prevWS;
    });
    const file = new File(["data"], "pic.png", { type: "image/png" });
    fakeFormData(t, [
        ["title", "hi"],
        ["photos", file],
    ]);
    document.body.setAttribute("live-rendered", "");
    document.body.innerHTML = `<form id="f" live-submit="save"><input name="title"><input type="file" name="photos"></form>`;
    const live = new Live();
    live.init();
    t.after(() => live.destroy());
    const ws = MockWebSocket.instances[0];
    const message = (typ: string, data: unknown): void => {
        ws.emit("message", { data: new LiveEvent(typ, data).serialize() });
    };
    ws.emit("open", {});
    message("connect", { id: "x", uploads: { chunk: 1024 } });

    const form = document.getElementById("f") as HTMLFormElement;
    form.dispatchEvent(new Event("submit", { cancelable: true, bubbles: true }));
    const start = JSON.parse(ws.sent[ws.sent.length - 1]) as {
        t: string;
        d: { op: string; files: Array<{ ref: number; field: string }> };
    };
    assert.equal(start.t, "live:upload");
    assert.equal(start.d.op, "start");
    const ref = start.d.files[0].ref;
    await flush();
    const frame = ws.sent[ws.sent.length - 1] as unknown as Uint8Array;
    assert.ok(frame instanceof Uint8Array);
    assert.equal(new DataView(frame.buffer, frame.byteOffset).getUint32(0), ref);
    assert.equal(new TextDecoder().decode(frame.slice(4)), "data");

    message("live:upload", { ref, bytes: 4, done: true });
    await flush();
    const submit = JSON.parse(ws.sent[ws.sent.length - 1]) as {
        t: string;
        i: number;
        d: { title: string };
        u: number[];
    };
    assert.equal(submit.t, "save");
    assert.equal(submit.d.title, "hi");
    assert.deepEqual(submit.u, [ref]);
    ws.emit("message", { data: JSON.stringify({ t: "ack", i: submit.i }) });
    assert.equal(form.classList.contains("live-submit-loading"), false);

    // The server refuses a submit whose file it no longer holds, then acks
    // it: the form is told, and its loading state clears.
    const failures: string[] = [];
    form.addEventListener("live:uploaderror", (e) => {
        failures.push((e as CustomEvent<{ error: string }>).detail.error);
    });
    form.dispatchEvent(new Event("submit", { cancelable: true, bubbles: true }));
    const start2 = JSON.parse(ws.sent[ws.sent.length - 1]) as {
        d: { files: Array<{ ref: number }> };
    };
    await flush();
    message("live:upload", { ref: start2.d.files[0].ref, bytes: 4, done: true });
    await flush();
    const submit2 = JSON.parse(ws.sent[ws.sent.length - 1]) as { t: string; i: number };
    assert.equal(submit2.t, "save");
    message("live:upload", { submit: submit2.i, error: "pic.png: upload cancelled" });
    ws.emit("message", { data: JSON.stringify({ t: "ack", i: submit2.i }) });
    assert.deepEqual(failures, ["pic.png: upload cancelled"]);
    assert.equal(form.classList.contains("live-submit-loading"), false);

    // A lost connection fails the next upload and clears the form.
    form.dispatchEvent(new Event("submit", { cancelable: true, bubbles: true }));
    assert.equal(form.classList.contains("live-submit-loading"), true);
    const sentBefore = ws.sent.length;
    ws.emit("close", { code: 1006, reason: "" });
    await flush();
    assert.equal(form.classList.contains("live-submit-loading"), false);
    assert.ok(
        ws.sent.slice(sentBefore).every((m) => typeof m !== "string" || !m.includes('"save"')),
    );
});
