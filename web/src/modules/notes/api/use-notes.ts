"use client"

import { useMutation, useQuery, useQueryClient, useSuspenseQuery } from "@tanstack/react-query"
import { generateSlug } from "random-word-slugs"

import type { Note } from "@/gen/pb/notes/notes_pb"
import { notesRpcClient } from "@/lib/rpc"
import { useAuth } from "@/lib/auth-context"
import { workspaceLibraryQueryKey } from "@/modules/workspace/api/use-workspaces"
import { makeNoteQueryOptions, notesQueryKey } from "@/modules/notes/api/notes-queries"
import { uuidv7 } from "@/modules/notes/lib/note-route"

export { notesQueryKey }

type CreateNoteInput = {
  workspaceId: string
}

export function useCreateNote() {
  const queryClient = useQueryClient()

  return useMutation({
    mutationFn: async ({ workspaceId }: CreateNoteInput): Promise<Note> => {
      const title = generateSlug(2, { format: "kebab" })
      // Client-generated UUIDv7 makes CreateNote idempotent across retries/offline.
      const note = await notesRpcClient.createNote({
        id: uuidv7(),
        workspaceId,
        title,
        isPrivate: false,
      })
      queryClient.setQueryData([...notesQueryKey, note.id], note)
      return note
    },
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: workspaceLibraryQueryKey })
    },
  })
}

type UpdateNoteInput = {
  noteId: string
  title?: string
  icon?: string
  coverAssetId?: string
  isPrivate?: boolean
}

export function useUpdateNote() {
  const queryClient = useQueryClient()

  return useMutation({
    mutationFn: async ({ noteId, ...patch }: UpdateNoteInput): Promise<Note> => {
      return notesRpcClient.updateNote({ noteId, ...patch })
    },
    onSuccess: (updated) => {
      if (updated.id) {
        queryClient.setQueryData([...notesQueryKey, updated.id], updated)
      }
      void queryClient.invalidateQueries({ queryKey: workspaceLibraryQueryKey })
    },
  })
}

export function useNote(noteId: string) {
  const { isLoadingAuth } = useAuth()

  return useQuery({
    ...makeNoteQueryOptions({ notesRpcClient }, noteId),
    enabled: !isLoadingAuth && noteId.length > 0,
  })
}

export function useSuspenseNote(noteId: string) {
  const { data } = useSuspenseQuery(makeNoteQueryOptions({ notesRpcClient }, noteId))
  return data
}
