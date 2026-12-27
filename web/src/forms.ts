type FormControl = HTMLInputElement | HTMLTextAreaElement | HTMLSelectElement;

const NON_EDITABLE_TYPES = new Set(["submit", "button", "reset", "image", "file"]);

interface FieldSnapshot {
    el: FormControl;
    name: string;
    type: string;
    value: string;
    checked: boolean;
    checkedDirty: boolean;
    selectedValues?: string[];
    focus: boolean;
    selectionStart: number | null;
    selectionEnd: number | null;
    selectionDirection: "forward" | "backward" | "none" | null;
}

/**
 * Metadata for a selected file input used for server-side validation.
 */
export interface FileInput {
    name: string;
    lastModified: number;
    size: number;
    type: string;
}

export type FormValue = string | string[] | FileInput | Record<string, FileInput[]>;
export type FormValues = Record<string, FormValue>;

function isEditableControl(el: Element): el is FormControl {
    if (!(
        el instanceof HTMLInputElement ||
        el instanceof HTMLTextAreaElement ||
        el instanceof HTMLSelectElement
    )) {
        return false;
    }
    if (el.name === "") {
        return false;
    }
    if (el instanceof HTMLInputElement && NON_EDITABLE_TYPES.has(el.type)) {
        return false;
    }
    return true;
}

function isDisabledControl(el: FormControl): boolean {
    if (el.disabled || el.matches(":disabled")) {
        return true;
    }
    // Fallback for DOM implementations (such as happy-dom) that do not
    // propagate ancestor <fieldset disabled> into :disabled.
    let fieldset = el.closest("fieldset[disabled]");
    while (fieldset !== null) {
        const firstLegend = Array.from(fieldset.children).find((c) => c.tagName === "LEGEND");
        if (!firstLegend || !firstLegend.contains(el)) {
            return true;
        }
        fieldset = fieldset.parentElement?.closest("fieldset[disabled]") ?? null;
    }
    return false;
}

function readSelection(el: FormControl): {
    selectionStart: number | null;
    selectionEnd: number | null;
    selectionDirection: "forward" | "backward" | "none" | null;
} {
    if (!(el instanceof HTMLInputElement || el instanceof HTMLTextAreaElement)) {
        return { selectionStart: null, selectionEnd: null, selectionDirection: null };
    }
    try {
        return {
            selectionStart: el.selectionStart,
            selectionEnd: el.selectionEnd,
            selectionDirection: el.selectionDirection,
        };
    } catch {
        return { selectionStart: null, selectionEnd: null, selectionDirection: null };
    }
}

function restoreSelection(el: FormControl, snap: FieldSnapshot): void {
    if (
        !snap.focus ||
        snap.selectionStart === null ||
        snap.selectionEnd === null ||
        !(el instanceof HTMLInputElement || el instanceof HTMLTextAreaElement)
    ) {
        return;
    }
    try {
        el.setSelectionRange(
            snap.selectionStart,
            snap.selectionEnd,
            snap.selectionDirection ?? undefined,
        );
    } catch {
        // Ignore input types that disallow selection ranges (e.g. number, email).
    }
}

/**
 * Instance-scoped form preservation and stateless serialization helpers.
 */
export class Forms {
    private static readonly upKey = "uploads";
    private readonly state = new Map<string, FieldSnapshot[]>();
    private readonly warnedForms = new WeakSet<HTMLFormElement>();
    private hydrating = false;

    /**
     * Report whether hydrate() is currently restoring form state (including focus).
     */
    public isHydrating(): boolean {
        return this.hydrating;
    }

    /**
     * Clear any saved form snapshots.
     */
    public reset(): void {
        this.state.clear();
    }

    /**
     * Save the state of all forms with IDs before patching the DOM.
     */
    public dehydrate(): void {
        for (const form of document.querySelectorAll("form")) {
            if (form.id === "") {
                if (!this.warnedForms.has(form)) {
                    this.warnedForms.add(form);
                    console.error("form does not have an ID. DOM updates may be affected", form);
                }
                continue;
            }

            const entries: FieldSnapshot[] = [];
            for (const el of Array.from(form.elements)) {
                if (!isEditableControl(el) || isDisabledControl(el)) {
                    continue;
                }
                const sel = readSelection(el);
                const snap: FieldSnapshot = {
                    el,
                    name: el.name,
                    type: el instanceof HTMLInputElement ? el.type : el.tagName.toLowerCase(),
                    value: el.value,
                    checked: el instanceof HTMLInputElement ? el.checked : false,
                    checkedDirty:
                        el instanceof HTMLInputElement ? el.checked !== el.defaultChecked : false,
                    focus: el === document.activeElement,
                    selectionStart: sel.selectionStart,
                    selectionEnd: sel.selectionEnd,
                    selectionDirection: sel.selectionDirection,
                };
                if (el instanceof HTMLSelectElement && el.multiple) {
                    snap.selectedValues = Array.from(el.selectedOptions, (opt) => opt.value);
                }
                entries.push(snap);
            }
            this.state.set(form.id, entries);
        }
    }

