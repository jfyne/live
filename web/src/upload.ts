import { LiveEvent } from "./event.ts";

/** Type of the upload control events in both directions. */
export const EventUpload = "live:upload";

/** Length of the big-endian file ref at the start of every binary frame. */
const refLength = 4;

/** Frames of a batch the client sends before waiting for the server's acks. */
const windowChunks = 4;

/** The server's answer about one file. */
export interface UploadReply {
    ref?: number;
    /** A submit the server did not run because one of its files is gone. */
    submit?: number;
    bytes?: number;
    done?: boolean;
    error?: string;
}

/** A file to upload, with the name of the form field it belongs to. */
export interface UploadFile {
    field: string;
    file: File;
}

/**
 * Whether files can be uploaded now: "ready", "connecting" until the server's
 * connect event has arrived on an open connection, or "unsupported" when the
 * server does not take uploads over the websocket.
 */
export type UploadStatus = "ready" | "connecting" | "unsupported";

export interface UploadTransport {
    /**
     * The largest chunk the server accepts in one frame: undefined until the
     * server's connect event arrives on an open connection, 0 when the server
     * cannot take uploads.
     */
    uploadChunkSize(): number | undefined;
    send(e: LiveEvent): void;
    sendBinary(data: Uint8Array): boolean;
}

interface Entry {
    ref: number;
    file: File;
    sent: number;
    acked: number;
    /** End offsets of the frames sent and not acked yet. */
    inflight: number[];
    done: boolean;
    batch: Batch;
}

interface Batch {
    entries: Entry[];
    settled: boolean;
    wake: (() => void) | undefined;
    cleanup: () => void;
    resolve: (refs: number[]) => void;
    reject: (err: Error) => void;
}

/**
 * Uploader sends files over the websocket in acked chunks. The server checks
 * every file before and while it arrives, and stages it for the form's submit
 * handler.
 */
export class Uploader {
    private readonly transport: UploadTransport;
    private readonly active = new Map<number, Entry>();
    private readonly submits = new Map<number, (err: Error) => void>();
    private nextRef = 1;

    constructor(transport: UploadTransport) {
        this.transport = transport;
    }

    /** Report whether files can be uploaded now. */
    public status(): UploadStatus {
        const chunk = this.transport.uploadChunkSize();
        if (chunk === undefined) {
            return "connecting";
        }
        return chunk > 0 ? "ready" : "unsupported";
    }

    /**
     * Upload files and resolve, with their refs, once the server has every
     * one of them. Send the refs with the submit (LiveEvent.uploads) so the
     * server only runs it while it still holds every file. Reject when the
     * server refuses a file, the connection drops, or signal aborts.
     */
    public upload(files: UploadFile[], signal?: AbortSignal): Promise<number[]> {
        return new Promise<number[]>((resolve, reject) => {
            if (files.length === 0) {
                resolve([]);
                return;
            }
            const batch: Batch = {
                entries: [],
                settled: false,
                wake: undefined,
                cleanup: () => {},
                resolve,
                reject,
            };
            if (signal?.aborted) {
                reject(new Error("upload aborted"));
                return;
            }
            const status = this.status();
            if (status !== "ready") {
                reject(
                    new Error(
                        status === "connecting"
                            ? "connection not ready for upload"
                            : "server does not accept uploads over the websocket",
                    ),
                );
                return;
            }
            const chunk = this.transport.uploadChunkSize() ?? 0;
            for (const { file } of files) {
                const entry: Entry = {
                    ref: this.takeRef(),
                    file,
                    sent: 0,
                    acked: 0,
                    inflight: [],
                    done: false,
                    batch,
                };
                batch.entries.push(entry);
            }
            const start = new LiveEvent(EventUpload, {
                op: "start",
                files: batch.entries.map((e, i) => ({
                    ref: e.ref,
                    field: files[i].field,
                    name: e.file.name,
                    size: e.file.size,
                    type: e.file.type,
                    lastModified: e.file.lastModified,
                })),
            });
            // The server closes the connection on a message over its limit,
            // which is at least as big as a frame.
            if (new TextEncoder().encode(start.serialize()).byteLength > chunk + refLength) {
                reject(new Error("too many files to upload at once"));
                return;
            }
            for (const entry of batch.entries) {
                this.active.set(entry.ref, entry);
            }
            if (signal !== undefined) {
                const onAbort = (): void => {
                    this.fail(batch, new Error("upload aborted"), true);
                };
                signal.addEventListener("abort", onAbort, { once: true });
                batch.cleanup = () => {
                    signal.removeEventListener("abort", onAbort);
                };
            }
            try {
                this.transport.send(start);
            } catch (err) {
                this.fail(batch, err instanceof Error ? err : new Error(String(err)), false);
                return;
            }
            void this.pump(batch, chunk).catch((err: unknown) => {
                this.fail(batch, err instanceof Error ? err : new Error(String(err)), true);
            });
        });
    }

