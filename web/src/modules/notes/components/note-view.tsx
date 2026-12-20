"use client"

import { useCallback, useEffect, useMemo, useRef, useState } from "react"
import { useRouter } from "next/navigation"
import { ArrowLeft } from "lucide-react"
import type { YooEditor } from "@yoopta/editor"
import type * as Y from "yjs"
import {
  PresenceAvatars,
  userColor,
  type CollaborationProvider,
  type CollaborationRole,
  type CollaborationState,
  type CollaborationUser,
  type CollaborationYooEditor,
} from "@notes/editor-collab"
import { applyValueDiff, seedEmpty, type YooptaValue } from "@notes/ydoc-schema"

import { useCurrentUser } from "@/modules/auth/api/use-current-user"
import { useSuspenseNote, useUpdateNote } from "@/modules/notes/api/use-notes"
import { setNoteAssetContext, clearNoteAssetContext } from "@/modules/notes/api/note-asset-context"
import { getLocalFirstClient } from "@/modules/notes/lib/local-first"
import { notesRpcClient } from "@/lib/rpc"
import { FullSetupEditor } from "@/components/editor"

const ROLE_LABEL: Record<string, string> = {
  editor: "Editor",
  commenter: "Commenter",
  viewer: "Viewer",
}

type SyncSnapshot = { state: string; outbox: number; role: string }

type Session = {
  doc: Y.Doc
  provider: CollaborationProvider
  role: CollaborationRole
}

type NoteViewProps = { noteId: string }

