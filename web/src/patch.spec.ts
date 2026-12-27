import assert from "node:assert/strict";
import { after, beforeEach, test } from "node:test";
import { EventDispatch, LiveEvent } from "./event.ts";
import { Forms } from "./forms.ts";
import { Patcher } from "./patch.ts";
import { setupDOM, teardownDOM } from "./test-dom.ts";

let dispatch: EventDispatch;
let patcher: Patcher;

beforeEach(() => {
    setupDOM();
    dispatch = new EventDispatch();
    patcher = new Patcher(dispatch, new Forms());
});

after(teardownDOM);

test("simple replace", () => {
    document.body.innerHTML = `<div _l0="">Hello</div>`;
    patcher.handle(
        new LiveEvent("patch", [{ Anchor: "_l0", Action: 1, HTML: `<div _l0="">World</div>` }]),
    );
    assert.equal(document.body.innerHTML, `<div _l0="">World</div>`);
});

test("double update", () => {
    document.body.innerHTML = `<div _l0="">Hello</div><div _l1="">World</div>`;
    patcher.handle(
        new LiveEvent("patch", [
            { Anchor: "_l0", Action: 1, HTML: `<div _l0="">World</div>` },
            { Anchor: "_l1", Action: 1, HTML: `<div _l1="">Hello</div>` },
        ]),
    );
    assert.equal(document.body.innerHTML, `<div _l0="">World</div><div _l1="">Hello</div>`);
});

test("nested update", () => {
    document.body.innerHTML = `<form id="test" _l0=""><input type="text" _l01=""></form>`;
    patcher.handle(
        new LiveEvent("patch", [{ Anchor: "_l0", Action: 3, HTML: `<div _l01="">Error</div>` }]),
    );
    assert.equal(
        document.body.innerHTML,
        `<form id="test" _l0=""><div _l01="">Error</div><input type="text" _l01=""></form>`,
    );
});

test("head update", () => {
    document.head.innerHTML = `<title _l0="">1</title>`;
    patcher.handle(
        new LiveEvent("patch", [{ Anchor: "_l0", Action: 1, HTML: `<title _l0="">2</title>` }]),
    );
    assert.equal(document.head.innerHTML, `<title _l0="">2</title>`);
});

test("REPLACE patch passes element in DOM to updated()", () => {
    let captured: Element | null = null;
    dispatch = new EventDispatch({
        u: {
            updated() {
                captured = this.el;
            },
        },
    });
    patcher = new Patcher(dispatch, new Forms());
    document.body.innerHTML = `<div live-hook="u" _ltest99="">Hello</div>`;
    patcher.handle(
        new LiveEvent("patch", [
            { Anchor: "_ltest99", Action: 1, HTML: `<div live-hook="u" _ltest99="">World</div>` },
        ]),
    );
    assert.notEqual(captured, null);
    assert.equal(captured!.textContent, "World");
    assert.equal(document.contains(captured), true);
});

test("ignores non-array payloads, missing anchors, and NOOP patches", () => {
    document.body.innerHTML = `<div _l0="">Hello</div>`;
    patcher.handle(new LiveEvent("patch", null));
    patcher.handle(
        new LiveEvent("patch", [
            { Anchor: "_l_missing", Action: 1, HTML: `<div _l_missing="">World</div>` },
            { Anchor: "_l0", Action: 0, HTML: `<div _l0="">World</div>` },
        ]),
    );
    assert.equal(document.body.innerHTML, `<div _l0="">Hello</div>`);
});

test("empty REPLACE tears down entire hook subtree in reverse order and unsubscribes handleEvent", () => {
    const events: string[] = [];
    dispatch = new EventDispatch({
        parent: {
            mounted() {
                this.handleEvent("ping", (d) => events.push(`parent-ping:${String(d)}`));
            },
            beforeDestroy: () => events.push("parent:beforeDestroy"),
            destroyed: () => events.push("parent:destroyed"),
        },
        child: {
            mounted() {
                this.handleEvent("ping", (d) => events.push(`child-ping:${String(d)}`));
            },
            beforeDestroy: () => events.push("child:beforeDestroy"),
            destroyed: () => events.push("child:destroyed"),
        },
    });
    patcher = new Patcher(dispatch, new Forms());
    document.body.innerHTML = `<div live-hook="parent" _l0=""><span live-hook="child">x</span></div>`;
    dispatch.mountSubtree(document.body);
    dispatch.handleEvent(new LiveEvent("ping", "before"));

    patcher.handle(new LiveEvent("patch", [{ Anchor: "_l0", Action: 1, HTML: "" }]));
    dispatch.handleEvent(new LiveEvent("ping", "after"));

    assert.equal(document.body.innerHTML, "");
    assert.deepEqual(events, [
        "parent-ping:before",
        "child-ping:before",
        "child:beforeDestroy",
        "parent:beforeDestroy",
        "child:destroyed",
        "parent:destroyed",
    ]);
});

