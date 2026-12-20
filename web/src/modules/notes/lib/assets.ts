"use client"

import { notesRpcClient } from "@/lib/rpc"

export type UploadedAsset = {
  assetId: string
  src: string
  name: string
  mimeType: string
  size: number
}

/**
 * Secure asset flow: CreateAssetUpload -> direct S3 PUT (presigned, bound to
 * content-type and length) -> CompleteAssetUpload (server verifies via
 * HeadObject). The document stores only `asset://{assetId}` — never a signed
 * URL — so links stay stable across clients and offline use.
 */
export async function uploadNoteAsset(file: File, noteId: string): Promise<UploadedAsset> {
  const assetId = crypto.randomUUID()
  const mimeType = file.type || "application/octet-stream"
  const created = await notesRpcClient.createAssetUpload({
    noteId,
    name: file.name,
    mimeType,
    sizeBytes: BigInt(file.size),
    assetId,
  })

  const put = await fetch(created.uploadUrl, {
    method: "PUT",
    headers: { "Content-Type": mimeType },
    body: file,
  })
  if (!put.ok) {
    throw new Error(`Upload failed (${put.status})`)
  }

  await notesRpcClient.completeAssetUpload({ assetId: created.assetId, noteId })
  return {
    assetId: created.assetId,
    src: `asset://${created.assetId}`,
    name: file.name,
    mimeType,
    size: file.size,
  }
}

export function parseAssetId(src?: string | null): string | null {
  if (!src) return null
  const match = src.match(/^asset:\/\/(.+)$/)
  return match ? match[1] : null
}

type CachedUrl = { url: string; expiresAt: number }
const urlCache = new Map<string, CachedUrl>()
const inflight = new Map<string, Promise<string | null>>()

/** Resolve an `asset://id` to a short-lived presigned URL (cached until expiry). */
export async function resolveAssetUrl(assetId: string): Promise<string | null> {
  const cached = urlCache.get(assetId)
  if (cached && cached.expiresAt > Date.now() + 30_000) return cached.url
  const pending = inflight.get(assetId)
  if (pending) return pending
  const promise = (async () => {
    try {
      const res = await notesRpcClient.getAssetUrls({ assetIds: [assetId] })
      const asset = res.assets.find((a) => a.assetId === assetId)
      if (!asset?.url) return null
      urlCache.set(assetId, {
        url: asset.url,
        expiresAt: Number(asset.expiresAtUnix) * 1000 || Date.now() + 5 * 60 * 1000,
      })
      return asset.url
    } catch (err) {
      console.error("[notes] failed to resolve asset url", assetId, err)
      return null
    } finally {
      inflight.delete(assetId)
    }
  })()
  inflight.set(assetId, promise)
  return promise
}

/** Resolve any document image/file src to a usable URL (asset://, blob:, http, data). */
export async function resolveAssetSource(src?: string | null): Promise<string | null> {
  if (!src) return null
  const assetId = parseAssetId(src)
  if (assetId) return resolveAssetUrl(assetId)
  if (/^(https?:|blob:|data:)/i.test(src)) return src
  return null
}
