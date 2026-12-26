import { EventDispatch, LiveEvent } from "./event";

class FakeWebSocket {
    static urls: string[] = [];
    static last: FakeWebSocket;
    private listeners: { [typ: string]: (ev: any) => void } = {};

    constructor(url: string) {
        FakeWebSocket.urls.push(url);
        FakeWebSocket.last = this;
    }

    addEventListener(typ: string, fn: (ev: any) => void) {
        this.listeners[typ] = fn;
    }

    emit(typ: string, ev: any) {
        this.listeners[typ](ev);
    }

    message(typ: string, data: any) {
        this.emit("message", { data: new LiveEvent(typ, data).serialize() });
    }
}

function load(): typeof import("./socket").Socket {
    let socket: any;
    jest.isolateModules(() => {
        socket = require("./socket").Socket;
        require("./event").EventDispatch.init({});
    });
    return socket;
}

beforeEach(() => {
    (window as any).WebSocket = FakeWebSocket;
    FakeWebSocket.urls = [];
    EventDispatch.init({});
    document.cookie = "_psid=cookie; path=/";
    window.history.replaceState({}, "", "/page");
    document.body.removeAttribute("live-socket-id");
});

test("uses the ID in the page, not the cookie of another tab", () => {
    document.body.setAttribute("live-socket-id", "page");
    const Socket = load();
    Socket.dial();
    expect(FakeWebSocket.urls).toEqual(["ws://localhost/page?_psid=page"]);
    expect(Socket.url("http:")).toEqual("http://localhost/page?_psid=page");
    expect(document.cookie).toEqual("_psid=cookie");
});

test("keeps the query of the page", () => {
    document.body.setAttribute("live-socket-id", "page");
    window.history.replaceState({}, "", "/page?a=1#hash");
    load().dial();
    expect(FakeWebSocket.urls).toEqual(["ws://localhost/page?a=1&_psid=page"]);
});

test("replaces an existing _psid query parameter", () => {
    document.body.setAttribute("live-socket-id", "page");
    window.history.replaceState({}, "", "/page?a=1&_psid=old");
    load().dial();
    expect(FakeWebSocket.urls).toEqual(["ws://localhost/page?a=1&_psid=page"]);
});

test("takes the ID the server gives it", () => {
    document.body.setAttribute("live-socket-id", "page");
    const Socket = load();
    Socket.dial();
    FakeWebSocket.last.message("connect", { id: "other" });
    Socket.dial();
    expect(FakeWebSocket.urls[1]).toEqual("ws://localhost/page?_psid=other");
});

test("uses the cookie when the page has no ID", () => {
    const Socket = load();
    Socket.dial();
    FakeWebSocket.last.message("connect", undefined);
    expect(FakeWebSocket.urls).toEqual(["ws://localhost/page"]);
    expect(Socket.getID()).toEqual("cookie");
});
