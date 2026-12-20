"use client";

import { useEffect } from "react";
import { usePathname } from "next/navigation";

/**
 * Registers the offline app-shell service worker and asks it to cache the
 * resources and rendered HTML for the current route, so offline reloads work.
 */
export function OfflineBootstrap() {
  const pathname = usePathname();

  useEffect(() => {
    if (typeof navigator === "undefined" || !("serviceWorker" in navigator)) return;
    let cancelled = false;

    const warm = async () => {
      try {
        const registration = await navigator.serviceWorker.register("/sw.js");
        await navigator.serviceWorker.ready;
        if (cancelled) return;
        if (navigator.onLine === false) return;

        const urls = new Set<string>();
        urls.add(window.location.href);
        const addSameOrigin = (raw: string) => {
          try {
            const url = new URL(raw, window.location.href);
            if (url.origin !== window.location.origin) return;
            if (url.pathname.startsWith("/api/")) return;
            if (url.pathname.startsWith("/_next/hmr")) return;
            if (url.pathname.startsWith("/__nextjs")) return;
            urls.add(url.href);
          } catch {
            /* ignore */
          }
        };

        // Parse the server-rendered document so chunks that are only referenced
        // in the HTML (not loaded on the current client route) are cached too.
        try {
          const htmlResponse = await fetch(window.location.href, {
            headers: { Accept: "text/html" },
            cache: "no-store",
            credentials: "same-origin",
          });
          if (htmlResponse.ok) {
            const html = await htmlResponse.text();
            const parsed = new DOMParser().parseFromString(html, "text/html");
            parsed
              .querySelectorAll<HTMLScriptElement>("script[src]")
              .forEach((el) => addSameOrigin(el.getAttribute("src") || ""));
            parsed
              .querySelectorAll<HTMLLinkElement>("link[href]")
              .forEach((el) => addSameOrigin(el.getAttribute("href") || ""));
            // Flight data can reference chunks that are not in <script> tags.
            // Cache every /_next/static asset mentioned in the document so the
            // client runtime can resolve all chunks while offline.
            const assetPattern = /\/_next\/static\/[A-Za-z0-9_./~%\-]+\.(?:js|css)/g;
            for (const match of html.matchAll(assetPattern)) {
              addSameOrigin(match[0]);
            }
          }
        } catch {
          /* best effort */
        }

        document.querySelectorAll<HTMLScriptElement>("script[src]").forEach((el) => {
          addSameOrigin(el.getAttribute("src") || "");
        });
        document.querySelectorAll<HTMLLinkElement>("link[href]").forEach((el) => {
          addSameOrigin(el.getAttribute("href") || "");
        });
        for (const entry of performance.getEntriesByType("resource")) {
          addSameOrigin(entry.name);
        }

        const active = registration.active || navigator.serviceWorker.controller;
        active?.postMessage({ type: "warm", page: window.location.href, urls: [...urls] });
      } catch (err) {
        console.warn("[offline] app-shell warm failed", err);
      }
    };

    void warm();
    return () => {
      cancelled = true;
    };
  }, [pathname]);

  return null;
}
