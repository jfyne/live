import assert from "node:assert/strict";
import { after, beforeEach, test } from "node:test";
import { LiveEvent } from "./event.ts";
import { Socket } from "./socket.ts";
import { setupDOM, teardownDOM } from "./test-dom.ts";

class FakeWebSocket {
    static urls: string[] = [];
    static sent: string[] = [];
    static instances: FakeWebSocket[] = [];
    static last: FakeWebSocket;
    public closed: Array<{ code?: number; reason?: string }> = [];
    private listeners = new Map<string, Array<(ev: unknown) => void>>();

    constructor(url: string) {
        FakeWebSocket.urls.push(url);
        FakeWebSocket.instances.push(this);
        FakeWebSocket.last = this;
    }

    addEventListener(typ: string, fn: (ev: unknown) => void): void {
        const list = this.listeners.get(typ) ?? [];
        list.push(fn);
        this.listeners.set(typ, list);
    }

    send(data: string): void {
        FakeWebSocket.sent.push(data);
    }

    close(code?: number, reason?: string): void {
        this.closed.push({ code, reason });
    }

    emit(typ: string, ev: unknown): void {
        for (const fn of this.listeners.get(typ) ?? []) {
            fn(ev);
        }
    }

    message(typ: string, data: unknown, id?: number): void {
        this.emit("message", {
            data: new LiveEvent(typ, data, id).serialize(),
        });
    }
}

beforeEach(() => {
    setupDOM("http://localhost/page");
    (globalThis as Record<string, unknown>).WebSocket = FakeWebSocket;
    FakeWebSocket.urls = [];
    FakeWebSocket.sent = [];
    FakeWebSocket.instances = [];
    document.cookie = "_psid=cookie; path=/";
});

after(teardownDOM);

test("uses the ID in the page, not the cookie of another tab", () => {
    document.body.setAttribute("live-socket-id", "page");
    const socket = new Socket();
    socket.dial();
    assert.deepEqual(FakeWebSocket.urls, ["ws://localhost/page?_psid=page"]);
    assert.equal(socket.url("http:"), "http://localhost/page?_psid=page");
    assert.equal(document.cookie, "_psid=cookie");
});

test("keeps query of page and replaces existing _psid parameter", () => {
    document.body.setAttribute("live-socket-id", "page");
    window.history.replaceState({}, "", "/page?a=1#hash");
    new Socket().dial();
    assert.deepEqual(FakeWebSocket.urls, ["ws://localhost/page?a=1&_psid=page"]);

    FakeWebSocket.urls = [];
    window.history.replaceState({}, "", "/page?a=1&_psid=old");
    new Socket().dial();
    assert.deepEqual(FakeWebSocket.urls, ["ws://localhost/page?a=1&_psid=page"]);
});

test("takes the ID the server gives it", () => {
    document.body.setAttribute("live-socket-id", "page");
    const socket = new Socket();
    socket.dial();
    FakeWebSocket.last.message("connect", { id: "other" });
    socket.dial();
    assert.equal(FakeWebSocket.urls[1], "ws://localhost/page?_psid=other");
});

test("uses the cookie when the page has no ID, and handles multiple/empty cookies", (t) => {
    const socket = new Socket();
    socket.dial();
    FakeWebSocket.last.message("connect", undefined);
    assert.deepEqual(FakeWebSocket.urls, ["ws://localhost/page"]);
    assert.equal(socket.getID(), "cookie");

    let cookieVal = "_psid=first; _psid=second";
    const desc = Object.getOwnPropertyDescriptor(Object.getPrototypeOf(document), "cookie");
    Object.defineProperty(document, "cookie", {
        configurable: true,
        get: () => cookieVal,
    });
    t.after(() => {
        if (desc) {
            Object.defineProperty(document, "cookie", desc);
        }
    });
    assert.equal(new Socket().getID(), "second");
    cookieVal = "_psid=";
    assert.equal(new Socket().getID(), "");
    cookieVal = "other=1";
    assert.equal(new Socket().getID(), "");
});

