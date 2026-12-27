import assert from "node:assert/strict";
import { after, beforeEach, test } from "node:test";
import { Forms } from "./forms.ts";
import { setupDOM, teardownDOM } from "./test-dom.ts";

beforeEach(() => {
    setupDOM();
});

after(teardownDOM);

test("dehydrate and hydrate preserve values, caret, unchecked checkboxes, radios, select, and special names", (t) => {
    const errSpy = t.mock.method(console, "error", () => {});
    const forms = new Forms();

    document.body.innerHTML = `
        <form id="no-id-removed"></form>
        <form id="anon"></form>
        <form id="123">
            <input name="user[email]" type="text" value="alice@example.com" />
            <input name="agree" type="checkbox" value="on" checked />
            <input name="keep" type="checkbox" value="yes" />
            <input name="choice" type="radio" value="a" checked />
            <input name="choice" type="radio" value="b" />
            <select name="role">
                <option value="user">User</option>
                <option value="admin" selected>Admin</option>
            </select>
            <input name="avatar" type="file" />
        </form>
    `;
    // User modifies checkboxes/radios so checked !== defaultChecked.
    document.querySelector<HTMLInputElement>('[name="agree"]')!.checked = false;
    document.querySelector<HTMLInputElement>('[name="keep"]')!.checked = true;
    document.querySelector<HTMLInputElement>('[name="choice"][value="a"]')!.checked = false;
    document.querySelector<HTMLInputElement>('[name="choice"][value="b"]')!.checked = true;

    // Replace second form with an ID-less form and dehydrate twice: warns only once per element.
    const anon = document.createElement("form");
    document.body.appendChild(anon);
    forms.dehydrate();
    forms.dehydrate();
    assert.equal(errSpy.mock.calls.length, 1);

    const email = document.querySelector<HTMLInputElement>('[name="user[email]"]')!;
    email.focus();
    email.setSelectionRange(2, 5);
    forms.dehydrate();

    // Replace DOM with fresh server-rendered form where values/checks differ.
    document.body.innerHTML = `
        <form id="123">
            <input name="user[email]" type="text" value="" />
            <input name="agree" type="checkbox" value="on" checked />
            <input name="keep" type="checkbox" value="yes" />
            <input name="choice" type="radio" value="a" checked />
            <input name="choice" type="radio" value="b" />
            <select name="role">
                <option value="user" selected>User</option>
                <option value="admin">Admin</option>
            </select>
            <input name="avatar" type="file" />
        </form>
    `;

    forms.hydrate();

    const restoredEmail = document.querySelector<HTMLInputElement>('[name="user[email]"]')!;
    assert.equal(restoredEmail.value, "alice@example.com");
    assert.equal(document.activeElement, restoredEmail);
    assert.equal(restoredEmail.selectionStart, 2);
    assert.equal(restoredEmail.selectionEnd, 5);
    assert.equal(document.querySelector<HTMLInputElement>('[name="agree"]')!.checked, false);
    assert.equal(document.querySelector<HTMLInputElement>('[name="keep"]')!.checked, true);
    assert.equal(
        document.querySelector<HTMLInputElement>('[name="choice"][value="a"]')!.checked,
        false,
    );
    assert.equal(
        document.querySelector<HTMLInputElement>('[name="choice"][value="b"]')!.checked,
        true,
    );
    assert.equal(document.querySelector<HTMLSelectElement>('[name="role"]')!.value, "admin");
});

test("hydrate skips controls untouched by the patch", () => {
    const forms = new Forms();
    document.body.innerHTML = `<form id="f"><input id="i" name="q" value="old" /></form>`;
    forms.dehydrate();
    const input = document.getElementById("i") as HTMLInputElement;
    // Simulate a script or server change without replacing the node.
    input.value = "cleared";
    forms.hydrate();
    assert.equal(input.value, "cleared");
});

test("hydrate respects server updates to untouched checkboxes, disabled fields, and non-editable inputs", () => {
    const forms = new Forms();
    document.body.innerHTML = `
        <form id="f">
            <input id="c" type="checkbox" name="t" value="1" />
            <input id="d" name="total" disabled value="10" />
            <input id="s" type="submit" name="go" value="Save" />
            <input id="b" type="button" name="btn" value="Old" />
            <input id="r" type="reset" name="rst" value="Reset" />
        </form>
    `;
    forms.dehydrate();

    document.body.innerHTML = `
        <form id="f">
            <input id="c" type="checkbox" name="t" value="1" checked />
            <input id="d" name="total" disabled value="25" />
            <input id="s" type="submit" name="go" value="Saved" />
            <input id="b" type="button" name="btn" value="New" />
            <input id="r" type="reset" name="rst" value="Clear" />
        </form>
    `;
    forms.hydrate();

    assert.equal((document.getElementById("c") as HTMLInputElement).checked, true);
    assert.equal((document.getElementById("d") as HTMLInputElement).value, "25");
    assert.equal((document.getElementById("s") as HTMLInputElement).value, "Saved");
    assert.equal((document.getElementById("b") as HTMLInputElement).value, "New");
    assert.equal((document.getElementById("r") as HTMLInputElement).value, "Clear");
});

test("hydrate preserves script-updated hidden inputs", () => {
    const forms = new Forms();
    document.body.innerHTML = `<form id="f"><input id="i" type="hidden" name="rating" value="0" /></form>`;
    (document.getElementById("i") as HTMLInputElement).value = "4";
    forms.dehydrate();

    document.body.innerHTML = `<form id="f"><input id="i" type="hidden" name="rating" value="0" class="x" /></form>`;
    forms.hydrate();
    assert.equal((document.getElementById("i") as HTMLInputElement).value, "4");
});

