import type { Metadata } from "next";
import { SettlementView } from "@/components/pages/SettlementView";

export const metadata: Metadata = { title: "Settlement · Tracelane (simulated)" };

export default function Page() {
  return <SettlementView />;
}