test("exponential backoff with jitter, cap, reset on patch/stability, code 1001, online reconnect, and close()", (t) => {
    t.mock.timers.enable({ apis: ["setTimeout"] });
    t.mock.method(console, "warn", () => {});

    let disconnected = 0;
    let reconnected = 0;
    const abort = new AbortController();
    const socket = new Socket(
        {
            onDisconnected: () => disconnected++,
            onReconnected: () => reconnected++,
        },
        {
            signal: abort.signal,
            baseDelayMs: 1000,
            maxDelayMs: 4000,
            stableDelayMs: 5000,
            jitter: () => 1,
        },
    );
    socket.dial();
    FakeWebSocket.last.emit("open", {});
    assert.equal(reconnected, 1);

    // Attempt 0: 1000ms
    FakeWebSocket.last.emit("close", { code: 1006, reason: "lost" });
    assert.equal(disconnected, 1);
    t.mock.timers.tick(999);
    assert.equal(FakeWebSocket.urls.length, 1);
    t.mock.timers.tick(1);
    assert.equal(FakeWebSocket.urls.length, 2);

    // Opening and closing immediately without a patch keeps backing off (attempt 1: 2000ms).
    FakeWebSocket.last.emit("open", {});
    FakeWebSocket.last.emit("close", { code: 1006, reason: "again" });
    assert.equal(disconnected, 2);
    t.mock.timers.tick(1999);
    assert.equal(FakeWebSocket.urls.length, 2);
    t.mock.timers.tick(1);
    assert.equal(FakeWebSocket.urls.length, 3);

    // Consecutive closes without opening do not double-notify disconnected.
    FakeWebSocket.last.emit("close", { code: 1006, reason: "still-down" });
    assert.equal(disconnected, 2);
    t.mock.timers.tick(4000);
    assert.equal(FakeWebSocket.urls.length, 4);

    // Receiving a patch resets backoff immediately to baseDelayMs (1000ms).
    FakeWebSocket.last.emit("open", {});
    FakeWebSocket.last.message("patch", []);
    FakeWebSocket.last.emit("close", { code: 1006, reason: "after-patch" });
    t.mock.timers.tick(999);
    assert.equal(FakeWebSocket.urls.length, 4);
    t.mock.timers.tick(1);
    assert.equal(FakeWebSocket.urls.length, 5);

    // Back up to attempt 1 (2000ms) if closed before stability window.
    FakeWebSocket.last.emit("open", {});
    FakeWebSocket.last.emit("close", { code: 1006, reason: "flapping" });
    t.mock.timers.tick(2000);
    assert.equal(FakeWebSocket.urls.length, 6);

    // Staying open past stableDelayMs resets backoff to baseDelayMs (1000ms).
    FakeWebSocket.last.emit("open", {});
    t.mock.timers.tick(5000);
    FakeWebSocket.last.emit("close", { code: 1006, reason: "after-stable" });
    t.mock.timers.tick(999);
    assert.equal(FakeWebSocket.urls.length, 6);
    t.mock.timers.tick(1);
    assert.equal(FakeWebSocket.urls.length, 7);

    // Browser "online" event triggers immediate reconnect and resets attempt counter.
    FakeWebSocket.last.emit("close", { code: 1006, reason: "offline" });
    window.dispatchEvent(new Event("online"));
    assert.equal(FakeWebSocket.urls.length, 8);

    // Code 1001 does not schedule reconnect.
    FakeWebSocket.last.emit("close", { code: 1001, reason: "going away" });
    t.mock.timers.tick(10_000);
    assert.equal(FakeWebSocket.urls.length, 8);

    // close() stops further reconnects cleanly.
    socket.close();
    t.mock.timers.tick(10_000);
    assert.equal(FakeWebSocket.urls.length, 8);
    abort.abort();
});

test("code 1001 marks the page disconnected without redialing; 1012 redials", (t) => {
    t.mock.timers.enable({ apis: ["setTimeout"] });
    t.mock.method(console, "warn", () => {});

    let disconnected = 0;
    const abort = new AbortController();
    const socket = new Socket(
        { onDisconnected: () => disconnected++ },
        { signal: abort.signal, baseDelayMs: 1000, jitter: () => 1 },
    );

    // Server shutdown or request deadline: 1012 reconnects.
    socket.dial();
    FakeWebSocket.last.emit("open", {});
    const before = FakeWebSocket.instances.length;
    FakeWebSocket.last.emit("close", { code: 1012, reason: "" });
    assert.equal(disconnected, 1);
    t.mock.timers.tick(1000);
    assert.equal(FakeWebSocket.instances.length, before + 1);

    // DeleteSocket: 1001 stays away, but the page still shows it is disconnected.
    FakeWebSocket.last.emit("open", {});
    FakeWebSocket.last.emit("close", { code: 1001, reason: "" });
    assert.equal(disconnected, 2);
    t.mock.timers.tick(10_000);
    assert.equal(FakeWebSocket.instances.length, before + 1);

    socket.close();
    abort.abort();
});

