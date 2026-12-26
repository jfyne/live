import { EventDispatch, LiveEvent } from "./event";

class FakeWebSocket {
    static urls: string[] = [];
    static sent: string[] = [];
    static last: FakeWebSocket;
    private listeners: { [typ: string]: (ev: any) => void } = {};

    constructor(url: string) {
        FakeWebSocket.urls.push(url);
        FakeWebSocket.last = this;
    }

    addEventListener(typ: string, fn: (ev: any) => void) {
        this.listeners[typ] = fn;
    }

    send(data: string) {
        FakeWebSocket.sent.push(data);
    }

    emit(typ: string, ev: any) {
        this.listeners[typ](ev);
    }

    message(typ: string, data: any, id?: number) {
        this.emit("message", {
            data: new LiveEvent(typ, data, id).serialize(),
        });
    }
}

function load(): {
    Socket: typeof import("./socket").Socket;
    EventDispatch: typeof import("./event").EventDispatch;
    Patch: typeof import("./patch").Patch;
    Events: typeof import("./events").Events;
} {
    let mod: any;
    jest.isolateModules(() => {
        const Socket = require("./socket").Socket;
        const ED = require("./event").EventDispatch;
        const Patch = require("./patch").Patch;
        const Events = require("./events").Events;
        ED.init({});
        Events.init();
        mod = { Socket, EventDispatch: ED, Patch, Events };
    });
    return mod;
}

beforeEach(() => {
    (window as any).WebSocket = FakeWebSocket;
    FakeWebSocket.urls = [];
    FakeWebSocket.sent = [];
    EventDispatch.init({});
    document.cookie = "_psid=cookie; path=/";
    document.head.innerHTML = "";
    document.body.innerHTML = "";
    document.body.className = "";
    window.history.replaceState({}, "", "/page");
    document.body.removeAttribute("live-socket-id");
    jest.useRealTimers();
});

test("uses the ID in the page, not the cookie of another tab", () => {
    document.body.setAttribute("live-socket-id", "page");
    const { Socket } = load();
    Socket.dial();
    expect(FakeWebSocket.urls).toEqual(["ws://localhost/page?_psid=page"]);
    expect(Socket.url("http:")).toEqual("http://localhost/page?_psid=page");
    expect(document.cookie).toEqual("_psid=cookie");
});

test("keeps the query of the page", () => {
    document.body.setAttribute("live-socket-id", "page");
    window.history.replaceState({}, "", "/page?a=1#hash");
    load().Socket.dial();
    expect(FakeWebSocket.urls).toEqual(["ws://localhost/page?a=1&_psid=page"]);
});

test("replaces an existing _psid query parameter", () => {
    document.body.setAttribute("live-socket-id", "page");
    window.history.replaceState({}, "", "/page?a=1&_psid=old");
    load().Socket.dial();
    expect(FakeWebSocket.urls).toEqual(["ws://localhost/page?a=1&_psid=page"]);
});

test("takes the ID the server gives it", () => {
    document.body.setAttribute("live-socket-id", "page");
    const { Socket } = load();
    Socket.dial();
    FakeWebSocket.last.message("connect", { id: "other" });
    Socket.dial();
    expect(FakeWebSocket.urls[1]).toEqual("ws://localhost/page?_psid=other");
});

test("uses the cookie when the page has no ID", () => {
    const { Socket } = load();
    Socket.dial();
    FakeWebSocket.last.message("connect", undefined);
    expect(FakeWebSocket.urls).toEqual(["ws://localhost/page"]);
    expect(Socket.getID()).toEqual("cookie");
});

test("handles multiple _psid cookies and empty cookie", () => {
    const cookieSpy = jest
        .spyOn(document, "cookie", "get")
        .mockReturnValue("_psid=first; _psid=second");
    expect(load().Socket.getID()).toEqual("second");

    cookieSpy.mockReturnValue("_psid=");
    expect(load().Socket.getID()).toEqual("");

    cookieSpy.mockReturnValue("other=1");
    expect(load().Socket.getID()).toEqual("");
    cookieSpy.mockRestore();
});

