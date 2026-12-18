import type { Metadata } from "next";
import { NetworkView } from "@/components/pages/NetworkView";

export const metadata: Metadata = { title: "Payment network · Tracelane (simulated)" };

export default function Page() {
  return <NetworkView />;
}
