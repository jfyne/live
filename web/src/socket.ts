import { LiveEvent } from "./event.ts";
import { UpdateURLParams } from "./params.ts";

const privateSocketID = "_psid";
const socketIDAttribute = "live-socket-id";

export interface ConnectData {
    id?: string;
    page?: string;
    uploads?: { chunk?: number };
}

export interface SocketCallbacks {
    onConnect?: (data: ConnectData | null | undefined, ev: LiveEvent) => void;
    onPatch?: (ev: LiveEvent) => void;
    onParams?: (ev: LiveEvent) => void;
    onEvent?: (ev: LiveEvent) => void;
    onError?: (ev: LiveEvent) => void;
    onDisconnected?: () => void;
    onReconnected?: () => void;
    /** A reply about a file being uploaded over the websocket. */
    onUpload?: (ev: LiveEvent) => void;
    /** The server acked the event with ev.id. */
    onAck?: (ev: LiveEvent) => void;
    /** The connection closed, was replaced, or the socket was closed. */
    onConnectionLost?: () => void;
}

export interface SocketOptions {
    signal?: AbortSignal;
    baseDelayMs?: number;
    maxDelayMs?: number;
    stableDelayMs?: number;
    jitter?: () => number;
}

/**
 * Instance-scoped WebSocket connection manager with exponential backoff +
 * jitter, stale-socket event guards, in-flight loading cleanup, immediate
 * retry on browser `online` events, clean close on `pagehide`, and reconnect
 * on `pageshow` (including BFCache restore).
 */
export class Socket {
    private id: string | undefined;
    // The server put the ID in the page, so it takes it from the URL.
    private idFromPage = false;
    private conn: WebSocket | null = null;
    private ready = false;
    private closed = false;
    private hasDialed = false;
    private pageHidden = false;
    private disconnectNotified = false;
    private reconnectAttempt = 0;
    private reconnectTimer: ReturnType<typeof setTimeout> | undefined;
    private stableTimer: ReturnType<typeof setTimeout> | undefined;
    // Largest upload chunk the server accepts, 0 when it cannot, undefined
    // until its connect event arrives on the current connection.
    private uploadChunk: number | undefined;
    private readonly trackedEvents = new Map<number, { ev: LiveEvent; el: HTMLElement }>();
    private readonly callbacks: SocketCallbacks;
    private readonly baseDelayMs: number;
    private readonly maxDelayMs: number;
    private readonly stableDelayMs: number;
    private readonly jitter: () => number;

    constructor(callbacks: SocketCallbacks = {}, options: SocketOptions = {}) {
        this.callbacks = callbacks;
        this.baseDelayMs = options.baseDelayMs ?? 1000;
        this.maxDelayMs = options.maxDelayMs ?? 30_000;
        this.stableDelayMs = options.stableDelayMs ?? 5000;
        this.jitter = options.jitter ?? Math.random;

        window.addEventListener(
            "online",
            () => {
                if (
                    !this.closed &&
                    !this.pageHidden &&
                    !this.ready &&
                    this.reconnectTimer !== undefined
                ) {
                    clearTimeout(this.reconnectTimer);
                    this.reconnectTimer = undefined;
                    this.reconnectAttempt = 0;
                    this.dial();
                }
            },
            { signal: options.signal },
        );

        window.addEventListener(
            "pagehide",
            () => {
                if (this.closed) {
                    return;
                }
                this.pageHidden = true;
                clearTimeout(this.reconnectTimer);
                this.reconnectTimer = undefined;
                clearTimeout(this.stableTimer);
                this.stableTimer = undefined;
                this.ready = false;
                this.disconnectNotified = false;
                this.connectionLost();
                if (this.conn !== null) {
                    const conn = this.conn;
                    this.conn = null;
                    try {
                        conn.close(1000, "pagehide");
                    } catch {
                        // Ignore close errors on already-closed sockets.
                    }
                }
            },
            { signal: options.signal },
        );

        window.addEventListener(
            "pageshow",
            (ev: PageTransitionEvent) => {
                if (this.closed) {
                    return;
                }
                const wasHidden = this.pageHidden;
                this.pageHidden = false;
                if (!this.hasDialed) {
                    return;
                }
                if (wasHidden || (ev.persisted && !this.ready)) {
                    this.reconnectAttempt = 0;
                    this.dial();
                }
            },
            { signal: options.signal },
        );
    }

