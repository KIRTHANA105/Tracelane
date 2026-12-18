import type { Metadata } from "next";
import { ScenarioView } from "@/components/pages/ScenarioView";

export const metadata: Metadata = { title: "Scenario simulator · Tracelane (simulated)" };

export default function Page() {
  return <ScenarioView />;
}