test("code 1001 before open, after a failed redial, and before online", (t) => {
    t.mock.timers.enable({ apis: ["setTimeout"] });
    t.mock.method(console, "warn", () => {});

    let disconnected = 0;
    const abort = new AbortController();
    const socket = new Socket(
        { onDisconnected: () => disconnected++ },
        { signal: abort.signal, baseDelayMs: 1000, jitter: () => 1 },
    );

    // Refused before it ever opened: still shown as disconnected, no redial.
    socket.dial();
    const before = FakeWebSocket.instances.length;
    FakeWebSocket.last.emit("close", { code: 1001, reason: "" });
    assert.equal(disconnected, 1);
    t.mock.timers.tick(10_000);
    assert.equal(FakeWebSocket.instances.length, before);

    // Coming back online after 1001 does not dial: nothing is pending.
    window.dispatchEvent(new Event("online"));
    assert.equal(FakeWebSocket.instances.length, before);
    socket.close();

    // 1006, then the redial is refused with 1001 before opening: one notification.
    const second = new Socket(
        { onDisconnected: () => disconnected++ },
        { signal: abort.signal, baseDelayMs: 1000, jitter: () => 1 },
    );
    disconnected = 0;
    second.dial();
    FakeWebSocket.last.emit("open", {});
    FakeWebSocket.last.emit("close", { code: 1006, reason: "" });
    t.mock.timers.tick(1000);
    const redials = FakeWebSocket.instances.length;
    FakeWebSocket.last.emit("close", { code: 1001, reason: "" });
    assert.equal(disconnected, 1);
    t.mock.timers.tick(10_000);
    assert.equal(FakeWebSocket.instances.length, redials);

    second.close();
    abort.abort();
});

test("code 1001 flushes in-flight tracked events", (t) => {
    t.mock.method(console, "warn", () => {});
    const socket = new Socket({});
    socket.dial();
    FakeWebSocket.last.emit("open", {});
    const btn = document.createElement("button");
    let acks = 0;
    btn.addEventListener("ack", () => acks++);
    socket.sendAndTrack(new LiveEvent("click", {}, 11), btn);
    FakeWebSocket.last.emit("close", { code: 1001, reason: "" });
    assert.equal(acks, 1);
    socket.close();
});

test("stale socket events are ignored and close flushes in-flight tracked events", (t) => {
    t.mock.method(console, "warn", () => {});
    let disconnected = 0;
    const socket = new Socket({ onDisconnected: () => disconnected++ });
    socket.dial();
    const first = FakeWebSocket.last;
    first.emit("open", {});

    const btn = document.createElement("button");
    let acks = 0;
    btn.addEventListener("ack", () => acks++);
    socket.sendAndTrack(new LiveEvent("click", {}, 9), btn);

    socket.dial();
    const second = FakeWebSocket.last;
    second.emit("open", {});
    assert.equal(acks, 1);

    // Delayed close from stale first socket must not affect active second socket.
    first.emit("close", { code: 1006, reason: "stale" });
    assert.equal(disconnected, 0);
    socket.send(new LiveEvent("ping", {}));
    assert.equal(FakeWebSocket.sent.length, 2);

    // Closing active socket flushes newly tracked events.
    socket.sendAndTrack(new LiveEvent("click", {}, 10), btn);
    second.emit("close", { code: 1001, reason: "shutdown" });
    assert.equal(acks, 2);
});

