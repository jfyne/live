import { EventDispatch, LiveEvent } from "./event";
import { Patch } from "./patch";
import { Events } from "./events";
import { UpdateURLParams } from "./params";

const privateSocketID = "_psid"
const socketIDAttribute = "live-socket-id";

/**
 * Represents the websocket connection to
 * the backend server.
 */
export class Socket {
    private static id: string | undefined;
    // The server put the ID in the page, so it takes it from the URL.
    private static idFromPage: boolean = false;
    private static conn: WebSocket;
    private static ready: boolean = false;
    private static disconnectNotified: boolean = false;

    private static trackedEvents: {
        [id: number]: { ev: LiveEvent; el: HTMLElement };
    };

    constructor() {}

    static getID() {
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
        if (parts && parts.length >= 2) {
            const val = parts.pop()
            if (!val) {
                return ""
            }
            return val.split(';').shift();
        }
        return "";
    }

    static setCookie() {
        var date = new Date();
        date.setTime(date.getTime() + (60*1000));
        document.cookie = `${privateSocketID}=${this.id}; expires=${date.toUTCString()}; path=/`;
    }

    /**
     * The URL of the current page, with the ID of its socket.
     */
    static url(protocol: string): string {
        const params = new URLSearchParams(location.search);
        if (this.idFromPage && this.id) {
            params.set(privateSocketID, this.id);
        }
        const query = params.toString();
        const search = query === "" ? "" : `?${query}`;
        return `${protocol}//${location.host}${location.pathname}${search}`;
    }

    static dial() {
        this.trackedEvents = {};
        this.id = this.getID();
        if (!this.idFromPage) {
            this.setCookie();
        }

        console.debug("Socket.dial called", this.id);
        this.conn = new WebSocket(
            this.url(location.protocol === "https:" ? "wss:" : "ws:")
        );
        this.conn.addEventListener("close", (ev) => {
            this.ready = false;
            console.warn(
                `WebSocket Disconnected code: ${ev.code}, reason: ${ev.reason}`
            );
            if (ev.code !== 1001) {
                if (this.disconnectNotified === false) {
                    EventDispatch.disconnected();
                    this.disconnectNotified = true;
                }
                setTimeout(() => {
                    Socket.dial();
                }, 1000);
            }
        });
        // Ping on open.
        this.conn.addEventListener("open", (_) => {
            EventDispatch.reconnected();
            this.disconnectNotified = false;
            this.ready = true;
        });
        this.conn.addEventListener("message", (ev) => {
            if (typeof ev.data !== "string") {
                console.error("unexpected message type", typeof ev.data);
                return;
            }
            const e = LiveEvent.fromMessage(ev.data);
            switch (e.typ) {
                case "connect":
                    // The server gives us another ID if ours is in use.
                    if (this.idFromPage && e.data?.id) {
                        this.id = e.data.id;
                    }
                    if (e.data?.page) {
                        Patch.setPage(e.data.page);
                    }
                    EventDispatch.handleEvent(e);
                    break;
                case "patch":
                    Patch.handle(e);
                    Events.rewire();
                    break;
                case "params":
                    const query = e.data ? `?${e.data}` : "";
                    UpdateURLParams(`${window.location.pathname}${query}`);
                    break;
                case "redirect":
                    window.location.replace(e.data);
                    break;
                case "ack":
                    this.ack(e);
                    break;
                case "err":
                    EventDispatch.error();
                // Fallthrough here.
                default:
                    EventDispatch.handleEvent(e);
            }
        });
    }

    /**
     * Send an event and keep track of it until
     * the ack event comes back.
     */
    static sendAndTrack(e: LiveEvent, element: HTMLElement) {
        if (this.ready === false) {
            console.warn("connection not ready for send of event", e);
            return;
        }
        this.trackedEvents[e.id] = {
            ev: e,
            el: element,
        };
        this.conn.send(e.serialize());
    }

    static send(e: LiveEvent) {
        if (this.ready === false) {
            console.warn("connection not ready for send of event", e);
            return;
        }
        this.conn.send(e.serialize());
    }

    /**
     * Called when a ack event comes in. Complete the loop
     * with any outstanding tracked events.
     */
    static ack(e: LiveEvent) {
        if (!(e.id in this.trackedEvents)) {
            return;
        }
        this.trackedEvents[e.id].el.dispatchEvent(new Event("ack"));
        delete this.trackedEvents[e.id];
    }
}
