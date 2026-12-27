/**
 * Return the `live-hook` attribute value for an element, or null for non-elements.
 */
export function elementHook(element: Node | null | undefined): string | null {
    if (
        element === null ||
        element === undefined ||
        typeof (element as Element).getAttribute !== "function"
    ) {
        return null;
    }
    return (element as Element).getAttribute("live-hook");
}
