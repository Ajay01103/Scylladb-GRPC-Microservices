"use client"

import { queryOptions, useQuery } from "@tanstack/react-query"

import { getCurrentUserAction } from "@/actions/auth"

export type CurrentUser = {
  userId: string
  email: string
  name: string
}

/**
 * Single source-of-truth query key for the current user. Use this with
 * `queryClient.invalidateQueries({ queryKey: currentUserKey })` /
 * `queryClient.removeQueries({ queryKey: currentUserKey })` everywhere so
 * logout flows don't have to hard-code the array.
 */
export const currentUserKey = ["currentUser"] as const

const CURRENT_USER_CACHE_KEY = "resonance.currentUser";

function readCachedCurrentUser(): CurrentUser | null {
  if (typeof window === "undefined") return null;
  try {
    const raw = window.sessionStorage.getItem(CURRENT_USER_CACHE_KEY);
    if (!raw) return null;
    const parsed = JSON.parse(raw) as Partial<CurrentUser>;
    if (!parsed || typeof parsed.userId !== "string" || typeof parsed.email !== "string") return null;
    return {
      userId: parsed.userId,
      email: parsed.email,
      name: typeof parsed.name === "string" ? parsed.name : "",
    };
  } catch {
    return null;
  }
}

function writeCachedCurrentUser(user: CurrentUser | null): void {
  if (typeof window === "undefined") return;
  try {
    if (user) window.sessionStorage.setItem(CURRENT_USER_CACHE_KEY, JSON.stringify(user));
    else window.sessionStorage.removeItem(CURRENT_USER_CACHE_KEY);
  } catch {
    /* storage unavailable */
  }
}

export function currentUserOptions() {
  return queryOptions({
    queryKey: currentUserKey,
    // Server action reads the HttpOnly access-token cookie — no token ever
    // reaches client JS. Returns null when the session is absent/invalid.
    queryFn: async (): Promise<CurrentUser | null> => {
      if (typeof navigator !== "undefined" && navigator.onLine === false) {
        const cached = readCachedCurrentUser();
        if (cached) return cached;
      }
      try {
        const user = await getCurrentUserAction();
        writeCachedCurrentUser(user);
        return user;
      } catch (err) {
        // Offline reload: keep the last known profile so the note editor can
        // mount from local state until the network returns.
        const cached = readCachedCurrentUser();
        if (cached) return cached;
        throw err;
      }
    },
    // Must run while offline so the cached profile can unlock local editing.
    networkMode: "always",
    staleTime: 5 * 60 * 1000,
    gcTime: 30 * 60 * 1000,
    refetchOnWindowFocus: false,
    retry: 1,
  })
}

type UseCurrentUserOptions = {
  /** Override whether the query runs. Defaults to always enabled. */
  enabled?: boolean
}

/**
 * Returns the current user's profile.
 *
 * No token-store gate — auth is cookie-driven. The query always runs; it
 * returns null when the user is signed out (server action returns null when
 * the access-token cookie is absent or the RPC call fails).
 */
export function useCurrentUser(options: UseCurrentUserOptions = {}) {
  const { enabled = true } = options

  return useQuery({
    ...currentUserOptions(),
    enabled,
  })
}
