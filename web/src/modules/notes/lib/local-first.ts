"use client"

import { LocalFirstClient } from "@notes/local-first"

import { notesRpcClient } from "@/lib/rpc"
import { createLocalFirstWorker } from "@/lib/local-first/worker-factory"
import { Role } from "@/gen/pb/notes/notes_pb"

let client: LocalFirstClient | null = null

/** Process-wide local-first client (one per tab; the worker is owned by the leader tab). */
export function getLocalFirstClient(): LocalFirstClient {
  if (!client) {
    client = new LocalFirstClient({
      createWorker: createLocalFirstWorker,
      getTicket: async (docId) => {
        const res = await notesRpcClient.issueCollabTicket({ noteId: docId })
        const role =
          res.role === Role.VIEWER ? "viewer" : res.role === Role.COMMENTER ? "commenter" : "editor"
        return { ticket: res.ticket, wsUrl: res.wsUrl, role, userId: "" }
      },
    })
  }
  return client
}
