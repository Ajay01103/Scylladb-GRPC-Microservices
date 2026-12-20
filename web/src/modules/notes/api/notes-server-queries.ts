import "server-only"

import type { QueryClient } from "@tanstack/react-query"

import { getServerRpcClients } from "@/lib/rpc-server"
import { makeNoteQueryOptions } from "./notes-queries"

export async function prefetchNote(queryClient: QueryClient, noteId: string) {
  const { notesClient } = await getServerRpcClients()
  return queryClient.prefetchQuery(makeNoteQueryOptions({ notesRpcClient: notesClient }, noteId))
}
