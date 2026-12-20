import { queryOptions } from "@tanstack/react-query"
import type { Client } from "@connectrpc/connect"

import { NotesService, type Note } from "@/gen/pb/notes/notes_pb"

export type NotesQueryClients = {
  notesRpcClient: Client<typeof NotesService>
}

export const notesQueryKey = ["notes"] as const

export function makeNoteQueryOptions(
  { notesRpcClient }: NotesQueryClients,
  noteId: string,
) {
  return queryOptions({
    queryKey: [...notesQueryKey, noteId],
    enabled: noteId.length > 0,
    staleTime: 60 * 1000,
    gcTime: 10 * 60 * 1000,
    refetchOnWindowFocus: false,
    retry: 1,
    queryFn: async (): Promise<Note> => {
      const note = await notesRpcClient.getNote({ noteId })
      if (!note.id) throw new Error("note not found")
      return note
    },
  })
}
