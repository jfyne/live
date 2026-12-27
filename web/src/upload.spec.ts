import assert from "node:assert/strict";
import { test } from "node:test";
import { LiveEvent } from "./event.ts";
import { EventUpload, Uploader, type UploadTransport } from "./upload.ts";

const chunk = 1024;

interface Frame {
    ref: number;
    content: Uint8Array;
}

function makeTransport(size: number | undefined = chunk): {
    transport: UploadTransport;
    sent: LiveEvent[];
    frames: Frame[];
    setReady(ready: boolean): void;
} {
    const sent: LiveEvent[] = [];
    const frames: Frame[] = [];
    let ready = true;
    const transport: UploadTransport = {
        uploadChunkSize: () => (ready ? size : undefined),
        send: (ev) => sent.push(ev),
        sendBinary: (data) => {
            if (!ready) {
                return false;
            }
            const view = new DataView(data.buffer, data.byteOffset, data.byteLength);
            frames.push({ ref: view.getUint32(0), content: data.slice(4) });
            return true;
        },
    };
    return {
        transport,
        sent,
        frames,
        setReady: (r) => {
            ready = r;
        },
    };
}

// Let pending file reads and sends run.
async function settle(): Promise<void> {
    for (let i = 0; i < 20; i++) {
        await new Promise((r) => setTimeout(r, 0));
    }
}

function text(frames: Frame[], ref: number): string {
    return frames
        .filter((f) => f.ref === ref)
        .map((f) => new TextDecoder().decode(f.content))
        .join("");
}

function refs(ev: LiveEvent): number[] {
    return (ev.data as { files: Array<{ ref: number }> }).files.map((f) => f.ref);
}

test("uploads in chunks within the ack window and resolves when every file is done", async () => {
    const { transport, sent, frames } = makeTransport();
    const uploader = new Uploader(transport);
    assert.equal(uploader.status(), "ready");

    const bigText = "abcdefghijklmnopqrstuvwxyz0123456789".repeat(300);
    const big = new File([bigText], "big.txt", { type: "text/plain", lastModified: 1000 });
    const small = new File(["hey"], "small.txt");
    let resolved = false;
    const done = uploader
        .upload([
            { field: "docs", file: big },
            { field: "docs", file: small },
        ])
        .then(() => {
            resolved = true;
        });

    assert.equal(sent.length, 1);
    assert.equal(sent[0].typ, EventUpload);
    assert.equal(sent[0].id, 0);
    const start = sent[0].data as { op: string; files: Array<Record<string, unknown>> };
    assert.equal(start.op, "start");
    assert.deepEqual(
        start.files.map((f) => [f.field, f.name, f.size, f.type]),
        [
            ["docs", "big.txt", 10800, "text/plain"],
            ["docs", "small.txt", 3, ""],
        ],
    );
    assert.equal(start.files[0].lastModified, 1000);
    const [bigRef, smallRef] = refs(sent[0]);

    // Only four chunks go out before the server acks any.
    await settle();
    assert.equal(frames.length, 4);
    assert.ok(frames.every((f) => f.ref === bigRef && f.content.byteLength === chunk));

    uploader.handle({ ref: bigRef, bytes: 2 * chunk });
    await settle();
    assert.equal(frames.length, 6);

    uploader.handle({ ref: bigRef, bytes: 6 * chunk });
    await settle();
    uploader.handle({ ref: bigRef, bytes: 10800 });
    await settle();
    assert.equal(text(frames, bigRef), bigText);
    assert.equal(text(frames, smallRef), "hey");
    assert.equal(resolved, false);
    uploader.handle({ ref: bigRef, bytes: 10800, done: true });
    await settle();
    assert.equal(resolved, false);
    uploader.handle({ ref: smallRef, bytes: 3, done: true });
    await done;
    assert.equal(resolved, true);

    // Replies for finished batches are ignored.
    uploader.handle({ ref: smallRef, error: "late" });
    uploader.handle(null);
    uploader.handle("nonsense");
    assert.equal(sent.length, 1);
});

