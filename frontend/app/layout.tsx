import { Suspense } from "react";
import type { Metadata } from "next";
import "./globals.css";
import { Sidebar } from "@/components/dashboard/Sidebar";

export const metadata: Metadata = {
  title: "Tracelane · Overview (simulated)",
  description: "Tracelane: simulated interbank clearing, settlement and recovery engine. Educational simulation only.",
  viewport: { width: "device-width", initialScale: 1 },
};

export default function RootLayout({ children }: LayoutProps<"/">) {
  return (
    <html lang="en" className="h-full antialiased">
      <body className="min-h-full bg-canvas text-ink">
        <div className="flex min-h-screen flex-col lg:flex-row">
          {/* usePathname() is runtime data on routes with a dynamic segment (/payments/[id]), so the sidebar streams in. */}
          <Suspense fallback={<div className="hidden w-[248px] shrink-0 border-r border-ink/[0.08] bg-card lg:block print:hidden" aria-hidden />}>
            <Sidebar />
          </Suspense>
          <div className="min-w-0 flex-1">{children}</div>
        </div>
      </body>
    </html>
  );
}