    /** Handle a reply from the server. */
    public handle(data: unknown): void {
        if (typeof data !== "object" || data === null) {
            return;
        }
        const reply = data as UploadReply;
        if (typeof reply.submit === "number") {
            const refused = this.submits.get(reply.submit);
            this.submits.delete(reply.submit);
            refused?.(new Error(reply.error ?? "upload failed"));
            return;
        }
        if (typeof reply.ref !== "number") {
            return;
        }
        const entry = this.active.get(reply.ref);
        if (entry === undefined) {
            return;
        }
        const batch = entry.batch;
        if (typeof reply.error === "string" && reply.error !== "") {
            this.fail(batch, new Error(reply.error), true);
            return;
        }
        if (typeof reply.bytes === "number") {
            entry.acked = Math.max(entry.acked, reply.bytes);
        }
        if (reply.done === true) {
            entry.done = true;
            entry.acked = entry.file.size;
        }
        while (entry.inflight.length > 0 && entry.inflight[0] <= entry.acked) {
            entry.inflight.shift();
        }
        this.wake(batch);
        if (!batch.settled && batch.entries.every((e) => e.done)) {
            this.settle(batch);
            batch.resolve(batch.entries.map((e) => e.ref));
        }
    }

    /**
     * Call onRefused if the server refuses to run the submit event with id
     * because a file it was sent with is gone. The server answers before it
     * acks the event: call submitAcked on its ack.
     */
    public watchSubmit(id: number, onRefused: (err: Error) => void): void {
        this.submits.set(id, onRefused);
    }

    /** Stop watching the submit event with id, which has been acked. */
    public submitAcked(id: number): void {
        this.submits.delete(id);
    }

    /**
     * Fail every upload in flight. The server removes their files when the
     * connection drops.
     */
    public connectionLost(): void {
        this.submits.clear();
        const batches = new Set<Batch>();
        for (const entry of this.active.values()) {
            batches.add(entry.batch);
        }
        for (const batch of batches) {
            this.fail(batch, new Error("connection lost during upload"), false);
        }
    }

    private takeRef(): number {
        let ref = this.nextRef;
        while (this.active.has(ref)) {
            ref = ref >= 0xffff_ffff ? 1 : ref + 1;
        }
        this.nextRef = ref >= 0xffff_ffff ? 1 : ref + 1;
        return ref;
    }

    /** Frames of the batch sent and not yet acked. */
    private unacked(batch: Batch): number {
        let n = 0;
        for (const e of batch.entries) {
            n += e.inflight.length;
        }
        return n;
    }

    private async pump(batch: Batch, chunk: number): Promise<void> {
        for (const entry of batch.entries) {
            while (entry.sent < entry.file.size) {
                if (batch.settled) {
                    return;
                }
                if (this.unacked(batch) >= windowChunks) {
                    await new Promise<void>((resolve) => {
                        batch.wake = resolve;
                    });
                    continue;
                }
                const end = Math.min(entry.sent + chunk, entry.file.size);
                const content = new Uint8Array(
                    await entry.file.slice(entry.sent, end).arrayBuffer(),
                );
                if (batch.settled) {
                    return;
                }
                if (content.byteLength !== end - entry.sent) {
                    throw new Error(`could not read ${entry.file.name}`);
                }
                const frame = new Uint8Array(refLength + content.byteLength);
                new DataView(frame.buffer).setUint32(0, entry.ref);
                frame.set(content, refLength);
                if (!this.transport.sendBinary(frame)) {
                    throw new Error("connection not ready for upload");
                }
                entry.sent += content.byteLength;
                entry.inflight.push(entry.sent);
            }
        }
    }

    private wake(batch: Batch): void {
        const wake = batch.wake;
        batch.wake = undefined;
        wake?.();
    }

    private settle(batch: Batch): void {
        batch.settled = true;
        batch.cleanup();
        for (const entry of batch.entries) {
            this.active.delete(entry.ref);
        }
        this.wake(batch);
    }

    /**
     * Fail a batch. With cancel, the server is told to drop every file of the
     * batch, including those already complete, so none stays staged.
     */
    private fail(batch: Batch, err: Error, cancel: boolean): void {
        if (batch.settled) {
            return;
        }
        this.settle(batch);
        if (cancel) {
            try {
                this.transport.send(
                    new LiveEvent(EventUpload, {
                        op: "cancel",
                        refs: batch.entries.map((e) => e.ref),
                    }),
                );
            } catch {
                // The connection is going away, and its files with it.
            }
        }
        batch.reject(err);
    }
}