test("same-hook REPLACE migrates subscriptions without remounting", () => {
    let mounts = 0;
    let pings = 0;
    dispatch = new EventDispatch({
        box: {
            mounted() {
                mounts++;
                this.handleEvent("p", () => pings++);
            },
        },
    });
    patcher = new Patcher(dispatch, new Forms());
    document.body.innerHTML = `<div live-hook="box" _l0="">1</div>`;
    dispatch.mountSubtree(document.body);
    patcher.handle(
        new LiveEvent("patch", [
            { Anchor: "_l0", Action: 1, HTML: `<div live-hook="box" _l0="">2</div>` },
        ]),
    );
    dispatch.handleEvent(new LiveEvent("p", null));
    assert.equal(mounts, 1);
    assert.equal(pings, 1);

    // Removing the migrated node still cleans up the migrated subscription.
    patcher.handle(new LiveEvent("patch", [{ Anchor: "_l0", Action: 1, HTML: "" }]));
    dispatch.handleEvent(new LiveEvent("p", null));
    assert.equal(pings, 1);
});

test("SVG child patches preserve SVG namespaceURI", () => {
    document.body.innerHTML = `<svg _l_svg=""><circle _l_c="" r="5"></circle></svg>`;
    patcher.handle(
        new LiveEvent("patch", [
            { Anchor: "_l_c", Action: 1, HTML: `<circle _l_c="" r="10"></circle>` },
            { Anchor: "_l_svg", Action: 2, HTML: `<rect _l_r="" width="2" height="2"></rect>` },
        ]),
    );
    const circle = document.querySelector("[_l_c]")!;
    const rect = document.querySelector("[_l_r]")!;
    assert.equal(circle.namespaceURI, "http://www.w3.org/2000/svg");
    assert.equal(circle.getAttribute("r"), "10");
    assert.equal(rect.namespaceURI, "http://www.w3.org/2000/svg");
});

test("append and prepend patches update both DOM and tracked page", () => {
    const initial = `<html _l_0=""><head _l_0_0=""></head><body _l_0_1=""><ul _l_0_1_0=""><li _l_0_1_0_0="">b</li></ul></body></html>`;
    document.body.innerHTML = `<ul _l_0_1_0=""><li _l_0_1_0_0="">b</li></ul>`;
    patcher.setPage(initial);

    patcher.handle(
        new LiveEvent("patch", [
            { Anchor: "_l_0_1_0", Action: 2, HTML: `<li _l_0_1_0_1="">c</li>` },
            { Anchor: "_l_0_1_0", Action: 3, HTML: `<li _l_0_1_0_2="">a</li>` },
        ]),
    );
    assert.equal(
        document.body.innerHTML,
        `<ul _l_0_1_0=""><li _l_0_1_0_2="">a</li><li _l_0_1_0_0="">b</li><li _l_0_1_0_1="">c</li></ul>`,
    );

    patcher.handle(
        new LiveEvent("patch", [
            {
                Anchor: "",
                Action: 4,
                HTML: `<html _l_0=""><head _l_0_0=""></head><body _l_0_1=""><ul _l_0_1_0=""><li _l_0_1_0_2="">a</li><li _l_0_1_0_0="">b</li><li _l_0_1_0_1="">c</li></ul></body></html>`,
            },
        ]),
    );
    assert.equal(
        document.body.innerHTML,
        `<ul _l_0_1_0=""><li _l_0_1_0_2="">a</li><li _l_0_1_0_0="">b</li><li _l_0_1_0_1="">c</li></ul>`,
    );
});

test("updatePage ignores patches targeting an anchor not in tracked page", () => {
    document.body.innerHTML = `<div _l0="">Hello</div>`;
    patcher.setPage(
        `<html _l_0=""><head _l_0_0=""></head><body _l_0_1=""><div _l_other="">Keep</div></body></html>`,
    );
    patcher.handle(
        new LiveEvent("patch", [{ Anchor: "_l0", Action: 1, HTML: `<div _l0="">World</div>` }]),
    );
    assert.equal(document.body.innerHTML, `<div _l0="">World</div>`);
});

test("updatePage tracks empty REPLACE removal", () => {
    const initial = `<html _l_0=""><head _l_0_0=""></head><body _l_0_1=""><p _l_0_1_0="">gone</p></body></html>`;
    document.body.innerHTML = `<p _l_0_1_0="">gone</p>`;
    patcher.setPage(initial);

    patcher.handle(new LiveEvent("patch", [{ Anchor: "_l_0_1_0", Action: 1, HTML: "" }]));
    assert.equal(document.body.innerHTML, "");

    patcher.handle(
        new LiveEvent("patch", [
            {
                Anchor: "",
                Action: 4,
                HTML: `<html _l_0=""><head _l_0_0=""></head><body _l_0_1=""></body></html>`,
            },
        ]),
    );
    assert.equal(document.body.innerHTML, "");
});
