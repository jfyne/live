import { Forms } from "./forms";

beforeEach(() => {
    document.body.innerHTML = "";
});

test("dehydrate and hydrate preserve values, focus, checkboxes, numeric IDs, and handle missing forms", () => {
    const errSpy = jest.spyOn(console, "error").mockImplementation(() => {});

    document.body.innerHTML = `
        <form id="no-id-removed"></form>
        <form></form>
        <form id="123">
            <input name="username" type="text" value="alice" />
            <input name="agree" type="checkbox" value="on" checked />
            <input name="custom" type="checkbox" value="yes" checked />
            <input name="avatar" type="file" />
            <input name="gone" type="text" value="bye" />
        </form>
    `;
    const input = document.querySelector(
        '[name="username"]'
    ) as HTMLInputElement;
    input.focus();

    Forms.dehydrate();
    expect(errSpy).toHaveBeenCalledTimes(1);

    // Replace DOM with fresh empty form using numeric ID, drop removed form and gone input.
    document.body.innerHTML = `
        <form id="123">
            <input name="username" type="text" value="" />
            <input name="agree" type="checkbox" value="on" />
            <input name="custom" type="checkbox" value="yes" />
            <input name="avatar" type="file" />
        </form>
    `;

    Forms.hydrate();

    const restored = document.querySelector(
        '[name="username"]'
    ) as HTMLInputElement;
    expect(restored.value).toBe("alice");
    expect(document.activeElement).toBe(restored);
    expect(
        (document.querySelector('[name="agree"]') as HTMLInputElement).checked
    ).toBe(true);
    expect(
        (document.querySelector('[name="custom"]') as HTMLInputElement).checked
    ).toBe(true);

    errSpy.mockRestore();
});

test("serialize handles single values, repeated values, files, and ignores empty unselected files", () => {
    const form = document.createElement("form");
    form.innerHTML = `
        <input name="single" value="a" />
        <input name="multi" value="1" />
        <input name="multi" value="2" />
        <input name="multi" value="3" />
    `;
    expect(Forms.serialize(form)).toEqual({
        single: "a",
        multi: ["1", "2", "3"],
    });
    expect(Forms.hasFiles(form)).toBe(false);

    // Mock FormData to include both an empty unselected File and real Files.
    const realFile1 = new File(["hello"], "a.txt", { type: "text/plain" });
    const realFile2 = new File(["world"], "b.txt", { type: "text/plain" });
    const emptyFile = new File([], "");
    const origFD = window.FormData;
    (window as any).FormData = class {
        forEach(cb: (v: any, k: string) => void) {
            cb(emptyFile, "empty");
            cb(realFile1, "docs");
            cb(realFile2, "docs");
            cb("ok", "note");
        }
    };
    try {
        expect(Forms.hasFiles(form)).toBe(true);
        expect(Forms.serialize(form)).toEqual({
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
        (window as any).FormData = origFD;
    }

    // Only empty unselected file -> hasFiles is false.
    (window as any).FormData = class {
        forEach(cb: (v: any, k: string) => void) {
            cb(emptyFile, "empty");
        }
    };
    try {
        expect(Forms.hasFiles(form)).toBe(false);
    } finally {
        (window as any).FormData = origFD;
    }
});
