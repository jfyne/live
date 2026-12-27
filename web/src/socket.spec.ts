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

    close(): void {}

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
