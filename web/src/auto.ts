import { Live } from "./live.ts";
import type { Hooks } from "./interop.ts";

declare global {
    interface Window {
        Hooks: Hooks;
        Live: Live;
    }
}

function boot(): void {
    if (window.Live !== undefined) {
        console.error("window.Live already defined");
        return;
    }
    window.Live = new Live(window.Hooks ?? {});
    window.Live.init();
}

if (document.readyState !== "loading") {
    boot();
} else {
    document.addEventListener("DOMContentLoaded", boot, { once: true });
}