    /**
     * Restore saved form state onto controls replaced during patching.
     */
    public hydrate(): void {
        this.hydrating = true;
        try {
            for (const [formID, snapshots] of this.state) {
                const form = document.getElementById(formID);
                if (!(form instanceof HTMLFormElement)) {
                    this.state.delete(formID);
                    continue;
                }

                const formControls = Array.from(form.elements).filter(isEditableControl);
                const nameCounts = new Map<string, number>();
                for (const snap of snapshots) {
                    const index = nameCounts.get(snap.name) ?? 0;
                    nameCounts.set(snap.name, index + 1);

                    // Skip controls that were not replaced by the patch, except a
                    // user-selected radio that a partial group patch may have unchecked.
                    if (
                        snap.el.isConnected &&
                        snap.el.form === form &&
                        !(snap.type === "radio" && snap.checkedDirty && snap.checked)
                    ) {
                        continue;
                    }

                    const matches = formControls.filter((c) => c.name === snap.name);
                    if (matches.length === 0) {
                        continue;
                    }

                    let target: FormControl | undefined;
                    if (snap.type === "checkbox" || snap.type === "radio") {
                        target =
                            matches.find(
                                (m) =>
                                    m instanceof HTMLInputElement &&
                                    m.type === snap.type &&
                                    m.value === snap.value,
                            ) ?? (matches.length === 1 ? matches[0] : undefined);
                    } else {
                        target = matches[index] ?? matches[0];
                    }
                    if (!target) {
                        continue;
                    }

                    if (target instanceof HTMLInputElement) {
                        switch (target.type) {
                            case "checkbox":
                            case "radio":
                                if (snap.checkedDirty) {
                                    target.checked = snap.checked;
                                }
                                if (snap.focus) {
                                    target.focus();
                                }
                                break;
                            default:
                                target.value = snap.value;
                                if (snap.focus) {
                                    target.focus();
                                    restoreSelection(target, snap);
                                }
                                break;
                        }
                    } else if (target instanceof HTMLSelectElement) {
                        if (target.multiple && snap.selectedValues) {
                            const selected = new Set(snap.selectedValues);
                            for (const opt of target.options) {
                                opt.selected = selected.has(opt.value);
                            }
                        } else {
                            target.value = snap.value;
                        }
                        if (snap.focus) {
                            target.focus();
                        }
                    } else {
                        target.value = snap.value;
                        if (snap.focus) {
                            target.focus();
                            restoreSelection(target, snap);
                        }
                    }
                }
            }
        } finally {
            this.hydrating = false;
        }
    }

    /**
     * Serialize form inputs and file metadata into a plain object.
     */
    static serialize(form: HTMLFormElement): FormValues {
        const values: FormValues = {};
        const uploads: Record<string, FileInput[]> = {};
        let hasUploads = false;
        const formData = new FormData(form);

        formData.forEach((value, key) => {
            if (value instanceof File) {
                if (value.name === "" && value.size === 0) {
                    return;
                }
                const fi: FileInput = {
                    name: value.name,
                    type: value.type,
                    size: value.size,
                    lastModified: value.lastModified,
                };
                if (!Object.hasOwn(uploads, key)) {
                    uploads[key] = [];
                }
                uploads[key].push(fi);
                hasUploads = true;
                return;
            }

            if (!Object.hasOwn(values, key)) {
                values[key] = value;
                return;
            }
            const existing = values[key];
            if (Array.isArray(existing)) {
                existing.push(value);
            } else {
                values[key] = [existing as string, value];
            }
        });

        if (hasUploads) {
            values[this.upKey] = uploads;
        }
        return values;
    }

    /**
     * List the non-empty selected files of a form with their field names.
     */
    static files(form: HTMLFormElement): Array<{ field: string; file: File }> {
        const out: Array<{ field: string; file: File }> = [];
        new FormData(form).forEach((value, key) => {
            if (value instanceof File && (value.name !== "" || value.size > 0)) {
                out.push({ field: key, file: value });
            }
        });
        return out;
    }

    /**
     * Report whether a form contains at least one non-empty selected file.
     */
    static hasFiles(form: HTMLFormElement): boolean {
        const formData = new FormData(form);
        for (const value of formData.values()) {
            if (value instanceof File && (value.name !== "" || value.size > 0)) {
                return true;
            }
        }
        return false;
    }
}