test("handles non-string, malformed JSON, connect, patch, params, redirect, ack, err, and custom messages", (t) => {
    const errSpy = t.mock.method(console, "error", () => {});
    const eventsSeen: string[] = [];
    let connectPage: string | undefined;
    let errors = 0;
    const socket = new Socket({
        onConnect: (data) => {
            connectPage = data?.page;
            eventsSeen.push("connect");
        },
        onPatch: () => eventsSeen.push("patch"),
        onError: () => errors++,
        onEvent: (ev) => eventsSeen.push(ev.typ),
    });

    const replaceSpy = t.mock.method(window.location, "replace", () => {});
    const pushStateSpy = t.mock.method(window.history, "pushState");

    socket.dial();
    FakeWebSocket.last.emit("open", {});

    // Non-string and malformed JSON frames log errors without throwing.
    FakeWebSocket.last.emit("message", { data: new ArrayBuffer(4) });
    FakeWebSocket.last.emit("message", { data: "{not valid json" });
    FakeWebSocket.last.emit("message", { data: '{"missing":"t"}' });
    assert.equal(errSpy.mock.calls.length, 3);

    FakeWebSocket.last.message("connect", { id: "s1", page: "<p>hi</p>" });
    assert.equal(connectPage, "<p>hi</p>");

    FakeWebSocket.last.message("patch", []);

    FakeWebSocket.last.message("params", "a=1");
    assert.deepEqual(pushStateSpy.mock.calls.at(-1)?.arguments, [{}, "", "/page?a=1"]);
    FakeWebSocket.last.message("params", "");
    assert.deepEqual(pushStateSpy.mock.calls.at(-1)?.arguments, [{}, "", "/page"]);

    FakeWebSocket.last.message("redirect", "/dest");
    assert.deepEqual(replaceSpy.mock.calls.at(-1)?.arguments, ["/dest"]);

    const btn = document.createElement("button");
    let acked = 0;
    btn.addEventListener("ack", () => acked++);
    socket.sendAndTrack(new LiveEvent("click", {}, 42), btn);
    FakeWebSocket.last.message("ack", null, 42);
    FakeWebSocket.last.message("ack", null, 999);
    assert.equal(acked, 1);

    FakeWebSocket.last.message("err", { err: "oops" });
    assert.equal(errors, 1);
    FakeWebSocket.last.message("custom", { ok: true });

    assert.deepEqual(eventsSeen, ["connect", "patch", "err", "custom"]);
});

test("warns instead of sending when socket is not ready", (t) => {
    const warnSpy = t.mock.method(console, "warn", () => {});
    const socket = new Socket();
    socket.dial();
    socket.send(new LiveEvent("ping", {}));
    socket.sendAndTrack(new LiveEvent("click", {}, 1), document.createElement("button"));
    assert.equal(FakeWebSocket.sent.length, 0);
    assert.equal(warnSpy.mock.calls.length, 2);
});

function pageTransitionEvent(typ: "pagehide" | "pageshow", persisted: boolean): Event {
    const ev = new Event(typ);
    Object.defineProperty(ev, "persisted", { value: persisted });
    return ev;
}

