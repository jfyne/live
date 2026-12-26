import { GetParams, GetURLParams, UpdateURLParams } from "./params";
import { Socket } from "./socket";

beforeEach(() => {
    window.history.replaceState({}, "", "/items?q=go&page=1");
});

test("GetParams combines URL params and live-value-* attributes including repeated substrings", () => {
    expect(GetParams()).toEqual({ q: "go", page: "1" });

    const bare = document.createElement("div");
    expect(GetParams(bare)).toEqual({ q: "go", page: "1" });

    const el = document.createElement("div");
    el.setAttribute("class", "btn");
    el.setAttribute("live-value-id", "42");
    el.setAttribute("live-value-live-value-key", "nested");
    expect(GetParams(el)).toEqual({
        q: "go",
        page: "1",
        id: "42",
        "live-value-key": "nested",
    });
});

test("GetURLParams extracts query parameters from relative path", () => {
    expect(GetURLParams("/list?a=1&b=two")).toEqual({ a: "1", b: "two" });
    expect(GetURLParams("/list")).toEqual({});
});

test("UpdateURLParams updates history and notifies server", () => {
    const sendSpy = jest.spyOn(Socket, "send").mockImplementation(() => {});
    const sendTrackSpy = jest
        .spyOn(Socket, "sendAndTrack")
        .mockImplementation(() => {});

    UpdateURLParams("/items?page=2");
    expect(window.location.search).toBe("?page=2");
    expect(sendSpy).toHaveBeenCalledWith(
        expect.objectContaining({ typ: "params", data: { page: "2" } })
    );

    const el = document.createElement("a");
    el.setAttribute("live-value-src", "nav");
    UpdateURLParams("/items?page=3", el);
    expect(window.location.search).toBe("?page=3");
    expect(sendTrackSpy).toHaveBeenCalledWith(
        expect.objectContaining({
            typ: "params",
            data: { page: "3", src: "nav" },
        }),
        el
    );

    sendSpy.mockRestore();
    sendTrackSpy.mockRestore();
});
