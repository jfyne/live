import assert from "node:assert/strict";
import { after, beforeEach, test } from "node:test";
import type { LiveEvent } from "./event.ts";
import { GetParams, GetURLParams, UpdateURLParams } from "./params.ts";
import { setupDOM, teardownDOM } from "./test-dom.ts";

beforeEach(() => {
    setupDOM("http://localhost/items?q=go&page=1");
});

after(teardownDOM);

test("GetParams combines URL params and live-value-* attributes including repeated substrings", () => {
    assert.deepEqual(GetParams(), { q: "go", page: "1" });

    const bare = document.createElement("div");
    assert.deepEqual(GetParams(bare), { q: "go", page: "1" });

    const el = document.createElement("div");
    el.setAttribute("class", "btn");
    el.setAttribute("live-value-id", "42");
    el.setAttribute("live-value-live-value-key", "nested");
    assert.deepEqual(GetParams(el), {
        q: "go",
        page: "1",
        id: "42",
        "live-value-key": "nested",
    });
});

test("GetURLParams extracts query parameters from relative path", () => {
    assert.deepEqual(GetURLParams("/list?a=1&b=two"), { a: "1", b: "two" });
    assert.deepEqual(GetURLParams("/list"), {});
});

test("UpdateURLParams updates history and notifies server", () => {
    const sent: LiveEvent[] = [];
    const tracked: Array<{ ev: LiveEvent; el: HTMLElement }> = [];
    const sender = {
        send: (ev: LiveEvent) => sent.push(ev),
        sendAndTrack: (ev: LiveEvent, el: HTMLElement) => {
            tracked.push({ ev, el });
            return true;
        },
    };

    UpdateURLParams("/items?page=2", undefined, sender);
    assert.equal(window.location.search, "?page=2");
    assert.equal(sent.length, 1);
    assert.equal(sent[0].typ, "params");
    assert.deepEqual(sent[0].data, { page: "2" });

    const el = document.createElement("a");
    el.setAttribute("live-value-src", "nav");
    UpdateURLParams("/items?page=3", el, sender);
    assert.equal(window.location.search, "?page=3");
    assert.equal(tracked.length, 1);
    assert.equal(tracked[0].ev.typ, "params");
    assert.deepEqual(tracked[0].ev.data, { page: "3", src: "nav" });
    assert.equal(tracked[0].el, el);
});
