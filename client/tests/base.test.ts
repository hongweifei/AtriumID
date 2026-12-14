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
        expect(deploymentBaseUrl("https://host/deploy/")).toBe("https://host/deploy/");
        expect(deploymentBaseUrl("https://host/deploy/index.html")).toBe("https://host/deploy/");
        expect(deploymentBaseUrl("https://host/deploy/?loginToken=abc")).toBe("https://host/deploy/");
        expect(deploymentBaseUrl("https://host/prefix/site/index.html#room")).toBe("https://host/prefix/site/");
        expect(deploymentBaseUrl("https://host")).toBe("https://host/");
        expect(deploymentBasePath("https://host/deploy/index.html")).toBe("/deploy/");
        expect(deploymentBasePath("https://host/")).toBe("/");
        expect(deploymentBasePath("https://host/prefix/client/")).toBe("/prefix/client/");
    });

    it("resolves the runtime config script next to the entry point", () => {
        expect(deploymentUrl("https://host/deploy/", "config.js")).toBe("https://host/deploy/config.js");
        expect(deploymentUrl("https://host/deploy/index.html", "config.js")).toBe("https://host/deploy/config.js");
        expect(deploymentUrl("https://host/client/", "./config.js")).toBe("https://host/client/config.js");
        expect(deploymentUrl("https://host/", "config.js")).toBe("https://host/config.js");
        // A leading slash must not escape the deployment prefix.
        expect(deploymentUrl("https://host/deploy/", "/config.js")).toBe("https://host/deploy/config.js");
    });

    it("builds the media proxy path from the same base", () => {
        expect(mediaProxyPath("https://host/deploy/index.html")).toBe("/deploy/media");
        expect(mediaProxyPath("https://host/client/")).toBe("/client/media");
        expect(mediaProxyPath("https://host/")).toBe("/media");
    });

    it("registers the media worker beside the document with the deployment scope", () => {
        expect(serviceWorkerDeployment("https://host/deploy/index.html")).toEqual({
            scriptUrl: "https://host/deploy/media-worker.js",
            scope: "/deploy/",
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
        expect(mediaEndpointPath("https://host/deploy/media-worker.js")).toBe("/deploy/media");
        expect(mediaEndpointPath("https://host/client/media-worker.js")).toBe("/client/media");
        expect(mediaEndpointPath("https://host/media-worker.js")).toBe("/media");
        expect(mediaEndpointPath("https://host/prefix/site/index.html")).toBe("/prefix/site/media");
    });
});
