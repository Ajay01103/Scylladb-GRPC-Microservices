import type { NextConfig } from "next"

const nextConfig: NextConfig = {
  transpilePackages: [
    "tldraw",
    "@notes/local-first",
    "@notes/ydoc-schema",
    "@notes/notes-proto",
    "@notes/editor-collab",
  ],
  experimental: {
    useTypeScriptCli: true,
    serverActions: {
      bodySizeLimit: "20mb",
    },
  },
}

export default nextConfig
