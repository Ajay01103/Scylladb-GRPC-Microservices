const CACHE_NAME = "resonance-shell-v1";

self.addEventListener("install", () => {
  self.skipWaiting();
});

self.addEventListener("activate", (event) => {
  event.waitUntil(
    (async () => {
      const keys = await caches.keys();
      await Promise.all(keys.filter((key) => key !== CACHE_NAME).map((key) => caches.delete(key)));
      await self.clients.claim();
    })(),
  );
});

function isCacheableUrl(url) {
  if (url.origin !== self.location.origin) return false;
  if (url.pathname === "/sw.js") return false;
  if (url.pathname.startsWith("/api/")) return false;
  if (url.pathname.startsWith("/_next/hmr")) return false;
  if (url.pathname.startsWith("/__nextjs")) return false;
  return true;
}

function isCacheable(request, url) {
  return request.method === "GET" && isCacheableUrl(url);
}

function pathKey(url) {
  return new Request(`${url.origin}${url.pathname}`);
}

async function cacheResponse(cache, url, requestKey, response) {
  await cache.put(requestKey, response.clone());
  const contentType = response.headers.get("content-type") || "";
  if (contentType.includes("text/html")) {
    await cache.put(pathKey(url), response.clone());
  }
}

// The page asks us to precache resources that loaded before the worker took
// control (root CSS/JS/font chunks) plus the rendered HTML for this route.
self.addEventListener("message", (event) => {
  const data = event.data;
  if (!data || data.type !== "warm") return;
  const pageUrl = typeof data.page === "string" ? data.page : "";
  const urls = Array.isArray(data.urls) ? data.urls : [];
  event.waitUntil(
    (async () => {
      const cache = await caches.open(CACHE_NAME);
      for (const raw of urls) {
        try {
          const url = new URL(raw, self.location.origin);
          if (!isCacheableUrl(url)) continue;
          const isPage = pageUrl && new URL(pageUrl).pathname === url.pathname;
          const request = isPage
            ? new Request(url.href, { headers: { Accept: "text/html" }, cache: "no-store" })
            : new Request(url.href, { cache: "no-store" });
          const response = await fetch(request);
          if (response.ok) await cacheResponse(cache, url, url.href, response);
        } catch {
          /* best effort */
        }
      }
    })(),
  );
});

self.addEventListener("fetch", (event) => {
  const request = event.request;
  const url = new URL(request.url);
  if (!isCacheable(request, url)) return;

  // Document navigations: network first, fall back to the cached app shell.
  if (request.mode === "navigate") {
    event.respondWith(
      (async () => {
        const cache = await caches.open(CACHE_NAME);
        try {
          const response = await fetch(request);
          if (response.ok) await cacheResponse(cache, url, request, response);
          return response;
        } catch (err) {
          const cached =
            (await cache.match(request, { ignoreVary: true })) ||
            (await cache.match(url.href, { ignoreVary: true })) ||
            (await cache.match(pathKey(url), { ignoreVary: true })) ||
            (await cache.match(pathKey(new URL("/workspace", url)), { ignoreVary: true })) ||
            (await cache.match(pathKey(new URL("/login", url)), { ignoreVary: true }));
          if (cached) return cached;
          throw err;
        }
      })(),
    );
    return;
  }

  // Everything else (JS/CSS chunks, fonts, warmed HTML): network first so
  // online sessions stay fresh, cache fallback when offline.
  event.respondWith(
    (async () => {
      const cache = await caches.open(CACHE_NAME);
      try {
        const response = await fetch(request);
        if (response.ok) await cacheResponse(cache, url, request, response);
        return response;
      } catch (err) {
        const cached =
          (await cache.match(request, { ignoreVary: true })) ||
          (await cache.match(url.href, { ignoreVary: true })) ||
          (await cache.match(pathKey(url), { ignoreVary: true }));
        if (cached) return cached;
        throw err;
      }
    })(),
  );
});
