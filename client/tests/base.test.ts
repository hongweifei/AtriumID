import { describe, expect, it } from "vitest";
import {
    deploymentBasePath,
    deploymentBaseUrl,
    deploymentUrl,
    mediaProxyPath,
    serviceWorkerDeployment,
} from "../src/base";
import { mediaEndpointPath } from "../public/media-worker.js";

describe("deployment base resolution", () => {
    it("derives the base directory from the document URL", () => {
        expect(deploymentBaseUrl("https://host/app/")).toBe("https://host/app/");
        expect(deploymentBaseUrl("https://host/app/index.html")).toBe("https://host/app/");
        expect(deploymentBaseUrl("https://host/app/?loginToken=abc")).toBe("https://host/app/");
        expect(deploymentBaseUrl("https://host/prefix/app/index.html#room")).toBe("https://host/prefix/app/");
        expect(deploymentBaseUrl("https://host")).toBe("https://host/");
        expect(deploymentBasePath("https://host/app/index.html")).toBe("/app/");
        expect(deploymentBasePath("https://host/")).toBe("/");
        expect(deploymentBasePath("https://host/prefix/client/")).toBe("/prefix/client/");
    });

    it("resolves the runtime config script next to the entry point", () => {
        expect(deploymentUrl("https://host/app/", "config.js")).toBe("https://host/app/config.js");
        expect(deploymentUrl("https://host/app/index.html", "config.js")).toBe("https://host/app/config.js");
        expect(deploymentUrl("https://host/client/", "./config.js")).toBe("https://host/client/config.js");
        expect(deploymentUrl("https://host/", "config.js")).toBe("https://host/config.js");
        // A leading slash must not escape the deployment prefix.
        expect(deploymentUrl("https://host/app/", "/config.js")).toBe("https://host/app/config.js");
    });

    it("builds the media proxy path from the same base", () => {
        expect(mediaProxyPath("https://host/app/index.html")).toBe("/app/media");
        expect(mediaProxyPath("https://host/client/")).toBe("/client/media");
        expect(mediaProxyPath("https://host/")).toBe("/media");
    });

    it("registers the media worker beside the document with the deployment scope", () => {
        expect(serviceWorkerDeployment("https://host/app/index.html")).toEqual({
            scriptUrl: "https://host/app/media-worker.js",
            scope: "/app/",
        });
        expect(serviceWorkerDeployment("https://host/client/")).toEqual({
            scriptUrl: "https://host/client/media-worker.js",
            scope: "/client/",
        });
        expect(serviceWorkerDeployment("https://host/")).toEqual({
            scriptUrl: "https://host/media-worker.js",
            scope: "/",
        });
    });
});

describe("media worker endpoint", () => {
    it("derives its media path from the worker's own location", () => {
        expect(mediaEndpointPath("https://host/app/media-worker.js")).toBe("/app/media");
        expect(mediaEndpointPath("https://host/client/media-worker.js")).toBe("/client/media");
        expect(mediaEndpointPath("https://host/media-worker.js")).toBe("/media");
        expect(mediaEndpointPath("https://host/prefix/app/index.html")).toBe("/prefix/app/media");
    });
});
