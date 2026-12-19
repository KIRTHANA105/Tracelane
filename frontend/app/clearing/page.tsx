import type { Metadata } from "next";
import { ClearingView } from "@/components/pages/ClearingView";

export const metadata: Metadata = { title: "Clearing · Tracelane (simulated)" };

export default function Page() {
  return <ClearingView />;
}
