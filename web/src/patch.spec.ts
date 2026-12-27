import { Patch } from "./patch";
import { LiveEvent, EventDispatch } from "./event";

beforeEach(() => {
    document.head.innerHTML = "";
    document.body.innerHTML = "";
    (Patch as any).page = null;
    EventDispatch.init({});
});

test("simple replace", () => {
    document.body.innerHTML = `<div _l0="">Hello</div>`;
    const event = new LiveEvent("patch", [
        {
            Anchor: "_l0",
            Action: 1,
            HTML: `<div _l0="">World</div>`,
        },
    ]);

    Patch.handle(event);
    expect(document.body.innerHTML).toEqual(`<div _l0="">World</div>`);
});

test("double update", () => {
    document.body.innerHTML = `<div _l0="">Hello</div><div _l1="">World</div>`;
    const p = new LiveEvent("patch", [
        {
            Anchor: "_l0",
            Action: 1,
            HTML: `<div _l0="">World</div>`,
        },
        {
            Anchor: "_l1",
            Action: 1,
            HTML: `<div _l1="">Hello</div>`,
        },
    ]);
    Patch.handle(p);
    expect(document.body.innerHTML).toEqual(`<div _l0="">World</div><div _l1="">Hello</div>`);
});

test("nested update", () => {
    document.body.innerHTML = `<form id="test" _l0=""><input type="text" _l01=""></form>`;
    const p = new LiveEvent("patch", [
        {
            Anchor: "_l0",
            Action: 3,
            HTML: `<div _l01="">Error</div>`,
        },
    ]);
    Patch.handle(p);

    expect(document.body.innerHTML).toEqual(
        `<form id="test" _l0=""><div _l01="">Error</div><input type="text" _l01=""></form>`
    );
});

test("head update", () => {
    document.head.innerHTML = `<title _l0="">1</title>`;
    const p = new LiveEvent("patch", [
        {
            Anchor: "_l0",
            Action: 1,
            HTML: `<title _l0="">2</title>`,
        },
    ]);
    Patch.handle(p);

    expect(document.head.innerHTML).toEqual(`<title _l0="">2</title>`);
});

test("REPLACE patch passes element that is still in the DOM to updated()", () => {
    const anchor = "_ltest99";

    document.body.innerHTML = `<div ${anchor}="">Hello</div>`;

    let capturedElement: Element | null = null;
    const originalUpdated = EventDispatch.updated;
    EventDispatch.updated = function(element: Element) {
        capturedElement = element;
        originalUpdated.call(EventDispatch, element);
    };

    Patch.handle(new LiveEvent("patch", [
        {
            Anchor: anchor,
            Action: 1,
            HTML: `<div ${anchor}="">World</div>`,
        },
    ]));

    EventDispatch.updated = originalUpdated;

    expect(capturedElement).not.toBeNull();
    expect(capturedElement!.textContent).toBe("World");
    expect(document.contains(capturedElement)).toBe(true);
});

test("ignores patches whose anchor is not in the DOM", () => {
    document.body.innerHTML = `<div _l0="">Hello</div>`;
    Patch.handle(new LiveEvent("patch", [{ Anchor: "_l_missing", Action: 1, HTML: `<div _l_missing="">World</div>` }]));
    expect(document.body.innerHTML).toEqual(`<div _l0="">Hello</div>`);
});

test("NOOP patch leaves element unchanged", () => {
    document.body.innerHTML = `<div _l0="">Hello</div>`;
    Patch.handle(new LiveEvent("patch", [{ Anchor: "_l0", Action: 0, HTML: `<div _l0="">World</div>` }]));
    expect(document.body.innerHTML).toEqual(`<div _l0="">Hello</div>`);
});

test("empty REPLACE removes element and calls destroy hooks", () => {
    const events: string[] = [];
    EventDispatch.init({
        rm: {
            beforeDestroy: () => events.push("beforeDestroy"),
            destroyed: () => events.push("destroyed"),
        },
    });
    document.body.innerHTML = `<div live-hook="rm" _l0="">Bye</div>`;
    Patch.handle(new LiveEvent("patch", [{ Anchor: "_l0", Action: 1, HTML: "" }]));
    expect(document.body.innerHTML).toEqual("");
    expect(events).toEqual(["beforeDestroy", "destroyed"]);
});

test("append and prepend patches update both DOM and tracked page", () => {
    const initial = `<html _l_0=""><head _l_0_0=""></head><body _l_0_1=""><ul _l_0_1_0=""><li _l_0_1_0_0="">b</li></ul></body></html>`;
    document.body.innerHTML = `<ul _l_0_1_0=""><li _l_0_1_0_0="">b</li></ul>`;
    Patch.setPage(initial);

    Patch.handle(new LiveEvent("patch", [
        { Anchor: "_l_0_1_0", Action: 2, HTML: `<li _l_0_1_0_1="">c</li>` },
        { Anchor: "_l_0_1_0", Action: 3, HTML: `<li _l_0_1_0_2="">a</li>` },
    ]));
    expect(document.body.innerHTML).toEqual(
        `<ul _l_0_1_0=""><li _l_0_1_0_2="">a</li><li _l_0_1_0_0="">b</li><li _l_0_1_0_1="">c</li></ul>`
    );

    // Syncing back to the same final page should be a no-op because updatePage tracked append/prepend.
    Patch.handle(new LiveEvent("patch", [
        {
            Anchor: "",
            Action: 4,
            HTML: `<html _l_0=""><head _l_0_0=""></head><body _l_0_1=""><ul _l_0_1_0=""><li _l_0_1_0_2="">a</li><li _l_0_1_0_0="">b</li><li _l_0_1_0_1="">c</li></ul></body></html>`,
        },
    ]));
    expect(document.body.innerHTML).toEqual(
        `<ul _l_0_1_0=""><li _l_0_1_0_2="">a</li><li _l_0_1_0_0="">b</li><li _l_0_1_0_1="">c</li></ul>`
    );
});

test("updatePage ignores patches targeting an anchor not in tracked page", () => {
    document.body.innerHTML = `<div _l0="">Hello</div>`;
    Patch.setPage(`<html _l_0=""><head _l_0_0=""></head><body _l_0_1=""><div _l_other="">Keep</div></body></html>`);
    Patch.handle(new LiveEvent("patch", [{ Anchor: "_l0", Action: 1, HTML: `<div _l0="">World</div>` }]));
    expect(document.body.innerHTML).toEqual(`<div _l0="">World</div>`);
});

test("updatePage tracks empty REPLACE removal", () => {
    const initial = `<html _l_0=""><head _l_0_0=""></head><body _l_0_1=""><p _l_0_1_0="">gone</p></body></html>`;
    document.body.innerHTML = `<p _l_0_1_0="">gone</p>`;
    Patch.setPage(initial);

    Patch.handle(new LiveEvent("patch", [{ Anchor: "_l_0_1_0", Action: 1, HTML: "" }]));
    expect(document.body.innerHTML).toEqual("");

    // Syncing to empty body should be a no-op because updatePage removed the node.
    Patch.handle(new LiveEvent("patch", [
        { Anchor: "", Action: 4, HTML: `<html _l_0=""><head _l_0_0=""></head><body _l_0_1=""></body></html>` },
    ]));
    expect(document.body.innerHTML).toEqual("");
});
