"use server"

import { getServerAccessToken } from "@/lib/server-access-token"

const WHITEBOARD_RPC_URL = process.env.WHITEBOARD_RPC_URL ?? "http://localhost:9093"

async function fetchWsTicket(url: string): Promise<string> {
  const token = await getServerAccessToken()
  if (!token) {
    throw new Error("No access token — user is not authenticated")
  }

  const response = await fetch(url, {
    method: "POST",
    headers: { Authorization: `Bearer ${token}` },
    cache: "no-store",
  })

  if (!response.ok) {
    throw new Error(`Failed to get WS ticket from ${url}: ${response.status}`)
  }

  const payload = (await response.json()) as { ticket?: string }
  if (!payload.ticket) {
    throw new Error("WS ticket response was empty")
  }

  return payload.ticket
}

/**
 * Fetches a short-lived WebSocket ticket for the whiteboard service.
 * Notes collaboration tickets come from the IssueCollabTicket RPC instead.
 */
export async function requestWhiteboardWsTicketAction(): Promise<string> {
  return fetchWsTicket(`${WHITEBOARD_RPC_URL}/ws/ticket`)
}
