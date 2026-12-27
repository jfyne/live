import { Live } from "./live.ts";
import type { Hooks } from "./interop.ts";

declare global {
    interface Window {
        Hooks: Hooks;
        Live: Live;
    }
}

let booted = false;

function boot(): void {
    if (booted) {
        return;
    }
    booted = true;
    if (window.Live !== undefined) {
        console.error("window.Live already defined");
        return;
    }
    window.Live = new Live(window.Hooks ?? {});
    window.Live.init();
}

if (document.readyState === "complete") {
    boot();
} else {
    document.addEventListener("DOMContentLoaded", boot, { once: true });
    window.addEventListener("load", boot, { once: true });
}
