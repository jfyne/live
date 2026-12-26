import { Live } from "./live";
import { Events } from "./events";
import { Socket } from "./socket";
import { EventDispatch } from "./event";

beforeEach(() => {
    document.body.innerHTML = "";
    document.body.removeAttribute("live-rendered");
    window.history.replaceState({}, "", "/");
    jest.useRealTimers();
    EventDispatch.init({});
});

test("Live.init skips non-live pages and initializes live pages", () => {
    const dialSpy = jest.spyOn(Socket, "dial").mockImplementation(() => {});
    const sendSpy = jest.spyOn(Socket, "send").mockImplementation(() => {});

    const live = new Live({});
    live.init();
    expect(dialSpy).not.toHaveBeenCalled();

    document.body.setAttribute("live-rendered", "");
    live.init();
    expect(dialSpy).toHaveBeenCalledTimes(1);

    live.send("custom", { n: 1 }, 5);
    expect(sendSpy).toHaveBeenCalledWith(
        expect.objectContaining({ typ: "custom", data: { n: 1 }, id: 5 })
    );

    dialSpy.mockRestore();
    sendSpy.mockRestore();
});

test("click, dynamic live-value-*, key events, window ack, and rewire deduplication", () => {
    const sendTrackSpy = jest
        .spyOn(Socket, "sendAndTrack")
        .mockImplementation(() => {});

    document.body.innerHTML = `
        <button id="btn" live-click="inc" live-value-n="1"></button>
        <input id="key" live-keydown="kd" live-key="Enter" live-value-k="v" />
        <div id="wkey" live-window-keyup="wk" live-key="ArrowUp"></div>
        <div id="ctx" live-contextmenu="cm" live-mousedown="md" live-mouseup="mu" live-focus="fc" live-blur="bl"></div>
        <div id="wf" live-window-focus="wfc" live-window-blur="wbl"></div>
        <div id="hk" live-hook="h1"></div>
        <a id="p" live-patch href="/?page=2">next</a>
        <a id="pnull" live-patch>no href</a>
    `;

    const mounted = jest.fn();
    EventDispatch.init({ h1: { mounted } });
    Events.init();
    Events.rewire();
    Events.rewire(); // second rewire must not duplicate listeners or hooks

    expect(mounted).toHaveBeenCalledTimes(1);

    // Dynamic live-value-* update after wiring is read on click.
    const btn = document.getElementById("btn")!;
    btn.setAttribute("live-value-n", "9");
    btn.click();
    expect(btn.classList.contains("live-click-loading")).toBe(true);
    expect(sendTrackSpy).toHaveBeenLastCalledWith(
        expect.objectContaining({ typ: "inc", data: { n: "9" } }),
        btn
    );
    btn.dispatchEvent(new Event("ack"));
    expect(btn.classList.contains("live-click-loading")).toBe(false);

    // Key filter ignores non-matching keys and sends matching key data.
    const keyEl = document.getElementById("key")!;
    sendTrackSpy.mockClear();
    keyEl.dispatchEvent(new KeyboardEvent("keydown", { key: "a" }));
    expect(sendTrackSpy).not.toHaveBeenCalled();
    keyEl.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Enter", shiftKey: true })
    );
    expect(sendTrackSpy).toHaveBeenCalledWith(
        expect.objectContaining({
            typ: "kd",
            data: expect.objectContaining({ k: "v", key: "Enter", shiftKey: true }),
        }),
        keyEl
    );

    // Window handler removes loading class when ack is dispatched on element.
    const wkey = document.getElementById("wkey")!;
    window.dispatchEvent(new KeyboardEvent("keyup", { key: "ArrowUp" }));
    expect(wkey.classList.contains("live-window-keyup-loading")).toBe(true);
    wkey.dispatchEvent(new Event("ack"));
    expect(wkey.classList.contains("live-window-keyup-loading")).toBe(false);

    // Patch link updates URL and ignores missing href.
    (document.getElementById("p") as HTMLAnchorElement).click();
    expect(window.location.search).toBe("?page=2");
    sendTrackSpy.mockClear();
    (document.getElementById("pnull") as HTMLAnchorElement).click();
    expect(sendTrackSpy).not.toHaveBeenCalled();

    // Popstate sends params event.
    const sendSpy = jest.spyOn(Socket, "send").mockImplementation(() => {});
    window.onpopstate!(new PopStateEvent("popstate"));
    expect(sendSpy).toHaveBeenCalledWith(
        expect.objectContaining({ typ: "params", data: { page: "2" } })
    );

    sendSpy.mockRestore();
    sendTrackSpy.mockRestore();
});

