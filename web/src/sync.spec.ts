import assert from "node:assert/strict";
import { after, beforeEach, test } from "node:test";
import { EventDispatch, LiveEvent } from "./event.ts";
import { Forms } from "./forms.ts";
import { Patcher } from "./patch.ts";
import { setupDOM, teardownDOM } from "./test-dom.ts";

let patcher: Patcher;

const page = (body: string) =>
    `<html _l_0=""><head _l_0_0=""><title _l_0_0_0="">t</title></head><body live-rendered="" _l_0_1="">${body}</body></html>`;

const patch = (Anchor: string, Action: number, HTML: string) =>
    patcher.handle(new LiveEvent("patch", [{ Anchor, Action, HTML }]));

const sync = (body: string) => patch("", 4, page(body));

function show(body: string, known = true) {
    document.body.innerHTML = body;
    patcher.reset();
    if (known) {
        patcher.setPage(page(body));
    }
}

beforeEach(() => {
    setupDOM();
    patcher = new Patcher(new EventDispatch(), new Forms());
    document.body.setAttribute("_l_0_1", "");
});

after(teardownDOM);

const p = (n: number, text: string, attrs = "") => `<p ${attrs}_l_0_1_${n}="">${text}</p>`;

const list = (mode: string, items: string) => `<ul live-update="${mode}" _l_0_1_0="">${items}</ul>`;

const form = (label: string) =>
    `<form id="f" _l_0_1_0=""><label _l_0_1_0_0="">${label}</label><input name="i" _l_0_1_0_1=""></form>`;

const line = (text: string) => `<p _l_0_1_0="">${text}<b _l_0_1_0_1="">x</b></p>`;

const button = (n: number, text: string) =>
    `<button live-click="x" _l_0_1_${n}="">${text}</button>`;

test("changes only what differs", () => {
    show(p(0, "a") + p(1, "b"));
    const [first, second] = Array.from(document.body.children);
    sync(p(0, "a") + p(1, "B"));
    assert.equal(document.body.innerHTML, p(0, "a") + p(1, "B"));
    assert.equal(document.body.children[0], first);
    assert.notEqual(document.body.children[1], second);
});

test("adds and removes elements", () => {
    show(p(0, "a"));
    sync(p(0, "a") + p(1, "b") + p(2, "c"));
    assert.equal(document.body.innerHTML, p(0, "a") + p(1, "b") + p(2, "c"));
    sync(p(0, "a"));
    assert.equal(document.body.innerHTML, p(0, "a"));
});

test("compares with the page after the patches it has had", () => {
    show(p(0, "a"));
    patch("_l_0_1_0", 1, p(0, "b"));
    sync(p(0, "a"));
    assert.equal(document.body.innerHTML, p(0, "a"));
});

test("keeps what other scripts changed in elements that are the same", () => {
    const chart = `<div id="chart" _l_0_1_0=""></div>`;
    show(chart + p(1, "a"));
    const el = document.querySelector("#chart")!;
    el.innerHTML = "<svg></svg>";
    el.setAttribute("style", "height: 1px");
    sync(chart + p(1, "b"));
    assert.notEqual(document.querySelector("#chart svg"), null);
    assert.equal(document.body.lastElementChild!.textContent, "b");
});

test("leaves elements the server does not fully know", () => {
    for (const mode of ["ignore", "append", "prepend"]) {
        show(list(mode, `<li _l_0_1_0_0="">a</li>`));
        sync(list(mode, `<li _l_0_1_0_0="">b</li>`));
        assert.equal(document.querySelector("li")!.textContent, "a");
    }
});

test("keeps typed text and focus", () => {
    show(form("a"));
    const input = document.querySelector("input")!;
    input.value = "typed";
    input.focus();
    sync(form("b"));
    assert.equal(document.querySelector("label")!.textContent, "b");
    assert.equal(document.querySelector("input"), input);
    assert.equal(document.activeElement, input);
    assert.equal(input.value, "typed");
});

test("replaces an element when text next to its children changes", () => {
    show(line("a "));
    sync(line("b "));
    assert.equal(document.body.innerHTML, line("b "));
});

test("updates text directly in the body", () => {
    show("a");
    sync("b");
    assert.equal(document.body.innerHTML, "b");
});

test("updates head even when text directly in the body changes", () => {
    document.head.innerHTML = `<title _l_0_0_0="">old</title>`;
    show("a");
    patch(
        "",
        4,
        `<html _l_0=""><head _l_0_0=""><title _l_0_0_0="">new</title></head><body live-rendered="" _l_0_1="">b</body></html>`,
    );
    assert.equal(document.head.innerHTML, `<title _l_0_0_0="">new</title>`);
    assert.equal(document.body.innerHTML, "b");
});

test("replaces a different element that turns into a live-update container", () => {
    show(`<p _l_0_1_0="">Loading</p>`);
    sync(`<ul live-update="append" _l_0_1_0=""><li _l_0_1_0_0="">a</li></ul>`);
    assert.equal(
        document.body.innerHTML,
        `<ul live-update="append" _l_0_1_0=""><li _l_0_1_0_0="">a</li></ul>`,
    );
});

test("skips patches for unanchored elements during sync", () => {
    document.body.innerHTML = `<div id="unanchored">old</div>`;
    patcher.setPage(
        `<html _l_0=""><head _l_0_0=""></head><body _l_0_1=""><div id="unanchored">old</div></body></html>`,
    );
    sync(`<div id="unanchored">new</div>`);
    assert.equal(document.body.innerHTML, `<div id="unanchored">old</div>`);
});

test("syncs attribute changes and mixed text/element removals", () => {
    show(`<p class="a" _l_0_1_0="">hello <b _l_0_1_0_1="">world</b></p>`);
    sync(`<p class="b" _l_0_1_0="">goodbye</p>`);
    assert.equal(document.body.innerHTML, `<p class="b" _l_0_1_0="">goodbye</p>`);
});

test("starts from the DOM when the page is not known", () => {
    show(button(0, "a") + button(1, "b"), false);
    const first = document.body.children[0];
    first.setAttribute("live-click-wired", "");
    document.body.append(document.createElement("aside"));
    sync(button(0, "a") + button(1, "c"));
    assert.equal(document.body.children[0], first);
    assert.equal(document.body.children[1].textContent, "c");
    assert.notEqual(document.querySelector("aside"), null);
});