test("the ack window bounds a whole batch of small files", async () => {
    const { transport, sent, frames } = makeTransport();
    const uploader = new Uploader(transport);
    const files = Array.from({ length: 8 }, (_, i) => ({
        field: "docs",
        file: new File(["x".repeat(chunk)], `f${i}`),
    }));
    const p = uploader.upload(files);
    await settle();
    // Four chunks of window across the batch, one chunk per file.
    assert.equal(frames.length, 4);
    for (const ref of refs(sent[0])) {
        uploader.handle({ ref, bytes: chunk, done: true });
        await settle();
    }
    await p;
    assert.equal(frames.length, 8);
});

test("the ack window counts frames, so tiny files cannot flood the connection", async () => {
    const { transport, sent, frames } = makeTransport();
    const uploader = new Uploader(transport);
    // 20 bytes in all: a window counted in bytes would send every frame.
    const files = Array.from({ length: 10 }, (_, i) => ({
        field: "docs",
        file: new File(["hi"], `f${i}`),
    }));
    const p = uploader.upload(files);
    await settle();
    assert.equal(frames.length, 4);
    const all = refs(sent[0]);
    // A partial ack of the batch opens the window by as many frames.
    uploader.handle({ ref: all[0], bytes: 2, done: true });
    await settle();
    assert.equal(frames.length, 5);
    for (const ref of all.slice(1)) {
        uploader.handle({ ref, bytes: 2, done: true });
        await settle();
    }
    // The refs resolve in the order the files were given, for the submit.
    assert.deepEqual(await p, all);
    assert.equal(frames.length, 10);
});

test("a refused submit is reported to its watcher, and an acked one is forgotten", () => {
    const { transport } = makeTransport();
    const uploader = new Uploader(transport);
    const refused: string[] = [];
    uploader.watchSubmit(7, (err) => refused.push(err.message));
    uploader.watchSubmit(8, (err) => refused.push(err.message));
    uploader.submitAcked(8);
    uploader.handle({ submit: 8, error: "late" });
    uploader.handle({ submit: 7, error: "a.png: upload cancelled" });
    uploader.handle({ submit: 7, error: "again" });
    assert.deepEqual(refused, ["a.png: upload cancelled"]);

    // A lost connection forgets every watch: its submits are never answered.
    uploader.watchSubmit(9, (err) => refused.push(err.message));
    uploader.connectionLost();
    uploader.handle({ submit: 9, error: "after reconnect" });
    assert.equal(refused.length, 1);
});

test("a refused file rejects the upload, stops sending and cancels the whole batch", async () => {
    const { transport, sent, frames } = makeTransport();
    const uploader = new Uploader(transport);
    const p = uploader.upload([
        { field: "photos", file: new File(["a".repeat(chunk * 6)], "a.png") },
        { field: "photos", file: new File(["bb"], "b.png") },
        { field: "photos", file: new File(["c"], "c.png") },
    ]);
    const all = refs(sent[0]);
    await settle();
    const before = frames.length;
    uploader.handle({ ref: all[0], bytes: chunk * 6, done: true });
    uploader.handle({ ref: all[1], error: "b.png: upload not accepted" });
    await assert.rejects(p, /upload not accepted/);
    await settle();
    assert.ok(frames.length <= before + 3);
    assert.equal(sent.length, 2);
    // Complete files are cancelled too, so none of the batch stays staged.
    assert.deepEqual(sent[1].data, { op: "cancel", refs: all });
});

test("a lost connection rejects every upload in flight without cancelling", async () => {
    const { transport, sent } = makeTransport();
    const uploader = new Uploader(transport);
    const p1 = uploader.upload([{ field: "a", file: new File(["1".repeat(chunk * 9)], "a") }]);
    const p2 = uploader.upload([{ field: "b", file: new File(["1".repeat(chunk * 9)], "b") }]);
    await settle();
    uploader.connectionLost();
    await assert.rejects(p1, /connection lost/);
    await assert.rejects(p2, /connection lost/);
    assert.equal(sent.filter((e) => (e.data as { op: string }).op === "cancel").length, 0);
});

