import type { Metadata } from "next";
import "./globals.css";

export const metadata: Metadata = {
  title: "ClearSet · System status (simulated)",
  description: "ClearSet: simulated interbank clearing, settlement and recovery engine. Educational simulation only.",
};

export default function RootLayout({ children }: LayoutProps<"/">) {
  return (
    <html lang="en" className="h-full antialiased">
      <body className="flex min-h-full flex-col bg-slate-50 text-slate-900">
        <header className="bg-slate-900 text-white">
          <div className="mx-auto flex w-full max-w-3xl items-center justify-between px-6 py-3">
            <span className="text-sm font-semibold tracking-wide">ClearSet</span>
            <span className="rounded bg-amber-500/15 px-2 py-0.5 text-xs font-medium text-amber-300 ring-1 ring-amber-400/40">
              SIMULATION · no real banks or money
            </span>
          </div>
        </header>
        {children}
      </body>
    </html>
  );
}
