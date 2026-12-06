import { SystemStatus } from "@/components/SystemStatus";

export default function StatusPage() {
  return (
    <main className="mx-auto w-full max-w-3xl flex-1 px-6 py-8">
      <h1 className="text-xl font-semibold text-slate-900">System status</h1>
      <p className="mt-1 text-sm text-slate-600">
        Live results from the ClearSet backend health endpoints.
      </p>
      <div className="mt-6">
        <SystemStatus />
      </div>
    </main>
  );
}