test("hydrate preserves typed text when the server disables the field", () => {
    const forms = new Forms();
    document.body.innerHTML = `<form id="f"><input id="i" name="q" value="" /></form>`;
    (document.getElementById("i") as HTMLInputElement).value = "typed";
    forms.dehydrate();

    document.body.innerHTML = `<form id="f"><input id="i" name="q" disabled value="" /></form>`;
    forms.hydrate();
    assert.equal((document.getElementById("i") as HTMLInputElement).value, "typed");
});

test("hydrate respects server updates inside disabled fieldsets but keeps first-legend controls", () => {
    const forms = new Forms();
    document.body.innerHTML = `
        <form id="f">
            <fieldset disabled>
                <legend><input id="l" name="title" value="old" /></legend>
                <input id="i" name="q" value="10" />
            </fieldset>
        </form>
    `;
    (document.getElementById("l") as HTMLInputElement).value = "edited";
    forms.dehydrate();

    document.body.innerHTML = `
        <form id="f">
            <fieldset disabled>
                <legend><input id="l" name="title" value="old" class="x" /></legend>
                <input id="i" name="q" value="25" />
            </fieldset>
        </form>
    `;
    forms.hydrate();
    assert.equal((document.getElementById("i") as HTMLInputElement).value, "25");
    assert.equal((document.getElementById("l") as HTMLInputElement).value, "edited");
});

test("hydrate restores user-selected radio after partial group replacement", () => {
    const forms = new Forms();
    document.body.innerHTML = `
        <form id="f">
            <span id="wrap"><input id="a" type="radio" name="r" value="a" checked /></span>
            <input id="b" type="radio" name="r" value="b" />
        </form>
    `;
    const a = document.getElementById("a") as HTMLInputElement;
    const b = document.getElementById("b") as HTMLInputElement;
    a.checked = false;
    b.checked = true;
    forms.dehydrate();

    // Replace only radio A with server-checked markup and simulate browser unchecking B.
    const tmpl = document.createElement("template");
    tmpl.innerHTML = `<input id="a" type="radio" name="r" value="a" checked class="x" />`;
    a.replaceWith(tmpl.content.firstChild!);
    b.checked = false;

    forms.hydrate();
    assert.equal((document.getElementById("a") as HTMLInputElement).checked, false);
    assert.equal(b.checked, true);
});

test("hydrate skips untouched external form controls and exposes isHydrating during focus restore", () => {
    const forms = new Forms();
    document.body.innerHTML = `
        <form id="f"><input name="q" id="i" /></form>
        <input form="f" name="q" id="o" />
    `;
    const i = document.getElementById("i") as HTMLInputElement;
    const o = document.getElementById("o") as HTMLInputElement;
    i.value = "inside";
    o.value = "outside";
    forms.dehydrate();
    forms.hydrate();
    assert.equal(i.value, "inside");
    assert.equal(o.value, "outside");

    i.focus();
    forms.dehydrate();
    document.body.innerHTML = `<form id="f"><input name="q" id="i" class="x" /></form>`;
    const newI = document.getElementById("i") as HTMLInputElement;
    let duringFocus: boolean | undefined;
    newI.addEventListener("focus", () => {
        duringFocus = forms.isHydrating();
    });
    assert.equal(forms.isHydrating(), false);
    forms.hydrate();
    assert.equal(duringFocus, true);
    assert.equal(forms.isHydrating(), false);
    assert.equal(document.activeElement, newI);
});

test("serialize handles single values, repeated values, files, and ignores empty unselected files", () => {
    const form = document.createElement("form");
    form.innerHTML = `
        <input name="single" value="a" />
        <input name="multi" value="1" />
        <input name="multi" value="2" />
        <input name="multi" value="3" />
    `;
    assert.deepEqual(Forms.serialize(form), {
        single: "a",
        multi: ["1", "2", "3"],
    });
    assert.equal(Forms.hasFiles(form), false);

    const realFile1 = new File(["hello"], "a.txt", { type: "text/plain" });
    const realFile2 = new File(["world"], "b.txt", { type: "text/plain" });
    const emptyFile = new File([], "");
    const origFD = globalThis.FormData;

    (globalThis as Record<string, unknown>).FormData = class {
        forEach(cb: (v: FormDataEntryValue, k: string) => void): void {
            cb(emptyFile, "empty");
            cb(realFile1, "docs");
            cb(realFile2, "docs");
            cb("ok", "note");
        }
        *values(): IterableIterator<FormDataEntryValue> {
            yield emptyFile;
            yield realFile1;
            yield realFile2;
            yield "ok";
        }
    };
    try {
        assert.equal(Forms.hasFiles(form), true);
        assert.deepEqual(Forms.serialize(form), {
            note: "ok",
            uploads: {
                docs: [
                    {
                        name: "a.txt",
                        type: "text/plain",
                        size: 5,
                        lastModified: realFile1.lastModified,
                    },
                    {
                        name: "b.txt",
                        type: "text/plain",
                        size: 5,
                        lastModified: realFile2.lastModified,
                    },
                ],
            },
        });
    } finally {
        globalThis.FormData = origFD;
    }

    (globalThis as Record<string, unknown>).FormData = class {
        *values(): IterableIterator<FormDataEntryValue> {
            yield emptyFile;
        }
    };
    try {
        assert.equal(Forms.hasFiles(form), false);
    } finally {
        globalThis.FormData = origFD;
    }
});
