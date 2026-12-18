import type { Metadata } from "next";
import { BanksView } from "@/components/pages/BanksView";

export const metadata: Metadata = { title: "Banks · Tracelane (simulated)" };

export default function Page() {
  return <BanksView />;
}