test("pagehide cleanly closes socket and pageshow reconnects including BFCache restore", (t) => {
    t.mock.timers.enable({ apis: ["setTimeout"] });
    t.mock.method(console, "warn", () => {});

    let disconnected = 0;
    const abort = new AbortController();
    const socket = new Socket(
        { onDisconnected: () => disconnected++ },
        {
            signal: abort.signal,
            baseDelayMs: 1000,
            maxDelayMs: 4000,
            jitter: () => 1,
        },
    );

    // pageshow before initial dial() is a no-op.
    window.dispatchEvent(pageTransitionEvent("pageshow", false));
    window.dispatchEvent(pageTransitionEvent("pageshow", true));
    assert.equal(FakeWebSocket.instances.length, 0);

    socket.dial();
    const first = FakeWebSocket.last;
    first.emit("open", {});

    // Initial pageshow (persisted=false) on an active socket does not double-dial.
    window.dispatchEvent(pageTransitionEvent("pageshow", false));
    assert.equal(FakeWebSocket.instances.length, 1);

    // Track an in-flight event to verify pagehide flushes ack.
    const btn = document.createElement("button");
    let acks = 0;
    btn.addEventListener("ack", () => acks++);
    socket.sendAndTrack(new LiveEvent("click", {}, 1), btn);

    // pagehide closes with 1000/"pagehide", flushes acks, skips onDisconnected, and blocks dial/online.
    window.dispatchEvent(pageTransitionEvent("pagehide", true));
    assert.deepEqual(first.closed, [{ code: 1000, reason: "pagehide" }]);
    assert.equal(acks, 1);
    first.emit("close", { code: 1000, reason: "pagehide" });
    assert.equal(disconnected, 0);

    socket.dial();
    window.dispatchEvent(new Event("online"));
    assert.equal(FakeWebSocket.instances.length, 1);

    // pageshow after pagehide (persisted=true) reconnects immediately.
    window.dispatchEvent(pageTransitionEvent("pageshow", true));
    assert.equal(FakeWebSocket.instances.length, 2);
    const second = FakeWebSocket.last;
    second.emit("open", {});

    // Pending reconnect timer is cancelled on pagehide, and pageshow (persisted=false) resets backoff.
    second.emit("close", { code: 1006, reason: "lost" });
    assert.equal(disconnected, 1);
    window.dispatchEvent(pageTransitionEvent("pagehide", false));
    t.mock.timers.tick(10_000);
    window.dispatchEvent(new Event("online"));
    assert.equal(FakeWebSocket.instances.length, 2);

    window.dispatchEvent(pageTransitionEvent("pageshow", false));
    assert.equal(FakeWebSocket.instances.length, 3);
    const third = FakeWebSocket.last;
    third.emit("open", {});

    // After resetting attempt to 0, closing uses baseDelayMs (1000ms), not backed-off delay.
    third.emit("close", { code: 1006, reason: "after-restore" });
    t.mock.timers.tick(999);
    assert.equal(FakeWebSocket.instances.length, 3);
    t.mock.timers.tick(1);
    assert.equal(FakeWebSocket.instances.length, 4);
    const fourth = FakeWebSocket.last;
    fourth.emit("open", {});

    // pageshow with persisted=true recovers even if the browser closed with 1001 before restore.
    fourth.emit("close", { code: 1001, reason: "going away" });
    t.mock.timers.tick(10_000);
    assert.equal(FakeWebSocket.instances.length, 4);
    window.dispatchEvent(pageTransitionEvent("pageshow", true));
    assert.equal(FakeWebSocket.instances.length, 5);
    const fifth = FakeWebSocket.last;
    fifth.emit("open", {});

    // After socket.close() + abort, pagehide and pageshow are no-ops.
    socket.close();
    abort.abort();
    window.dispatchEvent(pageTransitionEvent("pagehide", true));
    window.dispatchEvent(pageTransitionEvent("pageshow", true));
    assert.equal(FakeWebSocket.instances.length, 5);
    assert.equal(fifth.closed.length, 1);
    assert.deepEqual(fifth.closed[0], { code: 1000, reason: "destroyed" });
});

test("reads the upload chunk size, routes upload replies and reports a lost connection", () => {
    const upload: LiveEvent[] = [];
    const other: LiveEvent[] = [];
    const acks: number[] = [];
    let lost = 0;
    const socket = new Socket({
        onUpload: (ev) => upload.push(ev),
        onAck: (ev) => acks.push(ev.id),
        onEvent: (ev) => other.push(ev),
        onConnectionLost: () => {
            lost++;
        },
    });
    socket.dial();
    const conn = FakeWebSocket.last;
    assert.equal(socket.uploadChunkSize(), undefined);
    assert.equal(socket.sendBinary(new Uint8Array(4)), false);

    // Open, but the server has not said whether it takes uploads yet.
    conn.emit("open", {});
    assert.equal(socket.uploadChunkSize(), undefined);
    conn.message("connect", { id: "x", uploads: { chunk: 32764 } });
    assert.equal(socket.uploadChunkSize(), 32764);
    assert.equal(socket.sendBinary(new Uint8Array(4)), true);

    conn.message("live:upload", { ref: 1, bytes: 4 });
    assert.equal(upload.length, 1);
    assert.equal(other.length, 0);

    // Every ack is reported, tracked or not, for submit watchers.
    conn.emit("message", { data: JSON.stringify({ t: "ack", i: 42 }) });
    assert.deepEqual(acks, [42]);

    const lostBefore = lost;
    conn.emit("close", { code: 1006, reason: "" });
    assert.equal(lost, lostBefore + 1);
    assert.equal(socket.sendBinary(new Uint8Array(4)), false);
    assert.equal(socket.uploadChunkSize(), undefined);

    // A server without websocket uploads.
    socket.dial();
    FakeWebSocket.last.emit("open", {});
    FakeWebSocket.last.message("connect", { id: "x" });
    assert.equal(socket.uploadChunkSize(), 0);
    socket.close();
});
