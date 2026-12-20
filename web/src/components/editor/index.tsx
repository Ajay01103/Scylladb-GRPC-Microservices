"use client"

import { useCallback, useMemo, useRef } from "react"
import YooptaEditor, {
  createYooptaEditor,
  type YooEditor,
  RenderBlockProps,
  SlateElement,
  YooptaContentValue,
  YooptaPlugin,
} from "@yoopta/editor"
import { SelectionBox } from "@yoopta/ui/selection-box"
import { BlockDndContext, SortableBlock } from "@yoopta/ui/block-dnd"
import { withMentions } from "@yoopta/mention"
import { MentionDropdown } from "@yoopta/themes-shadcn/mention"
import { EmojiDropdown } from "@yoopta/themes-shadcn/emoji"
import { applyTheme } from "./yoopta-theme"
import { withEmoji } from "@yoopta/emoji"
import {
  RemoteCursors,
  withCollaboration,
  type CollaborationProvider,
  type CollaborationRole,
  type CollaborationUser,
} from "@notes/editor-collab"
import type * as Y from "yjs"

import { PollUserProvider, YOOPTA_PLUGINS } from "./plugins"
import { YOOPTA_MARKS } from "./marks"
import { YooptaToolbar } from "./new-yoo-components/yoopta-toolbar"
import { YooptaSlashCommandMenu } from "./new-yoo-components/yoopta-slash-command-menu"
import { YooptaFloatingBlockActions } from "./new-yoo-components/yoopta-floating-block-actions"

// Computed once at module load — never re-created on component mount.
const THEMED_PLUGINS = applyTheme(YOOPTA_PLUGINS) as unknown as YooptaPlugin<
  Record<string, SlateElement>,
  unknown
>[]

const EDITOR_STYLES = { width: "100%", paddingBottom: 100 }

export type EditorCollaboration = {
  doc: Y.Doc
  provider: CollaborationProvider
  user: CollaborationUser
  role: CollaborationRole
  readOnly?: boolean
}

export type FullSetupEditorProps = {
  /** Called on every content change with the full Yoopta block map. */
  onChange?: (value: YooptaContentValue) => void
  /** Ref that receives the live YooEditor instance on mount. */
  editorRef?: React.RefObject<YooEditor | null>
  /** Callback fired once the editor instance is ready (after container mounts). */
  onEditorReady?: (editor: YooEditor | null) => void
  /** Optional ref to the container div (forwarded to SelectionBox). */
  containerBoxRef?: React.RefObject<HTMLDivElement>
  /** CRDT collaboration config (LocalFirstProvider + shared Y.Doc). */
  collaboration?: EditorCollaboration
}

export function FullSetupEditor({
  onChange,
  editorRef,
  onEditorReady,
  containerBoxRef: externalRef,
  collaboration,
}: FullSetupEditorProps) {
  const internalRef = useRef<HTMLDivElement>(null)

  const editor = useMemo(() => {
    const base = withEmoji(
      withMentions(createYooptaEditor({ plugins: THEMED_PLUGINS, marks: YOOPTA_MARKS })),
    )
    if (!collaboration) return base
    return withCollaboration(base, {
      roomId: collaboration.doc.guid,
      document: collaboration.doc,
      provider: collaboration.provider,
      user: collaboration.user,
      role: collaboration.role,
      readOnly: collaboration.readOnly,
      // The provider is already hydrated locally and must stay usable offline:
      // connect explicitly after the editor is ready (never auto-connect here).
      connect: false,
    })
  }, [collaboration])

  // Forward the editor instance to the caller via ref and callback after mount.
  const setContainerRef = useCallback(
    (node: HTMLDivElement | null) => {
      ;(internalRef as React.MutableRefObject<HTMLDivElement | null>).current = node
      if (externalRef) {
        ;(externalRef as React.MutableRefObject<HTMLDivElement | null>).current = node
      }
      if (editorRef) {
        ;(editorRef as React.MutableRefObject<YooEditor | null>).current = node ? editor : null
      }
      onEditorReady?.(node ? editor : null)
    },
    [editor, editorRef, externalRef, onEditorReady],
  )

  const renderBlock = useCallback(
    ({ children, blockId }: RenderBlockProps) => (
      <SortableBlock id={blockId} useDragHandle>
        {children}
      </SortableBlock>
    ),
    [],
  )

  return (
    <PollUserProvider>
      <div ref={setContainerRef} className="yoopta-theme-scope w-full max-w-4xl mx-auto overflow-visible">
        <BlockDndContext editor={editor}>
          <YooptaEditor
            editor={editor}
            style={EDITOR_STYLES}
            renderBlock={renderBlock}
            onChange={onChange}
            placeholder="Type / to open menu, or start typing…"
          >
            <YooptaToolbar />
            <YooptaFloatingBlockActions />
            <YooptaSlashCommandMenu />
            <SelectionBox selectionBoxElement={internalRef} />
            <MentionDropdown />
            <EmojiDropdown />
            <RemoteCursors />
          </YooptaEditor>
        </BlockDndContext>
      </div>
    </PollUserProvider>
  )
}
