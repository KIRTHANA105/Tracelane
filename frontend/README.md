# ClearSet frontend (simulated)

Next.js (App Router) + TypeScript + Tailwind CSS.

- `npm run dev` — dev server on http://localhost:3000 (backend expected at `BACKEND_URL`, default `http://localhost:8080`)
- `npm run lint`, `npm run build`

Browser requests go to same-origin `/api/v1/*`, which `app/api/v1/[...path]/route.ts`
forwards to the Go backend. Phase 1 has one page: a live system status page.
Recharts and React Flow are added in Phase 8.
