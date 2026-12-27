import assert from "node:assert/strict";
import { after, beforeEach, test } from "node:test";
import { elementHook } from "./element.ts";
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
} from "./event.ts";
import type { HookContext } from "./interop.ts";
import { setupDOM, teardownDOM } from "./test-dom.ts";

beforeEach(() => {
    setupDOM();
});

after(teardownDOM);

test("elementHook handles elements and non-elements", () => {
    const el = document.createElement("div");
    assert.equal(elementHook(el), null);
    el.setAttribute("live-hook", "demo");
    assert.equal(elementHook(el), "demo");
    assert.equal(elementHook(document.createTextNode("x")), null);
    assert.equal(elementHook(null), null);
    assert.equal(elementHook(undefined), null);
});

test("LiveEvent serializes, parses, increments IDs, and rejects invalid wire payloads", () => {
    const id1 = LiveEvent.GetID();
    const id2 = LiveEvent.GetID();
    assert.equal(id2, id1 + 1);

    const e = new LiveEvent("ping", { n: 1 });
    assert.equal(e.id, 0);
    const parsed = LiveEvent.fromMessage(e.serialize());
    assert.equal(parsed.typ, "ping");
    assert.deepEqual(parsed.data, { n: 1 });
    assert.equal(parsed.id, 0);

    assert.throws(() => LiveEvent.fromMessage("not-json"));
    assert.throws(() => LiveEvent.fromMessage("null"), TypeError);
    assert.throws(() => LiveEvent.fromMessage('{"d":1}'), TypeError);
});

test("EventDispatch runs typed hooks, DOM callback, pushEvent, handleEvent, and auto-unsubscribes on destroy", () => {
    const calls: string[] = [];
    const sent: LiveEvent[] = [];
    let onBeforeCalls = 0;

    const dispatch = new EventDispatch(
        {
            full: {
                mounted(this: HookContext) {
                    calls.push("mounted");
                    assert.equal(this.el.getAttribute("live-hook"), "full");
                    this.pushEvent(new LiveEvent("ev-obj", { a: 1 }));
                    this.pushEvent({ t: "ev-plain", d: { b: 2 }, i: 7 });
                    this.handleEvent("srv", (d) => calls.push(`srv:${String(d)}`));
                    const off = this.handleEvent("srv", (d) => calls.push(`srv2:${String(d)}`));
                    this.handleEvent("once", (d) => {
                        calls.push(`once:${String(d)}`);
                        off();
                    });
                },
                beforeUpdate() {
                    calls.push("beforeUpdate");
                },
                updated() {
                    calls.push("updated");
                },
                beforeDestroy() {
                    calls.push("beforeDestroy");
                },
                destroyed() {
                    calls.push("destroyed");
                },
                disconnected() {
                    calls.push("disconnected");
                },
                reconnected() {
                    calls.push("reconnected");
                },
            },
            empty: {},
        },
        {
            onBeforeElUpdated: () => {
                onBeforeCalls++;
            },
        },
        {
            send: (ev) => sent.push(ev),
        },
    );

    const el = document.createElement("div");
    el.setAttribute("live-hook", "full");
    document.body.appendChild(el);

    const eventsSeen: string[] = [];
    for (const ev of [
        EventMounted,
        EventBeforeUpdate,
        EventUpdated,
        EventBeforeDestroy,
        EventDestroyed,
        EventDisconnected,
        EventReconnected,
    ]) {
        el.addEventListener(ev, () => eventsSeen.push(ev));
    }

    const plain = document.createElement("div");
    const emptyHook = document.createElement("div");
    emptyHook.setAttribute("live-hook", "empty");
    const missingHook = document.createElement("div");
    missingHook.setAttribute("live-hook", "does-not-exist");
    const protoHook = document.createElement("div");
    protoHook.setAttribute("live-hook", "toString");
    const ctorHook = document.createElement("div");
    ctorHook.setAttribute("live-hook", "constructor");
    document.body.append(plain, emptyHook, missingHook, protoHook, ctorHook);

    // Unregistered and prototype-key hook names must not throw or invoke Object.prototype methods.
    dispatch.mounted(plain);
    dispatch.mounted(emptyHook);
    dispatch.mounted(missingHook);
    dispatch.mounted(protoHook);
    dispatch.mounted(ctorHook);
    dispatch.beforeUpdate(plain, plain);
    dispatch.beforeUpdate(missingHook, plain);
    dispatch.updated(plain);
    dispatch.updated(missingHook);
    dispatch.beforeDestroy(plain);
    dispatch.beforeDestroy(missingHook);
    dispatch.destroyed(plain);
    dispatch.destroyed(missingHook);

    dispatch.mounted(el);
    dispatch.beforeUpdate(el, plain);
    dispatch.updated(el);
    dispatch.disconnected();
    dispatch.reconnected();
    dispatch.error();

    dispatch.handleEvent(new LiveEvent("srv", "first"));
    dispatch.handleEvent(new LiveEvent("once", "cut"));
    dispatch.handleEvent(new LiveEvent("srv", "second"));
    dispatch.handleEvent(new LiveEvent("unhandled", "nope"));

    // Destroying el must auto-unsubscribe all remaining handleEvent listeners.
    dispatch.beforeDestroy(el);
    dispatch.destroyed(el);
    dispatch.handleEvent(new LiveEvent("srv", "after-destroy"));

    assert.deepEqual(calls, [
        "mounted",
        "beforeUpdate",
        "updated",
        "disconnected",
        "reconnected",
        "srv:first",
        "srv2:first",
        "once:cut",
        "srv:second",
        "beforeDestroy",
        "destroyed",
    ]);
    assert.equal(eventsSeen.length, 7);
    assert.ok(onBeforeCalls >= 1);
    assert.equal(sent.length, 2);
    assert.equal(sent[0].typ, "ev-obj");
    assert.deepEqual(sent[0].data, { a: 1 });
    assert.equal(sent[1].typ, "ev-plain");
    assert.deepEqual(sent[1].data, { b: 2 });
    assert.equal(sent[1].id, 7);
    assert.equal(document.body.classList.contains(ClassConnected), true);
    assert.equal(document.body.classList.contains(ClassDisconnected), false);
    assert.equal(document.body.classList.contains(ClassError), true);
});

test("shared handleEvent callback fires once per registration and unsubscribes independently", () => {
    let calls = 0;
    const cb = () => {
        calls++;
    };
    const dispatch = new EventDispatch({
        h: {
            mounted() {
                this.handleEvent("x", cb);
            },
        },
    });
    const a = document.createElement("div");
    a.setAttribute("live-hook", "h");
    const b = document.createElement("div");
    b.setAttribute("live-hook", "h");
    document.body.append(a, b);

    dispatch.mountSubtree(document.body);
    dispatch.handleEvent(new LiveEvent("x", 1));
    assert.equal(calls, 2);

    dispatch.destroyed(a);
    calls = 0;
    dispatch.handleEvent(new LiveEvent("x", 2));
    assert.equal(calls, 1);

    dispatch.destroyed(b);
    calls = 0;
    dispatch.handleEvent(new LiveEvent("x", 3));
    assert.equal(calls, 0);
});