    public getID(): string {
        if (this.id) {
            return this.id;
        }
        const pageID = document.body.getAttribute(socketIDAttribute);
        if (pageID) {
            this.idFromPage = true;
            return pageID;
        }
        // Older servers only set a cookie, which all tabs share.
        const value = `; ${document.cookie}`;
        const parts = value.split(`; ${privateSocketID}=`);
        if (parts.length >= 2) {
            const val = parts.pop();
            if (!val) {
                return "";
            }
            return val.split(";")[0] ?? "";
        }
        return "";
    }

    public setCookie(): void {
        const date = new Date(Date.now() + 60_000);
        document.cookie = `${privateSocketID}=${this.id}; expires=${date.toUTCString()}; path=/`;
    }

    /**
     * The URL of the current page, with the ID of its socket.
     */
    public url(protocol: string): string {
        const params = new URLSearchParams(window.location.search);
        if (this.idFromPage && this.id) {
            params.set(privateSocketID, this.id);
        }
        const query = params.toString();
        const search = query === "" ? "" : `?${query}`;
        return `${protocol}//${window.location.host}${window.location.pathname}${search}`;
    }

    public dial(): void {
        if (this.closed || this.pageHidden) {
            return;
        }
        this.hasDialed = true;
        clearTimeout(this.reconnectTimer);
        this.reconnectTimer = undefined;
        clearTimeout(this.stableTimer);
        this.stableTimer = undefined;
        if (this.conn !== null) {
            const prev = this.conn;
            this.conn = null;
            try {
                prev.close(1000, "redial");
            } catch {
                // Ignore close errors on already-closed sockets.
            }
        }
        this.ready = false;
        this.connectionLost();

        this.id = this.getID();
        if (!this.idFromPage) {
            this.setCookie();
        }

        console.debug("Socket.dial called", this.id);
        const conn = new WebSocket(
            this.url(window.location.protocol === "https:" ? "wss:" : "ws:"),
        );
        this.conn = conn;

        conn.addEventListener("close", (ev) => {
            if (this.conn !== conn) {
                return;
            }
            this.ready = false;
            clearTimeout(this.stableTimer);
            this.stableTimer = undefined;
            this.connectionLost();
            console.warn(`WebSocket Disconnected code: ${ev.code}, reason: ${ev.reason}`);
            if (this.closed) {
                return;
            }
            if (!this.disconnectNotified) {
                this.callbacks.onDisconnected?.();
                this.disconnectNotified = true;
            }
            // 1001 means the server wants this client to stay away (DeleteSocket).
            if (ev.code !== 1001) {
                const exp = Math.min(
                    this.baseDelayMs * 2 ** this.reconnectAttempt,
                    this.maxDelayMs,
                );
                const delay = Math.round(exp * (0.5 + 0.5 * this.jitter()));
                this.reconnectAttempt++;
                this.reconnectTimer = setTimeout(() => {
                    this.reconnectTimer = undefined;
                    this.dial();
                }, delay);
            }
        });

        conn.addEventListener("open", () => {
            if (this.conn !== conn) {
                return;
            }
            this.disconnectNotified = false;
            this.ready = true;
            clearTimeout(this.stableTimer);
            this.stableTimer = setTimeout(() => {
                this.stableTimer = undefined;
                this.reconnectAttempt = 0;
            }, this.stableDelayMs);
            this.callbacks.onReconnected?.();
        });

        conn.addEventListener("message", (ev) => {
            if (this.conn !== conn) {
                return;
            }
            if (typeof ev.data !== "string") {
                console.error("unexpected message type", typeof ev.data);
                return;
            }
            let e: LiveEvent;
            try {
                e = LiveEvent.fromMessage(ev.data);
            } catch (err) {
                console.error("invalid live event message", err);
                return;
            }
            switch (e.typ) {
                case "connect": {
                    const data = e.data as ConnectData | null | undefined;
                    const chunk = data?.uploads?.chunk;
                    this.uploadChunk =
                        typeof chunk === "number" && Number.isFinite(chunk) && chunk > 0
                            ? Math.floor(chunk)
                            : 0;
                    // The server gives us another ID if ours is in use.
                    if (this.idFromPage && data?.id) {
                        this.id = data.id;
                    }
                    this.callbacks.onConnect?.(data, e);
                    break;
                }
                case "patch":
                    clearTimeout(this.stableTimer);
                    this.stableTimer = undefined;
                    this.reconnectAttempt = 0;
                    this.callbacks.onPatch?.(e);
                    break;
                case "params": {
                    const query =
                        typeof e.data === "string" && e.data.length > 0 ? `?${e.data}` : "";
                    UpdateURLParams(`${window.location.pathname}${query}`, undefined, this);
                    this.callbacks.onParams?.(e);
                    break;
                }
                case "redirect":
                    if (typeof e.data === "string") {
                        window.location.replace(e.data);
                    }
                    break;
                case "ack":
                    this.ack(e);
                    break;
                case "live:upload":
                    this.callbacks.onUpload?.(e);
                    break;
                case "err":
                    this.callbacks.onError?.(e);
                    this.callbacks.onEvent?.(e);
                    break;
                default:
                    this.callbacks.onEvent?.(e);
            }
        });
    }

