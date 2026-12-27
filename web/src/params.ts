import { LiveEvent } from "./event.ts";

/**
 * Values from "live-value-*" attributes and the URL query string.
 */
export type Params = Record<string, unknown>;

export interface ParamSender {
    send(e: LiveEvent): void;
    sendAndTrack(e: LiveEvent, element: HTMLElement): boolean;
}

/**
 * GetParams gets the current parameters for an event, combining URL query
 * parameters with any "live-value-*" attributes on the element.
 */
export function GetParams(element?: HTMLElement): Params {
    const output: Params = {};

    const urlParams = new URLSearchParams(window.location.search);
    urlParams.forEach((value, key) => {
        output[key] = value;
    });

    if (element === undefined || !element.hasAttributes()) {
        return output;
    }
    for (const attr of element.attributes) {
        if (!attr.name.startsWith("live-value-")) {
            continue;
        }
        output[attr.name.slice("live-value-".length)] = attr.value;
    }
    return output;
}

/**
 * GetURLParams extracts query parameters from a URL path.
 */
export function GetURLParams(path: string): Params {
    const url = new URL(path, window.location.origin);
    const urlParams = new URLSearchParams(url.search);

    const output: Params = {};
    urlParams.forEach((value, key) => {
        output[key] = value;
    });

    return output;
}

/**
 * UpdateURLParams updates the URL via pushState and notifies the backend.
 */
export function UpdateURLParams(
    path: string,
    element: HTMLElement | undefined,
    sender: ParamSender,
): boolean {
    window.history.pushState({}, "", path);
    if (element === undefined) {
        sender.send(new LiveEvent("params", { ...GetURLParams(path) }));
        return true;
    }
    const params = GetParams(element);
    return sender.sendAndTrack(
        new LiveEvent("params", { ...params, ...GetURLParams(path) }, LiveEvent.GetID()),
        element,
    );
}