export function NoteView({ noteId }: NoteViewProps) {
  const router = useRouter()
  const note = useSuspenseNote(noteId)
  const { data: currentUser } = useCurrentUser()
  const updateNote = useUpdateNote()

  const editorRef = useRef<CollaborationYooEditor | null>(null)
  const stateHandlerRef = useRef<((payload: CollaborationState) => void) | null>(null)

  const [session, setSession] = useState<Session | null>(null)
  const [collabState, setCollabState] = useState<CollaborationState | null>(null)
  const [sync, setSync] = useState<SyncSnapshot>({ state: "READY_LOCAL", outbox: 0, role: "editor" })
  const [title, setTitle] = useState(note.title || "Untitled note")
  const [setupError, setSetupError] = useState<string | null>(null)
  const [mounted, setMounted] = useState(false)

  useEffect(() => {
    setMounted(true)
  }, [])

  useEffect(() => {
    setTitle(note.title || "Untitled note")
  }, [note.id, note.title])

  useEffect(() => {
    setNoteAssetContext(note.id, note.workspaceId)
    return () => clearNoteAssetContext()
  }, [note.id, note.workspaceId])

  // ── Open the local-first doc (hydrate offline state, attach provider) ──────
  useEffect(() => {
    let cancelled = false
    setSession(null)
    setCollabState(null)
    setSetupError(null)

    const lf = getLocalFirstClient()
    const unsubStatus = lf.subscribeStatus(note.id, (snapshot) => {
      setSync({ state: snapshot.state, outbox: snapshot.outbox, role: snapshot.role })
    })

    const open = async () => {
      let legacyValue: YooptaValue | null = null
      let migrating = false
      if (note.engine === "legacy_json") {
        try {
          const claim = await notesRpcClient.claimMigration({ noteId: note.id })
          if (claim.claimed) {
            migrating = true
            if (claim.legacyJson && claim.legacyJson.length > 0) {
              const parsed = JSON.parse(new TextDecoder().decode(claim.legacyJson))
              if (parsed && typeof parsed === "object") legacyValue = parsed as YooptaValue
            }
          }
        } catch (err) {
          console.warn("[note-view] legacy migration claim failed", err)
        }
      }
      if (cancelled) return

      let finalizeMigration = false
      // Seed ONLY on the creating client for a brand-new yjs note, or on the
      // single LWT-winning legacy migration claim. Existing notes never seed
      // (their content arrives from the log/snapshot). The empty seed update
      // is deterministic, so even concurrent seeds merge idempotently.
      let seed: ((doc: Y.Doc) => void) | undefined
      if (note.engine === "legacy_json") {
        if (migrating) {
          seed = (doc) => {
            if (legacyValue && Object.keys(legacyValue).length > 0) {
              applyValueDiff(doc, legacyValue, "migration")
              finalizeMigration = true
            } else {
              seedEmpty(doc)
            }
          }
        }
      } else if (!note.docSeeded) {
        seed = (doc) => {
          seedEmpty(doc)
        }
      }
      const opened = lf.openDoc(note.id, {
        workspaceId: note.workspaceId,
        seed,
      })

      const provider = opened.provider as unknown as CollaborationProvider
      let role: CollaborationRole = "editor"

      const offStatus = provider.on("status", () => {
        /* connection status flows through withCollaboration state */
      })

      // Role comes from the provider's ticket; fall back to note.myRole.
      const roleFromNote = note.myRole === "viewer" ? "viewer" : note.myRole === "commenter" ? "commenter" : "editor"
      role = roleFromNote
      void offStatus

      if (!cancelled) {
        setSession({ doc: opened.doc, provider, role })
      }

      if (migrating) {
        // Complete after the first local update has been written (best effort).
        setTimeout(() => {
          if (cancelled) return
          void notesRpcClient
            .completeMigration({ noteId: note.id })
            .catch((err) => console.warn("[note-view] completeMigration failed", err))
        }, finalizeMigration ? 1500 : 800)
      }
    }

    void open().catch((err) => {
      console.error("[note-view] failed to open local doc", err)
      if (!cancelled) setSetupError(err instanceof Error ? err.message : "Failed to open note")
    })

    return () => {
      cancelled = true
      unsubStatus()
      if (stateHandlerRef.current && editorRef.current) {
        ;(editorRef.current as any).off("collaboration:state-change", stateHandlerRef.current)
        stateHandlerRef.current = null
      }
      const ed = editorRef.current
      editorRef.current = null
      try {
        ed?.collaboration?.destroy()
      } catch {
        /* ignore */
      }
      lf.closeDoc(note.id)
    }
  }, [note.id, note.workspaceId, note.engine, note.myRole, note.docSeeded])

  const collaborationUser = useMemo<CollaborationUser | null>(() => {
    if (!currentUser) return null
    return {
      id: currentUser.userId,
      name: currentUser.name || currentUser.email || "User",
      color: userColor(currentUser.userId),
      avatar: "",
    }
  }, [currentUser])

  const collabConfig = useMemo(() => {
    if (!session || !collaborationUser) return undefined
    return {
      doc: session.doc,
      provider: session.provider,
      user: collaborationUser,
      role: session.role,
      readOnly: session.role !== "editor",
    }
  }, [session, collaborationUser])

  const handleEditorReady = useCallback((editor: YooEditor | null) => {
    if (stateHandlerRef.current && editorRef.current) {
      ;(editorRef.current as any).off("collaboration:state-change", stateHandlerRef.current)
      stateHandlerRef.current = null
    }
    if (!editor) {
      editorRef.current = null
      return
    }
    const collabEditor = editor as CollaborationYooEditor
    editorRef.current = collabEditor
    if (collabEditor.collaboration) {
      const handler = (payload: CollaborationState) => setCollabState(payload)
      stateHandlerRef.current = handler
      ;(collabEditor as any).on("collaboration:state-change", handler)
      setCollabState(collabEditor.collaboration.state)
      collabEditor.collaboration.connect()
    }
  }, [])

  const commitTitle = useCallback(() => {
    const next = title.trim()
    const prev = note.title || ""
    if (!next || next === prev) return
    updateNote.mutate({ noteId: note.id, title: next })
  }, [title, note.id, note.title, updateNote])

  const status = sync.state === "LIVE" ? (sync.outbox > 0 ? "Syncing…" : "Synced") : sync.state === "CONNECTING" ? "Connecting…" : sync.outbox > 0 ? "Saved locally" : "Offline"
  const statusTone =
    status === "Synced"
      ? "bg-emerald-500/10 text-emerald-600 dark:text-emerald-400"
      : status === "Syncing…" || status === "Connecting…"
        ? "bg-amber-500/10 text-amber-600 dark:text-amber-400"
        : "bg-muted text-muted-foreground"
  const dotTone =
    status === "Synced"
      ? "bg-emerald-500"
      : status === "Syncing…" || status === "Connecting…"
        ? "animate-ping bg-amber-500"
        : "bg-muted-foreground"

  const connectedUsers = collabState?.connectedUsers ?? (collaborationUser ? [collaborationUser] : [])
  const role: CollaborationRole = session?.role ?? (note.myRole === "viewer" ? "viewer" : note.myRole === "commenter" ? "commenter" : "editor")

  return (
    <div className="flex min-h-0 flex-1 overflow-hidden">
      {/* Notes sidebar: reserved space for the note outline. */}
      <aside className="flex w-64 shrink-0 flex-col border-r border-border/60 bg-sidebar text-sidebar-foreground">
        <div className="flex h-12 shrink-0 items-center gap-2 border-b border-border/60 px-3">
          <button
            aria-label="Back to workspace"
            className="inline-flex size-7 items-center justify-center rounded-md text-muted-foreground transition-colors hover:bg-sidebar-accent hover:text-foreground"
            onClick={() => {
              if (note.workspaceId) router.push(`/workspace/${note.workspaceId}`)
            }}
            type="button"
          >
            <ArrowLeft className="size-4" />
          </button>
          <span className="text-sm font-medium">Outline</span>
        </div>
        <div
          className="flex min-h-0 flex-1 flex-col overflow-y-auto px-3 py-3 text-sm text-muted-foreground"
          id="note-outline"
        >
          <p className="px-1 text-xs text-muted-foreground/80">Note outline will appear here.</p>
        </div>
      </aside>

      <div className="flex min-h-0 min-w-0 flex-1 flex-col">
      <header className="flex shrink-0 items-center justify-between gap-4 border-b border-border/60 px-6 py-3">
        <input
          aria-label="Note title"
          className="min-w-0 flex-1 truncate bg-transparent text-base font-semibold text-foreground outline-none placeholder:text-muted-foreground"
          disabled={role !== "editor"}
          onBlur={commitTitle}
          onChange={(e) => setTitle(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === "Enter") {
              e.preventDefault()
              e.currentTarget.blur()
            }
          }}
          placeholder="Untitled note"
          value={title}
        />

        <div className="flex shrink-0 items-center gap-3">
          {mounted ? <PresenceAvatars size={28} users={connectedUsers} /> : null}

          <span className="rounded-full border border-border/60 px-2 py-0.5 text-[11px] font-medium text-muted-foreground">
            {ROLE_LABEL[role] ?? role}
          </span>

          <span className={`inline-flex items-center gap-1.5 rounded-full px-2.5 py-1 text-xs font-medium ${statusTone}`}>
            <span className={`size-1.5 rounded-full ${dotTone}`} />
            {status}
          </span>
        </div>
      </header>

      <div className="relative min-h-0 flex-1 overflow-y-auto px-4 py-8 sm:px-8 lg:px-16">
        {setupError ? (
          <div className="mx-auto max-w-xl rounded-2xl border border-rose-500/30 bg-rose-500/5 p-4 text-sm text-rose-600 dark:text-rose-400">
            {setupError}
          </div>
        ) : collabConfig ? (
          <FullSetupEditor
            key={note.id}
            collaboration={collabConfig}
            editorRef={editorRef as unknown as React.RefObject<YooEditor | null>}
            onEditorReady={handleEditorReady}
          />
        ) : (
          <div className="mx-auto h-40 w-full max-w-3xl animate-pulse rounded-xl bg-muted/40" />
        )}
        {collabState?.error ? (
          <div className="mx-auto mt-4 max-w-xl rounded-lg border border-amber-500/30 bg-amber-500/5 px-3 py-2 text-xs text-amber-700 dark:text-amber-400">
            {collabState.error.reason}
          </div>
        ) : null}
      </div>
      </div>
    </div>
  )
}