    /**
     * Permanently close the socket, cancel reconnects, and clear loading states.
     */
    public close(): void {
        this.closed = true;
        clearTimeout(this.reconnectTimer);
        this.reconnectTimer = undefined;
        clearTimeout(this.stableTimer);
        this.stableTimer = undefined;
        this.ready = false;
        this.connectionLost();
        if (this.conn !== null) {
            const conn = this.conn;
            this.conn = null;
            try {
                conn.close(1000, "destroyed");
            } catch {
                // Ignore close errors on already-closed sockets.
            }
        }
    }

    /**
     * Send an event and keep track of it until the ack event comes back.
     */
    public sendAndTrack(e: LiveEvent, element: HTMLElement): boolean {
        if (!this.ready || this.conn === null) {
            console.warn("connection not ready for send of event", e);
            return false;
        }
        this.trackedEvents.set(e.id, { ev: e, el: element });
        this.conn.send(e.serialize());
        return true;
    }

    /**
     * The largest chunk of a file the server accepts in one frame: 0 when it
     * cannot take uploads over the websocket, undefined until its connect
     * event arrives on an open connection.
     */
    public uploadChunkSize(): number | undefined {
        return this.ready && this.conn !== null ? this.uploadChunk : undefined;
    }

    /**
     * Send a binary frame, returning false when the connection is not ready.
     */
    public sendBinary(data: Uint8Array): boolean {
        if (!this.ready || this.conn === null) {
            return false;
        }
        this.conn.send(data as Uint8Array<ArrayBuffer>);
        return true;
    }

    public send(e: LiveEvent): void {
        if (!this.ready || this.conn === null) {
            console.warn("connection not ready for send of event", e);
            return;
        }
        this.conn.send(e.serialize());
    }

    /**
     * Complete the loop for an outstanding tracked event when ack arrives.
     */
    public ack(e: LiveEvent): void {
        this.callbacks.onAck?.(e);
        const entry = this.trackedEvents.get(e.id);
        if (!entry) {
            return;
        }
        this.trackedEvents.delete(e.id);
        entry.el.dispatchEvent(new Event("ack"));
    }

    private connectionLost(): void {
        this.uploadChunk = undefined;
        this.flushTrackedEvents();
        this.callbacks.onConnectionLost?.();
    }

    private flushTrackedEvents(): void {
        if (this.trackedEvents.size === 0) {
            return;
        }
        const entries = Array.from(this.trackedEvents.values());
        this.trackedEvents.clear();
        for (const entry of entries) {
            entry.el.dispatchEvent(new Event("ack"));
        }
    }
}
