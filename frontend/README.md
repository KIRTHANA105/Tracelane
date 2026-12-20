# Tracelane frontend (simulated)

Next.js (App Router), TypeScript and Tailwind CSS. Every screen reads the real backend API; nothing is hard-coded.

- `npm run dev`: dev server on http://localhost:3000 (backend expected at `BACKEND_URL`, default `http://localhost:8080`)
- `npm run lint`, `npm run typecheck`, `npm test`, `npm run build`

Browser requests go to same-origin `/api/v1/*`, which `app/api/v1/[...path]/route.ts` forwards to the Go backend.
Pages: overview, banks, payments (and one payment), clearing, settlement, network, scenarios (including Compare
strategies), reports (CSV and print) and status. Pure logic (money, CSV, report model, form rules, recovery
comparison) lives in `lib/` with unit tests in `tests/`; components in `components/` only render it.
