import type { Metadata } from "next";
import { PaymentsView } from "@/components/pages/PaymentsView";

export const metadata: Metadata = { title: "Payments · Tracelane (simulated)" };

export default function Page() {
  return <PaymentsView />;
}
