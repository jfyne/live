import { EventDispatch, LiveEvent } from "./event.ts";
import { Events } from "./events.ts";
import { Forms } from "./forms.ts";
import type { DOM, Hooks } from "./interop.ts";
import { Patcher } from "./patch.ts";
import { Socket, type SocketOptions } from "./socket.ts";
import { Uploader } from "./upload.ts";

/**
 * Instance-scoped Live client owning its WebSocket, DOM patcher, hook
 * dispatcher, form state, and AbortController-backed event delegation.
 */
export class Live {
    private readonly hooks: Hooks;
    private readonly dom: DOM | undefined;
    private readonly socketOptions: Omit<SocketOptions, "signal">;
    private abort: AbortController | null = null;
    private socket: Socket | null = null;
    private dispatch: EventDispatch | null = null;
    private events: Events | null = null;
    private patcher: Patcher | null = null;
    private forms: Forms | null = null;

    constructor(hooks: Hooks = {}, dom?: DOM, socketOptions: Omit<SocketOptions, "signal"> = {}) {
        this.hooks = hooks;
        this.dom = dom;
        this.socketOptions = socketOptions;
    }

    /**
     * Initialise the Live client if the page carries the `live-rendered` marker.
     * Calling init() again cleanly destroys the previous session first.
     */
    public init(): void {
        if (document.querySelector("[live-rendered]") === null) {
            return;
        }
        if (this.abort !== null) {
            this.destroy();
        }

        const abort = new AbortController();
        this.abort = abort;

        const forms = new Forms();
        const dispatch = new EventDispatch(this.hooks, this.dom, {
            send: (ev) => this.socket?.send(ev),
        });
        const patcher = new Patcher(dispatch, forms, () => {
            this.events?.wireElements();
        });
        const socket = new Socket(
            {
                onConnect: (data, ev) => {
                    if (data?.page) {
                        patcher.setPage(data.page);
                    }
                    dispatch.handleEvent(ev);
                },
                onPatch: (ev) => {
                    patcher.handle(ev);
                    events.rewire();
                },
                onEvent: (ev) => {
                    dispatch.handleEvent(ev);
                },
                onError: () => {
                    dispatch.error();
                },
                onDisconnected: () => {
                    dispatch.disconnected();
                },
                onReconnected: () => {
                    dispatch.reconnected();
                },
                onUpload: (ev) => {
                    uploader.handle(ev.data);
                },
                onAck: (ev) => {
                    uploader.submitAcked(ev.id);
                },
                onConnectionLost: () => {
                    uploader.connectionLost();
                },
            },
            { ...this.socketOptions, signal: abort.signal },
        );
        const uploader = new Uploader(socket);
        const events = new Events(
            socket,
            dispatch,
            abort.signal,
            () => forms.isHydrating(),
            uploader,
        );

        this.forms = forms;
        this.dispatch = dispatch;
        this.patcher = patcher;
        this.socket = socket;
        this.events = events;

        socket.dial();
        events.init();
        events.rewire();
    }

    public send(typ: string, data?: unknown, id?: number): void {
        this.socket?.send(new LiveEvent(typ, data, id));
    }

    /**
     * Tear down listeners, timers, hooks, form snapshots, and the WebSocket.
     */
    public destroy(): void {
        this.events?.destroy();
        this.socket?.close();
        this.abort?.abort();
        this.dispatch?.destroyAll();
        this.forms?.reset();
        this.patcher?.reset();

        this.events = null;
        this.abort = null;
        this.socket = null;
        this.dispatch = null;
        this.forms = null;
        this.patcher = null;
    }
}
