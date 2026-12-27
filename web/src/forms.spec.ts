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
            <input name="agree" type="checkbox" value="on" />
            <input name="keep" type="checkbox" value="yes" checked />
            <input name="choice" type="radio" value="a" />
            <input name="choice" type="radio" value="b" checked />
            <select name="role">
                <option value="user">User</option>
                <option value="admin" selected>Admin</option>
            </select>
            <input name="avatar" type="file" />
        </form>
    `;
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
