// Deployment base resolution.
//
// The client is built with a relative Vite `base`, so every packaged URL
// (config script, service worker and media endpoint) is resolved against the
// document base at runtime instead of a hardcoded prefix. A single build
// therefore works at `/tenant/`, `/client/` or the site root.
//
// The base is the directory of the current document, exactly as the browser
// resolves relative asset URLs. Entry URLs must therefore end with `/`:
// `https://host/prefix` (no trailing slash) is a file-like URL for the browser
// and both the Caddy and nginx configurations redirect it to `/prefix/`.

/** Absolute URL of the directory that contains the client entry point. */
export function deploymentBaseUrl(baseUri: string): string {
    return new URL("./", baseUri).href;
}

/** Path part of {@link deploymentBaseUrl}, always with a trailing slash. */
export function deploymentBasePath(baseUri: string): string {
    return new URL(deploymentBaseUrl(baseUri)).pathname;
}

/** Resolves a packaged file name such as `config.js` against the deployment base. */
export function deploymentUrl(baseUri: string, name: string): string {
    return new URL(name.replace(/^\.?\//, ""), deploymentBaseUrl(baseUri)).href;
}

/** Same-origin path the service worker proxies Matrix media through. */
export function mediaProxyPath(baseUri: string): string {
    return new URL("media", deploymentBaseUrl(baseUri)).pathname;
}

export interface ServiceWorkerDeployment {
    scriptUrl: string;
    scope: string;
}

/**
 * Registration parameters for the media worker: the script is a sibling of the
 * document and the scope is the deployment base itself, which the server
 * grants with `Service-Worker-Allowed` for the deployed prefix.
 */
export function serviceWorkerDeployment(baseUri: string): ServiceWorkerDeployment {
    return {
        scriptUrl: deploymentUrl(baseUri, "media-worker.js"),
        scope: deploymentBasePath(baseUri),
    };
}
