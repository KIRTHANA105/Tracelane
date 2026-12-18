import { SystemStatus } from "@/components/SystemStatus";

export default function StatusPage() {
  return (
    <main className="mx-auto w-full max-w-3xl px-6 py-8">
      <h1 className="text-xl font-semibold">System status</h1>
      <p className="mt-1 text-sm text-ink/60">Live results from the backend health endpoints.</p>
      <div className="mt-6">
        <SystemStatus />
      </div>
    </main>
  );
}