test("aborting cancels the upload on the server, and settled uploads drop their abort listener", async () => {
    const { transport, sent } = makeTransport();
    const uploader = new Uploader(transport);
    const abort = new AbortController();
    const p = uploader.upload(
        [{ field: "a", file: new File(["1".repeat(chunk * 9)], "a") }],
        abort.signal,
    );
    abort.abort();
    await assert.rejects(p, /aborted/);
    assert.equal((sent[1].data as { op: string }).op, "cancel");

    await assert.rejects(
        uploader.upload([{ field: "a", file: new File(["1"], "a") }], abort.signal),
        /aborted/,
    );

    let added = 0;
    let removed = 0;
    const signal = new AbortController().signal;
    const add = signal.addEventListener.bind(signal);
    const remove = signal.removeEventListener.bind(signal);
    signal.addEventListener = ((...args: Parameters<typeof add>) => {
        added++;
        add(...args);
    }) as typeof signal.addEventListener;
    signal.removeEventListener = ((...args: Parameters<typeof remove>) => {
        removed++;
        remove(...args);
    }) as typeof signal.removeEventListener;
    for (let i = 0; i < 3; i++) {
        const done = uploader.upload([{ field: "a", file: new File([], "e") }], signal);
        uploader.handle({ ref: refs(sent[sent.length - 1])[0], done: true });
        await done;
    }
    assert.equal(added, 3);
    assert.equal(removed, 3);
});

test("empty files finish on the server's reply to start, and no files resolve at once", async () => {
    const { transport, sent, frames } = makeTransport();
    const uploader = new Uploader(transport);
    await uploader.upload([]);
    assert.equal(sent.length, 0);
    const p = uploader.upload([{ field: "a", file: new File([], "empty.txt") }]);
    await settle();
    assert.equal(frames.length, 0);
    uploader.handle({ ref: refs(sent[0])[0], done: true });
    await p;
});

test("a connection that is not ready fails the upload", async () => {
    const { transport, sent, setReady } = makeTransport();
    setReady(false);
    const uploader = new Uploader(transport);
    assert.equal(uploader.status(), "connecting");
    await assert.rejects(
        uploader.upload([{ field: "a", file: new File(["1234"], "a") }]),
        /not ready/,
    );
    // Even a batch of empty files, which sends no frames, fails at once.
    await assert.rejects(uploader.upload([{ field: "a", file: new File([], "e") }]), /not ready/);
    assert.equal(sent.length, 0);

    // A connection that drops while sending fails the upload too.
    setReady(true);
    const p = uploader.upload([{ field: "a", file: new File(["123456"], "a") }]);
    setReady(false);
    await assert.rejects(p, /not ready/);
});

test("a file the server drops mid-upload rejects its batch", async () => {
    const { transport, sent } = makeTransport();
    const uploader = new Uploader(transport);
    const p = uploader.upload([
        { field: "photos", file: new File(["a".repeat(chunk * 9)], "a.png") },
        { field: "photos", file: new File(["bb"], "b.png") },
    ]);
    await settle();
    uploader.handle({ ref: refs(sent[0])[1], error: "b.png: upload cancelled" });
    await assert.rejects(p, /upload cancelled/);
});

test("a start too big for one message is refused before it is sent", async () => {
    const { transport, sent } = makeTransport();
    const uploader = new Uploader(transport);
    const files = Array.from({ length: 40 }, (_, i) => ({
        field: "docs",
        file: new File(["x"], `a-rather-long-file-name-${i}.txt`),
    }));
    await assert.rejects(uploader.upload(files), /too many files/);
    assert.equal(sent.length, 0);
});

test("a server without websocket uploads is not supported", async () => {
    const { transport } = makeTransport(0);
    const uploader = new Uploader(transport);
    assert.equal(uploader.status(), "unsupported");
    await assert.rejects(
        uploader.upload([{ field: "a", file: new File(["1"], "a") }]),
        /does not accept uploads/,
    );
});