test("handles open, close reconnect, and code 1001 without reconnect", () => {
    jest.useFakeTimers();
    const warnSpy = jest.spyOn(console, "warn").mockImplementation(() => {});
    const { Socket } = load();
    Socket.dial();

    FakeWebSocket.last.emit("open", {});
    expect(document.body.classList.contains("live-connected")).toBe(true);

    // Non-1001 close notifies disconnected and schedules reconnect.
    FakeWebSocket.last.emit("close", { code: 1006, reason: "lost" });
    expect(document.body.classList.contains("live-disconnected")).toBe(true);
    jest.advanceTimersByTime(1000);
    expect(FakeWebSocket.urls.length).toBe(2);

    // Second close before reopen doesn't double-notify; code 1001 does not reconnect.
    FakeWebSocket.last.emit("close", { code: 1006, reason: "again" });
    FakeWebSocket.last.emit("close", { code: 1001, reason: "going away" });
    jest.advanceTimersByTime(2000);
    expect(FakeWebSocket.urls.length).toBe(3);
    warnSpy.mockRestore();
});

test("handles non-string, connect page, patch, params, redirect, ack, err, and custom messages", () => {
    const errSpy = jest.spyOn(console, "error").mockImplementation(() => {});
    const { Socket, EventDispatch: ED, Patch } = load();
    const setPageSpy = jest.spyOn(Patch, "setPage").mockImplementation(() => {});
    const handlePatchSpy = jest
        .spyOn(Patch, "handle")
        .mockImplementation(() => {});
    const handleEvSpy = jest.spyOn(ED, "handleEvent");
    const pushStateSpy = jest.spyOn(window.history, "pushState");
    const replaceSpy = jest.fn();
    const origLocation = window.location;
    Object.defineProperty(window, "location", {
        configurable: true,
        value: { ...origLocation, replace: replaceSpy, pathname: "/page" },
    });

    try {
        Socket.dial();
        FakeWebSocket.last.emit("open", {});

        // Non-string message logs error and returns.
        FakeWebSocket.last.emit("message", { data: new ArrayBuffer(4) });
        expect(errSpy).toHaveBeenCalled();

        // Connect with page sets Patch page.
        FakeWebSocket.last.message("connect", { id: "s1", page: "<p>hi</p>" });
        expect(setPageSpy).toHaveBeenCalledWith("<p>hi</p>");

        // Patch calls Patch.handle.
        FakeWebSocket.last.message("patch", []);
        expect(handlePatchSpy).toHaveBeenCalled();

        // Params non-empty and empty omit trailing ?.
        FakeWebSocket.last.message("params", "a=1");
        expect(pushStateSpy).toHaveBeenLastCalledWith({}, "", "/page?a=1");
        FakeWebSocket.last.message("params", "");
        expect(pushStateSpy).toHaveBeenLastCalledWith({}, "", "/page");

        // Redirect calls window.location.replace.
        FakeWebSocket.last.message("redirect", "/dest");
        expect(replaceSpy).toHaveBeenCalledWith("/dest");

        // Ack fires on tracked element and ignores unknown id.
        const btn = document.createElement("button");
        const acked = jest.fn();
        btn.addEventListener("ack", acked);
        Socket.sendAndTrack(new LiveEvent("click", {}, 42), btn);
        FakeWebSocket.last.message("ack", null, 42);
        FakeWebSocket.last.message("ack", null, 999);
        expect(acked).toHaveBeenCalledTimes(1);

        // err sets live-error class and falls through to EventDispatch.handleEvent.
        FakeWebSocket.last.message("err", { err: "oops" });
        expect(document.body.classList.contains("live-error")).toBe(true);
        expect(handleEvSpy).toHaveBeenCalledWith(
            expect.objectContaining({ typ: "err" })
        );

        // Custom event forwards to EventDispatch.handleEvent.
        FakeWebSocket.last.message("custom", { ok: true });
        expect(handleEvSpy).toHaveBeenCalledWith(
            expect.objectContaining({ typ: "custom", data: { ok: true } })
        );
    } finally {
        Object.defineProperty(window, "location", {
            configurable: true,
            value: origLocation,
        });
        errSpy.mockRestore();
    }
});

test("warns instead of sending when socket is not ready", () => {
    const warnSpy = jest.spyOn(console, "warn").mockImplementation(() => {});
    const { Socket } = load();
    Socket.dial();
    Socket.send(new LiveEvent("ping", {}));
    Socket.sendAndTrack(
        new LiveEvent("click", {}, 1),
        document.createElement("button")
    );
    expect(FakeWebSocket.sent).toHaveLength(0);
    expect(warnSpy).toHaveBeenCalledTimes(2);
    warnSpy.mockRestore();
});
