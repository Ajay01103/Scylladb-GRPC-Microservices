import type { Metadata } from "next"
import { Geist, Geist_Mono } from "next/font/google"
import { Toaster } from "sonner"
import "tldraw/tldraw.css"
import "./globals.css"
import { TooltipProvider } from "@/components/ui/tooltip"
import { AuthProvider } from "@/lib/auth-context"
import { QueryProvider } from "@/lib/react-query"
import { OfflineBootstrap } from "@/components/offline-bootstrap"

const geistSans = Geist({
  variable: "--font-geist-sans",
  subsets: ["latin"],
})

const geistMono = Geist_Mono({
  variable: "--font-geist-mono",
  subsets: ["latin"],
})

export const metadata: Metadata = {
  title: {
    default: "Resonance",
    template: "%s · Resonance",
  },
  description: "Workspaces, notes, and whiteboards for product teams.",
  applicationName: "Resonance",
}

export default function RootLayout({
  children,
}: Readonly<{
  children: React.ReactNode
}>) {
  return (
    <html lang="en" className={`${geistSans.variable} ${geistMono.variable} h-full antialiased`}>
      <body className="min-h-full flex flex-col">
        <QueryProvider>
          <AuthProvider>
            <OfflineBootstrap />
            <TooltipProvider>{children}</TooltipProvider>
          </AuthProvider>
          <Toaster position="bottom-right" richColors />
        </QueryProvider>
      </body>
    </html>
  )
}
