import { LiveElement } from "./element";
import {
    ClassConnected,
    ClassDisconnected,
    ClassError,
    EventBeforeDestroy,
    EventBeforeUpdate,
    EventDestroyed,
    EventDisconnected,
    EventDispatch,
    EventMounted,
    EventReconnected,
    EventUpdated,
    LiveEvent,
} from "./event";
import { Socket } from "./socket";

beforeEach(() => {
    document.body.innerHTML = "";
    document.body.className = "";
});

test("LiveElement.hook handles elements and non-elements", () => {
    const el = document.createElement("div");
    expect(LiveElement.hook(el)).toBeNull();
    el.setAttribute("live-hook", "demo");
    expect(LiveElement.hook(el)).toBe("demo");
    expect(LiveElement.hook(document.createTextNode("x") as any)).toBeNull();
});

test("LiveEvent serializes, parses, and increments IDs", () => {
    const id1 = LiveEvent.GetID();
    const id2 = LiveEvent.GetID();
    expect(id2).toBe(id1 + 1);

    const e = new LiveEvent("ping", { n: 1 });
    expect(e.id).toBe(0);
    const parsed = LiveEvent.fromMessage(e.serialize());
    expect(parsed.typ).toBe("ping");
    expect(parsed.data).toEqual({ n: 1 });
    expect(parsed.id).toBe(0);
});

test("EventDispatch runs all hooks, DOM callback, pushEvent, and handleEvent", () => {
    const calls: string[] = [];
    const sendSpy = jest.spyOn(Socket, "send").mockImplementation(() => {});
    const onBeforeElUpdated = jest.fn();

    EventDispatch.init(
        {
            full: {
                mounted: function (this: any) {
                    calls.push("mounted");
                    this.pushEvent(new LiveEvent("ev-obj", { a: 1 }));
                    this.pushEvent({ t: "ev-plain", d: { b: 2 }, i: 7 });
                    this.handleEvent("srv", (d: any) =>
                        calls.push(`srv:${d}`)
                    );
                    this.handleEvent("srv", (d: any) =>
                        calls.push(`srv2:${d}`)
                    );
                },
                beforeUpdate: () => calls.push("beforeUpdate"),
                updated: () => calls.push("updated"),
                beforeDestroy: () => calls.push("beforeDestroy"),
                destroyed: () => calls.push("destroyed"),
                disconnected: () => calls.push("disconnected"),
                reconnected: () => calls.push("reconnected"),
            },
            empty: {},
        },
        { onBeforeElUpdated }
    );

    const el = document.createElement("div");
    el.setAttribute("live-hook", "full");
    document.body.appendChild(el);

    const eventsSeen: string[] = [];
    [
        EventMounted,
        EventBeforeUpdate,
        EventUpdated,
        EventBeforeDestroy,
        EventDestroyed,
        EventDisconnected,
        EventReconnected,
    ].forEach((ev) => el.addEventListener(ev, () => eventsSeen.push(ev)));

    const plain = document.createElement("div");
    const emptyHook = document.createElement("div");
    emptyHook.setAttribute("live-hook", "empty");
    const missingHook = document.createElement("div");
    missingHook.setAttribute("live-hook", "does-not-exist");
    document.body.appendChild(plain);
    document.body.appendChild(emptyHook);
    document.body.appendChild(missingHook);

    // Unregistered live-hook names must not throw.
    EventDispatch.mounted(plain);
    EventDispatch.mounted(emptyHook);
    EventDispatch.mounted(missingHook);
    EventDispatch.beforeUpdate(plain, plain);
    EventDispatch.beforeUpdate(missingHook, plain);
    EventDispatch.updated(plain);
    EventDispatch.updated(missingHook);
    EventDispatch.beforeDestroy(plain);
    EventDispatch.beforeDestroy(missingHook);
    EventDispatch.destroyed(plain);
    EventDispatch.destroyed(missingHook);

    EventDispatch.mounted(el);
    EventDispatch.beforeUpdate(el, plain);
    EventDispatch.updated(el);
    EventDispatch.beforeDestroy(el);
    EventDispatch.destroyed(el);
    EventDispatch.disconnected();
    EventDispatch.reconnected();
    EventDispatch.error();

    EventDispatch.handleEvent(new LiveEvent("srv", "ok"));
    EventDispatch.handleEvent(new LiveEvent("unhandled", "nope"));

    expect(calls).toEqual([
        "mounted",
        "beforeUpdate",
        "updated",
        "beforeDestroy",
        "destroyed",
        "disconnected",
        "reconnected",
        "srv:ok",
        "srv2:ok",
    ]);
    expect(eventsSeen).toHaveLength(7);
    expect(onBeforeElUpdated).toHaveBeenCalled();
    expect(sendSpy).toHaveBeenCalledWith(
        expect.objectContaining({ typ: "ev-obj", data: { a: 1 } })
    );
    expect(sendSpy).toHaveBeenCalledWith(
        expect.objectContaining({ typ: "ev-plain", data: { b: 2 }, id: 7 })
    );
    expect(document.body.classList.contains(ClassConnected)).toBe(true);
    expect(document.body.classList.contains(ClassDisconnected)).toBe(false);
    expect(document.body.classList.contains(ClassError)).toBe(true);

    sendSpy.mockRestore();
});