test("live-debounce keeps per-element timers independent and fires blur once", () => {
    jest.useFakeTimers();
    const sendTrackSpy = jest
        .spyOn(Socket, "sendAndTrack")
        .mockImplementation(() => {});

    document.body.innerHTML = `
        <button id="d1" live-click="a" live-debounce="50"></button>
        <button id="d2" live-click="b" live-debounce="50"></button>
        <button id="db" live-click="c" live-debounce="blur"></button>
        <button id="di" live-click="d" live-debounce="notanumber"></button>
    `;

    Events.init();
    Events.rewire();

    // Clicking d2 must NOT cancel d1's pending timer.
    document.getElementById("d1")!.click();
    document.getElementById("d2")!.click();
    jest.advanceTimersByTime(60);
    expect(sendTrackSpy).toHaveBeenCalledWith(
        expect.objectContaining({ typ: "a" }),
        expect.anything()
    );
    expect(sendTrackSpy).toHaveBeenCalledWith(
        expect.objectContaining({ typ: "b" }),
        expect.anything()
    );

    // Multiple clicks before blur register one listener and fire once.
    const db = document.getElementById("db")!;
    sendTrackSpy.mockClear();
    db.click();
    db.click();
    expect(sendTrackSpy).not.toHaveBeenCalled();
    db.dispatchEvent(new Event("blur"));
    expect(sendTrackSpy).toHaveBeenCalledTimes(1);
    expect(sendTrackSpy).toHaveBeenCalledWith(
        expect.objectContaining({ typ: "c" }),
        db
    );
    db.dispatchEvent(new Event("blur"));
    expect(sendTrackSpy).toHaveBeenCalledTimes(1);

    // Invalid debounce string fires immediately.
    sendTrackSpy.mockClear();
    document.getElementById("di")!.click();
    expect(sendTrackSpy).toHaveBeenCalledTimes(1);

    sendTrackSpy.mockRestore();
});

test("live-change handles internal inputs, external form attr, empty id, debounce, and ack deduplication", () => {
    jest.useFakeTimers();
    const sendTrackSpy = jest
        .spyOn(Socket, "sendAndTrack")
        .mockImplementation(() => {});

    document.body.innerHTML = `
        <form id="f1" live-change="val">
            <input name="a" value="1" />
            <input id="deb" name="b" live-debounce="20" value="2" />
        </form>
        <input id="ext" form="f1" name="c" value="3" />
        <form live-change="noid"><input id="noid-in" name="x" value="0" /></form>
    `;

    Events.init();
    Events.rewire();
    Events.rewire();

    const f1 = document.getElementById("f1")!;
    const addSpy = jest.spyOn(f1, "addEventListener");
    Events.rewire();
    expect(addSpy).not.toHaveBeenCalled();

    document.getElementById("ext")!.dispatchEvent(new Event("input"));
    expect(sendTrackSpy).toHaveBeenLastCalledWith(
        expect.objectContaining({
            typ: "val",
            data: { a: "1", b: "2", c: "3" },
        }),
        f1
    );
    expect(f1.classList.contains("live-change-loading")).toBe(true);
    f1.dispatchEvent(new Event("ack"));
    expect(f1.classList.contains("live-change-loading")).toBe(false);

    sendTrackSpy.mockClear();
    document.getElementById("deb")!.dispatchEvent(new Event("input"));
    expect(sendTrackSpy).not.toHaveBeenCalled();
    jest.advanceTimersByTime(25);
    expect(sendTrackSpy).toHaveBeenCalledTimes(1);

    sendTrackSpy.mockRestore();
});

test("live-submit sends directly without files and posts XHR when files are present", () => {
    const sendTrackSpy = jest
        .spyOn(Socket, "sendAndTrack")
        .mockImplementation(() => {});
    const urlSpy = jest
        .spyOn(Socket, "url")
        .mockReturnValue("http://localhost/upload");

    document.body.innerHTML = `
        <form id="sform" live-submit="save" live-value-extra="1">
            <input name="title" value="hello" />
        </form>
    `;
    Events.init();
    Events.rewire();

    const form = document.getElementById("sform") as HTMLFormElement;
    form.dispatchEvent(new Event("submit", { cancelable: true }));
    expect(sendTrackSpy).toHaveBeenCalledWith(
        expect.objectContaining({
            typ: "save",
            data: { extra: "1", title: "hello" },
        }),
        form
    );

    // With files: posts via XMLHttpRequest then sends submit event on load.
    sendTrackSpy.mockClear();
    let onLoad: (() => void) | undefined;
    const xhrOpen = jest.fn();
    const xhrSend = jest.fn();
    const origXHR = (window as any).XMLHttpRequest;
    (window as any).XMLHttpRequest = class {
        open = xhrOpen;
        send = xhrSend;
        addEventListener(typ: string, fn: () => void) {
            if (typ === "load") onLoad = fn;
        }
    };
    const origFD = window.FormData;
    const file = new File(["data"], "pic.png", { type: "image/png" });
    (window as any).FormData = class {
        forEach(cb: (v: any, k: string) => void) {
            cb(file, "photos");
        }
    };

    try {
        form.dispatchEvent(new Event("submit", { cancelable: true }));
        expect(xhrOpen).toHaveBeenCalledWith("POST", "http://localhost/upload");
        expect(xhrSend).toHaveBeenCalledTimes(1);
        expect(sendTrackSpy).not.toHaveBeenCalled();
        onLoad!();
        expect(sendTrackSpy).toHaveBeenCalledTimes(1);
    } finally {
        (window as any).XMLHttpRequest = origXHR;
        (window as any).FormData = origFD;
    }

    urlSpy.mockRestore();
    sendTrackSpy.mockRestore();
});
