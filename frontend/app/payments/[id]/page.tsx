import { Suspense } from "react";
import type { Metadata } from "next";
import { PaymentDetailView } from "@/components/pages/PaymentDetailView";
import { LoadingBlock } from "@/components/states";

export const metadata: Metadata = { title: "Payment · Tracelane (simulated)" };

// The id is runtime data (Cache Components): it is read inside a Suspense boundary and handed to the client view.
async function Detail({ params }: { params: Promise<{ id: string }> }) {
  const { id } = await params;
  return <PaymentDetailView id={id} />;
}

export default function Page({ params }: { params: Promise<{ id: string }> }) {
  return (
    <Suspense fallback={<main className="mx-auto w-full max-w-[1240px] px-4 py-9 sm:px-8 lg:px-10"><LoadingBlock text="Loading the payment…" /></main>}>
      <Detail params={params} />
    </Suspense>
  );
}
