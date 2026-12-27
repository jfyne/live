import { EventDispatch, LiveEvent } from "./event";
import { Patch } from "./patch";

const page = (body: string) =>
    `<html _l_0=""><head _l_0_0=""><title _l_0_0_0="">t</title></head><body live-rendered="" _l_0_1="">${body}</body></html>`;

const patch = (Anchor: string, Action: number, HTML: string) =>
    Patch.handle(new LiveEvent("patch", [{ Anchor, Action, HTML }]));

const sync = (body: string) => patch("", 4, page(body));

// show puts a page in the browser. When known the server has described it.
function show(body: string, known: boolean = true) {
    document.body.innerHTML = body;
    (Patch as any).page = null;
    if (known) {
        Patch.setPage(page(body));
    }
}

beforeEach(() => {
    EventDispatch.init({});
    document.body.setAttribute("_l_0_1", "");
});

const p = (n: number, text: string, attrs = "") => `<p ${attrs}_l_0_1_${n}="">${text}</p>`;

test("changes only what differs", () => {
    show(p(0, "a") + p(1, "b"));
    const [first, second] = Array.from(document.body.children);
    sync(p(0, "a") + p(1, "B"));
    expect(document.body.innerHTML).toEqual(p(0, "a") + p(1, "B"));
    expect(document.body.children[0]).toBe(first);
    expect(document.body.children[1]).not.toBe(second);
});

test("adds and removes elements", () => {
    show(p(0, "a"));
    sync(p(0, "a") + p(1, "b") + p(2, "c"));
    expect(document.body.innerHTML).toEqual(p(0, "a") + p(1, "b") + p(2, "c"));
    sync(p(0, "a"));
    expect(document.body.innerHTML).toEqual(p(0, "a"));
});

test("compares with the page after the patches it has had", () => {
    show(p(0, "a"));
    patch("_l_0_1_0", 1, p(0, "b"));
    sync(p(0, "a"));
    expect(document.body.innerHTML).toEqual(p(0, "a"));
});

test("keeps what other scripts changed in elements that are the same", () => {
    const chart = `<div id="chart" _l_0_1_0=""></div>`;
    show(chart + p(1, "a"));
    const el = document.querySelector("#chart")!;
    el.innerHTML = "<svg></svg>";
    el.setAttribute("style", "height: 1px");
    sync(chart + p(1, "b"));
    expect(document.querySelector("#chart svg")).not.toBeNull();
    expect(document.body.lastElementChild!.textContent).toEqual("b");
});

test("leaves elements the server does not fully know", () => {
    const list = (mode: string, items: string) => `<ul live-update="${mode}" _l_0_1_0="">${items}</ul>`;
    for (const mode of ["ignore", "append", "prepend"]) {
        show(list(mode, `<li _l_0_1_0_0="">a</li>`));
        sync(list(mode, `<li _l_0_1_0_0="">b</li>`));
        expect(document.querySelector("li")!.textContent).toEqual("a");
    }
});

test("keeps typed text and focus", () => {
    const form = (label: string) =>
        `<form id="f" _l_0_1_0=""><label _l_0_1_0_0="">${label}</label><input name="i" _l_0_1_0_1=""></form>`;
    show(form("a"));
    const input = document.querySelector("input")!;
    input.value = "typed";
    input.focus();
    sync(form("b"));
    expect(document.querySelector("label")!.textContent).toEqual("b");
    expect(document.querySelector("input")).toBe(input);
    expect(document.activeElement).toBe(input);
    expect(input.value).toEqual("typed");
});

test("replaces an element when text next to its children changes", () => {
    const line = (text: string) => `<p _l_0_1_0="">${text}<b _l_0_1_0_1="">x</b></p>`;
    show(line("a "));
    sync(line("b "));
    expect(document.body.innerHTML).toEqual(line("b "));
});

test("updates text directly in the body", () => {
    show("a");
    sync("b");
    expect(document.body.innerHTML).toEqual("b");
});

test("updates head even when text directly in the body changes", () => {
    document.head.innerHTML = `<title _l_0_0_0="">old</title>`;
    show("a");
    patch("", 4, `<html _l_0=""><head _l_0_0=""><title _l_0_0_0="">new</title></head><body live-rendered="" _l_0_1="">b</body></html>`);
    expect(document.head.innerHTML).toEqual(`<title _l_0_0_0="">new</title>`);
    expect(document.body.innerHTML).toEqual("b");
});

test("replaces a different element that turns into a live-update container", () => {
    show(`<p _l_0_1_0="">Loading</p>`);
    sync(`<ul live-update="append" _l_0_1_0=""><li _l_0_1_0_0="">a</li></ul>`);
    expect(document.body.innerHTML).toEqual(`<ul live-update="append" _l_0_1_0=""><li _l_0_1_0_0="">a</li></ul>`);
});

test("skips patches for unanchored elements during sync", () => {
    document.body.innerHTML = `<div id="unanchored">old</div>`;
    Patch.setPage(`<html _l_0=""><head _l_0_0=""></head><body _l_0_1=""><div id="unanchored">old</div></body></html>`);
    sync(`<div id="unanchored">new</div>`);
    expect(document.body.innerHTML).toEqual(`<div id="unanchored">old</div>`);
});

test("syncs attribute changes and mixed text/element removals", () => {
    show(`<p class="a" _l_0_1_0="">hello <b _l_0_1_0_1="">world</b></p>`);
    sync(`<p class="b" _l_0_1_0="">goodbye</p>`);
    expect(document.body.innerHTML).toEqual(`<p class="b" _l_0_1_0="">goodbye</p>`);
});

test("starts from the DOM when the page is not known", () => {
    const button = (n: number, text: string) => `<button live-click="x" _l_0_1_${n}="">${text}</button>`;
    show(button(0, "a") + button(1, "b"), false);
    const first = document.body.children[0];
    first.setAttribute("live-click-wired", "");
    document.body.append(document.createElement("aside"));
    sync(button(0, "a") + button(1, "c"));
    expect(document.body.children[0]).toBe(first);
    expect(document.body.children[1].textContent).toEqual("c");
    expect(document.querySelector("aside")).not.toBeNull();
});
