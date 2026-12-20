"use client"

import { useState, useEffect, type ReactNode } from "react"
import { Skeleton } from "@/components/ui/skeleton"
import { resolveAssetSource } from "@/modules/notes/lib/assets"

interface AssetImageRendererProps {
  attributes: Record<string, unknown>
  children: ReactNode
  element: {
    props?: {
      id?: string | null
      src?: string | null
      alt?: string | null
      sizes?: { width?: number; height?: number } | null
      fit?: "contain" | "cover" | "fill" | null
      bgColor?: string | null
    }
  }
}

/**
 * Renders images whose document src is `asset://{assetId}` (resolved on demand
 * to a short-lived presigned URL) or a plain URL/blob preview.
 */
export function AssetImageRenderer({ attributes, children, element }: AssetImageRendererProps) {
  const { src, alt, sizes, fit } = element.props ?? {}
  const [resolvedSrc, setResolvedSrc] = useState<string | null>(() =>
    src && !src.startsWith("asset://") ? src : null,
  )
  const [loading, setLoading] = useState(() => !!src && src.startsWith("asset://"))

  useEffect(() => {
    let cancelled = false
    if (!src) {
      setResolvedSrc(null)
      setLoading(false)
      return
    }
    if (!src.startsWith("asset://")) {
      setResolvedSrc(src)
      setLoading(false)
      return
    }
    setLoading(true)
    resolveAssetSource(src).then((url) => {
      if (cancelled) return
      setResolvedSrc(url)
      setLoading(false)
    })
    return () => {
      cancelled = true
    }
  }, [src])

  return (
    <div {...attributes} contentEditable={false}>
      {loading && (
        <Skeleton className="w-full rounded-md" style={{ height: sizes?.height ?? 200 }} />
      )}
      {!loading && resolvedSrc && (
        <img
          src={resolvedSrc}
          alt={alt ?? ""}
          width={sizes?.width ?? undefined}
          height={sizes?.height ?? undefined}
          style={{
            objectFit: fit ?? "cover",
            maxWidth: "100%",
            display: "block",
          }}
        />
      )}
      {!loading && !resolvedSrc && (
        <div className="flex items-center justify-center rounded-md border border-dashed bg-muted/50 p-8 text-sm text-muted-foreground">
          Image failed to load
        </div>
      )}
      {children}
    </div>
  )
}
