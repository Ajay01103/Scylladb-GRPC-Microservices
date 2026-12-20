"use client"

import { useEffect, useState, type ReactNode } from "react"
import { resolveAssetSource } from "@/modules/notes/lib/assets"

type AssetRendererProps = {
  attributes: Record<string, unknown>
  children: ReactNode
  element: {
    props?: {
      id?: string | null
      src?: string | null
      name?: string | null
      size?: number | null
      format?: string | null
      [key: string]: unknown
    }
  }
}

function formatBytes(size?: number | null): string {
  if (!size || size <= 0) return ""
  const units = ["B", "KB", "MB", "GB"]
  let n = size
  let i = 0
  while (n >= 1024 && i < units.length - 1) {
    n /= 1024
    i += 1
  }
  return `${n.toFixed(i === 0 ? 0 : 1)} ${units[i]}`
}

function useResolvedSrc(src?: string | null): string | null {
  const [resolved, setResolved] = useState<string | null>(() =>
    src && !src.startsWith("asset://") ? src : null,
  )
  useEffect(() => {
    let cancelled = false
    if (!src) {
      setResolved(null)
      return
    }
    if (!src.startsWith("asset://")) {
      setResolved(src)
      return
    }
    resolveAssetSource(src).then((url) => {
      if (!cancelled) setResolved(url)
    })
    return () => {
      cancelled = true
    }
  }, [src])
  return resolved
}

export function AssetFileRenderer({ attributes, children, element }: AssetRendererProps) {
  const { src, name, size, format } = element.props ?? {}
  const resolved = useResolvedSrc(src)
  const label = name ? (format ? `${name}.${format}` : name) : "Untitled file"
  const sizeLabel = formatBytes(size)
  return (
    <div {...attributes} contentEditable={false}>
      {resolved ? (
        <a
          className="text-primary underline underline-offset-4"
          download={name ?? undefined}
          href={resolved}
          rel="noopener noreferrer"
          target="_blank"
        >
          {label}
          {sizeLabel ? ` (${sizeLabel})` : ""}
        </a>
      ) : (
        <span className="text-muted-foreground">
          {label}
          {sizeLabel ? ` (${sizeLabel})` : ""} — loading…
        </span>
      )}
      {children}
    </div>
  )
}

export function AssetVideoRenderer({ attributes, children, element }: AssetRendererProps) {
  const { src, name } = element.props ?? {}
  const resolved = useResolvedSrc(src)
  return (
    <div {...attributes} contentEditable={false}>
      {resolved ? (
        <video className="w-full rounded-md" controls src={resolved} title={name ?? undefined} />
      ) : (
        <div className="flex items-center justify-center rounded-md border border-dashed bg-muted/50 p-8 text-sm text-muted-foreground">
          Video loading…
        </div>
      )}
      {children}
    </div>
  )
}
